// Upstream: https://github.com/typescript-eslint/typescript-eslint/blob/v8.74.0/packages/eslint-plugin/tests/rules/no-unsafe-call.test.ts
package no_unsafe_call

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnsafeCallUpstream(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.noImplicitThis.json", t, &NoUnsafeCallRule, []rule_tester.ValidTestCase{
		{Code: `
function foo(x: () => void) {
  x();
}
    `},
		{Code: `
function foo(x?: { a: () => void }) {
  x?.a();
}
    `},
		{Code: `
function foo(x: { a?: () => void }) {
  x.a?.();
}
    `},
		{Code: "new Map();"},
		{Code: "String.raw`foo`;"},
		{Code: "const x = import('./foo');"},
		// https://github.com/typescript-eslint/typescript-eslint/issues/1825
		{Code: `
let foo: any = 23;
String(foo); // ERROR: Unsafe call of an any typed value
    `},
		// TS 3.9 changed this to be safe
		{Code: `
function foo<T extends any>(x: T) {
  x();
}
    `},
		{Code: `
// create a scope since it's illegal to declare a duplicate identifier
// 'Function' in the global script scope.
{
  type Function = () => void;
  const notGlobalFunctionType: Function = (() => {}) as Function;
  notGlobalFunctionType();
}
    `},
		{Code: `
interface SurprisinglySafe extends Function {
  (): string;
}
declare const safe: SurprisinglySafe;
safe();
    `},
		{Code: `
interface CallGoodConstructBad extends Function {
  (): void;
}
declare const safe: CallGoodConstructBad;
safe();
    `},
		{Code: `
interface ConstructSignatureMakesSafe extends Function {
  new (): ConstructSignatureMakesSafe;
}
declare const safe: ConstructSignatureMakesSafe;
new safe();
    `},
		{Code: `
interface SafeWithNonVoidCallSignature extends Function {
  (): void;
  (x: string): string;
}
declare const safe: SafeWithNonVoidCallSignature;
safe();
    `},
		// Function has type FunctionConstructor, so it's not within this rule's purview
		{Code: `
new Function('lol');
    `},
		// Function has type FunctionConstructor, so it's not within this rule's purview
		{Code: `
Function('lol');
    `},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `
function foo(x: any) {
  x();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 4,
				},
			},
		},
		{
			Code: `
function foo(x: any) {
  x?.();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 4,
				},
			},
		},
		{
			Code: `
function foo(x: any) {
  x.a.b.c.d.e.f.g();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 18,
				},
			},
		},
		{
			Code: `
function foo(x: any) {
  x.a.b.c.d.e.f.g?.();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 18,
				},
			},
		},
		{
			Code: `
function foo(x: { a: any }) {
  x.a();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 6,
				},
			},
		},
		{
			Code: `
function foo(x: { a: any }) {
  x?.a();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 7,
				},
			},
		},
		{
			Code: `
function foo(x: { a: any }) {
  x.a?.();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 6,
				},
			},
		},
		{
			Code: `
function foo(x: any) {
  new x();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeNew",
					Message:   "Unsafe construction of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 10,
				},
			},
		},
		{
			Code: `
function foo(x: { a: any }) {
  new x.a();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeNew",
					Message:   "Unsafe construction of an `any` typed value.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 12,
				},
			},
		},
		{
			Code: `
function foo(x: any) {
  x` + "`" + `foo` + "`" + `;
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeTemplateTag",
					Message:   "Unsafe use of an `any` typed template tag.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 4,
				},
			},
		},
		{
			Code: `
function foo(x: { tag: any }) {
  x.tag` + "`" + `foo` + "`" + `;
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeTemplateTag",
					Message:   "Unsafe use of an `any` typed template tag.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 8,
				},
			},
		},
		{
			Code: `
const methods = {
  methodA() {
    return this.methodB()
  },
  methodB() {
    return true
  },
};
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCallThis",
					Message:   "Unsafe call of an `any` typed value. `this` is typed as an `any`.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.",
					Line:      4,
					Column:    12,
					EndLine:   4,
					EndColumn: 24,
				},
			},
		},
		{
			Code: `
const methods = {
  methodB() {
    return true
  },
  methodC() {
    return this()
  }
};
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCallThis",
					Message:   "Unsafe call of an `any` typed value. `this` is typed as an `any`.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.",
					Line:      7,
					Column:    12,
					EndLine:   7,
					EndColumn: 16,
				},
			},
		},
		{
			Code: `
const t: Function = () => {};
t();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of a `Function` typed value.",
					Line:      3,
					Column:    1,
					EndLine:   3,
					EndColumn: 2,
				},
			},
		},
		{
			Code: `
const f: Function = () => {};
f` + "`" + `oo` + "`" + `;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeTemplateTag",
					Message:   "Unsafe use of a `Function` typed template tag.",
					Line:      3,
					Column:    1,
					EndLine:   3,
					EndColumn: 2,
				},
			},
		},
		{
			Code: `
declare const maybeFunction: unknown;
if (typeof maybeFunction === 'function') {
  maybeFunction('call', 'with', 'any', 'args');
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of a `Function` typed value.",
					Line:      4,
					Column:    3,
					EndLine:   4,
					EndColumn: 16,
				},
			},
		},
		{
			Code: `
interface Unsafe extends Function {}
declare const unsafe: Unsafe;
unsafe();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of a `Function` typed value.",
					Line:      4,
					Column:    1,
					EndLine:   4,
					EndColumn: 7,
				},
			},
		},
		{
			Code: `
interface Unsafe extends Function {}
declare const unsafe: Unsafe;
unsafe` + "`" + `bad` + "`" + `;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeTemplateTag",
					Message:   "Unsafe use of a `Function` typed template tag.",
					Line:      4,
					Column:    1,
					EndLine:   4,
					EndColumn: 7,
				},
			},
		},
		{
			Code: `
interface Unsafe extends Function {}
declare const unsafe: Unsafe;
new unsafe();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeNew",
					Message:   "Unsafe construction of a `Function` typed value.",
					Line:      4,
					Column:    1,
					EndLine:   4,
					EndColumn: 13,
				},
			},
		},
		{
			Code: `
interface UnsafeToConstruct extends Function {
  (): void;
}
declare const unsafe: UnsafeToConstruct;
new unsafe();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeNew",
					Message:   "Unsafe construction of a `Function` typed value.",
					Line:      6,
					Column:    1,
					EndLine:   6,
					EndColumn: 13,
				},
			},
		},
		{
			Code: `
interface StillUnsafe extends Function {
  property: string;
}
declare const unsafe: StillUnsafe;
unsafe();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of a `Function` typed value.",
					Line:      6,
					Column:    1,
					EndLine:   6,
					EndColumn: 7,
				},
			},
		},
		{
			Code: `
let value: NotKnown;
value();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorCall",
					Message:   "Unsafe call of a type that could not be resolved.",
					Line:      3,
					Column:    1,
					EndLine:   3,
					EndColumn: 6,
				},
			},
		},
		{
			Code: `
let value: NotKnown;
value` + "`" + `` + "`" + `;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorTemplateTag",
					Message:   "Unsafe use of a template tag whose type could not be resolved.",
					Line:      3,
					Column:    1,
					EndLine:   3,
					EndColumn: 6,
				},
			},
		},
		{
			Code: `
let value: NotKnown;
new value();
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorNew",
					Message:   "Unsafe construction of a type that could not be resolved.",
					Line:      3,
					Column:    1,
					EndLine:   3,
					EndColumn: 12,
				},
			},
		},
		{
			Code: `
function callThis(this: NotKnown) {
  this();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorCallThis",
					Message:   "Unsafe call of a `this` type that could not be resolved.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 7,
				},
			},
		},
		{
			Code: `
function callThis(this: NotKnown) {
  this.method();
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorCallThis",
					Message:   "Unsafe call of a `this` type that could not be resolved.",
					Line:      3,
					Column:    3,
					EndLine:   3,
					EndColumn: 14,
				},
			},
		},
	})
}
