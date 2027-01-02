package utils_test

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

func TestExportQueriesAreConservativeAcrossCycles(t *testing.T) {
	files := make(map[string]string)
	entries := make([]string, 24)
	for i := range entries {
		entries[i] = fmt.Sprintf("query-consumer-%d.ts", i)
		files[entries[i]] = fmt.Sprintf("import * as value from './query-graph-%d';", i)
		files[fmt.Sprintf("query-graph-%d.ts", i)] = fmt.Sprintf(`
export const name%d = 1;
export * from './query-graph-%d';
export { nested as renamed } from './query-graph-%d';
import * as local from './query-graph-%d';
export { local as nested };
export default local;
export { missing as broken } from './query-missing';
`, i%7, (i+1)%24, (i*7+3)%24, (i+5)%24)
	}
	contexts := contextsForFiles(t, files, entries...)
	names := []string{"name0", "name1", "name2", "name3", "name4", "name5", "name6", "nested", "renamed", "default", "broken", "absent"}
	for _, ctx := range contexts {
		request := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))
		exports, ok := import_utils.GetExportMap(ctx, request)
		if !ok {
			t.Fatalf("missing export map for %s", ctx.SourceFile.FileName())
		}
		for _, name := range names {
			meta := exports.Get(name)
			if meta != nil && !import_utils.MayHaveExport(ctx, request, name) {
				t.Errorf("%s: filtered declared export %q", ctx.SourceFile.FileName(), name)
			}
			if meta != nil && meta.Namespace != nil && !import_utils.MayHaveNamespaceExport(ctx, request, name) {
				t.Errorf("%s: filtered namespace metadata for %q", ctx.SourceFile.FileName(), name)
			}
		}
	}
	unknown := contextsForFiles(t, map[string]string{
		"query-unknown-entry.ts": `import * as value from './query-unknown';`,
		"query-unknown.ts":       `export * from './query-missing';`,
	}, "query-unknown-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, unknown.SourceFile))
	if !import_utils.MayHaveExport(unknown, source, "anything") || !import_utils.MayHaveNamespaceExport(unknown, source, "anything") {
		t.Fatal("unresolved star must retain the complete export-map query")
	}
}

func TestExportQueriesUseLocalFacts(t *testing.T) {
	ctx := contextsForFiles(t, map[string]string{
		"local-query-entry.ts": `import * as all from './local-query';`,
		"local-query.ts": `
import * as ns from './local-query-leaf';
export const object = {};
export { object as alias, ns as nested, ns as overwritten };
export { object as overwritten };
export default ns;
`,
		"local-query-leaf.ts": `export const member = 1;`,
	}, "local-query-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))
	for _, name := range []string{"object", "alias", "nested", "overwritten", "default"} {
		if !import_utils.MayHaveExport(ctx, source, name) {
			t.Fatalf("filtered local export %q", name)
		}
	}
	for _, name := range []string{"nested", "overwritten", "default"} {
		if !import_utils.MayHaveNamespaceExport(ctx, source, name) {
			t.Fatalf("filtered possible namespace %q", name)
		}
	}
	for _, name := range []string{"object", "alias", "absent"} {
		if import_utils.MayHaveNamespaceExport(ctx, source, name) {
			t.Fatalf("local facts did not exclude namespace %q", name)
		}
	}
	if import_utils.MayHaveExport(ctx, source, "absent") {
		t.Fatal("local facts did not exclude an absent export")
	}
}

func TestExportQueriesLeaveBarrelsToExportMap(t *testing.T) {
	files := map[string]string{"wide-query-entry.ts": `import * as all from './wide-query';`}
	for i := range 16 {
		files[fmt.Sprintf("wide-query-%d.ts", i)] = fmt.Sprintf("export const object%d = {};", i)
		files["wide-query.ts"] += fmt.Sprintf("export * from './wide-query-%d';\n", i)
	}
	ctx := contextsForFiles(t, files, "wide-query-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))
	// A per-name recursive negative probe would scan every leaf for every
	// ordinary object. The local filter must hand these queries to ExportMap.
	for i := range 16 {
		name := fmt.Sprintf("object%d", i)
		if !import_utils.MayHaveNamespaceExport(ctx, source, name) {
			t.Fatalf("barrel query followed dependencies to exclude %q", name)
		}
	}
	if import_utils.MayHaveExport(ctx, source, "default") {
		t.Fatal("star re-exports must not introduce a default export")
	}
	exports, ok := import_utils.GetExportMap(ctx, source)
	if !ok || exports.Size() != 16 {
		t.Fatal("barrel export map lost declared names")
	}
	for i := range 16 {
		name := fmt.Sprintf("object%d", i)
		if meta := exports.Get(name); meta == nil || meta.Namespace != nil {
			t.Fatalf("ordinary object %q has unexpected namespace metadata", name)
		}
	}
}

func TestExportSyntaxRebindsSharedSourceFiles(t *testing.T) {
	root := fixtures.GetRootDir()
	entry := tspath.ResolvePath(root.Dir, "syntax-entry.ts")
	barrel := tspath.ResolvePath(root.Dir, "syntax-barrel.ts")
	cache := projectfs.NewParseCache()
	build := func(name, barrelText string) (*compiler.Program, rule.RuleContext) {
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
			entry:  `import * as all from "./syntax-barrel";`,
			barrel: barrelText,
			tspath.ResolvePath(root.Dir, "syntax-target.ts"): "export const " + name + " = 1;",
		})
		host := projectfs.WithParseCache(hostfs.CreateCompilerHost(root.Dir, fs), cache)
		raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{NoLib: core.TSTrue}, []string{entry}, host)
		if err != nil {
			t.Fatal(err)
		}
		return raw, lintprogram.BindContext(rule.RuleContext{SourceFile: raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(entry))}, lintprogram.NewFromCompiler(raw))
	}
	first, firstCtx := build("first", `export * from "./syntax-target";`)
	second, secondCtx := build("second", `export * from "./syntax-target";`)
	if first.GetSourceFile(tspath.RootedFilePathFromAbsolute(barrel)) != second.GetSourceFile(tspath.RootedFilePathFromAbsolute(barrel)) {
		t.Fatal("fixture did not reuse the exact barrel SourceFile")
	}
	var group sync.WaitGroup
	for range 4 {
		for _, test := range []struct {
			ctx             rule.RuleContext
			present, absent string
		}{{firstCtx, "first", "second"}, {secondCtx, "second", "first"}} {
			group.Go(func() {
				source := modules.SourceFromSpecifier(firstImportSpecifier(t, test.ctx.SourceFile))
				exports, ok := import_utils.GetExportMap(test.ctx, source)
				if !ok || !exports.Has(test.present) || exports.Has(test.absent) {
					t.Errorf("shared syntax leaked Program resolution for %s", test.present)
				}
			})
		}
	}
	group.Wait()
	replaced, replacedCtx := build("second", `export { second as renamed } from "./syntax-target";`)
	if replaced.GetSourceFile(tspath.RootedFilePathFromAbsolute(barrel)) == first.GetSourceFile(tspath.RootedFilePathFromAbsolute(barrel)) {
		t.Fatal("changed syntax retained the previous SourceFile")
	}
	exports, ok := import_utils.GetExportMap(replacedCtx, modules.SourceFromSpecifier(firstImportSpecifier(t, replacedCtx.SourceFile)))
	if !ok || !exports.Has("renamed") || exports.Has("first") || exports.Has("second") {
		t.Fatal("replaced SourceFile reused stale export syntax")
	}
}

