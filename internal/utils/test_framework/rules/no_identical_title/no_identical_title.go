package no_identical_title

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type ParsedCall struct {
	Call          *testFramework.ParsedCall
	Parameterized bool
}

type Runtime struct {
	Parse func(*ast.Node) *ParsedCall
	Skip  bool
}

type Config struct {
	Name    string
	MayRun  func(rule.RuleContext) bool
	Prepare func(rule.RuleContext) Runtime
}

func buildMultipleTestTitleMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "multipleTestTitle",
		Description: "Test title is used multiple times in the same describe block",
	}
}

func buildMultipleDescribeTitleMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "multipleDescribeTitle",
		Description: "Describe block title is used multiple times in the same describe block",
	}
}

type titleLayer struct {
	describeNode   *ast.Node
	describeTitles map[string]struct{}
	testTitles     map[string]struct{}
}

// isNodeInside reports whether node is a strict descendant of ancestor.
func isNodeInside(node, ancestor *ast.Node) bool {
	if node == nil || ancestor == nil || node == ancestor {
		return false
	}
	nodePos, nodeEnd := node.Pos(), node.End()
	ancPos, ancEnd := ancestor.Pos(), ancestor.End()
	if nodePos < nodeEnd {
		if nodePos >= ancEnd || nodeEnd <= ancPos {
			return false
		}
		if nodePos > ancPos && nodeEnd < ancEnd {
			return true
		}
	}
	for p := node.Parent; p != nil; p = p.Parent {
		if p == ancestor {
			return true
		}
		if p.Pos() < ancPos || p.End() > ancEnd {
			return false
		}
	}
	return false
}

// NewRule creates a no-identical-title rule for a test framework.
func NewRule(config Config) rule.Rule {
	return rule.Rule{
		Name:   config.Name,
		Schema: rule.EmptyArraySchema,
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			if config.MayRun != nil && !config.MayRun(ctx) {
				return nil
			}
			runtime := config.Prepare(ctx)
			if runtime.Skip {
				return nil
			}
			ruleCtx := ctx
			layers := make([]titleLayer, 1, 4)

			return rule.RuleListeners{
				ast.KindCallExpression: func(node *ast.Node) {
					parsed := runtime.Parse(node)
					if parsed == nil || parsed.Call == nil {
						return
					}

					for len(layers) > 1 && !isNodeInside(node, layers[len(layers)-1].describeNode) {
						layers[len(layers)-1] = titleLayer{}
						layers = layers[:len(layers)-1]
					}

					currentIdx := len(layers) - 1
					if parsed.Call.Kind == testFramework.FnKindDescribe {
						layers = append(layers, titleLayer{describeNode: node})
					}

					if parsed.Parameterized {
						return
					}

					call := node.AsCallExpression()
					if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
						return
					}
					arg0 := call.Arguments.Nodes[0]
					title, ok := internalUtils.GetStaticStringLiteralValue(arg0)
					if !ok {
						return
					}

					current := &layers[currentIdx]
					if parsed.Call.Kind == testFramework.FnKindTest {
						if current.testTitles == nil {
							current.testTitles = make(map[string]struct{})
						} else if _, exists := current.testTitles[title]; exists {
							ruleCtx.ReportNode(arg0, buildMultipleTestTitleMessage())
						}
						current.testTitles[title] = struct{}{}
						return
					}

					if parsed.Call.Kind != testFramework.FnKindDescribe {
						return
					}
					if current.describeTitles == nil {
						current.describeTitles = make(map[string]struct{})
					} else if _, exists := current.describeTitles[title]; exists {
						ruleCtx.ReportNode(arg0, buildMultipleDescribeTitleMessage())
					}
					current.describeTitles[title] = struct{}{}
				},
			}
		},
	}
}
