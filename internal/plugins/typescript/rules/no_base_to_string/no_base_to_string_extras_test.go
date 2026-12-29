package no_base_to_string

// cspell:ignore Newable

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
			// Non-fast-returned primitive/keyword types (`unknown`, `bigint`, `symbol`, `object`)
			// retain full semantics across default options, checkUnknown, and ignoredTypeNames.
			{Code: "declare const u: unknown; declare const bi: bigint; declare const sym: symbol; String(u); String(bi); String(1n); String(sym); `${u}${bi}${1n}`; '' + u + bi;"},
			{Code: "declare const u: unknown; String(u);", Options: map[string]any{"checkUnknown": true, "ignoredTypeNames": []any{"unknown"}}},
			{Code: "declare const o: object; String(o);", Options: map[string]any{"ignoredTypeNames": []any{"object"}}},
			// Pre-classified simple-identifier ignoredTypeNames matches both alias symbols and type symbols.
			{Code: "type CustomObj = { a: number }; type CustomUnion = { a: number } | { b: string }; declare const c: CustomObj; declare const u: CustomUnion; String(c); String(u);", Options: map[string]any{"ignoredTypeNames": []any{"CustomObj", "CustomUnion"}}},
			{Code: "interface CustomBase { a: number } interface Sub extends CustomBase {} declare const s: Sub; class CustomClass { a = 1 } class SubClass extends CustomClass {} String(s); String(new SubClass());", Options: map[string]any{"ignoredTypeNames": []any{"CustomBase", "CustomClass"}}},
			// Default-exported classes/interfaces (`sym.Name() == "default"`) and assigned
			// anonymous class expressions (`sym.Name() == "\xFEclass"`) still match ignoredTypeNames
			// directly and through inheritance.
			{Code: "export default class Error { a = 1 }\nclass Sub extends Error {}\nString(new Error());\nString(new Sub());"},
			{Code: "export default class Custom { a = 1 }\nclass Sub extends Custom {}\nString(new Custom());\nString(new Sub());", Options: map[string]any{"ignoredTypeNames": []any{"Custom"}}},
			{Code: "export default interface Custom { a: number }\ninterface Sub extends Custom {}\ndeclare const c: Custom;\ndeclare const s: Sub;\nString(c);\nString(s);", Options: map[string]any{"ignoredTypeNames": []any{"Custom"}}},
			{Code: "export {};\nconst Error = class { a = 1 };\nclass Sub extends Error {}\nString(new Error());\nString(new Sub());"},
			{Code: "export {};\nconst Custom = class { a = 1 };\nclass Sub extends Custom {}\nString(new Custom());\nString(new Sub());", Options: map[string]any{"ignoredTypeNames": []any{"Custom"}}},
			// Non-string binary `+` fast path skips TypeToString without suppressing valid arithmetic.
			{Code: "declare const n: number; declare const u: number | undefined; declare const obj: { a: number }; n + 1; (u ?? 0) + 2; (obj as unknown as number) + 1;"},
			// Numeric enums not named "string" stay on the non-string binary `+` fast path.
			{Code: "enum Status { Ok = 1, Fail = 2 }\ndeclare const s: Status;\nconst one = Status.Ok;\n(one as unknown as number) + 1;\n(s as unknown as number) + 1;"},
			// Reduced unions containing an impossible intersection and an ignored type (e.g. Error)
			// must still match ignoredTypeNames under default options.
			{Code: "interface DiscA { kind: 'a'; x: number; }\ninterface DiscB { kind: 'b'; y: number; }\ndeclare const reducedError: (DiscA & DiscB) | Error;\n`${reducedError}`;\nString(reducedError);"},
			// Substitution types whose display name matches an ignored type (e.g. Error)
			// must still match ignoredTypeNames under default options.
			{Code: "interface Box { a: number; }\nfunction testSubError<Error>(box: Error extends Box ? { val: Error } : { val: Error }) {\n  return `${box.val}`;\n}"},
			// Circular type parameter constraints must not overflow the stack in isStringTypeName.
			{Code: `function format<T extends number | T>(value: T) { return value + ""; }`},
			{Code: `function format<T extends string | T>(value: T) { return value + ""; }`},
			{Code: `function format<T extends T | number>(value: T) { return value + ""; }`},
			{Code: `function format<T extends T>(value: T) { return value + ""; }`},
			{Code: `function format<T extends U | number, U extends T | number>(value: T) { return value + ""; }`},
			// Diamond type parameter constraints (T0..T18) must run in linear time via memoization.
			{Code: buildDiamondConstraintCase("number", "value + 1")},
			// Cyclic intersection diamonds (leaf-cycle and root-cycle at N=30) must stay O(N)
			// via epoch-tagged tentative-false memoization instead of exponential re-traversal.
			{Code: buildCyclicIntersectionDiamondCase(30, "T0")},
			{Code: buildCyclicIntersectionDiamondCase(30, "T30")},
			// Anonymous class named `string`: IsStringTypeName(leftType) matches "string",
			// so both `obj + ''` and `obj + suffix` inspect the RHS and do not report `obj`.
			{Code: "export {};\nconst string = class { x = 1 };\nconst obj = new string();\nconst suffix = '';\nobj + '';\nobj + suffix;"},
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
			// `object` (NonPrimitive) is NOT fast-returned as safe and must still report.
			{Code: "declare const o: object; String(o); `${o}`; '' + o; o + '';", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'o' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 33, EndLine: 1, EndColumn: 34},
				{MessageId: "baseToString", Message: "'o' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 40, EndLine: 1, EndColumn: 41},
				{MessageId: "baseToString", Message: "'o' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 50, EndLine: 1, EndColumn: 51},
				{MessageId: "baseToString", Message: "'o' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 53, EndLine: 1, EndColumn: 54},
			}},
			// `unknown` is NOT fast-returned as safe and still reports under checkUnknown: true.
			{Code: "declare const u: unknown; String(u); `${u}`; '' + u; u + '';", Options: map[string]any{"checkUnknown": true}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'u' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 34, EndLine: 1, EndColumn: 35},
				{MessageId: "baseToString", Message: "'u' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 41, EndLine: 1, EndColumn: 42},
				{MessageId: "baseToString", Message: "'u' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 51, EndLine: 1, EndColumn: 52},
				{MessageId: "baseToString", Message: "'u' may use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 54, EndLine: 1, EndColumn: 55},
			}},
			// String union / intersection on RHS or LHS of `+` still flags plain objects.
			{Code: "declare const s: 'a' | 'b'; declare const obj: { a: number }; s + obj; obj + s;", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'obj' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 67, EndLine: 1, EndColumn: 70},
				{MessageId: "baseToString", Message: "'obj' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 72, EndLine: 1, EndColumn: 75},
			}},
			// Non-ignored class hierarchy still reports when simple-identifier pre-filter misses.
			{Code: "class A { a = 1 } class B extends A {} String(new B());", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'new B()' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 47, EndLine: 1, EndColumn: 54},
			}},
			// Non-ignored default-exported and assigned anonymous classes still report.
			{Code: "export default class Other { a = 1 }\nString(new Other());", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'new Other()' will use Object's default stringification format ('[object Object]') when stringified.", Line: 2, Column: 8, EndLine: 2, EndColumn: 19},
			}},
			{Code: "export {};\nconst Other = class { a = 1 };\nString(new Other());", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'new Other()' will use Object's default stringification format ('[object Object]') when stringified.", Line: 3, Column: 8, EndLine: 3, EndColumn: 19},
			}},
			// Assigned anonymous / default-exported classes whose display name is "string"
			// still trigger binary `+` checks against the other operand.
			{Code: "export {};\nconst string = class { a = 1 };\nnew string() + {};", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 3, Column: 16, EndLine: 3, EndColumn: 18},
			}},
			{Code: "export {};\nconst string = class { x = 1 };\nconst obj = new string();\n'' + obj;", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'obj' will use Object's default stringification format ('[object Object]') when stringified.", Line: 4, Column: 6, EndLine: 4, EndColumn: 9},
			}},
			{Code: "export default class string { a = 1 }\nnew string() + {};", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 2, Column: 16, EndLine: 2, EndColumn: 18},
			}},
			// Reduced unions containing an impossible intersection and `string` (direct or via
			// generic constraint) still format as "string" and trigger binary `+` checks.
			{Code: "interface DiscA { kind: 'a'; x: number; }\ninterface DiscB { kind: 'b'; y: number; }\ndeclare const reducedStr: (DiscA & DiscB) | string;\nreducedStr + {};\nfunction f<T extends (DiscA & DiscB) | string>(v: T) { return v + {}; }", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 4, Column: 14, EndLine: 4, EndColumn: 16},
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 5, Column: 67, EndLine: 5, EndColumn: 69},
			}},
			// Single-member and multi-member numeric enums named `string` print as "string"
			// and must still trigger binary `+` checks.
			{Code: "enum string { A = 1 }\nconst v = string.A;\nv + {};", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 3, Column: 5, EndLine: 3, EndColumn: 7},
			}},
			{Code: "enum string { A = 1, B = 2 }\ndeclare const u: string.A | string.B;\nu + {};", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 3, Column: 5, EndLine: 3, EndColumn: 7},
			}},
			// Reduced unions with non-ignored object types and substitution types not matching
			// ignoredTypeNames must still report.
			{Code: "interface DiscA { kind: 'a'; x: number; }\ninterface DiscB { kind: 'b'; y: number; }\ndeclare const reducedPlain: (DiscA & DiscB) | { a: number };\nString(reducedPlain);", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'reducedPlain' will use Object's default stringification format ('[object Object]') when stringified.", Line: 4, Column: 8, EndLine: 4, EndColumn: 20},
			}},
			{Code: "interface Box { a: number; }\nfunction testSubOther<Other>(box: Other extends Box ? { val: Other } : { val: Other }) {\n  return `${box.val}`;\n}", Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'box.val' may use Object's default stringification format ('[object Object]') when stringified.", Line: 3, Column: 13, EndLine: 3, EndColumn: 20},
			}},
			// Circular intersection constraint with a concrete `string` constituent still reports `{}`.
			{Code: `function format<T extends U & string, U extends T>(value: T) { return value + {}; }`, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 79, EndLine: 1, EndColumn: 81},
			}},
			// String-constrained diamond (T0..T18) memoizes true results and still flags `{}`.
			{Code: buildDiamondConstraintCase("string", "value + {}"), Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 2, Column: 18, EndLine: 2, EndColumn: 20},
			}},
			// Epoch bump on cycle target flipping to true invalidates tentative-false entries:
			// evaluating M tentatively visits B (hitting visiting M -> tentative false), then M
			// resolves true via S and bumps the epoch so B re-evaluates to true in `M | B`.
			{Code: `function f<S extends string, M extends B & S, B extends M | S>(v: M | B) { return v + {}; }`, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "baseToString", Message: "'{}' will use Object's default stringification format ('[object Object]') when stringified.", Line: 1, Column: 87, EndLine: 1, EndColumn: 89},
			}},
		},
	)
}