// exportMapNames is the set of names a map exposes, in a form tests can
// compare. Only names matter here; the metadata is covered elsewhere.
func exportMapNames(exportMap *import_utils.ExportMap, candidates []string) map[string]bool {
	present := make(map[string]bool, len(candidates))
	for _, name := range candidates {
		present[name] = exportMap.Has(name)
	}
	return present
}

// contextsForFiles builds one Program over the given virtual files and
// returns a context per entry file. Everything derived from a Program is
// shared by every context over it, so these see each other's work the way two
// files of one lint run do.
func contextsForFiles(t testing.TB, files map[string]string, entries ...string) []rule.RuleContext {
	contexts, _ := contextsForFilesWithCompiler(t, files, entries...)
	return contexts
}

func contextsForFilesWithCompiler(t testing.TB, files map[string]string, entries ...string) ([]rule.RuleContext, *compiler.Program) {
	t.Helper()

	rootDir := fixtures.GetRootDir()
	resolved := make(map[string]string, len(files))
	for name, code := range files {
		resolved[tspath.ResolvePath(rootDir.Dir, name)] = code
	}
	fs := hostfs.NewOverlayVFS(rootDir.FS, resolved)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}

	sourceProgram := lintprogram.NewFromCompiler(program)
	contexts := make([]rule.RuleContext, 0, len(entries))
	for _, entry := range entries {
		sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, entry)))
		if sourceFile == nil {
			t.Fatalf("entry %q was not parsed", entry)
		}
		contexts = append(contexts, lintprogram.BindContext(rule.RuleContext{SourceFile: sourceFile}, sourceProgram))
	}
	return contexts, program
}

func firstImportSpecifier(t testing.TB, sourceFile *ast.SourceFile) *ast.Node {
	t.Helper()
	for _, stmt := range sourceFile.Statements.Nodes {
		if stmt == nil || stmt.Kind != ast.KindImportDeclaration {
			continue
		}
		if specifier := stmt.AsImportDeclaration().ModuleSpecifier; specifier != nil {
			return specifier
		}
	}
	t.Fatalf("no import declaration in %s", sourceFile.FileName())
	return nil
}

// TestExportMapReuseAcrossFiles locks in that sharing one map between files
// gives each of them what building it from scratch would have.
func TestExportMapReuseAcrossFiles(t *testing.T) {
	t.Parallel()

	names := []string{"leaf", "barrel", "default"}
	files := map[string]string{
		"cache-leaf.ts":     `export const leaf = 1;`,
		"cache-barrel.ts":   `export * from "./cache-leaf"; export const barrel = 2;`,
		"cache-first.ts":    `import * as all from "./cache-barrel"; export const first = all;`,
		"cache-second.ts":   `import * as all from "./cache-barrel"; export const second = all;`,
		"cache-isolated.ts": `import * as all from "./cache-barrel"; export const isolated = all;`,
	}

	shared := contextsForFiles(t, files, "cache-first.ts", "cache-second.ts")
	firstMap, ok := import_utils.GetExportMap(shared[0], modules.SourceFromSpecifier(firstImportSpecifier(t, shared[0].SourceFile)))
	if !ok {
		t.Fatal("GetExportMap returned no map for the first file")
	}
	secondMap, ok := import_utils.GetExportMap(shared[1], modules.SourceFromSpecifier(firstImportSpecifier(t, shared[1].SourceFile)))
	if !ok {
		t.Fatal("GetExportMap returned no map for the second file")
	}

	// A separate Program, so nothing is shared with the run above.
	isolated := contextsForFiles(t, files, "cache-isolated.ts")
	isolatedMap, ok := import_utils.GetExportMap(isolated[0], modules.SourceFromSpecifier(firstImportSpecifier(t, isolated[0].SourceFile)))
	if !ok {
		t.Fatal("GetExportMap returned no map for the isolated file")
	}

	want := exportMapNames(isolatedMap, names)
	for label, got := range map[string]map[string]bool{
		"first":  exportMapNames(firstMap, names),
		"second": exportMapNames(secondMap, names),
	} {
		for _, name := range names {
			if got[name] != want[name] {
				t.Fatalf("%s: export %q present=%v, want %v", label, name, got[name], want[name])
			}
		}
	}
}

// TestExportMapCyclicReexportEntryDependent locks in that a module inside a
// re-export cycle still reports what it reports today, which depends on the
// module the query entered from. Sharing such a map between entry points
// would quietly change one of these answers.
func TestExportMapCyclicReexportEntryDependent(t *testing.T) {
	t.Parallel()

	names := []string{"alpha", "beta", "outer"}
	files := map[string]string{
		"cycle-alpha.ts": `export * from "./cycle-beta"; export const alpha = 1;`,
		"cycle-beta.ts":  `export * from "./cycle-alpha"; export const beta = 2;`,
		"cycle-outer.ts": `export * from "./cycle-alpha"; export const outer = 3;`,
		"enter-alpha.ts": `import * as all from "./cycle-alpha"; export const v = all;`,
		"enter-beta.ts":  `import * as all from "./cycle-beta"; export const v = all;`,
		"enter-outer.ts": `import * as all from "./cycle-outer"; export const v = all;`,
	}

	// Each entry gets its own Program, so each answer is the one today's
	// code produces with nothing carried over.
	baseline := make(map[string]map[string]bool)
	for _, entry := range []string{"enter-alpha.ts", "enter-beta.ts", "enter-outer.ts"} {
		contexts := contextsForFiles(t, files, entry)
		exportMap, ok := import_utils.GetExportMap(contexts[0], modules.SourceFromSpecifier(firstImportSpecifier(t, contexts[0].SourceFile)))
		if !ok {
			t.Fatalf("GetExportMap returned no map for %s", entry)
		}
		baseline[entry] = exportMapNames(exportMap, names)
	}

	// Now run all three against one shared Program, in an order that would
	// let a shared map from the first entry answer for the others.
	entries := []string{"enter-alpha.ts", "enter-beta.ts", "enter-outer.ts"}
	shared := contextsForFiles(t, files, entries...)
	for i, ctx := range shared {
		exportMap, ok := import_utils.GetExportMap(ctx, modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile)))
		if !ok {
			t.Fatalf("GetExportMap returned no map for %s", entries[i])
		}
		got := exportMapNames(exportMap, names)
		for _, name := range names {
			if got[name] != baseline[entries[i]][name] {
				t.Fatalf("%s: export %q present=%v, want %v", entries[i], name, got[name], baseline[entries[i]][name])
			}
		}
	}
}

