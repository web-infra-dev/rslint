package no_restricted_syntax

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// Regression expectations were checked against ESLint 10.10.0, esquery 1.7.0,
// and @typescript-eslint/parser 8.69.0. These cases exercise the tsgo facade.
func TestNoRestrictedSyntaxValuesRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRestrictedSyntaxRule,
		[]rule_tester.ValidTestCase{
			{
				// bigint regex
				Code:    "const n = 1n;",
				Options: []any{"Literal[value=/^1$/]"},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value=type(string)]"},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value=/^1$/]"},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value>\"1.5\"]"},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value<\"Infinity\"]"},
			},
			{
				// private name
				Code:    "class C { #x = 1; m(){ return this.#x; } }",
				Options: []any{"PrivateIdentifier[name=\"#x\"]"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				// bigint type
				Code:    "const n = 1n;",
				Options: []any{"Literal[value=type(bigint)]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 11, EndLine: 1, EndColumn: 13},
				},
			},
			{
				// number coercion
				Code:    "const x = [1e21, 1e-7, 1e-6, 1e20, 1e999];",
				Options: []any{"Literal[value=\"1e+21\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 16},
				},
			},
			{
				// number coercion
				Code:    "const x = [1e21, 1e-7, 1e-6, 1e20, 1e999];",
				Options: []any{"Literal[value=\"1e-7\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 18, EndLine: 1, EndColumn: 22},
				},
			},
			{
				// number coercion
				Code:    "const x = [1e21, 1e-7, 1e-6, 1e20, 1e999];",
				Options: []any{"Literal[value=\"0.000001\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 24, EndLine: 1, EndColumn: 28},
				},
			},
			{
				// number coercion
				Code:    "const x = [1e21, 1e-7, 1e-6, 1e20, 1e999];",
				Options: []any{"Literal[value=\"100000000000000000000\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 30, EndLine: 1, EndColumn: 34},
				},
			},
			{
				// number coercion
				Code:    "const x = [1e21, 1e-7, 1e-6, 1e20, 1e999];",
				Options: []any{"Literal[value=\"Infinity\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 36, EndLine: 1, EndColumn: 41},
				},
			},
			{
				// string coercion
				Code:    "const x = [\"0x100000000000000000000\", \"NaN\", \"\u0085\", \"😀\", \"\\uD800\", \"Infinity\", \"inf\"];",
				Options: []any{"Literal[value>0]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 37},
					{MessageId: "restrictedSyntax", Line: 1, Column: 67, EndLine: 1, EndColumn: 77},
				},
			},
			{
				// string coercion
				Code:    "const x = [\"0x100000000000000000000\", \"NaN\", \"\u0085\", \"😀\", \"\\uD800\", \"Infinity\", \"inf\"];",
				Options: []any{"Literal[value.length=2]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 51, EndLine: 1, EndColumn: 55},
				},
			},
			{
				// string coercion
				Code:    "const x = [\"0x100000000000000000000\", \"NaN\", \"\u0085\", \"😀\", \"\\uD800\", \"Infinity\", \"inf\"];",
				Options: []any{"Literal[value.length=1]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 46, EndLine: 1, EndColumn: 49},
					{MessageId: "restrictedSyntax", Line: 1, Column: 57, EndLine: 1, EndColumn: 65},
				},
			},
			{
				// string coercion
				Code:    "const x = [\"0x100000000000000000000\", \"NaN\", \"\u0085\", \"😀\", \"\\uD800\", \"Infinity\", \"inf\"];",
				Options: []any{"Literal[value<\"�\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 37},
					{MessageId: "restrictedSyntax", Line: 1, Column: 39, EndLine: 1, EndColumn: 44},
					{MessageId: "restrictedSyntax", Line: 1, Column: 46, EndLine: 1, EndColumn: 49},
					{MessageId: "restrictedSyntax", Line: 1, Column: 51, EndLine: 1, EndColumn: 55},
					{MessageId: "restrictedSyntax", Line: 1, Column: 57, EndLine: 1, EndColumn: 65},
					{MessageId: "restrictedSyntax", Line: 1, Column: 67, EndLine: 1, EndColumn: 77},
					{MessageId: "restrictedSyntax", Line: 1, Column: 79, EndLine: 1, EndColumn: 84},
				},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value=type(bigint)]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 14},
					{MessageId: "restrictedSyntax", Line: 1, Column: 15, EndLine: 1, EndColumn: 32},
					{MessageId: "restrictedSyntax", Line: 1, Column: 33, EndLine: 1, EndColumn: 38},
					{MessageId: "restrictedSyntax", Line: 1, Column: 40, EndLine: 1, EndColumn: 82},
				},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value!=/^1$/]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 15, EndLine: 1, EndColumn: 32},
					{MessageId: "restrictedSyntax", Line: 1, Column: 33, EndLine: 1, EndColumn: 38},
					{MessageId: "restrictedSyntax", Line: 1, Column: 40, EndLine: 1, EndColumn: 82},
				},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value>9007199254740992]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 15, EndLine: 1, EndColumn: 32},
					{MessageId: "restrictedSyntax", Line: 1, Column: 40, EndLine: 1, EndColumn: 82},
				},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value<\"9007199254740994\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 14},
					{MessageId: "restrictedSyntax", Line: 1, Column: 15, EndLine: 1, EndColumn: 32},
					{MessageId: "restrictedSyntax", Line: 1, Column: 33, EndLine: 1, EndColumn: 38},
				},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value<9999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 14},
					{MessageId: "restrictedSyntax", Line: 1, Column: 15, EndLine: 1, EndColumn: 32},
					{MessageId: "restrictedSyntax", Line: 1, Column: 33, EndLine: 1, EndColumn: 38},
					{MessageId: "restrictedSyntax", Line: 1, Column: 40, EndLine: 1, EndColumn: 82},
				},
			},
			{
				// bigint
				Code:    "const x = [1n,9007199254740993n,0xFFn, 10000000000000000000000000000000000000000n];",
				Options: []any{"Literal[value>\"0xFE\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 15, EndLine: 1, EndColumn: 32},
					{MessageId: "restrictedSyntax", Line: 1, Column: 33, EndLine: 1, EndColumn: 38},
					{MessageId: "restrictedSyntax", Line: 1, Column: 40, EndLine: 1, EndColumn: 82},
				},
			},
			{
				// private name
				Code:    "class C { #x = 1; m(){ return this.#x; } }",
				Options: []any{"PrivateIdentifier[name=\"x\"]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 11, EndLine: 1, EndColumn: 13},
					{MessageId: "restrictedSyntax", Line: 1, Column: 36, EndLine: 1, EndColumn: 38},
				},
			},
			{
				// private name
				Code:    "class C { #x = 1; m(){ return this.#x; } }",
				Options: []any{"PrivateIdentifier[name=/^x$/]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 11, EndLine: 1, EndColumn: 13},
					{MessageId: "restrictedSyntax", Line: 1, Column: 36, EndLine: 1, EndColumn: 38},
				},
			},
		})
}

