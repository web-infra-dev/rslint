package no_conditional_expect

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func runEnterOnly(source string, buildRuntime func(*ast.SourceFile) Runtime) (rule.RuleListeners, []rule.RuleDiagnostic) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)
	var diagnostics []rule.RuleDiagnostic
	ctx := rule.RuleContext{SourceFile: sourceFile}.WithReporter(
		"test/no-conditional-expect",
		rule.SeverityError,
		func(d rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, d)
		},
	)
	r := NewRule(Config{
		Name: "test/no-conditional-expect",
		Prepare: func(rule.RuleContext) Runtime {
			return buildRuntime(sourceFile)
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

func isNamedCall(node *ast.Node, name string) bool {
	if node == nil || node.Kind != ast.KindCallExpression {
		return false
	}
	callee := ast.SkipParentheses(node.AsCallExpression().Expression)
	return callee != nil && callee.Kind == ast.KindIdentifier && callee.AsIdentifier().Text == name
}

func TestNewRuleEnterOnlyListeners(t *testing.T) {
	t.Parallel()

	listeners, diagnostics := runEnterOnly(
		`it("case", () => { if (cond) { expect(1); } });`,
		func(*ast.SourceFile) Runtime {
			return Runtime{
				IsTestCall:   func(n *ast.Node) bool { return isNamedCall(n, "it") },
				IsExpectCall: func(n *ast.Node) bool { return isNamedCall(n, "expect") },
			}
		},
	)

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
		Name:    "test/no-conditional-expect",
		Prepare: func(rule.RuleContext) Runtime { return Runtime{Skip: true} },
	})
	if got := skipRule.Run(rule.RuleContext{}, nil); got != nil {
		t.Fatalf("expected nil listeners when Skip=true, got %d", len(got))
	}

	nilExpectRule := NewRule(Config{
		Name:    "test/no-conditional-expect",
		Prepare: func(rule.RuleContext) Runtime { return Runtime{} },
	})
	if got := nilExpectRule.Run(rule.RuleContext{}, nil); got != nil {
		t.Fatalf("expected nil listeners when IsExpectCall=nil, got %d", len(got))
	}
}

func TestNewRuleAncestorSemantics(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		code string
		want int
	}{
		{
			name: "conditional outside test call does not report",
			code: `if (flag) { it("case", () => { expect(1); }); }`,
			want: 0,
		},
		{
			name: "conditional between outer and nested test call still reports",
			code: `it("outer", () => { if (cond) { it("inner", () => { expect(1); }); } });`,
			want: 1,
		},
		{
			name: "nested catch preserves outer catch after inner catch",
			code: `it("case", () => { a().catch(() => { b().catch(() => { expect(1); }); expect(2); }); });`,
			want: 2,
		},
		{
			name: "expect inside both conditional in test and catch reports twice",
			code: `it("case", () => { a().catch(() => { if (cond) { expect(1); } }); });`,
			want: 2,
		},
		{
			name: "expect call with trailing catch reports once outside conditional",
			code: `expect(1).catch(() => {});`,
			want: 1,
		},
		{
			name: "expect call with trailing catch inside conditional in test reports twice",
			code: `it("case", () => { if (cond) { expect(1).catch(() => {}); } });`,
			want: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, diagnostics := runEnterOnly(tc.code, func(*ast.SourceFile) Runtime {
				return Runtime{
					IsTestCall: func(n *ast.Node) bool { return isNamedCall(n, "it") },
					IsExpectCall: func(n *ast.Node) bool {
						if n.Kind != ast.KindCallExpression {
							return false
						}
						if n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression {
							return false
						}
						if isNamedCall(n, "expect") {
							return true
						}
						if n.AsCallExpression().Expression.Kind == ast.KindPropertyAccessExpression {
							return isNamedCall(n.AsCallExpression().Expression.AsPropertyAccessExpression().Expression, "expect")
						}
						return false
					},
				}
			})
			if len(diagnostics) != tc.want {
				t.Fatalf("reported %d diagnostics, want %d", len(diagnostics), tc.want)
			}
		})
	}
}

func TestNewRuleChainedPromiseLinear(t *testing.T) {
	t.Parallel()

	measure := func(t *testing.T, n int, conditional bool) (diagCount, isTestCalls, isExpectCalls int) {
		t.Helper()
		step := `.then(() => expect(1).toBe(1))`
		if conditional {
			step = `.then(() => { if (ok) expect(1).toBe(1); })`
		}
		code := `test("batch", () => Promise.resolve()` + strings.Repeat(step, n) + `);`
		_, diagnostics := runEnterOnly(code, func(*ast.SourceFile) Runtime {
			return Runtime{
				IsTestCall: func(node *ast.Node) bool {
					isTestCalls++
					return isNamedCall(node, "test")
				},
				IsExpectCall: func(node *ast.Node) bool {
					isExpectCalls++
					if node.Kind != ast.KindCallExpression {
						return false
					}
					if node.Parent != nil && node.Parent.Kind == ast.KindPropertyAccessExpression {
						return false
					}
					if node.AsCallExpression().Expression.Kind == ast.KindPropertyAccessExpression {
						return isNamedCall(node.AsCallExpression().Expression.AsPropertyAccessExpression().Expression, "expect")
					}
					return false
				},
			}
		})
		return len(diagnostics), isTestCalls, isExpectCalls
	}

	for _, conditional := range []bool{false, true} {
		d128, t128, e128 := measure(t, 128, conditional)
		d256, t256, e256 := measure(t, 256, conditional)

		want128, want256 := 0, 0
		if conditional {
			want128, want256 = 128, 256
		}
		if d128 != want128 || d256 != want256 {
			t.Fatalf("conditional=%t diagnostics = (%d, %d), want (%d, %d)", conditional, d128, d256, want128, want256)
		}
		// Ancestor memoization discovers `test("batch", ...)` at the top of the
		// chain once and never re-queries IsTestCall on any descendant `.then()`.
		if t128 > 2 || t256 > 2 {
			t.Fatalf("conditional=%t redundant IsTestCall queries: n=128 -> %d, n=256 -> %d", conditional, t128, t256)
		}
		if e256 > e128*5/2 {
			t.Fatalf("conditional=%t non-linear IsExpectCall queries: n=128 -> %d, n=256 -> %d", conditional, e128, e256)
		}
	}
}
