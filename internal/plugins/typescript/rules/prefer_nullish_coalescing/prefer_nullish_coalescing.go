package prefer_nullish_coalescing

import (
	"cmp"
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed prefer_nullish_coalescing.schema.json
var schemaJSON []byte

func buildNoStrictNullCheckMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noStrictNullCheck",
		Description: "This rule requires the `strictNullChecks` compiler option to be turned on to function correctly.",
	}
}

func buildPreferNullishOverAssignmentMessage(equals string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferNullishOverAssignment",
		Description: fmt.Sprintf("Prefer using nullish coalescing operator (`??%s`) instead of an assignment expression, as it is simpler to read.", equals),
	}
}

func buildPreferNullishOverOrMessage(description, equals string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferNullishOverOr",
		Description: fmt.Sprintf("Prefer using nullish coalescing operator (`??%s`) instead of a logical %s (`||%s`), as it is a safer operator.", equals, description, equals),
	}
}

func buildPreferNullishOverTernaryMessage(equals string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferNullishOverTernary",
		Description: fmt.Sprintf("Prefer using nullish coalescing operator (`??%s`) instead of a ternary expression, as it is simpler to read.", equals),
	}
}

func buildSuggestNullishMessage(equals string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "suggestNullish",
		Description: fmt.Sprintf("Fix to nullish coalescing operator (`??%s`).", equals),
	}
}

type ignorePrimitivesObj struct {
	bigint  bool
	boolean bool
	number  bool
	string_ bool
}

type Options struct {
	allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing bool
	ignoreBooleanCoercion                                  bool
	ignoreConditionalTests                                 bool
	ignoreIfStatements                                     bool
	ignoreMixedLogicalExpressions                          bool
	ignorePrimitivesAll                                    bool
	ignorePrimitives                                       ignorePrimitivesObj
	ignoreTernaryTests                                     bool
	ignoredPrimitiveFlags                                  checker.TypeFlags
}

func defaultOptions() Options {
	return Options{
		ignoreConditionalTests: true,
	}
}

func resolveOptions(ctx rule.RuleContext, options []any) Options {
	if len(options) == 0 {
		return defaultOptions()
	}
	return rule.CachedByOptions(ctx, options, func() Options {
		return parseOptions(options)
	})
}

func parseOptions(options []any) Options {
	opts := defaultOptions()
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	if v, ok := optsMap["allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing"].(bool); ok {
		opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing = v
	}
	if v, ok := optsMap["ignoreBooleanCoercion"].(bool); ok {
		opts.ignoreBooleanCoercion = v
	}
	if v, ok := optsMap["ignoreConditionalTests"].(bool); ok {
		opts.ignoreConditionalTests = v
	}
	if v, ok := optsMap["ignoreIfStatements"].(bool); ok {
		opts.ignoreIfStatements = v
	}
	if v, ok := optsMap["ignoreMixedLogicalExpressions"].(bool); ok {
		opts.ignoreMixedLogicalExpressions = v
	}
	if v, ok := optsMap["ignoreTernaryTests"].(bool); ok {
		opts.ignoreTernaryTests = v
	}
	if v, ok := optsMap["ignorePrimitives"]; ok {
		switch vv := v.(type) {
		case bool:
			if vv {
				opts.ignorePrimitivesAll = true
			}
		case map[string]interface{}:
			if b, ok := vv["bigint"].(bool); ok {
				opts.ignorePrimitives.bigint = b
			}
			if b, ok := vv["boolean"].(bool); ok {
				opts.ignorePrimitives.boolean = b
			}
			if b, ok := vv["number"].(bool); ok {
				opts.ignorePrimitives.number = b
			}
			if b, ok := vv["string"].(bool); ok {
				opts.ignorePrimitives.string_ = b
			}
		}
	}
	opts.ignoredPrimitiveFlags = opts.typeFlagsToIgnore()
	return opts
}

type shadowLookup struct {
	ctx   rule.RuleContext
	cache *utils.ShadowCache
}

func (s *shadowLookup) isShadowed(node *ast.Node, name string) bool {
	if s.cache == nil {
		s.cache = utils.ShadowCacheFor(s.ctx)
	}
	return s.cache.IsShadowed(node, name)
}

// nullishCheckOperator: '!', '!=', '!==', ”, '==', '==='
type nullishCheckOperator string

const (
	opTruthy   nullishCheckOperator = ""
	opNotTruth nullishCheckOperator = "!"
	opEqEq     nullishCheckOperator = "=="
	opEqEqEq   nullishCheckOperator = "==="
	opNotEq    nullishCheckOperator = "!="
	opNotEqEq  nullishCheckOperator = "!=="
)

func isLogicalOrLikeOperator(op ast.Kind) bool {
	return op == ast.KindBarBarToken || op == ast.KindBarBarEqualsToken
}

// isLogicalLikeOperator covers exactly what ESTree models as a
// `LogicalExpression`: `||`, `&&`, `??`. The compound-assignment forms
// (`||=`, `&&=`, `??=`) are `AssignmentExpression` in ESTree and upstream's
// parent walks (`isConditionalTest` / `isBooleanConstructorContext`) don't
// recurse through them, so neither do we.
func isLogicalLikeOperator(op ast.Kind) bool {
	switch op {
	case ast.KindBarBarToken,
		ast.KindAmpersandAmpersandToken,
		ast.KindQuestionQuestionToken:
		return true
	}
	return false
}

// isMemberAccessLike mirrors upstream's isNodeOfTypes([ChainExpression,
// Identifier, MemberExpression]) exactly. In tsgo there's no
// `ChainExpression` wrapper — optional chains are flagged on the access
// expression itself — so PropertyAccessExpression / ElementAccessExpression
// cover both the `MemberExpression` AND `ChainExpression` ESTree shapes.
// `this` (ThisExpression) and `super` (Super) are NOT in upstream's set and
// must be excluded here for parity.
func isMemberAccessLike(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier,
		ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression:
		return true
	}
	return false
}

