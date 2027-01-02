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
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

func TestResolveSourceFileFromSourceFile(t *testing.T) {
	t.Parallel()

	program, sourceFile, specifier := programForImport(t, map[string]string{
		"/import-fixture/file.ts": "import value from \"./bar\";\nvoid value;\n",
		"/import-fixture/bar.ts":  "export default 1;\n",
	}, "/import-fixture/file.ts")

	resolvedPath, target, ok := program.ResolveModule(sourceFile, modules.SourceFromSpecifier(specifier))
	if !ok {
		t.Fatal("ResolveSourceFileFromSourceFile() did not resolve ./bar")
	}
	if target == nil {
		t.Fatal("ResolveSourceFileFromSourceFile() returned nil target")
		return
	}
	if got := tspath.NormalizeSlashes(resolvedPath); !strings.HasSuffix(got, "/bar.ts") {
		t.Fatalf("resolvedPath = %q, want suffix /bar.ts", resolvedPath)
	}
	if target.FileName().AsString() != resolvedPath {
		t.Fatalf("target.FileName() = %q, want %q", target.FileName(), resolvedPath)
	}
}

func TestResolveSourceFileFromSourceFileInvalidInput(t *testing.T) {
	t.Parallel()

	program, sourceFile, _ := programForImport(t, map[string]string{
		"/import-fixture/file.ts": "import value from \"./bar\";\nvoid value;\n",
		"/import-fixture/bar.ts":  "export default 1;\n",
	}, "/import-fixture/file.ts")

	if resolvedPath, target, ok := program.ResolveModule(sourceFile, modules.SourceFromSpecifier(nil)); ok || resolvedPath != "" || target != nil {
		t.Fatalf("ResolveSourceFileFromSourceFile(nil) = (%q, %#v, %v), want empty result", resolvedPath, target, ok)
	}
}

func TestResolveModuleAlternateSpecifier(t *testing.T) {
	t.Parallel()
	program, sourceFile, specifier := programForImport(t, map[string]string{
		"/import-fixture/file.ts": `import value from "./bar.js?raw";`,
		"/import-fixture/bar.ts":  "export default 1;",
	}, "/import-fixture/file.ts")
	for _, name := range []string{"./bar", "./bar.js", "./bar.ts"} {
		resolved, target, ok := program.ResolveModuleNameAt(sourceFile, name, modules.SourceFromSpecifier(specifier))
		if !ok || resolved != "/import-fixture/bar.ts" || target == nil {
			t.Fatalf("ResolveModuleNameAt(%q) = (%q, %v, %v)", name, resolved, target, ok)
		}
	}
	if specifier.Text() != "./bar.js?raw" {
		t.Fatal("resolving an alternate spelling mutated the source AST")
	}
	if _, _, ok := program.ResolveModuleNameAt(sourceFile, "./bar", modules.SourceFromSpecifier(nil)); ok {
		t.Fatal("alternate resolution accepted a missing source reference")
	}
}

// TestResolveFromSourceFileRequire covers the three `require()` shapes that
// differ in how their specifier reaches a file: TypeScript's own resolution
// records the call in a JavaScript file, while the same call in a TypeScript
// file — relative or package — is absent from that cache and reaches its target
// through the resolver.
func TestResolveFromSourceFileRequire(t *testing.T) {
	t.Parallel()

	const packageFile = "/require-fixture/node_modules/some-package/index.d.ts"
	files := map[string]string{
		packageFile:                    "declare const value: unknown;\nexport = value;\n",
		"/require-fixture/dep.ts":      "export const dep = 1;\n",
		"/require-fixture/consumer.js": `const pkg = require("some-package");`,
		"/require-fixture/package.ts":  `const pkg = require("some-package");`,
		"/require-fixture/relative.ts": `const dep = require("./dep");`,
	}

	tests := []struct {
		name     string
		fileName string
		wantPath string
	}{
		{
			name:     "package specifier in a JavaScript file",
			fileName: "/require-fixture/consumer.js",
			wantPath: packageFile,
		},
		{
			name:     "relative specifier in a TypeScript file",
			fileName: "/require-fixture/relative.ts",
			wantPath: "/require-fixture/dep.ts",
		},
		{
			name:     "package specifier in a TypeScript file",
			fileName: "/require-fixture/package.ts",
			wantPath: packageFile,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			program, sourceFile, specifier := programForRequire(t, files, test.fileName, &core.CompilerOptions{
				Module:  core.ModuleKindCommonJS,
				AllowJs: core.TSTrue,
			})

			resolvedPath, _, ok := program.ResolveModule(sourceFile, modules.SourceFromSpecifier(specifier))
			if ok != (test.wantPath != "") {
				t.Fatalf("ResolveFromSourceFile() ok = %v, want %v (path %q)", ok, test.wantPath != "", resolvedPath)
			}
			if got := tspath.NormalizeSlashes(resolvedPath); got != test.wantPath {
				t.Fatalf("resolvedPath = %q, want %q", got, test.wantPath)
			}
		})
	}
}

// TestResolveFromSourceFileModuleSuffixes covers a specifier the Program never
// collected resolving under the compiler options it was built with. Probing the
// specifier against the loaded files would answer `./dep` with dep.ts, since a
// probe knows nothing of `moduleSuffixes`; TypeScript's resolver answers with
// dep.ios.ts, and that is the file the import actually names.
func TestResolveFromSourceFileModuleSuffixes(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/suffix-fixture/dep.ts":      "export const dep = 1;\n",
		"/suffix-fixture/dep.ios.ts":  "export const dep = 2;\n",
		"/suffix-fixture/consumer.ts": `const dep = require("./dep");`,
	}

	program, sourceFile, specifier := programForRequire(t, files, "/suffix-fixture/consumer.ts", &core.CompilerOptions{
		Module:         core.ModuleKindCommonJS,
		ModuleSuffixes: []string{".ios", ""},
	})

	resolvedPath, _, ok := program.ResolveModule(sourceFile, modules.SourceFromSpecifier(specifier))
	if !ok {
		t.Fatal("ResolveFromSourceFile() did not resolve ./dep")
	}
	if got, want := tspath.NormalizeSlashes(resolvedPath), "/suffix-fixture/dep.ios.ts"; got != want {
		t.Fatalf("resolvedPath = %q, want %q", got, want)
	}
}

// TestResolveFromSourceFileUnloadedTarget covers a specifier TypeScript
// resolves to a file the Program never loaded. Probing the loaded files would
// answer `./dep` with dep.ts, since a probe knows nothing of `moduleSuffixes`;
// dep.ios.ts is the file the import names, and the probe is reserved for a
// specifier TypeScript resolves nowhere at all.
func TestResolveFromSourceFileUnloadedTarget(t *testing.T) {
	t.Parallel()

	const consumer = "/unloaded-fixture/consumer.ts"
	const loadedDep = "/unloaded-fixture/dep.ts"
	files := map[string]string{
		loadedDep:                      "export const dep = 1;\n",
		"/unloaded-fixture/dep.ios.ts": "export const dep = 2;\n",
		consumer:                       `const dep = require("./dep");`,
	}

	// dep.ios.ts stays out of the Program, the way `exclude` or a narrow `files`
	// list would keep it out, so the resolved file has no source file to report.
	program, sourceFile, specifier := programForRequireRoots(t, files, []string{consumer, loadedDep}, consumer, &core.CompilerOptions{
		Module:         core.ModuleKindCommonJS,
		ModuleSuffixes: []string{".ios", ""},
	})

	resolvedPath, target, ok := program.ResolveModule(sourceFile, modules.SourceFromSpecifier(specifier))
	if !ok {
		t.Fatal("ResolveFromSourceFile() did not resolve ./dep")
	}
	if got, want := tspath.NormalizeSlashes(resolvedPath), "/unloaded-fixture/dep.ios.ts"; got != want {
		t.Fatalf("resolvedPath = %q, want %q", got, want)
	}
	if target != nil {
		t.Fatalf("ResolveModule() target = %#v, want nil for a resolved file outside the Program", target)
	}
}

// TestResolveFromSourceFileParenthesizedRequireCondition covers transparent
// wrappers around a callee and argument in an ES module. Parentheses and JSDoc
// casts must not change the package condition from `require` to `import`.
func TestResolveFromSourceFileParenthesizedRequireCondition(t *testing.T) {
	t.Parallel()

	const requireFile = "/condition-fixture/node_modules/some-package/cjs.d.cts"
	for _, tc := range []struct {
		name, extension, code string
	}{
		{"TS callee parentheses", ".ts", `const pkg = (require)("some-package");`},
		{"TS nested parentheses", ".ts", `const pkg = ((require))(("some-package"));`},
		{"TS argument parentheses", ".ts", `const pkg = require(("some-package"));`},
		{"JS parentheses", ".mjs", `const pkg = (require)(("some-package"));`},
		{"JSDoc type argument", ".mjs", `const pkg = require(/** @type {string} */ ("some-package"));`},
		{"JSDoc type callee", ".mjs", `const pkg = (/** @type {any} */ (require))("some-package");`},
		{"JSDoc satisfies argument", ".mjs", `const pkg = require(/** @satisfies {string} */ ("some-package"));`},
		{"JSDoc satisfies callee", ".mjs", `const pkg = (/** @satisfies {any} */ (require))("some-package");`},
		{"nested wrappers", ".mjs", `const pkg = (/** @type {any} */ ((require)))(/** @satisfies {string} */ (("some-package")));`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			consumer := "/condition-fixture/consumer" + tc.extension
			files := map[string]string{
				"/condition-fixture/package.json":                           `{"name": "root", "type": "module"}`,
				"/condition-fixture/node_modules/some-package/package.json": `{"name": "some-package", "exports": {".": {"import": "./esm.d.mts", "require": "./cjs.d.cts"}, "./feature": {"import": "./esm.d.mts", "require": "./cjs.d.cts"}}}`,
				"/condition-fixture/node_modules/some-package/esm.d.mts":    "export const value: unknown;\n",
				requireFile: "declare const value: unknown;\nexport = value;\n",
				consumer:    tc.code,
			}
			program, sourceFile, specifier := programForRequireRoots(t, files, []string{consumer}, consumer, &core.CompilerOptions{
				Module:           core.ModuleKindNodeNext,
				ModuleResolution: core.ModuleResolutionKindNodeNext,
				AllowJs:          core.TSTrue,
			})

			resolvedPath, _, ok := program.ResolveModule(sourceFile, modules.SourceFromSpecifier(specifier))
			if !ok {
				t.Fatal("ResolveFromSourceFile() did not resolve some-package")
			}
			if got := tspath.NormalizeSlashes(resolvedPath); got != requireFile {
				t.Fatalf("resolvedPath = %q, want %q", got, requireFile)
			}
			// Candidate paths must retain the CommonJS mode of (require), including
			// when the containing source file is an ES module.
			alternative, _, ok := program.ResolveModuleNameAt(sourceFile, "some-package/feature", modules.SourceFromSpecifier(specifier))
			if !ok || tspath.NormalizeSlashes(alternative) != requireFile {
				t.Fatalf("candidate resolved to %q, want %q", alternative, requireFile)
			}
			if specifier.Text() != "some-package" {
				t.Fatal("candidate resolution mutated the source specifier")
			}
		})
	}
}

