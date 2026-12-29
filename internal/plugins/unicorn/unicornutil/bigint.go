package unicornutil

import (
	"math/big"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// IsBigInt recognizes BigInt expressions using available types, authored syntax,
// and side-effect-free static values.
func IsBigInt(ctx *rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, node *ast.Node) bool {
	if ctx == nil || node == nil {
		return false
	}
	if utils.IsESTreeLiteralKind(node.Kind) || node.Kind == ast.KindNoSubstitutionTemplateLiteral {
		return ast.IsBigIntLiteral(node)
	}
	if ctx.TypeChecker != nil && typeIncludesBigInt(utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node), nil) {
		return true
	}
	walk := newBigIntWalk(ctx)
	if walk.fromSyntax(node) {
		return true
	}
	if evaluator == nil {
		return false
	}
	value, ok := evaluator.EvalValueIfNoSideEffects(node)
	_, isBigInt := value.(*big.Int)
	return ok && isBigInt && !HasJSDocTypeReference(*ctx, node, make(map[*ast.Symbol]bool))
}

func typeIncludesBigInt(value *checker.Type, visited map[*checker.Type]struct{}) bool {
	if value == nil {
		return false
	}
	if utils.IsTypeFlagSet(value, checker.TypeFlagsBigIntLike) {
		return true
	}
	if !utils.IsUnionType(value) && !utils.IsIntersectionType(value) {
		return false
	}
	if visited != nil {
		if _, seen := visited[value]; seen {
			return false
		}
	} else {
		visited = make(map[*checker.Type]struct{}, 4)
	}
	visited[value] = struct{}{}
	for _, member := range value.Types() {
		if typeIncludesBigInt(member, visited) {
			return true
		}
	}
	return false
}

type bigIntAnnotationClass uint8

const (
	annotationOther bigIntAnnotationClass = iota
	annotationBigInt
	annotationAny
)

type bigIntDeclCacheKey struct{}

type bigIntAliasInstance struct {
	declaration *ast.Node
	arguments   string
}

type bigIntWalk struct {
	ctx             *rule.RuleContext
	bindings        map[*ast.Node]bigIntAnnotationClass
	active          map[*ast.Node]bool
	fileCache       map[*ast.Node]bigIntAnnotationClass
	instances       map[bigIntAliasInstance]bigIntAnnotationClass
	activeInstances map[bigIntAliasInstance]bool
	calls           map[*ast.Symbol]bool
	hitCycle        bool
}

func newBigIntWalk(ctx *rule.RuleContext) *bigIntWalk {
	return &bigIntWalk{
		ctx: ctx,
		fileCache: rule.CachedByFile(*ctx, bigIntDeclCacheKey{}, func() map[*ast.Node]bigIntAnnotationClass {
			return make(map[*ast.Node]bigIntAnnotationClass)
		}),
	}
}

func (walk *bigIntWalk) ensureMaps() {
	if walk.bindings == nil {
		walk.bindings = make(map[*ast.Node]bigIntAnnotationClass, 4)
		walk.active = make(map[*ast.Node]bool, 4)
	}
}

// Type information is optional. Recognize BigInt from the operand's syntax
// and authored annotations even in a project-free file.
func (walk *bigIntWalk) fromSyntax(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindBigIntLiteral:
		return true
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		annotation := node.Type()
		return walk.classify(annotation) == annotationBigInt ||
			((annotation.Kind == ast.KindAnyKeyword || annotation.Kind == ast.KindUnknownKeyword) &&
				walk.fromSyntax(node.Expression()))
	case ast.KindSatisfiesExpression:
		return walk.classify(node.Type()) == annotationBigInt ||
			walk.fromSyntax(node.Expression())
	case ast.KindNonNullExpression:
		return walk.fromSyntax(node.Expression())
	case ast.KindIdentifier:
		if walk.ctx.Refs == nil {
			return false
		}
		symbol := walk.ctx.Refs.ResolveInFile(node)
		if symbol == nil || len(symbol.Declarations()) != 1 {
			return false
		}
		declaration := symbol.Declarations()[0]
		if result, ok := walk.fileCache[declaration]; ok {
			return result == annotationBigInt
		}
		if result, ok := walk.bindings[declaration]; ok {
			if walk.active[declaration] {
				walk.hitCycle = true
			}
			return result == annotationBigInt
		}
		walk.ensureMaps()
		annotation, _ := ValueTypeAnnotation(*walk.ctx, declaration)
		if annotation != nil {
			walk.bindings[declaration] = annotationOther
			walk.active[declaration] = true
			prevHit := walk.hitCycle
			walk.hitCycle = false
			res := walk.classify(annotation)
			childHit := walk.hitCycle
			walk.hitCycle = prevHit || childHit
			walk.active[declaration] = false
			walk.bindings[declaration] = res
			if !childHit {
				walk.fileCache[declaration] = res
			}
			return res == annotationBigInt
		}
		if declaration.Kind != ast.KindVariableDeclaration || !ast.IsVarConst(declaration) {
			return false
		}
		// Break cycles and reuse the result for repeated aliases in this operand.
		walk.bindings[declaration] = annotationOther
		walk.active[declaration] = true
		prevHit := walk.hitCycle
		walk.hitCycle = false
		isBigInt := walk.fromSyntax(declaration.Initializer())
		childHit := walk.hitCycle
		walk.hitCycle = prevHit || childHit
		walk.active[declaration] = false
		res := annotationOther
		if isBigInt {
			res = annotationBigInt
		}
		walk.bindings[declaration] = res
		if !childHit {
			walk.fileCache[declaration] = res
		}
		return isBigInt
	case ast.KindCallExpression:
		return walk.bigIntCall(node)
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		return walk.fromSyntax(conditional.WhenTrue) || walk.fromSyntax(conditional.WhenFalse)
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		switch unary.Operator {
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return walk.fromSyntax(unary.Operand)
		}
	case ast.KindPostfixUnaryExpression:
		return walk.fromSyntax(node.AsPostfixUnaryExpression().Operand)
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindCommaToken, ast.KindEqualsToken:
			return walk.fromSyntax(binary.Right)
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return walk.fromSyntax(binary.Left) || walk.fromSyntax(binary.Right)
		case ast.KindPlusToken, ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken, ast.KindPercentToken,
			ast.KindAsteriskAsteriskToken, ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
			ast.KindBarToken, ast.KindCaretToken, ast.KindAmpersandToken:
			return walk.fromSyntax(binary.Left) && walk.fromSyntax(binary.Right)
		}
	}
	return false
}

