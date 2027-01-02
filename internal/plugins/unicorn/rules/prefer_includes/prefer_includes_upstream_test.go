// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-includes.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/shared/simple-array-search-rule-tests.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-includes.md
package prefer_includes_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_includes"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func isIdentPart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func indexInvalid(filename, code, method, output string) rule_tester.InvalidTestCase {
	idx := -1
	for searchFrom := 0; searchFrom < len(code); {
		rel := strings.Index(code[searchFrom:], method)
		if rel < 0 {
			break
		}
		pos := searchFrom + rel
		end := pos + len(method)
		prevOK := pos > 0 && !isIdentPart(code[pos-1]) && (code[pos-1] == '.' || code[pos-1] == '/' || code[pos-1] == ' ' || code[pos-1] == '\t' || code[pos-1] == '\n')
		nextOK := end == len(code) || !isIdentPart(code[end])
		if prevOK && nextOK {
			idx = pos
			break
		}
		searchFrom = end
	}
	if idx < 0 {
		panic("indexInvalid: could not locate method " + method + " in: " + code)
	}
	before := code[:idx]
	line := strings.Count(before, "\n") + 1
	column := ecmascript.StringCodeUnitCount(before[strings.LastIndexByte(before, '\n')+1:]) + 1
	tc := rule_tester.InvalidTestCase{
		FileName: filename,
		Code:     code,
		Errors: []rule_tester.InvalidTestCaseError{{
			MessageId: "prefer-includes",
			Message:   "Use `.includes()`, rather than `." + method + "()`, when checking for existence.",
			Line:      line,
			Column:    column,
			EndLine:   line,
			EndColumn: column + len(method),
		}},
	}
	if output != "" {
		tc.Output = []string{output}
	}
	return tc
}

func someInvalid(filename, code, output, suggestion string) rule_tester.InvalidTestCase {
	tc := rule_tester.InvalidTestCase{
		FileName: filename,
		Code:     code,
	}
	if output != "" {
		tc.Output = []string{output}
	}
	for searchFrom := 0; searchFrom < len(code); {
		rel := strings.Index(code[searchFrom:], "some")
		if rel < 0 {
			break
		}
		pos := searchFrom + rel
		end := pos + len("some")
		// Match only `.some` or `*/some` property identifier occurrences with clean boundaries.
		if pos > 0 && (code[pos-1] == '.' || code[pos-1] == '/') && (end == len(code) || !isIdentPart(code[end])) {
			before := code[:pos]
			line := strings.Count(before, "\n") + 1
			column := ecmascript.StringCodeUnitCount(before[strings.LastIndexByte(before, '\n')+1:]) + 1
			tc.Errors = append(tc.Errors, rule_tester.InvalidTestCaseError{
				MessageId: "prefer-includes-over-some/error",
				Message:   "Use `.includes()` instead of `.some()` when checking value existence.",
				Line:      line,
				Column:    column,
				EndLine:   line,
				EndColumn: column + len("some"),
			})
		}
		searchFrom = end
	}
	if len(tc.Errors) == 0 {
		panic("someInvalid: could not locate .some in: " + code)
	}
	if suggestion != "" {
		tc.Errors[0].Suggestions = []rule_tester.InvalidTestCaseSuggestion{{
			MessageId: "prefer-includes-over-some/suggestion",
			Output:    suggestion,
		}}
	}
	return tc
}

func TestPreferIncludesUpstream(t *testing.T) {
	t.Run("indexOf and lastIndexOf", testUpstreamIndexOf)
	t.Run("some simple search", testUpstreamSomeSearch)
	t.Run("some type-aware searches", testUpstreamTypeAwareSome)
	t.Run("some boolean predicates", testUpstreamBooleanPredicate)
	t.Run("source-only untyped cases", testUpstreamSourceOnly)
	t.Run("vue templates", func(t *testing.T) {
		t.Skip("rslint has no Vue template parser; upstream Vue SFC template cases are not applicable")
	})
}

