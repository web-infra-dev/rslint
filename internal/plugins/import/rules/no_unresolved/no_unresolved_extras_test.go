package no_unresolved_test

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_unresolved"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil/embedfs"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// BenchmarkNoUnresolvedResolverConfiguration measures a warm per-file rule
// invocation, including configuration preparation and module collection.
// Direct contexts exercise mutable Go compatibility; environment contexts
// exercise the immutable configuration identity bound by the native executor.
func BenchmarkNoUnresolvedResolverConfiguration(b *testing.B) {
	projects := make([]any, 64)
	for i := range projects {
		projects[i] = fmt.Sprintf("packages/pkg-%d/tsconfig.json", i)
	}
	for _, configured := range []struct {
		name     string
		settings map[string]any
	}{
		{"default", nil},
		{"typescript-one-project", map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{"project": "tsconfig.json"}}}},
		{"typescript-64-projects", map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{"project": projects}}}},
	} {
		for _, immutable := range []bool{false, true} {
			mode := "direct"
			if immutable {
				mode = "environment"
			}
			b.Run(configured.name+"/"+mode, func(b *testing.B) {
				const file = "/resolver-bench/input.ts"
				fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
					file: "import './dep';", "/resolver-bench/dep.ts": "export {};",
				})
				p, err := program.NewFromRoots(program.RootOptions{
					Host: hostfs.CreateCompilerHost("/resolver-bench", fs), CompilerOptions: &core.CompilerOptions{},
					RootFileNames: []string{file}, SingleThreaded: true,
				})
				if err != nil {
					b.Fatal(err)
				}
				ctx := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(file), Settings: configured.settings}, p)
				if immutable {
					environment := &rule.RuleEnvironment{Settings: configured.settings}
					ctx = ctx.WithFileCache(rule.NewFileCacheWithEnvironment("/resolver-bench", environment))
				}
				no_unresolved.NoUnresolvedRule.Run(ctx, nil)
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					no_unresolved.NoUnresolvedRule.Run(ctx, nil)
				}
			})
		}
	}
}

func unresolvedRoot(t *testing.T, insensitive bool) embedfs.Root {
	t.Helper()
	root := fixtures.GetRootDir()
	root.Dir = "/no-unresolved"
	files := map[string]string{}
	for _, fixture := range []string{"upstream", "extras"} {
		archive := txtarfs.MustParseFile(t, "testdata/"+fixture+".txtar")
		names, err := archive.FileNames("")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			data, err := archive.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			files[tspath.ResolvePath(root.Dir, name)] = string(data)
		}
	}
	root.FS = hostfs.NewOverlayVFS(root.FS, files)
	if insensitive {
		paths := map[string]string{}
		for file := range files {
			for file != "" && file != "/" {
				paths[strings.ToLower(file)] = file
				file = tspath.GetDirectoryPath(file)
			}
		}
		root.FS = caseInsensitiveFS{FS: root.FS, paths: paths}
	}
	return root
}

// Simulate both filesystem modes on every host, preserving directory spelling.
type caseInsensitiveFS struct {
	vfs.FS
	paths map[string]string
}

func (fs caseInsensitiveFS) actual(path string) string {
	if actual, ok := fs.paths[strings.ToLower(path)]; ok {
		return actual
	}
	return path
}
func (fs caseInsensitiveFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseInsensitive }
func (fs caseInsensitiveFS) FileExists(path tspath.RootedFilePath) bool {
	return fs.FS.FileExists(tspath.RootedFilePathFromAbsolute(fs.actual(path.AsString())))
}
func (fs caseInsensitiveFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return fs.FS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(fs.actual(path.AsString())))
}
func (fs caseInsensitiveFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	return fs.FS.ReadFile(tspath.RootedFilePathFromAbsolute(fs.actual(path.AsString())))
}
func (fs caseInsensitiveFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return fs.FS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(fs.actual(path.AsString())))
}
func (fs caseInsensitiveFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	return fs.FS.Realpath(tspath.RootedPathFromAbsolute(fs.actual(path.AsString())))
}

