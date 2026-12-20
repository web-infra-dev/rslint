// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_optional_chaining_on_undeclared_variable

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

const (
	messageID = "no-optional-chaining-on-undeclared-variable"

	expressionWrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments

	runtimeVariableNonAliasMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsNamespace
)

// NoOptionalChainingOnUndeclaredVariableRule disallows optional chaining on
// undeclared runtime variables, where evaluating the base identifier throws a
// ReferenceError before optional chaining can short-circuit.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-optional-chaining-on-undeclared-variable.md
var NoOptionalChainingOnUndeclaredVariableRule = rule.Rule{
	Name:   "unicorn/no-optional-chaining-on-undeclared-variable",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		checkOptionalChain := func(node *ast.Node) {
			if !ast.IsOptionalChainRoot(node) {
				return
			}
			identifier := optionalChainBaseIdentifier(node.Expression())
			if identifier == nil || !isUndeclaredRuntimeVariable(&ctx, identifier) {
				return
			}
			ctx.ReportNode(identifier, rule.RuleMessage{
				Id:          messageID,
				Description: "Optional chaining on undeclared variable `" + identifier.Text() + "` throws a ReferenceError.",
			})
		}

		return rule.RuleListeners{
			ast.KindPropertyAccessExpression: checkOptionalChain,
			ast.KindElementAccessExpression:  checkOptionalChain,
			ast.KindCallExpression:           checkOptionalChain,
		}
	},
}

// optionalChainBaseIdentifier walks left through member accesses and
// transparent expression wrappers to find the root identifier of an optional
// operation. Returning nil on an earlier optional chain link lets that link
// report the identifier once without extra deduplication state.
func optionalChainBaseIdentifier(node *ast.Node) *ast.Node {
	for node != nil {
		node = ast.SkipOuterExpressions(node, expressionWrappers)
		if node == nil || ast.IsOptionalChain(node) {
			return nil
		}
		if !ast.IsAccessExpression(node) {
			break
		}
		node = node.Expression()
	}
	if node != nil && ast.IsIdentifier(node) && !ast.NodeIsMissing(node) {
		return node
	}
	return nil
}

func isUndeclaredRuntimeVariable(ctx *rule.RuleContext, identifier *ast.Node) bool {
	name := identifier.Text()
	if ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	if ctx.Refs == nil {
		return !utils.IsShadowed(identifier, name)
	}
	if ctx.Refs.HasImplicitWrapperBinding(name) {
		return false
	}
	sym := ctx.Refs.ResolveInFileWithMeaning(identifier, scope.ReferenceValue.DeclarationMeaning())
	if sym == nil {
		return true
	}
	if isRuntimeDeclaredSymbol(sym, identifier, ctx.SourceFile) {
		return false
	}
	// A type-only import alias does not declare a runtime binding; check
	// whether a non-alias runtime binding exists in this or an outer scope.
	outer := ctx.Refs.ResolveInFileWithMeaning(identifier, runtimeVariableNonAliasMeaning)
	return outer == nil || !isRuntimeDeclaredSymbol(outer, identifier, ctx.SourceFile)
}

func isRuntimeDeclaredSymbol(sym *ast.Symbol, identifier *ast.Node, sf *ast.SourceFile) bool {
	if utils.IsRuntimeValueSymbolDeclaredInFile(sym, sf) {
		return true
	}
	return sym.Flags()&ast.SymbolFlagsTransient != 0 &&
		sym.Name() == "arguments" &&
		isInNonArrowFunctionScope(identifier)
}

func isInNonArrowFunctionScope(node *ast.Node) bool {
	for current := node.Parent; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindMethodDeclaration,
			ast.KindConstructor,
			ast.KindGetAccessor,
			ast.KindSetAccessor:
			if pos, end, ok := utils.BodyLikeRange(current); ok && node.Pos() >= pos && node.End() <= end {
				return true
			}
		}
	}
	return false
}