func (walk *bigIntWalk) classify(annotation *ast.Node) bigIntAnnotationClass {
	if annotation == nil {
		return annotationOther
	}
	annotation = ast.SkipTypeParentheses(annotation)
	var parts []*ast.Node
	switch annotation.Kind {
	case ast.KindBigIntKeyword:
		return annotationBigInt
	case ast.KindAnyKeyword, ast.KindJSDocAllType:
		return annotationAny
	case ast.KindLiteralType:
		literal := annotation.AsLiteralTypeNode().Literal
		if ast.IsPrefixUnaryExpression(literal) {
			literal = literal.AsPrefixUnaryExpression().Operand
		}
		if ast.IsBigIntLiteral(literal) {
			return annotationBigInt
		}
		return annotationOther
	case ast.KindJSDocNullableType, ast.KindJSDocNonNullableType, ast.KindJSDocOptionalType:
		return walk.classify(annotation.Type())
	case ast.KindTypeReference:
		return walk.classifyReference(annotation)
	case ast.KindUnionType:
		parts = annotation.AsUnionTypeNode().Types.Nodes
	case ast.KindIntersectionType:
		parts = annotation.AsIntersectionTypeNode().Types.Nodes
	default:
		return annotationOther
	}

	// An explicit any overrides the other members, even through an alias.
	// An unknown member contributes no evidence and is neutral in an intersection.
	result := annotationOther
	for _, part := range parts {
		switch walk.classify(part) {
		case annotationAny:
			return annotationAny
		case annotationBigInt:
			result = annotationBigInt
		}
	}
	return result
}

type savedBigIntBinding struct {
	node    *ast.Node
	value   bigIntAnnotationClass
	existed bool
}

