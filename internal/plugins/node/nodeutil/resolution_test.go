package nodeutil

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

func programForResolution(t testing.TB, files map[string]string, fileName string) *program.Program {
	t.Helper()
	return programForResolutionFS(t, files, fileName, osvfs.FS())
}

func TestResolverNodeMain(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/resolution_entries.txtar")
	names, err := archive.FileNames("node-main")
	if err != nil || len(names) == 0 {
		t.Fatalf("empty or invalid Node main fixtures: %v", err)
	}
	files := map[string]string{}
	for _, name := range names {
		data, err := archive.ReadFile("node-main/" + name)
		if err != nil {
			t.Fatal(err)
		}
		files[tspath.ResolvePath("/node-main", name)] = string(data)
	}
	fileName := "/node-main/input.js"
	p := programForResolution(t, files, fileName)
	for _, tc := range []struct {
		request, want string
		nodeMain      bool
	}{
		{"./b", "b/sub/tool.js", false},
		{"./b", "b/sub/index.js", true},
		{"./b/sub", "b/sub/tool.js", true},
		{"./missing-index", "missing-index/index.js", true},
		{"./file-first", "file-first/sub.js", true},
		{"./malformed-main", "malformed-main/sub/index.js", true},
		{"./missing-entry", "", true},
	} {
		t.Run(fmt.Sprintf("%s/nodeMain=%t", tc.request, tc.nodeMain), func(t *testing.T) {
			options := moduleresolver.Options{
				Extensions: []string{".js", ".json", ".node"},
				Conditions: []string{"node", "require"},
				MainFields: []moduleresolver.MainField{{Name: []string{"main"}, ForceRelative: true}},
				MainFiles:  []string{"index"}, NodeExports: true, NodeMain: tc.nodeMain, LiteralPaths: true,
			}
			want := tc.want
			if want != "" {
				want = tspath.ResolvePath("/node-main", want)
			}
			got := moduleresolver.Resolve(p, tc.request, fileName, options)
			if got.Path != want || got.ResourceSuffix != "" || (got.Error != "") != (want == "") {
				t.Errorf("resolve %s = %+v, want %q", tc.request, got, want)
			}
		})
	}
}

func TestResolverCachePreservesRecursiveErrorIdentity(t *testing.T) {
	files := map[string]string{
		"/cycle/package.json":  `{"browser":{"x":"y","y":"x"}}`,
		"/cycle/ordinary.js":   "export {};",
		"/cycle/__import__.js": "export {};",
	}
	p := programForResolution(t, files, "/cycle/ordinary.js")
	options := moduleresolver.Options{AliasFields: [][]string{{"browser"}}}
	prepared := moduleresolver.PrepareOptions(options)
	preparedProgram := programForResolution(t, files, "/cycle/ordinary.js")
	for _, test := range []struct{ file, message string }{
		{"/cycle/ordinary.js", "Recursive alias while resolving 'y'"},
		{"/cycle/__import__.js", "Recursive alias while resolving 'x'"},
	} {
		if got := moduleresolver.Resolve(p, "x", test.file, options); got.Path != "" || got.Error != test.message {
			t.Errorf("resolve from %s = %+v, want %s", test.file, got, test.message)
		}
		if got := prepared.Resolve(preparedProgram, "x", test.file); got.Path != "" || got.Error != test.message {
			t.Errorf("prepared resolve from %s = %+v, want %s", test.file, got, test.message)
		}
	}
}

func programForResolutionFS(t testing.TB, files map[string]string, fileName string, base vfs.FS) *program.Program {
	t.Helper()
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(base), maps.Clone(files))
	host := hostfs.CreateCompilerHost(tspath.GetDirectoryPath(fileName), fs)
	p, err := program.NewFromRoots(program.RootOptions{
		Host: host, CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue},
		RootFileNames: []string{fileName}, SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The empty base must also accept UNC probes, which io/fs paths cannot express.
// The overlay supplies all fixture files and directories; iovfs supplies the
// remaining FS behavior without touching the host filesystem.
type resolutionFixtureBase struct{ vfs.FS }

func (resolutionFixtureBase) FileExists(tspath.RootedFilePath) bool           { return false }
func (resolutionFixtureBase) ReadFile(tspath.RootedFilePath) (string, bool)   { return "", false }
func (resolutionFixtureBase) DirectoryExists(tspath.RootedDirectoryPath) bool { return false }
func (resolutionFixtureBase) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return vfs.Entries{}
}

func TestResolveModuleGenerationAndOptions(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/node_resolution.txtar")
	names, err := archive.FileNames("")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, name := range names {
		data, err := archive.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		files[tspath.ResolvePath("/node-runtime", name)] = string(data)
	}
	create := func() *program.Program {
		return programForResolution(t, files, "/node-runtime/input.js")
	}
	p := create()
	preparedProgram := create()
	for _, test := range []struct {
		name    string
		options moduleresolver.Options
		want    string
	}{
		{"pkg", moduleresolver.Options{}, "/node-runtime/node_modules/pkg/index.js"},
		// Removed builtins resolve as packages; supported internals remain builtin.
		{"_stream_readable", moduleresolver.Options{}, "/node-runtime/node_modules/_stream_readable/index.js"},
		{"_http_agent", moduleresolver.Options{}, ""},
		{"pkg", moduleresolver.Options{Modules: []string{}}, ""},
		{"pkg", moduleresolver.Options{Extensions: []string{}}, ""},
		{"pkg", moduleresolver.Options{Modules: []string{"/node-runtime/vendor"}}, "/node-runtime/vendor/pkg/index.js"},
		// Module directories may themselves contain a node_modules component.
		{"pkg", moduleresolver.Options{Modules: []string{"node_modules/custom"}}, "/node-runtime/node_modules/custom/pkg/index.js"},
		{"pkg", moduleresolver.Options{Modules: []string{"/node-runtime/node_modules/custom"}}, "/node-runtime/node_modules/custom/pkg/index.js"},
		{"directory", moduleresolver.Options{Modules: []string{"node_modules/custom"}}, "/node-runtime/node_modules/custom/directory/lib/index.js"},
		{"directory", moduleresolver.Options{Modules: []string{"/node-runtime/node_modules/custom"}}, "/node-runtime/node_modules/custom/directory/lib/index.js"},
		{"directory", moduleresolver.Options{Modules: []string{"vendor/node_modules"}}, "/node-runtime/vendor/node_modules/directory/lib/index.js"},
		{"directory", moduleresolver.Options{Modules: []string{"node_modules/custom/node_modules"}}, "/node-runtime/node_modules/custom/node_modules/directory/lib/index.js"},
		{"only-types", moduleresolver.Options{}, ""},
		{"custom", moduleresolver.Options{}, ""},
		{"custom", moduleresolver.Options{Extensions: []string{".custom"}}, "/node-runtime/node_modules/custom/index.custom"},
		{"conditional", moduleresolver.Options{}, "/node-runtime/node_modules/conditional/import.js"},
		{"conditional", moduleresolver.Options{Conditions: []string{}}, ""},
		{"conditional", moduleresolver.Options{Conditions: []string{"types"}}, "/node-runtime/node_modules/conditional/index.d.ts"},
	} {
		want := moduleresolver.Resolve(p, test.name, "/node-runtime/input.js", test.options)
		if want.Path != test.want {
			t.Errorf("moduleresolver.Resolve(%s, %#v).Path = %q, want %q", test.name, test.options, want.Path, test.want)
		}
		got := moduleresolver.PrepareOptions(test.options).Resolve(preparedProgram, test.name, "/node-runtime/input.js")
		if got != want {
			t.Errorf("prepared resolution (%s, %#v) = %+v, want %+v", test.name, test.options, got, want)
		}
	}
	prepared := moduleresolver.PrepareOptions(moduleresolver.Options{})
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if got := moduleresolver.Resolve(p, "pkg", "/node-runtime/input.js", moduleresolver.Options{}).Path; got != "/node-runtime/node_modules/pkg/index.js" {
				t.Errorf("concurrent cached resolution = %q", got)
			}
			if got := prepared.Resolve(preparedProgram, "pkg", "/node-runtime/input.js"); got.Path != "/node-runtime/node_modules/pkg/index.js" {
				t.Errorf("concurrent prepared resolution = %+v", got)
			}
		})
	}
	group.Wait()
	files["/node-runtime/node_modules/new-package/index.js"] = "export default 1;"
	if got := moduleresolver.Resolve(p, "new-package", "/node-runtime/input.js", moduleresolver.Options{}).Path; got != "" {
		t.Errorf("previous generation saw a new file: %q", got)
	}
	if got := moduleresolver.Resolve(create(), "new-package", "/node-runtime/input.js", moduleresolver.Options{}).Path; got != "/node-runtime/node_modules/new-package/index.js" {
		t.Errorf("new generation did not resolve the new file: %q", got)
	}
	if got := moduleresolver.Resolve(nil, "pkg", "/input.js", moduleresolver.Options{}).Path; got != "" {
		t.Errorf("invalid Program resolved %q", got)
	}
	t.Run("Node export URL suffixes", func(t *testing.T) {
		for _, test := range []struct{ name, suffix string }{
			{"plain", ""}, {"query", "?one"}, {"fragment", "#one"},
			{"both", "?one#two"}, {"empty-query", "?"}, {"empty-fragment", "#"},
		} {
			result := moduleresolver.Resolve(p, "url-targets/"+test.name, "/node-runtime/input.js", moduleresolver.Options{NodeExports: true})
			if result.Path != "/node-runtime/node_modules/url-targets/shared.js" || result.ResourceSuffix != test.suffix || result.Error != "" {
				t.Errorf("%s: unexpected result %#v", test.name, result)
			}
		}
	})
	t.Run("symlinked directory export", func(t *testing.T) {
		root := tspath.NormalizePath(archive.Materialize(t, ""))
		target := tspath.ResolvePath(root, "node_modules/custom/directory")
		if err := os.Symlink(target, tspath.ResolvePath(root, "node_modules/custom/linked")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation is unavailable: %v", err)
			}
			t.Fatal(err)
		}
		fileName := tspath.ResolvePath(root, "input.ts")
		p := programForResolution(t, map[string]string{fileName: "import 'linked';"}, fileName)
		want := osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(target, "lib/index.js"))).AsString()

		options := moduleresolver.Options{Modules: []string{"node_modules/custom"}, Aliases: []moduleresolver.Alias{{Name: "virtual", Targets: []string{"linked"}}}}
		if got := moduleresolver.Resolve(p, "virtual", fileName, options).Path; got != want {
			t.Errorf("alias symlink = %q, want %q", got, want)
		}
		replacement := tspath.ResolvePath(root, "node_modules/pkg/index.js")
		options.Aliases = []moduleresolver.Alias{{Name: tspath.ResolvePath(root, "node_modules/custom/linked/lib/index.js"), Targets: []string{replacement}}}
		if got := moduleresolver.Resolve(p, "linked", fileName, options).Path; got != osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(replacement)).AsString() {
			t.Errorf("alias before symlink resolution = %q", got)
		}

		if got := moduleresolver.Resolve(p, "linked", fileName, moduleresolver.Options{Modules: []string{"node_modules/custom"}}).Path; got != want {
			t.Errorf("symlinked directory export = %q, want %q", got, want)
		}
	})
}

