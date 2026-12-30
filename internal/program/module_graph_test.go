package program_test

import (
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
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
	// Cover multiple imports on one line (including multi-byte UTF-8 prefix),
	// leading trivia/comments across line breaks, LF, CRLF, bare CR, LS (U+2028),
	// PS (U+2029), non-terminator U+0085 / 0xE2 UTF-8 characters, and a large
	// trailing body after the final import.
	files[specifierCacheImporter] = strings.Join([]string{
		"const prefix = '🚀日本語—€→\u0085'; import './target'; import './target'; import(('./target'));\n",
		"import './target';\r\n",
		"export * from './target';\r",
		"export { x } from './target';\u2028",
		"import\n/* comment */\n'./target';\u2029",
		"import {\n  a\n} from\n  './target';\n",
		"const req = require('./target');\r\n",
		"define(['./target'], () => {});\n",
		strings.Repeat("export const filler = 'hello world';\n", 4096),
	}, "")
	raw, _ := specifierCacheProgram(t, files)
	p := lintprogram.NewFromCompiler(raw)
	importer := specifierCacheFile(t, raw)
	edges := p.ModuleGraph().FileReferences(importer.PathKey(), lintprogram.AllModuleReferences)
	collected := modules.Collect(importer, lintprogram.AllModuleReferences)

	var wantLines []int32
	for i := range collected {
		specifier := ast.SkipParentheses(collected[i].Specifier())
		if specifier == nil || !ast.IsStringLiteralLike(specifier) {
			continue
		}
		wantLines = append(wantLines, int32(scanner.GetECMALineOfPosition(importer, specifier.Pos())+1))
	}
	if len(edges) != len(wantLines) || len(edges) != 10 {
		t.Fatalf("len(edges) = %d, len(wantLines) = %d, want 10", len(edges), len(wantLines))
	}
	for i, want := range wantLines {
		if edges[i].Line != want {
			t.Errorf("edges[%d].Line = %d, want %d", i, edges[i].Line, want)
		}
	}
}

func TestECMAPrefixLineCursorMatchesScanner(t *testing.T) {
	t.Parallel()

	samples := []struct {
		name string
		text string
	}{
		{name: "empty", text: ""},
		{name: "single line ascii", text: "import './a';"},
		{name: "lf only", text: "a\nb\n\nc\n"},
		{name: "crlf only", text: "a\r\nb\r\n\r\nc\r\n"},
		{name: "bare cr", text: "a\rb\r\rc\r"},
		{name: "mixed cr crlf lf", text: "\r\n\r\r\n\n\r\r\nab\r"},
		{name: "ls and ps", text: "a\u2028b\u2029\u2028\u2029c\u2028"},
		{name: "all terminators and utf8", text: "\uFEFF🚀日本語—€→“\v\f\u0085\nline2\r\nline3\rline4\u2028line5\u2029line6"},
		{name: "invalid utf8 around ls ps", text: string([]byte{0xC2, 0xE2, 0x80, 0xA8, 0xE2, 0x80, 0xE2, 0x80, 0xA9, 0xE2, 0x80, 0xAA, '\r', '\n', 0xFF})},
	}

	for _, sample := range samples {
		t.Run(sample.name, func(t *testing.T) {
			t.Parallel()

			lineStarts := core.ComputeECMALineStarts(sample.text)
			n := len(sample.text)

			// Ascending across every offset including out-of-bounds (-1 and len+1)
			// and mid-terminator byte positions inside CRLF, U+2028, and U+2029.
			asc := make([]int, 0, n+3)
			for pos := -1; pos <= n+1; pos++ {
				asc = append(asc, pos)
			}

			// Descending (every step non-monotonic).
			desc := make([]int, 0, len(asc))
			for i := len(asc) - 1; i >= 0; i-- {
				desc = append(desc, asc[i])
			}

			// Zig-zag (alternates forward, duplicate, and backward jumps across
			// multi-byte terminators).
			zigzag := make([]int, 0, len(asc)*2)
			for i := range asc {
				zigzag = append(zigzag, asc[i], asc[len(asc)-1-i])
			}

			for orderName, positions := range map[string][]int{
				"ascending":  asc,
				"descending": desc,
				"zigzag":     zigzag,
			} {
				res := lintprogram.ECMAPrefixLineOfPositionsForTest(nil, sample.text, positions)
				for i, pos := range positions {
					want := scanner.ComputeLineOfPosition(lineStarts, pos)
					if res.Lines[i] != want {
						t.Fatalf("%s query #%d (pos=%d): got line %d, want %d (text=%q)", orderName, i, pos, res.Lines[i], want, sample.text)
					}
				}
				if res.ScannedBytes > len(sample.text) {
					t.Fatalf("%s scanned %d bytes for %d-byte input (must not re-scan)", orderName, res.ScannedBytes, len(sample.text))
				}
				if orderName == "ascending" && res.FellBackToLineMap {
					t.Fatalf("ascending queries unexpectedly fell back to full-file line map")
				}
			}
		})
	}
}

