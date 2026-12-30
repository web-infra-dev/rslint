package no_floating_promises

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_floating_promises.schema.json
var schemaJSON []byte

type NoFloatingPromisesOptions struct {
	AllowForKnownSafeCalls    []typeutil.TypeOrValueSpecifier
	AllowForKnownSafePromises []typeutil.TypeOrValueSpecifier
	CheckThenables            bool
	IgnoreIIFE                bool
	IgnoreVoid                bool
}

type cachedOptions NoFloatingPromisesOptions

var defaultNoFloatingPromisesOptions = NoFloatingPromisesOptions{
	IgnoreVoid: true,
}

func parseOptions(options []any) NoFloatingPromisesOptions {
	opts := defaultNoFloatingPromisesOptions
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allowForKnownSafeCalls"]); specifiers != nil {
		opts.AllowForKnownSafeCalls = specifiers
	}
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allowForKnownSafePromises"]); specifiers != nil {
		opts.AllowForKnownSafePromises = specifiers
	}
	if value, ok := optsMap["checkThenables"].(bool); ok {
		opts.CheckThenables = value
	}
	if value, ok := optsMap["ignoreIIFE"].(bool); ok {
		opts.IgnoreIIFE = value
	}
	if value, ok := optsMap["ignoreVoid"].(bool); ok {
		opts.IgnoreVoid = value
	}
	return opts
}

var messageBase = "Promises must be awaited, end with a call to .catch, or end with a call to .then with a rejection handler."

var messageBaseVoid = "Promises must be awaited, end with a call to .catch, end with a call to .then with a rejection handler" +
	" or be explicitly marked as ignored with the `void` operator."

var messageRejectionHandler = "A rejection handler that is not a function will be ignored."

func buildFloatingMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floating",
		Description: messageBase,
	}
}
func buildFloatingFixAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingFixAwait",
		Description: "Add await operator.",
	}
}
func buildFloatingFixVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingFixVoid",
		Description: "Add void operator to ignore.",
	}
}
func buildFloatingPromiseArrayMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingPromiseArray",
		Description: "An array of Promises may be unintentional. Consider handling the promises' fulfillment or rejection with Promise.all or similar.",
	}
}
func buildFloatingPromiseArrayVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id: "floatingPromiseArrayVoid",
		Description: "An array of Promises may be unintentional. Consider handling the promises' fulfillment or rejection with Promise.all or similar," +
			" or explicitly marking the expression as ignored with the `void` operator.",
	}
}
func buildFloatingUselessRejectionHandlerMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingUselessRejectionHandler",
		Description: messageBase + " " + messageRejectionHandler,
	}
}
func buildFloatingUselessRejectionHandlerVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingUselessRejectionHandlerVoid",
		Description: messageBaseVoid + " " + messageRejectionHandler,
	}
}
func buildFloatingVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingVoid",
		Description: messageBaseVoid,
	}
}

// Intrinsic types whose apparent type has no symbol, properties, or array/tuple
// structure, so they can never be a Promise, thenable, or array/tuple of Promises.
const nonPromiseTypeFlags = checker.TypeFlagsVoid |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny

type primitiveKind uint8

const (
	primString primitiveKind = iota
	primNumber
	primBoolean
	primBigInt
	primESSymbol
)

// apparentType matches checker.Checker_getApparentType while skipping the
// linkname call for non-mapped object types and plain unions, which are always
// their own apparent types.
func apparentType(tc *checker.Checker, t *checker.Type) *checker.Type {
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsObject != 0 && checker.Type_objectFlags(t)&checker.ObjectFlagsMapped == 0 {
		return t
	}
	if flags == checker.TypeFlagsUnion {
		return t
	}
	return checker.Checker_getApparentType(tc, t)
}

func hasSpreadAssignment(obj *ast.ObjectLiteralExpression) bool {
	if obj.Properties == nil {
		return false
	}
	for _, prop := range obj.Properties.Nodes {
		if prop.Kind == ast.KindSpreadAssignment {
			return true
		}
	}
	return false
}

func unionTypeParts(t *checker.Type, buf *[1]*checker.Type) []*checker.Type {
	if t == nil {
		return nil
	}
	if checker.Type_flags(t)&checker.TypeFlagsUnion != 0 {
		return t.Types()
	}
	buf[0] = t
	return buf[:]
}

func isHigherPrecedenceThanUnary(node *ast.Node) bool {
	operator := ast.KindUnknown
	if ast.IsBinaryExpression(node) {
		operator = node.AsBinaryExpression().OperatorToken.Kind
	}
	nodePrecedence := ast.GetOperatorPrecedence(node.Kind, operator, ast.OperatorPrecedenceFlagsNone)
	return nodePrecedence > ast.OperatorPrecedenceUnary
}