func TestResolutionMode(t *testing.T) {
	t.Parallel()

	consumer := "/mode-fixture/consumer.ts"
	other := "/mode-fixture/other.ts"
	files := map[string]string{
		"/mode-fixture/package.json": `{"name": "root", "type": "module"}`,
		consumer:                     `import "esm-pkg"; const cjs = (require)(("cjs-pkg"));`,
		other:                        `const c = require("other");`,
	}
	opts := &core.CompilerOptions{
		Module:           core.ModuleKindNodeNext,
		ModuleResolution: core.ModuleResolutionKindNodeNext,
	}
	p, sourceFile, requireSpec := programForRequireRoots(t, files, []string{consumer}, consumer, opts)
	otherProgram, otherFile, _ := programForRequireRoots(t, files, []string{other}, other, opts)
	_ = otherProgram

	refs := modules.Collect(sourceFile, modules.ESModuleReferences)
	if len(refs) != 1 || refs[0].Specifier() == nil {
		t.Fatalf("collected %d ES module refs, want 1", len(refs))
	}
	if got := p.ResolutionMode(sourceFile, refs[0].Specifier()); got != core.ResolutionModeESM {
		t.Fatalf("ESM import ResolutionMode() = %v, want %v", got, core.ResolutionModeESM)
	}
	if got := p.ResolutionMode(sourceFile, requireSpec); got != core.ResolutionModeCommonJS {
		t.Fatalf("parenthesized require ResolutionMode() = %v, want %v", got, core.ResolutionModeCommonJS)
	}
	var nilProgram *lintprogram.Program
	if got := nilProgram.ResolutionMode(sourceFile, requireSpec); got != core.ResolutionModeNone {
		t.Fatalf("nil Program ResolutionMode() = %v, want %v", got, core.ResolutionModeNone)
	}
	if got := (&lintprogram.Program{}).ResolutionMode(sourceFile, requireSpec); got != core.ResolutionModeNone {
		t.Fatalf("zero Program ResolutionMode() = %v, want %v", got, core.ResolutionModeNone)
	}
	if got := p.ResolutionMode(otherFile, requireSpec); got != core.ResolutionModeNone {
		t.Fatalf("foreign SourceFile ResolutionMode() = %v, want %v", got, core.ResolutionModeNone)
	}
	if got := p.ResolutionMode(sourceFile, nil); got != core.ResolutionModeNone {
		t.Fatalf("nil specifier ResolutionMode() = %v, want %v", got, core.ResolutionModeNone)
	}
	if got := p.ResolutionMode(sourceFile, sourceFile.AsNode()); got != core.ResolutionModeNone {
		t.Fatalf("non-string-literal ResolutionMode() = %v, want %v", got, core.ResolutionModeNone)
	}
}

// contextForRequire parses fileName out of an in-memory tree and returns the
// argument of the first `require()` call in it.
func programForRequire(t *testing.T, files map[string]string, fileName string, options *core.CompilerOptions) (*lintprogram.Program, *ast.SourceFile, *ast.Node) {
	t.Helper()

	// Every file outside node_modules is a root, the way a tsconfig covering the
	// project would load them, so whichever file a specifier resolves to is one
	// the Program holds.
	rootFiles := make([]string, 0, len(files))
	for path := range files {
		if !strings.Contains(path, "/node_modules/") {
			rootFiles = append(rootFiles, path)
		}
	}
	slices.Sort(rootFiles)

	return programForRequireRoots(t, files, rootFiles, fileName, options)
}

// contextForRequireRoots parses fileName out of an in-memory tree the Program
// loads rootFiles from, and returns the argument of the first `require()` call
// in it.
func programForRequireRoots(t *testing.T, files map[string]string, rootFiles []string, fileName string, options *core.CompilerOptions) (*lintprogram.Program, *ast.SourceFile, *ast.Node) {
	t.Helper()

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost("/", fs)
	raw, err := hostfs.CreateProgramFromOptions(true, options, rootFiles, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	program := lintprogram.NewFromCompiler(raw)
	sourceFile := program.GetSourceFile(fileName)
	if sourceFile == nil {
		t.Fatalf("%s was not parsed", fileName)
		return nil, nil, nil
	}

	var specifier *ast.Node
	var visit func(node *ast.Node) bool
	visit = func(node *ast.Node) bool {
		if ast.IsCallExpression(node) {
			call := node.AsCallExpression()
			callee := utils.ESTreeCallCallee(call.Expression)
			if ast.IsIdentifier(callee) && callee.Text() == "require" && len(call.Arguments.Nodes) == 1 {
				specifier = utils.ESTreeRuntimeExpression(call.Arguments.Nodes[0])
				return true
			}
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)

	if specifier == nil {
		t.Fatalf("%s has no require() call", fileName)
	}
	return program, sourceFile, specifier
}

// programForImport parses fileName out of an in-memory tree and returns the
// module specifier of the first import declaration in it.
func programForImport(t *testing.T, files map[string]string, fileName string) (*lintprogram.Program, *ast.SourceFile, *ast.Node) {
	t.Helper()

	rootFiles := make([]string, 0, len(files))
	for path := range files {
		rootFiles = append(rootFiles, path)
	}
	slices.Sort(rootFiles)

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost("/", fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{}, rootFiles, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	program := lintprogram.NewFromCompiler(raw)
	sourceFile := program.GetSourceFile(fileName)
	if sourceFile == nil {
		t.Fatalf("%s was not parsed", fileName)
		return nil, nil, nil
	}
	for _, stmt := range sourceFile.Statements.Nodes {
		if stmt != nil && stmt.Kind == ast.KindImportDeclaration {
			return program, sourceFile, stmt.AsImportDeclaration().ModuleSpecifier
		}
	}
	t.Fatalf("%s has no import declaration", fileName)
	return nil, nil, nil
}

func TestResolveModuleTargetAndFromPath(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/entry.ts":  `import { value } from "./target";`,
		"/target.ts": `export const value = 1;`,
	}
	p, entry, spec := programForImport(t, files, "/entry.ts")
	targetFile := p.GetSourceFile("/target.ts")
	if targetFile == nil {
		t.Fatal("missing /target.ts")
	}

	// Tracked ResolveModuleTarget records external FS read and returns full metadata.
	var targetTracker lintprogram.ExternalReadTracker
	tracked := p.WithExternalReadTracker(&targetTracker)
	resolved := tracked.ResolveModuleTarget(entry, modules.SourceFromSpecifier(spec))
	if !resolved.Resolved || !resolved.InUniverse || resolved.ContentMapperStub {
		t.Fatalf("ResolveModuleTarget = %+v, want resolved in-universe non-stub", resolved)
	}
	if resolved.TargetPathKey != targetFile.PathKey() || resolved.TargetFileName != targetFile.FileName().AsString() {
		t.Fatalf("ResolveModuleTarget identity = (%q, %q), want (%q, %q)", resolved.TargetPathKey, resolved.TargetFileName, targetFile.PathKey(), targetFile.FileName().AsString())
	}
	if !targetTracker.ObservedExternalFS() {
		t.Fatal("ResolveModuleTarget did not notify ExternalReadTracker")
	}

	// Foreign origin must be rejected without mutating the tracker.
	_, foreignEntry, foreignSpec := programForImport(t, files, "/entry.ts")
	var foreignTracker lintprogram.ExternalReadTracker
	foreignTracked := p.WithExternalReadTracker(&foreignTracker)
	if got := foreignTracked.ResolveModuleTarget(foreignEntry, modules.SourceFromSpecifier(foreignSpec)); got.Resolved {
		t.Fatalf("foreign origin resolved unexpectedly: %+v", got)
	}
	if foreignTracker.ObservedExternalFS() {
		t.Fatal("rejected foreign origin must not notify ExternalReadTracker")
	}

	// ResolveModuleFromPath matches ResolveModuleTarget and notifies tracker.
	var fromPathTracker lintprogram.ExternalReadTracker
	fromPathTracked := p.WithExternalReadTracker(&fromPathTracker)
	mode := p.ResolutionMode(entry, spec)
	byPath := fromPathTracked.ResolveModuleFromPath(entry.PathKey(), entry.FileName().AsString(), "./target", mode)
	if byPath != resolved {
		t.Fatalf("ResolveModuleFromPath = %+v, want %+v", byPath, resolved)
	}
	if !fromPathTracker.ObservedExternalFS() {
		t.Fatal("ResolveModuleFromPath did not notify ExternalReadTracker")
	}

	// Fallback when originPath is not in universe but originFileName is provided.
	byFallbackOrigin := p.ResolveModuleFromPath("", "/virtual-sibling.ts", "./target", mode)
	if !byFallbackOrigin.Resolved || !byFallbackOrigin.InUniverse || byFallbackOrigin.TargetPathKey != targetFile.PathKey() {
		t.Fatalf("ResolveModuleFromPath fallback origin = %+v, want resolved target", byFallbackOrigin)
	}
}

func TestCachedUniverseFileAndCachedByUniverse(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/entry.ts":  `import { value } from "./target";`,
		"/target.ts": `export const value = 1;`,
		"/broken.ts": `export const = ;`,
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames: []string{"/entry.ts", "/target.ts", "/broken.ts"},
		Host:          hostfs.CreateCompilerHost("/", fs),
		CompilerOptions: &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	entry := p.GetSourceFile("/entry.ts")
	broken := p.GetSourceFile("/broken.ts")
	if entry == nil || broken == nil {
		t.Fatal("missing /entry.ts or /broken.ts")
	}

	type testKind struct{}
	type summary struct {
		pathKey tspath.PathKey
		broken  bool
		mode    core.ResolutionMode
	}

	var calls atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, ok := lintprogram.CachedUniverseFile(p, testKind{}, entry.PathKey(), func(view lintprogram.UniverseFileView) summary {
				calls.Add(1)
				var mode core.ResolutionMode
				if view.File.Statements != nil && len(view.File.Statements.Nodes) > 0 {
					mode = view.ResolutionMode(view.File.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier)
				}
				return summary{
					pathKey: view.PathKey,
					broken:  view.HasSyntacticDiagnostics,
					mode:    mode,
				}
			})
			if !ok || got.pathKey != entry.PathKey() || got.broken {
				t.Errorf("CachedUniverseFile(entry) = (%+v, %v)", got, ok)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("extract ran %d times, want 1", calls.Load())
	}

	brokenSummary, ok := lintprogram.CachedUniverseFile(p, testKind{}, broken.PathKey(), func(view lintprogram.UniverseFileView) summary {
		return summary{pathKey: view.PathKey, broken: view.HasSyntacticDiagnostics}
	})
	if !ok || !brokenSummary.broken {
		t.Fatalf("CachedUniverseFile(broken) = (%+v, %v), want broken=true", brokenSummary, ok)
	}

	if _, ok := lintprogram.CachedUniverseFile(p, testKind{}, tspath.PathKey("/missing.ts"), func(lintprogram.UniverseFileView) summary {
		t.Error("extract must not run for missing pathKey")
		return summary{}
	}); ok {
		t.Fatal("missing pathKey must return ok=false")
	}

	var nilProgram *lintprogram.Program
	if _, ok := lintprogram.CachedUniverseFile(nilProgram, testKind{}, entry.PathKey(), func(lintprogram.UniverseFileView) summary {
		t.Error("extract must not run for nil Program")
		return summary{}
	}); ok {
		t.Fatal("nil Program must return ok=false")
	}

	type universeKey struct{}
	var universeCalls atomic.Int32
	for range 4 {
		val := lintprogram.CachedByUniverse(p, universeKey{}, func() int {
			return int(universeCalls.Add(1))
		})
		if val != 1 {
			t.Fatalf("CachedByUniverse returned %d, want 1", val)
		}
	}
	if universeCalls.Load() != 1 {
		t.Fatalf("CachedByUniverse build ran %d times, want 1", universeCalls.Load())
	}

	// Verify ExternalReadTracker propagation on lock-free universeFiles hits:
	// a pure extractor does not mark external FS reads, while one that reads FS
	// propagates ObservedExternalFS to subsequent tracked cache-hit readers.
	type pureKind struct{}
	var pureTracker1, pureTracker2 lintprogram.ExternalReadTracker
	if _, ok := lintprogram.CachedUniverseFile(p.WithExternalReadTracker(&pureTracker1), pureKind{}, entry.PathKey(), func(view lintprogram.UniverseFileView) tspath.PathKey {
		return view.PathKey
	}); !ok || pureTracker1.ObservedExternalFS() {
		t.Fatalf("pure CachedUniverseFile unexpectedly marked external FS read")
	}
	if _, ok := lintprogram.CachedUniverseFile(p.WithExternalReadTracker(&pureTracker2), pureKind{}, entry.PathKey(), func(lintprogram.UniverseFileView) tspath.PathKey {
		t.Error("cached pure entry should not rebuild")
		return ""
	}); !ok || pureTracker2.ObservedExternalFS() {
		t.Fatalf("pure CachedUniverseFile hit unexpectedly marked external FS read")
	}

	type externalKind struct{}
	var extTracker1, extTracker2 lintprogram.ExternalReadTracker
	tracked1 := p.WithExternalReadTracker(&extTracker1)
	if _, ok := lintprogram.CachedUniverseFile(tracked1, externalKind{}, entry.PathKey(), func(view lintprogram.UniverseFileView) bool {
		return tracked1.FileExists(view.File.FileName().AsString())
	}); !ok || !extTracker1.ObservedExternalFS() {
		t.Fatalf("external CachedUniverseFile did not record external FS read")
	}
	if _, ok := lintprogram.CachedUniverseFile(p.WithExternalReadTracker(&extTracker2), externalKind{}, entry.PathKey(), func(lintprogram.UniverseFileView) bool {
		t.Error("cached external entry should not rebuild")
		return false
	}); !ok || !extTracker2.ObservedExternalFS() {
		t.Fatalf("external CachedUniverseFile hit did not propagate external FS read")
	}
}

type probeCountingFS struct {
	vfs.FS
	fileExists      atomic.Int64
	directoryExists atomic.Int64
	readFile        atomic.Int64
	pkgJSONReads    atomic.Int64
	statCalls       atomic.Int64
	realpathCalls   atomic.Int64

	recordPaths bool
	mu          sync.Mutex
	probedPaths []string
}

func (f *probeCountingFS) recordPath(path string) {
	if !f.recordPaths {
		return
	}
	f.mu.Lock()
	f.probedPaths = append(f.probedPaths, path)
	f.mu.Unlock()
}

func (f *probeCountingFS) snapshotProbedPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.probedPaths)
}

