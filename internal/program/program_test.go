package program_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func TestOwnedCompilerProgramsShareCacheOnlyWithinBatch(t *testing.T) {
	raw, _ := specifierCacheProgram(t, specifierCacheFiles(false))
	other, _ := specifierCacheProgram(t, specifierCacheFiles(true))
	inputs := []*compiler.Program{nil, raw, raw, other, nil}
	programs := lintprogram.NewOwnedFromCompilers(inputs)
	if len(programs) != len(inputs) {
		t.Fatalf("got %d facades, want %d", len(programs), len(inputs))
	}
	for index, input := range inputs {
		if input == nil {
			if programs[index] != nil {
				t.Fatalf("nil input %d became a valid facade", index)
			}
			continue
		}
		if programs[index].GetSourceFile(specifierCacheImporter) != specifierCacheFile(t, input) {
			t.Fatalf("facade %d changed source generation or input order", index)
		}
	}
	if programs[1] == programs[2] {
		t.Fatal("duplicate inputs must retain distinct facade identities")
	}
	if !programs[1].OwnsSourceFile(specifierCacheFile(t, raw)) || programs[1].OwnsSourceFile(specifierCacheFile(t, other)) {
		t.Fatal("source ownership must compare exact SourceFile objects, even at the same path")
	}

	type key struct{}
	var builds atomic.Int32
	build := func() *int { value := int(builds.Add(1)); return &value }
	var first *int
	for range 2 {
		var group sync.WaitGroup
		answers := make([]*int, 32)
		for index := range answers {
			group.Go(func() {
				answers[index] = lintprogram.Cached(programs[1+index%2], key{}, build)
			})
		}
		group.Wait()
		if first == nil {
			first = answers[0]
		}
		for _, answer := range answers {
			if answer != first {
				t.Fatal("duplicate raw inputs published different cache values")
			}
		}
		runtime.GC()
	}
	if builds.Load() != 1 {
		t.Fatalf("built %d times across concurrent requests and GC, want 1", builds.Load())
	}
	if answer := lintprogram.Cached(programs[3], key{}, build); answer == first {
		t.Fatal("different raw generations shared their cache")
	}
	separate := lintprogram.NewOwnedFromCompilers([]*compiler.Program{raw})
	if answer := lintprogram.Cached(separate[0], key{}, build); answer == first {
		t.Fatal("separate ownership batches shared their cache")
	}
	registered := lintprogram.Cached(lintprogram.NewFromCompiler(raw), key{}, build)
	if registered == first || lintprogram.Cached(lintprogram.NewFromCompiler(raw), key{}, build) != registered {
		t.Fatal("owned cache polluted the raw generation's shared cache")
	}
}

func TestOwnedCompilerCacheReleasesWhileRawGenerationLives(t *testing.T) {
	raw, _ := specifierCacheProgram(t, specifierCacheFiles(false))
	type key int
	type payload [128]byte
	var cached weak.Pointer[payload]
	var facade weak.Pointer[lintprogram.Program]
	var retained []string
	func() {
		program := lintprogram.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
		facade = weak.Make(program)
		cached = weak.Make(lintprogram.Cached(program, key(0), func() *payload { return &payload{} }))
		retained = lintprogram.Cached(program, key(1), func() []string { return []string{"immutable answer"} })
	}()
	waitForProgramCacheCollection(t, func() bool { return facade.Value() == nil && cached.Value() == nil })
	if len(retained) != 1 || retained[0] != "immutable answer" {
		t.Fatal("releasing a cache invalidated its independently retained answer")
	}
	if raw.GetSourceFile(specifierCacheImporter) == nil {
		t.Fatal("raw generation was lost before its owned cache")
	}
	runtime.KeepAlive(raw)
}

func TestCompilerCachePreservesAnswerAcrossFacadeGap(t *testing.T) {
	files := specifierCacheFiles(false)
	raw, fsys := specifierCacheProgram(t, files)
	type key struct{}
	builds := 0
	build := func() string {
		builds++
		text, ok := fsys.ReadFile(specifierCacheImporter)
		if !ok {
			t.Fatal("fixture source is missing")
		}
		return text
	}
	var facade weak.Pointer[lintprogram.Program]
	func() {
		program := lintprogram.NewFromCompiler(raw)
		facade = weak.Make(program)
		if got := lintprogram.Cached(program, key{}, build); got != files[specifierCacheImporter] {
			t.Fatal("initial cache answer did not reflect the source view")
		}
	}()
	files[specifierCacheImporter] = "export const changed = true;"
	waitForProgramCacheCollection(t, func() bool { return facade.Value() == nil })
	if got := lintprogram.Cached(lintprogram.NewFromCompiler(raw), key{}, build); got == files[specifierCacheImporter] || builds != 1 {
		t.Fatal("a temporary facade gap changed the raw generation's cached answer")
	}
	runtime.KeepAlive(raw)
}

func waitForProgramCacheCollection(t *testing.T, collected func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if collected() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("unreachable facade or derived cache was retained")
}

func TestSourceOnlyProgramOwnsBoundUniverseWithoutCheckerCapability(t *testing.T) {
	const root = "/program-source-only-test"
	files := map[string]string{
		tspath.ResolvePath(root, "a.ts"): `import "./b"; export const a = 1;`,
		tspath.ResolvePath(root, "b.ts"): `import "./a"; export const b = 1;`,
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		Module: core.ModuleKindESNext,
	}, []string{tspath.ResolvePath(root, "a.ts"), tspath.ResolvePath(root, "b.ts")}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	a := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "a.ts")))
	b := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "b.ts")))
	if a == nil || b == nil {
		t.Fatal("fixture Program did not contain both roots")
	}
	sourceProgram, err := lintprogram.NewFromBoundSources(raw, []*ast.SourceFile{nil, a, a, b})
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	if !sourceProgram.IsValid() || sourceProgram.CanProvideTypeChecker(a) {
		t.Fatal("source-only Program exposed a checker capability")
	}
	for _, file := range sourceProgram.SourceFiles() {
		if !file.IsBound() || !sourceProgram.OwnsSourceFile(file) || sourceProgram.GetSourceFile(file.FileName().AsString()) != file {
			t.Fatalf("source Program lost exact source identity for %q", file.FileName())
		}
	}
	if diagnostics := sourceProgram.SyntacticDiagnostics(context.Background(), sourceProgram.SourceFiles()[0]); len(diagnostics) != 0 {
		t.Fatalf("unexpected syntactic diagnostics: %+v", diagnostics)
	}
	foreign := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: a.FileName(),
		PathKey:  a.PathKey(),
	}, a.Text(), core.ScriptKindTS)
	importSpecifier := a.Imports()[0]
	mode := sourceProgram.GetModeForUsageLocation(a, importSpecifier)
	if sourceProgram.GetResolvedModule(a, importSpecifier.Text(), mode) == nil {
		t.Fatal("owned source lost its cached module resolution")
	}
	if sourceProgram.OwnsSourceFile(foreign) ||
		sourceProgram.SourceFileMetadata(foreign) != (ast.SourceFileMetaData{}) ||
		sourceProgram.SyntacticDiagnostics(context.Background(), foreign) != nil ||
		sourceProgram.GetResolvedModule(foreign, importSpecifier.Text(), mode) != nil {
		t.Fatal("file-scoped facade methods accepted a foreign AST generation")
	}
}

func TestSourceOnlyProgramRejectsInvalidSourceGeneration(t *testing.T) {
	const root = "/program-source-only-invalid-test"
	fileName := tspath.ResolvePath(root, "a.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileName: "export const a = 1;",
	})
	host := hostfs.CreateCompilerHost(root, fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{}, []string{fileName}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	owned := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName))
	if owned == nil {
		t.Fatal("fixture Program did not contain a.ts")
	}
	reparsed := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: owned.FileName(),
		PathKey:  owned.PathKey(),
	}, owned.Text(), core.ScriptKindTS)
	if _, err := lintprogram.NewFromBoundSources(raw, []*ast.SourceFile{reparsed}); err == nil ||
		err.Error() != "program: source \"/program-source-only-invalid-test/a.ts\" is not bound" {
		t.Fatalf("unbound source error = %v", err)
	}
	binder.BindSourceFile(reparsed)
	if _, err := lintprogram.NewFromBoundSources(raw, []*ast.SourceFile{reparsed}); err == nil ||
		err.Error() != "program: source services do not own source \"/program-source-only-invalid-test/a.ts\"" {
		t.Fatalf("foreign source generation error = %v", err)
	}
	if _, err := lintprogram.NewFromBoundSources(raw, []*ast.SourceFile{reparsed, owned}); err == nil ||
		err.Error() != fmt.Sprintf("program: source universe contains different ASTs for path %q", owned.PathKey()) {
		t.Fatalf("same-path source conflict error = %v", err)
	}
}

func TestRootProgramRejectsMissingHost(t *testing.T) {
	var host *typedNilCompilerHost
	_, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host:            host,
		CompilerOptions: &core.CompilerOptions{},
	})
	if err == nil || err.Error() != "program: root construction requires a compiler host" {
		t.Fatalf("typed-nil host error = %v", err)
	}
	_, err = lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host:            &typedNilFSCompilerHost{},
		CompilerOptions: &core.CompilerOptions{},
	})
	if err == nil || err.Error() != "program: root construction requires a filesystem" {
		t.Fatalf("typed-nil filesystem error = %v", err)
	}
}

func TestRootProgramRejectsCaseFoldedRootCollision(t *testing.T) {
	const root = "/program-case-fold-test"
	fs := caseInsensitiveFS{FS: bundled.WrapFS(osvfs.FS())}
	host := hostfs.CreateCompilerHost(root, fs)
	_, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames: []string{
			tspath.ResolvePath(root, "Pkg.ts"),
			tspath.ResolvePath(root, "pkg.ts"),
		},
		Host:            host,
		CompilerOptions: &core.CompilerOptions{},
	})
	if err == nil || !strings.Contains(err.Error(), "have the same path identity") {
		t.Fatalf("case-folded root collision error = %v", err)
	}
}

func TestRootProgramCachesSyntacticDiagnosticsDuringConstruction(t *testing.T) {
	const root = "/program-root-syntax-test"
	fileName := tspath.ResolvePath(root, "invalid.js")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileName: "const value = ;",
	})
	sourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fileName},
		Host:            hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue},
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	file := sourceProgram.SourceFiles()[0]
	cached := sourceProgram.SyntacticDiagnostics(context.Background(), file)
	if len(cached) == 0 {
		t.Fatal("root construction did not cache parser diagnostics")
	}
	got := sourceProgram.SyntacticDiagnostics(context.Background(), file)
	if len(got) != len(cached) || &got[0] != &cached[0] {
		t.Fatal("SyntacticDiagnostics did not reuse immutable construction output")
	}
}

type typedNilCompilerHost struct {
	compiler.CompilerHost
}

type caseSensitiveFS struct {
	vfs.FS
}

func (caseSensitiveFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseSensitive }

type caseInsensitiveFS struct {
	vfs.FS
}

func (caseInsensitiveFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseInsensitive }

func TestSourceFileLookupFastPathCaseSensitivityAndConcurrency(t *testing.T) {
	t.Parallel()

	const root = "/program-lookup-fast-path"
	upperPath := tspath.ResolvePath(root, "SubDir/Target.ts")
	lowerPath := tspath.ResolvePath(root, "subdir/target.ts")
	importerPath := tspath.ResolvePath(root, "SubDir/Importer.ts")
	missingPath := tspath.ResolvePath(root, "SubDir/Missing.ts")

	for _, caseSensitive := range []bool{true, false} {
		t.Run(fmt.Sprintf("caseSensitive=%t", caseSensitive), func(t *testing.T) {
			t.Parallel()
			files := map[string]string{
				importerPath: `import { value } from "./Target"; export const out = value;`,
				upperPath:    `export const value = 1;`,
			}
			baseFS := bundled.WrapFS(osvfs.FS())
			if caseSensitive {
				baseFS = caseSensitiveFS{FS: baseFS}
			} else {
				baseFS = caseInsensitiveFS{FS: baseFS}
			}
			fs := hostfs.NewOverlayVFS(baseFS, files)
			host := hostfs.CreateCompilerHost(root, fs)

			raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
				Module: core.ModuleKindESNext,
				NoLib:  core.TSTrue,
			}, []string{importerPath, upperPath}, host)
			if err != nil {
				t.Fatalf("CreateProgramFromOptions: %v", err)
			}
			rootProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:   []string{importerPath, upperPath},
				Host:            host,
				CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue},
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatalf("NewFromRoots: %v", err)
			}

			for name, prog := range map[string]*lintprogram.Program{
				"compiler": lintprogram.NewFromCompiler(raw),
				"roots":    rootProg,
			} {
				t.Run(name, func(t *testing.T) {
					wantTarget := prog.GetSourceFile(upperPath)
					if wantTarget == nil || wantTarget.FileName().AsString() != upperPath {
						t.Fatalf("exact lookup(%q) = %v, want Target.ts", upperPath, wantTarget)
					}

					var wg sync.WaitGroup
					for range 16 {
						wg.Go(func() {
							for range 4 {
								if got := prog.GetSourceFile(upperPath); got != wantTarget {
									t.Errorf("GetSourceFile(exact) = %v, want %v", got, wantTarget)
								}
								if got := prog.GetSourceFileForResolvedModule(upperPath); got != wantTarget {
									t.Errorf("GetSourceFileForResolvedModule(exact) = %v, want %v", got, wantTarget)
								}
								gotLower := prog.GetSourceFile(lowerPath)
								gotResolvedLower := prog.GetSourceFileForResolvedModule(lowerPath)
								if caseSensitive {
									if gotLower != nil || gotResolvedLower != nil {
										t.Errorf("case-sensitive lookup(%q) = (%v, %v), want (nil, nil)", lowerPath, gotLower, gotResolvedLower)
									}
								} else {
									if gotLower != wantTarget || gotResolvedLower != wantTarget {
										t.Errorf("case-insensitive lookup(%q) = (%v, %v), want %v", lowerPath, gotLower, gotResolvedLower, wantTarget)
									}
								}
								// Unnormalized relative path falls back cleanly.
								if got := prog.GetSourceFile("SubDir/Target.ts"); got != wantTarget {
									t.Errorf("GetSourceFile(relative) = %v, want %v", got, wantTarget)
								}
								// Missing path returns nil consistently across cached misses.
								if got := prog.GetSourceFileForResolvedModule(missingPath); got != nil {
									t.Errorf("GetSourceFileForResolvedModule(missing) = %v, want nil", got)
								}
								importer := prog.GetSourceFile(importerPath)
								refs := prog.ModuleGraph().References(importer, lintprogram.ESModuleReferences)
								if len(refs) != 1 || refs[0].Target != wantTarget {
									t.Errorf("ModuleGraph.References = %+v, want Target=%v", refs, wantTarget)
								}
							}
						})
					}
					wg.Wait()
				})
			}
		})
	}
}

func TestResolvedModuleFileCacheIsolatesProgramGenerations(t *testing.T) {
	files := specifierCacheFiles(false)
	fs := hostfs.NewOverlayVFS(caseInsensitiveFS{FS: bundled.WrapFS(osvfs.FS())}, files)
	host := hostfs.CreateCompilerHost("/", fs)
	raw, err := hostfs.CreateProgramFromOptions(
		true,
		&core.CompilerOptions{AllowJs: core.TSTrue},
		[]string{specifierCacheImporter},
		host,
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	raw.BindSourceFiles()

	caseFoldedTarget := strings.ToUpper(specifierCacheTarget)
	beforeProg := lintprogram.NewFromCompiler(raw)
	beforeTarget := beforeProg.GetSourceFileForResolvedModule(specifierCacheTarget)
	if beforeTarget == nil {
		t.Fatal("initial program missing target")
	}
	// Exercise resolvedModuleFiles via a case-folded spelling that misses
	// sourceFileByPath.
	if got := beforeProg.GetSourceFileForResolvedModule(caseFoldedTarget); got != beforeTarget {
		t.Fatalf("case-folded lookup before update = %v, want %v", got, beforeTarget)
	}
	if got := beforeProg.GetSourceFileForResolvedModule(caseFoldedTarget); got != beforeTarget {
		t.Fatalf("cached case-folded lookup before update = %v, want %v", got, beforeTarget)
	}
	// Warm the negative cache on a non-existent path as well.
	const missingPath = "/specifier-cache-fixture/nonexistent.ts"
	if beforeProg.GetSourceFileForResolvedModule(missingPath) != nil {
		t.Fatal("missing path resolved unexpectedly")
	}

	files[specifierCacheTarget] = "export const value = 2;\n"
	changed := fs.CaseSensitivity().PathKey(tspath.ToRootedPath(specifierCacheTarget, raw.GetCurrentDirectory()))
	updated, _, reused, err := raw.UpdateProgram(context.Background(), changed, raw.Host(), nil, nil)
	if err != nil {
		t.Fatalf("UpdateProgram failed: %v", err)
	}
	if updated == nil || !reused {
		t.Fatalf("UpdateProgram reused=%v, want true", reused)
	}
	updated.BindSourceFiles()

	afterProg := lintprogram.NewFromCompiler(updated)
	afterTarget := afterProg.GetSourceFileForResolvedModule(specifierCacheTarget)
	if afterTarget == nil || afterTarget == beforeTarget {
		t.Fatal("updated program reused stale target from previous generation")
	}
	if got := afterProg.GetSourceFileForResolvedModule(caseFoldedTarget); got != afterTarget {
		t.Fatalf("case-folded lookup after update = %v, want %v (reused stale resolvedModuleFiles entry?)", got, afterTarget)
	}
	if got := beforeProg.GetSourceFileForResolvedModule(caseFoldedTarget); got != beforeTarget {
		t.Fatalf("previous generation case-folded lookup = %v, want %v", got, beforeTarget)
	}
	if beforeProg.GetSourceFileForResolvedModule(specifierCacheTarget) != beforeTarget {
		t.Fatal("previous generation lost its original target")
	}
}

type countingCaseFS struct {
	vfs.FS
	caseSensitive bool
	calls         atomic.Int64
}

func (f *countingCaseFS) CaseSensitivity() tspath.CaseSensitivity {
	f.calls.Add(1)
	if f.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func TestCaseInsensitiveResolvedModuleLookupOrder(t *testing.T) {
	t.Parallel()

	const root = "/program-case-insensitive-lookup-order"
	mixedPath := tspath.ResolvePath(root, "SubDir/Target.ts")
	lowerPath := tspath.ResolvePath(root, "subdir/target.ts")
	upperPath := strings.ToUpper(mixedPath)
	missingPath := tspath.ResolvePath(root, "SubDir/Missing.ts")

	t.Run("case-insensitive", func(t *testing.T) {
		t.Parallel()
		counter := &countingCaseFS{FS: bundled.WrapFS(osvfs.FS()), caseSensitive: false}
		fs := hostfs.NewOverlayVFS(counter, map[string]string{
			mixedPath: `export const value = 1;`,
		})
		host := hostfs.CreateCompilerHost(root, fs)
		rootProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{mixedPath},
			Host:            host,
			CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
			Module: core.ModuleKindESNext,
			NoLib:  core.TSTrue,
		}, []string{mixedPath}, host)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		compilerProg := lintprogram.NewFromCompiler(raw)

		wantTarget := rootProg.SourceFiles()[0]
		if wantTarget.FileName().AsString() != mixedPath || string(wantTarget.PathKey()) != lowerPath {
			t.Fatalf("unexpected fixture fileName=%q path=%q", wantTarget.FileName(), wantTarget.PathKey())
		}

		// Canonical lowercase path hits sourceFileByPath directly with 0 fallback calls.
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(lowerPath); got != wantTarget {
			t.Fatalf("GetSourceFileForResolvedModule(%q) = %v, want %v", lowerPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("canonical-lowercase lookup made %d UseCaseSensitiveFileNames calls, want 0", calls)
		}

		// Mixed-case FileName misses sourceFileByPath on first lookup, falls back once,
		// and then hits resolvedModuleFiles without building a whole-program index.
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(mixedPath); got != wantTarget {
			t.Fatalf("GetSourceFileForResolvedModule(%q) = %v, want %v", mixedPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 1 {
			t.Fatalf("first mixed-case lookup made %d UseCaseSensitiveFileNames calls, want 1", calls)
		}
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(mixedPath); got != wantTarget {
			t.Fatalf("cached GetSourceFileForResolvedModule(%q) = %v, want %v", mixedPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("cached mixed-case lookup made %d UseCaseSensitiveFileNames calls, want 0", calls)
		}

		// Alternate casing misses sourceFileByPath and falls back once, then hits resolvedModuleFiles.
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(upperPath); got != wantTarget {
			t.Fatalf("GetSourceFileForResolvedModule(%q) = %v, want %v", upperPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 1 {
			t.Fatalf("first case-folded lookup made %d UseCaseSensitiveFileNames calls, want 1 (fallback)", calls)
		}
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(upperPath); got != wantTarget {
			t.Fatalf("cached GetSourceFileForResolvedModule(%q) = %v, want %v", upperPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("cached case-folded lookup made %d UseCaseSensitiveFileNames calls, want 0 (cache hit)", calls)
		}

		// Missing path falls back once and caches nil.
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(missingPath); got != nil {
			t.Fatalf("GetSourceFileForResolvedModule(%q) = %v, want nil", missingPath, got)
		}
		if calls := counter.calls.Load(); calls != 1 {
			t.Fatalf("first missing lookup made %d UseCaseSensitiveFileNames calls, want 1", calls)
		}
		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(missingPath); got != nil {
			t.Fatalf("cached GetSourceFileForResolvedModule(%q) = %v, want nil", missingPath, got)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("cached missing lookup made %d UseCaseSensitiveFileNames calls, want 0", calls)
		}

		// GetSourceFile hits sourceFileByPath on canonical lowercase and falls back once on mixed-case.
		counter.calls.Store(0)
		if got := rootProg.GetSourceFile(lowerPath); got != wantTarget {
			t.Fatalf("GetSourceFile(%q) = %v, want %v", lowerPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("case-insensitive canonical GetSourceFile made %d UseCaseSensitiveFileNames calls, want 0", calls)
		}
		counter.calls.Store(0)
		if got := rootProg.GetSourceFile(mixedPath); got != wantTarget {
			t.Fatalf("GetSourceFile(%q) = %v, want %v", mixedPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 1 {
			t.Fatalf("case-insensitive mixed-case GetSourceFile made %d UseCaseSensitiveFileNames calls, want 1", calls)
		}

		wantCompilerTarget := compilerProg.GetSourceFile(mixedPath)
		if wantCompilerTarget == nil {
			t.Fatal("compiler program missing target")
		}
		counter.calls.Store(0)
		if got := compilerProg.GetSourceFileForResolvedModule(lowerPath); got != wantCompilerTarget {
			t.Fatalf("compiler GetSourceFileForResolvedModule(%q) = %v, want %v", lowerPath, got, wantCompilerTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("compiler canonical-lowercase lookup made %d calls, want 0", calls)
		}
		if lintprogram.HasCachedResolvedModuleFileForTest(compilerProg, lowerPath) {
			t.Fatalf("compiler canonical-lowercase lookup unexpectedly populated resolvedModuleFiles for %q", lowerPath)
		}
		for _, probe := range []string{mixedPath, upperPath} {
			if lintprogram.HasCachedResolvedModuleFileForTest(compilerProg, probe) {
				t.Fatalf("compiler resolvedModuleFiles unexpectedly pre-populated for %q", probe)
			}
			counter.calls.Store(0)
			if got := compilerProg.GetSourceFileForResolvedModule(probe); got != wantCompilerTarget {
				t.Fatalf("compiler GetSourceFileForResolvedModule(%q) = %v, want %v", probe, got, wantCompilerTarget)
			}
			if !lintprogram.HasCachedResolvedModuleFileForTest(compilerProg, probe) {
				t.Fatalf("compiler first lookup(%q) did not populate resolvedModuleFiles", probe)
			}
			counter.calls.Store(0)
			if got := compilerProg.GetSourceFileForResolvedModule(probe); got != wantCompilerTarget {
				t.Fatalf("compiler cached GetSourceFileForResolvedModule(%q) = %v, want %v", probe, got, wantCompilerTarget)
			}
			if calls := counter.calls.Load(); calls != 0 {
				t.Fatalf("compiler cached lookup(%q) made %d calls, want 0", probe, calls)
			}
		}
		if lintprogram.HasCachedResolvedModuleFileForTest(compilerProg, missingPath) {
			t.Fatalf("compiler resolvedModuleFiles unexpectedly pre-populated for %q", missingPath)
		}
		counter.calls.Store(0)
		if got := compilerProg.GetSourceFileForResolvedModule(missingPath); got != nil {
			t.Fatalf("compiler GetSourceFileForResolvedModule(%q) = %v, want nil", missingPath, got)
		}
		if !lintprogram.HasCachedResolvedModuleFileForTest(compilerProg, missingPath) {
			t.Fatalf("compiler first missing lookup(%q) did not cache nil in resolvedModuleFiles", missingPath)
		}
		counter.calls.Store(0)
		if got := compilerProg.GetSourceFileForResolvedModule(missingPath); got != nil {
			t.Fatalf("compiler cached GetSourceFileForResolvedModule(%q) = %v, want nil", missingPath, got)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("compiler cached missing lookup made %d calls, want 0", calls)
		}
	})

	t.Run("case-sensitive", func(t *testing.T) {
		t.Parallel()
		counter := &countingCaseFS{FS: bundled.WrapFS(osvfs.FS()), caseSensitive: true}
		fs := hostfs.NewOverlayVFS(counter, map[string]string{
			mixedPath: `export const value = 1;`,
		})
		host := hostfs.CreateCompilerHost(root, fs)
		rootProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{mixedPath},
			Host:            host,
			CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		wantTarget := rootProg.SourceFiles()[0]

		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(mixedPath); got != wantTarget {
			t.Fatalf("GetSourceFileForResolvedModule(%q) = %v, want %v", mixedPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("case-sensitive resolved lookup made %d calls, want 0", calls)
		}

		counter.calls.Store(0)
		if got := rootProg.GetSourceFile(mixedPath); got != wantTarget {
			t.Fatalf("GetSourceFile(%q) = %v, want %v", mixedPath, got, wantTarget)
		}
		if calls := counter.calls.Load(); calls != 0 {
			t.Fatalf("case-sensitive GetSourceFile made %d calls, want 0", calls)
		}

		counter.calls.Store(0)
		if got := rootProg.GetSourceFileForResolvedModule(lowerPath); got != nil {
			t.Fatalf("case-sensitive GetSourceFileForResolvedModule(%q) = %v, want nil", lowerPath, got)
		}
		if calls := counter.calls.Load(); calls != 1 {
			t.Fatalf("case-sensitive miss made %d calls, want 1", calls)
		}
	})
}

func TestCaseInsensitiveFirstResolvedModuleLookupAvoidsWholeProgramIndex(t *testing.T) {
	const root = "/Program-Large-Case-Insensitive"
	const fileCount = 2048
	files := make(map[string]string, fileCount)
	roots := make([]string, 0, fileCount)
	for i := range fileCount {
		name := tspath.ResolvePath(root, fmt.Sprintf("Dir%03d/File%04d.ts", i/16, i))
		files[name] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		roots = append(roots, name)
	}
	counter := &countingCaseFS{FS: bundled.WrapFS(osvfs.FS()), caseSensitive: false}
	fs := hostfs.NewOverlayVFS(counter, files)
	host := hostfs.CreateCompilerHost(root, fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		Module: core.ModuleKindESNext,
		NoLib:  core.TSTrue,
	}, roots, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	targetName := roots[0]
	want := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(targetName))
	if want == nil {
		t.Fatal("missing target source file")
	}

	// Each fresh owned Program facade has an empty cache. Looking up one
	// mixed-case spelling must allocate O(1) bytes for that entry (~1 KiB)
	// rather than building an O(fileCount) filename index (~100 KiB+).
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			prog := lintprogram.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
			if got := prog.GetSourceFileForResolvedModule(targetName); got != want {
				b.Fatalf("GetSourceFileForResolvedModule(%q) = %v, want %v", targetName, got, want)
			}
		}
	})
	if bytesPerOp := res.AllocedBytesPerOp(); bytesPerOp > 8*1024 {
		t.Fatalf("first resolved-module lookup allocated %d B/op on a %d-file Program (want <= 8192 B/op, no whole-program index)", bytesPerOp, fileCount)
	}
}

type typedNilFS struct {
	vfs.FS
}

type typedNilFSCompilerHost struct {
	compiler.CompilerHost
}

func (*typedNilFSCompilerHost) FS() vfs.FS {
	var fs *typedNilFS
	return fs
}

type singleSlotExternalCheckerPool struct {
	program *compiler.Program
	sem     chan struct{}
	once    sync.Once
	checker *checker.Checker
}

func (p *singleSlotExternalCheckerPool) GetChecker(ctx context.Context, _ *ast.SourceFile) (*checker.Checker, func()) {
	p.once.Do(func() {
		p.checker, _ = checker.NewChecker(p.program, nil)
	})
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		panic("deadlock waiting for single-slot external checker pool")
	}
	return p.checker, sync.OnceFunc(func() { <-p.sem })
}

func (p *singleSlotExternalCheckerPool) GetGlobalDiagnostics() []*ast.Diagnostic {
	return nil
}

type requestIDCheckingPool struct {
	program        *compiler.Program
	sem            chan struct{}
	once           sync.Once
	checker        *checker.Checker
	mu             sync.Mutex
	nonEmptyReqIDs []string
}

func (p *requestIDCheckingPool) GetChecker(ctx context.Context, _ *ast.SourceFile) (*checker.Checker, func()) {
	if id := core.GetRequestID(ctx); id != "" {
		p.mu.Lock()
		p.nonEmptyReqIDs = append(p.nonEmptyReqIDs, id)
		p.mu.Unlock()
	}
	p.once.Do(func() {
		p.checker, _ = checker.NewChecker(p.program, nil)
	})
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		panic("deadlock waiting for external checker pool")
	}
	return p.checker, sync.OnceFunc(func() { <-p.sem })
}

func TestCompilerQueriesDeclarationDiagnosticsDoesNotDeadlockWithSingleSlotPool(t *testing.T) {
	const root = "/program-decl-pool-test"
	fileA := tspath.ResolvePath(root, "a.ts")
	fileB := tspath.ResolvePath(root, "b.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileA: "export const answer = 42;\n",
		fileB: "import { answer } from './a';\nexport const doubled = answer * 2;\n",
	})
	host := hostfs.CreateCompilerHost(root, fs)
	base, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		Declaration: core.TSTrue,
		NoLib:       core.TSTrue,
	}, []string{fileA, fileB}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	t.Run("default compiler checker pool", func(t *testing.T) {
		p := lintprogram.NewFromCompiler(base)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		file := p.GetSourceFile(fileA)
		if file == nil {
			t.Fatal("missing source file")
		}
		// Must not self-deadlock against EmitResolver's internal checker mutex.
		_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, file)
		_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)

		// Non-program files (JSON and TS) must return nil without panicking on
		// either DeclarationDiagnostics or SemanticDiagnostics.
		foreignJSON := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePath(tspath.ResolvePath(root, "tsconfig.json")),
			PathKey:  tspath.PathKey(tspath.ResolvePath(root, "tsconfig.json")),
		}, "{}", core.ScriptKindJSON)
		if diags := p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, foreignJSON); len(diags) != 0 {
			t.Fatalf("expected nil declaration diagnostics for non-program JSON file, got %d", len(diags))
		}
		foreignTS := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePath(tspath.ResolvePath(root, "foreign.ts")),
			PathKey:  tspath.PathKey(tspath.ResolvePath(root, "foreign.ts")),
		}, "export const x = 1;\n", core.ScriptKindTS)
		if diags := p.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, foreignTS); len(diags) != 0 {
			t.Fatalf("expected nil semantic diagnostics for non-program TS file, got %d", len(diags))
		}
	})

	t.Run("isolatedDeclarations concurrent checker and declaration diagnostics", func(t *testing.T) {
		// Multi-threaded program with isolatedDeclarations exercises tsgo's
		// unlocked EmitResolver.*Unsafe paths (function property assignments +
		// inference fallbacks) concurrently with exclusive checker queries under -race.
		isoRoot := "/program-isolated-decl-test"
		isoFiles := map[string]string{}
		var isoNames []string
		for i := range 6 {
			name := tspath.ResolvePath(isoRoot, fmt.Sprintf("f%d.ts", i))
			isoNames = append(isoNames, name)
			isoFiles[name] = fmt.Sprintf(
				"export function foo%d() {}\nfoo%d.bar = 1;\nexport function f%d(x = 1 + 2) { return x; }\n",
				i, i, i,
			)
		}
		isoFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), isoFiles)
		isoHost := hostfs.CreateCompilerHost(isoRoot, isoFS)
		isoRaw, err := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{
			Declaration:          core.TSTrue,
			IsolatedDeclarations: core.TSTrue,
			NoLib:                core.TSTrue,
		}, isoNames, isoHost)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions(isolatedDeclarations): %v", err)
		}
		p := lintprogram.NewFromCompiler(isoRaw)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		firstFile := p.GetSourceFile(isoNames[0])
		if firstFile == nil {
			t.Fatal("missing isolatedDeclarations source file")
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for _, sf := range p.SourceFiles() {
				c, release := p.TypeCheckerForFileExclusive(ctx, sf)
				for _, stmt := range sf.Statements.Nodes {
					_ = c.GetTypeAtLocation(stmt)
				}
				release()
			}
		}()
		go func() {
			defer wg.Done()
			// Uncached program-wide declaration diagnostics concurrently with
			// active TypeCheckerForFileExclusive queries.
			_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
		}()
		wg.Wait()
	})

	t.Run("single-slot external pool", func(t *testing.T) {
		raw, err := compiler.NewProgram(context.Background(), compiler.ProgramOptions{
			ProgramConfig: compiler.ProgramConfig{
				Config: base.CommandLine(),
			},
			ProgramHosts: compiler.ProgramHosts{
				Host: host,
			},
			ProgramFactories: compiler.ProgramFactories{
				CreateCheckerPool: func(prog *compiler.Program) compiler.CheckerPool {
					return &singleSlotExternalCheckerPool{program: prog, sem: make(chan struct{}, 1)}
				},
			},
		})
		if err != nil {
			t.Fatalf("compiler.NewProgram: %v", err)
		}
		p := lintprogram.NewFromCompiler(raw)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		file := p.GetSourceFile(fileA)
		if file == nil {
			t.Fatal("missing source file")
		}
		// Must not self-deadlock on single-slot external CheckerPool that also
		// implements GetGlobalDiagnostics (mirroring tsgo's project.CheckerPool).
		_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, file)
		_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	})

	t.Run("program-wide diagnostics clear request affinity", func(t *testing.T) {
		var pool *requestIDCheckingPool
		raw, err := compiler.NewProgram(context.Background(), compiler.ProgramOptions{
			ProgramConfig: compiler.ProgramConfig{
				Config: base.CommandLine(),
			},
			ProgramHosts: compiler.ProgramHosts{
				Host: host,
			},
			ProgramFactories: compiler.ProgramFactories{
				CreateCheckerPool: func(prog *compiler.Program) compiler.CheckerPool {
					pool = &requestIDCheckingPool{program: prog, sem: make(chan struct{}, 1)}
					return pool
				},
			},
		})
		if err != nil {
			t.Fatalf("compiler.NewProgram: %v", err)
		}
		p := lintprogram.NewFromCompiler(raw)
		ctx, cancel := context.WithTimeout(core.WithRequestID(t.Context(), "lsp-req-1"), 5*time.Second)
		defer cancel()
		_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil)
		_ = p.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
		pool.mu.Lock()
		got := append([]string(nil), pool.nonEmptyReqIDs...)
		pool.mu.Unlock()
		if len(got) != 0 {
			t.Fatalf("program-wide diagnostics leaked RequestID into parallel pool borrows: %v", got)
		}
	})
}