func unresolvedErrors(code string, names ...string) []rule_tester.InvalidTestCaseError {
	errors := make([]rule_tester.InvalidTestCaseError, 0, len(names))
	from := 0
	for _, name := range names {
		start := strings.Index(code[from:], "'"+name+"'") + from
		if start < from {
			panic("missing expected literal: " + name)
		}
		prefix := code[:start]
		lineStart := strings.LastIndexByte(prefix, '\n') + 1
		line := strings.Count(prefix, "\n") + 1
		column := ecmascript.StringCodeUnitCount(prefix[lineStart:]) + 1
		errors = append(errors, rule_tester.InvalidTestCaseError{
			MessageId: "", Message: "Unable to resolve path to module '" + name + "'.",
			Line: line, Column: column, EndLine: line, EndColumn: column + ecmascript.StringCodeUnitCount(name) + 2,
		})
		from = start + len(name) + 2
	}
	return errors
}

func TestNoUnresolvedExtras(t *testing.T) {
	root := unresolvedRoot(t, false)
	valid := []rule_tester.ValidTestCase{
		{Code: `import './bar';`, Options: map[string]any{}},
		{Code: `import source from './bar' with { type: 'text' };`},
		{Code: `import './bar';`, Options: map[string]any{"esmodule": true, "commonjs": false, "amd": false, "caseSensitive": true, "caseSensitiveStrict": false}},
		{Code: `import 'missing'; export * from 'missing'; import('missing');`, Options: map[string]any{"esmodule": false}},
		{Code: "require(`missing`); import(`missing`); import(`${name}`); require('missing' as string); require!( 'missing' ); (require as any)('missing');", Options: map[string]any{"commonjs": true}},
		{Code: `obj.require('missing'); obj?.require('missing'); require.resolve('missing'); new require('missing'); import value = require('missing'); type T = import('missing').T;`, Options: map[string]any{"commonjs": true}},
		{Code: `export type * from 'missing'; export type * as ns from 'missing'; import type T from 'missing';`},
		{FileName: "script.js", Code: "/** @import { Value } from 'missing' */\n/** @type {import('missing').Value} */\nlet value;"},
		{Code: `define('named', ['missing'], callback); define(['missing']); define([...list, 0, , null], callback);`, Options: map[string]any{"amd": true}},
		{Code: `import 'virtual/generated';`, Options: map[string]any{"ignore": []any{`(?<=virtual/)generated$`}}},
		{Code: `require('ignored'); define(['ignored'], callback); import('ignored');`, Options: map[string]any{"commonjs": true, "amd": true, "ignore": []any{"^ignored$"}}},
		{Code: `import 'node:fs/promises'; import '_http_agent'; import 'module';`},
		{Code: `import '_stream_readable';`},
		{Code: `import '_stream_readable';`, Settings: map[string]any{"import/resolver": "typescript"}},
		{Code: `import 'exact/subpath';`, Settings: map[string]any{"import/core-modules": []any{"exact/subpath"}, "import/resolver": "missing"}},
		{Code: `import 'entry-fallback'; import 'legacy-exports'; import './runtime.node'; import './unparsed.css';`},
		{Code: `import './only-types';`, Settings: map[string]any{"import/resolver": "typescript"}},
		// The native TypeScript adapter uses the bound project, not resolver-plugin options.
		{Code: `import './only-types';`, Settings: map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{"project": "missing.json", "alwaysTryTypes": false}}}},
		{Code: `import './bar';`, Settings: map[string]any{"import/resolver": []any{"typescript", "node"}}},
		{Code: `import './bar';`, Settings: map[string]any{"import/resolver": []any{nil, "node"}}},
		{Code: `import './bar';`, Settings: map[string]any{"import/resolver": []any{map[string]any{"node": map[string]any{"extensions": []any{}}}, "missing-resolver", "node"}}},
		{Code: `import 'jsx-module/foo';`, Settings: map[string]any{"import/resolver": map[string]any{"node": map[string]any{"extensions": []any{".jsx"}}}}},
		{Code: `import 'src-bar';`, Settings: map[string]any{"import/resolver": map[string]any{"node": map[string]any{"moduleDirectory": "src-root"}}}},
		{Code: `import './bar.js';`, Settings: map[string]any{"import/resolver": map[string]any{"node": map[string]any{"extensions": []any{}}}}},
	}
	invalid := []rule_tester.InvalidTestCase{
		{Code: `import '\u006dissing';`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "", Message: "Unable to resolve path to module 'missing'.", Line: 1, Column: 8, EndLine: 1, EndColumn: 22}}},
		{Code: "import 'miss\\\ning';", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "", Message: "Unable to resolve path to module 'missing'.", Line: 1, Column: 8, EndLine: 2, EndColumn: 5}}},
	}
	add := func(code string, options any, settings map[string]any, names ...string) {
		invalid = append(invalid, rule_tester.InvalidTestCase{Code: code, Options: options, Settings: settings, Errors: unresolvedErrors(code, names...)})
	}
	add(`import '_stream_wrap'; import 'node:_stream_wrap';`, nil, nil, "_stream_wrap", "node:_stream_wrap")
	add(`import '_stream_wrap'; import 'node:_stream_wrap';`, nil, map[string]any{"import/resolver": "typescript"}, "_stream_wrap", "node:_stream_wrap")
	add(`(require)(('missing')); require?.('optional');`, map[string]any{"commonjs": true}, nil, "missing", "optional")
	add(`/** @type {any} */ (require)('cast-callee'); require(/** @type {string} */ ('cast-source'));`, map[string]any{"commonjs": true}, nil, "cast-callee", "cast-source")
	invalid[len(invalid)-1].FileName = "script.js"
	add(`define(/** @type {string[]} */ (['cast-array']), callback);`, map[string]any{"amd": true}, nil, "cast-array")
	invalid[len(invalid)-1].FileName = "script.js"
	add(`function f(require) { require('shadowed'); }`, map[string]any{"commonjs": true}, nil, "shadowed")
	add(`(define)((['missing', 'require', 'exports', 'module']), callback);`, map[string]any{"amd": true}, nil, "missing")
	add(`import { type T } from 'inline'; export { type T } from 'inline-export';`, nil, nil, "inline", "inline-export")
	add(`import(('dynamic')); import('attributes', { with: { type: 'json' } });`, nil, nil, "dynamic", "attributes")
	add(`import ''; export {} from ''; import('');`, nil, nil, "", "", "")
	add("const emoji = '😀'; import 'missing';\nexport * from\n  '另一个';", nil, nil, "missing", "另一个")
	add(`const el = <C value={import('jsx')} />;`, nil, nil, "jsx")
	invalid[len(invalid)-1].FileName = "element.tsx"
	add(`import 'ignored-by-setting';`, nil, map[string]any{"import/ignore": []any{".*"}}, "ignored-by-setting")
	add(`import './only-types'; import 'only-types-package'; import 'fs/not-a-builtin';`, nil, map[string]any{"import/resolver": "node"}, "./only-types", "only-types-package", "fs/not-a-builtin")
	add(`import 'exact/subpath';`, nil, map[string]any{"import/core-modules": []any{"exact"}}, "exact/subpath")
	add(`import './bar';`, nil, map[string]any{"import/resolver": map[string]any{"node": map[string]any{"extensions": []any{}}}}, "./bar")
	add(`import './bar';`, nil, map[string]any{"import/resolver": []any{"node", map[string]any{"node": map[string]any{"extensions": []any{}}}}}, "./bar")
	// The node resolver reads a query as part of the file name.
	add(`import './bar.js?raw';`, nil, map[string]any{"import/resolver": "node"}, "./bar.js?raw")
	add(`import './jsx/MyUncoolComponent.jsx';`, map[string]any{"caseSensitive": false}, nil, "./jsx/MyUncoolComponent.jsx")
	add(`import 'missing'; require('checked');`, map[string]any{"esmodule": false, "commonjs": true}, nil, "checked")
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &no_unresolved.NoUnresolvedRule, valid, invalid)
}

