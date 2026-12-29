package prefer_to_have_length

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_to_have_length"
)

func parseLengthAccessor(arg *ast.Node) (*ast.Node, testFramework.MemberEntry, bool) {
	if arg == nil {
		return nil, testFramework.MemberEntry{}, false
	}
	arg = ast.SkipParentheses(arg)
	if arg == nil || ast.IsOptionalChain(arg) {
		return nil, testFramework.MemberEntry{}, false
	}

	var receiver, name *ast.Node
	switch arg.Kind {
	case ast.KindElementAccessExpression:
		element := arg.AsElementAccessExpression()
		receiver, name = element.Expression, ast.SkipParentheses(element.ArgumentExpression)
	case ast.KindPropertyAccessExpression:
		property := arg.AsPropertyAccessExpression()
		receiver, name = property.Expression, property.Name()
	default:
		return nil, testFramework.MemberEntry{}, false
	}
	if !jestUtils.IsNamedMember(name, "length") || receiver == nil {
		return nil, testFramework.MemberEntry{}, false
	}
	return receiver, testFramework.MemberEntry{Name: "length", Node: name}, true
}

func buildFixes(ctx rule.RuleContext, match shared.Match) []rule.RuleFix {
	parsed := match.Expect
	if !parsed.CanFix || len(parsed.MatcherCall.Arguments()) != 1 {
		return nil
	}
	matcherReceiver, matcherAccessor := testFramework.AccessorReceiverAndParent(&parsed.MatcherEntry)
	if matcherReceiver == nil || matcherAccessor == nil ||
		testFramework.IsComputedIdentifierAccessor(parsed.MatcherEntry.Node) {
		return nil
	}

	var comments []*ast.CommentRange
	if ctx.Comments != nil {
		comments = ctx.Comments.All()
	}

	lengthRanges, ok := testFramework.RemoveAccessorEntryRanges(ctx.SourceFile, comments, &match.LengthEntry)
	if !ok {
		return nil
	}
	fixes := make([]rule.RuleFix, 0, len(lengthRanges)+1)
	for _, textRange := range lengthRanges {
		fixes = append(fixes, rule.RuleFixRemoveRange(textRange))
	}

	switch matcherAccessor.Kind {
	case ast.KindPropertyAccessExpression:
		matcherRange, matcherText, ok := testFramework.AccessorReplacement(
			ctx.SourceFile,
			parsed.MatcherEntry.Node,
			"toHaveLength",
		)
		if !ok {
			return nil
		}
		fixes = append(fixes, rule.RuleFixReplaceRange(matcherRange, matcherText))
	case ast.KindElementAccessExpression:
		matcherQuestionDot := testFramework.AccessorQuestionDotToken(matcherAccessor)
		start := matcherReceiver.End()
		if matcherQuestionDot != nil {
			start = matcherQuestionDot.End()
		}
		openBracket, ok := utils.TokenAtOrAfter(ctx.SourceFile, start)
		if !ok || openBracket.Kind != ast.KindOpenBracketToken || openBracket.Start >= matcherAccessor.End() {
			return nil
		}
		if utils.HasCommentInSpan(comments, openBracket.Start, matcherAccessor.End()) {
			matcherRange, matcherText, ok := testFramework.AccessorReplacement(
				ctx.SourceFile,
				parsed.MatcherEntry.Node,
				"toHaveLength",
			)
			if !ok {
				return nil
			}
			fixes = append(fixes, rule.RuleFixReplaceRange(matcherRange, matcherText))
		} else {
			replacement := ".toHaveLength"
			if matcherQuestionDot != nil {
				replacement = "toHaveLength"
			}
			fixes = append(fixes, rule.RuleFixReplaceRange(
				core.NewTextRange(openBracket.Start, matcherAccessor.End()),
				replacement,
			))
		}
	default:
		return nil
	}

	return fixes
}

var PreferToHaveLengthRule = shared.NewRule(shared.Config{
	Name:                "jest/prefer-to-have-length",
	MayRun:              jestUtils.MayContainJestExpect,
	ParseLengthAccessor: parseLengthAccessor,
	BuildFixes:          buildFixes,
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := jestUtils.GetJestCallAnalysis(ctx)
		return shared.Runtime{Parse: func(node *ast.Node) []*shared.ExpectCall {
			parsed := analysis.ParseExpectCall(node)
			if parsed == nil || parsed.MatcherEntry == nil {
				return nil
			}
			matcherCall := testFramework.InvokedAccessorCall(parsed.MatcherEntry)
			if matcherCall == nil || matcherCall != node || len(matcherCall.Arguments()) != 1 {
				return nil
			}
			headCall := testFramework.DirectMemberCall(&testFramework.MemberEntry{Node: parsed.Head.Local.Node})
			if headCall == nil {
				return nil
			}
			return []*shared.ExpectCall{{
				HeadCall:     headCall,
				MatcherCall:  matcherCall,
				MatcherEntry: *parsed.MatcherEntry,
				Matcher:      parsed.Matcher,
				CanFix:       true,
			}}
		}}
	},
})
