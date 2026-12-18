// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package prefer_map_from_entries

import (
	"cmp"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

const (
	messageID           = "prefer-map-from-entries"
	messageIDSuggestion = "prefer-map-from-entries/suggestion"
)

var (
	reportMessage = rule.RuleMessage{
		Id:          messageID,
		Description: "Prefer `new Map()` over `Object.fromEntries()` when using the result as a map.",
	}
	suggestionMessage = rule.RuleMessage{
		Id:          messageIDSuggestion,
		Description: "Convert the object to a `Map`.",
	}
	objectCallMethods = []string{"hasOwn", "entries", "keys", "values"}
	jsdocTypeTags     = [...]string{
		"param",
		"argument",
		"arg",
		"type",
		"returns",
		"return",
		"template",
		"this",
		"overload",
		"satisfies",
		"constructor",
		"class",
		"implements",
		"extends",
		"augments",
	}
)

type ruleState struct {
	ctx             rule.RuleContext
	directEvalCache map[*ast.Node]bool
	keyEvaluator    *staticeval.StaticStringEvaluator
	typeOnlyExports map[string]struct{}
	exportsScanned  bool
	typeReviewState uint8 // 0 = unknown, 1 = false, 2 = true
}

func (s *ruleState) hasDirectEval(scopeBlock *ast.Node) bool {
	if scopeBlock == nil {
		return false
	}
	if found, ok := s.directEvalCache[scopeBlock]; ok {
		return found
	}
	found := hasDirectEvalInSubtree(scopeBlock)
	if s.directEvalCache == nil {
		s.directEvalCache = make(map[*ast.Node]bool)
	}
	s.directEvalCache[scopeBlock] = found
	return found
}

func (s *ruleState) evalComputedKey(expr *ast.Node) (string, bool) {
	if s.keyEvaluator == nil {
		s.keyEvaluator = staticeval.NewStaticStringEvaluatorWithoutScope()
	}
	return s.keyEvaluator.EvalToString(expr)
}

func (s *ruleState) isTypeOnlyExported(name string) bool {
	if !s.exportsScanned {
		s.exportsScanned = true
		s.typeOnlyExports = collectTypeOnlyExportedNames(s.ctx.SourceFile)
	}
	_, ok := s.typeOnlyExports[name]
	return ok
}

func (s *ruleState) needsTypeReview() bool {
	if s.typeReviewState == 0 {
		if !ast.IsSourceFileJS(s.ctx.SourceFile) || hasJavaScriptTypeChecking(s.ctx) {
			s.typeReviewState = 2
		} else {
			s.typeReviewState = 1
		}
	}
	return s.typeReviewState == 2
}

func (s *ruleState) checkVariableDeclaration(node *ast.Node) {
	decl := node.AsVariableDeclaration()
	if decl == nil || decl.Initializer == nil {
		return
	}
	init := utils.ESTreeRuntimeExpression(decl.Initializer)
	if init == nil || init.Kind != ast.KindCallExpression {
		return
	}
	// Fast bail-out: only proceed for `.fromEntries(...)` initializers.
	rawCallee := init.AsCallExpression().Expression
	callee := utils.ESTreeRuntimeExpression(rawCallee)
	if callee == nil || callee.Kind != ast.KindPropertyAccessExpression {
		return
	}
	prop := callee.AsPropertyAccessExpression().Name()
	if prop == nil || prop.Kind != ast.KindIdentifier || prop.Text() != "fromEntries" {
		return
	}

	nameNode := decl.Name()
	if nameNode == nil || !ast.IsIdentifier(nameNode) ||
		utils.ESTreeType(node) != nil ||
		utils.GetVarDeclListKind(node.Parent) != "const" ||
		utils.IsInAmbientContext(node) ||
		isExportedVariableDeclaration(node) {
		return
	}

	ctx := s.ctx
	fromEntriesCall, ok := matchObjectFromEntriesCall(ctx, init)
	if !ok {
		return
	}

	if isTopLevelVariableDeclaration(node, ctx.SourceFile) && s.isTypeOnlyExported(nameNode.Text()) {
		return
	}

	sym := node.Symbol()
	if sym == nil || authoredDeclarationCount(sym) != 1 || ctx.Refs == nil {
		return
	}

	scopeBlock := ast.GetEnclosingBlockScopeContainer(node)
	if s.hasDirectEval(scopeBlock) {
		return
	}

	operations := s.collectReferenceOperations(sym)
	if len(operations) == 0 {
		return
	}

	if !ctx.WantsEdits() {
		ctx.ReportNode(init, reportMessage)
		return
	}

	buildFixes := func() []rule.RuleFix {
		return buildConversionFixes(ctx, fromEntriesCall.RawCallee, operations)
	}

	if s.needsTypeReview() {
		ctx.ReportNodeWithDeferredSuggestions(init, reportMessage, func() []rule.RuleSuggestion {
			fixes := buildFixes()
			if len(fixes) == 0 {
				return nil
			}
			return []rule.RuleSuggestion{{
				Message:  suggestionMessage,
				FixesArr: fixes,
			}}
		})
	} else {
		ctx.ReportNodeWithDeferredFixes(init, reportMessage, buildFixes)
	}
}

var PreferMapFromEntriesRule = rule.Rule{
	Name:   "unicorn/prefer-map-from-entries",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		state := ruleState{ctx: ctx}
		return rule.RuleListeners{
			ast.KindVariableDeclaration: state.checkVariableDeclaration,
		}
	},
}