// Without resolver settings, node resolves first and the TypeScript project
// covers aliases, `.js` -> `.ts` imports and `exports`-only packages.
func TestNoUnresolvedDefaultResolver(t *testing.T) {
	root := unresolvedRoot(t, false)
	const fileName = "default-resolver/src/input.ts"
	const tsconfig = "default-resolver/tsconfig.json"
	code := `import '@/util'; import './util.js'; import 'exports-only'; import './style.css';`
	node := map[string]any{"import/resolver": "node"}
	rule_tester.RunRuleTester(root, tsconfig, t, &no_unresolved.NoUnresolvedRule,
		[]rule_tester.ValidTestCase{
			{Code: code, FileName: fileName},
			{Code: code, FileName: fileName, Settings: map[string]any{"import/resolver": false}},
			// Declarations satisfy the TypeScript resolver, as they do upstream.
			{Code: `import './types-only';`, FileName: fileName},
			// The TypeScript resolver also resolves files TypeScript does not load.
			{Code: `import './style.css?inline'; import '@/style.css';`, FileName: fileName},
		},
		[]rule_tester.InvalidTestCase{
			{Code: `import '@/missing'; import './missing.js';`, FileName: fileName, Errors: unresolvedErrors(`import '@/missing'; import './missing.js';`, "@/missing", "./missing.js")},
			{Code: code, FileName: fileName, Settings: node, Errors: unresolvedErrors(code, "@/util", "./util.js", "exports-only")},
			{Code: code, FileName: fileName, Settings: map[string]any{"import/resolve": map[string]any{}}, Errors: unresolvedErrors(code, "@/util", "./util.js", "exports-only")},
			{Code: `import './types-only';`, FileName: fileName, Settings: node, Errors: unresolvedErrors(`import './types-only';`, "./types-only")},
		})
}

