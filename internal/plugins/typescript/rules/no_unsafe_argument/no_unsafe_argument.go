package no_unsafe_argument

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func describeType(typeChecker *checker.Checker, t *checker.Type) string {
	if utils.IsIntrinsicErrorType(t) {
		return "error typed"
	}

	return "`" + typeChecker.TypeToString(t) + "`"
}

func describeTypeForSpread(typeChecker *checker.Checker, t *checker.Type) string {
	if checker.Checker_isArrayType(typeChecker, t) && utils.IsIntrinsicErrorType(checker.Checker_getTypeArguments(typeChecker, t)[0]) {
		return "error"
	}

	return describeType(typeChecker, t)
}

func describeTypeForTuple(typeChecker *checker.Checker, t *checker.Type) string {
	if utils.IsIntrinsicErrorType(t) {
		return "error typed"
	}

	return "of type `" + typeChecker.TypeToString(t) + "`"
}

func buildUnsafeArgumentMessage(typeChecker *checker.Checker, sender *checker.Type, receiver *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeArgument",
		Description: "Unsafe argument of type " + describeType(typeChecker, sender) + " assigned to a parameter of type " + describeType(typeChecker, receiver) + ".",
	}
}
func buildUnsafeArraySpreadMessage(typeChecker *checker.Checker, sender *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeArraySpread",
		Description: "Unsafe spread of an " + describeTypeForSpread(typeChecker, sender) + " array type.",
	}
}
func buildUnsafeSpreadMessage(typeChecker *checker.Checker, sender *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeSpread",
		Description: "Unsafe spread of an " + describeType(typeChecker, sender) + " type.",
	}
}
func buildUnsafeTupleSpreadMessage(typeChecker *checker.Checker, sender *checker.Type, receiver *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeTupleSpread",
		Description: "Unsafe spread of a tuple type. The argument is " + describeTypeForTuple(typeChecker, sender) + " and is assigned to a parameter of type " + describeType(typeChecker, receiver) + ".",
	}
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

// isContextSensitiveFunction reports whether a function-like node may receive
// contextual typing side effects (parameter/binding-element assignment,
// contextual `this`, generator yield typing, or context-sensitive/call-like
// return expressions) when checked inside an enclosing call or assertion.
// When allowSymbols is false, any parameter/return/type-parameter annotation or
// symbol reference is also rejected so Tier-1 skipping stays strictly symbol-free.
func isContextSensitiveFunction(node *ast.Node, depth int, allowSymbols bool) bool {
	if node == nil || depth > maxSafeExprDepth || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return true
	}
	if ast.IsInJSFile(node) && node.FunctionLikeData().FullSignature != nil {
		return true
	}
	if ast.HasContextSensitiveParameters(node) {
		return true
	}
	if !allowSymbols && (len(node.Parameters()) > 0 || node.Type() != nil || len(node.TypeParameters()) > 0) {
		return true
	}
	for _, param := range node.Parameters() {
		if !ast.IsIdentifier(param.Name()) || param.Type() == nil || param.Initializer() != nil {
			return true
		}
	}
	if ast.GetFunctionFlags(node)&ast.FunctionFlagsGenerator != 0 {
		return true
	}
	// Checker.contextuallyCheckFunctionExpressionOrObjectLiteralMethod calls
	// getReturnTypeFromBody whenever the function has no return type annotation,
	// even if it has type parameters. For block bodies, checkAndAggregateReturnExpressionTypes
	// evaluates every non-empty return expression, which can resolve block-local
	// symbols (e.g. `const h = (...) satisfies Handler; return h;`), so only
	// void-returning or literal-returning blocks stay on the pure fast path.
	if node.Type() == nil {
		body := node.Body()
		if body != nil {
			if !ast.IsBlock(body) {
				return !hasPureNonContextSensitiveTree(body, depth+1, allowSymbols)
			}
			if ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
				expr := stmt.Expression()
				return expr != nil && !utils.IsGuaranteedSafeLiteral(skipParensAndConstAssertions(expr))
			}) {
				return true
			}
		}
	}
	return false
}

const maxSafeExprDepth = 16

