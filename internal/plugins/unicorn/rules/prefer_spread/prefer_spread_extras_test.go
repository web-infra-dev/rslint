package prefer_spread_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_spread"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferSpreadExtras(t *testing.T) {
	r := prefer_spread.PreferSpreadRule

	valid := []rule_tester.ValidTestCase{
		// Exported or ambient empty-array declarations are not merged with a following for-of loop.
		tsValid("export const result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		jsValid("export let result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		// Labeled for-of loop has no preceding statement in the same statement list.
		jsValid("const result = [];\nloop: for (const element of iterable) {\n\tresult.push(element);\n}"),
		// Optional calls / optional members are ignored.
		jsValid(`Array?.from(set)`),
		jsValid(`Array.from?.(set)`),
		jsValid(`foo?.concat(1)`),
		jsValid(`foo.concat?.(1)`),
		jsValid(`foo?.slice()`),
		jsValid(`foo.slice?.()`),
		jsValid(`foo?.toSpliced()`),
		jsValid(`foo.toSpliced?.()`),
		// Default import of node:buffer module object.
		jsValid(`import buffer from "node:buffer"; buffer.Buffer.concat([a]).concat(b);`),
		// Array range with statically valid numeric length is skipped.
		jsValid(`Array.from(Array(5).keys());`),
		jsValid(`Array.from(new Array(0).keys());`),
		// `Array.from` with non-string literal or const binding to non-iterable.
		jsValid(`const re = /abc/; Array.from(re);`),
		jsValid(`Array.from(/abc/);`),
		jsValid(`const dv = new DataView(buf); Array.from(dv);`),
		// Optional-chain receiver without parentheses before slice/toSpliced.
		jsValid(`object?.a.b.slice()`),
		tsValid(`(object?.a as string[])?.slice()`),
		// `using` / `await using` const-like flags must not be resolved as plain `const`.
		tsValid(`using x = String(v); x.slice();`),
		// Checked/typed JS uses available TypeChecker information.
		jsValid("// @ts-check\n/** @param {ArrayLike<string>} items */\nfunction copy(items) { return Array.from(items); }"),
		jsValid("// @ts-check\n/** @param {Uint8Array} bytes */\nfunction copy(bytes) { return bytes.slice(); }"),
		jsValid("/** @type {string} */ (foo).concat(1)"),
		jsValid("const user = {name: 'Ada'};\nconst getName = () => user.name;\ngetName().concat(1);"),
		// Negative `Array.isArray` checks with parenthesized operand or equivalent static computed keys.
		jsValid("function copy(x) { if (!(Array.isArray(x))) return x.slice(); }"),
		jsValid("function copy(o) { if (!Array.isArray(o[`name`])) return o['name'].slice(); }"),
		jsValid("function copy(o) { if (!Array.isArray(o['a' + 'b'])) return o.ab.slice(); }"),
		jsValid("function copy(o) { if (!Array.isArray(o[0])) return o['0'].slice(); }"),
		// String-returning `.join()` calls (optional/computed/parenthesized callee) and capitalized computed property names.
		jsValid("const items = ['a', 'b']; (items?.join('')).slice();"),
		jsValid("const xs = ['a', 'b']; (xs?.join)('').slice();"),
		jsValid("const join = 'join'; ['a', 'b'][join]('').slice();"),
		jsValid("const Name = 'name'; const user = {name: 'Ada'}; user[Name].slice();"),
		// Optional-chain continuations on `.entries()` and `.toArray()` are skipped.
		jsValid("const obj = {items: [1, 2]}; const out = []; for (const [i, n] of (obj?.items.entries())) out[i] = n;"),
		jsValid("const obj = {items: [1, 2]}; const out = []; for (const [i, n] of obj?.items.entries()) out[i] = n;"),
		jsValid("const obj = {it: [1].values()}; Array.from([...(obj?.it.toArray()), ...[2]]);"),
	}

	invalid := []rule_tester.InvalidTestCase{
		// Logical, assignment, and sequence expressions must NOT be misclassified
		// as ESTree BinaryExpression in tsgo.
		{
			Code:     `(a || b).concat(1)`,
			FileName: "file.js",
			Output:   []string{`[...(a || b), 1]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(a ?? b).concat(1)`,
			FileName: "file.js",
			Output:   []string{`[...(a ?? b), 1]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(a && b).concat(1)`,
			FileName: "file.js",
			Output:   []string{`[...(a && b), 1]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(a = b).concat(1)`,
			FileName: "file.js",
			Output:   []string{`[...(a = b), 1]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(0, arr).concat(1)`,
			FileName: "file.js",
			Output:   []string{`[...(0, arr), 1]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(a || b).slice()`,
			FileName: "file.js",
			Output:   []string{`[...(a || b)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		// Parenthesized optional chain inside non-null assertion still has parens.
		{
			Code:     `(object?.array)!.slice()`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`[...(object?.array)!]`))},
		},
		// `Array.from` with invalid static array range lengths is still reported.
		{
			Code:     `Array.from(Array(-1).keys());`,
			FileName: "file.js",
			Output:   []string{`[...Array(-1).keys()];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(Array("3").keys());`,
			FileName: "file.js",
			Output:   []string{`[...Array("3").keys()];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(Array(obj.len).keys());`,
			FileName: "file.js",
			Output:   []string{`[...Array(obj.len).keys()];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		// Template literal is iterable for `Array.from`.
		{
			Code:     "Array.from(`abc`);",
			FileName: "file.js",
			Output:   []string{"[...`abc`];"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		// `for…of` inside switch case clause.
		{
			Code:     "switch (x) {\n\tcase 1:\n\t\tconst result = [];\n\t\tfor (const item of items) {\n\t\t\tresult.push(item);\n\t\t}\n}",
			FileName: "file.js",
			Output:   []string{"switch (x) {\n\tcase 1:\n\t\tconst result = [...items];\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		// Reference inside an arrow function nested in a hoisted function declaration
		// can execute during the loop, so it receives a suggestion.
		{
			Code:     `const result = []; for (const value of values()) { result.push(value); } function values() { return [(() => result.length)()]; }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread(`const result = [...values()]; function values() { return [(() => result.length)()]; }`)),
			},
		},
		// Reference inside a nested function declared inside a post-loop arrow
		// cannot execute during the loop, so it autofixes.
		{
			Code:     `const result = []; for (const value of values()) { result.push(value); } const later = () => { function inner() { return result.length; } return inner(); };`,
			FileName: "file.js",
			Output:   []string{`const result = [...values()]; const later = () => { function inner() { return result.length; } return inner(); };`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		// Object spread inside concat argument can invoke getters and mutate receiver.
		{
			Code:     `values.concat([{...extras}]);`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`[...values, {...extras}];`)),
			},
		},
		// Spread inside an uncalled arrow function does not run during `.concat()`.
		{
			Code:     `values.concat([() => [...extras]]);`,
			FileName: "file.js",
			Output:   []string{`[...values, () => [...extras]];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Escaped identifier must bypass SourceFileMayHaveAnyIdentifier pre-filter.
		{
			Code:     `array.\u0073lice()`,
			FileName: "file.js",
			Output:   []string{`[...array]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		// `Array.from` with non-zero numeric literal or hex zero on `slice`.
		{
			Code:     `array.slice(0x0)`,
			FileName: "file.js",
			Output:   []string{`[...array]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		// `concat` with outer parentheses around callee.
		{
			Code:     "bar();\n((foo).concat)(2)",
			FileName: "file.js",
			Output:   []string{"bar();\n([...(foo), 2])"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// `concat` with outer comments on parenthesized holey array literal must not lose comment.
		{
			Code:     `foo.concat((/* keep */ [,]))`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Class field initializer referencing the `for…of` destination can run during iteration.
		{
			Code:     "class Item { index = out.length; }\nconst out = [];\nfor (const x of [new Item().index]) out.push(x);",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread("class Item { index = out.length; }\nconst out = [...[new Item().index]];")),
			},
		},
		{
			Code:     "class Item { accessor index = out.length; }\nconst out = [];\nfor (const x of [new Item().index]) out.push(x);",
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread("class Item { accessor index = out.length; }\nconst out = [...[new Item().index]];")),
			},
		},
		// Post-loop class declaration cannot run during iteration and autofixes.
		{
			Code:     "const out = [];\nfor (const x of xs) out.push(x);\nclass Item { index = out.length; }",
			FileName: "file.js",
			Output:   []string{"const out = [...xs];\nclass Item { index = out.length; }"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		// Uncertain `.concat()` receivers with mutable member reads or unknown `Object.freeze` argument withhold edits.
		{
			Code:     `function append(xs) { return Object.freeze(xs).concat([1]); }`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "const getVal = () => externalObj.items;\ngetVal().concat(1);",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Statically known `Object.freeze` array literal receiver still autofixes.
		{
			Code:     `Object.freeze([1]).concat([2]);`,
			FileName: "file.js",
			Output:   []string{`[...Object.freeze([1]), 2];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Parenthesized `.entries()` and `.toArray()` match through outer parentheses,
		// including when the optional chain ends before the method call.
		{
			Code:     `const out = []; for (const [i, n] of ([4, 5].entries())) out[i] = n;`,
			FileName: "file.js",
			Output:   []string{`const out = [...[4, 5]];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const obj = {items: [1, 2]}; const out = []; for (const [i, n] of (obj?.items).entries()) out[i] = n;`,
			FileName: "file.js",
			Output:   []string{`const obj = {items: [1, 2]}; const out = [...(obj?.items)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `Array.from([...(it.toArray()), ...xs]);`,
			FileName: "file.js",
			Output:   []string{`[...(it.toArray()), ...xs];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `const obj = {it: [1].values()}; Array.from([...((obj?.it).toArray()), ...[2]]);`,
			FileName: "file.js",
			Output:   []string{`const obj = {it: [1].values()}; [...((obj?.it).toArray()), ...[2]];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		// Non-`const` identifier computed keys withhold unsafe `concat()` edits on both receiver and arguments.
		{
			Code:     "function label(prefix) {\n\tlet i = 0;\n\treturn [prefix, 'id-'][i].concat(1);\n}",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "function label(prefix) {\n\tvar i = 0;\n\treturn [prefix, 'id-'][i].concat(1);\n}",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "let key = 'items';\nconst out = [1].concat({items: [,]}[key]);",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					"let key = 'items';\nconst out = [1, ...{items: [,]}[key]];",
					"let key = 'items';\nconst out = [1, {items: [,]}[key]];",
					"let key = 'items';\nconst out = [1, ...(Array.isArray({items: [,]}[key]) ? {items: [,]}[key] : [{items: [,]}[key]])];",
					"",
				)...),
			},
		},
		{
			Code:     "var key = 'items';\nconst out = [1].concat({items: [,]}[key]);",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					"var key = 'items';\nconst out = [1, ...{items: [,]}[key]];",
					"var key = 'items';\nconst out = [1, {items: [,]}[key]];",
					"var key = 'items';\nconst out = [1, ...(Array.isArray({items: [,]}[key]) ? {items: [,]}[key] : [{items: [,]}[key]])];",
					"",
				)...),
			},
		},
		{
			Code:     "const key = 'items';\nconst out = [1].concat({items: [2]}[key]);",
			FileName: "file.js",
			Output:   []string{"const key = 'items';\nconst out = [1, ...{items: [2]}[key]];"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Typed TS knows `[x]` is not a number, so `Array([x]).keys()` is not a range.
		{
			Code:     `function range(x: unknown) { return Array.from(Array([x]).keys()); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-from", msgArrayFrom, suggestSpread(`function range(x: unknown) { return [...Array([x]).keys()]; }`)),
			},
		},
		// Checked JS without JSDoc non-array type still autofixes ordinary calls.
		{
			Code:     "// @ts-check\nfunction copy(xs) { return xs.slice(); }",
			FileName: "file.js",
			Output:   []string{"// @ts-check\nfunction copy(xs) { return [...xs]; }"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
	}

	t.Run("default", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r, valid, invalid)
	})

	// Syntax-only JS cases (no TypeChecker) verify untyped fallbacks.
	t.Run("syntax-only", func(t *testing.T) {
		syntaxOnly := prefer_spread.PreferSpreadRule
		baseRun := syntaxOnly.Run
		syntaxOnly.Run = func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			ctx.TypeChecker = nil
			return baseRun(ctx, options)
		}
		rule_tester.RunRuleTester(
			fixtures.GetRootDir(),
			"tsconfig.json",
			t,
			&syntaxOnly,
			[]rule_tester.ValidTestCase{
				// Unevaluated non-static array literal in untyped JS is skipped as a potential range.
				jsValid(`function range(x) { return Array.from(Array([x]).keys()); }`),
			},
			[]rule_tester.InvalidTestCase{
				// Without a TypeChecker, JS JSDoc cast comments are not treated as TS annotations.
				{
					Code:     `/** @type {string} */ (foo).concat(1)`,
					FileName: "file.js",
					Output:   []string{`/** @type {string} */ [...(foo), 1]`},
					Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
				},
				// Without a TypeChecker, arrow-wrapped mutable member read reports without autofix.
				{
					Code:     "const user = {name: 'Ada'};\nconst getName = () => user.name;\ngetName().concat(1);",
					FileName: "file.js",
					Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
				},
			},
		)
	})
}

func TestPreferSpreadEditDemand(t *testing.T) {
	r := prefer_spread.PreferSpreadRule
	cases := []struct {
		name          string
		fileName      string
		code          string
		expectAutofix bool
		expectSuggest bool
	}{
		{
			name:          "array-from-js-autofix",
			fileName:      "demand-from.js",
			code:          `Array.from(set);`,
			expectAutofix: true,
		},
		{
			name:          "array-from-ts-suggestion",
			fileName:      "demand-from.ts",
			code:          `use(Array.from(set));`,
			expectSuggest: true,
		},
		{
			name:          "array-slice-js-autofix",
			fileName:      "demand-slice.js",
			code:          `array.slice();`,
			expectAutofix: true,
		},
		{
			name:          "array-slice-ts-autofix",
			fileName:      "demand-slice-auto.ts",
			code:          `declare const array: string[]; const copy = array.slice();`,
			expectAutofix: true,
		},
		{
			name:          "array-slice-ts-suggestion",
			fileName:      "demand-slice-suggest.ts",
			code:          `declare const array: string[]; use(array.slice());`,
			expectSuggest: true,
		},
		{
			name:          "array-concat-js-autofix",
			fileName:      "demand-concat-auto.js",
			code:          `[1].concat(2);`,
			expectAutofix: true,
		},
		{
			name:          "array-concat-js-suggestions",
			fileName:      "demand-concat-suggest.js",
			code:          `foo.concat(bar);`,
			expectSuggest: true,
		},
		{
			name:          "for-of-autofix",
			fileName:      "demand-for-of-auto.js",
			code:          `const result = []; for (const item of items) { result.push(item); }`,
			expectAutofix: true,
		},
		{
			name:          "for-of-suggestion",
			fileName:      "demand-for-of-suggest.js",
			code:          `function values() { return [result.length]; } const result = []; for (const item of values()) { result.push(item); }`,
			expectSuggest: true,
		},
		{
			name:     "comment-suppressed-no-edits",
			fileName: "demand-comment.js",
			code:     `array.slice(/* keep */);`,
		},
	}

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			program, file, err := helper.CreateTestProgram(tc.code, tc.fileName, "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			for _, demand := range []rule.EditDemand{
				rule.EditDemandNone,
				rule.EditDemandAutofix,
				rule.EditDemandSuggestion,
				rule.EditDemandAll,
			} {
				var diagnostics []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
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
