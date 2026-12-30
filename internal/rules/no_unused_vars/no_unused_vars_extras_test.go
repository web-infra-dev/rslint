// TestNoUnusedVarsExtras locks in cases that are absent from ESLint's
// upstream suite. Scope-sensitive and discarded self-update cases live in
// no_unused_vars_extras_scopes_test.go.
package no_unused_vars

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestNoUnusedVarsExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			// Expression wrappers are usage sites, so nested parentheses and TS
			// assertions must preserve the underlying reference.
			{Code: `const wrapped = 1; ((wrapped as number)!);`},

			// Computed and shorthand keys are value references.
			{Code: `const computed = "key"; ({ [computed]: true });`},
			{Code: `const shorthand = 1; ({ shorthand });`},

			// Closure containers preserve captured references.
			{Code: `let captured; const read = () => captured; read();`},

			// String-form options skip only the global scope.
			{
				Code:            `const globalOnly = 1;`,
				Options:         []interface{}{"local"},
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},

			// JavaScript-compatible regexp syntax uses regexp2.
			{Code: `const _unused = 1;`, Options: map[string]interface{}{"varsIgnorePattern": `(?<=_)unused`}},

			// Locks in upstream collectUnusedVariables() global-scope branch:
			// `local` ignores a script global but not an ES module binding.
			{
				Code:            `const scriptGlobal = 1;`,
				Options:         map[string]interface{}{"vars": "local"},
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            `const { x, nested: [y] } = source;`,
				Options:         map[string]interface{}{"vars": "local"},
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            `{ var blockVar = 1; } for (var loopVar of source) { consume(); }`,
				Options:         map[string]interface{}{"vars": "local"},
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},

			// Locks in upstream array-pattern precedence: only an identifier that
			// is a direct ArrayPattern child matches this option.
			{Code: `const [_direct] = source;`, Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"}},
			{Code: `const [[_nestedDirect]] = source;`, Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"}},
			{Code: `let _assigned; [_assigned] = source;`, Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"}},
			{
				Code: `const [_default = 1] = source;`,
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^unused$",
					"varsIgnorePattern":              "^_",
				},
			},

			// Locks in upstream isForInOfRef() direct-target arm. The equivalent
			// destructured targets are invalid cases below.
			{Code: `function f() { for (let item of source) { return true; } } f();`},
			{Code: `function f() { let item; for (item of source) { return true; } } f();`},

			// Locks in the final ignoreUsingDeclarations/hasRestSpreadSibling
			// gates for genuinely unused bindings.
			{Code: `using resource = getResource();`, Options: map[string]interface{}{"ignoreUsingDeclarations": true}},
			{Code: `const { ignored, ...rest } = source; consume(rest);`, Options: map[string]interface{}{"ignoreRestSiblings": true}},

			// A reference outside a class declaration consumes its outer binding.
			{Code: `class UsedClass { static make() { return new UsedClass(); } } consume(UsedClass);`},

			// `/* exported */` marks a global-scope binding used, whichever
			// declaration form binds it. A `var` reaches the global scope from
			// inside a block; the invalid cases below cover the forms that stay
			// block-scoped.
			{Code: `/* exported publicValue */ var publicValue = 1;`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `/* exported publicFn */ function publicFn() {}`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `/* exported PublicClass */ class PublicClass {}`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `/* exported destructured */ var { destructured } = source;`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `/* exported hoisted */ { var hoisted = 1; }`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},

			// Type parameters and value bindings live in separate declaration spaces:
			// a runtime value reference resolves to the outer value, while a type
			// reference resolves to the inner type parameter.
			{Code: `const T = 1; export function bar<T>(x: T) { return [T, x]; }`},
			{Code: `export function foo<T>(T: number) { return T; }`},
			{Code: `type T = number; export function f() { const T = 1; const x: T = 1; return [T, x]; }`},

			// Computed enum member names must not panic when resolving outer references,
			// and parenthesized computed keys remain dynamic (__computed) just like TypeScript's binder.
			{Code: `const x = 1; export enum E { ["a"] = x }`},
			{Code: `const k = "a"; const v = 1; export enum E { [k] = v }`},
			{Code: "const part = 'a'; const v = 1; export enum E { [`${part}`] = v }"},
			{Code: `const a = 1; export enum E { [("a")] = a }`},
			{Code: `const a = 1; export enum E { [("a")] = 1, "b" = a }`},
			{Code: `const a = 1; export enum E { [a] = 1 }`},
		},
		[]rule_tester.InvalidTestCase{
			// A dot-property name is not a reference to the local binding.
			extraUnusedCase(
				`const local = 1; object.local;`,
				"local",
				true,
				1,
				7,
				12,
				` object.local;`,
			),

			// An inner parameter does not use a shadowed outer binding.
			extraUnusedCase(
				`const item = 1; function use(item) { return item; } use(1);`,
				"item",
				true,
				1,
				7,
				11,
				` function use(item) { return item; } use(1);`,
			),

			// String-form "local" still checks nested scopes.
			{
				Code:    "function outer() { const local = 1; }\nouter();",
				Options: []interface{}{"local"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("local", true, 1, 26, 31, "function outer() {  }\nouter();"),
				},
			},

			// Diagnostics remain in source order across declarations.
			{
				Code: "const later = 1;\nconst earlier = 2;",
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("later", true, 1, 7, 12, "\nconst earlier = 2;"),
					extraUnusedError("earlier", true, 2, 7, 14, "const later = 1;\n"),
				},
			},

			// Real-user reports: report the last write, and keep comma-expression
			// updates unused when no later read consumes them.
			extraUnusedCase(
				"let x = [];\nx = x.concat(x);",
				"x",
				true,
				2,
				1,
				2,
				"",
			),
			extraUnusedCase(
				"let x = 0;\nx++, x = 0;\nx = 3;",
				"x",
				true,
				3,
				1,
				2,
				"",
			),

			// ---- Dimension 4: module containers remain local under vars:local ----
			{
				Code:    `export {}; const x = 1;`,
				Options: map[string]interface{}{"vars": "local"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", true, 1, 18, 19, `export {}; `),
				},
			},
			{
				Code:    `export {}; function x() {}`,
				Options: map[string]interface{}{"vars": "local"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", false, 1, 21, 22, `export {}; `),
				},
			},
			{
				Code:    `export {}; class X {}`,
				Options: map[string]interface{}{"vars": "local"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("X", false, 1, 18, 19, `export {}; `),
				},
			},
			{
				Code: `/*exported x*/ export {}; const x=1;`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", true, 1, 33, 34, `/*exported x*/ export {}; `),
				},
			},

			// ---- Dimension 4: vars:local distinguishes var and lexical loop/block scopes ----
			{
				Code:    `for(let x of source){}`,
				Options: map[string]interface{}{"vars": "local"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("x", true, 1, 9, 10, ""),
				},
			},
			{
				Code:    `{ let x=1; }`,
				Options: map[string]interface{}{"vars": "local"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", true, 1, 7, 8, `{  }`),
				},
			},

			// ---- Dimension 4: an export specifier never exports a nested shadow ----
			{
				Code: `const x=1; function f(){ const x=2; } f(); export {x};`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion(
						"x",
						true,
						1,
						32,
						33,
						`const x=1; function f(){  } f(); export {x};`,
					),
				},
			},
			{
				Code: `const x=1;for(let x of []){}export {x};`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("x", true, 1, 19, 20, ""),
				},
			},
			{
				Code: `const x=1;{const x=2;}export {x};`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", true, 1, 18, 19, `const x=1;{}export {x};`),
				},
			},
			{
				Code:    `const x=1;try{}catch(x){}export {x};`,
				Options: map[string]interface{}{"caughtErrors": "all"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("x", false, 1, 22, 23, ""),
				},
			},

			// ---- `/* exported */` reaches the global scope and nothing else ----
			{
				Code:            `/* exported blockScoped */ { let blockScoped = 1; }`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("blockScoped", true, 1, 34, 45, `/* exported blockScoped */ {  }`),
				},
			},
			{
				Code:            `/* exported blockFunction */ { function blockFunction() {} }`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("blockFunction", false, 1, 41, 54, `/* exported blockFunction */ {  }`),
				},
			},
			{
				Code:            `/* exported inner */ function outer() { var inner = 1; } outer();`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("inner", true, 1, 45, 50, `/* exported inner */ function outer() {  } outer();`),
				},
			},
			{
				Code:            `/* exported caught */ try {} catch (caught) {}`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Options: map[string]interface{}{
					"caughtErrors": "all",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("caught", false, 1, 37, 43, ""),
				},
			},
			// A directive marks its global used, so reportUsedIgnorePattern sees
			// an ignored name that is used after all.
			{
				Code:            `/* exported _publicValue */ var _publicValue = 1;`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Options: map[string]interface{}{
					"varsIgnorePattern":       "^_",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_publicValue", ". Used vars must not match /^_/u", 1, 33, 45),
				},
			},

			// ---- Dimension 4: sibling lexical scopes never share references ----
			{
				Code: `{const x=1;} {const x=2;consume(x)}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", true, 1, 8, 9, `{} {const x=2;consume(x)}`),
				},
			},

			// ---- Dimension 4: source ranges use ESLint's UTF-16 columns ----
			{
				Code: `"😀"; const 𝒳=1;`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("𝒳", true, 1, 13, 15, `"😀"; `),
				},
			},

			// ---- Dimension 4: class-local self references do not consume the declaration ----
			{
				Code: `class C{m(){return C}}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("C", false, 1, 7, 8, ""),
				},
			},
			{
				Code: `class C extends C{}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("C", false, 1, 7, 8, ""),
				},
			},

			// Locks in upstream direct ArrayPattern-parent checks: defaults and
			// rest elements are wrappers, so destructuredArrayIgnorePattern does
			// not apply to them.
			{
				Code:    `const [_x = 1] = arr;`,
				Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("_x", true, 1, 8, 10, ""),
				},
			},
			{
				Code:    `const [..._x] = arr;`,
				Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("_x", true, 1, 11, 13, ""),
				},
			},
			{
				Code:    `const [[_x = 1]] = arr;`,
				Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("_x", true, 1, 9, 11, ""),
				},
			},
			{
				Code:    `let _x; [..._x] = arr;`,
				Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("_x", true, 1, 13, 15, ""),
				},
			},
			{
				Code:    `const [x=1]=arr;`,
				Options: map[string]interface{}{"destructuredArrayIgnorePattern": "^_"},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("x", true, 1, 8, 9, ""),
				},
			},

			// Locks in upstream collectUnusedVariables() ordering: the array
			// pattern is considered before vars/args/caughtErrors categories.
			{
				Code: `const [_x] = arr; consume(_x);`,
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^_",
					"varsIgnorePattern":              "^_",
					"reportUsedIgnorePattern":        true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_x", ". Used elements of array destructuring must not match /^_/u", 1, 8, 10),
				},
			},
			{
				Code: `function f([_x]){consume(_x)} f([]);`,
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^_",
					"args":                           "none",
					"reportUsedIgnorePattern":        true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_x", ". Used elements of array destructuring must not match /^_/u", 1, 13, 15),
				},
			},
			{
				Code: `try{}catch([_x]){consume(_x)}`,
				Options: map[string]interface{}{
					"destructuredArrayIgnorePattern": "^_",
					"caughtErrors":                   "none",
					"reportUsedIgnorePattern":        true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_x", ". Used elements of array destructuring must not match /^_/u", 1, 13, 15),
				},
			},

			// Locks in upstream isForInOfRef(): the return-first exception does
			// not reach identifiers nested inside a destructuring target.
			{
				Code: `function f(){for(let [x] of obj){return true}} f()`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("x", true, 1, 23, 24, ""),
				},
			},
			{
				Code: `function f(){let x;for([x] of obj){return true}} f()`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("x", true, 1, 25, 26, ""),
				},
			},

			// Locks in upstream final suppression order: used bindings still
			// trigger reportUsedIgnorePattern before using/rest suppression.
			{
				Code: `const {_x,...rest}=obj; consume(_x,rest);`,
				Options: map[string]interface{}{
					"ignoreRestSiblings":      true,
					"varsIgnorePattern":       "^_",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_x", ". Used vars must not match /^_/u", 1, 8, 10),
				},
			},
			{
				Code: `using resource=getResource(); consume(resource);`,
				Options: map[string]interface{}{
					"ignoreUsingDeclarations": true,
					"varsIgnorePattern":       "^resource$",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("resource", ". Used vars must not match /^resource$/u", 1, 7, 15),
				},
			},
			{
				Code: `await using resource=getResource(); consume(resource);`,
				Options: map[string]interface{}{
					"ignoreUsingDeclarations": true,
					"varsIgnorePattern":       "^resource$",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("resource", ". Used vars must not match /^resource$/u", 1, 13, 21),
				},
			},
		},
	)
}

func TestNoUnusedVarsTypeOnlyLocalExports(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{Code: `type T = {}; export type { T };`},
			{Code: `interface M {} const M = 1; export type { M };`},
			{Code: `import { V } from "./foo"; export type { V };`},
			{Code: `const value = 1; export namespace N { export { value }; } consume(N);`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const value = 1; export type { value };`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("value", true, 1, 7, 12, ` export type { value };`),
				},
			},
			{
				Code: "function f() {}\nexport { type f as F };",
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("f", false, 1, 10, 11, "\nexport { type f as F };"),
				},
			},
			{
				Code: "type Token = {};\nnamespace Box {\n  const Token = 1;\n  export type { Token };\n}\nconsume(Box);",
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion(
						"Token",
						true,
						3,
						9,
						14,
						"type Token = {};\nnamespace Box {\n  \n  export type { Token };\n}\nconsume(Box);",
					),
				},
			},
			{
				Code: "let assigned;\nexport type { assigned };\nassigned = 1;",
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("assigned", true, 3, 1, 9, ""),
				},
			},
			// Computed enum member name referencing an outer binding keeps that binding used
			// and reports only genuinely unused declarations without panicking.
			{
				Code: `const x = 1; enum E { ["a"] = x }`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("E", false, 1, 19, 20, ""),
				},
			},
			{
				Code: `const unused = 1; export enum E { ["a"] = 2 }`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("unused", true, 1, 7, 13, ` export enum E { ["a"] = 2 }`),
				},
			},
			// Parenthesized computed key `[("a")]` is dynamic (`__computed`), so `b = a` consumes outer `a`
			// and only the unreferenced enum member `b` is reported.
			{
				Code: `const a = 1; export enum E { [("a")] = 1, b = a }`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("b", false, 1, 43, 44, ""),
				},
			},
			// Unparenthesized static computed key `["a"]` binds enum member `"a"`, shadowing outer `a`.
			{
				Code: `const a = 1; export enum E { ["a"] = 1, "b" = a }`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", true, 1, 7, 8, ` export enum E { ["a"] = 1, "b" = a }`),
				},
			},
		},
	)
}

