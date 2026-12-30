package new_for_builtins

import (
	"reflect"
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestDeferredReportsPreserveDiagnostics(t *testing.T) {
	source := `Array();
		new String();
		new Symbol();
		Date();
		Date(1);
		WebAssembly();`

	withoutEdits := runRuleForTest(t, source, rule.EditDemandNone)
	withEdits := runRuleForTest(t, source, rule.EditDemandAll)
	if len(withoutEdits) != len(withEdits) {
		t.Fatalf("diagnostic count without edits = %d, with edits = %d", len(withoutEdits), len(withEdits))
	}
	if len(withEdits) != 6 {
		t.Fatalf("diagnostic count = %d, want 6", len(withEdits))
	}

	for index := range withEdits {
		withoutEdit := withoutEdits[index]
		withEdit := withEdits[index]
		if withoutEdit.Range != withEdit.Range ||
			withoutEdit.Message.Id != withEdit.Message.Id ||
			withoutEdit.Message.Description != withEdit.Message.Description ||
			!reflect.DeepEqual(withoutEdit.Message.Data, withEdit.Message.Data) {
			t.Fatalf("diagnostic %d changed with edit demand", index)
		}
		if withoutEdit.FixesPtr != nil || withoutEdit.Suggestions != nil {
			t.Fatalf("diagnostic %d materialized edits with EditDemandNone", index)
		}
	}

	wantAutofix := []bool{true, false, true, true, false, false}
	wantSuggestion := []bool{false, false, false, false, true, false}
	for index, diagnostic := range withEdits {
		if got := diagnostic.FixesPtr != nil; got != wantAutofix[index] {
			t.Errorf("diagnostic %d autofix presence = %t, want %t", index, got, wantAutofix[index])
		}
		if got := diagnostic.Suggestions != nil; got != wantSuggestion[index] {
			t.Errorf("diagnostic %d suggestion presence = %t, want %t", index, got, wantSuggestion[index])
		}
	}

	disabled := runRuleForTest(
		t,
		"/* eslint-disable unicorn/new-for-builtins */\nArray();",
		rule.EditDemandAll,
	)
	if len(disabled) != 0 {
		t.Fatalf("disabled diagnostic count = %d, want 0", len(disabled))
	}
}

func TestDeferredCollectionPreservesBindingTiming(t *testing.T) {
	tests := []struct {
		name            string
		source          string
		wantDiagnostics int
	}{
		{
			name:   "default class shadows before declaration",
			source: "Array(); export default class Array {}",
		},
		{
			name:   "default function shadows before declaration",
			source: "Set(); export default function Set() {}",
		},
		{
			name:            "class expression name does not leak",
			source:          "WeakMap(); const Holder = class WeakMap {};",
			wantDiagnostics: 1,
		},
		{
			name:            "function expression name does not leak",
			source:          "Map(); const holder = function Map() {};",
			wantDiagnostics: 1,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			diagnostics := runRuleForTest(t, testCase.source, rule.EditDemandNone)
			if len(diagnostics) != testCase.wantDiagnostics {
				t.Fatalf("diagnostic count = %d, want %d", len(diagnostics), testCase.wantDiagnostics)
			}
		})
	}

	diagnostics := runRuleForTest(
		t,
		"unresolved(); function helper() {} helper(); const Alias = Array; Alias(); Map();",
		rule.EditDemandNone,
	)
	if len(diagnostics) != 2 {
		t.Fatalf("mixed diagnostic count = %d, want 2", len(diagnostics))
	}
	if diagnostics[0].Range.Pos() >= diagnostics[1].Range.Pos() {
		t.Fatal("deferred alias and direct diagnostics must stay in source order")
	}
}

