package no_labels

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

//go:embed no_labels.schema.json
var schemaJSON []byte

// getBodyKind categorizes a labeled statement's body for option matching.
func getBodyKind(node *ast.Node) string {
	if node == nil {
		return "other"
	}
	switch {
	case ast.IsIterationStatement(node, false):
		return "loop"
	case node.Kind == ast.KindSwitchStatement:
		return "switch"
	default:
		return "other"
	}
}

func enclosingLabelKind(node *ast.Node, label string) string {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindLabeledStatement {
			ls := cur.AsLabeledStatement()
			if ls != nil && ls.Label != nil && ls.Label.Text() == label {
				return getBodyKind(ls.Statement)
			}
		}
	}
	return "other"
}

type ruleOptions struct {
	allowLoop   bool
	allowSwitch bool
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{}
	if len(options) == 0 {
		return opts
	}
	m, _ := options[0].(map[string]any)
	if v, ok := m["allowLoop"].(bool); ok {
		opts.allowLoop = v
	}
	if v, ok := m["allowSwitch"].(bool); ok {
		opts.allowSwitch = v
	}
	return opts
}

type pendingLabelDiagnostic struct {
	node    *ast.Node
	message rule.RuleMessage
}

// https://eslint.org/docs/latest/rules/no-labels
var NoLabelsRule = rule.Rule{
	Name:   "no-labels",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		isAllowed := func(kind string) bool {
			switch kind {
			case "loop":
				return opts.allowLoop
			case "switch":
				return opts.allowSwitch
			default:
				return false
			}
		}

		var pending []pendingLabelDiagnostic

		return rule.RuleListeners{
			ast.KindLabeledStatement: func(node *ast.Node) {
				ls := node.AsLabeledStatement()
				if ls == nil {
					return
				}
				if !isAllowed(getBodyKind(ls.Statement)) {
					pending = append(pending, pendingLabelDiagnostic{
						node: node,
						message: rule.RuleMessage{
							Id:          "unexpectedLabel",
							Description: "Unexpected labeled statement.",
						},
					})
				}
			},
			ast.KindBreakStatement: func(node *ast.Node) {
				bs := node.AsBreakStatement()
				if bs.Label != nil && !isAllowed(enclosingLabelKind(node, bs.Label.Text())) {
					pending = append(pending, pendingLabelDiagnostic{
						node: node,
						message: rule.RuleMessage{
							Id:          "unexpectedLabelInBreak",
							Description: "Unexpected label in break statement.",
						},
					})
				}
			},
			ast.KindContinueStatement: func(node *ast.Node) {
				cs := node.AsContinueStatement()
				if cs.Label != nil && !isAllowed(enclosingLabelKind(node, cs.Label.Text())) {
					pending = append(pending, pendingLabelDiagnostic{
						node: node,
						message: rule.RuleMessage{
							Id:          "unexpectedLabelInContinue",
							Description: "Unexpected label in continue statement.",
						},
					})
				}
			},
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(pending) == 0 {
					return
				}
				if len(pending) > 1 {
					// Preserve exact post-order (inner break/continue and inner labels
					// before enclosing labels) matching LabeledStatement:exit order.
					sort.Slice(pending, func(i, j int) bool {
						a, b := pending[i].node, pending[j].node
						if a.End() != b.End() {
							return a.End() < b.End()
						}
						return a.Pos() > b.Pos()
					})
				}
				for _, d := range pending {
					ctx.ReportNode(d.node, d.message)
				}
				pending = nil
			},
		}
	},
}
