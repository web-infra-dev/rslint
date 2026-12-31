package no_extraneous_dependencies_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	. "github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_extraneous_dependencies"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

func missing(name string, line, column, endLine, endColumn int) []rule_tester.InvalidTestCaseError {
	return []rule_tester.InvalidTestCaseError{{MessageId: "", Message: fmt.Sprintf("'%s' should be listed in the project's dependencies. Run 'npm i -S %s' to add it", name, name), Line: line, Column: column, EndLine: endLine, EndColumn: endColumn}}
}
func TestExtras(t *testing.T) {
	root := dependencyRoot(t)
	files := map[string]string{}
	for name, text := range map[string]string{
		"broken/package.json":                 `{{`,
		"aliases/package.json":                `{"dependencies":{"alias":"*"}}`,
		"empty/package.json":                  `{}`,
		"one/package.json":                    `{"bundledDependencies":["@generated/foo","@generated/bar"]}`,
		"two/package.json":                    `{"bundleDependencies":{"react":"*"}}`,
		"node_modules/alias/package.json":     `{"name":"react","main":"index.js"}`,
		"node_modules/alias/index.js":         `module.exports={};`,
		"node_modules/alias/sub/package.json": `{"main":"index.js"}`,
		"node_modules/alias/sub/index.js":     `module.exports={};`,
	} {
		files[tspath.ResolvePath(root.Dir, name)] = text
	}
	root.FS = hostfs.NewOverlayVFS(root.FS, files)
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoExtraneousDependenciesRule, []rule_tester.ValidTestCase{
		{Code: `import("fs"); require(6); require.resolve("not-a-dependency"); require(` + "`not-a-dependency`" + `);`},
		{Code: `import "missing";`, Options: map[string]any{"includeInternal": true}},
		{Code: `import { type A, type B } from "not-a-dependency";`},
		{Code: `import "eslint";`, FileName: "tests/files/example.ts", Options: map[string]any{"packageDir": ""}},
		{Code: `import "eslint";`, FileName: "tests/files/example.ts", Options: map[string]any{"packageDir": []any{}}},
		{Code: `import "alias";`, Options: map[string]any{"packageDir": "aliases"}},
		{Code: `import "@generated/foo";`, Options: map[string]any{"packageDir": []any{"broken", "tests/files"}}},
		{Code: `import "@generated/bar";`, Options: map[string]any{"packageDir": []any{"one", "two"}}},
		{Code: `import "@generated/foo";`, Options: map[string]any{"packageDir": []any{"one", "two"}}},
		{Code: `import "alias";`, Options: map[string]any{"packageDir": "tests/files/monorepo/packages/nested-package"}},
		{Code: `import "alias/sub";`, Options: map[string]any{"packageDir": "tests/files/monorepo/packages/nested-package"}},
		{Code: `import "eslint";`, Options: map[string]any{"devDependencies": false, "peerDependencies": true, "packageDir": "tests/files"}},
	}, []rule_tester.InvalidTestCase{
		{Code: `import("not-a-dependency")`, Errors: missing("not-a-dependency", 1, 1, 1, 27)},
		{Code: `(require)("not-a-dependency")`, Errors: missing("not-a-dependency", 1, 1, 1, 30)},
		{Code: "// 🙂\nimport {\n  value\n} from 'not-a-dependency';", Errors: missing("not-a-dependency", 2, 1, 4, 27)},
		{Code: `import "alias";`, Options: map[string]any{"packageDir": "empty"}, Errors: missing("react", 1, 1, 1, 16)},
		{Code: `import "not-a-dependency";`, Options: map[string]any{"includeInternal": true}, Settings: map[string]any{"import/internal-regex": "^not-a-dependency"}, Errors: missing("not-a-dependency", 1, 1, 1, 27)},
		{Code: `import {type A, B} from "not-a-dependency";`, Errors: missing("not-a-dependency", 1, 1, 1, 44)},
		{Code: `import type A from "not-a-dependency";`, Options: map[string]any{"includeTypes": true}, Errors: missing("not-a-dependency", 1, 1, 1, 39)},
		{Code: `import "eslint";`, Options: map[string]any{"packageDir": "tests/files", "devDependencies": []any{}, "peerDependencies": false}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "", Message: "'eslint' should be listed in the project's dependencies, not devDependencies.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
	})
}

