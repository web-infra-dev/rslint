package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// StringReceiverOptions controls opt-in syntactic non-string checks in
// IsKnownNonStringWithOptions. The zero value matches IsKnownNonString.
type StringReceiverOptions struct {
	CheckClassSyntax  bool // Classify `new CustomClass()`, `this`, and `super` via local class heritage (excluding String subclasses).
	CheckObjectSyntax bool // Classify object literals as non-strings.
}

// IsKnownNonString reports whether node's type is definitely not string-like.
// It follows local TypeScript annotations and const initializers before using
// the checker, matching Unicorn's source-only behavior for files that are not
// part of a configured project. Unknown receivers return false so syntactic
// string rules can still report them.
func IsKnownNonString(ctx rule.RuleContext, node *ast.Node) bool {
	return IsKnownNonStringWithOptions(ctx, node, StringReceiverOptions{})
}

// IsKnownNonStringWithOptions reports whether node is definitely not
// string-like, with opt-in syntactic checks beyond IsKnownNonString.
func IsKnownNonStringWithOptions(ctx rule.RuleContext, node *ast.Node, options StringReceiverOptions) bool {
	return classifyStringReceiver(ctx, node, &stringReceiverWalkState{
		visiting:          map[*ast.Symbol]bool{},
		memo:              map[*ast.Symbol]TypeClass{},
		checkClassSyntax:  options.CheckClassSyntax,
		checkObjectSyntax: options.CheckObjectSyntax,
	}) == TypeNonTarget
}

// IsKnownNonStringSyntax uses authored syntax and annotations without compiler
// inference, matching rules running without upstream parser type services.
func IsKnownNonStringSyntax(ctx rule.RuleContext, node *ast.Node) bool {
	ctx.TypeChecker = nil
	return classifyStringReceiver(ctx, node, &stringReceiverWalkState{
		visiting: make(map[*ast.Symbol]bool), memo: make(map[*ast.Symbol]TypeClass), callReturnTypes: true,
	}) == TypeNonTarget
}

// IsKnownNonStringWithAnnotations follows authored TypeScript and JSDoc
// annotations through local calls, assignments, and logical expressions.
func IsKnownNonStringWithAnnotations(ctx rule.RuleContext, node *ast.Node) bool {
	return classifyStringReceiver(ctx, node, &stringReceiverWalkState{
		visiting: make(map[*ast.Symbol]bool), memo: make(map[*ast.Symbol]TypeClass),
		callReturnTypes: true, includeJSDoc: true, followResultTypes: true,
	}) == TypeNonTarget
}

// IsKnownNonStringType reports whether the checker alone proves that node is
// not string-like. Rules that require type information and intentionally do
// not follow Unicorn's syntax classifier use this narrower helper.
func IsKnownNonStringType(ctx rule.RuleContext, node *ast.Node) bool {
	if ctx.TypeChecker == nil || node == nil {
		return false
	}

	return classifyRequiredStringType(ctx, node) == TypeNonTarget
}

type stringReceiverWalkState struct {
	visiting map[*ast.Symbol]bool
	memo     map[*ast.Symbol]TypeClass
	depth    int
	steps    int
	// The source-only regex classifier also follows authored call returns.
	// Legacy syntactic classifiers retain their precedence for String calls.
	callReturnTypes   bool
	includeJSDoc      bool
	followResultTypes bool
	checkClassSyntax  bool
	checkObjectSyntax bool
}

type stringTypeWalkState struct {
	visiting map[*ast.Symbol]bool
	memo     map[*ast.Symbol]TypeClass
	depth    int
	steps    int
	mayBeAny bool
}

func newStringTypeWalkState() *stringTypeWalkState {
	return &stringTypeWalkState{visiting: make(map[*ast.Symbol]bool), memo: make(map[*ast.Symbol]TypeClass)}
}

const (
	maxStringReceiverDepth = 1024
	maxStringReceiverSteps = 4096
)

