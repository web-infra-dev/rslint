// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/consistent-optional-chaining.js
package consistent_optional_chaining_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/consistent_optional_chaining"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const (
	messageIDRemoveOptional        = "consistent-optional-chaining/remove-optional"
	messageIDUseOptional           = "consistent-optional-chaining/use-optional"
	messageIDSuggestRemoveOptional = "consistent-optional-chaining/suggest-remove-optional"
	messageIDSuggestUseOptional    = "consistent-optional-chaining/suggest-use-optional"

	removeOptionalDescription        = "Remove unnecessary optional chaining."
	useOptionalDescription           = "Use optional chaining consistently."
	suggestRemoveOptionalDescription = "Remove optional chaining."
	suggestUseOptionalDescription    = "Use optional chaining."
)

func TestConsistentOptionalChainingUpstream(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		{FileName: "case.js", Code: `foo?.bar || foo?.baz;`},
		{FileName: "case.js", Code: `foo.bar || foo.baz;`},
		{FileName: "case.js", Code: `foo?.bar && foo.baz;`},
		{FileName: "case.js", Code: `foo.bar && foo.baz;`},
		{FileName: "case.js", Code: `foo?.bar || bar.baz;`},
		{FileName: "case.js", Code: `foo.bar && bar?.baz;`},
		{FileName: "case.js", Code: `foo?.bar() || foo.baz;`},
		{FileName: "case.js", Code: `foo?.bar || foo.baz();`},
		{FileName: "case.js", Code: `foo?.bar.baz || foo.bar.baz;`},
		{FileName: "case.js", Code: `foo?.bar || (foo.baz || foo.qux);`},
		{FileName: "case.js", Code: `foo?.bar ?? foo.baz;`},
		{FileName: "file.ts", Code: `(foo as Foo)?.bar && foo.baz;`},
		{FileName: "file.ts", Code: `foo!.bar || foo.baz;`},
		{FileName: "case.js", Code: `({}).foo && ({})?.bar;`},
	}

	invalid := []rule_tester.InvalidTestCase{
		{
			FileName: "case.js",
			Code:     `foo?.bar || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 20,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || foo?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo.bar || foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 20,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar || foo.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar && foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 21,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo?.bar && foo.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo.bar && foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 20,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar && foo.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.[bar] || foo[bar];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 23,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.[bar] || foo?.[bar];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[bar] && foo?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 23,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo[bar] && foo[baz];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[bar]?.baz || foo[bar].qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    18,
				EndLine:   1,
				EndColumn: 30,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo[bar]?.baz || foo[bar]?.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `this?.bar || this.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 22,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `this?.bar || this?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `this.bar && this?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 22,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `this.bar && this.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `class Foo extends Bar { baz() { super.foo?.bar || super.foo.baz; } }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    51,
				EndLine:   1,
				EndColumn: 64,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `class Foo extends Bar { baz() { super.foo?.bar || super.foo?.baz; } }`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo.bar?.baz || foo.bar.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 28,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo.bar?.baz || foo.bar?.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(foo?.bar) || (foo.baz);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    16,
				EndLine:   1,
				EndColumn: 23,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `(foo?.bar) || (foo?.baz);`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || foo.baz || foo.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 20,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || foo?.baz || foo.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(foo)?.bar && (foo)?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 25,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(foo)?.bar && (foo).baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(foo).bar || (foo)?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 24,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(foo).bar || (foo).baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo.bar && foo /* comment */ ?.baz;`,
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
			Code:     `foo?.bar || foo /* comment */ .baz;`,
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
			Code:     `foo?.[bar] || foo /* comment */ [baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 38,
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.[bar] || foo[/* comment */ baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 37,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.[bar] || foo?.[/* comment */ baz];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(foo)?.[bar] || (foo)[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 27,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `(foo)?.[bar] || (foo)?.[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `(foo as Foo).bar || foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    21,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(foo as Foo).bar || foo.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo!.bar || foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 21,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo!.bar || foo.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `(foo?.bar as Foo) || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    22,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `(foo?.bar as Foo) || foo?.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `((foo?.bar) satisfies Foo) || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    31,
				EndLine:   1,
				EndColumn: 38,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `((foo?.bar) satisfies Foo) || foo?.baz;`,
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
