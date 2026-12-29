package prefer_regex_literals

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// TestPreferRegexLiteralsExtras locks in branches and edge shapes that the upstream test suite doesn't exercise. Each case carries an inline comment pointing at the specific branch / Dimension 4 row / tsgo AST quirk it covers, so future refactors can't silently regress them without breaking a named lock-in.
func TestPreferRegexLiteralsExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferRegexLiteralsRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: dynamic arguments remain allowed ----
			{Code: "const suffix = 'b'; new RegExp('a' + suffix);"},
			{Code: "const flags = 'g'; RegExp('a', flags);"},

			// ---- Real-user: eslint/eslint#13843 dynamic template and concatenation stay valid ----
			{Code: "const value = 'x'; new RegExp(`foo${value}`, 'gm');"},
			{Code: "const value = 'x'; new RegExp('foo' + value, 'gm');"},

			// ---- Dimension 4: access/key forms that are not static RegExp references ----
			{Code: "const key = 'RegExp'; globalThis[key]('a');"},
			{Code: "const raw = 'raw'; new RegExp(String[raw]`a`);"},

			// ---- Dimension 4: shadowed globals are not built-ins ----
			{Code: "const RegExp = function() {}; RegExp('a');"},
			{Code: "const String = { raw() { return 'a'; } }; new RegExp(String.raw`a`);"},
			{Code: "function f(globalThis) { globalThis.RegExp('a'); }"},

			// ---- Dimension 4: invalid argument count stays outside this rule ----
			{Code: "new RegExp('a', 'g', 'extra');"},

			// ---- Options: explicit default-equivalent false ----
			{
				Code:    "new RegExp(/a/);",
				Options: []interface{}{map[string]interface{}{"disallowRedundantWrapping": false}},
			},

			// N/A: declaration/container forms do not affect this expression-only rule.
			// N/A: object/property declaration key forms are not inspected by this rule.
			// N/A: class/function nesting boundaries do not create rule-owned state.
			// N/A: body-absent TS declarations are not RegExp call expressions.

			// ---- Config `/* global RegExp: off */` / `languageOptions.globals` un-declares the builtin ----
			{Code: "new RegExp('a');", Globals: map[string]any{"RegExp": "off"}},
			{Code: "new globalThis.RegExp('a');", Globals: map[string]any{"globalThis": "off"}},
			{Code: "new window['RegExp']('a');"},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Dimension 4: parenthesized callee ----
			{
				Code: "((RegExp))('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Message:   "Use a regular expression literal instead of the 'RegExp' constructor.",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},

			// ---- Dimension 4: TS assertion wrappers around callee and arguments ----
			{
				Code: "(RegExp as any)('a' as string, 'g' satisfies string);",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/g;",
					}},
				}},
			},
			{
				Code: "(RegExp!)('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},

			// ---- Dimension 4: optional call chain still references global RegExp ----
			{
				Code: "RegExp?.('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},
			{
				Code: "globalThis?.RegExp?.('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},

			// ---- Dimension 4: global object property and element access ----
			{
				Code: "new (globalThis.RegExp)('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},
			{
				Code: "new ((globalThis as any).RegExp)('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},
			{
				Code:    "new window['RegExp']('a');",
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},
			{
				Code: "globalThis[`RegExp`]('a');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},

			// Locks in upstream isStringRawTaggedStaticTemplateLiteral arm: element-access String.raw.
			{
				Code: "new RegExp(String['raw']`\\\\d`, String['raw']`g`);",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/\\\\d/g;",
					}},
				}},
			},

			// ---- Real-user: eslint/eslint#16504 disallowRedundantWrapping reports regex literal args ----
			{
				Code:    "new RegExp((/a/) as RegExp);",
				Options: []interface{}{map[string]interface{}{"disallowRedundantWrapping": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRedundantRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},
			{
				Code:    "new RegExp(/a/i, 'g');",
				Options: []interface{}{map[string]interface{}{"disallowRedundantWrapping": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRedundantRegExpWithFlags",
					Message:   "Use regular expression literal with flags instead of the 'RegExp' constructor.",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "replaceWithLiteralAndFlags", Output: "/a/g;"},
						{MessageId: "replaceWithIntendedLiteralAndFlags", Output: "/a/ig;"},
					},
				}},
			},

			// Locks in upstream canFixTo() comment arm: report without suggestions.
			{
				Code: "new RegExp('a' /* comment */);",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
				}},
			},
			{
				Code: "new RegExp('https://example.com');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    `/https:\/\/example.com/;`,
					}},
				}},
			},
			{
				Code: "new RegExp(String.raw`// not a comment`);",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    `/\/\/ not a comment/;`,
					}},
				}},
			},
			// The tsgo scanner validates the actual replacement literal; invalid
			// patterns/flags still report, but don't offer an unsafe suggestion.
			{
				Code: `new RegExp('\\p{NotAProperty}', 'u');`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
				}},
			},
			{
				Code: "new RegExp('a', '-');",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
				}},
			},

			// Locks in upstream getSafeOutput() arm: prevent slash/keyword token fusion.
			{
				Code: "a/RegExp('foo')in b",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    3,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "a/ /foo/ in b",
					}},
				}},
			},
			// Leading keyword adjacency when callee is parenthesized.
			{
				Code: "function f() { return(RegExp)('foo'); }",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    22,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "function f() { return /foo/; }",
					}},
				}},
			},
			// Regex closing slash followed by exponentiation/division does not start a comment.
			{
				Code: "a/RegExp('foo')**b",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    3,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "a/ /foo/**b",
					}},
				}},
			},
			{
				Code: "a/RegExp('foo', 'g')in b",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    3,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "a/ /foo/g in b",
					}},
				}},
			},
			// Unicode-escaped RegExp identifier still passes the pre-filter gate.
			{
				Code: `new \u0052egExp('a');`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},

			// Unicode 16/17 scripts are accepted starting in ES2023 (matching regexpp/ESLint 10),
			// so ES2022 must report without offering an unparsable regex literal suggestion.
			{
				Code:            `const re = new RegExp("\\p{Script=Garay}", "u");`,
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2022},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    12,
				}},
			},
			{
				Code:            `const re = new RegExp("\\p{Script=Garay}", "u");`,
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2023},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    `const re = /\p{Script=Garay}/u;`,
					}},
				}},
			},

			// Config declares RegExp/globalThis as writable globals — still the builtins.
			{
				Code:    "new RegExp('a');",
				Globals: map[string]any{"RegExp": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unexpectedRegExp",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceWithLiteral",
						Output:    "/a/;",
					}},
				}},
			},
		},
	)
}

