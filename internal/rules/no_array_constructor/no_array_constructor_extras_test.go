package no_array_constructor

// TestNoArrayConstructorExtras locks in branches and edge shapes that the
// upstream test suite doesn't exercise. Each case carries an inline comment
// pointing at the specific branch / Dimension 4 row / tsgo AST quirk it
// covers, so future refactors can't silently regress them without breaking a
// named lock-in.
//
// N/A Dimension 4 rows:
//   - Access/key forms: the rule never inspects a property or key, only the
//     callee identifier, its type arguments, and the argument list.
//   - Declaration/container forms (class/function declaration vs expression):
//     the rule targets Call/New expressions, not declarations.
//   - SpreadAssignment in an object literal / RestElement in a binding
//     pattern: the rule never inspects object literals or binding patterns.
//   - Overload signatures / `abstract` / `declare` members, empty class/
//     function bodies: already exercised by the upstream-migrated
//     "no semicolon required after TypeScript syntax" block
//     (`declare function foo()`, `function foo(): []`, ...).

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func jsdocDirectFixCase(code, marker, output, fileName string) rule_tester.InvalidTestCase {
	testCase := directFixCase(code, marker, output)
	testCase.FileName = fileName
	testCase.TSConfig = "tsconfig.allow-js.json"
	return testCase
}

func TestNoArrayConstructorExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoArrayConstructorRule,
		[]rule_tester.ValidTestCase{
			// A recoverable empty TypeScript type-argument list still means the
			// call carried explicit type arguments. typescript-eslint stops at its
			// parser diagnostic and never runs this rule or offers an autofix.
			{Code: `Array<>(1, 2);`},

			// ---- Dimension 4: TS non-null assertion callee ----
			// `Array!` is a TSNonNullExpression, never collapsed back to a
			// bare Identifier by ESTree either, so upstream's
			// `node.callee.type !== "Identifier"` check also stays silent.
			{Code: `Array!();`},
			{Code: `new Array!();`},

			// ---- Dimension 4: TS type-expression wrapper callee ----
			{Code: `(Array as any)();`},
			{Code: `(Array satisfies Function)();`},

			// ---- Dimension 2: scoping — shadowed by function declaration ----
			{Code: `function Array() {} new Array();`},
			// ---- Dimension 2: scoping — shadowed by class declaration ----
			{Code: `class Array {} new Array();`},
			// ---- Dimension 2: scoping — shadowed by nested block `let` ----
			{Code: `{ let Array = class {}; new Array(); }`},
			// ---- Dimension 2: scoping — shadowed by catch parameter ----
			{Code: `try {} catch (Array) { new Array(); }`},
			// ---- Dimension 2: scoping — shadowed by a default import ----
			{Code: `import Array from "my-array"; new Array();`},
			// ---- Dimension 2: scoping — outer parameter shadow reaches
			// deeply nested arrows ----
			{Code: `function f(Array) { return () => () => new Array(); }`},

			// ---- Dimension 2: scoping — TypeScript type-space declarations.
			// scope-manager gives a type alias, interface, type parameter, or
			// type-only import an `Array` variable with identifiers, so upstream
			// stays silent even though TypeScript itself still resolves the call
			// to the global. ----
			{Code: `type Array = {}; Array();`},
			{Code: `interface Array {} Array();`},
			{Code: `import type { Array } from "my-array"; Array();`},
			{Code: `function f<Array>() { Array(); }`},
			{Code: `class C<Array> { m() { Array(); } }`},
			// A real outer binding still shadows the call when a JSDoc template
			// with the same name is attached to the intervening class.
			{
				Code:     `function outer(Array) { /** @template Array */ class C { m(){ Array() } } }`,
				FileName: "no-array-constructor-jsdoc-authored-outer.js",
				TSConfig: "tsconfig.allow-js.json",
			},
			// ---- Dimension 2: scoping — class type parameter inside a static
			// member, which scope-manager keeps in the lexical scope chain while
			// TypeScript's resolver hides it ----
			{Code: `class C<Array> { static m() { Array(); } }`},

			// ---- Dimension 2: scoping — scope-manager puts a function's
			// parameter initializers in the same scope as its body declarations,
			// so a body binding shadows the call in a default value ----
			{Code: `function f(x = Array()) { var Array; }`},
			{Code: `function f(x = Array()) { let Array; }`},
			{Code: `function f(x = Array()) { function Array() {} }`},
			{Code: `function f(x = Array()) { class Array {} }`},
			// A `var` reaches the function scope from any depth.
			{Code: `function f(x = Array()) { if (a) { var Array; } }`},
			// The shadow also reaches a call nested inside the default value.
			{Code: `function f(x = () => Array()) { var Array; }`},
			{Code: `const g = (x = Array()) => { var Array; };`},
			// A parameter decorator is not an initializer, but scope-manager
			// still resolves a reference directly inside one against the
			// decorated function's own scope.
			{Code: `class C { m(@dec(Array()) x: number) { var Array; } }`},
			{Code: `class C { m(@dec(Array()) x: number) { let Array; } }`},
			{Code: `class C { m(@dec(Array()) x: number, Array: any) { } }`},
			// Evaluating an object member's computed name does not enter that
			// member's function scope, so the decorated method stays visible.
			{Code: `class C { m(@dec({ [Array()]() {} }) x: number, Array: any) { } }`},
			{Code: `class C { m(@dec({ get [Array()]() { return 1 } }) x: number, Array: any) { } }`},
			// The enclosing class stays in the chain, so its name and type
			// parameters shadow a call nested inside a parameter decorator.
			{Code: "class Array { m(@dec(() => Array()) x: number) { } }"},
			{Code: "class C<Array> { m(@dec(() => Array()) x: number) { } }"},
			// A class's own decorator is evaluated in the scope holding the
			// class, but a reference sitting directly in one, with no scope in
			// between, still resolves against the class scope.
			{Code: `@dec(Array()) class C<Array> { }`},
			{Code: `const C = @dec(Array()) class Array { };`},
			// A class declaration's name is declared in the scope holding the
			// class, so it shadows the call wherever the decorator resolves.
			{Code: `@dec(() => Array()) class Array { }`},

			// ---- Dimension 2: scoping — a member's decorators and computed
			// name are evaluated in the enclosing class or object literal, so
			// only that outer scope shadows a call there ----
			{Code: `class C<Array> { @dec(Array()) m() { } }`},
			{Code: `class C<Array> { [Array()]() { } }`},
			{Code: `class Array { [Array()]() { } }`},

			// ---- Dimension 2: scoping — a function declaration with no block
			// to hold it is defined in the innermost scope that already exists
			// at its position, which is the function scope the parameter
			// initializer resolves against ----
			{Code: `function f(x = Array()) { if (a) function Array() {} }`},
			{Code: `function f(x = Array()) { lbl: function Array() {} }`},
			{Code: `function f(x = Array()) { while (a) function Array() {} }`},

			// ---- Dimension 2: scoping — a TypeScript namespace body is a
			// scope of its own, so a declaration inside it shadows the global
			// constructor for the whole module block ----
			{Code: `namespace N { const Array = () => 123; Array(); }`},
			{Code: `namespace N { function Array() {} new Array(); }`},
			{Code: `namespace N { import Array = globalThis.Array; Array(); }`},
			// A `var` in a namespace hoists to the module block, not out of it.
			{Code: `namespace N { var Array = 1; { new Array(); } }`},
			// The shadow reaches into nested namespaces, which are ordinary
			// lexical children of the outer module block.
			{Code: `namespace N { const Array = () => 1; namespace M { Array(); } }`},
			// A dotted namespace name declares nothing itself, but the body
			// it opens is still a scope of its own.
			{Code: `namespace N.Array { const Array = () => 1; Array(); }`},
			{Code: `namespace N { const Array = () => 1; namespace M.Array { Array(); } }`},
			// The body of a `declare global` augmentation is a scope of its
			// own, so its declarations do shadow a call written inside it.
			{Code: `export {}; declare global { interface Array {} const a: any; Array(); }`},

			// Real-user: eslint/eslint#12273 (closed as intentional — a
			// single non-spread argument is left alone even when it's
			// obviously not a length, since the rule has no type
			// information to tell `Array('3')` apart from `Array(3)`).
			{Code: `Array('3');`},

			// Real-user: eslint/eslint#19494 (open at the time of porting —
			// a known upstream false negative). `new (0, Array)()` calls the
			// global Array constructor via a comma-operator callee, but the
			// callee is a BinaryExpression, not an Identifier, so neither
			// upstream nor this port detects it. Locked in to match
			// upstream's current (imperfect) behavior rather than silently
			// diverging from it.
			{Code: `new (0, Array)();`},
		},
		[]rule_tester.InvalidTestCase{
			// TypeScript's parser installs its library `Array` variable even when
			// an authored global override is `off`, so getVariableByName still
			// finds the constructor. Espree's corresponding behavior remains in
			// the upstream suite under file.js.
			{
				Code:    `Array();`,
				Globals: map[string]any{"Array": "off"},
				Output:  []string{`[];`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "preferLiteral", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}},
			},
			directFixCase(
				`/* global Array:off */ Array();`,
				`Array()`,
				`/* global Array:off */ [];`,
			),

			// ---- Dimension 2: scoping — JSDoc @template tags remain comments
			// to ESTree and scope-manager even though tsgo creates synthetic type
			// parameters from them and attaches those to the host declaration. ----
			jsdocDirectFixCase(
				`/** @template Array */ function f(){ Array() }`,
				`Array()`,
				`/** @template Array */ function f(){ [] }`,
				"no-array-constructor-jsdoc-function.js",
			),
			jsdocDirectFixCase(
				`/** @template Array */ const f = () => Array();`,
				`Array()`,
				`/** @template Array */ const f = () => [];`,
				"no-array-constructor-jsdoc-arrow.js",
			),
			jsdocDirectFixCase(
				`/** @template Array */ class C { m(){ Array() } }`,
				`Array()`,
				`/** @template Array */ class C { m(){ [] } }`,
				"no-array-constructor-jsdoc-class.js",
			),

			// ---- Dimension 4: parenthesized callee, multi-level ----
			// Upstream's own test only covers single-level `(Array)()`.
			directFixCase(`((Array))();`, `((Array))()`, `[];`),

			// ---- Dimension 2 / nesting boundary: only the inner, zero-
			// argument call is reported; the outer call has exactly one
			// non-spread argument (the inner CallExpression), so upstream's
			// own single-argument exception naturally excludes it — this
			// also proves the CallExpression listener doesn't misfire on
			// the outer node just because the inner one matched. ----
			directFixCase(`Array(Array());`, `Array()`, `Array([]);`),
			// Same boundary, NewExpression form on both sides — proves the
			// NewExpression listener is independent of the CallExpression
			// one and doesn't cross-report.
			directFixCase(`new Array(new Array());`, `new Array()`, `new Array([]);`),
			// A valid sparse array nested inside the argument list is not parser
			// recovery. Only omitted expressions directly in a malformed call's
			// argument list make that call unsafe to edit.
			directFixCase(`Array([,], 1);`, `Array([,], 1)`, `[[,], 1];`),

			// Locks in the `nonSpreadCount` reduce (not just a length check):
			// three arguments where two are non-spread is still safe to
			// autofix directly, matching upstream's `Array(5, 6, ...args)`
			// case but with the spread positioned first instead of last.
			directFixCase(`Array(1, ...a, 2, ...b);`, `Array(1, ...a, 2, ...b)`, `[1, ...a, 2, ...b];`),
			// Inverse: only one non-spread argument among three — stays
			// suggestion-only, matching upstream's `Array(5, ...args)` case
			// but with the non-spread argument last instead of first.
			suggestCase(`Array(...a, 1, ...b);`, `Array(...a, 1, ...b)`, "useLiteral", `[...a, 1, ...b];`),

			// ---- Contract: exact diagnostic message text ----
			// The rule only ever emits one top-level messageId
			// ("preferLiteral"); asserted with an exact string match here.
			{
				Code:   `new Array();`,
				Output: []string{`[];`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "preferLiteral",
					Message:   "The array literal notation [] is preferable.",
					Line:      1, Column: 1, EndLine: 1, EndColumn: 12,
				}},
			},

			// ---- Dimension 2: scoping — a `let` in a nested block stays in
			// that block's scope, so it never reaches the parameter initializer ----
			directFixCase(
				`function f(x = Array()) { { let Array; } }`,
				`Array()`,
				`function f(x = []) { { let Array; } }`,
			),
			// A body that declares nothing leaves the default value bound to
			// the global.
			directFixCase(
				`function f(x = Array()) { }`,
				`Array()`,
				`function f(x = []) { }`,
			),
			// ---- Dimension 2: scoping — scope-manager attaches a scope
			// created inside a parameter decorator to the enclosing class,
			// not to the decorated function, so the function's own body
			// bindings never reach the call ----
			directFixCase(
				"class C { m(@dec(() => Array()) x: number) { var Array; } }",
				`Array()`,
				"class C { m(@dec(() => []) x: number) { var Array; } }",
			),
			directFixCase(
				"class C { m(@dec(function () { return Array(); }) x: number) { var Array; } }",
				`Array()`,
				"class C { m(@dec(function () { return []; }) x: number) { var Array; } }",
			),
			directFixCase(
				"class C { m(@dec(class { p = Array(); }) x: number) { var Array; } }",
				`Array()`,
				"class C { m(@dec(class { p = []; }) x: number) { var Array; } }",
			),
			// The decorated function's parameters and type parameters are out
			// of the chain for the same reason.
			directFixCase(
				"class C { m(@dec(() => Array()) x: number, Array: any) { } }",
				`Array()`,
				"class C { m(@dec(() => []) x: number, Array: any) { } }",
			),
			directFixCase(
				"class C { m<Array>(@dec(() => Array()) x: number) { } }",
				`Array()`,
				"class C { m<Array>(@dec(() => []) x: number) { } }",
			),

			// ---- Dimension 2: scoping — the same holds for a class's own
			// decorator: a scope created inside one is attached to the scope
			// holding the class, so neither the class's type parameters nor a
			// class expression's own name reach the call ----
			directFixCase(
				`@dec(() => Array()) class C<Array> { }`,
				`Array()`,
				`@dec(() => []) class C<Array> { }`,
			),
			directFixCase(
				`@dec(function () { return Array(); }) class C<Array> { }`,
				`Array()`,
				`@dec(function () { return []; }) class C<Array> { }`,
			),
			directFixCase(
				`@dec(class { p = Array(); }) class C<Array> { }`,
				`Array()`,
				`@dec(class { p = []; }) class C<Array> { }`,
			),
			directFixCase(
				`const C = @dec(() => Array()) class Array { };`,
				`Array()`,
				`const C = @dec(() => []) class Array { };`,
			),
			directFixCase(
				`const C = @dec(class { p = Array(); }) class Array { };`,
				`Array()`,
				`const C = @dec(class { p = []; }) class Array { };`,
			),

			// ---- Dimension 2: scoping — only a namespace whose name is a
			// plain identifier declares a variable, so neither segment of a
			// dotted name shadows the call ----
			directFixCase(
				`namespace N.Array { Array(); }`,
				`Array()`,
				`namespace N.Array { []; }`,
			),
			directFixCase(
				`namespace Array.M { Array(); }`,
				`Array()`,
				`namespace Array.M { []; }`,
			),
			directFixCase(
				`namespace N { namespace M.Array { } Array(); }`,
				`Array()`,
				`namespace N { namespace M.Array { } []; }`,
			),

			// ---- Dimension 2: scoping — a `declare global` augmentation is a
			// scope of its own, in every declaration space, so what it adds to
			// the global scope never shadows the call in the module carrying
			// it ----
			directFixCase(
				`export {}; declare global { interface Array {} } Array();`,
				`Array()`,
				`export {}; declare global { interface Array {} } [];`,
			),
			directFixCase(
				`export {}; declare global { const Array: any; } Array();`,
				`Array()`,
				`export {}; declare global { const Array: any; } [];`,
			),
			directFixCase(
				`export {}; declare global { type Array = any; } Array();`,
				`Array()`,
				`export {}; declare global { type Array = any; } [];`,
			),
			directFixCase(
				`export {}; declare global { namespace Array {} } Array();`,
				`Array()`,
				`export {}; declare global { namespace Array {} } [];`,
			),

			// ---- Dimension 2: scoping — a decorator or computed name belongs
			// to the enclosing class or object literal, not to the member that
			// carries it, so the member's own type parameters, parameters, and
			// body bindings never reach the call ----
			directFixCase(
				`class C { @dec(Array()) m() { var Array; } }`,
				`Array()`,
				`class C { @dec([]) m() { var Array; } }`,
			),
			directFixCase(
				`class C { @dec(Array()) m(Array: any) { } }`,
				`Array()`,
				`class C { @dec([]) m(Array: any) { } }`,
			),
			directFixCase(
				`class C { @dec(Array()) m<Array>() { } }`,
				`Array()`,
				`class C { @dec([]) m<Array>() { } }`,
			),
			directFixCase(
				`class C { [Array()]() { var Array; } }`,
				`Array()`,
				`class C { [[]]() { var Array; } }`,
			),
			directFixCase(
				`class C { [Array()](Array: any) { } }`,
				`Array()`,
				`class C { [[]](Array: any) { } }`,
			),
			directFixCase(
				`class C { [Array()]<Array>() { } }`,
				`Array()`,
				`class C { [[]]<Array>() { } }`,
			),
			directFixCase(
				`const o = { [Array()]() { var Array; } };`,
				`Array()`,
				`const o = { [[]]() { var Array; } };`,
			),

			// ---- Dimension 2: scoping — a block or a `let`-scoped loop does
			// hold the function declaration, keeping it out of the function
			// scope the parameter initializer resolves against ----
			directFixCase(
				`function f(x = Array()) { { function Array() {} } }`,
				`Array()`,
				`function f(x = []) { { function Array() {} } }`,
			),
			directFixCase(
				`function f(x = Array()) { for (let i; ;) function Array() {} }`,
				`Array()`,
				`function f(x = []) { for (let i; ;) function Array() {} }`,
			),

			// A type parameter is only in scope inside its own declaration.
			directFixCase(
				`declare function f<Array>(): void; Array();`,
				`Array()`,
				`declare function f<Array>(): void; [];`,
			),

			// ---- Dimension 2: scoping — unshadowed reference reachable
			// through nested arrows still reports ----
			directFixCase(
				`function f() { return () => () => Array(); }`,
				`Array()`,
				`function f() { return () => () => []; }`,
			),
		},
	)
}

