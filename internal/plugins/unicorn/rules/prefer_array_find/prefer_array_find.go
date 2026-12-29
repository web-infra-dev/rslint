// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_array_find

import (
	"cmp"
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed prefer_array_find.schema.json
var schemaJSON []byte

const (
	messageIDZeroIndex                = "error-zero-index"
	messageIDShift                    = "error-shift"
	messageIDPop                      = "error-pop"
	messageIDAtZero                   = "error-at-zero"
	messageIDAtMinusOne               = "error-at-minus-one"
	messageIDSliceMinusOne            = "error-slice-minus-one"
	messageIDDestructuringDeclaration = "error-destructuring-declaration"
	messageIDDestructuringAssignment  = "error-destructuring-assignment"
	messageIDVariable                 = "error-variable"
	suggestionID                      = "prefer-array-find/suggestion"
)

var (
	arrayReceiverOptions = unicornutil.ArrayReceiverOptions{
		CheckArrayProducers:    true,
		CheckInterfaceHeritage: true,
		ReadJSDoc:              true,
	}
	filterMinArgs = 1
	filterMaxArgs = 2
	zeroArgs      = 0
	oneArg        = 1

	filterCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "filter",
		MinimumArguments:    &filterMinArgs,
		MaximumArguments:    &filterMaxArgs,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
	shiftCallOptions = unicornutil.DotMethodCallOptions{
		Method:          "shift",
		ArgumentsLength: &zeroArgs,
	}
	popCallOptions = unicornutil.DotMethodCallOptions{
		Method:          "pop",
		ArgumentsLength: &zeroArgs,
	}
	atCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "at",
		ArgumentsLength:     &oneArg,
		RejectSpreadElement: true,
	}
	sliceCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "slice",
		ArgumentsLength:     &oneArg,
		RejectSpreadElement: true,
	}
	sliceTailCallOptions = unicornutil.DotMethodCallOptions{
		Methods:         []string{"pop", "shift"},
		ArgumentsLength: &zeroArgs,
	}
)

func ruleMessage(id string) rule.RuleMessage {
	switch id {
	case messageIDVariable:
		return rule.RuleMessage{Id: id, Description: "Prefer `.find(…)` over `.filter(…)`."}
	case messageIDZeroIndex:
		return rule.RuleMessage{Id: id, Description: "Prefer `.find(…)` over `.filter(…)[0]`."}
	case messageIDAtZero:
		return rule.RuleMessage{Id: id, Description: "Prefer `.find(…)` over `.filter(…).at(0)`."}
	case messageIDShift:
		return rule.RuleMessage{Id: id, Description: "Prefer `.find(…)` over `.filter(…).shift()`."}
	case messageIDPop:
		return rule.RuleMessage{Id: id, Description: "Prefer `.findLast(…)` over `.filter(…).pop()`."}
	case messageIDAtMinusOne:
		return rule.RuleMessage{Id: id, Description: "Prefer `.findLast(…)` over `.filter(…).at(-1)`."}
	case messageIDSliceMinusOne:
		return rule.RuleMessage{Id: id, Description: "Prefer `.findLast(…)` over `.filter(…).slice(-1)`."}
	case messageIDDestructuringDeclaration, messageIDDestructuringAssignment:
		return rule.RuleMessage{Id: id, Description: "Prefer `.find(…)` over destructuring `.filter(…)`."}
	default:
		return rule.RuleMessage{Id: id}
	}
}

func parseCheckFromLast(options []any) bool {
	if len(options) == 0 {
		return true
	}
	object, ok := options[0].(map[string]any)
	if !ok {
		return true
	}
	if value, ok := object["checkFromLast"].(bool); ok {
		return value
	}
	return true
}

