// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package prefer_includes

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

var (
	maxIndexArgs         = 2
	indexCallOptions     = unicornutil.DotMethodCallOptions{Methods: []string{"indexOf", "lastIndexOf"}, MaximumArguments: &maxIndexArgs}
	arrayRegExpOptions   = unicornutil.ArrayReceiverOptions{CheckArrayProducers: true, ReadJSDoc: true}
	regexpTypeClassifier = unicornutil.TypeClassifierOptions{
		TargetTypeNames:         utils.NewSetFromItems("RegExp"),
		HeritageSymbolFlags:     ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
		TreatMixedUnionAsTarget: true,
	}
	boxedStringClassifier = unicornutil.TypeClassifierOptions{
		TargetTypeNames:         utils.NewSetFromItems("String"),
		HeritageSymbolFlags:     ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
		TreatMixedUnionAsTarget: true,
	}
	indexOfMessage = rule.RuleMessage{
		Id:          "prefer-includes",
		Description: "Use `.includes()`, rather than `.indexOf()`, when checking for existence.",
		Data:        map[string]string{"method": "indexOf"},
	}
	lastIndexOfMessage = rule.RuleMessage{
		Id:          "prefer-includes",
		Description: "Use `.includes()`, rather than `.lastIndexOf()`, when checking for existence.",
		Data:        map[string]string{"method": "lastIndexOf"},
	}
)

// PreferIncludesRule reports `.indexOf()`, `.lastIndexOf()`, and `Array#some()`
// existence checks that can be replaced with `.includes()`.
var PreferIncludesRule = rule.Rule{
	Name:   "unicorn/prefer-includes",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		hasIndexOf := utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "indexOf", "lastIndexOf")
		hasSome := utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "some")
		if !hasIndexOf && !hasSome {
			return rule.RuleListeners{}
		}
		listeners := make(rule.RuleListeners, 2)
		if hasIndexOf {
			listeners[ast.KindBinaryExpression] = func(node *ast.Node) {
				checkIndexComparison(ctx, node)
			}
		}
		if hasSome {
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				checkSomeCall(ctx, node)
			}
		}
		return listeners
	},
}

func checkIndexComparison(ctx rule.RuleContext, node *ast.Node) {
	binary := node.AsBinaryExpression()
	if binary == nil || binary.OperatorToken == nil {
		return
	}

	isNegative := false
	switch binary.OperatorToken.Kind {
	case ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken, ast.KindGreaterThanToken:
		if !isNegativeOne(binary.Right) {
			return
		}
	case ast.KindEqualsEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindLessThanEqualsToken:
		if !isNegativeOne(binary.Right) {
			return
		}
		isNegative = true
	case ast.KindGreaterThanEqualsToken:
		if !isLiteralZero(binary.Right) {
			return
		}
	case ast.KindLessThanToken:
		if !isLiteralZero(binary.Right) {
			return
		}
		isNegative = true
	default:
		return
	}

	left := utils.ESTreeRuntimeExpression(binary.Left)
	// Any unparenthesized optional chain on the left-hand call can evaluate to
	// undefined, whose comparison to -1/0 differs from the optional `.includes()`.
	if left == nil || ast.IsOptionalChain(left) {
		return
	}

	call, ok := unicornutil.MatchDotMethodCall(left, indexCallOptions)
	if !ok || ast.NodeIsMissing(call.Object) {
		return
	}

	target := utils.ESTreeRuntimeExpression(call.Object)
	if isIgnoredIndexTarget(target) {
		return
	}

	method := call.Property.Text()
	args := left.Arguments()
	for _, arg := range args {
		if ast.NodeIsMissing(arg) || ast.NodeIsMissing(ast.SkipParentheses(arg)) {
			return
		}
	}

	// `lastIndexOf(value, fromIndex)` searches backward from `fromIndex`, while
	// `.includes(value, fromIndex)` searches forward; a spread can hide `fromIndex`.
	if method == "lastIndexOf" && (len(args) > 1 || slices.ContainsFunc(args, ast.IsSpreadElement)) {
		return
	}

	if len(args) > 0 {
		// Check args[0], and also args[1] when args[0] is a spread that may be empty.
		checkArgs := args[:1]
		if len(args) == 2 && args[0].Kind == ast.KindSpreadElement {
			checkArgs = args
		}
		checkedReceiver := false
		receiverIsNonString := false
		for _, arg := range checkArgs {
			// String#indexOf() coerces a RegExp to a string, while String#includes() throws.
			if isRegExpValue(ctx, arg) {
				if !checkedReceiver {
					checkedReceiver = true
					receiverIsNonString = unicornutil.IsArrayWithOptions(ctx, call.Object, arrayRegExpOptions) ||
						isKnownNonStringReceiver(ctx, call.Object)
				}
				if !receiverIsNonString {
					return
				}
			}
			// indexOf()/lastIndexOf() use strict equality and never find NaN, whereas
			// includes() uses SameValueZero.
			if isNaNValue(ctx, arg) {
				return
			}
		}
	}

	// indexOf()/lastIndexOf() skip sparse array holes while includes() visits them as undefined.
	if (len(args) == 0 || !isDefinitelyDefinedLiteral(args[0])) &&
		isKnownSparseArray(ctx, call.Object) &&
		(len(args) == 0 || mayBeUndefined(ctx, args[0])) {
		return
	}

	msg := indexOfMessage
	if method == "lastIndexOf" {
		msg = lastIndexOfMessage
	}
	ctx.ReportNodeWithDeferredFixes(call.Property, msg, func() []rule.RuleFix {
		return buildIndexComparisonFixes(ctx, node, call.Object, args, isNegative)
	})
}

