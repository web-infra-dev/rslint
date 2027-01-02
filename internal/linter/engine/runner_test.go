package engine

import (
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func createEngineTestProgram(t *testing.T, files map[string]string) (*compiler.Program, map[string]string) {
	t.Helper()
	dir := tspath.NormalizePath(t.TempDir())
	overlay := make(map[string]string, len(files)+1)
	paths := make(map[string]string, len(files))
	for name, content := range files {
		abs := tspath.ResolvePath(dir, name)
		overlay[abs] = content
		paths[name] = abs
	}
	overlay[tspath.ResolvePath(dir, "tsconfig.json")] = `{"compilerOptions":{"target":"esnext","module":"esnext","noLib":true},"include":["**/*"]}`
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(dir, fs)
	prog, err := hostfs.CreateProgram(false, fs, dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	return prog, paths
}

func newListenerRegistry() *listenerRegistry {
	r := &listenerRegistry{}
	r.walker.init(r)
	return r
}

//go:noinline
func registerTransientCapturingListeners(registry *listenerRegistry, syntheticKind ast.Kind) (weak.Pointer[ast.Node], weak.Pointer[ast.Node]) {
	capturedStandard := new(ast.Node)
	capturedOverflow := new(ast.Node)
	wStandard := weak.Make(capturedStandard)
	wOverflow := weak.Make(capturedOverflow)

	registry.add(ast.KindIdentifier, func(*ast.Node) {
		_ = capturedStandard.Kind
	})
	registry.add(syntheticKind, func(*ast.Node) {
		_ = capturedOverflow.Kind
	})
	return wStandard, wOverflow
}

func assertRegistryFullyCleared(t *testing.T, registry *listenerRegistry) {
	t.Helper()
	if registry.activeWordsLen != 0 {
		t.Fatalf("activeWordsLen = %d after reset, want 0", registry.activeWordsLen)
	}
	if registry.mask != ([listenerMaskWords]uint64{}) {
		t.Fatalf("registry bitmask retained non-zero bits after reset: %v", registry.mask)
	}
	for pageIndex, page := range registry.pages {
		if page == nil {
			continue
		}
		for slot := range page {
			listeners := page[slot]
			kind := pageIndex*listenerPageSize + slot
			if len(listeners) != 0 {
				t.Fatalf("listeners for kind %d have length %d after reset, want 0", kind, len(listeners))
			}
			for index, listener := range listeners[:cap(listeners)] {
				if listener != nil {
					t.Fatalf("listener slot %d for kind %d retained a closure after reset", index, kind)
				}
			}
		}
	}
	if len(registry.overflowKinds) != 0 {
		t.Fatalf("overflowKinds has %d entries after reset, want 0", len(registry.overflowKinds))
	}
	for kind, listeners := range registry.overflow {
		if len(listeners) != 0 {
			t.Fatalf("overflow listeners for kind %d have length %d after reset, want 0", kind, len(listeners))
		}
		for index, listener := range listeners[:cap(listeners)] {
			if listener != nil {
				t.Fatalf("overflow listener slot %d for kind %d retained a closure after reset", index, kind)
			}
		}
	}
}

func TestListenerRegistryResetReleasesAndReusesListeners(t *testing.T) {
	registry := newListenerRegistry()
	if size := unsafe.Sizeof(*registry); size > 1024 {
		t.Fatalf("sizeof(listenerRegistry) = %d bytes, want <= 1 KiB", size)
	}
	if pageSize := unsafe.Sizeof(listenerPage{}); pageSize > 512 {
		t.Fatalf("sizeof(listenerPage) = %d bytes, want <= 512 B no-malloc-header class", pageSize)
	}

	var calls []string
	// Register two kinds within the same 64-bit mask word (0..63) that land in
	// distinct 16-slot pages (pages 1 and 2) while sibling pages 0 and 3 remain nil,
	// plus an exit listener in another mask word.
	const sameWordPage1Kind = ast.Kind(listenerPageSize + 1)
	const sameWordPage2Kind = ast.Kind(2*listenerPageSize + 3)
	const sameWordUnallocatedPageKind = ast.Kind(3*listenerPageSize + 5)

	registry.add(ast.KindIdentifier, func(*ast.Node) { calls = append(calls, "first") })
	registry.add(ast.KindIdentifier, func(*ast.Node) { calls = append(calls, "second") })
	registry.add(ast.KindIdentifier, func(*ast.Node) { calls = append(calls, "third") })
	registry.add(sameWordPage1Kind, func(*ast.Node) { calls = append(calls, "w0p1") })
	registry.add(sameWordPage2Kind, func(*ast.Node) { calls = append(calls, "w0p2") })
	registry.add(rule.ListenerOnExit(ast.KindIdentifier), func(*ast.Node) { calls = append(calls, "exit") })

	if registry.pages[0] != nil || registry.pages[3] != nil {
		t.Fatal("untouched sibling pages within an active 64-bit mask word must remain nil")
	}
	registry.run(sameWordUnallocatedPageKind, nil)
	if got := registry.listeners(sameWordUnallocatedPageKind); got != nil {
		t.Fatalf("unexpected listeners on unallocated sibling page: %v", got)
	}

	allocatedPages := 0
	for _, page := range registry.pages {
		if page != nil {
			allocatedPages++
		}
	}
	if allocatedPages != 4 {
		t.Fatalf("allocatedPages = %d, want 4 sparse pages", allocatedPages)
	}
	identifierCapacity := cap(registry.listeners(ast.KindIdentifier))
	registry.reset()
	assertRegistryFullyCleared(t, registry)

	// Reuse with fewer listeners than capacity to verify clear() never leaves
	// stale closures in high-water backing slots across cycles, and previously
	// allocated pages are retained without re-allocating.
	registry.add(ast.KindIdentifier, func(*ast.Node) { calls = append(calls, "replacement") })
	if cap(registry.listeners(ast.KindIdentifier)) != identifierCapacity {
		t.Fatalf("identifier listener capacity = %d after reuse, want %d", cap(registry.listeners(ast.KindIdentifier)), identifierCapacity)
	}
	registry.run(ast.KindIdentifier, nil)
	registry.run(rule.ListenerOnExit(ast.KindIdentifier), nil)
	if !reflect.DeepEqual(calls, []string{"replacement"}) {
		t.Fatalf("calls after registry reuse = %v, want only the replacement listener", calls)
	}
	registry.reset()
	assertRegistryFullyCleared(t, registry)

	// Verify captured AST pointers become unreachable to the GC after reset().
	const syntheticOutOfBounds = ast.Kind(rule.ListenerSlotCount + 99)
	wStandard, wOverflow := registerTransientCapturingListeners(registry, syntheticOutOfBounds)
	registry.reset()
	assertRegistryFullyCleared(t, registry)
	runtime.GC()
	runtime.GC()
	runtime.KeepAlive(registry)
	if wStandard.Value() != nil {
		t.Fatal("standard slot retained GC reference to captured AST node after reset")
	}
	if wOverflow.Value() != nil {
		t.Fatal("overflow slot retained GC reference to captured AST node after reset")
	}
}

func TestListenerRegistryMultiPhaseOrderAcrossResetsAndOverflow(t *testing.T) {
	registry := newListenerRegistry()
	allPhases := []struct {
		label string
		kind  ast.Kind
	}{
		{"enter", ast.KindObjectLiteralExpression},
		{"exit", rule.ListenerOnExit(ast.KindObjectLiteralExpression)},
		{"overflowNeg", ast.Kind(-7)},
		{"overflowHigh", ast.Kind(rule.ListenerSlotCount + 42)},
	}

	for cycle, rules := range [][]string{
		{"r1", "r2", "r3"},
		{"rB", "rA"},
		{"rOnly"},
	} {
		var gotRun []string
		for _, ruleName := range rules {
			for _, phase := range allPhases {
				entry := ruleName + ":" + phase.label
				registry.add(phase.kind, func(*ast.Node) {
					gotRun = append(gotRun, entry)
				})
			}
		}

		// Untouched kinds must return nil and execute nothing.
		if got := registry.listeners(ast.KindIdentifier); got != nil {
			t.Fatalf("cycle %d: unexpected listeners for unregistered kind: %v", cycle, got)
		}
		registry.run(ast.KindIdentifier, nil)
		registry.run(ast.Kind(rule.ListenerSlotCount+999), nil)

		var want []string
		for _, phase := range allPhases {
			registry.run(phase.kind, nil)
			for _, ruleName := range rules {
				want = append(want, ruleName+":"+phase.label)
			}
		}
		if !reflect.DeepEqual(gotRun, want) {
			t.Fatalf("cycle %d invocation order = %v, want %v", cycle, gotRun, want)
		}
		registry.reset()
		assertRegistryFullyCleared(t, registry)
	}

	// Verify steady-state per-file reuse performs zero heap allocations.
	noop := func(*ast.Node) {}
	allocs := testing.AllocsPerRun(100, func() {
		for _, phase := range allPhases[:2] {
			registry.add(phase.kind, noop)
			registry.add(phase.kind, noop)
		}
		for _, phase := range allPhases[:2] {
			registry.run(phase.kind, nil)
		}
		registry.reset()
	})
	if allocs != 0 {
		t.Fatalf("steady-state registry reuse allocated %.2f objects/op, want 0", allocs)
	}
}

func TestListenerRegistryPhaseFlagsAndReset(t *testing.T) {
	noop := func(*ast.Node) {}
	cases := []struct {
		name     string
		kind     ast.Kind
		wantExit bool
	}{
		{name: "enter", kind: ast.KindIdentifier, wantExit: false},
		{name: "exit", kind: rule.ListenerOnExit(ast.KindIdentifier), wantExit: true},
		{name: "exitEndOfFile", kind: rule.ListenerOnExit(ast.KindEndOfFile), wantExit: false},
		{name: "overflow", kind: ast.Kind(rule.ListenerSlotCount + 7), wantExit: true},
	}

	registry := newListenerRegistry()
	if !registry.isEmpty() {
		t.Fatal("fresh listenerRegistry must report isEmpty=true")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registry.add(tc.kind, noop)
			if registry.isEmpty() {
				t.Fatal("populated listenerRegistry must report isEmpty=false")
			}
			if registry.hasExitListeners != tc.wantExit {
				t.Fatalf("hasExitListeners = %v, want %v", registry.hasExitListeners, tc.wantExit)
			}
			registry.reset()
			if !registry.isEmpty() || registry.hasExitListeners {
				t.Fatalf("after reset: isEmpty=%v exit=%v, want (true, false)",
					registry.isEmpty(), registry.hasExitListeners)
			}
		})
	}
}

