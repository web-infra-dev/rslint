package prefer_array_flat_map

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const messageID = "prefer-array-flat-map"

var preferArrayFlatMapMessage = rule.RuleMessage{
	Id:          messageID,
	Description: "Prefer `.flatMap(…)` over `.map(…).flat()`.",
}

type dotMethodCall = unicornutil.DotMethodCall

// matchDotMethodCall mirrors unicorn's isMethodCall with computed:false. The
// wider utils.IsSpecificMemberAccess helper also matches static bracket access,
// which would make foo["map"](...).flat() a false positive for this rule.
func matchDotMethodCall(node *ast.Node, method string, optionalCallFalse bool, optionalMemberFalse bool) (dotMethodCall, bool) {
	return unicornutil.MatchDotMethodCall(node, unicornutil.DotMethodCallOptions{
		Method:              method,
		AllowOptionalCall:   !optionalCallFalse,
		AllowOptionalMember: !optionalMemberFalse,
	})
}

func hasNoDepthOrRawDepthOne(sf *ast.SourceFile, call *ast.Node) bool {
	args := call.AsCallExpression().Arguments
	if args == nil || len(args.Nodes) == 0 {
		return true
	}
	if len(args.Nodes) != 1 {
		return false
	}

	arg := ast.SkipParentheses(args.Nodes[0])
	if arg == nil || arg.Kind != ast.KindNumericLiteral {
		return false
	}
	return scanner.GetSourceTextOfNodeFromSourceFile(sf, arg, false) == "1"
}

func isIgnoredMapObject(node *ast.Node) bool {
	return unicornutil.NodeMatchesPath(node, "Children") ||
		unicornutil.NodeMatchesPath(node, "React.Children")
}

func buildFixes(sf *ast.SourceFile, flatCall dotMethodCall, mapCall dotMethodCall) []rule.RuleFix {
	mapPropertyRange := utils.TrimNodeTextRange(sf, mapCall.Property)
	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(mapPropertyRange, "flatMap"),
	}
	return append(fixes, unicornutil.RemoveMethodCallFixes(flatCall)...)
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v64.0.0/docs/rules/prefer-array-flat-map.md
var PreferArrayFlatMapRule = rule.Rule{
	Name:   "unicorn/prefer-array-flat-map",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "flat") ||
			!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "map") {
			return nil
		}
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				flatCall, ok := matchDotMethodCall(node, "flat", true, true)
				if !ok || !hasNoDepthOrRawDepthOne(ruleCtx.SourceFile, node) {
					return
				}

				mapCallObject := utils.ESTreeRuntimeExpression(flatCall.Object)
				if mapCallObject == nil || (flatCall.Object != mapCallObject && ast.IsOptionalChain(mapCallObject)) {
					return
				}
				mapCall, ok := matchDotMethodCall(mapCallObject, "map", true, false)
				if !ok || isIgnoredMapObject(mapCall.Object) {
					return
				}

				reportRange := utils.TrimNodeTextRange(ruleCtx.SourceFile, mapCall.Property).WithEnd(node.End())
				ruleCtx.ReportRangeWithDeferredFixes(
					reportRange,
					preferArrayFlatMapMessage,
					func() []rule.RuleFix {
						return buildFixes(ruleCtx.SourceFile, flatCall, mapCall)
					},
				)
			},
		}
	},
}
