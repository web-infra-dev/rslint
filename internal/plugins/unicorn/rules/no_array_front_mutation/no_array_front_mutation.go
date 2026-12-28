package no_array_front_mutation

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const messageID = "no-array-front-mutation"

var ignoredUnshiftCallees = []string{
	"stream.unshift",
	"this.unshift",
	"this.stream.unshift",
	"process.stdin.unshift",
	"process.stdout.unshift",
	"process.stderr.unshift",
}

func mutationMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageID,
		Description: "Avoid front-of-array mutation with `Array#" + method + "()`.",
		Data: map[string]string{
			"method": method,
		},
	}
}

var frontMutationCallOptions = unicornutil.DotMethodCallOptions{
	Methods:             []string{"shift", "unshift"},
	AllowOptionalMember: true,
}

// NoArrayFrontMutationRule disallows Array#shift() and Array#unshift(), whose
// front-of-array mutation can be unexpectedly expensive for large arrays.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v74.0.0/rules/no-array-front-mutation.js
var NoArrayFrontMutationRule = rule.Rule{
	Name:   "unicorn/no-array-front-mutation",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "shift", "unshift") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, frontMutationCallOptions)
				if !ok {
					return
				}

				method := call.Property.AsIdentifier().Text
				if method == "unshift" && isIgnoredUnshiftCallee(call.Callee) {
					return
				}
				if unicornutil.ShouldSkipKnownNonArrayReceiver(ruleCtx, call.Object) {
					return
				}

				ruleCtx.ReportNode(call.Property, mutationMessage(method))
			},
		}
	},
}

func isIgnoredUnshiftCallee(callee *ast.Node) bool {
	for _, path := range ignoredUnshiftCallees {
		if unicornutil.NodeMatchesPath(callee, path) {
			return true
		}
	}
	return false
}
