package prefer_includes_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_includes"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferIncludesExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Optional chains on indexOf/lastIndexOf can short-circuit to undefined.
		{Code: `foo?.indexOf('a') !== -1;`, FileName: "case.js"},
		{Code: `foo.indexOf?.('a') !== -1;`, FileName: "case.js"},
		{Code: `foo?.bar.indexOf('a') !== -1;`, FileName: "case.js"},
		{Code: `foo()?.lastIndexOf('a') === -1;`, FileName: "case.js"},
		{Code: `foo?.indexOf('a') < 0;`, FileName: "case.js"},
		// Computed lookups and private methods are not dot-property indexOf/lastIndexOf/some calls.
		{Code: `values[indexOf](x) !== -1;`, FileName: "case.js"},
		{Code: `values['indexOf'](x) !== -1;`, FileName: "case.js"},
		{Code: `class List { #indexOf(x) { return -1; } #some(cb) { return false; } f(x) { return this.#indexOf(x) !== -1 || this.#some(v => v === x); } }`, FileName: "case.js"},
		// Optional calls and parenthesized optional-chain callees on some.
		{Code: `values.some?.(x => x === needle);`, FileName: "case.js"},
		{Code: `(values?.some)(x => x === needle);`, FileName: "case.js"},
		// Non-plain parameters / TS assertions on LHS or RHS or callback.
		{Code: `values.some((x = fallback) => x === needle);`, FileName: "case.js"},
		{Code: `values.some((...x) => x === needle);`, FileName: "case.js"},
		{Code: `values.some(x => { return x === needle; unreachable(); });`, FileName: "case.js"},
		{Code: `values.some((x => x === needle) as any); values.some!(x => x === needle);`, FileName: "case.ts"},
		{Code: `values.some(x => (x as number) === needle);`, FileName: "case.ts"},
		{Code: `values.some(x => x === ({x}));`, FileName: "case.js"},
		{Code: `(values.indexOf(x) as number) !== -1; values.indexOf(x)! !== -1;`, FileName: "case.ts"},
		{Code: `values.indexOf(x) >= -0; values.indexOf(x) >= 0n; values.indexOf(x) !== -1n; values.indexOf(x) !== +1;`, FileName: "case.js"},
		// Sparse arrays with potentially-undefined search values.
		{Code: `[, 1].some(x => x === undefined);`, FileName: "case.js"},
		{Code: `[, 1].indexOf(undefined) !== -1;`, FileName: "case.js"},
		{Code: `[, 1].indexOf() !== -1;`, FileName: "case.js"},
		{Code: `const values = [, 1]; const alias = values; values.some(x => x === undefined); alias.lastIndexOf(undefined) === -1;`, FileName: "case.js"},
		{Code: `new Array(2).some(x => x === undefined); const values = Array(2); values.indexOf(undefined) !== -1;`, FileName: "case.js"},
		{Code: `function hasMissing(n: number) { return new Array(n).some(x => x === undefined); }`, FileName: "case.ts"},
		// Callback-scoped bindings that would change if extracted out of `.some()`.
		{Code: `values.some(function (x) { return x === new.target; });`, FileName: "case.js"},
		{Code: `values.some(function (x) { return x === (() => this.value)(); });`, FileName: "case.js"},
		{Code: `values.some(function (x) { return x === (() => arguments[0])(); });`, FileName: "case.js"},
		{Code: `declare const values: unknown[], needle: unknown; values.some(<T,>(x: T) => x === (needle as T));`, FileName: "case.tsx"},
		{Code: `declare const values: unknown[], needle: unknown; values.some(x => x === (needle as typeof x));`, FileName: "case.ts"},
		// Shadowed Boolean in boolean predicate.
		{Code: `const Boolean = (v: boolean) => !v; const flags: boolean[] = [true, false]; flags.some(v => Boolean(v));`, FileName: "case.ts"},
		{Code: `const flags: boolean[] = [true, false]; flags.some(Boolean => Boolean(Boolean));`, FileName: "case.ts"},
		{Code: `const flags: boolean[] = [true, false]; flags.some(v => Boolean?.(v));`, FileName: "case.ts"},
		{Code: `const flags: boolean[] = [true, false]; flags.some(v => (v as boolean));`, FileName: "case.ts"},
		// RegExp via conditional / logical / comma / JSDoc / shadowed RegExp.
		{Code: `const p = cond ? /a/ : new RegExp("b"); value.indexOf(p) !== -1;`, FileName: "case.js"},
		{Code: `/** @param {RegExp} p */ function f(s, p) { return s.indexOf(p) !== -1; }`, FileName: "case.js"},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Parenthesized optional chain terminates optionality before `.indexOf()`.
		indexInvalid("case.js", `(foo?.bar).indexOf('x') !== -1;`, "indexOf", `(foo?.bar).includes('x');`),
		// Numeric literal variants and `-0` preserved as fromIndex.
		indexInvalid("case.js", `arr.indexOf(x) !== -1.0;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x) !== -0x1;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x) >= 0.0;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x, 0x0) !== -1;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x, -0) !== -1;`, "indexOf", `arr.includes(x, -0);`),
		indexInvalid("case.ts", `arr.indexOf(x, (0 as number)) !== -1;`, "indexOf", `arr.includes(x, 0 as number);`),
		// Negated object-derived receiver prefix & arrow body.
		indexInvalid("case.js", `({array: [1]}.array.indexOf(1)) < 0;`, "indexOf", `!{array: [1]}.array.includes(1);`),
		indexInvalid("case.js", `const fn = () => ({array: [1]}.array.indexOf(1)) >= 0;`, "indexOf", `const fn = () => ({array: [1]}.array).includes(1);`),
		indexInvalid("case.js", `function f() {return(array.indexOf(value)) === -1;}`, "indexOf", `function f() {return !array.includes(value);}`),
		indexInvalid("case.ts", `(array.indexOf(value) < 0 as any).toString();`, "indexOf", `(!array.includes(value) as any).toString();`),
		indexInvalid("case.ts", `array.indexOf(value) < (0)as boolean;`, "indexOf", `!array.includes(value) as boolean;`),
		indexInvalid("case.ts", `(array.indexOf(value) !== -1)as boolean;`, "indexOf", `(array.includes(value)) as boolean;`),
		// Shadowed RegExp constructor is not known RegExp.
		indexInvalid("case.js", `function f(RegExp) { return value.indexOf(RegExp("a")) !== -1; }`, "indexOf", `function f(RegExp) { return value.includes(RegExp("a")); }`),
		// Sparse array searching for non-undefined / dense Array(0) / single string arg.
		indexInvalid("case.js", `[, 1].indexOf(1) !== -1;`, "indexOf", `[, 1].includes(1);`),
		someInvalid("case.js", `[, 1].some(x => x === 1);`, `[, 1].includes(1);`, ""),
		someInvalid("case.js", `Array(0).some(x => x === undefined);`, `Array(0).includes(undefined);`, ""),
		indexInvalid("case.js", `new Array("x").indexOf(undefined) !== -1;`, "indexOf", `new Array("x").includes(undefined);`),
		// Non-ASCII UTF-16 positions & parenthesized value in `.some()`.
		someInvalid("case.js", `const label = '🧪'; values.some((x) => ((x) === ((label))));`, `const label = '🧪'; values.includes((label));`, ""),
		indexInvalid("case.js", `const label = '🧪'; values.indexOf(label) !== -1;`, "indexOf", `const label = '🧪'; values.includes(label);`),
		// Nested optional member chain and JSX.
		someInvalid("case.js", `values?.items.some(x => x === needle);`, `values?.items.includes(needle);`, ""),
		someInvalid("case.jsx", `<List has={values.some(x => x === needle)} />;`, `<List has={values.includes(needle)} />;`, ""),
		// Proven getter in `.some()` gets a suggestion instead of autofix.
		someInvalid("case.ts", `let reads = 0; const target = { get value() { return ++reads; } }; [0, 2].some(x => x === target.value);`,
			"", `let reads = 0; const target = { get value() { return ++reads; } }; [0, 2].includes(target.value);`),
		// Tagged template and side-effecting template interpolation in `.some()` get suggestions.
		someInvalid("case.js", "values.some(x => x === makeValue`ready`);", "", "values.includes(makeValue`ready`);"),
		someInvalid("case.js", "values.some(x => x === `${getTag()}`);", "", "values.includes(`${getTag()}`);"),
		// JSDoc casts on callback or comparison -> report without edit.
		someInvalid("case.js", `const values = ["foo"]; const needle = "foo"; values.some((/** @type {(x: string) => boolean} */ (x => x === needle)));`, "", ""),
		someInvalid("case.js", `values.some(x => (/** @type {boolean} */ (x === needle)));`, "", ""),
		someInvalid("case.js", `const values = ["foo"]; const needle = "foo"; values.some(/** @this {{name: string}} */ function (x) { return x === needle; });`,
			`const values = ["foo"]; const needle = "foo"; values.includes(/** @this {{name: string}} */ needle);`, ""),
		// Unused callback type parameter is safe to remove.
		someInvalid("case.ts", `declare const values: unknown[], needle: unknown; values.some(<T>(x: T) => x === needle);`,
			`declare const values: unknown[], needle: unknown; values.includes(needle);`, ""),
		// Parameter named Boolean with identity return is still a boolean predicate.
		someInvalid("case.ts", `const flags: boolean[] = [true, false]; flags.some(Boolean => Boolean);`,
			`const flags: boolean[] = [true, false]; flags.includes(true);`, ""),
		// Comments around callback outside its span are preserved.
		someInvalid("case.js", `values.some(/* before */ x => x === needle /* after */);`,
			`values.includes(/* before */ needle /* after */);`, ""),
		// Unicode escape in method identifier still triggers the rule (pre-filter soundness).
		{
			FileName: "case.js",
			Code:     `arr.ind\u0065xOf('a') !== -1;`,
			Output:   []string{`arr.includes('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "prefer-includes",
				Message:   "Use `.includes()`, rather than `.indexOf()`, when checking for existence.",
				Line:      1,
				Column:    5,
				EndLine:   1,
				EndColumn: 17,
			}},
		},
		{
			FileName: "case.js",
			Code:     `arr.s\u006fme(x => x === 'a');`,
			Output:   []string{`arr.includes('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "prefer-includes-over-some/error",
				Message:   "Use `.includes()` instead of `.some()` when checking value existence.",
				Line:      1,
				Column:    5,
				EndLine:   1,
				EndColumn: 14,
			}},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_includes.PreferIncludesRule, valid, invalid)
}