func TestNoEmitDiagnosticsCachesCompleteResultAndIgnoresCanceledCalls(t *testing.T) {
	const root = "/program-no-emit-cache-test"
	errorFile := tspath.ResolvePath(root, "error.ts")
	queriesFile := tspath.ResolvePath(root, "queries.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		errorFile: "export const count: number = \"bad\";\n",
		queriesFile: `// @ts-nocheck
export {};
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
declare function getCallback(): Value<Link>;
declare const eventName: string;
getCallback()(eventName);
`,
	})
	host := hostfs.CreateCompilerHost(root, fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		Strict:       core.TSTrue,
		NoEmit:       core.TSTrue,
		SkipLibCheck: core.TSTrue,
	}, []string{errorFile, queriesFile}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	p := lintprogram.NewFromCompiler(raw)

	// A canceled call must return nil without poisoning the generation cache.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := p.NoEmitDiagnostics(canceledCtx); got != nil {
		t.Fatalf("canceled NoEmitDiagnostics = %d diagnostics, want nil", len(got))
	}

	hasTS2322 := func(diags []*ast.Diagnostic) bool {
		for _, d := range diags {
			if d != nil && d.Code() == 2322 && d.File() != nil && d.File().FileName().AsString() == errorFile {
				return true
			}
		}
		return false
	}

	first := p.NoEmitDiagnostics(context.Background())
	if !hasTS2322(first) {
		t.Fatalf("first NoEmitDiagnostics missing TS2322 in %s (got %d diagnostics)", errorFile, len(first))
	}
	// Mutating the caller's slice must not corrupt the cached diagnostics.
	first[0] = nil

	// Simulate a lint rule querying getCallback() in the @ts-nocheck file after
	// the initial type-check pass, leaving a file-less TS2589 in GlobalDiagnostics.
	sf := p.GetSourceFile(queriesFile)
	if sf == nil {
		t.Fatal("missing queries.ts source file")
	}
	c, done := p.TypeCheckerForFileExclusive(context.Background(), sf)
	matchedCall := false
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil {
			return
		}
		if node.Kind == ast.KindCallExpression {
			call := node.AsCallExpression()
			if call.Expression != nil && call.Expression.Kind == ast.KindCallExpression {
				matchedCall = true
				_ = c.GetTypeAtLocation(call.Expression)
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return false
		})
	}
	visit(sf.AsNode())
	done()
	if !matchedCall {
		t.Fatal("fixture did not match chained getCallback()(eventName) call")
	}
	var hasFilelessTS2589 bool
	for _, d := range p.CompilerQueries().Diagnostics(context.Background(), lintprogram.GlobalDiagnostics, nil) {
		if d.File() == nil && d.Code() == 2589 {
			hasFilelessTS2589 = true
			break
		}
	}
	if !hasFilelessTS2589 {
		t.Fatal("precondition failed: expected file-less TS2589 in GlobalDiagnostics after querying @ts-nocheck file")
	}

	// Subsequent calls on the same Program (and on a second facade over the same
	// compiler generation) must reuse the cached complete diagnostic result.
	if second := p.NoEmitDiagnostics(context.Background()); !hasTS2322(second) {
		t.Fatalf("second NoEmitDiagnostics dropped TS2322 after GlobalDiagnostics pollution (got %d diagnostics)", len(second))
	}
	facade2 := lintprogram.NewFromCompiler(raw)
	if third := facade2.NoEmitDiagnostics(context.Background()); !hasTS2322(third) {
		t.Fatalf("second facade NoEmitDiagnostics dropped TS2322 (got %d diagnostics)", len(third))
	}
	if got := p.NoEmitDiagnostics(canceledCtx); got != nil {
		t.Fatalf("canceled NoEmitDiagnostics after warm cache = %d diagnostics, want nil", len(got))
	}
}

type pausingCheckerPool struct {
	program   *compiler.Program
	mu        sync.Mutex
	checker   *checker.Checker
	sem       chan struct{}
	pauseOnce sync.Once
	entered   chan struct{}
	release   chan struct{}
}

func (p *pausingCheckerPool) GetChecker(ctx context.Context, _ *ast.SourceFile) (*checker.Checker, func()) {
	p.pauseOnce.Do(func() {
		close(p.entered)
		select {
		case <-p.release:
		case <-ctx.Done():
		}
	})
	p.sem <- struct{}{}
	p.mu.Lock()
	if p.checker == nil {
		p.checker, _ = checker.NewChecker(p.program, nil)
	}
	c := p.checker
	p.mu.Unlock()
	return c, sync.OnceFunc(func() {
		p.mu.Lock()
		if c.WasCanceled() && p.checker == c {
			p.checker = nil
		}
		p.mu.Unlock()
		<-p.sem
	})
}

func (p *pausingCheckerPool) GetGlobalDiagnostics() []*ast.Diagnostic {
	return nil
}

func TestNoEmitDiagnosticsWaiterRespectsContextDeadlineAndLeaderCancel(t *testing.T) {
	const root = "/program-no-emit-waiter-test"
	errorFile := tspath.ResolvePath(root, "error.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		errorFile: "export const count: number = \"bad\";\n",
	})
	host := hostfs.CreateCompilerHost(root, fs)
	base, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		Strict:       core.TSTrue,
		NoEmit:       core.TSTrue,
		SkipLibCheck: core.TSTrue,
	}, []string{errorFile}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	hasTS2322 := func(diags []*ast.Diagnostic) bool {
		for _, d := range diags {
			if d != nil && d.Code() == 2322 && d.File() != nil && d.File().FileName().AsString() == errorFile {
				return true
			}
		}
		return false
	}

	t.Run("waiter returns at its own deadline while leader is paused", func(t *testing.T) {
		pool := &pausingCheckerPool{
			sem:     make(chan struct{}, 1),
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(pool.release) }) }
		raw, err := compiler.NewProgram(context.Background(), compiler.ProgramOptions{
			ProgramConfig: compiler.ProgramConfig{
				Config: base.CommandLine(),
			},
			ProgramHosts: compiler.ProgramHosts{
				Host: host,
			},
			ProgramFactories: compiler.ProgramFactories{
				CreateCheckerPool: func(prog *compiler.Program) compiler.CheckerPool {
					pool.program = prog
					return pool
				},
			},
		})
		if err != nil {
			t.Fatalf("compiler.NewProgram: %v", err)
		}
		p := lintprogram.NewFromCompiler(raw)

		leaderDone := make(chan []*ast.Diagnostic, 1)
		leaderJoined := make(chan struct{})
		t.Cleanup(func() {
			unblock()
			<-leaderJoined
		})
		go func() {
			defer close(leaderJoined)
			leaderDone <- p.NoEmitDiagnostics(context.Background())
		}()

		select {
		case <-pool.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("leader did not enter GetChecker")
		}

		waiterCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		waiterDone := make(chan []*ast.Diagnostic, 1)
		go func() {
			waiterDone <- p.NoEmitDiagnostics(waiterCtx)
		}()

		select {
		case got := <-waiterDone:
			if got != nil {
				t.Fatalf("timed-out waiter got %d diagnostics, want nil", len(got))
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter stayed blocked past its context deadline while leader was paused")
		}

		// Resuming the leader must finish cleanly and populate the cache.
		unblock()
		if got := <-leaderDone; !hasTS2322(got) {
			t.Fatalf("resumed leader missing TS2322, got %d diagnostics", len(got))
		}
		if got := p.NoEmitDiagnostics(context.Background()); !hasTS2322(got) {
			t.Fatalf("cached NoEmitDiagnostics missing TS2322, got %d diagnostics", len(got))
		}
	})

	t.Run("waiter takes over cleanly when leader is canceled", func(t *testing.T) {
		pool := &pausingCheckerPool{
			sem:     make(chan struct{}, 1),
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(pool.release) }) }
		raw, err := compiler.NewProgram(context.Background(), compiler.ProgramOptions{
			ProgramConfig: compiler.ProgramConfig{
				Config: base.CommandLine(),
			},
			ProgramHosts: compiler.ProgramHosts{
				Host: host,
			},
			ProgramFactories: compiler.ProgramFactories{
				CreateCheckerPool: func(prog *compiler.Program) compiler.CheckerPool {
					pool.program = prog
					return pool
				},
			},
		})
		if err != nil {
			t.Fatalf("compiler.NewProgram: %v", err)
		}
		p := lintprogram.NewFromCompiler(raw)

		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		leaderDone := make(chan []*ast.Diagnostic, 1)
		leaderJoined := make(chan struct{})
		t.Cleanup(func() {
			cancelLeader()
			unblock()
			<-leaderJoined
		})
		go func() {
			defer close(leaderJoined)
			leaderDone <- p.NoEmitDiagnostics(leaderCtx)
		}()

		select {
		case <-pool.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("leader did not enter GetChecker")
		}

		waiterDone := make(chan []*ast.Diagnostic, 1)
		go func() {
			waiterDone <- p.NoEmitDiagnostics(context.Background())
		}()

		// Cancel the leader while the waiter is active; the waiter must take over
		// and return the complete diagnostics.
		cancelLeader()
		if got := <-leaderDone; got != nil {
			t.Fatalf("canceled leader got %d diagnostics, want nil", len(got))
		}
		select {
		case got := <-waiterDone:
			if !hasTS2322(got) {
				t.Fatalf("waiter after leader cancel missing TS2322, got %d diagnostics", len(got))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waiter did not take over after leader cancellation")
		}
	})
}

func buildDeclarationHeavyCompilerProgram(tb testing.TB, declCount int) *compiler.Program {
	tb.Helper()
	baseFS := bundled.WrapFS(osvfs.FS())
	dir := "/virtual-dts-bench"
	virtualFiles := make(map[string]string, declCount+2)
	var imports strings.Builder
	for i := range declCount {
		dep := fmt.Sprintf("dep_%04d.d.ts", i)
		virtualFiles[tspath.ResolvePath(dir, dep)] = fmt.Sprintf("export declare const v%d: number;", i)
		fmt.Fprintf(&imports, "import './dep_%04d.js';\n", i)
	}
	virtualFiles[tspath.ResolvePath(dir, "index.ts")] = imports.String() + "export const root = 1;"
	virtualFiles[tspath.ResolvePath(dir, "tsconfig.json")] = `{"compilerOptions":{"lib":["es2022","dom","dom.iterable"]},"files":["./index.ts"]}`
	fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
	cp, err := hostfs.CreateProgram(false, fsys, dir, "tsconfig.json", hostfs.CreateCompilerHost(dir, fsys))
	if err != nil {
		tb.Fatalf("CreateProgram: %v", err)
	}
	return cp
}

func TestIsSourceFileDefaultLibraryAndNonDefaultCount(t *testing.T) {
	t.Run("compiler-backed declarations exclude default libraries and cache count", func(t *testing.T) {
		const declCount = 4
		cp := buildDeclarationHeavyCompilerProgram(t, declCount)
		prog := lintprogram.NewFromCompiler(cp)
		if got := prog.NonDefaultLibrarySourceFileCount(); got != declCount+1 {
			t.Fatalf("NonDefaultLibrarySourceFileCount = %d, want %d", got, declCount+1)
		}
		if len(prog.SourceFiles()) <= declCount+1 {
			t.Fatalf("expected configured default libraries in SourceFiles, got %d", len(prog.SourceFiles()))
		}
		// Repeated calls hit the generation cache in O(1).
		if got := prog.NonDefaultLibrarySourceFileCount(); got != declCount+1 {
			t.Fatalf("cached NonDefaultLibrarySourceFileCount = %d, want %d", got, declCount+1)
		}
		// Imported non-root .d.ts dependencies are excluded while root files are retained.
		if got := len(prog.FirstPartySourceFiles()); got != 1 {
			t.Fatalf("len(FirstPartySourceFiles()) = %d, want 1 (index.ts root without imported .d.ts deps)", got)
		}
	})

	t.Run("matches declaration roots by resolved source identity across case folding, extensionless roots, and project-reference redirects", func(t *testing.T) {
		ciOverlay := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			"/virtual-ci/entry.ts":      `import "./types"; export const x = 1;`,
			"/virtual-ci/Types.d.ts":    "export declare const y: number;",
			"/virtual-ci/types.d.ts":    "export declare const y: number;",
			"/virtual-ci/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["entry.ts","Types.d.ts"]}`,
		})
		baseFS := &caseInsensitiveTestFS{FS: ciOverlay}
		cp, err := hostfs.CreateProgram(false, baseFS, "/virtual-ci", "tsconfig.json", hostfs.CreateCompilerHost("/virtual-ci", baseFS))
		if err != nil {
			t.Fatalf("CreateProgram case-folded root: %v", err)
		}
		prog := lintprogram.NewFromCompiler(cp)
		entrySF := prog.GetSourceFile("/virtual-ci/entry.ts")
		if entrySF == nil || len(entrySF.Imports()) != 1 {
			t.Fatalf("missing /virtual-ci/entry.ts or its import: %v", entrySF)
		}
		resolvedTypes := prog.GetResolvedModuleFromModuleSpecifier(entrySF, entrySF.Imports()[0])
		if resolvedTypes == nil || resolvedTypes.ResolvedFileName != "/virtual-ci/types.d.ts" {
			t.Fatalf("expected ./types import to resolve to lowercase /virtual-ci/types.d.ts, got %+v", resolvedTypes)
		}
		typesSF := prog.GetSourceFile("/virtual-ci/types.d.ts")
		if typesSF == nil || typesSF.FileName() != "/virtual-ci/types.d.ts" {
			t.Fatalf("expected loaded declaration SourceFile to carry lowercase FileName, got %v", typesSF)
		}
		if got := len(prog.FirstPartySourceFiles()); got != 2 {
			t.Fatalf("case-folded root len(FirstPartySourceFiles()) = %d, want 2 (entry.ts + Types.d.ts)", got)
		}

		extensionlessFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			"/virtual-extensionless/Types.d.ts":    "export declare const z: string;",
			"/virtual-extensionless/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["Types"]}`,
		})
		cpExtensionless, err := hostfs.CreateProgram(false, extensionlessFS, "/virtual-extensionless", "tsconfig.json", hostfs.CreateCompilerHost("/virtual-extensionless", extensionlessFS))
		if err != nil {
			t.Fatalf("CreateProgram extensionless root: %v", err)
		}
		progExtensionless := lintprogram.NewFromCompiler(cpExtensionless)
		if got := len(progExtensionless.FirstPartySourceFiles()); got != 1 {
			t.Fatalf("extensionless root len(FirstPartySourceFiles()) = %d, want 1 (Types.d.ts)", got)
		}

		redirectFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			"/virtual-ref/lib/tsconfig.json":   `{"compilerOptions":{"composite":true,"noLib":true,"rootDir":"src","outDir":"dist"},"files":["src/model.ts"]}`,
			"/virtual-ref/lib/src/model.ts":    "export interface Model { id: string }",
			"/virtual-ref/lib/dist/model.d.ts": "export interface Model { id: string }\n",
			"/virtual-ref/app/tsconfig.json":   `{"compilerOptions":{"noLib":true},"files":["entry.ts","../lib/src/model.ts"],"references":[{"path":"../lib"}]}`,
			"/virtual-ref/app/entry.ts":        "export const ok = 1;\n",
		})
		cpRedirect, err := hostfs.CreateProgram(false, redirectFS, "/virtual-ref/app", "tsconfig.json", hostfs.CreateCompilerHost("/virtual-ref/app", redirectFS))
		if err != nil {
			t.Fatalf("CreateProgram project-reference redirect: %v", err)
		}
		progRedirect := lintprogram.NewFromCompiler(cpRedirect)
		if redirected := progRedirect.GetSourceFile("/virtual-ref/lib/dist/model.d.ts"); redirected == nil {
			t.Fatal("expected explicit ../lib/src/model.ts root to redirect to /virtual-ref/lib/dist/model.d.ts")
		}
		if got := len(progRedirect.FirstPartySourceFiles()); got != 2 {
			t.Fatalf("redirected root len(FirstPartySourceFiles()) = %d, want 2 (entry.ts + redirected model.d.ts)", got)
		}

		counter := &countingCaseFS{FS: bundled.WrapFS(osvfs.FS()), caseSensitive: false}
		mixedFiles := map[string]string{
			"/workspace/App/types.d.ts": "export declare const d: number;",
		}
		var fileList strings.Builder
		fileList.WriteString(`"types.d.ts"`)
		for i := range 32 {
			name := fmt.Sprintf("f_%02d.ts", i)
			mixedFiles["/workspace/App/"+name] = "export const v = 1;"
			fileList.WriteString(`,"` + name + `"`)
		}
		mixedFiles["/workspace/App/tsconfig.json"] = `{"compilerOptions":{"noLib":true},"files":[` + fileList.String() + `]}`
		mixedFS := hostfs.NewOverlayVFS(counter, mixedFiles)
		cpMixed, err := hostfs.CreateProgram(false, mixedFS, "/workspace/App", "tsconfig.json", hostfs.CreateCompilerHost("/workspace/App", mixedFS))
		if err != nil {
			t.Fatalf("CreateProgram mixed-case directory: %v", err)
		}
		progMixed := lintprogram.NewFromCompiler(cpMixed)
		if got := len(progMixed.FirstPartySourceFiles()); got != 33 {
			t.Fatalf("mixed-case dir len(FirstPartySourceFiles()) = %d, want 33", got)
		}
		// Root scanning must NOT populate resolvedModuleFiles: the cache must
		// remain empty until an explicit GetSourceFileForResolvedModule call.
		if lintprogram.HasCachedResolvedModuleFileForTest(progMixed, "/workspace/App/f_00.ts") {
			t.Fatal("FirstPartySourceFiles scan polluted resolvedModuleFiles cache for /workspace/App/f_00.ts")
		}
		if got := progMixed.GetSourceFileForResolvedModule("/workspace/App/f_00.ts"); got == nil {
			t.Fatal("expected /workspace/App/f_00.ts to resolve")
		}
		if !lintprogram.HasCachedResolvedModuleFileForTest(progMixed, "/workspace/App/f_00.ts") {
			t.Fatal("GetSourceFileForResolvedModule did not populate resolvedModuleFiles for /workspace/App/f_00.ts")
		}
	})

	t.Run("explicitly listed standard library in files still classifies as default library", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		dir := "/virtual-explicit-lib"
		virtualFiles := map[string]string{
			"/virtual-explicit-lib/index.ts":      "export const s = Symbol();",
			"/virtual-explicit-lib/tsconfig.json": `{"compilerOptions":{"lib":["es5","es2015.symbol"],"types":[]},"files":["index.ts","bundled:///libs/lib.es2015.symbol.d.ts"]}`,
		}
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		cp, err := hostfs.CreateProgram(false, fsys, dir, "tsconfig.json", hostfs.CreateCompilerHost(dir, fsys))
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(cp)
		explicitLib := prog.GetSourceFile("bundled:///libs/lib.es2015.symbol.d.ts")
		if explicitLib == nil {
			t.Fatal("missing bundled:///libs/lib.es2015.symbol.d.ts in Program")
		}
		if !prog.IsSourceFileDefaultLibrary(explicitLib) {
			t.Fatal("expected explicitly listed bundled:///libs/lib.es2015.symbol.d.ts to be classified as default library")
		}
		if got := prog.NonDefaultLibrarySourceFileCount(); got != 1 {
			t.Fatalf("NonDefaultLibrarySourceFileCount = %d, want 1", got)
		}
	})

	t.Run("roots-backed fallback prepares default-library paths once", func(t *testing.T) {
		baseFS := bundled.WrapFS(osvfs.FS())
		host := hostfs.CreateCompilerHost("/virtual-roots", baseFS)
		defaultLibFile := tspath.CombinePaths(host.DefaultLibraryPath().AsString(), "lib.es2022.d.ts")
		virtualFiles := map[string]string{
			"/virtual-roots/user.d.ts": "export declare const u: number;",
			"/virtual-roots/index.ts":  "export const x = 1;",
		}
		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		rootsHost := hostfs.CreateCompilerHost("/virtual-roots", fsys)
		rootsProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames: []string{defaultLibFile, "/virtual-roots/user.d.ts", "/virtual-roots/index.ts"},
			Host:          rootsHost,
			CompilerOptions: &core.CompilerOptions{
				Lib: []string{"es2022"},
			},
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		libSF := rootsProg.GetSourceFile(defaultLibFile)
		userDeclSF := rootsProg.GetSourceFile("/virtual-roots/user.d.ts")
		if libSF == nil || !rootsProg.IsSourceFileDefaultLibrary(libSF) {
			t.Fatal("expected lib.es2022.d.ts to be recognized as default library on roots Program")
		}
		if userDeclSF == nil || rootsProg.IsSourceFileDefaultLibrary(userDeclSF) {
			t.Fatal("expected user.d.ts not to be classified as default library")
		}
		if got := rootsProg.NonDefaultLibrarySourceFileCount(); got != 2 {
			t.Fatalf("NonDefaultLibrarySourceFileCount = %d, want 2", got)
		}
	})
}

func TestNewFromBoundSourcesPreservesDefaultLibraryFlag(t *testing.T) {
	baseFS := bundled.WrapFS(osvfs.FS())
	virtualFiles := map[string]string{
		"/virtual-es2015/tsconfig.json": `{"compilerOptions":{"target":"es2015","lib":["es2015"],"types":[]},"files":["index.ts"]}`,
		"/virtual-es2015/index.ts":      `interface Array<T> { custom(): T }`,
	}
	fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
	host := hostfs.CreateCompilerHost("/virtual-es2015", fsys)
	cp, err := hostfs.CreateProgram(true, fsys, "/virtual-es2015", "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	boundProg, err := lintprogram.NewFromBoundSources(cp, cp.SourceFiles())
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	defaultLibCount := 0
	for _, sf := range cp.SourceFiles() {
		want := cp.IsSourceFileDefaultLibrary(sf.PathKey())
		got := boundProg.IsSourceFileDefaultLibrary(sf)
		if got != want {
			t.Fatalf("boundProg.IsSourceFileDefaultLibrary(%q) = %t, want %t", sf.FileName(), got, want)
		}
		if want {
			defaultLibCount++
		}
	}
	if defaultLibCount == 0 {
		t.Fatal("expected at least one default library source file in es2015 program")
	}
}

func BenchmarkNonDefaultLibrarySourceFileCount(b *testing.B) {
	cp := buildDeclarationHeavyCompilerProgram(b, 1400)

	b.Run("first-call", func(b *testing.B) {
		fresh := make([]*lintprogram.Program, b.N)
		for i := range b.N {
			fresh[i] = lintprogram.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if got := fresh[i].NonDefaultLibrarySourceFileCount(); got != 1401 {
				b.Fatalf("got %d, want 1401", got)
			}
		}
	})

	b.Run("warm-cached", func(b *testing.B) {
		prog := lintprogram.NewFromCompiler(cp)
		if got := prog.NonDefaultLibrarySourceFileCount(); got != 1401 {
			b.Fatalf("warmup got %d, want 1401", got)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := prog.NonDefaultLibrarySourceFileCount(); got != 1401 {
				b.Fatalf("got %d, want 1401", got)
			}
		}
	})
}

type caseInsensitiveTestFS struct {
	vfs.FS
}

func (f *caseInsensitiveTestFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}

func testParsedCommandLine(opts *core.CompilerOptions, fileNames []string, host compiler.CompilerHost) *tsoptions.ParsedCommandLine {
	cwd := hostfs.HostCurrentDirectory(host)
	rooted := make([]tspath.RootedFilePath, len(fileNames))
	for i, name := range fileNames {
		rooted[i] = tspath.ToRootedFilePath(name, cwd)
	}
	return tsoptions.NewParsedCommandLine(opts, rooted, nil, cwd, host.FS().CaseSensitivity())
}

func TestPlannedCheckerCountRightSizesByDemandAndGraphScale(t *testing.T) {
	const gib = uint64(1) << 30
	mem16G := sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}

	explicitThree := 3
	explicitZero := 0
	explicitHuge := 999
	cases := []struct {
		name           string
		singleThreaded bool
		targets        int
		files          int
		opts           *core.CompilerOptions
		want           int
	}{
		{"single-threaded", true, 200, 5000, nil, 1},
		{"explicit-option", false, 1, 200, &core.CompilerOptions{Checkers: &explicitThree}, 3},
		{"explicit-zero-floor", false, 80, 200, &core.CompilerOptions{Checkers: &explicitZero}, 1},
		{"explicit-clamped-to-256", false, 80, 5000, &core.CompilerOptions{Checkers: &explicitHuge}, 256},
		{"zero-targets", false, 0, 500, nil, 1},
		{"up-to-one-grain", false, 16, 4000, nil, 1},
		{"two-checkers", false, 17, 500, nil, 2},
		{"two-checkers-upper", false, 32, 500, nil, 2},
		{"three-checkers", false, 33, 500, nil, 3},
		{"three-checkers-upper", false, 48, 500, nil, 3},
		{"four-checkers", false, 49, 1200, nil, 4},
		{"large-graph-single-grain", false, 64, 25000, nil, 1},
	}
	for _, tc := range cases {
		if got := lintprogram.PlannedCheckerCountForResources(tc.singleThreaded, tc.targets, tc.files, tc.opts, 8, mem16G); got != tc.want {
			t.Errorf("%s: PlannedCheckerCountForResources = %d, want %d", tc.name, got, tc.want)
		}
	}

	// Verify GOMAXPROCS=1 and GOMAXPROCS=2 cap PlannedCheckerCountForResources directly,
	// and live PlannedCheckerCount respects runtime.GOMAXPROCS(1) regardless of host RAM.
	if got := lintprogram.PlannedCheckerCountForResources(false, 200, 500, nil, 1, mem16G); got != 1 {
		t.Errorf("GOMAXPROCS=1: PlannedCheckerCountForResources = %d, want 1", got)
	}
	if got := lintprogram.PlannedCheckerCountForResources(false, 200, 500, nil, 2, mem16G); got != 2 {
		t.Errorf("GOMAXPROCS=2: PlannedCheckerCountForResources = %d, want 2", got)
	}
	if got := lintprogram.PlannedCheckerCountForResources(false, 64, 64, nil, 8, sysmem.MemoryLimit{Bytes: 256 << 20, Known: true}); got != 1 {
		t.Errorf("256MiB: PlannedCheckerCountForResources = %d, want 1", got)
	}
	previousGOMAXPROCS := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	if got := lintprogram.PlannedCheckerCount(false, 200, 500, nil); got != 1 {
		t.Errorf("live GOMAXPROCS=1: PlannedCheckerCount = %d, want 1", got)
	}
}

