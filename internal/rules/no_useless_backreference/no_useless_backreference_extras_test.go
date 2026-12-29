package no_useless_backreference

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

func TestNoUselessBackreferenceExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUselessBackreferenceRule, []rule_tester.ValidTestCase{
		// Evaluating the computed method first must not hide the array mutation.
		{Code: `const method = ["reverse"];
const patterns = ["\\1(a)", "(a)"];
RegExp(method[0]);
patterns[method[0]]();
RegExp(patterns[0]);`},
		// Reassigned let bindings must not fold to their initial backreference string.
		{Code: `let pattern = "\\1(a)";
pattern = "(a)\\1";
RegExp(pattern);`},
		// Reassigned let binding with non-literal initializer must not report.
		{Code: `let pattern = "\\1" + "(a)";
pattern = "(a)\\1";
RegExp(pattern);`},
		// A later call can run before a read on the next iteration or invocation.
		{Code: `declare function update(list: string[]): void;
const patterns = ["\\1(a)"];
for (let i = 0; i < 2; i++) {
  RegExp(patterns[0]);
  update(patterns);
}`},
		{Code: `declare function update(list: string[]): void;
const patterns = ["\\1(a)"];
function check() {
  RegExp(patterns[0]);
  update(patterns);
}`},
		// A computed key may call its own alias before the assignment.
		{Code: `const methods: Record<string, () => string> = { default: () => "a" };
var pick: (() => string) | undefined = methods[pick?.() ?? "default"];
pick = () => "(a)\\1";
RegExp(pick());`},
		// Ordinary calls with non-literal, non-backreference arguments must stay silent.
		{Code: `declare function fn(x: unknown): void;
declare function getVal(): string;
const obj = { a: "\\1(a)" };
const plain = "hello";
let dyn = getVal();
fn(obj);
fn(plain);
fn(dyn);
fn(getVal());
fn(...[plain]);`},
		// Spread of an array literal is not unpacked into the first RegExp argument.
		{Code: `RegExp(...["\\1(a)"]);`},
		// Member calls other than `.RegExp` with backreference strings are not RegExp constructors.
		{Code: `declare const helper: { compile(p: string): void };
helper.compile("\\1(a)");
helper["compile"]("\\1(a)");`},
		// Non-identifier object on `.RegExp` access is not a global RegExp constructor.
		{Code: `declare function getGlobal(): typeof globalThis;
getGlobal().RegExp("\\1(a)");`},
		// Regex literal wrapped in a type assertion is checked once as a literal, not again as a constructor arg.
		{Code: `RegExp(/(a)\1/ as unknown as RegExp);`},
		// Duplicate astral/surrogate-pair key overwritten with a safe pattern must not report.
		{Code: "const patterns = { \"😀\": \"\\\\1(a)\", \"\\uD83D\\\n\\uDE00\": \"safe\" };\nRegExp(patterns[\"😀\"]);"},
		// Class computed property names evaluate before static field initializers and static blocks.
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  [update(p)] = 1;
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  static [update(p)] = 1;
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  [update(p)]() {}
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static {
    RegExp(p[0]);
  }
  [update(p)] = 1;
}`},
		{Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  static {
    const snap = p[0];
    RegExp(snap);
  }
  [update(p)] = 1;
}`},
		// Static initializer constructing the class runs later instance field initializers.
		{Code: `declare function update(list: string[]): unknown;
const p = ["\\1(a)"];
class C {
  static first = new C();
  static second = RegExp(p[0]);
  y = update(p);
}`},
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static first = new C();
  static second = unknown(holder);
  y = Object.assign(holder, { methods });
}
RegExp(p[0]);`},
		// Escape transfer in a later computed member name runs before static field calls.
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static x = unknown(holder);
  [(holder.methods = methods, "m")] = 1;
}
RegExp(p[0]);`},
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static x = unknown(holder);
  [(Object.assign(holder, { methods }), "m")] = 1;
}
RegExp(p[0]);`},
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
const methods = { p };
const holder: any = {};
class C {
  static x = unknown(holder);
  [(Object.assign(holder, { methods }), "m")]() {}
}
RegExp(p[0]);`},
		// Straight-line reassignment after class must not hide escape inside static field.
		{Code: `declare function unknown(x: unknown): unknown;
const p = ["\\1(a)"];
let x: any = p;
class C {
  static a = unknown(x);
}
x = {};
RegExp(p[0]);`},
		// ESM fast paths: local functions, heritage-free classes, and un-narrowed const arrow functions.
		{Code: `export {};
function helper(x: string): string { return x; }
function overloaded(x: string): string;
function overloaded(x: number): number;
function overloaded(x: string | number): string | number { return x; }
class Box { constructor(public value: string) {} }
const arrow = (x: string) => x;
const fnExpr = function named(x: string) { return named(x); };
const pat = "\\1(a)";
helper(pat);
helper("\\1(a)");
overloaded(pat);
new Box(pat);
arrow(pat);
fnExpr(pat);`},
		// ESM fast paths: TypeScript does not flow-narrow function declarations.
		{Code: `export {};
declare function isRegExpConstructor(value: unknown): value is RegExpConstructor;
function helper(x: string): string { return x; }
if (isRegExpConstructor(helper)) {
  helper("\\1(a)");
}`},
		// ESM fast paths: shadowed local `function RegExp()` is not the global constructor.
		{Code: `export {};
function RegExp(p: string) { return p; }
RegExp("\\1(a)");`},
		// ESM fast paths: non-evaluable, non-backref, await, this, member, call, join, object/array literal arguments.
		{Code: `export {};
declare function sink(x: unknown): void;
declare function getDynamic(): string;
declare function fetchAsync(): Promise<string>;
const plain = "hello\nworld";
let mutablePlain = "hello";
mutablePlain = "\\1(a)";
const opts = { host: getDynamic(), label: "safe", dup: "\\1(a)", "dup": "safe" };
const arr = ["safe", getDynamic()];
const numbers = [1, 2];
async function run(param: string, objParam: { text: string }) {
  sink(await fetchAsync());
  sink(param);
  sink(objParam.text);
  sink(param.trim());
  sink(param.slice(0));
  sink(plain);
  sink(mutablePlain);
  sink(plain + "!" + 123);
  sink(` + "`prefix\\n${plain}`" + `);
  sink(String());
  sink(String(param));
  sink(String(plain));
  sink(String(undefined));
  sink(opts.host);
  sink(opts.label);
  sink(opts.dup);
  sink((opts as any).missing);
  sink(arr[0]);
  sink(arr[1]);
  sink(arr[5]);
  sink(arr.length);
  sink(arr.join(","));
  sink(numbers.join("-"));
  sink(numbers.toString());
  sink(["a", "b"].join(","));
  sink(["a", "b"].slice(0));
  sink(plain.trim());
  sink(plain.toUpperCase());
  sink(plain.slice(1));
  sink(typeof plain);
  sink(Object.freeze("safe"));
  sink(getDynamic() + "\\1(a)");
  sink(` + "`\\\\1${param}`" + `);
  sink(param ? "\\1(a)" : "(a)");
  sink(param ?? "\\1(a)");
  sink(param || "\\1(a)");
}`},
		// ESM fast paths: circular const self-references and mutual cycles must terminate cleanly without stack overflow.
		{Code: `export {};
const selfRef: any = selfRef;
const mutualA: any = mutualB;
const mutualB: any = mutualA;
const selfPlus: any = selfPlus + "1";
const cyclicObj: any = { a: cyclicObj.a };
RegExp(selfRef);
RegExp(selfRef.trim());
RegExp(selfRef + "a");
RegExp(selfRef.prop);
RegExp(mutualA);
RegExp(selfPlus);
RegExp(cyclicObj.a);`},
		// Backslash-free TemplateExpression and Object.freeze<string> instantiation flags must evaluate to "u" (no false positives).
		{Code: "export {};\nRegExp(\"\\\\1(a){\", `${\"u\"}`);\nRegExp(/\\1(a){/, `${\"u\"}`);\nRegExp(\"\\\\1(a)\\\\2\", `${\"u\"}`);\nnew RegExp(\"\\\\1(a){\", (Object.freeze<string>)(\"u\"));"},
		// Un-narrowed const arrow function with >32 preceding assignments stays silent (falls back to checker cleanly).
		{Code: `export {};
const fn = (p: string) => p;
const a0 = 0; const a1 = 1; const a2 = 2; const a3 = 3; const a4 = 4; const a5 = 5;
const a6 = 6; const a7 = 7; const a8 = 8; const a9 = 9; const a10 = 10; const a11 = 11;
const a12 = 12; const a13 = 13; const a14 = 14; const a15 = 15; const a16 = 16; const a17 = 17;
const a18 = 18; const a19 = 19; const a20 = 20; const a21 = 21; const a22 = 22; const a23 = 23;
const a24 = 24; const a25 = 25; const a26 = 26; const a27 = 27; const a28 = 28; const a29 = 29;
const a30 = 30; const a31 = 31; const a32 = 32; const a33 = 33; const a34 = 34; const a35 = 35;
void [a0, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15, a16, a17, a18, a19, a20, a21, a22, a23, a24, a25, a26, a27, a28, a29, a30, a31, a32, a33, a34, a35];
fn("\\1(a)");`},
		// `with` statement prevents folding outer binding and suppresses unreliable callee resolution.
		{Code: `declare const obj: any;
const pat = "\\1(a)";
with (obj) {
  RegExp(pat);
  foo(pat);
}`},
		// `eval` containing a string with a RegExp call is not a RegExp constructor invocation.
		{Code: `eval("RegExp('\\\\1(a)')");`},
		// Untyped/typed window/globalThis usage without "RegExp" must stay silent.
		{Code: `export {};
declare const w: { location: string };
const msg = "line1\nline2";
window.setTimeout(() => msg, 0);
globalThis.console.log(w.location);`, Globals: map[string]any{"window": "readonly"}},
	}, []rule_tester.InvalidTestCase{
		// Unwritten let binding still folds to its initial backreference pattern.
		{
			Code: `let pattern = "\\1(a)";
RegExp(pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 2, Column: 1},
			},
		},
		// Unwritten let binding with computed initializer still folds and reports.
		{
			Code: `const prefix = "\\1";
let pattern = prefix + "(a)";
new RegExp(pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		// Type-asserted string literal argument still reports.
		{
			Code: `RegExp("\\1(a)" as string);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 1, Column: 1},
			},
		},
		// Regex literal wrapped in a type assertion still reports at the literal itself.
		{
			Code: `RegExp(/\1(a)/ as unknown as RegExp);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 1, Column: 8},
			},
		},
		// Static element access on globalThis with evaluated variable pattern still reports.
		{
			Code: `const pattern = "\\1" + "(a)";
globalThis["RegExp"](pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 2, Column: 1},
			},
		},
		// TypeScript RegExpConstructor alias with evaluated variable pattern still reports.
		{
			Code: `declare const factory: RegExpConstructor;
const pattern = "\\1" + "(a)";
factory(pattern);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		// Duplicate astral/surrogate-pair object keys split by a line continuation must resolve to the later entry.
		{
			Code: "const patterns = { \"😀\": \"safe\", \"\\uD83D\\\n\\uDE00\": \"\\\\1(a)\" };\nRegExp(patterns[\"😀\"]);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		{
			Code: "const patterns = { \"\\uD83D\\\n\\uDE00\": \"safe\", \"😀\": \"\\\\1(a)\" };\nRegExp(patterns[\"\\uD83D\\\n\\uDE00\"]);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		{
			Code: "const patterns = { \"😀\": \"safe\", [`\\uD83D\\\n\\uDE00`]: \"\\\\1(a)\" };\nRegExp(patterns[\"😀\"]);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 1},
			},
		},
		// Non-mutated arrays read in static fields, static blocks, class methods, and computed keys still report.
		{
			Code: `const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  static {
    Object.assign(p, { 0: "safe" });
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 15},
			},
		},
		{
			Code: `const p = ["\\1(a)"];
class C {
  static re = RegExp(p[0]);
  static {
    const snap = p[0];
    RegExp(snap);
  }
  method() {
    RegExp(p[0]);
  }
  [RegExp(p[0]).source]() {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 3, Column: 15},
				{MessageId: "forward", Line: 6, Column: 5},
				{MessageId: "forward", Line: 9, Column: 5},
				{MessageId: "forward", Line: 11, Column: 4},
			},
		},
		// Local array inside a static block read before a later mutation in the same block still reports.
		{
			Code: `declare function update(list: string[]): void;
class C {
  static {
    const local = ["\\1(a)"];
    RegExp(local[0]);
    update(local);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 5, Column: 5},
			},
		},
		// Computed property name read before a later computed property name mutation still reports.
		{
			Code: `declare function update(list: string[]): string;
const p = ["\\1(a)"];
class C {
  [RegExp(p[0]).source] = 1;
  [update(p)] = 2;
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 4, Column: 4},
			},
		},
		// ESM: const/let RegExp aliases, globalThis.RegExp, template/concat/String.raw, outer const, unwritten let, regex literal with flags.
		{
			Code: `export {};
const outerPat = "\\1(a)";
let unwrittenLet = "\\1" + "(a)";
const R = RegExp;
let reassigned: RegExpConstructor | ((p: string) => string) = (p: string) => p;
reassigned("\\1(a)");
reassigned = RegExp;
reassigned(unwrittenLet);
function run() {
  R(outerPat);
  globalThis.RegExp(` + "`\\\\1${\"(a)\"}`" + `);
  new RegExp(String.raw` + "`\\1(a)`" + `);
  RegExp(/(\1)/, "g");
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 8, Column: 1},
				{MessageId: "forward", Line: 10, Column: 3},
				{MessageId: "forward", Line: 11, Column: 3},
				{MessageId: "forward", Line: 12, Column: 3},
				{MessageId: "nested", Line: 13, Column: 3},
			},
		},
		// ESM without "RegExp": flow-narrowed const arrow function (type guard, assertion call, aliased condition, closure, object/class methods, static block, IIFE, >32 assignments).
		{
			Code: `export {};
declare function isFactory(v: unknown): v is RegExpConstructor;
declare function assertFactory(v: unknown): asserts v is RegExpConstructor;
const fn1 = (p: string) => p;
if (isFactory(fn1)) {
  fn1("\\1(a)");
}
const fn2 = (p: string) => p;
assertFactory(fn2);
fn2("\\1(a)");
const fn3 = (p: string) => p;
const ok = isFactory(fn3);
if (ok) {
  fn3("\\1(a)");
}
const fn4 = (p: string) => p;
if (isFactory(fn4)) {
  const invoke = () => {
    fn4("\\1(a)");
  };
  invoke();
}
const fn5 = (p: string) => p;
if (isFactory(fn5)) {
  const holder = {
    m() {
      fn5("\\1(a)");
    },
    get g() {
      return fn5("\\1(a)");
    },
  };
  holder.m();
  void holder.g;
}
const fn6 = (p: string) => p;
if (isFactory(fn6)) {
  const Cls = class {
    m() {
      fn6("\\1(a)");
    }
  };
  new Cls().m();
}
const fn7 = (p: string) => p;
if (isFactory(fn7)) {
  class StaticRunner {
    static {
      fn7("\\1(a)");
    }
  }
  void StaticRunner;
}
const fn8 = (p: string) => p;
if (isFactory(fn8)) {
  (() => {
    fn8("\\1(a)");
  })();
}
const fn9 = (p: string) => p;
assertFactory(fn9);
const v0 = 0; const v1 = 1; const v2 = 2; const v3 = 3; const v4 = 4; const v5 = 5;
const v6 = 6; const v7 = 7; const v8 = 8; const v9 = 9; const v10 = 10; const v11 = 11;
const v12 = 12; const v13 = 13; const v14 = 14; const v15 = 15; const v16 = 16; const v17 = 17;
const v18 = 18; const v19 = 19; const v20 = 20; const v21 = 21; const v22 = 22; const v23 = 23;
const v24 = 24; const v25 = 25; const v26 = 26; const v27 = 27; const v28 = 28; const v29 = 29;
const v30 = 30; const v31 = 31; const v32 = 32; const v33 = 33; const v34 = 34; const v35 = 35;
void [v0, v1, v2, v3, v4, v5, v6, v7, v8, v9, v10, v11, v12, v13, v14, v15, v16, v17, v18, v19, v20, v21, v22, v23, v24, v25, v26, v27, v28, v29, v30, v31, v32, v33, v34, v35];
fn9("\\1(a)");`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 6, Column: 3},
				{MessageId: "forward", Line: 10, Column: 1},
				{MessageId: "forward", Line: 14, Column: 3},
				{MessageId: "forward", Line: 19, Column: 5},
				{MessageId: "forward", Line: 27, Column: 7},
				{MessageId: "forward", Line: 30, Column: 14},
				{MessageId: "forward", Line: 40, Column: 7},
				{MessageId: "forward", Line: 49, Column: 7},
				{MessageId: "forward", Line: 57, Column: 5},
				{MessageId: "forward", Line: 69, Column: 1},
			},
		},
		// ESM without "RegExp": type-asserted, type-annotated, and subclass-heritage RegExpConstructor bindings.
		{
			Code: `export {};
const asserted = (() => {}) as unknown as RegExpConstructor;
const annotated: RegExpConstructor = (() => {}) as any;
declare const Base: { new (): RegExpConstructor };
class Sub extends Base {}
asserted("\\1(a)");
annotated("\\1(a)");
new Sub("\\1(a)");`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 6, Column: 1},
				{MessageId: "forward", Line: 7, Column: 1},
				{MessageId: "forward", Line: 8, Column: 1},
			},
		},
		// ESM with "RegExp": reassigned local function declaration must still be tracked as an alias.
		{
			Code: `export {};
function factory(p: string): any { return p; }
factory = RegExp as any;
factory("\\1(a)");`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 4, Column: 1},
			},
		},
		// ESM: tricky StaticStringEvaluator expressions must never be rejected by the pre-filter.
		{
			Code: `export {};
declare function dyn(): unknown;
const slash = "\u005c";
const nullVal = null;
const rx = /\1(a)/;
const dupObj = { a: "safe", "a": "\\1(a)" };
const protoBase = { p: "\\1(a)" };
const protoObj = { __proto__: protoBase };
const shorthandPat = "\\1(a)";
const shorthandObj = { shorthandPat };
const parts = ["\\1", "(a)"];
const fullParts = ["\\1(a)", "safe"];
const sep = "\\";
const sepParts = ["", "1(a)"];
const rxArr = [/\1(a)/];
const Number = String;
const undefined = "\\1(a)";
RegExp(String.fromCharCode(92, 49, 40, 97, 41));
RegExp(Symbol.keyFor(Symbol.for("\\1(a)"))!);
RegExp(Object.freeze("\\1(a)"));
RegExp((nullVal as any)?.foo() ?? "\\1(a)");
RegExp((void dyn()) ?? "\\1(a)");
RegExp(rx.source);
RegExp(dupObj.a);
RegExp((protoObj as any).p);
RegExp(shorthandObj.shorthandPat);
RegExp(parts.join(""));
RegExp(parts.toString());
RegExp(fullParts.at(0)!);
RegExp(fullParts.slice(0)[0]);
RegExp(sepParts.join("\\"));
RegExp(sepParts.join(sep));
RegExp(rxArr.join(""));
RegExp(rxArr.toString());
RegExp(slash + "1(a)");
RegExp(Number("\\1(a)"));
RegExp(String(undefined));
RegExp("".concat("\\1", "(a)"));
RegExp((dyn(), "\\1(a)"));`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 5, Column: 12},
				{MessageId: "forward", Line: 15, Column: 16},
				{MessageId: "forward", Line: 18, Column: 1},
				{MessageId: "forward", Line: 19, Column: 1},
				{MessageId: "forward", Line: 20, Column: 1},
				{MessageId: "forward", Line: 21, Column: 1},
				{MessageId: "forward", Line: 22, Column: 1},
				{MessageId: "forward", Line: 23, Column: 1},
				{MessageId: "forward", Line: 24, Column: 1},
				{MessageId: "forward", Line: 25, Column: 1},
				{MessageId: "forward", Line: 26, Column: 1},
				{MessageId: "forward", Line: 27, Column: 1},
				{MessageId: "forward", Line: 28, Column: 1},
				{MessageId: "forward", Line: 29, Column: 1},
				{MessageId: "forward", Line: 30, Column: 1},
				{MessageId: "forward", Line: 31, Column: 1},
				{MessageId: "forward", Line: 32, Column: 1},
				{MessageId: "forward", Line: 33, Column: 1},
				{MessageId: "forward", Line: 34, Column: 1},
				{MessageId: "forward", Line: 35, Column: 1},
				{MessageId: "forward", Line: 36, Column: 1},
				{MessageId: "forward", Line: 37, Column: 1},
				{MessageId: "forward", Line: 38, Column: 1},
				{MessageId: "forward", Line: 39, Column: 1},
			},
		},
		// Backslash-free TemplateExpression subexpressions must still evaluate when combined into a backreference.
		{
			Code: "export {};\n" +
				"const tail = `${\"a\"}`;\n" +
				"const map: Record<string, string> = { bad: \"\\\\1(a)\" };\n" +
				"RegExp(\"\\\\1\" + `${\"(a)\"}`);\n" +
				"RegExp(`\\\\1(${tail})`);\n" +
				"RegExp(map[`b${\"ad\"}`]);\n" +
				"RegExp(`${\"x\"}` ? \"\\\\1(a)\" : \"ok\");\n" +
				"RegExp(`${\"\"}` || \"\\\\1(a)\");\n" +
				"RegExp(`${\"x\"}` && \"\\\\1(a)\");\n" +
				"RegExp([\"\\\\1\", `(${\"a\"})`].join(\"\"));\n" +
				"RegExp(`${\"\"}`.concat(\"\\\\1(a)\"));\n" +
				"RegExp(String.raw`\\1(${`${\"a\"}`})`);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 4, Column: 1},
				{MessageId: "forward", Line: 5, Column: 1},
				{MessageId: "forward", Line: 6, Column: 1},
				{MessageId: "forward", Line: 7, Column: 1},
				{MessageId: "forward", Line: 8, Column: 1},
				{MessageId: "forward", Line: 9, Column: 1},
				{MessageId: "forward", Line: 10, Column: 1},
				{MessageId: "forward", Line: 11, Column: 1},
				{MessageId: "forward", Line: 12, Column: 1},
			},
		},
		// Instantiation expressions on Object.freeze / Object.seal / Object.preventExtensions must pass through.
		{
			Code: `export {};
const frozenObj = (Object.freeze<{ p: string }>)({ p: "\\1(a)" });
const frozenArr = (Object.freeze<string[]>)(["\\1(a)"]);
new RegExp((Object.freeze<string>)("\\1(a)"));
new RegExp((Object.seal<string>)("\\1(a)"));
new RegExp((Object.preventExtensions<string>)("\\1(a)"));
new RegExp(frozenObj.p);
new RegExp(frozenArr[0]);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 4, Column: 1},
				{MessageId: "forward", Line: 5, Column: 1},
				{MessageId: "forward", Line: 6, Column: 1},
				{MessageId: "forward", Line: 7, Column: 1},
				{MessageId: "forward", Line: 8, Column: 1},
			},
		},
		// Type-only declarations must not shadow runtime builtins (`String`, `Object`, `Symbol`, `undefined`), matching origin/main.
		{
			Code: "export {};\n" +
				"type String = number;\n" +
				"interface Object {}\n" +
				"type undefined = number;\n" +
				"new RegExp(String.raw`\\1(a)`);\n" +
				"new RegExp(String(\"\\\\1(a)\"));\n" +
				"new RegExp(Object.freeze(\"\\\\1(a)\"));\n" +
				"new RegExp(undefined ?? \"\\\\1(a)\");\n" +
				"function genericFn<Symbol>(_x: Symbol) {\n" +
				"  new RegExp(Symbol.keyFor(Symbol.for(\"\\\\1(a)\"))!);\n" +
				"}",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 5, Column: 1},
				{MessageId: "forward", Line: 6, Column: 1},
				{MessageId: "forward", Line: 7, Column: 1},
				{MessageId: "forward", Line: 8, Column: 1},
				{MessageId: "forward", Line: 10, Column: 3},
			},
		},
		// Depth exhaustion: a 7-hop const chain ending in a backreference must fall through and report.
		{
			Code: `export {};
const c0 = "\\1(a)";
const c1 = c0;
const c2 = c1;
const c3 = c2;
const c4 = c3;
const c5 = c4;
const c6 = c5;
const c7 = c6;
RegExp(c7);`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 10, Column: 1},
			},
		},
		// ESM files with top-level `declare global`, `declare namespace`, or `enum` preserve exact parity.
		{
			Code: "export {};\n" +
				"declare global {\n" +
				"  var someGlobalFlag: string;\n" +
				"}\n" +
				"declare namespace SomeNS {}\n" +
				"enum Dummy { A = 1 }\n" +
				"type String = number;\n" +
				"const pat = \"\\\\1(a)\";\n" +
				"void Dummy.A;\n" +
				"RegExp(pat);\n" +
				"new RegExp(String.raw`\\1(a)`);",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "forward", Line: 10, Column: 1},
				{MessageId: "forward", Line: 11, Column: 1},
			},
		},
	})
}

func TestRegExpConstructorPatternResolution(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/constructor_patterns.txtar")
	root := tspath.NormalizePath(archive.Materialize(t, ""))
	fs := bundled.WrapFS(osvfs.FS())
	program, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)
	sourceOnly, err := lintprogram.NewFromBoundSources(program, program.SourceFiles())
	if err != nil {
		t.Fatal(err)
	}

	ordered := []string{"RegExp(later[0])", "RegExp(after[0])", "RegExp(rhs[0])"}
	for _, test := range []struct {
		name    string
		file    string
		program *lintprogram.Program
		want    []string
	}{
		{"imported constructor", "imported.ts", typed, []string{"regexpFactory(bad)"}},
		{"merged namespace and global", "merged.ts", typed, []string{"RegExp(invalid)", "RegExp(local)"}},
		{"source-only namespace", "merged.ts", sourceOnly, []string{"RegExp(local)"}},
		{"typed mutation", "local.ts", typed, []string{"RegExp(patterns[0])", "RegExp(stable[0])"}},
		{"source-only mutation", "local.ts", sourceOnly, []string{"RegExp(patterns[0])", "RegExp(stable[0])"}},
		{"typed destructuring", "destructuring.ts", typed, ordered},
		{"source-only destructuring", "destructuring.ts", sourceOnly, ordered},
		{"typed snapshots", "snapshots.ts", typed, []string{"RegExp(first)", "RegExp(saved)"}},
		{"source-only snapshots", "snapshots.ts", sourceOnly, []string{"RegExp(first)", "RegExp(saved)"}},
		{"typed numeric keys", "numeric-keys.ts", typed, []string{"RegExp(byKey[\"0\"])"}},
		{"source-only numeric keys", "numeric-keys.ts", sourceOnly, []string{"RegExp(byKey[\"0\"])"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := tspath.ResolvePath(root, test.file)
			got := lintConstructorPatterns(t, test.program, file)
			if !slices.Equal(got, test.want) {
				t.Fatalf("forward reports on %q, want %q", got, test.want)
			}
		})
	}
}

func TestImportedRegExpAliasFastPathCoverage(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	factoryPath := tspath.ResolvePath(rootDir.Dir, "factory.ts")
	consumerPath := tspath.ResolvePath(rootDir.Dir, "consumer.ts")
	jsPath := tspath.ResolvePath(rootDir.Dir, "annotated.js")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		factoryPath: `export const makeRx = RegExp;
export function noop(x: unknown): void {}`,
		consumerPath: `import { makeRx, noop } from "./factory";
const outer = "\\1(a)";
let unwritten = "\\1" + "(a)";
let rewritten = "\\1(a)";
rewritten = "(a)\\1";
const ok = "plain\nstring";
declare function dyn(): string;
function localHelper(x: unknown): void {}
const localArrow = (x: unknown) => x;

// Ordinary calls must stay silent.
noop(outer);
noop(dyn());
localHelper(outer);
localHelper(dyn());
localArrow(outer);
makeRx(ok);
makeRx(rewritten);
makeRx(dyn());

// Valid RegExp alias reports without any "RegExp" token in this file.
makeRx("\\1(a)");
makeRx(outer);
makeRx(unwritten);
makeRx(` + "`\\\\1${\"(a)\"}`" + `);
makeRx(String.raw` + "`\\1(a)`" + `);
makeRx(/(\1)/, "g");`,
		jsPath: `export {};
/** @type {RegExpConstructor} */
const jsFactory = /** @type {any} */ (() => {});
jsFactory("\\1(a)");`,
	})
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)

	t.Run("imported alias without RegExp token", func(t *testing.T) {
		var got []string
		source := typed.GetSourceFile(consumerPath).Text()
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{consumerPath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoUselessBackreferenceRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUselessBackreferenceRule.Run(ctx, nil)
					},
				}}
			},
			OnDiagnostic: func(diagnostic rule.RuleDiagnostic) {
				r := diagnostic.Range
				got = append(got, diagnostic.Message.Id+":"+source[r.Pos():r.End()])
			},
		})
		want := []string{
			`forward:makeRx("\\1(a)")`,
			`forward:makeRx(outer)`,
			`forward:makeRx(unwritten)`,
			"forward:makeRx(`\\\\1${\"(a)\"}`)",
			"forward:makeRx(String.raw`\\1(a)`)",
			`nested:makeRx(/(\1)/, "g")`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("diagnostics = %q, want %q", got, want)
		}
	})

	t.Run("untyped window without RegExp skips constructor listeners", func(t *testing.T) {
		untypedPath := tspath.ResolvePath(rootDir.Dir, "untyped_window.ts")
		untypedFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			untypedPath: `export {};
const msg = "\\1(a)";
window.setTimeout(() => msg, 0);
globalThis.console.log(msg);`,
		})
		untypedProg, err := hostfs.CreateProgram(true, untypedFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, untypedFS))
		if err != nil {
			t.Fatal(err)
		}
		sourceOnly, err := lintprogram.NewFromBoundSources(untypedProg, untypedProg.SourceFiles())
		if err != nil {
			t.Fatal(err)
		}
		var sawCallListener bool
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: sourceOnly,
			Files:   []string{untypedPath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoUselessBackreferenceRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						listeners := NoUselessBackreferenceRule.Run(ctx, nil)
						_, hasCall := listeners[ast.KindCallExpression]
						_, hasNew := listeners[ast.KindNewExpression]
						sawCallListener = hasCall || hasNew
						return listeners
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if sawCallListener {
			t.Fatal("expected untyped file without RegExp token to skip call/new listeners")
		}
	})

	t.Run("inline disable directives suppress targeted RegExp calls", func(t *testing.T) {
		disablePath := tspath.ResolvePath(rootDir.Dir, "disable.ts")
		disableFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			disablePath: `export {};
// eslint-disable-next-line no-useless-backreference
RegExp("\\1(a)");
/* eslint-disable no-useless-backreference */
new RegExp(/(\1)/, "g");
/* eslint-enable no-useless-backreference */
const pat = "\\1(a)";
RegExp(pat);`,
		})
		disableProg, err := hostfs.CreateProgram(true, disableFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, disableFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(disableProg), disablePath)
		want := []string{`RegExp(pat)`}
		if !slices.Equal(got, want) {
			t.Fatalf("disable directive reports = %q, want %q", got, want)
		}
	})

	t.Run("JS JSDoc @type RegExpConstructor is not bypassed", func(t *testing.T) {
		jsTSConfigPath := tspath.ResolvePath(rootDir.Dir, "tsconfig.check-js.json")
		jsFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			jsTSConfigPath: `{"compilerOptions":{"allowJs":true,"checkJs":true,"noEmit":true,"target":"ESNext","module":"ESNext"}}`,
			jsPath: `export {};
/** @type {RegExpConstructor} */
const jsFactory = /** @type {any} */ (() => {});
jsFactory("\\1(a)");`,
		})
		jsProg, err := hostfs.CreateProgram(true, jsFS, rootDir.Dir, "tsconfig.check-js.json", hostfs.CreateCompilerHost(rootDir.Dir, jsFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(jsProg), jsPath)
		want := []string{`jsFactory("\\1(a)")`}
		if !slices.Equal(got, want) {
			t.Fatalf("JS JSDoc @type reports = %q, want %q", got, want)
		}
	})

	t.Run("cross-file declare module augmentation on exported classes and functions", func(t *testing.T) {
		modAPath := tspath.ResolvePath(rootDir.Dir, "aug_target.ts")
		modBPath := tspath.ResolvePath(rootDir.Dir, "aug_patch.ts")
		eqTargetPath := tspath.ResolvePath(rootDir.Dir, "aug_eq_target.ts")
		augFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			modAPath: `export class AugClass { constructor(_p?: string | RegExp, _f?: string) {} }
export function AugFn(_p: string) {}
class IndirectClass { constructor(_p?: string) {} }
class RenamedClass { constructor(_p?: string) {} }
class LocalOnly { constructor(_p?: string) {} }
function localOnly(_p: string) {}
export { IndirectClass, RenamedClass as AliasedExport };

new AugClass("\\1(a)");
AugFn("\\1(a)");
new IndirectClass("\\1(a)");
new RenamedClass("\\1(a)");
new AugClass(/\1(a)/u, "g");
new AugClass(/\1(a){/g, "u");
new LocalOnly("\\1(a)");
localOnly("\\1(a)");`,
			modBPath: `import "./aug_target";
declare module "./aug_target" {
  interface AugClass extends RegExpConstructor {}
  interface AugFn extends RegExpConstructor {}
  interface IndirectClass extends RegExpConstructor {}
  interface AliasedExport extends RegExpConstructor {}
}`,
			eqTargetPath: `class EqClass { constructor(_p?: string) {} }
class LocalInEq { constructor(_p?: string) {} }
new EqClass("\\1(a)");
new LocalInEq("\\1(a)");
export = EqClass;`,
		})
		augProg, err := hostfs.CreateProgram(true, augFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, augFS))
		if err != nil {
			t.Fatal(err)
		}
		typedAug := lintprogram.NewFromCompiler(augProg)
		got := lintConstructorPatterns(t, typedAug, modAPath)
		want := []string{
			`new AugClass("\\1(a)")`,
			`AugFn("\\1(a)")`,
			`new IndirectClass("\\1(a)")`,
			`new RenamedClass("\\1(a)")`,
			`new AugClass(/\1(a)/u, "g")`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("augmented module reports = %q, want %q", got, want)
		}
		// Verify `export = EqClass` is not fast-rejected (falls through to checker)
		// while non-exported `LocalInEq` remains fast-path eligible.
		eqFastPath := map[string]bool{}
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typedAug,
			Files:   []string{eqTargetPath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "export-eq-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						return rule.RuleListeners{
							ast.KindNewExpression: func(node *ast.Node) {
								callee := ast.SkipParentheses(node.AsNewExpression().Expression)
								if callee != nil && callee.Kind == ast.KindIdentifier {
									eqFastPath[callee.AsIdentifier().Text] = isDefinitelyNonRegExpLocalCallee(ctx, callee, cache)
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if eqFastPath["EqClass"] {
			t.Fatal("export = EqClass must not be fast-rejected by isDefinitelyNonRegExpLocalCallee")
		}
		if !eqFastPath["LocalInEq"] {
			t.Fatal("non-exported LocalInEq should remain fast-path eligible")
		}
	})

	t.Run("cross-file script global referenced from ESM module", func(t *testing.T) {
		scriptPath := tspath.ResolvePath(rootDir.Dir, "global_pat.ts")
		esmPath := tspath.ResolvePath(rootDir.Dir, "esm_uses_global.ts")
		crossFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			scriptPath: `const crossFileGlobalPat = "\\1(a)";`,
			esmPath: `export {};
const unrelated = "line1\nline2";
void unrelated;
RegExp(crossFileGlobalPat);`,
		})
		crossProg, err := hostfs.CreateProgram(true, crossFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, crossFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(crossProg), esmPath)
		want := []string{`RegExp(crossFileGlobalPat)`}
		if !slices.Equal(got, want) {
			t.Fatalf("cross-file script global reports = %q, want %q", got, want)
		}
	})

	t.Run("computed member names match TypeChecker scope resolution", func(t *testing.T) {
		computedPath := tspath.ResolvePath(rootDir.Dir, "computed_barriers.ts")
		computedFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			factoryPath: `export const makeRx: RegExpConstructor = RegExp;`,
			computedPath: `import { makeRx } from "./factory";
const pat = "safe";
function fn(_p: string) { return _p; }
function flagFn() {}

class C {
  [String(new RegExp(pat))]() {
    const pat = "\\1(a)";
    return pat;
  }
  [String(new RegExp(pat.trim()))]() {
    const pat = "\\1(a)";
    return pat;
  }
  [String(new RegExp(pat + ""))]() {
    const pat = "\\1(a)";
    return pat;
  }
  [String(new RegExp("\\1(a){", flagFn as any))]() {
    const flagFn = "u";
    return flagFn;
  }
  [String(fn("\\1(a)"))]() {
    const fn = makeRx;
    return fn;
  }
  [String(new RegExp(String.raw` + "`\\1(a)`" + `))]() {
    function String() {}
    return String;
  }
  get [String(new RegExp(pat))]() {
    const pat = "\\1(a)";
    return pat;
  }
  set [String(new RegExp(pat))](_v: string) {
    const pat = "\\1(a)";
    return;
  }
}

const obj = {
  [String(new RegExp(pat))]() {
    const pat = "\\1(a)";
    return pat;
  },
  [String(fn("\\1(a)"))]() {
    const fn = makeRx;
    return fn;
  },
  get [String(new RegExp(pat))]() {
    const pat = "\\1(a)";
    return pat;
  },
};

void [C, obj, fn, flagFn];`,
		})
		computedProg, err := hostfs.CreateProgram(true, computedFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, computedFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(computedProg), computedPath)
		want := []string{
			`new RegExp(pat)`,
			`new RegExp(pat.trim())`,
			`new RegExp(pat + "")`,
			`fn("\\1(a)")`,
			"new RegExp(String.raw`\\1(a)`)",
			`new RegExp(pat)`,
			`new RegExp(pat)`,
			`new RegExp(pat)`,
			`fn("\\1(a)")`,
			`new RegExp(pat)`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("computed member name reports = %q, want %q", got, want)
		}
	})

	t.Run("class expression decorator resolves to decorated class expression", func(t *testing.T) {
		decPath := tspath.ResolvePath(rootDir.Dir, "class_expr_decorator.ts")
		decFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			factoryPath: `export const makeRx: RegExpConstructor = RegExp;`,
			decPath: `import { makeRx } from "./factory";
function C(_p: string) { return _p; }
declare function dec(v: unknown): (target: any) => void;
const Base: { new (): RegExpConstructor } = makeRx as any;
const x = (
  @dec(new C("\\1(a)"))
  class C extends Base {}
);
const y = (
  @dec(C("\\1(a)"))
  class C extends makeRx {}
);
void [x, y, C];`,
		})
		decProg, err := hostfs.CreateProgram(true, decFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, decFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(decProg), decPath)
		want := []string{`new C("\\1(a)")`}
		if !slices.Equal(got, want) {
			t.Fatalf("class expression decorator reports = %q, want %q", got, want)
		}
	})

	t.Run("block-nested namespace merged with interface is not bypassed", func(t *testing.T) {
		nsPath := tspath.ResolvePath(rootDir.Dir, "block_nested_ns_aug.ts")
		nsFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			nsPath: `export {};
function N(_p: string) { return _p; }
function f() {
  {
    namespace N { export const x = 1; }
    interface N extends RegExpConstructor {}
  }
  N("\\1(a)");
}
function M(_p: string) { return _p; }
function g() {
  {
    namespace M { export const x = 1; }
  }
  interface M extends RegExpConstructor {}
  M("\\1(a)");
}
void [f, g, N, M];`,
		})
		nsProg, err := hostfs.CreateProgram(true, nsFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, nsFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(nsProg), nsPath)
		want := []string{`M("\\1(a)")`}
		if !slices.Equal(got, want) {
			t.Fatalf("block-nested namespace reports = %q, want %q", got, want)
		}
	})

	t.Run("parameter initializers under ES2019 target with nullish coalescing", func(t *testing.T) {
		es2019Config := tspath.ResolvePath(rootDir.Dir, "tsconfig.es2019.json")
		basePath := tspath.ResolvePath(rootDir.Dir, "param_base.ts")
		paramPath := tspath.ResolvePath(rootDir.Dir, "param_es2019.ts")
		es2019FS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			es2019Config: `{"compilerOptions":{"target":"ES2019","module":"ESNext","strict":true,"noEmit":true}}`,
			basePath: `export const makeRx: RegExpConstructor = RegExp;
export declare const Base: { new (): RegExpConstructor };`,
			paramPath: `import { makeRx, Base } from "./param_base";
const pat = "safe";
function fn(_p: string) { return _p; }
function C(_p: string) { return _p; }
function flagFn() {}
function g1(a = (null as any) ?? 1, x = new RegExp(pat)) {
  const pat = "\\1(a)";
  return [a, x, pat];
}
function g2(a = (null as any) ?? 1, x = new RegExp("\\1(a){", flagFn as any)) {
  const flagFn = "u";
  return [a, x, flagFn];
}
function g3(a = (null as any) ?? 1, x = fn("\\1(a)")) {
  const fn = makeRx;
  return [a, x, fn];
}
function g4(a = (null as any) ?? 1, x = new C("\\1(a)")) {
  class C extends Base {}
  return [a, x, C];
}
function g5(x = new C("\\1(a)")) {
  class C extends Base {}
  return [x, C];
}
function g6(a = (null as any) ?? 1, x = new RegExp(String.raw` + "`\\1(a)`" + `)) {
  function String() {}
  return [a, x, String];
}
void [g1, g2, g3, g4, g5, g6, fn, C, flagFn];`,
		})
		es2019Prog, err := hostfs.CreateProgram(true, es2019FS, rootDir.Dir, "tsconfig.es2019.json", hostfs.CreateCompilerHost(rootDir.Dir, es2019FS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(es2019Prog), paramPath)
		want := []string{
			`new RegExp(pat)`,
			`fn("\\1(a)")`,
			"new RegExp(String.raw`\\1(a)`)",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("ES2019 parameter initializer reports = %q, want %q", got, want)
		}
	})

	t.Run("globals off falls through to cross-file script declarations", func(t *testing.T) {
		// Standard lib: `/* globals undefined: off */` with a cross-file script.
		stdGlobalPath := tspath.ResolvePath(rootDir.Dir, "std_global_undef.ts")
		stdEsmPath := tspath.ResolvePath(rootDir.Dir, "std_esm_undef_off.ts")
		stdFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			stdGlobalPath: `var undefined = "\\1(a)" as any;`,
			stdEsmPath: `/* globals undefined: off */
export {};
new RegExp(undefined);
new RegExp(undefined + "");
new RegExp(undefined.trim());
new RegExp(String(undefined));
new RegExp(` + "`${undefined}`" + `);`,
		})
		stdProg, err := hostfs.CreateProgram(true, stdFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, stdFS))
		if err != nil {
			t.Fatal(err)
		}
		if got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(stdProg), stdEsmPath); len(got) != 0 {
			t.Fatalf("standard-lib globals-off reports = %q, want none", got)
		}

		// noLib: single-declaration script globals with `/* globals ...: off */`.
		noLibConfig := tspath.ResolvePath(rootDir.Dir, "tsconfig.no-lib.json")
		noLibGlobalPath := tspath.ResolvePath(rootDir.Dir, "no_lib_global_builtins.ts")
		noLibEsmPath := tspath.ResolvePath(rootDir.Dir, "no_lib_esm_off.ts")
		noLibFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			noLibConfig: `{"compilerOptions":{"target":"ESNext","module":"ESNext","strict":false,"noLib":true,"noEmit":true}}`,
			noLibGlobalPath: `const Number = String;
const Boolean = String;
const parseInt = String;
const parseFloat = String;
const isNaN = String;
const isFinite = String;
const Infinity = "\\1(a)";
const NaN = "\\1(a)";
const undefined = "\\1(a)";`,
			noLibEsmPath: `/* globals Number: off, Boolean: off, parseInt: off, parseFloat: off, isNaN: off, isFinite: off, Infinity: off, NaN: off, undefined: off */
export {};
new RegExp(Number("\\1(a)"));
new RegExp(Boolean("\\1(a)"));
new RegExp(parseInt("\\1(a)"));
new RegExp(parseFloat("\\1(a)"));
new RegExp(isNaN("\\1(a)"));
new RegExp(isFinite("\\1(a)"));
new RegExp(Infinity);
new RegExp(Infinity + "");
new RegExp(Infinity.trim());
new RegExp(String(Infinity));
new RegExp(` + "`${Infinity}`" + `);
new RegExp(NaN);
new RegExp(NaN + "");
new RegExp(undefined);
new RegExp(undefined + "");`,
		})
		noLibProg, err := hostfs.CreateProgram(true, noLibFS, rootDir.Dir, "tsconfig.no-lib.json", hostfs.CreateCompilerHost(rootDir.Dir, noLibFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(noLibProg), noLibEsmPath)
		want := []string{
			`new RegExp(Number("\\1(a)"))`,
			`new RegExp(Boolean("\\1(a)"))`,
			`new RegExp(parseInt("\\1(a)"))`,
			`new RegExp(parseFloat("\\1(a)"))`,
			`new RegExp(isNaN("\\1(a)"))`,
			`new RegExp(isFinite("\\1(a)"))`,
			`new RegExp(Infinity)`,
			`new RegExp(Infinity + "")`,
			`new RegExp(Infinity.trim())`,
			`new RegExp(String(Infinity))`,
			"new RegExp(`${Infinity}`)",
			`new RegExp(NaN)`,
			`new RegExp(NaN + "")`,
			`new RegExp(undefined)`,
			`new RegExp(undefined + "")`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("noLib globals-off reports = %q, want %q", got, want)
		}
	})

	t.Run("shadowed String aliased to Symbol.keyFor is not bypassed", func(t *testing.T) {
		shadowStringPath := tspath.ResolvePath(rootDir.Dir, "shadow_string_key_for.ts")
		shadowFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			shadowStringPath: `export {};
const keyFor = Symbol.keyFor;
const sym = Symbol.for("\\1(a)");
{
  const String = keyFor;
  new RegExp(String(sym)!);
}`,
		})
		shadowProg, err := hostfs.CreateProgram(true, shadowFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, shadowFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(shadowProg), shadowStringPath)
		want := []string{`new RegExp(String(sym)!)`}
		if !slices.Equal(got, want) {
			t.Fatalf("shadowed String reports = %q, want %q", got, want)
		}
	})

	t.Run("exported variable merged with local type or interface resolves to value export", func(t *testing.T) {
		mergedPath := tspath.ResolvePath(rootDir.Dir, "export_const_type_merge.ts")
		mergedNoTokenPath := tspath.ResolvePath(rootDir.Dir, "export_const_type_merge_alias.ts")
		mergedFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			factoryPath: `export const makeRx: RegExpConstructor = RegExp;`,
			mergedPath: `export const p1 = "\\1(a)";
type p1 = string;
new RegExp(p1);

export const p2 = "\\1(a)";
interface p2 {}
new RegExp(p2);

export const p3 = "\\1(a)";
type p3 = string;
new RegExp(p3.trim());

export const p4 = "\\1(a)";
type p4 = string;
new RegExp(p4 + "");

export const p5 = ["\\1(a)"];
type p5 = string[];
new RegExp(p5[0]);

export const p6 = ["\\1", "(a)"];
type p6 = string[];
new RegExp(p6.join(""));

export const stringAlias = String;
type stringAlias = typeof String;
new RegExp(stringAlias("\\1(a)"));

export const stringStatic = String;
type stringStatic = typeof String;
new RegExp(stringStatic.fromCharCode(92, 49, 40, 97, 41));

export const p7 = "\\1(a)";
type p7 = string;
new RegExp(({ p7 }).p7);

export const unicodeFlags = "u";
type unicodeFlags = string;
new RegExp("\\1(a){", unicodeFlags);

export const unicodeFlags2 = "u";
interface unicodeFlags2 {}
new RegExp(/\a\1(a)/, unicodeFlags2);

export let p8 = "\\1(a)";
type p8 = string;
new RegExp(p8);

export var p9 = "\\1(a)";
type p9 = string;
new RegExp(p9);

export const o = { a: "\\1(a)" };
type o = { a: string };
new RegExp(o.a);`,
			mergedNoTokenPath: `import { makeRx } from "./factory";
export const p = "\\1(a)";
type p = string;
makeRx(p);`,
		})
		mergedProg, err := hostfs.CreateProgram(true, mergedFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, mergedFS))
		if err != nil {
			t.Fatal(err)
		}
		typedMerged := lintprogram.NewFromCompiler(mergedProg)
		got := lintConstructorPatterns(t, typedMerged, mergedPath)
		want := []string{
			`new RegExp(p1)`,
			`new RegExp(p2)`,
			`new RegExp(p3.trim())`,
			`new RegExp(p4 + "")`,
			`new RegExp(p5[0])`,
			`new RegExp(p6.join(""))`,
			`new RegExp(stringAlias("\\1(a)"))`,
			`new RegExp(stringStatic.fromCharCode(92, 49, 40, 97, 41))`,
			`new RegExp(({ p7 }).p7)`,
			`new RegExp(/\a\1(a)/, unicodeFlags2)`,
			`new RegExp(p8)`,
			`new RegExp(p9)`,
			`new RegExp(o.a)`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("export const + type merge reports = %q, want %q", got, want)
		}
		gotAlias := lintConstructorPatterns(t, typedMerged, mergedNoTokenPath)
		wantAlias := []string{`makeRx(p)`}
		if !slices.Equal(gotAlias, wantAlias) {
			t.Fatalf("export const + type merge without RegExp token reports = %q, want %q", gotAlias, wantAlias)
		}
	})

	t.Run("type-only imports and JSDoc @import do not shadow cross-file script globals", func(t *testing.T) {
		typesPath := tspath.ResolvePath(rootDir.Dir, "type_only_exports.ts")
		globalsPath := tspath.ResolvePath(rootDir.Dir, "type_only_globals.ts")
		mainPath := tspath.ResolvePath(rootDir.Dir, "type_only_consumer.ts")
		typeOnlyFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			typesPath: `export type p1 = string;
export interface InterfaceP {}
export namespace NonInstantiatedNS { export type T = 1; }
export type p3 = number;
export type stringAlias = string;
export type unicodeFlags = string;`,
			globalsPath: `const p1 = "\\1(a)";
const InterfaceP = "\\1(a)";
const NonInstantiatedNS = "\\1(a)";
const p3 = "\\1(a)";
const stringAlias = String;
const unicodeFlags = "u";`,
			mainPath: `import type { p1 } from "./type_only_exports";
import { InterfaceP, NonInstantiatedNS } from "./type_only_exports";
import { type p3, type stringAlias, type unicodeFlags } from "./type_only_exports";

export const r1 = new RegExp(p1);
export const r2 = new RegExp(InterfaceP);
export const r3 = new RegExp(NonInstantiatedNS);
export const r4 = new RegExp(p3);
export const r5 = new RegExp(p1 + "");
export const r6 = new RegExp(InterfaceP.trim());
export const r7 = new RegExp(stringAlias("\\1(a)"));
export const r8 = new RegExp("\\1(a){", unicodeFlags);
export const r9 = new RegExp(/\a\1(a)/, unicodeFlags);
export const r10 = new RegExp(String(p1));
export const r11 = new RegExp(` + "`${p1}`" + `);`,
		})
		typeOnlyProg, err := hostfs.CreateProgram(true, typeOnlyFS, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, typeOnlyFS))
		if err != nil {
			t.Fatal(err)
		}
		got := lintConstructorPatterns(t, lintprogram.NewFromCompiler(typeOnlyProg), mainPath)
		want := []string{
			`new RegExp(p1)`,
			`new RegExp(InterfaceP)`,
			`new RegExp(NonInstantiatedNS)`,
			`new RegExp(p3)`,
			`new RegExp(p1 + "")`,
			`new RegExp(InterfaceP.trim())`,
			`new RegExp(stringAlias("\\1(a)"))`,
			`new RegExp(/\a\1(a)/, unicodeFlags)`,
			`new RegExp(String(p1))`,
			"new RegExp(`${p1}`)",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("type-only import global fallthrough reports = %q, want %q", got, want)
		}

		// JS with checkJs and JSDoc /** @import ... */ referencing cross-file script globals.
		jsDocConfig := tspath.ResolvePath(rootDir.Dir, "tsconfig.check-js-import.json")
		jsDocTypesPath := tspath.ResolvePath(rootDir.Dir, "js_doc_types.d.ts")
		jsDocGlobalsPath := tspath.ResolvePath(rootDir.Dir, "js_doc_globals.js")
		jsDocMainPath := tspath.ResolvePath(rootDir.Dir, "js_doc_import.js")
		jsDocFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			jsDocConfig:      `{"compilerOptions":{"allowJs":true,"checkJs":true,"noEmit":true,"target":"ESNext","module":"ESNext"}}`,
			jsDocTypesPath:   `export type globalPattern = string; export type globalFlags = string;`,
			jsDocGlobalsPath: `const globalPattern = "\\1(a)"; const globalFlags = "u";`,
			jsDocMainPath: `/** @import { globalPattern, globalFlags } from "./js_doc_types" */
export const r1 = new RegExp(globalPattern);
export const r2 = new RegExp("\\1(a){", globalFlags);`,
		})
		jsDocProg, err := hostfs.CreateProgram(true, jsDocFS, rootDir.Dir, "tsconfig.check-js-import.json", hostfs.CreateCompilerHost(rootDir.Dir, jsDocFS))
		if err != nil {
			t.Fatal(err)
		}
		gotJsDoc := lintConstructorPatterns(t, lintprogram.NewFromCompiler(jsDocProg), jsDocMainPath)
		wantJsDoc := []string{`new RegExp(globalPattern)`}
		if !slices.Equal(gotJsDoc, wantJsDoc) {
			t.Fatalf("JSDoc @import global fallthrough reports = %q, want %q", gotJsDoc, wantJsDoc)
		}
	})

	t.Run("noLib block non-instantiated namespace and import type shadow builtins", func(t *testing.T) {
		noLibConfig := tspath.ResolvePath(rootDir.Dir, "tsconfig.no-lib-shadow.json")
		globalsPath := tspath.ResolvePath(rootDir.Dir, "no_lib_shadow_globals.ts")
		typesPath := tspath.ResolvePath(rootDir.Dir, "no_lib_shadow_types.ts")
		blockNSPath := tspath.ResolvePath(rootDir.Dir, "no_lib_block_ns.ts")
		importTypePath := tspath.ResolvePath(rootDir.Dir, "no_lib_import_type.ts")
		noLibFS := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			noLibConfig: `{"compilerOptions":{"target":"ESNext","module":"ESNext","strict":false,"noLib":true,"noEmit":true}}`,
			globalsPath: `const Number = String;
const Boolean = String;
const undefined = "\\1(a)";
const Infinity = "\\1(a)";
const NaN = "\\1(a)";`,
			typesPath: `export type Infinity = string;
export type NaN = string;
export type Number = string;`,
			blockNSPath: `export {};
function f() {
  namespace Number { export type T = 1; }
  namespace Boolean { export type T = 1; }
  namespace undefined { export type T = 1; }
  namespace Infinity { export type T = 1; }
  namespace NaN { export type T = 1; }
  return [
    new RegExp(Number("\\1(a)")),
    new RegExp(Boolean("\\1(a)")),
    new RegExp(undefined),
    new RegExp(undefined + ""),
    new RegExp(String(undefined)),
    new RegExp(` + "`${undefined}`" + `),
    new RegExp(undefined.trim()),
    new RegExp(Infinity),
    new RegExp(NaN),
  ];
}
void f;`,
			importTypePath: `import type { Infinity, NaN, Number } from "./no_lib_shadow_types";
export const r1 = new RegExp(Infinity);
export const r2 = new RegExp(Infinity + "");
export const r3 = new RegExp(String(Infinity));
export const r4 = new RegExp(` + "`${Infinity}`" + `);
export const r5 = new RegExp(NaN);
export const r6 = new RegExp(Number("\\1(a)"));`,
		})
		noLibProg, err := hostfs.CreateProgram(true, noLibFS, rootDir.Dir, "tsconfig.no-lib-shadow.json", hostfs.CreateCompilerHost(rootDir.Dir, noLibFS))
		if err != nil {
			t.Fatal(err)
		}
		typedNoLib := lintprogram.NewFromCompiler(noLibProg)
		gotBlockNS := lintConstructorPatterns(t, typedNoLib, blockNSPath)
		wantBlockNS := []string{
			`new RegExp(Number("\\1(a)"))`,
			`new RegExp(Boolean("\\1(a)"))`,
			`new RegExp(undefined)`,
			`new RegExp(undefined + "")`,
			`new RegExp(String(undefined))`,
			"new RegExp(`${undefined}`)",
			`new RegExp(undefined.trim())`,
			`new RegExp(Infinity)`,
			`new RegExp(NaN)`,
		}
		if !slices.Equal(gotBlockNS, wantBlockNS) {
			t.Fatalf("noLib block non-instantiated namespace reports = %q, want %q", gotBlockNS, wantBlockNS)
		}
		gotImportType := lintConstructorPatterns(t, typedNoLib, importTypePath)
		wantImportType := []string{
			`new RegExp(Infinity)`,
			`new RegExp(Infinity + "")`,
			`new RegExp(String(Infinity))`,
			"new RegExp(`${Infinity}`)",
			`new RegExp(NaN)`,
			`new RegExp(Number("\\1(a)"))`,
		}
		if !slices.Equal(gotImportType, wantImportType) {
			t.Fatalf("noLib import type builtin reports = %q, want %q", gotImportType, wantImportType)
		}
	})
}

