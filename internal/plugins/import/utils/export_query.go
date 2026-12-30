package utils

import (
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// Only module-local facts belong here. Following re-exports for each requested
// name repeats graph work on wide barrels and on queries from different roots.
type exportPossibilities struct {
	names map[string]bool // Presence declares a name; true permits namespace metadata.
	star  bool
}

// ExportQuery holds the pre-resolved target of one authored module request so
// repeated conservative export checks (and an optional follow-up ExportMap
// fetch) do not re-resolve the module specifier.
type ExportQuery struct {
	sourceProgram *program.Program
	index         *ModuleIndex
	link          exportLink
	cached        *ExportMap
	possible      exportPossibilities
	hasPossible   bool
}

// ResolveExportQuery resolves source from ctx.SourceFile once for repeated
// MayHaveExport / MayHaveNamespaceExport queries on the same import.
func ResolveExportQuery(ctx rule.RuleContext, source modules.Source) ExportQuery {
	sourceProgram := program.FromContext(&ctx)
	index := IndexFor(ctx)
	link := resolveExportLink(sourceProgram, ctx.SourceFile, index.settings, source)
	var cached *ExportMap
	if link.Resolved && link.View != moduleViewDefaultOnly && link.TargetInUniverse {
		cached = index.cachedExportMap(link.TargetPathKey)
	}
	return ExportQuery{
		sourceProgram: sourceProgram,
		index:         index,
		link:          link,
		cached:        cached,
	}
}

// MayHaveExport only rules out a definitely absent name on this pre-resolved request.
func (q *ExportQuery) MayHaveExport(name string) bool {
	return q.mayHave(name, false)
}

// MayHaveNamespaceExport is the same conservative query for namespace metadata.
func (q *ExportQuery) MayHaveNamespaceExport(name string) bool {
	return q.mayHave(name, true)
}

// ExportMap returns the full ExportMap for this pre-resolved request without
// repeating module resolution.
func (q *ExportQuery) ExportMap() (*ExportMap, bool) {
	if !q.link.Resolved {
		return nil, false
	}
	if q.link.View == moduleViewDefaultOnly {
		return defaultOnlyExportMap(), true
	}
	exports := q.cached
	if exports == nil {
		exports = newExportBuilder(q.index, q.sourceProgram).exportMapOf(q.link.TargetPathKey)
	}
	if q.link.NodeDefault && !exports.implicitDefault {
		view := *exports
		view.implicitDefault = true
		return &view, true
	}
	return exports, true
}

// MayHaveExport only rules out a definitely absent name. Possible exports and
// unknown edges still require GetExportMap for ordering, metadata and validity.
func MayHaveExport(ctx rule.RuleContext, source modules.Source, name string) bool {
	query := ResolveExportQuery(ctx, source)
	return query.mayHave(name, false)
}

// MayHaveNamespaceExport is the same conservative query for namespace metadata.
func MayHaveNamespaceExport(ctx rule.RuleContext, source modules.Source, name string) bool {
	query := ResolveExportQuery(ctx, source)
	return query.mayHave(name, true)
}

func (q *ExportQuery) mayHave(name string, namespaceOnly bool) bool {
	if !q.link.Resolved {
		return true
	}
	if q.link.View == moduleViewDefaultOnly {
		return !namespaceOnly && name == defaultExportName
	}
	if !q.link.TargetInUniverse {
		return true
	}
	if q.cached != nil {
		meta := q.cached.Get(name)
		if namespaceOnly {
			return meta != nil && meta.Namespace != nil
		}
		return meta != nil || (q.cached.hasUnknown && name != defaultExportName) ||
			(name == defaultExportName && (q.cached.implicitDefault || q.link.NodeDefault))
	}
	if !q.hasPossible {
		q.possible = q.index.possibilities.Get(q.link.TargetPathKey, func() exportPossibilities {
			return localExportPossibilities(q.index.localExportsOf(q.sourceProgram, q.link.TargetPathKey))
		})
		q.hasPossible = true
	}
	namespace, exists := q.possible.names[name]
	return q.possible.star && name != defaultExportName || exists && (!namespaceOnly || namespace)
}

func localExportPossibilities(local *localExports) exportPossibilities {
	possible := exportPossibilities{names: make(map[string]bool)}
	namespaces := make(map[string]bool)
	for _, binding := range local.Imports {
		if binding.NamespaceName != "" && binding.Link.Resolved {
			namespaces[binding.NamespaceName] = true
		}
	}
	add := func(name string, namespace bool) {
		// Later exports may overwrite earlier metadata in the full map. Keep
		// their union here: this filter only proves absence, never precedence.
		possible.names[name] = possible.names[name] || namespace
	}
	for _, step := range local.Steps {
		switch step.Kind {
		case exportStepNames:
			for _, name := range step.Names {
				add(name, false)
			}
		case exportStepLocalDefault:
			add(defaultExportName, namespaces[step.Local])
		case exportStepNamed:
			for _, spec := range step.Specs {
				namespace := namespaces[spec.LocalIdent]
				if step.FromModule {
					// The target decides whether this alias carries namespace
					// metadata. Leave that graph-dependent answer to ExportMap.
					namespace = !step.Link.Resolved || !spec.LocalOK || step.Link.View != moduleViewDefaultOnly
				}
				add(spec.Exported, namespace)
			}
		case exportStepStar:
			possible.star = possible.star || (!step.Link.Resolved && !step.Link.NoExportMap) || (step.Link.Resolved && step.Link.View != moduleViewDefaultOnly)
		}
	}
	return possible
}
