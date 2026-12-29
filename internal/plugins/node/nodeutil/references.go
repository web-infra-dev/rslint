package nodeutil

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

// ReferenceTrace describes the reads, calls and constructors a Node rule needs.
// The traversal and event contract are shared with other rule plugins.
type ReferenceTrace = referencetracker.Trace

// ReferenceTracker adds Node module entry points to the shared API tracker.
// Module names, builtin aliases and legacy ESM behavior stay in this adapter.
type ReferenceTracker struct {
	*referencetracker.Tracker
	ctx rule.RuleContext
}

func NewReferenceTracker(ctx rule.RuleContext) *ReferenceTracker {
	return &ReferenceTracker{Tracker: referencetracker.New(ctx), ctx: ctx}
}

func constantStringArg(ctx rule.RuleContext, node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if node.Kind == ast.KindStringLiteral {
		return node.Text(), true
	}
	return rulectx.WithoutScope(ctx).EvalToString(node)
}

func readReference(trace *ReferenceTrace, node *ast.Node) {
	if trace.Read != nil {
		trace.Read(node)
	}
}

var moduleLoaderGlobalNames = []string{"require", "process", "global", "globalThis", "self", "window"}

// MayHaveModuleLoader uses a zero-alloc identifier pre-filter to skip files
// that cannot reference require or process.getBuiltinModule, including through
// a computed property on a global object.
func MayHaveModuleLoader(file *ast.SourceFile) bool {
	return utils.SourceFileMayHaveAnyIdentifier(file, moduleLoaderGlobalNames...)
}

// MayHaveAnyDeclaredGlobal reports whether any declared global in names could
// appear in ctx.SourceFile. Undeclared globals are skipped. For small root sets
// it runs a zero-alloc text pre-filter before querying ctx.Globals so lazy
// inline `/* global */` directives are never parsed on non-matching files; for
// larger sets it falls back to Tracker's shared per-file globalNameIndex
// instead of linearly scanning the file once per name.
func MayHaveAnyDeclaredGlobal(ctx rule.RuleContext, names []string) bool {
	const maxPreFilterNames = 10
	if len(names) <= maxPreFilterNames {
		return utils.SourceFileMayHaveMatchingIdentifier(ctx.SourceFile, names, func(name string) bool {
			return ctx.Globals.Access(name).IsDeclared()
		})
	}
	var active [maxPreFilterNames]string
	n := 0
	for _, name := range names {
		if !ctx.Globals.Access(name).IsDeclared() {
			continue
		}
		if n == maxPreFilterNames {
			return true
		}
		active[n] = name
		n++
	}
	if n == 0 {
		return false
	}
	return utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, active[:n]...)
}

// NormalizeIgnoreKey returns a canonical, collision-free cache key for a rule's
// string ignore list. Empty or non-string-only lists return "".
func NormalizeIgnoreKey(raw []any) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) == 1 {
		s, ok := raw[0].(string)
		if !ok {
			return ""
		}
		return strconv.Itoa(len(s)) + ":" + s
	}
	items := make([]string, 0, len(raw))
	for _, entry := range raw {
		if s, ok := entry.(string); ok {
			items = append(items, s)
		}
	}
	if len(items) == 0 {
		return ""
	}
	slices.Sort(items)
	items = slices.Compact(items)
	var b strings.Builder
	for _, item := range items {
		b.WriteString(strconv.Itoa(len(item)))
		b.WriteByte(':')
		b.WriteString(item)
	}
	return b.String()
}

// IgnoreSet converts a rule's raw ignore option array into a string lookup set.
func IgnoreSet(raw []any) map[string]struct{} {
	if len(raw) == 0 {
		return nil
	}
	var set map[string]struct{}
	for _, entry := range raw {
		if s, ok := entry.(string); ok {
			if set == nil {
				set = make(map[string]struct{}, len(raw))
			}
			set[s] = struct{}{}
		}
	}
	return set
}

