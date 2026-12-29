package utils

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

func parseAnalysisCacheFixture() *ast.SourceFile {
	return parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: "/shared-analysis.test.ts",
			PathKey:  "/shared-analysis.test.ts",
		},
		`test("case", () => {});`,
		core.ScriptKindTS,
	)
}

func TestGetRstestCallAnalysisSharesWithinFileCache(t *testing.T) {
	sourceFile := parseAnalysisCacheFixture()
	cache := rule.NewFileCache()
	first := GetRstestCallAnalysis(rule.RuleContext{
		SourceFile: sourceFile,
		Settings:   map[string]interface{}{"owner": "first"},
	}.WithFileCache(cache))
	second := GetRstestCallAnalysis(rule.RuleContext{
		SourceFile: sourceFile,
		Settings:   map[string]interface{}{"owner": "second"},
	}.WithFileCache(cache))
	if first != second {
		t.Fatal("contexts for one file did not share their analysis")
	}
	if first.ctx.Settings != nil {
		t.Fatal("shared analysis retained rule-specific context fields")
	}
}

func TestGetRstestCallAnalysisSeparatesFileCaches(t *testing.T) {
	sourceFile := parseAnalysisCacheFixture()
	first := GetRstestCallAnalysis(
		rule.RuleContext{SourceFile: sourceFile}.WithFileCache(rule.NewFileCache()),
	)
	second := GetRstestCallAnalysis(
		rule.RuleContext{SourceFile: sourceFile}.WithFileCache(rule.NewFileCache()),
	)
	if first == second {
		t.Fatal("different file caches shared an analysis")
	}
}

func TestGetRstestCallAnalysisWithoutFileCache(t *testing.T) {
	ctx := rule.RuleContext{SourceFile: parseAnalysisCacheFixture()}
	first := GetRstestCallAnalysis(ctx)
	second := GetRstestCallAnalysis(ctx)
	if first == second {
		t.Fatal("context without a file cache unexpectedly promised sharing")
	}
}

func TestGetRstestCallAnalysisDropsReporter(t *testing.T) {
	sourceFile := parseAnalysisCacheFixture()
	ctx := rule.RuleContext{
		SourceFile: sourceFile,
	}.WithFileCache(rule.NewFileCache()).WithReporter(
		"owner-rule",
		rule.SeverityWarning,
		func(rule.RuleDiagnostic) {},
	)
	analysis := GetRstestCallAnalysis(ctx)

	defer func() {
		if got := recover(); got != "rule: uninitialized RuleContext reporter" {
			t.Fatalf("analysis reporter panic = %v", got)
		}
	}()
	analysis.ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{})
}

func TestRstestCallAnalysisCachesSymbolIsRebound(t *testing.T) {
	code := `
import * as api from '@rstest/core';
let mutableNs = require('@rstest/core');
mutableNs = customRunner;
api.test('one', () => {});
api.test('two', () => {});
mutableNs.test('three', () => {});
mutableNs.test('four', () => {});
`
	sourceFile := parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: "/rebound-cache.test.ts",
			PathKey:  "/rebound-cache.test.ts",
		},
		code,
		core.ScriptKindTS,
	)
	binder.BindSourceFile(sourceFile)
	refs := ruleruntime.NewRefStore(sourceFile, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{})
	ctx := rule.RuleContext{
		SourceFile: sourceFile,
		Refs:       refs,
	}
	analysis := newRstestCallAnalysis(ctx)

	var apiSym, mutableSym *ast.Symbol
	var calls []*ast.Node
	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			calls = append(calls, node)
		}
		if node.Kind == ast.KindIdentifier {
			switch node.AsIdentifier().Text {
			case "api":
				if apiSym == nil {
					apiSym = refs.Resolve(node)
				}
			case "mutableNs":
				if mutableSym == nil {
					mutableSym = refs.Resolve(node)
				}
			}
		}
		return node.ForEachChild(walk)
	}
	sourceFile.AsNode().ForEachChild(walk)

	if apiSym == nil || mutableSym == nil {
		t.Fatalf("expected symbols for api (%v) and mutableNs (%v)", apiSym, mutableSym)
	}

	parsedCount := 0
	for _, call := range calls {
		if analysis.ParseFnCall(call) != nil {
			parsedCount++
		}
	}
	if parsedCount != 2 {
		t.Fatalf("parsed %d fn calls, want 2", parsedCount)
	}

	if rebound, cached := analysis.reboundSymbols[apiSym]; !cached || rebound {
		t.Fatalf("expected apiSym negative cache entry (cached=true, rebound=false), got cached=%t rebound=%t", cached, rebound)
	}
	if rebound, cached := analysis.reboundSymbols[mutableSym]; !cached || !rebound {
		t.Fatalf("expected mutableSym positive cache entry (cached=true, rebound=true), got cached=%t rebound=%t", cached, rebound)
	}

	// Clearing Refs proves subsequent queries hit the memoized map rather than rescanning.
	analysis.ctx.Refs = nil
	if analysis.symbolIsRebound(apiSym) {
		t.Fatal("cached apiSym should remain false")
	}
	if !analysis.symbolIsRebound(mutableSym) {
		t.Fatal("cached mutableSym should remain true")
	}
}

