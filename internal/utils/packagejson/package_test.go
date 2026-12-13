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
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type readCountingFS struct {
	vfs.FS
	reads atomic.Int64
}

func (f *readCountingFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	f.reads.Add(1)
	return f.FS.ReadFile(p)
}

func metadataProgram(t testing.TB, files map[string]string) *program.Program {
	t.Helper()
	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	p, err := program.NewFromRoots(program.RootOptions{
		Host: hostfs.CreateCompilerHost("/package-metadata", fs), CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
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
	if pkg, decoded, text, ok := ReadOrText(nil, "/"); pkg != nil || decoded || text != "" || ok {
		t.Fatalf("ReadOrText(nil) = (%#v, %v, %q, %v), want (nil, false, \"\", false)", pkg, decoded, text, ok)
	}
}

func TestReadTextSharesCacheWithRead(t *testing.T) {
	base := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
		"/package-metadata/package.json":            `{"name":"demo","scripts":{"build":"tsc"}}`,
		"/package-metadata/invalid/package.json":    "{",
		"/package-metadata/concurrent/package.json": `{"name":"conc","exports":"./index.js"}`,
	})
	counting := &readCountingFS{FS: base}
	p, err := program.NewFromRoots(program.RootOptions{
		Host: hostfs.CreateCompilerHost("/package-metadata", counting), CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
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
	if pkg, decoded, rawText, rawOK := ReadOrText(p, "."); pkg != nil || decoded || !rawOK || rawText != text {
		t.Fatalf("ReadOrText before Read = (%#v, %v, %q, %v)", pkg, decoded, rawText, rawOK)
	}
	if reads := counting.reads.Load(); reads != 1 {
		t.Fatalf("ReadText read file %d times, want 1", reads)
	}

	// Decoding on demand via Read must reuse the cached raw manifest text and surface via ReadOrText.
	pkg := Read(p, ".")
	if pkg == nil || pkg.Field("scripts", "build") != "tsc" || pkg.Text() != text {
		t.Fatalf("Read after ReadText = %#v", pkg)
	}
	if gotPkg, decoded, rawText, rawOK := ReadOrText(p, "."); gotPkg != pkg || !decoded || !rawOK || rawText != text {
		t.Fatalf("ReadOrText after Read = (%#v, %v, %q, %v)", gotPkg, decoded, rawText, rawOK)
	}
	if reads := counting.reads.Load(); reads != 1 {
		t.Fatalf("Read after ReadText performed extra ReadFile (%d total, want 1)", reads)
	}

	// Malformed manifests are returned verbatim by ReadText and rejected by Read without rereading.
	if badPkg, decoded, bad, badOK := ReadOrText(p, "/package-metadata/invalid"); badPkg != nil || decoded || !badOK || bad != "{" {
		t.Fatalf("ReadOrText(invalid) before Read = (%#v, %v, %q, %v)", badPkg, decoded, bad, badOK)
	}
	if badPkg := Read(p, "/package-metadata/invalid"); badPkg != nil {
		t.Fatalf("Read(invalid) = %#v, want nil", badPkg)
	}
	if badPkg, decoded, bad, badOK := ReadOrText(p, "/package-metadata/invalid"); badPkg != nil || !decoded || !badOK || bad != "{" {
		t.Fatalf("ReadOrText(invalid) after Read = (%#v, %v, %q, %v)", badPkg, decoded, bad, badOK)
	}
	if reads := counting.reads.Load(); reads != 2 {
		t.Fatalf("invalid manifest reads = %d, want 2", reads)
	}

	// Missing manifests are cached across ReadText, ReadOrText, and Read.
	if missing, missingOK := ReadText(p, "/package-metadata/missing"); missingOK || missing != "" {
		t.Fatalf("ReadText(missing) = (%q, %v), want (\"\", false)", missing, missingOK)
	}
	if missingPkg := Read(p, "/package-metadata/missing"); missingPkg != nil {
		t.Fatalf("Read(missing) = %#v, want nil", missingPkg)
	}
	if missingPkg, decoded, missing, missingOK := ReadOrText(p, "/package-metadata/missing"); missingPkg != nil || !decoded || missingOK || missing != "" {
		t.Fatalf("ReadOrText(missing) after Read = (%#v, %v, %q, %v)", missingPkg, decoded, missing, missingOK)
	}
	if reads := counting.reads.Load(); reads != 3 {
		t.Fatalf("missing manifest reads = %d, want 3", reads)
	}

	// Concurrent Read and ReadOrText on the same directory must remain race-free and read once.
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			got := Read(p, "/package-metadata/concurrent")
			if got == nil || got.Field("exports") != "./index.js" {
				t.Errorf("concurrent Read = %#v", got)
			}
		})
		group.Go(func() {
			gotPkg, decoded, rawText, rawOK := ReadOrText(p, "/package-metadata/concurrent")
			if !rawOK || rawText == "" {
				t.Errorf("concurrent ReadOrText = (%#v, %v, %q, %v)", gotPkg, decoded, rawText, rawOK)
			}
			if decoded && (gotPkg == nil || gotPkg.Field("exports") != "./index.js") {
				t.Errorf("concurrent decoded ReadOrText = %#v", gotPkg)
			}
		})
	}
	group.Wait()
	if reads := counting.reads.Load(); reads != 4 {
		t.Fatalf("concurrent manifest reads = %d, want 4", reads)
	}
}