var PreferArrayFindRule = rule.Rule{
	Name:   "unicorn/prefer-array-find",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "filter") {
			return nil
		}
		ruleCtx := ctx
		checkFromLast := parseCheckFromLast(options)

		// Collect `.filter` property accesses on enter and emit in post-order at
		// EOF, preserving ESLint's exact diagnostic ordering without registering
		// a non-EOF exit listener on every AST node.
		var filterAccesses []*ast.Node
		return rule.RuleListeners{
			ast.KindPropertyAccessExpression: func(node *ast.Node) {
				name := node.AsPropertyAccessExpression().Name()
				if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "filter" {
					return
				}
				filterAccesses = append(filterAccesses, node)
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(filterAccesses) == 0 {
					return
				}
				if len(filterAccesses) > 1 {
					slices.SortFunc(filterAccesses, func(a, b *ast.Node) int {
						if d := cmp.Compare(a.End(), b.End()); d != 0 {
							return d
						}
						return cmp.Compare(b.Pos(), a.Pos())
					})
				}
				for _, node := range filterAccesses {
					checkFilterAccess(ruleCtx, node, checkFromLast)
				}
			},
		}
	},
}

func checkFilterAccess(ctx rule.RuleContext, propAccess *ast.Node, checkFromLast bool) {
	name := propAccess.AsPropertyAccessExpression().Name()
	if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "filter" {
		return
	}

	callNode := utils.ESTreeParent(propAccess)
	if callNode == nil || callNode.Kind != ast.KindCallExpression {
		return
	}
	filterCall, ok := unicornutil.MatchDotMethodCall(callNode, filterCallOptions)
	if !ok || filterCall.Callee != propAccess {
		return
	}

	parent := utils.ESTreeParent(callNode)
	if parent == nil {
		return
	}

	switch parent.Kind {
	case ast.KindElementAccessExpression:
		checkFilterZeroIndex(ctx, parent, filterCall)
	case ast.KindPropertyAccessExpression:
		checkFilterTrailingMember(ctx, parent, filterCall, checkFromLast)
	case ast.KindVariableDeclaration:
		checkFilterVariableDeclaration(ctx, parent, filterCall)
	case ast.KindBinaryExpression:
		checkFilterDestructuringAssignment(ctx, parent, filterCall)
	}
}

func isIndexedCollectionFilterReceiver(ctx rule.RuleContext, filterCall unicornutil.DotMethodCall) bool {
	return !unicornutil.IsKnownNonIndexedCollectionWithOptions(ctx, filterCall.Object, arrayReceiverOptions)
}

// checkFilterZeroIndex handles `array.filter(…)[0]` and `array?.filter(…)[0]`.
func checkFilterZeroIndex(ctx rule.RuleContext, accessNode *ast.Node, filterCall unicornutil.DotMethodCall) {
	access := accessNode.AsElementAccessExpression()
	if utils.ESTreeCallCallee(access.Expression) != filterCall.Call {
		return
	}
	if !isRawNumericLiteral(ctx.SourceFile, access.ArgumentExpression, "0") {
		return
	}
	if unicornutil.IsReferenceTarget(accessNode) {
		return
	}
	if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
		return
	}
	reportWithFilterEdits(ctx, filterCall, messageIDZeroIndex, "find", nil, func() []rule.RuleFix {
		if unicornutil.IsReferenceContext(accessNode) || hasCommentAfterFilterCall(ctx, filterCall.Call, accessNode) {
			return nil
		}
		return []rule.RuleFix{
			rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "find"),
			removeMemberExpressionPropertyFix(accessNode),
		}
	})
}

