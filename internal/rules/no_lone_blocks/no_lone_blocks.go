package no_lone_blocks

import (
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// https://eslint.org/docs/latest/rules/no-lone-blocks
var NoLoneBlocksRule = rule.Rule{
	Name:   "no-lone-blocks",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var redundantBlocks []*ast.Node

		report := func(node *ast.Node) {
			parent := node.Parent
			id := "redundantBlock"
			description := "Block is redundant."
			if parent != nil && (parent.Kind == ast.KindBlock || parent.Kind == ast.KindClassStaticBlockDeclaration) {
				id = "redundantNestedBlock"
				description = "Nested block is redundant."
			}
			ctx.ReportNode(node, rule.RuleMessage{
				Id:          id,
				Description: description,
			})
		}

		isRedundantBlock := func(node *ast.Node) bool {
			parent := node.Parent
			if parent == nil {
				return false
			}
			switch parent.Kind {
			case ast.KindBlock:
				if parentBlock := parent.AsBlock(); parentBlock != nil && parentBlock.Statements != nil && len(parentBlock.Statements.Nodes) == 1 {
					return true
				}
			case ast.KindSourceFile:
			case ast.KindCaseClause, ast.KindDefaultClause:
				clause := parent.CaseOrDefaultClauseData()
				if clause == nil || clause.Statements == nil {
					return false
				}
				statements := clause.Statements.Nodes
				if len(statements) == 1 && statements[0] == node {
					return false
				}
			default:
				return false
			}

			block := node.AsBlock()
			if block == nil || block.Statements == nil {
				return true
			}
			for _, stmt := range block.Statements.Nodes {
				switch stmt.Kind {
				case ast.KindVariableStatement:
					// let, const, using, and await using are block-scoped.
					if varStmt := stmt.AsVariableStatement(); varStmt != nil && varStmt.DeclarationList != nil &&
						varStmt.DeclarationList.Flags&ast.NodeFlagsBlockScoped != 0 {
						return false
					}
				case ast.KindFunctionDeclaration:
					if utils.IsInStrictModeWithSourceType(stmt, ctx.SourceFile, ctx.LanguageOptions.EffectiveSourceType()) {
						return false
					}
				case ast.KindClassDeclaration:
					return false
				}
			}
			return true
		}

		return rule.RuleListeners{
			ast.KindBlock: func(node *ast.Node) {
				if isRedundantBlock(node) {
					redundantBlocks = append(redundantBlocks, node)
				}
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(redundantBlocks) == 0 {
					return
				}
				if len(redundantBlocks) > 1 {
					// Preserve exact post-order (inner before outer) matching exit-listener order.
					sort.Slice(redundantBlocks, func(i, j int) bool {
						a, b := redundantBlocks[i], redundantBlocks[j]
						if a.End() != b.End() {
							return a.End() < b.End()
						}
						return a.Pos() > b.Pos()
					})
				}
				for _, node := range redundantBlocks {
					report(node)
				}
				redundantBlocks = nil
			},
		}
	},
}
