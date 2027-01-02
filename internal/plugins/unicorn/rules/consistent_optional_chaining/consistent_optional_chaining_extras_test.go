package consistent_optional_chaining_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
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
		{FileName: "case.js", Code: `rows[getKey()]?.x || rows[getKey()].y;`},

		// Intentional static-evaluation limit: primitive prototype calls like `(1).toString()` are not folded.
		{FileName: "case.js", Code: `rows[1].x && rows[(1).toString()]?.y;`},

		// Distinct bases or distinct dynamic/private keys.
		{FileName: "case.js", Code: `foo[a]?.bar || foo[b].baz;`},
		{FileName: "case.js", Code: `foo['a']?.x || foo['b'].y;`},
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
		{
			FileName: "case.js",
			Code:     `foo?.bar?.baz && foo?.bar?.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    18,
				EndLine:   1,
				EndColumn: 31,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo?.bar?.baz && foo?.bar.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar?.baz || foo?.bar.qux;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    18,
				EndLine:   1,
				EndColumn: 30,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar?.baz || foo?.bar?.qux;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar?.[baz] && foo?.bar?.[qux];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    20,
				EndLine:   1,
				EndColumn: 35,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo?.bar?.[baz] && foo?.bar[qux];`,
				}},
			}},
		},

		// Short-circuit preservation under `||`: withhold suggestions that leave the right lookup outside an isolated optional chain.
		{
			FileName: "case.js",
			Code:     `o?.user.name || (o?.user)?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 33,
			}},
		},
		{
			FileName: "case.js",
			Code:     `o?.user.name || (o?.user)?.[key];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 33,
			}},
		},
		{
			FileName: "file.ts",
			Code:     `function read(o?: { f: <T>() => T }) { return o?.f.length || o?.f<number>?.["name"]; }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    62,
				EndLine:   1,
				EndColumn: 84,
			}},
		},
		{
			FileName: "file.ts",
			Code:     `o?.user.name || (o?.user as User)?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 41,
			}},
		},
		{
			FileName: "file.ts",
			Code:     `o?.user.name || (o?.user)!?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 34,
			}},
		},
		{
			FileName: "case.js",
			Code:     `o?.user.name || /** @type {User} */ (o?.user)?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    37,
				EndLine:   1,
				EndColumn: 53,
			}},
		},

		// Safe controls: continuous optional chain under `||`, `&&` short-circuiting, or non-short-circuiting LHS.
		{
			FileName: "case.js",
			Code:     `o?.user.name || o?.user?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 31,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `o?.user.name || o?.user.email;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `o?.user.name || o?.user?.[key];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 31,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `o?.user.name || o?.user[key];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `o?.user.name || o?.user!?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 32,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `o?.user.name || o?.user!.email;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `o?.user.name && (o?.user)?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 33,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `o?.user.name && (o?.user).email;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(o?.user).name || (o?.user)?.email;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    19,
				EndLine:   1,
				EndColumn: 35,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(o?.user).name || (o?.user).email;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `o?.f.length && o?.f<number>?.["name"];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    16,
				EndLine:   1,
				EndColumn: 38,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `o?.f.length && (o?.f<number>)["name"];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `o.f.length || o?.f<number>?.["name"];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 37,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `o.f.length || (o?.f<number>)["name"];`,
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
			Code:     `foo[null]?.a || foo['null'].b;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 30,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo[null]?.a || foo['null']?.b;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[1n]?.a || foo['1'].b;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   1,
				EndColumn: 25,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo[1n]?.a || foo['1']?.b;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo[a?.b]?.c || foo[a.b].d;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 27,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo[a?.b]?.c || foo[a.b]?.d;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `users["cafe\u0301".normalize()]?.first || users["café"].last;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    43,
				EndLine:   1,
				EndColumn: 61,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `users["cafe\u0301".normalize()]?.first || users["café"]?.last;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `rows[1].name && rows[["a", "b"].indexOf("b")]?.id;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    17,
				EndLine:   1,
				EndColumn: 50,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `rows[1].name && rows[["a", "b"].indexOf("b")].id;`,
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
		{
			FileName: "case.js",
			Code:     "const x = 1;\r\nfoo?.bar || foo\r\n  .baz;",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      2,
				Column:    13,
				EndLine:   3,
				EndColumn: 7,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    "const x = 1;\r\nfoo?.bar || foo?.baz;",
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     "foo?.bar || foo // comment\r\n  .baz;",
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
			Code:     "foo?.[bar] || foo\n  [baz];",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    15,
				EndLine:   2,
				EndColumn: 8,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.[bar] || foo?.[baz];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     "foo[bar] && foo\n  ?.[baz];",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   2,
				EndColumn: 10,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo[bar] && foo[baz];`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || foo/*c*/.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 25,
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || /* comment */ foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    27,
				EndLine:   1,
				EndColumn: 34,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || /* comment */ foo?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `(foo?.bar || foo.baz) && (qux.a && qux?.b);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: messageIDUseOptional,
					Message:   useOptionalDescription,
					Line:      1,
					Column:    14,
					EndLine:   1,
					EndColumn: 21,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: messageIDSuggestUseOptional,
						Output:    `(foo?.bar || foo?.baz) && (qux.a && qux?.b);`,
					}},
				},
				{
					MessageId: messageIDRemoveOptional,
					Message:   removeOptionalDescription,
					Line:      1,
					Column:    36,
					EndLine:   1,
					EndColumn: 42,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: messageIDSuggestRemoveOptional,
						Output:    `(foo?.bar || foo.baz) && (qux.a && qux.b);`,
					}},
				},
			},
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
			Code:     `foo?.bar || (foo satisfies Foo).baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   1,
				EndColumn: 36,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || (foo satisfies Foo)?.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `(foo satisfies Foo).bar || foo?.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    28,
				EndLine:   1,
				EndColumn: 36,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `(foo satisfies Foo).bar || foo.baz;`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo?.bar || (foo.baz satisfies Foo);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 21,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || (foo?.baz satisfies Foo);`,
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
		// Removing `?.` from unparenthesized TS instantiation element access wraps the base in parens.
		{
			FileName: "file.ts",
			Code:     `foo.bar && foo<T>?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 25,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar && (foo<T>)[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo.bar && foo<{ a: number }>?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 37,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar && (foo<{ a: number }>)[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo.bar || foo<string, number>?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 38,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar || (foo<string, number>)[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     "foo.bar && foo<T>\n  ?.[baz];",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   2,
				EndColumn: 10,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar && (foo<T>)[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo.a.bar && foo.a<T>?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 29,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.a.bar && (foo.a<T>)[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo.bar && (foo<T>)?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 27,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestRemoveOptional,
					Output:    `foo.bar && (foo<T>)[baz];`,
				}},
			}},
		},
		{
			FileName: "file.ts",
			Code:     `foo.bar && foo<T> /* comment */ ?.[baz];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDRemoveOptional,
				Message:   removeOptionalDescription,
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 40,
			}},
		},
		{
			FileName: "file.ts",
			Code:     "foo?.bar || foo<T>\n[baz];",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    13,
				EndLine:   2,
				EndColumn: 6,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || foo<T>?.[baz];`,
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
		{
			FileName: "case.js",
			Code:     `/** @satisfies {Foo} */ (foo?.bar) || foo.baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    39,
				EndLine:   1,
				EndColumn: 46,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `/** @satisfies {Foo} */ (foo?.bar) || foo?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || /** @satisfies {Foo} */ (foo).baz;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    37,
				EndLine:   1,
				EndColumn: 46,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || /** @satisfies {Foo} */ (foo)?.baz;`,
				}},
			}},
		},
		{
			FileName: "case.js",
			Code:     `foo?.bar || /** @satisfies {Foo} */ (foo.baz);`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageIDUseOptional,
				Message:   useOptionalDescription,
				Line:      1,
				Column:    38,
				EndLine:   1,
				EndColumn: 45,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: messageIDSuggestUseOptional,
					Output:    `foo?.bar || /** @satisfies {Foo} */ (foo?.baz);`,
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
		fileName  string
		code      string
		wantCount int
		wantID    string
		wantSug   bool
	}{
		{
			name:      "bare super optional chain on LHS does not report",
			fileName:  "recovered.js",
			code:      `class A extends B { m() { return super?.bar || super.baz; } }`,
			wantCount: 0,
		},
		{
			name:      "bare super optional chain on RHS does not report",
			fileName:  "recovered.js",
			code:      `class A extends B { m() { return super.bar && super?.baz; } }`,
			wantCount: 0,
		},
		{
			name:      "parenthesized bare super does not bypass super exclusion",
			fileName:  "recovered.js",
			code:      `class A extends B { m() { return super?.bar || (super).baz; } }`,
			wantCount: 0,
		},
		{
			name:      "non-null bare super does not bypass super exclusion",
			fileName:  "recovered.ts",
			code:      `class A extends B { m() { return super!?.bar || super!.baz; } }`,
			wantCount: 0,
		},
		{
			name:      "missing root identifiers do not compare equal",
			fileName:  "recovered.js",
			code:      `?.bar || .baz;`,
			wantCount: 0,
		},
		{
			name:      "missing intermediate property names do not compare equal",
			fileName:  "recovered.js",
			code:      `foo.?.bar || foo..baz;`,
			wantCount: 0,
		},
		{
			name:      "missing intermediate element keys do not compare equal",
			fileName:  "recovered.js",
			code:      `foo[]?.bar || foo[].baz;`,
			wantCount: 0,
		},
		{
			name:      "missing right logical operand does not panic or report",
			fileName:  "recovered.js",
			code:      `foo?.bar ||`,
			wantCount: 0,
		},
		{
			name:      "missing left logical operand does not panic or report",
			fileName:  "recovered.js",
			code:      `|| foo?.baz`,
			wantCount: 0,
		},
		{
			name:      "incomplete property access omits broken suggestion",
			fileName:  "recovered.js",
			code:      `foo?.bar || foo.`,
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
		{
			name:      "incomplete optional property access omits broken suggestion",
			fileName:  "recovered.js",
			code:      `foo.bar && foo?.`,
			wantCount: 1,
			wantID:    messageIDRemoveOptional,
			wantSug:   false,
		},
		{
			name:      "incomplete element access omits broken suggestion",
			fileName:  "recovered.js",
			code:      `foo?.[bar] || foo[`,
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
		{
			name:      "incomplete optional element access omits broken suggestion",
			fileName:  "recovered.js",
			code:      `foo[bar] && foo?.[`,
			wantCount: 1,
			wantID:    messageIDRemoveOptional,
			wantSug:   false,
		},
		{
			name:      "empty brackets omit broken suggestion",
			fileName:  "recovered.js",
			code:      `foo?.[bar] || foo[]`,
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
		{
			name:      "conflict marker before dot omits suggestion",
			fileName:  "recovered.js",
			code:      "foo?.bar || foo\n<<<<<<< HEAD\n.baz;",
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
		{
			name:      "conflict marker with comment before dot omits suggestion",
			fileName:  "recovered.js",
			code:      "foo?.bar || foo\n<<<<<<< HEAD\n/* keep me */\n.baz;",
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
		{
			name:      "conflict marker block after dot omits suggestion",
			fileName:  "recovered.js",
			code:      "foo?.bar || foo.\n=======\nimportantCode();\n>>>>>>> branch\nbaz;",
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
		{
			name:      "conflict marker before bracket omits suggestion",
			fileName:  "recovered.js",
			code:      "foo?.[bar] || foo\n<<<<<<< HEAD\n[baz];",
			wantCount: 1,
			wantID:    messageIDUseOptional,
			wantSug:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := tspath.ResolvePath(root.Dir, tc.fileName)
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
			engine.LintSingleFile(engine.LintSingleFileOptions{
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
				if diagnostics[0].Message.Id != tc.wantID {
					t.Errorf("messageId = %q, want %q", diagnostics[0].Message.Id, tc.wantID)
				}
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

	t.Run("source-only-js", func(t *testing.T) {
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

	t.Run("source-only-ts", func(t *testing.T) {
		const tsCode = "(foo as Foo)?.bar || foo.baz;\n" +
			"foo.bar && foo<T>?.[baz];\n" +
			"o?.f.length || o?.f<number>?.[\"name\"];\n"
		root := fixtures.GetRootDir()
		file := tspath.ResolvePath(root.Dir, "edit-demand-source-only.ts")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: tsCode})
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
		engine.LintSingleFile(engine.LintSingleFileOptions{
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
