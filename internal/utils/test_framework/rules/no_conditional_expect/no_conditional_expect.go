// Package no_conditional_expect holds the framework-neutral traversal shared by
// jest/no-conditional-expect and rstest/no-conditional-expect.
//
// Known deliberate divergences from eslint-plugin-jest's no-conditional-expect.
// Both fix cases where upstream loses nesting state via mutable booleans; we
// preserve both fixes naturally by inspecting the `expect` call's ancestor
// chain on enter without registering exit listeners:
//
//  1. Enclosing test cases are checked along the ancestor chain rather than a
//     single bool. Upstream sets `inTestCase = true` and clears it on any test
//     call's exit, so a nested test registration ends the enclosing one early.
//  2. Enclosing `.catch(...)` calls are checked along the ancestor chain rather
//     than a single bool. Upstream clears `inPromiseCatch` when an inner
//     `.catch` exits, so assertions later in an outer `.catch` body go
//     unreported.
//
// Behavior intentionally kept identical to upstream: an `expect` that is both
// inside a conditional (within a test case) and inside a `.catch` is reported
// twice at the same range, because the two checks are independent.
package no_conditional_expect

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type Runtime struct {
	TestCallbackFunctions map[*ast.Node]bool
	IsTestCall            func(*ast.Node) bool
	IsExpectCall          func(*ast.Node) bool
	Skip                  bool
}

type Config struct {
	Name    string
	MayRun  func(rule.RuleContext) bool
	Prepare func(rule.RuleContext) Runtime
}

func buildConditionalExpectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "conditionalExpect",
		Description: "Avoid calling `expect` conditionally",
	}
}

func isPromiseCatchCall(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindCallExpression {
		return false
	}
	return trailingCalleeName(node.AsCallExpression().Expression) == "catch"
}

func trailingCalleeName(node *ast.Node) string {
	node = ast.SkipParentheses(node)
	if node == nil {
		return ""
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return node.AsIdentifier().Text
	case ast.KindPropertyAccessExpression:
		name := node.AsPropertyAccessExpression().Name()
		if name != nil && name.Kind == ast.KindIdentifier {
			return name.AsIdentifier().Text
		}
	case ast.KindElementAccessExpression:
		name := ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
		if name == nil {
			return ""
		}
		switch name.Kind {
		case ast.KindIdentifier:
			return name.AsIdentifier().Text
		case ast.KindStringLiteral:
			return name.AsStringLiteral().Text
		case ast.KindNoSubstitutionTemplateLiteral:
			return name.AsNoSubstitutionTemplateLiteral().Text
		}
	case ast.KindCallExpression:
		return trailingCalleeName(node.AsCallExpression().Expression)
	case ast.KindTaggedTemplateExpression:
		return trailingCalleeName(node.AsTaggedTemplateExpression().Tag)
	}
	return ""
}

func isConditionalNode(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindCatchClause,
		ast.KindIfStatement,
		ast.KindSwitchStatement,
		ast.KindConditionalExpression:
		return true
	case ast.KindBinaryExpression:
		return ast.IsLogicalExpression(node)
	default:
		return false
	}
}

type ancestorFlags uint8

const (
	ancHasTest ancestorFlags = 1 << iota
	ancHasConditionalInTest
	ancHasPromiseCatch
)

func NewRule(config Config) rule.Rule {
	return rule.Rule{
		Name:   config.Name,
		Schema: rule.EmptyArraySchema,
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			if config.MayRun != nil && !config.MayRun(ctx) {
				return nil
			}
			runtime := config.Prepare(ctx)
			if runtime.Skip || runtime.IsExpectCall == nil {
				return nil
			}
			ruleCtx := ctx

			isTestCaseNode := func(node *ast.Node) bool {
				switch node.Kind {
				case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction:
					return runtime.TestCallbackFunctions[node]
				case ast.KindCallExpression:
					return runtime.IsTestCall != nil && runtime.IsTestCall(node)
				default:
					return false
				}
			}

			var ancestorCache map[*ast.Node]ancestorFlags
			var ancestorPath []*ast.Node

			resolveAncestors := func(start *ast.Node) ancestorFlags {
				if start == nil {
					return 0
				}
				if ancestorCache != nil {
					if flags, ok := ancestorCache[start]; ok {
						return flags
					}
				}
				ancestorPath = ancestorPath[:0]
				var base ancestorFlags
				for p := start; p != nil; p = p.Parent {
					if ancestorCache != nil {
						if flags, ok := ancestorCache[p]; ok {
							base = flags
							break
						}
					}
					ancestorPath = append(ancestorPath, p)
				}
				if ancestorCache == nil {
					ancestorCache = make(map[*ast.Node]ancestorFlags, len(ancestorPath))
				}
				s := base
				for i := len(ancestorPath) - 1; i >= 0; i-- {
					p := ancestorPath[i]
					if s&ancHasTest == 0 {
						if isTestCaseNode(p) {
							s |= ancHasTest
						}
					} else if s&ancHasConditionalInTest == 0 && isConditionalNode(p) {
						s |= ancHasConditionalInTest
					}
					if s&ancHasPromiseCatch == 0 && isPromiseCatchCall(p) {
						s |= ancHasPromiseCatch
					}
					ancestorCache[p] = s
				}
				return s
			}

			return rule.RuleListeners{
				ast.KindCallExpression: func(node *ast.Node) {
					if !runtime.IsExpectCall(node) {
						return
					}
					ancestors := resolveAncestors(node.Parent)
					if ancestors&ancHasConditionalInTest != 0 {
						ruleCtx.ReportNode(node, buildConditionalExpectMessage())
					}
					if ancestors&ancHasPromiseCatch != 0 || isPromiseCatchCall(node) {
						ruleCtx.ReportNode(node, buildConditionalExpectMessage())
					}
				},
			}
		},
	}
}
