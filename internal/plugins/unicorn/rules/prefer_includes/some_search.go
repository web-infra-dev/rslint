// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package prefer_includes

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

var (
	oneArg          = 1
	someCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "some",
		ArgumentsLength:     &oneArg,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
	indexedCollectionAllowNullish = unicornutil.ArrayReceiverOptions{
		AllowNullishInMixedUnion: true,
		ReadJSDoc:                true,
	}
	someOverIncludesError = rule.RuleMessage{
		Id:          "prefer-includes-over-some/error",
		Description: "Use `.includes()` instead of `.some()` when checking value existence.",
	}
	someOverIncludesSuggestion = rule.RuleMessage{
		Id:          "prefer-includes-over-some/suggestion",
		Description: "Replace `.some()` with `.includes()`.",
	}
)

type singleReturnCallback struct {
	callback     *ast.Node
	parameter    *ast.Node
	paramName    *ast.Node
	returnExpr   *ast.Node
	rawReturnExp *ast.Node
}

func checkSomeCall(ctx rule.RuleContext, node *ast.Node) {
	call, ok := unicornutil.MatchDotMethodCall(node, someCallOptions)
	if !ok {
		return
	}

	argument := node.Arguments()[0]
	cb, ok := matchSingleReturnCallback(argument)
	if !ok {
		return
	}

	if checkSimpleCompareSome(ctx, call, argument, cb) {
		return
	}

	if ctx.TypeChecker != nil {
		checkBooleanPredicateSome(ctx, call, cb)
	}
}

func matchSingleReturnCallback(argument *ast.Node) (singleReturnCallback, bool) {
	callback := utils.ESTreeRuntimeExpression(argument)
	if callback == nil ||
		(callback.Kind != ast.KindArrowFunction && callback.Kind != ast.KindFunctionExpression) ||
		ast.IsAsyncFunction(callback) {
		return singleReturnCallback{}, false
	}
	if callback.Kind == ast.KindFunctionExpression && callback.AsFunctionExpression().AsteriskToken != nil {
		return singleReturnCallback{}, false
	}

	parameters := callback.Parameters()
	// JSDoc @this prepends a synthetic parameter.
	if len(parameters) > 0 && utils.IsJSDocSyntaxNode(parameters[0]) {
		parameters = utils.ESTreeParameters(callback)
	}
	if len(parameters) != 1 {
		return singleReturnCallback{}, false
	}

	parameter := parameters[0]
	paramName := unicornutil.PlainParameterIdentifier(parameter)
	if paramName == nil {
		return singleReturnCallback{}, false
	}

	body := callback.Body()
	if body == nil {
		return singleReturnCallback{}, false
	}
	if body.Kind == ast.KindBlock {
		statements := body.Statements()
		if len(statements) != 1 || statements[0].Kind != ast.KindReturnStatement {
			return singleReturnCallback{}, false
		}
		body = statements[0].AsReturnStatement().Expression
	}
	returnExpr := utils.ESTreeRuntimeExpression(body)
	if returnExpr == nil {
		return singleReturnCallback{}, false
	}

	return singleReturnCallback{
		callback:     callback,
		parameter:    parameter,
		paramName:    paramName,
		returnExpr:   returnExpr,
		rawReturnExp: body,
	}, true
}

