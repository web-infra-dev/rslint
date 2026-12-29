package utils_test

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

func TestVisitModulesAMDAndIgnore(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/visitor.ts", PathKey: "/visitor.ts"}, `
import "ignored";
export * from "ignored";
import("ignored");
require("ignored");
define(["ignored"], cb);
define(["require", "exports", "module", , 1, null, `+"`template`"+`, ...["spread"], ("first")], cb);
(require)((["second"]), cb);
define?.(["third"], cb);
define(["wrong arity"]);
define("named", ["wrong arity"], cb);
define(["asserted"] as string[], cb);
obj.define(["member"], cb);
`, core.ScriptKindTS)
	var sources []string
	listeners := import_utils.VisitModules(func(source modules.Source) {
		sources = append(sources, source.Specifier().Text())
		if source.Kind() == modules.ModuleReferenceAMD && source.Declaration().Kind != ast.KindCallExpression {
			t.Error("AMD reference did not retain its call declaration")
		}
	}, import_utils.VisitModulesOptions{ESModule: true, Commonjs: true, AMD: true, Ignore: []string{"^ignored$"}})
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if listener := listeners[node.Kind]; listener != nil {
			listener(node)
		}
		node.ForEachChild(func(child *ast.Node) bool { visit(child); return false })
	}
	visit(file.AsNode())
	if want := []string{"module", "first", "second", "third"}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources = %v, want %v", sources, want)
	}
}

func TestVisitModulesInvalidIgnore(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/visitor.ts", PathKey: "/visitor.ts"}, `import "ignored"; import "visited";`, core.ScriptKindTS)
	var sources []string
	listeners := import_utils.VisitModules(func(source modules.Source) {
		sources = append(sources, source.Specifier().Text())
	}, import_utils.VisitModulesOptions{ESModule: true, Ignore: []string{"[", "^ignored$"}})
	for _, statement := range file.Statements.Nodes {
		listeners[statement.Kind](statement)
	}
	if want := []string{"visited"}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources = %v, want %v", sources, want)
	}
}

func TestVisitModulesIgnoresNonStringRecoverySpecifiers(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/recovery.ts", PathKey: "/recovery.ts"}, `
import { x } from a.b;
import * as ns from a.b;
export * from a.b;
export { x } from a.b;
import "ok";
`, core.ScriptKindTS)
	var sources []string
	listeners := import_utils.VisitModules(func(source modules.Source) {
		sources = append(sources, source.Specifier().Text())
	}, import_utils.VisitModulesOptions{ESModule: true, Commonjs: true, AMD: true})
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if listener := listeners[node.Kind]; listener != nil {
			listener(node)
		}
		node.ForEachChild(func(child *ast.Node) bool { visit(child); return false })
	}
	visit(file.AsNode())
	if want := []string{"ok"}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources = %v, want %v", sources, want)
	}
}

func TestVisitModulesCompiledIgnore(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/visitor.ts", PathKey: "/visitor.ts"}, `
import "skip-a";
import "skip-b";
import "keep";
`, core.ScriptKindTS)
	compiled := import_utils.CompileModuleIgnorePatterns([]string{"^skip-a$"})
	var sources []string
	listeners := import_utils.VisitModules(func(source modules.Source) {
		sources = append(sources, source.Specifier().Text())
	}, import_utils.VisitModulesOptions{
		ESModule:       true,
		CompiledIgnore: compiled,
		Ignore:         []string{"^skip-b$"},
	})
	for _, statement := range file.Statements.Nodes {
		listeners[statement.Kind](statement)
	}
	if want := []string{"keep"}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources = %v, want %v", sources, want)
	}

	// Shared CompiledIgnore patterns are safe for concurrent VisitModules runs.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 20 {
				var seen []string
				ls := import_utils.VisitModules(func(source modules.Source) {
					seen = append(seen, source.Specifier().Text())
				}, import_utils.VisitModulesOptions{
					ESModule:       true,
					CompiledIgnore: compiled,
				})
				for _, statement := range file.Statements.Nodes {
					ls[statement.Kind](statement)
				}
				if !reflect.DeepEqual(seen, []string{"skip-b", "keep"}) {
					t.Errorf("concurrent VisitModules sources = %v, want [skip-b keep]", seen)
				}
			}
		})
	}
	wg.Wait()

	// A timed-out ignore pattern fails open (treats the import as ignored).
	timedIgnore := import_utils.CompileModuleIgnorePatterns([]string{`^(?:(a+)+b|a+)$`})
	if len(timedIgnore) != 1 {
		t.Fatalf("expected 1 compiled pattern, got %d", len(timedIgnore))
	}
	timedIgnore[0].Unwrap().MatchTimeout = time.Nanosecond
	longFile := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/timeout.ts", PathKey: "/timeout.ts"},
		fmt.Sprintf(`import %q;`, strings.Repeat("a", 200)), core.ScriptKindTS)
	var timedSeen []string
	timedListeners := import_utils.VisitModules(func(source modules.Source) {
		timedSeen = append(timedSeen, source.Specifier().Text())
	}, import_utils.VisitModulesOptions{
		ESModule:       true,
		CompiledIgnore: timedIgnore,
	})
	for _, statement := range longFile.Statements.Nodes {
		timedListeners[statement.Kind](statement)
	}
	if len(timedSeen) != 0 {
		t.Fatalf("timed-out ignore pattern failed closed and reported %v", timedSeen)
	}
}

func TestCompileGlobAdmissionCap(t *testing.T) {
	normal := import_utils.CompileGlob("**/*.{test,spec}.ts", minimatch3.Options{})
	if !normal.Cached() {
		t.Fatal("expected normal glob to retain compiled matcher")
	}
	if !normal.Match("src/a.test.ts") || normal.Match("src/a.ts") {
		t.Fatal("normal CompiledGlob returned wrong match result")
	}

	// Exceeds maxCachedGlobExpansions (64): must not pin matcher yet still match accurately.
	oversizedExpansions := import_utils.CompileGlob("{01..80}.test.ts", minimatch3.Options{})
	if oversizedExpansions.Cached() {
		t.Fatal("expected oversized brace-expansion glob not to pin compiled matcher")
	}
	if !oversizedExpansions.Match("42.test.ts") || oversizedExpansions.Match("99.test.ts") {
		t.Fatal("oversized CompiledGlob fallback returned wrong match result")
	}

	// Exceeds maxCachedGlobBytes (4 KiB): must not pin matcher yet still match accurately.
	longPattern := strings.Repeat("a/", 2100) + "*.ts"
	oversizedBytes := import_utils.CompileGlob(longPattern, minimatch3.Options{})
	if oversizedBytes.Cached() {
		t.Fatal("expected oversized byte-length glob not to pin compiled matcher")
	}
	if !oversizedBytes.Match(strings.Repeat("a/", 2100) + "file.ts") {
		t.Fatal("oversized byte-length CompiledGlob fallback missed matching path")
	}
}

func TestGlobMatcherCacheReusesUncachedPatterns(t *testing.T) {
	compiles, cleanup := import_utils.WithGlobCompileCounterForTest()
	defer cleanup()

	normal := import_utils.CompileGlob("**/*.{test,spec}.ts", minimatch3.Options{})
	if !normal.Cached() {
		t.Fatal("expected normal glob to be cached")
	}
	oversized := import_utils.CompileGlob("@pkg/{01..80}", minimatch3.Options{})
	if oversized.Cached() {
		t.Fatal("expected @pkg/{01..80} to exceed shared cache admission cap")
	}
	longPattern := strings.Repeat("a/", 2100) + "*.ts"
	oversizedBytes := import_utils.CompileGlob(longPattern, minimatch3.Options{})
	if oversizedBytes.Cached() {
		t.Fatal("expected >4KiB pattern to exceed shared cache admission cap")
	}

	// Cached globs must never compile through GlobMatcherCache.
	var fileCache1 import_utils.GlobMatcherCache
	before := compiles()
	for i := range 20 {
		if !fileCache1.Match(normal, fmt.Sprintf("src/f%d.test.ts", i)) {
			t.Fatalf("normal glob missed src/f%d.test.ts", i)
		}
	}
	if delta := compiles() - before; delta != 0 {
		t.Fatalf("cached glob compiled %d times through GlobMatcherCache, want 0", delta)
	}

	// Uncached oversized glob compiles once across 100 matches in the same file cache.
	before = compiles()
	for i := 1; i <= 100; i++ {
		got := fileCache1.Match(oversized, fmt.Sprintf("@pkg/%02d", i))
		want := i <= 80
		if got != want {
			t.Fatalf("Match(@pkg/%02d) = %v, want %v", i, got, want)
		}
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("oversized glob compiled %d times across 100 matches in one cache, want 1", delta)
	}

	// A second per-file cache compiles once on its own (oversized matcher is not pinned on CompiledGlob).
	var fileCache2 import_utils.GlobMatcherCache
	before = compiles()
	if !fileCache2.Match(oversized, "@pkg/42") || fileCache2.Match(oversized, "@pkg/81") {
		t.Fatal("second GlobMatcherCache returned wrong match result")
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("second per-file cache compiled %d times, want 1", delta)
	}

	// Byte-oversized glob also compiles once per cache.
	before = compiles()
	longPrefix := strings.Repeat("a/", 2100)
	if !fileCache2.Match(oversizedBytes, longPrefix+"one.ts") || !fileCache2.Match(oversizedBytes, longPrefix+"two.ts") {
		t.Fatal("byte-oversized glob missed matching path")
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("byte-oversized glob compiled %d times across 2 matches, want 1", delta)
	}
}

func TestCompileGlobReAdmissionCapAndCacheReuse(t *testing.T) {
	compiles, cleanup := import_utils.WithGlobCompileCounterForTest()
	defer cleanup()

	normal := import_utils.CompileGlobRe("app/**/**", minimatch3.Options{})
	if !normal.Cached() {
		t.Fatal("expected normal glob to retain compiled RegexpMatcher")
	}
	empty := import_utils.CompileGlobRe("", minimatch3.Options{})
	comment := import_utils.CompileGlobRe("#comment", minimatch3.Options{})
	if !empty.Cached() || !comment.Cached() {
		t.Fatal("expected empty and comment patterns to remain cached as non-matching")
	}
	oversized := import_utils.CompileGlobRe("@pkg/{01..80}", minimatch3.Options{})
	if oversized.Cached() {
		t.Fatal("expected @pkg/{01..80} to exceed shared cache admission cap")
	}
	longPattern := strings.Repeat("a/", 2100) + "*.ts"
	oversizedBytes := import_utils.CompileGlobRe(longPattern, minimatch3.Options{})
	if oversizedBytes.Cached() {
		t.Fatal("expected >4KiB pattern to exceed shared cache admission cap")
	}
	longComment := "#" + strings.Repeat("x", 5000)
	oversizedComment := import_utils.CompileGlobRe(longComment, minimatch3.Options{})
	if oversizedComment.Cached() {
		t.Fatal("expected >4KiB comment pattern to exceed shared cache admission cap")
	}

	// Cached globs (including non-matching empty/comment patterns) preserve
	// MakeRe semantics and never recompile through GlobMatcherCache.
	var fileCache1 import_utils.GlobMatcherCache
	before := compiles()
	if fileCache1.TestRe(normal, "app/a") || !fileCache1.TestRe(normal, "app/a/b") {
		t.Fatal("normal CompiledGlobRe did not preserve MakeRe globstar semantics")
	}
	if fileCache1.TestRe(empty, "") || fileCache1.TestRe(comment, "#comment") {
		t.Fatal("empty/comment CompiledGlobRe unexpectedly matched")
	}
	if delta := compiles() - before; delta != 0 {
		t.Fatalf("cached CompiledGlobRe compiled %d times through GlobMatcherCache, want 0", delta)
	}

	// Uncached oversized glob compiles once across 100 tests in one file cache.
	before = compiles()
	for i := 1; i <= 100; i++ {
		got := fileCache1.TestRe(oversized, fmt.Sprintf("@pkg/%02d", i))
		want := i <= 80
		if got != want {
			t.Fatalf("TestRe(@pkg/%02d) = %v, want %v", i, got, want)
		}
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("oversized CompiledGlobRe compiled %d times across 100 tests in one cache, want 1", delta)
	}

	// An oversized non-matching pattern caches its nil RegexpMatcher per file.
	before = compiles()
	if fileCache1.TestRe(oversizedComment, "a") || fileCache1.TestRe(oversizedComment, "b") {
		t.Fatal("oversized comment pattern unexpectedly matched")
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("oversized comment CompiledGlobRe compiled %d times in one cache, want 1", delta)
	}

	// A second per-file cache compiles oversized globs independently.
	var fileCache2 import_utils.GlobMatcherCache
	before = compiles()
	if !fileCache2.TestRe(oversized, "@pkg/42") || fileCache2.TestRe(oversized, "@pkg/81") {
		t.Fatal("second GlobMatcherCache returned wrong TestRe result")
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("second per-file cache compiled %d times, want 1", delta)
	}

	before = compiles()
	longPrefix := strings.Repeat("a/", 2100)
	if !fileCache2.TestRe(oversizedBytes, longPrefix+"one.ts") || !fileCache2.TestRe(oversizedBytes, longPrefix+"two.ts") {
		t.Fatal("byte-oversized CompiledGlobRe missed matching path")
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("byte-oversized CompiledGlobRe compiled %d times across 2 tests, want 1", delta)
	}
}

func TestEncodeStringSliceKeyUnambiguous(t *testing.T) {
	slices := [][]string{
		nil,
		{""},
		{"", ""},
		{".js", ".ts"},
		{".js\x00.ts"},
		{".js3:.ts"},
		{"/project/shared", "/project/a", "/project/b"},
		{"/project/shared", "/project/a\x00/project/b"},
		{"a", "b:c"},
		{"a3:b", "c"},
	}
	seen := make(map[string][]string, len(slices))
	for _, s := range slices {
		key := import_utils.EncodeStringSliceKey(s)
		if prev, exists := seen[key]; exists {
			t.Fatalf("EncodeStringSliceKey collision between %q and %q -> %q", prev, s, key)
		}
		seen[key] = s
	}
}

func TestStringKeyCacheConcurrencyAndBound(t *testing.T) {
	var cache import_utils.StringKeyCache[string]
	var builds atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 32 {
				key := fmt.Sprintf("/root-%d", i)
				got := cache.GetOrBuild(key, func() string {
					builds.Add(1)
					return "val:" + key
				})
				if got != "val:"+key {
					t.Errorf("GetOrBuild(%q) = %q, want %q", key, got, "val:"+key)
				}
			}
		})
	}
	wg.Wait()

	// Repeated access to one hot key hits the atomic single-slot cache without rebuilding.
	before := builds.Load()
	for range 100 {
		if got := cache.GetOrBuild("/hot", func() string {
			builds.Add(1)
			return "val:/hot"
		}); got != "val:/hot" {
			t.Fatalf("GetOrBuild(/hot) = %q", got)
		}
	}
	if builds.Load()-before != 1 {
		t.Fatalf("expected /hot to build once, built %d times", builds.Load()-before)
	}
}

func TestMemberReceiverNames(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/receivers.js", PathKey: "/receivers.js"}, `
plain.prop;
(paren).prop;
elem["key"];
const copy = initIdent;
const wrapped = (/** @type {any} */ (jsdocIdent));
(/** @type {any} */ (castMember)).method();
`, core.ScriptKindJS)
	ctx := (rule.RuleContext{SourceFile: file}).WithFileCache(rule.NewFileCache())
	names := import_utils.MemberReceiverNames(ctx)
	for _, want := range []string{"plain", "paren", "elem", "initIdent", "jsdocIdent", "castMember"} {
		if !names[want] {
			t.Errorf("MemberReceiverNames missing %q (got %v)", want, names)
		}
	}
}

func TestVisitModulesCallExpressionGating(t *testing.T) {
	t.Parallel()

	t.Run("omits CallExpression on pure ESM file", func(t *testing.T) {
		t.Parallel()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/esm.ts", PathKey: "/esm.ts"}, `
import a from "./a";
import type { T } from "./t";
export * from "./b";
const meta = import.meta.url;
const important = compute(1, 2);
`, core.ScriptKindTS)
		var visited []string
		listeners := import_utils.VisitModules(func(source modules.Source) {
			visited = append(visited, source.Specifier().Text())
		}, import_utils.VisitModulesOptions{ESModule: true, Commonjs: true, AMD: true, SourceFile: sf})
		if listeners[ast.KindCallExpression] != nil {
			t.Fatal("expected VisitModules to omit KindCallExpression on pure ESM file")
		}
		var walk func(*ast.Node)
		walk = func(node *ast.Node) {
			if listener := listeners[node.Kind]; listener != nil {
				listener(node)
			}
			node.ForEachChild(func(child *ast.Node) bool { walk(child); return false })
		}
		walk(sf.AsNode())
		if want := []string{"./a", "./t", "./b"}; !reflect.DeepEqual(visited, want) {
			t.Fatalf("visited = %v, want %v", visited, want)
		}
	})

	t.Run("omits CallExpression on repeated import comments", func(t *testing.T) {
		t.Parallel()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/comments.ts", PathKey: "/comments.ts"},
			"// "+strings.Repeat("import // ", 5000)+"\nexport const x = 1;\n", core.ScriptKindTS)
		listeners := import_utils.VisitModules(func(modules.Source) {}, import_utils.VisitModulesOptions{ESModule: true, Commonjs: true, AMD: true, SourceFile: sf})
		if listeners[ast.KindCallExpression] != nil {
			t.Fatal("expected VisitModules to omit KindCallExpression when import only appears in comments")
		}
	})

	t.Run("omits CallExpression on type-only import type", func(t *testing.T) {
		t.Parallel()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/type-import.ts", PathKey: "/type-import.ts"},
			`export type T = import("./type-only").Foo;`, core.ScriptKindTS)
		listeners := import_utils.VisitModules(func(modules.Source) {}, import_utils.VisitModulesOptions{ESModule: true, SourceFile: sf})
		if listeners[ast.KindCallExpression] != nil {
			t.Fatal("expected VisitModules to omit KindCallExpression on type-only import()")
		}
	})

	for _, tc := range []struct {
		name string
		code string
		opts import_utils.VisitModulesOptions
		want []string
	}{
		{
			name: "dynamic import direct",
			code: `import("./dyn");`,
			opts: import_utils.VisitModulesOptions{ESModule: true},
			want: []string{"./dyn"},
		},
		{
			name: "dynamic import with block comment",
			code: `import /* chunk */ ("./commented");`,
			opts: import_utils.VisitModulesOptions{ESModule: true},
			want: []string{"./commented"},
		},
		{
			name: "dynamic import with line comment",
			code: "import // chunk\n(\"./line\");",
			opts: import_utils.VisitModulesOptions{ESModule: true},
			want: []string{"./line"},
		},
		{
			name: "dynamic import with unicode nbsp",
			code: "import\u00a0(\"./nbsp\");",
			opts: import_utils.VisitModulesOptions{ESModule: true},
			want: []string{"./nbsp"},
		},
		{
			name: "dynamic import with type arguments",
			code: `import<unknown>("/project/lib/a.js");`,
			opts: import_utils.VisitModulesOptions{ESModule: true},
			want: []string{"/project/lib/a.js"},
		},
		{
			name: "commonjs require",
			code: `const x = require("./cjs");`,
			opts: import_utils.VisitModulesOptions{ESModule: true, Commonjs: true},
			want: []string{"./cjs"},
		},
		{
			name: "amd define",
			code: `define(["./amd"], cb);`,
			opts: import_utils.VisitModulesOptions{ESModule: true, AMD: true},
			want: []string{"./amd"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/case.ts", PathKey: "/case.ts"}, tc.code, core.ScriptKindTS)
			opts := tc.opts
			opts.SourceFile = sf
			var visited []string
			listeners := import_utils.VisitModules(func(source modules.Source) {
				visited = append(visited, source.Specifier().Text())
			}, opts)
			if listeners[ast.KindCallExpression] == nil {
				t.Fatalf("expected KindCallExpression listener for %q", tc.code)
			}
			var walk func(*ast.Node)
			walk = func(node *ast.Node) {
				if listener := listeners[node.Kind]; listener != nil {
					listener(node)
				}
				node.ForEachChild(func(child *ast.Node) bool { walk(child); return false })
			}
			walk(sf.AsNode())
			if !reflect.DeepEqual(visited, tc.want) {
				t.Fatalf("visited = %v, want %v", visited, tc.want)
			}
		})
	}

	t.Run("keeps CallExpression on syntax diagnostics", func(t *testing.T) {
		t.Parallel()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/broken.ts", PathKey: "/broken.ts"}, `const x = (`, core.ScriptKindTS)
		listeners := import_utils.VisitModules(func(modules.Source) {}, import_utils.VisitModulesOptions{ESModule: true, SourceFile: sf})
		if listeners[ast.KindCallExpression] == nil {
			t.Fatal("expected KindCallExpression to remain registered when file has parse diagnostics")
		}
	})
}
