package no_unsafe_assignment

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	anySenderMessageIndex = iota
	errorSenderMessageIndex
)

func makeSenderMessages(id string, prefix string, suffix string) [2]rule.RuleMessage {
	return [2]rule.RuleMessage{
		{Id: id, Description: prefix + "`any`" + suffix},
		{Id: id, Description: prefix + "error typed" + suffix},
	}
}

func selectSenderMessage(senderType *checker.Type, messages *[2]rule.RuleMessage) rule.RuleMessage {
	if utils.IsIntrinsicErrorType(senderType) {
		return messages[errorSenderMessageIndex]
	}
	return messages[anySenderMessageIndex]
}

var (
	anyAssignmentMessages = makeSenderMessages(
		"anyAssignment",
		"Unsafe assignment of an ",
		" value.",
	)
	anyAssignmentThisMessages = makeSenderMessages(
		"anyAssignmentThis",
		"Unsafe assignment of an ",
		" value. `this` is typed as `any`.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.",
	)
	unsafeArrayPatternMessages = makeSenderMessages(
		"unsafeArrayPattern",
		"Unsafe array destructuring of an ",
		" array value.",
	)
	unsafeArrayPatternFromTupleMessages = makeSenderMessages(
		"unsafeArrayPatternFromTuple",
		"Unsafe array destructuring of a tuple element with an ",
		" value.",
	)
	unsafeObjectPatternMessages = makeSenderMessages(
		"unsafeObjectPattern",
		"Unsafe object destructuring of a property with an ",
		" value.",
	)
	unsafeArraySpreadMessages = makeSenderMessages(
		"unsafeArraySpread",
		"Unsafe spread of an ",
		" value in an array.",
	)
)

func buildAnyAssignmentMessage(sender *checker.Type) rule.RuleMessage {
	return selectSenderMessage(sender, &anyAssignmentMessages)
}
func buildAnyAssignmentThisMessage(sender *checker.Type) rule.RuleMessage {
	return selectSenderMessage(sender, &anyAssignmentThisMessages)
}
func buildUnsafeArrayPatternMessage(sender *checker.Type) rule.RuleMessage {
	return selectSenderMessage(sender, &unsafeArrayPatternMessages)
}
func buildUnsafeArrayPatternFromTupleMessage(sender *checker.Type) rule.RuleMessage {
	return selectSenderMessage(sender, &unsafeArrayPatternFromTupleMessages)
}
func buildUnsafeObjectPatternMessage(sender *checker.Type) rule.RuleMessage {
	return selectSenderMessage(sender, &unsafeObjectPatternMessages)
}
func buildUnsafeArraySpreadMessage(sender *checker.Type) rule.RuleMessage {
	return selectSenderMessage(sender, &unsafeArraySpreadMessages)
}

func buildUnsafeAssignmentMessage(typeChecker *checker.Checker, sender, receiver *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeAssignment",
		Description: "Unsafe assignment of type `" + typeChecker.TypeToString(sender) + "` to a variable of type `" + typeChecker.TypeToString(receiver) + "`.",
	}
}

func destructureReportRange(sourceFile *ast.SourceFile, receiverNode *ast.Node, defaultValue *ast.Node) core.TextRange {
	receiverRange := utils.TrimNodeTextRange(sourceFile, receiverNode)
	if defaultValue == nil {
		return receiverRange
	}
	return core.NewTextRange(receiverRange.Pos(), utils.TrimNodeTextRange(sourceFile, defaultValue).End())
}

func skipParensAndConstAssertions(node *ast.Node) *ast.Node {
	for node != nil {
		if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return nil
		}
		if node.Kind == ast.KindParenthesizedExpression || ast.IsConstAssertion(node) {
			node = node.Expression()
			continue
		}
		return node
	}
	return nil
}

// isPureSafeSender reports whether evaluating node via Checker.GetTypeAtLocation
// is syntactically guaranteed to:
//  1. yield a type that is neither `any` (TypeFlagsAny, including errorType) nor
//     a TypeReference (ObjectFlagsReference), even with strictNullChecks disabled;
//  2. perform no checker side effects observable by subsequent GetTypeAtLocation
//     queries (e.g. contextual parameter/binding-element typing, call/signature
//     resolution, or checking child expressions).
//
// Only use this in non-destructuring sender positions, where checkAssignment
// (and array spread checking) can report only on `any` or `TypeReference`
// sender types.
func isPureSafeSender(node *ast.Node) bool {
	for {
		node = skipParensAndConstAssertions(node)
		if node == nil {
			return false
		}
		if utils.IsGuaranteedSafeLiteral(node) {
			return true
		}
		switch node.Kind {
		case ast.KindVoidExpression:
			return ast.IsInExpressionContext(node)
		case ast.KindPrefixUnaryExpression:
			prefix := node.AsPrefixUnaryExpression()
			switch prefix.Operator {
			case ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken, ast.KindExclamationToken:
				node = prefix.Operand
				continue
			}
		}
		return false
	}
}

func unwrapNonJSDocObjectLiteral(node *ast.Node) *ast.Node {
	node = skipParensAndConstAssertions(node)
	if node == nil || node.Kind != ast.KindObjectLiteralExpression {
		return nil
	}
	return node
}

func hasSpreadAssignment(obj *ast.Node) bool {
	props := obj.AsObjectLiteralExpression().Properties
	if props == nil {
		return false
	}
	for _, prop := range props.Nodes {
		if prop.Kind == ast.KindSpreadAssignment {
			return true
		}
	}
	return false
}

