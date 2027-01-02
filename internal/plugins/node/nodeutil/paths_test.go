// cspell:ignore npmignore
package nodeutil

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

func packageRoot(t testing.TB) rule_tester.Root {
	t.Helper()
	base := fixtures.GetRootDir()
	directory := tspath.ResolvePath(base.Dir, "node-package-tests")
	return rule_tester.Root{Dir: directory, FS: hostfs.NewOverlayVFS(base.FS, map[string]string{
		tspath.ResolvePath(directory, "tsconfig.json"): `{"compilerOptions":{"allowJs":true,"noEmit":true},"include":["**/*"]}`,
	})}
}

func TestBinAliases(t *testing.T) {
	for _, bin := range []any{[]any{"bin/test"}, map[string]any{"cli": "bin/test"}, "bin/test"} {
		if !isBinFile("/pkg/bin/test.js", bin, "/pkg", tspath.CaseSensitive) {
			t.Errorf("bin resolution failed: %#v", bin)
		}
	}
	for _, bin := range []any{nil, false, 42, "", map[string]any{"cli": false}} {
		if isBinFile("/pkg/bin/test.js", bin, "/pkg", tspath.CaseSensitive) {
			t.Errorf("invalid bin matched: %#v", bin)
		}
	}
	for _, sensitive := range []bool{true, false} {
		for _, test := range []struct {
			directory, file, bin string
			want                 bool
		}{
			{"/pkg", "/pkg/bin/CLI.js", "bin/cli.js", !sensitive},
			{"/pkg", "/pkg/bin/CLI.js", "bin/cli", !sensitive},
			{"/pkg", "/pkg/bin/CLI/index.js", "bin/cli", !sensitive},
			{"/pkg", "/pkg/BIN/CLI.JS", "bin/cli", !sensitive},
			{"/pkg", "/pkg/BIN/CLI/INDEX.JS", "bin/cli", !sensitive},
			{"/pkg", "/pkg/BIN/CLI/INDEX", "bin/cli", !sensitive},
			{"/pkg", "/pkg/bin/cli.jsx", "bin/cli", false},
			{"/pkg", "/pkg/bin/cli/myindex.js", "bin/cli", false},
			{"/pkg", "/pkg/bin/cli/index.js.js", "bin/cli", false},
			{"/pkg", "/pkg/中文😀/CLI/INDEX.JS", "中文😀/cli", !sensitive},
			{"/pkg", "/pkg/bin/İ.js", "bin/i.js", false},
			{"/pkg", "/pkg/bin/i.js", "bin/İ.js", false},
			{"/pkg", "/pkg/bin/K.js", "bin/k.js", !sensitive},
			{"C:/pkg", "c:/pkg/bin/cli.js", `bin\cli.js`, true},
			{"C:/pkg", "D:/pkg/bin/cli.js", "bin/cli.js", false},
			{"//server/share/pkg", "//SERVER/share/pkg/bin/cli.js", "bin/cli.js", true},
			{"//server/share/pkg", "//server/other/pkg/bin/cli.js", "bin/cli.js", false},
		} {
			cs := tspath.CaseInsensitive
			if sensitive {
				cs = tspath.CaseSensitive
			}
			if got := isBinFile(test.file, test.bin, test.directory, cs); got != test.want {
				t.Errorf("bin %q matching %q (case sensitive %v) = %v, want %v", test.bin, test.file, sensitive, got, test.want)
			}
		}
	}
}