func TestDependencyCategoryOptions(t *testing.T) {
	for _, field := range []string{"devDependencies", "optionalDependencies", "peerDependencies", "bundledDependencies"} {
		t.Run(field, func(t *testing.T) {
			root := dependencyRoot(t)
			manifest := fmt.Sprintf(`{"%s":{"react":"*"}}`, field)
			root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{tspath.ResolvePath(root.Dir, "category/package.json"): manifest})
			code := `import "react";`
			options := func(value any) map[string]any { return map[string]any{"packageDir": "category", field: value} }
			message := "'react' should be listed in the project's dependencies. Run 'npm i -S react' to add it"
			if field == "devDependencies" || field == "optionalDependencies" {
				message = fmt.Sprintf("'react' should be listed in the project's dependencies, not %s.", field)
			}
			errors := []rule_tester.InvalidTestCaseError{{MessageId: "", Message: message, Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}
			rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoExtraneousDependenciesRule, []rule_tester.ValidTestCase{
				{Code: code, Options: options(true)},
				{Code: code, FileName: "category/example.test.ts", Options: options([]any{"**/*.{test,spec}.ts"})},
			}, []rule_tester.InvalidTestCase{
				{Code: code, Options: options(false), Errors: errors},
				{Code: code, FileName: "category/example.ts", Options: options([]any{"**/*.test.ts"}), Errors: errors},
			})
		})
	}
}

func TestResolvedExternalClassification(t *testing.T) {
	root := dependencyRoot(t)
	files := map[string]string{}
	for name, text := range map[string]string{
		"node_modules/-pkg/package.json": `{"name":"-pkg","main":"index.js"}`,
		"node_modules/-pkg/index.js":     `module.exports={};`,
		"local.js":                       `export default 1;`,
		"declared/package.json":          `{"dependencies":{"-pkg":"*"}}`,
	} {
		files[tspath.ResolvePath(root.Dir, name)] = text
	}
	root.FS = hostfs.NewOverlayVFS(root.FS, files)
	internalSettings := map[string]any{"import/internal-regex": "^-pkg"}
	options := map[string]any{"includeInternal": true}
	invalid := []rule_tester.InvalidTestCase{}
	for _, code := range []string{`import "-pkg";`, `import "-pkg/index.js";`, `require("-pkg")`, `import("-pkg")`, `export * from "-pkg";`} {
		invalid = append(invalid, rule_tester.InvalidTestCase{Code: code, Errors: missing("-pkg", 1, 1, 1, len(code)+1)})
	}
	invalid = append(invalid, rule_tester.InvalidTestCase{Code: `import "-pkg";`, Settings: internalSettings, Options: options, Errors: missing("-pkg", 1, 1, 1, 15)})
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoExtraneousDependenciesRule, []rule_tester.ValidTestCase{
		{Code: `import "-pkg";`, Options: map[string]any{"packageDir": "declared"}},
		{Code: `import "-pkg";`, Settings: internalSettings},
		{Code: `import "-pkg";`, Settings: map[string]any{"import/core-modules": []any{"-pkg"}}},
		{Code: `import "-missing";`},
		{Code: `import "./local.js";`, Options: options},
		{Code: `import "/fixture/node_modules/-pkg/index.js";`, Options: options},
		{Code: `import "fs"; import "node:fs";`, Options: options},
		{Code: `import "-pkg";`, Settings: map[string]any{"import/external-module-folders": []any{}}},
	}, invalid)
}

