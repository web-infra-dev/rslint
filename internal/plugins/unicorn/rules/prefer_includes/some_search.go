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
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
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
	callback   *ast.Node
	parameter  *ast.Node
	paramName  *ast.Node
	returnExpr *ast.Node
}

func checkSomeCall(ctx rule.RuleContext, node *ast.Node) {
	call, ok := unicornutil.MatchDotMethodCall(node, someCallOptions)
	if !ok || ast.NodeIsMissing(call.Object) {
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

	returnExpr := utils.ESTreeRuntimeExpression(unicornutil.SingleReturnExpression(callback))
	if returnExpr == nil {
		return singleReturnCallback{}, false
	}

	return singleReturnCallback{
		callback:   callback,
		parameter:  parameter,
		paramName:  paramName,
		returnExpr: returnExpr,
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
	if binary == nil || binary.OperatorToken == nil || binary.OperatorToken.Kind != ast.KindEqualsEqualsEqualsToken {
		return false
	}

	compared, rawValue := utils.ESTreeRuntimeExpression(binary.Left), binary.Right
	if !unicornutil.IsSameIdentifier(compared, cb.paramName) {
		compared, rawValue = utils.ESTreeRuntimeExpression(binary.Right), binary.Left
		if !unicornutil.IsSameIdentifier(compared, cb.paramName) {
			return false
		}
	}
	if rawValue == nil || ast.NodeIsMissing(rawValue) {
		return false
	}

	value := utils.ESTreeRuntimeExpression(rawValue)
	if value == nil || ast.NodeIsMissing(value) {
		return false
	}

	if unicornutil.ShouldSkipKnownNonArrayReceiver(ctx, call.Object) ||
		unicornutil.MayContainIteratorType(&ctx, call.Object) ||
		(unicornutil.IsIteratorExpression(&ctx, call.Object) &&
			!unicornutil.IsIndexedCollectionWithOptions(ctx, call.Object, indexedCollectionAllowNullish)) {
		return true
	}

	if incompatibleSearchValue(ctx, call, rawValue) {
		return true
	}

	// `some(x => x === NaN)` is always false, while `includes(NaN)` uses SameValueZero.
	if isNaNValue(ctx, value) {
		return true
	}

	if usesCallbackBindings(ctx, call.Call, cb.callback, cb.parameter, cb.paramName, rawValue) {
		return true
	}

	// `Array#some` skips sparse holes while `Array#includes` visits them as undefined.
	if !isDefinitelyDefinedLiteral(value) && isKnownSparseArray(ctx, call.Object) && mayBeUndefined(ctx, value) {
		return true
	}

	var callbackRange core.TextRange
	var editKind rule.EditDemand
	classified := false
	buildEdits := func(wanted rule.EditDemand) []rule.RuleFix {
		if !classified {
			classified = true
			callbackRange = utils.TrimNodeTextRange(ctx.SourceFile, cb.callback)
			if !isValidTextRange(callbackRange, len(ctx.SourceFile.Text())) ||
				utils.HasCommentInSpan(ctx.Comments.All(), callbackRange.Pos(), callbackRange.End()) ||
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
	receiverType := chk.GetTypeAtLocation(call.Object)
	if !isArrayOrTupleType(chk, receiverType) ||
		!isBooleanLikeType(chk.GetTypeAtLocation(cb.parameter)) ||
		!isBooleanLikeType(utils.GetNumberIndexType(chk, receiverType)) {
		return
	}

	ctx.ReportNodeWithDeferredFixes(call.Property, someOverIncludesError, func() []rule.RuleFix {
		callbackRange := utils.TrimNodeTextRange(ctx.SourceFile, cb.callback)
		if !isValidTextRange(callbackRange, len(ctx.SourceFile.Text())) ||
			utils.HasCommentInSpan(ctx.Comments.All(), callbackRange.Pos(), callbackRange.End()) ||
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

// usesCallbackBindings walks only rawValue (avoiding whole-file RefStore
// indexing) to check whether moving rawValue out of callback would break
// references to the callback parameter, callback function name, callback type
// parameters, this/arguments/new.target, or await/yield identifiers.
func usesCallbackBindings(ctx rule.RuleContext, callNode, callback, parameter, paramName, rawValue *ast.Node) bool {
	if ctx.Refs == nil {
		return true
	}

	paramText := paramName.Text()
	paramSym := parameter.Symbol()
	isFunctionExpr := callback.Kind == ast.KindFunctionExpression
	var fnNameText string
	var fnSym *ast.Symbol
	if isFunctionExpr && callback.Name() != nil {
		fnNameText = callback.Name().Text()
		fnSym = callback.Symbol()
	}
	typeParams := utils.ESTreeTypeParameters(callback)
	disallowAwait, disallowYield := enclosingAwaitYieldContext(ctx, callNode)

	var walk func(node *ast.Node, inAwait, inYield bool) bool
	walk = func(node *ast.Node, inAwait, inYield bool) bool {
		if node == nil {
			return false
		}
		switch node.Kind {
		case ast.KindThisKeyword:
			if isFunctionExpr && ast.GetThisContainer(node, false, false) == callback {
				return true
			}
			return false
		case ast.KindMetaProperty:
			return isFunctionExpr &&
				node.AsMetaProperty().KeywordToken == ast.KindNewKeyword &&
				ast.GetNewTargetContainer(node) == callback
		case ast.KindIdentifier:
			if !scope.IsReferenceIdentifier(node) {
				return false
			}
			text := node.Text()
			if text == paramText {
				if paramSym == nil || ctx.Refs.ResolveInFile(node) == paramSym {
					return true
				}
			}
			if fnNameText != "" && text == fnNameText {
				if fnSym == nil || ctx.Refs.ResolveInFile(node) == fnSym {
					return true
				}
			}
			if isFunctionExpr && text == "arguments" && ast.GetThisContainer(node, false, false) == callback {
				binding := ctx.Refs.ResolveInFileWithMeaning(node, ast.SymbolFlagsValue)
				if binding == nil || len(binding.Declarations()) == 0 {
					return true
				}
			}
			if (inAwait && text == "await") || (inYield && text == "yield") {
				return true
			}
			for _, tp := range typeParams {
				if tp.Name() != nil && tp.Name().Text() == text {
					tpSym := tp.Symbol()
					if tpSym == nil || ctx.Refs.ResolveInFileWithMeaning(node, ast.SymbolFlagsType|ast.SymbolFlagsAlias) == tpSym {
						return true
					}
				}
			}
			return false
		case ast.KindClassStaticBlockDeclaration:
			return node.ForEachChild(func(child *ast.Node) bool {
				return walk(child, true, false)
			})
		}

		if ast.IsFunctionLike(node) {
			// A nested function resets await/yield inside its parameters and body,
			// while computed method names / decorators remain in the outer context.
			childAwait := ast.IsAsyncFunction(node)
			childYield := node.BodyData() != nil && node.BodyData().AsteriskToken != nil
			nameNode := node.Name()
			return node.ForEachChild(func(child *ast.Node) bool {
				if child == nameNode || child.Kind == ast.KindDecorator {
					return walk(child, inAwait, inYield)
				}
				return walk(child, childAwait, childYield)
			})
		}

		return node.ForEachChild(func(child *ast.Node) bool {
			return walk(child, inAwait, inYield)
		})
	}

	return walk(rawValue, disallowAwait, disallowYield)
}

func enclosingAwaitYieldContext(ctx rule.RuleContext, node *ast.Node) (disallowAwait, disallowYield bool) {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindClassStaticBlockDeclaration {
			return true, false
		}
		if ast.IsFunctionLike(cur) {
			return ast.IsAsyncFunction(cur), cur.BodyData() != nil && cur.BodyData().AsteriskToken != nil
		}
	}
	return ctx.LanguageOptions.EffectiveSourceType() == "module" || ast.IsExternalModule(ctx.SourceFile), false
}

func incompatibleSearchValue(ctx rule.RuleContext, call unicornutil.DotMethodCall, rawValue *ast.Node) bool {
	chk := ctx.TypeChecker
	if chk == nil {
		return false
	}
	objType := chk.GetTypeAtLocation(call.Object)
	if objType == nil {
		return false
	}
	receiverType := chk.GetNonNullableType(objType)
	if receiverType == nil {
		return false
	}
	var searchParam *ast.Symbol
	if replacementProp := chk.GetPropertyOfType(receiverType, "includes"); replacementProp != nil {
		propType := chk.GetTypeOfSymbolAtLocation(replacementProp, call.Call)
		if signatures := utils.GetCallSignatures(chk, propType); len(signatures) > 0 && len(signatures[0].Parameters()) > 0 {
			searchParam = signatures[0].Parameters()[0]
		}
	}
	if searchParam == nil {
		return chk.GetPropertyOfType(receiverType, "some") != nil
	}
	searchType := chk.GetTypeOfSymbolAtLocation(searchParam, call.Call)
	// Query rawValue so inline JS JSDoc casts (`/** @type {string} */ (x)`) take effect.
	return !chk.IsTypeAssignableTo(chk.GetTypeAtLocation(rawValue), searchType)
}

func hasSearchValueSideEffect(ctx rule.RuleContext, value *ast.Node) bool {
	if unwrapped := utils.SkipAssertionsAndParens(value); unwrapped != nil &&
		(utils.IsESTreeLiteralKind(unwrapped.Kind) || unwrapped.Kind == ast.KindNoSubstitutionTemplateLiteral) {
		return false
	}
	if rulectx.For(ctx).HasSideEffect(value, false) {
		return true
	}
	if ctx.TypeChecker == nil {
		return false
	}
	return containsEvaluatedGetter(ctx.TypeChecker, value)
}

// containsEvaluatedGetter checks for property or element reads that invoke a
// getter or auto-accessor during synchronous evaluation of node, mirroring
// StaticStringEvaluator.HasSideEffect's evaluation boundaries for functions,
// object methods, and class expressions.
func containsEvaluatedGetter(chk *checker.Checker, root *ast.Node) bool {
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		if node.Kind == ast.KindExpressionWithTypeArguments {
			return !ast.IsPartOfTypeNode(node) && visit(node.Expression())
		}
		if ast.IsTypeNode(node) {
			return false
		}
		switch node.Kind {
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			return false
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			for _, decorator := range node.Decorators() {
				if visit(decorator) {
					return true
				}
			}
			for _, param := range node.Parameters() {
				for _, decorator := range param.Decorators() {
					if visit(decorator) {
						return true
					}
				}
			}
			return visit(node.Name())
		case ast.KindPropertyDeclaration:
			for _, decorator := range node.Decorators() {
				if visit(decorator) {
					return true
				}
			}
			if visit(node.Name()) {
				return true
			}
			if ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic) {
				return visit(node.Initializer())
			}
			return false
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			if unicornutil.AccessHasGetter(chk, node) {
				return true
			}
		}
		return node.ForEachChild(visit)
	}
	return visit(root)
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
	evaluator := rulectx.For(ctx)
	var first *ast.Node
	var seen map[*ast.Node]bool
	sameFile := true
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
		initializer, local, ok := evaluator.ResolveInitializerAcrossFiles(receiver)
		if !ok {
			return false
		}
		sameFile = local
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
			!ctx.Globals.Access("Array").IsDeclared() {
			return false
		}
		if sameFile {
			if !unicornutil.IsGlobalReference(ctx, callee) {
				return false
			}
		} else if utils.IsShadowed(callee, "Array") {
			return false
		}
		args := receiver.Arguments()
		if len(args) != 1 || args[0].Kind == ast.KindSpreadElement {
			return false
		}
		var value any
		var known bool
		if sameFile {
			value, known = evaluator.EvalValueIfNoSideEffects(args[0])
		} else {
			evaluator.InNodeFile(receiver, func() {
				value, known = evaluator.EvalValueIfNoSideEffects(args[0])
			})
		}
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
	if isDefinitelyDefinedLiteral(value) {
		return false
	}
	if value.Kind == ast.KindMetaProperty && value.AsMetaProperty().KeywordToken == ast.KindNewKeyword {
		return true
	}
	if folded, known := rulectx.For(ctx).EvalControlFlowValue(value); known {
		return folded == staticeval.StaticUndefinedValue()
	}
	chk := ctx.TypeChecker
	if chk == nil {
		return true
	}
	valueType := utils.GetConstrainedTypeAtLocation(chk, value)
	if valueType == nil {
		return true
	}
	defined := chk.GetUnionType([]*checker.Type{chk.GetNonNullableType(valueType), chk.GetNullType()})
	return chk.IsTypeAssignableTo(chk.GetUndefinedType(), defined) || !chk.IsTypeAssignableTo(valueType, defined)
}
