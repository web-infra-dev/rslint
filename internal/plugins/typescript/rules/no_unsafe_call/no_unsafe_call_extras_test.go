package no_unsafe_call

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// TestNoUnsafeCallExtras locks in branches, ranges, and edge cases that the
// upstream test suite does not cover. Upstream v8.74.0 cases live in
// no_unsafe_call_upstream_test.go.
func TestNoUnsafeCallExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Deferred dynamic imports are ImportExpression in ESTree, not CallExpression.
		{Code: `const mod = import.defer('./foo');`},

		// Directly invoked function/class expressions are always safe to call/construct.
		{Code: `
declare const anyVal: any;
(() => {})();
(async () => anyVal)();
(function() {})();
(function(this: any) {})();
(function(a: NotKnown) {})();
new (function() {})();
(() => {})` + "`foo`" + `;
(function() {})` + "`foo`" + `;
new (class extends anyVal {})();
new (class extends NotKnown {})();
(class extends anyVal {})();
new (class extends Function {})();
(class extends Function {})();
    `},

		// Object literal methods have a typed `this` when noImplicitThis is enabled.
		{
			Code: `
const methods = {
  methodA() {
    return this.methodB();
  },
  methodB() {
    return true;
  },
  methodC() {
    return this();
  },
};
      `,
			TSConfig: "tsconfig.json",
		},

		// Function subtypes with non-void call signatures, union return types, or
		// construct signatures remain safe to construct/call.
		{Code: `
interface SubUnion extends Function { (): void | string; }
interface SubAny extends Function { (): any; }
interface SubVoid extends Function { (): void; }
interface SubStr extends Function { (): string; }
declare const su: SubUnion;
declare const sa: SubAny;
declare const u13: SubVoid | SubStr;
new su();
new sa();
u13();
new u13();

type InterCall = Function & (() => void);
type UnionFn = Function | (() => void);
type UnionUndef = Function | undefined;
type ReadonlyFn = Readonly<Function>;
declare const interCall: InterCall;
declare const unionFn: UnionFn;
declare const unionUndef: UnionUndef;
declare const rf: ReadonlyFn;
interCall();
unionFn();
unionUndef?.();
rf();

class MyFn extends Function {}
new MyFn();

declare const f: Function;
f.call(null);
    `},

		// Non-any non-Function types are never reported by this rule.
		{Code: `
declare const neverVal: never;
neverVal();
declare const unknownVal: unknown;
unknownVal();
function Ctor() {
  if (new.target) {
    new.target();
  }
}
    `},

		// The `with` header expression is outside the `with` body, so IIFEs there
		// keep their resolved function type.
		{
			Code:            `with ((() => ({}))()) {}`,
			FileName:        "legacy.js",
			TSConfig:        "tsconfig.allow-js.json",
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Exact repro case: any call + unresolved identifier call.
		{
			Code: `declare const fn: any;
fn();
unresolved();`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeCall",
					Message:   "Unsafe call of an `any` typed value.",
					Line:      2, Column: 1, EndLine: 2, EndColumn: 3,
				},
				{
					MessageId: "errorCall",
					Message:   "Unsafe call of a type that could not be resolved.",
					Line:      3, Column: 1, EndLine: 3, EndColumn: 11,
				},
			},
		},

		// Parenthesized callees/tags report the unwrapped expression range (matching ESTree),
		// while `new` expressions report the full NewExpression including parens or bare `new x`.
		{
			Code: `declare const fn: any;
(fn)();
((fn))();
(fn)?.();
(fn)` + "`foo`" + `;
new (fn)();
new fn;
fn<string>();
fn<string>` + "`foo`" + `;
new fn<string>();
(fn as any)();
(fn as unknown as any)();
((() => {}) as any)();`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 2, Column: 2, EndLine: 2, EndColumn: 4},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 3, Column: 3, EndLine: 3, EndColumn: 5},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 4, Column: 2, EndLine: 4, EndColumn: 4},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of an `any` typed template tag.", Line: 5, Column: 2, EndLine: 5, EndColumn: 4},
				{MessageId: "unsafeNew", Message: "Unsafe construction of an `any` typed value.", Line: 6, Column: 1, EndLine: 6, EndColumn: 11},
				{MessageId: "unsafeNew", Message: "Unsafe construction of an `any` typed value.", Line: 7, Column: 1, EndLine: 7, EndColumn: 7},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 8, Column: 1, EndLine: 8, EndColumn: 3},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of an `any` typed template tag.", Line: 9, Column: 1, EndLine: 9, EndColumn: 3},
				{MessageId: "unsafeNew", Message: "Unsafe construction of an `any` typed value.", Line: 10, Column: 1, EndLine: 10, EndColumn: 17},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 11, Column: 2, EndLine: 11, EndColumn: 11},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 12, Column: 2, EndLine: 12, EndColumn: 22},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 13, Column: 2, EndLine: 13, EndColumn: 19},
			},
		},

		// With noImplicitThis enabled (strict: true), explicit `this: any` and `this: NotKnown`
		// report the regular call/new/template messages instead of *CallThis.
		{
			Code: `function explicitThisAny(this: any) {
  this();
  this.foo();
  new this();
  this` + "`foo`" + `;
}
function explicitThisError(this: NotKnown) {
  this();
  this.foo();
  new this();
  this` + "`foo`" + `;
}`,
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 2, Column: 3, EndLine: 2, EndColumn: 7},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 3, Column: 3, EndLine: 3, EndColumn: 11},
				{MessageId: "unsafeNew", Message: "Unsafe construction of an `any` typed value.", Line: 4, Column: 3, EndLine: 4, EndColumn: 13},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of an `any` typed template tag.", Line: 5, Column: 3, EndLine: 5, EndColumn: 7},
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 8, Column: 3, EndLine: 8, EndColumn: 7},
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 9, Column: 3, EndLine: 9, EndColumn: 11},
				{MessageId: "errorNew", Message: "Unsafe construction of a type that could not be resolved.", Line: 10, Column: 3, EndLine: 10, EndColumn: 13},
				{MessageId: "errorTemplateTag", Message: "Unsafe use of a template tag whose type could not be resolved.", Line: 11, Column: 3, EndLine: 11, EndColumn: 7},
			},
		},

		// TypeScript 6/7 enables strict (and thus noImplicitThis) when omitted.
		{
			Code:     `function explicitThisAny(this: any) { this(); }`,
			TSConfig: "tsconfig.no-explicit-strict.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 1, Column: 39, EndLine: 1, EndColumn: 43},
			},
		},

		// With noImplicitThis: false, `new this()`, ``this`foo` ``, parenthesized/chained `this`
		// all switch to unsafeCallThis / errorCallThis, whereas non-null / type-asserted `this`
		// and typed `this` with any/error properties keep the regular message.
		{
			Code: `function explicitThisAny(this: any) {
  new this();
  this` + "`foo`" + `;
  (this?.foo)();
  this?.foo?.();
  this.a().b();
  this!.foo();
  (this as any)();
  (this as any).foo();
}
function explicitThisError(this: NotKnown) {
  new this();
  this` + "`foo`" + `;
  this.foo()();
  (this?.foo)?.bar();
  (this)();
  (this).foo();
}
function safeThisUnsafeProp(this: { a: any; b: NotKnown }) {
  this.a();
  this.b();
}
function fnThis(this: Function) {
  this();
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCallThis", Line: 2, Column: 3, EndLine: 2, EndColumn: 13},
				{MessageId: "unsafeCallThis", Line: 3, Column: 3, EndLine: 3, EndColumn: 7},
				{MessageId: "unsafeCallThis", Line: 4, Column: 4, EndLine: 4, EndColumn: 13},
				{MessageId: "unsafeCallThis", Line: 5, Column: 3, EndLine: 5, EndColumn: 12},
				{MessageId: "unsafeCallThis", Line: 6, Column: 3, EndLine: 6, EndColumn: 13},
				{MessageId: "unsafeCallThis", Line: 6, Column: 3, EndLine: 6, EndColumn: 9},
				{MessageId: "unsafeCall", Line: 7, Column: 3, EndLine: 7, EndColumn: 12},
				{MessageId: "unsafeCall", Line: 8, Column: 4, EndLine: 8, EndColumn: 15},
				{MessageId: "unsafeCall", Line: 9, Column: 3, EndLine: 9, EndColumn: 20},
				{MessageId: "errorCallThis", Line: 12, Column: 3, EndLine: 12, EndColumn: 13},
				{MessageId: "errorCallThis", Line: 13, Column: 3, EndLine: 13, EndColumn: 7},
				{MessageId: "errorCallThis", Line: 14, Column: 3, EndLine: 14, EndColumn: 13},
				{MessageId: "errorCallThis", Line: 14, Column: 3, EndLine: 14, EndColumn: 11},
				{MessageId: "errorCallThis", Line: 15, Column: 3, EndLine: 15, EndColumn: 19},
				{MessageId: "errorCallThis", Line: 16, Column: 4, EndLine: 16, EndColumn: 8},
				{MessageId: "errorCallThis", Line: 17, Column: 3, EndLine: 17, EndColumn: 13},
				{MessageId: "unsafeCall", Line: 20, Column: 3, EndLine: 20, EndColumn: 9},
				{MessageId: "errorCall", Line: 21, Column: 3, EndLine: 21, EndColumn: 9},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 24, Column: 3, EndLine: 24, EndColumn: 7},
			},
		},

		// `super()` and `super.foo()` when extending an `any` or unresolved base.
		{
			Code: `declare const Base: any;
class DerivedAny extends Base {
  constructor() {
    super();
  }
  m() {
    super.foo();
  }
}
class DerivedErr extends NotKnown {
  constructor() {
    super();
  }
  m() {
    super.foo();
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 4, Column: 5, EndLine: 4, EndColumn: 10},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 7, Column: 5, EndLine: 7, EndColumn: 14},
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 12, Column: 5, EndLine: 12, EndColumn: 10},
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 15, Column: 5, EndLine: 15, EndColumn: 14},
			},
		},

		// Function intersections, unions, generics, subclasses, `Function.prototype.bind`,
		// parenthesized `Function`, and bare `new f`.
		{
			Code: `type Inter = Function & { prop: string };
type InterCall = Function & (() => void);
interface Sub1 extends Function { (): void; }
interface Sub2 extends Function {}
declare const inter: Inter;
declare const interCall: InterCall;
declare const u12: Sub1 | Sub2;
inter();
new inter();
new interCall();
u12();
new u12();

function genFn<T extends Function>(x: T) {
  x();
  new x();
  x` + "`a`" + `;
}
function genErr<T extends NotKnown>(x: T) {
  x();
}

class MyFn extends Function {}
declare const mf: MyFn;
mf();
new mf();
mf` + "`a`" + `;

declare const f: Function;
(f)();
new f;
f.bind(null)();`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 8, Column: 1, EndLine: 8, EndColumn: 6},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 9, Column: 1, EndLine: 9, EndColumn: 12},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 10, Column: 1, EndLine: 10, EndColumn: 16},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 11, Column: 1, EndLine: 11, EndColumn: 4},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 12, Column: 1, EndLine: 12, EndColumn: 10},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 15, Column: 3, EndLine: 15, EndColumn: 4},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 16, Column: 3, EndLine: 16, EndColumn: 10},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of a `Function` typed template tag.", Line: 17, Column: 3, EndLine: 17, EndColumn: 4},
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 20, Column: 3, EndLine: 20, EndColumn: 4},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 25, Column: 1, EndLine: 25, EndColumn: 3},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 26, Column: 1, EndLine: 26, EndColumn: 9},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of a `Function` typed template tag.", Line: 27, Column: 1, EndLine: 27, EndColumn: 3},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 30, Column: 2, EndLine: 30, EndColumn: 3},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 31, Column: 1, EndLine: 31, EndColumn: 6},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 32, Column: 1, EndLine: 32, EndColumn: 13},
			},
		},

		// Decorator call expressions and disable directives.
		{
			Code: `declare const anyDec: any;
@anyDec()
class Decorated {}
declare const fn: any;
// eslint-disable-next-line test
fn();
fn();`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 2, Column: 2, EndLine: 2, EndColumn: 8},
				{MessageId: "unsafeCall", Message: "Unsafe call of an `any` typed value.", Line: 7, Column: 1, EndLine: 7, EndColumn: 3},
			},
		},

		// Inside a `with` statement body, TypeScript treats all expressions as
		// unresolved error types, including directly invoked function/class expressions.
		{
			Code: `with ({}) {
  (() => {})();
  (function () {})();
  new (class {})();
  (function () {})` + "`x`" + `;
}`,
			FileName:        "legacy.js",
			TSConfig:        "tsconfig.allow-js.json",
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 2, Column: 4, EndLine: 2, EndColumn: 12},
				{MessageId: "errorCall", Message: "Unsafe call of a type that could not be resolved.", Line: 3, Column: 4, EndLine: 3, EndColumn: 18},
				{MessageId: "errorNew", Message: "Unsafe construction of a type that could not be resolved.", Line: 4, Column: 3, EndLine: 4, EndColumn: 19},
				{MessageId: "errorTemplateTag", Message: "Unsafe use of a template tag whose type could not be resolved.", Line: 5, Column: 4, EndLine: 5, EndColumn: 18},
			},
		},
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.noImplicitThis.json",
		t,
		&NoUnsafeCallRule,
		valid,
		invalid,
	)
}

