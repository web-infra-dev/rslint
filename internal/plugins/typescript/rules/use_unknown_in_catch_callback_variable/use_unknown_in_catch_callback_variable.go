package use_unknown_in_catch_callback_variable

import (
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

func buildUseUnknownMessageBase(method string) string {
	return fmt.Sprintf("Prefer the safe `: unknown` for a %v callback variable.", method)
}

func buildAddUnknownRestTypeAnnotationSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "addUnknownRestTypeAnnotationSuggestion",
		Description: "Add an explicit `: [unknown]` type annotation to the rejection callback rest variable.",
	}
}
func buildAddUnknownTypeAnnotationSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "addUnknownTypeAnnotationSuggestion",
		Description: "Add an explicit `: unknown` type annotation to the rejection callback variable.",
	}
}
func buildUseUnknownMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useUnknown",
		Description: buildUseUnknownMessageBase(method),
	}
}
func buildUseUnknownArrayDestructuringPatternMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useUnknownArrayDestructuringPattern",
		Description: buildUseUnknownMessageBase(method) + " The thrown error may not be iterable.",
	}
}
func buildUseUnknownObjectDestructuringPatternMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useUnknownObjectDestructuringPattern",
		Description: buildUseUnknownMessageBase(method) + " The thrown error may be nullable, or may not have the expected shape.",
	}
}
func buildWrongRestTypeAnnotationSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "wrongRestTypeAnnotationSuggestion",
		Description: "Change existing type annotation to `: [unknown]`.",
	}
}
func buildWrongTypeAnnotationSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "wrongTypeAnnotationSuggestion",
		Description: "Change existing type annotation to `: unknown`.",
	}
}

func isCandidateHandlerFunction(fn *ast.Node) bool {
	params := fn.Parameters()
	for len(params) > 0 && ast.IsThisParameter(params[0]) {
		params = params[1:]
	}
	if len(params) == 0 {
		return false
	}
	firstParam := params[0].AsParameterDeclaration()
	if firstParam != nil && firstParam.DotDotDotToken == nil && firstParam.Type != nil && firstParam.Type.Kind == ast.KindUnknownKeyword {
		return false
	}
	return true
}

func hasCandidateHandler(node *ast.Node) bool {
	for node != nil {
		node = ast.SkipParentheses(node)
		switch node.Kind {
		case ast.KindArrowFunction, ast.KindFunctionExpression:
			return isCandidateHandlerFunction(node)
		case ast.KindBinaryExpression:
			n := node.AsBinaryExpression()
			if ast.IsLogicalExpression(node) {
				if hasCandidateHandler(n.Left) {
					return true
				}
				node = n.Right
				continue
			}
			if n.OperatorToken.Kind == ast.KindCommaToken {
				node = n.Right
				continue
			}
			return false
		case ast.KindConditionalExpression:
			n := node.AsConditionalExpression()
			if hasCandidateHandler(n.WhenTrue) {
				return true
			}
			node = n.WhenFalse
			continue
		default:
			return false
		}
	}
	return false
}

func isFlaggableHandlerType(typeChecker *checker.Checker, t *checker.Type) bool {
	for _, part := range utils.UnionTypeParts(t) {
		for _, callSignature := range utils.GetCallSignatures(typeChecker, part) {
			params := checker.Signature_parameters(callSignature)
			if len(params) == 0 {
				continue
			}

			firstParam := params[0]

			firstParamType := checker.Checker_getTypeOfSymbol(typeChecker, firstParam)
			decl := firstParam.ValueDeclaration()

			if decl != nil && ast.IsParameterDeclaration(decl) && decl.AsParameterDeclaration().DotDotDotToken != nil {
				// a rest arg that's not an array or tuple should definitely be flagged.
				if !checker.Checker_isArrayOrTupleType(typeChecker, firstParamType) {
					return true
				}
				typeArgs := checker.Checker_getTypeArguments(typeChecker, firstParamType)
				if len(typeArgs) == 0 {
					return true
				}
				firstParamType = typeArgs[0]
			}

			if !utils.IsTypeFlagSet(firstParamType, checker.TypeFlagsUnknown) {
				return true
			}
		}
	}
	return false
}