func TestReferenceResolution(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   []string
	}{
		{
			name:   "global builtin",
			source: "Array();",
			want:   []string{"Array"},
		},
		{
			name:   "escaped global builtin",
			source: `\u0041\u0072\u0072\u0061\u0079();`,
			want:   []string{"Array"},
		},
		{
			name:   "local variable",
			source: "const Array = function() {}; Array();",
		},
		{
			name:   "exported local variable",
			source: "export const Array = function() {}; Array();",
		},
		{
			name:   "exported alias",
			source: "export const A = Array; A();",
			want:   []string{"Array"},
		},
		{
			name:   "hoisted variable",
			source: "function run() { Array(); var Array = function() {}; }",
		},
		{
			name:   "body var does not shadow parameter initializer",
			source: "function run(value = Array()) { var Array = function() {}; }",
			want:   []string{"Array"},
		},
		{
			name:   "destructured parameter",
			source: "function run({Array}) { Array(); }",
		},
		{
			name:   "parameter property shadows builtin",
			source: "class C { constructor(private Array: any) { Array(); } }",
		},
		{
			name:   "parameter property default alias",
			source: "class C { constructor(private a = Array) { a(); } }",
			want:   []string{"Array"},
		},
		{
			name:   "destructured catch binding",
			source: "try {} catch ({Array}) { Array(); }",
		},
		{
			name:   "switch clauses share lexical scope",
			source: "switch (value) { case 0: Array(); break; case 1: const Array = function() {}; }",
		},
		{
			name:   "local global object",
			source: "const globalThis = {Array() {}}; globalThis.Array();",
		},
		{
			name:   "destructured alias",
			source: "const {Array: A} = globalThis; A();",
			want:   []string{"Array"},
		},
		{
			name:   "type-only declaration does not block alias source",
			source: "const A = Array; interface Array {} A();",
			want:   []string{"Array"},
		},
		{
			name:   "later local global object blocks alias source",
			source: "function run() { const {Array: A} = globalThis; const globalThis = {}; A(); }",
		},
		{
			name: "inner shadow of alias",
			source: `const {Array: A} = globalThis;
				{ const A = function() {}; A(); }
				A();`,
			want: []string{"Array"},
		},
		{
			name:   "type-only declaration",
			source: "interface Map {} Map();",
			want:   []string{"Map"},
		},
		{
			name:   "runtime namespace declaration",
			source: "namespace Intl { export const local = 1; } Intl.DateTimeFormat();",
		},
		{
			name:   "type-only namespace declaration",
			source: "namespace Intl { export interface Local {} } Intl.DateTimeFormat();",
		},
		{
			name:   "runtime enum declaration",
			source: "enum Map {} Map();",
		},
		{
			name:   "default exported class self binding",
			source: "export default class Array { static run() { Array(); } }",
		},
		{
			name:   "default exported function self binding",
			source: "export default function Set() { Set(); }",
		},
		{
			name:   "named class expression self binding",
			source: "const Holder = class WeakMap { static run() { WeakMap(); } };",
		},
		{
			name:   "alias named like global object",
			source: "const {Array: window} = globalThis; window();",
			want:   []string{"Array"},
		},
		{
			name: "same alias spelling in disjoint scopes",
			source: `{ const {Array: A} = globalThis; A(); }
				{ const {Map: A} = globalThis; A(); }`,
			want: []string{"Array", "Map"},
		},
		{
			name:   "later local global object",
			source: "function run() { globalThis.Array(); const globalThis = {}; }",
		},
		{
			name:   "converging enforceNew tie-break follows upstream builtin order (Object before Array)",
			source: "let a = Object; a = Array; a();",
			want:   []string{"Object", "Array"},
		},
		{
			name:   "converging enforceNew tie-break follows upstream builtin order (Object before Date)",
			source: "let a = Date; a = Object; a();",
			want:   []string{"Object", "Date"},
		},
		{
			name:   "converging category tie-break orders enforceNew before disallowCallOrNew",
			source: "let a = Temporal.Now; a = Uint8Array; a();",
			want:   []string{"Uint8Array", "Temporal.Now"},
		},
		{
			name:   "converging globalThis properties follow category tie-break order",
			source: "let a = globalThis.Temporal.Now; a = globalThis.Array; a();",
			want:   []string{"Array", "Temporal.Now"},
		},
		{
			name:   "converging error builtins follow upstream builtin-errors.js order",
			source: "let a = AggregateError; a = EvalError; a();",
			want:   []string{"EvalError", "AggregateError"},
		},
		{
			name:   "converging SuppressedError follows TypeError",
			source: "let a = SuppressedError; a = TypeError; a();",
			want:   []string{"TypeError", "SuppressedError"},
		},
		{
			name:   "converging Intl precedes typed arrays",
			source: "let a = Float16Array; a = Intl.Collator; a();",
			want:   []string{"Intl.Collator", "Float16Array"},
		},
		{
			name:   "converging typed arrays follow upstream typed-array.js order",
			source: "let a = Float16Array; a = Int8Array; a();",
			want:   []string{"Int8Array", "Float16Array"},
		},
		{
			name:   "converging globalThis properties keep source arrival order",
			source: "let a = globalThis.Array; a = globalThis.Object; a();",
			want:   []string{"Array", "Object"},
		},
		{
			name:   "converging direct builtin precedes globalThis property",
			source: "let a = globalThis.Object; a = Array; a();",
			want:   []string{"Array", "Object"},
		},
		{
			name:   "converging direct disallowNew precedes globalThis disallowNew",
			source: "let a = globalThis.BigInt; a = Symbol; new a();",
			want:   []string{"Symbol", "BigInt"},
		},
		{
			name:   "same-root Intl members keep source arrival order",
			source: "let a = Intl.Segmenter; a = Intl.Collator; a();",
			want:   []string{"Intl.Segmenter", "Intl.Collator"},
		},
		{
			name:   "same-root Temporal members keep source arrival order",
			source: "let a = Temporal.ZonedDateTime; a = Temporal.Duration; a();",
			want:   []string{"Temporal.ZonedDateTime", "Temporal.Duration"},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got := resolveCallReferences(t, testCase.source, true)
			if !slices.Equal(got, testCase.want) {
				t.Fatalf("resolved references = %q, want %q", got, testCase.want)
			}
		})
	}

	t.Run("without ref store handles direct globals safely", func(t *testing.T) {
		got := resolveCallReferences(t, "Array(); function run(Array) { Array(); } globalThis.Map();", false)
		want := []string{"Array", "Map"}
		if !slices.Equal(got, want) {
			t.Fatalf("resolved references = %q, want %q", got, want)
		}
	})
}