// eslint-import-resolver-typescript v4.4.4 also resolves files TypeScript does
// not load, through tsconfig paths and enhanced-resolve lookup.
func TestNoUnresolvedTypeScriptFallback(t *testing.T) {
	root := unresolvedRoot(t, false)
	const fileName = "typescript-fallback/src/input.ts"
	const tsconfig = "typescript-fallback/tsconfig.json"
	typescript := map[string]any{"import/resolver": "typescript"}
	missing := `import '@/missing.css'; import './missing.css'; import 'pkg/missing.css'; import 'exported/private/hidden.css';`
	rule_tester.RunRuleTester(root, tsconfig, t, &no_unresolved.NoUnresolvedRule,
		[]rule_tester.ValidTestCase{
			{Code: `import '@/style.css'; import './style.css'; import './style.css?inline'; import '@/util';`, FileName: fileName, Settings: typescript},
			// A later paths target is tried when an earlier one is missing.
			{Code: `import '~/logo.svg';`, FileName: fileName, Settings: typescript},
			{Code: `import './legacy.js'; import 'pkg/dist/reset.css'; import 'exported/style.css';`, FileName: fileName, Settings: typescript},
			// The query and fragment are dropped before paths are matched and substituted.
			{Code: `import '@icons/logo?raw'; import 'theme?inline'; import '@icons/logo?raw?x'; import '@icons/logo#icon';`, FileName: fileName, Settings: typescript},
			// A leading `#` is part of the name, not a fragment.
			{Code: `import '#lib/style.css'; import '#lib/style.css?raw';`, FileName: fileName, Settings: typescript},
			// A suffix after the leading `#` is still dropped.
			{Code: `import '#style?inline'; import '#style#x'; import '#theme?inline'; import '#icons/logo?raw'; import '#icons/logo#a';`, FileName: fileName, Settings: typescript},
		},
		[]rule_tester.InvalidTestCase{
			// Package exports still restrict which files can be imported.
			{Code: missing, FileName: fileName, Settings: typescript, Errors: unresolvedErrors(missing, "@/missing.css", "./missing.css", "pkg/missing.css", "exported/private/hidden.css")},
			// Substituting `ghost?raw` would yield `ghost?raw.svg` and resolve ghost.ts.
			{Code: `import '@icons/ghost?raw';`, FileName: fileName, Settings: typescript, Errors: unresolvedErrors(`import '@icons/ghost?raw';`, "@icons/ghost?raw")},
			{Code: `import '@icons/ghost?raw?x'; import '@icons/ghost#icon';`, FileName: fileName, Settings: typescript, Errors: unresolvedErrors(`import '@icons/ghost?raw?x'; import '@icons/ghost#icon';`, "@icons/ghost?raw?x", "@icons/ghost#icon")},
			{Code: `import '#icons/ghost?raw'; import '#icons/ghost#a';`, FileName: fileName, Settings: typescript, Errors: unresolvedErrors(`import '#icons/ghost?raw'; import '#icons/ghost#a';`, "#icons/ghost?raw", "#icons/ghost#a")},
		})

	// When compilerOptions.baseUrl is set, fallback paths expand relative to baseUrl,
	// missed aliases still check baseUrl, and package / #imports lookups keep TS targets.
	t.Run("baseUrl", func(t *testing.T) {
		const baseURLFile = "typescript-fallback-baseurl/src/input.ts"
		rule_tester.RunRuleTester(root, "typescript-fallback-baseurl/tsconfig.json", t, &no_unresolved.NoUnresolvedRule,
			[]rule_tester.ValidTestCase{
				{Code: `import '~assets/in-src'; import '~assets/in-src.svg'; import '~assets/dark#v2'; import '~root/icon.svg'; import 'widgets'; import 'typed-only'; import 'widget/sub'; import '#local';`, FileName: baseURLFile, Settings: typescript},
			},
			[]rule_tester.InvalidTestCase{
				{Code: `import '~assets/util'; import '~assets/icon.svg'; import 'icons/missing.svg?raw';`, FileName: baseURLFile, Settings: typescript, Errors: unresolvedErrors(`import '~assets/util'; import '~assets/icon.svg'; import 'icons/missing.svg?raw';`, "~assets/util", "~assets/icon.svg", "icons/missing.svg?raw")},
			})
	})

	// Under a case-insensitive filesystem whose Realpath canonicalizes case,
	// baseUrl/paths lookups must preserve authored casing for caseSensitive checks.
	t.Run("baseUrlCaseSensitive", func(t *testing.T) {
		ciRoot := unresolvedRoot(t, true)
		const baseURLFile = "typescript-fallback-baseurl/src/input.ts"
		rule_tester.RunRuleTester(ciRoot, "typescript-fallback-baseurl/tsconfig.json", t, &no_unresolved.NoUnresolvedRule,
			[]rule_tester.ValidTestCase{
				{Code: `import '~assets/in-src'; import 'widgets';`, FileName: baseURLFile, Settings: typescript},
			},
			[]rule_tester.InvalidTestCase{
				{
					Code:     `import '~assets/IN-SRC'; import 'WIDGETS';`,
					FileName: baseURLFile,
					Settings: typescript,
					Errors: []rule_tester.InvalidTestCaseError{
						{Message: "Casing of ~assets/IN-SRC does not match the underlying filesystem.", Line: 1, Column: 8, EndLine: 1, EndColumn: 24},
						{Message: "Casing of WIDGETS does not match the underlying filesystem.", Line: 1, Column: 33, EndLine: 1, EndColumn: 42},
					},
				},
			})
	})
}

