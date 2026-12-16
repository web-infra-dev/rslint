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

func isSetterDeclName(node *ast.Node) bool {
	return node != nil && ast.IsDeclarationName(node) && node.Parent != nil && ast.IsSetAccessorDeclaration(node.Parent)
}

// GetTypeOfSymbolAtLocation in tsgo only inspects `location` when it is an
// identifier, private identifier, or set-accessor declaration name; for every
// other node kind the lookup reduces to the symbol's declared type.
func isSymbolTypeLocationSensitive(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsIdentifier(node) || ast.IsPrivateIdentifier(node) {
		return true
	}
	return isSetterDeclName(node)
}

// isCheapNonContextSensitiveExpr identifies expression forms whose type
// resolution does not depend on an enclosing contextual type and does not
// eagerly construct fresh anonymous object/array/numeric-literal types.
func isCheapNonContextSensitiveExpr(expr *ast.Node, depth int) bool {
	if expr == nil || depth > 8 {
		return false
	}
	expr = skipParensNoJSDoc(expr)
	switch expr.Kind {
	case ast.KindIdentifier, ast.KindThisKeyword,
		ast.KindJsxElement, ast.KindJsxSelfClosingElement:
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
	case ast.KindConditionalExpression:
		cond := expr.AsConditionalExpression()
		return (isIntrinsicLiteralExpression(cond.WhenTrue) || isCheapNonContextSensitiveExpr(cond.WhenTrue, depth+1)) &&
			(isIntrinsicLiteralExpression(cond.WhenFalse) || isCheapNonContextSensitiveExpr(cond.WhenFalse, depth+1))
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
		return !ast.IsObjectLiteralExpression(fn.Parent)
	}
	return false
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
	return rule.RuleMessage{
		Id:          "conditional",
		Description: "Expected non-Promise value in a boolean conditional.",
	}
}
func buildPredicateMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "predicate",
		Description: "Expected a non-Promise value to be returned.",
	}
}
func buildSpreadMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "spread",
		Description: "Expected a non-Promise value to be spread in an object.",
	}
}
func buildVoidReturnArgumentMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnArgument",
		Description: "Promise returned in function argument where a void return was expected.",
	}
}
func buildVoidReturnAttributeMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnAttribute",
		Description: "Promise-returning function provided to attribute where a void return was expected.",
	}
}
func buildVoidReturnInheritedMethodMessage(heritageTypeName string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnInheritedMethod",
		Description: fmt.Sprintf("Promise-returning method provided where a void return was expected by extended/implemented type '%v'.", heritageTypeName),
	}
}
func buildVoidReturnPropertyMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnProperty",
		Description: "Promise-returning function provided to property where a void return was expected.",
	}
}
func buildVoidReturnReturnValueMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnReturnValue",
		Description: "Promise-returning function provided to return value where a void return was expected.",
	}
}
func buildVoidReturnVariableMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "voidReturnVariable",
		Description: "Promise-returning function provided to variable where a void return was expected.",
	}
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
	// return). An entry without typeClassLocationSensitive is provably
	// independent of `node` (for non-RHS, non-setter locations) because either
	// no return type had a `then` property or every `then`/parameter symbol
	// comes from a non-local member declaration outside ctx.SourceFile.
	typeClassCache map[*checker.Type]uint8
	// Non-generic, non-rest signatures whose every parameter has neither void
	// nor thenable call signatures (and no location-sensitive `then` checks).
	sigAllNonFn map[*checker.Signature]struct{}
}

