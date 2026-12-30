package no_non_null_asserted_nullish_coalescing

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// findVariableScope mirrors ESLint's ASTUtils.findVariable(scope, name): it
// walks up from the scope enclosing node and returns the nearest scope that
// declares identName along with its declarations.
func findVariableScope(mgr *scope.Manager, identName string, node *ast.Node) (*scope.Scope, []*scope.Variable) {
	for s := mgr.EvaluationScope(node); s != nil; s = s.Parent {
		if decls := s.Declarations(identName); len(decls) > 0 {
			return s, decls
		}
	}
	return nil, nil
}

// defHasAssignmentBefore mirrors both upstream's `isDefinitionWithAssignment`
// (`def.type === Variable && (definite || init != null) && def.node.range[1] < node.range[1]`)
// and eslint-scope's declaration-site `init: true` write references (variable
// initializers, for-in/for-of bindings, and default values in binding patterns
// or parameters) where `ref.identifier.range[1] < node.range[1]`.
func defHasAssignmentBefore(def *scope.Variable, nodeEnd int) bool {
	if def == nil || def.ID == nil {
		return false
	}

	if def.Kind == scope.DefVariable && def.DefNode != nil {
		var varDecl *ast.Node
		switch def.DefNode.Kind {
		case ast.KindVariableDeclaration:
			varDecl = def.DefNode
		case ast.KindBindingElement:
			varDecl = utils.EnclosingVariableDeclarationOfBindingElement(def.DefNode)
		}
		if varDecl != nil {
			vd := varDecl.AsVariableDeclaration()
			if vd != nil && (vd.ExclamationToken != nil || vd.Initializer != nil) && varDecl.End() < nodeEnd {
				return true
			}
		}
	}

	if def.ID.End() >= nodeEnd {
		return false
	}
	for current := def.ID.Parent; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindBindingElement:
			if current.AsBindingElement().Initializer != nil {
				return true
			}
		case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
			// Keep walking up to the enclosing BindingElement, VariableDeclaration, Parameter, or CatchClause.
		case ast.KindVariableDeclaration:
			vd := current.AsVariableDeclaration()
			return vd != nil && (vd.Initializer != nil || utils.IsVarDeclInForInOrOf(current))
		case ast.KindParameter:
			return current.AsParameterDeclaration().Initializer != nil
		default:
			return false
		}
	}
	return false
}

// hasAssignmentBeforeNode mirrors upstream's hasAssignmentBeforeNode(variable, node).
func hasAssignmentBeforeNode(mgr *scope.Manager, targetScope *scope.Scope, decls []*scope.Variable, identName string, node *ast.Node) bool {
	nodeEnd := node.End()
	for _, def := range decls {
		if defHasAssignmentBefore(def, nodeEnd) {
			return true
		}
	}
	for _, ref := range mgr.References {
		if ref.Identifier == nil || ref.Identifier.End() >= nodeEnd {
			continue
		}
		if len(ref.Declarations) == 0 || ref.Declarations[0].Scope != targetScope || ref.Declarations[0].Name != identName {
			continue
		}
		if utils.IsWriteReference(ref.Identifier) {
			return true
		}
	}
	return false
}

var NoNonNullAssertedNullishCoalescingRule = rule.CreateRule(rule.Rule{
	Name:   "no-non-null-asserted-nullish-coalescing",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		msg := rule.RuleMessage{
			Id:          "noNonNullAssertedNullishCoalescing",
			Description: "The nullish coalescing operator is designed to handle undefined and null - using a non-null assertion is not needed.",
		}
		suggestMsg := rule.RuleMessage{
			Id:          "suggestRemovingNonNull",
			Description: "Remove the non-null assertion.",
		}

		return rule.RuleListeners{
			ast.KindNonNullExpression: func(node *ast.Node) {
				// Walk up enclosing ParenthesizedExpressions (ESTree elides parens)
				// to check whether this non-null assertion is the left operand of `??`.
				current := node
				parent := node.Parent
				for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
					current = parent
					parent = parent.Parent
				}
				if parent == nil || parent.Kind != ast.KindBinaryExpression {
					return
				}
				binExpr := parent.AsBinaryExpression()
				if binExpr.OperatorToken.Kind != ast.KindQuestionQuestionToken {
					return
				}
				if binExpr.Left != current {
					return
				}

				// If the expression (unwrapping parens) is an Identifier, check scope for prior assignment.
				rawExpr := node.AsNonNullExpression().Expression
				expression := ast.SkipParentheses(rawExpr)
				if expression.Kind == ast.KindIdentifier {
					identName := expression.AsIdentifier().Text
					mgr := scopeanalysis.References(ctx, nil)
					if targetScope, decls := findVariableScope(mgr, identName, node); targetScope != nil {
						if !hasAssignmentBeforeNode(mgr, targetScope, decls, identName, node) {
							return // Variable declared but not yet assigned — skip
						}
					}
				}

				ctx.ReportNodeWithDeferredSuggestions(node, msg, func() []rule.RuleSuggestion {
					// Build suggestion to remove the ! token (scanning from the raw operand end
					// so `(x)!` removes `!` rather than `)`).
					s := scanner.GetScannerForSourceFile(ctx.SourceFile, rawExpr.End())
					return []rule.RuleSuggestion{
						{
							Message:  suggestMsg,
							FixesArr: []rule.RuleFix{rule.RuleFixRemoveRange(s.TokenRange())},
						},
					}
				})
			},
		}
	},
})
