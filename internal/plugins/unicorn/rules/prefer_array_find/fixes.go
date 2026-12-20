// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_array_find

// cspell:words jinzhu

import (
	"slices"
	"strings"

	"github.com/jinzhu/inflection"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/typeglobals"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

func suggestionMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          suggestionID,
		Description: "Use `." + method + "(…)`.",
		Data:        map[string]string{"method": method},
	}
}

func reportTrailingCall(
	ctx rule.RuleContext,
	outerNode *ast.Node,
	outerCall unicornutil.DotMethodCall,
	filterCall unicornutil.DotMethodCall,
	messageID string,
	replacementMethod string,
) {
	reportWithFilterEdits(ctx, filterCall, messageID, replacementMethod, nil, func() []rule.RuleFix {
		if hasCommentAfterFilterCall(ctx, filterCall.Call, outerNode) {
			return nil
		}
		fixes := make([]rule.RuleFix, 0, 3)
		fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, replacementMethod))
		fixes = append(fixes, unicornutil.RemoveMethodCallFixes(outerCall)...)
		return fixes
	})
}

func reportTrailingSliceCall(
	ctx rule.RuleContext,
	outerNode *ast.Node,
	outerCall unicornutil.DotMethodCall,
	sliceCall unicornutil.DotMethodCall,
	filterCall unicornutil.DotMethodCall,
) {
	reportWithFilterEdits(ctx, filterCall, messageIDSliceMinusOne, "findLast", nil, func() []rule.RuleFix {
		if hasCommentAfterFilterCall(ctx, filterCall.Call, outerNode) {
			return nil
		}
		fixes := make([]rule.RuleFix, 0, 5)
		fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "findLast"))
		fixes = append(fixes, unicornutil.RemoveMethodCallFixes(sliceCall)...)
		fixes = append(fixes, unicornutil.RemoveMethodCallFixes(outerCall)...)
		return fixes
	})
}

// reportWithFilterEdits reports on `filterCall.Property` and defers all edit
// construction. A side-effect-free inline callback receives an autofix; other
// callbacks receive an editor suggestion because `.find()` / `.findLast()`
// short-circuit instead of visiting every element in ascending order.
func reportWithFilterEdits(
	ctx rule.RuleContext,
	filterCall unicornutil.DotMethodCall,
	messageID string,
	replacementMethod string,
	extraAllowAutofix func() bool,
	build func() []rule.RuleFix,
) {
	var checked, autofix bool
	isAutofix := func() bool {
		if !checked {
			checked = true
			callback := filterCall.Call.Arguments()[0]
			autofix = isSideEffectFreeCallback(ctx, callback) &&
				!isSyntacticallySparseArray(ctx, filterCall.Object) &&
				!isReplacementPredicateIncompatible(ctx, filterCall, replacementMethod) &&
				(extraAllowAutofix == nil || extraAllowAutofix())
		}
		return autofix
	}

	ctx.ReportNodeWithDeferredFixesAndSuggestions(
		filterCall.Property,
		ruleMessage(messageID),
		func() []rule.RuleFix {
			if !isAutofix() {
				return nil
			}
			return build()
		},
		func() []rule.RuleSuggestion {
			if isAutofix() {
				return nil
			}
			fixes := build()
			if len(fixes) == 0 {
				return nil
			}
			return []rule.RuleSuggestion{{
				Message:  suggestionMessage(replacementMethod),
				FixesArr: fixes,
			}}
		},
	)
}

func isSideEffectFreeCallback(ctx rule.RuleContext, callback *ast.Node) bool {
	fn := utils.ESTreeRuntimeExpression(callback)
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	evaluator := rulectx.For(ctx)
	for _, param := range fn.Parameters() {
		if utils.IsJSDocSyntaxNode(param) {
			continue
		}
		if hasCallbackSideEffect(ctx, evaluator, param) {
			return false
		}
	}
	return !hasCallbackSideEffect(ctx, evaluator, fn.Body())
}

func hasCallbackSideEffect(ctx rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, root *ast.Node) bool {
	if root == nil {
		return false
	}
	if evaluator.HasSideEffect(root, false) {
		return true
	}
	return containsExtraCallbackEffect(ctx, evaluator, root)
}

// containsExtraCallbackEffect complements StaticStringEvaluator.HasSideEffect
// with effects that change observable behavior when `.filter()` becomes
// short-circuiting `.find()` / `.findLast()`: tagged templates and spreads
// anywhere in the callback (matching upstream `hasPossibleSideEffect`), plus
// `throw`, `for…of`, expression-target `for…in`, array destructuring and rest
// bindings, JSX expressions, `with`, `debugger`, `using`/`await using`,
// inline getters with side effects, and proven property/destructuring getters.
func containsExtraCallbackEffect(ctx rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, root *ast.Node) bool {
	var visit func(*ast.Node, bool) bool
	visit = func(node *ast.Node, inNestedFn bool) bool {
		if node == nil {
			return false
		}
		if node.Kind == ast.KindExpressionWithTypeArguments {
			return !ast.IsPartOfTypeNode(node) && visit(node.Expression(), inNestedFn)
		}
		if ast.IsTypeNode(node) {
			return false
		}
		switch node.Kind {
		case ast.KindTaggedTemplateExpression, ast.KindSpreadElement, ast.KindSpreadAssignment, ast.KindJsxSpreadAttribute:
			return true
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			return node.ForEachChild(func(child *ast.Node) bool { return visit(child, true) })
		case ast.KindMethodDeclaration, ast.KindSetAccessor, ast.KindConstructor:
			name := node.Name()
			return node.ForEachChild(func(child *ast.Node) bool {
				if child == name {
					return visit(child, inNestedFn)
				}
				return visit(child, true)
			})
		case ast.KindGetAccessor:
			if inNestedFn {
				return node.ForEachChild(func(child *ast.Node) bool { return visit(child, true) })
			}
			// A getter declared inside the callback can run on a plain property
			// read or destructuring without any explicit call expression.
			return visit(node.Name(), false) || hasCallbackSideEffect(ctx, evaluator, node.Body())
		}
		if !inNestedFn {
			switch node.Kind {
			case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment,
				ast.KindThrowStatement, ast.KindForOfStatement,
				ast.KindArrayBindingPattern, ast.KindWithStatement, ast.KindDebuggerStatement:
				return true
			case ast.KindForInStatement:
				if init := node.AsForInOrOfStatement().Initializer; init != nil && init.Kind != ast.KindVariableDeclarationList {
					return true
				}
			case ast.KindBindingElement:
				be := node.AsBindingElement()
				if be != nil && be.DotDotDotToken != nil {
					return true
				}
				if bindingElementHasGetter(ctx, evaluator, node) {
					return true
				}
			case ast.KindVariableDeclarationList:
				if ast.IsVarUsing(node) || ast.IsVarAwaitUsing(node) {
					return true
				}
			case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
				if ctx.TypeChecker != nil {
					if unicornutil.AccessHasGetter(ctx.TypeChecker, node) {
						return true
					}
					if node.Kind == ast.KindElementAccessExpression && evaluator != nil {
						if objType := ctx.TypeChecker.GetTypeAtLocation(node.Expression()); objType != nil &&
							unicornutil.TypePropertyKeyHasGetter(ctx.TypeChecker, evaluator, objType, node.AsElementAccessExpression().ArgumentExpression) {
							return true
						}
					}
				} else if unicornutil.ObjectLiteralAccessHasGetter(evaluator, node) {
					return true
				}
			}
		}
		return node.ForEachChild(func(child *ast.Node) bool { return visit(child, inNestedFn) })
	}
	return visit(root, false)
}