func buildIndexComparisonFixes(
	ctx rule.RuleContext,
	node *ast.Node,
	rawObject *ast.Node,
	args []*ast.Node,
	isNegative bool,
) []rule.RuleFix {
	// Strip default `fromIndex` of 0, unless args[0] is a spread (which could be empty).
	if len(args) == 2 && args[0].Kind != ast.KindSpreadElement && isLiteralZero(args[1]) {
		args = args[:1]
	}

	sf := ctx.SourceFile
	sourceText := sf.Text()
	nodeRange := utils.TrimNodeTextRange(sf, node)
	targetRange := utils.TrimNodeTextRange(sf, rawObject)
	if !isValidTextRange(nodeRange, len(sourceText)) || !isValidTextRange(targetRange, len(sourceText)) {
		return nil
	}

	var argRanges [2]core.TextRange
	for i, arg := range args {
		argRanges[i] = utils.TrimNodeTextRange(sf, arg)
		if !isValidTextRange(argRanges[i], len(sourceText)) {
			return nil
		}
	}

	allComments := ctx.Comments.All()
	if wouldRemoveComments(allComments, nodeRange, targetRange, argRanges[:len(args)]) {
		return nil
	}

	targetSource := sourceText[targetRange.Pos():targetRange.End()]
	replacementPos := node
	if isNegative {
		replacementPos = rawObject
	}
	if !ast.IsParenthesizedExpression(rawObject) &&
		unicornutil.ShouldAddParenthesesToMemberExpressionObjectAt(sf, rawObject, replacementPos) {
		targetSource = "(" + targetSource + ")"
	}

	var formattedArgs [2]string
	extraLen := len(targetSource) + len(".includes()") + 4
	for i, arg := range args {
		formatted, ok := formatCallArgument(sf, allComments, arg, argRanges[i])
		if !ok {
			return nil
		}
		formattedArgs[i] = formatted
		extraLen += len(formatted)
	}

	var sb strings.Builder
	sb.Grow(extraLen)
	if isNegative {
		sb.WriteByte('!')
	}
	sb.WriteString(targetSource)
	sb.WriteString(".includes(")
	for i := range args {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(formattedArgs[i])
	}
	sb.WriteByte(')')
	replacement := sb.String()

	if isNegative && shouldAddParenthesesToUnaryExpressionReplacement(node) {
		replacement = "(" + replacement + ")"
		if unicornutil.NeedsSemicolonBefore(sf, node, replacement) {
			replacement = ";" + replacement
		}
	}

	fixes := []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, replacement)}
	return append(fixes, unicornutil.SpaceAroundKeywordFixes(sf, node)...)
}

