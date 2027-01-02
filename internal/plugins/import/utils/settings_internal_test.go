package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

type resolverSettingMarshaler struct{ calls *atomic.Int32 }

func (value resolverSettingMarshaler) MarshalJSON() ([]byte, error) {
	value.calls.Add(1)
	return []byte("null"), nil
}

type countingFS struct {
	vfs.FS
	fileChecks    atomic.Int64
	dirChecks     atomic.Int64
	readCount     atomic.Int64
	realpathCalls atomic.Int64
	depPkgChecks  atomic.Int64
	srcTSChecks   atomic.Int64
}

func (f *countingFS) Realpath(p tspath.RootedPath) tspath.RootedPath {
	f.realpathCalls.Add(1)
	return f.FS.Realpath(p)
}

func (f *countingFS) FileExists(p tspath.RootedFilePath) bool {
	f.fileChecks.Add(1)
	raw := p.AsString()
	if strings.Contains(raw, "/node_modules/") && tspath.GetBaseFileName(raw) == "package.json" {
		f.depPkgChecks.Add(1)
	}
	if tspath.FileExtensionIs(raw, tspath.ExtensionTs) && !tspath.FileExtensionIs(raw, tspath.ExtensionDts) {
		f.srcTSChecks.Add(1)
	}
	return f.FS.FileExists(p)
}

func (f *countingFS) DirectoryExists(p tspath.RootedDirectoryPath) bool {
	f.dirChecks.Add(1)
	return f.FS.DirectoryExists(p)
}

func (f *countingFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	f.readCount.Add(1)
	return f.FS.ReadFile(p)
}

// TestModuleSettingsKeySeparatesListElements locks in that the cache key keeps
// list boundaries: two ignore lists whose elements merely concatenate alike
// must not share one compiled-settings cache entry.
func TestModuleSettingsKeySeparatesListElements(t *testing.T) {
	t.Parallel()

	joined := moduleSettingsKey(map[string]interface{}{"import/ignore": []interface{}{"foo bar"}})
	split := moduleSettingsKey(map[string]interface{}{"import/ignore": []interface{}{"foo", "bar"}})
	if joined == split {
		t.Fatalf("moduleSettingsKey collided on %q", joined)
	}

	typed := moduleSettingsKey(map[string]interface{}{"import/ignore": []string{"foo", "bar"}})
	if typed != split {
		t.Fatalf("moduleSettingsKey separated equal settings: %q vs %q", typed, split)
	}
}

func TestCompiledModuleSettingsCacheKeyIncludesInternalRegex(t *testing.T) {
	t.Parallel()

	left := map[string]interface{}{"import/internal-regex": "^@left/"}
	right := map[string]interface{}{"import/internal-regex": "^@right/"}
	if moduleSettingsKey(left) != moduleSettingsKey(right) {
		t.Fatal("module-index key should ignore classification-only settings")
	}
	if compiledModuleSettingsCacheKey(left) == compiledModuleSettingsCacheKey(right) {
		t.Fatal("compiled settings cache reused a different internal regexp")
	}
}

func TestCompiledModuleSettingsCacheKeyIncludesCoreModules(t *testing.T) {
	t.Parallel()

	left := map[string]interface{}{"import/core-modules": []interface{}{"left"}}
	right := map[string]interface{}{"import/core-modules": []interface{}{"right"}}
	if moduleSettingsKey(left) != moduleSettingsKey(right) {
		t.Fatal("module-index key should ignore classification-only settings")
	}
	if compiledModuleSettingsCacheKey(left) == compiledModuleSettingsCacheKey(right) {
		t.Fatal("compiled settings cache reused different core modules")
	}
}

func TestModuleSettingsKeySeparatesDefaultAndExplicitEmptyFolders(t *testing.T) {
	t.Parallel()

	defaultKey := moduleSettingsKey(nil)
	emptyStringsKey := moduleSettingsKey(map[string]interface{}{
		"import/external-module-folders": []string{},
	})
	emptyInterfacesKey := moduleSettingsKey(map[string]interface{}{
		"import/external-module-folders": []interface{}{},
	})
	if defaultKey == emptyStringsKey {
		t.Fatal("module settings cache merged the default folders with an explicit empty list")
	}
	if emptyStringsKey != emptyInterfacesKey {
		t.Fatal("equivalent typed empty folder lists produced different cache keys")
	}
}

func TestFileExtensions(t *testing.T) {
	for _, tc := range []struct {
		settings map[string]any
		want     []string
	}{
		{nil, []string{".js", ".mjs", ".cjs"}},
		{map[string]any{"import/extensions": []any{}}, nil},
		{map[string]any{"import/extensions": []any{".js", ".ts", ".js"}}, []string{".js", ".ts"}},
		{map[string]any{"import/extensions": []any{".tsx"}, "import/parsers": map[string]any{"typescript": []any{".ts", ".tsx"}}}, []string{".tsx", ".ts"}},
	} {
		if got := FileExtensions(tc.settings); !slices.Equal(got, tc.want) {
			t.Fatalf("FileExtensions(%v) = %v, want %v", tc.settings, got, tc.want)
		}
	}
	extensions := make([]string, 1, 2)
	extensions[0] = ".js"
	settings := map[string]any{"import/extensions": extensions, "import/parsers": map[string]any{"typescript": []string{".ts"}}}
	FileExtensions(settings)
	if extensions[:2][1] != "" {
		t.Fatal("extension settings were mutated")
	}
}

func TestImportResolverPreparedConfiguration(t *testing.T) {
	fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
		"/import-prepare/input.ts": "export {};", "/import-prepare/other/input.ts": "export {};",
		"/import-prepare/target.js": "export {};", "/import-prepare/target.custom": "export {};",
		"/import-prepare/only-typed.ts":   "export {};",
		"/import-prepare/other/target.js": "export {};",
		"/import-prepare/a/pkg/index.js":  "export {};", "/import-prepare/b/pkg/index.js": "export {};",
	})
	p, err := program.NewFromRoots(program.RootOptions{
		Host: hostfs.CreateCompilerHost("/import-prepare", fs), CompilerOptions: &core.CompilerOptions{},
		RootFileNames: []string{"/import-prepare/input.ts", "/import-prepare/other/input.ts"}, SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile("/import-prepare/input.ts")}, p)
	other := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile("/import-prepare/other/input.ts")}, p)
	source := modules.SourceFromSpecifier(nil)
	check := func(t *testing.T, r *ImportResolver, name, want string, found bool, wantError string) {
		t.Helper()
		path, ok, err := r.ResolveName(name, source)
		if path != want || ok != found || err != wantError {
			t.Fatalf("ResolveName(%q) = (%q, %v, %q), want (%q, %v, %q)", name, path, ok, err, want, found, wantError)
		}
	}
	t.Run("share configuration with file-specific requests", func(t *testing.T) {
		first, second := NewImportResolver(ctx), NewImportResolver(other)
		if first.importResolverConfig != second.importResolverConfig {
			t.Fatal("equal default settings rebuilt configuration")
		}
		check(t, first, "./target", "/import-prepare/target.js", true, "")
		check(t, second, "./target", "/import-prepare/other/target.js", true, "")
	})
	t.Run("unused resolver options do not enter cache identity", func(t *testing.T) {
		for _, name := range []string{"typescript", "node", "eslint-import-resolver-node", "unavailable"} {
			configured := ctx
			configured.Settings = map[string]any{"import/resolver": map[string]any{name: map[string]any{"project": "tsconfig.json"}}}
			first := NewImportResolver(configured)
			// An ignored value must not be marshaled or recursively traversed.
			configured.Settings = map[string]any{"import/resolver": map[string]any{name: map[string]any{"project": make(chan int)}}}
			second := NewImportResolver(configured)
			if first.importResolverConfig != second.importResolverConfig {
				t.Fatalf("%s cached an unused project setting", name)
			}
		}
	})
	t.Run("immutable environment reuses preparation across file passes", func(t *testing.T) {
		environment := &rule.RuleEnvironment{Settings: map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{"paths": []any{"."}}},
		}}
		firstContext, secondContext := ctx, other
		firstContext.Settings, secondContext.Settings = environment.Settings, environment.Settings
		first := NewImportResolver(firstContext.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare/a", environment)))
		second := NewImportResolver(secondContext.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare/a", environment)))
		if first.importResolverConfig != second.importResolverConfig {
			t.Fatal("new file pass rebuilt an immutable configuration")
		}
		check(t, first, "pkg", "/import-prepare/a/pkg/index.js", true, "")
		check(t, second, "./target", "/import-prepare/other/target.js", true, "")
		changedCwd := NewImportResolver(secondContext.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare/b", environment)))
		check(t, changedCwd, "pkg", "/import-prepare/b/pkg/index.js", true, "")
		changed := &rule.RuleEnvironment{Settings: map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{"extensions": []any{}}},
		}}
		secondContext.Settings = changed.Settings
		check(t, NewImportResolver(secondContext.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare/a", changed))), "./target", "", false, "")
	})
	t.Run("warm environment does not encode settings again", func(t *testing.T) {
		var calls atomic.Int32
		environment := &rule.RuleEnvironment{Settings: map[string]any{
			"import/core-modules": resolverSettingMarshaler{&calls},
		}}
		firstContext, secondContext := ctx, other
		firstContext.Settings, secondContext.Settings = environment.Settings, environment.Settings
		first := NewImportResolver(firstContext.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare", environment)))
		second := NewImportResolver(secondContext.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare", environment)))
		if calls.Load() != 1 || first.importResolverConfig != second.importResolverConfig {
			t.Fatalf("warm configuration was prepared again: encodings=%d", calls.Load())
		}
		check(t, second, "./target", "/import-prepare/other/target.js", true, "")
	})
	t.Run("immutable environment shares config across distinct Programs without observing Program", func(t *testing.T) {
		otherProgram, err := program.NewFromRoots(program.RootOptions{
			Host: hostfs.CreateCompilerHost("/import-prepare", fs), CompilerOptions: &core.CompilerOptions{},
			RootFileNames: []string{"/import-prepare/other/input.ts"}, SingleThreaded: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		environment := &rule.RuleEnvironment{Settings: map[string]any{
			"import/resolver": map[string]any{"node": map[string]any{"paths": []any{"."}}},
		}}
		var tracker1, tracker2 program.ExternalReadTracker
		ctx1 := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile("/import-prepare/input.ts"), Settings: environment.Settings}, p.WithExternalReadTracker(&tracker1)).
			WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare/a", environment))
		ctx2 := program.BindContext(rule.RuleContext{SourceFile: otherProgram.GetSourceFile("/import-prepare/other/input.ts"), Settings: environment.Settings}, otherProgram.WithExternalReadTracker(&tracker2)).
			WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare/a", environment))

		first := NewImportResolver(ctx1)
		second := NewImportResolver(ctx2)
		if first.importResolverConfig != second.importResolverConfig {
			t.Fatal("distinct Programs sharing RuleEnvironment rebuilt importResolverConfig")
		}
		if tracker1.ObservedProgram() || tracker2.ObservedProgram() {
			t.Fatalf("NewImportResolver with bound RuleEnvironment observed Program: p1=%v p2=%v", tracker1.ObservedProgram(), tracker2.ObservedProgram())
		}
		if first.CacheKey() == "" || first.CacheKey() != second.CacheKey() {
			t.Fatalf("unexpected CacheKey across Programs: %q vs %q", first.CacheKey(), second.CacheKey())
		}
		check(t, first, "pkg", "/import-prepare/a/pkg/index.js", true, "")
		check(t, second, "./target", "/import-prepare/other/target.js", true, "")
	})
	t.Run("option presence belongs to configuration identity", func(t *testing.T) {
		// defaultConfig decides suggestion eligibility in import/no-relative-packages,
		// so options that do not affect lookup must still separate configurations.
		for _, tc := range []struct {
			name              string
			empty, configured map[string]any
		}{
			{"node", map[string]any{"import/resolver": map[string]any{"node": map[string]any{}}}, map[string]any{"import/resolver": map[string]any{"node": map[string]any{"basedir": "/repo"}}}},
			{"node alias", map[string]any{"import/resolver": map[string]any{"eslint-import-resolver-node": nil}}, map[string]any{"import/resolver": map[string]any{"eslint-import-resolver-node": map[string]any{"basedir": "/repo"}}}},
			{"node in list", map[string]any{"import/resolver": []any{map[string]any{"node": map[string]any{}}}}, map[string]any{"import/resolver": []any{map[string]any{"node": map[string]any{"basedir": "/repo"}}}}},
			{"legacy", map[string]any{"import/resolve": map[string]any{}}, map[string]any{"import/resolve": map[string]any{"basedir": "/repo"}}},
			{"typescript", map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{}}}, map[string]any{"import/resolver": map[string]any{"typescript": map[string]any{"project": "tsconfig.json"}}}},
			{"unavailable", map[string]any{"import/resolver": map[string]any{"unavailable": map[string]any{}}}, map[string]any{"import/resolver": map[string]any{"unavailable": map[string]any{"project": "tsconfig.json"}}}},
		} {
			for _, emptyFirst := range []bool{true, false} {
				order := "configured first"
				if emptyFirst {
					order = "empty first"
				}
				t.Run(tc.name+"/"+order, func(t *testing.T) {
					p, err := program.NewFromRoots(program.RootOptions{
						Host: hostfs.CreateCompilerHost("/import-prepare", fs), CompilerOptions: &core.CompilerOptions{},
						RootFileNames: []string{"/import-prepare/input.ts", "/import-prepare/other/input.ts"}, SingleThreaded: true,
					})
					if err != nil {
						t.Fatal(err)
					}
					resolve := func(file string, settings map[string]any) *ImportResolver {
						environment := &rule.RuleEnvironment{Settings: settings}
						configured := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(file), Settings: settings}, p)
						return NewImportResolver(configured.WithFileCache(rule.NewFileCacheWithEnvironment("/import-prepare", environment)))
					}
					var empty, configured *ImportResolver
					if emptyFirst {
						empty = resolve("/import-prepare/input.ts", tc.empty)
						configured = resolve("/import-prepare/other/input.ts", tc.configured)
					} else {
						configured = resolve("/import-prepare/other/input.ts", tc.configured)
						empty = resolve("/import-prepare/input.ts", tc.empty)
					}
					if len(empty.resolvers) != 1 || !empty.resolvers[0].defaultConfig {
						t.Fatalf("empty options lost defaultConfig: %+v", empty.resolvers)
					}
					if len(configured.resolvers) != 1 || configured.resolvers[0].defaultConfig {
						t.Fatalf("configured options reported defaultConfig: %+v", configured.resolvers)
					}
				})
			}
		}
	})
	t.Run("snapshot settings and separate changed configuration", func(t *testing.T) {
		extensions, core := []string{".custom"}, []string{"virtual"}
		configured := ctx
		configured.Settings = map[string]any{"import/resolver": map[string]any{"node": map[string]any{"extensions": extensions}}, "import/core-modules": core}
		first := NewImportResolver(configured)
		extensions[0], core[0] = ".js", "other"
		second := NewImportResolver(configured)
		if first.importResolverConfig == second.importResolverConfig {
			t.Fatal("mutated settings reused old configuration")
		}
		check(t, first, "./target", "/import-prepare/target.custom", true, "")
		check(t, second, "./target", "/import-prepare/target.js", true, "")
		check(t, first, "virtual", "", true, "")
		check(t, second, "virtual", "", false, "")
	})
	t.Run("working directory belongs to configuration identity", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/resolver": map[string]any{"node": map[string]any{"paths": []any{"."}}}}
		first := NewImportResolver(configured.WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory("/import-prepare/a")))
		second := NewImportResolver(configured.WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory("/import-prepare/b")))
		check(t, first, "pkg", "/import-prepare/a/pkg/index.js", true, "")
		check(t, second, "pkg", "/import-prepare/b/pkg/index.js", true, "")
	})
	t.Run("retain typed settings interpretation", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/resolver": []any{"node"}}
		check(t, NewImportResolver(configured), "./target", "/import-prepare/target.js", true, "")
		configured.Settings["import/resolver"] = []string{"node"}
		check(t, NewImportResolver(configured), "./target", "", false, "invalid resolver config")
		configured.Settings["import/resolver"] = map[string]any{"node": map[string]any{"extensions": []string{}}}
		check(t, NewImportResolver(configured), "./target", "", false, "")
		configured.Settings["import/resolver"] = map[string]any{"node": map[string][]string{"extensions": {}}}
		check(t, NewImportResolver(configured), "./target", "/import-prepare/target.js", true, "")
	})
	t.Run("nil and empty extensions stay distinct", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/resolver": map[string]any{"node": map[string]any{"extensions": nil}}}
		check(t, NewImportResolver(configured), "./target", "/import-prepare/target.js", true, "")
		configured.Settings["import/resolver"] = map[string]any{"node": map[string]any{"extensions": []any{}}}
		check(t, NewImportResolver(configured), "./target", "", false, "")
	})
	t.Run("typed nil resolver differs from default", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/resolver": []any(nil)}
		check(t, NewImportResolver(configured), "./target", "", false, "")
		configured.Settings["import/resolver"] = map[string]any(nil)
		check(t, NewImportResolver(configured), "./target", "", false, "")
		configured.Settings["import/resolver"] = nil
		check(t, NewImportResolver(configured), "./target", "/import-prepare/target.js", true, "")
	})
	t.Run("typed nil legacy config retains node-only resolution", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/resolve": map[string]any(nil)}
		check(t, NewImportResolver(configured), "./only-typed", "", false, "")
		configured.Settings["import/resolve"] = nil
		check(t, NewImportResolver(configured), "./only-typed", "/import-prepare/only-typed.ts", true, "")
	})
	t.Run("JSON replacement characters do not merge core settings", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/core-modules": []string{"\xff"}}
		check(t, NewImportResolver(configured), "\xff", "", true, "")
		configured.Settings["import/core-modules"] = []string{"\xfe"}
		check(t, NewImportResolver(configured), "\xff", "", false, "")
	})
	t.Run("boolean resolver settings preserve eslint-plugin-import semantics and order", func(t *testing.T) {
		configured := ctx
		configured.Settings = map[string]any{"import/resolve": false}
		check(t, NewImportResolver(configured), "./only-typed", "", false, "")
		check(t, NewImportResolver(configured), "./target", "/import-prepare/target.js", true, "")
		configured.Settings = map[string]any{"import/resolver": map[string]any{"node": false}}
		check(t, NewImportResolver(configured), "./target", "/import-prepare/target.js", true, "")
		check(t, NewImportResolver(configured), "node:fs", "", true, "")
		// Re-enabling a resolver in an array retains its original slot.
		configured.Settings = map[string]any{"import/resolver": []any{"node", "typescript", map[string]any{"node": false}, "node"}}
		resolver := NewImportResolver(configured)
		if len(resolver.resolvers) != 2 || resolver.resolvers[0].name != "node" || resolver.resolvers[1].name != "typescript" {
			t.Fatalf("unexpected resolver order: %+v", resolver.resolvers)
		}
	})
}

func loadTSProgram(t *testing.T, dir, configName string) *program.Program {
	t.Helper()
	normDir := tspath.NormalizePath(dir)
	host := hostfs.CreateCompilerHost(normDir, osvfs.FS())
	cp, err := hostfs.CreateProgram(true, osvfs.FS(), normDir, configName, host)
	if err != nil {
		t.Fatal(err)
	}
	return program.NewFromCompiler(cp)
}

func loadFileSources(t *testing.T, p *program.Program, filePath string) (rule.RuleContext, map[string]modules.Source) {
	t.Helper()
	sf := p.GetSourceFile(filePath)
	if sf == nil {
		t.Fatalf("missing source file %q", filePath)
	}
	sources := map[string]modules.Source{}
	for _, ref := range modules.Collect(sf, modules.ESModuleReferences) {
		sources[ref.Specifier().Text()] = ref
	}
	return program.BindContext(rule.RuleContext{SourceFile: sf}, p), sources
}

func assertTSResolved(t *testing.T, ctx rule.RuleContext, sources map[string]modules.Source, wantByReq map[string]string) {
	t.Helper()
	for req, want := range wantByReq {
		ref, ok := sources[req]
		if !ok || ref.Specifier() == nil {
			t.Fatalf("missing collected source for %q", req)
		}
		got, ok := ResolveTypeScript(ctx, req, ref)
		if !ok || got != want {
			t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (%q, true)", req, got, ok, want)
		}
	}
}

func assertTSUnresolved(t *testing.T, ctx rule.RuleContext, sources map[string]modules.Source, reqs []string) {
	t.Helper()
	for _, req := range reqs {
		ref, ok := sources[req]
		if !ok || ref.Specifier() == nil {
			t.Fatalf("missing collected source for %q", req)
		}
		if got, ok := ResolveTypeScript(ctx, req, ref); ok || got != "" {
			t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (\"\", false)", req, got, ok)
		}
	}
}