func TestNoUnresolvedIgnoreValidation(t *testing.T) {
	if err := ruleschema.Validate(no_unresolved.NoUnresolvedRule.Schema, []any{map[string]any{"ignore": []any{"["}}}); err == nil {
		t.Fatal("an invalid ignore expression must fail configuration validation")
	}
}

func TestNoUnresolvedCaseCache(t *testing.T) {
	root := unresolvedRoot(t, true)
	file := tspath.ResolvePath(root.Dir, "input.js")
	code := `import '/NO-UNRESOLVED/bar.js';`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: code})
	p, err := program.NewFromRoots(program.RootOptions{
		Host: hostfs.CreateCompilerHost(root.Dir, fs), CompilerOptions: program.SourceOnlyCompilerOptions(),
		RootFileNames: []string{file}, SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Reuse the same Program: strictness and the process cwd must not share
	// cached results, and a failed check must not poison a later relaxed one.
	for _, test := range []struct {
		cwd    string
		strict bool
		want   int
	}{
		{root.Dir, false, 0}, {root.Dir, true, 1}, {"/", false, 1}, {root.Dir, false, 0},
	} {
		var diagnostics []rule.RuleDiagnostic
		ctx := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(file)}, p).
			WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory(test.cwd)).
			WithReporter(no_unresolved.NoUnresolvedRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) })
		no_unresolved.NoUnresolvedRule.Run(ctx, []any{map[string]any{"caseSensitiveStrict": test.strict}})
		if len(diagnostics) != test.want {
			t.Fatalf("cwd=%q strict=%v: got %#v, want %d diagnostics", test.cwd, test.strict, diagnostics, test.want)
		}
		if test.want > 0 {
			d := diagnostics[0]
			if d.Message.Id != "" || d.Message.Description != "Casing of /NO-UNRESOLVED/bar.js does not match the underlying filesystem." || d.Range != core.NewTextRange(7, len(code)-1) || d.FixesPtr != nil || d.Suggestions != nil {
				t.Fatalf("unexpected casing diagnostic: %#v", d)
			}
		}
	}
}

