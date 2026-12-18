package prefer_map_from_entries_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_map_from_entries"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferMapFromEntriesExtras(t *testing.T) {
	r := prefer_map_from_entries.PreferMapFromEntriesRule

	valid := []rule_tester.ValidTestCase{
		// Resource management declarations and var are not plain const bindings
		{Code: `using object = Object.fromEntries([["foo", 1]]); object.foo;`, FileName: "file.ts"},
		{Code: `async function f() { await using object = Object.fromEntries([["foo", 1]]); object.foo; }`, FileName: "file.ts"},
		{Code: `var object = Object.fromEntries([["foo", 1]]); object.foo;`, FileName: "file.js"},
		// Unused binding or merged interface declaration
		{Code: `const object = Object.fromEntries(Object.entries(source));`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); interface object {} object.foo;`, FileName: "file.ts"},
		// JSX member expressions parse as PropertyAccessExpression in tsgo
		{Code: `const object = Object.fromEntries([["Foo", Comp]]); <object.Foo />;`, FileName: "file.tsx"},
		// Type queries and exports must prevent conversion
		{Code: `const object = Object.fromEntries(Object.entries(source)); type T = typeof object; object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export type {object}; object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export {type object as Foo}; object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export default object; object.foo;`, FileName: "file.js"},
		// Self-shadowing global names, runtime namespace shadowing, and inner-scope Object shadowing
		{Code: `const Object = Object.fromEntries([["foo", 1]]); Object.foo;`, FileName: "file.js"},
		{Code: `const Map = Object.fromEntries([["foo", 1]]); Map.foo;`, FileName: "file.js"},
		{Code: `namespace Map { export const x = 1; } const object = Object.fromEntries([["foo", 1]]); object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); function f(Object) { return Object.keys(object); }`, FileName: "file.js"},
		// with statements can intercept Object, Map, or the binding itself
		{Code: `with (env) { const object = Object.fromEntries([["foo", 1]]); object.foo; }`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); with (env) { object.foo; }`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); with (env) { Object.keys(object); }`, FileName: "file.js"},
		// Computed key side effects: getters, object spread, String.raw, JSX, class extends / static blocks
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[({...items}, "foo")];`, FileName: "file.js"},
		{Code: "const object = Object.fromEntries([[\"foo\", 1]]); object[(String.raw`x`, \"foo\")];", FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[(obj.getter, "foo")];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[({ get a() { sideEffect(); } }.a, "foo")];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[(<Comp />, "foo")];`, FileName: "file.tsx"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[(class { static { throw 1; } }, "foo")];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[(class extends Base {}, "foo")];`, FileName: "file.js"},
		// new callees containing tagged templates cannot contain CallExpression
		{Code: "const object = Object.fromEntries(Object.entries(source)); new object.foo.bar`tag`;", FileName: "file.js"},
		{Code: "const object = Object.fromEntries(Object.entries(source)); new object.foo.bar`tag`();", FileName: "file.js"},
		{Code: "const object = Object.fromEntries(Object.entries(source)); new object.foo.bar`tag`.baz();", FileName: "file.js"},
		// Unparenthesized chained decorators cannot contain CallExpression before further access/call
		{Code: `const object = Object.fromEntries(Object.entries(source)); @object.dec.sub class C {}`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); @object.dec.sub() class C {}`, FileName: "file.ts"},
		// Explicit TS type arguments on Object.values / Object.entries must not be dropped
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.values<number>(object);`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.entries<number>(object);`, FileName: "file.ts"},
		// Object.entries and Object.hasOwn invalid shapes
		{Code: `const object = Object.fromEntries(Object.entries(...source)); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries()); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source, extra)); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries?.(source)); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object?.entries(source)); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, "foo", extra);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, "f" + "oo");`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, 1);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn?.(object, "foo");`, FileName: "file.js"},
		// Optional chaining inside key or enclosing chain expression
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[null?.foo];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); a?.b(object.foo);`, FileName: "file.js"},
		// Destructuring defaults and computed keys inside binding patterns
		{Code: `const object = Object.fromEntries([["foo", 1]]); const {a = object.foo} = source;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); function f([a = object.foo]) {}`, FileName: "file.js"},
		// TypeScript instantiation expression and angle-bracket assertion
		{Code: `const object = Object.fromEntries(Object.entries(source)); const fn = object.foo<string>;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); (<string>object.foo);`, FileName: "file.ts"},
		// Update, for-of, non-standalone assignment, and overlapping operations
		{Code: `const object = Object.fromEntries(Object.entries(source)); ++object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); for (object.foo of source) {}`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); const x = (object.foo = 1);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo = Object.keys(object);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[(object.bar, "foo")];`, FileName: "file.js"},
		// Direct eval in another case of the same switch CaseBlock
		{Code: `switch (x) { case 1: const object = Object.fromEntries([["a", 1]]); object.a; break; case 2: eval("object.a"); }`, FileName: "file.js"},
		// Empty or incomplete entry arrays and array-index keys
		{Code: `const object = Object.fromEntries([]); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo"]]); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["0", 1]]); object["0"];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([[...pair]]); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1], ...rest]); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object[0x1];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object[1n];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object[-0];`, FileName: "file.js"},
		// Exported const inside a TypeScript namespace
		{Code: `namespace N { export const object = Object.fromEntries(Object.entries(source)); object.foo; }`, FileName: "file.ts"},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Type-only declarations, imports, and namespaces do not shadow global Map
		{
			Code:     `type Map = string; const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 35, 1, 67, expectedSuggestion(`type Map = string; const object = new Map([["foo", 1]]); object.get('foo');`)),
			},
		},
		{
			Code:     `import type {Map} from "./types"; const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 50, 1, 82, expectedSuggestion(`import type {Map} from "./types"; const object = new Map([["foo", 1]]); object.get('foo');`)),
			},
		},
		{
			Code:     `namespace Map { export type Entry = [string, number]; } const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 72, 1, 104, expectedSuggestion(`namespace Map { export type Entry = [string, number]; } const object = new Map([["foo", 1]]); object.get('foo');`)),
			},
		},
		// Re-export from another module does not export the local binding
		{
			Code:     `export type {object} from "./other"; const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 53, 1, 85, expectedSuggestion(`export type {object} from "./other"; const object = new Map([["foo", 1]]); object.get('foo');`)),
			},
		},
		// Direct eval in switch discriminant cannot access const bindings inside case clauses
		{
			Code:     `switch (eval("x")) { case 1: const object = Object.fromEntries([["foo", 1]]); object.foo; }`,
			FileName: "file.js",
			Output:   []string{`switch (eval("x")) { case 1: const object = new Map([["foo", 1]]); object.get('foo'); }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 45, 1, 77)},
		},
		// try/catch/finally isolate direct eval across sibling blocks, and class static blocks work
		{
			Code:     `try { const object = Object.fromEntries([["foo", 1]]); object.foo; } catch { eval("x"); } finally { eval("y"); }`,
			FileName: "file.js",
			Output:   []string{`try { const object = new Map([["foo", 1]]); object.get('foo'); } catch { eval("x"); } finally { eval("y"); }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 22, 1, 54)},
		},
		{
			Code:     `class C { static { const object = Object.fromEntries([["foo", 1]]); object.foo; } }`,
			FileName: "file.js",
			Output:   []string{`class C { static { const object = new Map([["foo", 1]]); object.get('foo'); } }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 35, 1, 67)},
		},
		// Direct decorator, parenthesized chained decorator, and decorator call argument remain valid
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); @object.dec @(object.dec.sub) @make(object.arg) class C {}`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 16, 1, 58, expectedSuggestion(`const object = new Map(Object.entries(source)); @object.get('dec') @(object.get('dec').sub) @make(object.get('arg')) class C {}`)),
			},
		},
		// with statement expression itself (outside with body) is unaffected
		{
			Code:     `const object = Object.fromEntries([["foo", 1]]); with (object.foo) {}`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["foo", 1]]); with (object.get('foo')) {}`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 48)},
		},
		// Global script binding whose name collides with a DOM lib global
		{
			Code:     `const status = Object.fromEntries([["foo", 1]]); status.foo;`,
			FileName: "file.js",
			Output:   []string{`const status = new Map([["foo", 1]]); status.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 48)},
		},
		// Non-canonical numeric strings, template literal entry keys, empty string key, and negative numbers
		{
			Code:     "const object = Object.fromEntries([[`01`, 1], [\"-0\", 2], [\"\", 3]]); object[\"01\"]; object[-1]; object[\"\"];",
			FileName: "file.js",
			Output:   []string{"const object = new Map([[`01`, 1], [\"-0\", 2], [\"\", 3]]); object.get('01'); object.get('-1'); object.get('');"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 67)},
		},
		// String escaping and Unicode escape in fromEntries identifier
		{
			Code:     "const object = Object.\\u0066romEntries([[\"a'b\\\\c\\nd\\u2028\", 1]]); object[\"a'b\\\\c\\nd\\u2028\"];",
			FileName: "file.js",
			Output:   []string{"const object = new Map([[\"a'b\\\\c\\nd\\u2028\", 1]]); object.get('a\\'b\\\\c\\nd\\u{2028}');"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 65)},
		},
		// Object.hasOwn with prototype/index string keys and parenthesized Object.keys receiver
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, "toString"); Object.hasOwn(object, "0"); Object.keys((object));`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.has('toString'); object.has('0'); [...(object).keys()];`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		// JSX expression container (not a JSX tag name)
		{
			Code:     `const object = Object.fromEntries([["foo", "bar"]]); <div title={object.foo} />;`,
			FileName: "file.jsx",
			Output:   []string{`const object = new Map([["foo", "bar"]]); <div title={object.get('foo')} />;`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 52)},
		},
		// Class extends expression (not a TS instantiation expression)
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); class Sub extends object.Base {}`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 16, 1, 58, expectedSuggestion(`const object = new Map(Object.entries(source)); class Sub extends object.get('Base') {}`)),
			},
		},
		// Side-effect-free comma in computed key and call outside terminated optional chain
		{
			Code:     `const object = Object.fromEntries([["foo", 1]]); (a?.b).c(object[(1, "foo")]);`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["foo", 1]]); (a?.b).c(object.get('foo'));`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 48)},
		},
		// Indirect eval does not suppress conversion
		{
			Code:     `const object = Object.fromEntries([["foo", 1]]); (0, eval)("1"); eval?.("1"); object.foo;`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["foo", 1]]); (0, eval)("1"); eval?.("1"); object.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 48)},
		},
		// const in for-statement header
		{
			Code:     `for (const object = Object.fromEntries([["foo", 1]]); object.foo; ) {}`,
			FileName: "file.js",
			Output:   []string{`for (const object = new Map([["foo", 1]]); object.get('foo'); ) {}`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 21, 1, 53)},
		},
		// Embedded statements do not receive a leading semicolon
		{
			Code:     "const object = Object.fromEntries(Object.entries(source));\nif (cond) Object.keys(object);\nif (cond) delete(object).foo;",
			FileName: "file.js",
			Output:   []string{"const object = new Map(Object.entries(source));\nif (cond) [...object.keys()];\nif (cond) (object).delete('foo');"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		// Keyword adjacency when Object.hasOwn callee or assignment LHS was parenthesized
		{
			Code:     `function f() { const object = Object.fromEntries(Object.entries(source)); if (cond) {} else(object.foo) = 1; do(object.bar) = 2; while (false); return(Object.hasOwn)(object, "foo"); }`,
			FileName: "file.js",
			Output:   []string{`function f() { const object = new Map(Object.entries(source)); if (cond) {} else object.set('foo', 1); do object.set('bar', 2); while (false); return object.has('foo'); }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 31, 1, 73)},
		},
		// Multiple declarations in one file (reusing per-file state; interleaved spans fix across two passes)
		{
			Code:     "const a = Object.fromEntries([[\"x\", 1]]);\nconst b = Object.fromEntries(Object.entries(src));\na.x;\nb.y;",
			FileName: "file.js",
			Output: []string{
				"const a = new Map([[\"x\", 1]]);\nconst b = Object.fromEntries(Object.entries(src));\na.get('x');\nb.y;",
				"const a = new Map([[\"x\", 1]]);\nconst b = new Map(Object.entries(src));\na.get('x');\nb.get('y');",
			},
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 11, 1, 41),
				expectedError(2, 11, 2, 50),
			},
		},
		// Ordinary block comment containing @type does not trigger JS type review, while /** @returns */ and /* @TS-CHECK */ do
		{
			Code:     "/* @type {number} */\nconst object = Object.fromEntries([[\"foo\", 1]]);\nobject.foo;",
			FileName: "file.js",
			Output:   []string{"/* @type {number} */\nconst object = new Map([[\"foo\", 1]]);\nobject.get('foo');"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 16, 2, 48)},
		},
		{
			Code:     "/** @returns {number} */\nfunction f() { const object = Object.fromEntries([[\"foo\", 1]]); return object.foo; }",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(2, 31, 2, 63, expectedSuggestion("/** @returns {number} */\nfunction f() { const object = new Map([[\"foo\", 1]]); return object.get('foo'); }")),
			},
		},
		{
			Code:     "/* @TS-CHECK */\nconst object = Object.fromEntries([[\"foo\", 1]]);\nobject.foo;",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(2, 16, 2, 48, expectedSuggestion("/* @TS-CHECK */\nconst object = new Map([[\"foo\", 1]]);\nobject.get('foo');")),
			},
		},
		// Redundant parens dropped on assignment value, sequence stays parenthesized
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object.foo = (value); object.bar = ((a, b));`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.set('foo', value); object.set('bar', (a, b));`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r, valid, invalid)
}

func TestPreferMapFromEntriesMalformedSyntax(t *testing.T) {
	r := prefer_map_from_entries.PreferMapFromEntriesRule
	cases := []struct {
		name string
		code string
	}{
		{name: "incomplete-property-read", code: `const object = Object.fromEntries([["foo", 1]]); object.;`},
		{name: "incomplete-property-delete", code: `const object = Object.fromEntries([["foo", 1]]); delete object.;`},
		{name: "incomplete-property-assign", code: `const object = Object.fromEntries([["foo", 1]]); object. = 1;`},
		{name: "incomplete-assign-rhs", code: `const object = Object.fromEntries([["foo", 1]]); object.foo = ;`},
		{name: "incomplete-assign-empty-parens", code: `const object = Object.fromEntries([["foo", 1]]); object.foo = ();`},
		{name: "missing-binding-name", code: `const = Object.fromEntries([["foo", 1]]); Object.hasOwn(, "foo");`},
	}

	tmpDir := t.TempDir()
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filePath := tspath.NormalizePath(filepath.Join(tmpDir, tc.name+".js"))
			if err := os.WriteFile(filePath, []byte(tc.code), 0o644); err != nil {
				t.Fatal(err)
			}
			host := hostfs.CreateCompilerHost(tmpDir, fs)
			compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
				AllowJs: core.TSTrue,
				NoEmit:  core.TSTrue,
				NoLib:   core.TSTrue,
			}, []string{filePath}, host)
			if err != nil {
				t.Fatal(err)
			}
			var diagnostics []rule.RuleDiagnostic
			linter.LintSingleFile(linter.LintSingleFileOptions{
				Program: lintprogram.NewFromCompiler(compilerProgram),
				File:    filePath,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     r.Name,
						Severity: rule.SeverityError,
						Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
				},
			})
			if len(diagnostics) != 0 {
				t.Fatalf("expected 0 diagnostics for malformed input %q, got %+v", tc.code, diagnostics)
			}
		})
	}
}

func TestPreferMapFromEntriesEditDemand(t *testing.T) {
	r := prefer_map_from_entries.PreferMapFromEntriesRule
	cases := []struct {
		name          string
		fileName      string
		code          string
		expectAutofix bool
		expectSuggest bool
	}{
		{
			name:          "plain-js-autofix",
			fileName:      "edit-demand.js",
			code:          `const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			expectAutofix: true,
		},
		{
			name:          "jsdoc-js-suggestion",
			fileName:      "edit-demand-jsdoc.js",
			code:          "/** @type {number} */\nconst object = Object.fromEntries([[\"foo\", 1]]); object.foo;",
			expectSuggest: true,
		},
		{
			name:          "typescript-suggestion",
			fileName:      "edit-demand.ts",
			code:          `const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			expectSuggest: true,
		},
		{
			name:     "comment-suppressed-js",
			fileName: "edit-demand-comment.js",
			code:     `const object = Object.fromEntries([["foo", 1]]); object /* keep */ .foo;`,
		},
		{
			name:     "comment-suppressed-ts",
			fileName: "edit-demand-comment.ts",
			code:     `const object = Object.fromEntries([["foo", 1]]); object /* keep */ .foo;`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(tc.code, tc.fileName, "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var diagnostics []rule.RuleDiagnostic
				linter.LintSingleFile(linter.LintSingleFileOptions{
					Program: lintprogram.NewFromCompiler(program),
					File:    file.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:     r.Name,
							Severity: rule.SeverityError,
							Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
						}}
					},
					Consumer: rule.DiagnosticConsumer{
						Demand: demand,
						Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
					},
				})
				if len(diagnostics) != 1 {
					t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(diagnostics))
				}
				wantFix := tc.expectAutofix && (demand&rule.EditDemandAutofix != 0)
				wantSuggest := tc.expectSuggest && (demand&rule.EditDemandSuggestion != 0)
				hasFix := len(diagnostics[0].Fixes()) > 0
				hasSuggest := diagnostics[0].Suggestions != nil && len(*diagnostics[0].Suggestions) > 0
				if hasFix != wantFix || hasSuggest != wantSuggest {
					t.Errorf("demand %d: hasFix=%v (want %v), hasSuggest=%v (want %v)", demand, hasFix, wantFix, hasSuggest, wantSuggest)
				}
			}
		})
	}
}
