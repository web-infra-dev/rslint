// Ported from eslint-plugin-unicorn v77.0.0; see LICENSE.
// cspell:ignore callbag
package no_for_each

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

const (
	messageIDError      = "no-for-each/error"
	messageIDSuggestion = "no-for-each/suggestion"
)

var messageError = rule.RuleMessage{
	Id:          messageIDError,
	Description: "Use `for…of` instead of `.forEach(…)`.",
}

var messageSuggestion = rule.RuleMessage{
	Id:          messageIDSuggestion,
	Description: "Switch to `for…of`.",
}

var ignoredObjects = []string{
	"React.Children",
	"Children",
	"R",
	"pIteration",
	"Effect",
}

var NoForEachRule = rule.Rule{
	Name:   "unicorn/no-for-each",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifierInContext(ctx, "forEach") {
			return nil
		}
		var (
			calls  []unicornutil.DotMethodCall
			scopes *scope.Manager
		)
		getScopes := func() *scope.Manager {
			if scopes == nil {
				scopes = scopeanalysis.References(ctx, collectAllCallbackScopeNames(calls))
			}
			return scopes
		}

		reportCall := func(call unicornutil.DotMethodCall) {
			if !ctx.WantsEdits() {
				ctx.ReportNode(call.Property, messageError)
				return
			}
			if !ast.IsOptionalChainRoot(call.Callee) {
				ctx.ReportNodeWithDeferredFixes(call.Property, messageError, func() []rule.RuleFix {
					return buildFixes(ctx, call, getScopes)
				})
				return
			}
			var (
				checked       bool
				hasSideEffect bool
			)
			checkSideEffect := func() bool {
				if !checked {
					checked = true
					hasSideEffect = rulectx.For(ctx).HasSideEffect(call.Object, false)
				}
				return hasSideEffect
			}
			ctx.ReportNodeWithDeferredFixesAndSuggestions(
				call.Property,
				messageError,
				func() []rule.RuleFix {
					if checkSideEffect() {
						return nil
					}
					return buildFixes(ctx, call, getScopes)
				},
				func() []rule.RuleSuggestion {
					if !checkSideEffect() {
						return nil
					}
					fixes := buildFixes(ctx, call, getScopes)
					if len(fixes) == 0 {
						return nil
					}
					return []rule.RuleSuggestion{{Message: messageSuggestion, FixesArr: fixes}}
				},
			)
		}

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
					Method:              "forEach",
					AllowOptionalCall:   true,
					AllowOptionalMember: true,
				})
				if !ok || isIgnoredObject(call.Object) ||
					isStrictCallbagBasicsNamespace(ctx, call.Object) ||
					unicornutil.ShouldSkipKnownNonArrayReceiver(ctx, call.Object) {
					return
				}
				calls = append(calls, call)
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				for _, call := range calls {
					reportCall(call)
				}
			},
		}
	},
}

func isIgnoredObject(node *ast.Node) bool {
	for _, object := range ignoredObjects {
		if unicornutil.NodeMatchesPath(node, object) {
			return true
		}
	}
	return false
}

func isStrictCallbagBasicsNamespace(ctx rule.RuleContext, node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || !ast.IsIdentifier(node) || ctx.Refs == nil {
		return false
	}
	symbol := ctx.Refs.ResolveInFile(node)
	if symbol == nil {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if declaration == nil || declaration.Kind != ast.KindNamespaceImport ||
			declaration.Parent == nil || declaration.Parent.Parent == nil ||
			declaration.Parent.Parent.Kind != ast.KindImportDeclaration {
			continue
		}
		importDeclaration := declaration.Parent.Parent.AsImportDeclaration()
		if importDeclaration.ModuleSpecifier != nil &&
			ast.IsStringLiteral(importDeclaration.ModuleSpecifier) &&
			importDeclaration.ModuleSpecifier.Text() == "strict-callbag-basics" {
			return true
		}
	}
	return false
}

