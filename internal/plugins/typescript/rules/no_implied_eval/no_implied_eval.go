package no_implied_eval

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

func buildNoFunctionConstructorMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noFunctionConstructor",
		Description: "Implied eval. Do not use the Function constructor to create functions.",
	}
}
func buildNoImpliedEvalErrorMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noImpliedEvalError",
		Description: "Implied eval. Consider passing a function.",
	}
}

var globalCandidates = []string{"global", "globalThis", "window"}
var evalLikeFunctions = []string{"execScript", "setImmediate", "setInterval", "setTimeout"}
var impliedEvalNames = []string{"Function", "execScript", "setImmediate", "setInterval", "setTimeout"}

var NoImpliedEvalRule = rule.CreateRule(rule.Rule{
	Name:             "no-implied-eval",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, impliedEvalNames...) {
			return nil
		}
		getCalleeName := func(node *ast.Expression) string {
			node = ast.SkipParentheses(node)
			if ast.IsIdentifier(node) {
				return node.AsIdentifier().Text
			}

			if ast.IsAccessExpression(node) {
				obj := ast.SkipParentheses(node.Expression())
				if ast.IsIdentifier(obj) && slices.Contains(globalCandidates, obj.AsIdentifier().Text) {
					if ast.IsPropertyAccessExpression(node) {
						if ast.IsIdentifier(node.Name()) {
							return node.Name().AsIdentifier().Text
						}
					} else if ast.IsElementAccessExpression(node) {
						expr := node.AsElementAccessExpression()
						arg := ast.SkipParentheses(expr.ArgumentExpression)
						if ast.IsStringLiteral(arg) {
							return arg.AsStringLiteral().Text
						}
					}
				}
			}

			return ""
		}

		isFunctionType := func(node *ast.Node) bool {
			t := ctx.TypeChecker.GetTypeAtLocation(node)
			symbol := checker.Type_symbol(t)

			if symbol != nil && utils.IsSymbolFlagSet(symbol, ast.SymbolFlagsFunction|ast.SymbolFlagsMethod) {
				return true
			}

			if typeutil.IsBuiltinSymbolLike(program.FromContext(&ctx), ctx.TypeChecker, t, "Function") {
				return true
			}

			return len(utils.GetCallSignatures(ctx.TypeChecker, t)) > 0
		}

		isBind := func(node *ast.Node) bool {
			node = ast.SkipParentheses(node)
			if ast.IsPropertyAccessExpression(node) {
				node = node.AsPropertyAccessExpression().Name()
			}
			return ast.IsIdentifier(node) && node.AsIdentifier().Text == "bind"
		}

		isFunction := func(node *ast.Node) bool {
			node = ast.SkipParentheses(node)
			if ast.IsFunctionLike(node) {
				return true
			}
			if ast.IsLiteralExpression(node) {
				return false
			}
			if ast.IsCallExpression(node) {
				return isBind(node.AsCallExpression().Expression) || isFunctionType(node)
			}
			return isFunctionType(node)
		}

		checkImpliedEval := func(
			node *ast.Node,
		) {
			callee := ast.SkipParentheses(node.Expression())
			calleeName := getCalleeName(callee)
			if calleeName == "" {
				return
			}

			if calleeName == "Function" {
				t := ctx.TypeChecker.GetTypeAtLocation(callee)
				symbol := checker.Type_symbol(t)

				if symbol != nil {
					if typeutil.IsBuiltinSymbolLike(program.FromContext(&ctx), ctx.TypeChecker, t, "FunctionConstructor") {
						ctx.ReportNode(node, buildNoFunctionConstructorMessage())
						return
					}
				} else {
					ctx.ReportNode(node, buildNoFunctionConstructorMessage())
					return
				}
			}

			if len(node.Arguments()) == 0 {
				return
			}

			handler := node.Arguments()[0]

			if slices.Contains(evalLikeFunctions, calleeName) && !isFunction(handler) {
				symbol := ctx.TypeChecker.GetSymbolAtLocation(callee)
				if symbol == nil || !utils.Some(symbol.Declarations(), func(d *ast.Node) bool {
					return ast.GetSourceFileOfNode(d) == ctx.SourceFile
				}) {
					ctx.ReportNode(handler, buildNoImpliedEvalErrorMessage())
				}
			}
		}

		return rule.RuleListeners{
			ast.KindCallExpression: checkImpliedEval,
			ast.KindNewExpression:  checkImpliedEval,
		}
	},
})