type operationKind uint8

const (
	opObjectHasOwn operationKind = iota
	opObjectIterable
	opMemberGet
	opMemberSet
	opMemberDelete
)

type mapOperation struct {
	kind       operationKind
	node       *ast.Node
	identifier *ast.Node
	receiver   *ast.Node
	key        string
	method     string
	valueNode  *ast.Node
}

func nodeTextRange(sf *ast.SourceFile, node *ast.Node) core.TextRange {
	return core.NewTextRange(scanner.GetTokenPosOfNode(node, sf, false), node.End())
}

func nodeText(sf *ast.SourceFile, node *ast.Node) string {
	return sf.Text()[scanner.GetTokenPosOfNode(node, sf, false):node.End()]
}

func (op mapOperation) replacement(sf *ast.SourceFile, fixRange core.TextRange) string {
	switch op.kind {
	case opObjectHasOwn:
		text := op.identifier.Text() + ".has(" + unicornutil.QuoteString(op.key, '\'') + ")"
		if utils.NeedsLeadingSpaceForReplacement(sf.Text(), fixRange.Pos(), text) {
			return " " + text
		}
		return text
	case opObjectIterable:
		text := "[..." + nodeText(sf, op.receiver) + "." + op.method + "()]"
		if unicornutil.NeedsSemicolonBefore(sf, op.node, text) {
			return ";" + text
		}
		return text
	case opMemberGet:
		return nodeText(sf, op.receiver) + ".get(" + unicornutil.QuoteString(op.key, '\'') + ")"
	case opMemberSet:
		return nodeText(sf, op.receiver) + ".set(" + unicornutil.QuoteString(op.key, '\'') + ", " + callArgumentText(sf, op.valueNode) + ")"
	case opMemberDelete:
		text := nodeText(sf, op.receiver) + ".delete(" + unicornutil.QuoteString(op.key, '\'') + ")"
		if unicornutil.NeedsSemicolonBefore(sf, op.node, text) {
			return ";" + text
		}
		return text
	default:
		return ""
	}
}

func buildConversionFixes(ctx rule.RuleContext, rawCallee *ast.Node, operations []mapOperation) []rule.RuleFix {
	sf := ctx.SourceFile
	calleeRange := nodeTextRange(sf, rawCallee)
	comments := ctx.Comments.All()
	if utils.HasCommentInSpan(comments, calleeRange.Pos(), calleeRange.End()) {
		return nil
	}

	fixes := make([]rule.RuleFix, 0, 1+len(operations))
	fixes = append(fixes, rule.RuleFixReplaceRange(calleeRange, "new Map"))
	for _, op := range operations {
		fixRange := nodeTextRange(sf, op.node)
		if utils.HasCommentInSpan(comments, fixRange.Pos(), fixRange.End()) {
			return nil
		}
		fixes = append(fixes, rule.RuleFixReplaceRange(fixRange, op.replacement(sf, fixRange)))
	}
	return fixes
}