func TestListenerRegistryIsOnlyEOFClassification(t *testing.T) {
	reg := newListenerRegistry()
	if reg.isOnlyEOF() {
		t.Fatal("empty registry reported isOnlyEOF = true")
	}
	reg.add(rule.ListenerOnExit(ast.KindEndOfFile), func(*ast.Node) {})
	if !reg.isOnlyEOF() {
		t.Fatal("single EOF:exit listener reported isOnlyEOF = false")
	}
	reg.add(rule.ListenerOnExit(ast.KindEndOfFile), func(*ast.Node) {})
	if !reg.isOnlyEOF() {
		t.Fatal("multiple EOF:exit listeners reported isOnlyEOF = false")
	}
	reg.add(ast.KindIdentifier, func(*ast.Node) {})
	if reg.isOnlyEOF() {
		t.Fatal("EOF:exit plus Identifier enter reported isOnlyEOF = true")
	}
	reg.reset()
	reg.add(ast.KindEndOfFile, func(*ast.Node) {})
	if !reg.isOnlyEOF() {
		t.Fatal("EOF enter-only listener reported isOnlyEOF = false")
	}
	reg.add(rule.ListenerOnExit(ast.KindEndOfFile), func(*ast.Node) {})
	if !reg.isOnlyEOF() {
		t.Fatal("EOF enter+exit listeners reported isOnlyEOF = false")
	}
	reg.add(ast.KindIdentifier, func(*ast.Node) {})
	if reg.isOnlyEOF() {
		t.Fatal("EOF enter+exit plus Identifier enter reported isOnlyEOF = true")
	}
	reg.reset()
	reg.add(rule.ListenerOnExit(ast.KindEndOfFile), func(*ast.Node) {})
	reg.add(rule.ListenerOnExit(ast.KindIdentifier), func(*ast.Node) {})
	if reg.isOnlyEOF() {
		t.Fatal("EOF:exit plus Identifier:exit reported isOnlyEOF = true")
	}
	reg.reset()
	reg.add(rule.ListenerOnExit(ast.KindEndOfFile), func(*ast.Node) {})
	reg.add(ast.Kind(rule.ListenerSlotCount+1), func(*ast.Node) {})
	if reg.isOnlyEOF() {
		t.Fatal("EOF:exit plus overflow kind reported isOnlyEOF = true")
	}
}