func TestPreferIncludesEditDemand(t *testing.T) {
	const code = "declare const values: string[], flags: boolean[];\n" +
		"declare function next(): string;\n" +
		"values.indexOf('a') !== -1;\n" +
		"values.some(x => x === 'a');\n" +
		"values.some(x => x === next());\n" +
		"flags.some(flag => flag);\n" +
		"values.some(x => x === /* keep */ next());\n" +
		"values.indexOf(/* keep */ 'a') !== -1;\n"

	tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	file := sf.FileName().AsString()
	prog := program.NewFromCompiler(tsProgram)
	target := prefer_includes.PreferIncludesRule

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
		if len(diagnostics) != 6 {
			t.Fatalf("demand %d: got %d diagnostics, want 6", demand, len(diagnostics))
		}
		if demand == rule.EditDemandAll {
			all = diagnostics
		}
		for i, d := range diagnostics {
			if d.Range != all[i].Range || !reflect.DeepEqual(d.Message, all[i].Message) {
				t.Errorf("demand %d changed diagnostic %d", demand, i)
			}
			// Diagnostics 0 (indexOf), 1 (some fix), 3 (boolean predicate) have autofixes.
			wantFix := (i == 0 || i == 1 || i == 3) && demand&rule.EditDemandAutofix != 0
			if (d.FixesPtr != nil && len(*d.FixesPtr) > 0) != wantFix || (wantFix && !reflect.DeepEqual(d.FixesPtr, all[i].FixesPtr)) {
				t.Errorf("demand %d: unexpected fixes for diagnostic %d: %+v", demand, i, d.FixesPtr)
			}
			// Diagnostic 2 (some with side effect) has a suggestion.
			wantSuggestion := i == 2 && demand&rule.EditDemandSuggestion != 0
			if (d.Suggestions != nil && len(*d.Suggestions) > 0) != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
		}
	}
}
