// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package no_unnecessary_array_splice_count

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var (
	spliceArgumentCount = 2
	spliceCallOptions   = unicornutil.DotMethodCallOptions{
		Methods:             []string{"splice", "toSpliced"},
		ArgumentsLength:     &spliceArgumentCount,
		RejectSpreadElement: true,
		AllowOptionalMember: true,
	}
)

var NoUnnecessaryArraySpliceCountRule = rule.Rule{
	Name: "unicorn/no-unnecessary-array-splice-count", Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "splice", "toSpliced") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{ast.KindCallExpression: func(node *ast.Node) {
			call, ok := unicornutil.MatchDotMethodCall(node, spliceCallOptions)
			if !ok {
				return
			}
			if unicornutil.ShouldSkipKnownNonArrayReceiver(ruleCtx, call.Object) {
				return
			}
			argumentName := "deleteCount"
			if call.Property.Text() == "toSpliced" {
				argumentName = "skipCount"
			}
			unicornutil.ReportUnnecessaryLengthArgument(ruleCtx, call, "no-unnecessary-array-splice-count", argumentName)
		}}
	},
}