func checkSimpleCompareSome(
	ctx rule.RuleContext,
	call unicornutil.DotMethodCall,
	argument *ast.Node,
	cb singleReturnCallback,
) bool {
	if !ast.IsBinaryExpression(cb.returnExpr) {
		return false
	}
	binary := cb.returnExpr.AsBinaryExpression()
	if binary.OperatorToken == nil || binary.OperatorToken.Kind != ast.KindEqualsEqualsEqualsToken {
		return false
	}

	compared, rawValue := utils.ESTreeRuntimeExpression(binary.Left), binary.Right
	if !unicornutil.IsSameIdentifier(compared, cb.paramName) {
		compared, rawValue = utils.ESTreeRuntimeExpression(binary.Right), binary.Left
		if !unicornutil.IsSameIdentifier(compared, cb.paramName) {
			return false
		}
	}
	if rawValue == nil {
		return false
	}

	if unicornutil.ShouldSkipKnownNonArrayReceiver(ctx, call.Object) ||
		unicornutil.MayContainIteratorType(&ctx, call.Object) ||
		(unicornutil.IsIteratorExpression(&ctx, call.Object) &&
			!unicornutil.IsIndexedCollectionWithOptions(ctx, call.Object, indexedCollectionAllowNullish)) {
		return true
	}

	value := utils.ESTreeRuntimeExpression(rawValue)
	if value == nil {
		return true
	}

	if incompatibleSearchValue(ctx, call, "some", "includes", value) {
		return true
	}

	// `some(x => x === NaN)` is always false, while `includes(NaN)` uses SameValueZero.
	if isNaNValue(ctx, value) {
		return true
	}

	if usesCallbackBindings(ctx, cb.callback, cb.parameter, compared, rawValue) {
		return true
	}

	// `Array#some` skips sparse holes while `Array#includes` visits them as undefined.
	if mayBeUndefined(ctx, value) && isKnownSparseArray(ctx, call.Object) {
		return true
	}

	var callbackRange core.TextRange
	var editKind rule.EditDemand
	classified := false
	buildEdits := func(wanted rule.EditDemand) []rule.RuleFix {
		if !classified {
			classified = true
			callbackRange = utils.TrimNodeTextRange(ctx.SourceFile, cb.callback)
			if utils.HasCommentInSpan(ctx.Comments.All(), callbackRange.Pos(), callbackRange.End()) ||
				hasJSDocCastBetween(cb.callback, call.Call) {
				return nil
			}
			editKind = rule.EditDemandAutofix
			if hasSearchValueSideEffect(ctx, value) {
				editKind = rule.EditDemandSuggestion
			}
		}
		if editKind != wanted {
			return nil
		}
		text := scanner.GetSourceTextOfNodeFromSourceFile(ctx.SourceFile, value, false)
		// Reuse parentheses already enclosing the callback, if any.
		if ast.IsParenthesizedExpression(rawValue) && !ast.IsParenthesizedExpression(argument) {
			text = "(" + text + ")"
		}
		return []rule.RuleFix{
			rule.RuleFixReplace(ctx.SourceFile, call.Property, "includes"),
			rule.RuleFixReplaceRange(callbackRange, text),
		}
	}

	ctx.ReportNodeWithDeferredFixesAndSuggestions(
		call.Property,
		someOverIncludesError,
		func() []rule.RuleFix { return buildEdits(rule.EditDemandAutofix) },
		func() []rule.RuleSuggestion {
			fixes := buildEdits(rule.EditDemandSuggestion)
			if len(fixes) == 0 {
				return nil
			}
			return []rule.RuleSuggestion{{
				Message:  someOverIncludesSuggestion,
				FixesArr: fixes,
			}}
		},
	)
	return true
}

func checkBooleanPredicateSome(ctx rule.RuleContext, call unicornutil.DotMethodCall, cb singleReturnCallback) {
	if !unicornutil.IsSameIdentifier(cb.returnExpr, cb.paramName) {
		if !unicornutil.IsGlobalBooleanCall(ctx, cb.returnExpr) ||
			!unicornutil.IsSameIdentifier(cb.returnExpr.Arguments()[0], cb.paramName) {
			return
		}
	}

	chk := ctx.TypeChecker
	if !isBooleanLikeType(chk.GetTypeAtLocation(cb.parameter)) ||
		!isArrayOrTupleType(chk, chk.GetTypeAtLocation(call.Object)) {
		return
	}

	ctx.ReportNodeWithDeferredFixes(call.Property, someOverIncludesError, func() []rule.RuleFix {
		callbackRange := utils.TrimNodeTextRange(ctx.SourceFile, cb.callback)
		if utils.HasCommentInSpan(ctx.Comments.All(), callbackRange.Pos(), callbackRange.End()) ||
			hasJSDocCastBetween(cb.callback, call.Call) {
			return nil
		}
		return []rule.RuleFix{
			rule.RuleFixReplace(ctx.SourceFile, call.Property, "includes"),
			rule.RuleFixReplaceRange(callbackRange, "true"),
		}
	})
}

