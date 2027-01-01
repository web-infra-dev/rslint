package jsx_curly_newline

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed jsx_curly_newline.schema.json
var schemaJSON []byte

const (
	consistent = "consistent"
	require    = "require"
	forbid     = "forbid"
)

type options struct {
	singleline string
	multiline  string
}

func parseOptions(raw []any) options {
	result := options{singleline: consistent, multiline: consistent}
	if len(raw) == 0 {
		return result
	}
	if value, ok := raw[0].(string); ok && value == "never" {
		return options{singleline: forbid, multiline: forbid}
	}
	if value, ok := raw[0].(map[string]any); ok {
		if singleline, ok := value["singleline"].(string); ok {
			result.singleline = singleline
		}
		if multiline, ok := value["multiline"].(string); ok {
			result.multiline = multiline
		}
	}
	return result
}

func requiresNewlinesForMode(mode string, hasLeftNewline bool) bool {
	switch mode {
	case forbid:
		return false
	case require:
		return true
	default:
		return hasLeftNewline
	}
}

func requiresNewlines(option options, start, end int, lineMap []core.TextPos, hasLeftNewline bool) bool {
	multiline := start != end && scanner.ComputeLineOfPosition(lineMap, start) != scanner.ComputeLineOfPosition(lineMap, end)
	mode := option.singleline
	if multiline {
		mode = option.multiline
	}
	return requiresNewlinesForMode(mode, hasLeftNewline)
}

// JsxCurlyNewlineRule enforces matching line breaks immediately within JSX
// expression-container braces. JSX spread children are excluded because the
// upstream listener is JSXExpressionContainer-only.
var JsxCurlyNewlineRule = rule.Rule{
	Name:   "react/jsx-curly-newline",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveJSXInContext(ctx) {
			return nil
		}
		ruleCtx := ctx
		option := parseOptions(rawOptions)
		text := ruleCtx.SourceFile.Text()
		var lineMap []core.TextPos

		return rule.RuleListeners{
			ast.KindJsxExpression: func(node *ast.Node) {
				expression := node.AsJsxExpression()
				if expression == nil || expression.DotDotDotToken != nil {
					return
				}
				trimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, node)
				openPos, closePos := trimmed.Pos(), trimmed.End()-1
				if openPos < 0 || closePos <= openPos || closePos >= len(text) || text[openPos] != '{' || text[closePos] != '}' {
					return
				}

				innerLow, innerHigh := openPos+1, closePos
				// ESLint's token APIs exclude comments. Use the parser-backed comment
				// ranges rather than scanning text, which would mistake comment-like
				// content in strings, regexps, and templates for trivia.
				var comments []*ast.CommentRange
				if strings.IndexByte(text[innerLow:innerHigh], '/') >= 0 {
					comments = ruleCtx.Comments.InRange(innerLow, innerHigh)
				}
				firstCode := skipLeadingComments(text, innerLow, innerHigh, comments)
				lastCodeEnd := skipTrailingComments(text, innerLow, innerHigh, comments)
				hasLeftNewline := ecmascript.ContainsLineTerminator(text, innerLow, firstCode)
				hasRightNewline := ecmascript.ContainsLineTerminator(text, lastCodeEnd, innerHigh)
				// ESTree expression ranges exclude brace-adjacent trivia and tsgo-only
				// ParenthesizedExpression wrappers. Empty JSX expressions use their
				// authored interior.
				spanStart, spanEnd := firstCode, lastCodeEnd
				if expression.Expression != nil {
					estreeExpression := ast.SkipParentheses(expression.Expression)
					estreeRange := utils.TrimNodeTextRange(ruleCtx.SourceFile, estreeExpression)
					spanStart, spanEnd = estreeRange.Pos(), estreeRange.End()
				}
				var needsNewlines bool
				if option.singleline == option.multiline {
					needsNewlines = requiresNewlinesForMode(option.singleline, hasLeftNewline)
				} else {
					if spanStart != spanEnd && lineMap == nil {
						lineMap = ruleCtx.SourceFile.ECMALineMap()
					}
					needsNewlines = requiresNewlines(option, spanStart, spanEnd, lineMap, hasLeftNewline)
				}

				if hasLeftNewline && !needsNewlines {
					ruleCtx.ReportRangeWithDeferredFixes(
						core.NewTextRange(openPos, openPos+1),
						rule.RuleMessage{Id: "unexpectedAfter", Description: "Unexpected newline after '{'."},
						func() []rule.RuleFix {
							if ecmascript.StringTrim(text[innerLow:firstCode]) != "" {
								return nil
							}
							return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(innerLow, firstCode))}
						},
					)
				} else if !hasLeftNewline && needsNewlines {
					ruleCtx.ReportRangeWithDeferredFixes(
						core.NewTextRange(openPos, openPos+1),
						rule.RuleMessage{Id: "expectedAfter", Description: "Expected newline after '{'."},
						func() []rule.RuleFix {
							return []rule.RuleFix{{Text: "\n", Range: core.NewTextRange(innerLow, innerLow)}}
						},
					)
				}

				if hasRightNewline && !needsNewlines {
					ruleCtx.ReportRangeWithDeferredFixes(
						core.NewTextRange(closePos, closePos+1),
						rule.RuleMessage{Id: "unexpectedBefore", Description: "Unexpected newline before '}'."},
						func() []rule.RuleFix {
							if ecmascript.StringTrim(text[lastCodeEnd:innerHigh]) != "" {
								return nil
							}
							return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(lastCodeEnd, innerHigh))}
						},
					)
				} else if !hasRightNewline && needsNewlines {
					ruleCtx.ReportRangeWithDeferredFixes(
						core.NewTextRange(closePos, closePos+1),
						rule.RuleMessage{Id: "expectedBefore", Description: "Expected newline before '}'."},
						func() []rule.RuleFix {
							return []rule.RuleFix{{Text: "\n", Range: core.NewTextRange(innerHigh, innerHigh)}}
						},
					)
				}
			},
		}
	},
}

func skipLeadingComments(text string, start, end int, comments []*ast.CommentRange) int {
	position := start
	for _, comment := range comments {
		if comment.Pos() < position {
			continue
		}
		if comment.End() > end || !ecmascript.IsBlank(text[position:comment.Pos()]) {
			break
		}
		position = comment.End()
	}
	return ecmascript.SkipLeadingWhitespace(text, position, end)
}

func skipTrailingComments(text string, start, end int, comments []*ast.CommentRange) int {
	position := end
	for index := len(comments) - 1; index >= 0; index-- {
		comment := comments[index]
		if comment.End() > position {
			continue
		}
		if comment.Pos() < start || !ecmascript.IsBlank(text[comment.End():position]) {
			break
		}
		position = comment.Pos()
	}
	return ecmascript.SkipTrailingWhitespace(text, start, position)
}