func buildFixes(ctx rule.RuleContext, call unicornutil.DotMethodCall, getScopes func() *scope.Manager) []rule.RuleFix {
	if !unicornutil.IsArray(ctx, call.Object) {
		return nil
	}
	// Optional calls (`array.forEach?.(fn)`) do not have an equivalent direct
	// `for…of` rewrite. Optional member access is handled below.
	if ast.IsOptionalChainRoot(call.Call) || len(call.Call.Arguments()) != 1 {
		return nil
	}

	callback := utils.ESTreeRuntimeExpression(call.Call.Arguments()[0])
	if callback == nil || (!ast.IsArrowFunction(callback) && !ast.IsFunctionExpression(callback)) ||
		ast.HasSyntacticModifier(callback, ast.ModifierFlagsAsync) {
		return nil
	}
	if ast.IsFunctionExpression(callback) {
		function := callback.AsFunctionExpression()
		if function.AsteriskToken != nil {
			return nil
		}
	}

	parameters := callback.Parameters()
	if len(parameters) < 1 || len(parameters) > 2 {
		return nil
	}
	for index, parameter := range parameters {
		if parameter == nil || parameter.Kind != ast.KindParameter {
			return nil
		}
		data := parameter.AsParameterDeclaration()
		if data == nil || data.DotDotDotToken != nil || data.Type != nil ||
			(index == 0 && len(parameters) == 1 && data.Initializer != nil) ||
			(index == 1 && (data.Initializer != nil || !ast.IsIdentifier(data.Name()))) {
			return nil
		}
	}

	outerCall := outermostRuntimeParentheses(call.Call)
	ancestor := outerCall.Parent
	arrowBody := false
	var replaceRange = utils.TrimNodeTextRange(ctx.SourceFile, outerCall)
	var statement *ast.Node
	spacingNode := ancestor
	if ancestor != nil && ast.IsExpressionStatement(ancestor) {
		statement = ancestor
		replaceRange = utils.TrimNodeTextRange(ctx.SourceFile, ancestor)
	} else if ancestor != nil && ast.IsArrowFunction(ancestor) &&
		ancestor.AsArrowFunction().Body == outerCall {
		arrowBody = true
	} else {
		return nil
	}

	body := functionBody(callback)
	if body == nil {
		return nil
	}
	returns, returnsSafe := callbackReturnStatements(callback, body)
	if !returnsSafe || hasUnsafeCallbackSemantics(callback, body) {
		return nil
	}
	for _, parameter := range parameters {
		if hasUnsafeCallbackSemantics(callback, parameter) {
			return nil
		}
	}
	scopes := getScopes()
	callbackScope := scopes.Acquire(callback)
	callScope := scopes.Acquire(call.Call)
	if !parameterExpressionsSafe(parameters, scopes) ||
		isNamedFunctionSelfUsed(callback, scopes) ||
		!parametersSafeForFix(call.Call, callbackScope, callScope, parameters, scopes) {
		return nil
	}

	loop, ok := buildLoopText(ctx, call, parameters, body, returns, statement, callbackScope, scopes)
	if !ok {
		return nil
	}
	// Preserve trivia outside the copied body while removing the callback,
	// call, and expression-statement closing tokens.
	bodyRange := utils.TrimNodeTextRange(ctx.SourceFile, body)
	if ctx.Comments.HasInRange(replaceRange.Pos(), bodyRange.Pos()) {
		return nil
	}
	if ctx.Comments.HasInRange(bodyRange.End(), replaceRange.End()) {
		tail := ctx.SourceFile.Text()[bodyRange.End():replaceRange.End()]
		tokens := utils.TokensOfNode(ctx.SourceFile, outerCall)
		for index := len(tokens) - 1; index >= 0; index-- {
			token := tokens[index]
			if token.Start >= bodyRange.End() && token.End <= replaceRange.End() {
				if token.Kind != ast.KindCloseParenToken && token.Kind != ast.KindCommaToken {
					return nil
				}
				start, end := token.Start-bodyRange.End(), token.End-bodyRange.End()
				tail = tail[:start] + tail[end:]
			}
		}
		if statement != nil {
			if last, ok := utils.TokenBeforePosition(ctx.SourceFile, replaceRange.End()); ok && last.Kind == ast.KindSemicolonToken {
				if body.Kind == ast.KindBlock {
					tail = strings.TrimSuffix(tail, ";")
				} else {
					loop = strings.TrimSuffix(loop, ";")
				}
			}
		}
		loop += tail
	}
	if arrowBody {
		loop = "{ " + loop + " }"
	}

	fixes := []rule.RuleFix{rule.RuleFixReplaceRange(replaceRange, loop)}
	return append(fixes, unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, spacingNode)...)
}

