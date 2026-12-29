package no_unnecessary_template_expression

import (
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func buildNoUnnecessaryTemplateExpressionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noUnnecessaryTemplateExpression",
		Description: "Template literal expression is unnecessary and can be simplified.",
	}
}

func isUnderlyingTypeString(t *checker.Type) bool {
	return utils.Every(utils.UnionTypeParts(t), func(t *checker.Type) bool {
		return utils.Some(utils.IntersectionTypeParts(t), func(t *checker.Type) bool {
			return utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike)
		})
	})
}

func isAnyLiteral(node *ast.Node) bool {
	return ast.IsLiteralExpression(node) || ast.IsBooleanLiteral(node) || node.Kind == ast.KindNullKeyword
}

func isFixableIdentifier(node *ast.Node) bool {
	if ast.IsIdentifier(node) {
		name := node.AsIdentifier().Text
		return name == "undefined" || name == "Infinity" || name == "NaN"
	}
	return node.Kind == ast.KindUndefinedKeyword
}

func startsWithNewline(str string) bool {
	return strings.HasPrefix(str, "\n") || strings.HasPrefix(str, "\r\n")
}

func isWhitespace(str string) bool {
	// allow empty string too since we went to allow
	// `      ${''}
	// `;
	//
	// in addition to
	// `${'        '}
	// `;

	for _, r := range str {
		if !ecmascript.IsWhiteSpaceOrLineTerminator(r) {
			return false
		}
	}
	return true
}

func endsWithUnescapedDollarSign(text string) bool {
	if !strings.HasSuffix(text, "$") {
		return false
	}

	backslashes := 0
	for i := len(text) - 2; i >= 0 && text[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 0
}

func escapeTemplateMetacharacters(text string) string {
	var output strings.Builder
	output.Grow(len(text))
	backslashes := 0
	for i := range len(text) {
		ch := text[i]
		if ch == '\\' {
			output.WriteByte(ch)
			backslashes++
			continue
		}

		if backslashes%2 == 0 && (ch == '`' || ch == '$' && i+1 < len(text) && text[i+1] == '{') {
			output.WriteByte('\\')
		}
		output.WriteByte(ch)
		backslashes = 0
	}
	return output.String()
}

func escapeTrailingDollarSign(text string) string {
	return text[:len(text)-1] + "\\$"
}

func interpolationValueNode(node *ast.Node) *ast.Node {
	if ast.IsLiteralTypeNode(node) {
		return node.AsLiteralTypeNode().Literal
	}
	return node
}

func skipESTreeTransparentParentheses(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.AsParenthesizedExpression().Expression
		case ast.KindParenthesizedType:
			node = node.AsParenthesizedTypeNode().Type
		default:
			return node
		}
	}
	return nil
}

func canonicalizeRegularExpressionFlags(text string) string {
	slash := strings.LastIndexByte(text, '/')
	if slash < 0 || slash == len(text)-1 {
		return text
	}

	flags := text[slash+1:]
	var output strings.Builder
	output.Grow(len(text))
	output.WriteString(text[:slash+1])
	for _, flag := range "dgimsuvy" {
		if strings.ContainsRune(flags, flag) {
			output.WriteRune(flag)
		}
	}
	return output.String()
}

func templateHeadRawText(sourceFile *ast.SourceFile, node *ast.TemplateHeadNode) string {
	textRange := utils.TrimNodeTextRange(sourceFile, node)
	sourceText := sourceFile.Text()
	if textRange.Pos() < 0 || textRange.End() > len(sourceText) || textRange.Pos()+1 > textRange.End()-2 {
		return ""
	}
	return sourceText[textRange.Pos()+1 : textRange.End()-2]
}

func templateLiteralRawText(sourceFile *ast.SourceFile, node *ast.TemplateMiddleOrTail) string {
	textRange := utils.TrimNodeTextRange(sourceFile, node)
	sourceText := sourceFile.Text()
	endOffset := 1
	if node.Kind == ast.KindTemplateMiddle {
		endOffset = 2
	}
	if textRange.Pos() < 0 || textRange.End() > len(sourceText) || textRange.Pos()+1 > textRange.End()-endOffset {
		return ""
	}
	return sourceText[textRange.Pos()+1 : textRange.End()-endOffset]
}

