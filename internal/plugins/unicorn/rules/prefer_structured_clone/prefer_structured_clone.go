// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package prefer_structured_clone

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed prefer_structured_clone.schema.json
var schemaJSON []byte

const (
	messageIDError      = "prefer-structured-clone/error"
	messageIDSuggestion = "prefer-structured-clone/suggestion"
)

var suggestionMessage = rule.RuleMessage{
	Id:          messageIDSuggestion,
	Description: "Switch to `structuredClone(…)`.",
}

func errorMessage(description string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageIDError,
		Description: "Prefer `structuredClone(…)` over `" + description + "` to create a deep clone.",
	}
}

type structuredCloneOptions struct {
	functions []string
	gateNames []string
	canGate   bool
}

var (
	oneArgument             = 1
	parseCallOptions        = unicornutil.DotMethodCallOptions{Method: "parse", ArgumentsLength: &oneArgument, RejectSpreadElement: true}
	stringifyCallOptions    = unicornutil.DotMethodCallOptions{Method: "stringify", ArgumentsLength: &oneArgument, RejectSpreadElement: true}
	defaultStructuredConfig = structuredCloneOptions{
		functions: []string{"_.cloneDeep", "lodash.cloneDeep"},
		gateNames: []string{"cloneDeep"},
		canGate:   true,
	}
)

var PreferStructuredCloneRule = rule.Rule{
	Name:   "unicorn/prefer-structured-clone",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		opts := getStructuredCloneOptions(ctx, rawOptions)
		hasJSONClone := utils.SourceFileMayHaveIdentifierInContext(ctx, "stringify") &&
			utils.SourceFileMayHaveIdentifierInContext(ctx, "parse") &&
			utils.SourceFileMayHaveIdentifierInContext(ctx, "JSON")
		if !hasJSONClone && opts.canGate && !utils.SourceFileMayHaveAnyIdentifierInContext(ctx, opts.gateNames...) {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		functions := opts.functions
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				if hasJSONClone {
					if outer, inner, ok := matchJSONClone(node); ok {
						reportJSONClone(ruleCtx, node, outer, inner)
						return
					}
				}
				reportConfiguredClone(ruleCtx, node, functions)
			},
		}
	},
}

func getStructuredCloneOptions(ctx rule.RuleContext, rawOptions []any) structuredCloneOptions {
	if len(rawOptions) == 0 {
		return defaultStructuredConfig
	}
	return rule.CachedByOptions(ctx, rawOptions, func() structuredCloneOptions {
		options, _ := rawOptions[0].(map[string]any)
		custom := utils.ToStringSlice(options["functions"])
		if len(custom) == 0 {
			return defaultStructuredConfig
		}
		functions := make([]string, 0, len(custom)+2)
		functions = append(functions, custom...)
		functions = append(functions, "_.cloneDeep", "lodash.cloneDeep")

		seen := map[string]struct{}{"cloneDeep": {}}
		gateNames := []string{"cloneDeep"}
		canGate := true
		for _, fn := range custom {
			trimmed := ecmascript.StringTrim(fn)
			if trimmed == "" {
				continue
			}
			segment := trimmed
			if dot := strings.LastIndexByte(trimmed, '.'); dot >= 0 {
				segment = trimmed[dot+1:]
			}
			if segment == "" {
				canGate = false
				break
			}
			if _, ok := seen[segment]; !ok {
				seen[segment] = struct{}{}
				gateNames = append(gateNames, segment)
			}
		}
		return structuredCloneOptions{
			functions: functions,
			gateNames: gateNames,
			canGate:   canGate,
		}
	})
}

func matchJSONClone(node *ast.Node) (unicornutil.DotMethodCall, unicornutil.DotMethodCall, bool) {
	outer, ok := unicornutil.MatchDotMethodCall(node, parseCallOptions)
	if !ok || !unicornutil.NodeMatchesPath(outer.Object, "JSON") {
		return unicornutil.DotMethodCall{}, unicornutil.DotMethodCall{}, false
	}

	// The outer matcher already guarantees exactly one non-spread argument.
	innerNode := utils.ESTreeRuntimeExpression(node.Arguments()[0])
	inner, ok := unicornutil.MatchDotMethodCall(innerNode, stringifyCallOptions)
	if !ok || !unicornutil.NodeMatchesPath(inner.Object, "JSON") {
		return unicornutil.DotMethodCall{}, unicornutil.DotMethodCall{}, false
	}

	return outer, inner, true
}

func reportJSONClone(ctx rule.RuleContext, outerNode *ast.Node, outer, inner unicornutil.DotMethodCall) {
	start := utils.TrimNodeTextRange(ctx.SourceFile, outerNode).Pos()
	end := utils.TrimNodeTextRange(ctx.SourceFile, inner.Callee).End()
	ctx.ReportRangeWithDeferredSuggestions(
		core.NewTextRange(start, end),
		errorMessage("JSON.parse(JSON.stringify(…))"),
		func() []rule.RuleSuggestion {
			return []rule.RuleSuggestion{{
				Message:  suggestionMessage,
				FixesArr: jsonCloneSuggestionFixes(ctx.SourceFile, outer, inner),
			}}
		},
	)
}

