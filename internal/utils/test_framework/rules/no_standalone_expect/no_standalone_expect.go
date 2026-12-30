// Package no_standalone_expect holds the framework-neutral traversal shared by
// jest/no-standalone-expect and rstest/no-standalone-expect.
//
// Upstream eslint-plugin-jest tracks the enclosing block with a stack of kinds
// pushed on enter and popped on exit. Here we inspect each asserting `expect`
// call's ancestor chain directly on `CallExpression` enter (no exit listeners),
// finding the innermost enclosing test, template, block, or standalone arrow
// whose covered source range contains the assertion.
//
// Runtime.ArgumentsOutsideTestScope controls what range a test registration
// covers: keeping arguments inside the case spans the whole call, while
// putting them outside narrows the covered range to the inline callback body
// (so assertions in registration arguments or registrations without an inline
// callback skip past that call to any enclosing scope).
//
// Known deliberate divergence from upstream: method, constructor and accessor
// bodies count as `function` scopes, so an assertion inside a class method is
// allowed here and reported upstream.
package no_standalone_expect

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type blockType string

const (
	blockTypeTest     blockType = "test"
	blockTypeFunction blockType = "function"
	blockTypeDescribe blockType = "describe"
	blockTypeArrow    blockType = "arrow"
	blockTypeTemplate blockType = "template"
)

// ExpectCallKind classifies a call expression for the traversal.
type ExpectCallKind int

const (
	// NotExpectCall is any call that is not an assertion entry point.
	NotExpectCall ExpectCallKind = iota
	// StaticExpectCall is an `expect.*` form that builds a value rather than
	// asserting, such as `expect.any(String)`. It is never reported, and it
	// never opens a scope.
	StaticExpectCall
	// AssertingExpectCall is an assertion that has to sit inside a test block.
	AssertingExpectCall
)

// Runtime supplies the framework-specific decisions the traversal needs.
type Runtime struct {
	// IsTestCall reports whether a CallExpression registers a test case.
	IsTestCall func(*ast.Node) bool
	// IsDescribeCall reports whether a CallExpression registers a suite.
	IsDescribeCall func(*ast.Node) bool
	// ClassifyExpectCall decides whether a CallExpression is an assertion, and
	// whether that assertion actually asserts.
	ClassifyExpectCall func(*ast.Node) ExpectCallKind
	// ArgumentsOutsideTestScope reports whether the arguments of a registration
	// sit outside the test case it registers. They are evaluated while the file
	// is collected rather than while the case runs, so an assertion among them
	// never runs as part of a test. Upstream eslint-plugin-jest allows it — its
	// kind stack covers the whole call subtree — and the jest binding follows
	// that contract; the rstest binding reports it.
	//
	// It picks the scope range, not just the fallback one: keeping the arguments
	// inside the case means the scope spans the whole call, while putting them
	// outside narrows it to the callback body, or to an empty range when the
	// registration has no callback at all.
	ArgumentsOutsideTestScope bool
	// Skip turns the rule into a no-op for this file.
	Skip bool
}

// Config describes one framework's binding of the shared rule.
type Config struct {
	Name    string
	Schema  *rule.Schema
	MayRun  func(rule.RuleContext) bool
	Prepare func(rule.RuleContext) Runtime
}

func buildUnexpectedExpectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedExpect",
		Description: "Expect must be inside of a test block",
	}
}

func parseAdditionalTestBlockFunctions(rawOptions []any) map[string]struct{} {
	names := map[string]struct{}{}
	if len(rawOptions) == 0 {
		return names
	}

	optsMap, _ := rawOptions[0].(map[string]any)
	list, ok := optsMap["additionalTestBlockFunctions"].([]any)
	if !ok {
		return names
	}

	for _, item := range list {
		if name, ok := item.(string); ok {
			names[name] = struct{}{}
		}
	}

	return names
}

func getBlockType(block *ast.Node, isDescribeCall func(*ast.Node) bool) blockType {
	fn := block.Parent
	if !testFramework.IsFunction(fn) {
		return ""
	}

	if ast.IsFunctionDeclaration(fn) {
		return blockTypeFunction
	}

	parent := internalUtils.OutermostTransparentExpression(fn).Parent
	if parent != nil && parent.Kind == ast.KindVariableDeclaration {
		return blockTypeFunction
	}

	switch fn.Kind {
	case ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
		return blockTypeFunction
	}

	if parent != nil && parent.Kind == ast.KindCallExpression &&
		isDescribeCall != nil && isDescribeCall(parent) {
		return blockTypeDescribe
	}

	return ""
}

