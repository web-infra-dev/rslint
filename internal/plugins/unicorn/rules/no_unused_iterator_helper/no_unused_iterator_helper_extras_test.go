package no_unused_iterator_helper_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_unused_iterator_helper"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoUnusedIteratorHelperExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &no_unused_iterator_helper.NoUnusedIteratorHelperRule, []rule_tester.ValidTestCase{
		// Parenthesized optional chain callee breaks direct method call matching.
		validCase(`(items.values()?.map)(transform);`, "case.js"),
		validCase(`(items?.values().map)(transform);`, "case.js"),
		// Private method `#map` is not a public iterator helper.
		validCase(`class Box { #map(fn) { return fn; } run() { this.#map(transform); } }`, "case.js"),
		// Consumed after TypeScript assertion / non-null / optional chain.
		validCase(`items.values()?.map(transform)!.toArray();`, "case.ts"),
		validCase(`(items.values().map(transform) as Iterator<number>).toArray();`, "case.ts"),
		validCase(`const kept = items.values().map(transform) as Iterator<number>;`, "case.ts"),
		validCase(`const kept = await items.values().map(transform);`, "case.js"),
		// Non-discard expression positions.
		validCase(`export default items.values().map(transform);`, "case.js"),
		validCase(`function run() { throw items.values().map(transform); }`, "case.js"),
		validCase(`switch (x) { case items.values().map(transform): break; }`, "case.js"),
		validCase(`for (const it = items.values().map(transform); condition;) {}`, "case.js"),
		validCase(`for (; await items.values().map(transform);) {}`, "case.js"),
		validCase(`for (items.values().map(transform), other(); condition;) {}`, "case.js"),
		validCase(`class Sub extends items.values().map(transform) {}`, "case.ts"),
		validCase(`@items.values().map(transform) class Decorated {}`, "case.ts"),
		validCase(`const view = <div>{items.values().map(transform)}</div>;`, "case.jsx"),
		// Optional generator call and optional globalThis.Iterator.
		validCase(`function* generate() { yield 1; } generate?.().map(transform);`, "case.js"),
		validCase(`globalThis?.Iterator.from(items).map(transform);`, "case.js"),
		validCase(`const globalThis = { Iterator }; globalThis.Iterator.from(items).map(transform);`, "case.js"),
		// Spread argument in matchAll disqualifies iterator method match.
		validCase(`text.matchAll(...args).map(transform);`, "case.js"),
		// `using` binding is not a `const` binding when receiver type is unknown.
		validCase(`using it = items.values(); it.map(transform);`, "case.ts"),
		// Global `Iterator` unavailable before ES2025 or explicitly disabled.
		{
			Code:            `Iterator.from(items).map(transform);`,
			FileName:        "case.js",
			LanguageOptions: rule.LanguageOptions{SourceType: "module", ECMAVersion: 2024},
		},
		{
			Code:            `Iterator.from(items).map(transform);`,
			FileName:        "case.js",
			LanguageOptions: moduleLanguageOptions,
			Globals:         map[string]any{"Iterator": "off"},
		},
		// JS files in a TypeScript project rely on source/JSDoc evidence, not inferred TS types.
		validCase(`const iterator = "value"[Symbol.iterator](); iterator.map(value => value);`, "case.js"),
		// Non-iterator class / custom shadowed Iterator in nested block.
		validCase(`function run() { type Iterator<T> = T[]; return (x: Iterator<number>) => { x.map(transform); }; }`, "case.ts"),
		// Instantiation expression as callee does not match a direct dot call.
		validCase(`(items.values().map<number>)(transform);`, "case.ts"),
		// Uncalled generator function expression is a function, not an iterator.
		validCase(`(function* () { yield 1; }).map(transform);`, "case.js"),
		// Without `import`/`export` or `moduleDetection: "force"`, top-level
		// `await (...)` parses as a call expression to `await`, not an `await` expression.
		validCase(`await (items.values().map(transform) as Iterator<number>);`, "case.ts"),
		// No helper identifier present exercises the source pre-filter.
		validCase(`items.values().toArray();`, "case.js"),
	}, []rule_tester.InvalidTestCase{
		// Parenthesized non-optional callee and parenthesized optional receiver.
		suggestForEachCase(`(items.values().map)(transform);`, "case.js"),
		suggestForEachCase(`(items?.values()).map(transform);`, "case.js"),
		// Statement positions and nested wrappers.
		suggestForEachCase(`if (condition) items.values().map(transform);`, "case.js"),
		suggestForEachCase(`const fn = () => { items.values().map(transform); };`, "case.js"),
		suggestForEachCase(`label: items.values().map(transform);`, "case.js"),
		suggestForEachCase(`class C { static { items.values().map(transform); } }`, "case.js"),
		suggestForEachCase(`void await items.values().map(transform);`, "case.js"),
		suggestForEachCase(`await (void items.values().map(transform));`, "case.js"),
		suggestForEachCase(`await await items.values().map(transform);`, "case.js"),
		suggestForEachCase(`void (void items.values().map(transform));`, "case.js"),
		suggestForEachCase(`for (await items.values().map(transform); condition;) {}`, "case.js"),
		// Outer TS assertion outside `void` does not affect the inner `.map()` result type.
		suggestForEachCase(`(void items.values().map(transform)) as undefined;`, "case.ts"),
		// TS assertion on argument does not affect `.map()` result type.
		suggestForEachCase(`items.values().map(transform as (x: number) => number);`, "case.ts"),
		// Optional chain + non-null assertion suppresses `.forEach()` suggestion.
		reportOnlyCase(`items.values()?.map(transform)!;`, "case.ts", "map"),
		reportOnlyCase(`((items.values().map(transform))!);`, "case.ts", "map"),
		reportOnlyCase(`items.values().map(transform) as const;`, "case.ts", "map"),
		reportOnlyCase(`(items.values().map(transform))<number>;`, "case.ts", "map"),
		reportOnlyCase(`for (items.values().map(transform) as Iterator<number>; condition;) {}`, "case.ts", "map"),
		reportOnlyCase(`async function run() { await (items.values().map(transform) as Iterator<number>); }`, "case.ts", "map"),
		reportOnlyCase(`export {}; await (items.values().map(transform) as Iterator<number>);`, "case.ts", "map"),
		reportOnlyCase(`export {}; void await (items.values().map(transform) as Iterator<number>);`, "case.ts", "map"),
		// Optional member on `globalThis.Iterator?.from(...)`.
		suggestForEachCase(`globalThis.Iterator?.from(items).map(transform);`, "case.js"),
		// JSDoc casts in JavaScript remain transparent and preserve the `.forEach()` suggestion.
		suggestForEachCase(`/** @type {Iterator<number>} */ (items.values().map(transform));`, "case.js"),
		suggestForEachCase(`/** @satisfies {Iterator<number>} */ (items.values().map(transform));`, "case.js"),
		// JSDoc parameter annotation recognizes iterators in JavaScript.
		suggestForEachCase(`/** @param {Iterator<number>} iterator */ function run(iterator) { iterator.map(transform); }`, "case.js"),
		// Block-scoped `type Iterator` in a sibling function does not shadow global `Iterator` elsewhere.
		suggestForEachCase(`function f() { type Iterator<T> = T[]; return (x: Iterator<number>) => x; } function g(y: Iterator<number>) { y.map(transform); }`, "case.ts"),
		// Direct call to an anonymous synchronous generator expression.
		suggestForEachCase(`(function* () { yield 1; })().map(transform);`, "case.js"),
		// Subclass extending the global built-in `Iterator` class is recognized in TypeScript.
		suggestForEachCase(`class CustomIterator extends Iterator<number> { next(): IteratorResult<number> { return { done: true, value: undefined }; } } new CustomIterator().map(transform);`, "case.ts"),
		// Typed `using` declaration inferred as ArrayIterator by the TypeScript checker.
		suggestForEachCase(`declare const list: number[]; { using it = list.values(); it.map(transform); }`, "case.ts"),
		// Unicode-escaped method name bypasses the identifier pre-filter and replaces the raw token cleanly.
		{
			Code:            `items.values().m\u0061p(transform);`,
			FileName:        "case.js",
			LanguageOptions: moduleLanguageOptions,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageID,
				Message:   expectedMessage("map"),
				Line:      1,
				Column:    16,
				EndLine:   1,
				EndColumn: 24,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: suggestionMessageID,
					Output:    `items.values().forEach(transform);`,
				}},
			}},
		},
		// UTF-16 coordinates after a surrogate-pair character (`🦄` = 2 UTF-16 code units).
		{
			Code:            `const icon = "🦄"; items.values().map(transform);`,
			FileName:        "case.js",
			LanguageOptions: moduleLanguageOptions,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: messageID,
				Message:   expectedMessage("map"),
				Line:      1,
				Column:    35,
				EndLine:   1,
				EndColumn: 38,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: suggestionMessageID,
					Output:    `const icon = "🦄"; items.values().forEach(transform);`,
				}},
			}},
		},
		// Diagnostic ordering across `for` initializer, condition (`void`), incrementor, and body.
		{
			Code:            `for (items.values().map(a); void items.values().map(b); items.values().drop(1)) { items.values().take(2); }`,
			FileName:        "case.js",
			LanguageOptions: moduleLanguageOptions,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: messageID,
					Message:   expectedMessage("map"),
					Line:      1,
					Column:    21,
					EndLine:   1,
					EndColumn: 24,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: suggestionMessageID,
						Output:    `for (items.values().forEach(a); void items.values().map(b); items.values().drop(1)) { items.values().take(2); }`,
					}},
				},
				{
					MessageId: messageID,
					Message:   expectedMessage("map"),
					Line:      1,
					Column:    49,
					EndLine:   1,
					EndColumn: 52,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: suggestionMessageID,
						Output:    `for (items.values().map(a); void items.values().forEach(b); items.values().drop(1)) { items.values().take(2); }`,
					}},
				},
				{
					MessageId: messageID,
					Message:   expectedMessage("drop"),
					Line:      1,
					Column:    72,
					EndLine:   1,
					EndColumn: 76,
				},
				{
					MessageId: messageID,
					Message:   expectedMessage("take"),
					Line:      1,
					Column:    98,
					EndLine:   1,
					EndColumn: 102,
				},
			},
		},
	})
}

