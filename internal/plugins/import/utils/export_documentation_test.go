package utils

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// Expectations come from Doctrine 2.1.0 with unwrap:true, used by import v2.32.0.
func TestExportDocTags(t *testing.T) {
	tests := []struct {
		name, text, description string
		deprecated, module      bool
	}{
		{"no tags", "* ordinary documentation", "", false, false},
		{"empty", "* @deprecated", "", true, false},
		{"dash", "* @deprecated - use new", "use new", true, false},
		{"multiline", "* @deprecated first\n *   second\n * @returns {number} ok", "first\n  second", true, false},
		{"CRLF", "* @deprecated first\r\n * second", "first\r\nsecond", true, false},
		{"Unicode whitespace", "*\u00a0@deprecated\u00a0old", "old", true, false},
		{"Unicode newline", "* @deprecated first\u2028 * second", "first\u2028second", true, false},
		{"duplicate", "* @deprecated first\n * @deprecated second", "first", true, false},
		{"blank paragraph", "* @deprecated first\n *\n * second", "first\n\nsecond", true, false},
		{"module", "* @module sample\n * @deprecated old module", "old module", true, true},
		{"case-sensitive tag", "* @Deprecated old", "", false, false},
		{"inline text", "* prose @deprecated ignored", "", false, false},
		{"module without deprecation", "* @module sample", "", false, true},
		// Deliberate documented difference: malformed unrelated types are tolerated.
		{"malformed unrelated type", "* @param {broken\n * @deprecated old", "old", true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			deprecation, module := parseExportDoc(test.text)
			if module != test.module || (deprecation != nil) != test.deprecated {
				t.Fatalf("got (%#v, %v), want deprecated=%v, module=%v", deprecation, module, test.deprecated, test.module)
			}
			if deprecation != nil && deprecation.Description != test.description {
				t.Fatalf("description %q, want %q", deprecation.Description, test.description)
			}
		})
	}
}

func TestDocumentationSettingsCacheIdentity(t *testing.T) {
	defaults := moduleSettingsKey(nil)
	disabled := moduleSettingsKey(map[string]any{"import/docstyle": []any{}})
	jsFirst := moduleSettingsKey(map[string]any{"import/docstyle": []any{"jsdoc", "tomdoc"}})
	tomFirst := moduleSettingsKey(map[string]any{"import/docstyle": []any{"tomdoc", "jsdoc"}})
	keys := []string{defaults, disabled, jsFirst, tomFirst}
	for i, key := range keys {
		for j := range i {
			if key == keys[j] {
				t.Fatalf("documentation settings %d and %d share a cache key", i, j)
			}
		}
	}
}

