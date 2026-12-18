// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package prefer_spread

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

const (
	messageIDArrayFrom        = "array-from"
	messageIDArrayConcat      = "array-concat"
	messageIDArraySlice       = "array-slice"
	messageIDArrayToSpliced   = "array-to-spliced"
	messageIDForOf            = "for-of"
	suggestionIDSpread        = "spread"
	suggestionIDSpreadable    = "argument-is-spreadable"
	suggestionIDNotSpreadable = "argument-is-not-spreadable"
	suggestionIDTestArgument  = "test-argument"
	suggestionIDSpreadAll     = "spread-all-arguments"
)

var (
	msgArrayFrom = rule.RuleMessage{
		Id:          messageIDArrayFrom,
		Description: "Prefer the spread operator over `Array.from(…)`.",
	}
	msgArrayConcat = rule.RuleMessage{
		Id:          messageIDArrayConcat,
		Description: "Prefer the spread operator over `Array#concat(…)`.",
	}
	msgArraySlice = rule.RuleMessage{
		Id:          messageIDArraySlice,
		Description: "Prefer the spread operator over `Array#slice()`.",
	}
	msgArrayToSpliced = rule.RuleMessage{
		Id:          messageIDArrayToSpliced,
		Description: "Prefer the spread operator over `Array#toSpliced()`.",
	}
	msgForOf = rule.RuleMessage{
		Id:          messageIDForOf,
		Description: "Prefer the spread operator over this `for…of` loop.",
	}
	msgSuggestionSpread = rule.RuleMessage{
		Id:          suggestionIDSpread,
		Description: "Use the spread operator.",
	}
	msgSuggestionSpreadable = rule.RuleMessage{
		Id:          suggestionIDSpreadable,
		Description: "First argument is an `array`.",
	}
	msgSuggestionNotSpreadable = rule.RuleMessage{
		Id:          suggestionIDNotSpreadable,
		Description: "First argument is not an `array`.",
	}
	msgSuggestionTestArgument = rule.RuleMessage{
		Id:          suggestionIDTestArgument,
		Description: "Test first argument with `Array.isArray(…)`.",
	}
	msgSuggestionSpreadAll = rule.RuleMessage{
		Id:          suggestionIDSpreadAll,
		Description: "Spread all unknown arguments.",
	}

	ignoredSliceCallees = [...]string{
		"arrayBuffer",
		"blob",
		"buffer",
		"file",
		"this",
	}
)

var PreferSpreadRule = rule.Rule{
	Name:   "unicorn/prefer-spread",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		hasCallCandidates := utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "from", "concat", "slice", "toSpliced")
		hasForOfCandidates := utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "push", "entries")
		if !hasCallCandidates && !hasForOfCandidates {
			return nil
		}

		state := &ruleState{ctx: ctx}
		listeners := make(rule.RuleListeners, 2)
		if hasCallCandidates {
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				state.checkCallExpression(node)
			}
		}
		if hasForOfCandidates {
			listeners[ast.KindForOfStatement] = func(node *ast.Node) {
				state.checkForOfStatement(node)
			}
		}
		return listeners
	},
}

type ruleState struct {
	ctx              rule.RuleContext
	isArrayCheckInit bool
	mayHaveIsArray   bool
}

func (s *ruleState) fileMayHaveIsArray() bool {
	if !s.isArrayCheckInit {
		s.isArrayCheckInit = true
		s.mayHaveIsArray = utils.SourceFileMayHaveIdentifier(s.ctx.SourceFile, "isArray")
	}
	return s.mayHaveIsArray
}

func (s *ruleState) checkCallExpression(node *ast.Node) {
	ctx := s.ctx
	if ast.IsOptionalChainRoot(node) {
		return
	}
	call := node.AsCallExpression()
	rawCallee := call.Expression
	callee := utils.ESTreeCallCallee(rawCallee)
	if callee == nil || !ast.IsPropertyAccessExpression(callee) || ast.IsOptionalChainRoot(callee) {
		return
	}
	propAccess := callee.AsPropertyAccessExpression()
	prop := propAccess.Name()
	if prop == nil || !ast.IsIdentifier(prop) {
		return
	}

	methodCall := unicornutil.DotMethodCall{
		Call:      node,
		RawCallee: rawCallee,
		Callee:    callee,
		Object:    propAccess.Expression,
		Property:  prop,
	}

	switch prop.Text() {
	case "from":
		checkArrayFrom(ctx, methodCall)
	case "concat":
		s.checkArrayConcat(methodCall)
	case "slice":
		s.checkArraySliceOrToSpliced(methodCall, true)
	case "toSpliced":
		s.checkArraySliceOrToSpliced(methodCall, false)
	}
}

