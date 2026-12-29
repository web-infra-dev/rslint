package no_multi_comp

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed no_multi_comp.schema.json
var schemaJSON []byte

// Options carries the parsed rule options. Mirrors upstream's schema:
//
//	[{
//	  type: 'object',
//	  properties: {
//	    ignoreStateless: { default: false, type: 'boolean' },
//	  },
//	  additionalProperties: false,
//	}]
type Options struct {
	IgnoreStateless bool
}

func parseOptions(options []any) Options {
	opts := Options{}
	if len(options) > 0 {
		optsMap, _ := options[0].(map[string]interface{})
		opts.IgnoreStateless, _ = optsMap["ignoreStateless"].(bool)
	}
	return opts
}

// componentEntry pairs a detected component's reporting node with its sort
// key. `pos` is the trimmed position of the node (its source-file location
// excluding any leading trivia / modifiers); we sort by `pos` so the report
// order tracks the order in which upstream's listeners would have added the
// nodes to `components.list()`. The `kind` is cached for the
// `isIgnored`-equivalent classification done after sorting.
type componentEntry struct {
	node *ast.Node
	pos  int
}

// collectStatefulComponents mirrors collectComponents when `ignoreStateless` is
// true: upstream's `isIgnored` discards every `Function*`-typed node (plus
// object-literal shorthand methods/accessors) and every pragma-wrapper
// CallExpression, so only ES6 classes extending React.Component and
// createReactClass object literals survive. Keeping this in its own function
// avoids extra closure/frame overhead on the default `ignoreStateless: false` path.
func collectStatefulComponents(
	sf *ast.SourceFile,
	pragma, createClass string,
) []componentEntry {
	var entries []componentEntry
	var visit ast.Visitor
	visit = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression:
			if reactutil.ExtendsReactComponent(n, pragma) {
				trimmed := utils.TrimNodeTextRange(sf, n)
				entries = append(entries, componentEntry{node: n, pos: trimmed.Pos()})
			}
		case ast.KindObjectLiteralExpression:
			if reactutil.IsCreateReactClassObjectArg(n, pragma, createClass) {
				trimmed := utils.TrimNodeTextRange(sf, n)
				entries = append(entries, componentEntry{node: n, pos: trimmed.Pos()})
			}
		}
		n.ForEachChild(visit)
		return false
	}
	sf.Node.ForEachChild(visit)
	if len(entries) > 1 {
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].pos < entries[j].pos
		})
	}
	return entries
}