// hasDestructuringMemberTargetOrderRisk reports whether unwrapping
// `[target] = receiver.filter(cb, thisArg?)` to `target = receiver.find(...)`
// can observe a different evaluation order. For member-access targets, the
// unwrapped assignment evaluates the target base/key before the RHS instead
// of after it, so side effects on either side can change the target object or key.
func hasDestructuringMemberTargetOrderRisk(ctx rule.RuleContext, elem *ast.Node, filterCall unicornutil.DotMethodCall) bool {
	target := utils.SkipAssertionsAndParens(elem)
	if target == nil || !ast.IsAccessExpression(target) {
		return false
	}
	evaluator := rulectx.For(ctx)
	if hasCallbackSideEffect(ctx, evaluator, target) {
		return true
	}
	if hasCallbackSideEffect(ctx, evaluator, filterCall.Object) {
		return true
	}
	if args := filterCall.Call.Arguments(); len(args) > 1 && hasCallbackSideEffect(ctx, evaluator, args[1]) {
		return true
	}
	return false
}

func isSyntacticallySparseArray(ctx rule.RuleContext, receiver *ast.Node) bool {
	node := utils.SkipAssertionsAndParens(receiver)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindArrayLiteralExpression:
		return slices.ContainsFunc(node.Elements(), ast.IsOmittedExpression)
	case ast.KindCallExpression, ast.KindNewExpression:
		evaluator := rulectx.For(ctx)
		if !isArrayConstructorInvocation(ctx, evaluator, node) {
			return false
		}
		return arrayConstructorArgsMayBeSparse(evaluator, node.Arguments())
	}
	return false
}

func unwrapExpressionWithTypeArgs(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	return ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
}

func arrayConstructorArgsMayBeSparse(evaluator *staticeval.StaticStringEvaluator, args []*ast.Node) bool {
	var singleArg *ast.Node
	nonSpread := 0
	hasSpread := false
	for _, arg := range args {
		if ast.IsSpreadElement(arg) {
			hasSpread = true
			continue
		}
		nonSpread++
		if nonSpread >= 2 {
			return false
		}
		singleArg = arg
	}
	if nonSpread == 0 {
		return hasSpread
	}
	value, known := evaluator.EvalValueIfNoSideEffects(singleArg)
	length, numeric := value.(jsnum.Number)
	return !known || (numeric && length > 0)
}

func isArrayConstructorInvocation(ctx rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, node *ast.Node) bool {
	if chk := ctx.TypeChecker; chk != nil {
		if prog := program.FromContext(&ctx); prog != nil {
			if isDefaultLibArrayConstructorSignature(prog, chk.GetResolvedSignature(node)) {
				return true
			}
			if calleeType := chk.GetTypeAtLocation(node.Expression()); calleeType != nil {
				sigKind := checker.SignatureKindCall
				if node.Kind == ast.KindNewExpression {
					sigKind = checker.SignatureKindConstruct
				}
				if isTypeDefaultLibArrayConstructor(prog, chk, calleeType, sigKind, 0) {
					return true
				}
			}
		}
	}
	return isSyntacticGlobalArrayConstructor(ctx, evaluator, node.Expression())
}

func isDefaultLibArrayConstructorSignature(prog *program.Program, sig *checker.Signature) bool {
	if prog == nil || sig == nil {
		return false
	}
	decl := sig.Declaration()
	if decl == nil || (decl.Kind != ast.KindConstructSignature && decl.Kind != ast.KindCallSignature) {
		return false
	}
	parent := decl.Parent
	if parent == nil || parent.Kind != ast.KindInterfaceDeclaration || parent.Name() == nil || parent.Name().Text() != "ArrayConstructor" {
		return false
	}
	return prog.IsSourceFileDefaultLibrary(ast.GetSourceFileOfNode(decl))
}

func isTypeDefaultLibArrayConstructor(prog *program.Program, chk *checker.Checker, t *checker.Type, sigKind checker.SignatureKind, depth int) bool {
	if t == nil || depth >= 8 {
		return false
	}
	for _, part := range utils.UnionTypeParts(chk.GetNonNullableType(t)) {
		if part == nil || utils.IsTypeAnyType(part) || utils.IsTypeUnknownType(part) || utils.IsIntrinsicErrorType(part) {
			continue
		}
		if utils.IsTypeParameter(part) {
			if constraint := checker.Checker_getBaseConstraintOfType(chk, part); constraint != nil && constraint != part {
				if isTypeDefaultLibArrayConstructor(prog, chk, constraint, sigKind, depth+1) {
					return true
				}
			}
			continue
		}
		for _, sig := range checker.Checker_getSignaturesOfType(chk, part, sigKind) {
			if isDefaultLibArrayConstructorSignature(prog, sig) {
				return true
			}
		}
	}
	return false
}

func isSyntacticGlobalArrayConstructor(ctx rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, expr *ast.Node) bool {
	isDeclaredGlobal := func(name string) bool {
		return ctx.Globals.Access(name).IsDeclared()
	}
	callee := unwrapExpressionWithTypeArgs(expr)
	var visited map[*ast.Node]bool
	for steps := 0; steps < 16 && callee != nil; steps++ {
		if utils.IsBuiltinGlobalCallee(callee, "Array", isDeclaredGlobal) {
			return true
		}
		if !ast.IsIdentifier(callee) {
			return false
		}
		if isGlobalObjectArrayDestructuring(ctx, evaluator, callee) {
			return true
		}
		init, ok := evaluator.ResolveIdentifierInitializer(callee)
		if !ok || init == nil {
			return false
		}
		if visited == nil {
			visited = make(map[*ast.Node]bool, 4)
		}
		if visited[init] {
			return false
		}
		visited[init] = true
		callee = unwrapExpressionWithTypeArgs(init)
	}
	return false
}

func isGlobalObjectArrayDestructuring(ctx rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, ident *ast.Node) bool {
	if ident == nil || !ast.IsIdentifier(ident) || ctx.Refs == nil {
		return false
	}
	symbol := ctx.Refs.ResolveInFile(ident)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return false
	}
	decl := symbol.Declarations()[0]
	if decl == nil || decl.Kind != ast.KindBindingElement {
		return false
	}
	be := decl.AsBindingElement()
	if be == nil || be.DotDotDotToken != nil {
		return false
	}
	pattern := decl.Parent
	if pattern == nil || pattern.Kind != ast.KindObjectBindingPattern {
		return false
	}
	varDecl := pattern.Parent
	if varDecl == nil || varDecl.Kind != ast.KindVariableDeclaration || !ast.IsVarConst(varDecl) {
		return false
	}
	init := unwrapExpressionWithTypeArgs(varDecl.Initializer())
	if init == nil || !ast.IsIdentifier(init) {
		return false
	}
	switch init.Text() {
	case "globalThis", "window", "self", "global":
		if utils.IsShadowed(init, init.Text()) || !ctx.Globals.Access(init.Text()).IsDeclared() {
			return false
		}
	default:
		return false
	}
	if be.PropertyName == nil {
		return ast.IsIdentifier(be.Name()) && be.Name().Text() == "Array"
	}
	var propName string
	var ok bool
	if evaluator != nil {
		propName, ok = evaluator.EvalPropertyName(be.PropertyName)
	} else {
		propName, ok = utils.GetStaticPropertyName(be.PropertyName)
	}
	return ok && propName == "Array"
}

