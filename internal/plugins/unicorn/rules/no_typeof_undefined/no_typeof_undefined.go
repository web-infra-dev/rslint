// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package no_typeof_undefined

import (
	_ "embed"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed no_typeof_undefined.schema.json
var schemaJSON []byte

const (
	messageIDError      = "no-typeof-undefined/error"
	messageIDSuggestion = "no-typeof-undefined/suggestion"
)

var errorMessage = rule.RuleMessage{
	Id:          messageIDError,
	Description: "Compare with `undefined` directly instead of using `typeof`.",
}

func suggestionMessage(operator ast.Kind) rule.RuleMessage {
	strict := "==="
	if operator == ast.KindExclamationEqualsToken || operator == ast.KindExclamationEqualsEqualsToken {
		strict = "!=="
	}
	return rule.RuleMessage{
		Id:          messageIDSuggestion,
		Description: "Switch to `… " + strict + " undefined`.",
		Data:        map[string]string{"operator": strict},
	}
}

var NoTypeofUndefinedRule = rule.Rule{
	Name:   "unicorn/no-typeof-undefined",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifierInContext(ctx, "typeof") ||
			!utils.SourceFileMayHaveIdentifierInContext(ctx, "undefined") {
			return nil
		}
		checkGlobals := checkGlobalVariables(rawOptions)
		ruleCtx := ctx
		var shadowCache *utils.ShadowCache

		return rule.RuleListeners{
			ast.KindTypeOfExpression: func(typeofNode *ast.Node) {
				node := typeofNode.Parent
				for node != nil && node.Kind == ast.KindParenthesizedExpression {
					node = node.Parent
				}
				if node == nil || node.Kind != ast.KindBinaryExpression {
					return
				}
				binary := node.AsBinaryExpression()
				if binary == nil || binary.OperatorToken == nil || !isSupportedComparison(binary.OperatorToken.Kind) {
					return
				}
				if ast.SkipParentheses(binary.Left) != typeofNode {
					return
				}

				undefinedString := ast.SkipParentheses(binary.Right)
				if undefinedString == nil || undefinedString.Kind != ast.KindStringLiteral ||
					undefinedString.AsStringLiteral().Text != "undefined" {
					return
				}

				valueNode := typeofNode.AsTypeOfExpression().Expression
				runtimeValue := ast.SkipOuterExpressions(valueNode, ast.OEKParentheses|ast.OEKAssertions)
				isGlobal := runtimeValue != nil && ast.IsIdentifier(runtimeValue) &&
					ruleCtx.Refs != nil && ruleCtx.Refs.IsGlobalReference(runtimeValue)
				if isGlobal && !checkGlobals {
					return
				}

				// TypeOfExpression always owns the `typeof` token followed by its operand.
				typeofStart := utils.TrimNodeTextRange(ruleCtx.SourceFile, typeofNode).Pos()
				typeofToken, ok := utils.TokenAtOrAfter(ruleCtx.SourceFile, typeofStart)
				if !ok {
					return
				}
				safetyChecked := false
				safeReplacement := false
				fixes := func() []rule.RuleFix {
					if !safetyChecked {
						if shadowCache == nil {
							shadowCache = utils.NewShadowCache(ruleCtx.SourceFile)
						}
						safeReplacement = ruleCtx.Globals.Access("undefined").IsDeclared() &&
							!shadowCache.IsShadowed(node, "undefined") &&
							!isGlobalDocumentAll(ruleCtx, runtimeValue)
						safetyChecked = true
					}
					if !safeReplacement {
						return nil
					}
					secondToken, ok := utils.TokenAtOrAfter(ruleCtx.SourceFile, typeofToken.End)
					if !ok {
						return nil
					}
					return buildFixes(ruleCtx.SourceFile, node, typeofNode, undefinedString, binary.OperatorToken, typeofToken, secondToken)
				}

				if isGlobal {
					ruleCtx.ReportRangeWithDeferredSuggestions(typeofToken.Range(), errorMessage, func() []rule.RuleSuggestion {
						fixesArr := fixes()
						if len(fixesArr) == 0 {
							return nil
						}
						return []rule.RuleSuggestion{{
							Message:  suggestionMessage(binary.OperatorToken.Kind),
							FixesArr: fixesArr,
						}}
					})
					return
				}

				ruleCtx.ReportRangeWithDeferredFixes(typeofToken.Range(), errorMessage, fixes)
			},
		}
	},
}

func isGlobalDocumentAll(ctx rule.RuleContext, node *ast.Node) bool {
	if node == nil || !utils.IsSpecificMemberAccess(node, "", "all") || ctx.Refs == nil {
		return false
	}

	document := ast.SkipOuterExpressions(
		utils.AccessExpressionObject(node),
		ast.OEKParentheses|ast.OEKAssertions,
	)
	if ast.IsIdentifier(document) {
		return document.Text() == "document" && ctx.Refs.IsGlobalReference(document)
	}
	if !utils.IsSpecificMemberAccess(document, "", "document") {
		return false
	}

	globalObject := ast.SkipOuterExpressions(
		utils.AccessExpressionObject(document),
		ast.OEKParentheses|ast.OEKAssertions,
	)
	if globalObject == nil || !ast.IsIdentifier(globalObject) {
		return false
	}
	switch globalObject.Text() {
	case "globalThis", "window", "self", "frames", "top", "parent":
		return ctx.Refs.IsGlobalReference(globalObject)
	default:
		return false
	}
}

