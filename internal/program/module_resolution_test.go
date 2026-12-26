package program_test

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