func outermostRuntimeParentheses(node *ast.Node) *ast.Node {
	outer := utils.OutermostParenthesizedExpression(node)
	for outer != nil && outer.Parent != nil && utils.IsJSDocTypeCastWrapper(outer.Parent) {
		outer = utils.OutermostParenthesizedExpression(outer.Parent)
	}
	return outer
}

func functionBody(function *ast.Node) *ast.Node {
	switch function.Kind {
	case ast.KindArrowFunction:
		return function.AsArrowFunction().Body
	case ast.KindFunctionExpression:
		return function.AsFunctionExpression().Body
	}
	return nil
}

func hasUnsafeCallbackSemantics(callback, body *ast.Node) bool {
	unsafe := false
	var walk func(*ast.Node)
	walk = func(node *ast.Node) {
		if node == nil || unsafe {
			return
		}
		// Arrow functions capture the callback function's `this` and
		// `arguments`; ordinary nested functions create their own bindings.
		if node != callback && ast.IsFunctionLike(node) && !ast.IsArrowFunction(node) {
			if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
				walk(name.AsComputedPropertyName().Expression)
			}
			return
		}
		if ast.IsFunctionExpression(callback) {
			if node.Kind == ast.KindThisKeyword || node.Kind == ast.KindMetaProperty ||
				(ast.IsIdentifier(node) && node.Text() == "arguments" && !utils.IsNonReferenceIdentifier(node)) {
				unsafe = true
				return
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return unsafe
		})
	}
	walk(body)
	return unsafe
}

func collectAllCallbackScopeNames(calls []unicornutil.DotMethodCall) map[string]struct{} {
	names := make(map[string]struct{})
	for _, call := range calls {
		if len(call.Call.Arguments()) != 1 {
			continue
		}
		callback := utils.ESTreeRuntimeExpression(call.Call.Arguments()[0])
		if callback == nil || (!ast.IsArrowFunction(callback) && !ast.IsFunctionExpression(callback)) {
			continue
		}
		parameters := callback.Parameters()
		if len(parameters) < 1 || len(parameters) > 2 {
			continue
		}
		for _, parameter := range parameters {
			if parameter == nil || parameter.Kind != ast.KindParameter {
				continue
			}
			utils.CollectBindingNames(parameter.Name(), func(_ *ast.Node, name string) {
				names[name] = struct{}{}
			})
		}
		if ast.IsFunctionExpression(callback) && callback.Name() != nil && ast.IsIdentifier(callback.Name()) {
			names[callback.Name().Text()] = struct{}{}
		}
	}
	return names
}

func parameterExpressionsSafe(parameters []*ast.Node, manager *scope.Manager) bool {
	if len(parameters) != 2 {
		return true
	}
	indexName := parameters[1].Name().Text()
	// entries() initializes the index before the element binding. A reference
	// to the index from the first parameter would change its original TDZ.
	for _, reference := range manager.References {
		if reference.Identifier.Text() != indexName ||
			reference.Identifier.Pos() < parameters[0].Pos() || reference.Identifier.End() > parameters[0].End() {
			continue
		}
		for _, declaration := range reference.Declarations {
			if declaration.Kind == scope.DefParameter && declaration.DefNode == parameters[1] {
				return false
			}
		}
	}
	return true
}