// hasPureNonContextSensitiveTree reports whether node contains no unvisited
// calls, context-sensitive functions, object-literal methods/accessors,
// assignments, classes, or JSX whose contextual typing or lazy-checking side
// effects could be observed if the enclosing expression is skipped or checked
// before its signature. When allowSymbols is false (Tier 1), any value or type
// symbol reference is also rejected so skipping GetTypeAtLocation(node) cannot
// defer checking a referenced variable's initializer.
func hasPureNonContextSensitiveTree(node *ast.Node, depth int, allowSymbols bool) bool {
	if node == nil || depth > maxSafeExprDepth {
		return false
	}
	if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	if utils.IsGuaranteedSafeLiteral(node) {
		return true
	}
	switch node.Kind {
	case ast.KindRegularExpressionLiteral:
		return true
	case ast.KindIdentifier,
		ast.KindThisKeyword,
		ast.KindSuperKeyword:
		return allowSymbols
	case ast.KindParenthesizedExpression,
		ast.KindNonNullExpression,
		ast.KindVoidExpression,
		ast.KindTypeOfExpression,
		ast.KindDeleteExpression,
		ast.KindAwaitExpression:
		return hasPureNonContextSensitiveTree(node.Expression(), depth+1, allowSymbols)
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if !allowSymbols && !ast.IsConstAssertion(node) {
			return false
		}
		return hasPureNonContextSensitiveTree(node.Expression(), depth+1, allowSymbols)
	case ast.KindPropertyAccessExpression,
		ast.KindExpressionWithTypeArguments,
		ast.KindSatisfiesExpression:
		if !allowSymbols {
			return false
		}
		return hasPureNonContextSensitiveTree(node.Expression(), depth+1, true)
	case ast.KindPrefixUnaryExpression:
		return hasPureNonContextSensitiveTree(node.AsPrefixUnaryExpression().Operand, depth+1, allowSymbols)
	case ast.KindPostfixUnaryExpression:
		return hasPureNonContextSensitiveTree(node.AsPostfixUnaryExpression().Operand, depth+1, allowSymbols)
	case ast.KindElementAccessExpression:
		if !allowSymbols {
			return false
		}
		elem := node.AsElementAccessExpression()
		return hasPureNonContextSensitiveTree(elem.Expression, depth+1, true) &&
			hasPureNonContextSensitiveTree(elem.ArgumentExpression, depth+1, true)
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			return false
		}
		return hasPureNonContextSensitiveTree(binary.Left, depth+1, allowSymbols) &&
			hasPureNonContextSensitiveTree(binary.Right, depth+1, allowSymbols)
	case ast.KindConditionalExpression:
		cond := node.AsConditionalExpression()
		return hasPureNonContextSensitiveTree(cond.Condition, depth+1, allowSymbols) &&
			hasPureNonContextSensitiveTree(cond.WhenTrue, depth+1, allowSymbols) &&
			hasPureNonContextSensitiveTree(cond.WhenFalse, depth+1, allowSymbols)
	case ast.KindTemplateExpression:
		for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
			if !hasPureNonContextSensitiveTree(span.Expression(), depth+1, allowSymbols) {
				return false
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		return hasPureObjectProperties(node, depth+1, allowSymbols)
	case ast.KindArrayLiteralExpression:
		for _, elem := range node.Elements() {
			if elem.Kind == ast.KindOmittedExpression {
				continue
			}
			if elem.Kind == ast.KindSpreadElement {
				if !hasPureNonContextSensitiveTree(elem.Expression(), depth+1, allowSymbols) {
					return false
				}
			} else if !hasPureNonContextSensitiveTree(elem, depth+1, allowSymbols) {
				return false
			}
		}
		return true
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		return !isContextSensitiveFunction(node, depth+1, allowSymbols)
	}
	return false
}

