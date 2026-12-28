// TestNoUnnecessaryTemplateExpressionExtras locks in autofix branches and
// edge shapes that the upstream test suite does not exercise. Each case names
// the template-literal boundary it protects; the migrated upstream suite lives
// in no_unnecessary_template_expression_upstream_test.go.
package no_unnecessary_template_expression

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoUnnecessaryTemplateExpressionExtras(t *testing.T) {
	errorWithMessage := func() rule_tester.InvalidTestCaseError {
		return rule_tester.InvalidTestCaseError{MessageId: "noUnnecessaryTemplateExpression"}
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTemplateExpressionRule,
		nil,
		[]rule_tester.InvalidTestCase{
			// Locks in upstream startsWithNewLine(): only LF and CRLF preserve intentional trailing whitespace.
			{
				Code:   "`trailing whitespace: ${' '}\r`;",
				Output: []string{"`trailing whitespace:  \r`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			{
				Code:   "`trailing whitespace: ${' '}\u2028`;",
				Output: []string{"`trailing whitespace:  \u2028`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			{
				Code:   "`trailing whitespace: ${' '}\u2029`;",
				Output: []string{"`trailing whitespace:  \u2029`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in upstream getReportDescriptors() literal arm: numeric and bigint values use JavaScript String conversion.
			{
				Code:   "`${0o25}-${0b1010}-${0x25}-${1n}`;",
				Output: []string{"`21-10-37-1`;"},
				Errors: []rule_tester.InvalidTestCaseError{
					errorWithMessage(), errorWithMessage(), errorWithMessage(), errorWithMessage(),
				},
			},
			// Locks in upstream getReportDescriptors() escaping arm: an unescaped backtick remains template text.
			{
				Code:   "const value = `back${'`'}tick`;",
				Output: []string{"const value = `back\\`tick`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in upstream getReportDescriptors() escaping arm: `${` cannot open a nested interpolation.
			{
				Code:   "const value = `dollar${'${x}'}sign`;",
				Output: []string{"const value = `dollar\\${x}sign`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in upstream endsWithUnescapedDollarSign() adjacency arm.
			{
				Code:   "const value = ` ${'$'}{} `;",
				Output: []string{"const value = ` \\${} `;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in upstream getReportDescriptors() nested-template arm.
			{
				Code:   "const value = `use${`less`}`;",
				Output: []string{"const value = `useless`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// ---- Dimension 4: adjacent literal kinds share one template and produce non-overlapping fixes ----
			{
				Code:   "const value = `${'a'} ${true} ${/a/}`;",
				Output: []string{"const value = `a true /a/`;"},
				Errors: []rule_tester.InvalidTestCaseError{
					errorWithMessage(), errorWithMessage(), errorWithMessage(),
				},
			},
			// Locks in JavaScript RegExp stringification's canonical flag order.
			{
				Code:   "`${/a/mig}`;",
				Output: []string{"`/a/gim`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// ---- Dimension 4: template literal type interpolation ----
			{
				Code:   "type Value = `pre-${'suffix'}`;",
				Output: []string{"type Value = `pre-suffix`;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in upstream reportSingleInterpolation() weak-precedence parenthesizing arm.
			{
				Code:   "declare const value: string; `${value || ''}`.length;",
				Output: []string{"declare const value: string; (value || '').length;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in ESTree-transparent parentheses when moving a single interpolation.
			{
				Code:   "declare const s: string; `${(s)}`.length;",
				Output: []string{"declare const s: string; s.length;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			{
				Code:   "type U = 'a' | 'b'; type T = `${(U)}`;",
				Output: []string{"type U = 'a' | 'b'; type T = U;"},
				Errors: []rule_tester.InvalidTestCaseError{errorWithMessage()},
			},
			// Locks in the logical ESTree range for a parenthesized sequence expression.
			{
				Code:   "declare const s: string; `${(0, s)}`.length;",
				Output: []string{"declare const s: string; (0, s).length;"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noUnnecessaryTemplateExpression",
					Line:      1,
					Column:    28,
					EndColumn: 35,
				}},
			},
		},
	)
}

func TestNoUnnecessaryTemplateExpressionEditDemand(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		code string
	}{
		{name: "single interpolation", code: "declare const value: string; `${value}`;"},
		{name: "literal interpolation", code: "`${1}`;"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
			program, sourceFile, err := helper.CreateTestProgram(test.code, "edit-demand.ts", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			run := func(demand rule.EditDemand) rule.RuleDiagnostic {
				var diagnostics []rule.RuleDiagnostic
				linter.LintSingleFile(linter.LintSingleFileOptions{
					Program:     lintprogram.NewFromCompiler(program),
					File:        sourceFile.FileName().AsString(),
					HasTypeInfo: true,
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:     NoUnnecessaryTemplateExpressionRule.Name,
							Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners {
								return NoUnnecessaryTemplateExpressionRule.Run(ctx, nil)
							},
						}}
					},
					Consumer: rule.DiagnosticConsumer{
						Demand: demand,
						Report: func(diagnostic rule.RuleDiagnostic) {
							diagnostics = append(diagnostics, diagnostic)
						},
					},
				})
				if len(diagnostics) != 1 {
					t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(diagnostics))
				}
				return diagnostics[0]
			}

			none := run(rule.EditDemandNone)
			autofix := run(rule.EditDemandAutofix)
			suggestion := run(rule.EditDemandSuggestion)
			all := run(rule.EditDemandAll)
			withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
				diagnostic.FixesPtr = nil
				diagnostic.Suggestions = nil
				return diagnostic
			}
			for demand, diagnostic := range map[rule.EditDemand]rule.RuleDiagnostic{
				rule.EditDemandNone:       none,
				rule.EditDemandAutofix:    autofix,
				rule.EditDemandSuggestion: suggestion,
			} {
				if !reflect.DeepEqual(withoutEdits(diagnostic), withoutEdits(all)) {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
			}
			if none.FixesPtr != nil || suggestion.FixesPtr != nil {
				t.Fatal("a non-autofix demand materialized fixes")
			}
			if autofix.FixesPtr == nil || !reflect.DeepEqual(autofix.FixesPtr, all.FixesPtr) {
				t.Fatal("autofix and all-edits demands did not produce the same fix")
			}
		})
	}
}

func TestNoUnnecessaryTemplateExpressionCommentsAndNonLiterals(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTemplateExpressionRule, []rule_tester.ValidTestCase{
		{Code: "declare const a: number; declare const b: boolean; const s = `prefix-${a}-${b}-suffix`;"},
		{Code: "declare const a: number; const s = `a ${/* keep */ a} b`;"},
		{Code: "const s = `a ${/* keep */ 'x'} b`;"},
		{Code: "const s = `a ${'x' /* keep */} b`;"},
		{Code: "type T = `a ${/* keep */ 'x'} b`;"},
	}, []rule_tester.InvalidTestCase{
		{
			Code:   "const s = `a ${'x'} b`;",
			Output: []string{"const s = `a x b`;"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noUnnecessaryTemplateExpression"}},
		},
		// Multi-byte UTF-8 ECMAScript whitespace (U+3000 ideographic space, U+00A0 NBSP)
		// adjacent to a single interpolation must not split a UTF-8 rune when computing report ranges.
		{
			Code:   "const s = `${\"a\"\u3000}`;",
			Output: []string{"const s = \"a\";"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noUnnecessaryTemplateExpression"}},
		},
		{
			Code:   "const s = `${\u3000\"a\"}`;",
			Output: []string{"const s = \"a\";"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noUnnecessaryTemplateExpression"}},
		},
		{
			Code:   "const s = `${\"a\"\u00a0}`;",
			Output: []string{"const s = \"a\";"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noUnnecessaryTemplateExpression"}},
		},
		{
			Code:   "const s = `${\u00a0\"a\"}`;",
			Output: []string{"const s = \"a\";"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noUnnecessaryTemplateExpression"}},
		},
		{
			Code:   "type T = `${\"a\"\u3000}`;",
			Output: []string{"type T = \"a\";"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noUnnecessaryTemplateExpression"}},
		},
	})
}

func createLenientTestProgram(t *testing.T, code, fileName string) (*compiler.Program, *ast.SourceFile) {
	t.Helper()
	root := fixtures.GetRootDir()
	resolvedPath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{resolvedPath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	prog, err := hostfs.CreateProgramLenient(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatal(err)
	}
	rootedFile, _ := tspath.TryRootedFilePathFromAbsolute(resolvedPath)
	sourceFile := prog.GetSourceFile(rootedFile)
	if sourceFile == nil {
		t.Fatalf("missing source file %q", resolvedPath)
	}
	return prog, sourceFile
}

func TestNoUnnecessaryTemplateExpressionMalformedTemplatesNoPanic(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		code string
	}{
		{name: "unterminated single interpolation at EOF", code: "const s = `${\"\""},
		{name: "unterminated prefixed interpolation at EOF", code: "const s = `a${\"\""},
		{name: "unterminated 1-byte inner backtick", code: "const s = `a${`"},
		{name: "unterminated inner backtick with multibyte text", code: "const s = `a${`\u3000"},
		{name: "unterminated inner string literal", code: "const s = `a${\"bc"},
		{name: "unterminated template literal type at EOF", code: "type T = `${\"\""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			prog, sourceFile := createLenientTestProgram(t, tc.code, "malformed.ts")
			var diagnostics []rule.RuleDiagnostic
			linter.LintSingleFile(linter.LintSingleFileOptions{
				Program:     lintprogram.NewFromCompiler(prog),
				File:        sourceFile.FileName().AsString(),
				HasTypeInfo: true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     NoUnnecessaryTemplateExpressionRule.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return NoUnnecessaryTemplateExpressionRule.Run(ctx, nil)
						},
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) {
						diagnostics = append(diagnostics, d)
					},
				},
			})
			if len(diagnostics) != 0 {
				t.Fatalf("got %d diagnostics for malformed template %q, want 0", len(diagnostics), tc.code)
			}
		})
	}

	// Directly exercise interpolationFixes on a 1-byte unterminated NoSubstitutionTemplateLiteral.
	t.Run("interpolationFixes 1-byte inner backtick", func(t *testing.T) {
		t.Parallel()

		_, sourceFile := createLenientTestProgram(t, "const s = `a${`", "inner-backtick.ts")
		var inner *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if n == nil || inner != nil {
				return
			}
			if n.Kind == ast.KindNoSubstitutionTemplateLiteral {
				inner = n
				return
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walk(child)
				return inner != nil
			})
		}
		walk(sourceFile.AsNode())
		if inner == nil {
			t.Fatal("expected inner NoSubstitutionTemplateLiteral node")
		}
		fixes, _, ok := interpolationFixes(sourceFile, inner, false)
		if ok || fixes != nil {
			t.Fatalf("interpolationFixes = (%v, %v), want (nil, false)", fixes, ok)
		}
	})
}

func BenchmarkNoUnnecessaryTemplateExpressionHot(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("function format(a: number, b: boolean, c: string) {\n")
	for i := range 200 {
		fmt.Fprintf(&sb, "  const s%d = `prefix-${a}-${b}-${c}-%d`;\n", i, i)
	}
	sb.WriteString("  return s0;\n}\n")

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	prog, sourceFile, err := helper.CreateTestProgram(sb.String(), "bench.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	lintProg := lintprogram.NewFromCompiler(prog)
	fileName := sourceFile.FileName().AsString()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintProg,
			File:        fileName,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoUnnecessaryTemplateExpressionRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnnecessaryTemplateExpressionRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
		})
	}
}
