// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package prefer_dom_node_append

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var (
	appendChildArgCount    = 1
	appendChildCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "appendChild",
		ArgumentsLength:     &appendChildArgCount,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
)

var PreferDomNodeAppendRule = rule.Rule{
	Name: "unicorn/prefer-dom-node-append", Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "appendChild") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{ast.KindCallExpression: func(node *ast.Node) {
			call, ok := unicornutil.MatchDotMethodCall(node, appendChildCallOptions)
			if !ok || isDefinitelyNotDOMNode(ruleCtx, call.Object) || isDefinitelyNotDOMNode(ruleCtx, node.Arguments()[0]) {
				return
			}
			ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{Id: "prefer-dom-node-append", Description: "Prefer `Element#append()` over `Node#appendChild()`."}, func() []rule.RuleFix {
				// appendChild returns its argument, whereas append returns undefined.
				if parent := utils.ESTreeParent(node); parent != nil && ast.IsExpressionStatement(parent) {
					return []rule.RuleFix{rule.RuleFixReplace(ruleCtx.SourceFile, call.Property, "append")}
				}
				return nil
			})
		}}
	},
}

func isDefinitelyNotDOMNode(ctx rule.RuleContext, node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	if utils.IsCommaOperator(node) {
		return isDefinitelyNotDOMNode(ctx, node.AsBinaryExpression().Right)
	}
	if node.Kind == ast.KindVoidExpression {
		return true
	}
	if utils.IsUndefinedIdentifier(node) {
		return unicornutil.IsGlobalReference(ctx, node)
	}
	return unicornutil.IsNonDOMNodeExpression(node)
}
