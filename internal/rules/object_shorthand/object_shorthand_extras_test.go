package object_shorthand

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestObjectShorthandExtras(t *testing.T) {
	avoidArrows := []any{"always", map[string]any{"avoidExplicitReturnArrows": true}}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&ObjectShorthandRule,
		[]rule_tester.ValidTestCase{
			// ---- Lexical tracking under avoidExplicitReturnArrows: true ----
			// Nested arrow using `this` / `new.target` / `arguments` blocks enclosing arrow conversion.
			{
				Code:    `function outer() { return { foo: () => { const inner = () => this; return inner; } }; }`,
				Options: avoidArrows,
			},
			{
				Code:    `function outer() { return { foo: () => { const inner = () => new.target; return inner; } }; }`,
				Options: avoidArrows,
			},
			{
				Code:    `function outer() { return { foo: () => { const inner = () => arguments; return inner; } }; }`,
				Options: avoidArrows,
			},
			// Unicode-escaped `arguments` inside non-arrow function must still be tracked.
			{
				Code:    `function outer() { return { foo: () => { return argument\u0073[0]; } }; }`,
				Options: avoidArrows,
			},
			// Arrow using `super` inside a derived class method.
			{
				Code:    `class Derived extends Base { m() { return { foo: () => { return super.m(); } }; } }`,
				Options: avoidArrows,
			},
			// Outer function-scope `let arguments` is not shadowed inside the arrow;
			// converting the arrow to a method would bind the method's own `arguments`.
			{
				Code:    `function outer() { let arguments = 1; return { foo: () => { return arguments; } }; }`,
				Options: avoidArrows,
			},
			// Actual `arguments` references in computed member access and shorthand properties
			// still capture outer `arguments` and must not be converted.
			{
				Code:     `function outer() { let arguments = 1; return { foo: () => { return obj[arguments]; } }; }`,
				FileName: "script.js",
				TSConfig: "tsconfig.allow-js.json",
				Options:  avoidArrows,
			},
			{
				Code:     `function outer() { let arguments = 1; return { foo: () => { return { arguments }; } }; }`,
				FileName: "script.js",
				TSConfig: "tsconfig.allow-js.json",
				Options:  avoidArrows,
			},
			{
				Code:    `function outer() { return { foo: () => { return obj[arguments]; } }; }`,
				Options: avoidArrows,
			},
			{
				Code:    `function outer() { return { foo: () => { return { arguments }; } }; }`,
				Options: avoidArrows,
			},
			// Computed method key referencing outer function's `arguments` (without
			// a local block shadow) blocks arrow→method conversion.
			{
				Code:            `function f() { return { m: () => { return { [arguments[0]]() {} }; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Explicit Program-scope `const arguments` binding referenced inside
			// an arrow in a computed method key must block arrow→method conversion
			// because converting to a method would shadow it with the method's own
			// implicit `arguments`.
			{
				Code: `const arguments = ["start"];
const api = {
  [({ key: () => { return arguments[0]; } }).key()]() {}
};`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Direct Program-scope `const arguments` binding referenced inside
			// an arrow property blocks arrow→method conversion.
			{
				Code:            `const arguments = ["START"]; const api = { key: () => { return arguments[0]; } };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Inline `/* global arguments */` comment declares a Program-scope
			// global variable, so referencing it in an arrow inside a computed
			// method key must block arrow→method conversion.
			{
				Code: `/* global arguments */
const api = {
  [({ key: () => { return arguments[0]; } }).key()]() {}
};`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Configured `languageOptions.globals.arguments: "readonly"` declares
			// a Program-scope global variable and blocks arrow→method conversion.
			{
				Code: `const api = {
  [({ key: () => { return arguments[0]; } }).key()]() {}
};`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Globals:         map[string]any{"arguments": "readonly"},
			},
			// Type references to an enclosing function's `<arguments>` type
			// parameter match ESLint + @typescript-eslint/parser scope tracking.
			{
				Code:    `function make<arguments>() { return { id: <T extends arguments>(value: T) => { return value; } }; }`,
				Options: avoidArrows,
			},
			{
				Code:    `function make<arguments>() { return { id: (value: arguments) => { return value; } }; }`,
				Options: avoidArrows,
			},
			// Module-level `type arguments = string;` is shadowed by a nearer
			// enclosing non-arrow function's implicit `arguments` in
			// @typescript-eslint/scope-manager, so ESLint reports nothing.
			{
				Code:            `type arguments = string; function make() { return { id: (value: arguments) => { return value; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Body control for parameter-default case: inside the function body,
			// `make`'s implicit `arguments` shadows module-level `type arguments`.
			{
				Code: `type arguments = string;
function make() {
  const options = {
    create: () => { return { ["key" as arguments]() {} }; }
  };
  return options;
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Body control for TypeQuery (`keyof typeof arguments`): inside `make`'s
			// body, FunctionScope binds `arguments` to `make`'s implicit `arguments`.
			{
				Code: `function make() {
  const options = {
    create: () => { return { ["length" as keyof typeof arguments]() {} }; }
  };
  return options;
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Runtime control: reading runtime `arguments[0]` inside a default
			// parameter initializer still accesses `make`'s `arguments` at runtime
			// and must stay protected.
			{
				Code: `function make(options = {
  create: () => { return arguments[0]; }
}) {
  return options;
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Control for function-local `type arguments = string;` removed:
			// without the type-only declaration, `make`'s implicit `arguments`
			// remains value-capable and binds `keyof typeof arguments`.
			{
				Code: `export function make() {
  return {
    create: () => { return { ["length" as keyof typeof arguments]() {} }; }
  };
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Default mode leaves explicit-return arrows alone without registering lexical listeners.
			{
				Code: `const o = { foo: () => { return 1; }, bar() { return 2; }, a };`,
			},
			// Consistent modes accept uniform longform or uniform shorthand.
			{
				Code:    `const o = { a: 1, b: function() {} };`,
				Options: []any{"consistent"},
			},
			{
				Code:    `const o = { a: b, c: function named() {} };`,
				Options: []any{"consistent-as-needed"},
			},
		},
		[]rule_tester.InvalidTestCase{
			// Inner non-arrow function binds its own `this` and `arguments`, so outer arrow is still convertible.
			{
				Code:    `function outer() { return { foo: () => { function inner() { return [this, arguments, new.target]; } return inner; } }; }`,
				Options: avoidArrows,
				Output:  []string{`function outer() { return { foo() { function inner() { return [this, arguments, new.target]; } return inner; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			// Non-reference `arguments` property names (`obj.arguments`, `{ arguments: 1 }`)
			// do not capture outer `arguments`, so the arrow is safely convertible.
			{
				Code:     `function outer() { let arguments = 1; return { foo: () => { return obj.arguments; } }; }`,
				FileName: "script.js",
				TSConfig: "tsconfig.allow-js.json",
				Options:  avoidArrows,
				Output:   []string{`function outer() { let arguments = 1; return { foo() { return obj.arguments; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 48},
				},
			},
			{
				Code:     `function outer() { let arguments = 1; return { foo: () => { return { arguments: 1 }; } }; }`,
				FileName: "script.js",
				TSConfig: "tsconfig.allow-js.json",
				Options:  avoidArrows,
				Output:   []string{`function outer() { let arguments = 1; return { foo() { return { arguments: 1 }; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 48},
				},
			},
			{
				Code:    `function outer() { return { foo: () => { return obj.arguments; } }; }`,
				Options: avoidArrows,
				Output:  []string{`function outer() { return { foo() { return obj.arguments; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			{
				Code:    `function outer() { return { foo: () => { return { arguments: 1 }; } }; }`,
				Options: avoidArrows,
				Output:  []string{`function outer() { return { foo() { return { arguments: 1 }; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			// Block-scoped `let arguments` inside the arrow body shadows `arguments`
			// before and after conversion, so the arrow is safely convertible.
			{
				Code:    `function outer() { return { foo: () => { let arguments = 1; return arguments; } }; }`,
				Options: avoidArrows,
				Output:  []string{`function outer() { return { foo() { let arguments = 1; return arguments; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			// Block-scoped `const arguments` inside the arrow body shadows `arguments`
			// inside a nested method's computed property name too.
			{
				Code:            `function f() { return { m: () => { const arguments = ["key"]; return { [arguments[0]]() {} }; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`function f() { return { m() { const arguments = ["key"]; return { [arguments[0]]() {} }; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 25},
				},
			},
			// Positive control for explicit Program-scope `arguments`: when the
			// arrow does not reference `arguments`, shorthand conversion still applies.
			{
				Code: `const arguments = ["start"];
const api = {
  [({ key: () => { return "start"; } }).key()]() {}
};`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output: []string{`const arguments = ["start"];
const api = {
  [({ key() { return "start"; } }).key()]() {}
};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 3, Column: 7},
				},
			},
			// Arrow parameter named `arguments` shadows Program-scope `const arguments`,
			// so converting the arrow to a method keeps `arguments` bound to the parameter.
			{
				Code:            `const arguments = ["START"]; const api = { key: (arguments) => { return arguments[0]; } };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`const arguments = ["START"]; const api = { key(arguments) { return arguments[0]; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 44},
				},
			},
			// Destructured arrow parameter named `arguments` also shadows outer `arguments`.
			{
				Code:            `const arguments = ["START"]; const api = { key: ({ arguments }) => { return arguments[0]; } };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`const arguments = ["START"]; const api = { key({ arguments }) { return arguments[0]; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 44},
				},
			},
			// Arrow parameter named `arguments` also shadows inline `/* global arguments */`.
			{
				Code: `/* global arguments */
const api = { key: (arguments) => { return arguments[0]; } };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output: []string{`/* global arguments */
const api = { key(arguments) { return arguments[0]; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 2, Column: 15},
				},
			},
			// Configured `languageOptions.globals.arguments: "off"` leaves `arguments`
			// undeclared in Program scope, so the diagnostic fires while unsafe autofix
			// is withheld for the unresolved `arguments` reference.
			{
				Code: `const api = {
  [({ key: () => { return arguments[0]; } }).key()]() {}
};`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Globals:         map[string]any{"arguments": "off"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 2, Column: 7},
				},
			},
			// Inline `/* global arguments: off */` overrides configured readonly global
			// (diagnostic fires; autofix withheld for unresolved `arguments`).
			{
				Code: `/* global arguments: off */
const api = {
  [({ key: () => { return arguments[0]; } }).key()]() {}
};`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Globals:         map[string]any{"arguments": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 3, Column: 7},
				},
			},
			// Generic arrow function produces valid generic method shorthand (must not wrap `<T>` in parens).
			{
				Code:    `function make<T>() { return { id: <U extends T>(value: U) => { return value; } }; }`,
				Options: avoidArrows,
				Output:  []string{`function make<T>() { return { id<U extends T>(value: U) { return value; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 31},
				},
			},
			// Arrow capturing an outer arrow's `arguments` parameter: keep ESLint's
			// diagnostic while withholding the unsafe autofix (converting to a method
			// would shadow the outer arrow's `arguments` binding).
			{
				Code: `function build(rows) {
  return rows.map(({ arguments }) => ({
    first: () => { return arguments[0]; }
  }));
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 3, Column: 5},
				},
			},
			// Same outer arrow capture under commonjs sourceType: diagnostic with no autofix.
			{
				Code: `function build(rows) {
  return rows.map(({ arguments }) => ({
    first: () => { return arguments[0]; }
  }));
}`,
				FileName:        "script.js",
				TSConfig:        "tsconfig.allow-js.json",
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 3, Column: 5},
				},
			},
			// Arrow declaring its own destructured `({ arguments })` parameter safely
			// autofixes because the parameter continues to shadow the method's implicit `arguments`.
			{
				Code:            `const o = { first: ({ arguments }) => { return arguments[0]; } };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`const o = { first({ arguments }) { return arguments[0]; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 13},
				},
			},
			// Arrow capturing an outer block's `const arguments`: keep ESLint's
			// diagnostic while withholding the unsafe autofix.
			{
				Code:            `{ const arguments = ["Ada"]; const o = { first: () => { return arguments[0]; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 42},
				},
			},
			// Top-level unresolved `arguments` (no enclosing non-arrow function) keeps
			// ESLint's diagnostic while withholding unsafe autofix.
			{
				Code:    `const o = { foo: () => { return arguments; } };`,
				Options: avoidArrows,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 13},
				},
			},
			// `var arguments;` inside an arrow merges with a method's implicit
			// `arguments` on conversion (changing `typeof arguments` from
			// `"undefined"` to `"object"`), so keep the diagnostic without autofix.
			{
				Code:            `function build() { return { read: () => { var arguments; return typeof arguments; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			// Unresolved `typeof arguments` in module scope: keep ESLint's diagnostic
			// without unsafe autofix (`"undefined"` would become `"object"`).
			{
				Code:            `const routes = { [({ key: () => { return typeof arguments; } }).key()]() {} };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 22},
				},
			},
			// Positive control: parameter `(arguments)` continues to shadow the
			// method's implicit `arguments`, so autofix is safe.
			{
				Code:            `function build() { return { read: (arguments) => { return typeof arguments; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`function build() { return { read(arguments) { return typeof arguments; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			// Positive control: block-scoped `const arguments = 1;` inside the arrow
			// continues to shadow the method's implicit `arguments`, so autofix is safe.
			{
				Code:            `function build() { return { read: () => { const arguments = 1; return typeof arguments; } }; }`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`function build() { return { read() { const arguments = 1; return typeof arguments; } }; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 29},
				},
			},
			// Control at module scope: `type arguments = string;` without an enclosing
			// non-arrow function is a type-only reference and safely autofixes.
			{
				Code:            `type arguments = string; export const o = { id: (value: arguments) => { return value; } };`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`type arguments = string; export const o = { id(value: arguments) { return value; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 45},
				},
			},
			// Default parameter initializer sits outside `make`'s body, so `make`'s
			// implicit `arguments` does not shadow module-level `type arguments = string;`.
			{
				Code: `type arguments = string;
function make(options = {
  create: () => { return { ["key" as arguments]() {} }; }
}) {
  return options;
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output: []string{`type arguments = string;
function make(options = {
  create() { return { ["key" as arguments]() {} }; }
}) {
  return options;
}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 3, Column: 3},
				},
			},
			// TypeScript TypeQuery (`keyof typeof arguments`) in a default parameter
			// initializer is erased at runtime and skipped by FunctionScope.isValidResolution,
			// so it reports and safely autofixes.
			{
				Code: `function make(options = {
  create: () => { return { ["length" as keyof typeof arguments]() {} }; }
}) {
  return options;
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output: []string{`function make(options = {
  create() { return { ["length" as keyof typeof arguments]() {} }; }
}) {
  return options;
}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 2, Column: 3},
				},
			},
			// TypeQuery referencing an explicit outer `declare namespace arguments`:
			// keep ESLint's diagnostic while withholding the autofix (converting `key`
			// to a method introduces `arguments: IArguments` and causes TS2339 on
			// `typeof arguments.method`).
			{
				Code: `declare namespace arguments { const method: string; }
declare function route(config: { key(): string }): any;
export class Controller {
  @route({ key: (): typeof arguments.method => { return "GET"; } })
  index() {}
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 4, Column: 12},
				},
			},
			// TypeQuery referencing a `declare global` ambient `namespace arguments`
			// outside any non-arrow function: keep ESLint's diagnostic while
			// withholding the autofix (converting `key` to a method introduces
			// `arguments: IArguments` and changes `typeof arguments.length` from
			// `string` to `number`).
			{
				Code: `declare global {
  namespace arguments { const length: string; }
}
declare function route(config: { key(): string }): any;
export class Controller {
  @route({ key: (): typeof arguments.length => { return "GET"; } })
  index() {}
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 6, Column: 12},
				},
			},
			// Function-local type-only `type arguments = string;` makes `make`'s
			// `arguments` variable non-value in @typescript-eslint/scope-manager,
			// so `keyof typeof arguments` does not bind to `make` and reports + autofixes.
			{
				Code: `export function make() {
  type arguments = string;
  return {
    create: () => { return { ["length" as keyof typeof arguments]() {} }; }
  };
}`,
				Options:         avoidArrows,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output: []string{`export function make() {
  type arguments = string;
  return {
    create() { return { ["length" as keyof typeof arguments]() {} }; }
  };
}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 4, Column: 5},
				},
			},
			// methodsIgnorePattern cached via OptionCache still filters matching names and flags others.
			{
				Code:    `const o = { onClick: () => { return 1; }, handleClick: () => { return 2; } };`,
				Options: []any{"always", map[string]any{"avoidExplicitReturnArrows": true, "methodsIgnorePattern": "^on[A-Z]"}},
				Output:  []string{`const o = { onClick: () => { return 1; }, handleClick() { return 2; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedMethodShorthand", Line: 1, Column: 43},
				},
			},
			// consistent-as-needed reports when all longform properties are redundant.
			{
				Code:    `const o = { a: a, b: function() {} };`,
				Options: []any{"consistent-as-needed"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectedAllPropertiesShorthanded", Line: 1, Column: 11},
				},
			},
		},
	)
}

func TestObjectShorthandEnterOnlyListeners(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/object_shorthand.ts",
		PathKey:  "/object_shorthand.ts",
	}, `function outer() { return { foo: () => { return arguments; }, a: a, b() {} }; }`, core.ScriptKindTS)
	ctx := rule.RuleContext{SourceFile: sf}

	optionSets := [][]any{
		nil,
		{"always"},
		{"always", map[string]any{"avoidExplicitReturnArrows": true}},
		{"methods", map[string]any{"avoidExplicitReturnArrows": true, "avoidQuotes": true}},
		{"properties"},
		{"never"},
		{"consistent"},
		{"consistent-as-needed"},
	}
	for _, opts := range optionSets {
		listeners := ObjectShorthandRule.Run(ctx, opts)
		if _, hasIdent := listeners[ast.KindIdentifier]; hasIdent {
			t.Fatalf("opts %v unexpectedly registered KindIdentifier", opts)
		}
		for kind := range listeners {
			phase := uint(kind) / uint(rule.ListenerPhaseStride)
			if phase&1 != 0 && kind != rule.ListenerOnExit(ast.KindEndOfFile) {
				t.Fatalf("opts %v registered unexpected non-EOF exit listener kind %d", opts, kind)
			}
		}
	}
}