func TestGetRstestCallAnalysisSharesFileScopedStaticEvaluator(t *testing.T) {
	sourceFile := parseAnalysisCacheFixture()
	cache := rule.NewFileCache()
	ctx := rule.RuleContext{
		SourceFile:      sourceFile,
		LanguageOptions: rule.LanguageOptions{SourceType: "script"},
		Globals: rule.NewGlobals(
			rule.LanguageOptions{SourceType: "script"},
			rule.GlobalsInit{},
			map[string]rule.GlobalAccess{"String": rule.GlobalAccessOff},
			nil,
			nil,
		),
	}.WithFileCache(cache).WithReporter("owner-rule", rule.SeverityError, func(rule.RuleDiagnostic) {})

	analysis := GetRstestCallAnalysis(ctx)
	if analysis.staticStringEvaluator() != rulectx.ForWithCallEscapes(ctx) {
		t.Fatal("RstestCallAnalysis did not share per-file rulectx.ForWithCallEscapes evaluator")
	}
	if analysis.ctx.LanguageOptions.EffectiveSourceType() != "script" {
		t.Fatalf("analysis LanguageOptions = %q, want script", analysis.ctx.LanguageOptions.EffectiveSourceType())
	}
	if analysis.ctx.Globals.Access("String").IsDeclared() {
		t.Fatal("analysis dropped configured Globals")
	}
}

func TestRstestCallAnalysisIsLazyAndSkipsNonRstestFiles(t *testing.T) {
	t.Parallel()

	testSF := parseAnalysisCacheFixture()
	analysis := GetRstestCallAnalysis(rule.RuleContext{SourceFile: testSF}.WithFileCache(rule.NewFileCache()))
	if analysis.indexed || analysis.candidates != nil || analysis.fnCalls != nil || analysis.expectCalls != nil {
		t.Fatal("GetRstestCallAnalysis eagerly indexed or allocated maps before first query")
	}

	plainSF := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/plain.ts", PathKey: "/plain.ts"},
		`export function add(a: number, b: number) { return a + b; } add(1, 2);`,
		core.ScriptKindTS,
	)
	plain := GetRstestCallAnalysis(rule.RuleContext{SourceFile: plainSF}.WithFileCache(rule.NewFileCache()))
	var call *ast.Node
	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if call == nil && node.Kind == ast.KindCallExpression {
			call = node
			return true
		}
		return node.ForEachChild(walk)
	}
	plainSF.AsNode().ForEachChild(walk)
	if call == nil {
		t.Fatal("expected add(1, 2) call")
	}
	if plain.ParseFnCall(call) != nil || plain.IsExpectCall(call) || plain.IsAssertCall(call) {
		t.Fatal("non-rstest file unexpectedly matched Rstest API")
	}
	if plain.mayContainRstest || plain.candidates != nil || plain.fnCalls != nil || plain.calls != nil {
		t.Fatal("non-rstest file unexpectedly ran source-file indexing")
	}
}

func TestRstestCallAnalysisAliasPropagationLinearTime(t *testing.T) {
	t.Parallel()

	const n = 2000
	var sb strings.Builder
	sb.WriteString("import { test as rootTest, expect as rootExpect } from '@rstest/core';\n")
	// Reverse order: a0 -> a1 -> ... -> a{n-1} -> rootTest/rootExpect.
	for i := range n - 1 {
		fmt.Fprintf(&sb, "const t%d = t%d;\nconst e%d = e%d;\n", i, i+1, i, i+1)
	}
	fmt.Fprintf(&sb, "const t%d = rootTest;\nconst e%d = rootExpect;\n", n-1, n-1)

	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/alias-chain.test.ts", PathKey: "/alias-chain.test.ts"},
		sb.String(),
		core.ScriptKindTS,
	)
	start := time.Now()
	analysis := newRstestCallAnalysis(rule.RuleContext{SourceFile: sf})
	analysis.ensureIndexed()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("alias propagation took %v; expected O(A) time", elapsed)
	}
	if analysis.candidates["t0"]&rstestCandidateTest == 0 {
		t.Fatal("t0 did not receive rstestCandidateTest")
	}
	if analysis.candidates["e0"]&rstestCandidateExpect == 0 {
		t.Fatal("e0 did not receive rstestCandidateExpect")
	}
}

func TestRstestExpectCustomizationFastSkipsPlainTestFile(t *testing.T) {
	t.Parallel()

	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/standard.test.ts", PathKey: "/standard.test.ts"},
		`import { describe, expect, it } from '@rstest/core';
describe('math', () => {
  it('adds', () => {
    expect(1 + 1).toBe(2);
  });
});`,
		core.ScriptKindTS,
	)
	analysis := newRstestCallAnalysis(rule.RuleContext{SourceFile: sf})
	if analysis.IsExpectMatcherOverridden("toBe") || analysis.HasCustomEqualityTesters() {
		t.Fatal("standard test file unexpectedly reported expect customization")
	}
	if analysis.mayHaveExpectCustomization {
		t.Fatal("standard test file with direct expect() calls should not trigger full expect customization scan")
	}
}