// checkFilterTrailingMember handles `.shift()`, `.at(0)`, `.pop()`, `.at(-1)`,
// `.slice(-1)[0]`, `.slice(-1).pop()`, and `.slice(-1).shift()`.
func checkFilterTrailingMember(ctx rule.RuleContext, memberNode *ast.Node, filterCall unicornutil.DotMethodCall, checkFromLast bool) {
	propAccess := memberNode.AsPropertyAccessExpression()
	if utils.ESTreeCallCallee(propAccess.Expression) != filterCall.Call {
		return
	}
	propName := propAccess.Name()
	if propName == nil || propName.Kind != ast.KindIdentifier {
		return
	}
	method := propName.AsIdentifier().Text
	switch method {
	case "shift", "at":
	case "pop", "slice":
		if !checkFromLast {
			return
		}
	default:
		return
	}

	outerCallNode := utils.ESTreeParent(memberNode)
	if outerCallNode == nil || outerCallNode.Kind != ast.KindCallExpression {
		return
	}

	switch method {
	case "shift":
		outer, ok := unicornutil.MatchDotMethodCall(outerCallNode, shiftCallOptions)
		if !ok || outer.Callee != memberNode || !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportTrailingCall(ctx, outerCallNode, outer, filterCall, messageIDShift, "find")

	case "pop":
		outer, ok := unicornutil.MatchDotMethodCall(outerCallNode, popCallOptions)
		if !ok || outer.Callee != memberNode || !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportTrailingCall(ctx, outerCallNode, outer, filterCall, messageIDPop, "findLast")

	case "at":
		outer, ok := unicornutil.MatchDotMethodCall(outerCallNode, atCallOptions)
		if !ok || outer.Callee != memberNode {
			return
		}
		arg := outerCallNode.Arguments()[0]
		if isRawNumericLiteral(ctx.SourceFile, arg, "0") {
			if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
				return
			}
			reportTrailingCall(ctx, outerCallNode, outer, filterCall, messageIDAtZero, "find")
		} else if checkFromLast && isNegativeOneLiteral(ctx.SourceFile, arg) {
			if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
				return
			}
			reportTrailingCall(ctx, outerCallNode, outer, filterCall, messageIDAtMinusOne, "findLast")
		}

	case "slice":
		sliceCall, ok := unicornutil.MatchDotMethodCall(outerCallNode, sliceCallOptions)
		if !ok || sliceCall.Callee != memberNode || !isNegativeOneLiteral(ctx.SourceFile, outerCallNode.Arguments()[0]) {
			return
		}
		checkFilterSliceLastTail(ctx, sliceCall, filterCall)
	}
}

func checkFilterSliceLastTail(ctx rule.RuleContext, sliceCall, filterCall unicornutil.DotMethodCall) {
	tailParent := utils.ESTreeParent(sliceCall.Call)
	if tailParent == nil {
		return
	}

	switch tailParent.Kind {
	case ast.KindElementAccessExpression:
		access := tailParent.AsElementAccessExpression()
		if access.QuestionDotToken != nil || utils.ESTreeCallCallee(access.Expression) != sliceCall.Call {
			return
		}
		if !isRawNumericLiteral(ctx.SourceFile, access.ArgumentExpression, "0") {
			return
		}
		if unicornutil.IsReferenceTarget(tailParent) {
			return
		}
		if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportWithFilterEdits(ctx, filterCall, messageIDSliceMinusOne, "findLast", nil, func() []rule.RuleFix {
			if unicornutil.IsReferenceContext(tailParent) || hasCommentAfterFilterCall(ctx, filterCall.Call, tailParent) {
				return nil
			}
			fixes := make([]rule.RuleFix, 0, 4)
			fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "findLast"))
			fixes = append(fixes, unicornutil.RemoveMethodCallFixes(sliceCall)...)
			fixes = append(fixes, removeMemberExpressionPropertyFix(tailParent))
			return fixes
		})

	case ast.KindPropertyAccessExpression:
		propAccess := tailParent.AsPropertyAccessExpression()
		if utils.ESTreeCallCallee(propAccess.Expression) != sliceCall.Call {
			return
		}
		tailCallNode := utils.ESTreeParent(tailParent)
		if tailCallNode == nil || tailCallNode.Kind != ast.KindCallExpression {
			return
		}
		tailCall, ok := unicornutil.MatchDotMethodCall(tailCallNode, sliceTailCallOptions)
		if !ok || tailCall.Callee != tailParent || !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportTrailingSliceCall(ctx, tailCallNode, tailCall, sliceCall, filterCall)
	}
}