// TrackModules follows CommonJS, process.getBuiltinModule and legacy ESM imports.
// Builtin node: aliases use the same trace unless an explicit trace overrides it.
func (tracker *ReferenceTracker) TrackModules(traces map[string]*ReferenceTrace) {
	lookup := func(name string) *ReferenceTrace {
		// A rule can give a prefixed module its own availability metadata.
		if trace := traces[name]; trace != nil {
			return trace
		}
		if strings.HasPrefix(name, "node:") {
			if !modules.IsNodeBuiltin(name) {
				return nil
			}
			name = strings.TrimPrefix(name, "node:")
		}
		return traces[name]
	}
	if MayHaveModuleLoader(tracker.ctx.SourceFile) {
		load := func(node *ast.Node) {
			args := node.AsCallExpression().Arguments
			if args == nil || len(args.Nodes) == 0 {
				return
			}
			name, ok := constantStringArg(tracker.ctx, args.Nodes[0])
			if trace := lookup(name); ok && trace != nil {
				readReference(trace, node)
				tracker.TrackExpression(node, trace)
			}
		}
		tracker.TrackGlobals(map[string]*ReferenceTrace{
			"require": {Call: load},
			"process": {Properties: map[string]*ReferenceTrace{
				"getBuiltinModule": {Call: load},
			}},
		})
	}
	for _, node := range tracker.ctx.SourceFile.Statements.Nodes {
		if node.Kind != ast.KindImportDeclaration && node.Kind != ast.KindExportDeclaration {
			continue
		}
		source := ast.GetExternalModuleName(node)
		if source == nil || source.Kind != ast.KindStringLiteral {
			continue
		}
		trace := lookup(source.Text())
		if trace == nil {
			continue
		}
		readReference(trace, node)
		// In legacy mode a namespace's default property aliases the CommonJS
		// export. Reading that alias must not report the module a second time.
		moduleValue := &ReferenceTrace{Properties: trace.Properties, Call: trace.Call, Construct: trace.Construct}
		properties := maps.Clone(trace.Properties)
		if properties == nil {
			properties = map[string]*ReferenceTrace{}
		}
		properties["default"] = moduleValue
		if node.Kind == ast.KindImportDeclaration {
			for _, binding := range utils.GetImportBindingNodes(node) {
				value := moduleValue
				switch binding.Parent.Kind {
				case ast.KindNamespaceImport:
					value = &ReferenceTrace{Properties: properties}
				case ast.KindImportSpecifier:
					imported := binding.Parent.PropertyName()
					if imported == nil {
						imported = binding
					}
					value = properties[imported.Text()]
					if value == nil {
						continue
					}
					readReference(value, binding.Parent)
				}
				tracker.TrackBinding(binding, value)
			}
		} else {
			clause := node.AsExportDeclaration().ExportClause
			if clause == nil || clause.Kind == ast.KindNamespaceExport {
				for _, name := range slices.Sorted(maps.Keys(trace.Properties)) {
					readReference(trace.Properties[name], node)
				}
			} else {
				for _, specifier := range clause.AsNamedExports().Elements.Nodes {
					local := specifier.AsExportSpecifier().PropertyName
					if local == nil {
						local = specifier.Name()
					}
					if next := properties[local.Text()]; next != nil {
						readReference(next, specifier)
					}
				}
			}
		}
	}
}

type moduleSpecEntry[T any] struct {
	spec           *referencetracker.TraceSpec[T]
	moduleValue    *referencetracker.TraceSpec[T]
	namespace      *referencetracker.TraceSpec[T]
	sortedPropKeys []string
}

// ModuleTraceSpec is an immutable, goroutine-safe descriptor table for Node
// module tracking (CommonJS require, process.getBuiltinModule, and legacy ESM
// import/export statements). Rules compile it once and share it across files.
type ModuleTraceSpec[T any] struct {
	entries    map[string]*moduleSpecEntry[T]
	loaderSpec *referencetracker.GlobalTraceSpec[T]
	exact      bool
}

