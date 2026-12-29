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

					calleeRange := rslintUtils.TrimNodeTextRange(ruleCtx.SourceFile, callee)
					if jestFnCall.Head.Type == jestUtils.JEST_IMPORT_MODE && jestFnCall.Name != jestFnCall.Head.Local.Value {
						reportNode := jestFnCall.Head.Local.Node
						if reportNode == nil {
							reportNode = callee
						}

						ruleCtx.ReportNode(reportNode, buildErrorFocusedTestMessage())
					} else {
						reportNode := jestFnCall.Head.Local.Node
						if reportNode == nil {
							reportNode = callee
						}

						ruleCtx.ReportNodeWithSuggestions(
							reportNode,
							buildErrorFocusedTestMessage(),
							rule.RuleSuggestion{
								Message: buildErrorSuggestRemoveFocusMessage(),
								FixesArr: []rule.RuleFix{
									rule.RuleFixRemoveRange(core.NewTextRange(calleeRange.Pos(), calleeRange.Pos()+1)),
								},
							},
						)
					}
				} else {
					idx := slices.IndexFunc(jestFnCall.MemberEntries, func(entry jestUtils.ParsedJestFnMemberEntry) bool {
						return entry.Name == "only"
					})
					if idx >= 0 {
						entry := jestFnCall.MemberEntries[idx]
						removalFixes, ok := jestUtils.RemoveMemberAccessorFixes(ruleCtx, &entry)
						if !ok {
							ruleCtx.ReportNode(entry.Node, buildErrorFocusedTestMessage())
							return
						}

						ruleCtx.ReportNodeWithSuggestions(
							entry.Node,
							buildErrorFocusedTestMessage(),
							rule.RuleSuggestion{
								Message:  buildErrorSuggestRemoveFocusMessage(),
								FixesArr: removalFixes,
							},
						)
					}
				}
			},
		}
	},
}
