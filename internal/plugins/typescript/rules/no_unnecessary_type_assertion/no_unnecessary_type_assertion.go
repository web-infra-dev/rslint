package no_unnecessary_type_assertion

import (
	_ "embed"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_unnecessary_type_assertion.schema.json
var schemaJSON []byte

const nullableTypeFlags = checker.TypeFlagsAny |
	checker.TypeFlagsUnknown |
	checker.TypeFlagsNull |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoid

func getUnionTypeFlags(t *checker.Type) checker.TypeFlags {
	var flags checker.TypeFlags
	for _, part := range utils.UnionTypeParts(t) {
		flags |= checker.Type_flags(part)
	}
	return flags
}

func buildContextuallyInferredTypeArgumentsMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "contextuallyInferredTypeArguments",
		Description: "The type arguments for this generic call may be inferred from the assertion. Specify them explicitly instead.",
	}
}
func buildContextuallyUnnecessaryMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "contextuallyUnnecessary",
		Description: "This assertion is unnecessary since the receiver accepts the original type of the expression.",
	}
}
func buildUnnecessaryAssertionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unnecessaryAssertion",
		Description: "This assertion is unnecessary since it does not change the type of the expression.",
	}
}

type NoUnnecessaryTypeAssertionOptions struct {
	// TODO(port): maybe typeOrValueSpecifier?
	TypesToIgnore []string
	// Whether to check const assertions on literal values when the surrounding
	// declaration fixes the literal type.
	CheckLiteralConstAssertions bool
}

func resolveOptions(ctx rule.RuleContext, options []any) NoUnnecessaryTypeAssertionOptions {
	if len(options) == 0 {
		return NoUnnecessaryTypeAssertionOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() NoUnnecessaryTypeAssertionOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) NoUnnecessaryTypeAssertionOptions {
	opts := NoUnnecessaryTypeAssertionOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if raw, ok := optsMap["typesToIgnore"].([]any); ok {
		opts.TypesToIgnore = utils.ToStringSlice(raw)
	}
	if value, ok := optsMap["checkLiteralConstAssertions"].(bool); ok {
		opts.CheckLiteralConstAssertions = value
	}
	return opts
}

func assertionArgumentIndex(callNode, assertion *ast.Node) (int, bool) {
	if callNode == nil || (!ast.IsCallExpression(callNode) && !ast.IsNewExpression(callNode)) || ast.IsImportCall(callNode) {
		return 0, false
	}
	for index, argument := range callNode.Arguments() {
		if ast.SkipParentheses(argument) == assertion {
			return index, true
		}
	}
	return 0, false
}

func assertionWalkUpParentheses(node *ast.Node) *ast.Node {
	for node != nil && node.Parent != nil && ast.IsParenthesizedExpression(node.Parent) && node.Parent.Expression() == node {
		node = node.Parent
	}
	return node
}

func assertionTypeArguments(typeChecker *checker.Checker, t *checker.Type) []*checker.Type {
	if alias := checker.Type_alias(t); alias != nil && len(alias.TypeArguments()) > 0 {
		return alias.TypeArguments()
	}
	if utils.IsTypeReference(t) {
		return checker.Checker_getTypeArguments(typeChecker, t)
	}
	return nil
}

type assertionSignatureIdentity struct {
	declaration *ast.Node
	signature   *checker.Signature
}

func assertionGetSignatureIdentity(signature *checker.Signature) assertionSignatureIdentity {
	if declaration := signature.Declaration(); declaration != nil {
		return assertionSignatureIdentity{declaration: declaration}
	}
	for signature.Target() != nil && signature.Target() != signature {
		signature = signature.Target()
		if declaration := signature.Declaration(); declaration != nil {
			return assertionSignatureIdentity{declaration: declaration}
		}
	}
	return assertionSignatureIdentity{signature: signature}
}

const maxAssertionTypeTraversalSteps = 10_000

type assertionTypeWalkFrameKind uint8

const (
	assertionTypeWalkFrameType assertionTypeWalkFrameKind = iota
	assertionTypeWalkFrameSignature
	assertionTypeWalkFrameSignatureExit
)

type assertionTypeWalkFrame struct {
	kind      assertionTypeWalkFrameKind
	typeValue *checker.Type
	signature *checker.Signature
	identity  assertionSignatureIdentity
}

// assertionTypeContains searches a type graph for a type matching predicate.
// When failClosedOnCycle is true, recursive generic signatures or budget
// exhaustion conservatively return true; otherwise recursive signature
// re-entries are skipped and budget exhaustion returns false.
func assertionTypeContains(
	typeChecker *checker.Checker,
	root *checker.Type,
	failClosedOnCycle bool,
	predicate func(*checker.Type) bool,
) bool {
	if root == nil {
		return false
	}
	if predicate(root) {
		return true
	}
	rootFlags := checker.Type_flags(root)
	rootAlias := checker.Type_alias(root)
	if rootFlags&checker.TypeFlagsStructuredType == 0 && rootAlias == nil {
		if rootFlags&(checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull|checker.TypeFlagsNever|checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
			return false
		}
		if len(utils.GetCallSignatures(typeChecker, root)) == 0 {
			return false
		}
	} else if !root.IsUnion() && !root.IsIntersection() {
		if len(utils.GetCallSignatures(typeChecker, root)) == 0 &&
			(!utils.IsTypeReference(root) || len(checker.Checker_getTypeArguments(typeChecker, root)) == 0) &&
			(rootAlias == nil || len(rootAlias.TypeArguments()) == 0) {
			return false
		}
	}
	seen := make(map[*checker.Type]bool)
	activeSignatures := make(map[assertionSignatureIdentity]bool)
	stack := []assertionTypeWalkFrame{{
		kind:      assertionTypeWalkFrameType,
		typeValue: root,
	}}
	steps := 0
	expandedSignatures := 0
	pushType := func(t *checker.Type) {
		if t != nil && !seen[t] {
			stack = append(stack, assertionTypeWalkFrame{
				kind:      assertionTypeWalkFrameType,
				typeValue: t,
			})
		}
	}
	for len(stack) > 0 {
		frame := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch frame.kind {
		case assertionTypeWalkFrameSignatureExit:
			delete(activeSignatures, frame.identity)
		case assertionTypeWalkFrameSignature:
			identity := assertionGetSignatureIdentity(frame.signature)
			if activeSignatures[identity] {
				if failClosedOnCycle {
					// Recursive generic signatures can keep producing fresh types. A
					// partial search cannot prove that a later instantiation excludes
					// any, so preserve the assertion instead of offering an unsafe fix.
					return true
				}
				continue
			}
			expandedSignatures++
			if expandedSignatures > maxAssertionTypeTraversalSteps {
				// Source-declared recursion is caught by the stable declaration
				// identity above. This is a final guard for synthetic signatures
				// that have neither a declaration nor a reusable target.
				return failClosedOnCycle
			}
			activeSignatures[identity] = true
			stack = append(stack, assertionTypeWalkFrame{
				kind:     assertionTypeWalkFrameSignatureExit,
				identity: identity,
			})
			parameters := checker.Signature_parameters(frame.signature)
			for index := len(parameters) - 1; index >= 0; index-- {
				pushType(checker.Checker_getTypeOfSymbol(typeChecker, parameters[index]))
			}
			pushType(checker.Checker_getReturnTypeOfSignature(typeChecker, frame.signature))
		case assertionTypeWalkFrameType:
			t := frame.typeValue
			if t == nil || seen[t] {
				continue
			}
			steps++
			if steps > maxAssertionTypeTraversalSteps {
				return failClosedOnCycle
			}
			seen[t] = true
			if predicate(t) {
				return true
			}
			if t.IsUnion() || t.IsIntersection() {
				if alias := checker.Type_alias(t); alias != nil {
					typeArguments := alias.TypeArguments()
					for index := len(typeArguments) - 1; index >= 0; index-- {
						pushType(typeArguments[index])
					}
				}
				types := t.Types()
				for index := len(types) - 1; index >= 0; index-- {
					pushType(types[index])
				}
				continue
			}
			signatures := utils.GetCallSignatures(typeChecker, t)
			for index := len(signatures) - 1; index >= 0; index-- {
				stack = append(stack, assertionTypeWalkFrame{
					kind:      assertionTypeWalkFrameSignature,
					signature: signatures[index],
				})
			}
			if utils.IsTypeReference(t) {
				refArguments := checker.Checker_getTypeArguments(typeChecker, t)
				for index := len(refArguments) - 1; index >= 0; index-- {
					pushType(refArguments[index])
				}
			}
			if alias := checker.Type_alias(t); alias != nil {
				aliasArguments := alias.TypeArguments()
				for index := len(aliasArguments) - 1; index >= 0; index-- {
					pushType(aliasArguments[index])
				}
			}
		}
	}
	return false
}

func assertionTypeContainsAny(typeChecker *checker.Checker, root *checker.Type) bool {
	return assertionTypeContains(typeChecker, root, true, utils.IsTypeAnyType)
}

func assertionTypeContainsTypeVariable(typeChecker *checker.Checker, root *checker.Type) bool {
	return assertionTypeContains(typeChecker, root, false, func(t *checker.Type) bool {
		return utils.IsTypeFlagSet(t, checker.TypeFlagsTypeVariable|checker.TypeFlagsIndex)
	})
}

func assertionIsTypeLiteral(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsLiteral|checker.TypeFlagsBooleanLiteral)
}