// isPureLiteralObject reports whether node is a (possibly parenthesized or
// const-asserted) object literal whose properties are all non-computed,
// unannotated PropertyAssignments with pure safe leaf or recursively
// pure-literal-object initializers. The second return value reports whether
// any property initializer is itself a nested object literal.
//
// Only use this for VariableDeclaration, non-static PropertyDeclaration, and
// ExportAssignment owners, resolving any explicit or JSDoc `.Type()` annotation
// on the owner directly so `typeof` type queries retain their side effects.
func isPureLiteralObject(node *ast.Node) (ok bool, hasNested bool) {
	node = unwrapNonJSDocObjectLiteral(node)
	if node == nil {
		return false, false
	}
	props := node.AsObjectLiteralExpression().Properties
	if props == nil {
		return true, false
	}
	for _, prop := range props.Nodes {
		if !ast.IsPropertyAssignment(prop) || prop.Type() != nil || ast.IsComputedPropertyName(prop.Name()) {
			return false, false
		}
		init := prop.Initializer()
		if isPureSafeSender(init) {
			continue
		}
		if nestedOK, _ := isPureLiteralObject(init); nestedOK {
			hasNested = true
			continue
		}
		return false, false
	}
	return true, hasNested
}

func markPureLiteralObjects(node *ast.Node, marked *map[*ast.Node]struct{}) {
	node = unwrapNonJSDocObjectLiteral(node)
	if node == nil {
		return
	}
	if *marked == nil {
		*marked = make(map[*ast.Node]struct{})
	}
	(*marked)[node] = struct{}{}
	props := node.AsObjectLiteralExpression().Properties
	if props == nil {
		return
	}
	for _, prop := range props.Nodes {
		if ast.IsPropertyAssignment(prop) {
			markPureLiteralObjects(prop.Initializer(), marked)
		}
	}
}

// markNestedCheckedObjectLiterals records every descendant non-spread
// ObjectLiteralExpression already checked by Checker.checkObjectLiteral(node).
// Because Checker.GetTypeAtLocation does not cache checkObjectLiteral results,
// skipping redundant queries on already-checked non-spread nested object
// literals avoids O(depth^2) re-checking while preserving contextual typing
// and all inner property, spread, and JSDoc diagnostics.
func markNestedCheckedObjectLiterals(node *ast.Node, checked *map[*ast.Node]struct{}) {
	node = unwrapNonJSDocObjectLiteral(node)
	if node == nil {
		return
	}
	props := node.AsObjectLiteralExpression().Properties
	if props == nil {
		return
	}
	for _, prop := range props.Nodes {
		if !ast.IsPropertyAssignment(prop) || prop.Type() != nil {
			continue
		}
		child := unwrapNonJSDocObjectLiteral(prop.Initializer())
		if child == nil {
			continue
		}
		if hasSpreadAssignment(child) {
			markNestedCheckedObjectLiterals(child, checked)
			continue
		}
		if *checked == nil {
			*checked = make(map[*ast.Node]struct{})
		}
		if _, exists := (*checked)[child]; exists {
			continue
		}
		(*checked)[child] = struct{}{}
		markNestedCheckedObjectLiterals(child, checked)
	}
}

// isSideEffectFreeFunction reports whether node is a (possibly parenthesized)
// arrow function or function expression whose signature has no context-sensitive
// parameters, destructuring parameters, or parameter initializers.
//
// Only use this in declaration initializers that cannot provide a contextual
// type (unannotated non-JS VariableDeclaration or non-static
// PropertyDeclaration), where Checker.GetTypeAtLocation(node) cannot trigger
// contextual parameter typing, contextual return-body checking, or
// parameter-initializer checking, and always returns an anonymous function
// type (never `any` or a TypeReference).
func isSideEffectFreeFunction(node *ast.Node) bool {
	if node == nil || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	if node.Kind == ast.KindParenthesizedExpression {
		node = ast.SkipParentheses(node)
		if node == nil || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return false
		}
	}
	if node.Kind != ast.KindArrowFunction && node.Kind != ast.KindFunctionExpression {
		return false
	}
	if ast.HasContextSensitiveParameters(node) {
		return false
	}
	for _, param := range node.Parameters() {
		if !ast.IsIdentifier(param.Name()) || param.Type() == nil || param.Initializer() != nil {
			return false
		}
	}
	return true
}

// enclosingContextSensitiveFunction returns the enclosing function expression,
// arrow function, or object literal method when node is an unannotated
// parameter or binding element. Querying that function runs
// contextuallyCheckFunctionExpressionOrObjectLiteralMethod so parameter and
// binding-element types are assigned via assignBindingElementTypes instead of
// being lazily widened by direct GetTypeAtLocation on a binding identifier.
func enclosingContextSensitiveFunction(node *ast.Node) *ast.Node {
	decl := node
	if ast.IsBindingElement(decl) {
		decl = ast.WalkUpBindingElementsAndPatterns(decl)
	}
	if decl == nil || !ast.IsParameterDeclaration(decl) || decl.Type() != nil {
		return nil
	}
	fn := decl.Parent
	if fn != nil && (ast.IsFunctionExpressionOrArrowFunction(fn) || ast.IsObjectLiteralMethod(fn)) {
		return fn
	}
	return nil
}

func isDestructuringPattern(node *ast.Node) bool {
	return ast.IsArrayBindingPattern(node) ||
		ast.IsObjectBindingPattern(node) ||
		ast.IsArrayLiteralExpression(node) ||
		ast.IsObjectLiteralExpression(node)
}