func bindingElementHasGetter(ctx rule.RuleContext, evaluator *staticeval.StaticStringEvaluator, elem *ast.Node) bool {
	pattern := elem.Parent
	if pattern == nil || pattern.Kind != ast.KindObjectBindingPattern {
		return false
	}
	be := elem.AsBindingElement()
	if be == nil {
		return false
	}
	if ctx.TypeChecker != nil {
		objType := ctx.TypeChecker.GetTypeAtLocation(pattern)
		if objType == nil {
			return false
		}
		if be.PropertyName != nil && be.PropertyName.Kind == ast.KindComputedPropertyName {
			return unicornutil.TypePropertyKeyHasGetter(ctx.TypeChecker, evaluator, objType, be.PropertyName.Expression())
		}
		var propName string
		var ok bool
		if be.PropertyName != nil {
			propName, ok = utils.GetStaticPropertyName(be.PropertyName)
		} else if name := be.Name(); name != nil && name.Kind == ast.KindIdentifier {
			propName, ok = name.AsIdentifier().Text, true
		}
		if !ok {
			return false
		}
		sym := ctx.TypeChecker.GetPropertyOfType(ctx.TypeChecker.GetNonNullableType(objType), propName)
		if sym == nil {
			return false
		}
		for _, decl := range sym.Declarations() {
			if decl.Kind == ast.KindGetAccessor || ast.HasSyntacticModifier(decl, ast.ModifierFlagsAccessor) {
				return true
			}
		}
		return false
	}
	var propName string
	var ok bool
	if be.PropertyName != nil {
		if evaluator != nil {
			propName, ok = evaluator.EvalPropertyName(be.PropertyName)
		} else {
			propName, ok = utils.GetStaticPropertyName(be.PropertyName)
		}
	} else if name := be.Name(); name != nil && name.Kind == ast.KindIdentifier {
		propName, ok = name.AsIdentifier().Text, true
	}
	if !ok {
		return false
	}
	var source *ast.Node
	if parent := pattern.Parent; parent != nil {
		switch parent.Kind {
		case ast.KindVariableDeclaration:
			source = parent.AsVariableDeclaration().Initializer
		case ast.KindParameter:
			source = parent.AsParameterDeclaration().Initializer
		case ast.KindBindingElement:
			source = parent.AsBindingElement().Initializer
		}
	}
	return unicornutil.ObjectLiteralPropertyHasGetter(evaluator, source, propName)
}

// isReplacementPredicateIncompatible reports whether calling replacementMethod
// ("find" or "findLast") with filterCall's callback would be rejected by
// TypeScript's type checker (for example, TypedArray#find requires a boolean
// return including through intersections and interface inheritance, whereas
// TypedArray#findLast accepts unknown, and missing/optional replacement methods
// on custom unions or pre-ES2023 libs cannot be called).
func isReplacementPredicateIncompatible(
	ctx rule.RuleContext,
	filterCall unicornutil.DotMethodCall,
	replacementMethod string,
) bool {
	chk := ctx.TypeChecker
	if chk == nil {
		return !ast.IsInJSFile(filterCall.Object) && hasUnprovenTSAssertion(ctx, filterCall.Object, false, nil, nil)
	}
	args := filterCall.Call.Arguments()
	if len(args) == 0 {
		return false
	}
	// Keep type parameters intact initially so `this`-typed callback
	// parameters (such as `(x, i, arr: this)` on `<T extends Uint8Array>`) keep `T`.
	objType := chk.GetTypeAtLocation(filterCall.Object)
	if objType == nil {
		return false
	}
	receiverType := chk.GetNonNullableType(objType)
	if receiverType == nil || utils.IsTypeUnknownType(receiverType) || utils.IsIntrinsicErrorType(receiverType) {
		return false
	}
	if utils.IsTypeAnyType(receiverType) {
		// TypeScript already evaluated the receiver (including generics,
		// defaults, overloads, named aliases, and indexed accesses) to `any`.
		// Withhold autofix when an explicit TS assertion caused that erasure.
		return !ast.IsInJSFile(filterCall.Object) && hasUnprovenTSAssertion(ctx, filterCall.Object, false, nil, nil)
	}

	// Always reject missing/optional/non-callable replacement methods (even in
	// JavaScript files with a checker), while keeping TypeScript-only callback
	// assignability checks scoped to TypeScript files.
	var cbType *checker.Type
	if !ast.IsInJSFile(filterCall.Object) {
		candidate := chk.GetTypeAtLocation(args[0])
		if candidate != nil && !utils.IsTypeAnyType(candidate) && !utils.IsTypeUnknownType(candidate) && !utils.IsIntrinsicErrorType(candidate) {
			cbType = candidate
		}
	}
	var secondArgType *checker.Type
	if cbType != nil && len(args) > 1 {
		secondArgType = chk.GetTypeAtLocation(args[1])
	}
	argCount := len(args)
	typeArgCount := len(filterCall.Call.TypeArguments())
	for _, part := range utils.UnionTypeParts(receiverType) {
		if isReplacementPartIncompatible(chk, filterCall.Call, part, cbType, secondArgType, replacementMethod, argCount, typeArgCount) {
			return true
		}
	}
	return false
}

func isReplacementPartIncompatible(
	chk *checker.Checker,
	callNode *ast.Node,
	part *checker.Type,
	cbType *checker.Type,
	secondArgType *checker.Type,
	replacementMethod string,
	argCount int,
	typeArgCount int,
) bool {
	if part == nil || utils.IsTypeFlagSet(part, checker.TypeFlagsNull|checker.TypeFlagsUndefined|checker.TypeFlagsNever) ||
		utils.IsTypeAnyType(part) || utils.IsTypeUnknownType(part) || utils.IsIntrinsicErrorType(part) {
		return false
	}
	if utils.IsTypeParameter(part) {
		constraint := checker.Checker_getBaseConstraintOfType(chk, part)
		if constraint != nil && utils.IsUnionType(constraint) {
			for _, sub := range utils.UnionTypeParts(constraint) {
				if isReplacementPartIncompatible(chk, callNode, sub, cbType, secondArgType, replacementMethod, argCount, typeArgCount) {
					return true
				}
			}
			return false
		}
	}
	prop := chk.GetPropertyOfType(part, replacementMethod)
	if prop == nil {
		// Only flag a missing replacement method if this part actually exposes a
		// potentially callable `filter` method (catches `Rows | number[]`,
		// `{ filter: Function }`, `{ filter: any }`, and pre-ES2023 `lib`).
		filterProp := chk.GetPropertyOfType(part, "filter")
		if filterProp == nil {
			return false
		}
		filterType := chk.GetTypeOfSymbolAtLocation(filterProp, callNode)
		return isPotentiallyCallableType(chk, filterType, nil)
	}
	if prop.Flags()&ast.SymbolFlagsOptional != 0 {
		return true
	}
	methodType := chk.GetTypeOfSymbolAtLocation(prop, callNode)
	if methodType == nil {
		return true
	}
	for _, member := range utils.UnionTypeParts(methodType) {
		if member == nil || utils.IsTypeFlagSet(member, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			return true
		}
	}
	sigs := utils.GetCallSignatures(chk, methodType)
	if len(sigs) == 0 {
		return true
	}
	if cbType == nil {
		return false
	}
	return !isCallbackCompatibleWithOverloads(chk, callNode, cbType, secondArgType, sigs, argCount, typeArgCount)
}