func hasJSDocCastBetween(inner, outer *ast.Node) bool {
	for wrapper := inner.Parent; wrapper != nil && wrapper != outer; wrapper = wrapper.Parent {
		if utils.IsJSDocTypeCastWrapper(wrapper) {
			return true
		}
	}
	return false
}

func usesCallbackBindings(ctx rule.RuleContext, callback, parameter, compared, rawValue *ast.Node) bool {
	if ctx.Refs == nil {
		return true
	}
	if slices.ContainsFunc(ctx.Refs.References(parameter.Symbol()), func(ref *ast.Node) bool { return ref != compared }) {
		return true
	}
	if callback.Kind == ast.KindFunctionExpression &&
		((callback.Name() != nil && len(ctx.Refs.References(callback.Symbol())) > 0) ||
			usesCallbackContext(ctx, callback, rawValue)) {
		return true
	}
	for _, typeParam := range utils.ESTreeTypeParameters(callback) {
		for _, ref := range ctx.Refs.References(typeParam.Symbol()) {
			if ref.Loc.ContainedBy(rawValue.Loc) {
				return true
			}
		}
	}
	return false
}

// Moving a value out of an ordinary function must not rebind its this,
// arguments or new.target, including when a nested arrow captures them.
func usesCallbackContext(ctx rule.RuleContext, callback, value *ast.Node) bool {
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindThisKeyword:
			return ast.GetThisContainer(node, false, false) == callback
		case ast.KindMetaProperty:
			return node.AsMetaProperty().KeywordToken == ast.KindNewKeyword &&
				ast.GetNewTargetContainer(node) == callback
		case ast.KindIdentifier:
			if node.Text() == "arguments" &&
				scope.IsReferenceIdentifier(node) &&
				ast.GetThisContainer(node, false, false) == callback {
				binding := ctx.Refs.ResolveInFileWithMeaning(node, ast.SymbolFlagsValue)
				return binding == nil || len(binding.Declarations()) == 0
			}
		}
		return node.ForEachChild(visit)
	}
	return visit(value)
}

func incompatibleSearchValue(
	ctx rule.RuleContext,
	call unicornutil.DotMethodCall,
	method string,
	replacement string,
	value *ast.Node,
) bool {
	chk := ctx.TypeChecker
	if chk == nil {
		return false
	}
	receiverType := chk.GetNonNullableType(chk.GetTypeAtLocation(call.Object))
	if receiverType == nil {
		return false
	}
	var searchParam *ast.Symbol
	if replacementProp := chk.GetPropertyOfType(receiverType, replacement); replacementProp != nil {
		propType := chk.GetTypeOfSymbolAtLocation(replacementProp, call.Call)
		if signatures := utils.GetCallSignatures(chk, propType); len(signatures) > 0 && len(signatures[0].Parameters()) > 0 {
			searchParam = signatures[0].Parameters()[0]
		}
	}
	if searchParam == nil {
		return chk.GetPropertyOfType(receiverType, method) != nil
	}
	searchType := chk.GetTypeOfSymbolAtLocation(searchParam, call.Call)
	return !chk.IsTypeAssignableTo(chk.GetTypeAtLocation(value), searchType)
}

func hasSearchValueSideEffect(ctx rule.RuleContext, value *ast.Node) bool {
	if unwrapped := utils.SkipAssertionsAndParens(value); unwrapped != nil &&
		unwrapped.Kind != ast.KindTemplateExpression &&
		isPrimitiveOrRegexLiteral(unwrapped.Kind) {
		return false
	}
	if rulectx.For(ctx).HasSideEffect(value, false) {
		return true
	}
	if ctx.TypeChecker == nil {
		return false
	}
	hasGetter := false
	utils.VisitDescendants(value, func(child *ast.Node) bool {
		if hasGetter || ast.IsTypeNode(child) ||
			child.Kind == ast.KindFunctionExpression ||
			child.Kind == ast.KindArrowFunction ||
			child.Kind == ast.KindClassExpression {
			return false
		}
		if (child.Kind == ast.KindPropertyAccessExpression || child.Kind == ast.KindElementAccessExpression) &&
			unicornutil.AccessHasGetter(ctx.TypeChecker, child) {
			hasGetter = true
			return false
		}
		return true
	})
	return hasGetter
}

