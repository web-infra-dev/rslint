package prefer_map_from_entries_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_map_from_entries"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferMapFromEntriesExtras(t *testing.T) {
	r := prefer_map_from_entries.PreferMapFromEntriesRule

	valid := []rule_tester.ValidTestCase{
		// Resource management declarations are not plain const bindings
		{Code: `using object = Object.fromEntries([["foo", 1]]); object.foo;`, FileName: "file.ts"},
		{Code: `async function f() { await using object = Object.fromEntries([["foo", 1]]); object.foo; }`, FileName: "file.ts"},
		// JSX member expressions parse as PropertyAccessExpression in tsgo
		{Code: `const object = Object.fromEntries([["Foo", Comp]]); <object.Foo />;`, FileName: "file.tsx"},
		// Type queries and exports must prevent conversion
		{Code: `const object = Object.fromEntries(Object.entries(source)); type T = typeof object; object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export type {object}; object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export {type object as Foo}; object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export default object; object.foo;`, FileName: "file.js"},
		// Self-shadowing global names and inner-scope Object shadowing
		{Code: `const Object = Object.fromEntries([["foo", 1]]); Object.foo;`, FileName: "file.js"},
		{Code: `const Map = Object.fromEntries([["foo", 1]]); Map.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); function f(Object) { return Object.keys(object); }`, FileName: "file.js"},
		// Computed key side effects: object spread and String.raw tagged template
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[({...items}, "foo")];`, FileName: "file.js"},
		{Code: "const object = Object.fromEntries([[\"foo\", 1]]); object[(String.raw`x`, \"foo\")];", FileName: "file.js"},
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
		// Direct eval in switch discriminant cannot access const bindings inside case clauses
		{
			Code:     `switch (eval("x")) { case 1: const object = Object.fromEntries([["foo", 1]]); object.foo; }`,
			FileName: "file.js",
			Output:   []string{`switch (eval("x")) { case 1: const object = new Map([["foo", 1]]); object.get('foo'); }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 45, 1, 77)},
		},
		// Global script binding whose name collides with a DOM lib global
		{
			Code:     `const status = Object.fromEntries([["foo", 1]]); status.foo;`,
			FileName: "file.js",
			Output:   []string{`const status = new Map([["foo", 1]]); status.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 48)},
		},
		// Non-canonical numeric strings and negative numbers are valid map keys
		{
			Code:     `const object = Object.fromEntries([["01", 1], ["-0", 2]]); object["01"]; object[-1];`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["01", 1], ["-0", 2]]); object.get('01'); object.get('-1');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		// String escaping in keys
		{
			Code:     "const object = Object.fromEntries([[\"a'b\\\\c\\nd\", 1]]); object[\"a'b\\\\c\\nd\"];",
			FileName: "file.js",
			Output:   []string{"const object = new Map([[\"a'b\\\\c\\nd\", 1]]); object.get('a\\'b\\\\c\\nd');"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 54)},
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
		// Keyword adjacency when Object.hasOwn callee was parenthesized
		{
			Code:     `function f() { const object = Object.fromEntries(Object.entries(source)); return(Object.hasOwn)(object, "foo"); }`,
			FileName: "file.js",
			Output:   []string{`function f() { const object = new Map(Object.entries(source)); return object.has('foo'); }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 31, 1, 73)},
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
			name:          "typescript-suggestion",
			fileName:      "edit-demand.ts",
			code:          `const object = Object.fromEntries([["foo", 1]]); object.foo;`,
			expectSuggest: true,
		},
		{
			name:     "comment-suppressed",
			fileName: "edit-demand-comment.js",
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