// checkFilterVariableDeclaration handles `const [foo] = array.filter(…)` and
// `const foo = array.filter(…); foo[0]; [bar] = foo;`.
func checkFilterVariableDeclaration(ctx rule.RuleContext, varDeclNode *ast.Node, filterCall unicornutil.DotMethodCall) {
	// Outside a chain, any optional-chain call is an ESTree ChainExpression.
	if ast.IsOptionalChain(filterCall.Call) {
		return
	}
	varDecl := varDeclNode.AsVariableDeclaration()
	if varDecl == nil || utils.ESTreeRuntimeExpression(varDecl.Initializer) != filterCall.Call {
		return
	}
	declList := varDeclNode.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return
	}
	// Exclude Annex B `for (var items = array.filter(…) in obj)` and malformed for-of initializers,
	// where the loop reassigns the variable on every iteration.
	if stmt := declList.Parent; stmt != nil &&
		(stmt.Kind == ast.KindForInStatement || stmt.Kind == ast.KindForOfStatement) {
		return
	}
	name := varDecl.Name()
	if name == nil {
		return
	}

	switch name.Kind {
	case ast.KindArrayBindingPattern:
		bindingElem, ok := singleArrayBindingElement(name)
		if !ok || !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportWithFilterEdits(ctx, filterCall, messageIDDestructuringDeclaration, "find", nil, func() []rule.RuleFix {
			destructuringFixes, ok := buildVarDeclDestructuringFixes(ctx, varDeclNode, name, bindingElem, true)
			if !ok {
				return nil
			}
			fixes := make([]rule.RuleFix, 0, len(destructuringFixes)+1)
			fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "find"))
			fixes = append(fixes, destructuringFixes...)
			return fixes
		})

	case ast.KindIdentifier:
		// The annotation describes the whole array; `find()` returns one element or `undefined`.
		if utils.ESTreeType(varDeclNode) != nil || utils.IsInAmbientContext(varDeclNode) {
			return
		}
		if ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) {
			return
		}
		// Exclude `export const foo = array.filter(…)`.
		if stmt := declList.Parent; stmt != nil && stmt.Kind == ast.KindVariableStatement &&
			ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
			return
		}
		// Exclude Annex B `catch (items) { var items = ... }` where the initializer
		// writes to the catch binding rather than the hoisted outer `var`.
		if declList.Flags&ast.NodeFlagsBlockScoped == 0 && isVarShadowedByEnclosingCatch(varDeclNode, name.AsIdentifier().Text) {
			return
		}
		checkFilterResultVariable(ctx, varDeclNode, filterCall)
	}
}

func checkFilterResultVariable(ctx rule.RuleContext, varDecl *ast.Node, filterCall unicornutil.DotMethodCall) {
	if ctx.Refs == nil {
		return
	}
	sym := varDecl.Symbol()
	if sym == nil {
		return
	}
	// Redeclarations or merged symbols (same-file `var foo; var foo;` or cross-file
	// global script declarations) cannot be safely rewritten.
	if decls := sym.Declarations(); len(decls) != 1 || decls[0] != varDecl {
		return
	}
	if ctx.TypeChecker != nil {
		if merged := ctx.TypeChecker.GetMergedSymbol(sym); merged != nil && len(merged.Declarations()) != 1 {
			return
		}
	}
	refs := ctx.Refs.References(sym)
	if len(refs) == 0 {
		return
	}

	declContainer := variableScopeContainer(varDecl)
	if hasWithBetween(varDecl, declContainer) {
		return
	}
	if declContainer != nil && utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "eval") && hasDirectEval(declContainer) {
		return
	}
	isHoistedVar := varDecl.Parent != nil && varDecl.Parent.Flags&ast.NodeFlagsBlockScoped == 0
	for _, ref := range refs {
		if hasWithBetween(ref, declContainer) {
			return
		}
		if isHoistedVar && !varDeclDominatesRef(varDecl, ref) {
			return
		}
		if accessingZeroIndexParent(ctx.SourceFile, ref) == nil && destructuringFirstElementParent(ref) == nil {
			return
		}
	}

	// Delay receiver type classification until all variable references qualify.
	if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
		return
	}

	reportWithFilterEdits(ctx, filterCall, messageIDVariable, "find", nil, func() []rule.RuleFix {
		return buildVariableFixes(ctx, varDecl, filterCall, refs)
	})
}