func TestNoUnsafeCallConstructAndMemoization(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// `Function` constructor has type `FunctionConstructor` with construct/call signatures.
		{Code: `
new Function('return 1');
new Function('a', 'return a');
Function('return 1');
`},
		// Deep class hierarchy extending Function: constructors are safe, instances checked below.
		{Code: `
class SubFunction extends Function {}
class DeepSubFunction extends SubFunction {}
new SubFunction();
new DeepSubFunction();
new DeepSubFunction();
SubFunction();
DeepSubFunction();
`},
		// Extending callable interface and repeated safe constructions/calls.
		{Code: `
interface Base { id: number; }
interface CallableSub extends Base { (x: number): number; }
declare const c: CallableSub;
c(1);
c(2);
class Widget { constructor(public x: number) {} }
new Widget(1);
new Widget(2);
interface SubStr extends Function { (): string; }
interface SubCtor extends Function { new (): object; }
declare const sStr: SubStr;
declare const sCtor: SubCtor;
sStr();
new sStr();
new sStr();
sCtor();
new sCtor();
`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Same `*checker.Type` called via both call and `new` in both orders:
		// per-file memoization must keep call vs construct results distinct.
		{
			Code: `interface SubVoid extends Function { (): void; }
interface SubVoid2 extends Function { (): void; }
declare const s1: SubVoid;
declare const s2: SubVoid2;
s1();
new s1();
s1();
new s1();
new s2();
s2();
new s2();
s2();`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 6, Column: 1, EndLine: 6, EndColumn: 9},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 8, Column: 1, EndLine: 8, EndColumn: 9},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 9, Column: 1, EndLine: 9, EndColumn: 9},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 11, Column: 1, EndLine: 11, EndColumn: 9},
			},
		},
		// Instances of subclasses extending Function and repeated calls/constructions/template tags.
		{
			Code: `class SubFunction extends Function {}
class DeepSubFunction extends SubFunction {}
declare const f: Function;
declare const dsf: DeepSubFunction;
new f();
new f();
f();
f` + "`a`" + `;
new dsf();
dsf();
dsf` + "`b`" + `;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 5, Column: 1, EndLine: 5, EndColumn: 8},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 6, Column: 1, EndLine: 6, EndColumn: 8},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 7, Column: 1, EndLine: 7, EndColumn: 2},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of a `Function` typed template tag.", Line: 8, Column: 1, EndLine: 8, EndColumn: 2},
				{MessageId: "unsafeNew", Message: "Unsafe construction of a `Function` typed value.", Line: 9, Column: 1, EndLine: 9, EndColumn: 10},
				{MessageId: "unsafeCall", Message: "Unsafe call of a `Function` typed value.", Line: 10, Column: 1, EndLine: 10, EndColumn: 4},
				{MessageId: "unsafeTemplateTag", Message: "Unsafe use of a `Function` typed template tag.", Line: 11, Column: 1, EndLine: 11, EndColumn: 4},
			},
		},
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnsafeCallRule,
		valid,
		invalid,
	)
}

func BenchmarkNoUnsafeCall(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
class Service {
  helper(x: number): number { return x + 1; }
  run(): number {
    let sum = 0;
`)
	for i := range 200 {
		fmt.Fprintf(&sb, "    sum += this.helper(%d);\n", i)
	}
	sb.WriteString(`
    return sum;
  }
}
function freeFn(x: number): number { return x * 2; }
class Item { constructor(public value: number) {} }
export function exercise(): number {
  const svc = new Service();
  let total = svc.run();
`)
	for i := range 100 {
		fmt.Fprintf(&sb, "  total += freeFn(%d) + new Item(%d).value + (() => %d)();\n", i, i, i)
	}
	sb.WriteString(`
  return total;
}
`)

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_unsafe_call.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: sb.String()})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(_ *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:     NoUnsafeCallRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnsafeCallRule.Run(ctx, nil)
					},
				},
			}
		},
	})
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) {},
			},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