func callArgumentText(sf *ast.SourceFile, node *ast.Node) string {
	right := utils.ESTreeRuntimeExpression(node)
	text := nodeText(sf, right)
	if utils.IsCommaOperator(right) {
		return "(" + text + ")"
	}
	return text
}

func isExportedVariableDeclaration(decl *ast.Node) bool {
	if decl.Parent == nil || decl.Parent.Parent == nil {
		return false
	}
	stmt := decl.Parent.Parent
	return stmt.Kind == ast.KindVariableStatement &&
		utils.ESTreeModifierFlags(stmt)&ast.ModifierFlagsExport != 0
}

func isTopLevelVariableDeclaration(decl *ast.Node, sf *ast.SourceFile) bool {
	return decl.Parent != nil &&
		decl.Parent.Parent != nil &&
		decl.Parent.Parent.Kind == ast.KindVariableStatement &&
		decl.Parent.Parent.Parent == sf.AsNode()
}

func collectTypeOnlyExportedNames(sf *ast.SourceFile) map[string]struct{} {
	if sf == nil || sf.Statements == nil {
		return nil
	}
	var names map[string]struct{}
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindExportDeclaration {
			continue
		}
		exportDecl := stmt.AsExportDeclaration()
		if exportDecl == nil || exportDecl.ModuleSpecifier != nil ||
			exportDecl.ExportClause == nil || exportDecl.ExportClause.Kind != ast.KindNamedExports {
			continue
		}
		named := exportDecl.ExportClause.AsNamedExports()
		if named == nil || named.Elements == nil {
			continue
		}
		for _, elem := range named.Elements.Nodes {
			spec := elem.AsExportSpecifier()
			if spec == nil || (!exportDecl.IsTypeOnly && !spec.IsTypeOnly) {
				continue
			}
			local := spec.PropertyName
			if local == nil {
				local = spec.Name()
			}
			if local != nil && ast.IsIdentifier(local) {
				if names == nil {
					names = make(map[string]struct{})
				}
				names[local.Text()] = struct{}{}
			}
		}
	}
	return names
}

func authoredDeclarationCount(sym *ast.Symbol) int {
	count := 0
	for _, decl := range sym.Declarations() {
		if decl != nil && decl.Kind != ast.KindSourceFile && !utils.IsInJSDocSyntax(decl) && decl.Flags&ast.NodeFlagsReparsed == 0 {
			count++
		}
	}
	return count
}

func isGlobalNameAvailable(ctx rule.RuleContext, location *ast.Node, name string) bool {
	if ctx.Refs == nil {
		return !utils.IsShadowed(location, name)
	}
	if ctx.Refs.HasImplicitWrapperBinding(name) {
		return false
	}
	sym := ctx.Refs.ResolveNameInFile(location, name)
	return !utils.IsRuntimeValueSymbolDeclaredInFile(sym, ctx.SourceFile)
}

func matchObjectFromEntriesCall(ctx rule.RuleContext, init *ast.Node) (unicornutil.DotMethodCall, bool) {
	one := 1
	call, ok := unicornutil.MatchDotMethodCall(init, unicornutil.DotMethodCallOptions{
		Method:              "fromEntries",
		ArgumentsLength:     &one,
		RejectSpreadElement: true,
	})
	if !ok || init.AsCallExpression().TypeArguments != nil {
		return unicornutil.DotMethodCall{}, false
	}
	obj := utils.ESTreeRuntimeExpression(call.Object)
	if obj == nil || !ast.IsIdentifier(obj) || obj.Text() != "Object" {
		return unicornutil.DotMethodCall{}, false
	}
	if !isKnownStringKeyEntries(init.Arguments()[0]) {
		return unicornutil.DotMethodCall{}, false
	}
	if !isGlobalNameAvailable(ctx, init, "Object") || !isGlobalNameAvailable(ctx, init, "Map") {
		return unicornutil.DotMethodCall{}, false
	}
	return call, true
}