func TestNoArrayConstructorEmptyParserLibDivergence(t *testing.T) {
	program, sourceFile := createNoArrayConstructorProgram(t, "empty-parser-lib.ts", "Array();\n")
	root := fixtures.GetRootDir()
	config := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{Raw: map[string]any{
			"globals": map[string]any{"Array": "off"},
			"parserOptions": map[string]any{
				"lib": []any{},
			},
		}},
		Rules: rslintconfig.Rules{"no-array-constructor": "error"},
	}}
	configuredRules, merged := rslintconfig.ResolveEnabledRules(
		ruleruntime.NewCatalog(NoArrayConstructorRule),
		config,
		sourceFile.FileName().AsString(),
		root.Dir,
	)
	if merged == nil || len(configuredRules) != 1 {
		t.Fatalf("resolved rules = %d, merged config = %v; want one configured rule", len(configuredRules), merged != nil)
	}

	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:         lintprogram.NewFromCompiler(program),
		File:            sourceFile.FileName().AsString(),
		HasTypeInfo:     true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return configuredRules },
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
	}
	fixes := diagnostics[0].Fixes()
	if len(fixes) != 1 || fixes[0].Text != "[]" {
		t.Fatalf("fixes = %#v, want one [] replacement", fixes)
	}
}

// TestNoArrayConstructorEditDemand verifies that the fix/suggestion builders
// don't change what the rule reports: diagnostic count, message, and range
// stay identical across every edit demand, and fixes/suggestions are
// materialized only when requested — for both branches of the rule's
// fix-vs-suggestion split.
func TestNoArrayConstructorEditDemand(t *testing.T) {
	t.Parallel()

	t.Run("direct fix", func(t *testing.T) {
		t.Parallel()
		testNoArrayConstructorEditDemand(t, "() => Array();\n", false)
	})
	t.Run("suggestion only", func(t *testing.T) {
		t.Parallel()
		testNoArrayConstructorEditDemand(t, "() => Array?.();\n", true)
	})
}