func TestBundledPackageDirUnion(t *testing.T) {
	for _, manifests := range []struct{ name, first, second string }{
		{"arrays", `{"bundledDependencies":["first"]}`, `{"bundledDependencies":["second"]}`},
		{"array-object", `{"bundleDependencies":["first"]}`, `{"bundledDependencies":{"second":"*"}}`},
		{"object-array", `{"bundledDependencies":{"first":"*"}}`, `{"bundleDependencies":["second"]}`},
		{"objects", `{"bundleDependencies":{"first":"*"}}`, `{"bundleDependencies":{"second":"*"}}`},
	} {
		t.Run(manifests.name, func(t *testing.T) {
			root := dependencyRoot(t)
			files := map[string]string{}
			for name, text := range map[string]string{
				"one/package.json":                 manifests.first,
				"two/package.json":                 manifests.second,
				"node_modules/first/package.json":  `{"name":"first","main":"index.js"}`,
				"node_modules/first/index.js":      `module.exports={};`,
				"node_modules/second/package.json": `{"name":"second","main":"index.js"}`,
				"node_modules/second/index.js":     `module.exports={};`,
				"priority/package.json":            `{"bundleDependencies":["first"],"bundledDependencies":["second"]}`,
				"priority-empty/package.json":      `{"bundleDependencies":[],"bundledDependencies":["first"]}`,
			} {
				files[tspath.ResolvePath(root.Dir, name)] = text
			}
			root.FS = hostfs.NewOverlayVFS(root.FS, files)
			code := "import \"first\";\nimport \"second\";"
			errors := append(missing("first", 1, 1, 1, 16), missing("second", 2, 1, 2, 17)...)
			valid := []rule_tester.ValidTestCase{{Code: `import "first";`, Options: map[string]any{"packageDir": "priority"}}}
			invalid := []rule_tester.InvalidTestCase{
				{Code: `import "second";`, Options: map[string]any{"packageDir": "one"}, Errors: missing("second", 1, 1, 1, 17)},
				{Code: `import "second";`, Options: map[string]any{"packageDir": "priority"}, Errors: missing("second", 1, 1, 1, 17)},
				{Code: `import "first";`, Options: map[string]any{"packageDir": "priority-empty"}, Errors: missing("first", 1, 1, 1, 16)},
			}
			for _, dirs := range [][]any{{"one", "two"}, {"two", "one"}, {"one", "two", "one"}} {
				valid = append(valid, rule_tester.ValidTestCase{Code: code, Options: map[string]any{"packageDir": dirs}})
				invalid = append(invalid, rule_tester.InvalidTestCase{Code: code, Options: map[string]any{"packageDir": dirs, "bundledDependencies": false}, Errors: errors})
			}
			invalid = append(invalid, rule_tester.InvalidTestCase{Code: code, Options: map[string]any{"packageDir": []any{"one", "two"}, "bundledDependencies": []any{}}, Errors: errors})
			rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoExtraneousDependenciesRule, valid, invalid)
		})
	}
}

type manifestCountingFS struct {
	vfs.FS
	pkgReads atomic.Int64
}

func (f *manifestCountingFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	if strings.HasSuffix(p.AsString(), "/package.json") {
		f.pkgReads.Add(1)
	}
	return f.FS.ReadFile(p)
}

func lintWithRule(p *program.Program, file, cwd string, optCache *rule.OptionCache, options []any) []rule.RuleDiagnostic {
	sf := p.GetSourceFile(file)
	var diags []rule.RuleDiagnostic
	fc := rule.NewFileCacheWithEnvironment(cwd, &rule.RuleEnvironment{})
	fc.Options = optCache
	ctx := program.BindContext(rule.RuleContext{SourceFile: sf}, p).
		WithReporter(NoExtraneousDependenciesRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
			diags = append(diags, d)
		}).
		WithFileCache(fc)
	walkListeners(sf, NoExtraneousDependenciesRule.Run(ctx, options))
	return diags
}

