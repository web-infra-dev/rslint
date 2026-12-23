package prefer_rest_params

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// https://eslint.org/docs/latest/rules/prefer-rest-params
var PreferRestParamsRule = rule.Rule{
	Name:   "prefer-rest-params",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var declarations *scope.Manager

		return rule.RuleListeners{
			ast.KindIdentifier: func(node *ast.Node) {
				if node.Text() != "arguments" {
					return
				}

				// Skip non-reference identifiers (property keys, labels, declaration
				// names like functions/classes/types/interfaces/enums/vars/params)
				// and TypeScript type-position references (`let x: arguments`).
				if utils.IsNonReferenceIdentifier(node) || scope.InTypePosition(node) {
					return
				}

				// Allow non-computed member access: arguments.length, (arguments).length
				if isNonComputedMemberAccess(node) {
					return
				}

				if declarations == nil {
					declarations = scopeanalysis.Declarations(ctx)
				}
				if !isImplicitArgumentsReference(declarations, node) {
					return
				}

				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "preferRestParams",
					Description: "Use the rest parameters instead of 'arguments'.",
				})
			},
		}
	},
}

// isImplicitArgumentsReference walks lexically from node's evaluation scope to
// find whether `arguments` binds to a non-arrow function's implicit `arguments`
// object rather than an explicit value binding (parameter, var, let/const/using,
// catch, class/function/enum/namespace declaration, named ClassExpression, or
// switch CaseBlock declaration). Type-only declarations (`type`/`interface`) do
// not shadow runtime `arguments`.
func isImplicitArgumentsReference(mgr *scope.Manager, node *ast.Node) bool {
	if mgr == nil {
		return false
	}
	for current := mgr.EvaluationScope(node); current != nil; current = current.Parent {
		if decls := current.ByName["arguments"]; len(decls) > 0 {
			for _, decl := range decls {
				if decl.IsValueBinding {
					return false
				}
			}
		}
		if current.Kind == scope.KindFunction &&
			current.Block != nil &&
			current.Block.Kind != ast.KindArrowFunction &&
			current.Block.Body() != nil {
			return true
		}
	}
	return false
}

// isNonComputedMemberAccess checks if the node is the object of a property
// access (e.g., arguments.length, (arguments).length). ESLint allows this pattern.
func isNonComputedMemberAccess(node *ast.Node) bool {
	expr := utils.OutermostParenthesizedExpression(node)
	if expr == nil || expr.Parent == nil {
		return false
	}
	if expr.Parent.Kind == ast.KindPropertyAccessExpression {
		return expr.Parent.AsPropertyAccessExpression().Expression == expr
	}
	return false
}
