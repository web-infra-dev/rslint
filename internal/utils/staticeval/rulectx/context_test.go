package rulectx

import (
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func newBoundRefStore(t *testing.T, fileName string, scriptKind core.ScriptKind, code string) (*ast.SourceFile, *rule.RefStore) {
	t.Helper()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePathFromAbsolute(fileName),
		PathKey:  tspath.CaseSensitive.PathKey(tspath.RootedPathFromAbsolute(fileName)),
	}, code, scriptKind)
	binder.BindSourceFile(sf)
	_, refsInit, _ := ruleruntime.ResolveLanguageDefaults(fileName, rule.LanguageOptions{})
	return sf, ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, refsInit)
}

func TestPerFileEvaluatorSharingAndIsolation(t *testing.T) {
	sf1, refs1 := newBoundRefStore(
		t,
		"/file1.ts",
		core.ScriptKindTS,
		`const box = { key: "alpha" }; escapeCall(box); const readKey = box.key; const builtinVal = String(42);`,
	)
	sf2, refs2 := newBoundRefStore(
		t,
		"/file2.ts",
		core.ScriptKindTS,
		`const Promise = 1; const readKey = "beta";`,
	)

	fileCache1 := rule.NewFileCache()
	base1 := rule.RuleContext{
		SourceFile: sf1,
		Refs:       refs1,
	}.WithFileCache(fileCache1)
	ruleA := base1.WithReporter("rule-a", rule.SeverityError, func(rule.RuleDiagnostic) {})
	ruleB := base1.WithReporter("rule-b", rule.SeverityWarning, func(rule.RuleDiagnostic) {})

	if For(ruleA) != For(ruleB) {
		t.Fatal("rules on the same file did not share StaticStringEvaluator")
	}
	if ForWithCallEscapes(ruleA) != ForWithCallEscapes(ruleB) {
		t.Fatal("rules on the same file did not share StaticStringEvaluatorWithCallEscapes")
	}
	if For(ruleA) == ForWithCallEscapes(ruleA) {
		t.Fatal("ordinary and call-escape StaticStringEvaluators must not share one cache slot")
	}

	readKeyExpr := sf1.Statements.Nodes[2].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
	if got, ok := For(ruleA).Eval(readKeyExpr); !ok || got != "alpha" {
		t.Fatalf("For().Eval(box.key) = %q, %v; want \"alpha\", true", got, ok)
	}
	if got, ok := ForWithCallEscapes(ruleA).Eval(readKeyExpr); ok {
		t.Fatalf("ForWithCallEscapes().Eval(box.key) = %q, true; want unknown after escapeCall", got)
	}

	ctx2 := rule.RuleContext{
		SourceFile: sf2,
		Refs:       refs2,
	}.WithFileCache(rule.NewFileCache())
	if For(ctx2) == For(ruleA) || ForWithCallEscapes(ctx2) == ForWithCallEscapes(ruleA) {
		t.Fatal("distinct FileCache instances must isolate per-file helpers")
	}

	// Direct unit-test contexts with nil fileCache and nil Refs must still build
	// working helpers without typed-nil RefStore issues, and honor Globals.Access.
	builtinExpr := sf1.Statements.Nodes[3].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
	uncached := rule.RuleContext{SourceFile: sf1}
	firstEvaluator, secondEvaluator := For(uncached), For(uncached)
	if firstEvaluator == secondEvaluator {
		t.Fatal("nil FileCache unexpectedly retained StaticStringEvaluator")
	}
	if got, ok := For(uncached).Eval(builtinExpr); !ok || got != "42" {
		t.Fatalf("uncached For().Eval(String(42)) = %q, %v; want \"42\", true", got, ok)
	}
	if got, ok := ForWithCallEscapes(uncached).Eval(builtinExpr); !ok || got != "42" {
		t.Fatalf("uncached ForWithCallEscapes().Eval(String(42)) = %q, %v; want \"42\", true", got, ok)
	}

	disabledStringCtx := rule.RuleContext{
		SourceFile: sf1,
		Globals: rule.NewGlobals(
			rule.LanguageOptions{},
			rule.GlobalsInit{},
			map[string]rule.GlobalAccess{"String": rule.GlobalAccessOff},
			nil,
			nil,
		),
	}
	if got, ok := For(disabledStringCtx).Eval(builtinExpr); ok {
		t.Fatalf("For() ignored Globals.Access(String=off): got %q", got)
	}
	if got, ok := ForWithCallEscapes(disabledStringCtx).Eval(builtinExpr); ok {
		t.Fatalf("ForWithCallEscapes() ignored Globals.Access(String=off): got %q", got)
	}
}

