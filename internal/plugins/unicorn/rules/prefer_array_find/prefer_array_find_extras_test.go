package prefer_array_find_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_array_find"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferArrayFindExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Parenthesized optional chains terminate the chain (ESTree ChainExpression boundary).
		{FileName: "case.js", Code: `(array?.filter(fn))[0]`},
		{FileName: "case.js", Code: `(array?.filter(fn))?.[0]`},
		{FileName: "case.js", Code: `(array?.filter(fn)).shift()`},
		{FileName: "case.js", Code: `(array?.filter(fn)).at(0)`},
		{FileName: "case.js", Code: `(array?.filter(fn)).pop()`},
		{FileName: "case.js", Code: `(array?.filter(fn)).at(-1)`},
		{FileName: "case.js", Code: `(array?.filter(fn)).slice(-1)[0]`},
		{FileName: "case.js", Code: `(array?.filter(fn)).slice(-1).pop()`},
		// Optional chains at declaration / assignment root cannot safely become non-throwing `.find()`.
		{FileName: "case.js", Code: `const [first] = array?.filter(fn);`},
		{FileName: "case.js", Code: `const [first] = array?.bar.filter(fn);`},
		{FileName: "case.js", Code: `[first] = array?.filter(fn);`},
		{FileName: "case.js", Code: `[first] = array?.bar.filter(fn);`},
		{FileName: "case.js", Code: `const items = array?.filter(fn); items[0];`},
		{FileName: "case.js", Code: `const items = array?.bar.filter(fn); items[0];`},
		// Optional calls on trailing methods or `.filter`.
		{FileName: "case.js", Code: `array.filter?.(fn)[0]`},
		{FileName: "case.js", Code: `array.filter(fn)?.shift()`},
		{FileName: "case.js", Code: `array.filter(fn).shift?.()`},
		{FileName: "case.js", Code: `array.filter(fn)?.pop()`},
		{FileName: "case.js", Code: `array.filter(fn).at?.(0)`},
		{FileName: "case.js", Code: `array.filter(fn).at?.(-1)`},
		// Raw numeric literal edge forms.
		{FileName: "case.js", Code: `array.filter(fn)[0x0]`},
		{FileName: "case.js", Code: `array.filter(fn)[0.]`},
		{FileName: "case.js", Code: `array.filter(fn)[0n]`},
		{FileName: "case.js", Code: `array.filter(fn).at(-1n)`},
		{FileName: "case.js", Code: `array.filter(fn).slice(-1n)[0]`},
		// TypeScript type query and type assertions on variable uses.
		{FileName: "case.ts", Code: `const items = array.filter(fn); type T = typeof items; console.log(items[0]);`},
		{FileName: "case.ts", Code: `const items = array.filter(fn); const x = (items as string[])[0];`},
		{FileName: "case.ts", Code: `const items = array.filter(fn); const x = items![0];`},
		// `using` / `await using` disposes the array binding itself.
		{FileName: "case.ts", Code: `using items = array.filter(fn); console.log(items[0]);`},
		{FileName: "case.ts", Code: `async function f() { await using items = array.filter(fn); console.log(items[0]); }`},
		// Private method `#filter` is not `Array#filter`.
		{FileName: "case.js", Code: `class List { #filter(fn) { return []; } run(fn) { return this.#filter(fn)[0]; } }`},
		// Self-referencing `var` initializer.
		{FileName: "case.js", Code: `var items = items.filter(fn); console.log(items[0]);`},
		// Destructuring assignment used as default value inside another pattern is not discarded.
		{FileName: "case.js", Code: `[[first] = array.filter(fn)] = source;`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Non-optional `.filter` after parenthesized optional chain IS safe.
		autofixCase("case.js", `const [first] = (array?.bar).filter(x => x > 0);`, errDestructuringDeclaration, `const first = (array?.bar).find(x => x > 0);`),
		// Optional `[0]` on `.filter()` and on variable uses.
		autofixCase("case.js", `array.filter(x => x > 0)?.[0]`, errZeroIndex, `array.find(x => x > 0)`),
		autofixCase("case.js", `array?.filter(x => x > 0)?.[0]`, errZeroIndex, `array?.find(x => x > 0)`),
		autofixCase("case.js", `const items = array.filter(x => x > 0); items?.[0];`, errVariable, `const item = array.find(x => x > 0); item;`),
		// TypeScript type arguments on `.filter<S>()` are preserved.
		autofixCase("case.ts", `declare const values: (string | number)[]; const first = values.filter<string>((x): x is string => typeof x === 'string')[0];`, errZeroIndex, `declare const values: (string | number)[]; const first = values.find<string>((x): x is string => typeof x === 'string');`),
		// Authored TypeScript assertion on callback keeps edit as suggestion.
		suggestCase("case.ts", `declare const values: number[]; const first = values.filter((x => x > 0) as (x: number) => boolean)[0];`, errZeroIndex, "find", `declare const values: number[]; const first = values.find((x => x > 0) as (x: number) => boolean);`),
		// Side effects in callbacks that downgrade autofix to suggestion.
		suggestCase("case.js", `values.filter(x => { if (x < 0) throw new Error(); return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { if (x < 0) throw new Error(); return x > 0; });`),
		suggestCase("case.js", "values.filter(x => String.raw`a${x}`)[0];", errZeroIndex, "find", "values.find(x => String.raw`a${x}`);"),
		suggestCase("case.js", `values.filter(x => [...x].length > 0)[0];`, errZeroIndex, "find", `values.find(x => [...x].length > 0);`),
		suggestCase("case.js", `values.filter(x => ({...x}).id > 0)[0];`, errZeroIndex, "find", `values.find(x => ({...x}).id > 0);`),
		suggestCase("case.js", `values.filter(async x => { for await (const y of x) {} return true; })[0];`, errZeroIndex, "find", `values.find(async x => { for await (const y of x) {} return true; });`),
		suggestCase("case.ts", `values.filter(x => { using r = x; return true; })[0];`, errZeroIndex, "find", `values.find(x => { using r = x; return true; });`),
		// TypeScript proven getter / auto-accessor inside callback downgrades autofix to suggestion.
		suggestCase("case.ts", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(x => x.id > 0)[0];`, errZeroIndex, "find", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(x => x.id > 0);`),
		suggestCase("case.ts", `class Item { accessor id = 1; } declare const xs: Item[]; xs.filter(x => x.id > 0)[0];`, errZeroIndex, "find", `class Item { accessor id = 1; } declare const xs: Item[]; xs.find(x => x.id > 0);`),
		// Spread / tagged template inside an uncalled nested arrow function does NOT block autofix.
		autofixCase("case.js", `values.filter(x => { const f = () => [...x]; return x > 0; })[0];`, errZeroIndex, `values.find(x => { const f = () => [...x]; return x > 0; });`),
		// Destructuring target referencing the same filtered variable inside a computed key stays non-overlapping.
		autofixCase("case.js", `const items = array.filter(x => x > 0); [obj[items[0]]] = items;`, errVariable, `const item = array.find(x => x > 0); obj[item] = item;`),
		// Type annotation on destructuring declaration referencing filtered variable blocks edit.
		reportOnlyCase("case.ts", `const items = array.filter(x => x > 0); const [a]: [number] = items;`, errVariable),
		// Parenthesized object destructuring assignment does not add duplicate parentheses.
		autofixCase("case.js", `([{foo}] = array.filter(x => x > 0));`, errDestructuringAssignment, `({foo} = array.find(x => x > 0));`),
		// Destructuring assignment target starting with `let[` is parenthesized so it remains valid JS.
		autofixCase("case.js", `[let[0]] = array.filter(x => x > 0);`, errDestructuringAssignment, `(let[0] = array.find(x => x > 0));`),
		// Comma expression inside `for` initializer / update.
		autofixCase("case.js", `for (prep(), [a] = array.filter(x => x > 0); a; ) {}`, errDestructuringAssignment, `for (prep(), a = array.find(x => x > 0); a; ) {}`),
		// JSDoc cast wrapping `.filter()` preserves the cast.
		autofixCase("case.js", `/** @type {any} */ (array.filter(x => x > 0))[0];`, errZeroIndex, `/** @type {any} */ (array.find(x => x > 0));`),
		// Inflection edge cases: `cookies` -> `cookie`, single-letter `s` stays `s` (no empty rename).
		autofixCase("case.js", `const cookies = array.filter(x => x > 0); console.log(cookies[0]);`, errVariable, `const cookie = array.find(x => x > 0); console.log(cookie);`),
		autofixCase("case.js", `const s = array.filter(x => x > 0); console.log(s[0]);`, errVariable, `const s = array.find(x => x > 0); console.log(s);`),
		// Global binding collision avoids shadowing declared globals (`Map` -> `Map_`).
		{
			FileName: "case.js",
			Code:     `const Maps = array.filter(x => x > 0); console.log(Maps[0]);`,
			Globals:  map[string]any{"Map": "readonly"},
			Output:   []string{`const Map_ = array.find(x => x > 0); console.log(Map_);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`const Maps = array.filter(x => x > 0); console.log(Maps[0]);`, errVariable, 0)},
		},
		// Hoisted `var` checks sibling blocks in the enclosing function scope.
		autofixCase("case.js",
			`function f() { { var items = array.filter(x => x > 0); console.log(items[0]); } { const item = 1; } }`,
			errVariable,
			`function f() { { var item_ = array.find(x => x > 0); console.log(item_); } { const item = 1; } }`,
		),
		// Sequential multi-pass rename via extended fix range avoids creating colliding names.
		{
			FileName: "case.js",
			Code:     `const items = a.filter(x => x > 0); console.log(items[0]); { const items = b.filter(x => x > 0); console.log(items[0]); }`,
			Output: []string{
				`const item = a.find(x => x > 0); console.log(item); { const items = b.filter(x => x > 0); console.log(items[0]); }`,
				`const item = a.find(x => x > 0); console.log(item); { const item_ = b.find(x => x > 0); console.log(item_); }`,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(`const items = a.filter(x => x > 0); console.log(items[0]); { const items = b.filter(x => x > 0); console.log(items[0]); }`, errVariable, 0),
				makeError(`const items = a.filter(x => x > 0); console.log(items[0]); { const items = b.filter(x => x > 0); console.log(items[0]); }`, errVariable, 1),
			},
		},
		// UTF-16 column accuracy after a surrogate-pair character on the same line.
		autofixCase("case.js", `const x = "🦄"; array.filter(v => v > 0)[0];`, errZeroIndex, `const x = "🦄"; array.find(v => v > 0);`),
		// Explicit `checkFromLast: true` matches default behavior.
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{map[string]any{"checkFromLast": true}},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_array_find.PreferArrayFindRule, valid, invalid)
}

func TestPreferArrayFindEditDemand(t *testing.T) {
	const code = "const a = values.filter(x => x > 0)[0];\n" +
		"const b = values.filter(predicate)[0];\n" +
		"const c = values.filter(x => x > 0) /* keep */ [0];\n" +
		"const items = values.filter(x => x > 0); console.log(items[0]);\n" +
		"const [d = fallback] = values.filter(x => x > 0);\n"

	t.Run("typed", func(t *testing.T) {
		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), 5,
			map[int]bool{0: true, 3: true},
			map[int]bool{1: true},
		)
	})

	t.Run("source-only", func(t *testing.T) {
		root := fixtures.GetRootDir()
		file := tspath.ResolvePath(root.Dir, "edit-demand.js")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: code})
		prog, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(root.Dir, fs),
			RootFileNames:   []string{file},
			CompilerOptions: program.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, prog, file, 5,
			map[int]bool{0: true, 3: true},
			map[int]bool{1: true},
		)
	})
}

func assertEditDemand(t *testing.T, prog *program.Program, file string, wantCount int, fixIndices, suggestionIndices map[int]bool) {
	t.Helper()
	target := prefer_array_find.PreferArrayFindRule
	var all []rule.RuleDiagnostic
	for _, demand := range []rule.EditDemand{rule.EditDemandAll, rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion} {
		var diagnostics []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: prog,
			File:    file,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     target.Name,
					Severity: rule.SeverityError,
					Run:      func(ctx rule.RuleContext) rule.RuleListeners { return target.Run(ctx, nil) },
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if len(diagnostics) != wantCount {
			t.Fatalf("demand %d: got %d diagnostics, want %d", demand, len(diagnostics), wantCount)
		}
		if demand == rule.EditDemandAll {
			all = diagnostics
		}
		for i, d := range diagnostics {
			if d.Range != all[i].Range || !reflect.DeepEqual(d.Message, all[i].Message) {
				t.Errorf("demand %d changed diagnostic %d", demand, i)
			}
			wantFix := fixIndices[i] && demand&rule.EditDemandAutofix != 0
			if (d.FixesPtr != nil && len(*d.FixesPtr) > 0) != wantFix || (wantFix && !reflect.DeepEqual(d.FixesPtr, all[i].FixesPtr)) {
				t.Errorf("demand %d: unexpected fixes for diagnostic %d: %+v", demand, i, d.FixesPtr)
			}
			wantSuggestion := suggestionIndices[i] && demand&rule.EditDemandSuggestion != 0
			if (d.Suggestions != nil && len(*d.Suggestions) > 0) != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
			if wantSuggestion {
				sug := (*d.Suggestions)[0]
				if sug.Message.Id != suggestionID || sug.Message.Description != "Use `.find(…)`." || sug.Message.Data["method"] != "find" {
					t.Errorf("demand %d: unexpected suggestion metadata for diagnostic %d: %+v", demand, i, sug.Message)
				}
			}
		}
	}
}