func isValidTextRange(r core.TextRange, textLen int) bool {
	return r.Pos() >= 0 && r.End() >= r.Pos() && r.End() <= textLen
}

func wouldRemoveComments(
	allComments []*ast.CommentRange,
	replacedRange core.TextRange,
	targetRange core.TextRange,
	argRanges []core.TextRange,
) bool {
	for _, comment := range utils.CommentsInSpan(allComments, replacedRange.Pos(), replacedRange.End()) {
		if containsComment(targetRange, comment) {
			continue
		}
		preserved := false
		for _, argRange := range argRanges {
			if containsComment(argRange, comment) {
				preserved = true
				break
			}
		}
		if !preserved {
			return true
		}
	}
	return false
}

func containsComment(outer core.TextRange, comment *ast.CommentRange) bool {
	return comment.Pos() >= outer.Pos() && comment.End() <= outer.End()
}

// formatCallArgument mirrors Unicorn's getCallArgumentText: redundant
// parentheses around an argument are dropped unless they contain comments, and
// sequence expressions stay grouped as a single argument.
func formatCallArgument(
	sf *ast.SourceFile,
	allComments []*ast.CommentRange,
	arg *ast.Node,
	outerRange core.TextRange,
) (string, bool) {
	sourceText := sf.Text()
	inner := ast.SkipParentheses(arg)
	if inner != arg {
		innerRange := utils.TrimNodeTextRange(sf, inner)
		if !isValidTextRange(innerRange, len(sourceText)) {
			return "", false
		}
		if utils.HasCommentInSpan(allComments, outerRange.Pos(), innerRange.Pos()) ||
			utils.HasCommentInSpan(allComments, innerRange.End(), outerRange.End()) {
			return sourceText[outerRange.Pos():outerRange.End()], true
		}
		text := sourceText[innerRange.Pos():innerRange.End()]
		if utils.IsCommaOperator(inner) {
			return "(" + text + ")", true
		}
		return text, true
	}
	text := sourceText[outerRange.Pos():outerRange.End()]
	if utils.IsCommaOperator(inner) {
		return "(" + text + ")", true
	}
	return text, true
}

func shouldAddParenthesesToUnaryExpressionReplacement(node *ast.Node) bool {
	outer := utils.OutermostTransparentExpression(node)
	parent := outer.Parent
	if parent == nil {
		return false
	}

	isExponentiationLeft := false
	if parent.Kind == ast.KindBinaryExpression {
		if bin := parent.AsBinaryExpression(); bin != nil && bin.OperatorToken != nil {
			isExponentiationLeft = bin.OperatorToken.Kind == ast.KindAsteriskAsteriskToken && bin.Left == outer
		}
	}

	for current := node; current != outer; current = current.Parent {
		if current.Parent.Kind == ast.KindParenthesizedExpression {
			// TypeScript drops parentheses around erased assertions before `**`, so
			// those do not protect a generated unary operand.
			if !isExponentiationLeft || !isErasedTypeAssertion(ast.SkipParentheses(current)) {
				return false
			}
		}
	}

	return isExponentiationLeft ||
		(ast.IsAccessExpression(parent) && parent.Expression() == outer) ||
		((parent.Kind == ast.KindCallExpression || parent.Kind == ast.KindNewExpression) && parent.Expression() == outer) ||
		(parent.Kind == ast.KindTaggedTemplateExpression && parent.AsTaggedTemplateExpression().Tag == outer) ||
		(parent.Kind == ast.KindExpressionWithTypeArguments && parent.Expression() == outer && utils.IsClassExtendsHeritageClause(parent))
}