// checkFilterDestructuringAssignment handles `[foo] = array.filter(…)`.
func checkFilterDestructuringAssignment(ctx rule.RuleContext, assignNode *ast.Node, filterCall unicornutil.DotMethodCall) {
	if ast.IsOptionalChain(filterCall.Call) {
		return
	}
	bin := assignNode.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindEqualsToken {
		return
	}
	if utils.ESTreeRuntimeExpression(bin.Right) != filterCall.Call {
		return
	}
	elem, ok := singleArrayLiteralTarget(bin.Left)
	if !ok || !isAssignmentValueDiscarded(assignNode) {
		return
	}
	if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
		return
	}
	canAutofix := func() bool {
		return !hasDestructuringMemberTargetOrderRisk(ctx, elem, filterCall)
	}
	reportWithFilterEdits(ctx, filterCall, messageIDDestructuringAssignment, "find", canAutofix, func() []rule.RuleFix {
		destructuringFixes, ok := buildAssignmentDestructuringFixes(ctx, assignNode, bin.Left, elem, true)
		if !ok {
			return nil
		}
		fixes := make([]rule.RuleFix, 0, len(destructuringFixes)+1)
		fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "find"))
		fixes = append(fixes, destructuringFixes...)
		return fixes
	})
}

func isRawNumericLiteral(sf *ast.SourceFile, node *ast.Node, wantRaw string) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindNumericLiteral {
		return false
	}
	if node.AsNumericLiteral().Text != wantRaw {
		return false
	}
	if node.End()-node.Pos() == len(wantRaw) {
		return sf.Text()[node.Pos():node.End()] == wantRaw
	}
	return utils.TrimmedNodeText(sf, node) == wantRaw
}

func isNegativeOneLiteral(sf *ast.SourceFile, node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindPrefixUnaryExpression {
		return false
	}
	prefix := node.AsPrefixUnaryExpression()
	return prefix.Operator == ast.KindMinusToken && isRawNumericLiteral(sf, prefix.Operand, "1")
}

func singleArrayBindingElement(pattern *ast.Node) (*ast.Node, bool) {
	if pattern == nil || pattern.Kind != ast.KindArrayBindingPattern {
		return nil, false
	}
	elements := pattern.Elements()
	if len(elements) != 1 {
		return nil, false
	}
	elem := elements[0]
	if elem == nil || elem.Kind != ast.KindBindingElement {
		return nil, false
	}
	be := elem.AsBindingElement()
	// In tsgo, an omitted hole (`const [,] = ...`) is a BindingElement with a nil Name.
	if be == nil || be.Name() == nil || be.DotDotDotToken != nil {
		return nil, false
	}
	return elem, true
}

func singleArrayLiteralTarget(left *ast.Node) (*ast.Node, bool) {
	if left == nil || left.Kind != ast.KindArrayLiteralExpression {
		return nil, false
	}
	elements := left.Elements()
	if len(elements) != 1 {
		return nil, false
	}
	elem := elements[0]
	if elem == nil || elem.Kind == ast.KindOmittedExpression || elem.Kind == ast.KindSpreadElement {
		return nil, false
	}
	return elem, true
}

func isAssignmentDefault(elem *ast.Node) bool {
	return elem != nil && elem.Kind == ast.KindBinaryExpression &&
		elem.AsBinaryExpression().OperatorToken != nil &&
		elem.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken
}

func isAssignmentValueDiscarded(node *ast.Node) bool {
	for current := node; current != nil; {
		parent := utils.ESTreeParent(current)
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindExpressionStatement:
			return true
		case ast.KindForStatement:
			forStmt := parent.AsForStatement()
			return utils.ESTreeRuntimeExpression(forStmt.Initializer) == current ||
				utils.ESTreeRuntimeExpression(forStmt.Incrementor) == current
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindCommaToken {
				return false
			}
			if utils.ESTreeRuntimeExpression(bin.Left) == current {
				return true
			}
			current = parent
		default:
			return false
		}
	}
	return false
}

func accessingZeroIndexParent(sf *ast.SourceFile, id *ast.Node) *ast.Node {
	parent := utils.ESTreeParent(id)
	if parent == nil || parent.Kind != ast.KindElementAccessExpression {
		return nil
	}
	access := parent.AsElementAccessExpression()
	// Removing `?.[0]` on a variable can destroy optional-chain short-circuiting
	// (for example on a conditionally assigned `var` followed by `.prop`).
	if access.QuestionDotToken != nil {
		return nil
	}
	if utils.ESTreeRuntimeExpression(access.Expression) != id {
		return nil
	}
	if !isRawNumericLiteral(sf, access.ArgumentExpression, "0") {
		return nil
	}
	if unicornutil.IsReferenceTarget(parent) || unicornutil.IsReferenceContext(parent) {
		return nil
	}
	return parent
}