func testNoArrayConstructorEditDemand(t *testing.T, source string, wantSuggestion bool) {
	t.Helper()

	program, sourceFile := createNoArrayConstructorProgram(t, "edit-demand.ts", source)
	options := rule_tester.ResolveTestCaseOptions(t, &NoArrayConstructorRule, nil)

	diagnostics := make(map[rule.EditDemand]rule.RuleDiagnostic, 4)
	for _, demand := range []rule.EditDemand{
		rule.EditDemandNone,
		rule.EditDemandAutofix,
		rule.EditDemandSuggestion,
		rule.EditDemandAll,
	} {
		got := lintNoArrayConstructorWithDemand(program, sourceFile, options, demand)
		if len(got) != 1 {
			t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(got))
		}
		if got[0].Message.Id != "preferLiteral" {
			t.Errorf("demand %d: unexpected message id %q", demand, got[0].Message.Id)
		}
		if got[0].Message.Description != "The array literal notation [] is preferable." {
			t.Errorf("demand %d: unexpected message %q", demand, got[0].Message.Description)
		}
		diagnostics[demand] = got[0]
	}

	diagnosticsOnly := diagnostics[rule.EditDemandNone]
	for demand, diagnostic := range diagnostics {
		want, got := diagnosticsOnly, diagnostic
		want.FixesPtr, want.Suggestions = nil, nil
		got.FixesPtr, got.Suggestions = nil, nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("demand %d changed diagnostic metadata:\ngot:  %#v\nwant: %#v", demand, got, want)
		}
	}

	// EditDemandNone never materializes fixes or suggestions regardless of
	// which branch the rule took.
	if d := diagnostics[rule.EditDemandNone]; d.FixesPtr != nil || d.Suggestions != nil {
		t.Errorf("EditDemandNone unexpectedly materialized edits: fixes=%#v suggestions=%#v", d.FixesPtr, d.Suggestions)
	}

	if wantSuggestion {
		for _, demand := range []rule.EditDemand{rule.EditDemandAutofix} {
			if d := diagnostics[demand]; d.FixesPtr != nil || d.Suggestions != nil {
				t.Errorf("demand %d unexpectedly materialized edits: fixes=%#v suggestions=%#v", demand, d.FixesPtr, d.Suggestions)
			}
		}
		for _, demand := range []rule.EditDemand{rule.EditDemandSuggestion, rule.EditDemandAll} {
			d := diagnostics[demand]
			if d.FixesPtr != nil {
				t.Errorf("demand %d unexpectedly materialized autofixes: %#v", demand, d.FixesPtr)
			}
			if d.Suggestions == nil || len(*d.Suggestions) != 1 {
				t.Fatalf("demand %d: suggestions = %#v, want exactly one", demand, d.Suggestions)
			}
			suggestion := (*d.Suggestions)[0]
			if suggestion.Message.Id != "useLiteral" {
				t.Errorf("demand %d: unexpected suggestion id %q", demand, suggestion.Message.Id)
			}
			fixes := suggestion.Fixes()
			if len(fixes) != 1 || fixes[0].Text != "[]" {
				t.Errorf("demand %d: unexpected suggestion fixes %#v", demand, fixes)
			}
		}
		return
	}

	for _, demand := range []rule.EditDemand{rule.EditDemandSuggestion} {
		if d := diagnostics[demand]; d.FixesPtr != nil || d.Suggestions != nil {
			t.Errorf("demand %d unexpectedly materialized edits: fixes=%#v suggestions=%#v", demand, d.FixesPtr, d.Suggestions)
		}
	}
	for _, demand := range []rule.EditDemand{rule.EditDemandAutofix, rule.EditDemandAll} {
		d := diagnostics[demand]
		if d.Suggestions != nil {
			t.Errorf("demand %d unexpectedly materialized suggestions: %#v", demand, d.Suggestions)
		}
		if d.FixesPtr == nil || len(*d.FixesPtr) != 1 || (*d.FixesPtr)[0].Text != "[]" {
			t.Errorf("demand %d: unexpected autofix %#v", demand, d.FixesPtr)
		}
	}
}

