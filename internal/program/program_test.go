package program_test

import (
	"context"
	"fmt"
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
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
		{"up-to-one-grain", false, 16, 8000, nil, 1},
		{"two-checkers", false, 17, 500, nil, 2},
		{"two-checkers-upper", false, 32, 500, nil, 2},
		{"three-checkers", false, 33, 500, nil, 3},
		{"three-checkers-upper", false, 48, 500, nil, 3},
		{"four-checkers", false, 49, 1200, nil, 4},
		{"large-graph-single-grain", false, 64, 25000, nil, 1},
		{"large-graph-two-checkers", false, 65, 25000, nil, 2},
		{"large-graph-capped-at-two", false, 400, 100000, nil, 2},
	}
	for _, tc := range cases {
		if got := lintprogram.PlannedCheckerCount(tc.singleThreaded, tc.targets, tc.files, tc.opts); got != tc.want {
			t.Errorf("%s: PlannedCheckerCount = %d, want %d", tc.name, got, tc.want)
		}
	}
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
		opts := &core.CompilerOptions{
			Module:      core.ModuleKindESNext,
			Declaration: core.TSTrue,
			NoLib:       core.TSTrue,
		}
		if isolatedDecls {
			opts.IsolatedDeclarations = core.TSTrue
		}
		cfg := testParsedCommandLine(opts, names, host)
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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
	raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, rootNames, host)
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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

			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, factory)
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
	raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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

	// Next lease MUST receive a fresh non-canceled checker and not panic on diagnostics.
	c2, done2 := prog.TypeCheckerForFileExclusive(t.Context(), sf)
	defer done2()
	if c2 == c1 {
		t.Fatal("expected reclaimableCheckerPool to replace canceled checker on release")
	}
	if c2.WasCanceled() {
		t.Fatal("replacement checker unexpectedly marked WasCanceled")
	}
	_ = c2.GetSuggestionDiagnostics(t.Context(), sf)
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

	parseCache := hostfs.NewParseCache()
	buildWithTarget := func(subpathTarget string) *lintprogram.Program {
		ov := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
			pkgPath:      fmt.Sprintf(`{"name":"remap-test","imports":{"#value":%q}}`, subpathTarget),
			tsconfigPath: `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","strict":true},"files":["./str.ts","./num.ts","./app.ts"]}`,
			appPath:      "import { v } from '#value';\nexport const s: string = v;\n",
			strPath:      "export const v = 'ok';\n",
			numPath:      "export const v = 42;\n",
		})
		host := hostfs.WithCompilerCaches(hostfs.CreateCompilerHost(dir, ov), parseCache, parseCache.OverlaySources(ov))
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