func callbackReturnStatements(callback, body *ast.Node) ([]*ast.Node, bool) {
	if body == nil {
		return nil, false
	}
	var returns []*ast.Node
	safe := true
	var walk func(*ast.Node)
	walk = func(node *ast.Node) {
		if node == nil || !safe {
			return
		}
		if node != callback && ast.IsFunctionLike(node) {
			return
		}
		if node.Kind == ast.KindReturnStatement {
			for ancestor := node.Parent; ancestor != nil && ancestor != callback; ancestor = ancestor.Parent {
				switch ancestor.Kind {
				case ast.KindWhileStatement, ast.KindDoStatement, ast.KindForStatement,
					ast.KindForInStatement, ast.KindForOfStatement:
					safe = false
					return
				}
			}
			returns = append(returns, node)
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return !safe
		})
	}
	walk(body)
	return returns, safe
}

func isNamedFunctionSelfUsed(callback *ast.Node, manager *scope.Manager) bool {
	if !ast.IsFunctionExpression(callback) || callback.Name() == nil ||
		!ast.IsIdentifier(callback.Name()) || manager == nil {
		return false
	}
	name := callback.Name().Text()
	for _, reference := range manager.References {
		if reference.Identifier.Text() != name {
			continue
		}
		for _, declaration := range reference.Declarations {
			if declaration.Kind == scope.DefFnExprName && declaration.DefNode == callback {
				return true
			}
		}
	}
	return false
}

func parametersSafeForFix(
	call *ast.Node,
	callbackScope, callScope *scope.Scope,
	parameters []*ast.Node,
	manager *scope.Manager,
) bool {
	if callbackScope == nil || callbackScope.Kind != scope.KindFunction ||
		callbackScope.Block == nil || manager == nil || callScope == nil {
		return false
	}

	// sourceCode.getDeclaredVariables(callback) returns one Variable per name,
	// with every declaration in that function scope collected in `defs`.
	// Moving the callback parameter into a for-of binding is unsafe whenever
	// any of those variables has merged/repeated definitions (notably a sloppy
	// mode `var` redeclaration of a parameter). A callback-local `var` is also
	// unsafe: removing the function boundary hoists it into the surrounding
	// scope, where it can conflict with lexical declarations or leak state.
	for _, v := range callbackScope.Vars {
		if len(callbackScope.Declarations(v.Name)) != 1 {
			return false
		}
		if v.Kind == scope.DefVariable {
			declarationList := ast.FindAncestorKind(v.DefNode, ast.KindVariableDeclarationList)
			if declarationList != nil && utils.IsVarKeyword(declarationList) {
				return false
			}
		}
	}

	parameterNames := map[string]struct{}{}
	for _, parameter := range parameters {
		utils.CollectBindingNames(parameter.Name(), func(_ *ast.Node, name string) {
			if _, exists := parameterNames[name]; exists {
				return
			}
			parameterNames[name] = struct{}{}
		})
	}
	for name := range parameterNames {
		declarations := callbackScope.Declarations(name)
		if len(declarations) != 1 || declarations[0].Kind != scope.DefParameter {
			return false
		}
	}

	references := make(map[*ast.Node]*scope.Reference)
	for _, reference := range manager.References {
		if _, conflicts := parameterNames[reference.Identifier.Text()]; conflicts {
			references[reference.Identifier] = reference
		}
	}

	unsafe := false
	var walk func(*ast.Node)
	walk = func(node *ast.Node) {
		if node == nil || unsafe {
			return
		}
		if ast.IsIdentifier(node) && !utils.IsNonReferenceIdentifier(node) {
			if _, conflicts := parameterNames[node.Text()]; conflicts {
				reference := references[node]
				if reference == nil || len(reference.Declarations) == 0 {
					unsafe = true
					return
				}
				resolvedScope := reference.Declarations[0].Scope
				if resolvedScope == callScope || isScopeAncestor(resolvedScope, callScope) {
					unsafe = true
					return
				}
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return unsafe
		})
	}
	walk(call)
	return !unsafe
}

