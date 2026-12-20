// Ported from eslint-plugin-unicorn v81.0.2 tests and documentation; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-unused-iterator-helper.js
package no_unused_iterator_helper_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_unused_iterator_helper"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

const (
	messageID           = "no-unused-iterator-helper"
	suggestionMessageID = "no-unused-iterator-helper/suggestion"
)

var moduleLanguageOptions = rule.LanguageOptions{SourceType: "module"}

func expectedMessage(method string) string {
	return "Consume the iterator returned by `." + method + "(…)`; iterator helpers are lazy."
}

func lastMethodSpan(code, method string) (int, int, int, int, int) {
	idx := strings.LastIndex(code, "."+method)
	if idx < 0 {
		panic("could not locate ." + method + " in: " + code)
	}
	pos := idx + 1
	end := pos + len(method)
	if end < len(code) {
		next := code[end]
		if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') ||
			(next >= '0' && next <= '9') || next == '_' || next == '$' {
			panic("matched prefix of larger identifier for ." + method + " in: " + code)
		}
	}
	before := code[:pos]
	line := strings.Count(before, "\n") + 1
	col := ecmascript.StringCodeUnitCount(before[strings.LastIndexByte(before, '\n')+1:]) + 1
	return line, col, line, col + ecmascript.StringCodeUnitCount(method), pos
}

func validCase(code, fileName string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{
		Code:            code,
		FileName:        fileName,
		LanguageOptions: moduleLanguageOptions,
	}
}

func reportOnlyCase(code, fileName, method string) rule_tester.InvalidTestCase {
	line, col, endLine, endCol, _ := lastMethodSpan(code, method)
	return rule_tester.InvalidTestCase{
		Code:            code,
		FileName:        fileName,
		LanguageOptions: moduleLanguageOptions,
		Errors: []rule_tester.InvalidTestCaseError{{
			MessageId: messageID,
			Message:   expectedMessage(method),
			Line:      line,
			Column:    col,
			EndLine:   endLine,
			EndColumn: endCol,
		}},
	}
}

func suggestForEachCase(code, fileName string) rule_tester.InvalidTestCase {
	line, col, endLine, endCol, pos := lastMethodSpan(code, "map")
	output := code[:pos] + "forEach" + code[pos+len("map"):]
	return rule_tester.InvalidTestCase{
		Code:            code,
		FileName:        fileName,
		LanguageOptions: moduleLanguageOptions,
		Errors: []rule_tester.InvalidTestCaseError{{
			MessageId: messageID,
			Message:   expectedMessage("map"),
			Line:      line,
			Column:    col,
			EndLine:   endLine,
			EndColumn: endCol,
			Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
				MessageId: suggestionMessageID,
				Output:    output,
			}},
		}},
	}
}

// moduleRoot enables moduleDetection: "force" so top-level parenthesized
// `await (expr)` snippets parse as ES modules, matching ESLint's default.
func moduleRoot() rule_tester.Root {
	root := fixtures.GetRootDir()
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, "tsconfig.module.json"): `{"extends":"./tsconfig.json","compilerOptions":{"moduleDetection":"force"}}`,
	})
	return root
}

