package no_misused_promises

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_misused_promises.schema.json
var schemaJSON []byte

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
)

func classToArgMask(class uint8) uint8 {
	if class&typeClassThenable != 0 {
		return argThenable
	}
	if class&typeClassVoid != 0 {
		return argVoid
	}
	return 0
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

const (
	// Intrinsic types whose apparent type never has call signatures in tsgo.
	neverCallableTypeFlags = checker.TypeFlagsVoid |
		checker.TypeFlagsUndefined |
		checker.TypeFlagsNull |
		checker.TypeFlagsNever |
		checker.TypeFlagsAny |
		checker.TypeFlagsUnknown |
		checker.TypeFlagsNonPrimitive
)

type noMisusedPromisesSharedKey struct{}

// noMisusedPromisesSharedCache holds shard-scoped, checker-invariant,
// location-independent, and option-independent memo tables owned by one
// exclusive *checker.Checker lease via [rule.CachedByChecker].
type noMisusedPromisesSharedCache struct {
	nonCallable    typescriptutil.NonCallableChecker
	thenableProbed typescriptutil.GlobalKindMask
	thenableResult typescriptutil.GlobalKindMask

	// Memoization of function-type classification (void vs thenable return).
	// Entries are only stored when !nodeSensitive || !locationSensitive so
	// control-flow-narrowed results never enter the cache.
	typeClassCache map[*checker.Type]uint8
	// Fallback when CheckerCache is nil (direct unit tests).
	typeNoThen map[*checker.Type]struct{}
	// Memoization for non-generic, non-rest signatures: true means every
	// parameter has neither void nor thenable call signatures and is
	// location-insensitive; false means the signature was already inspected and
	// cannot use the fast skip.
	sigAllNonFn map[*checker.Signature]bool
}

func (s *noMisusedPromisesSharedCache) setTypeClass(t *checker.Type, entry uint8) {
	if s.typeClassCache == nil {
		s.typeClassCache = make(map[*checker.Type]uint8, 32)
	} else if len(s.typeClassCache) >= rule.CheckerCacheMaxEntries {
		if _, exists := s.typeClassCache[t]; !exists {
			clear(s.typeClassCache)
		}
	}
	s.typeClassCache[t] = entry
}

func (s *noMisusedPromisesSharedCache) setSigAllNonFn(sig *checker.Signature, val bool) {
	if s.sigAllNonFn == nil {
		s.sigAllNonFn = make(map[*checker.Signature]bool, 32)
	} else if len(s.sigAllNonFn) >= rule.CheckerCacheMaxEntries {
		if _, exists := s.sigAllNonFn[sig]; !exists {
			clear(s.sigAllNonFn)
		}
	}
	s.sigAllNonFn[sig] = val
}

// noMisusedPromisesChecker holds all per-file state so listeners share a single
// allocation instead of allocating separate closure environments per helper.
type noMisusedPromisesChecker struct {
	ctx          rule.RuleContext
	opts         NoMisusedPromisesOptions
	checkerCache *rule.CheckerCache
	shared       *noMisusedPromisesSharedCache

	checkedNodes map[*ast.Node]struct{}

	// 1-entry cache for the enclosing ObjectLiteralExpression's contextual type.
	lastObjLiteral        *ast.Node
	lastObjContextualType *checker.Type
}

func (c *noMisusedPromisesChecker) objectLiteralContextualType(objLit *ast.Node) *checker.Type {
	if c.lastObjLiteral != objLit {
		c.lastObjLiteral = objLit
		c.lastObjContextualType = c.ctx.TypeChecker.GetContextualType(objLit, checker.ContextFlagsNone)
	}
	return c.lastObjContextualType
}

func (c *noMisusedPromisesChecker) isNonCallableType(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&neverCallableTypeFlags != 0 {
		return true
	}
	switch {
	case flags&(checker.TypeFlagsString|checker.TypeFlagsStringLiteral) != 0:
		return !c.shared.nonCallable.IsGlobalCallable(c.ctx.TypeChecker, typescriptutil.GlobalKindString)
	case flags&checker.TypeFlagsNumberLike != 0:
		return !c.shared.nonCallable.IsGlobalCallable(c.ctx.TypeChecker, typescriptutil.GlobalKindNumber)
	case flags&checker.TypeFlagsBooleanLike != 0:
		return !c.shared.nonCallable.IsGlobalCallable(c.ctx.TypeChecker, typescriptutil.GlobalKindBoolean)
	case flags&checker.TypeFlagsBigIntLike != 0:
		return !c.shared.nonCallable.IsGlobalCallable(c.ctx.TypeChecker, typescriptutil.GlobalKindBigInt)
	}
	return false
}

func (c *noMisusedPromisesChecker) isNotThenableByFlags(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&utils.NeverThenableTypeFlags != 0 {
		return true
	}
	switch {
	case flags&(checker.TypeFlagsString|checker.TypeFlagsStringLiteral) != 0:
		return !c.isGlobalHasThen(typescriptutil.GlobalKindString)
	case flags&checker.TypeFlagsNumberLike != 0:
		return !c.isGlobalHasThen(typescriptutil.GlobalKindNumber)
	case flags&checker.TypeFlagsBooleanLike != 0:
		return !c.isGlobalHasThen(typescriptutil.GlobalKindBoolean)
	case flags&checker.TypeFlagsBigIntLike != 0:
		return !c.isGlobalHasThen(typescriptutil.GlobalKindBigInt)
	}
	return false
}

func (c *noMisusedPromisesChecker) isTypeKnownNoThen(t *checker.Type) bool {
	if c.checkerCache != nil {
		flags := c.checkerCache.TypeFlags(t)
		return flags&(rule.TypeFlagNoThenKnown|rule.TypeFlagNoThenValue) == (rule.TypeFlagNoThenKnown | rule.TypeFlagNoThenValue)
	}
	_, ok := c.shared.typeNoThen[t]
	return ok
}

func (c *noMisusedPromisesChecker) markNoThen(t *checker.Type) {
	if c.checkerCache != nil {
		c.checkerCache.SetTypeFlags(t, rule.TypeFlagNoThenKnown|rule.TypeFlagNoThenValue, rule.TypeFlagNoThenKnown|rule.TypeFlagNoThenValue)
		return
	}
	if c.shared.typeNoThen == nil {
		c.shared.typeNoThen = make(map[*checker.Type]struct{}, 16)
	}
	c.shared.typeNoThen[t] = struct{}{}
}

func (c *noMisusedPromisesChecker) isGlobalHasThen(kind typescriptutil.GlobalKindMask) bool {
	if c.shared.thenableProbed&kind != 0 {
		return c.shared.thenableResult&kind != 0
	}
	c.shared.thenableProbed |= kind
	if t := typescriptutil.GlobalApparentType(c.ctx.TypeChecker, kind); t != nil && checker.Checker_getPropertyOfType(c.ctx.TypeChecker, t, "then") != nil {
		c.shared.thenableResult |= kind
		return true
	}
	return false
}

func (c *noMisusedPromisesChecker) isGuaranteedNonCallable(expr *ast.Node) bool {
	return c.shared.nonCallable.IsGuaranteedNonCallable(c.ctx.TypeChecker, expr)
}

func (c *noMisusedPromisesChecker) isGuaranteedNotAlwaysThenable(expr *ast.Node) bool {
	kinds, ok := typescriptutil.SyntacticGlobalKinds(expr, false)
	if !ok {
		return false
	}
	if kinds == 0 {
		return true
	}
	if c.shared.thenableProbed&kinds == kinds {
		return c.shared.thenableResult&kinds == 0
	}
	for bit := typescriptutil.GlobalKindMask(1); kinds != 0; bit <<= 1 {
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
// and at least one returns void, or 0 otherwise. Also reports whether the
// result could depend on narrowing at node.
func (c *noMisusedPromisesChecker) classifyFunctionTypeEx(node *ast.Node, t *checker.Type) (class uint8, locationSensitive bool) {
	if t == nil || c.isNonCallableType(t) {
		return 0, false
	}
	nodeSensitive := isLocationSensitiveNode(node)
	if cached, ok := c.shared.typeClassCache[t]; ok && (cached&typeClassLocationSensitive == 0 || !nodeSensitive) {
		return cached & (typeClassVoid | typeClassThenable), cached&typeClassLocationSensitive != 0
	}

	tc := c.ctx.TypeChecker
	for _, part := range utils.UnionTypeParts(t) {
		if c.isNonCallableType(part) {
			continue
		}
		for _, sig := range utils.GetCallSignatures(tc, part) {
			returnType := checker.Checker_getReturnTypeOfSignature(tc, sig)
			thenable, usedLocation := utils.CheckThenableType(tc, node, returnType)
			locationSensitive = locationSensitive || usedLocation
			if thenable {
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
		entry := class
		if locationSensitive {
			entry |= typeClassLocationSensitive
		}
		c.shared.setTypeClass(t, entry)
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

func (c *noMisusedPromisesChecker) expectsVoidCallback(node *ast.Node) bool {
	target := c.ctx.TypeChecker.GetContextualType(node, checker.ContextFlagsNone)
	return target != nil && c.isVoidReturningFunctionType(node, target)
}

// Inferred properties and return values often have no contextual type.
// Check the target before walking the overloads of the supplied function.
func (c *noMisusedPromisesChecker) isThenableInVoidContext(expr *ast.Node) bool {
	return !c.isGuaranteedNonCallable(expr) && c.expectsVoidCallback(expr) && c.returnsThenable(expr)
}

func (c *noMisusedPromisesChecker) checkCallExpression(node *ast.Node) {
	args := node.Arguments()
	if len(args) == 0 {
		return
	}
	c.checkArguments(node)
	c.checkArrayPredicates(node)
}

func (c *noMisusedPromisesChecker) checkArrayPredicates(node *ast.Node) {
	expr := node.AsCallExpression()
	if expr.Arguments == nil || len(expr.Arguments.Nodes) == 0 {
		return
	}
	// Fast-reject non-member calls (e.g. foo(cb), super(), import())
	// without entering IsArrayMethodCalleeWithPredicate or probing globals.
	callee := utils.ESTreeCallCallee(expr.Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return
	}
	callback := expr.Arguments.Nodes[0]
	if c.isGuaranteedNonCallable(callback) {
		return
	}
	if !typescriptutil.IsArrayMethodCalleeWithPredicate(c.ctx, callee) {
		return
	}
	if c.returnsThenable(callback) {
		c.ctx.ReportNode(callback, buildPredicateMessage())
	}
}

// Named values can rule out a callback without resolving the enclosing call
// or JSX component. Leave return types untouched until we find a void target.
func (c *noMisusedPromisesChecker) canSkipCallbackReference(node *ast.Node) bool {
	if !ast.IsDottedName(node) {
		return false
	}
	tc := c.ctx.TypeChecker
	// A function declaration is already known to be callable.
	if ast.IsIdentifier(node) && utils.IsSymbolFlagSet(tc.GetResolvedSymbol(node), ast.SymbolFlagsFunction) {
		return false
	}
	rawType := tc.GetTypeAtLocation(node)
	if rawType == nil || c.isNonCallableType(rawType) {
		return true
	}
	t := tc.GetApparentType(rawType)
	if class, ok := c.shared.typeClassCache[t]; ok && class&typeClassLocationSensitive == 0 {
		return class&typeClassThenable == 0
	}
	return !utils.HasCallableConstituent(tc, t)
}

func (c *noMisusedPromisesChecker) hasThenableCallback(thenProp *ast.Symbol, node *ast.Node) bool {
	tc := c.ctx.TypeChecker
	thenType := tc.GetTypeOfSymbolAtLocation(thenProp, node)
	for _, thenSubType := range utils.UnionTypeParts(thenType) {
		for _, signature := range utils.GetCallSignatures(tc, thenSubType) {
			params := checker.Signature_parameters(signature)
			if len(params) == 0 {
				continue
			}
			paramType := tc.GetTypeOfSymbolAtLocation(params[0], node)
			if utils.HasCallableConstituent(tc, tc.GetApparentType(paramType)) {
				return true
			}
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
	rawType := tc.GetTypeAtLocation(node)
	if rawType == nil || c.isNotThenableByFlags(rawType) {
		return false
	}
	apparent := checker.Checker_getApparentType(tc, rawType)
	if !utils.IsUnionType(apparent) {
		if c.isNotThenableByFlags(apparent) {
			return false
		}
		if c.isTypeKnownNoThen(apparent) {
			return false
		}
		thenProp := checker.Checker_getPropertyOfType(tc, apparent, "then")
		if thenProp == nil {
			c.markNoThen(apparent)
			return false
		}
		return c.hasThenableCallback(thenProp, node)
	}
	parts := apparent.AsUnionType().Types()
	// Scan all constituents with cheap flag/cache checks before calling
	// Checker_getPropertyOfType("then") on any constituent (e.g. Promise<T> | undefined).
	for _, subType := range parts {
		if c.isNotThenableByFlags(subType) {
			return false
		}
		if c.isTypeKnownNoThen(subType) {
			return false
		}
	}
	var thenPropsBuf [8]*ast.Symbol
	thenProps := thenPropsBuf[:0]
	for _, subType := range parts {
		thenProp := checker.Checker_getPropertyOfType(tc, subType, "then")
		if thenProp == nil {
			c.markNoThen(subType)
			return false
		}
		thenProps = append(thenProps, thenProp)
	}
	for _, thenProp := range thenProps {
		if !c.hasThenableCallback(thenProp, node) {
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
	if expression == nil || c.isGuaranteedNonCallable(expression) || c.canSkipCallbackReference(expression) {
		return
	}
	if c.expectsVoidCallback(attr.Initializer) && c.returnsThenable(expression) {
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

func (c *noMisusedPromisesChecker) isParamCleanNonFn(tc *checker.Checker, parameter *ast.Symbol) bool {
	paramType := tc.GetTypeOfSymbolAtLocation(parameter, nil)
	if paramType == nil {
		return false
	}
	class, locSens := c.classifyFunctionTypeEx(nil, paramType)
	return class == 0 && !locSens
}

// calleeMayNarrowSignatureParam reports whether a location-sensitive callee
// could refer to one of signature's own parameters and observe control-flow
// narrowing via GetTypeOfSymbolAtLocation(param, callee). A parameter symbol
// is only in scope within its owning signature declaration, so calls outside
// sigDecl cannot narrow any of signature's parameters.
func (c *noMisusedPromisesChecker) calleeMayNarrowSignatureParam(callee *ast.Node, signature *checker.Signature) bool {
	sigDecl := signature.Declaration()
	if sigDecl == nil {
		return true
	}
	return ast.GetSourceFileOfNode(sigDecl) == c.ctx.SourceFile &&
		callee.Pos() >= sigDecl.Pos() &&
		callee.End() <= sigDecl.End()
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

	subTypes := utils.UnionTypeParts(t)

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
		states[idx] = state | classToArgMask(class)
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
		// parameters, this call site cannot trigger voidReturnArgument (unless
		// a location-sensitive callee inside signature's declaration could narrow
		// one of signature's own parameter symbols).
		if canSkipContextual && len(subTypes) == 1 && c.shared.sigAllNonFn != nil {
			allCachedNonFn := true
			for _, signature := range signatures {
				if !c.shared.sigAllNonFn[signature] || (calleeSensitive && c.calleeMayNarrowSignatureParam(callee, signature)) {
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
			_, sigChecked := c.shared.sigAllNonFn[signature]
			mayNarrowParam := calleeSensitive && c.calleeMayNarrowSignatureParam(callee, signature)
			canCacheSigNonFn := !hasTypeParams && !sigHasRest && !sigChecked && !mayNarrowParam
			var checkedParamMask uint64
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
						typeArgs := checker.Checker_getTypeArguments(tc, paramType)
						if len(typeArgs) == 0 {
							continue
						}
						ensureIndex(lastCandidate)
						elemType := typeArgs[0]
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
					continue
				}
				arg := args[index]
				if c.isGuaranteedNonCallable(arg) {
					continue
				}
				if overloaded && (index >= len(states) || states[index]&argTouched == 0) && c.canSkipCallbackReference(arg) {
					ensureIndex(index)
					states[index] |= argSkip
					continue
				}
				paramType := tc.GetTypeOfSymbolAtLocation(parameter, callee)
				if calleeSensitive && tc.GetTypeOfSymbolAtLocation(parameter, nil) != paramType {
					canCacheSigNonFn = false
					canSkipContextual = false
				}
				if recordParamType(paramType, index) {
					if index < 64 {
						checkedParamMask |= 1 << uint(index)
					}
				} else {
					canCacheSigNonFn = false
				}
			}
			if !hasTypeParams && !sigHasRest && !sigChecked && !mayNarrowParam {
				if canCacheSigNonFn {
					// Verify any fixed parameters not checked in the main loop
					// (omitted optional params or positions with literal/skipped args).
					for index, parameter := range params {
						if index < 64 && checkedParamMask&(1<<uint(index)) != 0 {
							continue
						}
						decl := parameter.ValueDeclaration()
						if decl != nil && utils.IsRestParameterDeclaration(decl) {
							canCacheSigNonFn = false
							break
						}
						if !c.isParamCleanNonFn(tc, parameter) {
							canCacheSigNonFn = false
							break
						}
					}
				}
				c.shared.setSigAllNonFn(signature, canCacheSigNonFn)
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
		arg := args[i]
		if !canSkipContextual || i >= minRestIndex {
			if c.canSkipCallbackReference(arg) {
				continue
			}
			contextualType := checker.Checker_getContextualTypeForArgumentAtIndex(tc, node, i)
			if contextualType != nil && contextualType != seenType[i] {
				if contextualType != lastContextualType {
					lastContextualType = contextualType
					lastContextualMask = classToArgMask(c.classifyFunctionType(callee, contextualType))
				}
				state |= lastContextualMask
			}
		}
		if state&(argVoid|argThenable) == argVoid && c.returnsThenable(arg) {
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
	value := node.Name()
	if ast.IsPropertyAssignment(node) {
		value = node.Initializer()
	}
	if c.isGuaranteedNonCallable(value) {
		return
	}
	if ast.IsObjectLiteralExpression(node.Parent) && node.Type() == nil && !ast.IsInJSFile(node) {
		if c.objectLiteralContextualType(node.Parent) == nil {
			return
		}
	}
	if c.expectsVoidCallback(value) && c.returnsThenable(value) {
		c.reportVoidReturnProperty(value)
	}
}

func (c *noMisusedPromisesChecker) checkObjectLiteralMethod(node *ast.Node) {
	if !ast.IsObjectLiteralExpression(node.Parent) || ast.IsComputedPropertyName(node.Name()) {
		return
	}
	objType := c.objectLiteralContextualType(node.Parent)
	if objType == nil {
		return
	}
	tc := c.ctx.TypeChecker
	// Match upstream's first constituent with this member. Looking up the
	// whole union would miss methods on optional objects such as T | undefined.
	name := node.Name()
	for _, part := range utils.UnionTypeParts(objType) {
		member := tc.GetPropertyOfType(part, name.Text())
		if member == nil {
			continue
		}
		target := tc.GetTypeOfSymbolAtLocation(member, name)
		if c.isVoidReturningFunctionType(name, target) && c.returnsThenable(node) {
			c.reportVoidReturnProperty(node)
		}
		return
	}
}

func (c *noMisusedPromisesChecker) reportVoidReturnProperty(value *ast.Node) {
	message := buildVoidReturnPropertyMessage()
	if !ast.IsFunctionLike(value) {
		c.ctx.ReportNode(value, message)
	} else if returnType := value.Type(); returnType != nil {
		c.ctx.ReportNode(returnType, message)
	} else {
		c.ctx.ReportRange(utils.GetFunctionHeadLoc(c.ctx.SourceFile, value), message)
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
	if typescriptutil.UnannotatedFunctionHasNoContextualReturn(functionNode) {
		return
	}
	if c.isThenableInVoidContext(ret.Expression) {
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
		opts := rule.CachedByOptions(ctx, options, func() NoMisusedPromisesOptions {
			return parseOptions(options)
		})
		shared := rule.CachedByChecker(ctx, noMisusedPromisesSharedKey{}, func() *noMisusedPromisesSharedCache {
			return &noMisusedPromisesSharedCache{}
		})
		c := &noMisusedPromisesChecker{
			ctx:          ctx,
			opts:         opts,
			checkerCache: ctx.CheckerCache(),
			shared:       shared,
		}

		listeners := rule.RuleListeners{}
		if opts.ChecksConditionals || (opts.ChecksVoidReturn && opts.ChecksVoidReturnOpts.Variables) {
			listeners[ast.KindBinaryExpression] = c.checkBinaryExpression
		}
		if opts.ChecksConditionals {
			listeners[ast.KindPrefixUnaryExpression] = c.checkPrefixUnaryExpression
			listeners[ast.KindConditionalExpression] = c.checkConditionalExpression
			listeners[ast.KindForStatement] = c.checkForStatement
			listeners[ast.KindDoStatement] = c.checkLoopOrIfCondition
			listeners[ast.KindWhileStatement] = c.checkLoopOrIfCondition
			listeners[ast.KindIfStatement] = c.checkLoopOrIfCondition
		}

		checkCallArgs := opts.ChecksVoidReturn && opts.ChecksVoidReturnOpts.Arguments
		if checkCallArgs && opts.ChecksConditionals {
			listeners[ast.KindCallExpression] = c.checkCallExpression
		} else if checkCallArgs {
			listeners[ast.KindCallExpression] = c.checkArguments
		} else if opts.ChecksConditionals {
			listeners[ast.KindCallExpression] = c.checkArrayPredicates
		}

		if opts.ChecksVoidReturn {
			if opts.ChecksVoidReturnOpts.Arguments {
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
				listeners[ast.KindMethodDeclaration] = c.checkObjectLiteralMethod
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
