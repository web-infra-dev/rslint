package no_explicit_any

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_explicit_any.schema.json
var schemaJSON []byte

type NoExplicitAnyOptions struct {
	FixToUnknown   bool `json:"fixToUnknown"`
	IgnoreRestArgs bool `json:"ignoreRestArgs"`
}

func buildUnexpectedAnyMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedAny",
		Description: "Unexpected any. Specify a different type.",
	}
}

func buildSuggestUnknownMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "suggestUnknown",
		Description: "Use `unknown` instead, this will force you to explicitly, and safely assert the type is correct.",
	}
}

func buildSuggestNeverMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "suggestNever",
		Description: "Use `never` instead, this is useful when instantiating generic type parameters that you don't need to know the type of.",
	}
}

func buildSuggestPropertyKeyMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "suggestPropertyKey",
		Description: "Use `PropertyKey` instead, this is more explicit than `keyof any`.",
	}
}

func parseOptions(options []any) NoExplicitAnyOptions {
	opts := NoExplicitAnyOptions{}
	if len(options) == 0 {
		return opts
	}
	m, _ := options[0].(map[string]interface{})
	if v, ok := m["fixToUnknown"].(bool); ok {
		opts.FixToUnknown = v
	}
	if v, ok := m["ignoreRestArgs"].(bool); ok {
		opts.IgnoreRestArgs = v
	}
	return opts
}

func parentSkippingTypeParens(node *ast.Node) *ast.Node {
	parent := node.Parent
	for parent != nil && parent.Kind == ast.KindParenthesizedType {
		parent = parent.Parent
	}
	return parent
}

func isRestParameterTypeOfFunction(param *ast.Node, typeNode *ast.Node) bool {
	if param == nil || param.Kind != ast.KindParameter || param.Parent == nil {
		return false
	}
	p := param.AsParameterDeclaration()
	if p == nil || p.DotDotDotToken == nil || p.Type == nil {
		return false
	}
	if ast.SkipTypeParentheses(p.Type) != typeNode {
		return false
	}
	return ast.IsFunctionLike(param.Parent) && param.Parent.Kind != ast.KindIndexSignature
}

// isAnyInRestParameter mirrors upstream's isNodeDescendantOfRestElementInFunction,
// exempting only direct rest-parameter array/tuple annotations:
// `...args: any[]`, `...args: readonly any[]`, `...args: [any]`,
// `...args: readonly [any]`, `...args: Array<any>`, `...args: ReadonlyArray<any>`.
func isAnyInRestParameter(node *ast.Node) bool {
	p1 := parentSkippingTypeParens(node)
	if p1 == nil {
		return false
	}

	switch p1.Kind {
	case ast.KindTypeReference:
		typeRef := p1.AsTypeReferenceNode()
		if typeRef == nil || !ast.IsIdentifier(typeRef.TypeName) {
			return false
		}
		name := typeRef.TypeName.AsIdentifier().Text
		if name != "Array" && name != "ReadonlyArray" {
			return false
		}
		return isRestParameterTypeOfFunction(parentSkippingTypeParens(p1), p1)

	case ast.KindArrayType, ast.KindTupleType:
		p2 := parentSkippingTypeParens(p1)
		if isRestParameterTypeOfFunction(p2, p1) {
			return true
		}
		if p2 != nil && p2.Kind == ast.KindTypeOperator {
			typeOp := p2.AsTypeOperatorNode()
			if typeOp != nil && typeOp.Operator == ast.KindReadonlyKeyword {
				return isRestParameterTypeOfFunction(parentSkippingTypeParens(p2), p2)
			}
		}
		return false
	}

	return false
}

func enclosingKeyofOperator(node *ast.Node) *ast.Node {
	parent := parentSkippingTypeParens(node)
	if parent == nil || parent.Kind != ast.KindTypeOperator {
		return nil
	}
	typeOp := parent.AsTypeOperatorNode()
	if typeOp == nil || typeOp.Operator != ast.KindKeyOfKeyword {
		return nil
	}
	return parent
}

func anyKeywordRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	const keyword = "any"
	end := node.End()
	start := end - len(keyword)
	text := sourceFile.Text()
	// Parsed keyword nodes end at the token boundary, so the validated suffix
	// avoids rescanning leading trivia. Reparsed or synthetic nodes keep the
	// scanner-backed behavior.
	if start >= 0 && end <= len(text) && text[start:end] == keyword {
		return core.NewTextRange(start, end)
	}
	return utils.TrimNodeTextRange(sourceFile, node)
}

var NoExplicitAnyRule = rule.CreateRule(rule.Rule{
	Name:   "no-explicit-any",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		return rule.RuleListeners{
			ast.KindAnyKeyword: func(node *ast.Node) {
				if opts.IgnoreRestArgs && isAnyInRestParameter(node) {
					return
				}

				reportRange := anyKeywordRange(ctx.SourceFile, node)
				keyofNode := enclosingKeyofOperator(node)
				if opts.FixToUnknown {
					if keyofNode != nil {
						ctx.ReportRangeWithDeferredFixes(reportRange, buildUnexpectedAnyMessage(), func() []rule.RuleFix {
							return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, keyofNode, "PropertyKey")}
						})
						return
					}
					ctx.ReportRangeWithDeferredFixes(reportRange, buildUnexpectedAnyMessage(), func() []rule.RuleFix {
						return []rule.RuleFix{rule.RuleFixReplaceRange(reportRange, "unknown")}
					})
					return
				}

				if keyofNode != nil {
					ctx.ReportRangeWithDeferredSuggestions(reportRange, buildUnexpectedAnyMessage(), func() []rule.RuleSuggestion {
						return []rule.RuleSuggestion{{
							Message:  buildSuggestPropertyKeyMessage(),
							FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, keyofNode, "PropertyKey")},
						}}
					})
					return
				}

				ctx.ReportRangeWithDeferredSuggestions(reportRange, buildUnexpectedAnyMessage(), func() []rule.RuleSuggestion {
					return []rule.RuleSuggestion{
						{
							Message:  buildSuggestUnknownMessage(),
							FixesArr: []rule.RuleFix{rule.RuleFixReplaceRange(reportRange, "unknown")},
						},
						{
							Message:  buildSuggestNeverMessage(),
							FixesArr: []rule.RuleFix{rule.RuleFixReplaceRange(reportRange, "never")},
						},
					}
				})
			},
		}
	},
})