func TestNoArrayConstructorRecoveryAST(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source string
	}{
		{name: "empty call", source: "Array("},
		{name: "truncated arguments", source: "Array(a, b"},
		{name: "new expression", source: "new Array("},
		{name: "optional call", source: "Array?.("},
		{name: "parenthesized callee", source: "(Array)(a, b"},
		{name: "unclosed callee grouping", source: "new (Array"},
		{name: "missing argument separator", source: "Array(a b)"},
		{name: "omitted arguments", source: "Array(,,)"},
		{name: "interior omitted argument", source: "Array(a,,b)"},
		{name: "incomplete spread", source: "Array(...,)"},
		{name: "comment before incomplete call", source: "Array/*keep*/("},
		{name: "unterminated comment", source: "Array(/* keep"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sourceFile := parseNoArrayConstructorSource(test.source)
			if len(sourceFile.Diagnostics()) == 0 && len(sourceFile.JSDiagnostics()) == 0 {
				t.Fatal("recovery fixture has no parser diagnostic")
			}

			diagnostics := make(map[rule.EditDemand][]rule.RuleDiagnostic, 4)
			for _, demand := range []rule.EditDemand{
				rule.EditDemandNone,
				rule.EditDemandAutofix,
				rule.EditDemandSuggestion,
				rule.EditDemandAll,
			} {
				diagnostics[demand] = lintParsedNoArrayConstructor(sourceFile, demand)
			}

			want := diagnostics[rule.EditDemandNone]
			if len(want) != 1 {
				t.Fatalf("diagnostics-only count = %d, want 1", len(want))
			}
			if !reflect.DeepEqual(want[0].Message, preferLiteralMessage()) {
				t.Fatalf("diagnostic message = %#v, want %#v", want[0].Message, preferLiteralMessage())
			}
			if start, end := want[0].Range.Pos(), want[0].Range.End(); start < 0 || start > end || end > len(test.source) {
				t.Fatalf("diagnostic range = [%d,%d), source length = %d", start, end, len(test.source))
			}
			for demand, got := range diagnostics {
				if len(got) != len(want) {
					t.Fatalf("demand %d: diagnostics = %d, want %d", demand, len(got), len(want))
				}
				for index := range got {
					if got[index].FixesPtr != nil || got[index].Suggestions != nil {
						t.Errorf(
							"demand %d diagnostic %d unexpectedly has edits: fixes=%#v suggestions=%#v",
							demand,
							index,
							got[index].FixesPtr,
							got[index].Suggestions,
						)
					}
					gotIdentity, wantIdentity := got[index], want[index]
					gotIdentity.FixesPtr, gotIdentity.Suggestions = nil, nil
					wantIdentity.FixesPtr, wantIdentity.Suggestions = nil, nil
					if !reflect.DeepEqual(gotIdentity, wantIdentity) {
						t.Errorf(
							"demand %d changed diagnostic %d:\ngot:  %#v\nwant: %#v",
							demand,
							index,
							gotIdentity,
							wantIdentity,
						)
					}
				}
			}
		})
	}
}

