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
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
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

func parseOptions(options []any) NoUnnecessaryTypeAssertionOptions {
	opts := NoUnnecessaryTypeAssertionOptions{
		TypesToIgnore: []string{},
	}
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
	if callNode == nil || (!ast.IsCallExpression(callNode) && !ast.IsNewExpression(callNode)) {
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

const (
	maxAssertionTypeTraversalSteps = 10_000
	maxReturnTypeParamWalkSteps    = 512
)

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

func assertionSignatureReturnMayInferTypeParameters(typeChecker *checker.Checker, signature *checker.Signature) bool {
	typeParams := signature.TypeParameters()
	if len(typeParams) == 0 {
		return false
	}
	returnType := checker.Checker_getReturnTypeOfSignature(typeChecker, signature)
	couldContain := checker.Checker_couldContainTypeVariables(typeChecker)
	if returnType == nil || !couldContain(returnType) {
		return false
	}
	if slices.Contains(typeParams, returnType) {
		return true
	}
	seen := make(map[*checker.Type]bool)
	stack := []*checker.Type{returnType}
	steps := 0
	push := func(t *checker.Type) {
		if t != nil && !seen[t] && couldContain(t) {
			stack = append(stack, t)
		}
	}
	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[t] {
			continue
		}
		steps++
		if steps > maxReturnTypeParamWalkSteps {
			return true
		}
		seen[t] = true
		if slices.Contains(typeParams, t) {
			return true
		}
		if utils.IsTypeParameter(t) {
			// Outer-scope type parameters and polymorphic `this` are not
			// inferred by this call signature.
			continue
		}
		if utils.IsTypeFlagSet(t, checker.TypeFlagsInstantiable) {
			switch {
			case utils.IsTypeFlagSet(t, checker.TypeFlagsIndex):
				push(t.AsIndexType().Target())
			case utils.IsTypeFlagSet(t, checker.TypeFlagsIndexedAccess):
				indexed := t.AsIndexedAccessType()
				push(indexed.ObjectType())
				push(indexed.IndexType())
			case utils.IsTypeFlagSet(t, checker.TypeFlagsTemplateLiteral):
				for _, part := range t.AsTemplateLiteralType().Types() {
					push(part)
				}
			case utils.IsTypeFlagSet(t, checker.TypeFlagsStringMapping):
				push(t.AsStringMappingType().Target())
			case utils.IsTypeFlagSet(t, checker.TypeFlagsSubstitution):
				subst := t.AsSubstitutionType()
				push(subst.BaseType())
				push(subst.SubstConstraint())
			default:
				// Conservatively fail closed on conditional types or other
				// instantiable types whose branches may reference typeParams.
				return true
			}
			continue
		}
		if alias := checker.Type_alias(t); alias != nil {
			for _, arg := range alias.TypeArguments() {
				push(arg)
			}
		}
		if t.IsUnion() || t.IsIntersection() {
			for _, part := range t.Types() {
				push(part)
			}
			continue
		}
		if !utils.IsTypeFlagSet(t, checker.TypeFlagsObject) {
			continue
		}
		objectFlags := checker.Type_objectFlags(t)
		if objectFlags&(checker.ObjectFlagsMapped|
			checker.ObjectFlagsReverseMapped|
			checker.ObjectFlagsObjectRestType|
			checker.ObjectFlagsInstantiationExpressionType) != 0 {
			return true
		}
		if objectFlags&checker.ObjectFlagsReference != 0 {
			refArguments := checker.Checker_getTypeArguments(typeChecker, t)
			if len(refArguments) == 0 {
				return true
			}
			for _, arg := range refArguments {
				push(arg)
			}
			continue
		}
		if objectFlags&checker.ObjectFlagsAnonymous == 0 {
			return true
		}
		for _, prop := range typeChecker.GetPropertiesOfType(t) {
			push(checker.Checker_getTypeOfSymbol(typeChecker, prop))
		}
		for _, info := range checker.Checker_getIndexInfosOfType(typeChecker, t) {
			push(info.KeyType())
			push(info.ValueType())
		}
		for _, sig := range checker.Checker_getSignaturesOfType(typeChecker, t, checker.SignatureKindCall) {
			push(checker.Checker_getReturnTypeOfSignature(typeChecker, sig))
			if thisParam := sig.ThisParameter(); thisParam != nil {
				push(checker.Checker_getTypeOfSymbol(typeChecker, thisParam))
			}
			for _, param := range checker.Signature_parameters(sig) {
				push(checker.Checker_getTypeOfSymbol(typeChecker, param))
			}
			if pred := typeChecker.GetTypePredicateOfSignature(sig); pred != nil {
				push(pred.Type())
			}
		}
		for _, sig := range checker.Checker_getSignaturesOfType(typeChecker, t, checker.SignatureKindConstruct) {
			push(checker.Checker_getReturnTypeOfSignature(typeChecker, sig))
			for _, param := range checker.Signature_parameters(sig) {
				push(checker.Checker_getTypeOfSymbol(typeChecker, param))
			}
		}
	}
	return false
}

func assertionCallArguments(call *ast.Node) ([]*ast.Node, int, bool) {
	if call == nil {
		return nil, 0, false
	}
	switch call.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		if ast.IsNewExpression(call) && call.ArgumentList() == nil {
			return nil, 0, true
		}
		args := call.Arguments()
		for _, arg := range args {
			if arg.Kind == ast.KindSpreadElement {
				return nil, 0, false
			}
		}
		return args, len(args), true
	case ast.KindTaggedTemplateExpression:
		template := call.AsTaggedTemplateExpression().Template
		count := 1
		if ast.IsTemplateExpression(template) && template.AsTemplateExpression().TemplateSpans != nil {
			count += len(template.AsTemplateExpression().TemplateSpans.Nodes)
		}
		return nil, count, true
	default:
		return nil, 0, false
	}
}