func hasPureObjectProperties(obj *ast.Node, depth int, allowSymbols bool) bool {
	if depth > maxSafeExprDepth || obj.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	for _, prop := range obj.Properties() {
		if prop.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return false
		}
		if name := prop.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if !hasPureNonContextSensitiveTree(name.Expression(), depth+1, allowSymbols) {
				return false
			}
		}
		switch prop.Kind {
		case ast.KindPropertyAssignment:
			if !hasPureNonContextSensitiveTree(prop.Initializer(), depth+1, allowSymbols) {
				return false
			}
		case ast.KindShorthandPropertyAssignment:
			if !allowSymbols || prop.AsShorthandPropertyAssignment().ObjectAssignmentInitializer != nil {
				return false
			}
		case ast.KindMethodDeclaration:
			if isContextSensitiveFunction(prop, depth+1, allowSymbols) {
				return false
			}
		case ast.KindSpreadAssignment:
			if !hasPureNonContextSensitiveTree(prop.Expression(), depth+1, allowSymbols) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func isGuaranteedStringExpr(node *ast.Node, depth int) bool {
	if depth > maxSafeExprDepth {
		return false
	}
	inner := skipParensAndConstAssertions(node)
	if inner == nil {
		return false
	}
	switch inner.Kind {
	case ast.KindStringLiteral:
		return inner.Parent != nil && ast.IsInExpressionContext(inner)
	case ast.KindNoSubstitutionTemplateLiteral:
		return utils.IsGuaranteedSafeLiteral(inner)
	case ast.KindBinaryExpression:
		binary := inner.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindPlusToken {
			return isGuaranteedStringExpr(binary.Left, depth+1) ||
				isGuaranteedStringExpr(binary.Right, depth+1)
		}
	}
	return false
}

// isGuaranteedSafeNonSpreadArg reports whether a non-spread argument expression
// is syntactically symbol-free and guaranteed to:
//  1. evaluate to neither `any` (including `errorType`) nor a `TypeReference`,
//     even with `strictNullChecks: false`;
//  2. trigger no symbol-initializer or contextual typing side effects observable
//     by later queries.
func isGuaranteedSafeNonSpreadArg(node *ast.Node) bool {
	inner := skipParensAndConstAssertions(node)
	if inner == nil {
		return false
	}
	if utils.IsGuaranteedSafeLiteral(inner) {
		return true
	}
	switch inner.Kind {
	case ast.KindVoidExpression:
		return inner.Parent != nil && ast.IsInExpressionContext(inner) &&
			hasPureNonContextSensitiveTree(inner.Expression(), 0, false)
	case ast.KindTypeOfExpression, ast.KindDeleteExpression:
		return hasPureNonContextSensitiveTree(inner.Expression(), 0, false)
	case ast.KindPrefixUnaryExpression:
		prefix := inner.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindTildeToken,
			ast.KindExclamationToken,
			ast.KindPlusPlusToken,
			ast.KindMinusMinusToken:
			return hasPureNonContextSensitiveTree(prefix.Operand, 0, false)
		}
	case ast.KindPostfixUnaryExpression:
		postfix := inner.AsPostfixUnaryExpression()
		switch postfix.Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return hasPureNonContextSensitiveTree(postfix.Operand, 0, false)
		}
	case ast.KindBinaryExpression:
		binary := inner.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken,
			ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken,
			ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword,
			ast.KindInKeyword:
			return hasPureNonContextSensitiveTree(binary.Left, 0, false) &&
				hasPureNonContextSensitiveTree(binary.Right, 0, false)
		case ast.KindPlusToken:
			if isGuaranteedStringExpr(binary.Left, 0) || isGuaranteedStringExpr(binary.Right, 0) {
				return hasPureNonContextSensitiveTree(binary.Left, 0, false) &&
					hasPureNonContextSensitiveTree(binary.Right, 0, false)
			}
		}
	case ast.KindObjectLiteralExpression:
		return !hasSpreadAssignment(inner) &&
			hasPureObjectProperties(inner, 0, false)
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		return !isContextSensitiveFunction(inner, 0, false)
	}
	return false
}

func isSafeTemplateSpanPart(t *checker.Type) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsAny|
		checker.TypeFlagsNever|
		checker.TypeFlagsUnion|
		checker.TypeFlagsBigIntLiteral|
		checker.TypeFlagsTemplateLiteral|
		checker.TypeFlagsStringMapping|
		checker.TypeFlagsInstantiable) != 0 {
		return false
	}
	if flags&checker.TypeFlagsStringLiteral != 0 {
		s, ok := t.AsLiteralType().Value().(string)
		return ok && len(s) <= 4096
	}
	return true
}

func isSafeTemplateSpanType(t *checker.Type, unionProduct *int) bool {
	if utils.IsUnionType(t) {
		parts := t.Types()
		if len(parts) == 0 || len(parts) > 32 || *unionProduct*len(parts) >= 1024 {
			return false
		}
		for _, part := range parts {
			if !isSafeTemplateSpanPart(part) {
				return false
			}
		}
		*unionProduct *= len(parts)
		return true
	}
	return isSafeTemplateSpanPart(t)
}

// isSafeTemplateExpressionArg avoids calling Checker.checkTemplateExpression on
// ordinary untagged template literals (which queries contextual type and forces
// getResolvedSignature on the enclosing call) when all spans are bounded and
// cannot overflow TypeScript's template literal union/length limits. It also
// returns the upper bound on union constituents produced by the template.
func isSafeTemplateExpressionArg(typeChecker *checker.Checker, node *ast.Node) (bool, int) {
	inner := skipParensAndConstAssertions(node)
	if inner == nil || inner.Kind != ast.KindTemplateExpression {
		return false, 0
	}
	spans := inner.AsTemplateExpression().TemplateSpans.Nodes
	if len(spans) > 16 || inner.End()-inner.Pos() > 16384 {
		return false, 0
	}
	unionProduct := 1
	for _, span := range spans {
		expr := span.Expression()
		if !hasPureNonContextSensitiveTree(expr, 0, true) {
			return false, 0
		}
		if lit := skipParensAndConstAssertions(expr); utils.IsGuaranteedSafeLiteral(lit) {
			continue
		}
		if !isSafeTemplateSpanType(typeChecker.GetTypeAtLocation(expr), &unionProduct) {
			return false, 0
		}
	}
	return true, unionProduct
}