// interpolationDelimiterRange locates the actual `${` and `}` bytes enclosing
// a template span, returning false for malformed or unterminated spans.
func interpolationDelimiterRange(sourceFile *ast.SourceFile, prevQuasiEnd int, nextQuasiLiteral *ast.TemplateMiddleOrTail) (core.TextRange, bool) {
	sourceText := sourceFile.Text()
	openPos := prevQuasiEnd - 2
	if openPos < 0 || prevQuasiEnd > len(sourceText) || sourceText[openPos] != '$' || sourceText[openPos+1] != '{' {
		return core.TextRange{}, false
	}
	closePos := utils.TrimNodeTextRange(sourceFile, nextQuasiLiteral).Pos()
	if closePos < prevQuasiEnd || closePos >= len(sourceText) || sourceText[closePos] != '}' {
		return core.TextRange{}, false
	}
	return core.NewTextRange(openPos, closePos+1), true
}

// singleInterpolationReportRange computes the report range for a trivial
// single-expression template by stepping 2 runes before and 1 rune after
// expressionRange (matching ESTree's UTF-16 offset behavior without splitting
// multi-byte UTF-8 whitespace such as U+3000 or U+00A0), clamped to delimRange.
func singleInterpolationReportRange(sourceText string, expressionRange, delimRange core.TextRange) core.TextRange {
	start := expressionRange.Pos()
	for range 2 {
		if start <= delimRange.Pos() {
			start = delimRange.Pos()
			break
		}
		_, size := utf8.DecodeLastRuneInString(sourceText[:start])
		if size <= 0 || start-size < delimRange.Pos() {
			start = delimRange.Pos()
			break
		}
		start -= size
	}
	end := expressionRange.End()
	if end < delimRange.End() {
		_, size := utf8.DecodeRuneInString(sourceText[end:])
		if size > 0 && end+size <= delimRange.End() {
			end += size
		} else {
			end = delimRange.End()
		}
	} else {
		end = delimRange.End()
	}
	return core.NewTextRange(start, end)
}