func (c *noMisusedPromisesChecker) isGlobalCallable(kind uint8) bool {
	if c.callableProbed&kind != 0 {
		return c.callableResult&kind != 0
	}
	c.callableProbed |= kind
	tc := c.ctx.TypeChecker
	var callable bool
	switch kind {
	case globalKindString:
		t := tc.GetApparentType(tc.GetStringType())
		callable = t != nil && len(utils.GetCallSignatures(tc, t)) != 0
	case globalKindNumber:
		t := tc.GetApparentType(tc.GetNumberType())
		callable = t != nil && len(utils.GetCallSignatures(tc, t)) != 0
	case globalKindBoolean:
		t := tc.GetApparentType(tc.GetBooleanType())
		callable = t != nil && len(utils.GetCallSignatures(tc, t)) != 0
	case globalKindBigInt:
		t := tc.GetApparentType(tc.GetBigIntType())
		callable = t != nil && len(utils.GetCallSignatures(tc, t)) != 0
	case globalKindRegExp:
		t := checker.Checker_globalRegExpType(tc)
		callable = t != nil && len(utils.GetCallSignatures(tc, t)) != 0
	case globalKindArray:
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
	tc := c.ctx.TypeChecker
	var t *checker.Type
	switch kind {
	case globalKindString:
		t = tc.GetApparentType(tc.GetStringType())
	case globalKindNumber:
		t = tc.GetApparentType(tc.GetNumberType())
	case globalKindBoolean:
		t = tc.GetApparentType(tc.GetBooleanType())
	case globalKindBigInt:
		t = tc.GetApparentType(tc.GetBigIntType())
	}
	if t != nil && checker.Checker_getPropertyOfType(tc, t, "then") != nil {
		c.thenableResult |= kind
		return true
	}
	return false
}

// isGuaranteedNonCallable reports whether `expr` is syntactically guaranteed to
// produce a type with zero call signatures (accounting for any global interface
// augmentations in the active program).
func (c *noMisusedPromisesChecker) isGuaranteedNonCallable(expr *ast.Node, depth int) bool {
	if expr == nil || depth > 8 {
		return false
	}
	expr = skipParensNoJSDoc(expr)
	switch expr.Kind {
	case ast.KindNullKeyword, ast.KindVoidExpression:
		return true
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindTypeOfExpression:
		return !c.isGlobalCallable(globalKindString)
	case ast.KindNumericLiteral:
		return !c.isGlobalCallable(globalKindNumber)
	case ast.KindBigIntLiteral:
		return !c.isGlobalCallable(globalKindBigInt)
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindDeleteExpression:
		return !c.isGlobalCallable(globalKindBoolean)
	case ast.KindRegularExpressionLiteral:
		return !c.isGlobalCallable(globalKindRegExp)
	case ast.KindArrayLiteralExpression:
		return !c.isGlobalCallable(globalKindArray)
	case ast.KindObjectLiteralExpression:
		// Object literals without spread properties always produce an anonymous
		// type with empty call signatures (independent of global Object).
		for _, prop := range expr.Properties() {
			if prop.Kind == ast.KindSpreadAssignment {
				return false
			}
		}
		return true
	case ast.KindPrefixUnaryExpression:
		switch expr.AsPrefixUnaryExpression().Operator {
		case ast.KindExclamationToken:
			return !c.isGlobalCallable(globalKindBoolean)
		case ast.KindPlusToken:
			return !c.isGlobalCallable(globalKindNumber)
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return !c.isGlobalCallable(globalKindNumber) && !c.isGlobalCallable(globalKindBigInt)
		}
		return false
	case ast.KindPostfixUnaryExpression:
		return !c.isGlobalCallable(globalKindNumber) && !c.isGlobalCallable(globalKindBigInt)
	case ast.KindBinaryExpression:
		bin := expr.AsBinaryExpression()
		switch bin.OperatorToken.Kind {
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword, ast.KindInKeyword:
			return !c.isGlobalCallable(globalKindBoolean)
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
			return !c.isGlobalCallable(globalKindNumber) && !c.isGlobalCallable(globalKindBigInt)
		case ast.KindPlusToken, ast.KindPlusEqualsToken:
			return !c.isGlobalCallable(globalKindNumber) && !c.isGlobalCallable(globalKindBigInt) && !c.isGlobalCallable(globalKindString)
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return c.isGuaranteedNonCallable(bin.Left, depth+1) && c.isGuaranteedNonCallable(bin.Right, depth+1)
		case ast.KindCommaToken:
			return c.isGuaranteedNonCallable(bin.Right, depth+1)
		}
		return false
	case ast.KindConditionalExpression:
		cond := expr.AsConditionalExpression()
		return c.isGuaranteedNonCallable(cond.WhenTrue, depth+1) && c.isGuaranteedNonCallable(cond.WhenFalse, depth+1)
	}
	return false
}

// isGuaranteedNotAlwaysThenable reports whether `expr` can never have a `then`
// property across all union constituents (accounting for any global primitive
// augmentations in the active program).
func (c *noMisusedPromisesChecker) isGuaranteedNotAlwaysThenable(expr *ast.Node) bool {
	if expr == nil {
		return true
	}
	expr = skipParensNoJSDoc(expr)
	switch expr.Kind {
	case ast.KindNullKeyword, ast.KindVoidExpression:
		return true
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindDeleteExpression:
		return !c.isGlobalHasThen(globalKindBoolean)
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindTypeOfExpression:
		return !c.isGlobalHasThen(globalKindString)
	case ast.KindNumericLiteral:
		return !c.isGlobalHasThen(globalKindNumber)
	case ast.KindBigIntLiteral:
		return !c.isGlobalHasThen(globalKindBigInt)
	case ast.KindPrefixUnaryExpression:
		switch expr.AsPrefixUnaryExpression().Operator {
		case ast.KindExclamationToken:
			return !c.isGlobalHasThen(globalKindBoolean)
		case ast.KindPlusToken:
			return !c.isGlobalHasThen(globalKindNumber)
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return !c.isGlobalHasThen(globalKindNumber) && !c.isGlobalHasThen(globalKindBigInt)
		}
	case ast.KindPostfixUnaryExpression:
		return !c.isGlobalHasThen(globalKindNumber) && !c.isGlobalHasThen(globalKindBigInt)
	case ast.KindBinaryExpression:
		switch expr.AsBinaryExpression().OperatorToken.Kind {
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword, ast.KindInKeyword:
			return !c.isGlobalHasThen(globalKindBoolean)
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
			return !c.isGlobalHasThen(globalKindNumber) && !c.isGlobalHasThen(globalKindBigInt)
		case ast.KindPlusToken, ast.KindPlusEqualsToken:
			return !c.isGlobalHasThen(globalKindNumber) && !c.isGlobalHasThen(globalKindBigInt) && !c.isGlobalHasThen(globalKindString)
		}
	}
	return false
}

func (c *noMisusedPromisesChecker) symbolMayMatchIdentifierInFile(sym *ast.Symbol, isProperty bool) bool {
	if isProperty {
		parent := c.ctx.TypeChecker.GetParentOfSymbol(sym)
		if parent == nil ||
			sym.Flags()&(ast.SymbolFlagsProperty|ast.SymbolFlagsMethod|ast.SymbolFlagsAccessor) == 0 ||
			parent.Flags()&(ast.SymbolFlagsInterface|ast.SymbolFlagsClass|ast.SymbolFlagsTypeLiteral|ast.SymbolFlagsObjectLiteral) == 0 {
			return true
		}
	}
	decls := sym.Declarations()
	if len(decls) == 0 {
		return true
	}
	for _, d := range decls {
		if ast.GetSourceFileOfNode(d) == c.ctx.SourceFile {
			return true
		}
	}
	return false
}

func (c *noMisusedPromisesChecker) isCallbackTrackSensitivity(param *ast.Symbol, node *ast.Node, nodeRHSOrSetter bool, locationSensitive *bool) bool {
	tc := c.ctx.TypeChecker
	mayMatch := nodeRHSOrSetter || c.symbolMayMatchIdentifierInFile(param, false)
	if mayMatch {
		*locationSensitive = true
	}
	loc := node
	if !mayMatch {
		loc = nil
	}
	t := checker.Checker_getApparentType(tc, tc.GetTypeOfSymbolAtLocation(param, loc))
	if t == nil {
		return false
	}
	if valueDecl := param.ValueDeclaration(); valueDecl != nil && ast.IsParameterDeclaration(valueDecl) && valueDecl.AsParameterDeclaration().DotDotDotToken != nil {
		t = checker.Checker_getIndexTypeOfType(tc, t, checker.Checker_numberType(tc))
		if t == nil {
			return false
		}
	}
	var one [1]*checker.Type
	var parts []*checker.Type
	if utils.IsUnionType(t) {
		parts = t.Types()
	} else {
		one[0] = t
		parts = one[:]
	}
	for _, subType := range parts {
		if len(utils.GetCallSignatures(tc, subType)) != 0 {
			return true
		}
	}
	return false
}

func (c *noMisusedPromisesChecker) isThenableReturnType(node *ast.Node, nodeRHSOrSetter bool, returnType *checker.Type, locationSensitive *bool) bool {
	if returnType == nil {
		return false
	}
	flags := checker.Type_flags(returnType)
	if flags&checker.TypeFlagsUnion == 0 &&
		flags&(checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull|checker.TypeFlagsNever|checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return false
	}
	tc := c.ctx.TypeChecker
	apparent := checker.Checker_getApparentType(tc, returnType)
	var one [1]*checker.Type
	var parts []*checker.Type
	if utils.IsUnionType(apparent) {
		parts = apparent.Types()
	} else {
		one[0] = apparent
		parts = one[:]
	}
	for _, typePart := range parts {
		thenProp := checker.Checker_getPropertyOfType(tc, typePart, "then")
		if thenProp == nil {
			continue
		}
		mayMatch := nodeRHSOrSetter || c.symbolMayMatchIdentifierInFile(thenProp, true)
		if mayMatch {
			*locationSensitive = true
		}
		loc := node
		if !mayMatch {
			loc = nil
		}
		thenType := tc.GetTypeOfSymbolAtLocation(thenProp, loc)
		var thenOne [1]*checker.Type
		var thenParts []*checker.Type
		if utils.IsUnionType(thenType) {
			thenParts = thenType.Types()
		} else {
			thenOne[0] = thenType
			thenParts = thenOne[:]
		}
		for _, subTypePart := range thenParts {
			for _, signature := range utils.GetCallSignatures(tc, subTypePart) {
				params := checker.Signature_parameters(signature)
				if len(params) != 0 && c.isCallbackTrackSensitivity(params[0], node, nodeRHSOrSetter, locationSensitive) {
					return true
				}
			}
		}
	}
	return false
}

// classifyFunctionType returns typeClassThenable if any call signature of any
// union constituent returns a thenable, typeClassVoid if none return a thenable
// and at least one returns void, or 0 otherwise. Also reports whether any
// inspected `then` or callback parameter symbol was location-sensitive.
func (c *noMisusedPromisesChecker) classifyFunctionTypeEx(node *ast.Node, t *checker.Type) (class uint8, locationSensitive bool) {
	if t == nil {
		return 0, false
	}
	nodeSensitive := isSymbolTypeLocationSensitive(node)
	nodeRHSOrSetter := nodeSensitive && (ast.IsRightSideOfQualifiedNameOrPropertyAccess(node) || isSetterDeclName(node))
	if !nodeRHSOrSetter && c.typeClassCache != nil {
		if cached, ok := c.typeClassCache[t]; ok {
			if cached&typeClassLocationSensitive == 0 || !nodeSensitive {
				return cached & (typeClassVoid | typeClassThenable), cached&typeClassLocationSensitive != 0
			}
		}
	}

	tc := c.ctx.TypeChecker
	var one [1]*checker.Type
	var parts []*checker.Type
	if utils.IsUnionType(t) {
		parts = t.Types()
	} else {
		one[0] = t
		parts = one[:]
	}

	for _, part := range parts {
		for _, sig := range utils.GetCallSignatures(tc, part) {
			returnType := checker.Checker_getReturnTypeOfSignature(tc, sig)
			if c.isThenableReturnType(node, nodeRHSOrSetter, returnType, &locationSensitive) {
				class = typeClassThenable
				goto done
			}
			if utils.IsTypeFlagSet(returnType, checker.TypeFlagsVoid) {
				class |= typeClassVoid
			}
		}
	}

done:
	if !nodeRHSOrSetter && (!nodeSensitive || !locationSensitive) {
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

	callback := arguments[0]
	if c.isGuaranteedNonCallable(callback, 0) {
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
	var one [1]*checker.Type
	var parts []*checker.Type
	if utils.IsUnionType(t) {
		parts = t.Types()
	} else {
		one[0] = t
		parts = one[:]
	}
	for _, part := range parts {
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
	t := tc.GetTypeAtLocation(node)
	apparent := checker.Checker_getApparentType(tc, t)
	var one [1]*checker.Type
	var parts []*checker.Type
	if utils.IsUnionType(apparent) {
		parts = apparent.Types()
	} else {
		one[0] = apparent
		parts = one[:]
	}

	for _, subType := range parts {
		thenProp := checker.Checker_getPropertyOfType(tc, subType, "then")

		// If one of the alternates has no then property, it is not thenable in all
		// cases.
		if thenProp == nil {
			return false
		}

		// We walk through each variation of the then property. Since we know it
		// exists at this point, we just need at least one of the alternates to
		// be of the right form to consider it thenable.
		thenType := tc.GetTypeOfSymbolAtLocation(thenProp, node)
		var thenOne [1]*checker.Type
		var thenParts []*checker.Type
		if utils.IsUnionType(thenType) {
			thenParts = thenType.Types()
		} else {
			thenOne[0] = thenType
			thenParts = thenOne[:]
		}
		hasThenableSignature := false
		for _, thenSubType := range thenParts {
			for _, signature := range utils.GetCallSignatures(tc, thenSubType) {
				params := checker.Signature_parameters(signature)
				if len(params) != 0 && c.isFunctionParam(params[0], node) {
					hasThenableSignature = true
					break
				}
			}

			// We only need to find one variant of the then property that has a
			// function signature for it to be thenable.
			if hasThenableSignature {
				break
			}
		}

		// If no flavors of the then property are thenable, we don't consider the
		// overall type to be thenable
		if !hasThenableSignature {
			return false
		}
	}

	// If all variants are considered thenable (i.e. haven't returned false), we
	// consider the overall type thenable
	return true
}

func (c *noMisusedPromisesChecker) checkConditional(node *ast.Expression, isTestExpr bool) {
	if node == nil || ast.IsAssignmentExpression(node, false) {
		return
	}
	origNode := node
	unwrapped := ast.SkipParentheses(node)

	if ast.IsBinaryExpression(unwrapped) && ast.IsLogicalExpression(unwrapped) {
		// prevent checking the same logical expression multiple times
		if c.checkedNodes != nil {
			if _, ok := c.checkedNodes[origNode]; ok {
				return
			}
		} else {
			c.checkedNodes = make(map[*ast.Node]struct{}, 8)
		}
		c.checkedNodes[origNode] = struct{}{}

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

	if c.isGuaranteedNotAlwaysThenable(origNode) {
		return
	}

	// prevent checking the same node multiple times
	if c.checkedNodes != nil {
		if _, ok := c.checkedNodes[origNode]; ok {
			return
		}
	} else {
		c.checkedNodes = make(map[*ast.Node]struct{}, 8)
	}
	c.checkedNodes[origNode] = struct{}{}

	if c.isAlwaysThenable(unwrapped) {
		c.ctx.ReportNode(unwrapped, buildConditionalMessage())
	}
}

func (c *noMisusedPromisesChecker) getMemberIfExists(t *checker.Type, memberName string) *ast.Symbol {
	// tsgo's SymbolTable uses raw member names (internal symbols are
	// distinguished by an invalid-UTF8 prefix), so unlike upstream
	// typescript-eslint we don't need an escapeLeadingUnderscores step.
	symbol := checker.Type_symbol(t)
	if symbol != nil {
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
	memberType := c.ctx.TypeChecker.GetTypeOfSymbolAtLocation(
		heritageMember,
		nodeMember,
	)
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
	if c.isGuaranteedNonCallable(expression, 0) {
		return
	}
	unwrapped := skipParensNoJSDoc(expression)
	if isCheapNonContextSensitiveExpr(unwrapped, 0) || unwrapped.Kind == ast.KindJsxFragment || isIntrinsicLiteralExpression(unwrapped) {
		if !c.returnsThenable(expression) {
			return
		}
		contextualType := checker.Checker_getContextualType(c.ctx.TypeChecker, attr.Initializer, checker.ContextFlagsNone)
		if contextualType != nil && c.isVoidReturningFunctionType(attr.Initializer, contextualType) {
			c.ctx.ReportNode(attr.Initializer, buildVoidReturnAttributeMessage())
		}
		return
	}
	contextualType := checker.Checker_getContextualType(c.ctx.TypeChecker, attr.Initializer, checker.ContextFlagsNone)
	if contextualType != nil && c.isVoidReturningFunctionType(attr.Initializer, contextualType) && c.returnsThenable(expression) {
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
		if !c.isGuaranteedNonCallable(argument, 0) {
			allNonCallable = false
			break
		}
	}
	if allNonCallable {
		return
	}
	if c.isPromiseFinallyMethod(node) {
		return
	}

	tc := c.ctx.TypeChecker
	callee := node.Expression()
	t := tc.GetTypeAtLocation(callee)

	// We can't use checker.getResolvedSignature alone because it prefers an early '() => void' over a later '() => Promise<void>'
	// See https://github.com/microsoft/TypeScript/issues/48077

	var unionPartsStack [1]*checker.Type
	var subTypes []*checker.Type
	if utils.IsUnionType(t) {
		subTypes = t.Types()
	} else {
		unionPartsStack[0] = t
		subTypes = unionPartsStack[:]
	}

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

	// Avoid repeated getTypeOfExpression(callee) inside GetTypeOfSymbolAtLocation
	// when callee is an identifier: parameter symbols almost never equal callee's
	// own resolved symbol.
	var calleeSym *ast.Symbol
	calleeSymResolved := false
	calleeIsIdent := ast.IsIdentifier(callee) || ast.IsPrivateIdentifier(callee)
	getParamType := func(parameter *ast.Symbol) (*checker.Type, bool) {
		if !calleeIsIdent {
			return tc.GetTypeOfSymbolAtLocation(parameter, nil), false
		}
		if !calleeSymResolved {
			calleeSymResolved = true
			calleeSym = tc.GetSymbolAtLocation(callee)
		}
		if parameter != calleeSym {
			return tc.GetTypeOfSymbolAtLocation(parameter, nil), false
		}
		return tc.GetTypeOfSymbolAtLocation(parameter, callee), true
	}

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

	for _, subType := range subTypes {
		if utils.IsTypeFlagSet(subType, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			continue
		}
		nonNullishSubTypeCount++
		if nonNullishSubTypeCount > 1 || utils.IsTypeFlagSet(subType, checker.TypeFlagsInstantiable) {
			canSkipContextual = false
		}

		// Standard function calls and `new` have two different types of signatures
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
			fixedInspected := min(len(args), maxFixed)
			for fixedInspected > 0 && c.isGuaranteedNonCallable(args[fixedInspected-1], 0) {
				fixedInspected--
			}
			if fixedInspected > 0 {
				ensureIndex(fixedInspected - 1)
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
			// Track whether every parameter of this non-generic, non-rest
			// signature was classified as 0 (neither void nor thenable, and not
			// location-sensitive) so repeated calls to the same signature can
			// bypass parameter scanning entirely.
			canCacheSigNonFn := !hasTypeParams && !sigHasRest && len(params) <= len(args)
			for index, parameter := range params {
				if index >= len(args) {
					break
				}
				decl := parameter.ValueDeclaration()
				isRest := decl != nil && utils.IsRestParameterDeclaration(decl)

				// If this is a 'rest' parameter, check all of the argument indices
				// from the current argument to the end.
				if isRest {
					canCacheSigNonFn = false
					if index < minRestIndex {
						minRestIndex = index
					}
					paramType, _ := getParamType(parameter)
					if checker.Checker_isArrayType(tc, paramType) {
						// Unwrap 'Array<MaybeVoidFunction>' to 'MaybeVoidFunction',
						// so that we'll handle it in the same way as a non-rest
						// 'param: MaybeVoidFunction'. Classify elemType once for the
						// entire variadic tail instead of once per passed argument.
						lastCandidate := -1
						for i := len(args) - 1; i >= index; i-- {
							if !c.isGuaranteedNonCallable(args[i], 0) {
								lastCandidate = i
								break
							}
						}
						if lastCandidate < 0 {
							continue
						}
						ensureIndex(lastCandidate)
						elemType := checker.Checker_getTypeArguments(tc, paramType)[0]
						mask := argTouched
						if elemType != nil {
							needsCheck := false
							needVoidCheck := false
							for i := index; i <= lastCandidate; i++ {
								if states[i]&(argThenable|argSkip) == 0 && seenType[i] != elemType && !c.isGuaranteedNonCallable(args[i], 0) {
									needsCheck = true
									if states[i]&argVoid == 0 {
										needVoidCheck = true
										break
									}
								}
							}
							if needsCheck {
								class := c.classifyFunctionType(callee, elemType)
								if class&typeClassThenable != 0 {
									mask |= argThenable
								} else if needVoidCheck && class&typeClassVoid != 0 {
									mask |= argVoid
								}
							}
							if mask&argThenable != 0 {
								for i := index; i <= lastCandidate; i++ {
									states[i] |= mask
								}
							} else {
								for i := index; i <= lastCandidate; i++ {
									if c.isGuaranteedNonCallable(args[i], 0) {
										continue
									}
									if states[i]&(argThenable|argSkip) == 0 {
										seenType[i] = elemType
									}
									states[i] |= mask
								}
							}
						} else {
							for i := index; i <= lastCandidate; i++ {
								if !c.isGuaranteedNonCallable(args[i], 0) {
									states[i] |= argTouched
								}
							}
						}
					} else if checker.IsTupleType(paramType) {
						// Check each type in the tuple - for example, [boolean, () => void] would
						// add the index of the second tuple parameter to 'voidReturnIndices'
						typeArgs := checker.Checker_getTypeArguments(tc, paramType)
						end := min(len(args), index+len(typeArgs))
						lastCandidate := -1
						for i := end - 1; i >= index; i-- {
							if !c.isGuaranteedNonCallable(args[i], 0) {
								lastCandidate = i
								break
							}
						}
						if lastCandidate >= index {
							ensureIndex(lastCandidate)
							for i := index; i <= lastCandidate; i++ {
								if c.isGuaranteedNonCallable(args[i], 0) {
									continue
								}
								paramT := typeArgs[i-index]
								state := states[i] | argTouched
								if paramT == nil || paramT == seenType[i] || state&(argThenable|argSkip) != 0 {
									states[i] = state
									continue
								}
								seenType[i] = paramT
								class := c.classifyFunctionType(callee, paramT)
								if class&typeClassThenable != 0 {
									state |= argThenable
								} else if state&argVoid == 0 && class&typeClassVoid != 0 {
									state |= argVoid
								}
								states[i] = state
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
				if c.isGuaranteedNonCallable(arg, 0) {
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
				paramType, paramNarrowed := getParamType(parameter)
				if paramNarrowed {
					canCacheSigNonFn = false
					canSkipContextual = false
				}
				ensureIndex(index)
				state := states[index] | argTouched
				if paramType == nil || paramType == seenType[index] || state&(argThenable|argSkip) != 0 {
					states[index] = state
					if paramType == nil || state&(argVoid|argThenable) != 0 {
						canCacheSigNonFn = false
					} else if canCacheSigNonFn {
						class, locSens := c.classifyFunctionTypeEx(callee, paramType)
						if class != 0 || locSens {
							canCacheSigNonFn = false
						}
					}
					continue
				}
				seenType[index] = paramType
				class, locSens := c.classifyFunctionTypeEx(callee, paramType)
				if class != 0 || locSens {
					canCacheSigNonFn = false
				}
				if class&typeClassThenable != 0 {
					state |= argThenable
				} else if state&argVoid == 0 && class&typeClassVoid != 0 {
					state |= argVoid
				}
				states[index] = state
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
			class := c.classifyFunctionType(callee, contextualType)
			if class&typeClassThenable != 0 {
				lastContextualMask = argThenable
			} else if class&typeClassVoid != 0 {
				lastContextualMask = argVoid
			} else {
				lastContextualMask = 0
			}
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
			// Call/construct/index signatures don't have names. TS allows call signatures to mismatch,
			// and construct signatures can't be async.
			// TODO - Once we're able to use `checker.isTypeAssignableTo` (v8), we can check an index
			// signature here against its compatible index signatures in `heritageTypes`
			continue
		}
		if !ast.IsIdentifier(name) && !ast.IsPrivateIdentifier(name) && !ast.IsStringLiteral(name) && !ast.IsNumericLiteral(name) && !ast.IsBigIntLiteral(name) {
			continue
		}
		if ast.IsStatic(nodeMember) {
			continue
		}
		if nodeMember.Kind == ast.KindPropertyDeclaration && nodeMember.Type() == nil && !ast.IsInJSFile(nodeMember) {
			if init := nodeMember.Initializer(); init != nil && c.isGuaranteedNonCallable(init, 0) {
				continue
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
			c.checkHeritageTypeForMemberReturningVoid(
				nodeMember,
				heritageType,
				memberName,
			)
		}
	}
}

func (c *noMisusedPromisesChecker) checkProperty(node *ast.Node) {
	tc := c.ctx.TypeChecker
	if ast.IsPropertyAssignment(node) {
		property := node.AsPropertyAssignment()
		if c.isGuaranteedNonCallable(property.Initializer, 0) {
			return
		}
		if isCheapNonContextSensitiveExpr(property.Initializer, 0) {
			if !c.returnsThenable(property.Initializer) {
				return
			}
			contextualType := checker.Checker_getContextualType(tc, property.Initializer, checker.ContextFlagsNone)
			if contextualType != nil && c.isVoidReturningFunctionType(property.Initializer, contextualType) {
				c.ctx.ReportNode(property.Initializer, buildVoidReturnPropertyMessage())
			}
			return
		}
		contextualType := checker.Checker_getContextualType(tc, property.Initializer, checker.ContextFlagsNone)

		if contextualType != nil && c.isVoidReturningFunctionType(
			property.Initializer,
			contextualType,
		) && c.returnsThenable(property.Initializer) {
			if ast.IsFunctionLike(property.Initializer) {
				returnType := property.Initializer.Type()
				if returnType != nil {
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

		// Below condition isn't satisfied unless something goes wrong,
		// but is needed for type checking.
		// 'node' does not include class method declaration so 'obj' is
		// always an object literal expression, but after converting 'node'
		// to TypeScript AST, its type includes MethodDeclaration which
		// does include the case of class method declaration.
		if !ast.IsObjectLiteralExpression(obj) {
			return
		}

		if !c.returnsThenable(node) {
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
		var objOne [1]*checker.Type
		var objParts []*checker.Type
		if utils.IsUnionType(objType) {
			objParts = objType.Types()
		} else {
			objOne[0] = objType
			objParts = objOne[:]
		}
		var propertySymbol *ast.Symbol
		for _, part := range objParts {
			if sym := checker.Checker_getPropertyOfType(tc, part, memberName); sym != nil {
				propertySymbol = sym
				break
			}
		}
		if propertySymbol == nil {
			return
		}

		contextualType := tc.GetTypeOfSymbolAtLocation(
			propertySymbol,
			node.Name(),
		)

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

	if c.isGuaranteedNonCallable(ret.Expression, 0) {
		return
	}

	tc := c.ctx.TypeChecker
	if isCheapNonContextSensitiveExpr(ret.Expression, 0) {
		if !c.returnsThenable(ret.Expression) {
			return
		}
		contextualType := checker.Checker_getContextualType(tc, ret.Expression, checker.ContextFlagsNone)
		if contextualType != nil && c.isVoidReturningFunctionType(ret.Expression, contextualType) {
			c.ctx.ReportNode(ret.Expression, buildVoidReturnReturnValueMessage())
		}
		return
	}

	contextualType := checker.Checker_getContextualType(tc, ret.Expression, checker.ContextFlagsNone)
	if contextualType != nil &&
		c.isVoidReturningFunctionType(
			ret.Expression,
			contextualType,
		) && c.returnsThenable(ret.Expression) {
		c.ctx.ReportNode(ret.Expression, buildVoidReturnReturnValueMessage())
	}
}

func (c *noMisusedPromisesChecker) checkAssignment(node *ast.BinaryExpression) {
	if c.isGuaranteedNonCallable(node.Right, 0) {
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
	if !isPossiblyFunctionType(decl.Type) {
		return
	}

	if c.isGuaranteedNonCallable(decl.Initializer, 0) {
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
		c := &noMisusedPromisesChecker{
			ctx:  ctx,
			opts: opts,
		}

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