// maxSafeArrayUnionParts caps the cumulative union constituent count across
// array-literal elements below Checker.removeSubtypes' complexity threshold
// (256 * 255 = 65,280 < 100,000) so removeSubtypes can never overflow to
// errorType (`any[]`).
const maxSafeArrayUnionParts = 256

// isSafeArrayLiteralArg avoids calling Checker.checkArrayLiteral (which queries
// contextual type and forces getResolvedSignature on the enclosing call) for
// non-spread array literals whose elements are all pure, non-context-sensitive,
// and cannot produce `any` or a potentially unsafe `TypeReference` (even after
// TypeScript's UnionReductionSubtype reduction across elements).
func isSafeArrayLiteralArg(typeChecker *checker.Checker, node *ast.Node, depth int, cache *typeRefAnyCache) bool {
	if depth >= 4 {
		return false
	}
	inner := skipParensAndConstAssertions(node)
	if inner == nil || inner.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	elements := inner.Elements()
	if len(elements) > maxSafeArrayUnionParts {
		return false
	}
	unionParts := 0
	for _, elem := range elements {
		if elem.Kind == ast.KindSpreadElement || elem.Kind == ast.KindOmittedExpression {
			return false
		}
		if isGuaranteedSafeNonSpreadArg(elem) {
			unionParts++
			if unionParts > maxSafeArrayUnionParts {
				return false
			}
			continue
		}
		if !hasPureNonContextSensitiveTree(elem, 0, true) {
			return false
		}
		elemNode := ast.SkipParentheses(elem)
		if ok, parts := isSafeTemplateExpressionArg(typeChecker, elemNode); ok {
			unionParts += parts
			if unionParts > maxSafeArrayUnionParts {
				return false
			}
			continue
		}
		if isSafeArrayLiteralArg(typeChecker, elemNode, depth+1, cache) {
			unionParts++
			if unionParts > maxSafeArrayUnionParts {
				return false
			}
			continue
		}
		if isPotentiallyUnsafeArrayElementType(typeChecker, typeChecker.GetTypeAtLocation(elemNode), cache, &unionParts) {
			return false
		}
	}
	return true
}

const (
	maxTypeRefDepth        = 16
	maxTypeRefSteps        = 64
	maxTypeRefArgChecks    = 256
	typeRefVisitedMinDepth = 4
	typeRefVisitedMinSteps = 8
	maxTypeRefCacheEntries = 4096
)

type typeRefAnyCache struct {
	results map[*checker.Type]bool
}

type typeRefScanState struct {
	visited        map[*checker.Type]struct{}
	steps          int
	argChecks      int
	budgetExceeded bool
	sawDeferred    bool
}

// isPotentiallyUnsafeArrayElementType reports whether an array-literal element
// type could yield an unsafe array element type — either directly or after
// Checker.checkArrayLiteral flattens unions with UnionReductionSubtype (for
// example, combining `number[] | any[]` with `[]` reduces to `any[]`, inferring
// `any[][]`, or overflowing Checker.removeSubtypes' complexity limit to
// `errorType`).
func isPotentiallyUnsafeArrayElementType(
	typeChecker *checker.Checker,
	t *checker.Type,
	cache *typeRefAnyCache,
	unionParts *int,
) bool {
	if t == nil {
		return true
	}
	parts := utils.UnionTypeParts(t)
	*unionParts += len(parts)
	if *unionParts > maxSafeArrayUnionParts {
		return true
	}
	for _, part := range parts {
		if part == nil || utils.IsTypeAnyType(part) ||
			utils.IsTypeFlagSet(part, checker.TypeFlagsInstantiable|checker.TypeFlagsIntersection) {
			return true
		}
		if utils.IsTypeReference(part) && typeRefMayContainAny(typeChecker, part, cache) {
			return true
		}
	}
	return false
}