// Expectations checked against ESLint 10.14.0 and @typescript-eslint/parser 8.65.0.
func TestNoRestrictedSyntaxConstEnumAttribute(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRestrictedSyntaxRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    "enum E { A }",
				Options: []any{"TSEnumDeclaration[const=true]"},
			},
			{
				Code:    "declare enum E { A }",
				Options: []any{"TSEnumDeclaration[const=true]"},
			},
			{
				Code:    "const n = 1; const obj = { const: true };",
				Options: []any{"[const]"},
			},
			{
				Code:    "const enum E { A }",
				Options: []any{"TSEnumDeclaration[const=false]"},
			},
			{
				// The modifier belongs to the declaration, not its wrappers or members.
				Code:    "export const enum E { A }",
				Options: []any{":matches(TSEnumBody, TSEnumMember, ExportNamedDeclaration)[const]"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    "const enum E { A }",
				Options: []any{"TSEnumDeclaration[const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Message: "Using 'TSEnumDeclaration[const=true]' is not allowed.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19},
				},
			},
			{
				Code: "export const enum E { A }",
				Options: []any{map[string]any{
					"selector": "TSEnumDeclaration[const=true]",
					"message":  "Do not use const enum.",
				}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Message: "Do not use const enum.", Line: 1, Column: 8, EndLine: 1, EndColumn: 26},
				},
			},
			{
				Code:    "declare const enum E { A }",
				Options: []any{"TSEnumDeclaration[const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1, EndLine: 1, EndColumn: 27},
				},
			},
			{
				Code:     "export declare const enum E { A }",
				FileName: "enums.d.ts",
				Options:  []any{"TSEnumDeclaration[const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 8, EndLine: 1, EndColumn: 34},
				},
			},
			{
				Code:    "namespace N { export const enum E { A } }",
				Options: []any{"TSEnumDeclaration[const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 22, EndLine: 1, EndColumn: 40},
				},
			},
			{
				Code:    "enum E { A }",
				Options: []any{"TSEnumDeclaration[const=false]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1, EndLine: 1, EndColumn: 13},
				},
			},
			{
				// Presence includes false; both enum forms expose a boolean attribute.
				Code:    "enum E { A } const enum F { B }",
				Options: []any{"TSEnumDeclaration[const]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1, EndLine: 1, EndColumn: 13},
					{MessageId: "restrictedSyntax", Line: 1, Column: 14, EndLine: 1, EndColumn: 32},
				},
			},
			{
				Code:    "enum E { A } const enum F { B }",
				Options: []any{"TSEnumDeclaration[const=type(boolean)]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1, EndLine: 1, EndColumn: 13},
					{MessageId: "restrictedSyntax", Line: 1, Column: 14, EndLine: 1, EndColumn: 32},
				},
			},
			{
				Code:    "enum E { A } const enum F { B }",
				Options: []any{"TSEnumDeclaration[const!=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1, EndLine: 1, EndColumn: 13},
				},
			},
			{
				Code:    "export const enum E { A }",
				Options: []any{"ExportNamedDeclaration[declaration.const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1, EndLine: 1, EndColumn: 26},
				},
			},
			{
				Code:    "const enum E { A }",
				Options: []any{"TSEnumBody[parent.const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 14, EndLine: 1, EndColumn: 19},
				},
			},
			{
				Code:    "const enum E { A }",
				Options: []any{"Identifier[parent.const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 12, EndLine: 1, EndColumn: 13},
				},
			},
			{
				Code:    "export const enum E { A }",
				Options: []any{"[const=true]"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 8, EndLine: 1, EndColumn: 26},
				},
			},
		})
}

