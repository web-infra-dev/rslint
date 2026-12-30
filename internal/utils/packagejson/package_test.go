package packagejson

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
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

func TestPackageCachedByFSAcrossSiblingProgramsAndRootUniverse(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/mono-pkg/package.json":             `{"name":"mono-root","version":"1.0.0"}`,
		"/mono-pkg/packages/a/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":true},"files":["a.ts"]}`,
		"/mono-pkg/packages/a/a.ts":          "export const a = 1;\n",
		"/mono-pkg/packages/b/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":false},"files":["b.ts"]}`,
		"/mono-pkg/packages/b/b.ts":          "export const b = 2;\n",
	}
	base := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	counting := &readCountingFS{FS: base}

	rawA, err := hostfs.CreateProgramLenient(true, counting, "/mono-pkg/packages/a", "tsconfig.json", hostfs.CreateCompilerHost("/mono-pkg/packages/a", counting))
	if err != nil {
		t.Fatalf("rawA: %v", err)
	}
	rawB, err := hostfs.CreateProgramLenient(true, counting, "/mono-pkg/packages/b", "tsconfig.json", hostfs.CreateCompilerHost("/mono-pkg/packages/b", counting))
	if err != nil {
		t.Fatalf("rawB: %v", err)
	}
	otherFS := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
		"/mono-pkg/package.json":             `{"name":"other-root","version":"2.0.0"}`,
		"/mono-pkg/packages/c/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["c.ts"]}`,
		"/mono-pkg/packages/c/c.ts":          "export const c = 3;\n",
	})
	rawOther, err := hostfs.CreateProgramLenient(true, otherFS, "/mono-pkg/packages/c", "tsconfig.json", hostfs.CreateCompilerHost("/mono-pkg/packages/c", otherFS))
	if err != nil {
		t.Fatalf("rawOther: %v", err)
	}

	programs := program.NewOwnedFromProjectPlan([]*compiler.Program{rawA, rawB, rawOther}, new(byte))
	progA, progB, progOther := programs[0], programs[1], programs[2]
	counting.reads.Store(0)

	var tA, tB program.ExternalReadTracker
	pkgA := Read(progA.WithExternalReadTracker(&tA), "/mono-pkg")
	if pkgA == nil || pkgA.Field("name") != "mono-root" || !tA.ObservedExternalFS() {
		t.Fatalf("progA Read = %#v ext=%v", pkgA, tA.ObservedExternalFS())
	}
	pkgB := Read(progB.WithExternalReadTracker(&tB), "../..")
	if pkgB != pkgA || !tB.ObservedExternalFS() || tB.ObservedProgram() {
		t.Fatalf("progB Read did not share cached package or tracker: same=%v ext=%v prog=%v", pkgB == pkgA, tB.ObservedExternalFS(), tB.ObservedProgram())
	}
	if gotPkg, decoded, rawText, rawOK := ReadOrText(progB, "/mono-pkg"); gotPkg != pkgA || !decoded || !rawOK || rawText != pkgA.Text() {
		t.Fatalf("progB ReadOrText = (%#v, %v, %q, %v)", gotPkg, decoded, rawText, rawOK)
	}
	if reads := counting.reads.Load(); reads != 1 {
		t.Fatalf("sibling programs read package.json %d times, want 1", reads)
	}
	if pkgOther := Read(progOther, "/mono-pkg"); pkgOther == nil || pkgOther == pkgA || pkgOther.Field("name") != "other-root" {
		t.Fatalf("distinct VFS program observed leaked package.json: %#v", pkgOther)
	}

	// Streamed RootUniverse batches share package.json entries via CachedByFS.
	universeFS := &readCountingFS{FS: hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)}
	universe, err := program.NewRootUniverse(program.RootUniverseOptions{
		RootFileNames:    []string{"/mono-pkg/packages/a/a.ts", "/mono-pkg/packages/b/b.ts"},
		Host:             hostfs.CreateCompilerHost("/mono-pkg", universeFS),
		CurrentDirectory: "/mono-pkg",
		CompilerOptions:  program.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	batch1, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:  []string{"/mono-pkg/packages/a/a.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch1: %v", err)
	}
	batch2, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:  []string{"/mono-pkg/packages/b/b.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch2: %v", err)
	}
	universeFS.reads.Store(0)

	uPkg1 := Read(batch1, "/mono-pkg")
	uPkg2 := Read(batch2, "/mono-pkg")
	if uPkg1 == nil || uPkg2 != uPkg1 || uPkg1.Field("name") != "mono-root" {
		t.Fatalf("RootUniverse batches did not share package.json: %#v vs %#v", uPkg1, uPkg2)
	}
	if reads := universeFS.reads.Load(); reads != 1 {
		t.Fatalf("RootUniverse batches read package.json %d times, want 1", reads)
	}
}
