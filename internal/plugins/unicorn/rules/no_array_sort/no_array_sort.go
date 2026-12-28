// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package no_array_sort

import (
	_ "embed"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_array_sort.schema.json
var schemaJSON []byte

var (
	sortMaxArgs     = 1
	sortCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "sort",
		MaximumArguments:    &sortMaxArgs,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
)

var NoArraySortRule = rule.Rule{
	Name:   "unicorn/no-array-sort",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "sort") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		allowStatement := unicornutil.AllowArrayMutationStatement(options)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, sortCallOptions)
				if !ok {
					return
				}
				if args := node.Arguments(); len(args) > 0 && unicornutil.IsNodeValueNotFunction(utils.ESTreeRuntimeExpression(args[0])) {
					return
				}
				unicornutil.ReportArrayMutation(ruleCtx, call, "toSorted", allowStatement)
			},
		}
	},
}