func isNullLiteralOrUndefinedIdentifier(node *ast.Node, shadows *shadowLookup) bool {
	return utils.IsNullLiteral(node) || isGlobalUndefined(node, shadows)
}

// A local binding named undefined is not a nullish value.
func isGlobalUndefined(node *ast.Node, shadows *shadowLookup) bool {
	return utils.IsUndefinedIdentifier(node) && !shadows.isShadowed(node, "undefined")
}

func isNodeNullishComparisonBinary(bin *ast.BinaryExpression, shadows *shadowLookup) bool {
	return isNullLiteralOrUndefinedIdentifier(bin.Left, shadows) && isNullLiteralOrUndefinedIdentifier(bin.Right, shadows)
}

type evalCaches struct {
	shadows      *shadowLookup
	condTest     map[*ast.Node]bool
	boolCtx      map[*ast.Node]bool
	mixedLogical map[*ast.Node]bool
}

// isConditionalTest walks parents to see if the expression's value is used as
// the test of a conditional/loop construct. Transparent parent chains are
// memoized per file so long logical chains take O(N) total work instead of O(N²).
func (c *evalCaches) isConditionalTest(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindIfStatement:
		return parent.AsIfStatement().Expression == node
	case ast.KindWhileStatement:
		return parent.AsWhileStatement().Expression == node
	case ast.KindDoStatement:
		return parent.AsDoStatement().Expression == node
	case ast.KindForStatement:
		return parent.AsForStatement().Condition == node
	case ast.KindConditionalExpression:
		ce := parent.AsConditionalExpression()
		if ce.Condition == node {
			return true
		}
		if ce.WhenTrue != node && ce.WhenFalse != node {
			return false
		}
	case ast.KindParenthesizedExpression:
	case ast.KindBinaryExpression:
		bin := parent.AsBinaryExpression()
		op := bin.OperatorToken.Kind
		if !isLogicalLikeOperator(op) {
			// SequenceExpression (`,`): only the trailing element flows up.
			if op != ast.KindCommaToken || bin.Right != node {
				return false
			}
		}
	case ast.KindPrefixUnaryExpression:
		if parent.AsPrefixUnaryExpression().Operator != ast.KindExclamationToken {
			return false
		}
	default:
		return false
	}
	if c.condTest != nil {
		if res, ok := c.condTest[parent]; ok {
			return res
		}
	}
	res := c.isConditionalTest(parent)
	if c.condTest == nil {
		c.condTest = make(map[*ast.Node]bool)
	}
	c.condTest[parent] = res
	return res
}

// isBooleanConstructorContext walks parents to see if this expression is used
// as an argument of a global Boolean(...) call, memoizing transparent chains
// per file so long logical chains stay O(N).
func (c *evalCaches) isBooleanConstructorContext(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindParenthesizedExpression:
	case ast.KindBinaryExpression:
		bin := parent.AsBinaryExpression()
		op := bin.OperatorToken.Kind
		if !isLogicalLikeOperator(op) {
			if op != ast.KindCommaToken || bin.Right != node {
				return false
			}
		}
	case ast.KindConditionalExpression:
		ce := parent.AsConditionalExpression()
		if ce.WhenTrue != node && ce.WhenFalse != node {
			return false
		}
	default:
		return isBuiltInBooleanCall(parent, c.shadows)
	}
	if c.boolCtx != nil {
		if res, ok := c.boolCtx[parent]; ok {
			return res
		}
	}
	res := c.isBooleanConstructorContext(parent)
	if c.boolCtx == nil {
		c.boolCtx = make(map[*ast.Node]bool)
	}
	c.boolCtx[parent] = res
	return res
}

// isBuiltInBooleanCall reports whether `callNode` is a call to the global
// Boolean(...) with at least one argument. Like upstream, the expression may be
// any of its arguments.
func isBuiltInBooleanCall(callNode *ast.Node, shadows *shadowLookup) bool {
	if callNode.Kind != ast.KindCallExpression {
		return false
	}
	call := callNode.AsCallExpression()
	callee := ast.SkipParentheses(call.Expression)
	if callee == nil || callee.Kind != ast.KindIdentifier {
		return false
	}
	if callee.AsIdentifier().Text != "Boolean" {
		return false
	}
	if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
		return false
	}
	return !shadows.isShadowed(callNode, "Boolean")
}

// logicalExpression returns the BinaryExpression when `node` is what ESTree
// models as a `LogicalExpression` (`||`, `&&`, `??`).
func logicalExpression(node *ast.Node) *ast.BinaryExpression {
	if node == nil || node.Kind != ast.KindBinaryExpression {
		return nil
	}
	bin := node.AsBinaryExpression()
	if !isLogicalLikeOperator(bin.OperatorToken.Kind) {
		return nil
	}
	return bin
}

// isBarBarMixedFast performs an O(1) cache / direct-neighbor check for a `||`
// node. When decided is false, the node belongs to an uncached multi-node `||`
// chain with no direct `&&` neighbor, so the full component walk can be
// deferred until after type eligibility passes.
func (c *evalCaches) isBarBarMixedFast(node *ast.Node) (isMixed, decided bool) {
	if c.mixedLogical != nil {
		if res, ok := c.mixedLogical[node]; ok {
			return res, true
		}
	}
	bin := node.AsBinaryExpression()
	parent := utils.ESTreeParent(node)
	left := utils.ESTreeRuntimeExpression(bin.Left)
	right := utils.ESTreeRuntimeExpression(bin.Right)
	hasBarBar := false
	for _, neighbor := range [3]*ast.Node{parent, left, right} {
		cb := logicalExpression(neighbor)
		if cb == nil {
			continue
		}
		switch cb.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			return true, true
		case ast.KindBarBarToken:
			if c.mixedLogical != nil {
				if res, ok := c.mixedLogical[neighbor]; ok {
					return res, true
				}
			}
			hasBarBar = true
		}
	}
	if !hasBarBar {
		return false, true
	}
	return false, false
}