func isErasedTypeAssertion(node *ast.Node) bool {
	if node == nil || utils.IsJSDocTypeCastWrapper(node) {
		return false
	}
	switch node.Kind {
	case ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression:
		return true
	default:
		return false
	}
}

func isIgnoredIndexTarget(node *ast.Node) bool {
	if node == nil || !ast.IsIdentifier(node) {
		return false
	}
	switch node.Text() {
	case "_", "lodash", "underscore":
		return true
	default:
		return false
	}
}

func isNegativeOne(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindPrefixUnaryExpression {
		return false
	}
	unary := node.AsPrefixUnaryExpression()
	if unary.Operator != ast.KindMinusToken || unary.Operand == nil {
		return false
	}
	operand := utils.ESTreeRuntimeExpression(unary.Operand)
	return operand != nil && operand.Kind == ast.KindNumericLiteral && operand.AsNumericLiteral().Text == "1"
}

func isLiteralZero(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	return node != nil && node.Kind == ast.KindNumericLiteral && node.AsNumericLiteral().Text == "0"
}

func isDefinitelyDefinedLiteral(node *ast.Node) bool {
	unwrapped := utils.SkipAssertionsAndParens(node)
	if unwrapped == nil {
		return false
	}
	return utils.IsESTreeLiteralKind(unwrapped.Kind) ||
		unwrapped.Kind == ast.KindNoSubstitutionTemplateLiteral ||
		unwrapped.Kind == ast.KindTemplateExpression
}

func isNaNValue(ctx rule.RuleContext, node *ast.Node) bool {
	if isDefinitelyDefinedLiteral(node) {
		return false
	}
	value, ok := rulectx.For(ctx).EvalValue(node)
	if !ok {
		return false
	}
	number, ok := value.(jsnum.Number)
	return ok && number.IsNaN()
}

func isKnownNonStringReceiver(ctx rule.RuleContext, node *ast.Node) bool {
	if ast.IsInJSFile(node) {
		// In JS files avoid allowJs TypeChecker inference over-classifying
		// reassigned rest params or untyped constructors, while keeping JSDoc annotations.
		jsCtx := ctx
		jsCtx.TypeChecker = nil
		return unicornutil.IsKnownNonStringWithAnnotations(jsCtx, node)
	}
	if ctx.TypeChecker != nil {
		// Boxed `String` / `new String(...)` / subclasses also reject RegExp in `.includes()`.
		if t := ctx.TypeChecker.GetTypeAtLocation(node); t != nil &&
			unicornutil.ClassifyType(ctx, t, boxedStringClassifier) == unicornutil.TypeTarget {
			return false
		}
	}
	return unicornutil.IsKnownNonString(ctx, node)
}

const maxRegExpWalkSteps = 4096

type regExpWalkState struct {
	visiting  map[*ast.Symbol]bool
	memo      map[*ast.Symbol]unicornutil.TypeClass
	steps     int
	hitCycle  bool
	exhausted bool
}

// isRegExpValue reports whether node is known to evaluate to a RegExp, or
// whether the walk exhausted its step limit before ruling one out (fail-closed
// for string or unknown receivers).
func isRegExpValue(ctx rule.RuleContext, node *ast.Node) bool {
	var state regExpWalkState
	return classifyRegExpValue(ctx, node, &state) == unicornutil.TypeTarget || state.exhausted
}

func combineRegExpBranch(left, right unicornutil.TypeClass) unicornutil.TypeClass {
	if left == unicornutil.TypeTarget || right == unicornutil.TypeTarget {
		return unicornutil.TypeTarget
	}
	if left == unicornutil.TypeNonTarget && right == unicornutil.TypeNonTarget {
		return unicornutil.TypeNonTarget
	}
	return unicornutil.TypeUnknown
}

