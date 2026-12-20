// Ported from eslint-plugin-unicorn v81.0.2 (MIT).
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/require-spread-parentheses.js
package require_spread_parentheses_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/require_spread_parentheses"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func spreadParenError(line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: "require-spread-parentheses",
		Message:   "Wrap the spread argument in parentheses.",
		Line:      line,
		Column:    column,
		EndLine:   endLine,
		EndColumn: endColumn,
	}
}

func TestRequireSpreadParenthesesUpstreamSnapshot(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &require_spread_parentheses.RequireSpreadParenthesesRule,
		[]rule_tester.ValidTestCase{
			{Code: "const object = {a, ...(x && y)};", FileName: "example.js"},
			{Code: "const array = [a, ...((x ? y : z))];", FileName: "example.js"},
			{Code: "fn(...(first + second));", FileName: "example.js"},
			{Code: "fn(...source?.values());", FileName: "example.js"},
			{Code: "const object = {...{value: first + second}};", FileName: "example.js"},
			{Code: "const [first, ...rest] = values;", FileName: "example.js"},
			{Code: "const object = {...(first, second)};", FileName: "example.js"},
			{Code: "const object = {...(await load())};", FileName: "example.js"},
			{Code: "fn(...(args ??= fallback));", FileName: "example.js"},
			{Code: "<Component {...(condition ? first : second)} />;", FileName: "example.jsx"},
			{Code: "fn(...(source as string[]));", FileName: "example.ts"},
			{Code: "<Component {...await load()} />;", FileName: "example.jsx"},
			{Code: "function* render() { return <Component {...yield props} />; }", FileName: "example.jsx"},
			// Skipped: rslint does not support vue-eslint-parser or Vue SFC templates.
			{Code: `<template><Component :items="[...&#40;primary || fallback&#41;]" /></template>`, FileName: "example.vue", Skip: true},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     "const object = {a, ...x && y};",
				FileName: "example.js",
				Output:   []string{"const object = {a, ...(x && y)};"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 23, 1, 29)},
			},
			{
				Code:     "const array = [a, ...x ? y : z];",
				FileName: "example.js",
				Output:   []string{"const array = [a, ...(x ? y : z)];"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 22, 1, 31)},
			},
			{
				Code:     "fn?.(...first ?? second);",
				FileName: "example.js",
				Output:   []string{"fn?.(...(first ?? second));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 9, 1, 24)},
			},
			{
				Code:     "new Example(...first + second);",
				FileName: "example.js",
				Output:   []string{"new Example(...(first + second));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 30)},
			},
			{
				Code:     "fn(...(first) || (second));",
				FileName: "example.js",
				Output:   []string{"fn(...((first) || (second)));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 26)},
			},
			{
				Code:     "fn(...// choose\r\n  first ?? /* fallback */ second /* keep */);",
				FileName: "example.js",
				Output:   []string{"fn(...(// choose\r\n  first ?? /* fallback */ second) /* keep */);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 3, 2, 33)},
			},
			{
				Code:     "fn(.../** @type {string} */ /* keep */ first + second);",
				FileName: "example.js",
				Output:   []string{"fn(...(/** @type {string} */ /* keep */ first + second));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 40, 1, 54)},
			},
			{
				Code:     "<Component {...condition && props} />;",
				FileName: "example.jsx",
				Output:   []string{"<Component {...(condition && props)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 34)},
			},
			{
				Code:     "fn(...(first as string[]) ?? second!);",
				FileName: "example.ts",
				Output:   []string{"fn(...((first as string[]) ?? second!));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 37)},
			},
			{
				Code:     "fn(...args = load());",
				FileName: "example.js",
				Output:   []string{"fn(...(args = load()));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 20)},
			},
			{
				Code:     "fn(...args ??= fallback);",
				FileName: "example.js",
				Output:   []string{"fn(...(args ??= fallback));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 24)},
			},
			{
				Code:     "const letters = [...prefix + suffix as string];",
				FileName: "example.ts",
				Output:   []string{"const letters = [...(prefix + suffix as string)];"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 21, 1, 46)},
			},
			{
				Code:     "fn(...source satisfies string[]);",
				FileName: "example.ts",
				Output:   []string{"fn(...(source satisfies string[]));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 32)},
			},
			{
				Code:     "const object = {...await load()};",
				FileName: "example.js",
				Output:   []string{"const object = {...(await load())};"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 20, 1, 32)},
			},
			{
				Code:     "function* collect() { return [...yield* source]; }",
				FileName: "example.js",
				Output:   []string{"function* collect() { return [...(yield* source)]; }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 34, 1, 47)},
			},
			{
				Code:     "function* collect() { return fn(...yield); }",
				FileName: "example.js",
				Output:   []string{"function* collect() { return fn(...(yield)); }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 36, 1, 41)},
			},
			{
				Code:     "fn(...<string[]>source);",
				FileName: "example.ts",
				Output:   []string{"fn(...(<string[]>source));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 23)},
			},
			{
				Code:     "<Component {...record(), props} />;",
				FileName: "example.tsx",
				Output:   []string{"<Component {...(record(), props)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 31)},
			},
			// Skipped: rslint does not support vue-eslint-parser or Vue SFC templates.
			{
				Code:     `<script setup>const items = [...primary ?? fallback];</script>` + "\n" + `<template><Component :items="[...primary ?? fallback]" /></template>`,
				FileName: "example.vue",
				Skip:     true,
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 33, 1, 52), spreadParenError(2, 34, 2, 53)},
			},
			// Skipped: rslint does not support vue-eslint-parser or Vue SFC templates.
			{
				Code:     `<template><Component v-bind="{...flag &amp;&amp; props}" /></template>`,
				FileName: "example.vue",
				Skip:     true,
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 34, 1, 55)},
			},
		},
	)
}

func TestRequireSpreadParenthesesUpstreamExplicit(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &require_spread_parentheses.RequireSpreadParenthesesRule,
		[]rule_tester.ValidTestCase{},
		[]rule_tester.InvalidTestCase{
			{
				Code:     "fn(... items ?? fallback);",
				FileName: "example.js",
				Output:   []string{"fn(... (items ?? fallback));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 8, 1, 25)},
			},
			{
				Code:     "const values = [...\n// @ts-expect-error: Intentionally non-iterable.\n1 + 2];",
				FileName: "example.ts",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 1, 3, 6)},
			},
			{
				Code:     "const values = [\n// @ts-expect-error: Intentionally non-iterable.\n...1 + 2];",
				FileName: "example.ts",
				Output:   []string{"const values = [\n// @ts-expect-error: Intentionally non-iterable.\n...(1 + 2)];"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 4, 3, 9)},
			},
			{
				Code:     "const values = [...\n/* explanation */\n/* @ts-ignore */\n1 + 2];",
				FileName: "example.js",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(4, 1, 4, 6)},
			},
			// Upstream nodeTest: fixes both spread arguments when their fixes overlap.
			{
				Code:     "fn(...condition ? [...first || second] : third);",
				FileName: "example.js",
				Output: []string{
					"fn(...(condition ? [...first || second] : third));",
					"fn(...(condition ? [...(first || second)] : third));",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 7, 1, 47),
					spreadParenError(1, 23, 1, 38),
				},
			},
		},
	)
}
