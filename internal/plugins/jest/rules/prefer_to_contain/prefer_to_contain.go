package prefer_to_contain

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_to_contain"
)

func buildFixes(ctx rule.RuleContext, matched shared.Match) []rule.RuleFix {
	matcherReceiver, matcherAccessor := testFramework.AccessorReceiverAndParent(&matched.Expect.MatcherEntry)
	if matcherReceiver == nil || matcherAccessor == nil {
		return nil
	}

	var comments []*ast.CommentRange
	if ctx.Comments != nil {
		comments = ctx.Comments.All()
	}

	fixes := []rule.RuleFix{
		rule.RuleFixReplace(ctx.SourceFile, matched.IncludesCall, utils.TrimmedNodeText(ctx.SourceFile, matched.Receiver)),
		rule.RuleFixReplace(ctx.SourceFile, matched.MatcherValue, utils.TrimmedNodeText(ctx.SourceFile, matched.Item)),
	}

	addNot := matched.ShouldHaveNot && matched.NotEntry == nil
	removedOptionalNot := false
	if !matched.ShouldHaveNot && matched.NotEntry != nil {
		if _, notAccessor := testFramework.AccessorReceiverAndParent(matched.NotEntry); notAccessor != nil {
			removedOptionalNot = testFramework.AccessorQuestionDotToken(notAccessor) != nil
		}
		removeFixes, ok := jestUtils.RemoveMemberAccessorFixes(ctx, matched.NotEntry)
		if !ok {
			return nil
		}
		fixes = append(fixes, removeFixes...)
	}

	switch matcherAccessor.Kind {
	case ast.KindPropertyAccessExpression:
		matcherRange, matcherText, ok := testFramework.AccessorReplacement(
			ctx.SourceFile,
			matched.Expect.MatcherEntry.Node,
			"toContain",
		)
		if !ok {
			return nil
		}
		fixes = append(fixes, rule.RuleFixReplaceRange(matcherRange, matcherText))
		if addNot {
			span, text, ok := testFramework.InsertMemberBeforeAccessor(&matched.Expect.MatcherEntry, "not")
			if !ok {
				return nil
			}
			fixes = append(fixes, rule.RuleFixReplaceRange(span, text))
		}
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
				matched.Expect.MatcherEntry.Node,
				"toContain",
			)
			if !ok {
				return nil
			}
			fixes = append(fixes, rule.RuleFixReplaceRange(matcherRange, matcherText))
			if addNot {
				span, text, ok := testFramework.InsertMemberBeforeAccessor(&matched.Expect.MatcherEntry, "not")
				if !ok {
					return nil
				}
				fixes = append(fixes, rule.RuleFixReplaceRange(span, text))
			}
		} else {
			replacement := "toContain"
			if addNot {
				replacement = "not." + replacement
			}
			if matcherQuestionDot == nil && !removedOptionalNot {
				replacement = "." + replacement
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

var PreferToContainRule = shared.NewRule(shared.Config{
	Name:   "jest/prefer-to-contain",
	MayRun: jestUtils.MayContainJestExpect,
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := jestUtils.GetJestCallAnalysis(ctx)
		return shared.Runtime{Parse: func(node *ast.Node) *shared.ExpectCall {
			parsed := analysis.ParseExpectCall(node)
			if parsed == nil || parsed.MatcherEntry == nil ||
				testFramework.IsComputedIdentifierAccessor(parsed.MatcherEntry.Node) {
				return nil
			}
			matcherCall := testFramework.InvokedAccessorCall(parsed.MatcherEntry)
			if matcherCall == nil {
				return nil
			}
			headCall := testFramework.DirectMemberCall(&testFramework.MemberEntry{Node: parsed.Head.Local.Node})
			if headCall == nil {
				return nil
			}
			return &shared.ExpectCall{
				HeadCall: headCall, MatcherCall: matcherCall, MatcherEntry: *parsed.MatcherEntry,
				Matcher: parsed.Matcher, Modifiers: parsed.ModifierEntries,
			}
		}}
	},
	BuildFixes: buildFixes,
})