func checkArrayFrom(ctx rule.RuleContext, call unicornutil.DotMethodCall) {
	args := call.Call.Arguments()
	if len(args) != 1 || args[0].Kind == ast.KindSpreadElement {
		return
	}
	obj := utils.ESTreeRuntimeExpression(call.Object)
	if obj == nil || !ast.IsIdentifier(obj) || obj.Text() != "Array" || !unicornutil.IsGlobalReference(ctx, obj) {
		return
	}

	firstArg := args[0]
	if shouldSkipArrayFromSource(ctx, firstArg) ||
		isArrayRange(ctx, firstArg) ||
		isPreferIteratorConcatArrayLiteral(firstArg) {
		return
	}

	reportSpreadEdit(ctx, call.Call, msgArrayFrom, !ast.IsSourceFileJS(ctx.SourceFile), func() ([]rule.RuleFix, []rule.RuleSuggestion) {
		return buildArrayFromEdit(ctx, call.Call, firstArg)
	})
}

func (s *ruleState) checkArrayConcat(call unicornutil.DotMethodCall) {
	ctx := s.ctx
	if unicornutil.IsArrayConcatInLoopCall(ctx, call.Call) {
		return
	}

	receiverState := s.getReceiverArrayState(call.Object)
	if receiverState == arrayStateNotArray {
		return
	}

	args := call.Call.Arguments()
	if receiverState != arrayStateArray && len(args) > 0 && allStaticStrings(ctx, args) {
		return
	}

	reportSpreadEdit(ctx, call.Property, msgArrayConcat, true, func() ([]rule.RuleFix, []rule.RuleSuggestion) {
		return buildConcatEdit(ctx, call)
	})
}

func (s *ruleState) checkArraySliceOrToSpliced(call unicornutil.DotMethodCall, isSlice bool) {
	ctx := s.ctx
	args := call.Call.Arguments()
	if len(args) > 1 {
		return
	}
	if len(args) == 1 {
		if !isSlice || args[0].Kind == ast.KindSpreadElement || !isNumericLiteralZero(args[0]) {
			return
		}
	}

	innerObject := utils.ESTreeRuntimeExpression(call.Object)
	if innerObject == nil ||
		innerObject.Kind == ast.KindArrayLiteralExpression ||
		unicornutil.HasUnparenthesizedOptionalChainElement(call.Object) ||
		isIgnoredSliceCallee(call.Object) ||
		s.getReceiverArrayState(call.Object) == arrayStateNotArray {
		return
	}

	msg := msgArrayToSpliced
	if isSlice {
		msg = msgArraySlice
	}
	reportSpreadEdit(ctx, call.Property, msg, !ast.IsSourceFileJS(ctx.SourceFile), func() ([]rule.RuleFix, []rule.RuleSuggestion) {
		return buildMethodCallSpreadEdit(ctx, call)
	})
}

func (s *ruleState) checkForOfStatement(node *ast.Node) {
	ctx := s.ctx
	forOf := node.AsForInOrOfStatement()
	if forOf == nil || forOf.AwaitModifier != nil {
		return
	}

	declaration := previousSiblingStatement(node)
	declKind, declarator := getEmptyArrayDeclarator(declaration)
	if declarator == nil {
		return
	}

	arrayName := declarator.Name().Text()
	iterableNode := s.getForOfIterableNode(forOf, arrayName)
	if iterableNode == nil || hasIdentifierName(iterableNode, arrayName) {
		return
	}

	reportSpreadEdit(ctx, node, msgForOf, true, func() ([]rule.RuleFix, []rule.RuleSuggestion) {
		return buildForOfEdit(ctx, declaration, declKind, declarator, node, iterableNode)
	})
}

// reportSpreadEdit reports a diagnostic while deferring edit construction until
// demanded by the caller. When maySuggest is false (such as JS-only autofix
// sites), only the autofix callback is registered so suggestion-only consumers
// skip edit construction entirely.
func reportSpreadEdit(
	ctx rule.RuleContext,
	reportNode *ast.Node,
	msg rule.RuleMessage,
	maySuggest bool,
	build func() ([]rule.RuleFix, []rule.RuleSuggestion),
) {
	if !maySuggest {
		ctx.ReportNodeWithDeferredFixes(reportNode, msg, func() []rule.RuleFix {
			fixes, _ := build()
			return fixes
		})
		return
	}
	var (
		computed    bool
		fixes       []rule.RuleFix
		suggestions []rule.RuleSuggestion
	)
	compute := func() {
		if !computed {
			computed = true
			fixes, suggestions = build()
		}
	}
	ctx.ReportNodeWithDeferredFixesAndSuggestions(
		reportNode,
		msg,
		func() []rule.RuleFix {
			compute()
			return fixes
		},
		func() []rule.RuleSuggestion {
			compute()
			return suggestions
		},
	)
}

