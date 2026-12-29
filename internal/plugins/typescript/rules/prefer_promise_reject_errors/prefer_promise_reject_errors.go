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

func getParsedOptions(ctx rule.RuleContext, options []any) PreferPromiseRejectErrorsOptions {
	if len(options) == 0 {
		return PreferPromiseRejectErrorsOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() PreferPromiseRejectErrorsOptions {
		return parseOptions(options)
	})
}

type candidateExecutor struct {
	newExpr    *ast.Node
	rejectName string
}

type ruleRunner struct {
	ctx      rule.RuleContext
	prog     *program.Program
	opts     PreferPromiseRejectErrorsOptions
	stackBuf [2]candidateExecutor
	stack    []candidateExecutor
}

func (r *ruleRunner) checkRejectCall(callExpression *ast.CallExpression) {
	if callExpression.Arguments != nil && len(callExpression.Arguments.Nodes) != 0 {
		argument := callExpression.Arguments.Nodes[0]
		t := r.ctx.TypeChecker.GetTypeAtLocation(argument)

		if (len(r.opts.Allow) > 0 && typeutil.TypeMatchesSomeSpecifier(t, r.opts.Allow, nil, r.prog)) ||
			(r.opts.AllowThrowingAny && utils.IsTypeAnyType(t)) ||
			(r.opts.AllowThrowingUnknown && utils.IsTypeUnknownType(t)) ||
			typeutil.IsErrorLike(r.prog, r.ctx.TypeChecker, t) ||
			typeutil.IsReadonlyErrorLike(r.prog, r.ctx.TypeChecker, t) {
			return
		}
	} else if r.opts.AllowEmptyReject {
		return
	}
	r.ctx.ReportNode(&callExpression.Node, buildRejectAnErrorMessage())
}

func (r *ruleRunner) typeAtLocationIsLikePromise(node *ast.Node) bool {
	t := r.ctx.TypeChecker.GetTypeAtLocation(node)
	return typeutil.IsPromiseConstructorLike(r.prog, r.ctx.TypeChecker, t) || typeutil.IsPromiseLike(r.prog, r.ctx.TypeChecker, t)
}

func (r *ruleRunner) onNewExpression(node *ast.Node) {
	newExpr := node.AsNewExpression()
	if newExpr == nil || newExpr.Arguments == nil || len(newExpr.Arguments.Nodes) == 0 {
		return
	}
	executor := ast.SkipParentheses(newExpr.Arguments.Nodes[0])
	if executor == nil || (!ast.IsFunctionExpression(executor) && !ast.IsArrowFunction(executor)) {
		return
	}
	params := executor.Parameters()
	if len(params) < 2 {
		return
	}
	rejectParam := params[1].AsParameterDeclaration()
	if rejectParam == nil || !ast.IsIdentifier(rejectParam.Name()) || rejectParam.Initializer != nil || rejectParam.DotDotDotToken != nil {
		return
	}
	r.stack = append(r.stack, candidateExecutor{
		newExpr:    node,
		rejectName: rejectParam.Name().Text(),
	})
}

func (r *ruleRunner) onNewExpressionExit(node *ast.Node) {
	if n := len(r.stack); n > 0 && r.stack[n-1].newExpr == node {
		r.stack = r.stack[:n-1]
	}
}

func (r *ruleRunner) onCallExpression(node *ast.Node) {
	expr := node.AsCallExpression()
	callee := ast.SkipParentheses(expr.Expression)

	// Promise.reject(...)
	switch callee.Kind {
	case ast.KindPropertyAccessExpression:
		name := callee.Name()
		if name != nil && name.Text() == "reject" && r.typeAtLocationIsLikePromise(callee.Expression()) {
			r.checkRejectCall(expr)
		}
	case ast.KindElementAccessExpression:
		var methodName string
		arg := callee.AsElementAccessExpression().ArgumentExpression
		if arg != nil && ast.IsStringOrNumericLiteralLike(arg) {
			methodName = arg.Text()
		} else {
			// TODO(port): getStaticMemberAccessValue -> GetAccessedPropertyName is an
			// enhancement, we should probably add tests for it
			methodName, _ = checker.Checker_getAccessedPropertyName(r.ctx.TypeChecker, callee)
		}
		if methodName == "reject" && r.typeAtLocationIsLikePromise(callee.Expression()) {
			r.checkRejectCall(expr)
		}
	case ast.KindIdentifier:
		// reject(...)
		if len(r.stack) == 0 {
			return
		}
		calleeName := callee.AsIdentifier().Text
		matchesExecutor := false
		for i := len(r.stack) - 1; i >= 0; i-- {
			if r.stack[i].rejectName == calleeName {
				matchesExecutor = true
				break
			}
		}
		if !matchesExecutor {
			return
		}

		symbol := r.ctx.TypeChecker.GetSymbolAtLocation(callee)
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

		if !typeutil.IsPromiseConstructorLike(r.prog, r.ctx.TypeChecker, r.ctx.TypeChecker.GetTypeAtLocation(parentNode.Expression())) {
			return
		}

		r.checkRejectCall(expr)
	}
}

var PreferPromiseRejectErrorsRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-promise-reject-errors",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		r := &ruleRunner{
			ctx:  ctx,
			prog: program.FromContext(&ctx),
			opts: getParsedOptions(ctx, options),
		}
		r.stack = r.stackBuf[:0]
		// Executor tracking requires a `new` expression; `new` is a reserved
		// keyword and cannot appear via escapes in valid syntax. Skipping the
		// NewExpression enter/exit pair on files without `new` preserves the
		// linter's enter-only simpleVisitor fast path.
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "new") {
			return rule.RuleListeners{
				ast.KindCallExpression: r.onCallExpression,
			}
		}
		return rule.RuleListeners{
			ast.KindNewExpression:                      r.onNewExpression,
			rule.ListenerOnExit(ast.KindNewExpression): r.onNewExpressionExit,
			ast.KindCallExpression:                     r.onCallExpression,
		}
	},
})
