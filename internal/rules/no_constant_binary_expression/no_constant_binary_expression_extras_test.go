package no_constant_binary_expression

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// ESLint reports the operand that makes the expression constant, and ESTree
// has no parentheses around it. Expectations were checked against ESLint
// 10.16.0.
func TestNoConstantBinaryExpressionExtrasReportedOperand(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConstantBinaryExpressionRule,
		[]rule_tester.ValidTestCase{
			{Code: `true === !x`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `({ value: x }) ?? y`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Message: "Unexpected constant nullishness on the left-hand side of a `??` expression.", Line: 1, Column: 2, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code: `x === ({ value: y })`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "alwaysNew", Message: "Unexpected comparison to newly constructed object. These two values can never be equal.", Line: 1, Column: 8, EndLine: 1, EndColumn: 20},
				},
			},
			{
				Code: `({}) == ([])`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "bothAlwaysNew", Message: "Unexpected comparison of two newly constructed objects. These two values can never be equal.", Line: 1, Column: 2, EndLine: 1, EndColumn: 4},
				},
			},
			{
				Code: `(true) && x`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Message: "Unexpected constant truthiness on the left-hand side of a `&&` expression.", Line: 1, Column: 2, EndLine: 1, EndColumn: 6},
				},
			},
			{
				Code: `x + y == null`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the right-hand side of the `==`.", Line: 1, Column: 1, EndLine: 1, EndColumn: 6},
				},
			},
			{
				Code: `null == x + y`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the left-hand side of the `==`.", Line: 1, Column: 9, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code: `(x + y) === undefined`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the right-hand side of the `===`.", Line: 1, Column: 2, EndLine: 1, EndColumn: 7},
				},
			},
		},
	)
}

func TestNoConstantBinaryExpressionExtrasDefaultParameterScope(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConstantBinaryExpressionRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `export function f(x = undefined < 5, undefined = 1) {
  function undefined() {}
  return x;
}`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
			},
			{
				Code: `export const f = function undefined(x = undefined < 5) {
  function undefined() {}
  return x;
};`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
			},
			{
				Code: `export function f() {
  function undefined() {}
  return undefined < 5;
}`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
			},
			{
				Code: `export function f(undefined) {
  return undefined === true;
}`,
			},
			{
				Code: `export function f(x = undefined < 5) {
  function undefined() {}
  return x;
}`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Globals: map[string]any{"undefined": "off"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `export function f(x = undefined < 5) {
  function undefined() {}
  return x;
}`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 23, EndLine: 1, EndColumn: 36},
				},
			},
			{
				Code: `export function f(x = (() => undefined < 5)()) {
  function undefined() {}
  return x;
}`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 30, EndLine: 1, EndColumn: 43},
				},
			},
			{
				Code: `export function f({ a = undefined < 5 } = {}) {
  function undefined() {}
  return a;
}`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 25, EndLine: 1, EndColumn: 38},
				},
			},
			{
				Code: `export function f(x = undefined ?? 1) {
  function undefined() {}
  return x;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Message: "Unexpected constant nullishness on the left-hand side of a `??` expression.", Line: 1, Column: 23, EndLine: 1, EndColumn: 32},
				},
			},
			{
				Code: `export function f(x = undefined === true) {
  function undefined() {}
  return x;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the left-hand side of the `===`.", Line: 1, Column: 37, EndLine: 1, EndColumn: 41},
				},
			},
			{
				Code: `export function f(x = Boolean(true) && y) {
  function Boolean() {}
  return x;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Message: "Unexpected constant truthiness on the left-hand side of a `&&` expression.", Line: 1, Column: 23, EndLine: 1, EndColumn: 36},
				},
			},
			{
				Code: `export function f(x = new Object() === y) {
  function Object() {}
  return x;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "alwaysNew", Message: "Unexpected comparison to newly constructed object. These two values can never be equal.", Line: 1, Column: 23, EndLine: 1, EndColumn: 35},
				},
			},
		},
	)
}