// isPotentiallyCallableType reports whether t can be invoked as a function,
// including concrete call signatures, `any`, and the global `Function` type
// (which exposes zero call signatures in TypeScript's lib declarations).
func isPotentiallyCallableType(chk *checker.Checker, t *checker.Type, visited map[*checker.Type]bool) bool {
	if t == nil {
		return false
	}
	for _, member := range utils.UnionTypeParts(t) {
		if member == nil {
			continue
		}
		if utils.IsTypeAnyType(member) || len(utils.GetCallSignatures(chk, member)) > 0 {
			return true
		}
		if visited[member] {
			continue
		}
		if visited == nil {
			visited = make(map[*checker.Type]bool)
		}
		visited[member] = true
		if utils.IsIntersectionType(member) {
			for _, sub := range member.Types() {
				if isPotentiallyCallableType(chk, sub, visited) {
					return true
				}
			}
			continue
		}
		if sym := checker.Type_symbol(member); sym != nil && sym.Name() == "Function" {
			return true
		}
		if constraint := checker.Checker_getBaseConstraintOfType(chk, member); constraint != nil && constraint != member {
			if isPotentiallyCallableType(chk, constraint, visited) {
				return true
			}
		}
		if utils.IsObjectType(member) {
			for _, base := range checker.Checker_getBaseTypes(chk, member) {
				if isPotentiallyCallableType(chk, base, visited) {
					return true
				}
			}
		}
	}
	return false
}

type unprovenAssertionVisitKey struct {
	symbol   *ast.Symbol
	asCallee bool
}

// hasUnprovenTSAssertion reports whether expr (or its call callee / local
// binding initializer chain) passes through an explicit TypeScript assertion
// (`as T` / `<T>`) whose result is not proven to be an indexed collection.
// When ctx.TypeChecker != nil, callers invoke this only after the checker has
// already resolved the receiver to `any`, so any explicit TS assertion suffices.
// When ctx.TypeChecker == nil (source-only TS), it withholds autofix unless
// syntax proves the asserted type (or callable return type) is an indexed
// collection (Array / ReadonlyArray / tuple / TypedArray).
func hasUnprovenTSAssertion(
	ctx rule.RuleContext,
	expr *ast.Node,
	asCallee bool,
	callTypeArgs []*ast.Node,
	visited map[unprovenAssertionVisitKey]bool,
) bool {
	for expr != nil {
		switch expr.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression, ast.KindSatisfiesExpression:
			expr = expr.Expression()
		case ast.KindExpressionWithTypeArguments:
			if asCallee && len(callTypeArgs) == 0 {
				callTypeArgs = expr.TypeArguments()
			}
			expr = expr.Expression()
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			typeNode := expr.Type()
			if typeNode == nil || utils.IsJSDocSyntaxNode(typeNode) {
				return false
			}
			if ctx.TypeChecker != nil {
				return true
			}
			if !asCallee {
				return !unicornutil.IsIndexedCollection(ctx, expr)
			}
			return !isSyntaxCallableReturningIndexedCollection(ctx, typeNode, callTypeArgs, nil, nil)
		case ast.KindCallExpression:
			if asCallee {
				return false
			}
			return hasUnprovenTSAssertion(ctx, expr.Expression(), true, expr.TypeArguments(), visited)
		case ast.KindConditionalExpression:
			cond := expr.AsConditionalExpression()
			return hasUnprovenTSAssertion(ctx, cond.WhenTrue, asCallee, callTypeArgs, visited) ||
				hasUnprovenTSAssertion(ctx, cond.WhenFalse, asCallee, callTypeArgs, visited)
		case ast.KindBinaryExpression:
			bin := expr.AsBinaryExpression()
			switch bin.OperatorToken.Kind {
			case ast.KindCommaToken, ast.KindEqualsToken:
				expr = bin.Right
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return hasUnprovenTSAssertion(ctx, bin.Left, asCallee, callTypeArgs, visited) ||
					hasUnprovenTSAssertion(ctx, bin.Right, asCallee, callTypeArgs, visited)
			default:
				return false
			}
		case ast.KindIdentifier:
			if ctx.Refs == nil {
				return false
			}
			symbol := ctx.Refs.ResolveInFile(expr)
			key := unprovenAssertionVisitKey{symbol: symbol, asCallee: asCallee}
			if symbol == nil || len(symbol.Declarations()) != 1 || visited[key] {
				return false
			}
			decl := symbol.Declarations()[0]
			if decl == nil || (!ast.IsVariableDeclaration(decl) && !ast.IsParameterDeclaration(decl)) {
				return false
			}
			init := decl.Initializer()
			if init == nil {
				return false
			}
			if visited == nil {
				visited = make(map[unprovenAssertionVisitKey]bool)
			}
			visited[key] = true
			return hasUnprovenTSAssertion(ctx, init, asCallee, callTypeArgs, visited)
		default:
			return false
		}
	}
	return false
}

func bindSyntaxTypeParams(
	params []*ast.Node,
	args []*ast.Node,
	outer map[*ast.Node]*ast.Node,
) map[*ast.Node]*ast.Node {
	if len(params) == 0 {
		return outer
	}
	next := make(map[*ast.Node]*ast.Node, len(outer)+len(params))
	for k, v := range outer {
		next[k] = v
	}
	for i, param := range params {
		if i < len(args) {
			next[param] = args[i]
		} else if def := param.AsTypeParameterDeclaration().DefaultType; def != nil {
			next[param] = def
		} else {
			next[param] = nil
		}
	}
	return next
}

func cloneSymbolVisited(visited map[*ast.Symbol]bool, add *ast.Symbol) map[*ast.Symbol]bool {
	next := make(map[*ast.Symbol]bool, len(visited)+1)
	for k, v := range visited {
		next[k] = v
	}
	next[add] = true
	return next
}

