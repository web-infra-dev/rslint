package jsx_closing_tag_location

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed jsx_closing_tag_location.schema.json
var schemaJSON []byte

// JsxClosingTagLocationRule enforces the closing tag location for multiline JSX.
var JsxClosingTagLocationRule = rule.Rule{
	Name:   "react/jsx-closing-tag-location",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSX(ctx.SourceFile) {
			return nil
		}
		ruleCtx := ctx
		// Default: "tag-aligned"
		location := "tag-aligned"

		// Parse options
		if len(options) > 0 {
			switch v := options[0].(type) {
			case string:
				location = v
			case map[string]interface{}:
				if loc, ok := v["location"].(string); ok {
					location = loc
				}
			}
		}

		checkClosing := func(node *ast.Node) {
			var openingNode *ast.Node

			switch node.Kind {
			case ast.KindJsxClosingElement:
				// The parent of a JsxClosingElement is the JsxElement
				parent := node.Parent
				if parent == nil || !ast.IsJsxElement(parent) {
					return
				}
				openingNode = parent.AsJsxElement().OpeningElement
			case ast.KindJsxClosingFragment:
				parent := node.Parent
				if parent == nil || !ast.IsJsxFragment(parent) {
					return
				}
				openingNode = parent.AsJsxFragment().OpeningFragment
			default:
				return
			}

			lineStarts := ruleCtx.SourceFile.ECMALineMap()
			text := ruleCtx.SourceFile.Text()

			openingTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, openingNode)
			closingTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, node)

			openingLine := scanner.ComputeLineOfPosition(lineStarts, openingTrimmed.Pos())
			closingLine := scanner.ComputeLineOfPosition(lineStarts, closingTrimmed.Pos())

			// If opening and closing are on the same line, skip
			if openingLine == closingLine {
				return
			}

			closingLineStart := int(lineStarts[closingLine])

			// Check if the closing tag is the first non-whitespace on its line
			isFirstOnLine := true
			for i := closingLineStart; i < closingTrimmed.Pos(); i++ {
				ch := text[i]
				if ch != ' ' && ch != '\t' {
					isFirstOnLine = false
					break
				}
			}

			openingCol := openingTrimmed.Pos() - int(lineStarts[openingLine])
			closingCol := closingTrimmed.Pos() - closingLineStart

			// Compute expected indentation length without allocating strings on the hot path
			var expectedIndentLen int
			var lineAlignedIndent string
			switch location {
			case "tag-aligned":
				expectedIndentLen = openingCol
			case "line-aligned":
				lineStart := int(lineStarts[openingLine])
				indentEnd := lineStart
				for indentEnd < len(text) && (text[indentEnd] == ' ' || text[indentEnd] == '\t') {
					indentEnd++
				}
				lineAlignedIndent = text[lineStart:indentEnd]
				expectedIndentLen = len(lineAlignedIndent)
			}

			if closingCol == expectedIndentLen {
				return
			}

			expectedIndent := func() string {
				if location == "tag-aligned" {
					return strings.Repeat(" ", openingCol)
				}
				return lineAlignedIndent
			}

			if !isFirstOnLine {
				ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
					Id:          "onOwnLine",
					Description: "Closing tag of a multiline JSX expression must be on its own line.",
				}, func() []rule.RuleFix {
					wsStart := closingTrimmed.Pos()
					for wsStart > closingLineStart && (text[wsStart-1] == ' ' || text[wsStart-1] == '\t') {
						wsStart--
					}
					return []rule.RuleFix{
						{
							Text:  "\n" + expectedIndent(),
							Range: core.NewTextRange(wsStart, closingTrimmed.Pos()),
						},
					}
				})
			} else {
				msgId := "matchIndent"
				msgDesc := "Expected closing tag to match indentation of opening."
				if location == "line-aligned" {
					msgId = "alignWithOpening"
					msgDesc = "Expected closing tag to be aligned with the line containing the opening tag"
				}
				ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
					Id:          msgId,
					Description: msgDesc,
				}, func() []rule.RuleFix {
					return []rule.RuleFix{
						{
							Text:  expectedIndent(),
							Range: core.NewTextRange(closingLineStart, closingTrimmed.Pos()),
						},
					}
				})
			}
		}

		return rule.RuleListeners{
			ast.KindJsxClosingElement:  checkClosing,
			ast.KindJsxClosingFragment: checkClosing,
		}
	},
}