func assertionArgumentIsContextIndependent(ctx rule.RuleContext, arg *ast.Node) bool {
	for arg != nil {
		if checker.Checker_isContextSensitive(ctx.TypeChecker, arg) {
			return false
		}
		arg = ast.SkipParentheses(arg)
		if arg == nil {
			return false
		}
		switch arg.Kind {
		case ast.KindObjectLiteralExpression,
			ast.KindArrayLiteralExpression,
			ast.KindTemplateExpression,
			ast.KindFunctionExpression,
			ast.KindArrowFunction:
			return false
		case ast.KindAwaitExpression, ast.KindNonNullExpression:
			arg = arg.Expression()
			continue
		case ast.KindConditionalExpression:
			conditional := arg.AsConditionalExpression()
			return assertionArgumentIsContextIndependent(ctx, conditional.WhenTrue) &&
				assertionArgumentIsContextIndependent(ctx, conditional.WhenFalse)
		case ast.KindBinaryExpression:
			binary := arg.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return assertionArgumentIsContextIndependent(ctx, binary.Left) &&
					assertionArgumentIsContextIndependent(ctx, binary.Right)
			case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				arg = binary.Right
				continue
			}
		}
		return !assertionValueMayAffectInference(ctx, arg, false, false)
	}
	return false
}

func assertionSignatureAcceptsCall(ctx rule.RuleContext, call *ast.Node, signature *checker.Signature) bool {
	args, argCount, knownArity := assertionCallArguments(call)
	if !knownArity {
		return true
	}
	tc := ctx.TypeChecker
	if argCount < checker.Checker_getMinArgumentCount(tc, signature) {
		return false
	}
	if !checker.Checker_hasEffectiveRestParameter(tc, signature) &&
		argCount > checker.Checker_getParameterCount(tc, signature) {
		return false
	}
	for index, arg := range args {
		paramType := checker.Checker_getTypeAtPosition(tc, signature, index)
		if paramType == nil || checker.Checker_couldContainTypeVariables(tc)(paramType) {
			continue
		}
		if !assertionArgumentIsContextIndependent(ctx, arg) {
			continue
		}
		argType := assertionExpressionType(tc, arg)
		if argType == nil {
			continue
		}
		widenedType := tc.GetWidenedLiteralType(argType)
		if !checker.Checker_isTypeAssignableTo(tc, argType, paramType) &&
			!checker.Checker_isTypeAssignableTo(tc, widenedType, paramType) &&
			!checker.Checker_isTypeSubtypeOf(tc, argType, paramType) {
			return false
		}
	}
	return true
}

