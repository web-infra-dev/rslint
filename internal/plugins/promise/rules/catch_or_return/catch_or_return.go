package catch_or_return

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed catch_or_return.schema.json
var schemaJSON []byte

const skipTransparent = ast.OEKParentheses

type Options struct {
	AllowThen         bool
	AllowThenStrict   bool
	AllowFinally      bool
	TerminationMethod []string
}

var defaultOptions = Options{TerminationMethod: []string{"catch"}}

func parseOptions(options []any) Options {
	opts := defaultOptions
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	opts.AllowThen, _ = optsMap["allowThen"].(bool)
	opts.AllowThenStrict, _ = optsMap["allowThenStrict"].(bool)
	opts.AllowFinally, _ = optsMap["allowFinally"].(bool)
	switch v := optsMap["terminationMethod"].(type) {
	case string:
		opts.TerminationMethod = []string{v}
	case []interface{}:
		if methods := utils.ToStringSlice(v); methods != nil {
			opts.TerminationMethod = methods
		}
	}
	return opts
}

func getOptions(ctx rule.RuleContext, options []any) Options {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() Options {
		return parseOptions(options)
	})
}

func buildTerminationMessage(methods []string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "terminationMethod",
		Description: "Expected " + strings.Join(methods, ",") + "() or return",
	}
}

// isAllowedPromiseTermination mirrors eslint-plugin-promise's isAllowedPromiseTermination.
func isAllowedPromiseTermination(expression *ast.Node, opts Options) bool {
	if expression == nil || !ast.IsCallExpression(expression) {
		return false
	}
	call := expression.AsCallExpression()
	callee := promiseutil.UnwrapParensPreservingChain(call.Expression)

	// somePromise.then(a, b) — allowThen / allowThenStrict
	// somePromise.catch().finally(fn) — allowFinally
	// somePromise.catch() — matches terminationMethod list
	// somePromise['catch']() — upstream explicit string-literal catch termination
	if callee != nil && (ast.IsPropertyAccessExpression(callee) || ast.IsElementAccessExpression(callee)) {
		var receiverNode, elemArgNode *ast.Node
		if ast.IsPropertyAccessExpression(callee) {
			receiverNode = callee.AsPropertyAccessExpression().Expression
		} else {
			elem := callee.AsElementAccessExpression()
			receiverNode = elem.Expression
			elemArgNode = ast.SkipOuterExpressions(elem.ArgumentExpression, skipTransparent)
		}

		if name := promiseutil.MemberPropertyName(callee); name != "" {
			if (opts.AllowThen || opts.AllowThenStrict) && name == "then" && call.Arguments != nil && len(call.Arguments.Nodes) == 2 {
				if opts.AllowThen && !opts.AllowThenStrict {
					return true
				}
				// allowThenStrict: first argument must be null literal
				firstArg := ast.SkipOuterExpressions(call.Arguments.Nodes[0], skipTransparent)
				if firstArg != nil && firstArg.Kind == ast.KindNullKeyword {
					return true
				}
			}

			// somePromise.catch().finally(fn) — allowFinally falls through to terminationMethod
			// if the recursive check fails, matching upstream's sequential-if semantics.
			if opts.AllowFinally && name == "finally" {
				receiver := promiseutil.UnwrapParensPreservingChain(receiverNode)
				if receiver != nil && promiseutil.IsPromiseLikeCall(receiver) && isAllowedPromiseTermination(receiver, opts) {
					return true
				}
			}

			for _, method := range opts.TerminationMethod {
				if name == method {
					return true
				}
			}
		}

		if elemArgNode != nil && elemArgNode.Kind == ast.KindStringLiteral &&
			elemArgNode.Text() == "catch" {
			return true
		}
	}

	// cy.get().then(a, b) — Cypress chains
	return promiseutil.IsMemberCallWithObjectName("cy", expression)
}

var CatchOrReturnRule = rule.Rule{
	Name:   "promise/catch-or-return",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !promiseutil.MayHavePromiseLikeCall(ctx) {
			return nil
		}
		ruleCtx := ctx
		opts := getOptions(ruleCtx, options)
		return rule.RuleListeners{
			ast.KindExpressionStatement: func(node *ast.Node) {
				expr := ast.SkipOuterExpressions(node.AsExpressionStatement().Expression, skipTransparent)
				// In ESTree, an optional chain at the ExpressionStatement level is a
				// ChainExpression rather than a CallExpression, so upstream's
				// isPromise(node.expression) rejects it.
				if expr == nil || ast.IsOptionalChain(expr) || !promiseutil.IsPromiseLikeCall(expr) {
					return
				}
				if isAllowedPromiseTermination(expr, opts) {
					return
				}
				ruleCtx.ReportNode(node, buildTerminationMessage(opts.TerminationMethod))
			},
		}
	},
}
