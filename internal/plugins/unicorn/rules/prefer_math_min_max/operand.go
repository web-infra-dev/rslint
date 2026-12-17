package prefer_math_min_max

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

var (
	numberTargetTypeNames    = utils.NewSetFromItems("number")
	dateTypeNames            = utils.NewSetFromItems("Date")
	sizedCollectionTypeNames = utils.NewSetFromItems("Map", "Set", "ReadonlyMap", "ReadonlySet")

	numberTargetOptions = unicornutil.TypeClassifierOptions{
		TargetTypeNames:              numberTargetTypeNames,
		IsTargetType:                 isCheckerNumberType,
		IsTargetTypeAnnotation:       isNumberTypeAnnotationNode,
		NonTargetSymbolLessTypeFlags: checker.TypeFlagsObject,
	}

	numberNonTargetOptions = unicornutil.TypeClassifierOptions{
		TargetTypeNames:              numberTargetTypeNames,
		NonTargetTypeNames:           dateTypeNames,
		IsTargetType:                 isCheckerNumberType,
		IsTargetTypeAnnotation:       isNumberTypeAnnotationNode,
		NonTargetSymbolLessTypeFlags: checker.TypeFlagsObject,
		TreatMixedUnionAsNonTarget:   true,
	}

	dateClassifierOptions = unicornutil.TypeClassifierOptions{
		TargetTypeNames:              dateTypeNames,
		NonTargetSymbolLessTypeFlags: checker.TypeFlagsObject,
	}

	sizedCollectionClassifierOptions = unicornutil.TypeClassifierOptions{
		TargetTypeNames:              sizedCollectionTypeNames,
		NonTargetSymbolLessTypeFlags: checker.TypeFlagsObject,
	}

	arrayCheckOptions = unicornutil.ArrayReceiverOptions{
		CheckArrayProducers: true,
		CheckClassHeritage:  true,
		ReadJSDoc:           true,
	}
)

type operandAnalyzer struct {
	ctx                 *rule.RuleContext
	isTypeScript        bool
	staticEvaluator     *staticeval.StaticStringEvaluator
	booleanAnalyzer     *unicornutil.BooleanAnalyzer
	checkedJSDocComment bool
	hasJSDocComments    bool
}

func (a *operandAnalyzer) evaluator() *staticeval.StaticStringEvaluator {
	if a.staticEvaluator == nil {
		a.staticEvaluator = staticeval.NewStaticStringEvaluatorWithReferenceResolver(a.ctx.TypeChecker, a.ctx.SourceFile, a.ctx.Refs)
		a.staticEvaluator.GlobalAccess = a.ctx.Globals.Access
	}
	return a.staticEvaluator
}

func (a *operandAnalyzer) booleans() *unicornutil.BooleanAnalyzer {
	if a.booleanAnalyzer == nil {
		a.booleanAnalyzer = unicornutil.NewBooleanAnalyzer(a.ctx)
	}
	return a.booleanAnalyzer
}

func (a *operandAnalyzer) hasJSDocReference(node *ast.Node) bool {
	if !a.checkedJSDocComment {
		a.checkedJSDocComment = true
		source := a.ctx.SourceFile.Text()
		for _, comment := range a.ctx.Comments.All() {
			if comment.Kind == ast.KindMultiLineCommentTrivia && comment.End()-comment.Pos() >= 5 &&
				source[comment.Pos():comment.Pos()+3] == "/**" {
				a.hasJSDocComments = true
				break
			}
		}
	}
	if !a.hasJSDocComments {
		return false
	}
	return unicornutil.HasJSDocTypeReference(*a.ctx, node, make(map[*ast.Symbol]bool))
}