func TestFileRunnerLintFilePreservesExternalReadTrackingAndResetsOnPanic(t *testing.T) {
	raw, paths := createEngineTestProgram(t, map[string]string{
		"a.ts": "export const alpha = 1;\n",
		"b.ts": "export const beta = 2;\n",
	})
	prog := program.NewFromCompiler(raw)
	fileA := prog.GetSourceFile(paths["a.ts"])
	fileB := prog.GetSourceFile(paths["b.ts"])

	runner := NewFileRunner()

	// 1. A pure rule must not mark ExternalReadTracker.ObservedExternalFS when
	// LintFile sets up per-file runtime stores from untracked opts.Program
	// before wrapping opts.Program with opts.ExternalReadTracker.
	var pureTracker program.ExternalReadTracker
	pureRules := PrepareRuleSet([]rule.ConfiguredRule{{
		Name: "pure",
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				ast.KindIdentifier: func(node *ast.Node) {
					ctx.ReportNode(node, rule.RuleMessage{Id: "id", Description: "id"})
				},
			}
		},
	}}, false)
	var reported int
	durations := make([]time.Duration, 1)
	bom := runner.LintFile(LintFileOptions{
		Program:             prog,
		ExternalReadTracker: &pureTracker,
		SourceFile:          fileA,
		Rules:               pureRules,
		Consumer:            rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) { reported++ }},
		RuleDurations:       durations,
	})
	if bom == nil || bom.Observed() {
		t.Fatalf("pure rule unexpectedly observed BOM: %v", bom)
	}
	if pureTracker.ObservedExternalFS() || pureTracker.ObservedProgram() {
		t.Fatalf("pure rule tripped external tracker: fs=%v prog=%v", pureTracker.ObservedExternalFS(), pureTracker.ObservedProgram())
	}
	if reported != 1 {
		t.Fatalf("reported = %d, want 1", reported)
	}

	// 2. Reading program.FromContext(&ctx).FS() must record on ExternalReadTracker.
	var fsTracker program.ExternalReadTracker
	fsRules := PrepareRuleSet([]rule.ConfiguredRule{{
		Name: "reads-fs",
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			_ = program.FromContext(&ctx).FS()
			return nil
		},
	}}, false)
	runner.LintFile(LintFileOptions{
		Program:             prog,
		ExternalReadTracker: &fsTracker,
		SourceFile:          fileA,
		Rules:               fsRules,
	})
	if !fsTracker.ObservedExternalFS() {
		t.Fatal("expected rule reading Program.FS() to record external FS read")
	}

	// 3. Zero-value FileRunner lazy-initializes its walker and rejects mismatched RuleDurations.
	var zeroRunner FileRunner
	var zeroCalls int
	zeroRunner.LintFile(LintFileOptions{
		Program:    prog,
		SourceFile: fileA,
		Rules: PrepareRuleSet([]rule.ConfiguredRule{{
			Name: "zero",
			Run: func(rule.RuleContext) rule.RuleListeners {
				return rule.RuleListeners{ast.KindIdentifier: func(*ast.Node) { zeroCalls++ }}
			},
		}}, false),
	})
	if zeroCalls != 1 {
		t.Fatalf("zero-value FileRunner calls = %d, want 1", zeroCalls)
	}
	func() {
		defer func() {
			got := recover()
			err, ok := got.(error)
			if !ok || !strings.Contains(err.Error(), "RuleDurations") {
				t.Fatalf("RuleDurations mismatch panic = %#v (%T), want descriptive error", got, got)
			}
		}()
		zeroRunner.LintFile(LintFileOptions{
			Program:       prog,
			SourceFile:    fileA,
			Rules:         pureRules,
			RuleDurations: []time.Duration{},
		})
	}()

	// 3b. Invalid EditDemand panics with ErrInvalidEditDemand even when
	// SourceFile/Rules are nil; valid EditDemand with nil SourceFile, nil Rules,
	// or plugin-only Rules returns nil without enforcing RuleDurations length.
	func() {
		defer func() {
			got := recover()
			err, ok := got.(error)
			if !ok || !errors.Is(err, ErrInvalidEditDemand) {
				t.Fatalf("LintFile invalid demand panic = %#v (%T), want ErrInvalidEditDemand", got, got)
			}
		}()
		zeroRunner.LintFile(LintFileOptions{
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemand(99)},
		})
	}()
	pluginOnly := PrepareRuleSet([]rule.ConfiguredRule{{
		Name:               "plugin/only",
		IsEslintPluginRule: true,
	}}, false)
	for _, tc := range []struct {
		name string
		opts LintFileOptions
	}{
		{name: "nil SourceFile", opts: LintFileOptions{Program: prog, Rules: pureRules, RuleDurations: []time.Duration{}}},
		{name: "nil Rules", opts: LintFileOptions{Program: prog, SourceFile: fileA, RuleDurations: []time.Duration{}}},
		{name: "plugin-only Rules", opts: LintFileOptions{Program: prog, SourceFile: fileA, Rules: pluginOnly, RuleDurations: []time.Duration{time.Second}}},
	} {
		if got := zeroRunner.LintFile(tc.opts); got != nil {
			t.Fatalf("LintFile(%s) = %v, want nil", tc.name, got)
		}
	}

	// 4. A panicking rule must still leave FileRunner reset for the next file.
	var leakedCalls int
	panicRules := PrepareRuleSet([]rule.ConfiguredRule{{
		Name: "panics",
		Run: func(rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				ast.KindIdentifier: func(*ast.Node) {
					leakedCalls++
					panic("boom")
				},
			}
		},
	}}, false)
	func() {
		defer func() {
			if recover() != "boom" {
				t.Fatal("expected panic from rule listener")
			}
		}()
		runner.LintFile(LintFileOptions{
			Program:    prog,
			SourceFile: fileA,
			Rules:      panicRules,
		})
	}()
	assertRegistryFullyCleared(t, &runner.listeners)
	if leakedCalls != 1 {
		t.Fatalf("leakedCalls = %d, want 1", leakedCalls)
	}

	// Subsequent file on same runner sees zero stale listeners.
	var nextCalls int
	nextRules := PrepareRuleSet([]rule.ConfiguredRule{{
		Name: "next",
		Run: func(rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				ast.KindIdentifier: func(*ast.Node) { nextCalls++ },
			}
		},
	}}, false)
	runner.LintFile(LintFileOptions{
		Program:    prog,
		SourceFile: fileB,
		Rules:      nextRules,
	})
	if leakedCalls != 1 || nextCalls != 1 {
		t.Fatalf("post-panic runner calls: leaked=%d next=%d, want 1/1", leakedCalls, nextCalls)
	}
}

