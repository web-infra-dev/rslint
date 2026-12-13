package no_unused_vars

import (
	"reflect"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnusedVarsIgnorePatternMessages(t *testing.T) {
	options := map[string]interface{}{
		"args":                           "all",
		"argsIgnorePattern":              "^_",
		"caughtErrors":                   "all",
		"caughtErrorsIgnorePattern":      "^_",
		"destructuredArrayIgnorePattern": "^_",
		"varsIgnorePattern":              "^_",
	}
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		nil,
		[]rule_tester.InvalidTestCase{
			{
				Code:    `const value = 1;`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'value' is assigned a value but never used. Allowed unused vars must match /^_/u.",
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code:    `const value = 1;`,
				Options: map[string]interface{}{"varsIgnorePattern": "a/b"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   `'value' is assigned a value but never used. Allowed unused vars must match /a\/b/u.`,
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code:    `const value = 1;`,
				Options: map[string]interface{}{"varsIgnorePattern": `a\/b`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   `'value' is assigned a value but never used. Allowed unused vars must match /a\/b/u.`,
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code:    `const value = 1;`,
				Options: map[string]interface{}{"varsIgnorePattern": "a\nb"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   `'value' is assigned a value but never used. Allowed unused vars must match /a\nb/u.`,
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code:    `export function run(value: number) {}`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'value' is defined but never used. Allowed unused args must match /^_/u.",
					Line:      1,
					Column:    21,
				}},
			},
			{
				Code:    `try {} catch (error) {}`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'error' is defined but never used. Allowed unused caught errors must match /^_/u.",
					Line:      1,
					Column:    15,
				}},
			},
			{
				Code: `declare const source: { value?: number, nested?: { value?: number } };
export function objectParameter({ value }: { value?: number }) {}
export function defaultedObjectParameter({ value = 1 }: { value?: number }) {}
export function arrayParameter([value]: number[]) {}
export function defaultedArrayParameter([value = 1]: number[]) {}
export function defaultedParameter(value = 1) {}
export function defaultedPattern({ nested: { value } } = { nested: {} }) {}
export function nestedDefault({ nested: { value = 1 } }) {}
try { throw source; } catch ({ value }) {}
try { throw source; } catch ({ value = 1 }) {}`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Message: "'value' is defined but never used. Allowed unused args must match /^_/u.", Line: 2, Column: 35},
					{MessageId: "unusedVar", Message: "'value' is assigned a value but never used. Allowed unused args must match /^_/u.", Line: 3, Column: 44},
					{MessageId: "unusedVar", Message: "'value' is defined but never used. Allowed unused elements of array destructuring must match /^_/u.", Line: 4, Column: 33},
					{MessageId: "unusedVar", Message: "'value' is assigned a value but never used. Allowed unused args must match /^_/u.", Line: 5, Column: 42},
					{MessageId: "unusedVar", Message: "'value' is assigned a value but never used. Allowed unused args must match /^_/u.", Line: 6, Column: 36},
					{MessageId: "unusedVar", Message: "'value' is assigned a value but never used. Allowed unused args must match /^_/u.", Line: 7, Column: 46},
					{MessageId: "unusedVar", Message: "'value' is assigned a value but never used. Allowed unused args must match /^_/u.", Line: 8, Column: 43},
					{MessageId: "unusedVar", Message: "'value' is defined but never used. Allowed unused caught errors must match /^_/u.", Line: 9, Column: 32},
					{MessageId: "unusedVar", Message: "'value' is assigned a value but never used. Allowed unused caught errors must match /^_/u.", Line: 10, Column: 32},
				},
			},
			{
				Code:    `const [value] = [1];`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'value' is assigned a value but never used. Allowed unused elements of array destructuring must match /^_/u.",
					Line:      1,
					Column:    8,
				}},
			},
			{
				Code:    `const [value = 1] = [];`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'value' is assigned a value but never used. Allowed unused vars must match /^_/u.",
					Line:      1,
					Column:    8,
				}},
			},
			{
				Code:    `const value = 1; export type Value = typeof value;`,
				Options: options,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedOnlyAsType",
					Message:   "'value' is assigned a value but only used as a type. Allowed unused vars must match /^_/u.",
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code:    `const _value = 1; console.log(_value);`,
				Options: map[string]interface{}{"varsIgnorePattern": "^_", "reportUsedIgnorePattern": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedIgnoredVar",
					Message:   "'_value' is marked as ignored but is used. Used vars must not match /^_/u.",
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code:    `const [_value] = [1]; console.log(_value);`,
				Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_", "varsIgnorePattern": "^_", "reportUsedIgnorePattern": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedIgnoredVar",
					Message:   "'_value' is marked as ignored but is used. Used elements of array destructuring must not match /^_/u.",
					Line:      1,
					Column:    8,
				}},
			},
		},
	)
}

func TestNoUnusedVarsMessageData(t *testing.T) {
	tests := []struct {
		name    string
		message rule.RuleMessage
		want    map[string]string
	}{
		{
			name:    "unused",
			message: buildUnusedVarMessage("value", true, ". Allowed unused vars must match /^_/u"),
			want: map[string]string{
				"varName":    "value",
				"action":     "assigned a value",
				"additional": ". Allowed unused vars must match /^_/u",
			},
		},
		{
			name:    "used only as type",
			message: buildUsedOnlyAsTypeMessage("value", false, ""),
			want: map[string]string{
				"varName":    "value",
				"action":     "defined",
				"additional": "",
			},
		},
		{
			name:    "used ignored",
			message: buildUsedIgnoredVarMessage("_value", ". Used vars must not match /^_/u"),
			want: map[string]string{
				"varName":    "_value",
				"additional": ". Used vars must not match /^_/u",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if !reflect.DeepEqual(test.message.Data, test.want) {
				t.Fatalf("message data = %#v, want %#v", test.message.Data, test.want)
			}
		})
	}
}

func TestNoUnusedVarsIgnorePatternMessageEscaping(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{name: "slash", source: "a/b", want: `. Allowed unused vars must match /a\/b/u`},
		{name: "escaped slash", source: `a\/b`, want: `. Allowed unused vars must match /a\/b/u`},
		{name: "even backslashes before slash", source: `a\\/b`, want: `. Allowed unused vars must match /a\\\/b/u`},
		{name: "line feed", source: "a\nb", want: `. Allowed unused vars must match /a\nb/u`},
		{name: "carriage return", source: "a\rb", want: `. Allowed unused vars must match /a\rb/u`},
		{name: "line separator", source: "a\u2028b", want: `. Allowed unused vars must match /a\u2028b/u`},
		{name: "paragraph separator", source: "a\u2029b", want: `. Allowed unused vars must match /a\u2029b/u`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ignorePatternMessage("vars", test.source, false); got != test.want {
				t.Fatalf("message = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNoUnusedVarsFunctionTypeSignatureParameterReferences(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `const functionTypeParameter = 'key';
export type FunctionType = (value: typeof functionTypeParameter) => void;

const constructorTypeParameter = 'key';
export type ConstructorType = new (value: typeof constructorTypeParameter) => object;

const callSignatureParameter = 'key';
export interface CallSignature { (value: typeof callSignatureParameter): void; }

const constructSignatureParameter = 'key';
export interface ConstructSignature { new (value: typeof constructSignatureParameter): object; }

const methodSignatureParameter = 'key';
export interface MethodSignature { method(value: typeof methodSignatureParameter): void; }

const declaredFunctionParameter = 'key';
declare function declaredFunction(value: typeof declaredFunctionParameter): void;
export { declaredFunction };`,
			},
			{
				Code: `const MOBILE_AUTH_FACE_NOT_SUPPORT_TIP_KEY = 'mobile_auth_face_not_support_tip';
export const getMobileAuthFaceNotSupportTip = (
  t: (key: typeof MOBILE_AUTH_FACE_NOT_SUPPORT_TIP_KEY) => string,
) => t('mobile_auth_face_not_support_tip');`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const functionTypeReturn = 'key';
export type FunctionType = () => typeof functionTypeReturn;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedOnlyAsType",
					Line:      1,
					Column:    7,
				}},
			},
			{
				Code: `const methodSignatureReturn = 'key';
export interface MethodSignature { method(): typeof methodSignatureReturn; }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedOnlyAsType",
					Line:      1,
					Column:    7,
				}},
			},
		},
	)
}