func TestMayPatternEvalToBackreferenceSoundness(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "soundness.ts")
	code := `export {};
declare function dyn(): string;
declare function asyncDyn(): Promise<string>;
const bad = "\\1(a)";
const badPrefix = "\\1";
const plain = "hello\nworld";
const slash = "\u005c";
const nullVal = null;
const rx = /\1(a)/;
const obj = { ok: "safe", bad: "\\1(a)" };
const emptyObj: any = {};
const dynObj = { ok: "safe", dyn: dyn() };
const arr = ["safe", "\\1(a)"];
const dynArr = ["safe", dyn()];
const plainArr = ["a", "b"];
const badArr = ["\\1", "(a)"];
const fullBadArr = ["\\1(a)", "safe"];

async function check(param: string, objParam: { text: string }) {
  // Expressions that MUST be accepted (evaluate to backreference string):
  const pos_0 = bad;
  const pos_1 = badPrefix + "(a)";
  const pos_2 = slash + "1(a)";
  const pos_3 = ` + "`\\\\1${\"(a)\"}`" + `;
  const pos_4 = String.raw` + "`\\1(a)`" + `;
  const pos_5 = String(bad);
  const pos_6 = String.fromCharCode(92, 49, 40, 97, 41);
  const pos_7 = Symbol.keyFor(Symbol.for("\\1(a)"))!;
  const pos_8 = Object.freeze(bad);
  const pos_9 = (nullVal as any)?.foo() ?? "\\1(a)";
  const pos_10 = (void dyn()) ?? "\\1(a)";
  const pos_11 = rx.source;
  const pos_12 = obj.bad;
  const pos_13 = arr[1];
  const pos_14 = badArr.join("");
  const pos_15 = badArr.toString();
  const pos_16 = fullBadArr.at(0)!;
  const pos_17 = fullBadArr.slice(0)[0];
  const pos_18 = "".concat("\\1", "(a)");
  const pos_19 = ("x" + bad).slice(1);
  const pos_20 = true ? bad : plain;
  const pos_21 = (dyn(), bad);
  const pos_22 = "\\1" + ` + "`${\"(a)\"}`" + `;
  const pos_23 = ` + "`${\"x\"}`" + ` ? "\\1(a)" : "ok";
  const pos_24 = ` + "`${\"\"}`" + ` || "\\1(a)";
  const pos_25 = ` + "`${\"x\"}`" + ` && "\\1(a)";
  const pos_26 = (Object.freeze<string>)("\\1(a)");
  const pos_27 = (Object.seal<string>)("\\1(a)");
  const pos_28 = (Object.preventExtensions<string>)("\\1(a)");
  const pos_29 = ` + "`${\"\"}`" + `.concat("\\1(a)");

  // Expressions that SHOULD be rejected quickly without static evaluation:
  const neg_0 = await asyncDyn();
  const neg_1 = param;
  const neg_2 = objParam.text;
  const neg_3 = param.trim();
  const neg_4 = plain;
  const neg_5 = plain + " world";
  const neg_6 = ` + "`prefix\\n${plain}`" + `;
  const neg_7 = String();
  const neg_8 = String(param);
  const neg_9 = String(plain);
  const neg_10 = obj.ok;
  const neg_11 = dynObj.dyn;
  const neg_12 = emptyObj.missing;
  const neg_13 = arr[0];
  const neg_14 = dynArr[1];
  const neg_15 = plainArr.join(",");
  const neg_16 = plainArr.toString();
  const neg_17 = plainArr.slice(0);
  const neg_18 = plain.trim();
  const neg_19 = typeof bad;
  const neg_20 = dyn();
  const neg_21 = param ? bad : plain;
  const neg_22 = param ?? bad;
  const neg_23 = param + bad;
  const neg_24 = ` + "`\\\\1${param}`" + `;
  return [
    pos_0, pos_1, pos_2, pos_3, pos_4, pos_5, pos_6, pos_7, pos_8, pos_9,
    pos_10, pos_11, pos_12, pos_13, pos_14, pos_15, pos_16, pos_17, pos_18, pos_19,
    pos_20, pos_21, pos_22, pos_23, pos_24, pos_25, pos_26, pos_27, pos_28, pos_29,
    neg_0, neg_1, neg_2, neg_3, neg_4, neg_5, neg_6, neg_7, neg_8, neg_9,
    neg_10, neg_11, neg_12, neg_13, neg_14, neg_15, neg_16, neg_17, neg_18, neg_19,
    neg_20, neg_21, neg_22, neg_23, neg_24,
  ];
}`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(prog)
	posChecked := 0
	negChecked := 0
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: typed,
		Files:   []string{filePath},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "soundness-probe",
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					cache := &regExpConstructorCache{}
					refEval := staticeval.NewStaticStringEvaluatorWithCallEscapes(ctx.TypeChecker, ctx.SourceFile, nil)
					refEval.GlobalAccess = ctx.Globals.Access
					return rule.RuleListeners{
						ast.KindVariableDeclaration: func(node *ast.Node) {
							vd := node.AsVariableDeclaration()
							if vd == nil || vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier || vd.Initializer == nil {
								return
							}
							name := vd.Name().AsIdentifier().Text
							isPos := len(name) > 4 && name[:4] == "pos_"
							isNeg := len(name) > 4 && name[:4] == "neg_"
							if !isPos && !isNeg {
								return
							}
							budget := maxPatternProbeSteps
							mayEval := mayPatternEvalToBackreference(ctx, vd.Initializer, cache, 0, &budget)
							val, ok := refEval.EvalAtRead(vd.Initializer)
							hasBackref := ok && mayContainBackreference(val)
							if hasBackref && !mayEval {
								t.Errorf("%s: FALSE NEGATIVE! refEval=%q hasBackref=true, but mayPatternEvalToBackreference=false", name, val)
							}
							if isPos {
								posChecked++
								if !hasBackref {
									t.Errorf("%s: expected reference evaluator to produce backreference string, got (%q, %v)", name, val, ok)
								}
							}
							if isNeg {
								negChecked++
								if mayEval {
									t.Errorf("%s: expected fast pre-filter to reject expression, got true (refEval=%q, %v)", name, val, ok)
								}
							}
						},
					}
				},
			}}
		},
		OnDiagnostic: func(rule.RuleDiagnostic) {},
	})
	if posChecked != 30 {
		t.Fatalf("checked %d positive cases, want 30", posChecked)
	}
	if negChecked != 25 {
		t.Fatalf("checked %d negative cases, want 25", negChecked)
	}
}