// TestExportMapCyclicReexportRepeatedQuery locks in that asking twice from
// the same file gives the same answer, which a half-built map escaping into
// the index would break.
func TestExportMapCyclicReexportRepeatedQuery(t *testing.T) {
	t.Parallel()

	names := []string{"alpha", "beta"}
	files := map[string]string{
		"repeat-alpha.ts": `export * from "./repeat-beta"; export const alpha = 1;`,
		"repeat-beta.ts":  `export * from "./repeat-alpha"; export const beta = 2;`,
		"repeat-entry.ts": `import * as all from "./repeat-alpha"; export const v = all;`,
	}

	contexts := contextsForFiles(t, files, "repeat-entry.ts")
	specifier := firstImportSpecifier(t, contexts[0].SourceFile)

	first, ok := import_utils.GetExportMap(contexts[0], modules.SourceFromSpecifier(specifier))
	if !ok {
		t.Fatal("GetExportMap returned no map on the first query")
	}
	second, ok := import_utils.GetExportMap(contexts[0], modules.SourceFromSpecifier(specifier))
	if !ok {
		t.Fatal("GetExportMap returned no map on the second query")
	}

	want := exportMapNames(first, names)
	got := exportMapNames(second, names)
	for _, name := range names {
		if got[name] != want[name] {
			t.Fatalf("repeated query: export %q present=%v, want %v", name, got[name], want[name])
		}
	}
}

// TestIndexReleasesItsProgram is the failure the Program cache is actually
// exposed to. The cache keys entries by a weak pointer and drops them from a
// cleanup on the Program, so an entry that reaches its own Program keeps it
// reachable, the cleanup never runs, and the entry never goes.
//
// The editor is where that bites: a buffer edit produces a new Program, so a
// leak of one Program per lint is a leak per keystroke, over a Program that
// holds every file of the project. A test that stores an int into the cache
// passes whatever the real entries hold; this one stores what a rule asking
// for an export map really stores.
func TestIndexReleasesItsProgram(t *testing.T) {
	var key weak.Pointer[compiler.Program]

	// The Program, its contexts, and the map built from it are confined to
	// this call, so afterwards only the cache could still be holding it.
	func() {
		contexts, raw := contextsForFilesWithCompiler(t, map[string]string{
			"release-entry.ts":  `import { value } from "./release-target"; export const used = value;`,
			"release-target.ts": `export const value = 1;`,
		}, "release-entry.ts")

		key = weak.Make(raw)

		// Reach the index the way import/namespace and import/default do, so
		// the entry under test is a populated ModuleIndex rather than an
		// empty one.
		if _, ok := import_utils.GetExportMap(contexts[0], modules.SourceFromSpecifier(firstImportSpecifier(t, contexts[0].SourceFile))); !ok {
			t.Fatal("GetExportMap returned no map for the fixture")
		}
		import_utils.MayHaveExport(contexts[0], modules.SourceFromSpecifier(firstImportSpecifier(t, contexts[0].SourceFile)), "absent")
	}()

	// Cleanups run on a collection and then on their own goroutine, so the
	// Program goes shortly after it becomes unreachable rather than at a point
	// this test can name.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if key.Value() == nil {
			return
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the import index outlived its program")
}

func diamondBarrelFiles(depth int) map[string]string {
	files := map[string]string{
		"diamond-entry.ts": `import { leafValue } from "./diamond-0";`,
		"diamond-leaf.ts":  `export const leafValue = 1;`,
	}
	for level := range depth {
		next := "diamond-leaf"
		if level+1 < depth {
			next = fmt.Sprintf("diamond-%d", level+1)
		}
		left := fmt.Sprintf("diamond-%d-left", level)
		right := fmt.Sprintf("diamond-%d-right", level)
		files[fmt.Sprintf("diamond-%d.ts", level)] = fmt.Sprintf("export * from './%s';\nexport * from './%s';\n", left, right)
		files[left+".ts"] = fmt.Sprintf("export * from './%s';\n", next)
		files[right+".ts"] = fmt.Sprintf("export * from './%s';\n", next)
	}
	return files
}

func TestHasExportDiamondBarrels(t *testing.T) {
	t.Parallel()

	// Depth 24 yields 2^24 paths if failed star branches unmark visited pairs.
	files := diamondBarrelFiles(24)
	files["diamond-0.ts"] += "export * from './diamond-cycle-a';\n"
	files["diamond-cycle-a.ts"] = "export * from './diamond-cycle-b';\n"
	files["diamond-cycle-b.ts"] = "export * from './diamond-0';\n"

	ctx := contextsForFiles(t, files, "diamond-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))

	if found, ok := import_utils.HasExport(ctx, source, "leafValue"); !ok || !found {
		t.Fatalf("HasExport(leafValue) = (%v, %v), want (true, true)", found, ok)
	}
	if found, ok := import_utils.HasExport(ctx, source, "absent"); !ok || found {
		t.Fatalf("HasExport(absent) = (%v, %v), want (false, true)", found, ok)
	}
	if found, ok := import_utils.HasDefaultExport(ctx, source); !ok || found {
		t.Fatalf("HasDefaultExport = (%v, %v), want (false, true)", found, ok)
	}
}

func BenchmarkHasExportDiamondBarrels(b *testing.B) {
	ctx := contextsForFiles(b, diamondBarrelFiles(20), "diamond-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(b, ctx.SourceFile))

	b.Run("Absent", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if found, ok := import_utils.HasExport(ctx, source, "absent"); !ok || found {
				b.Fatalf("HasExport(absent) = (%v, %v)", found, ok)
			}
		}
	})
	b.Run("Present", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if found, ok := import_utils.HasExport(ctx, source, "leafValue"); !ok || !found {
				b.Fatalf("HasExport(leafValue) = (%v, %v)", found, ok)
			}
		}
	})
}