func makeElasticTestProgram(t *testing.T, root string, fileCount int, options *core.CompilerOptions) (*lintprogram.Program, []*ast.SourceFile) {
	t.Helper()
	if options == nil {
		options = &core.CompilerOptions{NoLib: core.TSTrue, Strict: core.TSTrue, NoEmit: core.TSTrue}
	}
	overlay := make(map[string]string, fileCount)
	roots := make([]tspath.RootedFilePath, 0, fileCount)
	names := make([]string, 0, fileCount)
	// Non-trivial body so each file exceeds syntax-weight spawn thresholds cleanly.
	var body strings.Builder
	for line := range 20 {
		fmt.Fprintf(&body, "export function fn_%d(a: number, b: number): number { return a + b + %d; }\n", line, line)
	}
	fileText := body.String()
	for i := range fileCount {
		name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
		overlay[name] = fileText
		roots = append(roots, tspath.RootedFilePathFromAbsolute(name))
		names = append(names, name)
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(root, fs)
	cfg := tsoptions.NewParsedCommandLine(
		options,
		roots,
		nil,
		hostfs.HostCurrentDirectory(host),
		host.FS().CaseSensitivity(),
	)
	raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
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
	files := make([]*ast.SourceFile, 0, len(names))
	for _, name := range names {
		sf := prog.GetSourceFile(name)
		if sf == nil {
			t.Fatalf("missing source file %q", name)
		}
		files = append(files, sf)
	}
	return prog, files
}

func TestReclaimableCheckerPoolElasticNativeLint(t *testing.T) {
	t.Run("scales-on-demand-and-drops-helpers", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-scale-on-demand", 64, nil)

		var (
			startedCount     atomic.Int32
			rampUpCount      atomic.Int32
			primaryDoneCount atomic.Int32
			progressCalls    atomic.Int32
			lastProgress     atomic.Int64
			wantedCalls      atomic.Int32
			lastWanted       atomic.Int32
			orderMu          sync.Mutex
			events           []string
			claimsGranted    atomic.Int32
			claimsReleased   atomic.Int32
			allowHelpers     atomic.Bool
			lintedCounts     = make([]atomic.Int32, len(files))
			checkerMu        sync.Mutex
			seenCheckers     = make(map[*checker.Checker]struct{})
			weakCheckers     []weak.Pointer[checker.Checker]
		)
		recordEvent := func(name string) {
			orderMu.Lock()
			events = append(events, name)
			orderMu.Unlock()
		}

		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 4,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					if !allowHelpers.Load() {
						return lintprogram.ElasticHelperClaim{}, false
					}
					if claimsGranted.Add(1) > 3 {
						claimsGranted.Add(-1)
						return lintprogram.ElasticHelperClaim{}, false
					}
					return lintprogram.ElasticHelperClaim{
						Release: func() {
							claimsReleased.Add(1)
						},
					}, true
				},
				OnStarted: func() {
					startedCount.Add(1)
					recordEvent("started")
				},
				OnRampUpDone: func() {
					rampUpCount.Add(1)
					recordEvent("ramp-up")
				},
				OnPrimaryDone: func() {
					primaryDoneCount.Add(1)
					recordEvent("primary-done")
				},
				OnWorkProgress: func(rem int64) {
					progressCalls.Add(1)
					lastProgress.Store(rem)
				},
				OnWantedShards: func(wanted int) {
					wantedCalls.Add(1)
					lastWanted.Store(int32(wanted))
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, chk *checker.Checker) {
					if chk == nil {
						t.Errorf("file %d received nil checker", idx)
						return
					}
					lintedCounts[idx].Add(1)
					// Unlock helper expansion after the primary finishes file 0 so
					// mid-run dynamic scale-up is exercised.
					if allowHelpers.CompareAndSwap(false, true) {
						time.Sleep(2 * time.Millisecond)
					}
					checkerMu.Lock()
					if _, dup := seenCheckers[chk]; !dup {
						seenCheckers[chk] = struct{}{}
						weakCheckers = append(weakCheckers, weak.Make(chk))
					}
					checkerMu.Unlock()
				}
			},
		)
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false, want true")
		}
		if startedCount.Load() != 1 || rampUpCount.Load() != 1 || primaryDoneCount.Load() != 1 {
			t.Fatalf("lifecycle callbacks = (%d, %d, %d), want (1, 1, 1)",
				startedCount.Load(), rampUpCount.Load(), primaryDoneCount.Load())
		}
		if !slices.Equal(events, []string{"started", "ramp-up", "primary-done"}) {
			t.Fatalf("callback order = %v, want [started ramp-up primary-done]", events)
		}
		if progressCalls.Load() < 2 || lastProgress.Load() != 0 {
			t.Fatalf("OnWorkProgress calls=%d last=%d, want >=2 and final 0", progressCalls.Load(), lastProgress.Load())
		}
		if wantedCalls.Load() == 0 || lastWanted.Load() > 1 {
			t.Fatalf("OnWantedShards calls=%d last=%d, want >=1 and drained <=1", wantedCalls.Load(), lastWanted.Load())
		}
		if claimsGranted.Load() == 0 {
			t.Fatal("expected mid-run dynamic scale-up to claim at least one helper checker")
		}
		if claimsGranted.Load() != claimsReleased.Load() {
			t.Fatalf("claimsGranted=%d != claimsReleased=%d", claimsGranted.Load(), claimsReleased.Load())
		}
		for i := range lintedCounts {
			if got := lintedCounts[i].Load(); got != 1 {
				t.Fatalf("file %d linted %d times, want 1", i, got)
			}
		}
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount after elastic run = %d, want 1", got)
		}
		seenCheckers = nil
		deadline := time.Now().Add(5 * time.Second)
		for {
			live := 0
			for _, wp := range weakCheckers {
				if wp.Value() != nil {
					live++
				}
			}
			if live == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected 1 live primary checker after elastic run, got %d of %d", live, len(weakCheckers))
			}
			runtime.GC()
			runtime.Gosched()
		}
		runtime.KeepAlive(prog)
	})

	t.Run("warm-stealing-balances-tail-without-extra-checkers", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-warm-steal", 48, nil)

		workerBlocked := make(chan struct{})
		releaseBlocked := make(chan struct{})
		var (
			claims         atomic.Int32
			released       atomic.Int32
			otherFiles     atomic.Int32
			claimedBlocker atomic.Bool
			linted         = make([]atomic.Int32, len(files))
		)

		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 2,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					if claims.Add(1) > 1 {
						claims.Add(-1)
						return lintprogram.ElasticHelperClaim{}, false
					}
					return lintprogram.ElasticHelperClaim{
						Release: func() { released.Add(1) },
					}, true
				},
			},
			func() func(int, *checker.Checker) {
				isBlocker := false
				first := true
				return func(idx int, chk *checker.Checker) {
					if chk == nil {
						t.Errorf("nil checker on file %d", idx)
					}
					linted[idx].Add(1)
					if first {
						first = false
						if claimedBlocker.CompareAndSwap(false, true) {
							isBlocker = true
							close(workerBlocked)
							<-releaseBlocked
							return
						}
					}
					if !isBlocker && otherFiles.Add(1) == int32(len(files)-1) {
						close(releaseBlocked)
					}
				}
			},
		)
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		<-workerBlocked
		if got := otherFiles.Load(); got != int32(len(files)-1) {
			t.Fatalf("peer linted %d files, want %d (stealing down to the last unstarted file)", got, len(files)-1)
		}
		if claims.Load() != 1 || released.Load() != 1 {
			t.Fatalf("claims=%d released=%d, want 1 and 1", claims.Load(), released.Load())
		}
		for i := range linted {
			if got := linted[i].Load(); got != 1 {
				t.Fatalf("file %d linted %d times, want 1", i, got)
			}
		}
	})

	t.Run("skips-when-view-initialized-by-type-check", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-after-typecheck", 64, nil)
		_ = prog.NoEmitDiagnostics(t.Context())
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount after NoEmitDiagnostics = %d, want 4", got)
		}

		called := false
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					called = true
					return lintprogram.ElasticHelperClaim{}, true
				},
				OnStarted:     func() { called = true },
				OnRampUpDone:  func() { called = true },
				OnPrimaryDone: func() { called = true },
			},
			func() func(int, *checker.Checker) {
				called = true
				return func(int, *checker.Checker) {}
			},
		)
		if handled || called {
			t.Fatalf("handled=%v called=%v after NoEmitDiagnostics, want false/false", handled, called)
		}
	})

	t.Run("skips-when-explicit-checkers-option-set", func(t *testing.T) {
		explicit := 3
		prog, files := makeElasticTestProgram(t, "/elastic-explicit-checkers", 64, &core.CompilerOptions{
			NoLib:    core.TSTrue,
			Checkers: &explicit,
		})
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} },
		)
		if handled {
			t.Fatal("expected handled=false when compilerOptions.Checkers is explicitly set")
		}
	})

	t.Run("concurrent-get-checker-during-elastic-lint-no-deadlock", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-concurrent-get", 48, nil)
		primaryReady := make(chan struct{})
		helperHold := make(chan struct{})
		releaseHelper := make(chan struct{})
		var (
			primaryChk atomic.Pointer[checker.Checker]
			helperOnce sync.Once
			gotChecker = make(chan *checker.Checker, 1)
		)

		var doneWG sync.WaitGroup
		doneWG.Add(1)
		go func() {
			defer doneWG.Done()
			<-helperHold
			// Must succeed once primary unlocks primarySlot BEFORE wg.Wait(),
			// even while the helper goroutine is still blocked on releaseHelper.
			chk, release := prog.TypeCheckerForFileExclusive(t.Context(), files[0])
			gotChecker <- chk
			release()
			close(releaseHelper)
		}()

		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 2,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, chk *checker.Checker) {
					if idx == 0 {
						primaryChk.Store(chk)
						close(primaryReady)
						<-helperHold
						return
					}
					if idx >= len(files)/2 {
						<-primaryReady
						if chk != primaryChk.Load() {
							helperOnce.Do(func() {
								close(helperHold)
								<-releaseHelper
							})
						}
					}
				}
			},
		)
		doneWG.Wait()
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if chk := <-gotChecker; chk == nil {
			t.Fatal("concurrent TypeCheckerForFileExclusive returned nil checker")
		}
	})

	t.Run("panic-joins-helpers-and-releases-claims", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-panic-unwind", 64, nil)
		var (
			claims        atomic.Int32
			released      atomic.Int32
			activeWorkers atomic.Int32
			primaryDone   atomic.Int32
			panickedOnce  atomic.Bool
		)

		var caught any
		func() {
			defer func() { caught = recover() }()
			prog.RunElasticNativeLint(
				t.Context(),
				files,
				lintprogram.ElasticNativeLintOptions{
					MaxCheckers: 4,
					TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
						claims.Add(1)
						return lintprogram.ElasticHelperClaim{Release: func() { released.Add(1) }}, true
					},
					OnPrimaryDone: func() { primaryDone.Add(1) },
				},
				func() func(int, *checker.Checker) {
					activeWorkers.Add(1)
					return func(idx int, _ *checker.Checker) {
						defer activeWorkers.Add(-1)
						activeWorkers.Add(1)
						if panickedOnce.CompareAndSwap(false, true) {
							panic("boom-elastic-worker")
						}
					}
				},
			)
		}()
		if caught != "boom-elastic-worker" {
			t.Fatalf("caught panic = %v, want boom-elastic-worker", caught)
		}
		if primaryDone.Load() != 1 {
			t.Fatalf("OnPrimaryDone = %d, want 1", primaryDone.Load())
		}
		if claims.Load() != released.Load() {
			t.Fatalf("claims=%d != released=%d after worker panic", claims.Load(), released.Load())
		}
		// Pool must remain usable with a live non-nil checker after panic unwind.
		chk, release := prog.TypeCheckerForFileExclusive(t.Context(), files[0])
		defer release()
		if chk == nil {
			t.Fatal("TypeCheckerForFileExclusive returned nil checker after elastic panic")
		}
	})

	t.Run("try-claim-panic-leaves-pool-valid", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-try-claim-panic", 64, nil)
		var (
			calls    atomic.Int32
			released atomic.Int32
		)
		var caught any
		func() {
			defer func() { caught = recover() }()
			prog.RunElasticNativeLint(
				t.Context(),
				files,
				lintprogram.ElasticNativeLintOptions{
					MaxCheckers: 4,
					TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
						if calls.Add(1) == 2 {
							panic("boom-try-claim")
						}
						return lintprogram.ElasticHelperClaim{Release: func() { released.Add(1) }}, true
					},
				},
				func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} },
			)
		}()
		if caught != "boom-try-claim" {
			t.Fatalf("caught panic = %v, want boom-try-claim", caught)
		}
		if released.Load() != 1 {
			t.Fatalf("released = %d, want 1 for helper claimed before TryClaim panic", released.Load())
		}
		// Primary slot was lazily initialized by slot.unlock on panic unwind.
		chk, release := prog.TypeCheckerForFileExclusive(t.Context(), files[0])
		defer release()
		if chk == nil {
			t.Fatal("TypeCheckerForFileExclusive returned nil checker after TryClaim panic")
		}
	})

	t.Run("release-panic-still-joins-and-propagates", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-release-panic", 48, nil)
		var claims atomic.Int32
		var caught any
		func() {
			defer func() { caught = recover() }()
			prog.RunElasticNativeLint(
				t.Context(),
				files,
				lintprogram.ElasticNativeLintOptions{
					MaxCheckers: 2,
					TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
						if claims.Add(1) > 1 {
							claims.Add(-1)
							return lintprogram.ElasticHelperClaim{}, false
						}
						return lintprogram.ElasticHelperClaim{
							Release: func() { panic("boom-helper-release") },
						}, true
					},
				},
				func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} },
			)
		}()
		if caught != "boom-helper-release" {
			t.Fatalf("caught panic = %v, want boom-helper-release", caught)
		}
	})

	t.Run("on-primary-done-panic-still-joins-helpers", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-primary-done-panic", 48, nil)
		primaryReady := make(chan struct{})
		helperEntered := make(chan struct{})
		releaseHelper := make(chan struct{})
		var (
			primaryChk     atomic.Pointer[checker.Checker]
			helperOnce     sync.Once
			helperFinished atomic.Bool
		)
		var caught any
		func() {
			defer func() { caught = recover() }()
			prog.RunElasticNativeLint(
				t.Context(),
				files,
				lintprogram.ElasticNativeLintOptions{
					MaxCheckers: 2,
					TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
						return lintprogram.ElasticHelperClaim{
							Release: func() { helperFinished.Store(true) },
						}, true
					},
					OnPrimaryDone: func() {
						// Unblock helper asynchronously after panicking so this test
						// proves wg.Wait() still ran despite OnPrimaryDone panicking.
						go func() {
							time.Sleep(10 * time.Millisecond)
							close(releaseHelper)
						}()
						panic("boom-on-primary-done")
					},
				},
				func() func(int, *checker.Checker) {
					return func(idx int, chk *checker.Checker) {
						if idx == 0 {
							primaryChk.Store(chk)
							close(primaryReady)
							<-helperEntered
							return
						}
						if idx >= len(files)/2 {
							<-primaryReady
							if chk != primaryChk.Load() {
								helperOnce.Do(func() {
									close(helperEntered)
									<-releaseHelper
								})
							}
						}
					}
				},
			)
		}()
		if caught != "boom-on-primary-done" {
			t.Fatalf("caught panic = %v, want boom-on-primary-done", caught)
		}
		if !helperFinished.Load() {
			t.Fatal("RunElasticNativeLint unwound before helper finished after OnPrimaryDone panic")
		}
	})

	t.Run("nil-file-entry-safe", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-nil-entry", 24, nil)
		withNil := append([]*ast.SourceFile{nil}, files...)
		var visited atomic.Int32
		handled := prog.RunElasticNativeLint(
			t.Context(),
			withNil,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 2,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(int, *checker.Checker) { visited.Add(1) }
			},
		)
		if !handled {
			t.Fatal("expected handled=true")
		}
		if got := int(visited.Load()); got != len(withNil) {
			t.Fatalf("visited = %d, want %d", got, len(withNil))
		}
	})

	t.Run("cooperative-yield-adopts-orphaned-range-zero-drops", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-cooperative-yield", 96, nil)

		var (
			granted      atomic.Int32
			released     atomic.Int32
			yielded      atomic.Int32
			blockRescale atomic.Bool
			linted       = make([]atomic.Int32, len(files))
			checkerMu    sync.Mutex
			seen         = make(map[*checker.Checker]struct{})
			weakCheckers []weak.Pointer[checker.Checker]
		)

		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 4,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					if blockRescale.Load() {
						return lintprogram.ElasticHelperClaim{}, false
					}
					if granted.Add(1) > 3 {
						granted.Add(-1)
						return lintprogram.ElasticHelperClaim{}, false
					}
					var retired atomic.Bool
					var helperFileCount atomic.Int32
					release := func() {
						if retired.CompareAndSwap(false, true) {
							released.Add(1)
						}
					}
					tryYield := func() bool {
						if helperFileCount.Add(1) >= 2 && retired.CompareAndSwap(false, true) {
							blockRescale.Store(true)
							yielded.Add(1)
							released.Add(1)
							return true
						}
						return false
					}
					return lintprogram.ElasticHelperClaim{
						Release:  release,
						TryYield: tryYield,
					}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, chk *checker.Checker) {
					linted[idx].Add(1)
					checkerMu.Lock()
					if _, dup := seen[chk]; !dup {
						seen[chk] = struct{}{}
						weakCheckers = append(weakCheckers, weak.Make(chk))
					}
					checkerMu.Unlock()
					time.Sleep(200 * time.Microsecond)
				}
			},
		)
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if granted.Load() == 0 || yielded.Load() == 0 {
			t.Fatalf("expected cooperative helper yield, got granted=%d yielded=%d", granted.Load(), yielded.Load())
		}
		if granted.Load() != released.Load() {
			t.Fatalf("granted=%d != released=%d", granted.Load(), released.Load())
		}
		for i := range linted {
			if got := linted[i].Load(); got != 1 {
				t.Fatalf("file %d linted %d times after cooperative yield, want 1", i, got)
			}
		}
		seen = nil
		deadline := time.Now().Add(5 * time.Second)
		for {
			live := 0
			for _, wp := range weakCheckers {
				if wp.Value() != nil {
					live++
				}
			}
			if live == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected 1 live primary checker after cooperative yield, got %d of %d", live, len(weakCheckers))
			}
			runtime.GC()
			runtime.Gosched()
		}
		runtime.KeepAlive(prog)
	})

	t.Run("pre-new-checker-yield-skips-construction-and-preserves-files", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-pre-new-checker-yield", 64, nil)
		allYielded := make(chan struct{})
		markAllYielded := sync.OnceFunc(func() { close(allYielded) })
		var (
			granted   atomic.Int32
			released  atomic.Int32
			yielded   atomic.Int32
			linted    = make([]atomic.Int32, len(files))
			checkerMu sync.Mutex
			seen      = make(map[*checker.Checker]struct{})
		)
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 4,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					if granted.Add(1) > 2 {
						granted.Add(-1)
						return lintprogram.ElasticHelperClaim{}, false
					}
					var retired atomic.Bool
					release := func() {
						if retired.CompareAndSwap(false, true) {
							released.Add(1)
						}
					}
					tryYield := func() bool {
						if retired.CompareAndSwap(false, true) {
							if yielded.Add(1) == 2 {
								markAllYielded()
							}
							released.Add(1)
							return true
						}
						return false
					}
					return lintprogram.ElasticHelperClaim{
						Release:  release,
						TryYield: tryYield,
					}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, chk *checker.Checker) {
					if idx == 0 {
						// Wait for the 2 t=0 helpers to hit pre-NewChecker TryYield
						// so primary cannot finish all 64 empty files and set
						// primaryDone before the helper goroutines are scheduled.
						<-allYielded
					}
					linted[idx].Add(1)
					checkerMu.Lock()
					seen[chk] = struct{}{}
					checkerMu.Unlock()
				}
			},
		)
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if granted.Load() == 0 || yielded.Load() != granted.Load() || released.Load() != granted.Load() {
			t.Fatalf("expected all helpers to yield before constructing checkers: granted=%d yielded=%d released=%d",
				granted.Load(), yielded.Load(), released.Load())
		}
		if len(seen) != 1 {
			t.Fatalf("expected only primary checker to lint after pre-NewChecker yields, saw %d checkers", len(seen))
		}
		for i := range linted {
			if got := linted[i].Load(); got != 1 {
				t.Fatalf("file %d linted %d times after pre-NewChecker yield, want 1", i, got)
			}
		}
	})

	t.Run("adaptive-burst-scales-when-payoff-high-and-caps-when-cold-expensive", func(t *testing.T) {
		baseTime := time.Unix(1_700_000_000, 0)

		// High-payoff virtual clock: cold startup = 1ms, each steady file = 10ms
		// (so remaining half >> 4x cold startup cost once 4 steady files complete).
		var highClockCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := highClockCalls.Add(1)
			if call == 1 {
				return baseTime
			}
			if call == 2 {
				return baseTime.Add(1 * time.Millisecond)
			}
			return baseTime.Add(1*time.Millisecond + time.Duration(call-2)*10*time.Millisecond)
		})

		progHigh, filesHigh := makeElasticTestProgram(t, "/elastic-burst-high-payoff", 1200, nil)
		burstGate := make(chan struct{})
		openBurstGate := sync.OnceFunc(func() { close(burstGate) })
		var (
			burstClaimsHigh atomic.Int32
			totalClaimsHigh atomic.Int32
			releasedHigh    atomic.Int32
			lintedHigh      = make([]atomic.Int32, len(filesHigh))
		)
		handled := progHigh.RunElasticNativeLint(
			t.Context(),
			filesHigh,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers:      4,
				AdaptiveBurstCap: 8,
				TryClaim: func(burst bool) (lintprogram.ElasticHelperClaim, bool) {
					if totalClaimsHigh.Add(1) > 7 {
						totalClaimsHigh.Add(-1)
						return lintprogram.ElasticHelperClaim{}, false
					}
					if burst {
						burstClaimsHigh.Add(1)
						openBurstGate()
					}
					return lintprogram.ElasticHelperClaim{
						Release: func() { releasedHigh.Add(1) },
					}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, _ *checker.Checker) {
					// Hold initial helper slices until primary completes its 4 steady
					// calibration files and triggers burst (or reaches the end of its
					// 300-file slice as a deadlock-free fallback).
					if idx >= 300 {
						<-burstGate
					}
					lintedHigh[idx].Add(1)
					if idx == 299 {
						openBurstGate()
					}
				}
			},
		)
		if !handled {
			t.Fatal("high-payoff RunElasticNativeLint returned handled=false")
		}
		if burstClaimsHigh.Load() == 0 {
			t.Fatalf("expected adaptive burst claims > 0 on high-payoff 1200-file light-dep Program, got 0 (total=%d)", totalClaimsHigh.Load())
		}
		if totalClaimsHigh.Load() != releasedHigh.Load() {
			t.Fatalf("totalClaims=%d != released=%d", totalClaimsHigh.Load(), releasedHigh.Load())
		}
		for i := range lintedHigh {
			if got := lintedHigh[i].Load(); got != 1 {
				t.Fatalf("high-payoff file %d linted %d times, want 1", i, got)
			}
		}

		// Expensive-cold virtual clock: cold startup = 10s, steady file = 1us
		// (remaining half << 4x cold startup cost => zero burst claims even while
		// full 290+ file ranges remain queued).
		var coldClockCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := coldClockCalls.Add(1)
			if call == 1 {
				return baseTime
			}
			if call == 2 {
				return baseTime.Add(10 * time.Second)
			}
			return baseTime.Add(10*time.Second + time.Duration(call-2)*time.Microsecond)
		})

		progCold, filesCold := makeElasticTestProgram(t, "/elastic-burst-expensive-cold", 1200, nil)
		coldGate := make(chan struct{})
		openColdGate := sync.OnceFunc(func() { close(coldGate) })
		var (
			burstClaimsCold atomic.Int32
			lintedCold      = make([]atomic.Int32, len(filesCold))
		)
		handled = progCold.RunElasticNativeLint(
			t.Context(),
			filesCold,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers:      4,
				AdaptiveBurstCap: 8,
				TryClaim: func(burst bool) (lintprogram.ElasticHelperClaim, bool) {
					if burst {
						burstClaimsCold.Add(1)
					}
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, _ *checker.Checker) {
					if idx >= 300 {
						<-coldGate
					}
					lintedCold[idx].Add(1)
					if idx == 10 || idx == 299 {
						openColdGate()
					}
				}
			},
		)
		if !handled {
			t.Fatal("expensive-cold RunElasticNativeLint returned handled=false")
		}
		if got := burstClaimsCold.Load(); got != 0 {
			t.Fatalf("expected 0 burst claims when cold startup dominates, got %d", got)
		}
		for i := range lintedCold {
			if got := lintedCold[i].Load(); got != 1 {
				t.Fatalf("expensive-cold file %d linted %d times, want 1", i, got)
			}
		}
	})

	t.Run("post-yield-cooldown-prevents-immediate-helper-respawn-thrash", func(t *testing.T) {
		baseTime := time.Unix(1_700_000_000, 0)
		var clockNs atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			return baseTime.Add(time.Duration(clockNs.Load()))
		})

		prog, files := makeElasticTestProgram(t, "/elastic-post-yield-cooldown", 120, nil)
		helperYielded := make(chan struct{})
		markYielded := sync.OnceFunc(func() { close(helperYielded) })
		var (
			claims   atomic.Int32
			released atomic.Int32
			yielded  atomic.Int32
			linted   = make([]atomic.Int32, len(files))
		)
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 2,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					claims.Add(1)
					var retired atomic.Bool
					release := func() {
						if retired.CompareAndSwap(false, true) {
							released.Add(1)
						}
					}
					tryYield := func() bool {
						if retired.CompareAndSwap(false, true) {
							yielded.Add(1)
							released.Add(1)
							markYielded()
							return true
						}
						return false
					}
					return lintprogram.ElasticHelperClaim{
						Release:  release,
						TryYield: tryYield,
					}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, _ *checker.Checker) {
					if idx == 0 {
						<-helperYielded
					}
					linted[idx].Add(1)
					// Advance virtual clock by only 1ms per file (< 150ms post-yield cooldown):
					// after the initial helper yields, no second cold helper should
					// respawn during the remaining 120ms virtual duration.
					clockNs.Add(int64(time.Millisecond))
				}
			},
		)
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if claims.Load() != 1 || yielded.Load() != 1 || released.Load() != 1 {
			t.Fatalf("expected 1 claim / 1 yield / 1 release with post-yield cooldown, got claims=%d yielded=%d released=%d",
				claims.Load(), yielded.Load(), released.Load())
		}
		// Also verify fast-path reports OnWantedShards(1) and OnWorkProgress -> 0.
		progFast, filesFast := makeElasticTestProgram(t, "/elastic-fast-path-wanted", 8, nil)
		var fastWanted atomic.Int32
		var fastLastWork atomic.Int64
		fastLastWork.Store(-1)
		if !progFast.RunElasticNativeLint(
			t.Context(),
			filesFast,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 4,
				TryClaim:    func(bool) (lintprogram.ElasticHelperClaim, bool) { return lintprogram.ElasticHelperClaim{}, false },
				OnWantedShards: func(w int) {
					fastWanted.Store(int32(w))
				},
				OnWorkProgress: func(rem int64) {
					fastLastWork.Store(rem)
				},
			},
			func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} },
		) {
			t.Fatal("fast-path RunElasticNativeLint returned handled=false")
		}
		if fastWanted.Load() != 1 || fastLastWork.Load() != 0 {
			t.Fatalf("fast-path wanted=%d lastWork=%d, want 1 and 0", fastWanted.Load(), fastLastWork.Load())
		}

		// Verify exact burst payoff boundary (no off-by-one activeHelpers thrash):
		// with savedTimeNs = 4.5x coldStartNs (strictly in [4x, 5x)), the 5th checker
		// must commit on the VERY FIRST burst TryClaim without futile claim/release churn.
		var boundaryCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := boundaryCalls.Add(1)
			if call == 1 {
				return baseTime
			}
			if call == 2 {
				return baseTime.Add(10 * time.Millisecond) // coldStart = 10ms
			}
			// Each file's lint delta = 300us => remaining half (~145 files) = 43.5ms = 4.35x coldStart!
			// Passes 4.0x (5th checker) and strictly fails 5.0x (6th checker).
			return baseTime.Add(10*time.Millisecond + time.Duration(call-2)*300*time.Microsecond)
		})
		progBound, filesBound := makeElasticTestProgram(t, "/elastic-burst-boundary-exact", 1200, nil)
		boundGate := make(chan struct{})
		openBoundGate := sync.OnceFunc(func() { close(boundGate) })
		var (
			boundBurstTryClaims atomic.Int32
			boundTotalClaims    atomic.Int32
			boundLinted         = make([]atomic.Int32, len(filesBound))
		)
		if !progBound.RunElasticNativeLint(
			t.Context(),
			filesBound,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers:      4,
				AdaptiveBurstCap: 5,
				TryClaim: func(burst bool) (lintprogram.ElasticHelperClaim, bool) {
					boundTotalClaims.Add(1)
					if burst {
						boundBurstTryClaims.Add(1)
						openBoundGate()
					}
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, _ *checker.Checker) {
					if idx >= 300 {
						<-boundGate
					}
					boundLinted[idx].Add(1)
					if idx == 299 {
						openBoundGate()
					}
				}
			},
		) {
			t.Fatal("boundary RunElasticNativeLint returned handled=false")
		}
		if got := boundBurstTryClaims.Load(); got != 1 {
			t.Fatalf("burst TryClaim calls in [4x, 5x) payoff window = %d, want exactly 1 (no off-by-one thrash)", got)
		}
		for i := range boundLinted {
			if got := boundLinted[i].Load(); got != 1 {
				t.Fatalf("boundary file %d linted %d times, want 1", i, got)
			}
		}
	})

	t.Run("callback-panic-still-joins-helpers-no-deadlock", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			panicWork    bool
			panicWanted  bool
			expectedBoom string
		}{
			{name: "OnWorkProgress", panicWork: true, expectedBoom: "boom-progress"},
			{name: "OnWantedShards", panicWanted: true, expectedBoom: "boom-wanted"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				prog, files := makeElasticTestProgram(t, "/elastic-callback-panic-"+tc.name, 128, nil)
				helperActive := make(chan struct{})
				markHelperActive := sync.OnceFunc(func() { close(helperActive) })
				var (
					claims   atomic.Int32
					released atomic.Int32
					workCnt  atomic.Int32
					wantCnt  atomic.Int32
				)
				var recovered any
				func() {
					defer func() {
						recovered = recover()
					}()
					prog.RunElasticNativeLint(
						t.Context(),
						files,
						lintprogram.ElasticNativeLintOptions{
							MaxCheckers: 3,
							TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
								claims.Add(1)
								return lintprogram.ElasticHelperClaim{
									Release: func() { released.Add(1) },
								}, true
							},
							OnWorkProgress: func(int64) {
								// Panic after the initial totalWeight report while helpers are
								// active (never block inside the callback while holding progressMu).
								if tc.panicWork && workCnt.Add(1) == 2 {
									panic(tc.expectedBoom)
								}
							},
							OnWantedShards: func(int) {
								if tc.panicWanted && wantCnt.Add(1) == 2 {
									panic(tc.expectedBoom)
								}
							},
						},
						func() func(int, *checker.Checker) {
							return func(idx int, _ *checker.Checker) {
								if idx == 0 {
									// Wait outside progressMu until a helper is running so the
									// subsequent callback panic unwinds concurrently with helpers.
									<-helperActive
								} else if idx >= 32 {
									markHelperActive()
								}
								time.Sleep(100 * time.Microsecond)
							}
						},
					)
				}()
				if recovered != tc.expectedBoom {
					t.Fatalf("recovered panic = %v, want %q", recovered, tc.expectedBoom)
				}
				if claims.Load() == 0 {
					t.Fatal("expected at least one helper claim before callback panic")
				}
				if claims.Load() != released.Load() {
					t.Fatalf("claims=%d != released=%d after callback panic", claims.Load(), released.Load())
				}
			})
		}
	})

	t.Run("burst-scales-smoothly-with-partitioned-vs-shared-graph-weight", func(t *testing.T) {
		baseTime := time.Unix(1_700_000_000, 0)
		var clockCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := clockCalls.Add(1)
			if call == 1 {
				return baseTime
			}
			if call == 2 {
				return baseTime.Add(1 * time.Millisecond)
			}
			return baseTime.Add(1*time.Millisecond + time.Duration(call-2)*10*time.Millisecond)
		})

		// Build a 1200-target Program paired with heavy non-target declaration files
		// whose sharedWeight exceeds targetWeight/4: even under a high-payoff clock,
		// partitioned-work vs duplicated-graph bound must keep burstMax at baseMax (0 burst claims).
		const root = "/elastic-shared-heavy-burst-cap"
		const targetCount = 1200
		overlay := make(map[string]string, targetCount+40)
		roots := make([]tspath.RootedFilePath, 0, targetCount+40)
		targetNames := make([]string, 0, targetCount)
		var body strings.Builder
		for line := range 20 {
			fmt.Fprintf(&body, "export function fn_%d(a: number, b: number): number { return a + b + %d; }\n", line, line)
		}
		targetBody := body.String()
		for i := range targetCount {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%04d.ts", i))
			overlay[name] = targetBody
			roots = append(roots, tspath.RootedFilePathFromAbsolute(name))
			targetNames = append(targetNames, name)
		}
		// Add 40 heavy non-target .d.ts files so sharedWeight >> targetWeight/4.
		var declBody strings.Builder
		for line := range 400 {
			fmt.Fprintf(&declBody, "export declare function ext_%d(a: number, b: string): Promise<number>;\n", line)
		}
		declText := declBody.String()
		for i := range 40 {
			name := tspath.ResolvePath(root, fmt.Sprintf("dep_%02d.d.ts", i))
			overlay[name] = declText
			roots = append(roots, tspath.RootedFilePathFromAbsolute(name))
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := tsoptions.NewParsedCommandLine(
			&core.CompilerOptions{NoLib: core.TSTrue, Strict: core.TSTrue, NoEmit: core.TSTrue},
			roots,
			nil,
			hostfs.HostCurrentDirectory(host),
			host.FS().CaseSensitivity(),
		)
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			lintprogram.NewReclaimableCheckerPoolFactory(targetCount, targetNames),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		files := make([]*ast.SourceFile, 0, targetCount)
		for _, name := range targetNames {
			sf := prog.GetSourceFile(name)
			if sf == nil {
				t.Fatalf("missing source file %s", name)
			}
			files = append(files, sf)
		}
		var (
			burstClaims atomic.Int32
			linted      = make([]atomic.Int32, len(files))
		)
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers:      4,
				AdaptiveBurstCap: 8,
				TryClaim: func(burst bool) (lintprogram.ElasticHelperClaim, bool) {
					if burst {
						burstClaims.Add(1)
					}
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, _ *checker.Checker) {
					linted[idx].Add(1)
				}
			},
		)
		if !handled {
			t.Fatal("shared-heavy RunElasticNativeLint returned handled=false")
		}
		if got := burstClaims.Load(); got != 0 {
			t.Fatalf("expected 0 burst claims when non-target sharedWeight dominates targetWeight/4, got %d", got)
		}
		for i := range linted {
			if got := linted[i].Load(); got != 1 {
				t.Fatalf("shared-heavy file %d linted %d times, want 1", i, got)
			}
		}
	})

	t.Run("time-aware-progress-calibrates-upward-and-tiny-shared-heavy-pkg-stays-single-checker", func(t *testing.T) {
		// 1) Time-aware OnWorkProgress calibration: steady files costing 50ms each
		//    (far slower than the 10us/weight prior) must calibrate remaining work
		//    UPWARD after 4 steady files and still terminate at 0.
		baseTime := time.Unix(1_700_000_000, 0)
		var clockCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := clockCalls.Add(1)
			if call <= 2 {
				return baseTime.Add(time.Duration(call) * time.Millisecond)
			}
			// Each steady file takes 50ms (~180us/weight = 18x heavier than 10us/weight prior).
			return baseTime.Add(2*time.Millisecond + time.Duration(call-2)*50*time.Millisecond)
		})
		progCal, filesCal := makeElasticTestProgram(t, "/elastic-time-aware-cal", 32, nil)
		var (
			mu      sync.Mutex
			reports []int64
		)
		handled := progCal.RunElasticNativeLint(
			t.Context(),
			filesCal,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 2,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					return lintprogram.ElasticHelperClaim{}, false
				},
				OnWorkProgress: func(remUs int64) {
					mu.Lock()
					reports = append(reports, remUs)
					mu.Unlock()
				},
			},
			func() func(int, *checker.Checker) {
				return func(int, *checker.Checker) {}
			},
		)
		if !handled {
			t.Fatal("calibration RunElasticNativeLint returned handled=false")
		}
		if len(reports) < 3 || reports[len(reports)-1] != 0 {
			t.Fatalf("unexpected progress reports: %v", reports)
		}
		initial := reports[0]
		sawUpward := false
		for _, v := range reports[1 : len(reports)-1] {
			if v > initial {
				sawUpward = true
				break
			}
		}
		if !sawUpward {
			t.Fatalf("expected time-aware calibration to revise remainingWorkUs upward above prior %d, got %v", initial, reports)
		}

		// 2) Tiny fast package (26 files, totalWeight ~5400 > 2*minHalfWeight=2000)
		//    paired with heavy non-target .d.ts declarations must NOT spawn a cold
		//    2nd checker at t=0 (initialMinHalfWeight) nor post-calibration (payoff).
		//    Meanwhile, an identically sized but genuinely SLOW package (50ms/file)
		//    must still scale up once 4 steady files calibrate its real cost.
		const root = "/elastic-tiny-shared-heavy-pkg"
		const targetCount = 26
		overlay := make(map[string]string, targetCount+30)
		roots := make([]tspath.RootedFilePath, 0, targetCount+30)
		targetNames := make([]string, 0, targetCount)
		var smallBody strings.Builder
		for line := range 20 {
			fmt.Fprintf(&smallBody, "export const field_%d: number = %d;\n", line, line)
		}
		targetText := smallBody.String() // ~210 syntax weight/file => ~5460 total
		for i := range targetCount {
			name := tspath.ResolvePath(root, fmt.Sprintf("t_%02d.ts", i))
			overlay[name] = targetText
			roots = append(roots, tspath.RootedFilePathFromAbsolute(name))
			targetNames = append(targetNames, name)
		}
		var decl strings.Builder
		for line := range 400 {
			fmt.Fprintf(&decl, "export declare function lib_%d(x: number, y: string): Promise<boolean>;\n", line)
		}
		declText := decl.String()
		for i := range 30 {
			name := tspath.ResolvePath(root, fmt.Sprintf("dep_%02d.d.ts", i))
			overlay[name] = declText
			roots = append(roots, tspath.RootedFilePathFromAbsolute(name))
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := tsoptions.NewParsedCommandLine(
			&core.CompilerOptions{NoLib: core.TSTrue, Strict: core.TSTrue, NoEmit: core.TSTrue},
			roots,
			nil,
			hostfs.HostCurrentDirectory(host),
			host.FS().CaseSensitivity(),
		)
		buildTinyProg := func() (*lintprogram.Program, []*ast.SourceFile) {
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				lintprogram.NewReclaimableCheckerPoolFactory(targetCount, targetNames),
			)
			if err != nil {
				t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
			}
			p := lintprogram.NewFromCompiler(raw)
			fs := make([]*ast.SourceFile, 0, targetCount)
			for _, name := range targetNames {
				fs = append(fs, p.GetSourceFile(name))
			}
			return p, fs
		}

		// 2a) Fast tiny package: cold NewChecker = 50ms, steady file = 200us -> 0 claims.
		var fastTinyCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := fastTinyCalls.Add(1)
			if call == 1 {
				return baseTime
			}
			if call == 2 {
				return baseTime.Add(50 * time.Millisecond)
			}
			return baseTime.Add(50*time.Millisecond + time.Duration(call-2)*200*time.Microsecond)
		})
		progTinyFast, tinyFastFiles := buildTinyProg()
		var tinyFastClaims atomic.Int32
		if !progTinyFast.RunElasticNativeLint(
			t.Context(),
			tinyFastFiles,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 4,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					tinyFastClaims.Add(1)
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} },
		) {
			t.Fatal("tiny fast shared-heavy RunElasticNativeLint returned handled=false")
		}
		if got := tinyFastClaims.Load(); got != 0 {
			t.Fatalf("expected 0 helper claims on fast tiny 26-file package with heavy .d.ts graph, got %d", got)
		}

		// 2b) Slow small package: cold NewChecker = 10ms, steady file = 50ms ->
		//     suppressed at t=0, then scales up once 4 steady files prove payoff.
		var slowTinyCalls atomic.Int64
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			call := slowTinyCalls.Add(1)
			if call == 1 {
				return baseTime
			}
			if call == 2 {
				return baseTime.Add(10 * time.Millisecond)
			}
			return baseTime.Add(10*time.Millisecond + time.Duration(call-2)*50*time.Millisecond)
		})
		progTinySlow, tinySlowFiles := buildTinyProg()
		var tinySlowClaims atomic.Int32
		if !progTinySlow.RunElasticNativeLint(
			t.Context(),
			tinySlowFiles,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 4,
				TryClaim: func(bool) (lintprogram.ElasticHelperClaim, bool) {
					tinySlowClaims.Add(1)
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} },
		) {
			t.Fatal("tiny slow shared-heavy RunElasticNativeLint returned handled=false")
		}
		if got := tinySlowClaims.Load(); got == 0 {
			t.Fatal("expected slow small package to scale up after 4-file calibration, got 0 claims")
		}
	})

	t.Run("standard-helper-cannot-bypass-burst-probe-gate", func(t *testing.T) {
		// Regression: delayed standard helpers starting after primary's first
		// file MUST NOT pollute helperWarmSamples or unlock burst claims beyond
		// the single burst probe before that burst probe completes its own
		// four-file warm-up sample.
		var fakeNowNs atomic.Int64
		fakeNowNs.Store(time.Unix(1_700_000_000, 0).UnixNano())
		lintprogram.SetElasticClockForTest(t, func() time.Time {
			return time.Unix(0, fakeNowNs.Load())
		})

		prog, files := makeElasticTestProgram(t, "/elastic-burst-probe-std-bypass", 1200, nil)
		allStdWarmDone := make(chan struct{})
		markAllStdWarmDone := sync.OnceFunc(func() { close(allStdWarmDone) })
		burstProbeStarted := make(chan struct{})
		markBurstProbeStarted := sync.OnceFunc(func() { close(burstProbeStarted) })
		releaseBurstProbe := make(chan struct{})
		openBurstProbe := sync.OnceFunc(func() { close(releaseBurstProbe) })
		burstUnlocked := make(chan struct{})
		markBurstUnlocked := sync.OnceFunc(func() { close(burstUnlocked) })

		var (
			primaryFiles           atomic.Int32
			stdWarmHelpers         atomic.Int32
			workerSeq              atomic.Int32
			burstClaims            atomic.Int32
			claimsWhileProbePaused atomic.Int32
			timedOutStd            atomic.Bool
			timedOutProbe          atomic.Bool
			linted                 = make([]atomic.Int32, len(files))
		)
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers:      4,
				AdaptiveBurstCap: 8,
				TryClaim: func(burst bool) (lintprogram.ElasticHelperClaim, bool) {
					if !burst && primaryFiles.Load() < 6 {
						return lintprogram.ElasticHelperClaim{}, false
					}
					if burst {
						if burstClaims.Add(1) >= 2 {
							markBurstUnlocked()
						}
					}
					return lintprogram.ElasticHelperClaim{Release: func() {}}, true
				},
			},
			func() func(int, *checker.Checker) {
				id := workerSeq.Add(1)
				// Worker 1 is primary, workers 2..4 are all 3 delayed standard
				// helpers (synchronized before primary advances past file 7),
				// so worker 5 is deterministically the first burst probe helper.
				if id == 5 {
					markBurstProbeStarted()
					<-releaseBurstProbe
				}
				var localFiles int
				return func(idx int, _ *checker.Checker) {
					linted[idx].Add(1)
					localFiles++
					fakeNowNs.Add(int64(10 * time.Millisecond))
					switch {
					case id == 1:
						n := primaryFiles.Add(1)
						// Wait for ALL 3 delayed standard helpers to enter file 5,
						// guaranteeing workerSeq == 4 and all standard helpers
						// completed their 4-file warm-up before burst probe #1 spawns.
						if n == 7 {
							select {
							case <-allStdWarmDone:
							case <-time.After(5 * time.Second):
								timedOutStd.Store(true)
							}
						}
						// Wait for burst probe #1 to launch and pause before
						// finishing its 4-file sample, then run 12 more primary
						// files (each calling maybeScaleUp) to prove no 2nd burst
						// claim is granted early, then release the probe and wait
						// for burst #2 so fakeNowNs cannot drift while probe #1
						// finishes its 4-file warm-up.
						if n == 10 {
							select {
							case <-burstProbeStarted:
							case <-time.After(5 * time.Second):
								timedOutProbe.Store(true)
							}
						}
						if n == 22 {
							claimsWhileProbePaused.Store(burstClaims.Load())
							openBurstProbe()
						}
						if n == 23 {
							select {
							case <-burstUnlocked:
							case <-time.After(5 * time.Second):
							}
						}
					case id >= 2 && id <= 4:
						// Entering file 5 proves all 3 standard helpers passed
						// their 4-file warm-up window. Park them until burst #2
						// unlocks so they cannot drain the queue or advance
						// fakeNowNs before burst probe #1 finishes its sample.
						if localFiles == 5 {
							if stdWarmHelpers.Add(1) == 3 {
								markAllStdWarmDone()
							}
							select {
							case <-burstUnlocked:
							case <-time.After(5 * time.Second):
							}
						}
					}
				}
			},
		)
		openBurstProbe()
		markBurstUnlocked()
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if timedOutStd.Load() {
			t.Fatal("timed out waiting for all 3 delayed standard helpers to finish 4 warm-up files")
		}
		if timedOutProbe.Load() {
			t.Fatal("timed out waiting for burst probe #1 to start")
		}
		if got := claimsWhileProbePaused.Load(); got != 1 {
			t.Fatalf("burst claims while first burst probe was paused = %d, want exactly 1 (standard helper bypassed burst probe gate)", got)
		}
		if got := burstClaims.Load(); got < 2 {
			t.Fatalf("expected burst claims >= 2 after burst probe completed warm-up, got %d", got)
		}
		for i := range linted {
			if got := linted[i].Load(); got != 1 {
				t.Fatalf("file %d linted %d times, want 1", i, got)
			}
		}
	})

	t.Run("can-run-elastic-tracks-pool-initialization", func(t *testing.T) {
		prog, files := makeElasticTestProgram(t, "/elastic-eligibility-init", 32, nil)
		if !prog.HasReclaimableCheckerPool() {
			t.Fatal("expected reclaimable checker pool")
		}
		if !prog.CanRunElasticNativeLint() {
			t.Fatal("fresh uninitialized reclaimable pool should report CanRunElasticNativeLint=true")
		}
		// Initializing via NoEmitDiagnostics disables elastic mode while keeping
		// HasReclaimableCheckerPool true for post-native shrinking and hints.
		_ = prog.NoEmitDiagnostics(t.Context())
		if !prog.HasReclaimableCheckerPool() {
			t.Fatal("initialized reclaimable pool must still report HasReclaimableCheckerPool=true")
		}
		if prog.CanRunElasticNativeLint() {
			t.Fatal("initialized reclaimable pool must report CanRunElasticNativeLint=false")
		}

		// Explicit compilerOptions.checkers disables elastic mode even before init.
		explicitCheckers := 2
		progExplicit, _ := makeElasticTestProgram(t, "/elastic-eligibility-explicit", 32, &core.CompilerOptions{
			Checkers: &explicitCheckers,
		})
		if progExplicit.CanRunElasticNativeLint() {
			t.Fatal("explicit Checkers option must report CanRunElasticNativeLint=false")
		}

		// Running RunElasticNativeLint initializes the pool so subsequent queries report false.
		progRun, runFiles := makeElasticTestProgram(t, "/elastic-eligibility-after-run", len(files), nil)
		if !progRun.CanRunElasticNativeLint() {
			t.Fatal("expected CanRunElasticNativeLint=true before RunElasticNativeLint")
		}
		if !progRun.RunElasticNativeLint(t.Context(), runFiles, lintprogram.ElasticNativeLintOptions{}, func() func(int, *checker.Checker) {
			return func(int, *checker.Checker) {}
		}) {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if progRun.CanRunElasticNativeLint() {
			t.Fatal("pool initialized by RunElasticNativeLint must report CanRunElasticNativeLint=false")
		}
	})

	t.Run("try-yield-does-not-double-invoke-release", func(t *testing.T) {
		// Regression: when TryYield returns true, the claim is already
		// atomically released and RunElasticNativeLint must NOT also invoke
		// Release() on helper exit.
		prog, files := makeElasticTestProgram(t, "/elastic-yield-no-double-release", 64, nil)
		var (
			tryYieldTrue atomic.Int32
			releaseCalls atomic.Int32
			allYielded   = make(chan struct{})
			markYielded  = sync.OnceFunc(func() { close(allYielded) })
		)
		handled := prog.RunElasticNativeLint(
			t.Context(),
			files,
			lintprogram.ElasticNativeLintOptions{
				MaxCheckers: 2,
				TryClaim: func(burst bool) (lintprogram.ElasticHelperClaim, bool) {
					if burst || tryYieldTrue.Load() > 0 {
						return lintprogram.ElasticHelperClaim{}, false
					}
					return lintprogram.ElasticHelperClaim{
						Release: func() { releaseCalls.Add(1) },
						TryYield: func() bool {
							tryYieldTrue.Add(1)
							markYielded()
							return true
						},
					}, true
				},
			},
			func() func(int, *checker.Checker) {
				return func(idx int, _ *checker.Checker) {
					if idx == 0 {
						select {
						case <-allYielded:
						case <-time.After(5 * time.Second):
						}
					}
				}
			},
		)
		if !handled {
			t.Fatal("RunElasticNativeLint returned handled=false")
		}
		if got := tryYieldTrue.Load(); got != 1 {
			t.Fatalf("tryYieldTrue = %d, want 1", got)
		}
		if got := releaseCalls.Load(); got != 0 {
			t.Fatalf("Release() invoked %d times after TryYield() returned true, want 0", got)
		}
	})
}
