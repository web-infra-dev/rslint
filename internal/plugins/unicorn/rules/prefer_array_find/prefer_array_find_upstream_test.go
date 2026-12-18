// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-array-find.js
package prefer_array_find_test

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_array_find"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	errZeroIndex                = "error-zero-index"
	errShift                    = "error-shift"
	errPop                      = "error-pop"
	errAtZero                   = "error-at-zero"
	errAtMinusOne               = "error-at-minus-one"
	errSliceMinusOne            = "error-slice-minus-one"
	errDestructuringDeclaration = "error-destructuring-declaration"
	errDestructuringAssignment  = "error-destructuring-assignment"
	errVariable                 = "error-variable"
	suggestionID                = "prefer-array-find/suggestion"
)

func expectedMessage(id string) string {
	switch id {
	case errVariable:
		return "Prefer `.find(…)` over `.filter(…)`."
	case errZeroIndex:
		return "Prefer `.find(…)` over `.filter(…)[0]`."
	case errAtZero:
		return "Prefer `.find(…)` over `.filter(…).at(0)`."
	case errShift:
		return "Prefer `.find(…)` over `.filter(…).shift()`."
	case errPop:
		return "Prefer `.findLast(…)` over `.filter(…).pop()`."
	case errAtMinusOne:
		return "Prefer `.findLast(…)` over `.filter(…).at(-1)`."
	case errSliceMinusOne:
		return "Prefer `.findLast(…)` over `.filter(…).slice(-1)`."
	case errDestructuringDeclaration, errDestructuringAssignment:
		return "Prefer `.find(…)` over destructuring `.filter(…)`."
	default:
		panic("unexpected message id: " + id)
	}
}

func filterSpan(code string, occurrence int) (int, int, int, int) {
	seen := 0
	for searchFrom := 0; searchFrom < len(code); {
		rel := strings.Index(code[searchFrom:], "filter")
		if rel < 0 {
			break
		}
		pos := searchFrom + rel
		end := pos + len("filter")
		prevOK := pos > 0 && (code[pos-1] == '.' || code[pos-1] == '/')
		nextOK := end == len(code) || code[end] == '(' || code[end] == '<'
		if prevOK && nextOK {
			if seen == occurrence {
				before := code[:pos]
				line := strings.Count(before, "\n") + 1
				col := ecmascript.StringCodeUnitCount(before[strings.LastIndexByte(before, '\n')+1:]) + 1
				return line, col, line, col + len("filter")
			}
			seen++
		}
		searchFrom = end
	}
	panic("could not locate .filter in: " + code)
}

func makeError(code, messageID string, occurrence int, suggestions ...rule_tester.InvalidTestCaseSuggestion) rule_tester.InvalidTestCaseError {
	line, col, endLine, endCol := filterSpan(code, occurrence)
	return rule_tester.InvalidTestCaseError{
		MessageId:   messageID,
		Message:     expectedMessage(messageID),
		Line:        line,
		Column:      col,
		EndLine:     endLine,
		EndColumn:   endCol,
		Suggestions: suggestions,
	}
}

func makeSuggestion(output string) rule_tester.InvalidTestCaseSuggestion {
	return rule_tester.InvalidTestCaseSuggestion{
		MessageId: suggestionID,
		Output:    output,
	}
}

func suggestCase(fileName, code, messageID, _ string, output string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		FileName: fileName,
		Code:     code,
		Errors: []rule_tester.InvalidTestCaseError{
			makeError(code, messageID, 0, makeSuggestion(output)),
		},
	}
}

func autofixCase(fileName, code, messageID, output string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		FileName: fileName,
		Code:     code,
		Output:   []string{output},
		Errors: []rule_tester.InvalidTestCaseError{
			makeError(code, messageID, 0),
		},
	}
}

func reportOnlyCase(fileName, code, messageID string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		FileName: fileName,
		Code:     code,
		Errors: []rule_tester.InvalidTestCaseError{
			makeError(code, messageID, 0),
		},
	}
}

