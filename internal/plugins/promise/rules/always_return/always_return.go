package always_return

import (
	"cmp"
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed always_return.schema.json
var schemaJSON []byte

const skipTransparent = ast.OEKParentheses

type Options struct {
	IgnoreLastCallback       bool
	IgnoreAssignmentVariable []string
}

var defaultOptions = Options{IgnoreAssignmentVariable: []string{"globalThis"}}

func parseOptions(options []any) Options {
	opts := defaultOptions
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	opts.IgnoreLastCallback, _ = optsMap["ignoreLastCallback"].(bool)
	if raw, ok := optsMap["ignoreAssignmentVariable"]; ok {
		opts.IgnoreAssignmentVariable = utils.ToStringSlice(raw)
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

func buildThenShouldReturnOrThrowMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "thenShouldReturnOrThrow",
		Description: "Each then() should return a value or throw",
	}
}

func isInlineThenFunctionExpression(node *ast.Node) bool {
	if node == nil || !isFunctionWithBlockStatement(node) {
		return false
	}
	parent := node.Parent
	for parent != nil && ast.IsOuterExpression(parent, skipTransparent) {
		parent = parent.Parent
	}
	if parent == nil || !ast.IsCallExpression(parent) || !promiseutil.IsMemberCall(parent, "then") {
		return false
	}
	args := parent.Arguments()
	if len(args) == 0 {
		return false
	}
	firstArg := ast.SkipOuterExpressions(args[0], skipTransparent)
	return firstArg == node
}

func isFunctionWithBlockStatement(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindFunctionExpression:
		return node.Body() != nil
	case ast.KindArrowFunction:
		body := node.Body()
		return body != nil && body.Kind == ast.KindBlock
	default:
		return false
	}
}

func isLastCallback(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	target := ast.WalkUpParenthesizedExpressions(node.Parent)
	if target == nil {
		return false
	}
	parent := target.Parent
	for parent != nil {
		if ast.IsOuterExpression(parent, skipTransparent) {
			target = parent
			parent = target.Parent
			continue
		}
		switch parent.Kind {
		case ast.KindExpressionStatement:
			return true
		case ast.KindVoidExpression:
			return true
		case ast.KindAwaitExpression:
			target = parent
			parent = target.Parent
			continue
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin == nil || bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindCommaToken {
				return false
			}
			if bin.Right != target {
				return true
			}
			target = parent
			parent = target.Parent
			continue
		case ast.KindPropertyAccessExpression:
			prop := parent.AsPropertyAccessExpression()
			if prop == nil || prop.Expression != target {
				return false
			}
			call := ast.WalkUpParenthesizedExpressions(parent.Parent)
			if call != nil && ast.IsCallExpression(call) &&
				ast.SkipOuterExpressions(call.AsCallExpression().Expression, skipTransparent) == parent &&
				(promiseutil.IsMemberCall(call, "catch") || promiseutil.IsMemberCall(call, "finally")) {
				target = call
				parent = target.Parent
				continue
			}
			return false
		default:
			return false
		}
	}
	return false
}

func bodyAlwaysReturnsOrThrows(fn *ast.Node) bool {
	body := fn.Body()
	if body == nil {
		return false
	}
	if body.Kind != ast.KindBlock {
		return true
	}
	return utils.StatementListCompletion(body.Statements()) == utils.CompletionTerminates
}

func hasIgnoredAssignment(body *ast.Node, ignoredVars []string) bool {
	if body == nil || body.Kind != ast.KindBlock || len(ignoredVars) == 0 {
		return false
	}
	for _, stmt := range body.Statements() {
		if isIgnoredAssignment(stmt, ignoredVars) {
			return true
		}
	}
	return false
}

func isIgnoredAssignment(stmt *ast.Node, ignoredVars []string) bool {
	if stmt == nil || stmt.Kind != ast.KindExpressionStatement {
		return false
	}
	expr := ast.SkipOuterExpressions(stmt.AsExpressionStatement().Expression, skipTransparent)
	if expr == nil || !ast.IsBinaryExpression(expr) {
		return false
	}
	bin := expr.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
		return false
	}
	rootName := rootObjectName(bin.Left)
	return rootName != "" && slices.Contains(ignoredVars, rootName)
}

func rootObjectName(node *ast.Node) string {
	node = ast.SkipOuterExpressions(node, skipTransparent)
	if node == nil {
		return ""
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return node.AsIdentifier().Text
	case ast.KindPropertyAccessExpression:
		return rootObjectName(node.AsPropertyAccessExpression().Expression)
	case ast.KindElementAccessExpression:
		return rootObjectName(node.AsElementAccessExpression().Expression)
	default:
		return ""
	}
}

var AlwaysReturnRule = rule.Rule{
	Name:   "promise/always-return",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !promiseutil.MayHaveThen(ctx) {
			return nil
		}
		ruleCtx := ctx
		opts := getOptions(ruleCtx, options)
		var matches []*ast.Node
		collect := func(node *ast.Node) {
			if shouldReportFunction(opts, node) {
				matches = append(matches, node)
			}
		}
		return rule.RuleListeners{
			ast.KindFunctionExpression: collect,
			ast.KindArrowFunction:      collect,
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(matches) == 0 {
					return
				}
				if len(matches) > 1 {
					slices.SortFunc(matches, func(a, b *ast.Node) int {
						if d := cmp.Compare(a.End(), b.End()); d != 0 {
							return d
						}
						return cmp.Compare(b.Pos(), a.Pos())
					})
				}
				for _, node := range matches {
					ruleCtx.ReportNode(node, buildThenShouldReturnOrThrowMessage())
				}
			},
		}
	},
}

func shouldReportFunction(opts Options, node *ast.Node) bool {
	if !isInlineThenFunctionExpression(node) {
		return false
	}
	if opts.IgnoreLastCallback && isLastCallback(node) {
		return false
	}
	if hasIgnoredAssignment(node.Body(), opts.IgnoreAssignmentVariable) && isLastCallback(node) {
		return false
	}
	return !bodyAlwaysReturnsOrThrows(node)
}