func classifyStringReceiver(ctx rule.RuleContext, node *ast.Node, state *stringReceiverWalkState) TypeClass {
	if node == nil || state.depth >= maxStringReceiverDepth || state.steps >= maxStringReceiverSteps {
		return TypeUnknown
	}
	if state.includeJSDoc {
		node = utils.ESTreeRuntimeExpression(node)
	} else {
		node = ast.SkipParentheses(node)
	}
	if node == nil {
		return TypeUnknown
	}

	state.depth++
	state.steps++
	defer func() { state.depth-- }()

	// Unicorn ignores a satisfies annotation and classifies the expression.
	if node.Kind == ast.KindSatisfiesExpression {
		return classifyStringReceiver(ctx, node.Expression(), state)
	}
	// An informative assertion wins. `any` and `unknown` fall through to the
	// wrapped expression, matching upstream's getTypeFromExpression.
	if node.Kind == ast.KindAsExpression || node.Kind == ast.KindTypeAssertionExpression {
		if class := classifyStringTypeSyntax(ctx, node.Type(), newStringTypeWalkState(), state.includeJSDoc); class != TypeUnknown {
			return class
		}
		return classifyStringReceiver(ctx, node.Expression(), state)
	}
	if node.Kind == ast.KindNonNullExpression {
		return classifyStringReceiver(ctx, node.Expression(), state)
	}

	if ast.IsIdentifier(node) {
		if class := classifyStringIdentifier(ctx, node, state); class != TypeUnknown {
			return class
		}
	}
	if node.Kind == ast.KindConditionalExpression {
		conditional := node.AsConditionalExpression()
		class := combineTypeClassUnion([]TypeClass{
			classifyStringReceiver(ctx, conditional.WhenTrue, state),
			classifyStringReceiver(ctx, conditional.WhenFalse, state),
		})
		if class != TypeUnknown {
			return class
		}
	}
	if ast.IsBinaryExpression(node) {
		binary := node.AsBinaryExpression()
		operator := binary.OperatorToken.Kind
		if operator == ast.KindCommaToken || (state.followResultTypes && operator == ast.KindEqualsToken) {
			if class := classifyStringReceiver(ctx, binary.Right, state); class != TypeUnknown {
				return class
			}
		}
		if state.followResultTypes && (operator == ast.KindAmpersandAmpersandToken || operator == ast.KindBarBarToken || operator == ast.KindQuestionQuestionToken) {
			class := combineTypeClassUnion([]TypeClass{
				classifyStringReceiver(ctx, binary.Left, state),
				classifyStringReceiver(ctx, binary.Right, state),
			})
			if class != TypeUnknown {
				return class
			}
		}
	}
	if state.callReturnTypes && ast.IsCallExpression(node) && !ast.IsOptionalChain(node) {
		callee := utils.ESTreeCallCallee(node.Expression())
		if callee != nil && ast.IsIdentifier(callee) {
			if class := classifyStringFunctionReturn(ctx, callee); class != TypeUnknown {
				return class
			}
		}
	}
	if isSyntacticStringCall(node) {
		return TypeTarget
	}
	if state.checkObjectSyntax && node.Kind == ast.KindObjectLiteralExpression {
		return TypeNonTarget
	}
	if state.checkClassSyntax {
		switch {
		case node.Kind == ast.KindThisKeyword:
			if class := classifyStringThisExpression(ctx, node, state.includeJSDoc); class != TypeUnknown {
				return class
			}
		case node.Kind == ast.KindSuperKeyword:
			if class := classifyStringSuperExpression(ctx, node); class != TypeUnknown {
				return class
			}
		case ast.IsNewExpression(node):
			if class := classifyStringClassReference(ctx, node.Expression(), newStringTypeWalkState()); class != TypeUnknown {
				return class
			}
		}
	}

	if ctx.TypeChecker != nil {
		return classifyStringType(ctx, node)
	}
	return TypeUnknown
}