func isIgnoredSliceCallee(node *ast.Node) bool {
	for _, name := range ignoredSliceCallees {
		if unicornutil.NodeMatchesPath(node, name) {
			return true
		}
	}
	return false
}

func isNumericLiteralZero(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindNumericLiteral {
		return false
	}
	value, ok := ecmascript.StringToNumber(utils.NormalizeNumericLiteral(node.Text()))
	return ok && value == 0
}

func allStaticStrings(ctx rule.RuleContext, args []*ast.Node) bool {
	var eval *staticeval.StaticStringEvaluator
	for _, arg := range args {
		if arg.Kind == ast.KindSpreadElement {
			return false
		}
		unwrapped := utils.SkipAssertionsAndParens(arg)
		if unwrapped == nil {
			return false
		}
		switch unwrapped.Kind {
		case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
			continue
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
			ast.KindNumericLiteral, ast.KindBigIntLiteral,
			ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword,
			ast.KindRegularExpressionLiteral,
			ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindClassExpression:
			return false
		}
		if eval == nil {
			eval = rulectx.For(ctx)
		}
		val, ok := eval.EvalValueIfNoSideEffects(arg)
		if !ok {
			return false
		}
		if _, isString := val.(string); !isString {
			return false
		}
	}
	return true
}

func isPreferIteratorConcatArrayLiteral(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	elements := node.AsArrayLiteralExpression().Elements.Nodes
	if len(elements) < 2 {
		return false
	}
	zero := 0
	for _, elem := range elements {
		if elem.Kind != ast.KindSpreadElement {
			return false
		}
		arg := utils.ESTreeRuntimeExpression(elem.Expression())
		if arg != nil && !ast.IsOptionalChain(arg) {
			if _, isToArray := unicornutil.MatchDotMethodCall(arg, unicornutil.DotMethodCallOptions{
				Method:          "toArray",
				ArgumentsLength: &zero,
			}); isToArray {
				return false
			}
		}
	}
	return true
}

func previousSiblingStatement(statement *ast.Node) *ast.Node {
	if statement == nil || statement.Parent == nil || !statement.Parent.CanHaveStatements() {
		return nil
	}
	statements := statement.Parent.Statements()
	index, found := slices.BinarySearchFunc(statements, statement, func(left, right *ast.Node) int {
		return cmp.Compare(left.Pos(), right.Pos())
	})
	if !found || index == 0 {
		return nil
	}
	return statements[index-1]
}

func getEmptyArrayDeclarator(statement *ast.Node) (string, *ast.Node) {
	if statement == nil || statement.Kind != ast.KindVariableStatement ||
		ast.HasSyntacticModifier(statement, ast.ModifierFlagsExport|ast.ModifierFlagsAmbient) {
		return "", nil
	}
	declList := statement.AsVariableStatement().DeclarationList
	kind := utils.GetVarDeclListKind(declList)
	if kind != "const" && kind != "let" {
		return "", nil
	}
	decls := declList.AsVariableDeclarationList().Declarations.Nodes
	if len(decls) != 1 {
		return "", nil
	}
	declNode := decls[0]
	decl := declNode.AsVariableDeclaration()
	if decl == nil || decl.Name() == nil || !ast.IsIdentifier(decl.Name()) || decl.Initializer == nil {
		return "", nil
	}
	init := utils.ESTreeRuntimeExpression(decl.Initializer)
	if init == nil || !ast.IsEmptyArrayLiteral(init) {
		return "", nil
	}
	return kind, declNode
}

type forOfBinding struct {
	index   *ast.Node
	element *ast.Node
}

