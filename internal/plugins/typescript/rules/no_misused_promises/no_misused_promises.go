package no_misused_promises

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_misused_promises.schema.json
var schemaJSON []byte

const (
	globalKindString uint8 = 1 << iota
	globalKindNumber
	globalKindBoolean
	globalKindBigInt
	globalKindRegExp
	globalKindArray
)

const (
	typeClassVoid uint8 = 1 << iota
	typeClassThenable
	typeClassLocationSensitive
)

const (
	argTouched uint8 = 1 << iota
	argVoid
	argThenable
	argSkip
	argCheckedThenable
	argConfirmedThenable
)

func unionParts(t *checker.Type, buf *[1]*checker.Type) []*checker.Type {
	if utils.IsUnionType(t) {
		return t.Types()
	}
	buf[0] = t
	return buf[:]
}

func classToArgMask(class uint8) uint8 {
	if class&typeClassThenable != 0 {
		return argThenable
	}
	if class&typeClassVoid != 0 {
		return argVoid
	}
	return 0
}

func skipParensNoJSDoc(expr *ast.Node) *ast.Node {
	if expr == nil || expr.Kind != ast.KindParenthesizedExpression {
		return expr
	}
	return ast.SkipOuterExpressions(expr, ast.OEKParentheses|ast.OEKExcludeJSDocTypeAssertion)
}

// Keyword and string literal expressions resolve in tsgo without numeric text
// parsing, sub-expression evaluation, anonymous object/template construction,
// or contextual type queries.
func isIntrinsicLiteralExpression(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	expr = skipParensNoJSDoc(expr)
	switch expr.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	default:
		return false
	}
}

// isLocationSensitiveNode mirrors the AST shapes for which tsgo's
// GetTypeOfSymbolAtLocation inspects `location` instead of returning the
// symbol's declared type: identifiers, private identifiers, set-accessor
// declaration names, and write-target element access arguments.
func isLocationSensitiveNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsIdentifier(node) || ast.IsPrivateIdentifier(node) {
		return true
	}
	if node.Parent != nil {
		if ast.IsDeclarationName(node) && ast.IsSetAccessorDeclaration(node.Parent) {
			return true
		}
		if ast.IsElementAccessExpression(node.Parent) &&
			node.Parent.AsElementAccessExpression().ArgumentExpression == node &&
			ast.IsWriteAccess(node.Parent) {
			return true
		}
	}
	return false
}

// syntacticGlobalKinds classifies expressions whose resulting type can only be
// primitive, null/undefined, or (when includeAggregates is true) a non-spread
// object literal, array literal, RegExp literal, or logical/conditional/comma
// combination thereof. It returns the bitmask of global builtin interfaces whose
// augmentation could affect call signatures / `then` lookup, or ok=false otherwise.
func syntacticGlobalKinds(expr *ast.Node, depth int, includeAggregates bool) (uint8, bool) {
	if expr == nil || depth > 8 {
		return 0, false
	}
	expr = skipParensNoJSDoc(expr)
	switch expr.Kind {
	case ast.KindNullKeyword, ast.KindVoidExpression:
		return 0, true
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindTypeOfExpression:
		return globalKindString, true
	case ast.KindNumericLiteral:
		return globalKindNumber, true
	case ast.KindBigIntLiteral:
		return globalKindBigInt, true
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindDeleteExpression:
		return globalKindBoolean, true
	case ast.KindRegularExpressionLiteral:
		return globalKindRegExp, includeAggregates
	case ast.KindArrayLiteralExpression:
		return globalKindArray, includeAggregates
	case ast.KindObjectLiteralExpression:
		if !includeAggregates {
			return 0, false
		}
		// Non-spread object literals always produce an anonymous type with
		// empty call signatures (independent of global Object).
		for _, prop := range expr.Properties() {
			if prop.Kind == ast.KindSpreadAssignment {
				return 0, false
			}
		}
		return 0, true
	case ast.KindPrefixUnaryExpression:
		switch expr.AsPrefixUnaryExpression().Operator {
		case ast.KindExclamationToken:
			return globalKindBoolean, true
		case ast.KindPlusToken:
			return globalKindNumber, true
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return globalKindNumber | globalKindBigInt, true
		}
		return 0, false
	case ast.KindPostfixUnaryExpression:
		return globalKindNumber | globalKindBigInt, true
	case ast.KindBinaryExpression:
		bin := expr.AsBinaryExpression()
		switch bin.OperatorToken.Kind {
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword, ast.KindInKeyword:
			return globalKindBoolean, true
		case ast.KindMinusToken, ast.KindAsteriskToken, ast.KindAsteriskAsteriskToken,
			ast.KindSlashToken, ast.KindPercentToken,
			ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
			ast.KindGreaterThanGreaterThanGreaterThanToken,
			ast.KindAmpersandToken, ast.KindBarToken, ast.KindCaretToken,
			ast.KindMinusEqualsToken, ast.KindAsteriskEqualsToken, ast.KindAsteriskAsteriskEqualsToken,
			ast.KindSlashEqualsToken, ast.KindPercentEqualsToken,
			ast.KindLessThanLessThanEqualsToken, ast.KindGreaterThanGreaterThanEqualsToken,
			ast.KindGreaterThanGreaterThanGreaterThanEqualsToken,
			ast.KindAmpersandEqualsToken, ast.KindBarEqualsToken, ast.KindCaretEqualsToken:
			return globalKindNumber | globalKindBigInt, true
		case ast.KindPlusToken, ast.KindPlusEqualsToken:
			return globalKindNumber | globalKindBigInt | globalKindString, true
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			if !includeAggregates {
				return 0, false
			}
			lk, lok := syntacticGlobalKinds(bin.Left, depth+1, true)
			if !lok {
				return 0, false
			}
			rk, rok := syntacticGlobalKinds(bin.Right, depth+1, true)
			return lk | rk, rok
		case ast.KindCommaToken:
			if !includeAggregates {
				return 0, false
			}
			return syntacticGlobalKinds(bin.Right, depth+1, true)
		}
		return 0, false
	case ast.KindConditionalExpression:
		if !includeAggregates {
			return 0, false
		}
		cond := expr.AsConditionalExpression()
		tk, tok := syntacticGlobalKinds(cond.WhenTrue, depth+1, true)
		if !tok {
			return 0, false
		}
		fk, fok := syntacticGlobalKinds(cond.WhenFalse, depth+1, true)
		return tk | fk, fok
	}
	return 0, false
}