func jsonCloneSuggestionFixes(
	sourceFile *ast.SourceFile,
	outer unicornutil.DotMethodCall,
	inner unicornutil.DotMethodCall,
) []rule.RuleFix {
	opening, closing, trailingComma, hasTrailingComma := callSyntax(sourceFile, inner.Call)

	fixes := []rule.RuleFix{
		rule.RuleFixReplace(sourceFile, outer.Callee, "structuredClone"),
	}
	fixes = append(fixes, removeTransparentCalleeFixes(sourceFile, inner.RawCallee, inner.Callee)...)
	if typeArguments, ok := callTypeArgumentsRange(sourceFile, inner.Call); ok {
		fixes = append(fixes, rule.RuleFixRemoveRange(typeArguments))
	}
	fixes = append(fixes, rule.RuleFixRemoveRange(opening))
	if hasTrailingComma {
		fixes = append(fixes, rule.RuleFixRemoveRange(trailingComma))
	}
	fixes = append(fixes, rule.RuleFixRemoveRange(closing))
	return fixes
}

func removeTransparentCalleeFixes(sourceFile *ast.SourceFile, rawCallee, callee *ast.Node) []rule.RuleFix {
	fixes := []rule.RuleFix{rule.RuleFixRemoveRange(utils.TrimNodeTextRange(sourceFile, callee))}
	for current := rawCallee; current != nil && current != callee; {
		switch current.Kind {
		case ast.KindParenthesizedExpression:
			span := utils.TrimNodeTextRange(sourceFile, current)
			openParen, hasOpen := utils.TokenAtOrAfter(sourceFile, span.Pos())
			closeParen, hasClose := utils.PreviousTokenBefore(sourceFile, current, span.End())
			if hasOpen && hasClose && openParen.Start < closeParen.Start &&
				openParen.Kind == ast.KindOpenParenToken &&
				closeParen.Kind == ast.KindCloseParenToken {
				fixes = append(fixes,
					rule.RuleFixRemoveRange(openParen.Range()),
					rule.RuleFixRemoveRange(closeParen.Range()),
				)
			}
			current = current.AsParenthesizedExpression().Expression
		case ast.KindAsExpression, ast.KindSatisfiesExpression:
			// MatchDotMethodCall only makes these wrappers transparent when they
			// are parser-synthesized JSDoc casts, so the inner runtime expression
			// is guaranteed to exist here.
			current = utils.JSDocTypeCastExpression(current)
		}
	}
	return fixes
}

func callTypeArgumentsRange(sourceFile *ast.SourceFile, node *ast.Node) (core.TextRange, bool) {
	call := node.AsCallExpression()
	if call == nil || call.Expression == nil || call.TypeArguments == nil ||
		len(call.TypeArguments.Nodes) == 0 {
		return core.TextRange{}, false
	}
	// matchJSONClone already rejected optional calls and this is a parsed
	// CallExpression with an explicit type-argument list. The scanner ranges
	// therefore point at the authored angle brackets.
	openAngle := scanner.GetRangeOfTokenAtPosition(sourceFile, call.Expression.End())
	closeAngle := scanner.GetRangeOfTokenAtPosition(sourceFile, call.TypeArguments.End())
	return core.NewTextRange(openAngle.Pos(), closeAngle.End()), true
}

// callSyntax relies only on invariants established by MatchDotMethodCall: node is
// a parsed CallExpression with a complete argument list. Looking up edge tokens
// around the argument list avoids scanning tokens inside the callee or argument.
func callSyntax(sourceFile *ast.SourceFile, node *ast.Node) (
	opening core.TextRange,
	closing core.TextRange,
	trailingComma core.TextRange,
	hasTrailingComma bool,
) {
	span := utils.TrimNodeTextRange(sourceFile, node)
	closeToken, hasClose := utils.PreviousTokenBefore(sourceFile, node, span.End())
	if !hasClose {
		return opening, closing, trailingComma, hasTrailingComma
	}
	closing = closeToken.Range()

	if prevToken, ok := utils.PreviousTokenBefore(sourceFile, node, closeToken.Start); ok && prevToken.Kind == ast.KindCommaToken {
		trailingComma = prevToken.Range()
		hasTrailingComma = true
	}

	if call := node.AsCallExpression(); call != nil && call.Arguments != nil {
		if openToken, ok := utils.PreviousTokenBefore(sourceFile, node, call.Arguments.Pos()); ok && openToken.Kind == ast.KindOpenParenToken {
			opening = openToken.Range()
		}
	}
	return opening, closing, trailingComma, hasTrailingComma
}

func reportConfiguredClone(ctx rule.RuleContext, node *ast.Node, functions []string) {
	call := node.AsCallExpression()
	if call == nil || ast.IsOptionalChainRoot(node) {
		return
	}
	arguments := node.Arguments()
	if len(arguments) != 1 || arguments[0] == nil || arguments[0].Kind == ast.KindSpreadElement {
		return
	}

	rawCallee := call.Expression
	callee := utils.ESTreeRuntimeExpression(rawCallee)
	if callee == nil || unicornutil.HasOptionalChainElement(rawCallee) {
		return
	}

	matched := ""
	for _, function := range functions {
		if unicornutil.NodeMatchesPath(rawCallee, function) {
			matched = ecmascript.StringTrim(function)
			break
		}
	}
	if matched == "" {
		return
	}

	ctx.ReportRangeWithDeferredSuggestions(
		utils.TrimNodeTextRange(ctx.SourceFile, callee),
		errorMessage(matched+"(…)"),
		func() []rule.RuleSuggestion {
			return []rule.RuleSuggestion{{
				Message: suggestionMessage,
				FixesArr: []rule.RuleFix{
					rule.RuleFixReplace(ctx.SourceFile, callee, "structuredClone"),
				},
			}}
		},
	)
}
