package require_yield

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var missingYieldMessage = rule.RuleMessage{
	Id:          "missingYield",
	Description: "This generator function does not have 'yield'.",
}

func isGenerator(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindMethodDeclaration:
		return node.BodyData().AsteriskToken != nil
	}
	return false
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

func generatorHasYield(fn *ast.Node, isJSFile bool) bool {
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
		case ast.KindYieldExpression:
			found = true
			return true
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindMethodDeclaration,
			ast.KindArrowFunction,
			ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindConstructor:
			if node.Body() != nil {
				// Decorators and computed keys sit outside BodyLikeRange and belong
				// to the enclosing generator rather than the nested function.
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

func startSkippingDecorators(sourceText string, node *ast.Node) int {
	pos := node.Pos()
	if modifiers := node.Modifiers(); modifiers != nil {
		for _, modifier := range modifiers.Nodes {
			if modifier != nil && modifier.Kind == ast.KindDecorator && modifier.End() > pos {
				pos = modifier.End()
			}
		}
	}
	return scanner.SkipTrivia(sourceText, pos)
}

func functionDeclarationHeadStart(sourceText string, node *ast.Node) int {
	pos := node.Pos()
	if modifiers := node.Modifiers(); modifiers != nil {
		for _, modifier := range modifiers.Nodes {
			if modifier == nil {
				continue
			}
			if modifier.Kind == ast.KindExportKeyword || modifier.Kind == ast.KindDefaultKeyword {
				pos = modifier.End()
				continue
			}
			return scanner.SkipTrivia(sourceText, modifier.Pos())
		}
	}
	return scanner.SkipTrivia(sourceText, pos)
}

func generatorHeadRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	parameters := node.ParameterList()
	if parameters == nil {
		return utils.GetFunctionHeadLoc(sourceFile, node)
	}

	// ParameterList.Pos is the full start of the first parameter (or the
	// closing paren), so the preceding byte is the opening paren consumed by
	// the parser. Validate the invariant and retain the generic scanner-based
	// helper as an error-recovery fallback.
	sourceText := sourceFile.Text()
	openParen := parameters.Pos() - 1
	if openParen < 0 || openParen >= len(sourceText) || sourceText[openParen] != '(' {
		return utils.GetFunctionHeadLoc(sourceFile, node)
	}

	var start int
	switch node.Kind {
	case ast.KindFunctionDeclaration:
		start = functionDeclarationHeadStart(sourceText, node)
	case ast.KindMethodDeclaration:
		start = startSkippingDecorators(sourceText, node)
	case ast.KindFunctionExpression:
		parent := node.Parent
		if parent != nil && (parent.Kind == ast.KindPropertyAssignment || parent.Kind == ast.KindPropertyDeclaration) {
			start = startSkippingDecorators(sourceText, parent)
		} else {
			start = scanner.SkipTrivia(sourceText, node.Pos())
		}
	default:
		return utils.GetFunctionHeadLoc(sourceFile, node)
	}
	if start < 0 || start > openParen {
		return utils.GetFunctionHeadLoc(sourceFile, node)
	}
	return core.NewTextRange(start, openParen)
}

// https://eslint.org/docs/latest/rules/require-yield
var RequireYieldRule = rule.Rule{
	Name:   "require-yield",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !strings.Contains(ctx.SourceFile.Text(), "*") {
			return nil
		}

		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		isJSFile := ast.IsSourceFileJS(ruleCtx.SourceFile)

		checkGenerator := func(node *ast.Node) {
			if !isGenerator(node) || !utils.HasNonEmptyFunctionBody(node) {
				return
			}
			if !generatorHasYield(node, isJSFile) {
				ruleCtx.ReportRange(
					generatorHeadRange(ruleCtx.SourceFile, node),
					missingYieldMessage,
				)
			}
		}

		return rule.RuleListeners{
			ast.KindFunctionDeclaration: checkGenerator,
			ast.KindFunctionExpression:  checkGenerator,
			ast.KindMethodDeclaration:   checkGenerator,
		}
	},
}