func testUpstreamIndexOf(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Already valid
		{Code: `str.includes('foo')`, FileName: "case.js"},
		{Code: `'foobar'.includes('foo')`, FileName: "case.js"},
		{Code: `[1,2,3].includes(4)`, FileName: "case.js"},
		{Code: `f(0) < 0`, FileName: "case.js"},
		// lastIndexOf with fromIndex or spread
		{Code: `foo.lastIndexOf(bar, 0) !== -1`, FileName: "case.js"},
		{Code: `foo.lastIndexOf(bar, 1) !== -1`, FileName: "case.js"},
		{Code: `values.lastIndexOf(...args) !== -1`, FileName: "case.js"},
		{Code: `values.lastIndexOf(value, ...rest) === -1`, FileName: "case.js"},
		{Code: `values.lastIndexOf((read(), needle), (readIndex(), 0)) !== -1;`, FileName: "case.js"},
		{Code: `values.indexOf((read(), needle), 0, extra) !== -1;`, FileName: "case.js"},
		// NaN
		{Code: `array.indexOf(NaN) !== -1`, FileName: "case.js"},
		{Code: `array.indexOf(NaN) === -1`, FileName: "case.js"},
		{Code: `array.lastIndexOf(NaN) !== -1`, FileName: "case.js"},
		{Code: `str.indexOf(NaN) < 0`, FileName: "case.js"},
		{Code: `array.indexOf(Number.NaN) !== -1`, FileName: "case.js"},
		{Code: `const notANumber = NaN; array.indexOf(notANumber) !== -1`, FileName: "case.js"},
		{Code: `array.indexOf(Math.sqrt(-1)) !== -1`, FileName: "case.js"},
		// RegExp on non-array / string / unknown receiver
		{Code: `function run(...values) { values = source; return values.indexOf(/x/) !== -1; }`, FileName: "case.js"},
		{Code: `function run({...values}) { return values.indexOf(/x/) !== -1; }`, FileName: "case.js"},
		{Code: `const pattern = /a/; const value = String(pattern); value.indexOf(pattern) !== -1;`, FileName: "case.js"},
		{Code: `const pattern = RegExp("a"); const value = "missing"; value.lastIndexOf(pattern) === -1;`, FileName: "case.js"},
		{Code: `const pattern = new RegExp("a", "i"); const value = "missing"; value.indexOf(pattern) >= 0;`, FileName: "case.js"},
		{Code: `value.indexOf(/a/) !== -1;`, FileName: "case.ts"},
		{Code: `value.lastIndexOf(new RegExp("a")) === -1;`, FileName: "case.ts"},
		{Code: `"/a/".indexOf((/a/)) >= 0;`, FileName: "case.ts"},
		{Code: `"/a/".indexOf((read(), /a/), 0) !== -1;`, FileName: "case.ts"},
		{Code: `const pattern = /a/; const alias = pattern; "/a/".indexOf(alias) !== -1;`, FileName: "case.ts"},
		{Code: `"/a/".indexOf(/* keep */ /a/) !== -1;`, FileName: "case.ts"},
		{Code: `function check(value: string, pattern: RegExp) { return value.indexOf(pattern) !== -1; }`, FileName: "case.ts"},
		{Code: `(value as string).indexOf((/a/ as RegExp)) !== -1;`, FileName: "case.ts"},
		{Code: `value!.lastIndexOf((/a/ satisfies RegExp)) === -1;`, FileName: "case.ts"},
		{Code: `function getPattern() { return /a/; } const value = "/a/"; value.indexOf(getPattern()) !== -1;`, FileName: "case.ts"},
		{Code: `const view = <div>{value.indexOf(/a/) !== -1}</div>;`, FileName: "case.jsx"},
	}

	// Both indexOf and lastIndexOf valid variants.
	for _, base := range []string{
		`str.indexOf('foo') < -1`,
		`str.indexOf('foo') <= -2`,
		`str.indexOf('foo') !== -n`,
		`str.indexOf('foo') !== 1`,
		`str.indexOf('foo') === -2`,
		`!str.indexOf('foo') === 1`,
		`!str.indexOf('foo') === -n`,
		`null.indexOf('foo') !== 1`,
		`something.indexOf(foo, 0, another) !== -1`,
		`_.indexOf(foo, bar) !== -1`,
		`lodash.indexOf(foo, bar) !== -1`,
		`underscore.indexOf(foo, bar) !== -1`,
	} {
		valid = append(valid,
			rule_tester.ValidTestCase{Code: base, FileName: "case.js"},
			rule_tester.ValidTestCase{Code: strings.Replace(base, ".indexOf", ".lastIndexOf", 1), FileName: "case.js"},
		)
	}

	invalid := []rule_tester.InvalidTestCase{
		// Keyword spacing around parenthesized LHS
		indexInvalid("case.js", `function f() {return(array.indexOf(read(/* keep */))) !== -1;}`, "indexOf", `function f() {return array.includes(read(/* keep */));}`),
		indexInvalid("case.js", `function f() {throw(array.indexOf(read(/* keep */))) !== -1;}`, "indexOf", `function f() {throw array.includes(read(/* keep */));}`),
		indexInvalid("case.js", `if (flag) {}else(array.indexOf(read(/* keep */))) !== -1;`, "indexOf", `if (flag) {}else array.includes(read(/* keep */));`),
		indexInvalid("case.js", `do(array.indexOf(read(/* keep */))) !== -1;while (flag);`, "indexOf", `do array.includes(read(/* keep */));while (flag);`),
		// Preserved comments inside target/arguments
		indexInvalid("case.js", `getValues(/* keep */).indexOf(value) !== -1;`, "indexOf", `getValues(/* keep */).includes(value);`),
		indexInvalid("case.js", `values.indexOf(getValue(/* keep */)) === -1;`, "indexOf", `!values.includes(getValue(/* keep */));`),
		indexInvalid("case.js", `values.indexOf((/* keep */ value), 0) >= 0;`, "indexOf", `values.includes((/* keep */ value));`),
		indexInvalid("case.js", `values.indexOf(value, getStart(/* keep */)) !== -1;`, "indexOf", `values.includes(value, getStart(/* keep */));`),
		indexInvalid("case.ts", `(values as /* keep */ string[]).indexOf(value) !== -1;`, "indexOf", `(values as /* keep */ string[]).includes(value);`),
		indexInvalid("case.js", "values.indexOf(getValue(\r\n  // keep\r\n)) === -1;", "indexOf", "!values.includes(getValue(\r\n  // keep\r\n));"),
		// Comments outside preserved ranges -> report without fix
		indexInvalid("case.js", `values./* keep */indexOf(value) !== -1;`, "indexOf", ""),
		indexInvalid("case.js", `values.indexOf(value, (/* keep */ 0)) !== -1;`, "indexOf", ""),
		indexInvalid("case.js", `(values.indexOf(value) /* keep */) !== -1;`, "indexOf", ""),
		indexInvalid("case.js", `foo.indexOf(/* keep */ x) !== -1`, "indexOf", ""),
		indexInvalid("case.js", `foo.indexOf(x /* keep */) !== -1`, "indexOf", ""),
		indexInvalid("case.js", `foo.indexOf(x, /* keep */ 0) !== -1`, "indexOf", ""),
		indexInvalid("case.js", `foo.indexOf(x) /* keep */ !== -1`, "indexOf", ""),
		indexInvalid("case.js", `foo.indexOf(x) !== /* keep */ -1`, "indexOf", ""),
		indexInvalid("case.js", "foo.indexOf(x)\n// keep\n!== -1", "indexOf", ""),
		indexInvalid("case.js", `array /* keep */ .indexOf(value) > -1`, "indexOf", ""),
		indexInvalid("case.js", `array /* keep */ .lastIndexOf(value) === -1`, "lastIndexOf", ""),
		indexInvalid("case.js", `/* keep */ array.indexOf(value) > -1`, "indexOf", `/* keep */ array.includes(value)`),
		// fromIndex & spread & no-arg
		indexInvalid("case.js", `foo.indexOf(bar, 0) !== -1`, "indexOf", `foo.includes(bar)`),
		indexInvalid("case.js", `foo.indexOf(bar, 1) !== -1`, "indexOf", `foo.includes(bar, 1)`),
		indexInvalid("case.js", `values.indexOf(...args) !== -1`, "indexOf", `values.includes(...args)`),
		indexInvalid("case.js", `str.lastIndexOf('foo') <= -1`, "lastIndexOf", `!str.includes('foo')`),
		indexInvalid("case.js", `str.indexOf() !== -1`, "indexOf", `str.includes()`),
		// Sequence arguments
		indexInvalid("case.js", `values.indexOf(((read(), needle)), ((readIndex(), 2))) !== -1;`, "indexOf", `values.includes((read(), needle), (readIndex(), 2));`),
		indexInvalid("case.js", `values.indexOf((read(), needle), 0) === -1;`, "indexOf", `!values.includes((read(), needle));`),
		indexInvalid("case.js", `values.indexOf((read(), needle), (readIndex(), 0)) < 0;`, "indexOf", `!values.includes((read(), needle), (readIndex(), 0));`),
		indexInvalid("case.js", `values.indexOf((read(), /* keep */ needle)) !== -1;`, "indexOf", `values.includes((read(), /* keep */ needle));`),
		indexInvalid("case.js", `values.indexOf(needle, (readIndex(), /* keep */ 2)) !== -1;`, "indexOf", `values.includes(needle, (readIndex(), /* keep */ 2));`),
		indexInvalid("case.ts", `(values as string[]).indexOf((read(), needle as string), (readIndex(), 2 satisfies number)) !== -1;`, "indexOf", `(values as string[]).includes((read(), needle as string), (readIndex(), 2 satisfies number));`),
		indexInvalid("case.ts", `values!.lastIndexOf((read(), needle!)) == -1;`, "lastIndexOf", `!values!.includes((read(), needle!));`),
		indexInvalid("case.jsx", `const view = <div>{values.indexOf((read(), needle)) !== -1}</div>;`, "indexOf", `const view = <div>{values.includes((read(), needle))}</div>;`),
		// Shadowed NaN
		indexInvalid("case.js", `function f(NaN) { return array.indexOf(NaN) !== -1; }`, "indexOf", `function f(NaN) { return array.includes(NaN); }`),
		// Known arrays & non-strings with RegExp search
		indexInvalid("case.js", `/** @param {Array<RegExp>} values */ function run(values) { return (values ?? []).indexOf(/x/) !== -1; }`, "indexOf", `/** @param {Array<RegExp>} values */ function run(values) { return (values ?? []).includes(/x/); }`),
		indexInvalid("case.js", `/** @param {...RegExp} values */ function run(...values) { return values.indexOf(/x/) !== -1; }`, "indexOf", `/** @param {...RegExp} values */ function run(...values) { return values.includes(/x/); }`),
		indexInvalid("case.js", `const pattern = /a/; [pattern].indexOf(pattern) !== -1;`, "indexOf", `const pattern = /a/; [pattern].includes(pattern);`),
		indexInvalid("case.js", `const pattern = /a/; Array.of(pattern).lastIndexOf(pattern) < 0;`, "lastIndexOf", `const pattern = /a/; !Array.of(pattern).includes(pattern);`),
		indexInvalid("case.js", `const pattern = /a/; Array.from([pattern]).indexOf(pattern) !== -1;`, "indexOf", `const pattern = /a/; Array.from([pattern]).includes(pattern);`),
		indexInvalid("case.js", `const pattern = /a/; new Array(pattern).lastIndexOf(pattern) !== -1;`, "lastIndexOf", `const pattern = /a/; new Array(pattern).includes(pattern);`),
		indexInvalid("case.ts", `function check(values: RegExp[], pattern: RegExp) { return values.indexOf(pattern) !== -1; }`, "indexOf", `function check(values: RegExp[], pattern: RegExp) { return values.includes(pattern); }`),
		indexInvalid("case.ts", `function check(values: readonly RegExp[], pattern: RegExp) { return values.lastIndexOf(pattern) === -1; }`, "lastIndexOf", `function check(values: readonly RegExp[], pattern: RegExp) { return !values.includes(pattern); }`),
		indexInvalid("case.ts", `function check(values: Uint8Array, pattern: RegExp) { return values.indexOf(pattern) < 0; }`, "indexOf", `function check(values: Uint8Array, pattern: RegExp) { return !values.includes(pattern); }`),
		indexInvalid("case.ts", `const pattern = /a/; (values as RegExp[]).indexOf((pattern as RegExp)) !== -1;`, "indexOf", `const pattern = /a/; (values as RegExp[]).includes(pattern as RegExp);`),
		indexInvalid("case.js", `"a".indexOf(String(/a/)) === -1;`, "indexOf", `!"a".includes(String(/a/));`),
		indexInvalid("case.ts", `function getValues() { return [/a/]; } getValues().indexOf(/a/) !== -1;`, "indexOf", `function getValues() { return [/a/]; } getValues().includes(/a/);`),
		indexInvalid("case.jsx", `const pattern = /a/; const view = <div>{[pattern].indexOf(pattern) !== -1}</div>;`, "indexOf", `const pattern = /a/; const view = <div>{[pattern].includes(pattern)}</div>;`),
		// Erased TS assertions before exponentiation & non-exponentiation.
		// Unparenthesized assertions before `**` are TS1005 syntax errors in TypeScript 7 / tsgo.
		{
			FileName: "case.ts",
			Code:     `array.indexOf(value) < 0 as any ** 2;`,
			Output:   []string{`(!array.includes(value)) as any ** 2;`},
			Skip:     true,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "prefer-includes"}},
		},
		{
			FileName: "case.ts",
			Code:     "setup()\narray.indexOf(value) < 0 as any ** 2;",
			Output:   []string{"setup()\n;(!array.includes(value)) as any ** 2;"},
			Skip:     true,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "prefer-includes"}},
		},
		{
			FileName: "case.ts",
			Code:     `(array.indexOf(value) < 0) as any ** 2;`,
			Output:   []string{`(!array.includes(value)) as any ** 2;`},
			Skip:     true,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "prefer-includes"}},
		},
		{
			FileName: "case.ts",
			Code:     `array.lastIndexOf(value) < 0 satisfies boolean as any ** 2;`,
			Output:   []string{`(!array.includes(value)) satisfies boolean as any ** 2;`},
			Skip:     true,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "prefer-includes"}},
		},
		{
			FileName: "case.ts",
			Code:     `array.indexOf(/* keep */ value) < 0 as any ** 2;`,
			Skip:     true,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "prefer-includes"}},
		},
		indexInvalid("case.ts", `array.indexOf(value) < 0 as boolean;`, "indexOf", `!array.includes(value) as boolean;`),
		indexInvalid("case.ts", `array.indexOf(value) < 0 satisfies boolean;`, "indexOf", `!array.includes(value) satisfies boolean;`),
		indexInvalid("case.ts", "setup()\narray.indexOf(value) < 0 as boolean;", "indexOf", "setup()\n!array.includes(value) as boolean;"),
		indexInvalid("case.ts", `(array.indexOf(value) < 0 as any) ** 2;`, "indexOf", `((!array.includes(value)) as any) ** 2;`),
		indexInvalid("case.ts", `((array.indexOf(value) < 0) as any) ** 2;`, "indexOf", `((!array.includes(value)) as any) ** 2;`),
		// Object-derived receiver prefix hidden by parens around call
		indexInvalid("case.js", `({array: [1]}.array.indexOf(1)) >= 0;`, "indexOf", `({array: [1]}.array).includes(1);`),
		indexInvalid("case.js", `const found = ({array: [1]}.array.indexOf(1)) >= 0;`, "indexOf", `const found = {array: [1]}.array.includes(1);`),
	}

	// Snapshot indexOf / lastIndexOf pairs
	for _, pair := range [][2]string{
		{`'foobar'.indexOf('foo') !== -1`, `'foobar'.includes('foo')`},
		{`str.indexOf('foo') != -1`, `str.includes('foo')`},
		{`str.indexOf('foo') > -1`, `str.includes('foo')`},
		{`str.indexOf('foo') <= -1`, `!str.includes('foo')`},
		{`str.indexOf('foo') == -1`, `!str.includes('foo')`},
		{`'foobar'.indexOf('foo') >= 0`, `'foobar'.includes('foo')`},
		{`[1,2,3].indexOf(4) !== -1`, `[1,2,3].includes(4)`},
		{`str.indexOf('foo') < 0`, `!str.includes('foo')`},
		{`''.indexOf('foo') < 0`, `!''.includes('foo')`},
		{`(a || b).indexOf('foo') === -1`, `!(a || b).includes('foo')`},
	} {
		invalid = append(invalid,
			indexInvalid("case.js", pair[0], "indexOf", pair[1]),
			indexInvalid("case.js", strings.Replace(pair[0], ".indexOf", ".lastIndexOf", 1), "lastIndexOf", pair[1]),
		)
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_includes.PreferIncludesRule, valid, invalid)
}