func calleeIsTaggedTemplateExpression(node *ast.Node) bool {
	callExpr := node.AsCallExpression()
	if callExpr == nil {
		return false
	}
	callee := ast.SkipParentheses(callExpr.Expression)
	return callee != nil && callee.Kind == ast.KindTaggedTemplateExpression
}

// isStandaloneArrow reports whether an arrow opens a scope of its own. An arrow
// passed straight to a call is the callback of whatever that call is, and the
// call's own handling decides what scope it opens.
func isStandaloneArrow(node *ast.Node) bool {
	parent := internalUtils.OutermostTransparentExpression(node).Parent
	return parent != nil && parent.Kind != ast.KindCallExpression
}

// getTestScopeBody returns the raw callback argument node and its body node
// for a test registration. The search goes back to front because the callback
// is the last argument in `(name, fn)` and `(name, options, fn)` alike, while
// `(name, fn, timeout)` ends in a value with no body.
func getTestScopeBody(node *ast.Node) (arg *ast.Node, body *ast.Node, ok bool) {
	callExpr := node.AsCallExpression()
	if callExpr == nil || callExpr.Arguments == nil {
		return nil, nil, false
	}

	for i := len(callExpr.Arguments.Nodes) - 1; i >= 0; i-- {
		rawArg := callExpr.Arguments.Nodes[i]
		fn := internalUtils.SkipAssertionsAndParens(rawArg)
		if fn == nil {
			continue
		}
		if b := fn.Body(); b != nil {
			return rawArg, b, true
		}
	}

	return nil, nil, false
}

func resolveAdditionalTestBlockFunctions(ctx rule.RuleContext, rawOptions []any) map[string]struct{} {
	if len(rawOptions) == 0 {
		return nil
	}
	return rule.CachedByOptions(ctx, rawOptions, func() map[string]struct{} {
		return parseAdditionalTestBlockFunctions(rawOptions)
	})
}

