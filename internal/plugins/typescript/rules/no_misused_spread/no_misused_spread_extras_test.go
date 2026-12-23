package no_misused_spread

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoMisusedSpreadSuggestionTokenBoundariesAndComments(t *testing.T) {
	const prefix = "const map = new Map<string, number>();\n"
	cases := []struct {
		code, output string
		tsx          bool
	}{
		// Whole-object replacement must keep the preceding keyword separate.
		{code: "function f(){return{ ...map };}", output: "function f(){return Object.fromEntries(map);}"},
		{code: "function f(){throw{ ...map };}", output: "function f(){throw Object.fromEntries(map);}"},
		{code: "function* f(){yield{ ...map };}", output: "function* f(){yield Object.fromEntries(map);}"},
		{code: "switch (1) { case{ ...map }: break; }", output: "switch (1) { case Object.fromEntries(map): break; }"},
		{code: "export default{ ...map };", output: "export default Object.fromEntries(map);"},
		{code: `function f(){return{
...map
};}`, output: "function f(){return Object.fromEntries(map);}"},
		// Preserve comments and line endings, including directives and ASI boundaries.
		{code: "const o={ /*leading*/...map };", output: "const o=( /*leading*/Object.fromEntries(map) );"},
		{code: "const o={ .../*argument*/map };", output: "const o=( Object.fromEntries(/*argument*/map) );"},
		{code: "const o={ ...( /*parentheses*/map) };", output: "const o=( Object.fromEntries(( /*parentheses*/map)) );"},
		{code: "const o={ ...map/*trailing*/ };", output: "const o=( Object.fromEntries(map)/*trailing*/ );"},
		{code: "const o={ ...map,/*trailing comma*/ };", output: "const o=( Object.fromEntries(map)/*trailing comma*/ );"},
		{code: `const o={
// leading
...map
};`, output: `const o=(
// leading
Object.fromEntries(map)
);`},
		{code: `const o={
...// argument
map
};`, output: `const o=(
Object.fromEntries(// argument
map)
);`},
		{code: `const o={ ...map // trailing
};`, output: `const o=( Object.fromEntries(map) // trailing
);`},
		{code: `function f(){return{ // keep return on this line
...map };}`, output: `function f(){return( // keep return on this line
Object.fromEntries(map) );}`},
		{code: `function f(){throw{ // keep throw on this line
...map };}`, output: `function f(){throw( // keep throw on this line
Object.fromEntries(map) );}`},
		{code: `function* f(){yield{ // keep yield on this line
...map };}`, output: `function* f(){yield( // keep yield on this line
Object.fromEntries(map) );}`},
		{code: "const o={...map/*before comma*/,};", output: "const o=(Object.fromEntries(map)/*before comma*/);"},
		{code: `const o={...map, // after comma
};`, output: `const o=(Object.fromEntries(map) // after comma
);`},
		{code: `const o={ /* eslint-disable no-debugger */ ...map };
debugger;`, output: `const o=( /* eslint-disable no-debugger */ Object.fromEntries(map) );
debugger;`},
		{code: "const o={\r\n// keep CRLF\r\n...map\r\n};", output: "const o=(\r\n// keep CRLF\r\nObject.fromEntries(map)\r\n);"},
		{code: "const emoji=\"😀\";const o={/*keep*/...map};", output: "const emoji=\"😀\";const o=(/*keep*/Object.fromEntries(map));"},
		// Controls: untouched trivia and comments already inside the expression.
		{code: "const o={a:1,.../*keep*/map};", output: "const o={a:1,.../*keep*/Object.fromEntries(map)};"},
		{code: "const c=<C {...(/*keep*/map)}/>;", output: "const c=<C {...(/*keep*/Object.fromEntries(map))}/>;", tsx: true},
		{code: "const o={...new Map(/*keep*/)};", output: "const o=Object.fromEntries(new Map(/*keep*/));"},
		{code: "const o={...(true /*condition*/ ? map : map)};", output: "const o=Object.fromEntries((true /*condition*/ ? map : map));"},
		{code: "const o={...new Map([[\"/*not a comment*/\",1]])};", output: "const o=Object.fromEntries(new Map([[\"/*not a comment*/\",1]]));"},
		{code: "const o={...new Map([[/\\/\\*/.source,1]])};", output: "const o=Object.fromEntries(new Map([[/\\/\\*/.source,1]]));"},
	}
	invalid := make([]rule_tester.InvalidTestCase, 0, len(cases))
	for _, test := range cases {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code: prefix + test.code, Tsx: test.tsx,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId:   "noMapSpreadInObject",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replaceMapSpreadInObject", Output: prefix + test.output}},
			}},
		})
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedSpreadRule, nil, invalid)
}