// collectComponents walks the source file once and returns every node the
// upstream `Components.detect` pipeline would register at confidence ≥ 2,
// deduplicated by node pointer and sorted by source position. Mirrors
// upstream's per-listener add semantics:
//
//   - ClassDeclaration / ClassExpression / ObjectLiteralExpression / a
//     pragma-wrapper CallExpression: register the node itself.
//   - FunctionDeclaration / FunctionExpression / ArrowFunction inside a
//     pragma-wrapper call: upstream's `getStatelessComponent` redirects to
//     the outer wrapper call, so we register the wrapper instead of the
//     inner function. This avoids double-counting when both the
//     FunctionLike listener and the CallExpression listener would
//     otherwise add (and identify) the same outer node — matching
//     upstream's `getId(node)` deduping inside `components.add`.
//   - Bare FunctionLike that classifies as a stateless component on its
//     own (capitalized name, returns JSX, in an allowed position): register
//     the FunctionLike itself.
func collectComponents(
	sf *ast.SourceFile,
	pragma, createClass string,
	wrappers []reactutil.ComponentWrapperEntry,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
	siblings *reactutil.KnownSiblingComponents,
) []componentEntry {
	seen := map[*ast.Node]bool{}
	var entries []componentEntry

	add := func(node *ast.Node) {
		if node == nil || seen[node] {
			return
		}
		seen[node] = true
		trimmed := utils.TrimNodeTextRange(sf, node)
		entries = append(entries, componentEntry{node: node, pos: trimmed.Pos()})
	}

	var visit ast.Visitor
	visit = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression:
			if reactutil.ExtendsReactComponent(n, pragma) {
				add(n)
			}
		case ast.KindObjectLiteralExpression:
			if reactutil.IsCreateReactClassObjectArg(n, pragma, createClass) {
				add(n)
			}
		case ast.KindMethodDeclaration,
			ast.KindGetAccessor,
			ast.KindSetAccessor:
			// Object-literal shorthand methods / accessors. Upstream's
			// FunctionExpression listener fires on these via ESTree's
			// `Property { method: true, value: FunctionExpression }`
			// shape. tsgo collapses both forms into a MethodDeclaration
			// (or GetAccessor / SetAccessor) child of an
			// ObjectLiteralExpression — which is what
			// `IsStatelessReactComponentWithWrappers`'s first switch arm
			// already classifies. Class-body occurrences are excluded
			// inside that helper because their parent is a ClassLike.
			//
			// Banned-confidence gate: upstream's FE listener treats an
			// `async *Foo() {...}` shorthand method as an async
			// generator (`node.async && node.generator`) and registers
			// it with confidence 0 — never surfacing in
			// `components.list()`. We mirror that here so the
			// MethodDeclaration form does not slip past
			// IsStatelessReactComponentWithWrappers (which lacks this
			// gate). Getters / setters cannot be generators by syntax,
			// so `IsAsyncGeneratorFunction` always returns false on them.
			if reactutil.IsAsyncGeneratorFunction(n) {
				break
			}
			if reactutil.IsStatelessReactComponentWithWrappers(n, pragma, tc, wrappers, scopes) {
				add(n)
			}
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindArrowFunction:
			// Banned-confidence gate (upstream `Components.detect` FE/FD
			// listeners): `node.async && node.generator` immediately
			// adds the node with confidence 0, which never surfaces in
			// `components.list()`. Arrow functions can't be generators
			// (syntax) so this gate only fires on FE/FD.
			if n.Kind != ast.KindArrowFunction && reactutil.IsAsyncGeneratorFunction(n) {
				break
			}
			directParent := reactutil.SkipExpressionWrappersUp(n)
			directInWrapper := directParent != nil && directParent.Kind == ast.KindCallExpression &&
				reactutil.MatchesAnyComponentWrapperWithChecker(directParent, n, wrappers, pragma, tc, scopes)
			// Wrap-known-sibling gate: when the FunctionLike's enclosing
			// pragma-wrapper call's body returns JSX whose root tag names
			// a sibling/outer detected component, upstream's
			// `isPragmaComponentWrapper` short-circuits to false. The
			// inner FunctionLike then fails Branch 12's allowed-position
			// gate (its parent is the CallExpression) and also returns
			// undefined from `getStatelessComponent`. Net effect: the
			// inner FunctionLike is NOT classified as a component on its
			// own, and the outer call is NOT classified as a wrapper.
			//
			// rslint's `IsStatelessReactComponentWithWrappers` does not
			// thread the nodeWrapsComponent gate into Branch 11, so we
			// guard here before consulting it. (The CallExpression arm
			// below applies the same gate via `IsDetectedComponent`.)
			if directInWrapper && siblings.WrapperWrapsKnownSiblingComponent(directParent, n) {
				break
			}
			if reactutil.IsStatelessReactComponentWithWrappers(n, pragma, tc, wrappers, scopes) {
				// Pragma-wrapper redirect: upstream's
				// `getStatelessComponent` returns
				// `getPragmaComponentWrapper(node)` — the OUTER-MOST
				// wrapper in a chain like `memo(forwardRef(arrow))`. We
				// must mirror that ascent to keep the report node's
				// line number aligned with upstream when wrappers span
				// multiple lines.
				if outer := reactutil.OutermostComponentWrapperCall(n, pragma, wrappers, tc, scopes); outer != nil {
					add(outer)
				} else {
					add(n)
				}
			} else if directInWrapper && reactutil.FunctionReturnsJSXOrNullWithChecker(n, pragma, tc, scopes) {
				// User-configured wrapper fallback — same shape as
				// reactutil.IsDetectedComponent's FunctionLike arm. The
				// `IsStatelessReactComponentWithWrappers` decision tree
				// only honors wrappers in its Branch 11; user wrappers
				// applied to a FunctionLike that doesn't satisfy a
				// branch's structural gates need this explicit check.
				if outer := reactutil.OutermostComponentWrapperCall(n, pragma, wrappers, tc, scopes); outer != nil {
					add(outer)
				}
			}
		case ast.KindCallExpression:
			call := n.AsCallExpression()
			if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
				break
			}
			inner := reactutil.SkipExpressionWrappers(call.Arguments.Nodes[0])
			if inner == nil || !reactutil.IsFunctionLikeForComponent(inner) {
				break
			}
			if !reactutil.MatchesAnyComponentWrapperWithChecker(n, inner, wrappers, pragma, tc, scopes) {
				break
			}
			if siblings.WrapperWrapsKnownSiblingComponent(n, inner) {
				break
			}
			add(n)
		}
		n.ForEachChild(visit)
		return false
	}
	sf.Node.ForEachChild(visit)

	if len(entries) > 1 {
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].pos < entries[j].pos
		})
	}
	return entries
}

var NoMultiCompRule = rule.Rule{
	Name:   "react/no-multi-comp",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		settings := reactutil.GetReactSettings(ctx)
		createClass := settings.CreateClass

		var entries []componentEntry
		if opts.IgnoreStateless {
			if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "class", createClass) {
				return nil
			}
			pragma := settings.EffectivePragma(ctx)
			entries = collectStatefulComponents(ctx.SourceFile, pragma, createClass)
		} else {
			pragma := settings.EffectivePragma(ctx)
			wrappers := settings.ComponentWrappers(pragma)
			scopes := scopeAnalysis.For(ctx)
			siblings := reactutil.KnownSiblingComponentsFor(ctx)
			entries = collectComponents(ctx.SourceFile, pragma, createClass, wrappers, ctx.TypeChecker, scopes, siblings)
		}
		if len(entries) <= 1 {
			return nil
		}

		for _, e := range entries[1:] {
			ctx.ReportNode(e.node, rule.RuleMessage{
				Id:          "onlyOneComponent",
				Description: "Declare only one React component per file",
			})
		}
		return nil
	},
}