func assertionRelevantCallSignatures(ctx rule.RuleContext, call *ast.Node, calleeType *checker.Type, kind checker.SignatureKind) []*checker.Signature {
	signatures := checker.Checker_getSignaturesOfType(ctx.TypeChecker, calleeType, kind)
	if len(signatures) <= 1 || call == nil {
		return signatures
	}
	// TypeScript evaluates overloads in two passes (subtype, then assignable)
	// after hoisting literal-specialized candidates, so any compatible
	// candidate—before or after the currently resolved one—can win once the
	// contextual assertion is removed.
	filtered := make([]*checker.Signature, 0, len(signatures))
	for _, signature := range signatures {
		if assertionSignatureAcceptsCall(ctx, call, signature) {
			filtered = append(filtered, signature)
		}
	}
	return filtered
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
	for _, signature := range assertionRelevantCallSignatures(ctx, call, calleeType, kind) {
		if assertionSignatureReturnMayInferTypeParameters(ctx.TypeChecker, signature) {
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
	if call == nil || len(call.TypeArguments()) > 0 {
		return false
	}
	target := assertionResolvedTargetSignature(ctx.TypeChecker.GetResolvedSignature(call))
	if target == nil || len(target.TypeParameters()) == 0 {
		return false
	}
	return assertionSignatureReturnMayInferTypeParameters(ctx.TypeChecker, target)
}

func assertionIsGlobalSymbolCall(ctx rule.RuleContext, expression *ast.Node) bool {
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
	return symbol != nil && utils.IsSymbolFromDefaultLibrary(ctx.Program(), symbol)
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
			parent.Parent.Flags&ast.NodeFlagsConst != 0 &&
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

type assertionFlowContext struct {
	isStatementCondition bool
	isBooleanCondition   bool
	producesBoolean      bool
	returnFn             *ast.Node
	returnStmt           *ast.Node
	returnExpr           *ast.Node
	negated              bool
	compound             bool
	insideComparison     bool
}

func assertionIsBooleanLikeCastType(castType *checker.Type) bool {
	if castType == nil {
		return false
	}
	flags := getUnionTypeFlags(castType)
	return flags&checker.TypeFlagsBooleanLike != 0 &&
		flags&^(checker.TypeFlagsBooleanLike|checker.TypeFlagsUndefined|checker.TypeFlagsNull) == 0
}

// Matches TypeScript's isMatchingReference (flow.go:1597-1648): only chains
// rooted at an identifier, private identifier, `this`, `super`, or meta-property
// can be narrowed by control flow.
func assertionIsNarrowableReference(node *ast.Node) bool {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression, ast.KindSatisfiesExpression,
			ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			node = node.Expression()
		case ast.KindBinaryExpression:
			binary := node.AsBinaryExpression()
			if ast.IsAssignmentExpression(node, false) {
				node = binary.Left
			} else if binary.OperatorToken.Kind == ast.KindCommaToken {
				node = binary.Right
			} else {
				return false
			}
		case ast.KindIdentifier, ast.KindPrivateIdentifier, ast.KindThisKeyword, ast.KindSuperKeyword, ast.KindMetaProperty:
			return true
		default:
			return false
		}
	}
	return false
}

// Matches TypeScript's optionalChainContainsReference (flow.go:1851-1859):
// an optional chain narrows any narrowable reference along its optional receivers.
func assertionOptionalChainContainsNarrowableReference(source *ast.Node) bool {
	for ast.IsOptionalChain(source) {
		source = source.Expression()
		if assertionIsNarrowableReference(source) {
			return true
		}
	}
	return false
}

// Matches TypeScript's narrowType dispatch (flow.go:379-554) for conditions
// and unannotated `const` aliases (flow.go:392 calls narrowType uniformly).
func assertionExpressionCanNarrowInCondition(typeChecker *checker.Checker, expression *ast.Node, depth int) bool {
	if depth > 5 {
		return false
	}
	for expression != nil {
		expression = ast.SkipParentheses(expression)
		if expression == nil {
			return false
		}
		if assertionOptionalChainContainsNarrowableReference(expression) {
			return true
		}
		switch expression.Kind {
		case ast.KindCallExpression:
			if resolved := typeChecker.GetResolvedSignature(expression); resolved != nil {
				if predicate := typeChecker.GetTypePredicateOfSignature(resolved); predicate != nil &&
					(predicate.Kind() == checker.TypePredicateKindIdentifier ||
						predicate.Kind() == checker.TypePredicateKindThis) {
					return true
				}
			}
			callee := expression.Expression()
			if ast.IsPropertyAccessExpression(callee) && ast.IsIdentifier(callee.Name()) &&
				callee.Name().Text() == "hasOwnProperty" && len(expression.Arguments()) == 1 &&
				ast.IsStringLiteralLike(expression.Arguments()[0]) &&
				assertionIsNarrowableReference(callee.Expression()) {
				return true
			}
			return false
		case ast.KindIdentifier:
			symbol := typeChecker.GetSymbolAtLocation(expression)
			if symbol != nil && symbol.ValueDeclaration != nil && ast.IsVariableDeclaration(symbol.ValueDeclaration) {
				decl := symbol.ValueDeclaration
				if decl.Type() == nil && decl.Initializer() != nil &&
					ast.IsVariableDeclarationList(decl.Parent) && decl.Parent.Flags&ast.NodeFlagsConst != 0 {
					if assertionExpressionCanNarrowInCondition(typeChecker, decl.Initializer(), depth+1) {
						return true
					}
				}
			}
			return true
		case ast.KindThisKeyword, ast.KindSuperKeyword:
			return true
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			return assertionIsNarrowableReference(expression)
		case ast.KindNonNullExpression, ast.KindSatisfiesExpression:
			expression = expression.Expression()
		case ast.KindPrefixUnaryExpression:
			if expression.AsPrefixUnaryExpression().Operator != ast.KindExclamationToken {
				return false
			}
			expression = expression.AsPrefixUnaryExpression().Operand
		case ast.KindBinaryExpression:
			binary := expression.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
				ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
				ast.KindInstanceOfKeyword, ast.KindInKeyword:
				return true
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken:
				return assertionExpressionCanNarrowInCondition(typeChecker, binary.Left, depth) ||
					assertionExpressionCanNarrowInCondition(typeChecker, binary.Right, depth)
			case ast.KindCommaToken, ast.KindEqualsToken, ast.KindBarBarEqualsToken,
				ast.KindAmpersandAmpersandEqualsToken, ast.KindQuestionQuestionEqualsToken:
				expression = binary.Right
			default:
				return false
			}
		case ast.KindConditionalExpression:
			conditional := expression.AsConditionalExpression()
			return assertionExpressionCanNarrowInCondition(typeChecker, conditional.WhenTrue, depth) ||
				assertionExpressionCanNarrowInCondition(typeChecker, conditional.WhenFalse, depth)
		default:
			return false
		}
	}
	return false
}

