package no_unnecessary_boolean_literal_compare

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed no_unnecessary_boolean_literal_compare.schema.json
var schemaJSON []byte

func buildComparingNullableToFalseMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "comparingNullableToFalse",
		Description: "This expression unnecessarily compares a nullable boolean value to false instead of using the ?? operator to provide a default.",
	}
}
func buildComparingNullableToTrueDirectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "comparingNullableToTrueDirect",
		Description: "This expression unnecessarily compares a nullable boolean value to true instead of using it directly.",
	}
}
func buildComparingNullableToTrueNegatedMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "comparingNullableToTrueNegated",
		Description: "This expression unnecessarily compares a nullable boolean value to true instead of negating it.",
	}
}
func buildDirectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "direct",
		Description: "This expression unnecessarily compares a boolean value to a boolean instead of using it directly.",
	}
}
func buildNegatedMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "negated",
		Description: "This expression unnecessarily compares a boolean value to a boolean instead of negating it.",
	}
}
func buildNoStrictNullCheckMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noStrictNullCheck",
		Description: "This rule requires the `strictNullChecks` compiler option to be turned on to function correctly.",
	}
}

type NoUnnecessaryBooleanLiteralCompareOptions struct {
	AllowComparingNullableBooleansToFalse                  bool
	AllowComparingNullableBooleansToTrue                   bool
	AllowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing bool
}

func parseOptions(options []any) NoUnnecessaryBooleanLiteralCompareOptions {
	opts := NoUnnecessaryBooleanLiteralCompareOptions{
		AllowComparingNullableBooleansToFalse: true,
		AllowComparingNullableBooleansToTrue:  true,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["allowComparingNullableBooleansToFalse"].(bool); ok {
		opts.AllowComparingNullableBooleansToFalse = value
	}
	if value, ok := optsMap["allowComparingNullableBooleansToTrue"].(bool); ok {
		opts.AllowComparingNullableBooleansToTrue = value
	}
	if value, ok := optsMap["allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing"].(bool); ok {
		opts.AllowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing = value
	}
	return opts
}

type booleanComparison struct {
	expression                  *ast.Expression
	literalBooleanInComparison  bool
	negated                     bool
	expressionIsNullableBoolean bool
}

func isBooleanType(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsBooleanLike)
}

func needsOuterParens(mutatedNode *ast.Node, innerExpression *ast.Node, hasNullishDefault bool) bool {
	parent := mutatedNode.Parent
	if parent == nil || ast.IsParenthesizedExpression(parent) {
		return false
	}
	if typescriptutil.IsWeakPrecedenceParent(mutatedNode) {
		return true
	}
	switch parent.Kind {
	case ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression, ast.KindNonNullExpression:
		return parent.Expression() == mutatedNode
	}
	if !hasNullishDefault && utils.IsCommaOperator(innerExpression) {
		// Sequence expressions require parentheses in AssignmentExpression positions
		// (arguments, array elements, property values, variable initializers, etc.).
		switch parent.Kind {
		case ast.KindExpressionStatement, ast.KindIfStatement, ast.KindWhileStatement,
			ast.KindDoStatement, ast.KindForStatement, ast.KindSwitchStatement,
			ast.KindReturnStatement, ast.KindThrowStatement, ast.KindWithStatement:
			return false
		default:
			return true
		}
	}
	return false
}

// enclosingLeadingPosition reports whether node starts an enclosing
// ExpressionStatement or concise ArrowFunction body without crossing a
// ParenthesizedExpression.
func enclosingLeadingPosition(sourceFile *ast.SourceFile, node *ast.Node) (inExprStmt bool, inConciseArrowBody bool) {
	nodeStart := utils.TrimNodeTextRange(sourceFile, node).Pos()
	prev := node
	for current := node.Parent; current != nil; prev, current = current, current.Parent {
		if current.Kind == ast.KindParenthesizedExpression {
			return false, false
		}
		if current.Kind == ast.KindExpressionStatement {
			return nodeStart == utils.TrimNodeTextRange(sourceFile, current).Pos(), false
		}
		if current.Kind == ast.KindArrowFunction {
			body := current.AsArrowFunction().Body
			return false, body == prev && nodeStart == utils.TrimNodeTextRange(sourceFile, body).Pos()
		}
		if !ast.IsExpression(current) {
			return false, false
		}
	}
	return false, false
}

