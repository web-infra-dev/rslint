package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type ParsedJestFnCall struct {
	testFramework.ParsedCall
	Modifiers       []string
	ModifierEntries []ParsedJestFnMemberEntry
	Matcher         string
	MatcherEntry    *ParsedJestFnMemberEntry
}

type ParsedJestFnCallHead = testFramework.ParsedCallHead

type ParsedJestFnCallHeadEntry = testFramework.ParsedCallHeadEntry

const (
	ExpectParseReasonNone             = ""
	ExpectParseReasonMatcherNotFound  = "matcher-not-found"
	ExpectParseReasonMatcherNotCalled = "matcher-not-called"
	ExpectParseReasonModifierUnknown  = "modifier-unknown"
	JestGlobalsModule                 = "@jest/globals"
)

func (analysis *JestCallAnalysis) ensureFastRejectState() {
	if analysis.fastRejectOK {
		return
	}
	analysis.fastRejectOK = true
	aliasIdx := buildGlobalJestAliasIndex(analysis.ctx.Settings)
	analysis.globalAliases = aliasIdx.aliasToCanon
	analysis.hasJestGlobals = internalUtils.SourceFileMayHaveIdentifier(analysis.ctx.SourceFile, JestGlobalsModule)
}

func (analysis *JestCallAnalysis) hasGlobalAlias(name string) bool {
	return len(analysis.globalAliases) > 0 && analysis.globalAliases[name] != ""
}

func (analysis *JestCallAnalysis) applyGlobalAlias(name string) string {
	if name == "" || len(analysis.globalAliases) == 0 {
		return name
	}
	if canon, ok := analysis.globalAliases[name]; ok {
		return canon
	}
	return name
}

// peekJestFnCallRootIdentifier walks the left spine of a call/member chain
// matching test_framework.GetMemberEntries(node) and returns the root
// identifier name and node without allocating a MemberEntry slice.
func peekJestFnCallRootIdentifier(node *ast.Node) (string, *ast.Node) {
	cur := node
	for cur != nil {
		cur = ast.SkipParentheses(cur)
		if cur == nil {
			return "", nil
		}
		switch cur.Kind {
		case ast.KindIdentifier:
			text := cur.AsIdentifier().Text
			if text == "" {
				return "", nil
			}
			return text, cur
		case ast.KindCallExpression:
			cur = cur.AsCallExpression().Expression
		case ast.KindPropertyAccessExpression:
			cur = cur.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			cur = cur.AsElementAccessExpression().Expression
		case ast.KindTaggedTemplateExpression:
			cur = cur.AsTaggedTemplateExpression().Tag
		default:
			return "", nil
		}
	}
	return "", nil
}

