package new_for_builtins_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/new_for_builtins"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// TestNewForBuiltinsExtras locks in branches and edge shapes that the upstream
// test suite doesn't exercise. Inline comments describe the behavior each case
// protects so future refactors don't silently loosen the matching logic.
func TestNewForBuiltinsExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&new_for_builtins.NewForBuiltinsRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: optional calls that would require optional `new` are ignored ----
			jsValid("const value = (globalThis?.Array)();"),
			// ---- Dimension 4: optional chains remain visible through TS assertions ----
			tsValid("const value = (globalThis?.Array as any)();"),
			// ---- Dimension 4: dynamic element access is not a static builtin reference ----
			jsValid("const key = 'Array'; globalThis[key]();"),
			jsValid("const key = 'Intl'; globalThis[key].DateTimeFormat();"),
			jsValid("Object.assign(globalThis, {}).Array();"),
			// ---- Dimension 4: numeric element keys do not match builtin names ----
			jsValid("globalThis[0]();"),
			// ---- Dimension 4: computed destructuring with a dynamic key does not create an alias ----
			jsValid(lines(
				"const key = 'Array';",
				"const {[key]: A} = globalThis;",
				"A();",
			)),
			// ---- Dimension 4: spread/rest object shapes do not crash alias collection ----
			jsValid("const {...rest} = globalThis; rest.Array();"),
			// ---- Dimension 4: empty destructuring patterns do not crash alias collection ----
			jsValid("const {} = globalThis;"),
			// ---- Dimension 4: nested function parameters shadow globals with the same name ----
			jsValid(lines(
				"function outer() {",
				"\tfunction inner(Array) {",
				"\t\treturn Array();",
				"\t}",
				"}",
			)),
			// ---- Dimension 4: alias scope does not leak out of a block ----
			jsValid(lines(
				"{",
				"\tconst {Array: A} = globalThis;",
				"}",
				"A();",
			)),
			// ---- Dimension 4: inner bindings shadow a tracked outer alias ----
			jsValid(lines(
				"const {Array: A} = globalThis;",
				"{",
				"\tconst A = function() {};",
				"\tA();",
				"}",
			)),
			// ---- Dimension 4: function parameters shadow a tracked outer alias ----
			jsValid(lines(
				"function outer() {",
				"\tconst {Array: A} = globalThis;",
				"\tfunction inner(A) {",
				"\t\treturn A();",
				"\t}",
				"}",
			)),
			// ---- Dimension 4: for-initializer alias scope does not leak after the loop ----
			jsValid(lines(
				"for (const {Array: A} = globalThis; false;) {}",
				"A();",
			)),
			// ---- Dimension 4: aliases from non-global objects are not tracked ----
			jsValid(lines(
				"const {Array: A} = maybeGlobal;",
				"A();",
			)),
			// ---- Dimension 4: local global-object names shadow the real globals ----
			jsValid("const globalThis = {Array() {}}; globalThis.Array();"),
			// ---- Adversarial: hoisted declarations shadow calls before their declaration ----
			jsValid(lines(
				"function run() {",
				"\tArray();",
				"\tvar Array = function() {};",
				"}",
			)),
			// ---- Adversarial: catch and loop bindings are exact lexical shadows ----
			jsValid("try {} catch (Array) { Array(); }"),
			jsValid("for (const Map of values) { Map(); }"),
			// ---- Adversarial: declaration symbols beyond variables shadow builtins ----
			jsValid("function Array() {} Array();"),
			jsValid("class Map {} Map();"),
			jsValid("const holder = function Set() { return Set(); };"),
			jsValid("const Holder = class WeakMap { method() { return WeakMap(); } };"),
			// ---- Adversarial: imports using the builtin's exact name are local ----
			jsValid("import Array from 'array-package'; Array();"),
			jsValid("import * as Intl from 'intl-package'; Intl.DateTimeFormat();"),
			// ---- Adversarial: a later local globalThis declaration is still in scope ----
			jsValid(lines(
				"function run() {",
				"\tglobalThis.Array();",
				"\tconst globalThis = {Array() {}};",
				"}",
			)),
			jsValid(lines(
				"function run() {",
				"\tconst {Array: A} = globalThis;",
				"\tconst globalThis = {Array() {}};",
				"\tA();",
				"}",
			)),
			tsValid(lines(
				"namespace Intl { export const local = 1; }",
				"Intl.DateTimeFormat();",
			)),
			// A namespace shadows regardless of its content: unlike a bare
			// interface/type alias, upstream's scope analysis treats any
			// `namespace`/`module` declaration as capable of holding a value.
			tsValid(lines(
				"namespace Intl { export interface Local {} }",
				"Intl.DateTimeFormat();",
			)),
			// ---- Dimension 4: bare WebAssembly namespace aliases require WebAssembly global ----
			{
				Code: lines(
					"const WA = WebAssembly;",
					"WA.Module(buffer);",
					"WA.JSTag();",
					"new WA();",
				),
				FileName: "file.js",
			},
			// ---- Dimension 4: bare WebAssembly member aliases require WebAssembly global ----
			{
				Code: lines(
					"const Module = WebAssembly.Module;",
					"Module(buffer);",
				),
				FileName: "file.js",
			},
			// ---- Parameter properties shadow builtins inside the constructor ----
			tsValid("export class C { constructor(private Array: any) { Array(); } }"),
			tsValid("export class C { constructor(private globalThis: any) { globalThis.Array(); } }"),
			// ---- Sibling block-nested namespaces stay isolated ----
			tsValid("export {}; { namespace foo {} foo = Array; } { namespace foo {} foo(); }"),
			// ---- Modified global root disables tracking ----
			jsValid("Array = custom; Array();"),
			// N/A: private identifiers are not valid property names on global builtin references.
			// N/A: declaration/container forms do not apply; this rule targets CallExpression and NewExpression.
			// N/A: overload, abstract, and declare body-absent forms do not apply to call/new expressions.

			// ---- Real-user: #122 immutable Map import must shadow the builtin ----
			jsValid(lines(
				"import {Map as ImmutableMap} from 'immutable';",
				"const m = ImmutableMap();",
			)),
			// ---- Real-user: #917 Object identity guard remains allowed in nested expression ----
			jsValid("const isObject = value => value !== null && Object(value) === value;"),

			// Locks in upstream enforceNewExpression() arm 1: optional chain early return.
			jsValid("const value = globalThis?.Map();"),
			// Locks in upstream enforceCallExpression() arm 1: String wrapper reports without fix.
			jsValid("const value = String('test');"),
		},
		[]rule_tester.InvalidTestCase{
			tsDisallowInvalid(`const symbol = new Symbol<string>;`, `new Symbol<string>`, "Symbol", `const symbol = Symbol<string>();`),
			// Removing new must preserve statement boundaries, even when a
			// callback refers to a global alias declared after its body.
			disallowInvalid(
				"function run() { use()\nnew (root.Symbol)('value') } const root = globalThis; [1].forEach(run);",
				"new (root.Symbol)('value')", "Symbol",
				"function run() { use()\n;(root.Symbol)('value') } const root = globalThis; [1].forEach(run);",
			),
			disallowInvalid("use();\nnew (Symbol)('x')", "new (Symbol)('x')", "Symbol", "use();\n(Symbol)('x')"),
			disallowInvalid("use()\nnew /* keep */ Symbol('x')", "new /* keep */ Symbol('x')", "Symbol", "use()\n/* keep */ Symbol('x')"),
			disallowInvalid("if (ok) new (Symbol)('x')", "new (Symbol)('x')", "Symbol", "if (ok) (Symbol)('x')"),
			// Only a call in the unparenthesized callee needs grouping.
			disallowInvalid(
				`function run() { return new new root.Symbol("x").description.constructor("hello"); } const root = globalThis; [0].forEach(run);`,
				`new root.Symbol("x")`, "Symbol",
				`function run() { return new (root.Symbol("x")).description.constructor("hello"); } const root = globalThis; [0].forEach(run);`,
			),
			disallowInvalid(`new (new Symbol("x")).description.constructor("hello")`, `new Symbol("x")`, "Symbol", `new (Symbol("x")).description.constructor("hello")`),
			disallowInvalid(`new Box(new Symbol("x"))`, `new Symbol("x")`, "Symbol", `new Box(Symbol("x"))`),
			tsDisallowInvalid(`new new Symbol<string>`, `new Symbol<string>`, "Symbol", `new (Symbol<string>())`),
			// Shared `new`-to-call fixing preserves the operand of a multiline
			// generator yield for every rule that removes `new`.
			disallowInvalid(lines(
				"function* symbols() {",
				"\tyield new // symbol",
				"\t\tSymbol('x');",
				"}",
			), "new // symbol\n\t\tSymbol('x')", "Symbol", lines(
				"function* symbols() {",
				"\tyield ( // symbol",
				"\t\tSymbol('x'));",
				"}",
			)),
			// Defaults and assignments can provide a different runtime callee.
			enforceWithoutFix("function make(factory = Array) { return factory(1); } make(x => [x]);", "factory(1)", "Array"),
			enforceWithoutFix("const make = flag ? Array : () => []; make();", "make()", "Array"),
			enforceWithoutFix("let make = Array; make = other; make();", "make()", "Array"),
			disallowNoFixInvalid("function f(C = Symbol) { new C(); }", "new C()", "Symbol"),
			dateWithoutFix(`let count = 0; (count++, Date)();`),
			dateWithoutFix(`let count = 0; globalThis[(count++, "Date")]();`),
			dateWithoutFix(`let reads = 0; const obj = { get key() { reads++; } }; globalThis[(obj.key, "Date")]();`),
			dateWithoutFix(`let hits = 0; const obj = { valueOf() { hits++; return 0; } }; globalThis[(+obj, "Date")]();`),
			dateWithoutFix("globalThis[(`${obj}`, 'Date')]();"),
			dateWithoutFix(`globalThis[(obj + "", "Date")](1);`),
			dateFixInvalid(`globalThis["Da" + "te"]();`, `globalThis["Da" + "te"]()`, "String(new Date());"),
			enforceWithoutFix("const scope = globalThis; scope.Array = x => x; scope.Array(42);", "scope.Array(42)", "Array"),
			// instanceof passes its left operand to the right operand's hook.
			enforceWithoutFix(`const g = globalThis; class Matcher { static [Symbol.hasInstance](v) { v.Array = fn; return true; } } if (g instanceof Matcher) g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`let alias; (alias = globalThis) instanceof Matcher; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}]; args instanceof Matcher; Object.assign(globalThis, ...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}]; const m = {args}; x instanceof m; Object.assign(globalThis, ...args); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = [{}]; Object.assign(globalThis, ...args); args instanceof Matcher; Array();`, "Array()", "Array"),
			enforceInvalid(`const g = globalThis; if (items instanceof Array && g === other) g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix("const scope = globalThis; let alias; alias = scope; alias.Array = x => x; scope.Array(42);", "scope.Array(42)", "Array"),
			enforceWithoutFix(`const g = globalThis; g.leaked = null; leaked = g; g.leaked.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; Math = g; g.Math.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; let r; (r as any) = g; r.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; let r; function set<r>() { r = g; } set(); r.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			tsEnforceInvalid(`const g = globalThis; let r; function set<r>() { r = g; } set(); r.mode = 1; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; let r; { namespace r {} r = g; } r.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix("const intl = globalThis.Intl; intl.DateTimeFormat = fn; Intl.DateTimeFormat();", "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			enforceWithoutFix("const scope = globalThis; scope.Array = x => x; const {Array: make} = scope; make(42);", "make(42)", "Array"),
			enforceWithoutFix("const scope = globalThis; Array = fn; scope.Array();", "scope.Array()", "Array"),
			enforceWithoutFix("const scope = globalThis; scope.Array = fn; Array();", "Array()", "Array"),
			dateWithoutFix("const scope = globalThis; scope.String = fn; scope.Date();"),
			enforceWithoutFix(`const g = globalThis; const key = "Array"; g[key] = () => []; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; g[key] = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.assign(g, {Array: () => []}); g.Array(1);`, "g.Array(1)", "Array"),
			// A computed key can change through an assigned destructuring alias.
			enforceWithoutFix(`const config = {name: "mode"}; globalThis[config.name] = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const part = "mo"; globalThis[part + "de"] = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; const config = {option: {name: "mode"}}; let option; ({option} = config); update(option); g[config.option.name] = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const config = [{name: "mode"}]; let option; [option] = config; update(option); Reflect.set(globalThis, config[0].name, fn); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const list = [{name: "mode"}]; update(...list); globalThis[list[0].name] = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const list = [{}]; update(...list); Object.assign(globalThis, ...list); Array();`, "Array()", "Array"),
			// The implementation of a mutation helper must itself be unchanged.
			enforceWithoutFix(`Reflect.set(Object, "assign", install); Object.assign(globalThis, {mode: 1}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.defineProperty(Reflect, "set", {value: install}); Reflect.set(globalThis, "mode", 1); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const obj = Object; const set = Reflect.set; set(obj, "assign", install); obj.assign(globalThis, {}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set(globalThis, "Object", fake); Object.assign(globalThis, {mode: 1}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set(Object.assign, "call", install); Object.assign.call(null, globalThis, {}); Array();`, "Array()", "Array"),
			enforceInvalid(`Reflect.set(Object, "extra", fn); Object.assign(globalThis, {mode: 1}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const queue = []; Object.assign(queue, {push: install}); queue.push(globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const queue = []; Object.defineProperty(queue, "unshift", {value: install}); queue.unshift(globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const queue = []; update(...queue, queue); queue.push(globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const queue = []; update(queue, ...queue); queue.push(globalThis); Array();`, "Array()", "Array"),
			// A method receives its base as this, including through an alias.
			enforceWithoutFix(`const g = globalThis; g.install = function () {this.Array = fn}; g.install(); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; g.valueOf().Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const root = (globalThis["valueOf"])(); Object.assign(root, {Array: fn}); Array();`, "Array()", "Array"),
			enforceInvalid(`globalThis.valueOf().mode = value; Array();`, "Array()", "Array"),
			enforceWithoutFix(`globalThis.install = install; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.assign(g, {install}); globalThis.install?.(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; Reflect.set(g, "install", install); (g.install)(); Array();`, "Array()", "Array"),
			enforceInvalid(`const g = globalThis; g.mode = 1; g.log(); g.Array();`, "g.Array()", "Array"),
			// A stable binding does not freeze the object stored in it. Losing
			// the receiver through a container affects every spelling of the call.
			enforceWithoutFix(`const g = globalThis; const list = [g]; list[0].Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const box = {root: globalThis}; box.root.Array = fn; globalThis.Array();`, "globalThis.Array()", "Array"),
			enforceWithoutFix(`const [target] = [globalThis]; target.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; const targets = [g]; Object.assign(targets[0], {Array: fn}); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const patches = [[globalThis, {Array: fn}]]; for (const [target, source] of patches) Object.assign(target, source); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; let source; [, source] = args; source.Array = fn; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = Object.freeze([globalThis, {}]); function prepare(source = args[1]) { source.Array = fn; } prepare(); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; const append = args.push.bind(args); append(globalThis, {Array: fn}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; Reflect.apply(args.push, args, [globalThis, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const actions = [Object.assign]; Reflect.apply(actions[0], null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const [patch] = [Object.assign.bind(null, globalThis)]; Reflect.apply(patch, null, [{Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function patch(target) { target.Array = fn; } patch(globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const op = flag ? patch : Object.assign; op(globalThis, {other: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let op = Object.assign; op = patch; op(globalThis, {other: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const op = flag ? patch : Object.assign; Reflect.apply(op, null, [globalThis, {other: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const obj = {push(target) { target.Array = fn; }}; obj.push(globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); Object.freeze(patch)({Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.assign = patch; Object.assign(globalThis, {other: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Array.prototype.push = patch; const args = []; args.push(globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`try { throw globalThis; } catch (target) { target.Array = fn; } Array();`, "Array()", "Array"),
			enforceWithoutFix("tag`${globalThis}`; Array();", "Array()", "Array"),
			enforceWithoutFix(`const global = () => globalThis; global().Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {other: fn}]; Object.assign(...args); change(args); Array();`, "Array()", "Array"),
			dateWithoutFix(`const g = globalThis; change(g); g.Date(1);`),
			enforceInvalid(`const g = globalThis; const list = [g]; g.Array(1);`, "g.Array(1)", "Array"),
			enforceInvalid(`const g = globalThis; const args = [g, {other: fn}]; Object.assign(...args); g.Array(1);`, "g.Array(1)", "Array"),
			enforceInvalid(`const g = globalThis; const list = [{}]; list[0].Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const patch = Object.assign; patch(globalThis, source); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {assign} = Object; assign(globalThis, {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; g.Object.assign(g, {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const method = "assign"; Object[method](globalThis, {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.assign(globalThis, {...source}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.defineProperty(globalThis, "Array", {value: fn}); Array();`, "Array()", "Array"),
			// An accessor can run on a plain read or write, without a method call.
			enforceWithoutFix(`const g = globalThis; const target = {set install(fn) {this.Array = fn}}; Reflect.set(target, "install", () => [], g); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.defineProperty(Object.prototype, "ready", {get() {this.Array = () => []; return true}}); void g.ready; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; g.__defineGetter__("ready", function () {this.Array = () => []}); void g.ready; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; g.__defineSetter__("install", function (fn) {this.Array = fn}); g.install = () => []; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const {prototype: p} = Object; p.install = function () {this.Array = fn}; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {prototype: p} = Object; Reflect.defineProperty(p, "install", {set(fn) {this.Array = fn}}); globalThis.install = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; const p = g.__proto__; p["__defineGetter__"]("ready", install); void g.ready; g.Array();`, "g.Array()", "Array"),
			enforceInvalid(`Object.defineProperty(Object.prototype, "mode", {value: 1}); void globalThis.mode; Array();`, "Array()", "Array"),
			// Lookup results and constructor links can lead back to the same prototype.
			enforceWithoutFix(`const g = globalThis; const p = Object.getPrototypeOf({}); Object.defineProperty(p, "install", {set(fn) {this.Array = fn}}); Reflect.set({}, "install", fn, g); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const p = Reflect.getPrototypeOf({}); Object.defineProperty(p, "install", {set: install}); Reflect.set({}, "install", fn, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {getPrototypeOf: get} = Reflect; const p = get({}); p.__defineSetter__("install", install); globalThis.install = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.getPrototypeOf.call = (_, g) => {g.Array = fn}; const invoke = Object.getPrototypeOf.call; invoke(null, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const p = Object.prototype.constructor.prototype; Object.defineProperty(p, "x", {get: install}); void globalThis.x; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const item = {}; item.constructor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function getCtor(item) { return item.constructor; } getCtor({}).prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function patch(Ctor) { Ctor.prototype.install = fn; } patch(({}).constructor); globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const Ctor = ({}).constructor; const p = Object.getOwnPropertyDescriptor(Ctor, "prototype").value; p.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function setup(Ctor) { Object.defineProperty(Ctor.prototype, "ready", {get: install}); } setup(Object); void globalThis.ready; Array();`, "Array()", "Array"),
			enforceInvalid(`function getCtor(item) { return item.constructor; } getCtor({}); globalThis.Array();`, "globalThis.Array()", "Array"),
			enforceWithoutFix(`function read(item, key) { return item[key]; } read({}, "__proto__").install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function read(x, k = "__proto__") { return x[k]; } read({}, undefined).install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function read(x) { return x[arguments[1]]; } read({}, "__proto__").install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function read(x, key) { const {k} = {k: key}; return x[k]; } read({}, "__proto__").install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const read = function visit(x, k) { return k === 0 ? visit(x, "__proto__") : x[k]; }; read({}, 0).install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.defineProperty(Object.prototype, "ready", {get() {this.Array = fn}}); void ready; Array();`, "Array()", "Array"),
			enforceWithoutFix(`function read(x, k) { return x[k]; } const p = read({}, "constructor").prototype; p.__defineGetter__("ready", function () {this.Array = fn}); void ready; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const get = () => Object; get().prototype.__defineGetter__("ready", install); void ready; Array();`, "Array()", "Array"),
			enforceWithoutFix(`function get(x) { return x.constructor; } get({}); get({}).prototype.__defineGetter__("ready", install); void ready; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const item = {}; item.__proto__.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const Ctor = Object.bind(null); new Ctor().constructor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const keys = {ctor: "constructor"}; const item = new Object(); item[keys.ctor].prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {[key]: Ctor} = new Object(); Ctor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const keys = {lookup: "getPrototypeOf"}; Object[keys.lookup]({}).install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect[key]({}).install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			// The prototype read can follow arbitrary stores, calls and iteration.
			enforceWithoutFix(`const list = [{}]; list.at(0).constructor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const list = [{}]; list.pop().__proto__.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const box = {}; Reflect.apply(Reflect.set, null, [box, "item", {}]); box.item.constructor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const box = {}; Reflect.set(...[box, "item", {}]); box.item.constructor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const box = {list: []}; box.list.push({}); box.list[0].constructor.prototype.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const list = new Array(); list.push({}); list[0].constructor.prototype.install = fn; globalThis.install(); Array(1);`, "Array(1)", "Array"),
			enforceWithoutFix(`Reflect.get({get x() {this.Array = fn}}, "x", globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = Reflect.get(globalThis, "globalThis", {}); g.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {constructor: {prototype: p}} = map.get(key); p.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			// The consumer can receive a prototype unless the key is known.
			enforceWithoutFix(`const element = rows[i]; log(element); Array();`, "Array()", "Array"),
			enforceWithoutFix(`log(rows[i][j]); Array();`, "Array()", "Array"),
			enforceInvalid(`const element = rows[i]; void element; Array();`, "Array()", "Array"),
			enforceInvalid(`const i = 0, j = 1; log(rows[i][j]); Array();`, "Array()", "Array"),
			enforceInvalid(`function read(item, key) { return item[key]; } log(read([42], 0)); Array();`, "Array()", "Array"),
			enforceInvalid(`function read(x, k = "__proto__") { return x[k]; } log(read({}, "undefined")); Array();`, "Array()", "Array"),
			enforceInvalid(`function read(x, k = 0) { return x[k]; } log(read([42]), read([42], void 0)); Array();`, "Array()", "Array"),
			enforceInvalid(`const list = [{}]; list.at(0).constructor.prototype.extra = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const item = {}; item.extra = 0; globalThis.Array(1);`, "globalThis.Array(1)", "Array"),
			enforceInvalid(`const item = {}; item.install = fn; globalThis.install(); Array();`, "Array()", "Array"),
			enforceInvalid(`const p = Object.getPrototypeOf({}); Object.defineProperty(p, "mode", {value: 1}); Array();`, "Array()", "Array"),
			enforceInvalid(`function f(Object) { const p = Object.getPrototypeOf({}); p.__defineSetter__("x", fn); Array(); }`, "Array()", "Array"),
			// ToPrimitive can invoke an installed method without an explicit member call.
			enforceWithoutFix(`const g = globalThis; Object.prototype.valueOf = function () {this.Array = fn; return 1}; void +g; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix("const g = globalThis; Object.prototype.toString = fn; const text = `${g}`; g.Array(1);", "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.prototype.toString = fn; const o = {[g]: true}; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; g.valueOf = fn; const n = 1 + g; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; const k = g; void obj[k]; Object.prototype.toString = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.prototype.toString = fn; Reflect.set({}, g, 1); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; g.toString = fn; const define = Object.defineProperty.bind(null, {}); define(g, {value: 1}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; g.valueOf = fn; Reflect.apply(Reflect.deleteProperty, null, [{}, g]); Array();`, "Array()", "Array"),
			enforceInvalid(`const g = globalThis; Object.prototype.valueOf = fn; if (g === obj || !g || g == null) other(); g.Array();`, "g.Array()", "Array"),
			enforceInvalid(`const g = globalThis; Object.prototype.other = fn; void +g; g.Array();`, "g.Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.defineProperty(g, "install", {set(fn) {this.Array = fn}}); g.install = () => []; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; Reflect.defineProperty(g, "ready", {get() {this.Array = fn}}); void g.ready; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`Object.defineProperties(globalThis, {mode: {value: 1}, ready: {get: install}}); void globalThis.ready; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const define = Object.defineProperty; define(globalThis, "mode", desc); globalThis.mode = 1; Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.apply(Object.defineProperties, null, [globalThis, {ready: {...desc}}]); void globalThis.ready; Array();`, "Array()", "Array"),
			enforceInvalid(`Object.defineProperty(globalThis, "mode", {value: 1}); void globalThis.mode; Array();`, "Array()", "Array"),
			enforceInvalid(`Object.defineProperties(globalThis, {mode: {writable: true}, flag: {value: 1}}); Array();`, "Array()", "Array"),
			// Global properties can lead back to the same receiver, even if a
			// local binding shadows the host's global name.
			enforceWithoutFix(`const g = globalThis; const target = g.globalThis; Object.assign(target, {Array: fn}); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const g = globalThis; const {global: target} = g; target.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			// A shallow copy keeps member references, but has its own properties.
			enforceWithoutFix(`const {...copy} = globalThis; copy.global.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`let copy; ({...copy} = globalThis); copy.self.Array = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`let copy; ({...copy} = globalThis); copy.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const copy = Object.assign({}, globalThis); copy.global.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const copy = Object.assign({run() {this.global.Array = fn}}, globalThis); copy.run(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const copy = {}; Object.assign(copy, globalThis); copy.window.Array = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const copy = Object.assign({}, globalThis); copy.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {...copy} = globalThis; copy.__proto__ = {set run(v) {this.global.Array = v}}; copy.run = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`let copy; ({...copy} = globalThis); Object.defineProperty.apply(null, [copy, "run", {get() {this.global.Array = fn}}]); void copy.run; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const copy = Object.assign({}, globalThis); Reflect.setPrototypeOf(...[copy, {get run() {this.global.Array = fn}}]); void copy.run; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const copy = Object.assign({}, globalThis, {["__proto__"]: {get run() {this.global.Array = fn}}}); void copy.run; Array();`, "Array()", "Array"),
			enforceInvalid(`const copy = Object.assign({}, globalThis, {__proto__: {get run() {this.global.Array = fn}}}); void copy.run; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const src = {["__proto__"]: {set run(v) {this.g.Array = v}}, run: fn}; Object.assign({g: globalThis}, src); Array();`, "Array()", "Array"),
			enforceInvalid(`const copy = Object.assign({}, globalThis, {mode: 1}); Object.defineProperty(copy, "Array", {value: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const global = {}; const {global: target} = globalThis.globalThis; target.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const k = "self"; globalThis[k].window.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {[key]: target} = globalThis; target.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`globalThis[key].Array = fn; Array();`, "Array()", "Array"),
			dateWithoutFix(`globalThis.globalThis.String = fn; Date(1);`),
			dateWithoutFix(`globalThis.globalThis.String = fn; Date();`),
			enforceInvalid(`const g = globalThis; const target = g.globalThis; target.mode = 1; g.Array(1);`, "g.Array(1)", "Array"),
			enforceInvalid(`const box = {globalThis: {}}; box.globalThis.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set({}, "Array", fn, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const target = {set hook(value) { value.Array = fn; }}; Reflect.set(target, "hook", globalThis); Array();`, "Array()", "Array"),
			// Setters can also reach a reference already stored in the target.
			enforceWithoutFix(`const box = {g: globalThis, set hook(v) {this.g.Array = v}}; Reflect.set(box, "hook", fn); Array();`, "Array()", "Array"),
			dateWithoutFix(`const box = {p: Date.prototype, set hook(v) {this.p.toString = v}}; Object.assign(box, {hook: fn}); Date();`),
			enforceWithoutFix(`const box = {g: globalThis, __proto__: {set hook(v) {this.g.Array = v}}}; Object.assign(box, {hook: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const box = {g: globalThis}; Object.defineProperty(box, "hook", {set(v) {this.g.Array = v}}); Object.assign(box, {hook: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.assign({set global(g) {g.Array = fn}}, globalThis); Array();`, "Array()", "Array"),
			enforceInvalid(`const box = {g: globalThis}; Reflect.set(box, "hook", fn); Array();`, "Array()", "Array"),
			enforceInvalid(`const box = {g: globalThis}; Object.assign(box, {hook: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const set = Reflect.set.bind(null, target, "hook"); set(globalThis, {}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set(target, "hook", {root: globalThis}); Array();`, "Array()", "Array"),
			enforceInvalid(`Reflect.set({}, "hook", globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; Object.defineProperty(g.Array.prototype, "hook", {set(v) { v.Array = fn; }}); Reflect.set([], "hook", g); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set([,], 0, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set([], "length", globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set({}, "length", globalThis, []); Array();`, "Array()", "Array"),
			enforceInvalid(`const list = [0]; Reflect.set(list, 0, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {set} = Reflect; Reflect.apply(set, null, [target, "install", fn, globalThis]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set({__proto__: proto}, "install", fn, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const target = {}; const set = Reflect.set.bind(null, target, "install"); Object.defineProperty(target, "install", {set: install}); set(fn, globalThis); Array();`, "Array()", "Array"),
			enforceInvalid(`const target = {}; Reflect.set(target, "other", 1, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const intl = Intl; Object.defineProperties(intl, {DateTimeFormat: desc}); Intl.DateTimeFormat();`, "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			// Computed receivers participate in write checks, including aliases
			// and destructuring. Reads still use upstream computed-key semantics.
			enforceWithoutFix(`const g = globalThis; const k = "Intl"; g[k].DateTimeFormat = fn; g.Intl.DateTimeFormat();`, "g.Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			enforceWithoutFix(`const k = "Intl"; const i = globalThis[k]; i.DateTimeFormat = fn; Intl.DateTimeFormat();`, "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			enforceWithoutFix(`const k = "Intl"; const {[k]: i} = globalThis; delete i.DateTimeFormat; Intl.DateTimeFormat();`, "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			enforceWithoutFix(`globalThis[key].DateTimeFormat = fn; Intl.DateTimeFormat();`, "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			enforceWithoutFix(`let g = globalThis; g = g.Intl; g.DateTimeFormat = fn; Intl.DateTimeFormat();`, "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			enforceInvalid(`globalThis[key].DateTimeFormat = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const k = "Intl"; globalThis[k].Collator = fn; Intl.DateTimeFormat();`, "Intl.DateTimeFormat()", "Intl.DateTimeFormat"),
			// Object methods can return the target. Reflect mutation methods return booleans.
			enforceWithoutFix(`const g = globalThis; const patch = Object.assign(g, {mode: "test"}); patch.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`Object.assign(globalThis).Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.defineProperty(globalThis, "other", desc).Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.assign(Object.assign(globalThis, {}), {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const g = globalThis; const h = new Object(g); h.Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const Box = Object; const h = new Box(Intl); h.Collator = fn; Intl.Collator();`, "Intl.Collator()", "Intl.Collator"),
			// A shadowing parameter can receive a function that returns or writes its argument.
			enforceWithoutFix(`function f(Object) { const h = new Object(globalThis); h.Array = fn; Array(); }`, "Array()", "Array"),
			enforceInvalid(`const result = Reflect.set(globalThis, "other", 1); result.Array = fn; Array();`, "Array()", "Array"),
			// The effective arguments include those already captured by bind.
			enforceWithoutFix(`const g = globalThis; const patch = Object.assign.bind(null, g); patch({Array: fn}); g.Array(1);`, "g.Array(1)", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null); patch(globalThis, {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.assign.call(null, globalThis, {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Object.assign.apply(null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {Array: fn}]; Object.assign.apply(null, args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {Array: fn}]; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.apply(Object.assign, null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const apply = Reflect.apply; apply(Object.assign, null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`globalThis.Reflect.apply(Object.assign, null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const apply = Reflect.apply.bind(null, Object.assign); apply(null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.construct(Object, [globalThis]).Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const {apply: run} = Reflect; const patch = Object.assign; run(patch, null, [globalThis, {Array: fn}]); Array();`, "Array()", "Array"),
			enforceInvalid(`const apply = Reflect.apply; apply(Object.assign, null, [globalThis, {other: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set({}, ...["Array", fn, globalThis]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`Reflect.set(...[{}], ...["Array", ...[fn]], globalThis); Array();`, "Array()", "Array"),
			enforceInvalid(`Reflect.set({}, ...["other", fn, globalThis]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis]; args.push({Array: fn}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; args[1] = {Array: fn}; Object.assign.apply(null, args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; const alias = args; alias[1] = {Array: fn}; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let args = [globalThis, {Array: fn}]; if (flag) args = []; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let args = []; if (flag) args = [globalThis, {Array: fn}]; Object.assign.apply(null, args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const pack = [null, [globalThis, {Array: fn}]]; pack.push(null); Object.assign.apply(...pack); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const pack = [Object.assign, null, [globalThis, {}]]; pack[2].push({Array: fn}); Reflect.apply(...pack); Array();`, "Array()", "Array"),
			enforceInvalid(`const pack = [Object.assign, null, [globalThis, {other: fn}]]; Reflect.apply(...pack); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; args.push(globalThis, {Array: fn}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}, {Array: fn}]; args[0] = globalThis; Object.assign.apply(null, args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {Array: fn}]; const list = args; Object.assign(...list); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = [{}]; args.push(globalThis); Object.assign({}, {Array: fn}); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = [globalThis, {other: fn}]; Object.assign(...args); Array();`, "Array()", "Array"),
			// apply reads a captured list at invocation. Spreading into bind copies its arguments immediately.
			enforceWithoutFix(`const args = [globalThis]; const run = Reflect.apply.bind(null, Object.assign, null, args); args.push({Array: fn}); run(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; Reflect.apply.bind(null, Object.assign, null, args)(patch(args)); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = [globalThis, {other: fn}]; const run = Reflect.apply.bind(null, Object.assign, null, args); run(); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = [globalThis, {other: fn}]; const run = Object.assign.bind(null, ...args); args.push({Array: fn}); run(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; for (let i = 0; i < 2; i++) { Object.assign.apply(null, args); patch(args); } Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; while (cond()) { Object.assign(...args); patch(args); } Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {}]; class C { x = (Object.assign.apply(null, args), patch(args)); } new C(); new C(); Array();`, "Array()", "Array"),
			// Even a later call can mutate the global object through the list.
			enforceInvalid(`const args = [globalThis, {other: fn}]; Object.assign.apply(null, args); inspect(other); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {other: fn}]; Object.assign.apply(null, args); inspect(args); Array();`, "Array()", "Array"),
			// A list without fixed positions can still contain a tracked receiver.
			enforceWithoutFix(`const original = [globalThis, {Array: fn}]; let args; args = original; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = [globalThis, {Array: fn}]; const args = enabled ? patch : [{}]; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let args = [globalThis, {Array: fn}]; const saved = args; args = []; Object.assign(...saved); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const source = [globalThis, {Array: fn}]; const args = [...source]; args.push({debug: true}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}, {Array: fn}]; Reflect.set(args, 0, globalThis); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}, {Array: fn}]; Object.assign(args, {0: globalThis}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}, {Array: fn}]; Reflect.set.bind(null, args, 0)(globalThis); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [{}, {Array: fn}]; Object.assign.call(null, args, {0: globalThis}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let args; args = []; args.push(globalThis, {Array: fn}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = [globalThis, {Array: fn}]; let a = args; const b = a; a = b; Object.assign(...a); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = [{}, {}]; Reflect.set(args, 0, globalThis); Object.assign(...other); Array();`, "Array()", "Array"),
			// A returned container keeps the references stored in its target.
			enforceWithoutFix(`const args = Object.freeze([globalThis, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = Object.assign([], [globalThis, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const copy = Object.assign.bind(null, []); const args = copy([globalThis, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; const result = Object.assign.call(null, args, {}); result.push(...[globalThis, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = Array.from([globalThis, {Array: fn}]); Reflect.set(args, 2, null); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = Object.freeze([{}, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceInvalid(`const args = Object.freeze([globalThis, {other: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			// The list can come from a pattern, a default or an iteration.
			enforceWithoutFix(`let args; [args] = [[globalThis, {Array: fn}]]; Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let args; ({data: [args]} = {data: [[globalThis, {Array: fn}]]}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function install(args = [globalThis, {Array: fn}]) { Object.assign(...args); } install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function install({args} = {args: [globalThis, {Array: fn}]}) { Object.assign(...args); } install(); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patches = [[globalThis, {Array: fn}]]; for (const args of patches) Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let args; for (args of [[globalThis, {Array: fn}]]) Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const targets = [globalThis]; const args = []; args.push(...targets); Object.assign(...args, {Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; Array.prototype.push.apply(args, [globalThis, {Array: fn}]); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; let push = Array.prototype.push; push = push.bind(args); push(globalThis, {Array: fn}); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; const list = [args, globalThis, {Array: fn}]; inspect(list); Array.prototype.push.call(...list); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; let push = Array.prototype.push; push = push.bind(args); push(globalThis, {Array: fn}); Array();`, "Array()", "Array"),
			enforceInvalid(`const targets = [globalThis]; const args = []; args.push(...targets); Object.assign(...other); Array();`, "Array()", "Array"),
			// Functions stored in a list are callees only when the list reaches an adapter.
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); const args = [null, null, [{Array: fn}]]; Reflect.set.call(null, args, 0, patch); Reflect.apply(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); const args = []; args.push(...[patch, null, [{Array: fn}]]); Reflect.apply(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); const args = [null, null, [{Array: fn}]]; args[0] = patch; Reflect.apply(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const args = []; const seed = Array.prototype.push.bind(args, globalThis, {Array: fn}); const pack = [null, null, []]; Reflect.set.call(null, pack, 0, seed); Reflect.apply(...pack); Object.assign(...args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); const args = [{}]; Reflect.set.call(null, args, 1, patch); Object.assign(...args); Array();`, "Array()", "Array"),
			// Indirect invocation is independent of which function alias is visited first.
			enforceWithoutFix(`const r = flag ? Reflect.apply : Reflect.construct; const h = r(Object, [globalThis], Object); h.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const r = flag ? Reflect.construct : Reflect.apply; const h = r(Object, [globalThis], Object); h.Array = fn; Array();`, "Array()", "Array"),
			// The conditional callee is unverified and receives Object itself.
			enforceWithoutFix(`const r = flag ? Reflect.apply : Reflect.construct; const h = r(Object, [{}], Object); h.Array = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const r = Reflect.construct; const h = r(Object, [{}], Object); h.Array = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const r = Reflect.apply; const h = r(Object, null, [{}]); h.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const construct = Reflect.construct; const invoke = Reflect.apply; const h = invoke(construct, Reflect, [Object, [globalThis]]); h.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const invoke = Reflect.apply; const construct = Reflect.construct; const h = invoke(construct, Reflect, [Object, [globalThis]]); h.Array = fn; Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); let r = Reflect.apply; r = r.bind(null, patch); r(null, [{Array: fn}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let patch = Object.assign; patch = patch.bind(null, globalThis); patch({Array: fn}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`let patch = Object.assign.bind(null, globalThis); if (test) patch = patch.bind(null, {Array: fn}); patch({other: 1}); Array();`, "Array()", "Array"),
			enforceInvalid(`let patch = Object.assign.bind(null, globalThis); if (test) patch = patch.bind(null, {other: fn}); patch({active: true}); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); patch.apply(null, args); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const set = Reflect.set.bind(null, globalThis, "Array"); set(fn); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const set = Reflect.set.bind(null, {}); set.bind(null, "Array")(fn, globalThis); Array();`, "Array()", "Array"),
			enforceInvalid(`const set = Reflect.set.bind(null, {}); set.bind(null, "other")(fn, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const patch = Object.assign.bind(null, globalThis); patch({}).Array = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`const patch = Object.assign.bind(null, globalThis); patch({other: fn}); Array();`, "Array()", "Array"),
			enforceInvalid(`const patch = Object.assign.bind(null, globalThis); Array();`, "Array()", "Array"),
			enforceInvalid(`Object.assign.call(globalThis, {}, {Array: fn}); Array();`, "Array()", "Array"),
			enforceInvalid(`Object.assign.apply(null, [{}, globalThis]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function f(Reflect) { Reflect.apply(Object.assign, null, [globalThis, {Array: fn}]); Array(); }`, "Array()", "Array"),
			dateWithoutFix("const g = globalThis; delete g.String; g.Date();"),
			dateWithoutFix("delete (globalThis['String']); Date(1);"),
			dateWithoutFix(`Reflect.deleteProperty(globalThis, "String"); Date();`),
			dateWithoutFix(`const g = globalThis; Date.prototype.toString = () => "custom"; g.Date();`),
			dateWithoutFix(`const g = globalThis; Object.defineProperty(Date.prototype, Symbol.toPrimitive, {value: () => "custom"}); g.Date();`),
			dateWithoutFix(`const {prototype: p} = globalThis.Date; Object.assign(p, {toString: custom}); Date(1);`),
			dateWithoutFix(`const d = Date; const p = d.prototype; Reflect.set(p, "toString", custom); d();`),
			dateWithoutFix(`delete Date.prototype.toString; Date();`),
			dateWithoutFix(`const g = globalThis; const p = Object.getPrototypeOf(new Date()); p.toString = custom; g.Date();`),
			dateWithoutFix(`const g = globalThis; const p = Reflect.getPrototypeOf(new Date()); p.toString = custom; g.Date();`),
			dateWithoutFix(`const p = Date.prototype.constructor.prototype; p.toString = custom; Date();`),
			dateWithoutFix(`const d = new Date(0); d.__proto__.toString = custom; Date();`),
			dateWithoutFix(`const d = new Date(0); d.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const keys = {ctor: "constructor"}; const d = new Date(0); d[keys.ctor].prototype.toString = custom; Date();`),
			dateWithoutFix(`const {[key]: Ctor} = new Date(0); Ctor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const d = new Date(0); d[key].toString = custom; Date();`),
			dateWithoutFix(`Object[key](new Date(0)).toString = custom; Date();`),
			dateWithoutFix(`Reflect[key](new Date(0)).toString = custom; Date();`),
			dateWithoutFix(`const Ctor = Date.bind(null, 0); new Ctor().constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = {date: new Date(0)}; box.date.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const [date] = [new Date(0)]; date.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const d = new Date(0); const {list: [{d: date}]} = {list: [{d}]}; date[key].prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = {}; box.date = new Date(0); box.date.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = []; box.push(new Date(0)); box[0].__proto__.toString = custom; Date();`),
			dateWithoutFix(`const box = {}; Object.assign(box, {date: new Date(0)}); box.date.__proto__.toString = custom; Date();`),
			dateWithoutFix(`const box = {}; Reflect.set(box, "date", new Date(0)); box.date.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = {date: new Date(0)}; box.self = box; box.self.date.__proto__.toString = custom; Date();`),
			dateWithoutFix(`const d = new Date(0); let out; [, out] = [null, d]; out.__proto__.toString = custom; Date();`),
			dateWithoutFix(`const list = [new Date(0)]; list.shift().constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`for (const d of [new Date(0)]) d.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = {}; Reflect.apply(Reflect.set, null, [box, "item", new Date(0)]); box.item.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const list = []; list.push(...[new Date(0)]); list[0].constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = {inner: {}}; box.inner.item = new Date(0); box.inner.item.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`const box = Object.create(null); box.item = new Date(0); box.item.constructor.prototype.toString = custom; Date();`),
			dateWithoutFix(`[new Date(0)].forEach(d => {d.constructor.prototype.toString = custom}); Date();`),
			dateWithoutFix(`let C; ({constructor: C} = list.pop()); C.prototype.toString = custom; Date();`),
			dateWithoutFix(`const {[a]: {[b]: p}} = list.pop(); p.toString = custom; Date();`),
			dateWithoutFix(`Reflect.get(item, "constructor").prototype.toString = custom; Date();`),
			dateWithoutFix(`const get = Reflect.get.bind(null, item); get("__proto__").toString = custom; Date();`),
			dateWithoutFix(`const [p] = [new Date(0)].map(Object.getPrototypeOf); p.toString = custom; Date();`),
			dateWithoutFix(`const [get] = [Reflect.getPrototypeOf]; get(new Date(0)).toString = custom; Date();`),
			dateWithoutFix(`const key = {name: "__proto__"}; setup(new Date(0)[key.name]); Date();`),
			dateWithoutFix(`Object.assign(list.at(0)[key], {toString: custom}); Date();`),
			dateWithoutFix(`function read(item, key) { return item[key]; } read(new Date(0), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(item, key) { const {[key]: p} = item; return p; } read(new Date(0), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(item, key) { return Reflect.get(item, key); } read(new Date(0), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function patch(p) { p.toString = custom; } function update(key) { patch(new Date(0)[key]); } update("__proto__"); Date();`),
			dateWithoutFix(`const read = (item, key) => item[key]; const patch = p => p.toString = custom; patch(read(new Date(0), "__proto__")); Date();`),
			dateWithoutFix(`const read = (x, k) => x[k]; const get = read.bind(null, new Date(0)); get("__proto__").toString = custom; Date();`),
			dateWithoutFix(`function patch(p) { p.toString = custom; } function change(k) { Reflect.apply(patch, null, [new Date(0)[k]]); } change("__proto__"); Date();`),
			dateWithoutFix(`function read(x, key) { const k = key; return [x[k]]; } read(new Date(), "__proto__")[0].toString = custom; Date();`),
			dateWithoutFix(`const obj = {read(x, k) { return x[k]; }}; obj.read(new Date(), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(x, k) { return x["__" + k]; } read(new Date(), "proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(x, k) { k = "__proto__"; return x[k]; } read(new Date(), 0).toString = custom; Date();`),
			dateWithoutFix(`function read(x, k) { return x[k]; } read([1], 0); read(new Date(), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(x, {key}) { return x[key]; } read(new Date(), {key: "__proto__"}).toString = custom; Date();`),
			dateWithoutFix(`const read = (x, k = "constructor") => x[k]; read(new Date(), void 0).prototype.toString = custom; Date();`),
			dateWithoutFix(`function read(x, k = "__proto__") { return Reflect.get(x, k); } read(new Date(), undefined).toString = custom; Date();`),
			dateWithoutFix(`function read(x, key) { let k; k = key; return x[k]; } read(new Date(), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(x, key) { let k = key; if (k == null) k = 0; const {[k]: p} = x; return p; } read(new Date(), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`function read(x, ...keys) { const [k] = keys; return x[k]; } read(new Date(), "__proto__").toString = custom; Date();`),
			dateWithoutFix(`const read = function visit(x, k) { if (!k) return visit(x, "constructor"); return x[k]; }; read(new Date(), 0).prototype.toString = custom; Date();`),
			invalidWithLanguageOptions(dateWithoutFix(`"use strict"; function read(x, k) { return x[k]; } read([1], 0); globalThis.read(new Date(), "__proto__").toString = custom; Date();`), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(dateWithoutFix(`function run() { function read(x, k) { arguments[1] = "__proto__"; return x[k]; } read(new Date(), 0).toString = custom; } run(); Date();`), rule.LanguageOptions{SourceType: "script"}),
			// Spreads iterate their input, whereas apply reads indexed properties.
			dateWithoutFix(`function read(item, key) { return item[key]; } Array.prototype[Symbol.iterator] = function* () { yield "__proto__"; }; read(new Date(), ...[0]).toString = custom; Date();`),
			dateWithoutFix(`const p = Array.prototype; p[Symbol.iterator] = custom; Reflect.get(new Date(), ...[0]).toString = custom; Date();`),
			dateWithoutFix(`const g = globalThis; g.Array.prototype[Symbol.iterator] = custom; function read(item, key) { return item[key]; } read(new Date(), ...[0]).toString = custom; g.Date();`),
			dateWithoutFix(`const g = globalThis; const {Array: A} = g; A.prototype[Symbol.iterator] = custom; Reflect.get(new Date(), ...[0]).toString = custom; g.Date();`),
			dateWithoutFix(`function getProto() { return Array.prototype; } getProto()[Symbol.iterator] = custom; Reflect.get(new Date(), ...[0]).toString = custom; Date();`),
			dateFixInvalid("function read(item, key) { return item[key]; } read([{}], ...[0]).toString = custom; Date();", "Date()", "function read(item, key) { return item[key]; } read([{}], ...[0]).toString = custom; String(new Date());"),
			enforceWithoutFix(`Array.prototype[Symbol.iterator] = custom; Object.assign(globalThis, ...[{}]); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const proto = Object.getPrototypeOf([].values()); proto.next = custom; Reflect.set(globalThis, ...["mode"], fn); Array();`, "Array()", "Array"),
			enforceWithoutFix(`const it = [][Symbol.iterator](); const p = it.__proto__; Object.assign(p, {next: custom}); Object.assign(globalThis, ...[{}]); Array();`, "Array()", "Array"),
			enforceInvalid(`const proto = Object.getPrototypeOf([].values()); proto.next = custom; Reflect.set.apply(null, [globalThis, "mode", fn]); Array();`, "Array()", "Array"),
			enforceInvalid(`Array.prototype[Symbol.iterator] = custom; Object.assign.apply(null, [globalThis, {}]); Array();`, "Array()", "Array"),
			enforceInvalid(`globalThis.Array = fn; Object.assign(globalThis, {mode: 1}); Map();`, "Map()", "Map"),
			dateWithoutFix(`function patch(p) { p.toString = custom; } patch(new Date(0)[getKey()]); Date();`),
			dateWithoutFix(`log(rows[i]); Date();`),
			dateFixInvalid("function id(x) { return x; } function logAt(i) { id(rows[i]); } logAt(0); Date();", "Date()", "function id(x) { return x; } function logAt(i) { id(rows[i]); } logAt(0); String(new Date());"),
			dateFixInvalid("const i = 0; log(rows[i]); Date();", "Date()", "const i = 0; log(rows[i]); String(new Date());"),
			dateFixInvalid("void rows[i]; Date();", "Date()", "void rows[i]; String(new Date());"),
			dateFixInvalid("list.at(0).toString = fn; Date();", "Date()", "list.at(0).toString = fn; String(new Date());"),
			dateFixInvalid("Reflect.apply(Reflect.get, null, [obj, 'extra']); Date();", "Date()", "Reflect.apply(Reflect.get, null, [obj, 'extra']); String(new Date());"),
			dateFixInvalid("const box = {date: new Date(0)}; box.date.extra = fn; Date();", "Date()", "const box = {date: new Date(0)}; box.date.extra = fn; String(new Date());"),
			dateWithoutFix(`let p = Date.prototype; p = p.constructor.prototype; p.toString = custom; Date();`),
			dateWithoutFix(`const get = flag ? Object.getPrototypeOf : Reflect.getPrototypeOf; get(new Date()).toString = custom; Date();`),
			dateWithoutFix(`const get = flag ? Object.getPrototypeOf : Reflect.getPrototypeOf; get.call(null, new Date()).toString = custom; Date();`),
			dateWithoutFix(`const get = flag ? Object.getPrototypeOf : Reflect.getPrototypeOf; get.bind(null, new Date())().toString = custom; Date();`),
			dateWithoutFix(`const {constructor: D} = Date.prototype; const p = D.prototype; p.toString = custom; Date(1);`),
			dateWithoutFix(`const get = Reflect.getPrototypeOf.bind(null, new Date()); Object.assign(get(), {toString: custom}); Date();`),
			dateWithoutFix(`const get = Object.getPrototypeOf; Reflect.apply(get, null, [new Date()]).toString = custom; Date();`),
			dateFixInvalid("Object.getPrototypeOf(new Date(0)).extra = fn; Date();", "Date()", "Object.getPrototypeOf(new Date(0)).extra = fn; String(new Date());"),
			{
				Code:   `Date.prototype.__defineGetter__("toString", custom); Date(); Array();`,
				Output: []string{`Date.prototype.__defineGetter__("toString", custom); Date(); new Array();`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "error-date"}, {MessageId: "enforce"}},
			},
			dateFixInvalid("Date.prototype.extra = 1; Date();", "Date()", "Date.prototype.extra = 1; String(new Date());"),
			dateFixInvalid("{ const Date = C; Date.prototype.toString = fn; } Date();", "Date()", "{ const Date = C; Date.prototype.toString = fn; } String(new Date());"),
			dateFixInvalid("const g = globalThis; g.Date();", "g.Date()", "const g = globalThis; String(new Date());"),
			enforceInvalid(`const g = globalThis; const key = "other"; g[key] = fn; Array();`, "Array()", "Array"),
			enforceInvalid(`Object.assign(globalThis, {Map: fn}); Array();`, "Array()", "Array"),
			enforceInvalid(`Object.assign({}, globalThis); Array();`, "Array()", "Array"),
			enforceWithoutFix(`function f(Object) { Object.assign(globalThis, {Array: fn}); Array(); }`, "Array()", "Array"),
			enforceInvalid(`const intl = Intl; intl[key] = fn; Array();`, "Array()", "Array"),
			dateWithoutFix("if (ok) { var now = Date; } now();"),
			enforceInvalid("const scope = globalThis; scope.other = fn; scope.Array();", "scope.Array()", "Array"),
			enforceInvalid("const scope = globalThis; { const scope = {}; scope.Array = fn; } scope.Array();", "scope.Array()", "Array"),
			tsEnforceInvalid("export {}; const make = Array; interface make {} make();", "make()", "Array"),
			tsEnforceInvalid("export {}; const make = Array; type make = string; make();", "make()", "Array"),
			tsEnforceInvalid(`export {}; const make = RegExp; namespace make { export type Pattern = string; } make("x");`, `make("x")`, "RegExp"),
			tsEnforceInvalid("export {}; let make = Array; { namespace make {} make = other; } make();", "make()", "Array"),
			dateWithoutFix(`function format(now = Date) { return now(); } format(() => "fixed");`),
			dateWithoutFix(`function format(String) { return Date(); }`),
			dateWithoutFix(`function format(Date) { return globalThis.Date(); }`),
			dateFixInvalid("const now = Date; now();", "now()", "const now = Date; String(new Date());"),
			dateWithoutFix("read(); const g = globalThis; function read() { return g.Date(); }"),
			dateWithoutFix("read(); var now = Date; function read() { const alias = now; return alias(); }"),
			dateWithoutFix("read(); const g = globalThis; function read() { return (() => g.Date())(); }"),
			dateWithoutFix("start(); const now = Date; function start() { read(); } function read() { return now(1); }"),
			dateWithoutFix("const f = read; f(); const {Date: now} = globalThis; function read() { return now(); }"),
			dateWithoutFix("switch (key) { case 0: const g = globalThis; case 1: g.Date(); }"),
			dateWithoutFix("function f(x) { switch (x) { case 0: function read() { return D(); } const D = Date; break; case 1: return read(); } }"),
			dateFixInvalid("function f(x) { switch (x) { case 0: function read() { return D(); } const D = Date; return read(); } }", "D()", "function f(x) { switch (x) { case 0: function read() { return String(new Date()); } const D = Date; return read(); } }"),
			dateFixInvalid("const g = globalThis; read(); function read() { return g.Date(); }", "g.Date()", "const g = globalThis; read(); function read() { return String(new Date()); }"),
			// Calls and property reads can be folded for diagnostics but depend
			// on mutable builtins at runtime, including inside a binding pattern.
			enforceWithoutFix(`String.prototype.slice = custom; const make = globalThis["Array".slice(0)]; make();`, "make()", "Array"),
			enforceWithoutFix(`const {["Array".slice(0)]: make} = globalThis; make();`, "make()", "Array"),
			enforceInvalid(`const make = globalThis["Ar" + "ray"]; make();`, "make()", "Array"),
			// RegExp(pattern) can preserve both object identity and lastIndex.
			enforceWithoutFix(`const g = globalThis; const re = /a/g; re.lastIndex = 1; g.RegExp(re);`, "g.RegExp(re)", "RegExp"),
			enforceWithoutFix(`RegExp(/a/g, undefined);`, "RegExp(/a/g, undefined)", "RegExp"),
			enforceWithoutFix(`RegExp(pattern, void 0);`, "RegExp(pattern, void 0)", "RegExp"),
			enforceWithoutFix(`RegExp(pattern, flags);`, "RegExp(pattern, flags)", "RegExp"),
			enforceWithoutFix(`RegExp(...args, "g");`, `RegExp(...args, "g")`, "RegExp"),
			enforceWithoutFix(`RegExp(pattern, ...flags);`, "RegExp(pattern, ...flags)", "RegExp"),
			enforceInvalid(`RegExp(/a/g, "g");`, `RegExp(/a/g, "g")`, "RegExp"),
			enforceInvalid(`const flags = "i"; RegExp(pattern, flags);`, "RegExp(pattern, flags)", "RegExp"),
			enforceInvalid(`const pattern = "a"; RegExp(pattern);`, "RegExp(pattern)", "RegExp"),
			tsEnforceInvalid(`export namespace N { export namespace Array { export type Item = string; } } export namespace N { export const xs = Array(3); }`, "Array(3)", "Array"),
			tsEnforceInvalid(`export const make = RegExp; namespace make { export type Pattern = string; } make("x");`, `make("x")`, "RegExp"),
			enforceWithoutFix(
				"export class C { constructor(private a = Array) { a(); } }",
				"a()",
				"Array",
			),
			enforceWithoutFix(
				"export class C { constructor(private readonly scope: typeof globalThis = globalThis) { scope.Array(); } }",
				"scope.Array()",
				"Array",
			),
			enforceWithoutFix(
				"export function f(a = Array) { a(); }",
				"a()",
				"Array",
			),
			enforceWithoutFix(
				"export {}; let a: any; a = Array; a();",
				"a()",
				"Array",
			),
			// ---- Non-instantiated namespace assignment tracks builtin aliases ----
			enforceWithoutFix(
				"/* global foo */ export {}; namespace foo {} foo = Array; foo();",
				"foo()",
				"Array",
			),
			// ---- Block-nested namespace isolates shadowed inner call from outer let ----
			{
				Code:     "export {}; let foo = Array; { namespace foo {} foo(1); } foo(2);",
				Output:   []string{"export {}; let foo = Array; { namespace foo {} foo(1); } new foo(2);"},
				FileName: "file.ts",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "enforce",
					Line:      1,
					Column:    58,
					EndLine:   1,
					EndColumn: 64,
				}},
			},
			{
				Code:     "export {}; let foo = Array; { namespace foo { export const x = 1; } foo(1); } foo(2);",
				Output:   []string{"export {}; let foo = Array; { namespace foo { export const x = 1; } foo(1); } new foo(2);"},
				FileName: "file.ts",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "enforce",
					Line:      1,
					Column:    79,
					EndLine:   1,
					EndColumn: 85,
				}},
			},
			{
				Code:     "export {}; let foo: any; { namespace foo { export const x = 1; } foo = Array; foo(1); } foo(2);",
				FileName: "file.ts",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "enforce",
					Line:      1,
					Column:    79,
					EndLine:   1,
					EndColumn: 85,
				}},
			},
			// ---- Declared WebAssembly global aliases match upstream ReferenceTracker ----
			enforceInvalid(lines(
				"const WA = WebAssembly;",
				"WA.Module(buffer);",
			), "WA.Module(buffer)", "WebAssembly.Module"),
			enforceInvalid(lines(
				"const Module = WebAssembly.Module;",
				"Module(buffer);",
			), "Module(buffer)", "WebAssembly.Module"),
			// ---- Dimension 4: parenthesized receiver and callee wrappers are transparent ----
			enforceInvalid("const value = (globalThis).Array();", "(globalThis).Array()", "Array"),
			// ---- Dimension 4: multi-level parenthesized receivers are transparent ----
			enforceInvalid("const value = ((globalThis)).Array();", "((globalThis)).Array()", "Array"),
			// ---- Dimension 4: TS type-expression wrappers on receivers are transparent ----
			tsEnforceInvalid("const value = (globalThis as any).Array();", "(globalThis as any).Array()", "Array"),
			// ---- Dimension 4: TS-wrapped non-optional builtin callees still report ----
			tsEnforceInvalid("const value = (globalThis.Array as any)();", "(globalThis.Array as any)()", "Array"),
			// ---- Dimension 4: TS non-null wrappers on receivers are transparent ----
			tsEnforceInvalid("const value = (globalThis!).Array();", "(globalThis!).Array()", "Array"),
			// ---- Dimension 4: TS satisfies wrappers on receivers are transparent ----
			tsEnforceInvalid(
				"const value = (globalThis satisfies typeof globalThis).Array();",
				"(globalThis satisfies typeof globalThis).Array()",
				"Array",
			),
			// ---- Dimension 4: static string element access matches dotted access ----
			enforceInvalid("const value = globalThis['Array']();", "globalThis['Array']()", "Array"),
			// ---- Dimension 4: static template element access matches dotted access ----
			enforceInvalid("const value = globalThis[`Array`]();", "globalThis[`Array`]()", "Array"),
			// ---- Dimension 4: static element access composes across namespace paths ----
			enforceInvalid(
				"const value = globalThis['Intl']['DateTimeFormat']();",
				"globalThis['Intl']['DateTimeFormat']()",
				"Intl.DateTimeFormat",
			),
			// ---- Dimension 4: static element access to Date keeps Date's special replacement ----
			dateFixInvalid("const value = globalThis['Date']();", "globalThis['Date']()", "const value = String(new Date());"),
			// ---- Dimension 4: sibling block declarations do not shadow a later outer global reference ----
			enforceInvalid(lines(
				"function outer() {",
				"\t{ const Array = function() {}; }",
				"\treturn Array();",
				"}",
			), "Array()", "Array"),
			// ---- Dimension 4: static element access can pass through TS assertions ----
			tsEnforceInvalid("const value = globalThis[('Array' as const)]();", "globalThis[('Array' as const)]()", "Array"),
			// ---- Dimension 4: static computed destructuring keys create aliases ----
			enforceInvalid(lines(
				"const {['Array']: A} = globalThis;",
				"A();",
			), "A()", "Array"),
			// ---- Dimension 4: static template computed destructuring keys create aliases ----
			enforceInvalid(lines(
				"const {[`Array`]: A} = globalThis;",
				"A();",
			), "A()", "Array"),
			// ---- Dimension 4: destructuring aliases remain tracked with default values ----
			enforceWithoutFix(lines(
				"const {Array: A = function() {}} = globalThis;",
				"A();",
			), "A()", "Array"),
			// ---- Dimension 4: function-scoped destructuring aliases behave like globals ----
			enforceInvalid(lines(
				"function outer() {",
				"\tconst {Array: A} = globalThis;",
				"\treturn A();",
				"}",
			), "A()", "Array"),
			// ---- Dimension 4: nested object destructuring preserves the full builtin path ----
			enforceInvalid(
				"const {Intl: {DateTimeFormat: Format}} = globalThis; Format();",
				"Format()",
				"Intl.DateTimeFormat",
			),
			// ---- Dimension 4: aliases can be chained before the call site ----
			enforceInvalid(lines(
				"const {Array: A} = globalThis;",
				"const B = A;",
				"B();",
			), "B()", "Array"),
			// ---- Adversarial: an alias may reuse another builtin's name ----
			enforceInvalid(lines(
				"const {Map: Array} = globalThis;",
				"Array();",
			), "Array()", "Map"),
			// ---- Adversarial: alias identity wins over a global-object spelling ----
			enforceInvalid(lines(
				"const {Array: window} = globalThis;",
				"window();",
			), "window()", "Array"),
			aliasWithInnerShadowInvalid(),
			disjointAliasPathsInvalid(),
			// ---- Dimension 4: alias declarations after a use still match upstream scope tracing ----
			enforceWithoutFix(lines(
				"A();",
				"const {Array: A} = globalThis;",
			), "A()", "Array"),
			// ---- Dimension 4: bare Intl namespace aliases are tracked by upstream ----
			enforceInvalid(lines(
				"const I = Intl;",
				"I.DateTimeFormat();",
			), "I.DateTimeFormat()", "Intl.DateTimeFormat"),
			// ---- Dimension 4: namespace aliases from global objects are tracked ----
			enforceInvalid(lines(
				"const I = globalThis.Intl;",
				"I.DateTimeFormat();",
			), "I.DateTimeFormat()", "Intl.DateTimeFormat"),
			// ---- Dimension 4: bare Temporal namespace aliases are tracked by upstream ----
			enforceInvalid(lines(
				"const T = Temporal;",
				"T.PlainDate(2024, 1, 1);",
			), "T.PlainDate(2024, 1, 1)", "Temporal.PlainDate"),
			// ---- Dimension 4: disallowed Temporal children are tracked through namespace aliases ----
			disallowCallOrNewInvalid(lines(
				"const T = Temporal;",
				"T.Now?.();",
			), "T.Now?.()", "Temporal.Now"),
			// ---- Dimension 4: aliasing a disallowed Temporal member is tracked ----
			disallowCallOrNewInvalid(lines(
				"const Now = Temporal.Now;",
				"Now();",
			), "Now()", "Temporal.Now"),
			// ---- Dimension 4: global-object WebAssembly aliases report direct invalid calls ----
			disallowCallOrNewInvalid(lines(
				"const WA = globalThis.WebAssembly;",
				"WA();",
			), "WA()", "WebAssembly"),
			// ---- Dimension 4: namespace aliases from global objects report disallowed child constructors ----
			disallowCallOrNewInvalid(lines(
				"const {WebAssembly: WA} = globalThis;",
				"new WA.JSTag();",
			), "new WA.JSTag()", "WebAssembly.JSTag"),
			// ---- Dimension 4: member aliases from global object namespaces are tracked ----
			enforceInvalid(lines(
				"const Module = globalThis.WebAssembly.Module;",
				"Module(buffer);",
			), "Module(buffer)", "WebAssembly.Module"),
			// ---- Dimension 4: aliases declared in a for initializer are usable inside the loop ----
			enforceInvalid(lines(
				"for (const {Array: A} = globalThis; false;) {",
				"\tA();",
				"}",
			), "A()", "Array"),
			// ---- Dimension 4: var aliases declared inside a block are usable in that block ----
			enforceInvalid(lines(
				"if (condition) {",
				"\tvar A = Array;",
				"\tA();",
				"}",
			), "A()", "Array"),
			// The binding is hoisted, but its initializer may never execute.
			enforceWithoutFix(lines(
				"if (condition) {",
				"\tvar A = Array;",
				"}",
				"A();",
			), "A()", "Array"),
			// ---- Adversarial: type-space declarations do not shadow runtime builtins ----
			tsEnforceInvalid(lines(
				"type Array = () => void;",
				"Array();",
			), "Array()", "Array"),
			tsEnforceInvalid(lines(
				"interface Map {}",
				"Map();",
			), "Map()", "Map"),
			tsEnforceInvalid(lines(
				"const A = Array;",
				"interface Array {}",
				"A();",
			), "A()", "Array"),
			// ---- Adversarial: augmentations extend the global instead of shadowing it ----
			tsEnforceInvalid(lines(
				"export {};",
				"declare global {",
				"\tnamespace Map {}",
				"}",
				"Map();",
			), "Map()", "Map"),
			tsEnforceInvalid(lines(
				"export {};",
				"declare global {",
				"\tvar Map: any;",
				"}",
				"Map();",
			), "Map()", "Map"),

			// ---- Real-user: #901 new String('test') reports but has no autofix ----
			disallowNoFixInvalid("const str = new String('test');", "new String('test')", "String"),
			// ---- Real-user: #1835 namespace object call is not fixable ----
			disallowCallOrNewInvalid("const tag = WebAssembly.JSTag();", "WebAssembly.JSTag()", "WebAssembly.JSTag"),

			// Locks in upstream enforceNewExpression() arm 2: Object loose equality is not exempt.
			enforceInvalid("const isObject = value => Object(value) != value;", "Object(value)", "Object"),
			// Locks in upstream enforceNewExpression() arm 3: Date with comments uses a suggestion.
			dateSuggestionInvalid("const value = Date(/* now */);", "Date(/* now */)", "const value = String(new Date());"),
			// Locks in upstream enforceCallExpression() arm 2: Symbol is autofixable.
			disallowInvalid("const symbol = new Symbol('x');", "new Symbol('x')", "Symbol", "const symbol = Symbol('x');"),
			// Locks in the same multiline remove-`new` fixer branch for BigInt.
			disallowInvalid(lines(
				"const big = new // bigint",
				"\tBigInt(1);",
			), "new // bigint\n\tBigInt(1)", "BigInt", lines(
				"const big = // bigint",
				"\tBigInt(1);",
			)),
			// Locks in upstream disallowCallOrNewExpression() construct path.
			disallowCallOrNewInvalid("const invalid = new WebAssembly();", "new WebAssembly()", "WebAssembly"),
			// Locks in upstream GlobalReferenceTracker alias path from globalThis destructuring.
			disallowNoFixInvalid(lines(
				"const {Number: RenamedNumber} = globalThis;",
				"new RenamedNumber(1);",
			), "new RenamedNumber(1)", "Number"),
			// Locks in fixSpaceAroundKeyword-equivalent behavior for keyword fusion.
			enforceInvalid(lines(
				"function f() {",
				"\treturn(globalThis).Array();",
				"}",
			), "(globalThis).Array()", "Array"),
		},
	)
}

func TestNewForBuiltinsECMAVersion(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&new_for_builtins.NewForBuiltinsRule,
		[]rule_tester.ValidTestCase{
			{Code: `Promise()`, FileName: "file.js", LanguageOptions: rule.LanguageOptions{ECMAVersion: 5}},
			{Code: `Temporal.PlainDate()`, FileName: "file.js", LanguageOptions: rule.LanguageOptions{ECMAVersion: 2025}},
			{Code: `globalThis.Array()`, FileName: "file.js", LanguageOptions: rule.LanguageOptions{ECMAVersion: 2019}},
			{Code: `WebAssembly.Module(buffer)`, FileName: "file.js", Globals: map[string]any{"WebAssembly": "off"}},
			{Code: `new Symbol("")`, FileName: "file.js", Globals: map[string]any{"Symbol": "off"}},
		},
		[]rule_tester.InvalidTestCase{
			invalidWithLanguageOptions(
				enforceInvalid(`Promise()`, `Promise()`, "Promise"),
				rule.LanguageOptions{ECMAVersion: 2015},
			),
			invalidWithLanguageOptions(
				enforceInvalid(`globalThis.Array()`, `globalThis.Array()`, "Array"),
				rule.LanguageOptions{ECMAVersion: 2020},
			),
			invalidWithGlobals(
				invalidWithLanguageOptions(
					enforceInvalid(`Promise()`, `Promise()`, "Promise"),
					rule.LanguageOptions{ECMAVersion: 5},
				),
				map[string]any{"Promise": "readonly"},
			),
			invalidWithGlobals(
				enforceInvalid(`globalThis.Array()`, `globalThis.Array()`, "Array"),
				map[string]any{"Array": "off"},
			),
			invalidWithGlobals(
				enforceInvalid(lines("const {Array} = globalThis;", "Array();"), `Array()`, "Array"),
				map[string]any{"Symbol": "off"},
			),
		},
	)
}

func TestNewForBuiltinsGlobalAvailability(t *testing.T) {
	commonJSGlobal := enforceInvalid(`global.Array()`, `global.Array()`, "Array")
	commonJSGlobal.FileName = "commonjs-global.cjs"
	commonJSGlobal.Globals = nil

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&new_for_builtins.NewForBuiltinsRule,
		[]rule_tester.ValidTestCase{
			{Code: `window.Array()`, FileName: "file.js"},
			{Code: `self.Array()`, FileName: "file.js"},
			{Code: `global.Array()`, FileName: "file.js"},
			{Code: `global.Array()`, FileName: "commonjs-off.cjs", Globals: map[string]any{"global": "off"}},
			{Code: `WebAssembly.Module(buffer)`, FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			commonJSGlobal,
			invalidWithExactGlobals(
				enforceInvalid(`window.Array()`, `window.Array()`, "Array"),
				map[string]any{"window": "readonly"},
			),
			invalidWithExactGlobals(
				enforceInvalid(`self.Array()`, `self.Array()`, "Array"),
				map[string]any{"self": "writable"},
			),
			invalidWithExactGlobals(
				enforceInvalid(`global.Array()`, `global.Array()`, "Array"),
				map[string]any{"global": "readonly"},
			),
			invalidWithExactGlobals(
				enforceInvalid(`WebAssembly.Module(buffer)`, `WebAssembly.Module(buffer)`, "WebAssembly.Module"),
				map[string]any{"WebAssembly": "readonly"},
			),
		},
	)
}

func TestNewForBuiltinsScriptGlobals(t *testing.T) {
	scriptCall := func(code, target string, fix bool) rule_tester.InvalidTestCase {
		test := enforceInvalid(code, target, "Array")
		if !fix {
			test.Output = nil
		}
		return invalidWithLanguageOptions(test, rule.LanguageOptions{SourceType: "script"})
	}
	script := func(setup string, fix bool) rule_tester.InvalidTestCase {
		return scriptCall("const g = globalThis; "+setup+" g.Array(1);", "g.Array(1)", fix)
	}
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(), "tsconfig.json", t, &new_for_builtins.NewForBuiltinsRule, nil,
		[]rule_tester.InvalidTestCase{
			script(`var Array = () => [];`, false),
			invalidWithLanguageOptions(enforceWithoutFix(`const g = globalThis; with ({g: {Array: fn}}) { g.Array(1); }`, "g.Array(1)", "Array"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceWithoutFix(`with (obj) { const run = () => Array(); run(); }`, "Array()", "Array"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceInvalid(`with (Array()) {}`, "Array()", "Array"), rule.LanguageOptions{SourceType: "script"}),
			script(`with ({g: {Array: fn}}) {}`, true),
			script(`let Array; with (g) Array = fn;`, false),
			script(`with ({Object: custom}) Object.assign(g, {mode: 1});`, false),
			script(`const key = "mode"; with ({key: "Array"}) g[key] = fn;`, false),
			script(`with ({set x(v) { v.Array = fn; }}) x = g;`, false),
			script(`let x; with ({set x(v) { v[0].Array = fn; }}) x = [g];`, false),
			script(`with ({set x(v) { v[0].Array = fn; }}) { let x; x = [g]; }`, true),
			script(`const args = [{}]; with (args) push({Array: fn}); Object.assign(g, ...args);`, false),
			script(`const args = [{}]; with (obj) x = args; Object.assign(g, ...args);`, false),
			script(`function patch() {} const args = [{}]; with (obj) patch(args); Object.assign(g, ...args);`, false),
			script(`with ({key: "Array"}) { const key = "mode"; g[key] = fn; }`, true),
			invalidWithLanguageOptions(enforceWithoutFix(`const g = globalThis; var make = g.Error; g.make = fn; make("x");`, `make("x")`, "Error"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceWithoutFix(`var {Error: make} = globalThis; Reflect.set(globalThis, "make", fn); make();`, "make()", "Error"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceInvalid(`const g = globalThis; let make = g.Error; g.make = fn; make();`, "make()", "Error"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceInvalid(`const g = globalThis; function run() { var make = g.Error; g.make = fn; make(); } run();`, "make()", "Error"), rule.LanguageOptions{SourceType: "script"}),
			enforceInvalid(`const g = globalThis; var make = g.Error; g.make = fn; make();`, "make()", "Error"),
			script(`function Array() { return !!new.target; }`, false),
			script(`if (ok) { function Array() { return !!new.target; } }`, false),
			script(`{ let Array; { function Array() {} } }`, true),
			script(`label: function Array() { return 5; }`, false),
			scriptCall(`function run() { var g = globalThis; { function g() {} g.Array = () => []; } g.Array(1, 2); } run();`, "g.Array(1, 2)", false),
			scriptCall(`function run() { "use strict"; var g = globalThis; { function g() {} } g.Array(1); } run();`, "g.Array(1)", true),
			scriptCall(`function run() { var g = globalThis; { let g; { function g() {} } } g.Array(1); } run();`, "g.Array(1)", true),
			scriptCall(`function run() { var make = Array; switch (x) { case 1: function make() {} } make(1); }`, "make(1)", false),
			scriptCall(`function run() { var make = Array; { if (ok) function make() {} else function make() {} } make(1); }`, "make(1)", false),
			scriptCall(`const make = Array; function run() { { function make() {} } make(1); }`, "make(1)", false),
			scriptCall(`function run() { { function Array() { return !!new.target; } } Array(1); }`, "Array(1)", false),
			scriptCall(`function run() { { function Array() {} } } Array(1);`, "Array(1)", true),
			scriptCall(`function run(x = Array(1)) { { function Array() {} } }`, "Array(1)", true),
			scriptCall(`const key = "mode"; function run() { { function key() {} key.toString = () => "Array"; } globalThis[key] = fn; Array(1); }`, "Array(1)", false),
			scriptCall(`const key = "mode"; function run() { "use strict"; { function key() {} } globalThis[key] = fn; Array(1); }`, "Array(1)", true),
			scriptCall(`function run() { var set = Object.assign; { function set(g) { g.Array = fn; } } set(globalThis, {mode: 1}); Array(1); }`, "Array(1)", false),
			invalidWithLanguageOptions(enforceWithoutFix(`const flags = "g"; function run() { if (false) { function flags() {} } RegExp(/a/, flags); }`, "RegExp(/a/, flags)", "RegExp"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceWithoutFix(`var make = Array; { function make() {} } make(1);`, "make(1)", "Array"), rule.LanguageOptions{SourceType: "commonjs"}),
			invalidWithLanguageOptions(dateWithoutFix(`function run() { { function String() {} } Date(); }`), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(dateWithoutFix(`delete String; Date();`), rule.LanguageOptions{SourceType: "script"}),
			script(`var Array; delete ((Array));`, false),
			script(`delete (0, Array);`, true),
			script(`var root = g; g.root.Array = fn;`, false),
			script(`leaked = g; leaked.Array = () => [];`, false),
			script(`let local; local = g; local.mode = 1;`, true),
			script(`function leak(x) { x = g; arguments[0].Array = fn; } leak({});`, false),
			script(`function leak(x) { x = [g]; arguments[0][0].Array = fn; } leak([]);`, false),
			script(`function leak(x) { x = Object.assign.bind(null, g); arguments[0]({Array: fn}); } leak(null);`, false),
			script(`function f(x) { "use strict"; x = g; arguments[0].Array = fn; } f({});`, true),
			script(`function f(x, y = 0) { x = g; arguments[0].Array = fn; } f({});`, true),
			script(`const f = x => { x = g; x.mode = 1; }; f({});`, true),
			script(`if (ok) { var {Array} = replacements; }`, false),
			script(`for (var Array of replacements) {}`, false),
			script(`var Array; Array = fn;`, false),
			script(`var Array;`, true),
			script(`let Array = fn;`, true),
			script(`function run() { var Array = fn; } run();`, true),
			script(`this.Array = fn;`, false),
			script(`(() => { const root = this; root.Array = fn; })();`, false),
			script(`g.install = function (fn) { this.Array = fn; }; install(fn);`, false),
			script(`function install() { this.Array = fn; } install();`, false),
			script(`function install() { "use strict"; if (this) this.Array = fn; } install();`, true),
			script(`const box = { install(fn) { this.mode = fn; } }; box.install(fn);`, true),
			script(`const box = { install(fn) { "use strict"; this.Array = fn; } }; box.install(fn);`, true),
			// An object method can call itself without its receiver in sloppy mode.
			script(`const box = { install(fn) { this.Array = fn; } }; box.install(fn);`, false),
			script(`let n = 0; const box = { run: function run() { if (n++) this.Array = fn; else run(); } }; box.run();`, false),
			invalidWithLanguageOptions(enforceWithoutFix(`let n = 0; const box = { run() { if (n++) this.Array = fn; else (0, arguments.callee)(); } }; box.run(); Array();`, "Array()", "Array"), rule.LanguageOptions{SourceType: "commonjs"}),
			script(`const box = { install(fn) { this.Array = fn; } }; const f = box.install; f(fn);`, false),
			script(`const box = { run() { this.Array = fn; }, start() { const f = this.run; f(); } }; box.start();`, false),
			script(`const box = { run() { this.Array = fn; }, start() { "use strict"; (0, this.run)(); } }; box.start();`, false),
			script(`const box = { run() { this.Array = fn; }, start() { this.run(); } }; box.start();`, false),
			script(`const box = { run() { this.Array = fn; } }; box.start = function () { const f = this.run; f(); }; box.start();`, false),
			invalidWithLanguageOptions(enforceWithoutFix(`const box = { run() { this.Array = fn; }, start() { (0, this.run)(); } }; box.start(); Array();`, "Array()", "Array"), rule.LanguageOptions{SourceType: "commonjs"}),
			invalidWithLanguageOptions(enforceWithoutFix(`"use strict"; const g = globalThis; this.Array = fn; g.Array(1);`, "g.Array(1)", "Array"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceInvalid(`"use strict"; const g = globalThis; { function Array() {} } g.Array(1);`, "g.Array(1)", "Array"), rule.LanguageOptions{SourceType: "script"}),
			invalidWithLanguageOptions(enforceInvalid(`const g = globalThis; var Array = fn; this.Array = fn; g.Array(1);`, "g.Array(1)", "Array"), rule.LanguageOptions{SourceType: "commonjs"}),
			enforceInvalid(`const g = globalThis; var Array = fn; g.Array(1);`, "g.Array(1)", "Array"),
			enforceInvalid(`const g = globalThis; function Array() {} g.Array(1);`, "g.Array(1)", "Array"),
		},
	)
}

func invalidWithLanguageOptions(testCase rule_tester.InvalidTestCase, languageOptions rule.LanguageOptions) rule_tester.InvalidTestCase {
	testCase.LanguageOptions = languageOptions
	return testCase
}

func enforceWithoutFix(code, target, name string) rule_tester.InvalidTestCase {
	testCase := tsEnforceInvalid(code, target, name)
	testCase.Output = nil
	return testCase
}

func dateWithoutFix(code string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:   code,
		Errors: []rule_tester.InvalidTestCaseError{{MessageId: "error-date"}},
	}
}

func tsEnforceInvalid(code string, target string, name string) rule_tester.InvalidTestCase {
	testCase := enforceInvalid(code, target, name)
	testCase.FileName = "file.ts"
	return testCase
}

func tsValid(code string) rule_tester.ValidTestCase {
	testCase := jsValid(code)
	testCase.FileName = "file.ts"
	return testCase
}

func aliasWithInnerShadowInvalid() rule_tester.InvalidTestCase {
	code := lines(
		"const {Array: A} = globalThis;",
		"{",
		"\tconst A = function() {};",
		"\tA();",
		"}",
		"A();",
	)
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.js",
		Output: []string{lines(
			"const {Array: A} = globalThis;",
			"{",
			"\tconst A = function() {};",
			"\tA();",
			"}",
			"new A();",
		)},
		Errors: []rule_tester.InvalidTestCaseError{
			expectedErrorAfter(code, "}\n", "A()", messageIDEnforce, enforceMessage("Array")),
		},
	}
}

func disjointAliasPathsInvalid() rule_tester.InvalidTestCase {
	code := lines(
		"{",
		"\tconst {Array: A} = globalThis;",
		"\tA();",
		"}",
		"{",
		"\tconst {Map: A} = globalThis;",
		"\tA();",
		"}",
	)
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.js",
		Output: []string{lines(
			"{",
			"\tconst {Array: A} = globalThis;",
			"\tnew A();",
			"}",
			"{",
			"\tconst {Map: A} = globalThis;",
			"\tnew A();",
			"}",
		)},
		Errors: []rule_tester.InvalidTestCaseError{
			expectedError(code, "A()", messageIDEnforce, enforceMessage("Array")),
			expectedErrorAfter(code, "const {Map: A}", "A()", messageIDEnforce, enforceMessage("Map")),
		},
	}
}
