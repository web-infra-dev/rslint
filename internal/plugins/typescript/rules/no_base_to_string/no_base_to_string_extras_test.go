package no_base_to_string

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
)

// These regressions pin messages, UTF-16 ranges, optional-chain boundaries, and
// edge cases against typescript-eslint v8.74.0.
func TestNoBaseToStringRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoBaseToStringRule,
		[]rule_tester.ValidTestCase{
			{Code: "function String(value: unknown) { return value; } String({});"},
			{Code: "var String = (value: unknown) => value; String({});"},
			{Code: "export {}; function String(value: unknown) { return value; } String({});"},
			{Code: "function convert(String: (value: unknown) => unknown) { String({}); }"},
			{Code: "{ const String = (value: unknown) => value; String({}); }"},
			{Code: "import { String } from 'foo'; String({});"},
			// Static method inside a class with a `<String>` type parameter must
			// still resolve the enclosing module-level value `String`.
			{Code: "const String = (_value: object) => 'ok';\nexport class Formatter<String> {\n  static render() {\n    return String({});\n  }\n}"},
			{Code: "String(42); String(...[{}, {}]);"},
			{Code: "({})['toString'](); [{}]['join']();"},
			// Parenthesized optional chains introduce a ChainExpression boundary in ESTree.
			{Code: "declare const o: { a: number } | undefined; (o?.toString)();"},
			{Code: "declare const arr: { a: number }[] | undefined; (arr?.join)();"},
			// User-defined toLocaleString() or valueOf() alone satisfies coercion.
			{Code: "class A { toLocaleString() { return 'a'; } } `${new A()}`;"},
			{Code: "class A { valueOf() { return 'a'; } } `${new A()}`;"},
			// checkUnknown: true must still allow `any` and `unknown & string`.
			{Code: "declare const a: any; String(a);", Options: map[string]any{"checkUnknown": true}},
			{Code: "declare const x: unknown & string; String(x);", Options: map[string]any{"checkUnknown": true}},
			// Parameterized base type matched by displayed name ignores subclasses too.
			{Code: "class Base<T> { value!: T; } class Child extends Base<string> {} String(new Base<string>()); String(new Child());", Options: map[string]any{"ignoredTypeNames": []any{"Base<string>"}}},
		},
		[]rule_tester.InvalidTestCase{
			// The astral character occupies two UTF-16 columns before the report.
			{Code: "String(/* 😀 */ {});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 17, EndLine: 1, EndColumn: 19}}},
			{Code: "String({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 8, EndLine: 1, EndColumn: 10}}},
			{Code: "String((( /* leading */ {} )));", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 25, EndLine: 1, EndColumn: 27}}},
			{Code: "(( /* leading */ {} )).toLocaleString();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 18, EndLine: 1, EndColumn: 20}}},
			{Code: "'' + ((( /* leading */ {} )));", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 24, EndLine: 1, EndColumn: 26}}},
			{Code: "(( /* leading */ [{}] )).join();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseArrayJoin", Message: "Using `join()` for [{}] will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 18, EndLine: 1, EndColumn: 22}}},
			{Code: "(String)({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 10, EndLine: 1, EndColumn: 12}}},
			{Code: "(({}).toString)();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 3, EndLine: 1, EndColumn: 5}}},
			{Code: "({})[toString]();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 2, EndLine: 1, EndColumn: 4}}},
			{Code: "[{}][join]();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseArrayJoin", Message: "Using `join()` for [{}] will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 1, EndLine: 1, EndColumn: 5}}},
			{Code: "const 類型 = {};\nString(類型);", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'類型' will use Object's default stringification format ('[object Object]') when stringified.", Line: 2, Column: 8, EndLine: 2, EndColumn: 10}}},
			{Code: "String(\n /* before object */ {\n  value: 1,\n }\n);", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{\n  value: 1,\n }' will use Object's default stringification format ('[object Object]') when stringified.", Line: 2, Column: 22, EndLine: 4, EndColumn: 3}}},
			{Code: "declare const value: {} | string; String(value);", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'value' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 42, EndLine: 1, EndColumn: 47}}},
			// Direct optional calls still report; inner parenthesized chain ends before `.toString`.
			{Code: "declare const o: { a: number } | undefined; o?.toString();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'o' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 45, EndLine: 1, EndColumn: 46}}},
			{Code: "declare const arr: { a: number }[] | undefined; arr?.join();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseArrayJoin", Message: "Using `join()` for arr may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 49, EndLine: 1, EndColumn: 52}}},
			{Code: "declare const o: { a: { b: number } } | undefined; ((o?.a).toString)();", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'o?.a' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 54, EndLine: 1, EndColumn: 58}}},
			// Upstream matches MethodSignature [Symbol.toPrimitive] from default-lib Symbol only.
			{Code: "class Foo { [Symbol.toPrimitive]() { return 'x'; } } String(new Foo());", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'new Foo()' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 61, EndLine: 1, EndColumn: 70}}},
			{Code: "export {}; const Symbol = { toPrimitive: 'x' } as const; declare const a: { [Symbol.toPrimitive](): string }; String(a);", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'a' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 118, EndLine: 1, EndColumn: 119}}},
			// Explicit empty ignoredTypeNames overrides the defaults.
			{Code: "String(new Error());", Options: map[string]any{"ignoredTypeNames": []any{}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'new Error()' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 8, EndLine: 1, EndColumn: 19}}},
			// checkUnknown with tuples, arrays, and chained unconstrained generics.
			{Code: "declare const u: unknown; String([u, 'a']);", Options: map[string]any{"checkUnknown": true}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'[u, 'a']' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 34, EndLine: 1, EndColumn: 42}}},
			{Code: "declare const u: unknown[]; u.join();", Options: map[string]any{"checkUnknown": true}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseArrayJoin", Message: "Using `join()` for u may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 29, EndLine: 1, EndColumn: 30}}},
			{Code: "function f<T extends U, U>(x: T) { String(x); }", Options: map[string]any{"checkUnknown": true}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'x' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 43, EndLine: 1, EndColumn: 44}}},
			// `declare global` augmentations do not introduce a lexical binding at the call site.
			{Code: "export {};\ndeclare global {\n  interface String {\n    slug(): string;\n  }\n}\nString({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 7, Column: 8, EndLine: 7, EndColumn: 10}}},
			{Code: "declare global {\n  interface String {\n    slug(): string;\n  }\n}\nString({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 6, Column: 8, EndLine: 6, EndColumn: 10}}},
			{Code: "export {};\ndeclare global {\n  var String: (v: unknown) => string;\n}\nString({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 5, Column: 8, EndLine: 5, EndColumn: 10}}},
			// Bare generic name in ignoredTypeNames matches Base<string> itself, not subclasses of Base<string>.
			{Code: "class Base<T> { value!: T; }\nclass Child extends Base<string> {}\nString(new Base<string>());\nString(new Child());", Options: map[string]any{"ignoredTypeNames": []any{"Base"}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'new Child()' will use Object's default stringification format ('[object Object]') when stringified.", Line: 4, Column: 8, EndLine: 4, EndColumn: 19}}},
			// Type-only declarations (including in merged sibling namespaces or class type parameters) do not shadow runtime `String()`.
			{Code: "interface String { custom(): void; } String({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 45, EndLine: 1, EndColumn: 47}}},
			{Code: "type String = number; String({});", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 30, EndLine: 1, EndColumn: 32}}},
			{Code: "export {};\nnamespace Model {\n  export interface String {}\n}\nnamespace Model {\n  String({});\n}", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 6, Column: 10, EndLine: 6, EndColumn: 12}}},
			{Code: "export class Formatter<String> {\n  static render() {\n    return String({});\n  }\n}", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 3, Column: 19, EndLine: 3, EndColumn: 21}}},
		},
	)
}