// isPotentiallyUnsafeType reports whether t can ever trigger a diagnostic in
// utils.IsUnsafeAssignment against some receiver type. Non-`any`, non-reference
// types and non-deferred TypeReferences whose type arguments recursively
// contain no `any` or deferred TypeReference can never be unsafe.
func isPotentiallyUnsafeType(typeChecker *checker.Checker, t *checker.Type, cache *typeRefAnyCache) bool {
	if utils.IsTypeAnyType(t) {
		return true
	}
	if !utils.IsTypeReference(t) {
		return false
	}
	return typeRefMayContainAny(typeChecker, t, cache)
}

func typeRefMayContainAny(typeChecker *checker.Checker, t *checker.Type, cache *typeRefAnyCache) bool {
	var state typeRefScanState
	return typeRefMayContainAnyWithState(typeChecker, t, cache, &state)
}

func typeRefMayContainAnyWithState(
	typeChecker *checker.Checker,
	t *checker.Type,
	cache *typeRefAnyCache,
	state *typeRefScanState,
) bool {
	if cache != nil && cache.results != nil {
		if cached, ok := cache.results[t]; ok {
			return cached
		}
	}
	found := typeRefMayContainAnyWalk(typeChecker, t, 0, cache, state)
	if cache != nil && !state.budgetExceeded && !state.sawDeferred && (state.visited != nil || state.argChecks >= typeRefVisitedMinSteps) && len(cache.results) < maxTypeRefCacheEntries {
		if cache.results == nil {
			cache.results = make(map[*checker.Type]bool, len(state.visited)+1)
		}
		if !found {
			// Every node in state.visited is reachable from t and no reachable node
			// contained `any`, a deferred TypeReference, or hit the budget cutoff,
			// so the entire visited subgraph is closed and provably safe.
			cache.results[t] = false
			for seen := range state.visited {
				if len(cache.results) >= maxTypeRefCacheEntries {
					break
				}
				cache.results[seen] = false
			}
		} else {
			// On a positive hit, cache only root t; intermediate visited nodes may
			// belong to safe sibling branches or partial cycles.
			cache.results[t] = true
		}
	}
	return found
}

func typeRefMayContainAnyWalk(
	typeChecker *checker.Checker,
	t *checker.Type,
	depth int,
	cache *typeRefAnyCache,
	state *typeRefScanState,
) bool {
	if cache != nil && cache.results != nil {
		if cached, ok := cache.results[t]; ok {
			return cached
		}
	}
	if state.visited != nil {
		if _, seen := state.visited[t]; seen {
			return false
		}
	}
	if depth >= maxTypeRefDepth || state.steps >= maxTypeRefSteps {
		state.budgetExceeded = true
		return true
	}
	state.steps++
	if !checker.IsNonDeferredTypeReference(t) {
		state.sawDeferred = true
		return true
	}
	if state.visited == nil && (depth >= typeRefVisitedMinDepth || state.steps >= typeRefVisitedMinSteps) {
		state.visited = make(map[*checker.Type]struct{}, 16)
	}
	if state.visited != nil {
		state.visited[t] = struct{}{}
	}
	typeArguments := checker.Checker_getTypeArguments(typeChecker, t)
	if state.argChecks+len(typeArguments) > maxTypeRefArgChecks {
		state.budgetExceeded = true
		return true
	}
	state.argChecks += len(typeArguments)
	for _, arg := range typeArguments {
		if utils.IsTypeAnyType(arg) {
			return true
		}
		if utils.IsTypeReference(arg) && typeRefMayContainAnyWalk(typeChecker, arg, depth+1, cache, state) {
			return true
		}
	}
	return false
}

type restTypeKind uint32

const (
	restTypeKindArray restTypeKind = iota
	restTypeKindTuple
	restTypeKindOther
)

type restType struct {
	Kind          restTypeKind
	Type          *checker.Type
	TypeArguments []*checker.Type
}

type functionSignature struct {
	parameters   []*ast.Symbol
	restIndex    int
	restType     restType
	restResolved bool
	loaded       bool
}

func (s *functionSignature) ensureLoaded(typeChecker *checker.Checker, node *ast.Node) {
	if s.loaded {
		return
	}
	signature := checker.Checker_getResolvedSignature(typeChecker, node, nil, checker.CheckModeNormal)
	if signature == nil {
		panic("Expected to a signature resolved")
	}

	parameters := checker.Signature_parameters(signature)
	restIndex := -1
	for i, param := range parameters {
		decl := param.ValueDeclaration()
		if decl == nil && len(param.Declarations()) != 0 {
			decl = param.Declarations()[0]
		}
		if decl != nil && utils.IsRestParameterDeclaration(decl) {
			restIndex = i
			break
		}
	}

	s.parameters = parameters
	s.restIndex = restIndex
	s.loaded = true
}