func (a *operandAnalyzer) skipOperand(operand *ast.Node) bool {
	node := utils.ESTreeRuntimeExpression(operand)
	if node == nil {
		return false
	}
	// Plain numeric literals are always valid number operands.
	if ast.IsNumericLiteral(node) {
		return false
	}
	if isDateConstruction(node) {
		return true
	}

	// Check the outer authored cast, if any. Non-null assertions do not
	// contribute a type annotation.
	cast := ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKNonNullAssertions)
	if ast.IsAsExpression(cast) || ast.IsTypeAssertion(cast) {
		if !isAllowedExplicitAnnotation(cast.Type()) {
			return true
		}
	}

	if a.isTypeScript {
		if !a.isNumber(node) {
			return true
		}
	} else if a.isKnownNonNumber(node) {
		return true
	}

	if unicornutil.IsBigInt(a.ctx, a.evaluator(), operand) {
		return true
	}

	unwrapped := unwrapOperand(node)
	if unwrapped == nil || !ast.IsIdentifier(unwrapped) || a.ctx.Refs == nil {
		return false
	}
	binding := a.ctx.Refs.ResolveInFile(unwrapped)
	if binding == nil {
		return false
	}
	for _, definition := range binding.Declarations() {
		switch definition.Kind {
		case ast.KindVariableDeclaration:
			// A destructuring initializer describes the container, not the extracted value.
			if !ast.IsIdentifier(definition.Name()) || ast.IsCatchClauseVariableDeclarationOrBindingElement(definition) {
				continue
			}
			if annotation := definition.Type(); annotation != nil && !utils.IsJSDocSyntaxNode(annotation) &&
				!isAllowedExplicitAnnotation(annotation) {
				return true
			}
			if init := definition.Initializer(); init != nil {
				if isDateConstruction(utils.ESTreeRuntimeExpression(init)) ||
					a.isKnownNonNumber(init) ||
					unicornutil.IsBigInt(a.ctx, a.evaluator(), init) {
					return true
				}
			}
		case ast.KindParameter:
			if definition.AsParameterDeclaration().DotDotDotToken != nil {
				continue
			}
			if annotation := definition.Type(); annotation != nil && !utils.IsJSDocSyntaxNode(annotation) &&
				!isAllowedExplicitAnnotation(annotation) {
				return true
			}
			if init := definition.Initializer(); init != nil {
				if a.isKnownNonNumber(init) || unicornutil.IsBigInt(a.ctx, a.evaluator(), init) {
					return true
				}
			}
		case ast.KindBindingElement:
			// A destructured parameter element can carry its own default value,
			// while a destructured variable element only sees the container.
			if ast.GetRootDeclaration(definition).Kind != ast.KindParameter {
				continue
			}
			if init := definition.Initializer(); init != nil {
				if a.isKnownNonNumber(init) || unicornutil.IsBigInt(a.ctx, a.evaluator(), init) {
					return true
				}
			}
		}
	}
	return false
}

func (a *operandAnalyzer) isNumber(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindNumericLiteral:
		return true
	case ast.KindPropertyAccessExpression:
		if a.isNumberProperty(node) {
			return true
		}
	case ast.KindCallExpression:
		if a.isNumberCall(node) {
			return true
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindEqualsToken, ast.KindCommaToken:
			if a.isNumber(binary.Right) {
				return true
			}
		case ast.KindPlusToken, ast.KindPlusEqualsToken:
			if a.isNumber(binary.Left) && a.isNumber(binary.Right) {
				return true
			}
		case ast.KindGreaterThanGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
			// `>>>` cannot be applied to BigInt.
			return true
		case ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken, ast.KindPercentToken,
			ast.KindAsteriskAsteriskToken, ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
			ast.KindBarToken, ast.KindCaretToken, ast.KindAmpersandToken,
			ast.KindMinusEqualsToken, ast.KindAsteriskEqualsToken, ast.KindSlashEqualsToken, ast.KindPercentEqualsToken,
			ast.KindAsteriskAsteriskEqualsToken, ast.KindLessThanLessThanEqualsToken, ast.KindGreaterThanGreaterThanEqualsToken,
			ast.KindBarEqualsToken, ast.KindCaretEqualsToken, ast.KindAmpersandEqualsToken:
			if a.isNumber(binary.Left) || a.isNumber(binary.Right) {
				return true
			}
		}
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		switch unary.Operator {
		case ast.KindPlusToken:
			// Unary `+` cannot be applied to BigInt.
			return true
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			if a.isNumber(unary.Operand) {
				return true
			}
		}
	case ast.KindPostfixUnaryExpression:
		postfix := node.AsPostfixUnaryExpression()
		if (postfix.Operator == ast.KindPlusPlusToken || postfix.Operator == ast.KindMinusMinusToken) &&
			a.isNumber(postfix.Operand) {
			return true
		}
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		trueNum := a.isNumber(conditional.WhenTrue)
		falseNum := a.isNumber(conditional.WhenFalse)
		if trueNum && falseNum {
			return true
		}
		if (trueNum || falseNum) && !a.hasJSDocReference(conditional.Condition) {
			if truthy, ok := a.evaluator().EvalControlFlowTruthiness(conditional.Condition); ok &&
				((truthy && trueNum) || (!truthy && falseNum)) {
				return true
			}
		}
	case ast.KindIdentifier:
		if a.hasDirectNumberAnnotation(node) {
			return true
		}
	case ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression:
		if isNumberTypeAnnotationNode(node.Type()) {
			return true
		}
	case ast.KindNonNullExpression:
		if a.isNumber(node.Expression()) {
			return true
		}
	}

	if a.classifyNumberTarget(node, numberTargetOptions, false, nil) == unicornutil.TypeTarget {
		return true
	}
	if !a.hasJSDocReference(node) {
		value, ok := a.evaluator().EvalControlFlowValue(node)
		_, isNum := value.(jsnum.Number)
		return ok && isNum
	}
	return false
}