func checkGlobalVariables(rawOptions []any) bool {
	if len(rawOptions) == 0 {
		return false
	}
	options, _ := rawOptions[0].(map[string]any)
	value, _ := options["checkGlobalVariables"].(bool)
	return value
}

func isSupportedComparison(operator ast.Kind) bool {
	switch operator {
	case ast.KindEqualsEqualsEqualsToken,
		ast.KindExclamationEqualsEqualsToken,
		ast.KindEqualsEqualsToken,
		ast.KindExclamationEqualsToken:
		return true
	default:
		return false
	}
}

func buildFixes(
	sourceFile *ast.SourceFile,
	binaryNode *ast.Node,
	typeofNode *ast.Node,
	undefinedString *ast.Node,
	operatorToken *ast.Node,
	typeofToken utils.SourceToken,
	secondToken utils.SourceToken,
) []rule.RuleFix {
	fixes := []rule.RuleFix{
		rule.RuleFixReplace(sourceFile, undefinedString, "undefined"),
		rule.RuleFixRemoveRange(typeofToken.Range()),
	}

	switch operatorToken.Kind {
	case ast.KindEqualsEqualsToken:
		fixes = append(fixes, rule.RuleFixReplace(sourceFile, operatorToken, "==="))
	case ast.KindExclamationEqualsToken:
		fixes = append(fixes, rule.RuleFixReplace(sourceFile, operatorToken, "!=="))
	}

	if whitespace := whitespaceAfterToken(sourceFile.Text(), typeofToken.End); whitespace.End() > whitespace.Pos() {
		fixes = append(fixes, rule.RuleFixRemoveRange(whitespace))
	}

	if needsReturnOrThrowParentheses(sourceFile, binaryNode, typeofNode, typeofToken, secondToken) {
		fixes = append(fixes, returnOrThrowParenthesesFixes(sourceFile, binaryNode.Parent)...)
	} else if operandNeedsExpressionStatementParentheses(sourceFile, binaryNode, typeofNode) {
		operand := typeofNode.AsTypeOfExpression().Expression
		r := utils.TrimNodeTextRange(sourceFile, operand)
		fixes = append(fixes,
			rule.RuleFixReplaceRange(core.NewTextRange(r.Pos(), r.Pos()), "("),
			rule.RuleFixReplaceRange(core.NewTextRange(r.End(), r.End()), ")"),
		)
	} else if unicornutil.NeedsSemicolonBefore(sourceFile, binaryNode, secondToken.Text) {
		start := utils.TrimNodeTextRange(sourceFile, binaryNode).Pos()
		fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(start, start), ";"))
	}

	return fixes
}

func operandNeedsExpressionStatementParentheses(sourceFile *ast.SourceFile, binaryNode, typeofNode *ast.Node) bool {
	if binaryNode == nil || typeofNode == nil || typeofNode.Kind != ast.KindTypeOfExpression ||
		!utils.IsStartOfExpressionStatement(sourceFile, binaryNode) {
		return false
	}
	operand := typeofNode.AsTypeOfExpression().Expression
	operand = ast.SkipOuterExpressions(operand, ast.OEKAssertions)
	switch operand.Kind {
	case ast.KindObjectLiteralExpression, ast.KindFunctionExpression, ast.KindClassExpression:
		return true
	default:
		return false
	}
}

func whitespaceAfterToken(source string, start int) core.TextRange {
	end := start
	for end < len(source) {
		r, size := utf8.DecodeRuneInString(source[end:])
		if (r == utf8.RuneError && size == 0) || !ecmascript.IsWhiteSpaceOrLineTerminator(r) {
			break
		}
		end += size
	}
	return core.NewTextRange(start, end)
}

func isParenthesized(node *ast.Node) bool {
	return node != nil && node.Parent != nil &&
		node.Parent.Kind == ast.KindParenthesizedExpression &&
		node.Parent.AsParenthesizedExpression().Expression == node
}

func needsReturnOrThrowParentheses(
	sourceFile *ast.SourceFile,
	binaryNode *ast.Node,
	typeofNode *ast.Node,
	typeofToken utils.SourceToken,
	secondToken utils.SourceToken,
) bool {
	if binaryNode == nil || binaryNode.Parent == nil ||
		isParenthesized(binaryNode) || isParenthesized(typeofNode) ||
		utils.IsSameLine(sourceFile, typeofToken.Start, secondToken.Start) {
		return false
	}

	parent := binaryNode.Parent
	switch parent.Kind {
	case ast.KindReturnStatement:
		return parent.AsReturnStatement().Expression == binaryNode
	case ast.KindThrowStatement:
		return parent.AsThrowStatement().Expression == binaryNode
	default:
		return false
	}
}

func returnOrThrowParenthesesFixes(sourceFile *ast.SourceFile, statement *ast.Node) []rule.RuleFix {
	stmtRange := utils.TrimNodeTextRange(sourceFile, statement)
	first, ok := utils.TokenAtOrAfter(sourceFile, stmtRange.Pos())
	if !ok {
		return nil
	}
	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(core.NewTextRange(first.End, first.End), " ("),
	}
	end := stmtRange.End()
	if last, ok := utils.PreviousTokenBefore(sourceFile, statement, end); ok && last.Kind == ast.KindSemicolonToken {
		end = last.Start
	}
	return append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(end, end), ")"))
}