// isBarBarMixedFull walks the entire connected component of `||` nodes once
// and caches the shared mixed-logical result for every `||` member so long
// chains stay O(N) total.
func (c *evalCaches) isBarBarMixedFull(node *ast.Node) bool {
	if c.mixedLogical != nil {
		if res, ok := c.mixedLogical[node]; ok {
			return res
		}
	}
	seen := map[*ast.Node]bool{node: true}
	component := []*ast.Node{node}
	bin := node.AsBinaryExpression()
	queue := []*ast.Node{
		utils.ESTreeParent(node),
		utils.ESTreeRuntimeExpression(bin.Left),
		utils.ESTreeRuntimeExpression(bin.Right),
	}
	hasAnd := false
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current == nil || seen[current] {
			continue
		}
		seen[current] = true
		cb := logicalExpression(current)
		if cb == nil {
			continue
		}
		switch cb.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			hasAnd = true
		case ast.KindBarBarToken:
			component = append(component, current)
			queue = append(queue,
				utils.ESTreeParent(current),
				utils.ESTreeRuntimeExpression(cb.Left),
				utils.ESTreeRuntimeExpression(cb.Right),
			)
		}
	}
	if c.mixedLogical == nil {
		c.mixedLogical = make(map[*ast.Node]bool, len(component))
	}
	for _, member := range component {
		c.mixedLogical[member] = hasAnd
	}
	return hasAnd
}

// mixedLogicalFast performs the O(1) fast check for `||` and `||=`.
func (c *evalCaches) mixedLogicalFast(node *ast.Node) (isMixed, decided bool) {
	bin := node.AsBinaryExpression()
	if bin.OperatorToken.Kind == ast.KindBarBarToken {
		return c.isBarBarMixedFast(node)
	}
	// `||=` is an AssignmentExpression in ESTree (never expanded by BFS from
	// neighbors), so check whether any of its 3 adjacent expressions is `&&`
	// or a `||` component connected to `&&`.
	hasUndecided := false
	for _, neighbor := range [3]*ast.Node{
		utils.ESTreeParent(node),
		utils.ESTreeRuntimeExpression(bin.Left),
		utils.ESTreeRuntimeExpression(bin.Right),
	} {
		cb := logicalExpression(neighbor)
		if cb == nil {
			continue
		}
		switch cb.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			return true, true
		case ast.KindBarBarToken:
			mixed, ok := c.isBarBarMixedFast(neighbor)
			if ok {
				if mixed {
					return true, true
				}
			} else {
				hasUndecided = true
			}
		}
	}
	if !hasUndecided {
		return false, true
	}
	return false, false
}

// isMixedLogicalFull finishes the mixed-logical check when mixedLogicalFast
// deferred an uncached multi-node `||` chain until after type eligibility.
func (c *evalCaches) isMixedLogicalFull(node *ast.Node) bool {
	bin := node.AsBinaryExpression()
	if bin.OperatorToken.Kind == ast.KindBarBarToken {
		return c.isBarBarMixedFull(node)
	}
	for _, neighbor := range [3]*ast.Node{
		utils.ESTreeParent(node),
		utils.ESTreeRuntimeExpression(bin.Left),
		utils.ESTreeRuntimeExpression(bin.Right),
	} {
		cb := logicalExpression(neighbor)
		if cb == nil {
			continue
		}
		switch cb.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			return true
		case ast.KindBarBarToken:
			if c.isBarBarMixedFull(neighbor) {
				return true
			}
		}
	}
	return false
}

// areNodesSimilarMemberAccess mirrors typescript-eslint's
// areNodesSimilarMemberAccess: two member-access sequences are similar when
// they access the same members in the same order, regardless of optional
// chaining. Parentheses are transparent as in ESTree; tsgo has no
// ChainExpression wrapper to skip. Other wrappers such as non-null
// assertions are compared by isNodeEqual, which rejects them.
func areNodesSimilarMemberAccess(a, b *ast.Node) bool {
	a = ast.SkipParentheses(a)
	b = ast.SkipParentheses(b)
	if a == nil || b == nil {
		return false
	}
	if isMemberExpressionLike(a) && isMemberExpressionLike(b) {
		if !areNodesSimilarMemberAccess(utils.AccessExpressionObject(a), utils.AccessExpressionObject(b)) {
			return false
		}
		aProp, aComputed := memberProperty(a)
		bProp, bComputed := memberProperty(b)
		if aComputed == bComputed {
			return isNodeEqual(aProp, bProp)
		}
		if aProp.Kind == ast.KindStringLiteral && bProp.Kind == ast.KindIdentifier {
			return aProp.AsStringLiteral().Text == bProp.AsIdentifier().Text
		}
		if aProp.Kind == ast.KindIdentifier && bProp.Kind == ast.KindStringLiteral {
			return aProp.AsIdentifier().Text == bProp.AsStringLiteral().Text
		}
		return false
	}
	return isNodeEqual(a, b)
}

// isMemberExpressionLike reports whether `node` is a MemberExpression-shaped
// access (PropertyAccessExpression / ElementAccessExpression in tsgo terms).
func isMemberExpressionLike(node *ast.Node) bool {
	return node.Kind == ast.KindPropertyAccessExpression ||
		node.Kind == ast.KindElementAccessExpression
}

// memberProperty returns the ESTree `property` node and whether the access is
// computed.
func memberProperty(node *ast.Node) (*ast.Node, bool) {
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		return node.AsPropertyAccessExpression().Name(), false
	case ast.KindElementAccessExpression:
		return ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression), true
	}
	return nil, false
}

