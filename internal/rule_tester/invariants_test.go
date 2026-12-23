package rule_tester

// cspell:ignore tparallel

import (
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestValidateDiagnosticRanges(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid ASCII, multi-byte UTF-8, BOM, and BOM-removal ranges", func(t *testing.T) {
		t.Parallel()

		// "😀" is 4 UTF-8 bytes [6, 10), "值" is 3 UTF-8 bytes [13, 16).
		code := "\uFEFFconst 😀 = 值;"
		fixes := []rule.RuleFix{
			rule.RuleFixRemoveRange(core.NewTextRange(-1, 0)),
			rule.RuleFixReplaceRange(core.NewTextRange(6, 10), "x"),
			rule.RuleFixReplaceRange(core.NewTextRange(13, 16), "y"),
		}
		suggestions := []rule.RuleSuggestion{
			{
				Message: rule.RuleMessage{Id: "rename"},
				FixesArr: []rule.RuleFix{
					rule.RuleFixReplaceRange(core.NewTextRange(6, 10), "a"),
				},
			},
		}
		diags := []rule.RuleDiagnostic{
			{
				Range:       core.NewTextRange(6, 10),
				Message:     rule.RuleMessage{Id: "emoji"},
				FixesPtr:    &fixes,
				Suggestions: &suggestions,
			},
		}
		if violations := validateDiagnosticRanges(code, diags); len(violations) != 0 {
			t.Fatalf("unexpected violations: %v", violations)
		}
	})

	t.Run("does not treat standalone invalid continuation byte as multi-byte UTF-8 split", func(t *testing.T) {
		t.Parallel()

		code := "a\x80b"
		diags := []rule.RuleDiagnostic{
			{
				Range:   core.NewTextRange(1, 2),
				Message: rule.RuleMessage{Id: "latin1"},
			},
		}
		if violations := validateDiagnosticRanges(code, diags); len(violations) != 0 {
			t.Fatalf("unexpected violations: %v", violations)
		}
	})

	t.Run("rejects out-of-bounds, inverted, and UTF-8-splitting diagnostic ranges", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name string
			code string
			rng  core.TextRange
			want string
		}{
			{
				name: "negative pos",
				code: "const a = 1;",
				rng:  core.NewTextRange(-1, 2),
				want: "negative offset",
			},
			{
				name: "inverted",
				code: "const a = 1;",
				rng:  core.NewTextRange(5, 2),
				want: "inverted",
			},
			{
				name: "past EOF",
				code: "const a = 1;",
				rng:  core.NewTextRange(0, 13),
				want: "exceeds source length",
			},
			{
				name: "past BOM-stripped EOF",
				code: "\uFEFFconst a = 1;",
				rng:  core.NewTextRange(0, 13),
				want: "exceeds source length 12",
			},
			{
				name: "splits 4-byte rune at start",
				code: "const 😀 = 1;",
				rng:  core.NewTextRange(7, 10),
				want: "range start 7 splits a multi-byte UTF-8 rune",
			},
			{
				name: "splits 4-byte rune at end",
				code: "const 😀 = 1;",
				rng:  core.NewTextRange(6, 9),
				want: "range end 9 splits a multi-byte UTF-8 rune",
			},
			{
				name: "splits 2-byte rune",
				code: "const é = 1;",
				rng:  core.NewTextRange(6, 7),
				want: "range end 7 splits a multi-byte UTF-8 rune",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				violations := validateDiagnosticRanges(tc.code, []rule.RuleDiagnostic{
					{Range: tc.rng, Message: rule.RuleMessage{Id: "bad"}},
				})
				if len(violations) == 0 || !strings.Contains(violations[0], tc.want) {
					t.Fatalf("violations = %v, want substring %q", violations, tc.want)
				}
			})
		}
	})

	t.Run("rejects invalid autofix and suggestion fix ranges and intra-list overlaps", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name         string
			code         string
			fixes        []rule.RuleFix
			asSuggestion bool
			want         string
		}{
			{
				name:  "undefined text range",
				code:  "const a = 1;",
				fixes: []rule.RuleFix{rule.RuleFixReplaceRange(core.UndefinedTextRange(), "x")},
				want:  "negative offset",
			},
			{
				name:  "pos below BOM sentinel",
				code:  "const a = 1;",
				fixes: []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(-2, 0), "x")},
				want:  "negative offset",
			},
			{
				name:  "inverted autofix range",
				code:  "const a = 1;",
				fixes: []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(4, 2), "x")},
				want:  "inverted",
			},
			{
				name:  "autofix past EOF",
				code:  "const a = 1;",
				fixes: []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(0, 99), "x")},
				want:  "exceeds source length",
			},
			{
				name:         "suggestion splits UTF-8 rune",
				code:         "const 汉字 = 1;",
				fixes:        []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(6, 7), "x")},
				asSuggestion: true,
				want:         "range end 7 splits a multi-byte UTF-8 rune",
			},
			{
				name: "overlapping autofixes in one diagnostic",
				code: "const abcd = 1;",
				fixes: []rule.RuleFix{
					rule.RuleFixReplaceRange(core.NewTextRange(6, 9), "x"),
					rule.RuleFixReplaceRange(core.NewTextRange(8, 10), "y"),
				},
				want: "overlapping fix ranges [6, 9) and [8, 10)",
			},
			{
				name: "overlapping fixes in one suggestion",
				code: "const abcd = 1;",
				fixes: []rule.RuleFix{
					rule.RuleFixReplaceRange(core.NewTextRange(6, 10), "x"),
					rule.RuleFixReplaceRange(core.NewTextRange(7, 9), "y"),
				},
				asSuggestion: true,
				want:         "overlapping fix ranges [6, 10) and [7, 9)",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				diag := rule.RuleDiagnostic{
					Range:   core.NewTextRange(0, 5),
					Message: rule.RuleMessage{Id: "bad"},
				}
				if tc.asSuggestion {
					suggestions := []rule.RuleSuggestion{{
						Message:  rule.RuleMessage{Id: "fix"},
						FixesArr: tc.fixes,
					}}
					diag.Suggestions = &suggestions
				} else {
					fixes := tc.fixes
					diag.FixesPtr = &fixes
				}
				violations := validateDiagnosticRanges(tc.code, []rule.RuleDiagnostic{diag})
				if len(violations) == 0 || !strings.Contains(violations[0], tc.want) {
					t.Fatalf("violations = %v, want substring %q", violations, tc.want)
				}
			})
		}
	})
}

