package unicornutil

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var mapOrFilterCall = DotMethodCallOptions{
	Methods:          []string{"map", "filter"},
	MinimumArguments: new(1),
}

var iteratorMethodCall = DotMethodCallOptions{
	AllowOptionalCall: true, AllowOptionalMember: true,
}

var lazyIteratorHelperCall = DotMethodCallOptions{
	Methods:             []string{"drop", "filter", "flatMap", "map", "take"},
	MinimumArguments:    new(1),
	AllowOptionalCall:   true,
	AllowOptionalMember: true,
}

// MatchMapOrFilterCall matches the dot calls with arguments considered by both loop rules.
func MatchMapOrFilterCall(node *ast.Node) (DotMethodCall, bool) {
	return MatchDotMethodCall(node, mapOrFilterCall)
}

// UnwrapIteratorExpression skips parentheses and TypeScript wrappers around
// an iterable expression. Optional-chain tokens remain on their original nodes.
func UnwrapIteratorExpression(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	return ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
}

// IsIteratorExpression reports whether the expression produces a known iterator.
func IsIteratorExpression(ctx *rule.RuleContext, expression *ast.Node) bool {
	if ctx == nil {
		return false
	}
	return isIteratorExpression(ctx, expression, nil)
}

// MatchLazyIteratorHelperCall matches a lazy helper called on a known iterator.
func MatchLazyIteratorHelperCall(ctx *rule.RuleContext, node *ast.Node) (DotMethodCall, bool) {
	if ctx == nil {
		return DotMethodCall{}, false
	}
	call, ok := MatchDotMethodCall(node, lazyIteratorHelperCall)
	if !ok || !IsIteratorExpression(ctx, call.Object) {
		return DotMethodCall{}, false
	}
	return call, true
}

// IsLazyIteratorHelperCall reports whether node is a lazy helper called on a
// known iterator.
func IsLazyIteratorHelperCall(ctx *rule.RuleContext, node *ast.Node) bool {
	_, ok := MatchLazyIteratorHelperCall(ctx, node)
	return ok
}

func isIteratorExpression(ctx *rule.RuleContext, expression *ast.Node, visited map[*ast.Symbol]struct{}) bool {
	node := UnwrapIteratorExpression(expression)
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindCallExpression:
		if isIteratorCall(ctx, node, visited) {
			return true
		}
	case ast.KindIdentifier:
		symbol := ctx.Refs.ResolveInFile(node)
		if isSyntacticIteratorBinding(ctx, symbol, visited) {
			return true
		}
		if node == expression {
			return isKnownIteratorIdentifierType(ctx, expression, symbol)
		}
	}
	return isKnownIteratorType(ctx, expression)
}

func isSyntacticIteratorBinding(ctx *rule.RuleContext, symbol *ast.Symbol, visited map[*ast.Symbol]struct{}) bool {
	value := UnwrapIteratorExpression(constUnannotatedInitializerOfSymbol(symbol))
	if value == nil {
		return false
	}
	switch value.Kind {
	case ast.KindCallExpression, ast.KindIdentifier:
	default:
		return false
	}
	if visited != nil {
		if _, seen := visited[symbol]; seen {
			return false
		}
	} else {
		visited = make(map[*ast.Symbol]struct{}, 4)
	}
	visited[symbol] = struct{}{}
	if value.Kind == ast.KindCallExpression {
		return isIteratorCall(ctx, value, visited) && bindingIsUnchanged(ctx, symbol)
	}
	return isSyntacticIteratorBinding(ctx, ctx.Refs.ResolveInFile(value), visited) && bindingIsUnchanged(ctx, symbol)
}

func isIteratorCall(ctx *rule.RuleContext, node *ast.Node, visited map[*ast.Symbol]struct{}) bool {
	call, ok := MatchDotMethodCall(node, iteratorMethodCall)
	if ok {
		args := node.Arguments()
		method := call.Property.Text()
		switch method {
		case "from", "concat", "zip", "zipKeyed":
			return isGlobalIterator(ctx, call.Object)
		case "entries", "keys", "values":
			return len(args) == 0
		case "matchAll":
			return len(args) == 0 || (len(args) == 1 && args[0].Kind != ast.KindSpreadElement)
		}
		return len(args) > 0 && matchesMethodName(method, lazyIteratorHelperCall) &&
			isIteratorExpression(ctx, call.Object, visited)
	}
	if ast.IsOptionalChainRoot(node) {
		return false
	}
	return isSynchronousGenerator(ctx, node.Expression(), visited)
}