func TestNoUnusedVarsSignatureTypeParameters(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{Code: `export type Result<T> = T extends (...args: infer _Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (...args: infer Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (value: infer Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (value?: infer Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (...args: [infer Args]) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (value: Array<infer Args>) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (...args: infer Args extends unknown[]) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends new (...args: infer Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends abstract new (...args: infer Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends { (...args: infer Args): infer R } ? R : never;`},
			{Code: `export type Result<T> = T extends { new (...args: infer Args): infer R } ? R : never;`},
			{Code: `export type Result<T> = T extends { method(...args: infer Args): infer R } ? R : never;`},
			// The whole parameter is visited, including nested signatures and their returns.
			{Code: `export type Result<T> = T extends (callback: () => infer Args) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (callback: (value: infer Args) => void) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (value: { property: infer Args }) => infer R ? R : never;`},
			{Code: `export type Result<T> = T extends (value: (unknown extends infer Args ? unknown : never)) => infer R ? R : never;`},
			// Repeated inferences share a binding, even when its first declaration is a return.
			{Code: `export type Result<T> = T extends { (): infer Args; (...args: infer Args): infer R } ? R : never;`},
			{Code: `export type Result<T> = T extends (one: infer Args, two: infer Args) => infer R ? R : never;`},
			{Code: `export type Result = (callback: <Unused>() => void) => void;`},
			{Code: `export declare function run<T>(value: T extends infer U ? unknown : never): void;`},
			{Code: `export abstract class A<T> { abstract run(value: T extends infer U ? unknown : never): void; }`},
			{Code: `export class A<T> { run(value: T extends infer U ? unknown : never): void; run(value: unknown): void { console.log(value); } }`},
			{Code: `export class A<T> { constructor(value: T extends infer U ? unknown : never); constructor(value: unknown) { console.log(value); } }`},
			{Code: `export class A<T> { set value(value: T extends infer U ? unknown : never) {} }`},
			{Code: `export type Result<T> = (value: { [key: string]: T extends infer U ? unknown : never }) => void;`},
			{Code: `export type Result<T> = ({ value }: { value: T extends infer U ? unknown : never }) => void;`},
			{Code: `export type Result<T> = (value: T extends infer U ? unknown : never) => value is never;`},
			// Upstream also visits names that are not TypeScript references.
			{Code: `export type Result<T> = T extends (arg: { U: unknown }) => infer U ? true : false;`},
			{Code: `export type Result<T> = T extends (...arg: [U: unknown]) => infer U ? true : false;`},
			{Code: `export type Result<U> = (arg: { U: unknown }) => void;`},
			{Code: `export type Result<U> = (...arg: [U: unknown]) => void;`},
			{Code: `export type Result<T> = T extends (arg: { [K in string]: infer U }) => void ? true : false;`},
			{Code: `export type Result<T> = T extends (arg: (unknown extends string ? never : infer U)) => void ? true : false;`},
			{Code: `export type Result<T> = T extends (arg: (unknown extends infer U ? U : never)) => void ? true : false;`},
			{Code: `export type Result<T> = T extends (arg: { [U: string]: infer U }) => void ? true : false;`},
			{Code: `export type Result<T> = T extends { (): infer U; <U>(arg: infer U): void; (arg: infer U): void } ? true : false;`},
			{Code: `export type Result<T> = (arg: <U extends T>() => void) => void;`},
			{Code: `export type Result<T> = (arg: () => (T extends infer U ? unknown : never)) => void;`},
			{Code: `export function run<T>(): (arg: T extends infer U ? unknown : never) => void { return () => {}; }`},
			{Code: `const value = 1; export abstract class A { abstract run(arg: typeof value): void; }`},
			{Code: `const value = 1; export class A { constructor(arg: typeof value); constructor(arg: number) { console.log(arg); } }`},
			{Code: `const value = 1; export class A { set value(arg: typeof value) {} }`},
			{Code: `const value = 1; export type Result = (arg: { [key: string]: typeof value }) => void;`},
			{
				Code: `export interface Used<T> { consume(value: T): T; }
export type Result<T> = T extends (...args: infer Args) => infer R ? R : never;
export type PropertyName<U> = (value: { U: unknown }) => void;`,
			},
			{
				Code:    `export type Result<T> = T extends (...args: infer _Args) => infer R ? R : never;`,
				Options: map[string]interface{}{"argsIgnorePattern": "^_", "reportUsedIgnorePattern": true},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `export type Result<T> = T extends (...args: infer Args) => infer R ? Args : never;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 66}},
			},
			{
				Code:   `export type Result<T> = T extends Array<infer U> ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 47}},
			},
			{
				Code:   `export type Result<T> = T extends [infer U] ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 42}},
			},
			{
				Code:   `export type Result<T> = T extends { value: infer U } ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 50}},
			},
			{
				Code:   `export type Result<T> = T extends { [key: string]: infer U } ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 58}},
			},
			{
				Code:   `const _Unused = 1; export {};`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 7}},
			},
			{
				Code:   `export type Result = <Unused>() => void;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 23}},
			},
			// A declaration in one scope must not mark a same-named binding in another.
			{
				Code:   `export type Result<Unused> = (callback: <Unused>() => void) => void;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 20}},
			},
			{
				Code:   `export type Result<T, Args> = T extends (...args: infer Args) => infer R ? R : never;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 23}},
			},
			{
				Code:   `export type Result<T> = [T extends (...args: infer U) => infer R ? R : never, T extends Array<infer U> ? true : false];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 101}},
			},
			{
				Code:   `export type Result<T> = T extends (arg: <U>(x: U) => infer U) => infer R ? R : never;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 60}},
			},
			{
				Code:   `export declare function run<T>(value: T): T extends infer U ? unknown : never;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 59}},
			},
			{
				Code:   `export function run<T>(value: T extends infer U ? unknown : never): void { console.log(value); }`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 47}},
			},
			{
				Code:   `export type Result<T> = T extends <U>(arg: infer U) => void ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 50}},
			},
			{
				Code:   `export type Result<T> = T extends (U: infer U) => void ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 45}},
			},
			{
				Code:   `export type Result<T> = T extends (...Args: infer Args) => void ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 51}},
			},
			{
				Code:   `export type Result<T> = T extends (U: unknown) => infer U ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 57}},
			},
			{
				Code:   `export type Result<U> = () => { U: unknown };`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 20}},
			},
			{
				Code:   `export type Result<U> = () => [U: unknown];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 20}},
			},
			{
				Code:   `export type Result<T> = T extends { (): infer U; <U>(arg: infer U): void } ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 47}},
			},
			{
				Code:   `export type Result<T> = T extends (arg: { [U in string]: infer U }) => void ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 64}},
			},
			{
				Code:   `export type Result<T> = T extends (arg: { [U in string]: <U>() => infer U }) => void ? true : false;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 73}},
			},
			{
				Code:    `export type Result<U> = (arg: { U: unknown }) => void;`,
				Options: map[string]interface{}{"varsIgnorePattern": "^U$", "reportUsedIgnorePattern": true},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "usedIgnoredVar", Line: 1, Column: 20}},
			},
			{
				Code: `export interface Used<_T> { consume(value: _T): _T; }
export type Result<T> = T extends (...args: infer _Args) => infer R ? R : never;`,
				Options: map[string]interface{}{"varsIgnorePattern": "^_", "reportUsedIgnorePattern": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "usedIgnoredVar", Line: 1, Column: 23},
					{MessageId: "usedIgnoredVar", Line: 2, Column: 51},
				},
			},
			{
				Code: `export type Unused<T> = number;
export type Result<T> = T extends (...args: infer Args) => infer R ? R : never;
export type UnusedAgain<T> = number;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 20},
					{MessageId: "unusedVar", Line: 3, Column: 25},
				},
			},
			{
				Code:    `export type Result<T> = T extends (arg: { [U in string]: infer U }) => void ? true : false;`,
				Options: map[string]interface{}{"varsIgnorePattern": "^U$", "reportUsedIgnorePattern": true},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "usedIgnoredVar", Line: 1, Column: 44}},
			},
			{
				Code:    `export type Result<T> = T extends (arg: { [U in string]: <U>() => infer U }) => void ? true : false;`,
				Options: map[string]interface{}{"varsIgnorePattern": "^U$", "reportUsedIgnorePattern": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "usedIgnoredVar", Line: 1, Column: 44},
					{MessageId: "usedIgnoredVar", Line: 1, Column: 59},
				},
			},
			{
				Code:    `export type Result<T> = T extends (...args: infer _Args) => infer R ? R : never;`,
				Options: map[string]interface{}{"varsIgnorePattern": "^_", "reportUsedIgnorePattern": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "usedIgnoredVar",
					Message:   "'_Args' is marked as ignored but is used. Used vars must not match /^_/u.",
					Line:      1,
					Column:    51,
				}},
			},
		},
	)
}