func buildDiamondConstraintCase(baseType string, expr string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "function diamond<T0 extends %s, T1 extends %s", baseType, baseType)
	for i := 2; i <= 18; i++ {
		fmt.Fprintf(&sb, ", T%d extends T%d | T%d", i, i-1, i-2)
	}
	fmt.Fprintf(&sb, ">(value: T18) {\n  return %s;\n}", expr)
	return sb.String()
}

func buildCyclicIntersectionDiamondCase(n int, t0Target string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "function cyclicDiamond<T0 extends %s, T1 extends T0", t0Target)
	for i := 2; i <= n; i++ {
		fmt.Fprintf(&sb, ", T%d extends T%d & T%d", i, i-2, i-1)
	}
	fmt.Fprintf(&sb, ">(value: T%d) {\n  return value + 1;\n}", n)
	return sb.String()
}

func TestNoBaseToStringNoLibCustomPrimitives(t *testing.T) {
	t.Parallel()

	type diagPos struct {
		line int
		col  int
		id   string
		desc string
	}

	runNoLib := func(minimalDts string, useCode string, options []any) []diagPos {
		t.Helper()
		root := fixtures.GetRootDir()
		minimalPath := tspath.ResolvePath(root.Dir, "minimal.d.ts")
		usePath := tspath.ResolvePath(root.Dir, "use.ts")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
			minimalPath: minimalDts,
			usePath:     useCode,
		})
		host := hostfs.CreateCompilerHost(root.Dir, fs)
		compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(
			false,
			&core.CompilerOptions{
				Strict: core.TSTrue,
				NoLib:  core.TSTrue,
				Types:  []string{},
			},
			[]string{minimalPath, usePath},
			host,
		)
		if err != nil {
			t.Fatalf("create noLib program: %v", err)
		}
		sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(usePath))
		if sourceFile == nil {
			t.Fatal("missing use.ts source file")
		}
		var got []diagPos
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(compilerProgram),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             NoBaseToStringRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoBaseToStringRule.Run(ctx, options)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					lineIdx, colIdx := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
					got = append(got, diagPos{
						line: lineIdx + 1,
						col:  int(colIdx) + 1,
						id:   d.Message.Id,
						desc: d.Message.Description,
					})
				},
			},
		})
		return got
	}

	const minimalMissingToString = `
interface Object { toString(): string; }
interface Function {}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface Number {}
interface String {}
interface Boolean {}
interface RegExp {}
interface Array<T> {}
`
	const useCode = `declare const n: number;
n.toString();
const label = ` + "`${n}`" + `;
declare const s: string;
s.toString();
declare const b: boolean;
b.toString();
void [label];
`

	// When minimal.d.ts omits Number.toString and String.toString, both fall back
	// to Object.toString and must report, while Boolean remains exempted upstream.
	got := runNoLib(minimalMissingToString, useCode, nil)
	want := []diagPos{
		{line: 2, col: 1, id: "baseToString", desc: "'n' will use Object's default stringification format ('[object Object]') when stringified."},
		{line: 3, col: 18, id: "baseToString", desc: "'n' will use Object's default stringification format ('[object Object]') when stringified."},
		{line: 5, col: 1, id: "baseToString", desc: "'s' will use Object's default stringification format ('[object Object]') when stringified."},
	}
	if len(got) != len(want) {
		t.Fatalf("noLib default diagnostics = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("noLib default diagnostics[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	// ignoredTypeNames: ["number"] still suppresses `n` while reporting `s`.
	gotIgnored := runNoLib(minimalMissingToString, useCode, []any{map[string]any{"ignoredTypeNames": []any{"number"}}})
	wantIgnored := []diagPos{
		{line: 5, col: 1, id: "baseToString", desc: "'s' will use Object's default stringification format ('[object Object]') when stringified."},
	}
	if len(gotIgnored) != len(wantIgnored) || gotIgnored[0] != wantIgnored[0] {
		t.Fatalf("noLib ignoredTypeNames=number diagnostics = %+v, want %+v", gotIgnored, wantIgnored)
	}

	// When custom lib defines Number.toString and String.toString, primitives stay safe.
	const minimalWithToString = `
interface Object { toString(): string; }
interface Function {}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface Number { toString(): string; }
interface String { toString(): string; }
interface Boolean {}
interface RegExp {}
interface Array<T> {}
`
	if gotSafe := runNoLib(minimalWithToString, useCode, nil); len(gotSafe) != 0 {
		t.Fatalf("noLib with Number/String toString diagnostics = %+v, want none", gotSafe)
	}

	// Single-member numeric enum under noLib: Type_symbol is `OK`, while displayed
	// TypeToString is `"Status"`. Simple ignoredTypeNames must match `"Status"` just
	// like complex ignoredTypeNames, while multi-member `Status.OK` stays distinct.
	const singleEnumCode = `enum Status { OK = 1 }
declare const statusCode: Status;
statusCode.toString();
`
	if got := runNoLib(minimalMissingToString, singleEnumCode, []any{map[string]any{"ignoredTypeNames": []any{"Status"}}}); len(got) != 0 {
		t.Fatalf("noLib single-member enum ignored=[Status] = %+v, want none", got)
	}
	if got := runNoLib(minimalMissingToString, singleEnumCode, []any{map[string]any{"ignoredTypeNames": []any{"Status", "Other.Item"}}}); len(got) != 0 {
		t.Fatalf("noLib single-member enum ignored=[Status, Other.Item] = %+v, want none", got)
	}
	gotEmpty := runNoLib(minimalMissingToString, singleEnumCode, []any{map[string]any{"ignoredTypeNames": []any{}}})
	wantSingle := []diagPos{
		{line: 3, col: 1, id: "baseToString", desc: "'statusCode' will use Object's default stringification format ('[object Object]') when stringified."},
	}
	if len(gotEmpty) != len(wantSingle) || gotEmpty[0] != wantSingle[0] {
		t.Fatalf("noLib single-member enum ignored=[] = %+v, want %+v", gotEmpty, wantSingle)
	}

	const multiEnumMemberCode = `enum Status { OK = 1, Fail = 2 }
declare const statusMember: Status.OK;
declare const statusUnion: Status;
statusMember.toString();
statusUnion.toString();
`
	gotMulti := runNoLib(minimalMissingToString, multiEnumMemberCode, []any{map[string]any{"ignoredTypeNames": []any{"Status"}}})
	wantMulti := []diagPos{
		{line: 4, col: 1, id: "baseToString", desc: "'statusMember' will use Object's default stringification format ('[object Object]') when stringified."},
	}
	if len(gotMulti) != len(wantMulti) || gotMulti[0] != wantMulti[0] {
		t.Fatalf("noLib multi-member enum ignored=[Status] = %+v, want %+v", gotMulti, wantMulti)
	}

	// Synthetic unions of all members of an enum (plain, conditional, const enum,
	// and merged enum) have TypeFlagsUnion without outer TypeFlagsEnumLike/symbol,
	// yet TypeToString collapses them back to the enum name.
	const syntheticEnumUnionCode = `enum Multi { OK = 1, Fail = 2 }
const enum ConstMulti { OK = 1, Fail = 2 }
enum Merged { A = 1 }
enum Merged { B = 2 }
declare const cond: boolean;
declare const explicitUnion: Multi.OK | Multi.Fail;
const condUnion = cond ? Multi.OK : Multi.Fail;
const constUnion = cond ? ConstMulti.OK : ConstMulti.Fail;
const mergedUnion = cond ? Merged.A : Merged.B;
explicitUnion.toString();
condUnion.toString();
constUnion.toString();
mergedUnion.toString();
`
	if got := runNoLib(minimalMissingToString, syntheticEnumUnionCode, []any{map[string]any{"ignoredTypeNames": []any{"Multi", "ConstMulti", "Merged"}}}); len(got) != 0 {
		t.Fatalf("noLib synthetic enum unions ignored = %+v, want none", got)
	}
	if got := runNoLib(minimalMissingToString, syntheticEnumUnionCode, []any{map[string]any{"ignoredTypeNames": []any{}}}); len(got) != 4 {
		t.Fatalf("noLib synthetic enum unions unignored = %+v, want 4 diagnostics", got)
	}
}

func TestNoBaseToStringNoLibArrayWithoutNumberIndex(t *testing.T) {
	t.Parallel()

	runNoLib := func(minimalDts string, useCode string) []string {
		t.Helper()
		root := fixtures.GetRootDir()
		minimalPath := tspath.ResolvePath(root.Dir, "minimal.d.ts")
		usePath := tspath.ResolvePath(root.Dir, "use.ts")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
			minimalPath: minimalDts,
			usePath:     useCode,
		})
		host := hostfs.CreateCompilerHost(root.Dir, fs)
		compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(
			false,
			&core.CompilerOptions{
				Strict: core.TSTrue,
				NoLib:  core.TSTrue,
				Types:  []string{},
			},
			[]string{minimalPath, usePath},
			host,
		)
		if err != nil {
			t.Fatalf("create noLib program: %v", err)
		}
		sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(usePath))
		if sourceFile == nil {
			t.Fatal("missing use.ts source file")
		}
		var ids []string
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(compilerProgram),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             NoBaseToStringRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoBaseToStringRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					ids = append(ids, d.Message.Id)
				},
			},
		})
		return ids
	}

	const minimalArrayWithoutIndex = `
interface Object { toString(): string; toLocaleString(): string; }
interface Function {}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface Number { toString(): string; }
interface String { toString(): string; }
interface Boolean {}
interface RegExp {}
interface Array<T> { join(sep?: string): string; }
interface ReadonlyArray<T> { join(sep?: string): string; }
`
	const arrayUseCode = `
declare const arr: { a: number }[];
declare const readonlyArr: readonly { a: number }[];
const s1 = ` + "`${arr}`" + `;
const s2 = '' + arr;
const s3 = arr + '';
arr.toString();
arr.toLocaleString();
arr.join();
readonlyArr.toString();
readonlyArr.join();
void [s1, s2, s3];
`
	if got := runNoLib(minimalArrayWithoutIndex, arrayUseCode); len(got) != 0 {
		t.Fatalf("noLib Array without number index diagnostics = %v, want none", got)
	}

	const minimalZeroParamArray = `
interface Object { toString(): string; }
interface Function {}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface Number { toString(): string; }
interface String { toString(): string; }
interface Boolean {}
interface RegExp {}
interface Array { join(sep?: string): string; }
`
	const zeroParamUseCode = `
declare const arr: Array;
const s = ` + "`${arr}`" + `;
arr.join();
void s;
`
	// A 0-type-parameter `interface Array` is not a TypeReference, so
	// Checker_isArrayType is false: `${arr}` falls through to the Object.toString
	// check (reporting baseToString) while arr.join() degrades cleanly with no panic.
	if got := runNoLib(minimalZeroParamArray, zeroParamUseCode); len(got) != 1 || got[0] != "baseToString" {
		t.Fatalf("noLib zero-param Array diagnostics = %v, want [baseToString]", got)
	}

	// Sanity check: when Array<T> defines a numeric index signature under noLib,
	// arrays of plain objects still report both baseToString and baseArrayJoin.
	const minimalArrayWithIndex = `
interface Object { toString(): string; toLocaleString(): string; }
interface Function {}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface Number { toString(): string; }
interface String { toString(): string; }
interface Boolean {}
interface RegExp {}
interface Array<T> { [n: number]: T; join(sep?: string): string; }
`
	const withIndexUseCode = `
declare const arr: { a: number }[];
const s = ` + "`${arr}`" + `;
arr.join();
void s;
`
	gotWithIndex := runNoLib(minimalArrayWithIndex, withIndexUseCode)
	if len(gotWithIndex) != 2 || gotWithIndex[0] != "baseToString" || gotWithIndex[1] != "baseArrayJoin" {
		t.Fatalf("noLib Array with number index diagnostics = %v, want [baseToString baseArrayJoin]", gotWithIndex)
	}
}