// isNodeEqual compares expressions used as computed keys. Unlike the tested
// access chain, these expressions must preserve computed access and optional
// chain boundaries. Upstream's isNodeEqual drops computed, equating b.c with
// b[c]; it rejects ChainExpression nodes, which tsgo represents with flags.
func isNodeEqual(a, b *ast.Node) bool {
	a = ast.SkipParentheses(a)
	b = ast.SkipParentheses(b)
	if a == nil || b == nil {
		return false
	}
	if isMemberExpressionLike(a) && isMemberExpressionLike(b) {
		if ast.IsOptionalChain(a) || ast.IsOptionalChain(b) {
			return false
		}
		aProp, aComputed := memberProperty(a)
		bProp, bComputed := memberProperty(b)
		return aComputed == bComputed && isNodeEqual(aProp, bProp) &&
			isNodeEqual(utils.AccessExpressionObject(a), utils.AccessExpressionObject(b))
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case ast.KindThisKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	case ast.KindIdentifier:
		return a.AsIdentifier().Text == b.AsIdentifier().Text
	case ast.KindStringLiteral:
		return a.AsStringLiteral().Text == b.AsStringLiteral().Text
	case ast.KindNumericLiteral:
		av, aok := ecmascript.StringToNumber(a.AsNumericLiteral().Text)
		bv, bok := ecmascript.StringToNumber(b.AsNumericLiteral().Text)
		return aok && bok && av == bv
	case ast.KindBigIntLiteral:
		return a.AsBigIntLiteral().Text == b.AsBigIntLiteral().Text
	}
	return false
}

func getOperatorAndNodesInsideTestExpression(test *ast.Node, shadows *shadowLookup) (operator nullishCheckOperator, nodes []*ast.Node, ok bool) {
	test = ast.SkipParentheses(test)
	if test == nil {
		return "", nil, false
	}
	// Member-access-like (truthy check).
	if isMemberAccessLike(test) {
		return opTruthy, nil, true
	}
	if test.Kind == ast.KindPrefixUnaryExpression {
		un := test.AsPrefixUnaryExpression()
		if un.Operator == ast.KindExclamationToken {
			arg := ast.SkipParentheses(un.Operand)
			if isMemberAccessLike(arg) {
				return opNotTruth, nil, true
			}
			return "", nil, false
		}
		return "", nil, false
	}
	if test.Kind != ast.KindBinaryExpression {
		return "", nil, false
	}
	bin := test.AsBinaryExpression()
	op := bin.OperatorToken.Kind
	switch op {
	case ast.KindEqualsEqualsToken:
		return opEqEq, []*ast.Node{bin.Left, bin.Right}, true
	case ast.KindEqualsEqualsEqualsToken:
		return opEqEqEq, []*ast.Node{bin.Left, bin.Right}, true
	case ast.KindExclamationEqualsToken:
		return opNotEq, []*ast.Node{bin.Left, bin.Right}, true
	case ast.KindExclamationEqualsEqualsToken:
		return opNotEqEq, []*ast.Node{bin.Left, bin.Right}, true
	}
	if op != ast.KindBarBarToken && op != ast.KindBarBarEqualsToken && op != ast.KindAmpersandAmpersandToken {
		return "", nil, false
	}
	leftRaw := ast.SkipParentheses(bin.Left)
	rightRaw := ast.SkipParentheses(bin.Right)
	if leftRaw == nil || rightRaw == nil ||
		leftRaw.Kind != ast.KindBinaryExpression ||
		rightRaw.Kind != ast.KindBinaryExpression {
		return "", nil, false
	}
	leftBin := leftRaw.AsBinaryExpression()
	rightBin := rightRaw.AsBinaryExpression()
	if isNodeNullishComparisonBinary(leftBin, shadows) || isNodeNullishComparisonBinary(rightBin, shadows) {
		return "", nil, false
	}
	lo := leftBin.OperatorToken.Kind
	ro := rightBin.OperatorToken.Kind
	nodes = []*ast.Node{leftBin.Left, leftBin.Right, rightBin.Left, rightBin.Right}
	switch op {
	case ast.KindBarBarToken, ast.KindBarBarEqualsToken:
		if lo == ast.KindEqualsEqualsEqualsToken && ro == ast.KindEqualsEqualsEqualsToken {
			return opEqEqEq, nodes, true
		}
		both := lo == ast.KindEqualsEqualsToken && ro == ast.KindEqualsEqualsToken
		mixed := (lo == ast.KindEqualsEqualsEqualsToken || ro == ast.KindEqualsEqualsEqualsToken) &&
			(lo == ast.KindEqualsEqualsToken || ro == ast.KindEqualsEqualsToken)
		if both || mixed {
			return opEqEq, nodes, true
		}
	case ast.KindAmpersandAmpersandToken:
		if lo == ast.KindExclamationEqualsEqualsToken && ro == ast.KindExclamationEqualsEqualsToken {
			return opNotEqEq, nodes, true
		}
		both := lo == ast.KindExclamationEqualsToken && ro == ast.KindExclamationEqualsToken
		mixed := (lo == ast.KindExclamationEqualsEqualsToken || ro == ast.KindExclamationEqualsEqualsToken) &&
			(lo == ast.KindExclamationEqualsToken || ro == ast.KindExclamationEqualsToken)
		if both || mixed {
			return opNotEq, nodes, true
		}
	}
	return "", nil, false
}

func getBranchNodes(ce *ast.ConditionalExpression, op nullishCheckOperator) (nonNullish, nullish *ast.Node) {
	switch op {
	case opTruthy, opNotEq, opNotEqEq:
		return ce.WhenTrue, ce.WhenFalse
	}
	return ce.WhenFalse, ce.WhenTrue
}

func (opts *Options) typeFlagsToIgnore() checker.TypeFlags {
	var flags checker.TypeFlags
	if opts.ignorePrimitivesAll || opts.ignorePrimitives.bigint {
		flags |= checker.TypeFlagsBigIntLike
	}
	if opts.ignorePrimitivesAll || opts.ignorePrimitives.boolean {
		flags |= checker.TypeFlagsBooleanLike
	}
	if opts.ignorePrimitivesAll || opts.ignorePrimitives.number {
		flags |= checker.TypeFlagsNumberLike
	}
	if opts.ignorePrimitivesAll || opts.ignorePrimitives.string_ {
		flags |= checker.TypeFlagsStringLike
	}
	return flags
}

// isTypeEligibleForPreferNullish mirrors upstream's
// isTypeEligibleForPreferNullish: nullable AND (no ignored-primitive overlap).
func isTypeEligibleForPreferNullish(t *checker.Type, opts *Options) bool {
	if !utils.IsNullableType(t) {
		return false
	}
	ignorable := opts.ignoredPrimitiveFlags
	if ignorable == 0 {
		return true
	}
	// any/unknown — could be anything, including the ignorable primitives.
	if utils.IsTypeFlagSet(t, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
		return false
	}
	for _, c := range utils.UnionTypeParts(t) {
		for _, ic := range utils.IntersectionTypeParts(c) {
			if utils.IsTypeFlagSet(ic, ignorable) {
				return false
			}
		}
	}
	return true
}