func (f *probeCountingFS) FileExists(path tspath.RootedFilePath) bool {
	f.fileExists.Add(1)
	f.recordPath(path.AsString())
	return f.FS.FileExists(path)
}

func (f *probeCountingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	f.directoryExists.Add(1)
	f.recordPath(path.AsString())
	return f.FS.DirectoryExists(path)
}

func (f *probeCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.readFile.Add(1)
	if strings.HasSuffix(path.AsString(), "/package.json") {
		f.pkgJSONReads.Add(1)
	}
	f.recordPath(path.AsString())
	return f.FS.ReadFile(path)
}

func (f *probeCountingFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.statCalls.Add(1)
	f.recordPath(path.AsString())
	return f.FS.Stat(path)
}

func (f *probeCountingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.realpathCalls.Add(1)
	f.recordPath(path.AsString())
	return f.FS.Realpath(path)
}

func (f *probeCountingFS) totalProbes() int64 {
	return f.fileExists.Load() + f.directoryExists.Load() + f.readFile.Load() + f.statCalls.Load() + f.realpathCalls.Load()
}

func (f *probeCountingFS) reset() {
	f.fileExists.Store(0)
	f.directoryExists.Store(0)
	f.readFile.Store(0)
	f.pkgJSONReads.Store(0)
	f.statCalls.Store(0)
	f.realpathCalls.Store(0)
	f.mu.Lock()
	f.probedPaths = nil
	f.mu.Unlock()
}

func TestNewFromRootsLazyModuleResolutionZeroProbesWhenNotQueried(t *testing.T) {
	t.Parallel()

	const root = "/lazy-zero-probes"
	files := map[string]string{
		root + "/package.json":                      `{"name":"lazy-app","version":"1.0.0","type":"module"}`,
		root + "/node_modules/pkg-a/package.json":   `{"name":"pkg-a","version":"1.0.0","types":"index.d.ts"}`,
		root + "/node_modules/pkg-a/index.d.ts":     `export declare const a: number;`,
		root + "/node_modules/pkg-b/package.json":   `{"name":"pkg-b","version":"2.0.0","types":"index.d.ts"}`,
		root + "/node_modules/pkg-b/index.d.ts":     `export declare const b: number;`,
		root + "/node_modules/aug-pkg/package.json": `{"name":"aug-pkg","version":"3.0.0","types":"index.d.ts"}`,
		root + "/node_modules/aug-pkg/index.d.ts":   `export interface Aug {}`,
		root + "/dep_a.ts":                          `export const depA = 1;`,
		root + "/dep_b.ts":                          `export const depB = 2;`,
		root + "/src/file_a.ts":                     "import { a } from 'pkg-a';\nimport { depA } from '../dep_a';\nimport { missing } from './never_exists';\ndeclare module 'aug-pkg' { interface Aug { extra: number } }\nexport const outA = [a, depA, missing];\n",
		root + "/src/file_b.ts":                     "import { b } from 'pkg-b';\nimport { depB } from '../dep_b';\nexport const outB = [b, depB];\n",
		root + "/src/file_no_imports.ts":            "export const plain = 42;\n",
	}

	countingFS := &probeCountingFS{
		FS:          hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files),
		recordPaths: true,
	}
	host := hostfs.CreateCompilerHost(root, countingFS)
	opts := lintprogram.SourceOnlyCompilerOptions()

	prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames: []string{
			root + "/src/file_a.ts",
			root + "/src/file_b.ts",
			root + "/src/file_no_imports.ts",
		},
		Host:                 host,
		CurrentDirectory:     root,
		CompilerOptions:      opts,
		SingleThreaded:       true,
		LazyModuleResolution: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	// Construction must never probe node_modules or imported targets.
	for _, probed := range countingFS.snapshotProbedPaths() {
		if strings.Contains(probed, "node_modules") ||
			strings.Contains(probed, "dep_a") ||
			strings.Contains(probed, "dep_b") ||
			strings.Contains(probed, "never_exists") {
			t.Fatalf("NewFromRoots eagerly probed module resolution path %q", probed)
		}
	}

	fileA := prog.GetSourceFile(root + "/src/file_a.ts")
	fileB := prog.GetSourceFile(root + "/src/file_b.ts")
	filePlain := prog.GetSourceFile(root + "/src/file_no_imports.ts")
	if fileA == nil || fileB == nil || filePlain == nil {
		t.Fatal("expected all root files in Program")
	}

	// Non-import queries must remain external-read-free and probe-free.
	countingFS.reset()
	var nonImportTracker lintprogram.ExternalReadTracker
	tracked := prog.WithExternalReadTracker(&nonImportTracker)
	_ = tracked.SourceFiles()
	_ = tracked.SourceFileMetadata(fileA)
	if nonImportTracker.ObservedExternalFS() {
		t.Fatal("non-import metadata queries marked ExternalReadTracker")
	}
	if countingFS.totalProbes() != 0 {
		t.Fatalf("non-import queries caused %d VFS probes", countingFS.totalProbes())
	}

	// Querying a file with no imports performs zero VFS probes.
	if got := prog.GetResolvedModule(filePlain, "pkg-a", core.ResolutionModeNone); got != nil {
		t.Fatalf("expected nil for file with no imports, got %+v", got)
	}
	if countingFS.totalProbes() != 0 {
		t.Fatalf("querying file with no imports caused %d VFS probes", countingFS.totalProbes())
	}

	// Querying file_a resolves ONLY file_a's imports + module augmentations;
	// file_b's pkg-b and dep_b remain untouched.
	var trackerA lintprogram.ExternalReadTracker
	trackedA := prog.WithExternalReadTracker(&trackerA)
	pkgASpec := fileA.Imports()[0]
	modeA := trackedA.GetModeForUsageLocation(fileA, pkgASpec)
	resPkgA := trackedA.GetResolvedModule(fileA, "pkg-a", modeA)
	if resPkgA == nil || !resPkgA.IsResolved() || resPkgA.ResolvedFileName.AsString() != root+"/node_modules/pkg-a/index.d.ts" {
		t.Fatalf("GetResolvedModule(file_a, pkg-a) = %+v", resPkgA)
	}
	if !trackerA.ObservedExternalFS() {
		t.Fatal("GetResolvedModule did not mark ExternalReadTracker")
	}
	// Collected missing specifier returns a non-nil unresolved entry.
	missingSpec := fileA.Imports()[2]
	resMissing := prog.GetResolvedModule(fileA, "./never_exists", prog.GetModeForUsageLocation(fileA, missingSpec))
	if resMissing == nil || resMissing.IsResolved() {
		t.Fatalf("expected non-nil unresolved entry for ./never_exists, got %+v", resMissing)
	}
	// Uncollected specifier returns nil (cache-only contract).
	if resUncollected := prog.GetResolvedModule(fileA, "./uncollected", core.ResolutionModeNone); resUncollected != nil {
		t.Fatalf("expected nil for uncollected specifier, got %+v", resUncollected)
	}
	// String-literal module augmentation is lazily resolved too.
	augNode := fileA.ModuleAugmentations[0]
	resAug := prog.GetResolvedModule(fileA, "aug-pkg", prog.GetModeForUsageLocation(fileA, augNode))
	if resAug == nil || !resAug.IsResolved() || resAug.ResolvedFileName.AsString() != root+"/node_modules/aug-pkg/index.d.ts" {
		t.Fatalf("GetResolvedModule(file_a, aug-pkg) = %+v", resAug)
	}
	for _, probed := range countingFS.snapshotProbedPaths() {
		if strings.Contains(probed, "pkg-b") || strings.Contains(probed, "dep_b") {
			t.Fatalf("resolving file_a unexpectedly probed file_b dependency %q", probed)
		}
	}

	// Second query on file_a hits the cached per-file resolution map with zero new VFS probes.
	countingFS.reset()
	resDepA := prog.GetResolvedModule(fileA, "../dep_a", prog.GetModeForUsageLocation(fileA, fileA.Imports()[1]))
	if resDepA == nil || !resDepA.IsResolved() || resDepA.ResolvedFileName.AsString() != root+"/dep_a.ts" {
		t.Fatalf("cached GetResolvedModule(file_a, ../dep_a) = %+v", resDepA)
	}
	if countingFS.totalProbes() != 0 {
		t.Fatalf("second query on already-resolved file_a caused %d VFS probes", countingFS.totalProbes())
	}
}

