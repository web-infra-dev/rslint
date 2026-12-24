// cspell:ignore DDEF
package no_misleading_character_class

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoMisleadingCharacterClassExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisleadingCharacterClassRule, []rule_tester.ValidTestCase{
		// Evaluating the computed method first must not hide the array mutation.
		{Code: `const method = ["reverse"];
const patterns = ["[👍]", "a"];
RegExp(method[0]);
patterns[method[0]]();
RegExp(patterns[0]);`},
		// Parameter property shadows the global RegExp binding inside the constructor.
		{Code: `export class C { constructor(private RegExp: any) { new RegExp("[👍]"); } }`},
		{Code: `export class C { constructor(private globalThis: any) { new globalThis.RegExp("[👍]"); } }`},
		// JS line-continuation surrogate pair and regex-escaped pair are valid under `u`.
		{Code: "const p = \"[\\uD83D\\\n\\uDC4D]\"; new RegExp(p, \"u\");"},
		{Code: `const p = "[\\uD83D\\uDC4D]"; new RegExp(p, "u");`},
	}, []rule_tester.InvalidTestCase{
		// Non-instantiated namespace declarations create lexical variables in
		// @typescript-eslint/scope-manager, so aliases assigned to them are tracked.
		{
			Code: `/* global foo */ export {}; namespace foo {} foo = RegExp; new foo("[👍]");`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/* global foo */ export {}; namespace foo {} foo = RegExp; new foo("[👍]", "u");`,
				}},
			}},
		},
		// Converging/multi-write aliases preserve upstream ReferenceTracker multiplicity.
		{
			Code: `let r = RegExp; r = RegExp; new r("[👍]");`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `let r = RegExp; r = RegExp; new r("[👍]", "u");`,
					}},
				},
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `let r = RegExp; r = RegExp; new r("[👍]", "u");`,
					}},
				},
			},
		},
		{
			Code: `let r = RegExp; r = RegExp; new r(/[👍]/, "");`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `let r = RegExp; r = RegExp; new r(/[👍]/, "u");`,
					}},
				},
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `let r = RegExp; r = RegExp; new r(/[👍]/, "u");`,
					}},
				},
			},
		},
		// Single-argument regex literal delegates to the literal listener (1 report).
		{
			Code: `let r = RegExp; r = RegExp; new r(/[👍]/);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `let r = RegExp; r = RegExp; new r(/[👍]/u);`,
				}},
			}},
		},
		// Parameter property defaults resolve to the constructor's local parameter symbol.
		{
			Code: `export class C { constructor(private r = RegExp) { new r("[👍]"); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `export class C { constructor(private r = RegExp) { new r("[👍]", "u"); } }`,
				}},
			}},
		},
		{
			Code: `export class C { constructor(private readonly scope: typeof globalThis = globalThis) { new scope.RegExp("[👍]"); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `export class C { constructor(private readonly scope: typeof globalThis = globalThis) { new scope.RegExp("[👍]", "u"); } }`,
				}},
			}},
		},
		// Identifier argument reports on the RegExp call argument node (matching ESLint),
		// not on the variable declaration's string literal.
		{
			Code: "const pattern = \"[👍]\";\nnew RegExp(pattern);",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      2,
				Column:    12,
				EndLine:   2,
				EndColumn: 19,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    "const pattern = \"[👍]\";\nnew RegExp(pattern, \"u\");",
				}},
			}},
		},
		// WTF-8 lone high surrogate followed by regex-escaped low surrogate in an
		// identifier binding must still be detected as surrogatePairWithoutUFlag.
		{
			Code: `const p = "[\uD83D\\uDC4D]"; new RegExp(p);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    41,
				EndLine:   1,
				EndColumn: 42,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `const p = "[\uD83D\\uDC4D]"; new RegExp(p, "u");`,
				}},
			}},
		},
		// Under `u`/`v` mode, raw high surrogate + regex-escaped low surrogate
		// stay separate, matching ESLint's surrogatePairWithoutUFlag report,
		// and must not suggest adding a duplicate `u` flag.
		{
			Code: `const p = "[\uD83C\\uDDEF\uD83C\\uDDF5]"; new RegExp(p, "u");`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    54,
				EndLine:   1,
				EndColumn: 55,
			}},
		},
		{
			Code: `const p = "[\uD83C\\uDDEF\uD83C\\uDDF5]"; new RegExp(p, "v");`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    54,
				EndLine:   1,
				EndColumn: 55,
			}},
		},
		// Multiple surrogate pairs in a single regex literal or RegExp call share
		// one lazy u-flag validity check across all emitted diagnostics.
		{
			Code: `/[👍👎🚀]/`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `/[👍👎🚀]/u`,
					}},
				},
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `/[👍👎🚀]/u`,
					}},
				},
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `/[👍👎🚀]/u`,
					}},
				},
			},
		},
		{
			Code: `new RegExp("[👍👎🚀]")`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `new RegExp("[👍👎🚀]", "u")`,
					}},
				},
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `new RegExp("[👍👎🚀]", "u")`,
					}},
				},
				{
					MessageId: "surrogatePairWithoutUFlag",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "suggestUnicodeFlag",
						Output:    `new RegExp("[👍👎🚀]", "u")`,
					}},
				},
			},
		},
		// Multi-pair patterns that become invalid under `u` (identity escape or
		// quantified lookahead) suppress suggestions on every emitted diagnostic.
		{
			Code: `/\a[👍👎🚀]/`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "surrogatePairWithoutUFlag"},
				{MessageId: "surrogatePairWithoutUFlag"},
				{MessageId: "surrogatePairWithoutUFlag"},
			},
		},
		{
			Code: `new RegExp("[👍👎🚀](?=a)*")`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "surrogatePairWithoutUFlag"},
				{MessageId: "surrogatePairWithoutUFlag"},
				{MessageId: "surrogatePairWithoutUFlag"},
			},
		},
		// JS line-continuation splitting raw surrogates combines into astral regional
		// indicators under `u` mode, triggering regionalIndicatorSymbol.
		{
			Code: "const p = \"[\\uD83C\\\n\\uDDEF\\uD83C\\\n\\uDDF5]\"; new RegExp(p, \"u\");",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "regionalIndicatorSymbol",
				Line:      3,
				Column:    22,
				EndLine:   3,
				EndColumn: 23,
			}},
		},
	})
}

func TestNoMisleadingCharacterClassCrossFile(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	fileA := tspath.ResolvePath(rootDir.Dir, "pattern_def.ts")
	fileB := tspath.ResolvePath(rootDir.Dir, "pattern_use.ts")
	padding := strings.Repeat("// padding comment so pattern_def.ts offsets exceed pattern_use.ts\n", 8)
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		fileA: padding + `const CROSS_PATTERN = "[👍]";
let CROSS_LET_PATTERN = "[👍]";
CROSS_LET_PATTERN = "safe";`,
		fileB: `new RegExp(CROSS_PATTERN);
new RegExp(CROSS_LET_PATTERN);`,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)
	sourceB := typed.GetSourceFile(fileB).Text()

	var diagnostics []rule.RuleDiagnostic
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: typed,
		Files:   []string{fileB},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoMisleadingCharacterClassRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoMisleadingCharacterClassRule.Run(ctx, nil)
				},
			}}
		},
		OnDiagnostic: func(d rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, d)
		},
	})

	if len(diagnostics) != 1 {
		t.Fatalf("got %d diagnostics, want 1: %+v", len(diagnostics), diagnostics)
	}
	d := diagnostics[0]
	if d.Message.Id != "surrogatePairWithoutUFlag" {
		t.Fatalf("messageId = %q, want surrogatePairWithoutUFlag", d.Message.Id)
	}
	gotSpan := sourceB[d.Range.Pos():d.Range.End()]
	if gotSpan != "CROSS_PATTERN" {
		t.Fatalf("diagnostic span = %q, want %q", gotSpan, "CROSS_PATTERN")
	}
	if d.Suggestions == nil || len(*d.Suggestions) != 1 {
		t.Fatalf("suggestions = %+v, want 1 suggestUnicodeFlag suggestion", d.Suggestions)
	}

	t.Run("write through foreign alias invalidates local array", func(t *testing.T) {
		aliasA := tspath.ResolvePath(rootDir.Dir, "alias_a.ts")
		aliasB := tspath.ResolvePath(rootDir.Dir, "alias_b.ts")
		aliasFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			aliasA: `const patterns = ["[👍]"];
function build() {
  alias[0] = "safe";
  return new RegExp(patterns[slot]);
}
`,
			aliasB: `const alias = patterns;
const slot = 0;
build();
`,
		})
		aliasProg, err := hostfs.CreateProgram(true, aliasFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, aliasFS))
		if err != nil {
			t.Fatal(err)
		}
		var aliasDiags []rule.RuleDiagnostic
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: lintprogram.NewFromCompiler(aliasProg),
			Files:   []string{aliasA},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoMisleadingCharacterClassRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoMisleadingCharacterClassRule.Run(ctx, nil)
					},
				}}
			},
			OnDiagnostic: func(d rule.RuleDiagnostic) {
				aliasDiags = append(aliasDiags, d)
			},
		})
		if len(aliasDiags) != 0 {
			t.Fatalf("got %d diagnostics for array mutated via foreign alias, want 0: %+v", len(aliasDiags), aliasDiags)
		}
	})
}

func TestSourceMayUseDeclaredRegExp(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		code    string
		globals map[string]rule.GlobalAccess
		want    bool
	}{
		{name: "ordinary calls", code: `fn(); other();`},
		{name: "undeclared global object", code: `const value = global; fn();`},
		{name: "declared global object", code: `const value = global; fn();`, globals: map[string]rule.GlobalAccess{"global": rule.GlobalAccessReadonly}, want: true},
		{name: "disabled constructor", code: `RegExp("x")`, globals: map[string]rule.GlobalAccess{"RegExp": rule.GlobalAccessOff}},
		{name: "direct constructor", code: `RegExp("x")`, want: true},
		{name: "escaped constructor identifier", code: `R\u0065gExp("x")`, want: true},
		{name: "computed global member", code: `globalThis["RegExp"]("x")`, want: true},
		{name: "global property with disabled constructor", code: `globalThis.RegExp("x")`, globals: map[string]rule.GlobalAccess{"RegExp": rule.GlobalAccessOff}, want: true},
		{name: "folded computed global member", code: `globalThis["Reg" + "Exp"]("x")`, want: true},
		{name: "escaped computed global member", code: `globalThis["\u0052egExp"]("x")`, want: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/source-gate.ts",
				PathKey:  "/source-gate.ts",
			}, testCase.code, core.ScriptKindTS)
			ctx := rule.RuleContext{
				SourceFile: sourceFile,
				Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, testCase.globals, nil, nil),
			}
			if got := sourceMayUseDeclaredRegExp(ctx); got != testCase.want {
				t.Fatalf("sourceMayUseDeclaredRegExp(%q) = %v, want %v", testCase.code, got, testCase.want)
			}
		})
	}
}

func TestUFlagValidityCheckCachesLazilyAcrossMatches(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/u-flag-cache.ts",
		PathKey:  "/u-flag-cache.ts",
	}, `/[👍👎]/`, core.ScriptKindTS)
	makeFixes := func() []rule.RuleFix {
		return []rule.RuleFix{{Range: core.NewTextRange(len(sourceFile.Text()), len(sourceFile.Text())), Text: "u"}}
	}
	match := foundMatch{kind: "surrogatePairWithoutUFlag", srcStart: 2, srcEnd: 6}

	// EditDemandNone must never trigger u-flag validation.
	noDemandCheck := uFlagValidityCheck{pattern: `[👍👎]`}
	var noDemandDiags []rule.RuleDiagnostic
	noDemandCtx := (rule.RuleContext{SourceFile: sourceFile}).WithDiagnosticConsumer(
		NoMisleadingCharacterClassRule.Name,
		rule.SeverityError,
		rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) { noDemandDiags = append(noDemandDiags, d) },
		},
	)
	emitMatch(noDemandCtx, match, &noDemandCheck, makeFixes)
	if noDemandCheck.checked {
		t.Fatal("EditDemandNone unexpectedly evaluated patternValidWithUFlag")
	}
	if len(noDemandDiags) != 1 || noDemandDiags[0].Suggestions != nil {
		t.Fatalf("EditDemandNone diagnostics = %+v, want 1 diagnostic with no suggestions", noDemandDiags)
	}

	// Valid outcome is cached after the first suggestion builder call.
	validCheck := uFlagValidityCheck{pattern: `[👍👎]`}
	var validDiags []rule.RuleDiagnostic
	validCtx := (rule.RuleContext{SourceFile: sourceFile}).WithDiagnosticConsumer(
		NoMisleadingCharacterClassRule.Name,
		rule.SeverityError,
		rule.DiagnosticConsumer{
			Demand: rule.EditDemandSuggestion,
			Report: func(d rule.RuleDiagnostic) { validDiags = append(validDiags, d) },
		},
	)
	emitMatch(validCtx, match, &validCheck, makeFixes)
	if !validCheck.checked || !validCheck.valid {
		t.Fatalf("after first valid emit: checked=%v valid=%v, want true/true", validCheck.checked, validCheck.valid)
	}
	// Mutating pattern proves subsequent emits reuse the cached true result
	// without re-running esregexp.Validate.
	validCheck.pattern = `[unclosed`
	emitMatch(validCtx, match, &validCheck, makeFixes)
	if len(validDiags) != 2 || validDiags[0].Suggestions == nil || validDiags[1].Suggestions == nil {
		t.Fatalf("valid multi-emit suggestions missing: %+v", validDiags)
	}

	// Invalid outcome is also cached after the first suggestion builder call.
	invalidCheck := uFlagValidityCheck{pattern: `[👍👎](?=a)*`}
	var invalidDiags []rule.RuleDiagnostic
	invalidCtx := (rule.RuleContext{SourceFile: sourceFile}).WithDiagnosticConsumer(
		NoMisleadingCharacterClassRule.Name,
		rule.SeverityError,
		rule.DiagnosticConsumer{
			Demand: rule.EditDemandSuggestion,
			Report: func(d rule.RuleDiagnostic) { invalidDiags = append(invalidDiags, d) },
		},
	)
	emitMatch(invalidCtx, match, &invalidCheck, makeFixes)
	if !invalidCheck.checked || invalidCheck.valid {
		t.Fatalf("after first invalid emit: checked=%v valid=%v, want true/false", invalidCheck.checked, invalidCheck.valid)
	}
	invalidCheck.pattern = `[👍👎]`
	emitMatch(invalidCtx, match, &invalidCheck, makeFixes)
	if len(invalidDiags) != 2 || invalidDiags[0].Suggestions != nil || invalidDiags[1].Suggestions != nil {
		t.Fatalf("invalid multi-emit unexpectedly attached suggestions: %+v", invalidDiags)
	}
}