func assertionHasIndexSignature(typeChecker *checker.Checker, t *checker.Type) bool {
	for _, part := range utils.UnionTypeParts(t) {
		if len(checker.Checker_getIndexInfosOfType(typeChecker, part)) > 0 {
			return true
		}
	}
	return false
}

func assertionHasSameTypeArguments(typeChecker *checker.Checker, uncast, cast *checker.Type) bool {
	uncastArguments := assertionTypeArguments(typeChecker, uncast)
	castArguments := assertionTypeArguments(typeChecker, cast)
	if len(uncastArguments) != len(castArguments) {
		return false
	}
	for index, uncastArgument := range uncastArguments {
		if uncastArgument != castArguments[index] {
			return false
		}
	}
	return true
}

func assertionHasGenericSignature(typeChecker *checker.Checker, t *checker.Type, kind checker.SignatureKind) bool {
	for _, signature := range checker.Checker_getSignaturesOfType(typeChecker, t, kind) {
		if len(signature.TypeParameters()) > 0 {
			return true
		}
	}
	return false
}

func assertionSignatureCouldInferTypeArguments(typeChecker *checker.Checker, signature *checker.Signature) bool {
	if signature == nil || len(signature.TypeParameters()) == 0 {
		return false
	}
	returnType := checker.Checker_getReturnTypeOfSignature(typeChecker, signature)
	return returnType != nil && checker.Checker_couldContainTypeVariables(typeChecker)(returnType)
}

func assertionCallCallee(call *ast.Node) (*ast.Node, checker.SignatureKind) {
	if call == nil {
		return nil, checker.SignatureKindCall
	}
	switch call.Kind {
	case ast.KindTaggedTemplateExpression:
		return ast.SkipParentheses(call.AsTaggedTemplateExpression().Tag), checker.SignatureKindCall
	case ast.KindNewExpression:
		return ast.SkipParentheses(call.Expression()), checker.SignatureKindConstruct
	case ast.KindCallExpression:
		if ast.IsImportCall(call) {
			return nil, checker.SignatureKindCall
		}
		return ast.SkipParentheses(call.Expression()), checker.SignatureKindCall
	default:
		return nil, checker.SignatureKindCall
	}
}

func assertionCallMayInferTypeArguments(ctx rule.RuleContext, call *ast.Node) bool {
	if call == nil || len(call.TypeArguments()) > 0 {
		return false
	}
	callee, kind := assertionCallCallee(call)
	if callee == nil {
		return false
	}
	calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(callee))
	// Removing the contextual type can change overload selection, so the
	// currently resolved signature alone cannot establish removal safety.
	for _, signature := range checker.Checker_getSignaturesOfType(ctx.TypeChecker, calleeType, kind) {
		if assertionSignatureCouldInferTypeArguments(ctx.TypeChecker, signature) {
			return true
		}
	}
	return false
}

func assertionResolvedTargetSignature(resolved *checker.Signature) *checker.Signature {
	if resolved == nil {
		return nil
	}
	if len(resolved.TypeParameters()) == 0 && resolved.Target() != nil {
		return resolved.Target()
	}
	return resolved
}

func assertionInnermostCall(expression *ast.Node) *ast.Node {
	for expression != nil {
		expression = ast.SkipParentheses(expression)
		if expression == nil {
			return nil
		}
		switch expression.Kind {
		case ast.KindCallExpression:
			return expression
		case ast.KindAwaitExpression, ast.KindNonNullExpression:
			expression = expression.Expression()
		case ast.KindBinaryExpression:
			binary := expression.AsBinaryExpression()
			if binary.OperatorToken.Kind != ast.KindCommaToken {
				return nil
			}
			expression = binary.Right
		default:
			return nil
		}
	}
	return nil
}

// Suggest explicit type arguments only when the call's currently resolved
// signature is itself generic and its return type can infer those type
// parameters. A non-generic overload call cannot take explicit type arguments.
func assertionShouldSuggestExplicitTypeArguments(ctx rule.RuleContext, expression *ast.Node) bool {
	call := assertionInnermostCall(expression)
	if call == nil || ast.IsImportCall(call) || len(call.TypeArguments()) > 0 {
		return false
	}
	target := assertionResolvedTargetSignature(ctx.TypeChecker.GetResolvedSignature(call))
	return assertionSignatureCouldInferTypeArguments(ctx.TypeChecker, target)
}

func assertionIsGlobalSymbolCall(ctx rule.RuleContext, prog *program.Program, expression *ast.Node) bool {
	expression = ast.SkipParentheses(expression)
	if !ast.IsCallExpression(expression) {
		return false
	}
	// Match TypeScript's isSymbolOrSymbolForCall: parentheses around `Symbol`
	// or `Symbol.for` disable unique-symbol inference.
	callee := expression.Expression()
	if ast.IsPropertyAccessExpression(callee) && callee.Name().Text() == "for" {
		callee = callee.Expression()
	}
	if !ast.IsIdentifier(callee) || callee.Text() != "Symbol" {
		return false
	}
	symbol := ctx.TypeChecker.GetSymbolAtLocation(callee)
	return symbol != nil && typeutil.IsSymbolFromDefaultLibrary(prog, symbol)
}

func assertionIsValidUniqueSymbolDeclaration(node *ast.Node) bool {
	semanticNode := assertionWalkUpParentheses(node)
	for semanticNode.Parent != nil &&
		(ast.IsParenthesizedExpression(semanticNode.Parent) || ast.IsAssertionExpression(semanticNode.Parent)) {
		semanticNode = semanticNode.Parent
	}
	parent := semanticNode.Parent
	if parent == nil {
		return false
	}
	if ast.IsVariableDeclaration(parent) {
		return parent.Initializer() == semanticNode &&
			parent.Type() == nil &&
			ast.IsIdentifier(parent.Name()) &&
			ast.IsVariableDeclarationList(parent.Parent) &&
			ast.IsVarConst(parent.Parent) &&
			ast.IsVariableStatement(parent.Parent.Parent)
	}
	if ast.IsPropertyDeclaration(parent) {
		const staticReadonly = ast.ModifierFlagsStatic | ast.ModifierFlagsReadonly
		return parent.Initializer() == semanticNode &&
			parent.Type() == nil &&
			parent.ModifierFlags()&staticReadonly == staticReadonly
	}
	return false
}

func assertionFunctionInfersVoidWithoutContext(fn *ast.Node) bool {
	if fn == nil || fn.Type() != nil || ast.GetFunctionFlags(fn)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) != 0 {
		return false
	}
	body := fn.Body()
	if body == nil || !ast.IsBlock(body) {
		return false
	}
	return !ast.ForEachReturnStatement(body, func(statement *ast.Node) bool {
		return statement.Expression() != nil
	})
}

func assertionGenericCall(ctx rule.RuleContext, node *ast.Node) *ast.Node {
	seenFunction := false
	for child := assertionWalkUpParentheses(node); child.Parent != nil; child = child.Parent {
		current := child.Parent
		switch current.Kind {
		case ast.KindFunctionDeclaration:
			return nil
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			// ESTree wraps method parameters and bodies in a function expression.
			// Computed names and decorators remain in the enclosing context.
			if child == current.Body() || ast.IsParameterDeclaration(child) {
				return nil
			}
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			body := current.Body()
			if (body != nil && ast.IsBlock(body)) || seenFunction {
				return nil
			}
			seenFunction = true
		case ast.KindCallExpression, ast.KindNewExpression:
			if current.TypeArguments() != nil {
				continue
			}
			callee, kind := assertionCallCallee(current)
			if callee == nil {
				continue
			}
			calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(callee))
			if assertionHasGenericSignature(ctx.TypeChecker, calleeType, kind) {
				return current
			}
		}
	}
	return nil
}

func assertionIsConceptuallyLiteral(node *ast.Node) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindArrayLiteralExpression,
		ast.KindObjectLiteralExpression,
		ast.KindTemplateExpression,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindClassExpression,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindJsxElement,
		ast.KindJsxSelfClosingElement,
		ast.KindJsxFragment:
		return true
	}
	return false
}

func assertionOriginalExpression(node *ast.Node) *ast.Node {
	expression := ast.SkipParentheses(node.Expression())
	for expression != nil && (expression.Kind == ast.KindAsExpression || expression.Kind == ast.KindTypeAssertionExpression) {
		expression = ast.SkipParentheses(expression.Expression())
	}
	return expression
}

func assertionExpressionType(typeChecker *checker.Checker, expression *ast.Node) *checker.Type {
	// GetTypeAtLocation regularizes literal types. Preserve freshness when
	// comparing the type inferred after removing an assertion.
	return checker.Checker_getTypeOfExpression(typeChecker, ast.GetReparsedNodeForNode(expression))
}

func assertionPreservesWidening(typeChecker *checker.Checker, original, asserted *checker.Type) bool {
	// Mutable locations and implicit returns also widen unique symbols,
	// independently of the fresh-literal metadata.
	widenedOriginal := checker.Checker_getWidenedLiteralLikeTypeForContextualType(typeChecker, original, nil)
	widenedAsserted := typeChecker.GetWidenedLiteralType(asserted)
	return (widenedOriginal == original && widenedAsserted == asserted) ||
		checker.Checker_isTypeIdenticalTo(typeChecker, widenedOriginal, widenedAsserted)
}