func isAsyncIife(node *ast.ExpressionStatement) bool {
	expr := ast.SkipParentheses(node.Expression)
	if !ast.IsCallExpression(expr) {
		return false
	}
	callee := ast.SkipParentheses(expr.AsCallExpression().Expression)
	return ast.IsArrowFunction(callee) || ast.IsFunctionExpression(callee)
}

type noFloatingPromisesCacheKey struct {
	checkThenables bool
}

// noFloatingPromisesCheckerCache holds shard-scoped global augmentation probe
// bitmasks keyed by checkThenables so mixed configs within one shard stay
// strictly isolated.
type noFloatingPromisesCheckerCache struct {
	primChecked uint8
	primUnsafe  uint8
	objChecked  bool
	objHasThen  bool
	fnChecked   bool
	fnHasThen   bool
}

type floatingPromisesState struct {
	ctx          rule.RuleContext
	opts         NoFloatingPromisesOptions
	prog         *program.Program
	checkerCache *rule.CheckerCache
	shared       *noFloatingPromisesCheckerCache

	// Fallback per-file memoization of typeutil.IsPromiseLike when CheckerCache is nil.
	promiseLikeCache map[*checker.Type]bool
}

func (s *floatingPromisesState) isPromiseLike(t *checker.Type) bool {
	if s.checkerCache != nil {
		flags := s.checkerCache.TypeFlags(t)
		if flags&rule.TypeFlagPromiseLikeKnown != 0 {
			return flags&rule.TypeFlagPromiseLikeValue != 0
		}
		res := typeutil.IsPromiseLike(s.getProgram(), s.ctx.TypeChecker, t)
		val := rule.TypeFlagPromiseLikeKnown
		if res {
			val |= rule.TypeFlagPromiseLikeValue
		}
		s.checkerCache.SetTypeFlags(t, rule.TypeFlagPromiseLikeKnown|rule.TypeFlagPromiseLikeValue, val)
		return res
	}
	if s.promiseLikeCache != nil {
		if cached, ok := s.promiseLikeCache[t]; ok {
			return cached
		}
	} else {
		s.promiseLikeCache = make(map[*checker.Type]bool, 8)
	}
	res := typeutil.IsPromiseLike(s.getProgram(), s.ctx.TypeChecker, t)
	s.promiseLikeCache[t] = res
	return res
}

func (s *floatingPromisesState) getProgram() *program.Program {
	if s.prog == nil {
		s.prog = program.FromContext(&s.ctx)
	}
	return s.prog
}

func (s *floatingPromisesState) primitiveCanBePromise(kind primitiveKind) bool {
	bit := uint8(1) << kind
	if s.shared.primChecked&bit != 0 {
		return s.shared.primUnsafe&bit != 0
	}
	unsafe := s.probePrimitive(kind)
	s.shared.primChecked |= bit
	if unsafe {
		s.shared.primUnsafe |= bit
	}
	return unsafe
}

func (s *floatingPromisesState) probePrimitive(kind primitiveKind) bool {
	tc := s.ctx.TypeChecker
	if tc == nil {
		return true
	}
	var (
		name     string
		primType *checker.Type
	)
	switch kind {
	case primString:
		name, primType = "String", tc.GetStringType()
	case primNumber:
		name, primType = "Number", tc.GetNumberType()
	case primBoolean:
		name, primType = "Boolean", tc.GetBooleanType()
	case primBigInt:
		name, primType = "BigInt", tc.GetBigIntType()
	case primESSymbol:
		name, primType = "Symbol", tc.GetESSymbolType()
	default:
		return true
	}

	// Only resolve the apparent type / base types for Promise inheritance when
	// the global primitive symbol actually has a class declaration or interface
	// heritage clause; in normal programs this avoids getBaseTypes (and avoids
	// clearing ObjectFlagsMembersResolved or resolving unused BigInt/Symbol libs).
	var apparent *checker.Type
	if typeutil.SymbolMayHaveBaseTypes(tc.GetGlobalSymbol(name, ast.SymbolFlagsType, nil)) {
		apparent = checker.Checker_getApparentType(tc, primType)
		if apparent != nil && s.isPromiseLike(apparent) {
			return true
		}
	}
	if s.opts.CheckThenables {
		if apparent == nil {
			apparent = checker.Checker_getApparentType(tc, primType)
		}
		if apparent != nil && checker.Checker_getPropertyOfType(tc, apparent, "then") != nil {
			return true
		}
	}
	return false
}