func TestResolveTypeScript(t *testing.T) {
	t.Run("guards invalid contexts and leading query suffixes", func(t *testing.T) {
		emptySource := modules.SourceFromSpecifier(nil)
		if got, ok := ResolveTypeScript(rule.RuleContext{}, "./only-typed", emptySource); ok || got != "" {
			t.Fatalf("ResolveTypeScript on empty context = (%q, %v), want (\"\", false)", got, ok)
		}
		wildFS := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			"/wild/tsconfig.json": `{"compilerOptions":{"module":"ESNext","moduleResolution":"Bundler","paths":{"*":["./src/*"]}},"include":["src"]}`,
			"/wild/src/index.ts":  "export const index = 1;",
			"/wild/src/main.ts":   "import 'index'; import ''; import '?raw'; import '#frag';",
		})
		wildHost := hostfs.CreateCompilerHost("/wild", wildFS)
		wildCompilerProgram, err := hostfs.CreateProgram(true, wildFS, "/wild", "tsconfig.json", wildHost)
		if err != nil {
			t.Fatal(err)
		}
		wildProgram := program.NewFromCompiler(wildCompilerProgram)
		wildCtx, wildSources := loadFileSources(t, wildProgram, "/wild/src/main.ts")
		if got, ok := ResolveTypeScript(rule.RuleContext{SourceFile: wildCtx.SourceFile}, "index", emptySource); ok || got != "" {
			t.Fatalf("ResolveTypeScript without program = (%q, %v), want (\"\", false)", got, ok)
		}
		assertTSResolved(t, wildCtx, wildSources, map[string]string{"index": "/wild/src/index.ts"})
		assertTSUnresolved(t, wildCtx, wildSources, []string{"", "?raw", "#frag"})
	})

	t.Run("resolveBaseURL normalizes programmatic options safely", func(t *testing.T) {
		//nolint:staticcheck // verify programmatic deprecated baseUrl normalization.
		if got := resolveBaseURL(&program.Program{}, &core.CompilerOptions{BaseUrl: "./src"}); got != "" {
			t.Fatalf("unrooted resolveBaseURL = %q, want empty", got)
		}
		//nolint:staticcheck // verify programmatic deprecated baseUrl normalization.
		if got := resolveBaseURL(&program.Program{}, &core.CompilerOptions{BaseUrl: "./src", ConfigFilePath: "app/tsconfig.json"}); got != "" {
			t.Fatalf("unrooted ConfigFilePath resolveBaseURL = %q, want empty", got)
		}
		//nolint:staticcheck // verify programmatic deprecated baseUrl normalization.
		if got := resolveBaseURL(&program.Program{}, &core.CompilerOptions{BaseUrl: "./src", ConfigFilePath: "/repo/app/tsconfig.json", PathsBasePath: "/other"}); got != "/repo/app/src" {
			t.Fatalf("resolveBaseURL with ConfigFilePath = %q, want /repo/app/src", got)
		}
	})

	t.Run("baseUrl preserves TS targets, extensions, rootDirs, and require mode", func(t *testing.T) {
		tmpDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
			tmpDir = resolved
		}
		write := func(rel, content string) string {
			t.Helper()
			full := filepath.Join(tmpDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return tspath.NormalizePath(full)
		}
		write("package.json", `{
			"name": "app",
			"imports": {
				"#local": {
					"workspace-source": "./src/local.ts",
					"default": "./dist/local.js"
				},
				"#util": "@util/helper"
			}
		}`)
		write("tsconfig.json", `{
			"compilerOptions": {
				"module": "ESNext",
				"moduleResolution": "Bundler",
				"customConditions": ["workspace-source"],
				"rootDirs": ["src", "generated"],
				"baseUrl": "./src",
				"paths": {
					"~assets/*": ["assets/*"],
					"~icons/*": ["icons/*", "../node_modules/default-icons/*"],
					"~lib/*": ["assets/*.js"],
					"@util/*": ["util/*"],
					"foo-dts": ["foo.d.ts"],
					"foo-js": ["foo.js"],
					"missing-dts": ["only-impl.d.ts", "fallback.d.ts"],
					"missing-ts": ["only-json.ts", "fallback.ts"],
					"@gen/*": ["./*"],
					"*?raw": ["types/raw.d.ts"],
					"*": ["./src/*", "types/*"]
				}
			},
			"include": ["src"]
		}`)
		wantWidgets := write("src/widgets.ts", "export const w = 1;")
		wantWidgetSVG := write("src/widgets.svg", "<svg/>")
		wantLocal := write("src/local.ts", "export const local = 1;")
		write("dist/local.js", "export const local = 1;")
		wantFooTS := write("src/foo.ts", "export const ts = 1;")
		wantFooDTS := write("src/foo.d.ts", "export declare const dts: number;")
		write("src/foo.js", "export const js = 1;")
		write("src/only-impl.ts", "export const impl = 1;")
		wantFallbackDTS := write("src/fallback.d.ts", "export declare const fb: number;")
		write("src/only-json.json", `{"ok":true}`)
		wantFallbackTS := write("src/fallback.ts", "export const fb = 1;")
		write("util/helper.ts", "export const wrongBase = 1;")
		wantLibValueTS := write("src/assets/value.ts", "export const value = 1;")
		write("src/assets/value.js", "export const value = 1;")
		wantLocalIconSVG := write("src/icons/logo.svg", "<svg/>")
		write("node_modules/default-icons/logo.svg", "<svg/>")
		write("node_modules/default-icons/logo.d.svg.ts", "declare const svg: string; export default svg;")
		write("src/types/raw.d.ts", "declare const raw: string; export default raw;")
		write("generated/only-gen.ts", "export const gen = 1;")
		write("assets/util.ts", "export const rootUtil = 1;")
		write("assets/icon.svg", "<svg/>")
		write("node_modules/widget/sub.js", "module.exports = 1;")
		wantWidgetTypes := write("node_modules/@types/widget/sub.d.ts", "export declare const sub: number;")
		write("node_modules/cond-pkg/package.json", `{
			"name": "cond-pkg",
			"exports": {
				".": {
					"workspace-source": "./src/index.ts",
					"default": "./dist/index.js"
				}
			}
		}`)
		wantCondPkg := write("node_modules/cond-pkg/src/index.ts", "export const cond = 1;")
		write("node_modules/cond-pkg/dist/index.js", "export const cond = 1;")
		entryPath := write("src/entry.ts", `
			import 'widgets';
			import 'widgets.svg';
			import 'widget/sub';
			import 'cond-pkg';
			import '#local';
			import 'foo-dts';
			import 'foo-js';
			import 'missing-dts';
			import 'missing-ts';
			import '~lib/value';
			import '~icons/logo.svg';
			import '~assets/util';
			import '~assets/icon.svg';
			import '@gen/only-gen';
			import 'only-gen';
			import 'icons/missing.svg?raw';
			import 'foo.d.ts/';
			import '#util';
		`)
		baseCtx, sources := loadFileSources(t, loadTSProgram(t, tmpDir, "tsconfig.json"), entryPath)
		assertTSResolved(t, baseCtx, sources, map[string]string{
			"widgets":         wantWidgets,
			"widgets.svg":     wantWidgetSVG,
			"widget/sub":      wantWidgetTypes,
			"cond-pkg":        wantCondPkg,
			"#local":          wantLocal,
			"foo-dts":         wantFooDTS,
			"foo-js":          wantFooTS,
			"missing-dts":     wantFallbackDTS,
			"missing-ts":      wantFallbackTS,
			"~lib/value":      wantLibValueTS,
			"~icons/logo.svg": wantLocalIconSVG,
		})
		assertTSUnresolved(t, baseCtx, sources, []string{"~assets/util", "~assets/icon.svg", "@gen/only-gen", "only-gen", "icons/missing.svg?raw", "foo.d.ts/", "#util"})

		// baseUrl without paths also resolves baseUrl modules and ignores rootDirs.
		t.Run("baseUrl without paths", func(t *testing.T) {
			write("tsconfig.no-paths.json", `{
				"compilerOptions": {
					"module": "ESNext",
					"moduleResolution": "Bundler",
					"rootDirs": ["src", "generated"],
					"baseUrl": "./src"
				},
				"include": ["src"]
			}`)
			noPathsCtx, noPathsSources := loadFileSources(t, loadTSProgram(t, tmpDir, "tsconfig.no-paths.json"), entryPath)
			assertTSResolved(t, noPathsCtx, noPathsSources, map[string]string{"widgets": wantWidgets, "widgets.svg": wantWidgetSVG})
			assertTSUnresolved(t, noPathsCtx, noPathsSources, []string{"only-gen"})
		})

		// TS-only paths features (moduleSuffixes, allowArbitraryExtensions, typesVersions)
		// and non-baseUrl query-stripped declaration targets still resolve.
		t.Run("TS-only paths features under baseUrl and query-stripped declarations", func(t *testing.T) {
			tsOnlyDir := filepath.Join(tmpDir, "ts-only")
			writeTS := func(rel, content string) string {
				return write(filepath.ToSlash(filepath.Join("ts-only", rel)), content)
			}
			writeTS("tsconfig.json", `{
				"compilerOptions": {
					"module": "ESNext",
					"moduleResolution": "Bundler",
					"allowArbitraryExtensions": true,
					"moduleSuffixes": [".ios", ""],
					"baseUrl": ".",
					"paths": {
						"@/*": ["src/*"],
						"#components/*": ["src/*"],
						"button": ["src/button"],
						"@repo/ui": ["packages/ui"]
					}
				},
				"include": ["src"]
			}`)
			wantButton := writeTS("src/button.ios.ts", "export const btn = 1;")
			writeTS("node_modules/button/index.js", "module.exports = 1;")
			wantArbitrary := writeTS("src/logo.d.svg.ts", "declare const svg: string; export default svg;")
			writeTS("packages/ui/package.json", `{"name":"@repo/ui","typesVersions":{"*":{"*":["ts4.9/*"]}}}`)
			wantTypesVersions := writeTS("packages/ui/ts4.9/index.d.ts", "export declare const ui: number;")
			writeTS("node_modules/@repo/ui/index.js", "module.exports = 1;")
			tsEntry := writeTS("src/entry.ts", `
				import '@/button';
				import '#components/button';
				import 'button';
				import '@/logo.svg';
				import '@repo/ui';
			`)
			tsCtx, tsSources := loadFileSources(t, loadTSProgram(t, tsOnlyDir, "tsconfig.json"), tsEntry)
			assertTSResolved(t, tsCtx, tsSources, map[string]string{
				"@/button":           wantButton,
				"#components/button": wantButton,
				"button":             wantButton,
				"@/logo.svg":         wantArbitrary,
				"@repo/ui":           wantTypesVersions,
			})

			// Without baseUrl, query-stripped declaration targets still resolve `.d.ts` over `.ts`,
			// and explicit aliases containing backslashes match on POSIX.
			writeTS("tsconfig.no-base.json", `{
				"compilerOptions": {
					"module": "ESNext",
					"moduleResolution": "Bundler",
					"paths": {
						"foo-dts": ["./src/foo.d.ts"],
						"icons\\logo": ["./src/badge.svg"]
					}
				},
				"include": ["src"]
			}`)
			writeTS("src/foo.ts", "export const ts = 1;")
			wantNoBaseDTS := writeTS("src/foo.d.ts", "export declare const dts: number;")
			wantNoBaseBackslashSVG := writeTS("src/badge.svg", "<svg/>")
			noBaseEntry := writeTS("src/no-base.ts", "import 'foo-dts?raw';\nimport './foo.d.ts?raw';\nimport 'icons\\\\logo';\n")
			noBaseCtx, noBaseSources := loadFileSources(t, loadTSProgram(t, tsOnlyDir, "tsconfig.no-base.json"), noBaseEntry)
			assertTSResolved(t, noBaseCtx, noBaseSources, map[string]string{
				"foo-dts?raw":    wantNoBaseDTS,
				"./foo.d.ts?raw": wantNoBaseDTS,
				`icons\logo`:     wantNoBaseBackslashSVG,
			})
		})

		// Parenthesized require calls under NodeNext + type:module keep CommonJS mode.
		t.Run("parenthesized require keeps CommonJS resolution mode", func(t *testing.T) {
			dualDir := filepath.Join(tmpDir, "dual")
			writeDual := func(rel, content string) string {
				return write(filepath.ToSlash(filepath.Join("dual", rel)), content)
			}
			writeDual("package.json", `{
				"name": "dual-app",
				"type": "module",
				"imports": {
					"#dual": {
						"require": "./src/cjs.ts",
						"import": "./src/esm.ts"
					}
				}
			}`)
			writeDual("tsconfig.json", `{
				"compilerOptions": {
					"module": "NodeNext",
					"moduleResolution": "NodeNext",
					"baseUrl": ".",
					"paths": {"@/*": ["src/*"]}
				},
				"include": ["src"]
			}`)
			wantCJS := writeDual("src/cjs.ts", "export const cjs = 1;")
			wantESM := writeDual("src/esm.ts", "export const esm = 1;")
			dualEntry := writeDual("src/main.ts", "import '#dual';\nconst a = (require)(('#dual'));\n")
			dualProgram := loadTSProgram(t, dualDir, "tsconfig.json")
			dualFile := dualProgram.GetSourceFile(dualEntry)
			if dualFile == nil {
				t.Fatalf("missing dual entry file %q", dualEntry)
			}
			dualCtx := program.BindContext(rule.RuleContext{SourceFile: dualFile}, dualProgram)
			refs := modules.Collect(dualFile, modules.ESModuleReferences|modules.CommonJSReferences)
			if len(refs) != 2 {
				t.Fatalf("collected %d refs, want 2", len(refs))
			}
			// Simulate import/order passing SourceFromSpecifier directly on both specifiers.
			if got, ok := ResolveTypeScript(dualCtx, "#dual", modules.SourceFromSpecifier(refs[0].Specifier())); !ok || got != wantESM {
				t.Fatalf("ESM ResolveTypeScript(#dual) = (%q, %v), want (%q, true)", got, ok, wantESM)
			}
			if got, ok := ResolveTypeScript(dualCtx, "#dual", modules.SourceFromSpecifier(refs[1].Specifier())); !ok || got != wantCJS {
				t.Fatalf("parenthesized require ResolveTypeScript(#dual) = (%q, %v), want (%q, true)", got, ok, wantCJS)
			}
		})

		// Symlink realpath resolution for @types, paths targets, and node_modules paths targets.
		t.Run("symlinks", func(t *testing.T) {
			symDir := filepath.Join(tmpDir, "sym")
			writeSym := func(rel, content string) string {
				return write(filepath.ToSlash(filepath.Join("sym", rel)), content)
			}
			writeSym("tsconfig.json", `{
				"compilerOptions": {
					"module": "ESNext",
					"moduleResolution": "Bundler",
					"baseUrl": "./src",
					"paths": {
						"@shared/*": ["linked/*"],
						"@ws/*": ["../node_modules/@ws/*"],
						"*": ["types/*"]
					}
				},
				"include": ["src"]
			}`)
			wantWorkspaceTypes := writeSym("packages/ws-widget/index.d.ts", "export declare const ws: number;")
			wantSharedTS := writeSym("packages/shared/index.ts", "export const shared = 1;")
			wantSharedSVG := writeSym("packages/shared/icon.svg", "<svg/>")
			wantWSFoo := writeSym("packages/ws-foo/index.ts", "export const foo = 1;")
			makeLink := func(targetRel, linkRel string) {
				linkPath := filepath.Join(symDir, filepath.FromSlash(linkRel))
				if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(symDir, filepath.FromSlash(targetRel)), linkPath); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("symlink unavailable on windows: %v", err)
					}
					t.Fatal(err)
				}
			}
			makeLink("packages/ws-widget", "node_modules/@types/ws-widget")
			makeLink("packages/shared", "src/linked")
			makeLink("packages/ws-foo", "node_modules/@ws/foo")
			symEntry := writeSym("src/entry.ts", `
				import 'ws-widget';
				import '@shared/index';
				import '@shared/icon.svg';
				import '@ws/foo';
			`)
			symCtx, symSources := loadFileSources(t, loadTSProgram(t, symDir, "tsconfig.json"), symEntry)
			assertTSResolved(t, symCtx, symSources, map[string]string{
				"ws-widget":        wantWorkspaceTypes,
				"@shared/index":    wantSharedTS,
				"@shared/icon.svg": wantSharedSVG,
				"@ws/foo":          wantWSFoo,
			})
		})

		// Local JS under baseUrl prefers installed @types (via paths/baseUrl before node_modules,
		// without typesVersions), directory aliases apply extension aliases / exact .d.ts to
		// mainFields without nested manifests or pre-joining symlinks, literal `#` filenames win
		// before fragment stripping, dot-prefixed specifiers ignore baseUrl, and POSIX backslashes
		// are never normalized.
		t.Run("atTypes JS fallback, directory mainFields, literal hash, and POSIX backslash", func(t *testing.T) {
			edgeDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(edgeDir); err == nil {
				edgeDir = resolved
			}
			writeEdge := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(edgeDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeEdge("package.json", `{
				"name": "edge-app",
				"type": "module",
				"imports": {
					"#helper": "helper",
					"#components/helper": "helper",
					"#bare-pkg-index": "bare-index-pkg/index",
					"#json-only-index-ts": "json-only-pkg/index.ts",
					"#present-dts": "present-dts-pkg/model.d.ts",
					"#missing-dts": "missing-dts-pkg/model.d.ts",
					"#prefix-ui/": "prefix-ui-pkg/lib/",
					"#prefix*": "prefix-ui-pkg/fallback.js",
					"#local-dts-dir": "./src/local-dts.d.ts",
					"#theme": ["../legacy.css", "theme-fallback-pkg/theme.css"],
					"#theme-cond-shadow": {"import": "theme-fallback-pkg/theme.css", "default": "theme-fallback-pkg/theme.css.js"},
					"#theme-cond-missing": {"import": "missing-pkg/theme.css", "default": "theme-fallback-pkg/theme.css"},
					"#theme-cond-missing-js": {"import": "missing-pkg/theme.css", "default": "theme-fallback-pkg/fallback.js"},
					"#theme-cond-css-over-js": {"import": "theme-fallback-pkg/theme.css", "default": "theme-fallback-pkg/fallback.js"},
					"#theme-cond-missing-local": {"import": "missing-pkg/theme.css", "default": "./src/local-fallback.css"},
					"#theme-cond-missing-pkg": {"import": "missing-pkg/theme.css", "default": "theme-fallback-pkg"},
					"#theme-cond-invalid": {"import": "../legacy.css", "default": "theme-fallback-pkg/theme.css"},
					"#theme-cond-arr": {"import": ["../legacy.css", "theme-fallback-pkg/theme.css"], "default": "theme-fallback-pkg/theme.css.js"},
					"#theme-cond-inactive-arr": {"import": [{"development": "./src/dev.css"}], "default": "theme-fallback-pkg/theme.css"},
					"#theme-cond-null-arr": {"import": [null, "theme-fallback-pkg/theme.css"], "default": "theme-fallback-pkg/fallback.js"},
					"#theme-cond-empty-arr": {"import": [], "default": "theme-fallback-pkg/theme.css"},
					"#theme-cond-inactive": {"unknown": "missing-pkg/theme.css", "default": "theme-fallback-pkg/theme.css"},
					"#theme-cond-nested-inactive": {"import": {"unknown": "missing-pkg/theme.css"}, "default": "theme-fallback-pkg/theme.css"},
					"#theme-cond-nested-missing": {"import": {"node": "missing-pkg/theme.css"}, "default": "theme-fallback-pkg/theme.css"},
					"#theme-nested-missing-local": [{"import": ["../legacy.css", "missing-pkg/theme.css"]}, "./src/local-fallback.css"],
					"#theme-nm": ["./node_modules/bad.css", "theme-fallback-pkg/theme.css"],
					"#theme-star/*": ["../legacy/*", "theme-fallback-pkg/*"],
					"#theme-subpath-star/*": ["./a/*/b.css", "theme-fallback-pkg/*"],
					"#theme-null-blocked": {"import": null, "default": "theme-fallback-pkg/theme.css"}
				}
			}`)
			writeEdge("tsconfig.json", `{
				"compilerOptions": {
					"module": "NodeNext",
					"moduleResolution": "NodeNext",
					"allowArbitraryExtensions": false,
					"moduleSuffixes": [".ios", ""],
					"baseUrl": "./src",
					"paths": {
						"helper": ["utils/helper.ts"],
						"@assets/*": ["assets/*"],
						"#components/*": ["components/*"],
						"ui-js-decl/*": ["ui-js-decl/*.js"],
						"ui-ios/*": ["ui-ios/*.js"],
						"ui-ts/*": ["ui-components/*.ts"],
						"ui-decl/*": ["ui-decl/*.ts"],
						"ui-decl-mts/*": ["ui-decl/*.mts"],
						"ui-decl-cts/*": ["ui-decl/*.cts"],
						"ws-ui/*": ["../node_modules/ws-ui/*"],
						"@dir-js": ["entry.js"],
						"@dir-ts": ["entry.ts"],
						"@d-helper": ["my.d.helper.ts"],
						"@org/widget": ["impl.js"],
						"@types/*": ["types/*"],
						"widget/sub": ["sub.js"],
						"exported-widget/*": ["exported-widget/*"],
						"typed-widget": ["typed-widget.js"],
						"missing-dts-widget": ["missing-dts-widget.js"],
						"missing-ts-main-widget": ["missing-ts-main-widget.js"],
						"module-field-widget": ["module-field-widget.js"],
						"~ui-main/library": ["../packages/ui-main"],
						"~ui-types/library": ["../packages/ui-types"],
						"~ui-rooted/library": ["../packages/ui-rooted"],
						"~ui-nested/library": ["../packages/ui-nested"],
						"~ui-bare-index": ["../packages/ui-bare-index"],
						"~ui-bare-explicit": ["../packages/ui-bare-index/index"],
						"~ui-bare-only": ["../packages/ui-bare-only"],
						"~ui-bare-main": ["../packages/ui-bare-main"],
						"~ui-bare-js-dir": ["../packages/ui-bare.js"],
						"~ui-symlink/library": ["linked-pkg"],
						"~themes/*": ["themes/*"],
						"icons\\logo": ["icons/logo.svg"],
						"~root": ["/"]
					}
				},
				"include": ["src"]
			}`)
			writeEdge("src/utils/helper.ts", "export const h = 1;")
			wantThemeCSSDecl := writeEdge("src/assets/theme.d.css.ts", "export {};")
			writeEdge("src/assets/table.d.json.ts", "export {};")
			wantHashComponentIOS := writeEdge("src/components/Button.ios.ts", "export const b = 1;")
			writeEdge("src/components/Button.ios.js", "export const b = 1;")
			wantButtonJSDecl := writeEdge("src/ui-js-decl/button.js.d.ts", "export declare const b: number;")
			writeEdge("node_modules/pkg-js-decl/package.json", `{"name":"pkg-js-decl","exports":{"./button":"./dist/button.js"}}`)
			wantPkgJSDecl := writeEdge("node_modules/pkg-js-decl/dist/button.js.d.ts", "export declare const b: number;")
			wantPlatformJS := writeEdge("src/ui-ios/button.ios.js", "export const b = 1;")
			writeEdge("src/ui-ios/button.ios.ts", "export const b = 1;")
			wantUITsButton := writeEdge("src/ui-components/button.ts", "export const b = 1;")
			wantDeclCardDTS := writeEdge("src/ui-decl/card.ios.d.ts", "export declare const card: number;")
			writeEdge("src/ui-decl/card.d.ios.ts", "export const card = 1;")
			wantDeclCardDMTS := writeEdge("src/ui-decl/card.ios.d.mts", "export declare const card: number;")
			writeEdge("src/ui-decl/card.d.ios.mts", "export const card = 1;")
			wantDeclCardDCTS := writeEdge("src/ui-decl/card.ios.d.cts", "export declare const card: number;")
			writeEdge("src/ui-decl/card.d.ios.cts", "export const card = 1;")
			wantEntryJSIndexJSON := writeEdge("src/entry.js/index.json", `{"ok":true}`)
			wantEntryTSIndexTSX := writeEdge("src/entry.ts/index.tsx", "export const x = 1;")
			writeEdge("src/entry.ts/index.d.ts", "export declare const x: number;")
			wantDotHelperJS := writeEdge("src/my.d.helper.js", "export const h = 1;")
			writeEdge("packages/ws-ui/package.json", `{"name":"ws-ui","exports":{"./button":"./button.ios.ts"}}`)
			wantWorkspaceTS := writeEdge("packages/ws-ui/button.ios.ts", "export const b = 1;")
			wsUILinkPath := filepath.Join(edgeDir, "node_modules", "ws-ui")
			_ = os.MkdirAll(filepath.Dir(wsUILinkPath), 0o755)
			wsUISymlinkCreated := os.Symlink(filepath.Join(edgeDir, "packages", "ws-ui"), wsUILinkPath) == nil
			wantWidgetJS := writeEdge("src/widget.js", "export const w = 1;")
			wantWidgetDTS := writeEdge("node_modules/@types/widget/index.d.ts", "export declare const w: number;")
			writeEdge("src/impl.js", "export const impl = 1;")
			wantLocalOrgTypes := writeEdge("src/types/org__widget.d.ts", "export declare const impl: number;")
			writeEdge("node_modules/@types/org__widget/index.d.ts", "export declare const impl: number;")
			wantLocalWidgetSub := writeEdge("src/sub.js", "export const sub = 1;")
			writeEdge("node_modules/@types/widget/package.json", `{"name":"@types/widget","typesVersions":{"*":{"sub":["ts3.1/sub.d.ts"]}}}`)
			writeEdge("node_modules/@types/widget/ts3.1/sub.d.ts", "export declare const sub: number;")
			writeEdge("src/exported-widget/sub.js", "export const sub = 1;")
			writeEdge("node_modules/@types/exported-widget/package.json", `{"name":"@types/exported-widget","exports":{"./sub":"./dist/sub.js"}}`)
			wantExportedWidgetDTS := writeEdge("node_modules/@types/exported-widget/dist/sub.d.ts", "export declare const sub: number;")
			writeEdge("src/typed-widget.js", "export const tw = 1;")
			writeEdge("node_modules/@types/typed-widget/package.json", `{"name":"@types/typed-widget","types":"./lib/widget.d.ts"}`)
			wantTypedWidgetDTS := writeEdge("node_modules/@types/typed-widget/lib/widget.d.ts", "export declare const tw: number;")
			writeEdge("node_modules/@types/typed-widget/lib/widget.ts", "export const tw = 1;")
			wantMissingDTSLocalJS := writeEdge("src/missing-dts-widget.js", "export const m = 1;")
			writeEdge("node_modules/@types/missing-dts-widget/package.json", `{"name":"@types/missing-dts-widget","types":"./lib/widget.d.ts"}`)
			writeEdge("node_modules/@types/missing-dts-widget/lib/widget.ts", "export const m = 1;")
			writeEdge("src/missing-ts-main-widget.js", "export const m = 1;")
			writeEdge("node_modules/@types/missing-ts-main-widget/package.json", `{"name":"@types/missing-ts-main-widget","types":"./lib/widget.ts","main":"./dist/real.d.ts"}`)
			writeEdge("node_modules/@types/missing-ts-main-widget/lib/widget.json", `{"ok":true}`)
			wantMissingTSMainDTS := writeEdge("node_modules/@types/missing-ts-main-widget/dist/real.d.ts", "export declare const m: number;")
			writeEdge("src/module-field-widget.js", "export const mf = 1;")
			writeEdge("node_modules/@types/module-field-widget/package.json", `{"name":"@types/module-field-widget","module":"./esm/index.d.ts"}`)
			wantModuleFieldDTS := writeEdge("node_modules/@types/module-field-widget/esm/index.d.ts", "export declare const mf: number;")
			wantTypedLocal := writeEdge("src/local-ts.ts", "export const t = 1;")
			writeEdge("node_modules/@types/local-ts/index.d.ts", "export declare const t: number;")
			writeEdge("packages/ui-main/package.json", `{"name":"ui-main","main":"./entry.js"}`)
			writeEdge("packages/ui-main/entry.js", "module.exports = 1;")
			wantUIMainTS := writeEdge("packages/ui-main/entry.ts", "export const e = 1;")
			writeEdge("packages/ui-types/package.json", `{"name":"ui-types","types":"./defs.d.ts"}`)
			wantUITypesDTS := writeEdge("packages/ui-types/defs.d.ts", "export declare const d: number;")
			writeEdge("packages/ui-types/defs.ts", "export const d = 1;")
			writeEdge("packages/ui-rooted/package.json", `{"name":"ui-rooted","main":"/dist/index.js"}`)
			wantUIRootedTS := writeEdge("packages/ui-rooted/dist/index.ts", "export const r = 1;")
			writeEdge("packages/ui-nested/package.json", `{"name":"ui-nested","main":"./dist"}`)
			writeEdge("packages/ui-nested/dist/package.json", `{"name":"ui-nested-dist","main":"./private.js"}`)
			wantUINestedJS := writeEdge("packages/ui-nested/dist/index.js", "export const n = 1;")
			writeEdge("packages/ui-nested/dist/private.ts", "export const p = 2;")
			wantUIBareExplicit := writeEdge("packages/ui-bare-index/index", "plain text")
			wantUIBareIndexTS := writeEdge("packages/ui-bare-index/index.ts", "export const b = 1;")
			writeEdge("packages/ui-bare-only/index", "plain text")
			writeEdge("packages/ui-bare-main/package.json", `{"name":"ui-bare-main","main":"./sub"}`)
			writeEdge("packages/ui-bare-main/sub/index", "plain text")
			wantUIBareMainTS := writeEdge("packages/ui-bare-main/sub/index.ts", "export const m = 1;")
			writeEdge("packages/ui-bare.js/index", "plain text")
			wantUIBareJSDirTS := writeEdge("packages/ui-bare.js/index.ts", "export const d = 1;")
			wantBarePkgIndex := writeEdge("node_modules/bare-index-pkg/index", "plain text")
			writeEdge("node_modules/json-only-pkg/index.json", `{"ok":true}`)
			wantPresentDTS := writeEdge("node_modules/present-dts-pkg/model.d.ts", "export declare const m: number;")
			wantPresentDMTS := writeEdge("node_modules/present-dts-pkg/model.d.mts", "export declare const m: number;")
			wantPresentDCTS := writeEdge("node_modules/present-dts-pkg/model.d.cts", "export declare const m: number;")
			writeEdge("node_modules/missing-dts-pkg/model.ts", "export const m = 1;")
			wantPrefixUILib := writeEdge("node_modules/prefix-ui-pkg/lib/button.svg", "<svg/>")
			writeEdge("node_modules/prefix-ui-pkg/fallback.js", "export const f = 1;")
			writeEdge("src/local-dts.ts", "export const wrong = 1;")
			wantLocalDTSDirIndex := writeEdge("src/local-dts.d.ts/index.ts", "export const ok = 1;")
			wantThemeFallbackCSS := writeEdge("node_modules/theme-fallback-pkg/theme.css", ".theme{}")
			writeEdge("node_modules/theme-fallback-pkg/fallback.js", "export default 1;")
			writeEdge("node_modules/theme-fallback-pkg/package.json", `{"name":"theme-fallback-pkg","main":"./theme.css"}`)
			wantLocalFallbackCSS := writeEdge("src/local-fallback.css", ".local{}")
			writeEdge("packages/linked-target/package.json", `{"name":"linked-target","main":"../shared/icon.svg"}`)
			wantLinkedSharedSVG := writeEdge("src/shared/icon.svg", "<svg/>")
			linkedPkgPath := filepath.Join(edgeDir, "src", "linked-pkg")
			symlinkCreated := os.Symlink(filepath.Join(edgeDir, "packages", "linked-target"), linkedPkgPath) == nil
			wantHashFile := writeEdge("src/themes/dark#v2.ts", "export const dark = 2;")
			wantHashFallback := writeEdge("src/themes/dark.ts", "export const dark = 1;")
			wantPkgHashCSS := writeEdge("node_modules/theme-pkg/dark#v2.css", ".dark{}")
			writeEdge("src/.#frag.ts", "export const dotFrag = 1;")
			writeEdge("src/.hidden.ts", "export const hidden = 1;")
			writeEdge("src/index.ts", "export const root = 1;")
			wantSubIndex := writeEdge("src/sub/index.ts", "export const sub = 1;")
			wantLogoSVG := writeEdge("src/icons/logo.svg", "<svg/>")
			dtsEntry := writeEdge("src/ambient.d.ts", "import '@assets/theme.css';\n")
			edgeEntry := writeEdge("src/sub/main.ts", `
				import '#helper';
				import '#components/helper';
				import '@assets/theme.css';
				import '@assets/table.json';
				import '#components/Button.js';
				import 'ui-js-decl/button';
				import 'pkg-js-decl/button';
				import 'ui-ios/button';
				import 'ui-ts/button';
				import 'ui-ts/button.ts';
				import 'ui-decl/card.d';
				import 'ui-decl-mts/card.d';
				import 'ui-decl-cts/card.d';
				import 'ws-ui/button';
				import '@dir-js';
				import '@dir-ts';
				import '@d-helper';
				import 'widget';
				import 'widget#frag';
				import '@org/widget';
				import 'widget/sub';
				import 'exported-widget/sub';
				import 'typed-widget';
				import 'missing-dts-widget';
				import 'missing-ts-main-widget';
				import 'module-field-widget';
				import 'local-ts';
				import '~ui-main/library';
				import '~ui-types/library';
				import '~ui-rooted/library';
				import '~ui-nested/library';
				import '~ui-bare-index';
				import '~ui-bare-explicit';
				import '~ui-bare-only';
				import '~ui-bare-main';
				import '~ui-bare-js-dir';
				import '#bare-pkg-index';
				import '#json-only-index-ts';
				import 'json-only-pkg/index.ts';
				import '#present-dts';
				import '#missing-dts';
				import '#prefix-ui/button.svg';
				import '#local-dts-dir';
				import '#theme';
				import '#theme-cond-shadow';
				import '#theme-cond-missing';
				import '#theme-cond-missing-js';
				import '#theme-cond-missing-js?raw';
				import '#theme-cond-css-over-js';
				import '#theme-cond-missing-local';
				import '#theme-cond-missing-pkg';
				import '#theme-cond-invalid';
				import '#theme-cond-arr';
				import '#theme-cond-inactive-arr';
				import '#theme-cond-null-arr';
				import '#theme-cond-empty-arr';
				import '#theme-cond-inactive';
				import '#theme-cond-nested-inactive';
				import '#theme-cond-nested-missing';
				import '#theme-nested-missing-local';
				import '#theme-nm';
				import '#theme-star/theme.css';
				import '#theme-subpath-star/x/../theme.css';
				import '#theme-null-blocked';
				import 'present-dts-pkg/model.d.ts?raw';
				import 'present-dts-pkg/model.d.mts?raw';
				import 'present-dts-pkg/model.d.cts?raw';
				import '~ui-symlink/library';
				import '~themes/dark#v2';
				import '~themes/dark#missing';
				import 'theme-pkg/dark#v2.css';
				import 'icons\\logo';
				import '.#frag';
				import '.hidden';
				import '/';
				import '~root';
				import '../icons\\logo.svg';
			`)
			noIndexEntry := writeEdge("src/no-index/main.ts", "import '.#frag';\nimport '.hidden';\n")
			edgeProgram := loadTSProgram(t, edgeDir, "tsconfig.json")
			edgeCtx, edgeSources := loadFileSources(t, edgeProgram, edgeEntry)
			expected := map[string]string{
				"#components/Button.js":              wantHashComponentIOS,
				"ui-js-decl/button":                  wantButtonJSDecl,
				"pkg-js-decl/button":                 wantPkgJSDecl,
				"ui-ios/button":                      wantPlatformJS,
				"ui-ts/button":                       wantUITsButton,
				"ui-decl/card.d":                     wantDeclCardDTS,
				"ui-decl-mts/card.d":                 wantDeclCardDMTS,
				"ui-decl-cts/card.d":                 wantDeclCardDCTS,
				"@dir-js":                            wantEntryJSIndexJSON,
				"@dir-ts":                            wantEntryTSIndexTSX,
				"@d-helper":                          wantDotHelperJS,
				"widget":                             wantWidgetDTS,
				"widget#frag":                        wantWidgetJS,
				"@org/widget":                        wantLocalOrgTypes,
				"widget/sub":                         wantLocalWidgetSub,
				"exported-widget/sub":                wantExportedWidgetDTS,
				"typed-widget":                       wantTypedWidgetDTS,
				"missing-dts-widget":                 wantMissingDTSLocalJS,
				"missing-ts-main-widget":             wantMissingTSMainDTS,
				"module-field-widget":                wantModuleFieldDTS,
				"local-ts":                           wantTypedLocal,
				"~ui-main/library":                   wantUIMainTS,
				"~ui-types/library":                  wantUITypesDTS,
				"~ui-rooted/library":                 wantUIRootedTS,
				"~ui-nested/library":                 wantUINestedJS,
				"~ui-bare-index":                     wantUIBareIndexTS,
				"~ui-bare-explicit":                  wantUIBareExplicit,
				"~ui-bare-main":                      wantUIBareMainTS,
				"~ui-bare-js-dir":                    wantUIBareJSDirTS,
				"#bare-pkg-index":                    wantBarePkgIndex,
				"#present-dts":                       wantPresentDTS,
				"#prefix-ui/button.svg":              wantPrefixUILib,
				"#local-dts-dir":                     wantLocalDTSDirIndex,
				"#theme":                             wantThemeFallbackCSS,
				"#theme-cond-shadow":                 wantThemeFallbackCSS,
				"#theme-cond-css-over-js":            wantThemeFallbackCSS,
				"#theme-cond-arr":                    wantThemeFallbackCSS,
				"#theme-cond-inactive-arr":           wantThemeFallbackCSS,
				"#theme-cond-null-arr":               wantThemeFallbackCSS,
				"#theme-cond-inactive":               wantThemeFallbackCSS,
				"#theme-cond-nested-inactive":        wantThemeFallbackCSS,
				"#theme-nested-missing-local":        wantLocalFallbackCSS,
				"#theme-nm":                          wantThemeFallbackCSS,
				"#theme-star/theme.css":              wantThemeFallbackCSS,
				"#theme-subpath-star/x/../theme.css": wantThemeFallbackCSS,
				"present-dts-pkg/model.d.ts?raw":     wantPresentDTS,
				"present-dts-pkg/model.d.mts?raw":    wantPresentDMTS,
				"present-dts-pkg/model.d.cts?raw":    wantPresentDCTS,
				"~themes/dark#v2":                    wantHashFile,
				"~themes/dark#missing":               wantHashFallback,
				"theme-pkg/dark#v2.css":              wantPkgHashCSS,
				`icons\logo`:                         wantLogoSVG,
				".#frag":                             wantSubIndex,
			}
			if symlinkCreated {
				expected["~ui-symlink/library"] = wantLinkedSharedSVG
			}
			if wsUISymlinkCreated {
				expected["ws-ui/button"] = wantWorkspaceTS
			}
			assertTSResolved(t, edgeCtx, edgeSources, expected)
			// Declaration files still allow arbitrary-extension declarations even with allowArbitraryExtensions: false.
			dtsCtx, dtsSources := loadFileSources(t, edgeProgram, dtsEntry)
			assertTSResolved(t, dtsCtx, dtsSources, map[string]string{"@assets/theme.css": wantThemeCSSDecl})
			// Dot-prefixed specifiers must not resolve from baseUrl when the importer directory has no index.
			noIndexCtx, noIndexSources := loadFileSources(t, edgeProgram, noIndexEntry)
			assertTSUnresolved(t, noIndexCtx, noIndexSources, []string{".#frag", ".hidden"})
			// #imports must not reapply TS paths, disabled arbitrary extensions must not match .d.<ext>.ts,
			// and root path `/`, paths mapping to `/`, and dotfile `.hidden` must remain unresolved.
			unresolved := []string{
				"#helper", "#components/helper", "@assets/theme.css", "@assets/table.json", "/", "~root", ".hidden",
				"~ui-bare-only", "#json-only-index-ts", "json-only-pkg/index.ts", "ui-ts/button.ts", "#missing-dts",
				"#theme-cond-missing", "#theme-cond-missing-js", "#theme-cond-missing-js?raw",
				"#theme-cond-missing-local", "#theme-cond-missing-pkg",
				"#theme-cond-invalid", "#theme-cond-empty-arr", "#theme-cond-nested-missing", "#theme-null-blocked",
			}
			if runtime.GOOS != "windows" {
				unresolved = append(unresolved, `../icons\logo.svg`)
				rootedBS := tspath.NormalizePath(filepath.Join(edgeDir, "src")) + `/icons\logo.svg`
				if got, ok := ResolveTypeScript(edgeCtx, rootedBS, modules.SourceFromSpecifier(nil)); ok || got != "" {
					t.Fatalf("ResolveTypeScript(%q) on POSIX = (%q, %v), want (\"\", false)", rootedBS, got, ok)
				}
			}
			assertTSUnresolved(t, edgeCtx, edgeSources, unresolved)
		})

		t.Run("conditional #imports without baseUrl scope compiler lookup to selected branch", func(t *testing.T) {
			condDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(condDir); err == nil {
				condDir = resolved
			}
			writeCond := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(condDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeCond("package.json", `{
				"name": "app",
				"type": "module",
				"exports": {"./theme": "./src/theme.css"},
				"imports": {
					"#missing-js-default": {"import": "missing-ui/theme.css", "default": "ui/fallback.js"},
					"#css-over-js": {"import": "ui/theme.css", "default": "ui/fallback.js"},
					"#null-css-before-js": [{"default": null}, "./src/theme.css", "ui/fallback.js"],
					"#css-before-js-arr": ["./src/theme.css", "ui/fallback.js"],
					"#cond-arr-missing": {"import": ["optional-theme/theme.css"], "default": "./src/fallback.js"},
					"#cond-nested-empty": {"import": [[]], "default": "ui/theme.css"},
					"#inactive-arr": {"import": [{"development": "./src/dev.css"}], "default": "ui/theme.css"},
					"#null-arr": {"import": [null, "ui/theme.css"], "default": "ui/fallback.js"},
					"#nested-local": [{"import": ["../retired.css", "missing-ui/theme.css"]}, "./src/local.css"],
					"#nested-single": [{"import": ["missing-ui/theme.css"]}, "./src/local.css"],
					"#nested-pkg": [{"import": ["../retired.css", "missing-ui/theme.css"]}, "ui/theme.css"],
					"#arr-shadow": ["ui/theme.css", "ui/theme.css.js"],
					"#nested-empty-arr": {"import": {"node": []}, "default": "ui/theme.css"},
					"#arr-wrapped-empty": [{"node": []}, "ui/theme.css"],
					"#empty-str-arr": ["", "ui/theme.css"],
					"#host-self-fallback": ["optional-theme/theme.css", "app/theme"],
					"#host-self-direct": "app/theme",
					"#/*": "./src/*",
					"#typed-pkg": "js-only-pkg",
					"#dual-pkg": "dual-pkg",
					"#broken-export": ["broken-export-pkg/theme", "./src/theme.css"],
					"#unexported-pkg": ["unexported-pkg/theme", "./src/theme.css"],
					"#dir-export": ["dir-export-pkg/theme", "dir-export-pkg/fallback"],
					"#dir-export-over-local": ["dir-export-pkg/theme", "./src/theme.css"],
					"#trailing-file-export": ["trailing-file-pkg/theme", "trailing-file-pkg/fallback"],
					"#trailing-file-over-local": ["trailing-file-pkg/theme", "./src/theme.css"],
					"#missing-dir-export": ["missing-dir-export-pkg/theme", "./src/theme.css"],
					"#jsx-vs-ts": "./src/jsx-theme.jsx",
					"#jsx-vs-tsx": "./src/jsx-tsx.jsx",
					"#pkg-jsx-esm": "jsx-dual-pkg/view.jsx",
					"#pkg-jsx-esm-only": "jsx-esm-only-pkg/view.jsx",
					"#pkg-indirect-jsx": "indirect-jsx-pkg/view",
					"#pkg-jsx-ts-only": "jsx-ts-only-pkg/view.jsx",
					"#pkg-dev-tsx-then-ts": "dev-tsx-pkg/entry",
					"#pkg-nested-manifest-jsx": "nested-manifest-pkg/entry",
					"#pkg-main-jsx": "main-jsx-pkg",
					"#pkg-dev-mjs-then-jsx": "dev-mjs-pkg/entry",
					"#pkg-symlink-jsx": "symlink-jsx-pkg/view.jsx",
					"#pkg-jsx-dir-main": "jsx-dir-main-pkg",
					"#pkg-jsx-double-ext": "jsx-double-ext-pkg/view.jsx",
					"#wild-query": "wild-pkg/theme.css?raw",
					"#wild-frag": "wild-pkg/theme.css#blue",
					"#wild-missing": ["wild-pkg/missing.css?raw", "./src/theme.css"],
					"#dist-output": "./dist/theme-src.js",
					"#dist-suffixed": "./dist/theme-suffixed.js",
					"#dist-built-json": "./dist/built.json",
					"#missing-versioned-types": {"types@>=5.0": "./src/for-v5.d.ts", "default": "./src/runtime.js"},
					"#missing-custom-cond": {"custom-dev": "./src/dev-missing.ts", "default": "./src/runtime.js"},
					"#nested-custom-cond": {"custom-dev": {"import": "./src/missing.d.ts", "default": "./src/theme-src.ts"}},
					"#nested-v5-types": {"types@>=5.0": {"import": "./src/missing.d.ts", "default": "./src/theme-src.ts"}},
					"#nested-custom-null": {"custom-dev": {"import": null, "default": "./src/theme-src.ts"}, "default": "./src/fallback.js"},
					"#nested-custom-second-null": {"custom-dev": {"custom-extra": null, "default": "./src/theme-src.ts"}, "default": "./src/fallback.js"},
					"#nested-custom-browser": {"custom-dev": {"browser": "./src/config.ts", "default": "./src/theme-src.ts"}},
					"#nested-custom-broken-dts-arr": {"custom-dev": ["broken-dts-pkg/model.d.ts", "./src/theme-src.ts"]},
					"#nested-custom-req-only": {"custom-dev": {"require": "./src/theme-src.ts"}},
					"#custom-cond-css": {"custom-dev": "./src/theme.css", "default": "./src/fallback.js"},
					"#custom-cond-css-only": {"custom-dev": "./src/theme.css"},
					"#query-target": "./src/fallback.js?raw",
					"#frag-target": "./src/fallback.js#blue",
					"#query-trailing-slash": "./src/fallback.js?base=/",
					"#frag-trailing-slash": "./src/fallback.js#/section/",
					"#query-parent-ref": "./src/fallback.js?ref=../foo",
					"#frag-parent-collapse": "./src/runtime.js#/../fallback.js",
					"#query-parent-collapse": "./src/runtime.js?a=/../fallback.js",
					"#dir-with-query": "./src/?a=1",
					"#alt-require": {"require": "./src/theme.css"},
					"#no-ext-link": [null, "no-ext-pkg/index"],
					"#dotted-link": [null, "dotted-pkg/v1.2"],
					"#bool-arr": {"import": [false], "default": "./src/fallback.js"},
					"#bs-pkg": "ui/sub\\theme.css",
					"#bs-rel": "./src/sub\\theme.css",
					"#versioned-types": {"types@>=4.0": "./src/v4.d.ts", "default": "./src/fallback.js"}
				}
			}`)
			writeCond("tsconfig.json", `{
				"compilerOptions": {
					"module": "NodeNext",
					"moduleResolution": "NodeNext",
					"rootDir": "src",
					"outDir": "dist",
					"customConditions": ["custom-dev", "custom-extra"],
					"moduleSuffixes": [".ios", ""],
					"paths": {
						"#components/*": ["./src/components/*"]
					}
				},
				"include": ["src"]
			}`)
			wantCSS := writeCond("node_modules/ui/theme.css", ".theme{}")
			writeCond("node_modules/ui/fallback.js", "export default 1;")
			wantLocal := writeCond("src/local.css", ".local{}")
			wantThemeCSS := writeCond("src/theme.css", ".host{}")
			wantV4Types := writeCond("src/v4.d.ts", "export declare const v: number;")
			wantFallbackJS := writeCond("src/fallback.js", "export default 1;")
			wantThemeSrcTS := writeCond("src/theme-src.ts", "export const t = 1;")
			writeCond("src/theme-suffixed.ts", "export const s = 1;")
			wantThemeSuffixedIOS := writeCond("src/theme-suffixed.ios.ts", "export const s = 2;")
			writeCond("src/config.ts", "export const cfg = 1;")
			wantBuiltJSON := writeCond("dist/built.json", `{"ok":true}`)
			writeCond("src/sub/theme.css", ".sub{}")
			writeCond("node_modules/ui/sub/theme.css", ".ui-sub{}")
			writeCond("src/runtime.js", "export const r = 1;")
			wantRuntimeDTS := writeCond("src/runtime.d.ts", "export declare const r: number;")
			wantButtonIOS := writeCond("src/components/Button.ios.ts", "export const b = 1;")
			writeCond("src/components/Button.ts", "export const b = 2;")
			writeCond("node_modules/js-only-pkg/index.js", "module.exports = 1;")
			writeCond("node_modules/@types/js-only-pkg/package.json", `{"name":"@types/js-only-pkg","types":"./index.d.ts"}`)
			wantTypedPkgDTS := writeCond("node_modules/@types/js-only-pkg/index.d.ts", "export declare const x: number;")
			writeCond("node_modules/dual-pkg/package.json", `{"name":"dual-pkg","exports":{".":{"require":"./cjs.js","import":"./esm.mjs"}}}`)
			writeCond("node_modules/dual-pkg/cjs.js", "module.exports = 1;")
			wantDualESM := writeCond("node_modules/dual-pkg/esm.mjs", "export default 1;")
			writeCond("node_modules/broken-export-pkg/package.json", `{"name":"broken-export-pkg","exports":{"./theme":"./missing.css"}}`)
			writeCond("node_modules/broken-dts-pkg/package.json", `{"name":"broken-dts-pkg","exports":{"./model.d.ts":"./missing.d.ts"}}`)
			writeCond("node_modules/unexported-pkg/package.json", `{"name":"unexported-pkg","exports":{"./other":"./other.css"}}`)
			writeCond("node_modules/dir-export-pkg/package.json", `{"name":"dir-export-pkg","exports":{"./theme":"./assets/","./fallback":"./assets/index.js"}}`)
			wantDirExportFallback := writeCond("node_modules/dir-export-pkg/assets/index.js", "export default 1;")
			writeCond("node_modules/trailing-file-pkg/package.json", `{"name":"trailing-file-pkg","exports":{"./theme":"./assets/","./fallback":"./assets.js"}}`)
			wantTrailingFileJS := writeCond("node_modules/trailing-file-pkg/assets.js", "export default 1;")
			writeCond("node_modules/missing-dir-export-pkg/package.json", `{"name":"missing-dir-export-pkg","exports":{"./theme":"./assets/"}}`)
			wantJSXTheme := writeCond("src/jsx-theme.jsx", "export default 1;")
			writeCond("src/jsx-theme.ts", "export default 2;")
			writeCond("src/jsx-tsx.jsx", "export default 1;")
			wantTSXTheme := writeCond("src/jsx-tsx.tsx", "export default 2;")
			writeCond("node_modules/jsx-dual-pkg/package.json", `{"name":"jsx-dual-pkg","exports":{"./view.jsx":{"require":"./cjs.cjs","import":"./esm.js"}}}`)
			writeCond("node_modules/jsx-dual-pkg/cjs.cjs", "module.exports = 1;")
			writeCond("node_modules/jsx-dual-pkg/esm.js", "export default 1;")
			wantDualViewTS := writeCond("node_modules/jsx-dual-pkg/esm.ts", "export default 2;")
			writeCond("node_modules/jsx-esm-only-pkg/package.json", `{"name":"jsx-esm-only-pkg","exports":{"./view.jsx":{"require":"./cjs.cjs","import":"./esm.js"}}}`)
			writeCond("node_modules/jsx-esm-only-pkg/esm.js", "export default 1;")
			wantESMViewTS := writeCond("node_modules/jsx-esm-only-pkg/esm.ts", "export default 2;")
			writeCond("node_modules/indirect-jsx-pkg/package.json", `{"name":"indirect-jsx-pkg","exports":{"./view":"./view.jsx"}}`)
			wantIndirectJSX := writeCond("node_modules/indirect-jsx-pkg/view.jsx", "export default 1;")
			writeCond("node_modules/indirect-jsx-pkg/view.ts", "export default 2;")
			writeCond("node_modules/jsx-ts-only-pkg/package.json", `{"name":"jsx-ts-only-pkg","exports":{"./view.jsx":"./view.jsx"}}`)
			wantOnlyViewTS := writeCond("node_modules/jsx-ts-only-pkg/view.ts", "export default 1;")
			writeCond("node_modules/dev-tsx-pkg/package.json", `{"name":"dev-tsx-pkg","exports":{"./entry":{"custom-dev":"./view.tsx","import":"./view.ts","default":"./fallback.cjs"}}}`)
			wantDevFallbackViewTS := writeCond("node_modules/dev-tsx-pkg/view.ts", "export default 1;")
			writeCond("node_modules/dev-tsx-pkg/view.d.ts", "export declare const v: number;")
			writeCond("node_modules/dev-tsx-pkg/fallback.cjs", "module.exports = 1;")
			writeCond("node_modules/nested-manifest-pkg/package.json", `{"name":"nested-manifest-pkg","exports":{"./entry":"./dist/view.jsx"}}`)
			writeCond("node_modules/nested-manifest-pkg/dist/package.json", `{"type":"module"}`)
			writeCond("node_modules/nested-manifest-pkg/dist/view.ts", "export default 1;")
			wantNestedManifestJSX := writeCond("node_modules/nested-manifest-pkg/dist/view.jsx", "export default 2;")
			writeCond("node_modules/main-jsx-pkg/package.json", `{"name":"main-jsx-pkg","main":"./dist/view.jsx"}`)
			writeCond("node_modules/main-jsx-pkg/dist/view.ts", "export default 1;")
			wantMainJSX := writeCond("node_modules/main-jsx-pkg/dist/view.jsx", "export default 2;")
			writeCond("node_modules/dev-mjs-pkg/package.json", `{"name":"dev-mjs-pkg","exports":{"./entry":{"custom-dev":"./view.mjs","import":"./view.jsx"}}}`)
			writeCond("node_modules/dev-mjs-pkg/view.ts", "export default 1;")
			wantDevMJSFallbackJSX := writeCond("node_modules/dev-mjs-pkg/view.jsx", "export default 2;")
			writeCond("src/impl/shared.ts", "export default 1;")
			writeCond("src/impl/shared.jsx", "export default 2;")
			wantSymlinkViewJSX := writeCond("node_modules/symlink-jsx-pkg/view.jsx", "export default 3;")
			symlinkViewTSCreated := os.Symlink(filepath.Join(condDir, "src", "impl", "shared.ts"), filepath.Join(condDir, "node_modules", "symlink-jsx-pkg", "view.ts")) == nil
			writeCond("node_modules/jsx-dir-main-pkg/package.json", `{"name":"jsx-dir-main-pkg","main":"./component.jsx"}`)
			wantJSXDirIndexTS := writeCond("node_modules/jsx-dir-main-pkg/component.jsx/index.ts", "export default 1;")
			writeCond("node_modules/jsx-dir-main-pkg/component.jsx/index.jsx", "export default 2;")
			wantJSXDoubleExtTS := writeCond("node_modules/jsx-double-ext-pkg/view.jsx.ts", "export default 1;")
			writeCond("node_modules/jsx-double-ext-pkg/view.jsx.jsx", "export default 2;")
			writeCond("node_modules/wild-pkg/package.json", `{"name":"wild-pkg","exports":{"./*":"./*"}}`)
			wantWildCSS := writeCond("node_modules/wild-pkg/theme.css", ".wild{}")
			writeCond("node_modules/no-ext-pkg/index.ts", "export const ext = 1;")
			noExtLinkCreated := os.Symlink(filepath.Join(condDir, "src", "fallback.js"), filepath.Join(condDir, "node_modules", "no-ext-pkg", "index")) == nil
			writeCond("node_modules/dotted-pkg/v1.2.ts", "export const dotted = 1;")
			dottedLinkCreated := os.Symlink(filepath.Join(condDir, "src", "fallback.js"), filepath.Join(condDir, "node_modules", "dotted-pkg", "v1.2")) == nil
			condEntry := writeCond("src/index.ts", `
				import '#missing-js-default';
				import '#css-over-js';
				import '#null-css-before-js';
				import '#css-before-js-arr';
				import '#cond-arr-missing';
				import '#cond-nested-empty';
				import '#inactive-arr';
				import '#null-arr';
				import '#nested-local';
				import '#nested-single';
				import '#nested-pkg';
				import '#arr-shadow';
				import '#nested-empty-arr';
				import '#arr-wrapped-empty';
				import '#empty-str-arr';
				import '#host-self-fallback';
				import '#host-self-direct';
				import '#/theme.css';
				import '#typed-pkg';
				import '#dual-pkg';
				import '#broken-export';
				import '#unexported-pkg';
				import '#dir-export';
				import '#dir-export-over-local';
				import '#trailing-file-export';
				import '#trailing-file-over-local';
				import '#missing-dir-export';
				import '#jsx-vs-ts';
				import '#jsx-vs-tsx';
				import '#pkg-jsx-esm';
				import '#pkg-jsx-esm-only';
				import '#pkg-indirect-jsx';
				import '#pkg-jsx-ts-only';
				import '#pkg-dev-tsx-then-ts';
				import '#pkg-nested-manifest-jsx';
				import '#pkg-main-jsx';
				import '#pkg-dev-mjs-then-jsx';
				import '#pkg-symlink-jsx';
				import '#pkg-jsx-dir-main';
				import '#pkg-jsx-double-ext';
				import '#wild-query';
				import '#wild-frag';
				import '#wild-missing';
				import '#dist-output';
				import '#dist-suffixed';
				import '#dist-built-json';
				import '#missing-versioned-types';
				import '#missing-custom-cond';
				import '#nested-custom-cond';
				import '#nested-v5-types';
				import '#nested-custom-null';
				import '#nested-custom-second-null';
				import '#nested-custom-browser';
				import '#nested-custom-broken-dts-arr';
				import '#nested-custom-req-only';
				import '#custom-cond-css';
				import '#custom-cond-css-only';
				import '#query-target';
				import '#frag-target';
				import '#query-trailing-slash';
				import '#frag-trailing-slash';
				import '#query-parent-ref';
				import '#frag-parent-collapse';
				import '#query-parent-collapse';
				import '#dir-with-query';
				import '#alt-require';
				import '#no-ext-link';
				import '#dotted-link';
				import '#bool-arr';
				import '#bs-pkg';
				import '#bs-rel';
				import '#components/Button.js';
				import '#versioned-types';
			`)
			condProgram := loadTSProgram(t, condDir, "tsconfig.json")
			condCtx, condSources := loadFileSources(t, condProgram, condEntry)
			condExpected := map[string]string{
				"#css-over-js":                  wantCSS,
				"#null-css-before-js":           wantThemeCSS,
				"#css-before-js-arr":            wantThemeCSS,
				"#cond-arr-missing":             wantFallbackJS,
				"#inactive-arr":                 wantCSS,
				"#null-arr":                     wantCSS,
				"#nested-local":                 wantLocal,
				"#nested-single":                wantLocal,
				"#nested-pkg":                   wantCSS,
				"#arr-shadow":                   wantCSS,
				"#arr-wrapped-empty":            wantCSS,
				"#empty-str-arr":                wantCSS,
				"#/theme.css":                   wantThemeCSS,
				"#typed-pkg":                    wantTypedPkgDTS,
				"#dual-pkg":                     wantDualESM,
				"#unexported-pkg":               wantThemeCSS,
				"#dir-export":                   wantDirExportFallback,
				"#dir-export-over-local":        wantDirExportFallback,
				"#trailing-file-export":         wantTrailingFileJS,
				"#trailing-file-over-local":     wantTrailingFileJS,
				"#jsx-vs-ts":                    wantJSXTheme,
				"#jsx-vs-tsx":                   wantTSXTheme,
				"#pkg-jsx-esm":                  wantDualViewTS,
				"#pkg-jsx-esm-only":             wantESMViewTS,
				"#pkg-indirect-jsx":             wantIndirectJSX,
				"#pkg-jsx-ts-only":              wantOnlyViewTS,
				"#pkg-dev-tsx-then-ts":          wantDevFallbackViewTS,
				"#pkg-nested-manifest-jsx":      wantNestedManifestJSX,
				"#pkg-main-jsx":                 wantMainJSX,
				"#pkg-dev-mjs-then-jsx":         wantDevMJSFallbackJSX,
				"#pkg-jsx-dir-main":             wantJSXDirIndexTS,
				"#pkg-jsx-double-ext":           wantJSXDoubleExtTS,
				"#wild-query":                   wantWildCSS,
				"#wild-frag":                    wantWildCSS,
				"#dist-output":                  wantThemeSrcTS,
				"#dist-suffixed":                wantThemeSuffixedIOS,
				"#dist-built-json":              wantBuiltJSON,
				"#missing-versioned-types":      wantRuntimeDTS,
				"#missing-custom-cond":          wantRuntimeDTS,
				"#nested-custom-cond":           wantThemeSrcTS,
				"#nested-v5-types":              wantThemeSrcTS,
				"#nested-custom-null":           wantFallbackJS,
				"#nested-custom-second-null":    wantFallbackJS,
				"#nested-custom-browser":        wantThemeSrcTS,
				"#nested-custom-broken-dts-arr": wantThemeSrcTS,
				"#custom-cond-css":              wantFallbackJS,
				"#query-target":                 wantFallbackJS,
				"#frag-target":                  wantFallbackJS,
				"#query-trailing-slash":         wantFallbackJS,
				"#frag-trailing-slash":          wantFallbackJS,
				"#query-parent-ref":             wantFallbackJS,
				"#frag-parent-collapse":         wantRuntimeDTS,
				"#query-parent-collapse":        wantRuntimeDTS,
				"#alt-require":                  wantThemeCSS,
				"#bool-arr":                     wantFallbackJS,
				"#components/Button.js":         wantButtonIOS,
				"#versioned-types":              wantV4Types,
			}
			if noExtLinkCreated {
				condExpected["#no-ext-link"] = wantFallbackJS
			}
			if dottedLinkCreated {
				condExpected["#dotted-link"] = wantFallbackJS
			}
			if symlinkViewTSCreated {
				condExpected["#pkg-symlink-jsx"] = wantSymlinkViewJSX
			}
			assertTSResolved(t, condCtx, condSources, condExpected)
			condUnresolved := []string{"#missing-js-default", "#cond-nested-empty", "#nested-empty-arr", "#host-self-fallback", "#host-self-direct", "#broken-export", "#missing-dir-export", "#wild-missing", "#nested-custom-req-only", "#custom-cond-css-only", "#dir-with-query"}
			if runtime.GOOS != "windows" {
				condUnresolved = append(condUnresolved, "#bs-pkg", "#bs-rel")
			}
			assertTSUnresolved(t, condCtx, condSources, condUnresolved)

			// Strict moduleSuffixes without "":
			// - must not map ./dist/theme.js to plain src/theme.ts
			// - must still resolve allowJs src/theme-ts.js -> src/theme-ts.native.ts and src/theme-dts.native.d.ts
			// - must apply moduleSuffixes to nested compiler-only bare .d.ts targets so missing suffixed decl falls through to default
			suffixDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(suffixDir); err == nil {
				suffixDir = resolved
			}
			writeSuffix := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(suffixDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeSuffix("package.json", `{
				"name": "suffix-app",
				"type": "module",
				"imports": {
					"#theme": "./dist/theme.js",
					"#theme-ts": "./dist/theme-ts.js",
					"#theme-dts": "./dist/theme-dts.js",
					"#jsx-native": "./src/view.jsx",
					"#nested-bare-dts": {
						"development": {
							"import": "./src/missing.d.ts",
							"default": "ui/types.d.ts"
						},
						"default": "./src/runtime.js"
					}
				}
			}`)
			writeSuffix("tsconfig.json", `{
				"compilerOptions": {
					"module": "NodeNext",
					"moduleResolution": "NodeNext",
					"rootDir": "src",
					"outDir": "dist",
					"allowJs": true,
					"customConditions": ["development"],
					"moduleSuffixes": [".native"]
				},
				"include": ["src"]
			}`)
			writeSuffix("src/theme.ts", "export const theme = 1;")
			writeSuffix("src/theme-ts.js", "export const js = 1;")
			wantNativeTS := writeSuffix("src/theme-ts.native.ts", "export const nativeTS = 1;")
			writeSuffix("src/theme-dts.js", "export const js = 1;")
			wantNativeDTS := writeSuffix("src/theme-dts.native.d.ts", "export declare const nativeDTS: number;")
			writeSuffix("node_modules/ui/types.d.ts", "export declare const ui: number;")
			writeSuffix("src/runtime.js", "export const rt = 1;")
			wantNativeRuntime := writeSuffix("src/runtime.native.ts", "export const rt = 2;")
			wantNativeViewTS := writeSuffix("src/view.native.ts", "export const v = 1;")
			writeSuffix("src/view.tsx", "export const v = 2;")
			suffixEntry := writeSuffix("src/index.ts", `
				import '#theme';
				import '#theme-ts';
				import '#theme-dts';
				import '#jsx-native';
				import '#nested-bare-dts';
			`)
			suffixProgram := loadTSProgram(t, suffixDir, "tsconfig.json")
			suffixCtx, suffixSources := loadFileSources(t, suffixProgram, suffixEntry)
			assertTSResolved(t, suffixCtx, suffixSources, map[string]string{
				"#theme-ts":        wantNativeTS,
				"#theme-dts":       wantNativeDTS,
				"#jsx-native":      wantNativeViewTS,
				"#nested-bare-dts": wantNativeRuntime,
			})
			assertTSUnresolved(t, suffixCtx, suffixSources, []string{"#theme"})

			// A hoisted extensionless file in root node_modules must not shadow a nearer app node_modules installation.
			hoistDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(hoistDir); err == nil {
				hoistDir = resolved
			}
			writeHoist := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(hoistDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeHoist("node_modules/ui/theme", "export const hoisted = 1;")
			writeHoist("node_modules/ui-jsx/view.tsx", "export default 0;")
			writeHoist("app/package.json", `{"name":"hoist-app","type":"module","imports":{"#theme":"ui/theme","#app/view":"ui-jsx/view.jsx"}}`)
			writeHoist("app/tsconfig.json", `{"compilerOptions":{"module":"ESNext","moduleResolution":"Bundler"},"include":["src"]}`)
			wantAppUITheme := writeHoist("app/node_modules/ui/theme.ts", "export const local = 1;")
			writeHoist("app/node_modules/ui-jsx/view.ts", "export default 1;")
			wantAppViewJSX := writeHoist("app/node_modules/ui-jsx/view.jsx", "export default 2;")
			hoistEntry := writeHoist("app/src/index.ts", "import '#theme';\nimport '#app/view';\n")
			hoistProgram := loadTSProgram(t, filepath.Join(hoistDir, "app"), "tsconfig.json")
			hoistCtx, hoistSources := loadFileSources(t, hoistProgram, hoistEntry)
			assertTSResolved(t, hoistCtx, hoistSources, map[string]string{
				"#theme":    wantAppUITheme,
				"#app/view": wantAppViewJSX,
			})

			// Higher-priority moduleSuffixes entry (.ios) must not fall through to a lower-priority suffix (.android).
			platformDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(platformDir); err == nil {
				platformDir = resolved
			}
			writePlatform := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(platformDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writePlatform("package.json", `{"name":"platform-app","type":"module","imports":{"#app/view":"./src/view.jsx"}}`)
			writePlatform("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext","moduleSuffixes":[".ios",".android"]},"include":["src"]}`)
			writePlatform("src/view.ios.ts", "export default 1;")
			wantIOSViewJSX := writePlatform("src/view.ios.jsx", "export default 2;")
			writePlatform("src/view.android.ts", "export default 3;")
			platformEntry := writePlatform("src/index.ts", "import '#app/view';\n")
			platformProgram := loadTSProgram(t, platformDir, "tsconfig.json")
			platformCtx, platformSources := loadFileSources(t, platformProgram, platformEntry)
			assertTSResolved(t, platformCtx, platformSources, map[string]string{
				"#app/view": wantIOSViewJSX,
			})

			// allowArbitraryExtensions: true keeps .d.<ext>.ts priority over an exact node_modules asset file.
			arbDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(arbDir); err == nil {
				arbDir = resolved
			}
			writeArb := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(arbDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeArb("package.json", `{"name":"arb-app","type":"module","imports":{"#logo":"ui/logo.svg"}}`)
			writeArb("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext","allowArbitraryExtensions":true},"include":["src"]}`)
			writeArb("node_modules/ui/logo.svg", "<svg/>")
			wantArbDTS := writeArb("node_modules/ui/logo.d.svg.ts", "declare const s: string; export default s;")
			arbEntry := writeArb("src/index.ts", "import '#logo';\n")
			arbProgram := loadTSProgram(t, arbDir, "tsconfig.json")
			arbCtx, arbSources := loadFileSources(t, arbProgram, arbEntry)
			assertTSResolved(t, arbCtx, arbSources, map[string]string{"#logo": wantArbDTS})

			// CommonJS package importing an asset whose #imports entry only declares "import".
			cjsDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(cjsDir); err == nil {
				cjsDir = resolved
			}
			writeCJS := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(cjsDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeCJS("package.json", `{"name":"cjs-app","imports":{"#alt-import":{"import":"./src/theme.css"}}}`)
			writeCJS("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext"},"include":["src"]}`)
			wantCJSThemeCSS := writeCJS("src/theme.css", ".cjs{}")
			cjsEntry := writeCJS("src/index.ts", "import '#alt-import';\n")
			cjsProgram := loadTSProgram(t, cjsDir, "tsconfig.json")
			cjsCtx, cjsSources := loadFileSources(t, cjsProgram, cjsEntry)
			assertTSResolved(t, cjsCtx, cjsSources, map[string]string{"#alt-import": wantCJSThemeCSS})

			// Installing a separate node_modules/app must resolve that dependency, not host package exports.
			writeCond("node_modules/app/package.json", `{"name":"app","exports":{"./theme":"./nm-theme.css"}}`)
			wantNMAppTheme := writeCond("node_modules/app/nm-theme.css", ".nm{}")
			condProgram2 := loadTSProgram(t, condDir, "tsconfig.json")
			condCtx2, condSources2 := loadFileSources(t, condProgram2, condEntry)
			assertTSResolved(t, condCtx2, condSources2, map[string]string{
				"#host-self-fallback": wantNMAppTheme,
				"#host-self-direct":   wantNMAppTheme,
			})

			// Escaped JSON key "im\u0070orts" must still enforce condition selection.
			escDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(escDir); err == nil {
				escDir = resolved
			}
			writeEsc := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(escDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeEsc("package.json", `{"name":"esc-app","type":"module","im\u0070orts":{"#theme":{"import":"optional-theme/theme.css","default":"ui/fallback.js"}}}`)
			writeEsc("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext"},"include":["src"]}`)
			writeEsc("node_modules/ui/fallback.js", "export default 1;")
			escEntry := writeEsc("src/index.ts", "import '#theme';\n")
			escProgram := loadTSProgram(t, escDir, "tsconfig.json")
			escCtx, escSources := loadFileSources(t, escProgram, escEntry)
			assertTSUnresolved(t, escCtx, escSources, []string{"#theme"})
		})

		t.Run("package #imports cache avoids repeated FS checks across files and preserves .jsx over .ts", func(t *testing.T) {
			cacheDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(cacheDir); err == nil {
				cacheDir = resolved
			}
			writeCache := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(cacheDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeCache("package.json", `{"name":"cache-app","type":"module","imports":{"#src/theme":"./src/theme.jsx"}}`)
			writeCache("tsconfig.json", `{"compilerOptions":{"module":"ESNext","moduleResolution":"Bundler"},"include":["src"]}`)
			wantThemeJSX := writeCache("src/theme.jsx", "export default 1;")
			writeCache("src/theme.ts", "export default 2;")
			const fileCount = 100
			entries := make([]string, fileCount)
			for i := range fileCount {
				entries[i] = writeCache(fmt.Sprintf("src/f%02d.ts", i), "import '#src/theme';\n")
			}
			cfs := &countingFS{FS: osvfs.FS()}
			normDir := tspath.NormalizePath(cacheDir)
			host := hostfs.CreateCompilerHost(normDir, cfs)
			comp, err := hostfs.CreateProgram(true, cfs, normDir, "tsconfig.json", host)
			if err != nil {
				t.Fatal(err)
			}
			cacheProg := program.NewFromCompiler(comp)
			ctxs := make([]rule.RuleContext, fileCount)
			sources := make([]modules.Source, fileCount)
			for i, entry := range entries {
				ctx, bySpec := loadFileSources(t, cacheProg, entry)
				ctxs[i] = ctx
				sources[i] = bySpec["#src/theme"]
			}
			cfs.fileChecks.Store(0)
			cfs.dirChecks.Store(0)
			for i := range fileCount {
				got, ok := ResolveTypeScript(ctxs[i], "#src/theme", sources[i])
				if !ok || got != wantThemeJSX {
					t.Fatalf("pass 1 file %d: ResolveTypeScript(#src/theme) = (%q, %v), want (%q, true)", i, got, ok, wantThemeJSX)
				}
			}
			pass1Checks := cfs.fileChecks.Load() + cfs.dirChecks.Load()
			if pass1Checks > 15 {
				t.Fatalf("pass 1 over %d files made %d FS checks (file=%d, dir=%d), want <= 15", fileCount, pass1Checks, cfs.fileChecks.Load(), cfs.dirChecks.Load())
			}
			cfs.fileChecks.Store(0)
			cfs.dirChecks.Store(0)
			for i := range fileCount {
				got, ok := ResolveTypeScript(ctxs[i], "#src/theme", sources[i])
				if !ok || got != wantThemeJSX {
					t.Fatalf("pass 2 file %d: ResolveTypeScript(#src/theme) = (%q, %v), want (%q, true)", i, got, ok, wantThemeJSX)
				}
			}
			if pass2Checks := cfs.fileChecks.Load() + cfs.dirChecks.Load(); pass2Checks != 0 {
				t.Fatalf("pass 2 over %d files made %d FS checks (file=%d, dir=%d), want 0", fileCount, pass2Checks, cfs.fileChecks.Load(), cfs.dirChecks.Load())
			}

			// Explicit .ts exports with adjacent .d.ts files must not trigger a second traced lookup.
			tsOnlyExportsDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(tsOnlyExportsDir); err == nil {
				tsOnlyExportsDir = resolved
			}
			writeTSExport := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(tsOnlyExportsDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeTSExport("package.json", `{"name":"ts-exports-app","type":"module","imports":{"#api/*":"ui/*"}}`)
			writeTSExport("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext"},"include":["src"]}`)
			writeTSExport("node_modules/ui/package.json", `{"name":"ui","exports":{"./*":{"types":"./types/*.js","default":"./src/*.ts"}}}`)
			if err := os.MkdirAll(filepath.Join(tsOnlyExportsDir, "node_modules", "ui", "types"), 0o755); err != nil {
				t.Fatal(err)
			}
			const distinctCount = 20
			var importLines strings.Builder
			wantBySpec := make(map[string]string, distinctCount)
			for i := range distinctCount {
				name := fmt.Sprintf("m%02d", i)
				wantBySpec["#api/"+name] = writeTSExport("node_modules/ui/src/"+name+".ts", "export const x = 1;")
				writeTSExport("node_modules/ui/src/"+name+".d.ts", "export declare const x: number;")
				fmt.Fprintf(&importLines, "import '#api/%s';\n", name)
			}
			tsExportsEntry := writeTSExport("src/index.ts", importLines.String())
			tsCFS := &countingFS{FS: osvfs.FS()}
			tsNormDir := tspath.NormalizePath(tsOnlyExportsDir)
			tsHost := hostfs.CreateCompilerHost(tsNormDir, tsCFS)
			tsComp, err := hostfs.CreateProgram(true, tsCFS, tsNormDir, "tsconfig.json", tsHost)
			if err != nil {
				t.Fatal(err)
			}
			tsProg := program.NewFromCompiler(tsComp)
			tsCtx, tsBySpec := loadFileSources(t, tsProg, tsExportsEntry)
			tsCFS.readCount.Store(0)
			tsCFS.srcTSChecks.Store(0)
			for spec, want := range wantBySpec {
				got, ok := ResolveTypeScript(tsCtx, spec, tsBySpec[spec])
				if !ok || got != want {
					t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (%q, true)", spec, got, ok, want)
				}
			}
			if reads := tsCFS.readCount.Load(); reads > 2 {
				t.Fatalf("%d distinct conditional .ts exports with adjacent .d.ts triggered %d ReadFile calls, want <= 2", distinctCount, reads)
			}
			if checks := tsCFS.srcTSChecks.Load(); checks > 2*distinctCount+2 {
				t.Fatalf("%d distinct conditional .ts exports with adjacent .d.ts triggered %d .ts FileExists checks, want <= %d (no second traced lookup)", distinctCount, checks, 2*distinctCount+2)
			}

			// Hoisted packages where app/node_modules/<pkg>.tsx is probed before root node_modules/<pkg>/src/*.ts must not trigger a second traced lookup.
			hoistReadsDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(hoistReadsDir); err == nil {
				hoistReadsDir = resolved
			}
			writeHoistRead := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(hoistReadsDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeHoistRead("app/package.json", `{"name":"hoist-reads-app","type":"module","imports":{"#api/*":"ui-*"}}`)
			writeHoistRead("app/tsconfig.json", `{"compilerOptions":{"module":"ESNext","moduleResolution":"Bundler"},"include":["src"]}`)
			if err := os.MkdirAll(filepath.Join(hoistReadsDir, "app", "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			var hoistImportLines strings.Builder
			hoistWant := make(map[string]string, distinctCount)
			for i := range distinctCount {
				name := fmt.Sprintf("m%02d", i)
				writeHoistRead("node_modules/ui-"+name+"/package.json", `{"name":"ui-`+name+`","exports":"./src/`+name+`.ts"}`)
				hoistWant["#api/"+name] = writeHoistRead("node_modules/ui-"+name+"/src/"+name+".ts", "export const x = 1;")
				writeHoistRead("node_modules/ui-"+name+"/src/"+name+".d.ts", "export declare const x: number;")
				fmt.Fprintf(&hoistImportLines, "import '#api/%s';\n", name)
			}
			hoistReadsEntry := writeHoistRead("app/src/index.ts", hoistImportLines.String())
			hoistCFS := &countingFS{FS: osvfs.FS()}
			hoistAppNorm := tspath.NormalizePath(filepath.Join(hoistReadsDir, "app"))
			hoistHost := hostfs.CreateCompilerHost(hoistAppNorm, hoistCFS)
			hoistComp, err := hostfs.CreateProgram(true, hoistCFS, hoistAppNorm, "tsconfig.json", hoistHost)
			if err != nil {
				t.Fatal(err)
			}
			hoistReadsProg := program.NewFromCompiler(hoistComp)
			hoistReadsCtx, hoistReadsBySpec := loadFileSources(t, hoistReadsProg, hoistReadsEntry)
			hoistCFS.readCount.Store(0)
			hoistCFS.srcTSChecks.Store(0)
			for spec, want := range hoistWant {
				got, ok := ResolveTypeScript(hoistReadsCtx, spec, hoistReadsBySpec[spec])
				if !ok || got != want {
					t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (%q, true)", spec, got, ok, want)
				}
			}
			if reads := hoistCFS.readCount.Load(); reads > distinctCount+2 {
				t.Fatalf("%d hoisted .ts exports with adjacent .d.ts triggered %d ReadFile calls, want <= %d (no second traced lookup)", distinctCount, reads, distinctCount+2)
			}
			if checks := hoistCFS.srcTSChecks.Load(); checks > 2*distinctCount+2 {
				t.Fatalf("%d hoisted .ts exports with adjacent .d.ts triggered %d .ts FileExists checks, want <= %d (no second traced lookup)", distinctCount, checks, 2*distinctCount+2)
			}
			// ResolveTypeScript must not eagerly decode dependency manifests, and packagejson.Read
			// must share the cached raw manifest text without rereading disk.
			readsBeforeDecode := hoistCFS.readCount.Load()
			for i := range distinctCount {
				pkgDir := tspath.NormalizePath(filepath.Join(hoistReadsDir, "node_modules", fmt.Sprintf("ui-m%02d", i)))
				if pkg, decoded, _, ok := packagejson.ReadOrText(hoistReadsProg, pkgDir); decoded || pkg != nil || !ok {
					t.Fatalf("ReadOrText(%q) before Read = (%#v, %v, %v), want (nil, false, true)", pkgDir, pkg, decoded, ok)
				}
				if pkg := packagejson.Read(hoistReadsProg, pkgDir); pkg == nil || pkg.Field("name") != fmt.Sprintf("ui-m%02d", i) {
					t.Fatalf("packagejson.Read(%q) = %#v", pkgDir, pkg)
				}
				if !packageHasExports(hoistReadsProg, pkgDir) {
					t.Fatalf("packageHasExports(%q) after Read = false, want true", pkgDir)
				}
			}
			if extra := hoistCFS.readCount.Load() - readsBeforeDecode; extra != 0 {
				t.Fatalf("packagejson.Read after ResolveTypeScript triggered %d extra ReadFile calls, want 0", extra)
			}

			// Importing packages by name first (decoding manifests via packagejson.Read) and then
			// via subpath aliases must reuse the decoded exports field without rereading manifests.
			aliasAfterNameDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(aliasAfterNameDir); err == nil {
				aliasAfterNameDir = resolved
			}
			writeAliasAfterName := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(aliasAfterNameDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeAliasAfterName("package.json", `{"name":"alias-after-name","type":"module","imports":{"#api/*":"ui-*/entry"}}`)
			writeAliasAfterName("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext"},"include":["src"]}`)
			var aliasAfterNameLines strings.Builder
			aliasAfterNameWant := make(map[string]string, distinctCount)
			for i := range distinctCount {
				name := fmt.Sprintf("m%02d", i)
				writeAliasAfterName("node_modules/ui-"+name+"/package.json", `{"name":"ui-`+name+`","main":"./dist/index.js","exports":{"./entry":"./src/entry.ts"}}`)
				writeAliasAfterName("node_modules/ui-"+name+"/dist/index.js", "export const main = 1;")
				aliasAfterNameWant["#api/"+name] = writeAliasAfterName("node_modules/ui-"+name+"/src/entry.ts", "export const entry = 1;")
				fmt.Fprintf(&aliasAfterNameLines, "import 'ui-%s';\nimport '#api/%s';\n", name, name)
			}
			aliasAfterNameEntry := writeAliasAfterName("src/index.ts", aliasAfterNameLines.String())
			aliasAfterNameCFS := &countingFS{FS: osvfs.FS()}
			aliasAfterNameNorm := tspath.NormalizePath(aliasAfterNameDir)
			aliasAfterNameHost := hostfs.CreateCompilerHost(aliasAfterNameNorm, aliasAfterNameCFS)
			aliasAfterNameComp, err := hostfs.CreateProgram(true, aliasAfterNameCFS, aliasAfterNameNorm, "tsconfig.json", aliasAfterNameHost)
			if err != nil {
				t.Fatal(err)
			}
			aliasAfterNameProg := program.NewFromCompiler(aliasAfterNameComp)
			aliasAfterNameCtx, aliasAfterNameBySpec := loadFileSources(t, aliasAfterNameProg, aliasAfterNameEntry)
			aliasAfterNameResolver := NewImportResolver(aliasAfterNameCtx)
			for i := range distinctCount {
				spec := fmt.Sprintf("ui-m%02d", i)
				if _, ok, errMsg := aliasAfterNameResolver.Resolve(aliasAfterNameBySpec[spec]); !ok {
					t.Fatalf("Resolve(%q) failed: %s", spec, errMsg)
				}
			}
			aliasAfterNameCFS.readCount.Store(0)
			for spec, want := range aliasAfterNameWant {
				got, ok := ResolveTypeScript(aliasAfterNameCtx, spec, aliasAfterNameBySpec[spec])
				if !ok || got != want {
					t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (%q, true)", spec, got, ok, want)
				}
			}
			// Only the host package.json may be read; all dependency manifests were already decoded.
			if reads := aliasAfterNameCFS.readCount.Load(); reads > 1 {
				t.Fatalf("%d subpath aliases after name imports triggered %d ReadFile calls, want <= 1", distinctCount, reads)
			}

			// Out-of-range JSON numbers (e.g. 1e400) cause packagejson.Read to fail, but exports
			// blocking on physical subpath files must remain identical regardless of import order.
			bigNumDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(bigNumDir); err == nil {
				bigNumDir = resolved
			}
			writeBigNum := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(bigNumDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeBigNum("package.json", `{"name":"big-num-app","type":"module","imports":{"#api/*":"ui/*","#rule/*":"plain-pkg/*"}}`)
			writeBigNum("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext"},"include":["src"]}`)
			writeBigNum("node_modules/ui/package.json", `{"name":"ui","main":"./index.js","exports":{".":"./index.js","./private":null},"metadata":{"value":1e400}}`)
			wantBigNumIndex := writeBigNum("node_modules/ui/index.js", "export const ok = 1;")
			writeBigNum("node_modules/ui/private", "blocked")
			writeBigNum("node_modules/plain-pkg/package.json", `{"name":"plain-pkg","description":"`+strings.Repeat("x", 4096)+`"}`)
			writeBigNum("node_modules/overflow-exports/package.json", `{"name":"overflow-exports","exports":1e400}`)
			writeBigNum("node_modules/underflow-exports/package.json", `{"name":"underflow-exports","exports":1e-400}`)
			var plainLines strings.Builder
			plainLines.WriteString("import 'ui';\nimport '#api/private';\n")
			plainWant := make(map[string]string, distinctCount)
			for i := range distinctCount {
				name := fmt.Sprintf("r%02d", i)
				plainWant["#rule/"+name] = writeBigNum("node_modules/plain-pkg/"+name, "plain")
				fmt.Fprintf(&plainLines, "import '#rule/%s';\n", name)
			}
			bigNumEntry := writeBigNum("src/index.ts", plainLines.String())

			for _, nameFirst := range []bool{false, true} {
				bigProg := loadTSProgram(t, bigNumDir, "tsconfig.json")
				bigCtx, bigBySpec := loadFileSources(t, bigProg, bigNumEntry)
				bigResolver := NewImportResolver(bigCtx)
				if nameFirst {
					if got, ok, errMsg := bigResolver.Resolve(bigBySpec["ui"]); !ok || got != wantBigNumIndex {
						t.Fatalf("nameFirst=%v: Resolve(ui) = (%q, %v, %q), want (%q, true)", nameFirst, got, ok, errMsg, wantBigNumIndex)
					}
				}
				if got, ok := ResolveTypeScript(bigCtx, "#api/private", bigBySpec["#api/private"]); ok || got != "" {
					t.Fatalf("nameFirst=%v: ResolveTypeScript(#api/private) = (%q, %v), want (\"\", false)", nameFirst, got, ok)
				}
				if !nameFirst {
					if got, ok, errMsg := bigResolver.Resolve(bigBySpec["ui"]); !ok || got != wantBigNumIndex {
						t.Fatalf("nameFirst=%v: Resolve(ui) = (%q, %v, %q), want (%q, true)", nameFirst, got, ok, errMsg, wantBigNumIndex)
					}
				}
				for spec, want := range plainWant {
					if got, ok := ResolveTypeScript(bigCtx, spec, bigBySpec[spec]); !ok || got != want {
						t.Fatalf("nameFirst=%v: ResolveTypeScript(%q) = (%q, %v), want (%q, true)", nameFirst, spec, got, ok, want)
					}
				}
				overflowRoot := tspath.NormalizePath(filepath.Join(bigNumDir, "node_modules", "overflow-exports"))
				underflowRoot := tspath.NormalizePath(filepath.Join(bigNumDir, "node_modules", "underflow-exports"))
				if nameFirst {
					_ = packagejson.Read(bigProg, overflowRoot)
					_ = packagejson.Read(bigProg, underflowRoot)
				}
				if !packageHasExports(bigProg, overflowRoot) {
					t.Fatalf("nameFirst=%v: packageHasExports(1e400) = false, want true", nameFirst)
				}
				if packageHasExports(bigProg, underflowRoot) {
					t.Fatalf("nameFirst=%v: packageHasExports(1e-400) = true, want false", nameFirst)
				}
			}

			// Traced lookups that actually run (same-stem .tsx probe + adjacent .d.ts) must reuse
			// the resolver's package.json metadata cache and cache dependency manifest reads per Program.
			for _, tc := range []struct {
				name    string
				pkgJSON string
				wantDTS bool
			}{
				{
					name:    "conditional types .tsx falling back to default .js",
					pkgJSON: `{"name":"ui","exports":{"./*":{"types":"./src/*.tsx","default":"./src/*.js"}}}`,
					wantDTS: false,
				},
				{
					name:    "typesVersions trying .tsx before .ts",
					pkgJSON: `{"name":"ui","typesVersions":{"*":{"*":["./src/*.tsx","./src/*.ts"]}}}`,
					wantDTS: false,
				},
				{
					name:    "direct .jsx export with .ts and .d.ts siblings",
					pkgJSON: `{"name":"ui","exports":{"./*":"./src/*.jsx"}}`,
					wantDTS: true,
				},
			} {
				tracedDir := t.TempDir()
				if resolved, err := filepath.EvalSymlinks(tracedDir); err == nil {
					tracedDir = resolved
				}
				writeTraced := func(rel, content string) string {
					t.Helper()
					full := filepath.Join(tracedDir, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					return tspath.NormalizePath(full)
				}
				writeTraced("package.json", `{"name":"traced-app","type":"module","imports":{"#api/*":"ui/*"}}`)
				writeTraced("tsconfig.json", `{"compilerOptions":{"module":"NodeNext","moduleResolution":"NodeNext"},"include":["src"]}`)
				writeTraced("node_modules/ui/package.json", tc.pkgJSON)
				var tracedLines strings.Builder
				tracedWant := make(map[string]string, distinctCount)
				for i := range distinctCount {
					name := fmt.Sprintf("m%02d", i)
					tsPath := writeTraced("node_modules/ui/src/"+name+".ts", "export const x = 1;")
					writeTraced("node_modules/ui/src/"+name+".js", "export const x = 1;")
					dtsPath := writeTraced("node_modules/ui/src/"+name+".d.ts", "export declare const x: number;")
					if tc.wantDTS {
						tracedWant["#api/"+name] = dtsPath
					} else {
						tracedWant["#api/"+name] = tsPath
					}
					fmt.Fprintf(&tracedLines, "import '#api/%s';\n", name)
				}
				tracedEntry := writeTraced("src/index.ts", tracedLines.String())
				tracedCFS := &countingFS{FS: osvfs.FS()}
				tracedNorm := tspath.NormalizePath(tracedDir)
				tracedHost := hostfs.CreateCompilerHost(tracedNorm, tracedCFS)
				tracedComp, err := hostfs.CreateProgram(true, tracedCFS, tracedNorm, "tsconfig.json", tracedHost)
				if err != nil {
					t.Fatal(err)
				}
				tracedProg := program.NewFromCompiler(tracedComp)
				tracedCtx, tracedBySpec := loadFileSources(t, tracedProg, tracedEntry)
				tracedCFS.readCount.Store(0)
				tracedCFS.depPkgChecks.Store(0)
				for spec, want := range tracedWant {
					got, ok := ResolveTypeScript(tracedCtx, spec, tracedBySpec[spec])
					if !ok || got != want {
						t.Fatalf("%s: ResolveTypeScript(%q) = (%q, %v), want (%q, true)", tc.name, spec, got, ok, want)
					}
				}
				if reads := tracedCFS.readCount.Load(); reads > 2 {
					t.Fatalf("%s: %d distinct imports triggered %d ReadFile calls, want <= 2", tc.name, distinctCount, reads)
				}
				if pkgChecks := tracedCFS.depPkgChecks.Load(); pkgChecks > distinctCount {
					t.Fatalf("%s: %d distinct imports checked dependency package.json %d times, want <= %d (resolver must reuse package metadata on traced pass)", tc.name, distinctCount, pkgChecks, distinctCount)
				}
			}
		})

		t.Run("preserveSymlinks keeps logical paths in fallback and containingFile lookups", func(t *testing.T) {
			symDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(symDir); err == nil {
				symDir = resolved
			}
			writeSym := func(rel, content string) string {
				t.Helper()
				full := filepath.Join(symDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return tspath.NormalizePath(full)
			}
			writeSym("tsconfig.json", `{
				"compilerOptions": {
					"module": "NodeNext",
					"moduleResolution": "NodeNext",
					"preserveSymlinks": true,
					"paths": {
						"ui/*": ["./node_modules/ui/*.js"]
					}
				},
				"include": ["src"]
			}`)
			writeSym("packages/ui/button.js.d.ts", "export declare const button: number;")
			writeSym("packages/ui/icon.svg", "<svg/>")
			uiLink := filepath.Join(symDir, "node_modules", "ui")
			if err := os.MkdirAll(filepath.Dir(uiLink), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(symDir, "packages", "ui"), uiLink); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			wantLogicalSibling := writeSym("src/sibling.svg", "<svg/>")
			writeSym("packages/real-dir/entry.ts", `
				import 'ui/button';
				import 'ui/icon.svg';
				import '../sibling.svg';
			`)
			writeSym("packages/sibling.svg", "<svg/>")
			srcLink := filepath.Join(symDir, "src", "linked-dir")
			if err := os.Symlink(filepath.Join(symDir, "packages", "real-dir"), srcLink); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			linkedEntry := tspath.NormalizePath(filepath.Join(srcLink, "entry.ts"))
			symProgram := loadTSProgram(t, symDir, "tsconfig.json")
			symCtx, symSources := loadFileSources(t, symProgram, linkedEntry)
			assertTSResolved(t, symCtx, symSources, map[string]string{
				"ui/button":      tspath.NormalizePath(filepath.Join(uiLink, "button.js.d.ts")),
				"ui/icon.svg":    tspath.NormalizePath(filepath.Join(uiLink, "icon.svg")),
				"../sibling.svg": wantLogicalSibling,
			})
		})

		// Cached noPathsResolver must not strongly retain *compiler.Program.
		t.Run("noPathsResolver does not pin compiler.Program", func(t *testing.T) {
			normDir := tspath.NormalizePath(tmpDir)
			weakRef := func() weak.Pointer[compiler.Program] {
				gcHost := hostfs.CreateCompilerHost(normDir, osvfs.FS())
				gcCompiler, err := hostfs.CreateProgram(true, osvfs.FS(), normDir, "tsconfig.json", gcHost)
				if err != nil {
					t.Fatal(err)
				}
				gcCtx, gcSources := loadFileSources(t, program.NewFromCompiler(gcCompiler), entryPath)
				// widget/sub misses paths and baseUrl, populating noPathsResolver in program.Cached.
				assertTSResolved(t, gcCtx, gcSources, map[string]string{"widget/sub": wantWidgetTypes})
				return weak.Make(gcCompiler)
			}()
			for range 10 {
				runtime.GC()
				if weakRef.Value() == nil {
					return
				}
			}
			t.Fatal("noPathsResolver pinned *compiler.Program through program.Cached")
		})

		t.Run("scoped contentMappers honor include across paths, moduleSuffixes, custom FS, #imports, HasPathAliasAt, project references, symlinks, and GC", func(t *testing.T) {
			const root = "/scoped-content-mappers"
			tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
			pkgPath := tspath.ResolvePath(root, "package.json")
			appPath := tspath.ResolvePath(root, "app.ts")
			configToml := tspath.ResolvePath(root, "config/site.native.toml")
			assetsToml := tspath.ResolvePath(root, "assets/site.native.toml")
			libTsconfig := tspath.ResolvePath(root, "lib/tsconfig.json")
			libApp := tspath.ResolvePath(root, "lib/index.ts")
			libConfigToml := tspath.ResolvePath(root, "lib/config/lib.native.toml")
			libAssetsToml := tspath.ResolvePath(root, "lib/assets/lib.native.toml")

			overlay := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
				tspath.ResolvePath(root, "node_modules/mapper/package.json"):     `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
				tspath.ResolvePath(root, "node_modules/lib-mapper/package.json"): `{"name":"lib-mapper","typescript":{"contentMapper":{"exec":["lib-mapper"]}}}`,
				tsconfigPath: `{
					"compilerOptions": {
						"noLib": true,
						"module": "esnext",
						"moduleResolution": "bundler",
						"moduleSuffixes": [".native", ""],
						"paths": {
							"#config/*": ["./config/*"],
							"#assets/*": ["./assets/*"],
							"@config/*": ["./config/*"],
							"@assets/*": ["./assets/*"]
						}
					},
					"contentMappers": [{
						"package": "mapper",
						"extensions": [".toml"],
						"include": ["config/**/*.toml"]
					}],
					"include": ["app.ts"],
					"references": [{"path": "./lib"}]
				}`,
				pkgPath: `{
					"name": "scoped-content-mappers",
					"imports": {
						"#pkg-config/*": "./config/*",
						"#pkg-assets/*": "./assets/*"
					}
				}`,
				appPath: strings.Join([]string{
					`import './lib/index';`,
					`import './lib/config/lib.toml';`,
					`import './lib/assets/lib.toml';`,
					`import '#config/site.toml';`,
					`import '#assets/site.toml';`,
					`import '@config/site.toml';`,
					`import '@assets/site.toml';`,
					`import '#pkg-config/site.toml';`,
					`import '#pkg-assets/site.toml';`,
				}, "\n"),
				configToml: "title = 'allowed'\n",
				assetsToml: "title = 'excluded'\n",
				libTsconfig: `{
					"compilerOptions": {
						"composite": true,
						"noLib": true,
						"module": "esnext",
						"moduleResolution": "bundler",
						"moduleSuffixes": [".native", ""],
						"paths": {
							"#lib-config/*": ["./config/*"],
							"#lib-assets/*": ["./assets/*"]
						}
					},
					"contentMappers": [{
						"package": "lib-mapper",
						"extensions": [".toml"],
						"include": ["config/**/*.toml"]
					}],
					"include": ["index.ts", "config/**/*.toml"]
				}`,
				libApp: strings.Join([]string{
					`import '#lib-config/lib.toml';`,
					`import '#lib-assets/lib.toml';`,
					`const reqOk = require('./config/lib.toml');`,
					`const reqBad = require('./assets/lib.toml');`,
					`export const refs = [reqOk, reqBad];`,
				}, "\n"),
				libConfigToml: "title = 'lib-allowed'\n",
				libAssetsToml: "title = 'lib-excluded'\n",
			})

			buildProg := func() (*compiler.Program, *program.Program) {
				cp, err := hostfs.CreateProgramUsingProjectReferenceSources(true, overlay, root, "tsconfig.json", hostfs.CreateCompilerHost(root, overlay))
				if err != nil {
					t.Fatalf("CreateProgramUsingProjectReferenceSources: %v", err)
				}
				return cp, program.NewFromCompiler(cp)
			}

			_, prog := buildProg()
			appCtx, appSources := loadFileSources(t, prog, appPath)
			assertTSResolved(t, appCtx, appSources, map[string]string{
				"./lib/config/lib.toml": libConfigToml,
				"#config/site.toml":     configToml,
				"@config/site.toml":     configToml,
				"#pkg-config/site.toml": configToml,
			})
			assertTSUnresolved(t, appCtx, appSources, []string{
				"./lib/assets/lib.toml",
				"#assets/site.toml",
				"@assets/site.toml",
				"#pkg-assets/site.toml",
			})

			// Cacheable custom VFS exercises fsNoPathsResolverKey (#-paths) AND tsModuleResolverKey (non-# paths).
			cachedCustomFS := &testCacheableHiddenFS{FS: overlay, key: "scoped-cacheable", hidePath: ""}
			for req, want := range map[string]string{
				"#config/site.toml": configToml,
				"@config/site.toml": configToml,
			} {
				if got, ok := ResolveTypeScriptWithFS(appCtx, cachedCustomFS, req, appSources[req]); !ok || got != want {
					t.Fatalf("ResolveTypeScriptWithFS(%q) = (%q, %v), want (%q, true)", req, got, ok, want)
				}
			}
			for _, req := range []string{"#assets/site.toml", "@assets/site.toml"} {
				if got, ok := ResolveTypeScriptWithFS(appCtx, cachedCustomFS, req, appSources[req]); ok || got != "" {
					t.Fatalf("ResolveTypeScriptWithFS(%q) = (%q, %v), want (\"\", false)", req, got, ok)
				}
			}

			// Custom VFS hiding config/site.native.toml must also apply to package.json #imports
			// without consulting or polluting the unfiltered Program cache.
			hidingFS := &testCacheableHiddenFS{FS: overlay, key: "hide-config", hidePath: configToml}
			if got, ok := ResolveTypeScriptWithFS(appCtx, hidingFS, "#pkg-config/site.toml", appSources["#pkg-config/site.toml"]); ok || got != "" {
				t.Fatalf("ResolveTypeScriptWithFS(#pkg-config/site.toml) bypassed hidingFS: (%q, %v)", got, ok)
			}
			// Unfiltered ResolveTypeScript must remain unaffected after hidingFS call.
			assertTSResolved(t, appCtx, appSources, map[string]string{"#pkg-config/site.toml": configToml})

			// HasPathAliasAt must honor scoped contentMappers too.
			if !moduleresolver.HasPathAliasAt(prog, appCtx.SourceFile, "#config/site.toml", appSources["#config/site.toml"]) {
				t.Fatal("HasPathAliasAt rejected #config/site.toml inside include")
			}
			if moduleresolver.HasPathAliasAt(prog, appCtx.SourceFile, "#assets/site.toml", appSources["#assets/site.toml"]) {
				t.Fatal("HasPathAliasAt accepted #assets/site.toml outside include")
			}

			// Referenced project redirect must use lib's scoped FileMatcher, paths, and uncollected require().
			libSF := prog.GetSourceFile(libApp)
			libCtx := program.BindContext(rule.RuleContext{SourceFile: libSF}, prog)
			libSources := map[string]modules.Source{}
			for _, ref := range modules.Collect(libSF, modules.ESModuleReferences|modules.CommonJSReferences) {
				libSources[ref.Specifier().Text()] = ref
			}
			assertTSResolved(t, libCtx, libSources, map[string]string{
				"#lib-config/lib.toml": libConfigToml,
				"./config/lib.toml":    libConfigToml,
			})
			assertTSUnresolved(t, libCtx, libSources, []string{
				"#lib-assets/lib.toml",
				"./assets/lib.toml",
			})
			if !moduleresolver.HasPathAliasAt(prog, libCtx.SourceFile, "#lib-config/lib.toml", libSources["#lib-config/lib.toml"]) {
				t.Fatal("HasPathAliasAt rejected redirected #lib-config/lib.toml inside lib include")
			}
			if moduleresolver.HasPathAliasAt(prog, libCtx.SourceFile, "#lib-assets/lib.toml", libSources["#lib-assets/lib.toml"]) {
				t.Fatal("HasPathAliasAt accepted redirected #lib-assets/lib.toml outside lib include")
			}

			// Symlinked project root: package.json #imports must keep logical pkgDir so FileMatcher matches.
			t.Run("symlinked project root preserves logical FileMatcher for #imports", func(t *testing.T) {
				baseTmp := t.TempDir()
				realProj := filepath.Join(baseTmp, "real-proj")
				linkProj := filepath.Join(baseTmp, "link-proj")
				writeRel := func(rel, content string) string {
					t.Helper()
					full := filepath.Join(realProj, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					return tspath.NormalizePath(full)
				}
				writeRel("node_modules/mapper/package.json", `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`)
				writeRel("package.json", `{"name":"sym-root","imports":{"#pkg-config/*":"./config/*","#pkg-assets/*":"./assets/*"}}`)
				writeRel("tsconfig.json", `{
					"compilerOptions": {
						"noLib": true,
						"module": "esnext",
						"moduleResolution": "bundler",
						"moduleSuffixes": [".native", ""]
					},
					"contentMappers": [{
						"package": "mapper",
						"extensions": [".toml"],
						"include": ["config/**/*.toml"]
					}],
					"include": ["app.ts"]
				}`)
				writeRel("app.ts", "import '#pkg-config/site.toml';\nimport '#pkg-assets/site.toml';\n")
				wantRealConfig := writeRel("config/site.native.toml", "title = 'ok'\n")
				if resolved, err := filepath.EvalSymlinks(wantRealConfig); err == nil {
					wantRealConfig = tspath.NormalizePath(resolved)
				}
				writeRel("assets/site.native.toml", "title = 'excluded'\n")
				if err := os.Symlink(realProj, linkProj); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				symProg := loadTSProgram(t, linkProj, "tsconfig.json")
				symCtx, symSources := loadFileSources(t, symProg, tspath.NormalizePath(filepath.Join(linkProj, "app.ts")))
				assertTSResolved(t, symCtx, symSources, map[string]string{"#pkg-config/site.toml": wantRealConfig})
				assertTSUnresolved(t, symCtx, symSources, []string{"#pkg-assets/site.toml"})
			})

			// Symlinked node_modules target in paths: ResolveTypeScript and HasPathAliasAt must
			// evaluate FileMatcher against the dereferenced realpath, matching tsgo's shouldResolveSymlink.
			t.Run("symlinked node_modules paths alias evaluates FileMatcher against realpath", func(t *testing.T) {
				for _, tc := range []struct {
					name        string
					includeGlob string
					wantMatch   bool
				}{
					{name: "include matches realpath", includeGlob: "packages/lib/**/*.toml", wantMatch: true},
					{name: "include only matches symlink path", includeGlob: "node_modules/@scope/lib/**/*.toml", wantMatch: false},
				} {
					t.Run(tc.name, func(t *testing.T) {
						wsDir := t.TempDir()
						if resolved, err := filepath.EvalSymlinks(wsDir); err == nil {
							wsDir = resolved
						}
						writeWS := func(rel, content string) string {
							t.Helper()
							full := filepath.Join(wsDir, filepath.FromSlash(rel))
							if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
								t.Fatal(err)
							}
							if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
								t.Fatal(err)
							}
							return tspath.NormalizePath(full)
						}
						writeWS("node_modules/mapper/package.json", `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`)
						wantReal := writeWS("packages/lib/site.native.toml", "title = 'pkg'\n")
						wantDTS := writeWS("packages/lib/foo.native.d.ts", "export declare const foo: number;\n")
						writeWS("packages/lib/foo.native.js", "export const foo = 1;\n")
						writeWS("packages/lib/data.native.json", "{\"ok\":true}\n")
						writeWS("dir-pkg/package.json", `{"main":"./node_modules/dep/site.toml"}`)
						writeWS("tsconfig.json", fmt.Sprintf(`{
							"compilerOptions": {
								"noLib": true,
								"module": "esnext",
								"moduleResolution": "bundler",
								"resolveJsonModule": false,
								"moduleSuffixes": [".native", ""],
								"paths": {
									"#pkg/*": ["./node_modules/@scope/lib/*"],
									"#dir-alias": ["./dir-pkg"],
									"@dir-alias": ["./dir-pkg"]
								}
							},
							"contentMappers": [{
								"package": "mapper",
								"extensions": [".toml"],
								"include": [%q]
							}],
							"include": ["app.ts"]
						}`, tc.includeGlob))
						entry := writeWS("app.ts", "import '#pkg/site.toml';\nimport '#pkg/foo.js';\nimport '#pkg/data.json';\nimport '#dir-alias';\nimport '@dir-alias';\n")
						scopeDir := filepath.Join(wsDir, "node_modules", "@scope")
						if err := os.MkdirAll(scopeDir, 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(filepath.Join(wsDir, "packages", "lib"), filepath.Join(scopeDir, "lib")); err != nil {
							t.Skipf("symlinks unavailable: %v", err)
						}
						dirPkgNM := filepath.Join(wsDir, "dir-pkg", "node_modules")
						if err := os.MkdirAll(dirPkgNM, 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(filepath.Join(wsDir, "packages", "lib"), filepath.Join(dirPkgNM, "dep")); err != nil {
							t.Skipf("symlinks unavailable: %v", err)
						}
						wsProg := loadTSProgram(t, wsDir, "tsconfig.json")
						wsCtx, wsSources := loadFileSources(t, wsProg, entry)
						// .js must resolve to .d.ts ahead of .js, and resolveJsonModule:false must reject .json.
						assertTSResolved(t, wsCtx, wsSources, map[string]string{"#pkg/foo.js": wantDTS})
						if moduleresolver.HasPathAliasAt(wsProg, wsCtx.SourceFile, "#pkg/data.json", wsSources["#pkg/data.json"]) {
							t.Fatal("HasPathAliasAt bypassed resolveJsonModule:false on symlinked node_modules paths alias")
						}
						if tc.wantMatch {
							assertTSResolved(t, wsCtx, wsSources, map[string]string{
								"#pkg/site.toml": wantReal,
								"#dir-alias":     wantReal,
								"@dir-alias":     wantReal,
							})
							for _, spec := range []string{"#pkg/site.toml", "#dir-alias", "@dir-alias"} {
								if !moduleresolver.HasPathAliasAt(wsProg, wsCtx.SourceFile, spec, wsSources[spec]) {
									t.Fatalf("HasPathAliasAt rejected realpath-included symlinked alias %q", spec)
								}
							}
						} else {
							assertTSUnresolved(t, wsCtx, wsSources, []string{"#pkg/site.toml", "#dir-alias", "@dir-alias"})
							for _, spec := range []string{"#pkg/site.toml", "#dir-alias", "@dir-alias"} {
								if moduleresolver.HasPathAliasAt(wsProg, wsCtx.SourceFile, spec, wsSources[spec]) {
									t.Fatalf("HasPathAliasAt accepted symlink-only include outside realpath for %q", spec)
								}
							}
						}
					})
				}
			})

			// Symlinked package inside a workspace must still resolve bare #imports and
			// compiler-only conditions from hoisted node_modules under its real parent.
			t.Run("symlinked package preserves hoisted node_modules lookup for bare #imports", func(t *testing.T) {
				wsDir := t.TempDir()
				if resolved, err := filepath.EvalSymlinks(wsDir); err == nil {
					wsDir = resolved
				}
				writeWS := func(rel, content string) string {
					t.Helper()
					full := filepath.Join(wsDir, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					return tspath.NormalizePath(full)
				}
				writeWS("real-parent/pkg/package.json", `{
					"name": "linked-pkg",
					"imports": {
						"#dep": "hoisted-dep",
						"#cond": {"my-cond": "hoisted-dep"}
					}
				}`)
				writeWS("real-parent/pkg/index.ts", "import '#dep';\nimport '#cond';\n")
				writeWS("real-parent/node_modules/hoisted-dep/package.json", `{"name":"hoisted-dep","exports":{".":{"my-cond":"./custom.d.ts","default":"./index.d.ts"}}}`)
				writeWS("real-parent/node_modules/hoisted-dep/index.d.ts", "export declare const x: number;\n")
				wantCustom := writeWS("real-parent/node_modules/hoisted-dep/custom.d.ts", "export declare const y: number;\n")
				writeWS("project/tsconfig.json", `{
					"compilerOptions": {
						"noLib": true,
						"module": "esnext",
						"moduleResolution": "bundler",
						"customConditions": ["my-cond"]
					},
					"include": ["linked-pkg/index.ts"]
				}`)
				linkPkg := filepath.Join(wsDir, "project", "linked-pkg")
				if err := os.Symlink(filepath.Join(wsDir, "real-parent", "pkg"), linkPkg); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				wsProg := loadTSProgram(t, filepath.Join(wsDir, "project"), "tsconfig.json")
				wsCtx, wsSources := loadFileSources(t, wsProg, tspath.NormalizePath(filepath.Join(linkPkg, "index.ts")))
				assertTSResolved(t, wsCtx, wsSources, map[string]string{
					"#dep":  wantCustom,
					"#cond": wantCustom,
				})
			})

			// Compiler-only conditional #imports (customConditions, types@>=5) must keep
			// relative targets anchored to the logical package directory so symlinks cannot
			// bypass scoped contentMappers include patterns, while still allowing bare
			// targets inside mixed fallback arrays / nested objects to resolve hoisted deps
			// and preserving explicit null exclusions.
			t.Run("conditional #imports keep relative targets anchored to logical contentMapper scope", func(t *testing.T) {
				for _, tc := range []struct {
					name        string
					includeGlob string
					wantRel     bool
				}{
					{name: "include matches physical dir only", includeGlob: "packages/**/*.toml", wantRel: false},
					{name: "include matches logical symlink dir", includeGlob: "src/linked/**/*.toml", wantRel: true},
				} {
					t.Run(tc.name, func(t *testing.T) {
						wsDir := t.TempDir()
						if resolved, err := filepath.EvalSymlinks(wsDir); err == nil {
							wsDir = resolved
						}
						writeWS := func(rel, content string) string {
							t.Helper()
							full := filepath.Join(wsDir, filepath.FromSlash(rel))
							if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
								t.Fatal(err)
							}
							if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
								t.Fatal(err)
							}
							return tspath.NormalizePath(full)
						}
						writeWS("node_modules/mapper/package.json", `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`)
						writeWS("packages/node_modules/hoisted-dep/package.json", `{"name":"hoisted-dep","exports":{".":{"dev":"./dev.d.ts","default":"./index.d.ts"}}}`)
						wantHoisted := writeWS("packages/node_modules/hoisted-dep/dev.d.ts", "export declare const dep: number;\n")
						writeWS("packages/node_modules/hoisted-dep/index.d.ts", "export declare const dep: number;\n")
						wantRelFile := writeWS("packages/pkg/assets/site.native.toml", "title = 'site'\n")
						writeWS("packages/pkg/package.json", `{
							"name": "pkg",
							"imports": {
								"#plain": "./assets/site.toml",
								"#cond": { "dev": "./assets/site.toml" },
								"#ver": { "types@>=5": "./assets/site.toml" },
								"#any/*": { "dev": "*" },
								"#dep/*": { "dev": "dep/*" },
								"#plain-dep/*": "dep/*",
								"#mixed": { "dev": ["./assets/site.toml", "hoisted-dep"] },
								"#nested": { "dev": { "import": "./assets/site.toml", "default": "hoisted-dep" } },
								"#dup-shadow": { "dev": { "import": "hoisted-dep", "import": "./assets/site.toml" } },
								"#dup-null": { "dev": { "import": null, "import": "./assets/site.toml", "default": "hoisted-dep" } },
								"#blocked-obj": { "dev": { "import": null, "default": "hoisted-dep" } },
								"#blocked-arr": { "dev": [null, "hoisted-dep"] }
							}
						}`)
						writeWS("packages/node_modules/site.native.toml", "title = 'hoisted-escaped'\n")
						writeWS("packages/pkg/node_modules/.keep", "")
						writeWS("packages/pkg/app.ts", strings.Join([]string{
							`import '#plain';`,
							`import '#cond';`,
							`import '#ver';`,
							`import '#any/./assets/site.toml';`,
							`import '#dep/../../assets/site.toml';`,
							`import '#dep/../../../node_modules/site.toml';`,
							`import '#plain-dep/../../assets/site.toml';`,
							`import '#mixed';`,
							`import '#nested';`,
							`import '#dup-shadow';`,
							`import '#dup-null';`,
							`import '#blocked-obj';`,
							`import '#blocked-arr';`,
						}, "\n"))
						writeWS("tsconfig.json", fmt.Sprintf(`{
							"compilerOptions": {
								"noLib": true,
								"module": "esnext",
								"moduleResolution": "bundler",
								"moduleSuffixes": [".native", ""],
								"customConditions": ["dev"]
							},
							"contentMappers": [{
								"package": "mapper",
								"extensions": [".toml"],
								"include": [%q]
							}],
							"files": ["src/linked/app.ts"]
						}`, tc.includeGlob))
						srcDir := filepath.Join(wsDir, "src")
						if err := os.MkdirAll(srcDir, 0o755); err != nil {
							t.Fatal(err)
						}
						linkDir := filepath.Join(srcDir, "linked")
						if err := os.Symlink(filepath.Join(wsDir, "packages", "pkg"), linkDir); err != nil {
							t.Skipf("symlinks unavailable: %v", err)
						}
						wsProg := loadTSProgram(t, wsDir, "tsconfig.json")
						wsCtx, wsSources := loadFileSources(t, wsProg, tspath.NormalizePath(filepath.Join(linkDir, "app.ts")))
						assertTSUnresolved(t, wsCtx, wsSources, []string{
							"#dep/../../../node_modules/site.toml",
							"#blocked-obj",
							"#blocked-arr",
						})
						if tc.wantRel {
							assertTSResolved(t, wsCtx, wsSources, map[string]string{
								"#plain":                            wantRelFile,
								"#cond":                             wantRelFile,
								"#ver":                              wantRelFile,
								"#any/./assets/site.toml":           wantRelFile,
								"#dep/../../assets/site.toml":       wantRelFile,
								"#plain-dep/../../assets/site.toml": wantRelFile,
								"#mixed":                            wantRelFile,
								"#nested":                           wantRelFile,
								"#dup-shadow":                       wantRelFile,
								"#dup-null":                         wantRelFile,
							})
						} else {
							assertTSUnresolved(t, wsCtx, wsSources, []string{
								"#plain",
								"#cond",
								"#ver",
								"#any/./assets/site.toml",
								"#dep/../../assets/site.toml",
								"#plain-dep/../../assets/site.toml",
								"#dup-shadow",
							})
							assertTSResolved(t, wsCtx, wsSources, map[string]string{
								"#mixed":    wantHoisted,
								"#nested":   wantHoisted,
								"#dup-null": wantHoisted,
							})
						}
					})
				}
			})

			// #-prefixed paths without moduleSuffixes must still run TS paths resolution
			// first when scoped contentMappers or allowArbitraryExtensions are active so
			// claimed substitutions and .d.<ext>.ts declarations beat unclaimed assets.
			t.Run("hash paths without moduleSuffixes honor scoped contentMappers and allowArbitraryExtensions", func(t *testing.T) {
				const hashRoot = "/hash-paths-no-suffixes"
				hashOverlay := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
					tspath.ResolvePath(hashRoot, "node_modules/mapper/package.json"): `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
					tspath.ResolvePath(hashRoot, "tsconfig.json"): `{
						"compilerOptions": {
							"noLib": true,
							"module": "esnext",
							"moduleResolution": "bundler",
							"allowArbitraryExtensions": true,
							"paths": {
								"#cfg/*": ["./outside/*", "./config/*"],
								"#decl/*": ["./outside/*"]
							}
						},
						"contentMappers": [{
							"package": "mapper",
							"extensions": [".toml"],
							"include": ["config/**/*.toml"]
						}],
						"include": ["app.ts"]
					}`,
					tspath.ResolvePath(hashRoot, "app.ts"):                  "import '#cfg/site.toml';\nimport '#decl/other.toml';\n",
					tspath.ResolvePath(hashRoot, "outside/site.toml"):       "title = 'unclaimed'\n",
					tspath.ResolvePath(hashRoot, "config/site.toml"):        "title = 'claimed'\n",
					tspath.ResolvePath(hashRoot, "outside/other.toml"):      "title = 'unclaimed'\n",
					tspath.ResolvePath(hashRoot, "outside/other.d.toml.ts"): "export declare const title: string;\n",
				})
				cp, err := hostfs.CreateProgram(true, hashOverlay, hashRoot, "tsconfig.json", hostfs.CreateCompilerHost(hashRoot, hashOverlay))
				if err != nil {
					t.Fatalf("CreateProgram: %v", err)
				}
				hashProg := program.NewFromCompiler(cp)
				hashCtx, hashSources := loadFileSources(t, hashProg, tspath.ResolvePath(hashRoot, "app.ts"))
				assertTSResolved(t, hashCtx, hashSources, map[string]string{
					"#cfg/site.toml":   tspath.ResolvePath(hashRoot, "config/site.toml"),
					"#decl/other.toml": tspath.ResolvePath(hashRoot, "outside/other.d.toml.ts"),
				})
			})

			// Caching resolvers across root, redirect, #imports, and cacheableFS must not pin *compiler.Program.
			weakRef := func() weak.Pointer[compiler.Program] {
				gcCompiler, gcProg := buildProg()
				gcAppCtx, gcAppSources := loadFileSources(t, gcProg, appPath)
				gcLibCtx, gcLibSources := loadFileSources(t, gcProg, libApp)
				assertTSResolved(t, gcAppCtx, gcAppSources, map[string]string{
					"#config/site.toml":     configToml,
					"#pkg-config/site.toml": configToml,
				})
				assertTSUnresolved(t, gcAppCtx, gcAppSources, []string{"#assets/site.toml"})
				assertTSResolved(t, gcLibCtx, gcLibSources, map[string]string{"#lib-config/lib.toml": libConfigToml})
				gcCacheFS := &testCacheableHiddenFS{FS: overlay, key: "gc-cacheable"}
				_, _ = ResolveTypeScriptWithFS(gcAppCtx, gcCacheFS, "#config/site.toml", gcAppSources["#config/site.toml"])
				_, _ = ResolveTypeScriptWithFS(gcAppCtx, gcCacheFS, "@config/site.toml", gcAppSources["@config/site.toml"])
				return weak.Make(gcCompiler)
			}()
			for range 10 {
				runtime.GC()
				if weakRef.Value() == nil {
					return
				}
			}
			t.Fatal("scoped contentMapper resolvers pinned *compiler.Program through program.Cached")
		})
	})
}

type testCacheableHiddenFS struct {
	vfs.FS
	key      string
	hidePath string
}

func (f *testCacheableHiddenFS) fsCacheKey() any { return f.key }

func (f *testCacheableHiddenFS) FileExists(p tspath.RootedFilePath) bool {
	if f.hidePath != "" && tspath.ComparePaths(p.AsString(), f.hidePath, f.CaseSensitivity()) == 0 {
		return false
	}
	return f.FS.FileExists(p)
}

func (f *testCacheableHiddenFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	if f.hidePath != "" && tspath.ComparePaths(p.AsString(), f.hidePath, f.CaseSensitivity()) == 0 {
		return "", false
	}
	return f.FS.ReadFile(p)
}

func TestExportMapMergeFromPreservesPreallocation(t *testing.T) {
	t.Parallel()

	const localCount = 1000
	dst := &ExportMap{
		exports: make(map[string]*ExportMeta, localCount),
		names:   make([]string, 0, localCount),
	}
	initialMapPtr := reflect.ValueOf(dst.exports).Pointer()
	initialNamesCap := cap(dst.names)

	starDep := newExportMap()
	starDep.set("fromStar", &ExportMeta{})

	dst.mergeFrom(starDep, false, nil)
	if gotPtr := reflect.ValueOf(dst.exports).Pointer(); gotPtr != initialMapPtr {
		t.Fatalf("mergeFrom replaced preallocated exports map (%#x -> %#x)", initialMapPtr, gotPtr)
	}
	if gotCap := cap(dst.names); gotCap != initialNamesCap {
		t.Fatalf("mergeFrom changed preallocated names capacity (%d -> %d)", initialNamesCap, gotCap)
	}

	for i := range localCount - 1 {
		dst.set(fmt.Sprintf("local_%04d", i), &ExportMeta{})
	}
	if gotLen := len(dst.exports); gotLen != localCount {
		t.Fatalf("exports len = %d, want %d", gotLen, localCount)
	}
	if gotPtr := reflect.ValueOf(dst.exports).Pointer(); gotPtr != initialMapPtr {
		t.Fatalf("filling within preallocated capacity replaced map (%#x -> %#x)", initialMapPtr, gotPtr)
	}
	if gotCap := cap(dst.names); gotCap != initialNamesCap {
		t.Fatalf("filling within preallocated capacity grew names slice (%d -> %d)", initialNamesCap, gotCap)
	}

	// Trailing export * adding 1 entry after names capacity is full must keep the
	// populated 1,000-entry map instead of copying all 1,000 entries, while
	// allowing the names slice to grow independently.
	trailingStar := newExportMap()
	trailingStar.set("trailingStar", &ExportMeta{})
	dst.mergeFrom(trailingStar, false, nil)
	if gotLen := len(dst.exports); gotLen != localCount+1 {
		t.Fatalf("exports len after trailing star = %d, want %d", gotLen, localCount+1)
	}
	if gotNamesLen := len(dst.names); gotNamesLen != localCount+1 {
		t.Fatalf("names len after trailing star = %d, want %d", gotNamesLen, localCount+1)
	}
	if gotPtr := reflect.ValueOf(dst.exports).Pointer(); gotPtr != initialMapPtr {
		t.Fatalf("trailing 1-entry mergeFrom copied populated exports map (%#x -> %#x)", initialMapPtr, gotPtr)
	}
}

func TestModuleSettingsKeySeparatesExportExtensionsAndParsers(t *testing.T) {
	t.Parallel()

	defaultKey := moduleSettingsKey(nil)
	nilExtsKey := moduleSettingsKey(map[string]interface{}{"import/extensions": nil})
	parsersOnlyKey := moduleSettingsKey(map[string]interface{}{
		"import/parsers": map[string]interface{}{"custom": []interface{}{".js"}},
	})
	if defaultKey != nilExtsKey || defaultKey != parsersOnlyKey {
		t.Fatalf("unrestricted extension settings produced distinct keys: %q vs %q vs %q", defaultKey, nilExtsKey, parsersOnlyKey)
	}

	emptyKey := moduleSettingsKey(map[string]interface{}{"import/extensions": []interface{}{}})
	tsOnlyKey := moduleSettingsKey(map[string]interface{}{"import/extensions": []interface{}{".ts"}})
	tsAndJSKey := moduleSettingsKey(map[string]interface{}{
		"import/extensions": []interface{}{".ts"},
		"import/parsers":    map[string]interface{}{"a": []interface{}{".js"}, "b": []interface{}{".jsx"}},
	})
	tsAndJSReorderedKey := moduleSettingsKey(map[string]interface{}{
		"import/extensions": []string{".jsx", ".ts"},
		"import/parsers":    map[string]interface{}{"other": []string{".js"}},
	})

	if tsAndJSKey != tsAndJSReorderedKey {
		t.Fatalf("equivalent allowed extension sets produced different keys: %q vs %q", tsAndJSKey, tsAndJSReorderedKey)
	}
	distinct := []string{defaultKey, emptyKey, tsOnlyKey, tsAndJSKey}
	for i, key := range distinct {
		for j := range i {
			if key == distinct[j] {
				t.Fatalf("distinct extension configs %d and %d collided on key %q", i, j, key)
			}
		}
	}
}

type fixedCaseFS struct {
	vfs.FS
	cs tspath.CaseSensitivity
}

func (f fixedCaseFS) CaseSensitivity() tspath.CaseSensitivity { return f.cs }

func TestIsExternalResolvedPathInPackagePortable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		settings     map[string]interface{}
		packagePath  string
		resolvedPath string
		cs           tspath.CaseSensitivity
		want         bool
	}{
		{
			name:         "inside package on POSIX",
			packagePath:  "/repo/app",
			resolvedPath: "/repo/app/src/util.ts",
			cs:           tspath.CaseSensitive,
			want:         false,
		},
		{
			name:         "inside node_modules on POSIX",
			packagePath:  "/repo/app",
			resolvedPath: "/repo/app/node_modules/pkg/index.js",
			cs:           tspath.CaseSensitive,
			want:         true,
		},
		{
			name:         "outside package on POSIX",
			packagePath:  "/repo/packages/app",
			resolvedPath: "/repo/packages/shared/util.ts",
			cs:           tspath.CaseSensitive,
			want:         true,
		},
		{
			name:         "sibling prefix directory is outside package",
			packagePath:  "/repo/app",
			resolvedPath: "/repo/application/src/util.ts",
			cs:           tspath.CaseSensitive,
			want:         true,
		},
		{
			name:         "leading double-dot filename inside package is internal",
			packagePath:  "/repo/app",
			resolvedPath: "/repo/app/..util.ts",
			cs:           tspath.CaseSensitive,
			want:         false,
		},
		{
			name:         "Windows cross-drive path is external (case-insensitive)",
			packagePath:  "C:/App",
			resolvedPath: "D:/ext/pkg/index.js",
			cs:           tspath.CaseInsensitive,
			want:         true,
		},
		{
			name:         "Windows cross-drive path is external (case-sensitive)",
			packagePath:  "C:/App",
			resolvedPath: "D:/ext/pkg/index.js",
			cs:           tspath.CaseSensitive,
			want:         true,
		},
		{
			name:         "Windows same-package differing case is internal on case-insensitive host",
			packagePath:  "C:/App",
			resolvedPath: "C:/app/src/util.ts",
			cs:           tspath.CaseInsensitive,
			want:         false,
		},
		{
			name:         "Windows same-package differing case with backslashes is internal on case-insensitive host",
			packagePath:  `C:\App`,
			resolvedPath: `c:\app\src\util.ts`,
			cs:           tspath.CaseInsensitive,
			want:         false,
		},
		{
			name:         "Windows same-package node_modules differing case is external on case-insensitive host",
			packagePath:  "C:/App",
			resolvedPath: "c:/app/NODE_MODULES/pkg/index.js",
			cs:           tspath.CaseInsensitive,
			want:         true,
		},
		{
			name:         "Windows drive letter case differs only is internal even on case-sensitive host",
			packagePath:  "C:/App",
			resolvedPath: "c:/App/src/util.ts",
			cs:           tspath.CaseSensitive,
			want:         false,
		},
		{
			name:         "case-sensitive host treats directory case mismatch as outside",
			packagePath:  "/App",
			resolvedPath: "/app/src/util.ts",
			cs:           tspath.CaseSensitive,
			want:         true,
		},
		{
			name:         "custom external folder inside package",
			settings:     map[string]interface{}{"import/external-module-folders": []interface{}{"vendor"}},
			packagePath:  "C:/App",
			resolvedPath: "C:/app/Vendor/lib/index.js",
			cs:           tspath.CaseInsensitive,
			want:         true,
		},
		{
			name:         "empty external folder classifies all package files as external",
			settings:     map[string]interface{}{"import/external-module-folders": []interface{}{""}},
			packagePath:  "/repo/app",
			resolvedPath: "/repo/app/src/util.ts",
			cs:           tspath.CaseSensitive,
			want:         true,
		},
		{
			name:         "explicit empty folder list keeps package node_modules internal",
			settings:     map[string]interface{}{"import/external-module-folders": []interface{}{}},
			packagePath:  "/repo/app",
			resolvedPath: "/repo/app/node_modules/pkg/index.js",
			cs:           tspath.CaseSensitive,
			want:         false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			compiled := compileModuleSettings(tc.settings)
			if got := compiled.isExternalResolvedPathInPackage(tc.packagePath, tc.resolvedPath, tc.cs); got != tc.want {
				t.Fatalf("isExternalResolvedPathInPackage(%q, %q, %v) = %v, want %v", tc.packagePath, tc.resolvedPath, tc.cs, got, tc.want)
			}
		})
	}
}

func TestIsExternalResolvedImportUsesProgramCaseSensitivity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		cs   tspath.CaseSensitivity
		want bool
	}{
		{"case-insensitive host keeps differing-case package file internal", tspath.CaseInsensitive, false},
		{"case-sensitive host treats differing-case path as external", tspath.CaseSensitive, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := "/App"
			entry := tspath.ResolvePath(root, "src/index.ts")
			baseFS := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
				tspath.ResolvePath(root, "package.json"): `{"name":"my-app"}`,
				entry:                                    `import util from "alias-util";`,
			})
			fsys := fixedCaseFS{FS: baseFS, cs: tc.cs}
			p, err := program.NewFromRoots(program.RootOptions{
				Host:            hostfs.CreateCompilerHost(root, fsys),
				CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
				RootFileNames:   []string{entry},
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(entry)}, p)
			compiled := compileModuleSettings(nil)
			if got := compiled.IsExternalResolvedImport(ctx, "alias-util", "/app/src/util.ts"); got != tc.want {
				t.Fatalf("IsExternalResolvedImport = %v, want %v", got, tc.want)
			}
			// Relative and internal-regex specifiers stay internal regardless of resolved path.
			if compiled.IsExternalResolvedImport(ctx, "./util", "/other/util.ts") {
				t.Fatal("relative specifier classified as external")
			}
			withInternal := compileModuleSettings(map[string]interface{}{"import/internal-regex": "^alias-"})
			if withInternal.IsExternalResolvedImport(ctx, "alias-util", "/other/util.ts") {
				t.Fatal("internal-regex specifier classified as external")
			}
		})
	}
}

func TestRelativePathFromDirectory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		fromDir string
		target  string
		cs      tspath.CaseSensitivity
		wantRel string
		wantOK  bool
	}{
		{
			name:    "case-insensitive alias to sibling stays in same directory",
			fromDir: "/Case-App/src",
			target:  "/case-app/src/sibling.ts",
			cs:      tspath.CaseInsensitive,
			wantRel: "sibling.ts",
			wantOK:  true,
		},
		{
			name:    "case-insensitive alias to parent still reports parent traversal",
			fromDir: "/Case-App/src",
			target:  "/case-app/parent.ts",
			cs:      tspath.CaseInsensitive,
			wantRel: "../parent.ts",
			wantOK:  true,
		},
		{
			name:    "case-sensitive differing directory case traverses up",
			fromDir: "/Case-App/src",
			target:  "/case-app/src/sibling.ts",
			cs:      tspath.CaseSensitive,
			wantRel: "../../case-app/src/sibling.ts",
			wantOK:  true,
		},
		{
			name:    "Windows drive letter case differs only is same directory even when case-sensitive",
			fromDir: "C:/App/src",
			target:  "c:/App/src/sibling.ts",
			cs:      tspath.CaseSensitive,
			wantRel: "sibling.ts",
			wantOK:  true,
		},
		{
			name:    "Windows backslashes normalize to forward slashes",
			fromDir: `C:\Case-App\src`,
			target:  `c:\case-app\parent.ts`,
			cs:      tspath.CaseInsensitive,
			wantRel: "../parent.ts",
			wantOK:  true,
		},
		{
			name:    "Windows cross-drive paths have no relative path",
			fromDir: "C:/App/src",
			target:  "D:/App/src/sibling.ts",
			cs:      tspath.CaseInsensitive,
			wantRel: "",
			wantOK:  false,
		},
		{
			name:    "mixed absolute and relative paths return false without panicking",
			fromDir: "/App/src",
			target:  "sibling.ts",
			cs:      tspath.CaseSensitive,
			wantRel: "",
			wantOK:  false,
		},
		{
			name:    "empty path returns false",
			fromDir: "",
			target:  "/App/src/sibling.ts",
			cs:      tspath.CaseSensitive,
			wantRel: "",
			wantOK:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotRel, gotOK := relativePathFromDirectory(tc.fromDir, tc.target, tc.cs)
			if gotRel != tc.wantRel || gotOK != tc.wantOK {
				t.Fatalf("relativePathFromDirectory(%q, %q, %v) = (%q, %v), want (%q, %v)", tc.fromDir, tc.target, tc.cs, gotRel, gotOK, tc.wantRel, tc.wantOK)
			}
		})
	}
}

func TestPlatformRelativePath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		basePath     string
		relativePath string
		want         string
	}{
		{
			name:         "Windows drive with forward slashes uses backslash separator",
			basePath:     "C:/app/src",
			relativePath: "../parent.js",
			want:         `..\parent.js`,
		},
		{
			name:         "Windows drive with backslashes uses backslash separator",
			basePath:     `C:\app\src`,
			relativePath: "../../shared/parent.js",
			want:         `..\..\shared\parent.js`,
		},
		{
			name:         "Windows UNC root uses backslash separator",
			basePath:     "//server/share/src",
			relativePath: "../parent.js",
			want:         `..\parent.js`,
		},
		{
			name:         "POSIX root keeps forward slashes",
			basePath:     "/app/src",
			relativePath: "../parent.js",
			want:         "../parent.js",
		},
		{
			name:         "relative base follows host separator",
			basePath:     "app/src",
			relativePath: "../parent.js",
			want:         filepath.FromSlash("../parent.js"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := PlatformRelativePath(tc.basePath, tc.relativePath); got != tc.want {
				t.Fatalf("PlatformRelativePath(%q, %q) = %q, want %q", tc.basePath, tc.relativePath, got, tc.want)
			}
		})
	}
}

func TestSettingsForEnvironmentCache(t *testing.T) {
	t.Parallel()

	// Empty or unrelated settings return the read-only default singleton.
	if got := SettingsFor(rule.RuleContext{}); got != defaultModuleSettings {
		t.Fatal("empty settings did not return defaultModuleSettings singleton")
	}
	unrelatedEnv := &rule.RuleEnvironment{Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18"}}}
	unrelatedCtx := rule.RuleContext{Settings: unrelatedEnv.Settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", unrelatedEnv))
	if got := SettingsFor(unrelatedCtx); got != defaultModuleSettings {
		t.Fatal("non-import settings did not return defaultModuleSettings singleton")
	}

	// Bound RuleEnvironment reuses one compiled *ModuleSettings across files and goroutines.
	env1 := &rule.RuleEnvironment{Settings: map[string]interface{}{
		"import/internal-regex": "^@app/",
		"import/core-modules":   []interface{}{"virtual:mod"},
	}}
	env2 := &rule.RuleEnvironment{Settings: map[string]interface{}{
		"import/internal-regex": "^@other/",
	}}

	ctx1a := rule.RuleContext{Settings: env1.Settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env1))
	ctx1b := rule.RuleContext{Settings: env1.Settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env1))
	ctx2 := rule.RuleContext{Settings: env2.Settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env2))

	first := SettingsFor(ctx1a)
	if !first.IsInternalSpecifier("@app/x") || !first.IsConfiguredCoreModule("virtual:mod") {
		t.Fatal("compiled settings did not preserve import/internal-regex and import/core-modules")
	}
	if second := SettingsFor(ctx1b); second != first {
		t.Fatal("same RuleEnvironment across files did not reuse *ModuleSettings")
	}
	other := SettingsFor(ctx2)
	if other == first || !other.IsInternalSpecifier("@other/x") || other.IsInternalSpecifier("@app/x") {
		t.Fatal("different RuleEnvironments must not share *ModuleSettings")
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 16 {
				c := rule.RuleContext{Settings: env1.Settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env1))
				if got := SettingsFor(c); got != first {
					t.Errorf("concurrent SettingsFor returned different pointer")
				}
			}
		})
	}
	wg.Wait()
}

func TestImportResolverPerFileCacheAndExternalReadTracker(t *testing.T) {
	t.Parallel()

	root := tspath.NormalizePath(t.TempDir())
	entryPath := tspath.ResolvePath(root, "src/index.ts")
	depPath := tspath.ResolvePath(root, "src/dep.ts")
	dualESM := tspath.ResolvePath(root, "node_modules/dual/esm.mjs")
	dualCJS := tspath.ResolvePath(root, "node_modules/dual/cjs.cjs")

	overlay := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
		tspath.ResolvePath(root, "tsconfig.json"): `{
			"compilerOptions": {
				"module": "nodenext",
				"moduleResolution": "nodenext"
			},
			"include": ["src/**/*.ts"]
		}`,
		tspath.ResolvePath(root, "package.json"): `{"type":"module"}`,
		entryPath: strings.Join([]string{
			`import "./dep";`,
			`import "dual";`,
			`import "fs";`,
			`import "virtual:core";`,
			`const c = require("dual");`,
			`export { c };`,
		}, "\n") + "\n",
		depPath: `export const dep = 1;`,
		tspath.ResolvePath(root, "node_modules/dual/package.json"): `{
			"name": "dual",
			"exports": {
				".": {
					"import": "./esm.mjs",
					"require": "./cjs.cjs"
				}
			}
		}`,
		dualESM: `export const mode = "esm";`,
		dualCJS: `module.exports = { mode: "cjs" };`,
	})
	fs := &countingFS{FS: overlay}
	host := hostfs.CreateCompilerHost(root, fs)
	rawProg, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	baseProg := program.NewFromCompiler(rawProg)
	sf := baseProg.GetSourceFile(entryPath)
	if sf == nil {
		t.Fatalf("missing source file %s", entryPath)
	}
	refs := modules.Collect(sf, modules.ESModuleReferences|modules.CommonJSReferences)
	var depSrc, dualESMSrc, dualCJSSrc, fsSrc, coreSrc modules.Source
	for _, ref := range refs {
		spec := ref.Specifier()
		if spec == nil {
			continue
		}
		switch {
		case spec.Text() == "./dep":
			depSrc = ref
		case spec.Text() == "dual" && ref.Kind() == modules.ModuleReferenceImport:
			dualESMSrc = ref
		case spec.Text() == "dual" && ref.Kind() == modules.ModuleReferenceRequire:
			dualCJSSrc = ref
		case spec.Text() == "fs":
			fsSrc = ref
		case spec.Text() == "virtual:core":
			coreSrc = ref
		}
	}
	if depSrc.Specifier() == nil || dualESMSrc.Specifier() == nil || dualCJSSrc.Specifier() == nil || fsSrc.Specifier() == nil || coreSrc.Specifier() == nil {
		t.Fatalf("failed to collect expected syntax references from %s", entryPath)
	}

	settings := map[string]any{
		"import/core-modules": []any{"virtual:core"},
		"import/resolver": map[string]any{
			"node":       map[string]any{"preserveSymlinks": false},
			"typescript": map[string]any{},
		},
	}
	env := &rule.RuleEnvironment{Settings: settings}
	fc := rule.NewFileCacheWithEnvironment(root, env)

	// 1. Core modules and Node builtins must not mark ExternalReadTracker.
	var builtinTracker program.ExternalReadTracker
	builtinCtx := program.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings:   settings,
	}, baseProg.WithExternalReadTracker(&builtinTracker)).WithFileCache(fc)
	builtinResolver := NewImportResolver(builtinCtx)
	if path, ok, errMsg := builtinResolver.Resolve(coreSrc); !ok || path != "" || errMsg != "" {
		t.Fatalf("Resolve(virtual:core) = (%q, %v, %q), want (\"\", true, \"\")", path, ok, errMsg)
	}
	if path, ok, errMsg := builtinResolver.Resolve(fsSrc); !ok || path != "" || errMsg != "" {
		t.Fatalf("Resolve(fs) = (%q, %v, %q), want (\"\", true, \"\")", path, ok, errMsg)
	}
	if builtinTracker.ObservedExternalFS() {
		t.Fatal("resolving core module / builtin unexpectedly marked ObservedExternalFS")
	}

	// 2. Per-file caching across distinct ImportResolver instances + realContainingFile deduplication.
	var firstTracker program.ExternalReadTracker
	ctx1 := program.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings:   settings,
	}, baseProg.WithExternalReadTracker(&firstTracker)).WithFileCache(fc)

	fs.realpathCalls.Store(0)
	r1 := NewImportResolver(ctx1)
	gotDep1, ok, errMsg := r1.Resolve(depSrc)
	if !ok || errMsg != "" || gotDep1 != depPath {
		t.Fatalf("r1.Resolve(./dep) = (%q, %v, %q), want (%q, true, \"\")", gotDep1, ok, errMsg, depPath)
	}
	if !firstTracker.ObservedProgram() || !firstTracker.ObservedExternalFS() {
		t.Fatalf("first resolve must record Program & ExternalFS reads (prog=%v ext=%v)", firstTracker.ObservedProgram(), firstTracker.ObservedExternalFS())
	}
	realpathAfterFirst := fs.realpathCalls.Load()
	if realpathAfterFirst == 0 {
		t.Fatal("expected initial realContainingFile lookup to call Realpath")
	}

	// Second resolver instance on the same FileCache hits cache with zero VFS probes.
	beforeFiles := fs.fileChecks.Load()
	beforeDirs := fs.dirChecks.Load()
	beforeReads := fs.readCount.Load()
	beforeRealpath := fs.realpathCalls.Load()

	r2 := NewImportResolver(ctx1)
	gotDep2, ok, errMsg := r2.Resolve(depSrc)
	if !ok || errMsg != "" || gotDep2 != depPath {
		t.Fatalf("r2.Resolve(./dep) = (%q, %v, %q), want (%q, true, \"\")", gotDep2, ok, errMsg, depPath)
	}
	if fs.fileChecks.Load() != beforeFiles || fs.dirChecks.Load() != beforeDirs ||
		fs.readCount.Load() != beforeReads || fs.realpathCalls.Load() != beforeRealpath {
		t.Fatalf("cached Resolve(./dep) triggered unexpected VFS calls: file=%d dir=%d read=%d realpath=%d",
			fs.fileChecks.Load()-beforeFiles, fs.dirChecks.Load()-beforeDirs,
			fs.readCount.Load()-beforeReads, fs.realpathCalls.Load()-beforeRealpath)
	}

	// ResolveTypeScript caches per (prog, name, mode, hasLiteralSpec) and separates ESM vs CJS modes.
	tsESM1, ok := ResolveTypeScript(ctx1, "dual", dualESMSrc)
	if !ok || tsESM1 != dualESM {
		t.Fatalf("ResolveTypeScript(dual, ESM) = (%q, %v), want (%q, true)", tsESM1, ok, dualESM)
	}
	tsCJS1, ok := ResolveTypeScript(ctx1, "dual", dualCJSSrc)
	if !ok || tsCJS1 != dualCJS {
		t.Fatalf("ResolveTypeScript(dual, CJS) = (%q, %v), want (%q, true)", tsCJS1, ok, dualCJS)
	}
	beforeFiles = fs.fileChecks.Load()
	beforeDirs = fs.dirChecks.Load()
	beforeReads = fs.readCount.Load()
	beforeRealpath = fs.realpathCalls.Load()
	tsESM2, ok := ResolveTypeScript(ctx1, "dual", dualESMSrc)
	if !ok || tsESM2 != dualESM {
		t.Fatalf("cached ResolveTypeScript(dual, ESM) = (%q, %v), want (%q, true)", tsESM2, ok, dualESM)
	}
	tsCJS2, ok := ResolveTypeScript(ctx1, "dual", dualCJSSrc)
	if !ok || tsCJS2 != dualCJS {
		t.Fatalf("cached ResolveTypeScript(dual, CJS) = (%q, %v), want (%q, true)", tsCJS2, ok, dualCJS)
	}
	if fs.fileChecks.Load() != beforeFiles || fs.dirChecks.Load() != beforeDirs ||
		fs.readCount.Load() != beforeReads || fs.realpathCalls.Load() != beforeRealpath {
		t.Fatalf("cached ResolveTypeScript triggered unexpected VFS calls: file=%d dir=%d read=%d realpath=%d",
			fs.fileChecks.Load()-beforeFiles, fs.dirChecks.Load()-beforeDirs,
			fs.readCount.Load()-beforeReads, fs.realpathCalls.Load()-beforeRealpath)
	}

	// ResolveNameWithFS / ResolveTypeScriptWithFS must bypass the unfiltered file cache.
	hidingFS := &testCacheableHiddenFS{FS: overlay, key: "hide-dep", hidePath: depPath}
	if hidden, ok, _ := r2.ResolveNameWithFS(hidingFS, "./dep", depSrc); ok || hidden != "" {
		t.Fatalf("ResolveNameWithFS bypassed hidingFS: (%q, %v)", hidden, ok)
	}
	if hidden, ok := ResolveTypeScriptWithFS(ctx1, hidingFS, "./dep", depSrc); ok || hidden != "" {
		t.Fatalf("ResolveTypeScriptWithFS bypassed hidingFS: (%q, %v)", hidden, ok)
	}

	// 3. Reusing the same FileCache with a distinct ExternalReadTracker still records reads.
	var secondTracker program.ExternalReadTracker
	ctx2 := program.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings:   settings,
	}, baseProg.WithExternalReadTracker(&secondTracker)).WithFileCache(fc)
	if got, ok, errMsg := NewImportResolver(ctx2).Resolve(depSrc); !ok || errMsg != "" || got != depPath {
		t.Fatalf("ctx2 Resolve(./dep) = (%q, %v, %q), want (%q, true, \"\")", got, ok, errMsg, depPath)
	}
	if !secondTracker.ObservedProgram() || !secondTracker.ObservedExternalFS() {
		t.Fatalf("distinct ExternalReadTracker must observe Program & ExternalFS reads (prog=%v ext=%v)",
			secondTracker.ObservedProgram(), secondTracker.ObservedExternalFS())
	}

	// 4. Nil FileCache retains exact uncached behavior.
	uncachedCtx := program.BindContext(rule.RuleContext{
		SourceFile: sf,
		Settings:   settings,
	}, baseProg)
	if got, ok, errMsg := NewImportResolver(uncachedCtx).Resolve(depSrc); !ok || errMsg != "" || got != depPath {
		t.Fatalf("nil-FileCache Resolve(./dep) = (%q, %v, %q), want (%q, true, \"\")", got, ok, errMsg, depPath)
	}
	if got, ok := ResolveTypeScript(uncachedCtx, "dual", dualESMSrc); !ok || got != dualESM {
		t.Fatalf("nil-FileCache ResolveTypeScript(dual, ESM) = (%q, %v), want (%q, true)", got, ok, dualESM)
	}
}

func TestResolveImportsPureFSCachesSharedAcrossPrograms(t *testing.T) {
	t.Parallel()

	root := tspath.NormalizePath(t.TempDir())
	pkgJSONPath := tspath.ResolvePath(root, "package.json")
	depPkgJSONPath := tspath.ResolvePath(root, "node_modules/ext-pkg/package.json")
	depFilePath := tspath.ResolvePath(root, "node_modules/ext-pkg/index.js")
	srcPath := tspath.ResolvePath(root, "src/index.ts")
	targetPath := tspath.ResolvePath(root, "src/local.ts")

	overlay := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
		pkgJSONPath:    `{"name":"app","type":"module","imports":{"#local":"./src/local.ts"}}`,
		depPkgJSONPath: `{"name":"ext-pkg","exports":{"./index":"./index.js"}}`,
		depFilePath:    `export const x = 1;`,
		srcPath:        `import "#local";`,
		targetPath:     `export const local = 1;`,
	})
	fs := &countingFS{FS: overlay}

	newProg := func(cwd string) *program.Program {
		p, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(cwd, fs),
			CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
			RootFileNames:   []string{srcPath},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	sharedFS := program.NewSharedFSCache()
	var t1, t2 program.ExternalReadTracker
	p1 := newProg(root).WithSharedFSCache(sharedFS).WithExternalReadTracker(&t1)
	p2 := newProg("/other-cwd").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t2)

	// 1. packageImportsKey: nearestPackageImports parses once and shares across Programs.
	ctx1 := program.BindContext(rule.RuleContext{SourceFile: p1.GetSourceFile(srcPath)}, p1)
	dir1, _, parsed1 := nearestPackageImports(ctx1, p1, nil, srcPath, p1.Options())
	if dir1 != root || parsed1 == nil || parsed1.pkgType != "module" {
		t.Fatalf("p1 nearestPackageImports = (%q, %+v), want (%q, module)", dir1, parsed1, root)
	}
	if !t1.ObservedExternalFS() {
		t.Fatal("p1 nearestPackageImports did not record external FS read")
	}

	readsAfterFirst := fs.readCount.Load()
	ctx2 := program.BindContext(rule.RuleContext{SourceFile: p2.GetSourceFile(srcPath)}, p2)
	dir2, _, parsed2 := nearestPackageImports(ctx2, p2, nil, srcPath, p2.Options())
	if dir2 != root || parsed2 != parsed1 {
		t.Fatalf("p2 nearestPackageImports did not reuse shared *parsedPackageImports (%p vs %p)", parsed2, parsed1)
	}
	if !t2.ObservedExternalFS() {
		t.Fatal("p2 nearestPackageImports did not record external FS read")
	}
	if got := fs.readCount.Load(); got != readsAfterFirst {
		t.Fatalf("p2 nearestPackageImports re-read package.json: %d -> %d", readsAfterFirst, got)
	}

	// 2. packageHasExportsKey: shared across sibling Programs with different CWDs.
	depRoot := tspath.ResolvePath(root, "node_modules/ext-pkg")
	var expT1, expT2 program.ExternalReadTracker
	ep1 := newProg(root).WithSharedFSCache(sharedFS).WithExternalReadTracker(&expT1)
	ep2 := newProg("/another-cwd").WithSharedFSCache(sharedFS).WithExternalReadTracker(&expT2)

	if !packageHasExports(ep1, depRoot) {
		t.Fatal("ep1 packageHasExports = false, want true")
	}
	if !expT1.ObservedExternalFS() {
		t.Fatal("ep1 packageHasExports did not record external FS read")
	}
	readsBeforeSecondExports := fs.readCount.Load()
	if !packageHasExports(ep2, depRoot) {
		t.Fatal("ep2 packageHasExports = false, want true")
	}
	if !expT2.ObservedExternalFS() {
		t.Fatal("ep2 packageHasExports warm hit did not propagate ObservedExternalFS")
	}
	if got := fs.readCount.Load(); got != readsBeforeSecondExports {
		t.Fatalf("ep2 packageHasExports re-read package.json: %d -> %d", readsBeforeSecondExports, got)
	}

	// 3. Separate Program without SharedFSCache sees an isolated VFS generation.
	otherOverlay := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
		depPkgJSONPath: `{"name":"ext-pkg"}`,
		srcPath:        `export {};`,
	})
	isolated, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(root, otherOverlay),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		RootFileNames:   []string{srcPath},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if packageHasExports(isolated, depRoot) {
		t.Fatal("isolated Program observed stale CachedByFS exports result")
	}
}

func TestIsExternalModuleInFolderSharedFSCache(t *testing.T) {
	t.Parallel()

	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	pkgDir := tspath.ResolvePath(root, "packages/app")
	srcPath := tspath.ResolvePath(pkgDir, "src/index.ts")
	linkedDir := tspath.ResolvePath(root, "node_modules/linked")
	linkedFile := tspath.ResolvePath(linkedDir, "index.js")
	vendorDir := tspath.ResolvePath(root, "vendor/custom")
	vendorFile := tspath.ResolvePath(vendorDir, "index.js")
	for _, dir := range []string{tspath.ResolvePath(pkgDir, "src"), linkedDir, vendorDir} {
		if err := os.MkdirAll(filepath.FromSlash(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{srcPath, linkedFile, vendorFile} {
		if err := os.WriteFile(filepath.FromSlash(file), []byte("export {};\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fs := &countingFS{FS: osvfs.FS()}
	newProg := func(cwd string) *program.Program {
		p, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(cwd, fs),
			CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
			RootFileNames:   []string{srcPath},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	sharedFS := program.NewSharedFSCache()
	var t1, t2, t3 program.ExternalReadTracker
	p1 := newProg(pkgDir).WithSharedFSCache(sharedFS).WithExternalReadTracker(&t1)
	p2 := newProg("/other-cwd").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t2)
	p3 := newProg("/third-cwd").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t3)

	defaultSettings := CompileModuleSettings(nil)
	if !defaultSettings.IsExternalModuleInFolder(p1, pkgDir, "linked/subpath", linkedFile, ExternalResolutionCacheKey{}, nil) {
		t.Fatal("p1 expected linked/subpath to be external under default folders")
	}
	if !t1.ObservedExternalFS() {
		t.Fatal("p1 did not record external FS read")
	}

	dirChecksBefore := fs.dirChecks.Load()
	fileChecksBefore := fs.fileChecks.Load()
	realpathBefore := fs.realpathCalls.Load()
	if !defaultSettings.IsExternalModuleInFolder(p2, pkgDir, "linked/other", linkedFile, ExternalResolutionCacheKey{}, nil) {
		t.Fatal("p2 expected linked/other to reuse shared external-folder match")
	}
	if !t2.ObservedExternalFS() {
		t.Fatal("p2 warm CachedByFS hit did not propagate ObservedExternalFS")
	}
	if fs.dirChecks.Load() != dirChecksBefore || fs.fileChecks.Load() != fileChecksBefore || fs.realpathCalls.Load() != realpathBefore {
		t.Fatalf("p2 re-probed VFS on warm CachedByFS hit (dir:%d->%d file:%d->%d realpath:%d->%d)",
			dirChecksBefore, fs.dirChecks.Load(), fileChecksBefore, fs.fileChecks.Load(), realpathBefore, fs.realpathCalls.Load())
	}

	// Different external-module-folders settings must not collide in SharedFSCache.
	vendorSettings := CompileModuleSettings(map[string]any{"import/external-module-folders": []string{"vendor"}})
	if vendorSettings.IsExternalModuleInFolder(p3, pkgDir, "linked/subpath", linkedFile, ExternalResolutionCacheKey{}, nil) {
		t.Fatal("vendorSettings unexpectedly matched node_modules/linked from defaultSettings cache entry")
	}
	if !vendorSettings.IsExternalModuleInFolder(p3, pkgDir, "custom/subpath", vendorFile, ExternalResolutionCacheKey{}, nil) {
		t.Fatal("vendorSettings expected vendor/custom to be external")
	}
	if !t3.ObservedExternalFS() {
		t.Fatal("p3 did not record external FS read")
	}
}

func TestImportResolverAndResolveTypeScriptDirectoryScopedCaching(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
		tmpDir = resolved
	}
	root := tspath.NormalizePath(tmpDir)
	write := func(rel, content string) string {
		full := tspath.ResolvePath(root, rel)
		if err := os.MkdirAll(filepath.FromSlash(tspath.GetDirectoryPath(full)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.FromSlash(full), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}

	write("tsconfig.json", `{
		"compilerOptions": {
			"module": "nodenext",
			"moduleResolution": "nodenext",
			"noLib": true,
			"paths": {
				"@alias/*": ["./src/*"]
			}
		},
		"files": [
			"src/a.ts",
			"src/b.ts",
			"src/c.d.ts",
			"src/ambient.ts",
			"src/modes.ts"
		]
	}`)
	write("package.json", `{"name":"app","type":"module","imports":{"#arb":"./src/asset.custom"}}`)
	write("node_modules/dual/package.json", `{"name":"dual","exports":{".":{"import":"./esm.d.ts","require":"./cjs.d.ts"}}}`)
	esmDual := write("node_modules/dual/esm.d.ts", `export declare const v: "esm";`)
	cjsDual := write("node_modules/dual/cjs.d.ts", `export declare const v: "cjs";`)
	arbDts := write("src/data.d.json.ts", `export declare const data: number;`)
	customDts := write("src/asset.d.custom.ts", `export declare const asset: string;`)
	helperTs := write("src/helper.ts", `export const helper = 1;`)
	helperJs := write("src/helper.js", `export const helper = 2;`)

	aFile := write("src/a.ts", `import "dual"; import "./helper"; import "#arb";`)
	bFile := write("src/b.ts", `import "dual"; import "./helper"; import "#arb";`)
	cFile := write("src/c.d.ts", `import "dual"; import "#arb";`)
	ambientFile := write("src/ambient.ts", `declare module "dual" { export const local: true; } import "dual";`)
	modesFile := write("src/modes.ts", `import "dual"; const d = (require)("dual");`)
	_ = arbDts
	_ = helperTs

	fs := &countingFS{FS: osvfs.FS()}
	host := hostfs.CreateCompilerHost(root, fs)
	cp, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := program.NewFromCompiler(cp)

	ctxFor := func(filePath string, settings map[string]any) rule.RuleContext {
		sf := prog.GetSourceFile(filePath)
		if sf == nil {
			t.Fatalf("missing source file %s", filePath)
		}
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings:   settings,
		}
		return program.BindContext(ctx, prog).WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory(root))
	}

	firstSpec := func(ctx rule.RuleContext, idx int) modules.Source {
		refs := modules.Collect(ctx.SourceFile, modules.ESModuleReferences|modules.CommonJSReferences)
		if idx >= len(refs) {
			t.Fatalf("expected at least %d module refs in %s, got %d", idx+1, ctx.SourceFile.FileName(), len(refs))
		}
		return refs[idx]
	}

	// 1. Sibling .ts files share directory-scoped ResolveTypeScript and ImportResolver.ResolveName
	// with zero additional VFS probes on the second file.
	ctxA := ctxFor(aFile, nil)
	ctxB := ctxFor(bFile, nil)
	resA, okA := ResolveTypeScript(ctxA, "dual", firstSpec(ctxA, 0))
	if !okA || resA != esmDual {
		t.Fatalf("ResolveTypeScript(a.ts, dual) = (%q, %v), want (%q, true)", resA, okA, esmDual)
	}
	fileBefore := fs.fileChecks.Load()
	dirBefore := fs.dirChecks.Load()
	realBefore := fs.realpathCalls.Load()
	resB, okB := ResolveTypeScript(ctxB, "dual", firstSpec(ctxB, 0))
	if !okB || resB != esmDual {
		t.Fatalf("ResolveTypeScript(b.ts, dual) = (%q, %v), want (%q, true)", resB, okB, esmDual)
	}
	if fs.fileChecks.Load() != fileBefore || fs.dirChecks.Load() != dirBefore || fs.realpathCalls.Load() != realBefore {
		t.Fatalf("sibling ResolveTypeScript hit performed VFS probes (file:%d->%d dir:%d->%d real:%d->%d)",
			fileBefore, fs.fileChecks.Load(), dirBefore, fs.dirChecks.Load(), realBefore, fs.realpathCalls.Load())
	}

	// ImportResolver.ResolveName also shares across sibling files in the same directory.
	impA := NewImportResolver(ctxA)
	impB := NewImportResolver(ctxB)
	gotImpA, okImpA, errImpA := impA.ResolveName("./helper", firstSpec(ctxA, 1))
	if !okImpA || errImpA != "" || gotImpA != helperJs {
		t.Fatalf("impA.ResolveName(./helper) = (%q, %v, %q), want (%q, true, \"\")", gotImpA, okImpA, errImpA, helperJs)
	}
	fileBefore = fs.fileChecks.Load()
	dirBefore = fs.dirChecks.Load()
	realBefore = fs.realpathCalls.Load()
	gotImpB, okImpB, errImpB := impB.ResolveName("./helper", firstSpec(ctxB, 1))
	if !okImpB || errImpB != "" || gotImpB != helperJs {
		t.Fatalf("impB.ResolveName(./helper) = (%q, %v, %q), want (%q, true, \"\")", gotImpB, okImpB, errImpB, helperJs)
	}
	if fs.fileChecks.Load() != fileBefore || fs.dirChecks.Load() != dirBefore || fs.realpathCalls.Load() != realBefore {
		t.Fatalf("sibling ImportResolver.ResolveName hit performed VFS probes (file:%d->%d dir:%d->%d real:%d->%d)",
			fileBefore, fs.fileChecks.Load(), dirBefore, fs.dirChecks.Load(), realBefore, fs.realpathCalls.Load())
	}

	// 2. .ts vs .d.ts isolation (declaration files allow arbitrary extensions in #imports).
	ctxC := ctxFor(cFile, nil)
	tsRes, tsOk := ResolveTypeScript(ctxA, "#arb", firstSpec(ctxA, 2))
	dtsRes, dtsOk := ResolveTypeScript(ctxC, "#arb", firstSpec(ctxC, 1))
	if tsOk || tsRes != "" {
		t.Fatalf("a.ts should not resolve arbitrary extension #arb without allowArbitraryExtensions, got (%q, %v)", tsRes, tsOk)
	}
	if !dtsOk || dtsRes != customDts {
		t.Fatalf("c.d.ts should resolve arbitrary extension #arb to %q, got (%q, %v)", customDts, dtsRes, dtsOk)
	}

	// 3. ResolutionMode isolation (ESM import vs parenthesized CJS require in same dir).
	ctxModes := ctxFor(modesFile, nil)
	esmPath, esmOk := ResolveTypeScript(ctxModes, "dual", firstSpec(ctxModes, 0))
	cjsPath, cjsOk := ResolveTypeScript(ctxModes, "dual", firstSpec(ctxModes, 1))
	if !esmOk || esmPath != esmDual {
		t.Fatalf("ESM mode ResolveTypeScript(dual) = (%q, %v), want %q", esmPath, esmOk, esmDual)
	}
	if !cjsOk || cjsPath != cjsDual {
		t.Fatalf("CJS mode ResolveTypeScript(dual) = (%q, %v), want %q", cjsPath, cjsOk, cjsDual)
	}

	// 4. Local ambient module declaration stays isolated from sibling files.
	ctxAmbient := ctxFor(ambientFile, nil)
	ambPath, ambOk := ResolveTypeScript(ctxAmbient, "dual", firstSpec(ctxAmbient, 0))
	// ambient.ts has `declare module "dual"`, so TS resolves it as ambient (empty path)
	// and falls back to runtime fallback (which finds esm.d.ts via types condition);
	// verifying it does not panic or corrupt sibling ctxB.
	_ = ambPath
	_ = ambOk
	if gotB, okB := ResolveTypeScript(ctxB, "dual", firstSpec(ctxB, 0)); !okB || gotB != esmDual {
		t.Fatalf("sibling b.ts after ambient.ts = (%q, %v), want %q", gotB, okB, esmDual)
	}

	// 5. Distinct resolver configs in same directory stay isolated.
	tsOnlyCtx := ctxFor(bFile, map[string]any{"import/resolver": "typescript"})
	tsOnlyPath, tsOnlyOk, tsOnlyErr := NewImportResolver(tsOnlyCtx).ResolveName("./helper", firstSpec(tsOnlyCtx, 1))
	if !tsOnlyOk || tsOnlyErr != "" || tsOnlyPath != helperTs {
		t.Fatalf("typescript-only resolver(./helper) = (%q, %v, %q), want (%q, true, \"\")", tsOnlyPath, tsOnlyOk, tsOnlyErr, helperTs)
	}

	// 6. Custom fsys completely bypasses directory cache.
	emptyFS := iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)
	if p, ok := ResolveTypeScriptWithFS(ctxA, emptyFS, "dual", firstSpec(ctxA, 0)); ok || p != "" {
		t.Fatalf("ResolveTypeScriptWithFS(emptyFS) leaked cached result: (%q, %v)", p, ok)
	}
	if p, ok, errMsg := impA.ResolveNameWithFS(emptyFS, "./helper", firstSpec(ctxA, 1)); ok || p != "" || errMsg != "" {
		t.Fatalf("ResolveNameWithFS(emptyFS) leaked cached result: (%q, %v, %q)", p, ok, errMsg)
	}
	if got := realContainingFileWithFS(nil, "/src/a.ts"); got != "/src/a.ts" {
		t.Fatalf("realContainingFileWithFS(nil, /src/a.ts) = %q, want /src/a.ts", got)
	}
}
