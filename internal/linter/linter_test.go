package linter

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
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
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// noopRule returns a rule that reports on every identifier (for testing file filtering).
func noopRule() []rule.ConfiguredRule {
	return []rule.ConfiguredRule{
		{
			Name:     "test-rule",
			Severity: rule.SeverityWarning,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						ctx.ReportNode(node, rule.RuleMessage{Id: "test", Description: "test"})
					},
				}
			},
		},
	}
}

// createTestProgramWithFiles creates a TS program in a temp directory with the given files.
// Returns the program and a map of short filename -> normalized absolute path.
func createTestProgramWithFiles(t *testing.T, sourceFiles map[string]string) (*compiler.Program, map[string]string) {
	return createTestProgramWithFilesAndCompilerOptions(t, sourceFiles, "{}")
}

func createTestProgramWithFilesAndCompilerOptions(t *testing.T, sourceFiles map[string]string, compilerOptions string) (*compiler.Program, map[string]string) {
	t.Helper()

	tmpDir := t.TempDir()

	includes := make([]string, 0, len(sourceFiles))
	normalizedPaths := make(map[string]string, len(sourceFiles))
	for name, content := range sourceFiles {
		filePath := filepath.Join(tmpDir, name)
		dir := filepath.Dir(filePath)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("Failed to create directory %s: %v", dir, err)
		}
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("Failed to write %s: %v", name, err)
		}
		includes = append(includes, "./"+name)
		normalizedPaths[name] = tspath.NormalizePath(filePath)
	}

	includeJSON := `"` + strings.Join(includes, `","`) + `"`
	tsconfig := `{"compilerOptions":` + compilerOptions + `,"include":[` + includeJSON + `]}`
	if err := os.WriteFile(filepath.Join(tmpDir, "tsconfig.json"), []byte(tsconfig), 0644); err != nil {
		t.Fatalf("Failed to write tsconfig: %v", err)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	program, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("Failed to create program: %v", err)
	}

	return program, normalizedPaths
}

func TestRunLinter_PrunesSyntheticJSDocSyntax(t *testing.T) {
	program, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"input.mjs": `/** @type {Array<{ value: number | null }>} */
const annotated = value;

const asserted = /** @type {Foo} */ (bar);

/** @template {string} T */
function generic(value) { return value; }

/** @typedef {{ value: Missing }} Thing */
const typedefHost = 1;

/** @callback Handler
 * @param {string} value
 * @returns {number}
 */
const callbackHost = 1;

/** @import { Imported } from "pkg" */
const importHost = 1;

/** @overload
 * @param {string} value
 * @returns {string}
 */
function overloaded(value) { return value; }

const runtime = null;`,
	}, `{"allowJs":true,"checkJs":false}`)

	var typeReferences int
	var asExpressions int
	var fooIdentifiers int
	var barIdentifiers int
	var typeParameters int
	var jsTypeAliases int
	var jsImports int
	var functionDeclarations int
	var nullEntries int
	var nullExits int
	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{paths["input.mjs"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "jsdoc-traversal-boundary",
				Severity: rule.SeverityError,
				Run: func(rule.RuleContext) rule.RuleListeners {
					return rule.RuleListeners{
						ast.KindAsExpression: func(*ast.Node) {
							asExpressions++
						},
						ast.KindIdentifier: func(node *ast.Node) {
							switch node.Text() {
							case "Foo":
								fooIdentifiers++
							case "bar":
								barIdentifiers++
							}
						},
						ast.KindTypeReference: func(*ast.Node) {
							typeReferences++
						},
						ast.KindTypeParameter: func(*ast.Node) {
							typeParameters++
						},
						ast.KindJSTypeAliasDeclaration: func(*ast.Node) {
							jsTypeAliases++
						},
						ast.KindJSImportDeclaration: func(*ast.Node) {
							jsImports++
						},
						ast.KindFunctionDeclaration: func(*ast.Node) {
							functionDeclarations++
						},
						ast.KindNullKeyword: func(*ast.Node) {
							nullEntries++
						},
						rule.ListenerOnExit(ast.KindNullKeyword): func(*ast.Node) {
							nullExits++
						},
					}
				},
			}}
		},
	})
	_, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if typeReferences != 0 {
		t.Fatalf("JSDoc TypeReference listener calls = %d, want 0", typeReferences)
	}
	if asExpressions != 0 || fooIdentifiers != 0 || barIdentifiers != 1 {
		t.Fatalf(
			"JSDoc assertion listener calls = (%d as expressions, %d Foo identifiers, %d bar identifiers), want (0, 0, 1)",
			asExpressions,
			fooIdentifiers,
			barIdentifiers,
		)
	}
	if typeParameters != 0 || jsTypeAliases != 0 || jsImports != 0 {
		t.Fatalf(
			"JSDoc reparsed root listener calls = (%d type parameters, %d type aliases, %d imports), want all 0",
			typeParameters,
			jsTypeAliases,
			jsImports,
		)
	}
	if functionDeclarations != 2 {
		t.Fatalf("function declaration listener calls = %d, want 2 authored declarations", functionDeclarations)
	}
	if nullEntries != 1 || nullExits != 1 {
		t.Fatalf("runtime null listener calls = (%d enter, %d exit), want (1, 1)", nullEntries, nullExits)
	}
}

// tmpDirPath returns the normalized directory path for a file in normalizedPaths.
func tmpDirPath(t *testing.T, normalizedPaths map[string]string, fileName string) string {
	t.Helper()
	return tspath.GetDirectoryPath(normalizedPaths[fileName])
}

func TestRunLinter_ExecutedRules(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
	})

	result, err := runLinterPositional([]*compiler.Program{program}, true, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{Name: "rule-a", Severity: rule.SeverityWarning, Run: func(ctx rule.RuleContext) rule.RuleListeners { return nil }},
				{Name: "rule-b", Severity: rule.SeverityWarning, Run: func(ctx rule.RuleContext) rule.RuleListeners { return nil }},
			}
		},
		false, func(d rule.RuleDiagnostic) {}, nil, nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if _, ok := result.ExecutedRules["rule-a"]; !ok {
		t.Error("Expected rule-a in ExecutedRules")
	}
	if _, ok := result.ExecutedRules["rule-b"]; !ok {
		t.Error("Expected rule-b in ExecutedRules")
	}
	if len(result.ExecutedRules) != 2 {
		t.Errorf("Expected 2 executed rules, got %d", len(result.ExecutedRules))
	}
}

func TestRunLinter_DoesNotExecutePluginPlaceholderInNativePass(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})
	pluginRunCalled := false
	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{paths["a.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:               "community/example",
				IsEslintPluginRule: true,
				Run: func(rule.RuleContext) rule.RuleListeners {
					pluginRunCalled = true
					return nil
				},
			}}
		},
	})
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if pluginRunCalled {
		t.Fatal("Node-dispatched plugin placeholder executed in the native pass")
	}
	if _, ok := result.ExecutedRules["community/example"]; !ok {
		t.Fatal("plugin rule should still contribute to the run's rule count")
	}
	if result.LintedFileCount != 1 {
		t.Fatalf("plugin-only target should still count as linted, got %d", result.LintedFileCount)
	}
}