func (s *floatingPromisesState) objectCanBeThenable() bool {
	if !s.opts.CheckThenables {
		return false
	}
	if s.shared.objChecked {
		return s.shared.objHasThen
	}
	tc := s.ctx.TypeChecker
	if tc == nil {
		return true
	}
	s.shared.objChecked = true
	if emptyObj := checker.Checker_getApparentType(tc, tc.GetNonPrimitiveType()); emptyObj != nil {
		s.shared.objHasThen = checker.Checker_getPropertyOfType(tc, emptyObj, "then") != nil
	}
	return s.shared.objHasThen
}

func (s *floatingPromisesState) callableFunctionCanBeThenable() bool {
	if !s.opts.CheckThenables {
		return false
	}
	if s.shared.fnChecked {
		return s.shared.fnHasThen
	}
	tc := s.ctx.TypeChecker
	if tc == nil {
		return true
	}
	s.shared.fnChecked = true
	if s.objectCanBeThenable() {
		s.shared.fnHasThen = true
		return true
	}
	for _, name := range [...]string{"CallableFunction", "Function"} {
		if sym := tc.GetGlobalSymbol(name, ast.SymbolFlagsType, nil); sym != nil &&
			sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 {
			if declared := checker.Checker_getDeclaredTypeOfSymbol(tc, sym); declared != nil &&
				checker.Checker_getPropertyOfType(tc, declared, "then") != nil {
				s.shared.fnHasThen = true
				return true
			}
		}
	}
	return false
}

func (s *floatingPromisesState) isSafeNonPromiseFlags(flags checker.TypeFlags) bool {
	if flags&nonPromiseTypeFlags != 0 {
		return true
	}
	if flags&(checker.TypeFlagsNonPrimitive|checker.TypeFlagsUnknown) != 0 {
		return !s.objectCanBeThenable()
	}
	// Exclude TypeFlagsStringMapping because an invalid Uppercase<Promise<T>>
	// can constrain back to Promise<T>.
	if flags&(checker.TypeFlagsString|checker.TypeFlagsStringLiteral|checker.TypeFlagsTemplateLiteral) != 0 {
		return !s.primitiveCanBePromise(primString)
	}
	if flags&checker.TypeFlagsNumberLike != 0 {
		return !s.primitiveCanBePromise(primNumber)
	}
	if flags&checker.TypeFlagsBooleanLike != 0 {
		return !s.primitiveCanBePromise(primBoolean)
	}
	if flags&checker.TypeFlagsBigIntLike != 0 {
		return !s.primitiveCanBePromise(primBigInt)
	}
	if flags&checker.TypeFlagsESSymbolLike != 0 {
		return !s.primitiveCanBePromise(primESSymbol)
	}
	if flags&checker.TypeFlagsEnumLiteral != 0 {
		return !s.primitiveCanBePromise(primString) && !s.primitiveCanBePromise(primNumber)
	}
	return false
}

// Skip callback inference only when every overload has a safe result.
// Resolving signature return types here can instantiate unused overloads.
func (s *floatingPromisesState) canSkipCallbackCall(calleeType *checker.Type) bool {
	// TypeScript can synthesize a different signature for a union of array methods.
	if !utils.IsObjectType(calleeType) || calleeType.ObjectFlags()&checker.ObjectFlagsMapped != 0 {
		return false
	}
	tc := s.ctx.TypeChecker
	sigs := tc.GetSignaturesOfType(calleeType, checker.SignatureKindCall)
	for _, sig := range sigs {
		// TypeScript can give a synthetic signature a placeholder `any`
		// annotation unrelated to its actual return type.
		decl := sig.Declaration()
		if decl == nil || ast.NodeIsSynthesized(decl) {
			return false
		}
		result := ast.GetTypeAnnotationNode(decl)
		if result == nil || ast.NodeIsSynthesized(result) {
			return false
		}
		if ast.IsKeywordTypeNode(result) {
			// A keyword needs no substitution, but its global interface may
			// have been augmented to be promise-like.
			if !s.isSafeNonPromiseFlags(checker.Type_flags(tc.GetTypeFromTypeNode(result))) {
				return false
			}
			continue
		}
		if !s.isNonPromiseInterface(result) {
			return false
		}
	}
	return len(sigs) != 0
}