func resolveSyntaxTypeRef(ctx rule.RuleContext, node *ast.Node) (typeName *ast.Node, symbol *ast.Symbol) {
	if node.Kind == ast.KindTypeReference {
		if ref := node.AsTypeReferenceNode(); ref != nil {
			typeName = ref.TypeName
		}
	} else {
		typeName = node.Expression()
	}
	if typeName == nil || ctx.Refs == nil {
		return typeName, nil
	}
	return typeName, ctx.Refs.ResolveInFileWithMeaning(
		typeName, ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias,
	)
}

func isSyntaxCallableReturningIndexedCollection(
	ctx rule.RuleContext,
	node *ast.Node,
	callTypeArgs []*ast.Node,
	bindings map[*ast.Node]*ast.Node,
	visited map[*ast.Symbol]bool,
) bool {
	node = ast.SkipTypeParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionType:
		sigBindings := bindSyntaxTypeParams(node.TypeParameters(), callTypeArgs, bindings)
		return isSyntaxIndexedCollectionType(ctx, node.Type(), sigBindings, visited)
	case ast.KindUnionType:
		members := node.AsUnionTypeNode().Types.Nodes
		if len(members) == 0 {
			return false
		}
		for _, member := range members {
			if !isSyntaxCallableReturningIndexedCollection(ctx, member, callTypeArgs, bindings, visited) {
				return false
			}
		}
		return true
	case ast.KindTypeLiteral:
		found, ok := checkSyntaxCallSignatures(ctx, node.AsTypeLiteralNode().Members.Nodes, callTypeArgs, bindings, visited)
		return found && ok
	case ast.KindTypeReference, ast.KindExpressionWithTypeArguments:
		_, symbol := resolveSyntaxTypeRef(ctx, node)
		if symbol == nil {
			return false
		}
		interfaceFound := false
		for _, decl := range symbol.Declarations() {
			if decl == nil {
				continue
			}
			switch decl.Kind {
			case ast.KindTypeParameter:
				if bound, ok := bindings[decl]; ok {
					return isSyntaxCallableReturningIndexedCollection(ctx, bound, callTypeArgs, bindings, visited)
				}
			case ast.KindTypeAliasDeclaration:
				if visited[symbol] {
					continue
				}
				nextBindings := bindSyntaxTypeParams(decl.TypeParameters(), node.TypeArguments(), bindings)
				return isSyntaxCallableReturningIndexedCollection(ctx, decl.AsTypeAliasDeclaration().Type, callTypeArgs, nextBindings, cloneSymbolVisited(visited, symbol))
			case ast.KindInterfaceDeclaration:
				if visited[symbol] {
					continue
				}
				nextBindings := bindSyntaxTypeParams(decl.TypeParameters(), node.TypeArguments(), bindings)
				nextVisited := cloneSymbolVisited(visited, symbol)
				found, ok := checkSyntaxCallSignatures(ctx, decl.Members(), callTypeArgs, nextBindings, nextVisited)
				if found {
					if !ok {
						return false
					}
					interfaceFound = true
				}
				for _, base := range ast.GetHeritageElements(decl, ast.KindExtendsKeyword) {
					if isSyntaxCallableReturningIndexedCollection(ctx, base, callTypeArgs, nextBindings, nextVisited) {
						interfaceFound = true
					} else if hasAnySyntaxCallSignature(ctx, base, nextVisited) {
						return false
					}
				}
			}
		}
		return interfaceFound
	}
	return false
}

func hasAnySyntaxCallSignature(ctx rule.RuleContext, node *ast.Node, visited map[*ast.Symbol]bool) bool {
	node = ast.SkipTypeParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionType:
		return true
	case ast.KindTypeLiteral:
		for _, m := range node.AsTypeLiteralNode().Members.Nodes {
			if m != nil && m.Kind == ast.KindCallSignature {
				return true
			}
		}
	case ast.KindTypeReference, ast.KindExpressionWithTypeArguments:
		_, symbol := resolveSyntaxTypeRef(ctx, node)
		if symbol == nil || visited[symbol] {
			return false
		}
		nextVisited := cloneSymbolVisited(visited, symbol)
		for _, decl := range symbol.Declarations() {
			if decl == nil {
				continue
			}
			switch decl.Kind {
			case ast.KindTypeAliasDeclaration:
				if hasAnySyntaxCallSignature(ctx, decl.AsTypeAliasDeclaration().Type, nextVisited) {
					return true
				}
			case ast.KindInterfaceDeclaration:
				for _, m := range decl.Members() {
					if m != nil && m.Kind == ast.KindCallSignature {
						return true
					}
				}
				for _, base := range ast.GetHeritageElements(decl, ast.KindExtendsKeyword) {
					if hasAnySyntaxCallSignature(ctx, base, nextVisited) {
						return true
					}
				}
			}
		}
	}
	return false
}

func checkSyntaxCallSignatures(
	ctx rule.RuleContext,
	members []*ast.Node,
	callTypeArgs []*ast.Node,
	bindings map[*ast.Node]*ast.Node,
	visited map[*ast.Symbol]bool,
) (found bool, allIndexed bool) {
	allIndexed = true
	for _, member := range members {
		if member == nil || member.Kind != ast.KindCallSignature {
			continue
		}
		found = true
		sigBindings := bindSyntaxTypeParams(member.TypeParameters(), callTypeArgs, bindings)
		if !isSyntaxIndexedCollectionType(ctx, member.Type(), sigBindings, visited) {
			allIndexed = false
		}
	}
	return found, allIndexed
}

func isSyntaxIndexedCollectionType(
	ctx rule.RuleContext,
	node *ast.Node,
	bindings map[*ast.Node]*ast.Node,
	visited map[*ast.Symbol]bool,
) bool {
	node = ast.SkipTypeParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindTypeOperator:
		if node.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			return isSyntaxIndexedCollectionType(ctx, node.Type(), bindings, visited)
		}
	case ast.KindArrayType, ast.KindTupleType:
		return true
	case ast.KindUnionType:
		members := node.AsUnionTypeNode().Types.Nodes
		if len(members) == 0 {
			return false
		}
		for _, member := range members {
			if !isSyntaxIndexedCollectionType(ctx, member, bindings, visited) {
				return false
			}
		}
		return true
	case ast.KindTypeReference, ast.KindExpressionWithTypeArguments:
		typeName, symbol := resolveSyntaxTypeRef(ctx, node)
		if symbol == nil {
			if typeName != nil && ast.IsIdentifier(typeName) {
				name := typeName.Text()
				return name == "Array" || name == "ReadonlyArray" || unicornutil.IsTypedArrayName(name)
			}
			return false
		}
		for _, decl := range symbol.Declarations() {
			if decl == nil {
				continue
			}
			switch decl.Kind {
			case ast.KindTypeParameter:
				if bound, ok := bindings[decl]; ok {
					return isSyntaxIndexedCollectionType(ctx, bound, bindings, visited)
				}
			case ast.KindTypeAliasDeclaration:
				if visited[symbol] {
					continue
				}
				nextBindings := bindSyntaxTypeParams(decl.TypeParameters(), node.TypeArguments(), bindings)
				return isSyntaxIndexedCollectionType(ctx, decl.AsTypeAliasDeclaration().Type, nextBindings, cloneSymbolVisited(visited, symbol))
			case ast.KindInterfaceDeclaration:
				if visited[symbol] {
					continue
				}
				nextBindings := bindSyntaxTypeParams(decl.TypeParameters(), node.TypeArguments(), bindings)
				nextVisited := cloneSymbolVisited(visited, symbol)
				for _, base := range ast.GetHeritageElements(decl, ast.KindExtendsKeyword) {
					if isSyntaxIndexedCollectionType(ctx, base, nextBindings, nextVisited) {
						return true
					}
				}
			}
		}
	}
	return false
}

