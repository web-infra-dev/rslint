package no_standalone_expect

import (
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
