package no_return_wrap

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_return_wrap.schema.json
var schemaJSON []byte

const skipTransparent = ast.OEKParentheses

type Options struct {
	AllowReject bool
}

func parseOptions(options []any) Options {
	opts := Options{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	opts.AllowReject, _ = optsMap["allowReject"].(bool)
	return opts
}

func buildResolveMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "resolve",
		Description: "Avoid wrapping return values in Promise.resolve",
	}
}

func buildRejectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "reject",
		Description: "Expected throw instead of Promise.reject",
	}
}

func checkCallExpression(ctx rule.RuleContext, opts Options, callNode *ast.Node, reportNode *ast.Node) {
	// Verify callee is Promise.resolve or Promise.reject before walking parent
	// chains in isInPromise on every return/arrow call expression.
	// Bail on optional calls: Promise.resolve?.()
	if callNode.AsCallExpression().QuestionDotToken != nil {
		return
	}
	callee := ast.SkipOuterExpressions(callNode.AsCallExpression().Expression, skipTransparent)
	if callee == nil || !ast.IsPropertyAccessExpression(callee) {
		return
	}
	prop := callee.AsPropertyAccessExpression()
	if prop.QuestionDotToken != nil {
		return
	}
	name := prop.Name()
	if name == nil || !ast.IsIdentifier(name) {
		return
	}
	method := name.AsIdentifier().Text
	if method != "resolve" && (method != "reject" || opts.AllowReject) {
		return
	}
	object := ast.SkipOuterExpressions(prop.Expression, skipTransparent)
	if object == nil || !ast.IsIdentifier(object) || object.AsIdentifier().Text != "Promise" {
		return
	}
	if !isInPromise(reportNode) {
		return
	}
	if method == "resolve" {
		ctx.ReportNode(reportNode, buildResolveMessage())
	} else {
		ctx.ReportNode(reportNode, buildRejectMessage())
	}
}

func isInPromise(node *ast.Node) bool {
	functionNode := nearestFunctionBoundary(node)
	if functionNode == nil {
		return false
	}
	for {
		parent := functionNode.Parent
		for parent != nil && ast.IsOuterExpression(parent, skipTransparent) {
			parent = parent.Parent
		}
		if parent == nil || !ast.IsPropertyAccessExpression(parent) {
			break
		}
		prop := parent.AsPropertyAccessExpression()
		if ast.SkipOuterExpressions(prop.Expression, skipTransparent) != functionNode {
			break
		}
		name := prop.Name()
		if name == nil || !ast.IsIdentifier(name) || name.AsIdentifier().Text != "bind" {
			break
		}
		call := parent.Parent
		for call != nil && ast.IsOuterExpression(call, skipTransparent) {
			call = call.Parent
		}
		if call == nil || !ast.IsCallExpression(call) || ast.SkipOuterExpressions(call.AsCallExpression().Expression, skipTransparent) != parent {
			break
		}
		functionNode = call
	}
	cur := functionNode.Parent
	for cur != nil && ast.IsOuterExpression(cur, skipTransparent) {
		cur = cur.Parent
	}
	return cur != nil && promiseutil.IsPromiseLikeCall(cur)
}

// nearestFunctionBoundary mirrors eslint-plugin-promise's no-return-wrap,
// which only considers ArrowFunctionExpression/FunctionExpression ancestors
// (filtering out FunctionDeclaration) when locating the enclosing function.
func nearestFunctionBoundary(node *ast.Node) *ast.Node {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindFunctionExpression,
			ast.KindArrowFunction,
			ast.KindMethodDeclaration,
			ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindConstructor:
			return cur
		}
	}
	return nil
}

func isExpressionBodyArrowCall(node *ast.Node) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	parent := node.Parent
	for parent != nil && ast.IsOuterExpression(parent, skipTransparent) {
		parent = parent.Parent
	}
	if parent == nil || parent.Kind != ast.KindArrowFunction {
		return false
	}
	return ast.SkipOuterExpressions(parent.Body(), skipTransparent) == node
}

var NoReturnWrapRule = rule.Rule{
	Name:   "promise/no-return-wrap",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !promiseutil.MayHavePromise(ctx) {
			return nil
		}
		opts := parseOptions(options)
		if opts.AllowReject {
			if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "resolve") {
				return nil
			}
		} else if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "resolve", "reject") {
			return nil
		}
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindReturnStatement: func(node *ast.Node) {
				arg := node.AsReturnStatement().Expression
				if arg != nil {
					arg = ast.SkipOuterExpressions(arg, skipTransparent)
				}
				if arg == nil || !ast.IsCallExpression(arg) {
					return
				}
				checkCallExpression(ruleCtx, opts, arg, node)
			},
			ast.KindCallExpression: func(node *ast.Node) {
				if isExpressionBodyArrowCall(node) {
					checkCallExpression(ruleCtx, opts, node, node)
				}
			},
		}
	},
}
