package valid_describe_callback

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// Message Builder
func buildErrorNameAndCallbackMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "nameAndCallback",
		Description: "Describe requires name and callback arguments",
	}
}

func buildErrorSecondArgumentMustBeFunctionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "secondArgumentMustBeFunction",
		Description: "Second argument must be function",
	}
}

func buildErrorNoAsyncDescribeCallbackMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noAsyncDescribeCallback",
		Description: "No async describe callback",
	}
}

func buildErrorUnexpectedDescribeArgumentMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedDescribeArgument",
		Description: "Unexpected argument(s) in describe callback",
	}
}

func buildErrorUnexpectedReturnInDescribeMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedReturnInDescribe",
		Description: "Unexpected return statement in describe callback",
	}
}

func findFirstReturnStatement(nodes []*ast.Node) *ast.Node {
	for _, statement := range nodes {
		if statement.Kind == ast.KindReturnStatement {
			return statement
		}
	}
	return nil
}

var ValidDescribeCallbackRule = rule.Rule{
	Name:   "jest/valid-describe-callback",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.MayContainJestDescribe(ctx) {
			return nil
		}
		ruleCtx := ctx
		analysis := utils.GetJestCallAnalysis(ruleCtx)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				jestFnCall := analysis.ParseFnCall(node)
				if jestFnCall == nil || jestFnCall.Kind != utils.JestFnTypeDescribe {
					return
				}

				args := node.Arguments()

				switch len(args) {
				case 0:
					ruleCtx.ReportNode(node, buildErrorNameAndCallbackMessage())
				case 1:
					ruleCtx.ReportNode(args[0], buildErrorNameAndCallbackMessage())
				default:
					callback := ast.SkipParentheses(args[1])
					if callback == nil {
						return
					}
					switch callback.Kind {
					case ast.KindArrowFunction:
						{
							if ast.IsAsyncFunction(callback) {
								ruleCtx.ReportNode(callback, buildErrorNoAsyncDescribeCallbackMessage())
							}

							arrowFn := callback.AsArrowFunction()
							if !slices.Contains(jestFnCall.Members, "each") && len(arrowFn.Parameters.Nodes) > 0 {
								ruleCtx.ReportNode(arrowFn.Parameters.Nodes[0], buildErrorUnexpectedDescribeArgumentMessage())
							}

							body := arrowFn.Body
							if body != nil {
								if body.Kind == ast.KindBlock {
									if ret := findFirstReturnStatement(body.AsBlock().Statements.Nodes); ret != nil {
										ruleCtx.ReportNode(ret, buildErrorUnexpectedReturnInDescribeMessage())
									}
								} else {
									// Concise arrow body: implicit return value (not a block).
									ruleCtx.ReportNode(body, buildErrorUnexpectedReturnInDescribeMessage())
								}
							}
						}
					case ast.KindFunctionExpression:
						{
							if ast.IsAsyncFunction(callback) {
								ruleCtx.ReportNode(callback, buildErrorNoAsyncDescribeCallbackMessage())
							}

							funcFn := callback.AsFunctionExpression()
							if !slices.Contains(jestFnCall.Members, "each") && len(funcFn.Parameters.Nodes) > 0 {
								ruleCtx.ReportNode(funcFn.Parameters.Nodes[0], buildErrorUnexpectedDescribeArgumentMessage())
							}

							body := funcFn.Body
							if body != nil {
								returnStatement := findFirstReturnStatement(body.AsBlock().Statements.Nodes)
								if returnStatement != nil {
									ruleCtx.ReportNode(returnStatement, buildErrorUnexpectedReturnInDescribeMessage())
								}
							}
						}
					default:
						ruleCtx.ReportNode(callback, buildErrorSecondArgumentMustBeFunctionMessage())
					}
				}
			},
		}
	},
}