func assertionConditionFlowContext(typeChecker *checker.Checker, node *ast.Node) assertionFlowContext {
	negated := false
	compound := false
	producesBoolean := false
	insideComparison := false
	for current := assertionWalkUpParentheses(node); current != nil && current.Parent != nil; {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression, ast.KindSatisfiesExpression,
			ast.KindAsExpression, ast.KindTypeAssertionExpression:
			current = parent
		case ast.KindTypeOfExpression:
			compound = true
			insideComparison = true
			current = parent
		case ast.KindPrefixUnaryExpression:
			if parent.AsPrefixUnaryExpression().Operator != ast.KindExclamationToken {
				return assertionFlowContext{}
			}
			negated = !negated
			producesBoolean = true
			current = parent
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken:
				if binary.Left == current {
					return assertionFlowContext{isBooleanCondition: true, producesBoolean: producesBoolean}
				}
				compound = true
				current = parent
			case ast.KindCommaToken, ast.KindEqualsToken, ast.KindBarBarEqualsToken,
				ast.KindAmpersandAmpersandEqualsToken, ast.KindQuestionQuestionEqualsToken:
				if binary.Right != current {
					return assertionFlowContext{}
				}
				current = parent
			case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
				ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken:
				other := ast.SkipParentheses(binary.Right)
				if binary.Right == current {
					other = ast.SkipParentheses(binary.Left)
				}
				producesBoolean = true
				if ast.IsBooleanLiteral(other) {
					// Matches flow.narrowTypeByBooleanComparison: `=== false` or `!== true` flips polarity.
					isNotEq := binary.OperatorToken.Kind == ast.KindExclamationEqualsToken ||
						binary.OperatorToken.Kind == ast.KindExclamationEqualsEqualsToken
					if (other.Kind == ast.KindFalseKeyword) != isNotEq {
						negated = !negated
					}
				} else {
					// Equality/inequality against a non-boolean value (e.g. `!== undefined`,
					// `=== 'a'`) still narrows optional chains, discriminants, and references
					// when the comparison sits in a flow condition or predicate return.
					compound = true
					insideComparison = true
				}
				current = parent
			case ast.KindInstanceOfKeyword:
				if binary.Left != current {
					return assertionFlowContext{}
				}
				producesBoolean = true
				compound = true
				insideComparison = true
				current = parent
			case ast.KindInKeyword:
				if binary.Right != current {
					return assertionFlowContext{}
				}
				producesBoolean = true
				compound = true
				insideComparison = true
				current = parent
			default:
				return assertionFlowContext{}
			}
		case ast.KindConditionalExpression:
			if parent.AsConditionalExpression().Condition == current {
				return assertionFlowContext{isBooleanCondition: true, producesBoolean: producesBoolean}
			}
			compound = true
			current = parent
		case ast.KindIfStatement, ast.KindWhileStatement, ast.KindDoStatement, ast.KindCaseClause:
			if parent.Expression() == current {
				return assertionFlowContext{isStatementCondition: true}
			}
			return assertionFlowContext{}
		case ast.KindForStatement:
			if parent.AsForStatement().Condition == current {
				return assertionFlowContext{isStatementCondition: true}
			}
			return assertionFlowContext{}
		case ast.KindCallExpression:
			resolved := typeChecker.GetResolvedSignature(parent)
			if resolved == nil {
				return assertionFlowContext{}
			}
			predicate := typeChecker.GetTypePredicateOfSignature(resolved)
			if predicate == nil || predicate.Kind() != checker.TypePredicateKindAssertsIdentifier || predicate.Type() != nil {
				return assertionFlowContext{}
			}
			paramIndex := int(predicate.ParameterIndex())
			args := parent.Arguments()
			if paramIndex >= 0 && paramIndex < len(args) && args[paramIndex] == current {
				return assertionFlowContext{isStatementCondition: true}
			}
			return assertionFlowContext{}
		case ast.KindVariableDeclaration:
			if parent.Initializer() == current && parent.Type() == nil &&
				ast.IsVariableDeclarationList(parent.Parent) && parent.Parent.Flags&ast.NodeFlagsConst != 0 {
				return assertionFlowContext{isBooleanCondition: true, producesBoolean: producesBoolean}
			}
			return assertionFlowContext{}
		case ast.KindArrowFunction:
			if parent.Body() == current {
				return assertionFlowContext{
					returnFn:         parent,
					returnExpr:       current,
					negated:          negated,
					compound:         compound,
					insideComparison: insideComparison,
				}
			}
			return assertionFlowContext{}
		case ast.KindReturnStatement:
			if parent.Expression() != current {
				return assertionFlowContext{}
			}
			fn := ast.GetContainingFunction(parent)
			if fn == nil || fn.Body() == nil || !ast.IsBlock(fn.Body()) {
				return assertionFlowContext{}
			}
			var singleReturn *ast.Node
			bailedEarly := ast.ForEachReturnStatement(fn.Body(), func(returnStatement *ast.Node) bool {
				if singleReturn != nil || returnStatement.Expression() == nil {
					return true
				}
				singleReturn = returnStatement
				return false
			})
			if bailedEarly || singleReturn != parent || checker.Checker_functionHasImplicitReturn(typeChecker, fn) {
				return assertionFlowContext{}
			}
			return assertionFlowContext{
				returnFn:         fn,
				returnStmt:       parent,
				returnExpr:       current,
				negated:          negated,
				compound:         compound,
				insideComparison: insideComparison,
			}
		default:
			return assertionFlowContext{}
		}
	}
	return assertionFlowContext{}
}