func TestPerFileEvaluatorKeysIsolateTypeCheckerAndRefs(t *testing.T) {
	sf, refs := newBoundRefStore(t, "/isolated.ts", core.ScriptKindTS, `const x = "ok"; const y = x;`)
	cache := rule.NewFileCache()
	typedCtx := rule.RuleContext{
		SourceFile:  sf,
		TypeChecker: new(checker.Checker),
		Refs:        refs,
	}.WithFileCache(cache)
	untypedCtx := typedCtx
	untypedCtx.TypeChecker = nil
	noRefsCtx := untypedCtx
	noRefsCtx.Refs = nil

	if For(typedCtx) == For(untypedCtx) {
		t.Fatal("For() shared cached evaluator across TypeChecker != nil and TypeChecker == nil")
	}
	if For(untypedCtx) == For(noRefsCtx) {
		t.Fatal("For() shared cached evaluator across Refs != nil and Refs == nil")
	}
	if ForWithoutGlobals(typedCtx) == ForWithoutGlobals(untypedCtx) {
		t.Fatal("ForWithoutGlobals() shared cached evaluator across TypeChecker != nil and TypeChecker == nil")
	}
	if ForWithoutGlobals(untypedCtx) == ForWithoutGlobals(noRefsCtx) {
		t.Fatal("ForWithoutGlobals() shared cached evaluator across Refs != nil and Refs == nil")
	}
	if ForPrimitiveConstants(typedCtx) == ForPrimitiveConstants(untypedCtx) {
		t.Fatal("ForPrimitiveConstants() shared cached evaluator across TypeChecker != nil and TypeChecker == nil")
	}
	if ForPrimitiveConstants(untypedCtx) == ForPrimitiveConstants(noRefsCtx) {
		t.Fatal("ForPrimitiveConstants() shared cached evaluator across Refs != nil and Refs == nil")
	}
	if ForWithCallEscapes(typedCtx) == ForWithCallEscapes(untypedCtx) {
		t.Fatal("ForWithCallEscapes() shared cached evaluator across TypeChecker != nil and TypeChecker == nil")
	}
	if ForWithCallEscapes(untypedCtx) == ForWithCallEscapes(noRefsCtx) {
		t.Fatal("ForWithCallEscapes() shared cached evaluator across Refs != nil and Refs == nil")
	}

	// Ensure repeated calls with matching flags reuse their slot.
	if first, second := For(untypedCtx), For(untypedCtx); first != second {
		t.Fatal("For() did not reuse matching untyped cache slot")
	}
	if first, second := ForWithoutGlobals(untypedCtx), ForWithoutGlobals(untypedCtx); first != second {
		t.Fatal("ForWithoutGlobals() did not reuse matching untyped cache slot")
	}
	if first, second := ForPrimitiveConstants(untypedCtx), ForPrimitiveConstants(untypedCtx); first != second {
		t.Fatal("ForPrimitiveConstants() did not reuse matching untyped cache slot")
	}
	if first, second := ForWithCallEscapes(untypedCtx), ForWithCallEscapes(untypedCtx); first != second {
		t.Fatal("ForWithCallEscapes() did not reuse matching untyped cache slot")
	}

	// Verify the untyped evaluator works without touching the dummy checker.
	yExpr := sf.Statements.Nodes[1].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
	if got, ok := For(untypedCtx).Eval(yExpr); !ok || got != "ok" {
		t.Fatalf("untyped For().Eval(x) = %q, %v; want \"ok\", true", got, ok)
	}
}

