package no_duplicate_if_branches

import (
	"strconv"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const ruleName = "no-duplicate-if-branches"

func isElseIfStatement(node *ast.Node) bool {
	return node.Parent != nil &&
		node.Parent.Kind == ast.KindIfStatement &&
		node.Parent.AsIfStatement().ElseStatement == node
}

func isIgnoredBranchStatement(stmt *ast.Node) bool {
	return stmt.Kind == ast.KindEmptyStatement || utils.IsJSDocCommentSyntax(stmt)
}

func rawBranchStatements(body *ast.Node, single *[1]*ast.Node) []*ast.Node {
	if body == nil {
		return nil
	}
	if body.Kind == ast.KindBlock {
		block := body.AsBlock()
		if block.Statements == nil {
			return nil
		}
		return block.Statements.Nodes
	}
	single[0] = body
	return single[:]
}

func countActiveBranchStatements(nodes []*ast.Node) int {
	count := 0
	for _, stmt := range nodes {
		if !isIgnoredBranchStatement(stmt) {
			count++
		}
	}
	return count
}

func areSameBranchBodies(sourceFile *ast.SourceFile, leftNodes []*ast.Node, leftCount int, rightNodes []*ast.Node, rightCount int) bool {
	if leftCount == 0 || leftCount != rightCount {
		return false
	}
	if leftCount == len(leftNodes) && rightCount == len(rightNodes) {
		for i := range leftNodes {
			if !utils.HasSameStatementTokens(sourceFile, leftNodes[i], rightNodes[i]) {
				return false
			}
		}
		return true
	}

	leftIndex, rightIndex := 0, 0
	for range leftCount {
		for isIgnoredBranchStatement(leftNodes[leftIndex]) {
			leftIndex++
		}
		for isIgnoredBranchStatement(rightNodes[rightIndex]) {
			rightIndex++
		}
		if !utils.HasSameStatementTokens(sourceFile, leftNodes[leftIndex], rightNodes[rightIndex]) {
			return false
		}
		leftIndex++
		rightIndex++
	}
	return true
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-duplicate-if-branches.js
var NoDuplicateIfBranchesRule = rule.Rule{
	Name:   "unicorn/" + ruleName,
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		return rule.RuleListeners{
			ast.KindIfStatement: func(node *ast.Node) {
				if isElseIfStatement(node) {
					return
				}
				ifStmt := node.AsIfStatement()
				if ifStmt == nil || ifStmt.ElseStatement == nil {
					return
				}

				var prevSingle, nextSingle [1]*ast.Node
				previousBody := ifStmt.ThenStatement
				prevNodes := rawBranchStatements(previousBody, &prevSingle)
				prevCount := countActiveBranchStatements(prevNodes)

				current := ifStmt.ElseStatement
				for current != nil {
					var nextBody, nextElse *ast.Node
					if current.Kind == ast.KindIfStatement {
						elseIf := current.AsIfStatement()
						nextBody = elseIf.ThenStatement
						nextElse = elseIf.ElseStatement
					} else {
						nextBody = current
					}

					nextNodes := rawBranchStatements(nextBody, &nextSingle)
					nextCount := countActiveBranchStatements(nextNodes)

					if areSameBranchBodies(ctx.SourceFile, prevNodes, prevCount, nextNodes, nextCount) {
						line := strconv.Itoa(scanner.ComputeLineOfPosition(
							ctx.SourceFile.ECMALineMap(),
							utils.TrimNodeTextRange(ctx.SourceFile, previousBody).Pos(),
						) + 1)
						ctx.ReportNode(nextBody, rule.RuleMessage{
							Id:          ruleName,
							Description: "This branch has the same body as the branch on line " + line + ".",
							Data:        map[string]string{"line": line},
						})
					}

					previousBody = nextBody
					prevSingle = nextSingle
					if len(nextNodes) == 1 && &nextNodes[0] == &nextSingle[0] {
						prevNodes = prevSingle[:]
					} else {
						prevNodes = nextNodes
					}
					prevCount = nextCount
					current = nextElse
				}
			},
		}
	},
}