// Matches TypeScript's checkIfExpressionRefinesAnyParameter (checker.go:20885-20926),
// accounting for outer `!` polarity inversion and compound return wrappers.
func assertionReturnExpressionRefinesParameter(typeChecker *checker.Checker, flowCtx assertionFlowContext, expression *ast.Node) bool {
	fn := flowCtx.returnFn
	if fn == nil || fn.Type() != nil || ast.GetFunctionFlags(fn) != ast.FunctionFlagsNormal {
		return false
	}
	switch fn.Kind {
	case ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
		return false
	}
	returnType := typeChecker.GetTypeAtLocation(flowCtx.returnExpr)
	if returnType == nil || !utils.IsTypeFlagSet(returnType, checker.TypeFlagsBoolean) {
		return false
	}
	unwrapped := ast.SkipParentheses(expression)
	if unwrapped == nil {
		return false
	}
	var antecedent *ast.FlowNode
	if flowData := unwrapped.FlowNodeData(); flowData != nil {
		antecedent = flowData.FlowNode
	}
	if antecedent == nil && flowCtx.returnStmt != nil {
		if flowData := flowCtx.returnStmt.FlowNodeData(); flowData != nil {
			antecedent = flowData.FlowNode
		}
	}
	if antecedent == nil {
		antecedent = &ast.FlowNode{Flags: ast.FlowFlagsStart}
	}
	trueFlag := ast.FlowFlagsTrueCondition
	falseFlag := ast.FlowFlagsFalseCondition
	if flowCtx.negated {
		trueFlag, falseFlag = falseFlag, trueFlag
	}
	trueCondition := &ast.FlowNode{Flags: trueFlag, Node: unwrapped, Antecedent: antecedent}
	falseCondition := &ast.FlowNode{Flags: falseFlag, Node: unwrapped, Antecedent: antecedent}
	for _, param := range fn.Parameters() {
		symbol := param.Symbol()
		if symbol == nil || !ast.IsIdentifier(param.Name()) ||
			param.AsParameterDeclaration().DotDotDotToken != nil ||
			checker.Checker_isSymbolAssigned(typeChecker, symbol) {
			continue
		}
		initType := checker.Checker_getTypeOfSymbol(typeChecker, symbol)
		if initType == nil || utils.IsTypeFlagSet(initType, checker.TypeFlagsBoolean) {
			continue
		}
		if flowCtx.compound {
			if checker.Checker_getFlowTypeOfReferenceEx(typeChecker, param.Name(), initType, initType, fn, trueCondition) != initType ||
				checker.Checker_getFlowTypeOfReferenceEx(typeChecker, param.Name(), initType, initType, fn, falseCondition) != initType {
				return true
			}
			if flowCtx.insideComparison && assertionExpressionCanNarrowInCondition(typeChecker, unwrapped, 0) {
				return true
			}
			continue
		}
		trueType := checker.Checker_getFlowTypeOfReferenceEx(typeChecker, param.Name(), initType, initType, fn, trueCondition)
		if trueType == initType {
			continue
		}
		falseSubtype := checker.Checker_getReducedType(typeChecker,
			checker.Checker_getFlowTypeOfReferenceEx(typeChecker, param.Name(), initType, trueType, fn, falseCondition))
		if utils.IsTypeFlagSet(falseSubtype, checker.TypeFlagsNever) {
			return true
		}
	}
	return false
}

