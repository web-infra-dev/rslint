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
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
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
		// Annex B `for (var ... in obj)` reassigns the variable to property keys on every iteration.
		{FileName: "case.js", Code: `for (var items = array.filter(x => x > 0) in obj) { console.log(items[0]); }`},
		// Annex B `catch (items) { var items = ... }` initializes the catch parameter, not the hoisted var.
		{FileName: "case.js", Code: `function f(arr) { try { throw [99]; } catch (items) { var items = arr.filter(x => x > 0); console.log(items); } return items[0]; }`},
		// Optional `items?.[0]` can guard an unassigned hoisted `var` or short-circuit a trailing chain.
		{FileName: "case.ts", Code: `function f(cond: boolean, arr: { name: string }[]) { if (cond) { var items = arr.filter(x => x.name.length > 0); } return items?.[0].name; }`},
		{FileName: "case.js", Code: `const items = array.filter(x => x > 0); items?.[0];`},
		// `with` can hijack identifier lookups after renaming.
		{FileName: "case.js", Code: `const items = [1, 2].filter(x => x > 0); const obj = { item: 99 }; with (obj) { console.log(items[0]); }`},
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
		// Optional `[0]` on `.filter()` is safe (`.filter()` never returns nullish).
		autofixCase("case.js", `array.filter(x => x > 0)?.[0]`, errZeroIndex, `array.find(x => x > 0)`),
		autofixCase("case.js", `array?.filter(x => x > 0)?.[0]`, errZeroIndex, `array?.find(x => x > 0)`),
		// TypeScript type arguments on `.filter<S>()` are preserved.
		autofixCase("case.ts", `declare const values: (string | number)[]; const first = values.filter<string>((x): x is string => typeof x === 'string')[0];`, errZeroIndex, `declare const values: (string | number)[]; const first = values.find<string>((x): x is string => typeof x === 'string');`),
		// Authored TypeScript assertion on callback keeps edit as suggestion.
		suggestCase("case.ts", `declare const values: number[]; const first = values.filter((x => x > 0) as (x: number) => boolean)[0];`, errZeroIndex, "find", `declare const values: number[]; const first = values.find((x => x > 0) as (x: number) => boolean);`),
		// Side effects in callbacks that downgrade autofix to suggestion.
		suggestCase("case.js", `values.filter(x => { if (x < 0) throw new Error(); return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { if (x < 0) throw new Error(); return x > 0; });`),
		suggestCase("case.js", "values.filter(x => String.raw`a${x}`)[0];", errZeroIndex, "find", "values.find(x => String.raw`a${x}`);"),
		suggestCase("case.js", `values.filter(x => [...x].length > 0)[0];`, errZeroIndex, "find", `values.find(x => [...x].length > 0);`),
		suggestCase("case.js", `values.filter(x => ({...x}).id > 0)[0];`, errZeroIndex, "find", `values.find(x => ({...x}).id > 0);`),
		suggestCase("case.js", `iterators.filter(it => { for (const v of it) { if (v > 0) return true; } return false; })[0];`, errZeroIndex, "find", `iterators.find(it => { for (const v of it) { if (v > 0) return true; } return false; });`),
		suggestCase("case.js", `values.filter(async x => { for await (const y of x) {} return true; })[0];`, errZeroIndex, "find", `values.find(async x => { for await (const y of x) {} return true; });`),
		suggestCase("case.js", `pairs.filter(([a]) => a > 0)[0];`, errZeroIndex, "find", `pairs.find(([a]) => a > 0);`),
		suggestCase("case.js", `lists.filter(([...rest]) => rest.length > 0)[0];`, errZeroIndex, "find", `lists.find(([...rest]) => rest.length > 0);`),
		suggestCase("case.js", `objects.filter(({ ...rest }) => rest.id > 0)[0];`, errZeroIndex, "find", `objects.find(({ ...rest }) => rest.id > 0);`),
		suggestCase("case.js", `values.filter(x => { with (x) { return id > 0; } })[0];`, errZeroIndex, "find", `values.find(x => { with (x) { return id > 0; } });`),
		suggestCase("case.js", `values.filter(x => { debugger; return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { debugger; return x > 0; });`),
		suggestCase("case.tsx", `values.filter(x => <Comp value={x} />)[0];`, errZeroIndex, "find", `values.find(x => <Comp value={x} />);`),
		suggestCase("case.tsx", `values.filter(x => <>{x}</>)[0];`, errZeroIndex, "find", `values.find(x => <>{x}</>);`),
		suggestCase("case.tsx", `values.filter(x => <div {...x} />)[0];`, errZeroIndex, "find", `values.find(x => <div {...x} />);`),
		suggestCase("case.ts", `values.filter(x => { using r = x; return true; })[0];`, errZeroIndex, "find", `values.find(x => { using r = x; return true; });`),
		suggestCase("case.ts", `values.filter(async x => { await using r = x; return true; })[0];`, errZeroIndex, "find", `values.find(async x => { await using r = x; return true; });`),
		suggestCase("case.ts", `values.filter(x => { @dec class C {} return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { @dec class C {} return x > 0; });`),
		// TypeScript proven getter / auto-accessor (member access and object destructuring) downgrades to suggestion.
		suggestCase("case.ts", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(x => x.id > 0)[0];`, errZeroIndex, "find", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(x => x.id > 0);`),
		suggestCase("case.ts", `class Item { accessor id = 1; } declare const xs: Item[]; xs.filter(x => x.id > 0)[0];`, errZeroIndex, "find", `class Item { accessor id = 1; } declare const xs: Item[]; xs.find(x => x.id > 0);`),
		suggestCase("case.ts", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(({ id }) => id > 0)[0];`, errZeroIndex, "find", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(({ id }) => id > 0);`),
		suggestCase("case.ts", `class Item { accessor id = 1; } declare const xs: Item[]; xs.filter(({ id: v }) => v > 0)[0];`, errZeroIndex, "find", `class Item { accessor id = 1; } declare const xs: Item[]; xs.find(({ id: v }) => v > 0);`),
		// TypedArray non-boolean predicates in TS downgrade to suggestion; boolean predicates still autofix.
		suggestCase("case.ts", `declare const bytes: Uint8Array; const first = bytes.filter(x => x & 0x80)[0];`, errZeroIndex, "find", `declare const bytes: Uint8Array; const first = bytes.find(x => x & 0x80);`),
		autofixCase("case.ts", `declare const bytes: Uint8Array; const first = bytes.filter(x => x > 0)[0];`, errZeroIndex, `declare const bytes: Uint8Array; const first = bytes.find(x => x > 0);`),
		// Spread / tagged template inside an uncalled nested arrow function does NOT block autofix.
		autofixCase("case.js", `values.filter(x => { const f = () => [...x]; return x > 0; })[0];`, errZeroIndex, `values.find(x => { const f = () => [...x]; return x > 0; });`),
		// Destructuring target referencing the same filtered variable inside a computed key stays non-overlapping.
		autofixCase("case.js", `const items = array.filter(x => x > 0); [obj[items[0]]] = items;`, errVariable, `const item = array.find(x => x > 0); obj[item] = item;`),
		// Type annotation on destructuring declaration referencing filtered variable blocks edit.
		reportOnlyCase("case.ts", `const items = array.filter(x => x > 0); const [a]: [number] = items;`, errVariable),
		// Parenthesized object destructuring assignment (including JSDoc cast) does not add duplicate parentheses.
		autofixCase("case.js", `([{foo}] = array.filter(x => x > 0));`, errDestructuringAssignment, `({foo} = array.find(x => x > 0));`),
		autofixCase("case.js", `/** @type {any} */ ([{foo}] = array.filter(x => x > 0));`, errDestructuringAssignment, `/** @type {any} */ ({foo} = array.find(x => x > 0));`),
		// Destructuring assignment target starting with `let[` is parenthesized so it remains valid JS.
		autofixCase("case.js", `[let[0]] = array.filter(x => x > 0);`, errDestructuringAssignment, `(let[0] = array.find(x => x > 0));`),
		// Token-merging spacing after `else` / `do` and before `in` / `instanceof` / `as` / `satisfies`.
		autofixCase("case.js", `if (cond) a(); else[foo] = array.filter(x => x > 0);`, errDestructuringAssignment, `if (cond) a(); else foo = array.find(x => x > 0);`),
		autofixCase("case.js", `do[foo] = array.filter(x => x > 0); while (false);`, errDestructuringAssignment, `do foo = array.find(x => x > 0); while (false);`),
		autofixCase("case.js", `if (cond) a(); else[this.x] = array.filter(x => x > 0);`, errDestructuringAssignment, `if (cond) a(); else this.x = array.find(x => x > 0);`),
		autofixCase("case.js", `if (cond) a(); else[[foo]] = array.filter(x => x > 0);`, errDestructuringAssignment, `if (cond) a(); else[foo] = array.find(x => x > 0);`),
		autofixCase("case.js", `const items = array.filter(x => x > 0); if (cond) a(); else[foo] = items;`, errVariable, `const item = array.find(x => x > 0); if (cond) a(); else foo = item;`),
		autofixCase("case.js", `const items = array.filter(x => x > 0); const x = items[0]in obj;`, errVariable, `const item = array.find(x => x > 0); const x = item in obj;`),
		autofixCase("case.js", `const foo = array.filter(x => x > 0); const x = foo[0]instanceof Bar;`, errVariable, `const foo = array.find(x => x > 0); const x = foo instanceof Bar;`),
		autofixCase("case.ts", `const foo = array.filter(x => x > 0); const x = foo[0]as number;`, errVariable, `const foo = array.find(x => x > 0); const x = foo as number;`),
		autofixCase("case.ts", `const foo = array.filter(x => x > 0); const x = foo[0]satisfies number;`, errVariable, `const foo = array.find(x => x > 0); const x = foo satisfies number;`),
		// Comma expression inside `for` initializer and update.
		autofixCase("case.js", `for (prep(), [a] = array.filter(x => x > 0); a; ) {}`, errDestructuringAssignment, `for (prep(), a = array.find(x => x > 0); a; ) {}`),
		autofixCase("case.js", `for (; a; prep(), [a] = array.filter(x => x > 0)) {}`, errDestructuringAssignment, `for (; a; prep(), a = array.find(x => x > 0)) {}`),
		// JSDoc cast wrapping `.filter()` preserves the cast.
		autofixCase("case.js", `/** @type {any} */ (array.filter(x => x > 0))[0];`, errZeroIndex, `/** @type {any} */ (array.find(x => x > 0));`),
		// Inflection and reserved-name edge cases.
		autofixCase("case.js", `const cookies = array.filter(x => x > 0); console.log(cookies[0]);`, errVariable, `const cookie = array.find(x => x > 0); console.log(cookie);`),
		autofixCase("case.js", `const s = array.filter(x => x > 0); console.log(s[0]);`, errVariable, `const s = array.find(x => x > 0); console.log(s);`),
		autofixCase("case.js", `const NaNs = array.filter(x => x > 0); console.log(NaNs[0]);`, errVariable, `const NaN_ = array.find(x => x > 0); console.log(NaN_);`),
		autofixCase("case.js", "const undefined"+"s = array.filter(x => x > 0); console.log(undefined"+"s[0]);", errVariable, `const undefined_ = array.find(x => x > 0); console.log(undefined_);`),
		// Global / ambient / TS utility type / classic JSX factory collision guards.
		{
			FileName: "case.js",
			Code:     `const Maps = array.filter(x => x > 0); console.log(Maps[0]);`,
			Globals:  map[string]any{"Map": "readonly"},
			Output:   []string{`const Map_ = array.find(x => x > 0); console.log(Map_);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`const Maps = array.filter(x => x > 0); console.log(Maps[0]);`, errVariable, 0)},
		},
		autofixCase("case.ts", `const Nodes = [1, 2].filter(x => x > 0); console.log(Nodes[0]);`, errVariable, `const Node_ = [1, 2].find(x => x > 0); console.log(Node_);`),
		autofixCase("case.ts", `export function f() { const Records = [1, 2].filter(x => x > 0); return Records[0]; }`, errVariable, `export function f() { const Record_ = [1, 2].find(x => x > 0); return Record_; }`),
		autofixCase("case.jsx", "/** @jsx h */\nconst hs = [1, 2].filter(x => x > 0); console.log(hs[0]); const el = <div />;", errVariable, "/** @jsx h */\nconst h_ = [1, 2].find(x => x > 0); console.log(h_); const el = <div />;"),
		// Multiple subtree collisions avoid quadratic scans and pick the next free suffix.
		autofixCase("case.js", `const items = array.filter(x => x > 0); function f() { const item = 1, item_ = 2, item__ = 3; return items[0]; }`, errVariable, `const item___ = array.find(x => x > 0); function f() { const item = 1, item_ = 2, item__ = 3; return item___; }`),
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
		// Explicit UTF-16 coordinates after a surrogate-pair character (`🦄` = 2 UTF-16 code units).
		{
			FileName: "case.js",
			Code:     `const x = "🦄"; array.filter(v => v > 0)[0];`,
			Output:   []string{`const x = "🦄"; array.find(v => v > 0);`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: errZeroIndex,
				Message:   expectedMessage(errZeroIndex),
				Line:      1,
				Column:    23,
				EndLine:   1,
				EndColumn: 29,
			}},
		},
		// Options shapes: empty object `[{}]`, explicit `[]`, `checkFromLast: true`, and `checkFromLast: false` on forward patterns.
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{map[string]any{}},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{map[string]any{"checkFromLast": true}},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).at(0);`,
			Options:  []any{map[string]any{"checkFromLast": false}},
			Output:   []string{`array.find(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).at(0);`, errAtZero, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).shift();`,
			Options:  []any{map[string]any{"checkFromLast": false}},
			Output:   []string{`array.find(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).shift();`, errShift, 0)},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_array_find.PreferArrayFindRule, valid, invalid)
}

func TestPreferArrayFindSchema(t *testing.T) {
	validOptions := [][]any{
		{},
		{map[string]any{}},
		{map[string]any{"checkFromLast": true}},
		{map[string]any{"checkFromLast": false}},
	}
	for _, opts := range validOptions {
		if err := ruleschema.Validate(prefer_array_find.PreferArrayFindRule.Schema, opts); err != nil {
			t.Errorf("expected valid options %#v, got error: %v", opts, err)
		}
	}

	invalidOptions := [][]any{
		{map[string]any{"unknown": true}},
		{map[string]any{"checkFromLast": "false"}},
		{"invalid"},
		{map[string]any{}, map[string]any{}},
	}
	for _, opts := range invalidOptions {
		if err := ruleschema.Validate(prefer_array_find.PreferArrayFindRule.Schema, opts); err == nil {
			t.Errorf("expected invalid options %#v to fail validation", opts)
		}
	}
}

func TestPreferArrayFindCrossFileScriptVar(t *testing.T) {
	run := func(t *testing.T, withGlobals bool) []rule.RuleDiagnostic {
		t.Helper()
		root := fixtures.GetRootDir()
		appFile := tspath.ResolvePath(root.Dir, "app.ts")
		tsconfigFile := tspath.ResolvePath(root.Dir, "tsconfig-cross-file.json")
		overlay := map[string]string{
			appFile: `var items = [1, 2].filter(x => x > 0); console.log(items[0]);`,
		}
		if withGlobals {
			globalsFile := tspath.ResolvePath(root.Dir, "globals.d.ts")
			overlay[globalsFile] = `declare var items: number[];`
			overlay[tsconfigFile] = `{"compilerOptions":{"target":"esnext","lib":["esnext"]},"files":["globals.d.ts","app.ts"]}`
		} else {
			overlay[tsconfigFile] = `{"compilerOptions":{"target":"esnext","lib":["esnext"]},"files":["app.ts"]}`
		}
		fs := hostfs.NewOverlayVFS(root.FS, overlay)
		rawProg, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig-cross-file.json", hostfs.CreateCompilerHost(root.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		prog := program.NewFromCompiler(rawProg)
		if prog.GetSourceFile(appFile) == nil {
			t.Fatalf("expected app.ts in program")
		}
		var diagnostics []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     prog,
			File:        appFile,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     prefer_array_find.PreferArrayFindRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return prefer_array_find.PreferArrayFindRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		return diagnostics
	}

	if got := run(t, true); len(got) != 0 {
		t.Fatalf("expected cross-file merged script var to be skipped, got %d diagnostics: %+v", len(got), got)
	}
	if got := run(t, false); len(got) != 1 {
		t.Fatalf("expected single-file script var without merge to report 1 diagnostic, got %d: %+v", len(got), got)
	}
}

func TestPreferArrayFindEditDemand(t *testing.T) {
	const code = "const a = values.filter(x => x > 0)[0];\n" +
		"const b = values.filter(predicate)[0];\n" +
		"const c = values.filter(x => x > 0) /* keep */ [0];\n" +
		"const items = values.filter(x => x > 0); console.log(items[0]);\n" +
		"const [d = fallback] = values.filter(x => x > 0);\n" +
		"const e = values.filter(x => x > 0).pop();\n" +
		"const f = values.filter(predicate).at(-1);\n" +
		"const g = values.filter(predicate).slice(-1)[0];\n"

	wantFixes := map[int]bool{0: true, 3: true, 5: true}
	wantSuggestions := map[int]string{1: "find", 6: "findLast", 7: "findLast"}

	t.Run("typed", func(t *testing.T) {
		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), 8, wantFixes, wantSuggestions)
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
		assertEditDemand(t, prog, file, 8, wantFixes, wantSuggestions)
	})
}

func assertEditDemand(t *testing.T, prog *program.Program, file string, wantCount int, fixIndices map[int]bool, suggestionMethods map[int]string) {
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
			expectedMethod, hasSuggestion := suggestionMethods[i]
			wantSuggestion := hasSuggestion && demand&rule.EditDemandSuggestion != 0
			if (d.Suggestions != nil && len(*d.Suggestions) > 0) != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
			if wantSuggestion {
				sug := (*d.Suggestions)[0]
				wantDesc := "Use `." + expectedMethod + "(…)`."
				if sug.Message.Id != suggestionID || sug.Message.Description != wantDesc || sug.Message.Data["method"] != expectedMethod {
					t.Errorf("demand %d: unexpected suggestion metadata for diagnostic %d: %+v", demand, i, sug.Message)
				}
			}
		}
	}
}
