package no_untyped_mock_factory

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// Config leaves API provenance and factory/options discrimination to the
// framework adapter. The annotation contract and edits are framework-neutral.
type Config struct {
	Name       string
	MayRun     func(rule.RuleContext) bool
	Candidates func(rule.RuleContext) func(*ast.Node) bool
	Unwrap     func(*ast.Node) *ast.Node
	// CanFixCallee proves that the call reaches a framework binding whose
	// declared generic contract this rule may edit. It runs only when fixes are
	// requested; nil means diagnostics without fixes.
	CanFixCallee func(rule.RuleContext, *ast.Node) bool
}

func NewRule(config Config) rule.Rule {
	if config.Unwrap == nil {
		config.Unwrap = ast.SkipParentheses
	}
	return rule.Rule{
		Name:   config.Name,
		Schema: rule.EmptyArraySchema,
		Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
			if config.MayRun != nil && !config.MayRun(ctx) {
				return nil
			}
			ruleCtx := ctx
			candidate := config.Candidates(ruleCtx)
			return rule.RuleListeners{
				ast.KindCallExpression: func(node *ast.Node) {
					call := node.AsCallExpression()
					if call.Arguments == nil || len(call.Arguments.Nodes) != 2 ||
						(call.TypeArguments != nil && len(call.TypeArguments.Nodes) > 0) {
						return
					}
					factory := config.Unwrap(call.Arguments.Nodes[1])
					if factory != nil && (factory.Kind == ast.KindArrowFunction || factory.Kind == ast.KindFunctionExpression) && factory.Type() != nil {
						return
					}
					if !candidate(node) {
						return
					}
					path := config.Unwrap(call.Arguments.Nodes[0])
					moduleName := "./module-name"
					if path != nil && path.Kind == ast.KindStringLiteral {
						moduleName = utils.TrimmedNodeText(ruleCtx.SourceFile, path)
					}
					message := rule.RuleMessage{
						Id:          "addTypeParameterToModuleMock",
						Description: "Add a type parameter to the mock factory such as `typeof import(" + moduleName + ")`",
						Data:        map[string]string{"moduleName": moduleName},
					}
					ruleCtx.ReportNodeWithDeferredFixes(node, message, func() []rule.RuleFix {
						if path == nil || path.Kind != ast.KindStringLiteral ||
							!canInsertTypeArgument(ruleCtx, node, call, config.CanFixCallee) {
							return nil
						}
						// An optional call places its type arguments AFTER `?.`.
						// Keep the actual callee, including parentheses and trivia.
						anchor := call.Expression
						if call.QuestionDotToken != nil {
							anchor = call.QuestionDotToken
						}
						return []rule.RuleFix{rule.RuleFixInsertAfter(anchor, "<typeof import("+moduleName+")>")}
					})
				},
			}
		},
	}
}

func canInsertTypeArgument(
	ctx rule.RuleContext,
	node *ast.Node,
	call *ast.CallExpression,
	canFixCallee func(rule.RuleContext, *ast.Node) bool,
) bool {
	if canFixCallee == nil || !canFixCallee(ctx, node) {
		return false
	}
	if ctx.TypeChecker != nil {
		calleeType := ctx.TypeChecker.GetTypeAtLocation(call.Expression)
		if !utils.IsIntrinsicErrorType(calleeType) {
			if utils.IsTypeFlagSet(calleeType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
				return false
			}
			for _, signature := range utils.GetCallSignatures(ctx.TypeChecker, calleeType) {
				typeParameters := signature.TypeParameters()
				if len(typeParameters) >= 1 && ctx.TypeChecker.GetMinTypeArgumentCount(typeParameters) <= 1 {
					return true
				}
			}
			return false
		}
	}
	return !hasTypeAssertion(call.Expression)
}

func hasTypeAssertion(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipParentheses(node)
	switch node.Kind {
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		return true
	case ast.KindSatisfiesExpression, ast.KindNonNullExpression:
		return hasTypeAssertion(node.Expression())
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return hasTypeAssertion(node.Expression())
	default:
		return false
	}
}