func markAssignmentPatternLiterals(node *ast.Node, marked *map[*ast.Node]struct{}) {
	if node == nil {
		return
	}
	node = ast.SkipParentheses(node)
	switch {
	case ast.IsObjectLiteralExpression(node):
		if *marked == nil {
			*marked = make(map[*ast.Node]struct{})
		}
		(*marked)[node] = struct{}{}
		for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
			switch {
			case ast.IsPropertyAssignment(property):
				markAssignmentPatternLiterals(property.Initializer(), marked)
			case ast.IsSpreadAssignment(property):
				markAssignmentPatternLiterals(property.Expression(), marked)
			}
		}
	case ast.IsArrayLiteralExpression(node):
		if *marked == nil {
			*marked = make(map[*ast.Node]struct{})
		}
		(*marked)[node] = struct{}{}
		for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
			if ast.IsSpreadElement(element) {
				markAssignmentPatternLiterals(element.Expression(), marked)
			} else {
				markAssignmentPatternLiterals(element, marked)
			}
		}
	case ast.IsBinaryExpression(node):
		binary := node.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindEqualsToken {
			markAssignmentPatternLiterals(binary.Left, marked)
		}
	}
}

type comparisonType uint8

const (
	/** Do no assignment comparison */
	comparisonTypeNone comparisonType = iota
	/** Use the receiver's type for comparison */
	comparisonTypeBasic
	/** Use the sender's contextual type for comparison */
	comparisonTypeContextual
)

// assignmentTypeResolver compensates for a typescript-go inference difference
// that is observable only with strictNullChecks disabled. TypeScript derives a
// non-any result from the right-hand side of `any && value`, whereas
// typescript-go currently propagates `any` through the whole expression. Keep
// the fallback deliberately syntax-bound so annotated `any` values still
// produce the same diagnostics as the upstream rule.
type assignmentTypeResolver struct {
	typeChecker *checker.Checker
	enabled     bool
	state       *assignmentTypeResolverState
}

type assignmentTypeResolverState struct {
	recoveredTypes      map[*ast.Node]*checker.Type
	recovering          map[*ast.Node]bool
	functionReturnTypes map[*ast.Node]*checker.Type
	recoveringFunctions map[*ast.Node]bool
}

func newAssignmentTypeResolver(typeChecker *checker.Checker, enabled bool) assignmentTypeResolver {
	resolver := assignmentTypeResolver{
		typeChecker: typeChecker,
		enabled:     enabled,
	}
	if enabled {
		resolver.state = &assignmentTypeResolverState{}
	}
	return resolver
}

func (r assignmentTypeResolver) typeAtLocation(node *ast.Node) *checker.Type {
	rawType := r.typeChecker.GetTypeAtLocation(node)
	if !r.enabled || !utils.IsTypeAnyType(rawType) {
		return rawType
	}
	return r.recoverType(node, rawType, nil)
}

func (r assignmentTypeResolver) recoverTypeAtLocation(node *ast.Node, substitutions map[*ast.Node]*checker.Type) *checker.Type {
	return r.recoverType(node, r.typeChecker.GetTypeAtLocation(node), substitutions)
}

func (r assignmentTypeResolver) recoverType(node *ast.Node, rawType *checker.Type, substitutions map[*ast.Node]*checker.Type) (result *checker.Type) {
	node = ast.SkipParentheses(node)
	if substitutedType, ok := r.substitutedIdentifierType(node, substitutions); ok {
		return substitutedType
	}
	if !utils.IsTypeAnyType(rawType) {
		return rawType
	}
	cacheable := substitutions == nil
	if cacheable && r.state.recoveredTypes != nil {
		if recoveredType, ok := r.state.recoveredTypes[node]; ok {
			return recoveredType
		}
	}

	var identifierInitializer *ast.Node
	var identifierInitializerType *checker.Type
	switch {
	case ast.IsBinaryExpression(node):
		if node.AsBinaryExpression().OperatorToken.Kind != ast.KindAmpersandAmpersandToken {
			return rawType
		}
	case ast.IsIdentifier(node):
		symbol := r.typeChecker.GetSymbolAtLocation(node)
		if symbol == nil || len(symbol.Declarations) != 1 {
			return rawType
		}
		declaration := symbol.Declarations[0]
		if !ast.IsVariableDeclaration(declaration) || declaration.Type() != nil {
			return rawType
		}
		identifierInitializer = declaration.Initializer()
		if identifierInitializer == nil {
			return rawType
		}
		// Only follow an initializer that itself exhibits the inference gap this
		// resolver handles. A mutable variable can be initialized with a safe
		// value and later widen to any; recovering the stale initializer in that
		// case would hide a real unsafe assignment.
		identifierInitializerType = r.typeChecker.GetTypeAtLocation(identifierInitializer)
		if !utils.IsTypeAnyType(identifierInitializerType) {
			return rawType
		}
	case ast.IsPropertyAccessExpression(node), ast.IsConditionalExpression(node), ast.IsCallExpression(node):
		// These forms can expose a non-any type through their children.
	default:
		return rawType
	}

	if r.state.recovering != nil && r.state.recovering[node] {
		return rawType
	}
	if r.state.recovering == nil {
		r.state.recovering = make(map[*ast.Node]bool)
	}
	r.state.recovering[node] = true
	defer delete(r.state.recovering, node)

	result = rawType
	if cacheable {
		if r.state.recoveredTypes == nil {
			r.state.recoveredTypes = make(map[*ast.Node]*checker.Type)
		}
		defer func() {
			r.state.recoveredTypes[node] = result
		}()
	}

	switch {
	case ast.IsBinaryExpression(node):
		binary := node.AsBinaryExpression()
		rightType := r.recoverTypeAtLocation(binary.Right, substitutions)
		if !utils.IsTypeAnyType(rightType) {
			return rightType
		}
	case ast.IsIdentifier(node):
		initializerType := r.recoverType(identifierInitializer, identifierInitializerType, substitutions)
		if !utils.IsTypeAnyType(initializerType) {
			return initializerType
		}
	case ast.IsPropertyAccessExpression(node):
		objectType := r.recoverTypeAtLocation(node.Expression(), substitutions)
		if utils.IsTypeAnyType(objectType) {
			break
		}
		propertyName, ok := checker.Checker_getAccessedPropertyName(r.typeChecker, node)
		if !ok {
			break
		}
		property := checker.Checker_getPropertyOfType(r.typeChecker, objectType, propertyName)
		if property == nil {
			break
		}
		propertyType := r.typeChecker.GetTypeOfSymbolAtLocation(property, node)
		if !utils.IsTypeAnyType(propertyType) {
			return propertyType
		}
	case ast.IsConditionalExpression(node):
		conditional := node.AsConditionalExpression()
		return r.mergeRecoveredTypes(rawType, []*checker.Type{
			r.recoverTypeAtLocation(conditional.WhenTrue, substitutions),
			r.recoverTypeAtLocation(conditional.WhenFalse, substitutions),
		})
	case ast.IsCallExpression(node):
		if returnType := r.recoverFunctionReturnType(node, rawType, substitutions); !utils.IsTypeAnyType(returnType) {
			return returnType
		}
	}

	return rawType
}

