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
		TargetTypeNames:     utils.NewSetFromItems("RegExp"),
		HeritageSymbolFlags: ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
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
	if !ok {
		return
	}

	target := utils.ESTreeRuntimeExpression(call.Object)
	if isIgnoredIndexTarget(target) {
		return
	}

	method := call.Property.Text()
	args := left.Arguments()

	// `lastIndexOf(value, fromIndex)` searches backward from `fromIndex`, while
	// `.includes(value, fromIndex)` searches forward; a spread can hide `fromIndex`.
	if method == "lastIndexOf" && (len(args) > 1 || slices.ContainsFunc(args, ast.IsSpreadElement)) {
		return
	}

	if len(args) > 0 {
		// String#indexOf() coerces a RegExp to a string, while String#includes() throws.
		if isRegExpValue(ctx, args[0]) &&
			!unicornutil.IsArrayWithOptions(ctx, call.Object, arrayRegExpOptions) &&
			!isKnownNonStringReceiver(ctx, call.Object) {
			return
		}
		// indexOf()/lastIndexOf() use strict equality and never find NaN, whereas
		// includes() uses SameValueZero.
		if isNaNValue(ctx, args[0]) {
			return
		}
	}

	// indexOf()/lastIndexOf() skip sparse array holes while includes() visits them as undefined.
	if (len(args) == 0 || mayBeUndefined(ctx, args[0])) && isKnownSparseArray(ctx, call.Object) {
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
	// Strip default `fromIndex` of 0.
	if len(args) == 2 && isLiteralZero(args[1]) {
		args = args[:1]
	}

	sf := ctx.SourceFile
	sourceText := sf.Text()
	nodeRange := utils.TrimNodeTextRange(sf, node)
	targetRange := utils.TrimNodeTextRange(sf, rawObject)

	var argRanges [2]core.TextRange
	for i, arg := range args {
		argRanges[i] = utils.TrimNodeTextRange(sf, arg)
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
	if needsMemberObjectParentheses(sf, rawObject, replacementPos) {
		targetSource = "(" + targetSource + ")"
	}

	var formattedArgs [2]string
	extraLen := len(targetSource) + len(".includes()") + 4
	for i, arg := range args {
		formattedArgs[i] = formatCallArgument(sf, allComments, arg, argRanges[i])
		extraLen += len(formattedArgs[i])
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
) string {
	sourceText := sf.Text()
	inner := ast.SkipParentheses(arg)
	if inner != arg {
		innerRange := utils.TrimNodeTextRange(sf, inner)
		if utils.HasCommentInSpan(allComments, outerRange.Pos(), innerRange.Pos()) ||
			utils.HasCommentInSpan(allComments, innerRange.End(), outerRange.End()) {
			return sourceText[outerRange.Pos():outerRange.End()]
		}
		text := sourceText[innerRange.Pos():innerRange.End()]
		if utils.IsCommaOperator(inner) {
			return "(" + text + ")"
		}
		return text
	}
	text := sourceText[outerRange.Pos():outerRange.End()]
	if utils.IsCommaOperator(inner) {
		return "(" + text + ")"
	}
	return text
}

func shouldAddParenthesesToUnaryExpressionReplacement(node *ast.Node) bool {
	outer := utils.OutermostTransparentExpression(node)
	parent := outer.Parent
	if parent == nil {
		return false
	}

	isExponentiationLeft := parent.Kind == ast.KindBinaryExpression &&
		parent.AsBinaryExpression().OperatorToken.Kind == ast.KindAsteriskAsteriskToken &&
		parent.AsBinaryExpression().Left == outer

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
		(parent.Kind == ast.KindExpressionWithTypeArguments && parent.Expression() == outer && utils.IsClassExtendsHeritageClause(parent.Parent))
}

func isErasedTypeAssertion(node *ast.Node) bool {
	if node == nil {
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
	if operand == nil || operand.Kind != ast.KindNumericLiteral {
		return false
	}
	text := operand.AsNumericLiteral().Text
	return text == "1" || utils.NormalizeNumericLiteral(text) == "1"
}

func isLiteralZero(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindNumericLiteral {
		return false
	}
	text := node.AsNumericLiteral().Text
	return text == "0" || utils.NormalizeNumericLiteral(text) == "0"
}

func needsMemberObjectParentheses(sf *ast.SourceFile, rawObject, replacementPos *ast.Node) bool {
	if rawObject == nil || ast.IsParenthesizedExpression(rawObject) {
		return false
	}
	switch rawObject.Kind {
	case ast.KindIdentifier:
		text := rawObject.Text()
		if text != "let" && text != "async" {
			return false
		}
	case ast.KindStringLiteral, ast.KindArrayLiteralExpression, ast.KindThisKeyword,
		ast.KindSuperKeyword, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression,
		ast.KindBigIntLiteral, ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return false
	}
	return unicornutil.ShouldAddParenthesesToMemberExpressionObjectAt(sf, rawObject, replacementPos)
}

func isNaNValue(ctx rule.RuleContext, node *ast.Node) bool {
	unwrapped := utils.SkipAssertionsAndParens(node)
	if unwrapped == nil || isPrimitiveOrRegexLiteral(unwrapped.Kind) {
		return false
	}
	value, ok := rulectx.For(ctx).EvalValue(node)
	if !ok {
		return false
	}
	number, ok := value.(jsnum.Number)
	return ok && number.IsNaN()
}

func isPrimitiveOrRegexLiteral(kind ast.Kind) bool {
	switch kind {
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword,
		ast.KindRegularExpressionLiteral:
		return true
	default:
		return false
	}
}

func isKnownNonStringReceiver(ctx rule.RuleContext, node *ast.Node) bool {
	if ast.IsInJSFile(node) {
		return unicornutil.IsKnownNonStringSyntax(ctx, node)
	}
	return unicornutil.IsKnownNonString(ctx, node)
}

func isRegExpValue(ctx rule.RuleContext, node *ast.Node) bool {
	return classifyRegExpValue(ctx, node, nil) == unicornutil.TypeTarget
}

func classifyRegExpValue(ctx rule.RuleContext, node *ast.Node, visiting map[*ast.Symbol]bool) unicornutil.TypeClass {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return unicornutil.TypeUnknown
	}

	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return unicornutil.TypeNonTarget
	case ast.KindSatisfiesExpression, ast.KindNonNullExpression:
		return classifyRegExpValue(ctx, node.Expression(), visiting)
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if class := unicornutil.ClassifyTypeAnnotation(ctx, node.Type(), regexpTypeClassifier); class != unicornutil.TypeUnknown {
			return class
		}
		return classifyRegExpValue(ctx, node.Expression(), visiting)
	case ast.KindRegularExpressionLiteral:
		return unicornutil.TypeTarget
	case ast.KindNewExpression, ast.KindCallExpression:
		if node.Kind == ast.KindNewExpression || !ast.IsOptionalChain(node) {
			callee := utils.ESTreeCallCallee(node.Expression())
			if callee != nil && ast.IsIdentifier(callee) && callee.Text() == "RegExp" && unicornutil.IsGlobalReference(ctx, callee) {
				return unicornutil.TypeTarget
			}
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindCommaToken, ast.KindEqualsToken:
			return classifyRegExpValue(ctx, binary.Right, visiting)
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			left := classifyRegExpValue(ctx, binary.Left, visiting)
			right := classifyRegExpValue(ctx, binary.Right, visiting)
			if left == unicornutil.TypeTarget && right == unicornutil.TypeTarget {
				return unicornutil.TypeTarget
			}
		}
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		if classifyRegExpValue(ctx, conditional.WhenTrue, visiting) == unicornutil.TypeTarget &&
			classifyRegExpValue(ctx, conditional.WhenFalse, visiting) == unicornutil.TypeTarget {
			return unicornutil.TypeTarget
		}
	case ast.KindIdentifier:
		if ctx.Refs != nil {
			if symbol := ctx.Refs.ResolveInFile(node); symbol != nil && len(symbol.Declarations()) == 1 && !visiting[symbol] {
				decl := symbol.Declarations()[0]
				if decl.Kind == ast.KindVariableDeclaration || decl.Kind == ast.KindParameter {
					if annotation, optional := unicornutil.ValueTypeAnnotation(ctx, decl); annotation != nil && !optional {
						if class := unicornutil.ClassifyTypeAnnotation(ctx, annotation, regexpTypeClassifier); class != unicornutil.TypeUnknown {
							return class
						}
					}
				}
				if ast.IsVariableDeclaration(decl) && ast.IsVarConst(decl.Parent) &&
					decl.Name() != nil && ast.IsIdentifier(decl.Name()) && decl.Initializer() != nil {
					if visiting == nil {
						visiting = make(map[*ast.Symbol]bool, 4)
					}
					visiting[symbol] = true
					defer delete(visiting, symbol)
					if class := classifyRegExpValue(ctx, decl.Initializer(), visiting); class != unicornutil.TypeUnknown {
						return class
					}
				}
			}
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