func isScopeAncestor(ancestor, child *scope.Scope) bool {
	if ancestor == nil || child == nil || ancestor == child {
		return false
	}
	for current := child.Parent; current != nil; current = current.Parent {
		if current == ancestor {
			return true
		}
	}
	return false
}

func buildLoopText(
	ctx rule.RuleContext,
	call unicornutil.DotMethodCall,
	parameters []*ast.Node,
	body *ast.Node,
	returns []*ast.Node,
	statement *ast.Node,
	callbackScope *scope.Scope,
	manager *scope.Manager,
) (string, bool) {
	loopKind := "const"
	if callbackParametersReassigned(callbackScope, parameters, manager) {
		loopKind = "let"
	}

	parameterTexts := make([]string, len(parameters))
	for index, parameter := range parameters {
		parameterTexts[index] = utils.TrimmedNodeText(ctx.SourceFile, parameter.Name())
		if parameter.AsParameterDeclaration().Initializer != nil {
			parameterTexts[index] = utils.TrimmedNodeText(ctx.SourceFile, parameter)
		}
	}
	binding := parameterTexts[0]
	if len(parameterTexts) == 2 {
		binding = "[" + parameterTexts[1] + ", " + parameterTexts[0] + "]"
	}

	objectText := utils.TrimmedNodeText(ctx.SourceFile, call.Object)
	iterableText := objectText
	if len(parameterTexts) == 2 {
		if ast.IsParenthesizedExpression(call.Object) ||
			(ast.IsOptionalChainRoot(call.Callee) && startsWithMemberHazard(objectText)) {
			iterableText = "(" + objectText + ")"
		}
		iterableText += ".entries()"
	}

	bodyText := utils.TrimmedNodeText(ctx.SourceFile, body)
	if len(returns) > 0 {
		bodyText = rewriteCallbackReturns(ctx, body, bodyText, returns)
	}
	if body.Kind != ast.KindBlock && shouldParenthesizeExpressionStatement(ctx.SourceFile, body) {
		bodyText = "(" + bodyText + ")"
	}

	optionalObject := ast.IsOptionalChainRoot(call.Callee)
	loop := "for (" + loopKind + " " + binding + " of " + iterableText + ") " + bodyText
	if body.Kind != ast.KindBlock && statement != nil &&
		strings.HasSuffix(utils.TrimmedNodeText(ctx.SourceFile, statement), ";") {
		loop += ";"
	}
	if optionalObject {
		loop = "if (" + objectText + ") " + loop
	}

	return loop, true
}