func TestMonorepoCachingAndProgramIsolation(t *testing.T) {
	buildProgram := func(pkgA, pkgB, aliasPkg string) (*program.Program, *manifestCountingFS) {
		files := map[string]string{
			"/mono/packages/a/package.json":             pkgA,
			"/mono/packages/a/src/f1.ts":                `import "alpha"; import "alias-pkg";`,
			"/mono/packages/a/src/f2.ts":                `import "alpha"; import "beta";`,
			"/mono/packages/b/package.json":             pkgB,
			"/mono/packages/b/src/f1.ts":                `import "beta";`,
			"/mono/packages/b/src/f2.ts":                `import "alpha";`,
			"/mono/node_modules/alpha/package.json":     `{"name":"alpha","main":"index.js"}`,
			"/mono/node_modules/alpha/index.js":         `module.exports = 1;`,
			"/mono/node_modules/beta/package.json":      `{"name":"beta","main":"index.js"}`,
			"/mono/node_modules/beta/index.js":          `module.exports = 2;`,
			"/mono/node_modules/alias-pkg/package.json": aliasPkg,
			"/mono/node_modules/alias-pkg/index.js":     `module.exports = 3;`,
		}
		overlay := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
		counting := &manifestCountingFS{FS: overlay}
		p, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost("/mono", counting),
			CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
			RootFileNames: []string{
				"/mono/packages/a/src/f1.ts",
				"/mono/packages/a/src/f2.ts",
				"/mono/packages/b/src/f1.ts",
				"/mono/packages/b/src/f2.ts",
			},
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p, counting
	}

	optCache := &rule.OptionCache{}
	p1, counting1 := buildProgram(
		`{"name":"pkg-a","dependencies":{"alpha":"*"}}`,
		`{"name":"pkg-b","dependencies":{"beta":"*"}}`,
		`{"name":"alpha","main":"index.js"}`,
	)
	counting1.pkgReads.Store(0)

	// f1 in pkg-a imports alpha and alias-pkg (whose real package name is alpha): 0 errors.
	if diags := lintWithRule(p1, "/mono/packages/a/src/f1.ts", "/mono", optCache, nil); len(diags) != 0 {
		t.Fatalf("pkg-a f1 unexpected diagnostics: %+v", diags)
	}
	// f2 in pkg-a imports beta (not in pkg-a): 1 error.
	if diags := lintWithRule(p1, "/mono/packages/a/src/f2.ts", "/mono", optCache, nil); len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'beta'") {
		t.Fatalf("pkg-a f2 diagnostics = %+v, want missing beta", diags)
	}
	// f1 in pkg-b imports beta: 0 errors; f2 imports alpha: 1 error.
	if diags := lintWithRule(p1, "/mono/packages/b/src/f1.ts", "/mono", optCache, nil); len(diags) != 0 {
		t.Fatalf("pkg-b f1 unexpected diagnostics: %+v", diags)
	}
	if diags := lintWithRule(p1, "/mono/packages/b/src/f2.ts", "/mono", optCache, nil); len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'alpha'") {
		t.Fatalf("pkg-b f2 diagnostics = %+v, want missing alpha", diags)
	}

	// Re-linting the exact same files in p1 must perform zero additional package.json reads.
	readsAfterWarm := counting1.pkgReads.Load()
	for _, f := range []string{"/mono/packages/a/src/f1.ts", "/mono/packages/a/src/f2.ts", "/mono/packages/b/src/f1.ts", "/mono/packages/b/src/f2.ts"} {
		lintWithRule(p1, f, "/mono", optCache, nil)
	}
	if extra := counting1.pkgReads.Load() - readsAfterWarm; extra != 0 {
		t.Fatalf("expected 0 extra package.json reads after warm pass, got %d", extra)
	}

	// A new Program generation with edited manifests (sharing the exact same OptionCache)
	// must observe every package.json edit with zero stale caching.
	p2, _ := buildProgram(
		`{"name":"pkg-a","dependencies":{"alpha":"*","beta":"*"}}`,
		`{"name":"pkg-b","dependencies":{"alpha":"*","beta":"*"}}`,
		`{"name":"gamma","main":"index.js"}`,
	)
	// Now alias-pkg resolves to real package name "gamma" (unlisted in pkg-a) -> 1 error for gamma.
	if diags := lintWithRule(p2, "/mono/packages/a/src/f1.ts", "/mono", optCache, nil); len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'gamma'") {
		t.Fatalf("p2 pkg-a f1 diagnostics = %+v, want missing gamma after alias edit", diags)
	}
	// beta was added to pkg-a, alpha was added to pkg-b -> 0 errors.
	if diags := lintWithRule(p2, "/mono/packages/a/src/f2.ts", "/mono", optCache, nil); len(diags) != 0 {
		t.Fatalf("p2 pkg-a f2 unexpected diagnostics after edit: %+v", diags)
	}
	if diags := lintWithRule(p2, "/mono/packages/b/src/f2.ts", "/mono", optCache, nil); len(diags) != 0 {
		t.Fatalf("p2 pkg-b f2 unexpected diagnostics after edit: %+v", diags)
	}
}

