package no_standalone_expect

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func isIdentCall(node *ast.Node, name string) bool {
	if node == nil || node.Kind != ast.KindCallExpression {
		return false
	}
	callee := ast.SkipParentheses(node.AsCallExpression().Expression)
	return callee != nil && callee.Kind == ast.KindIdentifier && callee.AsIdentifier().Text == name
}

func runStandaloneExpect(source string, argsOutside bool) (rule.RuleListeners, []rule.RuleDiagnostic) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)
	var diagnostics []rule.RuleDiagnostic
	ctx := rule.RuleContext{SourceFile: sourceFile}.WithReporter(
		"test/no-standalone-expect",
		rule.SeverityError,
		func(d rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, d)
		},
	)
	r := NewRule(Config{
		Name: "test/no-standalone-expect",
		Prepare: func(rule.RuleContext) Runtime {
			return Runtime{
				ArgumentsOutsideTestScope: argsOutside,
				IsTestCall:                func(n *ast.Node) bool { return isIdentCall(n, "test") },
				IsDescribeCall:            func(n *ast.Node) bool { return isIdentCall(n, "describe") },
				ClassifyExpectCall: func(n *ast.Node) ExpectCallKind {
					if isIdentCall(n, "expect") {
						return AssertingExpectCall
					}
					if n.Kind == ast.KindCallExpression {
						callee := ast.SkipParentheses(n.AsCallExpression().Expression)
						if callee != nil && callee.Kind == ast.KindTaggedTemplateExpression {
							tag := ast.SkipParentheses(callee.AsTaggedTemplateExpression().Tag)
							if tag != nil && tag.Kind == ast.KindPropertyAccessExpression {
								pa := tag.AsPropertyAccessExpression()
								if pa.Expression.Kind == ast.KindIdentifier && pa.Expression.AsIdentifier().Text == "expect" {
									return StaticExpectCall
								}
							}
						}
					}
					return NotExpectCall
				},
			}
		},
	})
	listeners := r.Run(ctx, nil)
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if fn := listeners[node.Kind]; fn != nil {
			fn(node)
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	return listeners, diagnostics
}

func TestNewRuleEnterOnlyListeners(t *testing.T) {
	t.Parallel()

	listeners, diagnostics := runStandaloneExpect(`expect(1);`, false)
	if len(listeners) != 1 || listeners[ast.KindCallExpression] == nil {
		t.Fatalf("expected only KindCallExpression enter listener, got %v", listeners)
	}
	for kind := range listeners {
		if kind >= rule.ListenerPhaseStride {
			t.Fatalf("unexpected non-enter listener registered: %v", kind)
		}
	}
	if len(diagnostics) != 1 {
		t.Fatalf("reported %d diagnostics, want 1", len(diagnostics))
	}

	skipRule := NewRule(Config{
		Name:    "test/no-standalone-expect",
		Prepare: func(rule.RuleContext) Runtime { return Runtime{Skip: true} },
	})
	if got := skipRule.Run(rule.RuleContext{}, nil); got != nil {
		t.Fatalf("expected nil listeners when Skip=true, got %d", len(got))
	}

	nilClassifyRule := NewRule(Config{
		Name:    "test/no-standalone-expect",
		Prepare: func(rule.RuleContext) Runtime { return Runtime{} },
	})
	if got := nilClassifyRule.Run(rule.RuleContext{}, nil); got != nil {
		t.Fatalf("expected nil listeners when ClassifyExpectCall=nil, got %d", len(got))
	}
}