func TestNoUnusedIteratorHelperSourceTypesWithoutChecker(t *testing.T) {
	testRule := no_unused_iterator_helper.NoUnusedIteratorHelperRule
	testRule.Run = func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		ctx.TypeChecker = nil
		return no_unused_iterator_helper.NoUnusedIteratorHelperRule.Run(ctx, options)
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule, []rule_tester.ValidTestCase{
		validCase(`declare const source: IteratorObject<number>;
const alias: any = source;
const array: number[] = alias;
array.map(transform);`, "case.ts"),
		validCase(`declare const source: IteratorObject<number>;
let alias: any = source;
alias = [];
alias.map(transform);`, "case.ts"),
	}, []rule_tester.InvalidTestCase{
		suggestForEachCase(`declare const source: IteratorObject<number>;
const alias: any = source;
alias.map(transform);`, "case.ts"),
		suggestForEachCase(`declare const source: IteratorObject<number>;
const alias: unknown = source;
(alias as any).map(transform);`, "case.ts"),
	})
}

func TestNoUnusedIteratorHelperEditDemand(t *testing.T) {
	const code = "items.values().map(transform);\n" +
		"items.values().filter(predicate);\n" +
		"void items.values().map(transform);\n" +
		"items.values().map(transform, extra);\n" +
		"items.values().map(transform) as Iterator<number>;\n"

	const jsCode = "items.values().map(transform);\n" +
		"items.values().filter(predicate);\n" +
		"void items.values().map(transform);\n" +
		"items.values().map(transform, extra);\n" +
		"items.values().map(...callbacks);\n"

	wantSuggestions := map[int]bool{0: true, 2: true}

	t.Run("typed", func(t *testing.T) {
		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), 5, wantSuggestions)
	})

	t.Run("source-only", func(t *testing.T) {
		root := fixtures.GetRootDir()
		file := tspath.ResolvePath(root.Dir, "edit-demand.js")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: jsCode})
		prog, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(root.Dir, fs),
			RootFileNames:   []string{file},
			CompilerOptions: program.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, prog, file, 5, wantSuggestions)
	})
}

