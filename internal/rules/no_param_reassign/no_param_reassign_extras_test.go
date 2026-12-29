package no_param_reassign

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoParamReassignExtras(t *testing.T) {
	// Build a deeply nested function chain (30 levels) with inner shadowing
	// and outer reassignment to verify RefStore resolution parity.
	var deepValid strings.Builder
	for i := range 30 {
		fmt.Fprintf(&deepValid, "function f%d(a%d, shared) {\n  const x%d = a%d + shared;\n", i, i, i, i)
	}
	deepValid.WriteString("  { let shared = 1; shared = 2; }\n")
	for range 30 {
		deepValid.WriteString("}\n")
	}

	var deepInvalid strings.Builder
	for i := range 30 {
		fmt.Fprintf(&deepInvalid, "function f%d(a%d) {\n", i, i)
	}
	deepInvalid.WriteString("  a0 = 1;\n  a29 = 2;\n")
	for range 30 {
		deepInvalid.WriteString("}\n")
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoParamReassignRule,
		[]rule_tester.ValidTestCase{
			{Code: deepValid.String()},
			// Bodyless function declarations, overloads, and abstract methods.
			{Code: `declare function f(a: number): void;`},
			{Code: `abstract class A { abstract m(a: number): void; }`},
			{Code: `class C { m(a: number): void; m(a: string): void; m(a: number | string) { return a; } }`},
			// TypeScript `this` pseudo-parameter does not confuse RefStore resolution.
			{Code: `function f(this: { x: number }, a: number) { this.x = a; }`, Options: []any{map[string]any{"props": true}}},
			// Type query inside assertion is not a runtime property modification.
			{Code: `function f(a: { x: number }) { const obj: unknown = {}; (obj as typeof a).x = 1; }`, Options: []any{map[string]any{"props": true}}},
			// Constructor parameter property ignored by exact name and regex.
			{
				Code: `class C { constructor(public acc: { x: number }, private draftObj: { y: number }) { acc.x = 1; draftObj.y = 2; } }`,
				Options: []any{map[string]any{
					"props":                               true,
					"ignorePropertyModificationsFor":      []any{"acc"},
					"ignorePropertyModificationsForRegex": []any{"^draft"},
				}},
			},
			// Shadowing by named function expression and class expression.
			{Code: `function f(a) { const g = function a() { a = 1; }; const C = class a { m() { a = 2; } }; return [g, C]; }`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: deepInvalid.String(),
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParam", Line: 31, Column: 3},
					{MessageId: "assignmentToFunctionParam", Line: 32, Column: 3},
				},
			},
			// Out-of-order parameter reassignments still report in source order.
			{
				Code: `function f(a, b, c) { c = 1; a = 2; b = 3; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 23},
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 30},
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 37},
				},
			},
			// Constructor parameter property modification with props: true.
			{
				Code:    `class C { constructor(public a: { x: number }) { a.x = 1; } }`,
				Options: []any{map[string]any{"props": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParamProp", Line: 1, Column: 50},
				},
			},
			// Parameter default mutating an outer parameter when inner body shadows it with let.
			{
				Code: `function outer(a) { function inner(b = (a = 1)) { let a = 2; a = 3; return [a, b]; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 41},
				},
			},
			// TypeScript `this` pseudo-parameter alongside a reassigned real parameter.
			{
				Code: `function f(this: unknown, a: number) { a = 1; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 40},
				},
			},
			// Duplicate sloppy-mode parameter names report once per reassignment.
			{
				Code:     `function f(a, a) { a = 1; }`,
				FileName: "sloppy.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 20},
				},
			},
			// Nested destructured parameters with default values and property mutation.
			{
				Code:    `function f({ a, b: [c = 1] }, d = (a.x = 2)) { c = 3; return d; }`,
				Options: []any{map[string]any{"props": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignmentToFunctionParamProp", Line: 1, Column: 36},
					{MessageId: "assignmentToFunctionParam", Line: 1, Column: 48},
				},
			},
		},
	)
}

func TestNoParamReassignOptionsCacheReuse(t *testing.T) {
	t.Parallel()

	source := `function f(acc, target) { acc.x = 1; target.y = 2; }`
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/cache.ts", PathKey: "/cache.ts"}, source, core.ScriptKindTS)
	binder.BindSourceFile(file)

	opts := []any{map[string]any{
		"props":                               true,
		"ignorePropertyModificationsFor":      []any{"acc"},
		"ignorePropertyModificationsForRegex": []any{"^ignored"},
	}}

	var optCache rule.OptionCache
	for range 3 {
		fileCache := rule.NewFileCache()
		fileCache.Options = &optCache
		var got []rule.RuleDiagnostic
		ctx := (rule.RuleContext{
			SourceFile: file,
			Refs:       ruleruntime.NewRefStore(file, nil, nil, ruleruntime.RefStoreInit{}),
		}).WithFileCache(fileCache).WithReporter(NoParamReassignRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
			got = append(got, d)
		})
		listeners := NoParamReassignRule.Run(ctx, opts)
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(walk)
			return false
		}
		walk(file.AsNode())
		if len(got) != 1 || got[0].Message.Id != "assignmentToFunctionParamProp" {
			t.Fatalf("diagnostics = %#v, want 1 assignmentToFunctionParamProp", got)
		}
	}
}

// TestNoParamReassignFallbackParityWithoutRefs verifies that the subtree
// fallback path used when ctx.Refs is nil skips type-only/type-query positions
// identically to the RefStore path.
func TestNoParamReassignFallbackParityWithoutRefs(t *testing.T) {
	t.Parallel()

	source := `function f(a: { x: number }, b: { x: number }) {
  const obj: unknown = {};
  (obj as typeof a).x = 1;
  b.x = 2;
}`
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/fallback.ts", PathKey: "/fallback.ts"}, source, core.ScriptKindTS)
	binder.BindSourceFile(file)

	opts := []any{map[string]any{"props": true}}
	var got []rule.RuleDiagnostic
	ctx := (rule.RuleContext{
		SourceFile: file,
	}).WithReporter(NoParamReassignRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
		got = append(got, d)
	})

	listeners := NoParamReassignRule.Run(ctx, opts)
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if fn := listeners[n.Kind]; fn != nil {
			fn(n)
		}
		n.ForEachChild(walk)
		return false
	}
	walk(file.AsNode())

	if len(got) != 1 || got[0].Message.Id != "assignmentToFunctionParamProp" ||
		got[0].Message.Description != "Assignment to property of function parameter 'b'." {
		t.Fatalf("fallback diagnostics = %#v, want 1 assignmentToFunctionParamProp for 'b'", got)
	}
}

// TestNoParamReassignWideDestructuring verifies that parameter deduplication
// promotes past the inline buffer and shares the symbol set across both plain
// and destructured parameters with exact diagnostics and no duplicates.
func TestNoParamReassignWideDestructuring(t *testing.T) {
	t.Parallel()

	const destructuredCount = 300
	var names []string
	for i := range destructuredCount {
		names = append(names, fmt.Sprintf("p%d", i))
	}

	// Mix plain parameters before and after a wide destructured parameter list
	// so parameter tracking promotes past the inline buffer and reports writes
	// across all parameter positions in source order.
	source := fmt.Sprintf(
		"function wide(first, { %s }, last) {\n  p299 = 1;\n  first = 2;\n  p0 = 3;\n  last.x = 4;\n}\n",
		strings.Join(names, ", "),
	)
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/wide.js", PathKey: "/wide.js"}, source, core.ScriptKindJS)
	binder.BindSourceFile(file)

	var got []rule.RuleDiagnostic
	ctx := (rule.RuleContext{
		SourceFile: file,
		Refs:       ruleruntime.NewRefStore(file, nil, nil, ruleruntime.RefStoreInit{}),
	}).WithReporter(NoParamReassignRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
		got = append(got, d)
	})

	listeners := NoParamReassignRule.Run(ctx, []any{map[string]any{"props": true}})
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if fn := listeners[n.Kind]; fn != nil {
			fn(n)
		}
		n.ForEachChild(walk)
		return false
	}
	walk(file.AsNode())

	want := []struct {
		id   string
		desc string
	}{
		{"assignmentToFunctionParam", "Assignment to function parameter 'p299'."},
		{"assignmentToFunctionParam", "Assignment to function parameter 'first'."},
		{"assignmentToFunctionParam", "Assignment to function parameter 'p0'."},
		{"assignmentToFunctionParamProp", "Assignment to property of function parameter 'last'."},
	}
	if len(got) != len(want) {
		t.Fatalf("wide destructuring diagnostics = %d (%#v), want %d", len(got), got, len(want))
	}
	for i, w := range want {
		if got[i].Message.Id != w.id || got[i].Message.Description != w.desc {
			t.Errorf("diagnostic[%d] = (%s, %q), want (%s, %q)", i, got[i].Message.Id, got[i].Message.Description, w.id, w.desc)
		}
	}
}

func TestParamSymbolSetDeduplication(t *testing.T) {
	t.Parallel()

	symbols := make([]*ast.Symbol, seenInlineCap+8)
	for i := range symbols {
		symbols[i] = new(ast.Symbol)
	}

	var seen paramSymbolSet

	// Fill the inline buffer without promoting to a map.
	for i := range seenInlineCap {
		if !seen.add(symbols[i]) {
			t.Fatalf("inline add(%d) = false, want true", i)
		}
		if seen.set != nil {
			t.Fatalf("promoted prematurely at count %d", i+1)
		}
	}

	// Reinserting pointers already in the inline buffer must return false and
	// must not trigger map promotion even at exact inline capacity.
	for _, idx := range []int{0, seenInlineCap / 2, seenInlineCap - 1} {
		if seen.add(symbols[idx]) {
			t.Fatalf("inline duplicate add(%d) = true, want false", idx)
		}
		if seen.set != nil {
			t.Fatalf("duplicate inline add(%d) triggered promotion", idx)
		}
	}

	// Adding one more unique symbol promotes the inline buffer to a map.
	if !seen.add(symbols[seenInlineCap]) {
		t.Fatal("promotion add = false, want true")
	}
	if seen.set == nil {
		t.Fatal("expected map promotion after exceeding inline capacity")
	}
	if len(seen.set) != seenInlineCap+1 {
		t.Fatalf("promoted map len = %d, want %d", len(seen.set), seenInlineCap+1)
	}

	// Pointers originally inserted into the inline buffer and the promotion
	// symbol must both deduplicate after promotion.
	for _, idx := range []int{0, seenInlineCap / 2, seenInlineCap - 1, seenInlineCap} {
		if seen.add(symbols[idx]) {
			t.Fatalf("post-promotion duplicate add(%d) = true, want false", idx)
		}
	}

	// Subsequent unique insertions succeed and deduplicate in map mode.
	for i := seenInlineCap + 1; i < len(symbols); i++ {
		if !seen.add(symbols[i]) {
			t.Fatalf("post-promotion add(%d) = false, want true", i)
		}
	}
	for _, idx := range []int{0, seenInlineCap - 1, seenInlineCap, len(symbols) - 1} {
		if seen.add(symbols[idx]) {
			t.Fatalf("final duplicate add(%d) = true, want false", idx)
		}
	}
	if len(seen.set) != len(symbols) {
		t.Fatalf("final map len = %d, want %d", len(seen.set), len(symbols))
	}
}