func TestRunLinter_GlobalDeclarationMetadata(t *testing.T) {
	source := "#!/usr/bin/env node\n" +
		"/*global configOn:off, inlineOn, repeated:off */\n" +
		"/*global repeated, inlineOn:off */"
	program, paths := createTestProgramWithFiles(t, map[string]string{"globals.ts": source})
	configGlobals := map[string]utils.GlobalAccess{
		"configOn":  utils.GlobalAccessWritable,
		"configOff": utils.GlobalAccessOff,
	}
	languageOptions := rule.LanguageOptions{ECMAVersion: 2020}

	var captured *rule.RuleContext
	result, err := runLinterPositional([]*compiler.Program{program}, true, []string{paths["globals.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: "capture-globals",
				Environment: &rule.RuleEnvironment{
					LanguageOptions: languageOptions,
					Globals:         configGlobals,
				},
				Severity: rule.SeverityWarning,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					captured = &ctx
					return nil
				},
			}}
		},
		false, func(rule.RuleDiagnostic) {}, nil, nil,
	)
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount != 1 || captured == nil {
		t.Fatalf("captured context = %v, linted files = %d; want one", captured != nil, result.LintedFileCount)
	}
	wantLanguageOptions := languageOptions
	wantLanguageOptions.SourceType = "module"
	if got := captured.LanguageOptions; got != wantLanguageOptions {
		t.Fatalf("RuleContext.LanguageOptions = %#v, want %#v", got, wantLanguageOptions)
	}

	for name, want := range configGlobals {
		if got := captured.Globals.ConfigOverride(name); got != want {
			t.Errorf("Globals.ConfigOverride(%q) = %v, want %v", name, got, want)
		}
	}
	if !captured.Globals.Access("Promise").IsDeclared() || captured.Globals.Access("WeakRef").IsDeclared() {
		t.Error("Globals did not retain the configured ES2020 language edition")
	}
	wantGlobals := map[string]utils.GlobalAccess{
		"configOn":  utils.GlobalAccessOff,
		"configOff": utils.GlobalAccessOff,
		"inlineOn":  utils.GlobalAccessOff,
		"repeated":  utils.GlobalAccessReadonly,
	}
	for name, want := range wantGlobals {
		if got := captured.Globals.Override(name); got != want {
			t.Errorf("Globals.Override(%q) = %v, want %v", name, got, want)
		}
	}

	wantInline := []struct {
		name      string
		access    utils.GlobalAccess
		positions []int
	}{
		{name: "configOn", access: utils.GlobalAccessOff, positions: []int{strings.Index(source, "configOn")}},
		{name: "inlineOn", access: utils.GlobalAccessOff, positions: []int{strings.Index(source, "inlineOn"), strings.LastIndex(source, "inlineOn")}},
		{name: "repeated", access: utils.GlobalAccessReadonly, positions: []int{strings.Index(source, "repeated"), strings.LastIndex(source, "repeated")}},
	}
	inlineDeclarations := captured.Globals.InlineDeclarations()
	if len(inlineDeclarations) != len(wantInline) {
		t.Fatalf("Globals.InlineDeclarations() has %d entries, want %d: %#v", len(inlineDeclarations), len(wantInline), inlineDeclarations)
	}
	for i, want := range wantInline {
		got := inlineDeclarations[i]
		if got.Name != want.name || got.Access != want.access {
			t.Errorf("InlineGlobals[%d] = (%q, %v), want (%q, %v)", i, got.Name, got.Access, want.name, want.access)
		}
		if len(got.NameRanges) != len(want.positions) {
			t.Fatalf("InlineGlobals[%d].NameRanges has %d entries, want %d", i, len(got.NameRanges), len(want.positions))
		}
		for rangeIndex, textRange := range got.NameRanges {
			wantPosition := want.positions[rangeIndex]
			if textRange.Pos() != wantPosition || source[textRange.Pos():textRange.End()] != want.name {
				t.Errorf("InlineGlobals[%d].NameRanges[%d] = %d:%d (%q), want %d:%d (%q)", i, rangeIndex, textRange.Pos(), textRange.End(), source[textRange.Pos():textRange.End()], wantPosition, wantPosition+len(want.name), want.name)
			}
		}
	}
}

func TestRunLinter_ExecutedRulesPerFile(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 2;",
	})

	// Different files get different rules — ExecutedRules should be the union.
	result, err := runLinterPositional([]*compiler.Program{program}, true, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule {
			if sf.FileName().AsString() == paths["a.ts"] {
				return []rule.ConfiguredRule{
					{Name: "only-a", Severity: rule.SeverityWarning, Run: func(ctx rule.RuleContext) rule.RuleListeners { return nil }},
				}
			}
			return []rule.ConfiguredRule{
				{Name: "only-b", Severity: rule.SeverityWarning, Run: func(ctx rule.RuleContext) rule.RuleListeners { return nil }},
			}
		},
		false, func(d rule.RuleDiagnostic) {}, nil, nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if len(result.ExecutedRules) != 2 {
		t.Errorf("Expected 2 executed rules (union), got %d", len(result.ExecutedRules))
	}
	if _, ok := result.ExecutedRules["only-a"]; !ok {
		t.Error("Expected only-a in ExecutedRules")
	}
	if _, ok := result.ExecutedRules["only-b"]; !ok {
		t.Error("Expected only-b in ExecutedRules")
	}
}