func TestRightSizedCheckerPoolWeightScalingExternalLibsAndNoShrink(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	lintprogram.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})
	ctx := t.Context()

	t.Run("10 giant files scale beyond 1 checker while 1 giant file stays at 1", func(t *testing.T) {
		const root = "/reclaimable-giant-files"
		var bigBody strings.Builder
		for j := range 500 {
			fmt.Fprintf(&bigBody, "export function fn_%d(x: number): number { return x + %d; }\n", j, j)
		}
		bigSrc := bigBody.String()
		entries := make(map[string]string, 10)
		names := make([]string, 0, 10)
		for i := range 10 {
			p := tspath.ResolvePath(root, fmt.Sprintf("giant_%02d.ts", i))
			entries[p] = bigSrc
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
		host := hostfs.CreateCompilerHost(root, fsys)
		opts := &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue}

		cfgAll := testParsedCommandLine(opts, names, host)
		rawAll, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfgAll, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram(10 giant): %v", err)
		}
		progAll := lintprogram.NewFromCompiler(rawAll)
		if got := progAll.ConfiguredCheckerCount(); got < 2 {
			t.Fatalf("10 giant files ConfiguredCheckerCount = %d, want >= 2", got)
		}

		cfgOne := testParsedCommandLine(opts, names, host)
		rawOne, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfgOne, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(1, names[:1]),
		)
		if err != nil {
			t.Fatalf("CreateProgram(1 giant): %v", err)
		}
		progOne := lintprogram.NewFromCompiler(rawOne)
		if got := progOne.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("1 giant file ConfiguredCheckerCount = %d, want 1", got)
		}
	})

	t.Run("full-program factory counts external d.ts when skipLibCheck is false", func(t *testing.T) {
		const root = "/reclaimable-external-dts"
		entries := make(map[string]string, 66)
		var imports strings.Builder
		for i := range 64 {
			rel := fmt.Sprintf("node_modules/ext-pkg/m_%02d.d.ts", i)
			entries[tspath.ResolvePath(root, rel)] = fmt.Sprintf("export declare const ext%d: number;\n", i)
			fmt.Fprintf(&imports, "import { ext%d } from 'ext-pkg/m_%02d';\n", i, i)
		}
		entries[tspath.ResolvePath(root, "node_modules/ext-pkg/package.json")] = `{"name":"ext-pkg","version":"1.0.0"}`
		entryPath := tspath.ResolvePath(root, "index.ts")
		entries[entryPath] = imports.String() + "export const ok = 1;\n"

		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
		host := hostfs.CreateCompilerHost(root, fsys)
		for _, skipLibCheck := range []bool{false, true} {
			opts := &core.CompilerOptions{
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				NoLib:            core.TSTrue,
			}
			if skipLibCheck {
				opts.SkipLibCheck = core.TSTrue
			}
			cfg := testParsedCommandLine(opts, []string{entryPath}, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false,
				lintprogram.NewFullProgramReclaimableCheckerPoolFactory(1),
			)
			if err != nil {
				t.Fatalf("skipLibCheck=%v CreateProgram: %v", skipLibCheck, err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			got := prog.ConfiguredCheckerCount()
			if !skipLibCheck && got < 2 {
				t.Fatalf("skipLibCheck=false ConfiguredCheckerCount = %d, want >= 2 (external .d.ts checked)", got)
			}
			if skipLibCheck && got != 1 {
				t.Fatalf("skipLibCheck=true ConfiguredCheckerCount = %d, want 1", got)
			}
		}
	})

	t.Run("non-reclaimable right-sized pool keeps ShrinkCheckersAfterNative a no-op", func(t *testing.T) {
		const root = "/right-sized-no-shrink"
		entries := make(map[string]string, 40)
		names := make([]string, 0, 40)
		for i := range 40 {
			p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			entries[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
		host := hostfs.CreateCompilerHost(root, fsys)
		opts := &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue}
		cfg := testParsedCommandLine(opts, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			lintprogram.NewRightSizedCheckerPoolFactory(len(names), names, false),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 3 {
			t.Fatalf("initial ConfiguredCheckerCount = %d, want 3", got)
		}
		anchor := prog.GetSourceFile(names[0])
		_, release := prog.TypeCheckerForFileExclusive(ctx, anchor)
		release()
		prog.ShrinkCheckersAfterNative(anchor)
		if got := prog.ConfiguredCheckerCount(); got != 3 {
			t.Fatalf("post-ShrinkCheckersAfterNative ConfiguredCheckerCount = %d, want 3 (no-op when allowShrink=false)", got)
		}
	})
}

func TestReclaimableCheckerPoolZeroAllocDeclarationDiagnosticsAndShrink(t *testing.T) {
	const root = "/reclaimable-checker-pool-test"
	const fileCount = 64
	files := make(map[string]string, fileCount+1)
	names := make([]string, 0, fileCount+1)
	// Include a heavy declaration file first to verify non-declaration syntax
	// partitioning still spreads implementation files across all 4 slots.
	heavyDecl := tspath.ResolvePath(root, "ambient.d.ts")
	names = append(names, heavyDecl)
	files[heavyDecl] = strings.Repeat("export declare const sym: number;\n", 400)
	for i := range fileCount {
		name := tspath.ResolvePath(root, fmt.Sprintf("mod_%02d.ts", i))
		names = append(names, name)
		if i == 0 {
			files[name] = "export const seed: number = 1;\nexport function fn0(x = 1): number { return x + seed; }\n"
		} else {
			files[name] = fmt.Sprintf(
				"import { seed } from './mod_%02d';\nexport const val%d: number = seed + %d;\nexport function fn%d(a: number): number { return a + val%d; }\n",
				i-1, i, i, i, i,
			)
		}
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	targetNames := names[1:]

	buildReclaimable := func(targets int, isolatedDecls bool) *lintprogram.Program {
		fourCheckers := 4
		opts := &core.CompilerOptions{
			Module:      core.ModuleKindESNext,
			Declaration: core.TSTrue,
			NoLib:       core.TSTrue,
			Checkers:    &fourCheckers,
		}
		if isolatedDecls {
			opts.IsolatedDeclarations = core.TSTrue
		}
		cfg := testParsedCommandLine(opts, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			lintprogram.NewReclaimableCheckerPoolFactory(targets, targetNames),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		return lintprogram.NewFromCompiler(raw)
	}

	// Pre-initialization shrink caps planned count at 1 without instantiating checkers.
	lazyProg := buildReclaimable(fileCount, false)
	if !lazyProg.HasReclaimableCheckerPool() {
		t.Fatal("expected HasReclaimableCheckerPool() == true")
	}
	if got := lazyProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("initial ConfiguredCheckerCount = %d, want 4", got)
	}
	lazyProg.ShrinkCheckersAfterNative(lazyProg.GetSourceFile(names[1]))
	if got := lazyProg.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("post-pre-init-shrink ConfiguredCheckerCount = %d, want 1", got)
	}

	// Verify zero heap allocations per TypeCheckerForFile borrow/release on warm pool.
	allocProg := buildReclaimable(fileCount, false)
	allocSF := allocProg.GetSourceFile(names[1])
	bgCtx := context.Background()
	_, warmRelease := allocProg.TypeCheckerForFile(bgCtx, allocSF)
	warmRelease()
	if allocs := testing.AllocsPerRun(100, func() {
		_, rel := allocProg.TypeCheckerForFile(bgCtx, allocSF)
		rel()
	}); allocs != 0 {
		t.Fatalf("TypeCheckerForFile allocated %.1f objects/call, want 0", allocs)
	}

	prog := buildReclaimable(fileCount, true)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	seenCheckers := make(map[*checker.Checker]weak.Pointer[checker.Checker])
	// Choose the last implementation file as anchor so anchorIdx != 0.
	anchorSF := prog.GetSourceFile(names[len(names)-1])
	var anchorChecker *checker.Checker
	for _, sf := range prog.SourceFiles() {
		if sf.IsDeclarationFile {
			continue
		}
		c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
		if c == nil {
			done()
			t.Fatal("expected non-nil checker")
		}
		if sf == anchorSF {
			anchorChecker = c
		}
		seenCheckers[c] = weak.Make(c)
		done()
	}
	if len(seenCheckers) != 4 {
		t.Fatalf("expected all 4 checker slots to be used across %d implementation files, got %d", fileCount, len(seenCheckers))
	}

	// Declaration, semantic, and global diagnostics must not self-deadlock on slot locks.
	declBefore := prog.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	semBefore := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, anchorSF)
	globBefore := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)

	nonAnchorWeak := make([]weak.Pointer[checker.Checker], 0, len(seenCheckers)-1)
	for ptr, wp := range seenCheckers {
		if ptr != anchorChecker {
			nonAnchorWeak = append(nonAnchorWeak, wp)
		}
	}
	clear(seenCheckers)

	prog.ShrinkCheckersAfterNative(anchorSF)
	if got := prog.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("ConfiguredCheckerCount after ShrinkCheckersAfterNative = %d, want 1", got)
	}
	for _, sf := range prog.SourceFiles() {
		c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
		if c != anchorChecker {
			done()
			t.Fatal("expected all post-shrink borrows to route to retained anchor checker")
		}
		done()
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := 0
		for _, wp := range nonAnchorWeak {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d non-anchor checkers remained reachable after ShrinkCheckersAfterNative + GC", alive)
		}
		runtime.GC()
		runtime.Gosched()
	}

	declAfter := prog.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	semAfter := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, anchorSF)
	globAfter := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if len(declAfter) != len(declBefore) || len(semAfter) != len(semBefore) || len(globAfter) != len(globBefore) {
		t.Fatalf("diagnostic count changed after shrink: decl %d->%d sem %d->%d glob %d->%d",
			len(declBefore), len(declAfter), len(semBefore), len(semAfter), len(globBefore), len(globAfter))
	}
}

func TestReclaimableCheckerPoolTargetPartitioningAndBoundedWholeProgramDiagnostics(t *testing.T) {
	const root = "/reclaimable-partition-and-diags"
	const totalFiles = 256
	const selectedTargets = 64
	files := make(map[string]string, totalFiles)
	names := make([]string, 0, totalFiles)
	for i := range totalFiles {
		name := tspath.ResolvePath(root, fmt.Sprintf("mod_%03d.ts", i))
		names = append(names, name)
		if i == totalFiles-1 {
			files[name] = "export const bad: number = 'type-error';\n"
		} else {
			files[name] = "export const ok: number = 1234567890;\n"
		}
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)

	t.Run("balances 64 selected targets across all 4 checkers in 256-file program", func(t *testing.T) {
		targetSlice := names[:selectedTargets]
		fourCheckers := 4
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &fourCheckers}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(targetSlice), targetSlice),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}
		countsByChecker := make(map[*checker.Checker]int, 4)
		ctx := t.Context()
		for _, targetName := range targetSlice {
			sf := prog.GetSourceFile(targetName)
			if sf == nil {
				t.Fatalf("missing source file %q", targetName)
			}
			c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
			countsByChecker[c]++
			done()
		}
		if len(countsByChecker) != 4 {
			t.Fatalf("64 targets used %d of 4 checkers, want all 4 active", len(countsByChecker))
		}
		for _, count := range countsByChecker {
			if count != 16 {
				t.Fatalf("checker target distribution = %v, want 16 targets per checker", countsByChecker)
			}
		}
		if diags := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil); len(diags) != 1 {
			t.Fatalf("4-checker whole-program SemanticDiagnostics = %d, want 1", len(diags))
		}
	})

	t.Run("whole-program SemanticDiagnostics with 1 held checker bounds waiters to caller", func(t *testing.T) {
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			lintprogram.NewReclaimableCheckerPoolFactory(1, names[:1]),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 1", got)
		}

		ctx := t.Context()
		_, releaseHeld := prog.TypeCheckerForFileExclusive(ctx, prog.GetSourceFile(names[0]))
		releaseOnce := sync.OnceFunc(releaseHeld)
		defer releaseOnce()

		baseGoroutines := runtime.NumGoroutine()
		started := make(chan struct{})
		diagCh := make(chan []*ast.Diagnostic, 1)
		go func() {
			close(started)
			diagCh <- prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil)
		}()
		<-started
		time.Sleep(25 * time.Millisecond)

		extraGoroutines := runtime.NumGoroutine() - baseGoroutines
		if extraGoroutines > 8 {
			t.Fatalf("whole-program SemanticDiagnostics spawned %d extra goroutines while sole checker was held, want bounded to caller (<= 8, not %d)", extraGoroutines, totalFiles)
		}

		releaseOnce()
		diags := <-diagCh
		if len(diags) != 1 {
			t.Fatalf("1-checker whole-program SemanticDiagnostics = %d, want 1", len(diags))
		}
	})
}

func TestReclaimableCheckerPoolConcurrentQueriesDuringShrink(t *testing.T) {
	const root = "/reclaimable-concurrent-test"
	files := make(map[string]string, 49)
	names := make([]string, 0, 49)
	for i := range 49 {
		name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, name)
		files[name] = fmt.Sprintf("export const x%d = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		lintprogram.NewReclaimableCheckerPoolFactory(49, names),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	ctx := t.Context()
	sources := prog.SourceFiles()

	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			for iter := range 20 {
				sf := sources[(w*7+iter)%len(sources)]
				c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
				if c != nil && len(sf.Statements.Nodes) > 0 {
					_ = c.GetTypeAtLocation(sf.Statements.Nodes[0])
				}
				done()
				_ = prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
			}
		})
	}
	wg.Go(func() {
		prog.ShrinkCheckersAfterNative(sources[0])
	})
	wg.Wait()
}

func TestReclaimableCheckerPoolSymlinkTargetsNoCheckAndPathGC(t *testing.T) {
	t.Run("symlinked source roots match realpath targetPaths across all 4 checkers", func(t *testing.T) {
		tmp := t.TempDir()
		realDir := filepath.Join(tmp, "real")
		linkDir := filepath.Join(tmp, "linked")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		const total = 256
		const targetCount = 64
		rootNames := make([]string, 0, total)
		realTargetPaths := make([]string, 0, targetCount)
		for i := range total {
			fileName := fmt.Sprintf("f_%03d.ts", i)
			realFile := filepath.Join(realDir, fileName)
			if err := os.WriteFile(realFile, []byte("export const value = 1000000;\n"), 0o644); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			rootNames = append(rootNames, tspath.NormalizePath(filepath.Join(linkDir, fileName)))
			if i >= total-targetCount {
				realTargetPaths = append(realTargetPaths, tspath.NormalizePath(realFile))
			}
		}
		cwd := tspath.NormalizePath(tmp)
		fsys := bundled.WrapFS(osvfs.FS())
		host := hostfs.CreateCompilerHost(cwd, fsys)
		fourCheckers := 4
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &fourCheckers}, rootNames, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			lintprogram.NewReclaimableCheckerPoolFactory(targetCount, realTargetPaths),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}
		ctx := t.Context()
		countsByChecker := make(map[*checker.Checker]int, 4)
		for _, rootName := range rootNames[total-targetCount:] {
			sf := prog.GetSourceFile(rootName)
			if sf == nil {
				t.Fatalf("missing source file %q", rootName)
			}
			c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
			countsByChecker[c]++
			done()
		}
		if len(countsByChecker) != 4 {
			t.Fatalf("symlinked targets used %d checkers, want 4", len(countsByChecker))
		}
		for _, count := range countsByChecker {
			if count != 16 {
				t.Fatalf("checker target distribution = %v, want 16 per checker", countsByChecker)
			}
		}
	})

	t.Run("noCheck skips checker materialization on cold and pre-init shrunk pools", func(t *testing.T) {
		const root = "/reclaimable-nocheck-test"
		files := make(map[string]string, 64)
		names := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			names = append(names, name)
			files[name] = fmt.Sprintf("export const bad%d: string = %d;\n", i, i)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		for _, shrinkFirst := range []bool{false, true} {
			cfg := testParsedCommandLine(&core.CompilerOptions{
				NoLib:   core.TSTrue,
				NoCheck: core.TSTrue,
			}, names, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
			)
			if err != nil {
				t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			if shrinkFirst {
				prog.ShrinkCheckersAfterNative(prog.GetSourceFile(names[0]))
			}
			ctx := t.Context()
			if diags := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil); len(diags) != 0 {
				t.Fatalf("noCheck SemanticDiagnostics = %d, want 0", len(diags))
			}
			if lintprogram.HasInitializedReclaimableCheckersForTest(t, raw) {
				t.Fatalf("noCheck materialized checkers (shrinkFirst=%v)", shrinkFirst)
			}
			c, done := prog.TypeCheckerForFileExclusive(ctx, prog.GetSourceFile(names[0]))
			if c == nil {
				t.Fatal("expected checker on explicit TypeCheckerForFileExclusive")
			}
			done()
			if !lintprogram.HasInitializedReclaimableCheckersForTest(t, raw) {
				t.Fatal("expected HasInitializedReclaimableCheckersForTest to report true after explicit checker borrow")
			}
		}
	})

	t.Run("targetPaths backing strings become GC-eligible after partitioning while Program and factory stay live", func(t *testing.T) {
		const root = "/reclaimable-path-gc-test"
		files := make(map[string]string, 32)
		names := make([]string, 0, 32)
		for i := range 32 {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			names = append(names, name)
			files[name] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)

		buildAndPartition := func() (*lintprogram.Program, func(*compiler.Program) compiler.CheckerPool, weak.Pointer[byte]) {
			heapTarget := strings.Clone(strings.Repeat("/", 512) + strings.TrimPrefix(names[0], "/"))
			wp := weak.Make(unsafe.StringData(heapTarget))
			factory := lintprogram.NewReclaimableCheckerPoolFactory(len(names), append([]string{heapTarget}, names[1:]...))
			heapTarget = ""
			_ = heapTarget

			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, factory)
			if err != nil {
				t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			c, done := prog.TypeCheckerForFileExclusive(t.Context(), prog.GetSourceFile(names[0]))
			if c == nil {
				t.Fatal("expected non-nil checker")
			}
			done()
			return prog, factory, wp
		}

		prog, factory, wp := buildAndPartition()
		for range 5 {
			runtime.GC()
		}
		if wp.Value() != nil {
			t.Fatal("targetPaths string backing array remained live after checker-pool partitioning")
		}
		runtime.KeepAlive(prog)
		runtime.KeepAlive(factory)
	})
}

func TestProgramResolutionFSProjectReferenceRedirects(t *testing.T) {
	const root = "/resolution-fs-project-ref"
	files := map[string]string{
		tspath.ResolvePath(root, "tsconfig.json"): `{
  "compilerOptions": { "noLib": true, "module": "ESNext", "moduleResolution": "Bundler" },
  "include": ["src/index.ts"],
  "references": [{ "path": "./child" }]
}`,
		tspath.ResolvePath(root, "src/index.ts"): `export const main = 1;`,
		tspath.ResolvePath(root, "child/tsconfig.json"): `{
  "compilerOptions": { "noLib": true, "composite": true, "outDir": "../dist", "module": "ESNext", "moduleResolution": "Bundler" },
  "include": ["./**/*.ts"]
}`,
		tspath.ResolvePath(root, "child/feature.ts"): `export const feature = 1;`,
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	distDir := tspath.ResolvePath(root, "dist")
	dtsFile := tspath.ResolvePath(root, "dist/feature.d.ts")

	// With source redirects active, ResolutionFS exposes un-emitted output
	// declaration directories and files without retaining *compiler.Program.
	var rawWeak weak.Pointer[compiler.Program]
	func() {
		host := hostfs.CreateCompilerHost(root, fsys)
		raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
		}
		rawWeak = weak.Make(raw)
		prog := lintprogram.NewFromCompiler(raw)
		resFS := prog.ResolutionFS()
		if resFS == nil || resFS == prog.FS() {
			t.Fatal("expected ResolutionFS to wrap p.FS() when project-reference redirects are active")
		}
		if !resFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(distDir)) {
			t.Fatalf("ResolutionFS.DirectoryExists(%q) = false, want true", distDir)
		}
		if !resFS.FileExists(tspath.RootedFilePathFromAbsolute(dtsFile)) {
			t.Fatalf("ResolutionFS.FileExists(%q) = false, want true", dtsFile)
		}
		if resFS.FileExists(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "dist/missing.d.ts"))) {
			t.Fatal("ResolutionFS reported nonexistent declaration file")
		}
		if prog.ResolutionFS() != resFS {
			t.Fatal("expected ResolutionFS to be cached for the Program generation")
		}
	}()
	waitForProgramCacheCollection(t, func() bool { return rawWeak.Value() == nil })

	// Constructing ResolutionFS must not scan the filesystem, and symlinked
	// declaration Realpath lookups must preserve exact requested casing.
	t.Run("zero filesystem calls on init and exact-case symlink Realpath", func(t *testing.T) {
		diskRoot := t.TempDir()
		if realRoot, err := filepath.EvalSymlinks(diskRoot); err == nil {
			diskRoot = realRoot
		}
		writeDisk := func(rel, content string) {
			full := filepath.Join(diskRoot, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		writeDisk("tsconfig.json", `{
  "compilerOptions": { "noLib": true, "module": "ESNext", "moduleResolution": "Bundler" },
  "include": ["src/index.ts"],
  "references": [{ "path": "./child" }]
}`)
		writeDisk("src/index.ts", `export const main = 1;`)
		writeDisk("child/tsconfig.json", `{
  "compilerOptions": { "noLib": true, "composite": true, "outDir": "../dist", "module": "ESNext", "moduleResolution": "Bundler" },
  "include": ["./**/*.ts"]
}`)
		writeDisk("child/feature.ts", `export const feature = 1;`)
		if err := os.MkdirAll(filepath.Join(diskRoot, "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(diskRoot, "node_modules", "lib")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		rootDir := tspath.NormalizePath(diskRoot)
		counter := &countingProgramVFS{FS: bundled.WrapFS(osvfs.FS())}
		host := hostfs.CreateCompilerHost(rootDir, counter)
		raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, counter, rootDir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		counter.calls.Store(0)
		resFS := prog.ResolutionFS()
		if got := counter.calls.Load(); got != 0 {
			t.Fatalf("ResolutionFS() init made %d VFS calls, want 0", got)
		}
		if !resFS.CaseSensitivity().IsCaseSensitive() {
			good := tspath.ResolvePath(rootDir, "node_modules/lib/dist/feature.d.ts")
			bad := tspath.ResolvePath(rootDir, "node_modules/lib/dist/Feature.d.ts")
			if !resFS.FileExists(tspath.RootedFilePathFromAbsolute(good)) || !resFS.FileExists(tspath.RootedFilePathFromAbsolute(bad)) {
				t.Fatal("expected symlinked un-emitted declaration to exist via ResolutionFS")
			}
			wantGood := tspath.ResolvePath(rootDir, "dist/feature.d.ts")
			wantBad := tspath.ResolvePath(rootDir, "dist/Feature.d.ts")
			if got := resFS.Realpath(tspath.RootedPathFromAbsolute(good)); got.AsString() != wantGood {
				t.Fatalf("Realpath(%q) = %q, want %q", good, got, wantGood)
			}
			if got := resFS.Realpath(tspath.RootedPathFromAbsolute(bad)); got.AsString() != wantBad {
				t.Fatalf("Realpath(%q) = %q, want %q", bad, got, wantBad)
			}
		}
	})

	// Without source redirects active, ResolutionFS returns p.FS() unchanged.
	host := hostfs.CreateCompilerHost(root, fsys)
	rawNoRedirect, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	progNoRedirect := lintprogram.NewFromCompiler(rawNoRedirect)
	if progNoRedirect.ResolutionFS() != progNoRedirect.FS() {
		t.Fatal("expected ResolutionFS to equal p.FS() when source redirects are inactive")
	}
	if progNoRedirect.ResolutionFS().FileExists(tspath.RootedFilePathFromAbsolute(dtsFile)) {
		t.Fatal("expected un-emitted declaration file to remain absent when source redirects are inactive")
	}

	t.Run("NewFromBoundSources preserves projectReferenceDtsData", func(t *testing.T) {
		host := hostfs.CreateCompilerHost(root, fsys)
		raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
		}
		bound, err := lintprogram.NewFromBoundSources(raw, raw.GetSourceFiles())
		if err != nil {
			t.Fatalf("NewFromBoundSources: %v", err)
		}
		resFS := bound.ResolutionFS()
		if resFS == nil || resFS == bound.FS() {
			t.Fatal("expected NewFromBoundSources ResolutionFS to preserve project-reference redirects")
		}
		if !resFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(distDir)) {
			t.Fatalf("bound ResolutionFS.DirectoryExists(%q) = false, want true", distDir)
		}
		if !resFS.FileExists(tspath.RootedFilePathFromAbsolute(dtsFile)) {
			t.Fatalf("bound ResolutionFS.FileExists(%q) = false, want true", dtsFile)
		}
	})

	t.Run("separate facades on same compiler Program do not share stale ResolutionFS cache across FS swaps", func(t *testing.T) {
		type swappableFS struct {
			vfs.FS
		}
		extraFile := tspath.ResolvePath(root, "extra.ts")
		baseFS := bundled.WrapFS(osvfs.FS())
		fsV1 := hostfs.NewOverlayVFS(baseFS, files)
		filesV2 := maps.Clone(files)
		filesV2[extraFile] = "export const extra = 1;"
		fsV2 := hostfs.NewOverlayVFS(baseFS, filesV2)
		holder := &swappableFS{FS: fsV1}

		host := hostfs.CreateCompilerHost(root, holder)
		raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, holder, root, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
		}
		prog1 := lintprogram.NewFromCompiler(raw)
		if prog1.ResolutionFS().FileExists(tspath.RootedFilePathFromAbsolute(extraFile)) {
			t.Fatal("facade 1 unexpectedly saw extra.ts before FS swap")
		}

		// Simulate LSP swapping tracker.Inner on a clean reuse of raw.
		holder.FS = fsV2
		prog2 := lintprogram.NewFromCompiler(raw)
		if !prog2.ResolutionFS().FileExists(tspath.RootedFilePathFromAbsolute(extraFile)) {
			t.Fatal("facade 2 observed stale cached ResolutionFS after underlying FS swap")
		}
	})
}

type countingProgramVFS struct {
	vfs.FS
	calls atomic.Int64
}

func (c *countingProgramVFS) FileExists(path tspath.RootedFilePath) bool {
	c.calls.Add(1)
	return c.FS.FileExists(path)
}

func (c *countingProgramVFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	c.calls.Add(1)
	return c.FS.DirectoryExists(path)
}

func (c *countingProgramVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	c.calls.Add(1)
	return c.FS.Realpath(path)
}

func (c *countingProgramVFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	c.calls.Add(1)
	return c.FS.GetAccessibleEntries(path)
}

func TestReclaimableCheckerPoolReplacesCanceledCheckerOnRelease(t *testing.T) {
	const root = "/reclaimable-pool-cancel-test"
	file := tspath.ResolvePath(root, "a.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		file: "export const value: number = 1;\n",
	})
	host := hostfs.CreateCompilerHost(root, fs)
	cfg := tsoptions.NewParsedCommandLine(
		&core.CompilerOptions{
			Strict:       core.TSTrue,
			NoEmit:       core.TSTrue,
			SkipLibCheck: core.TSTrue,
		},
		[]tspath.RootedFilePath{tspath.RootedFilePathFromAbsolute(file)},
		nil,
		hostfs.HostCurrentDirectory(host),
		host.FS().CaseSensitivity(),
	)
	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		lintprogram.NewReclaimableCheckerPoolFactory(1, []string{file}),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	sf := prog.GetSourceFile(file)
	if sf == nil {
		t.Fatal("source file missing")
	}

	c1, done1 := prog.TypeCheckerForFileExclusive(t.Context(), sf)
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	// Calling GetSuggestionDiagnostics with an already-canceled context sets c1.wasCanceled = true.
	_ = c1.GetSuggestionDiagnostics(canceledCtx, sf)
	if !c1.WasCanceled() {
		done1()
		t.Fatal("expected checker to record WasCanceled after canceled diagnostics call")
	}
	done1()
	if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
		t.Fatalf("expected canceled checker to be lazily dropped on release, got %d materialized", got)
	}

	// Next lease MUST receive a fresh non-canceled checker and not panic on diagnostics.
	c2, done2 := prog.TypeCheckerForFileExclusive(t.Context(), sf)
	if c2 == c1 {
		done2()
		t.Fatal("expected reclaimableCheckerPool to replace canceled checker on release")
	}
	if c2.WasCanceled() {
		done2()
		t.Fatal("replacement checker unexpectedly marked WasCanceled")
	}
	_ = c2.GetSuggestionDiagnostics(t.Context(), sf)

	// Re-cancel and verify GlobalDiagnostics after release cleanly materializes
	// a fresh non-canceled checker instead of panicking or returning empty globals.
	_ = c2.GetSuggestionDiagnostics(canceledCtx, sf)
	if !c2.WasCanceled() {
		done2()
		t.Fatal("expected c2 to record WasCanceled")
	}
	done2()
	if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
		t.Fatalf("expected second canceled checker to be lazily dropped, got %d materialized", got)
	}
	_ = prog.CompilerQueries().Diagnostics(t.Context(), lintprogram.GlobalDiagnostics, nil)
	if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
		t.Fatalf("expected GlobalDiagnostics after cancel release to materialize 1 fresh checker, got %d", got)
	}
}