// needsLeadingTokenParens reports whether replacement would parse as a
// block/declaration (or SyntaxError) when placed at the start of an
// ExpressionStatement or concise ArrowFunction body.
func needsLeadingTokenParens(sourceFile *ast.SourceFile, mutatedNode *ast.Node, replacement string) bool {
	inExprStmt, inConciseArrowBody := enclosingLeadingPosition(sourceFile, mutatedNode)
	if !inExprStmt && !inConciseArrowBody {
		return false
	}

	s := scanner.NewScanner()
	s.SetText(replacement)
	first := s.Scan()
	if inConciseArrowBody {
		return first == ast.KindOpenBraceToken
	}

	switch first {
	case ast.KindOpenBraceToken, ast.KindFunctionKeyword, ast.KindClassKeyword, ast.KindAtToken:
		return true
	case ast.KindAsyncKeyword:
		return s.Scan() == ast.KindFunctionKeyword && !s.HasPrecedingLineBreak()
	case ast.KindLetKeyword:
		return s.Scan() == ast.KindOpenBracketToken
	}
	return false
}

// needsPrecedingSemicolonForReplacement reports whether placing replacement at
// the start of an ExpressionStatement could continue the previous unterminated
// statement across a line break (ASI hazard) and therefore requires a leading `;`.
func needsPrecedingSemicolonForReplacement(sourceFile *ast.SourceFile, node *ast.Node, replacement string) bool {
	s := scanner.NewScanner()
	s.SetText(replacement)
	isBinaryContinuation := false
	switch s.Scan() {
	case ast.KindOpenParenToken,
		ast.KindOpenBracketToken,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateHead:
	case ast.KindSlashToken,
		ast.KindSlashEqualsToken,
		ast.KindRegularExpressionLiteral,
		ast.KindPlusToken,
		ast.KindMinusToken,
		ast.KindLessThanToken:
		isBinaryContinuation = true
	default:
		return false
	}

	if !utils.IsStartOfExpressionStatement(sourceFile, node) {
		return false
	}
	if utils.NeedsPrecedingSemicolon(sourceFile, node) {
		return true
	}
	if !isBinaryContinuation {
		return false
	}

	// utils.NeedsPrecedingSemicolon exempts postfix ++/-- because they cannot
	// start a call, element access, or tagged template, but they are valid left
	// operands of binary /, +, -, and <.
	nodeStart := utils.TrimNodeTextRange(sourceFile, node).Pos()
	previous, ok := utils.TokenBeforePosition(sourceFile, nodeStart)
	return ok &&
		(previous.Kind == ast.KindPlusPlusToken || previous.Kind == ast.KindMinusMinusToken) &&
		ecmascript.ContainsLineTerminator(sourceFile.Text(), previous.End, nodeStart)
}