func TestValidateReparseOutput(t *testing.T) {
	t.Parallel()

	parse := func(fileName string, code string, scriptKind core.ScriptKind) *ast.SourceFile {
		abs := "/" + fileName
		return parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePathFromAbsolute(abs),
			PathKey:  tspath.PathKey(abs),
		}, code, scriptKind)
	}

	t.Run("accepts clean outputs across TS, TSX, JS, JSX, MTS, CTS, and BOM", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			fileName   string
			scriptKind core.ScriptKind
			input      string
			output     string
		}{
			{"a.ts", core.ScriptKindTS, "const x: number = 1;", "const x: string = '1';"},
			{"a.tsx", core.ScriptKindTSX, "const el = <div />;", "const el = <span />;"},
			{"a.js", core.ScriptKindJS, "new __filename.constructor('x');", "new (import.meta.filename).constructor('x');"},
			{"a.jsx", core.ScriptKindJSX, "const el = <div />;", "const el = <span />;"},
			{"a.mts", core.ScriptKindTS, "export const a: number = 1;", "export const a: bigint = 1n;"},
			{"a.cts", core.ScriptKindTS, "export = 1;", "export = 2;"},
			{"bom.ts", core.ScriptKindTS, "const x = 1;", "\uFEFFconst x = 2;"},
		}
		for _, tc := range cases {
			t.Run(tc.fileName, func(t *testing.T) {
				t.Parallel()
				sf := parse(tc.fileName, tc.input, tc.scriptKind)
				if msg := validateReparseOutput("test output", tc.output, sf); msg != "" {
					t.Fatalf("unexpected re-parse failure:\n%s", msg)
				}
			})
		}
	})

	t.Run("rejects invalid syntax in TS, JS, JSX, and TSX outputs", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name       string
			fileName   string
			scriptKind core.ScriptKind
			input      string
			output     string
			want       string
		}{
			{
				name:       "duplicate type modifier in TS",
				fileName:   "a.ts",
				scriptKind: core.ScriptKindTS,
				input:      "import type {Bar} from 'Foo';",
				output:     "import   type Foo, {type type Bar} from 'Foo';",
				want:       "TypeScript(TS1005)",
			},
			{
				name:       "CJS colon alias in ESM import",
				fileName:   "a.ts",
				scriptKind: core.ScriptKindTS,
				input:      "const {describe: context} = require('@jest/globals');",
				output:     "import { describe: context } from '@jest/globals';",
				want:       "TypeScript(TS1005)",
			},
			{
				name:       "unparenthesized new import.meta in JS",
				fileName:   "a.js",
				scriptKind: core.ScriptKindJS,
				input:      "new __filename.constructor('text');",
				output:     "new import.meta.filename.constructor('text');",
				want:       "TypeScript(TS1109)",
			},
			{
				name:       "TS type annotation injected into JS file",
				fileName:   "a.js",
				scriptKind: core.ScriptKindJS,
				input:      "const x = 1;",
				output:     "const x: number = 1;",
				want:       "TypeScript(TS8010)",
			},
			{
				name:       "broken JSX tag in TSX file",
				fileName:   "a.tsx",
				scriptKind: core.ScriptKindTSX,
				input:      "const el = <div />;",
				output:     "const el = <div></span>;",
				want:       "produced invalid syntax",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sf := parse(tc.fileName, tc.input, tc.scriptKind)
				msg := validateReparseOutput("Output", tc.output, sf)
				if !strings.Contains(msg, tc.want) {
					t.Fatalf("validateReparseOutput() = %q, want substring %q", msg, tc.want)
				}
			})
		}
	})

	t.Run("skips re-parse when original input already has parse diagnostics", func(t *testing.T) {
		t.Parallel()

		brokenInput := parse("broken.ts", "const x = ;", core.ScriptKindTS)
		if len(collectSourceFileSyntaxDiagnostics(brokenInput)) == 0 {
			t.Fatal("expected brokenInput to have parse diagnostics")
		}
		if msg := validateReparseOutput("Output", "const y = ;", brokenInput); msg != "" {
			t.Fatalf("expected syntax-recovery input to skip re-parse, got:\n%s", msg)
		}
	})

	t.Run("truncates large offending outputs safely around first error line", func(t *testing.T) {
		t.Parallel()

		var lines []string
		for range 30 {
			lines = append(lines, "const ok = 1;")
		}
		lines[15] = "const broken = " + strings.Repeat("😀", 80) + " ; ; ; +"
		largeOutput := strings.Join(lines, "\n")

		sf := parse("large.ts", "const x = 1;", core.ScriptKindTS)
		msg := validateReparseOutput("Autofix pass 1 output", largeOutput, sf)
		if !strings.Contains(msg, "produced invalid syntax:") || !strings.Contains(msg, "...") {
			t.Fatalf("expected truncated snippet, got:\n%s", msg)
		}
	})
}