func (walk *bigIntWalk) classifyReference(reference *ast.Node) bigIntAnnotationClass {
	if walk.ctx.Refs == nil {
		return annotationOther
	}
	symbol := walk.ctx.Refs.ResolveInFileWithMeaning(reference.AsTypeReferenceNode().TypeName, ast.SymbolFlagsType)
	if symbol == nil {
		return annotationOther
	}
	declaration := ast.GetDeclarationOfKind(symbol, ast.KindTypeAliasDeclaration)
	var referencedType *ast.Node
	var parameters []*ast.Node
	if declaration != nil {
		referencedType = declaration.Type()
		parameters = declaration.TypeParameters()
	} else {
		declaration = ast.GetDeclarationOfKind(symbol, ast.KindTypeParameter)
		if declaration == nil {
			return annotationOther
		}
		referencedType = declaration.AsTypeParameterDeclaration().Constraint
	}
	if result, ok := walk.bindings[declaration]; ok {
		if walk.active[declaration] {
			walk.hitCycle = true
		}
		return result
	}
	// A generic alias's unbound parameter has no concrete type argument.
	if declaration.Kind == ast.KindTypeParameter && ast.IsTypeAliasDeclaration(declaration.Parent) {
		return annotationOther
	}

	if len(parameters) != 0 {
		// Keep each instantiation separate. Supplied arguments use the caller's
		// bindings, while defaults can reference earlier parameters of this alias.
		arguments := reference.TypeArguments()
		classes := make([]byte, min(len(arguments), len(parameters)))
		for i := range classes {
			classes[i] = byte(walk.classify(arguments[i]))
		}
		key := bigIntAliasInstance{declaration: declaration, arguments: string(classes)}
		if result, ok := walk.instances[key]; ok {
			if walk.activeInstances[key] {
				walk.hitCycle = true
			}
			return result
		}
		if walk.instances == nil {
			walk.instances = make(map[bigIntAliasInstance]bigIntAnnotationClass)
			walk.activeInstances = make(map[bigIntAliasInstance]bool)
		}
		walk.ensureMaps()
		// A default can resolve another instance of this alias with explicit arguments.
		walk.instances[key] = annotationOther
		walk.activeInstances[key] = true
		// Save and restore only this alias's own type parameters instead of
		// cloning the entire bindings map on every instantiation.
		saved := make([]savedBigIntBinding, len(parameters))
		for i, parameter := range parameters {
			prev, existed := walk.bindings[parameter]
			saved[i] = savedBigIntBinding{node: parameter, value: prev, existed: existed}
			if i < len(classes) {
				walk.bindings[parameter] = bigIntAnnotationClass(classes[i])
			} else {
				walk.bindings[parameter] = walk.classify(parameter.AsTypeParameterDeclaration().DefaultType)
			}
		}
		result := walk.classify(referencedType)
		walk.activeInstances[key] = false
		for _, entry := range saved {
			if entry.existed {
				walk.bindings[entry.node] = entry.value
			} else {
				delete(walk.bindings, entry.node)
			}
		}
		walk.instances[key] = result
		return result
	}
	if result, ok := walk.fileCache[declaration]; ok {
		return result
	}
	walk.ensureMaps()
	walk.bindings[declaration] = annotationOther
	walk.active[declaration] = true
	prevHit := walk.hitCycle
	walk.hitCycle = false
	result := walk.classify(referencedType)
	childHit := walk.hitCycle
	walk.hitCycle = prevHit || childHit
	walk.active[declaration] = false
	walk.bindings[declaration] = result
	if !childHit {
		walk.fileCache[declaration] = result
	}
	return result
}

func isGlobalBigInt(ctx *rule.RuleContext, node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	return node != nil && ast.IsIdentifier(node) && node.Text() == "BigInt" &&
		ctx.Globals.Access("BigInt").IsDeclared() && IsGlobalReference(*ctx, node)
}

func (walk *bigIntWalk) bigIntCall(node *ast.Node) bool {
	ctx := walk.ctx
	if ast.IsOptionalChain(node) {
		return false
	}
	callee := utils.ESTreeCallCallee(node.Expression())
	if isGlobalBigInt(ctx, callee) {
		return true
	}
	if call, ok := MatchDotMethodCall(node, DotMethodCallOptions{
		Methods: []string{"asIntN", "asUintN"},
	}); ok && isGlobalBigInt(ctx, call.Object) {
		return true
	}
	if ctx.Refs == nil {
		return false
	}
	symbol := ctx.Refs.ResolveInFile(callee)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return false
	}
	if cached, ok := walk.calls[symbol]; ok {
		return cached
	}
	declaration := symbol.Declarations()[0]
	var function *ast.Node
	switch declaration.Kind {
	case ast.KindFunctionDeclaration:
		function = declaration
	case ast.KindVariableDeclaration, ast.KindParameter:
		// An explicit TypeScript binding type takes precedence over JSDoc,
		// even when only the checker can resolve its return type.
		if bindingType := declaration.Type(); bindingType != nil && !utils.IsJSDocSyntaxNode(bindingType) &&
			!ast.IsFunctionTypeNode(ast.SkipTypeParentheses(bindingType)) {
			return false
		}
		initializer := utils.ESTreeRuntimeExpression(declaration.Initializer())
		if initializer != nil {
			initializer = ast.SkipOuterExpressions(initializer, ast.OEKParentheses|ast.OEKSatisfies|ast.OEKNonNullAssertions)
			if ast.IsFunctionExpressionOrArrowFunction(initializer) {
				function = initializer
			}
		}
	default:
		return false
	}
	if function != nil && ast.GetFunctionFlags(function)&ast.FunctionFlagsAsyncGenerator != 0 {
		return false
	}
	annotation := CallableReturnTypeAnnotation(*ctx, declaration)
	if annotation == nil && function != nil && ast.IsVariableDeclaration(declaration) {
		// Only infer a variable's return type from its initializer when the
		// binding has no explicit type of its own.
		if bindingType, _ := ValueTypeAnnotation(*ctx, declaration); bindingType == nil {
			annotation = CallableReturnTypeAnnotation(*ctx, function)
		}
	}
	res := walk.classify(annotation) == annotationBigInt && !callableHasWrites(*ctx, symbol)
	if walk.calls == nil {
		walk.calls = make(map[*ast.Symbol]bool, 4)
	}
	walk.calls[symbol] = res
	return res
}
