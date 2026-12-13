package utils

import (
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// CompileModuleSettings gives external tests the compiled form of raw
// `import/` settings, which production callers reach through SettingsFor.
var CompileModuleSettings = compileModuleSettings

// CollectLocalExportsForTest exercises collectLocalExports directly in
// benchmarks without growing the Program-scoped ModuleIndex cache.
func CollectLocalExportsForTest(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings) int {
	return len(collectLocalExports(sourceProgram, sourceFile, settings).Imports)
}

// LocalExportDocsMapCountForTest counts export steps on sourceFile that
// allocated a non-nil Docs map, verifying uncommented declarations allocate none.
func LocalExportDocsMapCountForTest(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings) int {
	count := 0
	for _, step := range collectLocalExports(sourceProgram, sourceFile, settings).Steps {
		if step.Docs != nil {
			count++
		}
	}
	return count
}

// ExportLookupRootLocalForTest returns lookup's cached root *localExports (or
// untyped nil when rootLocal has not been loaded yet).
func ExportLookupRootLocalForTest(lookup ExportLookup) any {
	if lookup.rootLocal == nil {
		return nil
	}
	return lookup.rootLocal
}

var (
	resolveObserversOnce sync.Once
	resolveObservers     collections.SyncMap[*program.Program, func(*ast.SourceFile, modules.Source)]
)

// ObserveModuleResolutionsForTest invokes fn for every Program.ResolveModule
// call made by import/utils against sourceProgram during t.
func ObserveModuleResolutionsForTest(
	t testing.TB,
	sourceProgram *program.Program,
	fn func(origin *ast.SourceFile, source modules.Source),
) {
	resolveObserversOnce.Do(func() {
		dispatch := func(prog *program.Program, origin *ast.SourceFile, source modules.Source) {
			if observer, ok := resolveObservers.Load(prog); ok && observer != nil {
				observer(origin, source)
			}
		}
		resolveModuleObserver.Store(&dispatch)
	})
	resolveObservers.Store(sourceProgram, fn)
	t.Cleanup(func() {
		resolveObservers.Delete(sourceProgram)
	})
}