func TestProgramPackageNamesImmutableAcrossDiskManifestEdits(t *testing.T) {
	buildDiskProgram := func(t *testing.T) (string, *lintprogram.Program, string) {
		t.Helper()
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		write := func(rel, content string) string {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		manifestPath := write("node_modules/@types/ambient/package.json", `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`)
		declPath := write("node_modules/@types/ambient/index.d.ts", `declare const AMBIENT: number;`+"\n")
		write("node_modules/@types/ambient/other.d.ts", `declare const OTHER: number;`+"\n")
		mainPath := write("main.ts", `export const x = AMBIENT;`+"\n")

		normDir := tspath.NormalizePath(dir)
		host := hostfs.CreateCompilerHost(normDir, osvfs.FS())
		raw, err := hostfs.CreateProgramFromOptions(
			false,
			&core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				Types:            []string{"ambient"},
			},
			[]string{tspath.NormalizePath(mainPath)},
			host,
		)
		if err != nil {
			t.Fatal(err)
		}
		return manifestPath, lintprogram.NewFromCompiler(raw), tspath.NormalizePath(declPath)
	}

	t.Run("PackageNamesForSourceFile before edit and SourceFilePackageNames after edit agree", func(t *testing.T) {
		manifestPath, prog, declPath := buildDiskProgram(t)
		sf := prog.GetSourceFile(declPath)
		if sf == nil {
			t.Fatalf("expected %s in program", declPath)
		}
		before := prog.PackageNamesForSourceFile(sf)
		if len(before) != 1 || before[0] != "@types/ambient/index.d.ts" {
			t.Fatalf("PackageNamesForSourceFile before edit = %v, want [@types/ambient/index.d.ts]", before)
		}

		// Mutate manifest on disk to point to other.d.ts and delete index.d.ts.
		if err := os.WriteFile(manifestPath, []byte(`{"name":"@types/ambient","version":"1.0.0","types":"other.d.ts"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.FromSlash(declPath)); err != nil {
			t.Fatal(err)
		}

		after := prog.SourceFilePackageNames()
		if len(after) != 1 || after[0].Name != "@types/ambient/index.d.ts" {
			t.Fatalf("SourceFilePackageNames after disk edit = %+v, want [@types/ambient/index.d.ts]", after)
		}
	})

	t.Run("both queries run after disk edit still preserve Program-time package identity", func(t *testing.T) {
		manifestPath, prog, declPath := buildDiskProgram(t)
		sf := prog.GetSourceFile(declPath)
		if sf == nil {
			t.Fatalf("expected %s in program", declPath)
		}

		if err := os.WriteFile(manifestPath, []byte(`{"name":"@types/ambient","version":"1.0.0","types":"other.d.ts"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		byFile := prog.PackageNamesForSourceFile(sf)
		if len(byFile) != 1 || byFile[0] != "@types/ambient/index.d.ts" {
			t.Fatalf("PackageNamesForSourceFile after edit = %v, want [@types/ambient/index.d.ts]", byFile)
		}
		ordered := prog.SourceFilePackageNames()
		if len(ordered) != 1 || ordered[0].Name != "@types/ambient/index.d.ts" {
			t.Fatalf("SourceFilePackageNames after edit = %+v, want [@types/ambient/index.d.ts]", ordered)
		}
	})

	t.Run("wildcard types snapshot remains immutable across post-construction typeRoot edits", func(t *testing.T) {
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		write := func(rel, content string) string {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		write("node_modules/overrides/package.json", `{"name":"overrides","version":"1.0.0"}`)
		write("node_modules/overrides/ambient.d.ts", "interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n")
		write("node_modules/borrow/package.json", `{"name":"borrow","version":"1.0.0","types":"../overrides/ambient.d.ts"}`)
		write("node_modules/middle/ambient/index.d.ts", "declare const SHADOWED: number;\n")
		write("node_modules/middle/zeta/package.json", `{"name":"zeta","version":"1.0.0","types":"index.d.ts"}`)
		write("node_modules/middle/zeta/index.d.ts", "import 'borrow';\ndeclare const ZETA: number;\n")
		mainPath := write("main.ts", "export const fn = runAmbient;\n")

		normDir := tspath.NormalizePath(dir)
		host := hostfs.CreateCompilerHost(normDir, osvfs.FS())
		raw, err := hostfs.CreateProgramFromOptions(
			false,
			&core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots: []tspath.RootedDirectoryPath{
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/overrides")),
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/middle")),
				},
				Types: []string{"*"},
			},
			[]string{tspath.NormalizePath(mainPath)},
			host,
		)
		if err != nil {
			t.Fatal(err)
		}
		prog := lintprogram.NewFromCompiler(raw)

		// Remove the triggering directory after Program construction.
		if err := os.RemoveAll(filepath.Join(dir, "node_modules", "middle", "ambient")); err != nil {
			t.Fatal(err)
		}

		entries := prog.SourceFilePackageNames()
		got := make([]string, len(entries))
		for i, entry := range entries {
			got[i] = entry.Name
		}
		want := []string{"overrides/ambient.d.ts", "zeta/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames after typeRoot deletion = %v, want %v", got, want)
		}
	})

	t.Run("empty directory added between compiler creation and adapter does not change package owner", func(t *testing.T) {
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		write := func(rel, content string) string {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		write("node_modules/lib/safe/index.d.ts", "interface SafeTask extends Promise<void> {}\ndeclare function runSafe(): SafeTask;\n")
		write("node_modules/one/zeta/package.json", `{"name":"@types/zeta","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`)
		write("node_modules/two/alfa/package.json", `{"name":"@types/alfa","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`)
		mainPath := write("main.ts", "export const fn = runSafe;\n")

		normDir := tspath.NormalizePath(dir)
		host := hostfs.CreateCompilerHost(normDir, osvfs.FS())
		raw, err := hostfs.CreateProgramFromOptions(
			false,
			&core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots: []tspath.RootedDirectoryPath{
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/one")),
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/two")),
				},
				Types: []string{"*"},
			},
			[]string{tspath.NormalizePath(mainPath)},
			host,
		)
		if err != nil {
			t.Fatal(err)
		}

		// Create an empty directory in the first typeRoot after compiler.NewProgram
		// and before NewFromCompiler adapts the program.
		if err := os.MkdirAll(filepath.Join(dir, "node_modules", "one", "alfa"), 0o755); err != nil {
			t.Fatal(err)
		}

		prog := lintprogram.NewFromCompiler(raw)
		entries := prog.SourceFilePackageNames()
		got := make([]string, len(entries))
		for i, entry := range entries {
			got[i] = entry.Name
		}
		if len(got) != 1 || got[0] != "@types/zeta" {
			t.Fatalf("SourceFilePackageNames after mid-gap empty dir = %v, want single @types/zeta entry", got)
		}
	})

	t.Run("wildcard types adaptation and package map perform zero extra filesystem operations", func(t *testing.T) {
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		write := func(rel, content string) string {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		const count = 16
		write("node_modules/overrides/package.json", `{"name":"overrides","version":"1.0.0"}`)
		for i := range count {
			hName := fmt.Sprintf("h%04d", i)
			write("node_modules/overrides/"+hName+".d.ts", fmt.Sprintf("declare const H_%04d: number;\n", i))
			if err := os.MkdirAll(filepath.Join(dir, "node_modules", "middle", hName), 0o755); err != nil {
				t.Fatal(err)
			}
			vName := fmt.Sprintf("v%04d", i)
			write("node_modules/middle/"+vName+"/package.json", fmt.Sprintf(`{"name":%q,"version":"1.0.0","types":"index.d.ts"}`, vName))
			write("node_modules/middle/"+vName+"/index.d.ts", fmt.Sprintf("declare const V_%04d: number;\n", i))
		}
		if err := os.MkdirAll(filepath.Join(dir, "node_modules", "last"), 0o755); err != nil {
			t.Fatal(err)
		}
		mainPath := write("main.ts", "export const x = H_0000 + V_0000;\n")

		normDir := tspath.NormalizePath(dir)
		counter := &countingProgramVFS{FS: osvfs.FS()}
		host := hostfs.CreateCompilerHost(normDir, counter)
		raw, err := hostfs.CreateProgramFromOptions(
			true,
			&core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots: []tspath.RootedDirectoryPath{
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/overrides")),
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/middle")),
					tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/last")),
				},
				Types: []string{"*"},
			},
			[]string{tspath.NormalizePath(mainPath)},
			host,
		)
		if err != nil {
			t.Fatal(err)
		}

		counter.calls.Store(0)
		prog := lintprogram.NewFromCompiler(raw)
		if got := counter.calls.Load(); got != 0 {
			t.Fatalf("NewFromCompiler made %d VFS calls, want 0", got)
		}
		if prog.ResolutionFS() != prog.FS() {
			t.Fatal("expected ResolutionFS to equal prog.FS() when source redirects are inactive")
		}
		entries := prog.SourceFilePackageNames()
		if got := counter.calls.Load(); got != 0 {
			t.Fatalf("SourceFilePackageNames made %d VFS calls, want 0", got)
		}
		if len(entries) != count*2 {
			t.Fatalf("len(SourceFilePackageNames) = %d, want %d", len(entries), count*2)
		}
	})

	t.Run("directly constructed compiler.NewProgram stays immutable when empty dir added before first query", func(t *testing.T) {
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		write := func(rel, content string) string {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		write("node_modules/lib/safe/index.d.ts", "interface SafeTask extends Promise<void> {}\ndeclare function runSafe(): SafeTask;\n")
		write("node_modules/one/zeta/package.json", `{"name":"@types/zeta","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`)
		write("node_modules/two/alfa/package.json", `{"name":"@types/alfa","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`)
		mainPath := write("main.ts", "export const fn = runSafe;\n")

		normDir := tspath.NormalizePath(dir)
		counter := &countingProgramVFS{FS: osvfs.FS()}
		buildDirect := func() *lintprogram.Program {
			plainHost := compiler.NewCompilerHost(counter, bundled.LibPath(), nil, nil, nil)
			cfg := tsoptions.NewParsedCommandLine(
				&core.CompilerOptions{
					NoLib:            core.TSTrue,
					Module:           core.ModuleKindESNext,
					ModuleResolution: core.ModuleResolutionKindBundler,
					TypeRoots: []tspath.RootedDirectoryPath{
						tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/one")),
						tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/two")),
					},
					Types: []string{"*"},
				},
				[]tspath.RootedFilePath{tspath.RootedFilePath(tspath.NormalizePath(mainPath))},
				nil,
				tspath.RootedDirectoryPath(normDir),
				counter.CaseSensitivity(),
			)
			raw, progErr := compiler.NewProgram(t.Context(), compiler.ProgramOptions{
				Config:         cfg,
				SingleThreaded: core.TSTrue,
				Host:           plainHost,
			})
			if progErr != nil {
				t.Fatal(progErr)
			}
			raw.BindSourceFiles()
			return lintprogram.NewFromCompiler(raw)
		}

		prog1 := buildDirect()
		prog2 := buildDirect()

		first := prog1.SourceFilePackageNames()
		if len(first) != 1 || first[0].Name != "@types/zeta" {
			t.Fatalf("first direct Program SourceFilePackageNames = %+v, want @types/zeta", first)
		}

		// Create empty node_modules/one/alfa after both Programs and adapters exist.
		if err := os.MkdirAll(filepath.Join(dir, "node_modules", "one", "alfa"), 0o755); err != nil {
			t.Fatal(err)
		}

		counter.calls.Store(0)
		second := prog2.SourceFilePackageNames()
		if got := counter.calls.Load(); got != 0 {
			t.Fatalf("direct Program SourceFilePackageNames made %d VFS calls, want 0", got)
		}
		if len(second) != 1 || second[0].Name != "@types/zeta" {
			t.Fatalf("second direct Program SourceFilePackageNames = %+v, want @types/zeta", second)
		}
	})
}

// cspell:ignore subé outeré aliasx ndex
func TestProgramPackageNamesReviewRegressions(t *testing.T) {
	buildProgram := func(t *testing.T, opts *core.CompilerOptions, rootRel string, files map[string]string) (string, *lintprogram.Program) {
		t.Helper()
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		for rel, content := range files {
			full := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		normDir := tspath.NormalizePath(dir)
		resolvedOpts := opts.Clone()
		if len(resolvedOpts.TypeRoots) > 0 {
			roots := make([]tspath.RootedDirectoryPath, len(resolvedOpts.TypeRoots))
			for i, root := range resolvedOpts.TypeRoots {
				roots[i] = tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, string(root)))
			}
			resolvedOpts.TypeRoots = roots
		}
		if len(resolvedOpts.RootDirs) > 0 {
			roots := make([]tspath.RootedDirectoryPath, len(resolvedOpts.RootDirs))
			for i, root := range resolvedOpts.RootDirs {
				roots[i] = tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, string(root)))
			}
			resolvedOpts.RootDirs = roots
		}
		host := hostfs.CreateCompilerHost(normDir, osvfs.FS())
		raw, err := hostfs.CreateProgramFromOptions(
			false,
			resolvedOpts,
			[]string{tspath.ResolvePath(normDir, rootRel)},
			host,
		)
		if err != nil {
			t.Fatal(err)
		}
		return normDir, lintprogram.NewFromCompiler(raw)
	}

	packageNames := func(prog *lintprogram.Program) []string {
		entries := prog.SourceFilePackageNames()
		out := make([]string, len(entries))
		for i, e := range entries {
			out[i] = e.Name
		}
		return out
	}

	t.Run("nested package in Unicode project path keeps child identity over parent export probe", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			module core.ModuleKind
			res    core.ModuleResolutionKind
		}{
			{name: "Bundler", module: core.ModuleKindESNext, res: core.ModuleResolutionKindBundler},
			{name: "Node16", module: core.ModuleKindNode16, res: core.ModuleResolutionKindNode16},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, prog := buildProgram(t, &core.CompilerOptions{
					NoLib:            core.TSTrue,
					Module:           tc.module,
					ModuleResolution: tc.res,
				}, "项目/main.ts", map[string]string{
					"项目/node_modules/outer/package.json":     `{"name":"outer","version":"1.0.0"}`,
					"项目/node_modules/outer/sub/package.json": `{"name":"child","version":"1.0.0","types":"../gen/index.d.ts"}`,
					"项目/node_modules/outer/gen/index.d.ts":   "export interface SafeTask extends Promise<void> {}\nexport declare function runAmbient(): SafeTask;\n",
					"项目/main.ts": "import { runAmbient } from 'outer/sub';\nexport const fn = runAmbient;\n",
				})
				got := packageNames(prog)
				want := []string{"child"}
				if !slices.Equal(got, want) {
					t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
				}
			})
		}

		t.Run("parent exports map overrides nested manifest in Unicode project path", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
			}, "项目/main.ts", map[string]string{
				"项目/node_modules/outeré/package.json":     `{"name":"outer","version":"1.0.0","exports":{"./sub":"./gen/index.d.ts"}}`,
				"项目/node_modules/outeré/sub/package.json": `{"name":"child","version":"1.0.0","types":"../gen/index.d.ts"}`,
				"项目/node_modules/outeré/gen/index.d.ts":   "export declare const VALUE: number;\n",
				"项目/main.ts": "import { VALUE } from 'outeré/sub';\nexport const v = VALUE;\n",
			})
			got := packageNames(prog)
			want := []string{"outer/gen/index.d.ts"}
			if !slices.Equal(got, want) {
				t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
			}
		})

		t.Run("nested package with missing parent manifest keeps child identity", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
			}, "项目/main.ts", map[string]string{
				"项目/node_modules/outer/sub/package.json": `{"name":"child","version":"1.0.0","types":"../gen/index.d.ts"}`,
				"项目/node_modules/outer/gen/index.d.ts":   "export declare const VALUE: number;\n",
				"项目/main.ts": "import { VALUE } from 'outer/sub';\nexport const v = VALUE;\n",
			})
			got := packageNames(prog)
			want := []string{"child"}
			if !slices.Equal(got, want) {
				t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
			}
		})
	})

	t.Run("wildcard type discovery preserves standalone declarations and their imports", func(t *testing.T) {
		t.Run("standalone declaration beside first root manifest", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots:        []tspath.RootedDirectoryPath{"./node_modules/overrides", "./node_modules/@types"},
				Types:            []string{"*"},
			}, "main.ts", map[string]string{
				"node_modules/overrides/package.json":      `{"name":"overrides","version":"1.0.0"}`,
				"node_modules/overrides/ambient.d.ts":      "interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n",
				"node_modules/@types/ambient/package.json": `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/ambient/index.d.ts":   "declare const SHADOWED: number;\n",
				"main.ts":                                  "export const fn = runAmbient;\n",
			})
			got := packageNames(prog)
			want := []string{"overrides/ambient.d.ts"}
			if !slices.Equal(got, want) {
				t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
			}
		})

		t.Run("standalone declaration in custom typeRoot still traverses npm dependencies", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots:        []tspath.RootedDirectoryPath{"./types", "./node_modules/@types"},
				Types:            []string{"*"},
			}, "main.ts", map[string]string{
				"types/ambient.d.ts":                       "import { SafeTask } from 'tasks';\ndeclare global { function runAmbient(): SafeTask; }\n",
				"node_modules/tasks/package.json":          `{"name":"tasks","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/tasks/index.d.ts":            "export interface SafeTask extends Promise<void> {}\n",
				"node_modules/@types/ambient/package.json": `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/ambient/index.d.ts":   "declare const SHADOWED: number;\n",
				"main.ts":                                  "export const fn = runAmbient;\n",
			})
			got := packageNames(prog)
			want := []string{"tasks/index.d.ts"}
			if !slices.Equal(got, want) {
				t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
			}
		})

		t.Run("standalone declaration importing later wildcard package preserves first-discovered order", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots:        []tspath.RootedDirectoryPath{"./types", "./node_modules/@types"},
				Types:            []string{"*"},
			}, "main.ts", map[string]string{
				"types/aaa.d.ts":                       "import { X } from 'zzz';\ndeclare global { const FROM_AAA: typeof X; }\n",
				"node_modules/@types/aaa/package.json": `{"name":"@types/aaa","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/aaa/index.d.ts":   "declare const UNUSED: number;\n",
				"node_modules/@types/zzz/package.json": `{"name":"@types/zzz","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/zzz/index.d.ts":   "export declare const X: number;\n",
				"node_modules/zzz/package.json":        `{"name":"zzz","version":"1.0.0","types":"../@types/zzz/index.d.ts"}`,
				"main.ts":                              "export const x = FROM_AAA;\n",
			})
			got := packageNames(prog)
			// aaa runs first and imports zzz (`zzz/../@types/zzz/index.d.ts`), winning
			// over the later automatic `@types/zzz` directive.
			if len(got) != 1 || got[0] != "zzz" {
				t.Fatalf("SourceFilePackageNames = %v, want single zzz entry from aaa import", got)
			}
		})

		t.Run("standalone declaration in Unicode project path preserves package identity", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots:        []tspath.RootedDirectoryPath{"./项目/node_modules/overrides", "./项目/node_modules/@types"},
				Types:            []string{"*"},
			}, "项目/main.ts", map[string]string{
				"项目/node_modules/overrides/package.json":      `{"name":"overrides","version":"1.0.0"}`,
				"项目/node_modules/overrides/ambient.d.ts":      "declare const UNICODE_OVERRIDE: number;\n",
				"项目/node_modules/@types/ambient/package.json": `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`,
				"项目/node_modules/@types/ambient/index.d.ts":   "declare const SHADOWED: number;\n",
				"项目/main.ts": "export const x = UNICODE_OVERRIDE;\n",
			})
			got := packageNames(prog)
			want := []string{"overrides/ambient.d.ts"}
			if !slices.Equal(got, want) {
				t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
			}
		})
	})

	t.Run("wildcard type root sorts Unicode directories in UTF-16 order instead of UTF-8 order", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{"./types"},
			Types:            []string{"*"},
		}, "main.ts", map[string]string{
			"types/𠀀/package.json": `{"name":"first","version":"1.0.0","types":"../common.d.ts"}`,
			"types/Ａ/package.json": `{"name":"second","version":"1.0.0","types":"../common.d.ts"}`,
			"types/common.d.ts":    "interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n",
			"main.ts":              "export const fn = runAmbient;\n",
		})
		got := packageNames(prog)
		if len(got) != 1 || (got[0] != "first" && !strings.HasPrefix(got[0], "first/")) {
			t.Fatalf("SourceFilePackageNames = %v, want single first entry (UTF-16 U+20000 < U+FF21)", got)
		}
	})

	t.Run("libReplacement triple-slash reference does not reorder automatic wildcard types behind later imports", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			Lib:              []string{"lib.es2015.d.ts", "lib.dom.d.ts"},
			LibReplacement:   core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{"./node_modules/@types"},
			Types:            []string{"*"},
			SkipLibCheck:     core.TSTrue,
		}, "main.ts", map[string]string{
			"node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@typescript/lib-dom/index.d.ts":   "/// <reference types=\"alpha\" />\ndeclare const DOM_REPLACED: number;\n",
			"node_modules/@types/alpha/package.json":        `{"name":"@types/alpha","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/alpha/index.d.ts":          "interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n",
			"node_modules/@types/beta/package.json":         `{"name":"@types/beta","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/beta/index.d.ts":           "import 'runtime-alias';\ndeclare const BETA: number;\n",
			"node_modules/runtime-alias/package.json":       `{"name":"runtime-alias","version":"1.0.0","types":"../@types/alpha/index.d.ts"}`,
			"main.ts": "export const fn = runAmbient;\n",
		})
		got := packageNames(prog)
		if !slices.Contains(got, "@types/alpha/index.d.ts") {
			t.Fatalf("SourceFilePackageNames = %v, want @types/alpha/index.d.ts", got)
		}
		for _, name := range got {
			if name == "runtime-alias" || strings.HasPrefix(name, "runtime-alias/") {
				t.Fatalf("SourceFilePackageNames = %v, unexpectedly assigned alpha declaration to runtime-alias", got)
			}
		}
	})

	t.Run("libReplacement triple-slash reference to later wildcard package preserves alphabetical Map insertion order", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			Lib:              []string{"lib.es2015.d.ts", "lib.dom.d.ts"},
			LibReplacement:   core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{"./node_modules/@types"},
			Types:            []string{"*"},
			SkipLibCheck:     core.TSTrue,
		}, "main.ts", map[string]string{
			"node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@typescript/lib-dom/index.d.ts":   "/// <reference types=\"zeta\" />\ndeclare const DOM_REPLACED: number;\n",
			"node_modules/@types/alpha/package.json":        `{"name":"@types/alpha","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/alpha/index.d.ts":          "declare const ALPHA: number;\n",
			"node_modules/@types/beta/package.json":         `{"name":"@types/beta","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/beta/index.d.ts":           "declare const BETA: number;\n",
			"node_modules/@types/zeta/package.json":         `{"name":"@types/zeta","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/zeta/index.d.ts":           "declare const ZETA: number;\n",
			"main.ts":                                       "export const out = ALPHA + BETA + ZETA;\n",
		})
		got := packageNames(prog)
		want := []string{"@types/alpha/index.d.ts", "@types/beta/index.d.ts", "@types/zeta/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
		}
	})

	t.Run("libReplacement preserves alpha package when declaration lives outside typeRoot or lib filename contains apostrophe", func(t *testing.T) {
		t.Run("declaration outside typeRoot", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				Lib:              []string{"lib.es2015.d.ts", "lib.dom.d.ts"},
				LibReplacement:   core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots:        []tspath.RootedDirectoryPath{"./node_modules/@types"},
				Types:            []string{"*"},
				SkipLibCheck:     core.TSTrue,
			}, "main.ts", map[string]string{
				"node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@typescript/lib-dom/index.d.ts":   "/// <reference types=\"alpha\" />\ndeclare const DOM_REPLACED: number;\n",
				"node_modules/@types/alpha/package.json":        `{"name":"@types/alpha","version":"1.0.0","types":"../../generated/alpha/index.d.ts"}`,
				"node_modules/generated/alpha/index.d.ts":       "interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n",
				"node_modules/@types/beta/package.json":         `{"name":"@types/beta","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/beta/index.d.ts":           "import 'runtime-alias';\ndeclare const BETA: number;\n",
				"node_modules/runtime-alias/package.json":       `{"name":"runtime-alias","version":"1.0.0","types":"../generated/alpha/index.d.ts"}`,
				"main.ts": "export const fn = runAmbient;\n",
			})
			got := packageNames(prog)
			if len(got) != 2 || got[0] != "@types/alpha" || got[1] != "@types/beta/index.d.ts" {
				t.Fatalf("SourceFilePackageNames = %v, want [@types/alpha @types/beta/index.d.ts]", got)
			}
		})

		t.Run("replacement lib filename contains apostrophe", func(t *testing.T) {
			_, prog := buildProgram(t, &core.CompilerOptions{
				Lib:              []string{"lib.es2015.d.ts", "lib.dom.d.ts"},
				LibReplacement:   core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				TypeRoots:        []tspath.RootedDirectoryPath{"./node_modules/@types"},
				Types:            []string{"*"},
				SkipLibCheck:     core.TSTrue,
			}, "main.ts", map[string]string{
				"node_modules/@typescript/lib-dom/package.json":    `{"name":"@typescript/lib-dom","version":"1.0.0","types":"it's-a-lib.d.ts"}`,
				"node_modules/@typescript/lib-dom/it's-a-lib.d.ts": "/// <reference types=\"alpha\" />\ndeclare const DOM_REPLACED: number;\n",
				"node_modules/@types/alpha/package.json":           `{"name":"@types/alpha","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/alpha/index.d.ts":             "interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n",
				"node_modules/@types/beta/package.json":            `{"name":"@types/beta","version":"1.0.0","types":"index.d.ts"}`,
				"node_modules/@types/beta/index.d.ts":              "import 'runtime-alias';\ndeclare const BETA: number;\n",
				"node_modules/runtime-alias/package.json":          `{"name":"runtime-alias","version":"1.0.0","types":"../@types/alpha/index.d.ts"}`,
				"main.ts": "export const fn = runAmbient;\n",
			})
			got := packageNames(prog)
			if len(got) != 2 || got[0] != "@types/alpha/index.d.ts" || got[1] != "@types/beta/index.d.ts" {
				t.Fatalf("SourceFilePackageNames = %v, want [@types/alpha/index.d.ts @types/beta/index.d.ts]", got)
			}
		})
	})

	t.Run("custom non-comparable value-struct vfs.FS does not panic with wildcard types", func(t *testing.T) {
		type mapFieldFS struct {
			vfs.FS
			meta map[string]bool
		}
		dir := t.TempDir()
		if realDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = realDir
		}
		write := func(rel, content string) string {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		write("node_modules/@types/ambient/package.json", `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`)
		write("node_modules/@types/ambient/index.d.ts", "declare const AMBIENT: number;\n")
		write("main.ts", "export const x = AMBIENT;\n")
		write("tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","types":["*"]},"files":["./main.ts"]}`)

		normDir := tspath.NormalizePath(dir)
		fsys := mapFieldFS{FS: bundled.WrapFS(osvfs.FS()), meta: map[string]bool{"ok": true}}
		host := hostfs.CreateCompilerHost(normDir, fsys)
		raw, err := hostfs.CreateProgram(true, fsys, normDir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgram with non-comparable value-struct vfs.FS: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		got := packageNames(prog)
		want := []string{"@types/ambient/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
		}
	})

	t.Run("explicit standalone declaration in types stays after wildcard expansion", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{"./node_modules/company-types"},
			Types:            []string{"*", "alpha"},
		}, "main.ts", map[string]string{
			"node_modules/company-types/alpha.d.ts":      "/// <reference path=\"../sdk/index.d.ts\" />\ndeclare const ALPHA: number;\n",
			"node_modules/company-types/zeta/index.d.ts": "import { SafeTask } from 'sdk';\ndeclare global { function runSafe(): SafeTask; }\n",
			"node_modules/sdk/package.json":              `{"name":"sdk","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/sdk/index.d.ts":                "export interface SafeTask extends Promise<void> {}\n",
			"main.ts":                                    "export const fn = runSafe;\n",
		})
		got := packageNames(prog)
		want := []string{"sdk/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
		}
	})

	t.Run("empty string package version still recovers PackageId in Unicode and relative paths", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, "src/项目/main.ts", map[string]string{
			"src/项目/node_modules/typed/package.json": `{"name":"typed","version":"","types":"index.d.ts"}`,
			"src/项目/node_modules/typed/index.d.ts":   "export declare const VALUE: number;\n",
			"rel-pkg/package.json":                   `{"name":"rel-pkg","version":"","types":"index.d.ts"}`,
			"rel-pkg/index.d.ts":                     "export declare const REL: number;\n",
			"src/项目/main.ts":                         "import { VALUE } from 'typed';\nimport { REL } from '../../rel-pkg';\nexport const out = VALUE + REL;\n",
		})
		got := packageNames(prog)
		want := []string{"typed/index.d.ts", "rel-pkg/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
		}
	})

	t.Run("unsuccessful paths candidate with exports or non-matching typesVersions does not steal package identity", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			manifest string
		}{
			{
				name:     "exports pointing to missing files",
				manifest: `{"name":"preview","version":"1.0.0","types":"./dist/index.d.ts","exports":{".":{"types":"./dist/index.d.ts"}}}`,
			},
			{
				name:     "non-matching typesVersions range",
				manifest: `{"name":"preview","version":"1.0.0","types":"./dist/index.d.ts","typesVersions":{"<4.0":{"*":["./legacy/*"]}}}`,
			},
			{
				name:     "matching typesVersions pointing to missing files",
				manifest: `{"name":"preview","version":"1.0.0","typesVersions":{"*":{"*":["./missing/*"]}}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if realDir, err := filepath.EvalSymlinks(dir); err == nil {
					dir = realDir
				}
				write := func(rel, content string) {
					full := filepath.Join(dir, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				write("overrides/client/package.json", tc.manifest)
				write("node_modules/sdk/package.json", `{"name":"sdk","version":"1.0.0","types":"index.d.ts"}`)
				write("node_modules/sdk/index.d.ts", "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n")
				write("main.ts", "import { run } from 'client';\nexport const fn = run;\n")
				write("tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"client":["./overrides/client","./node_modules/sdk"]}},"files":["./main.ts"]}`)

				normDir := tspath.NormalizePath(dir)
				fsys := bundled.WrapFS(osvfs.FS())
				host := hostfs.CreateCompilerHost(normDir, fsys)
				raw, err := hostfs.CreateProgram(false, fsys, normDir, "tsconfig.json", host)
				if err != nil {
					t.Fatal(err)
				}
				got := packageNames(lintprogram.NewFromCompiler(raw))
				want := []string{"sdk/index.d.ts"}
				if !slices.Equal(got, want) {
					t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("relative import entering a rootDirs virtual root recovers package name", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			RootDirs:         []tspath.RootedDirectoryPath{"./node_modules/gateway/views", "./generated/views"},
		}, "main.ts", map[string]string{
			"node_modules/gateway/package.json": `{"name":"gateway","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/gateway/index.d.ts":   "export { run } from './views/sdk';\n",
			"generated/views/sdk/package.json":  `{"name":"sdk","version":"1.0.0","types":"index.d.ts"}`,
			"generated/views/sdk/index.d.ts":    "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
			"main.ts":                           "import { run } from 'gateway';\nexport const fn = run;\n",
		})
		got := packageNames(prog)
		want := []string{"gateway/index.d.ts", "sdk/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
		}
	})

	t.Run("explicit type-package subpath in types stays after wildcard expansion", func(t *testing.T) {
		_, prog := buildProgram(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			Types:            []string{"*", "alpha/extra"},
		}, "main.ts", map[string]string{
			"node_modules/@types/alpha/package.json":     `{"name":"@types/alpha","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/alpha/index.d.ts":       "declare const ALPHA: number;\n",
			"node_modules/@types/alpha/extra/index.d.ts": "/// <reference path=\"../../../sdk/index.d.ts\" />\ndeclare const EXTRA: number;\n",
			"node_modules/@types/zeta/package.json":      `{"name":"@types/zeta","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/zeta/index.d.ts":        "import { SafeTask } from 'sdk';\ndeclare global { function runSafe(): SafeTask; }\n",
			"node_modules/sdk/package.json":              `{"name":"sdk","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/sdk/index.d.ts":                "export interface SafeTask extends Promise<void> {}\n",
			"main.ts":                                    "export const fn = runSafe;\n",
		})
		got := packageNames(prog)
		want := []string{"@types/alpha/index.d.ts", "@types/zeta/index.d.ts", "sdk/index.d.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("SourceFilePackageNames = %v, want %v", got, want)
		}
	})

	t.Run("paths manifest extension substitution and JS types entry preserve package identity", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			tsconfig string
			files    map[string]string
			want     []string
		}{
			{
				name:     "ts manifest entry resolves shipped d.ts",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"sdk-api":["./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/sdk/package.json":  `{"name":"sdk","version":"1.0.0","types":"./dist/api.ts"}`,
					"node_modules/sdk/dist/api.d.ts": "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"main.ts":                        "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/dist/api.d.ts"},
			},
			{
				name:     "d.ts manifest entry resolves shipped ts",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"sdk-api":["./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/sdk/package.json": `{"name":"sdk","version":"1.0.0","types":"./dist/api.d.ts"}`,
					"node_modules/sdk/dist/api.ts":  "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"main.ts":                       "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/dist/api.ts"},
			},
			{
				name:     "allowJs package types pointing to js entry preserves sdk identity",
				tsconfig: `{"compilerOptions":{"noLib":true,"allowJs":true,"maxNodeModuleJsDepth":1,"module":"esnext","moduleResolution":"bundler","paths":{"sdk-api":["./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/sdk/package.json": `{"name":"sdk","version":"1.0.0","types":"./dist/api.js","main":"./other.js"}`,
					"node_modules/sdk/dist/api.js":  "export class SafeTask extends Promise {}\nexport function run() { return new SafeTask(() => {}); }\n",
					"node_modules/sdk/other.js":     "export const other = 1;\n",
					"main.ts":                       "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/dist/api.js"},
			},
			{
				name:     "NodeNext ESM import skips directory candidate before explicit file substitution",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"nodenext","moduleResolution":"nodenext","paths":{"sdk-api":["./overrides","./overrides/index.js"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"overrides/package.json":            `{"name":"preview","version":"1.0.0"}`,
					"overrides/index.d.ts":              "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"node_modules/esm-dep/package.json": `{"name":"esm-dep","version":"1.0.0","type":"module","types":"index.d.ts"}`,
					"node_modules/esm-dep/index.d.ts":   "export { run } from 'sdk-api';\n",
					"main.ts":                           "import { run } from 'esm-dep';\nexport const fn = run;\n",
				},
				want: []string{"esm-dep/index.d.ts"},
			},
			{
				name:     "moduleSuffixes without empty string does not let skipped explicit file claim package entry",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","moduleSuffixes":[".native"],"paths":{"sdk-api":["./node_modules/sdk/run.native.ts","./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/sdk/package.json":    `{"name":"sdk","version":"1.0.0","types":"run"}`,
					"node_modules/sdk/run.native.d.ts": "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"main.ts":                          "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/run.native.d.ts"},
			},
			{
				name:     "CSS candidate does not claim later mts arbitrary-extension package entry",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"sdk-api":["./node_modules/sdk/theme.css","./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/sdk/package.json":    `{"name":"sdk","version":"1.0.0","types":"theme.d.css.mts"}`,
					"node_modules/sdk/theme.d.css.mts": "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"main.ts":                          "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/theme.d.css.mts"},
			},
			{
				name:     "trailing slash directory-only paths candidate does not claim sibling file",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"sdk-api":["./node_modules/sdk/dist/","./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/sdk/package.json":     `{"name":"sdk","version":"1.0.0","types":"dist.d.ts"}`,
					"node_modules/sdk/dist.d.ts":        "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"node_modules/sdk/dist/helper.d.ts": "export declare const H: number;\n",
					"main.ts":                           "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/dist.d.ts"},
			},
			{
				name:     "trailing slash directory-only manifest entry does not claim sibling file",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","paths":{"sdk-api":["./preview","./node_modules/sdk"]}},"files":["./main.ts"]}`,
				files: map[string]string{
					"preview/package.json":              `{"name":"preview","version":"1.0.0","types":"../node_modules/sdk/dist/"}`,
					"node_modules/sdk/package.json":     `{"name":"sdk","version":"1.0.0","types":"dist.d.ts"}`,
					"node_modules/sdk/dist.d.ts":        "export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n",
					"node_modules/sdk/dist/helper.d.ts": "export declare const H: number;\n",
					"main.ts":                           "import { run } from 'sdk-api';\nexport const fn = run;\n",
				},
				want: []string{"sdk/dist.d.ts"},
			},
			{
				name:     "type-reference primary lookup does not mistake sibling ts implementation file for standalone declaration",
				tsconfig: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","typeRoots":["./node_modules/company-types"],"types":["ambient"]},"files":["./main.ts"]}`,
				files: map[string]string{
					"node_modules/company-types/ambient.ts":           "interface SafeTask extends Promise<void> {}\ndeclare function run(): SafeTask;\n",
					"node_modules/company-types/ambient/package.json": `{"name":"sdk","version":"1.0.0","types":"../ambient.ts"}`,
					"main.ts": "export const fn = run;\n",
				},
				want: []string{"sdk"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if realDir, err := filepath.EvalSymlinks(dir); err == nil {
					dir = realDir
				}
				write := func(rel, content string) {
					full := filepath.Join(dir, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				for rel, content := range tc.files {
					write(rel, content)
				}
				write("tsconfig.json", tc.tsconfig)

				normDir := tspath.NormalizePath(dir)
				fsys := bundled.WrapFS(osvfs.FS())
				host := hostfs.CreateCompilerHost(normDir, fsys)
				raw, err := hostfs.CreateProgram(false, fsys, normDir, "tsconfig.json", host)
				if err != nil {
					t.Fatal(err)
				}
				got := packageNames(lintprogram.NewFromCompiler(raw))
				if !slices.Equal(got, tc.want) {
					t.Fatalf("SourceFilePackageNames = %v, want %v", got, tc.want)
				}
			})
		}
	})
}

func BenchmarkSourceFilePackageNamesThreeTypeRootsStandaloneOverrides(b *testing.B) {
	dir := b.TempDir()
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = realDir
	}
	write := func(rel, content string) string {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
		return full
	}
	const count = 512
	write("node_modules/overrides/package.json", `{"name":"overrides","version":"1.0.0"}`)
	for i := range count {
		hName := fmt.Sprintf("h%04d", i)
		write("node_modules/overrides/"+hName+".d.ts", fmt.Sprintf("declare const H_%04d: number;\n", i))
		if err := os.MkdirAll(filepath.Join(dir, "node_modules", "middle", hName), 0o755); err != nil {
			b.Fatal(err)
		}
		vName := fmt.Sprintf("v%04d", i)
		write("node_modules/middle/"+vName+"/package.json", fmt.Sprintf(`{"name":%q,"version":"1.0.0","types":"index.d.ts"}`, vName))
		write("node_modules/middle/"+vName+"/index.d.ts", fmt.Sprintf("declare const V_%04d: number;\n", i))
	}
	write("node_modules/last/omega/package.json", `{"name":"omega","version":"1.0.0","types":"index.d.ts"}`)
	write("node_modules/last/omega/index.d.ts", "declare const OMEGA: number;\n")
	mainPath := write("main.ts", "export const x = H_0000 + V_0000 + OMEGA;\n")

	normDir := tspath.NormalizePath(dir)
	host := hostfs.CreateCompilerHost(normDir, osvfs.FS())
	opts := &core.CompilerOptions{
		NoLib:            core.TSTrue,
		Module:           core.ModuleKindESNext,
		ModuleResolution: core.ModuleResolutionKindBundler,
		TypeRoots: []tspath.RootedDirectoryPath{
			tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/overrides")),
			tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/middle")),
			tspath.RootedDirectoryPath(tspath.ResolvePath(normDir, "node_modules/last")),
		},
		Types: []string{"*"},
	}
	roots := []string{tspath.NormalizePath(mainPath)}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		cp, err := hostfs.CreateProgramFromOptions(false, opts, roots, host)
		if err != nil {
			b.Fatalf("CreateProgramFromOptions: %v", err)
		}
		b.StartTimer()
		prog := lintprogram.NewFromCompiler(cp)
		entries := prog.SourceFilePackageNames()
		if len(entries) != count*2+1 {
			b.Fatalf("len(SourceFilePackageNames) = %d, want %d", len(entries), count*2+1)
		}
	}
}