func classifyRegExpValue(ctx rule.RuleContext, node *ast.Node, state *regExpWalkState) unicornutil.TypeClass {
	if state.steps >= maxRegExpWalkSteps {
		state.exhausted = true
		return unicornutil.TypeUnknown
	}
	state.steps++

	// Use SkipParentheses (not ESTreeRuntimeExpression) so inline JS JSDoc cast
	// wrappers (`/** @type {RegExp} */ (x)`) stay visible for annotation and checker queries.
	node = ast.SkipParentheses(node)
	if node == nil {
		return unicornutil.TypeUnknown
	}

	switch node.Kind {
	case ast.KindRegularExpressionLiteral:
		return unicornutil.TypeTarget
	case ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression:
		return unicornutil.TypeNonTarget
	case ast.KindSatisfiesExpression, ast.KindNonNullExpression:
		return classifyRegExpValue(ctx, node.Expression(), state)
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if class := unicornutil.ClassifyTypeAnnotation(ctx, node.Type(), regexpTypeClassifier); class != unicornutil.TypeUnknown {
			return class
		}
		if t := ast.SkipTypeParentheses(node.Type()); t != nil &&
			(t.Kind == ast.KindAnyKeyword || t.Kind == ast.KindUnknownKeyword || t.Kind == ast.KindJSDocAllType) {
			return classifyRegExpValue(ctx, node.Expression(), state)
		}
		// Unresolved non-any/unknown assertion (e.g. `as typeof map["pattern"]`
		// or an imported alias): let TypeChecker resolve the assertion node itself.
	case ast.KindNewExpression, ast.KindCallExpression:
		if isGlobalRegExpCallee(ctx, node.Expression()) {
			return unicornutil.TypeTarget
		}
		if ctx.TypeChecker == nil && node.Kind == ast.KindCallExpression {
			if class := classifyLocalRegExpCallReturn(ctx, node.Expression()); class != unicornutil.TypeUnknown {
				return class
			}
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil {
			switch binary.OperatorToken.Kind {
			case ast.KindCommaToken, ast.KindEqualsToken, ast.KindAmpersandAmpersandToken:
				return classifyRegExpValue(ctx, binary.Right, state)
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				left := classifyRegExpValue(ctx, binary.Left, state)
				if left == unicornutil.TypeTarget || state.exhausted {
					return left
				}
				return combineRegExpBranch(left, classifyRegExpValue(ctx, binary.Right, state))
			}
		}
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		whenTrue := classifyRegExpValue(ctx, conditional.WhenTrue, state)
		if whenTrue == unicornutil.TypeTarget || state.exhausted {
			return whenTrue
		}
		return combineRegExpBranch(whenTrue, classifyRegExpValue(ctx, conditional.WhenFalse, state))
	case ast.KindIdentifier:
		if ctx.Refs != nil {
			if symbol := ctx.Refs.ResolveInFile(node); symbol != nil && len(symbol.Declarations()) == 1 {
				if cached, ok := state.memo[symbol]; ok {
					if cached != unicornutil.TypeUnknown {
						return cached
					}
					break
				}
				if state.visiting[symbol] {
					state.hitCycle = true
					return unicornutil.TypeUnknown
				}
				decl := symbol.Declarations()[0]
				if decl != nil && (decl.Kind == ast.KindVariableDeclaration || decl.Kind == ast.KindParameter) {
					if annotation, _ := unicornutil.ValueTypeAnnotation(ctx, decl); annotation != nil {
						if class := unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier); class != unicornutil.TypeUnknown {
							if state.memo == nil {
								state.memo = make(map[*ast.Symbol]unicornutil.TypeClass, 4)
							}
							state.memo[symbol] = class
							return class
						}
					}
				}
				if initializer, ok := rulectx.For(ctx).ResolveIdentifierInitializer(node); ok {
					if state.visiting == nil {
						state.visiting = make(map[*ast.Symbol]bool, 4)
					}
					prevCycle := state.hitCycle
					state.hitCycle = false
					state.visiting[symbol] = true
					class := classifyRegExpValue(ctx, initializer, state)
					delete(state.visiting, symbol)
					cycled := state.hitCycle
					state.hitCycle = prevCycle || cycled
					if (!cycled && !state.exhausted) || class == unicornutil.TypeTarget {
						if state.memo == nil {
							state.memo = make(map[*ast.Symbol]unicornutil.TypeClass, 4)
						}
						state.memo[symbol] = class
					}
					if class != unicornutil.TypeUnknown || state.exhausted {
						return class
					}
				}
			}
		}
	default:
		if utils.IsESTreeLiteralKind(node.Kind) {
			return unicornutil.TypeNonTarget
		}
	}

	if isRegExp, known := rulectx.For(ctx).EvalControlFlowRegExpValue(node); known {
		if isRegExp {
			return unicornutil.TypeTarget
		}
		return unicornutil.TypeNonTarget
	}

	if ctx.TypeChecker != nil {
		return unicornutil.ClassifyType(ctx, ctx.TypeChecker.GetTypeAtLocation(node), regexpTypeClassifier)
	}
	return unicornutil.TypeUnknown
}