func dispatchListenersForTest(sf *ast.SourceFile, listeners rule.RuleListeners) {
	if len(listeners) == 0 {
		return
	}
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if fn, ok := listeners[n.Kind]; ok {
			fn(n)
		}
		n.ForEachChild(walk)
		return false
	}
	sf.AsNode().ForEachChild(walk)
}

func TestNoRestrictedSyntaxReloadOptions(t *testing.T) {
	sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/reload.js", PathKey: "/reload.js"}, "run();", core.ScriptKindJS)
	options := make([]any, 1)
	for i, name := range []string{"other", "run", "other"} {
		options[0] = "CallExpression[callee.name='" + name + "']"
		reports := 0
		ctx := (rule.RuleContext{SourceFile: sf}).WithReporter("no-restricted-syntax", rule.SeverityWarning, func(rule.RuleDiagnostic) { reports++ })
		dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, options))
		if reports != i%2 {
			t.Fatalf("selector %s after reload: got %d reports, want %d", options[0], reports, i%2)
		}
	}
}

func wouldProject(sf *ast.SourceFile, plan *rulePlan) bool {
	projected := false
	dispatchListenersForTest(sf, plan.listeners(sf, func() { projected = true }))
	return projected
}

func TestNoRestrictedSyntaxIdentGuardPreFilter(t *testing.T) {
	for _, sel := range []string{
		"FooUnknown, CallExpression[callee.name='bad']",
		":matches(callExpression[callee.name='helper'], WithStatement[object.name='missing'])",
	} {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/none.js", PathKey: "/none.js"}, "helper();", core.ScriptKindJS)
		if wouldProject(sf, buildRulePlan([]any{sel})) {
			t.Fatalf("unreachable branch triggered projection for %s", sel)
		}
	}
	for _, sel := range []string{"CallExpression[callee.name='eval']", "Identifier[name='eval']"} {
		for _, name := range []string{"helper", "eval"} {
			code := "/** @type {eval} */ const x = /** @type {eval} */ (" + name + "());"
			sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/cast.js", PathKey: "/cast.js"}, code, core.ScriptKindJS)
			if wouldProject(sf, buildRulePlan([]any{sel})) != (name == "eval") {
				t.Fatalf("expected %s to see only the authored expression in %s", sel, code)
			}
		}
	}
	// Only cooked identifier tokens can satisfy a name requirement.
	coldSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/clean.ts",
		PathKey:  "/clean.ts",
	}, `interface Box { readonly value: number; }
function evaluate(medieval: number, _eval: number, eval2: number) {
	return helper(medieval) + other(_eval, eval2);
}`, core.ScriptKindTS)
	ctx := rule.RuleContext{SourceFile: coldSF}

	if wouldProject(coldSF, buildRulePlan([]any{"Identifier[name='only']"})) {
		t.Fatal("readonly must not satisfy the identifier only")
	}

	lazyOpts := []any{
		"CallExpression[callee.name='eval']",
		"MemberExpression[object.name='console'][property.name='log']",
		"CallExpression:matches([callee.name='execScript'], [callee.name='setImmediate'])",
	}
	plan := buildRulePlan(lazyOpts)
	if wouldProject(coldSF, plan) {
		t.Fatal("expected identifier filter to reject substring decoys evaluate/medieval/_eval/eval2")
	}
	dispatchListenersForTest(coldSF, NoRestrictedSyntaxRule.Run(ctx, lazyOpts))

	// A name and a kind belonging to different alternatives must not
	// trigger projection, even with many alternatives.
	markerAndCallsSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/marker_calls.js",
		PathKey:  "/marker_calls.js",
	}, "const marker = 1;\n"+strings.Repeat("helper(1);\n", 256), core.ScriptKindJS)

	manyCallees := make([]any, 300)
	for i := range manyCallees {
		manyCallees[i] = fmt.Sprintf("CallExpression[callee.name='blocked%d']", i)
	}
	plan65 := buildRulePlan(manyCallees[:65])
	if wouldProject(markerAndCallsSF, plan65) {
		t.Fatal("expected 65 absent banned callees to remain guarded and skip ESTree build")
	}
	plan300 := buildRulePlan(manyCallees)
	if wouldProject(markerAndCallsSF, plan300) {
		t.Fatal("expected 300 absent banned callees to remain guarded and skip ESTree build")
	}

	crossedOpts := []any{
		"CallExpression[callee.name='blocked0']",
		"WithStatement[object.name='marker']",
	}
	crossedCommaOpts := []any{
		"CallExpression[callee.name='blocked0'], WithStatement[object.name='marker']",
	}
	crossedMatchesOpts := []any{
		":matches(CallExpression[callee.name='blocked0'], WithStatement[object.name='marker'])",
	}

	// Comma lists and :matches must behave like separate entries.
	calleeSelectors65 := make([]string, 65)
	calleeAttrs65 := make([]string, 65)
	for i := range 65 {
		calleeSelectors65[i] = fmt.Sprintf("CallExpression[callee.name='blocked%d']", i)
		calleeAttrs65[i] = fmt.Sprintf("[callee.name='blocked%d']", i)
	}
	comma17Opts := []any{strings.Join(calleeSelectors65[:17], ", ")}
	matches17Opts := []any{"CallExpression:matches(" + strings.Join(calleeAttrs65[:17], ", ") + ")"}
	comma65Opts := []any{strings.Join(calleeSelectors65, ", ")}
	matches65Opts := []any{"CallExpression:matches(" + strings.Join(calleeAttrs65, ", ") + ")"}

	for name, caseOpts := range map[string][]any{
		"65_callees":      manyCallees[:65],
		"crossed_entries": crossedOpts,
		"crossed_comma":   crossedCommaOpts,
		"crossed_matches": crossedMatchesOpts,
		"comma_17":        comma17Opts,
		"matches_17":      matches17Opts,
		"comma_65":        comma65Opts,
		"matches_65":      matches65Opts,
	} {
		casePlan := buildRulePlan(caseOpts)
		if wouldProject(markerAndCallsSF, casePlan) {
			t.Fatalf("%s: expected selector plan to stay guarded and skip ESTree build", name)
		}
		// Check the listener path separately from loading the configuration.
		if allocs := testing.AllocsPerRun(20, func() {
			if wouldProject(markerAndCallsSF, casePlan) {
				t.Fatal("unexpected projection")
			}
		}); allocs > 8 {
			t.Fatalf("%s: expected ESTree build to be skipped (<= 8 allocs), got %v", name, allocs)
		}
	}

	// 1 MiB string literal module with 16 restricted callees and 0 calls:
	// the literal should never trigger projection.
	largePayload := strings.Repeat("eval console.log execScript ", (1<<20)/28+1)[:1<<20]
	largeNoCallsSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/large_data.ts",
		PathKey:  "/large_data.ts",
	}, `export const payload = "`+largePayload+`";`, core.ScriptKindTS)
	sixteenCallees := make([]any, 16)
	for i := range 16 {
		sixteenCallees[i] = fmt.Sprintf("CallExpression[callee.name='restrictedCallee%d']", i)
	}
	if wouldProject(largeNoCallsSF, buildRulePlan(sixteenCallees)) {
		t.Fatal("literal triggered projection")
	}

	// Error-recovery numeric prefix (`123foo();`): in an expression statement,
	// tsgo recovers `foo()` as a CallExpression after `123`, whereas inside
	// `const x = 123foo();` it recovers `foo` as a second VariableDeclaration
	// (no CallExpression). The pre-filter must account for both kinds and
	// recovered Identifier tokens accurately.
	recoveredCallSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/recovered_call.ts",
		PathKey:  "/recovered_call.ts",
	}, `123foo();`, core.ScriptKindTS)
	fooCallPlan := buildRulePlan([]any{"CallExpression[callee.name='foo']"})
	if !wouldProject(recoveredCallSF, fooCallPlan) {
		t.Fatal("expected numeric-prefixed recovery input 123foo(); to match CallExpression foo guard")
	}
	recoveredDeclSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/recovered_decl.ts",
		PathKey:  "/recovered_decl.ts",
	}, `const x = 123foo();`, core.ScriptKindTS)
	fooIdentPlan := buildRulePlan([]any{"Identifier[name='foo']"})
	if !wouldProject(recoveredDeclSF, fooIdentPlan) {
		t.Fatal("expected numeric-prefixed recovery input const x = 123foo(); to match eager Identifier foo guard")
	}
	if wouldProject(recoveredDeclSF, fooCallPlan) {
		t.Fatal("expected const x = 123foo(); (no CallExpression in AST) to skip CallExpression guard")
	}

	// 2. End-to-end true-positive & false-hit tests covering PrivateIdentifier,
	// JSX hyphenated identifiers, JS subtraction adjacency, Unicode escapes,
	// non-ASCII whitespace adjacency, keyword-projected ESTree identifiers,
	// null path short-circuits, and `:not(...)` negation.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRestrictedSyntaxRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    "interface Box { readonly onlyChild: number; } function evaluate(medieval: number) { return evaluate(medieval); }",
				Options: []any{"Identifier[name='only']", "CallExpression[callee.name='eval']"},
			},
			{
				Code:    "console.warn('ok'); logger.log('ok');",
				Options: []any{"MemberExpression[object.name='console'][property.name='log']"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				// PrivateIdentifier: `#secret` in source text, ESTree `name: "secret"`.
				Code:    "class Box { #secret = 1; read() { return this.#secret; } }",
				Options: []any{"PropertyDefinition[key.name='secret']", "PrivateIdentifier[name='secret']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 13},
					{MessageId: "restrictedSyntax", Line: 1, Column: 13},
					{MessageId: "restrictedSyntax", Line: 1, Column: 47},
				},
			},
			{
				// JSX hyphenated identifier (`data-testid`).
				Code:    "const el = <div data-testid=\"x\" />;",
				Tsx:     true,
				Options: []any{"JSXAttribute[name.name='data-testid']", "JSXIdentifier[name='data-testid']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 17},
					{MessageId: "restrictedSyntax", Line: 1, Column: 17},
				},
			},
			{
				// JS subtraction without spaces (`a-foo` and `foo-b`).
				Code:    "const a = 1, b = 2, foo = 3; const y = a-foo + (foo-b);",
				Options: []any{"BinaryExpression > Identifier[name='foo']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 42},
					{MessageId: "restrictedSyntax", Line: 1, Column: 49},
				},
			},
			{
				// Unicode escape identifier binding and callee (already unescaped by tsgo).
				Code:    `const \u0065val = 1;`,
				Options: []any{"Identifier[name='eval']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 7},
				},
			},
			{
				Code:    `ev\u0061l("1");`,
				Options: []any{"CallExpression[callee.name='eval']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
			{
				// Non-ASCII whitespace (NBSP U+00A0) adjacent to identifier.
				Code:    "const eval = 1;\nconst x =\u00a0eval;\n",
				Options: []any{"VariableDeclarator[id.name='x'] > Identifier[name='eval']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 2, Column: 11},
				},
			},
			{
				// Operator/digit adjacency without spaces (`1+eval`).
				Code:    "const eval = 2; const z = 1+eval;",
				Options: []any{"BinaryExpression > Identifier[name='eval']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 29},
				},
			},
			{
				// Mixed unconstrained + guarded selector where only unconstrained matches.
				Code:    "function f(o: any) { with (o) { helper(); } }",
				Options: []any{"WithStatement", "CallExpression[callee.name='eval']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 22},
				},
			},
			{
				// 65th banned callee (second 64-bit word) still reports normally.
				Code:    "blocked64(1);",
				Options: manyCallees[:65],
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
			{
				// Crossed guard selector reports when both WithStatement and marker co-occur,
				// even when marker is declared earlier in the file than the WithStatement.
				Code:    "function f(marker: any) { helper(1); with (marker) { helper(2); } }",
				Options: crossedOpts,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 38},
				},
			},
			{
				// Constructor keyword projected as ESTree Identifier(name="constructor").
				Code:    "class Box { constructor() {} }",
				Options: []any{"MethodDefinition[key.name='constructor']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 13},
				},
			},
			{
				// MetaProperty keyword projected as ESTree Identifier(name="import" / "new").
				Code:    "const u = import.meta.url;",
				Options: []any{"MetaProperty[meta.name='import']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 11},
				},
			},
			{
				Code:    "function F() { return new.target; }",
				Options: []any{"MetaProperty[meta.name='new']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 23},
				},
			},
			{
				// esquery path short-circuit on null intermediate field (`init` is null).
				Code:    "let x;",
				Options: []any{"VariableDeclarator[init.name='null']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 5},
				},
			},
			{
				// Negation `:not([callee.name='allowed'])` must stay unconstrained.
				Code:    "forbidden();",
				Options: []any{"CallExpression:not([callee.name='allowed'])"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
		})
}

func TestNoRestrictedSyntaxSharedTriggerKinds(t *testing.T) {
	// Either native kind proves this alternative at the listener.
	// There is no need to walk the file again.
	for _, opts := range [][]any{{"MemberExpression"}, {"CallExpression", "MemberExpression"}} {
		plan := buildRulePlan(opts)
		if !plan.triggers.mayMatch(nil, &ast.Node{Kind: ast.KindPropertyAccessExpression}) {
			t.Fatalf("property access did not satisfy %v", opts)
		}
	}
	// MemberExpression covers multiple native kinds. One more banned
	// property should add a name lookup, not another counter per file.
	options := make([]any, 256)
	for i := range options {
		options[i] = fmt.Sprintf("MemberExpression[property.name='blocked%d']", i)
	}
	small, large := buildRulePlan(options[:2]), buildRulePlan(options)
	if large.triggers.slots != small.triggers.slots {
		t.Fatal("per-file trigger state grew with the number of member names")
	}
	for _, name := range []string{"read", "blocked255"} {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/members.js", PathKey: "/members.js"}, "ok."+name+"();", core.ScriptKindJS)
		if wouldProject(sf, large) != (name == "blocked255") {
			t.Fatalf("wrong projection for %q", name)
		}
	}
	for _, pattern := range []string{
		"CallExpression[callee.object.name='client'][callee.property.name='blocked%d']",
		"CallExpression[callee.property.name='blocked%d'][callee.object.name='client']",
	} {
		for i := range options {
			options[i] = fmt.Sprintf(pattern, i)
		}
		small := buildRulePlan([]any{options[0], options[1], "DebuggerStatement"})
		large := buildRulePlan(append([]any{"DebuggerStatement"}, options...))
		if large.triggers.slots != small.triggers.slots {
			t.Fatalf("%s: per-file state grew from %d to %d slots", pattern, small.triggers.slots, large.triggers.slots)
		}
		for _, code := range []string{"helper();", "client.read();", "other.blocked255();", "client.blocked255();", "debugger;"} {
			sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/members.js", PathKey: "/members.js"}, code, core.ScriptKindJS)
			if wouldProject(sf, large) != (code == "client.blocked255();" || code == "debugger;") {
				t.Fatalf("wrong projection for %s with %s", code, pattern)
			}
		}
	}
	for _, selectors := range [][]any{
		{"CallExpression:matches([callee.type='MemberExpression'], [callee.name='foo'])"},
		{"CallExpression[arguments.length=0]", "CallExpression[callee.name='eval']"},
		{"CallExpression[arguments.length=0], CallExpression[callee.name='eval']"},
	} {
		listeners := buildRulePlan(selectors).listeners(nil, func() {})
		if listeners[ast.KindCallExpression] == nil || listeners[ast.KindIdentifier] != nil || listeners[ast.KindPrivateIdentifier] != nil {
			t.Fatalf("a name dropped by an unrestricted alternative must not register identifier listeners for %v", selectors)
		}
	}
}

func TestNoRestrictedSyntaxProjectionTiming(t *testing.T) {
	for _, tc := range []struct {
		source  string
		options []any
		trigger ast.Kind // Unknown means during rule setup.
	}{
		{"eval(0);", []any{"CallExpression[callee.name='eval']"}, ast.KindCallExpression},
		{"console.log(0);", []any{"CallExpression[callee.object.name='console'][callee.property.name='log']"}, ast.KindCallExpression},
		{"alert(1);", []any{"Identifier[name='alert']"}, ast.KindUnknown},
		{"debugger;", []any{"Program:has(DebuggerStatement)"}, ast.KindUnknown},
		{"eval(0);", []any{"[name='missing']", "CallExpression[callee.name='eval']"}, ast.KindUnknown},
		{"function f(marker) { helper(1); with (marker) {} }", []any{"CallExpression[callee.name='blocked'], WithStatement[object.name='marker']"}, ast.KindCallExpression},
	} {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/early.js", PathKey: "/early.js"}, tc.source+"other(0);", core.ScriptKindJS)
		var current *ast.Node
		projections := 0
		listeners := buildRulePlan(tc.options).listeners(sf, func() {
			projections++
			if current == nil && tc.trigger != ast.KindUnknown || current != nil && current.Kind != tc.trigger {
				t.Fatalf("%v projected at the wrong node", tc.options)
			}
		})
		for kind, fn := range listeners {
			listeners[kind] = func(n *ast.Node) { current = n; fn(n) }
		}
		dispatchListenersForTest(sf, listeners)
		if projections != 1 {
			t.Fatalf("%v projected %d times, want 1", tc.options, projections)
		}
	}
}

func TestNoRestrictedSyntaxBranchPreFilterSoundness(t *testing.T) {
	// Case-insensitive type branches and reverse sibling subjects admitted by
	// another branch's listener registration must never have diagnostics suppressed.
	lowerCallType := strings.ToLower("CallExpression")
	mixedCaseComma := lowerCallType + "[callee.name='bad'], CallExpression[callee.name='unused']"
	mixedCaseMatches := ":matches(" + mixedCaseComma + ")"
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRestrictedSyntaxRule,
		[]rule_tester.ValidTestCase{
			{
				// Lowercase type alone registers no canonical nodeTypes listener in ESLint.
				Code:    "bad();",
				Options: []any{lowerCallType + "[callee.name='bad']"},
			},
			{
				// Mixed case selector still skips files that contain neither required identifier.
				Code:    "work();",
				Options: []any{mixedCaseComma},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    "bad();",
				Options: []any{mixedCaseComma},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
			{
				Code:    "bad();",
				Options: []any{mixedCaseMatches},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
			{
				Code:    "bad();",
				Options: []any{mixedCaseMatches + ":exit"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
			{
				Code:    "const unused = 0; bad();",
				Options: []any{mixedCaseComma},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 19},
				},
			},
			{
				Code:    "debugger; run();",
				Options: []any{"DebuggerStatement:matches(!DebuggerStatement ~ ExpressionStatement), DebuggerStatement[never.name='absent']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
			{
				Code:    "debugger; run();",
				Options: []any{"ExpressionStatement:matches(DebuggerStatement + !ExpressionStatement), ExpressionStatement[never.name='absent']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 11},
				},
			},
			{
				Code:    "debugger; run();",
				Options: []any{"DebuggerStatement:matches(DebuggerStatement + !ExpressionStatement), DebuggerStatement[never.name='absent']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 1},
				},
			},
		})
}

func BenchmarkNoRestrictedSyntax_LargeStringDataModule(b *testing.B) {
	payload := strings.Repeat("abcdefghij012345", (1<<20)/16)
	opts := make([]any, 16)
	for i := range 16 {
		opts[i] = fmt.Sprintf("CallExpression[callee.name='restrictedCallee%d']", i)
	}
	optionCache := new(rule.OptionCache)

	b.Run("no_calls", func(b *testing.B) {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/data_module.ts",
			PathKey:  "/data_module.ts",
		}, `export const data = "`+payload+`";`, core.ScriptKindTS)
		ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(&rule.FileCache{Options: optionCache})
		_ = NoRestrictedSyntaxRule.Run(ctx, opts)

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			listeners := NoRestrictedSyntaxRule.Run(ctx, opts)
			dispatchListenersForTest(sf, listeners)
		}
	})

	b.Run("with_unrelated_call", func(b *testing.B) {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/data_module_call.ts",
			PathKey:  "/data_module_call.ts",
		}, `export const data = helper("`+payload+`");`, core.ScriptKindTS)
		ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(&rule.FileCache{Options: optionCache})
		_ = NoRestrictedSyntaxRule.Run(ctx, opts)

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			listeners := NoRestrictedSyntaxRule.Run(ctx, opts)
			dispatchListenersForTest(sf, listeners)
		}
	})
}