func (analysis *JestCallAnalysis) parseJestFnCallWithReason(node *ast.Node) jestCallParseResult {
	if node == nil || node.Kind != ast.KindCallExpression {
		return jestCallParseResult{}
	}

	localName, localNode := peekJestFnCallRootIdentifier(node)
	if localNode == nil {
		return jestCallParseResult{}
	}

	analysis.ensureFastRejectState()
	if !analysis.hasJestGlobals && !JEST_METHOD_NAMES[localName] && !analysis.hasGlobalAlias(localName) {
		return jestCallParseResult{}
	}

	callExpr := node.AsCallExpression()
	// Fast path for inner expect(x) inside expect(x).toBe(y) before
	// allocating member entries or touching ctx.Refs.
	if ast.SkipParentheses(callExpr.Expression) == localNode &&
		analysis.isInnerExpectCall(node, localName, nil) {
		return jestCallParseResult{}
	}

	name, originalNode, headType := analysis.resolveJestFunctionIdentifierReference(localName, localNode)
	if name == "" {
		return jestCallParseResult{}
	}
	name = analysis.applyGlobalAlias(name)
	if !JEST_METHOD_NAMES[name] {
		return jestCallParseResult{}
	}

	memberEntries := GetJestFnMemberEntries(node)
	if len(memberEntries) == 0 || memberEntries[0].Node != localNode {
		return jestCallParseResult{}
	}

	var members []string
	if len(memberEntries) > 1 {
		members = make([]string, len(memberEntries)-1)
		for i, entry := range memberEntries[1:] {
			members[i] = entry.Name
		}
	}

	if isEachFactoryCall(callExpr, members) || isInvalidTaggedTemplateCall(callExpr, members) {
		return jestCallParseResult{
			reason: rejectedExpectParseReasonWithName(node, name, memberEntries),
		}
	}
	if analysis.isInnerExpectCall(node, localName, members) {
		return jestCallParseResult{}
	}

	kind := GetJestKind(name)
	if kind == JestFnTypeUnknown {
		return jestCallParseResult{}
	}
	if kind != JestFnTypeExpect && kind != JestFnTypeJest && !isValidJestCall(name, members) {
		return jestCallParseResult{}
	}
	if kind != JestFnTypeExpect && !isOutermostJestCall(node, memberEntries) {
		return jestCallParseResult{}
	}

	parsed := &ParsedJestFnCall{
		ParsedCall: testFramework.ParsedCall{
			Name:          name,
			LocalName:     localName,
			Kind:          kind,
			Members:       members,
			MemberEntries: memberEntries[1:],
			Head: ParsedJestFnCallHead{
				Type: headType,
				Local: ParsedJestFnCallHeadEntry{
					Value: localName,
					Node:  localNode,
				},
				Original: ParsedJestFnCallHeadEntry{
					Value: name,
					Node:  originalNode,
				},
			},
		},
	}

	if kind == JestFnTypeExpect {
		reason := applyParsedExpectCall(parsed)
		if reason != ExpectParseReasonNone {
			if reason == ExpectParseReasonMatcherNotFound && IsMemberAccessNode(node.Parent) {
				reason = ExpectParseReasonMatcherNotCalled
			}
			if FindTopMostCallExpression(node) != node {
				reason = ExpectParseReasonNone
			}
			return jestCallParseResult{reason: reason}
		}
	}

	return jestCallParseResult{parsed: parsed}
}

// rejectedExpectParseReasonWithName preserves valid-expect's diagnostics for
// syntax shapes that cannot be successful Jest calls. The ordinary parser
// still returns no parsed call for these shapes; only the reason-aware
// analysis consumes this result.
func rejectedExpectParseReasonWithName(
	node *ast.Node,
	resolvedName string,
	memberEntries []ParsedJestFnMemberEntry,
) string {
	if resolvedName != "expect" {
		return ExpectParseReasonNone
	}

	_, _, reason := findExpectModifiersAndMatcher(memberEntries[1:])
	if reason == ExpectParseReasonMatcherNotFound && IsMemberAccessNode(node.Parent) {
		reason = ExpectParseReasonMatcherNotCalled
	}
	if reason != ExpectParseReasonNone && FindTopMostCallExpression(node) != node {
		return ExpectParseReasonNone
	}
	return reason
}

// FindTopMostCallExpression walks up member/call chains to the outermost CallExpression,
// matching eslint-plugin-jest's findTopMostCallExpression.
func FindTopMostCallExpression(node *ast.Node) *ast.Node {
	if node == nil || node.Kind != ast.KindCallExpression {
		return node
	}

	top := node
	parent := node.Parent
	for parent != nil {
		if parent.Kind == ast.KindParenthesizedExpression {
			parent = parent.Parent
			continue
		}
		if parent.Kind == ast.KindCallExpression {
			top = parent
			parent = parent.Parent
			continue
		}
		if parent.Kind != ast.KindPropertyAccessExpression &&
			parent.Kind != ast.KindElementAccessExpression {
			break
		}
		parent = parent.Parent
	}

	return top
}

func FindImportDeclaration(node *ast.Node) *ast.ImportDeclaration {
	return testFramework.FindImportDeclaration(node)
}

