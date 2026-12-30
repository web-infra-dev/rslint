package no_done_callback

import (
	"fmt"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	"slices"
)

// Message Builders

func buildErrorNoDoneCallbackMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noDoneCallback",
		Description: "Return a Promise instead of relying on callback parameter",
	}
}

func buildErrorSuggestWrappingInPromiseMessage(callbackName string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "suggestWrappingInPromise",
		Description: fmt.Sprintf("Wrap in `new Promise(%s => ...`", callbackName),
	}
}

func buildErrorUseAwaitInsteadOfCallbackMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useAwaitInsteadOfCallback",
		Description: "Use await instead of callback in async functions",
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func findCallbackArgument(callExpr *ast.CallExpression, jestFnCall *utils.ParsedJestFnCall, isJestEach bool) *ast.Node {
	nodes := callExpr.Arguments.Nodes
	argLength := len(nodes)
	if argLength == 0 {
		return nil
	}

	if (isJestEach || jestFnCall.Kind == utils.JestFnTypeTest) && argLength >= 2 {
		return nodes[1]
	} else if jestFnCall.Kind == utils.JestFnTypeHook && argLength >= 1 {
		return nodes[0]
	}

	return nil
}

var NoDoneCallbackRule = rule.Rule{
	Name:   "jest/no-done-callback",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.MayContainJestTest(ctx) && !utils.MayContainJestHook(ctx) {
			if !rslintUtils.SourceFileMayHaveIdentifier(ctx.SourceFile, "each") ||
				(!utils.MayContainJestDescribe(ctx) && !utils.MayContainJestUtilities(ctx)) {
				return nil
			}
		}
		ruleCtx := ctx
		analysis := utils.GetJestCallAnalysis(ruleCtx)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				callExpr := node.AsCallExpression()
				if callExpr == nil {
					return
				}

				jestFnCall := analysis.ParseFnCall(node)
				if jestFnCall == nil {
					return
				}

				callee := callExpr.Expression
				if callee == nil {
					return
				}

				isJestEach := slices.Contains(jestFnCall.Members, "each")
				if isJestEach && callee.Kind != ast.KindTaggedTemplateExpression {
					return
				}

				callback := findCallbackArgument(callExpr, jestFnCall, isJestEach)
				callbackArgIndex := boolToInt(isJestEach)
				if callback == nil ||
					!testFramework.IsFunction(callback) ||
					len(callback.Parameters()) == 0 ||
					len(callback.Parameters()) != 1+callbackArgIndex {
					return
				}

				params := callback.Parameters()
				argument := params[callbackArgIndex]
				paramDecl := argument.AsParameterDeclaration()
				nameNode := paramDecl.Name()
				if paramDecl.DotDotDotToken != nil ||
					nameNode == nil ||
					nameNode.Kind != ast.KindIdentifier {
					ruleCtx.ReportNode(argument, buildErrorNoDoneCallbackMessage())
					return
				}

				if ast.IsAsyncFunction(callback) {
					ruleCtx.ReportNode(argument, buildErrorUseAwaitInsteadOfCallbackMessage())
					return
				}

				body := callback.Body()
				if body == nil {
					ruleCtx.ReportNode(argument, buildErrorNoDoneCallbackMessage())
					return
				}

				ruleCtx.ReportNodeWithDeferredSuggestions(
					argument,
					buildErrorNoDoneCallbackMessage(),
					func() []rule.RuleSuggestion {
						// Parser-recorded ParameterList.Loc spans from immediately
						// after `(` to before any trailing trivia preceding `)` when
						// parenthesized; for paren-less simple arrows (`x => ...`) it
						// equals the lone parameter's own Loc and is followed by `=>`.
						// Skipping trivia via TokenAtOrAfter detects parentheses even
						// when whitespace, newlines, or comments precede `)`.
						paramListLoc := callback.FunctionLikeData().Parameters.Loc
						nextToken, hasNextToken := rslintUtils.TokenAtOrAfter(ruleCtx.SourceFile, paramListLoc.End())
						hasParens := hasNextToken && nextToken.Kind == ast.KindCloseParenToken

						bodyStart := scanner.GetTokenPosOfNode(body, ruleCtx.SourceFile, false)
						bodyEnd := body.End()
						bodyIsBlock := body.Kind == ast.KindBlock
						callbackName := nameNode.Text()

						fixes := make([]rule.RuleFix, 0, 3)
						if hasParens {
							fixes = append(fixes, rule.RuleFixRemoveRange(
								core.NewTextRange(paramListLoc.Pos(), nextToken.Start),
							))
						} else {
							firstParam := params[0]
							firstParamStart := scanner.GetTokenPosOfNode(firstParam, ruleCtx.SourceFile, false)
							fixes = append(fixes, rule.RuleFixReplaceRange(
								core.NewTextRange(firstParamStart, firstParam.End()),
								"()",
							))
						}

						beforeReplacement := "new Promise(" + callbackName + " => "
						afterReplacement := ")"
						if bodyIsBlock {
							beforeReplacement = "return " + beforeReplacement + "{"
							afterReplacement += "}"
							fixes = append(fixes, rule.RuleFixReplaceRange(
								core.NewTextRange(bodyStart+1, bodyStart+1),
								beforeReplacement,
							))
						} else {
							fixes = append(fixes, rule.RuleFixReplaceRange(
								core.NewTextRange(bodyStart, bodyStart),
								beforeReplacement,
							))
						}
						fixes = append(fixes, rule.RuleFixReplaceRange(
							core.NewTextRange(bodyEnd, bodyEnd),
							afterReplacement,
						))

						return []rule.RuleSuggestion{
							{
								Message:  buildErrorSuggestWrappingInPromiseMessage(callbackName),
								FixesArr: fixes,
							},
						}
					},
				)
			},
		}
	},
}
