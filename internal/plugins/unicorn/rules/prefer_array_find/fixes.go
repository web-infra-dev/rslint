// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_array_find

// cspell:words jinzhu

import (
	"github.com/jinzhu/inflection"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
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
	reportWithFilterEdits(ctx, filterCall, messageID, replacementMethod, func() []rule.RuleFix {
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
	reportWithFilterEdits(ctx, filterCall, messageIDSliceMinusOne, "findLast", func() []rule.RuleFix {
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
	build func() []rule.RuleFix,
) {
	var (
		checked bool
		autofix bool
		fixes   []rule.RuleFix
	)
	compute := func() {
		if checked {
			return
		}
		checked = true
		fixes = build()
		if len(fixes) == 0 {
			return
		}
		autofix = isSideEffectFreeCallback(ctx, filterCall.Call.Arguments()[0])
	}

	ctx.ReportNodeWithDeferredFixesAndSuggestions(
		filterCall.Property,
		ruleMessage(messageID),
		func() []rule.RuleFix {
			compute()
			if !autofix {
				return nil
			}
			return fixes
		},
		func() []rule.RuleSuggestion {
			compute()
			if autofix || len(fixes) == 0 {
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
	return containsExtraCallbackEffect(ctx, root)
}

// containsExtraCallbackEffect complements StaticStringEvaluator.HasSideEffect
// with effects that change observable behavior when `.filter()` becomes
// short-circuiting `.find()` / `.findLast()`: all tagged templates, spreads,
// `throw`, `for await`, `using`/`await using`, and proven TypeScript getters.
func containsExtraCallbackEffect(ctx rule.RuleContext, root *ast.Node) bool {
	var visit func(*ast.Node) bool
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
		case ast.KindTaggedTemplateExpression, ast.KindSpreadElement, ast.KindSpreadAssignment,
			ast.KindJsxSpreadAttribute, ast.KindThrowStatement:
			return true
		case ast.KindForOfStatement:
			if node.AsForInOrOfStatement().AwaitModifier != nil {
				return true
			}
		case ast.KindVariableDeclarationList:
			if ast.IsVarUsing(node) || ast.IsVarAwaitUsing(node) {
				return true
			}
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			if ctx.TypeChecker != nil && unicornutil.AccessHasGetter(ctx.TypeChecker, node) {
				return true
			}
		}
		return node.ForEachChild(visit)
	}
	return visit(root)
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

func removeMemberExpressionPropertyFix(sf *ast.SourceFile, accessNode *ast.Node) rule.RuleFix {
	objEnd := outermostParenthesizedOrJSDoc(accessNode.Expression()).End()
	return rule.RuleFixRemoveRange(core.NewTextRange(objEnd, accessNode.End()))
}

func buildVarDeclDestructuringFixes(ctx rule.RuleContext, varDecl, pattern, bindingElem *ast.Node) ([]rule.RuleFix, bool) {
	if utils.ESTreeType(varDecl) != nil {
		return nil, false
	}
	patternRange := utils.TrimNodeTextRange(ctx.SourceFile, pattern)
	if utils.HasCommentInSpan(ctx.Comments.All(), patternRange.Pos(), patternRange.End()) {
		return nil, false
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

func buildAssignmentDestructuringFixes(ctx rule.RuleContext, assignNode, leftPattern, elem *ast.Node) ([]rule.RuleFix, bool) {
	patternRange := utils.TrimNodeTextRange(ctx.SourceFile, leftPattern)
	if utils.HasCommentInSpan(ctx.Comments.All(), patternRange.Pos(), patternRange.End()) {
		return nil, false
	}
	elemRange := utils.TrimNodeTextRange(ctx.SourceFile, elem)

	fixes := make([]rule.RuleFix, 0, 4)
	needsParens := (elem.Kind == ast.KindObjectLiteralExpression || unicornutil.StartsWithDeclarationLikeToken(ctx.SourceFile, elem)) &&
		(assignNode.Parent == nil || assignNode.Parent.Kind != ast.KindParenthesizedExpression)
	if needsParens {
		fixes = append(fixes,
			rule.RuleFixInsertBefore(ctx.SourceFile, assignNode, "("),
			rule.RuleFixInsertAfter(assignNode, ")"),
		)
	}
	fixes = append(fixes,
		rule.RuleFixRemoveRange(core.NewTextRange(patternRange.Pos(), elemRange.Pos())),
		rule.RuleFixRemoveRange(core.NewTextRange(elemRange.End(), patternRange.End())),
	)
	return fixes, true
}

func buildVariableFixes(
	ctx rule.RuleContext,
	varDecl *ast.Node,
	filterCall unicornutil.DotMethodCall,
	refs []*ast.Node,
	zeroIndexNodes []*ast.Node,
	destructuringNodes []*ast.Node,
) []rule.RuleFix {
	if comments := ctx.Comments.All(); len(comments) > 0 {
		for _, access := range zeroIndexNodes {
			r := utils.TrimNodeTextRange(ctx.SourceFile, access)
			if utils.HasCommentInSpan(comments, r.Pos(), r.End()) {
				return nil
			}
		}
		for _, destructuring := range destructuringNodes {
			r := utils.TrimNodeTextRange(ctx.SourceFile, destructuring)
			if utils.HasCommentInSpan(comments, r.Pos(), r.End()) {
				return nil
			}
		}
	}

	fixes := make([]rule.RuleFix, 0, 1+len(refs)+len(zeroIndexNodes)+len(destructuringNodes)*3+3)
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
		fixes = append(fixes, removeMemberExpressionPropertyFix(ctx.SourceFile, access))
	}
	for _, destructuring := range destructuringNodes {
		switch destructuring.Kind {
		case ast.KindVariableDeclaration:
			pattern := destructuring.AsVariableDeclaration().Name()
			elem, _ := singleArrayBindingElement(pattern)
			destructuringFixes, ok := buildVarDeclDestructuringFixes(ctx, destructuring, pattern, elem)
			if !ok {
				return nil
			}
			fixes = append(fixes, destructuringFixes...)
		case ast.KindBinaryExpression:
			left := destructuring.AsBinaryExpression().Left
			elem, _ := singleArrayLiteralTarget(left)
			destructuringFixes, ok := buildAssignmentDestructuringFixes(ctx, destructuring, left, elem)
			if !ok {
				return nil
			}
			fixes = append(fixes, destructuringFixes...)
		}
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

	for {
		if !isNameUsedInSubtree(declScope, children, candidate) &&
			!hasEnclosingDeclaration(declScope.Parent, candidate) &&
			!ctx.Globals.Access(candidate).IsDeclared() {
			return candidate
		}
		candidate += "_"
	}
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
	// Unicorn reserves strict-mode bindings and TypeScript contextual keywords
	// when generating renamed variable names.
	switch name {
	case "await", "yield", "arguments", "eval",
		"as", "any", "boolean", "constructor", "declare", "get", "module",
		"require", "number", "set", "string", "symbol", "type", "from", "of":
		return false
	}
	return true
}
