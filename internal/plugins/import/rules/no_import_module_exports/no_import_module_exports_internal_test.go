package no_import_module_exports

import (
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

func TestCompileExceptionMatchersWindowsSeparators(t *testing.T) {
	const (
		pattern  = `C:\repo\src\bridge.js`
		fileName = "C:/repo/src/bridge.js"
	)

	if !compileExceptionMatchers([]string{pattern}, true)[0].Match(fileName) {
		t.Fatal("Windows-native exception did not match the normalized filename")
	}
	if compileExceptionMatchers([]string{pattern}, false)[0].Match(fileName) {
		t.Fatal("POSIX matching unexpectedly treated backslashes as separators")
	}
}

func TestResolveNodePackageEntry(t *testing.T) {
	tests := []struct {
		name        string
		packageJSON string
		files       []string
		want        string
		windows     bool
	}{
		{
			name: "package index skips extensionless file", packageJSON: `{}`,
			files: []string{"index", "index.js"}, want: "index.js",
		},
		{
			name: "explicit main accepts exact extensionless file", packageJSON: `{"main":"entry"}`,
			files: []string{"entry", "entry.js", "index.js"}, want: "entry",
		},
		{
			name: "explicit main probes CommonJS extensions", packageJSON: `{"main":"entry"}`,
			files: []string{"entry.js", "index.js"}, want: "entry.js",
		},
		{
			name: "directory main index skips extensionless file", packageJSON: `{"main":"dist"}`,
			files: []string{"dist/index", "dist/index.js", "index.js"}, want: "dist/index.js",
		},
		{
			name: "directory main ignores nested package metadata", packageJSON: `{"main":"dist"}`,
			files: []string{"dist/package.json", "dist/entry.js", "index.js"}, want: "index.js",
		},
		{
			name: "missing main target falls back to package index", packageJSON: `{"main":"missing"}`,
			files: []string{"index.js"}, want: "index.js",
		},
		{
			name: "package index checks JavaScript before JSON", packageJSON: `{}`,
			files: []string{"index.json", "index.js"}, want: "index.js",
		},
		{
			name: "explicit nonstandard extension is accepted exactly", packageJSON: `{"main":"entry.cjs"}`,
			files: []string{"entry.cjs", "index.js"}, want: "entry.cjs",
		},
		{
			name: "nonstandard extension is not inferred", packageJSON: `{"main":"entry"}`,
			files: []string{"entry.cjs", "index.js"}, want: "index.js",
		},
		{
			name: "dot main resolves the package index", packageJSON: `{"main":"."}`,
			files: []string{"index.js"}, want: "index.js",
		},
		{
			name: "POSIX absolute main remains absolute", packageJSON: `{"main":"/absolute/entry.js"}`,
			files: []string{"/absolute/entry.js", "index.js"}, want: "/absolute/entry.js",
		},
		{
			name: "POSIX backslash does not alias a separator", packageJSON: `{"main":"dist\\entry.js"}`,
			files: []string{"dist/entry.js", "index.js"}, want: "index.js",
		},
		{
			name: "Windows backslash is a separator", packageJSON: `{"main":"dist\\entry.js"}`,
			files: []string{"dist/entry.js", "index.js"}, want: "dist/entry.js", windows: true,
		},
		{
			name: "forward slash resolves on every platform", packageJSON: `{"main":"dist/entry.js"}`,
			files: []string{"dist/entry.js", "index.js"}, want: "dist/entry.js",
		},
		{
			name: "Windows absolute main remains absolute", packageJSON: `{"main":"C:/absolute/entry.js"}`,
			files: []string{"C:/absolute/entry.js", "index.js"}, want: "C:/absolute/entry.js", windows: true,
		},
		{
			name: "extensionless package index alone is not an entry", packageJSON: `{}`,
			files: []string{"index"}, want: "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := "/node-entry"
			if test.windows {
				root = "C:/node-entry"
			}
			files := map[string]string{tspath.ResolvePath(root, "package.json"): test.packageJSON}
			for _, name := range test.files {
				fileName := name
				if !tspath.IsRootedDiskPath(name) {
					fileName = tspath.ResolvePath(root, name)
				}
				files[fileName] = ""
			}
			fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
			p, err := program.NewFromRoots(program.RootOptions{
				Host: hostfs.CreateCompilerHost(root, fs), CompilerOptions: program.SourceOnlyCompilerOptions(),
				SingleThreaded: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			pkg := packagejson.FindNearest(p, tspath.ResolvePath(root, "source.js"))
			if pkg == nil {
				t.Fatal("package metadata was not found")
			}
			want := test.want
			if want != "" && !tspath.IsRootedDiskPath(want) {
				want = tspath.ResolvePath(root, want)
			}
			if got := resolveNodePackageEntryForPlatform(p, pkg, test.windows); got != want {
				t.Fatalf("resolveNodePackageEntryForPlatform() = %q, want %q", got, want)
			}
		})
	}
}

type entryCountingFS struct {
	vfs.FS
	fileChecks    atomic.Int64
	realpathCalls atomic.Int64
}

func (f *entryCountingFS) FileExists(p tspath.RootedFilePath) bool {
	f.fileChecks.Add(1)
	return f.FS.FileExists(p)
}

func (f *entryCountingFS) Realpath(p tspath.RootedPath) tspath.RootedPath {
	f.realpathCalls.Add(1)
	return f.FS.Realpath(p)
}

func TestResolveNodePackageEntrySharedFSCache(t *testing.T) {
	t.Parallel()

	const root = "/shared-entry"
	entryPath := tspath.ResolvePath(root, "dist/entry.js")
	overlay := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
		tspath.ResolvePath(root, "package.json"): `{"main":"dist/entry.js"}`,
		entryPath:                                `module.exports = 1;`,
		tspath.ResolvePath(root, "src/a.js"):     ``,
		tspath.ResolvePath(root, "src/b.js"):     ``,
	})
	counting := &entryCountingFS{FS: overlay}
	newProg := func(cwd string, rootFile string) *program.Program {
		p, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(cwd, counting),
			CompilerOptions: program.SourceOnlyCompilerOptions(),
			RootFileNames:   []string{rootFile},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	sharedFS := program.NewSharedFSCache()
	var t1, t2 program.ExternalReadTracker
	p1 := newProg(root, tspath.ResolvePath(root, "src/a.js")).WithSharedFSCache(sharedFS).WithExternalReadTracker(&t1)
	p2 := newProg("/other-cwd", tspath.ResolvePath(root, "src/b.js")).WithSharedFSCache(sharedFS).WithExternalReadTracker(&t2)

	pkg1 := packagejson.FindNearest(p1, tspath.ResolvePath(root, "src/a.js"))
	if pkg1 == nil {
		t.Fatal("p1 package metadata was not found")
	}
	if got := resolveNodePackageEntry(p1, pkg1); got != entryPath {
		t.Fatalf("p1 resolveNodePackageEntry() = %q, want %q", got, entryPath)
	}
	if !t1.ObservedExternalFS() {
		t.Fatal("p1 resolveNodePackageEntry did not record external FS read")
	}

	// Attach a fresh tracker after FindNearest so ObservedExternalFS verifies
	// propagation from the warm resolveNodePackageEntry cache hit itself.
	pkg2 := packagejson.FindNearest(p2, tspath.ResolvePath(root, "src/b.js"))
	if pkg2 == nil {
		t.Fatal("p2 package metadata was not found")
	}
	if !t2.ObservedExternalFS() {
		t.Fatal("p2 FindNearest did not record external FS read")
	}
	var t2Hit program.ExternalReadTracker
	p2Hit := p2.WithExternalReadTracker(&t2Hit)
	fileChecksBefore := counting.fileChecks.Load()
	realpathBefore := counting.realpathCalls.Load()
	if got := resolveNodePackageEntry(p2Hit, pkg2); got != entryPath {
		t.Fatalf("p2 resolveNodePackageEntry() = %q, want %q", got, entryPath)
	}
	if !t2Hit.ObservedExternalFS() {
		t.Fatal("p2 warm CachedByFS hit did not propagate ObservedExternalFS")
	}
	if got := counting.fileChecks.Load(); got != fileChecksBefore {
		t.Fatalf("p2 resolveNodePackageEntry re-checked FileExists: %d -> %d", fileChecksBefore, got)
	}
	if got := counting.realpathCalls.Load(); got != realpathBefore {
		t.Fatalf("p2 resolveNodePackageEntry re-called Realpath: %d -> %d", realpathBefore, got)
	}

	// Isolated Program without SharedFSCache observes its own VFS generation.
	isolatedEntry := tspath.ResolvePath(root, "index.js")
	isolatedFS := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
		tspath.ResolvePath(root, "package.json"): `{"main":"index.js"}`,
		isolatedEntry:                            `module.exports = 2;`,
		tspath.ResolvePath(root, "src/a.js"):     ``,
	})
	isolated, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(root, isolatedFS),
		CompilerOptions: program.SourceOnlyCompilerOptions(),
		RootFileNames:   []string{tspath.ResolvePath(root, "src/a.js")},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	isolatedPkg := packagejson.FindNearest(isolated, tspath.ResolvePath(root, "src/a.js"))
	if got := resolveNodePackageEntry(isolated, isolatedPkg); got != isolatedEntry {
		t.Fatalf("isolated resolveNodePackageEntry() = %q, want %q", got, isolatedEntry)
	}
}