func TestLocalExportsLazyImportsConcurrencyAndParity(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"lazy-entry.ts": `import * as mod from "./lazy-barrel";`,
		"lazy-barrel.ts": `
import { earlyValue } from "./lazy-early";
import * as ns from "./lazy-leaf";
const localConst = earlyValue;
export { localConst as plain, ns as forwarded };
export default ns;
export const afterReexport = 2;
`,
		"lazy-early.ts": `export * from "./lazy-barrel"; export const earlyValue = 1;`,
		"lazy-leaf.ts":  `export const member = 42;`,
	}
	ctx := contextsForFiles(t, files, "lazy-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))

	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if names := import_utils.GetLocalExportNames(ctx, source); !slices.Equal(names, []string{"plain", "forwarded", "default", "afterReexport"}) {
				t.Errorf("GetLocalExportNames = %v", names)
			}
			if found, _ := import_utils.FindExport(ctx, source, "plain"); !found {
				t.Error("FindExport(plain) = false, want true")
			}
			if !import_utils.MayHaveNamespaceExport(ctx, source, "forwarded") || !import_utils.MayHaveNamespaceExport(ctx, source, "default") {
				t.Error("MayHaveNamespaceExport lost locally re-exported namespace")
			}
			if import_utils.MayHaveNamespaceExport(ctx, source, "plain") {
				t.Error("MayHaveNamespaceExport failed to exclude non-namespace local export")
			}
			exports, ok := import_utils.GetExportMap(ctx, source)
			if !ok {
				t.Error("GetExportMap returned false")
				return
			}
			if forwarded := exports.Get("forwarded"); forwarded == nil || forwarded.Namespace == nil || !forwarded.Namespace.Has("member") {
				t.Error("forwarded export lost namespace metadata")
			}
			if def := exports.Get("default"); def == nil || def.Namespace == nil || !def.Namespace.Has("member") {
				t.Error("default export lost namespace metadata")
			}
		})
	}
	group.Wait()
}

func TestResolveExportLookupMatchesFindExport(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	files := map[string]string{
		"batch-entry.ts": `
import { present } from "./batch-barrel";
import data from "./batch-barrel" with { type: "json" };
import cjs from "./common";
import missing from "./does-not-exist";
`,
		"batch-barrel.ts": `
export const present = 1;
export { missingOne as brokenA, missingTwo as brokenB } from "./batch-mid";
export * from "./batch-star";
`,
		"batch-mid.ts":  `export { absent as missingOne, absent as missingTwo } from "./batch-leaf";`,
		"batch-leaf.ts": `export const leafOnly = 1;`,
		"batch-star.ts": `export const fromStar = 2;`,
	}
	ctx := contextsForFiles(t, files, "batch-entry.ts")[0]
	var specifiers []*ast.Node
	for _, stmt := range ctx.SourceFile.Statements.Nodes {
		if stmt != nil && stmt.Kind == ast.KindImportDeclaration {
			specifiers = append(specifiers, stmt.AsImportDeclaration().ModuleSpecifier)
		}
	}
	if len(specifiers) != 4 {
		t.Fatalf("expected 4 imports, got %d", len(specifiers))
	}

	names := []string{"present", "fromStar", "brokenA", "brokenB", "directMissing", "default"}
	for _, spec := range specifiers {
		source := modules.SourceFromSpecifier(spec)
		lookup := import_utils.ResolveExportLookup(ctx, source)
		for _, name := range names {
			gotFound, gotPath := lookup.Find(name)
			wantFound, wantPath := import_utils.FindExport(ctx, source, name)
			if gotFound != wantFound || (gotPath == nil) != (wantPath == nil) || !slices.Equal(gotPath, wantPath) {
				t.Fatalf("spec %s name %q: lookup.Find = (%v, %v), FindExport = (%v, %v)", spec.Text(), name, gotFound, gotPath, wantFound, wantPath)
			}
		}
	}
	// Ensure multi-hop failure paths are preserved independently across queries.
	barrelLookup := import_utils.ResolveExportLookup(ctx, modules.SourceFromSpecifier(specifiers[0]))
	wantChain := []string{
		tspath.ResolvePath(rootDir.Dir, "batch-barrel.ts"),
		tspath.ResolvePath(rootDir.Dir, "batch-mid.ts"),
		tspath.ResolvePath(rootDir.Dir, "batch-leaf.ts"),
	}
	for _, broken := range []string{"brokenA", "brokenB"} {
		found, path := barrelLookup.Find(broken)
		if found || !slices.Equal(path, wantChain) {
			t.Fatalf("barrelLookup.Find(%q) = (%v, %v), want (false, %v)", broken, found, path, wantChain)
		}
	}
}

func namespaceReexportBarrelFiles(count int) map[string]string {
	files := make(map[string]string, count+2)
	files["ns-entry.ts"] = `import * as all from "./ns-barrel";`
	var imports strings.Builder
	var specs strings.Builder
	specs.WriteString("export { ")
	for i := range count {
		leaf := fmt.Sprintf("ns-leaf-%d", i)
		name := fmt.Sprintf("ns%04d", i)
		files[leaf+".ts"] = fmt.Sprintf("export const value%d = %d;", i, i)
		fmt.Fprintf(&imports, "import * as %s from './%s';\n", name, leaf)
		if i > 0 {
			specs.WriteString(", ")
		}
		specs.WriteString(name)
	}
	specs.WriteString(" };\nexport default ns0000;\n")
	files["ns-barrel.ts"] = imports.String() + specs.String()
	return files
}

