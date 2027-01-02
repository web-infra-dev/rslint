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
		// ES2024 v-flag `\q{...}` with inner `\u{...}` or escaped `\}` must not terminate early.
		{Code: `/[\q{\u{1F468}\u{200D}\u{1F469}}]/v;`},
		{Code: `/[\q{\u{1F468}\u{200D}\u{1F469}\u{200D}\u{1F466}}]/v;`},
		{Code: `/[\q{a\}👶🏻}]/v;`},
		{Code: `/[\q{\u{41}\u{1F476}\u{1F3FB}}]/v;`},
		{Code: `/[\q{a\}🇯🇵|\u{1F468}\u{200D}\u{1F469}}]/v;`},
		{Code: `new RegExp("[\\q{\\u{1F468}\\u{200D}\\u{1F469}\\u{200D}\\u{1F466}}]", "v");`},
		{Code: `new RegExp("[\\q{a\\}👶🏻}]", "v");`},
		// Annex B character-class escape breaks combining sequence after `\d`.
		{Code: `/[A-\d\u0301]/;`},
		// Invalid under `u`/`v` mode: `\c` without ASCII letter, `\q` under `u`,
		// or character-class escapes in ranges must be skipped cleanly.
		{Code: `/[😀\c]/u;`},
		{Code: `/[\c😀]/u;`},
		{Code: `/[\q{👶🏻}]/u;`},
		{Code: `/[a-\d👶🏻]/u;`},
		{Code: `/[\d-z👶🏻]/u;`},
		{Code: `/[a-\d👶🏻]/v;`},
		{Code: `/[\d-z👶🏻]/v;`},
		// Invalid unescaped ClassSetSyntaxCharacters and reserved double punctuators
		// inside v-flag `\q{...}` must be skipped cleanly.
		{Code: `/[\q{ab|c]d}👶🏻]/v;`},
		{Code: `/[\q{a-b}👶🏻]/v;`},
		{Code: `/[\q{a&&b}👶🏻]/v;`},
		{Code: `/[\q{a..b}👶🏻]/v;`},
		{Code: `/[\q{a!!b}👶🏻]/v;`},
		{Code: `/[\q{a^^b}👶🏻]/v;`},
		// `\q` outside class (u/v), `\q` in u class, bare `\q` in v class, and
		// bare `\p`/`\P` under u/v must abort scanning before later classes.
		{Code: `/\q{a}[👶🏻]/v;`},
		{Code: `/\q[👶🏻]/u;`},
		{Code: `/\q[👶🏻]/v;`},
		{Code: `/[\q{a}][👶🏻]/u;`},
		{Code: `/[\q][👶🏻]/v;`},
		{Code: `/\p[👶🏻]/u;`},
		{Code: `/[\p][👶🏻]/u;`},
		// Out-of-order ranges (regex literals and string literals with WTF-8 surrogates).
		{Code: `/[z-a😀]/;`},
		{Code: `/[a-\c😀]/;`},
		{Code: `/[a--b😀]/;`},
		{Code: `new RegExp("[\uDC00-\uD800😀]");`},
		{Code: `new RegExp("[🚀-👍👶🏻]", "u");`},
		// Invalid ES2024 v-flag ClassSetExpression and ClassSetCharacter forms.
		{Code: `/[🇯🇵--X]/v;`},
		{Code: `/[a-b--[👶🏻]]/v;`},
		{Code: `/[a-z--[aeiou]👶🏻]/v;`},
		{Code: `/[ab--c👶🏻]/v;`},
		{Code: `/[a--bc👶🏻]/v;`},
		{Code: `/[a--[b]&&[👶🏻]]/v;`},
		{Code: `/[!-&&b👶🏻]/v;`},
		{Code: `/[!!👶🏻]/v;`},
		{Code: `/[a-(👶🏻]/v;`},
		// Out-of-range / overflowing `\u{...}` escapes under u/v.
		{Code: `/[\u{110000}👶🏻]/u;`},
		{Code: `/[\u{100000061}👶🏻]/u;`},
		// Additional invalid patterns/flags caught by lazy IsValidRegexPattern/IsValidRegexFlags gating.
		{Code: `/[^\q{ab}👶🏻]/v;`},
		{Code: `/[\a👶🏻]/u;`},
		{Code: `/([👶🏻]/;`},
		{Code: `new RegExp("[👶🏻]", "uv");`},
		// Duplicate flags throw SyntaxError in ECMAScript/Node.js RegExp constructor.
		{Code: `new RegExp("[👶🏻]", "uu");`},
		// Legacy non-unicode `[😀-😁]` splits to `[0xD83D, 0xDE00-0xD83D, 0xDE01]` (out of order).
		{Code: `/[😀-😁][👍]/;`},
		// Escaped range Min endpoint `\x30` / `\\x30` (whose final byte `'0'`
		// equals its resolved value 0x30) is an acceptable escape under
		// `allowEscape: true` next to a raw U+200D ZWJ.
		{
			Code:    "/[A\u200D\\x30-\\x39]/u;",
			Options: map[string]any{"allowEscape": true},
		},
		{
			Code:    "new RegExp(\"[A\u200D\\\\x30-\\\\x39]\", \"u\");",
			Options: map[string]any{"allowEscape": true},
		},
		// Direct template / parenthesized string literals preserve `allowEscape: true`.
		{
			Code:    "new RegExp(`[A\u200D\\\\x30]`, \"u\");",
			Options: map[string]any{"allowEscape": true},
		},
		{
			Code:    "new RegExp((\"[A\u200D\\\\x30]\"), \"u\");",
			Options: map[string]any{"allowEscape": true},
		},
		// Annex B standalone `\` before `c` (and `\u005c` / `\x5c` string escapes)
		// are acceptable escapes under `allowEscape: true` (matching ESLint).
		{
			Code:    "/[A\u200D\\c]/;",
			Options: map[string]any{"allowEscape": true},
		},
		{
			Code:    "/[A\u200D\\c!]/;",
			Options: map[string]any{"allowEscape": true},
		},
		{
			Code:    "/[A\u200D\\c-z]/;",
			Options: map[string]any{"allowEscape": true},
		},
		{
			Code:    "new RegExp(\"[A\u200D\\u005cc]\");",
			Options: map[string]any{"allowEscape": true},
		},
		{
			Code:    "new RegExp(\"[A\u200D\\x5cc]\");",
			Options: map[string]any{"allowEscape": true},
		},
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
		// Annex B `\c` not followed by [A-Za-z0-9_] stands as literal `\` + `c`
		// without swallowing `]` or splitting a multi-byte UTF-8 character.
		{
			Code: `/[😀\c]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[\c😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[\c\u0301]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "combiningClass",
				Line:      1,
				Column:    4,
				EndLine:   1,
				EndColumn: 11,
			}},
		},
		{
			Code: `/[😀\c0]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[😀\c_]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[😀\cA]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/[😀\cA]/u`,
				}},
			}},
		},
		{
			Code: `new RegExp("[😀\\c]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `new RegExp("[\\c😀]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// v-flag `\q{...}` with inner `\u{...}`, `\}`, or `\\}` closes at the
		// true matching brace so subsequent misleading elements are still caught.
		{
			Code: `/[\q{\u{1F468}\u{200D}\u{1F469}}👶🏻]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		{
			Code: `/[\q{a\}b}👶🏻]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		{
			Code: `/[\q{a\\}👶🏻]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		// Annex B ranges involving character-class escapes (`a-\d`, `a-\w`, `a-\s`,
		// `\d-z`) parse as literal elements plus literal `-`, not syntax errors.
		{
			Code: `/[a-\d😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[a-\w😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[a-\s😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[\d-z😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[😀-\d]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[\d-\u0301]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "combiningClass",
				Line:      1,
				Column:    5,
				EndLine:   1,
				EndColumn: 12,
			}},
		},
		{
			Code: `/[\d-A-\u0301]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "combiningClass",
				Line:      1,
				Column:    7,
				EndLine:   1,
				EndColumn: 14,
			}},
		},
		{
			Code: `new RegExp("[a-\\d😀]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `new RegExp("[\\d-z😀]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// Single or escaped ampersands inside `\q{...}` remain valid v-flag syntax.
		{
			Code: `/[\q{&|&}👶🏻]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		{
			Code: `/[\q{\&&}👶🏻]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		{
			Code: `/[\q{&\&}👶🏻]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		// Outside a character class, Annex B `\c0` stands as literal `\`, `c`, `0`
		// before the subsequent character class (and suppresses `u` suggestion).
		{
			Code: `/\c0[😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// WTF-8 lone surrogates in string literals preserve exact 0xD800..0xDFFF
		// ordering so valid `[\uD83D-\uE000]` and u-mode astral `[👍-🚀]` parse.
		{
			Code: `new RegExp("[\uD83D-\uE000😀]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `new RegExp("[\uD83D-\uE000😀]", "u")`,
				}},
			}},
		},
		{
			Code: `new RegExp("[👍-🚀👶🏻]", "u")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		// Inline string literal with raw high surrogate + regex-escaped low surrogate
		// stays separate under `u`/`v` mode (matching ECMAScript & ESLint).
		{
			Code: `new RegExp("[\uD83C\\uDDEF]", "u")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// Escaped quotes `\'` and `\"` are illegal under `u`/`v`, so `suggestUnicodeFlag`
		// must be suppressed, whereas unescaped `'` keeps the `u` suggestion.
		{
			Code: `/[😀\']/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[😀\"]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `/[😀']/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/[😀']/u`,
				}},
			}},
		},
		// Raw lone surrogates must never merge with adjacent `\uHHHH` escapes under `u`:
		// - `[\u{10000}-\uD800` + raw `\uDC00]` is reversed (`0x10000 > 0xD800`) under `u` -> no suggestion.
		// - `[` + raw `\uD800` + `\uDC00-\uFFFF][👶🏻]` is valid under `u` -> reports both.
		{
			Code: `new RegExp("[\\u{10000}-\\uD800\uDC00]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code: `new RegExp("[\uD800\\uDC00-\\uFFFF][👶🏻]", "u")`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "surrogatePairWithoutUFlag"},
				{MessageId: "emojiModifier"},
			},
		},
		// Annex B legacy octal range `\000-\037` must not abort on digit `'0' > 0x00`.
		{
			Code: `/[\000-\037][😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// Annex B `[\d-z-a]` consumes `\d-z` as a triple, so `-a` is literal (not reversed `z-a`).
		{
			Code: `/[\d-z-a][😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// Legacy non-unicode `[😀-\uFFFF]` splits to `[0xD83D, 0xDE00-\uFFFF]` (valid in legacy,
		// reversed under `u` -> reports on both classes with no `u` suggestion).
		{
			Code: `/[😀-\uFFFF][👍]/`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "surrogatePairWithoutUFlag"},
				{MessageId: "surrogatePairWithoutUFlag"},
			},
		},
		// ECMAScript-valid large quantifiers (> math.MaxInt32) must not be rejected as syntax errors.
		{
			Code: `/[😀]{2147483648}/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/[😀]{2147483648}/u`,
				}},
			}},
		},
		// `suggestUnicodeFlag` must respect the configured `ecmaVersion` so adding
		// `u` cannot turn legacy `\p{...}` into an unsupported ES2018 escape.
		{
			Code:            `/[😀]\p{ASCII}/`,
			LanguageOptions: rule.LanguageOptions{ECMAVersion: 2017},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		{
			Code:            `/[😀]\p{ASCII}/`,
			LanguageOptions: rule.LanguageOptions{ECMAVersion: 2018},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/[😀]\p{ASCII}/u`,
				}},
			}},
		},
		{
			Code:            `new RegExp("[😀]\\p{ASCII}")`,
			LanguageOptions: rule.LanguageOptions{ECMAVersion: 2017},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
			}},
		},
		// Separate source spans for range Min and Max endpoints keep exact
		// diagnostic locations and prevent an escaped Min from hiding a raw Max
		// under `allowEscape: true`.
		{
			Code:    `/[\x41-😀]/`,
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    8,
				EndLine:   1,
				EndColumn: 10,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/[\x41-😀]/u`,
				}},
			}},
		},
		{
			Code: `/[a-😀]/`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    5,
				EndLine:   1,
				EndColumn: 7,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `/[a-😀]/u`,
				}},
			}},
		},
		{
			Code: `new RegExp("[a-😀]")`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    16,
				EndLine:   1,
				EndColumn: 18,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `new RegExp("[a-😀]", "u")`,
				}},
			}},
		},
		{
			Code:    `new RegExp("[\\x41-😀]")`,
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    20,
				EndLine:   1,
				EndColumn: 22,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestUnicodeFlag",
					Output:    `new RegExp("[\\x41-😀]", "u")`,
				}},
			}},
		},
		{
			Code:    `/[😀-\uFFFF]/`,
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "surrogatePairWithoutUFlag",
				Line:      1,
				Column:    3,
				EndLine:   1,
				EndColumn: 5,
			}},
		},
		{
			Code:    "/[A\u200D0-9]/u",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    3,
				EndLine:   1,
				EndColumn: 6,
			}},
		},
		{
			Code:    "new RegExp(\"[A\u200D0-9]\", \"u\")",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 17,
			}},
		},
		// Computed expressions never apply `allowEscape` filtering (matching ESLint).
		{
			Code:    "const pattern = \"[A\u200D\\\\x30]\"; new RegExp(pattern, \"u\");",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    41,
				EndLine:   1,
				EndColumn: 48,
			}},
		},
		{
			Code:    "new RegExp(\"[A\u200D\" + \"\\\\x30]\", \"u\");",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 28,
			}},
		},
		{
			Code:    "new RegExp(String.raw`[A\u200D\\x30]`, \"u\");",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    12,
				EndLine:   1,
				EndColumn: 32,
			}},
		},
		{
			Code:    "const x = \"\\\\x30\"; new RegExp(`[A\u200D${x}]`, \"u\");",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    31,
				EndLine:   1,
				EndColumn: 41,
			}},
		},
		// Multi-backslash identity escapes (`\\`, string `"\\c"`, `"\\\\"`) and
		// identity-escaped raw astrals remain reported under `allowEscape: true`,
		// and Annex B `\c` stays reported under `allowEscape: false`.
		{
			Code:    "/[A\u200D\\\\]/;",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    3,
				EndLine:   1,
				EndColumn: 7,
			}},
		},
		{
			Code:    "new RegExp(\"[A\u200D\\\\c]\");",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 18,
			}},
		},
		{
			Code:    "new RegExp(\"[A\u200D\\\\\\\\]\");",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    14,
				EndLine:   1,
				EndColumn: 20,
			}},
		},
		{
			Code:    "/[A\u200D\\😀]/;",
			Options: map[string]any{"allowEscape": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "surrogatePairWithoutUFlag",
					Line:      1,
					Column:    5,
					EndLine:   1,
					EndColumn: 8,
				},
				{
					MessageId: "zwj",
					Line:      1,
					Column:    3,
					EndLine:   1,
					EndColumn: 8,
				},
			},
		},
		{
			Code: "/[A\u200D\\c]/;",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "zwj",
				Line:      1,
				Column:    3,
				EndLine:   1,
				EndColumn: 6,
			}},
		},
		// Valid ES2024 v-flag ClassSetExpression forms containing misleading classes.
		{
			Code: `/[[a-z]--[👶🏻]]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		{
			Code: `/[a&&[👶🏻]]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
			}},
		},
		{
			Code: `/[a-b[👶🏻]]/v`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "emojiModifier",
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