func isKnownStringKeyEntries(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}
	return isObjectEntriesCall(node) || isStringKeyEntriesArray(node)
}

func isObjectEntriesCall(node *ast.Node) bool {
	one := 1
	call, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
		Method:              "entries",
		ArgumentsLength:     &one,
		RejectSpreadElement: true,
	})
	if !ok {
		return false
	}
	obj := utils.ESTreeRuntimeExpression(call.Object)
	return obj != nil && ast.IsIdentifier(obj) && obj.Text() == "Object"
}

func isStringKeyEntriesArray(node *ast.Node) bool {
	if node.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	elements := node.AsArrayLiteralExpression().Elements.Nodes
	if len(elements) == 0 {
		return false
	}
	for _, element := range elements {
		if element.Kind == ast.KindSpreadElement || !isStringKeyEntry(element) {
			return false
		}
	}
	return true
}

func isStringKeyEntry(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	elements := node.AsArrayLiteralExpression().Elements.Nodes
	if len(elements) < 2 || elements[0].Kind == ast.KindSpreadElement {
		return false
	}
	key, ok := utils.GetStaticStringLiteralValue(utils.ESTreeRuntimeExpression(elements[0]))
	return ok && !isArrayIndexPropertyName(key)
}

// isArrayIndexPropertyName reports whether key is a canonical ECMAScript array
// index string ("0" .. "4294967294", i.e. 2^32 - 2).
func isArrayIndexPropertyName(key string) bool {
	if key == "0" {
		return true
	}
	if len(key) == 0 || len(key) > 10 || key[0] < '1' || key[0] > '9' {
		return false
	}
	var value uint64
	for i := range len(key) {
		ch := key[i]
		if ch < '0' || ch > '9' {
			return false
		}
		value = value*10 + uint64(ch-'0')
	}
	return value <= 0xfffffffe
}

func isInheritedObjectPropertyName(name string) bool {
	switch name {
	case "__defineGetter__",
		"__defineSetter__",
		"__lookupGetter__",
		"__lookupSetter__",
		"__proto__",
		"constructor",
		"hasOwnProperty",
		"isPrototypeOf",
		"propertyIsEnumerable",
		"toLocaleString",
		"toString",
		"valueOf":
		return true
	default:
		return false
	}
}

func hasDirectEvalInSubtree(node *ast.Node) bool {
	if node == nil || utils.IsJSDocSyntaxNode(node) {
		return false
	}
	if node.Kind == ast.KindExpressionWithTypeArguments {
		return !ast.IsPartOfTypeNode(node) && hasDirectEvalInSubtree(node.Expression())
	}
	if ast.IsTypeNode(node) {
		return false
	}
	if unicornutil.IsDirectEvalCall(node) {
		return true
	}
	return node.ForEachChild(hasDirectEvalInSubtree)
}

func (s *ruleState) collectReferenceOperations(sym *ast.Symbol) []mapOperation {
	ctx := s.ctx
	refs := ctx.Refs.References(sym)
	if len(refs) == 0 {
		return nil
	}

	operations := make([]mapOperation, 0, len(refs))
	sorted := true
	prevPos := -1
	for _, ref := range refs {
		op, ok := getObjectMethodCallOperation(ctx, ref)
		if !ok {
			op, ok = s.getMemberExpressionOperation(ref)
		}
		if !ok {
			return nil
		}
		if pos := op.node.Pos(); pos < prevPos {
			sorted = false
		} else {
			prevPos = pos
		}
		operations = append(operations, op)
	}

	if len(operations) > 1 {
		if !sorted {
			slices.SortFunc(operations, func(left, right mapOperation) int {
				if c := cmp.Compare(left.node.Pos(), right.node.Pos()); c != 0 {
					return c
				}
				return cmp.Compare(right.node.End(), left.node.End())
			})
		}
		sf := ctx.SourceFile
		for i := range len(operations) - 1 {
			left := operations[i].node
			right := operations[i+1].node
			if left.End() > right.Pos() && left.End() > scanner.GetTokenPosOfNode(right, sf, false) {
				return nil
			}
		}
	}

	return operations
}

