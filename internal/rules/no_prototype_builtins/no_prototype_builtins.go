package no_prototype_builtins

import (
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// isGlobalOff reports whether ctx.Globals explicitly un-declares name via an
// `off` setting (e.g. `/* global Object: off */`). A name absent from
// ctx.Globals is not considered off.
func isGlobalOff(ctx rule.RuleContext, name string) bool {
	return ctx.Globals.Override(name) == utils.GlobalAccessOff
}

// isAfterOptional walks the member/call chain leftward from node, returning
// true if any link owns a `?.` token. Parentheses are unwrapped on each step
// so a chain hidden inside `(...)` (tsgo's stand-in for ESTree's
// ChainExpression, e.g. `(foo?.hasOwnProperty)('bar')`) is also caught —
// ESLint handles that case via a separate ChainExpression check, but on the
// tsgo AST the same short-circuiting concern folds into one walk.
func isAfterOptional(node *ast.Node) bool {
	for node != nil {
		node = ast.SkipParentheses(node)
		if node == nil {
			return false
		}
		if ast.IsOptionalChainRoot(node) {
			return true
		}
		switch node.Kind {
		case ast.KindCallExpression:
			node = node.AsCallExpression().Expression
		case ast.KindPropertyAccessExpression:
			node = node.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			node = node.AsElementAccessExpression().Expression
		default:
			return false
		}
	}
	return false
}

// isCommaBinaryExpression reports whether node is a BinaryExpression with the
// comma operator — tsgo's encoding of ESTree's SequenceExpression, which is the
// only operand that ESLint's precedence check wraps in `(...)`.
func isCommaBinaryExpression(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := node.AsBinaryExpression()
	return bin != nil && bin.OperatorToken != nil && bin.OperatorToken.Kind == ast.KindCommaToken
}

// https://eslint.org/docs/latest/rules/no-prototype-builtins
var NoPrototypeBuiltinsRule = rule.Rule{
	Name:   "no-prototype-builtins",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		// AccessExpressionStaticName resolves only identifiers, string literals,
		// and no-substitution template literals for these three names;
		// SourceFileMayHaveAnyIdentifier soundly covers verbatim and escaped forms.
		if !utils.SourceFileMayHaveAnyIdentifier(
			ctx.SourceFile,
			"hasOwnProperty",
			"isPrototypeOf",
			"propertyIsEnumerable",
		) {
			return nil
		}

		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				callExpr := node.AsCallExpression()
				if callExpr == nil || callExpr.Expression == nil {
					return
				}

				callee := ast.SkipParentheses(callExpr.Expression)
				if callee == nil {
					return
				}

				var reportNode *ast.Node
				switch callee.Kind {
				case ast.KindPropertyAccessExpression:
					reportNode = callee.AsPropertyAccessExpression().Name()
				case ast.KindElementAccessExpression:
					reportNode = callee.AsElementAccessExpression().ArgumentExpression
				default:
					return
				}
				if reportNode == nil {
					return
				}

				propName, ok := utils.AccessExpressionStaticName(callee)
				if !ok {
					return
				}
				switch propName {
				case "hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable":
				default:
					return
				}

				msg := rule.RuleMessage{
					Id:          "prototypeBuildIn",
					Description: fmt.Sprintf("Do not access Object.prototype method '%s' from target object.", propName),
				}

				// No suggestion when the chain may short-circuit, when the
				// global `Object` is shadowed and can't be referenced as-is,
				// or when a config `/* global Object: off */` /
				// `languageOptions.globals` entry un-declares it — ESLint's
				// `getVariableByName` would find no such variable and skip
				// its suggestion the same way.
				if isAfterOptional(node) || utils.IsShadowed(node, "Object") || isGlobalOff(ruleCtx, "Object") {
					ruleCtx.ReportNode(reportNode, msg)
					return
				}

				obj := utils.AccessExpressionObject(callee)
				if obj == nil {
					ruleCtx.ReportNode(reportNode, msg)
					return
				}

				unwrappedObj := ast.SkipParentheses(obj)
				// `super` is not a standalone expression and cannot be passed
				// as an argument to `.call(...)`.
				if unwrappedObj == nil || unwrappedObj.Kind == ast.KindSuperKeyword {
					ruleCtx.ReportNode(reportNode, msg)
					return
				}

				objText := utils.TrimmedNodeText(ruleCtx.SourceFile, unwrappedObj)
				if isCommaBinaryExpression(unwrappedObj) {
					objText = "(" + objText + ")"
				}

				text := ruleCtx.SourceFile.Text()
				openParenPos := scanner.SkipTrivia(text, callExpr.Expression.End())
				if openParenPos >= len(text) || text[openParenPos] != '(' {
					ruleCtx.ReportNode(reportNode, msg)
					return
				}

				delim := ", "
				if callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) == 0 {
					delim = ""
				}

				suggestion := rule.RuleSuggestion{
					Message: rule.RuleMessage{
						Id:          "callObjectPrototype",
						Description: fmt.Sprintf("Call Object.prototype.%s explicitly.", propName),
					},
					FixesArr: []rule.RuleFix{
						rule.RuleFixReplace(ruleCtx.SourceFile, callee, "Object.prototype."+propName+".call"),
						rule.RuleFixReplaceRange(
							core.NewTextRange(openParenPos+1, openParenPos+1),
							objText+delim,
						),
					},
				}

				ruleCtx.ReportNodeWithSuggestions(reportNode, msg, suggestion)
			},
		}
	},
}