func TestRunLinter_ExecutedRulesAcrossPrograms(t *testing.T) {
	programA, pathsA := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})
	programB, pathsB := createTestProgramWithFiles(t, map[string]string{
		"b.ts": "const b = 2;",
	})

	configuredRule := func(name string) rule.ConfiguredRule {
		return rule.ConfiguredRule{
			Name:     name,
			Severity: rule.SeverityWarning,
			Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
		}
	}
	programs := wrapTestPrograms(programA, programB)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{pathsA["a.ts"]}, {pathsB["b.ts"]}},
		GetRulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
			if file.FileName().AsString() == pathsA["a.ts"] {
				return []rule.ConfiguredRule{configuredRule("shared"), configuredRule("only-a")}
			}
			return []rule.ConfiguredRule{configuredRule("shared"), configuredRule("only-b")}
		},
	})
	result, err := RunLinter(RunLinterOptions{
		LintPlan: lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount != 2 {
		t.Fatalf("LintedFileCount = %d, want 2", result.LintedFileCount)
	}
	want := map[string]struct{}{
		"shared": {},
		"only-a": {},
		"only-b": {},
	}
	if !reflect.DeepEqual(result.ExecutedRules, want) {
		t.Fatalf("ExecutedRules = %v, want %v", result.ExecutedRules, want)
	}
}

func TestRunLinter_ExecutedRulesEmpty(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
	})

	// No rules returned → ExecutedRules should be empty.
	result, err := runLinterPositional([]*compiler.Program{program}, true, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		false, func(d rule.RuleDiagnostic) {}, nil, nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if len(result.ExecutedRules) != 0 {
		t.Errorf("Expected 0 executed rules, got %d", len(result.ExecutedRules))
	}
	if result.ExecutedRules == nil {
		t.Error("ExecutedRules should be a writable, non-nil empty map")
	}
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

func TestListenerRegistryIsolationAndRuleOrderAcrossFiles(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const alpha = 1;",
		"b.ts": "const beta = 2;",
	})

	configuredListenerRule := func(kind ast.Kind, name string, severity rule.DiagnosticSeverity) rule.ConfiguredRule {
		return rule.ConfiguredRule{
			Name:     name,
			Severity: severity,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return rule.RuleListeners{
					kind: func(node *ast.Node) {
						ctx.ReportNode(node, rule.RuleMessage{Id: name, Description: name})
					},
				}
			},
		}
	}

	var diagnostics []rule.RuleDiagnostic
	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"]}},
		GetRulesForFile: func(sourceFile *ast.SourceFile) []rule.ConfiguredRule {
			if sourceFile.FileName().AsString() == paths["a.ts"] {
				return []rule.ConfiguredRule{
					configuredListenerRule(ast.KindIdentifier, "a-first", rule.SeverityWarning),
					configuredListenerRule(ast.KindIdentifier, "a-second", rule.SeverityError),
				}
			}
			return []rule.ConfiguredRule{
				configuredListenerRule(ast.KindNumericLiteral, "b-first", rule.SeverityError),
				configuredListenerRule(ast.KindNumericLiteral, "b-second", rule.SeverityWarning),
			}
		},
	})
	_, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if len(diagnostics) != 4 {
		t.Fatalf("got %d diagnostics, want exactly 4 with no listener leaking between files: %#v", len(diagnostics), diagnostics)
	}

	byFile := make(map[string][]rule.RuleDiagnostic, 2)
	for _, diagnostic := range diagnostics {
		byFile[diagnostic.FilePath] = append(byFile[diagnostic.FilePath], diagnostic)
	}
	for _, testCase := range []struct {
		path       string
		ruleNames  []string
		severities []rule.DiagnosticSeverity
	}{
		{path: paths["a.ts"], ruleNames: []string{"a-first", "a-second"}, severities: []rule.DiagnosticSeverity{rule.SeverityWarning, rule.SeverityError}},
		{path: paths["b.ts"], ruleNames: []string{"b-first", "b-second"}, severities: []rule.DiagnosticSeverity{rule.SeverityError, rule.SeverityWarning}},
	} {
		fileDiagnostics := byFile[testCase.path]
		if len(fileDiagnostics) != 2 {
			t.Fatalf("diagnostics for %s = %#v, want 2", testCase.path, fileDiagnostics)
		}
		for index, diagnostic := range fileDiagnostics {
			if diagnostic.RuleName != testCase.ruleNames[index] || diagnostic.Message.Id != testCase.ruleNames[index] || diagnostic.Severity != testCase.severities[index] {
				t.Errorf("diagnostic %d for %s = (%q, %q, %v), want (%q, %q, %v)", index, testCase.path, diagnostic.RuleName, diagnostic.Message.Id, diagnostic.Severity, testCase.ruleNames[index], testCase.ruleNames[index], testCase.severities[index])
			}
		}
	}
}

func TestRuleContextReporterPreservesDiagnosticSemantics(t *testing.T) {
	const source = "// rslint-disable-next-line reporter-semantics\nconst blocked = 0;\n  const target = 1;\n"
	program, paths := createTestProgramWithFiles(t, map[string]string{"reporter.ts": source})
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["reporter.ts"]))
	if sourceFile == nil || sourceFile.Statements == nil || len(sourceFile.Statements.Nodes) != 2 {
		t.Fatal("reporter fixture did not parse into two statements")
	}

	blockedNode := sourceFile.Statements.Nodes[0]
	targetNode := sourceFile.Statements.Nodes[1]
	nodeRange := utils.TrimNodeTextRange(sourceFile, targetNode)
	explicitRange := core.NewTextRange(nodeRange.Pos()+len("const "), nodeRange.Pos()+len("const target"))
	fix := rule.RuleFix{Text: "replacement", Range: explicitRange}
	suggestion := rule.RuleSuggestion{
		Message:  rule.RuleMessage{Id: "suggestion", Description: "suggest replacement"},
		FixesArr: []rule.RuleFix{fix},
	}
	emptyFixes := make([]rule.RuleFix, 0)
	emptySuggestions := make([]rule.RuleSuggestion, 0)
	message := func(id string) rule.RuleMessage {
		return rule.RuleMessage{Id: id, Description: "description-" + id, Data: map[string]string{"id": id}}
	}

	var diagnostics []rule.RuleDiagnostic
	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{paths["reporter.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "reporter-semantics",
				Severity: rule.SeverityWarning,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					ctx.ReportNode(blockedNode, message("disabled"))
					ctx.ReportRange(explicitRange, message("range"))
					ctx.ReportRangeWithDeferredFixes(explicitRange, message("range-fixes"), func() []rule.RuleFix {
						return []rule.RuleFix{fix}
					})
					ctx.ReportRangeWithDeferredSuggestions(explicitRange, message("range-suggestions"), func() []rule.RuleSuggestion {
						return []rule.RuleSuggestion{suggestion}
					})
					ctx.ReportRangeWithDeferredFixesAndSuggestions(
						explicitRange,
						message("range-combined"),
						func() []rule.RuleFix { return []rule.RuleFix{fix} },
						func() []rule.RuleSuggestion { return []rule.RuleSuggestion{suggestion} },
					)
					ctx.ReportRangeWithDeferredFixesAndSuggestions(
						explicitRange,
						message("range-empty-combined"),
						func() []rule.RuleFix { return emptyFixes },
						func() []rule.RuleSuggestion { return emptySuggestions },
					)
					ctx.ReportNode(targetNode, message("node"))
					ctx.ReportNodeWithDeferredFixes(targetNode, message("node-empty-fixes"), func() []rule.RuleFix {
						return emptyFixes
					})
					ctx.ReportNodeWithDeferredSuggestions(targetNode, message("node-empty-suggestions"), func() []rule.RuleSuggestion {
						return emptySuggestions
					})
					ctx.ReportNodeWithDeferredFixesAndSuggestions(
						targetNode,
						message("node-empty-combined"),
						func() []rule.RuleFix { return nil },
						func() []rule.RuleSuggestion { return nil },
					)
					return nil
				},
			}}
		},
	})
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount != 1 {
		t.Fatalf("LintedFileCount = %d, want 1", result.LintedFileCount)
	}

	type expectation struct {
		id             string
		textRange      core.TextRange
		hasFixes       bool
		fixes          []rule.RuleFix
		hasSuggestions bool
		suggestions    []rule.RuleSuggestion
	}
	expected := []expectation{
		{id: "range", textRange: explicitRange},
		{id: "range-fixes", textRange: explicitRange, hasFixes: true, fixes: []rule.RuleFix{fix}},
		{id: "range-suggestions", textRange: explicitRange, hasSuggestions: true, suggestions: []rule.RuleSuggestion{suggestion}},
		{id: "range-combined", textRange: explicitRange, hasFixes: true, fixes: []rule.RuleFix{fix}, hasSuggestions: true, suggestions: []rule.RuleSuggestion{suggestion}},
		{id: "range-empty-combined", textRange: explicitRange},
		{id: "node", textRange: nodeRange},
		{id: "node-empty-fixes", textRange: nodeRange},
		{id: "node-empty-suggestions", textRange: nodeRange},
		{id: "node-empty-combined", textRange: nodeRange},
	}
	if len(diagnostics) != len(expected) {
		t.Fatalf("got %d diagnostics, want %d (disabled report must be suppressed)", len(diagnostics), len(expected))
	}
	for index, want := range expected {
		got := diagnostics[index]
		if got.RuleName != "reporter-semantics" || got.Severity != rule.SeverityWarning {
			t.Errorf("diagnostic %d metadata = (%q, %v), want (reporter-semantics, warning)", index, got.RuleName, got.Severity)
		}
		if got.SourceFile != sourceFile || got.FilePath != paths["reporter.ts"] {
			t.Errorf("diagnostic %d source = (%v, %q), want fixture source and %q", index, got.SourceFile == sourceFile, got.FilePath, paths["reporter.ts"])
		}
		if got.Range != want.textRange {
			t.Errorf("diagnostic %d range = %v, want %v", index, got.Range, want.textRange)
		}
		if !reflect.DeepEqual(got.Message, message(want.id)) {
			t.Errorf("diagnostic %d message = %#v, want %#v", index, got.Message, message(want.id))
		}
		if (got.FixesPtr != nil) != want.hasFixes {
			t.Errorf("diagnostic %d FixesPtr presence = %v, want %v", index, got.FixesPtr != nil, want.hasFixes)
		} else if want.hasFixes && !reflect.DeepEqual(*got.FixesPtr, want.fixes) {
			t.Errorf("diagnostic %d fixes = %#v, want %#v", index, *got.FixesPtr, want.fixes)
		}
		if (got.Suggestions != nil) != want.hasSuggestions {
			t.Errorf("diagnostic %d Suggestions presence = %v, want %v", index, got.Suggestions != nil, want.hasSuggestions)
		} else if want.hasSuggestions && !reflect.DeepEqual(*got.Suggestions, want.suggestions) {
			t.Errorf("diagnostic %d suggestions = %#v, want %#v", index, *got.Suggestions, want.suggestions)
		}
		if got.Origin != rule.DiagnosticOriginLint || got.PreFormatted {
			t.Errorf("diagnostic %d origin/preformatted = (%v, %v), want lint/false", index, got.Origin, got.PreFormatted)
		}
	}
}