func BenchmarkSourceFilePackageNamesTwoThousandRootFilesOneWildcard(b *testing.B) {
	baseFS := bundled.WrapFS(osvfs.FS())
	dir := "/virtual-2k-roots-wildcard-bench"
	const rootCount = 2000
	virtualFiles := make(map[string]string, rootCount+4)
	filesJSON := make([]string, rootCount)
	for i := range rootCount {
		rel := fmt.Sprintf("./src/f%04d.ts", i)
		filesJSON[i] = fmt.Sprintf("%q", rel)
		virtualFiles[tspath.ResolvePath(dir, fmt.Sprintf("src/f%04d.ts", i))] = fmt.Sprintf("export const v%d = %d;\n", i, i)
	}
	virtualFiles[tspath.ResolvePath(dir, "node_modules/@types/ambient/package.json")] = `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`
	virtualFiles[tspath.ResolvePath(dir, "node_modules/@types/ambient/index.d.ts")] = "declare const AMBIENT: number;\n"
	virtualFiles[tspath.ResolvePath(dir, "tsconfig.json")] = fmt.Sprintf(
		`{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","types":["*"]},"files":[%s]}`,
		strings.Join(filesJSON, ","),
	)
	fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
	host := hostfs.CreateCompilerHost(dir, fsys)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		cp, err := hostfs.CreateProgram(true, fsys, dir, "tsconfig.json", host)
		if err != nil {
			b.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(cp)
		b.StartTimer()
		entries := prog.SourceFilePackageNames()
		if len(entries) != 1 || entries[0].Name != "@types/ambient/index.d.ts" {
			b.Fatalf("SourceFilePackageNames = %+v, want [@types/ambient/index.d.ts]", entries)
		}
	}
}

func BenchmarkSourceFilePackageNamesMixedASCIIAndSingleUnicodePackage(b *testing.B) {
	for _, helperDir := range []string{"feature", "功能"} {
		b.Run(helperDir, func(b *testing.B) {
			baseFS := bundled.WrapFS(osvfs.FS())
			dir := "/virtual-mixed-pkg-bench"
			const pkgCount = 2048
			virtualFiles := make(map[string]string, pkgCount*2+6)
			var imports strings.Builder
			for i := range pkgCount {
				name := fmt.Sprintf("pkg-%04d", i)
				virtualFiles[tspath.ResolvePath(dir, "node_modules/"+name+"/package.json")] = fmt.Sprintf(`{"name":%q,"version":"1.0.0","types":"index.d.ts"}`, name)
				virtualFiles[tspath.ResolvePath(dir, "node_modules/"+name+"/index.d.ts")] = fmt.Sprintf("export declare const v%d: number;\n", i)
				fmt.Fprintf(&imports, "import { v%d } from '%s';\n", i, name)
			}
			virtualFiles[tspath.ResolvePath(dir, "src/"+helperDir+"/node_modules/marker/package.json")] = `{"name":"marker","version":"1.0.0","types":"index.d.ts"}`
			virtualFiles[tspath.ResolvePath(dir, "src/"+helperDir+"/node_modules/marker/index.d.ts")] = "export declare const MARKER: number;\n"
			virtualFiles[tspath.ResolvePath(dir, "src/"+helperDir+"/helper.ts")] = "import { MARKER } from 'marker';\nexport const m = MARKER;\n"
			fmt.Fprintf(&imports, "import { m } from './src/%s/helper';\nexport const total = m + v0;\n", helperDir)
			virtualFiles[tspath.ResolvePath(dir, "main.ts")] = imports.String()
			virtualFiles[tspath.ResolvePath(dir, "tsconfig.json")] = `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["./main.ts"]}`
			fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
			host := hostfs.CreateCompilerHost(dir, fsys)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				cp, err := hostfs.CreateProgram(false, fsys, dir, "tsconfig.json", host)
				if err != nil {
					b.Fatalf("CreateProgram: %v", err)
				}
				prog := lintprogram.NewFromCompiler(cp)
				b.StartTimer()
				entries := prog.SourceFilePackageNames()
				if len(entries) != pkgCount+1 {
					b.Fatalf("len(SourceFilePackageNames) = %d, want %d", len(entries), pkgCount+1)
				}
			}
		})
	}
}

func TestProgramExternalReadTrackerAndCachedPropagation(t *testing.T) {
	baseFS := bundled.WrapFS(osvfs.FS())
	dir := "/virtual-external-tracker"
	fileA := tspath.ResolvePath(dir, "a.ts")
	fileB := tspath.ResolvePath(dir, "b.ts")
	pkgPath := tspath.ResolvePath(dir, "package.json")
	fsys := hostfs.NewOverlayVFS(baseFS, map[string]string{
		pkgPath: `{"name":"tracker-fixture"}`,
		fileA:   "export const a = 1;\n",
		fileB:   "export const b = 2;\n",
	})
	baseProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fileA, fileB},
		Host:            hostfs.CreateCompilerHost(dir, fsys),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sfA := baseProg.GetSourceFile(fileA)
	if sfA == nil {
		t.Fatal("missing source file a.ts")
	}

	var selfTracker lintprogram.ExternalReadTracker
	selfView := baseProg.WithExternalReadTracker(&selfTracker)
	_ = selfView.Options()
	_ = selfView.OwnsSourceFile(sfA)
	_ = selfView.SourceFileMetadata(sfA)
	_ = selfView.IsSourceFileDefaultLibrary(sfA)
	_ = selfView.SyntacticDiagnostics(context.Background(), sfA)
	if selfTracker.ObservedExternalFS() {
		t.Fatal("self-only Program metadata queries must not mark ExternalReadTracker observed")
	}

	var configTracker lintprogram.ExternalReadTracker
	_ = baseProg.WithExternalReadTracker(&configTracker).CompilerQueries()
	if !configTracker.ObservedExternalFS() {
		t.Fatal("compiler queries expose config text outside the program sources")
	}

	type pureKey struct{}
	pureVal := lintprogram.Cached(selfView, pureKey{}, func() int {
		_ = selfView.Options()
		return 7
	})
	if pureVal != 7 || selfTracker.ObservedExternalFS() {
		t.Fatalf("pure Cached computation unexpectedly marked tracker: val=%d observed=%v", pureVal, selfTracker.ObservedExternalFS())
	}
	var pureHitTracker lintprogram.ExternalReadTracker
	pureHitView := baseProg.WithExternalReadTracker(&pureHitTracker)
	if got := lintprogram.Cached(pureHitView, pureKey{}, func() int { return 99 }); got != 7 || pureHitTracker.ObservedExternalFS() {
		t.Fatalf("pure Cached hit unexpectedly marked tracker: val=%d observed=%v", got, pureHitTracker.ObservedExternalFS())
	}

	type untrackedKey struct{}
	lintprogram.Cached(baseProg, untrackedKey{}, func() bool { return baseProg.FileExists(fileB) })
	var warm lintprogram.ExternalReadTracker
	if !lintprogram.Cached(baseProg.WithExternalReadTracker(&warm), untrackedKey{}, func() bool { return false }) || !warm.ObservedExternalFS() {
		t.Fatal("an untracked cache fill must not look file-local to a later caller")
	}

	type externalKey struct{}
	var buildRuns atomic.Int32
	var missTracker lintprogram.ExternalReadTracker
	missView := baseProg.WithExternalReadTracker(&missTracker)
	// A previous read on this tracker must not hide the builder's own read.
	_ = missView.FS()
	pkgDir := lintprogram.Cached(missView, externalKey{}, func() string {
		buildRuns.Add(1)
		return missView.NearestPackageJSONDirectory(fileA)
	})
	if pkgDir != dir || !missTracker.ObservedExternalFS() || missTracker.ObservedProgram() || buildRuns.Load() != 1 {
		t.Fatalf("Cached external miss: pkgDir=%q ext=%v ast=%v runs=%d", pkgDir, missTracker.ObservedExternalFS(), missTracker.ObservedProgram(), buildRuns.Load())
	}

	var hitTracker lintprogram.ExternalReadTracker
	hitView := baseProg.WithExternalReadTracker(&hitTracker)
	hitDir := lintprogram.Cached(hitView, externalKey{}, func() string {
		buildRuns.Add(1)
		return ""
	})
	if hitDir != dir || buildRuns.Load() != 1 || !hitTracker.ObservedExternalFS() || hitTracker.ObservedProgram() {
		t.Fatalf("Cached external hit must propagate ExternalFS without ProgramAST: dir=%q runs=%d ext=%v ast=%v", hitDir, buildRuns.Load(), hitTracker.ObservedExternalFS(), hitTracker.ObservedProgram())
	}

	// Cache hits inside another builder must propagate their dependency.
	type nestedKey struct{}
	lintprogram.Cached(hitView, nestedKey{}, func() string {
		return lintprogram.Cached(hitView, externalKey{}, func() string { return "" })
	})
	var nested lintprogram.ExternalReadTracker
	if got := lintprogram.Cached(baseProg.WithExternalReadTracker(&nested), nestedKey{}, func() string { return "" }); got != dir || !nested.ObservedExternalFS() {
		t.Fatal("nested derived cache lost its external dependency")
	}
}

func TestProgramProjectKeyRequiresClosedConfigInputs(t *testing.T) {
	const root = "/project-key"
	generation := new(byte)
	for _, tc := range []struct {
		name, config string
		reusable     bool
	}{
		{"explicit roots", `{"files":["a.ts"]}`, true},
		{"referenced config", `{"files":["a.ts"],"references":[{"path":"./lib"}]}`, false},
		{"wildcard type roots", `{"compilerOptions":{"types":["*"]},"files":["a.ts"]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				root + "/tsconfig.json":     tc.config,
				root + "/a.ts":              "export {};",
				root + "/lib/tsconfig.json": `{"compilerOptions":{"composite":true},"files":["lib.ts"]}`,
				root + "/lib/lib.ts":        "export {};",
			})
			raw, err := hostfs.CreateProgramLenient(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
			if err != nil {
				t.Fatal(err)
			}
			p := lintprogram.NewOwnedFromProjectPlan([]*compiler.Program{raw}, generation)[0]
			if got := p.ProjectKey() != (lintprogram.ProjectKey{}); got != tc.reusable {
				t.Fatalf("project reuse allowed = %t, want %t", got, tc.reusable)
			}
		})
	}
}

func TestProgramUnversionedCompilerHasNoProjectKeyAcrossSubpathRemap(t *testing.T) {
	baseFS := bundled.WrapFS(osvfs.FS())
	dir := "/virtual-resolution-snapshot"
	appPath := tspath.ResolvePath(dir, "app.ts")
	strPath := tspath.ResolvePath(dir, "str.ts")
	numPath := tspath.ResolvePath(dir, "num.ts")
	pkgPath := tspath.ResolvePath(dir, "package.json")
	tsconfigPath := tspath.ResolvePath(dir, "tsconfig.json")

	parseCache := projectfs.NewParseCache()
	buildWithTarget := func(subpathTarget string) *lintprogram.Program {
		ov := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
			pkgPath:      fmt.Sprintf(`{"name":"remap-test","imports":{"#value":%q}}`, subpathTarget),
			tsconfigPath: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","strict":true},"files":["./str.ts","./num.ts","./app.ts"]}`,
			appPath:      "import { v } from '#value';\nexport const s: string = v;\n",
			strPath:      "export const v = 'ok';\n",
			numPath:      "export const v = 42;\n",
		})
		host := projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(dir, ov), parseCache, parseCache.OverlaySources(ov))
		cp, err := hostfs.CreateProgram(true, ov, dir, "tsconfig.json", host)
		if err != nil {
			t.Fatal(err)
		}
		return lintprogram.NewFromCompiler(cp)
	}

	progStr0 := buildWithTarget("./str.ts")
	progStr1 := buildWithTarget("./str.ts")
	progNum := buildWithTarget("./num.ts")

	if !slices.Equal(progStr0.SourceFiles(), progNum.SourceFiles()) {
		t.Fatal("expected identical *ast.SourceFile slice across #value remap between existing roots")
	}
	if !progStr0.Options().Equals(progNum.Options()) {
		t.Fatal("expected CompilerOptions.Equals across #value remap")
	}
	for _, p := range []*lintprogram.Program{progStr0, progStr1, progNum} {
		if p.ProjectKey() != (lintprogram.ProjectKey{}) {
			t.Fatal("an independently constructed compiler cannot certify its filesystem inputs")
		}
	}
}

func TestNoEmitDiagnosticsContentMapperUnavailable(t *testing.T) {
	t.Parallel()
	const mapperManifest = `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`
	unavailableCode := diagnostics.Content_mappers_require_the_runExternalCode_command_line_flag_to_be_enabled.Code()

	t.Run("direct contentMappers reports TS18068 on tsconfig when mapped file is loaded", func(t *testing.T) {
		t.Parallel()
		const root = "/content-mapper-direct"
		tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
		appPath := tspath.ResolvePath(root, "app.ts")
		tomlPath := tspath.ResolvePath(root, "settings.toml")
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tspath.ResolvePath(root, "node_modules/mapper/package.json"): mapperManifest,
			tsconfigPath: `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"contentMappers":[{"package":"mapper","extensions":[".toml"]}],"include":["app.ts"]}`,
			appPath:      "import './settings.toml';\n",
			tomlPath:     "name = 'demo'\n",
		})
		raw, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		diags := lintprogram.NewFromCompiler(raw).NoEmitDiagnostics(context.Background())
		var found *ast.Diagnostic
		for _, d := range diags {
			if d.Code() == unavailableCode {
				found = d
				break
			}
		}
		if found == nil {
			t.Fatalf("expected TS%d in NoEmitDiagnostics, got %d diagnostics", unavailableCode, len(diags))
		}
		if found.File() == nil || found.File().FileName().AsString() != tsconfigPath {
			t.Fatalf("TS%d file = %v, want %q", unavailableCode, found.File(), tsconfigPath)
		}
		if found.Loc().End() <= found.Loc().Pos() {
			t.Fatalf("expected non-empty tsconfig range for direct contentMappers, got %v", found.Loc())
		}
	})

	t.Run("inherited contentMappers via extends anchors TS18068 to tsconfig", func(t *testing.T) {
		t.Parallel()
		const root = "/content-mapper-extends"
		tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
		basePath := tspath.ResolvePath(root, "tsconfig.base.json")
		appPath := tspath.ResolvePath(root, "app.ts")
		tomlPath := tspath.ResolvePath(root, "settings.toml")
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tspath.ResolvePath(root, "node_modules/mapper/package.json"): mapperManifest,
			basePath:     `{"contentMappers":[{"package":"mapper","extensions":[".toml"]}]}`,
			tsconfigPath: `{"extends":"./tsconfig.base.json","compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"include":["app.ts"]}`,
			appPath:      "import './settings.toml';\n",
			tomlPath:     "name = 'demo'\n",
		})
		raw, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		diags := lintprogram.NewFromCompiler(raw).NoEmitDiagnostics(context.Background())
		var found *ast.Diagnostic
		for _, d := range diags {
			if d.Code() == unavailableCode {
				found = d
				break
			}
		}
		if found == nil {
			t.Fatalf("expected anchored TS%d for extends-inherited contentMappers, got %d diagnostics", unavailableCode, len(diags))
		}
		if found.File() == nil || found.File().FileName().AsString() != tsconfigPath {
			t.Fatalf("anchored TS%d file = %v, want %q", unavailableCode, found.File(), tsconfigPath)
		}
		if found.Loc() != core.NewTextRange(0, 0) {
			t.Fatalf("anchored TS%d loc = %v, want 0..0", unavailableCode, found.Loc())
		}
	})

	t.Run("declared contentMappers with no loaded mapped file emits no TS18068", func(t *testing.T) {
		t.Parallel()
		const root = "/content-mapper-unused"
		tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
		appPath := tspath.ResolvePath(root, "app.ts")
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tspath.ResolvePath(root, "node_modules/mapper/package.json"): mapperManifest,
			tsconfigPath: `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"contentMappers":[{"package":"mapper","extensions":[".toml"]}],"include":["app.ts"]}`,
			appPath:      "export const ok = 1;\n",
		})
		raw, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		diags := lintprogram.NewFromCompiler(raw).NoEmitDiagnostics(context.Background())
		if len(diags) != 0 {
			t.Fatalf("expected 0 diagnostics when no mapped file is loaded, got %d (%v)", len(diags), diags[0].String())
		}
	})

	t.Run("referenced project extends-inherited contentMappers anchors TS18068 to referenced tsconfig", func(t *testing.T) {
		t.Parallel()
		const root = "/content-mapper-ref-extends"
		rootConfig := tspath.ResolvePath(root, "tsconfig.json")
		rootApp := tspath.ResolvePath(root, "app.ts")
		libBase := tspath.ResolvePath(root, "lib/tsconfig.base.json")
		libConfig := tspath.ResolvePath(root, "lib/tsconfig.json")
		libIndex := tspath.ResolvePath(root, "lib/index.ts")
		libToml := tspath.ResolvePath(root, "lib/settings.toml")
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tspath.ResolvePath(root, "node_modules/mapper/package.json"): mapperManifest,
			rootConfig: `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","skipLibCheck":true},"include":["app.ts"],"references":[{"path":"./lib"}]}`,
			rootApp:    "import './lib/index';\n",
			libBase:    `{"contentMappers":[{"package":"mapper","extensions":[".toml"]}]}`,
			libConfig:  `{"extends":"./tsconfig.base.json","compilerOptions":{"composite":true,"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"include":["index.ts","settings.toml"]}`,
			libIndex:   "import './settings.toml';\nexport const lib = 1;\n",
			libToml:    "name = 'lib'\n",
		})
		raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
		}
		diags := lintprogram.NewFromCompiler(raw).NoEmitDiagnostics(context.Background())
		var ts18068 []*ast.Diagnostic
		for _, d := range diags {
			if d.Code() == unavailableCode {
				ts18068 = append(ts18068, d)
			}
		}
		if len(ts18068) != 1 || ts18068[0].File() == nil || ts18068[0].File().FileName().AsString() != libConfig {
			t.Fatalf("expected 1 TS18068 anchored to %q, got %d (%+v)", libConfig, len(ts18068), ts18068)
		}
		if ts18068[0].Loc() != core.NewTextRange(0, 0) {
			t.Fatalf("referenced extends TS18068 loc = %v, want 0..0", ts18068[0].Loc())
		}
	})

	t.Run("root direct contentMappers plus referenced extends contentMappers anchors each to its own tsconfig without duplicating root", func(t *testing.T) {
		t.Parallel()
		const root = "/content-mapper-root-direct-ref-extends"
		rootConfig := tspath.ResolvePath(root, "tsconfig.json")
		rootApp := tspath.ResolvePath(root, "app.ts")
		rootYaml := tspath.ResolvePath(root, "app.yaml")
		libBase := tspath.ResolvePath(root, "lib/tsconfig.base.json")
		libConfig := tspath.ResolvePath(root, "lib/tsconfig.json")
		libIndex := tspath.ResolvePath(root, "lib/index.ts")
		libToml := tspath.ResolvePath(root, "lib/settings.toml")
		libBBase := tspath.ResolvePath(root, "lib-b/tsconfig.base.json")
		libBConfig := tspath.ResolvePath(root, "lib-b/tsconfig.json")
		libBIndex := tspath.ResolvePath(root, "lib-b/index.ts")
		libBToml := tspath.ResolvePath(root, "lib-b/settings.toml")
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tspath.ResolvePath(root, "node_modules/yaml-mapper/package.json"): `{"name":"yaml-mapper","typescript":{"contentMapper":{"exec":["yaml-mapper"]}}}`,
			tspath.ResolvePath(root, "node_modules/mapper/package.json"):      mapperManifest,
			rootConfig: `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"contentMappers":[{"package":"yaml-mapper","extensions":[".yaml"]}],"include":["app.ts"],"references":[{"path":"./lib"},{"path":"./lib-b"}]}`,
			rootApp:    "import './app.yaml';\nimport './lib/index';\nimport './lib-b/index';\n",
			rootYaml:   "name: root\n",
			libBase:    `{"contentMappers":[{"package":"mapper","extensions":[".toml"]}]}`,
			libConfig:  `{"extends":"./tsconfig.base.json","compilerOptions":{"composite":true,"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"include":["index.ts","settings.toml"]}`,
			libIndex:   "import './settings.toml';\nexport const lib = 1;\n",
			libToml:    "name = 'lib'\n",
			libBBase:   `{"contentMappers":[{"package":"mapper","extensions":[".toml"]}]}`,
			libBConfig: `{"extends":"./tsconfig.base.json","compilerOptions":{"composite":true,"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"include":["index.ts","settings.toml"]}`,
			libBIndex:  "import './settings.toml';\nexport const libB = 2;\n",
			libBToml:   "name = 'lib-b'\n",
		})
		raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
		}
		diags := lintprogram.NewFromCompiler(raw).NoEmitDiagnostics(context.Background())
		byFile := make(map[string][]core.TextRange)
		for _, d := range diags {
			if d.Code() == unavailableCode && d.File() != nil {
				byFile[d.File().FileName().AsString()] = append(byFile[d.File().FileName().AsString()], d.Loc())
			}
		}
		if len(byFile[rootConfig]) != 1 || byFile[rootConfig][0].End() <= byFile[rootConfig][0].Pos() {
			t.Fatalf("expected exactly 1 located TS18068 on root %q, got %+v", rootConfig, byFile[rootConfig])
		}
		for _, wantRef := range []string{libConfig, libBConfig} {
			if len(byFile[wantRef]) != 1 || byFile[wantRef][0] != core.NewTextRange(0, 0) {
				t.Fatalf("expected 1 anchored TS18068 (0..0) on %q, got %+v (all=%+v)", wantRef, byFile[wantRef], byFile)
			}
		}
		if len(byFile) != 3 {
			t.Fatalf("expected TS18068 on 3 distinct tsconfigs, got %+v", byFile)
		}
	})
}

func TestContentMapperResolutionForScopedAndProjectReferences(t *testing.T) {
	t.Parallel()
	const root = "/content-mapper-resolution-ref"
	rootConfig := tspath.ResolvePath(root, "tsconfig.json")
	rootApp := tspath.ResolvePath(root, "app.ts")
	rootAllowed := tspath.ResolvePath(root, "config/site.native.toml")
	rootExcluded := tspath.ResolvePath(root, "assets/site.native.toml")
	libConfig := tspath.ResolvePath(root, "lib/tsconfig.json")
	libEntry := tspath.ResolvePath(root, "lib/index.ts")
	libAllowed := tspath.ResolvePath(root, "lib/config/lib.native.yaml")
	libExcluded := tspath.ResolvePath(root, "lib/assets/lib.native.yaml")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		tspath.ResolvePath(root, "node_modules/root-mapper/package.json"): `{"name":"root-mapper","typescript":{"contentMapper":{"exec":["root-mapper"]}}}`,
		tspath.ResolvePath(root, "node_modules/lib-mapper/package.json"):  `{"name":"lib-mapper","typescript":{"contentMapper":{"exec":["lib-mapper"]}}}`,
		rootConfig:   `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"contentMappers":[{"package":"root-mapper","extensions":[".toml"],"include":["config/**/*.toml"]}],"include":["app.ts"],"references":[{"path":"./lib"}]}`,
		rootApp:      "import './lib/index';\nexport const ok = 1;\n",
		rootAllowed:  "title = 'ok'\n",
		rootExcluded: "title = 'no'\n",
		// Intentionally include assets/**/*.yaml in tsconfig "include" so libExcluded
		// enters SourceToProjectReference() and proves GetContentMapperForFileName filters it.
		libConfig:   `{"compilerOptions":{"composite":true,"noLib":true,"module":"esnext","moduleResolution":"bundler","moduleSuffixes":[".native",""]},"contentMappers":[{"package":"lib-mapper","extensions":[".yaml"],"include":["config/**/*.yaml"]}],"include":["index.ts","config/**/*.yaml","assets/**/*.yaml"]}`,
		libEntry:    "const a = require('./config/lib.yaml');\nconst b = require('./assets/lib.yaml');\nexport const lib = [a, b];\n",
		libAllowed:  "title: lib-ok\n",
		libExcluded: "title: lib-no\n",
	})
	raw, err := hostfs.CreateProgramUsingProjectReferenceSources(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
	if err != nil {
		t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)

	rootRes := prog.ContentMapperResolutionFor(nil)
	if rootRes == nil || !slices.Equal(rootRes.Extensions, []string{".toml"}) || rootRes.FileMatcher == nil {
		t.Fatalf("unexpected root ContentMapperResolutionFor(nil): %+v", rootRes)
	}
	if rootRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(rootAllowed)) == nil {
		t.Fatal("root FileMatcher rejected file inside include")
	}
	if rootRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(rootExcluded)) != nil {
		t.Fatal("root FileMatcher accepted file outside include")
	}
	if rootRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(libAllowed)) != nil {
		t.Fatal("root FileMatcher accepted referenced project's .yaml file")
	}
	if !slices.Equal(rootRes.ProjectReferenceExtensions, []string{".yaml"}) {
		t.Fatalf("ProjectReferenceExtensions = %v, want [.yaml]", rootRes.ProjectReferenceExtensions)
	}
	allowedKey := fs.CaseSensitivity().PathKey(tspath.RootedPathFromAbsolute(libAllowed))
	excludedKey := fs.CaseSensitivity().PathKey(tspath.RootedPathFromAbsolute(libExcluded))
	libEntryKey := fs.CaseSensitivity().PathKey(tspath.RootedPathFromAbsolute(libEntry))
	if !rootRes.ProjectReferenceSources.Has(allowedKey) {
		t.Fatalf("expected %q in ProjectReferenceSources", libAllowed)
	}
	if rootRes.ProjectReferenceSources.Has(excludedKey) {
		t.Fatalf("did not expect excluded %q in ProjectReferenceSources", libExcluded)
	}
	if rootRes.ProjectReferenceSources.Has(libEntryKey) {
		t.Fatalf("did not expect non-mapped %q in ProjectReferenceSources", libEntry)
	}

	libSF := prog.GetSourceFile(libEntry)
	if libSF == nil {
		t.Fatalf("missing referenced source file %q", libEntry)
	}
	redirect, _, _ := prog.ResolutionProjectFor(libSF)
	if redirect == nil {
		t.Fatal("expected non-nil project reference redirect for lib/index.ts")
	}
	libRes := prog.ContentMapperResolutionFor(redirect)
	if libRes == nil || !slices.Equal(libRes.Extensions, []string{".yaml"}) || libRes.FileMatcher == nil {
		t.Fatalf("unexpected redirected ContentMapperResolutionFor: %+v", libRes)
	}
	if libRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(libAllowed)) == nil {
		t.Fatal("lib FileMatcher rejected file inside lib include")
	}
	if libRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(libExcluded)) != nil {
		t.Fatal("lib FileMatcher accepted file outside lib include")
	}
	if libRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(rootAllowed)) != nil {
		t.Fatal("lib FileMatcher accepted root's .toml file")
	}

	// Uncollected specifier resolution (ResolveModuleName) must pass lib's redirect.
	if resolved := prog.ResolveModuleName("./config/lib.yaml", libEntry, core.ResolutionModeCommonJS); resolved == nil || !resolved.IsResolved() || resolved.ResolvedFileName.AsString() != libAllowed {
		t.Fatalf("ResolveModuleName(./config/lib.yaml) in lib = %+v, want %q", resolved, libAllowed)
	}
	if resolved := prog.ResolveModuleName("./assets/lib.yaml", libEntry, core.ResolutionModeCommonJS); resolved != nil && resolved.IsResolved() {
		t.Fatalf("ResolveModuleName(./assets/lib.yaml) in lib unexpectedly resolved to %q", resolved.ResolvedFileName)
	}

	// Verify NewFromBoundSources preserves root content mapper metadata AND per-file redirects.
	boundProg, err := lintprogram.NewFromBoundSources(raw, []*ast.SourceFile{
		raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(rootApp)),
		libSF,
	})
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	boundRes := boundProg.ContentMapperResolutionFor(nil)
	if boundRes == nil || boundRes.FileMatcher == nil {
		t.Fatalf("NewFromBoundSources lost ContentMapperResolution: %+v", boundRes)
	}
	if boundRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(rootAllowed)) == nil ||
		boundRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(rootExcluded)) != nil {
		t.Fatal("NewFromBoundSources FileMatcher did not honor include scope")
	}
	if !boundRes.ProjectReferenceSources.Has(allowedKey) {
		t.Fatal("NewFromBoundSources lost ProjectReferenceSources")
	}
	boundRedirect, _, _ := boundProg.ResolutionProjectFor(libSF)
	if boundRedirect == nil {
		t.Fatal("NewFromBoundSources lost per-file project reference redirect")
	}
	boundLibRes := boundProg.ContentMapperResolutionFor(boundRedirect)
	if boundLibRes == nil || !slices.Equal(boundLibRes.Extensions, []string{".yaml"}) || boundLibRes.FileMatcher == nil ||
		boundLibRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(libAllowed)) == nil ||
		boundLibRes.FileMatcher.GetMapperForFileName(tspath.RootedFilePathFromAbsolute(libExcluded)) != nil {
		t.Fatalf("NewFromBoundSources redirected ContentMapperResolutionFor invalid: %+v", boundLibRes)
	}
}

