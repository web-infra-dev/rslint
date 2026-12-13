package no_floating_promises

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_floating_promises.schema.json
var schemaJSON []byte

type NoFloatingPromisesOptions struct {
	AllowForKnownSafeCalls    []typeutil.TypeOrValueSpecifier
	AllowForKnownSafePromises []typeutil.TypeOrValueSpecifier
	CheckThenables            bool
	IgnoreIIFE                bool
	IgnoreVoid                bool
}

func parseOptions(options []any) NoFloatingPromisesOptions {
	opts := NoFloatingPromisesOptions{
		AllowForKnownSafeCalls:    []typeutil.TypeOrValueSpecifier{},
		AllowForKnownSafePromises: []typeutil.TypeOrValueSpecifier{},
		IgnoreVoid:                true,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allowForKnownSafeCalls"]); specifiers != nil {
		opts.AllowForKnownSafeCalls = specifiers
	}
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allowForKnownSafePromises"]); specifiers != nil {
		opts.AllowForKnownSafePromises = specifiers
	}
	if value, ok := optsMap["checkThenables"].(bool); ok {
		opts.CheckThenables = value
	}
	if value, ok := optsMap["ignoreIIFE"].(bool); ok {
		opts.IgnoreIIFE = value
	}
	if value, ok := optsMap["ignoreVoid"].(bool); ok {
		opts.IgnoreVoid = value
	}
	return opts
}

var messageBase = "Promises must be awaited, end with a call to .catch, or end with a call to .then with a rejection handler."

var messageBaseVoid = "Promises must be awaited, end with a call to .catch, end with a call to .then with a rejection handler" +
	" or be explicitly marked as ignored with the `void` operator."

var messageRejectionHandler = "A rejection handler that is not a function will be ignored."

func buildFloatingMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floating",
		Description: messageBase,
	}
}
func buildFloatingFixAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingFixAwait",
		Description: "Add await operator.",
	}
}
func buildFloatingFixVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingFixVoid",
		Description: "Add void operator to ignore.",
	}
}
func buildFloatingPromiseArrayMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingPromiseArray",
		Description: "An array of Promises may be unintentional. Consider handling the promises' fulfillment or rejection with Promise.all or similar.",
	}
}
func buildFloatingPromiseArrayVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id: "floatingPromiseArrayVoid",
		Description: "An array of Promises may be unintentional. Consider handling the promises' fulfillment or rejection with Promise.all or similar," +
			" or explicitly marking the expression as ignored with the `void` operator.",
	}
}
func buildFloatingUselessRejectionHandlerMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingUselessRejectionHandler",
		Description: messageBase + " " + messageRejectionHandler,
	}
}
func buildFloatingUselessRejectionHandlerVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingUselessRejectionHandlerVoid",
		Description: messageBaseVoid + " " + messageRejectionHandler,
	}
}
func buildFloatingVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "floatingVoid",
		Description: messageBaseVoid,
	}
}

// Intrinsic types whose apparent type has no symbol, properties, or array/tuple
// structure, so they can never be a Promise, thenable, or array/tuple of Promises.
const nonPromiseTypeFlags = checker.TypeFlagsVoid |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny

func unionTypeParts(t *checker.Type, buf *[1]*checker.Type) []*checker.Type {
	if t == nil {
		return nil
	}
	if checker.Type_flags(t)&checker.TypeFlagsUnion != 0 {
		return t.Types()
	}
	buf[0] = t
	return buf[:]
}