func (r assignmentTypeResolver) substitutedIdentifierType(node *ast.Node, substitutions map[*ast.Node]*checker.Type) (*checker.Type, bool) {
	if substitutions == nil || !ast.IsIdentifier(node) {
		return nil, false
	}
	symbol := r.typeChecker.GetSymbolAtLocation(node)
	if symbol == nil {
		return nil, false
	}
	for _, declaration := range symbol.Declarations {
		if substitutedType, ok := substitutions[declaration]; ok {
			return substitutedType, true
		}
	}
	return nil, false
}

func (r assignmentTypeResolver) recoverFunctionReturnType(callNode *ast.Node, rawType *checker.Type, substitutions map[*ast.Node]*checker.Type) (result *checker.Type) {
	callee := callNode.Expression()
	callee = ast.SkipParentheses(callee)
	var functionNode *ast.Node
	if ast.IsArrowFunction(callee) || ast.IsFunctionExpression(callee) {
		functionNode = callee
	} else if ast.IsIdentifier(callee) {
		symbol := r.typeChecker.GetSymbolAtLocation(callee)
		if symbol == nil || len(symbol.Declarations) != 1 {
			return rawType
		}
		declaration := symbol.Declarations[0]
		if ast.IsFunctionDeclaration(declaration) {
			functionNode = declaration
		} else if ast.IsVariableDeclaration(declaration) {
			initializer := declaration.Initializer()
			if initializer != nil {
				initializer = ast.SkipParentheses(initializer)
				if ast.IsArrowFunction(initializer) || ast.IsFunctionExpression(initializer) {
					functionNode = initializer
				}
			}
		}
	}
	if functionNode == nil || functionNode.Type() != nil {
		return rawType
	}
	if r.state.recoveringFunctions != nil && r.state.recoveringFunctions[functionNode] {
		return rawType
	}

	callSubstitutions := substitutions
	if functionNode.TypeParameters() != nil {
		callSubstitutions = make(map[*ast.Node]*checker.Type, len(substitutions)+len(functionNode.Parameters()))
		for declaration, substitutedType := range substitutions {
			callSubstitutions[declaration] = substitutedType
		}
		resolvedSignature := checker.Checker_getResolvedSignature(r.typeChecker, callNode, nil, checker.CheckModeNormal)
		if resolvedSignature != nil {
			instantiatedParameters := checker.Signature_parameters(resolvedSignature)
			parameterIndex := 0
			for _, parameter := range functionNode.Parameters() {
				parameterName := parameter.Name()
				if ast.IsIdentifier(parameterName) && parameterName.Text() == "this" {
					continue
				}
				if parameterIndex >= len(instantiatedParameters) {
					break
				}
				parameterType := r.typeChecker.GetTypeAtLocation(parameterName)
				if r.typeContainsTypeParameter(parameterType, 0) {
					callSubstitutions[parameter] = r.typeChecker.GetTypeOfSymbolAtLocation(instantiatedParameters[parameterIndex], callNode)
				}
				parameterIndex++
			}
		}
	}

	cacheable := callSubstitutions == nil
	if cacheable && r.state.functionReturnTypes != nil {
		if returnType, ok := r.state.functionReturnTypes[functionNode]; ok {
			return returnType
		}
	}
	if r.state.recoveringFunctions == nil {
		r.state.recoveringFunctions = make(map[*ast.Node]bool)
	}
	r.state.recoveringFunctions[functionNode] = true
	defer delete(r.state.recoveringFunctions, functionNode)
	result = rawType
	if cacheable {
		if r.state.functionReturnTypes == nil {
			r.state.functionReturnTypes = make(map[*ast.Node]*checker.Type)
		}
		defer func() {
			r.state.functionReturnTypes[functionNode] = result
		}()
	}

	body := functionNode.Body()
	if body == nil {
		return rawType
	}
	if !ast.IsBlock(body) {
		returnType := r.recoverTypeAtLocation(body, callSubstitutions)
		if r.typeContainsTypeParameter(returnType, 0) {
			return rawType
		}
		return returnType
	}

	var returnTypes []*checker.Type
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node != body && ast.IsFunctionLike(node) {
			return false
		}
		if ast.IsReturnStatement(node) {
			expression := node.AsReturnStatement().Expression
			if expression != nil {
				returnTypes = append(returnTypes, r.recoverTypeAtLocation(expression, callSubstitutions))
			}
			return false
		}
		return node.ForEachChild(visit)
	}
	body.ForEachChild(visit)
	if len(returnTypes) == 0 {
		return rawType
	}
	return r.mergeRecoveredTypes(rawType, returnTypes)
}