func classifyStringIdentifier(ctx rule.RuleContext, node *ast.Node, state *stringReceiverWalkState) TypeClass {
	if ctx.Refs == nil {
		return TypeUnknown
	}
	symbol := ctx.Refs.ResolveInFile(node)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return TypeUnknown
	}
	if class, ok := state.memo[symbol]; ok {
		return class
	}
	if state.visiting[symbol] {
		return TypeUnknown
	}
	state.visiting[symbol] = true
	defer delete(state.visiting, symbol)

	declaration := symbol.Declarations()[0]
	if declaration == nil {
		return TypeUnknown
	}
	if ast.IsVariableDeclaration(declaration) || ast.IsParameterDeclaration(declaration) {
		annotation := declaration.Type()
		if state.includeJSDoc {
			annotation, _ = ValueTypeAnnotation(ctx, declaration)
		}
		if class := classifyStringTypeSyntax(ctx, annotation, newStringTypeWalkState(), state.includeJSDoc); class != TypeUnknown {
			state.memo[symbol] = class
			return class
		}
	}
	if !ast.IsVariableDeclaration(declaration) {
		return TypeUnknown
	}

	declarationList := declaration.Parent
	variable := declaration.AsVariableDeclaration()
	if declarationList == nil || !ast.IsVariableDeclarationList(declarationList) ||
		!ast.IsVarConstLike(declarationList) || variable.Name() == nil ||
		!ast.IsIdentifier(variable.Name()) || variable.Initializer == nil {
		return TypeUnknown
	}
	class := classifyStringReceiver(ctx, variable.Initializer, state)
	state.memo[symbol] = class
	return class
}

// The positive string proof also accepts the same TS-shaped nodes parsed from
// JSDoc; existing classifiers retain their original JSDoc policy.
func classifyStringTypeSyntax(ctx rule.RuleContext, node *ast.Node, state *stringTypeWalkState, includeJSDoc bool) TypeClass {
	if node == nil || (!includeJSDoc && utils.IsJSDocSyntaxNode(node)) || state.depth >= maxStringReceiverDepth || state.steps >= maxStringReceiverSteps {
		state.mayBeAny = true
		return TypeUnknown
	}
	state.depth++
	state.steps++
	defer func() { state.depth-- }()
	for node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
		if node == nil {
			state.mayBeAny = true
			return TypeUnknown
		}
	}
	if node.Kind == ast.KindTypeOperator {
		operator := node.AsTypeOperatorNode()
		if operator.Operator != ast.KindReadonlyKeyword {
			state.mayBeAny = true
			return TypeUnknown
		}
		return classifyStringTypeSyntax(ctx, operator.Type, state, includeJSDoc)
	}

	switch node.Kind {
	case ast.KindJSDocNonNullableType:
		return classifyStringTypeSyntax(ctx, node.Type(), state, includeJSDoc)
	case ast.KindAnyKeyword:
		state.mayBeAny = true
		return TypeUnknown
	case ast.KindUnknownKeyword:
		return TypeUnknown
	case ast.KindStringKeyword:
		return TypeTarget
	case ast.KindLiteralType:
		literal := node.AsLiteralTypeNode().Literal
		if literal != nil && ast.IsStringLiteralLike(literal) {
			return TypeTarget
		}
		return TypeNonTarget
	case ast.KindNullKeyword, ast.KindUndefinedKeyword,
		ast.KindBigIntKeyword, ast.KindBooleanKeyword, ast.KindNeverKeyword,
		ast.KindNumberKeyword, ast.KindSymbolKeyword, ast.KindVoidKeyword,
		ast.KindArrayType, ast.KindTupleType, ast.KindTypeLiteral,
		ast.KindFunctionType, ast.KindConstructorType:
		return TypeNonTarget
	case ast.KindUnionType:
		types := node.AsUnionTypeNode().Types.Nodes
		classes := make([]TypeClass, 0, len(types))
		for _, part := range types {
			classes = append(classes, classifyStringTypeSyntax(ctx, part, state, includeJSDoc))
		}
		return combineTypeClassUnion(classes)
	case ast.KindIntersectionType:
		types := node.AsIntersectionTypeNode().Types.Nodes
		classes := make([]TypeClass, 0, len(types))
		for _, part := range types {
			classes = append(classes, classifyStringTypeSyntax(ctx, part, state, includeJSDoc))
		}
		return combineStringIntersection(classes)
	case ast.KindTypeReference:
		return classifyStringTypeReference(ctx, node.AsTypeReferenceNode().TypeName, state)
	default:
		state.mayBeAny = true
		return TypeUnknown
	}
}

