package jsx_props_no_multi_spaces

import (
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// JsxPropsNoMultiSpacesRule disallows multiple spaces between inline JSX props.
var JsxPropsNoMultiSpacesRule = rule.Rule{
	Name:   "react/jsx-props-no-multi-spaces",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSXInContext(ctx) {
			return nil
		}
		ruleCtx := ctx
		text := ruleCtx.SourceFile.Text()
		cursor := utils.LineCursorFor(ruleCtx)

		check := func(node *ast.Node) {
			var props []*ast.Node
			var tagNameEnd int
			var tagName *ast.Node

			switch node.Kind {
			case ast.KindJsxOpeningElement:
				opening := node.AsJsxOpeningElement()
				tagName = opening.TagName
				tagNameEnd = getTagNameEnd(ruleCtx, opening.TagName, opening.TypeArguments)
				attrs := opening.Attributes.AsJsxAttributes()
				if attrs.Properties != nil {
					props = attrs.Properties.Nodes
				}
			case ast.KindJsxSelfClosingElement:
				self := node.AsJsxSelfClosingElement()
				tagName = self.TagName
				tagNameEnd = getTagNameEnd(ruleCtx, self.TagName, self.TypeArguments)
				attrs := self.Attributes.AsJsxAttributes()
				if attrs.Properties != nil {
					props = attrs.Properties.Nodes
				}
			}

			if len(props) == 0 {
				return
			}

			// Check between tag name and first attribute
			firstTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, props[0])
			tagDisplayName := getTagDisplayName(ruleCtx, tagName)
			checkGap(ruleCtx, text, cursor, tagNameEnd, firstTrimmed.Pos(), firstTrimmed.End(), props[0], tagDisplayName, getDisplayName(ruleCtx, props[0]))

			// Check between consecutive attributes
			for i := 1; i < len(props); i++ {
				prevTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, props[i-1])
				currTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, props[i])
				checkGap(ruleCtx, text, cursor, prevTrimmed.End(), currTrimmed.Pos(), currTrimmed.End(), props[i], getDisplayName(ruleCtx, props[i-1]), getDisplayName(ruleCtx, props[i]))
			}
		}

		return rule.RuleListeners{
			ast.KindJsxOpeningElement:     check,
			ast.KindJsxSelfClosingElement: check,
		}
	},
}

// getTagNameEnd returns the effective end position of the tag name area,
// including TypeArguments if present (e.g., `<App<T>` -> end of `>`).
func getTagNameEnd(ctx rule.RuleContext, tagName *ast.Node, typeArgs *ast.NodeList) int {
	if typeArgs != nil && len(typeArgs.Nodes) > 0 {
		// NodeList.End points at the parsed closing angle token. Looking the
		// token up from that parser-owned boundary avoids mistaking a `>` in
		// trailing trivia (notably a block comment) for the delimiter.
		closeAngle := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, typeArgs.End())
		text := ctx.SourceFile.Text()
		if closeAngle.Pos() < len(text) && text[closeAngle.Pos()] == '>' {
			return closeAngle.End()
		}
	}
	trimmed := utils.TrimNodeTextRange(ctx.SourceFile, tagName)
	return trimmed.End()
}

func getTagDisplayName(ctx rule.RuleContext, tagName *ast.Node) string {
	if tagName == nil {
		return "element"
	}
	trimmed := utils.TrimNodeTextRange(ctx.SourceFile, tagName)
	return ctx.SourceFile.Text()[trimmed.Pos():trimmed.End()]
}

func getDisplayName(ctx rule.RuleContext, node *ast.Node) string {
	if ast.IsJsxSpreadAttribute(node) {
		return utils.TrimmedNodeText(ctx.SourceFile, node.AsJsxSpreadAttribute().Expression)
	}
	if name := reactutil.GetJsxPropName(node); name != "" {
		return name
	}
	return "element"
}

// hasEmptyLines mirrors upstream's comparison of the previous JSX node, every
// comment before the current attribute, and the current attribute. A comment is
// one item regardless of newlines inside it, while any ECMAScript whitespace on
// an otherwise empty intervening line still contributes to the location gap.
func hasEmptyLines(sf *ast.SourceFile, cursor *utils.LineColumnCursor, comments *rule.CommentStore, startPos, endPos int) bool {
	previousEnd := startPos
	for _, comment := range comments.InRange(startPos, endPos) {
		if cursor.Line(sf, comment.Pos())-cursor.Line(sf, previousEnd) >= 2 {
			return true
		}
		if comment.End() > previousEnd {
			previousEnd = comment.End()
		}
	}
	return cursor.Line(sf, endPos)-cursor.Line(sf, previousEnd) >= 2
}

func checkGap(ctx rule.RuleContext, text string, cursor *utils.LineColumnCursor, prevEnd, currStart, currEnd int, reportNode *ast.Node, prevName, currName string) {
	sf := ctx.SourceFile
	prevEndLine := cursor.Line(sf, prevEnd)
	currEndLine := cursor.Line(sf, currEnd)

	if prevEndLine == currEndLine {
		// Same line (both prev end and curr end on same line) - check for multiple spaces
		between := text[prevEnd:currStart]
		if between != " " {
			ctx.ReportNodeWithDeferredFixes(reportNode, rule.RuleMessage{
				Id:          "onlyOneSpace",
				Description: fmt.Sprintf("Expected only one space between \"%s\" and \"%s\"", prevName, currName),
			}, func() []rule.RuleFix {
				return []rule.RuleFix{
					{
						Text:  " ",
						Range: core.NewTextRange(prevEnd, currStart),
					},
				}
			})
		}
	} else {
		// Different lines - comments bridge gaps, but empty lines around them do not.
		if hasEmptyLines(sf, cursor, ctx.Comments, prevEnd, currStart) {
			ctx.ReportNode(reportNode, rule.RuleMessage{
				Id:          "noLineGap",
				Description: fmt.Sprintf("Expected no line gap between \"%s\" and \"%s\"", prevName, currName),
			})
		}
	}
}