func TestWithoutScopePerFileCachingAndConcurrency(t *testing.T) {
	sf, refs := newBoundRefStore(t, "/no-scope.ts", core.ScriptKindTS, `const local = "a"; const lit = "b" + "c"; const ref = local;`)
	cache := rule.NewFileCache()
	ctxA := rule.RuleContext{SourceFile: sf, Refs: refs}.WithFileCache(cache)
	ctxB := ctxA.WithReporter("rule-b", rule.SeverityWarning, func(rule.RuleDiagnostic) {})

	if WithoutScope(ctxA) != WithoutScope(ctxB) {
		t.Fatal("rules on the same file did not share WithoutScope evaluator")
	}
	if WithoutScope(ctxA) == For(ctxA) {
		t.Fatal("WithoutScope must not share slot with scoped For evaluator")
	}
	uncached := rule.RuleContext{SourceFile: sf}
	if first, second := WithoutScope(uncached), WithoutScope(uncached); first == second {
		t.Fatal("nil FileCache unexpectedly retained WithoutScope evaluator")
	}

	litExpr := sf.Statements.Nodes[1].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
	refExpr := sf.Statements.Nodes[2].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
	if got, ok := WithoutScope(ctxA).Eval(litExpr); !ok || got != "bc" {
		t.Fatalf("WithoutScope().Eval(\"b\" + \"c\") = %q, %v; want \"bc\", true", got, ok)
	}
	if got, ok := WithoutScope(ctxA).Eval(refExpr); ok {
		t.Fatalf("WithoutScope().Eval(local) = %q, true; want unresolved", got)
	}

	// Concurrent per-file runs must remain race-free under -race because
	// WithoutScope caches per FileCache, never globally.
	const workers = 16
	const iters = 50
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fileCtx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
			for range iters {
				got, ok := WithoutScope(fileCtx).Eval(litExpr)
				if !ok || got != "bc" {
					t.Errorf("concurrent WithoutScope().Eval() = %q, %v; want \"bc\", true", got, ok)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestForWithoutGlobalsIsolatesFromFor(t *testing.T) {
	sf, refs := newBoundRefStore(t, "/no-globals.ts", core.ScriptKindTS, `const v = !NaN;`)
	cache := rule.NewFileCache()
	disabledCtx := rule.RuleContext{
		SourceFile: sf,
		Refs:       refs,
		Globals: rule.NewGlobals(
			rule.LanguageOptions{},
			rule.GlobalsInit{},
			map[string]rule.GlobalAccess{"NaN": rule.GlobalAccessOff},
			nil,
			nil,
		),
	}.WithFileCache(cache)

	if For(disabledCtx) == ForWithoutGlobals(disabledCtx) {
		t.Fatal("ForWithoutGlobals() must not share cache slot with For()")
	}
	if ForWithoutGlobals(disabledCtx) == WithoutScope(disabledCtx) {
		t.Fatal("ForWithoutGlobals() must not share cache slot with WithoutScope()")
	}
	if first, second := ForWithoutGlobals(disabledCtx), ForWithoutGlobals(disabledCtx); first != second {
		t.Fatal("ForWithoutGlobals() did not reuse its per-file cache slot")
	}

	expr := sf.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
	if _, known := For(disabledCtx).EvalValueIfNoSideEffects(expr); known {
		t.Fatal("For() unexpectedly folded NaN when NaN=off")
	}
	if val, known := ForWithoutGlobals(disabledCtx).EvalValueIfNoSideEffects(expr); !known || val != true {
		t.Fatalf("ForWithoutGlobals() = (%v, %v), want (true, true)", val, known)
	}
}