func getForOfBinding(forOf *ast.ForInOrOfStatement) (forOfBinding, bool) {
	if forOf.Initializer == nil || forOf.Initializer.Kind != ast.KindVariableDeclarationList {
		return forOfBinding{}, false
	}
	kind := utils.GetVarDeclListKind(forOf.Initializer)
	if kind != "const" && kind != "let" {
		return forOfBinding{}, false
	}
	decls := forOf.Initializer.AsVariableDeclarationList().Declarations.Nodes
	if len(decls) != 1 || decls[0].Initializer() != nil {
		return forOfBinding{}, false
	}
	pattern := decls[0].Name()
	if pattern == nil {
		return forOfBinding{}, false
	}
	if ast.IsIdentifier(pattern) {
		return forOfBinding{element: pattern}, true
	}
	if pattern.Kind != ast.KindArrayBindingPattern {
		return forOfBinding{}, false
	}
	elements := pattern.AsBindingPattern().Elements.Nodes
	if len(elements) != 2 {
		return forOfBinding{}, false
	}
	var names [2]*ast.Node
	for i, elem := range elements {
		if elem.Kind != ast.KindBindingElement {
			return forOfBinding{}, false
		}
		be := elem.AsBindingElement()
		if be.DotDotDotToken != nil || be.Initializer != nil || be.Name() == nil || !ast.IsIdentifier(be.Name()) {
			return forOfBinding{}, false
		}
		names[i] = be.Name()
	}
	return forOfBinding{index: names[0], element: names[1]}, true
}

func getOnlyExpression(stmt *ast.Node) *ast.Node {
	if stmt == nil {
		return nil
	}
	if stmt.Kind == ast.KindBlock {
		stmts := stmt.AsBlock().Statements.Nodes
		if len(stmts) != 1 {
			return nil
		}
		stmt = stmts[0]
	}
	if stmt.Kind != ast.KindExpressionStatement {
		return nil
	}
	return utils.ESTreeRuntimeExpression(stmt.Expression())
}

func (s *ruleState) getForOfIterableNode(forOf *ast.ForInOrOfStatement, arrayName string) *ast.Node {
	expr := getOnlyExpression(forOf.Statement)
	if expr == nil {
		return nil
	}
	binding, ok := getForOfBinding(forOf)
	if !ok || binding.element.Text() == arrayName || (binding.index != nil && binding.index.Text() == arrayName) {
		return nil
	}

	if binding.index == nil {
		if ast.IsOptionalChain(expr) {
			return nil
		}
		one := 1
		pushCall, ok := unicornutil.MatchDotMethodCall(expr, unicornutil.DotMethodCallOptions{
			Method:              "push",
			ArgumentsLength:     &one,
			RejectSpreadElement: true,
		})
		if !ok {
			return nil
		}
		pushObj := utils.ESTreeRuntimeExpression(pushCall.Object)
		pushArg := utils.ESTreeRuntimeExpression(pushCall.Call.Arguments()[0])
		if pushObj != nil && ast.IsIdentifier(pushObj) && pushObj.Text() == arrayName &&
			pushArg != nil && ast.IsIdentifier(pushArg) && pushArg.Text() == binding.element.Text() {
			return forOf.Expression
		}
		return nil
	}

	rightExpr := utils.ESTreeRuntimeExpression(forOf.Expression)
	if rightExpr == nil || ast.IsOptionalChain(rightExpr) {
		return nil
	}
	zero := 0
	entriesCall, ok := unicornutil.MatchDotMethodCall(rightExpr, unicornutil.DotMethodCallOptions{
		Method:          "entries",
		ArgumentsLength: &zero,
	})
	if !ok || s.getReceiverArrayState(entriesCall.Object) != arrayStateArray {
		return nil
	}
	if expr.Kind != ast.KindBinaryExpression {
		return nil
	}
	bin := expr.AsBinaryExpression()
	if bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindEqualsToken {
		return nil
	}
	left := utils.ESTreeRuntimeExpression(bin.Left)
	if left == nil || left.Kind != ast.KindElementAccessExpression || ast.IsOptionalChain(left) {
		return nil
	}
	ea := left.AsElementAccessExpression()
	leftObj := utils.ESTreeRuntimeExpression(ea.Expression)
	leftProp := utils.ESTreeRuntimeExpression(ea.ArgumentExpression)
	right := utils.ESTreeRuntimeExpression(bin.Right)
	if leftObj != nil && ast.IsIdentifier(leftObj) && leftObj.Text() == arrayName &&
		leftProp != nil && ast.IsIdentifier(leftProp) && leftProp.Text() == binding.index.Text() &&
		right != nil && ast.IsIdentifier(right) && right.Text() == binding.element.Text() {
		return entriesCall.Object
	}
	return nil
}

func hasIdentifierName(root *ast.Node, name string) bool {
	found := false
	utils.VisitDescendants(root, func(node *ast.Node) bool {
		if found || utils.IsJSDocSyntaxNode(node) {
			return false
		}
		if node.Kind == ast.KindIdentifier && node.Text() == name {
			found = true
			return false
		}
		return true
	})
	return found
}