func TestNoArrayConstructorRecoveryASTSuppressedDiagnostic(t *testing.T) {
	t.Parallel()

	sourceFile := parseNoArrayConstructorSource("/* eslint-disable no-array-constructor */ Array(")
	if diagnostics := lintParsedNoArrayConstructor(sourceFile, rule.EditDemandAll); len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %d, want 0", len(diagnostics))
	}
}

func TestNoArrayConstructorUnrelatedParserDiagnosticKeepsSafeEdit(t *testing.T) {
	t.Parallel()

	sourceFile := parseNoArrayConstructorSource("Array();\nconst = 1;")
	if len(sourceFile.Diagnostics()) == 0 {
		t.Fatal("fixture has no unrelated parser diagnostic")
	}
	diagnostics := lintParsedNoArrayConstructor(sourceFile, rule.EditDemandAutofix)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
	}
	fixes := diagnostics[0].Fixes()
	if len(fixes) != 1 || fixes[0].Text != "[]" || fixes[0].Range != diagnostics[0].Range {
		t.Fatalf("fixes = %#v, want one [] replacement", fixes)
	}
}

func TestNoArrayConstructorJavaScriptSyntaxDiagnosticPreventsEdit(t *testing.T) {
	t.Parallel()

	source := "Array(a as number, b);"
	sourceFile := parseNoArrayConstructorSourceWithKind("recovered.js", source, core.ScriptKindJS)
	if len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDiagnostics()) == 0 {
		t.Fatalf(
			"parser diagnostics = %d, JavaScript syntax diagnostics = %d; want only JavaScript syntax diagnostics",
			len(sourceFile.Diagnostics()),
			len(sourceFile.JSDiagnostics()),
		)
	}
	diagnostics := lintParsedNoArrayConstructor(sourceFile, rule.EditDemandAll)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
	}
	if diagnostics[0].FixesPtr != nil || diagnostics[0].Suggestions != nil {
		t.Fatalf(
			"recovered JavaScript call unexpectedly has edits: fixes=%#v suggestions=%#v",
			diagnostics[0].FixesPtr,
			diagnostics[0].Suggestions,
		)
	}
}

