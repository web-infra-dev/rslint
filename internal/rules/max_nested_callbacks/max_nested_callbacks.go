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

		// `depths` maps each callback FunctionExpression / ArrowFunction that
		// sits as a direct argument of a CallExpression (or a NewExpression
		// when `checkConstructorCallCallbacks` is enabled) to its nesting
		// depth. Pre-order traversal guarantees enclosing callbacks are
		// recorded before any nested callbacks inside them.
		var depths map[*ast.Node]int

		check := func(node *ast.Node) {
			// tsgo preserves ParenthesizedExpression nodes that ESTree
			// flattens. Walk them so `foo((fn))`, `(function(){})()`, and
			// `new Foo((fn))` are recognized against their ESTree parent.
			parent := utils.ESTreeParent(node)
			if !isCallbackParent(parent, node, opts.checkConstructorCallCallbacks) {
				return
			}
			depth := 1
			if depths != nil {
				for cur := parent; cur != nil; cur = cur.Parent {
					if cur.Kind == ast.KindFunctionExpression || cur.Kind == ast.KindArrowFunction {
						if parentDepth, ok := depths[cur]; ok {
							depth = parentDepth + 1
							break
						}
					}
				}
			} else {
				depths = make(map[*ast.Node]int, 4)
			}
			depths[node] = depth
			if depth > opts.threshold {
				ctx.ReportRange(utils.GetFunctionHeadLoc(ctx.SourceFile, node), buildExceedMessage(depth, opts.threshold))
			}
		}

		return rule.RuleListeners{
			ast.KindFunctionExpression: check,
			ast.KindArrowFunction:      check,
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
