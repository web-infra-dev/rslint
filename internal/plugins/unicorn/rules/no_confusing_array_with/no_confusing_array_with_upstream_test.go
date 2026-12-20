// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-confusing-array-with.js
package no_confusing_array_with_test

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_confusing_array_with"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	errNegativeIndex = "negative-index"
	errLengthIndex   = "length-index"
)

func expectedMessage(id string) string {
	switch id {
	case errNegativeIndex:
		return "Avoid using a negative index with `Array#with()`."
	case errLengthIndex:
		return "Avoid using `.length` as the index in `Array#with()`."
	default:
		panic("unexpected message id: " + id)
	}
}

func withSpan(code string, occurrence int) (int, int, int, int) {
	seen := 0
	for searchFrom := 0; searchFrom < len(code); {
		rel := strings.Index(code[searchFrom:], ".with")
		if rel < 0 {
			break
		}
		pos := searchFrom + rel + 1
		end := pos + len("with")
		nextOK := end == len(code) || code[end] == '(' || code[end] == '<' || code[end] == ')'
		if nextOK {
			if seen == occurrence {
				before := code[:pos]
				line := strings.Count(before, "\n") + 1
				col := ecmascript.StringCodeUnitCount(before[strings.LastIndexByte(before, '\n')+1:]) + 1
				return line, col, line, col + len("with")
			}
			seen++
		}
		searchFrom = end
	}
	panic("could not locate .with in: " + code)
}

func makeError(code, messageID string, occurrence int) rule_tester.InvalidTestCaseError {
	line, col, endLine, endCol := withSpan(code, occurrence)
	return rule_tester.InvalidTestCaseError{
		MessageId: messageID,
		Message:   expectedMessage(messageID),
		Line:      line,
		Column:    col,
		EndLine:   endLine,
		EndColumn: endCol,
	}
}

func jsValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.js"}
}

func tsValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.ts"}
}

func jsInvalid(code, messageID string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.js",
		Errors:   []rule_tester.InvalidTestCaseError{makeError(code, messageID, 0)},
	}
}

func tsInvalid(code, messageID string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.ts",
		Errors:   []rule_tester.InvalidTestCaseError{makeError(code, messageID, 0)},
	}
}

func TestNoConfusingArrayWithUpstream(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_confusing_array_with.NoConfusingArrayWithRule,
		[]rule_tester.ValidTestCase{
			// Known non-array receiver (type information)
			tsValid(`function f(foo: Set<number>) { foo.with(-1, value); }`),
			tsValid(`function f(foo: {with(index: number, value: unknown): void}) { foo.with(-1, value); }`),
			// Any other constructed receiver is a known non-array, no type information needed
			jsValid(`const foo = new Foo(); foo.with(-1, value);`),
			jsValid(`array.with(index, value)`),
			jsValid(`array.with(0, value)`),
			jsValid(`array.with(1, value)`),
			jsValid(`array.with(+1, value)`),
			jsValid(`array.with(-0, value)`),
			jsValid(`array.with(-0.5, value)`),
			jsValid(`array.with(array.length - 1, value)`),
			jsValid(`array.with(otherArray.length, value)`),
			// Nested unary expressions resolve to a positive index.
			jsValid(`array.with(- -1, value)`),
			jsValid(`array.with(-(-(1)), value)`),
			jsValid(`array.with(index)`),
			jsValid(`array.with(index, value, extra)`),
			jsValid(`array["with"](-1, value)`),
			jsValid(`array?.with(-1, value)`),
			jsValid(`array.with?.(-1, value)`),
			jsValid(`with_(-1, value)`),

			// TypeScript snapshot group
			tsValid(`array.with(0 as const, value)`),
			tsValid(`array.with(<number>0, value)`),
			tsValid(`array.with(0!, value)`),
			tsValid(`array.with(0 satisfies number, value)`),
		},
		[]rule_tester.InvalidTestCase{
			jsInvalid(`array.with(-1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-2, value)`, errNegativeIndex),
			jsInvalid(`array.with(-1.5, value)`, errNegativeIndex),
			jsInvalid(`array.with(- 1, value)`, errNegativeIndex),
			// Nested unary expressions resolve to a negative index.
			jsInvalid(`array.with(- - -1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-(-(-1)), value)`, errNegativeIndex),
			jsInvalid(`array.with(-1)`, errNegativeIndex),
			jsInvalid(`array.with(-1, value, extra)`, errNegativeIndex),
			jsInvalid(`array.with(array.length, value)`, errLengthIndex),
			jsInvalid(`array.with(array.length)`, errLengthIndex),
			jsInvalid(`array.with(array.length, value, extra)`, errLengthIndex),
			jsInvalid(`object.items.with(object.items.length, value)`, errLengthIndex),

			// TypeScript snapshot group
			tsInvalid(`array.with(-1 as const, value)`, errNegativeIndex),
			tsInvalid(`array.with(<number>-1, value)`, errNegativeIndex),
			tsInvalid(`array.with(-1!, value)`, errNegativeIndex),
			tsInvalid(`array.with(-1 satisfies number, value)`, errNegativeIndex),
			tsInvalid(`array.with(array.length as number, value)`, errLengthIndex),
			tsInvalid(`array.with(<number>array.length, value)`, errLengthIndex),
			tsInvalid(`array.with(array.length!, value)`, errLengthIndex),
			tsInvalid(`array.with(array.length satisfies number, value)`, errLengthIndex),
			tsInvalid(`array.with((array satisfies number[]).length, value)`, errLengthIndex),
			tsInvalid(`(array satisfies number[]).with(array.length, value)`, errLengthIndex),
			tsInvalid(`object.items.with((object satisfies {items: unknown[]}).items.length, value)`, errLengthIndex),
			tsInvalid(`(object satisfies {items: unknown[]}).items.with(object.items.length, value)`, errLengthIndex),
			// A receiver that is known to be an array must still be reported
			tsInvalid(`function f(foo: number[]) { foo.with(-1, value); }`, errNegativeIndex),
			// A typed array shares `Array#with()` and its negative-index handling, however it is spelled
			tsInvalid(`function f(foo: Uint8Array) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`const foo = new Uint8Array(); foo.with(-1, value);`, errNegativeIndex),
			// A union is only skipped when every member is a known non-array, so one array member is enough to report
			tsInvalid(`function f(foo: Uint8Array | number[]) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: number[] | Set<number>) { foo.with(-1, value); }`, errNegativeIndex),
		},
	)
}