func TestNearestPackageJSONDirectoryParityAndConcurrency(t *testing.T) {
	const root = "/nearest-pkg-parity"
	files := map[string]string{
		tspath.ResolvePath(root, "package.json"):                 `{"name":"root-pkg","version":"1.0.0"}`,
		tspath.ResolvePath(root, "packages/a/package.json"):      `{"name":"pkg-a","version":"1.0.0"}`,
		tspath.ResolvePath(root, "packages/a/src/deep/index.ts"): "export const a = 1;\n",
		tspath.ResolvePath(root, "packages/b/src/index.ts"):      "export const b = 2;\n",
		tspath.ResolvePath(root, "tsconfig.json"):                `{"compilerOptions":{"noLib":true},"files":["packages/a/src/deep/index.ts","packages/b/src/index.ts"]}`,
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	raw, err := hostfs.CreateProgram(false, fsys, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fsys))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)

	cases := []struct {
		dir  string
		want string
	}{
		{tspath.ResolvePath(root, "packages/a/src/deep"), tspath.ResolvePath(root, "packages/a")},
		{tspath.ResolvePath(root, "packages/a"), tspath.ResolvePath(root, "packages/a")},
		{tspath.ResolvePath(root, "packages/b/src"), root},
		{root, root},
		{"/outside-no-package/sub/dir", ""},
		{"", ""},
	}
	for _, tc := range cases {
		got := prog.NearestPackageJSONDirectory(tc.dir)
		if got != tc.want {
			t.Errorf("NearestPackageJSONDirectory(%q) = %q, want %q", tc.dir, got, tc.want)
		}
		if tc.dir != "" {
			if rooted, ok := tspath.TryRootedPathFromAbsolute(tc.dir); ok {
				rawWant := raw.GetNearestAncestorDirectoryWithPackageJson(tspath.RootedDirectoryPathFromPath(rooted)).AsString()
				if got != rawWant {
					t.Errorf("NearestPackageJSONDirectory(%q) = %q, raw = %q", tc.dir, got, rawWant)
				}
			}
		}
	}

	// Verify concurrent reads + cold package.json discovery under -race.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for iter := range 50 {
				tc := cases[(g+iter)%len(cases)]
				if got := prog.NearestPackageJSONDirectory(tc.dir); got != tc.want {
					t.Errorf("concurrent NearestPackageJSONDirectory(%q) = %q, want %q", tc.dir, got, tc.want)
				}
			}
		})
	}
	wg.Wait()
}

func TestFirstPartySourceFilesRightSizedCapacityAndNodeModulesParity(t *testing.T) {
	const root = "/first-party-cap-test"
	files := map[string]string{
		tspath.ResolvePath(root, "root.d.ts"):     "export declare const rootDecl: number;\n",
		tspath.ResolvePath(root, "imported.d.ts"): "export declare const importedDecl: number;\n",
	}
	var imports strings.Builder
	imports.WriteString("import './imported.js';\n")
	for i := range 120 {
		pkg := fmt.Sprintf("dep-%03d", i)
		files[tspath.ResolvePath(root, "node_modules/"+pkg+"/package.json")] = fmt.Sprintf(`{"name":%q,"version":"1.0.0","types":"index.d.ts"}`, pkg)
		files[tspath.ResolvePath(root, "node_modules/"+pkg+"/index.d.ts")] = fmt.Sprintf("export declare const ext%d: number;\n", i)
		fmt.Fprintf(&imports, "import %q;\n", pkg)
	}
	files[tspath.ResolvePath(root, "index.ts")] = imports.String() + "export const main = 1;\n"
	files[tspath.ResolvePath(root, "tsconfig.json")] = `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","lib":["es2022"]},"files":["index.ts","root.d.ts"]}`

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	raw, err := hostfs.CreateProgram(false, fsys, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fsys))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	if len(prog.SourceFiles()) < 120 {
		t.Fatalf("expected >= 120 total source files, got %d", len(prog.SourceFiles()))
	}
	got := prog.FirstPartySourceFiles()
	if len(got) != 2 {
		t.Fatalf("len(FirstPartySourceFiles) = %d, want 2 (index.ts + root.d.ts)", len(got))
	}
	if cap(got) > 4 {
		t.Fatalf("cap(FirstPartySourceFiles) = %d (total=%d), want right-sized backing slice (<= 4)", cap(got), len(prog.SourceFiles()))
	}

	// Verify duplicate-package redirected .d.ts roots are still included when
	// the canonical target is first-party (not marked as an external library).
	t.Run("includes duplicate-package redirected root declaration file", func(t *testing.T) {
		const dupRoot = "/first-party-redirect-root"
		canonicalDts := tspath.ResolvePath(dupRoot, "node_modules/dup-pkg/index.d.ts")
		redirectedRootDts := tspath.ResolvePath(dupRoot, "sub/node_modules/dup-pkg/index.d.ts")
		dupFiles := map[string]string{
			tspath.ResolvePath(dupRoot, "node_modules/dup-pkg/package.json"): `{"name":"dup-pkg","version":"1.0.0","types":"index.d.ts"}`,
			canonicalDts: "export declare const dup: number;\n",
			tspath.ResolvePath(dupRoot, "sub/node_modules/dup-pkg/package.json"): `{"name":"dup-pkg","version":"1.0.0","types":"index.d.ts"}`,
			redirectedRootDts:                            "export declare const dup: number;\n",
			tspath.ResolvePath(dupRoot, "sub/use.ts"):    "import { dup } from 'dup-pkg';\nexport const subVal = dup;\n",
			tspath.ResolvePath(dupRoot, "entry.ts"):      "/// <reference path=\"./node_modules/dup-pkg/index.d.ts\" />\nimport { dup } from 'dup-pkg';\nimport { subVal } from './sub/use';\nexport const total = dup + subVal;\n",
			tspath.ResolvePath(dupRoot, "tsconfig.json"): `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["entry.ts","sub/node_modules/dup-pkg/index.d.ts"]}`,
		}
		dupFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), dupFiles)
		dupRaw, err := hostfs.CreateProgram(false, dupFS, dupRoot, "tsconfig.json", hostfs.CreateCompilerHost(dupRoot, dupFS))
		if err != nil {
			t.Fatalf("CreateProgram(dup): %v", err)
		}
		dupProg := lintprogram.NewFromCompiler(dupRaw)
		canonicalSF := dupProg.GetSourceFile(canonicalDts)
		if canonicalSF == nil {
			t.Fatal("missing canonical dup-pkg/index.d.ts source file")
		}
		if dupProg.IsSourceFileFromExternalLibrary(canonicalSF) {
			t.Fatal("fixture expected canonical dup-pkg/index.d.ts to have depth 0 (non-external)")
		}
		if dupRaw.CommandLine().FilePaths().Has(canonicalSF.PathKey()) {
			t.Fatal("fixture expected canonical dup-pkg/index.d.ts not to be directly in FilePaths")
		}
		if targets := dupRaw.GetRedirectTargets(canonicalSF.PathKey()); len(targets) == 0 {
			t.Fatal("fixture did not populate redirectTargetsMap for duplicate package root")
		}
		firstParty := dupProg.FirstPartySourceFiles()
		if !slices.Contains(firstParty, canonicalSF) {
			t.Fatalf("FirstPartySourceFiles() dropped redirected root %q (got %d files)", canonicalDts, len(firstParty))
		}
	})
}

func TestCompilerQueriesGlobalAndDeclarationDiagnosticsReclaimableParity(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	lintprogram.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/reclaimable-decl-global-parity"
	files := make(map[string]string, 66)
	names := make([]string, 0, 66)
	declOnly := tspath.ResolvePath(root, "ambient.d.ts")
	names = append(names, declOnly)
	files[declOnly] = "export declare const ambient: number;\n"
	for i := range 64 {
		name := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		names = append(names, name)
		if i%16 == 0 {
			// Emit a declaration error (TS4094: private property on exported anonymous class type).
			files[name] = fmt.Sprintf("export const leak%d = (() => { class Hidden%d { private secret = %d; } return new Hidden%d(); })();\n", i, i, i, i)
		} else {
			files[name] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := &core.CompilerOptions{
		Module:      core.ModuleKindESNext,
		Declaration: core.TSTrue,
		NoLib:       core.TSTrue,
	}

	baseCfg := testParsedCommandLine(opts, names, host)
	baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
	if err != nil {
		t.Fatalf("baseline CreateProgram: %v", err)
	}
	baseProg := lintprogram.NewFromCompiler(baseRaw)

	recCfg := testParsedCommandLine(opts, names, host)
	recRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		recCfg,
		host,
		false,
		lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(names)),
	)
	if err != nil {
		t.Fatalf("reclaimable CreateProgram: %v", err)
	}
	recProg := lintprogram.NewFromCompiler(recRaw)
	if got := recProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("full-program reclaimable ConfiguredCheckerCount = %d, want 4", got)
	}
	// Verify ConfigureReclaimableTargets on a full-program pool respects its
	// minDemand floor (never downgrades below root count) and can still upgrade
	// when bound targets exceed initial roots.
	recProg.ConfigureReclaimableTargets(1, names[1:2])
	if got := recProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("full-program pool downgraded ConfiguredCheckerCount to %d on 1 bound target, want 4", got)
	}
	thinCfg := testParsedCommandLine(opts, names[:2], host)
	thinRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		thinCfg,
		host,
		false,
		lintprogram.NewFullProgramReclaimableCheckerPoolFactory(1),
	)
	if err != nil {
		t.Fatalf("thin full-program CreateProgram: %v", err)
	}
	thinProg := lintprogram.NewFromCompiler(thinRaw)
	if got := thinProg.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("thin full-program initial ConfiguredCheckerCount = %d, want 1", got)
	}
	thinProg.ConfigureReclaimableTargets(65, names)
	if got := thinProg.ConfiguredCheckerCount(); got != 2 {
		// 2 total files in thinRaw caps PlannedCheckerCount at len(files) = 2.
		t.Fatalf("thin full-program upgraded ConfiguredCheckerCount = %d, want 2", got)
	}

	diagSigs := func(diags []*ast.Diagnostic) []string {
		out := make([]string, len(diags))
		for i, d := range diags {
			file := ""
			if d.File() != nil {
				file = d.File().FileName().AsString()
			}
			out[i] = fmt.Sprintf("%s:%d:%d", file, d.Code(), d.Pos())
		}
		return out
	}

	ctx := t.Context()
	wantDecl := diagSigs(baseProg.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil))
	gotDecl := diagSigs(recProg.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil))
	if len(wantDecl) != 4 {
		t.Fatalf("expected 4 declaration diagnostics, got %v", wantDecl)
	}
	if !slices.Equal(gotDecl, wantDecl) {
		t.Fatalf("DeclarationDiagnostics mismatch:\ngot:  %v\nwant: %v", gotDecl, wantDecl)
	}

	wantGlob := diagSigs(baseProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil))
	gotGlob := diagSigs(recProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil))
	if !slices.Equal(gotGlob, wantGlob) {
		t.Fatalf("GlobalDiagnostics mismatch:\ngot:  %v\nwant: %v", gotGlob, wantGlob)
	}

	// Verify 1-checker reclaimable pool bounds DeclarationDiagnostics(nil) goroutines to caller.
	singleCfg := testParsedCommandLine(opts, names, host)
	singleRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		singleCfg,
		host,
		false,
		lintprogram.NewReclaimableCheckerPoolFactory(1, names[1:2]),
	)
	if err != nil {
		t.Fatalf("single-checker CreateProgram: %v", err)
	}
	singleProg := lintprogram.NewFromCompiler(singleRaw)
	_, releaseHeld := singleProg.TypeCheckerForFileExclusive(ctx, singleProg.GetSourceFile(names[1]))
	releaseOnce := sync.OnceFunc(releaseHeld)
	defer releaseOnce()

	baseGoroutines := runtime.NumGoroutine()
	started := make(chan struct{})
	declCh := make(chan []*ast.Diagnostic, 1)
	go func() {
		close(started)
		declCh <- singleProg.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	}()
	<-started
	time.Sleep(25 * time.Millisecond)
	if extra := runtime.NumGoroutine() - baseGoroutines; extra > 8 {
		t.Fatalf("DeclarationDiagnostics(nil) spawned %d extra goroutines while sole checker was held, want <= 8", extra)
	}
	releaseOnce()
	if gotSingle := diagSigs(<-declCh); !slices.Equal(gotSingle, wantDecl) {
		t.Fatalf("1-checker DeclarationDiagnostics mismatch:\ngot:  %v\nwant: %v", gotSingle, wantDecl)
	}

	// Verify GlobalDiagnostics on an external pool (mirroring project.CheckerPool)
	// still merges both collector.GetGlobalDiagnostics() and the CheckerLifetimeAPI checker.
	var extGetCheckerCalls atomic.Int32
	extRaw, err := compiler.NewProgram(context.Background(), compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{Config: baseCfg},
		ProgramHosts:  compiler.ProgramHosts{Host: host},
		ProgramFactories: compiler.ProgramFactories{
			CreateCheckerPool: func(prog *compiler.Program) compiler.CheckerPool {
				return &countingExternalGlobalPool{
					program: prog,
					calls:   &extGetCheckerCalls,
					extra: []*ast.Diagnostic{
						ast.NewDiagnostic(nil, core.NewTextRange(0, 0), diagnostics.Cannot_find_global_type_0, "ExternalPoolGlobal"),
					},
				}
			},
		},
	})
	if err != nil {
		t.Fatalf("compiler.NewProgram(external): %v", err)
	}
	extProg := lintprogram.NewFromCompiler(extRaw)
	extGlobs := extProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if extGetCheckerCalls.Load() != 1 {
		t.Fatalf("external pool GlobalDiagnostics called GetChecker %d times, want 1", extGetCheckerCalls.Load())
	}
	foundExtra := false
	for _, d := range extGlobs {
		if d.Code() == diagnostics.Cannot_find_global_type_0.Code() {
			foundExtra = true
			break
		}
	}
	if !foundExtra {
		t.Fatalf("external pool GlobalDiagnostics lost collector global diagnostic: %+v", extGlobs)
	}

	t.Run("full-program pool distributes mixed declaration and implementation roots across checkers", func(t *testing.T) {
		const mixedRoot = "/reclaimable-mixed-decl-roots"
		mixedFiles := make(map[string]string, 65)
		mixedNames := make([]string, 0, 65)
		for i := range 64 {
			name := tspath.ResolvePath(mixedRoot, fmt.Sprintf("d_%02d.d.ts", i))
			mixedNames = append(mixedNames, name)
			mixedFiles[name] = fmt.Sprintf("export declare const d%02d: UnknownDeclType%02d;\n", i, i)
		}
		indexName := tspath.ResolvePath(mixedRoot, "index.ts")
		mixedNames = append(mixedNames, indexName)
		mixedFiles[indexName] = "export const entry: number = 1;\n"

		mixedFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), mixedFiles)
		mixedHost := hostfs.CreateCompilerHost(mixedRoot, mixedFS)
		mixedOpts := &core.CompilerOptions{
			Module:              core.ModuleKindESNext,
			Lib:                 []string{"lib.es2022.d.ts"},
			SkipLibCheck:        core.TSFalse,
			SkipDefaultLibCheck: core.TSTrue,
		}
		mixedCfg := testParsedCommandLine(mixedOpts, mixedNames, mixedHost)
		mixedRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			mixedCfg,
			mixedHost,
			false,
			lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(mixedNames)),
		)
		if err != nil {
			t.Fatalf("mixed CreateProgram: %v", err)
		}
		if len(mixedRaw.SourceFiles()) <= len(mixedNames) {
			t.Fatalf("fixture expected bundled default lib files in SourceFiles (got %d <= %d)", len(mixedRaw.SourceFiles()), len(mixedNames))
		}
		mixedProg := lintprogram.NewFromCompiler(mixedRaw)
		if got := mixedProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("mixed ConfiguredCheckerCount = %d, want 4", got)
		}

		countsByChecker := make(map[*checker.Checker]int, 4)
		for _, name := range mixedNames {
			sf := mixedProg.GetSourceFile(name)
			if sf == nil {
				t.Fatalf("missing source file %q", name)
			}
			c, done := mixedProg.TypeCheckerForFileExclusive(ctx, sf)
			countsByChecker[c]++
			done()
		}
		if len(countsByChecker) != 4 {
			t.Fatalf("65 mixed roots used %d of 4 checkers (%v), want all 4 active", len(countsByChecker), countsByChecker)
		}
		for _, count := range countsByChecker {
			if count < 14 || count > 19 {
				t.Fatalf("mixed root checker distribution = %v, want balanced (~16-17 per checker)", countsByChecker)
			}
		}

		gotSem := mixedProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil)
		if len(gotSem) != 64 {
			t.Fatalf("mixed SemanticDiagnostics count = %d, want 64 TS2304 diagnostics", len(gotSem))
		}
		seenDeclFiles := make(map[string]struct{}, 64)
		for i, d := range gotSem {
			if d.Code() != diagnostics.Cannot_find_name_0.Code() {
				t.Fatalf("mixed SemanticDiagnostics[%d] code = %d, want 2304", i, d.Code())
			}
			if d.File() == nil {
				t.Fatalf("mixed SemanticDiagnostics[%d] missing file", i)
			}
			seenDeclFiles[d.File().FileName().AsString()] = struct{}{}
		}
		if len(seenDeclFiles) != 64 {
			t.Fatalf("mixed SemanticDiagnostics covered %d distinct .d.ts files, want 64", len(seenDeclFiles))
		}

		// Thin-root variant: 1 implementation root referencing 64 local .d.ts files
		// with skipLibCheck: false and skipDefaultLibCheck: true must also scale to
		// 4 checkers via checkedFirstPartyFiles and balance all 65 files across slots.
		const thinDeclRoot = "/reclaimable-thin-decl-roots"
		thinDeclFiles := make(map[string]string, 65)
		var refs strings.Builder
		thinDeclChecked := make([]string, 0, 65)
		for i := range 64 {
			rel := fmt.Sprintf("t_%02d.d.ts", i)
			full := tspath.ResolvePath(thinDeclRoot, rel)
			thinDeclFiles[full] = fmt.Sprintf("declare const t%02d: MissingThinType%02d;\n", i, i)
			thinDeclChecked = append(thinDeclChecked, full)
			fmt.Fprintf(&refs, "/// <reference path=%q />\n", "./"+rel)
		}
		thinEntry := tspath.ResolvePath(thinDeclRoot, "index.ts")
		thinDeclFiles[thinEntry] = refs.String() + "export const ok: number = 1;\n"
		thinDeclChecked = append(thinDeclChecked, thinEntry)

		thinDeclFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), thinDeclFiles)
		thinDeclHost := hostfs.CreateCompilerHost(thinDeclRoot, thinDeclFS)
		thinDeclCfg := testParsedCommandLine(mixedOpts, []string{thinEntry}, thinDeclHost)
		thinDeclRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			thinDeclCfg,
			thinDeclHost,
			false,
			lintprogram.NewFullProgramReclaimableCheckerPoolFactory(1),
		)
		if err != nil {
			t.Fatalf("thin-decl CreateProgram: %v", err)
		}
		thinDeclProg := lintprogram.NewFromCompiler(thinDeclRaw)
		if got := thinDeclProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("thin-decl ConfiguredCheckerCount = %d, want 4", got)
		}
		thinCounts := make(map[*checker.Checker]int, 4)
		for _, name := range thinDeclChecked {
			sf := thinDeclProg.GetSourceFile(name)
			if sf == nil {
				t.Fatalf("missing thin-decl source file %q", name)
			}
			c, done := thinDeclProg.TypeCheckerForFileExclusive(ctx, sf)
			thinCounts[c]++
			done()
		}
		if len(thinCounts) != 4 {
			t.Fatalf("thin-decl 65 checked files used %d of 4 checkers (%v), want all 4 active", len(thinCounts), thinCounts)
		}
		if thinSem := thinDeclProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil); len(thinSem) != 64 {
			t.Fatalf("thin-decl SemanticDiagnostics count = %d, want 64", len(thinSem))
		}

		// Tiny 1-file project with default lib checks enabled (skipLibCheck=false,
		// skipDefaultLibCheck=false) must NOT count bundled default lib files as
		// first-party demand and inflate to 4 checkers.
		const tinyDefaultLibRoot = "/reclaimable-tiny-default-lib"
		tinyEntry := tspath.ResolvePath(tinyDefaultLibRoot, "index.ts")
		tinyFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tinyEntry: "export const n: number = 1;\n",
		})
		tinyHost := hostfs.CreateCompilerHost(tinyDefaultLibRoot, tinyFS)
		tinyCfg := testParsedCommandLine(&core.CompilerOptions{
			Module: core.ModuleKindESNext,
			Lib:    []string{"lib.es2022.d.ts"},
		}, []string{tinyEntry}, tinyHost)
		tinyRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			tinyCfg,
			tinyHost,
			false,
			lintprogram.NewFullProgramReclaimableCheckerPoolFactory(1),
		)
		if err != nil {
			t.Fatalf("tiny default-lib CreateProgram: %v", err)
		}
		tinyProg := lintprogram.NewFromCompiler(tinyRaw)
		if got := tinyProg.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("tiny default-lib ConfiguredCheckerCount = %d, want 1", got)
		}
	})

	t.Run("full-program pool balances bound lint targets independently of checked libs and ts-nocheck", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			skipLibCheck bool
			noCheckFirst bool
			wantSemCount int
		}{
			{
				name:         "default library checks enabled",
				skipLibCheck: false,
				noCheckFirst: false,
				wantSemCount: 5,
			},
			{
				name:         "skipLibCheck with ts-nocheck on first 63 files",
				skipLibCheck: true,
				noCheckFirst: true,
				wantSemCount: 1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				const targetRoot = "/reclaimable-full-program-bound-targets"
				targetFiles := make(map[string]string, 64)
				targetNames := make([]string, 0, 64)
				for i := range 64 {
					name := tspath.ResolvePath(targetRoot, fmt.Sprintf("mod_%02d.ts", i))
					targetNames = append(targetNames, name)
					var src string
					if i == 63 || (!tc.noCheckFirst && i%16 == 0) {
						src = fmt.Sprintf("export const value%02d: number = \"%02d\";\n", i, i)
					} else {
						src = fmt.Sprintf("export const value%02d: number = %d;\n", i, 1000+i)
					}
					if tc.noCheckFirst && i != 63 {
						src = "// @ts-nocheck\n" + src
					}
					targetFiles[name] = src
				}
				targetFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), targetFiles)
				targetHost := hostfs.CreateCompilerHost(targetRoot, targetFS)
				targetOpts := &core.CompilerOptions{
					Strict: core.TSTrue,
					Module: core.ModuleKindESNext,
					Target: core.ScriptTargetES2022,
				}
				if tc.skipLibCheck {
					targetOpts.SkipLibCheck = core.TSTrue
				}

				baseTargetCfg := testParsedCommandLine(targetOpts, targetNames, targetHost)
				baseTargetRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseTargetCfg, targetHost, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseTargetProg := lintprogram.NewFromCompiler(baseTargetRaw)

				fullTargetCfg := testParsedCommandLine(targetOpts, targetNames, targetHost)
				fullTargetRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullTargetCfg,
					targetHost,
					false,
					lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(targetNames)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullTargetProg := lintprogram.NewFromCompiler(fullTargetRaw)
				fullTargetProg.ConfigureReclaimableTargets(len(targetNames), targetNames)
				if got := fullTargetProg.ConfiguredCheckerCount(); got != 4 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
				}

				wantSem := diagSigs(baseTargetProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil))
				gotSem := diagSigs(fullTargetProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil))
				if len(wantSem) != tc.wantSemCount {
					t.Fatalf("baseline SemanticDiagnostics count = %d (%v), want %d", len(wantSem), wantSem, tc.wantSemCount)
				}
				if !slices.Equal(gotSem, wantSem) {
					t.Fatalf("SemanticDiagnostics mismatch:\ngot:  %v\nwant: %v", gotSem, wantSem)
				}

				targetSet := make(map[string]struct{}, len(targetNames))
				targetCounts := make(map[*checker.Checker]int, 4)
				assignedChecker := make(map[*ast.SourceFile]*checker.Checker, len(targetNames))
				for _, name := range targetNames {
					targetSet[name] = struct{}{}
					sf := fullTargetProg.GetSourceFile(name)
					if sf == nil {
						t.Fatalf("missing source file %q", name)
					}
					c, done := fullTargetProg.TypeCheckerForFileExclusive(ctx, sf)
					targetCounts[c]++
					assignedChecker[sf] = c
					done()
				}
				groups := make([]int, 0, len(targetCounts))
				for _, count := range targetCounts {
					groups = append(groups, count)
				}
				slices.Sort(groups)
				t.Logf("bound target distribution across checkers = %v", groups)
				if !slices.Equal(groups, []int{16, 16, 16, 16}) {
					t.Fatalf("bound target checker distribution = %v, want [16 16 16 16]", groups)
				}
				for sf, wantChecker := range assignedChecker {
					c, done := fullTargetProg.TypeCheckerForFileExclusive(ctx, sf)
					done()
					if c != wantChecker {
						t.Fatalf("checker assignment for %q was not stable across queries", sf.FileName())
					}
				}

				if !tc.skipLibCheck {
					libCounts := make(map[*checker.Checker]int, 4)
					libFiles := 0
					for _, sf := range fullTargetProg.SourceFiles() {
						if _, isTarget := targetSet[sf.FileName().AsString()]; isTarget {
							continue
						}
						libFiles++
						c, done := fullTargetProg.TypeCheckerForFileExclusive(ctx, sf)
						libCounts[c]++
						done()
					}
					if libFiles == 0 {
						t.Fatal("fixture expected bundled default lib files in SourceFiles")
					}
					libGroups := make([]int, 0, len(libCounts))
					for _, count := range libCounts {
						libGroups = append(libGroups, count)
					}
					slices.Sort(libGroups)
					t.Logf("default lib distribution across checkers (%d files) = %v", libFiles, libGroups)
					if len(libCounts) != 4 {
						t.Fatalf("bundled default lib files used %d of 4 checkers (%v), want all 4 active", len(libCounts), libGroups)
					}
				}
			})
		}
	})

	t.Run("full-program pool balances unbound ts-nocheck declaration checks across all checkers", func(t *testing.T) {
		const dtsRoot = "/reclaimable-unbound-decl-checks"
		dtsEntries := make(map[string]string, 64)
		dtsNames := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(dtsRoot, fmt.Sprintf("mod_%02d.ts", i))
			dtsNames = append(dtsNames, name)
			dtsEntries[name] = "// @ts-nocheck\nexport const leak = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n"
		}
		dtsEntries[dtsNames[63]] = "export const ok = 1;\n"

		dtsFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), dtsEntries)
		dtsHost := hostfs.CreateCompilerHost(dtsRoot, dtsFS)
		dtsOpts := &core.CompilerOptions{
			Strict:       core.TSTrue,
			Module:       core.ModuleKindESNext,
			Target:       core.ScriptTargetES2022,
			SkipLibCheck: core.TSTrue,
			Declaration:  core.TSTrue,
		}

		baseDtsCfg := testParsedCommandLine(dtsOpts, dtsNames, dtsHost)
		baseDtsRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseDtsCfg, dtsHost, false, nil)
		if err != nil {
			t.Fatalf("baseline CreateProgram: %v", err)
		}
		baseDtsProg := lintprogram.NewFromCompiler(baseDtsRaw)

		fullDtsCfg := testParsedCommandLine(dtsOpts, dtsNames, dtsHost)
		fullDtsRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			fullDtsCfg,
			dtsHost,
			false,
			lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(dtsNames)),
		)
		if err != nil {
			t.Fatalf("full-program CreateProgram: %v", err)
		}
		fullDtsProg := lintprogram.NewFromCompiler(fullDtsRaw)
		if got := fullDtsProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}

		wantDiags := baseDtsProg.NoEmitDiagnostics(ctx)
		gotDiags := fullDtsProg.NoEmitDiagnostics(ctx)
		if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
			t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
		}
		if len(gotDiags) != 63 {
			t.Fatalf("NoEmitDiagnostics count = %d, want 63 TS4094 diagnostics", len(gotDiags))
		}

		noCheckCounts := make(map[*checker.Checker]int, 4)
		for _, d := range gotDiags {
			if d.Code() != 4094 || d.File() == nil || !fullDtsRaw.SkipTypeChecking(d.File(), false) {
				t.Fatalf("unexpected diagnostic %d on %v", d.Code(), d.File())
			}
			c, release := fullDtsProg.TypeCheckerForFile(ctx, d.File())
			noCheckCounts[c]++
			release()
		}
		noCheckGroups := make([]int, 0, len(noCheckCounts))
		for _, count := range noCheckCounts {
			noCheckGroups = append(noCheckGroups, count)
		}
		slices.Sort(noCheckGroups)
		if !slices.Equal(noCheckGroups, []int{15, 16, 16, 16}) {
			t.Fatalf("ts-nocheck TS4094 checker distribution = %v, want [15 16 16 16]", noCheckGroups)
		}

		allRootCounts := make(map[*checker.Checker]int, 4)
		for _, name := range dtsNames {
			sf := fullDtsProg.GetSourceFile(name)
			c, release := fullDtsProg.TypeCheckerForFile(ctx, sf)
			allRootCounts[c]++
			release()
		}
		allRootGroups := make([]int, 0, len(allRootCounts))
		for _, count := range allRootCounts {
			allRootGroups = append(allRootGroups, count)
		}
		slices.Sort(allRootGroups)
		if !slices.Equal(allRootGroups, []int{16, 16, 16, 16}) {
			t.Fatalf("all-root checker distribution = %v, want [16 16 16 16]", allRootGroups)
		}

		// Thin-root variant: 1 normal root importing 63 transitive // @ts-nocheck
		// files with Declaration: true must scale to 4 checkers and spread all 63
		// declaration-checked files evenly.
		const thinDtsRoot = "/reclaimable-thin-unbound-decl"
		thinEntries := make(map[string]string, 64)
		var imports strings.Builder
		for i := range 63 {
			rel := fmt.Sprintf("dep_%02d.ts", i)
			thinEntries[tspath.ResolvePath(thinDtsRoot, rel)] = "// @ts-nocheck\nexport const leak = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n"
			fmt.Fprintf(&imports, "import './dep_%02d';\n", i)
		}
		thinEntry := tspath.ResolvePath(thinDtsRoot, "index.ts")
		thinEntries[thinEntry] = imports.String() + "export const ok = 1;\n"

		thinFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), thinEntries)
		thinHost := hostfs.CreateCompilerHost(thinDtsRoot, thinFS)
		thinDtsCfg := testParsedCommandLine(dtsOpts, []string{thinEntry}, thinHost)
		thinDtsRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			thinDtsCfg,
			thinHost,
			false,
			lintprogram.NewFullProgramReclaimableCheckerPoolFactory(1),
		)
		if err != nil {
			t.Fatalf("thin declaration CreateProgram: %v", err)
		}
		thinDtsProg := lintprogram.NewFromCompiler(thinDtsRaw)
		if got := thinDtsProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("thin declaration ConfiguredCheckerCount = %d, want 4", got)
		}
		thinDiags := thinDtsProg.NoEmitDiagnostics(ctx)
		if len(thinDiags) != 63 {
			t.Fatalf("thin declaration NoEmitDiagnostics count = %d, want 63", len(thinDiags))
		}
		thinNoCheckCounts := make(map[*checker.Checker]int, 4)
		for _, d := range thinDiags {
			if d.Code() != 4094 || d.File() == nil {
				t.Fatalf("unexpected thin diagnostic %d on %v", d.Code(), d.File())
			}
			c, release := thinDtsProg.TypeCheckerForFile(ctx, d.File())
			thinNoCheckCounts[c]++
			release()
		}
		thinNoCheckGroups := make([]int, 0, len(thinNoCheckCounts))
		for _, count := range thinNoCheckCounts {
			thinNoCheckGroups = append(thinNoCheckGroups, count)
		}
		slices.Sort(thinNoCheckGroups)
		// index.ts carries 63 import declarations (~6 deps of syntax weight), so
		// LPT balances combined declaration weight by placing fewer deps on
		// index.ts's slot while keeping all 4 checkers active.
		if len(thinNoCheckGroups) != 4 || thinNoCheckGroups[0] < 10 || thinNoCheckGroups[3] > 20 {
			t.Fatalf("thin ts-nocheck TS4094 checker distribution = %v, want all 4 checkers balanced (10..20)", thinNoCheckGroups)
		}
	})

	t.Run("full-program pool balances ordinary declaration checks ahead of checked default libraries", func(t *testing.T) {
		const declLibRoot = "/reclaimable-decl-checked-default-libs"
		const fileCount = 32
		entries := make(map[string]string, fileCount)
		roots := make([]string, fileCount)
		for i := range fileCount {
			name := tspath.ResolvePath(declLibRoot, fmt.Sprintf("mod_%02d.ts", i))
			roots[i] = name
			entries[name] = "export const leak = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n"
		}

		for _, tc := range []struct {
			name         string
			skipLibCheck bool
		}{
			{name: "skipLibCheck false (checked default libs)", skipLibCheck: false},
			{name: "skipLibCheck true", skipLibCheck: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(declLibRoot, fsys)
				opts := &core.CompilerOptions{
					Strict:      core.TSTrue,
					Module:      core.ModuleKindESNext,
					Target:      core.ScriptTargetES2022,
					Declaration: core.TSTrue,
				}
				if tc.skipLibCheck {
					opts.SkipLibCheck = core.TSTrue
				}

				baseCfg := testParsedCommandLine(opts, roots, host)
				baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseProg := lintprogram.NewFromCompiler(baseRaw)

				fullCfg := testParsedCommandLine(opts, roots, host)
				fullRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullCfg,
					host,
					false,
					lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullProg := lintprogram.NewFromCompiler(fullRaw)
				if got := fullProg.ConfiguredCheckerCount(); got != 2 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
				}

				foundDOMLib := false
				for _, sf := range fullRaw.SourceFiles() {
					if strings.HasSuffix(sf.FileName().AsString(), "/lib.dom.d.ts") {
						foundDOMLib = true
						if !tc.skipLibCheck && fullRaw.SkipTypeChecking(sf, false) {
							t.Fatalf("fixture expected %q to be semantically checked when skipLibCheck is false", sf.FileName())
						}
						break
					}
				}
				if !foundDOMLib {
					t.Fatal("fixture expected bundled lib.dom.d.ts in SourceFiles")
				}

				wantDiags := baseProg.NoEmitDiagnostics(ctx)
				gotDiags := fullProg.NoEmitDiagnostics(ctx)
				if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
					t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
				}
				if len(gotDiags) != fileCount {
					t.Fatalf("NoEmitDiagnostics count = %d, want %d TS4094 diagnostics", len(gotDiags), fileCount)
				}

				seenFiles := make(map[string]struct{}, fileCount)
				declCounts := make(map[*checker.Checker]int, 2)
				for _, d := range gotDiags {
					if d.Code() != 4094 || d.File() == nil || fullRaw.SkipTypeChecking(d.File(), false) {
						t.Fatalf("unexpected diagnostic %d on %v", d.Code(), d.File())
					}
					seenFiles[d.File().FileName().AsString()] = struct{}{}
					c, release := fullProg.TypeCheckerForFile(ctx, d.File())
					declCounts[c]++
					release()
				}
				if len(seenFiles) != fileCount {
					t.Fatalf("TS4094 diagnostics covered %d distinct files, want %d", len(seenFiles), fileCount)
				}

				groups := make([]int, 0, fullProg.ConfiguredCheckerCount())
				for _, count := range declCounts {
					groups = append(groups, count)
				}
				for len(groups) < fullProg.ConfiguredCheckerCount() {
					groups = append(groups, 0)
				}
				slices.Sort(groups)
				if !slices.Equal(groups, []int{16, 16}) {
					t.Fatalf("declaration pass checker distribution = %v, want [16 16]", groups)
				}
			})
		}
	})

	t.Run("full-program pool isolates semantic weights from ts-nocheck declaration-only files", func(t *testing.T) {
		const semDeclRoot = "/reclaimable-semantic-isolated-from-ts-nocheck-decl"
		const dtsCount = 31
		entries := make(map[string]string, dtsCount+1)
		roots := make([]string, 0, dtsCount+1)
		for i := range dtsCount {
			name := tspath.ResolvePath(semDeclRoot, fmt.Sprintf("d_%02d.d.ts", i))
			roots = append(roots, name)
			entries[name] = fmt.Sprintf("export declare const v: UnknownType%02d;\n", i)
		}
		var generatedSrc strings.Builder
		generatedSrc.WriteString("// @ts-nocheck\n")
		for i := range 64 {
			fmt.Fprintf(&generatedSrc, "export const v%d = %d;\n", i, i)
		}
		generatedPath := tspath.ResolvePath(semDeclRoot, "generated.ts")
		roots = append(roots, generatedPath)
		entries[generatedPath] = generatedSrc.String()

		for _, tc := range []struct {
			name        string
			declaration bool
		}{
			{name: "declaration false", declaration: false},
			{name: "declaration true", declaration: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(semDeclRoot, fsys)
				opts := &core.CompilerOptions{
					Strict:              core.TSTrue,
					Module:              core.ModuleKindESNext,
					Target:              core.ScriptTargetES2022,
					SkipDefaultLibCheck: core.TSTrue,
				}
				if tc.declaration {
					opts.Declaration = core.TSTrue
				}

				baseCfg := testParsedCommandLine(opts, roots, host)
				baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseProg := lintprogram.NewFromCompiler(baseRaw)

				fullCfg := testParsedCommandLine(opts, roots, host)
				fullRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullCfg,
					host,
					false,
					lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullProg := lintprogram.NewFromCompiler(fullRaw)
				if got := fullProg.ConfiguredCheckerCount(); got != 2 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
				}

				generatedSF := fullProg.GetSourceFile(generatedPath)
				if generatedSF == nil || !fullRaw.SkipTypeChecking(generatedSF, false) {
					t.Fatalf("fixture expected %q to skip semantic checking", generatedPath)
				}

				wantDiags := baseProg.NoEmitDiagnostics(ctx)
				gotDiags := fullProg.NoEmitDiagnostics(ctx)
				if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
					t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
				}
				if len(gotDiags) != dtsCount {
					t.Fatalf("NoEmitDiagnostics count = %d, want %d TS2304 diagnostics", len(gotDiags), dtsCount)
				}

				seenFiles := make(map[string]struct{}, dtsCount)
				for _, d := range gotDiags {
					if d.Code() != diagnostics.Cannot_find_name_0.Code() || d.File() == nil || !d.File().IsDeclarationFile {
						t.Fatalf("unexpected diagnostic %d on %v", d.Code(), d.File())
					}
					seenFiles[d.File().FileName().AsString()] = struct{}{}
				}
				if len(seenFiles) != dtsCount {
					t.Fatalf("TS2304 diagnostics covered %d distinct files, want %d", len(seenFiles), dtsCount)
				}

				semCounts := make(map[*checker.Checker]int, 2)
				checkedInputs := 0
				for _, sf := range fullProg.SourceFiles() {
					if fullRaw.SkipTypeChecking(sf, false) {
						continue
					}
					checkedInputs++
					if !sf.IsDeclarationFile {
						t.Fatalf("unexpected non-declaration semantic input %q", sf.FileName())
					}
					c, release := fullProg.TypeCheckerForFile(ctx, sf)
					semCounts[c]++
					release()
				}
				if checkedInputs != dtsCount {
					t.Fatalf("semantic inputs = %d, want %d", checkedInputs, dtsCount)
				}

				groups := make([]int, 0, fullProg.ConfiguredCheckerCount())
				for _, count := range semCounts {
					groups = append(groups, count)
				}
				for len(groups) < fullProg.ConfiguredCheckerCount() {
					groups = append(groups, 0)
				}
				slices.Sort(groups)
				if !slices.Equal(groups, []int{15, 16}) {
					t.Fatalf("semantic pass checker distribution = %v, want [15 16]", groups)
				}
			})
		}
	})

	t.Run("full-program pool separates bound large declaration file and unbound large implementation file under declaration emit", func(t *testing.T) {
		const mixedLargeRoot = "/reclaimable-bound-dts-and-large-ts"
		for _, tc := range []struct {
			name          string
			declaration   bool
			withErrors    bool
			wantDiagCount int
		}{
			{name: "clean/declaration-true", declaration: true, withErrors: false, wantDiagCount: 0},
			{name: "clean/declaration-false", declaration: false, withErrors: false, wantDiagCount: 0},
			{name: "ts2304/declaration-true", declaration: true, withErrors: true, wantDiagCount: 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entries := make(map[string]string, 32)
				roots := make([]string, 0, 32)
				typeName := "number"
				if tc.withErrors {
					typeName = "MissingType"
				}
				var defs, impl strings.Builder
				for i := range 200 {
					fmt.Fprintf(&defs, "export declare const v%d: %s;\n", i, typeName)
					fmt.Fprintf(&impl, "export const v%d: %s = %d;\n", i, typeName, i)
				}
				typesPath := tspath.ResolvePath(mixedLargeRoot, "types.d.ts")
				largePath := tspath.ResolvePath(mixedLargeRoot, "large.ts")
				entries[typesPath] = defs.String()
				entries[largePath] = impl.String()
				roots = append(roots, typesPath, largePath)
				var small00Path string
				for i := range 30 {
					p := tspath.ResolvePath(mixedLargeRoot, fmt.Sprintf("small_%02d.ts", i))
					if i == 0 {
						small00Path = p
					}
					entries[p] = "export const s = 1;\n"
					roots = append(roots, p)
				}
				slices.Sort(roots)

				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(mixedLargeRoot, fsys)
				opts := &core.CompilerOptions{
					Strict:              core.TSTrue,
					Target:              core.ScriptTargetES2022,
					Module:              core.ModuleKindESNext,
					SkipDefaultLibCheck: core.TSTrue,
				}
				if tc.declaration {
					opts.Declaration = core.TSTrue
				}

				baseCfg := testParsedCommandLine(opts, roots, host)
				baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseProg := lintprogram.NewFromCompiler(baseRaw)

				fullCfg := testParsedCommandLine(opts, roots, host)
				fullRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullCfg,
					host,
					false,
					lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullProg := lintprogram.NewFromCompiler(fullRaw)
				boundTargets := []string{typesPath, small00Path}
				fullProg.ConfigureReclaimableTargets(len(boundTargets), boundTargets)
				if got := fullProg.ConfiguredCheckerCount(); got != 2 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
				}

				wantDiags := baseProg.NoEmitDiagnostics(ctx)
				gotDiags := fullProg.NoEmitDiagnostics(ctx)
				if len(gotDiags) != tc.wantDiagCount {
					t.Fatalf("NoEmitDiagnostics count = %d, want %d", len(gotDiags), tc.wantDiagCount)
				}
				if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
					t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
				}

				typesSF := fullProg.GetSourceFile(typesPath)
				largeSF := fullProg.GetSourceFile(largePath)
				if typesSF == nil || largeSF == nil {
					t.Fatalf("missing source files types=%v large=%v", typesSF, largeSF)
				}
				typesChecker, releaseTypes := fullProg.TypeCheckerForFile(ctx, typesSF)
				releaseTypes()
				largeChecker, releaseLarge := fullProg.TypeCheckerForFile(ctx, largeSF)
				releaseLarge()
				if typesChecker == largeChecker {
					t.Fatal("types.d.ts and large.ts were assigned to the same checker; want distinct checkers")
				}

				semWeights := make(map[*checker.Checker]int, 2)
				checkedInputs := 0
				for _, sf := range fullProg.SourceFiles() {
					if fullRaw.SkipTypeChecking(sf, false) {
						continue
					}
					checkedInputs++
					c, release := fullProg.TypeCheckerForFile(ctx, sf)
					semWeights[c] += max(1, sf.NodeCount+len(sf.Text())/100)
					release()
				}
				if checkedInputs != 32 {
					t.Fatalf("semantically checked inputs = %d, want 32", checkedInputs)
				}
				weights := make([]int, 0, len(semWeights))
				for _, w := range semWeights {
					weights = append(weights, w)
				}
				slices.Sort(weights)
				t.Logf("semantic weights across checkers = %v", weights)
				if len(weights) != 2 || weights[1]-weights[0] > 32 {
					t.Fatalf("semantic weights across checkers = %v, want balanced split across both checkers", weights)
				}
			})
		}
	})

	t.Run("LPT balances moderately skewed file sizes identically across root orders", func(t *testing.T) {
		const skewRoot = "/reclaimable-skewed-lpt"
		skewEntries := make(map[string]string, 64)
		baseNames := make([]string, 0, 64)
		var mediumSrc strings.Builder
		for j := range 12 {
			fmt.Fprintf(&mediumSrc, "export const value%d = %d;\n", j, j)
		}
		var largeSrc strings.Builder
		for j := range 256 {
			fmt.Fprintf(&largeSrc, "export const value%d = %d;\n", j, j)
		}
		for i := range 64 {
			name := tspath.ResolvePath(skewRoot, fmt.Sprintf("mod_%02d.ts", i))
			src := mediumSrc.String()
			if i == 63 {
				src = largeSrc.String()
			}
			skewEntries[name] = src
			baseNames = append(baseNames, name)
		}
		makeOrder := func(order string) []string {
			roots := slices.Clone(baseNames)
			switch order {
			case "large-last":
				return roots
			case "large-first":
				slices.Reverse(roots)
				return roots
			case "large-middle":
				large := roots[63]
				copy(roots[33:], roots[32:63])
				roots[32] = large
				return roots
			default:
				t.Fatalf("unknown order %q", order)
				return nil
			}
		}

		for _, poolMode := range []string{"full-program", "targeted"} {
			for _, order := range []string{"large-first", "large-middle", "large-last"} {
				t.Run(poolMode+"/"+order, func(t *testing.T) {
					roots := makeOrder(order)
					skewFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), skewEntries)
					skewHost := hostfs.CreateCompilerHost(skewRoot, skewFS)
					skewOpts := &core.CompilerOptions{
						Strict:       core.TSTrue,
						Module:       core.ModuleKindESNext,
						Target:       core.ScriptTargetES2022,
						SkipLibCheck: core.TSTrue,
					}
					skewCfg := testParsedCommandLine(skewOpts, roots, skewHost)
					var factory func(*compiler.Program) compiler.CheckerPool
					if poolMode == "full-program" {
						factory = lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots))
					} else {
						factory = lintprogram.NewReclaimableCheckerPoolFactory(len(roots), roots)
					}
					skewRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, skewCfg, skewHost, false, factory)
					if err != nil {
						t.Fatalf("CreateProgram: %v", err)
					}
					skewProg := lintprogram.NewFromCompiler(skewRaw)
					if poolMode == "full-program" {
						skewProg.ConfigureReclaimableTargets(len(roots), roots)
					}
					if got := skewProg.ConfiguredCheckerCount(); got != 4 {
						t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
					}
					counts := make(map[*checker.Checker]int, 4)
					for _, name := range roots {
						sf := skewProg.GetSourceFile(name)
						c, release := skewProg.TypeCheckerForFile(ctx, sf)
						counts[c]++
						release()
					}
					groups := make([]int, 0, len(counts))
					for _, count := range counts {
						groups = append(groups, count)
					}
					slices.Sort(groups)
					if !slices.Equal(groups, []int{1, 21, 21, 21}) {
						t.Fatalf("%s %s distribution = %v, want [1 21 21 21]", poolMode, order, groups)
					}
				})
			}
		}
	})

	t.Run("Skew cap right-sizes dominant-file workloads identically across root orders", func(t *testing.T) {
		const skewRoot = "/reclaimable-skew-cap"
		skewEntries := make(map[string]string, 64)
		baseNames := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(skewRoot, fmt.Sprintf("mod_%02d.ts", i))
			src := "export const value = 1;\n"
			if i == 63 {
				var b strings.Builder
				for j := range 256 {
					fmt.Fprintf(&b, "export const value%d = %d;\n", j, j)
				}
				src = b.String()
			}
			skewEntries[name] = src
			baseNames = append(baseNames, name)
		}
		makeOrder := func(order string) []string {
			roots := slices.Clone(baseNames)
			switch order {
			case "large-last":
				return roots
			case "large-first":
				slices.Reverse(roots)
				return roots
			case "large-middle":
				large := roots[63]
				copy(roots[33:], roots[32:63])
				roots[32] = large
				return roots
			default:
				t.Fatalf("unknown order %q", order)
				return nil
			}
		}

		for _, poolMode := range []string{"full-program", "targeted"} {
			for _, order := range []string{"large-first", "large-middle", "large-last"} {
				t.Run(poolMode+"/"+order, func(t *testing.T) {
					roots := makeOrder(order)
					skewFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), skewEntries)
					skewHost := hostfs.CreateCompilerHost(skewRoot, skewFS)
					skewOpts := &core.CompilerOptions{
						Strict:       core.TSTrue,
						Module:       core.ModuleKindESNext,
						Target:       core.ScriptTargetES2022,
						SkipLibCheck: core.TSTrue,
					}
					skewCfg := testParsedCommandLine(skewOpts, roots, skewHost)
					var factory func(*compiler.Program) compiler.CheckerPool
					if poolMode == "full-program" {
						factory = lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots))
					} else {
						factory = lintprogram.NewReclaimableCheckerPoolFactory(len(roots), roots)
					}
					skewRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, skewCfg, skewHost, false, factory)
					if err != nil {
						t.Fatalf("CreateProgram: %v", err)
					}
					skewProg := lintprogram.NewFromCompiler(skewRaw)
					if poolMode == "full-program" {
						skewProg.ConfigureReclaimableTargets(len(roots), roots)
					}
					// Total weight <= 2 * maxFileWeight, so 2 checkers already achieve the
					// exact theoretical minimum peak load (maxFileWeight) without wasting
					// 2 extra checker heaps.
					if got := skewProg.ConfiguredCheckerCount(); got != 2 {
						t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
					}
					counts := make(map[*checker.Checker]int, 2)
					for _, name := range roots {
						sf := skewProg.GetSourceFile(name)
						c, release := skewProg.TypeCheckerForFile(ctx, sf)
						counts[c]++
						release()
					}
					groups := make([]int, 0, len(counts))
					for _, count := range counts {
						groups = append(groups, count)
					}
					slices.Sort(groups)
					if !slices.Equal(groups, []int{1, 63}) {
						t.Fatalf("%s %s distribution = %v, want [1 63]", poolMode, order, groups)
					}
				})
			}
		}

		// Explicit compilerOptions.Checkers overrides dominant-file skew capping and
		// still distributes the 63 small files evenly across the remaining 3 checkers.
		four := 4
		roots := makeOrder("large-last")
		skewFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), skewEntries)
		skewHost := hostfs.CreateCompilerHost(skewRoot, skewFS)
		explicitCfg := testParsedCommandLine(&core.CompilerOptions{
			Strict:       core.TSTrue,
			Module:       core.ModuleKindESNext,
			Target:       core.ScriptTargetES2022,
			SkipLibCheck: core.TSTrue,
			Checkers:     &four,
		}, roots, skewHost)
		explicitRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			explicitCfg,
			skewHost,
			false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(roots), roots),
		)
		if err != nil {
			t.Fatalf("CreateProgram(explicit): %v", err)
		}
		explicitProg := lintprogram.NewFromCompiler(explicitRaw)
		if got := explicitProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("explicit ConfiguredCheckerCount = %d, want 4", got)
		}
		counts := make(map[*checker.Checker]int, 4)
		for _, name := range roots {
			sf := explicitProg.GetSourceFile(name)
			c, release := explicitProg.TypeCheckerForFile(ctx, sf)
			counts[c]++
			release()
		}
		groups := make([]int, 0, len(counts))
		for _, count := range counts {
			groups = append(groups, count)
		}
		slices.Sort(groups)
		if !slices.Equal(groups, []int{1, 21, 21, 21}) {
			t.Fatalf("explicit 4-checker skewed distribution = %v, want [1 21 21 21]", groups)
		}
	})
}

