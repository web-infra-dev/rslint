package require_optimization

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed require_optimization.schema.json
var schemaJSON []byte

// ruleOptions mirrors upstream's schema:
//
//	[{
//	  type: 'object',
//	  properties: {
//	    allowDecorators: {
//	      type: 'array',
//	      items: { type: 'string' },
//	    },
//	  },
//	  additionalProperties: false,
//	}]
type ruleOptions struct {
	allowDecorators map[string]bool
}

func parseOptions(ctx rule.RuleContext, options []any) ruleOptions {
	if len(options) == 0 {
		return ruleOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() ruleOptions {
		opts := ruleOptions{}
		optsMap, _ := options[0].(map[string]interface{})
		if v, ok := optsMap["allowDecorators"].([]interface{}); ok && len(v) > 0 {
			opts.allowDecorators = make(map[string]bool, len(v))
			for _, name := range v {
				if s, ok := name.(string); ok {
					opts.allowDecorators[s] = true
				}
			}
		}
		return opts
	})
}

// hasPureRenderDecorator mirrors upstream's `hasPureRenderDecorator`: the
// class carries a `@reactMixin.decorate(PureRenderMixin)` decorator. The
// decorator expression must be a non-optional-chain CallExpression whose
// callee is `reactMixin.decorate` and whose first argument is the Identifier
// `PureRenderMixin`. Anything else (optional chain on the call or its
// receiver, wrong member, missing args) doesn't match — same as upstream's
// chained property accesses silently bailing on undefined.
//
// Parens are transparent on the call expression and its receiver (ESTree
// flattens; tsgo preserves) so `(reactMixin.decorate)(...)` and
// `(reactMixin).decorate(...)` still match.
func hasPureRenderDecorator(classNode *ast.Node) bool {
	mods := classNode.Modifiers()
	if mods == nil {
		return false
	}
	for _, mod := range mods.Nodes {
		if mod.Kind != ast.KindDecorator {
			continue
		}
		expr := ast.SkipParentheses(mod.AsDecorator().Expression)
		if expr == nil || expr.Kind != ast.KindCallExpression {
			continue
		}
		if ast.IsOptionalChain(expr) {
			continue
		}
		call := expr.AsCallExpression()
		callee := ast.SkipParentheses(call.Expression)
		if callee == nil || callee.Kind != ast.KindPropertyAccessExpression {
			continue
		}
		if ast.IsOptionalChain(callee) {
			continue
		}
		pa := callee.AsPropertyAccessExpression()
		obj := ast.SkipParentheses(pa.Expression)
		if obj == nil || obj.Kind != ast.KindIdentifier {
			continue
		}
		if obj.AsIdentifier().Text != "reactMixin" {
			continue
		}
		propName := pa.Name()
		if propName == nil || propName.Kind != ast.KindIdentifier {
			continue
		}
		if propName.AsIdentifier().Text != "decorate" {
			continue
		}
		if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
			continue
		}
		firstArg := ast.SkipParentheses(call.Arguments.Nodes[0])
		if firstArg == nil || firstArg.Kind != ast.KindIdentifier {
			continue
		}
		if firstArg.AsIdentifier().Text == "PureRenderMixin" {
			return true
		}
	}
	return false
}

// hasCustomDecorator mirrors upstream's `hasCustomDecorator`: any of the
// class's decorators is a bare Identifier whose name appears in
// `allowDecorators`. Decorators of any other shape (CallExpression,
// PropertyAccess, etc.) do not match — matching upstream's `expression.name`
// lookup, which is undefined on non-Identifier expressions.
func hasCustomDecorator(classNode *ast.Node, allowDecorators map[string]bool) bool {
	if len(allowDecorators) == 0 {
		return false
	}
	mods := classNode.Modifiers()
	if mods == nil {
		return false
	}
	for _, mod := range mods.Nodes {
		if mod.Kind != ast.KindDecorator {
			continue
		}
		expr := ast.SkipParentheses(mod.AsDecorator().Expression)
		if expr == nil || expr.Kind != ast.KindIdentifier {
			continue
		}
		if allowDecorators[expr.AsIdentifier().Text] {
			return true
		}
	}
	return false
}