type linterFileCacheTestKey struct{}

func TestRunLinterCachesOncePerFileAcrossRules(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"first.test.ts":  `test("first", () => {});`,
		"second.test.ts": `test("second", () => {});`,
	})
	values := make(map[string][]*int)
	builds := make(map[string]int)

	makeRule := func(name string) rule.ConfiguredRule {
		return rule.ConfiguredRule{
			Name:     name,
			Severity: rule.SeverityWarning,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				fileName := ctx.SourceFile.FileName().AsString()
				value := rule.CachedByFile(ctx, linterFileCacheTestKey{}, func() *int {
					builds[fileName]++
					return new(int)
				})
				values[fileName] = append(values[fileName], value)
				return rule.RuleListeners{}
			},
		}
	}

	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:       programs,
		SingleThreaded: true,
		TargetsByProgram: [][]string{{
			paths["first.test.ts"],
			paths["second.test.ts"],
		}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{makeRule("first-rule"), makeRule("second-rule")}
		},
	})
	_, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer:       rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}

	first := values[paths["first.test.ts"]]
	second := values[paths["second.test.ts"]]
	if builds[paths["first.test.ts"]] != 1 || len(first) != 2 || first[0] != first[1] {
		t.Fatalf("first file built %d times with values %#v", builds[paths["first.test.ts"]], first)
	}
	if builds[paths["second.test.ts"]] != 1 || len(second) != 2 || second[0] != second[1] {
		t.Fatalf("second file built %d times with values %#v", builds[paths["second.test.ts"]], second)
	}
	if first[0] == second[0] {
		t.Fatal("different files shared a cached value")
	}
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

func BenchmarkRunPipelineSingleDocument(b *testing.B) {
	root := tspath.NormalizePath(b.TempDir())
	path := tspath.ResolvePath(root, "input.ts")
	configured := rule.ConfiguredRule{
		Name:     "no-debugger",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				ast.KindDebuggerStatement: func(node *ast.Node) {
					ctx.ReportNode(node, rule.RuleMessage{
						Id:          "unexpected",
						Description: "Unexpected 'debugger' statement.",
					})
				},
			}
		},
	}
	generation := pipelineTestGeneration(b, root, path, "debugger;\n", []rule.ConfiguredRule{configured}, nil)
	presentation := &pipelineProgressiveDiagnostics{}
	request := NewProgressiveLintRequest(
		pipelineTestProvider(generation, nil),
		ArtifactDemand{Native: rule.EditDemandAll, Plugin: rule.EditDemandAll},
		presentation,
	)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := RunPipeline(ctx, request); err != nil {
			b.Fatal(err)
		}
	}
	if len(presentation.baseline) != 1 || presentation.baseline[0].RuleName != "no-debugger" {
		b.Fatalf("wrong native diagnostics: %v", presentation.baseline)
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

func TestRunLinter_JSDocTypeCastsAcrossTraversalModes(t *testing.T) {
	const jsSource = `
const a = /** @type {Foo} */ (bar);
const b = /** @satisfies {Bar} */ (baz);
const c = /** @type {Outer} */ (/** @type {Inner} */ (qux));
({ x: /** @type {PatType} */ (target) } = src);
`
	const tsSource = `
const a = (bar as Foo);
const b = (baz satisfies Bar);
`

	modes := []struct {
		name    string
		addExit bool
	}{
		{name: "enter-only"},
		{name: "enter-and-exit", addExit: true},
	}

	for _, fileName := range []string{"input.js", "input.jsx", "input.mjs"} {
		for _, mode := range modes {
			t.Run(fileName+"/"+mode.name, func(t *testing.T) {
				program, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
					fileName: jsSource,
				}, `{"allowJs":true,"jsx":"preserve"}`)
				var asCount, satCount, identEnter, identExit int
				seenNames := make(map[string]int)
				programs := wrapTestPrograms(program)
				plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
					Programs:         programs,
					TargetsByProgram: [][]string{{paths[fileName]}},
					SingleThreaded:   true,
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:     "jsdoc-mode-check",
							Severity: rule.SeverityError,
							Run: func(rule.RuleContext) rule.RuleListeners {
								listeners := rule.RuleListeners{
									ast.KindAsExpression:        func(*ast.Node) { asCount++ },
									ast.KindSatisfiesExpression: func(*ast.Node) { satCount++ },
									ast.KindIdentifier: func(n *ast.Node) {
										identEnter++
										seenNames[n.Text()]++
									},
								}
								if mode.addExit {
									listeners[rule.ListenerOnExit(ast.KindIdentifier)] = func(*ast.Node) { identExit++ }
								}
								return listeners
							},
						}}
					},
				})
				if _, err := RunLinter(RunLinterOptions{SingleThreaded: true, LintPlan: plan}); err != nil {
					t.Fatalf("RunLinter: %v", err)
				}
				if asCount != 0 || satCount != 0 {
					t.Fatalf("JSDoc cast wrappers leaked: as=%d satisfies=%d", asCount, satCount)
				}
				for _, synthetic := range []string{"Foo", "Bar", "Outer", "Inner", "PatType"} {
					if seenNames[synthetic] != 0 {
						t.Errorf("synthetic JSDoc type identifier %q visited %d times, want 0", synthetic, seenNames[synthetic])
					}
				}
				for _, runtimeIdent := range []string{"bar", "baz", "qux", "target", "src"} {
					if seenNames[runtimeIdent] != 1 {
						t.Errorf("runtime identifier %q visited %d times, want 1", runtimeIdent, seenNames[runtimeIdent])
					}
				}
				if mode.addExit && identExit != identEnter {
					t.Errorf("identExit=%d != identEnter=%d", identExit, identEnter)
				}
			})
		}
	}

	// Verify TypeScript files retain authored `as` and `satisfies` expressions.
	for _, mode := range modes {
		t.Run("input.ts/"+mode.name, func(t *testing.T) {
			program, paths := createTestProgramWithFiles(t, map[string]string{"input.ts": tsSource})
			var asCount, satCount, parenCount int
			programs := wrapTestPrograms(program)
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         programs,
				TargetsByProgram: [][]string{{paths["input.ts"]}},
				SingleThreaded:   true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     "ts-assert-check",
						Severity: rule.SeverityError,
						Run: func(rule.RuleContext) rule.RuleListeners {
							listeners := rule.RuleListeners{
								ast.KindAsExpression:            func(*ast.Node) { asCount++ },
								ast.KindSatisfiesExpression:     func(*ast.Node) { satCount++ },
								ast.KindParenthesizedExpression: func(*ast.Node) { parenCount++ },
							}
							if mode.addExit {
								listeners[rule.ListenerOnExit(ast.KindAsExpression)] = func(*ast.Node) {}
							}
							return listeners
						},
					}}
				},
			})
			if _, err := RunLinter(RunLinterOptions{SingleThreaded: true, LintPlan: plan}); err != nil {
				t.Fatalf("RunLinter: %v", err)
			}
			if asCount != 1 || satCount != 1 || parenCount != 2 {
				t.Fatalf("TS expression visits = (as=%d, satisfies=%d, paren=%d), want (1, 1, 2)", asCount, satCount, parenCount)
			}
		})
	}
}