func TestValidateEditDemandAndDeterminism(t *testing.T) {
	t.Parallel()

	fixA := []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(0, 3), "let")}
	fixB := []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(0, 3), "const")}
	suggestionsA := []rule.RuleSuggestion{{
		Message:  rule.RuleMessage{Id: "s1", Description: "use let"},
		FixesArr: fixA,
	}}
	suggestionsB := []rule.RuleSuggestion{{
		Message:  rule.RuleMessage{Id: "s1", Description: "use const"},
		FixesArr: fixB,
	}}

	baseAll := []rule.RuleDiagnostic{{
		RuleName:    "test",
		Range:       core.NewTextRange(0, 3),
		Message:     rule.RuleMessage{Id: "noVar", Description: "avoid var", Data: map[string]string{"name": "x"}},
		FixesPtr:    &fixA,
		Suggestions: &suggestionsA,
		Severity:    rule.SeverityError,
	}}
	baseNone := []rule.RuleDiagnostic{{
		RuleName: "test",
		Range:    core.NewTextRange(0, 3),
		Message:  rule.RuleMessage{Id: "noVar", Description: "avoid var", Data: map[string]string{"name": "x"}},
		Severity: rule.SeverityError,
	}}

	if violations := validateEditDemandInvariance(baseAll, baseNone); len(violations) != 0 {
		t.Fatalf("unexpected EditDemand violations: %v", violations)
	}
	if violations := validateDeterminism(baseAll, baseAll); len(violations) != 0 {
		t.Fatalf("unexpected Determinism violations: %v", violations)
	}

	// Leaking edits under EditDemandNone must fail.
	if violations := validateEditDemandInvariance(baseAll, baseAll); len(violations) != 2 {
		t.Fatalf("expected 2 edit-leak violations, got %v", violations)
	}

	// Differing diagnostic count or metadata under EditDemandNone must fail.
	if violations := validateEditDemandInvariance(baseAll, nil); len(violations) == 0 || !strings.Contains(violations[0], "reported 1 diagnostic(s) but EditDemandNone reported 0") {
		t.Fatalf("expected count mismatch violation, got %v", violations)
	}
	differentRange := []rule.RuleDiagnostic{baseNone[0]}
	differentRange[0].Range = core.NewTextRange(0, 4)
	if violations := validateEditDemandInvariance(baseAll, differentRange); len(violations) == 0 || !strings.Contains(violations[0], "range mismatch") {
		t.Fatalf("expected range mismatch violation, got %v", violations)
	}

	// Differing autofix or suggestion edits between runs must fail determinism.
	differentEdits := []rule.RuleDiagnostic{baseAll[0]}
	differentEdits[0].FixesPtr = &fixB
	differentEdits[0].Suggestions = &suggestionsB
	violations := validateDeterminism(baseAll, differentEdits)
	if len(violations) < 2 {
		t.Fatalf("expected autofix and suggestion determinism violations, got %v", violations)
	}
}