// isTruthinessCheckContextIgnored evaluates the syntactic context guards before
// querying the type checker. Note the carve-out: when the node is a
// ConditionalExpression that is the direct argument of a CallExpression, the
// ignoreBooleanCoercion early-return does NOT fire.
func isTruthinessCheckContextIgnored(opts *Options, caches *evalCaches, node *ast.Node) bool {
	if opts.ignoreConditionalTests && caches.isConditionalTest(node) {
		return true
	}
	if opts.ignoreBooleanCoercion && caches.isBooleanConstructorContext(node) {
		// Carve-out: a ConditionalExpression whose direct parent is a
		// CallExpression should still report.
		//
		// In ESTree, ParenthesizedExpression is transparent — `node.parent` of
		// `(a ? b : c)` inside `Boolean(...)` is the CallExpression directly.
		// tsgo keeps an explicit ParenthesizedExpression node, so walk through
		// any paren layers when matching upstream's `node.parent.type ===
		// CallExpression` check.
		p := node.Parent
		for p != nil && p.Kind == ast.KindParenthesizedExpression {
			p = p.Parent
		}
		if node.Kind != ast.KindConditionalExpression ||
			p == nil ||
			p.Kind != ast.KindCallExpression {
			return true
		}
	}
	return false
}

// isTruthinessCheckEligible mirrors upstream, running syntactic guards before
// querying the type checker.
func isTruthinessCheckEligible(ctx rule.RuleContext, opts *Options, caches *evalCaches, node *ast.Node, testNode *ast.Node) bool {
	if isTruthinessCheckContextIgnored(opts, caches, node) {
		return false
	}
	t := ctx.TypeChecker.GetTypeAtLocation(ast.SkipParentheses(testNode))
	return isTypeEligibleForPreferNullish(t, opts)
}

// pendingReports buffers the rule's reports so they are emitted in source
// order, as ESLint orders them. No single traversal order does this: a `||`
// report covers only its operator, so a left-nested chain such as
// `(a || b) || c` reports the inner expression first while a right-nested one
// such as `a ||= b || c` reports the outer one first.
type pendingReports struct {
	reports []pendingReport
}

type pendingReport struct {
	pos  int
	emit func()
}

func (p *pendingReports) add(pos int, emit func()) {
	p.reports = append(p.reports, pendingReport{pos: pos, emit: emit})
}

func (p *pendingReports) flush() {
	if len(p.reports) == 0 {
		return
	}
	slices.SortStableFunc(p.reports, func(a, b pendingReport) int {
		return cmp.Compare(a.pos, b.pos)
	})
	for _, report := range p.reports {
		report.emit()
	}
	p.reports = nil
}

// isSyntacticallyNonNullable reports whether expr can never evaluate to a
// nullable type (`null`, `undefined`, `void`, `any`, or `unknown`) in
// TypeScript. Expressions inside `with` statements or JS files (where JSDoc
// type assertions can override expression types) are excluded.
func isSyntacticallyNonNullable(container *ast.Node, expr *ast.Node) bool {
	if container == nil || expr == nil || container.Flags&ast.NodeFlagsInWithStatement != 0 || ast.IsInJSFile(container) {
		return false
	}
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return false
	}
	switch expr.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindRegularExpressionLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindTypeOfExpression,
		ast.KindDeleteExpression,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		return expr.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken
	case ast.KindBinaryExpression:
		switch expr.AsBinaryExpression().OperatorToken.Kind {
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword, ast.KindInKeyword:
			return true
		}
	case ast.KindObjectLiteralExpression:
		props := expr.AsObjectLiteralExpression().Properties
		if props != nil {
			for _, prop := range props.Nodes {
				if prop.Kind == ast.KindSpreadAssignment {
					return false
				}
			}
		}
		return true
	case ast.KindArrayLiteralExpression:
		elems := expr.AsArrayLiteralExpression().Elements
		if elems != nil {
			for _, elem := range elems.Nodes {
				if elem.Kind == ast.KindSpreadElement {
					return false
				}
			}
		}
		return true
	}
	return false
}

// reportPreferNullishOverOr handles `x || y` and `x ||= y`. They share one
// BinaryExpression listener in tsgo.
func reportPreferNullishOverOr(ctx rule.RuleContext, opts *Options, caches *evalCaches, pending *pendingReports, node *ast.Node, description, equals string) {
	bin := node.AsBinaryExpression()
	if isSyntacticallyNonNullable(node, bin.Left) {
		return
	}
	if isTruthinessCheckContextIgnored(opts, caches, node) {
		return
	}
	mixedDecided := !opts.ignoreMixedLogicalExpressions
	if !mixedDecided {
		var isMixed bool
		isMixed, mixedDecided = caches.mixedLogicalFast(node)
		if isMixed {
			return
		}
	}
	t := ctx.TypeChecker.GetTypeAtLocation(ast.SkipParentheses(bin.Left))
	if !isTypeEligibleForPreferNullish(t, opts) {
		return
	}
	if !mixedDecided && caches.isMixedLogicalFull(node) {
		return
	}

	// Range covering only the operator token (`||` or `||=`), trivia stripped.
	src := ctx.SourceFile.Text()
	opPos := scanner.SkipTrivia(src, bin.OperatorToken.Pos())
	opEnd := bin.OperatorToken.End()
	opRange := core.NewTextRange(opPos, opEnd)
	pending.add(opPos, func() {
		ctx.ReportRangeWithDeferredSuggestions(opRange, buildPreferNullishOverOrMessage(description, equals), func() []rule.RuleSuggestion {
			newOp := strings.Replace(src[opPos:opEnd], "||", "??", 1)
			fixes := []rule.RuleFix{rule.RuleFixReplaceRange(opRange, newOp)}
			addOrParenFixes(ctx.SourceFile, node, &fixes)
			return []rule.RuleSuggestion{{
				Message:  buildSuggestNullishMessage(equals),
				FixesArr: fixes,
			}}
		})
	})
}