func (a *operandAnalyzer) isKnownNonNumber(node *ast.Node) bool {
	class := a.classifyNumberTarget(node, numberNonTargetOptions, true, nil)
	return class == unicornutil.TypeNonTarget || class == unicornutil.TypeNullish
}

func (a *operandAnalyzer) classifyNumberTarget(
	node *ast.Node,
	options unicornutil.TypeClassifierOptions,
	checkNonTargetNodes bool,
	visited map[*ast.Symbol]bool,
) unicornutil.TypeClass {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return unicornutil.TypeUnknown
	}
	if node.Kind == ast.KindSatisfiesExpression {
		return a.classifyNumberTarget(node.Expression(), options, checkNonTargetNodes, visited)
	}
	if ast.IsNumericLiteral(node) {
		return unicornutil.TypeTarget
	}
	if node.Kind == ast.KindNullKeyword || isUndefinedValue(node) {
		if options.AllowNullishInMixedUnion {
			return unicornutil.TypeNullish
		}
		if checkNonTargetNodes {
			return unicornutil.TypeNonTarget
		}
		return a.classifyNumberFromChecker(node, options)
	}

	switch node.Kind {
	case ast.KindIdentifier:
		if a.ctx.Refs != nil {
			if symbol := a.ctx.Refs.ResolveInFile(node); symbol != nil && len(symbol.Declarations()) == 1 && !visited[symbol] {
				if visited == nil {
					visited = make(map[*ast.Symbol]bool)
				}
				visited[symbol] = true
				defer delete(visited, symbol)

				declaration := symbol.Declarations()[0]
				annotation, optional := unicornutil.ValueTypeAnnotation(*a.ctx, declaration)
				if annotation != nil {
					class := unicornutil.ClassifyTypeAnnotation(*a.ctx, annotation, options)
					if optional {
						class = includeNullishClass(class, options)
					}
					if class != unicornutil.TypeUnknown {
						return class
					}
					if utils.IsJSDocSyntaxNode(annotation) {
						return a.classifyNumberFromChecker(node, options)
					}
				} else if optional {
					if !options.AllowNullishInMixedUnion && options.TreatMixedUnionAsNonTarget {
						return unicornutil.TypeNonTarget
					}
				}
				if declaration.Kind == ast.KindVariableDeclaration &&
					ast.IsVarConst(declaration.Parent) &&
					ast.IsIdentifier(declaration.Name()) &&
					declaration.Initializer() != nil {
					if class := a.classifyNumberTarget(declaration.Initializer(), options, checkNonTargetNodes, visited); class != unicornutil.TypeUnknown {
						return class
					}
				}
			}
		}
	case ast.KindCallExpression:
		if !ast.IsOptionalChain(node) {
			if callee := utils.ESTreeCallCallee(node.Expression()); callee != nil && ast.IsIdentifier(callee) {
				if class := a.classifyNumberFunctionReturn(callee, options); class != unicornutil.TypeUnknown {
					return class
				}
				if callee.Text() == "Number" && unicornutil.IsGlobalReference(*a.ctx, callee) {
					return unicornutil.TypeTarget
				}
			}
		}
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if class := unicornutil.ClassifyTypeAnnotation(*a.ctx, node.Type(), options); class != unicornutil.TypeUnknown {
			return class
		}
		if t := ast.SkipTypeParentheses(node.Type()); t != nil &&
			(t.Kind == ast.KindAnyKeyword || t.Kind == ast.KindUnknownKeyword) {
			return a.classifyNumberTarget(node.Expression(), options, checkNonTargetNodes, visited)
		}
	case ast.KindNonNullExpression:
		innerOpts := options
		innerOpts.AllowNullishInMixedUnion = true
		class := a.classifyNumberTarget(node.Expression(), innerOpts, checkNonTargetNodes, visited)
		if class == unicornutil.TypeNullish && !options.AllowNullishInMixedUnion {
			class = unicornutil.TypeNonTarget
		}
		if class != unicornutil.TypeUnknown {
			return class
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindEqualsToken, ast.KindCommaToken:
			if class := a.classifyNumberTarget(binary.Right, options, checkNonTargetNodes, visited); class != unicornutil.TypeUnknown {
				return class
			}
		case ast.KindQuestionQuestionToken, ast.KindBarBarToken:
			// `??` and `||` fall back to the right operand whenever the left
			// operand is nullish, so nullishness on the left cannot reach the result.
			leftOpts := options
			leftOpts.AllowNullishInMixedUnion = true
			leftClass := a.classifyNumberTarget(binary.Left, leftOpts, checkNonTargetNodes, visited)
			rightClass := a.classifyNumberTarget(binary.Right, options, checkNonTargetNodes, visited)
			if leftClass == unicornutil.TypeNullish {
				if rightClass != unicornutil.TypeUnknown {
					return rightClass
				}
			} else if class := combineNumberUnion(leftClass, rightClass, options); class != unicornutil.TypeUnknown {
				return class
			}
		case ast.KindAmpersandAmpersandToken:
			leftClass := a.classifyNumberTarget(binary.Left, options, checkNonTargetNodes, visited)
			rightClass := a.classifyNumberTarget(binary.Right, options, checkNonTargetNodes, visited)
			if class := combineNumberUnion(leftClass, rightClass, options); class != unicornutil.TypeUnknown {
				return class
			}
		}
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		trueClass := a.classifyNumberTarget(conditional.WhenTrue, options, checkNonTargetNodes, visited)
		falseClass := a.classifyNumberTarget(conditional.WhenFalse, options, checkNonTargetNodes, visited)
		if class := combineNumberUnion(trueClass, falseClass, options); class != unicornutil.TypeUnknown {
			return class
		}
	}

	if class := a.classifyNumberFromChecker(node, options); class != unicornutil.TypeUnknown {
		return class
	}
	if checkNonTargetNodes && a.isNonNumberNode(node) {
		return unicornutil.TypeNonTarget
	}
	return unicornutil.TypeUnknown
}