func TestNoUnresolvedSourceOnly(t *testing.T) {
	root := unresolvedRoot(t, false)
	file := tspath.ResolvePath(root.Dir, "input.js")
	code := `import './malformed.js'; import './bar.json'; import 'missing';`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: code})
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(root.Dir, fs),
		CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue},
		RootFileNames:   []string{file}, SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics []rule.RuleDiagnostic
	ctx := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(file)}, p).WithReporter(
		no_unresolved.NoUnresolvedRule.Name, rule.SeverityError,
		func(diagnostic rule.RuleDiagnostic) { diagnostics = append(diagnostics, diagnostic) },
	)
	no_unresolved.NoUnresolvedRule.Run(ctx, nil)
	if len(diagnostics) != 1 || diagnostics[0].Message.Description != "Unable to resolve path to module 'missing'." {
		t.Fatalf("source-only diagnostics = %#v", diagnostics)
	}
	diagnostic := diagnostics[0]
	start := strings.Index(code, "'missing'")
	if diagnostic.Message.Id != "" || diagnostic.Range != core.NewTextRange(start, start+len("'missing'")) || diagnostic.FixesPtr != nil || diagnostic.Suggestions != nil {
		t.Fatalf("source-only diagnostic range or artifacts = %#v", diagnostic)
	}
	if len(p.SourceFiles()) != 1 {
		t.Fatal("runtime resolution loaded dependency ASTs into the source-only Program")
	}
}

func TestNoUnresolvedSymlinkImporter(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/extras.txtar")
	root := tspath.NormalizePath(archive.Materialize(t, "symlink"))
	project := tspath.ResolvePath(root, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tspath.ResolvePath(root, "real/package"), tspath.ResolvePath(project, "source")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation is unavailable: %v", err)
		}
		t.Fatal(err)
	}
	file := tspath.ResolvePath(project, "source/input.js")
	p, err := program.NewFromRoots(program.RootOptions{
		Host: hostfs.CreateCompilerHost(root, osvfs.FS()), CompilerOptions: program.SourceOnlyCompilerOptions(),
		RootFileNames: []string{file}, SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, preserve := range []bool{true, false} {
		var diagnostics []rule.RuleDiagnostic
		ctx := program.BindContext(rule.RuleContext{
			SourceFile: p.GetSourceFile(file),
			Settings:   map[string]any{"import/resolver": map[string]any{"node": map[string]any{"preserveSymlinks": preserve}}},
		}, p).WithReporter(no_unresolved.NoUnresolvedRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) })
		no_unresolved.NoUnresolvedRule.Run(ctx, nil)
		if preserve {
			if len(diagnostics) != 1 || diagnostics[0].Message.Description != "Unable to resolve path to module 'dependency'." || diagnostics[0].Message.Id != "" || diagnostics[0].Range != core.NewTextRange(7, 19) || diagnostics[0].FixesPtr != nil || diagnostics[0].Suggestions != nil {
				t.Fatalf("preserved symlink diagnostics = %#v", diagnostics)
			}
		} else if len(diagnostics) != 0 {
			t.Fatalf("real importer directory must find dependency: %#v", diagnostics)
		}
	}
}