func applyParsedExpectCall(parsed *ParsedJestFnCall) string {
	modifierEntries, matcher, err := findExpectModifiersAndMatcher(parsed.MemberEntries)
	if err != "" {
		return err
	}

	parsed.ModifierEntries = modifierEntries
	parsed.Matcher = matcher.Name
	parsed.MatcherEntry = matcher
	if len(modifierEntries) > 0 {
		parsed.Modifiers = make([]string, len(modifierEntries))
		for i, entry := range modifierEntries {
			parsed.Modifiers[i] = entry.Name
		}
	}
	return ExpectParseReasonNone
}

// isInnerExpectCall detects expect() calls embedded in a matcher chain
// (e.g. expect(1) in expect(1).toBe(2)) before running type-checker resolution.
func (analysis *JestCallAnalysis) isInnerExpectCall(node *ast.Node, localName string, members []string) bool {
	if len(members) > 0 || !IsMemberAccessNode(node.Parent) {
		return false
	}
	if FindTopMostCallExpression(node) == node {
		return false
	}
	name := analysis.applyGlobalAlias(localName)
	return GetJestKind(name) == JestFnTypeExpect
}

func findExpectModifiersAndMatcher(entries []ParsedJestFnMemberEntry) (
	[]ParsedJestFnMemberEntry,
	*ParsedJestFnMemberEntry,
	string,
) {
	if len(entries) == 0 {
		return nil, nil, ExpectParseReasonMatcherNotFound
	}

	modifiers := make([]ParsedJestFnMemberEntry, 0, len(entries))
	for _, member := range entries {
		if member.TaggedTemplate != nil {
			return nil, nil, ExpectParseReasonModifierUnknown
		}
		_, accessor := GetAccessorReceiverAndParent(&member)
		if accessor == nil {
			return nil, nil, ExpectParseReasonModifierUnknown
		}

		grandparent := ast.WalkUpParenthesizedExpressions(accessor.Parent)
		if grandparent != nil && grandparent.Kind == ast.KindCallExpression {
			return modifiers, &member, ExpectParseReasonNone
		}

		switch len(modifiers) {
		case 0:
			if !EXPECT_MODIFIER_NAMES[member.Name] {
				return nil, nil, ExpectParseReasonModifierUnknown
			}
		case 1:
			if member.Name != "not" {
				return nil, nil, ExpectParseReasonModifierUnknown
			}
			first := modifiers[0].Name
			if first != "rejects" && first != "resolves" {
				return nil, nil, ExpectParseReasonModifierUnknown
			}
		default:
			return nil, nil, ExpectParseReasonModifierUnknown
		}

		modifiers = append(modifiers, member)
	}

	return nil, nil, ExpectParseReasonMatcherNotFound
}

func (analysis *JestCallAnalysis) resolveJestFunctionIdentifierReference(
	localName string,
	identifier *ast.Node,
) (string, *ast.Node, JestImportMode) {
	if identifier == nil || identifier.Kind != ast.KindIdentifier {
		return localName, identifier, JEST_GLOBAL_MODE
	}
	var sym *ast.Symbol
	if analysis.ctx.Refs != nil {
		sym = analysis.ctx.Refs.Resolve(identifier)
	}
	if sym == nil {
		return localName, identifier, JEST_GLOBAL_MODE
	}
	if entry, ok := analysis.symbolRefs[sym]; ok {
		switch entry.kind {
		case jestSymbolRefImport:
			return entry.importedName, entry.originalNode, JEST_IMPORT_MODE
		case jestSymbolRefLocalShadow:
			return "", nil, JEST_GLOBAL_MODE
		default:
			return localName, identifier, JEST_GLOBAL_MODE
		}
	}
	name, originalNode, mode := testFramework.ResolveFunctionIdentifierReferenceFromSymbol(
		localName,
		identifier,
		sym,
		analysis.ctx.SourceFile,
		JestGlobalsModule,
	)
	var entry jestSymbolRefCacheEntry
	switch {
	case mode == JEST_IMPORT_MODE:
		entry = jestSymbolRefCacheEntry{
			kind:         jestSymbolRefImport,
			importedName: name,
			originalNode: originalNode,
		}
	case name == "":
		entry = jestSymbolRefCacheEntry{kind: jestSymbolRefLocalShadow}
	default:
		entry = jestSymbolRefCacheEntry{kind: jestSymbolRefGlobal}
	}
	if analysis.symbolRefs == nil {
		analysis.symbolRefs = map[*ast.Symbol]jestSymbolRefCacheEntry{}
	}
	analysis.symbolRefs[sym] = entry
	return name, originalNode, mode
}