func isCallbackCompatibleWithOverloads(
	chk *checker.Checker,
	callNode *ast.Node,
	cbType *checker.Type,
	secondArgType *checker.Type,
	sigs []*checker.Signature,
	argCount int,
	typeArgCount int,
) bool {
	// Unlike `any`, `unknown` is NOT assignable to narrower parameter types
	// (such as `ctx: number`), so keep `unknown` arguments checked.
	checkSecondArg := argCount > 1 && secondArgType != nil &&
		!utils.IsTypeAnyType(secondArgType) &&
		!utils.IsIntrinsicErrorType(secondArgType)

	for _, sig := range sigs {
		if !signatureAcceptsArgCount(chk, callNode, sig, argCount) || len(sig.Parameters()) == 0 {
			continue
		}
		if typeArgCount > 0 && len(sig.TypeParameters()) < typeArgCount {
			continue
		}
		if checkSecondArg {
			secondParamType, ok := signatureParamTypeAt(chk, callNode, sig, 1)
			if !ok {
				continue
			}
			if secondParamType != nil && !utils.IsTypeAnyType(secondParamType) && !utils.IsTypeUnknownType(secondParamType) &&
				!chk.IsTypeAssignableTo(secondArgType, secondParamType) {
				continue
			}
		}
		predParamType, ok := signatureParamTypeAt(chk, callNode, sig, 0)
		if !ok {
			continue
		}
		if predParamType == nil || utils.IsTypeAnyType(predParamType) || utils.IsTypeUnknownType(predParamType) {
			return true
		}
		if chk.IsTypeAssignableTo(cbType, predParamType) {
			return true
		}
		// An explicit type argument (`values.filter<S>(...)`) targets a generic
		// overload such as `find<S extends T>(predicate: (v: T) => v is S)`.
		// Because `S` is not instantiated here, check return-type and predicate kind compatibility.
		if typeArgCount > 0 && len(sig.TypeParameters()) > 0 && isCallbackReturnCompatible(chk, cbType, predParamType) {
			return true
		}
	}
	return false
}

func signatureAcceptsArgCount(chk *checker.Checker, callNode *ast.Node, sig *checker.Signature, argCount int) bool {
	if argCount < checker.Checker_getMinArgumentCount(chk, sig) {
		return false
	}
	params := sig.Parameters()
	if !sig.HasRestParameter() {
		return argCount <= len(params)
	}
	if len(params) == 0 {
		return false
	}
	last := len(params) - 1
	restType := chk.GetTypeOfSymbolAtLocation(params[last], callNode)
	if restType == nil || utils.IsTypeAnyType(restType) || utils.IsTypeUnknownType(restType) || chk.IsArrayType(restType) {
		return true
	}
	if checker.IsTupleType(restType) {
		tuple := restType.TargetTupleType()
		combined := checker.TupleType_combinedFlags(tuple)
		if combined&checker.ElementFlagsVariadic != 0 {
			return false
		}
		if argCount < last+checker.TupleType_minLength(tuple) {
			return false
		}
		if combined&checker.ElementFlagsVariable == 0 {
			return argCount <= last+len(tuple.ElementFlags())
		}
		return true
	}
	// Union, generic/type-parameter, intersection, or other non-array rest
	// parameters carry arity or positional constraints we cannot verify here.
	return false
}

func signatureParamTypeAt(chk *checker.Checker, callNode *ast.Node, sig *checker.Signature, index int) (*checker.Type, bool) {
	params := sig.Parameters()
	if len(params) == 0 {
		return nil, false
	}
	last := len(params) - 1
	if sig.HasRestParameter() && index >= last {
		restType := chk.GetTypeOfSymbolAtLocation(params[last], callNode)
		if restType == nil || utils.IsTypeAnyType(restType) || utils.IsTypeUnknownType(restType) {
			return restType, true
		}
		if utils.IsUnionType(restType) {
			return nil, false
		}
		if checker.IsTupleType(restType) {
			slot := tupleSlotTypeAt(chk, restType, index-last)
			return slot, slot != nil
		}
		return checker.Checker_getIndexTypeOfType(chk, restType, chk.GetNumberType()), true
	}
	if index >= len(params) {
		return nil, false
	}
	return chk.GetTypeOfSymbolAtLocation(params[index], callNode), true
}

func tupleSlotTypeAt(chk *checker.Checker, restType *checker.Type, offset int) *checker.Type {
	tuple := restType.TargetTupleType()
	flags := tuple.ElementFlags()
	typeArgs := chk.GetTypeArguments(restType)
	for i := 0; i < len(flags) && i < len(typeArgs); i++ {
		if flags[i]&checker.ElementFlagsFixed != 0 {
			if i == offset {
				return typeArgs[i]
			}
			continue
		}
		if flags[i]&checker.ElementFlagsRest != 0 {
			// A rest element (`...T[]`) covers every position at or after `i`
			// unless followed by further fixed/variadic tail elements.
			if i == len(flags)-1 {
				return typeArgs[i]
			}
			return nil
		}
		// Variadic (`...T`) makes subsequent offsets indeterminate.
		return nil
	}
	return nil
}

func isCallbackReturnCompatible(chk *checker.Checker, cbType, predParamType *checker.Type) bool {
	cbSigs := utils.GetCallSignatures(chk, cbType)
	predSigs := utils.GetCallSignatures(chk, predParamType)
	if len(cbSigs) == 0 || len(predSigs) == 0 {
		return false
	}
	for _, predSig := range predSigs {
		predRet := chk.GetReturnTypeOfSignature(predSig)
		needsPredicate := chk.GetTypePredicateOfSignature(predSig) != nil
		allMatch := true
		for _, cbSig := range cbSigs {
			if needsPredicate && chk.GetTypePredicateOfSignature(cbSig) == nil {
				allMatch = false
				break
			}
			cbRet := chk.GetReturnTypeOfSignature(cbSig)
			if predRet != nil && cbRet != nil && !chk.IsTypeAssignableTo(cbRet, predRet) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true
		}
	}
	return false
}

func outermostParenthesizedOrJSDoc(node *ast.Node) *ast.Node {
	outer := node
	for outer.Parent != nil &&
		(ast.IsParenthesizedExpression(outer.Parent) || utils.IsJSDocTypeCastWrapper(outer.Parent)) &&
		outer.Parent.Expression() == outer {
		outer = outer.Parent
	}
	return outer
}

func hasCommentAfterFilterCall(ctx rule.RuleContext, filterCall, outerNode *ast.Node) bool {
	comments := ctx.Comments.All()
	if len(comments) == 0 {
		return false
	}
	filterEnd := outermostParenthesizedOrJSDoc(filterCall).End()
	return utils.HasCommentInSpan(comments, filterEnd, outerNode.End())
}

