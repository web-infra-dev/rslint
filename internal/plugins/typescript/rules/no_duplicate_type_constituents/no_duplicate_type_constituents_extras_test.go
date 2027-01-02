package no_duplicate_type_constituents

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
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
	engine.LintSingleFile(engine.LintSingleFileOptions{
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
	engine.LintSingleFile(engine.LintSingleFileOptions{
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
		engine.LintSingleFile(engine.LintSingleFileOptions{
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

func TestHashTypeAstNodeParityAndLargeStructuralUnion(t *testing.T) {
	// Every pair of equivalent type AST nodes accepted by isSameTypeAstNode
	// must yield the exact same hashTypeAstNode digest.
	code := `
type Pair0 = ({ a: 1; readonly b?: string; m<T extends string = 'x'>(x: T, ...rest: number[]): void; [k: string]: unknown; (x: number): boolean; new <U>(u: U): U }) | { a: 1; readonly b?: string; m<T extends string = 'x'>(x: T, ...rest: number[]): void; [k: string]: unknown; (x: number): boolean; new <U>(u: U): U };
type Pair1 = ((new <T>(x: T) => T)) | (new <T>(x: T) => T);
type Pair2 = ((abstract new (x: number) => object)) | (abstract new (x: number) => object);
type Pair3 = (T extends U ? [a: string, b?: number, ...c: boolean[]] : readonly (keyof A.B<infer R>)[]) | (T extends U ? [a: string, b?: number, ...c: boolean[]] : readonly (keyof A.B<infer R>)[]);
type Pair4 = ({ +readonly [K in keyof T as string]-?: T[K] }) | { +readonly [K in keyof T as string]-?: T[K] };
type Pair5 = (import('mod').Foo<string>) | import('mod').Foo<string>;
type Pair6 = (typeof import('mod').Bar) | typeof import('mod').Bar;
type Pair7 = (typeof fn<number>) | typeof fn<number>;
type Pair8 = ((x: unknown) => asserts x is string) | ((x: unknown) => asserts x is string);
type Pair9 = (` + "`a${string}b${1n}c`" + `) | ` + "`a${string}b${1n}c`" + `;
type Pair10 = (-1 | -2n | true | false | null | undefined | void | never | any | unknown | symbol | bigint | object | this) | (-1 | -2n | true | false | null | undefined | void | never | any | unknown | symbol | bigint | object | this);
`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/hash_parity.ts",
		PathKey:  "/hash_parity.ts",
	}, code, core.ScriptKindTS)
	if len(sf.Diagnostics()) != 0 {
		t.Fatalf("unexpected parse diagnostics in hash parity fixture: %d", len(sf.Diagnostics()))
	}

	checked := 0
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindTypeAliasDeclaration {
			continue
		}
		aliasType := stmt.AsTypeAliasDeclaration().Type
		if aliasType.Kind != ast.KindUnionType {
			t.Fatalf("%s parsed as %v, want KindUnionType", stmt.Name().Text(), aliasType.Kind)
		}
		union := aliasType.AsUnionTypeNode()
		if union == nil || len(union.Types.Nodes) != 2 {
			continue
		}
		left, right := union.Types.Nodes[0], union.Types.Nodes[1]
		if !isSameTypeAstNode(sf, left, right) {
			t.Fatalf("expected %s constituents to match via isSameTypeAstNode", stmt.Name().Text())
		}
		memo := make(map[*ast.Node]uint64)
		hl, hr := hashTypeAstNode(sf, left, nil), hashTypeAstNode(sf, right, nil)
		if hl != hr {
			t.Fatalf("%s: direct hashTypeAstNode mismatch: %d != %d", stmt.Name().Text(), hl, hr)
		}
		ml, mr := hashTypeAstNode(sf, left, memo), hashTypeAstNode(sf, right, memo)
		if ml != hl || mr != hr {
			t.Fatalf("%s: memoized hashTypeAstNode mismatch: (%d,%d) != (%d,%d)", stmt.Name().Text(), ml, mr, hl, hr)
		}
		checked++
	}
	if checked != 11 {
		t.Fatalf("expected 11 parity pairs checked, got %d", checked)
	}

	// Verify memo short-circuiting: pre-seeding a child node's digest in memo
	// must be observed by its parent without re-hashing the child subtree.
	sentinelSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/memo_sentinel.ts",
		PathKey:  "/memo_sentinel.ts",
	}, "type S = { child: { leaf: number } };\n", core.ScriptKindTS)
	rootLiteral := sentinelSF.Statements.Nodes[0].AsTypeAliasDeclaration().Type
	childProp := rootLiteral.AsTypeLiteralNode().Members.Nodes[0]
	childLiteral := childProp.AsPropertySignatureDeclaration().Type
	baseHash := hashTypeAstNode(sentinelSF, rootLiteral, nil)
	seededMemo := map[*ast.Node]uint64{childLiteral: 0xdeadbeefcafebabe}
	if seededHash := hashTypeAstNode(sentinelSF, rootLiteral, seededMemo); seededHash == baseHash {
		t.Fatal("expected hashTypeAstNode to short-circuit on memoized child entry")
	}

	// File without '|' or '&' returns nil listeners immediately.
	plainSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/plain.ts",
		PathKey:  "/plain.ts",
	}, "export type Foo = { a: string; b: number };\n", core.ScriptKindTS)
	if listeners := NoDuplicateTypeConstituentsRule.Run(rule.RuleContext{SourceFile: plainSF}, nil); listeners != nil {
		t.Fatalf("expected nil listeners for file without union/intersection operators, got %d", len(listeners))
	}

	// Verify structuralDedupState directly:
	// - 1-2 candidates of the same kind compare directly via isSameTypeAstNode
	//   with 0 hashing and 0 hash-map allocations;
	// - 3rd candidate promotes to hash buckets backed by fileHashMemo;
	// - spilling a promoted inline slot when another AST kind arrives preserves
	//   the promoted hash buckets for subsequent candidates of the first kind.
	kindTestSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/dedup_state.ts",
		PathKey:  "/dedup_state.ts",
	}, "type T = { a: 1 } | { a: 2 } | { a: 3 } | (() => void) | { a: 1 };\n", core.ScriptKindTS)
	kindUnion := kindTestSF.Statements.Nodes[0].AsTypeAliasDeclaration().Type.AsUnionTypeNode()
	var unitMemo map[*ast.Node]uint64
	dedup := structuralDedupState{fileHashMemo: &unitMemo}
	nodes := kindUnion.Types.Nodes
	// 1st TypeLiteral
	if dup, h, hashed := dedup.findDuplicate(kindTestSF, nodes[0], nodes[0].Kind); dup != nil || hashed {
		t.Fatalf("1st TypeLiteral unexpectedly matched or hashed: dup=%v hashed=%v", dup, hashed)
	} else {
		dedup.record(nodes[0], nodes[0].Kind, h, hashed)
	}
	// 2nd distinct TypeLiteral: direct isSameTypeAstNode check, still no hashing
	if dup, h, hashed := dedup.findDuplicate(kindTestSF, nodes[1], nodes[1].Kind); dup != nil || hashed {
		t.Fatalf("2nd distinct TypeLiteral unexpectedly matched or hashed: dup=%v hashed=%v", dup, hashed)
	} else {
		dedup.record(nodes[1], nodes[1].Kind, h, hashed)
	}
	if dedup.byHash != nil || unitMemo != nil {
		t.Fatal("expected zero hashing and nil hash map for 2 distinct TypeLiterals")
	}
	// 3rd TypeLiteral: promotes inline slot to hash buckets
	if dup, h, hashed := dedup.findDuplicate(kindTestSF, nodes[2], nodes[2].Kind); dup != nil || !hashed {
		t.Fatalf("3rd TypeLiteral should promote and hash: dup=%v hashed=%v", dup, hashed)
	} else {
		dedup.record(nodes[2], nodes[2].Kind, h, hashed)
	}
	if dedup.byHash == nil || unitMemo == nil {
		t.Fatal("expected hash map and file memo to be populated on 3rd TypeLiteral")
	}
	// FunctionType arrives after inline TypeLiteral was promoted: spills to byKind
	if dup, h, hashed := dedup.findDuplicate(kindTestSF, nodes[3], nodes[3].Kind); dup != nil || hashed {
		t.Fatalf("1st FunctionType unexpectedly matched or hashed: dup=%v hashed=%v", dup, hashed)
	} else {
		dedup.record(nodes[3], nodes[3].Kind, h, hashed)
	}
	// 4th TypeLiteral duplicates 1st TypeLiteral after spill
	if dup, _, hashed := dedup.findDuplicate(kindTestSF, nodes[4], nodes[4].Kind); dup != nodes[0] || !hashed {
		t.Fatalf("duplicate TypeLiteral after spill should match 1st: dup=%v hashed=%v", dup, hashed)
	}

	// Build flat 400-member union, depth-128 nested nullable union, depth-128
	// 2-branch `{ error: string } | { data: ... }` union, and depth-128
	// 3-branch `{ a: string } | { b: number } | { data: ... }` union.
	var sb strings.Builder
	sb.WriteString("export type BigStruct =\n")
	for i := range 400 {
		if i > 0 {
			sb.WriteString(" | ")
		}
		fmt.Fprintf(&sb, "{ f%d: number }", i)
	}
	uniqueCode := sb.String() + ";\n"
	dupCode := sb.String() + " | { f0: number };\n"

	buildNestedUnion := func(prefix, leaf string, depth int) string {
		var b strings.Builder
		b.WriteString("export type Nested = ")
		for range depth {
			b.WriteString(prefix)
		}
		b.WriteString(leaf)
		for range depth {
			b.WriteString(" }")
		}
		b.WriteString(";\n")
		return b.String()
	}

	const nestedDepth = 128
	nestedNullableUnique := buildNestedUnion("null | { child: ", "number", nestedDepth)
	nestedNullableDup := buildNestedUnion("null | { child: ", "null | { leaf: number } | { leaf: number }", nestedDepth)
	nested2BranchUnique := buildNestedUnion("{ error: string } | { data: ", "string", nestedDepth)
	nested2BranchDup := buildNestedUnion("{ error: string } | { data: ", "{ a: number } | { a: number }", nestedDepth)
	nested3BranchUnique := buildNestedUnion("{ a: string } | { b: number } | { data: ", "string", nestedDepth)
	nested3BranchDup := buildNestedUnion("{ a: string } | { b: number } | { data: ", "{ a: number } | { b: string } | { a: number }", nestedDepth)

	countAstNodes := func(root *ast.Node) int {
		n := 0
		var walk ast.Visitor
		walk = func(node *ast.Node) bool {
			n++
			return node.ForEachChild(walk)
		}
		walk(root)
		return n
	}

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	for _, tc := range []struct {
		name         string
		code         string
		wantDiags    int
		expectNoMemo bool
		expectLinear bool
	}{
		{name: "unique", code: uniqueCode, wantDiags: 0, expectLinear: true},
		{name: "duplicate", code: dupCode, wantDiags: 1, expectLinear: true},
		{name: "nested_nullable_unique", code: nestedNullableUnique, wantDiags: 0, expectNoMemo: true},
		{name: "nested_nullable_duplicate", code: nestedNullableDup, wantDiags: 1, expectNoMemo: true},
		{name: "nested_2branch_unique", code: nested2BranchUnique, wantDiags: 0, expectNoMemo: true},
		{name: "nested_2branch_duplicate", code: nested2BranchDup, wantDiags: 1, expectNoMemo: true},
		{name: "nested_3branch_unique", code: nested3BranchUnique, wantDiags: 0, expectLinear: true},
		{name: "nested_3branch_duplicate", code: nested3BranchDup, wantDiags: 1, expectLinear: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prog, testSF, err := helper.CreateTestProgram(tc.code, "struct-"+tc.name+".ts", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			var diagnostics []rule.RuleDiagnostic
			var fileHashMemo map[*ast.Node]uint64
			nestedReuseChecks := 0
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program: lintprogram.NewFromCompiler(prog),
				File:    testSF.FileName().AsString(),
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     NoDuplicateTypeConstituentsRule.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							listeners := buildListenersWithHashMemo(ctx, true, true, &fileHashMemo)
							if tc.name != "nested_3branch_unique" {
								return listeners
							}
							origUnion := listeners[ast.KindUnionType]
							unionsSeen := 0
							listeners[ast.KindUnionType] = func(node *ast.Node) {
								unionsSeen++
								if unionsSeen == 1 {
									origUnion(node)
									return
								}
								// After the outermost union hashes the full nested
								// subtree into fileHashMemo, replace each inner
								// constituent's memo entry with a sentinel digest
								// and assert it survives the nested visit unchanged
								// (proving cached hashes are reused rather than
								// recomputed, overwritten, or cleared).
								members := node.AsUnionTypeNode().Types.Nodes
								sentinels := make([]uint64, len(members))
								for i, m := range members {
									origHash, ok := fileHashMemo[m]
									if !ok {
										t.Fatalf("nested union %d member %d missing from shared fileHashMemo", unionsSeen, i)
									}
									sentinels[i] = origHash ^ 0x5555555555555555
									fileHashMemo[m] = sentinels[i]
								}
								origUnion(node)
								for i, m := range members {
									if got, ok := fileHashMemo[m]; !ok || got != sentinels[i] {
										t.Fatalf("nested union %d member %d memo sentinel was not preserved: ok=%v got=%x want=%x", unionsSeen, i, ok, got, sentinels[i])
									}
								}
								nestedReuseChecks++
							}
							return listeners
						},
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
				},
			})
			if len(diagnostics) != tc.wantDiags {
				t.Fatalf("%s: got %d diagnostics, want %d", tc.name, len(diagnostics), tc.wantDiags)
			}
			if tc.name == "nested_3branch_unique" && nestedReuseChecks != nestedDepth-1 {
				t.Fatalf("nested_3branch_unique: checked memo reuse on %d nested unions, want %d", nestedReuseChecks, nestedDepth-1)
			}
			if tc.expectNoMemo && fileHashMemo != nil {
				t.Fatalf("%s: expected 0 hash visits (nil fileHashMemo), got %d memoized nodes", tc.name, len(fileHashMemo))
			}
			if tc.expectLinear {
				totalNodes := countAstNodes(testSF.AsNode())
				if len(fileHashMemo) == 0 || len(fileHashMemo) > totalNodes {
					t.Fatalf("%s: expected 0 < memoized nodes (%d) <= total AST nodes (%d)", tc.name, len(fileHashMemo), totalNodes)
				}
			}
		})
	}
}