// addOrParenFixes preserves the original expression tree when replacing ||.
// Both operands and the parent may require parentheses: JavaScript forbids
// mixing ?? with || or && without an explicit grouping boundary. Use authored
// nodes, including their parentheses, rather than inserting inside an operand.
func addOrParenFixes(sf *ast.SourceFile, node *ast.Node, fixes *[]rule.RuleFix) {
	bin := node.AsBinaryExpression()
	if bin.OperatorToken.Kind == ast.KindBarBarEqualsToken {
		return // ??= accepts a logical expression as its RHS without parentheses.
	}
	wrap := func(n *ast.Node) {
		*fixes = append(*fixes, rule.RuleFixInsertBefore(sf, n, "("), rule.RuleFixInsertAfter(n, ")"))
	}
	for _, operand := range []*ast.Node{bin.Left, bin.Right} {
		if logical := logicalExpression(operand); logical != nil &&
			(logical.OperatorToken.Kind == ast.KindBarBarToken || logical.OperatorToken.Kind == ast.KindAmpersandAmpersandToken) {
			wrap(operand)
		}
	}
	if parent := logicalExpression(node.Parent); parent != nil &&
		(parent.OperatorToken.Kind == ast.KindBarBarToken || parent.OperatorToken.Kind == ast.KindAmpersandAmpersandToken) {
		wrap(node)
	}
}

// reportPreferNullishOverTernary reports on a ConditionalExpression whose test
// can be replaced by ?? on the corresponding branches.
func reportPreferNullishOverTernary(ctx rule.RuleContext, opts *Options, caches *evalCaches, pending *pendingReports, node *ast.Node) {
	ce := node.AsConditionalExpression()
	op, nodesInsideTest, ok := getOperatorAndNodesInsideTestExpression(ce.Condition, caches.shadows)
	if !ok {
		return
	}
	nonNullishBranch, nullishBranch := getBranchNodes(ce, op)
	leftNode, fixable := getNullishCoalescingParams(ctx, opts, caches, node, nonNullishBranch, nodesInsideTest, op)
	if !fixable {
		return
	}

	pending.add(utils.TrimNodeTextRange(ctx.SourceFile, node).Pos(), func() {
		ctx.ReportNodeWithDeferredSuggestions(node, buildPreferNullishOverTernaryMessage(""), func() []rule.RuleSuggestion {
			if hasUnpreservedComments(ctx, node, utils.TrimNodeTextRange(ctx.SourceFile, preservedExpression(leftNode)), utils.TrimNodeTextRange(ctx.SourceFile, preservedExpression(nullishBranch))) {
				return nil
			}
			replacement := getTextWithParentheses(ctx.SourceFile, leftNode) + " ?? " + getRightTextForTernary(ctx.SourceFile, nullishBranch)
			return []rule.RuleSuggestion{{
				Message:  buildSuggestNullishMessage(""),
				FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, replacement)},
			}}
		})
	})
}

// getTextWithParentheses mirrors upstream's `getTextWithParentheses` —
// returns the source text including one immediate layer of parens iff the
// node is parenthesized in source.
//
// In tsgo, parens are explicit `ParenthesizedExpression` nodes. We walk down
// from the outermost wrapper to the innermost paren layer and emit its text.
// That is: `(((foo).a))` becomes `((foo).a)` — exactly one paren preserved.
func getTextWithParentheses(sf *ast.SourceFile, node *ast.Node) string {
	return utils.TrimmedNodeText(sf, preservedExpression(node))
}

func preservedExpression(node *ast.Node) *ast.Node {
	current := node
	var lastParen *ast.Node
	for current != nil && current.Kind == ast.KindParenthesizedExpression {
		lastParen = current
		current = current.AsParenthesizedExpression().Expression
	}
	if lastParen != nil {
		return lastParen
	}
	return node
}

// Do not offer a destructive suggestion when comments in removed syntax cannot
// be retained. The diagnostic remains useful, but the user must rewrite it.
func hasUnpreservedComments(ctx rule.RuleContext, node *ast.Node, kept ...core.TextRange) bool {
	span := utils.TrimNodeTextRange(ctx.SourceFile, node)
	for _, comment := range ctx.Comments.All() {
		if comment.Pos() < span.Pos() {
			continue
		}
		if comment.Pos() >= span.End() {
			break
		}
		if !slices.ContainsFunc(kept, func(r core.TextRange) bool {
			return r.Pos() <= comment.Pos() && comment.End() <= r.End()
		}) {
			return true
		}
	}
	return false
}

// getRightTextForTernary mirrors upstream: a parenthesized nullish branch keeps
// one layer of its parentheses; otherwise it is wrapped when its precedence is
// not higher than `??`.
func getRightTextForTernary(sf *ast.SourceFile, node *ast.Node) string {
	if node.Kind == ast.KindParenthesizedExpression {
		return getTextWithParentheses(sf, node)
	}
	text := utils.TrimmedNodeText(sf, node)
	if needsParensAsCoalesceRight(node) {
		return "(" + text + ")"
	}
	return text
}

// needsParensAsCoalesceRight mirrors upstream's
// getWrappedCode(text, getOperatorPrecedenceForNode(node), Coalesce), which
// wraps every node whose precedence is at most Coalesce (= Conditional) or is
// unclassified (Invalid):
//   - yield, arrow functions, conditionals, sequences and `??`;
//   - assignments, including `=` and `/=`, which upstream does not classify;
//   - `==`, which upstream's table places with the assignment operators;
//   - `satisfies`, `import(...)` and instantiation expressions, which upstream
//     does not classify.
//
// Upstream leaves `||` and `&&` unwrapped, which yields a suggestion such as
// `a ?? b || c`, a syntax error. These are wrapped here instead.
func needsParensAsCoalesceRight(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindYieldExpression, ast.KindArrowFunction, ast.KindConditionalExpression,
		ast.KindSatisfiesExpression, ast.KindExpressionWithTypeArguments:
		return true
	case ast.KindCallExpression:
		return node.AsCallExpression().Expression.Kind == ast.KindImportKeyword
	case ast.KindBinaryExpression:
		op := node.AsBinaryExpression().OperatorToken.Kind
		if ast.IsAssignmentOperator(op) {
			return true
		}
		switch op {
		case ast.KindCommaToken, ast.KindQuestionQuestionToken, ast.KindEqualsEqualsToken,
			ast.KindBarBarToken, ast.KindAmpersandAmpersandToken:
			return true
		}
	}
	return false
}