func TestModuleGraphNestedAMDCommonJSOutOfOrderAvoidsQuadraticScan(t *testing.T) {
	t.Parallel()

	const repeatLines = 512
	line := "require([require('./target').id, './target'], load);\n"
	files := specifierCacheFiles(false)
	files[specifierCacheImporter] = strings.Repeat(line, repeatLines)
	raw, _ := specifierCacheProgram(t, files)
	p := lintprogram.NewFromCompiler(raw)
	importer := specifierCacheFile(t, raw)

	kinds := lintprogram.CommonJSReferences | lintprogram.AMDReferences
	edges := p.ModuleGraph().FileReferences(importer.PathKey(), kinds)
	collected := modules.Collect(importer, kinds)
	if len(edges) != repeatLines*2 {
		t.Fatalf("len(edges) = %d, want %d", len(edges), repeatLines*2)
	}

	positions := make([]int, 0, len(collected))
	wantKinds := make([]lintprogram.ModuleReferenceKind, 0, len(collected))
	for i := range collected {
		specifier := ast.SkipParentheses(collected[i].Specifier())
		if specifier == nil || !ast.IsStringLiteralLike(specifier) {
			continue
		}
		positions = append(positions, specifier.Pos())
		wantKinds = append(wantKinds, collected[i].Kind())
	}
	if len(positions) != len(edges) {
		t.Fatalf("collected %d literal specifiers, got %d edges", len(positions), len(edges))
	}
	// Confirm the collector actually emits outer AMD before nested CommonJS
	// (backward Pos() on every line), which is the pattern that would cause
	// O(N^2) prefix rescanning without line-map fallback.
	if positions[0] <= positions[1] {
		t.Fatalf("expected out-of-order positions for nested AMD+CJS, got %d then %d", positions[0], positions[1])
	}

	for i, edge := range edges {
		wantLine := int32(i/2 + 1)
		if edge.Line != wantLine {
			t.Fatalf("edges[%d].Line = %d, want %d", i, edge.Line, wantLine)
		}
		if edge.Kind != wantKinds[i] {
			t.Fatalf("edges[%d].Kind = %v, want %v (edge order must match collector)", i, edge.Kind, wantKinds[i])
		}
		scannerLine := int32(scanner.GetECMALineOfPosition(importer, positions[i]) + 1)
		if edge.Line != scannerLine {
			t.Fatalf("edges[%d].Line = %d != scanner line %d", i, edge.Line, scannerLine)
		}
	}

	// Verify directly that the cursor switches permanently to the file's cached
	// line map on the first backward query instead of rescanning from byte 0.
	res := lintprogram.ECMAPrefixLineOfPositionsForTest(importer, "", positions)
	if !res.FellBackToLineMap {
		t.Fatal("expected out-of-order nested AMD+CJS positions to switch to cached line map")
	}
	if res.ScannedBytes > len(line) {
		t.Fatalf("cursor scanned %d prefix bytes across %d out-of-order lines, want <= %d (first line only)", res.ScannedBytes, repeatLines, len(line))
	}
	for i, got := range res.Lines {
		if want := i / 2; got != want {
			t.Fatalf("cursor line[%d] = %d, want %d", i, got, want)
		}
	}
}