func TestNoUnresolvedScopedContentMappers(t *testing.T) {
	const dir = "/no-unresolved-scoped-content-mappers"
	files := map[string]string{
		tspath.ResolvePath(dir, "node_modules/mapper/package.json"): `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
		tspath.ResolvePath(dir, "tsconfig.json"): `{
			"compilerOptions": {
				"noLib": true,
				"module": "esnext",
				"moduleResolution": "bundler",
				"moduleSuffixes": [".native", ""],
				"paths": {
					"#config/*": ["./config/*"],
					"#assets/*": ["./assets/*"]
				}
			},
			"contentMappers": [{
				"package": "mapper",
				"extensions": [".toml"],
				"include": ["config/**/*.toml"]
			}],
			"include": ["app.ts"]
		}`,
		tspath.ResolvePath(dir, "app.ts"):                  "export {};\n",
		tspath.ResolvePath(dir, "config/site.native.toml"): "title = 'allowed'\n",
		tspath.ResolvePath(dir, "assets/site.native.toml"): "title = 'excluded'\n",
	}
	root := embedfs.Root{
		Dir: dir,
		FS:  hostfs.NewOverlayVFS(osvfs.FS(), files),
	}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &no_unresolved.NoUnresolvedRule,
		[]rule_tester.ValidTestCase{
			{FileName: "app.ts", Code: `import '#config/site.toml';`},
		},
		[]rule_tester.InvalidTestCase{
			{
				FileName: "app.ts",
				Code:     `import '#assets/site.toml';`,
				Errors:   unresolvedErrors(`import '#assets/site.toml';`, "#assets/site.toml"),
			},
		},
	)
}

func TestNoUnresolvedTypeScriptRootAliasSelfMain(t *testing.T) {
	const dir = "/no-unresolved-ts-root-alias-self-main"
	files := map[string]string{
		tspath.ResolvePath(dir, "tsconfig.json"): `{"compilerOptions":{"baseUrl":".","paths":{"app-root":["."]}}}`,
		tspath.ResolvePath(dir, "package.json"):  `{"main":"./."}`,
		tspath.ResolvePath(dir, "index.json"):    `{}`,
		tspath.ResolvePath(dir, "file.ts"):       `import "app-root";`,
	}
	root := embedfs.Root{
		Dir: dir,
		FS:  hostfs.NewOverlayVFS(osvfs.FS(), files),
	}
	typescript := map[string]any{"import/resolver": "typescript"}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &no_unresolved.NoUnresolvedRule,
		[]rule_tester.ValidTestCase{
			{FileName: "file.ts", Code: `import "app-root";`, Settings: typescript},
			// Default resolver chain must also resolve app-root cleanly.
			{FileName: "file.ts", Code: `import "app-root";`},
		},
		[]rule_tester.InvalidTestCase{
			{
				FileName: "file.ts",
				Code:     `import "app-root"; import './missing';`,
				Settings: typescript,
				Errors:   unresolvedErrors(`import "app-root"; import './missing';`, "./missing"),
			},
		},
	)
}

type countingCaseInsensitiveFS struct {
	caseInsensitiveFS
	mu    sync.Mutex
	calls map[string]int
}

func (f *countingCaseInsensitiveFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	key := strings.ToLower(path.AsString())
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[key]++
	f.mu.Unlock()
	return f.caseInsensitiveFS.GetAccessibleEntries(path)
}

func (f *countingCaseInsensitiveFS) entriesCalls(dir string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[strings.ToLower(dir)]
}

func TestNoUnresolvedExactCaseUniverseSharing(t *testing.T) {
	t.Parallel()

	const rootDir = "/exact-case-universe"
	files := map[string]string{
		tspath.ResolvePath(rootDir, "src/a/b/dep1.js"):   "export const a = 1;",
		tspath.ResolvePath(rootDir, "src/a/b/dep2.js"):   "export const b = 2;",
		tspath.ResolvePath(rootDir, "src/a/b/batch1.js"): "import './dep1.js'; import './dep2.js';",
		tspath.ResolvePath(rootDir, "src/a/b/batch2.js"): "import './dep1.js'; import './DEP2.js';",
	}
	paths := map[string]string{}
	for file := range files {
		for file != "" && file != "/" {
			paths[strings.ToLower(file)] = file
			file = tspath.GetDirectoryPath(file)
		}
	}
	overlay := hostfs.NewOverlayVFS(osvfs.FS(), files)
	countingFS := &countingCaseInsensitiveFS{
		caseInsensitiveFS: caseInsensitiveFS{FS: overlay, paths: paths},
	}

	batch1File := tspath.ResolvePath(rootDir, "src/a/b/batch1.js")
	batch2File := tspath.ResolvePath(rootDir, "src/a/b/batch2.js")
	compilerOpts := program.SourceOnlyCompilerOptions()
	universe, err := program.NewRootUniverse(program.RootUniverseOptions{
		RootFileNames:   []string{batch1File, batch2File},
		Host:            hostfs.CreateCompilerHost(rootDir, countingFS),
		CompilerOptions: compilerOpts,
	})
	if err != nil {
		t.Fatal(err)
	}

	batch1, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{batch1File},
		CompilerOptions: compilerOpts,
		Universe:        universe,
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedFS := program.NewSharedFSCache()
	batch1 = batch1.WithSharedFSCache(sharedFS)
	var diags1 []rule.RuleDiagnostic
	ctx1 := program.BindContext(rule.RuleContext{SourceFile: batch1.GetSourceFile(batch1File)}, batch1).
		WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory(rootDir)).
		WithReporter(no_unresolved.NoUnresolvedRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) { diags1 = append(diags1, d) })
	no_unresolved.NoUnresolvedRule.Run(ctx1, nil)
	if len(diags1) != 0 {
		t.Fatalf("batch 1 unexpected diagnostics: %#v", diags1)
	}

	batch2, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{batch2File},
		CompilerOptions: compilerOpts,
		Universe:        universe,
	})
	if err != nil {
		t.Fatal(err)
	}
	var tracker program.ExternalReadTracker
	trackedBatch2 := batch2.WithSharedFSCache(sharedFS).WithExternalReadTracker(&tracker)
	var diags2 []rule.RuleDiagnostic
	ctx2 := program.BindContext(rule.RuleContext{SourceFile: trackedBatch2.GetSourceFile(batch2File)}, trackedBatch2).
		WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory(rootDir)).
		WithReporter(no_unresolved.NoUnresolvedRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) { diags2 = append(diags2, d) })
	no_unresolved.NoUnresolvedRule.Run(ctx2, nil)
	if len(diags2) != 1 || diags2[0].Message.Description != "Casing of ./DEP2.js does not match the underlying filesystem." {
		t.Fatalf("batch 2 diagnostics = %#v, want single casing error for ./DEP2.js", diags2)
	}
	if !tracker.ObservedExternalFS() {
		t.Fatal("batch 2 cached exact-case verification did not propagate ObservedExternalFS")
	}

	// A separate Program (outside the first RootUniverse) sharing the same
	// SharedFSCache must also reuse cached ExactCaseVerifier entries without
	// re-listing directories, while propagating ObservedExternalFS.
	sibling, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{batch2File},
		Host:            hostfs.CreateCompilerHost(rootDir+"/src", countingFS),
		CompilerOptions: compilerOpts,
	})
	if err != nil {
		t.Fatal(err)
	}
	var siblingTracker program.ExternalReadTracker
	trackedSibling := sibling.WithSharedFSCache(sharedFS).WithExternalReadTracker(&siblingTracker)
	var diags3 []rule.RuleDiagnostic
	ctx3 := program.BindContext(rule.RuleContext{SourceFile: trackedSibling.GetSourceFile(batch2File)}, trackedSibling).
		WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory(rootDir)).
		WithReporter(no_unresolved.NoUnresolvedRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) { diags3 = append(diags3, d) })
	no_unresolved.NoUnresolvedRule.Run(ctx3, nil)
	if len(diags3) != 1 || diags3[0].Message.Description != "Casing of ./DEP2.js does not match the underlying filesystem." {
		t.Fatalf("sibling diagnostics = %#v, want single casing error for ./DEP2.js", diags3)
	}
	if !siblingTracker.ObservedExternalFS() {
		t.Fatal("sibling SharedFSCache exact-case verification did not propagate ObservedExternalFS")
	}

	// Each directory up to rootDir must be listed AT MOST ONCE across both batches and sibling Program.
	for _, dir := range []string{rootDir, rootDir + "/src", rootDir + "/src/a", rootDir + "/src/a/b"} {
		if got := countingFS.entriesCalls(dir); got != 1 {
			t.Fatalf("GetAccessibleEntries(%q) across batches and sibling = %d, want 1", dir, got)
		}
	}
}