func BenchmarkNoRestrictedSyntax_ColdSourceFile(b *testing.B) {
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "export interface Item%d { readonly value: number; }\nexport function evaluate%d(medieval: number) { return helper(medieval + %d) + format(medieval); }\n", i, i, i)
	}
	src := sb.String()
	// Build a batch of genuinely cold SourceFiles whose identifiersOnce has
	// never been triggered, verifying zero SourceFile.HasIdentifier retention
	// and zero ESTree projection when calls do not match required identifiers.
	const poolSize = 64
	coldFiles := make([]*ast.SourceFile, poolSize)
	for i := range poolSize {
		coldFiles[i] = tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/cold.ts",
			PathKey:  "/cold.ts",
		}, src, core.ScriptKindTS)
	}
	pureOpts := []any{
		"CallExpression[callee.name='eval']",
		"MemberExpression[object.name='console'][property.name='log']",
	}
	optionCache := new(rule.OptionCache)
	_ = getRulePlan((rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: optionCache}), pureOpts)

	b.ReportAllocs()
	b.ResetTimer()
	idx := 0
	for b.Loop() {
		sf := coldFiles[idx&(poolSize-1)]
		idx++
		ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(&rule.FileCache{Options: optionCache})
		listeners := NoRestrictedSyntaxRule.Run(ctx, pureOpts)
		dispatchListenersForTest(sf, listeners)
	}
}