func TestPreparedResolverSnapshotsMutableOptions(t *testing.T) {
	fileName := "/prepared/input.js"
	p := programForResolution(t, map[string]string{
		fileName:             "export {};",
		"/prepared/first.js": "export {};", "/prepared/first.ts": "export {};",
		"/prepared/second.js": "export {};", "/prepared/thing.ts": "export {};", "/prepared/thing.jsx": "export {};",
		"/prepared/a/item.js": "export {};", "/prepared/b/item.js": "export {};",
		"/prepared/vendor-a/pkg/index.js": "export {};", "/prepared/vendor-b/pkg/index.js": "export {};",
		"/prepared/node_modules/conditional/package.json": `{"exports":{"first":"./first.js","second":"./second.js"}}`,
		"/prepared/node_modules/conditional/first.js":     "export {};", "/prepared/node_modules/conditional/second.js": "export {};",
		"/prepared/directory/first.js": "export {};", "/prepared/directory/second.js": "export {};",
		"/prepared/entry/package.json": `{"entry":{"first":"./first.js","second":"./second.js"}}`,
		"/prepared/entry/first.js":     "export {};", "/prepared/entry/second.js": "export {};",
		"/prepared/package.json": `{"maps":{"first":{"mapped":"./first.js"},"second":{"mapped":"./second.js"}}}`,
	}, fileName)
	for _, test := range []struct {
		name, request, want string
		options             moduleresolver.Options
		mutate              func(*moduleresolver.Options)
	}{
		{"extensions", "./first", "/prepared/first.js", moduleresolver.Options{Extensions: []string{".js"}}, func(o *moduleresolver.Options) { o.Extensions[0] = ".ts" }},
		{"modules", "pkg", "/prepared/vendor-a/pkg/index.js", moduleresolver.Options{Modules: []string{"vendor-a"}}, func(o *moduleresolver.Options) { o.Modules[0] = "vendor-b" }},
		{"paths", "./item", "/prepared/a/item.js", moduleresolver.Options{Paths: []string{"/prepared/a"}}, func(o *moduleresolver.Options) { o.Paths[0] = "/prepared/b" }},
		{"conditions", "conditional", "/prepared/node_modules/conditional/first.js", moduleresolver.Options{Conditions: []string{"first"}}, func(o *moduleresolver.Options) { o.Conditions[0] = "second" }},
		{"extension aliases", "./thing.js", "/prepared/thing.ts", moduleresolver.Options{ExtensionAliases: map[string][]string{".js": {".ts"}}}, func(o *moduleresolver.Options) {
			o.ExtensionAliases[".js"][0] = ".jsx"
			o.ExtensionAliases[".ts"] = []string{}
		}},
		{"aliases", "alias", "/prepared/first.js", moduleresolver.Options{Aliases: []moduleresolver.Alias{{Name: "alias", Targets: []string{"./first.js"}}}}, func(o *moduleresolver.Options) {
			o.Aliases[0].Targets[0] = "./second.js"
			o.Aliases[0].OnlyModule = true
		}},
		{"fallbacks", "virtual", "/prepared/first.js", moduleresolver.Options{Fallbacks: []moduleresolver.Alias{{Name: "virtual", Targets: []string{"./first.js"}}}}, func(o *moduleresolver.Options) {
			o.Fallbacks[0].Targets[0] = "./second.js"
			o.Fallbacks[0].Ignore = true
		}},
		{"main fields", "./entry", "/prepared/entry/first.js", moduleresolver.Options{MainFields: []moduleresolver.MainField{{Name: []string{"entry", "first"}, ForceRelative: true}}}, func(o *moduleresolver.Options) { o.MainFields[0].Name[1] = "second" }},
		{"main files", "./directory", "/prepared/directory/first.js", moduleresolver.Options{MainFiles: []string{"first"}}, func(o *moduleresolver.Options) { o.MainFiles[0] = "second" }},
		{"alias fields", "mapped", "/prepared/first.js", moduleresolver.Options{AliasFields: [][]string{{"maps", "first"}}}, func(o *moduleresolver.Options) { o.AliasFields[0][1] = "second" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			prepared := moduleresolver.PrepareOptions(test.options)
			test.mutate(&test.options)
			if got := prepared.Resolve(p, test.request, fileName); got.Path != test.want || got.Error != "" {
				t.Fatalf("mutated snapshot resolved %+v, want %q", got, test.want)
			}
			if got := moduleresolver.Resolve(p, test.request, fileName, test.options); got.Path == test.want {
				t.Fatalf("compatibility Resolve ignored caller mutation: %+v", got)
			}
		})
	}
}

func TestPathAliasRequestContext(t *testing.T) {
	const root = "/alias-context"
	const fileName = root + "/input.mts"
	archive := txtarfs.MustParseFile(t, "testdata/node_resolution.txtar")
	names, err := archive.FileNames("alias-context")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, name := range names {
		data, err := archive.ReadFile("alias-context/" + name)
		if err != nil {
			t.Fatal(err)
		}
		files[tspath.ResolvePath(root, name)] = string(data)
	}
	create := func() *program.Program {
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		raw, err := hostfs.CreateProgram(true, fs, root, "tsconfig.json", hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatal(err)
		}
		return program.NewFromCompiler(raw)
	}
	p := create()
	sourceFile := p.GetSourceFile(fileName)
	if sourceFile == nil || sourceFile.Statements == nil || len(sourceFile.Statements.Nodes) != 2 {
		t.Fatal("alias fixture must contain both resolution-mode requests")
	}
	for index, want := range []bool{false, true} {
		source := modules.SourceFromSpecifier(sourceFile.Statements.Nodes[index].AsImportDeclaration().ModuleSpecifier)
		if got := moduleresolver.HasPathAliasAt(p, sourceFile, "alias", source); got != want {
			t.Errorf("alias request %d resolved = %v, want %v", index, got, want)
		}
		if moduleresolver.HasPathAliasAt(p, sourceFile, "missing", source) {
			t.Error("a missing paths pattern resolved")
		}
		if moduleresolver.HasPathAliasAt(p, create().GetSourceFile(fileName), "alias", source) {
			t.Error("a source from another Program generation resolved")
		}
		if moduleresolver.HasPathAliasAt(nil, sourceFile, "alias", source) {
			t.Error("an invalid Program resolved")
		}
	}
	if moduleresolver.HasPathAliasAt(p, sourceFile, "alias", modules.SourceFromSpecifier(nil)) {
		t.Error("a missing source reference resolved")
	}
	if sourceFile.Text() != files[fileName] {
		t.Error("alias lookup mutated the source AST")
	}
}