func TestNoArrayConstructorJSDocDiagnosticKeepsPreservingEdit(t *testing.T) {
	t.Parallel()

	source := "Array(/** @param { */ function () {}, b);"
	sourceFile := parseNoArrayConstructorSourceWithKind("malformed-jsdoc.js", source, core.ScriptKindJS)
	if len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDiagnostics()) != 0 {
		t.Fatalf(
			"parser diagnostics = %d, JavaScript syntax diagnostics = %d; want neither",
			len(sourceFile.Diagnostics()),
			len(sourceFile.JSDiagnostics()),
		)
	}
	jsdocDiagnostics := sourceFile.JSDocDiagnostics()
	callRange := core.NewTextRange(0, len(source)-1)
	if len(jsdocDiagnostics) == 0 || !diagnosticTouchesRange(jsdocDiagnostics, callRange) {
		t.Fatalf("JSDoc diagnostics = %#v, want one touching the call", jsdocDiagnostics)
	}

	diagnostics := lintParsedNoArrayConstructor(sourceFile, rule.EditDemandAutofix)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
	}
	fixes := diagnostics[0].Fixes()
	if len(fixes) != 1 || fixes[0].Text != "[/** @param { */ function () {}, b]" || fixes[0].Range != diagnostics[0].Range {
		t.Fatalf("fixes = %#v, want one source-preserving array-literal replacement", fixes)
	}
}

func parseNoArrayConstructorSource(source string) *ast.SourceFile {
	return parseNoArrayConstructorSourceWithKind("recovery.ts", source, core.ScriptKindTS)
}

func parseNoArrayConstructorSourceWithKind(fileName string, source string, scriptKind core.ScriptKind) *ast.SourceFile {
	path := "/no-array-constructor-" + fileName
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath(path),
		PathKey:  tspath.PathKey(path),
	}, source, scriptKind)
}

func lintParsedNoArrayConstructor(sourceFile *ast.SourceFile, demand rule.EditDemand) []rule.RuleDiagnostic {
	comments := ruleruntime.NewCommentStore(sourceFile)
	var diagnostics []rule.RuleDiagnostic
	ctx := rule.RuleContext{
		SourceFile:     sourceFile,
		Comments:       comments,
		DisableManager: ruleruntime.NewDisableManager(sourceFile, comments),
	}.WithDiagnosticConsumer(NoArrayConstructorRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
		Demand: demand,
		Report: func(diagnostic rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, diagnostic)
		},
	})
	listeners := NoArrayConstructorRule.Run(ctx, nil)
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if listener := listeners[node.Kind]; listener != nil {
			listener(node)
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	return diagnostics
}

func lintNoArrayConstructorWithDemand(
	program *compiler.Program,
	sourceFile *ast.SourceFile,
	options []any,
	demand rule.EditDemand,
) []rule.RuleDiagnostic {
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:         lintprogram.NewFromCompiler(program),
		File:            sourceFile.FileName().AsString(),
		HasTypeInfo:     true,
		GetRulesForFile: noArrayConstructorConfiguredRules(options),
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	return diagnostics
}

func noArrayConstructorConfiguredRules(options []any) func(*ast.SourceFile) []rule.ConfiguredRule {
	return func(*ast.SourceFile) []rule.ConfiguredRule {
		return []rule.ConfiguredRule{{
			Name:     NoArrayConstructorRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return NoArrayConstructorRule.Run(ctx, options)
			},
		}}
	}
}

func createNoArrayConstructorProgram(t testing.TB, fileName string, code string) (*compiler.Program, *ast.SourceFile) {
	t.Helper()

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("failed to create program: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatalf("source file %q not found", fileName)
	}
	return program, sourceFile
}