func removeMemberExpressionPropertyFix(accessNode *ast.Node) rule.RuleFix {
	return rule.RuleFixRemoveRange(core.NewTextRange(accessNode.Expression().End(), accessNode.End()))
}

func buildVarDeclDestructuringFixes(
	ctx rule.RuleContext,
	varDecl, pattern, bindingElem *ast.Node,
	checkComments bool,
) ([]rule.RuleFix, bool) {
	if bindingElem.AsBindingElement().Initializer != nil || utils.ESTreeType(varDecl) != nil {
		return nil, false
	}
	patternRange := utils.TrimNodeTextRange(ctx.SourceFile, pattern)
	if checkComments {
		if comments := ctx.Comments.All(); len(comments) > 0 &&
			utils.HasCommentInSpan(comments, patternRange.Pos(), patternRange.End()) {
			return nil, false
		}
	}
	elemName := bindingElem.AsBindingElement().Name()
	elemRange := utils.TrimNodeTextRange(ctx.SourceFile, elemName)

	fixes := make([]rule.RuleFix, 0, 4)
	if elemName.Kind == ast.KindIdentifier {
		fixes = append(fixes, unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, pattern)...)
	}
	// Remove `[` and `]` (including any trailing comma/whitespace) instead of
	// replacing the whole pattern so inner edits inside nested expressions never overlap.
	fixes = append(fixes,
		rule.RuleFixRemoveRange(core.NewTextRange(patternRange.Pos(), elemRange.Pos())),
		rule.RuleFixRemoveRange(core.NewTextRange(elemRange.End(), patternRange.End())),
	)
	return fixes, true
}

func buildAssignmentDestructuringFixes(
	ctx rule.RuleContext,
	assignNode, leftPattern, elem *ast.Node,
	checkComments bool,
) ([]rule.RuleFix, bool) {
	if isAssignmentDefault(elem) {
		return nil, false
	}
	patternRange := utils.TrimNodeTextRange(ctx.SourceFile, leftPattern)
	if checkComments {
		if comments := ctx.Comments.All(); len(comments) > 0 &&
			utils.HasCommentInSpan(comments, patternRange.Pos(), patternRange.End()) {
			return nil, false
		}
	}
	elemRange := utils.TrimNodeTextRange(ctx.SourceFile, elem)

	fixes := make([]rule.RuleFix, 0, 4)
	if ast.IsAssertionExpression(elem) || elem.Kind == ast.KindSatisfiesExpression {
		// `[first as T] = ...`, `[first satisfies T] = ...`, and `[<T>first] = ...`
		// require parentheses around the assignment target once `[` / `]` are removed.
		fixes = append(fixes,
			rule.RuleFixReplaceRange(core.NewTextRange(patternRange.Pos(), elemRange.Pos()), "("),
			rule.RuleFixReplaceRange(core.NewTextRange(elemRange.End(), patternRange.End()), ")"),
		)
		return fixes, true
	}
	needsParens := (elem.Kind == ast.KindObjectLiteralExpression || unicornutil.StartsWithDeclarationLikeToken(ctx.SourceFile, elem)) &&
		outermostParenthesizedOrJSDoc(assignNode) == assignNode
	if needsParens {
		fixes = append(fixes,
			rule.RuleFixInsertBefore(ctx.SourceFile, assignNode, "("),
			rule.RuleFixInsertAfter(assignNode, ")"),
		)
	} else if source := ctx.SourceFile.Text(); elemRange.Pos() < len(source) &&
		source[elemRange.Pos()] != '[' && source[elemRange.Pos()] != '(' {
		// Prevent `else[foo] = ...` / `do[this.x] = ...` from merging into the preceding keyword.
		fixes = append(fixes, unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, leftPattern)...)
	}
	fixes = append(fixes,
		rule.RuleFixRemoveRange(core.NewTextRange(patternRange.Pos(), elemRange.Pos())),
		rule.RuleFixRemoveRange(core.NewTextRange(elemRange.End(), patternRange.End())),
	)
	return fixes, true
}

type destructuringUse struct {
	node    *ast.Node
	pattern *ast.Node
	elem    *ast.Node
}

func buildVariableFixes(
	ctx rule.RuleContext,
	varDecl *ast.Node,
	filterCall unicornutil.DotMethodCall,
	refs []*ast.Node,
) []rule.RuleFix {
	zeroIndexNodes := make([]*ast.Node, 0, len(refs))
	var destructuringUses []destructuringUse
	for _, ref := range refs {
		if access := accessingZeroIndexParent(ctx.SourceFile, ref); access != nil {
			zeroIndexNodes = append(zeroIndexNodes, access)
			continue
		}
		destructuring := destructuringFirstElementParent(ref)
		if destructuring == nil {
			return nil
		}
		switch destructuring.Kind {
		case ast.KindVariableDeclaration:
			pattern := destructuring.AsVariableDeclaration().Name()
			elem, ok := singleArrayBindingElement(pattern)
			if !ok || elem.AsBindingElement().Initializer != nil || utils.ESTreeType(destructuring) != nil {
				return nil
			}
			destructuringUses = append(destructuringUses, destructuringUse{node: destructuring, pattern: pattern, elem: elem})
		case ast.KindBinaryExpression:
			left := destructuring.AsBinaryExpression().Left
			elem, ok := singleArrayLiteralTarget(left)
			if !ok || isAssignmentDefault(elem) {
				return nil
			}
			destructuringUses = append(destructuringUses, destructuringUse{node: destructuring, pattern: left, elem: elem})
		}
	}

	if comments := ctx.Comments.All(); len(comments) > 0 {
		for _, access := range zeroIndexNodes {
			r := utils.TrimNodeTextRange(ctx.SourceFile, access)
			if utils.HasCommentInSpan(comments, r.Pos(), r.End()) {
				return nil
			}
		}
		for _, use := range destructuringUses {
			r := utils.TrimNodeTextRange(ctx.SourceFile, use.node)
			if utils.HasCommentInSpan(comments, r.Pos(), r.End()) {
				return nil
			}
		}
	}

	fixes := make([]rule.RuleFix, 0, 1+len(refs)+len(zeroIndexNodes)+len(destructuringUses)*3+3)
	fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, filterCall.Property, "find"))

	idNode := varDecl.AsVariableDeclaration().Name()
	origName := idNode.AsIdentifier().Text
	if singularName := singular(origName); singularName != "" {
		if renamed := availableVariableName(ctx, varDecl, singularName); renamed != "" {
			fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, idNode, renamed))
			for _, ref := range refs {
				fixes = append(fixes, rule.RuleFixReplace(ctx.SourceFile, ref, renamed))
			}
			// Extend fix range across the file so concurrent renames settle in separate passes.
			fileEnd := ctx.SourceFile.End()
			fixes = append(fixes,
				rule.RuleFixReplaceRange(core.NewTextRange(0, 0), ""),
				rule.RuleFixReplaceRange(core.NewTextRange(fileEnd, fileEnd), ""),
			)
		}
	}

	for _, access := range zeroIndexNodes {
		fixes = append(fixes, removeMemberExpressionPropertyFix(access))
		// Removing `[0]` exposes a bare identifier directly before `in`/`instanceof`/`as`/`satisfies`.
		// Skip when parenthesized so `return(items[0])` stays `return(item)`.
		if access.Expression().Kind == ast.KindIdentifier && outermostParenthesizedOrJSDoc(access) == access {
			fixes = append(fixes, unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, access)...)
		}
	}
	for _, use := range destructuringUses {
		var (
			destructuringFixes []rule.RuleFix
			ok                 bool
		)
		switch use.node.Kind {
		case ast.KindVariableDeclaration:
			destructuringFixes, ok = buildVarDeclDestructuringFixes(ctx, use.node, use.pattern, use.elem, false)
		case ast.KindBinaryExpression:
			destructuringFixes, ok = buildAssignmentDestructuringFixes(ctx, use.node, use.pattern, use.elem, false)
		}
		if !ok {
			return nil
		}
		fixes = append(fixes, destructuringFixes...)
	}

	return fixes
}

