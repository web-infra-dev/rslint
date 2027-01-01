package utils

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
)

// ModuleIndex answers what each file of one Program universe says about its own
// exports. That answer depends only on the immutable source generation and
// normalized import settings, so every matching lint pass can reuse it.
//
// What a file *imports* is not here: the core module graph derived from the
// same Program answers that for every rule, not just these. This holds the part
// that is specific to eslint-plugin-import — export maps, and the `import/`
// settings that decide which references count.
//
// The index lives in the universe cache and keys every table by tspath.PathKey,
// retaining zero *program.Program, *ast.SourceFile, or *ast.Node references.
type ModuleIndex struct {
	settings *ModuleSettings

	exports        singleflight.Map[tspath.PathKey, *localExports]
	defaultImports singleflight.Map[tspath.PathKey, defaultImportInfo]
	possibilities  singleflight.Map[tspath.PathKey, exportPossibilities]

	// exportMaps holds the fully merged export maps that turned out not to
	// depend on where the query that built them started. The builder decides
	// which those are; see exportMapOf.
	exportMaps sync.Map // tspath.PathKey -> *ExportMap
}

// indexKey identifies one index. Only the settings appear: they are the one
// input that changes every answer it gives.
type indexKey struct {
	settings string
}

// IndexFor returns the Program universe's import index for these settings,
// building it on the first rule that asks for it.
func IndexFor(ctx rule.RuleContext) *ModuleIndex {
	settings := SettingsFor(ctx)
	return program.CachedByUniverse(program.FromContext(&ctx), indexKey{settings: settings.Key()}, func() *ModuleIndex {
		return newModuleIndex(settings)
	})
}

func newModuleIndex(settings *ModuleSettings) *ModuleIndex {
	return &ModuleIndex{
		settings: settings,
	}
}

// localExportsOf returns what pathKey says about its own exports, with every
// module specifier resolved and none of them followed. The result is shared
// with every other caller and must not be modified.
func (index *ModuleIndex) localExportsOf(sourceProgram *program.Program, pathKey tspath.PathKey) *localExports {
	if index == nil || pathKey == "" {
		return nil
	}
	return index.exports.Get(pathKey, func() *localExports {
		return collectLocalExports(sourceProgram, fileExportRecordFor(sourceProgram, pathKey), index.settings)
	})
}

// cachedExportMap returns the merged export map of a file whose closure was
// found to be free of re-export cycles, or nil when there is none to reuse.
// The result is read-only: every caller shares it.
func (index *ModuleIndex) cachedExportMap(pathKey tspath.PathKey) *ExportMap {
	if index == nil || pathKey == "" {
		return nil
	}
	if stored, ok := index.exportMaps.Load(pathKey); ok {
		exports, _ := stored.(*ExportMap)
		return exports
	}
	return nil
}

func (index *ModuleIndex) storeExportMap(pathKey tspath.PathKey, exports *ExportMap) {
	if index == nil || pathKey == "" {
		return
	}
	index.exportMaps.LoadOrStore(pathKey, exports)
}
