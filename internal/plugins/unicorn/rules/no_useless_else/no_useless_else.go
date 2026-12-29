package no_useless_else

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
)

const messageID = "no-useless-else"

var unexpectedElse = rule.RuleMessage{
	Id:          messageID,
	Description: "Unexpected `else` after a statement that exits.",
}

type pendingElse struct {
	node       *ast.Node
	tokenRange core.TextRange
}

var NoUselessElseRule = rule.Rule{
	Name:   "unicorn/" + messageID,
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "else") {
			return nil
		}
		ruleCtx := ctx
		var roots map[*ast.Node]map[*ast.Node]bool
		var analysis *exitAnalysis
		var pending []pendingElse
		return rule.RuleListeners{
			ast.KindIfStatement: func(node *ast.Node) {
				statement := node.AsIfStatement()
				if !isCandidate(node) {
					return
				}
				root := cfg.RootOf(node)
				if root == nil {
					return
				}
				if analysis == nil {
					analysis = &exitAnalysis{ctx: &ruleCtx}
					roots = make(map[*ast.Node]map[*ast.Node]bool)
				}
				exits, analyzed := roots[root]
				if !analyzed {
					exits = analysis.analyze(root)
					roots[root] = exits
				}
				if !exits[node] {
					return
				}
				token, ok := utils.TokenAtOrAfter(ruleCtx.SourceFile, statement.ThenStatement.End())
				if !ok || token.Kind != ast.KindElseKeyword {
					return
				}
				pending = append(pending, pendingElse{node: node, tokenRange: token.Range()})
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(pending) == 0 {
					return
				}
				if len(pending) > 1 {
					slices.SortFunc(pending, func(a, b pendingElse) int {
						if d := cmp.Compare(a.node.End(), b.node.End()); d != 0 {
							return d
						}
						return cmp.Compare(b.node.Pos(), a.node.Pos())
					})
				}
				for _, item := range pending {
					node := item.node
					ruleCtx.ReportRangeWithDeferredFixes(item.tokenRange, unexpectedElse, func() []rule.RuleFix {
						return buildFix(&ruleCtx, node)
					})
				}
			},
		}
	},
}

func isCandidate(node *ast.Node) bool {
	stmt := node.AsIfStatement()
	return stmt.ThenStatement != nil && stmt.ElseStatement != nil &&
		node.Parent != nil && node.Parent.Kind != ast.KindModuleBlock && node.Parent.CanHaveStatements()
}