func BenchmarkNoRestrictedSyntaxNonMatchingFile(b *testing.B) {
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "export function fn%d(x: number) { return helper(x + %d) + format(x); }\n", i, i)
	}
	sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/bench.ts",
		PathKey:  "/bench.ts",
	}, sb.String(), core.ScriptKindTS)

	opts := []any{
		"CallExpression[callee.name='eval']",
		"MemberExpression[object.name='console'][property.name='log']",
		"WithStatement",
	}
	ctx := rule.RuleContext{SourceFile: sf}

	b.Run("mixed_unbound", func(b *testing.B) {
		_ = NoRestrictedSyntaxRule.Run(ctx, opts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			listeners := NoRestrictedSyntaxRule.Run(ctx, opts)
			dispatchListenersForTest(sf, listeners)
		}
	})

	b.Run("pure_ident_prepared", func(b *testing.B) {
		boundCtx := ctx.WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
		pureOpts := []any{
			"CallExpression[callee.name='eval']",
			"MemberExpression[object.name='console'][property.name='log']",
		}
		_ = NoRestrictedSyntaxRule.Run(boundCtx, pureOpts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			listeners := NoRestrictedSyntaxRule.Run(boundCtx, pureOpts)
			dispatchListenersForTest(sf, listeners)
		}
	})
}