func TestNewFromRootsLazyModuleResolutionConcurrentParity(t *testing.T) {
	t.Parallel()

	const root = "/lazy-concurrent"
	files := map[string]string{
		root + "/package.json":                      `{"name":"concurrent-app","version":"1.0.0","type":"module"}`,
		root + "/node_modules/pkg-x/package.json":   `{"name":"pkg-x","version":"1.2.3","types":"index.d.ts"}`,
		root + "/node_modules/pkg-x/index.d.ts":     `export declare const x: number;`,
		root + "/node_modules/pkg-y/package.json":   `{"name":"pkg-y","version":"4.5.6","types":"sub.d.ts"}`,
		root + "/node_modules/pkg-y/sub.d.ts":       `export declare const y: number;`,
		root + "/node_modules/pkg-aug/package.json": `{"name":"pkg-aug","version":"7.8.9","types":"index.d.ts"}`,
		root + "/node_modules/pkg-aug/index.d.ts":   `export interface Aug {}`,
		root + "/a.ts": "import { x } from 'pkg-x';\nimport { b } from './b';\ndeclare module 'pkg-aug' { interface Aug { a: number } }\nexport const a = [x, b];\n",
		root + "/b.ts": "import { y } from 'pkg-y';\nimport { a } from './a';\nimport { nope } from './missing';\nexport const b = [y, a, nope];\n",
		root + "/c.ts": "export const c = 1;\n",
	}
	roots := []string{
		root + "/a.ts",
		root + "/b.ts",
		root + "/c.ts",
		root + "/node_modules/pkg-x/index.d.ts",
		root + "/node_modules/pkg-y/sub.d.ts",
		root + "/node_modules/pkg-aug/index.d.ts",
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := lintprogram.SourceOnlyCompilerOptions()

	// Single-threaded baseline answers.
	refProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    roots,
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("ref NewFromRoots: %v", err)
	}
	wantPkgEntries := refProg.SourceFilePackageNames()
	if len(wantPkgEntries) != 2 {
		t.Fatalf("expected 2 package entries from imports, got %+v", wantPkgEntries)
	}
	wantPkgByFile := make(map[string][]string, len(roots))
	for _, r := range roots {
		wantPkgByFile[r] = refProg.PackageNamesForSourceFile(refProg.GetSourceFile(r))
	}
	if !slices.Equal(wantPkgByFile[root+"/node_modules/pkg-x/index.d.ts"], []string{"pkg-x/index.d.ts"}) ||
		!slices.Equal(wantPkgByFile[root+"/node_modules/pkg-y/sub.d.ts"], []string{"pkg-y/sub.d.ts"}) ||
		!slices.Equal(wantPkgByFile[root+"/node_modules/pkg-aug/index.d.ts"], []string{"pkg-aug/index.d.ts"}) {
		t.Fatalf("unexpected ref PackageNamesForSourceFile: %+v", wantPkgByFile)
	}

	// Exercise standalone, SharedResolver, and RootUniverse modes concurrently under -race.
	sharedResolver, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               fsys,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	})
	if err != nil {
		t.Fatalf("NewSharedResolver: %v", err)
	}
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    roots,
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	modes := []struct {
		name  string
		build func() (*lintprogram.Program, error)
	}{
		{
			name: "standalone",
			build: func() (*lintprogram.Program, error) {
				return lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames:        roots,
					Host:                 host,
					CurrentDirectory:     root,
					CompilerOptions:      opts,
					LazyModuleResolution: true,
				})
			},
		},
		{
			name: "shared_resolver",
			build: func() (*lintprogram.Program, error) {
				return lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames:        roots,
					Host:                 host,
					CurrentDirectory:     root,
					CompilerOptions:      opts,
					SharedResolver:       sharedResolver,
					LazyModuleResolution: true,
				})
			},
		},
		{
			name: "root_universe",
			build: func() (*lintprogram.Program, error) {
				return lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames:        roots,
					Universe:             universe,
					LazyModuleResolution: true,
				})
			},
		},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prog, buildErr := tc.build()
			if buildErr != nil {
				t.Fatalf("build %s: %v", tc.name, buildErr)
			}

			const workers = 16
			start := make(chan struct{})
			errCh := make(chan error, workers*4)
			var wg sync.WaitGroup
			for w := range workers {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					<-start
					for _, sf := range prog.SourceFiles() {
						for _, imp := range sf.Imports() {
							mode := prog.GetModeForUsageLocation(sf, imp)
							got := prog.GetResolvedModule(sf, imp.Text(), mode)
							refSF := refProg.GetSourceFile(sf.FileName().AsString())
							want := refProg.GetResolvedModule(refSF, imp.Text(), mode)
							if (got == nil) != (want == nil) || (got != nil && got.ResolvedFileName != want.ResolvedFileName) {
								errCh <- fmt.Errorf("worker %d GetResolvedModule(%s, %q) = %+v, want %+v",
									worker, sf.FileName(), imp.Text(), got, want)
								return
							}
						}
						for _, aug := range sf.ModuleAugmentations {
							if aug.Kind != ast.KindStringLiteral {
								continue
							}
							mode := prog.GetModeForUsageLocation(sf, aug)
							got := prog.GetResolvedModule(sf, aug.Text(), mode)
							refSF := refProg.GetSourceFile(sf.FileName().AsString())
							want := refProg.GetResolvedModule(refSF, aug.Text(), mode)
							if (got == nil) != (want == nil) || (got != nil && got.ResolvedFileName != want.ResolvedFileName) {
								errCh <- fmt.Errorf("worker %d augmentation(%s, %q) = %+v, want %+v",
									worker, sf.FileName(), aug.Text(), got, want)
								return
							}
						}
						if gotPackages := prog.PackageNamesForSourceFile(sf); !slices.Equal(gotPackages, wantPkgByFile[sf.FileName().AsString()]) {
							errCh <- fmt.Errorf("worker %d PackageNamesForSourceFile(%s) = %v, want %v",
								worker, sf.FileName(), gotPackages, wantPkgByFile[sf.FileName().AsString()])
							return
						}
						_ = prog.ModuleGraph().References(sf, lintprogram.AllModuleReferences)
					}
					if gotEntries := prog.SourceFilePackageNames(); !slices.Equal(gotEntries, wantPkgEntries) {
						errCh <- fmt.Errorf("worker %d SourceFilePackageNames = %+v, want %+v",
							worker, gotEntries, wantPkgEntries)
						return
					}
				}(w)
			}
			close(start)
			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Fatal(err)
			}
		})
	}
}

func TestNewFromBoundSourcesLazyModuleResolutionAndPackageCacheReuse(t *testing.T) {
	t.Parallel()

	const root = "/bound-lazy"
	files := map[string]string{
		root + "/package.json":                    `{"name":"bound-app","version":"1.0.0","type":"module"}`,
		root + "/node_modules/lib-a/package.json": `{"name":"lib-a","version":"1.0.0","types":"index.d.ts"}`,
		root + "/node_modules/lib-a/index.d.ts":   `export declare const a: number;`,
		root + "/a.ts":                            "import { a } from 'lib-a';\nimport { b } from './b';\nexport const out = [a, b];\n",
		root + "/b.ts":                            "export const b = 2;\n",
	}
	countingFS := &probeCountingFS{
		FS:          hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files),
		recordPaths: true,
	}
	host := hostfs.CreateCompilerHost(root, countingFS)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{
		Module:           core.ModuleKindNodeNext,
		ModuleResolution: core.ModuleResolutionKindNodeNext,
		NoLib:            core.TSTrue,
	}, []string{root + "/a.ts", root + "/b.ts"}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	countingFS.reset()
	boundProg, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	// NewFromBoundSources must reuse typeScript's recorded module resolutions,
	// metadata, and packageJsonInfoCache, performing zero VFS probes during both
	// construction and module resolution queries.
	if probes := countingFS.totalProbes(); probes != 0 {
		t.Fatalf("NewFromBoundSources caused %d VFS probes (paths=%v), want 0", probes, countingFS.snapshotProbedPaths())
	}

	// Concurrent queries on boundProg must match compiler-backed Program with zero VFS probes.
	compilerProg := lintprogram.NewFromCompiler(raw)
	sfA := boundProg.GetSourceFile(root + "/a.ts")
	if sfA == nil {
		t.Fatal("missing /a.ts")
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, imp := range sfA.Imports() {
				mode := boundProg.GetModeForUsageLocation(sfA, imp)
				got := boundProg.GetResolvedModule(sfA, imp.Text(), mode)
				want := compilerProg.GetResolvedModule(sfA, imp.Text(), mode)
				if (got == nil) != (want == nil) || (got != nil && got.ResolvedFileName != want.ResolvedFileName) {
					errCh <- fmt.Errorf("GetResolvedModule(%q) = %+v, want %+v", imp.Text(), got, want)
					return
				}
			}
			if got := boundProg.SourceFilePackageNames(); len(got) != 1 || got[0].Name != "lib-a/index.d.ts" {
				errCh <- fmt.Errorf("SourceFilePackageNames = %+v", got)
				return
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if probes := countingFS.totalProbes(); probes != 0 {
		t.Fatalf("NewFromBoundSources queries caused %d VFS probes (paths=%v), want 0", probes, countingFS.snapshotProbedPaths())
	}
}

type nonComparableFS struct {
	vfs.FS
	tags []string
}

func TestSharedResolverValidationSharingAndGCDetachment(t *testing.T) {
	const (
		root     = "/shared-resolver-gc"
		bodySize = 64 * 1024
	)
	padding := strings.Repeat("x", bodySize)
	coldContainingMarker := root + "/src/cold_sub/anchor.ts"
	coldDirMarker := root + "/src/cold_sub"
	coldSpecMarker := "cold-dep"
	files := map[string]string{
		root + "/package.json":                         `{"name":"root-pkg","type":"module"}`,
		root + "/src/package.json":                     `{"name":"src-pkg","type":"module"}`,
		root + "/src/cold_sub/package.json":            `{"name":"cold-sub-pkg","type":"module"}`,
		root + "/node_modules/shared-dep/package.json": `{"name":"shared-dep","version":"1.0.0","types":"index.d.ts"}`,
		root + "/node_modules/shared-dep/index.d.ts":   `export declare const shared: number;`,
		root + "/node_modules/cold-dep/package.json":   `{"name":"cold-dep","version":"1.0.0","types":"index.d.ts"}`,
		root + "/node_modules/cold-dep/index.d.ts":     `export declare const cold: number;`,
		root + "/src/batch0_a.ts": fmt.Sprintf(
			"import { shared } from 'shared-dep';\nexport const markers = [%q, %q, %q, %q, shared];\n",
			coldSpecMarker, coldContainingMarker, coldDirMarker, padding,
		),
		root + "/src/batch0_b.ts": fmt.Sprintf("import { markers } from './batch0_a';\nexport const b = [%q, markers];\n", padding),
		root + "/src/batch1_a.ts": fmt.Sprintf("import { shared } from 'shared-dep';\nexport const c = [%q, shared];\n", padding),
	}

	baseOverlay := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	// Wrap with countingReadFS-style clone so the overlay map does not pin sf.Text().
	countingFS := &probeCountingFS{FS: &countingReadFS{FS: baseOverlay}, recordPaths: true}
	host := hostfs.CreateCompilerHost(root, countingFS)
	opts := lintprogram.SourceOnlyCompilerOptions()

	// Validation error paths.
	if _, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		CurrentDirectory: root,
		CompilerOptions:  opts,
	}); err == nil {
		t.Fatal("expected error for nil FS")
	}
	if _, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               nonComparableFS{FS: countingFS, tags: []string{"x"}},
		CurrentDirectory: root,
		CompilerOptions:  opts,
	}); err == nil {
		t.Fatal("expected error for non-comparable FS")
	}
	if _, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               countingFS,
		CurrentDirectory: root,
	}); err == nil {
		t.Fatal("expected error for nil CompilerOptions")
	}
	if _, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               countingFS,
		CurrentDirectory: "relative/dir",
		CompilerOptions:  opts,
	}); err == nil {
		t.Fatal("expected error for relative CurrentDirectory")
	}
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/src/batch0_a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SharedResolver:   &lintprogram.SharedResolver{},
	}); err == nil {
		t.Fatal("expected error for uninitialized &SharedResolver{}")
	}

	// Mutating caller's CompilerOptions after NewSharedResolver must not mutate
	// the resolver's stored options or bypass CompilerOptions.Equals via pointer identity.
	mutableOpts := lintprogram.SourceOnlyCompilerOptions()
	isolatedShared, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               countingFS,
		CurrentDirectory: root,
		CompilerOptions:  mutableOpts,
	})
	if err != nil {
		t.Fatalf("NewSharedResolver(mutableOpts): %v", err)
	}
	mutableOpts.Module = core.ModuleKindCommonJS
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/src/batch0_a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  mutableOpts,
		SharedResolver:   isolatedShared,
	}); err == nil {
		t.Fatal("expected error after mutating caller CompilerOptions passed to NewSharedResolver")
	}

	shared, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               countingFS,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	})
	if err != nil {
		t.Fatalf("NewSharedResolver: %v", err)
	}

	// Mismatched FS, CurrentDirectory, CompilerOptions, and Universe+SharedResolver must be rejected.
	otherFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/src/batch0_a.ts"},
		Host:             hostfs.CreateCompilerHost(root, otherFS),
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SharedResolver:   shared,
	}); err == nil {
		t.Fatal("expected error for mismatched FS")
	}
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/src/batch0_a.ts"},
		Host:             host,
		CurrentDirectory: "/other-dir",
		CompilerOptions:  opts,
		SharedResolver:   shared,
	}); err == nil {
		t.Fatal("expected error for mismatched CurrentDirectory")
	}
	otherOpts := lintprogram.SourceOnlyCompilerOptions()
	otherOpts.Module = core.ModuleKindCommonJS
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/src/batch0_a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  otherOpts,
		SharedResolver:   shared,
	}); err == nil {
		t.Fatal("expected error for mismatched CompilerOptions")
	}
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{root + "/src/batch0_a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{root + "/src/batch0_a.ts"},
		Universe:       universe,
		SharedResolver: shared,
		SingleThreaded: true,
	}); err == nil {
		t.Fatal("expected error when combining Universe and SharedResolver")
	}

	// Phase 1: load Batch 0 with SharedResolver, resolve its imports and cold
	// ResolveModuleName / NearestPackageJSONDirectory paths sliced directly from
	// sf.Text() (populating both packageJsonInfoCache and moduleResolutionCache),
	// then drop Batch 0.
	batch0ASTs, batch0Texts := func() ([]weak.Pointer[ast.SourceFile], []weak.Pointer[byte]) {
		countingFS.reset()
		batch0, batchErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:        []string{root + "/src/batch0_a.ts", root + "/src/batch0_b.ts"},
			Host:                 host,
			CurrentDirectory:     root,
			CompilerOptions:      opts,
			SharedResolver:       shared,
			SingleThreaded:       true,
			LazyModuleResolution: true,
		})
		if batchErr != nil {
			t.Fatalf("batch 0 NewFromRoots: %v", batchErr)
		}
		if countingFS.pkgJSONReads.Load() == 0 {
			t.Fatal("expected batch 0 to read package.json at least once")
		}
		sf0 := batch0.GetSourceFile(root + "/src/batch0_a.ts")
		imp := sf0.Imports()[0]
		mode := batch0.GetModeForUsageLocation(sf0, imp)
		res := batch0.GetResolvedModule(sf0, imp.Text(), mode)
		if res == nil || !res.IsResolved() || res.ResolvedFileName.AsString() != root+"/node_modules/shared-dep/index.d.ts" {
			t.Fatalf("batch 0 resolved shared-dep = %+v", res)
		}
		// Slice specifier, containing path, and package-scope directory directly
		// out of sf0.Text() so any missing strings.Clone pins the 64 KiB buffer.
		text := sf0.Text()
		sliceFromText := func(needle string) string {
			idx := strings.Index(text, needle)
			if idx < 0 {
				t.Fatalf("missing marker %q in sf0.Text()", needle)
			}
			return text[idx : idx+len(needle)]
		}
		coldSpec := sliceFromText(coldSpecMarker)
		coldContaining := sliceFromText(coldContainingMarker)
		coldDir := sliceFromText(coldDirMarker)
		if direct := batch0.ResolveModuleName(coldSpec, coldContaining, mode); direct == nil || !direct.IsResolved() ||
			direct.ResolvedFileName.AsString() != root+"/node_modules/cold-dep/index.d.ts" {
			t.Fatalf("batch 0 cold ResolveModuleName(cold-dep) = %+v", direct)
		}
		if pkgDir := batch0.NearestPackageJSONDirectory(coldDir); pkgDir != coldDirMarker {
			t.Fatalf("batch 0 cold NearestPackageJSONDirectory(%q) = %q, want %q", coldDirMarker, pkgDir, coldDirMarker)
		}

		var astRefs []weak.Pointer[ast.SourceFile]
		var textRefs []weak.Pointer[byte]
		for _, sf := range batch0.SourceFiles() {
			astRefs = append(astRefs, weak.Make(sf))
			textRefs = append(textRefs, weak.Make(unsafe.StringData(sf.Text())))
		}
		return astRefs, textRefs
	}()

	// All Batch 0 ASTs AND 64 KiB source text buffers must be reclaimed while
	// SharedResolver remains alive!
	deadline := time.Now().Add(5 * time.Second)
	for {
		liveASTs, liveTexts := 0, 0
		for _, ref := range batch0ASTs {
			if ref.Value() != nil {
				liveASTs++
			}
		}
		for _, ref := range batch0Texts {
			if ref.Value() != nil {
				liveTexts++
			}
		}
		if liveASTs == 0 && liveTexts == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("SharedResolver pinned batch 0 memory across GC: liveASTs=%d/%d liveTexts=%d/%d",
				liveASTs, len(batch0ASTs), liveTexts, len(batch0Texts))
		}
		runtime.GC()
		runtime.Gosched()
	}

	// Phase 2: load Batch 1 in the same directory using the SAME SharedResolver.
	// It must perform ZERO package.json reads during construction and ZERO
	// node_modules probes when resolving 'shared-dep'!
	countingFS.reset()
	batch1, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:        []string{root + "/src/batch1_a.ts"},
		Host:                 host,
		CurrentDirectory:     root,
		CompilerOptions:      opts,
		SharedResolver:       shared,
		SingleThreaded:       true,
		LazyModuleResolution: true,
	})
	if err != nil {
		t.Fatalf("batch 1 NewFromRoots: %v", err)
	}
	if reads := countingFS.pkgJSONReads.Load(); reads != 0 {
		t.Fatalf("batch 1 re-read package.json %d times despite SharedResolver", reads)
	}
	countingFS.reset()
	sf1 := batch1.GetSourceFile(root + "/src/batch1_a.ts")
	imp1 := sf1.Imports()[0]
	res1 := batch1.GetResolvedModule(sf1, imp1.Text(), batch1.GetModeForUsageLocation(sf1, imp1))
	if res1 == nil || !res1.IsResolved() || res1.ResolvedFileName.AsString() != root+"/node_modules/shared-dep/index.d.ts" {
		t.Fatalf("batch 1 resolved shared-dep = %+v", res1)
	}
	if probes := countingFS.totalProbes(); probes != 0 {
		t.Fatalf("batch 1 resolution of cached shared-dep caused %d VFS probes (paths=%v), want 0",
			probes, countingFS.snapshotProbedPaths())
	}
	runtime.KeepAlive(shared)
}