func testUpstreamSomeSearch(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		{Code: `const some = foo.some`, FileName: "case.js"},
		{Code: `foo.some()`, FileName: "case.js"},
		{Code: `foo.some(function (x) {return x === 1;}, bar)`, FileName: "case.js"},
		{Code: `foo.some(...[function (x) {return x === 1;}])`, FileName: "case.js"},
		{Code: `new foo.some(x => x === 1)`, FileName: "case.js"},
		{Code: `some(x => x === 1)`, FileName: "case.js"},
		{Code: `foo["some"](x => x === 1)`, FileName: "case.js"},
		{Code: `foo[some](x => x === 1)`, FileName: "case.js"},
		{Code: `foo.not_some(x => x === 1)`, FileName: "case.js"},
		{Code: `foo.some(myFunction)`, FileName: "case.js"},
		{Code: `foo.some((x, i) => x === i)`, FileName: "case.js"},
		{Code: `foo.some((x, i) => {return x === i})`, FileName: "case.js"},
		{Code: `foo.some(function(x, i) {return x === i})`, FileName: "case.js"},
		{Code: `foo.some(({x}) => x === 1)`, FileName: "case.js"},
		{Code: `foo.some(({x}) => {return x === 1})`, FileName: "case.js"},
		{Code: `foo.some(function({x}) {return x === 1})`, FileName: "case.js"},
		{Code: `foo.some(function * (x) {return x === 1})`, FileName: "case.js"},
		{Code: `foo.some(async (x) => x === 1)`, FileName: "case.js"},
		{Code: `foo.some(async (x) => {return x === 1})`, FileName: "case.js"},
		{Code: `foo.some(async function(x) {return x === 1})`, FileName: "case.js"},
		{Code: `foo.some(x => {return;})`, FileName: "case.js"},
		{Code: `foo.some(function (x) {return;})`, FileName: "case.js"},
		{Code: `foo.some((x = 1) => {return;})`, FileName: "case.js"},
		{Code: `foo.some(() => {return;})`, FileName: "case.js"},
		{Code: `foo.some(({x}) => {noop();return x === 1})`, FileName: "case.js"},
		{Code: `foo.some(({x}) => {bar(x === 1)})`, FileName: "case.js"},
		{Code: `foo.some(x => x - 1)`, FileName: "case.js"},
		{Code: `foo.some(x => {return x - 1})`, FileName: "case.js"},
		{Code: `foo.some(function (x){return x - 1})`, FileName: "case.js"},
		{Code: `foo.some(x => x !== 1)`, FileName: "case.js"},
		{Code: `foo.some(x => {return x !== 1})`, FileName: "case.js"},
		{Code: `foo.some(function (x){return x !== 1})`, FileName: "case.js"},
		{Code: `foo.some(x => 1 === 1.0)`, FileName: "case.js"},
		{Code: `foo.some(x => {return 1 === 1.0})`, FileName: "case.js"},
		{Code: `foo.some(function (x){return 1 === 1.0})`, FileName: "case.js"},
		{Code: `foo.some(x => x === x)`, FileName: "case.js"},
		{Code: `foo.some(x => y === 1)`, FileName: "case.js"},
		{Code: `foo.some(x => x + "foo" === "foo" + x)`, FileName: "case.js"},
		{Code: `foo.some(x => x === "foo" + x)`, FileName: "case.js"},
		{Code: `foo.some(x => x === (function (){return x === "1"})())`, FileName: "case.js"},
		{Code: `foo.some(function fn(x) {return x === fn(y)})`, FileName: "case.js"},
		{Code: `foo.some(function(x) {return x === arguments.length})`, FileName: "case.js"},
		{Code: `foo.some(function(x) {return x === this.length})`, FileName: "case.js"},
		{Code: `foo.includes(0)`, FileName: "case.js"},
		{Code: `function f(foo: Set<number>) { return foo.some(x => x === 1); }`, FileName: "case.ts"},
		// NaN
		{Code: `array.some(element => element === NaN);`, FileName: "case.js"},
		{Code: `array.some(element => NaN === element);`, FileName: "case.js"},
		{Code: `array.some(function (element) { return element === NaN; });`, FileName: "case.js"},
		{Code: `array.some(element => element === Number.NaN);`, FileName: "case.js"},
		{Code: `const notANumber = 0 / 0; array.some(element => element === notANumber);`, FileName: "case.js"},
		// Iterators
		{Code: `const set = new Set(["a", "b", "c"]); set.values().some(value => value === "a");`, FileName: "case.js"},
		{Code: `const set = new Set(["a", "b", "c"]); set.values().some(value => value === "a");`, FileName: "case.ts"},
		{Code: `const keys = new Map([[1, "a"]]).keys(); keys.some(key => key === 1);`, FileName: "case.js"},
		{Code: `Iterator.from([1, 2]).take(1).some(value => value === 1);`, FileName: "case.js"},
		{Code: `function* generate() { yield 1; } generate().some(value => value === 1);`, FileName: "case.js"},
		{Code: `declare const values: string[] | IteratorObject<string>; values.some((value: string) => value === "a");`, FileName: "case.ts"},
		// Docs valid examples
		{Code: `foo.some(x => x == undefined);`, FileName: "case.js"},
		{Code: `foo.some(x => (x === 'foo') && isValid());`, FileName: "case.js"},
		{Code: `foo.some(x => y.x === 'foo');`, FileName: "case.js"},
		{Code: "foo.some(x => {\n\tconst bar = getBar();\n\treturn x === bar;\n});", FileName: "case.js"},
	}

	invalid := []rule_tester.InvalidTestCase{
		someInvalid("case.js", `values.some(x => x === "foo")`, `values.includes("foo")`, ""),
		someInvalid("case.js", `values?.some(x => x === "foo")`, `values?.includes("foo")`, ""),
		someInvalid("case.js", `values.some(x => "foo" === x)`, `values.includes("foo")`, ""),
		someInvalid("case.js", `values.some(x => {return x === "foo";})`, `values.includes("foo")`, ""),
		someInvalid("case.js", `values.some(function (x) {return x === "foo";})`, `values.includes("foo")`, ""),
		someInvalid("case.js", "// 1\n(0, values)\n\t// 2\n\t./* 3 */some /* 3 */ (\n\t\t/* 4 */\n\t\tx /* 5 */ => /* 6 */ x /* 7 */ === /* 8 */ \"foo\" /* 9 */\n\t) /* 10 */", "", ""),
		someInvalid("case.js", "foo.some(function (element) {\n\treturn element === bar.some(x => x === 1);\n});",
			"foo.some(function (element) {\n\treturn element === bar.includes(1);\n});",
			"foo.includes(bar.some(x => x === 1));"),
		someInvalid("case.js", `values.some(x => x === (0, "foo"))`, `values.includes((0, "foo"))`, ""),
		someInvalid("case.js", `values.some((x => x === (0, "foo")))`, `values.includes((0, "foo"))`, ""),
		someInvalid("case.js", "function fn() {\n\tfoo.some(x => x === arguments.length)\n}", "function fn() {\n\tfoo.includes(arguments.length)\n}", ""),
		someInvalid("case.js", "function fn() {\n\tfoo.some(x => x === this[1])\n}", "function fn() {\n\tfoo.includes(this[1])\n}", ""),
		someInvalid("case.js", `values.some(x => x === foo())`, "", `values.includes(foo())`),
		someInvalid("case.js", "foo.some(function a(x) {\n\treturn x === (function (a) {\n\t\treturn a(this) === arguments[1]\n\t}).call(thisObject, anotherFunctionNamedA, secondArgument)\n})",
			"", "foo.includes((function (a) {\n\t\treturn a(this) === arguments[1]\n\t}).call(thisObject, anotherFunctionNamedA, secondArgument))"),
		someInvalid("case.js", `const target = 2; values.some(item => item === target);`, `const target = 2; values.includes(target);`, ""),
		someInvalid("case.js", `values.some(item => item === /* keep */ target.id);`, "", ""),
		// Comments inside callback
		someInvalid("case.js", `foo.some(bar => /* keep */ bar === baz)`, "", ""),
		someInvalid("case.js", `foo.some(bar => bar /* keep */ === baz)`, "", ""),
		someInvalid("case.js", `foo.some(bar => bar === /* keep */ baz)`, "", ""),
		someInvalid("case.js", `foo.some(bar => { /* keep */ return bar === baz; })`, "", ""),
		// Shadowed NaN
		someInvalid("case.js", `function f(NaN) { return array.some(element => element === NaN); }`, `function f(NaN) { return array.includes(NaN); }`, ""),
		// Side effects stay suggestions
		someInvalid("case.js", `let value = 1; const found = [1, 2].some(item => item === (value += 1));`, "", `let value = 1; const found = [1, 2].includes((value += 1));`),
		// Iterators converted to arrays / custom values() returning array
		someInvalid("case.js", `Iterator.from([1]).toArray().some(value => value === 1);`, `Iterator.from([1]).toArray().includes(1);`, ""),
		someInvalid("case.js", `Object.values({first: 1}).some(value => value === 1);`, `Object.values({first: 1}).includes(1);`, ""),
		someInvalid("case.ts", `declare const collection: {values(): string[]}; collection.values().some(value => value === "a");`, `declare const collection: {values(): string[]}; collection.values().includes("a");`, ""),
		someInvalid("case.ts", `declare const collection: {values(): Uint8Array | undefined}; collection.values()?.some(value => value === 1);`, `declare const collection: {values(): Uint8Array | undefined}; collection.values()?.includes(1);`, ""),
		// TypeScript expressions in callback
		someInvalid("case.ts", `values.some(item => item === (getTarget() as number));`, "", `values.includes((getTarget() as number));`),
		someInvalid("case.ts", "function foo() {\n\treturn (bar as string[]).some(x => x === \"foo\");\n}", "function foo() {\n\treturn (bar as string[]).includes(\"foo\");\n}", ""),
	}

	for _, expr := range []string{"target", "target.id", "target?.id", "1 + 2", "-2n", "+1n", "undefined", "/item/u", "`item`"} {
		invalid = append(invalid, someInvalid("case.js", `values.some(item => item === `+expr+`);`, `values.includes(`+expr+`);`, ""))
	}
	for _, expr := range []string{"(target as number)", "(target satisfies number)", "target!", "<number>target", "(-2 as number)", "(2 satisfies number)", "2!", "<number>2"} {
		invalid = append(invalid, someInvalid("case.ts", `values.some(item => item === `+expr+`);`, `values.includes(`+expr+`);`, ""))
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_includes.PreferIncludesRule, valid, invalid)
}

