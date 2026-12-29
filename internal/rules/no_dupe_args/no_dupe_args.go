package no_dupe_args

import (
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// https://eslint.org/docs/latest/rules/no-dupe-args
var NoDupeArgsRule = rule.Rule{
	Name:   "no-dupe-args",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		// NOTE: Unlike ESLint which reports once per duplicated name on the function node,
		// we report on each individual duplicate occurrence for more precise diagnostics.
		checkParams := func(node *ast.Node) {
			params := node.Parameters()
			if len(params) == 0 {
				return
			}
			if len(params) == 1 {
				if params[0].AsParameterDeclaration() == nil {
					return
				}
				nameNode := params[0].Name()
				if nameNode == nil || nameNode.Kind == ast.KindIdentifier {
					return
				}
			}

			var seen map[string]bool
			var small [4]string
			smallCount := 0
			record := func(ident *ast.Node, name string) {
				if seen != nil {
					if seen[name] {
						ctx.ReportNode(ident, rule.RuleMessage{
							Id:          "unexpected",
							Description: fmt.Sprintf("Duplicate param '%s'.", name),
						})
					} else {
						seen[name] = true
					}
					return
				}
				for i := range smallCount {
					if small[i] == name {
						ctx.ReportNode(ident, rule.RuleMessage{
							Id:          "unexpected",
							Description: fmt.Sprintf("Duplicate param '%s'.", name),
						})
						return
					}
				}
				if smallCount < len(small) {
					small[smallCount] = name
					smallCount++
					return
				}
				seen = make(map[string]bool, len(params))
				for i := range smallCount {
					seen[small[i]] = true
				}
				seen[name] = true
			}

			for _, param := range params {
				if param.AsParameterDeclaration() == nil {
					continue
				}
				nameNode := param.Name()
				if nameNode == nil {
					continue
				}
				if nameNode.Kind == ast.KindIdentifier {
					if name := nameNode.AsIdentifier().Text; name != "" {
						record(nameNode, name)
					}
					continue
				}
				utils.CollectBindingNames(nameNode, record)
			}
		}

		return rule.RuleListeners{
			ast.KindFunctionDeclaration: checkParams,
			ast.KindFunctionExpression:  checkParams,
		}
	},
}
