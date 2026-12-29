// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package no_array_reverse

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_array_reverse.schema.json
var schemaJSON []byte

var (
	reverseMaxArgs     = 0
	reverseCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "reverse",
		MaximumArguments:    &reverseMaxArgs,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
)

var NoArrayReverseRule = rule.Rule{
	Name:   "unicorn/no-array-reverse",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "reverse") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		allowStatement := unicornutil.AllowArrayMutationStatement(options)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, reverseCallOptions)
				if !ok {
					return
				}

				unicornutil.ReportArrayMutation(ruleCtx, call, "toReversed", allowStatement)
			},
		}
	},
}