// ResolveFunctionReferenceForModule is the Jest-facing adapter for shared
// module reference resolution.
func ResolveFunctionReferenceForModule(
	node *ast.Node,
	localName string,
	localNode *ast.Node,
	ctx rule.RuleContext,
	importModule string,
) (string, *ast.Node, JestImportMode) {
	if node == nil || node.Kind != ast.KindCallExpression {
		return "", nil, JEST_GLOBAL_MODE
	}
	identifier := ResolveFirstIdentifier(node.AsCallExpression().Expression)
	if identifier == nil || identifier.Kind != ast.KindIdentifier {
		return "", nil, JEST_GLOBAL_MODE
	}
	var sym *ast.Symbol
	if ctx.Refs != nil {
		sym = ctx.Refs.Resolve(identifier)
	}
	return testFramework.ResolveFunctionIdentifierReferenceFromSymbol(
		localName,
		identifier,
		sym,
		ctx.SourceFile,
		importModule,
	)
}

// ResolveFirstIdentifier walks the left side of a call/member chain and returns
// the first identifier it finds, if any.
func ResolveFirstIdentifier(node *ast.Node) *ast.Node {
	return testFramework.ResolveFirstIdentifier(node)
}

func isEachFactoryCall(callExpr *ast.CallExpression, members []string) bool {
	if callExpr == nil || len(members) == 0 || members[len(members)-1] != "each" {
		return false
	}

	// Only skip the factory layer so members (e.g. each/only/skip) are preserved on the actual call.
	// .each has a "factory call + actual call" shape:
	// - factory:  describe.each(...)
	// - actual:
	// 	- CallExpression: describe.each(...)(...)
	// 	- TaggedTemplateExpression: describe[`each`](...)(...)
	//  - PropertyAccessExpression: describe["each"](...)(...)
	expr := ast.SkipParentheses(callExpr.Expression)
	if expr == nil {
		return true
	}
	switch expr.Kind {
	case ast.KindCallExpression, ast.KindTaggedTemplateExpression:
		return false
	default:
		return true
	}
}

func isInvalidTaggedTemplateCall(callExpr *ast.CallExpression, members []string) bool {
	if callExpr == nil || callExpr.Expression == nil {
		return false
	}
	expr := ast.SkipParentheses(callExpr.Expression)
	if expr == nil || expr.Kind != ast.KindTaggedTemplateExpression {
		return false
	}

	return len(members) == 0 || members[len(members)-1] != "each"
}

// isOutermostJestCall reports whether node is a whole Jest call rather than one
// link of a longer chain, matching the last two checks of eslint-plugin-jest's
// parseJestFnCall for everything but `expect`. Every link except the last must
// be accessed as a member, so `describe('a', fn).only('b')` is not a chain, and
// node itself must not be called or accessed, so `x().y.z()` does not parse
// `x()`.
func isOutermostJestCall(node *ast.Node, entries []ParsedJestFnMemberEntry) bool {
	for _, entry := range entries[:len(entries)-1] {
		if entry.TaggedTemplate != nil || !IsMemberAccessNode(internalUtils.ESTreeParent(entry.Node)) {
			return false
		}
	}
	parent := internalUtils.ESTreeParent(node)
	return parent == nil || (parent.Kind != ast.KindCallExpression && !IsMemberAccessNode(parent))
}

func isValidJestCall(name string, members []string) bool {
	if len(members) == 0 {
		return VALID_JEST_FN_CALL_CHAINS[name]
	}
	var buf [64]byte
	n := copy(buf[:], name)
	if n < len(name) {
		return false
	}
	for _, member := range members {
		if n+1+len(member) > len(buf) {
			return false
		}
		buf[n] = '.'
		n++
		n += copy(buf[n:], member)
	}
	return VALID_JEST_FN_CALL_CHAINS[string(buf[:n])]
}