func TestPreferArrayFindUpstream(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// JSDoc type annotations (JS & TS)
		{FileName: "case.js", Code: `/** @param {Map<string, number>} values */ function run(values) { return values.filter(value => value > 0)[0]; }`},
		{FileName: "case.js", Code: `/** @returns {Set<number>} */ function read() { return source; } read().filter(value => value > 0).shift();`},
		{FileName: "case.js", Code: `/** @param {() => string} read */ function run(read) { return read().filter(value => value > 0).at(0); }`},
		{FileName: "case.js", Code: `/** @type {ReadonlySet<number>} */ const values = source; const alias = values; alias.filter(value => value > 0).pop();`},
		{FileName: "case.ts", Code: `/** @param {Map<string, number>} values */ function run(values) { return values.filter(value => value > 0)[0]; }`},
		{FileName: "case.ts", Code: `/** @returns {Set<number>} */ function read() { return source; } read().filter(value => value > 0).shift();`},
		{FileName: "case.ts", Code: `/** @param {() => string} read */ function run(read) { return read().filter(value => value > 0).at(0); }`},
		{FileName: "case.ts", Code: `/** @type {ReadonlySet<number>} */ const values = source; const alias = values; alias.filter(value => value > 0).pop();`},
		// TypeScript annotation wins over JSDoc
		{FileName: "case.ts", Code: `/** @param {Array<number>} values */ function run(values: Set<number>) { return values.filter(value => value > 0)[0]; }`},

		// Indexed calls retain their original receiver
		{FileName: "case.js", Code: `const items = array.filter(value => true); items[0]();`},
		{FileName: "case.js", Code: `let foo = array.filter(bar);foo[0](foo[0])[foo[0]];`},
		{FileName: "case.js", Code: "const items = array.filter(value => true); items[0]`template`;"},
		{FileName: "case.ts", Code: `const items = array.filter(value => true); items[0]!();`},

		// `[0]`
		{FileName: "case.js", Code: `array.find(foo)`},
		{FileName: "case.ts", Code: `function f(foo: Set<number>) { return foo.filter(fn)[0]; }`},
		{FileName: "case.js", Code: `array.filter(foo)`},
		{FileName: "case.js", Code: `array.filter(foo)[+0]`},
		{FileName: "case.js", Code: `array.filter(foo)[-0]`},
		{FileName: "case.js", Code: `array.filter(foo)[1-1]`},
		{FileName: "case.js", Code: `array.filter(foo)["0"]`},
		{FileName: "case.js", Code: `array.filter(foo).first`},
		{FileName: "case.js", Code: `array.filter[0]`},
		{FileName: "case.js", Code: `filter(foo)[0]`},
		{FileName: "case.js", Code: `array["filter"](foo)[0]`},
		{FileName: "case.js", Code: `array[filter](foo)[0]`},
		{FileName: "case.js", Code: `array.notFilter(foo)[0]`},
		{FileName: "case.js", Code: `array.filter()[0]`},
		{FileName: "case.js", Code: `array.filter(foo, thisArgument, extraArgument)[0]`},
		{FileName: "case.js", Code: `array.filter(...foo)[0]`},
		{FileName: "case.js", Code: `array.filter(foo)[0] += 1`},
		{FileName: "case.js", Code: `++ array.filter(foo)[0]`},
		{FileName: "case.js", Code: `array.filter(foo)[0]--`},
		{FileName: "case.js", Code: `delete array.filter(foo)[0]`},
		{FileName: "case.js", Code: `[array.filter(foo)[0] = 1] = []`},
		{FileName: "case.js", Code: `const foo = array.filter(Boolean); foo[0] = 1;`},
		{FileName: "case.js", Code: `const foo = array.filter(Boolean); foo[0]++;`},
		{FileName: "case.js", Code: `const foo = array.filter(Boolean); delete foo[0];`},
		{FileName: "case.js", Code: `const foo = array.filter(Boolean); for (foo[0] of x) {}`},
		{FileName: "case.js", Code: `const foo = array.filter(Boolean); ({x: foo[0]} = o);`},
		{FileName: "case.js", Code: `let foo = array.filter(Boolean); foo[0] += 1;`},

		// `.shift()`
		{FileName: "case.js", Code: `array.filter(foo).shift`},
		{FileName: "case.js", Code: `shift(array.filter(foo))`},
		{FileName: "case.js", Code: `array.filter(foo)["shift"]()`},
		{FileName: "case.js", Code: `array.filter(foo)[shift]()`},
		{FileName: "case.js", Code: `array.filter(foo).notShift()`},
		{FileName: "case.js", Code: `array.filter(foo).shift(extraArgument)`},
		{FileName: "case.js", Code: `array.filter(foo).shift(...[])`},
		{FileName: "case.js", Code: `array.filter.shift()`},
		{FileName: "case.js", Code: `filter(foo).shift()`},
		{FileName: "case.js", Code: `array["filter"](foo).shift()`},
		{FileName: "case.js", Code: `array[filter](foo).shift()`},
		{FileName: "case.js", Code: `array.notFilter(foo).shift()`},
		{FileName: "case.js", Code: `array.filter().shift()`},
		{FileName: "case.js", Code: `array.filter(foo, thisArgument, extraArgument).shift()`},
		{FileName: "case.js", Code: `array.filter(...foo).shift()`},

		// `const [foo] =`
		{FileName: "case.js", Code: `function a([foo] = array.filter(bar1)) {}`},
		{FileName: "case.js", Code: `const foo = array.filter(bar)`},
		{FileName: "case.js", Code: `const items = array.filter(bar)`},
		{FileName: "case.js", Code: `const {0: foo} = array.filter(bar)`},
		{FileName: "case.js", Code: `const [] = array.filter(bar)`},
		{FileName: "case.js", Code: `const [foo, another] = array.filter(bar)`},
		{FileName: "case.js", Code: `const [, foo] = array.filter(bar)`},
		{FileName: "case.js", Code: `const [,] = array.filter(bar)`},
		{FileName: "case.js", Code: `const [...foo] = array.filter(bar)`},
		{FileName: "case.js", Code: `const [foo] = array.filter`},
		{FileName: "case.js", Code: `const [foo] = filter(bar)`},
		{FileName: "case.js", Code: `const [foo] = array["filter"](bar)`},
		{FileName: "case.js", Code: `const [foo] = array[filter](bar)`},
		{FileName: "case.js", Code: `const [foo] = array.notFilter(bar)`},
		{FileName: "case.js", Code: `const [foo] = array.filter()`},
		{FileName: "case.js", Code: `const [foo] = array.filter(bar, thisArgument, extraArgument)`},
		{FileName: "case.js", Code: `const [foo] = array.filter(...bar)`},

		// `[foo] =`
		{FileName: "case.js", Code: `function a([foo] = array.filter(bar)) {}`},
		{FileName: "case.js", Code: `const matches = ([first] = array.filter(value => value > 0));`},
		{FileName: "case.js", Code: `function getMatches() { return ([first] = array.filter(predicate)); }`},
		{FileName: "case.js", Code: `for (; ([first] = array.filter(predicate)); ) {}`},
		{FileName: "case.js", Code: `const getMatches = () => ([first] = array.filter(value => value > 0));`},
		{FileName: "case.js", Code: `const matches = (prepare(), [first] = array.filter(value => value > 0));`},
		{FileName: "case.ts", Code: `const matches = ([first] = array.filter(value => value > 0)) as number[];`},
		{FileName: "case.js", Code: `foo = array.filter(bar)`},
		{FileName: "case.js", Code: `items = array.filter(bar)`},
		{FileName: "case.js", Code: `({foo} = array.filter(bar))`},
		{FileName: "case.js", Code: `[] = array.filter(bar)`},
		{FileName: "case.js", Code: `[foo, another] = array.filter(bar)`},
		{FileName: "case.js", Code: `[, foo] = array.filter(bar)`},
		{FileName: "case.js", Code: `[,] = array.filter(bar)`},
		{FileName: "case.js", Code: `[...foo] = array.filter(bar)`},
		{FileName: "case.js", Code: `[foo] = array.filter`},
		{FileName: "case.js", Code: `[foo] = filter(bar)`},
		{FileName: "case.js", Code: `[foo] = array["filter"](bar)`},
		{FileName: "case.js", Code: `[foo] = array[filter](bar)`},
		{FileName: "case.js", Code: `[foo] = array.notFilter(bar)`},
		{FileName: "case.js", Code: `[foo] = array.filter()`},
		{FileName: "case.js", Code: `[foo] = array.filter(bar, thisArgument, extraArgument)`},
		{FileName: "case.js", Code: `[foo] = array.filter(...bar)`},

		// `const foo = array.filter(); foo[0]; [bar] = foo`
		{FileName: "case.js", Code: `const foo = array.find(bar), first = foo[0];`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = notFoo[0];`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = foo[+0];`},
		{FileName: "case.js", Code: `const foo2 = array.filter(bar); first = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = a[foo][0];`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = foo[-0];`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = foo[1-1];`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = foo["0"];`},
		{FileName: "case.js", Code: `const foo = array.filter(bar), first = foo.first;`},
		{FileName: "case.js", Code: `foo = array.filter(bar); const first = foo[+0];`},
		{FileName: "case.js", Code: `const {foo} = array.filter(bar), first = foo[0];`},
		{FileName: "case.js", Code: "const foo = array.filter(bar);\ndoSomething(foo);\nconst first = foo[0];"},
		{FileName: "case.js", Code: "var foo = array.filter(bar);\nvar foo = array.filter(bar);\nconst first = foo[0];"},
		{FileName: "case.js", Code: "export const foo = array.filter(bar);\nconst first = foo[0];"},
		{FileName: "case.js", Code: `const foo = array.find(bar); const [first] = foo;`},
		{FileName: "case.js", Code: `const foo = array.find(bar); [first] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const [first] = notFoo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); [first] = notFoo;`},
		{FileName: "case.js", Code: `const matches = array.filter(value => value > 0); consume(([first] = matches));`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const first = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); first = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const {0: first} = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); ({0: first} = foo);`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const [] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const [first, another] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); [first, another] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const [,first] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); [,first] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const [,] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); [,] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); const [...first] = foo;`},
		{FileName: "case.js", Code: `const foo = array.filter(bar); [...first] = foo;`},
		{FileName: "case.js", Code: "const foo = array.filter(bar);\nfunction a([bar] = foo) {}"},
		{FileName: "case.js", Code: `const foo = array.filter; const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = filter(bar); const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = array["filter"](bar); const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = array[filter](bar); const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = array.notFilter(bar); const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = array.filter(); const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = array.filter(bar, thisArgument, extraArgument); const first = foo[0]`},
		{FileName: "case.js", Code: `const foo = array.filter(...bar); const first = foo[0]`},
		{FileName: "case.js", Code: `const item = array.find(bar), first = item;`},
		{FileName: "case.js", Code: `let items = array.filter(bar); console.log(items[0]); items = [1,2,3]; console.log(items[0]);`},

		// `checkFromLast: false`
		{FileName: "case.js", Code: `array.filter(foo).pop()`, Options: []any{map[string]any{"checkFromLast": false}}},
		{FileName: "case.js", Code: `array.filter(foo).at(-1)`, Options: []any{map[string]any{"checkFromLast": false}}},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)[0]`, Options: []any{map[string]any{"checkFromLast": false}}},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).pop()`, Options: []any{map[string]any{"checkFromLast": false}}},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).shift()`, Options: []any{map[string]any{"checkFromLast": false}}},

		// `.pop()`
		{FileName: "case.js", Code: `array.filter(foo).pop`},
		{FileName: "case.js", Code: `pop(array.filter(foo))`},
		{FileName: "case.js", Code: `array.filter(foo)["pop"]()`},
		{FileName: "case.js", Code: `array.filter(foo)[pop]()`},
		{FileName: "case.js", Code: `array.filter(foo).notPop()`},
		{FileName: "case.js", Code: `array.filter(foo).pop(extraArgument)`},
		{FileName: "case.js", Code: `array.filter(foo).pop(...[])`},
		{FileName: "case.js", Code: `array.filter.pop()`},
		{FileName: "case.js", Code: `filter(foo).pop()`},
		{FileName: "case.js", Code: `array["filter"](foo).pop()`},
		{FileName: "case.js", Code: `array[filter](foo).pop()`},
		{FileName: "case.js", Code: `array.notFilter(foo).pop()`},
		{FileName: "case.js", Code: `array.filter().pop()`},
		{FileName: "case.js", Code: `array.filter(foo, thisArgument, extraArgument).pop()`},
		{FileName: "case.js", Code: `array.filter(...foo).pop()`},

		// `.at(-1)`
		{FileName: "case.js", Code: `array.filter(foo).at`},
		{FileName: "case.js", Code: `at(array.filter(foo), -1)`},
		{FileName: "case.js", Code: `array.filter(foo)["at"](-1)`},
		{FileName: "case.js", Code: `array.filter(foo)[at](-1)`},
		{FileName: "case.js", Code: `array.filter(foo).notAt(-1)`},
		{FileName: "case.js", Code: `array.filter(foo).at()`},
		{FileName: "case.js", Code: `array.filter(foo).at(-1, extraArgument)`},
		{FileName: "case.js", Code: `array.filter(foo).at(...[-1])`},
		{FileName: "case.js", Code: `array.filter(foo).at(1)`},
		{FileName: "case.js", Code: `array.filter(foo).at(+1)`},
		{FileName: "case.js", Code: `const ONE = 1; array.filter(foo).at(-ONE)`},
		{FileName: "case.js", Code: `const MINUS_ONE = -1; array.filter(foo).at(MINUS_ONE)`},
		{FileName: "case.js", Code: `const a = {b: 1}; array.filter(foo).at(-a.b)`},
		{FileName: "case.js", Code: `const a = {b: -1}; array.filter(foo).at(a.b)`},
		{FileName: "case.js", Code: `array.filter(foo).at(-2)`},
		{FileName: "case.js", Code: `array.filter(foo).at(-(-1))`},
		{FileName: "case.js", Code: `array.filter(foo).at(-1.)`},
		{FileName: "case.js", Code: `array.filter(foo).at(-0b1)`},
		{FileName: "case.js", Code: `array.filter(foo).at(-"1")`},
		{FileName: "case.js", Code: `array.filter(foo).at(-null)`},
		{FileName: "case.js", Code: `array.filter(foo).at(-false)`},
		{FileName: "case.js", Code: `array.filter(foo).at(-true)`},
		{FileName: "case.js", Code: `array.filter.at(-1)`},
		{FileName: "case.js", Code: `filter(foo).at(-1)`},
		{FileName: "case.js", Code: `array["filter"](foo).at(-1)`},
		{FileName: "case.js", Code: `array[filter](foo).at(-1)`},
		{FileName: "case.js", Code: `array.notFilter(foo).at(-1)`},
		{FileName: "case.js", Code: `array.filter().at(-1)`},
		{FileName: "case.js", Code: `array.filter(foo, thisArgument, extraArgument).at(-1)`},
		{FileName: "case.js", Code: `array.filter(...foo).at(-1)`},

		// `.slice(-1)[0]`, `.slice(-1).pop()`, `.slice(-1).shift()`
		{FileName: "case.js", Code: `array.filter(foo).slice[0]`},
		{FileName: "case.js", Code: `array.filter(foo)["slice"](-1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo)[slice](-1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).notSlice(-1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice()[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1, 1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(...[-1])[0]`},
		{FileName: "case.js", Code: `array.filter(foo)?.slice(-1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(+1)[0]`},
		{FileName: "case.js", Code: `const ONE = 1; array.filter(foo).slice(-ONE)[0]`},
		{FileName: "case.js", Code: `const MINUS_ONE = -1; array.filter(foo).slice(MINUS_ONE)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-2)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(0)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-(-1))[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1.)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-0b1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-"1")[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)[1]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)["0"]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).at(0)`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).at(-1)`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)?.[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).find(foo)`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).pop(extraArgument)`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1).shift(extraArgument)`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)?.pop()`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)?.shift()`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)[0] = bar`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)[0] += bar`},
		{FileName: "case.js", Code: `++ array.filter(foo).slice(-1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo).slice(-1)[0]--`},
		{FileName: "case.js", Code: `delete array.filter(foo).slice(-1)[0]`},
		{FileName: "case.js", Code: `array.notFilter(foo).slice(-1)[0]`},
		{FileName: "case.js", Code: `array.notFilter(foo).slice(-1).pop()`},
		{FileName: "case.js", Code: `array.filter?.(foo).slice(-1)[0]`},
		{FileName: "case.js", Code: `array.filter().slice(-1)[0]`},
		{FileName: "case.js", Code: `array.filter(foo, thisArgument, extraArgument).slice(-1)[0]`},
		{FileName: "case.js", Code: `array.filter(...foo).slice(-1)[0]`},
		{FileName: "case.ts", Code: `function f(foo: Set<number>) { return foo.filter(fn).slice(-1)[0]; }`},

		// `.at(0)`
		{FileName: "case.js", Code: `array2.filter(foo).at`},
		{FileName: "case.js", Code: `at(array.filter(foo), 0)`},
		{FileName: "case.js", Code: `array.filter(foo)["at"](0)`},
		{FileName: "case.js", Code: `array.filter(foo)?.at(0)`},
		{FileName: "case.js", Code: `array.filter(foo)[at](0)`},
		{FileName: "case.js", Code: `array.filter(foo).notAt(0)`},
		{FileName: "case.js", Code: `array2.filter(foo).at()`},
		{FileName: "case.js", Code: `array.filter(foo).at(0, extraArgument)`},
		{FileName: "case.js", Code: `array.filter(foo).at(...[0])`},
		{FileName: "case.js", Code: `array.filter(foo).at(100)`},
		{FileName: "case.js", Code: `array.filter(foo).at(+0)`},
		{FileName: "case.js", Code: `const ZERO = 0; array.filter(foo).at(ZERO)`},
		{FileName: "case.js", Code: `const a = {b: 0}; array.filter(foo).at(a.b)`},
		{FileName: "case.js", Code: `array.filter(foo).at(0b0)`},
		{FileName: "case.js", Code: `array.filter(foo).at("0")`},
		{FileName: "case.js", Code: `array.filter.at(0)`},
		{FileName: "case.js", Code: `filter(foo).at(0)`},
		{FileName: "case.js", Code: `array["filter"](foo).at(0)`},
		{FileName: "case.js", Code: `array[filter](foo).at(0)`},
		{FileName: "case.js", Code: `array.notFilter(foo).at(0)`},
		{FileName: "case.js", Code: `array.filter().at(0)`},
		{FileName: "case.js", Code: `array.filter(foo, thisArgument, extraArgument).at(0)`},
		{FileName: "case.js", Code: `array.filter(...foo).at(0)`},

		// Type annotation on identifier variable declarator
		{FileName: "case.ts", Code: `const items: string[] = list.filter(fn); console.log(items[0]);`},
		{FileName: "case.ts", Code: `let items: string[] = list.filter(fn); console.log(items[0]);`},
		{FileName: "case.ts", Code: `const items: ReadonlyArray<string> = list.filter(fn); console.log(items[0]);`},
		{FileName: "case.ts", Code: `const items: string[] = list.filter(fn); const [first] = items;`},
	}

	mixedCode1 := "const quz = array.filter(fn);\nconst [foo] = array.filter(quz[0]);\n[{bar: baz}] = foo[\n\tarray.filter(fn)[0]\n].filter(\n\tarray.filter(fn).shift()\n);"
	mixedCode2 := "const quz = array.find(fn);\nconst [foo] = array.filter(quz);\n({bar: baz} = foo[\n\tarray.filter(fn)[0]\n].find(\n\tarray.filter(fn).shift()\n));"

	invalid := []rule_tester.InvalidTestCase{
		// Keyword spacing around destructuring declaration
		autofixCase("case.js", `const[first] = array.filter(value => value > 0);`, errDestructuringDeclaration, `const first = array.find(value => value > 0);`),
		suggestCase("case.js", `for (let[first] = array.filter(predicate); first; ) {}`, errDestructuringDeclaration, "find", `for (let first = array.find(predicate); first; ) {}`),
		autofixCase("case.js", `const matches = array.filter(value => value > 0); var[first] = matches;`, errVariable, `const match = array.find(value => value > 0); var first = match;`),
		autofixCase("case.js", `const initial = 0,[first] = array.filter(value => value > initial);`, errDestructuringDeclaration, `const initial = 0,first = array.find(value => value > initial);`),
		autofixCase("case.js", `const[{name}] = array.filter(value => value);`, errDestructuringDeclaration, `const{name} = array.find(value => value);`),

		// JSDoc typed receivers (JS & TS)
		autofixCase("case.js", `/** @param {Uint8Array} values */ function run(values) { return values.filter(value => value > 0).at(0); }`, errAtZero, `/** @param {Uint8Array} values */ function run(values) { return values.find(value => value > 0); }`),
		autofixCase("case.js", `/** @returns {Array<number>} */ function read() { return source; } read().filter(value => value > 0).pop();`, errPop, `/** @returns {Array<number>} */ function read() { return source; } read().findLast(value => value > 0);`),
		autofixCase("case.js", `/** @param {?Array<number>} values */ function run(values) { return values?.filter(value => value > 0).shift(); }`, errShift, `/** @param {?Array<number>} values */ function run(values) { return values?.find(value => value > 0); }`),
		autofixCase("case.js", `/** @param {Array<number> | Set<number>} values */ function run(values) { return values.filter(value => value > 0)[0]; }`, errZeroIndex, `/** @param {Array<number> | Set<number>} values */ function run(values) { return values.find(value => value > 0); }`),
		suggestCase("case.js", `/** @param {() => Array<number>} read */ function run(read) { return read().filter(predicate).slice(-1)[0]; }`, errSliceMinusOne, "findLast", `/** @param {() => Array<number>} read */ function run(read) { return read().findLast(predicate); }`),
		reportOnlyCase("case.js", `/** @param {Array<number>} values */ function run(values) { return values.filter(value => value > 0) /* keep */ [0]; }`, errZeroIndex),
		autofixCase("case.ts", `/** @param {Uint8Array} values */ function run(values) { return values.filter(value => value > 0).at(0); }`, errAtZero, `/** @param {Uint8Array} values */ function run(values) { return values.find(value => value > 0); }`),
		autofixCase("case.ts", `/** @returns {Array<number>} */ function read() { return source; } read().filter(value => value > 0).pop();`, errPop, `/** @returns {Array<number>} */ function read() { return source; } read().findLast(value => value > 0);`),
		autofixCase("case.ts", `/** @param {?Array<number>} values */ function run(values) { return values?.filter(value => value > 0).shift(); }`, errShift, `/** @param {?Array<number>} values */ function run(values) { return values?.find(value => value > 0); }`),
		autofixCase("case.ts", `/** @param {Array<number> | Set<number>} values */ function run(values) { return values.filter(value => value > 0)[0]; }`, errZeroIndex, `/** @param {Array<number> | Set<number>} values */ function run(values) { return values.find(value => value > 0); }`),
		suggestCase("case.ts", `/** @param {() => Array<number>} read */ function run(read) { return read().filter(predicate).slice(-1)[0]; }`, errSliceMinusOne, "findLast", `/** @param {() => Array<number>} read */ function run(read) { return read().findLast(predicate); }`),
		reportOnlyCase("case.ts", `/** @param {Array<number>} values */ function run(values) { return values.filter(value => value > 0) /* keep */ [0]; }`, errZeroIndex),
		autofixCase("case.ts", `/** @param {Map<string, number>} values */ function run(values: Uint8Array) { return values.filter(value => value > 0)[0]; }`, errZeroIndex, `/** @param {Map<string, number>} values */ function run(values: Uint8Array) { return values.find(value => value > 0); }`),

		// Indexed calls retain their original receiver (report only, no fix/suggestion)
		reportOnlyCase("case.js", `array.filter(value => true)[0]()`, errZeroIndex),
		reportOnlyCase("case.js", `array.filter(predicate)[0]()`, errZeroIndex),
		reportOnlyCase("case.js", `array.filter(value => true)[0]?.()`, errZeroIndex),
		reportOnlyCase("case.js", "array.filter(value => true)[0]`template`", errZeroIndex),
		reportOnlyCase("case.js", `array?.filter(value => true)[0]()`, errZeroIndex),
		reportOnlyCase("case.js", `(array?.filter(value => true)[0])()`, errZeroIndex),
		reportOnlyCase("case.js", `array.filter(value => true).slice(-1)[0]()`, errSliceMinusOne),
		reportOnlyCase("case.js", "array.filter(value => true).slice(-1)[0]`template`", errSliceMinusOne),
		reportOnlyCase("case.ts", `array.filter(value => true)[0]!()`, errZeroIndex),
		reportOnlyCase("case.ts", `(array.filter(value => true)[0] as Function)()`, errZeroIndex),
		reportOnlyCase("case.ts", "(array.filter(value => true)[0] satisfies Function)`template`", errZeroIndex),
		reportOnlyCase("case.ts", `array.filter(value => true).slice(-1)[0]!()`, errSliceMinusOne),

		// Side-effect-free inline callbacks vs callbacks with side effects
		autofixCase("case.js", `[{id: 2}, {id: 0}, {id: 3}].filter(value => value.id > 1)[0];`, errZeroIndex, `[{id: 2}, {id: 0}, {id: 3}].find(value => value.id > 1);`),
		autofixCase("case.js", `[{id: 2}, {id: 0}, {id: 3}].filter(function (value) { return value.id > 1; }).shift();`, errShift, `[{id: 2}, {id: 0}, {id: 3}].find(function (value) { return value.id > 1; });`),
		autofixCase("case.js", `[{id: 2}, {id: 0}, {id: 3}].filter(({id}) => id > 1).at(0);`, errAtZero, `[{id: 2}, {id: 0}, {id: 3}].find(({id}) => id > 1);`),
		autofixCase("case.js", `const [item] = [{id: 2}, {id: 0}, {id: 3}].filter((value, index) => index > 0 && value.id > 1); item;`, errDestructuringDeclaration, `const item = [{id: 2}, {id: 0}, {id: 3}].find((value, index) => index > 0 && value.id > 1); item;`),
		autofixCase("case.js", `let item; [item] = [{id: 2}].filter(value => value.id > 1); item;`, errDestructuringAssignment, `let item; item = [{id: 2}].find(value => value.id > 1); item;`),
		autofixCase("case.js", `const items = [{id: 2}].filter(value => value.id > 1); items[0];`, errVariable, `const item = [{id: 2}].find(value => value.id > 1); item;`),
		autofixCase("case.js", `[{id: 2}].filter(value => value.id > 1).pop();`, errPop, `[{id: 2}].findLast(value => value.id > 1);`),
		autofixCase("case.js", `[{id: 2}].filter(value => value.id > 1).at(-1);`, errAtMinusOne, `[{id: 2}].findLast(value => value.id > 1);`),
		autofixCase("case.js", `[{id: 2}].filter(value => value.id > 1).slice(-1)[0];`, errSliceMinusOne, `[{id: 2}].findLast(value => value.id > 1);`),
		autofixCase("case.js", `[{id: 2}].filter(value => value.id > 1).slice(-1).pop();`, errSliceMinusOne, `[{id: 2}].findLast(value => value.id > 1);`),

		suggestCase("case.js", `const calls = []; const item = [1, 2].filter(value => calls.push(value))[0];`, errZeroIndex, "find", `const calls = []; const item = [1, 2].find(value => calls.push(value));`),
		suggestCase("case.js", `let count = 0; const item = [1, 2].filter(value => (count++, value > 0)).at(-1);`, errAtMinusOne, "findLast", `let count = 0; const item = [1, 2].findLast(value => (count++, value > 0));`),
		suggestCase("case.js", `const item = values.filter(value => log(value))[0];`, errZeroIndex, "find", `const item = values.find(value => log(value));`),
		suggestCase("case.js", `const item = values.filter(function (value) { seen.add(value); return value > 0; }).pop();`, errPop, "findLast", `const item = values.findLast(function (value) { seen.add(value); return value > 0; });`),
		suggestCase("case.js", `const [item] = values.filter((value = getDefault()) => value > 0);`, errDestructuringDeclaration, "find", `const item = values.find((value = getDefault()) => value > 0);`),
		suggestCase("case.js", `const item = values.filter(async value => await check(value)).at(0);`, errAtZero, "find", `const item = values.find(async value => await check(value));`),
		autofixCase("case.js", `const item = values.filter(value => value.id === id, context)[0];`, errZeroIndex, `const item = values.find(value => value.id === id, context);`),
		autofixCase("case.js", `const item = values.filter(function (value) { return value.id === id; }).slice(-1).pop();`, errSliceMinusOne, `const item = values.findLast(function (value) { return value.id === id; });`),

		// JSX and TS expressions
		suggestCase("case.jsx", `const view = <div>{values.filter(predicate)[0]}</div>;`, errZeroIndex, "find", `const view = <div>{values.find(predicate)}</div>;`),
		suggestCase("case.ts", `const selected = ((values as number[]).filter(predicate)).at(-1);`, errAtMinusOne, "findLast", `const selected = ((values as number[]).findLast(predicate));`),
		suggestCase("case.ts", `values!.filter(predicate).at(0);`, errAtZero, "find", `values!.find(predicate);`),

		// `[0]`
		suggestCase("case.ts", `function f(array: Int8Array) { return array.filter(foo)[0]; }`, errZeroIndex, "find", `function f(array: Int8Array) { return array.find(foo); }`),
		suggestCase("case.js", `array.filter(foo)[0]`, errZeroIndex, "find", `array.find(foo)`),
		suggestCase("case.js", `array?.filter(foo)[0]`, errZeroIndex, "find", `array?.find(foo)`),
		suggestCase("case.js", `array.filter(foo, thisArgument)[0]`, errZeroIndex, "find", `array.find(foo, thisArgument)`),
		suggestCase("case.js", `array?.filter(foo, thisArgument)[0]`, errZeroIndex, "find", `array?.find(foo, thisArgument)`),

		// `.shift()`
		suggestCase("case.js", `array.filter(foo).shift()`, errShift, "find", `array.find(foo)`),
		suggestCase("case.js", `array?.filter(foo).shift()`, errShift, "find", `array?.find(foo)`),
		suggestCase("case.js", `array.filter(foo, thisArgument).shift()`, errShift, "find", `array.find(foo, thisArgument)`),
		suggestCase("case.js", `array?.filter(foo, thisArgument).shift()`, errShift, "find", `array?.find(foo, thisArgument)`),
		reportOnlyCase("case.js", "const item = array\n\t// comment 1\n\t.filter(\n\t\t// comment 2\n\t\tx => x === '🦄'\n\t)\n\t// comment 3\n\t.shift()\n\t// comment 4\n\t;", errShift),

		// `const [foo] =`
		suggestCase("case.js", `const [foo] = array.filter(bar)`, errDestructuringDeclaration, "find", `const foo = array.find(bar)`),
		suggestCase("case.js", `const [items] = array.filter(bar)`, errDestructuringDeclaration, "find", `const items = array.find(bar)`),
		suggestCase("case.js", `export const [foo] = array.filter(bar)`, errDestructuringDeclaration, "find", `export const foo = array.find(bar)`),
		suggestCase("case.js", `const [foo] = array.filter(bar, thisArgument)`, errDestructuringDeclaration, "find", `const foo = array.find(bar, thisArgument)`),
		suggestCase("case.js", `const [{foo}] = array.filter(fn);`, errDestructuringDeclaration, "find", `const {foo} = array.find(fn);`),
		suggestCase("case.js", `const [{foo = bar}] = array.filter(fn);`, errDestructuringDeclaration, "find", `const {foo = bar} = array.find(fn);`),
		suggestCase("case.js", `const [[foo]] = array.filter(fn);`, errDestructuringDeclaration, "find", `const [foo] = array.find(fn);`),
		suggestCase("case.js", `const [[foo = bar]] = array.filter(fn);`, errDestructuringDeclaration, "find", `const [foo = bar] = array.find(fn);`),
		suggestCase("case.js", `const [foo, ] = array.filter(bar)`, errDestructuringDeclaration, "find", `const foo = array.find(bar)`),
		suggestCase("case.js", `var [foo, ] = array.filter(bar)`, errDestructuringDeclaration, "find", `var foo = array.find(bar)`),
		suggestCase("case.js", `let [foo, ] = array.filter(bar)`, errDestructuringDeclaration, "find", `let foo = array.find(bar)`),
		suggestCase("case.js", `let a = 1, [foo, ] = array.filter(bar)`, errDestructuringDeclaration, "find", `let a = 1, foo = array.find(bar)`),
		suggestCase("case.js", `let a = 1, [{foo}] = array.filter(bar)`, errDestructuringDeclaration, "find", `let a = 1, {foo} = array.find(bar)`),
		suggestCase("case.js", `for (let [i] = array.filter(bar); i< 10; i++) {}`, errDestructuringDeclaration, "find", `for (let i = array.find(bar); i< 10; i++) {}`),
		reportOnlyCase("case.js", "const [\n\t// comment 1\n\titem\n\t]\n\t// comment 2\n\t= array\n\t// comment 3\n\t.filter(\n\t\t// comment 4\n\t\tx => x === '🦄'\n\t)\n\t// comment 5\n\t;", errDestructuringDeclaration),
		reportOnlyCase("case.js", `const [foo = baz] = array.filter(bar)`, errDestructuringDeclaration),
		reportOnlyCase("case.js", `const [foo = (bar)] = array.filter(bar)`, errDestructuringDeclaration),
		reportOnlyCase("case.js", `const [foo = a ? b : c] = array.filter(bar)`, errDestructuringDeclaration),
		reportOnlyCase("case.js", `const [foo = a ?? b] = array.filter(bar)`, errDestructuringDeclaration),
		reportOnlyCase("case.js", `const [foo = a || b] = array.filter(bar)`, errDestructuringDeclaration),
		reportOnlyCase("case.js", `const [foo = a && b] = array.filter(bar)`, errDestructuringDeclaration),

		// `[foo] =`
		suggestCase("case.js", `[foo] = array.filter(bar)`, errDestructuringAssignment, "find", `foo = array.find(bar)`),
		suggestCase("case.js", `[foo] = array.filter(bar, thisArgument)`, errDestructuringAssignment, "find", `foo = array.find(bar, thisArgument)`),
		suggestCase("case.js", `[foo.bar().baz] = array.filter(fn)`, errDestructuringAssignment, "find", `foo.bar().baz = array.find(fn)`),
		suggestCase("case.js", `[{foo}] = array.filter(fn);`, errDestructuringAssignment, "find", `({foo} = array.find(fn));`),
		suggestCase("case.js", `[[foo]] = array.filter(fn);`, errDestructuringAssignment, "find", `[foo] = array.find(fn);`),
		suggestCase("case.js", `[{foo = baz}] = array.filter(fn);`, errDestructuringAssignment, "find", `({foo = baz} = array.find(fn));`),
		suggestCase("case.js", `[foo, ] = array.filter(bar)`, errDestructuringAssignment, "find", `foo = array.find(bar)`),
		suggestCase("case.js", `for ([i] = array.filter(bar); i< 10; i++) {}`, errDestructuringAssignment, "find", `for (i = array.find(bar); i< 10; i++) {}`),
		suggestCase("case.js", `for (; condition; [first] = array.filter(predicate)) {}`, errDestructuringAssignment, "find", `for (; condition; first = array.find(predicate)) {}`),
		autofixCase("case.js", `const available = ([first] = array.filter(value => value > 0), true);`, errDestructuringAssignment, `const available = (first = array.find(value => value > 0), true);`),
		suggestCase("case.js", "let foo\nconst bar = []\n;[foo] = array.filter(bar)", errDestructuringAssignment, "find", "let foo\nconst bar = []\n;foo = array.find(bar)"),
		reportOnlyCase("case.js", `[foo = baz] = array.filter(bar)`, errDestructuringAssignment),
		reportOnlyCase("case.js", `[{foo} = baz] = array.filter(bar)`, errDestructuringAssignment),
		reportOnlyCase("case.js", `;([{foo} = baz] = array.filter(bar))`, errDestructuringAssignment),
		reportOnlyCase("case.js", `[foo = (bar)] = array.filter(bar)`, errDestructuringAssignment),
		reportOnlyCase("case.js", `[foo = a ? b : c] = array.filter(bar)`, errDestructuringAssignment),
		reportOnlyCase("case.js", `[foo = a || b] = array.filter(bar)`, errDestructuringAssignment),

		// `const foo = array.filter(); foo[0]; [bar] = foo`
		suggestCase("case.js", `const foo = array.filter(bar); const first = foo[0];`, errVariable, "find", `const foo = array.find(bar); const first = foo;`),
		suggestCase("case.js", `const foo = array.filter(bar), first = foo[0];`, errVariable, "find", `const foo = array.find(bar), first = foo;`),
		suggestCase("case.js", `var foo = array.filter(bar), first = foo[0];`, errVariable, "find", `var foo = array.find(bar), first = foo;`),
		suggestCase("case.js", `let foo = array.filter(bar), first = foo[0];`, errVariable, "find", `let foo = array.find(bar), first = foo;`),
		suggestCase("case.js", `const foo = array.filter(bar); const [first] = foo;`, errVariable, "find", `const foo = array.find(bar); const first = foo;`),
		suggestCase("case.js", `const foo = array.filter(bar); [first] = foo;`, errVariable, "find", `const foo = array.find(bar); first = foo;`),
		suggestCase("case.js", `const foo = array.filter(bar); const [{propOfFirst = unicorn}] = foo;`, errVariable, "find", `const foo = array.find(bar); const {propOfFirst = unicorn} = foo;`),
		suggestCase("case.js", `const foo = array.filter(bar); [{propOfFirst = unicorn}] = foo;`, errVariable, "find", `const foo = array.find(bar); ({propOfFirst = unicorn} = foo);`),
		// Singularization
		suggestCase("case.js",
			"const items = array.filter(bar);\nconst first = items[0];\nconsole.log(items[0]);\nfunction foo() { return items[0]; }",
			errVariable, "find",
			"const item = array.find(bar);\nconst first = item;\nconsole.log(item);\nfunction foo() { return item; }",
		),
		suggestCase("case.js", `const item = {}; const items = array.filter(bar); console.log(items[0]);`, errVariable, "find", `const item = {}; const item_ = array.find(bar); console.log(item_);`),
		suggestCase("case.js", `let items = array.filter(bar); console.log(items[0]);`, errVariable, "find", `let item = array.find(bar); console.log(item);`),
		suggestCase("case.js",
			"const item = 1;\nfunction f() {\n\tconst items = array.filter(bar);\n\tconsole.log(items[0]);\n}",
			errVariable, "find",
			"const item = 1;\nfunction f() {\n\tconst item_ = array.find(bar);\n\tconsole.log(item_);\n}",
		),
		suggestCase("case.js",
			"const items = array.filter(bar);\nfunction f() {\n\tconst item = 1;\n\tconst item_ = 2;\n\tconsole.log(items[0]);\n}",
			errVariable, "find",
			"const item__ = array.find(bar);\nfunction f() {\n\tconst item = 1;\n\tconst item_ = 2;\n\tconsole.log(item__);\n}",
		),
		suggestCase("case.js",
			"const items = array.filter(bar);\nfunction f() {\n\tconsole.log(items[0], item);\n}",
			errVariable, "find",
			"const item_ = array.find(bar);\nfunction f() {\n\tconsole.log(item_, item);\n}",
		),
		suggestCase("case.js",
			"const items = array.filter(bar);\nconsole.log(items[0]);\nfunction f(item) {\n\treturn item;\n}",
			errVariable, "find",
			"const item_ = array.find(bar);\nconsole.log(item_);\nfunction f(item) {\n\treturn item;\n}",
		),
		suggestCase("case.js",
			"function f() {\n\tconst items = array.filter(bar);\n\tconsole.log(items[0]);\n}\nfunction f2(item) {\n\treturn item;\n}",
			errVariable, "find",
			"function f() {\n\tconst item = array.find(bar);\n\tconsole.log(item);\n}\nfunction f2(item) {\n\treturn item;\n}",
		),
		suggestCase("case.js", "const packages = array.filter(bar);\nconsole.log(packages[0]);", errVariable, "find", "const package_ = array.find(bar);\nconsole.log(package_);"),
		suggestCase("case.js", "const symbols = array.filter(bar);\nconsole.log(symbols[0]);", errVariable, "find", "const symbol_ = array.find(bar);\nconsole.log(symbol_);"),
		reportOnlyCase("case.js", `const foo = array.filter(bar); const [first = bar] = foo;`, errVariable),
		reportOnlyCase("case.js", `const foo = array.filter(bar); [first = bar] = foo;`, errVariable),
		suggestCase("case.js",
			"let baz;\nconst foo = array.filter(bar);\nconst [bar] = foo;\n[{bar}] = foo;\nfunction getValueOfFirst() {\n\treturn foo[0].value;\n}\nfunction getPropertyOfFirst(property) {\n\treturn foo[0][property];\n}",
			errVariable, "find",
			"let baz;\nconst foo = array.find(bar);\nconst bar = foo;\n({bar} = foo);\nfunction getValueOfFirst() {\n\treturn foo.value;\n}\nfunction getPropertyOfFirst(property) {\n\treturn foo[property];\n}",
		),

		// Mixed
		{
			FileName: "case.js",
			Code:     mixedCode1,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(mixedCode1, errVariable, 0, makeSuggestion("const quz = array.find(fn);\nconst [foo] = array.filter(quz);\n[{bar: baz}] = foo[\n\tarray.filter(fn)[0]\n].filter(\n\tarray.filter(fn).shift()\n);")),
				makeError(mixedCode1, errDestructuringDeclaration, 1, makeSuggestion("const quz = array.filter(fn);\nconst foo = array.find(quz[0]);\n[{bar: baz}] = foo[\n\tarray.filter(fn)[0]\n].filter(\n\tarray.filter(fn).shift()\n);")),
				makeError(mixedCode1, errZeroIndex, 2, makeSuggestion("const quz = array.filter(fn);\nconst [foo] = array.filter(quz[0]);\n[{bar: baz}] = foo[\n\tarray.find(fn)\n].filter(\n\tarray.filter(fn).shift()\n);")),
				makeError(mixedCode1, errDestructuringAssignment, 3, makeSuggestion("const quz = array.filter(fn);\nconst [foo] = array.filter(quz[0]);\n({bar: baz} = foo[\n\tarray.filter(fn)[0]\n].find(\n\tarray.filter(fn).shift()\n));")),
				makeError(mixedCode1, errShift, 4, makeSuggestion("const quz = array.filter(fn);\nconst [foo] = array.filter(quz[0]);\n[{bar: baz}] = foo[\n\tarray.filter(fn)[0]\n].filter(\n\tarray.find(fn)\n);")),
			},
		},
		{
			FileName: "case.js",
			Code:     mixedCode2,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(mixedCode2, errDestructuringDeclaration, 0, makeSuggestion("const quz = array.find(fn);\nconst foo = array.find(quz);\n({bar: baz} = foo[\n\tarray.filter(fn)[0]\n].find(\n\tarray.filter(fn).shift()\n));")),
				makeError(mixedCode2, errZeroIndex, 1, makeSuggestion("const quz = array.find(fn);\nconst [foo] = array.filter(quz);\n({bar: baz} = foo[\n\tarray.find(fn)\n].find(\n\tarray.filter(fn).shift()\n));")),
				makeError(mixedCode2, errShift, 2, makeSuggestion("const quz = array.find(fn);\nconst [foo] = array.filter(quz);\n({bar: baz} = foo[\n\tarray.filter(fn)[0]\n].find(\n\tarray.find(fn)\n));")),
			},
		},

		// `.pop()`
		suggestCase("case.js", `array.filter(foo).pop()`, errPop, "findLast", `array.findLast(foo)`),
		suggestCase("case.js", `array.filter(foo, thisArgument).pop()`, errPop, "findLast", `array.findLast(foo, thisArgument)`),
		reportOnlyCase("case.js", "const item = array\n\t// comment 1\n\t.filter(\n\t\t// comment 2\n\t\tx => x === '🦄'\n\t)\n\t// comment 3\n\t.pop()\n\t// comment 4\n\t;", errPop),

		// `.at(-1)`
		suggestCase("case.js", `array.filter(foo).at(-1)`, errAtMinusOne, "findLast", `array.findLast(foo)`),
		suggestCase("case.js", `array.filter(foo, thisArgument).at(-1)`, errAtMinusOne, "findLast", `array.findLast(foo, thisArgument)`),
		reportOnlyCase("case.js", "const item = array\n\t// comment 1\n\t.filter(\n\t\t// comment 2\n\t\tx => x === '🦄'\n\t)\n\t// comment 3\n\t.at(\n\t\t// comment 4\n\t\t-1\n\t\t// comment 5\n\t)\n\t// comment 6\n\t;", errAtMinusOne),

		// `.slice(-1)[0]`, `.slice(-1).pop()`, `.slice(-1).shift()`
		suggestCase("case.js", `array.filter(foo).slice(-1)[0]`, errSliceMinusOne, "findLast", `array.findLast(foo)`),
		suggestCase("case.js", `array.filter(foo).slice(-1).pop()`, errSliceMinusOne, "findLast", `array.findLast(foo)`),
		suggestCase("case.js", `array.filter(foo).slice(-1).shift()`, errSliceMinusOne, "findLast", `array.findLast(foo)`),
		suggestCase("case.js", `array?.filter(foo).slice(-1)[0]`, errSliceMinusOne, "findLast", `array?.findLast(foo)`),
		suggestCase("case.js", `array?.filter(foo).slice(-1).pop()`, errSliceMinusOne, "findLast", `array?.findLast(foo)`),
		suggestCase("case.js", `array?.filter(foo).slice(-1).shift()`, errSliceMinusOne, "findLast", `array?.findLast(foo)`),
		suggestCase("case.js", `array.filter(foo, thisArgument).slice(-1)[0]`, errSliceMinusOne, "findLast", `array.findLast(foo, thisArgument)`),
		suggestCase("case.js", `array.filter(foo, thisArgument).slice(-1).pop()`, errSliceMinusOne, "findLast", `array.findLast(foo, thisArgument)`),
		suggestCase("case.js", `const item = array.filter(foo).slice(-1)[0];`, errSliceMinusOne, "findLast", `const item = array.findLast(foo);`),
		suggestCase("case.js", `foo(array.filter(bar).slice(-1)[0])`, errSliceMinusOne, "findLast", `foo(array.findLast(bar))`),
		suggestCase("case.js", `(array.filter(foo)).slice(-1)[0]`, errSliceMinusOne, "findLast", `(array.findLast(foo))`),
		suggestCase("case.ts", `array.filter(foo).slice(-1)[0]!`, errSliceMinusOne, "findLast", `array.findLast(foo)!`),
		reportOnlyCase("case.js", `array.filter(foo).slice(/* comment */ -1)[0]`, errSliceMinusOne),
		reportOnlyCase("case.js", `array.filter(foo).slice(-1) /* comment */ [0]`, errSliceMinusOne),
		reportOnlyCase("case.js", `array.filter(foo).slice(-1) /* comment */ .pop()`, errSliceMinusOne),
		reportOnlyCase("case.js", "const item = array\n\t// comment 1\n\t.filter(\n\t\t// comment 2\n\t\tx => x === '🦄'\n\t)\n\t// comment 3\n\t.slice(\n\t\t// comment 4\n\t\t-1\n\t)\n\t// comment 5\n\t[0]\n\t// comment 6\n\t;", errSliceMinusOne),
		reportOnlyCase("case.js", "const item = array\n\t// comment 1\n\t.filter(\n\t\t// comment 2\n\t\tx => x === '🦄'\n\t)\n\t// comment 3\n\t.slice(\n\t\t// comment 4\n\t\t-1\n\t)\n\t// comment 5\n\t.pop()\n\t// comment 6\n\t;", errSliceMinusOne),

		// `.at(0)`
		suggestCase("case.js", `array.filter(foo).at(0)`, errAtZero, "find", `array.find(foo)`),
		suggestCase("case.js", `array?.filter(foo).at(0)`, errAtZero, "find", `array?.find(foo)`),
		suggestCase("case.js", `array.filter(foo, thisArgument).at(0)`, errAtZero, "find", `array.find(foo, thisArgument)`),
		suggestCase("case.js", `array?.filter(foo, thisArgument).at(0)`, errAtZero, "find", `array?.find(foo, thisArgument)`),
		reportOnlyCase("case.js", "const item = array\n\t// comment 1\n\t.filter(\n\t\t// comment 2\n\t\tx => x === '🦄'\n\t)\n\t// comment 3\n\t.at(\n\t\t// comment 4\n\t\t0\n\t\t// comment 5\n\t)\n\t// comment 6\n\t;", errAtZero),

		// Comments in replaced range withhold edits
		reportOnlyCase("case.js", `const [/* keep */ a] = b.filter(c);`, errDestructuringDeclaration),
		reportOnlyCase("case.js", `[/* keep */ a] = b.filter(c);`, errDestructuringAssignment),
		reportOnlyCase("case.js", `const a = b.filter(c)[/* keep */ 0];`, errZeroIndex),
		reportOnlyCase("case.js", `const a = b.filter(c) /* keep */.shift();`, errShift),
		reportOnlyCase("case.js", `const a = b.filter(c) /* keep */.at(0);`, errAtZero),
		reportOnlyCase("case.js", `const a = b.filter(c) /* keep */.pop();`, errPop),
		reportOnlyCase("case.js", `const a = b.filter(c) /* keep */.at(-1);`, errAtMinusOne),

		// Destructuring pattern type annotation
		reportOnlyCase("case.ts", `const [{id}]: {id: number}[] = foo.filter(x => x.id > 0);`, errDestructuringDeclaration),
		reportOnlyCase("case.ts", `const [a]: [string] = foo.filter(Boolean);`, errDestructuringDeclaration),
		reportOnlyCase("case.ts", `let [a]: [string, string] = foo.filter(Boolean);`, errDestructuringDeclaration),
		autofixCase("case.ts", `const [{id}] = foo.filter(x => x.id > 0);`, errDestructuringDeclaration, `const {id} = foo.find(x => x.id > 0);`),

		// Unannotated variable in TS
		suggestCase("case.ts", `const items = list.filter(fn); console.log(items[0]);`, errVariable, "find", `const item = list.find(fn); console.log(item);`),
		suggestCase("case.ts", `const items = list.filter(fn); const [first] = items;`, errVariable, "find", `const item = list.find(fn); const first = item;`),

		// Comments inside `.filter(…)` are kept
		autofixCase("case.js", `const a = b.filter(x => /* keep */ x)[0];`, errZeroIndex, `const a = b.find(x => /* keep */ x);`),
		autofixCase("case.js", `const a = b.filter(x => /* keep */ x).shift();`, errShift, `const a = b.find(x => /* keep */ x);`),
		autofixCase("case.js", `const a = b.filter(x => /* keep */ x).at(0);`, errAtZero, `const a = b.find(x => /* keep */ x);`),
		autofixCase("case.js", `const a = b.filter(x => /* keep */ x).pop();`, errPop, `const a = b.findLast(x => /* keep */ x);`),
		autofixCase("case.js", `const a = b.filter(x => /* keep */ x).at(-1);`, errAtMinusOne, `const a = b.findLast(x => /* keep */ x);`),
		suggestCase("case.js", `const a = b./* keep */filter(c)[0];`, errZeroIndex, "find", `const a = b./* keep */find(c);`),
		suggestCase("case.js", `const a = (b.filter(c) /* keep */)[0];`, errZeroIndex, "find", `const a = (b.find(c) /* keep */);`),
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_array_find.PreferArrayFindRule, valid, invalid)
}