// NewModuleTraceSpec compiles module specs into an immutable ModuleTraceSpec.
// Builtin node: specifiers fall back to their unprefixed entry unless an
// explicit node: entry overrides them.
func NewModuleTraceSpec[T any](specs map[string]*referencetracker.TraceSpec[T]) *ModuleTraceSpec[T] {
	return newModuleTraceSpec(specs, false)
}

// NewExactModuleTraceSpec compiles module specs into an immutable
// ModuleTraceSpec that matches only exact module names without synthesizing
// node: aliases.
func NewExactModuleTraceSpec[T any](specs map[string]*referencetracker.TraceSpec[T]) *ModuleTraceSpec[T] {
	return newModuleTraceSpec(specs, true)
}

func newModuleTraceSpec[T any](specs map[string]*referencetracker.TraceSpec[T], exact bool) *ModuleTraceSpec[T] {
	if len(specs) == 0 {
		return &ModuleTraceSpec[T]{exact: exact}
	}
	entries := make(map[string]*moduleSpecEntry[T], len(specs))
	for name, spec := range specs {
		if name == "" || spec == nil {
			continue
		}
		// In legacy mode a namespace's default property aliases the CommonJS
		// export. Reading that alias must not report the module a second time
		// or add "default" to Event.Path.
		moduleValue := &referencetracker.TraceSpec[T]{
			Properties:  spec.Properties,
			Events:      spec.Events &^ referencetracker.EventRead,
			Value:       spec.Value,
			Transparent: true,
		}
		properties := make(map[string]*referencetracker.TraceSpec[T], len(spec.Properties)+1)
		maps.Copy(properties, spec.Properties)
		properties["default"] = moduleValue
		var sortedPropKeys []string
		if len(spec.Properties) > 0 {
			sortedPropKeys = slices.Sorted(maps.Keys(spec.Properties))
		}
		entries[name] = &moduleSpecEntry[T]{
			spec:           spec,
			moduleValue:    moduleValue,
			namespace:      &referencetracker.TraceSpec[T]{Properties: properties},
			sortedPropKeys: sortedPropKeys,
		}
	}
	if len(entries) == 0 {
		return &ModuleTraceSpec[T]{exact: exact}
	}
	loaderLeaf := &referencetracker.TraceSpec[T]{Events: referencetracker.EventCall}
	loaderSpec := referencetracker.NewGlobalTraceSpec(map[string]*referencetracker.TraceSpec[T]{
		"require": loaderLeaf,
		"process": {
			Properties: map[string]*referencetracker.TraceSpec[T]{
				"getBuiltinModule": loaderLeaf,
			},
		},
	})
	return &ModuleTraceSpec[T]{
		entries:    entries,
		loaderSpec: loaderSpec,
		exact:      exact,
	}
}

// IsEmpty reports whether the compiled module spec has no tracked modules.
func (m *ModuleTraceSpec[T]) IsEmpty() bool {
	return m == nil || len(m.entries) == 0
}

func (m *ModuleTraceSpec[T]) lookup(name string) (*moduleSpecEntry[T], string) {
	if entry := m.entries[name]; entry != nil {
		return entry, name
	}
	if !m.exact && strings.HasPrefix(name, "node:") {
		if !modules.IsNodeBuiltin(name) {
			return nil, ""
		}
		unprefixed := strings.TrimPrefix(name, "node:")
		if entry := m.entries[unprefixed]; entry != nil {
			return entry, unprefixed
		}
	}
	return nil, ""
}

var sharedModuleLoaderSpec = referencetracker.NewGlobalTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
	"require": {Events: referencetracker.EventCall},
	"process": {
		Properties: map[string]*referencetracker.TraceSpec[struct{}]{
			"getBuiltinModule": {Events: referencetracker.EventCall},
		},
	},
})