func TestImportResolutionProcessDirectory(t *testing.T) {
	fileName := "/process/project/input.ts"
	p := programForResolution(t, map[string]string{
		fileName:                                         "export {};",
		"/process/project/tsconfig.json":                 `{"compilerOptions":{}}`,
		"/process/project/view.tsx":                      "export {};",
		"/process/extensions.json":                       `{"compilerOptions":{"jsx":"react"}}`,
		"/process/deps/node_modules/pkg/index.js":        "export {};",
		"/process/vendor/deps/node_modules/pkg/index.js": "export {};",
	}, fileName)
	options := map[string]any{"resolvePaths": []any{"deps"}, "tsconfigPath": "./extensions.json"}
	for _, cwd := range []string{"", "vendor"} {
		t.Run(cwd, func(t *testing.T) {
			ctx := program.BindContext(rule.RuleContext{SourceFile: p.SourceFiles()[0], Settings: map[string]any{}}, p).WithFileCache(rule.NewFileCacheWithProcessCurrentDirectory("/process"))
			if cwd != "" {
				ctx.Settings["cwd"] = cwd
			}
			for _, resolution := range []*moduleresolver.PreparedOptions{PreparedImportResolutionOptions(ctx, false, options), PreparedRequireResolutionOptions(ctx, options)} {
				want := tspath.ResolvePath("/process", cwd, "deps/node_modules/pkg/index.js")
				if got := resolution.Resolve(p, "pkg", fileName).Path; got != want {
					t.Errorf("process-relative lookup = %q, want %q", got, want)
				}
				// tsconfigPath uses process.cwd even when settings.cwd redirects
				// module lookup. The selected JSX map resolves view.js to TSX.
				if got := PreparedImportResolveError(p, "./view.js", fileName, false, resolution); got != "" {
					t.Errorf("process-relative tsconfigPath: %s", got)
				}
			}
		})
	}
}

// Node's host path.resolve removes trailing separators and preserves the
// importer's drive/UNC share. A nil Program forces the lexical fallback.
func TestImportFilePathLexicalFallback(t *testing.T) {
	fileName := "/project/client/input.js"
	if runtime.GOOS == "windows" {
		fileName = "C:/project/client/input.js"
	}
	emptyPrepared := moduleresolver.PrepareOptions(moduleresolver.Options{})
	for _, tc := range []struct {
		name, posix, windows string
	}{
		{".", "/project/client", `C:\project\client`},
		{"../server/missing.js", "/project/server/missing.js", `C:\project\server\missing.js`},
		{"../server/", "/project/server", `C:\project\server`},
		{"../missing/../", "/project", `C:\project`},
		{"/server//missing/../", "/server", `C:\server`},
		{`\server\missing\..`, `/project/client/\server\missing\..`, `C:\server`},
		{"//server/share/../../missing", "/missing", `\\server\share\missing`},
		{"./missing?raw#part", "/project/client/missing?raw#part", `C:\project\client\missing?raw#part`},
		{"pkg", "", ""}, {"fs", "", ""},
		{"https://example.com/mod.js?raw#part", "https://example.com/mod.js?raw#part", "https://example.com/mod.js?raw#part"},
	} {
		want := tc.posix
		if runtime.GOOS == "windows" {
			want = tc.windows
		}
		if got := PreparedImportFilePath(nil, tc.name, fileName, false, emptyPrepared); got != want {
			t.Errorf("PreparedImportFilePath(%q) = %q, want %q", tc.name, got, want)
		}
	}
	if runtime.GOOS == "windows" {
		got := PreparedImportFilePath(nil, "../../missing", "//server/share/client/input.js", false, emptyPrepared)
		if got != `\\server\share\missing` {
			t.Errorf("UNC fallback = %q", got)
		}
	}
}