func TestNewRuleEnterOnlyScopeSemantics(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		code        string
		argsOutside bool
		want        int
	}{
		{
			name:        "registration argument allowed when ArgumentsOutsideTestScope is false",
			code:        `test("case", expect(1), () => {});`,
			argsOutside: false,
			want:        0,
		},
		{
			name:        "registration argument reported when ArgumentsOutsideTestScope is true",
			code:        `test("case", expect(1), () => {});`,
			argsOutside: true,
			want:        1,
		},
		{
			name:        "nested registration argument falls back to enclosing test body",
			code:        `test("outer", () => { test("inner", expect(1), () => {}); });`,
			argsOutside: true,
			want:        0,
		},
		{
			name:        "static tagged expect call does not create fallback template scope",
			code:        "expect.any`foo`(expect(1));",
			argsOutside: false,
			want:        1,
		},
		{
			name:        "standalone arrow parameter default is outside arrow body scope",
			code:        `const f = (x = expect(1)) => x;`,
			argsOutside: false,
			want:        1,
		},
		{
			name:        "standalone arrow body is allowed",
			code:        `const f = () => expect(1);`,
			argsOutside: false,
			want:        0,
		},
		{
			name:        "test callback parameter default reported when ArgumentsOutsideTestScope is true",
			code:        `test("case", (x = expect(1)) => { expect(2); });`,
			argsOutside: true,
			want:        1,
		},
		{
			name:        "test callback parameter default allowed when ArgumentsOutsideTestScope is false",
			code:        `test("case", (x = expect(1)) => { expect(2); });`,
			argsOutside: false,
			want:        0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, diagnostics := runStandaloneExpect(tc.code, tc.argsOutside)
			if len(diagnostics) != tc.want {
				t.Fatalf("reported %d diagnostics, want %d", len(diagnostics), tc.want)
			}
		})
	}
}

func TestNewRuleChainedPromiseLinear(t *testing.T) {
	t.Parallel()

	measure := func(t *testing.T, n int, argsOutside bool) (diagCount, isTestCalls, isDescribeCalls, classifyCalls int) {
		t.Helper()
		code := `test("batch", () => Promise.resolve()` + strings.Repeat(`.then(() => expect(1).toBe(1))`, n) + `);`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/chain.ts",
			PathKey:  "/chain.ts",
		}, code, core.ScriptKindTS)
		var diagnostics []rule.RuleDiagnostic
		ctx := rule.RuleContext{SourceFile: sf}.WithReporter(
			"test/no-standalone-expect",
			rule.SeverityError,
			func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		)
		r := NewRule(Config{
			Name: "test/no-standalone-expect",
			Prepare: func(rule.RuleContext) Runtime {
				return Runtime{
					ArgumentsOutsideTestScope: argsOutside,
					IsTestCall: func(node *ast.Node) bool {
						isTestCalls++
						return isIdentCall(node, "test")
					},
					IsDescribeCall: func(node *ast.Node) bool {
						isDescribeCalls++
						return isIdentCall(node, "describe")
					},
					ClassifyExpectCall: func(node *ast.Node) ExpectCallKind {
						classifyCalls++
						if node.Kind != ast.KindCallExpression {
							return NotExpectCall
						}
						if node.Parent != nil && node.Parent.Kind == ast.KindPropertyAccessExpression {
							return NotExpectCall
						}
						if node.AsCallExpression().Expression.Kind == ast.KindPropertyAccessExpression {
							if isIdentCall(node.AsCallExpression().Expression.AsPropertyAccessExpression().Expression, "expect") {
								return AssertingExpectCall
							}
						}
						return NotExpectCall
					},
				}
			},
		})
		listeners := r.Run(ctx, nil)
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if fn := listeners[node.Kind]; fn != nil {
				fn(node)
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		return len(diagnostics), isTestCalls, isDescribeCalls, classifyCalls
	}

	for _, argsOutside := range []bool{false, true} {
		d128, t128, desc128, c128 := measure(t, 128, argsOutside)
		d256, t256, desc256, c256 := measure(t, 256, argsOutside)

		if d128 != 0 || d256 != 0 {
			t.Fatalf("argsOutside=%t diagnostics = (%d, %d), want (0, 0)", argsOutside, d128, d256)
		}
		// Ordinary `.then()` calls never trigger tagged-template describe fallback.
		if desc128 != 0 || desc256 != 0 {
			t.Fatalf("argsOutside=%t unexpected IsDescribeCall calls: (%d, %d)", argsOutside, desc128, desc256)
		}
		// Edge-keyed memoization classifies each enclosing `.then()` at most once.
		if t256 > t128*5/2 || t256 > 256+4 {
			t.Fatalf("argsOutside=%t non-linear IsTestCall queries: n=128 -> %d, n=256 -> %d", argsOutside, t128, t256)
		}
		if c256 > c128*5/2 {
			t.Fatalf("argsOutside=%t non-linear ClassifyExpectCall queries: n=128 -> %d, n=256 -> %d", argsOutside, c128, c256)
		}
	}
}