func TestRunLinter_LazyGlobalsAndExportedInParallel(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)

	fileCount := minCheckerFreeFilesPerLintWorker * 2
	files := make(map[string]string, fileCount)
	names := make([]string, fileCount)
	for i := range fileCount {
		name := fmt.Sprintf("file-%03d.ts", i)
		names[i] = name
		files[name] = fmt.Sprintf(
			"/* global g%d:writable */\n/* exported e%d */\nconst e%d = g%d;\n", i, i, i, i,
		)
	}
	program, paths := createTestProgramWithFilesAndCompilerOptions(t, files, `{"noLib":true}`)
	sourceFiles := make([]*ast.SourceFile, 0, fileCount)
	for _, name := range names {
		file := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths[name]))
		if file == nil {
			t.Fatalf("fixture Program did not contain %s", name)
		}
		sourceFiles = append(sourceFiles, file)
	}
	programs := testPrograms(mustSourceOnlyTestProgram(t, program, sourceFiles))
	targets := make([]string, len(sourceFiles))
	for i, file := range sourceFiles {
		targets[i] = file.FileName().AsString()
	}

	release := make(chan struct{})
	twoActive := make(chan struct{})
	var active atomic.Int32
	var signaled atomic.Bool

	var mu sync.Mutex
	observedGlobals := make(map[string]rule.GlobalAccess, fileCount)
	observedForeignGlobals := make(map[string]rule.GlobalAccess, fileCount)
	observedExported := make(map[string]bool, fileCount)
	observedForeignExported := make(map[string]bool, fileCount)

	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{targets},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:     "no-inline-access",
					Severity: rule.SeverityWarning,
					Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
				},
				{
					Name:     "read-inline-directives",
					Severity: rule.SeverityWarning,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return rule.RuleListeners{
							ast.KindIdentifier: func(node *ast.Node) {
								if active.Add(1) >= 2 && signaled.CompareAndSwap(false, true) {
									close(twoActive)
								}
								<-release
								defer active.Add(-1)

								name := node.Text()
								if strings.HasPrefix(name, "g") {
									var idx int
									if _, err := fmt.Sscanf(name, "g%d", &idx); err == nil {
										access := ctx.Globals.Access(name)
										foreign := ctx.Globals.Access(fmt.Sprintf("g%d", (idx+1)%fileCount))
										mu.Lock()
										observedGlobals[name] = access
										observedForeignGlobals[name] = foreign
										mu.Unlock()
									}
								}
								if strings.HasPrefix(name, "e") {
									var idx int
									if _, err := fmt.Sscanf(name, "e%d", &idx); err == nil {
										exp := ctx.Exported.Has(name)
										foreign := ctx.Exported.Has(fmt.Sprintf("e%d", (idx+1)%fileCount))
										mu.Lock()
										observedExported[name] = exp
										observedForeignExported[name] = foreign
										mu.Unlock()
									}
								}
							},
						}
					},
				},
			}
		},
	})

	type outcome struct {
		result *LintResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := RunLinter(RunLinterOptions{LintPlan: plan})
		done <- outcome{result: result, err: err}
	}()

	select {
	case <-twoActive:
		close(release)
	case <-time.After(5 * time.Second):
		close(release)
		res := <-done
		if res.err != nil {
			t.Fatalf("RunLinter: %v", res.err)
		}
		t.Fatal("checker-free files did not overlap across workers")
	}

	res := <-done
	if res.err != nil {
		t.Fatalf("RunLinter: %v", res.err)
	}
	if res.result.LintedFileCount != int32(fileCount) {
		t.Fatalf("LintedFileCount = %d, want %d", res.result.LintedFileCount, fileCount)
	}
	for i := range fileCount {
		gName := fmt.Sprintf("g%d", i)
		eName := fmt.Sprintf("e%d", i)
		if observedGlobals[gName] != rule.GlobalAccessWritable {
			t.Errorf("observedGlobals[%q] = %v, want writable", gName, observedGlobals[gName])
		}
		if observedForeignGlobals[gName] != rule.GlobalAccessUnset {
			t.Errorf("observedForeignGlobals[%q] = %v, want unset", gName, observedForeignGlobals[gName])
		}
		if !observedExported[eName] {
			t.Errorf("observedExported[%q] = false, want true", eName)
		}
		if observedForeignExported[eName] {
			t.Errorf("observedForeignExported[%q] = true, want false", eName)
		}
	}
}

