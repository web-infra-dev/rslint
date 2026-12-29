package require_await

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func buildMissingAwaitMessage(node *ast.Node) rule.RuleMessage {
	name := utils.UpperCaseFirstASCII(utils.GetFunctionNameWithKindCore(node))
	return rule.RuleMessage{
		Id:          "missingAwait",
		Description: name + " has no 'await' expression.",
		Data:        map[string]string{"name": name},
	}
}

func buildRemoveAsyncMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "removeAsync",
		Description: "Remove 'async'.",
	}
}

func visitDecoratorsAndComputedName(node *ast.Node, visit ast.Visitor) bool {
	if mods := node.Modifiers(); mods != nil {
		for _, m := range mods.Nodes {
			if m != nil && m.Kind == ast.KindDecorator && visit(m) {
				return true
			}
		}
	}
	if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
		return visit(name)
	}
	return false
}

func bodyHasAwait(fn *ast.Node, isJSFile bool) bool {
	found := false
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if found || node == nil || utils.IsJSDocSyntaxNode(node) {
			return found
		}
		if isJSFile {
			switch node.Kind {
			case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
				if expr := utils.JSDocTypeCastExpression(node); expr != nil {
					return visit(expr)
				}
			}
		}
		switch node.Kind {
		case ast.KindAwaitExpression:
			found = true
			return true
		case ast.KindForOfStatement:
			if node.AsForInOrOfStatement().AwaitModifier != nil {
				found = true
				return true
			}
		case ast.KindVariableDeclarationList:
			if ast.IsVarAwaitUsing(node) {
				found = true
				return true
			}
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindMethodDeclaration,
			ast.KindArrowFunction,
			ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindConstructor:
			if node.Body() != nil {
				// Decorators and computed keys sit outside BodyLikeRange and belong
				// to the enclosing async function rather than the nested function.
				return visitDecoratorsAndComputedName(node, visit)
			}
		case ast.KindPropertyDeclaration:
			if node.AsPropertyDeclaration().Initializer != nil {
				return visitDecoratorsAndComputedName(node, visit)
			}
		case ast.KindClassStaticBlockDeclaration:
			if node.AsClassStaticBlockDeclaration().Body != nil {
				return false
			}
		}
		return node.ForEachChild(visit)
	}

	if params := fn.ParameterList(); params != nil {
		for _, param := range params.Nodes {
			if visit(param) {
				return true
			}
		}
	}
	if body := fn.Body(); body != nil {
		visit(body)
	}
	return found
}

type asyncKeywordInfo struct {
	tokenRange  core.TextRange
	removeRange core.TextRange
}

func findAsyncKeyword(sourceFile *ast.SourceFile, node *ast.Node) (asyncKeywordInfo, bool) {
	mods := node.Modifiers()
	if mods == nil {
		return asyncKeywordInfo{}, false
	}
	for _, mod := range mods.Nodes {
		if mod == nil || mod.Kind != ast.KindAsyncKeyword {
			continue
		}
		tokenRange := utils.TrimNodeTextRange(sourceFile, mod)
		removeEnd := ecmascript.SkipLeadingWhitespace(sourceFile.Text(), tokenRange.End(), len(sourceFile.Text()))
		return asyncKeywordInfo{
			tokenRange:  tokenRange,
			removeRange: core.NewTextRange(tokenRange.Pos(), removeEnd),
		}, true
	}
	return asyncKeywordInfo{}, false
}

func shouldReplaceAsyncWithSemicolon(sourceFile *ast.SourceFile, node *ast.Node, asyncInfo asyncKeywordInfo) bool {
	nextToken, ok := utils.TokenAtOrAfter(sourceFile, asyncInfo.tokenRange.End())
	if !ok {
		return false
	}

	if nextToken.Kind == ast.KindOpenParenToken &&
		utils.NeedsSemicolonBefore(sourceFile, node, "(") {
		return true
	}

	if node.Kind != ast.KindMethodDeclaration {
		return false
	}
	return utils.NeedsClassMemberLeadingSemicolon(
		sourceFile,
		ast.GetContainingClass(node),
		node,
		nextToken,
		utils.ClassMemberLeadingSemicolonOptions{},
	)
}

func reportMissingAwait(ctx rule.RuleContext, node *ast.Node) {
	asyncInfo, ok := findAsyncKeyword(ctx.SourceFile, node)
	if !ok {
		ctx.ReportRange(utils.GetFunctionHeadLoc(ctx.SourceFile, node), buildMissingAwaitMessage(node))
		return
	}

	replacement := ""
	if shouldReplaceAsyncWithSemicolon(ctx.SourceFile, node, asyncInfo) {
		replacement = ";"
	}

	ctx.ReportRangeWithSuggestions(
		utils.GetFunctionHeadLoc(ctx.SourceFile, node),
		buildMissingAwaitMessage(node),
		rule.RuleSuggestion{
			Message:  buildRemoveAsyncMessage(),
			FixesArr: []rule.RuleFix{rule.RuleFixReplaceRange(asyncInfo.removeRange, replacement)},
		},
	)
}

// https://eslint.org/docs/latest/rules/require-await
var RequireAwaitRule = rule.Rule{
	Name:   "require-await",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "async") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		isJSFile := ast.IsSourceFileJS(ruleCtx.SourceFile)

		checkAsyncFunction := func(node *ast.Node) {
			flags := ast.GetFunctionFlags(node)
			if flags&ast.FunctionFlagsAsync == 0 ||
				flags&ast.FunctionFlagsGenerator != 0 ||
				!utils.HasNonEmptyFunctionBody(node) {
				return
			}
			if !bodyHasAwait(node, isJSFile) {
				reportMissingAwait(ruleCtx, node)
			}
		}

		return rule.RuleListeners{
			ast.KindFunctionDeclaration: checkAsyncFunction,
			ast.KindFunctionExpression:  checkAsyncFunction,
			ast.KindMethodDeclaration:   checkAsyncFunction,
			ast.KindArrowFunction:       checkAsyncFunction,
		}
	},
}