func TestPreferRegexLiteralsEditDemand(t *testing.T) {
	t.Parallel()

	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/edit-demand.ts",
		PathKey:  "/edit-demand.ts",
	}, `RegExp("item-(a|b)+", "giu");`, core.ScriptKindTS)
	statement := sourceFile.Statements.Nodes[0].AsExpressionStatement()
	callNode := statement.Expression
	args := callNode.AsCallExpression().Arguments.Nodes

	run := func(demand rule.EditDemand) rule.RuleDiagnostic {
		t.Helper()

		var diagnostics []rule.RuleDiagnostic
		ctx := rule.RuleContext{
			SourceFile:     sourceFile,
			DisableManager: ruleruntime.NewDisableManager(sourceFile, ruleruntime.NewCommentStore(sourceFile)),
		}.WithDiagnosticConsumer(PreferRegexLiteralsRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		})
		reportStaticStringRegExp(ctx, callNode, args)
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(diagnostics))
		}
		return diagnostics[0]
	}

	diagnosticsOnly := run(rule.EditDemandNone)
	autofixOnly := run(rule.EditDemandAutofix)
	suggestionOnly := run(rule.EditDemandSuggestion)
	allEdits := run(rule.EditDemandAll)

	withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
		diagnostic.FixesPtr = nil
		diagnostic.Suggestions = nil
		return diagnostic
	}
	for demand, diagnostic := range map[rule.EditDemand]rule.RuleDiagnostic{
		rule.EditDemandNone:       diagnosticsOnly,
		rule.EditDemandAutofix:    autofixOnly,
		rule.EditDemandSuggestion: suggestionOnly,
	} {
		if got, want := withoutEdits(diagnostic), withoutEdits(allEdits); !reflect.DeepEqual(got, want) {
			t.Errorf("demand %d changed diagnostic identity:\ngot  %#v\nwant %#v", demand, got, want)
		}
	}
	if diagnosticsOnly.Suggestions != nil || autofixOnly.Suggestions != nil {
		t.Fatal("non-suggestion demand materialized suggestions")
	}
	if diagnosticsOnly.FixesPtr != nil || autofixOnly.FixesPtr != nil ||
		suggestionOnly.FixesPtr != nil || allEdits.FixesPtr != nil {
		t.Fatal("suggestion-only rule materialized autofixes")
	}
	if suggestionOnly.Suggestions == nil ||
		!reflect.DeepEqual(suggestionOnly.Suggestions, allEdits.Suggestions) {
		t.Fatalf("suggestions differ between suggestion-only and all demand")
	}
	if suggestions := *allEdits.Suggestions; len(suggestions) != 1 ||
		suggestions[0].Message.Id != "replaceWithLiteral" ||
		len(suggestions[0].Fixes()) != 1 {
		t.Fatalf("unexpected suggestions: %#v", suggestions)
	}
}

func TestPreferRegexLiteralsListenerGate(t *testing.T) {
	t.Parallel()

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/no-regexp.ts",
		PathKey:  "/no-regexp.ts",
	}, "const x = foo(1) + new Bar(2);", core.ScriptKindTS)
	if listeners := PreferRegexLiteralsRule.Run(rule.RuleContext{SourceFile: sf}, nil); len(listeners) != 0 {
		t.Fatalf("without 'RegExp': expected 0 listeners, got %d", len(listeners))
	}
}