func (s *floatingPromisesState) isNonPromiseInterface(result *ast.TypeNode) bool {
	if s.opts.CheckThenables || !ast.IsTypeReferenceNode(result) {
		return false
	}

	// A direct interface reference keeps its identity after substitution.
	// Resolve just that symbol, leaving type arguments and aliases to TypeScript.
	tc := s.ctx.TypeChecker
	symbol := tc.GetSymbolAtLocation(result.AsTypeReferenceNode().TypeName)
	if symbol == nil ||
		symbol.Flags()&ast.SymbolFlagsInterface == 0 ||
		symbol.Flags()&ast.SymbolFlagsTypeAlias != 0 ||
		typeutil.SymbolMayHaveBaseTypes(symbol) {
		return false
	}
	declared := tc.GetDeclaredTypeOfSymbol(symbol)
	return !tc.IsArrayType(declared) && !s.isPromiseLike(declared)
}

func (s *floatingPromisesState) canSkipBinary(op ast.Kind) bool {
	switch op {
	case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
		ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
		ast.KindLessThanToken, ast.KindGreaterThanToken,
		ast.KindLessThanEqualsToken, ast.KindGreaterThanEqualsToken,
		ast.KindInstanceOfKeyword, ast.KindInKeyword:
		return !s.primitiveCanBePromise(primBoolean)
	case ast.KindMinusToken, ast.KindAsteriskToken, ast.KindAsteriskAsteriskToken,
		ast.KindSlashToken, ast.KindPercentToken,
		ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken,
		ast.KindBarToken, ast.KindCaretToken, ast.KindAmpersandToken:
		return !s.primitiveCanBePromise(primNumber) && !s.primitiveCanBePromise(primBigInt)
	case ast.KindPlusToken:
		return !s.primitiveCanBePromise(primNumber) &&
			!s.primitiveCanBePromise(primBigInt) &&
			!s.primitiveCanBePromise(primString)
	}
	return false
}

func (s *floatingPromisesState) canSkipSyntactic(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression, ast.KindTypeOfExpression:
		return !s.primitiveCanBePromise(primString)
	case ast.KindNumericLiteral:
		return !s.primitiveCanBePromise(primNumber)
	case ast.KindBigIntLiteral:
		return !s.primitiveCanBePromise(primBigInt)
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindDeleteExpression:
		return !s.primitiveCanBePromise(primBoolean)
	case ast.KindPrefixUnaryExpression:
		switch node.AsPrefixUnaryExpression().Operator {
		case ast.KindExclamationToken:
			return !s.primitiveCanBePromise(primBoolean)
		case ast.KindPlusToken:
			return !s.primitiveCanBePromise(primNumber)
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return !s.primitiveCanBePromise(primNumber) && !s.primitiveCanBePromise(primBigInt)
		}
	case ast.KindPostfixUnaryExpression:
		return !s.primitiveCanBePromise(primNumber) && !s.primitiveCanBePromise(primBigInt)
	case ast.KindArrowFunction:
		return !s.callableFunctionCanBeThenable()
	case ast.KindFunctionExpression:
		// Named function expressions can have self-referential property assignments
		// (e.g. `(function f() { f.then = ... })`), so only skip unnamed ones.
		if node.Name() == nil {
			return !s.callableFunctionCanBeThenable()
		}
	case ast.KindObjectLiteralExpression:
		// Under checkThenables, `{ then(a, b) {} }` can be a thenable.
		// With a spread assignment, `{ ...t }` for generic `T extends Promise<...>`
		// produces an intersection `T & {}` that is Promise-like.
		if !s.opts.CheckThenables && !hasSpreadAssignment(node.AsObjectLiteralExpression()) {
			return true
		}
	}
	return false
}

func (s *floatingPromisesState) addAwait(
	expression *ast.Expression,
	node *ast.ExpressionStatement,
) []rule.RuleFix {
	if ast.IsVoidExpression(expression) {
		voidTokenRange := scanner.GetRangeOfTokenAtPosition(s.ctx.SourceFile, expression.Pos())
		return []rule.RuleFix{rule.RuleFixReplaceRange(voidTokenRange, "await")}
	}
	if isHigherPrecedenceThanUnary(node.Expression) {
		return []rule.RuleFix{rule.RuleFixInsertBefore(s.ctx.SourceFile, &node.Node, "await ")}
	}
	return []rule.RuleFix{
		rule.RuleFixInsertBefore(s.ctx.SourceFile, &node.Node, "await ("),
		rule.RuleFixInsertAfter(expression, ")"),
	}
}

func (s *floatingPromisesState) hasMatchingSignature(
	t *checker.Type,
	matcher func(signature *checker.Signature) bool,
) bool {
	for _, part := range utils.UnionTypeParts(t) {
		if utils.Some(utils.GetCallSignatures(s.ctx.TypeChecker, part), matcher) {
			return true
		}
	}
	return false
}