func (a *operandAnalyzer) classifyNumberFromChecker(node *ast.Node, options unicornutil.TypeClassifierOptions) unicornutil.TypeClass {
	if a.ctx.TypeChecker == nil || node == nil {
		return unicornutil.TypeUnknown
	}
	t := utils.ContextualParametersFor(*a.ctx).TypeAtLocation(node)
	if options.AllowNullishInMixedUnion && isNullishOnlyType(t) {
		return unicornutil.TypeNullish
	}
	return unicornutil.ClassifyType(*a.ctx, t, options)
}

func (a *operandAnalyzer) classifyNumberFunctionReturn(callee *ast.Node, options unicornutil.TypeClassifierOptions) unicornutil.TypeClass {
	if a.ctx.Refs == nil {
		return unicornutil.TypeUnknown
	}
	symbol := a.ctx.Refs.ResolveInFile(callee)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return unicornutil.TypeUnknown
	}
	function, ok := unicornutil.UnmodifiedFunctionValue(*a.ctx, symbol)
	if !ok {
		return unicornutil.TypeUnknown
	}
	if function != nil {
		if annotation, _ := unicornutil.ValueTypeAnnotation(*a.ctx, function); annotation != nil {
			return unicornutil.ClassifyTypeAnnotation(*a.ctx, annotation, options)
		}
	}
	if annotation := unicornutil.CallableReturnTypeAnnotation(*a.ctx, symbol.Declarations()[0]); annotation != nil {
		return unicornutil.ClassifyTypeAnnotation(*a.ctx, annotation, options)
	}
	return unicornutil.TypeUnknown
}

