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

func isLabelUsed(stmt *ast.Node, label string) bool {
	if stmt == nil {
		return false
	}
	found := false
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n == nil || found {
			return true
		}
		switch n.Kind {
		case ast.KindBreakStatement:
			if lbl := n.AsBreakStatement().Label; lbl != nil && lbl.Text() == label {
				found = true
				return true
			}
			return false
		case ast.KindContinueStatement:
			if lbl := n.AsContinueStatement().Label; lbl != nil && lbl.Text() == label {
				found = true
				return true
			}
			return false
		case ast.KindLabeledStatement:
			if inner := n.AsLabeledStatement(); inner != nil && inner.Label != nil && inner.Label.Text() == label {
				return false
			}
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindConstructor, ast.KindClassStaticBlockDeclaration:
			return false
		}
		return n.ForEachChild(walk)
	}
	walk(stmt)
	return found
}

// https://eslint.org/docs/latest/rules/no-unused-labels
var NoUnusedLabelsRule = rule.Rule{
	Name:   "no-unused-labels",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var unusedLabels []*ast.Node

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
				if !isLabelUsed(ls.Statement, ls.Label.Text()) {
					unusedLabels = append(unusedLabels, node)
				}
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(unusedLabels) == 0 {
					return
				}
				if len(unusedLabels) > 1 {
					// Preserve exact post-order (inner before outer) matching exit-listener order.
					sort.Slice(unusedLabels, func(i, j int) bool {
						a, b := unusedLabels[i], unusedLabels[j]
						if a.End() != b.End() {
							return a.End() < b.End()
						}
						return a.Pos() > b.Pos()
					})
				}
				for _, node := range unusedLabels {
					reportUnused(node)
				}
				unusedLabels = nil
			},
		}
	},
}
