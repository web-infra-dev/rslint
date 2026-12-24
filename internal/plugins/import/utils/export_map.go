package utils

import (
	"iter"
	"maps"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslint_utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

const defaultExportName = "default"

type exportMetaState uint8

const (
	exportMetaResolved exportMetaState = iota
	// exportMetaUnavailable marks an explicit re-export whose target had no
	// export map (unresolved, ignored, non-ES, or extension-excluded). Like
	// upstream ExportMap.get returning null, it does not satisfy HasDefault
	// and stops star-export fallback.
	exportMetaUnavailable
	// exportMetaMissing marks an explicit re-export whose inspected target
	// lacked the requested name. Like upstream ExportMap.get returning
	// undefined, it retains its declared name for Has/Names/import/export while
	// still allowing a later star export to supply metadata.
	exportMetaMissing
)

type ExportMeta struct {
	Namespace *ExportMap
	doc       exportDocRef
	state     exportMetaState
}

func (m *ExportMeta) isResolved() bool {
	return m != nil && m.state == exportMetaResolved
}

func (m *ExportMeta) isMissing() bool {
	return m != nil && m.state == exportMetaMissing
}

// ExportMap records the statically visible exports of an ES module. It does
// not enumerate synthetic defaults from CommonJS interop; HasDefault
// includes them when checking whether a default import has a value.
//
// A map handed to a rule is read-only and can share its underlying data with
// other importers, which may be linted concurrently. That is why
// nothing here that writes is exported — only the builder in this package, which
// owns a map until it publishes it, may fill one in.
type ExportMap struct {
	exports                     map[string]*ExportMeta
	names                       []string
	hasUnknown                  bool
	hasUnnamedExport            bool
	hasUnavailableContentMapper bool
	reexports                   map[string]string
	implicitDefault             bool
	docPathKey                  tspath.PathKey
	defaultDoc                  exportDocRef
}

func newExportMap() *ExportMap {
	return &ExportMap{}
}

func (m *ExportMap) Size() int {
	if m == nil {
		return 0
	}
	size := len(m.exports)
	if m.hasUnknown {
		size++
	}
	if m.hasUnnamedExport {
		size++
	}
	return size
}

func (m *ExportMap) Has(name string) bool {
	if m == nil {
		return false
	}
	if _, ok := m.exports[name]; ok {
		return true
	}
	return m.hasUnknown
}

func (m *ExportMap) Get(name string) *ExportMeta {
	if m == nil {
		return nil
	}
	return m.exports[name]
}

// HasDefault checks that the default export resolves to a value, including
// TypeScript interop defaults. Merely declaring a missing re-export does not
// count, unlike Has, which keeps those names for export validation.
func (m *ExportMap) HasDefault() bool {
	if m == nil {
		return false
	}
	meta := m.Get(defaultExportName)
	return m.implicitDefault || meta.isResolved()
}

// HasUnavailableContentMapper reports whether a star re-export in this module's
// closure reached a content-mapper failure stub whose exports are unavailable.
func (m *ExportMap) HasUnavailableContentMapper() bool {
	return m != nil && m.hasUnavailableContentMapper
}

// HasUnnamedExport reports whether this module (or a star dependency) declares
// a non-default export without a simple identifier name, such as a dotted
// namespace inside an `export =` or `export as namespace` block.
func (m *ExportMap) HasUnnamedExport() bool {
	return m != nil && m.hasUnnamedExport
}

// ReexportSource returns the resolved file of an explicit `export { … } from`.
// Star exports and local exports have no direct re-export source.
func (m *ExportMap) ReexportSource(name string) string {
	if m == nil {
		return ""
	}
	return m.reexports[name]
}

// Names enumerates statically known export names, without exposing mutable
// metadata or inventing names for unresolved star exports. Names retain their
// discovery order so diagnostics from re-exports are deterministic.
func (m *ExportMap) Names() iter.Seq[string] {
	if m == nil {
		return slices.Values([]string(nil))
	}
	return slices.Values(m.names)
}

func (m *ExportMap) set(name string, meta *ExportMeta) {
	if m == nil {
		return
	}
	if meta == nil {
		meta = &ExportMeta{}
	}
	if m.exports == nil {
		m.exports = make(map[string]*ExportMeta)
	}
	if _, exists := m.exports[name]; !exists {
		m.names = append(m.names, name)
	}
	m.exports[name] = meta
}

func (m *ExportMap) addUnknown() {
	if m != nil {
		m.hasUnknown = true
	}
}

func (m *ExportMap) mergeFrom(other *ExportMap, includeDefault bool, missingStar *map[string]bool) {
	if m == nil || other == nil {
		return
	}
	if len(other.names) > 0 {
		added := 0
		replaced := false
		for _, name := range other.names {
			if !includeDefault && name == defaultExportName {
				continue
			}
			if _, exists := m.exports[name]; !exists {
				added++
			} else if missingStar != nil && (*missingStar)[name] {
				if meta := other.exports[name]; meta != nil && !meta.isMissing() {
					replaced = true
				}
			}
		}
		if added > 0 {
			if m.exports == nil {
				m.exports = make(map[string]*ExportMeta, added)
			} else if added > max(len(m.exports), cap(m.names)-len(m.exports)) {
				grown := make(map[string]*ExportMeta, len(m.exports)+added)
				maps.Copy(grown, m.exports)
				m.exports = grown
			}
			m.names = slices.Grow(m.names, added)
		}
		if added > 0 || replaced {
			for _, name := range other.names {
				if !includeDefault && name == defaultExportName {
					continue
				}
				meta := other.exports[name]
				if _, exists := m.exports[name]; exists {
					if missingStar == nil || !(*missingStar)[name] || meta == nil || meta.isMissing() {
						continue
					}
					delete(*missingStar, name)
					m.exports[name] = meta
					continue
				}
				m.set(name, meta)
				if missingStar != nil && meta.isMissing() {
					if *missingStar == nil {
						*missingStar = make(map[string]bool)
					}
					(*missingStar)[name] = true
				}
			}
		}
	}
	if other.hasUnknown {
		m.addUnknown()
	}
	if other.hasUnnamedExport {
		m.hasUnnamedExport = true
	}
	if other.hasUnavailableContentMapper {
		m.hasUnavailableContentMapper = true
	}
}

// GetExportMap resolves moduleSpecifier from ctx.SourceFile and returns a
// recursive export map. The second result is false when no export map is
// available, matching eslint-plugin-import's "imports == null" branch.
//
// The map is read-only and may be shared with every other file of the run that
// imports the same module; so may any ExportMeta.Namespace reached through it.
// GetExportMap returns the effective export view of one authored
// module request, including loader semantics selected by import attributes.
func GetExportMap(ctx rule.RuleContext, source modules.Source) (*ExportMap, bool) {
	if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil {
		return nil, false
	}
	return getExportMap(ctx.SourceFile, source, newExportBuilder(IndexFor(ctx), program.FromContext(&ctx)))
}

// exportBuilder carries one query's traversal state over the per-file export
// structures the index holds. building maps a file to the map being filled
// for it, so a module that re-exports its way back to itself sees the partial
// map rather than recursing forever; seen does the same for the name lookup.
//
// It also decides which of the maps it builds outlive the query. A map is
// only a property of its file when nothing in the file's re-export closure
// forms a cycle: inside a cycle, what a module ends up exporting depends on
// which module the query entered from, so those maps stay private to the
// query that built them.
type exportBuilder struct {
	index *ModuleIndex
	// sourceProgram is the source environment every file this builder reaches
	// belongs to. It is held here, on a value that lasts one query, rather
	// than on the index, which can last as long as the Program cache entry and
	// must not keep a Program alive.
	sourceProgram *program.Program
	building      map[tspath.PathKey]*ExportMap
	seen          map[exportKey]bool
	// defaultImport selects eslint-plugin-import/default's text filtering and
	// explicit interop behavior without changing the authored export index.
	defaultImport bool
	// onStack holds the files whose maps are still being filled, so that
	// reaching one again is recognized as a cycle rather than as reuse.
	onStack map[tspath.PathKey]bool
	// unstable holds the files this query finished but found to be in or
	// below a cycle, so that reusing one keeps its dependents unstable too.
	unstable map[tspath.PathKey]bool
	// sawCycle reports whether the file currently being built has reached a
	// cycle so far. It is saved and restored around each nested build.
	sawCycle bool
}

func newExportBuilder(index *ModuleIndex, sourceProgram *program.Program) *exportBuilder {
	return &exportBuilder{
		index:         index,
		sourceProgram: sourceProgram,
	}
}

func (builder *exportBuilder) program() *program.Program {
	if builder == nil {
		return nil
	}
	return builder.sourceProgram
}

func getExportMap(origin *ast.SourceFile, source modules.Source, builder *exportBuilder) (*ExportMap, bool) {
	sourceProgram := builder.program()
	if !sourceProgram.IsValid() || origin == nil || source.Specifier() == nil || !ast.IsStringLiteralLike(source.Specifier()) {
		return nil, false
	}

	link := resolveExportLink(sourceProgram, origin, builder.index.settings, source)
	if !link.Resolved {
		return nil, false
	}
	if link.View == moduleViewDefaultOnly {
		return defaultOnlyExportMap(), true
	}
	exports := builder.exportMapOf(link.TargetPathKey)
	if link.NodeDefault && !exports.implicitDefault {
		// The cached map describes the module. This edge's default must not
		// leak into a CommonJS consumer querying the same module later.
		view := *exports
		view.implicitDefault = true
		return &view, true
	}
	return exports, true
}

// exportMapOf applies a file's export steps in source order. The map is
// registered before the steps run, so a dependency that re-exports its way
// back here merges whatever is complete at that point — which is what
// re-walking the statements would also produce.
//
// A file whose closure turned out to be free of cycles is handed to the index
// afterwards, because its map cannot depend on where the query started: a
// dependency can only be half-built when it is also waiting on this file,
// which is exactly the case a cycle-free closure rules out.
func (builder *exportBuilder) exportMapOf(pathKey tspath.PathKey) *ExportMap {
	if pathKey == "" {
		return newExportMap()
	}
	if existing := builder.building[pathKey]; existing != nil {
		if builder.onStack[pathKey] || builder.unstable[pathKey] {
			builder.sawCycle = true
		}
		return existing
	}
	if cached := builder.index.cachedExportMap(pathKey); cached != nil {
		return cached
	}
	// Cached queries need no traversal state.
	if builder.building == nil {
		builder.building = make(map[tspath.PathKey]*ExportMap)
		builder.onStack = make(map[tspath.PathKey]bool)
		builder.unstable = make(map[tspath.PathKey]bool)
	}

	exports := newExportMap()
	builder.building[pathKey] = exports
	builder.onStack[pathKey] = true
	enclosing := builder.sawCycle
	builder.sawCycle = false

	local := builder.index.localExportsOf(builder.program(), pathKey)
	exports.implicitDefault = local.ImplicitDefault
	exports.hasUnnamedExport = local.HasUnnamedExport
	exports.docPathKey = local.pathKey
	exports.defaultDoc = local.DefaultDoc
	localHint := 0
	for _, step := range local.Steps {
		localHint += len(step.Names) + len(step.Specs)
	}
	if localHint > 8 {
		exports.exports = make(map[string]*ExportMeta, localHint)
		exports.names = make([]string, 0, localHint)
	}
	var missingStar map[string]bool
	for _, step := range local.Steps {
		builder.applyStep(exports, local, step, &missingStar)
	}

	delete(builder.onStack, pathKey)
	if builder.sawCycle {
		builder.unstable[pathKey] = true
	} else {
		builder.index.storeExportMap(pathKey, exports)
	}
	builder.sawCycle = enclosing || builder.sawCycle
	return exports
}

func (builder *exportBuilder) applyStep(exports *ExportMap, local *localExports, step exportStep, missingStar *map[string]bool) {
	switch step.Kind {
	case exportStepNames:
		for _, name := range step.Names {
			if *missingStar != nil {
				delete(*missingStar, name)
			}
			var doc exportDocRef
			if step.DocStmtIdx >= 0 {
				doc = exportDocRef{pathKey: local.pathKey, name: name, stmtIdx: step.DocStmtIdx}
			}
			exports.set(name, &ExportMeta{doc: doc})
		}

	case exportStepLocalDefault:
		var doc exportDocRef
		if step.DocStmtIdx >= 0 {
			doc = exportDocRef{pathKey: local.pathKey, name: defaultExportName, stmtIdx: step.DocStmtIdx}
		}
		if meta, ok := builder.namespaceImportMeta(local, step.Local); ok {
			defaultMeta := *meta
			defaultMeta.doc = doc
			exports.set(defaultExportName, &defaultMeta)
		} else {
			exports.set(defaultExportName, &ExportMeta{doc: doc})
		}

	case exportStepStar:
		if !step.Link.Resolved {
			if !step.Link.NoExportMap {
				exports.addUnknown()
			}
			if step.Link.UnavailableContentMapper {
				exports.hasUnavailableContentMapper = true
			}
			return
		}
		exports.mergeFrom(builder.exportMapForLink(step.Link), false, missingStar)

	case exportStepNamed:
		var dependency *ExportMap
		if step.FromModule && step.Link.Resolved {
			dependency = builder.exportMapForLink(step.Link)
		}
		for _, spec := range step.Specs {
			if !step.FromModule {
				if *missingStar != nil {
					delete(*missingStar, spec.Exported)
				}
				if meta, ok := builder.namespaceImportMeta(local, spec.LocalIdent); ok {
					exports.set(spec.Exported, meta)
				} else {
					exports.set(spec.Exported, nil)
				}
				continue
			}
			if !spec.LocalOK {
				continue
			}
			if *missingStar != nil {
				delete(*missingStar, spec.Exported)
			}
			if dependency == nil {
				exports.set(spec.Exported, &ExportMeta{state: exportMetaUnavailable})
				continue
			}
			if exports.reexports == nil {
				exports.reexports = make(map[string]string)
			}
			exports.reexports[spec.Exported] = step.Link.Path
			// An explicit re-export declares its public name even when its
			// target is missing. Resolving the target only supplies metadata.
			meta := dependency.Get(spec.Local)
			if spec.Local == defaultExportName && (dependency.implicitDefault || step.Link.NodeDefault) && !meta.isResolved() {
				meta = &ExportMeta{doc: dependency.defaultDoc}
			}
			if meta == nil {
				meta = &ExportMeta{state: exportMetaMissing}
				if spec.Local == defaultExportName {
					meta.doc = dependency.defaultDoc
				}
			}
			exports.set(spec.Exported, meta)
		}
	}
}

// namespaceImportMeta finds the `import * as localName` the file re-exports
// under some other name. Every import declaration before the matching one has
// its export map built along the way, so by the time a match is returned the
// maps of all earlier imports exist and stay visible to the rest of this
// query.
func (builder *exportBuilder) namespaceImportMeta(local *localExports, localName string) (*ExportMeta, bool) {
	if localName == "" {
		return nil, false
	}
	for _, binding := range local.resolvedImportsFor(builder.program(), builder.index.settings) {
		if !binding.Link.Resolved {
			continue
		}
		imports := builder.exportMapForLink(binding.Link)
		if binding.NamespaceName == localName {
			return &ExportMeta{Namespace: imports}, true
		}
	}
	return nil, false
}

func (builder *exportBuilder) exportMapForLink(link exportLink) *ExportMap {
	if link.View == moduleViewDefaultOnly {
		return defaultOnlyExportMap()
	}
	return builder.exportMapOf(link.TargetPathKey)
}

func moduleExportName(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	return rslint_utils.GetStaticPropertyName(node)
}