// TestRunRuleTesterEnforcesInvariants verifies end-to-end that RunRuleTester
// fails the test binary when a rule violates any of the 4 hard invariants.
func TestRunRuleTesterEnforcesInvariants(t *testing.T) {
	t.Parallel()

	cases := []struct {
		mode string
		want string
	}{
		{mode: "utf8-split-fix", want: "splits a multi-byte UTF-8 rune"},
		{mode: "overlapping-fix", want: "overlapping fix ranges"},
		{mode: "invalid-autofix-syntax", want: "Autofix pass 1 output produced invalid syntax"},
		{mode: "invalid-suggestion-syntax-js", want: "Suggestion 0 (badSuggest) of diagnostic 0 (bad) output produced invalid syntax"},
		{mode: "edit-demand-mismatch", want: "EditDemand invariance violated"},
		{mode: "edit-demand-mismatch-valid", want: "EditDemand invariance violated"},
		{mode: "nondeterministic-fix", want: "Determinism invariant violated"},
	}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestRunRuleTesterInvariantSubprocess$")
			cmd.Env = append(os.Environ(), "RSLINT_TEST_INVARIANT_MODE="+tc.mode)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected RunRuleTester to fail for mode %q, but it succeeded:\n%s", tc.mode, output)
			}
			if !strings.Contains(string(output), tc.want) {
				t.Fatalf("mode %q failed without expected message %q:\n%s", tc.mode, tc.want, output)
			}
		})
	}
}