func TestNoBaseToStringOptionsSchema(t *testing.T) {
	if err := ruleschema.Validate(NoBaseToStringRule.Schema, []any{map[string]any{"checkUnknown": true}}); err != nil {
		t.Fatalf("checkUnknown must be accepted: %v", err)
	}
	if err := ruleschema.Validate(NoBaseToStringRule.Schema, []any{map[string]any{"checkUnknown": false, "ignoredTypeNames": []any{"Custom"}}}); err != nil {
		t.Fatalf("checkUnknown and ignoredTypeNames must be accepted: %v", err)
	}
	if err := ruleschema.Validate(NoBaseToStringRule.Schema, []any{map[string]any{"checkUnknown": "yes"}}); err == nil {
		t.Fatal("non-boolean checkUnknown must be rejected")
	}
	if err := ruleschema.Validate(NoBaseToStringRule.Schema, []any{map[string]any{"unknownOption": true}}); err == nil {
		t.Fatal("unknown options must be rejected")
	}
}

func TestNoBaseToStringCrossFileNamespaceString(t *testing.T) {
	// A custom `String` function exported from a sibling namespace block in
	// another script file is not the built-in `String` constructor.
	archive := txtarfs.MustParseFile(t, "testdata/cross-file-namespace.txtar")
	useSource, err := archive.ReadFile("use.ts")
	if err != nil {
		t.Fatalf("read use.ts from fixture archive: %v", err)
	}
	root := rule_tester.Root{
		Dir: tspath.NormalizePath(archive.Materialize(t, "")),
		FS:  bundled.WrapFS(osvfs.FS()),
	}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoBaseToStringRule,
		[]rule_tester.ValidTestCase{
			{
				FileName: "use.ts",
				Code:     string(useSource),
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

func BenchmarkNoBaseToString(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
class Custom { toString() { return 'ok'; } }
export function exercise(n: number, s: string, flag: boolean, c: Custom): string {
  let out = '';
  let sum = 0;
`)
	for range 150 {
		sb.WriteString("  sum += n + 1; out += `${s}:${n}:${flag}:${c}`; out += String(c);\n")
	}
	sb.WriteString("  return out + sum;\n}\n")

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_base_to_string.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: sb.String()})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)},
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             NoBaseToStringRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoBaseToStringRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer:       rule.DiagnosticConsumer{Demand: rule.EditDemandNone, Report: func(rule.RuleDiagnostic) {}},
		}); err != nil {
			b.Fatal(err)
		}
	}
}