func TestRunLinter_EndOfFileExitOrderAcrossTraversalModes(t *testing.T) {
	files := map[string]string{
		"code.ts":     "const a = 1; ({ b } = obj);",
		"empty.ts":    "",
		"comments.ts": "// only comments\n",
	}
	modes := []struct {
		name           string
		addIdentExit   bool
		wantIdentExits bool
	}{
		{name: "enter-only-with-eof-exit"},
		{name: "enter-and-ident-exit", addIdentExit: true, wantIdentExits: true},
	}

	program, paths := createTestProgramWithFiles(t, files)
	programs := wrapTestPrograms(program)
	for _, fileName := range []string{"code.ts", "empty.ts", "comments.ts"} {
		for _, mode := range modes {
			t.Run(fileName+"/"+mode.name, func(t *testing.T) {
				var events []string
				var eofEnterNode, eofExitNode *ast.Node
				plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
					Programs:         programs,
					TargetsByProgram: [][]string{{paths[fileName]}},
					SingleThreaded:   true,
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{
							{
								Name:     "eof-order-first",
								Severity: rule.SeverityError,
								Run: func(rule.RuleContext) rule.RuleListeners {
									listeners := rule.RuleListeners{
										ast.KindIdentifier: func(node *ast.Node) {
											events = append(events, "ident:enter:"+node.Text())
										},
										ast.KindEndOfFile: func(node *ast.Node) {
											eofEnterNode = node
											events = append(events, "eof:enter:1")
										},
										rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
											eofExitNode = node
											events = append(events, "eof:exit:1")
										},
									}
									if mode.addIdentExit {
										listeners[rule.ListenerOnExit(ast.KindIdentifier)] = func(node *ast.Node) {
											events = append(events, "ident:exit:"+node.Text())
										}
									}
									return listeners
								},
							},
							{
								Name:     "eof-order-second",
								Severity: rule.SeverityError,
								Run: func(rule.RuleContext) rule.RuleListeners {
									return rule.RuleListeners{
										ast.KindEndOfFile: func(*ast.Node) {
											events = append(events, "eof:enter:2")
										},
										rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
											events = append(events, "eof:exit:2")
										},
									}
								},
							},
						}
					},
				})
				if _, err := RunLinter(RunLinterOptions{SingleThreaded: true, LintPlan: plan}); err != nil {
					t.Fatalf("RunLinter: %v", err)
				}
				sf := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths[fileName]))
				if eofEnterNode != sf.EndOfFileToken || eofExitNode != sf.EndOfFileToken {
					t.Fatalf("EOF listener nodes = (%p, %p), want EndOfFileToken %p", eofEnterNode, eofExitNode, sf.EndOfFileToken)
				}
				if len(events) < 4 {
					t.Fatalf("events = %v, want at least 4 EOF enter/exit events", events)
				}
				eofTail := events[len(events)-4:]
				wantTail := []string{"eof:enter:1", "eof:enter:2", "eof:exit:1", "eof:exit:2"}
				if !reflect.DeepEqual(eofTail, wantTail) {
					t.Fatalf("EOF tail = %v, want %v (all events: %v)", eofTail, wantTail, events)
				}
				// Ensure EOF exit listeners never fired more than once.
				exit1Count, exit2Count := 0, 0
				for _, ev := range events {
					if ev == "eof:exit:1" {
						exit1Count++
					}
					if ev == "eof:exit:2" {
						exit2Count++
					}
				}
				if exit1Count != 1 || exit2Count != 1 {
					t.Fatalf("EOF exit counts = (%d, %d), want (1, 1); events = %v", exit1Count, exit2Count, events)
				}
			})
		}
	}
}

func runListenerTraversalTestForFile(t *testing.T, fileName, compilerOptions, source string, listeners rule.RuleListeners) {
	t.Helper()

	program, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{fileName: source}, compilerOptions)
	programs := wrapTestPrograms(program)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		SingleThreaded:   true,
		TargetsByProgram: [][]string{{paths[fileName]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "listener-traversal",
				Severity: rule.SeverityWarning,
				Run: func(rule.RuleContext) rule.RuleListeners {
					return listeners
				},
			}}
		},
	})
	_, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
}

func TestSimpleVisitorASTWalkerJSTSAndExitParity(t *testing.T) {
	t.Run("TS enter-only and exit", func(t *testing.T) {
		source := `/** @type {number} */ const v = (x as number);`
		var enterOnly []string
		var eofExited bool
		runListenerTraversalTestForFile(t, "input.ts", "{}", source, rule.RuleListeners{
			ast.KindParenthesizedExpression: func(*ast.Node) { enterOnly = append(enterOnly, "paren") },
			ast.KindAsExpression:            func(*ast.Node) { enterOnly = append(enterOnly, "as") },
			ast.KindIdentifier:              func(n *ast.Node) { enterOnly = append(enterOnly, "id:"+n.AsIdentifier().Text) },
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				eofExited = true
			},
		})
		wantEnter := []string{"id:v", "paren", "as", "id:x"}
		if !reflect.DeepEqual(enterOnly, wantEnter) {
			t.Fatalf("TS enter-only events = %#v, want %#v", enterOnly, wantEnter)
		}
		if !eofExited {
			t.Fatal("TS enter-only did not dispatch EndOfFile exit listener")
		}

		var withExit []string
		runListenerTraversalTestForFile(t, "input.ts", "{}", source, rule.RuleListeners{
			ast.KindParenthesizedExpression:                      func(*ast.Node) { withExit = append(withExit, "paren:enter") },
			rule.ListenerOnExit(ast.KindParenthesizedExpression): func(*ast.Node) { withExit = append(withExit, "paren:exit") },
			ast.KindAsExpression:                                 func(*ast.Node) { withExit = append(withExit, "as:enter") },
			rule.ListenerOnExit(ast.KindAsExpression):            func(*ast.Node) { withExit = append(withExit, "as:exit") },
			ast.KindIdentifier:                                   func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":enter") },
			rule.ListenerOnExit(ast.KindIdentifier):              func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":exit") },
		})
		wantExit := []string{
			"id:v:enter", "id:v:exit",
			"paren:enter", "as:enter", "id:x:enter", "id:x:exit", "as:exit", "paren:exit",
		}
		if !reflect.DeepEqual(withExit, wantExit) {
			t.Fatalf("TS with-exit events = %#v, want %#v", withExit, wantExit)
		}
	})

	t.Run("JS enter-only and exit unwraps JSDoc type casts", func(t *testing.T) {
		source := `const v = /** @type {number} */ (x);`
		var enterOnly []string
		runListenerTraversalTestForFile(t, "input.js", `{"allowJs":true,"checkJs":true}`, source, rule.RuleListeners{
			ast.KindParenthesizedExpression: func(*ast.Node) { enterOnly = append(enterOnly, "paren") },
			ast.KindIdentifier:              func(n *ast.Node) { enterOnly = append(enterOnly, "id:"+n.AsIdentifier().Text) },
		})
		wantEnter := []string{"id:v", "id:x"}
		if !reflect.DeepEqual(enterOnly, wantEnter) {
			t.Fatalf("JS enter-only events = %#v, want %#v", enterOnly, wantEnter)
		}

		var withExit []string
		runListenerTraversalTestForFile(t, "input.js", `{"allowJs":true,"checkJs":true}`, source, rule.RuleListeners{
			ast.KindParenthesizedExpression:                      func(*ast.Node) { withExit = append(withExit, "paren:enter") },
			rule.ListenerOnExit(ast.KindParenthesizedExpression): func(*ast.Node) { withExit = append(withExit, "paren:exit") },
			ast.KindIdentifier:                                   func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":enter") },
			rule.ListenerOnExit(ast.KindIdentifier):              func(n *ast.Node) { withExit = append(withExit, "id:"+n.AsIdentifier().Text+":exit") },
		})
		wantExit := []string{"id:v:enter", "id:v:exit", "id:x:enter", "id:x:exit"}
		if !reflect.DeepEqual(withExit, wantExit) {
			t.Fatalf("JS with-exit events = %#v, want %#v", withExit, wantExit)
		}
	})
}