func classifyStringTypeReference(
	ctx rule.RuleContext,
	typeName *ast.Node,
	state *stringTypeWalkState,
) (class TypeClass) {
	if typeName == nil || !ast.IsIdentifier(typeName) || ctx.Refs == nil || state.depth >= maxStringReceiverDepth || state.steps >= maxStringReceiverSteps {
		state.mayBeAny = true
		return TypeUnknown
	}
	state.depth++
	state.steps++
	defer func() { state.depth-- }()
	symbol := ctx.Refs.ResolveInFileWithMeaning(
		typeName, ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias,
	)
	if symbol == nil || state.visiting[symbol] {
		state.mayBeAny = true
		return TypeUnknown
	}
	if cached, known := state.memo[symbol]; known {
		return cached
	}
	state.visiting[symbol] = true
	defer func() {
		delete(state.visiting, symbol)
		state.memo[symbol] = class
	}()

	for _, declaration := range symbol.Declarations() {
		if declaration == nil {
			continue
		}
		switch declaration.Kind {
		case ast.KindTypeAliasDeclaration:
			return classifyStringTypeSyntax(ctx, declaration.AsTypeAliasDeclaration().Type, state, false)
		case ast.KindTypeParameter:
			// Alias arguments are not substituted here. A constraint alone cannot
			// exclude an actual or defaulted any argument.
			if declaration.Parent != nil && declaration.Parent.Kind == ast.KindTypeAliasDeclaration {
				state.mayBeAny = true
			}
			return classifyStringTypeSyntax(ctx, declaration.AsTypeParameterDeclaration().Constraint, state, false)
		case ast.KindInterfaceDeclaration:
			return classifyStringInterface(ctx, declaration, state)
		case ast.KindClassDeclaration, ast.KindClassExpression:
			return classifyStringClass(ctx, declaration, state, true)
		}
	}
	state.mayBeAny = true
	return TypeUnknown
}

func classifyStringInterface(
	ctx rule.RuleContext,
	node *ast.Node,
	state *stringTypeWalkState,
) TypeClass {
	declaration := node.AsInterfaceDeclaration()
	if declaration.HeritageClauses == nil || len(declaration.HeritageClauses.Nodes) == 0 {
		return TypeNonTarget
	}
	classes := make([]TypeClass, 0, len(declaration.HeritageClauses.Nodes))
	for _, clauseNode := range declaration.HeritageClauses.Nodes {
		clause := clauseNode.AsHeritageClause()
		if clause == nil || clause.Token != ast.KindExtendsKeyword || clause.Types == nil {
			continue
		}
		for _, heritageNode := range clause.Types.Nodes {
			if heritageNode == nil || heritageNode.Kind != ast.KindTypeReference {
				classes = append(classes, TypeUnknown)
				continue
			}
			heritage := heritageNode.AsTypeReferenceNode()
			classes = append(classes, classifyStringTypeReference(ctx, heritage.TypeName, state))
		}
	}
	if len(classes) == 0 {
		return TypeNonTarget
	}
	return combineStringIntersection(classes)
}

func classifyStringThisExpression(ctx rule.RuleContext, node *ast.Node, includeJSDoc bool) TypeClass {
	kind, target := resolveThisBinding(node)
	switch kind {
	case thisBindingExplicitType:
		return classifyStringTypeSyntax(ctx, target, newStringTypeWalkState(), includeJSDoc)
	case thisBindingClass:
		return classifyStringClass(ctx, target, newStringTypeWalkState(), false)
	case thisBindingStaticOrObject:
		return TypeNonTarget
	default:
		return TypeUnknown
	}
}

func classifyStringSuperExpression(ctx rule.RuleContext, node *ast.Node) TypeClass {
	kind, target := resolveSuperBinding(node)
	switch kind {
	case thisBindingClass:
		return classifyStringClassReference(ctx, target, newStringTypeWalkState())
	case thisBindingStaticOrObject:
		return TypeNonTarget
	default:
		return TypeUnknown
	}
}

