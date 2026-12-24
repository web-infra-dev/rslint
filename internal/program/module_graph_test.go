package program_test

import (
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

func TestNilProgramProducesEmptyModuleGraph(t *testing.T) {
	var sourceProgram *lintprogram.Program
	graph := sourceProgram.ModuleGraph()
	if graph.Files() != nil {
		t.Fatal("nil Program must produce an empty module graph")
	}
}

func TestModuleGraphRejectsForeignSourceGeneration(t *testing.T) {
	ownerRaw, _ := specifierCacheProgram(t, specifierCacheFiles(false))
	foreignRaw, _ := specifierCacheProgram(t, specifierCacheFiles(false))
	ownerFile := ownerRaw.GetSourceFile(specifierCacheImporter)
	foreignFile := foreignRaw.GetSourceFile(specifierCacheImporter)
	if ownerFile == nil || foreignFile == nil || ownerFile == foreignFile {
		t.Fatal("fixture did not create distinct source generations")
	}

	graph := lintprogram.NewFromCompiler(ownerRaw).ModuleGraph()
	if references := graph.References(foreignFile, lintprogram.ESModuleReferences); references != nil {
		t.Fatalf("foreign source produced module references: %+v", references)
	}
	references := graph.References(ownerFile, lintprogram.ESModuleReferences)
	if len(references) != 1 || references[0].Target == nil || references[0].Target.FileName() != specifierCacheTarget {
		t.Fatalf("owned source module references = %+v", references)
	}
}

func TestModuleGraphFiltersUnresolvedExpressionShapes(t *testing.T) {
	files := specifierCacheFiles(false)
	files[specifierCacheImporter] = "import(('./target')); import(`./target`); import('./target' as string); import(1); import(dynamic); require(dynamic); define(['./target', dynamic]);"
	raw, _ := specifierCacheProgram(t, files)
	file := specifierCacheFile(t, raw)
	graph := lintprogram.NewFromCompiler(raw).ModuleGraph()
	references := graph.References(file, lintprogram.AllModuleReferences)
	if len(references) != 3 {
		t.Fatalf("module graph retained non-string sources: %+v", references)
	}
	for _, reference := range references {
		if reference.Text() != "./target" || reference.Target == nil || reference.Target.FileName() != specifierCacheTarget {
			t.Fatalf("unexpected module reference: %+v", reference)
		}
	}
}

func TestModuleGraphNonLiteralOnlyReturnsNil(t *testing.T) {
	files := specifierCacheFiles(false)
	files[specifierCacheImporter] = "import(dynamic); require(dynamic); define([dynamic]);"
	raw, _ := specifierCacheProgram(t, files)
	file := specifierCacheFile(t, raw)
	graph := lintprogram.NewFromCompiler(raw).ModuleGraph()
	if references := graph.References(file, lintprogram.AllModuleReferences); references != nil {
		t.Fatalf("expected nil for file with no string-literal specifiers, got %#v", references)
	}
}

func TestModuleGraphMixedLiteralAndDynamicImportsExactCapacity(t *testing.T) {
	files := specifierCacheFiles(false)
	// Use 3 literals (non-power-of-2) + 1024 dynamic variable imports to catch
	// both len(specifiers) over-allocation (1027) and un-preallocated append growth (4).
	files[specifierCacheImporter] = "import './target';\nimport './target';\nimport './target';\n" + strings.Repeat("import(dynamic);\n", 1024)
	raw, _ := specifierCacheProgram(t, files)
	file := specifierCacheFile(t, raw)
	graph := lintprogram.NewFromCompiler(raw).ModuleGraph()
	references := graph.References(file, lintprogram.AllModuleReferences)
	if len(references) != 3 {
		t.Fatalf("len(references) = %d, want 3", len(references))
	}
	if cap(references) != 3 {
		t.Fatalf("cap(references) = %d, want 3 (backing array should match exact kept literal count)", cap(references))
	}
}

func TestModuleGraphUniverseFilesAndFileReferences(t *testing.T) {
	t.Parallel()

	var nilProgram *lintprogram.Program
	if nilProgram.ModuleGraph().UniverseFiles() != nil {
		t.Fatal("nil Program must return nil UniverseFiles")
	}
	if nilProgram.ModuleGraph().FileReferences("any", lintprogram.AllModuleReferences) != nil {
		t.Fatal("nil Program must return nil FileReferences")
	}

	files := specifierCacheFiles(false)
	files[specifierCacheImporter] = strings.Join([]string{
		`import "./target";`,
		`import type { T } from "./target";`,
		`import data from "./target" with { type: "json" };`,
		`const dyn = import(("./target"));`,
		`const req = require("./target");`,
		`import(variable);`,
	}, "\n")
	raw, _ := specifierCacheProgram(t, files)
	p := lintprogram.NewFromCompiler(raw)
	graph := p.ModuleGraph()

	universe := graph.UniverseFiles()
	sourceFiles := graph.Files()
	if len(universe) != len(sourceFiles) {
		t.Fatalf("len(UniverseFiles) = %d, want %d", len(universe), len(sourceFiles))
	}
	for i, sf := range sourceFiles {
		if universe[i].PathKey != sf.PathKey() || universe[i].FileName != sf.FileName().AsString() {
			t.Fatalf("UniverseFiles[%d] = %+v, want (%q, %q)", i, universe[i], sf.PathKey(), sf.FileName().AsString())
		}
	}

	importer := specifierCacheFile(t, raw)
	target := raw.GetSourceFile(specifierCacheTarget)
	edges := graph.FileReferences(importer.PathKey(), lintprogram.AllModuleReferences)
	if len(edges) != 5 || cap(edges) != 5 {
		t.Fatalf("edges len/cap = %d/%d, want 5/5", len(edges), cap(edges))
	}

	wantLines := []int32{1, 2, 3, 4, 5}
	wantKinds := []lintprogram.ModuleReferenceKind{
		lintprogram.ModuleReferenceImport,
		lintprogram.ModuleReferenceImport,
		lintprogram.ModuleReferenceImport,
		lintprogram.ModuleReferenceDynamicImport,
		lintprogram.ModuleReferenceRequire,
	}
	wantTypeOnly := []bool{false, true, false, false, false}
	for i, edge := range edges {
		if edge.Line != wantLines[i] {
			t.Errorf("edge[%d].Line = %d, want %d", i, edge.Line, wantLines[i])
		}
		if edge.Kind != wantKinds[i] {
			t.Errorf("edge[%d].Kind = %v, want %v", i, edge.Kind, wantKinds[i])
		}
		if edge.TypeOnly != wantTypeOnly[i] {
			t.Errorf("edge[%d].TypeOnly = %v, want %v", i, edge.TypeOnly, wantTypeOnly[i])
		}
		if edge.SpecifierText != "./target" {
			t.Errorf("edge[%d].SpecifierText = %q, want ./target", i, edge.SpecifierText)
		}
		if edge.TargetPathKey != target.PathKey() {
			t.Errorf("edge[%d].TargetPathKey = %q, want %q", i, edge.TargetPathKey, target.PathKey())
		}
		if edge.ResolvedPath != target.FileName().AsString() {
			t.Errorf("edge[%d].ResolvedPath = %q, want %q", i, edge.ResolvedPath, target.FileName().AsString())
		}
		if edge.Attributes.Node != nil {
			t.Errorf("edge[%d].Attributes.Node != nil", i)
		}
	}
	if val, ok := edges[2].Attributes.Value("type"); !ok || val != "json" {
		t.Fatalf("edge[2].Attributes.Value(type) = (%q, %v), want (json, true)", val, ok)
	}
	if !edges[3].Dynamic() || edges[0].Dynamic() {
		t.Fatalf("Dynamic() flags unexpected: edge[3]=%v edge[0]=%v", edges[3].Dynamic(), edges[0].Dynamic())
	}
	if graph.FileReferences(tspath.PathKey("/nonexistent.ts"), lintprogram.AllModuleReferences) != nil {
		t.Fatal("missing pathKey must return nil FileReferences")
	}
	if graph.FileReferences(importer.PathKey(), 0) != nil {
		t.Fatal("zero kinds must return nil FileReferences")
	}
}

func TestModuleGraphFileReferencesDetachSourceFileAndText(t *testing.T) {
	type textSpan struct {
		base uintptr
		end  uintptr
	}
	var weakFiles []weak.Pointer[ast.SourceFile]
	var spans []textSpan
	var retainedEdges []lintprogram.ModuleEdge
	var retainedUniverse []lintprogram.ModuleFileIdentity

	func() {
		files := specifierCacheFiles(false)
		files[specifierCacheImporter] = strings.Join([]string{
			`import a from "./target" with { type: "json", mode: "strict" };`,
			`const b = import("./target", { with: { type: "text" } });`,
			`export { x } from "./target";`,
		}, "\n")
		raw, _ := specifierCacheProgram(t, files)
		p := lintprogram.NewFromCompiler(raw)
		graph := p.ModuleGraph()
		for _, sf := range graph.Files() {
			weakFiles = append(weakFiles, weak.Make(sf))
			txt := sf.Text()
			if len(txt) > 0 {
				base := uintptr(unsafe.Pointer(unsafe.StringData(txt)))
				spans = append(spans, textSpan{base: base, end: base + uintptr(len(txt))})
			}
		}
		retainedUniverse = graph.UniverseFiles()
		importer := specifierCacheFile(t, raw)
		retainedEdges = graph.FileReferences(importer.PathKey(), lintprogram.AllModuleReferences)
	}()

	if len(retainedEdges) != 3 || len(retainedUniverse) == 0 {
		t.Fatalf("expected retained edges (got %d) and universe (got %d)", len(retainedEdges), len(retainedUniverse))
	}

	assertDetached := func(label, s string) {
		t.Helper()
		if s == "" {
			return
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		for _, span := range spans {
			if ptr >= span.base && ptr < span.end {
				t.Errorf("%s (%q) aliases SourceFile.Text() backing buffer", label, s)
			}
		}
	}

	for i, id := range retainedUniverse {
		assertDetached("UniverseFiles.PathKey", id.PathKey.AsString())
		assertDetached("UniverseFiles.FileName", id.FileName)
		_ = i
	}
	for _, edge := range retainedEdges {
		if edge.Attributes.Node != nil {
			t.Errorf("edge %q retained Attributes.Node != nil", edge.SpecifierText)
		}
		assertDetached("edge.SpecifierText", edge.SpecifierText)
		assertDetached("edge.ResolvedPath", edge.ResolvedPath)
		assertDetached("edge.TargetPathKey", edge.TargetPathKey.AsString())
		assertDetached("edge.Attributes.Key", edge.Attributes.Key())
		for _, entry := range edge.Attributes.Entries() {
			assertDetached("edge.Attributes.Entry.Name", entry.Name)
			assertDetached("edge.Attributes.Entry.Value", entry.Value)
		}
		if edge.Attributes.State == modules.AttributesStatic && edge.Attributes.Key() == "" {
			t.Errorf("expected non-empty static attributes key on edge %+v", edge)
		}
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		alive := 0
		for _, wp := range weakFiles {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			runtime.KeepAlive(retainedEdges)
			runtime.KeepAlive(retainedUniverse)
			return
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("ModuleEdge or ModuleFileIdentity pinned one or more *ast.SourceFile values across GC")
}

func TestModuleGraphFileReferencesSingleAndMultiLineNumbers(t *testing.T) {
	t.Parallel()

	files := specifierCacheFiles(false)
	// Cover multiple imports on one line (including multi-byte UTF-8 prefix)
	// plus LF, CRLF, and ECMAScript line separator (U+2028) line breaks.
	files[specifierCacheImporter] = "const prefix = '🚀日本語'; import './target'; import './target'; import('./target');\n" +
		"import './target';\r\n" +
		"export * from './target';\u2028" +
		"export { x } from './target';"
	raw, _ := specifierCacheProgram(t, files)
	p := lintprogram.NewFromCompiler(raw)
	importer := specifierCacheFile(t, raw)
	edges := p.ModuleGraph().FileReferences(importer.PathKey(), lintprogram.ESModuleReferences)
	wantLines := []int32{1, 1, 1, 2, 3, 4}
	if len(edges) != len(wantLines) {
		t.Fatalf("len(edges) = %d, want %d", len(edges), len(wantLines))
	}
	for i, want := range wantLines {
		if edges[i].Line != want {
			t.Errorf("edges[%d].Line = %d, want %d", i, edges[i].Line, want)
		}
	}
}