func TestSourcePotentialReferenceGate(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   bool
	}{
		{
			name:   "unrelated identifiers",
			source: "const value = helper(item);",
		},
		{
			name:   "string and comment only",
			source: `const value = "Array"; // Promise`,
		},
		{
			name:   "property access only",
			source: `const obj = { Array: 1 }; obj.Array;`,
		},
		{
			name:   "direct builtin",
			source: "Array();",
			want:   true,
		},
		{
			name:   "escaped builtin",
			source: `\u0041\u0072\u0072\u0061\u0079();`,
			want:   true,
		},
		{
			name:   "alias source",
			source: "const Alias = Array; Alias();",
			want:   true,
		},
		{
			name:   "global object source",
			source: `globalThis["Array"]();`,
			want:   true,
		},
	}

	for _, testCase := range tests {
		for _, withScope := range []bool{false, true} {
			name := testCase.name
			if withScope {
				name += "/cached_scope"
			}
			t.Run(name, func(t *testing.T) {
				sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/new-for-builtins-gate-test.ts",
					PathKey:  tspath.PathKey("/new-for-builtins-gate-test.ts"),
				}, testCase.source, core.ScriptKindTS)
				binder.BindSourceFile(sourceFile)
				ctx := (rule.RuleContext{SourceFile: sourceFile}).WithFileCache(rule.NewFileCache())
				if withScope {
					_ = scopeanalysis.References(ctx, nil)
				}
				tracker := referencetracker.New(ctx)
				tracker.PreloadGlobalSet(preloadBuiltinNameSet)
				if got := tracker.HasAnyIndexedCandidates(); got != testCase.want {
					t.Fatalf("PreloadGlobalSet HasAnyIndexedCandidates() = %t, want %t", got, testCase.want)
				}
			})
		}
	}

	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/new-for-builtins-gate-fallback-test.ts",
		PathKey:  tspath.PathKey("/new-for-builtins-gate-fallback-test.ts"),
	}, `\u0041rray();`, core.ScriptKindTS) // cspell:disable-line
	binder.BindSourceFile(sourceFile)
	fallbackTracker := referencetracker.New((rule.RuleContext{SourceFile: sourceFile}).WithFileCache(rule.NewFileCache()))
	fallbackTracker.PreloadGlobalSet(preloadBuiltinNameSet)
	if !fallbackTracker.HasAnyIndexedCandidates() {
		t.Fatal("PreloadGlobalSet must match escaped identifier spellings")
	}

	if diags := runRuleForTest(t, `const value = "Array"; // Promise`, rule.EditDemandNone); len(diags) != 0 {
		t.Fatalf("string and comment only file produced %d diagnostics, want 0", len(diags))
	}

	// Converging WebAssembly member calls order enforceNew before disallowCallOrNew
	// and preserve source arrival order among members sharing a root and group.
	for _, tc := range []struct {
		source string
		want   []string
	}{
		{
			source: `let a = WebAssembly.JSTag; a = WebAssembly.Memory; a();`,
			want:   []string{"WebAssembly.Memory", "WebAssembly.JSTag"},
		},
		{
			source: `let a = WebAssembly.RuntimeError; a = WebAssembly.Module; a();`,
			want:   []string{"WebAssembly.RuntimeError", "WebAssembly.Module"},
		},
		{
			source: `let a = WebAssembly.JSTag; a = WebAssembly; a();`,
			want:   []string{"WebAssembly.JSTag", "WebAssembly"},
		},
		{
			source: `let a = WebAssembly.JSTag; a = WebAssembly; new a();`,
			want:   []string{"WebAssembly.JSTag", "WebAssembly"},
		},
	} {
		waDiags := runRuleForTest(t, tc.source, rule.EditDemandNone)
		got := make([]string, len(waDiags))
		for i, d := range waDiags {
			got[i] = d.Message.Data["name"]
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s: diagnostic order = %q, want %q", tc.source, got, tc.want)
		}
	}

	// Converging global objects follow upstream GlobalObjectNames order (global < globalThis < self < window).
	for _, tc := range []struct {
		name    string
		source  string
		globals map[string]utils.GlobalAccess
		want    []string
	}{
		{
			name:   "globalThis before window",
			source: `let a = window.Object; a = globalThis.Array; a();`,
			globals: map[string]utils.GlobalAccess{
				"window": utils.GlobalAccessReadonly,
			},
			want: []string{"Array", "Object"},
		},
		{
			name:   "global before self",
			source: `let a = self.Object; a = global.Array; a();`,
			globals: map[string]utils.GlobalAccess{
				"global": utils.GlobalAccessReadonly,
				"self":   utils.GlobalAccessReadonly,
			},
			want: []string{"Array", "Object"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/new-for-builtins-global-order.ts",
				PathKey:  tspath.PathKey("/new-for-builtins-global-order.ts"),
			}, tc.source, core.ScriptKindTS)
			binder.BindSourceFile(sf)
			globalsInit, refsInit, language := ruleruntime.ResolveLanguageDefaults(sf.FileName().AsString(), rule.LanguageOptions{})
			ctx := rule.RuleContext{
				SourceFile:      sf,
				LanguageOptions: language,
				Globals:         rule.NewGlobals(language, globalsInit, tc.globals, nil, nil),
				Refs:            ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, refsInit),
			}
			matches, _ := collectBuiltinCalls(ctx)
			got := make([]string, len(matches))
			for i, m := range matches {
				got[i] = m.name
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("order = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrimmedNodeRangeMatchesCanonicalRange(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/new-for-builtins-range-test.ts",
		PathKey:  tspath.PathKey("/new-for-builtins-range-test.ts"),
	}, `/* leading call */ Array();
		const value = new /* constructor */ (Symbol);
		function make() {
			return /* returned */ new
				/* constructor */ BigInt;
		}
		function fail() {
			throw /* thrown */ new Number(1);
		}
		const date = (
			globalThis
			/* member */ ["Date"]
		)();`, core.ScriptKindTS)

	nodes := map[*ast.Node]bool{}
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindCallExpression:
			nodes[node] = true
			nodes[node.AsCallExpression().Expression] = true
		case ast.KindNewExpression:
			nodes[node] = true
			nodes[node.AsNewExpression().Expression] = true
		case ast.KindReturnStatement, ast.KindThrowStatement:
			nodes[node] = true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	if len(nodes) == 0 {
		t.Fatal("expected range test nodes")
	}
	for node := range nodes {
		if got, want := trimmedNodeRange(sourceFile, node), utils.TrimNodeTextRange(sourceFile, node); got != want {
			t.Errorf("%s range = %v, want %v", node.Kind.String(), got, want)
		}
	}
}