func classifyStringClass(
	ctx rule.RuleContext,
	node *ast.Node,
	state *stringTypeWalkState,
	fromTypeReference bool,
) TypeClass {
	heritage := ast.GetClassExtendsHeritageElement(node)
	if heritage == nil {
		return TypeNonTarget
	}
	superClass := ast.SkipParentheses(heritage.AsExpressionWithTypeArguments().Expression)
	// Unicorn's getClassHeritageType requires an identifier only when entering
	// from a type reference. Its recursive getClassType also follows inline
	// class expressions reached through a superclass or const initializer.
	if superClass == nil || (fromTypeReference && !ast.IsIdentifier(superClass)) {
		return TypeUnknown
	}
	return classifyStringClassReference(ctx, superClass, state)
}

func classifyStringClassReference(
	ctx rule.RuleContext,
	node *ast.Node,
	state *stringTypeWalkState,
) TypeClass {
	node = ast.SkipParentheses(node)
	if node == nil || state.depth >= maxStringReceiverDepth || state.steps >= maxStringReceiverSteps {
		state.mayBeAny = true
		return TypeUnknown
	}
	state.depth++
	state.steps++
	defer func() { state.depth-- }()
	if node.Kind == ast.KindClassDeclaration || node.Kind == ast.KindClassExpression {
		return classifyStringClass(ctx, node, state, false)
	}
	if !ast.IsIdentifier(node) || ctx.Refs == nil {
		return TypeUnknown
	}

	symbol := ctx.Refs.ResolveInFileWithMeaning(
		node, ast.SymbolFlagsValue|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias,
	)
	if symbol == nil || len(symbol.Declarations()) == 0 || state.visiting[symbol] {
		state.mayBeAny = true
		return TypeUnknown
	}
	state.visiting[symbol] = true
	defer delete(state.visiting, symbol)

	// Match Unicorn's first definition, including merged type/value
	// declarations. Skipping an earlier type declaration changes its answer.
	declaration := symbol.Declarations()[0]
	if declaration == nil {
		return TypeUnknown
	}
	switch declaration.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression:
		return classifyStringClass(ctx, declaration, state, false)
	case ast.KindVariableDeclaration:
		declarationList := declaration.Parent
		variable := declaration.AsVariableDeclaration()
		if declarationList == nil || !ast.IsVariableDeclarationList(declarationList) ||
			!ast.IsVarConst(declarationList) || variable.Name() == nil ||
			!ast.IsIdentifier(variable.Name()) || variable.Initializer == nil {
			return TypeUnknown
		}
		return classifyStringClassReference(ctx, variable.Initializer, state)
	}
	return TypeUnknown
}

func combineStringIntersection(classes []TypeClass) TypeClass {
	allNonTarget := true
	for _, class := range classes {
		if class == TypeTarget {
			return TypeTarget
		}
		allNonTarget = allNonTarget && class == TypeNonTarget
	}
	if allNonTarget {
		return TypeNonTarget
	}
	return TypeUnknown
}

func isSyntacticStringCall(node *ast.Node) bool {
	if node == nil || !ast.IsCallExpression(node) || ast.IsOptionalChainRoot(node) {
		return false
	}
	callee := utils.ESTreeCallCallee(node.AsCallExpression().Expression)
	if callee == nil {
		return false
	}
	if ast.IsIdentifier(callee) {
		return callee.AsIdentifier().Text == "String"
	}
	if !ast.IsPropertyAccessExpression(callee) || ast.IsOptionalChainRoot(callee) {
		return false
	}
	access := callee.AsPropertyAccessExpression()
	object := utils.ESTreeRuntimeExpression(access.Expression)
	property := access.Name()
	if object == nil || !ast.IsIdentifier(object) || object.AsIdentifier().Text != "String" ||
		property == nil || !ast.IsIdentifier(property) {
		return false
	}
	method := property.AsIdentifier().Text
	return method == "fromCharCode" || method == "fromCodePoint"
}

func classifyStringType(ctx rule.RuleContext, node *ast.Node) TypeClass {
	t := ctx.TypeChecker.GetTypeAtLocation(node)
	return classifyStringCheckerType(ctx, t, nil)
}