func reportPreferNullishOverIf(ctx rule.RuleContext, opts *Options, caches *evalCaches, pending *pendingReports, node *ast.Node) {
	is := node.AsIfStatement()
	if is.ElseStatement != nil {
		return
	}
	var assignmentExpr *ast.Node
	isConsequentBlock := is.ThenStatement.Kind == ast.KindBlock
	if isConsequentBlock {
		stmts := is.ThenStatement.AsBlock().Statements.Nodes
		if len(stmts) != 1 || stmts[0].Kind != ast.KindExpressionStatement {
			return
		}
		assignmentExpr = stmts[0].AsExpressionStatement().Expression
	} else if is.ThenStatement.Kind == ast.KindExpressionStatement {
		assignmentExpr = is.ThenStatement.AsExpressionStatement().Expression
	} else {
		return
	}

	// tsgo preserves outer parens around the assignment as
	// ParenthesizedExpression nodes; ESTree flattens them.
	assignmentExprStripped := ast.SkipParentheses(assignmentExpr)
	if assignmentExprStripped == nil || assignmentExprStripped.Kind != ast.KindBinaryExpression {
		return
	}
	bin := assignmentExprStripped.AsBinaryExpression()
	// Arithmetic/bitwise assignments and &&= cannot be replaced with ??=:
	// their operation on a nullish value must not disappear.
	switch bin.OperatorToken.Kind {
	case ast.KindEqualsToken, ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken:
	default:
		return
	}
	if !isMemberAccessLike(ast.SkipParentheses(bin.Left)) {
		return
	}
	leftAssignment := bin.Left
	rightAssignment := bin.Right

	op, nodesInsideTest, ok := getOperatorAndNodesInsideTestExpression(is.Expression, caches.shadows)
	if !ok {
		return
	}
	if op != opNotTruth && op != opEqEq && op != opEqEqEq {
		return
	}
	_, fixable := getNullishCoalescingParams(ctx, opts, caches, node, leftAssignment, nodesInsideTest, op)
	if !fixable {
		return
	}

	pending.add(utils.TrimNodeTextRange(ctx.SourceFile, node).Pos(), func() {
		ctx.ReportNodeWithDeferredSuggestions(node, buildPreferNullishOverAssignmentMessage("="), func() []rule.RuleSuggestion {
			// Mirrors upstream's getCommentsBefore(assignmentExpression) and, for
			// a block, getCommentsAfter(expressionStatement). The ESTree
			// assignment excludes its parentheses, so the comments before it start
			// after the token that precedes the innermost one.
			comments := ctx.Comments.All()
			separator := " "
			if isConsequentBlock {
				separator = "\n"
			}
			before := core.NewTextRange(assignmentExprStripped.Pos(), scanner.SkipTrivia(ctx.SourceFile.Text(), assignmentExprStripped.Pos()))
			after := core.NewTextRange(0, 0)
			commentsBefore, _ := formatComments(ctx.SourceFile, comments, before.Pos(), before.End(), separator)
			commentsAfter := ""
			endsWithLineComment := false
			if isConsequentBlock {
				exprStmt := is.ThenStatement.AsBlock().Statements.Nodes[0]
				// The closing `}` is the token after the statement.
				after = core.NewTextRange(exprStmt.End(), is.ThenStatement.End()-1)
				commentsAfter, endsWithLineComment = formatComments(ctx.SourceFile, comments, after.Pos(), after.End(), "\n")
			}

			if hasUnpreservedComments(ctx, node, before, after, utils.TrimNodeTextRange(ctx.SourceFile, preservedExpression(leftAssignment)), utils.TrimNodeTextRange(ctx.SourceFile, preservedExpression(rightAssignment))) {
				return nil
			}
			replacement := getTextWithParentheses(ctx.SourceFile, leftAssignment) + " ??= " + getTextWithParentheses(ctx.SourceFile, rightAssignment) + ";"
			fixes := []rule.RuleFix{}
			if commentsBefore != "" {
				fixes = append(fixes, rule.RuleFixInsertBefore(ctx.SourceFile, node, commentsBefore))
			}
			fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, node, replacement))
			if commentsAfter != "" {
				// Keep the newline after trailing line comments, so following code
				// cannot become part of the comment.
				suffix := strings.TrimLeft(ctx.SourceFile.Text()[node.End():], " \t")
				if !endsWithLineComment || suffix == "" || strings.HasPrefix(suffix, "\n") || strings.HasPrefix(suffix, "\r") || strings.HasPrefix(suffix, "\u2028") || strings.HasPrefix(suffix, "\u2029") {
					commentsAfter = strings.TrimSuffix(commentsAfter, "\n")
				}
				fixes = append(fixes, rule.RuleFixInsertAfter(node, " "+commentsAfter))
			}
			return []rule.RuleSuggestion{{
				Message:  buildSuggestNullishMessage("="),
				FixesArr: fixes,
			}}
		})
	})
}

// formatComments retains comments within [start, end), using separator after
// block comments and a newline after line comments. The boolean identifies
// a final line comment whose newline may be required by following code.
func formatComments(sf *ast.SourceFile, comments []*ast.CommentRange, start, end int, separator string) (string, bool) {
	endsWithLineComment := false
	var out strings.Builder
	text := sf.Text()
	for _, comment := range comments {
		if comment.Pos() < start {
			continue
		}
		if comment.End() > end {
			break
		}
		out.WriteString(text[comment.Pos():comment.End()])
		endsWithLineComment = comment.Kind == ast.KindSingleLineCommentTrivia
		if endsWithLineComment {
			out.WriteString("\n")
		} else {
			out.WriteString(separator)
		}
	}
	return out.String(), endsWithLineComment
}

