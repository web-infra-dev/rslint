package max_nested_callbacks

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed max_nested_callbacks.schema.json
var schemaJSON []byte

// MaxNestedCallbacksRule enforces a maximum depth of nested callbacks.
// https://eslint.org/docs/latest/rules/max-nested-callbacks
var MaxNestedCallbacksRule = rule.Rule{
	Name:   "max-nested-callbacks",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		// `callbackStack` mirrors ESLint v10's stack of FunctionExpression /
		// ArrowFunctionExpression nodes that sit as direct arguments of a
		// CallExpression (or a NewExpression when `checkConstructorCallCallbacks`
		// is enabled), excluding callee expressions. Non-callbacks return early
		// without pushing or reporting, and `pop` only removes a node that was
		// pushed.
		var callbackStack []*ast.Node

		check := func(node *ast.Node) {
			// tsgo preserves ParenthesizedExpression nodes that ESTree
			// flattens. Walk them so `foo((fn))`, `(function(){})()`, and
			// `new Foo((fn))` are recognized against their ESTree parent.
			parent := utils.ESTreeParent(node)
			if !isCallbackParent(parent, node, opts.checkConstructorCallCallbacks) {
				return
			}
			callbackStack = append(callbackStack, node)
			if len(callbackStack) > opts.threshold {
				ctx.ReportRange(utils.GetFunctionHeadLoc(ctx.SourceFile, node), buildExceedMessage(len(callbackStack), opts.threshold))
			}
		}
		pop := func(node *ast.Node) {
			if len(callbackStack) > 0 && callbackStack[len(callbackStack)-1] == node {
				callbackStack = callbackStack[:len(callbackStack)-1]
			}
		}

		return rule.RuleListeners{
			ast.KindFunctionExpression:                      check,
			rule.ListenerOnExit(ast.KindFunctionExpression): pop,
			ast.KindArrowFunction:                           check,
			rule.ListenerOnExit(ast.KindArrowFunction):      pop,
		}
	},
}

func buildExceedMessage(num, threshold int) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "exceed",
		Description: fmt.Sprintf("Too many nested callbacks (%d). Maximum allowed is %d.", num, threshold),
	}
}

type ruleOptions struct {
	threshold                     int
	checkConstructorCallCallbacks bool
}

// isCallbackParent reports whether node is an argument (not the callee) of a
// CallExpression, or of a NewExpression when checkConstructorCallCallbacks is
// enabled.
func isCallbackParent(parent, node *ast.Node, checkConstructorCallCallbacks bool) bool {
	if parent == nil {
		return false
	}
	var callee *ast.Node
	switch parent.Kind {
	case ast.KindCallExpression:
		callee = parent.AsCallExpression().Expression
	case ast.KindNewExpression:
		if !checkConstructorCallCallbacks {
			return false
		}
		callee = parent.AsNewExpression().Expression
	default:
		return false
	}
	if callee == nil {
		return false
	}
	for current := node; current != nil && current != parent; current = current.Parent {
		if current == callee {
			return false
		}
	}
	return true
}

// parseOptions resolves the configured maximum nesting depth and
// `checkConstructorCallCallbacks` flag. This rule uses the same legacy
// `maximum || max` option behavior as other max-* core rules.
func parseOptions(options []any) ruleOptions {
	const defaultMax = 10
	opts := ruleOptions{threshold: defaultMax}
	if len(options) == 0 {
		return opts
	}
	opts.threshold = utils.ResolveLegacyMaxOption(options[0], defaultMax)
	if m, ok := options[0].(map[string]any); ok {
		if v, ok := m["checkConstructorCallCallbacks"].(bool); ok {
			opts.checkConstructorCallCallbacks = v
		}
	}
	return opts
}