func classifyStringCheckerType(ctx rule.RuleContext, t *checker.Type, visited map[*checker.Type]struct{}) TypeClass {
	if t == nil || utils.IsTypeAnyType(t) || utils.IsTypeUnknownType(t) || utils.IsIntrinsicErrorType(t) {
		return TypeUnknown
	}
	if visited != nil {
		if _, seen := visited[t]; seen {
			return TypeUnknown
		}
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
		return TypeNonTarget
	}
	if utils.IsTypeParameter(t) {
		constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, t)
		if constraint == nil || constraint == t {
			return TypeUnknown
		}
		if visited == nil {
			visited = make(map[*checker.Type]struct{}, 4)
		}
		visited[t] = struct{}{}
		defer delete(visited, t)
		return classifyStringCheckerType(ctx, constraint, visited)
	}
	if utils.IsUnionType(t) {
		parts := utils.UnionTypeParts(t)
		classes := make([]TypeClass, 0, len(parts))
		for _, part := range parts {
			classes = append(classes, classifyStringCheckerType(ctx, part, visited))
		}
		return combineTypeClassUnion(classes)
	}
	if utils.IsIntersectionType(t) {
		parts := utils.IntersectionTypeParts(t)
		classes := make([]TypeClass, 0, len(parts))
		for _, part := range parts {
			classes = append(classes, classifyStringCheckerType(ctx, part, visited))
		}
		return combineStringIntersection(classes)
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike) ||
		(utils.IsIntrinsicType(t) && t.AsIntrinsicType().IntrinsicName() == "string") {
		return TypeTarget
	}
	// TypeScript's public API exposes true/false as intrinsic types, but tsgo
	// carries them under TypeFlagsBooleanLiteral without TypeFlagsIntrinsic.
	if utils.IsTypeFlagSet(t, checker.TypeFlagsBooleanLiteral) {
		return TypeNonTarget
	}

	constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, t)
	if constraint != nil && constraint != t {
		if visited == nil {
			visited = make(map[*checker.Type]struct{}, 4)
		}
		visited[t] = struct{}{}
		defer delete(visited, t)
		return classifyStringCheckerType(ctx, constraint, visited)
	}
	if stringTypeHasTargetBase(ctx, t, visited) {
		return TypeTarget
	}
	if utils.IsIntrinsicType(t) {
		return TypeNonTarget
	}
	if _, ok := TypeSymbolName(t); !ok {
		return TypeUnknown
	}
	// is-string.js configures createTypeCheckers with no target type names, so
	// every named non-intrinsic type is a known non-string at this point.
	return TypeNonTarget
}

func stringTypeHasTargetBase(ctx rule.RuleContext, t *checker.Type, visited map[*checker.Type]struct{}) bool {
	symbol := checker.Type_symbol(t)
	if symbol == nil || symbol.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) == 0 {
		return false
	}
	declared := checker.Checker_getDeclaredTypeOfSymbol(ctx.TypeChecker, symbol)
	if declared == nil {
		return false
	}
	if visited != nil {
		if _, seen := visited[declared]; seen {
			return false
		}
	}
	bases := checker.Checker_getBaseTypes(ctx.TypeChecker, declared)
	if len(bases) == 0 {
		return false
	}
	if visited == nil {
		visited = make(map[*checker.Type]struct{}, 4)
	}
	visited[declared] = struct{}{}
	defer delete(visited, declared)
	for _, base := range bases {
		if classifyStringCheckerType(ctx, base, visited) == TypeTarget {
			return true
		}
	}
	return false
}

func classifyRequiredStringType(ctx rule.RuleContext, node *ast.Node) TypeClass {
	return classifyRequiredStringCheckerType(ctx, ctx.TypeChecker.GetTypeAtLocation(node))
}

func classifyRequiredStringCheckerType(ctx rule.RuleContext, t *checker.Type) TypeClass {
	return ClassifyType(ctx, t, TypeClassifierOptions{
		HeritageSymbolFlags:          ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
		NonTargetSymbolLessTypeFlags: checker.TypeFlagsObject,
		IsTargetType: func(t *checker.Type) bool {
			return utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike)
		},
	})
}
