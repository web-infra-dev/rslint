package no_extra_label

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// hasBreakableBody mirrors astUtils.isBreakableStatement in ESLint:
// iteration statements and switch statements are "breakable".
func hasBreakableBody(stmt *ast.Node) bool {
	if stmt == nil {
		return false
	}
	if stmt.Kind == ast.KindSwitchStatement {
		return true
	}
	return ast.IsIterationStatement(stmt, false)
}

// https://eslint.org/docs/latest/rules/no-extra-label
var NoExtraLabelRule = rule.Rule{
	Name:   "no-extra-label",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "break", "continue") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx

		reportIfUnnecessary := func(node *ast.Node, labelNode *ast.Node) {
			if labelNode == nil {
				return
			}
			targetName := labelNode.Text()

			for cur := node.Parent; cur != nil; cur = cur.Parent {
				if hasBreakableBody(cur) {
					if parent := cur.Parent; parent != nil && parent.Kind == ast.KindLabeledStatement {
						if lbl := parent.AsLabeledStatement().Label; lbl != nil && lbl.Text() == targetName {
							msg := rule.RuleMessage{
								Id:          "unexpected",
								Description: "This label '" + targetName + "' is unnecessary.",
							}

							ruleCtx.ReportNodeWithDeferredFixes(labelNode, msg, func() []rule.RuleFix {
								// End of the `break` / `continue` keyword (scanner
								// skips leading trivia on node.Pos()).
								firstTokenRange := scanner.GetRangeOfTokenAtPosition(ruleCtx.SourceFile, node.Pos())
								keywordEnd := firstTokenRange.End()

								// First non-trivia position of the label identifier.
								sourceText := ruleCtx.SourceFile.Text()
								labelTrimmedStart := scanner.SkipTrivia(sourceText, labelNode.Pos())

								// Suppress the autofix if there is a comment between
								// the keyword and the label (matching ESLint's
								// commentsExistBetween guard).
								if utils.HasCommentsInRange(ruleCtx.SourceFile, core.NewTextRange(keywordEnd, labelTrimmedStart)) {
									return nil
								}
								return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(keywordEnd, labelNode.End()))}
							})
						}
					}
					return
				}
				if cur.Kind == ast.KindLabeledStatement {
					ls := cur.AsLabeledStatement()
					if !hasBreakableBody(ls.Statement) && ls.Label != nil && ls.Label.Text() == targetName {
						return
					}
				}
			}
		}

		return rule.RuleListeners{
			ast.KindBreakStatement: func(node *ast.Node) {
				if lbl := node.AsBreakStatement().Label; lbl != nil {
					reportIfUnnecessary(node, lbl)
				}
			},
			ast.KindContinueStatement: func(node *ast.Node) {
				if lbl := node.AsContinueStatement().Label; lbl != nil {
					reportIfUnnecessary(node, lbl)
				}
			},
		}
	},
}