func TestReclaimableCheckerPoolLazySlotMaterialization(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	lintprogram.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/reclaimable-lazy-slots"
	const fileCount = 64
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, p)
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
	ctx := t.Context()

	t.Run("borrowing one file materializes only one of four slots", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}
		if lintprogram.HasInitializedReclaimableCheckersForTest(t, raw) {
			t.Fatal("expected cold pool view to remain uninitialized before first borrow")
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("cold MaterializedReclaimableCheckerCountForTest = %d, want 0", got)
		}

		// Borrow one file -> only its single shard checker is materialized.
		sf0 := prog.GetSourceFile(names[0])
		c0, rel0 := prog.TypeCheckerForFileExclusive(ctx, sf0)
		rel0()
		if c0 == nil {
			t.Fatal("expected non-nil checker on first borrow")
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("after 1 file borrow: materialized = %d, want 1", got)
		}
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount after 1 borrow = %d, want 4", got)
		}

		// Borrow a file mapped to a distinct shard -> exactly 2 materialized.
		var secondChecker *checker.Checker
		for _, name := range names[1:] {
			sf := prog.GetSourceFile(name)
			c, rel := prog.TypeCheckerForFileExclusive(ctx, sf)
			rel()
			if c != c0 {
				secondChecker = c
				break
			}
		}
		if secondChecker == nil {
			t.Fatal("expected at least one file mapped to a different checker shard")
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 2 {
			t.Fatalf("after 2 distinct shard borrows: materialized = %d, want 2", got)
		}
	})

	t.Run("cold GlobalDiagnostics materializes only one slot and stays zero after reclamation", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		prog.EnableNativeShardReclamation()

		countTS2318 := func(diags []*ast.Diagnostic) int {
			n := 0
			for _, d := range diags {
				if d != nil && d.Code() == 2318 {
					n++
				}
			}
			return n
		}

		before := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
		if got := countTS2318(before); got != 10 {
			t.Fatalf("cold GlobalDiagnostics TS2318 count = %d, want 10", got)
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("cold GlobalDiagnostics materialized %d checkers, want 1", got)
		}

		// Reclaim slot 0 by finding a file assigned to slot 0 (which is the sole
		// materialized checker) and reclaiming it.
		var slot0SF *ast.SourceFile
		for _, name := range names {
			sf := prog.GetSourceFile(name)
			if prog.ReclaimNativeShardChecker(sf) {
				slot0SF = sf
				break
			}
		}
		if slot0SF == nil {
			t.Fatal("failed to reclaim the lazily materialized slot 0 checker")
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("after reclaiming sole live slot: materialized = %d, want 0", got)
		}

		// GlobalDiagnostics after reclaiming all materialized slots must return
		// retired globals without instantiating any new checker.
		after := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
		if got := countTS2318(after); got != 10 {
			t.Fatalf("post-reclaim GlobalDiagnostics TS2318 count = %d, want 10", got)
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("post-reclaim GlobalDiagnostics unexpectedly materialized %d checkers, want 0", got)
		}
	})

	t.Run("ShrinkCheckersAfterNative on partially materialized pool retires live globals and stays lazy", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)

		// Materialize only shard of names[0].
		sf0 := prog.GetSourceFile(names[0])
		c0, rel0 := prog.TypeCheckerForFileExclusive(ctx, sf0)
		rel0()
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("materialized before shrink = %d, want 1", got)
		}

		// Pick an anchor mapped to a DIFFERENT shard without materializing it by
		// checking names[1] (which under 4-slot balanced LPT lands on slot 1).
		anchorSF := prog.GetSourceFile(names[1])
		slotsDropped, materializedDropped := prog.ShrinkCheckersAfterNative(anchorSF)
		if slotsDropped != 3 || materializedDropped != 1 {
			t.Fatalf("ShrinkCheckersAfterNative() = (%d, %d), want (3, 1)", slotsDropped, materializedDropped)
		}
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount after shrink = %d, want 1", got)
		}
		// Anchor slot (slot 1) was never materialized, while slot 0 was dropped
		// with its globals retired.
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("materialized after shrinking to cold anchor = %d, want 0", got)
		}
		globs := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
		ts2318 := 0
		for _, d := range globs {
			if d != nil && d.Code() == 2318 {
				ts2318++
			}
		}
		if ts2318 != 10 {
			t.Fatalf("post-shrink GlobalDiagnostics TS2318 count = %d, want 10", ts2318)
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("post-shrink GlobalDiagnostics materialized %d checkers, want 0 (globals already retired)", got)
		}

		// Borrowing on the shrunk pool lazily materializes a fresh single checker.
		cAfter, relAfter := prog.TypeCheckerForFileExclusive(ctx, sf0)
		relAfter()
		if cAfter == nil || cAfter == c0 {
			t.Fatalf("post-shrink borrow returned %p (dropped slot0=%p), want fresh anchor checker", cAfter, c0)
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("after post-shrink borrow: materialized = %d, want 1", got)
		}
	})

	t.Run("ShrinkCheckersAfterNative on uninitialized pool reports dropped slots and zero materialized", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		slotsDropped, materializedDropped := prog.ShrinkCheckersAfterNative(prog.GetSourceFile(names[0]))
		if slotsDropped != 3 || materializedDropped != 0 {
			t.Fatalf("uninitialized ShrinkCheckersAfterNative() = (%d, %d), want (3, 0)", slotsDropped, materializedDropped)
		}
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount after uninitialized shrink = %d, want 1", got)
		}
	})

	t.Run("CheckerSlotForFile resolves all four slots without materializing checkers", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)

		seenSlots := make(map[int]int, 4)
		for _, name := range names {
			sf := prog.GetSourceFile(name)
			slotIdx, ok := prog.CheckerSlotForFile(sf)
			if !ok {
				t.Fatalf("CheckerSlotForFile(%q) ok = false, want true on reclaimable pool", name)
			}
			seenSlots[slotIdx]++
		}
		if len(seenSlots) != 4 {
			t.Fatalf("CheckerSlotForFile covered %d distinct slots (%v), want 4", len(seenSlots), seenSlots)
		}
		if got := lintprogram.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("CheckerSlotForFile materialized %d checkers, want 0", got)
		}

		// Default compiler pools and source-only Programs report ok == false.
		defaultRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
		if err != nil {
			t.Fatalf("default CreateProgram: %v", err)
		}
		defaultProg := lintprogram.NewFromCompiler(defaultRaw)
		if _, ok := defaultProg.CheckerSlotForFile(defaultProg.GetSourceFile(names[0])); ok {
			t.Fatal("default compiler pool unexpectedly reported CheckerSlotForFile ok == true")
		}
		sourceOnly := lintprogram.NewSourceOnlyFromCompiler(raw)
		if _, ok := sourceOnly.CheckerSlotForFile(sourceOnly.GetSourceFile(names[0])); ok {
			t.Fatal("source-only Program unexpectedly reported CheckerSlotForFile ok == true")
		}
	})
}

func TestFullProgramSkewCapSkipsWhenDefaultLibsChecked(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	lintprogram.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/full-program-skew-checked-default-libs"
	entries := make(map[string]string, 64)
	roots := make([]string, 0, 64)
	var giant strings.Builder
	for j := range 2000 {
		fmt.Fprintf(&giant, "export const g%d: number = %d;\n", j, j)
	}
	for i := range 64 {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		if i == 0 {
			entries[p] = giant.String()
		} else {
			entries[p] = "export const s = 1;\n"
		}
		roots = append(roots, p)
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)

	// With skipLibCheck=false and skipDefaultLibCheck=false, bundled ES libs
	// participate in semantic checking alongside the source files, so full-program
	// skew capping must NOT under-cap to 1 checker based solely on skewed sources.
	checkedLibCfg := testParsedCommandLine(&core.CompilerOptions{
		Strict: core.TSTrue,
		Module: core.ModuleKindESNext,
		Lib:    []string{"lib.es2022.d.ts"},
	}, roots, host)
	checkedLibRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		checkedLibCfg,
		host,
		false,
		lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
	)
	if err != nil {
		t.Fatalf("CreateProgram(checked libs): %v", err)
	}
	checkedLibProg := lintprogram.NewFromCompiler(checkedLibRaw)
	if got := checkedLibProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("checked default libs ConfiguredCheckerCount = %d, want 4 (must not under-cap to 1)", got)
	}

	// With skipLibCheck=true, default libs are skipped and the single giant source
	// file accounts for >95% of checked syntax weight, so skew cap right-sizes to 1.
	skippedLibCfg := testParsedCommandLine(&core.CompilerOptions{
		Strict:       core.TSTrue,
		Module:       core.ModuleKindESNext,
		Lib:          []string{"lib.es2022.d.ts"},
		SkipLibCheck: core.TSTrue,
	}, roots, host)
	skippedLibRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		skippedLibCfg,
		host,
		false,
		lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
	)
	if err != nil {
		t.Fatalf("CreateProgram(skipLibCheck): %v", err)
	}
	skippedLibProg := lintprogram.NewFromCompiler(skippedLibRaw)
	if got := skippedLibProg.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("skipLibCheck ultra-skew ConfiguredCheckerCount = %d, want 1", got)
	}
}