func interpolationFixes(sourceFile *ast.SourceFile, interpolation *ast.Node, nextCharacterIsOpeningCurlyBrace bool) ([]rule.RuleFix, bool, bool) {
	node := interpolationValueNode(interpolation)
	textRange := utils.TrimNodeTextRange(sourceFile, node)
	sourceText := sourceFile.Text()
	if textRange.Pos() < 0 || textRange.End() > len(sourceText) || textRange.Pos() >= textRange.End() {
		return nil, nextCharacterIsOpeningCurlyBrace, false
	}

	switch node.Kind {
	case ast.KindStringLiteral:
		raw := sourceText[textRange.Pos():textRange.End()]
		if len(raw) < 2 || (raw[0] != '\'' && raw[0] != '"') || raw[len(raw)-1] != raw[0] {
			return nil, nextCharacterIsOpeningCurlyBrace, false
		}
		replacement := escapeTemplateMetacharacters(raw[1 : len(raw)-1])
		if nextCharacterIsOpeningCurlyBrace && endsWithUnescapedDollarSign(replacement) {
			replacement = escapeTrailingDollarSign(replacement)
		}
		if replacement != "" {
			nextCharacterIsOpeningCurlyBrace = strings.HasPrefix(replacement, "{")
		}
		return []rule.RuleFix{rule.RuleFixReplaceRange(textRange, replacement)}, nextCharacterIsOpeningCurlyBrace, true

	case ast.KindNoSubstitutionTemplateLiteral:
		if textRange.End()-textRange.Pos() < 2 || sourceText[textRange.Pos()] != '`' || sourceText[textRange.End()-1] != '`' {
			return nil, nextCharacterIsOpeningCurlyBrace, false
		}
		rawText := sourceText[textRange.Pos()+1 : textRange.End()-1]
		fixes := []rule.RuleFix{
			rule.RuleFixRemoveRange(core.NewTextRange(textRange.Pos(), textRange.Pos()+1)),
			rule.RuleFixRemoveRange(core.NewTextRange(textRange.End()-1, textRange.End())),
		}
		if nextCharacterIsOpeningCurlyBrace && endsWithUnescapedDollarSign(rawText) {
			fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(textRange.End()-2, textRange.End()-2), "\\"))
		}
		if rawText != "" {
			nextCharacterIsOpeningCurlyBrace = strings.HasPrefix(rawText, "{")
		}
		return fixes, nextCharacterIsOpeningCurlyBrace, true

	case ast.KindTemplateExpression:
		if textRange.End()-textRange.Pos() < 2 || sourceText[textRange.Pos()] != '`' || sourceText[textRange.End()-1] != '`' {
			return nil, nextCharacterIsOpeningCurlyBrace, false
		}
		template := node.AsTemplateExpression()
		fixes := []rule.RuleFix{
			rule.RuleFixRemoveRange(core.NewTextRange(textRange.Pos(), textRange.Pos()+1)),
			rule.RuleFixRemoveRange(core.NewTextRange(textRange.End()-1, textRange.End())),
		}
		if template.TemplateSpans != nil && len(template.TemplateSpans.Nodes) > 0 {
			lastSpan := template.TemplateSpans.Nodes[len(template.TemplateSpans.Nodes)-1].AsTemplateSpan()
			if nextCharacterIsOpeningCurlyBrace && endsWithUnescapedDollarSign(templateLiteralRawText(sourceFile, lastSpan.Literal)) {
				fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(textRange.End()-2, textRange.End()-2), "\\"))
			}
		}
		return fixes, nextCharacterIsOpeningCurlyBrace, true
	}

	if isFixableIdentifier(node) {
		return nil, false, true
	}

	replacement, ok := utils.GetStaticExpressionValue(node)
	if !ok {
		return nil, false, false
	}
	if node.Kind == ast.KindRegularExpressionLiteral {
		replacement = canonicalizeRegularExpressionFlags(replacement)
		replacement = strings.ReplaceAll(replacement, "\\", "\\\\")
	}
	replacement = escapeTemplateMetacharacters(replacement)
	if nextCharacterIsOpeningCurlyBrace && endsWithUnescapedDollarSign(replacement) {
		replacement = escapeTrailingDollarSign(replacement)
	}
	if replacement != "" {
		nextCharacterIsOpeningCurlyBrace = strings.HasPrefix(replacement, "{")
	}
	return []rule.RuleFix{rule.RuleFixReplaceRange(textRange, replacement)}, nextCharacterIsOpeningCurlyBrace, true
}