func TestSharedResolverDetectsInPlaceModuleSuffixesMutation(t *testing.T) {
	t.Parallel()

	const root = "/review-suffix"
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		root + "/a.ts":       "import './dep';",
		root + "/b.ts":       "import './dep';",
		root + "/dep.ios.ts": "export {};",
		root + "/dep.web.ts": "export {};",
	})
	host := hostfs.CreateCompilerHost(root, fsys)
	options := lintprogram.SourceOnlyCompilerOptions()
	options.ModuleSuffixes = []string{".ios", ""}
	shared, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               fsys,
		CurrentDirectory: root,
		CompilerOptions:  options,
	})
	if err != nil {
		t.Fatal(err)
	}
	load := func(name string, resolver *lintprogram.SharedResolver) (string, error) {
		p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:    []string{root + "/" + name},
			Host:             host,
			CurrentDirectory: root,
			CompilerOptions:  options,
			SharedResolver:   resolver,
			SingleThreaded:   true,
		})
		if err != nil {
			return "", err
		}
		sf := p.GetSourceFile(root + "/" + name)
		res := p.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
		if res == nil || !res.IsResolved() {
			t.Fatalf("missing resolution for %s", name)
		}
		return res.ResolvedFileName.AsString(), nil
	}
	if got, err := load("a.ts", shared); err != nil || got != root+"/dep.ios.ts" {
		t.Fatalf("initial %q, %v", got, err)
	}
	options.ModuleSuffixes[0] = ".web"
	fresh, err := load("b.ts", nil)
	if err != nil || fresh != root+"/dep.web.ts" {
		t.Fatalf("control failed %q, %v", fresh, err)
	}
	if got, err := load("b.ts", shared); err == nil {
		t.Fatalf("mutated ModuleSuffixes accepted: shared resolved %q, fresh resolved %q", got, fresh)
	}

	// Verify in-place mutation of all other slice/map/pointer CompilerOptions fields is also detected.
	newRichOptions := func() *core.CompilerOptions {
		o := lintprogram.SourceOnlyCompilerOptions()
		o.CustomConditions = []string{"cond-a"}
		o.Lib = []string{"es2020"}
		o.ModuleSuffixes = []string{".ios", ""}
		o.Plugins = []core.PluginImport{{Name: "plugin-a"}}
		o.RootDirs = []tspath.RootedDirectoryPath{tspath.RootedDirectoryPathFromNormalized(root + "/r1")}
		o.TypeRoots = []tspath.RootedDirectoryPath{tspath.RootedDirectoryPathFromNormalized(root + "/tr1")}
		o.Types = []string{"node"}
		paths := &collections.OrderedMap[string, []string]{}
		paths.Set("@app/*", []string{"./src/*"})
		o.Paths = paths
		depth := 2
		o.MaxNodeModuleJsDepth = &depth
		checkers := 1
		o.Checkers = &checkers
		return o
	}
	mutations := []struct {
		name   string
		mutate func(*core.CompilerOptions)
	}{
		{name: "CustomConditions", mutate: func(o *core.CompilerOptions) { o.CustomConditions[0] = "cond-b" }},
		{name: "Lib", mutate: func(o *core.CompilerOptions) { o.Lib[0] = "es2022" }},
		{name: "ModuleSuffixes", mutate: func(o *core.CompilerOptions) { o.ModuleSuffixes[0] = ".web" }},
		{name: "Plugins", mutate: func(o *core.CompilerOptions) { o.Plugins[0].Name = "plugin-b" }},
		{name: "RootDirs", mutate: func(o *core.CompilerOptions) { o.RootDirs[0] = tspath.RootedDirectoryPathFromNormalized(root + "/r2") }},
		{name: "TypeRoots", mutate: func(o *core.CompilerOptions) {
			o.TypeRoots[0] = tspath.RootedDirectoryPathFromNormalized(root + "/tr2")
		}},
		{name: "Types", mutate: func(o *core.CompilerOptions) { o.Types[0] = "jest" }},
		{name: "PathsSliceElement", mutate: func(o *core.CompilerOptions) {
			v, _ := o.Paths.Get("@app/*")
			v[0] = "./other/*"
		}},
		{name: "PathsMapEntry", mutate: func(o *core.CompilerOptions) { o.Paths.Set("@extra/*", []string{"./extra/*"}) }},
		{name: "MaxNodeModuleJsDepth", mutate: func(o *core.CompilerOptions) { *o.MaxNodeModuleJsDepth = 5 }},
		{name: "Checkers", mutate: func(o *core.CompilerOptions) { *o.Checkers = 4 }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := newRichOptions()
			sr, srErr := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
				FS:               fsys,
				CurrentDirectory: root,
				CompilerOptions:  opts,
			})
			if srErr != nil {
				t.Fatalf("NewSharedResolver: %v", srErr)
			}
			tc.mutate(opts)
			if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:    []string{root + "/a.ts"},
				Host:             host,
				CurrentDirectory: root,
				CompilerOptions:  opts,
				SharedResolver:   sr,
				SingleThreaded:   true,
			}); err == nil {
				t.Fatalf("expected NewFromRoots to reject SharedResolver after in-place %s mutation", tc.name)
			}
		})
	}
}

func TestSharedResolverRejectsWrappedNonComparableFS(t *testing.T) {
	t.Parallel()

	const root = "/review-wrapper"
	base := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{root + "/a.ts": "export {};"})
	wrapped := struct{ vfs.FS }{nonComparableFS{FS: base, tags: []string{"x"}}}
	host := hostfs.CreateCompilerHost(root, wrapped)
	opts := lintprogram.SourceOnlyCompilerOptions()
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	}); err != nil {
		t.Fatalf("control failed: %v", err)
	}
	if _, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               wrapped,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	}); err == nil {
		t.Fatal("expected NewSharedResolver to reject struct-wrapped non-comparable FS")
	}

	// Also verify comparing a comparable SharedResolver against a wrapped non-comparable FS never panics.
	validShared, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               base,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	})
	if err != nil {
		t.Fatalf("NewSharedResolver(base): %v", err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("comparing wrapped non-comparable FS panicked: %v", r)
		}
	}()
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{root + "/a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SharedResolver:   validShared,
	}); err == nil {
		t.Fatal("expected NewFromRoots to reject mismatched wrapped non-comparable FS")
	}

	// Verify RootUniverse host comparison against a wrapped non-comparable host also never panics.
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{root + "/a.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{root + "/a.ts"},
		Host:           host,
		Universe:       universe,
		SingleThreaded: true,
	}); err == nil {
		t.Log("accepted or rejected without panic")
	}
}

