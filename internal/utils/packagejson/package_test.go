package packagejson

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type readCountingFS struct {
	vfs.FS
	reads atomic.Int64
}

func (f *readCountingFS) ReadFile(p string) (string, bool) {
	f.reads.Add(1)
	return f.FS.ReadFile(p)
}

func metadataProgram(t testing.TB, files map[string]string) *program.Program {
	t.Helper()
	fs := utils.NewOverlayVFS(iovfs.From(fstest.MapFS{}, true), files)
	p, err := program.NewFromRoots(program.RootOptions{
		Host: utils.CreateCompilerHost("/package-metadata", fs), CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPackageGeneration(t *testing.T) {
	create := func(metadata string) *program.Program {
		return metadataProgram(t, map[string]string{
			"/package-metadata/string-bin/package.json":        metadata,
			"/package-metadata/string-bin/nested/package.json": "null",
		})
	}
	first := create(`{"bin":"bin/first.js"}`)
	name := tspath.ResolvePath("/package-metadata", "string-bin/nested/a.js")
	var packages [16]*Package
	var group sync.WaitGroup
	for index := range packages {
		group.Go(func() {
			packages[index] = FindNearestValid(first, name)
		})
	}
	group.Wait()
	pkg := packages[0]
	if pkg == nil || pkg.Field("bin") != "bin/first.js" {
		t.Fatalf("invalid nested metadata did not fall back to parent: %#v", pkg)
	}
	for _, got := range packages {
		if got != pkg {
			t.Error("package decoding was not shared within the Program")
		}
	}
	second := create(`{"bin":"bin/second.js"}`)
	if got := FindNearestValid(second, name); got == nil || got == pkg || got.Field("bin") != "bin/second.js" {
		t.Fatalf("package metadata leaked between Programs: %#v", got)
	}
}

func TestNearestPackagePolicies(t *testing.T) {
	for _, invalid := range []string{"{", "null", "[]", "42", `"text"`} {
		t.Run(invalid, func(t *testing.T) {
			p := metadataProgram(t, map[string]string{
				"/package-metadata/package.json":        `{"name":"parent","engines":{"node":">=20"}}`,
				"/package-metadata/nested/package.json": invalid,
			})
			if FindNearest(p, "/package-metadata/nested/file.js") != nil {
				t.Fatal("invalid nearest metadata changed package ownership")
			}
			pkg := FindNearestValid(p, "/package-metadata/nested/file.js")
			if pkg == nil || pkg.Directory() != "/package-metadata" || pkg.Field("engines", "node") != ">=20" {
				t.Fatalf("parent metadata = %#v", pkg)
			}
			if pkg.Field("name", "child") != nil || pkg.Field("missing") != nil {
				t.Fatal("non-object or absent field resolved")
			}
			if pkg.Text() != `{"name":"parent","engines":{"node":">=20"}}` {
				t.Fatal("original JSON changed")
			}
		})
	}
	p := metadataProgram(t, map[string]string{"/package-metadata/package.json": `{}`})
	if FindNearest(p, "/package-metadata/file.js") != FindNearestValid(p, "/package-metadata/file.js") {
		t.Fatal("lookup policies did not share a decoded package")
	}
	if Read(p, ".") != Read(p, "/package-metadata") {
		t.Fatal("relative and absolute lookup did not share a cache entry")
	}
	if FindNearest(p, "file.js") != Read(p, ".") {
		t.Fatal("relative source filename did not resolve from the Program directory")
	}
	if FindNearest(nil, "/file.js") != nil || FindNearestValid(nil, "/file.js") != nil || Read(nil, "/") != nil {
		t.Fatal("invalid Program returned metadata")
	}
	if text, ok := ReadText(nil, "/"); ok || text != "" {
		t.Fatalf("ReadText(nil) = (%q, %v), want (\"\", false)", text, ok)
	}
}

func TestReadTextSharesCacheWithRead(t *testing.T) {
	base := utils.NewOverlayVFS(iovfs.From(fstest.MapFS{}, true), map[string]string{
		"/package-metadata/package.json":         `{"name":"demo","scripts":{"build":"tsc"}}`,
		"/package-metadata/invalid/package.json": "{",
	})
	counting := &readCountingFS{FS: base}
	p, err := program.NewFromRoots(program.RootOptions{
		Host: utils.CreateCompilerHost("/package-metadata", counting), CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
	})
	if err != nil {
		t.Fatal(err)
	}
	counting.reads.Store(0)

	text, ok := ReadText(p, "/package-metadata")
	if !ok || text != `{"name":"demo","scripts":{"build":"tsc"}}` {
		t.Fatalf("ReadText = (%q, %v)", text, ok)
	}
	if got, gotOK := ReadText(p, "."); !gotOK || got != text {
		t.Fatalf("relative ReadText = (%q, %v)", got, gotOK)
	}
	if reads := counting.reads.Load(); reads != 1 {
		t.Fatalf("ReadText read file %d times, want 1", reads)
	}

	// Decoding on demand via Read must reuse the cached raw manifest text.
	pkg := Read(p, ".")
	if pkg == nil || pkg.Field("scripts", "build") != "tsc" || pkg.Text() != text {
		t.Fatalf("Read after ReadText = %#v", pkg)
	}
	if reads := counting.reads.Load(); reads != 1 {
		t.Fatalf("Read after ReadText performed extra ReadFile (%d total, want 1)", reads)
	}

	// Malformed manifests are returned verbatim by ReadText and rejected by Read without rereading.
	if bad, badOK := ReadText(p, "/package-metadata/invalid"); !badOK || bad != "{" {
		t.Fatalf("ReadText(invalid) = (%q, %v), want (\"{\", true)", bad, badOK)
	}
	if badPkg := Read(p, "/package-metadata/invalid"); badPkg != nil {
		t.Fatalf("Read(invalid) = %#v, want nil", badPkg)
	}
	if reads := counting.reads.Load(); reads != 2 {
		t.Fatalf("invalid manifest reads = %d, want 2", reads)
	}

	// Missing manifests are cached across ReadText and Read.
	if missing, missingOK := ReadText(p, "/package-metadata/missing"); missingOK || missing != "" {
		t.Fatalf("ReadText(missing) = (%q, %v), want (\"\", false)", missing, missingOK)
	}
	if missingPkg := Read(p, "/package-metadata/missing"); missingPkg != nil {
		t.Fatalf("Read(missing) = %#v, want nil", missingPkg)
	}
	if reads := counting.reads.Load(); reads != 3 {
		t.Fatalf("missing manifest reads = %d, want 3", reads)
	}
}
