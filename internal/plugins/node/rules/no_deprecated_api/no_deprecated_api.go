package no_deprecated_api

import (
	"cmp"
	_ "embed"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

//go:embed no_deprecated_api.schema.json
var schemaJSON []byte

type replacement struct{ name, supported string }
type deprecatedAPI struct {
	path, kind, since, removed, replacement string
	alternatives                            []replacement
	global                                  bool
}

type deprecatedEntry struct {
	order         int
	name          string
	api           deprecatedAPI
	staticMessage rule.RuleMessage
}

type deprecatedSpecValue struct {
	read, call, construct int // 1-based index into deprecatedEntries (0 = none)
}

type compiledDeprecatedSpecs struct {
	globals         *referencetracker.GlobalTraceSpec[deprecatedSpecValue]
	globalPreFilter []string
	modules         *nodeutil.ModuleTraceSpec[deprecatedSpecValue]
}

type deprecatedSpecsCacheKey struct {
	globalIgnores string
	moduleIgnores string
}

const maxCachedDeprecatedSpecs = 64

var (
	deprecatedEntries      []deprecatedEntry
	defaultDeprecatedSpecs *compiledDeprecatedSpecs

	deprecatedSpecsCacheMu sync.RWMutex
	deprecatedSpecsCache   = make(map[deprecatedSpecsCacheKey]*compiledDeprecatedSpecs)
)

func init() {
	deprecatedEntries = make([]deprecatedEntry, len(deprecatedAPIs))
	for order, api := range deprecatedAPIs {
		name := api.path
		switch api.kind {
		case "call":
			name += "()"
		case "construct":
			name = "new " + name + "()"
		}
		entry := deprecatedEntry{
			order: order,
			name:  name,
			api:   api,
		}
		if len(api.alternatives) == 0 {
			entry.staticMessage = api.message(name, npmsemver.Range{})
		}
		deprecatedEntries[order] = entry
	}
	defaultDeprecatedSpecs = compileDeprecatedSpecs(nil, nil)
}

func getCompiledDeprecatedSpecs(ignoreGlobalItems, ignoreModuleItems []any) *compiledDeprecatedSpecs {
	globalKey := nodeutil.NormalizeIgnoreKey(ignoreGlobalItems)
	moduleKey := nodeutil.NormalizeIgnoreKey(ignoreModuleItems)
	if globalKey == "" && moduleKey == "" {
		return defaultDeprecatedSpecs
	}
	key := deprecatedSpecsCacheKey{
		globalIgnores: globalKey,
		moduleIgnores: moduleKey,
	}
	deprecatedSpecsCacheMu.RLock()
	cached := deprecatedSpecsCache[key]
	deprecatedSpecsCacheMu.RUnlock()
	if cached != nil {
		return cached
	}
	compiled := compileDeprecatedSpecs(
		nodeutil.IgnoreSet(ignoreGlobalItems),
		nodeutil.IgnoreSet(ignoreModuleItems),
	)
	deprecatedSpecsCacheMu.Lock()
	if existing := deprecatedSpecsCache[key]; existing != nil {
		deprecatedSpecsCacheMu.Unlock()
		return existing
	}
	if len(deprecatedSpecsCache) < maxCachedDeprecatedSpecs {
		deprecatedSpecsCache[key] = compiled
	}
	deprecatedSpecsCacheMu.Unlock()
	return compiled
}

func compileDeprecatedSpecs(ignoredGlobals, ignoredModules map[string]struct{}) *compiledDeprecatedSpecs {
	globals := map[string]*referencetracker.TraceSpec[deprecatedSpecValue]{}
	modules := map[string]*referencetracker.TraceSpec[deprecatedSpecValue]{}

	for order, entry := range deprecatedEntries {
		ignored := ignoredModules
		traces := modules
		if entry.api.global {
			ignored = ignoredGlobals
			traces = globals
		}
		if _, skip := ignored[entry.name]; skip {
			continue
		}
		var spec *referencetracker.TraceSpec[deprecatedSpecValue]
		for _, part := range strings.Split(entry.api.path, ".") {
			spec = traces[part]
			if spec == nil {
				spec = &referencetracker.TraceSpec[deprecatedSpecValue]{
					Properties: map[string]*referencetracker.TraceSpec[deprecatedSpecValue]{},
				}
				traces[part] = spec
			}
			traces = spec.Properties
		}
		idx := order + 1
		switch entry.api.kind {
		case "read":
			spec.Events |= referencetracker.EventRead
			spec.Value.read = idx
		case "call":
			spec.Events |= referencetracker.EventCall
			spec.Value.call = idx
		case "construct":
			spec.Events |= referencetracker.EventConstruct
			spec.Value.construct = idx
		}
	}

	compiled := &compiledDeprecatedSpecs{}
	if len(globals) > 0 {
		compiled.globals = referencetracker.NewGlobalTraceSpec(globals)
		preFilter := make([]string, 0, len(referencetracker.GlobalObjectNames)+len(globals))
		preFilter = append(preFilter, referencetracker.GlobalObjectNames[:]...)
		preFilter = append(preFilter, slices.Sorted(maps.Keys(globals))...)
		compiled.globalPreFilter = preFilter
	}
	if len(modules) > 0 {
		compiled.modules = nodeutil.NewModuleTraceSpec(modules)
	}
	return compiled
}

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-deprecated-api.js
var NoDeprecatedAPIRule = rule.Rule{
	Name:   "node/no-deprecated-api",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		return rule.RuleListeners{rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			ignoreGlobalItems, _ := opts["ignoreGlobalItems"].([]any)
			ignoreModuleItems, _ := opts["ignoreModuleItems"].([]any)
			compiled := getCompiledDeprecatedSpecs(ignoreGlobalItems, ignoreModuleItems)
			if compiled.globals == nil && compiled.modules.IsEmpty() {
				return
			}
			var version npmsemver.Range
			versionReady := false
			var dynamicMessages map[int]rule.RuleMessage
			type diagnostic struct {
				node    *ast.Node
				message rule.RuleMessage
				order   int
			}
			var diagnostics []diagnostic

			onEvent := func(ev referencetracker.Event[deprecatedSpecValue]) {
				var idx int
				switch ev.Kind {
				case referencetracker.EventRead:
					idx = ev.Value.read
				case referencetracker.EventCall:
					idx = ev.Value.call
				case referencetracker.EventConstruct:
					idx = ev.Value.construct
				}
				if idx == 0 {
					return
				}
				entry := &deprecatedEntries[idx-1]
				message := entry.staticMessage
				if message.Id == "" {
					if dynamicMessages != nil {
						message = dynamicMessages[entry.order]
					}
					if message.Id == "" {
						if !versionReady {
							version = nodeutil.ConfiguredNodeVersion(ctx, opts)
							versionReady = true
						}
						message = entry.api.message(entry.name, version)
						if dynamicMessages == nil {
							dynamicMessages = map[int]rule.RuleMessage{}
						}
						dynamicMessages[entry.order] = message
					}
				}
				diagnostics = append(diagnostics, diagnostic{ev.Node, message, entry.order})
			}

			var tracker *referencetracker.Tracker
			if compiled.globals != nil && nodeutil.MayHaveAnyDeclaredGlobal(ctx, compiled.globalPreFilter) {
				tracker = referencetracker.New(ctx)
				referencetracker.NewSpecTracker(tracker, onEvent).TrackGlobals(compiled.globals)
			}
			if !compiled.modules.IsEmpty() {
				nodeutil.TrackModuleSpecs(ctx, tracker, compiled.modules, onEvent)
			}
			slices.SortStableFunc(diagnostics, func(a, b diagnostic) int {
				if a.node == b.node && a.node.Kind == ast.KindExportDeclaration {
					// Export-all reports share a range. Preserve the upstream API table's
					// order instead of the shared tracker's map enumeration order.
					return cmp.Compare(a.order, b.order)
				}
				return cmp.Compare(a.node.Pos(), b.node.Pos())
			})
			for _, diagnostic := range diagnostics {
				ctx.ReportNode(diagnostic.node, diagnostic.message)
			}
		}}
	},
}

func (api deprecatedAPI) message(name string, version npmsemver.Range) rule.RuleMessage {
	label := "'" + name + "'"
	if !api.global && !strings.Contains(api.path, ".") {
		label += " module"
	}
	if api.removed != "" {
		return rule.RuleMessage{Id: "removed", Description: label + " was deprecated since v" + api.since + ", and removed in v" + api.removed + "."}
	}
	replace := api.replacement
	if len(api.alternatives) > 0 {
		var available []string
		for _, alternative := range api.alternatives {
			if version.IsAtLeast(alternative.supported) {
				available = append(available, alternative.name)
			}
		}
		replace = strings.Join(available, " or ")
	}
	if replace != "" {
		replace = ". Use " + replace + " instead"
	}
	return rule.RuleMessage{Id: "deprecated", Description: label + " was deprecated since v" + api.since + replace + "."}
}
