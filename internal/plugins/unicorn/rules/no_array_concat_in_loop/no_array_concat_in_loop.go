package no_array_concat_in_loop

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
)

const messageID = "no-array-concat-in-loop"

var message = rule.RuleMessage{
	Id:          messageID,
	Description: "Do not use `Array#concat()` to accumulate an array in a loop.",
}

var NoArrayConcatInLoopRule = rule.Rule{
	Name:   "unicorn/no-array-concat-in-loop",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				if call, ok := unicornutil.MatchArrayConcatInLoop(ctx, node); ok {
					ctx.ReportNode(call.Property, message)
				}
			},
		}
	},
}