// isCheapNonContextSensitiveExpr identifies simple expression forms whose type
// resolution does not depend on an enclosing contextual type and does not
// eagerly evaluate subtrees or construct anonymous object/array/literal types.
func isCheapNonContextSensitiveExpr(expr *ast.Node, depth int) bool {
	if expr == nil || depth > 8 {
		return false
	}
	expr = skipParensNoJSDoc(expr)
	switch expr.Kind {
	case ast.KindIdentifier, ast.KindThisKeyword:
		return true
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		return !ast.IsConstAssertion(expr) &&
			(isIntrinsicLiteralExpression(expr.Expression()) || isCheapNonContextSensitiveExpr(expr.Expression(), depth+1))
	case ast.KindPropertyAccessExpression:
		return isCheapNonContextSensitiveExpr(expr.Expression(), depth+1)
	case ast.KindElementAccessExpression:
		el := expr.AsElementAccessExpression()
		arg := skipParensNoJSDoc(el.ArgumentExpression)
		return isCheapNonContextSensitiveExpr(el.Expression, depth+1) &&
			(arg != nil && arg.Kind == ast.KindNumericLiteral || isIntrinsicLiteralExpression(arg) || isCheapNonContextSensitiveExpr(arg, depth+1))
	case ast.KindNonNullExpression:
		return isCheapNonContextSensitiveExpr(expr.Expression(), depth+1)
	case ast.KindBinaryExpression:
		bin := expr.AsBinaryExpression()
		switch bin.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return (isIntrinsicLiteralExpression(bin.Left) || isCheapNonContextSensitiveExpr(bin.Left, depth+1)) &&
				(isIntrinsicLiteralExpression(bin.Right) || isCheapNonContextSensitiveExpr(bin.Right, depth+1))
		}
	}
	return false
}

// In TypeScript files, unannotated function declarations, class methods, and
// setters never receive a contextual return type (only function expressions,
// arrow functions, object-literal methods, getters with typed setters, and
// constructors can).
func unannotatedFunctionHasNoContextualReturn(fn *ast.Node) bool {
	if fn.Type() != nil || ast.IsInJSFile(fn) {
		return false
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration, ast.KindSetAccessor:
		return true
	case ast.KindMethodDeclaration:
		return fn.Parent != nil && !ast.IsObjectLiteralExpression(fn.Parent)
	}
	return false
}

func isArrayPredicateName(name string) bool {
	switch name {
	case "every", "filter", "find", "findIndex", "findLast", "findLastIndex", "some":
		return true
	default:
		return false
	}
}

// A syntactic check to see if an annotated type is maybe a function type.
// This is a perf optimization to help avoid requesting types where possible.
func isPossiblyFunctionType(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindConditionalType,
		ast.KindConstructorType,
		ast.KindFunctionType,
		ast.KindImportType,
		ast.KindIndexedAccessType,
		ast.KindInferType,
		ast.KindIntersectionType,
		ast.KindQualifiedName,
		ast.KindThisType,
		ast.KindTypeOperator,
		ast.KindTypeQuery,
		ast.KindTypeReference,
		ast.KindUnionType:
		return true

	case ast.KindTypeLiteral:
		for _, member := range node.AsTypeLiteralNode().Members.Nodes {
			if member.Kind == ast.KindCallSignature || member.Kind == ast.KindConstructSignature {
				return true
			}
		}
		return false

	case ast.KindAbstractKeyword,
		ast.KindAnyKeyword,
		ast.KindArrayType,
		ast.KindAsyncKeyword,
		ast.KindBigIntKeyword,
		ast.KindBooleanKeyword,
		ast.KindDeclareKeyword,
		ast.KindExportKeyword,
		ast.KindIntrinsicKeyword,
		ast.KindLiteralType,
		ast.KindMappedType,
		ast.KindNamedTupleMember,
		ast.KindNeverKeyword,
		ast.KindNullKeyword,
		ast.KindNumberKeyword,
		ast.KindObjectKeyword,
		ast.KindOptionalType,
		ast.KindPrivateKeyword,
		ast.KindProtectedKeyword,
		ast.KindPublicKeyword,
		ast.KindReadonlyKeyword,
		ast.KindRestType,
		ast.KindStaticKeyword,
		ast.KindStringKeyword,
		ast.KindSymbolKeyword,
		ast.KindTemplateLiteralType,
		ast.KindTupleType,
		ast.KindTypePredicate,
		ast.KindUndefinedKeyword,
		ast.KindUnknownKeyword,
		ast.KindVoidKeyword:
		return false
	}
	return false
}

func buildConditionalMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "conditional", Description: "Expected non-Promise value in a boolean conditional."}
}
func buildPredicateMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "predicate", Description: "Expected a non-Promise value to be returned."}
}
func buildSpreadMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "spread", Description: "Expected a non-Promise value to be spread in an object."}
}
func buildVoidReturnArgumentMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "voidReturnArgument", Description: "Promise returned in function argument where a void return was expected."}
}
func buildVoidReturnAttributeMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "voidReturnAttribute", Description: "Promise-returning function provided to attribute where a void return was expected."}
}
func buildVoidReturnInheritedMethodMessage(heritageTypeName string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnInheritedMethod",
		Description: fmt.Sprintf("Promise-returning method provided where a void return was expected by extended/implemented type '%v'.", heritageTypeName),
	}
}
func buildVoidReturnPropertyMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "voidReturnProperty", Description: "Promise-returning function provided to property where a void return was expected."}
}
func buildVoidReturnReturnValueMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "voidReturnReturnValue", Description: "Promise-returning function provided to return value where a void return was expected."}
}
func buildVoidReturnVariableMessage() rule.RuleMessage {
	return rule.RuleMessage{Id: "voidReturnVariable", Description: "Promise-returning function provided to variable where a void return was expected."}
}

type NoMisusedPromisesChecksVoidReturnOptions struct {
	Arguments        bool
	Attributes       bool
	InheritedMethods bool
	Properties       bool
	Returns          bool
	Variables        bool
}