//nolint:tparallel // RunRuleTester calls t.Parallel; calling it here would panic.
func TestRunRuleTesterInvariantSubprocess(t *testing.T) {
	mode := os.Getenv("RSLINT_TEST_INVARIANT_MODE")
	if mode == "" {
		t.Skip("only runs in the invariant enforcement subprocess")
	}

	var calls atomic.Int32
	var probe rule.Rule
	var valid []ValidTestCase
	var invalid []InvalidTestCase

	switch mode {
	case "utf8-split-fix":
		probe = rule.Rule{
			Name: "utf8-split-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindStringLiteral: func(node *ast.Node) {
						// Split inside the 4-byte emoji literal.
						pos := node.Pos() + 2
						ctx.ReportNodeWithFixes(node, rule.RuleMessage{Id: "bad", Description: "bad"},
							rule.RuleFixReplaceRange(core.NewTextRange(pos, pos+1), "x"))
					},
				}
			},
		}
		invalid = []InvalidTestCase{{
			Code:   `const s = "😀";`,
			Errors: []InvalidTestCaseError{{MessageId: "bad"}},
		}}

	case "overlapping-fix":
		probe = rule.Rule{
			Name: "overlap-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						ctx.ReportNodeWithFixes(node, rule.RuleMessage{Id: "bad", Description: "bad"},
							rule.RuleFixReplaceRange(core.NewTextRange(6, 9), "x"),
							rule.RuleFixReplaceRange(core.NewTextRange(8, 10), "y"))
					},
				}
			},
		}
		invalid = []InvalidTestCase{{
			Code:   `const abcd = 1;`,
			Errors: []InvalidTestCaseError{{MessageId: "bad"}},
		}}

	case "invalid-autofix-syntax":
		probe = rule.Rule{
			Name: "bad-autofix-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						ctx.ReportNodeWithFixes(node, rule.RuleMessage{Id: "bad", Description: "bad"},
							rule.RuleFixReplace(ctx.SourceFile, node, "const = ="))
					},
				}
			},
		}
		invalid = []InvalidTestCase{{
			Code:   `const a = 1;`,
			Output: []string{`const const = = = 1;`},
			Errors: []InvalidTestCaseError{{MessageId: "bad"}},
		}}

	case "invalid-suggestion-syntax-js":
		probe = rule.Rule{
			Name: "bad-suggestion-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "foo" {
							return
						}
						ctx.ReportNodeWithSuggestions(node, rule.RuleMessage{Id: "bad", Description: "bad"},
							rule.RuleSuggestion{
								Message:  rule.RuleMessage{Id: "badSuggest", Description: "inject TS syntax into JS"},
								FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, "foo: number")},
							})
					},
				}
			},
		}
		invalid = []InvalidTestCase{{
			FileName: "bad.js",
			TSConfig: "tsconfig.allow-js.json",
			Code:     `const foo = 1;`,
			Errors: []InvalidTestCaseError{{
				MessageId: "bad",
				Suggestions: []InvalidTestCaseSuggestion{{
					MessageId: "badSuggest",
					Output:    `const foo: number = 1;`,
				}},
			}},
		}}

	case "edit-demand-mismatch":
		probe = rule.Rule{
			Name: "demand-mismatch-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if !ctx.WantsEdits() {
							return
						}
						ctx.ReportNode(node, rule.RuleMessage{Id: "bad", Description: "bad"})
					},
				}
			},
		}
		invalid = []InvalidTestCase{{
			Code:   `const a = 1;`,
			Errors: []InvalidTestCaseError{{MessageId: "bad"}},
		}}

	case "edit-demand-mismatch-valid":
		probe = rule.Rule{
			Name: "demand-mismatch-valid-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if ctx.WantsEdits() {
							return
						}
						ctx.ReportNode(node, rule.RuleMessage{Id: "bad", Description: "bad"})
					},
				}
			},
		}
		valid = []ValidTestCase{{
			Code: `const a = 1;`,
		}}

	case "nondeterministic-fix":
		probe = rule.Rule{
			Name: "nondeterministic-probe",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "foo" {
							return
						}
						ctx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{Id: "bad", Description: "bad"}, func() []rule.RuleFix {
							n := calls.Add(1)
							if n%2 == 1 {
								return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, "bar")}
							}
							return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, "baz")}
						})
					},
				}
			},
		}
		invalid = []InvalidTestCase{{
			Code:   `const foo = 1;`,
			Output: []string{`const bar = 1;`},
			Errors: []InvalidTestCaseError{{MessageId: "bad"}},
		}}

	default:
		t.Fatalf("unexpected invariant mode %q", mode)
	}

	RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &probe, valid, invalid)
}
