// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_array_find

import (
	_ "embed"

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
	arrayReceiverOptions = unicornutil.ArrayReceiverOptions{ReadJSDoc: true}
	filterMinArgs        = 1
	filterMaxArgs        = 2
	zeroArgs             = 0
	oneArg               = 1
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
		checkFromLast := parseCheckFromLast(options)

		// Listening on exit of PropertyAccessExpression rejects every non-`.filter`
		// access in one identifier check and visits every `.filter` token in strict
		// source order (matching ESLint's diagnostic ordering even in nested calls).
		return rule.RuleListeners{
			rule.ListenerOnExit(ast.KindPropertyAccessExpression): func(node *ast.Node) {
				checkFilterAccess(ctx, node, checkFromLast)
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
	filterCall, ok := unicornutil.MatchDotMethodCall(callNode, unicornutil.DotMethodCallOptions{
		Method:              "filter",
		MinimumArguments:    &filterMinArgs,
		MaximumArguments:    &filterMaxArgs,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	})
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
	if unicornutil.IsReferenceContext(accessNode) {
		ctx.ReportNode(filterCall.Property, ruleMessage(messageIDZeroIndex))
		return
	}
	reportWithFilterEdits(ctx, filterCall, messageIDZeroIndex, "find", func() []rule.RuleFix {
		if hasCommentAfterFilterCall(ctx, filterCall.Call, accessNode) {
			return nil
		}
		return []rule.RuleFix{
			rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "find"),
			removeMemberExpressionPropertyFix(ctx.SourceFile, accessNode),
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
		outer, ok := unicornutil.MatchDotMethodCall(outerCallNode, unicornutil.DotMethodCallOptions{
			Method:          "shift",
			ArgumentsLength: &zeroArgs,
		})
		if !ok || outer.Callee != memberNode || !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportTrailingCall(ctx, outerCallNode, outer, filterCall, messageIDShift, "find")

	case "pop":
		outer, ok := unicornutil.MatchDotMethodCall(outerCallNode, unicornutil.DotMethodCallOptions{
			Method:          "pop",
			ArgumentsLength: &zeroArgs,
		})
		if !ok || outer.Callee != memberNode || !isIndexedCollectionFilterReceiver(ctx, filterCall) {
			return
		}
		reportTrailingCall(ctx, outerCallNode, outer, filterCall, messageIDPop, "findLast")

	case "at":
		outer, ok := unicornutil.MatchDotMethodCall(outerCallNode, unicornutil.DotMethodCallOptions{
			Method:              "at",
			ArgumentsLength:     &oneArg,
			RejectSpreadElement: true,
		})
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
		sliceCall, ok := unicornutil.MatchDotMethodCall(outerCallNode, unicornutil.DotMethodCallOptions{
			Method:              "slice",
			ArgumentsLength:     &oneArg,
			RejectSpreadElement: true,
		})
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
		if unicornutil.IsReferenceContext(tailParent) {
			ctx.ReportNode(filterCall.Property, ruleMessage(messageIDSliceMinusOne))
			return
		}
		reportWithFilterEdits(ctx, filterCall, messageIDSliceMinusOne, "findLast", func() []rule.RuleFix {
			if hasCommentAfterFilterCall(ctx, filterCall.Call, tailParent) {
				return nil
			}
			fixes := make([]rule.RuleFix, 0, 4)
			fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "findLast"))
			fixes = append(fixes, unicornutil.RemoveMethodCallFixes(sliceCall)...)
			fixes = append(fixes, removeMemberExpressionPropertyFix(ctx.SourceFile, tailParent))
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
		tailCall, ok := unicornutil.MatchDotMethodCall(tailCallNode, unicornutil.DotMethodCallOptions{
			Methods:         []string{"pop", "shift"},
			ArgumentsLength: &zeroArgs,
		})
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
		if bindingElem.AsBindingElement().Initializer != nil || utils.ESTreeType(varDeclNode) != nil {
			ctx.ReportNode(filterCall.Property, ruleMessage(messageIDDestructuringDeclaration))
			return
		}
		reportWithFilterEdits(ctx, filterCall, messageIDDestructuringDeclaration, "find", func() []rule.RuleFix {
			destructuringFixes, ok := buildVarDeclDestructuringFixes(ctx, varDeclNode, name, bindingElem)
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
	// Redeclarations or merged symbols (e.g. `var foo = ...; var foo = ...;`) cannot be safely rewritten.
	if decls := sym.Declarations(); len(decls) != 1 || decls[0] != varDecl {
		return
	}
	refs := ctx.Refs.References(sym)
	if len(refs) == 0 {
		return
	}

	var zeroIndexNodes []*ast.Node
	var destructuringNodes []*ast.Node
	for _, ref := range refs {
		if access := accessingZeroIndexParent(ctx.SourceFile, ref); access != nil {
			zeroIndexNodes = append(zeroIndexNodes, access)
		} else if destructuring := destructuringFirstElementParent(ref); destructuring != nil {
			destructuringNodes = append(destructuringNodes, destructuring)
		} else {
			return
		}
	}

	// Delay receiver type classification until all variable references qualify.
	if !isIndexedCollectionFilterReceiver(ctx, filterCall) {
		return
	}

	// If any destructuring usage has a default value or type annotation, report without edit.
	for _, destructuring := range destructuringNodes {
		if destructuringHasDefaultOrTypeAnnotation(destructuring) {
			ctx.ReportNode(filterCall.Property, ruleMessage(messageIDVariable))
			return
		}
	}

	reportWithFilterEdits(ctx, filterCall, messageIDVariable, "find", func() []rule.RuleFix {
		return buildVariableFixes(ctx, varDecl, filterCall, refs, zeroIndexNodes, destructuringNodes)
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
	if isAssignmentDefault(elem) {
		ctx.ReportNode(filterCall.Property, ruleMessage(messageIDDestructuringAssignment))
		return
	}
	reportWithFilterEdits(ctx, filterCall, messageIDDestructuringAssignment, "find", func() []rule.RuleFix {
		destructuringFixes, ok := buildAssignmentDestructuringFixes(ctx, assignNode, bin.Left, elem)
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

func destructuringHasDefaultOrTypeAnnotation(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindVariableDeclaration:
		if utils.ESTreeType(node) != nil {
			return true
		}
		elem, ok := singleArrayBindingElement(node.AsVariableDeclaration().Name())
		return ok && elem.AsBindingElement().Initializer != nil
	case ast.KindBinaryExpression:
		elem, ok := singleArrayLiteralTarget(node.AsBinaryExpression().Left)
		return ok && isAssignmentDefault(elem)
	}
	return false
}