func TestMergeObservationUnitsPreallocationAndSinglePartTransfer(t *testing.T) {
	t.Run("single non-empty part among multiple parts transfers without copying", func(t *testing.T) {
		diags := []rule.RuleDiagnostic{
			{RuleName: "r1", FilePath: "/repo/a.ts"},
			{RuleName: "r2", FilePath: "/repo/b.ts"},
		}
		parts := []observationUnitExecution{
			{native: nativeObservationUnit{lint: &LintResult{LintedFileCount: 1}}},
			{native: nativeObservationUnit{diagnostics: diags, lint: &LintResult{LintedFileCount: 2}}},
			{native: nativeObservationUnit{lint: &LintResult{LintedFileCount: 3}}},
		}
		merged, err := mergeObservationUnits(parts, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(merged.observation.Native.Diagnostics) != 2 {
			t.Fatalf("diagnostics len = %d, want 2", len(merged.observation.Native.Diagnostics))
		}
		if &merged.observation.Native.Diagnostics[0] != &diags[0] {
			t.Fatal("single non-empty diagnostics slice was unnecessarily copied")
		}
		if merged.observation.Native.Lint.LintedFileCount != 6 {
			t.Fatalf("LintedFileCount = %d, want 6", merged.observation.Native.Lint.LintedFileCount)
		}
	})

	t.Run("multiple non-empty parts preserve syntax-before-native order", func(t *testing.T) {
		parts := []observationUnitExecution{
			{
				native: nativeObservationUnit{
					syntacticDiagnostics: []rule.RuleDiagnostic{{RuleName: "syn-1"}},
					diagnostics:          []rule.RuleDiagnostic{{RuleName: "nat-1"}},
					files:                []LintedFile{{Path: "/repo/a.ts"}},
					lint:                 &LintResult{LintedFileCount: 1, ExecutedRules: map[string]struct{}{"r1": {}}},
				},
			},
			{
				native: nativeObservationUnit{
					syntacticDiagnostics: []rule.RuleDiagnostic{{RuleName: "syn-2"}},
					diagnostics:          []rule.RuleDiagnostic{{RuleName: "nat-2"}, {RuleName: "nat-3"}},
					files:                []LintedFile{{Path: "/repo/b.ts"}},
					lint:                 &LintResult{LintedFileCount: 1, ExecutedRules: map[string]struct{}{"r2": {}}},
				},
			},
		}
		merged, err := mergeObservationUnits(parts, 1)
		if err != nil {
			t.Fatal(err)
		}
		var gotNames []string
		for _, d := range merged.observation.Native.Diagnostics {
			gotNames = append(gotNames, d.RuleName)
		}
		wantNames := []string{"syn-1", "syn-2", "nat-1", "nat-2", "nat-3"}
		if !reflect.DeepEqual(gotNames, wantNames) {
			t.Fatalf("merged diagnostics = %v, want %v", gotNames, wantNames)
		}
		if len(merged.observation.Native.Files) != 2 {
			t.Fatalf("merged files = %d, want 2", len(merged.observation.Native.Files))
		}
	})
}

func TestCompleteAndTakeCompleteDiagnostics(t *testing.T) {
	t.Run("progressive returns false without mutating", func(t *testing.T) {
		obs := ObservationResult{
			Native:     NativeObservation{Diagnostics: []rule.RuleDiagnostic{{RuleName: "n1"}}},
			pluginKind: pluginObservationProgressive,
		}
		if got, ok := obs.CompleteDiagnostics(); ok || got != nil {
			t.Fatalf("CompleteDiagnostics = (%v, %v), want (nil, false)", got, ok)
		}
		if got, ok := obs.TakeCompleteDiagnostics(); ok || got != nil {
			t.Fatalf("TakeCompleteDiagnostics = (%v, %v), want (nil, false)", got, ok)
		}
		if len(obs.Native.Diagnostics) != 1 {
			t.Fatal("TakeCompleteDiagnostics mutated progressive observation")
		}
	})

	t.Run("empty returns nil slice", func(t *testing.T) {
		obs := ObservationResult{pluginKind: pluginObservationJoined}
		if got, ok := obs.CompleteDiagnostics(); !ok || got != nil {
			t.Fatalf("CompleteDiagnostics = (%v, %v), want (nil, true)", got, ok)
		}
		if got, ok := obs.TakeCompleteDiagnostics(); !ok || got != nil {
			t.Fatalf("TakeCompleteDiagnostics = (%v, %v), want (nil, true)", got, ok)
		}
	})

	t.Run("native-only transfers without cloning", func(t *testing.T) {
		native := []rule.RuleDiagnostic{{RuleName: "n1"}, {RuleName: "n2"}}
		obs := ObservationResult{
			Native:     NativeObservation{Diagnostics: native},
			pluginKind: pluginObservationNone,
		}
		cloned, ok := obs.CompleteDiagnostics()
		if !ok || len(cloned) != 2 || &cloned[0] == &native[0] {
			t.Fatal("CompleteDiagnostics must return a fresh slice")
		}
		taken, ok := obs.TakeCompleteDiagnostics()
		if !ok || len(taken) != 2 || &taken[0] != &native[0] {
			t.Fatal("TakeCompleteDiagnostics did not transfer native slice ownership")
		}
		if obs.Native.Diagnostics != nil {
			t.Fatal("TakeCompleteDiagnostics did not clear Native.Diagnostics")
		}
	})

	t.Run("native and plugin combined in order", func(t *testing.T) {
		obs := ObservationResult{
			Native:     NativeObservation{Diagnostics: []rule.RuleDiagnostic{{RuleName: "n1"}}},
			pluginKind: pluginObservationJoined,
			pluginOutcome: EslintPluginDispatchOutcome{
				Diagnostics: []rule.RuleDiagnostic{{RuleName: "p1"}, {RuleName: "p2"}},
			},
		}
		cloned, ok := obs.CompleteDiagnostics()
		if !ok || len(cloned) != 3 || cloned[0].RuleName != "n1" || cloned[1].RuleName != "p1" || cloned[2].RuleName != "p2" {
			t.Fatalf("CompleteDiagnostics = %+v, %v", cloned, ok)
		}
		taken, ok := obs.TakeCompleteDiagnostics()
		if !ok || len(taken) != 3 || taken[0].RuleName != "n1" || taken[1].RuleName != "p1" || taken[2].RuleName != "p2" {
			t.Fatalf("TakeCompleteDiagnostics = %+v, %v", taken, ok)
		}
		if obs.Native.Diagnostics != nil || obs.pluginOutcome.Diagnostics != nil {
			t.Fatal("TakeCompleteDiagnostics did not clear observation diagnostic slices")
		}
	})
}

func TestShardDiagnosticBufferCachesDetachedSource(t *testing.T) {
	prog, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"a.ts": "const a = 1;\n",
		"b.ts": "const b = 2;\n",
	}, "{}")
	wrapped := wrapTestPrograms(prog)[0]
	sfA := wrapped.GetSourceFile(tspath.NormalizePath(paths["a.ts"]))
	sfB := wrapped.GetSourceFile(tspath.NormalizePath(paths["b.ts"]))

	collector := &diagnosticCollector{detachSource: true}
	buf := shardDiagnosticBuffer{collector: collector}
	consumer := buf.consumer(rule.EditDemandNone)

	consumer.Report(rule.RuleDiagnostic{RuleName: "r1", SourceFile: sfA, FilePath: paths["a.ts"]})
	consumer.Report(rule.RuleDiagnostic{RuleName: "r2", SourceFile: sfA, FilePath: paths["a.ts"]})
	consumer.Report(rule.RuleDiagnostic{RuleName: "r3", SourceFile: sfB, FilePath: paths["b.ts"]})
	if buf.detacher.lastSource != sfB {
		t.Fatal("shardDiagnosticBuffer did not update lastSource cache on file switch")
	}
	buf.flush()
	if buf.detacher.lastSource != nil || buf.detacher.lastText != nil {
		t.Fatal("flush did not release cached AST SourceFile reference")
	}

	got := collector.take()
	if len(got) != 3 {
		t.Fatalf("collected diagnostics = %d, want 3", len(got))
	}
	tsA1, okA1 := got[0].SourceFile.(*textSourceFile)
	tsA2, okA2 := got[1].SourceFile.(*textSourceFile)
	tsB, okB := got[2].SourceFile.(*textSourceFile)
	if !okA1 || !okA2 || !okB {
		t.Fatalf("expected all buffered diagnostics to detach to *textSourceFile")
	}
	if tsA1 != tsA2 {
		t.Fatal("consecutive diagnostics from same file did not reuse cached *textSourceFile")
	}
	if tsB == tsA1 || tsB.Text() != sfB.Text() {
		t.Fatal("second file did not detach to its own *textSourceFile")
	}
	// Already-detached *textSourceFile returns itself via fast path.
	if diagnosticTextSource(tsA1) != tsA1 {
		t.Fatal("diagnosticTextSource did not return already-detached *textSourceFile verbatim")
	}
}

