package no_restricted_globals

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// TestNoRestrictedGlobalsExtras locks in branches and edge shapes that the
// upstream test suite doesn't exercise. Each case carries an inline comment
// pointing at the specific branch / Dimension 4 row / tsgo AST quirk it
// covers, so future refactors can't silently regress them without breaking a
// named lock-in. Upstream migration lives in
// no_restricted_globals_upstream_test.go.
func TestNoRestrictedGlobalsExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoRestrictedGlobalsRule,
		[]rule_tester.ValidTestCase{
			// ---- Optimization lock-in: a same-named binding anywhere in the file
			// keeps global-object shadow checks lexical rather than file-wide ----
			{
				Code: `const f = function window() { window.foo(); };`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
			{
				Code: `const C = class window { method() { return window.foo; } };`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
			{
				Code: `const C = class window extends window.foo { m() { return window.foo; } };`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
			// ---- Binder parity: `export import` lives only in container.Symbol().Exports(),
			// never in container.Locals, so checkGlobalObject must respect it via utils.IsShadowed ----
			{
				Code: `namespace NS { export const X = { foo: 1 }; } export import window = NS.X; window.foo;`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
			{
				Code: `namespace Outer { namespace NS { export const X = { foo: 1 }; } export import window = NS.X; window.foo; }`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
			{
				Code: "export {};\ndeclare global { interface Window { x: string } }\nconst global = { foo: 1 };\nglobal.foo;",
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true, "globalObjects": []interface{}{"global"},
				}},
				Globals: map[string]any{"global": "readonly"},
			},
			{
				Code: "namespace global { export const foo = 1; }\nglobal.foo;",
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true, "globalObjects": []interface{}{"global"},
				}},
				Globals: map[string]any{"global": "readonly"},
			},

			// ---- Dimension 4: parenthesized / assertion-wrapped receiver ----
			// ESLint's own astUtils.isSpecificMemberAccess / getStaticPropertyName
			// also don't see through TSNonNullExpression or TSAsExpression (they
			// aren't MemberExpressions), so upstream doesn't report these either —
			// this matches upstream, not a divergence.
			{
				Code:    `window!.foo()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
			},
			{
				Code:    `(window as any).foo()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
			},

			// ---- Dimension 4: access/key forms — dynamic (non-static) computed key never matches ----
			// Locks in the `getStaticPropertyName` falsy branch: a computed member
			// access whose key can't be resolved statically must not report, even
			// when the runtime value could coincide with a restricted name.
			{
				Code:    `let key = "foo"; window[key]();`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
			},

			// ---- Dimension 4: nesting — var hoists to the enclosing function only ----
			{
				Code:    `function outer() { var foo; function inner() { foo; } }`,
				Options: []interface{}{"foo"},
			},

			// ---- Dimension 4: graceful degradation — rest element in a binding pattern is a declaration ----
			{
				Code:    `const {...foo} = obj;`,
				Options: []interface{}{"foo"},
			},

			// ---- Real-user: parameter shadowing in a forEach/arrow callback (the rule's canonical `event` motivation) ----
			{
				Code:    `elements.forEach((event) => { doSomething(event); });`,
				Options: []interface{}{"event"},
			},
			// ---- Real-user: common restricted names collide constantly with plain object keys ----
			{
				Code:    `const config = { name: 'foo', self: 1 };`,
				Options: []interface{}{"name", "self"},
			},
			// ---- Real-user: enum members commonly collide with short/common restricted names ----
			{
				Code:    `enum Test { foo, bar }`,
				Options: []interface{}{"foo"},
			},

			// ---- Branch lock-in: restrictedGlobals.length === 0 short-circuits to a no-op ----
			{
				Code:    `foo`,
				Options: []interface{}{},
			},

			// ---- Branch lock-in: import specifier original (module export) name is not a scope reference ----
			{
				Code:    `import { foo as bar } from 'mod'; bar;`,
				Options: []interface{}{"foo"},
			},
			// ---- Branch lock-in: re-export original name is not a scope reference (only real for `export ... from`) ----
			{
				Code:    `export { foo as bar } from 'other';`,
				Options: []interface{}{"foo"},
			},

			// ---- Branch lock-in: local export specifiers resolve in type/dual spaces ----
			{
				Code:    `type Event = { code: string }; export type { Event };`,
				Options: []interface{}{"Event"},
			},
			{
				Code:    `interface Event { code: string } export { type Event };`,
				Options: []interface{}{"Event"},
			},
			{
				Code:    `type Event = { code: string }; export { Event };`,
				Options: []interface{}{"Event"},
			},
			{
				Code:    `interface Event { code: string } export { Event as MyEvent };`,
				Options: []interface{}{"Event"},
			},
			{
				Code:    `const Event = 1; export { Event };`,
				Options: []interface{}{"Event"},
			},

			// ---- Options coverage: bare (unwrapped) string, matching the CLI single-option shape ----
			{Code: `bar`, Options: "foo"},
			// ---- Options coverage: bare (unwrapped) object, matching the CLI single-option shape ----
			{Code: `window.bar()`, Options: map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
			// ---- Options coverage: nil options is a safe no-op ----
			{Code: `foo`, Options: nil},

			// ---- Branch lock-in: all case/default clauses of a switch share one
			// CaseBlock scope, so a `let` in a later clause shadows a reference to
			// the same name in an earlier clause ----
			{
				Code:    `switch (x) { case 0: foo; break; case 1: let foo; }`,
				Options: []interface{}{"foo"},
			},

			// ---- Dimension 4: JSX tag names — a lowercase/hyphenated tag name
			// (`<foo />`) names an intrinsic element, not a variable reference —
			// it must not be checked even when "foo" is restricted ----
			{
				Code:    `const element = <foo />;`,
				Options: []interface{}{"foo"},
				Tsx:     true,
			},
			{
				Code:    `const element = <foo-bar></foo-bar>;`,
				Options: []interface{}{"foo-bar"},
				Tsx:     true,
			},

			// ---- Branch lock-in: an empty-string entry in `globals` is not a
			// valid identifier and must be filtered out rather than restricting
			// the empty property name ----
			{
				Code:    `window[""];`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{""}, "checkGlobalObject": true}},
			},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Optimization lock-in: SourceFile.HasIdentifier collects normalized
			// names, so the whole-file candidate gate must retain escaped uses ----
			{
				Code:    `\u0066oo;`,
				Options: []interface{}{"foo"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 1, Column: 1, EndLine: 1, EndColumn: 9},
				},
			},

			// ---- Optimization lock-in: the no-binding cache and the exact
			// shadowed-binding fallback may coexist in one source file ----
			{
				Code: `window.foo();
function f(window: any) { window.foo(); }
window.foo();`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 11},
					{MessageId: "defaultMessage", Line: 3, Column: 8, EndLine: 3, EndColumn: 11},
				},
			},
			{
				Code: `interface window {}
window.foo();`,
				Options: []interface{}{map[string]interface{}{
					"globals": []interface{}{"foo"}, "checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 2, Column: 8, EndLine: 2, EndColumn: 11},
				},
			},

			// ---- Dimension 4: parenthesized global-object receiver ----
			{
				Code:    `(window).foo()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 10, EndLine: 1, EndColumn: 13}},
			},
			{
				Code:    `((window)).foo()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 12, EndLine: 1, EndColumn: 15}},
			},

			// ---- Dimension 4: numeric / template-literal computed keys ----
			{
				Code:    `window[0]()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"0"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 9}},
			},
			{
				Code:    "window[`foo`]()",
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 13}},
			},

			// ---- Dimension 4: null/boolean/BigInt computed keys ----
			// ESLint's astUtils.getStaticStringValue resolves `null`/`true`/`false`
			// literals (via node.value) and BigInt literals (via node.bigint) to
			// their string form, so `window[null]` is equivalent to `window["null"]`.
			{
				Code:    `window[null]()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"null"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 12}},
			},
			{
				Code:    `window[true]()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"true"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 12}},
			},
			{
				Code:    `window[false]()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"false"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 13}},
			},
			{
				Code:    `window[123n]()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"123"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 12}},
			},

			// ---- Dimension 4: nesting — a reference outside every declaring function is not shadowed ----
			{
				Code:    `function outer() { function inner() { var foo; } } foo;`,
				Options: []interface{}{"foo"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 52, EndLine: 1, EndColumn: 55}},
			},

			// ---- Dimension 4: graceful degradation — spread in an object literal reads the value ----
			{
				Code:    `const obj = {...foo};`,
				Options: []interface{}{"foo"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 17, EndLine: 1, EndColumn: 20}},
			},

			// ---- Branch lock-in: isInTypeContext's ExpressionWithTypeArguments case
			// excludes class `extends` (a value context) but not `implements` /
			// `interface extends` — upstream itself never tests the `extends`
			// side of this distinction.
			{
				Code:    `class Derived extends Test {}`,
				Options: []interface{}{"Test"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 23, EndLine: 1, EndColumn: 27}},
			},

			// ---- Branch lock-in: last entry wins when the same name is restricted twice ----
			{
				Code:    `foo`,
				Options: []interface{}{"foo", map[string]interface{}{"name": "foo", "message": "second wins"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "customMessage", Message: "Unexpected use of 'foo'. second wins", Line: 1, Column: 1, EndLine: 1, EndColumn: 4}},
			},

			// ---- Options coverage: bare (unwrapped) string matching the CLI single-option shape ----
			{
				Code:    `foo`,
				Options: "foo",
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 1, EndLine: 1, EndColumn: 4}},
			},
			// ---- Options coverage: bare (unwrapped) object matching the CLI single-option shape ----
			{
				Code:    `window.foo()`,
				Options: map[string]interface{}{"globals": []interface{}{"foo"}, "checkGlobalObject": true},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 11}},
			},

			// ---- Branch lock-in: a default parameter value is evaluated in the
			// parameter environment, which is a *parent* of the function body's
			// variable environment — a `var` in the body does not shadow a
			// reference in a default value ----
			{
				Code:    `function f(a = foo) { var foo; }`,
				Options: []interface{}{"foo"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 16, EndLine: 1, EndColumn: 19}},
			},

			// ---- Dimension 4: JSX tag names — a capitalized tag name is a real
			// reference to a component variable and must still be checked ----
			{
				Code:    `const el = <Foo />;`,
				Options: []interface{}{"Foo"},
				Tsx:     true,
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 13, EndLine: 1, EndColumn: 16}},
			},

			// ---- Dimension 4: access/key forms — BigInt computed keys beyond
			// int64 range must still normalize to their full decimal string, not
			// silently degrade to raw literal text ----
			{
				Code:    `window[0x10000000000000000n]()`,
				Options: []interface{}{map[string]interface{}{"globals": []interface{}{"18446744073709551616"}, "checkGlobalObject": true}},
				Globals: map[string]any{"window": "readonly"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "defaultMessage", Line: 1, Column: 8, EndLine: 1, EndColumn: 28}},
			},

			// ---- >8 restricted globals (bypasses small-set text pre-filter) +
			// named FunctionExpression / ClassExpression depth tracking ----
			{
				Code: `const f = function window() { window.g9(); };
const C = class window { m() { window.g9(); } };
window.g9();
g10;`,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"g1", "g2", "g3", "g4", "g5", "g6", "g7", "g8", "g9", "g10"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 3, Column: 8, EndLine: 3, EndColumn: 10},
					{MessageId: "defaultMessage", Line: 4, Column: 1, EndLine: 4, EndColumn: 4},
				},
			},
			// ---- Nested named FunctionExpression depth tracking: depth increments
			// and decrements cleanly across nested same-named expressions so a
			// trailing global reference still reports ----
			{
				Code: `const f = function window() {
  window.foo();
  const inner = function window() { window.foo(); };
  window.foo();
  return inner;
};
window.foo();`,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 7, Column: 8, EndLine: 7, EndColumn: 11},
				},
			},
			// ---- Scope created inside a named ClassExpression's decorator sits
			// outside the class's inner name scope, so window.foo there still reports ----
			{
				Code: `const C = (@dec(() => window.foo) class window { m() { return window.foo; } });`,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 1, Column: 30, EndLine: 1, EndColumn: 33},
				},
			},

			// ---- Local export specifiers without a matching local declaration
			// still report restricted globals (matching ESLint + ts-eslint) ----
			{
				Code:    `export type { Event };`,
				Options: []interface{}{"Event"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Message: "Unexpected use of 'Event'.", Line: 1, Column: 15, EndLine: 1, EndColumn: 20},
				},
			},
			{
				Code:    `export { type Event };`,
				Options: []interface{}{"Event"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Message: "Unexpected use of 'Event'.", Line: 1, Column: 15, EndLine: 1, EndColumn: 20},
				},
			},
			{
				Code:    `const Event = 1; export type { Event };`,
				Options: []interface{}{"Event"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Message: "Unexpected use of 'Event'.", Line: 1, Column: 32, EndLine: 1, EndColumn: 37},
				},
			},
			{
				Code:    `const Event = 1; export { type Event };`,
				Options: []interface{}{"Event"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Message: "Unexpected use of 'Event'.", Line: 1, Column: 32, EndLine: 1, EndColumn: 37},
				},
			},
		},
	)
}

// TestNoRestrictedGlobalsOptionsCachePerFileIsolation verifies that caching
// parsedConfig via rule.CachedByOptions does not leak per-file global
// declarations (e.g. window enabled in file A, off in file B) across runs.
func TestNoRestrictedGlobalsOptionsCachePerFileIsolation(t *testing.T) {
	t.Parallel()

	source := `window.foo();`
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/cache.ts", PathKey: "/cache.ts"}, source, core.ScriptKindTS)
	binder.BindSourceFile(file)

	opts := []any{map[string]any{
		"globals":           []any{"foo"},
		"checkGlobalObject": true,
	}}
	var optCache rule.OptionCache

	runWithWindow := func(access rule.GlobalAccess) int {
		fileCache := rule.NewFileCache()
		fileCache.Options = &optCache
		count := 0
		ctx := (rule.RuleContext{
			SourceFile: file,
			Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, map[string]rule.GlobalAccess{"window": access}, nil, nil),
		}).WithFileCache(fileCache).WithReporter(NoRestrictedGlobalsRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
			count++
		})
		listeners := NoRestrictedGlobalsRule.Run(ctx, opts)
		if len(listeners) == 0 {
			return count
		}
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(walk)
			if fn := listeners[rule.ListenerOnExit(n.Kind)]; fn != nil {
				fn(n)
			}
			return false
		}
		walk(file.AsNode())
		return count
	}

	if got := runWithWindow(rule.GlobalAccessReadonly); got != 1 {
		t.Fatalf("with window readonly: got %d diagnostics, want 1", got)
	}
	if got := runWithWindow(rule.GlobalAccessOff); got != 0 {
		t.Fatalf("with window off: got %d diagnostics, want 0", got)
	}
	if got := runWithWindow(rule.GlobalAccessReadonly); got != 1 {
		t.Fatalf("with window readonly again: got %d diagnostics, want 1", got)
	}
}

func TestNoRestrictedGlobalsLongExpressionAndNestedNamedExprSpans(t *testing.T) {
	terms := make([]string, 256)
	for i := range terms {
		terms[i] = "window.innerWidth"
	}
	longValid := "const total = " + strings.Join(terms, " + ") + ";"
	longInvalid := longValid + "\nwindow.foo();"

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoRestrictedGlobalsRule,
		[]rule_tester.ValidTestCase{
			{
				Code: longValid,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
			// Nested named FunctionExpressions with the same name as a global object:
			// both inner and outer references remain shadowed.
			{
				Code: `const f = function window() {
  const g = function window() {
    window.foo();
  };
  window.foo();
  return g;
};`,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: longInvalid,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 2, Column: 8, EndLine: 2, EndColumn: 11},
				},
			},
			// After nested named FunctionExpression / ClassExpression spans expire,
			// subsequent references resolve to the global object again.
			{
				Code: `const f = function window() {
  const g = class window {
    m() { window.foo(); }
  };
  window.foo();
  return g;
};
window.foo();`,
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
				}},
				Globals: map[string]any{"window": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 8, Column: 8, EndLine: 8, EndColumn: 11},
				},
			},
			// Global-scope augmentation (`declare global { ... }`) does not shadow `global`.
			{
				Code: "export {};\ndeclare global { interface Window { x: string } }\nglobal.foo;",
				Options: []interface{}{map[string]interface{}{
					"globals":           []interface{}{"foo"},
					"checkGlobalObject": true,
					"globalObjects":     []interface{}{"global"},
				}},
				Globals: map[string]any{"global": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 3, Column: 8, EndLine: 3, EndColumn: 11},
				},
			},
		},
	)
}

type countingInlineGlobalsLoader struct {
	loads   int
	globals map[string]rule.GlobalAccess
}

func (l *countingInlineGlobalsLoader) LoadInlineGlobals() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
	l.loads++
	return l.globals, nil
}

// TestNoRestrictedGlobalsLargeGlobalObjectsLazyLoading verifies that large
// globalObjects lists (>8 names) skip upfront full-file scans and eager
// ctx.Globals.Access calls, resolving global declarations lazily only on
// matching identifier references while preserving full behavioral parity.
func TestNoRestrictedGlobalsLargeGlobalObjectsLazyLoading(t *testing.T) {
	const customCount = 36
	customGlobalObjects := make([]any, customCount)
	for i := range customCount {
		customGlobalObjects[i] = fmt.Sprintf("customGlobal%d", i)
	}
	opts := []any{map[string]any{
		"globals":           []any{"foo"},
		"checkGlobalObject": true,
		"globalObjects":     customGlobalObjects,
	}}

	runWithLazyGlobals := func(source string, inline map[string]rule.GlobalAccess) (int, int) {
		file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/lazy.ts", PathKey: "/lazy.ts"}, source, core.ScriptKindTS)
		binder.BindSourceFile(file)
		loader := &countingInlineGlobalsLoader{globals: inline}
		diagnostics := 0
		ctx := (rule.RuleContext{
			SourceFile: file,
			Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, loader),
		}).WithFileCache(rule.NewFileCache()).WithReporter(NoRestrictedGlobalsRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
			diagnostics++
		})
		listeners := NoRestrictedGlobalsRule.Run(ctx, opts)
		if len(listeners) == 0 {
			return diagnostics, loader.loads
		}
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(walk)
			if fn := listeners[rule.ListenerOnExit(n.Kind)]; fn != nil {
				fn(n)
			}
			return false
		}
		walk(file.AsNode())
		return diagnostics, loader.loads
	}

	inline := map[string]rule.GlobalAccess{
		"customGlobal5": rule.GlobalAccessReadonly,
		"customGlobal6": rule.GlobalAccessOff,
		"customGlobal7": rule.GlobalAccessReadonly,
	}

	// File with no configured global-object references: zero inline global loads.
	if diags, loads := runWithLazyGlobals(`const x = 1; bar.baz();`, inline); diags != 0 || loads != 0 {
		t.Fatalf("unrelated file: got diags=%d loads=%d, want 0, 0", diags, loads)
	}

	// Parse-error files with a local global-object binding must still respect shadowing.
	if diags, _ := runWithLazyGlobals(`function f(customGlobal5: any) { customGlobal5.foo(); if ( }`, inline); diags != 0 {
		t.Fatalf("parse-error shadowed file: got diags=%d, want 0", diags)
	}

	// Rule registers only KindIdentifier (no FunctionExpression/ClassExpression or exit listeners).
	sample := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/listeners.ts", PathKey: "/listeners.ts"}, `window.foo();`, core.ScriptKindTS)
	binder.BindSourceFile(sample)
	sampleCtx := (rule.RuleContext{
		SourceFile: sample,
		Globals: rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, &countingInlineGlobalsLoader{
			globals: map[string]rule.GlobalAccess{"window": rule.GlobalAccessReadonly},
		}),
	}).WithFileCache(rule.NewFileCache())
	sampleListeners := NoRestrictedGlobalsRule.Run(sampleCtx, []any{map[string]any{
		"globals":           []any{"foo"},
		"checkGlobalObject": true,
	}})
	if len(sampleListeners) != 1 || sampleListeners[ast.KindIdentifier] == nil {
		t.Fatalf("expected only KindIdentifier listener, got %d listeners", len(sampleListeners))
	}

	// Property names matching configured global objects do not trigger global loads.
	if diags, loads := runWithLazyGlobals(`const obj = { customGlobal5: 1 }; obj.customGlobal5;`, inline); diags != 0 || loads != 0 {
		t.Fatalf("property-name collision: got diags=%d loads=%d, want 0, 0", diags, loads)
	}

	// Unrestricted member accesses on configured global objects skip global loads and scope walks.
	if diags, loads := runWithLazyGlobals(`customGlobal5.bar() + customGlobal5.baz();`, inline); diags != 0 || loads != 0 {
		t.Fatalf("unrestricted member access: got diags=%d loads=%d, want 0, 0", diags, loads)
	}

	// Declared vs off custom global objects resolve lazily on first identifier hit,
	// and subsequent declared global objects preserve locals-binding results.
	code := `
function f(customGlobal5: any) { customGlobal5.foo(); }
const g = function customGlobal7() { customGlobal7.foo(); };
customGlobal5.foo();
customGlobal6.foo();
customGlobal7.foo();
customGlobal8.foo();
`
	if diags, loads := runWithLazyGlobals(code, inline); diags != 2 || loads != 1 {
		t.Fatalf("large custom globalObjects parity: got diags=%d loads=%d, want 2, 1", diags, loads)
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoRestrictedGlobalsRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    `customGlobal6.foo(); customGlobal8.foo();`,
				Options: opts,
				Globals: map[string]any{"customGlobal5": "readonly", "customGlobal6": "off"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    code,
				Options: opts,
				Globals: map[string]any{"customGlobal5": "readonly", "customGlobal6": "off", "customGlobal7": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "defaultMessage", Line: 4, Column: 15, EndLine: 4, EndColumn: 18},
					{MessageId: "defaultMessage", Line: 6, Column: 15, EndLine: 6, EndColumn: 18},
				},
			},
		},
	)
}

func TestNoRestrictedGlobalsLinearShadowCache(t *testing.T) {
	t.Parallel()

	runRule := func(fileName, source string, opts []any, globals map[string]rule.GlobalAccess) int {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePath(fileName),
			PathKey:  tspath.PathKey(fileName),
		}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		diags := 0
		ctx := (rule.RuleContext{
			SourceFile: sf,
			Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, &countingInlineGlobalsLoader{globals: globals}),
		}).WithFileCache(rule.NewFileCache()).WithReporter(NoRestrictedGlobalsRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
			diags++
		})
		listeners := NoRestrictedGlobalsRule.Run(ctx, opts)
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			return n.ForEachChild(walk)
		}
		walk(sf.AsNode())
		return diags
	}

	windowOpts := []any{map[string]any{
		"globals":           []any{"innerWidth"},
		"checkGlobalObject": true,
	}}
	windowGlobals := map[string]rule.GlobalAccess{"window": rule.GlobalAccessReadonly}

	// 1. Named function expression outside a 512-term left-associative sum must
	// not trigger quadratic parent walks or suppress diagnostics.
	const sumTerms = 512
	var sumBuilder strings.Builder
	sumBuilder.WriteString("const w = function window() {};\nconst total = ")
	for i := range sumTerms {
		if i > 0 {
			sumBuilder.WriteString(" + ")
		}
		sumBuilder.WriteString("window.innerWidth")
	}
	sumBuilder.WriteString(";\n")
	if got := runRule("/sum.ts", sumBuilder.String(), windowOpts, windowGlobals); got != sumTerms {
		t.Fatalf("sum fixture diagnostics = %d, want %d", got, sumTerms)
	}

	// 2. Many functions with distinct locally shadowed restricted names stay local (no file-wide scans).
	const fnCount = 512
	var fnBuilder strings.Builder
	restrictedNames := make([]any, fnCount)
	for i := range fnCount {
		name := fmt.Sprintf("g%d", i)
		restrictedNames[i] = name
		fmt.Fprintf(&fnBuilder, "function f%d(%s: number) { return %s; }\n", i, name, name)
	}
	if got := runRule("/fns.ts", fnBuilder.String(), restrictedNames, nil); got != 0 {
		t.Fatalf("distinct shadowed functions diagnostics = %d, want 0", got)
	}

	// 3. Chained callbacks (`Promise.resolve().then(() => window.innerWidth)...`)
	// including a shadowed `(window) => window.innerWidth` callback and a
	// block-body callback preserve exact diagnostics while scaling linearly via
	// utils.ShadowCache.
	const chainLen = 256
	var chainBuilder strings.Builder
	chainBuilder.WriteString("Promise.resolve()")
	for i := range chainLen {
		switch i {
		case chainLen / 2:
			chainBuilder.WriteString(".then((window) => window.innerWidth)")
		case chainLen/2 + 1:
			chainBuilder.WriteString(".then(() => { return window.innerWidth; })")
		default:
			chainBuilder.WriteString(".then(() => window.innerWidth)")
		}
	}
	chainBuilder.WriteString(";\n")
	if got := runRule("/callbacks.ts", chainBuilder.String(), windowOpts, windowGlobals); got != chainLen-1 {
		t.Fatalf("chained callbacks diagnostics = %d, want %d", got, chainLen-1)
	}

	// 4. An unrelated helper containing `function` and `for` must not regress
	// block-body callback diagnostics or outer-scope reuse.
	var blockBuilder strings.Builder
	blockBuilder.WriteString("function warmup(xs: number[]) { for (const x of xs) consume(x); }\nPromise.resolve()")
	for range chainLen {
		blockBuilder.WriteString(".then(() => { return window.innerWidth; })")
	}
	blockBuilder.WriteString(";\n")
	if got := runRule("/block-callbacks.ts", blockBuilder.String(), windowOpts, windowGlobals); got != chainLen {
		t.Fatalf("block callbacks diagnostics = %d, want %d", got, chainLen)
	}

	// 5. Local export specifiers without ctx.Refs (and on parse-error files)
	// still respect local type/interface declarations via scopeanalysis fallback.
	if got := runRule("/export-type-valid.ts", `type Event = { code: string }; export type { Event };`, []any{"Event"}, nil); got != 0 {
		t.Fatalf("export type valid without RefStore: got %d diagnostics, want 0", got)
	}
	if got := runRule("/export-type-iface.ts", `interface Event { code: string } export { type Event };`, []any{"Event"}, nil); got != 0 {
		t.Fatalf("export { type Event } without RefStore: got %d diagnostics, want 0", got)
	}
	if got := runRule("/export-type-parse-err.ts", `type Event = { code: string }; export type { Event }; if (`, []any{"Event"}, nil); got != 0 {
		t.Fatalf("export type parse-error file: got %d diagnostics, want 0", got)
	}
	if got := runRule("/export-type-undeclared.ts", `export type { Event };`, []any{"Event"}, nil); got != 1 {
		t.Fatalf("undeclared export type without RefStore: got %d diagnostics, want 1", got)
	}
}