func testUpstreamTypeAwareSome(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		{Code: `const values = ["small", "medium", "large"] as const; declare const input: string; values.some(value => value === input);`, FileName: "case.ts"},
		{Code: `declare const values: readonly {id: string; label: string}[]; declare const input: {id: string}; values.some(value => value === input);`, FileName: "case.ts"},
		{Code: `const values = ["small", "medium", "large"] as const; declare const input: string; values.some(value => input === value);`, FileName: "case.ts"},
		{Code: `function check<Type>(value: unknown, values: readonly Type[]): value is Type { return values.some(option => option === value); }`, FileName: "case.ts"},
		{Code: `function check<Type extends readonly ["small", "large"]>(values: Type, input: string) { return values.some(value => value === input); }`, FileName: "case.ts"},
		{Code: `declare const values: string[]; declare const input: string | undefined; values.some(value => {return value === input;});`, FileName: "case.ts"},
		{Code: `const values = ["small", "medium", "large"] as const; declare function getInput(): string; values.some(value => value === getInput());`, FileName: "case.ts"},
		{Code: `const values = ["small", "medium", "large"] as const; declare const input: string; values.some((value: string) => value === input);`, FileName: "case.ts"},
		{Code: `declare const values: string[] | number[]; declare const input: string; values.some(value => value === input);`, FileName: "case.ts"},
		{Code: `declare const values: readonly ["small"] | undefined; declare const input: string; values?.some(value => value === input);`, FileName: "case.ts"},
		{Code: `declare const values: string[] | {some(callback: (value: string) => boolean): boolean; includes?: (value: string) => boolean}; values.some((value: string) => value === "small");`, FileName: "case.ts"},
		{Code: `declare const values: BigInt64Array; declare const input: unknown; values.some(value => value === input);`, FileName: "case.ts"},
		{Code: "/** @type {readonly (\"small\" | \"large\")[]} */\nconst values = [\"small\", \"large\"];\n/** @param {string} input */\nfunction check(input) { return values.some(value => value === input); }", FileName: "case.js"},
	}

	invalid := []rule_tester.InvalidTestCase{
		someInvalid("case.ts", `declare const values: string[]; declare const input: string; values.some(value => value === input);`,
			`declare const values: string[]; declare const input: string; values.includes(input);`, ""),
		someInvalid("case.ts", `declare const values: readonly {id: string; label: string}[]; declare const input: {id: string; label: string; extra: boolean}; values.some(value => value === input);`,
			`declare const values: readonly {id: string; label: string}[]; declare const input: {id: string; label: string; extra: boolean}; values.includes(input);`, ""),
		someInvalid("case.ts", `declare const values: string[]; declare function getInput(): string; values.some(value => value === getInput());`,
			"", `declare const values: string[]; declare function getInput(): string; values.includes(getInput());`),
		someInvalid("case.ts", `const values = ["small", "medium", "large"] as const; values.some(value => value === "small");`,
			`const values = ["small", "medium", "large"] as const; values.includes("small");`, ""),
		someInvalid("case.ts", `function check<Type>(input: Type, values: readonly Type[]) { return values.some(value => value === input); }`,
			`function check<Type>(input: Type, values: readonly Type[]) { return values.includes(input); }`, ""),
		someInvalid("case.ts", `function check<Type extends readonly string[]>(values: Type, input: string) { return values.some(value => value === input); }`,
			`function check<Type extends readonly string[]>(values: Type, input: string) { return values.includes(input); }`, ""),
		someInvalid("case.ts", `declare const values: (string | undefined)[]; declare const input: string | undefined; values.some(value => value === input);`,
			`declare const values: (string | undefined)[]; declare const input: string | undefined; values.includes(input);`, ""),
		someInvalid("case.ts", `declare const values: string[] | (string | number)[]; declare const input: string; values.some(value => value === input);`,
			`declare const values: string[] | (string | number)[]; declare const input: string; values.includes(input);`, ""),
		someInvalid("case.ts", `declare const values: string[] | undefined; declare const input: string; values?.some(value => value === input);`,
			`declare const values: string[] | undefined; declare const input: string; values?.includes(input);`, ""),
		someInvalid("case.ts", `declare const values: Uint8Array; declare const input: number; values.some(value => value === input);`,
			`declare const values: Uint8Array; declare const input: number; values.includes(input);`, ""),
		someInvalid("case.ts", `declare const values: BigInt64Array; declare const input: bigint; values.some(value => value === input);`,
			`declare const values: BigInt64Array; declare const input: bigint; values.includes(input);`, ""),
		someInvalid("case.js", "/** @type {string[]} */\nconst values = [\"small\", \"large\"];\n/** @param {string} input */\nfunction check(input) { return values.some(value => value === input); }",
			"/** @type {string[]} */\nconst values = [\"small\", \"large\"];\n/** @param {string} input */\nfunction check(input) { return values.includes(input); }", ""),
		someInvalid("case.ts", `declare const values: any; declare const input: string; values.some((value: unknown) => value === input);`,
			`declare const values: any; declare const input: string; values.includes(input);`, ""),
		someInvalid("case.ts", `function check(values: string[], input: string | undefined) { if (typeof input !== "string") { return; } return values.some(value => value === input); }`,
			`function check(values: string[], input: string | undefined) { if (typeof input !== "string") { return; } return values.includes(input); }`, ""),
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_includes.PreferIncludesRule, valid, invalid)
}