func assertEditDemand(t *testing.T, prog *program.Program, file string, wantCount int, suggestionIndices map[int]bool) {
	t.Helper()
	target := no_unused_iterator_helper.NoUnusedIteratorHelperRule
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
			if d.FixesPtr != nil && len(*d.FixesPtr) > 0 {
				t.Errorf("demand %d: unexpected autofix for diagnostic %d: %+v", demand, i, d.FixesPtr)
			}
			wantSuggestion := suggestionIndices[i] && demand&rule.EditDemandSuggestion != 0
			hasSuggestion := d.Suggestions != nil && len(*d.Suggestions) > 0
			if hasSuggestion != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
			if wantSuggestion {
				sug := (*d.Suggestions)[0]
				if sug.Message.Id != suggestionMessageID || sug.Message.Description != "Use `.forEach()` to run the callback." {
					t.Errorf("demand %d: unexpected suggestion metadata for diagnostic %d: %+v", demand, i, sug.Message)
				}
			}
		}
	}
}

func TestNoUnusedIteratorHelperSchemaRejectsOptions(t *testing.T) {
	if err := ruleschema.Validate(no_unused_iterator_helper.NoUnusedIteratorHelperRule.Schema, []any{map[string]any{}}); err == nil {
		t.Fatal("expected schema to reject options")
	}
}
