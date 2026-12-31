package nodeutil

import (
	"cmp"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

var (
	requireCallsSpec = referencetracker.NewGlobalTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
		"require": {
			Events: referencetracker.EventCall,
			Properties: map[string]*referencetracker.TraceSpec[struct{}]{
				"resolve": {Events: referencetracker.EventCall},
			},
		},
	})
	requireOnlyLoaderSpec = referencetracker.NewGlobalTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
		"require": {Events: referencetracker.EventCall},
	})
)

var requireGlobalNames = []string{"require", "global", "globalThis", "self", "window"}

// MayHaveRequire uses a zero-alloc identifier pre-filter to skip files that cannot
// reference require, including through a computed property on a global object.
func MayHaveRequire(file *ast.SourceFile) bool {
	return utils.SourceFileMayHaveAnyIdentifier(file, requireGlobalNames...)
}

// MayHaveRequireInContext is the adaptive file-cached equivalent of
// [MayHaveRequire].
func MayHaveRequireInContext(ctx rule.RuleContext) bool {
	return utils.SourceFileMayHaveAnyIdentifierInContext(ctx, requireGlobalNames...)
}

// CollectRequireCalls returns require() and require.resolve() calls, following
// aliases and destructuring. Separate alias paths can return duplicate calls.
func CollectRequireCalls(ctx rule.RuleContext) []*ast.Node {
	if !MayHaveAnyDeclaredGlobal(ctx, requireGlobalNames) {
		return nil
	}
	var calls []*ast.Node
	referencetracker.NewSpecTracker(referencetracker.New(ctx), func(ev referencetracker.Event[struct{}]) {
		calls = append(calls, ev.Node)
	}).TrackGlobals(requireCallsSpec)
	return calls
}

// RequireTarget pairs a constant module name with the argument to report on.
type RequireTarget struct {
	Node *ast.Node
	Name string
}

type requireTargetsCacheKey struct {
	globals rule.Globals
}

// CollectRequireTargets keeps calls in source order and removes loader parameters.
// Like upstream getStringIfConstant without a scope, it does not follow argument identifiers.
// The returned slice is shared per file via FileCache and must not be mutated by callers.
func CollectRequireTargets(ctx rule.RuleContext) []RequireTarget {
	return rule.CachedByFile(ctx, requireTargetsCacheKey{globals: ctx.Globals}, func() []RequireTarget {
		calls := CollectRequireCalls(ctx)
		if len(calls) == 0 {
			return nil
		}
		slices.SortStableFunc(calls, func(a, b *ast.Node) int { return cmp.Compare(a.Pos(), b.Pos()) })
		var targets []RequireTarget
		for _, call := range calls {
			args := call.Arguments()
			if len(args) == 0 {
				continue
			}
			source := utils.ESTreeRuntimeExpression(args[0])
			name, ok := utils.GetStaticExpressionValue(utils.SkipAssertionsAndParens(source))
			if !ok {
				name, ok = rulectx.WithoutScope(ctx).EvalToString(source)
			}
			if ok {
				name, _, _ = strings.Cut(name, "!")
				targets = append(targets, RequireTarget{Node: source, Name: name})
			}
		}
		return targets
	})
}

// CollectModulePropertyReads follows CommonJS module-object aliases to reads
// of one property. ESM imports use upstream's strict CJS mode: default imports
// expose the object; namespace imports expose it as .default. Module names
// match exactly, and destructuring/property-value aliases are not read reports.
func CollectModulePropertyReads(ctx rule.RuleContext, moduleName, propertyName string) map[*ast.Node]bool {
	reads := make(map[*ast.Node]bool)
	moduleValue := &referencetracker.TraceSpec[struct{}]{
		Properties: map[string]*referencetracker.TraceSpec[struct{}]{
			propertyName: {Events: referencetracker.EventRead},
		},
	}
	var st *referencetracker.SpecTracker[struct{}]
	inModuleExpr := 0
	ensureSpecTracker := func() *referencetracker.SpecTracker[struct{}] {
		if st != nil {
			return st
		}
		st = referencetracker.NewSpecTracker(referencetracker.New(ctx), func(ev referencetracker.Event[struct{}]) {
			if inModuleExpr > 0 {
				if ast.IsAccessExpression(ev.Node) {
					reads[ev.Node] = true
				}
				return
			}
			args := ev.Node.Arguments()
			if len(args) > 0 {
				if name, ok := constantStringArg(ctx, args[0]); ok && name == moduleName {
					// Recurse while require aliases remain on the cycle guard stack.
					inModuleExpr++
					st.TrackExpression(ev.Node, moduleValue)
					inModuleExpr--
				}
			}
		})
		return st
	}
	if MayHaveRequireInContext(ctx) {
		ensureSpecTracker().TrackGlobals(requireOnlyLoaderSpec)
	}
	inModuleExpr = 1
	var namespace *referencetracker.TraceSpec[struct{}]
	for _, statement := range ctx.SourceFile.Statements.Nodes {
		if statement.Kind != ast.KindImportDeclaration {
			continue
		}
		source := ast.GetExternalModuleName(statement)
		if source == nil || !ast.IsStringLiteral(source) || source.Text() != moduleName {
			continue
		}
		for _, binding := range utils.GetImportBindingNodes(statement) {
			value := moduleValue
			switch binding.Parent.Kind {
			case ast.KindNamespaceImport:
				if namespace == nil {
					namespace = &referencetracker.TraceSpec[struct{}]{
						Properties: map[string]*referencetracker.TraceSpec[struct{}]{"default": moduleValue},
					}
				}
				value = namespace
			case ast.KindImportSpecifier:
				name := binding.Parent.PropertyName()
				if name == nil {
					name = binding
				}
				if name.Text() != "default" {
					continue
				}
			}
			ensureSpecTracker().TrackBinding(binding, value)
		}
	}
	return reads
}