// BenchmarkNoArrayConstructorRepeatedCalls protects the scope-scan hot path
// called out in PR #1753. Program construction is excluded so the result
// measures repeated rule checks in one unshadowed function scope.
func BenchmarkNoArrayConstructorRepeatedCalls(b *testing.B) {
	for _, count := range []int{1_000, 2_000, 4_000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("function f() {")
			for range count {
				source.WriteString("void Array(1, 2);")
			}
			source.WriteByte('}')

			program, sourceFile := createNoArrayConstructorProgram(b, "repeated-calls.ts", source.String())
			var options []any
			b.ResetTimer()
			for range b.N {
				diagnostics := lintNoArrayConstructorWithDemand(program, sourceFile, options, rule.EditDemandNone)
				if len(diagnostics) != count {
					b.Fatalf("diagnostics = %d, want %d", len(diagnostics), count)
				}
			}
		})
	}
}

// BenchmarkNoArrayConstructorRepeatedCallsWithParameters protects parameter
// lookup from becoming O(parameters * calls) in an ordinary function body.
func BenchmarkNoArrayConstructorRepeatedCallsWithParameters(b *testing.B) {
	for _, count := range []int{500, 1_000, 2_000, 4_000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("function f(")
			for i := range count {
				if i > 0 {
					source.WriteByte(',')
				}
				source.WriteString("p")
				source.WriteString(strconv.Itoa(i))
			}
			source.WriteString(") {")
			for range count {
				source.WriteString("void Array(1, 2);")
			}
			source.WriteByte('}')

			program, sourceFile := createNoArrayConstructorProgram(b, "repeated-calls-with-parameters.ts", source.String())
			var options []any
			b.ResetTimer()
			for range b.N {
				diagnostics := lintNoArrayConstructorWithDemand(program, sourceFile, options, rule.EditDemandNone)
				if len(diagnostics) != count {
					b.Fatalf("diagnostics = %d, want %d", len(diagnostics), count)
				}
			}
		})
	}
}

func BenchmarkNoArrayConstructorRepeatedCallsWithTypeParameters(b *testing.B) {
	for _, count := range []int{500, 1_000, 2_000, 4_000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("function f<")
			for i := range count {
				if i > 0 {
					source.WriteByte(',')
				}
				source.WriteString("T")
				source.WriteString(strconv.Itoa(i))
			}
			source.WriteString(">() {")
			for range count {
				source.WriteString("void Array(1, 2);")
			}
			source.WriteByte('}')

			program, sourceFile := createNoArrayConstructorProgram(b, "repeated-calls-with-type-parameters.ts", source.String())
			var options []any
			b.ResetTimer()
			for range b.N {
				diagnostics := lintNoArrayConstructorWithDemand(program, sourceFile, options, rule.EditDemandNone)
				if len(diagnostics) != count {
					b.Fatalf("diagnostics = %d, want %d", len(diagnostics), count)
				}
			}
		})
	}
}

func BenchmarkNoArrayConstructorRepeatedCallsInParameterDecorator(b *testing.B) {
	for _, count := range []int{500, 1_000, 2_000, 4_000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("class C { m(@dec([")
			for i := range count {
				if i > 0 {
					source.WriteByte(',')
				}
				source.WriteString("Array(1, 2)")
			}
			source.WriteString("]) x: number")
			for i := range count {
				source.WriteString(", p")
				source.WriteString(strconv.Itoa(i))
				source.WriteString(": number")
			}
			source.WriteString(") {} }")

			program, sourceFile := createNoArrayConstructorProgram(b, "repeated-calls-in-parameter-decorator.ts", source.String())
			var options []any
			b.ResetTimer()
			for range b.N {
				diagnostics := lintNoArrayConstructorWithDemand(program, sourceFile, options, rule.EditDemandNone)
				if len(diagnostics) != count {
					b.Fatalf("diagnostics = %d, want %d", len(diagnostics), count)
				}
			}
		})
	}
}

func BenchmarkNoArrayConstructorRepeatedCallsInParameterInitializer(b *testing.B) {
	for _, count := range []int{500, 1_000, 2_000, 4_000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("function f(x = [")
			for i := range count {
				if i > 0 {
					source.WriteByte(',')
				}
				source.WriteString("Array(1, 2)")
			}
			source.WriteString("]) {")
			for i := range count {
				source.WriteString("let p")
				source.WriteString(strconv.Itoa(i))
				source.WriteByte(';')
			}
			source.WriteByte('}')

			program, sourceFile := createNoArrayConstructorProgram(b, "repeated-calls-in-parameter-initializer.ts", source.String())
			var options []any
			b.ResetTimer()
			for range b.N {
				diagnostics := lintNoArrayConstructorWithDemand(program, sourceFile, options, rule.EditDemandNone)
				if len(diagnostics) != count {
					b.Fatalf("diagnostics = %d, want %d", len(diagnostics), count)
				}
			}
		})
	}
}
