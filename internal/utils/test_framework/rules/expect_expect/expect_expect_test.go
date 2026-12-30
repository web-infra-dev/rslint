package expect_expect

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func newTestExpectRule() rule.Rule {
	return NewRule(Config{
		Name:                       "test/expect-expect",
		DefaultAssertFunctionNames: []string{"expect"},
		Prepare: func(ctx rule.RuleContext) Runtime {
			return Runtime{
				ClassifyTest: func(node *ast.Node) TestClassification {
					ce := node.AsCallExpression()
					if ce == nil {
						return TestClassification{}
					}
					expr := ce.Expression
					if ast.IsIdentifier(expr) && (expr.Text() == "it" || expr.Text() == "test") {
						return TestClassification{IsTest: true}
					}
					if ast.IsPropertyAccessExpression(expr) {
						pae := expr.AsPropertyAccessExpression()
						if ast.IsIdentifier(pae.Expression) && (pae.Expression.Text() == "it" || pae.Expression.Text() == "test") &&
							pae.Name() != nil && pae.Name().Text() == "todo" {
							return TestClassification{IsTest: true, IsTodo: true}
						}
					}
					return TestClassification{}
				},
				ResolveNamedCallback: func(callNode *ast.Node) NamedCallback {
					args := callNode.Arguments()
					if len(args) < 2 {
						return NamedCallback{}
					}
					arg := utils.SkipAssertionsAndParens(args[1])
					if !ast.IsIdentifier(arg) {
						return NamedCallback{}
					}
					name := arg.AsIdentifier().Text
					if ctx.Refs != nil {
						if sym := ctx.Refs.ResolveInFile(arg); sym != nil && len(sym.Declarations()) > 0 {
							decl := sym.Declarations()[0]
							if decl.Kind == ast.KindFunctionDeclaration {
								return NamedCallback{DeclarationNode: decl, Name: name}
							}
							if decl.Kind == ast.KindVariableDeclaration && decl.Initializer() != nil {
								init := utils.SkipAssertionsAndParens(decl.Initializer())
								if ast.IsFunctionExpressionOrArrowFunction(init) {
									return NamedCallback{DeclarationNode: init, Name: name}
								}
							}
						}
					}
					return NamedCallback{Name: name}
				},
			}
		},
	})
}

func runTestRule(t testing.TB, code string) []rule.RuleDiagnostic {
	t.Helper()
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sf, err := helper.CreateTestProgram(code, "testdata/suite.test.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newTestExpectRule()
	var diags []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(program),
		File:    sf.FileName().AsString(),
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     r.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return r.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) {
				diags = append(diags, d)
			},
		},
	})
	return diags
}

func TestExpectExpectLedgerAndAncestors(t *testing.T) {
	t.Run("nested tests keep outermost-first clearing parity", func(t *testing.T) {
		// Single bare assertion call in inner test clears outer test first, leaving inner reported.
		diags := runTestRule(t, `it("outer", () => { it("inner", () => { expect(1); }); });`)
		if len(diags) != 1 || diags[0].Range.Pos() != 20 {
			t.Fatalf("single inner assert diags = %+v, want 1 diagnostic at pos 20", diags)
		}

		// Two assertion calls inside inner test clear outer on the first and inner on the second.
		diags = runTestRule(t, `it("outer", () => { it("inner", () => { expect(1); expect(2); }); });`)
		if len(diags) != 0 {
			t.Fatalf("two inner asserts diags = %+v, want 0", diags)
		}
	})

	t.Run("named callback declared before and after test with repeated assertions", func(t *testing.T) {
		code := `
function before() {
  expect(1).toBe(1);
  expect(2).toBe(2);
}
const arrowBefore = () => {
  expect(1).toBe(1);
  expect(2).toBe(2);
};
test("uses before", before);
test("uses arrowBefore", arrowBefore);
test("uses after", after);
test("missing", missing);
function after() {
  expect(1).toBe(1);
  expect(2).toBe(2);
}
function missing() {}
`
		diags := runTestRule(t, code)
		if len(diags) != 1 {
			t.Fatalf("diags = %d, want 1 (missing)", len(diags))
		}
	})

	t.Run("nested helper inside unchecked test does not poison clean-function cache", func(t *testing.T) {
		// First bare expect clears outer test and stops before marking inner.
		// Second expect inside inner must still mark inner as asserted so test("used", inner) passes.
		code := `
test("outer", () => {
  function inner() {
    expect(1);
    expect(2);
  }
  test("used", inner);
});
`
		diags := runTestRule(t, code)
		if len(diags) != 0 {
			t.Fatalf("diags = %d, want 0", len(diags))
		}

		// With only one bare expect in inner, top-down stops at outer, leaving inner unchecked.
		codeSingle := `
test("outer", () => {
  function inner() {
    expect(1);
  }
  test("used", inner);
});
`
		diags = runTestRule(t, codeSingle)
		if len(diags) != 1 {
			t.Fatalf("single expect in nested helper: diags = %d, want 1", len(diags))
		}
	})

	t.Run("large multi-test suite reports only unchecked tests in source order", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("describe('large', () => {\n")
		var expectedUnchecked int
		for i := range 200 {
			if i%25 == 0 {
				expectedUnchecked++
				fmt.Fprintf(&sb, "  it('empty %d', () => { const x = %d; });\n", i, i)
			} else {
				fmt.Fprintf(&sb, "  it('ok %d', () => { expect(%d).toBe(%d); expect(%d).toBeTruthy(); expect(%d).toBeDefined(); });\n", i, i, i, i, i)
			}
		}
		sb.WriteString("});\n")

		diags := runTestRule(t, sb.String())
		if len(diags) != expectedUnchecked {
			t.Fatalf("diags = %d, want %d", len(diags), expectedUnchecked)
		}
		for i := 1; i < len(diags); i++ {
			if diags[i].Range.Pos() <= diags[i-1].Range.Pos() {
				t.Fatalf("diagnostics out of source order at %d: %d <= %d", i, diags[i].Range.Pos(), diags[i-1].Range.Pos())
			}
		}
	})
}

func BenchmarkExpectExpectLargeSuite(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("describe('suite', () => {\n")
	for i := range 300 {
		fmt.Fprintf(&sb, "  it('case %d', () => {\n", i)
		for j := range 5 {
			fmt.Fprintf(&sb, "    expect(%d).toBe(%d);\n", i+j, i+j)
		}
		sb.WriteString("  });\n")
	}
	sb.WriteString("});\n")
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sf, err := helper.CreateTestProgram(sb.String(), "testdata/bench.test.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	prog := lintprogram.NewFromCompiler(program)
	r := newTestExpectRule()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: prog,
			File:    sf.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     r.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return r.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(rule.RuleDiagnostic) {
					b.Fatal("unexpected diagnostic")
				},
			},
		})
	}
}