func testUpstreamBooleanPredicate(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		{Code: `const array: number[] = [1, 2, 3]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `const array: number[] = [1, 2, 3]; array.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `const array: unknown[] = [true, false, true]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `const array: unknown[] = [true, false, true]; array.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `const array: Boolean[] = [true, false, true]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `const array: Array<boolean | undefined> = [true, false, undefined]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `const array: Array<boolean | undefined> = [true, false, undefined]; array.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `const array: false[] = [false]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `const array: false[] = [false]; array.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `declare const array: false[] | boolean[]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `declare const array: false[] | boolean[]; array.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `declare const array: true[] | false[]; array.some(value => value);`, FileName: "case.ts"},
		{Code: `declare const array: true[] | false[]; array.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `const collection: {some(callback: (value: boolean) => boolean): boolean} = {} as never; collection.some(value => value);`, FileName: "case.ts"},
		{Code: `const collection: {some(callback: (value: boolean) => boolean): boolean} = {} as never; collection.some(value => Boolean(value));`, FileName: "case.ts"},
		{Code: `export {}; type Array<T> = {some(callback: (value: T) => boolean): boolean}; declare const collection: Array<boolean>; collection.some(value => value);`, FileName: "case.ts"},
		{Code: `export {}; type Array<T> = {some(callback: (value: T) => boolean): boolean}; declare const collection: Array<boolean>; collection.some(value => Boolean(value));`, FileName: "case.ts"},
	}

	invalid := []rule_tester.InvalidTestCase{
		someInvalid("case.ts", `const array: boolean[] = [true, false, true]; array.some(value => value);`, `const array: boolean[] = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: boolean[] = [true, false, true]; array.some(value => {return value;});`, `const array: boolean[] = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: boolean[] = [true, false, true]; array.some(function (value) {return value;});`, `const array: boolean[] = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: boolean[] = [true, false, true]; array.some(value => Boolean(value));`, `const array: boolean[] = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: boolean[] = [true, false, true]; array.some(function (value) {return Boolean(value);});`, `const array: boolean[] = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: Array<boolean> = [true, false, true]; array.some(value => value);`, `const array: Array<boolean> = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: readonly boolean[] = [true, false, true]; array.some(value => value);`, `const array: readonly boolean[] = [true, false, true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: true[] = [true]; array.some(value => value);`, `const array: true[] = [true]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: [true, false] = [true, false]; array.some(value => value);`, `const array: [true, false] = [true, false]; array.includes(true);`, ""),
		someInvalid("case.ts", `const array: boolean[] = [true, false, true]; array.some(value => Boolean(/* keep */ value));`, "", ""),
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_includes.PreferIncludesRule, valid, invalid)
}