func TestLocalExportsManyNamespaceReexports(t *testing.T) {
	t.Parallel()

	const count = 256
	ctx := contextsForFiles(t, namespaceReexportBarrelFiles(count), "ns-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))

	for _, name := range []string{"ns0000", "ns0127", "ns0255", "default"} {
		if !import_utils.MayHaveNamespaceExport(ctx, source, name) {
			t.Fatalf("MayHaveNamespaceExport(%q) = false, want true", name)
		}
	}
	exports, ok := import_utils.GetExportMap(ctx, source)
	if !ok {
		t.Fatal("GetExportMap returned false")
	}
	if meta := exports.Get("ns0255"); meta == nil || meta.Namespace == nil || !meta.Namespace.Has("value255") {
		t.Fatal("ns0255 lost namespace metadata")
	}
	if def := exports.Get("default"); def == nil || def.Namespace == nil || !def.Namespace.Has("value0") {
		t.Fatal("default export lost namespace metadata")
	}
}

func BenchmarkCollectLocalExportsNamespaceReexports(b *testing.B) {
	const count = 2048
	contexts, raw := contextsForFilesWithCompiler(b, namespaceReexportBarrelFiles(count), "ns-entry.ts")
	rootDir := fixtures.GetRootDir()
	barrel := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "ns-barrel.ts")))
	if barrel == nil {
		b.Fatal("ns-barrel.ts was not parsed")
	}
	settings := import_utils.SettingsFor(contexts[0])
	// Warm syntax and module resolution caches once before timing collection.
	if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&contexts[0]), barrel, settings); got != count {
		b.Fatalf("warm CollectLocalExportsForTest = %d, want %d", got, count)
	}

	b.ReportAllocs()
	for b.Loop() {
		if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&contexts[0]), barrel, settings); got != count {
			b.Fatalf("CollectLocalExportsForTest = %d, want %d", got, count)
		}
	}
}

func TestResolveExportLookupNodeDefaultSkipsBarrelReexports(t *testing.T) {
	t.Parallel()

	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, "node-default-entry.mts")
	barrelPath := tspath.ResolvePath(root.Dir, "node-default-barrel.cts")
	leafPrefix := tspath.ResolvePath(root.Dir, "node-default-leaf-")

	const leaves = 128
	overlay := map[string]string{
		entryPath: `export { default } from "./node-default-barrel.cjs";`,
	}
	roots := []string{entryPath, barrelPath}
	var barrelCode strings.Builder
	barrelCode.WriteString("export const directNamed = 1;\n")
	for i := range leaves {
		fmt.Fprintf(&barrelCode, "export * from './node-default-leaf-%d.cjs';\n", i)
		leafPath := fmt.Sprintf("%s%d.cts", leafPrefix, i)
		overlay[leafPath] = fmt.Sprintf("export const leafExport%d = %d;\n", i, i)
		roots = append(roots, leafPath)
	}
	overlay[barrelPath] = barrelCode.String()

	fs := hostfs.NewOverlayVFS(root.FS, overlay)
	sourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames: roots,
		Host:          hostfs.CreateCompilerHost(root.Dir, fs),
		CompilerOptions: &core.CompilerOptions{
			Module: core.ModuleKindNodeNext,
			NoLib:  core.TSTrue,
		},
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	entryFile := sourceProgram.GetSourceFile(entryPath)
	if entryFile == nil || entryFile.Statements == nil || len(entryFile.Statements.Nodes) == 0 {
		t.Fatal("entry.mts was not parsed")
	}
	exportSpec := entryFile.Statements.Nodes[0].AsExportDeclaration().ModuleSpecifier

	ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: entryFile}, sourceProgram)
	lookup := import_utils.ResolveExportLookup(ctx, modules.SourceFromSpecifier(exportSpec))
	if got := import_utils.ExportLookupRootLocalForTest(lookup); got != nil {
		t.Fatalf("ResolveExportLookup eagerly loaded rootLocal: %v", got)
	}

	found, path := lookup.Find("default")
	if !found || !slices.Equal(path, []string{barrelPath}) {
		t.Fatalf("lookup.Find(default) = (%v, %v), want (true, [%s])", found, path, barrelPath)
	}
	if got := import_utils.ExportLookupRootLocalForTest(lookup); got != nil {
		t.Fatalf("NodeDefault lookup loaded barrel rootLocal (%v), resolving outgoing re-exports unnecessarily", got)
	}

	// Subsequent named queries on the same lookup lazily populate and reuse rootLocal.
	if found, _ := lookup.Find("leafExport127"); !found {
		t.Fatal("lookup.Find(leafExport127) = false, want true")
	}
	loaded := import_utils.ExportLookupRootLocalForTest(lookup)
	if loaded == nil {
		t.Fatal("expected named lookup on barrel to populate rootLocal")
	}
	if found, _ := lookup.Find("directNamed"); !found {
		t.Fatal("lookup.Find(directNamed) = false, want true")
	}
	if afterSecond := import_utils.ExportLookupRootLocalForTest(lookup); afterSecond != loaded {
		t.Fatalf("second named lookup replaced cached rootLocal (%p -> %p)", loaded, afterSecond)
	}
}

func mixedNamespaceReexportBarrelFiles(namespaceCount int, namedFirst bool) map[string]string {
	files := make(map[string]string, namespaceCount+3)
	files["mixed-entry.ts"] = `import * as all from "./mixed-barrel";`
	files["mixed-helper.ts"] = `export const helper = 99;`

	var imports strings.Builder
	if namedFirst {
		imports.WriteString("import { helper } from './mixed-helper';\n")
	}
	var specs strings.Builder
	specs.WriteString("export { ")
	for i := range namespaceCount {
		leaf := fmt.Sprintf("mixed-leaf-%d", i)
		name := fmt.Sprintf("ns%04d", i)
		files[leaf+".ts"] = fmt.Sprintf("export const value%d = %d;", i, i)
		fmt.Fprintf(&imports, "import * as %s from './%s';\n", name, leaf)
		if i > 0 {
			specs.WriteString(", ")
		}
		specs.WriteString(name)
	}
	if !namedFirst {
		imports.WriteString("import { helper } from './mixed-helper';\n")
	}
	specs.WriteString(" };\nexport const stamp = helper;\n")
	files["mixed-barrel.ts"] = imports.String() + specs.String()
	return files
}

