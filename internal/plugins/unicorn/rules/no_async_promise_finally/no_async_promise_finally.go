package no_async_promise_finally

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

const messageID = "no-async-promise-finally"

var message = rule.RuleMessage{
	Id:          messageID,
	Description: "Do not pass an async function to `Promise#finally()`.",
}

// NoAsyncPromiseFinallyRule disallows async Promise#finally callbacks.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v75.0.0/rules/no-async-promise-finally.js
var NoAsyncPromiseFinallyRule = rule.Rule{
	Name:   "unicorn/no-async-promise-finally",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		hasFinally := utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "finally")
		if !hasFinally && ctx.SourceFile != nil && strings.IndexByte(ctx.SourceFile.Text(), '[') < 0 {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				arguments := node.Arguments()
				if len(arguments) == 0 || arguments[0] == nil ||
					arguments[0].Kind == ast.KindSpreadElement {
					return
				}

				callback := arguments[0]
				if !couldBeAsyncFinallyCallback(callback) {
					return
				}

				call := node.AsCallExpression()
				callee := utils.ESTreeRuntimeExpression(call.Expression)
				if callee == nil || !ast.IsAccessExpression(callee) {
					return
				}

				var propertyName string
				var ok bool
				if callee.Kind == ast.KindElementAccessExpression {
					propertyName, ok = rulectx.For(ruleCtx).EvalAccessExpressionName(callee)
				} else {
					if !hasFinally {
						return
					}
					propertyName, ok = utils.AccessExpressionStaticName(callee)
				}
				if !ok || propertyName != "finally" {
					return
				}

				receiver := utils.ESTreeRuntimeExpression(utils.AccessExpressionObject(callee))
				if receiver == nil || !isAsyncFinallyCallback(ruleCtx, callback) {
					return
				}

				if isDefinitelyNonPromiseReceiver(ruleCtx, receiver) {
					return
				}

				ruleCtx.ReportNode(utils.ESTreeRuntimeExpression(callback), message)
			},
		}
	},
}

func couldBeAsyncFinallyCallback(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	return ast.IsIdentifier(node) || isAsyncNonGeneratorFunction(node)
}

func isAsyncFinallyCallback(ctx rule.RuleContext, node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)

	if isAsyncNonGeneratorFunction(node) {
		return true
	}

	if initializer := utils.GetConstVariableInitializer(node, ctx.TypeChecker); initializer != nil &&
		isAsyncNonGeneratorFunction(initializer) {
		return true
	}

	return isAsyncFunctionReference(ctx, node)
}

func isAsyncFunctionReference(ctx rule.RuleContext, node *ast.Node) bool {
	if node == nil || !ast.IsIdentifier(node) || ctx.Refs == nil {
		return false
	}

	symbol := ctx.Refs.Resolve(node)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return false
	}

	declaration := symbol.Declarations()[0]
	if declaration == nil ||
		(declaration.Kind != ast.KindFunctionDeclaration &&
			declaration.Kind != ast.KindFunctionExpression) {
		return false
	}
	return isAsyncNonGeneratorFunction(declaration)
}

func isAsyncNonGeneratorFunction(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)

	switch node.Kind {
	case ast.KindArrowFunction:
		return ast.IsAsyncFunction(node)
	case ast.KindFunctionExpression:
		return ast.IsAsyncFunction(node) &&
			node.AsFunctionExpression().AsteriskToken == nil
	case ast.KindFunctionDeclaration:
		return ast.IsAsyncFunction(node) &&
			node.AsFunctionDeclaration().AsteriskToken == nil
	default:
		return false
	}
}

func isDefinitelyNonPromiseReceiver(ctx rule.RuleContext, node *ast.Node) bool {
	if ctx.TypeChecker == nil {
		return false
	}

	typ := ctx.TypeChecker.GetNonNullableType(ctx.TypeChecker.GetTypeAtLocation(node))

	sawPromise := false
	sawNonPromise := false
	for _, part := range utils.UnionTypeParts(typ) {
		if utils.IsTypeFlagSet(part, checker.TypeFlagsAny|checker.TypeFlagsUnknown) ||
			utils.IsIntrinsicErrorType(part) {
			return false
		}

		if ctx.TypeChecker.GetPromisedTypeOfPromise(part) != nil {
			sawPromise = true
		} else {
			sawNonPromise = true
		}
		if sawPromise && sawNonPromise {
			return false
		}
	}

	return sawNonPromise
}
