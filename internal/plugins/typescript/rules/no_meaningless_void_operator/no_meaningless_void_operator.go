package no_meaningless_void_operator

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_meaningless_void_operator.schema.json
var schemaJSON []byte

func buildMeaninglessVoidOperatorMessage(t string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "meaninglessVoidOperator",
		Description: fmt.Sprintf("void operator shouldn't be used on %v; it should convey that a return value is being ignored", t),
	}
}
func buildRemoveVoidMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "removeVoid",
		Description: "Remove 'void'",
	}
}

type NoMeaninglessVoidOperatorOptions struct {
	CheckNever bool
}

func parseOptions(options []any) NoMeaninglessVoidOperatorOptions {
	opts := NoMeaninglessVoidOperatorOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["checkNever"].(bool); ok {
		opts.CheckNever = value
	}
	return opts
}

var NoMeaninglessVoidOperatorRule = rule.CreateRule(rule.Rule{
	Name:             "no-meaningless-void-operator",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "void") {
			return nil
		}
		return buildListeners(ctx, options)
	},
})

// isSyntacticallyNonVoidLike reports whether arg (the operand of `void arg`)
// is syntactically guaranteed to evaluate to a type that is neither void-like
// (`void` / `undefined`) nor `never` (even under `checkNever: true`).
func isSyntacticallyNonVoidLike(arg *ast.Node) bool {
	node := utils.SkipParensSafe(arg)
	if node == nil || node.Parent == nil || ast.IsInJSFile(node) || !ast.IsInExpressionContext(node) {
		return false
	}
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindRegularExpressionLiteral,
		ast.KindTemplateExpression,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression,
		ast.KindObjectLiteralExpression,
		ast.KindArrayLiteralExpression,
		ast.KindTypeOfExpression,
		ast.KindDeleteExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		switch node.AsPrefixUnaryExpression().Operator {
		case ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindTildeToken,
			ast.KindExclamationToken,
			ast.KindPlusPlusToken,
			ast.KindMinusMinusToken:
			return true
		}
	case ast.KindPostfixUnaryExpression:
		switch node.AsPostfixUnaryExpression().Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return true
		}
	case ast.KindBinaryExpression:
		return utils.IsPureBooleanBinaryOperator(node.AsBinaryExpression().OperatorToken.Kind)
	case ast.KindCallExpression:
		if node.QuestionDotToken() != nil {
			return false
		}
		callee := utils.SkipParensSafe(node.Expression())
		if callee == nil || (callee.Kind != ast.KindArrowFunction && callee.Kind != ast.KindFunctionExpression) {
			return false
		}
		return ast.HasSyntacticModifier(callee, ast.ModifierFlagsAsync) &&
			callee.Type() == nil &&
			!ast.HasContextSensitiveParameters(callee)
	}
	return false
}

func buildListeners(ctx rule.RuleContext, options []any) rule.RuleListeners {
	opts := parseOptions(options)

	return rule.RuleListeners{
		ast.KindVoidExpression: func(node *ast.Node) {
			arg := node.AsVoidExpression().Expression
			if isSyntacticallyNonVoidLike(arg) {
				return
			}
			argType := ctx.TypeChecker.GetTypeAtLocation(arg)

			unionParts := utils.UnionTypeParts(argType)
			isVoidLike := utils.Every(unionParts, func(t *checker.Type) bool {
				return utils.IsTypeFlagSet(t, checker.TypeFlagsVoidLike)
			})
			if !isVoidLike && (!opts.CheckNever || !utils.Every(unionParts, func(t *checker.Type) bool {
				return utils.IsTypeFlagSet(t, checker.TypeFlagsVoidLike|checker.TypeFlagsNever)
			})) {
				return
			}

			reportRange := utils.TrimNodeTextRange(ctx.SourceFile, node)
			message := buildMeaninglessVoidOperatorMessage(ctx.TypeChecker.TypeToString(argType))
			buildFixes := func() []rule.RuleFix {
				return []rule.RuleFix{rule.RuleFixRemoveRange(reportRange.WithEnd(utils.TrimNodeTextRange(ctx.SourceFile, arg).Pos()))}
			}
			if isVoidLike {
				ctx.ReportRangeWithDeferredFixes(reportRange, message, buildFixes)
			} else {
				ctx.ReportRangeWithDeferredSuggestions(reportRange, message, func() []rule.RuleSuggestion {
					return []rule.RuleSuggestion{{
						Message:  buildRemoveVoidMessage(),
						FixesArr: buildFixes(),
					}}
				})
			}
		},
	}
}