func TestPublishedProgramResolutionIsolatedFromLaterGeneration(t *testing.T) {
	t.Parallel()

	resolve := func(t *testing.T, p *lintprogram.Program, aPath string) string {
		t.Helper()
		sf := p.GetSourceFile(aPath)
		if sf == nil || len(sf.Imports()) != 1 {
			t.Fatal("bad fixture")
		}
		res := p.GetResolvedModuleFromModuleSpecifier(sf, sf.Imports()[0])
		if res == nil || !res.IsResolved() {
			return "unresolved"
		}
		return res.ResolvedFileName.AsString()
	}

	for _, tc := range []struct {
		name               string
		invalidateBeforeWr bool
		externalDiskWrite  bool
	}{
		{name: "session_write_then_invalidate"},
		{name: "invalidate_then_session_write", invalidateBeforeWr: true},
		{name: "external_os_write_then_invalidate", externalDiskWrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := tspath.NormalizePath(t.TempDir())
			session := loader.NewSession(projectfs.NewCachedDiskFS())
			write := func(name, body string) string {
				path := tspath.ResolvePath(root, name)
				if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(path), body); err != nil {
					t.Fatal(err)
				}
				return path
			}
			a := write("a.ts", "import './dep';")
			dep := write("dep.js", "export const v = 1;")
			roots := []string{a, dep}
			opts := lintprogram.SourceOnlyCompilerOptions()
			host := hostfs.CreateCompilerHost(root, session.FS())
			raw, err := hostfs.CreateProgramFromOptions(true, opts, roots, host)
			if err != nil {
				t.Fatal(err)
			}
			fromBound := func() *lintprogram.Program {
				p, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			fromRoots := func() *lintprogram.Program {
				p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames:   roots,
					Host:            host,
					CompilerOptions: opts,
					SingleThreaded:  true,
				})
				if err != nil {
					t.Fatal(err)
				}
				return p
			}

			rawProgram := lintprogram.NewFromCompiler(raw)
			early, late := fromBound(), fromBound()
			rootEarly, rootLate := fromRoots(), fromRoots()
			if resolve(t, rawProgram, a) != dep || resolve(t, early, a) != dep || resolve(t, rootEarly, a) != dep {
				t.Fatalf("pre-write raw=%s bound=%s roots=%s expected %s",
					resolve(t, rawProgram, a), resolve(t, early, a), resolve(t, rootEarly, a), dep)
			}

			switch {
			case tc.externalDiskWrite:
				depTS := tspath.ResolvePath(root, "dep.ts")
				if err := os.WriteFile(filepath.FromSlash(depTS), []byte("export const v = 2;"), 0o600); err != nil {
					t.Fatal(err)
				}
				session.InvalidateSourceSnapshots()
			case tc.invalidateBeforeWr:
				session.InvalidateSourceSnapshots()
				write("dep.ts", "export const v = 2;")
			default:
				write("dep.ts", "export const v = 2;")
				session.InvalidateSourceSnapshots()
			}

			if resolve(t, rawProgram, a) != dep || resolve(t, early, a) != dep || resolve(t, rootEarly, a) != dep {
				t.Fatal("pre-warmed results changed")
			}
			if got := resolve(t, late, a); got != dep {
				t.Errorf("cold bound query resolved %s instead of %s", got, dep)
			}
			if got := resolve(t, rootLate, a); got != dep {
				t.Errorf("cold root query resolved %s instead of %s", got, dep)
			}
		})
	}
}

func TestNewFromBoundSourcesResolvesLocallyDeclaredAmbientModule(t *testing.T) {
	t.Parallel()

	const root = "/ambient-bound"
	files := map[string]string{
		root + "/node_modules/dep/package.json": `{"name":"dep","version":"1.0.0","main":"index.js"}`,
		root + "/node_modules/dep/index.js":     "export const value = 1;\n",
		root + "/src/main.ts":                   "declare module 'dep';\nvoid import('dep');\n",
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fs)
	opts := lintprogram.SourceOnlyCompilerOptions()
	mainPath := root + "/src/main.ts"
	depPath := root + "/node_modules/dep/index.js"

	raw, err := hostfs.CreateProgramFromOptions(true, opts, []string{mainPath}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	rawSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(mainPath))
	if rawSF == nil || len(rawSF.Imports()) != 1 {
		t.Fatalf("unexpected raw source file: %+v", rawSF)
	}
	rawMode := raw.GetModeForUsageLocation(rawSF, rawSF.Imports()[0])
	// TypeScript records an empty result for locally declared ambient modules.
	if rawRes := raw.GetResolvedModule(rawSF, "dep", rawMode); rawRes != nil && rawRes.IsResolved() {
		t.Fatalf("expected raw compiler Program to leave locally declared ambient module unresolved, got %+v", rawRes)
	}

	boundProg, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	rootProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{mainPath},
		Host:            host,
		CompilerOptions: opts,
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	// NewFromBoundSources must not mutate raw's recorded module map.
	if rawRes := raw.GetResolvedModule(rawSF, "dep", rawMode); rawRes != nil && rawRes.IsResolved() {
		t.Fatalf("NewFromBoundSources mutated raw compiler Program's resolved map: %+v", rawRes)
	}

	for name, prog := range map[string]*lintprogram.Program{"bound": boundProg, "roots": rootProg} {
		sf := prog.GetSourceFile(mainPath)
		if sf == nil || len(sf.Imports()) != 1 {
			t.Fatalf("%s: missing source file or import", name)
		}
		imp := sf.Imports()[0]
		mode := prog.GetModeForUsageLocation(sf, imp)
		res := prog.GetResolvedModule(sf, "dep", mode)
		if res == nil || !res.IsResolved() || res.ResolvedFileName.AsString() != depPath {
			t.Fatalf("%s GetResolvedModule('dep') = %+v, want %q", name, res, depPath)
		}
		resolvedPath, _, ok := prog.ResolveModule(sf, modules.SourceFromSpecifier(imp))
		if !ok || resolvedPath != depPath {
			t.Fatalf("%s ResolveModule('dep') = (%q, %v), want (%q, true)", name, resolvedPath, ok, depPath)
		}
		byName := prog.ResolveModuleName("dep", mainPath, mode)
		if byName == nil || !byName.IsResolved() || byName.ResolvedFileName.AsString() != depPath {
			t.Fatalf("%s ResolveModuleName('dep') = %+v, want %q", name, byName, depPath)
		}
	}
}

func TestNewFromBoundSourcesConsistentResolveModuleNameAfterDiskWrite(t *testing.T) {
	t.Parallel()

	root := tspath.NormalizePath(t.TempDir())
	session := loader.NewSession(projectfs.NewCachedDiskFS())
	write := func(rel, body string) string {
		t.Helper()
		full := tspath.ResolvePath(root, rel)
		if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(full), body); err != nil {
			t.Fatalf("WriteFile(%s): %v", rel, err)
		}
		return full
	}
	mainPath := write("main.ts", "import './dep';\n")
	otherPath := write("other.ts", "import './dep?raw';\n")
	depJS := write("dep.js", "export const v = 1;\n")

	countingFS := &probeCountingFS{FS: session.FS(), recordPaths: true}
	host := hostfs.CreateCompilerHost(root, countingFS)
	opts := lintprogram.SourceOnlyCompilerOptions()
	raw, err := hostfs.CreateProgramFromOptions(true, opts, []string{mainPath, otherPath}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	countingFS.reset()
	boundProg, err := lintprogram.NewFromBoundSources(raw, raw.SourceFiles())
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	if probes := countingFS.totalProbes(); probes != 0 {
		t.Fatalf("NewFromBoundSources probed VFS %d times: %v", probes, countingFS.snapshotProbedPaths())
	}

	// Mutate disk after publication and invalidate snapshots.
	write("dep.ts", "export const v = 2;\n")
	session.InvalidateSourceSnapshots()

	countingFS.reset()
	mainSF := boundProg.GetSourceFile(mainPath)
	otherSF := boundProg.GetSourceFile(otherPath)
	if mainSF == nil || len(mainSF.Imports()) != 1 || otherSF == nil || len(otherSF.Imports()) != 1 {
		t.Fatalf("missing source files/imports: main=%v other=%v", mainSF, otherSF)
	}
	mode := boundProg.GetModeForUsageLocation(mainSF, mainSF.Imports()[0])

	// All three lookup entrypoints on the published Program must consistently
	// return dep.js from the compiler's recorded generation without probing disk.
	gotRecorded := boundProg.GetResolvedModule(mainSF, "./dep", mode)
	if gotRecorded == nil || gotRecorded.ResolvedFileName.AsString() != depJS {
		t.Fatalf("GetResolvedModule(./dep) = %+v, want %q", gotRecorded, depJS)
	}
	gotByNameMain := boundProg.ResolveModuleName("./dep", mainPath, mode)
	if gotByNameMain == nil || gotByNameMain.ResolvedFileName.AsString() != depJS {
		t.Fatalf("ResolveModuleName(./dep, main.ts) = %+v, want %q", gotByNameMain, depJS)
	}
	gotByNameOther := boundProg.ResolveModuleName("./dep", otherPath, mode)
	if gotByNameOther == nil || gotByNameOther.ResolvedFileName.AsString() != depJS {
		t.Fatalf("ResolveModuleName(./dep, other.ts) = %+v, want %q", gotByNameOther, depJS)
	}
	gotAtOther, _, ok := boundProg.ResolveModuleNameAt(otherSF, "./dep", modules.SourceFromSpecifier(otherSF.Imports()[0]))
	if !ok || gotAtOther != depJS {
		t.Fatalf("ResolveModuleNameAt(other.ts, ./dep) = (%q, %v), want (%q, true)", gotAtOther, ok, depJS)
	}
	if probes := countingFS.totalProbes(); probes != 0 {
		t.Fatalf("recorded lookups probed VFS %d times: %v", probes, countingFS.snapshotProbedPaths())
	}
}

func TestNewFromBoundSourcesAmbientPlaceholderReusesSiblingCompilerResolution(t *testing.T) {
	t.Parallel()

	orders := []struct {
		name        string
		selectFiles func(normalSF, ambientSF *ast.SourceFile) []*ast.SourceFile
	}{
		{
			name: "normal_first",
			selectFiles: func(normalSF, ambientSF *ast.SourceFile) []*ast.SourceFile {
				return []*ast.SourceFile{normalSF, ambientSF}
			},
		},
		{
			name: "ambient_first",
			selectFiles: func(normalSF, ambientSF *ast.SourceFile) []*ast.SourceFile {
				return []*ast.SourceFile{ambientSF, normalSF}
			},
		},
		{
			name:        "ambient_subset_only",
			selectFiles: func(_, ambientSF *ast.SourceFile) []*ast.SourceFile { return []*ast.SourceFile{ambientSF} },
		},
	}
	for _, tc := range orders {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rawDir := t.TempDir()
			if evalDir, err := filepath.EvalSymlinks(rawDir); err == nil {
				rawDir = evalDir
			}
			root := tspath.NormalizePath(rawDir)
			session := loader.NewSession(projectfs.NewCachedDiskFS())
			write := func(rel, body string) string {
				t.Helper()
				full := tspath.ResolvePath(root, rel)
				if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(full), body); err != nil {
					t.Fatalf("WriteFile(%s): %v", rel, err)
				}
				return full
			}

			write("node_modules/dep/package.json", `{"name":"dep","version":"1.0.0","main":"index.js"}`)
			depJS := write("node_modules/dep/index.js", "export const v = 1;\n")
			normalPath := write("src/normal.ts", "void import('dep');\n")
			ambientPath := write("src/ambient.ts", "declare module 'dep';\nvoid import('dep');\n")

			countingFS := &probeCountingFS{FS: session.FS(), recordPaths: true}
			host := hostfs.CreateCompilerHost(root, countingFS)
			opts := lintprogram.SourceOnlyCompilerOptions()
			raw, err := hostfs.CreateProgramFromOptions(true, opts, []string{normalPath, ambientPath}, host)
			if err != nil {
				t.Fatalf("CreateProgramFromOptions: %v", err)
			}

			normalSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(normalPath))
			ambientSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(ambientPath))
			if normalSF == nil || ambientSF == nil || len(normalSF.Imports()) != 1 || len(ambientSF.Imports()) != 1 {
				t.Fatalf("unexpected raw source files: normal=%v ambient=%v", normalSF, ambientSF)
			}
			rawMode := raw.GetModeForUsageLocation(ambientSF, ambientSF.Imports()[0])
			if rawRes := raw.GetResolvedModule(ambientSF, "dep", rawMode); rawRes != nil && rawRes.IsResolved() {
				t.Fatalf("expected raw ambient.ts to hold an unresolved placeholder, got %+v", rawRes)
			}

			// Create node_modules/dep/index.ts AFTER compiler program creation and BEFORE NewFromBoundSources.
			write("node_modules/dep/index.ts", "export const v = 2;\n")
			session.InvalidateSourceSnapshots()

			files := tc.selectFiles(normalSF, ambientSF)
			countingFS.reset()
			boundProg, buildErr := lintprogram.NewFromBoundSources(raw, files)
			if buildErr != nil {
				t.Fatalf("NewFromBoundSources(%s): %v", tc.name, buildErr)
			}
			if probes := countingFS.totalProbes(); probes != 0 {
				t.Fatalf("NewFromBoundSources(%s) probed live VFS %d times: %v", tc.name, probes, countingFS.snapshotProbedPaths())
			}

			// Raw compiler map for ambient.ts must remain unchanged.
			if rawRes := raw.GetResolvedModule(ambientSF, "dep", rawMode); rawRes != nil && rawRes.IsResolved() {
				t.Fatalf("NewFromBoundSources(%s) mutated raw compiler map: %+v", tc.name, rawRes)
			}

			for _, sf := range files {
				filePath := sf.FileName().AsString()
				mode := boundProg.GetModeForUsageLocation(sf, sf.Imports()[0])
				gotResolved := boundProg.GetResolvedModule(sf, "dep", mode)
				if gotResolved == nil || !gotResolved.IsResolved() || gotResolved.ResolvedFileName.AsString() != depJS {
					t.Fatalf("%s GetResolvedModule(%s, 'dep') = %+v, want %q", tc.name, filePath, gotResolved, depJS)
				}
				gotByName := boundProg.ResolveModuleName("dep", filePath, mode)
				if gotByName == nil || !gotByName.IsResolved() || gotByName.ResolvedFileName.AsString() != depJS {
					t.Fatalf("%s ResolveModuleName('dep', %s) = %+v, want %q", tc.name, filePath, gotByName, depJS)
				}
			}
			if probes := countingFS.totalProbes(); probes != 0 {
				t.Fatalf("%s queries probed VFS %d times: %v", tc.name, probes, countingFS.snapshotProbedPaths())
			}
		})
	}
}