func TestExportDocScannerFastPath(t *testing.T) {
	t.Parallel()

	root := "/doc-fast-path"
	noDepPath := tspath.ResolvePath(root, "no-dep.ts")
	jsdocPath := tspath.ResolvePath(root, "jsdoc-dep.ts")
	tomdocPath := tspath.ResolvePath(root, "tomdoc-dep.ts")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		noDepPath: strings.Join([]string{
			`/** @module sample */`,
			`// Public: normal export`,
			`/** @Deprecated wrong case */`,
			`// deprecated: lowercase`,
			`export const clean = 1;`,
		}, "\n"),
		jsdocPath:  "/** @deprecated use newApi */\nexport const oldJs = 1;\n",
		tomdocPath: "// Deprecated: use newApi\nexport const oldTom = 1;\n",
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{noDepPath, jsdocPath, tomdocPath},
		Host:          hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: &core.CompilerOptions{
			NoLib:  core.TSTrue,
			Module: core.ModuleKindESNext,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	if scanner := newExportDocScanner(p.GetSourceFile(noDepPath)); scanner != nil {
		t.Fatal("expected fast path to skip comment scanning when neither @deprecated nor Deprecated: appears")
	}
	if scanner := newExportDocScanner(p.GetSourceFile(jsdocPath)); scanner == nil {
		t.Fatal("expected scanner when @deprecated appears")
	}
	if scanner := newExportDocScanner(p.GetSourceFile(tomdocPath)); scanner == nil {
		t.Fatal("expected scanner when Deprecated: appears")
	}
}

func TestExportDocFactsDocstyleOrdering(t *testing.T) {
	t.Parallel()

	root := "/docstyle-ordering"
	entryPath := tspath.ResolvePath(root, "entry.ts")
	targetPath := tspath.ResolvePath(root, "target.ts")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		entryPath: `import * as target from "./target"; export { target };`,
		targetPath: strings.Join([]string{
			`// Public: still supported`,
			`/** @deprecated js reason */`,
			`export const publicThenJs = 1;`,
			``,
			`// Deprecated: tom reason`,
			`//`,
			`/** ordinary block comment */`,
			`export const tomThenPlainBlock = 2;`,
			``,
			`// Deprecated: tom only`,
			`export const tomOnly = 3;`,
			``,
			`// Deprecated: tom both`,
			`//`,
			`/** @deprecated js both */`,
			`export const tomAndJs = 4;`,
			``,
			`/* Deprecated: block tom */`,
			`export const blockTom = 5;`,
		}, "\n"),
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{entryPath, targetPath},
		Host:          hostfs.CreateCompilerHost(root, fs),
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
	entry := p.GetSourceFile(entryPath)
	spec := entry.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier
	baseCtx := program.BindContext(rule.RuleContext{SourceFile: entry}, p)
	exports, ok := GetExportMap(baseCtx, modules.SourceFromSpecifier(spec))
	if !ok {
		t.Fatal("GetExportMap returned false")
	}

	ctxWithStyles := func(styles []any) rule.RuleContext {
		ctx := baseCtx
		ctx.Settings = map[string]any{"import/docstyle": styles}
		return ctx
	}

	jsThenTom := ctxWithStyles([]any{"jsdoc", "tomdoc"})
	tomThenJs := ctxWithStyles([]any{"tomdoc", "jsdoc"})
	dupStyles := ctxWithStyles([]any{"jsdoc", "tomdoc", "jsdoc"})
	jsOnly := ctxWithStyles([]any{"jsdoc"})
	tomOnlyCtx := ctxWithStyles([]any{"tomdoc"})
	disabled := ctxWithStyles([]any{})

	depDesc := func(meta *ExportMeta, ctx rule.RuleContext) string {
		if dep := meta.Deprecation(ctx); dep != nil {
			return dep.Description
		}
		return "<nil>"
	}

	cases := []struct {
		name      string
		jsThenTom string
		tomThenJs string
		dupStyles string
		jsOnly    string
		tomOnly   string
		disabled  string
	}{
		{
			name:      "publicThenJs",
			jsThenTom: "<nil>",
			tomThenJs: "js reason",
			dupStyles: "<nil>",
			jsOnly:    "js reason",
			tomOnly:   "<nil>",
			disabled:  "<nil>",
		},
		{
			name:      "tomThenPlainBlock",
			jsThenTom: "tom reason",
			tomThenJs: "<nil>",
			dupStyles: "tom reason",
			jsOnly:    "<nil>",
			tomOnly:   "tom reason",
			disabled:  "<nil>",
		},
		{
			name:      "tomOnly",
			jsThenTom: "tom only",
			tomThenJs: "tom only",
			dupStyles: "tom only",
			jsOnly:    "<nil>",
			tomOnly:   "tom only",
			disabled:  "<nil>",
		},
		{
			name:      "tomAndJs",
			jsThenTom: "tom both",
			tomThenJs: "js both",
			dupStyles: "tom both",
			jsOnly:    "js both",
			tomOnly:   "tom both",
			disabled:  "<nil>",
		},
		{
			name:      "blockTom",
			jsThenTom: "block tom",
			tomThenJs: "<nil>",
			dupStyles: "block tom",
			jsOnly:    "<nil>",
			tomOnly:   "block tom",
			disabled:  "<nil>",
		},
	}

	for _, tc := range cases {
		meta := exports.Get(tc.name)
		if meta == nil {
			t.Fatalf("missing export %q", tc.name)
		}
		checks := []struct {
			label string
			ctx   rule.RuleContext
			want  string
		}{
			{"[jsdoc,tomdoc]", jsThenTom, tc.jsThenTom},
			{"[tomdoc,jsdoc]", tomThenJs, tc.tomThenJs},
			{"[jsdoc,tomdoc,jsdoc]", dupStyles, tc.dupStyles},
			{"[jsdoc]", jsOnly, tc.jsOnly},
			{"[tomdoc]", tomOnlyCtx, tc.tomOnly},
			{"[]", disabled, tc.disabled},
		}
		for _, c := range checks {
			if got := depDesc(meta, c.ctx); got != c.want {
				t.Errorf("%s with %s = %q, want %q", tc.name, c.label, got, c.want)
			}
		}
	}
}

func TestExportSummariesDetachSourceFileAndText(t *testing.T) {
	type textSpan struct {
		base uintptr
		end  uintptr
	}

	var (
		weakFiles         []weak.Pointer[ast.SourceFile]
		spans             []textSpan
		retainedRecords   []*fileExportRecord
		retainedDocs      []*fileExportDocs
		retainedIndex     *ModuleIndex
		retainedMaps      []*ExportMap
		retainedEdges     [][]program.ModuleEdge
		barrelKey         tspath.PathKey
		leafKey           tspath.PathKey
		cjsNsKey          tspath.PathKey
		retainedLeafDocs  *fileExportDocs
		retainedTomDocRef exportDocRef
	)

	func() {
		root := "/detach-summaries"
		entryPath := tspath.ResolvePath(root, "entry.ts")
		barrelPath := tspath.ResolvePath(root, "barrel.ts")
		leafPath := tspath.ResolvePath(root, "leaf.ts")
		cjsNsPath := tspath.ResolvePath(root, "cjs-ns.ts")
		umdPath := tspath.ResolvePath(root, "umd.d.ts")
		jsonPath := tspath.ResolvePath(root, "data.json")

		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			entryPath: strings.Join([]string{
				`import * as b from "./barrel";`,
				`import cjs from "./cjs-ns";`,
				`import data from "./data.json" with { type: "json" };`,
				`import * as u from "./umd";`,
				`export { b, cjs, data, u };`,
			}, "\n"),
			barrelPath: strings.Join([]string{
				`import * as localNs from "./leaf";`,
				`import { helper } from "./leaf";`,
				`export const alpha = helper;`,
				`export * from "./leaf";`,
				`export { renamed as alias } from "./leaf";`,
				`export * as ns from "./leaf";`,
				`export { localNs };`,
				`export default localNs;`,
			}, "\n"),
			leafPath: strings.Join([]string{
				`/** @module leaf`,
				` * @deprecated module reason`,
				` */`,
				`/** @deprecated js reason */`,
				`export const renamed = 1;`,
				`// Deprecated: tom reason`,
				`export const tomExport = 2;`,
				`export const helper = 3;`,
			}, "\n"),
			cjsNsPath: strings.Join([]string{
				`declare namespace ns {`,
				`  /** @deprecated member reason */`,
				`  export const member: number;`,
				`}`,
				`/** @deprecated default reason */`,
				`declare function ns(): void;`,
				`export = ns;`,
			}, "\n"),
			umdPath: strings.Join([]string{
				`/** @deprecated umd reason */`,
				`declare namespace umd {`,
				`  export const value: number;`,
				`}`,
				`export as namespace umd;`,
			}, "\n"),
			jsonPath: `{"ok": true}`,
		})

		p, err := program.NewFromRoots(program.RootOptions{
			RootFileNames: []string{entryPath, barrelPath, leafPath, cjsNsPath, umdPath},
			Host:          hostfs.CreateCompilerHost(root, fs),
			CompilerOptions: &core.CompilerOptions{
				NoLib:                        core.TSTrue,
				Module:                       core.ModuleKindESNext,
				ModuleResolution:             core.ModuleResolutionKindBundler,
				ESModuleInterop:              core.TSTrue, //nolint:staticcheck // Test explicit interop summary extraction.
				AllowSyntheticDefaultImports: core.TSTrue, //nolint:staticcheck // Test synthetic default summary extraction.
			},
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}

		for _, sf := range p.SourceFiles() {
			weakFiles = append(weakFiles, weak.Make(sf))
			txt := sf.Text()
			if len(txt) > 0 {
				base := uintptr(unsafe.Pointer(unsafe.StringData(txt)))
				spans = append(spans, textSpan{base: base, end: base + uintptr(len(txt))})
			}
		}

		entry := p.GetSourceFile(entryPath)
		barrelKey = p.GetSourceFile(barrelPath).PathKey()
		leafKey = p.GetSourceFile(leafPath).PathKey()
		cjsNsKey = p.GetSourceFile(cjsNsPath).PathKey()
		ctx := program.BindContext(rule.RuleContext{SourceFile: entry}, p)
		retainedIndex = IndexFor(ctx)

		graph := p.ModuleGraph()
		for _, id := range graph.UniverseFiles() {
			if rec := fileExportRecordFor(p, id.PathKey); rec != nil {
				retainedRecords = append(retainedRecords, rec)
			}
			if docs := fileExportDocsFor(p, id.PathKey); docs != nil {
				retainedDocs = append(retainedDocs, docs)
			}
			_ = defaultImportAvailableFor(p, id.PathKey)
			retainedEdges = append(retainedEdges, graph.FileReferences(id.PathKey, program.AllModuleReferences))
		}
		retainedLeafDocs = fileExportDocsFor(p, leafKey)

		for _, stmt := range entry.Statements.Nodes {
			if stmt == nil || stmt.Kind != ast.KindImportDeclaration {
				continue
			}
			source := modules.SourceFromSpecifier(stmt.AsImportDeclaration().ModuleSpecifier)
			if m, ok := GetExportMap(ctx, source); ok {
				retainedMaps = append(retainedMaps, m)
				_ = m.Deprecation(ctx)
				_ = m.DefaultDeprecation(ctx)
				for name := range m.Names() {
					_ = m.Get(name).Deprecation(ctx)
				}
			}
			HasDefaultExport(ctx, source)
			FindExport(ctx, source, "alias")
			MayHaveNamespaceExport(ctx, source, "localNs")
		}
		if barrelMap := retainedIndex.cachedExportMap(barrelKey); barrelMap != nil {
			if tomMeta := barrelMap.Get("tomExport"); tomMeta != nil {
				retainedTomDocRef = tomMeta.doc
			}
		}
		if cjsMap := retainedIndex.cachedExportMap(cjsNsKey); cjsMap != nil {
			if dep := cjsMap.DefaultDeprecation(ctx); dep == nil || dep.Description != "default reason" {
				t.Errorf("cjs-ns DefaultDeprecation = %+v, want 'default reason'", dep)
			}
			if dep := cjsMap.Get("member").Deprecation(ctx); dep == nil || dep.Description != "member reason" {
				t.Errorf("cjs-ns member Deprecation = %+v, want 'member reason'", dep)
			}
		}
	}()

	assertDetached := func(label, s string) {
		t.Helper()
		if s == "" {
			return
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		for _, span := range spans {
			if ptr >= span.base && ptr < span.end {
				t.Errorf("%s (%q) aliases a SourceFile.Text() buffer", label, s)
			}
		}
	}

	assertAttrsDetached := func(label string, attrs modules.ImportAttributes) {
		t.Helper()
		if attrs.Node != nil {
			t.Errorf("%s retained Attributes.Node != nil", label)
		}
		assertDetached(label+".Key", attrs.Key())
		for _, e := range attrs.Entries() {
			assertDetached(label+".Entry.Name", e.Name)
			assertDetached(label+".Entry.Value", e.Value)
		}
	}

	assertFactsDetached := func(label string, f exportDocFacts) {
		t.Helper()
		if f.jsdocDep != nil {
			assertDetached(label+".jsdocDep", f.jsdocDep.Description)
		}
		if f.tomdocDep != nil {
			assertDetached(label+".tomdocDep", f.tomdocDep.Description)
		}
	}

	assertDocRefDetached := func(label string, ref exportDocRef) {
		t.Helper()
		assertDetached(label+".pathKey", ref.pathKey.AsString())
		assertDetached(label+".name", ref.name)
	}

	for _, rec := range retainedRecords {
		assertDetached("record.pathKey", rec.pathKey.AsString())
		assertDetached("record.fileName", rec.fileName)
		assertDetached("record.rootedFileName", rec.rootedFileName.AsString())
		syn := rec.syntax
		for _, imp := range syn.imports {
			assertDetached("syntax.import.specifier", imp.ref.specifier)
			assertDetached("syntax.import.namespaceName", imp.namespaceName)
			assertAttrsDetached("syntax.import.attrs", imp.ref.attributes)
		}
		for _, reexport := range syn.reexports {
			assertDetached("syntax.reexport.specifier", reexport.specifier)
			assertAttrsDetached("syntax.reexport.attrs", reexport.attributes)
		}
		for _, step := range syn.steps {
			for _, name := range step.names {
				assertDetached("syntax.step.name", name)
			}
			assertDetached("syntax.step.local", step.local)
			for _, spec := range step.specs {
				assertDetached("syntax.step.spec.Exported", spec.Exported)
				assertDetached("syntax.step.spec.Local", spec.Local)
				assertDetached("syntax.step.spec.LocalIdent", spec.LocalIdent)
			}
		}
	}

	for _, docs := range retainedDocs {
		assertDetached("docs.fileName", docs.fileName)
		if docs.moduleDep != nil {
			assertDetached("docs.moduleDep", docs.moduleDep.Description)
		}
		for _, entry := range docs.byStmt {
			assertFactsDetached("docs.entry.uniform", entry.uniform)
			assertFactsDetached("docs.entry.defaultDoc", entry.defaultDoc)
			for k, v := range entry.members {
				assertDetached("docs.entry.members.key", k)
				assertFactsDetached("docs.entry.members.val", v)
			}
		}
	}

	var checkExportMap func(label string, m *ExportMap, seen map[*ExportMap]bool)
	checkExportMap = func(label string, m *ExportMap, seen map[*ExportMap]bool) {
		if m == nil || seen[m] {
			return
		}
		seen[m] = true
		assertDetached(label+".docPathKey", m.docPathKey.AsString())
		assertDocRefDetached(label+".defaultDoc", m.defaultDoc)
		for _, name := range m.names {
			assertDetached(label+".name", name)
		}
		for k, v := range m.reexports {
			assertDetached(label+".reexport.key", k)
			assertDetached(label+".reexport.val", v)
		}
		for k, meta := range m.exports {
			assertDetached(label+".export.key", k)
			if meta != nil {
				assertDocRefDetached(label+".meta.doc", meta.doc)
				checkExportMap(label+"."+k, meta.Namespace, seen)
			}
		}
	}
	seenMaps := make(map[*ExportMap]bool)
	for _, m := range retainedMaps {
		checkExportMap("exportMap", m, seenMaps)
	}
	retainedIndex.exportMaps.Range(func(_, value any) bool {
		if m, ok := value.(*ExportMap); ok {
			checkExportMap("index.exportMap", m, seenMaps)
		}
		return true
	})
	for _, edges := range retainedEdges {
		for _, edge := range edges {
			assertDetached("edge.SpecifierText", edge.SpecifierText)
			assertDetached("edge.ResolvedPath", edge.ResolvedPath)
			assertDetached("edge.TargetPathKey", edge.TargetPathKey.AsString())
			assertAttrsDetached("edge.Attributes", edge.Attributes)
		}
	}

	// Prove every *ast.SourceFile is collectable while all summaries remain live.
	deadline := time.Now().Add(10 * time.Second)
	collected := false
	for time.Now().Before(deadline) {
		alive := 0
		for _, wp := range weakFiles {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			collected = true
			break
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if !collected {
		t.Fatal("cached import summaries (fileExportRecord / fileExportDocs / ExportMap / ModuleIndex / ModuleEdge) pinned *ast.SourceFile across GC")
	}

	// Verify retained summaries remain fully usable after all SourceFiles were GC'd.
	barrelMap := retainedIndex.cachedExportMap(barrelKey)
	if barrelMap == nil || !barrelMap.Has("alpha") || !barrelMap.Has("alias") || !barrelMap.Has("tomExport") {
		t.Fatalf("retained barrel ExportMap lost expected exports after GC: %+v", barrelMap)
	}
	if meta := barrelMap.Get("localNs"); meta == nil || meta.Namespace == nil || !meta.Namespace.Has("renamed") {
		t.Fatal("retained barrel namespace metadata lost after GC")
	}
	if cjsMap := retainedIndex.cachedExportMap(cjsNsKey); cjsMap == nil || !cjsMap.HasDefault() || !cjsMap.Has("member") {
		t.Fatalf("retained cjs-ns ExportMap lost expected exports after GC: %+v", cjsMap)
	}
	if retainedLeafDocs == nil || retainedLeafDocs.moduleDep == nil || retainedLeafDocs.moduleDep.Description != "module reason" {
		t.Fatalf("retained leaf moduleDep after GC = %+v, want 'module reason'", retainedLeafDocs)
	}
	if dep := retainedLeafDocs.lookup(retainedTomDocRef).resolve([]string{"jsdoc", "tomdoc"}); dep == nil || dep.Description != "tom reason" {
		t.Fatalf("retained TomDoc facts after GC = %+v, want 'tom reason'", dep)
	}

	runtime.KeepAlive(retainedRecords)
	runtime.KeepAlive(retainedDocs)
	runtime.KeepAlive(retainedIndex)
	runtime.KeepAlive(retainedMaps)
	runtime.KeepAlive(retainedEdges)
}

func TestExportSyntaxSkipsUnneededImportsAndSubtreeFacts(t *testing.T) {
	t.Parallel()

	root := "/syntax-laziness"
	authoredWithDynPath := tspath.ResolvePath(root, "authored-dyn.ts")
	dynOnlyPath := tspath.ResolvePath(root, "dyn-only.ts")
	depPath := tspath.ResolvePath(root, "dep.ts")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		depPath: `export const dep = 1;`,
		authoredWithDynPath: strings.Join([]string{
			`import { dep } from "./dep";`,
			`export const load = () => import("./dep");`,
			`export const used = dep;`,
		}, "\n"),
		dynOnlyPath: `const load = () => import("./dep"); void load;`,
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{depPath, authoredWithDynPath, dynOnlyPath},
		Host:          hostfs.CreateCompilerHost(root, fs),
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

	authoredRec := fileExportRecordFor(p, p.GetSourceFile(authoredWithDynPath).PathKey())
	if authoredRec == nil || !authoredRec.syntax.hasAuthoredExternalModule || !authoredRec.syntax.hasExportMapModuleSyntax() {
		t.Fatalf("authored module syntax = %+v", authoredRec)
	}
	// Authored modules short-circuit SubtreeFacts (hasRuntimeDynamicImport stays false)
	// and skip collecting imports/importModes when there are no local identifier exports.
	if authoredRec.syntax.hasRuntimeDynamicImport {
		t.Fatal("authored module unexpectedly computed hasRuntimeDynamicImport")
	}
	if len(authoredRec.syntax.imports) != 0 || len(authoredRec.importModes) != 0 {
		t.Fatalf("file without local ident exports collected imports=%d importModes=%d", len(authoredRec.syntax.imports), len(authoredRec.importModes))
	}

	dynOnlyRec := fileExportRecordFor(p, p.GetSourceFile(dynOnlyPath).PathKey())
	if dynOnlyRec == nil || dynOnlyRec.syntax.hasAuthoredExternalModule || !dynOnlyRec.syntax.hasRuntimeDynamicImport || !dynOnlyRec.syntax.hasExportMapModuleSyntax() {
		t.Fatalf("dynamic-only module syntax = %+v", dynOnlyRec)
	}
}

func TestLazyExportDocsShadowingAndOverwrite(t *testing.T) {
	t.Parallel()

	root := "/lazy-docs-shadowing"
	entryPath := tspath.ResolvePath(root, "entry.ts")
	targetPath := tspath.ResolvePath(root, "target.ts")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		entryPath: `import * as t from "./target"; export { t };`,
		targetPath: strings.Join([]string{
			`/** @deprecated first overload */`,
			`export function cleared(): void;`,
			`export function cleared() {}`,
			``,
			`export function overwritten(): void;`,
			`/** @deprecated second overload */`,
			`export function overwritten() {}`,
			``,
			`export const /** @deprecated first var */ a = 1, b = 2;`,
		}, "\n"),
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{entryPath, targetPath},
		Host:          hostfs.CreateCompilerHost(root, fs),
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
	entry := p.GetSourceFile(entryPath)
	ctx := program.BindContext(rule.RuleContext{SourceFile: entry}, p)
	exports, ok := GetExportMap(ctx, modules.SourceFromSpecifier(entry.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier))
	if !ok {
		t.Fatal("GetExportMap returned false")
	}

	if dep := exports.Get("cleared").Deprecation(ctx); dep != nil {
		t.Fatalf("cleared Deprecation = %+v, want nil (later non-deprecated declaration overwrote earlier)", dep)
	}
	if dep := exports.Get("overwritten").Deprecation(ctx); dep == nil || dep.Description != "second overload" {
		t.Fatalf("overwritten Deprecation = %+v, want 'second overload'", dep)
	}
	if dep := exports.Get("a").Deprecation(ctx); dep == nil || dep.Description != "first var" {
		t.Fatalf("a Deprecation = %+v, want 'first var'", dep)
	}
	if dep := exports.Get("b").Deprecation(ctx); dep != nil {
		t.Fatalf("b Deprecation = %+v, want nil", dep)
	}
}

func TestExportDocsUnterminatedBlockCommentNoPanic(t *testing.T) {
	t.Parallel()

	root := "/unterminated-block-comment"
	consumerPath := tspath.ResolvePath(root, "consumer.js")
	depPath := tspath.ResolvePath(root, "dep.js")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		consumerPath: `import {old} from './dep.js'; void old;`,
		depPath:      "/** @deprecated use another value */\nexport const old = 42;\n/*\n",
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{consumerPath, depPath},
		Host:          hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: &core.CompilerOptions{
			NoLib:            core.TSTrue,
			AllowJs:          core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	consumer := p.GetSourceFile(consumerPath)
	depFile := p.GetSourceFile(depPath)
	ctx := program.BindContext(rule.RuleContext{SourceFile: consumer}, p)
	exports, ok := GetExportMap(ctx, modules.SourceFromSpecifier(consumer.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier))
	if !ok {
		t.Fatal("GetExportMap returned false")
	}

	if dep := exports.Deprecation(ctx); dep != nil {
		t.Fatalf("Deprecation on syntactically broken dep = %+v, want nil", dep)
	}
	if dep := exports.Get("old").Deprecation(ctx); dep != nil {
		t.Fatalf("old Deprecation on syntactically broken dep = %+v, want nil", dep)
	}
	docs := fileExportDocsFor(p, depFile.PathKey())
	if docs == nil || !docs.hasSyntaxErr || len(docs.byStmt) != 0 || docs.moduleDep != nil {
		t.Fatalf("fileExportDocs for broken dep = %+v, want hasSyntaxErr=true with empty docs", docs)
	}

	// Also verify commentText directly handles unterminated block comments defensively.
	scanner := newExportDocScanner(depFile)
	if scanner == nil {
		t.Fatal("expected scanner for dep containing @deprecated")
	}
	for _, comment := range scanner.comments {
		_ = scanner.commentText(comment)
	}
}

func TestExportDocsSharesDeprecationTextAcrossDestructuredBindings(t *testing.T) {
	t.Parallel()

	root := "/shared-destructured-docs"
	entryPath := tspath.ResolvePath(root, "entry.ts")
	singleDeclPath := tspath.ResolvePath(root, "single.ts")
	multiDeclPath := tspath.ResolvePath(root, "multi.ts")

	longDesc := strings.Repeat("deprecated-detail-", 256) // > 4 KiB
	var singleNames, multiNames []string
	for i := range 256 {
		singleNames = append(singleNames, fmt.Sprintf("v%d", i))
	}
	for i := range 64 {
		multiNames = append(multiNames, fmt.Sprintf("m%d", i))
	}

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		entryPath: strings.Join([]string{
			`import * as s from "./single";`,
			`import * as m from "./multi";`,
			`export { s, m };`,
		}, "\n"),
		singleDeclPath: fmt.Sprintf("/** @deprecated %s */\nexport const { %s } = {} as any;\n", longDesc, strings.Join(singleNames, ", ")),
		multiDeclPath: fmt.Sprintf(
			"export const /** @deprecated %s */ { %s } = {} as any, /** @deprecated other */ extra = 1, m0 = 2;\n",
			longDesc,
			strings.Join(multiNames, ", "),
		),
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{entryPath, singleDeclPath, multiDeclPath},
		Host:          hostfs.CreateCompilerHost(root, fs),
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

	entry := p.GetSourceFile(entryPath)
	singleFile := p.GetSourceFile(singleDeclPath)
	multiFile := p.GetSourceFile(multiDeclPath)
	ctx := program.BindContext(rule.RuleContext{SourceFile: entry}, p)

	singleExports, ok := GetExportMap(ctx, modules.SourceFromSpecifier(entry.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier))
	if !ok {
		t.Fatal("GetExportMap(single) returned false")
	}
	firstSingle := singleExports.Get("v0").Deprecation(ctx)
	if firstSingle == nil || firstSingle.Description != longDesc {
		t.Fatalf("v0 Deprecation = %+v, want longDesc", firstSingle)
	}
	singleBase := uintptr(unsafe.Pointer(unsafe.StringData(singleFile.Text())))
	singleEnd := singleBase + uintptr(len(singleFile.Text()))
	firstSinglePtr := uintptr(unsafe.Pointer(unsafe.StringData(firstSingle.Description)))
	if firstSinglePtr >= singleBase && firstSinglePtr < singleEnd {
		t.Fatal("single destructured deprecation description aliases SourceFile.Text()")
	}
	for _, name := range singleNames[1:] {
		got := singleExports.Get(name).Deprecation(ctx)
		if got != firstSingle || unsafe.StringData(got.Description) != unsafe.StringData(firstSingle.Description) {
			t.Fatalf("%s did not share detached Deprecation with v0", name)
		}
	}
	singleDocs := fileExportDocsFor(p, singleFile.PathKey())
	if singleDocs == nil || len(singleDocs.byStmt) != 1 || singleDocs.byStmt[0].members != nil || !singleDocs.byStmt[0].uniform.hasDeprecation() {
		t.Fatalf("single-declarator destructuring should use uniform entry without members map: %+v", singleDocs)
	}

	multiExports, ok := GetExportMap(ctx, modules.SourceFromSpecifier(entry.Statements.Nodes[1].AsImportDeclaration().ModuleSpecifier))
	if !ok {
		t.Fatal("GetExportMap(multi) returned false")
	}
	// Later non-deprecated declarator `m0 = 2` overrides earlier deprecated `m0`.
	if dep := multiExports.Get("m0").Deprecation(ctx); dep != nil {
		t.Fatalf("overridden m0 Deprecation = %+v, want nil", dep)
	}
	firstMulti := multiExports.Get("m1").Deprecation(ctx)
	if firstMulti == nil || firstMulti.Description != longDesc {
		t.Fatalf("m1 Deprecation = %+v, want longDesc", firstMulti)
	}
	multiBase := uintptr(unsafe.Pointer(unsafe.StringData(multiFile.Text())))
	multiEnd := multiBase + uintptr(len(multiFile.Text()))
	firstMultiPtr := uintptr(unsafe.Pointer(unsafe.StringData(firstMulti.Description)))
	if firstMultiPtr >= multiBase && firstMultiPtr < multiEnd {
		t.Fatal("multi destructured deprecation description aliases SourceFile.Text()")
	}
	for _, name := range multiNames[2:] {
		got := multiExports.Get(name).Deprecation(ctx)
		if got != firstMulti || unsafe.StringData(got.Description) != unsafe.StringData(firstMulti.Description) {
			t.Fatalf("%s did not share detached Deprecation with m1", name)
		}
	}
	if dep := multiExports.Get("extra").Deprecation(ctx); dep == nil || dep.Description != "other" {
		t.Fatalf("extra Deprecation = %+v, want 'other'", dep)
	}
}

func TestExportDocsSharesParentCommentAcrossMultiVarAndNamespaceMembers(t *testing.T) {
	t.Parallel()

	root := "/shared-parent-comment-docs"
	entryPath := tspath.ResolvePath(root, "entry.ts")
	commaVarsPath := tspath.ResolvePath(root, "comma-vars.ts")
	namespacePath := tspath.ResolvePath(root, "namespace-api.ts")

	longDesc := strings.Repeat("shared-parent-deprecation-", 200) // > 5 KiB

	var commaDecls []string
	var commaNames []string
	for i := range 256 {
		name := fmt.Sprintf("v%d", i)
		commaNames = append(commaNames, name)
		commaDecls = append(commaDecls, name+" = 1")
	}
	commaDecls = append(commaDecls, "/** @deprecated local override */ localOver = 1")
	commaDecls = append(commaDecls, "/* non-deprecated note */ localClean = 1")
	commaVarsCode := fmt.Sprintf("/** @deprecated %s */\nexport const %s;\n", longDesc, strings.Join(commaDecls, ", "))

	var nsMembers strings.Builder
	var nsVarNames []string
	for i := range 256 {
		name := fmt.Sprintf("m%d", i)
		nsVarNames = append(nsVarNames, name)
		fmt.Fprintf(&nsMembers, "  export const %s: number;\n", name)
	}
	nsMembers.WriteString("  /** @deprecated member override */\n  export function memberOver(): void;\n")
	nsMembers.WriteString("  /* non-deprecated member note */\n  export function memberClean(): void;\n")
	namespaceCode := fmt.Sprintf("/** @deprecated %s */\ndeclare namespace api {\n%s}\nexport = api;\n", longDesc, nsMembers.String())

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		entryPath: strings.Join([]string{
			`import * as cv from "./comma-vars";`,
			`import * as api from "./namespace-api";`,
			`export { cv, api };`,
		}, "\n"),
		commaVarsPath: commaVarsCode,
		namespacePath: namespaceCode,
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{entryPath, commaVarsPath, namespacePath},
		Host:          hostfs.CreateCompilerHost(root, fs),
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

	entry := p.GetSourceFile(entryPath)
	commaFile := p.GetSourceFile(commaVarsPath)
	nsFile := p.GetSourceFile(namespacePath)
	ctx := program.BindContext(rule.RuleContext{SourceFile: entry}, p)

	assertDetachedFrom := func(label, desc string, sf *ast.SourceFile) {
		t.Helper()
		base := uintptr(unsafe.Pointer(unsafe.StringData(sf.Text())))
		end := base + uintptr(len(sf.Text()))
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(desc)))
		if ptr >= base && ptr < end {
			t.Fatalf("%s aliases %s text buffer", label, sf.FileName())
		}
	}

	// 1. Comma-separated multi-declarator variables inheriting parent @deprecated comment.
	commaExports, ok := GetExportMap(ctx, modules.SourceFromSpecifier(entry.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier))
	if !ok {
		t.Fatal("GetExportMap(comma-vars) returned false")
	}
	firstComma := commaExports.Get("v0").Deprecation(ctx)
	if firstComma == nil || firstComma.Description != longDesc {
		t.Fatalf("v0 Deprecation = %+v, want longDesc", firstComma)
	}
	assertDetachedFrom("comma-vars v0", firstComma.Description, commaFile)
	for _, name := range commaNames[1:] {
		got := commaExports.Get(name).Deprecation(ctx)
		if got != firstComma || unsafe.StringData(got.Description) != unsafe.StringData(firstComma.Description) {
			t.Fatalf("comma-vars %s did not share detached *Deprecation with v0", name)
		}
	}
	if dep := commaExports.Get("localOver").Deprecation(ctx); dep == nil || dep.Description != "local override" {
		t.Fatalf("localOver Deprecation = %+v, want 'local override'", dep)
	}
	if dep := commaExports.Get("localClean").Deprecation(ctx); dep != nil {
		t.Fatalf("localClean Deprecation = %+v, want nil (local non-deprecated comment suppresses parent)", dep)
	}

	// 2. TypeScript `export = api` namespace variable members inheriting parent @deprecated comment.
	nsExports, ok := GetExportMap(ctx, modules.SourceFromSpecifier(entry.Statements.Nodes[1].AsImportDeclaration().ModuleSpecifier))
	if !ok {
		t.Fatal("GetExportMap(namespace-api) returned false")
	}
	firstNS := nsExports.Get("m0").Deprecation(ctx)
	if firstNS == nil || firstNS.Description != longDesc {
		t.Fatalf("m0 Deprecation = %+v, want longDesc", firstNS)
	}
	assertDetachedFrom("namespace-api m0", firstNS.Description, nsFile)
	for _, name := range nsVarNames[1:] {
		got := nsExports.Get(name).Deprecation(ctx)
		if got != firstNS || unsafe.StringData(got.Description) != unsafe.StringData(firstNS.Description) {
			t.Fatalf("namespace-api %s did not share detached *Deprecation with m0", name)
		}
	}
	if dep := nsExports.Get("memberOver").Deprecation(ctx); dep == nil || dep.Description != "member override" {
		t.Fatalf("memberOver Deprecation = %+v, want 'member override'", dep)
	}
	if dep := nsExports.Get("memberClean").Deprecation(ctx); dep != nil {
		t.Fatalf("memberClean Deprecation = %+v, want nil", dep)
	}
}