func TestAllowDependencyOptionCacheCwdIsolationAndOversizedGlob(t *testing.T) {
	files := map[string]string{
		"/ws1/package.json":                     `{"name":"ws1","devDependencies":{"vitest":"*"}}`,
		"/ws1/node_modules/vitest/package.json": `{"name":"vitest","main":"index.js"}`,
		"/ws1/node_modules/vitest/index.js":     `module.exports = 1;`,
		"/ws1/scripts/run.ts":                   `import "vitest";`,
		"/ws1/42.test.ts":                       `import "vitest";`,
		"/ws1/99.test.ts":                       `import "vitest";`,
		"/ws2/package.json":                     `{"name":"ws2","devDependencies":{"vitest":"*"}}`,
		"/ws2/node_modules/vitest/package.json": `{"name":"vitest","main":"index.js"}`,
		"/ws2/node_modules/vitest/index.js":     `module.exports = 1;`,
		"/ws2/scripts/run.ts":                   `import "vitest";`,
	}
	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost("/ws1", fs),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		RootFileNames:   []string{"/ws1/scripts/run.ts", "/ws1/42.test.ts", "/ws1/99.test.ts", "/ws2/scripts/run.ts"},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	optCache := &rule.OptionCache{}
	opts := []any{map[string]any{
		"devDependencies": []any{"scripts/*.ts"},
	}}
	// Under cwd=/ws1, /ws1/scripts/run.ts matches cwd-joined pattern; /ws2/scripts/run.ts does not.
	if diags := lintWithRule(p, "/ws1/scripts/run.ts", "/ws1", optCache, opts); len(diags) != 0 {
		t.Fatalf("ws1 under cwd=/ws1 unexpected diagnostics: %+v", diags)
	}
	if diags := lintWithRule(p, "/ws2/scripts/run.ts", "/ws1", optCache, opts); len(diags) != 1 {
		t.Fatalf("ws2 under cwd=/ws1 diagnostics = %+v, want 1", diags)
	}
	// Switching cwd to /ws2 while reusing the exact same OptionCache and options slice must allow /ws2 and reject /ws1.
	if diags := lintWithRule(p, "/ws2/scripts/run.ts", "/ws2", optCache, opts); len(diags) != 0 {
		t.Fatalf("ws2 under cwd=/ws2 unexpected diagnostics: %+v", diags)
	}
	if diags := lintWithRule(p, "/ws1/scripts/run.ts", "/ws2", optCache, opts); len(diags) != 1 {
		t.Fatalf("ws1 under cwd=/ws2 diagnostics = %+v, want 1", diags)
	}

	// Oversized brace expansion (>64 expansions) bypasses glob cache admission yet still evaluates accurately.
	oversizedOpts := []any{map[string]any{
		"devDependencies": []any{"{01..80}.test.ts"},
	}}
	if diags := lintWithRule(p, "/ws1/42.test.ts", "/ws1", optCache, oversizedOpts); len(diags) != 0 {
		t.Fatalf("42.test.ts oversized glob unexpected diagnostics: %+v", diags)
	}
	if diags := lintWithRule(p, "/ws1/99.test.ts", "/ws1", optCache, oversizedOpts); len(diags) != 1 {
		t.Fatalf("99.test.ts oversized glob diagnostics = %+v, want 1", diags)
	}
}