func TestNoUnusedIteratorHelperUpstream(t *testing.T) {
	rule_tester.RunRuleTester(moduleRoot(), "tsconfig.module.json", t, &no_unused_iterator_helper.NoUnusedIteratorHelperRule, []rule_tester.ValidTestCase{
		// Upstream snapshot valid cases
		validCase(`items.map(transform);`, "case.js"),
		validCase(`[1, 2].map(transform);`, "case.js"),
		validCase(`new Uint8Array(2).filter(predicate);`, "case.js"),
		validCase(`const items = new Uint8Array(2); const alias = items; alias.filter(predicate);`, "case.js"),
		validCase(`Object.values(items).map(transform);`, "case.js"),
		validCase(`Iterator.from(items);`, "case.js"),
		validCase(`items.values();`, "case.js"),
		validCase(`const mapped = items.values().map(transform);`, "case.js"),
		validCase(`function run() { return items.values().map(transform); }`, "case.js"),
		validCase(`() => items.values().map(transform);`, "case.js"),
		validCase(`consume(items.values().map(transform));`, "case.js"),
		validCase(`consume(await items.values().map(transform));`, "case.js"),
		validCase(`function * generate() { yield items.values().map(transform); }`, "case.js"),
		validCase(`function * generate() { yield * items.values().map(transform); }`, "case.js"),
		validCase(`for (const item of items.values().map(transform)) {}`, "case.js"),
		validCase(`for await (const item of items.values().map(transform)) {}`, "case.js"),
		validCase(`[...items.values().map(transform)];`, "case.js"),
		validCase(`Array.from(items.values().map(transform));`, "case.js"),
		validCase(`new Set(items.values().filter(predicate));`, "case.js"),
		validCase(`items.values().map(transform).toArray();`, "case.js"),
		validCase(`items.values().map(transform).forEach(consume);`, "case.js"),
		validCase(`items.values().map(transform).next();`, "case.js"),
		validCase(`items.values().map(transform).return();`, "case.js"),
		validCase(`items.values().some(predicate);`, "case.js"),
		validCase(`items.values().every(predicate);`, "case.js"),
		validCase(`items.values().find(predicate);`, "case.js"),
		validCase(`items.values().reduce(combine);`, "case.js"),
		validCase(`for (; items.values().map(transform);) {}`, "case.js"),
		// Computed calls and nested discard expressions are unsupported.
		validCase(`items["values"]().map(transform);`, "case.js"),
		validCase(`items.values()["map"](transform);`, "case.js"),
		validCase(`condition && items.values().map(transform);`, "case.js"),
		validCase(`condition ? items.values().map(transform) : other();`, "case.js"),
		validCase(`items.values().map(transform), other();`, "case.js"),
		validCase(`items.values().map();`, "case.js"),
		validCase(`items.values(argument).map(transform);`, "case.js"),
		validCase(`text.matchAll(pattern, extra).map(transform);`, "case.js"),
		validCase("items.values().map`template`;", "case.js"),
		// Unknown and mutable bindings are intentionally not inferred.
		validCase(`iterator.map(transform);`, "case.js"),
		validCase(`let iterator = items.values(); iterator.map(transform);`, "case.js"),
		validCase(`const {iterator} = items.values(); iterator.map(transform);`, "case.js"),
		validCase(`function generate() { return items.values(); } generate().map(transform);`, "case.js"),
		validCase(`function * generate() { yield 1; } function run() { const generate = () => [1]; generate().map(transform); }`, "case.js"),
		validCase(`async function * generate() { yield 1; } generate().map(transform);`, "case.js"),
		validCase(`function * generate() { yield 1; } generate = other; generate().map(transform);`, "case.js"),
		validCase(`const Iterator = {from: value => value}; Iterator.from(items).map(transform);`, "case.js"),
		validCase(`const iterator = iterator.map(transform); iterator.map(transform);`, "case.js"),
		validCase(`function run(items: number[]) { items.map(transform); }`, "case.ts"),
		validCase(`function run(items: Iterable<number>) { items.map(transform); }`, "case.ts"),
		validCase(`type Iterator<T> = T[]; function run(items: Iterator<number>) { items.map(transform); }`, "case.ts"),
		validCase(`const iterator: Unknown = items.values(); iterator.map(transform);`, "case.ts"),
		validCase(`(source as number[]).map(transform);`, "case.ts"),
		validCase(`(source as Iterator<number> | number[] | undefined)!.map(transform);`, "case.ts"),
		validCase(`type Iterator<T> = T[]; (source as Iterator<number>).map(transform);`, "case.ts"),
		validCase(`declare function getItems(): number[]; getItems().map(value => value);`, "file.ts"),
		validCase(`async function * generate() { yield 1; } generate().map(value => value);`, "file.ts"),
		validCase(`class IteratorObject { map(callback: unknown) {} } declare const iterator: IteratorObject; iterator.map(transform);`, "file.ts"),
		validCase(`class IteratorObject { map(callback: unknown) {} } class CustomIterator extends IteratorObject {} new CustomIterator().map(transform);`, "file.ts"),
		// Documentation examples
		validCase(`const transformed = items.values().map(transform).toArray();
const filtered = items.values().filter(predicate);

for (const item of filtered) {
	consume(item);
}`, "case.js"),
	}, []rule_tester.InvalidTestCase{
		// Upstream snapshot invalid cases
		suggestForEachCase(`items.values().map(transform);`, "case.js"),
		reportOnlyCase(`items.values().filter(predicate);`, "case.js", "filter"),
		reportOnlyCase(`items.values().flatMap(transform);`, "case.js", "flatMap"),
		reportOnlyCase(`items.values().take(2);`, "case.js", "take"),
		reportOnlyCase(`items.values().drop(2);`, "case.js", "drop"),
		suggestForEachCase(`items.keys().map(transform);`, "case.js"),
		reportOnlyCase(`items.entries().filter(predicate);`, "case.js", "filter"),
		suggestForEachCase(`text.matchAll(pattern).map(transform);`, "case.js"),
		suggestForEachCase(`Iterator.from(items).map(transform);`, "case.js"),
		suggestForEachCase(`globalThis.Iterator.from(items).map(transform);`, "case.js"),
		reportOnlyCase(`Iterator.concat(first, second).take(2);`, "case.js", "take"),
		reportOnlyCase(`Iterator.zip(iterables).filter(predicate);`, "case.js", "filter"),
		reportOnlyCase(`Iterator.zipKeyed(iterables).drop(1);`, "case.js", "drop"),
		reportOnlyCase(`items.values().map(transform).filter(predicate).take(2);`, "case.js", "take"),
		suggestForEachCase(`items.values().filter(predicate).map(transform);`, "case.js"),
		suggestForEachCase(`items?.values().map(transform);`, "case.js"),
		suggestForEachCase(`items.values()?.map(transform);`, "case.js"),
		suggestForEachCase(`items.values().map?.(transform);`, "case.js"),
		suggestForEachCase(`void items.values().map(transform);`, "case.js"),
		suggestForEachCase(`await items.values().map(transform);`, "case.js"),
		suggestForEachCase(`const unused = void items.values().map(transform);`, "case.js"),
		suggestForEachCase(`function run() { return void items.values().map(transform); }`, "case.js"),
		suggestForEachCase(`const view = <div>{void items.values().map(transform)}</div>;`, "case.jsx"),
		suggestForEachCase(`for (items.values().map(transform); condition;) {}`, "case.js"),
		reportOnlyCase(`for (; condition; items.values().drop(1)) {}`, "case.js", "drop"),
		suggestForEachCase(`((items.values()).map(transform));`, "case.js"),
		suggestForEachCase(`items.values() /* receiver */ .map /* method */ (/* callback */ transform);`, "case.js"),
		reportOnlyCase(`items.values().map(transform, extra);`, "case.js", "map"),
		reportOnlyCase(`items.values().map(...callbacks);`, "case.js", "map"),
		suggestForEachCase(`const iterator = items.values(); iterator.map(transform);`, "case.js"),
		reportOnlyCase(`const iterator = items.values(); const alias = iterator; alias.drop(1);`, "case.js", "drop"),
		reportOnlyCase(`const iterator = items.values().map(transform); iterator.filter(predicate);`, "case.js", "filter"),
		suggestForEachCase(`function * generate() { yield 1; } generate().map(transform);`, "case.js"),
		reportOnlyCase(`const generate = function * () { yield 1; }; generate().take(1);`, "case.js", "take"),
		suggestForEachCase(`function * generate() { yield 1; } const alias = generate; alias().map(transform);`, "case.js"),
		suggestForEachCase(`function run(iterator: Iterator<number>) { iterator.map(transform); }`, "case.ts"),
		reportOnlyCase(`function run(iterator: IterableIterator<number>) { iterator.drop(1); }`, "case.ts", "drop"),
		suggestForEachCase(`function run(iterator: StringIterator<string>) { iterator.map(transform); }`, "case.ts"),
		suggestForEachCase(`const iterator = items!.values(); iterator.map(transform);`, "case.ts"),
		suggestForEachCase(`(items.values() as Iterator<number>).map(transform);`, "case.ts"),
		reportOnlyCase(`items.values().map<number>(transform);`, "case.ts", "map"),
		reportOnlyCase(`items.values().map(transform) as Iterator<number>;`, "case.ts", "map"),
		reportOnlyCase(`<Iterator<number>>items.values().map(transform);`, "case.ts", "map"),
		reportOnlyCase(`items.values().map(transform)!;`, "case.ts", "map"),
		reportOnlyCase(`items.values().map(transform) satisfies Iterator<number>;`, "case.ts", "map"),
		reportOnlyCase(`(await items.values().map(transform)) as Iterator<number>;`, "case.ts", "map"),
		reportOnlyCase(`void (items.values().map(transform) as Iterator<number>);`, "case.ts", "map"),
		suggestForEachCase(`declare function getIterator(): IteratorObject<number>; getIterator().map(value => value);`, "file.ts"),
		suggestForEachCase(`const iterator = "value"[Symbol.iterator](); iterator.map(value => value);`, "file.ts"),
		suggestForEachCase(`const iterator = new URLSearchParams()[Symbol.iterator](); iterator.map(value => value);`, "file.ts"),
		suggestForEachCase(`function * generate() { yield 1; } generate().map(value => value);`, "file.ts"),
		suggestForEachCase(`(source as Iterator<number>).map(transform);`, "case.ts"),
		reportOnlyCase(`(<IteratorObject<number>>source).drop(1);`, "case.ts", "drop"),
		suggestForEachCase(`(source as Iterator<number>)!.map(transform);`, "case.ts"),
		reportOnlyCase(`void await (items.values().map(transform) as Iterator<number>);`, "case.ts", "map"),
		suggestForEachCase(`for (; condition; items.values().filter(predicate).map(transform)) {}`, "case.js"),
		suggestForEachCase(`type SetIterator<T> = T[]; function run(iterator: IteratorObject<number>) { iterator.map(transform); }`, "case.ts"),
		suggestForEachCase(`type SetIterator<T> = T[]; declare function getIterator(): IteratorObject<number>; getIterator().map(transform);`, "file.ts"),
		suggestForEachCase(`text.matchAll().map(transform);`, "case.js"),
		suggestForEachCase(`function run(iterator: IteratorObject<number> | undefined) { iterator!.map(transform); }`, "case.ts"),
		// Documentation examples
		reportOnlyCase(`void items.values().filter(predicate);`, "case.js", "filter"),
		reportOnlyCase(`await items.values().flatMap(transform);`, "case.js", "flatMap"),
	})
}