// Matches TypeScript's binder.maybeBindExpressionFlowIfCall, checker.checkCallExpression,
// and flow.getEffectsSignature / getTypeAtFlowCall for statement and comma calls.
func assertionIsStatementFlowCall(typeChecker *checker.Checker, node, expression *ast.Node) bool {
	if !ast.IsCallExpression(expression) {
		return false
	}
	parent := node.Parent
	for parent != nil && ast.IsAssertionExpression(parent) {
		parent = parent.Parent
	}
	if parent == nil {
		return false
	}
	isExprStmt := ast.IsExpressionStatement(parent)
	isComma := ast.IsBinaryExpression(parent) && parent.AsBinaryExpression().OperatorToken.Kind == ast.KindCommaToken
	if !isExprStmt && !isComma {
		return false
	}
	resolved := typeChecker.GetResolvedSignature(expression)
	if resolved == nil {
		return false
	}
	callee := expression.Expression()
	isDotted := callee.Kind != ast.KindSuperKeyword && ast.IsDottedName(callee)
	if isDotted && isExprStmt && ast.IsOptionalChain(expression) {
		// In an expression statement, getEffectsSignature uses getTypeOfDottedName,
		// which yields no call signatures when the callee (or optional chain) is nullable.
		calleeType := typeChecker.GetTypeAtLocation(callee)
		if calleeType == nil || utils.IsNullableType(calleeType) {
			isDotted = false
		}
	}
	if predicate := typeChecker.GetTypePredicateOfSignature(resolved); predicate != nil &&
		(predicate.Kind() == checker.TypePredicateKindAssertsIdentifier ||
			predicate.Kind() == checker.TypePredicateKindAssertsThis) {
		// In an expression statement, a non-optional non-dotted assertion call still
		// triggers TS2776; otherwise dotted flow calls activate narrowing.
		return (isExprStmt && expression.QuestionDotToken() == nil) || isDotted
	}
	return isDotted && utils.IsTypeFlagSet(checker.Checker_getReturnTypeOfSignature(typeChecker, resolved), checker.TypeFlagsNever)
}

