package program_test

import (
	"strings"
	"testing"

	lintprogram "github.com/web-infra-dev/rslint/internal/program"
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