func (s *functionSignature) resolveRestType(typeChecker *checker.Checker, node *ast.Node) {
	if s.restResolved {
		return
	}
	s.restResolved = true

	param := s.parameters[s.restIndex]
	t := typeChecker.GetTypeOfSymbolAtLocation(param, node)
	constrainedType := checker.Checker_getBaseConstraintOfType(typeChecker, t)
	if constrainedType == nil {
		constrainedType = t
	}

	if checker.IsTupleType(constrainedType) {
		s.restType = restType{
			Kind:          restTypeKindTuple,
			TypeArguments: checker.Checker_getTypeArguments(typeChecker, constrainedType),
		}
	} else if elementType := utils.GetNumberIndexType(typeChecker, constrainedType); elementType != nil {
		s.restType = restType{
			Type: elementType,
			Kind: restTypeKindArray,
		}
	} else {
		s.restType = restType{
			Type: constrainedType,
			Kind: restTypeKindOther,
		}
	}
}

func (s *functionSignature) getParameterType(
	typeChecker *checker.Checker,
	node *ast.Node,
	index int,
	hasConsumedArguments bool,
) *checker.Type {
	s.ensureLoaded(typeChecker, node)

	regularCount := len(s.parameters)
	if s.restIndex >= 0 {
		regularCount = s.restIndex
	}

	if index >= regularCount || hasConsumedArguments {
		if s.restIndex < 0 {
			return nil
		}
		s.resolveRestType(typeChecker, node)

		switch s.restType.Kind {
		case restTypeKindTuple:
			typeArguments := s.restType.TypeArguments
			if len(typeArguments) == 0 {
				return nil
			}
			if hasConsumedArguments {
				// all types consumed by a rest - just assume it's the last type
				// there is one edge case where this is wrong, but we ignore it because
				// it's rare and really complicated to handle
				// eg: function foo(...a: [number, ...string[], number])
				return typeArguments[len(typeArguments)-1]
			}

			typeIndex := index - s.restIndex
			if typeIndex >= len(typeArguments) {
				return typeArguments[len(typeArguments)-1]
			}

			return typeArguments[typeIndex]
		case restTypeKindArray, restTypeKindOther:
			return s.restType.Type
		}
		return nil
	}

	return typeChecker.GetTypeOfSymbolAtLocation(s.parameters[index], node)
}

func checkUnsafeArgumentsInJsxFunction(
	ctx rule.RuleContext,
	args []*ast.Node,
	callee *ast.Expression,
	node *ast.Node,
) {
	firstCheckable := -1
	for i, argument := range args {
		if argument.Kind == ast.KindSpreadElement || !utils.IsGuaranteedSafeLiteral(ast.SkipParentheses(argument)) {
			firstCheckable = i
			break
		}
	}
	if firstCheckable < 0 {
		return
	}

	typeChecker := ctx.TypeChecker
	if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
		return
	}

	var signature functionSignature
	argIndex := firstCheckable
	hasConsumedArguments := false
	if ast.IsTaggedTemplateExpression(node) {
		argIndex += 1
	}

	for _, argument := range args[firstCheckable:] {
		switch argument.Kind {
		case ast.KindSpreadElement:
			spreadArgType := typeChecker.GetTypeAtLocation(argument.Expression())
			if utils.IsTypeAnyType(spreadArgType) {
				ctx.ReportNode(argument, buildUnsafeSpreadMessage(typeChecker, spreadArgType))
			} else if utils.IsTypeAnyArrayType(spreadArgType, typeChecker) {
				ctx.ReportNode(argument, buildUnsafeArraySpreadMessage(typeChecker, spreadArgType))
			} else if checker.IsTupleType(spreadArgType) {
				spreadTypeArguments := checker.Checker_getTypeArguments(typeChecker, spreadArgType)
				for _, tupleType := range spreadTypeArguments {
					index := argIndex
					argIndex += 1
					parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
					if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
						continue
					}
					if !utils.IsTypeAnyType(tupleType) && (!utils.IsTypeReference(tupleType) || !utils.IsTypeReference(parameterType) || tupleType.Target() != parameterType.Target()) {
						continue
					}
					_, _, unsafe := utils.IsUnsafeAssignment(
						tupleType,
						parameterType,
						typeChecker,
						nil,
					)
					if unsafe {
						ctx.ReportNode(argument, buildUnsafeTupleSpreadMessage(typeChecker, tupleType, parameterType))
					}
				}
				if checker.TupleType_combinedFlags(spreadArgType.Target().AsTupleType())&checker.ElementFlagsVariable != 0 {
					hasConsumedArguments = true
				}
			}

		default:
			index := argIndex
			argIndex += 1

			reportNode := ast.SkipParentheses(argument)
			if utils.IsGuaranteedSafeLiteral(reportNode) {
				continue
			}
			parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
			if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
				continue
			}
			argumentType := typeChecker.GetTypeAtLocation(reportNode)
			if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(argumentType) || !utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
				continue
			}

			_, _, unsafe := utils.IsUnsafeAssignment(
				argumentType,
				parameterType,
				typeChecker,
				reportNode,
			)
			if unsafe {
				ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(typeChecker, argumentType, parameterType))
			}
		}
	}
}