type NoMisusedPromisesOptions struct {
	ChecksConditionals   bool
	ChecksSpreads        bool
	ChecksVoidReturn     bool
	ChecksVoidReturnOpts NoMisusedPromisesChecksVoidReturnOptions
}

func parseOptions(options []any) NoMisusedPromisesOptions {
	opts := NoMisusedPromisesOptions{
		ChecksConditionals: true,
		ChecksSpreads:      true,
		ChecksVoidReturn:   true,
		ChecksVoidReturnOpts: NoMisusedPromisesChecksVoidReturnOptions{
			Arguments:        true,
			Attributes:       true,
			InheritedMethods: true,
			Properties:       true,
			Returns:          true,
			Variables:        true,
		},
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["checksConditionals"].(bool); ok {
		opts.ChecksConditionals = value
	}
	if value, ok := optsMap["checksSpreads"].(bool); ok {
		opts.ChecksSpreads = value
	}
	// `checksVoidReturn` is either a boolean enabling or disabling every
	// sub-check, or an object overriding them individually.
	switch value := optsMap["checksVoidReturn"].(type) {
	case bool:
		opts.ChecksVoidReturn = value
	case map[string]any:
		if v, ok := value["arguments"].(bool); ok {
			opts.ChecksVoidReturnOpts.Arguments = v
		}
		if v, ok := value["attributes"].(bool); ok {
			opts.ChecksVoidReturnOpts.Attributes = v
		}
		if v, ok := value["inheritedMethods"].(bool); ok {
			opts.ChecksVoidReturnOpts.InheritedMethods = v
		}
		if v, ok := value["properties"].(bool); ok {
			opts.ChecksVoidReturnOpts.Properties = v
		}
		if v, ok := value["returns"].(bool); ok {
			opts.ChecksVoidReturnOpts.Returns = v
		}
		if v, ok := value["variables"].(bool); ok {
			opts.ChecksVoidReturnOpts.Variables = v
		}
	}
	return opts
}

// noMisusedPromisesChecker holds all per-file state so listeners share a single
// allocation instead of allocating separate closure environments per helper.
type noMisusedPromisesChecker struct {
	ctx  rule.RuleContext
	opts NoMisusedPromisesOptions

	callableProbed uint8
	callableResult uint8
	thenableProbed uint8
	thenableResult uint8

	checkedNodes map[*ast.Node]struct{}
	// Per-file memoization of function-type classification (void vs thenable
	// return). Entries that invoked utils.IsThenableType carry
	// typeClassLocationSensitive and are only reused for non-location-sensitive
	// AST nodes; types with zero call signatures or only void/undefined/null/
	// never/any returns never consult `node` and are reused for all nodes.
	typeClassCache map[*checker.Type]uint8
	// Non-generic, non-rest signatures whose every parameter has neither void
	// nor thenable call signatures (and did not consult location-sensitive `node`).
	sigAllNonFn map[*checker.Signature]struct{}
}

func (c *noMisusedPromisesChecker) globalApparentType(kind uint8) *checker.Type {
	tc := c.ctx.TypeChecker
	switch kind {
	case globalKindString:
		return tc.GetApparentType(tc.GetStringType())
	case globalKindNumber:
		return tc.GetApparentType(tc.GetNumberType())
	case globalKindBoolean:
		return tc.GetApparentType(tc.GetBooleanType())
	case globalKindBigInt:
		return tc.GetApparentType(tc.GetBigIntType())
	case globalKindRegExp:
		return checker.Checker_globalRegExpType(tc)
	}
	return nil
}

func (c *noMisusedPromisesChecker) isGlobalCallable(kind uint8) bool {
	if c.callableProbed&kind != 0 {
		return c.callableResult&kind != 0
	}
	c.callableProbed |= kind
	tc := c.ctx.TypeChecker
	var callable bool
	if kind == globalKindArray {
		for _, name := range [2]string{"Array", "ReadonlyArray"} {
			sym := tc.GetGlobalSymbol(name, ast.SymbolFlagsType, nil)
			if sym != nil && sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 {
				t := tc.GetDeclaredTypeOfSymbol(sym)
				if t != nil && len(utils.GetCallSignatures(tc, t)) != 0 {
					callable = true
					break
				}
			}
		}
	} else if t := c.globalApparentType(kind); t != nil {
		callable = len(utils.GetCallSignatures(tc, t)) != 0
	}
	if callable {
		c.callableResult |= kind
	}
	return callable
}

func (c *noMisusedPromisesChecker) isGlobalHasThen(kind uint8) bool {
	if c.thenableProbed&kind != 0 {
		return c.thenableResult&kind != 0
	}
	c.thenableProbed |= kind
	if t := c.globalApparentType(kind); t != nil && checker.Checker_getPropertyOfType(c.ctx.TypeChecker, t, "then") != nil {
		c.thenableResult |= kind
		return true
	}
	return false
}

func (c *noMisusedPromisesChecker) isGuaranteedNonCallable(expr *ast.Node) bool {
	kinds, ok := syntacticGlobalKinds(expr, 0, true)
	if !ok {
		return false
	}
	if kinds == 0 {
		return true
	}
	if c.callableProbed&kinds == kinds {
		return c.callableResult&kinds == 0
	}
	for bit := uint8(1); kinds != 0; bit <<= 1 {
		if kinds&bit != 0 {
			kinds &^= bit
			if c.isGlobalCallable(bit) {
				return false
			}
		}
	}
	return true
}

func (c *noMisusedPromisesChecker) isGuaranteedNotAlwaysThenable(expr *ast.Node) bool {
	kinds, ok := syntacticGlobalKinds(expr, 0, false)
	if !ok {
		return false
	}
	if kinds == 0 {
		return true
	}
	if c.thenableProbed&kinds == kinds {
		return c.thenableResult&kinds == 0
	}
	for bit := uint8(1); kinds != 0; bit <<= 1 {
		if kinds&bit != 0 {
			kinds &^= bit
			if c.isGlobalHasThen(bit) {
				return false
			}
		}
	}
	return true
}

func (c *noMisusedPromisesChecker) lastCallableArgIndex(args []*ast.Node, start, end int) int {
	for i := end - 1; i >= start; i-- {
		if !c.isGuaranteedNonCallable(args[i]) {
			return i
		}
	}
	return -1
}

// classifyFunctionTypeEx returns typeClassThenable if any call signature of any
// union constituent returns a thenable, typeClassVoid if none return a thenable
// and at least one returns void, or 0 otherwise. Also reports whether
// utils.IsThenableType was invoked (making the result potentially sensitive to
// location-dependent symbol narrowing).
func (c *noMisusedPromisesChecker) classifyFunctionTypeEx(node *ast.Node, t *checker.Type) (class uint8, locationSensitive bool) {
	if t == nil {
		return 0, false
	}
	nodeSensitive := isLocationSensitiveNode(node)
	if c.typeClassCache != nil {
		if cached, ok := c.typeClassCache[t]; ok {
			if cached&typeClassLocationSensitive == 0 || !nodeSensitive {
				return cached & (typeClassVoid | typeClassThenable), cached&typeClassLocationSensitive != 0
			}
		}
	}

	tc := c.ctx.TypeChecker
	var buf [1]*checker.Type
	for _, part := range unionParts(t, &buf) {
		for _, sig := range utils.GetCallSignatures(tc, part) {
			returnType := checker.Checker_getReturnTypeOfSignature(tc, sig)
			// Non-union void/undefined/null/never/any never map to an apparent
			// object type (unlike `unknown` under strictNullChecks: false) and
			// therefore can never have a `then` property.
			if returnType != nil {
				flags := checker.Type_flags(returnType)
				if flags&checker.TypeFlagsUnion == 0 &&
					flags&(checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull|checker.TypeFlagsNever|checker.TypeFlagsAny) != 0 {
					if flags&checker.TypeFlagsVoid != 0 {
						class |= typeClassVoid
					}
					continue
				}
			}
			locationSensitive = true
			if utils.IsThenableType(tc, node, returnType) {
				class = typeClassThenable
				goto done
			}
			if utils.IsTypeFlagSet(returnType, checker.TypeFlagsVoid) {
				class |= typeClassVoid
			}
		}
	}

done:
	if !nodeSensitive || !locationSensitive {
		if c.typeClassCache == nil {
			c.typeClassCache = make(map[*checker.Type]uint8, 16)
		}
		entry := class
		if locationSensitive {
			entry |= typeClassLocationSensitive
		}
		c.typeClassCache[t] = entry
	}
	return class, locationSensitive
}

func (c *noMisusedPromisesChecker) classifyFunctionType(node *ast.Node, t *checker.Type) uint8 {
	class, _ := c.classifyFunctionTypeEx(node, t)
	return class
}

func (c *noMisusedPromisesChecker) isVoidReturningFunctionType(node *ast.Node, t *checker.Type) bool {
	return c.classifyFunctionType(node, t) == typeClassVoid
}

func (c *noMisusedPromisesChecker) returnsThenable(node *ast.Node) bool {
	tc := c.ctx.TypeChecker
	return c.classifyFunctionType(node, checker.Checker_getApparentType(tc, tc.GetTypeAtLocation(node)))&typeClassThenable != 0
}

// isContextualVoidWithThenableExpr reports whether `contextNode` has a
// void-returning contextual function type and `expr` returns a thenable.
// Non-callable expressions return false without querying the checker; cheap
// non-context-sensitive expressions check `returnsThenable` first to avoid
// expensive contextual lookups on complex enclosing calls or JSX components.
func (c *noMisusedPromisesChecker) isContextualVoidWithThenableExpr(contextNode *ast.Node, expr *ast.Node) bool {
	if c.isGuaranteedNonCallable(expr) {
		return false
	}
	tc := c.ctx.TypeChecker
	if isCheapNonContextSensitiveExpr(expr, 0) || isIntrinsicLiteralExpression(expr) {
		if !c.returnsThenable(expr) {
			return false
		}
		contextualType := checker.Checker_getContextualType(tc, contextNode, checker.ContextFlagsNone)
		return contextualType != nil && c.isVoidReturningFunctionType(contextNode, contextualType)
	}
	contextualType := checker.Checker_getContextualType(tc, contextNode, checker.ContextFlagsNone)
	return contextualType != nil && c.isVoidReturningFunctionType(contextNode, contextualType) && c.returnsThenable(expr)
}

func (c *noMisusedPromisesChecker) checkArrayPredicates(node *ast.Node) {
	parent := node.Parent
	if !ast.IsCallExpression(parent) {
		return
	}

	expr := parent.AsCallExpression()
	// Original selector matches `CallExpression > MemberExpression.callee`,
	// so only fire when the access expression IS the callee. Without this
	// guard, the listener also fires for member-access arguments and would
	// double-report on the callback.
	if expr.Expression != node {
		return
	}

	arguments := expr.Arguments.Nodes
	if len(arguments) == 0 {
		return
	}

	propertyName, ok := checker.Checker_getAccessedPropertyName(c.ctx.TypeChecker, node)
	if !ok || !isArrayPredicateName(propertyName) {
		return
	}

	callback := arguments[0]
	if c.isGuaranteedNonCallable(callback) {
		return
	}

	if utils.IsArrayMethodCallWithPredicate(c.ctx.TypeChecker, expr) && c.returnsThenable(callback) {
		c.ctx.ReportNode(callback, buildPredicateMessage())
	}
}

func (c *noMisusedPromisesChecker) isFunctionParam(param *ast.Symbol, node *ast.Node) bool {
	tc := c.ctx.TypeChecker
	t := checker.Checker_getApparentType(tc, tc.GetTypeOfSymbolAtLocation(param, node))
	if t == nil {
		return false
	}
	var buf [1]*checker.Type
	for _, part := range unionParts(t, &buf) {
		if len(utils.GetCallSignatures(tc, part)) != 0 {
			return true
		}
	}
	return false
}

// Variation on the thenable check which requires all forms of the type (read:
// alternates in a union) to be thenable. Otherwise, you might be trying to
// check if something is defined or undefined and get caught because one of the
// branches is thenable.
func (c *noMisusedPromisesChecker) isAlwaysThenable(node *ast.Node) bool {
	tc := c.ctx.TypeChecker
	apparent := checker.Checker_getApparentType(tc, tc.GetTypeAtLocation(node))
	var buf [1]*checker.Type
	for _, subType := range unionParts(apparent, &buf) {
		thenProp := checker.Checker_getPropertyOfType(tc, subType, "then")
		if thenProp == nil {
			return false
		}
		thenType := tc.GetTypeOfSymbolAtLocation(thenProp, node)
		var thenBuf [1]*checker.Type
		hasThenableSignature := false
		for _, thenSubType := range unionParts(thenType, &thenBuf) {
			for _, signature := range utils.GetCallSignatures(tc, thenSubType) {
				params := checker.Signature_parameters(signature)
				if len(params) != 0 && c.isFunctionParam(params[0], node) {
					hasThenableSignature = true
					break
				}
			}
			if hasThenableSignature {
				break
			}
		}
		if !hasThenableSignature {
			return false
		}
	}
	return true
}

func (c *noMisusedPromisesChecker) markChecked(node *ast.Node) bool {
	if c.checkedNodes != nil {
		if _, ok := c.checkedNodes[node]; ok {
			return false
		}
	} else {
		c.checkedNodes = make(map[*ast.Node]struct{}, 8)
	}
	c.checkedNodes[node] = struct{}{}
	return true
}

func (c *noMisusedPromisesChecker) checkConditional(node *ast.Expression, isTestExpr bool) {
	if node == nil || ast.IsAssignmentExpression(node, false) {
		return
	}
	origNode := node
	unwrapped := ast.SkipParentheses(node)

	if ast.IsBinaryExpression(unwrapped) && ast.IsLogicalExpression(unwrapped) {
		if !c.markChecked(origNode) {
			return
		}
		expr := unwrapped.AsBinaryExpression()
		// ignore the left operand for nullish coalescing expressions not in a context of a test expression
		if expr.OperatorToken.Kind != ast.KindQuestionQuestionToken || isTestExpr {
			c.checkConditional(expr.Left, isTestExpr)
		}
		// we ignore the right operand when not in a context of a test expression
		if isTestExpr {
			c.checkConditional(expr.Right, isTestExpr)
		}
		return
	}

	if c.isGuaranteedNotAlwaysThenable(origNode) || !c.markChecked(origNode) {
		return
	}

	if c.isAlwaysThenable(unwrapped) {
		c.ctx.ReportNode(unwrapped, buildConditionalMessage())
	}
}

func (c *noMisusedPromisesChecker) getMemberIfExists(t *checker.Type, memberName string) *ast.Symbol {
	// tsgo's SymbolTable uses raw member names (internal symbols are
	// distinguished by an invalid-UTF8 prefix), so unlike upstream
	// typescript-eslint we don't need an escapeLeadingUnderscores step.
	if symbol := checker.Type_symbol(t); symbol != nil {
		if member, ok := symbol.Members().Lookup(memberName); ok {
			return member
		}
	}
	return checker.Checker_getPropertyOfType(c.ctx.TypeChecker, t, memberName)
}

func (c *noMisusedPromisesChecker) checkHeritageTypeForMemberReturningVoid(
	nodeMember *ast.Node,
	heritageType *checker.Type,
	memberName string,
) {
	heritageMember := c.getMemberIfExists(heritageType, memberName)
	if heritageMember == nil {
		return
	}
	memberType := c.ctx.TypeChecker.GetTypeOfSymbolAtLocation(heritageMember, nodeMember)
	if !c.isVoidReturningFunctionType(nodeMember, memberType) {
		return
	}
	c.ctx.ReportNode(nodeMember, buildVoidReturnInheritedMethodMessage(c.ctx.TypeChecker.TypeToString(heritageType)))
}

func (c *noMisusedPromisesChecker) checkJSXAttribute(node *ast.Node) {
	attr := node.AsJsxAttribute()
	if attr.Initializer == nil || attr.Initializer.Kind != ast.KindJsxExpression {
		return
	}
	expression := attr.Initializer.AsJsxExpression().Expression
	if expression == nil {
		return
	}
	if c.isContextualVoidWithThenableExpr(attr.Initializer, expression) {
		c.ctx.ReportNode(attr.Initializer, buildVoidReturnAttributeMessage())
	}
}

func (c *noMisusedPromisesChecker) checkSpread(node *ast.Node) {
	if utils.IsThenableType(c.ctx.TypeChecker, node.Expression(), nil) {
		c.ctx.ReportNode(node.Expression(), buildSpreadMessage())
	}
}

// isPromiseFinallyMethod mirrors typescript-eslint's `parseFinallyCall`
// gate: skip `<Promise>.finally(callback)` call sites because returning
// a Promise from a `finally` handler is a legitimate pattern.
func (c *noMisusedPromisesChecker) isPromiseFinallyMethod(node *ast.Node) bool {
	if !ast.IsCallExpression(node) {
		return false
	}
	callee := node.AsCallExpression().Expression
	if !ast.IsAccessExpression(callee) {
		return false
	}
	methodName, ok := checker.Checker_getAccessedPropertyName(c.ctx.TypeChecker, callee)
	if !ok || methodName != "finally" {
		return false
	}
	objectType := utils.GetConstrainedTypeAtLocation(c.ctx.TypeChecker, callee.Expression())
	return typeutil.IsPromiseLike(program.FromContext(&c.ctx), c.ctx.TypeChecker, objectType)
}

func (c *noMisusedPromisesChecker) checkArguments(node *ast.Expression) {
	args := node.Arguments()
	if len(args) == 0 {
		return
	}
	allNonCallable := true
	for _, argument := range args {
		if !c.isGuaranteedNonCallable(argument) {
			allNonCallable = false
			break
		}
	}
	if allNonCallable || c.isPromiseFinallyMethod(node) {
		return
	}

	tc := c.ctx.TypeChecker
	callee := node.Expression()
	t := tc.GetTypeAtLocation(callee)

	// We can't use checker.getResolvedSignature alone because it prefers an early '() => void' over a later '() => Promise<void>'
	// See https://github.com/microsoft/TypeScript/issues/48077

	var unionPartsStack [1]*checker.Type
	subTypes := unionParts(t, &unionPartsStack)

	isCall := ast.IsCallExpression(node)
	// When a call targets a single non-instantiable, non-super, non-import
	// callee with no generic signatures, no spread arguments, and no rest
	// parameter covering index `i`, every candidate signature's parameter type
	// at index `i` is already classified below, so resolving the call signature
	// via getContextualTypeForArgumentAtIndex cannot introduce any new
	// void/thenable classification at index `i`.
	canSkipContextual := callee.Kind != ast.KindSuperKeyword && !ast.IsImportCall(node)
	nonNullishSubTypeCount := 0
	minRestIndex := len(args)

	var statesStack [8]uint8
	var seenTypeStack [8]*checker.Type
	states := statesStack[:0]
	seenType := seenTypeStack[:0]
	ensureIndex := func(maxIndex int) {
		needed := maxIndex + 1
		if needed <= len(states) {
			return
		}
		if needed <= cap(states) {
			states = states[:needed]
			seenType = seenType[:needed]
			return
		}
		newCap := min(max(needed, cap(states)*2), len(args))
		nextStates := make([]uint8, needed, newCap)
		copy(nextStates, states)
		states = nextStates
		nextSeen := make([]*checker.Type, needed, newCap)
		copy(nextSeen, seenType)
		seenType = nextSeen
	}

	recordParamType := func(paramType *checker.Type, idx int) (isNonFnClean bool) {
		ensureIndex(idx)
		state := states[idx] | argTouched
		if paramType == nil || paramType == seenType[idx] || state&(argThenable|argSkip) != 0 {
			states[idx] = state
			if paramType == nil || state&(argVoid|argThenable) != 0 {
				return false
			}
			class, locSens := c.classifyFunctionTypeEx(callee, paramType)
			return class == 0 && !locSens
		}
		seenType[idx] = paramType
		class, locSens := c.classifyFunctionTypeEx(callee, paramType)
		if mask := classToArgMask(class); mask == argThenable || (mask == argVoid && state&argVoid == 0) {
			state |= mask
		}
		states[idx] = state
		return class == 0 && !locSens
	}

	calleeSensitive := isLocationSensitiveNode(callee)

	for _, subType := range subTypes {
		if utils.IsTypeFlagSet(subType, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			continue
		}
		nonNullishSubTypeCount++
		if nonNullishSubTypeCount > 1 || utils.IsTypeFlagSet(subType, checker.TypeFlagsInstantiable) {
			canSkipContextual = false
		}

		var signatures []*checker.Signature
		if isCall {
			signatures = utils.GetCallSignatures(tc, subType)
		} else {
			signatures = utils.GetConstructSignatures(tc, subType)
		}
		if len(signatures) == 0 {
			continue
		}

		// Fast path: if every signature of a single non-instantiable callee is
		// already known to be non-generic, non-rest, and have zero void/thenable
		// parameters, this call site cannot trigger voidReturnArgument.
		if canSkipContextual && len(subTypes) == 1 && c.sigAllNonFn != nil {
			allCachedNonFn := true
			for _, signature := range signatures {
				if _, ok := c.sigAllNonFn[signature]; !ok {
					allCachedNonFn = false
					break
				}
			}
			if allCachedNonFn {
				return
			}
		}

		if len(args) > len(statesStack) {
			maxFixed := 0
			for _, signature := range signatures {
				params := checker.Signature_parameters(signature)
				fixedCount := len(params)
				if fixedCount > 0 {
					lastDecl := params[fixedCount-1].ValueDeclaration()
					if signature.HasRestParameter() || (lastDecl != nil && utils.IsRestParameterDeclaration(lastDecl)) {
						fixedCount--
					}
					if fixedCount > maxFixed {
						maxFixed = fixedCount
					}
				}
			}
			if lastFixed := c.lastCallableArgIndex(args, 0, min(len(args), maxFixed)); lastFixed >= 0 {
				ensureIndex(lastFixed)
			}
		}

		overloaded := len(signatures) > 1
		for _, signature := range signatures {
			hasTypeParams := len(signature.TypeParameters()) != 0
			if canSkipContextual && hasTypeParams {
				canSkipContextual = false
			}
			params := checker.Signature_parameters(signature)
			sigHasRest := signature.HasRestParameter()
			if sigHasRest && len(params) > 0 {
				if restIdx := len(params) - 1; restIdx < minRestIndex {
					minRestIndex = restIdx
				}
			}
			canCacheSigNonFn := !hasTypeParams && !sigHasRest && len(params) <= len(args)
			for index, parameter := range params {
				if index >= len(args) {
					break
				}
				decl := parameter.ValueDeclaration()
				if decl != nil && utils.IsRestParameterDeclaration(decl) {
					canCacheSigNonFn = false
					if index < minRestIndex {
						minRestIndex = index
					}
					paramType := tc.GetTypeOfSymbolAtLocation(parameter, callee)
					if checker.Checker_isArrayType(tc, paramType) {
						lastCandidate := c.lastCallableArgIndex(args, index, len(args))
						if lastCandidate < 0 {
							continue
						}
						ensureIndex(lastCandidate)
						elemType := checker.Checker_getTypeArguments(tc, paramType)[0]
						mask := argTouched | classToArgMask(c.classifyFunctionType(callee, elemType))
						if mask&argThenable != 0 {
							for i := index; i <= lastCandidate; i++ {
								states[i] |= mask
							}
						} else {
							for i := index; i <= lastCandidate; i++ {
								if c.isGuaranteedNonCallable(args[i]) {
									continue
								}
								if elemType != nil && states[i]&(argThenable|argSkip) == 0 {
									seenType[i] = elemType
								}
								states[i] |= mask
							}
						}
					} else if checker.IsTupleType(paramType) {
						typeArgs := checker.Checker_getTypeArguments(tc, paramType)
						end := min(len(args), index+len(typeArgs))
						if lastCandidate := c.lastCallableArgIndex(args, index, end); lastCandidate >= index {
							ensureIndex(lastCandidate)
							for i := index; i <= lastCandidate; i++ {
								if !c.isGuaranteedNonCallable(args[i]) {
									recordParamType(typeArgs[i-index], i)
								}
							}
						}
					}
					continue
				}

				if index < len(states) && states[index]&(argThenable|argSkip) != 0 {
					canCacheSigNonFn = false
					continue
				}
				arg := args[index]
				if c.isGuaranteedNonCallable(arg) {
					canCacheSigNonFn = false
					continue
				}
				if overloaded && (index >= len(states) || states[index]&argCheckedThenable == 0) && isCheapNonContextSensitiveExpr(arg, 0) {
					ensureIndex(index)
					if !c.returnsThenable(arg) {
						states[index] |= argSkip
						canCacheSigNonFn = false
						continue
					}
					states[index] |= argCheckedThenable | argConfirmedThenable
				}
				paramType := tc.GetTypeOfSymbolAtLocation(parameter, callee)
				if calleeSensitive && tc.GetTypeOfSymbolAtLocation(parameter, nil) != paramType {
					canCacheSigNonFn = false
					canSkipContextual = false
				}
				if !recordParamType(paramType, index) {
					canCacheSigNonFn = false
				}
			}
			if canCacheSigNonFn {
				if c.sigAllNonFn == nil {
					c.sigAllNonFn = make(map[*checker.Signature]struct{}, 8)
				}
				c.sigAllNonFn[signature] = struct{}{}
			}
		}
	}

	if len(states) == 0 {
		return
	}

	if canSkipContextual {
		for _, arg := range args {
			if arg != nil && arg.Kind == ast.KindSpreadElement {
				canSkipContextual = false
				break
			}
		}
	}

	var lastContextualType *checker.Type
	var lastContextualMask uint8
	for i, state := range states {
		if state&(argTouched|argThenable|argSkip) != argTouched {
			continue
		}
		if canSkipContextual && i < minRestIndex {
			continue
		}
		arg := args[i]
		if state&argCheckedThenable == 0 && isCheapNonContextSensitiveExpr(arg, 0) {
			if !c.returnsThenable(arg) {
				states[i] = state | argSkip
				continue
			}
			state |= argCheckedThenable | argConfirmedThenable
			states[i] = state
		}
		contextualType := checker.Checker_getContextualTypeForArgumentAtIndex(tc, node, i)
		if contextualType == nil || contextualType == seenType[i] {
			continue
		}
		if contextualType != lastContextualType {
			lastContextualType = contextualType
			lastContextualMask = classToArgMask(c.classifyFunctionType(callee, contextualType))
		}
		states[i] = state | lastContextualMask
	}

	for i, state := range states {
		if state&(argVoid|argThenable|argSkip) != argVoid {
			continue
		}
		arg := args[i]
		if state&argConfirmedThenable != 0 || c.returnsThenable(arg) {
			c.ctx.ReportNode(arg, buildVoidReturnArgumentMessage())
		}
	}
}

func (c *noMisusedPromisesChecker) checkClassLikeOrInterfaceNode(node *ast.Node) {
	heritageClauses := utils.GetHeritageClauses(node)
	if heritageClauses == nil || len(heritageClauses.Nodes) == 0 {
		return
	}

	var heritageTypes []*checker.Type
	heritageLoaded := false

	for _, nodeMember := range node.Members() {
		name := nodeMember.Name()
		if name == nil {
			continue
		}
		if !ast.IsIdentifier(name) && !ast.IsPrivateIdentifier(name) && !ast.IsStringLiteral(name) && !ast.IsNumericLiteral(name) && !ast.IsBigIntLiteral(name) {
			continue
		}
		if ast.IsStatic(nodeMember) {
			continue
		}
		if nodeMember.Kind == ast.KindPropertyDeclaration && nodeMember.Type() == nil && !ast.IsInJSFile(nodeMember) {
			if sym := c.ctx.TypeChecker.GetMergedSymbol(nodeMember.Symbol()); sym != nil && len(sym.Declarations()) == 1 {
				if init := nodeMember.Initializer(); init != nil && c.isGuaranteedNonCallable(init) {
					continue
				}
			}
		}
		if !c.returnsThenable(nodeMember) {
			continue
		}
		if !heritageLoaded {
			heritageLoaded = true
			for _, h := range heritageClauses.Nodes {
				for _, n := range h.AsHeritageClause().Types.Nodes {
					heritageTypes = append(heritageTypes, c.ctx.TypeChecker.GetTypeAtLocation(n))
				}
			}
		}
		memberName := name.Text()
		for _, heritageType := range heritageTypes {
			c.checkHeritageTypeForMemberReturningVoid(nodeMember, heritageType, memberName)
		}
	}
}

func (c *noMisusedPromisesChecker) checkProperty(node *ast.Node) {
	tc := c.ctx.TypeChecker
	if ast.IsPropertyAssignment(node) {
		property := node.AsPropertyAssignment()
		if c.isContextualVoidWithThenableExpr(property.Initializer, property.Initializer) {
			if ast.IsFunctionLike(property.Initializer) {
				if returnType := property.Initializer.Type(); returnType != nil {
					c.ctx.ReportNode(returnType, buildVoidReturnPropertyMessage())
				} else {
					c.ctx.ReportRange(
						utils.GetFunctionHeadLoc(c.ctx.SourceFile, property.Initializer),
						buildVoidReturnPropertyMessage(),
					)
				}
			} else {
				c.ctx.ReportNode(property.Initializer, buildVoidReturnPropertyMessage())
			}
		}
	} else if ast.IsShorthandPropertyAssignment(node) {
		name := node.Name()
		if !c.returnsThenable(name) {
			return
		}
		contextualType := checker.Checker_getContextualType(tc, name, checker.ContextFlagsNone)
		if contextualType != nil && c.isVoidReturningFunctionType(name, contextualType) {
			c.ctx.ReportNode(name, buildVoidReturnPropertyMessage())
		}
	} else if ast.IsMethodDeclaration(node) {
		if ast.IsComputedPropertyName(node.Name()) {
			return
		}
		obj := node.Parent
		if !ast.IsObjectLiteralExpression(obj) || !c.returnsThenable(node) {
			return
		}
		objType := checker.Checker_getContextualType(tc, obj, checker.ContextFlagsNone)
		if objType == nil {
			return
		}
		// Mirror upstream's `unionConstituents(objType).map(...).find(p => p)`:
		// for object literals assigned to `T | undefined` (or any union),
		// the member must be looked up on each constituent individually
		// because TS's getPropertyOfType on the union returns nothing when
		// the property is missing from any branch.
		memberName := node.Name().Text()
		var objBuf [1]*checker.Type
		var propertySymbol *ast.Symbol
		for _, part := range unionParts(objType, &objBuf) {
			if sym := checker.Checker_getPropertyOfType(tc, part, memberName); sym != nil {
				propertySymbol = sym
				break
			}
		}
		if propertySymbol == nil {
			return
		}

		contextualType := tc.GetTypeOfSymbolAtLocation(propertySymbol, node.Name())
		if c.isVoidReturningFunctionType(node.Name(), contextualType) {
			if node.Type() != nil {
				c.ctx.ReportNode(node.Type(), buildVoidReturnPropertyMessage())
			} else {
				c.ctx.ReportRange(
					utils.GetFunctionHeadLoc(c.ctx.SourceFile, node),
					buildVoidReturnPropertyMessage(),
				)
			}
		}
	}
}

func (c *noMisusedPromisesChecker) checkReturnStatement(node *ast.Node) {
	ret := node.AsReturnStatement()
	if ret.Expression == nil {
		return
	}

	// syntactically ignore some known-good cases to avoid touching type info
	functionNode := node.Parent
	for functionNode != nil && !ast.IsFunctionLike(functionNode) {
		functionNode = functionNode.Parent
	}
	if functionNode == nil {
		return
	}

	if functionNode.Type() != nil && !isPossiblyFunctionType(functionNode.Type()) {
		return
	}
	if unannotatedFunctionHasNoContextualReturn(functionNode) {
		return
	}
	if c.isContextualVoidWithThenableExpr(ret.Expression, ret.Expression) {
		c.ctx.ReportNode(ret.Expression, buildVoidReturnReturnValueMessage())
	}
}

func (c *noMisusedPromisesChecker) checkAssignment(node *ast.BinaryExpression) {
	if c.isGuaranteedNonCallable(node.Right) {
		return
	}
	varType := c.ctx.TypeChecker.GetTypeAtLocation(node.Left)
	if !c.isVoidReturningFunctionType(node.Left, varType) {
		return
	}
	if c.returnsThenable(node.Right) {
		c.ctx.ReportNode(node.Right, buildVoidReturnVariableMessage())
	}
}

func (c *noMisusedPromisesChecker) checkVariableDeclaration(node *ast.Node) {
	decl := node.AsVariableDeclaration()
	if decl.Initializer == nil || decl.Type == nil {
		return
	}

	// syntactically ignore some known-good cases to avoid touching type info
	if !isPossiblyFunctionType(decl.Type) || c.isGuaranteedNonCallable(decl.Initializer) {
		return
	}

	varType := c.ctx.TypeChecker.GetTypeAtLocation(node.Name())
	if !c.isVoidReturningFunctionType(decl.Initializer, varType) {
		return
	}
	if c.returnsThenable(decl.Initializer) {
		c.ctx.ReportNode(decl.Initializer, buildVoidReturnVariableMessage())
	}
}

func (c *noMisusedPromisesChecker) checkBinaryExpression(node *ast.Node) {
	if c.opts.ChecksConditionals && ast.IsLogicalExpression(node) {
		c.checkConditional(node, false)
		return
	}
	if c.opts.ChecksVoidReturn && c.opts.ChecksVoidReturnOpts.Variables && ast.IsAssignmentExpression(node, false) {
		c.checkAssignment(node.AsBinaryExpression())
	}
}

func (c *noMisusedPromisesChecker) checkPrefixUnaryExpression(node *ast.Node) {
	expr := node.AsPrefixUnaryExpression()
	if expr.Operator == ast.KindExclamationToken {
		c.checkConditional(expr.Operand, true)
	}
}

func (c *noMisusedPromisesChecker) checkConditionalExpression(node *ast.Node) {
	c.checkConditional(node.AsConditionalExpression().Condition, true)
}

func (c *noMisusedPromisesChecker) checkForStatement(node *ast.Node) {
	c.checkConditional(node.AsForStatement().Condition, true)
}

func (c *noMisusedPromisesChecker) checkLoopOrIfCondition(node *ast.Node) {
	c.checkConditional(node.Expression(), true)
}

var NoMisusedPromisesRule = rule.CreateRule(rule.Rule{
	Name:             "no-misused-promises",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		c := &noMisusedPromisesChecker{ctx: ctx, opts: opts}

		listeners := rule.RuleListeners{}
		if opts.ChecksConditionals || (opts.ChecksVoidReturn && opts.ChecksVoidReturnOpts.Variables) {
			listeners[ast.KindBinaryExpression] = c.checkBinaryExpression
		}
		if opts.ChecksConditionals {
			listeners[ast.KindPropertyAccessExpression] = c.checkArrayPredicates
			listeners[ast.KindElementAccessExpression] = c.checkArrayPredicates
			listeners[ast.KindPrefixUnaryExpression] = c.checkPrefixUnaryExpression
			listeners[ast.KindConditionalExpression] = c.checkConditionalExpression
			listeners[ast.KindForStatement] = c.checkForStatement
			listeners[ast.KindDoStatement] = c.checkLoopOrIfCondition
			listeners[ast.KindWhileStatement] = c.checkLoopOrIfCondition
			listeners[ast.KindIfStatement] = c.checkLoopOrIfCondition
		}

		if opts.ChecksVoidReturn {
			if opts.ChecksVoidReturnOpts.Arguments {
				listeners[ast.KindCallExpression] = c.checkArguments
				listeners[ast.KindNewExpression] = c.checkArguments
			}
			if opts.ChecksVoidReturnOpts.Attributes {
				listeners[ast.KindJsxAttribute] = c.checkJSXAttribute
			}
			if opts.ChecksVoidReturnOpts.InheritedMethods {
				listeners[ast.KindClassDeclaration] = c.checkClassLikeOrInterfaceNode
				listeners[ast.KindClassExpression] = c.checkClassLikeOrInterfaceNode
				listeners[ast.KindInterfaceDeclaration] = c.checkClassLikeOrInterfaceNode
			}
			if opts.ChecksVoidReturnOpts.Properties {
				listeners[ast.KindPropertyAssignment] = c.checkProperty
				listeners[ast.KindMethodDeclaration] = c.checkProperty
				listeners[ast.KindShorthandPropertyAssignment] = c.checkProperty
			}
			if opts.ChecksVoidReturnOpts.Returns {
				listeners[ast.KindReturnStatement] = c.checkReturnStatement
			}
			if opts.ChecksVoidReturnOpts.Variables {
				listeners[ast.KindVariableDeclaration] = c.checkVariableDeclaration
			}
		}
		if opts.ChecksSpreads {
			listeners[ast.KindSpreadElement] = c.checkSpread
			listeners[ast.KindSpreadAssignment] = c.checkSpread
		}

		return listeners
	},
})
