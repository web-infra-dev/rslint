package no_duplicate_type_constituents

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDuplicateTypeConstituentsExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoDuplicateTypeConstituentsRule, []rule_tester.ValidTestCase{
		// Differing template literal types inside anonymous object types
		{Code: "type T = { a: `foo${string}` } | { a: `bar${string}` };"},
		{Code: "type T = { a: `foo${string}` } | { a: `foo${number}` };"},
		{Code: "type T = { a: `a${string}b${number}c` } | { a: `a${string}x${number}c` };"},
		{Code: "type T = `foo${string}` | `bar${string}`;"},
		// Unresolved / error types remain ignored (matching existing tests)
		{Code: "type T = UnknownA | UnknownA;"},
		{Code: "type T = UnknownA | UnknownB;"},
		// Distinct anonymous array / generic / tuple constituents
		{Code: "type T = { a: 1 }[] | { a: 2 }[];"},
		{Code: "type T = Set<{ a: 1 }> | Set<{ a: 2 }>;"},
		{Code: "type T = [a: string] | [b: string];"},
		// Distinct instantiated TypeQuery constituents
		{Code: "declare function id<T>(x: T): T; type T = typeof id<string> | typeof id<number>;"},
		// Non-duplicate anonymous/structural type constituents differing in modifiers, optionality, or operator
		{Code: "type T = { a: string } | { a?: string };"},
		{Code: "type T = { readonly a: string } | { a: string };"},
		{Code: "type T = (<T extends string>() => T) | (<T = string>() => T);"},
		{Code: "type T = { +readonly [K in 'a']: number } | { [K in 'a']+?: number };"},
		{Code: "type T = (readonly string[]) | (keyof string[]);"},
	}, []rule_tester.InvalidTestCase{
		// Duplicate anonymous types containing template literal types
		{
			Code:   "type T = { a: `foo${string}` } | { a: `foo${string}` };",
			Output: []string{"type T = { a: `foo${string}` }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `foo${string}` }.",
				},
			},
		},
		{
			Code:   "type T = { a: `a${string}b${number}c` } | { a: `a${string}b${number}c` };",
			Output: []string{"type T = { a: `a${string}b${number}c` }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `a${string}b${number}c` }.",
				},
			},
		},
		// Duplicate following a template-literal-bearing constituent (union & intersection)
		{
			Code:   "type U = { a: `foo${string}` } | { b: number } | { b: number };",
			Output: []string{"type U = { a: `foo${string}` } | { b: number }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { b: number }.",
				},
			},
		},
		{
			Code:   "type V = { a: `x${string}` } & { b: number } & { b: number };",
			Output: []string{"type V = { a: `x${string}` } & { b: number }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Intersection type constituent is duplicated with { b: number }.",
				},
			},
		},
		// Top-level template literal types
		{
			Code:   "type W = `foo${string}` | `foo${string}`;",
			Output: []string{"type W = `foo${string}`  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with `foo${string}`.",
				},
			},
		},
		// Parenthesized and leading-operator variants
		{
			Code:   "type P = ({ a: `x${string}` }) | ({ a: `x${string}` });",
			Output: []string{"type P = ({ a: `x${string}` })  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `x${string}` }.",
				},
			},
		},
		{
			Code:   "type L = | { a: `x${string}` } | { a: `x${string}` };",
			Output: []string{"type L = | { a: `x${string}` }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `x${string}` }.",
				},
			},
		},
		// Duplicate at index 0 of a parenthesized inner union (triggers forward separator scan)
		{
			Code:   "type N = { a: `x${string}` } | ({ a: `x${string}` } | number);",
			Output: []string{"type N = { a: `x${string}` } | (  number);"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `x${string}` }.",
				},
			},
		},
		{
			Code:   "type Q = (string) | (string);",
			Output: []string{"type Q = (string)  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with string.",
				},
			},
		},
		// Anonymous structural types nested inside arrays, generics, readonly, tuples, intersections
		{
			Code:   "type T = { a: 1 }[] | { a: 1 }[];",
			Output: []string{"type T = { a: 1 }[]  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: 1 }[].",
				},
			},
		},
		{
			Code:   "type T = Set<{ a: 1 }> | Set<{ a: 1 }>;",
			Output: []string{"type T = Set<{ a: 1 }>  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with Set<{ a: 1 }>.",
				},
			},
		},
		{
			Code:   "type T = readonly { a: 1 }[] | readonly { a: 1 }[];",
			Output: []string{"type T = readonly { a: 1 }[]  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with readonly { a: 1 }[].",
				},
			},
		},
		{
			Code:   "type T = [{ a: 1 }] | [{ a: 1 }];",
			Output: []string{"type T = [{ a: 1 }]  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with [{ a: 1 }].",
				},
			},
		},
		{
			Code:   "type T = [a: string] | [a: string];",
			Output: []string{"type T = [a: string]  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with [a: string].",
				},
			},
		},
		{
			Code:   "type T = ({ a: 1 } & { b: 2 }) | ({ a: 1 } & { b: 2 });",
			Output: []string{"type T = ({ a: 1 } & { b: 2 })  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: 1 } & { b: 2 }.",
				},
			},
		},
		// Instantiated TypeQuery nodes allocate fresh non-interned checker types per AST node
		{
			Code:   "declare function id<T>(x: T): T; type T = typeof id<string> | typeof id<string>;",
			Output: []string{"declare function id<T>(x: T): T; type T = typeof id<string>  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with typeof id<string>.",
				},
			},
		},
		{
			Code:   "declare function id<T>(x: T): T; type T = typeof id<{ a: 1 }> | typeof id<{ a: 1 }>;",
			Output: []string{"declare function id<T>(x: T): T; type T = typeof id<{ a: 1 }>  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with typeof id<{ a: 1 }>.",
				},
			},
		},
		{
			Code:   "declare function id<T>(x: T): T; type T = (typeof id<string>)[] | (typeof id<string>)[];",
			Output: []string{"declare function id<T>(x: T): T; type T = (typeof id<string>)[]  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with (typeof id<string>)[].",
				},
			},
		},
		{
			Code:   "declare function id<T>(x: T): T; type T = Set<typeof id<string>> | Set<typeof id<string>>;",
			Output: []string{"declare function id<T>(x: T): T; type T = Set<typeof id<string>>  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with Set<typeof id<string>>.",
				},
			},
		},
		{
			Code:   "declare class Base<T> { x: T } type T = typeof Base<string> | typeof Base<string>;",
			Output: []string{"declare class Base<T> { x: T } type T = typeof Base<string>  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with typeof Base<string>.",
				},
			},
		},
		// Duplicate anonymous intersection, function type, parenthesized type, and leading-trivia message trimming
		{
			Code:   "type U = { a: string; b: number } & { a: string; b: number };",
			Output: []string{"type U = { a: string; b: number }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Intersection type constituent is duplicated with { a: string; b: number }.",
				},
			},
		},
		{
			Code:   "type F = (() => void) | (() => void);",
			Output: []string{"type F = (() => void)  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with () => void.",
				},
			},
		},
		{
			Code:   "type T = ({ a: string }) | { a: string };",
			Output: []string{"type T = ({ a: string })  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: string }.",
				},
			},
		},
		{
			Code:   "type T = string | string;",
			Output: []string{"type T = string  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with string.",
				},
			},
		},
		{
			Code:   "type U = /* keep */ string | string;",
			Output: []string{"type U = /* keep */ string  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with string.",
				},
			},
		},
	})
}

