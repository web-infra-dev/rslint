package utils_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNodeVersion(t *testing.T) {
	for _, tc := range []struct {
		settings map[string]any
		want     string
	}{
		{nil, "22.0.0"},
		{map[string]any{"import/node-version": "16.0.0"}, "16.0.0"},
		{map[string]any{"import/node-version": "014.018.000"}, "14.18.0"},
		{map[string]any{"import/node-version": "0.0.0"}, "0.0.0"},
		{map[string]any{"node": map[string]any{"version": "16.0.0"}}, "22.0.0"},
	} {
		got, err := import_utils.NodeVersion(tc.settings)
		if err != nil || got.String() != tc.want {
			t.Fatalf("settings %v: got %v, %v; want %s", tc.settings, got, err, tc.want)
		}
	}
	for _, invalid := range []any{nil, false, 16, "", "16", "16.0", "v16.0.0", "^16.0.0", "16.0.0-beta.1", "16.0.0+build", "16.0.0\n", "4294967296.0.0"} {
		_, err := import_utils.NodeVersion(map[string]any{"import/node-version": invalid})
		if err == nil || err.Error() != "`import/node-version` setting must be a string in the format \"10.23.45\" (a semver version, with no leading zero)" {
			t.Fatalf("setting %v: got error %v", invalid, err)
		}
	}
}

func TestModuleSettingsIsExternalPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		settings     map[string]interface{}
		specifier    string
		resolvedPath string
		want         bool
	}{
		{
			name:         "resolved node_modules path",
			specifier:    "external-package",
			resolvedPath: "/repo/node_modules/external-package/index.d.ts",
			want:         true,
		},
		{
			name:      "unresolved bare specifier",
			specifier: "external-package",
			want:      true,
		},
		{
			name:      "unresolved relative specifier",
			specifier: "./local",
			want:      false,
		},
		{
			name:      "unresolved absolute path",
			specifier: "/repo/src/local.ts",
			want:      false,
		},
		{
			name:         "ts path alias resolved inside project",
			specifier:    "@cycles/alias-b",
			resolvedPath: "/repo/src/no-cycle/alias-b.ts",
			want:         false,
		},
		{
			name:         "custom external module folder",
			settings:     map[string]interface{}{"import/external-module-folders": []interface{}{"vendor"}},
			specifier:    "@vendor/pkg",
			resolvedPath: "/repo/vendor/pkg/index.ts",
			want:         true,
		},
		{
			name:         "explicit empty folder list disables the default",
			settings:     map[string]interface{}{"import/external-module-folders": []interface{}{}},
			specifier:    "external-package",
			resolvedPath: "/repo/node_modules/external-package/index.d.ts",
			want:         false,
		},
		{
			name:         "empty folder classifies every resolved target",
			settings:     map[string]interface{}{"import/external-module-folders": []interface{}{""}},
			specifier:    "@app/local",
			resolvedPath: "/repo/src/local.ts",
			want:         true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := import_utils.CompileModuleSettings(tt.settings).IsExternalPath(tt.specifier, tt.resolvedPath)
			if got != tt.want {
				t.Fatalf("IsExternalPath() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestModuleSettingsIsIgnoredPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		settings map[string]interface{}
		fileName string
		want     bool
	}{
		{
			name:     "array of interface strings matches as regexp",
			settings: map[string]interface{}{"import/ignore": []interface{}{"ignored-missing-default"}},
			fileName: "/repo/ignored-missing-default.ts",
			want:     true,
		},
		{
			name:     "array of strings matches as regexp",
			settings: map[string]interface{}{"import/ignore": []string{`\.css$`}},
			fileName: "/repo/styles.css",
			want:     true,
		},
		{
			name:     "non-string entries and invalid regexps are ignored",
			settings: map[string]interface{}{"import/ignore": []interface{}{123, "["}},
			fileName: "/repo/ignored-missing-default.ts",
			want:     false,
		},
		{
			name:     "missing setting does not ignore",
			settings: map[string]interface{}{},
			fileName: "/repo/ignored-missing-default.ts",
			want:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := import_utils.CompileModuleSettings(tc.settings).IsIgnoredPath(tc.fileName)
			if got != tc.want {
				t.Fatalf("IsIgnoredPath() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModuleSettingsIsInternalSpecifier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		settings  map[string]interface{}
		specifier string
		want      bool
	}{
		{
			name:      "matching regexp",
			settings:  map[string]interface{}{"import/internal-regex": `^@app(?:/|$)`},
			specifier: "@app/components/button",
			want:      true,
		},
		{
			name:      "non-matching regexp",
			settings:  map[string]interface{}{"import/internal-regex": `^@app(?:/|$)`},
			specifier: "@application/button",
		},
		{
			name:      "invalid regexp is ignored",
			settings:  map[string]interface{}{"import/internal-regex": `[`},
			specifier: "anything",
		},
		{
			name:      "missing regexp",
			specifier: "@app/button",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			compiled := import_utils.CompileModuleSettings(test.settings)
			if got := compiled.IsInternalSpecifier(test.specifier); got != test.want {
				t.Fatalf("IsInternalSpecifier(%q) = %v, want %v", test.specifier, got, test.want)
			}
		})
	}
}

func TestModuleSettingsIsCoreModuleSpecifier(t *testing.T) {
	t.Parallel()

	compiled := import_utils.CompileModuleSettings(map[string]interface{}{
		"import/core-modules": []interface{}{"virtual", "@scope/pkg", "..", "@broken/undefined", 42},
	})
	tests := []struct {
		specifier string
		want      bool
	}{
		{specifier: "fs/promises", want: true},
		{specifier: "_http_agent", want: true},
		{specifier: "node:_http_agent/extra", want: true},
		{specifier: "_stream_readable"},
		{specifier: "node:_stream_readable"},
		{specifier: "node:_stream_readable/extra"},
		{specifier: "node:sqlite/database", want: true},
		{specifier: "virtual/subpath", want: true},
		{specifier: "@scope/pkg/subpath", want: true},
		{specifier: "../missing", want: true},
		{specifier: "@broken", want: true},
		{specifier: "external-package"},
		{specifier: ""},
	}

	for _, test := range tests {
		if got := compiled.IsCoreModuleSpecifier(test.specifier); got != test.want {
			t.Errorf("IsCoreModuleSpecifier(%q) = %v, want %v", test.specifier, got, test.want)
		}
	}
}

func TestModuleSettingsIsConfiguredCoreModule(t *testing.T) {
	t.Parallel()

	var nilSettings *import_utils.ModuleSettings
	if nilSettings.IsConfiguredCoreModule("virtual") {
		t.Error("nil ModuleSettings matched configured core module")
	}

	compiled := import_utils.CompileModuleSettings(map[string]interface{}{
		"import/core-modules": []interface{}{"virtual", "@scope/pkg", ".."},
	})
	tests := []struct {
		specifier string
		want      bool
	}{
		{specifier: "virtual", want: true},
		{specifier: "@scope/pkg", want: true},
		{specifier: "..", want: true},
		{specifier: "virtual/subpath"},
		{specifier: "@scope/pkg/subpath"},
		{specifier: "../missing"},
		{specifier: "fs"},
		{specifier: ""},
	}

	for _, test := range tests {
		if got := compiled.IsConfiguredCoreModule(test.specifier); got != test.want {
			t.Errorf("IsConfiguredCoreModule(%q) = %v, want %v", test.specifier, got, test.want)
		}
	}
}

func TestIsScopedModuleSpecifier(t *testing.T) {
	t.Parallel()

	loneSurrogate := string([]byte{0xED, 0xA0, 0x80})
	tests := []struct {
		specifier string
		want      bool
	}{
		{specifier: "@scope/pkg", want: true},
		{specifier: "@scope", want: true},
		{specifier: "@a/pkg", want: true},
		{specifier: "@😀", want: true},
		{specifier: "@a"},
		{specifier: "@é"},
		{specifier: "@a/"},
		{specifier: "@a//pkg"},
		{specifier: "package"},
		{specifier: "@" + loneSurrogate},
		{specifier: "@" + loneSurrogate + loneSurrogate, want: true},
		{specifier: "@" + loneSurrogate + "/pkg", want: true},
	}

	for _, test := range tests {
		if got := import_utils.IsScopedModuleSpecifier(test.specifier); got != test.want {
			t.Errorf("IsScopedModuleSpecifier(%q) = %v, want %v", test.specifier, got, test.want)
		}
	}
}

func TestModuleSettingsIsExternalPathFromPackage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		settings      map[string]interface{}
		packagePath   string
		resolvedPath  string
		caseSensitive bool
		want          bool
	}{
		{name: "dependency inside package", packagePath: "/repo/app", resolvedPath: "/repo/app/node_modules/pkg/index.js", caseSensitive: true, want: true},
		{name: "hoisted dependency", packagePath: "/repo/packages/app", resolvedPath: "/repo/node_modules/pkg/index.js", caseSensitive: true, want: true},
		{name: "hoisted custom folder", settings: map[string]interface{}{"import/external-module-folders": []string{"vendor/"}}, packagePath: "/repo/packages/app", resolvedPath: "/repo/vendor/pkg/index.js", caseSensitive: true, want: true},
		{name: "hoisted folder prefix is not external", packagePath: "/repo/packages/app", resolvedPath: "/repo/node_modules-extra/pkg/index.js", caseSensitive: true},
		{name: "absolute external folder excludes siblings", settings: map[string]interface{}{"import/external-module-folders": []string{"/dependencies"}}, packagePath: "/repo/app", resolvedPath: "/repo/shared/index.js", caseSensitive: true},
		{name: "target outside package", packagePath: "/repo/packages/app", resolvedPath: "/repo/packages/shared/index.js", caseSensitive: true},
		{name: "sibling package prefix is outside", packagePath: "/repo/app", resolvedPath: "/repo/application/index.js", caseSensitive: true},
		{name: "package root itself is internal", packagePath: "/repo/app", resolvedPath: "/repo/app", caseSensitive: true},
		{name: "ordinary source inside package", packagePath: "/repo/app", resolvedPath: "/repo/app/src/index.js", caseSensitive: true},
		{name: "relative segments are normalized", packagePath: "/repo/app", resolvedPath: "/repo/app/src/../node_modules/pkg/index.js", caseSensitive: true, want: true},
		{name: "absolute external folder", settings: map[string]interface{}{"import/external-module-folders": []string{"/dependencies"}}, packagePath: "/repo", resolvedPath: "/dependencies/pkg/index.js", caseSensitive: true, want: true},
		{name: "custom folder exact root", settings: map[string]interface{}{"import/external-module-folders": []string{"vendor"}}, packagePath: "/repo/app", resolvedPath: "/repo/app/vendor", caseSensitive: true, want: true},
		{name: "custom folder sibling prefix", settings: map[string]interface{}{"import/external-module-folders": []string{"vendor"}}, packagePath: "/repo/app", resolvedPath: "/repo/app/vendor-extra/pkg/index.js", caseSensitive: true},
		{name: "empty folder denotes package root", settings: map[string]interface{}{"import/external-module-folders": []string{""}}, packagePath: "/repo", resolvedPath: "/repo/src/local.js", caseSensitive: true, want: true},
		{name: "explicit empty folders keep package target internal", settings: map[string]interface{}{"import/external-module-folders": []string{}}, packagePath: "/repo", resolvedPath: "/repo/node_modules/pkg/index.js", caseSensitive: true},
		{name: "explicit empty folders keep outside target internal", settings: map[string]interface{}{"import/external-module-folders": []string{}}, packagePath: "/repo/app", resolvedPath: "/repo/shared/index.js", caseSensitive: true},
		{name: "case insensitive host", packagePath: "/REPO/APP", resolvedPath: "/repo/app/NODE_MODULES/pkg/index.js", want: true},
		{name: "case sensitive host treats casing mismatch as outside", packagePath: "/REPO/APP", resolvedPath: "/repo/app/src/index.js", caseSensitive: true},
		{name: "Windows drive roots are case insensitive", packagePath: "C:/repo/app", resolvedPath: "c:/repo/app/node_modules/pkg/index.js", caseSensitive: true, want: true},
		{name: "target on another Windows drive is internal", packagePath: "C:/repo/app", resolvedPath: "D:/deps/pkg/index.js", caseSensitive: false},
		{name: "empty resolved path is never external", packagePath: "/repo/app", caseSensitive: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			compiled := import_utils.CompileModuleSettings(test.settings)
			got := compiled.IsExternalPathFromPackage(test.packagePath, test.resolvedPath, test.caseSensitive)
			if got != test.want {
				t.Fatalf("IsExternalPathFromPackage() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestModuleSettingsIsExternalModuleInFolder(t *testing.T) {
	t.Parallel()
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	packagePath := tspath.ResolvePath(root, "packages/app")
	for _, directory := range []string{
		"packages/app/src",
		"packages/shared",
		"packages/types-linked",
		"node_modules/linked",
		"node_modules/@scope/linked",
		"vendor/custom",
		"absolute/installed",
	} {
		if err := os.MkdirAll(filepath.FromSlash(tspath.ResolvePath(root, directory)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.FromSlash(tspath.ResolvePath(root, "node_modules/single.js")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	newProgram := func() *program.Program {
		t.Helper()
		p, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(packagePath, osvfs.FS()),
			CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue, NoLib: core.TSTrue},
			RootFileNames:   []string{tspath.ResolvePath(root, "node_modules/single.js")},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := newProgram()
	for _, tc := range []struct {
		name         string
		folders      any
		pkgPath      string
		specifier    string
		resolvedPath string
		want         bool
	}{
		{name: "hoisted package", specifier: "linked/subpath", resolvedPath: tspath.ResolvePath(root, "node_modules/linked/subpath.js"), want: true},
		{name: "scoped package", specifier: "@scope/linked/subpath", resolvedPath: tspath.ResolvePath(root, "node_modules/@scope/linked/subpath.js"), want: true},
		{name: "outside-package target stays external (e.g. symlinked @types or redirect)", specifier: "linked", resolvedPath: tspath.ResolvePath(root, "packages/types-linked/index.d.ts"), want: true},
		{name: "missing package", specifier: "missing", resolvedPath: tspath.ResolvePath(root, "packages/shared/index.js")},
		{name: "no prefix match", specifier: "link", resolvedPath: tspath.ResolvePath(root, "node_modules/linked/index.js")},
		{name: "single file", specifier: "single.js", resolvedPath: tspath.ResolvePath(root, "node_modules/single.js"), want: true},
		{name: "no implicit extension", specifier: "single", resolvedPath: tspath.ResolvePath(root, "node_modules/single.js")},
		{name: "disabled folders", folders: []string{}, specifier: "linked", resolvedPath: tspath.ResolvePath(root, "node_modules/linked/index.js")},
		{name: "custom folder", folders: []string{"vendor/"}, specifier: "custom/subpath", resolvedPath: tspath.ResolvePath(root, "vendor/custom/subpath.js"), want: true},
		{name: "absolute folder", folders: []string{tspath.ResolvePath(root, "absolute")}, specifier: "installed", resolvedPath: tspath.ResolvePath(root, "absolute/installed/index.js"), want: true},
		{name: "absolute folder miss", folders: []string{tspath.ResolvePath(root, "absolute")}, specifier: "linked", resolvedPath: tspath.ResolvePath(root, "node_modules/linked/index.js")},
		{name: "empty folder walks ancestors", folders: []string{""}, specifier: "vendor/custom", resolvedPath: tspath.ResolvePath(root, "vendor/custom/index.js"), want: true},
		{name: "empty specifier", specifier: "", resolvedPath: tspath.ResolvePath(root, "packages/shared/index.js")},
		{name: "empty resolved path", specifier: "linked", resolvedPath: ""},
		{name: "relative package path does not panic", pkgPath: "packages/app", specifier: "linked", resolvedPath: tspath.ResolvePath(root, "packages/shared/index.js")},
		{name: "relative resolved path does not panic", specifier: "linked", resolvedPath: "src/local.js"},
		{name: "backslash traversal does not escape external folder", specifier: `x\..\..`, resolvedPath: tspath.ResolvePath(root, "packages/shared/index.js")},
		{name: "scoped parent traversal does not match external folder", folders: []string{""}, specifier: "@scope/..", resolvedPath: tspath.ResolvePath(root, "packages/shared/index.js")},
		{name: "drive-letter specifier does not replace folder", specifier: "C:/foo", resolvedPath: tspath.ResolvePath(root, "packages/shared/index.js")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := map[string]any{}
			if tc.folders != nil {
				settings["import/external-module-folders"] = tc.folders
			}
			pkgPath := tc.pkgPath
			if pkgPath == "" {
				pkgPath = packagePath
			}
			compiled := import_utils.CompileModuleSettings(settings)
			if got := compiled.IsExternalModuleInFolder(p, pkgPath, tc.specifier, tc.resolvedPath, import_utils.ExternalResolutionCacheKey{}, nil); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	compiled := import_utils.CompileModuleSettings(nil)
	laterResolved := tspath.ResolvePath(root, "node_modules/later/subpath.js")
	if compiled.IsExternalModuleInFolder(p, packagePath, "later/subpath", laterResolved, import_utils.ExternalResolutionCacheKey{}, nil) {
		t.Fatal("missing package was found")
	}
	if err := os.MkdirAll(filepath.FromSlash(tspath.ResolvePath(root, "node_modules/later")), 0o755); err != nil {
		t.Fatal(err)
	}
	if compiled.IsExternalModuleInFolder(p, packagePath, "later/another-subpath", tspath.ResolvePath(root, "node_modules/later/another.js"), import_utils.ExternalResolutionCacheKey{}, nil) {
		t.Fatal("one generation did not share its package lookup")
	}
	if !compiled.IsExternalModuleInFolder(newProgram(), packagePath, "later/subpath", laterResolved, import_utils.ExternalResolutionCacheKey{}, nil) {
		t.Fatal("new generation reused a stale package lookup")
	}
}

func TestModuleSettingsIsExternalModuleInFolderSymlinks(t *testing.T) {
	t.Parallel()
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	packagePath := tspath.ResolvePath(root, "packages/app")
	for _, directory := range []string{
		"packages/app/dist/esm",
		"packages/app/dist/compat",
		"packages/app/src/node_modules/nested-unused",
		"packages/app/src/node_modules/nested-copy",
		"packages/app/src/node_modules/@types/nested-copy",
		"packages/app/src/node_modules/@repro",
		"packages/app/tools/node_modules/nested-copy",
		"packages/app/tools/vendor/vendor-self",
		"packages/app/vendor",
		"packages/app/packages/compat",
		"packages/app/packages/types-lib",
		"packages/app/fixtures/subpackage",
		"packages/app/node_modules/@repro",
		"packages/vendor/vendor-self",
		"packages/shared",
		"dist/shared",
		"libs",
		"src/node_modules/nested-real",
		"node_modules/nested-real",
		"node_modules/@types",
		"node_modules/@repro/shadowed-self",
		"node_modules/@repro",
	} {
		if err := os.MkdirAll(filepath.FromSlash(tspath.ResolvePath(root, directory)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{
		"packages/app/package.json",
		"packages/app/dist/esm/package.json",
		"packages/app/dist/esm/index.d.ts",
		"packages/app/dist/compat/index.d.ts",
		"packages/app/src/index.ts",
		"packages/app/src/node_modules/nested-copy/index.ts",
		"packages/app/src/node_modules/@types/nested-copy/index.d.ts",
		"packages/app/tools/node_modules/nested-copy/extra.js",
		"packages/app/tools/vendor/vendor-self/extra.js",
		"packages/app/packages/compat/package.json",
		"packages/app/packages/compat/extra.ts",
		"packages/app/packages/types-lib/package.json",
		"packages/app/packages/types-lib/index.d.ts",
		"packages/app/fixtures/subpackage/index.js",
		"packages/shared/index.ts",
		"packages/shared/extra.ts",
		"dist/shared/index.d.ts",
		"libs/single.js",
		"src/index.ts",
		"src/node_modules/nested-real/index.ts",
	} {
		if err := os.WriteFile(filepath.FromSlash(tspath.ResolvePath(root, file)), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range []struct{ target, link string }{
		{target: "../..", link: "packages/app/node_modules/@repro/self"},
		{target: "../..", link: "packages/app/node_modules/@repro/shadowed-self"},
		{target: "..", link: "packages/app/node_modules/nested-copy"},
		{target: "..", link: "packages/app/node_modules/nested-sibling"},
		{target: "..", link: "packages/app/node_modules/nested-compat"},
		{target: "..", link: "packages/app/node_modules/nested-typed"},
		{target: "..", link: "packages/app/node_modules/nested-hoisted-types"},
		{target: "..", link: "packages/app/node_modules/nested-fallback"},
		{target: "..", link: "packages/app/node_modules/vendor-self"},
		{target: "..", link: "packages/app/vendor/vendor-self"},
		{target: "../../app/src/index.ts", link: "packages/vendor/vendor-self/feature.js"},
		{target: "../../../shared", link: "packages/app/src/node_modules/nested-sibling"},
		{target: "../../packages/compat", link: "packages/app/src/node_modules/nested-compat"},
		{target: "../../../packages/types-lib", link: "packages/app/src/node_modules/@types/nested-typed"},
		{target: "../../..", link: "packages/app/src/node_modules/@repro/hoisted-self"},
		{target: "../../packages/app/packages/types-lib", link: "node_modules/@types/nested-hoisted-types"},
		{target: "../packages/app/packages/compat", link: "node_modules/nested-fallback"},
		{target: "../../packages/app", link: "node_modules/@repro/hoisted-self"},
		{target: "../../packages/shared", link: "node_modules/@repro/shared"},
		{target: "../packages/app/fixtures/subpackage", link: "node_modules/subpackage"},
		{target: "..", link: "node_modules/root-pkg"},
		{target: "../libs/single.js", link: "node_modules/single-link.js"},
		{target: "packages", link: "symlinked-packages"},
	} {
		if err := os.Symlink(filepath.FromSlash(entry.target), filepath.FromSlash(tspath.ResolvePath(root, entry.link))); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(packagePath, osvfs.FS()),
		CompilerOptions: &core.CompilerOptions{AllowJs: core.TSTrue, NoLib: core.TSTrue},
		RootFileNames:   []string{tspath.ResolvePath(root, "packages/app/src/index.ts")},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	probeThroughCandidate := func(candidate, target, fallback string) func(vfs.FS) string {
		return func(fsys vfs.FS) string {
			if fsys.FileExists(tspath.RootedFilePathFromAbsolute(candidate)) || fsys.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(candidate)) {
				return target
			}
			return fallback
		}
	}
	for _, tc := range []struct {
		name          string
		folders       any
		pkgPath       string
		specifier     string
		resolvedPath  string
		resolveWithFS func(vfs.FS) string
		want          bool
	}{
		{
			name:          "local self-link stays internal",
			pkgPath:       packagePath,
			specifier:     "@repro/self",
			resolvedPath:  tspath.ResolvePath(root, "packages/app/src/index.ts"),
			resolveWithFS: probeThroughCandidate(tspath.ResolvePath(root, "packages/app/node_modules/@repro/self"), tspath.ResolvePath(root, "packages/app/src/index.ts"), ""),
		},
		{
			name:          "local self-link with nested marker package.json stays internal",
			pkgPath:       packagePath,
			specifier:     "@repro/self/esm",
			resolvedPath:  tspath.ResolvePath(root, "packages/app/dist/esm/index.d.ts"),
			resolveWithFS: probeThroughCandidate(tspath.ResolvePath(root, "packages/app/node_modules/@repro/self/dist/esm/index.d.ts"), tspath.ResolvePath(root, "packages/app/dist/esm/index.d.ts"), ""),
		},
		{
			name:         "package-root self-link shadowed by nearer src/node_modules copy stays external",
			pkgPath:      packagePath,
			specifier:    "nested-copy",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/node_modules/nested-copy/index.ts"),
			want:         true,
		},
		{
			name:         "package-root self-link with additional tools/node_modules search path stays external",
			pkgPath:      packagePath,
			specifier:    "nested-copy/extra",
			resolvedPath: tspath.ResolvePath(root, "packages/app/tools/node_modules/nested-copy/extra.js"),
			want:         true,
		},
		{
			name:         "package-root self-link with additional tools/vendor search path stays external",
			folders:      []string{"vendor"},
			pkgPath:      packagePath,
			specifier:    "vendor-self/extra",
			resolvedPath: tspath.ResolvePath(root, "packages/app/tools/vendor/vendor-self/extra.js"),
			want:         true,
		},
		{
			name:         "package-root self-link with ./vendor/ external folder stays external",
			folders:      []string{"./vendor/"},
			pkgPath:      packagePath,
			specifier:    "vendor-self/extra",
			resolvedPath: tspath.ResolvePath(root, "packages/app/tools/vendor/vendor-self/extra.js"),
			want:         true,
		},
		{
			name:         "package-root self-link with ../vendor external folder hides sibling vendor package",
			folders:      []string{"node_modules", "../vendor"},
			pkgPath:      packagePath,
			specifier:    "vendor-self/feature",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
			resolveWithFS: probeThroughCandidate(
				tspath.ResolvePath(root, "packages/vendor/vendor-self/feature.js"),
				tspath.ResolvePath(root, "packages/app/src/index.ts"),
				"",
			),
			want: true,
		},
		{
			name:         "package-root self-link with absolute sibling vendor folder hides sibling vendor package",
			folders:      []string{"node_modules", tspath.ResolvePath(root, "packages/vendor")},
			pkgPath:      packagePath,
			specifier:    "vendor-self/feature",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
			resolveWithFS: probeThroughCandidate(
				tspath.ResolvePath(root, "packages/vendor/vendor-self/feature.js"),
				tspath.ResolvePath(root, "packages/app/src/index.ts"),
				"",
			),
			want: true,
		},
		{
			name:         "package-root self-link with nearer src/node_modules @types copy stays external",
			pkgPath:      packagePath,
			specifier:    "nested-copy",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/node_modules/@types/nested-copy/index.d.ts"),
			want:         true,
		},
		{
			name:         "package-root self-link with nearer src/node_modules @types nested workspace symlink stays external",
			pkgPath:      packagePath,
			specifier:    "nested-typed",
			resolvedPath: tspath.ResolvePath(root, "packages/app/packages/types-lib/index.d.ts"),
			resolveWithFS: probeThroughCandidate(
				tspath.ResolvePath(root, "packages/app/src/node_modules/@types/nested-typed/index.d.ts"),
				tspath.ResolvePath(root, "packages/app/packages/types-lib/index.d.ts"),
				tspath.ResolvePath(root, "packages/app/src/index.ts"),
			),
			want: true,
		},
		{
			name:         "package-root self-link with hoisted @types nested workspace symlink stays external for declarations",
			pkgPath:      packagePath,
			specifier:    "nested-hoisted-types",
			resolvedPath: tspath.ResolvePath(root, "packages/app/packages/types-lib/index.d.ts"),
			want:         true,
		},
		{
			name:         "package-root self-link with unused hoisted @types keeps in-package target internal",
			pkgPath:      packagePath,
			specifier:    "nested-hoisted-types",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
		},
		{
			name:         "nested self-link keeps preserved path under src/node_modules external",
			pkgPath:      packagePath,
			specifier:    "@repro/hoisted-self",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/node_modules/@repro/hoisted-self/src/index.ts"),
			want:         true,
		},
		{
			name:         "nested self-link keeps preserved path under ./node_modules external",
			folders:      []string{"./node_modules"},
			pkgPath:      packagePath,
			specifier:    "@repro/hoisted-self",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/node_modules/@repro/hoisted-self/src/index.ts"),
			want:         true,
		},
		{
			name:         "package-root self-link with ./node_modules hides nearer non-self symlink during re-resolution",
			folders:      []string{"./node_modules"},
			pkgPath:      packagePath,
			specifier:    "nested-compat",
			resolvedPath: tspath.ResolvePath(root, "packages/app/packages/compat/extra.ts"),
			resolveWithFS: probeThroughCandidate(
				tspath.ResolvePath(root, "packages/app/src/node_modules/nested-compat/extra.ts"),
				tspath.ResolvePath(root, "packages/app/packages/compat/extra.ts"),
				"",
			),
			want: true,
		},
		{
			name:         "package-root self-link shadowed by nearer src/node_modules sibling symlink stays external",
			pkgPath:      packagePath,
			specifier:    "nested-sibling",
			resolvedPath: tspath.ResolvePath(root, "packages/shared/index.ts"),
			want:         true,
		},
		{
			name:         "package-root self-link shadowed by nearer src/node_modules nested workspace symlink stays external",
			pkgPath:      packagePath,
			specifier:    "nested-compat",
			resolvedPath: tspath.ResolvePath(root, "packages/app/packages/compat/extra.ts"),
			resolveWithFS: probeThroughCandidate(
				tspath.ResolvePath(root, "packages/app/src/node_modules/nested-compat/extra.ts"),
				tspath.ResolvePath(root, "packages/app/packages/compat/extra.ts"),
				"",
			),
			want: true,
		},
		{
			name:         "package-root self-link shadowed by nearer src/node_modules redirecting to shared dist stays external",
			pkgPath:      packagePath,
			specifier:    "nested-compat",
			resolvedPath: tspath.ResolvePath(root, "packages/app/dist/compat/index.d.ts"),
			resolveWithFS: probeThroughCandidate(
				tspath.ResolvePath(root, "packages/app/src/node_modules/nested-compat/package.json"),
				tspath.ResolvePath(root, "packages/app/dist/compat/index.d.ts"),
				tspath.ResolvePath(root, "packages/app/src/index.ts"),
			),
			want: true,
		},
		{
			name:          "package-root self-link with unused nearer src/node_modules copy stays internal when resolved in package",
			pkgPath:       packagePath,
			specifier:     "nested-copy",
			resolvedPath:  tspath.ResolvePath(root, "packages/app/src/index.ts"),
			resolveWithFS: probeThroughCandidate(tspath.ResolvePath(root, "packages/app/node_modules/nested-copy"), tspath.ResolvePath(root, "packages/app/src/index.ts"), ""),
		},
		{
			name:         "symlinked packagePath still finds nearer src/node_modules copy",
			pkgPath:      tspath.ResolvePath(root, "symlinked-packages/app"),
			specifier:    "nested-copy",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/node_modules/nested-copy/index.ts"),
			want:         true,
		},
		{
			name:         "local self-link keeps in-package import internal despite outer package",
			pkgPath:      packagePath,
			specifier:    "@repro/shadowed-self",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
		},
		{
			name:         "local self-link still lets outer package supply outside subpath",
			pkgPath:      packagePath,
			specifier:    "@repro/shadowed-self/extra",
			resolvedPath: tspath.ResolvePath(root, "packages/shared/extra.ts"),
			want:         true,
		},
		{
			name:         "local self-link still lets outer nested workspace supply subpath",
			pkgPath:      packagePath,
			specifier:    "nested-fallback/extra",
			resolvedPath: tspath.ResolvePath(root, "packages/app/packages/compat/extra.ts"),
			want:         true,
		},
		{
			name:         "local self-link keeps root import internal despite outer nested workspace fallback",
			pkgPath:      packagePath,
			specifier:    "nested-fallback",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
		},
		{
			name:         "unused nested node_modules inside package does not mark local import external",
			pkgPath:      packagePath,
			specifier:    "nested-unused",
			resolvedPath: tspath.ResolvePath(root, "packages/shared/index.ts"),
		},
		{
			name:         "ancestor workspace self-link stays internal",
			pkgPath:      packagePath,
			specifier:    "@repro/hoisted-self/subpath",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
		},
		{
			name:         "nested marker package with parent self-link stays internal",
			pkgPath:      tspath.ResolvePath(root, "packages/app/src"),
			specifier:    "@repro/self",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
		},
		{
			name:         "workspace sibling symlink stays external",
			pkgPath:      packagePath,
			specifier:    "@repro/shared/index",
			resolvedPath: tspath.ResolvePath(root, "packages/shared/index.ts"),
			want:         true,
		},
		{
			name:         "workspace root symlink with shared declaration outside target stays external",
			pkgPath:      root,
			specifier:    "@repro/shared",
			resolvedPath: tspath.ResolvePath(root, "dist/shared/index.d.ts"),
			want:         true,
		},
		{
			name:         "nested node_modules installation with outer package stays external",
			pkgPath:      root,
			specifier:    "nested-real",
			resolvedPath: tspath.ResolvePath(root, "src/node_modules/nested-real/index.ts"),
			want:         true,
		},
		{
			name:         "sub-package symlink inside package stays external",
			pkgPath:      packagePath,
			specifier:    "subpackage/module",
			resolvedPath: tspath.ResolvePath(root, "packages/app/fixtures/subpackage/index.js"),
			want:         true,
		},
		{
			name:         "child package importing root package symlink stays external",
			pkgPath:      packagePath,
			specifier:    "root-pkg",
			resolvedPath: tspath.ResolvePath(root, "src/index.ts"),
			want:         true,
		},
		{
			name:         "local self-link with trailing slash stays internal",
			pkgPath:      packagePath + "/",
			specifier:    "@repro/self",
			resolvedPath: tspath.ResolvePath(root, "packages/app/src/index.ts"),
		},
		{
			name:         "unsaved file under symlinked parent stays internal",
			pkgPath:      tspath.ResolvePath(root, "symlinked-packages/app/src"),
			specifier:    "@repro/self",
			resolvedPath: tspath.ResolvePath(root, "symlinked-packages/app/src/newdir/unsaved.ts"),
		},
		{
			name:         "single file symlink stays external",
			pkgPath:      packagePath,
			specifier:    "single-link.js",
			resolvedPath: tspath.ResolvePath(root, "libs/single.js"),
			want:         true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := map[string]any{}
			if tc.folders != nil {
				settings["import/external-module-folders"] = tc.folders
			}
			compiled := import_utils.CompileModuleSettings(settings)
			if got := compiled.IsExternalModuleInFolder(p, tc.pkgPath, tc.specifier, tc.resolvedPath, import_utils.ExternalResolutionCacheKey{}, tc.resolveWithFS); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("self-link decision reuses cached re-resolution per program generation", func(t *testing.T) {
		t.Parallel()
		compiled := import_utils.CompileModuleSettings(nil)
		cacheKey := import_utils.ExternalResolutionCacheKey{
			Resolver:  "default-ts",
			SourceDir: tspath.ResolvePath(root, "packages/app/src"),
		}
		target := tspath.ResolvePath(root, "packages/app/src/index.ts")
		calls := 0
		resolve := func(vfs.FS) string {
			calls++
			return target
		}
		for range 10 {
			if compiled.IsExternalModuleInFolder(p, packagePath, "@repro/self", target, cacheKey, resolve) {
				t.Fatal("self-link unexpectedly classified as external")
			}
		}
		if calls != 1 {
			t.Fatalf("resolveWithFS called %d times, want 1", calls)
		}
	})
}