func TestNoUnusedVarsUsedFastPath(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{Code: `const used = 1; consume(used);`},
			{
				Code: `const _used = 1; consume(_used);`,
				Options: map[string]interface{}{
					"varsIgnorePattern":       "^_",
					"reportUsedIgnorePattern": false,
				},
			},
			{
				Code: `function use(_arg) { consume(_arg); } use(1);`,
				Options: map[string]interface{}{
					"args":                    "all",
					"argsIgnorePattern":       "^_",
					"reportUsedIgnorePattern": false,
				},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const _used = 1; consume(_used);`,
				Options: map[string]interface{}{
					"varsIgnorePattern":       "^_",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_used", ". Used vars must not match /^_/u", 1, 7, 12),
				},
			},
			{
				Code: `function use(_arg) { consume(_arg); } use(1);`,
				Options: map[string]interface{}{
					"args":                    "all",
					"argsIgnorePattern":       "^_",
					"reportUsedIgnorePattern": true,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					extraUsedIgnoredError("_arg", ". Used args must not match /^_/u", 1, 14, 18),
				},
			},

			// Sole unparenthesized async arrow parameter must be replaced with `()`.
			{
				Code: `export const f = async a => {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 24, 25, `export const f = async () => {};`),
				},
			},
			{
				Code: `foo(1, async a => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 14, 15, `foo(1, async () => {});`),
				},
			},

			// Sole parameter with trailing comma must remove the comma too (not produce `(,)`).
			{
				Code: `export function foo(a,) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 21, 22, `export function foo() {}`),
				},
			},
			{
				Code: `export const f = (a,) => {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 19, 20, `export const f = () => {};`),
				},
			},
			{
				Code: `export const f = ({ a },) => {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 21, 22, `export const f = () => {};`),
				},
			},
			{
				Code: `export function foo(a /* keep */,) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 21, 22, `export function foo( /* keep */) {}`),
				},
			},

			// Runtime value reference resolves to outer `const T = 1`, leaving `<T>` unused.
			{
				Code: "const T = 1;\nexport function bar<T>() {\n  return T;\n}",
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("T", false, 2, 21, 22, ""),
				},
			},
			{
				Code: `const T = 1; export type Foo<T> = typeof T;`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("T", false, 1, 30, 31, ""),
				},
			},
			{
				Code: `const Foo = 1; export function bar() { interface Foo {} return Foo; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("Foo", false, 1, 50, 53, ""),
				},
			},

			// Under default args: "after-used", later write-only references and
			// destructured parameter defaults skip earlier unused parameters.
			{
				Code: `export function foo(a, b) { b = 1; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedError("b", true, 1, 29, 30, ""),
				},
			},
			{
				Code: `export function bar(a, { b = 1 }) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("b", true, 1, 26, 27, `export function bar(a) {}`),
				},
			},
			{
				Code: `export function baz(a, [b = 1]) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("b", true, 1, 25, 26, `export function baz(a) {}`),
				},
			},
			{
				Code: `export function qux(a, { b: { c } = {} }) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("c", true, 1, 31, 32, `export function qux(a) {}`),
				},
			},
			// Empty destructuring default declares no bindings, so `a` is still reported.
			{
				Code: `export function empty(a, {} = {}) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					extraUnusedErrorWithSuggestion("a", false, 1, 23, 24, `export function empty( {} = {}) {}`),
				},
			},
		},
	)
}

func TestNoUnusedVarsWithoutSourceFile(t *testing.T) {
	t.Parallel()
	listeners := NoUnusedVarsRule.Run(rule.RuleContext{}, nil)
	if len(listeners) != 0 {
		t.Fatalf("expected no listeners without a source file, got %d", len(listeners))
	}
}

// TestNoUnusedVarsIgnorePatternSchema locks in the fail-fast behavior for an
// invalid ignore pattern. Upstream builds `new RegExp(pattern, "u")` while
// creating the rule, so an invalid pattern like `"("` throws before any linting
// happens. rslint's equivalent surface is config validation: the schema marks
// every ignore-pattern option with `format: "regex"`, so the config is rejected
// up front instead of linting as if no pattern were configured.
func TestNoUnusedVarsIgnorePatternSchema(t *testing.T) {
	t.Parallel()

	patternOptions := []string{
		"varsIgnorePattern",
		"argsIgnorePattern",
		"caughtErrorsIgnorePattern",
		"destructuredArrayIgnorePattern",
	}
	for _, name := range patternOptions {
		invalid := []any{map[string]any{name: "("}}
		if err := ruleschema.Validate(NoUnusedVarsRule.Schema, invalid); err == nil {
			t.Errorf("expected an invalid %s regex to fail schema validation", name)
		}
		// Lookbehind is JS-legal but RE2-illegal; it must still validate,
		// proving the schema checks patterns with the ECMAScript engine, not
		// Go's regexp.
		valid := []any{map[string]any{name: "(?<=_)unused"}}
		if err := ruleschema.Validate(NoUnusedVarsRule.Schema, valid); err != nil {
			t.Errorf("expected a valid %s regex to pass schema validation, got: %v", name, err)
		}
	}
}

func extraUnusedCase(code string, name string, assigned bool, line int, column int, endColumn int, suggestionOutput string) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code: code,
		Errors: []rule_tester.InvalidTestCaseError{
			extraUnusedError(name, assigned, line, column, endColumn, suggestionOutput),
		},
	}
}

func extraUnusedError(name string, assigned bool, line int, column int, endColumn int, suggestionOutput string) rule_tester.InvalidTestCaseError {
	action := "defined"
	if assigned {
		action = "assigned a value"
	}
	result := rule_tester.InvalidTestCaseError{
		MessageId: "unusedVar",
		Message:   "'" + name + "' is " + action + " but never used.",
		Line:      line,
		Column:    column,
		EndLine:   line,
		EndColumn: endColumn,
	}
	if suggestionOutput != "" {
		result.Suggestions = []rule_tester.InvalidTestCaseSuggestion{
			{
				MessageId: "removeVar",
				Output:    suggestionOutput,
			},
		}
	}
	return result
}

func extraUnusedErrorWithSuggestion(name string, assigned bool, line int, column int, endColumn int, suggestionOutput string) rule_tester.InvalidTestCaseError {
	result := extraUnusedError(name, assigned, line, column, endColumn, "")
	result.Suggestions = []rule_tester.InvalidTestCaseSuggestion{
		{
			MessageId: "removeVar",
			Output:    suggestionOutput,
		},
	}
	return result
}

func extraUsedIgnoredError(name string, additional string, line int, column int, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: "usedIgnoredVar",
		Message:   "'" + name + "' is marked as ignored but is used" + additional + ".",
		Line:      line,
		Column:    column,
		EndLine:   line,
		EndColumn: endColumn,
	}
}

func TestNoUnusedVarsOptionsCachedByRuleSet(t *testing.T) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	opts := []any{map[string]any{"varsIgnorePattern": "^_"}}

	first := parseOptionsForContext(ctx, opts)
	second := parseOptionsForContext(ctx, opts)
	if first != second {
		t.Fatal("same rule set and options should reuse compiled Config")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if parseOptionsForContext(ctx, opts) != first {
			t.Fatal("expected cached Config")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm option lookup, got %v", allocs)
	}

	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	if parseOptionsForContext(otherCtx, opts) == first {
		t.Fatal("different rule sets must not share compiled Config")
	}

	// A rule-local global cache would retain handles past their
	// rule set, even for patterns too large for the shared cache.
	large := []any{map[string]any{"varsIgnorePattern": "^" + strings.Repeat("a", 5000) + "$"}}
	re := parseOptionsForContext(ctx, large).varsIgnoreRe
	if re == nil || parseOptionsForContext(ctx, large).varsIgnoreRe != re {
		t.Fatal("expected to reuse the compiled pattern within the rule set")
	}
	if parseOptionsForContext(otherCtx, large).varsIgnoreRe == re {
		t.Fatal("an oversized pattern escaped its rule set")
	}
}

func TestEnumMemberNameMatchesTSBinder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code   string
		want   string
		wantOK bool
	}{
		{code: `enum E { A = 1 }`, want: "A", wantOK: true},
		{code: `enum E { "a" = 1 }`, want: "a", wantOK: true},
		{code: `enum E { ["a"] = 1 }`, want: "a", wantOK: true},
		{code: "enum E { [`a`] = 1 }", want: "a", wantOK: true},
		{code: `enum E { [1] = 1 }`, want: "1", wantOK: true},
		{code: `enum E { [("a")] = 1 }`, want: "", wantOK: false},
		{code: `enum E { [computed] = 1 }`, want: "", wantOK: false},
		{code: `enum E { [] = 1 }`, want: "", wantOK: false},
		{code: `enum E { [()] = 1 }`, want: "", wantOK: false},
	}

	for _, tc := range cases {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/enum.ts", PathKey: "/enum.ts"}, tc.code, core.ScriptKindTS)
		if sf == nil || sf.Statements == nil || len(sf.Statements.Nodes) == 0 {
			t.Fatalf("failed to parse %q", tc.code)
		}
		enumDecl := sf.Statements.Nodes[0]
		members := enumDecl.MemberList()
		if members == nil || len(members.Nodes) == 0 {
			t.Fatalf("expected enum member in %q", tc.code)
		}
		got, ok := enumMemberName(members.Nodes[0].Name())
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("enumMemberName(%q) = (%q, %v), want (%q, %v)", tc.code, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestNoUnusedVarsLargeDestructuringFallback(t *testing.T) {
	const count = 256
	var bindings []string
	var uses []string
	for i := range count {
		bindings = append(bindings, fmt.Sprintf("v%d", i), fmt.Sprintf("_v%d", i))
		uses = append(uses, fmt.Sprintf("v%d", i))
	}
	validCode := fmt.Sprintf(
		"const { %s } = source;\nuse(%s);\n",
		strings.Join(bindings, ", "),
		strings.Join(uses, ", "),
	)
	invalidCode := fmt.Sprintf(
		"const { %s, extraUnused } = source;\nuse(%s);\n",
		strings.Join(bindings, ", "),
		strings.Join(uses, ", "),
	)

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    validCode,
				Options: []any{map[string]any{"varsIgnorePattern": "^_"}},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    invalidCode,
				Options: []any{map[string]any{"varsIgnorePattern": "^_"}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unusedVar",
						Message:   "'extraUnused' is assigned a value but never used. Allowed unused vars must match /^_/u.",
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{
								MessageId: "removeVar",
								Output:    validCode,
							},
						},
					},
				},
			},
		},
	)
}

func TestNoUnusedVarsRepeatedVarDeclFallbackLinearStorage(t *testing.T) {
	const count = 1024
	code := "export function run() {\n" +
		strings.Repeat("  for (var i = 0; i < 10; i++) { work(); }\n", count) +
		"}\n"

	// Verify zero diagnostics on the exported function with 1,024 repeated `var i` declarations.
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnusedVarsRule,
		[]rule_tester.ValidTestCase{
			{Code: code},
		},
		nil,
	)

	// Verify the lazy fallback index shares one backing reference slice across
	// all 1,024 `var i` declaration roots (O(D + R) storage, not O(D * R)).
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/repeated-var.ts",
		PathKey:  "/repeated-var.ts",
	}, code, core.ScriptKindTS)
	binder.BindSourceFile(sf)

	ac := &analysisContext{
		allUsages:          make(map[*ast.Symbol][]*ast.Node),
		writeRefs:          make(map[*ast.Symbol][]*ast.Node),
		localExportTargets: make(map[*ast.Symbol]bool),
		seenMergedSymbols:  make(map[*ast.Symbol]bool),
	}
	collectSymbolUsages(nil, sf.AsNode(), ac.allUsages, ac.writeRefs, ac.localExportTargets, nil, scopeanalysis.JSXRuntime{})

	runDecl := sf.Statements.Nodes[0]
	if got := ac.usagesForDefinition(runDecl, "run"); len(got) != 0 {
		t.Fatalf("expected 0 fallback usages for run, got %d", len(got))
	}

	var iGroups [][]*ast.Node
	for key, groups := range ac.usagesByDeclRootAndName {
		if key.name != "i" {
			continue
		}
		if len(groups) != 1 {
			t.Fatalf("expected 1 shared group slice for key %+v, got %d", key, len(groups))
		}
		iGroups = append(iGroups, groups[0])
	}
	if len(iGroups) != count {
		t.Fatalf("expected %d declaration-root entries for i, got %d", count, len(iGroups))
	}
	expectedBacking := &iGroups[0][0]
	for idx, group := range iGroups {
		if len(group) != 2*count {
			t.Fatalf("group %d len = %d, want %d", idx, len(group), 2*count)
		}
		if &group[0] != expectedBacking {
			t.Fatalf("group %d duplicated backing slice instead of sharing O(D + R) storage", idx)
		}
	}
}
