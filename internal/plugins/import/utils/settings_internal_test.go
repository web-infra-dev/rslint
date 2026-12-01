package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

type resolverSettingMarshaler struct{ calls *atomic.Int32 }

func (value resolverSettingMarshaler) MarshalJSON() ([]byte, error) {
	value.calls.Add(1)
	return []byte("null"), nil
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
	fs := rslintUtils.NewOverlayVFS(osvfs.FS(), map[string]string{
		"/import-prepare/input.ts": "export {};", "/import-prepare/other/input.ts": "export {};",
		"/import-prepare/target.js": "export {};", "/import-prepare/target.custom": "export {};",
		"/import-prepare/only-typed.ts":   "export {};",
		"/import-prepare/other/target.js": "export {};",
		"/import-prepare/a/pkg/index.js":  "export {};", "/import-prepare/b/pkg/index.js": "export {};",
	})
	p, err := program.NewFromRoots(program.RootOptions{
		Host: rslintUtils.CreateCompilerHost("/import-prepare", fs), CompilerOptions: &core.CompilerOptions{},
		RootFileNames: []string{"/import-prepare/input.ts", "/import-prepare/other/input.ts"}, SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := (rule.RuleContext{SourceFile: p.GetSourceFile("/import-prepare/input.ts")}).WithProgram(p)
	other := (rule.RuleContext{SourceFile: p.GetSourceFile("/import-prepare/other/input.ts")}).WithProgram(p)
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
						Host: rslintUtils.CreateCompilerHost("/import-prepare", fs), CompilerOptions: &core.CompilerOptions{},
						RootFileNames: []string{"/import-prepare/input.ts", "/import-prepare/other/input.ts"}, SingleThreaded: true,
					})
					if err != nil {
						t.Fatal(err)
					}
					resolve := func(file string, settings map[string]any) *ImportResolver {
						environment := &rule.RuleEnvironment{Settings: settings}
						configured := (rule.RuleContext{SourceFile: p.GetSourceFile(file), Settings: settings}).WithProgram(p)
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
	t.Run("ResolveTypeScript guards invalid contexts and leading query suffixes", func(t *testing.T) {
		if path, ok := ResolveTypeScript(rule.RuleContext{}, "./only-typed", source); ok || path != "" {
			t.Fatalf("ResolveTypeScript on empty context = (%q, %v), want (\"\", false)", path, ok)
		}
		if path, ok := ResolveTypeScript(rule.RuleContext{SourceFile: p.GetSourceFile("/import-prepare/input.ts")}, "./only-typed", source); ok || path != "" {
			t.Fatalf("ResolveTypeScript without program = (%q, %v), want (\"\", false)", path, ok)
		}
		wildFS := rslintUtils.NewOverlayVFS(osvfs.FS(), map[string]string{
			"/wild/tsconfig.json": `{"compilerOptions":{"module":"ESNext","moduleResolution":"Bundler","paths":{"*":["./src/*"]}},"include":["src"]}`,
			"/wild/src/index.ts":  "export const index = 1;",
			"/wild/src/main.ts":   "import 'index'; import ''; import '?raw'; import '#frag';",
		})
		wildHost := rslintUtils.CreateCompilerHost("/wild", wildFS)
		wildCompilerProgram, err := rslintUtils.CreateProgram(true, wildFS, "/wild", "tsconfig.json", wildHost)
		if err != nil {
			t.Fatal(err)
		}
		wildProgram := program.NewFromCompiler(wildCompilerProgram)
		wildFile := wildProgram.GetSourceFile("/wild/src/main.ts")
		if wildFile == nil {
			t.Fatal("missing /wild/src/main.ts source file")
		}
		wildCtx := (rule.RuleContext{SourceFile: wildFile}).WithProgram(wildProgram)
		wildSources := map[string]modules.Source{}
		for _, ref := range modules.Collect(wildFile, modules.ESModuleReferences) {
			wildSources[ref.Specifier().Text()] = ref
		}
		if got, ok := ResolveTypeScript(wildCtx, "index", wildSources["index"]); !ok || got != "/wild/src/index.ts" {
			t.Fatalf("ResolveTypeScript(\"index\") = (%q, %v), want (\"/wild/src/index.ts\", true)", got, ok)
		}
		for _, request := range []string{"", "?raw", "#frag"} {
			ref, ok := wildSources[request]
			if !ok || ref.Specifier() == nil {
				t.Fatalf("missing collected source for %q", request)
			}
			if path, ok := ResolveTypeScript(wildCtx, request, ref); ok || path != "" {
				t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (\"\", false)", request, path, ok)
			}
		}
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
	t.Run("ResolveTypeScript baseUrl preserves TS targets, extensions, rootDirs, and require mode", func(t *testing.T) {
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
				}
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
					"foo-dts": ["foo.d.ts"],
					"foo-js": ["foo.js"],
					"@gen/*": ["./*"],
					"*": ["./src/*", "types/*"]
				}
			},
			"include": ["src"]
		}`)
		wantWidgets := write("src/widgets.ts", "export const w = 1;")
		wantWidgetSVG := write("src/widgets.svg", "<svg/>")
		wantLocal := write("src/local.ts", "export const local = 1;")
		write("dist/local.js", "export const local = 1;")
		write("src/foo.ts", "export const ts = 1;")
		wantFooDTS := write("src/foo.d.ts", "export declare const dts: number;")
		wantFooJS := write("src/foo.js", "export const js = 1;")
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
			import '~assets/util';
			import '~assets/icon.svg';
			import '@gen/only-gen';
			import 'only-gen';
		`)
		normDir := tspath.NormalizePath(tmpDir)
		host := rslintUtils.CreateCompilerHost(normDir, osvfs.FS())
		compilerProgram, err := rslintUtils.CreateProgram(true, osvfs.FS(), normDir, "tsconfig.json", host)
		if err != nil {
			t.Fatal(err)
		}
		baseProgram := program.NewFromCompiler(compilerProgram)
		entryFile := baseProgram.GetSourceFile(entryPath)
		if entryFile == nil {
			t.Fatalf("missing entry file %q", entryPath)
		}
		baseCtx := (rule.RuleContext{SourceFile: entryFile}).WithProgram(baseProgram)
		sources := map[string]modules.Source{}
		for _, ref := range modules.Collect(entryFile, modules.ESModuleReferences) {
			sources[ref.Specifier().Text()] = ref
		}
		wantResolved := map[string]string{
			"widgets":     wantWidgets,
			"widgets.svg": wantWidgetSVG,
			"widget/sub":  wantWidgetTypes,
			"cond-pkg":    wantCondPkg,
			"#local":      wantLocal,
			"foo-dts":     wantFooDTS,
			"foo-js":      wantFooJS,
		}
		for req, want := range wantResolved {
			ref, ok := sources[req]
			if !ok || ref.Specifier() == nil {
				t.Fatalf("missing collected source for %q", req)
			}
			got, ok := ResolveTypeScript(baseCtx, req, ref)
			if !ok || got != want {
				t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (%q, true)", req, got, ok, want)
			}
		}
		for _, missing := range []string{"~assets/util", "~assets/icon.svg", "@gen/only-gen", "only-gen"} {
			ref, ok := sources[missing]
			if !ok || ref.Specifier() == nil {
				t.Fatalf("missing collected source for %q", missing)
			}
			if got, ok := ResolveTypeScript(baseCtx, missing, ref); ok || got != "" {
				t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (\"\", false)", missing, got, ok)
			}
		}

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
			noPathsHost := rslintUtils.CreateCompilerHost(normDir, osvfs.FS())
			noPathsCompiler, err := rslintUtils.CreateProgram(true, osvfs.FS(), normDir, "tsconfig.no-paths.json", noPathsHost)
			if err != nil {
				t.Fatal(err)
			}
			noPathsProgram := program.NewFromCompiler(noPathsCompiler)
			noPathsFile := noPathsProgram.GetSourceFile(entryPath)
			if noPathsFile == nil {
				t.Fatalf("missing entry file %q", entryPath)
			}
			noPathsCtx := (rule.RuleContext{SourceFile: noPathsFile}).WithProgram(noPathsProgram)
			noPathsSources := map[string]modules.Source{}
			for _, ref := range modules.Collect(noPathsFile, modules.ESModuleReferences) {
				noPathsSources[ref.Specifier().Text()] = ref
			}
			for req, want := range map[string]string{"widgets": wantWidgets, "widgets.svg": wantWidgetSVG} {
				got, ok := ResolveTypeScript(noPathsCtx, req, noPathsSources[req])
				if !ok || got != want {
					t.Fatalf("ResolveTypeScript(%q) without paths = (%q, %v), want (%q, true)", req, got, ok, want)
				}
			}
			if got, ok := ResolveTypeScript(noPathsCtx, "only-gen", noPathsSources["only-gen"]); ok || got != "" {
				t.Fatalf("ResolveTypeScript(\"only-gen\") without paths = (%q, %v), want (\"\", false)", got, ok)
			}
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
			normDual := tspath.NormalizePath(dualDir)
			dualHost := rslintUtils.CreateCompilerHost(normDual, osvfs.FS())
			dualCompiler, err := rslintUtils.CreateProgram(true, osvfs.FS(), normDual, "tsconfig.json", dualHost)
			if err != nil {
				t.Fatal(err)
			}
			dualProgram := program.NewFromCompiler(dualCompiler)
			dualFile := dualProgram.GetSourceFile(dualEntry)
			if dualFile == nil {
				t.Fatalf("missing dual entry file %q", dualEntry)
			}
			dualCtx := (rule.RuleContext{SourceFile: dualFile}).WithProgram(dualProgram)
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
			writeSym("packages/shared/index.ts", "export const shared = 1;")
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
			wantSharedTS := tspath.NormalizePath(filepath.Join(symDir, "src", "linked", "index.ts"))
			symEntry := writeSym("src/entry.ts", `
				import 'ws-widget';
				import '@shared/index';
				import '@shared/icon.svg';
				import '@ws/foo';
			`)
			normSym := tspath.NormalizePath(symDir)
			symHost := rslintUtils.CreateCompilerHost(normSym, osvfs.FS())
			symCompiler, err := rslintUtils.CreateProgram(true, osvfs.FS(), normSym, "tsconfig.json", symHost)
			if err != nil {
				t.Fatal(err)
			}
			symProgram := program.NewFromCompiler(symCompiler)
			symFile := symProgram.GetSourceFile(symEntry)
			if symFile == nil {
				t.Fatalf("missing symlink entry file %q", symEntry)
			}
			symCtx := (rule.RuleContext{SourceFile: symFile}).WithProgram(symProgram)
			symSources := map[string]modules.Source{}
			for _, ref := range modules.Collect(symFile, modules.ESModuleReferences) {
				symSources[ref.Specifier().Text()] = ref
			}
			for req, want := range map[string]string{
				"ws-widget":        wantWorkspaceTypes,
				"@shared/index":    wantSharedTS,
				"@shared/icon.svg": wantSharedSVG,
				"@ws/foo":          wantWSFoo,
			} {
				ref, ok := symSources[req]
				if !ok || ref.Specifier() == nil {
					t.Fatalf("missing collected source for %q", req)
				}
				got, ok := ResolveTypeScript(symCtx, req, ref)
				if !ok || got != want {
					t.Fatalf("ResolveTypeScript(%q) = (%q, %v), want (%q, true)", req, got, ok, want)
				}
			}
		})

		// Cached baseURLResolver must not strongly retain *compiler.Program.
		t.Run("baseURLResolver does not pin compiler.Program", func(t *testing.T) {
			weakRef := func() weak.Pointer[compiler.Program] {
				gcHost := rslintUtils.CreateCompilerHost(normDir, osvfs.FS())
				gcCompiler, err := rslintUtils.CreateProgram(true, osvfs.FS(), normDir, "tsconfig.json", gcHost)
				if err != nil {
					t.Fatal(err)
				}
				gcProgram := program.NewFromCompiler(gcCompiler)
				gcFile := gcProgram.GetSourceFile(entryPath)
				gcCtx := (rule.RuleContext{SourceFile: gcFile}).WithProgram(gcProgram)
				refs := modules.Collect(gcFile, modules.ESModuleReferences)
				if _, ok := ResolveTypeScript(gcCtx, "widgets", refs[0]); !ok {
					t.Fatal("expected widgets to resolve")
				}
				return weak.Make(gcCompiler)
			}()
			for range 10 {
				runtime.GC()
				if weakRef.Value() == nil {
					return
				}
			}
			t.Fatal("baseURLResolver pinned *compiler.Program through program.Cached")
		})
	})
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

	dst.mergeFrom(starDep, false)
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
	dst.mergeFrom(trailingStar, false)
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
