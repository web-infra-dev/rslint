// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-array-slice.js
package prefer_array_slice_test

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_array_slice"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	messageIDError      = "prefer-array-slice/error"
	messageIDSuggestion = "prefer-array-slice/suggestion"
	errorDescription    = "Prefer `Array#slice()` over `Array#splice()` when reading from the returned array."
	suggestionDesc      = "Use `Array#slice()`."
)

func precededByDot(code string, pos int) bool {
	i := pos - 1
	for i >= 0 {
		switch code[i] {
		case ' ', '\t', '\n', '\r':
			i--
		case '/':
			if i > 0 && code[i-1] == '*' {
				start := strings.LastIndex(code[:i-1], "/*")
				if start < 0 {
					return false
				}
				i = start - 1
				continue
			}
			return false
		case '.':
			return true
		default:
			return false
		}
	}
	return false
}

func spliceSpan(code string) (int, int, int, int) {
	for searchFrom := 0; searchFrom < len(code); {
		rel := strings.Index(code[searchFrom:], "splice")
		if rel < 0 {
			break
		}
		pos := searchFrom + rel
		end := pos + len("splice")
		nextOK := end < len(code) && (code[end] == '(' || code[end] == '<' || code[end] == ')')
		if precededByDot(code, pos) && nextOK {
			before := code[:pos]
			line := strings.Count(before, "\n") + 1
			col := ecmascript.StringCodeUnitCount(before[strings.LastIndexByte(before, '\n')+1:]) + 1
			return line, col, line, col + len("splice")
		}
		searchFrom = end
	}
	panic("could not locate .splice in: " + code)
}

func invalidCase(fileName, code, suggestedOutput string) rule_tester.InvalidTestCase {
	line, col, endLine, endCol := spliceSpan(code)
	return rule_tester.InvalidTestCase{
		FileName: fileName,
		Code:     code,
		Errors: []rule_tester.InvalidTestCaseError{{
			MessageId: messageIDError,
			Message:   errorDescription,
			Line:      line,
			Column:    col,
			EndLine:   endLine,
			EndColumn: endCol,
			Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
				MessageId: messageIDSuggestion,
				Output:    suggestedOutput,
			}},
		}},
	}
}