func checkUnsafeArguments(
	ctx rule.RuleContext,
	args []*ast.Node,
	callee *ast.Expression,
	node *ast.Node,
	inJsxFunction bool,
	typeRefCache *typeRefAnyCache,
) {
	if len(args) == 0 {
		return
	}

	// Inside callbacks nested under JsxElement / JsxSelfClosingElement, tsgo
	// defers checking the enclosing JSX element. Preserve the signature-before-
	// argument query order so GetTypeAtLocation(arg) never caches a stale
	// first-pass errorType in checker.flowTypeCache.
	if inJsxFunction {
		checkUnsafeArgumentsInJsxFunction(ctx, args, callee, node)
		return
	}

	typeChecker := ctx.TypeChecker

	// Ignore any-typed calls (handled by no-unsafe-call) before touching any
	// argument so checking an argument can never trigger lazy initializer or
	// contextual-typing side effects on a call upstream skips immediately.
	if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
		return
	}

	var signature functionSignature

	// Preserve contextual typing and type-argument resolution side effects for
	// non-pure callees (bare IIFEs, asserted/satisfied/assigned/comma-wrapped
	// callbacks, object literals with context-sensitive methods, etc.) and calls
	// with explicit type arguments (e.g. `fn<typeof h>(x)`) before skipping safe
	// arguments.
	if !hasPureNonContextSensitiveTree(callee, 0, true) || len(node.TypeArguments()) > 0 {
		signature.ensureLoaded(typeChecker, node)
	}

	argIndex := 0
	hasConsumedArguments := false
	if ast.IsTaggedTemplateExpression(node) {
		// Consumes the first parameter (TemplateStringsArray) of the function called with TaggedTemplateExpression.
		argIndex = 1
	}

	for _, argument := range args {
		switch argument.Kind {
		// spreads consume
		case ast.KindSpreadElement:
			spreadExpr := argument.Expression()
			if !hasPureNonContextSensitiveTree(spreadExpr, 0, true) {
				signature.ensureLoaded(typeChecker, node)
			}
			spreadArgType := typeChecker.GetTypeAtLocation(spreadExpr)

			// Match upstream: check any, any[] and concrete tuples only. Other
			// iterable spreads are ignored without advancing the parameter cursor.
			if utils.IsTypeAnyType(spreadArgType) {
				// foo(...any)
				ctx.ReportNode(argument, buildUnsafeSpreadMessage(typeChecker, spreadArgType))
			} else if utils.IsTypeAnyArrayType(spreadArgType, typeChecker) {
				// foo(...any[])

				// TODO - we could break down the spread and compare the array type against each argument
				ctx.ReportNode(argument, buildUnsafeArraySpreadMessage(typeChecker, spreadArgType))
			} else if checker.IsTupleType(spreadArgType) {
				// foo(...[tuple1, tuple2])
				spreadTypeArguments := checker.Checker_getTypeArguments(typeChecker, spreadArgType)
				for _, tupleType := range spreadTypeArguments {
					index := argIndex
					argIndex += 1
					if !isPotentiallyUnsafeType(typeChecker, tupleType, typeRefCache) {
						continue
					}
					parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
					if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
						continue
					}
					if !utils.IsTypeAnyType(tupleType) && (!utils.IsTypeReference(tupleType) || !utils.IsTypeReference(parameterType) || tupleType.Target() != parameterType.Target()) {
						continue
					}
					_, _, unsafe := utils.IsUnsafeAssignment(
						tupleType,
						parameterType,
						typeChecker,
						// we can't pass the individual tuple members in here as this will most likely be a spread variable
						// not a spread array
						nil,
					)
					if unsafe {
						ctx.ReportNode(argument, buildUnsafeTupleSpreadMessage(typeChecker, tupleType, parameterType))
					}
				}
				if checker.TupleType_combinedFlags(spreadArgType.Target().AsTupleType())&checker.ElementFlagsVariable != 0 {
					// the last element was a rest - so all remaining defined arguments can be considered "consumed"
					// all remaining arguments should be compared against the rest type (if one exists)
					hasConsumedArguments = true
				}
			}

		default:
			index := argIndex
			argIndex += 1

			if isGuaranteedSafeNonSpreadArg(argument) {
				continue
			}

			if signature.loaded && signature.restIndex < 0 && (hasConsumedArguments || index >= len(signature.parameters)) {
				continue
			}

			reportNode := ast.SkipParentheses(argument)
			if ok, _ := isSafeTemplateExpressionArg(typeChecker, reportNode); ok || isSafeArrayLiteralArg(typeChecker, reportNode, 0, typeRefCache) {
				continue
			}

			// Preserve the signature-before-argument order whenever reportNode is
			// not a pure context-insensitive expression tree — covering calls/new/
			// tagged-templates (so inner generic calls cannot re-enter resolveCall
			// with InferenceFlagsNoConstraintChecks), callbacks, satisfies/as
			// expressions, assignments, classes, accessors, and JSX.
			if !hasPureNonContextSensitiveTree(reportNode, 0, true) {
				parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
				if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
					continue
				}
				argumentType := typeChecker.GetTypeAtLocation(reportNode)
				if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(argumentType) || !utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
					continue
				}
				_, _, unsafe := utils.IsUnsafeAssignment(argumentType, parameterType, typeChecker, reportNode)
				if unsafe {
					ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(typeChecker, argumentType, parameterType))
				}
				continue
			}

			argumentType := typeChecker.GetTypeAtLocation(reportNode)
			if !isPotentiallyUnsafeType(typeChecker, argumentType, typeRefCache) {
				continue
			}

			parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
			if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
				continue
			}

			if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(argumentType) || !utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
				continue
			}

			_, _, unsafe := utils.IsUnsafeAssignment(
				argumentType,
				parameterType,
				typeChecker,
				reportNode,
			)
			if unsafe {
				ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(typeChecker, argumentType, parameterType))
			}
		}
	}
}

var NoUnsafeArgumentRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-argument",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		isJSX := ctx.SourceFile != nil && ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX
		jsxDepth := 0
		jsxFuncDepth := 0
		var typeRefCache typeRefAnyCache

		listeners := rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				checkUnsafeArguments(ctx, node.Arguments(), node.Expression(), node, jsxFuncDepth > 0, &typeRefCache)
			},
			ast.KindNewExpression: func(node *ast.Node) {
				checkUnsafeArguments(ctx, node.Arguments(), node.Expression(), node, jsxFuncDepth > 0, &typeRefCache)
			},
			ast.KindTaggedTemplateExpression: func(node *ast.Node) {
				expr := node.AsTaggedTemplateExpression()
				template := expr.Template
				if ast.IsTemplateExpression(template) {
					spans := template.AsTemplateExpression().TemplateSpans.Nodes
					if len(spans) == 0 {
						return
					}
					var argBuf [8]*ast.Node
					var args []*ast.Node
					if len(spans) <= len(argBuf) {
						args = argBuf[:len(spans)]
					} else {
						args = make([]*ast.Node, len(spans))
					}
					for i, span := range spans {
						args[i] = span.Expression()
					}
					checkUnsafeArguments(ctx, args, expr.Tag, node, jsxFuncDepth > 0, &typeRefCache)
				}
			},
		}

		if isJSX {
			var jsxFuncStack []bool
			enterJsx := func(*ast.Node) {
				jsxDepth++
			}
			exitJsx := func(*ast.Node) {
				jsxDepth--
			}
			enterFunc := func(*ast.Node) {
				inJsx := jsxDepth > 0
				jsxFuncStack = append(jsxFuncStack, inJsx)
				if inJsx {
					jsxFuncDepth++
				}
			}
			exitFunc := func(*ast.Node) {
				last := len(jsxFuncStack) - 1
				if jsxFuncStack[last] {
					jsxFuncDepth--
				}
				jsxFuncStack = jsxFuncStack[:last]
			}

			listeners[ast.KindJsxElement] = enterJsx
			listeners[rule.ListenerOnExit(ast.KindJsxElement)] = exitJsx
			listeners[ast.KindJsxSelfClosingElement] = enterJsx
			listeners[rule.ListenerOnExit(ast.KindJsxSelfClosingElement)] = exitJsx
			for _, kind := range [...]ast.Kind{
				ast.KindArrowFunction,
				ast.KindFunctionExpression,
				ast.KindMethodDeclaration,
				ast.KindGetAccessor,
				ast.KindSetAccessor,
			} {
				listeners[kind] = enterFunc
				listeners[rule.ListenerOnExit(kind)] = exitFunc
			}
		}

		return listeners
	},
})
