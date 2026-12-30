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

		listeners := make(rule.RuleListeners, 6)
		utils.AddDirectWriteTargetListeners(listeners, func(node *ast.Node, isBareTarget bool) {
			symbol := ruleCtx.Refs.ResolveInFile(node)
			if !isConstantBindingSymbol(symbol, ruleCtx.SourceFile) {
				return
			}
			if isBareTarget && len(pending) == 0 {
				ruleCtx.ReportNode(node, buildConstMessage(node.Text()))
				return
			}
			pending = append(pending, node)
		})
		listeners[ast.KindEndOfFile] = func(*ast.Node) {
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
		}
		return listeners
	},
}