func TestExplicitSinglePackageDirEmptyFileErrors(t *testing.T) {
	files := map[string]string{
		"/error-project/broken/package.json": `{{`,
		"/error-project/empty.ts":            `export const x = 1;`,
	}
	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost("/error-project", fs),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		RootFileNames:   []string{"/error-project/empty.ts"},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	optCache := &rule.OptionCache{}
	missingOpts := []any{map[string]any{"packageDir": "missing"}}
	brokenOpts := []any{map[string]any{"packageDir": "broken"}}
	// Run twice to verify cached manifest errors still report on empty files.
	for range 2 {
		if diags := lintWithRule(p, "/error-project/empty.ts", "/error-project", optCache, missingOpts); len(diags) != 1 || diags[0].Message.Description != "The package.json file could not be found." {
			t.Fatalf("missing packageDir diagnostics = %+v", diags)
		}
		if diags := lintWithRule(p, "/error-project/empty.ts", "/error-project", optCache, brokenOpts); len(diags) != 1 || !strings.HasPrefix(diags[0].Message.Description, "The package.json file could not be parsed: ") {
			t.Fatalf("broken packageDir diagnostics = %+v", diags)
		}
	}
}

func TestMultiPackageDirKeyNoNulCollision(t *testing.T) {
	type fileCase struct {
		file       string
		opts       []any
		wantReport bool
	}
	caseA := fileCase{
		file:       "/project/a.ts",
		opts:       []any{map[string]any{"packageDir": []any{"/project/shared", "/project/a", "/project/b"}}},
		wantReport: false,
	}
	caseB := fileCase{
		file:       "/project/b.ts",
		opts:       []any{map[string]any{"packageDir": []any{"/project/shared", "/project/a\x00/project/b"}}},
		wantReport: true,
	}

	for _, order := range []struct {
		name  string
		cases []fileCase
	}{
		{"A_then_B", []fileCase{caseA, caseB}},
		{"B_then_A", []fileCase{caseB, caseA}},
	} {
		t.Run(order.name, func(t *testing.T) {
			files := map[string]string{
				"/project/shared/package.json":           `{}`,
				"/project/a/package.json":                `{"dependencies":{"foo":"1"}}`,
				"/project/b/package.json":                `{}`,
				"/project/node_modules/foo/package.json": `{"name":"foo","main":"index.js"}`,
				"/project/node_modules/foo/index.js":     `module.exports = 1;`,
				"/project/a.ts":                          `import "foo";`,
				"/project/b.ts":                          `import "foo";`,
			}
			fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
			p, err := program.NewFromRoots(program.RootOptions{
				Host:            hostfs.CreateCompilerHost("/project", fs),
				CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
				RootFileNames:   []string{"/project/a.ts", "/project/b.ts"},
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			optCache := &rule.OptionCache{}
			for _, tc := range order.cases {
				diags := lintWithRule(p, tc.file, "/project", optCache, tc.opts)
				if tc.wantReport {
					if len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'foo'") {
						t.Fatalf("%s: diagnostics = %+v, want 1 error for 'foo'", tc.file, diags)
					}
				} else if len(diags) != 0 {
					t.Fatalf("%s: unexpected diagnostics: %+v", tc.file, diags)
				}
			}
		})
	}
}

func TestRealPackageNameWithFloatOverflowMetadata(t *testing.T) {
	files := map[string]string{
		"/overflow/package.json":                             `{"name":"app","dependencies":{"real":"1"}}`,
		"/overflow/node_modules/alias/package.json":          `{"name":"real","main":"index.js","metadata":1e400}`,
		"/overflow/node_modules/alias/index.js":              `module.exports = 1;`,
		"/overflow/node_modules/unlisted-alias/package.json": `{"name":"unlisted-real","main":"index.js","metadata":1e400}`,
		"/overflow/node_modules/unlisted-alias/index.js":     `module.exports = 1;`,
		"/overflow/node_modules/upper-alias/package.json":    `{"NAME":"real","main":"index.js","metadata":1e400}`,
		"/overflow/node_modules/upper-alias/index.js":        `module.exports = 1;`,
		"/overflow/index.ts":                                 `import "alias";`,
		"/overflow/unlisted.ts":                              `import "unlisted-alias";`,
		"/overflow/upper.ts":                                 `import "upper-alias";`,
	}

	for _, preDecode := range []bool{false, true} {
		name := "raw_text"
		if preDecode {
			name = "after_failed_packagejson_read"
		}
		t.Run(name, func(t *testing.T) {
			fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
			p, err := program.NewFromRoots(program.RootOptions{
				Host:            hostfs.CreateCompilerHost("/overflow", fs),
				CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
				RootFileNames:   []string{"/overflow/index.ts", "/overflow/unlisted.ts", "/overflow/upper.ts"},
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if preDecode {
				// Simulate an earlier caller triggering full map[string]any decode, which fails on 1e400.
				if pkg := packagejson.Read(p, "/overflow/node_modules/alias"); pkg != nil {
					t.Fatalf("expected packagejson.Read to fail on float64 overflow, got %#v", pkg)
				}
				if pkg := packagejson.Read(p, "/overflow/node_modules/unlisted-alias"); pkg != nil {
					t.Fatalf("expected packagejson.Read to fail on float64 overflow, got %#v", pkg)
				}
				if pkg := packagejson.Read(p, "/overflow/node_modules/upper-alias"); pkg != nil {
					t.Fatalf("expected packagejson.Read to fail on float64 overflow, got %#v", pkg)
				}
			}

			optCache := &rule.OptionCache{}
			// Resolved package is named "real", which is declared in root dependencies -> accepted.
			if diags := lintWithRule(p, "/overflow/index.ts", "/overflow", optCache, nil); len(diags) != 0 {
				t.Fatalf("index.ts unexpected diagnostics: %+v", diags)
			}
			// Unlisted alias preserves its real package name ("unlisted-real") instead of walking up to "app".
			if diags := lintWithRule(p, "/overflow/unlisted.ts", "/overflow", optCache, nil); len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'unlisted-real'") {
				t.Fatalf("unlisted.ts diagnostics = %+v, want error naming 'unlisted-real'", diags)
			}
			// Exact lowercase "name" key is required: "NAME" must not match and walks up to parent ("app").
			if diags := lintWithRule(p, "/overflow/upper.ts", "/overflow", optCache, nil); len(diags) != 1 || !strings.Contains(diags[0].Message.Description, "'app'") {
				t.Fatalf("upper.ts diagnostics = %+v, want error walking up to 'app'", diags)
			}
		})
	}
}

func walkListeners(sf *ast.SourceFile, listeners rule.RuleListeners) {
	if len(listeners) == 0 {
		return
	}
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if fn := listeners[n.Kind]; fn != nil {
			fn(n)
		}
		n.ForEachChild(walk)
		if fn := listeners[rule.ListenerOnExit(n.Kind)]; fn != nil {
			fn(n)
		}
		return false
	}
	walk(sf.AsNode())
}

func TestNoExtraneousDependenciesSharedFSCache(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/shared/package.json":                          `{"name":"root","dependencies":{"real-lib":"1.0.0"}}`,
		"/shared/extra/package.json":                    `{"name":"extra","dependencies":{"extra-lib":"1.0.0"}}`,
		"/shared/node_modules/alias-lib/package.json":   `{"name":"real-lib","main":"index.js"}`,
		"/shared/node_modules/alias-lib/index.js":       `module.exports = 1;`,
		"/shared/node_modules/extra-lib/package.json":   `{"name":"extra-lib","main":"index.js"}`,
		"/shared/node_modules/extra-lib/index.js":       `module.exports = 2;`,
		"/shared/node_modules/missing-lib/package.json": `{"name":"missing-real","main":"index.js"}`,
		"/shared/node_modules/missing-lib/index.js":     `module.exports = 3;`,
		"/shared/src/a.ts":                              `import "alias-lib"; import "missing-lib";`,
		"/shared/src/b.ts":                              `import "alias-lib"; import "extra-lib"; import "missing-lib";`,
		"/shared/src/empty.ts":                          `export {};`,
	}
	overlay := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	counting := &manifestCountingFS{FS: overlay}

	newProg := func(cwd string, rootFile string) *program.Program {
		p, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(cwd, counting),
			CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
			RootFileNames:   []string{rootFile},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	sharedFS := program.NewSharedFSCache()
	var t1, t2, t3, t4 program.ExternalReadTracker
	p1 := newProg("/shared", "/shared/src/a.ts").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t1)
	p2 := newProg("/other-cwd", "/shared/src/b.ts").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t2)

	// Cold pass on p1 exercises manifestDepsKey, multiManifestDepsKey, and realPackageNameKey.
	multiOpts := []any{map[string]any{"packageDir": []any{"/shared", "/shared/extra"}}}
	diags1 := lintWithRule(p1, "/shared/src/a.ts", "/shared", &rule.OptionCache{}, multiOpts)
	if len(diags1) != 1 || !strings.Contains(diags1[0].Message.Description, "'missing-real'") {
		t.Fatalf("p1 diagnostics = %+v, want 1 error for 'missing-real'", diags1)
	}
	if !t1.ObservedExternalFS() {
		t.Fatal("p1 did not record external FS read")
	}

	// Pre-warm single-manifest lookup on p1 too.
	diags1Single := lintWithRule(p1, "/shared/src/a.ts", "/shared", &rule.OptionCache{}, nil)
	if len(diags1Single) != 1 || !strings.Contains(diags1Single[0].Message.Description, "'missing-real'") {
		t.Fatalf("p1 single-manifest diagnostics = %+v, want 1 error for 'missing-real'", diags1Single)
	}

	// Warm pass on sibling p2 (different CWD) reuses shared CachedByFS entries and propagates ExternalReadTracker.
	diags2 := lintWithRule(p2, "/shared/src/b.ts", "/shared", &rule.OptionCache{}, multiOpts)
	if len(diags2) != 1 || !strings.Contains(diags2[0].Message.Description, "'missing-real'") {
		t.Fatalf("p2 diagnostics = %+v, want 1 error for 'missing-real'", diags2)
	}
	if !t2.ObservedExternalFS() {
		t.Fatal("p2 warm CachedByFS hit did not propagate ObservedExternalFS")
	}

	// Another sibling Program with a distinct CWD exercising multiManifestDepsKey + realPackageNameKey.
	p3 := newProg("/third-cwd", "/shared/src/a.ts").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t3)
	diags3 := lintWithRule(p3, "/shared/src/a.ts", "/shared", &rule.OptionCache{}, multiOpts)
	if len(diags3) != 1 || !strings.Contains(diags3[0].Message.Description, "'missing-real'") {
		t.Fatalf("p3 diagnostics = %+v, want 1 error for 'missing-real'", diags3)
	}
	if !t3.ObservedExternalFS() {
		t.Fatal("p3 warm CachedByFS hit did not propagate ObservedExternalFS")
	}

	// Verify zero package.json reads on a no-import file with explicit single packageDir on a fresh sibling Program.
	p4 := newProg("/fourth-cwd", "/shared/src/empty.ts").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t4)
	beforeEmpty := counting.pkgReads.Load()
	diags4 := lintWithRule(p4, "/shared/src/empty.ts", "/shared", &rule.OptionCache{}, []any{map[string]any{"packageDir": "/shared"}})
	if len(diags4) != 0 {
		t.Fatalf("p4 unexpected diagnostics: %+v", diags4)
	}
	if got := counting.pkgReads.Load(); got != beforeEmpty {
		t.Fatalf("p4 single packageDir re-read package.json: %d -> %d", beforeEmpty, got)
	}
	if !t4.ObservedExternalFS() {
		t.Fatal("p4 warm single-manifest CachedByFS hit did not propagate ObservedExternalFS")
	}
}
