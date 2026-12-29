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

type iteratorConstTypeCacheKey struct{}

type iteratorTypeState struct {
	aliases   map[*ast.Symbol]TypeClass
	active    map[*ast.Symbol]bool
	fileCache map[*ast.Symbol]TypeClass
	hitCycle  bool
}

func newIteratorTypeState(ctx *rule.RuleContext, options TypeClassifierOptions) *iteratorTypeState {
	state := &iteratorTypeState{}
	if options.TargetTypeNames == iteratorTypes.TargetTypeNames {
		state.fileCache = rule.CachedByFile(*ctx, iteratorConstTypeCacheKey{}, func() map[*ast.Symbol]TypeClass {
			return make(map[*ast.Symbol]TypeClass)
		})
	}
	return state
}

func isKnownIteratorType(ctx *rule.RuleContext, expression *ast.Node) bool {
	if classifyIteratorType(ctx, expression, iteratorTypes, newIteratorTypeState(ctx, iteratorTypes)) != TypeTarget {
		return false
	}
	options := iteratorTypesAt(ctx, expression)
	return options.TargetTypeNames == iteratorTypes.TargetTypeNames ||
		classifyIteratorType(ctx, expression, options, newIteratorTypeState(ctx, options)) == TypeTarget
}

func isKnownIteratorIdentifierType(ctx *rule.RuleContext, identifier *ast.Node, symbol *ast.Symbol, followConst bool) bool {
	if classifyIteratorIdentifier(ctx, identifier, symbol, iteratorTypes, newIteratorTypeState(ctx, iteratorTypes), followConst) != TypeTarget {
		return false
	}
	options := iteratorTypesAt(ctx, identifier)
	return options.TargetTypeNames == iteratorTypes.TargetTypeNames ||
		classifyIteratorIdentifier(ctx, identifier, symbol, options, newIteratorTypeState(ctx, options), followConst) == TypeTarget
}

