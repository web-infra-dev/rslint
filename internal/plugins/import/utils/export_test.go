package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/program"
)

// CompileModuleSettings gives external tests the compiled form of raw
// `import/` settings, which production callers reach through SettingsFor.
var CompileModuleSettings = compileModuleSettings

// CollectLocalExportsForTest exercises collectLocalExports directly in
// benchmarks without growing the Program-scoped ModuleIndex cache.
func CollectLocalExportsForTest(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings) int {
	return len(collectLocalExports(sourceProgram, sourceFile, settings).Imports)
}

// ExportLookupRootLocalForTest returns lookup's cached root *localExports (or
// untyped nil when rootLocal has not been loaded yet).
func ExportLookupRootLocalForTest(lookup ExportLookup) any {
	if lookup.rootLocal == nil {
		return nil
	}
	return lookup.rootLocal
}