var NoFloatingPromisesRule = rule.CreateRule(rule.Rule{
	Name:             "no-floating-promises",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		isHigherPrecedenceThanUnary := func(node *ast.Node) bool {
			operator := ast.KindUnknown
			if ast.IsBinaryExpression(node) {
				operator = node.AsBinaryExpression().OperatorToken.Kind
			}
			nodePrecedence := ast.GetOperatorPrecedence(node.Kind, operator, ast.OperatorPrecedenceFlagsNone)
			return nodePrecedence > ast.OperatorPrecedenceUnary
		}

		addAwait := func(
			expression *ast.Expression,
			node *ast.ExpressionStatement,
		) []rule.RuleFix {
			if ast.IsVoidExpression(expression) {
				voidTokenRange := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, expression.Pos())
				return []rule.RuleFix{rule.RuleFixReplaceRange(voidTokenRange, "await")}
			}
			if isHigherPrecedenceThanUnary(node.Expression) {
				return []rule.RuleFix{rule.RuleFixInsertBefore(ctx.SourceFile, &node.Node, "await ")}
			}
			return []rule.RuleFix{
				rule.RuleFixInsertBefore(ctx.SourceFile, &node.Node, "await ("),
				rule.RuleFixInsertAfter(expression, ")"),
			}
		}
		hasMatchingSignature := func(
			t *checker.Type,
			matcher func(signature *checker.Signature) bool,
		) bool {
			for _, part := range utils.UnionTypeParts(t) {
				if utils.Some(utils.GetCallSignatures(ctx.TypeChecker, part), matcher) {
					return true
				}
			}

			return false
		}

		isFunctionParam := func(
			param *ast.Symbol,
			node *ast.Node,
		) bool {
			t := checker.Checker_getApparentType(ctx.TypeChecker, ctx.TypeChecker.GetTypeOfSymbolAtLocation(param, node))

			for _, part := range utils.UnionTypeParts(t) {
				if len(utils.GetCallSignatures(ctx.TypeChecker, part)) != 0 {
					return true
				}
			}
			return false
		}
		isPromiseLike := func(node *ast.Node, t *checker.Type) bool {
			if utils.IsTypeFlagSet(t, nonPromiseTypeFlags) {
				return false
			}

			// The highest priority is to allow anything allowlisted
			if len(opts.AllowForKnownSafePromises) > 0 && typeutil.TypeMatchesSomeSpecifier(
				t,
				opts.AllowForKnownSafePromises,
				nil,
				program.FromContext(&ctx),
			) {
				return false
			}

			// Otherwise, we always consider the built-in Promise to be Promise-like...
			apparent := checker.Checker_getApparentType(ctx.TypeChecker, t)
			var singlePart [1]*checker.Type
			typeParts := unionTypeParts(apparent, &singlePart)
			for _, typePart := range typeParts {
				if utils.IsTypeFlagSet(typePart, nonPromiseTypeFlags) {
					continue
				}
				if typeutil.IsPromiseLike(program.FromContext(&ctx), ctx.TypeChecker, typePart) {
					return true
				}
			}

			// ...and only check all Thenables if explicitly told to
			if !opts.CheckThenables {
				return false
			}

			// Modified from tsutils.isThenable() to only consider thenables which can be
			// rejected/caught via a second parameter. Original source (MIT licensed):
			//
			//   https://github.com/ajafff/tsutils/blob/49d0d31050b44b81e918eae4fbaf1dfe7b7286af/util/type.ts#L95-L125
			for _, typePart := range typeParts {
				if utils.IsTypeFlagSet(typePart, nonPromiseTypeFlags) {
					continue
				}
				then := checker.Checker_getPropertyOfType(ctx.TypeChecker, typePart, "then")
				if then == nil {
					continue
				}

				thenType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(then, node)
				if hasMatchingSignature(
					thenType,
					func(signature *checker.Signature) bool {
						params := checker.Signature_parameters(signature)
						return len(params) >= 2 && isFunctionParam(params[0], node) && isFunctionParam(params[1], node)
					}) {
					return true
				}
			}
			return false
		}
		isPromiseArray := func(node *ast.Node, t *checker.Type) bool {
			var singlePart [1]*checker.Type
			for _, typePart := range unionTypeParts(t, &singlePart) {
				if utils.IsTypeFlagSet(typePart, nonPromiseTypeFlags) {
					continue
				}
				apparent := checker.Checker_getApparentType(ctx.TypeChecker, typePart)

				if checker.Checker_isArrayType(ctx.TypeChecker, apparent) {
					arrayType := checker.Checker_getTypeArguments(ctx.TypeChecker, apparent)[0]
					if isPromiseLike(node, arrayType) {
						return true
					}
				}

				if checker.IsTupleType(apparent) {
					for _, tupleElementType := range checker.Checker_getTypeArguments(ctx.TypeChecker, apparent) {
						if isPromiseLike(node, tupleElementType) {
							return true
						}
					}
				}
			}
			return false
		}

		isKnownSafePromiseReturn := func(node *ast.Node) bool {
			if len(opts.AllowForKnownSafeCalls) == 0 || !ast.IsCallExpression(node) {
				return false
			}

			callExpr := node.AsCallExpression()
			t := ctx.TypeChecker.GetTypeAtLocation(callExpr.Expression)

			// Get callee names for matching export aliases
			// e.g., `export { test as it }` where type's symbol is "test" but callee is "it"
			var calleeNames []string
			callee := ast.SkipParentheses(callExpr.Expression)
			if ast.IsIdentifier(callee) {
				calleeNames = append(calleeNames, callee.Text())
			} else if ast.IsPropertyAccessExpression(callee) {
				calleeNames = append(calleeNames, callee.AsPropertyAccessExpression().Name().Text())
			}

			return typeutil.TypeMatchesSomeSpecifierWithCalleeNames(
				t,
				opts.AllowForKnownSafeCalls,
				nil,
				program.FromContext(&ctx),
				calleeNames,
			)
		}

		isAsyncIife := func(node *ast.ExpressionStatement) bool {
			if !ast.IsCallExpression(node.Expression) {
				return false
			}

			callee := ast.SkipParentheses(node.Expression.AsCallExpression().Expression)

			return ast.IsArrowFunction(callee) || ast.IsFunctionExpression(callee)
		}

		isValidRejectionHandler := func(rejectionHandler *ast.Node) bool {
			return len(utils.GetCallSignatures(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(rejectionHandler))) > 0
		}

		var isUnhandledPromise func(
			node *ast.Node,
		) (
			bool, // isUnhandled
			bool, // nonFunctionHandler
			bool, // promiseArray
		)
		isUnhandledPromise = func(
			node *ast.Node,
		) (
			bool, // isUnhandled
			bool, // nonFunctionHandler
			bool, // promiseArray
		) {
			if ast.IsAssignmentExpression(node, false) {
				return false, false, false
			}

			// First, check expressions whose resulting types may not be promise-like
			if ast.IsCommaExpression(node) {
				expr := node.AsBinaryExpression()
				// Any child in a comma expression could return a potentially unhandled
				// promise, so we check them all regardless of whether the final returned
				// value is promise-like.
				isUnhandled, nonFunctionHandler, promiseArray := isUnhandledPromise(expr.Left)
				if isUnhandled {
					return isUnhandled, nonFunctionHandler, promiseArray
				}
				return isUnhandledPromise(expr.Right)
			}

			if ast.IsVoidExpression(node) {
				if opts.IgnoreVoid {
					return false, false, false
				}
				// Similarly, a `void` expression always returns undefined, so we need to
				// see what's inside it without checking the type of the overall expression.
				return isUnhandledPromise(node.Expression())
			}

			// Check the type. At this point it can't be unhandled if it isn't a promise
			// or array thereof.
			nodeType := ctx.TypeChecker.GetTypeAtLocation(node)
			if utils.IsTypeFlagSet(nodeType, nonPromiseTypeFlags) {
				return false, false, false
			}

			if isPromiseArray(node, nodeType) {
				return true, false, true
			}

			// await expression addresses promises, but not promise arrays.
			if ast.IsAwaitExpression(node) {
				// you would think this wouldn't be strictly necessary, since we're
				// anyway checking the type of the expression, but, unfortunately TS
				// reports the result of `await (promise as Promise<number> & number)`
				// as `Promise<number> & number` instead of `number`.
				return false, false, false
			}

			if !isPromiseLike(node, nodeType) {
				return false, false, false
			}

			if ast.IsCallExpression(node) {
				// If the outer expression is a call, a `.catch()` or `.then()` with
				// rejection handler handles the promise.

				callExpr := node.AsCallExpression()
				callee := callExpr.Expression
				if ast.IsAccessExpression(callee) {
					// TODO(port): getStaticMemberAccessValue -> GetAccessedPropertyName is an
					// enhancement, we should probably add tests for it
					// const methodName = getStaticMemberAccessValue(callee, context);
					methodName, _ := checker.Checker_getAccessedPropertyName(ctx.TypeChecker, callee)

					if methodName == "catch" && len(callExpr.Arguments.Nodes) >= 1 {
						if isValidRejectionHandler(callExpr.Arguments.Nodes[0]) {
							return false, false, false
						}
						return true, true, false
					}
					if methodName == "then" && len(callExpr.Arguments.Nodes) >= 2 {
						if isValidRejectionHandler(callExpr.Arguments.Nodes[1]) {
							return false, false, false
						}
						return true, true, false
					}
					// `x.finally()` is transparent to resolution of the promise, so check `x`.
					// ("object" in this context is the `x` in `x.finally()`)
					if methodName == "finally" {
						return isUnhandledPromise(callee.Expression())
					}
				}

				// All other cases are unhandled.
				return true, false, false
			}

			if node.Kind == ast.KindConditionalExpression {
				expr := node.AsConditionalExpression()
				// We must be getting the promise-like value from one of the branches of the
				// ternary. Check them directly.
				isUnhandled, nonFunctionHandler, promiseArray := isUnhandledPromise(expr.WhenFalse)
				if isUnhandled {
					return isUnhandled, nonFunctionHandler, promiseArray
				}
				return isUnhandledPromise(expr.WhenTrue)
			}

			if ast.IsLogicalOrCoalescingBinaryExpression(node) {
				expr := node.AsBinaryExpression()
				isUnhandled, nonFunctionHandler, promiseArray := isUnhandledPromise(expr.Left)
				if isUnhandled {
					return isUnhandled, nonFunctionHandler, promiseArray
				}
				return isUnhandledPromise(expr.Right)
			}

			// Anything else is unhandled.
			return true, false, false
		}

		return rule.RuleListeners{
			ast.KindExpressionStatement: func(node *ast.Node) {
				exprStatement := node.AsExpressionStatement()

				if opts.IgnoreIIFE && isAsyncIife(exprStatement) {
					return
				}

				expression := ast.SkipParentheses(exprStatement.Expression)

				if isKnownSafePromiseReturn(expression) {
					return
				}

				isUnhandled, nonFunctionHandler, promiseArray := isUnhandledPromise(expression)

				if !isUnhandled {
					return
				}
				if promiseArray {
					var msg rule.RuleMessage
					if opts.IgnoreVoid {
						msg = buildFloatingPromiseArrayVoidMessage()
					} else {
						msg = buildFloatingPromiseArrayMessage()
					}
					ctx.ReportNode(node, msg)
				} else if opts.IgnoreVoid {
					var msg rule.RuleMessage
					if nonFunctionHandler {
						msg = buildFloatingUselessRejectionHandlerVoidMessage()
					} else {
						msg = buildFloatingVoidMessage()
					}

					ctx.ReportNodeWithSuggestions(node, msg, rule.RuleSuggestion{
						Message: buildFloatingFixVoidMessage(),
						FixesArr: (func() []rule.RuleFix {
							if isHigherPrecedenceThanUnary(exprStatement.Expression) {
								return []rule.RuleFix{rule.RuleFixInsertBefore(ctx.SourceFile, node, "void ")}
							}
							return []rule.RuleFix{
								rule.RuleFixInsertBefore(ctx.SourceFile, node, "void ("),
								rule.RuleFixInsertAfter(expression, ")"),
							}
						})(),
					}, rule.RuleSuggestion{
						Message:  buildFloatingFixAwaitMessage(),
						FixesArr: addAwait(expression, exprStatement),
					})
				} else {
					var msg rule.RuleMessage
					if nonFunctionHandler {
						msg = buildFloatingUselessRejectionHandlerMessage()
					} else {
						msg = buildFloatingMessage()
					}
					ctx.ReportNodeWithSuggestions(node, msg, rule.RuleSuggestion{
						Message:  buildFloatingFixAwaitMessage(),
						FixesArr: addAwait(expression, exprStatement),
					})
				}
			},
		}
	},
})