func (a *operandAnalyzer) isNonNumberNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindStringLiteral, ast.KindBigIntLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword,
		ast.KindNullKeyword, ast.KindRegularExpressionLiteral,
		ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression, ast.KindTypeOfExpression,
		ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression, ast.KindNewExpression,
		ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindClassExpression,
		ast.KindVoidExpression, ast.KindDeleteExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		return node.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken
	case ast.KindBinaryExpression:
		operator := node.AsBinaryExpression().OperatorToken.Kind
		if ast.IsRelationalOperator(operator) || ast.IsEqualityOperator(operator) {
			return true
		}
	}
	if isUndefinedValue(node) {
		return true
	}
	return unicornutil.IsString(*a.ctx, node, a.evaluator()) ||
		a.booleans().IsExpression(node) ||
		unicornutil.IsArrayWithOptions(*a.ctx, node, arrayCheckOptions)
}

func (a *operandAnalyzer) hasDirectNumberAnnotation(node *ast.Node) bool {
	if a.ctx.Refs == nil {
		return false
	}
	symbol := a.ctx.Refs.ResolveInFile(node)
	if symbol == nil {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if declaration == nil || ast.HasQuestionToken(declaration) {
			continue
		}
		if annotation := declaration.Type(); annotation != nil && !utils.IsJSDocSyntaxNode(annotation) &&
			isNumberTypeAnnotationNode(annotation) {
			return true
		}
	}
	return false
}

func (a *operandAnalyzer) isNumberProperty(node *ast.Node) bool {
	if ast.IsOptionalChain(node) {
		return false
	}
	access := node.AsPropertyAccessExpression()
	if access == nil || access.Name().Kind != ast.KindIdentifier {
		return false
	}
	property := access.Name().Text()
	object := utils.ESTreeRuntimeExpression(access.Expression)
	if object == nil {
		return false
	}
	if ast.IsIdentifier(object) && unicornutil.IsGlobalReference(*a.ctx, object) {
		switch object.Text() {
		case "Math":
			switch property {
			case "E", "LN2", "LN10", "LOG2E", "LOG10E", "PI", "SQRT1_2", "SQRT2":
				return true
			}
		case "Number":
			switch property {
			case "EPSILON", "MAX_SAFE_INTEGER", "MAX_VALUE", "MIN_SAFE_INTEGER", "MIN_VALUE",
				"NaN", "NEGATIVE_INFINITY", "POSITIVE_INFINITY":
				return true
			}
		}
	}
	switch property {
	case "length":
		return ast.IsFunctionLike(object) ||
			unicornutil.IsStringWithTypeInformation(*a.ctx, object, a.evaluator()) ||
			unicornutil.IsIndexedCollection(*a.ctx, object)
	case "size":
		return a.isSizedCollection(object)
	}
	return false
}

func (a *operandAnalyzer) isNumberCall(node *ast.Node) bool {
	if ast.IsOptionalChain(node) {
		return false
	}
	callee := utils.ESTreeCallCallee(node.Expression())
	if callee == nil {
		return false
	}
	if ast.IsIdentifier(callee) {
		switch callee.Text() {
		case "Number", "parseInt", "parseFloat":
			return unicornutil.IsGlobalReference(*a.ctx, callee)
		}
		return false
	}
	call, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{})
	if !ok {
		return false
	}
	object := utils.ESTreeRuntimeExpression(call.Object)
	if object == nil {
		return false
	}
	method := call.Property.Text()
	if ast.IsIdentifier(object) && unicornutil.IsGlobalReference(*a.ctx, object) {
		switch object.Text() {
		case "Math":
			if isMathMethodName(method) {
				return true
			}
		case "Number":
			if method == "parseFloat" || method == "parseInt" {
				return true
			}
		case "Date":
			if method == "now" || method == "parse" || method == "UTC" {
				return true
			}
		}
	}
	switch method {
	case "charCodeAt", "localeCompare":
		return unicornutil.IsStringWithTypeInformation(*a.ctx, object, a.evaluator())
	case "indexOf", "lastIndexOf":
		return unicornutil.IsStringWithTypeInformation(*a.ctx, object, a.evaluator()) ||
			unicornutil.IsIndexedCollection(*a.ctx, object)
	case "findIndex", "findLastIndex":
		return unicornutil.IsIndexedCollection(*a.ctx, object)
	case "push", "unshift":
		return unicornutil.IsArray(*a.ctx, object)
	}
	if isDateNumberMethodName(method) && a.isDate(object) {
		return true
	}
	return false
}