func TestNoBaseToStringOptionsSchema(t *testing.T) {
	if err := NoBaseToStringRule.Schema.Validate([]any{map[string]any{"checkUnknown": true}}); err != nil {
		t.Fatalf("checkUnknown must be accepted: %v", err)
	}
	if err := NoBaseToStringRule.Schema.Validate([]any{map[string]any{"checkUnknown": false, "ignoredTypeNames": []any{"Custom"}}}); err != nil {
		t.Fatalf("checkUnknown and ignoredTypeNames must be accepted: %v", err)
	}
	if err := NoBaseToStringRule.Schema.Validate([]any{map[string]any{"checkUnknown": "yes"}}); err == nil {
		t.Fatal("non-boolean checkUnknown must be rejected")
	}
	if err := NoBaseToStringRule.Schema.Validate([]any{map[string]any{"unknownOption": true}}); err == nil {
		t.Fatal("unknown options must be rejected")
	}
}

func TestNoBaseToStringCrossFileNamespaceString(t *testing.T) {
	// A custom `String` function exported from a sibling namespace block in
	// another script file is not the built-in `String` constructor.
	archive, err := txtarfs.Parse("cross-file-namespace", []byte(`-- tsconfig.json --
{
  "compilerOptions": {
    "strict": true,
    "moduleDetection": "legacy",
    "lib": ["es2015", "es2017", "esnext"]
  },
  "include": ["model.ts", "use.ts"]
}
-- model.ts --
namespace Codec {
  export function String(_value: object) {
    return 'encoded';
  }
}
-- use.ts --
namespace Codec {
  type String = string;
  export const text: String = String({});
}
`))
	if err != nil {
		t.Fatalf("parse fixture archive: %v", err)
	}
	root := rule_tester.Root{
		Dir: tspath.NormalizePath(archive.Materialize(t, "")),
		FS:  bundled.WrapFS(osvfs.FS()),
	}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoBaseToStringRule,
		[]rule_tester.ValidTestCase{
			{
				FileName: "use.ts",
				Code: `namespace Codec {
  type String = string;
  export const text: String = String({});
}`,
			},
			{
				FileName: "use.ts",
				Code: `namespace Codec {
  export const text = String({});
}`,
			},
		},
		nil,
	)
}
