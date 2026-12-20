package unicornutil

import (
	"maps"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var iteratorTypes = TypeClassifierOptions{
	TargetTypeNames: utils.NewSetFromItems(
		"ArrayIterator", "Generator", "IterableIterator", "Iterator", "IteratorObject",
		"MapIterator", "RegExpStringIterator", "SetIterator", "StringIterator",
	),
	NonTargetTypeNames:       arrayTargets,
	HeritageSymbolFlags:      ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
	AllowNullishInMixedUnion: true,
}

const annotationWrappers = ast.OEKParentheses | ast.OEKNonNullAssertions | ast.OEKSatisfies

func isKnownIteratorType(ctx *rule.RuleContext, expression *ast.Node) bool {
	return isKnownIteratorTypeResolved(ctx, expression, nil, false)
}

func isKnownIteratorTypeResolved(ctx *rule.RuleContext, expression *ast.Node, resolvedSymbol *ast.Symbol, hasResolvedSymbol bool) bool {
	switch classifyIteratorSourceType(ctx, expression, iteratorTypes, nil, resolvedSymbol, hasResolvedSymbol) {
	case TypeTarget:
		options := iteratorTypesAt(ctx, expression)
		return options.TargetTypeNames == iteratorTypes.TargetTypeNames ||
			classifyIteratorSourceType(ctx, expression, options, nil, resolvedSymbol, hasResolvedSymbol) == TypeTarget
	case TypeNonTarget:
		return false
	}

	// Use the TypeScript project for inferred and imported types. In JavaScript
	// rely on source evidence, as Unicorn does with its default parser.
	if ctx.TypeChecker == nil || ast.IsInJSFile(expression) {
		return false
	}
	t := ctx.TypeChecker.GetTypeAtLocation(expression)
	if ClassifyType(*ctx, t, iteratorTypes) != TypeTarget {
		return false
	}
	options := iteratorTypesAt(ctx, expression)
	return (options.TargetTypeNames == iteratorTypes.TargetTypeNames ||
		ClassifyType(*ctx, t, options) == TypeTarget) && !isArrayForIterator(ctx, expression)
}

var iteratorUnionTypes = func() TypeClassifierOptions {
	options := iteratorTypes
	options.TreatMixedUnionAsTarget = true
	return options
}()

// MayContainIteratorType reports whether the resolved TypeScript type is or
// contains a built-in iterator type (for example `string[] | IteratorObject<string>`).
// Even when newer lib declarations expose `IteratorObject#includes`, iterators
// may not support `.includes()` at runtime.
func MayContainIteratorType(ctx *rule.RuleContext, expression *ast.Node) bool {
	if ctx == nil || ctx.TypeChecker == nil || expression == nil {
		return false
	}
	t := ctx.TypeChecker.GetTypeAtLocation(expression)
	if ClassifyType(*ctx, t, iteratorUnionTypes) != TypeTarget {
		return false
	}
	options := iteratorTypesAt(ctx, expression)
	if options.TargetTypeNames == iteratorTypes.TargetTypeNames {
		return true
	}
	options.TreatMixedUnionAsTarget = true
	return ClassifyType(*ctx, t, options) == TypeTarget
}

func isArrayForIterator(ctx *rule.RuleContext, expression *ast.Node) bool {
	return IsArrayWithOptions(*ctx, expression, ArrayReceiverOptions{
		CheckArrayProducers: true,
		ReadJSDoc:           true,
	})
}

func iteratorTypesAt(ctx *rule.RuleContext, expression *ast.Node) TypeClassifierOptions {
	options := iteratorTypes
	if ctx.Refs == nil {
		return options
	}
	for name := range iteratorTypes.TargetTypeNames.Keys() {
		if !ctx.Refs.IsNameDefinedInFileWithMeaning(expression, name, ast.SymbolFlagsValue|ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias) {
			continue
		}
		if options.TargetTypeNames == iteratorTypes.TargetTypeNames {
			options.TargetTypeNames = &utils.Set[string]{M: maps.Clone(iteratorTypes.TargetTypeNames.Keys())}
		}
		options.TargetTypeNames.Delete(name)
	}
	return options
}

func classifyIteratorSourceType(ctx *rule.RuleContext, expression *ast.Node, options TypeClassifierOptions, aliases map[*ast.Symbol]TypeClass, resolvedSymbol *ast.Symbol, hasResolvedSymbol bool) TypeClass {
	node := ast.SkipOuterExpressions(expression, annotationWrappers|ast.OEKAssignments|ast.OEKComma)
	var annotation *ast.Node
	var binding *ast.Symbol
	switch node.Kind {
	case ast.KindArrayLiteralExpression,
		ast.KindObjectLiteralExpression,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression:
		return TypeNonTarget
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		return classifyIteratorAlternatives(ctx, conditional.WhenTrue, conditional.WhenFalse, options, aliases)
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsLogicalOrCoalescingBinaryOperator(binary.OperatorToken.Kind) {
			return classifyIteratorAlternatives(ctx, binary.Left, binary.Right, options, aliases)
		}
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if utils.IsJSDocTypeCastWrapper(node) {
			return classifyIteratorSourceType(ctx, node.Expression(), options, aliases, nil, false)
		}
		annotation = node.Type()
		if annotation != nil && (annotation.Kind == ast.KindAnyKeyword || annotation.Kind == ast.KindUnknownKeyword) {
			return classifyIteratorSourceType(ctx, node.Expression(), options, aliases, nil, false)
		}
	case ast.KindIdentifier:
		if hasResolvedSymbol && node == expression {
			binding = resolvedSymbol
		} else {
			binding = ctx.Refs.ResolveInFile(node)
		}
		if binding == nil || len(binding.Declarations()) != 1 {
			return TypeUnknown
		}
		if class, ok := aliases[binding]; ok {
			return class
		}
		declaration := binding.Declarations()[0]
		if declaration.Kind == ast.KindParameter || declaration.Kind == ast.KindVariableDeclaration {
			annotation, _ = ValueTypeAnnotation(*ctx, declaration)
		}
	case ast.KindCallExpression:
		annotation = iteratorReturnAnnotation(ctx, utils.ESTreeCallCallee(node.Expression()))
	}
	if annotation != nil {
		class := ClassifyTypeAnnotation(*ctx, annotation, options)
		if class == TypeTarget && isArrayForIterator(ctx, node) {
			return TypeNonTarget
		}
		if class != TypeUnknown || utils.IsJSDocSyntaxNode(annotation) {
			return class
		}
	}
	if binding == nil || (annotation == nil && aliases == nil) {
		return TypeUnknown
	}
	return classifyIteratorConstInitializer(ctx, binding, options, aliases)
}

// Follow an unchanged const after encountering an inconclusive annotation.
func classifyIteratorConstInitializer(ctx *rule.RuleContext, symbol *ast.Symbol, options TypeClassifierOptions, aliases map[*ast.Symbol]TypeClass) TypeClass {
	declaration := symbol.Declarations()[0]
	if !ast.IsVariableDeclaration(declaration) || !ast.IsVarConst(declaration) {
		return TypeUnknown
	}
	initializer := declaration.Initializer()
	name := declaration.Name()
	if initializer == nil || name == nil || !ast.IsIdentifier(name) || !bindingIsUnchanged(ctx, symbol) {
		return TypeUnknown
	}
	if aliases == nil {
		aliases = make(map[*ast.Symbol]TypeClass)
	}
	// Mark this binding as unknown until its initializer has been classified.
	aliases[symbol] = TypeUnknown
	class := classifyIteratorSourceType(ctx, initializer, options, aliases, nil, false)
	aliases[symbol] = class
	return class
}

func classifyIteratorAlternatives(ctx *rule.RuleContext, left, right *ast.Node, options TypeClassifierOptions, aliases map[*ast.Symbol]TypeClass) TypeClass {
	leftType := classifyIteratorSourceType(ctx, left, options, aliases, nil, false)
	rightType := classifyIteratorSourceType(ctx, right, options, aliases, nil, false)
	switch {
	case leftType == TypeNullish:
		return rightType
	case rightType == TypeNullish || leftType == rightType:
		return leftType
	default:
		return TypeUnknown
	}
}

func iteratorReturnAnnotation(ctx *rule.RuleContext, callee *ast.Node) *ast.Node {
	symbol := ctx.Refs.ResolveInFile(callee)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return nil
	}
	declaration := symbol.Declarations()[0]
	var function *ast.Node
	switch declaration.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
		function = declaration
	case ast.KindParameter:
		// A default callback can be replaced by a caller-supplied value.
		if bindingIsUnchanged(ctx, symbol) {
			return CallableReturnTypeAnnotation(*ctx, declaration)
		}
		return nil
	case ast.KindVariableDeclaration:
		if declaration.Type() != nil && !utils.IsJSDocSyntaxNode(declaration.Type()) {
			return nil
		}
		function = utils.ESTreeRuntimeExpression(declaration.Initializer())
		if function != nil {
			function = ast.SkipOuterExpressions(function, annotationWrappers)
		}
	default:
		return nil
	}
	if !bindingIsUnchanged(ctx, symbol) {
		return nil
	}
	if function != nil && ast.IsFunctionLike(function) {
		if ast.HasSyntacticModifier(function, ast.ModifierFlagsAsync) ||
			function.BodyData().AsteriskToken != nil || len(function.TypeParameters()) != 0 {
			return nil
		}
		if annotation := CallableReturnTypeAnnotation(*ctx, function); annotation != nil {
			return annotation
		}
	}
	if declaration != function {
		return CallableReturnTypeAnnotation(*ctx, declaration)
	}
	return nil
}