func (a *operandAnalyzer) isDate(node *ast.Node) bool {
	return a.isNamedBuiltin(node, dateClassifierOptions, a.isGlobalDateConstruction, nil)
}

func (a *operandAnalyzer) isSizedCollection(node *ast.Node) bool {
	return a.isNamedBuiltin(node, sizedCollectionClassifierOptions, a.isGlobalSizedCollectionConstruction, nil)
}

func (a *operandAnalyzer) isGlobalDateConstruction(node *ast.Node) bool {
	return a.isGlobalNew(node, "Date")
}

func (a *operandAnalyzer) isGlobalSizedCollectionConstruction(node *ast.Node) bool {
	return a.isGlobalNew(node, "Map", "Set")
}

func (a *operandAnalyzer) isGlobalNew(node *ast.Node, names ...string) bool {
	if node == nil || node.Kind != ast.KindNewExpression {
		return false
	}
	callee := utils.ESTreeRuntimeExpression(node.Expression())
	return callee != nil && ast.IsIdentifier(callee) && slices.Contains(names, callee.Text()) &&
		unicornutil.IsGlobalReference(*a.ctx, callee)
}

func (a *operandAnalyzer) isNamedBuiltin(
	node *ast.Node,
	options unicornutil.TypeClassifierOptions,
	isConstruction func(*ast.Node) bool,
	visited map[*ast.Symbol]bool,
) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}
	if node.Kind == ast.KindSatisfiesExpression || node.Kind == ast.KindNonNullExpression {
		return a.isNamedBuiltin(node.Expression(), options, isConstruction, visited)
	}
	if node.Kind == ast.KindAsExpression || node.Kind == ast.KindTypeAssertionExpression {
		if class := unicornutil.ClassifyTypeAnnotation(*a.ctx, node.Type(), options); class != unicornutil.TypeUnknown {
			return class == unicornutil.TypeTarget
		}
		if t := ast.SkipTypeParentheses(node.Type()); t != nil &&
			(t.Kind == ast.KindAnyKeyword || t.Kind == ast.KindUnknownKeyword) {
			return a.isNamedBuiltin(node.Expression(), options, isConstruction, visited)
		}
	}
	if isConstruction(node) {
		return true
	}
	if ast.IsIdentifier(node) && a.ctx.Refs != nil {
		if symbol := a.ctx.Refs.ResolveInFile(node); symbol != nil && len(symbol.Declarations()) == 1 && !visited[symbol] {
			if visited == nil {
				visited = make(map[*ast.Symbol]bool)
			}
			visited[symbol] = true
			defer delete(visited, symbol)

			declaration := symbol.Declarations()[0]
			annotation, optional := unicornutil.ValueTypeAnnotation(*a.ctx, declaration)
			if annotation != nil {
				if optional {
					return false
				}
				if class := unicornutil.ClassifyTypeAnnotation(*a.ctx, annotation, options); class != unicornutil.TypeUnknown {
					return class == unicornutil.TypeTarget
				}
			}
			if declaration.Kind == ast.KindVariableDeclaration &&
				ast.IsVarConst(declaration.Parent) &&
				ast.IsIdentifier(declaration.Name()) &&
				declaration.Initializer() != nil {
				if a.isNamedBuiltin(declaration.Initializer(), options, isConstruction, visited) {
					return true
				}
			}
		}
	}
	return a.ctx.TypeChecker != nil &&
		unicornutil.ClassifyType(*a.ctx, utils.ContextualParametersFor(*a.ctx).TypeAtLocation(node), unicornutil.TypeClassifierOptions{
			IsTargetType: func(t *checker.Type) bool {
				symbol := checker.Type_symbol(t)
				if symbol == nil || !options.TargetTypeNames.Has(symbol.Name()) {
					return false
				}
				program := lintprogram.FromContext(a.ctx)
				return program == nil || typeutil.IsSymbolFromDefaultLibrary(program, symbol)
			},
			NonTargetSymbolLessTypeFlags: checker.TypeFlagsObject,
		}) == unicornutil.TypeTarget
}

func isCheckerNumberType(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsNumber|checker.TypeFlagsNumberLiteral)
}