func assertionCanAffectControlFlow(typeChecker *checker.Checker, node, expression *ast.Node, castType *checker.Type) bool {
	if assertionIsStatementFlowCall(typeChecker, node, expression) {
		return true
	}
	flowCtx := assertionConditionFlowContext(typeChecker, node)
	if flowCtx.returnFn != nil {
		return assertionReturnExpressionRefinesParameter(typeChecker, flowCtx, expression)
	}
	if flowCtx.isStatementCondition {
		return assertionExpressionCanNarrowInCondition(typeChecker, expression, 0)
	}
	if flowCtx.isBooleanCondition && (flowCtx.producesBoolean || assertionIsBooleanLikeCastType(castType)) {
		return assertionExpressionCanNarrowInCondition(typeChecker, expression, 0)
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
			calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(current.Expression()))
			kind := checker.SignatureKindCall
			if ast.IsNewExpression(current) {
				kind = checker.SignatureKindConstruct
			}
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
					written := ctx.TypeChecker.GetPropertyOfType(objectType, symbol.Name)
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
	if parent == nil {
		return false
	}
	calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(parent.Expression()))
	kind := checker.SignatureKindCall
	if ast.IsNewExpression(parent) {
		kind = checker.SignatureKindConstruct
	}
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
		if parameter.ValueDeclaration != nil && ast.IsParameterDeclaration(parameter.ValueDeclaration) &&
			parameter.ValueDeclaration.AsParameterDeclaration().DotDotDotToken != nil {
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
		uncastProperty := ctx.TypeChecker.GetPropertyOfType(uncastType, property.Name)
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

func assertionHasFixedCallContext(ctx rule.RuleContext, node, call *ast.Node, castIsAny bool) bool {
	if genericCall := assertionGenericCall(ctx, node); genericCall != nil && genericCall != call {
		return false
	}
	calleeType := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(call.Expression()))
	if utils.IsTypeAnyType(calleeType) {
		return true
	}
	kind := checker.SignatureKindCall
	if ast.IsNewExpression(call) {
		kind = checker.SignatureKindConstruct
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
func assertionHasStableContext(ctx rule.RuleContext, node *ast.Node, castIsAny bool) bool {
	original := assertionOriginalExpression(node)
	if ast.IsTemplateExpression(original) {
		// A template keeps its type when the receiving context supplies the
		// same type. The boundary checks below establish its independence.
		contextual := assertionContextualType(ctx, node)
		if contextual == nil ||
			!checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, contextual, ctx.TypeChecker.GetTypeAtLocation(node)) {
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
			for _, argument := range parent.Arguments() {
				if argument == current {
					return assertionHasFixedCallContext(ctx, node, parent, castIsAny)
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
		opts := parseOptions(options)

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

		compilerOptions := ctx.Program().Options()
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
		identifierInfoCache := make(map[*ast.Symbol]identifierInfo)
		getIdentifierInfo := func(node *ast.Node) (identifierInfo, bool) {
			symbol := ctx.TypeChecker.GetSymbolAtLocation(node)
			if symbol == nil {
				return identifierInfo{}, false
			}
			if info, ok := identifierInfoCache[symbol]; ok {
				return info, true
			}

			info := identifierInfo{}
			if len(symbol.Declarations) > 0 {
				info.declaration = symbol.Declarations[0]
			}
			declaredType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(symbol, nil)
			if declaredType != nil {
				info.constrainedType = declaredType
				if constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, declaredType); constraint != nil {
					info.constrainedType = constraint
				}
				info.typeFlags = getUnionTypeFlags(info.constrainedType)
			}
			identifierInfoCache[symbol] = info
			return info, true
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
			return (ast.IsVariableDeclaration(parent) && ast.IsVariableDeclarationList(parent.Parent) && parent.Parent.Flags&ast.NodeFlagsConst != 0) ||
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
				assertionIsGlobalSymbolCall(ctx, expression) {
				return false
			}
			if uncast == cast {
				return true
			}

			if ast.SkipTypeParentheses(node.Type()).Kind == ast.KindIntersectionType && assertionTypeContainsTypeVariable(ctx.TypeChecker, cast) {
				return false
			}

			if (utils.IsTypeFlagSetWithUnion(uncast, checker.TypeFlagsNonPrimitive) && !utils.IsTypeFlagSetWithUnion(cast, checker.TypeFlagsNonPrimitive)) ||
				assertionHasIndexSignature(ctx.TypeChecker, uncast) != assertionHasIndexSignature(ctx.TypeChecker, cast) ||
				assertionTypeContainsAny(ctx.TypeChecker, uncast) ||
				assertionTypeContainsAny(ctx.TypeChecker, cast) ||
				(assertionTypeContainsTypeVariable(ctx.TypeChecker, cast) && !assertionTypeContainsTypeVariable(ctx.TypeChecker, uncast)) {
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

			if cast.IsIntersection() && !uncast.IsIntersection() {
				castParts := cast.Types()
				if utils.IsTypeParameter(uncast) && len(castParts) == 2 {
					var otherPart *checker.Type
					if castParts[0] == uncast {
						otherPart = castParts[1]
					} else if castParts[1] == uncast {
						otherPart = castParts[0]
					}
					if otherPart != nil && assertionIsEmptyObjectType(ctx.TypeChecker, otherPart) &&
						!assertionTypeContainsTypeVariable(ctx.TypeChecker, otherPart) {
						constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, uncast)
						if constraint != nil && !utils.IsNullableType(constraint) {
							return true
						}
					}
				}
				return false
			}

			if !assertionHasSameTypeArguments(ctx.TypeChecker, uncast, cast) {
				return false
			}
			if getUnionTypeFlags(uncast)&checker.TypeFlagsUndefined != 0 &&
				getUnionTypeFlags(cast)&checker.TypeFlagsUndefined != 0 &&
				compilerOptions.ExactOptionalPropertyTypes.IsTrue() {
				return areUnionPartsEquivalentIgnoringUndefined(uncast, cast)
			}

			return checker.Checker_isTypeIdenticalTo(ctx.TypeChecker, uncast, cast)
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

			castType := ctx.TypeChecker.GetTypeAtLocation(node)
			castTypeIsLiteral := assertionIsTypeLiteral(castType)
			typeAnnotationIsConstAssertion := isConstAssertion(typeNode)
			if !opts.CheckLiteralConstAssertions && castTypeIsLiteral && typeAnnotationIsConstAssertion {
				return
			}

			expression := node.Expression()
			uncastType := getUncastType(node)
			canRemove := func(originalExpression *ast.Node, originalType *checker.Type, memberWrites bool) bool {
				if assertionCanAffectControlFlow(ctx.TypeChecker, node, originalExpression, castType) {
					return false
				}
				return !assertionValueMayAffectInference(ctx, originalExpression, false, memberWrites) &&
					(assertionPreservesWidening(ctx.TypeChecker, originalType, castType) ||
						checker.Checker_getContextualType(ctx.TypeChecker, node, checker.ContextFlagsNone) != nil)
			}
			reportAssertion := func(msg rule.RuleMessage) {
				ctx.ReportRangeWithDeferredFixes(getTokenRange(node.Pos()).WithEnd(node.End()), msg, func() []rule.RuleFix {
					return buildAssertionFixes(node, nil)
				})
			}
			reportDoubleAssertionIfUnnecessary := func(contextualType *checker.Type) {
				innerExpression := ast.SkipParentheses(expression)
				if !ast.IsAssertionExpression(innerExpression) || ast.IsConstAssertion(innerExpression) {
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
				} else if contextualType != nil && !assertionTypeContainsAny(ctx.TypeChecker, retainedType) &&
					!assertionTypeContainsAny(ctx.TypeChecker, contextualType) {
					if checker.Checker_isTypeAssignableTo(ctx.TypeChecker, retainedType, contextualType) &&
						canRemove(retainedExpression, retainedType, false) {
						msg = buildContextuallyUnnecessaryMessage()
					}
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
				if !assertionCanAffectControlFlow(ctx.TypeChecker, node, expression, castType) &&
					assertionShouldSuggestExplicitTypeArguments(ctx, expression) {
					ctx.ReportRange(getTokenRange(node.Pos()).WithEnd(node.End()), buildContextuallyInferredTypeArgumentsMessage())
					return
				}
			}

			semanticNode := assertionWalkUpParentheses(node)
			parent := semanticNode.Parent
			castIsAny := utils.IsTypeFlagSet(castType, checker.TypeFlagsAny)
			var contextualType *checker.Type
			if assertionHasStableContext(ctx, node, castIsAny) {
				contextualType = assertionContextualType(ctx, node)
			}
			if contextualType != nil {
				contextualTypeIsAny := utils.IsTypeAnyType(contextualType)
				_, isCallArgument := assertionArgumentIndex(parent, node)
				anyInvolvedInContextualCheck := !assertionTypeContainsAny(ctx.TypeChecker, contextualType)
				if contextualTypeIsAny {
					anyInvolvedInContextualCheck = isCallArgument && !assertionTypeContainsAny(ctx.TypeChecker, castType)
				}

				originalExpression := ast.SkipParentheses(expression)
				isNullishLiteralToUnion := castType.IsUnion() && (originalExpression.Kind == ast.KindNullKeyword ||
					(ast.IsIdentifier(originalExpression) && originalExpression.Text() == "undefined"))
				if !typeAnnotationIsConstAssertion &&
					!assertionTypeContainsAny(ctx.TypeChecker, uncastType) &&
					anyInvolvedInContextualCheck &&
					!assertionHasPhantomTypeArgumentMismatch(ctx, node, uncastType, contextualType) &&
					(castIsAny || !assertionGenericsMismatch(ctx, uncastType, contextualType)) &&
					(contextualTypeIsAny || checker.Checker_isTypeAssignableTo(ctx.TypeChecker, uncastType, contextualType)) &&
					!isNullishLiteralToUnion && canRemove(expression, uncastType, false) {
					reportAssertion(buildContextuallyUnnecessaryMessage())
					return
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

				constrainedType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, expression)
				actualType := ctx.TypeChecker.GetTypeAtLocation(expression)
				constrainedTypeIsNullable := utils.IsNullableType(constrainedType)
				actualTypeIsNullable := utils.IsNullableType(actualType)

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