func reportFlaggedHandler(ctx rule.RuleContext, flagged *ast.Node, method string) {
	params := flagged.Parameters()
	for len(params) > 0 && ast.IsThisParameter(params[0]) {
		params = params[1:]
	}
	if len(params) == 0 {
		return
	}
	catchParamNode := params[0]
	catchParam := catchParamNode.AsParameterDeclaration()
	catchVariable := catchParam.Name()
	catchTypeAnnotation := catchParam.Type

	if catchParam.DotDotDotToken != nil {
		ctx.ReportNodeWithDeferredSuggestions(catchParamNode, buildUseUnknownMessage(method), func() []rule.RuleSuggestion {
			if catchTypeAnnotation == nil {
				return []rule.RuleSuggestion{
					{
						Message:  buildAddUnknownRestTypeAnnotationSuggestionMessage(),
						FixesArr: []rule.RuleFix{rule.RuleFixInsertAfter(catchVariable, ": [unknown]")},
					},
				}
			}
			return []rule.RuleSuggestion{
				{
					Message: buildWrongRestTypeAnnotationSuggestionMessage(),
					FixesArr: []rule.RuleFix{
						rule.RuleFixReplace(ctx.SourceFile, catchTypeAnnotation, "[unknown]"),
					},
				},
			}
		})
		return
	}

	switch catchVariable.Kind {
	case ast.KindIdentifier:
		ctx.ReportNodeWithDeferredSuggestions(catchParamNode, buildUseUnknownMessage(method), func() []rule.RuleSuggestion {
			if catchTypeAnnotation == nil {
				var fixes []rule.RuleFix
				if utils.IsParenlessArrowFunction(flagged) {
					fixes = []rule.RuleFix{
						rule.RuleFixInsertBefore(ctx.SourceFile, catchVariable, "("),
						rule.RuleFixInsertAfter(catchVariable, ": unknown)"),
					}
				} else {
					insertAfter := catchVariable
					if catchParam.QuestionToken != nil {
						insertAfter = catchParam.QuestionToken
					}
					fixes = []rule.RuleFix{
						rule.RuleFixInsertAfter(insertAfter, ": unknown"),
					}
				}
				return []rule.RuleSuggestion{
					{
						Message:  buildAddUnknownTypeAnnotationSuggestionMessage(),
						FixesArr: fixes,
					},
				}
			}
			return []rule.RuleSuggestion{
				{
					Message:  buildWrongTypeAnnotationSuggestionMessage(),
					FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, catchTypeAnnotation, "unknown")},
				},
			}
		})
	case ast.KindArrayBindingPattern:
		ctx.ReportNode(catchParamNode, buildUseUnknownArrayDestructuringPatternMessage(method))
	case ast.KindObjectBindingPattern:
		ctx.ReportNode(catchParamNode, buildUseUnknownObjectDestructuringPatternMessage(method))
	}
}

func visitFlaggedNodes(ctx rule.RuleContext, node *ast.Node, method string) {
	for node != nil {
		node = ast.SkipParentheses(node)
		switch node.Kind {
		case ast.KindBinaryExpression:
			n := node.AsBinaryExpression()
			if ast.IsLogicalExpression(node) {
				visitFlaggedNodes(ctx, n.Left, method)
				node = n.Right
				continue
			}
			if n.OperatorToken.Kind == ast.KindCommaToken {
				node = n.Right
				continue
			}
			return
		case ast.KindConditionalExpression:
			n := node.AsConditionalExpression()
			visitFlaggedNodes(ctx, n.WhenTrue, method)
			node = n.WhenFalse
			continue
		case ast.KindArrowFunction, ast.KindFunctionExpression:
			if isCandidateHandlerFunction(node) && isFlaggableHandlerType(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(node)) {
				reportFlaggedHandler(ctx, node, method)
			}
			return
		default:
			return
		}
	}
}

var UseUnknownInCatchCallbackVariableRule = rule.CreateRule(rule.Rule{
	Name:             "use-unknown-in-catch-callback-variable",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var evaluator *staticeval.StaticStringEvaluator
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				expr := node.AsCallExpression()
				if expr.Arguments == nil || len(expr.Arguments.Nodes) == 0 {
					return
				}
				args := expr.Arguments.Nodes
				// Argument to check, and all arguments before it, must be "ordinary" arguments (i.e. no spread arguments)
				// promise.catch(f), promise.catch(() => {}), promise.catch(<expression>, <<other-args>>)
				if ast.IsSpreadElement(args[0]) {
					return
				}

				callee := ast.SkipParentheses(expr.Expression)
				if !ast.IsAccessExpression(callee) {
					return
				}

				// Match the statically evaluated key, not just its TypeScript type.
				// A stable let binding can have type string but value "catch";
				// an ambient literal-typed binding has no known runtime value.
				propertyName, found := utils.AccessExpressionStaticName(callee)
				if !found {
					if !hasCandidateHandler(args[0]) &&
						(len(args) < 2 || ast.IsSpreadElement(args[1]) || !hasCandidateHandler(args[1])) {
						return
					}
					if evaluator == nil {
						// Reuse the shared per-file call-escape evaluator whenever
						// no Annex B block-function copies apply (all modules,
						// strict scripts, and sloppy scripts without block functions).
						// Only sloppy script/commonjs files with block functions need
						// a rule-local evaluator without Annex B rejection so a later
						// `var` initializer unconditionally assigning `'catch'` / `'then'`
						// still folds.
						if scopeanalysis.BlockFunctions(ctx).IsEmpty() {
							evaluator = rulectx.ForWithCallEscapes(ctx)
						} else {
							var refs staticeval.StaticReferenceResolver
							if ctx.Refs != nil {
								refs = ctx.Refs
							}
							evaluator = staticeval.NewStaticStringEvaluatorWithCallEscapes(ctx.TypeChecker, ctx.SourceFile, refs)
							evaluator.GlobalAccess = ctx.Globals.Access
						}
					}
					propertyName, found = evaluator.EvalAccessExpressionName(callee)
					if !found {
						return
					}
				}

				var method string
				var argIndexToCheck int

				switch propertyName {
				case "catch":
					method = "`catch`"
					argIndexToCheck = 0
				case "then":
					if len(args) < 2 || ast.IsSpreadElement(args[1]) {
						return
					}
					method = "`then` rejection"
					argIndexToCheck = 1
				default:
					return
				}

				targetArg := args[argIndexToCheck]
				if !hasCandidateHandler(targetArg) {
					return
				}

				if !utils.IsThenableType(ctx.TypeChecker, callee, ctx.TypeChecker.GetTypeAtLocation(callee.Expression())) {
					return
				}

				visitFlaggedNodes(ctx, targetArg, method)
			},
		}
	},
})