func assertionHasExplicitLiteralType(ctx rule.RuleContext, node *ast.Node, asserted *checker.Type) bool {
	if !assertionIsTypeLiteral(asserted) {
		return false
	}
	semanticNode := assertionWalkUpParentheses(node)
	parent := semanticNode.Parent
	if parent == nil || (!ast.IsVariableDeclaration(parent) && !ast.IsPropertyDeclaration(parent)) ||
		parent.Type() == nil || parent.Initializer() != semanticNode {
		return false
	}
	return checker.Checker_isTypeIdenticalTo(ctx.TypeChecker,
		checker.Checker_getTypeFromTypeNode(ctx.TypeChecker, parent.Type()), asserted)
}

// This is deliberately a one-level check. An inferred aggregate carried by a
// reference is retained when its nested member writes cannot be inspected.
func assertionAggregateMayWiden(typeChecker *checker.Checker, t *checker.Type, opaque bool) bool {
	memberMayWiden := func(member *checker.Type) bool {
		return member != nil && (typeChecker.GetWidenedLiteralType(member) != member ||
			opaque && checker.Type_objectFlags(member)&checker.ObjectFlagsContainsObjectOrArrayLiteral != 0)
	}
	if checker.Checker_isArrayOrTupleType(typeChecker, t) {
		return memberMayWiden(checker.Checker_getIndexTypeOfType(typeChecker, t, checker.Checker_numberType(typeChecker)))
	}
	if utils.IsTypeFlagSetWithUnion(t, checker.TypeFlagsObject) {
		for _, property := range typeChecker.GetPropertiesOfType(t) {
			if memberMayWiden(checker.Checker_getTypeOfSymbol(typeChecker, property)) {
				return true
			}
		}
	}
	return false
}

func assertionMemberWriteMayWiden(ctx rule.RuleContext, value *ast.Node, original, written *checker.Type, retainedConst bool) bool {
	return written == nil || ((!retainedConst || !checker.Checker_isConstContext(ctx.TypeChecker, value)) &&
		!assertionPreservesWidening(ctx.TypeChecker, original, written))
}

func assertionFunctionMayAffectInference(ctx rule.RuleContext, expression *ast.Node, contextualParameters bool) bool {
	if contextualParameters && ast.HasContextSensitiveParameters(expression) {
		return true
	}
	if expression.Type() != nil {
		return false
	}
	// Both yielded values and the value of a yield expression (TNext)
	// can be inferred from the assertion's contextual generator type.
	if ast.GetFunctionFlags(expression)&ast.FunctionFlagsGenerator != 0 {
		return true
	}
	body := expression.Body()
	if body != nil && ast.IsBlock(body) {
		hasReturnExpression := false
		if ast.ForEachReturnStatement(body, func(statement *ast.Node) bool {
			if statement.Expression() == nil {
				return false
			}
			hasReturnExpression = true
			return assertionValueMayAffectInference(ctx, statement.Expression(), false, true)
		}) {
			return true
		}
		if !hasReturnExpression {
			if signatures := utils.GetCallSignatures(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(expression)); len(signatures) > 0 {
				returnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signatures[0])
				if ast.GetFunctionFlags(expression)&ast.FunctionFlagsAsync != 0 {
					returnType = checker.Checker_getAwaitedType(ctx.TypeChecker, returnType)
				}
				return returnType != nil && utils.IsTypeFlagSet(returnType, checker.TypeFlagsUndefined)
			}
		}
		return false
	}
	return assertionValueMayAffectInference(ctx, body, false, true)
}

// A call's type inside an assertion may already include return-type inferences
// supplied by that assertion. Comparing those types cannot prove that removing
// the assertion preserves the type inferred for the expression.
// Member writes also need a widening proof unless the receiving context has
// already been proved stable. retainedConst only describes an inner assertion
// that remains after the proposed fix.
func assertionValueMayAffectInference(ctx rule.RuleContext, expression *ast.Node, retainedConst, memberWrites bool) bool {
	if expression == nil {
		return false
	}
	expression = ast.SkipParentheses(expression)
	var expressionType *checker.Type
	explicitLiteral := false
	if memberWrites {
		expressionType = assertionExpressionType(ctx.TypeChecker, expression)
		contextual := checker.Checker_getContextualType(ctx.TypeChecker, expression, checker.ContextFlagsNone)
		parent := assertionWalkUpParentheses(expression).Parent
		// A declaration that explicitly fixes this literal keeps it pinned;
		// its operand still needs the inference checks below.
		explicitLiteral = contextual != nil && parent != nil && ast.IsAssertionExpression(parent) &&
			assertionHasExplicitLiteralType(ctx, parent, contextual)
		if contextual != nil && !explicitLiteral && assertionMemberWriteMayWiden(ctx, expression, expressionType, contextual, retainedConst) {
			return true
		}
	}
	switch expression.Kind {
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		// Const assertions inherit the surrounding contextual type, while
		// ordinary assertions supply their own context to the operand.
		if ast.IsConstAssertion(expression) {
			return assertionValueMayAffectInference(ctx, expression.Expression(), true, memberWrites)
		}
	case ast.KindSatisfiesExpression:
		// The constraint supplies the operand's context. The value still
		// has the operand's inferred type, including its member freshness.
		return memberWrites && assertionAggregateMayWiden(ctx.TypeChecker, expressionType, true)
	case ast.KindTemplateExpression:
		// Context can produce a template type or regular string literals;
		// type-only widening cannot recover the string otherwise produced.
		// A retained const context fixes that independently.
		return memberWrites && !explicitLiteral && !utils.IsTypeFlagSet(expressionType, checker.TypeFlagsString) &&
			(!retainedConst || !checker.Checker_isConstContext(ctx.TypeChecker, expression))
	case ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression:
		if !memberWrites && checker.Checker_getContextualType(ctx.TypeChecker, expression, checker.ContextFlagsNone) == nil {
			return false
		}
		callee, _ := assertionCallCallee(expression)
		// An IIFE's parameters are inferred from its arguments, while its
		// return expression can still depend on the assertion's context.
		if expression.Kind == ast.KindCallExpression && callee != nil && ast.IsFunctionExpressionOrArrowFunction(callee) &&
			assertionFunctionMayAffectInference(ctx, callee, false) {
			return true
		}
		if assertionCallMayInferTypeArguments(ctx, expression) {
			return true
		}
	case ast.KindObjectLiteralExpression:
		objectType := expressionType
		if memberWrites {
			if assertionAggregateMayWiden(ctx.TypeChecker, objectType, false) {
				return true
			}
		}
		for _, property := range expression.Properties() {
			switch property.Kind {
			case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
				var value *ast.Node
				var original *checker.Type
				if ast.IsShorthandPropertyAssignment(property) {
					value = property.Name()
					if memberWrites {
						symbol := ctx.TypeChecker.GetShorthandAssignmentValueSymbol(property)
						if symbol == nil {
							return true
						}
						original = ctx.TypeChecker.GetTypeOfSymbolAtLocation(symbol, value)
					}
				} else {
					value = property.Initializer()
					if memberWrites {
						original = assertionExpressionType(ctx.TypeChecker, value)
					}
				}
				if memberWrites {
					opaque := !ast.IsObjectLiteralExpression(ast.SkipParentheses(value)) && !ast.IsArrayLiteralExpression(ast.SkipParentheses(value))
					if assertionAggregateMayWiden(ctx.TypeChecker, original, opaque) {
						return true
					}
					symbol := property.Symbol()
					if symbol == nil {
						return true
					}
					written := ctx.TypeChecker.GetPropertyOfType(objectType, symbol.Name())
					if written == nil || assertionMemberWriteMayWiden(ctx, value, original,
						checker.Checker_getTypeOfSymbol(ctx.TypeChecker, written), retainedConst) {
						return true
					}
				}
				if assertionValueMayAffectInference(ctx, value, retainedConst, memberWrites) {
					return true
				}
			case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
				if assertionValueMayAffectInference(ctx, property, retainedConst, memberWrites) {
					return true
				}
			case ast.KindSpreadAssignment:
				if memberWrites {
					value := ast.SkipParentheses(property.Expression())
					opaque := !ast.IsObjectLiteralExpression(value) && !ast.IsArrayLiteralExpression(value)
					if assertionAggregateMayWiden(ctx.TypeChecker, assertionExpressionType(ctx.TypeChecker, value), opaque) {
						return true
					}
				}
				if assertionValueMayAffectInference(ctx, property.Expression(), false, memberWrites) {
					return true
				}
			}
		}
	case ast.KindArrayLiteralExpression:
		arrayType := expressionType
		if arrayType == nil {
			arrayType = assertionExpressionType(ctx.TypeChecker, expression)
		}
		if memberWrites && assertionAggregateMayWiden(ctx.TypeChecker, arrayType, false) {
			return true
		}
		// A mutable tuple inferred for an array literal depends on its
		// contextual type; removing that context can produce an array.
		if checker.IsTupleType(arrayType) && !arrayType.TargetTupleType().IsReadonly() {
			return true
		}
		for index, element := range expression.Elements() {
			spread := element.Kind == ast.KindSpreadElement
			if element.Kind == ast.KindSpreadElement {
				element = element.Expression()
			}
			if element.Kind == ast.KindOmittedExpression {
				continue
			}
			if memberWrites {
				value := ast.SkipParentheses(element)
				opaque := !ast.IsObjectLiteralExpression(value) && !ast.IsArrayLiteralExpression(value)
				if assertionAggregateMayWiden(ctx.TypeChecker, assertionExpressionType(ctx.TypeChecker, value), opaque) {
					return true
				}
			}
			if memberWrites && !spread && element.Kind != ast.KindOmittedExpression {
				written := checker.Checker_getIndexTypeOfType(ctx.TypeChecker, arrayType, checker.Checker_numberType(ctx.TypeChecker))
				if checker.IsTupleType(arrayType) {
					if property := ctx.TypeChecker.GetPropertyOfType(arrayType, strconv.Itoa(index)); property != nil {
						written = checker.Checker_getTypeOfSymbol(ctx.TypeChecker, property)
					}
				}
				if assertionMemberWriteMayWiden(ctx, element,
					assertionExpressionType(ctx.TypeChecker, element), written, retainedConst) {
					return true
				}
			}
			if assertionValueMayAffectInference(ctx, element, retainedConst, memberWrites) {
				return true
			}
		}
	case ast.KindConditionalExpression:
		conditional := expression.AsConditionalExpression()
		return assertionValueMayAffectInference(ctx, conditional.WhenTrue, retainedConst, memberWrites) ||
			assertionValueMayAffectInference(ctx, conditional.WhenFalse, retainedConst, memberWrites)
	case ast.KindBinaryExpression:
		binary := expression.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return assertionValueMayAffectInference(ctx, binary.Left, retainedConst, memberWrites) ||
				assertionValueMayAffectInference(ctx, binary.Right, retainedConst, memberWrites)
		case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
			return assertionValueMayAffectInference(ctx, binary.Right, retainedConst, memberWrites)
		}
	case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		return assertionFunctionMayAffectInference(ctx, expression, true)
	case ast.KindAwaitExpression, ast.KindNonNullExpression:
		return assertionValueMayAffectInference(ctx, expression.Expression(), retainedConst, memberWrites)
	}
	return false
}

