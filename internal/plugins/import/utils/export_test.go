package utils

import (
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
)

// CompileModuleSettings gives external tests the compiled form of raw
// `import/` settings, which production callers reach through SettingsFor.
var CompileModuleSettings = compileModuleSettings

// CollectLocalExportsForTest exercises collectLocalExports directly in
// benchmarks without growing the Program-scoped ModuleIndex cache.
func CollectLocalExportsForTest(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings) int {
	rec := fileExportRecordFor(sourceProgram, sourceFile.PathKey())
	return len(collectLocalExports(sourceProgram, rec, settings).Imports)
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
	resolveObservers     collections.SyncMap[*program.Program, func(tspath.PathKey, string)]
)

// ObserveModuleResolutionsForTest invokes fn for every module resolution
// performed by import/utils against sourceProgram during t.
func ObserveModuleResolutionsForTest(
	t testing.TB,
	sourceProgram *program.Program,
	fn func(originPath tspath.PathKey, specifier string),
) {
	resolveObserversOnce.Do(func() {
		dispatch := func(prog *program.Program, originPath tspath.PathKey, specifier string) {
			if observer, ok := resolveObservers.Load(prog); ok && observer != nil {
				observer(originPath, specifier)
			}
		}
		resolveModuleObserver.Store(&dispatch)
	})
	resolveObservers.Store(sourceProgram, fn)
	t.Cleanup(func() {
		resolveObservers.Delete(sourceProgram)
	})
}