func isBooleanLikeType(t *checker.Type) bool {
	if t == nil {
		return false
	}
	if utils.IsTrueLiteralType(t) {
		return true
	}
	if utils.IsIntrinsicType(t) && t.AsIntrinsicType().IntrinsicName() == "boolean" {
		return true
	}
	if !utils.IsUnionType(t) {
		return false
	}
	hasTrue := false
	for _, part := range utils.UnionTypeParts(t) {
		if utils.IsTrueLiteralType(part) {
			hasTrue = true
			continue
		}
		if !utils.IsFalseLiteralType(part) {
			return false
		}
	}
	return hasTrue
}

func isArrayOrTupleType(chk *checker.Checker, t *checker.Type) bool {
	return t != nil &&
		!utils.IsUnionType(t) &&
		chk.GetPropertyOfType(t, "includes") != nil &&
		checker.Checker_isArrayOrTupleType(chk, t)
}

func isKnownSparseArray(ctx rule.RuleContext, receiver *ast.Node) bool {
	var first *ast.Node
	var seen map[*ast.Node]bool
	receiver = utils.SkipAssertionsAndParens(receiver)
	for receiver != nil && ast.IsIdentifier(receiver) {
		if first == nil {
			first = receiver
		} else if receiver == first {
			return false
		} else {
			if seen == nil {
				seen = map[*ast.Node]bool{first: true}
			}
			if seen[receiver] {
				return false
			}
			seen[receiver] = true
		}
		initializer, ok := rulectx.For(ctx).ResolveIdentifierInitializer(receiver)
		if !ok {
			return false
		}
		receiver = utils.SkipAssertionsAndParens(initializer)
	}
	if receiver == nil {
		return false
	}
	switch receiver.Kind {
	case ast.KindArrayLiteralExpression:
		return slices.ContainsFunc(receiver.Elements(), ast.IsOmittedExpression)
	case ast.KindCallExpression, ast.KindNewExpression:
		callee := utils.ESTreeRuntimeExpression(receiver.Expression())
		if callee == nil || !ast.IsIdentifier(callee) || callee.Text() != "Array" ||
			!ctx.Globals.Access("Array").IsDeclared() || !unicornutil.IsGlobalReference(ctx, callee) {
			return false
		}
		args := receiver.Arguments()
		if len(args) != 1 || args[0].Kind == ast.KindSpreadElement {
			return false
		}
		value, known := rulectx.For(ctx).EvalValueIfNoSideEffects(args[0])
		length, numeric := value.(jsnum.Number)
		return !known || (numeric && length > 0)
	default:
		return false
	}
}

func mayBeUndefined(ctx rule.RuleContext, value *ast.Node) bool {
	value = utils.SkipAssertionsAndParens(value)
	if value == nil || value.Kind == ast.KindSpreadElement {
		return true
	}
	if ast.IsLiteralExpression(value) || value.Kind == ast.KindNullKeyword ||
		value.Kind == ast.KindTrueKeyword || value.Kind == ast.KindFalseKeyword {
		return false
	}
	if value.Kind == ast.KindMetaProperty && value.AsMetaProperty().KeywordToken == ast.KindNewKeyword {
		return true
	}
	if nullish, known := rulectx.For(ctx).EvalControlFlowNullish(value); known {
		return nullish
	}
	chk := ctx.TypeChecker
	if chk == nil {
		return true
	}
	valueType := utils.GetConstrainedTypeAtLocation(chk, value)
	defined := chk.GetUnionType([]*checker.Type{chk.GetNonNullableType(valueType), chk.GetNullType()})
	return chk.IsTypeAssignableTo(chk.GetUndefinedType(), defined) || !chk.IsTypeAssignableTo(valueType, defined)
}