func (s *floatingPromisesState) isFunctionParam(
	param *ast.Symbol,
	node *ast.Node,
) bool {
	t := checker.Checker_getApparentType(s.ctx.TypeChecker, s.ctx.TypeChecker.GetTypeOfSymbolAtLocation(param, node))
	for _, part := range utils.UnionTypeParts(t) {
		if len(utils.GetCallSignatures(s.ctx.TypeChecker, part)) != 0 {
			return true
		}
	}
	return false
}

func (s *floatingPromisesState) isPromiseLikeWithApparent(node *ast.Node, t *checker.Type, apparent *checker.Type) bool {
	if t == nil || s.isSafeNonPromiseFlags(checker.Type_flags(t)) {
		return false
	}

	// The highest priority is to allow anything allowlisted
	if len(s.opts.AllowForKnownSafePromises) > 0 && typeutil.TypeMatchesSomeSpecifier(
		t,
		s.opts.AllowForKnownSafePromises,
		nil,
		s.getProgram(),
	) {
		return false
	}

	// Otherwise, we always consider the built-in Promise to be Promise-like...
	if apparent == nil {
		apparent = apparentType(s.ctx.TypeChecker, t)
	}
	var singlePart [1]*checker.Type
	typeParts := unionTypeParts(apparent, &singlePart)
	hasCandidate := false
	for _, typePart := range typeParts {
		if typePart == nil || s.isSafeNonPromiseFlags(checker.Type_flags(typePart)) {
			continue
		}
		hasCandidate = true
		if s.isPromiseLike(typePart) {
			return true
		}
	}

	// ...and only check all Thenables if explicitly told to
	if !s.opts.CheckThenables || !hasCandidate {
		return false
	}

	return s.hasThenablePart(node, typeParts)
}

// Modified from tsutils.isThenable() to only consider thenables which can be
// rejected/caught via a second parameter. Original source (MIT licensed):
//
//	https://github.com/ajafff/tsutils/blob/49d0d31050b44b81e918eae4fbaf1dfe7b7286af/util/type.ts#L95-L125
func (s *floatingPromisesState) hasThenablePart(node *ast.Node, typeParts []*checker.Type) bool {
	for _, typePart := range typeParts {
		if typePart == nil || s.isSafeNonPromiseFlags(checker.Type_flags(typePart)) {
			continue
		}
		then := checker.Checker_getPropertyOfType(s.ctx.TypeChecker, typePart, "then")
		if then == nil {
			continue
		}

		thenType := s.ctx.TypeChecker.GetTypeOfSymbolAtLocation(then, node)
		if s.hasMatchingSignature(
			thenType,
			func(signature *checker.Signature) bool {
				params := checker.Signature_parameters(signature)
				return len(params) >= 2 && s.isFunctionParam(params[0], node) && s.isFunctionParam(params[1], node)
			}) {
			return true
		}
	}
	return false
}

func firstTypeArgument(typeArgs []*checker.Type) *checker.Type {
	if len(typeArgs) == 0 {
		return nil
	}
	return typeArgs[0]
}

func (s *floatingPromisesState) isApparentPromiseArray(node *ast.Node, apparent *checker.Type) bool {
	if apparent == nil || checker.Type_objectFlags(apparent)&checker.ObjectFlagsReference == 0 {
		return false
	}
	if checker.Checker_isArrayType(s.ctx.TypeChecker, apparent) {
		return s.isPromiseLikeWithApparent(
			node,
			firstTypeArgument(checker.Checker_getTypeArguments(s.ctx.TypeChecker, apparent)),
			nil,
		)
	}
	if checker.IsTupleType(apparent) {
		for _, tupleElementType := range checker.Checker_getTypeArguments(s.ctx.TypeChecker, apparent) {
			if s.isPromiseLikeWithApparent(node, tupleElementType, nil) {
				return true
			}
		}
	}
	return false
}

func (s *floatingPromisesState) isPromiseArray(node *ast.Node, t *checker.Type) bool {
	var singlePart [1]*checker.Type
	for _, typePart := range unionTypeParts(t, &singlePart) {
		if typePart == nil {
			continue
		}
		partFlags := checker.Type_flags(typePart)
		if partFlags&checker.TypeFlagsObject != 0 {
			objFlags := checker.Type_objectFlags(typePart)
			if objFlags&(checker.ObjectFlagsReference|checker.ObjectFlagsMapped) == 0 {
				continue
			}
			if objFlags&checker.ObjectFlagsMapped == 0 {
				if s.isApparentPromiseArray(node, typePart) {
					return true
				}
				continue
			}
		} else if partFlags&(checker.TypeFlagsInstantiable|checker.TypeFlagsIntersection) == 0 {
			continue
		}
		if s.isApparentPromiseArray(node, apparentType(s.ctx.TypeChecker, typePart)) {
			return true
		}
	}
	return false
}

