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

type activeLabel struct {
	boundary *ast.Node
	end      int
	kind     string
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
		trackActiveLabels := opts.allowLoop || opts.allowSwitch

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
		var activeByName map[string][]activeLabel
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

		lookupLabelKind := func(stmt *ast.Node, label string) string {
			if len(activeByName) == 0 {
				return "other"
			}
			stack := activeByName[label]
			if len(stack) == 0 {
				return "other"
			}
			pos := stmt.Pos()
			for len(stack) > 0 && stack[len(stack)-1].end <= pos {
				stack = stack[:len(stack)-1]
			}
			activeByName[label] = stack
			if len(stack) == 0 {
				return "other"
			}
			top := stack[len(stack)-1]
			if top.boundary != boundaryOf(stmt) {
				return "other"
			}
			return top.kind
		}

		return rule.RuleListeners{
			ast.KindLabeledStatement: func(node *ast.Node) {
				ls := node.AsLabeledStatement()
				if ls == nil {
					return
				}
				kind := getBodyKind(ls.Statement)
				if trackActiveLabels && ls.Label != nil {
					name := ls.Label.Text()
					pos := node.Pos()
					if activeByName == nil {
						activeByName = make(map[string][]activeLabel, 4)
					}
					stack := activeByName[name]
					for len(stack) > 0 && stack[len(stack)-1].end <= pos {
						stack = stack[:len(stack)-1]
					}
					activeByName[name] = append(stack, activeLabel{
						boundary: boundaryOf(node),
						end:      node.End(),
						kind:     kind,
					})
				}
				if !isAllowed(kind) {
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
				if bs.Label != nil && (!trackActiveLabels || !isAllowed(lookupLabelKind(node, bs.Label.Text()))) {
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
				if cs.Label != nil && (!trackActiveLabels || !isAllowed(lookupLabelKind(node, cs.Label.Text()))) {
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
				activeByName = nil
			},
		}
	},
}