func TestWorkspaceDependencyPatterns(t *testing.T) {
	for _, test := range []struct {
		name     string
		patterns any
		want     bool
	}{
		{"packages/app", []any{`./{packages,apps}/*/`}, true},
		{"packages/app", map[string]any{"packages": []any{`packages/@(app|lib)`}}, true},
		{"packages/.hidden", []any{`packages/*`}, true},
		// Upstream treats 1..3 literally.
		{"packages/2", []any{`packages/{1..3}`}, true},
		// Upstream treats ^ as a literal class member; minimatch negates it.
		{"packages/app", []any{`packages/[^a]*`}, false},
		{"packages/lib", []any{`packages/[^a]*`}, true},
		// The ! form negates character classes in both matchers.
		{"packages/app", []any{`packages/[!a]*`}, false},
		{"packages/lib", []any{`packages/[!a]*`}, true},
		{"packages/excluded", []any{`!packages/excluded`, `packages/*`}, false},
		{"packages/app", []any{`packages\*\`}, true},
		{"123", []any{123.0}, true},
		{"packages/app", []any{"", "!", "packages/other"}, false},
		{"packages/app", map[string]any{"packages": false}, false},
	} {
		if got := matchesWorkspace(test.name, test.patterns); got != test.want {
			t.Errorf("matchesWorkspace(%q, %#v) = %v, want %v", test.name, test.patterns, got, test.want)
		}
	}
}

func TestConvertPath(t *testing.T) {
	for _, test := range []struct{ pattern, input, want string }{
		{"src/**", "src/bin/test.js", "bin/test.js"},
		{`src/\*.js`, "src/*.js", "src/*.js"},
		{`src/\*.js`, "src/a.js", "src/a.js"},
		{"src/file?.js", "src/file?.js", "file?.js"},
		{"src/file[ab].js", "src/file[ab].js", "file[ab].js"},
		{"src/a.js ", "src/a.js ", "a.js "},
		{"src/a.js ", "src/a.js", "src/a.js"},
		{"src/file?.js", "src/file1.js", "src/file1.js"},
		{"src/[ab].js", "src/a.js", "src/a.js"},
		{"src/{a,b}.js", "src/a.js", "src/a.js"},
		{"src/**", "src/.hidden.js", ".hidden.js"},
	} {
		got, ok := ConvertPathForContext(rule.RuleContext{}, test.input, []any{map[string]any{"convertPath": map[string]any{test.pattern: []any{"^src/", ""}}}})
		if !ok || got != test.want {
			t.Errorf("%q with %q = %q, %v; want %q", test.input, test.pattern, got, ok, test.want)
		}
	}
	// Object order is unavailable after config decoding. Use array form when
	// overlapping patterns need priority; this is an explicit documented difference.
	mapping := map[string]any{"src/**": []any{"^src/", "first/"}, "**": []any{"^src/", "second/"}}
	got, ok := ConvertPathForContext(rule.RuleContext{}, "src/a.js", []any{map[string]any{"convertPath": mapping}})
	if !ok || got != "second/a.js" {
		t.Fatalf("object order = %q, %v", got, ok)
	}
	ordered := []any{map[string]any{"include": []any{"src/**"}, "replace": []any{"^src/", "first/"}}, map[string]any{"include": []any{"**"}, "replace": []any{"^src/", "second/"}}}
	got, ok = ConvertPathForContext(rule.RuleContext{}, "src/a.js", []any{map[string]any{"convertPath": ordered}})
	if !ok || got != "first/a.js" {
		t.Fatalf("array order = %q, %v", got, ok)
	}
	// Named and unnamed captures share JavaScript's lexical numbering.
	got, ok = ConvertPathForContext(rule.RuleContext{}, "src/cli.js", []any{map[string]any{"convertPath": map[string]any{"**": []any{`(?<dir>src)/(.*)`, "$1/$2"}}}})
	if !ok || got != "src/cli.js" {
		t.Fatalf("mixed capture numbering = %q, %v", got, ok)
	}
	// Reusing compiled expressions must preserve first-match priority and must
	// not let an invalid later entry suppress earlier successful conversions.
	for _, invalid := range []any{[]any{"[", "unused"}, []any{"missing replacement"}} {
		converter := compilePathConversion([]any{
			map[string]any{"include": []any{"src/**"}, "exclude": []any{"src/skip.js"}, "replace": []any{`^src/(.*)$`, "dist/$1"}},
			map[string]any{"include": []any{"**"}, "replace": invalid},
		})
		for _, test := range []struct {
			input, want string
			ok          bool
		}{
			{"src/a.js", "dist/a.js", true},
			{"src/b.js", "dist/b.js", true},
			{"src/skip.js", "src/skip.js", false},
			{"other.js", "other.js", false},
			{"src/a.js", "dist/a.js", true},
		} {
			got, ok := converter.convert(test.input)
			if got != test.want || ok != test.ok {
				t.Errorf("reused conversion of %q = %q, %v; want %q, %v", test.input, got, ok, test.want, test.ok)
			}
		}
	}
}

func TestPublicationGenerationAndConfiguration(t *testing.T) {
	base := packageRoot(t)
	create := func(ignore string) *lintprogram.Program {
		t.Helper()
		root := base
		root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
			tspath.ResolvePath(root.Dir, "pkg/package.json"):            `{"files":["lib"],"main":"main.js"}`,
			tspath.ResolvePath(root.Dir, "pkg/.npmignore"):              ignore,
			tspath.ResolvePath(root.Dir, "pkg/nested/package.json"):     `{"files":["lib"],"main":"README.js"}`,
			tspath.ResolvePath(root.Dir, "pkg/lib/nested/package.json"): `{"files":[]}`,
			tspath.ResolvePath(root.Dir, "pkg/lib/nested/.npmignore"):   "ignored.js\n!restored.js",
			tspath.ResolvePath(root.Dir, "pkg/lib/git/.gitignore"):      "ignored.js",
			tspath.ResolvePath(root.Dir, "pkg/lib/blocked/.npmignore"):  "!restored.js",
			tspath.ResolvePath(root.Dir, "pkg/lib/empty/.npmignore"):    "",
			tspath.ResolvePath(root.Dir, "pkg/lib/empty/.gitignore"):    "ignored.js",
			tspath.ResolvePath(root.Dir, "empty/package.json"):          `{}`,
		})
		raw, _, err := rule_tester.NewProgramHelper(root).CreateTestProgram("hello();", "pkg/lib/a.js", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		return lintprogram.NewFromCompiler(raw)
	}
	first, second := create("lib/a.js\nlib/nested/restored.js\nlib/blocked/"), create("lib/b.js")
	file := tspath.ResolvePath(base.Dir, "pkg/lib/a.js")
	directory := tspath.GetDirectoryPath(tspath.GetDirectoryPath(file))
	unpublished := func(p *lintprogram.Program, relative string) bool {
		return IsUnpublished(p, packagejson.FindNearestValid(p, file), tspath.ResolvePath(directory, relative))
	}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			if !unpublished(first, "lib/a.js") || unpublished(second, "lib/a.js") {
				t.Error("ignore state leaked across Program generations")
			}
			// One Program can serve different configured files.
			if !MatchIgnorePatterns(first, []string{"lib/**"}, "lib/a.js") || MatchIgnorePatterns(first, []string{"lib/**", "!lib/a.js"}, "lib/a.js") {
				t.Error("pattern order or configuration was lost")
			}
			if MatchIgnorePatterns(first, []string{"*.js\n!a.js"}, "b.js") || !MatchIgnorePatterns(first, []string{"*.js", "!a.js"}, "b.js") {
				t.Error("pattern list boundaries collided")
			}
			if unpublished(first, "README.js") {
				t.Error("root README was affected by the Program working directory")
			}
			if unpublished(first, "main.js") || unpublished(first, "package.json") {
				t.Error("always-published metadata was excluded")
			}
			if !unpublished(first, "nested/lib/a.js") || !unpublished(first, "nested/README.js") || unpublished(first, "lib/nested/private.js") {
				t.Error("nested package metadata changed the source package's publication policy")
			}
			if !unpublished(first, "lib/nested/ignored.js") || unpublished(first, "lib/nested/restored.js") || !unpublished(first, "lib/git/ignored.js") {
				t.Error("nested ignore files lost their matching or negation semantics")
			}
			if !unpublished(first, "lib/blocked/restored.js") || unpublished(first, "lib/empty/ignored.js") {
				t.Error("nested ignore files reopened a directory or ignored npmignore precedence")
			}
			if unpublished(first, "../pkg/lib/nested/private.js") || !unpublished(first, "../pkg-other/lib/a.js") || !unpublished(first, "D:/outside.js") {
				t.Error("converted target escaped the publishing package boundary")
			}
			if IsUnpublished(first, packagejson.FindNearestValid(first, tspath.ResolvePath(base.Dir, "empty/..hidden.js")), tspath.ResolvePath(base.Dir, "empty/..hidden.js")) || !unpublished(first, "../lib/a.js") || !unpublished(first, "dir/../../lib/a.js") {
				t.Error("ancestor detection did not respect path components")
			}
		})
	}
	group.Wait()
}

// Expectations from Node's path.posix.isAbsolute and path.win32.isAbsolute.
func TestIsAbsolutePath(t *testing.T) {
	for _, tc := range []struct {
		name           string
		posix, windows bool
	}{
		{"", false, false}, {".", false, false}, {"../module", false, false},
		{"file:///a", false, false}, {"^/untitled", false, false},
		{"/server", true, true}, {`\server`, false, true},
		{"//server/share", true, true}, {`\\server\share`, false, true},
		{"C:", false, false}, {"C:module", false, false},
		{"C:/server", false, true}, {`C:\server`, false, true}, {"1:/server", false, false},
	} {
		want := tc.posix
		if filepath.Separator == '\\' {
			want = tc.windows
		}
		if got := IsAbsolutePath(tc.name); got != want {
			t.Errorf("IsAbsolutePath(%q) = %v, want %v", tc.name, got, want)
		}
	}
}

// Publication only reads metadata; keep filesystem casing independent of the host.
type publicationFS struct {
	vfs.FS
	files         map[string]string
	caseSensitive bool
}

func (fs *publicationFS) CaseSensitivity() tspath.CaseSensitivity {
	if fs.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func (fs *publicationFS) ReadFile(name tspath.RootedFilePath) (string, bool) {
	text, ok := fs.files[fs.CaseSensitivity().Canonicalize(name.AsString())]
	return text, ok
}

func TestPublicationCrossPlatformPaths(t *testing.T) {
	for _, directory := range []string{"/Work/Pkg", "C:/Work/Pkg", "//Server/Share/Work/Pkg"} {
		for _, caseSensitive := range []bool{true, false} {
			name := directory + "/insensitive"
			if caseSensitive {
				name = directory + "/sensitive"
			}
			t.Run(name, func(t *testing.T) {
				fs := &publicationFS{caseSensitive: caseSensitive, files: map[string]string{}}
				for relative, text := range map[string]string{
					"package.json":               `{"files":["lib","..hidden.js"],"main":"main.js"}`,
					".npmignore":                 "lib/ignored.js\r\nlib/nested/restored.js\r\nlib/blocked/\r\n",
					"lib/nested/.npmignore":      "ignored.js\r\n!restored.js\r\n",
					"lib/blocked/.npmignore":     "!restored.js\r\n",
					"lib/中文 space[1]/.npmignore": "ignored.js\r\n",
				} {
					fs.files[fs.CaseSensitivity().Canonicalize(tspath.ResolvePath(directory, relative))] = text
				}
				p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
					Host: hostfs.CreateCompilerHost(directory, fs), CompilerOptions: &core.CompilerOptions{},
				})
				if err != nil {
					t.Fatal(err)
				}
				pkg := packagejson.Read(p, directory)
				if pkg == nil {
					t.Fatal("missing package fixture")
				}
				for _, test := range []struct {
					path string
					want bool
				}{
					{"lib/a.js", false}, {`lib\nested\..\a.js`, false},
					{"lib/ignored.js", true}, {"lib/nested/ignored.js", true},
					{"lib/nested/restored.js", false}, {"lib/blocked/restored.js", true},
					{"lib/NESTED/ignored.js", !caseSensitive},
					{"lib/中文 space[1]/ignored.js", true}, {"lib/中文 space[1]/a.js", false},
					{"main.js", false}, {"MAIN.js", caseSensitive}, {"README.js", false}, {"..hidden.js", false},
					{"maİn.js", true},
					{"../Pkg/lib/a.js", false}, {"../Pkg-other/lib/a.js", true},
					{`..\outside.js`, true}, {"lib/../../outside.js", true},
					{"D:/Work/Pkg/lib/a.js", true}, {"//Other/Share/Work/Pkg/lib/a.js", true},
					{"//Server/Other/Work/Pkg/lib/a.js", true},
					{strings.Replace(directory, "C:", "c:", 1) + "/lib/a.js", false},
					{strings.Replace(directory, "Server", "server", 1) + "/lib/a.js", false},
					{strings.Replace(directory, "Share", "share", 1) + "/lib/a.js", caseSensitive && strings.Contains(directory, "/Share/")},
					{strings.Replace(directory, "Pkg", "pkg", 1) + "/lib/a.js", caseSensitive},
					{strings.Replace(directory, "Pkg", "pkg", 1) + "/lib/nested/restored.js", caseSensitive},
					{strings.Replace(directory, "Pkg", "pkg", 1) + "/lib/nested/ignored.js", true},
				} {
					if got := IsUnpublished(p, pkg, tspath.ResolvePath(directory, test.path)); got != test.want {
						t.Errorf("IsUnpublished(%q) = %v, want %v", test.path, got, test.want)
					}
				}
			})
		}
	}
}

func TestConvertPathForContextCaching(t *testing.T) {
	base := packageRoot(t)
	raw, _, err := rule_tester.NewProgramHelper(base).CreateTestProgram("export const x = 1;", "pkg/src/cli.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := lintprogram.NewFromCompiler(raw)

	optRule := []any{map[string]any{"convertPath": map[string]any{"src/**": []any{"^src/", "opt-out/"}}}}
	optNilConvert := []any{map[string]any{"convertPath": nil}}
	nSettings := map[string]any{
		"n":    map[string]any{"convertPath": map[string]any{"src/**": []any{"^src/", "n-out/"}}},
		"node": map[string]any{"convertPath": map[string]any{"src/**": []any{"^src/", "node-out/"}}},
	}
	nodeOnlySettings := map[string]any{
		"node": map[string]any{"convertPath": map[string]any{"src/**": []any{"^src/", "node-out/"}}},
	}

	envN := &rule.RuleEnvironment{Settings: nSettings}
	fcN := rule.NewFileCacheWithEnvironment(base.Dir, envN)
	fcN.Options = new(rule.OptionCache)
	ctxN := lintprogram.BindContext(rule.RuleContext{Settings: nSettings}, p).WithFileCache(fcN)

	// Rule options override shared settings and share their compiled converter via OptionCache.
	if got, ok := ConvertPathForContext(ctxN, "src/a.ts", optRule); !ok || got != "opt-out/a.ts" {
		t.Fatalf("rule options override = %q, %v; want opt-out/a.ts", got, ok)
	}
	// Nil options inherit settings.n over settings.node and share via autofix-pure
	// rule.CachedByEnvironment without observing Program.
	var tracker lintprogram.ExternalReadTracker
	trackedCtxN := lintprogram.BindContext(rule.RuleContext{Settings: nSettings}, p.WithExternalReadTracker(&tracker)).WithFileCache(fcN)
	if got, ok := ConvertPathForContext(trackedCtxN, "src/a.ts", nil); !ok || got != "n-out/a.ts" {
		t.Fatalf("settings.n conversion = %q, %v; want n-out/a.ts", got, ok)
	}
	if tracker.ObservedProgram() {
		t.Fatal("ConvertPathForContext via settings.n observed Program, want autofix-pure rule.CachedByEnvironment")
	}
	// Explicit nil convertPath in rule options falls through to shared settings.
	if got, ok := ConvertPathForContext(ctxN, "src/a.ts", optNilConvert); !ok || got != "n-out/a.ts" {
		t.Fatalf("nil convertPath fallthrough = %q, %v; want n-out/a.ts", got, ok)
	}

	// Separate environment with only settings.node does not collide with settings.n cache.
	envNode := &rule.RuleEnvironment{Settings: nodeOnlySettings}
	fcNode := rule.NewFileCacheWithEnvironment(base.Dir, envNode)
	fcNode.Options = new(rule.OptionCache)
	ctxNode := lintprogram.BindContext(rule.RuleContext{Settings: nodeOnlySettings}, p).WithFileCache(fcNode)
	if got, ok := ConvertPathForContext(ctxNode, "src/a.ts", nil); !ok || got != "node-out/a.ts" {
		t.Fatalf("settings.node conversion = %q, %v; want node-out/a.ts", got, ok)
	}

	// Bound environment with nil Settings must not cache mutable ctx.Settings onto env.
	nilSettingsEnv := &rule.RuleEnvironment{}
	mutableSettings := map[string]any{
		"n": map[string]any{"convertPath": map[string]any{"src/**": []any{"^src/", "first/"}}},
	}
	ctxNilEnvSettings := lintprogram.BindContext(rule.RuleContext{Settings: mutableSettings}, p).
		WithFileCache(rule.NewFileCacheWithEnvironment(base.Dir, nilSettingsEnv))
	if got, ok := ConvertPathForContext(ctxNilEnvSettings, "src/a.ts", nil); !ok || got != "first/a.ts" {
		t.Fatalf("first mutable conversion = %q, %v; want first/a.ts", got, ok)
	}
	mutableSettings["n"] = map[string]any{"convertPath": map[string]any{"src/**": []any{"^src/", "second/"}}}
	if got, ok := ConvertPathForContext(ctxNilEnvSettings, "src/a.ts", nil); !ok || got != "second/a.ts" {
		t.Fatalf("second mutable conversion = %q, %v; want second/a.ts", got, ok)
	}

	// Unconfigured options and settings return the original path without allocating.
	ctxEmpty := lintprogram.BindContext(rule.RuleContext{}, p).WithFileCache(rule.NewFileCache())
	if allocs := testing.AllocsPerRun(50, func() {
		if got, ok := ConvertPathForContext(ctxEmpty, "src/a.ts", nil); !ok || got != "src/a.ts" {
			t.Fatalf("empty conversion = %q, %v", got, ok)
		}
	}); allocs != 0 {
		t.Fatalf("empty ConvertPathForContext allocated %v times, want 0", allocs)
	}

	// Verify concurrent cached option & environment conversions are race-free.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if got, ok := ConvertPathForContext(ctxN, "src/a.ts", optRule); !ok || got != "opt-out/a.ts" {
					t.Errorf("concurrent option conversion = %q, %v", got, ok)
				}
				if got, ok := ConvertPathForContext(ctxN, "src/a.ts", nil); !ok || got != "n-out/a.ts" {
					t.Errorf("concurrent settings.n conversion = %q, %v", got, ok)
				}
				if got, ok := ConvertPathForContext(ctxNode, "src/a.ts", nil); !ok || got != "node-out/a.ts" {
					t.Errorf("concurrent settings.node conversion = %q, %v", got, ok)
				}
			}
		})
	}
	wg.Wait()
}

func TestPublicationCheckReusesOversizedGlobCachePerFile(t *testing.T) {
	base := packageRoot(t)
	root := base
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, "pkg/package.json"): `{"files":["lib/{1..65}.js"]}`,
	})
	raw, sf, err := rule_tester.NewProgramHelper(root).CreateTestProgram("export {};", "pkg/lib/1.js", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := lintprogram.NewFromCompiler(raw)
	ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, p)

	// Warm package publication metadata in the Program cache first so the
	// assertion isolates per-file PublicationCheck glob compilation.
	if warm := NewPublicationCheck(ctx, nil); warm == nil {
		t.Fatal("expected NewPublicationCheck to succeed for published file")
	}

	compiles, cleanup := minimatch3.WithGlobCompileCounterForTest()
	defer cleanup()

	before := compiles()
	check := NewPublicationCheck(ctx, nil)
	if check == nil {
		t.Fatal("expected NewPublicationCheck to succeed")
	}
	for i := 2; i <= 33; i++ {
		target := tspath.ResolvePath(root.Dir, fmt.Sprintf("pkg/lib/%d.js", i))
		if check.IsUnpublishedFile(target) {
			t.Fatalf("lib/%d.js reported unpublished, want published", i)
		}
	}
	if delta := compiles() - before; delta != 1 {
		t.Fatalf("oversized glob compiled %d times across NewPublicationCheck + 32 targets, want 1", delta)
	}

	// Non-matching targets also reuse the fallback `/**` pattern within the same file check.
	if !check.IsUnpublishedFile(tspath.ResolvePath(root.Dir, "pkg/lib/66.js")) {
		t.Fatal("lib/66.js reported published, want unpublished")
	}
	afterMiss := compiles()
	if !check.IsUnpublishedFile(tspath.ResolvePath(root.Dir, "pkg/lib/67.js")) {
		t.Fatal("lib/67.js reported published, want unpublished")
	}
	if compiles() != afterMiss {
		t.Fatalf("second non-matching target recompiled oversized glob (%d -> %d)", afterMiss, compiles())
	}

	// A separate PublicationCheck (next file) compiles on its own rather than
	// retaining the oversized matcher across files.
	beforeSecondFile := compiles()
	check2 := NewPublicationCheck(ctx, nil)
	if check2 == nil {
		t.Fatal("expected second NewPublicationCheck to succeed")
	}
	if delta := compiles() - beforeSecondFile; delta != 1 {
		t.Fatalf("second file PublicationCheck compiled %d times, want 1", delta)
	}
}

type countingPublicationFS struct {
	vfs.FS
	files map[string]string
	mu    sync.Mutex
	reads map[string]int
}

func (f *countingPublicationFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseSensitive
}

func (f *countingPublicationFS) ReadFile(name tspath.RootedFilePath) (string, bool) {
	p := name.AsString()
	f.mu.Lock()
	if f.reads == nil {
		f.reads = make(map[string]int)
	}
	f.reads[p]++
	f.mu.Unlock()
	text, ok := f.files[p]
	return text, ok
}

func (f *countingPublicationFS) readCount(p string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[p]
}

func TestPublicationIgnoredRecursiveParentMemoization(t *testing.T) {
	t.Parallel()

	const pkgDir = "/rec-ignore/pkg"
	fs := &countingPublicationFS{
		files: map[string]string{
			pkgDir + "/package.json":                    `{"name":"pkg"}`,
			pkgDir + "/.npmignore":                      "*.secret.js\nsrc/a/blocked/\n",
			pkgDir + "/src/a/.npmignore":                "local-ignored.js\n",
			pkgDir + "/src/a/empty-override/.npmignore": "",
			pkgDir + "/src/a/empty-override/.gitignore": "would-ignore.js\n",
			pkgDir + "/src/a/git-only/.gitignore":       "git-ignored.js\n",
		},
	}
	p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host: hostfs.CreateCompilerHost(pkgDir, fs), CompilerOptions: &core.CompilerOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedFS := lintprogram.NewSharedFSCache()
	p = p.WithSharedFSCache(sharedFS)
	pkg := packagejson.Read(p, pkgDir)
	if pkg == nil {
		t.Fatal("missing package.json")
	}

	// Probe 16 sibling leaf directories under src/a/b/leaf0..leaf15.
	for i := range 16 {
		dir := fmt.Sprintf("src/a/b/leaf%d", i)
		if IsUnpublished(p, pkg, tspath.ResolvePath(pkgDir, dir+"/ok.js")) {
			t.Fatalf("%s/ok.js reported unpublished, want published", dir)
		}
		if !IsUnpublished(p, pkg, tspath.ResolvePath(pkgDir, dir+"/foo.secret.js")) {
			t.Fatalf("%s/foo.secret.js reported published, want unpublished", dir)
		}
		if !IsUnpublished(p, pkg, tspath.ResolvePath(pkgDir, dir+"/local-ignored.js")) {
			t.Fatalf("%s/local-ignored.js reported published, want unpublished", dir)
		}
	}

	// Ancestor ignore files must be probed AT MOST ONCE across all 16 sibling leaf directories.
	for _, ancestor := range []string{
		pkgDir + "/src/.npmignore",
		pkgDir + "/src/.gitignore",
		pkgDir + "/src/a/.npmignore",
		pkgDir + "/src/a/b/.npmignore",
		pkgDir + "/src/a/b/.gitignore",
	} {
		if got := fs.readCount(ancestor); got != 1 {
			t.Fatalf("ReadFile(%q) = %d, want 1", ancestor, got)
		}
	}
	// src/a/.npmignore existed so src/a/.gitignore must never be read.
	if got := fs.readCount(pkgDir + "/src/a/.gitignore"); got != 0 {
		t.Fatalf("ReadFile(src/a/.gitignore) = %d, want 0", got)
	}

	// Verify leaf directories without ignore files (and empty .npmignore shadowing
	// .gitignore) reuse their parent's exact *gitignore.Matcher pointer.
	published := lintprogram.CachedByFS(p, publicationKey(pkg.Directory()), func() *publication {
		return compilePublication(p, pkg)
	})
	parentNode := publicationIgnoreNodeFor(p, pkgDir, "src/a", published)
	leafNode := publicationIgnoreNodeFor(p, pkgDir, "src/a/b/leaf0", published)
	emptyOverrideNode := publicationIgnoreNodeFor(p, pkgDir, "src/a/empty-override", published)
	gitOnlyNode := publicationIgnoreNodeFor(p, pkgDir, "src/a/git-only", published)
	if leafNode.matcher != parentNode.matcher {
		t.Fatal("leaf directory without ignore file did not reuse parent Matcher pointer")
	}
	if emptyOverrideNode.matcher != parentNode.matcher {
		t.Fatal("empty .npmignore directory did not reuse parent Matcher pointer")
	}
	if gitOnlyNode.matcher == parentNode.matcher {
		t.Fatal("directory with non-empty .gitignore must create a distinct Matcher")
	}
	if IsUnpublished(p, pkg, tspath.ResolvePath(pkgDir, "src/a/empty-override/would-ignore.js")) {
		t.Fatal("empty .npmignore failed to shadow .gitignore")
	}
	if !IsUnpublished(p, pkg, tspath.ResolvePath(pkgDir, "src/a/git-only/git-ignored.js")) {
		t.Fatal("directory .gitignore failed to ignore git-ignored.js")
	}

	// Verify ExternalReadTracker observes external FS reads on warm cache hits too,
	// including across a sibling Program sharing the same SharedFSCache with a
	// different CurrentDirectory.
	siblingProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host: hostfs.CreateCompilerHost("/other-cwd", fs), CompilerOptions: &core.CompilerOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var hitTracker lintprogram.ExternalReadTracker
	tracked := siblingProg.WithSharedFSCache(sharedFS).WithExternalReadTracker(&hitTracker)
	siblingPkg := packagejson.Read(tracked, pkgDir)
	if siblingPkg == nil {
		t.Fatal("missing package.json on sibling Program")
	}
	if !IsUnpublished(tracked, siblingPkg, tspath.ResolvePath(pkgDir, "src/a/b/leaf0/local-ignored.js")) {
		t.Fatal("cached lookup returned wrong result on sibling Program")
	}
	if !hitTracker.ObservedExternalFS() {
		t.Fatal("warm recursive publicationIgnored cache hit did not propagate ObservedExternalFS")
	}
	if got := fs.readCount(pkgDir + "/src/a/.npmignore"); got != 1 {
		t.Fatalf("sibling Program re-read ancestor .npmignore: got %d, want 1", got)
	}
}

func TestPublicationIgnoredSharesSingleDetachedDirectoryBuffer(t *testing.T) {
	t.Parallel()

	const pkgDir = "/deep-ignore/pkg"
	const depth = 2048
	deepDir := strings.TrimSuffix(strings.Repeat("a/", depth), "/")
	depthDir := func(level int) string {
		return strings.TrimSuffix(strings.Repeat("a/", level), "/")
	}

	// 1. Empty package.json with no ignore files and a 2048-deep missing path.
	emptyFS := &countingPublicationFS{
		files: map[string]string{
			pkgDir + "/package.json": `{}`,
		},
	}
	emptyProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host: hostfs.CreateCompilerHost(pkgDir, emptyFS), CompilerOptions: &core.CompilerOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyPkg := packagejson.Read(emptyProg, pkgDir)
	if emptyPkg == nil {
		t.Fatal("missing package.json")
	}
	if IsUnpublished(emptyProg, emptyPkg, pkgDir+"/"+deepDir+"/missing.js") {
		t.Fatal("2048-deep path with empty package.json unexpectedly reported unpublished")
	}

	// 2. Ignore files at multiple depths in a 2048-deep path must slice one
	// single detached directory buffer instead of allocating O(depth^2) copies.
	nestedFS := &countingPublicationFS{
		files: map[string]string{
			pkgDir + "/package.json":                       `{}`,
			pkgDir + "/" + depthDir(1) + "/.npmignore":     "ignored-1.js\n",
			pkgDir + "/" + depthDir(512) + "/.npmignore":   "ignored-512.js\n",
			pkgDir + "/" + depthDir(1024) + "/.npmignore":  "ignored-1024.js\n",
			pkgDir + "/" + depthDir(depth) + "/.npmignore": "ignored-leaf.js\n",
		},
	}
	nestedProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host: hostfs.CreateCompilerHost(pkgDir, nestedFS), CompilerOptions: &core.CompilerOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	nestedPkg := packagejson.Read(nestedProg, pkgDir)
	if nestedPkg == nil {
		t.Fatal("missing nested package.json")
	}

	callerRelative := deepDir + "/missing.js"
	callerBase := uintptr(unsafe.Pointer(unsafe.StringData(callerRelative)))
	callerEnd := callerBase + uintptr(len(callerRelative))

	if IsUnpublished(nestedProg, nestedPkg, pkgDir+"/"+callerRelative) {
		t.Fatal("unmatched deep file unexpectedly reported unpublished")
	}
	if !IsUnpublished(nestedProg, nestedPkg, pkgDir+"/"+deepDir+"/ignored-1.js") ||
		!IsUnpublished(nestedProg, nestedPkg, pkgDir+"/"+deepDir+"/ignored-leaf.js") {
		t.Fatal("deep nested .npmignore rule did not match")
	}

	published := lintprogram.CachedByFS(nestedProg, publicationKey(nestedPkg.Directory()), func() *publication {
		return compilePublication(nestedProg, nestedPkg)
	})
	leafNode := publicationIgnoreNodeFor(nestedProg, published.packageDir, deepDir, published)
	if len(leafNode.sources) != 4 {
		t.Fatalf("expected 4 ancestor ignore sources, got %d", len(leafNode.sources))
	}
	sharedPtr := unsafe.StringData(leafNode.sources[0].BaseDir)
	sharedAddr := uintptr(unsafe.Pointer(sharedPtr))
	if sharedAddr >= callerBase && sharedAddr < callerEnd {
		t.Fatal("cached BaseDir aliases caller input string buffer")
	}
	for i, src := range leafNode.sources {
		if unsafe.StringData(src.BaseDir) != sharedPtr {
			t.Fatalf("source[%d] (len=%d) did not share the single detached directory buffer (%p != %p)",
				i, len(src.BaseDir), unsafe.StringData(src.BaseDir), sharedPtr)
		}
	}
}