func TestLintSingleFileContracts(t *testing.T) {
	// 1. Invalid EditDemand panics with ErrInvalidEditDemand even when GetRulesForFile is nil.
	func() {
		defer func() {
			got := recover()
			err, ok := got.(error)
			if !ok || !errors.Is(err, ErrInvalidEditDemand) {
				t.Fatalf("invalid demand panic = %#v (%T), want ErrInvalidEditDemand", got, got)
			}
		}()
		LintSingleFile(LintSingleFileOptions{
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemand(99)},
		})
	}()

	// 2. Nil GetRulesForFile is a no-op without validating Program or File.
	LintSingleFile(LintSingleFileOptions{})

	// 3. Nil and zero-value Programs panic with ErrNilProgram / ErrInvalidProgram.
	for _, tc := range []struct {
		name string
		prog *program.Program
		want error
	}{
		{name: "nil", prog: nil, want: ErrNilProgram},
		{name: "zero", prog: &program.Program{}, want: ErrInvalidProgram},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				got := recover()
				err, ok := got.(error)
				if !ok || !errors.Is(err, tc.want) {
					t.Fatalf("panic = %#v (%T), want %v", got, got, tc.want)
				}
			}()
			LintSingleFile(LintSingleFileOptions{
				Program:         tc.prog,
				File:            "/a.ts",
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
			})
		})
	}

	// 4. HasTypeInfo=false still provides TypeChecker and TypeServicesEnabled to
	// non-type-aware rules while filtering RequiresTypeInfo rules.
	raw, paths := createEngineTestProgram(t, map[string]string{
		"a.ts": "export const value = 1;\n",
	})
	prog := program.NewFromCompiler(raw)
	var nonTypedSawChecker, nonTypedSawServices, typedRan bool
	LintSingleFile(LintSingleFileOptions{
		Program:     prog,
		File:        paths["a.ts"],
		HasTypeInfo: false,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:        "non-typed",
					Environment: &rule.RuleEnvironment{TypeServicesEnabled: true},
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						nonTypedSawChecker = ctx.TypeChecker != nil
						nonTypedSawServices = ctx.TypeServicesEnabled
						return nil
					},
				},
				{
					Name:             "typed",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						typedRan = true
						return nil
					},
				},
			}
		},
	})
	if !nonTypedSawChecker || !nonTypedSawServices || typedRan {
		t.Fatalf("HasTypeInfo=false: checker=%v services=%v typedRan=%v, want true/true/false",
			nonTypedSawChecker, nonTypedSawServices, typedRan)
	}

	// 5. Caller owns syntax gate: LintSingleFile runs even on syntax-error files.
	brokenDir := tspath.NormalizePath(t.TempDir())
	brokenPath := tspath.ResolvePath(brokenDir, "broken.ts")
	brokenFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		brokenPath: "const value = ;\n",
	})
	brokenRaw, err := hostfs.CreateProgramFromOptionsLenient(
		true,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{brokenPath},
		hostfs.CreateCompilerHost(brokenDir, brokenFS),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient(broken): %v", err)
	}
	var syntaxFileRuns atomic.Int32
	LintSingleFile(LintSingleFileOptions{
		Program: program.NewFromCompiler(brokenRaw),
		File:    brokenPath,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: "caller-owned-syntax-gate",
				Run: func(rule.RuleContext) rule.RuleListeners {
					syntaxFileRuns.Add(1)
					return nil
				},
			}}
		},
	})
	if syntaxFileRuns.Load() != 1 {
		t.Fatalf("LintSingleFile rule runs on syntax-error file = %d, want 1", syntaxFileRuns.Load())
	}
}

