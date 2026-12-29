package prefer_optional_chain

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

//go:embed prefer_optional_chain.schema.json
var schemaJSON []byte

type PreferOptionalChainOptions struct {
	AllowPotentiallyUnsafeFixesThatModifyTheReturnTypeIKnowWhatImDoing bool
	CheckAny                                                           bool
	CheckUnknown                                                       bool
	CheckString                                                        bool
	CheckNumber                                                        bool
	CheckBoolean                                                       bool
	CheckBigInt                                                        bool
	RequireNullish                                                     bool
}

var defaultPreferOptionalChainOptions = PreferOptionalChainOptions{
	CheckAny:     true,
	CheckUnknown: true,
	CheckString:  true,
	CheckNumber:  true,
	CheckBoolean: true,
	CheckBigInt:  true,
}

func resolveOptions(ctx rule.RuleContext, options []any) PreferOptionalChainOptions {
	if len(options) == 0 {
		return defaultPreferOptionalChainOptions
	}
	return rule.CachedByOptions(ctx, options, func() PreferOptionalChainOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) PreferOptionalChainOptions {
	opts := defaultPreferOptionalChainOptions
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["allowPotentiallyUnsafeFixesThatModifyTheReturnTypeIKnowWhatImDoing"].(bool); ok {
		opts.AllowPotentiallyUnsafeFixesThatModifyTheReturnTypeIKnowWhatImDoing = value
	}
	if value, ok := optsMap["checkAny"].(bool); ok {
		opts.CheckAny = value
	}
	if value, ok := optsMap["checkUnknown"].(bool); ok {
		opts.CheckUnknown = value
	}
	if value, ok := optsMap["checkString"].(bool); ok {
		opts.CheckString = value
	}
	if value, ok := optsMap["checkNumber"].(bool); ok {
		opts.CheckNumber = value
	}
	if value, ok := optsMap["checkBoolean"].(bool); ok {
		opts.CheckBoolean = value
	}
	if value, ok := optsMap["checkBigInt"].(bool); ok {
		opts.CheckBigInt = value
	}
	if value, ok := optsMap["requireNullish"].(bool); ok {
		opts.RequireNullish = value
	}
	return opts
}

func buildPreferOptionalChainMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferOptionalChain",
		Description: "Prefer using an optional chain expression instead, as it's more concise and easier to read.",
	}
}

func buildOptionalChainSuggestMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "optionalChainSuggest",
		Description: "Change to an optional chain.",
	}
}

var PreferOptionalChainRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-optional-chain",
	RequiresTypeInfo: true,
	Schema:           rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.SourceFile != nil {
			text := ctx.SourceFile.Text()
			if !strings.Contains(text, "&&") && !strings.Contains(text, "||") && !strings.Contains(text, "??") {
				return nil
			}
		}
		ruleCtx := ctx
		opts := resolveOptions(ruleCtx, options)

		analyzer := NewOperandAnalyzer(ruleCtx, opts)
		chainAnalyzer := NewChainAnalyzer(ruleCtx, opts)

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				bin := node.AsBinaryExpression()
				op := bin.OperatorToken.Kind

				// Check for (foo || {}).bar / (foo ?? {}).bar patterns directly
				// from the binary expression instead of listening on every member access.
				if (op == ast.KindBarBarToken || op == ast.KindQuestionQuestionToken) &&
					ast.IsEmptyObjectLiteral(ast.SkipParentheses(bin.Right)) {
					child := node
					parent := node.Parent
					for parent != nil && ast.IsParenthesizedExpression(parent) {
						child = parent
						parent = parent.Parent
					}
					if parent != nil &&
						((ast.IsPropertyAccessExpression(parent) && parent.AsPropertyAccessExpression().Expression == child) ||
							(ast.IsElementAccessExpression(parent) && parent.AsElementAccessExpression().Expression == child)) {
						chainAnalyzer.AnalyzeOrEmptyObjectPattern(parent)
					}
				}

				// Only handle && and || chains
				if op != ast.KindAmpersandAmpersandToken && op != ast.KindBarBarToken {
					return
				}

				// Skip if this node is already part of a larger chain of the same operator
				// We only want to process from the topmost binary expression of each chain
				// Walk up through parenthesized expressions to handle cases like `a && (a.b && a.b.c)`
				ancestor := node.Parent
				for ancestor != nil && ast.IsParenthesizedExpression(ancestor) {
					ancestor = ancestor.Parent
				}
				if ancestor != nil && ast.IsBinaryExpression(ancestor) {
					parentBin := ancestor.AsBinaryExpression()
					if parentBin.OperatorToken.Kind == op {
						return
					}
				}

				// Gather and classify operands
				operands, chainOp := analyzer.GatherLogicalOperands(node)
				if len(operands) < 2 {
					return
				}

				// Analyze and report chains
				chainAnalyzer.AnalyzeChain(operands, chainOp, node)
			},
		}
	},
})
