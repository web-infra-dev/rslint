// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package prefer_global_number_constants

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

type numberConstant struct {
	property, replacement, global string
}

func walkNumberConstants(tracker *referencetracker.Tracker, visit func(*ast.Node, numberConstant)) {
	properties := make(map[string]*referencetracker.Trace, 3)
	for _, constant := range []numberConstant{
		{"NaN", "NaN", "NaN"},
		{"POSITIVE_INFINITY", "Infinity", "Infinity"},
		{"NEGATIVE_INFINITY", "-Infinity", "Infinity"},
	} {
		properties[constant.property] = &referencetracker.Trace{Read: func(node *ast.Node) {
			visit(node, constant)
		}}
	}
	tracker.TrackGlobals(map[string]*referencetracker.Trace{"Number": {Properties: properties}})
}

// An initialized alias can still read a replacement for globalThis.Number.
// Only edits need the write check and the full initialization path.
func replaceableReads(ctx rule.RuleContext) map[*ast.Node]bool {
	reads := make(map[*ast.Node]bool)
	written := false
	invalidate := func() { written = true }
	referencetracker.New(ctx).TrackGlobalWrites(&referencetracker.Trace{
		Write:      invalidate,
		Properties: map[string]*referencetracker.Trace{"Number": {Write: invalidate}},
	})
	if written {
		return reads
	}
	tracker := referencetracker.NewForReplacement(ctx)
	walkNumberConstants(tracker, func(node *ast.Node, constant numberConstant) {
		if ast.IsAccessExpression(node) && tracker.CanReplaceRead(node, constant.global) {
			reads[node] = true
		}
	})
	return reads
}

var PreferGlobalNumberConstantsRule = rule.Rule{
	Name: "unicorn/prefer-global-number-constants", Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !referencetracker.SourceMayUseGlobal(ctx, "Number") {
			return nil
		}
		ruleCtx := ctx
		return rule.RuleListeners{rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			reported := make(map[*ast.Node]bool)
			var replaceable map[*ast.Node]bool
			walkNumberConstants(referencetracker.NewForStableReads(ruleCtx), func(node *ast.Node, constant numberConstant) {
				if reported[node] {
					return
				}
				reported[node] = true
				parent := utils.ESTreeParent(node)
				// A type or interface leaves the runtime name available. Even
				// a type-only import can prevent using that name as a value.
				if (parent != nil && parent.Kind == ast.KindDeleteExpression) || utils.IsWriteReference(node) ||
					!ruleCtx.Refs.IsGlobalNameReference(node, constant.global, ast.SymbolFlagsValue|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias) {
					return
				}
				ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
					Id:          "prefer-global-number-constants",
					Description: "Prefer `" + constant.replacement + "` over `Number." + constant.property + "`.",
					Data:        map[string]string{"replacement": constant.replacement, "property": constant.property},
				}, func() []rule.RuleFix {
					if !ast.IsAccessExpression(node) || constant.property == "NEGATIVE_INFINITY" || utils.HasCommentInsideNode(ruleCtx.SourceFile, node) {
						return nil
					}
					if replaceable == nil {
						replaceable = replaceableReads(ruleCtx)
					}
					if !replaceable[node] {
						return nil
					}
					replacement := utils.SafeReplacementText(ruleCtx.SourceFile, node, constant.replacement)
					return []rule.RuleFix{rule.RuleFixReplace(ruleCtx.SourceFile, node, replacement)}
				})
			})
		}}
	},
}