func (s *floatingPromisesState) isKnownSafePromiseReturnWithType(callExpr *ast.CallExpression, calleeType *checker.Type) bool {
	// Get callee names for matching export aliases
	// e.g., `export { test as it }` where type's symbol is "test" but callee is "it"
	var calleeNames []string
	callee := ast.SkipParentheses(callExpr.Expression)
	if ast.IsIdentifier(callee) {
		calleeNames = append(calleeNames, callee.Text())
	} else if ast.IsPropertyAccessExpression(callee) {
		calleeNames = append(calleeNames, callee.AsPropertyAccessExpression().Name().Text())
	}

	return typeutil.TypeMatchesSomeSpecifierWithCalleeNames(
		calleeType,
		s.opts.AllowForKnownSafeCalls,
		nil,
		s.getProgram(),
		calleeNames,
	)
}

func (s *floatingPromisesState) isValidRejectionHandler(rejectionHandler *ast.Node) bool {
	return len(utils.GetCallSignatures(s.ctx.TypeChecker, s.ctx.TypeChecker.GetTypeAtLocation(rejectionHandler))) > 0
}

func (s *floatingPromisesState) isUnhandledPromise(
	node *ast.Node,
	checkSafeCalls bool,
) (
	bool, // isUnhandled
	bool, // nonFunctionHandler
	bool, // promiseArray
) {
	node = ast.SkipParentheses(node)
	switch node.Kind {
	case ast.KindCallExpression:
		callee := node.Expression()
		// In tsgo's checkCallExpression, `super(...)` unconditionally evaluates
		// to `void` after resolving constructor signatures and arguments.
		if callee.Kind == ast.KindSuperKeyword {
			return false, false, false
		}
		// Preserve getTypeOfNode's guards before checking a callee directly.
		// In particular, import.defer and import.source are not expressions.
		if node.Flags&ast.NodeFlagsInWithStatement != 0 || !ast.IsExpressionNode(callee) {
			break
		}
		var calleeType *checker.Type
		if checkSafeCalls {
			// Check only the callee in its source context. A quick type query can
			// lose that context, and resolving the call forces its parameter types.
			calleeType = checker.Checker_checkExpressionEx(s.ctx.TypeChecker, callee, checker.CheckModeTypeOnly)
			if s.isKnownSafePromiseReturnWithType(node.AsCallExpression(), calleeType) {
				return false, false, false
			}
		}
		// Ordinary calls already have a quick path in TypeScript. Only inspect
		// the callee early when we can avoid checking an inline callback body.
		if utils.Some(node.Arguments(), ast.IsFunctionExpressionOrArrowFunction) && ast.IsDottedName(callee) &&
			(!ast.IsInJSFile(node) || !ast.IsRequireCall(node, false)) {
			if calleeType == nil {
				calleeType = s.ctx.TypeChecker.GetTypeAtLocation(callee)
			}
			if s.canSkipCallbackCall(calleeType) {
				return false, false, false
			}
		}
	case ast.KindBinaryExpression:
		expr := node.AsBinaryExpression()
		op := expr.OperatorToken.Kind
		if ast.IsAssignmentOperator(op) && ast.IsLeftHandSideExpression(expr.Left) {
			return false, false, false
		}
		// Any child in a comma expression could return a potentially unhandled
		// promise, so we check them all regardless of whether the final returned
		// value is promise-like.
		if op == ast.KindCommaToken {
			isUnhandled, nonFunctionHandler, promiseArray := s.isUnhandledPromise(expr.Left, false)
			if isUnhandled {
				return isUnhandled, nonFunctionHandler, promiseArray
			}
			return s.isUnhandledPromise(expr.Right, false)
		}
		if s.canSkipBinary(op) {
			return false, false, false
		}
	case ast.KindVoidExpression:
		if s.opts.IgnoreVoid {
			return false, false, false
		}
		// Similarly, a `void` expression always returns undefined, so we need to
		// see what's inside it without checking the type of the overall expression.
		return s.isUnhandledPromise(node.Expression(), false)
	case ast.KindNullKeyword:
		return false, false, false
	case ast.KindIdentifier, ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression, ast.KindAwaitExpression,
		ast.KindConditionalExpression:
		// Non-skippable expressions fall straight through to GetTypeAtLocation.
	default:
		if s.canSkipSyntactic(node) {
			return false, false, false
		}
	}

	// Check the type. At this point it can't be unhandled if it isn't a promise
	// or array thereof.
	nodeType := s.ctx.TypeChecker.GetTypeAtLocation(node)
	if nodeType == nil {
		return false, false, false
	}
	flags := checker.Type_flags(nodeType)
	if s.isSafeNonPromiseFlags(flags) {
		return false, false, false
	}

	if flags&checker.TypeFlagsUnion == 0 {
		apparent := apparentType(s.ctx.TypeChecker, nodeType)
		if s.isApparentPromiseArray(node, apparent) {
			return true, false, true
		}

		// await expression addresses promises, but not promise arrays.
		if ast.IsAwaitExpression(node) {
			// you would think this wouldn't be strictly necessary, since we're
			// anyway checking the type of the expression, but, unfortunately TS
			// reports the result of `await (promise as Promise<number> & number)`
			// as `Promise<number> & number` instead of `number`.
			return false, false, false
		}

		if !s.isPromiseLikeWithApparent(node, nodeType, apparent) {
			return false, false, false
		}
	} else if flags == checker.TypeFlagsUnion {
		isAwait := ast.IsAwaitExpression(node)
		allowSafeChecked := false
		allowSafeMatched := false
		foundPromise := false
		hasCandidate := false
		typeParts := nodeType.Types()
		for _, typePart := range typeParts {
			if typePart == nil {
				continue
			}
			partFlags := checker.Type_flags(typePart)
			if s.isSafeNonPromiseFlags(partFlags) {
				continue
			}
			if partFlags&checker.TypeFlagsObject != 0 {
				objFlags := checker.Type_objectFlags(typePart)
				if objFlags&checker.ObjectFlagsMapped != 0 {
					if s.isApparentPromiseArray(node, apparentType(s.ctx.TypeChecker, typePart)) {
						return true, false, true
					}
				} else if objFlags&checker.ObjectFlagsReference != 0 {
					if s.isApparentPromiseArray(node, typePart) {
						return true, false, true
					}
				}
			} else if partFlags&(checker.TypeFlagsInstantiable|checker.TypeFlagsIntersection) != 0 {
				if s.isApparentPromiseArray(node, apparentType(s.ctx.TypeChecker, typePart)) {
					return true, false, true
				}
			}
			if isAwait || allowSafeMatched {
				continue
			}
			if !allowSafeChecked && len(s.opts.AllowForKnownSafePromises) > 0 {
				allowSafeChecked = true
				if typeutil.TypeMatchesSomeSpecifier(
					nodeType,
					s.opts.AllowForKnownSafePromises,
					nil,
					s.getProgram(),
				) {
					allowSafeMatched = true
					continue
				}
			}
			hasCandidate = true
			if !foundPromise && s.isPromiseLike(typePart) {
				foundPromise = true
			}
		}
		if isAwait || allowSafeMatched {
			return false, false, false
		}
		if !foundPromise {
			if !s.opts.CheckThenables || !hasCandidate || !s.hasThenablePart(node, typeParts) {
				return false, false, false
			}
		}
	} else {
		if s.isPromiseArray(node, nodeType) {
			return true, false, true
		}

		// await expression addresses promises, but not promise arrays.
		if ast.IsAwaitExpression(node) {
			return false, false, false
		}

		if !s.isPromiseLikeWithApparent(node, nodeType, nil) {
			return false, false, false
		}
	}

	if ast.IsCallExpression(node) {
		// If the outer expression is a call, a `.catch()` or `.then()` with
		// rejection handler handles the promise.
		callExpr := node.AsCallExpression()
		callee := ast.SkipParentheses(callExpr.Expression)
		if ast.IsAccessExpression(callee) {
			// TODO(port): getStaticMemberAccessValue -> GetAccessedPropertyName is an
			// enhancement, we should probably add tests for it
			// const methodName = getStaticMemberAccessValue(callee, context);
			methodName, _ := checker.Checker_getAccessedPropertyName(s.ctx.TypeChecker, callee)

			var args []*ast.Node
			if callExpr.Arguments != nil {
				args = callExpr.Arguments.Nodes
			}
			if methodName == "catch" && len(args) >= 1 && !ast.IsSpreadElement(args[0]) {
				if s.isValidRejectionHandler(args[0]) {
					return false, false, false
				}
				return true, true, false
			}
			if methodName == "then" && len(args) >= 2 && !ast.IsSpreadElement(args[0]) && !ast.IsSpreadElement(args[1]) {
				if s.isValidRejectionHandler(args[1]) {
					return false, false, false
				}
				return true, true, false
			}
			// `x.finally()` is transparent to resolution of the promise, so check `x`.
			// ("object" in this context is the `x` in `x.finally()`)
			if methodName == "finally" {
				return s.isUnhandledPromise(callee.Expression(), false)
			}
		}

		// All other cases are unhandled.
		return true, false, false
	}

	if node.Kind == ast.KindConditionalExpression {
		expr := node.AsConditionalExpression()
		// We must be getting the promise-like value from one of the branches of the
		// ternary. Check them directly.
		isUnhandled, nonFunctionHandler, promiseArray := s.isUnhandledPromise(expr.WhenFalse, false)
		if isUnhandled {
			return isUnhandled, nonFunctionHandler, promiseArray
		}
		return s.isUnhandledPromise(expr.WhenTrue, false)
	}

	if ast.IsLogicalOrCoalescingBinaryExpression(node) {
		expr := node.AsBinaryExpression()
		isUnhandled, nonFunctionHandler, promiseArray := s.isUnhandledPromise(expr.Left, false)
		if isUnhandled {
			return isUnhandled, nonFunctionHandler, promiseArray
		}
		return s.isUnhandledPromise(expr.Right, false)
	}

	// Anything else is unhandled.
	return true, false, false
}

