package no_promise_in_callback

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_promise_in_callback.schema.json
var schemaJSON []byte

const skipTransparent = ast.OEKParentheses

type Options struct {
	ExemptDeclarations bool
}

func parseOptions(options []any) Options {
	opts := Options{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	opts.ExemptDeclarations, _ = optsMap["exemptDeclarations"].(bool)
	return opts
}

func messageAvoidPromiseInCallback() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "avoidPromiseInCallback",
		Description: "Avoid using promises inside of callbacks.",
	}
}

func isReturnExpression(node *ast.Node) bool {
	current := ast.WalkUpParenthesizedExpressions(node.Parent)
	// In ESTree, an optional chain wraps the call in a ChainExpression, so
	// CallExpression.parent is ChainExpression rather than ReturnStatement.
	// Parentheses around the receiver (`return (foo?.bar).then(cb)`) terminate
	// the optional chain, leaving node itself non-optional (ast.IsOptionalChain == false).
	return current != nil && current.Kind == ast.KindReturnStatement && !ast.IsOptionalChain(node)
}

func isPromiseCallback(node *ast.Node) bool {
	if node == nil || (node.Kind != ast.KindFunctionExpression && node.Kind != ast.KindArrowFunction) {
		return false
	}
	parent := ast.WalkUpParenthesizedExpressions(node.Parent)
	if parent == nil || !ast.IsCallExpression(parent) {
		return false
	}
	name := promiseutil.MemberPropertyName(promiseutil.UnwrapParensPreservingChain(parent.AsCallExpression().Expression))
	return name == "then" || name == "catch"
}

func firstParameterName(node *ast.Node) string {
	if node == nil || node.Parameters() == nil || len(node.Parameters()) == 0 {
		return ""
	}
	param := node.Parameters()[0]
	if param == nil || !ast.IsParameterDeclaration(param) {
		return ""
	}
	if param.Parent != nil && ast.IsParameterPropertyDeclaration(param, param.Parent) {
		return ""
	}
	decl := param.AsParameterDeclaration()
	if decl.Initializer != nil || decl.DotDotDotToken != nil {
		return ""
	}
	name := decl.Name()
	if name != nil && ast.IsIdentifier(name) {
		return name.AsIdentifier().Text
	}
	return ""
}

func isCallbackContainer(node *ast.Node, opts Options) bool {
	if node == nil || isPromiseCallback(node) {
		return false
	}

	// Object/class methods, accessors, and constructors are callback containers
	// too: in ESTree their bodies are FunctionExpressions, so upstream flags a
	// method whose first parameter is err/error. tsgo represents them as
	// dedicated declaration kinds, so enumerate them here. exemptDeclarations
	// only affects FunctionDeclaration, matching upstream.
	isFunction := node.Kind == ast.KindFunctionExpression || node.Kind == ast.KindArrowFunction ||
		node.Kind == ast.KindMethodDeclaration || node.Kind == ast.KindGetAccessor ||
		node.Kind == ast.KindSetAccessor || node.Kind == ast.KindConstructor ||
		(!opts.ExemptDeclarations && node.Kind == ast.KindFunctionDeclaration)
	if !isFunction {
		return false
	}

	name := firstParameterName(node)
	return name == "err" || name == "error"
}

func findCallbackAncestor(node *ast.Node, opts Options) *ast.Node {
	for current := node.Parent; current != nil; current = current.Parent {
		if isCallbackContainer(current, opts) {
			return current
		}
	}
	return nil
}

var NoPromiseInCallbackRule = rule.Rule{
	Name:   "promise/no-promise-in-callback",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !promiseutil.MayHavePromiseLikeCall(ctx) ||
			!utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "err", "error") {
			return nil
		}
		ruleCtx := ctx
		opts := parseOptions(options)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				if !promiseutil.IsPromiseLikeCall(node) || isReturnExpression(node) {
					return
				}
				if findCallbackAncestor(node, opts) == nil {
					return
				}
				callee := ast.SkipOuterExpressions(node.AsCallExpression().Expression, skipTransparent)
				if callee == nil {
					callee = node
				}
				ruleCtx.ReportNode(callee, messageAvoidPromiseInCallback())
			},
		}
	},
}