func assertionIsInDestructuringDeclaration(node *ast.Node) bool {
	semanticNode := assertionWalkUpParentheses(node)
	parent := semanticNode.Parent
	if !ast.IsVariableDeclaration(parent) || parent.AsVariableDeclaration().Initializer != semanticNode {
		return false
	}
	name := parent.Name()
	return name != nil && (name.Kind == ast.KindObjectBindingPattern || name.Kind == ast.KindArrayBindingPattern)
}

func assertionIsPropertyInProblematicContext(ctx rule.RuleContext, node *ast.Node) bool {
	semanticNode := assertionWalkUpParentheses(node)
	property := semanticNode.Parent
	if !ast.IsPropertyAssignment(property) || property.AsPropertyAssignment().Initializer != semanticNode {
		return false
	}
	objectExpression := property.Parent
	if !ast.IsObjectLiteralExpression(objectExpression) {
		return false
	}
	objectContext := checker.Checker_getContextualType(ctx.TypeChecker, objectExpression, checker.ContextFlagsNone)
	if objectContext != nil && objectContext.IsUnion() {
		propertyContext := checker.Checker_getContextualType(ctx.TypeChecker, node, checker.ContextFlagsNone)
		if propertyContext == nil {
			return true
		}
		propertyContext = ctx.TypeChecker.GetNonNullableType(propertyContext)
		if propertyContext.IsUnion() {
			return true
		}
		uncastType := ctx.TypeChecker.GetTypeAtLocation(node.Expression())
		return !checker.Checker_isTypeAssignableTo(ctx.TypeChecker, uncastType, propertyContext)
	}
	objectParent := assertionWalkUpParentheses(objectExpression).Parent
	if objectParent == nil {
		return false
	}
	if objectParent.Kind == ast.KindSatisfiesExpression {
		return true
	}
	if !ast.IsCallExpression(objectParent) {
		return false
	}
	return assertionWalkUpParentheses(objectParent).Parent != nil &&
		assertionWalkUpParentheses(objectParent).Parent.Kind == ast.KindSatisfiesExpression
}

func assertionContextualType(ctx rule.RuleContext, node *ast.Node) *checker.Type {
	if contextualType := checker.Checker_getContextualType(ctx.TypeChecker, node, checker.ContextFlagsNone); contextualType != nil {
		return contextualType
	}
	semanticNode := assertionWalkUpParentheses(node)
	parent := semanticNode.Parent
	if ast.IsParameterDeclaration(parent) || ast.IsPropertyDeclaration(parent) {
		if contextualType := utils.GetContextualType(ctx.TypeChecker, semanticNode); contextualType != nil {
			return contextualType
		}
	}
	return nil
}

func assertionIsArgumentToOverloadedFunction(ctx rule.RuleContext, node *ast.Node) bool {
	parent, argumentIndex, _ := assertionCallArgument(node)
	callee, kind := assertionCallCallee(parent)
	if callee == nil {
		return false
	}
	calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(callee))
	signatures := checker.Checker_getSignaturesOfType(ctx.TypeChecker, calleeType, kind)
	if len(signatures) <= 1 {
		return false
	}
	parameterTypes := make([]*checker.Type, 0, len(signatures))
	for _, signature := range signatures {
		parameters := checker.Signature_parameters(signature)
		if argumentIndex >= len(parameters) {
			return true
		}
		parameter := parameters[argumentIndex]
		parameterType := checker.Checker_getTypeOfSymbol(ctx.TypeChecker, parameter)
		if parameter.ValueDeclaration() != nil && ast.IsParameterDeclaration(parameter.ValueDeclaration()) &&
			parameter.ValueDeclaration().AsParameterDeclaration().DotDotDotToken != nil {
			if typeArguments := assertionTypeArguments(ctx.TypeChecker, parameterType); len(typeArguments) > 0 {
				parameterType = typeArguments[0]
			}
		}
		parameterTypes = append(parameterTypes, parameterType)
	}
	first := parameterTypes[0]
	allSame := true
	for _, parameterType := range parameterTypes[1:] {
		if !checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, parameterType, first) {
			allSame = false
			break
		}
	}
	if allSame {
		return false
	}
	// Selecting a different overload is harmless only when this is the
	// sole argument and all non-generic candidates accept it and expose
	// the same result. Type predicates can affect later control flow.
	if len(parent.Arguments()) != 1 || ast.SkipParentheses(parent.Arguments()[0]) != node {
		return true
	}
	uncastType := ctx.TypeChecker.GetTypeAtLocation(assertionOriginalExpression(node))
	returnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signatures[0])
	for index, signature := range signatures {
		if len(signature.TypeParameters()) != 0 || signature.ThisParameter() != nil ||
			ctx.TypeChecker.GetTypePredicateOfSignature(signature) != nil ||
			!checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, returnType, checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)) ||
			!checker.Checker_isTypeAssignableTo(ctx.TypeChecker, uncastType, parameterTypes[index]) {
			return true
		}
	}
	return false
}

func assertionGenericsMismatch(ctx rule.RuleContext, uncastType, contextualType *checker.Type) bool {
	for _, property := range ctx.TypeChecker.GetPropertiesOfType(contextualType) {
		propertyType := checker.Checker_getTypeOfSymbol(ctx.TypeChecker, property)
		if !assertionHasGenericSignature(ctx.TypeChecker, propertyType, checker.SignatureKindCall) {
			continue
		}
		uncastProperty := ctx.TypeChecker.GetPropertyOfType(uncastType, property.Name())
		if uncastProperty == nil || !assertionHasGenericSignature(
			ctx.TypeChecker,
			checker.Checker_getTypeOfSymbol(ctx.TypeChecker, uncastProperty),
			checker.SignatureKindCall,
		) {
			return true
		}
	}
	return false
}

func assertionIsEmptyObjectType(typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsNonPrimitive) ||
		(len(typeChecker.GetPropertiesOfType(t)) == 0 &&
			len(utils.GetCallSignatures(typeChecker, t)) == 0 &&
			len(utils.GetConstructSignatures(typeChecker, t)) == 0 &&
			typeChecker.GetStringIndexType(t) == nil &&
			typeChecker.GetNumberIndexType(t) == nil)
}

func assertionHasPhantomTypeArguments(typeChecker *checker.Checker, t *checker.Type) bool {
	return assertionIsEmptyObjectType(typeChecker, t) && len(assertionTypeArguments(typeChecker, t)) > 0
}

func assertionHasPhantomTypeArgumentMismatch(ctx rule.RuleContext, node *ast.Node, uncastType, contextualType *checker.Type) bool {
	if assertionGenericCall(ctx, node) == nil ||
		(!assertionHasPhantomTypeArguments(ctx.TypeChecker, uncastType) &&
			!assertionHasPhantomTypeArguments(ctx.TypeChecker, contextualType)) {
		return false
	}
	uncastArguments := assertionTypeArguments(ctx.TypeChecker, uncastType)
	contextualArguments := assertionTypeArguments(ctx.TypeChecker, contextualType)
	if len(uncastArguments) != len(contextualArguments) {
		return true
	}
	for index, uncastArgument := range uncastArguments {
		if uncastArgument != contextualArguments[index] {
			return true
		}
	}
	return false
}

// Find the nearest argument that can receive contextual types through these
// containers. The final result also identifies a sole inference path, without
// sibling properties, elements, arguments, or callback parameters.
func assertionCallArgument(node *ast.Node) (*ast.Node, int, bool) {
	independent := true
	for current := node; ; current = current.Parent {
		parent := current.Parent
		if parent == nil {
			return nil, 0, false
		}
		switch parent.Kind {
		case ast.KindCallExpression, ast.KindNewExpression:
			for index, argument := range parent.Arguments() {
				if current == argument {
					return parent, index, independent && len(parent.Arguments()) == 1
				}
			}
			return nil, 0, false
		case ast.KindParenthesizedExpression:
		case ast.KindPropertyAssignment:
			if parent.Initializer() != current || ast.IsComputedPropertyName(parent.Name()) {
				return nil, 0, false
			}
		case ast.KindObjectLiteralExpression:
			independent = independent && len(parent.Properties()) == 1
		case ast.KindArrayLiteralExpression:
			independent = independent && len(parent.Elements()) == 1
		case ast.KindArrowFunction:
			if parent.Body() != current {
				return nil, 0, false
			}
			independent = independent && len(parent.Parameters()) == 0
		default:
			return nil, 0, false
		}
	}
}

