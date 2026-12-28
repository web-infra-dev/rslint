package valid_params

import (
	_ "embed"
	"fmt"
	"strconv"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed valid_params.schema.json
var schemaJSON []byte

const skipTransparent = ast.OEKParentheses

type Options struct {
	Exclude map[string]bool
}

func parseOptions(options []any) Options {
	opts := Options{Exclude: map[string]bool{}}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	switch arr := optsMap["exclude"].(type) {
	case []interface{}:
		for _, name := range utils.ToStringSlice(arr) {
			opts.Exclude[name] = true
		}
	case []string:
		for _, name := range arr {
			opts.Exclude[name] = true
		}
	}
	return opts
}

func buildRequireOneOptionalArgumentMessage(name string, numArgs int) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "requireOneOptionalArgument",
		Description: fmt.Sprintf("Promise.%s() requires 0 or 1 arguments, but received %d", name, numArgs),
		Data: map[string]string{
			"name":    name,
			"numArgs": strconv.Itoa(numArgs),
		},
	}
}

func buildRequireOneArgumentMessage(name string, numArgs int) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "requireOneArgument",
		Description: fmt.Sprintf("Promise.%s() requires 1 argument, but received %d", name, numArgs),
		Data: map[string]string{
			"name":    name,
			"numArgs": strconv.Itoa(numArgs),
		},
	}
}

func buildRequireTwoOptionalArgumentsMessage(name string, numArgs int) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "requireTwoOptionalArguments",
		Description: fmt.Sprintf("Promise.%s() requires 1 or 2 arguments, but received %d", name, numArgs),
		Data: map[string]string{
			"name":    name,
			"numArgs": strconv.Itoa(numArgs),
		},
	}
}

func calledMemberName(node *ast.Node) string {
	if node == nil || !ast.IsCallExpression(node) {
		return ""
	}
	callee := ast.SkipOuterExpressions(node.AsCallExpression().Expression, skipTransparent)
	if callee == nil || !ast.IsPropertyAccessExpression(callee) {
		return ""
	}
	name := callee.AsPropertyAccessExpression().Name()
	if name == nil || !ast.IsIdentifier(name) {
		return ""
	}
	return name.AsIdentifier().Text
}

var defaultOptions Options

func getOptions(ctx rule.RuleContext, options []any) Options {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() Options {
		return parseOptions(options)
	})
}

var ValidParamsRule = rule.Rule{
	Name:   "promise/valid-params",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !promiseutil.MayHavePromiseLikeCall(ctx) {
			return nil
		}
		ruleCtx := ctx
		opts := getOptions(ruleCtx, options)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				if !promiseutil.IsPromiseLikeCall(node) {
					return
				}

				name := calledMemberName(node)
				if name == "" || opts.Exclude[name] {
					return
				}
				numArgs := len(node.AsCallExpression().Arguments.Nodes)

				switch name {
				case "resolve", "reject":
					if numArgs > 1 {
						ruleCtx.ReportNode(node, buildRequireOneOptionalArgumentMessage(name, numArgs))
					}
				case "then":
					if numArgs < 1 || numArgs > 2 {
						ruleCtx.ReportNode(node, buildRequireTwoOptionalArgumentsMessage(name, numArgs))
					}
				case "race", "all", "allSettled", "any", "catch", "finally":
					if numArgs != 1 {
						ruleCtx.ReportNode(node, buildRequireOneArgumentMessage(name, numArgs))
					}
				}
			},
		}
	},
}