func testUpstreamSourceOnly(t *testing.T) {
	// Cases that require source-only (untyped) behavior matching upstream when no TypeScript program is attached.
	cases := []struct {
		name           string
		file           string
		code           string
		wantCount      int
		wantFix        string
		wantSuggestion string
	}{
		{
			name:      "untyped boolean array identity callback",
			file:      "case.js",
			code:      `const array = [true, false, true]; array.some(value => value);`,
			wantCount: 0,
		},
		{
			name:      "untyped boolean array Boolean callback",
			file:      "case.js",
			code:      `const array = [true, false, true]; array.some(value => Boolean(value));`,
			wantCount: 0,
		},
		{
			name:      "untyped Uint8Array RegExp search in JS",
			file:      "case.js",
			code:      `new Uint8Array([1, 2]).indexOf(/a/) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "untyped Uint8Array RegExp search in TS",
			file:      "case.ts",
			code:      `function check(values: Uint8Array, pattern: RegExp) { return values.indexOf(pattern) < 0; }`,
			wantCount: 0,
		},
		{
			name:      "untyped const array with wider string search in TS",
			file:      "case.ts",
			code:      `const values = ["small", "medium", "large"] as const; declare const input: string; values.some(value => value === input);`,
			wantCount: 1,
			wantFix:   `const values = ["small", "medium", "large"] as const; declare const input: string; values.includes(input);`,
		},
		{
			name:           "untyped empty array side-effect search stays suggestion",
			file:           "case.js",
			code:           `let value = 1; const found = [].some(item => item === (value += 1));`,
			wantCount:      1,
			wantSuggestion: `let value = 1; const found = [].includes((value += 1));`,
		},
	}

	root := fixtures.GetRootDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := tspath.ResolvePath(root.Dir, tc.file)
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
						Name:     prefer_includes.PreferIncludesRule.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							if ctx.TypeChecker != nil {
								t.Fatal("source-only test received a type checker")
							}
							return prefer_includes.PreferIncludesRule.Run(ctx, nil)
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
			if len(diagnostics) != tc.wantCount {
				t.Fatalf("got %d diagnostics, want %d: %+v", len(diagnostics), tc.wantCount, diagnostics)
			}
			if tc.wantFix != "" {
				fixed, _, _ := engine.ApplyRuleFixes(tc.code, diagnostics)
				if fixed != tc.wantFix {
					t.Fatalf("got fix %q, want %q", fixed, tc.wantFix)
				}
			}
			if tc.wantSuggestion != "" {
				if len(diagnostics[0].Fixes()) != 0 {
					t.Fatalf("expected suggestion only, got fixes %+v", diagnostics[0].Fixes())
				}
				if diagnostics[0].Suggestions == nil || len(*diagnostics[0].Suggestions) != 1 {
					t.Fatalf("expected 1 suggestion, got %+v", diagnostics[0].Suggestions)
				}
				sug := (*diagnostics[0].Suggestions)[0]
				if sug.Message.Id != "prefer-includes-over-some/suggestion" {
					t.Fatalf("got suggestion messageId %q", sug.Message.Id)
				}
				applied, _, _ := engine.ApplyRuleFixes(tc.code, []rule.RuleDiagnostic{{FixesPtr: &sug.FixesArr}})
				if applied != tc.wantSuggestion {
					t.Fatalf("got suggestion %q, want %q", applied, tc.wantSuggestion)
				}
			}
		})
	}
}