func getObjectMethodCallOperation(ctx rule.RuleContext, identifier *ast.Node) (mapOperation, bool) {
	parent := utils.ESTreeParent(identifier)
	if parent == nil || parent.Kind != ast.KindCallExpression {
		return mapOperation{}, false
	}

	call, ok := unicornutil.MatchDotMethodCall(parent, unicornutil.DotMethodCallOptions{
		Methods: objectCallMethods,
	})
	if !ok {
		return mapOperation{}, false
	}
	obj := utils.ESTreeRuntimeExpression(call.Object)
	if obj == nil || !ast.IsIdentifier(obj) || obj.Text() != "Object" {
		return mapOperation{}, false
	}

	args := parent.Arguments()
	if len(args) == 0 || utils.ESTreeRuntimeExpression(args[0]) != identifier {
		return mapOperation{}, false
	}
	if !isGlobalNameAvailable(ctx, parent, "Object") {
		return mapOperation{}, false
	}

	method := call.Property.Text()
	if method == "hasOwn" {
		if len(args) != 2 || args[1].Kind == ast.KindSpreadElement {
			return mapOperation{}, false
		}
		key, ok := utils.GetStaticStringLiteralValue(utils.ESTreeRuntimeExpression(args[1]))
		if !ok {
			return mapOperation{}, false
		}
		return mapOperation{
			kind:       opObjectHasOwn,
			node:       parent,
			identifier: identifier,
			key:        key,
		}, true
	}

	if len(args) != 1 {
		return mapOperation{}, false
	}
	return mapOperation{
		kind:       opObjectIterable,
		node:       parent,
		identifier: identifier,
		receiver:   args[0],
		method:     method,
	}, true
}

func (s *ruleState) getMemberExpressionOperation(identifier *ast.Node) (mapOperation, bool) {
	parent := utils.ESTreeParent(identifier)
	if parent == nil || !ast.IsAccessExpression(parent) ||
		utils.IsInJsxTagName(parent) ||
		utils.ESTreeRuntimeExpression(parent.Expression()) != identifier {
		return mapOperation{}, false
	}

	memberParent := utils.ESTreeParent(parent)
	if isTypeScriptExpressionWrapper(memberParent) ||
		isInDestructuringPattern(parent) ||
		isWithinNewExpressionCallee(parent) ||
		memberContainsOptionalChain(parent) ||
		isWithinChainExpression(parent) {
		return mapOperation{}, false
	}

	propertyName, ok := s.staticMemberPropertyName(parent)
	if !ok || isArrayIndexPropertyName(propertyName) || isInheritedObjectPropertyName(propertyName) {
		return mapOperation{}, false
	}

	receiver := parent.Expression()

	if isAssignmentTarget(parent, memberParent) {
		bin := memberParent.AsBinaryExpression()
		if bin.OperatorToken.Kind != ast.KindEqualsToken || !isStandaloneExpression(memberParent) {
			return mapOperation{}, false
		}
		return mapOperation{
			kind:       opMemberSet,
			node:       memberParent,
			identifier: identifier,
			receiver:   receiver,
			key:        propertyName,
			valueNode:  bin.Right,
		}, true
	}

	if isDeleteTarget(parent, memberParent) {
		if !isStandaloneExpression(memberParent) {
			return mapOperation{}, false
		}
		return mapOperation{
			kind:       opMemberDelete,
			node:       memberParent,
			identifier: identifier,
			receiver:   receiver,
			key:        propertyName,
		}, true
	}

	if isUpdateTarget(parent, memberParent) ||
		isCallLikeTarget(parent, memberParent) ||
		isForInOrOfTarget(parent, memberParent) {
		return mapOperation{}, false
	}

	return mapOperation{
		kind:       opMemberGet,
		node:       parent,
		identifier: identifier,
		receiver:   receiver,
		key:        propertyName,
	}, true
}