func isGlobalRegExpCallee(ctx rule.RuleContext, rawCallee *ast.Node) bool {
	callee := utils.ESTreeCallCallee(rawCallee)
	if callee == nil {
		return false
	}
	if ast.IsIdentifier(callee) {
		return callee.Text() == "RegExp" && unicornutil.IsGlobalReference(ctx, callee)
	}
	if ast.IsPropertyAccessExpression(callee) && !ast.IsOptionalChainRoot(callee) {
		prop := callee.Name()
		obj := utils.ESTreeRuntimeExpression(callee.Expression())
		return prop != nil && ast.IsIdentifier(prop) && prop.Text() == "RegExp" &&
			obj != nil && ast.IsIdentifier(obj) && obj.Text() == "globalThis" &&
			unicornutil.IsGlobalReference(ctx, obj)
	}
	return false
}

func classifyLocalRegExpCallReturn(ctx rule.RuleContext, rawCallee *ast.Node) unicornutil.TypeClass {
	callee := utils.ESTreeCallCallee(rawCallee)
	if callee == nil {
		return unicornutil.TypeUnknown
	}
	if ast.IsFunctionLike(callee) {
		body := callee.BodyData()
		if ast.HasSyntacticModifier(callee, ast.ModifierFlagsAsync) ||
			(body != nil && body.AsteriskToken != nil) ||
			len(callee.TypeParameters()) > 0 {
			return unicornutil.TypeUnknown
		}
		if annotation := unicornutil.CallableReturnTypeAnnotation(ctx, callee); annotation != nil {
			return unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier)
		}
		return unicornutil.TypeUnknown
	}
	if ctx.Refs == nil || !ast.IsIdentifier(callee) {
		return unicornutil.TypeUnknown
	}
	symbol := ctx.Refs.ResolveInFile(callee)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return unicornutil.TypeUnknown
	}
	decl := symbol.Declarations()[0]
	if decl == nil {
		return unicornutil.TypeUnknown
	}
	if function, ok := unicornutil.UnmodifiedFunctionValue(ctx, symbol); ok {
		if function != nil && function.Type() != nil && !utils.IsJSDocSyntaxNode(function.Type()) {
			if annotation := unicornutil.CallableReturnTypeAnnotation(ctx, function); annotation != nil {
				return unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier)
			}
		}
		if annotation := unicornutil.CallableReturnTypeAnnotation(ctx, decl); annotation != nil {
			return unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier)
		}
		if function != nil && function != decl {
			if annotation := unicornutil.CallableReturnTypeAnnotation(ctx, function); annotation != nil {
				return unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier)
			}
		}
		return unicornutil.TypeUnknown
	}
	if decl.Kind != ast.KindFunctionDeclaration && decl.Type() != nil && !utils.IsJSDocSyntaxNode(decl.Type()) {
		if annotation := unicornutil.CallableReturnTypeAnnotation(ctx, decl); annotation != nil {
			return unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier)
		}
	}
	return unicornutil.TypeUnknown
}