// isPureRenderMixinsProperty mirrors upstream's `isPureRenderDeclared`: the
// property is a `mixins: [..., PureRenderMixin, ...]` PropertyAssignment whose
// initializer is an ArrayLiteralExpression containing at least one Identifier
// element named `PureRenderMixin`. Other property forms (shorthand,
// MethodDeclaration, accessors, spread) cannot satisfy this shape —
// MethodDeclaration's body isn't an array, ShorthandPropertyAssignment has no
// initializer, SpreadAssignment has no name. Upstream's `node.value.elements`
// lookup naturally short-circuits the same way (undefined on
// non-ArrayExpression values).
func isPureRenderMixinsProperty(prop *ast.Node) bool {
	if prop == nil || prop.Kind != ast.KindPropertyAssignment {
		return false
	}
	pa := prop.AsPropertyAssignment()
	if reactutil.IdentifierOrPrivateName(pa.Name()) != "mixins" {
		return false
	}
	init := pa.Initializer
	if init == nil || init.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	for _, el := range init.AsArrayLiteralExpression().Elements.Nodes {
		el = ast.SkipParentheses(el)
		if el == nil {
			continue
		}
		if el.Kind == ast.KindIdentifier && el.AsIdentifier().Text == "PureRenderMixin" {
			return true
		}
	}
	return false
}

// objectDeclaresSCUOrMixin mirrors upstream's ObjectExpression listener gate:
// any property whose key (Identifier / PrivateIdentifier) is
// `shouldComponentUpdate`, OR a `mixins: [..., PureRenderMixin, ...]`
// PropertyAssignment, marks the object as having SCU.
func objectDeclaresSCUOrMixin(obj *ast.Node) bool {
	for _, prop := range obj.AsObjectLiteralExpression().Properties.Nodes {
		if prop == nil {
			continue
		}
		if reactutil.IdentifierOrPrivateName(prop.Name()) == "shouldComponentUpdate" {
			return true
		}
		if isPureRenderMixinsProperty(prop) {
			return true
		}
	}
	return false
}

// isInClassDeclarationMethodBody mirrors upstream's `isFunctionInClass`:
// walks the parent chain looking for a ClassDeclaration scope. The function
// must be reached via a body that ESLint's scope manager opens as a
// function-like / class-static-block scope, anchored within a
// ClassDeclaration (not a ClassExpression — upstream's `isFunctionInClass`
// only matches `ClassDeclaration`).
//
// Note: class-field initializer arrows (PropertyDeclaration → ArrowFunction)
// are NOT pre-rejected here. Their exclusion from SFC classification is
// handled by `reactutil.IsStatelessReactComponent`'s
// `isInAllowedPositionForComponent` gate (PropertyDeclaration is not in
// the allowed-parent set), which keeps the boundary in one place. An
// anonymous arrow nested INSIDE a class-field initializer (e.g.
// `build = () => () => <div/>`) does live in a ClassDeclaration scope
// upstream — its scope walk goes inner-arrow → outer-arrow → class — and
// must be allowed to reach the ClassDeclaration here.
//
// Verified empirically against eslint-plugin-react:
//
//	class C extends React.Component {
//	  build() { function Inner() { return <div />; } }   // Inner reported
//	  build = () => () => <div/>;                         // inner arrow reported
//	  build = () => <div />;                              // arrow not reported (small `build`)
//	  Inner = (p) => <div />;                             // arrow not reported (PropertyDeclaration parent reject)
//	  static { function Inner() { return <div />; } }    // Inner reported
//	}
//	const X = class extends React.Component {
//	  build() { function Inner() { return <div />; } }   // Inner NOT reported
//	};
func isInClassDeclarationMethodBody(fn *ast.Node) bool {
	sawMethodBody := false
	for p := fn.Parent; p != nil; p = p.Parent {
		switch p.Kind {
		case ast.KindMethodDeclaration,
			ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindConstructor,
			ast.KindClassStaticBlockDeclaration:
			sawMethodBody = true
		case ast.KindPropertyDeclaration:
			// A class-field initializer is also a scope under ESLint's
			// scope manager whose enclosing scope is the class. Treat
			// it as a method-like boundary so nested functions inside
			// it can still reach the ClassDeclaration.
			sawMethodBody = true
		case ast.KindClassDeclaration:
			return sawMethodBody
		case ast.KindClassExpression:
			// Enclosing class is not a ClassDeclaration —
			// `isFunctionInClass` only matches `ClassDeclaration`.
			return false
		}
	}
	return false
}