func TestPreferArraySliceUpstream(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// JavaScript
		{FileName: "case.js", Code: `array.splice(index)`},
		{FileName: "case.js", Code: `array.splice(index, 1)[0]`},
		{FileName: "case.js", Code: `array.splice(index, deleteCount)[0]`},
		{FileName: "case.js", Code: `array.splice(index).shift()`},
		{FileName: "case.js", Code: `array.splice(index).length`},
		{FileName: "case.js", Code: `array.splice(index).at()`},
		{FileName: "case.js", Code: `array.splice(index).at(0, extra)`},
		{FileName: "case.js", Code: `array.splice(index)[0] = value`},
		{FileName: "case.js", Code: `array.splice(index)["length"] = value`},
		{FileName: "case.js", Code: `delete array.splice(index)[0]`},
		{FileName: "case.js", Code: `array["splice"](index)[0]`},
		{FileName: "case.js", Code: `array[splice](index)[0]`},
		{FileName: "case.js", Code: `array?.splice(index)[0]`},
		{FileName: "case.js", Code: `array.splice?.(index)[0]`},
		{FileName: "case.js", Code: `splice(index)[0]`},
		{FileName: "case.js", Code: `const object = {splice() { return []; }}; object.splice(index)[0]`},
		{FileName: "case.js", Code: `({splice() { return []; }}).splice(index)[0]`},
		{FileName: "case.js", Code: `const object = {splice() { return []; }, method() { return this.splice(0)[0]; }}`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } method() { return this.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class ArraySubclass extends Array { static method() { return this.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } } const Array = Custom; class ArraySubclass extends Array {} new ArraySubclass().splice(0)[0]`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } } let BaseArray = Array; BaseArray = Custom; class ArraySubclass extends BaseArray {} new ArraySubclass().splice(0)[0]`},

		// TypeScript
		{FileName: "file.ts", Code: `array.splice(index, 1 as const)[0]`},
		{FileName: "file.ts", Code: `(array as string[])?.splice(index)[0]`},
		{FileName: "file.ts", Code: `declare const set: Set<string>; set.splice(index)[0]`},
		{FileName: "file.ts", Code: `declare const string: string; string.splice(index)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } declare const value: Custom; value.splice(index)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } declare const value: string[] | Custom; value.splice(index)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } declare const value: string[] | Custom; (value as string[] | Custom).splice(index)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } function method(this: Custom) { return this.splice(0)[0]; }`},
		{FileName: "file.ts", Code: `class Custom { splice(): string[] { return []; } } const Array = Custom; class ArraySubclass extends Array {} declare const array: ArraySubclass; array.splice(0)[0]`},

		// Type-aware TypeScript
		{FileName: "file.ts", Code: `class Custom { splice() { return [1]; } } function getValue(): Custom { return new Custom(); } const value = getValue(); value.splice(0)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } function getValue(): string[] | Custom { return []; } const value = getValue(); value.splice(0)[0]`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// JavaScript
		invalidCase("case.js",
			`process.argv.splice(2)[0]`,
			`process.argv.slice(2)[0]`,
		),
		invalidCase("case.js",
			`array.splice(index)[0]`,
			`array.slice(index)[0]`,
		),
		invalidCase("case.js",
			`array.splice(index)[offset]`,
			`array.slice(index)[offset]`,
		),
		invalidCase("case.js",
			`array.splice(index).at(0)`,
			`array.slice(index).at(0)`,
		),
		invalidCase("case.js",
			`object.array.splice(index)[0]`,
			`object.array.slice(index)[0]`,
		),
		invalidCase("case.js",
			`array.splice(/* comment */ index)[0]`,
			`array.slice(/* comment */ index)[0]`,
		),
		invalidCase("case.js",
			`const array = []; array.splice(index)[0]`,
			`const array = []; array.slice(index)[0]`,
		),
		invalidCase("case.js",
			`const BaseArray = Array; class ArraySubclass extends BaseArray {} new ArraySubclass().splice(0)[0]`,
			`const BaseArray = Array; class ArraySubclass extends BaseArray {} new ArraySubclass().slice(0)[0]`,
		),
		invalidCase("case.js",
			`const ArraySubclass = class extends Array {}; new ArraySubclass().splice(0)[0]`,
			`const ArraySubclass = class extends Array {}; new ArraySubclass().slice(0)[0]`,
		),
		invalidCase("case.js",
			`class ArraySubclass extends Array {} new ArraySubclass().splice(0)[0]`,
			`class ArraySubclass extends Array {} new ArraySubclass().slice(0)[0]`,
		),
		invalidCase("case.js",
			`class ArraySubclass extends Array {} const array = new ArraySubclass(); array.splice(0)[0]`,
			`class ArraySubclass extends Array {} const array = new ArraySubclass(); array.slice(0)[0]`,
		),
		invalidCase("case.js",
			`class ArraySubclass extends Array { method() { return this.splice(0)[0]; } }`,
			`class ArraySubclass extends Array { method() { return this.slice(0)[0]; } }`,
		),

		// TypeScript
		invalidCase("file.ts",
			`array.splice(index as number)[0]`,
			`array.slice(index as number)[0]`,
		),
		invalidCase("file.ts",
			`array.splice(<number>index)[0]`,
			`array.slice(<number>index)[0]`,
		),
		invalidCase("file.ts",
			`array.splice(index!)[0]`,
			`array.slice(index!)[0]`,
		),
		invalidCase("file.ts",
			`array.splice(index satisfies number)[0]`,
			`array.slice(index satisfies number)[0]`,
		),
		invalidCase("file.ts",
			`(array as string[]).splice(index)[0]`,
			`(array as string[]).slice(index)[0]`,
		),
		invalidCase("file.ts",
			`declare const array: string[]; array.splice(index)[0]`,
			`declare const array: string[]; array.slice(index)[0]`,
		),
		invalidCase("file.ts",
			`type Strings = string[]; declare const array: Strings; array.splice(index)[0]`,
			`type Strings = string[]; declare const array: Strings; array.slice(index)[0]`,
		),
		invalidCase("file.ts",
			`declare const value: unknown; value.splice(index)[0]`,
			`declare const value: unknown; value.slice(index)[0]`,
		),
		invalidCase("file.ts",
			`type Value = Value; declare const value: Value; value.splice(index)[0]`,
			`type Value = Value; declare const value: Value; value.slice(index)[0]`,
		),
		invalidCase("file.ts",
			`const array = array; array.splice(index)[0]`,
			`const array = array; array.slice(index)[0]`,
		),
		invalidCase("file.ts",
			`function method(this: string[]) { return this.splice(0)[0]; }`,
			`function method(this: string[]) { return this.slice(0)[0]; }`,
		),
		invalidCase("file.ts",
			`class ArraySubclass extends Array<number> {} declare const array: ArraySubclass; array.splice(0)[0]`,
			`class ArraySubclass extends Array<number> {} declare const array: ArraySubclass; array.slice(0)[0]`,
		),
		invalidCase("file.ts",
			`const BaseArray = Array; class ArraySubclass extends BaseArray {} declare const array: ArraySubclass; array.splice(0)[0]`,
			`const BaseArray = Array; class ArraySubclass extends BaseArray {} declare const array: ArraySubclass; array.slice(0)[0]`,
		),
		invalidCase("file.ts",
			`class ArraySubclass extends Array<number> {} const array = new ArraySubclass(); array.splice(0)[0]`,
			`class ArraySubclass extends Array<number> {} const array = new ArraySubclass(); array.slice(0)[0]`,
		),

		// Type-aware TypeScript
		invalidCase("file.ts",
			`function getArray(): string[] { return []; } const array = getArray(); array.splice(0)[0]`,
			`function getArray(): string[] { return []; } const array = getArray(); array.slice(0)[0]`,
		),
		invalidCase("file.ts",
			`declare const ArrayConstructor: typeof Array; new ArrayConstructor().splice(0)[0]`,
			`declare const ArrayConstructor: typeof Array; new ArrayConstructor().slice(0)[0]`,
		),
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_array_slice.PreferArraySliceRule, valid, invalid)
}