var NoUnnecessaryTemplateExpressionRule = rule.CreateRule(rule.Rule{
	Name:             "no-unnecessary-template-expression",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		reportSingleInterpolation := func(templateNode *ast.Node, head *ast.TemplateHeadNode, spanExpr *ast.Node, spanLiteral *ast.TemplateMiddleOrTail) {
			delimRange, ok := interpolationDelimiterRange(ctx.SourceFile, head.End(), spanLiteral)
			if !ok {
				return
			}
			logicalExpression := skipESTreeTransparentParentheses(spanExpr)
			expressionRange := utils.TrimNodeTextRange(ctx.SourceFile, logicalExpression)
			if expressionRange.Pos() < delimRange.Pos()+2 || expressionRange.End() > delimRange.End()-1 || expressionRange.Pos() > expressionRange.End() {
				return
			}
			sourceText := ctx.SourceFile.Text()
			reportRange := singleInterpolationReportRange(sourceText, expressionRange, delimRange)
			ctx.ReportRangeWithDeferredFixes(
				reportRange,
				buildNoUnnecessaryTemplateExpressionMessage(),
				func() []rule.RuleFix {
					replacement := sourceText[expressionRange.Pos():expressionRange.End()]
					if !utils.IsStrongPrecedenceNode(logicalExpression) && typescriptutil.IsWeakPrecedenceParent(templateNode) {
						replacement = "(" + replacement + ")"
					}
					return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, templateNode, replacement)}
				},
			)
		}

		isUnnecessaryValueInterpolation := func(expression *ast.Node, prevQuasiEnd int, nextQuasiLiteral *ast.TemplateMiddleOrTail) bool {
			if ast.IsLiteralTypeNode(expression) {
				expression = expression.AsLiteralTypeNode().Literal
			}

			if !isFixableIdentifier(expression) {
				if ast.IsStringLiteralLike(expression) {
					var raw string
					if nextQuasiLiteral.Kind == ast.KindTemplateMiddle {
						raw = nextQuasiLiteral.AsTemplateMiddle().RawText
					} else {
						raw = nextQuasiLiteral.AsTemplateTail().RawText
					}

					// allow trailing whitespace literal
					if startsWithNewline(raw) && isWhitespace(expression.Text()) {
						return false
					}
				} else if !isAnyLiteral(expression) && !ast.IsTemplateExpression(expression) {
					return false
				}
			}

			return !utils.HasCommentsInRange(ctx.SourceFile, core.NewTextRange(prevQuasiEnd, nextQuasiLiteral.Pos())) &&
				!utils.HasCommentsInRange(ctx.SourceFile, core.NewTextRange(nextQuasiLiteral.Pos(), utils.TrimNodeTextRange(ctx.SourceFile, nextQuasiLiteral).Pos()))
		}

		isTrivialInterpolation := func(templateSpans *ast.NodeList, head *ast.TemplateHeadNode, firstSpanLiteral *ast.Node) bool {
			return len(templateSpans.Nodes) == 1 && head.AsTemplateHead().Text == "" && firstSpanLiteral.Text() == "" && !utils.HasCommentsInRange(ctx.SourceFile, core.NewTextRange(head.End(), firstSpanLiteral.Pos())) && !utils.HasCommentsInRange(ctx.SourceFile, core.NewTextRange(firstSpanLiteral.Pos(), utils.TrimNodeTextRange(ctx.SourceFile, firstSpanLiteral).Pos()))
		}

		isEnumMemberType := func(t *checker.Type) bool {
			return utils.TypeRecurser(t, func(t *checker.Type) bool {
				symbol := checker.Type_symbol(t)
				return symbol != nil && symbol.ValueDeclaration() != nil && ast.IsEnumMember(symbol.ValueDeclaration())
			})
		}

		type interpolationInfo struct {
			expression       *ast.Node
			literal          *ast.TemplateMiddleOrTail
			previousLiteral  *ast.TemplateMiddleOrTail
			previousQuasiEnd int
		}

		checkTemplateSpans := func(templateSpans *ast.NodeList, head *ast.TemplateHeadNode) {
			var infos []interpolationInfo
			for i := range len(templateSpans.Nodes) {
				span := templateSpans.Nodes[i]
				var prevQuasiEnd int
				var previousLiteral *ast.TemplateMiddleOrTail
				if i == 0 {
					prevQuasiEnd = head.End()
				} else {
					if templateSpans.Nodes[i-1].Kind == ast.KindTemplateSpan {
						previousLiteral = templateSpans.Nodes[i-1].AsTemplateSpan().Literal
					} else {
						previousLiteral = templateSpans.Nodes[i-1].AsTemplateLiteralTypeSpan().Literal
					}
					prevQuasiEnd = previousLiteral.End()
				}

				var expr *ast.Node
				var literal *ast.TemplateMiddleOrTail
				if span.Kind == ast.KindTemplateSpan {
					s := span.AsTemplateSpan()
					expr = s.Expression
					literal = s.Literal
				} else {
					s := span.AsTemplateLiteralTypeSpan()
					expr = s.Type
					literal = s.Literal
				}

				if !isUnnecessaryValueInterpolation(expr, prevQuasiEnd, literal) {
					continue
				}
				infos = append(infos, interpolationInfo{
					expression:       expr,
					literal:          literal,
					previousLiteral:  previousLiteral,
					previousQuasiEnd: prevQuasiEnd,
				})
			}

			nextCharacterIsOpeningCurlyBrace := false
			for i := len(infos) - 1; i >= 0; i-- {
				info := infos[i]
				reportRange, ok := interpolationDelimiterRange(ctx.SourceFile, info.previousQuasiEnd, info.literal)
				if !ok {
					continue
				}
				ctx.ReportRangeWithDeferredFixes(reportRange, buildNoUnnecessaryTemplateExpressionMessage(), func() []rule.RuleFix {
					nextQuasiRawText := templateLiteralRawText(ctx.SourceFile, info.literal)
					if nextQuasiRawText != "" {
						nextCharacterIsOpeningCurlyBrace = strings.HasPrefix(nextQuasiRawText, "{")
					}

					expressionFixes, nextIsCurly, ok := interpolationFixes(ctx.SourceFile, info.expression, nextCharacterIsOpeningCurlyBrace)
					nextCharacterIsOpeningCurlyBrace = nextIsCurly
					if !ok {
						return nil
					}

					expressionRange := utils.TrimNodeTextRange(ctx.SourceFile, info.expression)
					if expressionRange.Pos() < reportRange.Pos() || expressionRange.End() > reportRange.End() || expressionRange.Pos() > expressionRange.End() {
						return nil
					}
					fixes := []rule.RuleFix{
						rule.RuleFixRemoveRange(core.NewTextRange(reportRange.Pos(), expressionRange.Pos())),
						rule.RuleFixRemoveRange(core.NewTextRange(expressionRange.End(), reportRange.End())),
					}
					fixes = append(fixes, expressionFixes...)

					var previousQuasiRawText string
					if info.previousLiteral == nil {
						previousQuasiRawText = templateHeadRawText(ctx.SourceFile, head)
					} else {
						previousQuasiRawText = templateLiteralRawText(ctx.SourceFile, info.previousLiteral)
					}
					if nextCharacterIsOpeningCurlyBrace && endsWithUnescapedDollarSign(previousQuasiRawText) {
						fixes = append(fixes, rule.RuleFixReplaceRange(
							core.NewTextRange(info.previousQuasiEnd-3, info.previousQuasiEnd-2),
							"\\$",
						))
					}
					return fixes
				})
			}
		}

		return rule.RuleListeners{
			ast.KindTemplateExpression: func(node *ast.Node) {
				if ast.IsTaggedTemplateExpression(node.Parent) {
					return
				}

				expr := node.AsTemplateExpression()
				if expr == nil || expr.TemplateSpans == nil || len(expr.TemplateSpans.Nodes) == 0 {
					return
				}
				firstSpan := expr.TemplateSpans.Nodes[0].AsTemplateSpan()

				if isTrivialInterpolation(expr.TemplateSpans, expr.Head, firstSpan.Literal) {
					constraintType, _ := utils.GetConstraintInfo(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(firstSpan.Expression))

					if constraintType != nil && isUnderlyingTypeString(constraintType) {
						reportSingleInterpolation(node, expr.Head, firstSpan.Expression, firstSpan.Literal)
						return
					}
				}

				checkTemplateSpans(expr.TemplateSpans, expr.Head)
			},
			ast.KindTemplateLiteralType: func(node *ast.Node) {
				expr := node.AsTemplateLiteralTypeNode()
				if expr == nil || expr.TemplateSpans == nil || len(expr.TemplateSpans.Nodes) == 0 {
					return
				}
				firstSpan := expr.TemplateSpans.Nodes[0].AsTemplateLiteralTypeSpan()

				if isTrivialInterpolation(expr.TemplateSpans, expr.Head, firstSpan.Literal) {
					constraintType, isTypeParameter := utils.GetConstraintInfo(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(firstSpan.Type))

					if constraintType != nil && !isTypeParameter && isUnderlyingTypeString(constraintType) && !isEnumMemberType(constraintType) {
						reportSingleInterpolation(node, expr.Head, firstSpan.Type, firstSpan.Literal)
						return
					}
				}

				checkTemplateSpans(expr.TemplateSpans, expr.Head)
			},
		}
	},
})
