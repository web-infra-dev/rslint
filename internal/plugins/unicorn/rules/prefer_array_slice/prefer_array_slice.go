// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_array_slice

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	messageIDError      = "prefer-array-slice/error"
	messageIDSuggestion = "prefer-array-slice/suggestion"
)

var (
	oneArg = 1

	spliceCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "splice",
		ArgumentsLength:     &oneArg,
		RejectSpreadElement: true,
	}
	atCallOptions = unicornutil.DotMethodCallOptions{
		Method:              "at",
		ArgumentsLength:     &oneArg,
		RejectSpreadElement: true,
	}
	arrayReceiverOptions = unicornutil.ArrayReceiverOptions{
		CheckArrayProducers:        true,
		CheckClassHeritage:         true,
		CheckClassSyntax:           true,
		ReadJSDoc:                  true,
		TreatMixedUnionAsNonTarget: true,
	}

	errorMessage = rule.RuleMessage{
		Id:          messageIDError,
		Description: "Prefer `Array#slice()` over `Array#splice()` when reading from the returned array.",
	}
	suggestionMessage = rule.RuleMessage{
		Id:          messageIDSuggestion,
		Description: "Use `Array#slice()`.",
	}
)

var PreferArraySliceRule = rule.Rule{
	Name:   "unicorn/prefer-array-slice",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "splice") {
			return nil
		}

		ruleCtx := ctx
		var spliceAccesses []*ast.Node
		return rule.RuleListeners{
			ast.KindPropertyAccessExpression: func(node *ast.Node) {
				name := node.AsPropertyAccessExpression().Name()
				if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "splice" {
					return
				}
				spliceAccesses = append(spliceAccesses, node)
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(spliceAccesses) == 0 {
					return
				}
				if len(spliceAccesses) > 1 {
					slices.SortFunc(spliceAccesses, func(a, b *ast.Node) int {
						if d := cmp.Compare(a.End(), b.End()); d != 0 {
							return d
						}
						return cmp.Compare(b.Pos(), a.Pos())
					})
				}
				for _, node := range spliceAccesses {
					checkSpliceAccess(ruleCtx, node)
				}
			},
		}
	},
}

func checkSpliceAccess(ctx rule.RuleContext, propAccess *ast.Node) {
	callNode := utils.ESTreeParent(propAccess)
	if callNode == nil || callNode.Kind != ast.KindCallExpression {
		return
	}
	spliceCall, ok := unicornutil.MatchDotMethodCall(callNode, spliceCallOptions)
	if !ok || spliceCall.Callee != propAccess {
		return
	}

	parent := utils.ESTreeParent(spliceCall.Call)
	if !isIndexedAccess(spliceCall.Call, parent) && !isAtCall(spliceCall.Call, parent) {
		return
	}

	if unicornutil.IsKnownNonArrayWithOptions(ctx, spliceCall.Object, arrayReceiverOptions) {
		return
	}

	ctx.ReportNodeWithDeferredSuggestions(spliceCall.Property, errorMessage, func() []rule.RuleSuggestion {
		return []rule.RuleSuggestion{{
			Message: suggestionMessage,
			FixesArr: []rule.RuleFix{
				rule.RuleFixReplace(ctx.SourceFile, spliceCall.Property, "slice"),
			},
		}}
	})
}

func isIndexedAccess(callNode, parent *ast.Node) bool {
	if parent == nil || parent.Kind != ast.KindElementAccessExpression || ast.IsOptionalChainRoot(parent) {
		return false
	}
	if utils.ESTreeCallCallee(parent.AsElementAccessExpression().Expression) != callNode {
		return false
	}
	return !unicornutil.IsReferenceTarget(parent)
}

func isAtCall(callNode, parent *ast.Node) bool {
	if parent == nil || parent.Kind != ast.KindPropertyAccessExpression || ast.IsOptionalChainRoot(parent) {
		return false
	}
	propAccess := parent.AsPropertyAccessExpression()
	name := propAccess.Name()
	if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "at" {
		return false
	}
	if utils.ESTreeCallCallee(propAccess.Expression) != callNode {
		return false
	}
	atCallNode := utils.ESTreeParent(parent)
	atCall, ok := unicornutil.MatchDotMethodCall(atCallNode, atCallOptions)
	return ok && atCall.Callee == parent
}
