// Additional AST and scope regressions verified against Unicorn v75.0.0.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v75.0.0/test/no-unnecessary-slice-end.js
package no_unnecessary_slice_end_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_unnecessary_slice_end"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnnecessarySliceEndExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &no_unnecessary_slice_end.NoUnnecessarySliceEndRule, []rule_tester.ValidTestCase{
		{Code: "const x = (a?.slice)(1, a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a?.slice?.(1, a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a[\"slice\"](1, a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a.slice(1, a[\"length\"]);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = getArray().slice(1, getArray().length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a.slice(...start, Infinity);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a.slice(1, ...end);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a.slice(1, +Infinity);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a.slice(1, Number[\"POSITIVE_INFINITY\"]);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "const x = a.slice(1, Number?.POSITIVE_INFINITY);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "class C { #slice(start, end) {} f() { this.#slice(1, Infinity); } }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "function f(Infinity) { return a.slice(1, Infinity); }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "function f(Number) { return a.slice(1, Number.POSITIVE_INFINITY); }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		{Code: "a.slice(1, Infinity);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly", "Infinity": "off"}},
		{Code: "function f(a: Set<number>) { return a.slice(1, Infinity); }", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}},
		// Non-candidate 2nd arguments return before type-checker queries.
		{Code: "function f(a: number[], end: number) { return a.slice(0, end); }", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "function f(s: string) { return s.slice(0, 5); }", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
	}, []rule_tester.InvalidTestCase{
		// Escaped `slice` identifier must not be bypassed by file gate.
		{Code: `const x = a.\u0073lice(1, Infinity);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{`const x = a.\u0073lice(1);`}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `Infinity` as the `end` argument is unnecessary.", Line: 1, Column: 27, EndLine: 1, EndColumn: 35, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = a.slice(1, (a.length));", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = a.slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 23, EndLine: 1, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = a.slice((1 /* keep */), /* remove */ ((a.length)), /* keep */);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = a.slice((1 /* keep */), /* keep */);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 50, EndLine: 1, EndColumn: 58, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = a.slice(1 /* keep */, a.length /* keep */);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = a.slice(1 /* keep */ /* keep */);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 33, EndLine: 1, EndColumn: 41, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = (a.slice)(1, a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = (a.slice)(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 24, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = a.slice(1, a?.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = a.slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a?.length` as the `end` argument is unnecessary.", Line: 1, Column: 22, EndLine: 1, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = obj.a.slice(1, obj.a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = obj.a.slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `….length` as the `end` argument is unnecessary.", Line: 1, Column: 26, EndLine: 1, EndColumn: 38, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = obj[\"a\"].slice(1, obj.a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = obj[\"a\"].slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `….length` as the `end` argument is unnecessary.", Line: 1, Column: 29, EndLine: 1, EndColumn: 41, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "\"😀\"; a.slice(1, Infinity);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"\"😀\"; a.slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `Infinity` as the `end` argument is unnecessary.", Line: 1, Column: 18, EndLine: 1, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const x = /** @type {Array<number>} */ (a).slice(1, a.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"const x = /** @type {Array<number>} */ (a).slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 53, EndLine: 1, EndColumn: 61, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "function f(a: readonly number[]) { return a.slice(1, a.length); }", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"function f(a: readonly number[]) { return a.slice(1); }"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 54, EndLine: 1, EndColumn: 62, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "function f(a: string) { return a.slice(1, a.length); }", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"function f(a: string) { return a.slice(1); }"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `a.length` as the `end` argument is unnecessary.", Line: 1, Column: 43, EndLine: 1, EndColumn: 51, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "(a satisfies number[]).slice(1, (a satisfies number[]).length);", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"(a satisfies number[]).slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `….length` as the `end` argument is unnecessary.", Line: 1, Column: 33, EndLine: 1, EndColumn: 62, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "a!.slice(1, a!.length);", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Globals: map[string]any{"window": "readonly", "global": "readonly", "self": "readonly"}, Output: []string{"a!.slice(1);"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "no-unnecessary-slice-end", Message: "Passing `….length` as the `end` argument is unnecessary.", Line: 1, Column: 13, EndLine: 1, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
	})
}

func TestNoUnnecessarySliceEndArtifactsFollowDemand(t *testing.T) {
	for _, testCase := range []struct{ source, output string }{{source: "foo.slice(1, foo.length)", output: "foo.slice(1)"},
		{source: "// ❌\nconst foo = string.slice(1, Number.POSITIVE_INFINITY);\n\n", output: "// ❌\nconst foo = string.slice(1);\n\n"}} {
		t.Run(testCase.source, func(t *testing.T) {
			program, sourceFile, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(testCase.source, "edit-demand.js", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			demands := []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll}
			diagnostics := make([]rule.RuleDiagnostic, len(demands))
			for index, demand := range demands {
				var found []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: lintprogram.NewFromCompiler(program), File: sourceFile.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{Name: no_unnecessary_slice_end.NoUnnecessarySliceEndRule.Name, Severity: rule.SeverityError, Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return no_unnecessary_slice_end.NoUnnecessarySliceEndRule.Run(ctx, nil)
						}}}
					},
					Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) { found = append(found, d) }},
				})
				if len(found) != 1 {
					t.Fatalf("demand %d: expected one diagnostic, got %d", demand, len(found))
				}
				diagnostics[index] = found[0]
			}
			all := diagnostics[len(diagnostics)-1]
			for index, demand := range demands {
				diagnostic := diagnostics[index]
				if diagnostic.Range != all.Range || !reflect.DeepEqual(diagnostic.Message, all.Message) {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
				wantFix := testCase.source != testCase.output && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
				if (diagnostic.FixesPtr != nil) != wantFix {
					t.Errorf("demand %d: unexpected fix artifacts", demand)
				}
				if wantFix && !reflect.DeepEqual(diagnostic.FixesPtr, all.FixesPtr) {
					t.Errorf("demand %d changed fix artifacts", demand)
				}
				if diagnostic.Suggestions != nil {
					t.Errorf("demand %d: autofix-only rule produced suggestions", demand)
				}
			}
			// Applying fixes can sort slices in place; identity checks are finished.
			for index, demand := range demands {
				wantFix := testCase.source != testCase.output && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
				expected := testCase.source
				if wantFix {
					expected = testCase.output
				}
				output, _, fixed := engine.ApplyRuleFixes(testCase.source, diagnostics[index:index+1])
				if output != expected || fixed != wantFix {
					t.Errorf("demand %d: got %q, want %q", demand, output, expected)
				}
			}
		})
	}
}

func TestNoUnnecessarySliceEndReviewRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &no_unnecessary_slice_end.NoUnnecessarySliceEndRule, []rule_tester.ValidTestCase{
		{
			Code:     "class Box { length = 2; slice(start: number, end = 99) { return end; } } const value = new Box(); value.slice(1, value.length);",
			FileName: "review.ts",
		},
		{
			Code:     "Number = {POSITIVE_INFINITY: 2}; [0, 1, 2].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.js",
		},
		{
			Code:     "let i = 0; const first = [0,1,2], second = [0]; const obj = { get a() { return i++ ? second : first; } }; obj.a.slice(1, obj.a.length);",
			FileName: "review.js",
		},
		{
			Code:     "let a = [0,1,2], b = [0]; a.slice((a = b, 1), a.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(getStart(), array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(start + getOffset(), array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(options.start, array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(start + 1, array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(index ?? 0, array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(flag ? 1 : 2, array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(void foo(), array.length);",
			FileName: "review.js",
		},
		{
			Code:     "array.slice(typeof foo(), array.length);",
			FileName: "review.js",
		},
		{
			Code:     "let a = [0,1,2], b = [0]; a.slice(void (a = b), a.length);",
			FileName: "review.js",
		},
		// Coercive unary operators (+, -, ~) on non-primitive operands can invoke valueOf() and rebind `a`.
		{
			Code:     "let a = [1, 2, 3]; const x = { valueOf() { a = [9]; return 0; } }; a.slice(void +x, a.length);",
			FileName: "review.js",
		},
		{
			Code:     "let a = [1, 2, 3]; const x = { valueOf() { a = [9]; return 0; } }; a.slice(typeof +x, a.length);",
			FileName: "review.js",
		},
		{
			Code:     "let a = [1, 2, 3]; const x = { valueOf() { a = [9]; return 0; } }; a.slice(+x, a.length);",
			FileName: "review.js",
		},
		{
			Code:     "let a = [1, 2, 3]; const x = { valueOf() { a = [9]; return 0; } }; a.slice(-x, a.length);",
			FileName: "review.js",
		},
		{
			Code:     "let a = [1, 2, 3]; const x = { valueOf() { a = [9]; return 0; } }; a.slice(~x, a.length);",
			FileName: "review.js",
		},
		// Custom class and object-literal receivers skipped even without type checker.
		{
			Code:     "class Page { slice(start: number, end: number) { return end; } } const result = new Page().slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "class Page { slice(start: number, end: number) { return end; } read(i: number) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
			FileName: "review.ts",
		},
		{
			Code:     "const result = ({ slice(start: number, end: number) { return end; } }).slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		// User-defined `.slice` overrides on Array subclasses are skipped in typed mode.
		{
			Code:     "class Page extends Array<number> { slice(start = 0, end = 1) { return super.slice(start, end); } } const result = new Page(1, 2, 3).slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "class Page extends Array<number> { override slice: number[]['slice'] = (start = 0, end = 1) => super.slice(start, end); } const result = new Page(1, 2, 3).slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "class Page extends Array { slice(start = 0, end = 1) { return super.slice(start, end); } } const result = new Page(1, 2, 3).slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.js",
		},
		{
			Code:     "class Page extends Array<number> { slice(start = 0, end = 1) { return super.slice(start, end); } } declare const xs: number[] | Page; xs.slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		// Generic constrained to a union containing an override (direct and nullable).
		{
			Code:     "class Page extends Array<number> { slice(start = 0, end = 1) { return super.slice(start, end); } } function f<T extends number[] | Page>(x: T) { return x.slice(0, Infinity); }",
			FileName: "review.ts",
		},
		{
			Code:     "class Page extends Array<number> { slice(start = 0, end = 1) { return super.slice(start, end); } } function f<T extends number[] | Page>(x: T | undefined) { return x?.slice(0, Infinity); }",
			FileName: "review.ts",
		},
		// Intersection adding a user-defined `.slice` override.
		{
			Code:     "declare const x: number[] & { slice(start: number, end: number): number[] }; x.slice(0, Infinity);",
			FileName: "review.ts",
		},
		// A user-declared overload matched by the call (or by the rewritten 1-arg call) is skipped.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0, end: number): []; } } const xs = [1, 2, 3]; xs.slice(0, xs.length);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start?: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(...args: number[]): { custom: true }; } } const result = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0): readonly T[]; } } function copy(xs: number[] | string[]): number[] | string[] { return xs.slice(0, Number.POSITIVE_INFINITY); }",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0): readonly T[]; } } declare const xs: number[] | undefined; const result = xs?.slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		// Generic user overloads whose parameter depends on inference (conditional/intersection) are withheld.
		{
			Code:     "export {}; type NonNegative<N extends number> = `${N}` extends `-${string}` ? never : N; declare global { interface Array<T> { slice<Start extends number>(start: NonNegative<Start>): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice<Start extends number>(start: Start & number): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice<Start extends number>(start: { value: Start }): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice<L extends number>(this: { length: L }, start: 1): readonly T[]; } } const pair: [number, number] = [1, 2]; const result: number[] = pair.slice(1, pair.length);",
			FileName: "review.ts",
		},
		// Explicit `this` parameter matched by a tuple receiver is protected.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(this: [T, T], start: 1): [T]; } } const pair: [number, number] = [1, 2]; const result = pair.slice(1, pair.length);",
			FileName: "review.ts",
		},
		// `super.slice(...)` skips `this` assignability in TypeScript (`isSignatureApplicable`), so the user overload can still be selected.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(this: [T, T], start: 1): [T]; } } class List extends Array<number> { tail() { return super.slice(1, Number.POSITIVE_INFINITY); } }",
			FileName: "review.ts",
		},
		// `this: void` skips `this` assignability in TypeScript, so a matching positional overload is still selected.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(this: void, start: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
		},
		// Invalid interface heritage expression must not panic during receiver classification.
		{
			Code:     "declare function base(): any; interface Items extends base() { slice(start: number, end: number): number[]; } declare const items: Items; items.slice(0, 2);",
			FileName: "review.ts",
		},
		// Typed JS (`allowJs`) preserves TypeChecker fallback for non-const / factory receivers.
		{
			Code:     "class Page { slice(start, end) { return end; } } let page = new Page(); page.slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.js",
		},
		{
			Code:     "function makePage() { return { slice(start, end) { return end; } }; } const page = makePage(); page.slice(0, Number.POSITIVE_INFINITY);",
			FileName: "review.js",
		},
		// Dynamic `with` binding, hoisted function writes, and deferred class field initializers.
		{
			Code:     "with ({ Number: { POSITIVE_INFINITY: 1 } }) { [1, 2, 3].slice(0, Number.POSITIVE_INFINITY); }",
			FileName: "review.js",
		},
		{
			Code:     "with ({ Infinity: 1 }) { [1, 2, 3].slice(0, Infinity); }",
			FileName: "review.js",
		},
		{
			Code:     "const a = [1, 2, 3]; const result = a.slice(start(), Number.POSITIVE_INFINITY); function start() { globalThis.Number = { POSITIVE_INFINITY: 1 }; return 0; }",
			FileName: "review.js",
		},
		{
			Code:     "const a = [1, 2, 3]; mutate(); const result = a.slice(0, Number.POSITIVE_INFINITY); function mutate() { globalThis.Number = { POSITIVE_INFINITY: 1 }; }",
			FileName: "review.js",
		},
		{
			Code:     "const a = [1, 2, 3]; mutate(); const result = a.slice(0, Number.POSITIVE_INFINITY); function mutate() { Number = { POSITIVE_INFINITY: 1 }; }",
			FileName: "review.js",
		},
		{
			Code:     "const a = [1, 2, 3]; class C { x = a.slice(0, Number.POSITIVE_INFINITY); } globalThis.Number = { POSITIVE_INFINITY: 1 }; const result = new C().x;",
			FileName: "review.js",
		},
		{
			Code:     "const a = [1, 2, 3]; class C { x = a.slice(0, Number.POSITIVE_INFINITY); } Number = { POSITIVE_INFINITY: 1 }; const result = new C().x;",
			FileName: "review.js",
		},
		{
			Code:     "function run() { return a.slice(0, Number.POSITIVE_INFINITY); } globalThis.Number = { POSITIVE_INFINITY: 1 }; run();",
			FileName: "review.js",
		},
		// Unresolved computed global-object writes (dynamic keys or disabled globals) conservatively protect watched globals.
		{
			Code:     "/* global String:off */ globalThis[String(\"Number\")] = { POSITIVE_INFINITY: 1 }; const a = [0, 1, 2]; a.slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.js",
		},
		{
			Code:     "globalThis[dynamicKey] = { POSITIVE_INFINITY: 1 }; const a = [0, 1, 2]; a.slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.js",
		},
		{
			Code:     "function run() { return a.slice(0, Number.POSITIVE_INFINITY); } globalThis[dynamicKey] = { POSITIVE_INFINITY: 1 }; run();",
			FileName: "review.js",
		},
	}, []rule_tester.InvalidTestCase{
		{
			Code:     "foo[-0].slice(1, foo[0].length)",
			FileName: "review.js",
			Output:   []string{"foo[-0].slice(1)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
			}},
		},
		{
			Code:     `foo["a" + "b"].slice(1, foo.ab.length)`,
			FileName: "review.js",
			Output:   []string{`foo["a" + "b"].slice(1)`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
			}},
		},
		{
			Code:     "[1, 2, 3].slice(0, Number.POSITIVE_INFINITY)",
			FileName: "review.js",
			Output:   []string{"[1, 2, 3].slice(0)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "getArray().slice(0, Number.POSITIVE_INFINITY)",
			FileName: "review.js",
			Output:   []string{"getArray().slice(0)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "arr.slice(i + 1, Number.POSITIVE_INFINITY)",
			FileName: "review.js",
			Output:   []string{"arr.slice(i + 1)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "arr.slice(void 0, arr.length)",
			FileName: "review.js",
			Output:   []string{"arr.slice(void 0)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `arr.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "arr.slice(typeof x, arr.length)",
			FileName: "review.js",
			Output:   []string{"arr.slice(typeof x)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `arr.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "arr.slice(-1, arr.length)",
			FileName: "review.js",
			Output:   []string{"arr.slice(-1)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `arr.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "arr.slice(void -1, arr.length)",
			FileName: "review.js",
			Output:   []string{"arr.slice(void -1)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `arr.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "class SubArray extends Array<number> {} new SubArray().slice(0, Number.POSITIVE_INFINITY)",
			FileName: "review.ts",
			Output:   []string{"class SubArray extends Array<number> {} new SubArray().slice(0)"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "class SubArray extends Array<number> { read(i: number) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
			FileName: "review.ts",
			Output:   []string{"class SubArray extends Array<number> { read(i: number) { return this.slice(i + 1); } }"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "declare const xs: string | number[]; xs.slice(0, xs.length);",
			FileName: "review.ts",
			Output:   []string{"declare const xs: string | number[]; xs.slice(0);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `xs.length` as the `end` argument is unnecessary.",
			}},
		},
		// An unrelated merged global overload that does not match the call must not hide a built-in `.slice()` diagnostic.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } const xs = [1, 2, 3]; const result = xs.slice(1, xs.length);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } const xs = [1, 2, 3]; const result = xs.slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `xs.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } declare const xs: number[] | undefined; xs?.slice(1, xs.length);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } declare const xs: number[] | undefined; xs?.slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `xs.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } declare const xs: number[] & { tag: string }; xs.slice(1, xs.length);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } declare const xs: number[] & { tag: string }; xs.slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `xs.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } function copy(xs: number[] | string[]) { return xs.slice(1, xs.length); }",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(start: 0, end: 0): []; } } function copy(xs: number[] | string[]) { return xs.slice(1); }"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `xs.length` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice(start: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(start: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		// Generic user overload with a concrete incompatible parameter does not block the fix.
		{
			Code:     "export {}; declare global { interface Array<T> { slice<Start extends number>(start: string): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice<Start extends number>(start: string): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; interface Options { start: number } declare global { interface Array<T> { slice<Start extends number>(start: Options): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; interface Options { start: number } declare global { interface Array<T> { slice<Start extends number>(start: Options): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; type Callback = () => void; declare global { interface Array<T> { slice<Start extends number>(start: Callback): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; type Callback = () => void; declare global { interface Array<T> { slice<Start extends number>(start: Callback): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice<Start extends number>(start: () => void): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice<Start extends number>(start: () => void): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "export {}; declare global { interface Array<T> { slice<Start extends number>(start: { foo: string }): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice<Start extends number>(start: { foo: string }): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		// Explicit `this` parameter not satisfied by `number[]` does not block the fix.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(this: [T, T], start: 1): [T]; } } const xs = [1, 2, 3]; const result = xs.slice(1, xs.length);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(this: [T, T], start: 1): [T]; } } const xs = [1, 2, 3]; const result = xs.slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `xs.length` as the `end` argument is unnecessary.",
			}},
		},
		// `this: void` skips `this` assignability, but incompatible positional arg `1` still rules out `start: 0`.
		{
			Code:     "export {}; declare global { interface Array<T> { slice(this: void, start: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1, Number.POSITIVE_INFINITY);",
			FileName: "review.ts",
			Output:   []string{"export {}; declare global { interface Array<T> { slice(this: void, start: 0): readonly T[]; } } const result: number[] = [1, 2, 3].slice(1);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "const a = [1, 2, 3]; a.slice(0, Number.POSITIVE_INFINITY); globalThis.Number = { POSITIVE_INFINITY: 1 };",
			FileName: "review.js",
			Output:   []string{"const a = [1, 2, 3]; a.slice(0); globalThis.Number = { POSITIVE_INFINITY: 1 };"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
		{
			Code:     "const a = [1, 2, 3]; a.slice(0, Number.POSITIVE_INFINITY); globalThis[dynamicKey] = { POSITIVE_INFINITY: 1 };",
			FileName: "review.js",
			Output:   []string{"const a = [1, 2, 3]; a.slice(0); globalThis[dynamicKey] = { POSITIVE_INFINITY: 1 };"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "no-unnecessary-slice-end",
				Message:   "Passing `Number.POSITIVE_INFINITY` as the `end` argument is unnecessary.",
			}},
		},
	})

	// Verify source-only (no TypeChecker) skips locally declared custom classes.
	t.Run("source-only", func(t *testing.T) {
		sourceOnlyRule := no_unnecessary_slice_end.NoUnnecessarySliceEndRule
		sourceOnlyRule.Run = func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			ctx.TypeChecker = nil
			return no_unnecessary_slice_end.NoUnnecessarySliceEndRule.Run(ctx, options)
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &sourceOnlyRule, []rule_tester.ValidTestCase{
			{
				Code:     "class Page { slice(start: number, end: number) { return end; } } const result = new Page().slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.ts",
			},
			{
				Code:     "class Page { slice(start, end) { return end; } } const result = new Page().slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.js",
			},
			{
				Code:     "class Page { slice(start, end) { return end; } } async function run() { await using view = new Page(); return view.slice(0, Number.POSITIVE_INFINITY); }",
				FileName: "source-only.js",
			},
			{
				Code:     "class Page { slice(start, end) { return end; } } function run() { using view = new Page(); return view.slice(0, Number.POSITIVE_INFINITY); }",
				FileName: "source-only.js",
			},
			{
				Code:     "const result = ({ slice(start: number, end: number) { return end; } }).slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.ts",
			},
			{
				Code:     "const result = ({ slice(start, end) { return end; } }).slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.js",
			},
			{
				Code:     "const page = { slice(start: number, end: number) { return end; } }; const result = page.slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.ts",
			},
			{
				Code:     "class Page { slice(start: number, end: number) { return end; } read(i: number) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
				FileName: "source-only.ts",
			},
			{
				Code:     "class Page { slice(start, end) { return end; } read(i) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
				FileName: "source-only.js",
			},
			{
				Code:     "class Page { slice(start: number, end: number) { return end; } read(i: number) { return (() => this.slice(i + 1, Number.POSITIVE_INFINITY))(); } }",
				FileName: "source-only.ts",
			},
			{
				Code:     "class Page { slice(start: number, end: number) { return end; } } class SubPage extends Page { read(i: number) { return super.slice(i + 1, Number.POSITIVE_INFINITY); } }",
				FileName: "source-only.ts",
			},
			{
				Code:     "const page = { slice(start: number, end: number) { return end; }, read(i: number) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } };",
				FileName: "source-only.ts",
			},
			{
				Code:     "declare function base(): any; interface Items extends base() { slice(start: number, end: number): number[]; } declare const items: Items; items.slice(0, 2);",
				FileName: "source-only.ts",
			},
			// Escaped global object write must still suppress Infinity rewrite.
			// cspell:ignore fbal
			{
				Code:     `gl\u006fbalThis.Infinity = 1; [0, 1, 2].slice(0, Infinity);`,
				FileName: "source-only.js",
			},
		}, []rule_tester.InvalidTestCase{
			{
				Code:     "class SubArray extends Array<number> {} new SubArray().slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.ts",
				Output:   []string{"class SubArray extends Array<number> {} new SubArray().slice(0);"},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "no-unnecessary-slice-end"}},
			},
			{
				Code:     "class SubArray extends Array<number> { read(i: number) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
				FileName: "source-only.ts",
				Output:   []string{"class SubArray extends Array<number> { read(i: number) { return this.slice(i + 1); } }"},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "no-unnecessary-slice-end"}},
			},
			{
				Code:     "class CustomString extends String {} new CustomString('abc').slice(0, Number.POSITIVE_INFINITY);",
				FileName: "source-only.js",
				Output:   []string{"class CustomString extends String {} new CustomString('abc').slice(0);"},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "no-unnecessary-slice-end"}},
			},
			{
				Code:     "class CustomString extends String { read(i) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
				FileName: "source-only.js",
				Output:   []string{"class CustomString extends String { read(i) { return this.slice(i + 1); } }"},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "no-unnecessary-slice-end"}},
			},
			{
				Code:     "class Page { slice(start: number, end: number) { return end; } read(this: string, i: number) { return this.slice(i + 1, Number.POSITIVE_INFINITY); } }",
				FileName: "source-only.ts",
				Output:   []string{"class Page { slice(start: number, end: number) { return end; } read(this: string, i: number) { return this.slice(i + 1); } }"},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "no-unnecessary-slice-end"}},
			},
		})
	})
}
