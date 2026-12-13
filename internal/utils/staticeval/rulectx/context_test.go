package rulectx

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func newBoundRefStore(t *testing.T, fileName string, scriptKind core.ScriptKind, code string) (*ast.SourceFile, *ruleruntime.RefStore) {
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