func classifyIteratorCheckerType(ctx *rule.RuleContext, node *ast.Node, options TypeClassifierOptions) TypeClass {
	// Use the TypeScript project for inferred and imported types. In JavaScript
	// rely on source evidence, as Unicorn does with its default parser.
	if ctx.TypeChecker == nil || ast.IsInJSFile(node) {
		return TypeUnknown
	}
	class := ClassifyType(*ctx, ctx.TypeChecker.GetTypeAtLocation(node), options)
	if class == TypeTarget && isArrayForIterator(ctx, node) {
		return TypeNonTarget
	}
	return class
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

func classifyIteratorType(ctx *rule.RuleContext, expression *ast.Node, options TypeClassifierOptions, state *iteratorTypeState) TypeClass {
	node := ast.SkipOuterExpressions(expression, annotationWrappers|ast.OEKAssignments|ast.OEKComma)
	if node == nil {
		return TypeUnknown
	}
	switch node.Kind {
	case ast.KindNullKeyword:
		if options.AllowNullishInMixedUnion {
			return TypeNullish
		}
		return TypeNonTarget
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
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression:
		return TypeNonTarget
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		if class := classifyIteratorAlternatives(ctx, conditional.WhenTrue, conditional.WhenFalse, options, state); class != TypeUnknown {
			return class
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			if class := classifyIteratorAlternatives(ctx, binary.Left, binary.Right, options, state); class != TypeUnknown {
				return class
			}
		case ast.KindAmpersandAmpersandToken:
			if class := classifyIteratorLogicalAnd(ctx, binary.Left, binary.Right, options, state); class != TypeUnknown {
				return class
			}
		}
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if utils.IsJSDocTypeCastWrapper(node) {
			return classifyIteratorType(ctx, node.Expression(), options, state)
		}
		annotation := node.Type()
		if isAnyOrUnknownTypeNode(annotation) {
			return classifyIteratorType(ctx, node.Expression(), options, state)
		}
		if annotation != nil {
			if class := classifyIteratorAnnotatedNode(ctx, node, annotation, options); class != TypeUnknown {
				return class
			}
		}
	case ast.KindIdentifier:
		var binding *ast.Symbol
		if ctx.Refs != nil {
			binding = ctx.Refs.ResolveInFile(node)
		}
		return classifyIteratorIdentifier(ctx, node, binding, options, state, true)
	case ast.KindCallExpression:
		if annotation := iteratorReturnAnnotation(ctx, utils.ESTreeCallCallee(node.Expression())); annotation != nil {
			if class := classifyIteratorAnnotatedNode(ctx, node, annotation, options); class != TypeUnknown {
				return class
			}
		}
	}
	return classifyIteratorCheckerType(ctx, node, options)
}

func isAnyOrUnknownTypeNode(node *ast.Node) bool {
	node = ast.SkipTypeParentheses(node)
	return node != nil && (node.Kind == ast.KindAnyKeyword || node.Kind == ast.KindUnknownKeyword)
}

func classifyIteratorIdentifier(ctx *rule.RuleContext, node *ast.Node, binding *ast.Symbol, options TypeClassifierOptions, state *iteratorTypeState, followConst bool) TypeClass {
	if decl := singleAuthoredDeclaration(binding); decl != nil {
		if state != nil {
			if class, ok := state.aliases[binding]; ok {
				if state.active[binding] {
					state.hitCycle = true
				}
				if class != TypeUnknown {
					return class
				}
				return classifyIteratorCheckerType(ctx, node, options)
			}
		}
		var annotation *ast.Node
		if decl.Kind == ast.KindParameter || decl.Kind == ast.KindVariableDeclaration {
			annotation, _ = valueTypeAnnotation(*ctx, decl, true)
		}
		checkedChecker := false
		if annotation != nil {
			class := classifyIteratorAnnotatedNode(ctx, node, annotation, options)
			if class != TypeUnknown {
				return class
			}
			if utils.IsJSDocSyntaxNode(annotation) || !followConst {
				return classifyIteratorCheckerType(ctx, node, options)
			}
			if !isAnyOrUnknownTypeNode(annotation) {
				checkedChecker = true
				if class := classifyIteratorCheckerType(ctx, node, options); class != TypeUnknown {
					return class
				}
			}
		}
		if followConst {
			if class := classifyIteratorConstInitializer(ctx, binding, decl, options, state); class != TypeUnknown {
				return class
			}
		}
		if checkedChecker {
			return TypeUnknown
		}
	}
	return classifyIteratorCheckerType(ctx, node, options)
}

func classifyIteratorAnnotatedNode(ctx *rule.RuleContext, node, annotation *ast.Node, options TypeClassifierOptions) TypeClass {
	class := ClassifyTypeAnnotation(*ctx, annotation, options)
	if class == TypeTarget && isArrayForIterator(ctx, node) {
		return TypeNonTarget
	}
	return class
}

// Follow an unchanged const when its own annotation is absent or inconclusive.
func classifyIteratorConstInitializer(ctx *rule.RuleContext, symbol *ast.Symbol, declaration *ast.Node, options TypeClassifierOptions, state *iteratorTypeState) TypeClass {
	if !ast.IsVariableDeclaration(declaration) || !ast.IsVarConst(declaration) {
		return TypeUnknown
	}
	initializer := declaration.Initializer()
	name := declaration.Name()
	if initializer == nil || name == nil || !ast.IsIdentifier(name) {
		return TypeUnknown
	}
	if state == nil {
		state = newIteratorTypeState(ctx, options)
	}
	if state.fileCache != nil {
		if class, ok := state.fileCache[symbol]; ok {
			return class
		}
	}
	if state.aliases == nil {
		state.aliases = make(map[*ast.Symbol]TypeClass, 4)
		state.active = make(map[*ast.Symbol]bool, 4)
	}
	// Mark this binding as unknown until its initializer has been classified.
	state.aliases[symbol] = TypeUnknown
	state.active[symbol] = true
	prevHit := state.hitCycle
	state.hitCycle = false
	class := classifyIteratorType(ctx, initializer, options, state)
	childHit := state.hitCycle
	state.hitCycle = prevHit || childHit
	state.active[symbol] = false
	if (class == TypeTarget || class == TypeNullish) && !bindingIsUnchanged(ctx, symbol) {
		class = TypeUnknown
	}
	state.aliases[symbol] = class
	if !childHit && state.fileCache != nil {
		state.fileCache[symbol] = class
	}
	return class
}

func classifyIteratorAlternatives(ctx *rule.RuleContext, left, right *ast.Node, options TypeClassifierOptions, state *iteratorTypeState) TypeClass {
	leftType := classifyIteratorType(ctx, left, options, state)
	rightType := classifyIteratorType(ctx, right, options, state)
	switch {
	case leftType == TypeNullish:
		return rightType
	case rightType == TypeNullish || leftType == rightType:
		return leftType
	default:
		return TypeUnknown
	}
}

func classifyIteratorLogicalAnd(ctx *rule.RuleContext, left, right *ast.Node, options TypeClassifierOptions, state *iteratorTypeState) TypeClass {
	leftType := classifyIteratorType(ctx, left, options, state)
	if leftType == TypeNullish {
		return TypeNullish
	}
	rightType := classifyIteratorType(ctx, right, options, state)
	switch {
	case rightType == TypeNullish:
		if leftType == TypeNonTarget {
			return TypeNonTarget
		}
		return TypeNullish
	case leftType == rightType:
		return leftType
	default:
		return TypeUnknown
	}
}

func iteratorReturnAnnotation(ctx *rule.RuleContext, callee *ast.Node) *ast.Node {
	if ctx.Refs == nil {
		return nil
	}
	symbol := ctx.Refs.ResolveInFile(callee)
	declaration := singleAuthoredDeclaration(symbol)
	if declaration == nil {
		return nil
	}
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
			isSynchronousGeneratorFunction(function) || len(utils.ESTreeTypeParameters(function)) != 0 {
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
