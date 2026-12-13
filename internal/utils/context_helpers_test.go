package utils_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func newBoundRefStoreForTest(t *testing.T, fileName string, scriptKind core.ScriptKind, source string) (*ast.SourceFile, *ruleruntime.RefStore) {
	t.Helper()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePathFromAbsolute(fileName),
		PathKey:  tspath.PathKey(fileName),
	}, source, scriptKind)
	binder.BindSourceFile(sf)
	_, refsInit, _ := ruleruntime.ResolveLanguageDefaults(fileName, rule.LanguageOptions{})
	return sf, ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, refsInit)
}

func TestRuleContextShadowCacheSharingAndIsolation(t *testing.T) {
	sf1, refs1 := newBoundRefStoreForTest(
		t,
		"/file1.ts",
		core.ScriptKindTS,
		`const box = { key: "alpha" };`,
	)
	sf2, refs2 := newBoundRefStoreForTest(
		t,
		"/file2.ts",
		core.ScriptKindTS,
		`const Promise = 1;`,
	)

	fileCache1 := rule.NewFileCache()
	base1 := rule.RuleContext{
		SourceFile: sf1,
		Refs:       refs1,
	}.WithFileCache(fileCache1)
	ruleA := base1.WithReporter("rule-a", rule.SeverityError, func(rule.RuleDiagnostic) {})
	ruleB := base1.WithReporter("rule-b", rule.SeverityWarning, func(rule.RuleDiagnostic) {})

	if utils.ShadowCacheFor(ruleA) != utils.ShadowCacheFor(ruleB) {
		t.Fatal("rules on the same file did not share ShadowCache")
	}

	ctx2 := rule.RuleContext{
		SourceFile: sf2,
		Refs:       refs2,
	}.WithFileCache(rule.NewFileCache())
	if utils.ShadowCacheFor(ctx2) == utils.ShadowCacheFor(ruleA) {
		t.Fatal("distinct FileCache instances must isolate ShadowCache")
	}
	if utils.ShadowCacheFor(ruleA).DeclaresName("Promise") || !utils.ShadowCacheFor(ctx2).DeclaresName("Promise") {
		t.Fatal("ShadowCache state leaked or bound wrong SourceFile")
	}

	uncached := rule.RuleContext{SourceFile: sf1}
	firstShadow, secondShadow := utils.ShadowCacheFor(uncached), utils.ShadowCacheFor(uncached)
	if firstShadow == secondShadow {
		t.Fatal("nil FileCache unexpectedly retained ShadowCache")
	}
}