func rewriteCallbackReturns(ctx rule.RuleContext, body *ast.Node, bodyText string, returns []*ast.Node) string {
	bodyRange := utils.TrimNodeTextRange(ctx.SourceFile, body)
	for index := len(returns) - 1; index >= 0; index-- {
		returnStatement := returns[index]
		returnRange := utils.TrimNodeTextRange(ctx.SourceFile, returnStatement)
		start := returnRange.Pos() - bodyRange.Pos()
		end := returnRange.End() - bodyRange.Pos()
		if start < 0 || end < start || end > len(bodyText) {
			continue
		}

		data := returnStatement.AsReturnStatement()
		if data.Expression == nil {
			// Only replace the keyword: comments and semicolons remain intact.
			bodyText = bodyText[:start] + "continue" + bodyText[start+len("return"):]
			continue
		}
		replacement := "continue"
		completeBlockReplacement := false
		if data.Expression != nil {
			expressionRange := utils.TrimNodeTextRange(ctx.SourceFile, data.Expression)
			gapStart := returnRange.Pos() + len("return")
			gap := ""
			if gapStart <= expressionRange.Pos() {
				gap = ctx.SourceFile.Text()[gapStart:expressionRange.Pos()]
			}
			expressionText := utils.TrimmedNodeText(ctx.SourceFile, data.Expression)
			if shouldParenthesizeExpressionStatement(ctx.SourceFile, data.Expression) {
				expressionText = "(" + expressionText + ")"
			}
			semicolon := ""
			if previous, ok := utils.TokenBeforePosition(ctx.SourceFile, returnRange.Pos()); ok &&
				unicornutil.NeedsSemicolonAfter(ctx.SourceFile, previous, expressionText, false) {
				semicolon = ";"
			}
			replacement = gap + semicolon + expressionText + "; continue"
			if returnNeedsBlock(returnStatement) {
				replacement = gap + "{ " + expressionText + "; continue; }"
				completeBlockReplacement = true
			}
			if ctx.Comments.HasInRange(expressionRange.End(), returnRange.End()) {
				tail := ctx.SourceFile.Text()[expressionRange.End():returnRange.End()]
				if last, ok := utils.TokenBeforePosition(ctx.SourceFile, returnRange.End()); ok && last.Kind == ast.KindSemicolonToken {
					tail = tail[:last.Start-expressionRange.End()] + tail[last.End-expressionRange.End():]
				}
				if completeBlockReplacement {
					replacement = gap + "{ " + expressionText + tail + "; continue; }"
				} else {
					replacement = gap + semicolon + expressionText + tail + "; continue"
				}
			}
		}
		if !completeBlockReplacement &&
			(strings.HasSuffix(utils.TrimmedNodeText(ctx.SourceFile, returnStatement), ";") || data.Expression != nil) {
			replacement += ";"
		}
		bodyText = bodyText[:start] + replacement + bodyText[end:]
	}
	return bodyText
}

func returnNeedsBlock(returnStatement *ast.Node) bool {
	if returnStatement == nil || returnStatement.Parent == nil {
		return false
	}
	parent := returnStatement.Parent
	switch parent.Kind {
	case ast.KindIfStatement:
		ifStatement := parent.AsIfStatement()
		return ifStatement.ThenStatement == returnStatement || ifStatement.ElseStatement == returnStatement
	case ast.KindWithStatement:
		return parent.AsWithStatement().Statement == returnStatement
	default:
		return false
	}
}

func callbackParametersReassigned(
	callbackScope *scope.Scope,
	parameters []*ast.Node,
	manager *scope.Manager,
) bool {
	if callbackScope == nil || manager == nil {
		return false
	}
	parameterNames := map[string]struct{}{}
	for _, parameter := range parameters {
		utils.CollectBindingNames(parameter.Name(), func(_ *ast.Node, name string) {
			parameterNames[name] = struct{}{}
		})
	}
	for _, reference := range manager.References {
		name := reference.Identifier.Text()
		if _, isParameter := parameterNames[name]; !isParameter ||
			!utils.IsWriteReference(reference.Identifier) {
			continue
		}
		for _, declaration := range reference.Declarations {
			if declaration.Scope == callbackScope && declaration.Kind == scope.DefParameter {
				return true
			}
		}
	}
	return false
}

func startsWithMemberHazard(text string) bool {
	if text == "" {
		return false
	}
	first := text[0]
	return first >= '0' && first <= '9'
}

func shouldParenthesizeExpressionStatement(sourceFile *ast.SourceFile, node *ast.Node) bool {
	if sourceFile == nil || node == nil || ast.IsParenthesizedExpression(node) {
		return false
	}
	first, ok := utils.TokenAtOrAfter(sourceFile, utils.TrimNodeTextRange(sourceFile, node).Pos())
	if !ok {
		return false
	}
	switch first.Kind {
	case ast.KindOpenBraceToken, ast.KindClassKeyword, ast.KindFunctionKeyword:
		return true
	}
	if first.Text != "async" {
		return false
	}
	second, ok := utils.TokenAtOrAfter(sourceFile, first.End)
	return ok && second.Kind == ast.KindFunctionKeyword
}