func TestMixedNamespaceReexportResolvesEachImportOnce(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		namespaceCount int
		namedFirst     bool
	}{
		{name: "single-namespace-first", namespaceCount: 1, namedFirst: false},
		{name: "single-namespace-after-named", namespaceCount: 1, namedFirst: true},
		{name: "many-namespaces-and-named", namespaceCount: 128, namedFirst: false},
		{name: "many-namespaces-after-named", namespaceCount: 128, namedFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			contexts, raw := contextsForFilesWithCompiler(t, mixedNamespaceReexportBarrelFiles(tc.namespaceCount, tc.namedFirst), "mixed-entry.ts")
			ctx := contexts[0]
			rootDir := fixtures.GetRootDir()
			barrel := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "mixed-barrel.ts")))
			if barrel == nil {
				t.Fatal("mixed-barrel.ts was not parsed")
			}

			var barrelResolutions atomic.Int64
			var mu sync.Mutex
			perSpecifier := make(map[string]int, tc.namespaceCount+1)
			import_utils.ObserveModuleResolutionsForTest(t, lintprogram.FromContext(&ctx), func(originPath tspath.PathKey, specifier string) {
				if originPath != barrel.PathKey() {
					return
				}
				barrelResolutions.Add(1)
				if specifier != "" {
					mu.Lock()
					perSpecifier[specifier]++
					mu.Unlock()
				}
			})

			source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))
			lastNS := fmt.Sprintf("ns%04d", tc.namespaceCount-1)
			if !import_utils.MayHaveNamespaceExport(ctx, source, lastNS) {
				t.Fatalf("MayHaveNamespaceExport(%q) = false, want true", lastNS)
			}
			if got := barrelResolutions.Load(); got != int64(tc.namespaceCount) {
				t.Fatalf("resolutions from barrel during MayHaveNamespaceExport = %d, want %d", got, tc.namespaceCount)
			}

			exports, ok := import_utils.GetExportMap(ctx, source)
			if !ok {
				t.Fatal("GetExportMap returned false")
			}
			wantMember := fmt.Sprintf("value%d", tc.namespaceCount-1)
			if meta := exports.Get(lastNS); meta == nil || meta.Namespace == nil || !meta.Namespace.Has(wantMember) {
				t.Fatalf("%s lost namespace member %q", lastNS, wantMember)
			}
			if !exports.Has("stamp") {
				t.Fatal("export map missing stamp")
			}
			wantTotal := int64(tc.namespaceCount + 1)
			if got := barrelResolutions.Load(); got != wantTotal {
				t.Fatalf("total resolutions from barrel across MayHaveNamespaceExport + GetExportMap = %d, want %d", got, wantTotal)
			}
			mu.Lock()
			defer mu.Unlock()
			for spec, count := range perSpecifier {
				if count != 1 {
					t.Fatalf("specifier %q resolved %d times from barrel, want 1", spec, count)
				}
			}
		})
	}
}

func privateNamespaceExportFiles(namespaceImports, exportCount int) map[string]string {
	files := make(map[string]string, namespaceImports+2)
	files["private-ns-entry.ts"] = `import * as all from "./private-ns-barrel";`

	var code strings.Builder
	for i := range namespaceImports {
		helperFile := fmt.Sprintf("private-ns-helper-%d", i)
		files[helperFile+".ts"] = "export function make(n: number) { return n; }"
		fmt.Fprintf(&code, "import * as helpers%d from './%s';\n", i, helperFile)
	}
	var specs strings.Builder
	specs.WriteString("export { ")
	for i := range exportCount {
		name := fmt.Sprintf("value%04d", i)
		if namespaceImports > 0 {
			fmt.Fprintf(&code, "const %s = helpers0.make(%d);\n", name, i)
		} else {
			fmt.Fprintf(&code, "const %s = %d;\n", name, i)
		}
		if i > 0 {
			specs.WriteString(", ")
		}
		specs.WriteString(name)
	}
	specs.WriteString(" };\n")
	code.WriteString(specs.String())
	files["private-ns-barrel.ts"] = code.String()
	return files
}

func TestCollectLocalExportsPrivateNamespace(t *testing.T) {
	t.Parallel()

	for _, nsCount := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("namespaces-%d", nsCount), func(t *testing.T) {
			t.Parallel()

			const exportCount = 2048
			contexts, raw := contextsForFilesWithCompiler(t, privateNamespaceExportFiles(nsCount, exportCount), "private-ns-entry.ts")
			ctx := contexts[0]
			rootDir := fixtures.GetRootDir()
			barrel := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "private-ns-barrel.ts")))
			if barrel == nil {
				t.Fatal("private-ns-barrel.ts was not parsed")
			}
			settings := import_utils.SettingsFor(ctx)
			// Warm syntax cache once before observing collection behavior.
			if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&ctx), barrel, settings); got != 0 {
				t.Fatalf("warm CollectLocalExportsForTest = %d, want 0", got)
			}

			var barrelResolutions atomic.Int64
			import_utils.ObserveModuleResolutionsForTest(t, lintprogram.FromContext(&ctx), func(originPath tspath.PathKey, _ string) {
				if originPath == barrel.PathKey() {
					barrelResolutions.Add(1)
				}
			})
			if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&ctx), barrel, settings); got != 0 {
				t.Fatalf("CollectLocalExportsForTest = %d, want 0", got)
			}
			if got := barrelResolutions.Load(); got != 0 {
				t.Fatalf("collectLocalExports resolved %d private imports, want 0", got)
			}

			source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))
			if import_utils.MayHaveNamespaceExport(ctx, source, "value0000") {
				t.Fatal("MayHaveNamespaceExport(value0000) = true, want false")
			}
			if !import_utils.MayHaveExport(ctx, source, "value2047") {
				t.Fatal("MayHaveExport(value2047) = false, want true")
			}
			exports, ok := import_utils.GetExportMap(ctx, source)
			if !ok || exports.Size() != exportCount {
				t.Fatalf("GetExportMap size = %d (ok=%v), want %d", exports.Size(), ok, exportCount)
			}
		})
	}
}

func TestCollectLocalExportsPrivateNamespaceAllocs(t *testing.T) {
	// Intentionally non-parallel so TotalAlloc reflects only this goroutine.
	const (
		exportCount = 2048
		runs        = 64
	)
	for _, nsCount := range []int{0, 1, 2} {
		contexts, raw := contextsForFilesWithCompiler(t, privateNamespaceExportFiles(nsCount, exportCount), "private-ns-entry.ts")
		rootDir := fixtures.GetRootDir()
		barrel := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "private-ns-barrel.ts")))
		if barrel == nil {
			t.Fatal("private-ns-barrel.ts was not parsed")
		}
		settings := import_utils.SettingsFor(contexts[0])
		if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&contexts[0]), barrel, settings); got != 0 {
			t.Fatalf("warm CollectLocalExportsForTest = %d, want 0", got)
		}

		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range runs {
			if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&contexts[0]), barrel, settings); got != 0 {
				t.Fatalf("CollectLocalExportsForTest = %d, want 0", got)
			}
		}
		runtime.ReadMemStats(&after)
		bytesPerRun := (after.TotalAlloc - before.TotalAlloc) / runs
		// Indexing all 2,048 local exports allocated >100 KB per collection;
		// indexing only namespace imports keeps collection under ~400 B (even with -race).
		if bytesPerRun > 4096 {
			t.Fatalf("nsCount=%d allocated %d B/op for %d local exports, want <= 4096 B/op", nsCount, bytesPerRun, exportCount)
		}
	}
}

