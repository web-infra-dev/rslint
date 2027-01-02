package prefer_string_starts_ends_with

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferStringStartsEndsWithRule(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferStringStartsEndsWithRule, []rule_tester.ValidTestCase{
		// String array - not string type
		{Code: `
function f(s: string[]) {
  s[0] === 'a';
}
`},
		// Optional chaining on string array | null
		{Code: `
function f(s: string[] | null) {
  s?.[0] === 'a';
}
`},
		// Optional chaining on string array | undefined
		{Code: `
function f(s: string[] | undefined) {
  s?.[0] === 'a';
}
`},
		// Not comparison operator
		{Code: `
function f(s: string) {
  s[0] + 'a';
}
`},
		// Index is not 0
		{Code: `
function f(s: string) {
  s[1] === 'a';
}
`},
		// Optional chaining with non-0 index
		{Code: `
function f(s: string | undefined) {
  s?.[1] === 'a';
}
`},
		// Union with non-string
		{Code: `
function f(s: string | string[]) {
  s[0] === 'a';
}
`},
		// Any type
		{Code: `
function f(s: any) {
  s[0] === 'a';
}
`},
		// Generic type
		{Code: `
function f<T>(s: T) {
  s[0] === 'a';
}
`},
		// String array - length - 1
		{Code: `
function f(s: string[]) {
  s[s.length - 1] === 'a';
}
`},
		// Optional chaining on string array | undefined - length - 1
		{Code: `
function f(s: string[] | undefined) {
  s?.[s.length - 1] === 'a';
}
`},
		// Different length offset
		{Code: `
function f(s: string) {
  s[s.length - 2] === 'a';
}
`},
		// Optional chaining - different length offset
		{Code: `
function f(s: string | undefined) {
  s?.[s.length - 2] === 'a';
}
`},
		// charAt on array
		{Code: `
function f(s: string[]) {
  s.charAt(0) === 'a';
}
`},
		// Optional chaining charAt on array
		{Code: `
function f(s: string[] | undefined) {
  s?.charAt(0) === 'a';
}
`},
		// charAt not comparison
		{Code: `
function f(s: string) {
  s.charAt(0) + 'a';
}
`},
		// charAt with non-0
		{Code: `
function f(s: string) {
  s.charAt(1) === 'a';
}
`},
		// Optional chaining charAt with non-0
		{Code: `
function f(s: string | undefined) {
  s?.charAt(1) === 'a';
}
`},
		// charAt without argument
		{Code: `
function f(s: string) {
  s.charAt() === 'a';
}
`},
		// charAt on array with length - 1
		{Code: `
function f(s: string[]) {
  s.charAt(s.length - 1) === 'a';
}
`},
		// charAt with different object in length
		{Code: `
function f(a: string, b: string, c: string) {
  (a + b).charAt((a + c).length - 1) === 'a';
}
`},
		// charAt with unrelated length property
		{Code: `
function f(a: string, b: string, c: string) {
  (a + b).charAt(c.length - 1) === 'a';
}
`},
		// indexOf on array
		{Code: `
function f(s: string[]) {
  s.indexOf(needle) === 0;
}
`},
		// indexOf on union
		{Code: `
function f(s: string | string[]) {
  s.indexOf(needle) === 0;
}
`},
		// indexOf with wrong comparison
		{Code: `
function f(s: string) {
  s.indexOf(needle) === s.length - needle.length;
}
`},
		// lastIndexOf on array
		{Code: `
function f(s: string[]) {
  s.lastIndexOf(needle) === s.length - needle.length;
}
`},
		// lastIndexOf with 0
		{Code: `
function f(s: string) {
  s.lastIndexOf(needle) === 0;
}
`},
		// match without null comparison
		{Code: `
function f(s: string) {
  s.match(/^foo/);
}
`},
		// match endsWith without null comparison
		{Code: `
function f(s: string) {
  s.match(/foo$/);
}
`},
		// match startsWith with addition
		{Code: `
function f(s: string) {
  s.match(/^foo/) + 1;
}
`},
		// match endsWith with addition
		{Code: `
function f(s: string) {
  s.match(/foo$/) + 1;
}
`},
		// match on non-string type (startsWith)
		{Code: `
function f(s: { match(x: any): boolean }) {
  s.match(/^foo/) !== null;
}
`},
		// match on non-string type (endsWith)
		{Code: `
function f(s: { match(x: any): boolean }) {
  s.match(/foo$/) !== null;
}
`},
		// match with non-start/end regex
		{Code: `
function f(s: string) {
  s.match(/foo/) !== null;
}
`},
		// match with both ^ and $
		{Code: `
function f(s: string) {
  s.match(/^foo$/) !== null;
}
`},
		// match with . in regex
		{Code: `
function f(s: string) {
  s.match(/^foo./) !== null;
}
`},
		// match with alternation
		{Code: `
function f(s: string) {
  s.match(/^foo|bar/) !== null;
}
`},
		// match with empty RegExp constructor
		{Code: `
function f(s: string) {
  s.match(new RegExp('')) !== null;
}
`},
		// match with unknown pattern variable
		{Code: `
function f(s: string) {
  s.match(pattern) !== null;
}
`},
		// match with RegExp syntax error
		{Code: `
function f(s: string) {
  s.match(new RegExp('^/!{[', 'u')) !== null;
}
`},
		// match without arguments
		{Code: `
function f(s: string) {
  s.match() !== null;
}
`},
		// match with non-regex argument
		{Code: `
function f(s: string) {
  s.match(777) !== null;
}
`},
		// slice on array
		{Code: `
function f(s: string[]) {
  s.slice(0, needle.length) === needle;
}
`},
		// slice endsWith on array
		{Code: `
function f(s: string[]) {
  s.slice(-needle.length) === needle;
}
`},
		// slice with wrong start index
		{Code: `
function f(s: string) {
  s.slice(1, 4) === 'bar';
}
`},
		// slice with negative start and end
		{Code: `
function f(s: string) {
  s.slice(-4, -1) === 'bar';
}
`},
		// slice with non-0 start
		{Code: `
function f(s: string) {
  s.slice(1) === 'bar';
}
`},
		// optional chaining slice with non-0 start
		{Code: `
function f(s: string | null) {
  s?.slice(1) === 'bar';
}
`},
		// pattern.test with unknown pattern
		{Code: `
function f(s: string) {
  pattern.test(s);
}
`},
		// regex test without arguments
		{Code: `
function f(s: string) {
  /^bar/.test();
}
`},
		// non-regex test call
		{Code: `
function f(x: { test(): void }, s: string) {
  x.test(s);
}
`},
		// slice with negative end
		{Code: `
function f(s: string) {
  s.slice(0, -4) === 'car';
}
`},
		// slice with negative end in compound expression
		{Code: `
function f(x: string, s: string) {
  x.endsWith('foo') && x.slice(0, -4) === 'bar';
}
`},
		// slice with non-matching length
		{Code: `
function f(s: string) {
  s.slice(0, length) === needle;
}
`},
		// slice with non-matching negative length
		{Code: `
function f(s: string) {
  s.slice(-length) === needle;
}
`},
		// slice with literal length not matching needle
		{Code: `
function f(s: string) {
  s.slice(0, 3) === needle;
}
`},
		// allowSingleElementEquality: 'always'
		{
			Code: `
declare const s: string;
s[0] === 'a';
`,
			Options: []interface{}{
				map[string]interface{}{
					"allowSingleElementEquality": "always",
				},
			},
		},
		{
			Code: `
declare const s: string;
s[s.length - 1] === 'a';
`,
			Options: []interface{}{
				map[string]interface{}{
					"allowSingleElementEquality": "always",
				},
			},
		},
		// Non-static and invalid regex escapes must not be flagged or corrupted
		{Code: "function f(s: string) { /^\\1/.test(s); }"},
		{Code: "function f(s: string) { /^\\9/.test(s); }"},
		{Code: "function f(s: string) { /^\\01/.test(s); }"},
		{Code: "function f(s: string) { /^\\08/.test(s); }"},
		{Code: "function f(s: string) { /^\\d/.test(s); }"},
		{Code: "function f(s: string) { /^\\D/.test(s); }"},
		{Code: "function f(s: string) { /^\\s/.test(s); }"},
		{Code: "function f(s: string) { /^\\S/.test(s); }"},
		{Code: "function f(s: string) { /^\\w/.test(s); }"},
		{Code: "function f(s: string) { /^\\W/.test(s); }"},
		{Code: "function f(s: string) { /^\\b/.test(s); }"},
		{Code: "function f(s: string) { /^\\B/.test(s); }"},
		{Code: "function f(s: string) { /^\\p{L}/u.test(s); }"},
		{Code: "function f(s: string) { /^\\P{L}/u.test(s); }"},
		{Code: "function f(s: string) { /^\\k<foo>/.test(s); }"},
		{Code: "function f(s: string) { /^\\u{41}/.test(s); }"},
		{Code: "function f(s: string) { /foo\\$/.test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\\\a', 'u').test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\\\x4', 'u').test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\\\u004', 'u').test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\\\u{110000}', 'u').test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\\\c1', 'u').test(s); }"},
		{Code: "function f(s: string, flags: string) { new RegExp('^foo', flags).test(s); }"},
		// Stateful/sticky flags (g/y) are not equivalent to startsWith/endsWith
		{Code: "function f(s: string) { /^a/g.test(s); }"},
		{Code: "function f(s: string) { /a$/y.test(s); }"},
		{Code: "function f(s: string) { s.match(/a$/y) !== null; }"},
		{Code: "function f(s: string) { new RegExp('^a', 'g').test(s); }"},
		{Code: "function f(s: string) { new RegExp('a$', 'y').test(s); }"},
		// Unicode-mode lone/unpaired surrogates do not match surrogate pairs in JS RegExp
		{Code: "function f(s: string) { /^\\uD83D/u.test(s); }"},
		{Code: "function f(s: string) { /\\uDE00$/u.test(s); }"},
		{Code: "function f(s: string) { /^\\u{D83D}\\u{DE00}/u.test(s); }"},
		{Code: "function f(s: string) { /^\\uD83D\\u{DE00}/u.test(s); }"},
		{Code: "function f(s: string) { /^\\u{D83D}\\uDE00/u.test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\uD83D', 'u').test(s); }"},
		{Code: "function f(s: string) { new RegExp('^\\uD83D\\\\uDE00', 'u').test(s); }"},
		// Reassigned regex bindings and mutated RegExp methods must not be folded
		{Code: "function matches(s: string, euro: boolean) { let price = /^\\$/; if (euro) price = /^€/; return price.test(s); }"},
		{Code: "function matches(s: string, euro: boolean) { let price = /^\\$/; if (euro) price = /^€/; return s.match(price) !== null; }"},
		{Code: "function matches(s: string, euro: boolean) { var price = /^\\$/; if (euro) price = /^€/; return price.test(s); }"},
		{Code: "function check(s: string) { const pattern = /^foo/; const alias = pattern; pattern.test = () => false; return alias.test(s); }"},
		{Code: "function check(s: string) { const pattern = /^foo/; const alias = pattern; alias.test = () => false; return pattern.test(s); }"},
		{Code: "function check(s: string) { const prefix = '^foo'; const re = new RegExp(prefix); re.exec = () => null; return s.match(re) !== null; }"},
		{Code: "function check(s: string) { const prefix = '^foo'; const re = new RegExp(prefix); const alias = re; re.exec = () => null; return s.match(alias) !== null; }"},
		// Spread argument to RegExp#test must be skipped
		{Code: "function check(args: [string]) { const prefix = '^a'; return new RegExp(prefix).test(...args); }"},
		// Shadowed undefined or reassigned / unsafe RegExp flags must not be folded
		{Code: "function matches(s: string, undefined: string) { return new RegExp('^usd\\\\$', undefined).test(s); }"},
		{Code: "function matches(s: string, undefined: string) { return s.match(new RegExp('^usd\\\\$', undefined)) !== null; }"},
		{Code: "function matches(s: string) { const flags = 'i'; return new RegExp('^abc', flags).test(s); }"},
		{Code: "function matches(s: string, ci: boolean) { let flags = 'u'; if (ci) flags = 'i'; return new RegExp('^abc', flags).test(s); }"},
		{Code: "function matches(s: string, RegExp: typeof globalThis.RegExp) { return new RegExp('^abc').test(s); }"},
		{Code: "function matches(s: string) { return price.test(s); const price = /^\\$/; }"},
		{Code: "function matches(s: string) { return price.test(s); var price = /^\\$/; }"},
		{Code: "function matches(s: string) { return new RegExp(prefix).test(s); var prefix = '^foo'; }"},
		// Conditional var declarations may be undefined when the branch does not execute
		{Code: "function matches(s: string, init: boolean) { if (init) { var re = /^foo/; } return re?.test(s); }"},
		{Code: "function matches(s: string, init: boolean) { if (init) var re = /^foo/; else return re?.test(s); }"},
		{Code: "function matches(s: string, init: boolean) { if (init) { var pat = '^foo'; } return new RegExp(pat).test(s); }"},
		// Compound expressions referencing TDZ bindings must not be folded
		{Code: "function f(s: string) { return (true ? pattern : /^bar/).test(s); const pattern = /^foo/; }"},
		// Direct writes or deletes on a RegExp property count as mutation
		{Code: "function check(s: string) { const re = /^foo/; re.lastIndex = 1; return re.test(s); }"},
		{Code: "function check(s: string) { const re = /^foo/; re['lastIndex'] = 1; return re.test(s); }"},
		{Code: "function check(s: string) { const re = /^foo/; delete (re as any).source; return re.test(s); }"},
		{Code: "function check(s: string) { const re = /^foo/; delete (re as any)['source']; return re.test(s); }"},
		// Object property named `source` holding a RegExp (non-primitive) must not be folded
		{Code: "declare function disable(re: RegExp): void; function check(s: string) { const box = { source: /^foo/ }; disable(box.source); return box.source.test(s); }"},
		{Code: "function check(s: string) { const box = { source: /^foo/ }; let alias: RegExp; alias = box.source; alias.test = () => false; return box.source.test(s); }"},
	}, []rule_tester.InvalidTestCase{
		// === String indexing ===
		// s[0] === 'a'
		{
			Code: `
function f(s: string) {
  s[0] === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('a');
}
`},
		},
		// s[+0] === 'a'
		{
			Code: `
function f(s: string) {
  s[+0] === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('a');
}
`},
		},
		// s?.[0] === 'a'
		{
			Code: `
function f(s: string) {
  s?.[0] === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s?.startsWith('a');
}
`},
		},
		// s[0] !== 'a'
		{
			Code: `
function f(s: string) {
  s[0] !== 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith('a');
}
`},
		},
		// s?.[0] !== 'a'
		{
			Code: `
function f(s: string) {
  s?.[0] !== 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s?.startsWith('a');
}
`},
		},
		// s[0] == 'a'
		{
			Code: `
function f(s: string) {
  s[0] == 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('a');
}
`},
		},
		// s[0] != 'a'
		{
			Code: `
function f(s: string) {
  s[0] != 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith('a');
}
`},
		},
		// s[0] === 'あ' (single character)
		{
			Code: "function f(s: string) {\n  s[0] === '\u3042';\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{"function f(s: string) {\n  s.startsWith('\u3042');\n}\n"},
		},
		// s[0] === '👍' (emoji - length is 2, no fix)
		{
			Code: "function f(s: string) {\n  s[0] === '\U0001F44D';\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
		},
		// s[0] === t (unknown length, no fix)
		{
			Code: `
function f(s: string, t: string) {
  s[0] === t;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
		},
		// s[s.length - 1] === 'a'
		{
			Code: `
function f(s: string) {
  s[s.length - 1] === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('a');
}
`},
		},
		// noFormat: (s)[0] === ("a")
		{
			Code: "function f(s: string) {\n  (s)[0] === (\"a\")\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{"function f(s: string) {\n  (s).startsWith(\"a\")\n}\n"},
		},

		// === String#charAt ===
		// s.charAt(0) === 'a'
		{
			Code: `
function f(s: string) {
  s.charAt(0) === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('a');
}
`},
		},
		// s.charAt(+0) === 'a'
		{
			Code: `
function f(s: string) {
  s.charAt(+0) === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('a');
}
`},
		},
		// s.charAt(0) !== 'a'
		{
			Code: `
function f(s: string) {
  s.charAt(0) !== 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith('a');
}
`},
		},
		// s.charAt(0) == 'a'
		{
			Code: `
function f(s: string) {
  s.charAt(0) == 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('a');
}
`},
		},
		// s.charAt(0) != 'a'
		{
			Code: `
function f(s: string) {
  s.charAt(0) != 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith('a');
}
`},
		},
		// s.charAt(0) === 'あ'
		{
			Code: "function f(s: string) {\n  s.charAt(0) === '\u3042';\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{"function f(s: string) {\n  s.startsWith('\u3042');\n}\n"},
		},
		// s.charAt(0) === '👍' (no fix)
		{
			Code: "function f(s: string) {\n  s.charAt(0) === '\U0001F44D';\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
		},
		// s.charAt(0) === t (no fix)
		{
			Code: `
function f(s: string, t: string) {
  s.charAt(0) === t;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
		},
		// s.charAt(s.length - 1) === 'a'
		{
			Code: `
function f(s: string) {
  s.charAt(s.length - 1) === 'a';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('a');
}
`},
		},
		// noFormat: (s).charAt(0) === "a"
		{
			Code: "function f(s: string) {\n  (s).charAt(0) === \"a\";\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{"function f(s: string) {\n  (s).startsWith(\"a\");\n}\n"},
		},

		// === String#indexOf ===
		// s.indexOf(needle) === 0
		{
			Code: `
function f(s: string) {
  s.indexOf(needle) === 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith(needle);
}
`},
		},
		// s?.indexOf(needle) === 0
		{
			Code: `
function f(s: string) {
  s?.indexOf(needle) === 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s?.startsWith(needle);
}
`},
		},
		// s.indexOf(needle) !== 0
		{
			Code: `
function f(s: string) {
  s.indexOf(needle) !== 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith(needle);
}
`},
		},
		// s.indexOf(needle) == 0
		{
			Code: `
function f(s: string) {
  s.indexOf(needle) == 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith(needle);
}
`},
		},
		// s.indexOf(needle) != 0
		{
			Code: `
function f(s: string) {
  s.indexOf(needle) != 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith(needle);
}
`},
		},

		// === String#lastIndexOf ===
		// s.lastIndexOf('bar') === s.length - 3
		{
			Code: `
function f(s: string) {
  s.lastIndexOf('bar') === s.length - 3;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('bar');
}
`},
		},
		// s.lastIndexOf('bar') !== s.length - 3
		{
			Code: `
function f(s: string) {
  s.lastIndexOf('bar') !== s.length - 3;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.endsWith('bar');
}
`},
		},
		// s.lastIndexOf('bar') == s.length - 3
		{
			Code: `
function f(s: string) {
  s.lastIndexOf('bar') == s.length - 3;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('bar');
}
`},
		},
		// s.lastIndexOf('bar') != s.length - 3
		{
			Code: `
function f(s: string) {
  s.lastIndexOf('bar') != s.length - 3;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.endsWith('bar');
}
`},
		},
		// lastIndexOf with .length
		{
			Code: `
function f(s: string) {
  s.lastIndexOf('bar') === s.length - 'bar'.length;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('bar');
}
`},
		},
		// lastIndexOf with variable
		{
			Code: `
function f(s: string) {
  s.lastIndexOf(needle) === s.length - needle.length;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith(needle);
}
`},
		},

		// === String#match ===
		// s.match(/^bar/) !== null
		{
			Code: `
function f(s: string) {
  s.match(/^bar/) !== null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// s?.match(/^bar/) !== null
		{
			Code: `
function f(s: string) {
  s?.match(/^bar/) !== null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s?.startsWith("bar");
}
`},
		},
		// s.match(/^bar/) != null
		{
			Code: `
function f(s: string) {
  s.match(/^bar/) != null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// s.match(/bar$/) !== null
		{
			Code: `
function f(s: string) {
  s.match(/bar$/) !== null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith("bar");
}
`},
		},
		// s.match(/bar$/) != null
		{
			Code: `
function f(s: string) {
  s.match(/bar$/) != null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith("bar");
}
`},
		},
		// s.match(/^bar/) === null
		{
			Code: `
function f(s: string) {
  s.match(/^bar/) === null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith("bar");
}
`},
		},
		// s.match(/^bar/) == null
		{
			Code: `
function f(s: string) {
  s.match(/^bar/) == null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith("bar");
}
`},
		},
		// s.match(/bar$/) === null
		{
			Code: `
function f(s: string) {
  s.match(/bar$/) === null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.endsWith("bar");
}
`},
		},
		// s.match(/bar$/) == null
		{
			Code: `
function f(s: string) {
  s.match(/bar$/) == null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.endsWith("bar");
}
`},
		},
		// match with variable regex pattern
		{
			Code: `
const pattern = /^bar/;
function f(s: string) {
  s.match(pattern) != null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
const pattern = /^bar/;
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// match with new RegExp variable
		{
			Code: `
const pattern = new RegExp('^bar');
function f(s: string) {
  s.match(pattern) != null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
const pattern = new RegExp('^bar');
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// match with quoted regex
		{
			Code: `
const pattern = /^"quoted"/;
function f(s: string) {
  s.match(pattern) != null;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
const pattern = /^"quoted"/;
function f(s: string) {
  s.startsWith("\"quoted\"");
}
`},
		},

		// === String#slice ===
		// s.slice(0, 3) === 'bar'
		{
			Code: `
function f(s: string) {
  s.slice(0, 3) === 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('bar');
}
`},
		},
		// s.slice(0, 1) === 'あ'
		{
			Code: `
function f(s: string) {
  s.slice(0, 1) === 'あ';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('あ');
}
`},
		},
		// s?.slice(0, 3) === 'bar'
		{
			Code: `
function f(s: string) {
  s?.slice(0, 3) === 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s?.startsWith('bar');
}
`},
		},
		// s.slice(0, 3) !== 'bar'
		{
			Code: `
function f(s: string) {
  s.slice(0, 3) !== 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith('bar');
}
`},
		},
		// s.slice(0, 3) == 'bar'
		{
			Code: `
function f(s: string) {
  s.slice(0, 3) == 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('bar');
}
`},
		},
		// s.slice(0, 3) != 'bar'
		{
			Code: `
function f(s: string) {
  s.slice(0, 3) != 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.startsWith('bar');
}
`},
		},
		// s.slice(0, needle.length) === needle
		{
			Code: `
function f(s: string) {
  s.slice(0, needle.length) === needle;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith(needle);
}
`},
		},
		// s.slice(0, needle.length) == needle (no fix - loose equality with non-literal)
		{
			Code: `
function f(s: string) {
  s.slice(0, needle.length) == needle;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
		},
		// s.slice(-3) === 'bar'
		{
			Code: `
function f(s: string) {
  s.slice(-3) === 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('bar');
}
`},
		},
		// s.slice(-3) !== 'bar'
		{
			Code: `
function f(s: string) {
  s.slice(-3) !== 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  !s.endsWith('bar');
}
`},
		},
		// s.slice(-needle.length) === needle
		{
			Code: `
function f(s: string) {
  s.slice(-needle.length) === needle;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith(needle);
}
`},
		},
		// s.slice(s.length - needle.length) === needle
		{
			Code: `
function f(s: string) {
  s.slice(s.length - needle.length) === needle;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith(needle);
}
`},
		},
		// s.substring(0, 3) === 'bar'
		{
			Code: `
function f(s: string) {
  s.substring(0, 3) === 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith('bar');
}
`},
		},
		// s.substring(-3) === 'bar' (no fix - probable mistake)
		{
			Code: `
function f(s: string) {
  s.substring(-3) === 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
		},
		// s.substring(s.length - 3, s.length) === 'bar'
		{
			Code: `
function f(s: string) {
  s.substring(s.length - 3, s.length) === 'bar';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith('bar');
}
`},
		},

		// === RegExp#test ===
		// /^bar/.test(s)
		{
			Code: `
function f(s: string) {
  /^bar/.test(s);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// /^bar/?.test(s)
		{
			Code: `
function f(s: string) {
  /^bar/?.test(s);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: string) {
  s?.startsWith("bar");
}
`},
		},
		// /bar$/.test(s)
		{
			Code: `
function f(s: string) {
  /bar$/.test(s);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferEndsWith"},
			},
			Output: []string{`
function f(s: string) {
  s.endsWith("bar");
}
`},
		},
		// pattern.test(s) with variable regex
		{
			Code: `
const pattern = /^bar/;
function f(s: string) {
  pattern.test(s);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
const pattern = /^bar/;
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// pattern.test(s) with new RegExp variable
		{
			Code: `
const pattern = new RegExp('^bar');
function f(s: string) {
  pattern.test(s);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
const pattern = new RegExp('^bar');
function f(s: string) {
  s.startsWith("bar");
}
`},
		},
		// pattern.test(s) with quoted regex
		{
			Code: `
const pattern = /^"quoted"/;
function f(s: string) {
  pattern.test(s);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
const pattern = /^"quoted"/;
function f(s: string) {
  s.startsWith("\"quoted\"");
}
`},
		},
		// /^bar/.test(a + b) - binary expression arg with unresolved identifiers (autofix withheld)
		{
			Code: `
function f(s: string) {
  /^bar/.test(a + b);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
		},
		// /^bar/.test(a + b) - binary expression arg with string types
		{
			Code: `
function f(a: string, b: string) {
  /^bar/.test(a + b);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(a: string, b: string) {
  (a + b).startsWith("bar");
}
`},
		},

		// === Variation of string types ===
		// String literal union type
		{
			Code: `
function f(s: 'a' | 'b') {
  s.indexOf(needle) === 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f(s: 'a' | 'b') {
  s.startsWith(needle);
}
`},
		},
		// Generic type constraint
		{
			Code: `
function f<T extends 'a' | 'b'>(s: T) {
  s.indexOf(needle) === 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
function f<T extends 'a' | 'b'>(s: T) {
  s.startsWith(needle);
}
`},
		},
		// Intersection type
		{
			Code: `
type SafeString = string & { __HTML_ESCAPED__: void };
function f(s: SafeString) {
  s.indexOf(needle) === 0;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferStartsWith"},
			},
			Output: []string{`
type SafeString = string & { __HTML_ESCAPED__: void };
function f(s: SafeString) {
  s.startsWith(needle);
}
`},
		},
		// === RegExp escapes & JS string literal escaping ===
		{
			Code:   "function f(s: string) {\n  /^\\n/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"\\n\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\r\\n/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"\\r\\n\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  s.match(/\\r$/) !== null;\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
			Output: []string{"function f(s: string) {\n  s.endsWith(\"\\r\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\t\\f\\v\\0/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"\\t\\f\\u000b\\u0000\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\x41/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"A\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\u0041/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"A\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\u{41}/u.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"A\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\u{1F600}/v.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"😀\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\u2028\\u2029/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"\\u2028\\u2029\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\uD800/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"\\ud800\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\uD83D\\uDE00/u.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"😀\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  new RegExp('^\\uD83D\\uDE00', 'u').test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"😀\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^\\cA\\cG/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"\\u0001\\u0007\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /^foo\\$/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"foo$\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  /foo\\\\$/.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
			Output: []string{"function f(s: string) {\n  s.endsWith(\"foo\\\\\");\n}\n"},
		},
		{
			Code:   "function f(s: string) {\n  new RegExp('^\\\\u{41}', 'u').test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function f(s: string) {\n  s.startsWith(\"A\");\n}\n"},
		},
		// Const regex bindings and statically folded RegExp flags
		{
			Code:   "function matches(s: string) {\n  const price = /^\\$/;\n  return price.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function matches(s: string) {\n  const price = /^\\$/;\n  return s.startsWith(\"$\");\n}\n"},
		},
		{
			Code:   "function matches(s: string) {\n  const price = /^\\$/;\n  return s.match(price) !== null;\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function matches(s: string) {\n  const price = /^\\$/;\n  return s.startsWith(\"$\");\n}\n"},
		},
		{
			Code:   "function matches(s: string) {\n  const flags = 'u';\n  return new RegExp('^abc', flags).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function matches(s: string) {\n  const flags = 'u';\n  return s.startsWith(\"abc\");\n}\n"},
		},
		{
			Code:   "function matches(s: string) {\n  return new RegExp('^abc', ('u')).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function matches(s: string) {\n  return s.startsWith(\"abc\");\n}\n"},
		},
		{
			Code:   "function matches(s: string) {\n  return new RegExp('^usd\\\\$', undefined).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function matches(s: string) {\n  return s.startsWith(\"usd$\");\n}\n"},
		},
		{
			Code:   "function matches(s: string) {\n  const pat = '^abc';\n  const flags = 'u';\n  return new RegExp(pat, flags).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function matches(s: string) {\n  const pat = '^abc';\n  const flags = 'u';\n  return s.startsWith(\"abc\");\n}\n"},
		},
		// Unmodified let and var regex bindings match upstream behavior
		{
			Code:   "function check(s: string) { let re = /^foo/; return re.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { let re = /^foo/; return s.startsWith(\"foo\"); }"},
		},
		{
			Code:   "function check(s: string) { var re = /^foo/; return re.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { var re = /^foo/; return s.startsWith(\"foo\"); }"},
		},
		{
			Code:   "function check(s: string) { let re = /^foo/; return s.match(re) !== null; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { let re = /^foo/; return s.startsWith(\"foo\"); }"},
		},
		// Non-escaping direct alias and logged primitive pattern remain foldable
		{
			Code:   "function check(s: string) { const pattern = /^foo/; const alias = pattern; return alias.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { const pattern = /^foo/; const alias = pattern; return s.startsWith(\"foo\"); }"},
		},
		{
			Code:   "function check(s: string) { const pat = '^foo'; console.log(pat); return new RegExp(pat).test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { const pat = '^foo'; console.log(pat); return s.startsWith(\"foo\"); }"},
		},
		// Non-string test argument (e.g. any): report but withhold autofix so runtime coercion is not broken
		{
			Code:   "function check(value: any) {\n  const prefix = '^42';\n  return new RegExp(prefix).test(value);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(value: number) {\n  return /^42/.test(value as any);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(a: any, b: any) {\n  return /^42/.test(a + b);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Token spacing and ASI / leading-token safety when replacing RegExp#test
		{
			Code:   "function check(s: string) { return(/^foo/).test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { return s.startsWith(\"foo\"); }"},
		},
		{
			Code:   "function check(s: string) { return/^foo/.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) { return s.startsWith(\"foo\"); }"},
		},
		{
			Code:   "function check(a: string, b: string) {\n  const prefix = '^ab'\n  console.log('check')\n  new RegExp(prefix).test(a + b) && console.log('match')\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(a: string, b: string) {\n  const prefix = '^ab'\n  console.log('check')\n  ;(a + b).startsWith(\"ab\") && console.log('match')\n}\n"},
		},
		{
			Code:   "function check(s: string) {\n  console.log('check')\n  new RegExp('^a').test([s][0])\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  console.log('check')\n  ;[s][0].startsWith(\"a\")\n}\n"},
		},
		{
			Code:   "function check() {\n  console.log('check')\n  new RegExp('^h').test(`hello`)\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check() {\n  console.log('check')\n  ;`hello`.startsWith(\"h\")\n}\n"},
		},
		{
			Code:   "function check(i: number) {\n  i++\n  new RegExp('^a').test(/a/.source)\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(i: number) {\n  i++\n  ;/a/.source.startsWith(\"a\")\n}\n"},
		},
		{
			Code:   "function check() {\n  new RegExp('^f').test({ a: 'foo' }.a);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check() {\n  ({ a: 'foo' }.a).startsWith(\"f\");\n}\n"},
		},
		{
			Code:   "const check = () => new RegExp('^f').test({ a: 'foo' }.a);\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"const check = () => ({ a: 'foo' }.a).startsWith(\"f\");\n"},
		},
		// Unresolved JS global (allowJs: true, checkJs: false): report without unsafe autofix
		{
			Code:     "function check() {\n  const prefix = '^42';\n  return new RegExp(prefix).test(process.pid);\n}\n",
			FileName: "check.js",
			TSConfig: "tsconfig.allow-js.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Reading built-in scalar RegExp properties does not escape the RegExp object
		{
			Code:   "function check(s: string) {\n  const re = /^foo/;\n  console.log(re.source);\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  const re = /^foo/;\n  console.log(re.source);\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "function check(s: string) {\n  const re = /^foo/;\n  console.log(re.ignoreCase);\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  const re = /^foo/;\n  console.log(re.ignoreCase);\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "function check(s: string) {\n  const re = /^foo/;\n  console.log(re['source']);\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  const re = /^foo/;\n  console.log(re['source']);\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// Captured pattern initialized before any side-effect statements still folds
		{
			Code:   "const p = '^foo';\nfunction check(s: string) {\n  return new RegExp(p).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"const p = '^foo';\nfunction check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// Non-hoisted callbacks created after initialization and directive prologues remain foldable
		{
			Code:   "function check(s: string) {\n  const a = s.trim();\n  const re = /^foo/;\n  return [a].some(x => re.test(x));\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  const a = s.trim();\n  const re = /^foo/;\n  return [a].some(x => x.startsWith(\"foo\"));\n}\n"},
		},
		{
			Code:   "\"use strict\";\nconst re = /^foo/;\nexport const check = (s: string) => re.test(s);\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"\"use strict\";\nconst re = /^foo/;\nexport const check = (s: string) => s.startsWith(\"foo\");\n"},
		},
		{
			Code:   "\"use strict\";\nconst re = /^foo/;\nexport function check(s: string) {\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"\"use strict\";\nconst re = /^foo/;\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "import './boot.mjs';\nconst re = /^foo/;\nexport const check = (s: string) => re.test(s);\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"import './boot.mjs';\nconst re = /^foo/;\nexport const check = (s: string) => s.startsWith(\"foo\");\n"},
		},
		{
			Code:   "import { foo } from './foo';\nconst re = /^foo/;\nfunction helper(s: string) {\n  return re.test(s);\n}\nhelper(foo);\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"import { foo } from './foo';\nconst re = /^foo/;\nfunction helper(s: string) {\n  return s.startsWith(\"foo\");\n}\nhelper(foo);\n"},
		},
		{
			Code:   "import type { Foo } from './foo';\nvar prefix = '^foo';\nexport function check(s: string, _f?: Foo) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"import type { Foo } from './foo';\nvar prefix = '^foo';\nexport function check(s: string, _f?: Foo) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// `.mts` emits ESM even under `module: "commonjs"` -> exported primitive binding is immutable (autofix safe)
		{
			Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			FileName: "entry.mts",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output:   []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
			FileName: "entry.mts",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output:   []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// Plain object/array literals before captured regex do not block autofix
		{
			Code:   "const options = { debug: false };\nconst list = ['foo'];\nconst re = /^foo/;\nexport function check(s: string) {\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"const options = { debug: false };\nconst list = ['foo'];\nconst re = /^foo/;\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "const debug = false;\nconst options = { debug, 'k': [1, , 2] };\nconst re = /^foo/;\nexport function check(s: string) {\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"const debug = false;\nconst options = { debug, 'k': [1, , 2] };\nconst re = /^foo/;\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// Read-only scalar destructuring of RegExp properties does not escape
		{
			Code:   "function check(s: string) {\n  const re = /^foo/;\n  const { source, flags } = re;\n  console.log(source, flags);\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  const re = /^foo/;\n  const { source, flags } = re;\n  console.log(source, flags);\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "function check(s: string) {\n  const re = /^foo/;\n  const { source: src, ['ignoreCase']: ci } = re;\n  console.log(src, ci);\n  return re.test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"function check(s: string) {\n  const re = /^foo/;\n  const { source: src, ['ignoreCase']: ci } = re;\n  console.log(src, ci);\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// Uncertain autofix safety: report diagnostic but withhold autofix (no Output)
		{
			Code:   "function check(s: string) { const pattern = /^foo/; let alias: RegExp; alias = pattern; alias.test = () => false; return pattern.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "declare function disable(re: RegExp): void; function check(s: string) { const pattern = /^foo/; disable(pattern); return pattern.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(s: string) { const pattern = /^foo/; const arr: RegExp[] = []; arr.push(pattern); arr[0].test = () => false; return pattern.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "declare function disable(re: RegExp): void; function check(s: string) { const pattern = /^foo/; const alias = pattern; disable(alias); return pattern.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "namespace N { export const pattern = /^foo/; export function f(s: string) { return (true ? pattern : /^bar/).test(s); } }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(s: string, early: boolean) { if (early) return run(); var prefix = '^foo'; return run(); function run() { return new RegExp(prefix).test(s); } }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(s: string) { const first = run(); var prefix = '^foo'; function run() { return new RegExp(prefix).test(s); } return first; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(s: string) { const a = run(), prefix = '^foo'; function run() { return new RegExp(prefix).test(s); } return a; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "declare function earlyCall(): void; function check(s: string) { earlyCall(); const prefix = '^foo'; function run() { return new RegExp(prefix).test(s); } return run(); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "import './boot.mjs'; var prefix = '^foo'; export function check(s: string) { return new RegExp(prefix).test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "import './boot.mjs'; var prefix = '^foo'; function helper(s: string) { return new RegExp(prefix).test(s); } export function check(s: string) { return helper(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "import './boot.mjs'; var prefix = '^foo'; function check(s: string) { return new RegExp(prefix).test(s); } export { check };",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "export * from './boot.mjs'; var prefix = '^foo'; export function check(s: string) { return new RegExp(prefix).test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "import { label } from './leaf.mjs'; const re = /^foo/; function check(s: string) { return re.test(s); } export function unrelated() { return label; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "const prefix = '^foo'; export const re = new RegExp(prefix); export function check(s: string) { return re.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "const prefix = '^foo'; export const re = new RegExp(prefix); export function check(s: string) { return s.match(re) !== null; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "const re = /^foo/; export const alias = re; export function check(s: string) { return re.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Inline `type` imports/re-exports are not guaranteed erased across strip-types/verbatim modes: withhold autofix
		{
			Code:   "import { type Foo } from './foo';\nvar prefix = '^foo';\nexport function check(s: string, _f?: Foo) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "export { type Foo } from './foo';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Exported primitive pattern compiles to mutable `exports.prefix` under CommonJS (`.ts` and `.cts`): withhold autofix
		{
			Code:   "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "export const prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			FileName: "entry.cts",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(s: string, k: 'source') { const re = /^foo/; console.log(re[k]); return re.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "function check(s: string) { const re = /^foo/; const { source, ...rest } = re; console.log(source, rest); return re.test(s); }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
	})
}

func TestPreferStringStartsEndsWithVerbatimModuleSyntax(t *testing.T) {
	root := fixtures.GetRootDir()
	const verbatimConfig = "tsconfig.verbatim.json"
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, verbatimConfig): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "module": "esnext",
    "verbatimModuleSyntax": true
  }
}`,
		tspath.ResolvePath(root.Dir, "boot.d.ts"): `export type T = string;`,
	})

	rule_tester.RunRuleTester(root, verbatimConfig, t, &PreferStringStartsEndsWithRule, nil, []rule_tester.InvalidTestCase{
		// Inline `type` import/re-export is NOT elided under verbatimModuleSyntax -> withhold autofix
		{
			Code:   "import { type T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "import { type T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   "export { type T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Top-level `import type` / `export type` IS elided under verbatimModuleSyntax -> autofix safe
		{
			Code:   "import type { T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"import type { T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "export type { T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"export type { T } from './boot';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// Exported primitive pattern is an immutable live binding under ESM (`module: "esnext"`)
		{
			Code:   "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		{
			Code:   "export const prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			Output: []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
		},
		// `.cts` files remain CommonJS even under `module: "esnext"` -> withhold autofix
		{
			Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
			FileName: "entry.cts",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
	})
}

func TestPreferStringStartsEndsWithNodeNextAndNoEmit(t *testing.T) {
	root := fixtures.GetRootDir()
	const nodeNextConfig = "tsconfig.nodenext-noemit.json"
	const emitDeclOnlyConfig = "tsconfig.emit-decl-only.json"
	const rewriteExtConfig = "tsconfig.rewrite-ext.json"
	const plainNodeNextConfig = "tsconfig.nodenext-plain.json"
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, nodeNextConfig): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "module": "nodenext",
    "moduleResolution": "nodenext",
    "noEmit": true,
    "allowImportingTsExtensions": true
  }
}`,
		tspath.ResolvePath(root.Dir, emitDeclOnlyConfig): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "module": "nodenext",
    "moduleResolution": "nodenext",
    "declaration": true,
    "emitDeclarationOnly": true,
    "allowImportingTsExtensions": true
  }
}`,
		tspath.ResolvePath(root.Dir, rewriteExtConfig): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "module": "nodenext",
    "moduleResolution": "nodenext",
    "rewriteRelativeImportExtensions": true
  }
}`,
		tspath.ResolvePath(root.Dir, plainNodeNextConfig): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "module": "nodenext",
    "moduleResolution": "nodenext"
  }
}`,
		tspath.ResolvePath(root.Dir, "boot.mts"):  `export type T = string;`,
		tspath.ResolvePath(root.Dir, "boot.d.ts"): `export type T = string;`,
	})

	t.Run("nodeNextAndNoEmit", func(t *testing.T) {
		rule_tester.RunRuleTester(root, nodeNextConfig, t, &PreferStringStartsEndsWithRule, nil, []rule_tester.InvalidTestCase{
			// CommonJS under NodeNext (`.cts` and `.ts` without `"type": "module"`) -> withhold autofix
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.cts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
				FileName: "entry.cts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.ts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			// ESM under NodeNext (`.mts`) -> exported primitive binding is immutable (autofix safe)
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
			// Under `noEmit: true` (Node native type stripping), inline `type` imports/re-exports remain runtime deps -> withhold autofix
			{
				Code:     "import { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "import { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			// Top-level `import type` / `export type` ARE erased even under `noEmit: true` -> autofix safe
			{
				Code:     "import type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"import type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
			{
				Code:     "export type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"export type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
		})
	})

	t.Run("emitDeclarationOnly", func(t *testing.T) {
		rule_tester.RunRuleTester(root, emitDeclOnlyConfig, t, &PreferStringStartsEndsWithRule, nil, []rule_tester.InvalidTestCase{
			{
				Code:     "import { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "import { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "import type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"import type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
		})
	})

	t.Run("rewriteRelativeImportExtensions", func(t *testing.T) {
		rule_tester.RunRuleTester(root, rewriteExtConfig, t, &PreferStringStartsEndsWithRule, nil, []rule_tester.InvalidTestCase{
			{
				Code:     "import { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export { type T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"export type { T } from './boot.mts';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
		})
	})

	t.Run("plainNodeNextInlineTypeImports", func(t *testing.T) {
		rule_tester.RunRuleTester(root, plainNodeNextConfig, t, &PreferStringStartsEndsWithRule, nil, []rule_tester.InvalidTestCase{
			{
				Code:     "import { type T } from './boot.mjs';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "export { type T } from './boot.mjs';\nvar prefix = '^foo';\nexport function check(s: string) {\n  return s.match(new RegExp(prefix)) !== null;\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
			{
				Code:     "import type { T } from './boot.mjs';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.mts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"import type { T } from './boot.mjs';\nvar prefix = '^foo';\nexport function check(s: string, _t?: T) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
		})
	})

	t.Run("packageJsonType", func(t *testing.T) {
		esmPkgRoot := fixtures.GetRootDir()
		esmPkgRoot.FS = hostfs.NewOverlayVFS(esmPkgRoot.FS, map[string]string{
			tspath.ResolvePath(esmPkgRoot.Dir, nodeNextConfig): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "module": "nodenext",
    "moduleResolution": "nodenext"
  }
}`,
			tspath.ResolvePath(esmPkgRoot.Dir, "package.json"): `{"type": "module"}`,
		})
		rule_tester.RunRuleTester(esmPkgRoot, nodeNextConfig, t, &PreferStringStartsEndsWithRule, nil, []rule_tester.InvalidTestCase{
			// `.ts` inside a `"type": "module"` package under NodeNext is ESM -> autofix safe
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.ts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
				Output:   []string{"export const prefix = '^foo';\nexport function check(s: string) {\n  return s.startsWith(\"foo\");\n}\n"},
			},
			// `.cts` inside a `"type": "module"` package is still CommonJS -> withhold autofix
			{
				Code:     "export const prefix = '^foo';\nexport function check(s: string) {\n  return new RegExp(prefix).test(s);\n}\n",
				FileName: "entry.cts",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
			},
		})
	})
}

func TestRegExpEscapeCacheLinear(t *testing.T) {
	const callCount = 64
	var b strings.Builder
	b.WriteString("function check(s: string) {\n  const re = /^foo/;\n")
	for range callCount {
		b.WriteString("  re.test(s);\n")
	}
	b.WriteString("}\n")

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	prog, sourceFile, err := helper.CreateTestProgram(b.String(), "escape-cache.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}

	var h *ruleHelper
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(prog),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     PreferStringStartsEndsWithRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					h = &ruleHelper{ctx: ctx}
					return rule.RuleListeners{
						ast.KindCallExpression: func(node *ast.Node) {
							h.checkRegExpTest(node)
						},
					}
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})

	if len(diagnostics) != callCount {
		t.Fatalf("diagnostics = %d, want %d", len(diagnostics), callCount)
	}
	if h == nil || h.escapeRefScans != 1 {
		t.Fatalf("escapeRefScans = %d, want 1 (cached across %d calls)", h.escapeRefScans, callCount)
	}
}

func TestPrecedingStatementCacheLinear(t *testing.T) {
	const count = 64
	var b strings.Builder
	for i := range count {
		fmt.Fprintf(&b, "const re%d = /^foo%d/;\n", i, i)
	}
	b.WriteString("function check(s: string) {\n")
	for i := range count {
		fmt.Fprintf(&b, "  re%d.test(s);\n", i)
	}
	b.WriteString("}\n")

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	prog, sourceFile, err := helper.CreateTestProgram(b.String(), "stmt-cache.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}

	var h *ruleHelper
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(prog),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     PreferStringStartsEndsWithRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					h = &ruleHelper{ctx: ctx}
					return rule.RuleListeners{
						ast.KindCallExpression: func(node *ast.Node) {
							h.checkRegExpTest(node)
						},
					}
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})

	if len(diagnostics) != count {
		t.Fatalf("diagnostics = %d, want %d", len(diagnostics), count)
	}
	if h == nil || h.precedingStmtChecks > count+1 {
		t.Fatalf("precedingStmtChecks = %d, want <= %d (linear scan cached per block)", h.precedingStmtChecks, count+1)
	}
}
