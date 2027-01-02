package no_implicit_coercion

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoImplicitCoercion(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoImplicitCoercionRule,
		[]rule_tester.ValidTestCase{
			// Idiomatic replacements (what the rule recommends).
			{Code: `Boolean(foo)`},
			{Code: `foo.indexOf(1) !== -1`},
			{Code: `Number(foo)`},
			{Code: `parseInt(foo)`},
			{Code: `parseFloat(foo)`},
			{Code: `String(foo)`},

			// Single unary/binary operator on non-coerce target.
			{Code: `!foo`},
			{Code: `~foo`},
			{Code: `-foo`},
			{Code: `+1234`},
			{Code: `-1234`},
			{Code: `- -1234`},
			{Code: `+Number(lol)`},
			{Code: `-parseFloat(lol)`},

			// Multiplicative chains that aren't `1 * non-numeric`.
			{Code: `2 * foo`},
			{Code: `1 * 1234`},
			{Code: `123 - 0`},
			{Code: `1 * Number(foo)`},
			{Code: `1 * parseInt(foo)`},
			{Code: `1 * parseFloat(foo)`},
			{Code: `Number(foo) * 1`},
			{Code: `Number(foo) - 0`},
			{Code: `parseInt(foo) * 1`},
			{Code: `parseFloat(foo) * 1`},
			{Code: `- -Number(foo)`},
			{Code: `1 * 1234 * 678 * Number(foo)`},
			{Code: `1 * 1234 * 678 * parseInt(foo)`},
			{Code: `(1 - 0) * parseInt(foo)`},
			{Code: `1234 * 1 * 678 * Number(foo)`},
			{Code: `1234 * 1 * Number(foo) * Number(bar)`},
			{Code: `1234 * 1 * Number(foo) * parseInt(bar)`},
			{Code: `1234 * 1 * Number(foo) * parseFloat(bar)`},
			{Code: `1234 * 1 * parseInt(foo) * parseFloat(bar)`},
			{Code: `1234 * 1 * parseInt(foo) * Number(bar)`},
			{Code: `1234 * 1 * parseFloat(foo) * Number(bar)`},
			{Code: `1234 * Number(foo) * 1 * Number(bar)`},
			{Code: `1234 * parseInt(foo) * 1 * Number(bar)`},
			{Code: `1234 * parseFloat(foo) * 1 * parseInt(bar)`},
			{Code: `1234 * parseFloat(foo) * 1 * Number(bar)`},
			{Code: `(- -1234) * (parseFloat(foo) - 0) * (Number(bar) - 0)`},
			{Code: `1234*foo*1`},
			{Code: `1234*1*foo`},
			{Code: `1234*bar*1*foo`},
			{Code: `1234*1*foo*bar`},
			{Code: `1234*1*foo*Number(bar)`},
			{Code: `1234*1*Number(foo)*bar`},
			{Code: `1234*1*parseInt(foo)*bar`},
			{Code: `0 + foo`},
			{Code: `~foo.bar()`},

			// String concatenation with a non-empty literal is fine.
			{Code: `foo + 'bar'`},
			{Code: "foo + `${bar}`"},

			// Option toggles — rule types individually disabled.
			{Code: `!!foo`, Options: []any{map[string]interface{}{"boolean": false}}},
			{Code: `~foo.indexOf(1)`, Options: []any{map[string]interface{}{"boolean": false}}},
			{Code: `+foo`, Options: []any{map[string]interface{}{"number": false}}},
			{Code: `-(-foo)`, Options: []any{map[string]interface{}{"number": false}}},
			{Code: `foo - 0`, Options: []any{map[string]interface{}{"number": false}}},
			{Code: `1*foo`, Options: []any{map[string]interface{}{"number": false}}},
			{Code: `""+foo`, Options: []any{map[string]interface{}{"string": false}}},
			{Code: `foo += ""`, Options: []any{map[string]interface{}{"string": false}}},

			// Allowlist entries.
			{Code: `var a = !!foo`, Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"!!"}}}},
			{Code: `var a = ~foo.indexOf(1)`, Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"~"}}}},
			{Code: `var a = ~foo`, Options: []any{map[string]interface{}{"boolean": true}}},
			{Code: `var a = 1 * foo`, Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"*"}}}},
			{Code: `- -foo`, Options: []any{map[string]interface{}{"number": true, "allow": []interface{}{"- -"}}}},
			{Code: `foo - 0`, Options: []any{map[string]interface{}{"number": true, "allow": []interface{}{"-"}}}},
			{Code: `var a = +foo`, Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"+"}}}},
			{Code: `var a = "" + foo`, Options: []any{map[string]interface{}{"boolean": true, "string": true, "allow": []interface{}{"+"}}}},

			// https://github.com/eslint/eslint/issues/7057 — both operands already string.
			{Code: `'' + 'foo'`},
			{Code: "`` + 'foo'"},
			{Code: "'' + `${foo}`"},
			{Code: `'foo' + ''`},
			{Code: "'foo' + ``"},
			{Code: "`${foo}` + ''"},
			{Code: `foo += 'bar'`},
			{Code: "foo += `${bar}`"},

			// disallowTemplateShorthand: non-shorthand templates don't trigger.
			{Code: "`a${foo}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			{Code: "`${foo}b`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			{Code: "`${foo}${bar}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			{Code: "tag`${foo}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			// Default is off.
			{Code: "`${foo}`"},
			{Code: "`${foo}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": false}}},
			{Code: `+42`},

			// https://github.com/eslint/eslint/issues/14623 — String(...) operand is already string.
			{Code: `'' + String(foo)`},
			{Code: `String(foo) + ''`},
			{Code: "`` + String(foo)"},
			{Code: "String(foo) + ``"},
			{Code: "`${'foo'}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			{Code: "`${`foo`}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			{Code: "`${String(foo)}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},

			// https://github.com/eslint/eslint/issues/16373 — fraction-of-one pattern.
			{Code: `console.log(Math.PI * 1/4)`},
			{Code: `a * 1 / 2`},
			{Code: `a * 1 / b`},

			// Parenthesised callee — ESLint treats `(Number)(x)` as numeric and
			// `(String)(x)` as string, since parens are transparent.
			{Code: `+(Number)(foo)`},
			{Code: `- -(Number)(foo)`},
			{Code: `(Number)(foo) * 1`},
			{Code: `(Number)(foo) - 0`},
			{Code: `'' + (String)(foo)`},
			{Code: `(String)(foo) + ''`},
			{Code: "`` + (String)(foo)"},
			{Code: "(String)(foo) + ``"},
			{Code: "`${(String)(foo)}`", Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}}},
			// Doubly-parenthesised callee.
			{Code: `+((Number))(foo)`},
		},
		[]rule_tester.InvalidTestCase{
			// !!foo — fix applied when Boolean not shadowed. Autofix cases have
			// no suggestions (ESLint drops the suggestion when `shouldFix`).
			{
				Code:   `!!foo`,
				Output: []string{`Boolean(foo)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			{
				Code:   `!!(foo + bar)`,
				Output: []string{`Boolean(foo + bar)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Boolean shadowed — suggestion only, no autofix.
			{
				Code: `!!(foo + bar); var Boolean = null;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Boolean(foo + bar); var Boolean = null;`},
						},
					},
				},
			},
			// Config `off` un-declares `Boolean` — same downgrade to suggestion
			// (ESLint's `booleanExists` check); the report itself is unaffected.
			{
				Code:    `!!foo`,
				Globals: map[string]any{"Boolean": "off"},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Boolean(foo)`},
						},
					},
				},
			},
			// ~foo.indexOf(x) — no fix, no suggestion (reported only).
			{
				Code: `~foo.indexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			{
				Code: `~foo.bar.indexOf(2)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// +foo — suggestion only.
			{
				Code: `+foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `-(-foo)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `+foo.bar`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo.bar)`},
						},
					},
				},
			},
			// Multiply by 1.
			{
				Code: `1*foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `foo*1`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `1*foo.bar`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo.bar)`},
						},
					},
				},
			},
			// Subtract 0.
			{
				Code: `foo.bar-0`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo.bar)`},
						},
					},
				},
			},
			// "" + x / x + "".
			{
				Code: `""+foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			{
				Code: "``+foo",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			{
				Code: `foo+""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			{
				Code: "foo+``",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			{
				Code: `""+foo.bar`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo.bar)`},
						},
					},
				},
			},
			{
				Code: "``+foo.bar",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo.bar)`},
						},
					},
				},
			},
			{
				Code: `foo.bar+""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo.bar)`},
						},
					},
				},
			},
			{
				Code: "foo.bar+``",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo.bar)`},
						},
					},
				},
			},
			// Template shorthand.
			{
				Code:    "`${foo}`",
				Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			// x += "".
			{
				Code: `foo += ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `foo = String(foo)`},
						},
					},
				},
			},
			{
				Code: "foo += ``",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `foo = String(foo)`},
						},
					},
				},
			},
			// allow list doesn't suppress a different operator.
			{
				Code:    `var a = !!foo`,
				Output:  []string{`var a = Boolean(foo)`},
				Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"~"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 9},
				},
			},
			{
				Code:    `var a = ~foo.indexOf(1)`,
				Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"!!"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 9},
				},
			},
			{
				Code:    `var a = 1 * foo`,
				Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"+"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 9,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `var a = Number(foo)`},
						},
					},
				},
			},
			{
				Code:    `var a = +foo`,
				Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"*"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 9,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `var a = Number(foo)`},
						},
					},
				},
			},
			{
				Code:    `var a = "" + foo`,
				Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"*"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 9,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `var a = String(foo)`},
						},
					},
				},
			},
			{
				Code:    "var a = `` + foo",
				Options: []any{map[string]interface{}{"boolean": true, "allow": []interface{}{"*"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 9,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `var a = String(foo)`},
						},
					},
				},
			},
			// typeof+foo — leading-space handling keeps output lexable.
			{
				Code: `typeof+foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 7,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `typeof Number(foo)`},
						},
					},
				},
			},
			{
				Code: `typeof +foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 8,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `typeof Number(foo)`},
						},
					},
				},
			},
			// BigInt operand: `'' + 1n` still flagged (1n is not isNumeric).
			{
				Code: `let x ='' + 1n;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 8,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `let x =String(1n);`},
						},
					},
				},
			},
			// Optional chaining — `>= 0` recommendation.
			{
				Code: `~foo?.indexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Parens around the optional chain callee break the chain — `!== -1`.
			{
				Code: `~(foo?.indexOf)(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Fraction-of-one regression cases (issue 16373).
			{
				Code: `1 * a / 2`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(a) / 2`},
						},
					},
				},
			},
			{
				Code: `(a * 1) / 2`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 2,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `(Number(a)) / 2`},
						},
					},
				},
			},
			{
				Code: `a * 1 / (b * 1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `a * 1 / (Number(b))`},
						},
					},
				},
			},
			{
				Code: `a * 1 + 2`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(a) + 2`},
						},
					},
				},
			},

			// --- Additional edge cases: parenthesised variants ---

			// `!!` with parens between the two `!`s (transparent in ESLint).
			{
				Code:   `!(!foo)`,
				Output: []string{`Boolean(foo)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Deeply nested parens between `!`s.
			{
				Code:   `!((!foo))`,
				Output: []string{`Boolean(foo)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// `!!` on a parenthesised inner — recommendation drops the parens.
			{
				Code:   `!!((foo))`,
				Output: []string{`Boolean(foo)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Triple negation: the outer `!!` (`!!` of `!foo`) and the middle
			// `!!` (`!!foo`) each match, same as ESLint.
			{
				Code:   `!!!foo`,
				Output: []string{`Boolean(!foo)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
					{MessageId: "implicitCoercion", Line: 1, Column: 2},
				},
			},
			// TS `as` expression wrapped in `!!` — target text keeps the cast.
			{
				Code:   `!!(foo as any)`,
				Output: []string{`Boolean(foo as any)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},

			// `~indexOf` variants.
			{
				Code: `~foo.lastIndexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			{
				Code: `~foo['indexOf'](1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			{
				Code: "~foo[`indexOf`](1)",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Outer parens around the call argument.
			{
				Code: `~(foo.indexOf(1))`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Optional call: `?.(` on the call itself — still an optional chain.
			{
				Code: `~foo.indexOf?.(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Chained member before `.indexOf` with optional access — chain flag propagates.
			{
				Code: `~foo?.bar.indexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},

			// `+foo` with parens.
			{
				Code: `+(foo)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			// `+` on BigInt (not isNumeric) — still reported; `Number(1n)` throws
			// at runtime but that mirrors ESLint's behavior exactly.
			{
				Code: `+1n`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(1n)`},
						},
					},
				},
			},
			// Stacked `+`: both are reported independently.
			{
				Code: `+ +foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(+foo)`},
						},
					},
					{
						MessageId: "implicitCoercion", Line: 1, Column: 3,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `+ Number(foo)`},
						},
					},
				},
			},
			// `- -` with inner parens.
			{
				Code: `-(- foo)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			// `- -` with double parens.
			{
				Code: `-((-foo))`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},

			// `*1` / `1*` with parens around the numeric or operand.
			{
				Code: `(1) * foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `foo * (1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			// Normalized numeric literals (1.0, 0x1, 1e0).
			{
				Code: `1.0 * foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `0x1 * foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `1e0 * foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			// Stacked `*1`: inner is flagged but outer (non-literal chain) isn't.
			{
				Code: `1 * foo * 1`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo) * 1`},
						},
					},
				},
			},

			// `- 0` with parens on operand (node replaced whole, parens absorbed).
			{
				Code: `(foo) - 0`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `foo - (0)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			// Normalized zero (0.0, 0x0).
			{
				Code: `foo - 0.0`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},
			{
				Code: `foo - 0x0`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo)`},
						},
					},
				},
			},

			// `"" + x` with parens on operand — parens dropped in recommendation.
			{
				Code: `"" + (foo)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			{
				Code: `(foo) + ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			// Member access / element access.
			{
				Code: `obj.prop + ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(obj.prop)`},
						},
					},
				},
			},
			{
				Code: `arr[0] + ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(arr[0])`},
						},
					},
				},
			},
			// "" + (x + y) — parens preserved in the inner expression text.
			{
				Code: `"" + (foo + bar)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo + bar)`},
						},
					},
				},
			},

			// `` `${expr}` `` variants.
			{
				Code:    "`${foo.bar}`",
				Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo.bar)`},
						},
					},
				},
			},
			// Parens around the interpolated expression — stripped in output.
			{
				Code:    "`${(foo)}`",
				Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			// Nested coercion: outer template is a string (inner template counts as
			// string type), so only the inner `` `${foo}` `` is flagged.
			{
				Code:    "`${`${foo}`}`",
				Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 4,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: "`${String(foo)}`"},
						},
					},
				},
			},

			// `+=` with parens or member targets.
			{
				Code: `obj.prop += ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `obj.prop = String(obj.prop)`},
						},
					},
				},
			},
			{
				Code: `arr[0] += ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `arr[0] = String(arr[0])`},
						},
					},
				},
			},

			// Scope/shadowing edge cases for `!!`.
			{
				// Shadowed in a function — suggestion only.
				Code: `function f() { var Boolean = 1; return !!foo; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 40,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `function f() { var Boolean = 1; return Boolean(foo); }`},
						},
					},
				},
			},
			{
				// Shadowed by a block-scoped let — suggestion only.
				Code: `{ let Boolean = 1; !!foo; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 20,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `{ let Boolean = 1; Boolean(foo); }`},
						},
					},
				},
			},
			{
				// Shadowing in an enclosing scope outside the block — autofix
				// applies because the reference is not shadowed where it appears.
				Code:   `{ let Boolean = 1; } !!foo;`,
				Output: []string{`{ let Boolean = 1; } Boolean(foo);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 22},
				},
			},

			// Mixed/nested coercion chains (each inner pattern reported).
			{
				// `"" + foo + bar` parses as `("" + foo) + bar`; the inner is
				// the coercion, the outer is plain concatenation.
				Code: `"" + foo + bar`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo) + bar`},
						},
					},
				},
			},
			{
				// `!!foo && !!bar` — both outer `!!` patterns are reported.
				Code:   `!!foo && !!bar`,
				Output: []string{`Boolean(foo) && Boolean(bar)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
					{MessageId: "implicitCoercion", Line: 1, Column: 10},
				},
			},
			// `!!` inside a conditional — each branch reported independently.
			{
				Code:   `cond ? !!foo : !!bar`,
				Output: []string{`cond ? Boolean(foo) : Boolean(bar)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 8},
					{MessageId: "implicitCoercion", Line: 1, Column: 16},
				},
			},
			// `!!` in an arrow body.
			{
				Code:   `const f = x => !!x;`,
				Output: []string{`const f = x => Boolean(x);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 16},
				},
			},
			// `- -` applied to a call result (non-numeric wrapper).
			{
				Code: `- -foo()`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo())`},
						},
					},
				},
			},
			// `- -` with inner numeric: skipped (no coercion needed).
			// (Already covered as valid: `- -1234`, `- -Number(foo)`.)

			// String concat inside a larger chain — ensure the outer (which
			// treats the left side as a non-string BinaryExpression) isn't
			// flagged; only the inner `"" + foo` is.
			{
				Code: `"" + foo + bar + baz`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo) + bar + baz`},
						},
					},
				},
			},

			// Multiply inside a division chain that doesn't form a `(x*1)/y`
			// fraction — the inner `x*1` is still coercion.
			{
				Code: `x * 1 * y / z`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						// inner `x * 1`: parent is `* y`, not `/`, so fraction
						// check fails and we report.
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(x) * y / z`},
						},
					},
				},
			},

			// Optional chain variants for the `~` pattern — recommendation text
			// keeps the callee intact.
			{
				Code: `~foo?.bar.indexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},

			// --- More nesting: coercion patterns inside other expression contexts ---

			// `!!` inside object property value.
			{
				Code:   `const o = { a: !!foo };`,
				Output: []string{`const o = { a: Boolean(foo) };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 16},
				},
			},
			// `!!` inside destructuring default.
			{
				Code:   `const { x = !!foo } = obj;`,
				Output: []string{`const { x = Boolean(foo) } = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 13},
				},
			},
			// `!!` inside spread in array literal.
			{
				Code:   `const a = [...!!foo];`,
				Output: []string{`const a = [...Boolean(foo)];`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 15},
				},
			},
			// `!!` over non-null assertion (TS-specific node, preserved verbatim).
			{
				Code:   `!!(foo!)`,
				Output: []string{`Boolean(foo!)`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},

			// `"" + foo` inside a template — inner BinExpr is flagged.
			{
				Code: "`${'' + foo}`",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 4,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: "`${String(foo)}`"},
						},
					},
				},
			},

			// `*1` multiplied with BigInt on the other side — non-numeric so reported.
			{
				Code: `1n * 1`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(1n)`},
						},
					},
				},
			},

			// `+` on a call result (non-numeric) — still flagged.
			{
				Code: `+foo()`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `Number(foo())`},
						},
					},
				},
			},

			// Both `(x * 1)` and `(y * 1)` parenthesised — neither qualifies as
			// a fraction-of-one, so both are reported.
			{
				Code: `(a * 1) * (b * 1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 2,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `(Number(a)) * (b * 1)`},
						},
					},
					{
						MessageId: "implicitCoercion", Line: 1, Column: 12,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `(a * 1) * (Number(b))`},
						},
					},
				},
			},

			// --- Remaining corner cases ---

			// `Boolean` shadowed as a function parameter — suggestion only.
			{
				Code: `function f(Boolean) { return !!foo; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 30,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `function f(Boolean) { return Boolean(foo); }`},
						},
					},
				},
			},
			// `"" + foo + ""` — parses as `("" + foo) + ""`; both layers match
			// ESLint's literal check (outer's left is a BinaryExpression, which
			// isStringType does not recognize as string), so both are reported.
			{
				Code: `"" + foo + ""`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo) + ""`},
						},
					},
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String("" + foo)`},
						},
					},
				},
			},
			// Template shorthand with a trailing line-continuation (cooked tail
			// still empty, so the shorthand pattern applies).
			{
				Code:    "`${foo}\\\n`",
				Options: []any{map[string]interface{}{"disallowTemplateShorthand": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `String(foo)`},
						},
					},
				},
			},
			// `!!` on an awaited expression — flagged, inner text preserved.
			{
				Code:   `async function f() { return !!(await g()); }`,
				Output: []string{`async function f() { return Boolean(await g()); }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 29},
				},
			},
			// `~` on `indexOf` applied to a call-result receiver.
			{
				Code: `~foo().indexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// `~` with parens around the non-optional callee.
			{
				Code: `~(foo.indexOf)(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// Computed property key wrapped in parens — ESLint treats parens
			// transparently in the `isSpecificMemberAccess` check.
			{
				Code: `~foo[('indexOf')](1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			{
				Code: "~foo[(`lastIndexOf`)](1)",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "implicitCoercion", Line: 1, Column: 1},
				},
			},
			// `Boolean` shadowed by a class name at the top level — suggestion only.
			{
				Code: `class Boolean {} !!foo;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 18,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `class Boolean {} Boolean(foo);`},
						},
					},
				},
			},
			// `Boolean` shadowed by a namespace at the top level — suggestion only.
			{
				Code: `namespace Boolean {} !!foo;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 22,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `namespace Boolean {} Boolean(foo);`},
						},
					},
				},
			},
			// Keyword adjacency: `void+foo` — fix must keep a separating space.
			{
				Code: `void+foo`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 5,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `void Number(foo)`},
						},
					},
				},
			},
			// `~` applied to `+call.indexOf(...)` — the outer `~` doesn't match
			// (operand isn't a CallExpression), but the inner `+call` does.
			{
				Code: `~+foo.indexOf(1)`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion", Line: 1, Column: 2,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `~Number(foo.indexOf(1))`},
						},
					},
				},
			},
		},
	)
}