func TestNoUnusedVarsReportsWriteFromDeclarationScope(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{{
			Code: `// eslint-disable-next-line test
let pendingShareInfo: unknown;
export function update(value: unknown) {
  pendingShareInfo = value;
}`,
		}},
		[]rule_tester.InvalidTestCase{
			{
				Code: `let pendingShareInfo: unknown;
export function update(value: unknown) {
  pendingShareInfo = value;
}`,
				Options: map[string]interface{}{"varsIgnorePattern": "^_"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Message:   "'pendingShareInfo' is assigned a value but never used. Allowed unused vars must match /^_/u.",
					Line:      1,
					Column:    5,
				}},
			},
			{
				Code: `let pendingShareInfo: unknown;
export function update(value: unknown) {
  // eslint-disable-next-line test
  pendingShareInfo = value;
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    5,
				}},
			},
			{
				Code: `let pendingShareInfo: unknown;
pendingShareInfo = "same scope";
export function update(value: unknown) {
  pendingShareInfo = value;
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      2,
					Column:    1,
				}},
			},
		},
	)
}

func TestNoUnusedVarsIgnoresJSDocCommentSyntax(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.allow-js.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			// Exact repro from REPRO.md: parenthesized extends expression prevents tsgo
			// from attaching @extends type arguments, leaving reparsed @template T unreferenced.
			{
				FileName: "repro.js",
				Code: `/**
 * @template T
 * @extends {Set<T>}
 */
export class C extends (Set) {}`,
			},
			// Control variants: unparenthesized extends and no extends clause.
			{
				FileName: "repro-unparenthesized.js",
				Code: `/**
 * @template T
 * @extends {Set<T>}
 */
export class C extends Set {}`,
			},
			{
				FileName: "repro-no-extends.js",
				Code: `/**
 * @template T
 */
export class C {}`,
			},
			// @template on function, arrow, class expression, class method, constructor, getter, and overload.
			{
				FileName: "templates-everywhere.js",
				Code: `/** @template T */
export function fn() {}

/** @template T */
export const arrow = () => {};

/** @template T */
export const Cls = class {};

export class Methods {
  /** @template T */
  constructor() {}
  /** @template T */
  m() {}
  /** @template T */
  get x() { return 1; }
  /** @template T */
  prop = () => {};
}

/**
 * @overload
 * @template T
 * @param {T} x
 * @returns {T}
 */
export function overloaded(x) { return x; }

export function host() {
  /** @template T */
  return () => {};
}`,
			},
			// Dotted @typedef (reparsed as ModuleDeclaration) and @import do not bind scope variables.
			{
				FileName: "typedef-and-import.js",
				Code: `/** @typedef {number} Dotted.Alias */
/** @import { Imported } from "./mod" */
export function f() {
  /** @typedef {number} Nested.Alias */
  return [
    /** @typedef {number} ArrayDotted.Alias */
    1,
  ];
}`,
			},
			// Reparsed @this parameter and JSDoc callback parameter names must not trigger reportUsedIgnorePattern.
			{
				FileName: "this-and-callback-param.js",
				Options: map[string]interface{}{
					"argsIgnorePattern":       "^(this|_)",
					"reportUsedIgnorePattern": true,
				},
				Code: `/**
 * @this {any}
 * @param {(_x: number) => void} cb
 */
export function f(cb) { return cb; }`,
			},
			// JSDoc casts in destructuring, rest siblings, for-in single-return, storable function, and export default.
			{
				FileName: "cast-array-destructure.js",
				Options:  map[string]interface{}{"destructuredArrayIgnorePattern": "^a"},
				Code: `let a;
([/** @type {any} */ (a)] = [1]);`,
			},
			{
				FileName: "cast-outer-array-destructure.js",
				Options:  map[string]interface{}{"destructuredArrayIgnorePattern": "^a"},
				Code: `let a;
(/** @type {any} */ ([a]) = [1]);`,
			},
			{
				FileName: "cast-object-rest.js",
				Options:  map[string]interface{}{"ignoreRestSiblings": true},
				Code: `let a, b, rest;
({ a: /** @type {any} */ (a), /** @satisfies {any} */ b: b, ...rest } = obj);
export { rest };`,
			},
			{
				FileName: "cast-for-in.js",
				Code: `let k;
for (/** @type {any} */ (k) in obj) return;`,
			},
			{
				FileName: "cast-storable-fn.js",
				Code: `let a = 1;
a = foo(/** @type {any} */ (function() { return a; }));`,
			},
			{
				FileName: "satisfies-export-default.js",
				Code: `const val = 1;
/** @satisfies {any} */
export default val;`,
			},
			// Ordinary array expressions nested inside a destructuring target's member
			// expression (call argument, element access) are reads, not array patterns.
			{
				FileName: "cast-array-in-call-arg-destructure.js",
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^_",
					"reportUsedIgnorePattern":        true,
				},
				Code: `const _key = 'id';
[lookup([/** @type {string} */ (_key)]).value] = rows;`,
			},
			{
				FileName: "array-in-call-arg-and-index-destructure.js",
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^_",
					"reportUsedIgnorePattern":        true,
				},
				Code: `const _a = 'id', _b = 'k';
[lookup([_a]).value] = rows;
[obj[[_b]]] = rows;`,
			},
			// Source-authored TypeScript JSDoc types (?T, !T) must keep type references intact.
			{
				FileName: "source-authored-jsdoc-types.ts",
				Code: `type Foo = number;
type Bar = string;
export type Mixed = ?Foo | !Bar | *;`,
			},
		},
		[]rule_tester.InvalidTestCase{
			// Original rspack-plugin-ci AsyncEventIterator.js pattern: reports only unused args `data` and `err`, never `@template T`.
			{
				FileName: "AsyncEventIterator.js",
				Code: `/**
 * @template {unknown} T
 * @extends {AsyncIterableIterator<T>}
 * @extends {AsyncIterator<T>}
 */
export default class AsyncEventIterator {
  constructor() {
    /**
     * @member {(data: T) => any} resolve
     */
    this.resolve = (data) => {};
    /**
     * @member {(err: unknown) => any} reject
     */
    this.reject = (err) => {};
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 11, Column: 21},
					{MessageId: "unusedVar", Line: 15, Column: 20},
				},
			},
			// Imports referenced only in JSDoc tags or casts remain unused.
			{
				FileName: "jsdoc-type-ref.js",
				Code: `import { Foo } from "./foo";
/** @type {Foo} */
export const x = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @type {Foo} */
export const x = 1;`,
					}},
				}},
			},
			{
				FileName: "jsdoc-cast-ref.js",
				Code: `import { Foo } from "./foo";
const bar = 1;
export const x = /** @type {Foo} */ (bar);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `const bar = 1;
export const x = /** @type {Foo} */ (bar);`,
					}},
				}},
			},
			{
				FileName: "jsdoc-satisfies-ref.js",
				Code: `import { Foo } from "./foo";
/** @satisfies {Foo} */
export const x = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @satisfies {Foo} */
export const x = 1;`,
					}},
				}},
			},
			{
				FileName: "jsdoc-param-returns-this-template-ref.js",
				Code: `class A {}
class B {}
class C {}
class D {}
/**
 * @template {A} T
 * @this {B}
 * @param {C} x
 * @returns {D}
 */
export function f(x) { return x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 7},
					{MessageId: "unusedVar", Line: 2, Column: 7},
					{MessageId: "unusedVar", Line: 3, Column: 7},
					{MessageId: "unusedVar", Line: 4, Column: 7},
				},
			},
			{
				FileName: "jsdoc-overload-implements-prop-ref.js",
				Code: `class A {}
class B {}
class C {}
class D {}
/** @implements {A} */
export class Cls {
  /** @type {B} */
  prop = 1;
  /** @satisfies {C} */
  other = 2;
  /**
   * @overload
   * @param {D} x
   * @returns {D}
   */
  m(x) { return x; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 7},
					{MessageId: "unusedVar", Line: 2, Column: 7},
					{MessageId: "unusedVar", Line: 3, Column: 7},
					{MessageId: "unusedVar", Line: 4, Column: 7},
				},
			},
			{
				FileName: "jsdoc-fn-overload-typedef-callback-ref.js",
				Code: `class A {}
class B {}
class C {}
/** @typedef {A} Alias */
/**
 * @callback Cb
 * @param {B} x
 */
/**
 * @overload
 * @param {C} x
 * @returns {C}
 */
export function f(x) { return x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 7},
					{MessageId: "unusedVar", Line: 2, Column: 7},
					{MessageId: "unusedVar", Line: 3, Column: 7},
				},
			},
			{
				FileName: "jsdoc-setter-and-bin-assign-ref.js",
				Code: `class A {}
class B {}
class C {}
const y = 1;
export const obj = {
  /** @param {A} x */
  set foo(x) {},
  set bar(x = /** @type {B} */ (y)) {},
};
export class Cls {
  constructor() {
    /** @type {(x: C) => void} */
    this.fn = (x) => { return x; };
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 7},
					{MessageId: "unusedVar", Line: 2, Column: 7},
					{MessageId: "unusedVar", Line: 3, Column: 7},
				},
			},
			// Self-referencing functions wrapped in JSDoc @satisfies or @type casts remain unused.
			{
				FileName: "jsdoc-satisfies-self-fn.js",
				Code: `/** @satisfies {any} */
const f = () => { f(); };`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 2, Column: 7}},
			},
			{
				FileName: "jsdoc-type-self-fn.js",
				Code:     `const f = /** @type {any} */ (() => { f(); });`,
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 7}},
			},
			// Write-only, self-modifying, and unused-expression references through JSDoc casts.
			{
				FileName: "jsdoc-cast-assign.js",
				Code: `let a;
/** @satisfies {number} */ (a) = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 2, Column: 29}},
			},
			{
				FileName: "jsdoc-cast-double-assign.js",
				Code: `let a;
/** @type {any} */ (/** @type {number} */ (a)) = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 2, Column: 44}},
			},
			{
				FileName: "jsdoc-cast-lhs-rhs-self.js",
				Code: `let a = 1;
(/** @type {any} */ (a)) = a + 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 2, Column: 22}},
			},
			{
				FileName: "jsdoc-cast-compound-and-postfix.js",
				Code: `let a = 1, b = 1, c = 1, d = 1;
(/** @type {any} */ (a)) += 1;
(/** @type {any} */ (b))++;
/** @type {any} */ (c++);
(/** @type {any} */ (d++), 0);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 2, Column: 22},
					{MessageId: "unusedVar", Line: 3, Column: 22},
					{MessageId: "unusedVar", Line: 4, Column: 21},
					{MessageId: "unusedVar", Line: 5, Column: 22},
				},
			},
			{
				FileName: "jsdoc-cast-iife.js",
				Code: `let a = 1;
a = (/** @type {any} */ (function() { return a; }))();`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 2, Column: 1}},
			},
			// Direct nested array destructuring with a JSDoc cast still honors reportUsedIgnorePattern.
			{
				FileName: "jsdoc-cast-used-ignored-destructure.js",
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^_",
					"reportUsedIgnorePattern":        true,
				},
				Code: `let _key = 'id';
[[/** @type {string} */ (_key)]] = rows;
console.log(_key);`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "usedIgnoredVar", Line: 2, Column: 26}},
			},
			// With enableAutofixRemoval.imports, JS imports referenced by JSDoc keep the
			// diagnostic but withhold autofix (offering a suggestion) so `--fix` never breaks checkJs.
			{
				FileName: "jsdoc-autofix-withheld-param.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar",
					Line:      1,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `
/** @param {Model} item */
export function read(item) { return item.value; }`,
					}},
				}},
			},
			// Mixed import: JSDoc-referenced binding is withheld while truly unused sibling is autofixed.
			{
				FileName: "jsdoc-autofix-withheld-partial.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model, Unused } from './model.js';
/** @param {Model} item */
export function read(item) { return item.value; }`,
				Output: []string{`import { Model } from './model.js';
/** @param {Model} item */
export function read(item) { return item.value; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';
/** @param {Model} item */
export function read(item) { return item.value; }`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    17,
					},
				},
			},
			// Namespace, @extends on parenthesized base, @satisfies, @see, and {@link} all withhold autofix.
			{
				FileName: "jsdoc-autofix-withheld-tags.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import * as Models from './model.js';
import { Base } from './base.js';
import { LinkTarget } from './link.js';
/**
 * @template T
 * @extends {Base<T>}
 * @see {LinkTarget}
 */
export class C extends (Set) {
  /** @param {Models.Item} x */
  m(x) { return x; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    13,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output: `import { Base } from './base.js';
import { LinkTarget } from './link.js';
/**
 * @template T
 * @extends {Base<T>}
 * @see {LinkTarget}
 */
export class C extends (Set) {
  /** @param {Models.Item} x */
  m(x) { return x; }
}`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      2,
						Column:    10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output: `import * as Models from './model.js';
import { LinkTarget } from './link.js';
/**
 * @template T
 * @extends {Base<T>}
 * @see {LinkTarget}
 */
export class C extends (Set) {
  /** @param {Models.Item} x */
  m(x) { return x; }
}`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      3,
						Column:    10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedImportDeclaration",
							Output: `import * as Models from './model.js';
import { Base } from './base.js';
/**
 * @template T
 * @extends {Base<T>}
 * @see {LinkTarget}
 */
export class C extends (Set) {
  /** @param {Models.Item} x */
  m(x) { return x; }
}`,
						}},
					},
				},
			},
			// Default options (suggestions only): a JSDoc-referenced sibling must
			// stay out of `removals` so applying the suggestion on `Unused` keeps
			// `Model` intact for checkJs.
			{
				FileName: "jsdoc-suggestion-mixed-import.js",
				Code: `import { Model, Unused } from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Model } from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
						}},
					},
				},
			},
			{
				FileName: "jsdoc-suggestion-default-and-named.js",
				Code: `import Model, { Unused } from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    8,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import  { Unused } from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
						}},
					},
					{
						MessageId: "unusedVar",
						Line:      1,
						Column:    17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import Model from './model.js';

/** @param {Model} item */
export function read(item) { return item.value; }`,
						}},
					},
				},
			},
			// Local @template, enclosing class @template, nested class, nested
			// @typedef, and parameter-shadowed `typeof` do NOT resolve to the
			// top-level import, so enableAutofixRemoval.imports still autofixes.
			{
				FileName: "jsdoc-autofix-shadowed-template.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';

/**
 * @template Model
 * @param {Model} x
 */
export function identity(x) { return x; }`,
				Output: []string{`
/**
 * @template Model
 * @param {Model} x
 */
export function identity(x) { return x; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 10}},
			},
			{
				FileName: "jsdoc-autofix-shadowed-class-and-typedef.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { ClassParam, LocalClass, LocalTypedef, ValueParam } from './model.js';

/** @template ClassParam */
export class Box {
  /** @param {ClassParam} x */
  set(x) { return x; }
}

export function outer(ValueParam) {
  class LocalClass {}
  /** @typedef {{ id: number }} LocalTypedef */
  /**
   * @param {LocalClass} a
   * @param {LocalTypedef} b
   * @param {typeof ValueParam} c
   */
  function inner(a, b, c) { return [a, b, c]; }
  return [ValueParam, LocalClass, inner];
}`,
				Output: []string{`
/** @template ClassParam */
export class Box {
  /** @param {ClassParam} x */
  set(x) { return x; }
}

export function outer(ValueParam) {
  class LocalClass {}
  /** @typedef {{ id: number }} LocalTypedef */
  /**
   * @param {LocalClass} a
   * @param {LocalTypedef} b
   * @param {typeof ValueParam} c
   */
  function inner(a, b, c) { return [a, b, c]; }
  return [ValueParam, LocalClass, inner];
}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 10},
					{MessageId: "unusedVar", Line: 1, Column: 22},
					{MessageId: "unusedVar", Line: 1, Column: 34},
					{MessageId: "unusedVar", Line: 1, Column: 48},
				},
			},
			// Unshadowed JSDoc references still withhold autofix: sibling function
			// after a @template function, @template constraint, @overload not
			// leaking to implementation, value-only parameter vs type reference,
			// and parenthesized @type cast.
			{
				FileName: "jsdoc-autofix-unshadowed-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { AfterTemplate, Constraint, ImplParam, ValueOnly, CastTarget } from './model.js';

/**
 * @template AfterTemplate
 * @param {AfterTemplate} x
 */
export function shadowed(x) { return x; }
/** @param {AfterTemplate} y */
export function unshadowed(y) { return y; }

/**
 * @template {Constraint} T
 * @param {T} x
 */
export function constrained(x) { return x; }

/**
 * @overload
 * @template ImplParam
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
/**
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
export function overloaded(x) { return x; }

/** @param {ValueOnly} ValueOnly */
export function sameNameParam(ValueOnly) {
  return /** @type {CastTarget} */ (ValueOnly);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Constraint, ImplParam, ValueOnly, CastTarget } from './model.js';

/**
 * @template AfterTemplate
 * @param {AfterTemplate} x
 */
export function shadowed(x) { return x; }
/** @param {AfterTemplate} y */
export function unshadowed(y) { return y; }

/**
 * @template {Constraint} T
 * @param {T} x
 */
export function constrained(x) { return x; }

/**
 * @overload
 * @template ImplParam
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
/**
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
export function overloaded(x) { return x; }

/** @param {ValueOnly} ValueOnly */
export function sameNameParam(ValueOnly) {
  return /** @type {CastTarget} */ (ValueOnly);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 25,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { AfterTemplate, ImplParam, ValueOnly, CastTarget } from './model.js';

/**
 * @template AfterTemplate
 * @param {AfterTemplate} x
 */
export function shadowed(x) { return x; }
/** @param {AfterTemplate} y */
export function unshadowed(y) { return y; }

/**
 * @template {Constraint} T
 * @param {T} x
 */
export function constrained(x) { return x; }

/**
 * @overload
 * @template ImplParam
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
/**
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
export function overloaded(x) { return x; }

/** @param {ValueOnly} ValueOnly */
export function sameNameParam(ValueOnly) {
  return /** @type {CastTarget} */ (ValueOnly);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 37,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { AfterTemplate, Constraint, ValueOnly, CastTarget } from './model.js';

/**
 * @template AfterTemplate
 * @param {AfterTemplate} x
 */
export function shadowed(x) { return x; }
/** @param {AfterTemplate} y */
export function unshadowed(y) { return y; }

/**
 * @template {Constraint} T
 * @param {T} x
 */
export function constrained(x) { return x; }

/**
 * @overload
 * @template ImplParam
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
/**
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
export function overloaded(x) { return x; }

/** @param {ValueOnly} ValueOnly */
export function sameNameParam(ValueOnly) {
  return /** @type {CastTarget} */ (ValueOnly);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 48,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { AfterTemplate, Constraint, ImplParam, CastTarget } from './model.js';

/**
 * @template AfterTemplate
 * @param {AfterTemplate} x
 */
export function shadowed(x) { return x; }
/** @param {AfterTemplate} y */
export function unshadowed(y) { return y; }

/**
 * @template {Constraint} T
 * @param {T} x
 */
export function constrained(x) { return x; }

/**
 * @overload
 * @template ImplParam
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
/**
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
export function overloaded(x) { return x; }

/** @param {ValueOnly} ValueOnly */
export function sameNameParam(ValueOnly) {
  return /** @type {CastTarget} */ (ValueOnly);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 59,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { AfterTemplate, Constraint, ImplParam, ValueOnly } from './model.js';

/**
 * @template AfterTemplate
 * @param {AfterTemplate} x
 */
export function shadowed(x) { return x; }
/** @param {AfterTemplate} y */
export function unshadowed(y) { return y; }

/**
 * @template {Constraint} T
 * @param {T} x
 */
export function constrained(x) { return x; }

/**
 * @overload
 * @template ImplParam
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
/**
 * @param {ImplParam} x
 * @returns {ImplParam}
 */
export function overloaded(x) { return x; }

/** @param {ValueOnly} ValueOnly */
export function sameNameParam(ValueOnly) {
  return /** @type {CastTarget} */ (ValueOnly);
}`,
						}},
					},
				},
			},
			// Switch discriminant runs outside the case block scope: a `class Model`
			// inside a case must not hide the imported `Model` referenced in the
			// switch expression (under both autofix and default sibling suggestion).
			{
				FileName: "jsdoc-switch-discriminant-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
export function pick(value) {
  switch ((/** @type {Model} */ (value)).value) {
    case 0:
      class Model {}
      return new Model();
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `export function pick(value) {
  switch ((/** @type {Model} */ (value)).value) {
    case 0:
      class Model {}
      return new Model();
  }
}`,
					}},
				}},
			},
			{
				FileName: "jsdoc-switch-discriminant-suggestion-mixed.js",
				Code: `import { Model, Unused } from './model.js';
export function pick(value) {
  switch ((/** @type {Model} */ (value)).value) {
    case 0:
      class Model {}
      return new Model();
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';
export function pick(value) {
  switch ((/** @type {Model} */ (value)).value) {
    case 0:
      class Model {}
      return new Model();
  }
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Model } from './model.js';
export function pick(value) {
  switch ((/** @type {Model} */ (value)).value) {
    case 0:
      class Model {}
      return new Model();
  }
}`,
						}},
					},
				},
			},
			// A `@template` on a multi-declarator VariableStatement belongs only to
			// the first declarator, not subsequent declarators.
			{
				FileName: "jsdoc-multi-declarator-template-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
/** @template Model
 * @param {Model} x
 */
export const id = x => x,
  read = (/** @type {Model} */ x) => x.value;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @template Model
 * @param {Model} x
 */
export const id = x => x,
  read = (/** @type {Model} */ x) => x.value;`,
					}},
				}},
			},
			{
				FileName: "jsdoc-multi-declarator-template-suggestion-mixed.js",
				Code: `import { Model, Unused } from './model.js';
/** @template Model
 * @param {Model} x
 */
export const id = x => x,
  read = (/** @type {Model} */ x) => x.value;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';
/** @template Model
 * @param {Model} x
 */
export const id = x => x,
  read = (/** @type {Model} */ x) => x.value;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Model } from './model.js';
/** @template Model
 * @param {Model} x
 */
export const id = x => x,
  read = (/** @type {Model} */ x) => x.value;`,
						}},
					},
				},
			},
			// Inline generic type parameters, mapped types, conditional `infer`
			// (true branch), and inline value parameters (`typeof` / predicate)
			// inside JSDoc type expressions shadow top-level imports so autofix
			// still runs.
			{
				FileName: "jsdoc-autofix-inline-generics.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model, CtorT, SigT, MapT, InferT, ValP, PredP } from './model.js';
/** @type {<Model>(value: Model) => Model} */
export const identity = value => value;
/** @type {new <CtorT>(value: CtorT) => CtorT} */
export const ctor = null;
/** @type {{ <SigT>(x: SigT): SigT; map<MapT>(x: MapT): MapT }} */
export const obj = null;
/** @type {{ [MapT in 'a' | 'b']: MapT }} */
export const mapped = null;
/** @type {<T>(x: T) => T extends Promise<infer InferT> ? InferT : string} */
export const unwrap = null;
/** @type {(ValP: number) => typeof ValP} */
export const valRef = null;
/** @type {(PredP: unknown) => PredP is string} */
export const pred = null;`,
				Output: []string{`/** @type {<Model>(value: Model) => Model} */
export const identity = value => value;
/** @type {new <CtorT>(value: CtorT) => CtorT} */
export const ctor = null;
/** @type {{ <SigT>(x: SigT): SigT; map<MapT>(x: MapT): MapT }} */
export const obj = null;
/** @type {{ [MapT in 'a' | 'b']: MapT }} */
export const mapped = null;
/** @type {<T>(x: T) => T extends Promise<infer InferT> ? InferT : string} */
export const unwrap = null;
/** @type {(ValP: number) => typeof ValP} */
export const valRef = null;
/** @type {(PredP: unknown) => PredP is string} */
export const pred = null;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 10},
					{MessageId: "unusedVar", Line: 1, Column: 17},
					{MessageId: "unusedVar", Line: 1, Column: 24},
					{MessageId: "unusedVar", Line: 1, Column: 30},
					{MessageId: "unusedVar", Line: 1, Column: 36},
					{MessageId: "unusedVar", Line: 1, Column: 44},
					{MessageId: "unusedVar", Line: 1, Column: 50},
				},
			},
			// Unshadowed positions inside inline JSDoc type expressions (generic
			// constraints, mapped constraints, conditional false branches, value
			// parameters in type position) still withhold autofix.
			{
				FileName: "jsdoc-autofix-inline-generics-unshadowed-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { GenericBound, MappedBound, FalseBranch, ParamType } from './model.js';
/** @type {<T extends GenericBound>(x: T) => T} */
export const a = null;
/** @type {{ [K in keyof MappedBound]: K }} */
export const b = null;
/** @type {<T>(x: T) => T extends Promise<infer FalseBranch> ? string : FalseBranch} */
export const c = null;
/** @type {(ParamType: ParamType) => ParamType} */
export const d = null;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { MappedBound, FalseBranch, ParamType } from './model.js';
/** @type {<T extends GenericBound>(x: T) => T} */
export const a = null;
/** @type {{ [K in keyof MappedBound]: K }} */
export const b = null;
/** @type {<T>(x: T) => T extends Promise<infer FalseBranch> ? string : FalseBranch} */
export const c = null;
/** @type {(ParamType: ParamType) => ParamType} */
export const d = null;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 24,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { GenericBound, FalseBranch, ParamType } from './model.js';
/** @type {<T extends GenericBound>(x: T) => T} */
export const a = null;
/** @type {{ [K in keyof MappedBound]: K }} */
export const b = null;
/** @type {<T>(x: T) => T extends Promise<infer FalseBranch> ? string : FalseBranch} */
export const c = null;
/** @type {(ParamType: ParamType) => ParamType} */
export const d = null;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 37,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { GenericBound, MappedBound, ParamType } from './model.js';
/** @type {<T extends GenericBound>(x: T) => T} */
export const a = null;
/** @type {{ [K in keyof MappedBound]: K }} */
export const b = null;
/** @type {<T>(x: T) => T extends Promise<infer FalseBranch> ? string : FalseBranch} */
export const c = null;
/** @type {(ParamType: ParamType) => ParamType} */
export const d = null;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 50,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { GenericBound, MappedBound, FalseBranch } from './model.js';
/** @type {<T extends GenericBound>(x: T) => T} */
export const a = null;
/** @type {{ [K in keyof MappedBound]: K }} */
export const b = null;
/** @type {<T>(x: T) => T extends Promise<infer FalseBranch> ? string : FalseBranch} */
export const c = null;
/** @type {(ParamType: ParamType) => ParamType} */
export const d = null;`,
						}},
					},
				},
			},
			// A method's computed key runs in the enclosing class scope before the
			// method's own `@template` parameters bind, so `Model` in the key still
			// resolves to the imported binding (for both autofix and sibling suggestion).
			{
				FileName: "jsdoc-method-computed-key-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
const key = { value: 1 };
export class Registry {
  /** @template Model
   * @param {Model} input
   */
  [(/** @type {Model} */ (key)).value](input) { return input; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `const key = { value: 1 };
export class Registry {
  /** @template Model
   * @param {Model} input
   */
  [(/** @type {Model} */ (key)).value](input) { return input; }
}`,
					}},
				}},
			},
			{
				FileName: "jsdoc-method-computed-key-suggestion-mixed.js",
				Code: `import { Model, Unused } from './model.js';
const key = { value: 1 };
export class Registry {
  /** @template Model
   * @param {Model} input
   */
  [(/** @type {Model} */ (key)).value](input) { return input; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';
const key = { value: 1 };
export class Registry {
  /** @template Model
   * @param {Model} input
   */
  [(/** @type {Model} */ (key)).value](input) { return input; }
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Model } from './model.js';
const key = { value: 1 };
export class Registry {
  /** @template Model
   * @param {Model} input
   */
  [(/** @type {Model} */ (key)).value](input) { return input; }
}`,
						}},
					},
				},
			},
			// An `@overload` signature has its own parameter list separate from the
			// implementation's parameters, so `typeof Model` in the overload resolves
			// to the imported binding rather than the implementation parameter `Model`.
			{
				FileName: "jsdoc-overload-typeof-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
/** @overload
 * @param {typeof Model} value
 * @returns {number}
 */
/** @param {unknown} Model */
export function count(Model) { return Number(Boolean(Model)); }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @overload
 * @param {typeof Model} value
 * @returns {number}
 */
/** @param {unknown} Model */
export function count(Model) { return Number(Boolean(Model)); }`,
					}},
				}},
			},
			{
				FileName: "jsdoc-overload-typeof-suggestion-mixed.js",
				Code: `import { Model, Unused } from './model.js';
/** @overload
 * @param {typeof Model} value
 * @returns {number}
 */
/** @param {unknown} Model */
export function count(Model) { return Number(Boolean(Model)); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';
/** @overload
 * @param {typeof Model} value
 * @returns {number}
 */
/** @param {unknown} Model */
export function count(Model) { return Number(Boolean(Model)); }`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Model } from './model.js';
/** @overload
 * @param {typeof Model} value
 * @returns {number}
 */