func (s *ruleState) staticMemberPropertyName(node *ast.Node) (string, bool) {
	if node.Kind == ast.KindPropertyAccessExpression {
		return utils.AccessExpressionStaticName(node)
	}
	key := node.AsElementAccessExpression().ArgumentExpression
	if key == nil {
		return "", false
	}
	if text, ok := utils.GetStaticStringLiteralValue(utils.SkipAssertionsAndParens(key)); ok {
		return text, true
	}
	if hasPossibleSideEffect(key) {
		return "", false
	}
	return s.evalComputedKey(key)
}

func hasPossibleSideEffect(node *ast.Node) bool {
	var evaluator *staticeval.StaticStringEvaluator
	if evaluator.HasSideEffect(node, false) {
		return true
	}
	return containsSpreadOrTag(node)
}

func containsSpreadOrTag(node *ast.Node) bool {
	if node == nil || utils.IsJSDocSyntaxNode(node) {
		return false
	}
	if node.Kind == ast.KindExpressionWithTypeArguments {
		return !ast.IsPartOfTypeNode(node) && containsSpreadOrTag(node.Expression())
	}
	if ast.IsTypeNode(node) {
		return false
	}
	switch node.Kind {
	case ast.KindSpreadElement, ast.KindSpreadAssignment, ast.KindTaggedTemplateExpression:
		return true
	}
	return node.ForEachChild(containsSpreadOrTag)
}

func isTypeScriptExpressionWrapper(node *ast.Node) bool {
	if node == nil || utils.IsJSDocTypeCastWrapper(node) {
		return false
	}
	switch node.Kind {
	case ast.KindAsExpression,
		ast.KindSatisfiesExpression,
		ast.KindNonNullExpression,
		ast.KindTypeAssertionExpression:
		return true
	case ast.KindExpressionWithTypeArguments:
		return !utils.IsClassExtendsHeritageClause(node)
	default:
		return false
	}
}

func isInDestructuringPattern(node *ast.Node) bool {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
			return true
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
			if utils.IsInDestructuringAssignment(cur) {
				return true
			}
		}
	}
	return false
}

func isWithinNewExpressionCallee(node *ast.Node) bool {
	for {
		parent := utils.ESTreeParent(node)
		if parent == nil {
			return false
		}
		if isTypeScriptExpressionWrapper(parent) {
			node = parent
			continue
		}
		if ast.IsAccessExpression(parent) && utils.ESTreeRuntimeExpression(parent.Expression()) == node {
			node = parent
			continue
		}
		return ast.IsNewExpression(parent) && utils.ESTreeRuntimeExpression(parent.Expression()) == node
	}
}

func memberContainsOptionalChain(member *ast.Node) bool {
	if ast.IsOptionalChain(member) {
		return true
	}
	if member.Kind == ast.KindElementAccessExpression {
		return containsOptionalChain(member.AsElementAccessExpression().ArgumentExpression)
	}
	return false
}

func containsOptionalChain(node *ast.Node) bool {
	if node == nil || utils.IsJSDocSyntaxNode(node) {
		return false
	}
	if node.Kind == ast.KindExpressionWithTypeArguments {
		return !ast.IsPartOfTypeNode(node) && containsOptionalChain(node.Expression())
	}
	if ast.IsTypeNode(node) {
		return false
	}
	if ast.IsOptionalChain(node) {
		return true
	}
	return node.ForEachChild(containsOptionalChain)
}

func isWithinChainExpression(node *ast.Node) bool {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if ast.IsOptionalChain(cur) {
			return true
		}
	}
	return false
}

func isStandaloneExpression(node *ast.Node) bool {
	parent := utils.ESTreeParent(node)
	return parent != nil && parent.Kind == ast.KindExpressionStatement &&
		utils.ESTreeRuntimeExpression(parent.Expression()) == node
}