func TestNoImplicitCoercionEditDemand(t *testing.T) {
	// Include spaced, tight-touching suggestion (`typeof+foo`, `return~...`),
	// and autofix (`!!foo`) cases followed by padding lines to verify deferred
	// edit builders respect EditDemand and produce identical diagnostics.
	source := "const found = ~items.indexOf(x);\nfunction f() { return~items.indexOf(x); }\ntypeof+foo;\n!!foo;\n" +
		strings.Repeat("work();\n", 200)
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	compilerProgram, sourceFile, err := helper.CreateTestProgram(source, "edit-demand.ts", "tsconfig.json")
	if err != nil || sourceFile == nil {
		t.Fatalf("CreateTestProgram failed: err=%v, sourceFile=%v", err, sourceFile)
	}
	sourceProgram := lintprogram.NewFromCompiler(compilerProgram)

	lintWithDemand := func(demand rule.EditDemand) []rule.RuleDiagnostic {
		var got []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: sourceProgram,
			File:    sourceFile.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoImplicitCoercionRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoImplicitCoercionRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) { got = append(got, d) },
			},
		})
		return got
	}

	all := lintWithDemand(rule.EditDemandAll)
	if len(all) != 4 {
		t.Fatalf("EditDemandAll diagnostics = %d, want 4", len(all))
	}
	for _, demand := range []rule.EditDemand{
		rule.EditDemandNone,
		rule.EditDemandAutofix,
		rule.EditDemandSuggestion,
		rule.EditDemandAll,
	} {
		got := lintWithDemand(demand)
		if len(got) != len(all) {
			t.Fatalf("demand %d: got %d diagnostics, want %d", demand, len(got), len(all))
		}
		for i, diag := range got {
			want := all[i]
			if diag.Range != want.Range || !reflect.DeepEqual(diag.Message, want.Message) || diag.Severity != want.Severity {
				t.Errorf("demand %d, diag %d: diagnostic identity changed", demand, i)
			}
			wantFix := i == 3 && demand&rule.EditDemandAutofix != 0
			wantSuggestion := i == 2 && demand&rule.EditDemandSuggestion != 0
			if (diag.FixesPtr != nil) != wantFix {
				t.Errorf("demand %d, diag %d: FixesPtr present=%v, want %v", demand, i, diag.FixesPtr != nil, wantFix)
			}
			if (diag.Suggestions != nil) != wantSuggestion {
				t.Errorf("demand %d, diag %d: Suggestions present=%v, want %v", demand, i, diag.Suggestions != nil, wantSuggestion)
			}
		}
	}
	// Verify tight-touching keyword spacing on `typeof+foo;` suggestion.
	if all[2].Suggestions == nil || len(*all[2].Suggestions) != 1 {
		t.Fatalf("expected 1 suggestion for typeof+foo, got %+v", all[2].Suggestions)
	}
	out, _, fixed := engine.ApplyRuleFixes(source, (*all[2].Suggestions)[:1])
	if !fixed || !strings.Contains(out, "typeof Number(foo);") {
		t.Fatalf("typeof+foo suggestion output missing spaced Number(foo): %q", out[:min(len(out), 120)])
	}
}