func TestListenerRegistryEOFOnlyWalkSkip(t *testing.T) {
	t.Run("isOnlyEOF classification", func(t *testing.T) {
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
	})

	t.Run("EOF-only rules dispatch EndOfFileToken in registration order", func(t *testing.T) {
		prog, paths := createTestProgramWithFiles(t, map[string]string{
			"eof.ts": "export const alpha = 1;\nexport function f(x: number) { return x + alpha; }\n",
		})
		var calls []string
		var gotKinds []ast.Kind
		makeEOFRule := func(name string) rule.ConfiguredRule {
			return rule.ConfiguredRule{
				Name:     name,
				Severity: rule.SeverityWarning,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return rule.RuleListeners{
						rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
							calls = append(calls, name)
							gotKinds = append(gotKinds, node.Kind)
							ctx.ReportNode(node, rule.RuleMessage{Id: name, Description: name})
						},
					}
				},
			}
		}
		var diagnostics []rule.RuleDiagnostic
		wrapped := wrapTestPrograms(prog)
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         wrapped,
			SingleThreaded:   true,
			TargetsByProgram: [][]string{{paths["eof.ts"]}},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{makeEOFRule("eof-first"), makeEOFRule("eof-second")}
			},
		})
		_, err := RunLinter(RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       plan,
			Consumer: rule.DiagnosticConsumer{
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if !reflect.DeepEqual(calls, []string{"eof-first", "eof-second"}) {
			t.Fatalf("EOF listener call order = %v, want [eof-first eof-second]", calls)
		}
		if !reflect.DeepEqual(gotKinds, []ast.Kind{ast.KindEndOfFile, ast.KindEndOfFile}) {
			t.Fatalf("EOF listener node kinds = %v, want [KindEndOfFile KindEndOfFile]", gotKinds)
		}
		if len(diagnostics) != 2 || diagnostics[0].RuleName != "eof-first" || diagnostics[1].RuleName != "eof-second" {
			t.Fatalf("unexpected diagnostics = %+v", diagnostics)
		}
	})

	t.Run("EOF enter-only and enter+exit dispatch enter before exit on EndOfFileToken", func(t *testing.T) {
		prog, paths := createTestProgramWithFiles(t, map[string]string{
			"eof-both.ts": "export const beta = 2;\n",
		})
		wrapped := wrapTestPrograms(prog)
		for _, tc := range []struct {
			name      string
			wantCalls []string
			rules     func(record func(string)) []rule.ConfiguredRule
		}{
			{
				name:      "enter-only",
				wantCalls: []string{"enter-1", "enter-2"},
				rules: func(record func(string)) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{
						{
							Name:     "enter-1",
							Severity: rule.SeverityWarning,
							Run: func(rule.RuleContext) rule.RuleListeners {
								return rule.RuleListeners{
									ast.KindEndOfFile: func(node *ast.Node) {
										if node.Kind != ast.KindEndOfFile {
											t.Errorf("got kind %v, want KindEndOfFile", node.Kind)
										}
										record("enter-1")
									},
								}
							},
						},
						{
							Name:     "enter-2",
							Severity: rule.SeverityWarning,
							Run: func(rule.RuleContext) rule.RuleListeners {
								return rule.RuleListeners{
									ast.KindEndOfFile: func(*ast.Node) { record("enter-2") },
								}
							},
						},
					}
				},
			},
			{
				name:      "enter+exit",
				wantCalls: []string{"enter", "exit"},
				rules: func(record func(string)) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{
						{
							Name:     "exit-registered-first",
							Severity: rule.SeverityWarning,
							Run: func(rule.RuleContext) rule.RuleListeners {
								return rule.RuleListeners{
									rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) { record("exit") },
								}
							},
						},
						{
							Name:     "enter-registered-second",
							Severity: rule.SeverityWarning,
							Run: func(rule.RuleContext) rule.RuleListeners {
								return rule.RuleListeners{
									ast.KindEndOfFile: func(*ast.Node) { record("enter") },
								}
							},
						},
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls []string
				plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
					Programs:         wrapped,
					SingleThreaded:   true,
					TargetsByProgram: [][]string{{paths["eof-both.ts"]}},
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return tc.rules(func(label string) { calls = append(calls, label) })
					},
				})
				if _, err := RunLinter(RunLinterOptions{
					SingleThreaded: true,
					LintPlan:       plan,
				}); err != nil {
					t.Fatalf("RunLinter: %v", err)
				}
				if !reflect.DeepEqual(calls, tc.wantCalls) {
					t.Fatalf("calls = %v, want %v", calls, tc.wantCalls)
				}
			})
		}
	})
}