// methodNameIsSCU returns true for a class member whose Kind is one of the
// MethodDefinition equivalents (regular method, get/set accessor, constructor)
// AND whose key resolves to "shouldComponentUpdate".
//
// Abstract methods are excluded: TSESTree maps `abstract foo()` to
// `TSAbstractMethodDefinition`, NOT `MethodDefinition`, so upstream's
// `MethodDefinition(node)` listener never fires on them. We mirror that by
// rejecting members carrying the `abstract` modifier.
func methodNameIsSCU(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindConstructor:
	default:
		return false
	}
	if mods := node.Modifiers(); mods != nil {
		for _, m := range mods.Nodes {
			if m.Kind == ast.KindAbstractKeyword {
				return false
			}
		}
	}
	return reactutil.IdentifierOrPrivateName(node.Name()) == "shouldComponentUpdate"
}

var RequireOptimizationRule = rule.Rule{
	Name:   "react/require-optimization",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		settings := reactutil.GetReactSettings(ctx)
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "class", settings.CreateClass) {
			return nil
		}
		return runRequireOptimization(ctx, settings, options)
	},
}

func runRequireOptimization(ctx rule.RuleContext, settings *reactutil.ReactSettings, options []any) rule.RuleListeners {
	opts := parseOptions(ctx, options)
	pragma := settings.EffectivePragma(ctx)
	createClass := settings.CreateClass
	scopes := scopeAnalysis.For(ctx)

	msg := rule.RuleMessage{
		Id:          "noShouldComponentUpdate",
		Description: "Component is not optimized. Please add a shouldComponentUpdate method.",
	}

	// isDetectedComponent reports whether `node` is a node that upstream's
	// `Components.detect` would register and that this rule would report
	// when missing SCU. Three categories:
	//
	//  - ClassDeclaration / ClassExpression extending React.Component
	//  - ObjectLiteralExpression that's the arg of a createReactClass call
	//  - Stateless functional component inside a ClassDeclaration's
	//    method body. Top-level / module-level SFCs are NOT detected
	//    here because upstream's `mark-SCU-as-declared(self)` always
	//    silences them (`isFunctionInClass` returns false), so they'd
	//    be a no-op. SFCs inside a ClassExpression's methods are also
	//    excluded — upstream's `isFunctionInClass` only matches
	//    `ClassDeclaration`.
	isDetectedComponent := func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression:
			return reactutil.ExtendsReactComponent(node, pragma)
		case ast.KindObjectLiteralExpression:
			return reactutil.IsCreateReactClassObjectArg(node, pragma, createClass)
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindArrowFunction:
			if isInClassDeclarationMethodBody(node) {
				return reactutil.IsStatelessReactComponentWithChecker(node, pragma, ctx.TypeChecker, scopes)
			}
		}
		return false
	}

	// classSelfMarked covers upstream's `ClassDeclaration(node)` listener
	// — it fires only on ClassDeclaration (NOT ClassExpression) and
	// `mark-SCU-as-declared(node)` resolves to the class itself when the
	// class is a detected component. So `extends PureComponent` /
	// PureRender / custom-allow decorators silence the rule for
	// ClassDeclaration only.
	classSelfMarked := func(c *ast.Node) bool {
		if c.Kind != ast.KindClassDeclaration {
			return false
		}
		return hasPureRenderDecorator(c) ||
			hasCustomDecorator(c, opts.allowDecorators) ||
			reactutil.ExtendsReactPureComponent(c, pragma)
	}

	report := func(c *ast.Node) {
		switch c.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression:
			// Class report anchors at `class` keyword (or
			// abstract/decorator/declare-equivalent), trimming
			// `export` / `default` modifiers.
			start := reactutil.ClassKeywordStart(ctx.SourceFile.Text(), c)
			ctx.ReportRange(core.NewTextRange(start, c.End()), msg)
		default:
			// ObjectLiteralExpression / FunctionDeclaration /
			// FunctionExpression / ArrowFunction — anchor at
			// the node's start (function keyword, `{`, or
			// `(` for parenless arrow).
			ctx.ReportNode(c, msg)
		}
	}

	// Collect components and resolve markSCU ownership within each
	// outermost class / createReactClass subtree. Files without any
	// classes or createReactClass calls never trigger a subtree walk.
	type componentState struct {
		node   *ast.Node
		marked bool
	}
	var components []componentState
	var activeComponents []int

	var collect func(*ast.Node)
	collect = func(n *ast.Node) {
		if n == nil {
			return
		}

		componentIndex := -1
		if isDetectedComponent(n) {
			componentIndex = len(components)
			components = append(components, componentState{
				node:   n,
				marked: classSelfMarked(n),
			})
			activeComponents = append(activeComponents, componentIndex)
		}

		if len(activeComponents) != 0 {
			marksActiveComponent := false
			switch n.Kind {
			case ast.KindObjectLiteralExpression:
				marksActiveComponent = objectDeclaresSCUOrMixin(n)
			case ast.KindMethodDeclaration,
				ast.KindGetAccessor,
				ast.KindSetAccessor,
				ast.KindConstructor:
				marksActiveComponent = methodNameIsSCU(n)
			case ast.KindClassDeclaration:
				// A detected class is already the active component and
				// classSelfMarked handled its own decorators. Only a
				// non-component nested class can mark an outer component.
				if componentIndex < 0 {
					marksActiveComponent = hasPureRenderDecorator(n) ||
						hasCustomDecorator(n, opts.allowDecorators)
				}
			}
			if marksActiveComponent {
				activeIndex := activeComponents[len(activeComponents)-1]
				components[activeIndex].marked = true
			}
		}

		n.ForEachChild(func(c *ast.Node) bool {
			collect(c)
			return false
		})

		if componentIndex >= 0 {
			activeComponents = activeComponents[:len(activeComponents)-1]
		}
	}

	runSubtree := func(root *ast.Node) {
		components = components[:0]
		activeComponents = activeComponents[:0]
		collect(root)
		for _, component := range components {
			if !component.marked {
				report(component.node)
			}
		}
	}

	// Track the outermost processed root by span instead of registering exit
	// listeners, preserving the linter's enter-only traversal without a
	// per-node parent walk. Strictly contained nodes with valid spans are
	// guaranteed descendants in tsgo's AST; only ambiguous/equal/synthetic spans
	// fall back to walking parent pointers.
	var activeRoot *ast.Node
	isInsideActiveRoot := func(node *ast.Node) bool {
		if activeRoot == nil || node == nil || node == activeRoot {
			return false
		}
		rootPos, rootEnd := activeRoot.Pos(), activeRoot.End()
		nodePos, nodeEnd := node.Pos(), node.End()
		if rootPos >= 0 && rootEnd > rootPos && nodePos >= 0 && nodeEnd > nodePos {
			if nodeEnd <= rootPos || nodePos >= rootEnd {
				activeRoot = nil
				return false
			}
			if nodePos > rootPos && nodeEnd <= rootEnd {
				return true
			}
		} else if nodePos < rootPos || nodeEnd > rootEnd {
			activeRoot = nil
			return false
		}
		for p := node.Parent; p != nil; p = p.Parent {
			if p == activeRoot {
				return true
			}
		}
		if nodePos >= rootEnd {
			activeRoot = nil
		}
		return false
	}

	return rule.RuleListeners{
		ast.KindClassDeclaration: func(node *ast.Node) {
			if isInsideActiveRoot(node) {
				return
			}
			activeRoot = node
			runSubtree(node)
		},
		ast.KindClassExpression: func(node *ast.Node) {
			if isInsideActiveRoot(node) || !reactutil.ExtendsReactComponent(node, pragma) {
				return
			}
			activeRoot = node
			runSubtree(node)
		},
		ast.KindObjectLiteralExpression: func(node *ast.Node) {
			if isInsideActiveRoot(node) || !reactutil.IsCreateReactClassObjectArg(node, pragma, createClass) {
				return
			}
			activeRoot = node
			runSubtree(node)
		},
	}
}
