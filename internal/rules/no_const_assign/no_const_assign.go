package no_const_assign

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// Message builder
func buildConstMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "const",
		Description: "'" + name + "' is constant.",
	}
}

func isConstantBindingSymbol(symbol *ast.Symbol, sourceFile *ast.SourceFile) bool {
	if symbol == nil || sourceFile == nil {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if ast.GetSourceFileOfNode(declaration) != sourceFile {
			continue
		}
		declList := utils.GetDeclListForSymbolDecl(declaration)
		if declList != nil && declList.Flags&ast.NodeFlagsConstant != 0 {
			return true
		}
	}
	return false
}

// NoConstAssignRule disallows reassigning constant variables.
var NoConstAssignRule = rule.Rule{
	Name:   "no-const-assign",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		// Every constant variable declaration uses either the `const` or `using`
		// keyword. Avoid registering listeners when neither can occur.
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "const", "using") {
			return nil
		}
		ruleCtx := ctx

		// Buffer reports only when a destructured or wrapped write target
		// actually produces a violation, so nested writes (e.g. defaults or
		// computed keys inside a destructuring pattern) still emit in exact
		// source order with zero overhead on clean files and bare targets.
		var pending []*ast.Node

		checkDirect := func(node *ast.Node) {
			symbol := ruleCtx.Refs.ResolveInFile(node)
			if !isConstantBindingSymbol(symbol, ruleCtx.SourceFile) {
				return
			}
			if len(pending) == 0 {
				ruleCtx.ReportNode(node, buildConstMessage(node.Text()))
				return
			}
			pending = append(pending, node)
		}

		checkDeferred := func(node *ast.Node) {
			symbol := ruleCtx.Refs.ResolveInFile(node)
			if !isConstantBindingSymbol(symbol, ruleCtx.SourceFile) {
				return
			}
			pending = append(pending, node)
		}

		checkTarget := func(target *ast.Node, allowDestructuring bool) {
			if target == nil {
				return
			}
			if target.Kind == ast.KindIdentifier {
				checkDirect(target)
				return
			}
			if target.Kind == ast.KindPropertyAccessExpression || target.Kind == ast.KindElementAccessExpression {
				return
			}
			utils.ForEachDirectWriteTarget(target, allowDestructuring, checkDeferred)
		}

		checkForInOf := func(node *ast.Node) {
			stmt := node.AsForInOrOfStatement()
			if stmt == nil || stmt.Initializer == nil || stmt.Initializer.Kind == ast.KindVariableDeclarationList {
				return
			}
			checkTarget(stmt.Initializer, true)
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				binary := node.AsBinaryExpression()
				if binary == nil || binary.OperatorToken == nil {
					return
				}
				op := binary.OperatorToken.Kind
				if !ast.IsAssignmentOperator(op) {
					return
				}
				checkTarget(binary.Left, op == ast.KindEqualsToken)
			},
			ast.KindPrefixUnaryExpression: func(node *ast.Node) {
				prefix := node.AsPrefixUnaryExpression()
				if prefix == nil || (prefix.Operator != ast.KindPlusPlusToken && prefix.Operator != ast.KindMinusMinusToken) {
					return
				}
				checkTarget(prefix.Operand, false)
			},
			ast.KindPostfixUnaryExpression: func(node *ast.Node) {
				postfix := node.AsPostfixUnaryExpression()
				if postfix == nil || (postfix.Operator != ast.KindPlusPlusToken && postfix.Operator != ast.KindMinusMinusToken) {
					return
				}
				checkTarget(postfix.Operand, false)
			},
			ast.KindForInStatement: checkForInOf,
			ast.KindForOfStatement: checkForInOf,
			ast.KindEndOfFile: func(*ast.Node) {
				if len(pending) == 0 {
					return
				}
				slices.SortStableFunc(pending, func(a, b *ast.Node) int {
					return cmp.Compare(a.Pos(), b.Pos())
				})
				for _, node := range pending {
					ruleCtx.ReportNode(node, buildConstMessage(node.Text()))
				}
				pending = nil
			},
		}
	},
}