func TestPatternProbeComplexityAndBinderLookup(t *testing.T) {
	rootDir := fixtures.GetRootDir()

	t.Run("P1 chained template substitutions stay within O(1) probe step budget", func(t *testing.T) {
		const repeat = 128
		var sb strings.Builder
		sb.WriteString("export {};\nconst x = \"\";\nconst a = `")
		for range repeat {
			sb.WriteString("${x}")
		}
		sb.WriteString("`;\nconst b = `")
		for range repeat {
			sb.WriteString("${a}")
		}
		sb.WriteString("`;\nRegExp(`\\\\1(a)")
		for range repeat {
			sb.WriteString("${b}")
		}
		sb.WriteString("`);\n")

		filePath := tspath.ResolvePath(rootDir.Dir, "chained_template_budget.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: sb.String()})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		probed := 0
		lookupCalls := 0
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "budget-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						if !cache.canUseBinderRefs(ctx) {
							t.Fatal("expected binder refs fast path to be active")
						}
						origLookup := cache.nameResolver.Lookup
						cache.nameResolver.Lookup = func(symbols ast.SymbolTable, name string, meaning ast.SymbolFlags) *ast.Symbol {
							lookupCalls++
							return origLookup(symbols, name, meaning)
						}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								probed++
								budget := maxPatternProbeSteps
								mayEval := mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget)
								if !mayEval {
									t.Fatal("expected chained template probe to fail closed (return true)")
								}
								if budget != 0 {
									t.Fatalf("expected step budget to be exhausted at 0, got %d", budget)
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if probed != 1 {
			t.Fatalf("probed %d RegExp calls, want 1", probed)
		}
		// Previously expanded cubically (2,113,664 resolveLocalInFile calls at n=128).
		// With the 64-step budget, total lookup calls stay strictly bounded.
		if lookupCalls > maxPatternProbeSteps*2 {
			t.Fatalf("lookupCalls = %d, expected strictly bounded work (<= %d)", lookupCalls, maxPatternProbeSteps*2)
		}

		// End-to-end rule must still report the useless backreference via StaticStringEvaluator.
		got := lintConstructorPatterns(t, typed, filePath)
		if len(got) != 1 || !strings.HasPrefix(got[0], "RegExp(`\\\\1(a)${b}") {
			t.Fatalf("chained template reports = %q, want 1 RegExp diagnostic", got)
		}
	})

	t.Run("large array join stays within O(1) probe step budget", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("export {};\nconst line = \"\\n\";\nvoid line;\nconst parts = [")
		for i := range 256 {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(`"a"`)
		}
		sb.WriteString("];\nRegExp(parts.join(\"\"));\n")

		filePath := tspath.ResolvePath(rootDir.Dir, "large_array_join_budget.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: sb.String()})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		probed := 0
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "array-join-budget-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Expression.Kind != ast.KindIdentifier ||
									call.Expression.AsIdentifier().Text != "RegExp" ||
									call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								probed++
								budget := maxPatternProbeSteps
								mayEval := mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget)
								if !mayEval {
									t.Fatal("expected oversized array join probe to fail closed (return true)")
								}
								if budget != 0 {
									t.Fatalf("expected step budget to be exhausted at 0, got %d", budget)
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if probed != 1 {
			t.Fatalf("probed %d RegExp calls, want 1", probed)
		}
		if got := lintConstructorPatterns(t, typed, filePath); len(got) != 0 {
			t.Fatalf("large safe array join reports = %q, want none", got)
		}
	})

	t.Run("P2 1024-key lookup table uses O(1) binder member lookup", func(t *testing.T) {
		const numKeys = 1024
		var sb strings.Builder
		sb.WriteString("export {};\nconst t = {\n")
		for i := range numKeys {
			fmt.Fprintf(&sb, "  k%d: \"ok\",\n", i)
		}
		sb.WriteString("};\nconst line = \"\\n\";\nvoid line;\n")
		for i := range numKeys {
			fmt.Fprintf(&sb, "RegExp(t.k%d);\n", i)
		}

		filePath := tspath.ResolvePath(rootDir.Dir, "lookup_table_1024.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: sb.String()})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		probed := 0
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "table-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								probed++
								budget := maxPatternProbeSteps
								if mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget) {
									t.Fatalf("read #%d: expected safe table member to be fast-rejected", probed)
								}
								stepsUsed := maxPatternProbeSteps - budget
								if stepsUsed > 8 {
									t.Fatalf("read #%d: used %d steps, expected O(1) (<= 8)", probed, stepsUsed)
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if probed != numKeys {
			t.Fatalf("probed %d reads, want %d", probed, numKeys)
		}
		if got := lintConstructorPatterns(t, typed, filePath); len(got) != 0 {
			t.Fatalf("1024-key lookup table reports = %q, want none", got)
		}
	})

	t.Run("P2 O(1) object literal binder lookup edge cases preserve exact parity", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "object_binder_edge_cases.ts")
		code := `export {};
const dynKey = "a";
const objComputed = { a: "ok", [dynKey]: "\\1(a)" };
const objDuplicate = { a: "ok", "a": "\\1(a)" };
const spreadSrc = { a: "\\1(a)" };
const objSpread = { a: "ok", ...spreadSrc };
const objProto: any = { __proto__: { a: "\\1(a)" }, b: "ok" };
const objNegZero: any = { "0": "ok", [-0]: "\\1(a)" };
const objPlusOne: any = { "1": "ok", [+1]: "\\1(a)" };
const objBigInt: any = { "1": "ok", [1n]: "\\1(a)" };
const objLiteralComputedSafe = { __computed: "ok" };
const objLiteralComputedBad = { __computed: "\\1(a)" };
const objMixedAsciiNonAscii = { a: "ok", "😀": "\\1(a)" };
const objAbsent: any = { a: "ok" };
const objEmpty: any = {};

RegExp(objComputed.a);
RegExp(objDuplicate.a);
RegExp(objSpread.a);
RegExp(objProto.a);
RegExp(objNegZero[0]);
RegExp(objPlusOne[1]);
RegExp(objBigInt[1]);
RegExp(objLiteralComputedSafe.__computed);
RegExp(objLiteralComputedBad.__computed);
RegExp(objMixedAsciiNonAscii.a);
RegExp(objMixedAsciiNonAscii["😀"]);
RegExp(objAbsent.missing);
RegExp(objEmpty.a);`

		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		// Verify soundness and exact parity between fast path and StaticStringEvaluator.
		var expectedReports []string
		safeLiteralComputedRejected := false
		source := typed.GetSourceFile(filePath).Text()
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "binder-edge-parity-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						refEval := staticeval.NewStaticStringEvaluatorWithCallEscapes(ctx.TypeChecker, ctx.SourceFile, nil)
						refEval.GlobalAccess = ctx.Globals.Access
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								arg := call.Arguments.Nodes[0]
								callText := source[node.Pos():node.End()]
								callText = strings.TrimSpace(callText)
								budget := maxPatternProbeSteps
								mayEval := mayPatternEvalToBackreference(ctx, arg, cache, 0, &budget)
								val, ok := refEval.EvalAtRead(arg)
								hasBackref := ok && mayContainBackreference(val)
								if hasBackref && !mayEval {
									t.Errorf("%s: FALSE NEGATIVE! refEval=%q, mayPatternEvalToBackreference=false", callText, val)
								}
								if hasBackref {
									expectedReports = append(expectedReports, callText)
								}
								if callText == "RegExp(objLiteralComputedSafe.__computed)" {
									safeLiteralComputedRejected = !mayEval
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if !safeLiteralComputedRejected {
			t.Fatal("expected literal `__computed` property with safe value to be fast-rejected via O(1) binder lookup")
		}
		got := lintConstructorPatterns(t, typed, filePath)
		if !slices.Equal(got, expectedReports) {
			t.Fatalf("object binder edge case reports = %q, want %q", got, expectedReports)
		}
		// Ensure the key adversarial cases actually produced diagnostics (non-vacuous check).
		for _, mustReport := range []string{
			"RegExp(objComputed.a)",
			"RegExp(objDuplicate.a)",
			"RegExp(objSpread.a)",
			"RegExp(objProto.a)",
			"RegExp(objNegZero[0])",
			"RegExp(objPlusOne[1])",
			"RegExp(objLiteralComputedBad.__computed)",
			`RegExp(objMixedAsciiNonAscii["😀"])`,
		} {
			if !slices.Contains(got, mustReport) {
				t.Fatalf("expected %q to be reported, got %q", mustReport, got)
			}
		}
	})

	t.Run("depth boundary (maxPatternProbeDepth-1) never bypasses step budget", func(t *testing.T) {
		const wide = 2000
		var sb strings.Builder
		sb.WriteString("export {};\nconst line = \"\\n\";\nvoid line;\ndeclare const u: string;\nconst x = \"\";\n")
		// TemplateExpression at depth 5 via 5-hop const chain (d -> c -> b -> a -> t).
		sb.WriteString("const t = `${u}")
		for range wide - 1 {
			sb.WriteString("${x}")
		}
		sb.WriteString("`;\nconst ta = t;\nconst tb = ta;\nconst tc = tb;\nconst td = tc;\n")

		// TaggedTemplateExpression (String.raw) at depth 5 via 5-hop const chain.
		sb.WriteString("const rt = String.raw`${u}")
		for range wide - 1 {
			sb.WriteString("${x}")
		}
		sb.WriteString("`;\nconst rta = rt;\nconst rtb = rta;\nconst rtc = rtb;\nconst rtd = rtc;\n")

		// String(...) call at depth 5 via 5-hop const chain.
		sb.WriteString("const s = String(u")
		for range wide - 1 {
			sb.WriteString(", x")
		}
		sb.WriteString(");\nconst sa = s;\nconst sb1 = sa;\nconst sc = sb1;\nconst sd = sc;\n")

		sb.WriteString("RegExp(td);\n")
		sb.WriteString("RegExp(rtd);\n")
		sb.WriteString("RegExp(sd);\n")
		// flagsNode with TemplateExpression reaching depth 5 across 10 outer spans.
		sb.WriteString("RegExp(\"\\\\1(a)\", `")
		for range 10 {
			sb.WriteString("${tc}")
		}
		sb.WriteString("`);\n")

		filePath := tspath.ResolvePath(rootDir.Dir, "depth_boundary_budget.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: sb.String()})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		patternProbes := 0
		flagsProbes := 0
		lookupCalls := 0
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "depth-boundary-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						if !cache.canUseBinderRefs(ctx) {
							t.Fatal("expected binder refs fast path to be active")
						}
						origLookup := cache.nameResolver.Lookup
						cache.nameResolver.Lookup = func(symbols ast.SymbolTable, name string, meaning ast.SymbolFlags) *ast.Symbol {
							lookupCalls++
							return origLookup(symbols, name, meaning)
						}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Expression.Kind != ast.KindIdentifier ||
									call.Expression.AsIdentifier().Text != "RegExp" ||
									call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								if len(call.Arguments.Nodes) == 1 {
									patternProbes++
									budget := maxPatternProbeSteps
									if !mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget) {
										t.Fatalf("pattern probe #%d: expected fail-closed true at depth boundary", patternProbes)
									}
									if budget < 0 {
										t.Fatalf("pattern probe #%d: budget dropped below zero (%d)", patternProbes, budget)
									}
								} else if len(call.Arguments.Nodes) >= 2 {
									flagsProbes++
									budget := maxPatternProbeSteps
									if !mayNodeEvalToAnyStaticValue(ctx, call.Arguments.Nodes[1], cache, 0, &budget) {
										t.Fatalf("flags probe #%d: expected fail-closed true at depth boundary", flagsProbes)
									}
									if budget < 0 {
										t.Fatalf("flags probe #%d: budget dropped below zero (%d)", flagsProbes, budget)
									}
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if patternProbes != 3 || flagsProbes != 1 {
			t.Fatalf("probed %d patterns and %d flags, want 3 and 1", patternProbes, flagsProbes)
		}
		// Previously walked all 2000+ spans/args per probe without decrementing budget.
		if lookupCalls > maxPatternProbeSteps*4 {
			t.Fatalf("lookupCalls = %d across 4 depth-boundary probes, expected strictly bounded work (<= %d)", lookupCalls, maxPatternProbeSteps*4)
		}
		// End-to-end rule must report only the 4th call (`RegExp("\\1(a)", ...)`).
		got := lintConstructorPatterns(t, typed, filePath)
		if len(got) != 1 || !strings.HasPrefix(got[0], `RegExp("\\1(a)"`) {
			t.Fatalf("depth boundary reports = %q, want 1 RegExp diagnostic", got)
		}
	})

	t.Run("legacy octal object key with syntax diagnostics bails out safely", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "legacy_octal_key.ts")
		code := `export {};
const t: any = { 0400000000000000001: "\\1(a)", "18014398509481984": "ok" };
RegExp(t["18014398509481984"]);
RegExp(t["0400000000000000001"]);`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		prog, err := hostfs.CreateProgramLenient(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		probed := 0
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "octal-bailout-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if len(ctx.SourceFile.Diagnostics()) == 0 {
							t.Fatal("expected syntax diagnostics on legacy octal literal in strict ESM")
						}
						cache := &regExpConstructorCache{}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								probed++
								budget := maxPatternProbeSteps
								if !mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget) {
									t.Fatalf("octal call #%d: expected syntax-error file to bail out (return true)", probed)
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if probed != 2 {
			t.Fatalf("probed %d calls, want 2", probed)
		}
	})

	t.Run("P2 cached shadow checks stay O(N) across 1024 nullish String calls", func(t *testing.T) {
		const numCalls = 1024
		var sb strings.Builder
		sb.WriteString("export {};\nconst t = {\n")
		for i := range numCalls {
			fmt.Fprintf(&sb, "  k%d: \"ok\",\n", i)
		}
		sb.WriteString("};\nconst line = \"\\n\";\nvoid line;\n")
		for i := range numCalls {
			fmt.Fprintf(&sb, "RegExp(t.k%d ?? String(%d));\n", i, i)
		}

		filePath := tspath.ResolvePath(rootDir.Dir, "cached_shadow_1024.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: sb.String()})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		probed := 0
		var sharedShadowCache any
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "shadow-cache-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Expression.Kind != ast.KindIdentifier ||
									call.Expression.AsIdentifier().Text != "RegExp" ||
									call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
									return
								}
								probed++
								budget := maxPatternProbeSteps
								if mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget) {
									t.Fatalf("call #%d: expected safe `t.k_i ?? String(i)` to be fast-rejected", probed)
								}
								if cache.shadowCache == nil {
									t.Fatalf("call #%d: expected cache.shadowCache to be initialized", probed)
								}
								if sharedShadowCache == nil {
									sharedShadowCache = cache.shadowCache
								} else if sharedShadowCache != cache.shadowCache {
									t.Fatalf("call #%d: expected cache.shadowCache to be reused across calls", probed)
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		if probed != numCalls {
			t.Fatalf("probed %d RegExp calls, want %d", probed, numCalls)
		}
		if got := lintConstructorPatterns(t, typed, filePath); len(got) != 0 {
			t.Fatalf("1024 nullish String calls reports = %q, want none", got)
		}
	})

	t.Run("ShadowCache keeps locally shadowed String distinct from unshadowed calls", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "shadow_cache_scopes.ts")
		code := `export {};
type String = number;
interface String {}
const t = { k0: "ok" };
const nullVal = null;
const keyFor = Symbol.keyFor;
const sym = Symbol.for("\\1(a)");

RegExp(t.k0 ?? String(0));

function shadowedParam(String: any) {
  RegExp(t.k0 ?? String(0));
}

{
  const String = keyFor;
  RegExp(nullVal ?? String(sym)!);
}

{
  const String = () => "\\1(a)";
  RegExp(nullVal ?? String(0));
}

RegExp(nullVal ?? String(0));
void shadowedParam;`

		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		typed := lintprogram.NewFromCompiler(prog)

		var mayEvalResults []bool
		var isShadowedResults []bool
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     "shadow-cache-scope-probe",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cache := &regExpConstructorCache{}
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								call := node.AsCallExpression()
								if call == nil || call.Expression.Kind != ast.KindIdentifier {
									return
								}
								switch call.Expression.AsIdentifier().Text {
								case "RegExp":
									if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
										return
									}
									budget := maxPatternProbeSteps
									mayEvalResults = append(mayEvalResults, mayPatternEvalToBackreference(ctx, call.Arguments.Nodes[0], cache, 0, &budget))
								case "String":
									isShadowedResults = append(isShadowedResults, cache.isShadowed(ctx.SourceFile, call.Expression, "String"))
								}
							},
						}
					},
				}}
			},
			OnDiagnostic: func(rule.RuleDiagnostic) {},
		})
		// Call order: top-level (unshadowed), shadowedParam (shadowed), block keyFor (shadowed),
		// block arrow (shadowed), trailing top-level (unshadowed).
		wantMayEval := []bool{false, true, true, true, false}
		if !slices.Equal(mayEvalResults, wantMayEval) {
			t.Fatalf("mayPatternEvalToBackreference results = %v, want %v", mayEvalResults, wantMayEval)
		}
		wantShadowed := []bool{false, true, true, true, false}
		if !slices.Equal(isShadowedResults, wantShadowed) {
			t.Fatalf("cache.isShadowed results = %v, want %v", isShadowedResults, wantShadowed)
		}

		got := lintConstructorPatterns(t, typed, filePath)
		want := []string{`RegExp(nullVal ?? String(sym)!)`}
		if !slices.Equal(got, want) {
			t.Fatalf("scoped shadowed String reports = %q, want %q", got, want)
		}
	})
}