func UnwrapBasicTypeAssertions(node *ast.Node) *ast.Node {
	return testFramework.FollowTypeAssertionChain(node)
}

func GetAccessorReceiverAndParent(entry *ParsedJestFnMemberEntry) (*ast.Node, *ast.Node) {
	return testFramework.AccessorReceiverAndParent(entry)
}

func IsNamedMember(node *ast.Node, name string) bool {
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindIdentifier:
		return node.AsIdentifier().Text == name
	case ast.KindStringLiteral:
		return node.AsStringLiteral().Text == name
	case ast.KindNoSubstitutionTemplateLiteral:
		return node.AsNoSubstitutionTemplateLiteral().Text == name
	case ast.KindPrivateIdentifier:
		return node.AsPrivateIdentifier().Text == name
	default:
		return false
	}
}

// ReceiverBeforeInvocation returns the expression before .m() or ["m"]() on a
// call, such as `expect(x).not` before `.toBe()`.
func ReceiverBeforeInvocation(matcherCall *ast.Node) *ast.Node {
	if matcherCall == nil || matcherCall.Kind != ast.KindCallExpression {
		return nil
	}

	expr := ast.SkipParentheses(matcherCall.AsCallExpression().Expression)
	if expr == nil {
		return nil
	}
	switch expr.Kind {
	case ast.KindPropertyAccessExpression:
		return expr.AsPropertyAccessExpression().Expression
	case ast.KindElementAccessExpression:
		return expr.AsElementAccessExpression().Expression
	default:
		return nil
	}
}

// resolveNamedTestCallback resolves the callback function node for a Jest test call.
// Inline callbacks are not returned; they are tracked via the enclosing test call.
func resolveNamedTestCallback(ctx rule.RuleContext, callExpr *ast.CallExpression) jestCallbackInfo {
	if callExpr == nil || callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) < 2 {
		return jestCallbackInfo{}
	}

	return resolveNamedCallback(ctx, jestTestCallbackArgument(callExpr))
}

// resolveNamedCallback resolves an identifier passed as a callback to the
// same-file function it names.
func resolveNamedCallback(ctx rule.RuleContext, callback *ast.Node) jestCallbackInfo {
	if callback == nil || ast.IsFunctionExpressionOrArrowFunction(callback) {
		return jestCallbackInfo{}
	}
	if callback.Kind != ast.KindIdentifier {
		return jestCallbackInfo{}
	}

	name := callback.AsIdentifier().Text
	if ctx.Refs != nil {
		return jestCallbackInfo{
			functionNode: testFramework.LocalFunctionImplementation(ctx.SourceFile, ctx.Refs, ctx.Refs.Resolve(callback)),
			name:         name,
		}
	}
	decl := internalUtils.GetDeclaration(ctx.TypeChecker, callback)
	if decl == nil {
		return jestCallbackInfo{name: name}
	}

	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		fn := decl.AsFunctionDeclaration()
		if fn == nil {
			return jestCallbackInfo{name: name}
		}
		return jestCallbackInfo{functionNode: fn.AsNode(), name: name}
	case ast.KindVariableDeclaration:
		vd := decl.AsVariableDeclaration()
		if vd == nil {
			return jestCallbackInfo{name: name}
		}
		if fn := testCallbackInitializerFunction(vd.Initializer); fn != nil {
			return jestCallbackInfo{functionNode: fn, name: name}
		}
		return jestCallbackInfo{name: name}
	default:
		return jestCallbackInfo{name: name}
	}
}

func testCallbackInitializerFunction(initializer *ast.Node) *ast.Node {
	if initializer == nil {
		return nil
	}
	init := internalUtils.SkipAssertionsAndParens(initializer)
	if ast.IsFunctionExpressionOrArrowFunction(init) {
		return init
	}
	return nil
}