func (r assignmentTypeResolver) mergeRecoveredTypes(rawType *checker.Type, types []*checker.Type) *checker.Type {
	var representative *checker.Type
	for _, currentType := range types {
		if utils.IsTypeAnyType(currentType) || r.typeContainsTypeParameter(currentType, 0) {
			return rawType
		}
		if utils.IsTypeFlagSet(currentType, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			continue
		}
		if representative == nil {
			representative = currentType
			continue
		}
		if _, _, unsafe := utils.IsUnsafeAssignment(currentType, representative, r.typeChecker, nil); unsafe {
			representative = currentType
		}
	}
	if representative == nil {
		return rawType
	}
	return representative
}

func (r assignmentTypeResolver) typeContainsTypeParameter(t *checker.Type, depth int) bool {
	if t == nil {
		return false
	}
	// Type arguments and union/intersection constituents are normally shallow.
	// Treat a pathological recursive type as unresolved instead of risking an
	// unsafe recovery or spending unbounded time walking it.
	if depth >= 32 {
		return true
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsTypeParameter) {
		return true
	}
	for _, part := range utils.UnionTypeParts(t) {
		if part != t && r.typeContainsTypeParameter(part, depth+1) {
			return true
		}
	}
	for _, part := range utils.IntersectionTypeParts(t) {
		if part != t && r.typeContainsTypeParameter(part, depth+1) {
			return true
		}
	}
	if checker.IsNonDeferredTypeReference(t) {
		for _, typeArgument := range checker.Checker_getTypeArguments(r.typeChecker, t) {
			if r.typeContainsTypeParameter(typeArgument, depth+1) {
				return true
			}
		}
	}
	return false
}

// objectLiteralAnyValuesAreRecoverable identifies object literals whose only
// unsafe property values are direct expressions covered by recoverType. This
// lets the generic-aware assignment comparison avoid reporting the stale any
// embedded in the checker's object type without hiding an explicit any value.
func (r assignmentTypeResolver) objectLiteralAnyValuesAreRecoverable(node *ast.Node) bool {
	if !r.enabled {
		return false
	}
	node = ast.SkipParentheses(node)
	if !ast.IsObjectLiteralExpression(node) {
		return false
	}

	foundAny := false
	for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
		var value *ast.Node
		switch {
		case ast.IsPropertyAssignment(property):
			value = property.Initializer()
		case ast.IsShorthandPropertyAssignment(property):
			value = property.Name()
		case ast.IsSpreadAssignment(property):
			value = property.Expression()
		default:
			continue
		}
		valueType := r.typeChecker.GetTypeAtLocation(value)
		if !utils.IsTypeAnyType(valueType) {
			continue
		}
		foundAny = true
		if utils.IsTypeAnyType(r.recoverType(value, valueType, nil)) {
			return false
		}
	}
	return foundAny
}

var NoUnsafeAssignmentRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-assignment",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compilerOptions := ctx.Program().Options()
		isNoImplicitThis := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.NoImplicitThis,
		)
		typeResolver := newAssignmentTypeResolver(
			ctx.TypeChecker,
			!utils.IsStrictCompilerOptionEnabled(
				compilerOptions,
				compilerOptions.StrictNullChecks,
			),
		)
		var checkArrayDestructure func(
			receiverNode *ast.Node,
			senderType *checker.Type,
			senderNode *ast.Node,
		) bool
		var checkObjectDestructure func(
			receiverNode *ast.Node,
			senderType *checker.Type,
			senderNode *ast.Node,
		) bool

		// returns true if the assignment reported
		checkObjectDestructure = func(
			receiverNode *ast.Node,
			senderType *checker.Type,
			senderNode *ast.Node,
		) bool {
			checkObjectProperty := func(propertyKey *ast.Node, propertyValue *ast.Node, defaultValue *ast.Node) bool {
				var key string
				if !ast.IsComputedPropertyName(propertyKey) {
					key = propertyKey.Text()
				} else if ast.IsLiteralExpression(propertyKey.Expression()) {
					key = propertyKey.Expression().Text()
				} else {
					// can't figure out the name, so skip it
					return false
				}

				property := checker.Checker_getPropertyOfType(ctx.TypeChecker, senderType, key)
				if property == nil {
					return false
				}
				senderType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(property, senderNode)

				// check for the any type first so we can handle {x: {y: z}} = {x: any}
				if utils.IsTypeAnyType(senderType) {
					ctx.ReportRange(
						destructureReportRange(ctx.SourceFile, propertyValue, defaultValue),
						buildUnsafeObjectPatternMessage(senderType),
					)
					return true
				}
				// ESTree represents a binding with a default as one AssignmentPattern.
				// Do not descend into the pattern on its left when the property itself
				// is not any.
				if defaultValue != nil {
					return false
				}
				if ast.IsArrayBindingPattern(propertyValue) || ast.IsArrayLiteralExpression(propertyValue) {
					return checkArrayDestructure(
						propertyValue,
						senderType,
						senderNode,
					)
				} else if ast.IsObjectBindingPattern(propertyValue) || ast.IsObjectLiteralExpression(propertyValue) {
					return checkObjectDestructure(
						propertyValue,
						senderType,
						senderNode,
					)
				}
				return false
			}

			didReport := false
			if ast.IsObjectLiteralExpression(receiverNode) {
				for _, receiverProperty := range receiverNode.AsObjectLiteralExpression().Properties.Nodes {
					if ast.IsSpreadAssignment(receiverProperty) {
						// don't bother checking rest
						continue
					}

					if (ast.IsPropertyAssignment(receiverProperty) && checkObjectProperty(receiverProperty.Name(), receiverProperty.Initializer(), nil)) || (ast.IsShorthandPropertyAssignment(receiverProperty) && checkObjectProperty(receiverProperty.Name(), receiverProperty.Name(), receiverProperty.AsShorthandPropertyAssignment().ObjectAssignmentInitializer)) {
						didReport = true
					}
				}
			} else if ast.IsObjectBindingPattern(receiverNode) {
				for _, receiverProperty := range receiverNode.AsBindingPattern().Elements.Nodes {
					property := receiverProperty.AsBindingElement()
					if property.DotDotDotToken != nil {
						// don't bother checking rest
						continue
					}

					propertyKey := property.PropertyName
					if propertyKey == nil {
						propertyKey = property.Name()
					}

					if checkObjectProperty(propertyKey, property.Name(), property.Initializer) {
						didReport = true
					}
				}
			}

			return didReport
		}

		// returns true if the assignment reported
		checkObjectDestructureHelper := func(
			receiverNode *ast.Node,
			senderType *checker.Type,
			senderNode *ast.Node,
		) bool {
			if !ast.IsObjectBindingPattern(receiverNode) && !ast.IsObjectLiteralExpression(receiverNode) {
				return false
			}

			return checkObjectDestructure(receiverNode, senderType, senderNode)
		}

		// returns true if the assignment reported
		checkArrayDestructure = func(
			receiverNode *ast.Node,
			senderType *checker.Type,
			senderNode *ast.Node,
		) bool {
			// any array
			// const [x] = ([] as any[]);
			if utils.IsTypeAnyArrayType(senderType, ctx.TypeChecker) {
				ctx.ReportNode(receiverNode, buildUnsafeArrayPatternMessage(senderType))
				return false
			}

			if !checker.IsTupleType(senderType) {
				return true
			}

			tupleElements := checker.Checker_getTypeArguments(ctx.TypeChecker, senderType)

			checkArrayElement := func(receiverElement *ast.Node, defaultValue *ast.Node, receiverIndex int) bool {
				if receiverElement == nil {
					return false
				}
				if receiverIndex >= len(tupleElements) {
					return false
				}
				senderType := tupleElements[receiverIndex]

				// check for the any type first so we can handle [[[x]]] = [any]
				if utils.IsTypeAnyType(senderType) {
					ctx.ReportRange(
						destructureReportRange(ctx.SourceFile, receiverElement, defaultValue),
						buildUnsafeArrayPatternFromTupleMessage(senderType),
					)
					return true
				}
				if defaultValue != nil {
					return false
				}
				if ast.IsArrayBindingPattern(receiverElement) || ast.IsArrayLiteralExpression(receiverElement) {
					return checkArrayDestructure(
						receiverElement,
						senderType,
						senderNode,
					)
				} else if ast.IsObjectBindingPattern(receiverElement) || ast.IsObjectLiteralExpression(receiverElement) {
					return checkObjectDestructure(
						receiverElement,
						senderType,
						senderNode,
					)
				}

				return false
			}

			// tuple with any
			// const [x] = [1 as any];
			didReport := false
			if ast.IsArrayLiteralExpression(receiverNode) {
				for receiverIndex, receiverElement := range receiverNode.AsArrayLiteralExpression().Elements.Nodes {
					if ast.IsSpreadElement(receiverElement) {
						// don't handle rests as they're not a 1:1 assignment
						continue
					}

					if checkArrayElement(receiverElement, nil, receiverIndex) {
						didReport = true
					}
				}
			} else if ast.IsArrayBindingPattern(receiverNode) {
				for receiverIndex, receiverElement := range receiverNode.AsBindingPattern().Elements.Nodes {
					elem := receiverElement.AsBindingElement()
					if elem.DotDotDotToken != nil {
						// don't handle rests as they're not a 1:1 assignment
						continue
					}

					if checkArrayElement(receiverElement.Name(), elem.Initializer, receiverIndex) {
						// TODO(port): in original rule didReport was reassigned every time. isn't it a bug?
						didReport = true
					}
				}
			}

			return didReport
		}

		// returns true if the assignment reported
		checkArrayDestructureHelper := func(
			receiverNode *ast.Node,
			senderType *checker.Type,
			senderNode *ast.Node,
		) bool {
			if !ast.IsArrayBindingPattern(receiverNode) && !ast.IsArrayLiteralExpression(receiverNode) {
				return false
			}

			return checkArrayDestructure(receiverNode, senderType, senderNode)
		}

		// returns true if the assignment reported
		checkAssignment := func(
			receiverNode *ast.Node,
			senderNode *ast.Node,
			reportingNode *ast.Node,
			compType comparisonType,
			senderType *checker.Type,
		) bool {
			if utils.IsTypeAnyType(senderType) {
				// handle cases when we assign any ==> unknown.
				var receiverType *checker.Type
				if compType == comparisonTypeContextual {
					receiverType = utils.GetContextualType(ctx.TypeChecker, receiverNode)
				}
				if receiverType == nil {
					receiverType = ctx.TypeChecker.GetTypeAtLocation(receiverNode)
				}
				if utils.IsTypeUnknownType(receiverType) {
					return false
				}

				if !isNoImplicitThis {
					// `var foo = this`
					thisExpression := utils.GetThisExpression(senderNode)
					if thisExpression != nil && utils.IsTypeAnyType(utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, thisExpression)) {
						ctx.ReportNode(reportingNode, buildAnyAssignmentThisMessage(senderType))
						return true
					}
				}

				ctx.ReportNode(reportingNode, buildAnyAssignmentMessage(senderType))
				return true
			}

			if compType == comparisonTypeNone {
				return false
			}
			// Beyond direct any (handled above), IsUnsafeAssignment can only
			// report through matching generic type-reference arguments. Avoid
			// resolving the receiver for the much more common scalar path.
			if !utils.IsTypeReference(senderType) {
				return false
			}
			var receiverType *checker.Type
			if compType == comparisonTypeContextual {
				receiverType = utils.GetContextualType(ctx.TypeChecker, receiverNode)
			}
			if receiverType == nil {
				receiverType = ctx.TypeChecker.GetTypeAtLocation(receiverNode)
			}
			if senderType == receiverType ||
				!utils.IsTypeReference(receiverType) ||
				senderType.Target() != receiverType.Target() {
				return false
			}

			receiver, sender, unsafe := utils.IsUnsafeAssignment(
				senderType,
				receiverType,
				ctx.TypeChecker,
				senderNode,
			)
			if !unsafe {
				return false
			}
			if typeResolver.objectLiteralAnyValuesAreRecoverable(senderNode) {
				return false
			}

			ctx.ReportNode(reportingNode, buildUnsafeAssignmentMessage(ctx.TypeChecker, sender, receiver))
			return true
		}

		getComparisonType := func(
			nodeWithTypeAnnotation *ast.Node,
		) comparisonType {
			if nodeWithTypeAnnotation.Type() != nil {
				// if there's a type annotation, we can do a comparison
				return comparisonTypeBasic
			}
			// no type annotation means the variable's type will just be inferred, thus equal
			return comparisonTypeNone
		}

		// The traversal normally keeps destructuring targets out of expression
		// listeners. An AssignmentPattern inside an assignment target is the one
		// exception: its left subtree is visited as ordinary syntax. Mark only
		// those rare literal-pattern nodes up front so the hot object/array
		// expression listeners avoid walking parent chains for every literal.
		var assignmentPatternLiterals map[*ast.Node]struct{}
		var skippedPureObjectLiterals map[*ast.Node]struct{}
		var checkedObjectLiterals map[*ast.Node]struct{}
		var checkedMethodContainers map[*ast.Node]struct{}

		querySenderType := func(expr *ast.Node) *checker.Type {
			senderType := typeResolver.typeAtLocation(expr)
			if expr != nil {
				markNestedCheckedObjectLiterals(expr, &checkedObjectLiterals)
			}
			return senderType
		}

		checkAssignmentFull := func(id *ast.Node, init *ast.Node, node *ast.Node) {
			if id == nil || init == nil {
				return
			}
			isDestructuring := isDestructuringPattern(id)
			if !isDestructuring && isPureSafeSender(init) {
				return
			}
			senderType := querySenderType(init)
			didReport := checkAssignment(
				id,
				init,
				node,
				// the variable already has some form of a type to compare against
				comparisonTypeBasic,
				senderType,
			)

			if !didReport && isDestructuring {
				didReport = checkArrayDestructureHelper(id, senderType, init)
			}
			if !didReport && isDestructuring {
				checkObjectDestructureHelper(id, senderType, init)
			}
		}

		checkDefaultAssignment := func(node *ast.Node) {
			id := node.Name()
			init := node.Initializer()
			if id == nil || init == nil {
				return
			}
			// Querying the enclosing context-sensitive function (or its owning
			// object literal for methods, since GetTypeAtLocation on a
			// MethodDeclaration bypasses checkObjectLiteralMethod) triggers
			// assignParameterType / assignBindingElementTypes so fresh default
			// literals are not prematurely widened before the body runs.
			if fn := enclosingContextSensitiveFunction(node); fn != nil {
				if ast.IsObjectLiteralMethod(fn) {
					container := fn.Parent
					_, alreadyChecked := checkedObjectLiterals[container]
					if !alreadyChecked {
						_, alreadyChecked = checkedMethodContainers[container]
					}
					if !alreadyChecked {
						querySenderType(container)
						if checkedMethodContainers == nil {
							checkedMethodContainers = make(map[*ast.Node]struct{})
						}
						checkedMethodContainers[container] = struct{}{}
					}
				} else {
					ctx.TypeChecker.GetTypeAtLocation(fn)
				}
			}
			checkAssignmentFull(id, init, node)
		}

		trySkipPureLiteralObject := func(obj *ast.Node, typeOwner *ast.Node) bool {
			ok, hasNested := isPureLiteralObject(obj)
			if !ok {
				return false
			}
			// Preserve side effects from resolving the owner's type annotation
			// (e.g. `ReturnType<typeof fn>` or JSDoc `@type`, which tsgo
			// reparses onto `.Type()`) without walking every pure literal
			// property in `checkObjectLiteral`.
			if typeNode := typeOwner.Type(); typeNode != nil {
				checker.Checker_getTypeFromTypeNode(ctx.TypeChecker, typeNode)
			}
			if hasNested {
				markPureLiteralObjects(obj, &skippedPureObjectLiterals)
			}
			return true
		}

		canSkipDeclarationInitializer := func(init *ast.Node, decl *ast.Node) bool {
			if isPureSafeSender(init) {
				return true
			}
			if decl.Kind == ast.KindPropertyDeclaration && ast.IsStatic(decl) {
				return false
			}
			if decl.Type() == nil && !ast.IsInJSFile(init) && isSideEffectFreeFunction(init) {
				return true
			}
			return trySkipPureLiteralObject(init, decl)
		}

		return rule.RuleListeners{
			// ESTree PropertyDefinition, AccessorProperty
			ast.KindPropertyDeclaration: func(node *ast.Node) {
				initializer := node.Initializer()
				if initializer == nil || canSkipDeclarationInitializer(initializer, node) {
					return
				}
				checkAssignment(
					node.Name(),
					initializer,
					node,
					getComparisonType(node),
					querySenderType(initializer),
				)
			},

			// ESTree AssignmentExpression, AssignmentPattern
			ast.KindBinaryExpression: func(node *ast.Node) {
				if !ast.IsAssignmentExpression(node, true) {
					return
				}

				expr := node.AsBinaryExpression()
				if utils.IsDefaultValueInDestructuringAssignment(node) {
					markAssignmentPatternLiterals(expr.Left, &assignmentPatternLiterals)
				}
				checkAssignmentFull(expr.Left, expr.Right, node)
			},

			// ESTree AssignmentPattern
			ast.KindBindingElement: func(node *ast.Node) {
				checkDefaultAssignment(node)
			},
			// ESTree AssignmentPattern
			ast.KindParameter: func(node *ast.Node) {
				checkDefaultAssignment(node)
			},
			// ESTree AssignmentPattern
			ast.KindShorthandPropertyAssignment: func(node *ast.Node) {
				assignment := node.AsShorthandPropertyAssignment()
				checkAssignmentFull(assignment.Name(), assignment.ObjectAssignmentInitializer, node)
			},

			ast.KindVariableDeclaration: func(node *ast.Node) {
				init := node.Initializer()
				if init == nil {
					return
				}

				id := node.Name()
				isDestructuring := isDestructuringPattern(id)
				if !isDestructuring && canSkipDeclarationInitializer(init, node) {
					return
				}
				senderType := querySenderType(init)
				didReport := checkAssignment(
					id,
					init,
					node,
					getComparisonType(node),
					senderType,
				)

				if !didReport && isDestructuring {
					didReport = checkArrayDestructureHelper(id, senderType, init)
				}
				if !didReport && isDestructuring {
					checkObjectDestructureHelper(id, senderType, init)
				}
			},

			// object pattern props are checked via assignments
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(node *ast.Node) {
				if assignmentPatternLiterals != nil {
					if _, marked := assignmentPatternLiterals[node]; marked {
						return
					}
				}
				if skippedPureObjectLiterals != nil {
					if _, marked := skippedPureObjectLiterals[node]; marked {
						return
					}
				}
				parent := node.Parent
				for parent != nil && (parent.Kind == ast.KindParenthesizedExpression || ast.IsConstAssertion(parent)) {
					parent = parent.Parent
				}
				if parent != nil && parent.Kind == ast.KindExportAssignment {
					if trySkipPureLiteralObject(node, parent) {
						return
					}
					if parent.Type() != nil {
						querySenderType(node)
					}
				}
				for _, node := range node.AsObjectLiteralExpression().Properties.Nodes {
					var init *ast.Node
					if ast.IsPropertyAssignment(node) {
						init = node.Initializer()
					} else if ast.IsShorthandPropertyAssignment(node) {
						assignment := node.AsShorthandPropertyAssignment()
						if assignment.ObjectAssignmentInitializer != nil {
							// Assignment patterns are handled by the shorthand listener.
							continue
						}
						init = assignment.Name()
					} else if node.Kind == ast.KindGetAccessor || node.Kind == ast.KindSetAccessor || node.Kind == ast.KindMethodDeclaration {
						// ESTree represents object accessors and methods as Property nodes
						// whose value is the function expression itself.
						init = node
					} else {
						continue
					}

					if init == nil || (node.Type() == nil && isPureSafeSender(init)) {
						continue
					}
					if checkedObjectLiterals != nil {
						if obj := unwrapNonJSDocObjectLiteral(init); obj != nil {
							if _, checked := checkedObjectLiterals[obj]; checked {
								continue
							}
						}
					}
					init = ast.SkipParentheses(init)

					checkAssignment(
						node.Name(),
						init,
						node,
						comparisonTypeContextual,
						querySenderType(init),
					)
				}
			},

			rule.ListenerOnNotAllowPattern(ast.KindArrayLiteralExpression): func(node *ast.Node) {
				if assignmentPatternLiterals != nil {
					if _, marked := assignmentPatternLiterals[node]; marked {
						return
					}
				}
				for _, node := range node.AsArrayLiteralExpression().Elements.Nodes {
					if !ast.IsSpreadElement(node) {
						continue
					}

					expr := node.Expression()
					if isPureSafeSender(expr) {
						continue
					}
					restType := querySenderType(expr)
					if utils.IsTypeAnyType(restType) || utils.IsTypeAnyArrayType(restType, ctx.TypeChecker) {
						ctx.ReportNode(node, buildUnsafeArraySpreadMessage(restType))
					}
				}
			},

			ast.KindJsxAttribute: func(node *ast.Node) {
				init := node.Initializer()
				if init == nil || init.Kind != ast.KindJsxExpression {
					return
				}

				expr := init.AsJsxExpression().Expression
				if expr == nil || isPureSafeSender(expr) {
					return
				}

				checkAssignment(
					node.Name(),
					expr,
					expr,
					comparisonTypeContextual,
					querySenderType(expr),
				)
			},
		}
	},
})