func BenchmarkNoRestrictedSyntax_ManyCalleesAndCrossedGuards(b *testing.B) {
	sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.js",
		PathKey:  "/test.js",
	}, "const marker = 1;\n"+strings.Repeat("helper(1);\n", 256), core.ScriptKindJS)

	allCallees := make([]any, 65)
	for i := range allCallees {
		allCallees[i] = fmt.Sprintf("CallExpression[callee.name='blocked%d']", i)
	}
	cases := []struct {
		name string
		opts []any
	}{
		{name: "64_names", opts: allCallees[:64]},
		{name: "65_names", opts: allCallees},
		{name: "independent_guards", opts: []any{allCallees[0], "WithStatement[object.name='absentMarker']"}},
		{name: "crossed_separate", opts: []any{allCallees[0], "WithStatement[object.name='marker']"}},
		{name: "crossed_comma", opts: []any{"CallExpression[callee.name='blocked0'], WithStatement[object.name='marker']"}},
		{name: "crossed_matches", opts: []any{":matches(CallExpression[callee.name='blocked0'], WithStatement[object.name='marker'])"}},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			ctx := (rule.RuleContext{SourceFile: sf}).WithReporter(
				"no-restricted-syntax",
				rule.SeverityWarning,
				func(rule.RuleDiagnostic) {
					b.Fatal("unexpected diagnostic")
				},
			)
			dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, tc.opts))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, tc.opts))
			}
		})
	}
}