func assertionExposesBareImportLiteral(ctx rule.RuleContext, node, call *ast.Node) bool {
	if len(call.Arguments()) == 0 || call.Arguments()[0] != node {
		return false
	}
	expr := node.Expression()
	if ast.IsStringLiteralLike(expr) {
		return true
	}
	if ast.IsAssertionExpression(expr) && !ast.IsConstAssertion(expr) &&
		ast.IsStringLiteralLike(expr.Expression()) {
		intermediateType := ctx.TypeChecker.GetTypeAtLocation(expr)
		return utils.IsTypeFlagSet(intermediateType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) &&
			!utils.IsIntrinsicErrorType(intermediateType)
	}
	return false
}

func assertionHasFixedCallContext(ctx rule.RuleContext, node, call *ast.Node, argumentIndex int, castIsAny bool) bool {
	if genericCall := assertionGenericCall(ctx, node); genericCall != nil && genericCall != call {
		return false
	}
	if ast.IsImportCall(call) {
		// TypeScript only resolves static module specifiers syntactically when
		// arg 0 is a bare string-literal-like node; skip only when removing the
		// assertion (or an any/unknown bridge) would expose one directly as
		// arg 0 without retained parentheses or `as const`. Extra arguments
		// (index >= 2) receive an implicit `any` contextual type in tsgo,
		// whereas ESTree models ImportExpression separately from CallExpression.
		if argumentIndex >= 2 {
			return false
		}
		if argumentIndex == 0 && assertionExposesBareImportLiteral(ctx, node, call) {
			return false
		}
		return true
	}
	callee, kind := assertionCallCallee(call)
	if callee == nil {
		return false
	}
	calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(callee))
	if utils.IsTypeAnyType(calleeType) {
		return true
	}
	signatures := checker.Checker_getSignaturesOfType(ctx.TypeChecker, calleeType, kind)
	if len(signatures) == 0 {
		return false
	}
	for _, signature := range signatures {
		// Predicates and this parameters can propagate an argument's inferred
		// type even when the call's result is discarded.
		if signature.ThisParameter() != nil || ctx.TypeChecker.GetTypePredicateOfSignature(signature) != nil {
			return false
		}
		if len(signature.TypeParameters()) == 0 || call.TypeArguments() != nil {
			continue
		}
		argumentCall, _, independent := assertionCallArgument(node)
		original := assertionOriginalExpression(node)
		if castIsAny || len(signatures) != 1 || argumentCall != call || !independent ||
			ast.IsTemplateExpression(original) ||
			!ast.IsExpressionStatement(assertionWalkUpParentheses(call).Parent) ||
			utils.IsTypeFlagSetWithUnion(ctx.TypeChecker.GetTypeAtLocation(original), checker.TypeFlagsEnumLike) ||
			(!assertionIsConceptuallyLiteral(original) && !ast.IsPropertyAssignment(assertionWalkUpParentheses(node).Parent)) {
			return false
		}
	}
	if len(signatures) > 1 {
		argumentCall, _, _ := assertionCallArgument(node)
		return argumentCall == call && !assertionIsArgumentToOverloadedFunction(ctx, node)
	}
	return true
}

func assertionHasFixedDeclarationContext(ctx rule.RuleContext, node, value, declaration *ast.Node) bool {
	if declaration.Initializer() != value || declaration.Type() == nil {
		return false
	}
	declaredType := checker.Checker_getTypeFromTypeNode(ctx.TypeChecker, declaration.Type())
	if !declaredType.IsUnion() {
		return true
	}
	property := assertionWalkUpParentheses(node).Parent
	if !ast.IsPropertyAssignment(property) || property.Parent != value || !ast.IsObjectLiteralExpression(value) {
		return false
	}
	// An assertion is not a discriminant value in the compiler. A single
	// constituent here was therefore selected by other, unchanged members.
	selected := checker.Checker_getApparentTypeOfContextualType(ctx.TypeChecker, value, checker.ContextFlagsNone)
	return selected != nil && !selected.IsUnion() && slices.Contains(declaredType.Types(), selected)
}

// Contextual assignability is only a removal proof at a type boundary. In
// particular, a contextual callback return type can still participate in the
// inference of its caller, including through a block-bodied return statement.
func assertionHasStableContext(ctx rule.RuleContext, node *ast.Node, castType *checker.Type, castIsAny bool) bool {
	original := assertionOriginalExpression(node)
	if ast.IsTemplateExpression(original) {
		// A template keeps its type when the receiving context supplies the
		// same type. The boundary checks below establish its independence.
		contextual := assertionContextualType(ctx, node)
		if contextual == nil ||
			!checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, contextual, castType) {
			return false
		}
	}
	if (!castIsAny && ast.IsArrayLiteralExpression(original)) ||
		assertionIsInDestructuringDeclaration(node) || assertionIsPropertyInProblematicContext(ctx, node) {
		return false
	}
	for current := assertionWalkUpParentheses(node); current.Parent != nil; {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindPropertyAssignment:
			if parent.Initializer() != current || ast.IsComputedPropertyName(parent.Name()) {
				return false
			}
		case ast.KindObjectLiteralExpression:
			contextual := checker.Checker_getContextualType(ctx.TypeChecker, parent, checker.ContextFlagsNone)
			if contextual != nil && contextual.IsUnion() {
				selected := checker.Checker_getApparentTypeOfContextualType(ctx.TypeChecker, parent, checker.ContextFlagsNone)
				if selected == nil || selected.IsUnion() {
					return false
				}
			}
		case ast.KindArrayLiteralExpression:
		case ast.KindConditionalExpression:
			if parent.AsConditionalExpression().Condition == current {
				return false
			}
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			if binary.OperatorToken.Kind == ast.KindEqualsToken && binary.Right == current {
				// Assignment flow only preserves a non-union declared type. The
				// assignment's own value must not feed another inference.
				if !ast.IsExpressionStatement(assertionWalkUpParentheses(parent).Parent) {
					return false
				}
				symbol := ctx.TypeChecker.GetSymbolAtLocation(binary.Left)
				if symbol == nil {
					return false
				}
				target := checker.Checker_getTypeOfSymbol(ctx.TypeChecker, symbol)
				return !target.IsUnion() && !utils.IsTypeAnyType(target)
			}
			if castIsAny || !ast.IsLogicalOrCoalescingBinaryExpression(parent) {
				return false
			}
			// A left operand also controls flow in the right operand. A literal
			// has no references whose narrowed types could change.
			if binary.Left == current && !ast.IsLiteralExpression(binary.Right) &&
				binary.Right.Kind != ast.KindNullKeyword && binary.Right.Kind != ast.KindTrueKeyword && binary.Right.Kind != ast.KindFalseKeyword {
				return false
			}
		case ast.KindVariableDeclaration, ast.KindParameter, ast.KindPropertyDeclaration:
			return assertionHasFixedDeclarationContext(ctx, node, current, parent)
		case ast.KindArrowFunction:
			if parent.Body() != current {
				return false
			}
			if parent.Type() != nil {
				return true
			}
			if len(parent.Parameters()) != 0 {
				return false
			}
		case ast.KindReturnStatement:
			function := ast.GetContainingFunction(parent)
			return function != nil && function.Type() != nil
		case ast.KindCallExpression, ast.KindNewExpression:
			for index, argument := range parent.Arguments() {
				if argument == current {
					return assertionHasFixedCallContext(ctx, node, parent, index, castIsAny)
				}
			}
			return false
		case ast.KindJsxExpression:
			attribute := parent.Parent
			if !ast.IsJsxAttribute(attribute) || attribute.Initializer() != parent {
				return false
			}
			opening := attribute.Parent.Parent
			var tag *ast.Node
			var attributes *ast.Node
			if ast.IsJsxOpeningElement(opening) {
				tag = opening.AsJsxOpeningElement().TagName
				attributes = opening.AsJsxOpeningElement().Attributes
			} else if ast.IsJsxSelfClosingElement(opening) {
				tag = opening.AsJsxSelfClosingElement().TagName
				attributes = opening.AsJsxSelfClosingElement().Attributes
			}
			if !ast.IsIdentifier(tag) || !scanner.IsIntrinsicJsxName(tag.Text()) {
				return false
			}
			props := checker.Checker_getContextualType(ctx.TypeChecker, attributes, checker.ContextFlagsNone)
			return props != nil && !props.IsUnion()
		default:
			return false
		}
		current = assertionWalkUpParentheses(parent)
	}
	return false
}