type moduleLoaderCall struct {
	node *ast.Node
	name string
}

type cachedModuleLoaderCalls struct {
	calls  []moduleLoaderCall
	byNode map[*ast.Node]string
}

type moduleLoaderCallsKey struct {
	globals rule.Globals
}

func collectModuleLoaderCalls(ctx rule.RuleContext) *cachedModuleLoaderCalls {
	return rule.CachedByFile(ctx, moduleLoaderCallsKey{globals: ctx.Globals}, func() *cachedModuleLoaderCalls {
		if !MayHaveAnyDeclaredGlobal(ctx, moduleLoaderGlobalNames) {
			return nil
		}
		var calls []moduleLoaderCall
		var byNode map[*ast.Node]string
		referencetracker.NewSpecTracker(referencetracker.New(ctx), func(ev referencetracker.Event[struct{}]) {
			if byNode != nil {
				if _, seen := byNode[ev.Node]; seen {
					return
				}
			}
			args := ev.Node.AsCallExpression().Arguments
			if args == nil || len(args.Nodes) == 0 {
				return
			}
			name, ok := constantStringArg(ctx, args.Nodes[0])
			if !ok {
				return
			}
			if byNode == nil {
				byNode = make(map[*ast.Node]string)
			}
			byNode[ev.Node] = name
			calls = append(calls, moduleLoaderCall{node: ev.Node, name: name})
		}).TrackGlobals(sharedModuleLoaderSpec)
		if len(calls) == 0 {
			return nil
		}
		return &cachedModuleLoaderCalls{calls: calls, byNode: byNode}
	})
}

