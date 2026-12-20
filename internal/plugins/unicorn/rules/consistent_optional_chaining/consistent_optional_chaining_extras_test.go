package consistent_optional_chaining_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/consistent_optional_chaining"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestConsistentOptionalChainingExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Non-logical and nullish-coalescing operators.
		{FileName: "case.js", Code: `foo?.bar ?? foo?.baz;`},
		{FileName: "case.js", Code: `foo.bar ?? foo?.baz;`},
		{FileName: "case.js", Code: `foo?.bar === foo.baz;`},
		{FileName: "case.js", Code: `foo?.bar + foo.baz;`},

		// Truthiness guards without member access on both sides.
		{FileName: "case.js", Code: `foo && foo?.bar;`},
		{FileName: "case.js", Code: `foo || foo?.bar;`},
		{FileName: "case.js", Code: `foo?.bar || foo;`},

		// Unsupported member bases (calls, constructors, literals, meta properties, non-member expressions).
		{FileName: "case.js", Code: `foo()?.bar || foo().baz;`},
		{FileName: "case.js", Code: `new Foo()?.bar || new Foo().baz;`},
		{FileName: "case.js", Code: `null?.bar || null.baz;`},
		{FileName: "case.js", Code: `'abc'?.length || 'abc'.length;`},
		{FileName: "case.js", Code: `import.meta?.url || import.meta.href;`},
		{FileName: "case.js", Code: `import.meta.env?.MODE || import.meta.env.DEV;`},
		{FileName: "case.js", Code: `function f() { return new.target?.name || new.target.length; }`},
		{FileName: "case.js", Code: `(a || b)?.bar || (a || b).baz;`},
		{FileName: "case.js", Code: `foo[bar()]?.baz || foo[bar()].qux;`},

		// Distinct bases or distinct dynamic/private keys.
		{FileName: "case.js", Code: `foo[a]?.bar || foo[b].baz;`},
		{FileName: "case.js", Code: `foo.a?.bar || foo.b.baz;`},
		{FileName: "case.js", Code: `foo?.bar && foo?.baz.qux;`},
		{FileName: "case.js", Code: `foo.bar && foo?.bar?.baz;`},
		{FileName: "case.js", Code: `class C { #a; m(foo) { return foo.#a?.b || foo['#a'].c; } }`},
		{FileName: "case.js", Code: `class C { #a; m(foo) { return foo['#a']?.b || foo.#a.c; } }`},
		{FileName: "case.js", Code: `foo[undefined]?.a || foo['undefined'].b;`},

		// Private identifiers on the right-hand side cannot receive `?.` in TypeScript (`TS18030`).
		{FileName: "case.js", Code: `class C { #baz; m(foo) { return foo?.bar || foo.#baz; } }`},
		{FileName: "file.ts", Code: `class C { #baz = 1; bar?: number; m(foo: C | null) { return foo?.bar || foo.#baz; } }`},
		{FileName: "case.js", Code: `class C { #baz; m(foo) { return foo.bar?.a || foo.bar.#baz; } }`},

		// Matching optionality on the outermost access even when inner chain optionality differs.
		{FileName: "case.js", Code: `foo?.bar.baz || foo.bar.qux;`},
		{FileName: "case.js", Code: `foo?.bar?.baz || foo.bar?.qux;`},
		{FileName: "case.js", Code: `foo.bar?.baz && foo.bar.qux;`},

		// Call expressions on either side are not direct member accesses.
		{FileName: "case.js", Code: `foo.bar?.() || foo.baz;`},
		{FileName: "case.js", Code: `foo?.bar && foo?.baz();`},
		{FileName: "file.ts", Code: `(foo?.bar() as Foo) || foo.baz;`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Inner optionality differs while outermost optionality mismatches.
		{
			FileName: "case.js",
			Code:     `foo?.bar.baz || foo.bar?.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo?.bar.baz || foo.bar.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar?.baz || foo.bar.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    18,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar?.baz || foo.bar?.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar.baz && foo.bar?.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo?.bar.baz && foo.bar.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(foo?.bar).baz || foo.bar?.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    19,
				EndLine:   1,
				EndColumn: 31,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(foo?.bar).baz || foo.bar.qux;`,
				}},
			}},
		},

		// Mixed dot and computed access on left vs right.
		{
			FileName: "case.js",
			Code:     `foo.bar && foo?.['baz'];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 24,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar && foo['baz'];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.['bar'] || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 24,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.['bar'] || foo?.baz;`,
				}},
			}},
		},

		// Equivalent static computed keys in the shared base.
		{
			FileName: "case.js",
			Code:     `foo['bar']?.a || foo.bar.b;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    18,
				EndLine:   1,
				EndColumn: 27,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo['bar']?.a || foo.bar?.b;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     "foo[`bar`]?.a || foo['b' + 'ar'].b;",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    18,
				EndLine:   1,
				EndColumn: 35,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    "foo[`bar`]?.a || foo['b' + 'ar']?.b;",
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[0x10]?.a || foo[16].b;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 26,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo[0x10]?.a || foo[16]?.b;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `class Foo extends Bar { m() { return super[key]?.a || super[key].b; } }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    55,
				EndLine:   1,
				EndColumn: 67,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `class Foo extends Bar { m() { return super[key]?.a || super[key]?.b; } }`,
				}},
			}},
		},

		// Private identifiers inside the shared base.
		{
			FileName: "case.js",
			Code:     `class C { #a; m(foo) { return foo.#a?.b || foo.#a.c; } }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    44,
				EndLine:   1,
				EndColumn: 52,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `class C { #a; m(foo) { return foo.#a?.b || foo.#a?.c; } }`,
				}},
			}},
		},

		// Parenthesized and nested bracket keys in computed member access.
		{
			FileName: "case.js",
			Code:     `foo?.[bar] || foo[(baz)];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 25,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.[bar] || foo?.[(baz)];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.[bar] || foo[[0][0]];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 26,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.[bar] || foo?.[[0][0]];`,
				}},
			}},
		},

		// Comments inside vs outside the member access operator span.
		{
			FileName: "case.js",
			Code:     `foo?.bar || foo. /* comment */ baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 35,
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo.bar && foo?. /* comment */ baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 35,
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[bar] && foo?. /* comment */ [baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 38,
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[bar] && foo /* comment */ ?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 38,
			}},
		},
		{
			FileName: "case.js",
			Code:     "foo?.bar || foo // comment\n  .baz;",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   2,
				EndColumn: 7,
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[bar] && foo?.[/* comment */ baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 37,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo[bar] && foo[/* comment */ baz];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || (foo /* comment */).baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 36,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || (foo /* comment */)?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     "foo?.bar || foo\n  .baz;",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   2,
				EndColumn: 7,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || foo?.baz;`,
				}},
			}},
		},

		// TypeScript wrappers on right-hand side and bases (`as`, `satisfies`, `!`, `<T>`, instantiation).
		{
			FileName: "file.ts",
			Code:     `foo?.bar || (foo as Foo).baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || (foo as Foo)?.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo?.bar || foo!.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 21,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || foo!?.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo?.bar || (<Foo>foo).baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 27,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || (<Foo>foo)?.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo?.bar || (foo.baz as Foo);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 21,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || (foo?.baz as Foo);`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo?.bar || foo.baz!;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 20,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || foo?.baz!;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `(foo<number>).bar || foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    22,
				EndLine:   1,
				EndColumn: 30,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(foo<number>).bar || foo.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo?.bar<number> || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    21,
				EndLine:   1,
				EndColumn: 28,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar<number> || foo?.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo['bar' as const]?.a || foo.bar.b;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    27,
				EndLine:   1,
				EndColumn: 36,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo['bar' as const]?.a || foo.bar?.b;`,
				}},
			}},
		},

		// JavaScript JSDoc casts.
		{
			FileName: "case.js",
			Code:     `/** @type {Foo} */ (foo)?.bar || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    34,
				EndLine:   1,
				EndColumn: 41,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `/** @type {Foo} */ (foo)?.bar || foo?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || /** @type {Foo} */ (foo).baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    32,
				EndLine:   1,
				EndColumn: 41,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || /** @type {Foo} */ (foo)?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || /** @type {Foo} */ (foo.baz);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    33,
				EndLine:   1,
				EndColumn: 40,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || /** @type {Foo} */ (foo?.baz);`,
				}},
			}},
		},

		// Multi-byte / surrogate-pair UTF-16 span and edit byte offset accuracy.
		{
			FileName: "case.js",
			Code:     `foo['😀']?.bar || foo['😀'].baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    19,
				EndLine:   1,
				EndColumn: 32,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo['😀']?.bar || foo['😀']?.baz;`,
				}},
			}},
		},
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&consistent_optional_chaining.ConsistentOptionalChainingRule,
		valid,
		invalid,
	)
}

func TestConsistentOptionalChainingRecoveredSyntax(t *testing.T) {
	root := fixtures.GetRootDir()
	target := consistent_optional_chaining.ConsistentOptionalChainingRule
	cases := []struct {
		name      string
		code      string
		wantCount int
		wantSug   bool
	}{
		{
			name:      "bare super optional chain does not report or suggest super?.baz",
			code:      `class A extends B { m() { return super?.bar || super.baz; } }`,
			wantCount: 0,
		},
		{
			name:      "incomplete property access omits broken suggestion",
			code:      `foo?.bar || foo.`,
			wantCount: 1,
			wantSug:   false,
		},
		{
			name:      "incomplete element access omits broken suggestion",
			code:      `foo?.[bar] || foo[`,
			wantCount: 1,
			wantSug:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := tspath.ResolvePath(root.Dir, "recovered.js")
			fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: tc.code})
			prog, err := program.NewFromRoots(program.RootOptions{
				Host:            hostfs.CreateCompilerHost(root.Dir, fs),
				RootFileNames:   []string{file},
				CompilerOptions: program.SourceOnlyCompilerOptions(),
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			var diagnostics []rule.RuleDiagnostic
			linter.LintSingleFile(linter.LintSingleFileOptions{
				Program: prog,
				File:    file,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     target.Name,
						Severity: rule.SeverityError,
						Run:      func(ctx rule.RuleContext) rule.RuleListeners { return target.Run(ctx, nil) },
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) {
						diagnostics = append(diagnostics, d)
					},
				},
			})
			if len(diagnostics) != tc.wantCount {
				t.Fatalf("got %d diagnostics, want %d: %+v", len(diagnostics), tc.wantCount, diagnostics)
			}
			if tc.wantCount > 0 {
				hasSug := diagnostics[0].Suggestions != nil && len(*diagnostics[0].Suggestions) > 0
				if hasSug != tc.wantSug {
					t.Fatalf("hasSuggestions = %v, want %v: %+v", hasSug, tc.wantSug, diagnostics[0].Suggestions)
				}
			}
		})
	}
}

func TestConsistentOptionalChainingEditDemand(t *testing.T) {
	const code = "foo?.bar || foo.baz;\n" +
		"foo.bar && foo?.baz;\n" +
		"foo?.bar || foo /* comment */ .baz;\n"

	wantSuggest := []bool{true, true, false}
	wantSuggestID := []string{messageIDSuggestUseOptional, messageIDSuggestRemoveOptional, ""}
	wantSuggestDesc := []string{suggestUseOptionalDescription, suggestRemoveOptionalDescription, ""}

	t.Run("typed", func(t *testing.T) {
		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), wantSuggest, wantSuggestID, wantSuggestDesc)
	})

	t.Run("source-only", func(t *testing.T) {
		root := fixtures.GetRootDir()
		file := tspath.ResolvePath(root.Dir, "edit-demand.js")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: code})
		prog, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(root.Dir, fs),
			RootFileNames:   []string{file},
			CompilerOptions: program.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, prog, file, wantSuggest, wantSuggestID, wantSuggestDesc)
	})
}

func assertEditDemand(
	t *testing.T,
	prog *program.Program,
	file string,
	wantSuggest []bool,
	wantSuggestID []string,
	wantSuggestDesc []string,
) {
	t.Helper()
	target := consistent_optional_chaining.ConsistentOptionalChainingRule
	var all []rule.RuleDiagnostic
	for _, demand := range []rule.EditDemand{rule.EditDemandAll, rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion} {
		var diagnostics []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: prog,
			File:    file,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     target.Name,
					Severity: rule.SeverityError,
					Run:      func(ctx rule.RuleContext) rule.RuleListeners { return target.Run(ctx, nil) },
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if len(diagnostics) != len(wantSuggest) {
			t.Fatalf("demand %d: got %d diagnostics, want %d", demand, len(diagnostics), len(wantSuggest))
		}
		if demand == rule.EditDemandAll {
			all = diagnostics
		}
		for i, d := range diagnostics {
			if d.Range != all[i].Range || !reflect.DeepEqual(d.Message, all[i].Message) {
				t.Errorf("demand %d changed diagnostic %d", demand, i)
			}
			if d.FixesPtr != nil && len(*d.FixesPtr) > 0 {
				t.Errorf("demand %d: unexpected autofixes for diagnostic %d: %+v", demand, i, d.FixesPtr)
			}
			expectSug := wantSuggest[i] && demand&rule.EditDemandSuggestion != 0
			hasSug := d.Suggestions != nil && len(*d.Suggestions) > 0
			if hasSug != expectSug || (expectSug && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: diagnostic %d hasSuggestions=%v (want %v): %+v", demand, i, hasSug, expectSug, d.Suggestions)
			}
			if expectSug && hasSug {
				sug := (*d.Suggestions)[0]
				if sug.Message.Id != wantSuggestID[i] || sug.Message.Description != wantSuggestDesc[i] {
					t.Errorf("demand %d: diagnostic %d unexpected suggestion metadata: %+v", demand, i, sug.Message)
				}
			}
		}
	}
}