func BenchmarkCollectLocalExportsPrivateNamespace(b *testing.B) {
	const exportCount = 2048
	for _, nsCount := range []int{0, 1, 2} {
		b.Run(fmt.Sprintf("Namespaces%d", nsCount), func(b *testing.B) {
			contexts, raw := contextsForFilesWithCompiler(b, privateNamespaceExportFiles(nsCount, exportCount), "private-ns-entry.ts")
			rootDir := fixtures.GetRootDir()
			barrel := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "private-ns-barrel.ts")))
			if barrel == nil {
				b.Fatal("private-ns-barrel.ts was not parsed")
			}
			settings := import_utils.SettingsFor(contexts[0])
			if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&contexts[0]), barrel, settings); got != 0 {
				b.Fatalf("warm CollectLocalExportsForTest = %d, want 0", got)
			}

			b.ReportAllocs()
			for b.Loop() {
				if got := import_utils.CollectLocalExportsForTest(lintprogram.FromContext(&contexts[0]), barrel, settings); got != 0 {
					b.Fatalf("CollectLocalExportsForTest = %d, want 0", got)
				}
			}
		})
	}
}

func TestSourceFileHasExportRecordParity(t *testing.T) {
	t.Parallel()

	root := fixtures.GetRootDir()
	build := func(syntheticDefault bool) (rule.RuleContext, []*ast.Node) {
		entryPath := tspath.ResolvePath(root.Dir, "has-export-entry.ts")
		nsOnlyPath := tspath.ResolvePath(root.Dir, "has-export-ns.ts")
		declFnPath := tspath.ResolvePath(root.Dir, "has-export-decl-fn.ts")
		sideEffectPath := tspath.ResolvePath(root.Dir, "has-export-side-effect.ts")
		cjsPath := tspath.ResolvePath(root.Dir, "has-export-cjs.js")
		reexportCjsPath := tspath.ResolvePath(root.Dir, "has-export-reexport-cjs.ts")
		starCjsPath := tspath.ResolvePath(root.Dir, "has-export-star-cjs.ts")
		leafPath := tspath.ResolvePath(root.Dir, "has-export-leaf.ts")

		overlay := map[string]string{
			entryPath: strings.Join([]string{
				`import a from "./has-export-ns";`,
				`import b from "./has-export-decl-fn";`,
				`import c from "./has-export-side-effect";`,
				`import d from "./has-export-reexport-cjs";`,
				`import e from "./has-export-star-cjs";`,
				`void [a, b, c, d, e];`,
			}, "\n"),
			nsOnlyPath:      `declare namespace ns { export const member: number; } export = ns;`,
			declFnPath:      `declare function fn(): void; declare namespace fn { export const member: number; } export = fn;`,
			sideEffectPath:  `import "./has-export-leaf";`,
			cjsPath:         `module.exports = { ok: 1 };`,
			reexportCjsPath: `export { default } from "./has-export-cjs.js";`,
			starCjsPath:     `export * from "./has-export-cjs.js"; export const localOnly = 1;`,
			leafPath:        `export const leaf = 1;`,
		}
		fs := hostfs.NewOverlayVFS(root.FS, overlay)
		synthFlag := core.TSFalse
		if syntheticDefault {
			synthFlag = core.TSTrue
		}
		p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames: []string{entryPath, nsOnlyPath, declFnPath, sideEffectPath, cjsPath, reexportCjsPath, starCjsPath, leafPath},
			Host:          hostfs.CreateCompilerHost(root.Dir, fs),
			CompilerOptions: &core.CompilerOptions{
				NoLib:                        core.TSTrue,
				AllowJs:                      core.TSTrue,
				Module:                       core.ModuleKindCommonJS,
				AllowSyntheticDefaultImports: synthFlag, //nolint:staticcheck // Test explicit synthetic default option parity.
			},
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		entry := p.GetSourceFile(entryPath)
		var specs []*ast.Node
		for _, stmt := range entry.Statements.Nodes {
			if stmt != nil && stmt.Kind == ast.KindImportDeclaration {
				specs = append(specs, stmt.AsImportDeclaration().ModuleSpecifier)
			}
		}
		return lintprogram.BindContext(rule.RuleContext{SourceFile: entry}, p), specs
	}

	ctxNoSynth, specsNoSynth := build(false)
	// export = ns (namespace-only) has no default without allowSyntheticDefaultImports, but exports member.
	if found, ok := import_utils.HasDefaultExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[0])); !ok || found {
		t.Fatalf("export = ns without syntheticDefault: HasDefaultExport = (%v, %v), want (false, true)", found, ok)
	}
	if found, ok := import_utils.HasExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[0]), "member"); !ok || !found {
		t.Fatalf("export = ns: HasExport(member) = (%v, %v), want (true, true)", found, ok)
	}
	// TSDeclareFunction merged with namespace exposes default even without syntheticDefault.
	if found, ok := import_utils.HasDefaultExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[1])); !ok || !found {
		t.Fatalf("export = TSDeclareFunction: HasDefaultExport = (%v, %v), want (true, true)", found, ok)
	}
	// Bare side-effect import fails defaultImportModulePattern -> unavailable for HasDefaultExport.
	if found, ok := import_utils.HasDefaultExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[2])); ok || found {
		t.Fatalf("side-effect import: HasDefaultExport = (%v, %v), want (false, false)", found, ok)
	}
	// export { default } from './cjs' treats non-ES target (exportLookupNoExportMap) as satisfying default.
	if found, ok := import_utils.HasDefaultExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[3])); !ok || !found {
		t.Fatalf("export { default } from cjs: HasDefaultExport = (%v, %v), want (true, true)", found, ok)
	}
	// export * from './cjs' skips CJS star (exportLookupNoExportMap) rather than returning true for absent names.
	if found, ok := import_utils.HasExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[4]), "missing"); !ok || found {
		t.Fatalf("export * from cjs: HasExport(missing) = (%v, %v), want (false, true)", found, ok)
	}
	if found, ok := import_utils.HasExport(ctxNoSynth, modules.SourceFromSpecifier(specsNoSynth[4]), "localOnly"); !ok || !found {
		t.Fatalf("export * from cjs: HasExport(localOnly) = (%v, %v), want (true, true)", found, ok)
	}

	ctxWithSynth, specsWithSynth := build(true)
	// With allowSyntheticDefaultImports: true, export = ns exposes default.
	if found, ok := import_utils.HasDefaultExport(ctxWithSynth, modules.SourceFromSpecifier(specsWithSynth[0])); !ok || !found {
		t.Fatalf("export = ns with syntheticDefault: HasDefaultExport = (%v, %v), want (true, true)", found, ok)
	}
}