func singular(name string) string {
	result := inflection.Singular(name)
	if result == "" || result == name {
		return ""
	}
	return result
}

type scopeChildrenKey struct{}

func availableVariableName(ctx rule.RuleContext, varDecl *ast.Node, candidate string) string {
	if !isValidVariableName(candidate) {
		candidate += "_"
		if !isValidVariableName(candidate) {
			return ""
		}
	}

	isScript := !ast.IsExternalModule(ctx.SourceFile)
	// Fast path: when candidate is neither a global/ambient/TS-type/JSX binding
	// nor present anywhere in the file, skip building the full scope graph.
	if !isGlobalOrAmbientCollision(ctx, varDecl, isScript, candidate) &&
		!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, candidate) {
		return candidate
	}

	manager := scopeanalysis.References(ctx, nil)
	declScope := findVariableDeclScope(manager, varDecl)
	if declScope == nil {
		return ""
	}
	children := rule.CachedByFile(ctx, scopeChildrenKey{}, func() map[*scope.Scope][]*scope.Scope {
		byParent := make(map[*scope.Scope][]*scope.Scope)
		for _, current := range manager.Scopes {
			if current.Parent != nil {
				byParent[current.Parent] = append(byParent[current.Parent], current)
			}
		}
		return byParent
	})

	isGlobalScriptScope := isScript && declScope.Kind == scope.KindGlobal
	base := candidate
	var collidingSubtree map[string]bool

	for {
		if !isGlobalOrAmbientCollision(ctx, varDecl, isGlobalScriptScope, candidate) &&
			!hasEnclosingDeclaration(declScope.Parent, candidate) {
			if collidingSubtree != nil {
				if !collidingSubtree[candidate] {
					return candidate
				}
			} else if !isNameUsedInSubtree(declScope, children, candidate) {
				return candidate
			} else {
				// On first subtree collision, collect all `base + "_*"` names in one pass.
				collidingSubtree = collectPrefixNamesInSubtree(declScope, children, base)
			}
		}
		candidate += "_"
	}
}

func isGlobalOrAmbientCollision(ctx rule.RuleContext, varDecl *ast.Node, isGlobalScriptScope bool, candidate string) bool {
	if ctx.Globals.Access(candidate).IsDeclared() {
		return true
	}
	if !ast.IsInJSFile(varDecl) && typeglobals.IsDefaultTypeScriptTypeGlobal(candidate) {
		return true
	}
	if isImplicitJSXName(ctx, candidate) {
		return true
	}
	if isGlobalScriptScope && ctx.TypeChecker != nil &&
		ctx.TypeChecker.ResolveName(candidate, nil, ast.SymbolFlagsValue|ast.SymbolFlagsType|ast.SymbolFlagsNamespace, false) != nil {
		return true
	}
	return false
}

func isImplicitJSXName(ctx rule.RuleContext, candidate string) bool {
	if ctx.SourceFile == nil ||
		ctx.SourceFile.LanguageVariant != core.LanguageVariantJSX ||
		ctx.SourceFile.AsNode().SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return false
	}
	jsx := scopeanalysis.JSXRuntimeFor(ctx)
	if jsx.Automatic {
		return false
	}
	return (jsx.Factory != "" && candidate == jsx.Factory) ||
		(jsx.Fragment != "" && candidate == jsx.Fragment)
}

func findVariableDeclScope(manager *scope.Manager, varDecl *ast.Node) *scope.Scope {
	name := varDecl.AsVariableDeclaration().Name().AsIdentifier().Text
	for current := manager.Acquire(varDecl); current != nil; current = current.Parent {
		for _, v := range current.Declarations(name) {
			if v.DefNode == varDecl {
				return current
			}
		}
	}
	return nil
}

func isNameUsedInSubtree(root *scope.Scope, children map[*scope.Scope][]*scope.Scope, candidate string) bool {
	if len(root.Declarations(candidate)) > 0 {
		return true
	}
	for _, ref := range root.References {
		if ref.Resolved() == nil && !ref.IsImplicitBinding() && ref.Identifier.Text() == candidate {
			return true
		}
	}
	for _, child := range children[root] {
		if isNameUsedInSubtree(child, children, candidate) {
			return true
		}
	}
	return false
}

func collectPrefixNamesInSubtree(root *scope.Scope, children map[*scope.Scope][]*scope.Scope, base string) map[string]bool {
	used := make(map[string]bool)
	var walk func(*scope.Scope)
	walk = func(current *scope.Scope) {
		for name := range current.ByName {
			if isSuffixedVariant(name, base) {
				used[name] = true
			}
		}
		for _, ref := range current.References {
			if ref.Resolved() == nil && !ref.IsImplicitBinding() {
				if name := ref.Identifier.Text(); isSuffixedVariant(name, base) {
					used[name] = true
				}
			}
		}
		for _, child := range children[current] {
			walk(child)
		}
	}
	walk(root)
	return used
}

func isSuffixedVariant(name, base string) bool {
	if !strings.HasPrefix(name, base) {
		return false
	}
	for i := len(base); i < len(name); i++ {
		if name[i] != '_' {
			return false
		}
	}
	return true
}

func hasEnclosingDeclaration(enclosing *scope.Scope, name string) bool {
	for current := enclosing; current != nil; current = current.Parent {
		if len(current.Declarations(name)) > 0 {
			return true
		}
	}
	return false
}

func isValidVariableName(name string) bool {
	if !scanner.IsIdentifierText(name, core.LanguageVariantStandard) {
		return false
	}
	token := scanner.StringToToken(name)
	if token >= ast.KindFirstKeyword && token <= ast.KindLastFutureReservedWord {
		return false
	}
	// Unicorn reserves strict-mode bindings, global properties, and these
	// TypeScript contextual keywords when generating variable names.
	switch name {
	case "await", "arguments", "eval", "globalThis", "Infinity", "NaN", "undefined",
		"as", "any", "boolean", "constructor", "declare", "get", "module",
		"require", "number", "set", "string", "symbol", "type", "from", "of":
		return false
	}
	return true
}