var NoUnnecessaryBooleanLiteralCompareRule = rule.CreateRule(rule.Rule{
	Name:             "no-unnecessary-boolean-literal-compare",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		compilerOptions := program.FromContext(&ctx).Options()
		isStrictNullChecks := utils.IsStrictCompilerOptionEnabled(
			compilerOptions,
			compilerOptions.StrictNullChecks,
		)

		if !isStrictNullChecks && !opts.AllowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing {
			ctx.ReportRange(core.NewTextRange(0, 0), buildNoStrictNullCheckMessage())
		}

		/**
		 * checks if the expressionType is a union that
		 *   1) contains at least one nullish type (null or undefined)
		 *   2) contains at least once boolean type (true or false or boolean)
		 *   3) does not contain any types besides nullish and boolean types
		 */
		isNullableBoolean := func(t *checker.Type) bool {
			if !utils.IsUnionType(t) {
				return false
			}

			hasNullable := false
			hasBoolean := false
			for _, t := range t.Types() {
				f := checker.Type_flags(t)
				if f&checker.TypeFlagsNullable != 0 {
					hasNullable = true
				} else if f&checker.TypeFlagsBooleanLike != 0 {
					hasBoolean = true
				} else {
					return false
				}
			}
			return hasNullable && hasBoolean
		}

		getBooleanComparison := func(node *ast.BinaryExpression) (booleanComparison, bool) {
			res := booleanComparison{}
			if node.OperatorToken.Kind == ast.KindExclamationEqualsToken || node.OperatorToken.Kind == ast.KindExclamationEqualsEqualsToken {
				res.negated = true
			} else if node.OperatorToken.Kind != ast.KindEqualsEqualsToken && node.OperatorToken.Kind != ast.KindEqualsEqualsEqualsToken {
				return res, false
			}

			deconstruct := func(against, expression *ast.Node) bool {
				if against.Kind == ast.KindTrueKeyword {
					res.literalBooleanInComparison = true
				} else if against.Kind != ast.KindFalseKeyword {
					return false
				}
				res.expression = expression
				return true
			}

			if !deconstruct(ast.SkipParentheses(node.Right), node.Left) && !deconstruct(ast.SkipParentheses(node.Left), node.Right) {
				return res, false
			}

			constraintType, isTypeParameter := utils.GetConstraintInfo(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(res.expression))

			if isTypeParameter && constraintType == nil {
				return res, false
			}

			if isBooleanType(constraintType) {
				return res, true
			}

			if isNullableBoolean(constraintType) {
				res.expressionIsNullableBoolean = true
				return res, true
			}

			return res, false
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				comparison, found := getBooleanComparison(node.AsBinaryExpression())
				if !found {
					return
				}

				if comparison.expressionIsNullableBoolean && ((comparison.literalBooleanInComparison && opts.AllowComparingNullableBooleansToTrue) || (!comparison.literalBooleanInComparison && opts.AllowComparingNullableBooleansToFalse)) {
					return
				}

				var msg rule.RuleMessage
				if comparison.expressionIsNullableBoolean {
					if comparison.literalBooleanInComparison {
						if comparison.negated {
							msg = buildComparingNullableToTrueNegatedMessage()
						} else {
							msg = buildComparingNullableToTrueDirectMessage()
						}
					} else {
						msg = buildComparingNullableToFalseMessage()
					}
				} else if comparison.negated {
					msg = buildNegatedMessage()
				} else {
					msg = buildDirectMessage()
				}

				parent := node.Parent
				for ast.IsParenthesizedExpression(parent) {
					parent = parent.Parent
				}
				isUnaryNegation := ast.IsPrefixUnaryExpression(parent) && parent.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken

				shouldNegate := comparison.negated != comparison.literalBooleanInComparison

				mutatedNode := node
				if isUnaryNegation {
					mutatedNode = parent
				}

				innerExpression := ast.SkipParentheses(comparison.expression)
				expressionRange := utils.TrimNodeTextRange(ctx.SourceFile, innerExpression)
				replacement := ctx.SourceFile.Text()[expressionRange.Pos():expressionRange.End()]
				mayNeedParens := !utils.IsStrongPrecedenceNode(innerExpression)

				needsNullishDefault := comparison.expressionIsNullableBoolean && !comparison.literalBooleanInComparison
				if needsNullishDefault {
					if mayNeedParens {
						replacement = "(" + replacement + ")"
					}
					replacement += " ?? true"
					mayNeedParens = true
				}

				if shouldNegate == isUnaryNegation {
					if mayNeedParens {
						replacement = "(" + replacement + ")"
					}
					replacement = "!" + replacement
					mayNeedParens = false
				}

				if mayNeedParens && needsOuterParens(mutatedNode, innerExpression, needsNullishDefault) {
					replacement = "(" + replacement + ")"
				} else if needsLeadingTokenParens(ctx.SourceFile, mutatedNode, replacement) {
					replacement = "(" + replacement + ")"
				}

				if needsPrecedingSemicolonForReplacement(ctx.SourceFile, mutatedNode, replacement) {
					replacement = ";" + replacement
				}

				replacement = utils.SafeReplacementText(ctx.SourceFile, mutatedNode, replacement)
				ctx.ReportNodeWithFixes(node, msg, rule.RuleFixReplace(ctx.SourceFile, mutatedNode, replacement))
			},
		}
	},
})
