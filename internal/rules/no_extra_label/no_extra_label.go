package no_extra_label

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// scopeInfo tracks nested breakable / labeled scopes on a flat slice stack.
// A scope is pushed for every breakable statement (loops + switch) and for
// every LabeledStatement whose body is NOT itself a breakable statement
// (labeled breakables fold their label into the breakable's scope — matching
// ESLint's enterBreakableStatement / enterLabeledStatement handling).
type scopeInfo struct {
	label     string // "" when the breakable has no enclosing label
	breakable bool
}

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
		ruleCtx := ctx
		var stack []scopeInfo

		enterBreakable := func(node *ast.Node) {
			label := ""
			if parent := node.Parent; parent != nil && parent.Kind == ast.KindLabeledStatement {
				if lbl := parent.AsLabeledStatement().Label; lbl != nil {
					label = lbl.Text()
				}
			}
			stack = append(stack, scopeInfo{
				label:     label,
				breakable: true,
			})
		}

		exitBreakable := func(node *ast.Node) {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}

		enterLabeled := func(node *ast.Node) {
			ls := node.AsLabeledStatement()
			if hasBreakableBody(ls.Statement) {
				return
			}
			label := ""
			if ls.Label != nil {
				label = ls.Label.Text()
			}
			stack = append(stack, scopeInfo{
				label:     label,
				breakable: false,
			})
		}

		exitLabeled := func(node *ast.Node) {
			ls := node.AsLabeledStatement()
			if hasBreakableBody(ls.Statement) {
				return
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}

		reportIfUnnecessary := func(node *ast.Node, labelNode *ast.Node) {
			if labelNode == nil {
				return
			}
			targetName := labelNode.Text()

			for i := len(stack) - 1; i >= 0; i-- {
				info := stack[i]
				if info.breakable || info.label == targetName {
					if info.breakable && info.label == targetName {
						msg := rule.RuleMessage{
							Id:          "unexpected",
							Description: "This label '" + targetName + "' is unnecessary.",
						}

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
							ruleCtx.ReportNode(labelNode, msg)
						} else {
							fix := rule.RuleFixRemoveRange(core.NewTextRange(keywordEnd, labelNode.End()))
							ruleCtx.ReportNodeWithFixes(labelNode, msg, fix)
						}
					}
					return
				}
			}
		}

		return rule.RuleListeners{
			ast.KindWhileStatement:                        enterBreakable,
			rule.ListenerOnExit(ast.KindWhileStatement):   exitBreakable,
			ast.KindDoStatement:                           enterBreakable,
			rule.ListenerOnExit(ast.KindDoStatement):      exitBreakable,
			ast.KindForStatement:                          enterBreakable,
			rule.ListenerOnExit(ast.KindForStatement):     exitBreakable,
			ast.KindForInStatement:                        enterBreakable,
			rule.ListenerOnExit(ast.KindForInStatement):   exitBreakable,
			ast.KindForOfStatement:                        enterBreakable,
			rule.ListenerOnExit(ast.KindForOfStatement):   exitBreakable,
			ast.KindSwitchStatement:                       enterBreakable,
			rule.ListenerOnExit(ast.KindSwitchStatement):  exitBreakable,
			ast.KindLabeledStatement:                      enterLabeled,
			rule.ListenerOnExit(ast.KindLabeledStatement): exitLabeled,
			ast.KindBreakStatement: func(node *ast.Node) {
				bs := node.AsBreakStatement()
				if bs.Label == nil {
					return
				}
				reportIfUnnecessary(node, bs.Label)
			},
			ast.KindContinueStatement: func(node *ast.Node) {
				cs := node.AsContinueStatement()
				if cs.Label == nil {
					return
				}
				reportIfUnnecessary(node, cs.Label)
			},
		}
	},
}
