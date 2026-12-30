package no_focused_tests

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
)

// Message Builders

func buildErrorFocusedTestMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "focusedTest",
		Description: "Unexpected focused test",
	}
}

func buildErrorSuggestRemoveFocusMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "suggestRemoveFocus",
		Description: "Suggest removing focus from test",
	}
}

var NoFocusedTestsRule = rule.Rule{
	Name:   "jest/no-focused-tests",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !jestUtils.MayContainJestBlock(ctx) {
			return nil
		}
		ruleCtx := ctx
		analysis := jestUtils.GetJestCallAnalysis(ruleCtx)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				jestFnCall := analysis.ParseFnCall(node)
				if jestFnCall == nil ||
					(jestFnCall.Kind != jestUtils.JestFnTypeDescribe &&
						jestFnCall.Kind != jestUtils.JestFnTypeTest) {
					return
				}

				if strings.HasPrefix(jestFnCall.Name, "f") {
					callExpr := node.AsCallExpression()
					if callExpr == nil {
						return
					}

					callee := ast.SkipParentheses(callExpr.Expression)
					if callee == nil {
						return
					}

					reportNode := jestFnCall.Head.Local.Node
					if reportNode == nil {
						reportNode = callee
					}

					if jestFnCall.Head.Type == jestUtils.JEST_IMPORT_MODE && jestFnCall.Name != jestFnCall.Head.Local.Value {
						ruleCtx.ReportNode(reportNode, buildErrorFocusedTestMessage())
					} else {
						ruleCtx.ReportNodeWithDeferredSuggestions(
							reportNode,
							buildErrorFocusedTestMessage(),
							func() []rule.RuleSuggestion {
								calleeRange := rslintUtils.TrimNodeTextRange(ruleCtx.SourceFile, callee)
								return []rule.RuleSuggestion{
									{
										Message: buildErrorSuggestRemoveFocusMessage(),
										FixesArr: []rule.RuleFix{
											rule.RuleFixRemoveRange(core.NewTextRange(calleeRange.Pos(), calleeRange.Pos()+1)),
										},
									},
								}
							},
						)
					}
				} else {
					idx := slices.IndexFunc(jestFnCall.MemberEntries, func(entry jestUtils.ParsedJestFnMemberEntry) bool {
						return entry.Name == "only"
					})
					if idx >= 0 {
						entry := jestFnCall.MemberEntries[idx]
						ruleCtx.ReportNodeWithDeferredSuggestions(
							entry.Node,
							buildErrorFocusedTestMessage(),
							func() []rule.RuleSuggestion {
								removalFixes, ok := jestUtils.RemoveMemberAccessorFixes(ruleCtx, &entry)
								if !ok {
									return nil
								}
								return []rule.RuleSuggestion{
									{
										Message:  buildErrorSuggestRemoveFocusMessage(),
										FixesArr: removalFixes,
									},
								}
							},
						)
					}
				}
			},
		}
	},
}