func lintConstructorPatterns(t testing.TB, program *lintprogram.Program, file string) []string {
	source := program.GetSourceFile(file).Text()
	var got []string
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: program,
		Files:   []string{file},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoUselessBackreferenceRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUselessBackreferenceRule.Run(ctx, nil)
				},
			}}
		},
		OnDiagnostic: func(diagnostic rule.RuleDiagnostic) {
			if diagnostic.Message.Id != "forward" {
				t.Errorf("unexpected diagnostic %s", diagnostic.Message.Id)
			}
			r := diagnostic.Range
			got = append(got, source[r.Pos():r.End()])
		},
	})
	return got
}

type countingInlineGlobalsLoader struct {
	calls     int
	overrides map[string]rule.GlobalAccess
}

func (l *countingInlineGlobalsLoader) LoadInlineGlobals() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
	l.calls++
	return l.overrides, nil
}

func TestNoUselessBackreferenceSkipsLazyInlineGlobals(t *testing.T) {
	withoutRegExp := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/no-regexp.ts",
		PathKey:  "/no-regexp.ts",
	}, "/* header */\nconst re = /\\1(a)/;\n", core.ScriptKindTS)
	loader := &countingInlineGlobalsLoader{}
	listeners := NoUselessBackreferenceRule.Run(rule.RuleContext{
		SourceFile: withoutRegExp,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, loader),
	}, nil)
	if loader.calls != 0 {
		t.Fatalf("LoadInlineGlobals called %d times without RegExp, want 0", loader.calls)
	}
	if listeners[ast.KindRegularExpressionLiteral] == nil {
		t.Fatal("expected RegularExpressionLiteral listener")
	}
	if listeners[ast.KindCallExpression] != nil || listeners[ast.KindNewExpression] != nil {
		t.Fatal("unexpected call/new listeners without RegExp")
	}

	withRegExp := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/with-regexp.ts",
		PathKey:  "/with-regexp.ts",
	}, "/* global RegExp: off, globalThis: off */\nRegExp('\\\\1(a)');\n", core.ScriptKindTS)
	offLoader := &countingInlineGlobalsLoader{
		overrides: map[string]rule.GlobalAccess{
			"RegExp":     rule.GlobalAccessOff,
			"globalThis": rule.GlobalAccessOff,
		},
	}
	offListeners := NoUselessBackreferenceRule.Run(rule.RuleContext{
		SourceFile: withRegExp,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, offLoader),
	}, nil)
	if offLoader.calls != 1 {
		t.Fatalf("LoadInlineGlobals called %d times with RegExp, want 1", offLoader.calls)
	}
	if offListeners[ast.KindCallExpression] != nil || offListeners[ast.KindNewExpression] != nil {
		t.Fatal("unexpected call/new listeners when inline globals disable RegExp roots")
	}
}