/** @param {unknown} Model */
export function count(Model) { return Number(Boolean(Model)); }`,
						}},
					},
				},
			},
			// Arrow function `@returns` type guard names the arrow parameter, and
			// nested conditional `FalseType` inference binds in the outer conditional,
			// so both same-named unused imports are still autofixed.
			{
				FileName: "jsdoc-autofix-arrow-predicate-and-nested-infer.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { value, Model } from './model.js';
/** @returns {value is string} */
export const isString = value => typeof value === 'string';
/** @type {<T>(x: T) => T extends (T extends null ? never : infer Model) ? Model : never} */
export const unwrap = null;`,
				Output: []string{`/** @returns {value is string} */
export const isString = value => typeof value === 'string';
/** @type {<T>(x: T) => T extends (T extends null ? never : infer Model) ? Model : never} */
export const unwrap = null;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 1, Column: 10},
					{MessageId: "unusedVar", Line: 1, Column: 17},
				},
			},
			// Conditional `CheckType` is evaluated outside the conditional's own
			// `infer` bindings (`Model extends Promise<infer Model> ? ...`), so the
			// imported `Model` is still required by checkJs and withholds autofix.
			{
				FileName: "jsdoc-conditional-check-type-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
/** @type {Model extends Promise<infer Model> ? Model : number} */
export const x = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @type {Model extends Promise<infer Model> ? Model : number} */
export const x = 1;`,
					}},
				}},
			},
			// A same-named top-level `@typedef` merges with an ES import in the
			// global scope; `typeof Token` still requires the imported value binding
			// under checkJs (both autofix and mixed sibling suggestion).
			{
				FileName: "jsdoc-typedef-merged-value-import-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `/** @typedef {string} Token */
import { Token } from './model.js';
/** @type {typeof Token} */
export const example = 3;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 2, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @typedef {string} Token */
/** @type {typeof Token} */
export const example = 3;`,
					}},
				}},
			},
			{
				FileName: "jsdoc-typedef-merged-value-import-suggestion-mixed.js",
				Code: `/** @typedef {string} Token */
import { Token, Unused } from './model.js';
/** @type {typeof Token} */
export const example = 3;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 2, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `/** @typedef {string} Token */
import { Unused } from './model.js';
/** @type {typeof Token} */
export const example = 3;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 2, Column: 17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `/** @typedef {string} Token */
import { Token } from './model.js';
/** @type {typeof Token} */
export const example = 3;`,
						}},
					},
				},
			},
			// Function declaration `@type` (stored in `FullSignature`), `export default`
			// `@type`, and single-block `@typedef` + `@satisfies` all withhold autofix;
			// an inline generic `@type {<Model>(x: Model) => Model}` on a function
			// declaration still shadows and autofixes.
			{
				FileName: "jsdoc-full-signature-and-default-export-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { FnType, OuterTypeof, DefaultType, SatisfiesModel } from './model.js';
/** @type {(x: FnType) => FnType} */
export function identity(x) { return x; }
/** @type {(x: typeof OuterTypeof) => number} */
export function takeParam(OuterTypeof) { return Number(Boolean(OuterTypeof)); }
/**
 * @typedef {string} Label
 * @satisfies {SatisfiesModel}
 */
export const x = { value: 1 };
/** @type {DefaultType} */
export default 1;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { OuterTypeof, DefaultType, SatisfiesModel } from './model.js';
/** @type {(x: FnType) => FnType} */
export function identity(x) { return x; }
/** @type {(x: typeof OuterTypeof) => number} */
export function takeParam(OuterTypeof) { return Number(Boolean(OuterTypeof)); }
/**
 * @typedef {string} Label
 * @satisfies {SatisfiesModel}
 */
export const x = { value: 1 };
/** @type {DefaultType} */
export default 1;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 18,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { FnType, DefaultType, SatisfiesModel } from './model.js';
/** @type {(x: FnType) => FnType} */
export function identity(x) { return x; }
/** @type {(x: typeof OuterTypeof) => number} */
export function takeParam(OuterTypeof) { return Number(Boolean(OuterTypeof)); }
/**
 * @typedef {string} Label
 * @satisfies {SatisfiesModel}
 */
export const x = { value: 1 };
/** @type {DefaultType} */
export default 1;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 31,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { FnType, OuterTypeof, SatisfiesModel } from './model.js';
/** @type {(x: FnType) => FnType} */
export function identity(x) { return x; }
/** @type {(x: typeof OuterTypeof) => number} */
export function takeParam(OuterTypeof) { return Number(Boolean(OuterTypeof)); }
/**
 * @typedef {string} Label
 * @satisfies {SatisfiesModel}
 */
export const x = { value: 1 };
/** @type {DefaultType} */
export default 1;`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 44,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { FnType, OuterTypeof, DefaultType } from './model.js';
/** @type {(x: FnType) => FnType} */
export function identity(x) { return x; }
/** @type {(x: typeof OuterTypeof) => number} */
export function takeParam(OuterTypeof) { return Number(Boolean(OuterTypeof)); }
/**
 * @typedef {string} Label
 * @satisfies {SatisfiesModel}
 */
export const x = { value: 1 };
/** @type {DefaultType} */
export default 1;`,
						}},
					},
				},
			},
			// A same-named `@typedef` cannot supply a namespace for `Types.Model`,
			// so the namespace import is still required by tsgo's checkJs (TS2702).
			{
				FileName: "jsdoc-typedef-merged-namespace-import-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import * as Types from './model.js';
/** @typedef {string} Types */
/** @typedef {Types.Model} Row */
export const v = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unusedVar", Line: 1, Column: 13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output: `/** @typedef {string} Types */
/** @typedef {Types.Model} Row */
export const v = 1;`,
					}},
				}},
			},
			{
				FileName: "jsdoc-full-signature-inline-generic-autofixed.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
/** @type {<Model>(x: Model) => Model} */
export function identity(x) { return x; }`,
				Output: []string{`/** @type {<Model>(x: Model) => Model} */
export function identity(x) { return x; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 10}},
			},
			// `{@link}` inside `@param`, `@typedef`, `@callback`, and `@overload`
			// descriptions still requires the imported target for Go to Definition
			// (both autofix withholding and default sibling suggestion).
			{
				FileName: "jsdoc-link-in-tag-descriptions-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { ParamLink, TypedefLink, CallbackLink, OverloadLink } from './model.js';
/** @param {number} x See {@link ParamLink}. */
export function format(x) { return x; }
/** @typedef {number} Num See {@link TypedefLink}. */
/**
 * @callback Handler
 * @param {number} x See {@link CallbackLink}.
 * @returns {void}
 */
/**
 * @overload
 * @param {number} x See {@link OverloadLink}.
 * @returns {number}
 */
export function run(x) { return x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { TypedefLink, CallbackLink, OverloadLink } from './model.js';
/** @param {number} x See {@link ParamLink}. */
export function format(x) { return x; }
/** @typedef {number} Num See {@link TypedefLink}. */
/**
 * @callback Handler
 * @param {number} x See {@link CallbackLink}.
 * @returns {void}
 */
/**
 * @overload
 * @param {number} x See {@link OverloadLink}.
 * @returns {number}
 */
export function run(x) { return x; }`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 21,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { ParamLink, CallbackLink, OverloadLink } from './model.js';
/** @param {number} x See {@link ParamLink}. */
export function format(x) { return x; }
/** @typedef {number} Num See {@link TypedefLink}. */
/**
 * @callback Handler
 * @param {number} x See {@link CallbackLink}.
 * @returns {void}
 */
/**
 * @overload
 * @param {number} x See {@link OverloadLink}.
 * @returns {number}
 */
export function run(x) { return x; }`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 34,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { ParamLink, TypedefLink, OverloadLink } from './model.js';
/** @param {number} x See {@link ParamLink}. */
export function format(x) { return x; }
/** @typedef {number} Num See {@link TypedefLink}. */
/**
 * @callback Handler
 * @param {number} x See {@link CallbackLink}.
 * @returns {void}
 */
/**
 * @overload
 * @param {number} x See {@link OverloadLink}.
 * @returns {number}
 */
export function run(x) { return x; }`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 48,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { ParamLink, TypedefLink, CallbackLink } from './model.js';
/** @param {number} x See {@link ParamLink}. */
export function format(x) { return x; }
/** @typedef {number} Num See {@link TypedefLink}. */
/**
 * @callback Handler
 * @param {number} x See {@link CallbackLink}.
 * @returns {void}
 */
/**
 * @overload
 * @param {number} x See {@link OverloadLink}.
 * @returns {number}
 */
export function run(x) { return x; }`,
						}},
					},
				},
			},
			{
				FileName: "jsdoc-link-in-param-description-suggestion-mixed.js",
				Code: `import { Model, Unused } from './model.js';
/** @param {number} x See {@link Model}. */
export function format(x) { return x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Unused } from './model.js';
/** @param {number} x See {@link Model}. */
export function format(x) { return x; }`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 17,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { Model } from './model.js';
/** @param {number} x See {@link Model}. */
export function format(x) { return x; }`,
						}},
					},
				},
			},
			// `{@link}` at top of `@callback`/`@overload` (even when a `@param` shares
			// the name), on an individual `export { ... }` specifier, and on a `catch`
			// binding all preserve the imported target.
			{
				FileName: "jsdoc-link-callback-top-export-spec-and-catch-withheld.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { CallbackTop, OverloadTop, ExportSpecLink, CatchLink } from './model.js';
/**
 * See {@link CallbackTop}.
 * @callback Read
 * @param {number} CallbackTop
 * @returns {void}
 */
/**
 * See {@link OverloadTop}.
 * @overload
 * @param {number} OverloadTop
 * @returns {number}
 */
export function run(x) { return x; }
const item = 1;
export {
  /** See {@link ExportSpecLink}. */
  item,
};
try {
  run(1);
} catch (/** See {@link CatchLink}. */ err) {
  console.log(err);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar", Line: 1, Column: 10,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { OverloadTop, ExportSpecLink, CatchLink } from './model.js';
/**
 * See {@link CallbackTop}.
 * @callback Read
 * @param {number} CallbackTop
 * @returns {void}
 */
/**
 * See {@link OverloadTop}.
 * @overload
 * @param {number} OverloadTop
 * @returns {number}
 */
export function run(x) { return x; }
const item = 1;
export {
  /** See {@link ExportSpecLink}. */
  item,
};
try {
  run(1);
} catch (/** See {@link CatchLink}. */ err) {
  console.log(err);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 23,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { CallbackTop, ExportSpecLink, CatchLink } from './model.js';
/**
 * See {@link CallbackTop}.
 * @callback Read
 * @param {number} CallbackTop
 * @returns {void}
 */
/**
 * See {@link OverloadTop}.
 * @overload
 * @param {number} OverloadTop
 * @returns {number}
 */
export function run(x) { return x; }
const item = 1;
export {
  /** See {@link ExportSpecLink}. */
  item,
};
try {
  run(1);
} catch (/** See {@link CatchLink}. */ err) {
  console.log(err);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 36,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { CallbackTop, OverloadTop, CatchLink } from './model.js';
/**
 * See {@link CallbackTop}.
 * @callback Read
 * @param {number} CallbackTop
 * @returns {void}
 */
/**
 * See {@link OverloadTop}.
 * @overload
 * @param {number} OverloadTop
 * @returns {number}
 */
export function run(x) { return x; }
const item = 1;
export {
  /** See {@link ExportSpecLink}. */
  item,
};
try {
  run(1);
} catch (/** See {@link CatchLink}. */ err) {
  console.log(err);
}`,
						}},
					},
					{
						MessageId: "unusedVar", Line: 1, Column: 52,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
							MessageId: "removeUnusedVar",
							Output: `import { CallbackTop, OverloadTop, ExportSpecLink } from './model.js';
/**
 * See {@link CallbackTop}.
 * @callback Read
 * @param {number} CallbackTop
 * @returns {void}
 */
/**
 * See {@link OverloadTop}.
 * @overload
 * @param {number} OverloadTop
 * @returns {number}
 */
export function run(x) { return x; }
const item = 1;
export {
  /** See {@link ExportSpecLink}. */
  item,
};
try {
  run(1);
} catch (/** See {@link CatchLink}. */ err) {
  console.log(err);
}`,
						}},
					},
				},
			},
			// Local top-level `@typedef` supplying a type-only reference and named
			// function expression `typeof SelfFn` self-reference allow autofix.
			{
				FileName: "jsdoc-autofix-typedef-type-only-and-named-fn.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `/** @typedef {string} Token */
import { Token, SelfFn } from './model.js';
/** @typedef {Token} ApiToken */
export const make = /** @type {(x: typeof SelfFn) => number} */ function SelfFn(x) {
  return Number(Boolean(x));
};`,
				Output: []string{`/** @typedef {string} Token */
/** @typedef {Token} ApiToken */
export const make = /** @type {(x: typeof SelfFn) => number} */ function SelfFn(x) {
  return Number(Boolean(x));
};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unusedVar", Line: 2, Column: 10},
					{MessageId: "unusedVar", Line: 2, Column: 17},
				},
			},
			// Non-reference JSDoc positions (param/typedef/template names, import() qualifier, @import)
			// do NOT withhold autofix.
			{
				FileName: "jsdoc-autofix-non-ref-still-fixes.js",
				Options:  map[string]interface{}{"enableAutofixRemoval": map[string]interface{}{"imports": true}},
				Code: `import { Model } from './model.js';
/**
 * @template Model
 * @param {string} Model
 * @returns {import('./model.js').Model}
 */
/** @typedef {string} Model */
/** @import { Model } from './other.js' */
export function read(x) { return x; }`,
				Output: []string{`/**
 * @template Model
 * @param {string} Model
 * @returns {import('./model.js').Model}
 */
/** @typedef {string} Model */
/** @import { Model } from './other.js' */
export function read(x) { return x; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unusedVar", Line: 1, Column: 10}},
			},
		},
	)
}

func TestTSNoUnusedVarsOptionsCachedByEnvironment(t *testing.T) {
	raw, _, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(`const _unused = 1;`, "file.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	env := &rule.RuleEnvironment{}
	ctx := (rule.RuleContext{}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
	opts := []any{map[string]any{"varsIgnorePattern": "^_"}}

	first := parseOptionsForContext(ctx, opts)
	second := parseOptionsForContext(ctx, opts)
	if first != second {
		t.Fatal("same environment and options should reuse compiled Config")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if parseOptionsForContext(ctx, opts) != first {
			t.Fatal("expected cached Config")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm environment option lookup, got %v", allocs)
	}
	otherEnvCtx := (rule.RuleContext{}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", &rule.RuleEnvironment{}))
	if parseOptionsForContext(otherEnvCtx, opts) == first {
		t.Fatal("different environments must not share compiled Config")
	}

	// A rule-local global cache would retain handles past their
	// environment, even for patterns too large for the shared cache.
	large := []any{map[string]any{"varsIgnorePattern": "^" + strings.Repeat("a", 5000) + "$"}}
	re := parseOptionsForContext(ctx, large).varsIgnoreRe
	if re == nil || parseOptionsForContext(ctx, large).varsIgnoreRe != re {
		t.Fatal("expected to reuse the compiled pattern within the environment")
	}
	if parseOptionsForContext(otherEnvCtx, large).varsIgnoreRe == re {
		t.Fatal("an oversized pattern escaped its environment")
	}
}