func TestNoMisusedSpreadPatternContexts(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// for-of / for-in destructuring targets are assignment patterns, not spreads.
		{Code: `declare let rest: string; for ([...rest] of [['a']]) {}`},
		{Code: `declare let rest: Map<string, number>; for ({ ...rest } of [{ a: 1 }]) {}`},
		{Code: `declare let rest: number[]; for ({ ...rest } in { a: 1 }) {}`},
		{Code: `declare let rest: string; for (([...rest]) of [['a']]) {}`},
		{Code: `declare let rest: Map<string, number>; for (({ ...rest }) of [{ a: 1 }]) {}`},
		{Code: `declare let rest: string; async function f(xs: AsyncIterable<string[]>) { for await ([...rest] of xs) {} }`},
		{Code: `for (const { ...rest } of [{ a: 1 }]) { void rest; }`},
		// Default-value targets inside destructuring patterns stay in pattern context.
		{Code: `declare let rest: string; [[...rest] = []] = [['a']];`},
		{Code: `declare let rest: Map<string, number>; ({ a: { ...rest } = {} } = { a: {} });`},
		// Parenthesized and TS assertion / non-null wrappers keep pattern context.
		{Code: `declare let rest: string; (([...rest]) = ['a']);`},
		{Code: `declare let rest: Map<string, number>; ({ ...rest }! = {});`},
		{Code: `declare let rest: Map<string, number>; [({ ...rest } as Record<string, number>)] = [{}];`},
	}
	invalid := []rule_tester.InvalidTestCase{
		// Default value RHS expressions remain ordinary expressions and must still report.
		{
			Code: `declare let rest: string; const str = 'hi'; [[...rest] = [...str]] = [[]];`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 59, EndColumn: 65},
			},
		},
		{
			Code: `declare let rest: Map<string, number>; const map = new Map<string, number>(); ({ a: { ...rest } = { ...map } } = { a: {} });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noMapSpreadInObject",
					Line:      1,
					Column:    101,
					EndColumn: 107,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "replaceMapSpreadInObject",
							Output:    `declare let rest: Map<string, number>; const map = new Map<string, number>(); ({ a: { ...rest } = (Object.fromEntries(map)) } = { a: {} });`,
						},
					},
				},
			},
		},
		{
			Code: `declare let a: string[]; const str = 'hi'; ({ a = [...str] } = { a: [] });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 52, EndColumn: 58},
			},
		},
		{
			Code: `declare let a: Record<string, number>; const map = new Map<string, number>(); for ({ a = { ...map } } of [{}]) {}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noMapSpreadInObject",
					Line:      1,
					Column:    92,
					EndColumn: 98,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "replaceMapSpreadInObject",
							Output:    `declare let a: Record<string, number>; const map = new Map<string, number>(); for ({ a = Object.fromEntries(map) } of [{}]) {}`,
						},
					},
				},
			},
		},
		{
			Code: `const str = 'hi'; for (const ch of [...str]) { void ch; }`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 37, EndColumn: 43},
			},
		},
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedSpreadRule, valid, invalid)
}