func buildLargeLiteralUnionCode(n int, appendDup bool) string {
	var sb strings.Builder
	sb.WriteString("type Large = ")
	for i := 1; i <= n; i++ {
		if i > 1 {
			sb.WriteString(" | ")
		}
		fmt.Fprintf(&sb, "'a%d'", i)
	}
	if appendDup {
		sb.WriteString(" | 'a1000'")
	}
	sb.WriteString(";\n")
	return sb.String()
}

func TestNoDuplicateTypeConstituentsLargeLiteralUnion(t *testing.T) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())

	// Distinct 2,000-literal union: every constituent is canonicalized by the
	// checker (needsAstStructuralDedup == false) and produces 0 diagnostics.
	code := buildLargeLiteralUnionCode(2000, false)
	prog, sf, err := helper.CreateTestProgram(code, "large-union.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}

	var unionNode *ast.Node
	var findUnion func(*ast.Node) bool
	findUnion = func(n *ast.Node) bool {
		if n.Kind == ast.KindUnionType {
			unionNode = n
			return true
		}
		return n.ForEachChild(findUnion)
	}
	sf.AsNode().ForEachChild(findUnion)
	if unionNode == nil {
		t.Fatal("expected union node")
	}
	for _, member := range unionNode.AsUnionTypeNode().Types.Nodes {
		if needsAstStructuralDedup(member) {
			t.Fatalf("literal constituent unexpectedly requires AST structural dedup: %v", member.Kind)
		}
	}

	var diagnostics []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(prog),
		File:    sf.FileName().AsString(),
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoDuplicateTypeConstituentsRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoDuplicateTypeConstituentsRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})
	if len(diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics for 2,000 distinct string literals, got %d", len(diagnostics))
	}

	// Duplicate at end of 2,000-literal union is still caught in O(1).
	dupCode := buildLargeLiteralUnionCode(2000, true)
	dupProg, dupSF, err := helper.CreateTestProgram(dupCode, "large-union-dup.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	diagnostics = nil
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(dupProg),
		File:    dupSF.FileName().AsString(),
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoDuplicateTypeConstituentsRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoDuplicateTypeConstituentsRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})
	if len(diagnostics) != 1 || diagnostics[0].Message.Id != "duplicate" {
		t.Fatalf("expected 1 duplicate diagnostic, got %+v", diagnostics)
	}
}

func BenchmarkNoDuplicateTypeConstituentsLargeLiteralUnion(b *testing.B) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	code := buildLargeLiteralUnionCode(2000, false)
	prog, sf, err := helper.CreateTestProgram(code, "bench-large-union.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	lp := lintprogram.NewFromCompiler(prog)
	fileName := sf.FileName().AsString()
	rules := []rule.ConfiguredRule{{
		Name:     NoDuplicateTypeConstituentsRule.Name,
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return NoDuplicateTypeConstituentsRule.Run(ctx, nil)
		},
	}}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var count int
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: lp,
			File:    fileName,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return rules
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(rule.RuleDiagnostic) { count++ },
			},
		})
		if count != 0 {
			b.Fatalf("expected 0 diagnostics, got %d", count)
		}
	}
}
