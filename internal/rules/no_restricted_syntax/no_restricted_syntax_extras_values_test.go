package no_restricted_syntax

import (
	"fmt"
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

func TestNoRestrictedSyntaxIdentGuardPreFilter(t *testing.T) {
	// 1. Direct listener pre-filter assertions on cold SourceFiles (never touching
	// SourceFile.HasIdentifier): non-matching files and substring false-hits
	// ("readonly" for "only", "evaluate"/"medieval"/"_eval"/"eval2" for "eval")
	// register zero listeners with 0 B / 0 allocs.
	coldSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/clean.ts",
		PathKey:  "/clean.ts",
	}, `interface Box { readonly value: number; }
function evaluate(medieval: number, _eval: number, eval2: number) {
	return helper(medieval) + other(_eval, eval2);
}`, core.ScriptKindTS)
	ctx := rule.RuleContext{SourceFile: coldSF}
	pureOpts := []any{
		"Identifier[name='only']",
		"CallExpression[callee.name='eval']",
		"MemberExpression[object.name='console'][property.name='log']",
		"CallExpression:matches([callee.name='execScript'], [callee.name='setImmediate'])",
	}

	if listeners := NoRestrictedSyntaxRule.Run(ctx, pureOpts); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners when only substring false-hits exist in file, got %d", len(listeners))
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if listeners := NoRestrictedSyntaxRule.Run(ctx, pureOpts); listeners != nil {
			t.Fatal("expected nil listeners")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs/op on cold non-matching SourceFile, got %v", allocs)
	}

	mixed := NoRestrictedSyntaxRule.Run(ctx, []any{
		"WithStatement",
		"ForInStatement",
		"CallExpression[callee.name='eval']",
	})
	if _, hasCall := mixed[ast.KindCallExpression]; hasCall {
		t.Fatal("expected inactive CallExpression[callee.name='eval'] trigger to be filtered out")
	}
	if _, hasWith := mixed[ast.KindWithStatement]; !hasWith {
		t.Fatal("expected active WithStatement trigger to remain registered")
	}

	// Error-recovery numeric prefix (`123eval()`): keeping `[0-9]` allowed on the
	// left boundary ensures recovered identifier tokens immediately after digits
	// are never skipped by the raw-text pre-filter.
	recoveredSF := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/recovered.ts",
		PathKey:  "/recovered.ts",
	}, `const x = 123eval();`, core.ScriptKindTS)
	if _, _, active := cachedRulePlanForSlice([]any{"Identifier[name='eval']"}).activeTriggers(recoveredSF); !active {
		t.Fatal("expected numeric-prefixed recovery input 123eval to keep Identifier plan active")
	}
	if listeners := NoRestrictedSyntaxRule.Run(rule.RuleContext{SourceFile: recoveredSF}, []any{
		"CallExpression[callee.name='eval']",
	}); len(listeners) == 0 {
		t.Fatal("expected numeric-prefixed recovery input 123eval() to register CallExpression trigger")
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
				// JS subtraction without spaces (`a-foo` and `foo-b`): `-` on left or
				// right must remain allowed so `foo` is never skipped.
				Code:    "const a = 1, b = 2, foo = 3; const y = a-foo + (foo-b);",
				Options: []any{"BinaryExpression > Identifier[name='foo']"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedSyntax", Line: 1, Column: 42},
					{MessageId: "restrictedSyntax", Line: 1, Column: 49},
				},
			},
			{
				// Unicode escape identifier binding and callee (`\u` fallback).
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

func BenchmarkNoRestrictedSyntax_ColdSourceFile(b *testing.B) {
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "export interface Item%d { readonly value: number; }\nexport function evaluate%d(medieval: number) { return helper(medieval + %d) + format(medieval); }\n", i, i, i)
	}
	src := sb.String()
	// Build a batch of genuinely cold SourceFiles whose identifiersOnce has
	// never been triggered, verifying zero AST walk and 0 B/op on cold files.
	const poolSize = 64
	coldFiles := make([]*ast.SourceFile, poolSize)
	for i := range poolSize {
		coldFiles[i] = tsparser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/cold.ts",
			PathKey:  "/cold.ts",
		}, src, core.ScriptKindTS)
	}
	pureOpts := []any{
		"Identifier[name='only']",
		"CallExpression[callee.name='eval']",
		"MemberExpression[object.name='console'][property.name='log']",
	}
	_ = cachedRulePlanForSlice(pureOpts)

	b.ReportAllocs()
	b.ResetTimer()
	idx := 0
	for b.Loop() {
		ctx := rule.RuleContext{SourceFile: coldFiles[idx&(poolSize-1)]}
		idx++
		if listeners := NoRestrictedSyntaxRule.Run(ctx, pureOpts); listeners != nil {
			b.Fatal("expected nil listeners")
		}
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
			if listeners := NoRestrictedSyntaxRule.Run(boundCtx, pureOpts); listeners != nil {
				b.Fatal("expected nil listeners")
			}
		}
	})
}