func isGlobalIterator(ctx *rule.RuleContext, node *ast.Node) bool {
	node = UnwrapIteratorExpression(node)
	if node == nil {
		return false
	}
	if node.Kind == ast.KindPropertyAccessExpression && !ast.IsOptionalChainRoot(node) {
		property := node.Name()
		if property.Kind != ast.KindIdentifier || property.Text() != "Iterator" {
			return false
		}
		return isGlobalName(ctx, UnwrapIteratorExpression(node.Expression()), "globalThis")
	}
	return isGlobalName(ctx, node, "Iterator")
}

func isGlobalName(ctx *rule.RuleContext, node *ast.Node, name string) bool {
	return node != nil && node.Kind == ast.KindIdentifier && node.Text() == name &&
		ctx.Globals.Access(name).IsDeclared() && ctx.Refs.IsGlobalReference(node)
}

// singleAuthoredDeclaration returns symbol's unique authored declaration,
// ignoring synthetic declarations reparsed by tsgo from JSDoc comments (such
// as `@overload` or `@typedef`). Authored TypeScript declarations (such as
// `type` or `interface` sharing a name with a value) remain counted to match
// Unicorn's single-definition guard.
func singleAuthoredDeclaration(symbol *ast.Symbol) *ast.Node {
	if symbol == nil {
		return nil
	}
	decls := symbol.Declarations()
	if len(decls) == 1 {
		if decls[0] == nil || utils.IsJSDocSyntaxNode(decls[0]) {
			return nil
		}
		return decls[0]
	}
	var found *ast.Node
	for _, decl := range decls {
		if decl == nil || utils.IsJSDocSyntaxNode(decl) {
			continue
		}
		if found != nil {
			return nil
		}
		found = decl
	}
	return found
}

func constUnannotatedInitializer(declaration *ast.Node) *ast.Node {
	if declaration == nil || declaration.Kind != ast.KindVariableDeclaration {
		return nil
	}
	value := declaration.Initializer()
	if value == nil || !ast.IsVarConst(declaration) {
		return nil
	}
	if declType := declaration.Type(); declType != nil && !utils.IsJSDocSyntaxNode(declType) {
		return nil
	}
	return value
}

func constUnannotatedInitializerOfSymbol(symbol *ast.Symbol) *ast.Node {
	return constUnannotatedInitializer(singleAuthoredDeclaration(symbol))
}

type unchangedBindingCacheKey struct{}

func bindingIsUnchanged(ctx *rule.RuleContext, symbol *ast.Symbol) bool {
	// Several loop headers can share one binding with many references.
	cache := rule.CachedByFile(*ctx, unchangedBindingCacheKey{}, func() map[*ast.Symbol]bool {
		return make(map[*ast.Symbol]bool)
	})
	if unchanged, ok := cache[symbol]; ok {
		return unchanged
	}
	unchanged := !slices.ContainsFunc(ctx.Refs.References(symbol), utils.IsWriteReference)
	cache[symbol] = unchanged
	return unchanged
}

func isSynchronousGeneratorFunction(node *ast.Node) bool {
	body := node.BodyData()
	return body != nil && body.AsteriskToken != nil && !ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync)
}

func isSynchronousGenerator(ctx *rule.RuleContext, node *ast.Node, visited map[*ast.Symbol]struct{}) bool {
	node = UnwrapIteratorExpression(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
		return isSynchronousGeneratorFunction(node)
	case ast.KindIdentifier:
		symbol := ctx.Refs.ResolveInFile(node)
		decl := singleAuthoredDeclaration(symbol)
		if decl == nil {
			return false
		}
		switch decl.Kind {
		case ast.KindFunctionDeclaration:
			return isSynchronousGeneratorFunction(decl) && bindingIsUnchanged(ctx, symbol)
		case ast.KindVariableDeclaration:
			value := constUnannotatedInitializer(decl)
			if value == nil {
				return false
			}
			if visited != nil {
				if _, seen := visited[symbol]; seen {
					return false
				}
			} else {
				visited = make(map[*ast.Symbol]struct{}, 4)
			}
			visited[symbol] = struct{}{}
			return isSynchronousGenerator(ctx, value, visited) && bindingIsUnchanged(ctx, symbol)
		}
	}
	return false
}
