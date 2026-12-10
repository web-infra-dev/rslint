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
	"github.com/web-infra-dev/rslint/internal/program"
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

func TestNoRestrictedSyntaxIdentGuardPreFilter(t *testing.T) {
	// 1. Direct AST identifier pre-filter assertions on cold SourceFiles (never
	// touching SourceFile.HasIdentifier):
	//   - Lazy selectors register AST kind triggers immediately without scanning
	//     file text up front (so files without candidate AST nodes never scan
	//     1 MiB string literals or walk identifiers).
	//   - When a candidate AST node fires, matchesClauses inspects only cooked
	//     Identifier / PrivateIdentifier AST nodes and skips ESTree projection
	//     when required identifiers are absent (including substring decoys).
	coldSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/clean.ts",
		PathKey:  "/clean.ts",
	}, `interface Box { readonly value: number; }
function evaluate(medieval: number, _eval: number, eval2: number) {
	return helper(medieval) + other(_eval, eval2);
}`, core.ScriptKindTS)
	ctx := rule.RuleContext{SourceFile: coldSF}

	// Eager identifier-guarded selector (`Identifier[name='only']`) skips ESTree
	// build and returns nil listeners on cold file with `readonly` decoy.
	eagerOpts := []any{"Identifier[name='only']"}
	if listeners := NoRestrictedSyntaxRule.Run(ctx, eagerOpts); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners for absent eager Identifier guard, got %d", len(listeners))
	}

	lazyOpts := []any{
		"CallExpression[callee.name='eval']",
		"MemberExpression[object.name='console'][property.name='log']",
		"CallExpression:matches([callee.name='execScript'], [callee.name='setImmediate'])",
	}
	plan := cachedRulePlanForSlice(lazyOpts)
	if plan.matchesFileGuards(coldSF, plan.guardedGroups) {
		t.Fatal("expected matchesFileGuards to reject substring decoys evaluate/medieval/_eval/eval2")
	}
	dispatchListenersForTest(coldSF, NoRestrictedSyntaxRule.Run(ctx, lazyOpts))

	// 65+ absent banned callees (exceeding 64-bit word width, plus >256 heap
	// fallback) and crossed trigger-kind + identifier selectors
	// (`CallExpression[callee.name='blocked0']` + `WithStatement[object.name='marker']`
	// on `const marker = 1; helper(1);`) must build zero ESTrees.
	markerAndCallsSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/marker_calls.js",
		PathKey:  "/marker_calls.js",
	}, "const marker = 1;\n"+strings.Repeat("helper(1);\n", 256), core.ScriptKindJS)

	manyCallees := make([]any, 300)
	for i := range manyCallees {
		manyCallees[i] = fmt.Sprintf("CallExpression[callee.name='blocked%d']", i)
	}
	plan65 := cachedRulePlanForSlice(manyCallees[:65])
	if len(plan65.unconstrainedTriggerKinds) != 0 || plan65.matchesFileGuards(markerAndCallsSF, plan65.guardedGroups) {
		t.Fatal("expected 65 absent banned callees to remain guarded and skip ESTree build")
	}
	plan300 := cachedRulePlanForSlice(manyCallees)
	if len(plan300.unconstrainedTriggerKinds) != 0 || plan300.matchesFileGuards(markerAndCallsSF, plan300.guardedGroups) {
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

	// 17+ and 65+ banned callees expressed via comma lists or `:matches(...)`
	// must compile into single-identifier bitmasks without hitting DNF expansion
	// limits, matching separate selector entries identically.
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
		casePlan := cachedRulePlanForSlice(caseOpts)
		if len(casePlan.unconstrainedTriggerKinds) != 0 || casePlan.matchesFileGuards(markerAndCallsSF, casePlan.guardedGroups) {
			t.Fatalf("%s: expected selector plan to stay guarded and skip ESTree build", name)
		}
		// Allocation guard: when ESTree construction is skipped on 256 calls,
		// Run + dispatching all listeners allocates only the tiny listener map/closure
		// (<= 8 allocs), whereas building an ESTree would allocate thousands of bytes.
		if allocs := testing.AllocsPerRun(20, func() {
			caseCtx := rule.RuleContext{SourceFile: markerAndCallsSF}
			dispatchListenersForTest(markerAndCallsSF, NoRestrictedSyntaxRule.Run(caseCtx, caseOpts))
		}); allocs > 8 {
			t.Fatalf("%s: expected ESTree build to be skipped (<= 8 allocs), got %v", name, allocs)
		}
	}

	// 1 MiB string literal module with 16 restricted callees and 0 calls:
	// listener never fires and matchesFileGuards is not even needed.
	largePayload := strings.Repeat("eval console.log execScript ", (1<<20)/28+1)[:1<<20]
	largeNoCallsSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/large_data.ts",
		PathKey:  "/large_data.ts",
	}, `export const payload = "`+largePayload+`";`, core.ScriptKindTS)
	sixteenCallees := make([]any, 16)
	for i := range 16 {
		sixteenCallees[i] = fmt.Sprintf("CallExpression[callee.name='restrictedCallee%d']", i)
	}
	dispatchListenersForTest(largeNoCallsSF, NoRestrictedSyntaxRule.Run(rule.RuleContext{SourceFile: largeNoCallsSF}, sixteenCallees))

	// Error-recovery numeric prefix (`123foo();`): in an expression statement,
	// tsgo recovers `foo()` as a CallExpression after `123`, whereas inside
	// `const x = 123foo();` it recovers `foo` as a second VariableDeclaration
	// (no CallExpression). matchesFileGuards reflects both presentKinds and
	// recovered Identifier tokens accurately.
	recoveredCallSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/recovered_call.ts",
		PathKey:  "/recovered_call.ts",
	}, `123foo();`, core.ScriptKindTS)
	fooCallPlan := cachedRulePlanForSlice([]any{"CallExpression[callee.name='foo']"})
	if !fooCallPlan.matchesFileGuards(recoveredCallSF, fooCallPlan.guardedGroups) {
		t.Fatal("expected numeric-prefixed recovery input 123foo(); to match CallExpression foo guard")
	}
	recoveredDeclSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/recovered_decl.ts",
		PathKey:  "/recovered_decl.ts",
	}, `const x = 123foo();`, core.ScriptKindTS)
	fooIdentPlan := cachedRulePlanForSlice([]any{"Identifier[name='foo']"})
	if !fooIdentPlan.matchesFileGuards(recoveredDeclSF, fooIdentPlan.eagerGroups) {
		t.Fatal("expected numeric-prefixed recovery input const x = 123foo(); to match eager Identifier foo guard")
	}
	if fooCallPlan.matchesFileGuards(recoveredDeclSF, fooCallPlan.guardedGroups) {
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

func BenchmarkNoRestrictedSyntax_LargeStringDataModule(b *testing.B) {
	payload := strings.Repeat("abcdefghij012345", (1<<20)/16)
	opts := make([]any, 16)
	for i := range 16 {
		opts[i] = fmt.Sprintf("CallExpression[callee.name='restrictedCallee%d']", i)
	}
	_ = cachedRulePlanForSlice(opts)

	b.Run("no_calls", func(b *testing.B) {
		sf := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/data_module.ts",
			PathKey:  "/data_module.ts",
		}, `export const data = "`+payload+`";`, core.ScriptKindTS)
		ctx := rule.RuleContext{SourceFile: sf}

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
		ctx := rule.RuleContext{SourceFile: sf}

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
	_ = cachedRulePlanForSlice(pureOpts)

	b.ReportAllocs()
	b.ResetTimer()
	idx := 0
	for b.Loop() {
		sf := coldFiles[idx&(poolSize-1)]
		idx++
		ctx := rule.RuleContext{SourceFile: sf}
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

	var callNodes []*ast.Node
	var collectCalls func(*ast.Node) bool
	collectCalls = func(n *ast.Node) bool {
		if n.Kind == ast.KindCallExpression {
			callNodes = append(callNodes, n)
		}
		n.ForEachChild(collectCalls)
		return false
	}
	sf.AsNode().ForEachChild(collectCalls)

	b.Run("mixed_unbound", func(b *testing.B) {
		_ = NoRestrictedSyntaxRule.Run(ctx, opts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			listeners := NoRestrictedSyntaxRule.Run(ctx, opts)
			if fn, ok := listeners[ast.KindCallExpression]; ok {
				for _, c := range callNodes {
					fn(c)
				}
			}
		}
	})

	b.Run("pure_ident_environment_bound", func(b *testing.B) {
		raw, progSF, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(sb.String(), "file.ts", "tsconfig.json")
		if err != nil {
			b.Fatal(err)
		}
		p := program.NewFromCompiler(raw)
		env := &rule.RuleEnvironment{}
		boundCtx := (rule.RuleContext{SourceFile: progSF}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
		pureOpts := []any{
			"CallExpression[callee.name='eval']",
			"MemberExpression[object.name='console'][property.name='log']",
		}
		_ = NoRestrictedSyntaxRule.Run(boundCtx, pureOpts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			listeners := NoRestrictedSyntaxRule.Run(boundCtx, pureOpts)
			dispatchListenersForTest(progSF, listeners)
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