func TestNoConstantBinaryExpressionExtrasCallsAndBuiltins(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConstantBinaryExpressionRule,
		[]rule_tester.ValidTestCase{
			// Optional calls can short-circuit to undefined (ChainExpression in ESTree).
			{Code: `String?.(x) ?? y;`},
			{Code: `Boolean?.(1) && x;`},
			{Code: `Number?.(x) === true;`},
			{Code: `true == Boolean?.(1);`},
			{Code: `Boolean?.(true) == {};`},
			{Code: `Symbol?.("x") ?? y;`},
			{Code: `BigInt?.(x) === false;`},
			// Shadowed or disabled Symbol/BigInt globals must not trigger.
			{Code: `function f(Symbol: any, BigInt: any) { return (Symbol("x") ?? y) && (BigInt(x) === false); }`},
			{
				Code:    `Symbol("x") ?? y; BigInt(x) === false;`,
				Globals: map[string]any{"Symbol": "off", "BigInt": "off"},
			},
		},
		[]rule_tester.InvalidTestCase{
			// Parenthesized callees in CallExpression and NewExpression.
			{
				Code: `(Boolean)(1) && x;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 13},
				},
			},
			{
				Code: `(String)(x) ?? y;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 12},
				},
			},
			{
				Code: `x === new (Object)();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "alwaysNew", Line: 1, Column: 7, EndLine: 1, EndColumn: 21},
				},
			},
			{
				Code: `true == (Boolean)(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Line: 1, Column: 9, EndLine: 1, EndColumn: 21},
				},
			},
			{
				Code: `(Boolean)(true) == {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Line: 1, Column: 20, EndLine: 1, EndColumn: 22},
				},
			},
			{
				Code: `(Number)(x) === true;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Line: 1, Column: 1, EndLine: 1, EndColumn: 12},
				},
			},
			// Global Symbol() and BigInt() calls have constant nullishness and
			// constant strict boolean comparison.
			{
				Code: `Symbol("x") ?? y;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 12},
				},
			},
			{
				Code: `BigInt(x) ?? y;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
				},
			},
			{
				Code: `Symbol("x") === true;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Line: 1, Column: 1, EndLine: 1, EndColumn: 12},
				},
			},
			{
				Code: `BigInt(x) === false;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
				},
			},
		},
	)
}

func buildLogicalChainCode(op string, terms int) string {
	var sb strings.Builder
	sb.WriteString("const r = ")
	for i := range terms {
		if i > 0 {
			sb.WriteString(" ")
			sb.WriteString(op)
			sb.WriteString(" ")
		}
		fmt.Fprintf(&sb, "a%d", i)
	}
	sb.WriteString(";")
	return sb.String()
}

func TestNoConstantBinaryExpressionExtrasLogicalChains(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConstantBinaryExpressionRule,
		[]rule_tester.ValidTestCase{
			{Code: buildLogicalChainCode("||", 500)},
			{Code: buildLogicalChainCode("&&", 500)},
			{Code: buildLogicalChainCode("??", 200)},
			{Code: `(a && false) === true;`},
			{Code: `(a || true) === true;`},
			{Code: `a && true && b;`},
			{Code: `a || false || b;`},
			{Code: `a = b + c * d - e / f;`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `true || a || b;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 5},
				},
			},
			{
				Code: `a || true || b;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
				},
			},
			{
				Code: `false && a && b;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 6},
				},
			},
			{
				Code: `a && false && b;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
				},
			},
			{
				Code: `a && 0.0 && b;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 9},
				},
			},
			{
				Code: `a || "nonempty" || b;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 16},
				},
			},
			{
				Code: `(false && a) === true;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 2, EndLine: 1, EndColumn: 7},
				},
			},
			{
				Code: `a && (b && false) && c;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Line: 1, Column: 1, EndLine: 1, EndColumn: 18},
				},
			},
		},
	)
}

func dispatchListenersBench(sf *ast.SourceFile, listeners rule.RuleListeners) {
	if len(listeners) == 0 {
		return
	}
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if fn := listeners[node.Kind]; fn != nil {
			fn(node)
		}
		return node.ForEachChild(visit)
	}
	sf.AsNode().ForEachChild(visit)
}

func BenchmarkNoConstantBinaryExpressionLongOrChain(b *testing.B) {
	code := buildLogicalChainCode("||", 500)
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/long-or-chain.ts",
		PathKey:  "/long-or-chain.ts",
	}, code, core.ScriptKindTS)
	globalsInit, refs, lang := ruleruntime.ResolveLanguageDefaults(sf.FileName().AsString(), rule.LanguageOptions{})
	ctx := rule.RuleContext{
		SourceFile: sf,
		Globals:    rule.NewGlobals(lang, globalsInit, nil, nil, nil),
		Refs:       ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, refs),
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		listeners := NoConstantBinaryExpressionRule.Run(ctx, nil)
		dispatchListenersBench(sf, listeners)
	}
}

func BenchmarkNoConstantBinaryExpressionArithmeticHeavy(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("export function compute(x: number, y: number, z: number) {\n")
	for i := range 200 {
		fmt.Fprintf(&sb, "  x = (x + y * %d - z) / 2 + (y - z);\n", i+1)
	}
	sb.WriteString("  return x;\n}\n")
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/arith.ts",
		PathKey:  "/arith.ts",
	}, sb.String(), core.ScriptKindTS)
	globalsInit, refs, lang := ruleruntime.ResolveLanguageDefaults(sf.FileName().AsString(), rule.LanguageOptions{})
	ctx := rule.RuleContext{
		SourceFile: sf,
		Globals:    rule.NewGlobals(lang, globalsInit, nil, nil, nil),
		Refs:       ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, refs),
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		listeners := NoConstantBinaryExpressionRule.Run(ctx, nil)
		dispatchListenersBench(sf, listeners)
	}
}