// TrackModuleSpecs follows CommonJS require, process.getBuiltinModule, and
// legacy ESM import/export statements against an immutable ModuleTraceSpec.
// If tracker is nil, a file-scoped referencetracker.Tracker is created lazily
// only when the file contains a matching module loader or ESM import binding.
func TrackModuleSpecs[T any](
	ctx rule.RuleContext,
	tracker *referencetracker.Tracker,
	spec *ModuleTraceSpec[T],
	onEvent func(referencetracker.Event[T]),
) {
	if spec.IsEmpty() {
		return
	}
	var st *referencetracker.SpecTracker[T]
	inModuleExpr := 0
	var pathBuf [2]string
	var loaderCalls *cachedModuleLoaderCalls

	ensureSpecTracker := func() *referencetracker.SpecTracker[T] {
		if st != nil {
			return st
		}
		if tracker == nil {
			tracker = referencetracker.New(ctx)
		}
		st = referencetracker.NewSpecTracker(tracker, func(ev referencetracker.Event[T]) {
			if inModuleExpr > 0 {
				if onEvent != nil {
					onEvent(ev)
				}
				return
			}
			// Depth 0 events originate strictly from spec.loaderSpec (require /
			// process.getBuiltinModule calls). Track the returned module on the
			// same SpecTracker so loader aliases stay on the cycle guard stack.
			var name string
			var ok bool
			if loaderCalls != nil {
				name, ok = loaderCalls.byNode[ev.Node]
			} else {
				args := ev.Node.AsCallExpression().Arguments
				if args == nil || len(args.Nodes) == 0 {
					return
				}
				name, ok = constantStringArg(ctx, args.Nodes[0])
			}
			if !ok {
				return
			}
			entry, matchedName := spec.lookup(name)
			if entry == nil {
				return
			}
			inModuleExpr++
			if entry.spec.Events&referencetracker.EventRead != 0 && onEvent != nil {
				pathBuf[0] = matchedName
				onEvent(referencetracker.Event[T]{
					Kind:  referencetracker.EventRead,
					Node:  ev.Node,
					Value: entry.spec.Value,
					Path:  pathBuf[:1:1],
				})
			}
			st.TrackExpression(ev.Node, entry.spec, matchedName)
			inModuleExpr--
		})
		return st
	}

	if loaderCalls = collectModuleLoaderCalls(ctx); loaderCalls != nil {
		hasMatch := false
		for _, call := range loaderCalls.calls {
			if entry, _ := spec.lookup(call.name); entry != nil {
				hasMatch = true
				break
			}
		}
		if hasMatch {
			ensureSpecTracker().TrackGlobals(spec.loaderSpec)
		}
	}

	inModuleExpr = 1
	for _, node := range ctx.SourceFile.Statements.Nodes {
		if node.Kind != ast.KindImportDeclaration && node.Kind != ast.KindExportDeclaration {
			continue
		}
		source := ast.GetExternalModuleName(node)
		if source == nil || source.Kind != ast.KindStringLiteral {
			continue
		}
		entry, matchedName := spec.lookup(source.Text())
		if entry == nil {
			continue
		}
		if entry.spec.Events&referencetracker.EventRead != 0 && onEvent != nil {
			pathBuf[0] = matchedName
			onEvent(referencetracker.Event[T]{
				Kind:  referencetracker.EventRead,
				Node:  node,
				Value: entry.spec.Value,
				Path:  pathBuf[:1:1],
			})
		}
		if node.Kind == ast.KindImportDeclaration {
			for _, binding := range utils.GetImportBindingNodes(node) {
				switch binding.Parent.Kind {
				case ast.KindNamespaceImport:
					ensureSpecTracker().TrackBinding(binding, entry.namespace, matchedName)
				case ast.KindImportSpecifier:
					imported := binding.Parent.PropertyName()
					if imported == nil {
						imported = binding
					}
					importedName := imported.Text()
					value := entry.namespace.Properties[importedName]
					if value == nil {
						continue
					}
					if value.Events&referencetracker.EventRead != 0 && onEvent != nil {
						if value.Transparent {
							pathBuf[0] = matchedName
							onEvent(referencetracker.Event[T]{
								Kind:  referencetracker.EventRead,
								Node:  binding.Parent,
								Value: value.Value,
								Path:  pathBuf[:1:1],
							})
						} else {
							pathBuf[0] = matchedName
							pathBuf[1] = importedName
							onEvent(referencetracker.Event[T]{
								Kind:  referencetracker.EventRead,
								Node:  binding.Parent,
								Value: value.Value,
								Path:  pathBuf[:2:2],
							})
						}
					}
					if value.Transparent {
						ensureSpecTracker().TrackBinding(binding, value, matchedName)
					} else {
						ensureSpecTracker().TrackBinding(binding, value, matchedName, importedName)
					}
				default:
					ensureSpecTracker().TrackBinding(binding, entry.moduleValue, matchedName)
				}
			}
		} else {
			clause := node.AsExportDeclaration().ExportClause
			if clause == nil || clause.Kind == ast.KindNamespaceExport {
				for _, name := range entry.sortedPropKeys {
					prop := entry.spec.Properties[name]
					if prop.Events&referencetracker.EventRead != 0 && onEvent != nil {
						pathBuf[0] = matchedName
						pathBuf[1] = name
						onEvent(referencetracker.Event[T]{
							Kind:  referencetracker.EventRead,
							Node:  node,
							Value: prop.Value,
							Path:  pathBuf[:2:2],
						})
					}
				}
			} else {
				for _, specifier := range clause.AsNamedExports().Elements.Nodes {
					local := specifier.AsExportSpecifier().PropertyName
					if local == nil {
						local = specifier.Name()
					}
					localName := local.Text()
					if next := entry.namespace.Properties[localName]; next != nil && next.Events&referencetracker.EventRead != 0 && onEvent != nil {
						pathBuf[0] = matchedName
						pathBuf[1] = localName
						onEvent(referencetracker.Event[T]{
							Kind:  referencetracker.EventRead,
							Node:  specifier,
							Value: next.Value,
							Path:  pathBuf[:2:2],
						})
					}
				}
			}
		}
	}
}