func NewRule(config Config) rule.Rule {
	return rule.Rule{
		Name:   config.Name,
		Schema: config.Schema,
		Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
			if config.MayRun != nil && !config.MayRun(ctx) {
				return nil
			}
			runtime := config.Prepare(ctx)
			if runtime.Skip || runtime.ClassifyExpectCall == nil {
				return nil
			}
			ruleCtx := ctx

			additionalTestBlockFunctions := resolveAdditionalTestBlockFunctions(ruleCtx, rawOptions)

			isCustomTestBlockFunction := func(node *ast.Node) bool {
				if len(additionalTestBlockFunctions) == 0 {
					return false
				}
				callExpr := node.AsCallExpression()
				if callExpr == nil {
					return false
				}
				name := testFramework.CalleeChainName(callExpr.Expression)
				if name == "" {
					return false
				}
				_, ok := additionalTestBlockFunctions[name]
				return ok
			}

			isTestBlockCall := func(node *ast.Node) bool {
				return (runtime.IsTestCall != nil && runtime.IsTestCall(node)) ||
					isCustomTestBlockFunction(node)
			}

			isDescribeBlockCall := func(node *ast.Node) bool {
				return runtime.IsDescribeCall != nil && runtime.IsDescribeCall(node)
			}

			type ancestorCallKind uint8
			const (
				ancestorCallNone ancestorCallKind = iota + 1
				ancestorCallTest
				ancestorCallTemplate
			)
			var ancestorCalls map[*ast.Node]ancestorCallKind
			classifyAncestorCall := func(p *ast.Node) ancestorCallKind {
				if ancestorCalls != nil {
					if kind, ok := ancestorCalls[p]; ok {
						return kind
					}
				}
				kind := ancestorCallNone
				if isTestBlockCall(p) {
					if runtime.ClassifyExpectCall(p) == NotExpectCall {
						kind = ancestorCallTest
					}
				} else if calleeIsTaggedTemplateExpression(p) &&
					!isDescribeBlockCall(p) &&
					runtime.ClassifyExpectCall(p) == NotExpectCall {
					// Only unrecognized tagged-template calls fall back to a
					// generic template scope spanning the whole call. Recognized
					// test registrations govern their own scope above, and
					// recognized describe suites never hide assertions in
					// concise callbacks or template arguments.
					kind = ancestorCallTemplate
				}
				if ancestorCalls == nil {
					ancestorCalls = make(map[*ast.Node]ancestorCallKind)
				}
				ancestorCalls[p] = kind
				return kind
			}

			// edgeCache memoizes the governing scope reached via the directed
			// edge (child -> child.Parent). Keying by child captures exact
			// child-position semantics (arrow body vs. parameter defaults, and
			// registration arguments vs. callback body under
			// ArgumentsOutsideTestScope) while ensuring every shared ancestor
			// is classified at most once across all assertions in the file.
			var edgeCache map[*ast.Node]blockType
			var walkPath []*ast.Node

			getContainingBlock := func(node *ast.Node) blockType {
				pos := node.Pos()
				walkPath = walkPath[:0]
				allowCache := true
				var outcome blockType

				for child, p := node, node.Parent; p != nil; child, p = p, p.Parent {
					if edgeCache != nil {
						if cached, ok := edgeCache[child]; ok {
							outcome = cached
							break
						}
					}
					walkPath = append(walkPath, child)

					switch p.Kind {
					case ast.KindCallExpression:
						switch classifyAncestorCall(p) {
						case ancestorCallTest:
							// The scope spans the whole call unless the framework
							// evaluates a registration's arguments outside the case it
							// registers: narrowing it to the callback body leaves the
							// name, options object, and callback-less registrations
							// outside the test block.
							if runtime.ArgumentsOutsideTestScope {
								callbackArg, callbackBody, hasBody := getTestScopeBody(p)
								if hasBody && callbackBody.Pos() <= pos && pos < callbackBody.End() {
									outcome = blockTypeTest
									// Exclude the intermediate callback/wrapper nodes strictly
									// above callbackBody so parameter defaults of the same
									// callback cannot reuse this body outcome.
									bodyIdx := len(walkPath) - 1
									for bodyIdx >= 0 && walkPath[bodyIdx] != callbackBody {
										bodyIdx--
									}
									if bodyIdx >= 0 {
										walkPath = walkPath[:bodyIdx+1]
									} else {
										allowCache = false
									}
									goto done
								}
								if hasBody && child == callbackArg {
									// Assertion sits inside the callback argument outside its
									// body (e.g. a parameter default); keep walking past p and
									// skip caching the shared callback wrapper nodes.
									allowCache = false
								}
							} else if p.Pos() <= pos && pos < p.End() {
								outcome = blockTypeTest
								goto done
							}
						case ancestorCallTemplate:
							if p.Pos() <= pos && pos < p.End() {
								outcome = blockTypeTemplate
								goto done
							}
						}
					case ast.KindBlock:
						if kind := getBlockType(p, runtime.IsDescribeCall); kind != "" && p.Pos() <= pos && pos < p.End() {
							outcome = kind
							goto done
						}
					case ast.KindArrowFunction:
						if !isStandaloneArrow(p) {
							continue
						}
						if body := p.Body(); body != nil {
							if child == body && body.Pos() <= pos && pos < body.End() {
								outcome = blockTypeArrow
								goto done
							}
						} else if p.Pos() <= pos && pos < p.End() {
							outcome = blockTypeArrow
							goto done
						}
					}
				}

			done:
				if allowCache && len(walkPath) > 0 {
					if edgeCache == nil {
						edgeCache = make(map[*ast.Node]blockType, len(walkPath))
					}
					for _, n := range walkPath {
						edgeCache[n] = outcome
					}
				}
				return outcome
			}

			return rule.RuleListeners{
				ast.KindCallExpression: func(node *ast.Node) {
					if runtime.ClassifyExpectCall(node) != AssertingExpectCall {
						return
					}
					if parent := getContainingBlock(node); parent == "" || parent == blockTypeDescribe {
						ruleCtx.ReportNode(node, buildUnexpectedExpectMessage())
					}
				},
			}
		},
	}
}
