package prefer_promise_reject_errors

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed prefer_promise_reject_errors.schema.json
var schemaJSON []byte

func buildRejectAnErrorMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "rejectAnError",
		Description: "Expected the Promise rejection reason to be an Error.",
	}
}

type PreferPromiseRejectErrorsOptions struct {
	Allow                []typeutil.TypeOrValueSpecifier
	AllowEmptyReject     bool
	AllowThrowingAny     bool
	AllowThrowingUnknown bool
}

func parseOptions(options []any) PreferPromiseRejectErrorsOptions {
	opts := PreferPromiseRejectErrorsOptions{
		Allow: []typeutil.TypeOrValueSpecifier{},
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allow"]); specifiers != nil {
		opts.Allow = specifiers
	}
	if value, ok := optsMap["allowEmptyReject"].(bool); ok {
		opts.AllowEmptyReject = value
	}
	if value, ok := optsMap["allowThrowingAny"].(bool); ok {
		opts.AllowThrowingAny = value
	}
	if value, ok := optsMap["allowThrowingUnknown"].(bool); ok {
		opts.AllowThrowingUnknown = value
	}
	return opts
}

var PreferPromiseRejectErrorsRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-promise-reject-errors",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		prog := program.FromContext(&ctx)
		checkRejectCall := func(callExpression *ast.CallExpression) {
			if callExpression.Arguments != nil && len(callExpression.Arguments.Nodes) != 0 {
				argument := callExpression.Arguments.Nodes[0]
				t := ctx.TypeChecker.GetTypeAtLocation(argument)

				if (len(opts.Allow) > 0 && typeutil.TypeMatchesSomeSpecifier(t, opts.Allow, nil, prog)) ||
					(opts.AllowThrowingAny && utils.IsTypeAnyType(t)) ||
					(opts.AllowThrowingUnknown && utils.IsTypeUnknownType(t)) ||
					typeutil.IsErrorLike(prog, ctx.TypeChecker, t) ||
					typeutil.IsReadonlyErrorLike(prog, ctx.TypeChecker, t) {
					return
				}
			} else if opts.AllowEmptyReject {
				return
			}
			ctx.ReportNode(&callExpression.Node, buildRejectAnErrorMessage())
		}

		typeAtLocationIsLikePromise := func(node *ast.Node) bool {
			t := ctx.TypeChecker.GetTypeAtLocation(node)
			return (typeutil.IsPromiseConstructorLike(program.FromContext(&ctx), ctx.TypeChecker, t) || typeutil.IsPromiseLike(program.FromContext(&ctx), ctx.TypeChecker, t))
		}

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				expr := node.AsCallExpression()
				callee := ast.SkipParentheses(expr.Expression)

				// Promise.reject(...)
				if ast.IsAccessExpression(callee) {
					// TODO(port): getStaticMemberAccessValue -> GetAccessedPropertyName is an
					// enhancement, we should probably add tests for it
					methodName, _ := checker.Checker_getAccessedPropertyName(ctx.TypeChecker, callee)
					if methodName == "reject" && typeAtLocationIsLikePromise(callee.Expression()) {
						checkRejectCall(expr)
					}
					// reject(...)
				} else if ast.IsIdentifier(callee) {
					symbol := ctx.TypeChecker.GetSymbolAtLocation(callee)
					if symbol == nil {
						return
					}
					param := symbol.ValueDeclaration()

					if param == nil || !ast.IsParameterDeclaration(param) {
						return
					}

					parentNode := param.Parent
					if !ast.IsFunctionExpression(parentNode) && !ast.IsArrowFunction(parentNode) {
						return
					}

					params := parentNode.Parameters()
					if len(params) < 2 {
						return
					}

					rejectParam := params[1].AsParameterDeclaration()
					// Upstream only tracks an identifier parameter, not an assignment
					// pattern, rest element, or destructuring pattern.
					if !ast.IsIdentifier(rejectParam.Name()) || rejectParam.Initializer != nil || rejectParam.DotDotDotToken != nil {
						return
					}
					// The resolved call symbol identifies this executor's parameter,
					// but TypeScript can give duplicate parameters separate symbols.
					// Within that same executor, equal parameter names share a JS
					// binding even when ValueDeclaration selects the first parameter.
					if !ast.IsIdentifier(param.Name()) || param.Name().Text() != rejectParam.Name().Text() {
						return
					}

					executor := parentNode
					parentNode = parentNode.Parent
					for parentNode != nil && ast.IsParenthesizedExpression(parentNode) {
						parentNode = parentNode.Parent
					}
					if parentNode == nil || !ast.IsNewExpression(parentNode) {
						return
					}
					arguments := parentNode.AsNewExpression().Arguments
					if arguments == nil || len(arguments.Nodes) == 0 || ast.SkipParentheses(arguments.Nodes[0]) != executor {
						return
					}

					if !typeutil.IsPromiseConstructorLike(program.FromContext(&ctx), ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(parentNode.Expression())) {
						return
					}

					checkRejectCall(expr)
				}
			},
		}
	},
})