func isAssignmentTarget(node, parent *ast.Node) bool {
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := parent.AsBinaryExpression()
	return bin != nil && bin.OperatorToken != nil &&
		ast.IsAssignmentOperator(bin.OperatorToken.Kind) &&
		utils.ESTreeRuntimeExpression(bin.Left) == node
}

func isDeleteTarget(node, parent *ast.Node) bool {
	return parent != nil && parent.Kind == ast.KindDeleteExpression &&
		utils.ESTreeRuntimeExpression(parent.Expression()) == node
}

func isUpdateTarget(node, parent *ast.Node) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPostfixUnaryExpression:
		op := parent.AsPostfixUnaryExpression()
		return (op.Operator == ast.KindPlusPlusToken || op.Operator == ast.KindMinusMinusToken) &&
			utils.ESTreeRuntimeExpression(op.Operand) == node
	case ast.KindPrefixUnaryExpression:
		op := parent.AsPrefixUnaryExpression()
		return (op.Operator == ast.KindPlusPlusToken || op.Operator == ast.KindMinusMinusToken) &&
			utils.ESTreeRuntimeExpression(op.Operand) == node
	default:
		return false
	}
}

func isCallLikeTarget(node, parent *ast.Node) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		return utils.ESTreeRuntimeExpression(parent.Expression()) == node
	case ast.KindTaggedTemplateExpression:
		return utils.ESTreeRuntimeExpression(parent.AsTaggedTemplateExpression().Tag) == node
	default:
		return false
	}
}

func isForInOrOfTarget(node, parent *ast.Node) bool {
	if parent == nil || (parent.Kind != ast.KindForInStatement && parent.Kind != ast.KindForOfStatement) {
		return false
	}
	return utils.ESTreeRuntimeExpression(parent.AsForInOrOfStatement().Initializer) == node
}

func hasJavaScriptTypeChecking(ctx rule.RuleContext) bool {
	if prog := lintprogram.FromContext(&ctx); prog != nil {
		if opts := prog.Options(); opts != nil && opts.CheckJs.IsTrue() {
			return true
		}
	}
	comments := ctx.Comments.All()
	if len(comments) == 0 {
		return false
	}
	text := ctx.SourceFile.Text()
	for _, comment := range comments {
		value := utils.CommentValue(text, comment)
		if hasTSCheckComment(value) ||
			(comment.Kind == ast.KindMultiLineCommentTrivia && hasJSDocTypeTag(value)) {
			return true
		}
	}
	return false
}

func hasTSCheckComment(value string) bool {
	s := strings.TrimLeftFunc(value, ecmascript.IsWhiteSpaceOrLineTerminator)
	if len(s) > 0 && (s[0] == '*' || s[0] == '/') {
		s = strings.TrimLeftFunc(s[1:], ecmascript.IsWhiteSpaceOrLineTerminator)
	}
	const directive = "@ts-check"
	if !hasPrefixFoldASCII(s, directive) {
		return false
	}
	return len(s) == len(directive) || !isASCIIWordByte(s[len(directive)])
}

func hasJSDocTypeTag(value string) bool {
	s := strings.TrimLeftFunc(value, ecmascript.IsWhiteSpaceOrLineTerminator)
	if len(s) == 0 || s[0] != '*' {
		return false
	}
	for {
		idx := strings.IndexByte(s, '@')
		if idx < 0 {
			return false
		}
		s = s[idx+1:]
		if matchesJSDocTypeTagName(s) {
			return true
		}
	}
}

func matchesJSDocTypeTagName(rest string) bool {
	for _, tag := range jsdocTypeTags {
		if strings.HasPrefix(rest, tag) && (len(rest) == len(tag) || !isASCIIWordByte(rest[len(tag)])) {
			return true
		}
	}
	return false
}

func hasPrefixFoldASCII(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := range len(prefix) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != prefix[i] {
			return false
		}
	}
	return true
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}
