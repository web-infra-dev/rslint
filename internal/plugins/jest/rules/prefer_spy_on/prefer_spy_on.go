package prefer_spy_on

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	sharedPreferSpyOn "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_spy_on"
)

func buildUseJestSpyOnMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useJestSpyOn",
		Description: "Use jest.spyOn() instead",
	}
}

func leftPropQuote(left *ast.Node) string {
	if left.Kind == ast.KindPropertyAccessExpression {
		return "'"
	}
	return ""
}

func getAutoFixMockImplementation(jestFnCall *ast.Node, ctx rule.RuleContext) (text string, keptArg *ast.Node) {
	parent := jestFnCall.Parent
	for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
		parent = parent.Parent
	}
	if parent != nil && parent.Kind == ast.KindPropertyAccessExpression {
		prop := parent.AsPropertyAccessExpression().Name()
		if jestUtils.IsNamedMember(prop, "mockImplementation") {
			return "", nil
		}
	}

	call := jestFnCall.AsCallExpression()
	if call != nil && call.Arguments != nil && len(call.Arguments.Nodes) > 0 {
		arg := call.Arguments.Nodes[0]
		return ".mockImplementation(" + rslintUtils.TrimmedNodeText(ctx.SourceFile, arg) + ")", arg
	}

	return ".mockImplementation()", nil
}

func wrappedJestFnChainClosingParenFixes(outerFnCall *ast.Node, right *ast.Node) []rule.RuleFix {
	var fixes []rule.RuleFix
	for node := outerFnCall; node != nil && node != right; {
		parent := node.Parent
		if parent == nil {
			break
		}
		if parent.Kind == ast.KindParenthesizedExpression {
			fixes = append(fixes, rule.RuleFixRemoveRange(core.NewTextRange(parent.End()-1, parent.End())))
		}
		node = parent
	}
	return fixes
}

func buildSpyOnFixes(ctx rule.RuleContext, target sharedPreferSpyOn.Target) []rule.RuleFix {
	bin := target.Assignment.AsBinaryExpression()
	left := target.Left
	jestFnCall := target.FnCall
	obj := target.Object
	prop := target.Property
	quote := leftPropQuote(left)
	mockImplementation, keptArg := getAutoFixMockImplementation(jestFnCall, ctx)
	outerFnCall := rslintUtils.OutermostParenthesizedExpression(jestFnCall)
	jestFnEnd := outerFnCall.End()

	leftStart := rslintUtils.TrimNodeTextRange(ctx.SourceFile, bin.Left).Pos()
	innerLeftStart := rslintUtils.TrimNodeTextRange(ctx.SourceFile, left).Pos()

	comments := ctx.Comments.All()
	if rslintUtils.HasCommentInSpan(comments, leftStart, innerLeftStart) ||
		rslintUtils.HasCommentInSpan(comments, obj.End(), prop.Pos()) {
		return nil
	}
	if keptArg != nil {
		argRange := rslintUtils.TrimNodeTextRange(ctx.SourceFile, keptArg)
		if rslintUtils.HasCommentInSpan(comments, prop.End(), argRange.Pos()) ||
			rslintUtils.HasCommentInSpan(comments, argRange.End(), jestFnEnd) {
			return nil
		}
	} else if rslintUtils.HasCommentInSpan(comments, prop.End(), jestFnEnd) {
		return nil
	}

	closingFixes := wrappedJestFnChainClosingParenFixes(outerFnCall, bin.Right)
	for _, fix := range closingFixes {
		if rslintUtils.HasCommentInSpan(comments, fix.Range.Pos(), fix.Range.End()) {
			return nil
		}
	}

	prefix := "jest.spyOn("
	if before, ok := rslintUtils.TokenBeforePosition(ctx.SourceFile, leftStart); ok &&
		before.End == leftStart &&
		!rslintUtils.CanTokenTextsBeAdjacent(before.Text, prefix) {
		prefix = " " + prefix
	}

	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(
			core.NewTextRange(leftStart, innerLeftStart),
			prefix,
		),
		rule.RuleFixReplaceRange(
			core.NewTextRange(obj.End(), prop.Pos()),
			", "+quote,
		),
		rule.RuleFixReplaceRange(
			core.NewTextRange(prop.End(), jestFnEnd),
			quote+")"+mockImplementation,
		),
	}

	return append(fixes, closingFixes...)
}

// isJestFnCall matches `jest.fn()` called directly on the `jest` global.
func isJestFnCall(_ rule.RuleContext) func(*ast.Node) (*ast.Node, bool) {
	return func(call *ast.Node) (*ast.Node, bool) {
		callee := ast.SkipParentheses(call.AsCallExpression().Expression)
		if !sharedPreferSpyOn.IsMemberAccessNode(callee) {
			return nil, false
		}
		obj := rslintUtils.AccessExpressionObject(callee)
		if obj.Kind != ast.KindIdentifier || obj.AsIdentifier().Text != "jest" {
			return nil, false
		}
		if testFramework.CalleeChainName(call.AsCallExpression().Expression) != "jest.fn" {
			return nil, false
		}
		return obj, true
	}
}

var PreferSpyOnRule = sharedPreferSpyOn.NewRule(sharedPreferSpyOn.Config{
	Name: "jest/prefer-spy-on",
	MayRun: func(ctx rule.RuleContext) bool {
		return rslintUtils.SourceFileMayHaveIdentifier(ctx.SourceFile, "jest") && rslintUtils.SourceFileMayHaveIdentifier(ctx.SourceFile, "fn")
	},
	Message: buildUseJestSpyOnMessage(),
	Prepare: isJestFnCall,
	Fix:     buildSpyOnFixes,
})