func TestNoImplicitCoercionTightLogicalChainLinear(t *testing.T) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())

	var alloc4096, alloc8192 uint64
	for _, terms := range []int{4096, 8192} {
		var b strings.Builder
		b.WriteString("const selected=")
		starts := make([]int, terms)
		ends := make([]int, terms)
		for i := range terms {
			if i > 0 {
				b.WriteString("||")
			}
			starts[i] = b.Len()
			fmt.Fprintf(&b, "+v%d", i)
			ends[i] = b.Len()
		}
		b.WriteString(";typeof+foo;")
		code := b.String()

		rawProgram, sourceFile, err := helper.CreateTestProgram(code, "tight_chain.ts", "tsconfig.json")
		if err != nil {
			t.Fatalf("CreateTestProgram(%d): %v", terms, err)
		}
		prog := lintprogram.NewFromCompiler(rawProgram)

		var diags []rule.RuleDiagnostic
		runtime.GC()
		var memBefore, memAfter runtime.MemStats
		runtime.ReadMemStats(&memBefore)
		startTime := time.Now()
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: prog,
			File:    sourceFile.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoImplicitCoercionRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoImplicitCoercionRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
			},
		})
		elapsed := time.Since(startTime)
		runtime.ReadMemStats(&memAfter)
		delta := memAfter.TotalAlloc - memBefore.TotalAlloc

		if len(diags) != terms+1 {
			t.Fatalf("terms=%d: got %d diagnostics, want %d", terms, len(diags), terms+1)
		}
		for i := range terms {
			d := diags[i]
			wantRange := core.NewTextRange(starts[i], ends[i])
			if d.Range != wantRange {
				t.Fatalf("terms=%d diag %d range = %v, want %v", terms, i, d.Range, wantRange)
			}
			if d.FixesPtr != nil {
				t.Fatalf("terms=%d diag %d unexpectedly attached autofix", terms, i)
			}
			if d.Suggestions == nil || len(*d.Suggestions) != 1 || len((*d.Suggestions)[0].FixesArr) != 1 {
				t.Fatalf("terms=%d diag %d unexpected suggestions: %+v", terms, i, d.Suggestions)
			}
			fix := (*d.Suggestions)[0].FixesArr[0]
			wantText := fmt.Sprintf("Number(v%d)", i)
			if fix.Range != wantRange || fix.Text != wantText {
				t.Fatalf("terms=%d diag %d suggestion fix = (%v, %q), want (%v, %q)", terms, i, fix.Range, fix.Text, wantRange, wantText)
			}
		}
		// Verify `typeof+foo;` at the end still prepends a leading space.
		last := diags[terms]
		if last.Suggestions == nil || len(*last.Suggestions) != 1 || len((*last.Suggestions)[0].FixesArr) != 1 ||
			(*last.Suggestions)[0].FixesArr[0].Text != " Number(foo)" {
			t.Fatalf("terms=%d typeof+foo suggestion = %+v, want %q", terms, last.Suggestions, " Number(foo)")
		}

		t.Logf("terms=%d input=%d B elapsed=%v TotalAlloc=%.2f MiB",
			terms, len(code), elapsed, float64(delta)/(1<<20))
		if terms == 4096 {
			alloc4096 = delta
		} else {
			alloc8192 = delta
		}
	}

	if alloc4096 > 0 && alloc8192 > alloc4096*3 {
		t.Fatalf("tight logical chain allocations grew faster than linearly: 4096=%.2f MiB, 8192=%.2f MiB",
			float64(alloc4096)/(1<<20), float64(alloc8192)/(1<<20))
	}
}