func resolveCallReferences(t *testing.T, source string, withRefs bool) []string {
	t.Helper()

	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/new-for-builtins-reference-test.ts",
		PathKey:  tspath.PathKey("/new-for-builtins-reference-test.ts"),
	}, source, core.ScriptKindTS)
	binder.BindSourceFile(sourceFile)

	globalsInit, refsInit, language := ruleruntime.ResolveLanguageDefaults(sourceFile.FileName().AsString(), rule.LanguageOptions{})
	ctx := rule.RuleContext{
		SourceFile:      sourceFile,
		LanguageOptions: language,
		Globals:         rule.NewGlobals(language, globalsInit, nil, nil, nil),
	}
	if withRefs {
		options := core.CompilerOptions{}
		ctx.Refs = ruleruntime.NewRefStore(sourceFile, &options, nil, refsInit)
	}

	matches, _ := collectBuiltinCalls(ctx)
	if len(matches) == 0 {
		return nil
	}
	references := make([]string, 0, len(matches))
	for _, match := range matches {
		references = append(references, match.name)
	}
	return references
}

func runRuleForTest(t *testing.T, source string, demand rule.EditDemand) []rule.RuleDiagnostic {
	t.Helper()

	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/new-for-builtins-deferred-report-test.ts",
		PathKey:  tspath.PathKey("/new-for-builtins-deferred-report-test.ts"),
	}, source, core.ScriptKindTS)
	binder.BindSourceFile(sourceFile)

	comments := ruleruntime.NewCommentStore(sourceFile)
	diagnostics := make([]rule.RuleDiagnostic, 0)
	ctx := rule.RuleContext{
		SourceFile:     sourceFile,
		Comments:       comments,
		DisableManager: ruleruntime.NewDisableManager(sourceFile, comments),
		Globals: rule.NewGlobals(
			rule.LanguageOptions{},
			rule.GlobalsInit{},
			map[string]utils.GlobalAccess{"WebAssembly": utils.GlobalAccessReadonly},
			nil,
			nil,
		),
	}.WithDiagnosticConsumer(NewForBuiltinsRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
		Demand: demand,
		Report: func(diagnostic rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, diagnostic)
		},
	})
	options := core.CompilerOptions{}
	ctx.Refs = ruleruntime.NewRefStore(sourceFile, &options, nil, ruleruntime.RefStoreInit{})

	listeners := NewForBuiltinsRule.Run(ctx, nil)
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if listener := listeners[node.Kind]; listener != nil {
			listener(node)
		}
		node.ForEachChild(visit)
		if listener := listeners[rule.ListenerOnExit(node.Kind)]; listener != nil {
			listener(node)
		}
		return false
	}
	sourceFile.AsNode().ForEachChild(visit)
	return diagnostics
}