var NoUnnecessaryTypeAssertionRule = rule.CreateRule(rule.Rule{
	Name:             "no-unnecessary-type-assertion",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := resolveOptions(ctx, options)
		prog := program.FromContext(&ctx)

		sourceText := ctx.SourceFile.Text()
		// Match TrimNodeTextRange's scanner setup while sharing the scanner
		// across diagnostic ranges and synchronously materialized fixes.
		var tokenScanner *scanner.Scanner
		getTokenRange := func(pos int) core.TextRange {
			if tokenScanner == nil {
				tokenScanner = scanner.NewScanner()
			} else {
				tokenScanner.Reset()
			}
			tokenScanner.SetText(sourceText)
			tokenScanner.SetLanguageVariant(ctx.SourceFile.LanguageVariant)
			tokenScanner.ResetPos(pos)
			tokenScanner.Scan()
			return tokenScanner.TokenRange()
		}
		parenthesesForRemoval := func(outer, assertion *ast.Node) (parenthesize, canFix bool) {
			first := getTokenRange(assertion.Expression().Pos())
			lineBreak := tokenScanner.HasPrecedingLineBreak()
			// Other diagnostics may remove surrounding assertions in the same
			// pass. Parentheses protect the source syntax, but TypeScript can
			// elide them while erasing assertions, exposing their comments.
			context := outer
			hasParentheses := false
			start := getTokenRange(context.Pos()).Pos()
			for parent := context.Parent; parent != nil && ast.IsExpression(parent); parent = context.Parent {
				parentStart := getTokenRange(parent.Pos()).Pos()
				if ast.IsParenthesizedExpression(parent) {
					hasParentheses = true
				} else if !ast.IsAssertionExpression(parent) && parentStart != start {
					break
				}
				context = parent
				start = parentStart
			}
			firstText := sourceText[first.Pos():first.End()]
			switch context.Parent.Kind {
			case ast.KindReturnStatement, ast.KindThrowStatement, ast.KindYieldExpression:
				if assertion.Kind != ast.KindTypeAssertionExpression || !lineBreak {
					return false, true
				}
				// TypeScript can preserve line breaks before or inside block
				// comments here. Parenthesizing would change that emitted behavior.
				trivia := core.NewTextRange(assertion.Expression().Pos(), first.Pos())
				lastBlockCommentEnd := trivia.Pos()
				for comment := range utils.GetCommentsInRange(ctx.SourceFile, trivia) {
					if comment.Kind == ast.KindMultiLineCommentTrivia {
						lastBlockCommentEnd = max(lastBlockCommentEnd, comment.End())
					}
				}
				if strings.ContainsFunc(sourceText[trivia.Pos():lastBlockCommentEnd], ecmascript.IsLineTerminator) {
					return false, false
				}
				return !hasParentheses, true
			case ast.KindExpressionStatement:
				if hasParentheses {
					return false, true
				}
				if firstText == "async" {
					next := getTokenRange(first.End())
					return sourceText[next.Pos():next.End()] == "function", true
				}
				return firstText == "{" || firstText == "function" || firstText == "class", true
			case ast.KindArrowFunction:
				return !hasParentheses && context.Parent.Body() == context && firstText == "{", true
			}
			return false, true
		}
		removeAssertion := func(assertion *ast.Node) rule.RuleFix {
			expression := assertion.Expression()
			if assertion.Kind == ast.KindAsExpression {
				asKeywordRange := getTokenRange(expression.End())
				start := ecmascript.SkipTrailingWhitespace(sourceText, expression.End(), asKeywordRange.Pos())
				return rule.RuleFixRemoveRange(asKeywordRange.WithPos(start).WithEnd(assertion.Type().End()))
			}
			return rule.RuleFixRemoveRange(getTokenRange(assertion.Pos()).WithEnd(expression.Pos()))
		}
		buildAssertionFixes := func(outer, bridge *ast.Node) []rule.RuleFix {
			fixes := []rule.RuleFix{removeAssertion(outer)}
			parenthesize, canFix := parenthesesForRemoval(outer, outer)
			if !canFix {
				return nil
			}
			if bridge != nil {
				fixes = append(fixes, removeAssertion(bridge))
				innerParentheses, canFix := parenthesesForRemoval(outer, bridge)
				if !canFix {
					return nil
				}
				// Parentheses around the bridge survive the range edits and
				// protect the fixed source syntax, but not the original emission.
				if outer.Expression() == bridge {
					parenthesize = parenthesize || innerParentheses
				}
			}
			if parenthesize {
				fixes = append(fixes,
					rule.RuleFixInsertBefore(ctx.SourceFile, outer, "("),
					rule.RuleFixInsertAfter(outer, ")"),
				)
			}
			return fixes
		}

		compilerOptions := prog.Options()
		isStrictNullChecks := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.StrictNullChecks,
		)

		/**
		 * Returns true if there's a chance the variable has been used before a value has been assigned to it
		 */
		isPossiblyUsedBeforeAssigned := func(
			node *ast.Node,
			declaration *ast.Declaration,
			constrainedType *checker.Type,
		) bool {
			if declaration == nil {
				// don't know what the declaration is for some reason, so just assume the worst
				return true
			}
			// non-strict mode doesn't care about used before assigned errors
			if !isStrictNullChecks {
				return false
			}
			// ignore class properties as they are compile time guarded
			// also ignore function arguments as they can't be used before defined
			if !ast.IsVariableDeclaration(declaration) {
				return false
			}

			decl := declaration.AsVariableDeclaration()

			// For var declarations, we need to check whether the node
			// is actually in a descendant of its declaration or not. If not,
			// it may be used before defined.

			// eg
			// if (Math.random() < 0.5) {
			//     var x: number  = 2;
			// } else {
			//     x!.toFixed();
			// }
			if ast.IsVariableDeclarationList(declaration.Parent) &&
				// var
				declaration.Parent.Flags == ast.NodeFlagsNone {
				// If they are not in the same file it will not exist.
				// This situation must not occur using before defined.
				declaratorScope := ast.GetEnclosingBlockScopeContainer(declaration)
				scope := ast.GetEnclosingBlockScopeContainer(node)

				parentScope := declaratorScope
				for {
					parentScope = ast.GetEnclosingBlockScopeContainer(parentScope)
					if parentScope == nil {
						break
					}
					if parentScope == scope {
						return true
					}
				}
			}

			if
			// is it `const x: number`
			decl.Initializer == nil &&
				decl.ExclamationToken == nil &&
				decl.Type != nil {
				// check if the defined variable type has changed since assignment
				declarationType := checker.Checker_getTypeFromTypeNode(ctx.TypeChecker, declaration.Type())
				if constrainedType == nil {
					constrainedType = utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node)
				}
				if declarationType == constrainedType &&
					// `declare`s are never narrowed, so never skip them
					(!ast.IsVariableDeclarationList(declaration.Parent) || !ast.IsVariableStatement(declaration.Parent.Parent) || !utils.IncludesModifier(declaration.Parent.Parent.AsVariableStatement(), ast.KindDeclareKeyword)) {
					// possibly used before assigned, so just skip it
					// better to false negative and skip it, than false positive and fix to compile erroring code
					//
					// no better way to figure this out right now
					// https://github.com/Microsoft/TypeScript/issues/31124
					return true
				}
			}

			return false
		}

		type identifierInfo struct {
			declaration     *ast.Declaration
			constrainedType *checker.Type
			typeFlags       checker.TypeFlags
		}
		var identifierInfoCache map[*ast.Symbol]identifierInfo
		getIdentifierInfo := func(node *ast.Node) (identifierInfo, bool) {
			symbol := ctx.TypeChecker.GetSymbolAtLocation(node)
			if symbol == nil {
				return identifierInfo{}, false
			}
			if info, ok := identifierInfoCache[symbol]; ok {
				return info, true
			}

			info := identifierInfo{}
			if len(symbol.Declarations()) > 0 {
				info.declaration = symbol.Declarations()[0]
			}
			declaredType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(symbol, nil)
			if declaredType != nil {
				info.constrainedType = declaredType
				if constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, declaredType); constraint != nil {
					info.constrainedType = constraint
				}
				info.typeFlags = getUnionTypeFlags(info.constrainedType)
			}
			if identifierInfoCache == nil {
				identifierInfoCache = make(map[*ast.Symbol]identifierInfo)
			}
			identifierInfoCache[symbol] = info
			return info, true
		}

		checkerCache := ctx.CheckerCache()

		var containsAnyCache map[*checker.Type]bool
		containsAny := func(t *checker.Type) bool {
			if t == nil {
				return false
			}
			if utils.IsTypeAnyType(t) {
				return true
			}
			flags := checker.Type_flags(t)
			if flags&checker.TypeFlagsStructuredType == 0 && checker.Type_alias(t) == nil &&
				flags&(checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull|checker.TypeFlagsNever|checker.TypeFlagsUnknown) != 0 {
				return false
			}
			if checkerCache != nil {
				cf := checkerCache.TypeFlags(t)
				if cf&rule.TypeFlagAssertContainsAnyKnown != 0 {
					return cf&rule.TypeFlagAssertContainsAnyValue != 0
				}
				res := assertionTypeContainsAny(ctx.TypeChecker, t)
				val := rule.TypeFlagAssertContainsAnyKnown
				if res {
					val |= rule.TypeFlagAssertContainsAnyValue
				}
				checkerCache.SetTypeFlags(t, rule.TypeFlagAssertContainsAnyKnown|rule.TypeFlagAssertContainsAnyValue, val)
				return res
			}
			if containsAnyCache != nil {
				if cached, ok := containsAnyCache[t]; ok {
					return cached
				}
			}
			res := assertionTypeContainsAny(ctx.TypeChecker, t)
			if containsAnyCache == nil {
				containsAnyCache = make(map[*checker.Type]bool, 8)
			}
			containsAnyCache[t] = res
			return res
		}

		var containsTypeVarCache map[*checker.Type]bool
		containsTypeVariable := func(t *checker.Type) bool {
			if t == nil {
				return false
			}
			flags := checker.Type_flags(t)
			if flags&(checker.TypeFlagsTypeVariable|checker.TypeFlagsIndex) != 0 {
				return true
			}
			if flags&checker.TypeFlagsStructuredType == 0 && checker.Type_alias(t) == nil &&
				flags&(checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull|checker.TypeFlagsNever|checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
				return false
			}
			if checkerCache != nil {
				cf := checkerCache.TypeFlags(t)
				if cf&rule.TypeFlagAssertContainsTypeVarKnown != 0 {
					return cf&rule.TypeFlagAssertContainsTypeVarValue != 0
				}
				res := assertionTypeContainsTypeVariable(ctx.TypeChecker, t)
				val := rule.TypeFlagAssertContainsTypeVarKnown
				if res {
					val |= rule.TypeFlagAssertContainsTypeVarValue
				}
				checkerCache.SetTypeFlags(t, rule.TypeFlagAssertContainsTypeVarKnown|rule.TypeFlagAssertContainsTypeVarValue, val)
				return res
			}
			if containsTypeVarCache != nil {
				if cached, ok := containsTypeVarCache[t]; ok {
					return cached
				}
			}
			res := assertionTypeContainsTypeVariable(ctx.TypeChecker, t)
			if containsTypeVarCache == nil {
				containsTypeVarCache = make(map[*checker.Type]bool, 8)
			}
			containsTypeVarCache[t] = res
			return res
		}

		isSyntacticLiteralForConstAssertion := func(node *ast.Node) bool {
			if node.Flags&ast.NodeFlagsInWithStatement != 0 || ast.IsInJSFile(node) || !ast.IsConstTypeReference(node.Type()) {
				return false
			}
			expr := ast.SkipParentheses(node.Expression())
			if expr == nil {
				return false
			}
			switch expr.Kind {
			case ast.KindStringLiteral,
				ast.KindNoSubstitutionTemplateLiteral,
				ast.KindNumericLiteral,
				ast.KindBigIntLiteral,
				ast.KindTrueKeyword,
				ast.KindFalseKeyword:
				return true
			case ast.KindPrefixUnaryExpression:
				unary := expr.AsPrefixUnaryExpression()
				return unary.Operator == ast.KindMinusToken &&
					unary.Operand != nil &&
					(unary.Operand.Kind == ast.KindNumericLiteral || unary.Operand.Kind == ast.KindBigIntLiteral)
			}
			return false
		}

		isConstAssertion := func(node *ast.Node) bool {
			if !ast.IsTypeReferenceNode(node) {
				return false
			}
			typeName := node.AsTypeReferenceNode().TypeName
			return ast.IsIdentifier(typeName) && typeName.Text() == "const"
		}

		isImplicitlyNarrowedLiteralDeclaration := func(node *ast.Node) bool {
			expression := ast.SkipParentheses(node.Expression())
			/**
			 * Even on `const` variable declarations, template literals with expressions can sometimes be widened without a type assertion.
			 * @see https://github.com/typescript-eslint/typescript-eslint/issues/8737
			 */
			if ast.IsTemplateExpression(expression) {
				return false
			}

			semanticNode := assertionWalkUpParentheses(node)
			parent := semanticNode.Parent
			// TypeScript's getWidenedLiteralTypeForInitializer suppresses widening for
			// all constant declarations (`const`, `using`, `await using`) and readonly
			// properties.
			return (ast.IsVariableDeclaration(parent) && parent.Parent != nil && ast.IsVariableDeclarationList(parent.Parent) && ast.IsVarConstLike(parent.Parent)) ||
				(ast.IsPropertyDeclaration(parent) && parent.ModifierFlags()&ast.ModifierFlagsReadonly != 0)

		}

		areUnionPartsEquivalentIgnoringUndefined := func(uncast, cast *checker.Type) bool {
			uncastParts := utils.Set[*checker.Type]{}
			for _, part := range utils.UnionTypeParts(uncast) {
				if !utils.IsTypeFlagSet(part, checker.TypeFlagsUndefined) {
					uncastParts.Add(part)
				}
			}
			castPartsCount := 0
			for _, part := range utils.UnionTypeParts(cast) {
				if !utils.IsTypeFlagSet(part, checker.TypeFlagsUndefined) {
					if !uncastParts.Has(part) {
						return false
					}
					castPartsCount++
				}
			}
			return uncastParts.Len() == castPartsCount
		}

		isTypeUnchanged := func(node, expression *ast.Node, uncast, cast *checker.Type) bool {
			if assertionHasExplicitLiteralType(ctx, node, cast) {
				return checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, uncast, cast)
			}
			// Fresh literals can be identical to an asserted regular type
			// while widening differently in later assignments or arrays.
			if !assertionPreservesWidening(ctx.TypeChecker, uncast, cast) {
				return false
			}
			// Unannotated const variable statements and static readonly fields
			// calling global Symbol()/Symbol.for() infer a `unique symbol` once
			// the assertion is removed.
			if utils.IsTypeFlagSet(uncast, checker.TypeFlagsESSymbol) &&
				assertionIsValidUniqueSymbolDeclaration(node) &&
				assertionIsGlobalSymbolCall(ctx, prog, expression) {
				return false
			}
			if uncast == cast {
				return true
			}

			// Fast-reject clearly distinct types before expensive type-graph
			// walks (`assertionTypeContainsAny`, `assertionTypeContainsTypeVariable`).
			if cast.IsIntersection() && !uncast.IsIntersection() {
				castParts := cast.Types()
				if !utils.IsTypeParameter(uncast) || len(castParts) != 2 {
					return false
				}
				var otherPart *checker.Type
				if castParts[0] == uncast {
					otherPart = castParts[1]
				} else if castParts[1] == uncast {
					otherPart = castParts[0]
				}
				if otherPart == nil || !assertionIsEmptyObjectType(ctx.TypeChecker, otherPart) ||
					containsTypeVariable(otherPart) {
					return false
				}
				constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, uncast)
				if constraint == nil || utils.IsNullableType(constraint) {
					return false
				}
			} else {
				if !assertionHasSameTypeArguments(ctx.TypeChecker, uncast, cast) {
					return false
				}
				if compilerOptions.ExactOptionalPropertyTypes.IsTrue() &&
					getUnionTypeFlags(uncast)&checker.TypeFlagsUndefined != 0 &&
					getUnionTypeFlags(cast)&checker.TypeFlagsUndefined != 0 {
					if !areUnionPartsEquivalentIgnoringUndefined(uncast, cast) {
						return false
					}
				} else if !checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, uncast, cast) {
					return false
				}
			}

			if ast.SkipTypeParentheses(node.Type()).Kind == ast.KindIntersectionType && containsTypeVariable(cast) {
				return false
			}

			if (utils.IsTypeFlagSetWithUnion(uncast, checker.TypeFlagsNonPrimitive) && !utils.IsTypeFlagSetWithUnion(cast, checker.TypeFlagsNonPrimitive)) ||
				assertionHasIndexSignature(ctx.TypeChecker, uncast) != assertionHasIndexSignature(ctx.TypeChecker, cast) ||
				containsAny(uncast) ||
				containsAny(cast) ||
				(containsTypeVariable(cast) && !containsTypeVariable(uncast)) {
				return false
			}

			expression = ast.SkipParentheses(expression)
			if assertionIsConceptuallyLiteral(expression) {
				shouldPreserveAssertion := !ast.IsObjectLiteralExpression(expression) || len(expression.Properties()) == 0
				if !shouldPreserveAssertion {
					for _, property := range ctx.TypeChecker.GetPropertiesOfType(cast) {
						if assertionIsTypeLiteral(checker.Checker_getTypeOfSymbol(ctx.TypeChecker, property)) {
							shouldPreserveAssertion = true
							break
						}
					}
				}
				if shouldPreserveAssertion {
					return false
				}
			}

			return true
		}

		getUncastType := func(node *ast.Node) *checker.Type {
			expression := ast.SkipParentheses(node.Expression())
			if ast.IsCallExpression(expression) {
				callee := ast.SkipParentheses(expression.Expression())
				if ast.IsArrowFunction(callee) || ast.IsFunctionExpression(callee) {
					signature := ctx.TypeChecker.GetResolvedSignature(expression)
					if signature == nil {
						if signatures := utils.GetCallSignatures(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(callee)); len(signatures) > 0 {
							signature = signatures[0]
						}
					}
					if signature != nil {
						returnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)
						if assertionFunctionInfersVoidWithoutContext(callee) && utils.IsTypeFlagSet(returnType, checker.TypeFlagsUndefined) {
							return ctx.TypeChecker.GetVoidType()
						}
						if len(signature.TypeParameters()) == 0 {
							return returnType
						}
					}
				}
			}
			return assertionExpressionType(ctx.TypeChecker, node.Expression())
		}

		checkTypeAssertion := func(node *ast.Node) {
			typeNode := node.Type()
			if len(opts.TypesToIgnore) > 0 {
				ignoredType := typeNode
				// ESTree omits parentheses around the type annotation's text.
				if ignoredType.Kind == ast.KindParenthesizedType {
					ignoredType = ast.SkipTypeParentheses(ignoredType)
				}
				if slices.Contains(opts.TypesToIgnore, utils.TrimmedNodeText(ctx.SourceFile, ignoredType)) {
					return
				}
			}

			typeAnnotationIsConstAssertion := isConstAssertion(typeNode)
			if !opts.CheckLiteralConstAssertions && typeAnnotationIsConstAssertion && isSyntacticLiteralForConstAssertion(node) {
				return
			}

			castType := ctx.TypeChecker.GetTypeAtLocation(node)
			castTypeIsLiteral := assertionIsTypeLiteral(castType)
			if !opts.CheckLiteralConstAssertions && castTypeIsLiteral && typeAnnotationIsConstAssertion {
				return
			}

			expression := node.Expression()
			uncastType := getUncastType(node)
			canRemove := func(originalExpression *ast.Node, originalType *checker.Type, memberWrites bool) bool {
				return !assertionValueMayAffectInference(ctx, originalExpression, false, memberWrites) &&
					(assertionPreservesWidening(ctx.TypeChecker, originalType, castType) ||
						checker.Checker_getContextualType(ctx.TypeChecker, node, checker.ContextFlagsNone) != nil)
			}
			reportAssertion := func(msg rule.RuleMessage) {
				ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), msg, func() []rule.RuleFix {
					return buildAssertionFixes(node, nil)
				})
			}
			innerExpression := ast.SkipParentheses(expression)
			isDoubleAssertionCandidate := ast.IsAssertionExpression(innerExpression) && !ast.IsConstAssertion(innerExpression)
			reportDoubleAssertionIfUnnecessary := func(contextualType *checker.Type) {
				if !isDoubleAssertionCandidate {
					return
				}
				intermediateType := ctx.TypeChecker.GetTypeAtLocation(innerExpression)
				if !utils.IsTypeFlagSet(intermediateType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) || utils.IsIntrinsicErrorType(intermediateType) {
					return
				}
				// Only consume this bridge. Earlier assertions, especially as const,
				// must remain in the expression used by both the proof and the fix.
				retainedExpression := innerExpression.Expression()
				retainedType := assertionExpressionType(ctx.TypeChecker, retainedExpression)
				msg := rule.RuleMessage{}
				if isTypeUnchanged(node, retainedExpression, retainedType, castType) && !utils.IsTypeAnyType(castType) &&
					canRemove(retainedExpression, retainedType, true) {
					msg = buildUnnecessaryAssertionMessage()
				} else if contextualType != nil &&
					checker.Checker_isTypeAssignableTo(ctx.TypeChecker, retainedType, contextualType) &&
					!containsAny(retainedType) &&
					!containsAny(contextualType) &&
					canRemove(retainedExpression, retainedType, false) {
					msg = buildContextuallyUnnecessaryMessage()
				}
				if msg.Id == "" {
					return
				}
				ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), msg, func() []rule.RuleFix {
					return buildAssertionFixes(node, innerExpression)
				})
			}

			typeIsUnchanged := isTypeUnchanged(node, expression, uncastType, castType)
			wouldSameTypeBeInferred := !typeAnnotationIsConstAssertion
			if castTypeIsLiteral {
				wouldSameTypeBeInferred = assertionHasExplicitLiteralType(ctx, node, castType) || isImplicitlyNarrowedLiteralDeclaration(node)
			}
			if typeIsUnchanged && wouldSameTypeBeInferred {
				if canRemove(expression, uncastType, true) {
					reportAssertion(buildUnnecessaryAssertionMessage())
					return
				}
				if assertionShouldSuggestExplicitTypeArguments(ctx, expression) {
					ctx.ReportRange(getTokenRange(node.Pos()).WithEnd(node.End()), buildContextuallyInferredTypeArgumentsMessage())
					return
				}
			}

			// Neither the direct contextual check nor double-assertion bridge
			// removal can fire for `as const` or `any`-typed operands unless an
			// inner non-const assertion is present.
			uncastIsAny := utils.IsTypeAnyType(uncastType)
			if !isDoubleAssertionCandidate && (typeAnnotationIsConstAssertion || uncastIsAny) {
				return
			}

			semanticNode := assertionWalkUpParentheses(node)
			parent := semanticNode.Parent
			castIsAny := utils.IsTypeFlagSet(castType, checker.TypeFlagsAny)
			var contextualType *checker.Type
			if assertionHasStableContext(ctx, node, castType, castIsAny) {
				contextualType = assertionContextualType(ctx, node)
			}
			if contextualType != nil && !typeAnnotationIsConstAssertion && !uncastIsAny {
				isNullishLiteralToUnion := castType.IsUnion() && (innerExpression.Kind == ast.KindNullKeyword ||
					(ast.IsIdentifier(innerExpression) && innerExpression.Text() == "undefined"))
				contextualTypeIsAny := utils.IsTypeAnyType(contextualType)
				if !isNullishLiteralToUnion &&
					(contextualTypeIsAny || checker.Checker_isTypeAssignableTo(ctx.TypeChecker, uncastType, contextualType)) {
					anyInvolvedInContextualCheck := false
					if contextualTypeIsAny {
						_, isCallArgument := assertionArgumentIndex(parent, node)
						anyInvolvedInContextualCheck = isCallArgument && !containsAny(castType)
					} else {
						anyInvolvedInContextualCheck = !containsAny(contextualType)
					}
					if anyInvolvedInContextualCheck &&
						!containsAny(uncastType) &&
						!assertionHasPhantomTypeArgumentMismatch(ctx, node, uncastType, contextualType) &&
						(castIsAny || !assertionGenericsMismatch(ctx, uncastType, contextualType)) &&
						canRemove(expression, uncastType, false) {
						reportAssertion(buildContextuallyUnnecessaryMessage())
						return
					}
				}
			}
			reportDoubleAssertionIfUnnecessary(contextualType)
		}

		return rule.RuleListeners{
			ast.KindAsExpression:            checkTypeAssertion,
			ast.KindTypeAssertionExpression: checkTypeAssertion,

			ast.KindNonNullExpression: func(node *ast.Node) {
				expression := node.Expression()

				buildRemoveExclamationFix := func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixRemoveRange(getTokenRange(expression.End()))}
				}

				if ast.IsAssignmentExpression(node.Parent, true) {
					if node.Parent.AsBinaryExpression().Left == node {
						ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), buildContextuallyUnnecessaryMessage(), buildRemoveExclamationFix)
					}
					// for all other = assignments we ignore non-null checks
					// this is because non-null assertions can change the type-flow of the code
					// so whilst they might be unnecessary for the assignment - they are necessary
					// for following code
					return
				}

				var (
					expressionIdentifierInfo identifierInfo
					hasIdentifierInfo        bool
				)
				if ast.IsIdentifier(expression) {
					expressionIdentifierInfo, hasIdentifierInfo = getIdentifierInfo(expression)
					// The checker assumes an identifier below a non-null expression is
					// initialized, and flow analysis can only preserve or narrow its
					// declared constrained type. A declared non-nullish type therefore
					// cannot become nullish at this location.
					if hasIdentifierInfo &&
						expressionIdentifierInfo.declaration != nil &&
						expressionIdentifierInfo.constrainedType != nil &&
						expressionIdentifierInfo.typeFlags&nullableTypeFlags == 0 {
						if isPossiblyUsedBeforeAssigned(expression, expressionIdentifierInfo.declaration, nil) {
							return
						}
						ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), buildUnnecessaryAssertionMessage(), buildRemoveExclamationFix)
						return
					}
				}

				actualType := ctx.TypeChecker.GetTypeAtLocation(expression)
				constrainedType := actualType
				if constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, actualType); constraint != nil {
					constrainedType = constraint
				}
				actualTypeIsNullable := utils.IsNullableType(actualType)
				constrainedTypeIsNullable := actualTypeIsNullable
				if constrainedType != actualType {
					constrainedTypeIsNullable = utils.IsNullableType(constrainedType)
				}

				if !constrainedTypeIsNullable && !actualTypeIsNullable {
					if ast.IsIdentifier(expression) {
						declaration := expressionIdentifierInfo.declaration
						if !hasIdentifierInfo {
							declaration = utils.GetDeclaration(ctx.TypeChecker, expression)
						}
						if isPossiblyUsedBeforeAssigned(expression, declaration, constrainedType) {
							return
						}
					}
					ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), buildUnnecessaryAssertionMessage(), buildRemoveExclamationFix)
				} else {
					// we know it's a nullable type
					// so figure out if the variable is used in a place that accepts nullable types
					if constrainedType != actualType {
						return
					}
					contextualType := utils.GetContextualType(ctx.TypeChecker, node)
					if contextualType != nil {
						tFlags := getUnionTypeFlags(constrainedType)
						contextualFlags := getUnionTypeFlags(contextualType)

						if tFlags&checker.TypeFlagsUnknown != 0 && contextualFlags&checker.TypeFlagsUnknown == 0 {
							return
						}

						// in strict mode you can't assign null to undefined, so we have to make sure that
						// the two types share a nullable type
						typeIncludesUndefined := tFlags&checker.TypeFlagsUndefined != 0
						typeIncludesNull := tFlags&checker.TypeFlagsNull != 0
						typeIncludesVoid := tFlags&checker.TypeFlagsVoid != 0

						contextualTypeIncludesUndefined := contextualFlags&checker.TypeFlagsUndefined != 0
						contextualTypeIncludesNull := contextualFlags&checker.TypeFlagsNull != 0
						contextualTypeIncludesVoid := contextualFlags&checker.TypeFlagsVoid != 0

						// make sure that the parent accepts the same types
						// i.e. assigning `string | null | undefined` to `string | undefined` is invalid
						isValidUndefined := !typeIncludesUndefined || contextualTypeIncludesUndefined
						isValidNull := !typeIncludesNull || contextualTypeIncludesNull
						isValidVoid := !typeIncludesVoid || contextualTypeIncludesVoid

						if isValidUndefined && isValidNull && isValidVoid {
							ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), buildContextuallyUnnecessaryMessage(), buildRemoveExclamationFix)
						}
					}
				}
			},
		}
	},
})