func TestNewFromBoundSourcesCapturesSourcePhaseImport(t *testing.T) {
	t.Parallel()

	makePlan := func(dir string, paths ...string) target.Plan {
		files := make([]target.File, 0, len(paths))
		for _, p := range paths {
			files = append(files, target.File{
				PathIdentity:    rslintconfig.PathIdentity{Path: p, CanonicalPath: p},
				ConfigDirectory: dir,
			})
		}
		return target.Plan{Files: files}
	}

	findSpecifier := func(t *testing.T, sf *ast.SourceFile, want string) *ast.StringLiteralLike {
		t.Helper()
		for _, imp := range sf.Imports() {
			if imp.Text() == want {
				return imp
			}
		}
		t.Fatalf("specifier %q not found in %s", want, sf.FileName())
		return nil
	}

	cases := []struct {
		name        string
		mainContent string
		extraFiles  map[string]string
	}{
		{
			name:        "source_phase_only",
			mainContent: "import source mod from './dep.wasm';\nexport { mod };\n",
		},
		{
			name:        "source_phase_with_ordinary_import",
			mainContent: "import { x } from './other';\nimport source mod from './dep.wasm';\nexport const out = [x, mod];\n",
			extraFiles:  map[string]string{"other.ts": "export const x = 1;\n"},
		},
		{
			name:        "source_phase_dynamic_call",
			mainContent: "export const p = import.source('./dep.wasm');\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/unresolved_before_write", func(t *testing.T) {
			t.Parallel()

			rawDir := t.TempDir()
			if evalDir, err := filepath.EvalSymlinks(rawDir); err == nil {
				rawDir = evalDir
			}
			root := tspath.NormalizePath(rawDir)
			session := loader.NewSession(projectfs.NewCachedDiskFS())
			write := func(rel, body string) string {
				t.Helper()
				full := tspath.ResolvePath(root, rel)
				if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(full), body); err != nil {
					t.Fatalf("WriteFile(%s): %v", rel, err)
				}
				return full
			}

			mainPath := write("main.ts", tc.mainContent)
			rootPaths := []string{mainPath}
			for rel, body := range tc.extraFiles {
				rootPaths = append(rootPaths, write(rel, body))
			}
			plan := makePlan(root, rootPaths...)

			apiBinding, err := session.LoadAPI(loader.ProjectSet{}, plan, root, true)
			if err != nil || len(apiBinding.Programs) != 1 {
				t.Fatalf("LoadAPI: programs=%d err=%v", len(apiBinding.Programs), err)
			}
			cliBinding, err := session.LoadCLI(loader.ProjectSet{}, plan, root, true)
			if err != nil || len(cliBinding.Programs) != 1 {
				t.Fatalf("LoadCLI: programs=%d err=%v", len(cliBinding.Programs), err)
			}

			// Create dep.d.wasm.ts after LoadAPI/LoadCLI return and invalidate snapshots.
			write("dep.d.wasm.ts", "declare const mod: WebAssembly.Module;\nexport default mod;\n")
			session.InvalidateSourceSnapshots()

			for label, prog := range map[string]*lintprogram.Program{
				"LoadAPI": apiBinding.Programs[0],
				"LoadCLI": cliBinding.Programs[0],
			} {
				sf := prog.GetSourceFile(mainPath)
				if sf == nil {
					t.Fatalf("%s: missing %s", label, mainPath)
				}
				spec := findSpecifier(t, sf, "./dep.wasm")
				mode := prog.GetModeForUsageLocation(sf, spec)

				if resolvedPath, _, ok := prog.ResolveModule(sf, modules.SourceFromSpecifier(spec)); ok || resolvedPath != "" {
					t.Fatalf("%s ResolveModule('./dep.wasm') after write = (%q, %v), want unresolved", label, resolvedPath, ok)
				}
				if target := prog.ResolveModuleTarget(sf, modules.SourceFromSpecifier(spec)); target.Resolved {
					t.Fatalf("%s ResolveModuleTarget('./dep.wasm') after write = %+v, want unresolved", label, target)
				}
				if cached := prog.GetResolvedModule(sf, "./dep.wasm", mode); cached == nil || cached.IsResolved() {
					t.Fatalf("%s GetResolvedModule('./dep.wasm') after write = %+v, want non-nil unresolved", label, cached)
				}
				if byName := prog.ResolveModuleName("./dep.wasm", mainPath, mode); byName == nil || byName.IsResolved() {
					t.Fatalf("%s ResolveModuleName('./dep.wasm') after write = %+v, want non-nil unresolved", label, byName)
				}
			}
		})

		t.Run(tc.name+"/resolved_before_removal", func(t *testing.T) {
			t.Parallel()

			rawDir := t.TempDir()
			if evalDir, err := filepath.EvalSymlinks(rawDir); err == nil {
				rawDir = evalDir
			}
			root := tspath.NormalizePath(rawDir)
			session := loader.NewSession(projectfs.NewCachedDiskFS())
			write := func(rel, body string) string {
				t.Helper()
				full := tspath.ResolvePath(root, rel)
				if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(full), body); err != nil {
					t.Fatalf("WriteFile(%s): %v", rel, err)
				}
				return full
			}

			depDts := write("dep.d.wasm.ts", "declare const mod: WebAssembly.Module;\nexport default mod;\n")
			mainPath := write("main.ts", tc.mainContent)
			rootPaths := []string{mainPath}
			for rel, body := range tc.extraFiles {
				rootPaths = append(rootPaths, write(rel, body))
			}
			plan := makePlan(root, rootPaths...)

			apiBinding, err := session.LoadAPI(loader.ProjectSet{}, plan, root, true)
			if err != nil || len(apiBinding.Programs) != 1 {
				t.Fatalf("LoadAPI: programs=%d err=%v", len(apiBinding.Programs), err)
			}
			cliBinding, err := session.LoadCLI(loader.ProjectSet{}, plan, root, true)
			if err != nil || len(cliBinding.Programs) != 1 {
				t.Fatalf("LoadCLI: programs=%d err=%v", len(cliBinding.Programs), err)
			}

			// Remove dep.d.wasm.ts after LoadAPI/LoadCLI return and invalidate snapshots.
			if err := session.FS().Remove(tspath.RootedPathFromAbsolute(depDts)); err != nil {
				t.Fatalf("Remove(dep.d.wasm.ts): %v", err)
			}
			session.InvalidateSourceSnapshots()

			for label, prog := range map[string]*lintprogram.Program{
				"LoadAPI": apiBinding.Programs[0],
				"LoadCLI": cliBinding.Programs[0],
			} {
				sf := prog.GetSourceFile(mainPath)
				if sf == nil {
					t.Fatalf("%s: missing %s", label, mainPath)
				}
				spec := findSpecifier(t, sf, "./dep.wasm")
				mode := prog.GetModeForUsageLocation(sf, spec)

				if resolvedPath, _, ok := prog.ResolveModule(sf, modules.SourceFromSpecifier(spec)); !ok || resolvedPath != depDts {
					t.Fatalf("%s ResolveModule('./dep.wasm') after removal = (%q, %v), want %q", label, resolvedPath, ok, depDts)
				}
				if cached := prog.GetResolvedModule(sf, "./dep.wasm", mode); cached == nil || !cached.IsResolved() || cached.ResolvedFileName.AsString() != depDts {
					t.Fatalf("%s GetResolvedModule('./dep.wasm') after removal = %+v, want %q", label, cached, depDts)
				}
				if byName := prog.ResolveModuleName("./dep.wasm", mainPath, mode); byName == nil || !byName.IsResolved() || byName.ResolvedFileName.AsString() != depDts {
					t.Fatalf("%s ResolveModuleName('./dep.wasm') after removal = %+v, want %q", label, byName, depDts)
				}
			}
		})
	}

	// Verify NewFromBoundSources does not mutate the raw compiler map when capturing a source-phase import,
	// and reuses a sibling file's compiler lookup regardless of file order.
	t.Run("does_not_mutate_raw_and_reuses_sibling_compiler_lookup", func(t *testing.T) {
		t.Parallel()

		rawDir := t.TempDir()
		if evalDir, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = evalDir
		}
		root := tspath.NormalizePath(rawDir)
		session := loader.NewSession(projectfs.NewCachedDiskFS())
		write := func(rel, body string) string {
			t.Helper()
			full := tspath.ResolvePath(root, rel)
			if err := session.FS().WriteFile(tspath.RootedFilePathFromAbsolute(full), body); err != nil {
				t.Fatalf("WriteFile(%s): %v", rel, err)
			}
			return full
		}

		normalPath := write("normal.ts", "import mod from './dep.wasm';\nexport { mod };\n")
		sourcePath := write("source.ts", "import source mod from './dep.wasm';\nexport { mod };\n")

		countingFS := &probeCountingFS{FS: session.FS(), recordPaths: true}
		host := hostfs.CreateCompilerHost(root, countingFS)
		opts := lintprogram.SourceOnlyCompilerOptions()
		raw, err := hostfs.CreateProgramFromOptions(true, opts, []string{normalPath, sourcePath}, host)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}

		normalSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(normalPath))
		sourceSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(sourcePath))
		rawMode := raw.GetModeForUsageLocation(sourceSF, sourceSF.Imports()[0])
		if rawRes := raw.GetResolvedModule(sourceSF, "./dep.wasm", rawMode); rawRes != nil {
			t.Fatalf("expected raw compiler map to omit source-phase import, got %+v", rawRes)
		}

		// Create dep.d.wasm.ts after compiler finishes and before NewFromBoundSources.
		write("dep.d.wasm.ts", "declare const mod: WebAssembly.Module;\nexport default mod;\n")
		session.InvalidateSourceSnapshots()

		for _, tc := range []struct {
			name  string
			files []*ast.SourceFile
		}{
			{name: "normal_first", files: []*ast.SourceFile{normalSF, sourceSF}},
			{name: "source_first", files: []*ast.SourceFile{sourceSF, normalSF}},
		} {
			countingFS.reset()
			boundProg, buildErr := lintprogram.NewFromBoundSources(raw, tc.files)
			if buildErr != nil {
				t.Fatalf("NewFromBoundSources(%s): %v", tc.name, buildErr)
			}
			if probes := countingFS.totalProbes(); probes != 0 {
				t.Fatalf("%s NewFromBoundSources probed live VFS %d times: %v", tc.name, probes, countingFS.snapshotProbedPaths())
			}
			if rawRes := raw.GetResolvedModule(sourceSF, "./dep.wasm", rawMode); rawRes != nil {
				t.Fatalf("%s mutated raw compiler map: %+v", tc.name, rawRes)
			}
			for _, sf := range tc.files {
				spec := sf.Imports()[0]
				if resolvedPath, _, ok := boundProg.ResolveModule(sf, modules.SourceFromSpecifier(spec)); ok || resolvedPath != "" {
					t.Fatalf("%s ResolveModule(%s) = (%q, %v), want unresolved", tc.name, sf.FileName(), resolvedPath, ok)
				}
				if byName := boundProg.ResolveModuleName("./dep.wasm", sf.FileName().AsString(), rawMode); byName == nil || byName.IsResolved() {
					t.Fatalf("%s ResolveModuleName(%s) = %+v, want non-nil unresolved", tc.name, sf.FileName(), byName)
				}
			}
		}
	})
}

