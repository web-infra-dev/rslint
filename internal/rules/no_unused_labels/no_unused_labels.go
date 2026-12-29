package no_unused_labels

import (
	"fmt"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildUnusedMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unused",
		Description: fmt.Sprintf("'%s:' is defined but never used.", name),
		Data:        map[string]string{"name": name},
	}
}

func isFunctionBodyBlock(node *ast.Node) bool {
	return node != nil &&
		node.Kind == ast.KindBlock &&
		node.Parent != nil &&
		ast.IsFunctionLike(node.Parent)
}

// A removable label before a string-like expression can create a directive
// prologue entry after this or another fix pass, so ESLint intentionally skips
// the fix in program and function-body containers.
func isPotentialDirectiveLabel(node *ast.Node) bool {
	ls := node.AsLabeledStatement()
	if ls == nil || ls.Statement == nil || ls.Statement.Kind != ast.KindExpressionStatement {
		return false
	}

	ancestor := ast.FindAncestor(node.Parent, func(n *ast.Node) bool {
		return n.Kind != ast.KindLabeledStatement
	})
	if ancestor == nil || (ancestor.Kind != ast.KindSourceFile && !isFunctionBodyBlock(ancestor)) {
		return false
	}

	expr := ast.SkipParentheses(ls.Statement.AsExpressionStatement().Expression)
	return ast.IsStringLiteralLike(expr)
}

func labelSeparatorRange(ctx rule.RuleContext, labelEnd int, bodyStart int) (core.TextRange, bool) {
	s := scanner.GetScannerForSourceFile(ctx.SourceFile, labelEnd)
	for s.Token() != ast.KindEndOfFile && s.TokenStart() < bodyStart {
		if s.Token() == ast.KindColonToken {
			return core.NewTextRange(s.TokenStart(), s.TokenEnd()), true
		}
		s.Scan()
	}
	return core.TextRange{}, false
}

func hasCommentBetweenLabelAndBody(ctx rule.RuleContext, node *ast.Node) bool {
	ls := node.AsLabeledStatement()
	labelToken := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, ls.Label.Pos())
	bodyStart := scanner.SkipTrivia(ctx.SourceFile.Text(), ls.Statement.Pos())
	colon, ok := labelSeparatorRange(ctx, labelToken.End(), bodyStart)
	if !ok {
		return utils.HasCommentInSpan(ctx.Comments.All(), labelToken.End(), bodyStart)
	}
	comments := ctx.Comments.All()
	return utils.HasCommentInSpan(comments, labelToken.End(), colon.Pos()) ||
		utils.HasCommentInSpan(comments, colon.End(), bodyStart)
}

func isFixable(ctx rule.RuleContext, node *ast.Node) bool {
	ls := node.AsLabeledStatement()
	if ls == nil || ls.Label == nil || ls.Statement == nil {
		return false
	}

	if hasCommentBetweenLabelAndBody(ctx, node) {
		return false
	}

	return !isPotentialDirectiveLabel(node)
}

func isJumpBoundary(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindSourceFile,
		ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindConstructor,
		ast.KindClassStaticBlockDeclaration:
		return true
	default:
		return false
	}
}

type trackedLabel struct {
	node     *ast.Node
	boundary *ast.Node
	end      int
	used     bool
}

// https://eslint.org/docs/latest/rules/no-unused-labels
var NoUnusedLabelsRule = rule.Rule{
	Name:   "no-unused-labels",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var allLabels []trackedLabel
		var activeByName map[string][]int
		var boundaryMemo map[*ast.Node]*ast.Node

		boundaryOf := func(node *ast.Node) *ast.Node {
			if node == nil {
				return nil
			}
			var chainBuf [8]*ast.Node
			chain := chainBuf[:0]
			var boundary *ast.Node
			for cur := node.Parent; cur != nil; cur = cur.Parent {
				if boundaryMemo != nil {
					if cached, ok := boundaryMemo[cur]; ok {
						boundary = cached
						break
					}
				}
				if isJumpBoundary(cur) {
					boundary = cur
					break
				}
				chain = append(chain, cur)
			}
			if len(chain) > 1 {
				if boundaryMemo == nil {
					boundaryMemo = make(map[*ast.Node]*ast.Node, len(chain))
				}
				for _, n := range chain {
					boundaryMemo[n] = boundary
				}
			}
			return boundary
		}

		markAsUsed := func(stmt *ast.Node, labelNode *ast.Node) {
			if labelNode == nil || len(activeByName) == 0 {
				return
			}
			name := labelNode.Text()
			stack := activeByName[name]
			if len(stack) == 0 {
				return
			}
			pos := stmt.Pos()
			for len(stack) > 0 && allLabels[stack[len(stack)-1]].end <= pos {
				stack = stack[:len(stack)-1]
			}
			activeByName[name] = stack
			if len(stack) == 0 {
				return
			}
			topIdx := stack[len(stack)-1]
			if allLabels[topIdx].boundary == boundaryOf(stmt) {
				allLabels[topIdx].used = true
			}
		}

		reportUnused := func(node *ast.Node) {
			ls := node.AsLabeledStatement()
			msg := buildUnusedMessage(ls.Label.Text())
			if isFixable(ctx, node) {
				start := utils.TrimNodeTextRange(ctx.SourceFile, node).Pos()
				end := scanner.SkipTrivia(ctx.SourceFile.Text(), ls.Statement.Pos())
				ctx.ReportNodeWithFixes(
					ls.Label,
					msg,
					rule.RuleFixRemoveRange(core.NewTextRange(start, end)),
				)
			} else {
				ctx.ReportNode(ls.Label, msg)
			}
		}

		return rule.RuleListeners{
			ast.KindLabeledStatement: func(node *ast.Node) {
				ls := node.AsLabeledStatement()
				if ls == nil || ls.Label == nil {
					return
				}
				name := ls.Label.Text()
				pos := node.Pos()
				if activeByName == nil {
					activeByName = make(map[string][]int, 4)
				}
				stack := activeByName[name]
				for len(stack) > 0 && allLabels[stack[len(stack)-1]].end <= pos {
					stack = stack[:len(stack)-1]
				}
				idx := len(allLabels)
				allLabels = append(allLabels, trackedLabel{
					node:     node,
					boundary: boundaryOf(node),
					end:      node.End(),
				})
				activeByName[name] = append(stack, idx)
			},
			ast.KindBreakStatement: func(node *ast.Node) {
				markAsUsed(node, node.AsBreakStatement().Label)
			},
			ast.KindContinueStatement: func(node *ast.Node) {
				markAsUsed(node, node.AsContinueStatement().Label)
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(allLabels) == 0 {
					return
				}
				var unused []*ast.Node
				for i := range allLabels {
					if !allLabels[i].used {
						unused = append(unused, allLabels[i].node)
					}
				}
				if len(unused) > 1 {
					// Preserve exact post-order (inner before outer) matching exit-listener order.
					sort.Slice(unused, func(i, j int) bool {
						a, b := unused[i], unused[j]
						if a.End() != b.End() {
							return a.End() < b.End()
						}
						return a.Pos() > b.Pos()
					})
				}
				for _, node := range unused {
					reportUnused(node)
				}
				allLabels = nil
				activeByName = nil
			},
		}
	},
}
