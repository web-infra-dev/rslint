package only_throw_error

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed only_throw_error.schema.json
var schemaJSON []byte

type OnlyThrowErrorOptions struct {
	Allow                []typeutil.TypeOrValueSpecifier
	AllowRethrowing      bool
	AllowThrowingAny     bool
	AllowThrowingUnknown bool
}

type cachedOptions OnlyThrowErrorOptions

var defaultOnlyThrowErrorOptions = OnlyThrowErrorOptions{
	AllowRethrowing:      true,
	AllowThrowingAny:     true,
	AllowThrowingUnknown: true,
}

func parseOptions(options []any) OnlyThrowErrorOptions {
	opts := defaultOnlyThrowErrorOptions
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allow"]); specifiers != nil {
		opts.Allow = specifiers
	}
	if value, ok := optsMap["allowRethrowing"].(bool); ok {
		opts.AllowRethrowing = value
	}
	if value, ok := optsMap["allowThrowingAny"].(bool); ok {
		opts.AllowThrowingAny = value
	}
	if value, ok := optsMap["allowThrowingUnknown"].(bool); ok {
		opts.AllowThrowingUnknown = value
	}
	return opts
}

func buildObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "object",
		Description: "Expected an error object to be thrown.",
	}
}
func buildUndefMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "undef",
		Description: "Do not throw undefined.",
	}
}

// isRethrownError checks if the thrown expression is a variable caught in a
// catch clause or as a parameter of a Promise .catch()/.then() rejection handler.
func isRethrownError(ctx rule.RuleContext, expr *ast.Node) bool {
	expr = ast.SkipParentheses(expr)
	if !ast.IsIdentifier(expr) {
		return false
	}

	symbol := ctx.TypeChecker.GetSymbolAtLocation(expr)
	if symbol == nil {
		return false
	}

	decl := symbol.ValueDeclaration()
	if decl == nil {
		return false
	}

	// Case 1: try { ... } catch (e) { throw e; }
	// In TS compiler AST, the catch variable's ValueDeclaration is a
	// VariableDeclaration whose parent is the CatchClause.
	if decl.Parent != nil && decl.Parent.Kind == ast.KindCatchClause {
		return true
	}

	// Case 2: promise.catch(e => { throw e; })
	//         promise.then(onFulfilled, e => { throw e; })
	// The parameter's ValueDeclaration is a Parameter node.
	if decl.Kind != ast.KindParameter {
		return false
	}

	paramDecl := decl.AsParameterDeclaration()
	// Only a plain identifier parameter (not rest, defaulted, or destructured)
	// directly rethrows the caught rejection reason (matching upstream's
	// `def.node.params[0] === def.name`).
	if paramDecl.DotDotDotToken != nil ||
		paramDecl.Initializer != nil ||
		paramDecl.Name() == nil ||
		paramDecl.Name().Kind != ast.KindIdentifier {
		return false
	}

	// The parameter's parent should be an arrow function
	funcNode := decl.Parent
	if funcNode == nil || funcNode.Kind != ast.KindArrowFunction {
		return false
	}

	// The parameter must be the first parameter of the arrow function
	params := funcNode.Parameters()
	if len(params) == 0 || params[0] != decl {
		return false
	}

	// The arrow function must be a direct argument to a call expression
	// (unwrapping any surrounding ParenthesizedExpressions, which ESTree elides).
	argNode := funcNode
	for argNode.Parent != nil && argNode.Parent.Kind == ast.KindParenthesizedExpression {
		argNode = argNode.Parent
	}
	callNode := argNode.Parent
	if callNode == nil || callNode.Kind != ast.KindCallExpression {
		return false
	}

	callExpr := callNode.AsCallExpression()
	callee := ast.SkipParentheses(callExpr.Expression)

	if !ast.IsAccessExpression(callee) {
		return false
	}

	propertyName, found := checker.Checker_getAccessedPropertyName(ctx.TypeChecker, callee)
	if !found {
		return false
	}

	if callExpr.Arguments == nil {
		return false
	}
	args := callExpr.Arguments.Nodes
	var onRejected *ast.Node

	switch propertyName {
	case "catch":
		// promise.catch(handler)
		// If first arg is spread, we can't determine the handler
		if len(args) >= 1 && !ast.IsSpreadElement(args[0]) {
			onRejected = args[0]
		}
	case "then":
		// promise.then(onFulfilled, handler)
		// Need at least 2 args, and neither of the first two can be spread
		if len(args) >= 2 && !ast.IsSpreadElement(args[0]) && !ast.IsSpreadElement(args[1]) {
			onRejected = args[1]
		}
	default:
		return false
	}

	// The arrow function must be the onRejected handler
	if onRejected != argNode {
		return false
	}

	// Verify the object is actually thenable (has a `then` method)
	objectNode := callee.Expression()
	objectType := ctx.TypeChecker.GetTypeAtLocation(objectNode)
	return utils.IsThenableType(ctx.TypeChecker, objectNode, objectType)
}

var OnlyThrowErrorRule = rule.CreateRule(rule.Rule{
	Name:             "only-throw-error",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts OnlyThrowErrorOptions
		if len(options) == 0 {
			opts = defaultOnlyThrowErrorOptions
		} else {
			opts = OnlyThrowErrorOptions(rule.CachedByOptions(ctx, options, func() cachedOptions {
				return cachedOptions(parseOptions(options))
			}))
		}

		return rule.RuleListeners{
			ast.KindThrowStatement: func(node *ast.Node) {
				expr := node.Expression()

				if opts.AllowRethrowing && isRethrownError(ctx, expr) {
					return
				}

				t := ctx.TypeChecker.GetTypeAtLocation(expr)

				if len(opts.Allow) > 0 && typeutil.TypeMatchesSomeSpecifier(t, opts.Allow, nil, program.FromContext(&ctx)) {
					return
				}

				if utils.IsTypeFlagSet(t, checker.TypeFlagsUndefined) {
					ctx.ReportNode(expr, buildUndefMessage())
					return
				}

				if opts.AllowThrowingAny && utils.IsTypeAnyType(t) {
					return
				}

				if opts.AllowThrowingUnknown && utils.IsTypeUnknownType(t) {
					return
				}

				if typeutil.IsErrorLike(program.FromContext(&ctx), ctx.TypeChecker, t) {
					return
				}

				ctx.ReportNode(expr, buildObjectMessage())
			},
		}
	},
})