func TestParsedBackendPackageNamesEagerAndLazyParity(t *testing.T) {
	t.Parallel()

	const root = "/pkg-names-parity"
	files := map[string]string{
		root + "/package.json":                      `{"name":"app","version":"1.0.0","type":"module"}`,
		root + "/node_modules/pkg-a/package.json":   `{"name":"pkg-a","version":"1.0.0","types":"index.d.ts"}`,
		root + "/node_modules/pkg-a/index.d.ts":     `export declare const a: number;`,
		root + "/node_modules/pkg-b/package.json":   `{"name":"pkg-b","version":"1.0.0","types":"sub.d.ts"}`,
		root + "/node_modules/pkg-b/sub.d.ts":       `export declare const b: string;`,
		root + "/node_modules/pkg-aug/package.json": `{"name":"pkg-aug","version":"1.0.0","types":"index.d.ts"}`,
		root + "/node_modules/pkg-aug/index.d.ts":   `export interface Aug {}`,
		root + "/no-imports.ts":                     `export const plain = 1;`,
		root + "/entry.ts":                          "import { a } from 'pkg-a';\nimport { b } from 'pkg-b';\nexport const x = [a, b];\n",
		root + "/dup.ts":                            "import { a } from 'pkg-a';\ndeclare module 'pkg-aug' { interface Aug { extra: number; } }\nexport const y = a;\n",
	}
	roots := []string{
		root + "/no-imports.ts",
		root + "/entry.ts",
		root + "/dup.ts",
		root + "/node_modules/pkg-a/index.d.ts",
		root + "/node_modules/pkg-b/sub.d.ts",
		root + "/node_modules/pkg-aug/index.d.ts",
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := lintprogram.SourceOnlyCompilerOptions()

	build := func(lazy bool) *lintprogram.Program {
		t.Helper()
		prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:        roots,
			Host:                 host,
			CurrentDirectory:     root,
			CompilerOptions:      opts,
			LazyModuleResolution: lazy,
			SingleThreaded:       true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(lazy=%v): %v", lazy, err)
		}
		return prog
	}

	// Compare fused PackageNames() against separate PackageNamesForSourceFile +
	// SourceFilePackageNames across both eager and lazy resolution modes.
	var wantEntries []lintprogram.PackageNameEntry
	wantByPath := map[tspath.PathKey][]string{}
	for _, lazy := range []bool{false, true} {
		fusedProg := build(lazy)
		gotByPath, gotEntries := fusedProg.PackageNames()

		sepByFileProg := build(lazy)
		sepByPath := make(map[tspath.PathKey][]string)
		for _, sf := range sepByFileProg.SourceFiles() {
			if names := sepByFileProg.PackageNamesForSourceFile(sf); len(names) > 0 {
				sepByPath[sf.PathKey()] = names
			}
		}
		sepEntriesProg := build(lazy)
		sepEntries := sepEntriesProg.SourceFilePackageNames()

		if !slices.Equal(gotEntries, sepEntries) {
			t.Fatalf("lazy=%v fused entries = %+v, separate entries = %+v", lazy, gotEntries, sepEntries)
		}
		if len(gotByPath) != len(sepByPath) {
			t.Fatalf("lazy=%v fused map = %+v, separate map = %+v", lazy, gotByPath, sepByPath)
		}
		for k, v := range sepByPath {
			if !slices.Equal(gotByPath[k], v) {
				t.Fatalf("lazy=%v map[%s] fused=%v separate=%v", lazy, k, gotByPath[k], v)
			}
		}
		if !lazy {
			wantEntries = gotEntries
			wantByPath = gotByPath
			if len(wantEntries) != 2 || wantEntries[0].Name != "pkg-a/index.d.ts" || wantEntries[1].Name != "pkg-b/sub.d.ts" {
				t.Fatalf("unexpected eager ordered entries: %+v", wantEntries)
			}
			if len(wantByPath) != 3 {
				t.Fatalf("expected 3 package-name targets (2 imports + 1 augmentation), got %+v", wantByPath)
			}
		} else {
			if !slices.Equal(gotEntries, wantEntries) {
				t.Fatalf("lazy vs eager entries mismatch: lazy=%+v eager=%+v", gotEntries, wantEntries)
			}
			if len(gotByPath) != len(wantByPath) {
				t.Fatalf("lazy vs eager map mismatch: lazy=%+v eager=%+v", gotByPath, wantByPath)
			}
			for k, v := range wantByPath {
				if !slices.Equal(gotByPath[k], v) {
					t.Fatalf("lazy vs eager map[%s] mismatch: lazy=%v eager=%v", k, gotByPath[k], v)
				}
			}
		}
	}
}

func TestNewFromRootsSkipBindingInvariantsAndParseCache(t *testing.T) {
	t.Parallel()

	const root = "/skip-binding-invariants"
	files := map[string]string{
		root + "/valid.ts":        "export function greet(name: string) { const msg = `hi ${name}`; return msg; }\n",
		root + "/syntax_err.ts":   "export const broken = ;\n",
		root + "/js_decorator.js": "class C { method(@dec param) { return param; } }\n",
		root + "/jsx_sample.tsx":  "export const el = <div className=\"a\">{1 + 2}</div>;\n",
	}
	roots := []string{
		root + "/valid.ts",
		root + "/syntax_err.ts",
		root + "/js_decorator.js",
		root + "/jsx_sample.tsx",
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := lintprogram.SourceOnlyCompilerOptions()

	t.Run("rejects_universe_with_skip_binding", func(t *testing.T) {
		t.Parallel()
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    roots,
			Host:             host,
			CurrentDirectory: root,
			CompilerOptions:  opts,
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames: roots,
			Universe:      universe,
			SkipBinding:   true,
		}); err == nil {
			t.Fatal("expected error combining Universe and SkipBinding")
		}
	})

	t.Run("skips_binding_preserving_parents_and_syntactic_diagnostics", func(t *testing.T) {
		t.Parallel()
		boundProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:    roots,
			Host:             host,
			CurrentDirectory: root,
			CompilerOptions:  opts,
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(bound): %v", err)
		}
		unboundProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:        roots,
			Host:                 host,
			CurrentDirectory:     root,
			CompilerOptions:      opts,
			LazyModuleResolution: true,
			SkipBinding:          true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(SkipBinding): %v", err)
		}

		collectParentSignature := func(sf *ast.SourceFile) []string {
			var sigs []string
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Parent == nil {
					t.Errorf("%s: node kind %v at [%d,%d) has nil Parent", sf.FileName(), node.Kind, node.Pos(), node.End())
				}
				parentKind := ast.KindUnknown
				if node.Parent != nil {
					parentKind = node.Parent.Kind
				}
				sigs = append(sigs, fmt.Sprintf("%d:%d:%d->%d", node.Kind, node.Pos(), node.End(), parentKind))
				node.ForEachChild(visit)
				return false
			}
			sf.AsNode().ForEachChild(visit)
			return sigs
		}

		ctx := context.Background()
		for _, r := range roots {
			boundSF := boundProg.GetSourceFile(r)
			unboundSF := unboundProg.GetSourceFile(r)
			if boundSF == nil || unboundSF == nil {
				t.Fatalf("missing source file %q", r)
			}
			if !boundSF.IsBound() {
				t.Fatalf("bound %s has IsBound()==false", r)
			}
			if unboundSF.IsBound() {
				t.Fatalf("SkipBinding %s unexpectedly bound", r)
			}
			if !slices.Equal(collectParentSignature(unboundSF), collectParentSignature(boundSF)) {
				t.Fatalf("%s parent tree diverged when SkipBinding=true", r)
			}
			boundDiags := boundProg.SyntacticDiagnostics(ctx, boundSF)
			unboundDiags := unboundProg.SyntacticDiagnostics(ctx, unboundSF)
			if len(boundDiags) != len(unboundDiags) {
				t.Fatalf("%s syntactic diagnostics len=%d, want %d", r, len(unboundDiags), len(boundDiags))
			}
			for i := range boundDiags {
				if boundDiags[i].Code() != unboundDiags[i].Code() ||
					boundDiags[i].Pos() != unboundDiags[i].Pos() ||
					boundDiags[i].End() != unboundDiags[i].End() {
					t.Fatalf("%s syntactic diagnostic[%d] = (%d,%d,%d), want (%d,%d,%d)",
						r, i,
						unboundDiags[i].Code(), unboundDiags[i].Pos(), unboundDiags[i].End(),
						boundDiags[i].Code(), boundDiags[i].Pos(), boundDiags[i].End())
				}
			}
		}
		if len(unboundProg.SyntacticDiagnostics(ctx, unboundProg.GetSourceFile(root+"/syntax_err.ts"))) == 0 {
			t.Fatal("expected syntactic diagnostic for syntax_err.ts")
		}
		if len(unboundProg.SyntacticDiagnostics(ctx, unboundProg.GetSourceFile(root+"/js_decorator.js"))) == 0 {
			t.Fatal("expected additional JS syntactic diagnostic for js_decorator.js")
		}
	})

	t.Run("parse_cache_never_poisoned_by_skip_binding", func(t *testing.T) {
		t.Parallel()
		countingFS := &probeCountingFS{
			FS: hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files),
		}
		baseHost := hostfs.CreateCompilerHost(root, countingFS)
		parseCache := projectfs.NewParseCache()

		// 1. Source-snapshot-only host with SkipBinding populates raw text
		// snapshots while leaving the returned SourceFiles unbound.
		snapHost := projectfs.WithSourceSnapshots(baseHost, parseCache)
		unboundProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:    roots,
			Host:             snapHost,
			CurrentDirectory: root,
			CompilerOptions:  opts,
			SkipBinding:      true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(snapHost, SkipBinding): %v", err)
		}
		for _, sf := range unboundProg.SourceFiles() {
			if sf.IsBound() {
				t.Fatalf("snapHost SkipBinding %s unexpectedly bound", sf.FileName())
			}
		}

		// A subsequent caller using WithParseCache on the same ParseCache must
		// reuse the cached source text without extra VFS ReadFile calls and
		// return bound SourceFiles.
		readsBefore := countingFS.readFile.Load()
		cachedHost := projectfs.WithParseCache(baseHost, parseCache)
		boundProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:    roots,
			Host:             cachedHost,
			CurrentDirectory: root,
			CompilerOptions:  opts,
			SkipBinding:      false,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(cachedHost, bound): %v", err)
		}
		if countingFS.readFile.Load() != readsBefore {
			t.Fatalf("expected cached source text reuse with 0 extra ReadFile calls, got %d",
				countingFS.readFile.Load()-readsBefore)
		}
		for _, sf := range boundProg.SourceFiles() {
			if !sf.IsBound() {
				t.Fatalf("subsequent bound caller got unbound %s from ParseCache", sf.FileName())
			}
		}

		// 2. Fresh ParseCache shared concurrently between SkipBinding=true and
		// SkipBinding=false callers via WithParseCache must always serve bound
		// ASTs cleanly under -race.
		freshCache := projectfs.NewParseCache()
		sharedHost := projectfs.WithParseCache(baseHost, freshCache)
		const workers = 8
		start := make(chan struct{})
		errCh := make(chan error, workers)
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			skip := w%2 == 0
			go func(skipBinding bool) {
				defer wg.Done()
				<-start
				prog, buildErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames:    roots,
					Host:             sharedHost,
					CurrentDirectory: root,
					CompilerOptions:  opts,
					SkipBinding:      skipBinding,
				})
				if buildErr != nil {
					errCh <- buildErr
					return
				}
				for _, sf := range prog.SourceFiles() {
					if !skipBinding && !sf.IsBound() {
						errCh <- fmt.Errorf("SkipBinding=false received unbound %s", sf.FileName())
						return
					}
				}
			}(skip)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}