func TestRunPlanParityAndValidation(t *testing.T) {
	// 1. Invalid EditDemand rejected even for nil plan.
	if _, err := RunPlan(nil, RunPlanOptions{Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemand(99)}}); !errors.Is(err, ErrInvalidEditDemand) {
		t.Fatalf("invalid EditDemand err = %v, want ErrInvalidEditDemand", err)
	}

	// 2. Nil plan returns non-nil writable ExecutedRules map.
	res, err := RunPlan(nil, RunPlanOptions{})
	if err != nil || res == nil || res.ExecutedRules == nil || res.LintedFileCount != 0 {
		t.Fatalf("RunPlan(nil) = (%+v, %v)", res, err)
	}
	res.ExecutedRules["probe"] = struct{}{}

	// 3. Invalid Program in second slot fails upfront before running first Program.
	raw, paths := createEngineTestProgram(t, map[string]string{
		"a.ts": "export const a = 1;\n",
		"b.ts": "export const b = 2;\n",
	})
	prog := program.NewFromCompiler(raw)
	var ran atomic.Int32
	planWithInvalid := NewLintPlan([]ProgramPlan{
		{
			Program: prog,
			Files: []FilePlan{{
				File:           prog.GetSourceFile(paths["a.ts"]),
				HasTypeChecker: true,
				Rules: PrepareRuleSet([]rule.ConfiguredRule{{
					Name: "probe",
					Run: func(rule.RuleContext) rule.RuleListeners {
						ran.Add(1)
						return nil
					},
				}}, true),
			}},
		},
		{Program: &program.Program{}},
	})
	if _, err := RunPlan(planWithInvalid, RunPlanOptions{}); !errors.Is(err, ErrInvalidProgram) || ran.Load() != 0 {
		t.Fatalf("invalid second program: err=%v ran=%d", err, ran.Load())
	}

	// 4. Multi-file plan runs native rules and records plugin-only ExecutedRules.
	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*program.Program{prog},
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			if filepath.Base(sf.FileName().AsString()) == "b.ts" {
				return []rule.ConfiguredRule{{Name: "plugin/only", IsEslintPluginRule: true}}
			}
			return []rule.ConfiguredRule{{
				Name: "native/id",
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return rule.RuleListeners{
						ast.KindIdentifier: func(node *ast.Node) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "id", Description: "id"})
						},
					}
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	var diags []rule.RuleDiagnostic
	res, err = RunPlan(plan, RunPlanOptions{
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
		},
	})
	if err != nil {
		t.Fatalf("RunPlan: %v", err)
	}
	if res.LintedFileCount != 2 || len(diags) != 1 {
		t.Fatalf("RunPlan counts: files=%d diags=%d, want 2/1", res.LintedFileCount, len(diags))
	}
	if _, ok := res.ExecutedRules["native/id"]; !ok {
		t.Fatalf("missing native/id in ExecutedRules: %v", res.ExecutedRules)
	}
	if _, ok := res.ExecutedRules["plugin/only"]; !ok {
		t.Fatalf("missing plugin/only in ExecutedRules: %v", res.ExecutedRules)
	}

	// 5. Multi-file typed native plan exercises dynamic checker grouping and
	// shares CheckerCache across files assigned to the same checker shard.
	singleCheckerRaw, singleCheckerPaths := func() (*compiler.Program, map[string]string) {
		dir := tspath.NormalizePath(t.TempDir())
		pathA := tspath.ResolvePath(dir, "a.ts")
		pathB := tspath.ResolvePath(dir, "b.ts")
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			pathA: "export const a = 1;\n",
			pathB: "export const b = 2;\n",
		})
		host := hostfs.CreateCompilerHost(dir, fs)
		one := 1
		p, createErr := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{
			Target:   core.ScriptTargetESNext,
			Module:   core.ModuleKindESNext,
			NoLib:    core.TSTrue,
			Checkers: &one,
		}, []string{pathA, pathB}, host)
		if createErr != nil {
			t.Fatalf("CreateProgramFromOptions: %v", createErr)
		}
		return p, map[string]string{"a.ts": pathA, "b.ts": pathB}
	}()
	singleCheckerProg := program.NewFromCompiler(singleCheckerRaw)
	type shardCacheKey struct{}
	var cacheBuilds atomic.Int32
	var seenValues []int32
	multiTypedPlan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*program.Program{singleCheckerProg},
		TargetsByProgram: [][]string{{singleCheckerPaths["a.ts"], singleCheckerPaths["b.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "typed/cache-probe",
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker == nil {
						t.Error("expected non-nil TypeChecker in typed shard")
						return nil
					}
					v := rule.CachedByChecker(ctx, shardCacheKey{}, func() int32 {
						return cacheBuilds.Add(1)
					})
					seenValues = append(seenValues, v)
					return nil
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan(multi-typed): %v", err)
	}
	multiRes, err := RunPlan(multiTypedPlan, RunPlanOptions{})
	if err != nil {
		t.Fatalf("RunPlan(multi-typed): %v", err)
	}
	if multiRes.LintedFileCount != 2 || len(seenValues) != 2 || cacheBuilds.Load() != 1 || seenValues[0] != 1 || seenValues[1] != 1 {
		t.Fatalf("multi-typed RunPlan: files=%d builds=%d seen=%v, want 2/1/[1 1]", multiRes.LintedFileCount, cacheBuilds.Load(), seenValues)
	}

	// 6. Multi-program RunPlan aggregates LintedFileCount and ExecutedRules across Programs.
	multiProgPlan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*program.Program{prog, singleCheckerProg},
		TargetsByProgram: [][]string{{paths["a.ts"]}, {singleCheckerPaths["a.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			if sf.FileName().AsString() == paths["a.ts"] {
				return []rule.ConfiguredRule{{Name: "prog/one", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
			}
			return []rule.ConfiguredRule{{Name: "prog/two", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan(multi-prog): %v", err)
	}
	multiProgRes, err := RunPlan(multiProgPlan, RunPlanOptions{})
	if err != nil {
		t.Fatalf("RunPlan(multi-prog): %v", err)
	}
	if multiProgRes.LintedFileCount != 2 || len(multiProgRes.ExecutedRules) != 2 {
		t.Fatalf("multi-prog RunPlan: files=%d rules=%v, want 2/2", multiProgRes.LintedFileCount, multiProgRes.ExecutedRules)
	}

	// 7. Missing file panics with ErrTargetNotInProgram in LintSingleFile.
	missing := paths["a.ts"] + ".missing"
	func() {
		defer func() {
			recovered := recover()
			err, ok := recovered.(error)
			if !ok || !errors.Is(err, ErrTargetNotInProgram) || !strings.Contains(err.Error(), missing) {
				t.Fatalf("LintSingleFile panic = %v, want ErrTargetNotInProgram", recovered)
			}
		}()
		LintSingleFile(LintSingleFileOptions{
			Program: prog,
			File:    missing,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				t.Fatal("missing target should not invoke GetRulesForFile")
				return nil
			},
		})
	}()
}

func BenchmarkListenerRegistry(b *testing.B) {
	noop := func(*ast.Node) {}
	activeRegistrations := []struct {
		kind  ast.Kind
		count int
	}{
		{ast.KindIdentifier, 12},
		{ast.KindCallExpression, 10},
		{ast.KindPropertyAccessExpression, 8},
		{ast.KindBinaryExpression, 6},
		{ast.KindVariableDeclaration, 6},
		{ast.KindFunctionDeclaration, 5},
		{ast.KindArrowFunction, 5},
		{ast.KindReturnStatement, 4},
		{ast.KindIfStatement, 4},
		{ast.KindStringLiteral, 3},
		{ast.KindObjectLiteralExpression, 3},
		{ast.KindArrayLiteralExpression, 2},
		{rule.ListenerOnExit(ast.KindFunctionDeclaration), 3},
		{rule.ListenerOnExit(ast.KindArrowFunction), 3},
		{rule.ListenerOnExit(ast.KindCallExpression), 2},
		{rule.ListenerOnExit(ast.KindSourceFile), 4},
	}

	probeStream := []ast.Kind{
		ast.KindVariableStatement,
		ast.KindVariableDeclarationList,
		ast.KindVariableDeclaration,
		ast.KindIdentifier,
		rule.ListenerOnExit(ast.KindIdentifier),
		ast.KindCallExpression,
		ast.KindPropertyAccessExpression,
		ast.KindIdentifier,
		rule.ListenerOnExit(ast.KindIdentifier),
		ast.KindIdentifier,
		rule.ListenerOnExit(ast.KindIdentifier),
		rule.ListenerOnExit(ast.KindPropertyAccessExpression),
		ast.KindStringLiteral,
		rule.ListenerOnExit(ast.KindStringLiteral),
		ast.KindNumericLiteral,
		rule.ListenerOnExit(ast.KindNumericLiteral),
		rule.ListenerOnExit(ast.KindCallExpression),
		rule.ListenerOnExit(ast.KindVariableDeclaration),
		rule.ListenerOnExit(ast.KindVariableDeclarationList),
		rule.ListenerOnExit(ast.KindVariableStatement),
		ast.KindExpressionStatement,
		ast.KindBinaryExpression,
		ast.KindObjectLiteralExpression,
		ast.KindPropertyAssignment,
		ast.KindIdentifier,
		rule.ListenerOnExit(ast.KindIdentifier),
		ast.KindIdentifier,
		rule.ListenerOnExit(ast.KindIdentifier),
		rule.ListenerOnExit(ast.KindPropertyAssignment),
		rule.ListenerOnExit(ast.KindObjectLiteralExpression),
		ast.KindEqualsToken,
		rule.ListenerOnExit(ast.KindEqualsToken),
		ast.KindObjectLiteralExpression,
		rule.ListenerOnExit(ast.KindObjectLiteralExpression),
		rule.ListenerOnExit(ast.KindBinaryExpression),
		rule.ListenerOnExit(ast.KindExpressionStatement),
	}

	populate := func(r *listenerRegistry) {
		for _, reg := range activeRegistrations {
			for range reg.count {
				r.add(reg.kind, noop)
			}
		}
	}

	b.Run("Dispatch", func(b *testing.B) {
		registry := newListenerRegistry()
		populate(registry)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for _, kind := range probeStream {
				registry.run(kind, nil)
			}
		}
	})

	b.Run("ListenersSlice", func(b *testing.B) {
		registry := newListenerRegistry()
		populate(registry)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for _, kind := range probeStream {
				for _, listener := range registry.listeners(kind) {
					listener(nil)
				}
			}
		}
	})

	b.Run("FileReuse", func(b *testing.B) {
		registry := newListenerRegistry()
		populate(registry)
		registry.reset()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			populate(registry)
			for _, kind := range probeStream {
				registry.run(kind, nil)
			}
			registry.reset()
		}
	})

	b.Run("FreshShardSingleRule", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			registry := newListenerRegistry()
			registry.add(ast.KindDebuggerStatement, noop)
			for _, kind := range probeStream {
				registry.run(kind, nil)
			}
			registry.reset()
		}
	})

	b.Run("FreshShardMultiRule", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			registry := newListenerRegistry()
			populate(registry)
			for _, kind := range probeStream {
				registry.run(kind, nil)
			}
			registry.reset()
		}
	})
}