func TestModuleIndexConcurrentExportMapLockFreeReads(t *testing.T) {
	t.Parallel()

	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, "conc-entry.ts")
	barrelPath := tspath.ResolvePath(root.Dir, "conc-barrel.ts")
	leafPath := tspath.ResolvePath(root.Dir, "conc-leaf.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		entryPath:  `import def, { alpha, renamed } from "./conc-barrel"; void [def, alpha, renamed];`,
		barrelPath: `export const localOnly = 4; export { default, alpha, beta as renamed } from "./conc-leaf";`,
		leafPath:   `export default 1; export const alpha = 2; export const beta = 3;`,
	})
	p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{entryPath, barrelPath, leafPath},
		Host:            hostfs.CreateCompilerHost(root.Dir, fs),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	entry := p.GetSourceFile(entryPath)
	spec := entry.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier
	source := modules.SourceFromSpecifier(spec)

	const workers = 32
	maps := make([]*import_utils.ExportMap, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: entry}, p)
			if !import_utils.MayHaveExport(ctx, source, "alpha") {
				t.Errorf("worker %d: MayHaveExport(alpha) = false", i)
			}
			if found, ok := import_utils.HasDefaultExport(ctx, source); !ok || !found {
				t.Errorf("worker %d: HasDefaultExport = (%v, %v)", i, found, ok)
			}
			if names := import_utils.GetLocalExportNames(ctx, source); len(names) != 1 || names[0] != "localOnly" {
				t.Errorf("worker %d: GetLocalExportNames = %v, want [localOnly]", i, names)
			}
			em, ok := import_utils.GetExportMap(ctx, source)
			if !ok || em == nil || !em.Has("alpha") || !em.Has("renamed") || !em.HasDefault() {
				t.Errorf("worker %d: GetExportMap = (%v, %v)", i, em, ok)
				return
			}
			maps[i] = em
		})
	}
	close(start)
	wg.Wait()

	// Warm subsequent call must return the cached ExportMap stored in ModuleIndex.
	ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: entry}, p)
	warm, ok := import_utils.GetExportMap(ctx, source)
	if !ok || warm == nil {
		t.Fatalf("warm GetExportMap = (%v, %v)", warm, ok)
	}
	foundWarm := false
	for _, em := range maps {
		if em == warm {
			foundWarm = true
			break
		}
	}
	if !foundWarm {
		t.Fatal("warm GetExportMap did not match any published concurrent ExportMap")
	}
}

func TestExportQueryUsesCachedExportMapAndSingleResolution(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"cached-query-leaf.ts": `
export const plainValue = { a: 1 };
export const secondValue = { b: 2 };
`,
		"cached-query-ns.ts": `export const member = 42;`,
		"cached-query-barrel.ts": `
export * from './cached-query-leaf';
import * as ns from './cached-query-ns';
export { ns };
`,
		"cached-query-entry.ts": `import { plainValue, secondValue, ns } from './cached-query-barrel';`,
	}
	ctx := contextsForFiles(t, files, "cached-query-entry.ts")[0]
	source := modules.SourceFromSpecifier(firstImportSpecifier(t, ctx.SourceFile))

	// Populate the cached ExportMap for cached-query-barrel.ts first.
	exports, ok := import_utils.GetExportMap(ctx, source)
	if !ok || exports.Get("ns") == nil || exports.Get("ns").Namespace == nil {
		t.Fatalf("expected cached barrel ExportMap with namespace 'ns', ok=%v", ok)
	}

	// With the ExportMap cached, MayHaveNamespaceExport must return exact false
	// for non-namespace barrel exports instead of unconditionally returning true.
	if import_utils.MayHaveNamespaceExport(ctx, source, "plainValue") {
		t.Fatal("MayHaveNamespaceExport(plainValue) = true on cached ExportMap, want false")
	}
	if import_utils.MayHaveNamespaceExport(ctx, source, "secondValue") {
		t.Fatal("MayHaveNamespaceExport(secondValue) = true on cached ExportMap, want false")
	}
	if import_utils.MayHaveNamespaceExport(ctx, source, "absent") {
		t.Fatal("MayHaveNamespaceExport(absent) = true on cached ExportMap, want false")
	}
	if !import_utils.MayHaveNamespaceExport(ctx, source, "ns") {
		t.Fatal("MayHaveNamespaceExport(ns) = false on cached ExportMap, want true")
	}
	if !import_utils.MayHaveExport(ctx, source, "plainValue") || import_utils.MayHaveExport(ctx, source, "absent") {
		t.Fatal("MayHaveExport returned inaccurate presence on cached ExportMap")
	}

	// ResolveExportQuery must resolve the import edge only once across repeated
	// MayHaveNamespaceExport / MayHaveExport checks and a follow-up ExportMap call.
	var resolutions atomic.Int64
	import_utils.ObserveModuleResolutionsForTest(t, lintprogram.FromContext(&ctx), func(originPath tspath.PathKey, _ string) {
		if originPath == ctx.SourceFile.PathKey() {
			resolutions.Add(1)
		}
	})
	query := import_utils.ResolveExportQuery(ctx, source)
	if query.MayHaveNamespaceExport("plainValue") || query.MayHaveNamespaceExport("secondValue") || !query.MayHaveNamespaceExport("ns") {
		t.Fatal("ResolveExportQuery returned unexpected namespace results")
	}
	gotExports, ok := query.ExportMap()
	if !ok || gotExports != exports {
		t.Fatal("ResolveExportQuery.ExportMap did not reuse cached ExportMap")
	}
	if got := resolutions.Load(); got != 1 {
		t.Fatalf("ResolveExportQuery performed %d module resolutions, want 1", got)
	}
}