func (s *floatingPromisesState) checkExpressionStatement(node *ast.Node) {
	exprStatement := node.AsExpressionStatement()

	if s.opts.IgnoreIIFE && isAsyncIife(exprStatement) {
		return
	}

	expression := ast.SkipParentheses(exprStatement.Expression)

	isUnhandled, nonFunctionHandler, promiseArray := s.isUnhandledPromise(expression, len(s.opts.AllowForKnownSafeCalls) > 0)

	if !isUnhandled {
		return
	}
	if promiseArray {
		var msg rule.RuleMessage
		if s.opts.IgnoreVoid {
			msg = buildFloatingPromiseArrayVoidMessage()
		} else {
			msg = buildFloatingPromiseArrayMessage()
		}
		s.ctx.ReportNode(node, msg)
	} else if s.opts.IgnoreVoid {
		var msg rule.RuleMessage
		if nonFunctionHandler {
			msg = buildFloatingUselessRejectionHandlerVoidMessage()
		} else {
			msg = buildFloatingVoidMessage()
		}

		s.ctx.ReportNodeWithDeferredSuggestions(node, msg, func() []rule.RuleSuggestion {
			var voidFixes []rule.RuleFix
			if isHigherPrecedenceThanUnary(exprStatement.Expression) {
				voidFixes = []rule.RuleFix{rule.RuleFixInsertBefore(s.ctx.SourceFile, node, "void ")}
			} else {
				voidFixes = []rule.RuleFix{
					rule.RuleFixInsertBefore(s.ctx.SourceFile, node, "void ("),
					rule.RuleFixInsertAfter(expression, ")"),
				}
			}
			return []rule.RuleSuggestion{
				{
					Message:  buildFloatingFixVoidMessage(),
					FixesArr: voidFixes,
				},
				{
					Message:  buildFloatingFixAwaitMessage(),
					FixesArr: s.addAwait(expression, exprStatement),
				},
			}
		})
	} else {
		var msg rule.RuleMessage
		if nonFunctionHandler {
			msg = buildFloatingUselessRejectionHandlerMessage()
		} else {
			msg = buildFloatingMessage()
		}
		s.ctx.ReportNodeWithDeferredSuggestions(node, msg, func() []rule.RuleSuggestion {
			return []rule.RuleSuggestion{
				{
					Message:  buildFloatingFixAwaitMessage(),
					FixesArr: s.addAwait(expression, exprStatement),
				},
			}
		})
	}
}

var NoFloatingPromisesRule = rule.CreateRule(rule.Rule{
	Name:             "no-floating-promises",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts NoFloatingPromisesOptions
		if len(options) == 0 {
			opts = defaultNoFloatingPromisesOptions
		} else {
			opts = NoFloatingPromisesOptions(rule.CachedByOptions(ctx, options, func() cachedOptions {
				return cachedOptions(parseOptions(options))
			}))
		}
		shared := rule.CachedByChecker(ctx, noFloatingPromisesCacheKey{checkThenables: opts.CheckThenables}, func() *noFloatingPromisesCheckerCache {
			return &noFloatingPromisesCheckerCache{}
		})
		state := &floatingPromisesState{
			ctx:          ctx,
			opts:         opts,
			checkerCache: ctx.CheckerCache(),
			shared:       shared,
		}
		return rule.RuleListeners{
			ast.KindExpressionStatement: state.checkExpressionStatement,
		}
	},
})