func isNullishOnlyType(t *checker.Type) bool {
	if t == nil {
		return false
	}
	if utils.IsUnionType(t) {
		parts := utils.UnionTypeParts(t)
		return len(parts) > 0 && !slices.ContainsFunc(parts, func(part *checker.Type) bool {
			return !utils.IsTypeFlagSet(part, checker.TypeFlagsNull|checker.TypeFlagsUndefined)
		})
	}
	return utils.IsTypeFlagSet(t, checker.TypeFlagsNull|checker.TypeFlagsUndefined)
}

func isNumberTypeAnnotationNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipTypeParentheses(node)
	if node.Kind == ast.KindNumberKeyword {
		return true
	}
	if node.Kind == ast.KindLiteralType {
		literal := node.AsLiteralTypeNode().Literal
		if ast.IsPrefixUnaryExpression(literal) && literal.AsPrefixUnaryExpression().Operator == ast.KindMinusToken {
			literal = literal.AsPrefixUnaryExpression().Operand
		}
		return ast.IsNumericLiteral(literal)
	}
	return false
}

func isAllowedExplicitAnnotation(node *ast.Node) bool {
	return node != nil && ast.SkipTypeParentheses(node).Kind == ast.KindNumberKeyword
}

func includeNullishClass(class unicornutil.TypeClass, options unicornutil.TypeClassifierOptions) unicornutil.TypeClass {
	if options.AllowNullishInMixedUnion {
		return class
	}
	return combineNumberUnion(class, unicornutil.TypeNullish, options)
}

func combineNumberUnion(a, b unicornutil.TypeClass, options unicornutil.TypeClassifierOptions) unicornutil.TypeClass {
	if options.AllowNullishInMixedUnion {
		if a == unicornutil.TypeNullish && b == unicornutil.TypeNullish {
			return unicornutil.TypeNullish
		}
		if a == unicornutil.TypeNullish {
			return b
		}
		if b == unicornutil.TypeNullish {
			return a
		}
	} else {
		if a == unicornutil.TypeNullish {
			a = unicornutil.TypeNonTarget
		}
		if b == unicornutil.TypeNullish {
			b = unicornutil.TypeNonTarget
		}
	}
	if a == unicornutil.TypeTarget && b == unicornutil.TypeTarget {
		return unicornutil.TypeTarget
	}
	if options.TreatMixedUnionAsNonTarget && (a == unicornutil.TypeNonTarget || b == unicornutil.TypeNonTarget) {
		return unicornutil.TypeNonTarget
	}
	if a == unicornutil.TypeNonTarget && b == unicornutil.TypeNonTarget {
		return unicornutil.TypeNonTarget
	}
	return unicornutil.TypeUnknown
}

func isUndefinedValue(node *ast.Node) bool {
	return node != nil && ((ast.IsIdentifier(node) && node.Text() == "undefined") || node.Kind == ast.KindVoidExpression)
}

func isDateConstruction(node *ast.Node) bool {
	return node != nil && node.Kind == ast.KindNewExpression &&
		unicornutil.NodeMatchesPath(node.Expression(), "Date")
}

func isMathMethodName(name string) bool {
	switch name {
	case "abs", "acos", "acosh", "asin", "asinh", "atan", "atanh", "atan2",
		"cbrt", "ceil", "clz32", "cos", "cosh", "exp", "expm1", "f16round",
		"floor", "fround", "hypot", "imul", "log", "log1p", "log10", "log2",
		"max", "min", "pow", "random", "round", "sign", "sin", "sinh", "sqrt",
		"tan", "tanh", "trunc":
		return true
	}
	return false
}

func isDateNumberMethodName(name string) bool {
	switch name {
	case "getDate", "getDay", "getFullYear", "getHours", "getMilliseconds",
		"getMinutes", "getMonth", "getSeconds", "getTime", "getTimezoneOffset",
		"getUTCDate", "getUTCDay", "getUTCFullYear", "getUTCHours", "getUTCMilliseconds",
		"getUTCMinutes", "getUTCMonth", "getUTCSeconds",
		"setDate", "setFullYear", "setHours", "setMilliseconds",
		"setMinutes", "setMonth", "setSeconds", "setTime",
		"setUTCDate", "setUTCFullYear", "setUTCHours", "setUTCMilliseconds",
		"setUTCMinutes", "setUTCMonth", "setUTCSeconds", "valueOf":
		return true
	}
	return false
}