func TestReclaimableCheckerPoolFENNELLocalityParity(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	lintprogram.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/reclaimable-fennel-locality-e2e"
	const clusters = 4
	const perCluster = 16
	entries := make(map[string]string, clusters*perCluster)
	roots := make([]string, 0, clusters*perCluster)
	clusterPaths := make([][]string, clusters)
	for cl := range clusters {
		var barrel strings.Builder
		for i := range perCluster - 1 {
			p := tspath.ResolvePath(root, fmt.Sprintf("feat_%d/file_%02d.ts", cl, i))
			var body strings.Builder
			for prev := max(0, i-2); prev < i; prev++ {
				fmt.Fprintf(&body, "import { fn_%d_%02d } from './file_%02d';\n", cl, prev, prev)
			}
			for line := range 6 + (perCluster - i) {
				fmt.Fprintf(&body, "export const c%d_%02d_%d = %d;\n", cl, i, line, line)
			}
			// Inject one type error per cluster to verify diagnostic parity.
			if i == perCluster-2 {
				fmt.Fprintf(&body, "export const err_%d: string = %d;\n", cl, cl)
			}
			fmt.Fprintf(&body, "export function fn_%d_%02d(x: number): number { return x + %d", cl, i, i)
			for prev := max(0, i-2); prev < i; prev++ {
				fmt.Fprintf(&body, " + fn_%d_%02d(x)", cl, prev)
			}
			body.WriteString("; }\n")
			entries[p] = body.String()
			roots = append(roots, p)
			clusterPaths[cl] = append(clusterPaths[cl], p)
			fmt.Fprintf(&barrel, "export { fn_%d_%02d } from './file_%02d';\n", cl, i, i)
		}
		bp := tspath.ResolvePath(root, fmt.Sprintf("feat_%d/index.ts", cl))
		entries[bp] = barrel.String()
		roots = append(roots, bp)
		clusterPaths[cl] = append(clusterPaths[cl], bp)
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := &core.CompilerOptions{
		Strict:       core.TSTrue,
		Module:       core.ModuleKindESNext,
		Target:       core.ScriptTargetES2022,
		Declaration:  core.TSTrue,
		SkipLibCheck: core.TSTrue,
	}
	ctx := t.Context()

	baseCfg := testParsedCommandLine(opts, roots, host)
	baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
	if err != nil {
		t.Fatalf("baseline CreateProgram: %v", err)
	}
	baseProg := lintprogram.NewFromCompiler(baseRaw)
	wantDiags := baseProg.NoEmitDiagnostics(ctx)
	if len(wantDiags) != clusters {
		t.Fatalf("baseline NoEmitDiagnostics = %d, want %d", len(wantDiags), clusters)
	}

	for _, mode := range []string{"targeted", "full-program"} {
		t.Run(mode, func(t *testing.T) {
			cfg := testParsedCommandLine(opts, roots, host)
			var factory func(*compiler.Program) compiler.CheckerPool
			if mode == "full-program" {
				factory = lintprogram.NewFullProgramReclaimableCheckerPoolFactory(len(roots))
			} else {
				factory = lintprogram.NewReclaimableCheckerPoolFactory(len(roots), roots)
			}
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, factory)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", mode, err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			if got := prog.ConfiguredCheckerCount(); got != 4 {
				t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
			}

			gotDiags := prog.NoEmitDiagnostics(ctx)
			if len(gotDiags) != len(wantDiags) {
				t.Fatalf("NoEmitDiagnostics count = %d, want %d", len(gotDiags), len(wantDiags))
			}

			// Verify all 4 checkers are active and each cluster stays predominantly
			// on a single checker (high locality + balanced load).
			byChecker := make(map[*checker.Checker]int, 4)
			sameClusterHits := 0
			totalFiles := 0
			for cl := range clusters {
				clCounts := make(map[*checker.Checker]int, 4)
				for _, p := range clusterPaths[cl] {
					sf := prog.GetSourceFile(p)
					c, rel := prog.TypeCheckerForFileExclusive(ctx, sf)
					rel()
					byChecker[c]++
					clCounts[c]++
					totalFiles++
				}
				maxInCluster := 0
				for _, cnt := range clCounts {
					if cnt > maxInCluster {
						maxInCluster = cnt
					}
				}
				sameClusterHits += maxInCluster
			}
			if len(byChecker) != 4 {
				t.Fatalf("expected 4 active checkers, got %d", len(byChecker))
			}
			if sameClusterHits*100 < totalFiles*90 {
				t.Fatalf("FENNEL cluster cohesion = %d/%d (%.1f%%), want >= 90%%",
					sameClusterHits, totalFiles, float64(sameClusterHits)*100/float64(totalFiles))
			}
		})
	}
}

type countingExternalGlobalPool struct {
	program *compiler.Program
	once    sync.Once
	checker *checker.Checker
	mu      sync.Mutex
	calls   *atomic.Int32
	extra   []*ast.Diagnostic
}

func (p *countingExternalGlobalPool) GetChecker(_ context.Context, _ *ast.SourceFile) (*checker.Checker, func()) {
	p.calls.Add(1)
	p.once.Do(func() {
		p.checker, _ = checker.NewChecker(p.program, nil)
	})
	p.mu.Lock()
	return p.checker, sync.OnceFunc(func() { p.mu.Unlock() })
}

func (p *countingExternalGlobalPool) GetGlobalDiagnostics() []*ast.Diagnostic {
	return slices.Clone(p.extra)
}

func TestNonDefaultLibrarySourceFilesIncludesExternalDTSAndExcludesBundledLibs(t *testing.T) {
	const root = "/non-default-lib-sources"
	files := map[string]string{
		tspath.ResolvePath(root, "tsconfig.json"):                     `{"compilerOptions":{"lib":["es2022"],"module":"ESNext","moduleResolution":"Bundler"},"files":["index.ts","local.ts"]}`,
		tspath.ResolvePath(root, "index.ts"):                          `import { a } from "ext-pkg/a"; import { b } from "ext-pkg/b"; import { local } from "./local"; export const v = a + b + local;`,
		tspath.ResolvePath(root, "local.ts"):                          `export const local = 1;`,
		tspath.ResolvePath(root, "node_modules/ext-pkg/package.json"): `{"name":"ext-pkg","version":"1.0.0"}`,
		tspath.ResolvePath(root, "node_modules/ext-pkg/a.d.ts"):       `export declare const a: number;`,
		tspath.ResolvePath(root, "node_modules/ext-pkg/b.d.ts"):       `export declare const b: number;`,
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgram(false, fsys, root, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	if len(prog.SourceFiles()) <= 4 {
		t.Fatalf("expected bundled lib.*.d.ts files in SourceFiles, got %d", len(prog.SourceFiles()))
	}
	if got := len(prog.FirstPartySourceFiles()); got != 2 {
		t.Fatalf("len(FirstPartySourceFiles) = %d, want 2", got)
	}
	nonDefault := prog.NonDefaultLibrarySourceFiles()
	if len(nonDefault) != 4 {
		t.Fatalf("len(NonDefaultLibrarySourceFiles) = %d, want 4 (2 first-party + 2 node_modules .d.ts)", len(nonDefault))
	}
	if got := prog.NonDefaultLibrarySourceFileCount(); got != 4 {
		t.Fatalf("NonDefaultLibrarySourceFileCount = %d, want 4", got)
	}
	for _, sf := range nonDefault {
		if prog.IsSourceFileDefaultLibrary(sf) {
			t.Fatalf("NonDefaultLibrarySourceFiles included default library %q", sf.FileName())
		}
	}
}

func TestReclaimableCheckerPoolNativeShardReclamationAndConcurrentRecovery(t *testing.T) {
	const root = "/native-shard-reclamation"
	files := make(map[string]string, 64)
	names := make([]string, 0, 64)
	for i := range 64 {
		p := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		names = append(names, p)
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)

	// allowShrink=false keeps ReclaimNativeShardChecker a strict no-op.
	noShrinkRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		lintprogram.NewRightSizedCheckerPoolFactory(len(names), names, false),
	)
	if err != nil {
		t.Fatalf("CreateProgram(allowShrink=false): %v", err)
	}
	noShrinkProg := lintprogram.NewFromCompiler(noShrinkRaw)
	noShrinkProg.EnableNativeShardReclamation()
	ctx := t.Context()
	sf0 := noShrinkProg.GetSourceFile(names[0])
	cBefore, releaseBefore := noShrinkProg.TypeCheckerForFileExclusive(ctx, sf0)
	releaseBefore()
	noShrinkProg.ReclaimNativeShardChecker(sf0)
	cAfter, releaseAfter := noShrinkProg.TypeCheckerForFileExclusive(ctx, sf0)
	releaseAfter()
	if cAfter != cBefore {
		t.Fatal("allowShrink=false pool reclaimed checker despite shrinking disabled")
	}

	// allowShrink=true with EnableNativeShardReclamation reclaims only the
	// finished shard's checker while sibling shards remain live, and any
	// subsequent borrow transparently recreates a checker under -race.
	shrinkRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgram(allowShrink=true): %v", err)
	}
	shrinkProg := lintprogram.NewFromCompiler(shrinkRaw)
	shrinkProg.EnableNativeShardReclamation()

	byChecker := make(map[*checker.Checker]*ast.SourceFile, 4)
	for _, name := range names {
		sf := shrinkProg.GetSourceFile(name)
		c, rel := shrinkProg.TypeCheckerForFileExclusive(ctx, sf)
		if _, exists := byChecker[c]; !exists {
			byChecker[c] = sf
		}
		rel()
		if len(byChecker) == 4 {
			break
		}
	}
	if len(byChecker) != 4 {
		t.Fatalf("expected 4 distinct checker shards, got %d", len(byChecker))
	}

	var firstSF *ast.SourceFile
	var firstWeak weak.Pointer[checker.Checker]
	siblingWeakRefs := make([]weak.Pointer[checker.Checker], 0, 3)
	for c, sf := range byChecker {
		if firstSF == nil {
			firstSF = sf
			firstWeak = weak.Make(c)
		} else {
			siblingWeakRefs = append(siblingWeakRefs, weak.Make(c))
		}
	}
	clear(byChecker)

	shrinkProg.ReclaimNativeShardChecker(firstSF)
	deadline := time.Now().Add(5 * time.Second)
	for firstWeak.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("reclaimed shard checker remained reachable after ReclaimNativeShardChecker + GC")
		}
		runtime.GC()
		runtime.Gosched()
	}
	for i, wp := range siblingWeakRefs {
		if wp.Value() == nil {
			t.Fatalf("sibling shard %d checker was unexpectedly reclaimed", i)
		}
	}

	// Concurrent borrow + reclaim + global diagnostics under -race must stay safe.
	sources := shrinkProg.SourceFiles()
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for iter := range 16 {
				sf := sources[(w*5+iter)%len(sources)]
				c, rel := shrinkProg.TypeCheckerForFileExclusive(ctx, sf)
				if c == nil {
					t.Errorf("GetChecker returned nil after reclamation")
					rel()
					return
				}
				if len(sf.Statements.Nodes) > 0 {
					_ = c.GetTypeAtLocation(sf.Statements.Nodes[0])
				}
				rel()
				if iter%4 == 0 {
					shrinkProg.ReclaimNativeShardChecker(sf)
				}
				_ = shrinkProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
			}
		})
	}
	wg.Wait()
}

func TestGlobalDiagnosticsPreservedAcrossNativeShardReclamation(t *testing.T) {
	const root = "/reclaim-global-diags"
	const fileCount = 64
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		files[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		names = append(names, p)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
	ctx := t.Context()

	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	prog.EnableNativeShardReclamation()

	countTS2318 := func(diags []*ast.Diagnostic) int {
		count := 0
		for _, d := range diags {
			if d != nil && d.Code() == 2318 {
				count++
			}
		}
		return count
	}

	before := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if got := countTS2318(before); got != 10 {
		t.Fatalf("before lint TS2318 count = %d, want 10 (total=%d)", got, len(before))
	}

	byChecker := make(map[*checker.Checker]*ast.SourceFile, 4)
	for _, name := range names {
		sf := prog.GetSourceFile(name)
		c, rel := prog.TypeCheckerForFileExclusive(ctx, sf)
		if _, exists := byChecker[c]; !exists {
			byChecker[c] = sf
		}
		rel()
		if len(byChecker) == 4 {
			break
		}
	}
	if len(byChecker) != 4 {
		t.Fatalf("expected 4 distinct checker shards, got %d", len(byChecker))
	}

	shardFiles := make([]*ast.SourceFile, 0, len(byChecker))
	weakRefs := make([]weak.Pointer[checker.Checker], 0, len(byChecker))
	for c, sf := range byChecker {
		shardFiles = append(shardFiles, sf)
		weakRefs = append(weakRefs, weak.Make(c))
	}
	clear(byChecker)

	for _, sf := range shardFiles {
		prog.ReclaimNativeShardChecker(sf)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := 0
		for _, wp := range weakRefs {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d reclaimed shard checkers remained reachable after GC", alive)
		}
		runtime.GC()
		runtime.Gosched()
	}

	afterReclaim := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if got := countTS2318(afterReclaim); got != 10 {
		t.Fatalf("immediately after native shard reclamation TS2318 count = %d, want 10 (total=%d)", got, len(afterReclaim))
	}

	// Another checker checkout on a reclaimed slot must still return all 10 TS2318 diagnostics.
	c, rel := prog.TypeCheckerForFileExclusive(ctx, shardFiles[0])
	if c == nil {
		rel()
		t.Fatal("expected non-nil checker on post-reclamation checkout")
	}
	rel()

	afterCheckout := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if got := countTS2318(afterCheckout); got != 10 {
		t.Fatalf("after post-reclamation checkout TS2318 count = %d, want 10 (total=%d)", got, len(afterCheckout))
	}
}

func TestCachedLockFreeConcurrentAndExternalReadTracker(t *testing.T) {
	t.Parallel()

	const root = "/lock-free-cache-concurrent"
	fileA := tspath.ResolvePath(root, "a.ts")
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileA: "export const a = 1;\n",
	})
	baseProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fileA},
		Host:            hostfs.CreateCompilerHost(root, fsys),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	type pureKey int
	type extKey int
	type untrackedKey struct{}
	type nestedKey struct{}

	// Warm one untracked key first so tracked readers must observe external FS.
	var untrackedBuilds atomic.Int32
	if got := lintprogram.Cached(baseProg, untrackedKey{}, func() int {
		return int(untrackedBuilds.Add(1))
	}); got != 1 {
		t.Fatalf("untracked build = %d, want 1", got)
	}

	const (
		workers  = 32
		keyCount = 8
	)
	var pureBuilds [keyCount]atomic.Int32
	var extBuilds [keyCount]atomic.Int32
	var nestedBuilds atomic.Int32

	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			<-start
			for k := range keyCount {
				var pureTracker lintprogram.ExternalReadTracker
				pureView := baseProg.WithExternalReadTracker(&pureTracker)
				var gotPure int
				switch w % 3 {
				case 0:
					gotPure = lintprogram.Cached(pureView, pureKey(k), func() int {
						_ = pureView.Options()
						return int(pureBuilds[k].Add(1))*100 + k
					})
				case 1:
					gotPure = lintprogram.CachedByUniverse(pureView, pureKey(k), func() int {
						_ = pureView.Options()
						return int(pureBuilds[k].Add(1))*100 + k
					})
				default:
					gotPure = lintprogram.CachedByFS(pureView, pureKey(k), func() int {
						_ = pureView.Options()
						return int(pureBuilds[k].Add(1))*100 + k
					})
				}
				if gotPure != 100+k {
					t.Errorf("pure key %d = %d, want %d", k, gotPure, 100+k)
				}
				if pureTracker.ObservedExternalFS() || pureTracker.ObservedProgram() {
					t.Errorf("pure key %d unexpectedly marked tracker: ext=%v prog=%v", k, pureTracker.ObservedExternalFS(), pureTracker.ObservedProgram())
				}

				var extTracker lintprogram.ExternalReadTracker
				extView := baseProg.WithExternalReadTracker(&extTracker)
				gotExt := lintprogram.CachedByFS(extView, extKey(k), func() bool {
					extBuilds[k].Add(1)
					return extView.FileExists(fileA)
				})
				if !gotExt || !extTracker.ObservedExternalFS() || extTracker.ObservedProgram() {
					t.Errorf("external key %d: got=%v ext=%v prog=%v", k, gotExt, extTracker.ObservedExternalFS(), extTracker.ObservedProgram())
				}
			}

			var untrackedTracker lintprogram.ExternalReadTracker
			uView := baseProg.WithExternalReadTracker(&untrackedTracker)
			if got := lintprogram.Cached(uView, untrackedKey{}, func() int {
				return int(untrackedBuilds.Add(1))
			}); got != 1 || !untrackedTracker.ObservedExternalFS() {
				t.Errorf("untracked key hit: got=%d ext=%v", got, untrackedTracker.ObservedExternalFS())
			}

			var nestedTracker lintprogram.ExternalReadTracker
			nView := baseProg.WithExternalReadTracker(&nestedTracker)
			if got := lintprogram.Cached(nView, nestedKey{}, func() bool {
				nestedBuilds.Add(1)
				return lintprogram.CachedByFS(nView, extKey(0), func() bool {
					return nView.FileExists(fileA)
				})
			}); !got || !nestedTracker.ObservedExternalFS() {
				t.Errorf("nested key: got=%v ext=%v", got, nestedTracker.ObservedExternalFS())
			}
		})
	}
	close(start)
	wg.Wait()

	for k := range keyCount {
		if got := pureBuilds[k].Load(); got != 1 {
			t.Fatalf("pureBuilds[%d] = %d, want 1", k, got)
		}
		if got := extBuilds[k].Load(); got != 1 {
			t.Fatalf("extBuilds[%d] = %d, want 1", k, got)
		}
	}
	if got := untrackedBuilds.Load(); got != 1 {
		t.Fatalf("untrackedBuilds = %d, want 1", got)
	}
	if got := nestedBuilds.Load(); got != 1 {
		t.Fatalf("nestedBuilds = %d, want 1", got)
	}
}

func TestCachedAndCachedUniverseFilePanicDoesNotPoison(t *testing.T) {
	t.Parallel()

	const root = "/panic-cache-recovery"
	fileA := tspath.ResolvePath(root, "a.ts")
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileA: "export const a = 1;\n",
	})
	prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fileA},
		Host:            hostfs.CreateCompilerHost(root, fsys),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	type panicKey struct{}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = lintprogram.Cached(prog, panicKey{}, func() int { panic("cached boom") })
	}()
	if recovered != "cached boom" {
		t.Fatalf("Cached recovered = %#v, want cached boom", recovered)
	}
	if got := lintprogram.Cached(prog, panicKey{}, func() int { return 42 }); got != 42 {
		t.Fatalf("Cached retry after panic = %d, want 42", got)
	}

	sf := prog.GetSourceFile(fileA)
	if sf == nil {
		t.Fatalf("missing source file %s", fileA)
	}
	type universePanicKind struct{}
	recovered = nil
	func() {
		defer func() { recovered = recover() }()
		_, _ = lintprogram.CachedUniverseFile(prog, universePanicKind{}, sf.PathKey(), func(lintprogram.UniverseFileView) string {
			panic("universe boom")
		})
	}()
	if recovered != "universe boom" {
		t.Fatalf("CachedUniverseFile recovered = %#v, want universe boom", recovered)
	}
	got, ok := lintprogram.CachedUniverseFile(prog, universePanicKind{}, sf.PathKey(), func(view lintprogram.UniverseFileView) string {
		return view.File.FileName().AsString()
	})
	if !ok || got != fileA {
		t.Fatalf("CachedUniverseFile retry after panic = (%q, %v), want (%q, true)", got, ok, fileA)
	}
}

func TestCachedByFSSharingAndIsolation(t *testing.T) {
	t.Parallel()

	const root = "/shared-fs-cache"
	sharedFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		root + "/packages/a/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":true},"files":["a.ts"]}`,
		root + "/packages/a/a.ts":          "export const a = 1;\n",
		root + "/packages/b/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":false},"files":["b.ts"]}`,
		root + "/packages/b/b.ts":          "export const b = 2;\n",
		root + "/shared.txt":               "shared-fs-v1",
	})
	otherFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		root + "/packages/c/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["c.ts"]}`,
		root + "/packages/c/c.ts":          "export const c = 3;\n",
		root + "/shared.txt":               "other-fs-v2",
	})

	rawA, err := hostfs.CreateProgramLenient(true, sharedFS, root+"/packages/a", "tsconfig.json", hostfs.CreateCompilerHost(root+"/packages/a", sharedFS))
	if err != nil {
		t.Fatalf("rawA: %v", err)
	}
	rawB, err := hostfs.CreateProgramLenient(true, sharedFS, root+"/packages/b", "tsconfig.json", hostfs.CreateCompilerHost(root+"/packages/b", sharedFS))
	if err != nil {
		t.Fatalf("rawB: %v", err)
	}
	rawOther, err := hostfs.CreateProgramLenient(true, otherFS, root+"/packages/c", "tsconfig.json", hostfs.CreateCompilerHost(root+"/packages/c", otherFS))
	if err != nil {
		t.Fatalf("rawOther: %v", err)
	}

	gen := new(byte)
	programs := lintprogram.NewOwnedFromProjectPlan([]*compiler.Program{rawA, rawB, rawOther}, gen)
	progA, progB, progOther := programs[0], programs[1], programs[2]

	// 1. CachedByFS shares across sibling programs with the same immutable VFS
	// and propagates ExternalReadTracker without leaking to a different VFS.
	type fsKey struct{}
	var fsBuilds atomic.Int32
	readShared := func(p *lintprogram.Program) string {
		return lintprogram.CachedByFS(p, fsKey{}, func() string {
			fsBuilds.Add(1)
			text, _ := p.FS().ReadFile(tspath.RootedFilePathFromAbsolute(root + "/shared.txt"))
			return text
		})
	}

	var trackerA, trackerB, trackerOther lintprogram.ExternalReadTracker
	if got := readShared(progA.WithExternalReadTracker(&trackerA)); got != "shared-fs-v1" || !trackerA.ObservedExternalFS() {
		t.Fatalf("progA CachedByFS = %q ext=%v", got, trackerA.ObservedExternalFS())
	}
	if got := readShared(progB.WithExternalReadTracker(&trackerB)); got != "shared-fs-v1" || !trackerB.ObservedExternalFS() || trackerB.ObservedProgram() {
		t.Fatalf("progB CachedByFS = %q ext=%v prog=%v", got, trackerB.ObservedExternalFS(), trackerB.ObservedProgram())
	}
	if got := fsBuilds.Load(); got != 1 {
		t.Fatalf("fsBuilds across sibling programs sharing one VFS = %d, want 1", got)
	}
	if got := readShared(progOther.WithExternalReadTracker(&trackerOther)); got != "other-fs-v2" || !trackerOther.ObservedExternalFS() {
		t.Fatalf("progOther CachedByFS = %q ext=%v, want other-fs-v2", got, trackerOther.ObservedExternalFS())
	}
	if got := fsBuilds.Load(); got != 2 {
		t.Fatalf("fsBuilds after distinct VFS program = %d, want 2", got)
	}

	// 2. Cached and CachedByUniverse MUST stay strictly isolated between
	// sibling programs with different compiler options.
	type optionsKey struct{}
	if gotA := lintprogram.Cached(progA, optionsKey{}, func() core.Tristate { return progA.Options().Strict }); gotA != core.TSTrue {
		t.Fatalf("progA Cached Strict = %v, want TSTrue", gotA)
	}
	if gotB := lintprogram.Cached(progB, optionsKey{}, func() core.Tristate { return progB.Options().Strict }); gotB != core.TSFalse {
		t.Fatalf("progB Cached Strict = %v, want TSFalse (leaked from progA)", gotB)
	}
	type universeOptKey struct{}
	if gotA := lintprogram.CachedByUniverse(progA, universeOptKey{}, func() core.Tristate { return progA.Options().Strict }); gotA != core.TSTrue {
		t.Fatalf("progA CachedByUniverse Strict = %v, want TSTrue", gotA)
	}
	if gotB := lintprogram.CachedByUniverse(progB, universeOptKey{}, func() core.Tristate { return progB.Options().Strict }); gotB != core.TSFalse {
		t.Fatalf("progB CachedByUniverse Strict = %v, want TSFalse (leaked from progA)", gotB)
	}

	// 3. Separate NewOwnedFromCompilers calls do not share CachedByFS across batches.
	separate := lintprogram.NewOwnedFromCompilers([]*compiler.Program{rawA, rawB})
	if got := readShared(separate[0]); got != "shared-fs-v1" {
		t.Fatalf("separate[0] CachedByFS = %q", got)
	}
	if got := fsBuilds.Load(); got != 3 {
		t.Fatalf("separate NewOwnedFromCompilers shared fsCache unexpectedly: builds=%d, want 3", got)
	}
	if got := readShared(separate[1]); got != "shared-fs-v1" {
		t.Fatalf("separate[1] CachedByFS = %q", got)
	}
	if got := fsBuilds.Load(); got != 3 {
		t.Fatalf("separate sibling pair did not share fsCache: builds=%d, want 3", got)
	}

	// 4. WithSharedFSCache explicitly shares CachedByFS across independently
	// constructed facades while keeping Cached and CachedByUniverse isolated
	// and preserving ExternalReadTracker regardless of wrapping order.
	explicitCache := lintprogram.NewSharedFSCache()
	var explicitBuilds atomic.Int32
	type explicitKey struct{}
	var t1, t2 lintprogram.ExternalReadTracker
	indA := lintprogram.NewOwnedFromCompilers([]*compiler.Program{rawA})[0].
		WithSharedFSCache(explicitCache).
		WithExternalReadTracker(&t1)
	indB := lintprogram.NewOwnedFromCompilers([]*compiler.Program{rawB})[0].
		WithExternalReadTracker(&t2).
		WithSharedFSCache(explicitCache)

	if got := lintprogram.CachedByFS(indA, explicitKey{}, func() string {
		explicitBuilds.Add(1)
		text, _ := indA.FS().ReadFile(tspath.RootedFilePathFromAbsolute(root + "/shared.txt"))
		return text
	}); got != "shared-fs-v1" || !t1.ObservedExternalFS() {
		t.Fatalf("indA WithSharedFSCache = %q ext=%v", got, t1.ObservedExternalFS())
	}
	if got := lintprogram.CachedByFS(indB, explicitKey{}, func() string {
		explicitBuilds.Add(1)
		return "rebuilt"
	}); got != "shared-fs-v1" || !t2.ObservedExternalFS() {
		t.Fatalf("indB WithSharedFSCache = %q ext=%v", got, t2.ObservedExternalFS())
	}
	if explicitBuilds.Load() != 1 {
		t.Fatalf("explicitBuilds = %d, want 1", explicitBuilds.Load())
	}
	if gotA := lintprogram.CachedByUniverse(indA, universeOptKey{}, func() core.Tristate { return indA.Options().Strict }); gotA != core.TSTrue {
		t.Fatalf("indA CachedByUniverse Strict = %v, want TSTrue", gotA)
	}
	if gotB := lintprogram.CachedByUniverse(indB, universeOptKey{}, func() core.Tristate { return indB.Options().Strict }); gotB != core.TSFalse {
		t.Fatalf("indB CachedByUniverse Strict = %v, want TSFalse", gotB)
	}
	if (*lintprogram.Program)(nil).WithSharedFSCache(explicitCache) != nil {
		t.Fatal("nil Program.WithSharedFSCache returned non-nil")
	}
	if indA.WithSharedFSCache(nil) != indA {
		t.Fatal("WithSharedFSCache(nil) did not return receiver")
	}

	// 4b. NewOwnedFromProjectPlanWithSharedFSCache routes single and multi-Program
	// facades directly through the supplied SharedFSCache without a second copy.
	directCache := lintprogram.NewSharedFSCache()
	var directBuilds atomic.Int32
	type directKey struct{}
	singleDirect := lintprogram.NewOwnedFromProjectPlanWithSharedFSCache([]*compiler.Program{rawA}, gen, directCache)[0]
	var dt1, dt2 lintprogram.ExternalReadTracker
	trackedSingle := singleDirect.WithExternalReadTracker(&dt1)
	if got := lintprogram.CachedByFS(trackedSingle, directKey{}, func() string {
		directBuilds.Add(1)
		text, _ := trackedSingle.FS().ReadFile(tspath.RootedFilePathFromAbsolute(root + "/shared.txt"))
		return text
	}); got != "shared-fs-v1" || !dt1.ObservedExternalFS() {
		t.Fatalf("singleDirect CachedByFS = %q ext=%v", got, dt1.ObservedExternalFS())
	}
	pairDirect := lintprogram.NewOwnedFromProjectPlanWithSharedFSCache([]*compiler.Program{rawA, rawB}, gen, directCache)
	var dtB lintprogram.ExternalReadTracker
	for i, tc := range []struct {
		prog    *lintprogram.Program
		tracker *lintprogram.ExternalReadTracker
	}{
		{pairDirect[0], &dt2},
		{pairDirect[1], &dtB},
	} {
		if got := lintprogram.CachedByFS(tc.prog.WithExternalReadTracker(tc.tracker), directKey{}, func() string {
			directBuilds.Add(1)
			return "rebuilt"
		}); got != "shared-fs-v1" || !tc.tracker.ObservedExternalFS() {
			t.Fatalf("pairDirect[%d] CachedByFS = %q ext=%v", i, got, tc.tracker.ObservedExternalFS())
		}
	}
	if directBuilds.Load() != 1 {
		t.Fatalf("directBuilds = %d, want 1", directBuilds.Load())
	}

	// 5. Non-comparable vfs.FS implementations must never panic in NewOwnedFromCompilers.
	ncFS := nonComparableFS{FS: sharedFS, tags: []string{"a"}}
	rawNC1, err := hostfs.CreateProgramLenient(true, ncFS, root+"/packages/a", "tsconfig.json", hostfs.CreateCompilerHost(root+"/packages/a", ncFS))
	if err != nil {
		t.Fatalf("rawNC1: %v", err)
	}
	rawNC2, err := hostfs.CreateProgramLenient(true, ncFS, root+"/packages/b", "tsconfig.json", hostfs.CreateCompilerHost(root+"/packages/b", ncFS))
	if err != nil {
		t.Fatalf("rawNC2: %v", err)
	}
	ncProgs := lintprogram.NewOwnedFromCompilers([]*compiler.Program{rawNC1, rawNC2})
	if got := lintprogram.CachedByFS(ncProgs[0], fsKey{}, func() string { return "ok" }); got != "ok" {
		t.Fatalf("non-comparable FS CachedByFS = %q, want ok", got)
	}

	// 6. Shared fsCache releases cached payloads once all sibling facades are
	// unreachable even while the raw *compiler.Program instances remain alive.
	type gcPayload [128]byte
	type gcKey struct{}
	var cached weak.Pointer[gcPayload]
	func() {
		pair := lintprogram.NewOwnedFromCompilers([]*compiler.Program{rawA, rawB})
		p := lintprogram.CachedByFS(pair[0], gcKey{}, func() *gcPayload { return &gcPayload{} })
		if got := lintprogram.CachedByFS(pair[1], gcKey{}, func() *gcPayload { return &gcPayload{} }); got != p {
			t.Fatal("sibling pair did not share gcPayload")
		}
		cached = weak.Make(p)
	}()
	waitForProgramCacheCollection(t, func() bool { return cached.Value() == nil })
	runtime.KeepAlive(rawA)
	runtime.KeepAlive(rawB)
}

func TestEstimatedCheckerMemoryBytesMemoization(t *testing.T) {
	t.Parallel()

	const root = "/estimated-checker-memory-memoization"
	files := make(map[string]string, 16)
	names := make([]string, 0, 16)
	for i := range 16 {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, p)
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)

	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		lintprogram.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	perFirst, countFirst := lintprogram.EstimatedCheckerMemoryBytes(prog)
	perSecond, countSecond := lintprogram.EstimatedCheckerMemoryBytes(prog)
	if perFirst == 0 || perFirst != perSecond || countFirst != countSecond || countFirst != 4 {
		t.Fatalf("EstimatedCheckerMemoryBytes = (%d,%d) vs (%d,%d), want identical non-zero with 4 checkers", perFirst, countFirst, perSecond, countSecond)
	}
	if lintprogram.HasInitializedReclaimableCheckersForTest(t, raw) {
		t.Fatal("EstimatedCheckerMemoryBytes unexpectedly initialized reclaimable checker pool")
	}
}