func destructuringFirstElementParent(id *ast.Node) *ast.Node {
	parent := utils.ESTreeParent(id)
	if parent == nil {
		return nil
	}
	switch parent.Kind {
	case ast.KindVariableDeclaration:
		varDecl := parent.AsVariableDeclaration()
		if utils.ESTreeRuntimeExpression(varDecl.Initializer) != id {
			return nil
		}
		if _, ok := singleArrayBindingElement(varDecl.Name()); ok {
			return parent
		}
	case ast.KindBinaryExpression:
		bin := parent.AsBinaryExpression()
		if bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindEqualsToken {
			return nil
		}
		if utils.ESTreeRuntimeExpression(bin.Right) != id {
			return nil
		}
		if _, ok := singleArrayLiteralTarget(bin.Left); !ok {
			return nil
		}
		if isAssignmentValueDiscarded(parent) {
			return parent
		}
	}
	return nil
}

func isVarShadowedByEnclosingCatch(varDecl *ast.Node, name string) bool {
	for current := varDecl.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindCatchClause {
			catchDecl := current.AsCatchClause().VariableDeclaration
			if catchDecl != nil && catchDecl.Name() != nil &&
				catchDecl.Name().Kind == ast.KindIdentifier &&
				catchDecl.Name().AsIdentifier().Text == name {
				return true
			}
			continue
		}
		if ast.IsFunctionLike(current) || current.Kind == ast.KindClassStaticBlockDeclaration ||
			current.Kind == ast.KindModuleBlock || current.Kind == ast.KindSourceFile {
			return false
		}
	}
	return false
}

func variableScopeContainer(varDecl *ast.Node) *ast.Node {
	declList := varDecl.Parent
	isBlockScoped := declList != nil && declList.Flags&ast.NodeFlagsBlockScoped != 0
	for current := declList.Parent; current != nil; current = current.Parent {
		if isBlockScoped {
			switch current.Kind {
			case ast.KindBlock, ast.KindForStatement, ast.KindCaseBlock, ast.KindModuleBlock, ast.KindSourceFile:
				return current
			}
		} else {
			if ast.IsFunctionLike(current) || current.Kind == ast.KindClassStaticBlockDeclaration ||
				current.Kind == ast.KindModuleBlock || current.Kind == ast.KindSourceFile {
				return current
			}
		}
	}
	return nil
}

func hasWithBetween(node, stopAt *ast.Node) bool {
	prev := node
	for current := node.Parent; current != nil && current != stopAt; current = current.Parent {
		if current.Kind == ast.KindWithStatement && current.AsWithStatement().Statement == prev {
			return true
		}
		prev = current
	}
	return false
}

func hasDirectEval(node *ast.Node) bool {
	if node == nil {
		return false
	}
	return unicornutil.IsDirectEvalCall(node) || node.ForEachChild(hasDirectEval)
}

// varDeclDominatesRef reports whether a hoisted `var` declaration is guaranteed
// to have executed its initializer before ref (same or enclosing statement list
// / `for` header, and appearing earlier in source order).
func varDeclDominatesRef(varDecl, ref *ast.Node) bool {
	if ref.Pos() < varDecl.End() {
		return false
	}
	declList := varDecl.Parent
	if declList == nil || declList.Parent == nil {
		return false
	}
	var scopeNode *ast.Node
	switch declList.Parent.Kind {
	case ast.KindVariableStatement:
		parent := declList.Parent.Parent
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindBlock, ast.KindSourceFile, ast.KindModuleBlock, ast.KindCaseClause, ast.KindDefaultClause:
			scopeNode = parent
		default:
			return false
		}
	case ast.KindForStatement:
		if declList.Parent.AsForStatement().Initializer != declList {
			return false
		}
		scopeNode = declList.Parent
	default:
		return false
	}
	for current := ref.Parent; current != nil; current = current.Parent {
		if current == scopeNode {
			return true
		}
		// A hoisted function declaration can be invoked before `varDecl`'s
		// initializer executes even when its declaration text appears later.
		if current.Kind == ast.KindFunctionDeclaration {
			return false
		}
	}
	return false
}