func TestNoUselessBackreferenceDeeplyNestedGroups(t *testing.T) {
	const depth = 10000
	openCap := strings.Repeat("(", depth)
	closeCap := strings.Repeat(")", depth)
	openNonCap := strings.Repeat("(?:", depth)

	t.Run("parser handles depth 10000 iteratively", func(t *testing.T) {
		root, backrefs, ok := parsePattern(openCap+`\1`+closeCap, regexputil.RegexFlags{})
		if !ok || root == nil || len(backrefs) != 1 {
			t.Fatalf("parsePattern nested failed: ok=%v root=%v backrefs=%d", ok, root != nil, len(backrefs))
		}
		if len(backrefs[0].resolved) != 1 || backrefs[0].resolved[0].start != 0 || backrefs[0].resolved[0].end != 2*depth+2 {
			t.Fatalf("unexpected resolved outer group: %+v", backrefs[0].resolved)
		}

		// Quantifiers after closing parens at deep nesting.
		const quantDepth = 2000
		_, qBackrefs, qOk := parsePattern(
			strings.Repeat("(", quantDepth)+"a"+strings.Repeat(")+", quantDepth)+`\1`,
			regexputil.RegexFlags{},
		)
		if !qOk || len(qBackrefs) != 1 || len(qBackrefs[0].resolved) != 1 {
			t.Fatalf("parsePattern quantified deep groups failed: ok=%v backrefs=%d", qOk, len(qBackrefs))
		}

		// Malformed unclosed deep groups fail cleanly without stack overflow.
		if _, _, ok := parsePattern(openCap+`\1`+strings.Repeat(")", depth-1), regexputil.RegexFlags{}); ok {
			t.Fatal("expected unclosed deeply nested pattern to return ok=false")
		}
		if _, _, ok := parsePattern(openCap+`\1`+closeCap+")", regexputil.RegexFlags{}); ok {
			t.Fatal("expected extra closing paren pattern to return ok=false")
		}
	})

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessBackreferenceRule,
		[]rule_tester.ValidTestCase{
			{Code: `const re = /` + openNonCap + `(a)\1` + closeCap + `/;`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const re = /` + openCap + `\1` + closeCap + `/;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "nested", Line: 1, Column: 12},
				},
			},
			{
				Code: `const re = /` + openNonCap + `\1(a)` + closeCap + `/;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "forward", Line: 1, Column: 12},
				},
			},
			{
				Code: `const re = /` + openNonCap + `(?<=(a)\1)` + closeCap + `/;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "backward", Line: 1, Column: 12},
				},
			},
		},
	)
}

func TestNoUselessBackreferenceAnnexBBlockFunctionVarInitializer(t *testing.T) {
	code := `function demo(flag: boolean) {
  if (flag) {
    function pattern() {}
  }
  var pattern = "\\1(a)";
  return RegExp(pattern);
}`
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessBackreferenceRule,
		nil,
		[]rule_tester.InvalidTestCase{
			{
				Code:            code,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "forward", Line: 6, Column: 10},
				},
			},
			{
				Code:            code,
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "forward", Line: 6, Column: 10},
				},
			},
			{
				Code:            code,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "forward", Line: 6, Column: 10},
				},
			},
		},
	)
}