// getNullishCoalescingParams matches typescript-eslint's getNullishCoalescingParams
// for ConditionalExpression / IfStatement: figures out whether the test is
// equivalent to a nullish check, and returns the LHS for the suggested ??.
func getNullishCoalescingParams(
	ctx rule.RuleContext,
	opts *Options,
	caches *evalCaches,
	node *ast.Node,
	nonNullishNode *ast.Node,
	nodesInsideTestExpression []*ast.Node,
	op nullishCheckOperator,
) (*ast.Node, bool) {
	var nullishCoalescingLeftNode *ast.Node
	hasTruthinessCheck := false
	hasNullCheck := false
	hasUndefinedCheck := false

	if len(nodesInsideTestExpression) == 0 {
		hasTruthinessCheck = true
		var test *ast.Node
		switch node.Kind {
		case ast.KindConditionalExpression:
			test = node.AsConditionalExpression().Condition
		case ast.KindIfStatement:
			test = node.AsIfStatement().Expression
		}
		if test == nil {
			return nil, false
		}
		// Keep the parentheses around the tested expression: upstream's
		// getTextWithParentheses preserves one layer of them in the suggestion.
		if unwrapped := ast.SkipParentheses(test); unwrapped.Kind == ast.KindPrefixUnaryExpression {
			nullishCoalescingLeftNode = unwrapped.AsPrefixUnaryExpression().Operand
		} else {
			nullishCoalescingLeftNode = test
		}
		if !areNodesSimilarMemberAccess(nullishCoalescingLeftNode, nonNullishNode) {
			return nil, false
		}
	} else {
		for _, tn := range nodesInsideTestExpression {
			tnSkipped := ast.SkipParentheses(tn)
			if utils.IsNullLiteral(tnSkipped) {
				hasNullCheck = true
			} else if isGlobalUndefined(tnSkipped, caches.shadows) {
				hasUndefinedCheck = true
			} else if areNodesSimilarMemberAccess(tn, nonNullishNode) {
				if nullishCoalescingLeftNode == nil {
					nullishCoalescingLeftNode = tn
				}
			} else {
				return nil, false
			}
		}
	}

	if nullishCoalescingLeftNode == nil {
		return nil, false
	}

	if hasTruthinessCheck {
		if !isTruthinessCheckEligible(ctx, opts, caches, node, nullishCoalescingLeftNode) {
			return nil, false
		}
		return nullishCoalescingLeftNode, true
	}

	// Non-truthiness path: equivalence between null/undefined branches.
	if hasUndefinedCheck == hasNullCheck {
		if hasUndefinedCheck {
			return nullishCoalescingLeftNode, true
		}
		return nil, false
	}
	if op == opEqEq || op == opNotEq {
		return nullishCoalescingLeftNode, true
	}

	t := ctx.TypeChecker.GetTypeAtLocation(ast.SkipParentheses(nullishCoalescingLeftNode))
	flags := getTypeFlags(t)
	for _, part := range utils.UnionTypeParts(t) {
		// A generic type (`T`, `NoInfer<T>`, `T[K]`, ...) may be `null` or
		// `undefined` unless its constraint rules that out.
		if checker.Type_flags(part)&checker.TypeFlagsInstantiable == 0 {
			continue
		}
		constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, part)
		if constraint == nil {
			return nil, false
		}
		flags |= getTypeFlags(constraint)
	}
	if flags&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return nil, false
	}
	hasNullType := flags&checker.TypeFlagsNull != 0
	if hasUndefinedCheck && !hasNullType {
		return nullishCoalescingLeftNode, true
	}
	hasUndefinedType := flags&checker.TypeFlagsUndefined != 0
	if hasNullCheck && !hasUndefinedType {
		return nullishCoalescingLeftNode, true
	}
	return nil, false
}

// getTypeFlags mirrors typescript-eslint's getTypeFlags: the flags of every
// union constituent. Intersections are not decomposed.
func getTypeFlags(t *checker.Type) checker.TypeFlags {
	if t == nil {
		return 0
	}
	var flags checker.TypeFlags
	for _, p := range utils.UnionTypeParts(t) {
		flags |= checker.Type_flags(p)
	}
	return flags
}

var PreferNullishCoalescingRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-nullish-coalescing",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := resolveOptions(ctx, options)
		compilerOptions := program.FromContext(&ctx).Options()
		isStrictNullChecks := utils.IsStrictCompilerOptionEnabled(compilerOptions, compilerOptions.StrictNullChecks)
		if !isStrictNullChecks && !opts.allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing {
			ctx.ReportRange(core.NewTextRange(0, 0), buildNoStrictNullCheckMessage())
		}

		caches := &evalCaches{shadows: &shadowLookup{ctx: ctx}}
		pending := &pendingReports{}
		listeners := rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				pending.flush()
			},
		}
		if ctx.SourceFile == nil || strings.Contains(ctx.SourceFile.Text(), "||") {
			listeners[ast.KindBinaryExpression] = func(node *ast.Node) {
				bin := node.AsBinaryExpression()
				op := bin.OperatorToken.Kind
				if !isLogicalOrLikeOperator(op) {
					return
				}
				if op == ast.KindBarBarToken {
					reportPreferNullishOverOr(ctx, &opts, caches, pending, node, "or", "")
				} else {
					reportPreferNullishOverOr(ctx, &opts, caches, pending, node, "assignment", "=")
				}
			}
		}
		if !opts.ignoreTernaryTests {
			listeners[ast.KindConditionalExpression] = func(node *ast.Node) {
				reportPreferNullishOverTernary(ctx, &opts, caches, pending, node)
			}
		}
		if !opts.ignoreIfStatements {
			listeners[ast.KindIfStatement] = func(node *ast.Node) {
				reportPreferNullishOverIf(ctx, &opts, caches, pending, node)
			}
		}
		return listeners
	},
})
