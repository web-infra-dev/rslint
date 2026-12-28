// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
package prefer_response_static_json

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

var (
	stringifyArgCount    = 1
	stringifyCallOptions = unicornutil.DotMethodCallOptions{
		Method: "stringify", ArgumentsLength: &stringifyArgCount, RejectSpreadElement: true,
	}
)

var PreferResponseStaticJSONRule = rule.Rule{
	Name:   "unicorn/prefer-response-static-json",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "stringify") ||
			!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "Response") ||
			!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "JSON") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindNewExpression: func(node *ast.Node) {
				args := node.Arguments()
				if len(args) == 0 {
					return
				}
				ctor := utils.ESTreeRuntimeExpression(node.Expression())
				if !ast.IsIdentifier(ctor) || ctor.Text() != "Response" {
					return
				}
				call, ok := unicornutil.MatchDotMethodCall(utils.ESTreeRuntimeExpression(args[0]), stringifyCallOptions)
				if !ok {
					return
				}
				receiver := utils.ESTreeRuntimeExpression(call.Object)
				if !ast.IsIdentifier(receiver) || receiver.Text() != "JSON" {
					return
				}
				ruleCtx.ReportNodeWithDeferredFixes(call.Callee, rule.RuleMessage{
					Id:          "prefer-response-static-json",
					Description: "Prefer using `Response.json(…)` over `JSON.stringify()`.",
				}, func() []rule.RuleFix {
					if !unicornutil.IsGlobalReference(ruleCtx, ctor) || !unicornutil.IsGlobalReference(ruleCtx, receiver) {
						return nil
					}
					return responseFixes(ruleCtx, node, ctor, args[0], call.Call.Arguments()[0])
				})
			},
		}
	},
}

func responseFixes(ctx rule.RuleContext, node, ctor, call, data *ast.Node) []rule.RuleFix {
	// JSON.stringify can return undefined here, while Response.json throws.
	value := utils.SkipAssertionsAndParens(data)
	if utils.IsUndefinedIdentifier(value) || value.Kind == ast.KindVoidExpression || ast.IsArrowFunction(value) || ast.IsFunctionExpression(value) || ast.IsClassExpression(value) {
		return nil
	}
	if ast.IsCallExpression(value) && utils.IsBuiltinGlobalCallee(value.Expression(), "Symbol", func(name string) bool {
		return ctx.Globals.Access(name).IsDeclared()
	}) {
		return nil
	}
	// Response.json evaluates the remaining arguments before serialization.
	for _, arg := range node.Arguments()[1:] {
		if mayHaveSideEffects(arg) {
			return nil
		}
	}
	sf := ctx.SourceFile
	outer := utils.TrimNodeTextRange(sf, call)
	inner := utils.TrimNodeTextRange(sf, data)
	comments := ctx.Comments.All()
	if utils.HasCommentInSpan(comments, outer.Pos(), inner.Pos()) || utils.HasCommentInSpan(comments, inner.End(), outer.End()) {
		return nil
	}
	full := utils.TrimNodeTextRange(sf, node)
	callee := utils.TrimNodeTextRange(sf, node.Expression())
	end := ecmascript.SkipLeadingWhitespace(sf.Text(), full.Pos()+len("new"), callee.Pos())
	// Only group the converted call. A following member access must stay outside
	// the parentheses, including when a comment spans the end of the line.
	prefix, suffix := "", ""
	if unicornutil.IsInUnparenthesizedConstructorCallee(node) || startsMultilineOperand(sf, node, full.Pos(), callee.Pos()) {
		prefix, suffix = "(", ")"
	} else if unicornutil.NeedsSemicolonBefore(sf, node, utils.TrimmedNodeText(sf, node.Expression())) {
		prefix = ";"
	}
	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(core.NewTextRange(full.Pos(), end), prefix),
		rule.RuleFixReplaceRange(core.NewTextRange(ctor.End(), ctor.End()), ".json"),
		rule.RuleFixRemoveRange(core.NewTextRange(outer.Pos(), inner.Pos())),
		rule.RuleFixRemoveRange(core.NewTextRange(inner.End(), outer.End())),
	}
	if suffix != "" {
		fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(full.End(), full.End()), suffix))
	}
	return fixes
}

func startsMultilineOperand(sf *ast.SourceFile, node *ast.Node, start, callee int) bool {
	if !ecmascript.ContainsLineTerminator(sf.Text(), start, callee) {
		return false
	}
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		switch parent.Kind {
		case ast.KindReturnStatement, ast.KindThrowStatement:
			return true
		case ast.KindYieldExpression:
			return parent.AsYieldExpression().AsteriskToken == nil
		}
		if utils.TrimNodeTextRange(sf, parent).Pos() != start {
			return false
		}
	}
	return false
}

func mayHaveSideEffects(node *ast.Node) bool {
	var evaluator *staticeval.StaticStringEvaluator
	// Reading an option through a getter can mutate the data being serialized.
	if evaluator.HasSideEffect(node, true) {
		return true
	}
	// Spreads can invoke getters or an iterator even when the operand is a literal.
	found := false
	utils.VisitDescendants(node, func(child *ast.Node) bool {
		switch child.Kind {
		case ast.KindTaggedTemplateExpression, ast.KindSpreadElement, ast.KindSpreadAssignment:
			found = true
		}
		return !found
	})
	return found
}