func TestResolverOverrides(t *testing.T) {
	for _, root := range []string{"/alias-project", "C:/alias-project", "//server/share/alias-project"} {
		t.Run(root, func(t *testing.T) {
			archive := txtarfs.MustParseFile(t, "testdata/node_resolution.txtar")
			names, err := archive.FileNames("")
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{}
			for _, name := range names {
				data, err := archive.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				files[tspath.ResolvePath(root, name)] = string(data)
			}
			fileName := tspath.ResolvePath(root, "input.js")
			p := programForResolution(t, files, fileName)
			local := tspath.ResolvePath(root, "vendor/pkg/index.js")
			config := func(alias any) map[string]any { return map[string]any{"alias": alias} }
			if root != "/alias-project" {
				var options moduleresolver.Options
				applyResolverConfig(&options, config(map[string]any{"native": strings.ReplaceAll(local, "/", `\`)}))
				if got := moduleresolver.Resolve(p, "native", fileName, options).Path; got != local {
					t.Errorf("native path = %q, want %q", got, local)
				}
			}
			options := moduleresolver.PrepareOptions(moduleresolver.Options{Aliases: []moduleresolver.Alias{{Name: tspath.ResolvePath(root, "node_modules/pkg/index.js"), Targets: []string{local + "?from-alias"}}}})
			if got := PreparedRequireFilePath(p, "pkg", fileName, options); got != filepath.FromSlash(local)+"?from-alias" {
				t.Errorf("file alias query = %q", got)
			}

			for _, query := range []struct{ request, target, suffix string }{
				{"virtual?raw#part", local, "?raw#part"},
				{"virtual", local + "?custom#part", "?custom#part"},
				{"virtual?raw", local + "?custom", "?custom"},
				{"virtual?raw#source", local + "?custom", "?custom#source"},
				{"virtual?raw#source", local + "#custom", "?raw#custom"},
				{"virtual?raw#source", local + "?", "?#source"},
				{"virtual?raw#source", local + "#", "?raw#"},
			} {
				var options moduleresolver.Options
				applyResolverConfig(&options, config(map[string]any{"virtual": query.target}))
				if got := PreparedRequireFilePath(p, query.request, fileName, moduleresolver.PrepareOptions(options)); got != filepath.FromSlash(local)+query.suffix {
					t.Errorf("alias query = %q", got)
				}
				if got := moduleresolver.Resolve(p, query.request, fileName, options).Path; got != local {
					t.Errorf("filesystem path includes a query: %q", got)
				}
			}

			for _, test := range []struct {
				name   string
				config map[string]any
				want   string
			}{
				{"virtual", config(map[string]any{"virtual": local}), local},
				{"pkg", config(map[string]any{"pkg": local}), local},
				{"fs", config(map[string]any{"fs": local}), local},
				{"pkg", config(map[string]any{"pkg": false}), ""},
				{"pkg", config(map[string]any{"pkg": []any{}}), tspath.ResolvePath(root, "node_modules/pkg/index.js")},
				{"pkg", config(map[string]any{"pkg": "pkg"}), tspath.ResolvePath(root, "node_modules/pkg/index.js")},
				{"virtual", config(map[string]any{"virtual": []any{"./absent", local}}), local},
				{"virtual/index", config(map[string]any{"virtual": tspath.ResolvePath(root, "vendor/pkg")}), local},
				{"virtual/index", config(map[string]any{"virtual$": tspath.ResolvePath(root, "vendor/pkg")}), ""},
				{"virtual", config(map[string]any{"virtual$": local}), local},
				{"virtual/pkg", config(map[string]any{"virtual/*": tspath.ResolvePath(root, "vendor/*/index.js")}), local},
				{"virtual", config([]any{map[string]any{"name": "virtual", "alias": local, "onlyModule": true}}), local},
				{"a", config(map[string]any{"a": "b", "b": local}), local},
				{"a", config(map[string]any{"a": "b", "b": "a"}), ""},
				{"a", config(map[string]any{"*": "prefix*"}), ""},
				{"./node_modules/pkg/index.js", config(map[string]any{tspath.ResolvePath(root, "node_modules/pkg"): tspath.ResolvePath(root, "vendor/pkg")}), local},
				{"virtual", config(map[string]any{"virtual": "./vendor/pkg/index.js"}), local},
				{"custom", map[string]any{"extensions": []any{".custom"}}, tspath.ResolvePath(root, "node_modules/custom/index.custom")},
				{"pkg", map[string]any{"extensions": []any{}}, ""},
				{"pkg", map[string]any{"modules": []string{"node_modules"}}, tspath.ResolvePath(root, "node_modules/pkg/index.js")},
				{"conditional", map[string]any{"conditionNames": []any{"import"}}, tspath.ResolvePath(root, "node_modules/conditional/import.js")},
				{"conditional", map[string]any{"conditionNames": []any{"types"}}, tspath.ResolvePath(root, "node_modules/conditional/index.d.ts")},
				{"conditional", map[string]any{"conditionNames": []any{}}, ""},
			} {
				t.Run(test.name, func(t *testing.T) {
					ctx := program.BindContext(rule.RuleContext{SourceFile: p.SourceFiles()[0], Settings: map[string]any{"node": map[string]any{"resolverConfig": test.config}}}, p)
					options := PreparedRequireResolutionOptions(ctx, nil)
					if got := options.Resolve(p, test.name, fileName).Path; got != test.want {
						t.Errorf("PreparedOptions.Resolve(%q, %#v) = %q, want %q", test.name, test.config, got, test.want)
					}
				})
			}
		})
	}
}

func TestResolverEntryFields(t *testing.T) {
	cases := []struct {
		name, request, file, config, want string
		missing                           bool
	}{
		{"default", "./main", "input.js", `{}`, "main/main.js", false},
		{"alias-array-order", "@app/special", "input.js", `{"alias":[{"name":"@app/special","alias":"./src/server.js"},{"name":"@app","alias":"./absent"}]}`, "src/server.js", false},
		{"alias-array-order-reversed", "@app/special", "input.js", `{"alias":[{"name":"@app","alias":"./absent"},{"name":"@app/special","alias":"./src/server.js"}]}`, "", true},
		{"alias-array-exact-order", "@app/special", "input.js", `{"alias":[{"name":"@app/special","alias":"./src/server.js","onlyModule":true},{"name":"@app","alias":"./absent"}]}`, "src/server.js", false},
		{"alias-array-wildcard-order", "@app/special", "input.js", `{"alias":[{"name":"@app/special","alias":"./src/server.js"},{"name":"@app/*","alias":"./absent/*"}]}`, "src/server.js", false},
		{"fallback-array-order", "@app/special", "input.js", `{"fallback":[{"name":"@app/special","alias":"./src/server.js"},{"name":"@app","alias":"./absent"}]}`, "src/server.js", false},
		{"fallback-array-order-reversed", "@app/special", "input.js", `{"fallback":[{"name":"@app","alias":"./absent"},{"name":"@app/special","alias":"./src/server.js"}]}`, "", true},
		{"documented-fallback-object-priority", "@app/special", "input.js", `{"fallback":{"@app/special":"./src/server.js","@app":"./absent"}}`, "", true},
		{"fallback-missing", "virtual", "input.js", `{"fallback":{"virtual":"./src/server.js"}}`, "src/server.js", false},
		{"fallback-builtin", "fs", "input.js", `{"fallback":{"fs":"./src/server.js"}}`, "src/server.js", false},
		{"fallback-builtin-prefixed", "node:fs", "input.js", `{"fallback":{"node:fs":"./src/server.js"}}`, "src/server.js", false},
		{"fallback-builtin-unmatched-prefix", "node:fs", "input.js", `{"fallback":{"fs":"./src/server.js"}}`, "", true},
		{"fallback-builtin-missing", "fs", "input.js", `{"fallback":{"fs":"./absent.js"}}`, "", true},
		{"fallback-builtin-ignored", "fs", "input.js", `{"fallback":{"fs":false}}`, "", false},
		{"fallback-builtin-ignored-alias", "fs", "input.js", `{"alias":{"fs":false},"fallback":{"fs":"./src/server.js"}}`, "", false},
		{"fallback-builtin-alias", "fs", "input.js", `{"alias":{"fs":"./src/alternate.js"},"fallback":{"fs":"./src/server.js"}}`, "src/alternate.js", false},
		{"fallback-builtin-alias-field", "fs", "input.js", `{"aliasFields":["browser"],"fallback":{"fs":"./src/server.js"}}`, "src/browser.js", false},
		{"fallback-builtin-package", "fs", "builtin-package/input.js", `{"fallback":{"fs":"../src/server.js"}}`, "builtin-package/node_modules/fs/index.js", false},
		{"fallback-malformed-package", "bad", "input.js", `{"fallback":{"bad":"./src/server.js"}}`, "", true},
		{"fallback-malformed-package-ignored", "bad", "input.js", `{"fallback":{"bad":false}}`, "", true},
		{"fallback-malformed-alias", "virtual", "input.js", `{"alias":{"virtual":"bad"},"fallback":{"virtual":"./src/server.js"}}`, "", true},
		{"fallback-malformed-target", "virtual", "input.js", `{"fallback":{"virtual":["bad","./src/server.js"]}}`, "", true},
		{"fallback-existing", "pkg-entry", "input.js", `{"fallback":{"pkg-entry":"./src/server.js"}}`, "node_modules/pkg-entry/index.js", false},
		{"fallback-after-alias", "virtual", "input.js", `{"alias":{"virtual":"absent"},"fallback":{"virtual":"./src/server.js"}}`, "src/server.js", false},
		{"fallback-in-alias", "virtual", "input.js", `{"alias":{"virtual":"absent"},"fallback":{"absent":"./src/server.js"}}`, "src/server.js", false},
		{"fallback-ignore", "virtual", "input.js", `{"fallback":{"virtual":false}}`, "", false},
		{"fallback-ignored-alias", "virtual", "input.js", `{"alias":{"virtual":false},"fallback":{"virtual":"absent"}}`, "", false},
		{"fallback-targets", "virtual", "input.js", `{"fallback":{"virtual":["absent","./src/server.js"]}}`, "src/server.js", false},
		{"fallback-terminal-target", "virtual", "input.js", `{"fallback":{"virtual":["pkg-exports/private","./src/server.js"]}}`, "", true},
		{"fallback-exact", "virtual/sub", "input.js", `{"fallback":{"virtual$":"./src"}}`, "", true},
		{"fallback-prefix", "virtual/server", "input.js", `{"fallback":{"virtual":"./src"}}`, "src/server.js", false},
		{"fallback-wildcard", "virtual/server", "input.js", `{"fallback":{"virtual/*":"./src/*"}}`, "src/server.js", false},
		{"fallback-array", "virtual", "input.js", `{"fallback":[{"name":"virtual","alias":"./src/server.js","onlyModule":true}]}`, "src/server.js", false},
		{"fallback-cycle", "virtual", "input.js", `{"fallback":{"virtual":"other","other":"virtual"}}`, "", true},
		{"fallback-alias-cycle", "virtual", "input.js", `{"alias":{"virtual":"other","other":"virtual"},"fallback":{"virtual":"./src/server.js"}}`, "", true},
		{"fallback-blocked-export", "pkg-exports/private", "input.js", `{"fallback":{"pkg-exports/private":"./src/server.js"}}`, "", true},
		{"fallback-blocked-import", "#private", "input.js", `{"fallback":{"#private":"./src/server.js"}}`, "", true},
		{"fullySpecified-extensionless", "./src/server", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-explicit", "./src/server.js", "input.js", `{"fullySpecified":true}`, "src/server.js", false},
		{"fullySpecified-no-extension", "./src/no-extension", "input.js", `{"fullySpecified":true}`, "src/no-extension", false},
		{"fullySpecified-false", "./src/server", "input.js", `{"fullySpecified":false}`, "src/server.js", false},
		{"fullySpecified-directory", "./plain", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-directory-slash", "./plain/", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-main", "./main", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-mainFields", "./main", "input.js", `{"fullySpecified":true,"mainFields":["module","main"]}`, "", true},
		{"fullySpecified-mainFiles", "./plain", "input.js", `{"fullySpecified":true,"mainFiles":["api"]}`, "", true},
		{"fullySpecified-package", "pkg-entry", "input.js", `{"fullySpecified":true}`, "node_modules/pkg-entry/index.js", false},
		{"fullySpecified-package-slash", "pkg-entry/", "input.js", `{"fullySpecified":true}`, "node_modules/pkg-entry/index.js", false},
		{"fullySpecified-self-reference", "self", "self/input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-self-reference-explicit", "self/entry", "self/input.js", `{"fullySpecified":true}`, "self/entry.js", false},
		{"fullySpecified-self-reference-default", "self", "self/input.js", `{}`, "self/entry.js", false},
		{"fullySpecified-disabled-self-reference", "pkg-entry", "self-disabled/input.js", `{"fullySpecified":true}`, "node_modules/pkg-entry/index.js", false},
		{"fullySpecified-scoped-package", "@scope/pkg", "input.js", `{"fullySpecified":true}`, "node_modules/@scope/pkg/index.js", false},
		{"fullySpecified-scoped-subpath", "@scope/pkg/index", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-package-index", "index", "input.js", `{"fullySpecified":true}`, "node_modules/index/index.js", false},
		{"fullySpecified-subpath", "pkg-entry/index", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-subpath-directory", "pkg-exports/lib", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-subpath-explicit", "pkg-entry/index.js", "input.js", `{"fullySpecified":true}`, "node_modules/pkg-entry/index.js", false},
		{"fullySpecified-exports", "pkg-exports", "input.js", `{"fullySpecified":true}`, "node_modules/pkg-exports/node.js", false},
		{"fullySpecified-directory-export", "pkg-exports/dir", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-import", "#entry", "input.js", `{"fullySpecified":true}`, "src/server.js", false},
		{"fullySpecified-directory-import", "#dir", "input.js", `{"fullySpecified":true}`, "", true},
		{"fullySpecified-package-import", "#dep", "input.js", `{"fullySpecified":true}`, "node_modules/pkg-entry/index.js", false},
		{"fullySpecified-alias", "virtual", "input.js", `{"fullySpecified":true,"alias":{"virtual":"./src/server"}}`, "src/server.js", false},
		{"fullySpecified-alias-directory", "virtual", "input.js", `{"fullySpecified":true,"alias":{"virtual":"./plain"}}`, "plain/index.js", false},
		{"fullySpecified-aliasFields", "bare", "input.js", `{"fullySpecified":true,"aliasFields":["browser"]}`, "src/browser.js", false},
		{"fullySpecified-fallback", "virtual", "input.js", `{"fullySpecified":true,"fallback":{"virtual":"./src/server"}}`, "src/server.js", false},
		{"fullySpecified-fallback-relative", "./src/server", "input.js", `{"fullySpecified":true,"fallback":{"./src/server":"./src/server.js"}}`, "src/server.js", false},
		{"fullySpecified-fallback-export", "pkg-exports/dir", "input.js", `{"fullySpecified":true,"fallback":{"pkg-exports/dir":"./src/server.js"}}`, "", true},
		{"fullySpecified-extensionAlias", "./src/server.js", "input.js", `{"fullySpecified":true,"extensionAlias":{".js":[".ts",".js"]}}`, "src/server.js", false},
		{"mainFiles-api", "./plain", "input.js", `{"mainFiles":["api"]}`, "plain/api.js", false},
		{"mainFiles-fallback", "./plain", "input.js", `{"mainFiles":["absent","api","index"]}`, "plain/api.js", false},
		{"mainFiles-empty", "./plain", "input.js", `{"mainFiles":[]}`, "", true},
		{"mainFiles-nested", "./plain", "input.js", `{"mainFiles":["nested/entry"]}`, "plain/nested/entry.js", false},
		{"mainFiles-explicit-extension", "./plain", "input.js", `{"mainFiles":["api.js"]}`, "plain/api.js", false},
		{"mainFiles-./plain/", "./plain/", "input.js", `{"mainFiles":["api"]}`, "plain/api.js", false},
		{"mainFiles-./plain/index", "./plain/index", "input.js", `{"mainFiles":["api"]}`, "plain/index.js", false},
		{"mainFiles-./plain/index.js", "./plain/index.js", "input.js", `{"mainFiles":["api"]}`, "plain/index.js", false},
		{"mainFiles-index", "index", "input.js", `{"mainFiles":["api"]}`, "node_modules/index/api.js", false},
		{"mainFiles-index/index", "index/index", "input.js", `{"mainFiles":["api"]}`, "node_modules/index/index.js", false},
		{"mainFiles-index/index.js", "index/index.js", "input.js", `{"mainFiles":["api"]}`, "node_modules/index/index.js", false},
		{"mainFields-[\"module\",\"main\"]", "./main", "input.js", `{"mainFields":["module","main"]}`, "main/module.js", false},
		{"mainFields-[\"missing\",\"main\"]", "./main", "input.js", `{"mainFields":["missing","main"]}`, "main/main.js", false},
		{"mainFields-[\"invalid\",\"main\"]", "./main", "input.js", `{"mainFields":["invalid","main"]}`, "main/main.js", false},
		{"mainFields-[[\"nested\",\"entry\"]]", "./main", "input.js", `{"mainFields":[["nested","entry"]]}`, "main/nested.js", false},
		{"mainFields-[\"self\",\"selfSlash\",\"main\"]", "./main", "input.js", `{"mainFields":["self","selfSlash","main"]}`, "main/main.js", false},
		{"mainFields-[\"directory\",\"main\"]", "./main", "input.js", `{"mainFields":["directory","main"]}`, "main/lib/deep.js", false},
		{"mainFields-[\"parent\"]", "./main", "input.js", `{"mainFields":["parent"]}`, "src/browser.js", false},
		{"mainFields-[\"absolute\"]", "./main", "input.js", `{"mainFields":["absolute"]}`, "main/index.js", false},
		{"mainFields-[]", "./main", "input.js", `{"mainFields":[]}`, "main/index.js", false},
		{"mainFields-[{\"name\":\"absolute\",\"forceRelative\":false}]", "./main", "input.js", `{"mainFields":[{"name":"absolute","forceRelative":false}]}`, "src/browser.js", false},
		{"mainFields-[{\"name\":[\"nested\",\"entry\"],\"forceRelative\":true}]", "./main", "input.js", `{"mainFields":[{"name":["nested","entry"],"forceRelative":true}]}`, "main/nested.js", false},
		{"mainFields-[\"browser\"]", "./main", "input.js", `{"mainFields":["browser"]}`, "main/browser.js", false},
		{"both-empty", "./main", "input.js", `{"mainFields":[],"mainFiles":[]}`, "", true},
		{"main-before-empty-files", "./main", "input.js", `{"mainFields":["module"],"mainFiles":[]}`, "main/module.js", false},
		{"directory-in-main", "./main", "input.js", `{"mainFields":["directory","module","main"]}`, "main/lib/deep-module.js", false},
		{"main-cycle", "./cycle-a", "input.js", `{"mainFields":["main"]}`, "", true},
		{"exports-before-main", "pkg-exports", "input.js", `{"mainFields":["module"]}`, "node_modules/pkg-exports/node.js", false},
		{"exports-directory", "pkg-exports/dir", "input.js", `{"mainFiles":["api"]}`, "node_modules/pkg-exports/lib/api.js", false},
		{"exports-index-name", "pkg-exports/index", "input.js", `{"mainFields":[],"mainFiles":["module"]}`, "", true},
		{"imports-directory", "#dir", "input.js", `{"mainFiles":["api"]}`, "plain/api.js", false},
		{"aliasFields-bare", "bare", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-fs", "fs", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-./src/server.js", "./src/server.js", "input.js", `{"aliasFields":["browser"]}`, "src/alternate.js", false},
		{"aliasFields-./src/server", "./src/server", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-./src/without-extension", "./src/without-extension", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-./src/disabled.js", "./src/disabled.js", "input.js", `{"aliasFields":["browser"]}`, "", false},
		{"aliasFields-./src/absent.js", "./src/absent.js", "input.js", `{"aliasFields":["browser"]}`, "", false},
		{"aliasFields-./src/identical.js", "./src/identical.js", "input.js", `{"aliasFields":["browser"]}`, "src/identical.js", false},
		{"aliasFields-./src/missing-mapping.js", "./src/missing-mapping.js", "input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-loop-a", "loop-a", "input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-query?raw#source", "query?raw#source", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-pkg-entry", "pkg-entry", "input.js", `{"aliasFields":["browser"]}`, "node_modules/pkg-entry/browser.js", false},
		{"aliasFields-pkg-exports", "pkg-exports", "input.js", `{"aliasFields":["browser"]}`, "node_modules/pkg-exports/browser.js", false},
		{"aliasFields-#entry", "#entry", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-#dep", "#dep", "input.js", `{"aliasFields":["browser"]}`, "node_modules/pkg-entry/browser.js", false},
		{"aliasFields-pkg-exports/dir", "pkg-exports/dir", "input.js", `{"aliasFields":["browser"]}`, "node_modules/pkg-exports/lib/index.js", false},
		{"aliasFields-disabled", "./src/server.js", "input.js", `{"aliasFields":[]}`, "src/server.js", false},
		{"aliasFields-nested", "bare", "input.js", `{"aliasFields":[["nested","aliases"]]}`, "src/alternate.js", false},
		{"aliasFields-priority", "./src/server.js", "input.js", `{"aliasFields":["alternate","browser"]}`, "src/alternate.js", false},
		{"aliasFields-failed-first", "./src/missing-mapping.js", "input.js", `{"aliasFields":["browser","alternate"]}`, "", true},
		{"aliasFields-subdirectory", "../src/server.js", "sub/input.js", `{"aliasFields":["browser"]}`, "src/alternate.js", false},
		{"aliasFields-package-context", "dep", "node_modules/pkg-entry/sub/input.js", `{"aliasFields":["browser"]}`, "node_modules/pkg-entry/dep-browser.js", false},
		{"aliasFields-and-mainFields", "pkg-entry", "input.js", `{"aliasFields":["browser"],"mainFields":["main"]}`, "node_modules/pkg-entry/browser.js", false},
		{"aliasFields-and-mainFiles", "pkg-exports/dir", "input.js", `{"aliasFields":["browser"],"mainFiles":["api"]}`, "node_modules/pkg-exports/browser.js", false},
		{"aliasFields-string-ignored", "./main", "input.js", `{"aliasFields":["browser"]}`, "main/main.js", false},
		{"mainFields-keeps-extension", "./main", "input.js", `{"mainFields":["main"],"extensionAlias":{".js":[".ts"]}}`, "main/main.js", false},
		{"mainFields-browser-remap-extension", "pkg-entry", "input.js", `{"mainFields":["main"],"aliasFields":["browser"],"extensionAlias":{".js":[".ts"]}}`, "node_modules/pkg-entry/browser.ts", false},
		{"mainFiles-extension-directory", "./extension-directory.js", "input.js", `{"mainFiles":["api"]}`, "extension-directory.js/api.js", false},
		{"mainFields-no-entry-files", "./main", "input.js", `{"mainFields":["missing"],"mainFiles":[]}`, "", true},
		{"mainFiles-absolute-entry", "./plain", "input.js", `{"mainFiles":["@ROOT@/src/browser.js"]}`, "src/browser.js", false},
		{"mainFields-field-name-array", "./main", "input.js", `{"mainFields":[["nested","entry"],"main"]}`, "main/nested.js", false},
		{"aliasFields-shadowed-package", "dep", "nested-owner/input.js", `{"aliasFields":["browser"]}`, "nested-owner/mapped.js", false},
		{"aliasFields-into-nested-package", "./nested-owner/local.js", "input.js", `{"aliasFields":["browser"]}`, "nested-owner/mapped.js", false},
		{"aliasFields-chain", "a", "maps/input.js", `{"aliasFields":["browser"]}`, "maps/mapped.js", false},
		{"aliasFields-file-cycle", "./one.js", "maps/input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-directory", "./dir", "maps/input.js", `{"aliasFields":["browser"]}`, "maps/mapped.js", false},
		{"aliasFields-invalid", "invalid", "maps/input.js", `{"aliasFields":["browser","alternate"]}`, "", true},
		{"aliasFields-self", "self", "maps/input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-empty", "empty", "maps/input.js", `{"aliasFields":["browser"]}`, "maps/index.js", false},
		{"aliasFields-ignored-missing", "./missing", "maps/input.js", `{"aliasFields":["browser"]}`, "", false},
		{"aliasFields-before-global-file", "bare", "input.js", `{"aliasFields":["browser"],"alias":{"@ROOT@/src/browser.js":"@ROOT@/src/alternate.js"}}`, "src/alternate.js", false},
		{"mainFields-browser-cycle", "./entry-cycle", "input.js", `{"mainFields":["module","main"],"aliasFields":["browser"]}`, "", true},
		{"alias-array-cycle", "first", "input.js", `{"alias":{"first":["second","@ROOT@/src/browser.js"],"second":"first"}}`, "", true},
		{"global-alias-before-field", "bare", "input.js", `{"aliasFields":["browser"],"alias":{"bare":"@ROOT@/src/alternate.js"}}`, "src/alternate.js", false},
		{"mainFiles-backslash", "./plain", "input.js", `{"mainFiles":["nested\\entry"]}`, "", true},
		{"mainFiles-parent", "./plain", "input.js", `{"mainFiles":["../src/browser"]}`, "src/browser.js", false},
		{"mainFiles-empty-name", "./plain", "input.js", `{"mainFiles":["","api"]}`, "plain/api.js", false},
		{"mainFiles-query", "./plain", "input.js", `{"mainFiles":["api?raw"]}`, "", true},
		{"mainFields-query", "./main", "input.js", `{"mainFields":["query"]}`, "main/index.js", false},
		{"mainFields-backslash", "./main", "input.js", `{"mainFields":["backslash"]}`, "main/index.js", false},
		{"mainFields-package-self-dot", "./main", "input.js", `{"mainFields":["self"],"mainFiles":["main"]}`, "main/main.js", false},
		{"mainFields-global-file-alias", "./main", "input.js", `{"mainFields":["module"],"alias":{"@ROOT@/main/module.js":"@ROOT@/src/browser.js"}}`, "src/browser.js", false},
		{"mainFiles-global-file-alias", "./plain", "input.js", `{"mainFiles":["api"],"alias":{"@ROOT@/plain/api.js":"@ROOT@/src/browser.js"}}`, "src/browser.js", false},
		{"aliasFields-backslash-request", ".\\src\\server.js", "input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-backslash-subdir", "..\\src\\server.js", "sub/input.js", `{"aliasFields":["browser"]}`, "src/alternate.js", false},
		{"aliasFields-absolute-request", "@ROOT@/src/server.js", "input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-relative-parent", "../src/server.js", "maps/input.js", `{"aliasFields":["browser"]}`, "src/browser.js", false},
		{"aliasFields-backslash-target", "backslash", "maps/input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-invalid-owner", "a", "invalid-owner/input.js", `{"aliasFields":["browser"]}`, "", true},
		{"aliasFields-foreign-directory", "./plain", "sub/input.js", `{"aliasFields":["browser"],"mainFiles":["api"]}`, "", true},
	}
	archive := txtarfs.MustParseFile(t, "testdata/resolution_entries.txtar")
	names, err := archive.FileNames("")
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"/entry-project", "C:/entry-project", "//server/share/entry-project"} {
		t.Run(root, func(t *testing.T) {
			files := map[string]string{}
			for _, name := range names {
				data, err := archive.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				files[tspath.ResolvePath(root, name)] = strings.ReplaceAll(string(data), "@ROOT@", root)
			}
			// Missing virtual UNC paths must not probe a real network share.
			base := resolutionFixtureBase{iovfs.From(fstest.MapFS{}, osvfs.FS().CaseSensitivity())}
			p := programForResolutionFS(t, files, tspath.ResolvePath(root, "input.js"), base)
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					var config map[string]any
					if err := json.Unmarshal([]byte(strings.ReplaceAll(tc.config, "@ROOT@", root)), &config); err != nil {
						t.Fatal(err)
					}
					var options moduleresolver.Options
					applyResolverConfig(&options, config)
					// Windows entry filenames accept either separator. Requests using
					// backslashes follow Node's path semantics; enhanced-resolve treats
					// .\\ as a package and may resolve ..\\ through node_modules.
					missing := tc.missing
					want := tc.want
					if tspath.GetRootLength(root) > 1 {
						switch tc.name {
						case "mainFiles-backslash":
							want, missing = "plain/nested/entry.js", false
						case "mainFields-backslash":
							want = "main/lib/deep.js"
						case "aliasFields-backslash-request":
							want, missing = "src/alternate.js", false
						case "aliasFields-backslash-target":
							want, missing = "maps/mapped.js", false
						}
					} else if tc.name == "aliasFields-backslash-subdir" {
						want, missing = "", true
					}
					res := moduleresolver.Resolve(p, strings.ReplaceAll(tc.request, "@ROOT@", root), tspath.ResolvePath(root, tc.file), options)
					if want != "" {
						want = tspath.ResolvePath(root, want)
					}
					if res.Path != want || (res.Error != "") != missing {
						t.Errorf("moduleresolver.Resolve(%q, %s) = (%q, %q), want (%q, missing=%v)", tc.request, tc.config, res.Path, res.Error, want, missing)
					}
				})
			}
			t.Run("import defaults and overrides", func(t *testing.T) {
				for _, tc := range []struct {
					request string
					config  map[string]any
					want    string
				}{
					{"./plain", nil, ""},
					{"./main", nil, ""},
					{"pkg-entry", nil, "node_modules/pkg-entry/index.js"},
					{"./plain", map[string]any{"mainFiles": []string{"api"}}, "plain/api.js"},
					{"./main", map[string]any{"mainFiles": []string{"index"}}, "main/index.js"},
					{"./main", map[string]any{"mainFields": []string{"module", "main"}}, "main/module.js"},
					{"bare", map[string]any{"aliasFields": []string{"browser"}}, "src/browser.js"},
					{"fs", map[string]any{"fallback": map[string]any{"fs": "./plain"}}, "plain/index.js"},
					{"./plain", map[string]any{"aliasFields": []string{"browser"}}, ""},
				} {
					var options moduleresolver.Options
					applyResolverConfig(&options, tc.config)
					result := resolvePreparedImport(p, tc.request, tspath.ResolvePath(root, "input.js"), false, moduleresolver.PrepareOptions(options), false)
					want := tc.want
					if want != "" {
						want = tspath.ResolvePath(root, want)
					}
					if result.Path != want || (result.Error != "") != (want == "") {
						t.Errorf("import %q (%v) = %+v, want %q", tc.request, tc.config, result, want)
					}
				}
			})
			t.Run("package context and resource suffix", func(t *testing.T) {
				options := moduleresolver.Options{Paths: []string{tspath.ResolvePath(root, "search")}, AliasFields: [][]string{{"browser"}}}
				fileName := tspath.ResolvePath(root, "input.js")
				if got := moduleresolver.Resolve(p, "lookup", fileName, options).Path; got != tspath.ResolvePath(root, "search/lookup.js") {
					t.Errorf("resolvePaths package alias = %q", got)
				}
				// Ignored targets and builtins do not prevent a later lookup
				// directory from supplying its own package mapping.
				for _, request := range []string{"disabled", "fs", "ignored-file"} {
					want := "src/browser.js"
					if request == "ignored-file" {
						want = "node_modules/ignored-file/index.js"
					}
					if got := moduleresolver.Resolve(p, request, fileName, options).Path; got != tspath.ResolvePath(root, want) {
						t.Errorf("resolvePaths after ignored %q = %q", request, got)
					}
				}

				// Each resolvePaths directory is an independent lookup, even if
				// an earlier directory contains a package with cyclic entries.
				fallback := moduleresolver.Options{Paths: options.Paths, MainFields: []moduleresolver.MainField{{Name: []string{"main"}, ForceRelative: true}}}
				if got := moduleresolver.Resolve(p, "fallback-pkg", fileName, fallback).Path; got != tspath.ResolvePath(root, "node_modules/fallback-pkg/index.js") {
					t.Errorf("resolvePaths after cyclic entry = %q", got)
				}

				result := moduleresolver.Resolve(p, "query?raw#source", fileName, options)
				if result.Path != tspath.ResolvePath(root, "src/browser.js") || result.ResourceSuffix != "?mapped#source" {
					t.Errorf("package alias resource suffix = %+v", result)
				}
			})
		})
	}
}

func TestResolverEntryFieldSymlinks(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/resolution_entries.txtar")
	root := tspath.NormalizePath(archive.Materialize(t, ""))
	for _, link := range []struct{ name, target string }{
		{"node_modules/linked", "node_modules/pkg-entry"},
		{"linked-plain", "plain"},
	} {
		if err := os.Symlink(tspath.ResolvePath(root, link.target), tspath.ResolvePath(root, link.name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation is unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	fileName := tspath.ResolvePath(root, "input.js")
	p := programForResolution(t, nil, fileName)
	for _, tc := range []struct {
		request string
		config  map[string]any
		want    string
	}{
		{"linked", map[string]any{"mainFields": []string{"main"}, "aliasFields": []string{"browser"}}, "node_modules/pkg-entry/browser.js"},
		{"linked", map[string]any{"mainFields": []string{"main"}, "alias": map[string]any{tspath.ResolvePath(root, "node_modules/linked/index.js"): tspath.ResolvePath(root, "src/alternate.js")}}, "src/alternate.js"},
		{"./linked-plain", map[string]any{"mainFiles": []string{"api"}}, "plain/api.js"},
	} {
		var options moduleresolver.Options
		applyResolverConfig(&options, tc.config)
		want := osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, tc.want))).AsString()
		if res := moduleresolver.Resolve(p, tc.request, fileName, options); res.Path != want || res.Error != "" {
			t.Errorf("symlink %q (%v) = %q, %s; want %q", tc.request, tc.config, res.Path, res.Error, want)
		}
	}
	if !osvfs.FS().CaseSensitivity().IsCaseSensitive() {
		options := moduleresolver.Options{MainFields: []moduleresolver.MainField{{Name: []string{"module"}, ForceRelative: true}}}
		want := osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "main/module.js"))).AsString()
		if got := moduleresolver.Resolve(p, "./MAIN", fileName, options).Path; tspath.CaseInsensitive.Canonicalize(got) != tspath.CaseInsensitive.Canonicalize(want) {
			t.Errorf("case-insensitive package entry = %q, want %q", got, want)
		}
	}
}

func TestResolverPackageJSONRequestIsolation(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/package_json_cache.txtar")
	names, err := archive.FileNames("")
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"/package-cache", "C:/package-cache", "//server/share/package-cache"} {
		t.Run(root, func(t *testing.T) {
			files := make(map[string]string, len(names))
			for _, name := range names {
				data, err := archive.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				files[tspath.ResolvePath(root, name)] = string(data)
			}
			importOptions := moduleresolver.Options{Conditions: []string{"import"}, NodeExports: true, FullySpecified: true}
			cases := []struct {
				request string
				options moduleresolver.Options
				path    string
			}{
				{"#local", importOptions, "/src/local.js"},
				{"#dep", importOptions, "/node_modules/dep/esm.js"},
				{"dep", importOptions, "/node_modules/dep/esm.js"},
				{"app/self", importOptions, "/src/local.js"},
				{"#missing", importOptions, ""},
				{"dep/hidden", importOptions, ""},
				{"dep/gone", importOptions, ""},
				{"dep/directory", importOptions, ""},
				{"dep/directory", moduleresolver.Options{Conditions: []string{"import"}}, "/node_modules/dep/directory/index.js"},
				{"#dep", moduleresolver.Options{Conditions: []string{"require"}, NodeExports: true}, "/node_modules/dep/cjs.js"},
				{"dep", moduleresolver.Options{Conditions: []string{}, NodeExports: true}, ""},
				{"dep", moduleresolver.Options{IgnoreExports: true}, "/node_modules/dep/cjs.js"},
				{"legacy", moduleresolver.Options{}, "/node_modules/legacy/main.js"},
				{"legacy", moduleresolver.Options{MainFields: []moduleresolver.MainField{}}, "/node_modules/legacy/index.js"},
				{"legacy", moduleresolver.Options{MainFields: []moduleresolver.MainField{{Name: []string{"module"}, ForceRelative: true}}}, "/node_modules/legacy/module.js"},
				{"legacy", moduleresolver.Options{MainFields: []moduleresolver.MainField{{Name: []string{"main"}, ForceRelative: true}}}, "/node_modules/legacy/main.js"},
			}
			const callers = 2
			for i := range len(cases) * callers {
				files[fmt.Sprintf("%s/src/caller%d/input.js", root, i)] = "export {};"
			}
			create := func() *program.Program {
				return programForResolutionFS(t, files, root+"/input.js", resolutionFixtureBase{iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)})
			}
			// Independent cold resolutions also preserve exact error text, suffixes,
			// and terminal failures when the shared cache is exercised below.
			want := make([]moduleresolver.Result, len(cases)*callers)
			for i := range want {
				tc := cases[i%len(cases)]
				want[i] = moduleresolver.Resolve(create(), tc.request, fmt.Sprintf("%s/src/caller%d/input.js", root, i), tc.options)
				if tc.path == "" {
					if want[i].Path != "" || want[i].Error == "" {
						t.Fatalf("%s: expected a failure, got %+v", tc.request, want[i])
					}
				} else if want[i].Path != root+tc.path || want[i].Error != "" {
					t.Fatalf("%s: got %+v, want %s", tc.request, want[i], root+tc.path)
				}
			}
			p := create()
			start := make(chan struct{})
			var group sync.WaitGroup
			for i := range want {
				group.Go(func() {
					<-start
					tc := cases[i%len(cases)]
					got := moduleresolver.Resolve(p, tc.request, fmt.Sprintf("%s/src/caller%d/input.js", root, i), tc.options)
					if got != want[i] {
						t.Errorf("%s (%+v): got %+v, want %+v", tc.request, tc.options, got, want[i])
					}
				})
			}
			close(start)
			group.Wait()
		})
	}
}

func TestResolverPackageJSONGenerationIsolation(t *testing.T) {
	files := map[string]string{
		"/package-cache/input.js":                   "export {};",
		"/package-cache/other/input.js":             "export {};",
		"/package-cache/node_modules/dep/first.js":  "export {};",
		"/package-cache/node_modules/dep/second.js": "export {};",
	}
	var programs []*program.Program
	var wants []moduleresolver.Result
	for _, metadata := range []string{`{"main":"./first.js"}`, `{"main":`, `{"main":"./second.js"}`} {
		files["/package-cache/node_modules/dep/package.json"] = metadata
		p := programForResolutionFS(t, files, "/package-cache/input.js", resolutionFixtureBase{iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)})
		programs = append(programs, p)
		wants = append(wants, moduleresolver.Resolve(p, "dep", "/package-cache/input.js", moduleresolver.Options{}))
	}
	if wants[0].Path != "/package-cache/node_modules/dep/first.js" || wants[1].Error != "Invalid package.json at /package-cache/node_modules/dep/package.json" || wants[2].Path != "/package-cache/node_modules/dep/second.js" {
		t.Fatalf("unexpected generation results: %+v", wants)
	}
	for i, p := range programs {
		if got := moduleresolver.Resolve(p, "dep", "/package-cache/other/input.js", moduleresolver.Options{}); got != wants[i] {
			t.Errorf("generation %d: got %+v, want %+v", i, got, wants[i])
		}
	}
}

// Distinct importer directories bypass the final resolution cache while
// sharing the package metadata work performed by a real multi-file lint.
func BenchmarkResolverPackageJSON(b *testing.B) {
	const root = "/resolver-bench"
	const requests = 64
	dependencies := make(map[string]string, 100)
	for i := range 100 {
		dependencies[fmt.Sprintf("dependency-%d", i)] = "^1.0.0"
	}
	metadata, err := json.Marshal(map[string]any{
		"name": "dep", "version": "1.0.0", "dependencies": dependencies,
		"exports": map[string]any{".": map[string]string{"import": "./esm.js", "require": "./cjs.js"}},
	})
	if err != nil {
		b.Fatal(err)
	}
	files := map[string]string{
		root + "/input.js":                      "export {};",
		root + "/package.json":                  `{"name":"app","imports":{"#dep":"dep"}}`,
		root + "/node_modules/dep/package.json": string(metadata),
		root + "/node_modules/dep/esm.js":       "export {};",
		root + "/node_modules/dep/cjs.js":       "module.exports = {};",
	}
	importers := make([]string, requests)
	for i := range importers {
		importers[i] = fmt.Sprintf("%s/src/dir%d/input.js", root, i)
		files[importers[i]] = "export {};"
	}
	options := moduleresolver.Options{Conditions: []string{"node", "import"}, NodeExports: true}
	create := func(b *testing.B) *program.Program {
		return programForResolutionFS(b, files, root+"/input.js", resolutionFixtureBase{FS: iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)})
	}
	resolve := func(b *testing.B, p *program.Program, importer string) {
		b.Helper()
		if got := moduleresolver.Resolve(p, "#dep", importer, options); got.Path != root+"/node_modules/dep/esm.js" || got.Error != "" {
			b.Fatalf("unexpected resolution: %+v", got)
		}
	}
	b.Run("Cold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			p := create(b)
			b.StartTimer()
			resolve(b, p, importers[0])
		}
	})
	b.Run("CrossRequest", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			p := create(b)
			resolve(b, p, root+"/input.js")
			b.StartTimer()
			for _, importer := range importers {
				resolve(b, p, importer)
			}
		}
		b.ReportMetric(requests, "requests/op")
	})
	b.Run("ResultHit", func(b *testing.B) {
		p := create(b)
		resolve(b, p, importers[0])
		b.ReportAllocs()
		for b.Loop() {
			resolve(b, p, importers[0])
		}
	})
}

type realpathSpyFS struct {
	vfs.FS
	mu            sync.Mutex
	realpathCalls int
}

func (f *realpathSpyFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.mu.Lock()
	f.realpathCalls++
	f.mu.Unlock()
	return f.FS.Realpath(path)
}

func (f *realpathSpyFS) resetRealpathCalls() {
	f.mu.Lock()
	f.realpathCalls = 0
	f.mu.Unlock()
}

func (f *realpathSpyFS) getRealpathCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.realpathCalls
}

func TestImportResolutionOptionsPreparedCachingAndSkipRealpath(t *testing.T) {
	t.Parallel()

	const root = "/nodeutil-prepared"
	files := map[string]string{
		root + "/pkg-a/tsconfig.json": `{"compilerOptions":{"paths":{"@a/*":["src/*"]}}}`,
		root + "/pkg-a/src/a1.ts":     "export {};",
		root + "/pkg-a/src/a2.ts":     "export {};",
		root + "/pkg-a/src/util.ts":   "export const x = 1;",
		root + "/pkg-a/src/plain.js":  "export const y = 2;",
		root + "/pkg-b/tsconfig.json": `{"compilerOptions":{"paths":{"@b/*":["lib/*"]}}}`,
		root + "/pkg-b/lib/b1.ts":     "export {};",
		root + "/pkg-b/lib/target.ts": "export const z = 3;",
	}
	baseFS := hostfs.NewOverlayVFS(resolutionFixtureBase{FS: iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)}, files)
	spyFS := &realpathSpyFS{FS: baseFS}
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(root, spyFS),
		CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue},
		RootFileNames:   []string{root + "/pkg-a/src/a1.ts", root + "/pkg-a/src/a2.ts", root + "/pkg-a/src/plain.js", root + "/pkg-b/lib/b1.ts"},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	env := &rule.RuleEnvironment{}
	ctxFor := func(file string) rule.RuleContext {
		return program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(file)}, p).
			WithFileCache(rule.NewFileCacheWithEnvironment(root, env))
	}

	// Sibling files sharing RuleEnvironment and tsconfig reuse the exact same *PreparedOptions.
	prepA1 := PreparedImportResolutionOptions(ctxFor(root+"/pkg-a/src/a1.ts"), false, nil)
	prepA2 := PreparedImportResolutionOptions(ctxFor(root+"/pkg-a/src/a2.ts"), false, nil)
	if prepA1 == nil || prepA1 != prepA2 {
		t.Fatalf("sibling files did not share PreparedOptions (%p vs %p)", prepA1, prepA2)
	}

	// Distinct typeOnly, tsconfig directory, or rule options do not collide.
	prepA1Type := PreparedImportResolutionOptions(ctxFor(root+"/pkg-a/src/a1.ts"), true, nil)
	prepB1 := PreparedImportResolutionOptions(ctxFor(root+"/pkg-b/lib/b1.ts"), false, nil)
	prepCustom := PreparedImportResolutionOptions(ctxFor(root+"/pkg-a/src/a1.ts"), false, map[string]any{"tryExtensions": []any{".ts"}})
	if prepA1Type == prepA1 {
		t.Fatal("typeOnly=true collided with typeOnly=false PreparedOptions")
	}
	if prepB1 == prepA1 {
		t.Fatal("distinct tsconfig collided with pkg-a PreparedOptions")
	}
	if prepCustom == prepA1 {
		t.Fatal("custom rule options collided with default PreparedOptions")
	}

	// PreparedImportResolveError and PreparedRequireResolveError resolve tsconfig
	// aliases and relative files without invoking fsys.Realpath.
	spyFS.resetRealpathCalls()
	if errMsg := PreparedImportResolveError(p, "@a/util.js", root+"/pkg-a/src/a1.ts", false, prepA1); errMsg != "" {
		t.Fatalf("PreparedImportResolveError(@a/util.js) = %q, want empty", errMsg)
	}
	if errMsg := PreparedImportResolveError(p, "./util.js", root+"/pkg-a/src/a1.ts", false, prepA1); errMsg != "" {
		t.Fatalf("PreparedImportResolveError(./util.js) = %q, want empty", errMsg)
	}
	if errMsg := PreparedImportResolveError(p, "@b/target.js", root+"/pkg-b/lib/b1.ts", false, prepB1); errMsg != "" {
		t.Fatalf("PreparedImportResolveError(@b/target.js) = %q, want empty", errMsg)
	}
	if errMsg := PreparedImportResolveError(p, "@a/missing.js", root+"/pkg-a/src/a1.ts", false, prepA1); errMsg == "" {
		t.Fatal("PreparedImportResolveError(@a/missing.js) unexpectedly succeeded")
	}
	prepReqA1 := PreparedRequireResolutionOptions(ctxFor(root+"/pkg-a/src/a1.ts"), nil)
	if errMsg := PreparedRequireResolveError(p, "./util.js", root+"/pkg-a/src/a1.ts", prepReqA1); errMsg != "" {
		t.Fatalf("PreparedRequireResolveError(./util.js) = %q, want empty", errMsg)
	}
	prepReqJS := PreparedRequireResolutionOptions(ctxFor(root+"/pkg-a/src/plain.js"), nil)
	if errMsg := PreparedRequireResolveError(p, "./plain.js", root+"/pkg-a/src/plain.js", prepReqJS); errMsg != "" {
		t.Fatalf("PreparedRequireResolveError(./plain.js from JS) = %q, want empty", errMsg)
	}
	if calls := spyFS.getRealpathCalls(); calls != 0 {
		t.Fatalf("Prepared*ResolveError called Realpath %d times, want 0", calls)
	}

	// PreparedImportFilePath and PreparedRequireFilePath still compute Realpath for resolved targets.
	if got := PreparedImportFilePath(p, "@a/util.js", root+"/pkg-a/src/a1.ts", false, prepA1); got != filepath.FromSlash(root+"/pkg-a/src/util.ts") {
		t.Fatalf("PreparedImportFilePath(@a/util.js) = %q", got)
	}
	if calls := spyFS.getRealpathCalls(); calls == 0 {
		t.Fatal("PreparedImportFilePath skipped Realpath when PreserveSymlinks was false")
	}
	if got := PreparedRequireFilePath(p, "./util.js", root+"/pkg-a/src/a1.ts", prepReqA1); got != filepath.FromSlash(root+"/pkg-a/src/util.ts") {
		t.Fatalf("PreparedRequireFilePath(./util.js) = %q", got)
	}

	// ExternalReadTracker observes external FS reads on warm cached calls.
	var tracker program.ExternalReadTracker
	trackedP := p.WithExternalReadTracker(&tracker)
	trackedCtx := program.BindContext(rule.RuleContext{SourceFile: p.GetSourceFile(root + "/pkg-a/src/a2.ts")}, trackedP).
		WithFileCache(rule.NewFileCacheWithEnvironment(root, env))
	cachedOpts := PreparedImportResolutionOptions(trackedCtx, false, nil)
	if errMsg := PreparedImportResolveError(trackedP, "@a/util.js", root+"/pkg-a/src/a2.ts", false, cachedOpts); errMsg != "" {
		t.Fatalf("tracked PreparedImportResolveError(@a/util.js) = %q", errMsg)
	}
	if !tracker.ObservedExternalFS() {
		t.Fatal("warm prepared PreparedImportResolveError did not propagate ObservedExternalFS")
	}

	// A bound environment with nil Settings must not cache mutable ctx.Settings
	// onto the environment, and an environment with non-nil Settings reads
	// env.Settings rather than mutated ctx.Settings.
	nilSettingsEnv := &rule.RuleEnvironment{}
	mutableSettings := map[string]any{
		"n": map[string]any{"tryExtensions": []any{".custom1"}},
	}
	ctxNilEnvSettings := program.BindContext(rule.RuleContext{
		SourceFile: p.GetSourceFile(root + "/pkg-a/src/a1.ts"),
		Settings:   mutableSettings,
	}, p).WithFileCache(rule.NewFileCacheWithEnvironment(root, nilSettingsEnv))
	firstMut := PreparedImportResolutionOptions(ctxNilEnvSettings, false, nil)
	if !slices.Equal(firstMut.Extensions(), []string{".custom1"}) {
		t.Fatalf("first mutable extensions = %v, want [.custom1]", firstMut.Extensions())
	}
	mutableSettings["n"] = map[string]any{"tryExtensions": []any{".custom2"}}
	secondMut := PreparedImportResolutionOptions(ctxNilEnvSettings, false, nil)
	if !slices.Equal(secondMut.Extensions(), []string{".custom2"}) {
		t.Fatalf("second mutable extensions = %v, want [.custom2]", secondMut.Extensions())
	}

	envWithSettings := &rule.RuleEnvironment{
		Settings: map[string]any{"n": map[string]any{"tryExtensions": []any{".env-only"}}},
	}
	ctxEnvSettings := program.BindContext(rule.RuleContext{
		SourceFile: p.GetSourceFile(root + "/pkg-a/src/a1.ts"),
		Settings:   map[string]any{"n": map[string]any{"tryExtensions": []any{".ignored-ctx"}}},
	}, p).WithFileCache(rule.NewFileCacheWithEnvironment(root, envWithSettings))
	fromEnv := PreparedImportResolutionOptions(ctxEnvSettings, false, nil)
	if !slices.Equal(fromEnv.Extensions(), []string{".env-only"}) {
		t.Fatalf("env.Settings extensions = %v, want [.env-only]", fromEnv.Extensions())
	}

	// Rebuilding with a new Program generation where tsconfig.json enables
	// allowImportingTsExtensions must not serve stale PreparedOptions from env.
	filesGen2 := maps.Clone(files)
	filesGen2[root+"/pkg-a/tsconfig.json"] = `{"compilerOptions":{"allowImportingTsExtensions":true}}`
	fsGen2 := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), filesGen2)
	pGen2, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(root, fsGen2),
		CompilerOptions: program.SourceOnlyCompilerOptions(),
		RootFileNames:   []string{root + "/pkg-a/src/a1.ts"},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctxGen2 := program.BindContext(rule.RuleContext{SourceFile: pGen2.GetSourceFile(root + "/pkg-a/src/a1.ts")}, pGen2).
		WithFileCache(rule.NewFileCacheWithEnvironment(root, env))
	prepGen2 := PreparedImportResolutionOptions(ctxGen2, false, nil)
	if prepGen2 == prepA1 || !slices.Contains(prepGen2.Extensions(), ".ts") {
		t.Fatalf("new Program generation returned stale PreparedOptions: same=%v exts=%v", prepGen2 == prepA1, prepGen2.Extensions())
	}
}