func BenchmarkNoRestrictedSyntax_CompoundMethodGuards(b *testing.B) {
	for _, n := range []int{256, 512, 2048} {
		var sb strings.Builder
		sb.WriteString("work();\n")
		opts := make([]any, n)
		for i := range n {
			fmt.Fprintf(&sb, "const obj%d = 0;\n", i)
			opts[i] = fmt.Sprintf("CallExpression[callee.object.name='obj%d'][callee.property.name='blocked']", i)
		}
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/guard.js",
			PathKey:  "/guard.js",
		}, sb.String(), core.ScriptKindJS)

		b.Run(strconv.Itoa(n), func(b *testing.B) {
			ctx := (rule.RuleContext{SourceFile: sf}).WithReporter(
				"no-restricted-syntax",
				rule.SeverityWarning,
				func(rule.RuleDiagnostic) {
					b.Fatal("unexpected diagnostic")
				},
			)
			dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, opts))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, opts))
			}
		})
	}
}

func BenchmarkNoRestrictedSyntax_EarlyMatchAndMixedScan(b *testing.B) {
	for _, trailing := range []int{4096, 16384} {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/early.js",
			PathKey:  "/early.js",
		}, "eval('test');\n"+strings.Repeat("work(1);\n", trailing), core.ScriptKindJS)
		opts := []any{"CallExpression[callee.name='eval']"}
		b.Run("early_eval_"+strconv.Itoa(trailing), func(b *testing.B) {
			reports := 0
			ctx := (rule.RuleContext{SourceFile: sf}).WithReporter(
				"no-restricted-syntax",
				rule.SeverityWarning,
				func(rule.RuleDiagnostic) { reports++ },
			)
			dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, opts))
			if reports != 1 {
				b.Fatalf("reports = %d, want 1", reports)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				reports = 0
				dispatchListenersForTest(sf, NoRestrictedSyntaxRule.Run(ctx, opts))
				if reports != 1 {
					b.Fatal("expected 1 report")
				}
			}
		})
	}

	mixedSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/mixed.js",
		PathKey:  "/mixed.js",
	}, "eval('test');\n"+strings.Repeat("work(1);\n", 4096), core.ScriptKindJS)
	mixedOpts := []any{"[name='absentEager']", "CallExpression[callee.name='absentCall']"}
	b.Run("mixed_absent_4096", func(b *testing.B) {
		ctx := (rule.RuleContext{SourceFile: mixedSF}).WithReporter(
			"no-restricted-syntax",
			rule.SeverityWarning,
			func(rule.RuleDiagnostic) { b.Fatal("unexpected report") },
		)
		dispatchListenersForTest(mixedSF, NoRestrictedSyntaxRule.Run(ctx, mixedOpts))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			dispatchListenersForTest(mixedSF, NoRestrictedSyntaxRule.Run(ctx, mixedOpts))
		}
	})
}
