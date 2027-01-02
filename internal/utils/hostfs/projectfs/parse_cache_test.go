package projectfs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/zeebo/xxh3"
)

type readCountingFS struct {
	vfs.FS
	mu    sync.Mutex
	reads map[string]int
}

func newReadCountingFS(base vfs.FS) *readCountingFS {
	return &readCountingFS{FS: base, reads: make(map[string]int)}
}

func (f *readCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	f.reads[path.AsString()]++
	f.mu.Unlock()
	return f.FS.ReadFile(path)
}

func (f *readCountingFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[path]
}

type memoryReadFS struct {
	vfs.FS
	mu        sync.Mutex
	contents  map[string]string
	realPaths map[string]string
	reads     map[string]int
}

func newMemoryReadFS(contents map[string]string) *memoryReadFS {
	return &memoryReadFS{
		FS:        bundled.WrapFS(osvfs.FS()),
		contents:  contents,
		realPaths: make(map[string]string),
		reads:     make(map[string]int),
	}
}

func (f *memoryReadFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := path.AsString()
	f.reads[p]++
	text, ok := f.contents[p]
	return text, ok
}

func (f *memoryReadFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.mu.Lock()
	defer f.mu.Unlock()
	if realpath := f.realPaths[path.AsString()]; realpath != "" {
		return tspath.RootedPathFromAbsolute(realpath)
	}
	return path
}

func (f *memoryReadFS) set(path string, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contents[path] = text
}

func (f *memoryReadFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[path]
}

// valueReadFS deliberately has a non-pointer dynamic type. The source
// snapshot layer must bypass it because value equality is not FS identity.
type valueReadFS struct {
	vfs.FS
	source *memoryReadFS
}

func (f valueReadFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	return f.source.ReadFile(path)
}

type divergentConcurrentFS struct {
	vfs.FS
	path       string
	wantReads  int
	mu         sync.Mutex
	reads      int
	allStarted chan struct{}
	release    chan struct{}
}

func (f *divergentConcurrentFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if path.AsString() != f.path {
		return "", false
	}
	f.mu.Lock()
	f.reads++
	readNumber := f.reads
	if f.reads == f.wantReads {
		close(f.allStarted)
	}
	f.mu.Unlock()
	<-f.release
	return fmt.Sprintf("export const value = %d;\n", readNumber), true
}

func (f *divergentConcurrentFS) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

type blockingGenerationFS struct {
	vfs.FS
	path    string
	mu      sync.Mutex
	text    string
	reads   int
	started chan struct{}
	release chan struct{}
}

type panicOnceSourceFS struct {
	vfs.FS
	path    string
	text    string
	mu      sync.Mutex
	reads   int
	started chan struct{}
	release chan struct{}
}

func (f *panicOnceSourceFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if path.AsString() != f.path {
		return f.FS.ReadFile(path)
	}
	f.mu.Lock()
	f.reads++
	first := f.reads == 1
	f.mu.Unlock()
	if first {
		close(f.started)
		<-f.release
		panic("source read panic")
	}
	return f.text, true
}

func (f *panicOnceSourceFS) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *blockingGenerationFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if path.AsString() != f.path {
		return "", false
	}
	f.mu.Lock()
	f.reads++
	first := f.reads == 1
	text := f.text
	f.mu.Unlock()
	if first {
		close(f.started)
		<-f.release
	}
	return text, true
}

func (f *blockingGenerationFS) setText(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.text = text
}

func testParseOpts(fileName string, emi ast.ExternalModuleIndicatorOptions) ast.SourceFileParseOptions {
	rooted := tspath.RootedFilePathFromAbsolute(fileName)
	return ast.SourceFileParseOptions{
		FileName:                       rooted,
		PathKey:                        tspath.CaseSensitive.PathKey(rooted.AsPath()),
		ExternalModuleIndicatorOptions: emi,
	}
}

// assertParseEquivalent asserts two SourceFiles are equivalent parses of the
// same text: full-tree byte comparison via the --api encoder (which also
// pins I3 — the encoded header hash bytes stay zero) plus field-by-field
// parse diagnostics.
func assertParseEquivalent(t *testing.T, a, b *ast.SourceFile) {
	t.Helper()
	encA, errA := api.EncodeAST(a)
	encB, errB := api.EncodeAST(b)
	if errA != nil || errB != nil {
		t.Fatalf("EncodeAST failed: %v / %v", errA, errB)
	}
	if !bytes.Equal(encA, encB) {
		t.Fatalf("re-parsed AST encoding differs (len %d vs %d)", len(encA), len(encB))
	}
	da, db := a.Diagnostics(), b.Diagnostics()
	if len(da) != len(db) {
		t.Fatalf("diagnostics count differs: %d vs %d", len(da), len(db))
	}
	for i := range da {
		if da[i].Code() != db[i].Code() || da[i].Pos() != db[i].Pos() ||
			da[i].End() != db[i].End() || da[i].MessageKey() != db[i].MessageKey() {
			t.Fatalf("diagnostic %d differs: %v vs %v", i, da[i], db[i])
		}
	}
}

func TestParseCache_SameKeySameObject(t *testing.T) {
	c := &ParseCache{}
	opts := testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{})
	text := "export const x: number = 1;\n"

	sf1 := c.acquire(opts, text)
	sf2 := c.acquire(opts, text)
	if sf1 != sf2 {
		t.Fatal("same (opts, text) must return the same shared object")
	}
}

func TestParseCache_DifferentContentNotShared(t *testing.T) {
	c := &ParseCache{}
	opts := testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{})

	sf1 := c.acquire(opts, "export const x = 1;\n")
	sf2 := c.acquire(opts, "export const x = 2;\n")
	if sf1 == sf2 {
		t.Fatal("different content must not share an object")
	}
}

func TestParseCache_DifferentEMIOptionsNotShared(t *testing.T) {
	c := &ParseCache{}
	text := "const x = 1;\n"
	sf1 := c.acquire(testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{}), text)
	sf2 := c.acquire(testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{Force: true}), text)
	if sf1 == sf2 {
		t.Fatal("different ExternalModuleIndicatorOptions must not share an object")
	}
}

func TestASTCacheReadsCurrentHost(t *testing.T) {
	const fileName = "/virtual/current.ts"
	const original = "export const value = 1;\n"
	firstFS := newMemoryReadFS(map[string]string{fileName: original})
	secondFS := newMemoryReadFS(map[string]string{fileName: original})
	cache := NewParseCache()
	firstHost := WithASTCache(hostfs.CreateCompilerHost("/virtual", firstFS), cache)
	secondHost := WithASTCache(hostfs.CreateCompilerHost("/virtual", secondFS), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})
	first := firstHost.GetSourceFile(opts)
	if first == nil || secondHost.GetSourceFile(opts) != first {
		t.Fatal("matching source versions did not share the AST")
	}
	const changed = "export const value = 2;\n"
	secondFS.set(fileName, changed)
	updated := secondHost.GetSourceFile(opts)
	if updated == nil || updated == first || updated.Text() != changed || first.Text() != original {
		t.Fatal("AST cache did not preserve both source generations")
	}
	if firstHost.GetSourceFile(opts) != first {
		t.Fatal("one host's edit changed the other host's source")
	}
	cache.RetainOnly(nil)
	if secondHost.GetSourceFile(opts) == updated {
		t.Fatal("evicted AST remained cached")
	}
}

func TestCachingHost_SourceSnapshotSharedAcrossParseOptions(t *testing.T) {
	fileName := "/virtual/options.ts"
	fs := newMemoryReadFS(map[string]string{fileName: "const value = 1;\n"})
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	if text, ok := cache.ReadSourceText(fs, fileName); !ok || text != "const value = 1;\n" {
		t.Fatalf("construction preflight returned %q, %v", text, ok)
	}

	regular := host.GetSourceFile(testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{}))
	forced := host.GetSourceFile(testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{Force: true}))
	if regular == nil || forced == nil {
		t.Fatal("both parse-option variants must produce a SourceFile")
	}
	if regular == forced {
		t.Fatal("different parse options must retain distinct AST entries")
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("source text must be shared across parse options, reads = %d, want 1", got)
	}
}

func TestSourceSnapshotHostSharesTextWithoutSharingAST(t *testing.T) {
	fileName := "/virtual/standalone.ts"
	fs := newMemoryReadFS(map[string]string{fileName: "export const value = 1;\n"})
	host := WithSourceSnapshots(hostfs.CreateCompilerHost("/virtual", fs), &ParseCache{})
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	first := host.GetSourceFile(opts)
	if first == nil {
		t.Fatal("first standalone parse returned nil")
	}
	binder.BindSourceFile(first)
	second := host.GetSourceFile(opts)
	if second == nil {
		t.Fatal("second standalone parse returned nil")
	}
	if first == second {
		t.Fatal("standalone parses must not publish ASTs into the shared Program cache")
	}
	if second.IsBound() {
		t.Fatal("binding one standalone AST must not mutate a later parse")
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("standalone parses must still share source text, reads = %d, want 1", got)
	}
	assertParseEquivalent(t, first, second)
}

func TestCachingHost_SourceSnapshotReadOnceAcrossPrograms(t *testing.T) {
	tmpDir := t.TempDir()
	fileName := tspath.NormalizePath(filepath.Join(tmpDir, "shared.ts"))
	if err := os.WriteFile(fileName, []byte("export const shared = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs := newReadCountingFS(bundled.WrapFS(cachedvfs.From(osvfs.FS())))
	cache := &ParseCache{}
	build := func() *compiler.Program {
		t.Helper()
		host := WithParseCache(hostfs.CreateCompilerHost(tmpDir, fs), cache)
		program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
			NoLib:     core.TSTrue,
			NoResolve: core.TSTrue,
		}, []string{fileName}, host)
		if err != nil {
			t.Fatal(err)
		}
		return program
	}

	firstProgram := build()
	secondProgram := build()
	first := firstProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName))
	second := secondProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName))
	if first == nil || second == nil {
		t.Fatal("shared source must be present in both Programs")
	}
	if first != second {
		t.Fatal("same source and parse inputs must share the AST across Programs")
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("same source must be read once per generation, reads = %d", got)
	}

	cache.InvalidateSourceSnapshots()
	third := build().GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName))
	if got := fs.readCount(fileName); got != 2 {
		t.Fatalf("new generation must read source again, reads = %d", got)
	}
	if third != first {
		t.Fatal("unchanged content after invalidation must reuse the content-keyed AST")
	}
}

func TestCachingHost_ChangedContentRequiresInvalidation(t *testing.T) {
	fileName := "/virtual/change.ts"
	oldText := "export const value = 1;\n"
	newText := "export const value = 2;\n"
	fs := newMemoryReadFS(map[string]string{fileName: oldText})
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	oldSource := host.GetSourceFile(opts)
	fs.set(fileName, newText)
	frozenSource := host.GetSourceFile(opts)
	if frozenSource != oldSource || frozenSource.Text() != oldText {
		t.Fatal("a generation must retain its first successful source snapshot")
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("generation hit must not re-read source, reads = %d", got)
	}

	cache.InvalidateSourceSnapshots()
	newSource := host.GetSourceFile(opts)
	if newSource == nil || newSource.Text() != newText {
		t.Fatalf("new generation did not observe changed source: %v", newSource)
	}
	if newSource == oldSource {
		t.Fatal("changed content must produce a new AST")
	}
	if got := fs.readCount(fileName); got != 2 {
		t.Fatalf("new generation must perform one new read, reads = %d", got)
	}
	value, ok := cache.currentSourceGeneration().entries.Load(fileName)
	if !ok {
		t.Fatal("changed source snapshot was not published")
	}
	snapshot := value.(sourceSnapshot)
	if snapshot.text != newText || snapshot.hash != xxh3.HashString128(newText) {
		t.Fatalf("snapshot text/hash pair is inconsistent: %+v", snapshot)
	}
}

func TestCachingHost_EmptySourceIsCached(t *testing.T) {
	fileName := "/virtual/empty.ts"
	fs := newMemoryReadFS(map[string]string{fileName: ""})
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	first := host.GetSourceFile(opts)
	second := host.GetSourceFile(opts)
	if first == nil || second != first || first.Text() != "" {
		t.Fatal("an empty successful read must be cached as a valid source")
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("empty source reads = %d, want 1", got)
	}
}

func TestCachingHost_ExactAliasesAreNotMerged(t *testing.T) {
	aliasPath := "/virtual/alias.ts"
	canonicalPath := "/virtual/canonical.ts"
	fs := newMemoryReadFS(map[string]string{
		aliasPath:     "export const fromAlias = true;\n",
		canonicalPath: "export const fromCanonical = true;\n",
	})
	fs.realPaths[aliasPath] = canonicalPath
	fs.realPaths[canonicalPath] = canonicalPath
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)

	alias := host.GetSourceFile(testParseOpts(aliasPath, ast.ExternalModuleIndicatorOptions{}))
	canonical := host.GetSourceFile(testParseOpts(canonicalPath, ast.ExternalModuleIndicatorOptions{}))
	if alias == nil || canonical == nil {
		t.Fatal("both aliases must produce a SourceFile")
	}
	if alias.Text() == canonical.Text() || alias == canonical {
		t.Fatal("paths with the same realpath but distinct overlay text must not be merged")
	}
	if fs.readCount(aliasPath) != 1 || fs.readCount(canonicalPath) != 1 {
		t.Fatalf("each exact alias must own one read, alias=%d canonical=%d", fs.readCount(aliasPath), fs.readCount(canonicalPath))
	}
}

func TestCachingHost_OverlaySymlinkAliasesWithSharedPathAreNotMerged(t *testing.T) {
	tmpDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}
	canonicalPath := tspath.NormalizePath(filepath.Join(tmpDir, "canonical.ts"))
	aliasPath := tspath.NormalizePath(filepath.Join(tmpDir, "alias.ts"))
	if err := os.WriteFile(canonicalPath, []byte("export const fromDisk = true;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(canonicalPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	fs := newReadCountingFS(hostfs.NewOverlayVFS(
		bundled.WrapFS(osvfs.FS()),
		map[string]string{
			canonicalPath: "export const fromCanonicalOverlay = true;\n",
			aliasPath:     "export const fromAliasOverlay = true;\n",
		},
	))
	if aliasRealpath, canonicalRealpath := fs.Realpath(tspath.RootedPathFromAbsolute(aliasPath)), fs.Realpath(tspath.RootedPathFromAbsolute(canonicalPath)); aliasRealpath != canonicalRealpath {
		t.Fatalf("fixture aliases do not share a realpath: %q != %q", aliasRealpath, canonicalRealpath)
	}

	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost(tmpDir, fs), cache)
	canonicalOpts := testParseOpts(canonicalPath, ast.ExternalModuleIndicatorOptions{})
	aliasOpts := testParseOpts(aliasPath, ast.ExternalModuleIndicatorOptions{})
	// Exercise the strongest alias collision: compiler identity has already
	// canonicalized Path, while FileName still names the distinct overlays.
	aliasOpts.PathKey = canonicalOpts.PathKey

	canonical := host.GetSourceFile(canonicalOpts)
	alias := host.GetSourceFile(aliasOpts)
	if canonical == nil || alias == nil {
		t.Fatal("both overlay aliases must produce a SourceFile")
	}
	if canonical == alias || canonical.Text() == alias.Text() {
		t.Fatal("exact FileName overlays must remain distinct even when Path and realpath match")
	}
	if got := fs.readCount(canonicalPath); got != 1 {
		t.Fatalf("canonical overlay reads = %d, want 1", got)
	}
	if got := fs.readCount(aliasPath); got != 1 {
		t.Fatalf("alias overlay reads = %d, want 1", got)
	}
}

func TestCachingHost_DifferentFilesystemViewsBypassSourceSnapshots(t *testing.T) {
	fileName := "/virtual/view.ts"
	fsA := newMemoryReadFS(map[string]string{fileName: "export const view = 'a';\n"})
	fsB := newMemoryReadFS(map[string]string{fileName: "export const view = 'b';\n"})
	cache := &ParseCache{}
	hostA := WithParseCache(hostfs.CreateCompilerHost("/virtual", fsA), cache)
	hostB := WithParseCache(hostfs.CreateCompilerHost("/virtual", fsB), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	a1, a2 := hostA.GetSourceFile(opts), hostA.GetSourceFile(opts)
	b1, b2 := hostB.GetSourceFile(opts), hostB.GetSourceFile(opts)
	if a1 == nil || b1 == nil || a1.Text() == b1.Text() {
		t.Fatal("different FS views of one path must retain their own content")
	}
	if a2 != a1 || b2 != b1 {
		t.Fatal("both FS views must still reuse their content-keyed AST entries")
	}
	if got := fsA.readCount(fileName); got != 1 {
		t.Fatalf("bound FS reads = %d, want 1", got)
	}
	if got := fsB.readCount(fileName); got != 2 {
		t.Fatalf("different FS must bypass source snapshots, reads = %d, want 2", got)
	}

	valueBacking := newMemoryReadFS(map[string]string{fileName: "export const view = 'value';\n"})
	valueFS := valueReadFS{FS: valueBacking.FS, source: valueBacking}
	valueCache := &ParseCache{}
	valueHost := WithParseCache(hostfs.CreateCompilerHost("/virtual", valueFS), valueCache)
	valueFirst, valueSecond := valueHost.GetSourceFile(opts), valueHost.GetSourceFile(opts)
	if valueFirst == nil || valueSecond != valueFirst {
		t.Fatal("non-pointer FS bypass must retain AST-cache correctness")
	}
	if got := valueBacking.readCount(fileName); got != 2 {
		t.Fatalf("non-pointer FS must bypass source snapshots, reads = %d, want 2", got)
	}
}

func TestParseCache_ConcurrentFilesystemBindingKeepsViewsIsolated(t *testing.T) {
	fileName := "/virtual/concurrent-view.ts"
	textA := "export const view = 'a';\n"
	textB := "export const view = 'b';\n"
	fsA := newMemoryReadFS(map[string]string{fileName: textA})
	fsB := newMemoryReadFS(map[string]string{fileName: textB})
	cache := &ParseCache{}
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})
	start := make(chan struct{})
	errs := make(chan error, 16)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fs, want := vfs.FS(fsA), textA
			if i%2 == 1 {
				fs, want = fsB, textB
			}
			host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
			source := host.GetSourceFile(opts)
			if source == nil || source.Text() != want {
				errs <- fmt.Errorf("filesystem view %d returned %v, want %q", i%2, source, want)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// I3: the cache never writes file.Hash — the --api EncodeAST header relies
// on it staying zero.
func TestParseCache_HashStaysZero(t *testing.T) {
	c := &ParseCache{}
	sf := c.acquire(testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{}), "let a = 1;\n")
	if sf.Hash != (xxh3.Uint128{}) {
		t.Fatalf("sf.Hash must stay zero, got %v", sf.Hash)
	}
	c.RetainOnly(nil)
	sf2 := c.acquire(testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{}), "let a = 1;\n")
	if sf2.Hash != (xxh3.Uint128{}) {
		t.Fatalf("sf.Hash must stay zero after eviction/reparse, got %v", sf2.Hash)
	}
}

// T2/T3: a RetainOnly(empty) sweep clears everything; a re-acquired entry is
// a NEW object whose parse result is byte-equivalent to the evicted one.
func TestParseCache_EvictedReparseEquivalent(t *testing.T) {
	c := &ParseCache{}
	opts := testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{})
	// Include a deliberate syntax error so parse diagnostics are non-empty
	// and the diagnostics part of the equivalence assertion has teeth.
	text := "export const x: = 1;\nfunction f() { return 2 }\n"

	before := c.acquire(opts, text)
	c.RetainOnly(nil) // empty live set: evict all
	after := c.acquire(opts, text)
	if before == after {
		t.Fatal("entry must have been evicted; expected a fresh object")
	}
	assertParseEquivalent(t, before, after)
}

// T1/T4: RetainOnly keeps entries whose object is referenced by any given
// program (pointer-stable across the sweep) and evicts the rest.
func TestParseCache_RetainOnlyKeepsLivePrograms(t *testing.T) {
	tmpDir := t.TempDir()
	for name, content := range map[string]string{
		"a.ts":      "export const a = 1;\n",
		"b.ts":      "export const b = 2;\n",
		"shared.ts": "export const s = 3;\n",
	} {
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost(tmpDir, fs), cache)

	progA, err := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{},
		[]string{filepath.Join(tmpDir, "a.ts"), filepath.Join(tmpDir, "shared.ts")}, host)
	if err != nil {
		t.Fatal(err)
	}
	progB, err := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{},
		[]string{filepath.Join(tmpDir, "b.ts"), filepath.Join(tmpDir, "shared.ts")}, host)
	if err != nil {
		t.Fatal(err)
	}

	findFile := func(p *compiler.Program, name string) *ast.SourceFile {
		t.Helper()
		want := tspath.NormalizePath(filepath.Join(tmpDir, name))
		for _, sf := range p.GetSourceFiles() {
			if tspath.NormalizePath(sf.FileName().AsString()) == want {
				return sf
			}
		}
		t.Fatalf("%s not found in program", name)
		return nil
	}

	// The shared file parsed once: both programs hold the same object.
	sharedA, sharedB := findFile(progA, "shared.ts"), findFile(progB, "shared.ts")
	if sharedA != sharedB {
		t.Fatal("shared.ts must be one shared object across programs")
	}

	// Sweep with both programs live: every program file keeps its pointer.
	cache.RetainOnly([]*compiler.Program{progA, progB})
	bText, _ := fs.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(filepath.Join(tmpDir, "b.ts"))))
	bOpts := findFile(progB, "b.ts").ParseOptions()
	if got := cache.acquire(bOpts, bText); got != findFile(progB, "b.ts") {
		t.Fatal("live entry must keep its pointer across RetainOnly")
	}

	// T4: sweep with only progA live (progB "dropped from the live set"):
	// b.ts is evicted, a re-acquire yields a fresh but equivalent object;
	// shared.ts survives because progA still references it.
	oldB := findFile(progB, "b.ts")
	cache.RetainOnly([]*compiler.Program{progA})
	newB := cache.acquire(bOpts, bText)
	if newB == oldB {
		t.Fatal("entry only referenced by the dropped program must be evicted")
	}
	assertParseEquivalent(t, oldB, newB)
	sharedText, _ := fs.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(filepath.Join(tmpDir, "shared.ts"))))
	if got := cache.acquire(sharedA.ParseOptions(), sharedText); got != sharedA {
		t.Fatal("entry referenced by a live program must survive the sweep")
	}
}

// T6: concurrent acquire against a concurrently sweeping RetainOnly must be
// race-free (run with -race) and every result must be a valid parse.
func TestParseCache_ConcurrentAcquireAndRetainOnly(t *testing.T) {
	c := &ParseCache{}
	opts := testParseOpts("/virtual/conc.ts", ast.ExternalModuleIndicatorOptions{})
	text := "export function f(n: number): number { return n * 2 }\n"
	ref := c.acquire(opts, text)

	stop := make(chan struct{})
	var sweeper sync.WaitGroup
	sweeper.Add(1)
	go func() {
		defer sweeper.Done()
		for {
			select {
			case <-stop:
				return
			default:
				c.RetainOnly(nil) // continuously evict everything
			}
		}
	}()

	var acquirers sync.WaitGroup
	for range 8 {
		acquirers.Add(1)
		go func() {
			defer acquirers.Done()
			for range 200 {
				if c.acquire(opts, text) == nil {
					t.Error("acquire returned nil")
					return
				}
			}
		}()
	}
	acquirers.Wait()
	close(stop)
	sweeper.Wait()

	final := c.acquire(opts, text)
	assertParseEquivalent(t, ref, final)
}

func TestCachingHost_ConcurrentMissesUseOneWinningSnapshot(t *testing.T) {
	const callers = 8
	fileName := "/virtual/concurrent-winner.ts"
	fs := &divergentConcurrentFS{
		FS:         bundled.WrapFS(osvfs.FS()),
		path:       fileName,
		wantReads:  1,
		allStarted: make(chan struct{}),
		release:    make(chan struct{}),
	}
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	results := make([]*ast.SourceFile, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = host.GetSourceFile(opts)
		}()
	}
	<-fs.allStarted
	close(fs.release)
	wg.Wait()

	winner := results[0]
	if winner == nil {
		t.Fatal("concurrent source lookup returned nil")
	}
	for i, result := range results[1:] {
		if result != winner {
			t.Fatalf("caller %d did not use the source/AST winner", i+1)
		}
	}
	if got := fs.readCount(); got != 1 {
		t.Fatalf("concurrent source lookup performed %d reads, want 1", got)
	}
	value, ok := cache.currentSourceGeneration().entries.Load(fileName)
	if !ok {
		t.Fatal("winning source snapshot was not stored")
	}
	snapshot := value.(sourceSnapshot)
	if winner.Text() != snapshot.text || snapshot.hash != xxh3.HashString128(snapshot.text) {
		t.Fatal("winner AST and immutable source text/hash pair diverged")
	}
}

func TestParseCache_PanicReleasesConcurrentParseMiss(t *testing.T) {
	fileName := "/virtual/parse-panic.ts"
	text := "export const recovered = true;\n"
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})
	key := project.NewParseCacheKey(
		opts,
		xxh3.HashString128(text),
		core.GetScriptKindFromFileName(tspath.RootedFilePath(fileName)),
	)
	reference := new(ParseCache).acquire(opts, text)
	cache := &ParseCache{}
	parseStarted := make(chan struct{})
	releaseParse := make(chan struct{})
	ownerPanic := make(chan any, 1)

	go func() {
		defer func() { ownerPanic <- recover() }()
		cache.acquireParseMiss(key, func() *ast.SourceFile {
			close(parseStarted)
			<-releaseParse
			panic("parse panic")
		})
	}()
	<-parseStarted

	waiterResult := make(chan *ast.SourceFile, 1)
	go func() {
		waiterResult <- cache.acquireParseMiss(key, func() *ast.SourceFile {
			return reference
		})
	}()
	close(releaseParse)

	select {
	case recovered := <-ownerPanic:
		if recovered == nil {
			t.Fatal("expected parse panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("parse owner did not propagate its panic")
	}
	select {
	case sourceFile := <-waiterResult:
		if sourceFile != reference {
			t.Fatal("waiting parse caller did not retry after owner panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("parse panic stranded a concurrent waiter")
	}
	if _, loaded := cache.inflight.Load(key); loaded {
		t.Fatal("panicking parse remained in the in-flight map")
	}
}

func TestCachingHost_PanicReleasesConcurrentSourceMiss(t *testing.T) {
	fileName := "/virtual/source-panic.ts"
	text := "export const recovered = true;\n"
	fs := &panicOnceSourceFS{
		FS:      bundled.WrapFS(osvfs.FS()),
		path:    fileName,
		text:    text,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})
	ownerPanic := make(chan any, 1)

	go func() {
		defer func() { ownerPanic <- recover() }()
		host.GetSourceFile(opts)
	}()
	<-fs.started

	waiterResult := make(chan *ast.SourceFile, 1)
	go func() { waiterResult <- host.GetSourceFile(opts) }()
	close(fs.release)

	select {
	case recovered := <-ownerPanic:
		if recovered == nil {
			t.Fatal("expected source read panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("source owner did not propagate its panic")
	}
	select {
	case sourceFile := <-waiterResult:
		if sourceFile == nil || sourceFile.Text() != text {
			t.Fatalf("waiting source caller did not retry successfully: %v", sourceFile)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("source read panic stranded a concurrent waiter")
	}
	if got := fs.readCount(); got != 2 {
		t.Fatalf("source reads after one panic = %d, want 2", got)
	}
	if _, loaded := cache.currentSourceGeneration().inflight.Load(fileName); loaded {
		t.Fatal("panicking source read remained in the in-flight map")
	}
}

func TestCachingHost_LateOldGenerationMissCannotRepopulateNewGeneration(t *testing.T) {
	fileName := "/virtual/generation.ts"
	oldText := "export const generation = 'old';\n"
	newText := "export const generation = 'new';\n"
	fs := &blockingGenerationFS{
		FS:      bundled.WrapFS(osvfs.FS()),
		path:    fileName,
		text:    oldText,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	oldResult := make(chan *ast.SourceFile, 1)
	go func() {
		oldResult <- host.GetSourceFile(opts)
	}()
	<-fs.started

	fs.setText(newText)
	cache.InvalidateSourceSnapshots()
	newSource := host.GetSourceFile(opts)
	if newSource == nil || newSource.Text() != newText {
		t.Fatalf("new generation did not observe new content: %v", newSource)
	}

	close(fs.release)
	oldSource := <-oldResult
	if oldSource == nil || oldSource.Text() != oldText {
		t.Fatalf("in-flight old generation did not finish with its captured text: %v", oldSource)
	}
	final := host.GetSourceFile(opts)
	if final != newSource || final.Text() != newText {
		t.Fatal("late old-generation store contaminated the current generation")
	}
}

func TestCachingHost_RetainOnlyDoesNotClearSourceSnapshot(t *testing.T) {
	fileName := "/virtual/retain-source.ts"
	text := "export const retained = true;\n"
	fs := newMemoryReadFS(map[string]string{fileName: text})
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	first := host.GetSourceFile(opts)
	cache.RetainOnly(nil)
	second := host.GetSourceFile(opts)
	if first == second {
		t.Fatal("RetainOnly(nil) must evict the AST entry")
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("RetainOnly must not clear source snapshots, reads = %d", got)
	}

	cache.InvalidateSourceSnapshots()
	third := host.GetSourceFile(opts)
	if got := fs.readCount(fileName); got != 2 {
		t.Fatalf("source invalidation must trigger a new read, reads = %d", got)
	}
	if third != second {
		t.Fatal("source invalidation must retain the unchanged content-keyed AST")
	}
}

func TestCachingHost_ConcurrentLookupAndInvalidation(t *testing.T) {
	fileName := "/virtual/invalidate-race.ts"
	text := "export const stable = true;\n"
	fs := newMemoryReadFS(map[string]string{fileName: text})
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 200 {
				source := host.GetSourceFile(opts)
				if source == nil || source.Text() != text {
					t.Errorf("lookup returned an invalid source: %v", source)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for range 200 {
			cache.InvalidateSourceSnapshots()
		}
	}()
	close(start)
	wg.Wait()
}

// T9: a failed read returns nil and is not cached; once the file appears the
// host parses it normally.
func TestCachingHost_ReadFileFailureNotCached(t *testing.T) {
	tmpDir := t.TempDir()
	fs := newReadCountingFS(bundled.WrapFS(osvfs.FS())) // no cachedvfs: exists-cache would hide the file's later appearance
	cache := &ParseCache{}
	host := WithParseCache(hostfs.CreateCompilerHost(tmpDir, fs), cache)

	target := filepath.Join(tmpDir, "late.ts")
	opts := testParseOpts(tspath.NormalizePath(target), ast.ExternalModuleIndicatorOptions{})
	if sf := host.GetSourceFile(opts); sf != nil {
		t.Fatal("missing file must yield nil")
	}
	if err := os.WriteFile(target, []byte("export const late = true;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sf := host.GetSourceFile(opts)
	if sf == nil {
		t.Fatal("file appeared but GetSourceFile still returns nil (negative caching?)")
	}
	// Compiler hosts and vfs use TypeScript-normalized paths on every platform.
	if got := fs.readCount(opts.FileName.AsString()); got != 2 {
		t.Fatalf("failed reads must be retried, reads = %d, want 2", got)
	}
}

func TestCachingHost_BypassReadFailureNotCached(t *testing.T) {
	fileName := "/virtual/bypass-late.ts"
	cache := &ParseCache{}
	boundFS := newMemoryReadFS(map[string]string{
		fileName: "export const bound = true;\n",
	})
	// Binding happens when the wrapper is created; no read is needed.
	_ = WithParseCache(hostfs.CreateCompilerHost("/virtual", boundFS), cache)

	bypassFS := newMemoryReadFS(map[string]string{})
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", bypassFS), cache)
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})
	if source := host.GetSourceFile(opts); source != nil {
		t.Fatal("missing file on bypass FS must yield nil")
	}
	bypassFS.set(fileName, "export const appeared = true;\n")
	source := host.GetSourceFile(opts)
	if source == nil || source.Text() != "export const appeared = true;\n" {
		t.Fatalf("bypass FS did not retry the failed read: %v", source)
	}
	if got := bypassFS.readCount(fileName); got != 2 {
		t.Fatalf("failed bypass reads must be retried, reads = %d, want 2", got)
	}
}

func TestCachingHost_InvalidSourceEntryFallsBackSafely(t *testing.T) {
	fileName := "/virtual/invalid-entry.ts"
	text := "export const valid = true;\n"
	fs := newMemoryReadFS(map[string]string{fileName: text})
	cache := &ParseCache{}
	cache.currentSourceGeneration().entries.Store(fileName, "invalid internal value")
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)

	source := host.GetSourceFile(testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{}))
	if source == nil || source.Text() != text {
		t.Fatalf("invalid internal entry did not fall back to the fresh read: %v", source)
	}
	if got := fs.readCount(fileName); got != 1 {
		t.Fatalf("fallback reads = %d, want 1", got)
	}
}

func TestParseCache_NilInvalidationIsSafe(t *testing.T) {
	var cache *ParseCache
	cache.InvalidateSourceSnapshots()
}

func TestParseCache_NilRetainOnlyIsSafe(t *testing.T) {
	var cache *ParseCache
	cache.RetainOnly(nil)
	new(ParseCache).RetainOnly([]*compiler.Program{nil})
}

func TestNewParseCache_EnabledInitializesSourceGeneration(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")
	cache := NewParseCache()
	if cache == nil {
		t.Fatal("enabled parse cache must be constructed")
	}
	initial := cache.sourceGeneration.Load()
	if initial == nil {
		t.Fatal("constructor must eagerly publish a source generation")
	}
	cache.InvalidateSourceSnapshots()
	if current := cache.sourceGeneration.Load(); current == nil || current == initial {
		t.Fatal("invalidation must publish a distinct non-nil generation")
	}
}

func TestNewParseCache_DisableEnvironmentBypassesBothLayers(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "1")
	cache := NewParseCache()
	if cache != nil {
		t.Fatal("RSLINT_DISABLE_PARSE_CACHE must return a nil cache")
	}

	fileName := "/virtual/disabled.ts"
	fs := newMemoryReadFS(map[string]string{fileName: "export const disabled = true;\n"})
	baseHost := hostfs.CreateCompilerHost("/virtual", fs)
	host := WithParseCache(baseHost, cache)
	if host != baseHost {
		t.Fatal("disabled cache must leave the compiler host unwrapped")
	}
	opts := testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{})
	first, second := host.GetSourceFile(opts), host.GetSourceFile(opts)
	if first == nil || second == nil || first == second {
		t.Fatal("disabled cache must perform independent source reads/parses")
	}
	if got := fs.readCount(fileName); got != 2 {
		t.Fatalf("disabled cache reads = %d, want 2", got)
	}
	cache.InvalidateSourceSnapshots()
}

func TestWithParseCache_NilPassthrough(t *testing.T) {
	fs := bundled.WrapFS(osvfs.FS())
	host := hostfs.CreateCompilerHost(t.TempDir(), fs)
	if WithParseCache(host, nil) != host {
		t.Fatal("nil cache must return the host unchanged")
	}
}

func TestWeakParseCacheReleasesASTAndKeepsSourceSnapshot(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")
	cache := NewWeakParseCache()
	fs := newReadCountingFS(newMemoryReadFS(map[string]string{"/file.ts": "export const value = 1;"}))
	host := WithParseCache(hostfs.CreateCompilerHost("/", fs), cache)
	opts := testParseOpts("/file.ts", ast.ExternalModuleIndicatorOptions{})
	ref := func() weak.Pointer[ast.SourceFile] {
		first := host.GetSourceFile(opts)
		runtime.GC()
		if second := host.GetSourceFile(opts); first != second {
			t.Fatal("a live AST was not shared")
		}
		return weak.Make(first)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for ref.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("weak parse cache retained an unowned AST")
		}
		runtime.GC()
		runtime.Gosched()
	}
	reparsed := host.GetSourceFile(opts)
	if reparsed.Text() != "export const value = 1;" {
		t.Fatal("reparse changed the frozen source")
	}
	fs.mu.Lock()
	reads := fs.reads["/file.ts"]
	fs.mu.Unlock()
	if reads != 1 {
		t.Fatalf("AST reclamation discarded the source snapshot: %d reads", reads)
	}
}

func TestParseCacheBindsBeforePublishAndHandlesNonTSExtensions(t *testing.T) {
	t.Parallel()

	cache := &ParseCache{}
	fs := newMemoryReadFS(map[string]string{
		"/virtual/dep.js":        "export const dep = 1;\n",
		"/virtual/helper.js":     "/** @import { dep } './dep' */\nexport const x = 1;\n",
		"/virtual/script.custom": "export const custom = 1;\n",
	})
	host := WithParseCache(hostfs.CreateCompilerHost("/virtual", fs), cache)

	// Shared cached ASTs must be bound before publication so concurrent
	// Programs inspecting node.Flags in NewProgram cannot race with binding.
	helper := host.GetSourceFile(testParseOpts("/virtual/helper.js", ast.ExternalModuleIndicatorOptions{}))
	if helper == nil {
		t.Fatal("helper.js returned nil")
	}
	if !helper.IsBound() {
		t.Fatal("cached AST must be bound before publication")
	}

	// Non-standard extensions must fall back to ScriptKindTS just like
	// compiler.NewCompilerHost (EnsureScriptKindFromFileName) without panicking.
	custom := host.GetSourceFile(testParseOpts("/virtual/script.custom", ast.ExternalModuleIndicatorOptions{}))
	if custom == nil {
		t.Fatal("script.custom returned nil")
	}
	if custom.ScriptKind != core.ScriptKindTS {
		t.Fatalf("script.custom ScriptKind = %v, want ScriptKindTS", custom.ScriptKind)
	}

	// WithSourceSnapshots must also default unknown extensions without panicking.
	snapshotHost := WithSourceSnapshots(hostfs.CreateCompilerHost("/virtual", fs), &ParseCache{})
	standaloneCustom := snapshotHost.GetSourceFile(testParseOpts("/virtual/script.custom", ast.ExternalModuleIndicatorOptions{}))
	if standaloneCustom == nil || standaloneCustom.ScriptKind != core.ScriptKindTS {
		t.Fatalf("WithSourceSnapshots script.custom = %v, want ScriptKindTS", standaloneCustom)
	}
}

func TestOverlayParseCache_ReadersKeepTheirGeneration(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")
	const path = "/virtual/entry.ts"
	base := newMemoryReadFS(map[string]string{path: "disk"})
	overlay := hostfs.NewTypedOverlayVFS(base, map[string]string{})
	var readers []func(string) (string, bool)
	var expected []string
	for _, value := range []string{"", "first", "second", ""} {
		delete(overlay.VirtualFiles, path)
		if value != "" {
			overlay.VirtualFiles[path] = value
		} else {
			value = "disk"
		}
		view := overlay.Snapshot()
		sources := NewParseCache().OverlaySources(view)
		readers = append(readers, sources.SnapshotReader(view))
		expected = append(expected, value)
		for i, read := range readers {
			if got, ok := read(path); !ok || got != expected[i] {
				t.Fatalf("reader %d = %q, %v, want %q", i, got, ok, expected[i])
			}
		}
	}
}

func TestOverlayParseCache_DifferentReaderDoesNotPopulateBase(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")
	const path = "/virtual/entry.ts"
	disk := newMemoryReadFS(map[string]string{path: "disk"})
	cache := NewParseCache()
	first := cache.OverlaySources(hostfs.NewTypedOverlayVFS(disk, nil))
	other := hostfs.NewTypedOverlayVFS(disk, map[string]string{path: "overlay"})
	if text, ok := first.ReadSourceText(other, path); !ok || text != "overlay" {
		t.Fatalf("read = %q, %v", text, ok)
	}
	if text, ok := cache.ReadSourceText(disk, path); !ok || text != "disk" {
		t.Fatalf("base = %q, %v", text, ok)
	}
}

func TestOverlayParseCache_SharesUnchangedDiskSnapshotsAndEvictsSupersededASTs(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")
	baseFS := newReadCountingFS(newMemoryReadFS(map[string]string{
		"/virtual/a.ts":     "export let a = 1;\n",
		"/virtual/b.ts":     "export const b = 2;\n",
		"/virtual/dep.d.ts": "export declare const dep: number;\n",
	}))
	cache := NewParseCache()

	host0 := WithParseCache(hostfs.CreateCompilerHost("/virtual", baseFS), cache)
	aOpts := testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{})
	bOpts := testParseOpts("/virtual/b.ts", ast.ExternalModuleIndicatorOptions{})
	depOpts := testParseOpts("/virtual/dep.d.ts", ast.ExternalModuleIndicatorOptions{})

	var weakA0 weak.Pointer[ast.SourceFile]
	var b0, dep0 *ast.SourceFile
	func() {
		a0 := host0.GetSourceFile(aOpts)
		b0 = host0.GetSourceFile(bOpts)
		dep0 = host0.GetSourceFile(depOpts)
		if a0 == nil || b0 == nil || dep0 == nil {
			t.Fatal("round 0 failed to parse files")
		}
		cache.RetainOnlyFileGroups([][]*ast.SourceFile{{a0, b0, dep0}})
		weakA0 = weak.Make(a0)
	}()

	for _, name := range []string{"/virtual/a.ts", "/virtual/b.ts", "/virtual/dep.d.ts"} {
		if got := baseFS.readCount(name); got != 1 {
			t.Fatalf("round 0 disk reads for %s = %d, want 1", name, got)
		}
	}

	// Round 1: overlay modifies only /virtual/a.ts.
	overlay1 := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
		"/virtual/a.ts": "export const a = 1;\n",
	})
	view1 := cache.OverlaySources(overlay1)
	host1 := WithCompilerCaches(hostfs.CreateCompilerHost("/virtual", overlay1), cache, view1)
	a1 := host1.GetSourceFile(aOpts)
	b1 := host1.GetSourceFile(bOpts)
	dep1 := host1.GetSourceFile(depOpts)
	if a1 == nil || a1.Text() != "export const a = 1;\n" {
		t.Fatalf("round 1 overlay text = %v", a1)
	}
	if b1 != b0 || dep1 != dep0 {
		t.Fatal("round 1 did not reuse unchanged AST pointers across overlay")
	}
	for _, name := range []string{"/virtual/a.ts", "/virtual/b.ts", "/virtual/dep.d.ts"} {
		if got := baseFS.readCount(name); got != 1 {
			t.Fatalf("round 1 performed extra disk read for %s: got %d, want 1", name, got)
		}
	}
	cache.RetainOnlyFileGroups([][]*ast.SourceFile{{a1, b1, dep1}})

	// Round 0's superseded /virtual/a.ts AST must be evicted and reclaimable.
	deadline := time.Now().Add(5 * time.Second)
	for weakA0.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("RetainOnlyFileGroups retained superseded intermediate autofix AST")
		}
		runtime.GC()
		runtime.Gosched()
	}

	// Round 2: overlay modifies /virtual/a.ts again; unchanged disk snapshots
	// and ASTs still perform zero base FS reads.
	overlay2 := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
		"/virtual/a.ts": "export const a = 42;\n",
	})
	view2 := cache.OverlaySources(overlay2)
	if text, ok := view2.ReadSourceText(overlay2, "/virtual/b.ts"); !ok || text != "export const b = 2;\n" {
		t.Fatalf("view2.ReadSourceText(b.ts) = (%q, %v)", text, ok)
	}
	if text, ok := view2.ReadSourceText(overlay2, "/virtual/a.ts"); !ok || text != "export const a = 42;\n" {
		t.Fatalf("view2.ReadSourceText(a.ts) = (%q, %v)", text, ok)
	}
	host2 := WithCompilerCaches(hostfs.CreateCompilerHost("/virtual", overlay2), cache, view2)
	if host2.GetSourceFile(bOpts) != b0 || host2.GetSourceFile(depOpts) != dep0 {
		t.Fatal("round 2 lost shared unchanged AST pointers")
	}
	for _, name := range []string{"/virtual/a.ts", "/virtual/b.ts", "/virtual/dep.d.ts"} {
		if got := baseFS.readCount(name); got != 1 {
			t.Fatalf("round 2 performed extra disk read for %s: got %d, want 1", name, got)
		}
	}
}

func TestCachingHost_ReadSourceTextSharesSourceSnapshot(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")
	fileName := "/virtual/shared-text.ts"
	rooted := tspath.RootedFilePathFromAbsolute(fileName)
	baseFS := newMemoryReadFS(map[string]string{
		fileName: "export const v = 1;\n",
	})
	cache := NewParseCache()
	snapshotHost := WithSourceSnapshots(hostfs.CreateCompilerHost("/virtual", baseFS), cache)
	type sourceTextReader interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	}
	reader, ok := snapshotHost.(sourceTextReader)
	if !ok {
		t.Fatal("WithSourceSnapshots host does not implement ReadSourceText")
	}
	text, ok := reader.ReadSourceText(rooted)
	if !ok || text != "export const v = 1;\n" {
		t.Fatalf("ReadSourceText = (%q, %v), want initial text", text, ok)
	}
	// Mutate underlying FS; both ReadSourceText and GetSourceFile must reuse
	// the bound source generation snapshot with zero extra VFS reads.
	baseFS.set(fileName, "export const v = 2;\n")
	if got, ok := reader.ReadSourceText(rooted); !ok || got != "export const v = 1;\n" {
		t.Fatalf("second ReadSourceText = (%q, %v), want cached snapshot", got, ok)
	}
	sf := snapshotHost.GetSourceFile(testParseOpts(fileName, ast.ExternalModuleIndicatorOptions{}))
	if sf == nil || sf.Text() != "export const v = 1;\n" {
		t.Fatalf("GetSourceFile after ReadSourceText = %v, want cached snapshot", sf)
	}
	if got := baseFS.readCount(fileName); got != 1 {
		t.Fatalf("expected 1 total VFS read across ReadSourceText and GetSourceFile, got %d", got)
	}

	// AST-only host (sources == nil) falls back directly to FS().ReadFile.
	astOnlyHost := WithASTCache(hostfs.CreateCompilerHost("/virtual", baseFS), cache)
	astReader := astOnlyHost.(sourceTextReader)
	if got, ok := astReader.ReadSourceText(rooted); !ok || got != "export const v = 2;\n" {
		t.Fatalf("WithASTCache ReadSourceText = (%q, %v), want updated disk text", got, ok)
	}
}

func TestWeakParseCachePinsBundledLibsUntilRetainOnly(t *testing.T) {
	if !bundled.Embedded {
		t.Skip("requires embedded bundled default libraries")
	}
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")

	const userPath = "/virtual/ephemeral.ts"
	const userText = "export const ephemeral = 1;\n"
	libPath := tspath.CombinePaths(bundled.LibPath().AsString(), "lib.es5.d.ts")
	if !bundled.IsBundled(libPath) {
		t.Fatalf("expected %q to be a bundled lib path", libPath)
	}

	fs := bundled.WrapFS(newMemoryReadFS(map[string]string{userPath: userText}))
	cache := NewWeakParseCache()
	host := WithParseCache(hostfs.CreateCompilerHost("/", fs), cache)

	userOpts := testParseOpts(userPath, ast.ExternalModuleIndicatorOptions{})
	libOpts := testParseOpts(libPath, ast.ExternalModuleIndicatorOptions{})
	userKey := project.NewParseCacheKey(userOpts, xxh3.HashString128(userText), core.EnsureScriptKindFromFileName(userOpts.FileName))

	var userWeak, libWeak weak.Pointer[ast.SourceFile]
	func() {
		userSF := host.GetSourceFile(userOpts)
		libSF := host.GetSourceFile(libOpts)
		if userSF == nil || libSF == nil {
			t.Fatal("failed to parse initial user or bundled lib file")
		}
		userWeak = weak.Make(userSF)
		libWeak = weak.Make(libSF)
	}()

	// Wait for the unreferenced non-bundled AST to be reclaimed AND its dead
	// weak entry in ParseCache.m to be evicted by runtime.AddCleanup.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, userMapEntryPresent := cache.m.Load(userKey)
		if userWeak.Value() == nil && !userMapEntryPresent {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for weak user AST collection/cleanup (live=%v, mapPresent=%v)",
				userWeak.Value() != nil, userMapEntryPresent)
		}
		runtime.GC()
		runtime.Gosched()
	}

	// Bundled lib AST must remain strongly pinned across GC under weakASTs = true.
	func() {
		pinnedLib := libWeak.Value()
		if pinnedLib == nil {
			t.Fatal("bundled default-lib AST was collected under weakASTs = true before RetainOnly(nil)")
		}
		if reused := host.GetSourceFile(libOpts); reused != pinnedLib {
			t.Fatal("bundled default-lib AST was re-parsed instead of reusing pinned object")
		}
	}()

	// RetainOnly(nil) / ReleaseBuildCache must release the strongly pinned lib AST.
	cache.RetainOnly(nil)
	deadline = time.Now().Add(5 * time.Second)
	for libWeak.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("bundled default-lib AST remained retained after RetainOnly(nil)")
		}
		runtime.GC()
		runtime.Gosched()
	}
}

func TestWeakParseCacheCleanupEvictsDeadEntriesAndDoesNotPinCache(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "")

	t.Run("cleanup evicts dead entry and never deletes a newer reparsed entry", func(t *testing.T) {
		const filePath = "/virtual/reparse.ts"
		const text = "export const v = 42;\n"
		fs := newMemoryReadFS(map[string]string{filePath: text})
		cache := NewWeakParseCache()
		host := WithParseCache(hostfs.CreateCompilerHost("/", fs), cache)
		opts := testParseOpts(filePath, ast.ExternalModuleIndicatorOptions{})
		key := project.NewParseCacheKey(opts, xxh3.HashString128(text), core.EnsureScriptKindFromFileName(opts.FileName))

		var firstWeak weak.Pointer[ast.SourceFile]
		func() {
			sf := host.GetSourceFile(opts)
			if sf == nil {
				t.Fatal("first parse returned nil")
			}
			firstWeak = weak.Make(sf)
		}()

		deadline := time.Now().Add(5 * time.Second)
		for firstWeak.Value() != nil {
			if time.Now().After(deadline) {
				t.Fatal("first weak AST was not collected")
			}
			runtime.GC()
			runtime.Gosched()
		}

		// Re-parse immediately while cleanup may still be pending or finished,
		// verify stale cleanup never evicts the new live weak entry, then drop
		// it and verify its own entry is eventually evicted.
		secondWeak := func() weak.Pointer[ast.SourceFile] {
			second := host.GetSourceFile(opts)
			if second == nil {
				t.Fatal("second parse returned nil")
			}
			for range 5 {
				runtime.GC()
				runtime.Gosched()
			}
			if got := host.GetSourceFile(opts); got != second {
				t.Fatal("stale cleanup evicted the newly parsed live weak entry")
			}
			return weak.Make(second)
		}()
		deadline = time.Now().Add(5 * time.Second)
		for {
			_, present := cache.m.Load(key)
			if secondWeak.Value() == nil && !present {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("second dead weak entry was not evicted (live=%v, present=%v)",
					secondWeak.Value() != nil, present)
			}
			runtime.GC()
			runtime.Gosched()
		}
	})

	t.Run("cleanup arg does not keep dropped ParseCache alive", func(t *testing.T) {
		const filePath = "/virtual/pin-check.ts"
		const text = "export const kept = 1;\n"
		opts := testParseOpts(filePath, ast.ExternalModuleIndicatorOptions{})

		var heldAST *ast.SourceFile
		var cacheWeak weak.Pointer[ParseCache]
		func() {
			fs := newMemoryReadFS(map[string]string{filePath: text})
			cache := NewWeakParseCache()
			host := WithParseCache(hostfs.CreateCompilerHost("/", fs), cache)
			heldAST = host.GetSourceFile(opts)
			cacheWeak = weak.Make(cache)
		}()
		if heldAST == nil {
			t.Fatal("parse returned nil")
		}

		deadline := time.Now().Add(5 * time.Second)
		for cacheWeak.Value() != nil {
			if time.Now().After(deadline) {
				t.Fatal("runtime.AddCleanup kept dropped ParseCache strongly reachable")
			}
			runtime.GC()
			runtime.Gosched()
		}
		runtime.KeepAlive(heldAST)
	})

	t.Run("concurrent weak parse, GC, and RetainOnly", func(t *testing.T) {
		const count = 32
		files := make(map[string]string, count)
		optsList := make([]ast.SourceFileParseOptions, count)
		for i := range count {
			p := fmt.Sprintf("/virtual/conc-%02d.ts", i)
			files[p] = fmt.Sprintf("export const x%d = %d;\n", i, i)
			optsList[i] = testParseOpts(p, ast.ExternalModuleIndicatorOptions{})
		}
		fs := newMemoryReadFS(files)
		cache := NewWeakParseCache()
		host := WithParseCache(hostfs.CreateCompilerHost("/", fs), cache)

		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for round := range 25 {
					idx := (worker*7 + round) % count
					sf := host.GetSourceFile(optsList[idx])
					if sf == nil {
						t.Errorf("GetSourceFile(%d) returned nil", idx)
						return
					}
					if round%10 == 0 {
						runtime.GC()
					}
				}
			}(g)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				cache.RetainOnly(nil)
				runtime.Gosched()
			}
		}()
		wg.Wait()
	})
}

func TestParseCacheRetainOnlyKeepingBundled(t *testing.T) {
	libPath := tspath.CombinePaths(bundled.LibPath().AsString(), "lib.es5.d.ts")
	if !bundled.IsBundled(libPath) {
		t.Fatalf("expected %q to be a bundled lib path", libPath)
	}

	const userAText = "export const a = 1;\n"
	const userBText = "export const b = 2;\n"
	baseFS := bundled.WrapFS(newMemoryReadFS(map[string]string{
		"/virtual/a.ts": userAText,
		"/virtual/b.ts": userBText,
	}))
	cache := NewParseCache()
	host := WithASTCache(hostfs.CreateCompilerHost("/", baseFS), cache)

	libOpts := testParseOpts(libPath, ast.ExternalModuleIndicatorOptions{})
	userAOpts := testParseOpts("/virtual/a.ts", ast.ExternalModuleIndicatorOptions{})
	userBOpts := testParseOpts("/virtual/b.ts", ast.ExternalModuleIndicatorOptions{})

	libSF := host.GetSourceFile(libOpts)
	userASF := host.GetSourceFile(userAOpts)
	userBSF := host.GetSourceFile(userBOpts)
	if libSF == nil || userASF == nil || userBSF == nil {
		t.Fatalf("unexpected nil SourceFile: lib=%v a=%v b=%v", libSF, userASF, userBSF)
	}

	// RetainOnlyKeepingBundled(nil) evicts all non-bundled ASTs while keeping
	// bundled default-library ASTs strongly cached.
	cache.RetainOnlyKeepingBundled(nil)

	if again := host.GetSourceFile(libOpts); again != libSF {
		t.Fatal("RetainOnlyKeepingBundled(nil) evicted bundled lib AST")
	}
	if againA := host.GetSourceFile(userAOpts); againA == userASF {
		t.Fatal("RetainOnlyKeepingBundled(nil) failed to evict unreferenced user a.ts AST")
	}
	if againB := host.GetSourceFile(userBOpts); againB == userBSF {
		t.Fatal("RetainOnlyKeepingBundled(nil) failed to evict unreferenced user b.ts AST")
	}

	// Standard RetainOnly(nil) still clears bundled entries too.
	cache.RetainOnly(nil)
	if afterFullClear := host.GetSourceFile(libOpts); afterFullClear == libSF {
		t.Fatal("RetainOnly(nil) unexpectedly kept bundled lib AST")
	}
}

func TestWithReadThroughASTCacheReadsSharedWithoutMutating(t *testing.T) {
	const (
		sharedPath = "/virtual/shared.ts"
		specPath   = "/virtual/speculative.ts"
		sharedText = "export const shared = 1;\n"
		specTextV1 = "export const spec = 1;\n"
		specTextV2 = "export const spec = 2;\n"
	)
	sharedFS := newMemoryReadFS(map[string]string{
		sharedPath: sharedText,
		specPath:   specTextV1,
	})
	shared := NewParseCache()
	residentHost := WithASTCache(hostfs.CreateCompilerHost("/", sharedFS), shared)

	sharedOpts := testParseOpts(sharedPath, ast.ExternalModuleIndicatorOptions{})
	specOpts := testParseOpts(specPath, ast.ExternalModuleIndicatorOptions{})
	residentSharedSF := residentHost.GetSourceFile(sharedOpts)
	if residentSharedSF == nil {
		t.Fatal("expected resident shared SourceFile")
	}

	countEntries := func(c *ParseCache) int {
		n := 0
		c.m.Range(func(_, _ any) bool {
			n++
			return true
		})
		return n
	}
	if got := countEntries(shared); got != 1 {
		t.Fatalf("shared cache entries before read-through = %d, want 1", got)
	}

	// Read-through with a request-local cache: hits shared for unmodified files,
	// caches misses only in local, and never writes into shared.
	local := NewParseCache()
	specFS := newMemoryReadFS(map[string]string{
		sharedPath: sharedText,
		specPath:   specTextV2,
	})
	rtHost := WithReadThroughASTCache(hostfs.CreateCompilerHost("/", specFS), shared, local)
	if got := rtHost.GetSourceFile(sharedOpts); got != residentSharedSF {
		t.Fatal("read-through host did not reuse AST from shared ParseCache")
	}
	specSF1 := rtHost.GetSourceFile(specOpts)
	specSF2 := rtHost.GetSourceFile(specOpts)
	if specSF1 == nil || specSF1 != specSF2 {
		t.Fatal("read-through host with local cache did not reuse local miss")
	}
	if got := countEntries(shared); got != 1 {
		t.Fatalf("shared cache was mutated by read-through host: entries = %d, want 1", got)
	}
	if got := countEntries(local); got != 1 {
		t.Fatalf("local cache entries = %d, want 1", got)
	}

	// Read-through without a local cache: still hits shared, parses misses fresh,
	// and leaves shared untouched.
	noLocalHost := WithReadThroughASTCache(hostfs.CreateCompilerHost("/", specFS), shared, nil)
	if got := noLocalHost.GetSourceFile(sharedOpts); got != residentSharedSF {
		t.Fatal("read-through host (no local) did not reuse AST from shared ParseCache")
	}
	miss1 := noLocalHost.GetSourceFile(specOpts)
	miss2 := noLocalHost.GetSourceFile(specOpts)
	if miss1 == nil || miss2 == nil || miss1 == miss2 {
		t.Fatal("read-through host (no local) unexpectedly cached miss")
	}
	if got := countEntries(shared); got != 1 {
		t.Fatalf("shared cache was mutated without local cache: entries = %d, want 1", got)
	}
}

func TestWithReadThroughCompilerCachesPreservesSnapshotsAndReadOnlyMode(t *testing.T) {
	t.Parallel()

	const (
		sharedPath = "/rt-snapshots/shared.ts"
		localPath  = "/rt-snapshots/local.ts"
		missPath   = "/rt-snapshots/miss.ts"
	)
	sharedText := "export const shared = 1;\n"
	localTextV1 := "export const local = 1;\n"
	localTextV2 := "export const local = 2;\n"
	missTextV1 := "export const miss = 1;\n"
	missTextV2 := "export const miss = 2;\n"

	sharedFS := newMemoryReadFS(map[string]string{
		sharedPath: sharedText,
	})
	shared := NewParseCache()
	sharedOpts := testParseOpts(sharedPath, ast.ExternalModuleIndicatorOptions{})
	residentSharedSF := WithASTCache(hostfs.CreateCompilerHost("/", sharedFS), shared).GetSourceFile(sharedOpts)
	if residentSharedSF == nil {
		t.Fatal("expected resident shared SourceFile")
	}

	localFS := newMemoryReadFS(map[string]string{
		sharedPath: sharedText,
		localPath:  localTextV1,
		missPath:   missTextV1,
	})
	local := NewParseCache()
	sources := NewParseCache()
	rwHost := WithReadThroughCompilerCaches(hostfs.CreateCompilerHost("/", localFS), shared, local, sources)

	// ReadSourceText must be exposed and populate sources for GetSourceFile.
	reader, ok := rwHost.(interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	})
	if !ok {
		t.Fatal("WithReadThroughCompilerCaches host does not implement ReadSourceText")
	}
	if text, ok := reader.ReadSourceText(tspath.RootedFilePathFromAbsolute(sharedPath)); !ok || text != sharedText {
		t.Fatalf("ReadSourceText(shared) = (%q, %v), want (%q, true)", text, ok, sharedText)
	}

	localOpts := testParseOpts(localPath, ast.ExternalModuleIndicatorOptions{})
	missOpts := testParseOpts(missPath, ast.ExternalModuleIndicatorOptions{})

	// First GetSourceFile captures snapshots into sources, hits shared AST for
	// shared.ts, and caches local.ts only in local.
	if got := rwHost.GetSourceFile(sharedOpts); got != residentSharedSF {
		t.Fatal("WithReadThroughCompilerCaches did not reuse shared AST")
	}
	localSF1 := rwHost.GetSourceFile(localOpts)
	if localSF1 == nil || localSF1.Text() != localTextV1 {
		t.Fatalf("localSF1 = %v, want v1 text", localSF1)
	}

	// Mutate underlying FS; both ReadSourceText and GetSourceFile must continue
	// serving the captured point-in-time snapshots with zero extra reads.
	localFS.set(sharedPath, "export const shared = 999;\n")
	localFS.set(localPath, localTextV2)
	localFS.set(missPath, missTextV2)

	if text, ok := reader.ReadSourceText(tspath.RootedFilePathFromAbsolute(localPath)); !ok || text != localTextV1 {
		t.Fatalf("ReadSourceText(local) after FS mutation = (%q, %v), want snapshot %q", text, ok, localTextV1)
	}
	if got := rwHost.GetSourceFile(sharedOpts); got != residentSharedSF {
		t.Fatal("GetSourceFile(shared) after FS mutation did not preserve snapshot and shared AST")
	}
	if got := rwHost.GetSourceFile(localOpts); got != localSF1 {
		t.Fatal("GetSourceFile(local) after FS mutation did not preserve snapshot and local AST")
	}
	if got := localFS.readCount(sharedPath); got != 1 {
		t.Fatalf("sharedPath reads = %d, want 1", got)
	}
	if got := localFS.readCount(localPath); got != 1 {
		t.Fatalf("localPath reads = %d, want 1", got)
	}

	// Read-only source mode reuses already-captured snapshots (shared/local),
	// reads uncaptured misses (miss.ts) live from FS without inserting into
	// sources, and still never mutates shared AST cache.
	roHost := WithReadOnlyReadThroughCompilerCaches(hostfs.CreateCompilerHost("/", localFS), shared, nil, sources)
	roReader, ok := roHost.(interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	})
	if !ok {
		t.Fatal("WithReadOnlyReadThroughCompilerCaches host does not implement ReadSourceText")
	}
	if text, ok := roReader.ReadSourceText(tspath.RootedFilePathFromAbsolute(localPath)); !ok || text != localTextV1 {
		t.Fatalf("read-only ReadSourceText(local) = (%q, %v), want captured snapshot %q", text, ok, localTextV1)
	}
	if got := roHost.GetSourceFile(sharedOpts); got != residentSharedSF {
		t.Fatal("read-only host did not reuse captured snapshot + shared AST")
	}
	if sf := roHost.GetSourceFile(missOpts); sf == nil || sf.Text() != missTextV2 {
		t.Fatalf("read-only miss GetSourceFile = %v, want live v2 text", sf)
	}
	if _, captured := sources.currentSourceGeneration().lookup(missPath); captured {
		t.Fatal("read-only read-through host unexpectedly inserted miss into sources")
	}

	sharedEntries := 0
	shared.m.Range(func(_, _ any) bool {
		sharedEntries++
		return true
	})
	if sharedEntries != 1 {
		t.Fatalf("shared ParseCache was mutated: entries = %d, want 1", sharedEntries)
	}
}

func TestParseCacheRetainOnlySourceSnapshotsAndReadOnlyHost(t *testing.T) {
	const (
		keptPath    = "/repo/kept.ts"
		droppedPath = "/repo/dropped.ts"
		freshPath   = "/repo/fresh.ts"
	)
	keptV1 := "export const kept = 1;\n"
	keptV2 := "export const kept = 2;\n"
	freshV1 := "export const fresh = 1;\n"
	freshV2 := "export const fresh = 2;\n"

	fs := newMemoryReadFS(map[string]string{
		keptPath:    keptV1,
		droppedPath: "export const dropped = \"" + strings.Repeat("p", 64*1024) + "\";\n",
		freshPath:   freshV1,
	})
	cache := NewParseCache()
	rwHost := WithSourceSnapshots(hostfs.CreateCompilerHost("/repo", fs), cache)

	// Populate both kept.ts and dropped.ts into cache.
	if sf := rwHost.GetSourceFile(testParseOpts(keptPath, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != keptV1 {
		t.Fatalf("initial kept.ts = %v", sf)
	}
	droppedTextRef := func() weak.Pointer[byte] {
		sf := rwHost.GetSourceFile(testParseOpts(droppedPath, ast.ExternalModuleIndicatorOptions{}))
		if sf == nil || len(sf.Text()) < 64*1024 {
			t.Fatalf("initial dropped.ts = %v", sf)
		}
		return weak.Make(unsafe.StringData(sf.Text()))
	}()

	// Retain only kept.ts (and an unseen path fresh.ts that was never captured).
	retained := cache.RetainOnlySourceSnapshots(map[string]struct{}{
		keptPath:  {},
		freshPath: {},
	})
	if len(retained) != 1 {
		t.Fatalf("retained len = %d, want 1 (%v)", len(retained), retained)
	}
	if _, ok := retained[keptPath]; !ok {
		t.Fatalf("retained missing %q: %v", keptPath, retained)
	}

	// Mutate both kept.ts and dropped.ts on disk so only ParseCache could pin the 64 KiB buffer.
	fs.mu.Lock()
	fs.contents[keptPath] = keptV2
	fs.contents[droppedPath] = "export const dropped = 2;\n"
	fs.mu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for droppedTextRef.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("RetainOnlySourceSnapshots did not release non-retained raw source buffer")
		}
		runtime.GC()
		runtime.Gosched()
	}

	// Read-only snapshot host serves kept.ts from retained snapshot via both
	// GetSourceFile and ReadSourceText, while misses (fresh.ts) read live FS
	// without inserting into cache.
	roHost := WithReadOnlySourceSnapshots(hostfs.CreateCompilerHost("/repo", fs), cache)
	textReader, ok := roHost.(interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	})
	if !ok {
		t.Fatal("WithReadOnlySourceSnapshots host does not implement ReadSourceText")
	}
	if text, ok := textReader.ReadSourceText(tspath.RootedFilePathFromAbsolute(keptPath)); !ok || text != keptV1 {
		t.Fatalf("ReadSourceText(kept.ts) = (%q, %v), want (%q, true)", text, ok, keptV1)
	}
	if sf := roHost.GetSourceFile(testParseOpts(keptPath, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != keptV1 {
		t.Fatalf("GetSourceFile(kept.ts) = %v, want %q", sf, keptV1)
	}
	if sf := roHost.GetSourceFile(testParseOpts(freshPath, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != freshV1 {
		t.Fatalf("GetSourceFile(fresh.ts) = %v, want %q", sf, freshV1)
	}
	// Because roHost did not insert fresh.ts into cache, editing fresh.ts on FS is observed immediately.
	fs.mu.Lock()
	fs.contents[freshPath] = freshV2
	fs.mu.Unlock()
	if text, ok := textReader.ReadSourceText(tspath.RootedFilePathFromAbsolute(freshPath)); !ok || text != freshV2 {
		t.Fatalf("read-only host cached miss for fresh.ts: got (%q, %v), want (%q, true)", text, ok, freshV2)
	}
	if sf := roHost.GetSourceFile(testParseOpts(freshPath, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != freshV2 {
		t.Fatalf("read-only host GetSourceFile(fresh.ts) = %v, want %q", sf, freshV2)
	}

	// OverlaySources retains matching base and virtual snapshots without mutating parent base cache.
	baseCache := NewParseCache()
	baseFS := newMemoryReadFS(map[string]string{
		keptPath:    keptV1,
		droppedPath: "export const baseDrop = 1;\n",
	})
	if text, ok := baseCache.ReadSourceText(baseFS, keptPath); !ok || text != keptV1 {
		t.Fatalf("base ReadSourceText(kept) = (%q, %v)", text, ok)
	}
	if _, ok := baseCache.ReadSourceText(baseFS, droppedPath); !ok {
		t.Fatalf("base ReadSourceText(dropped) failed")
	}
	ov := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{freshPath: "export const ov = 1;\n"})
	ovCache := baseCache.OverlaySources(ov)
	if text, ok := ovCache.ReadSourceText(ov, freshPath); !ok || text != "export const ov = 1;\n" {
		t.Fatalf("overlay ReadSourceText(fresh) = (%q, %v)", text, ok)
	}
	ovRetained := ovCache.RetainOnlySourceSnapshots(map[string]struct{}{
		keptPath:  {},
		freshPath: {},
	})
	if len(ovRetained) != 2 {
		t.Fatalf("overlay retained = %v, want both kept and fresh", ovRetained)
	}
	// Parent base cache still retains droppedPath untouched.
	baseFS.mu.Lock()
	baseFS.contents[droppedPath] = "export const baseDrop = 2;\n"
	baseFS.mu.Unlock()
	if text, ok := baseCache.ReadSourceText(baseFS, droppedPath); !ok || text != "export const baseDrop = 1;\n" {
		t.Fatalf("overlay RetainOnlySourceSnapshots mutated parent base cache: (%q, %v)", text, ok)
	}

	// DeleteSourceSnapshot deletes a single entry in-place (without swapping
	// sourceGeneration), releases its raw text buffer for GC, keeps sibling
	// entries intact, and never mutates a parent base cache on OverlaySources.
	const (
		delA = "/del/a.ts"
		delB = "/del/b.ts"
	)
	delFS := newMemoryReadFS(map[string]string{
		delA: "export const a = \"" + strings.Repeat("a", 64*1024) + "\";\n",
		delB: "export const b = 2;\n",
	})
	delCache := NewParseCache()
	delHost := WithSourceSnapshots(hostfs.CreateCompilerHost("/del", delFS), delCache)
	delARef := func() weak.Pointer[byte] {
		sf := delHost.GetSourceFile(testParseOpts(delA, ast.ExternalModuleIndicatorOptions{}))
		if sf == nil || len(sf.Text()) < 64*1024 {
			t.Fatalf("initial delA = %v", sf)
		}
		return weak.Make(unsafe.StringData(sf.Text()))
	}()
	if sf := delHost.GetSourceFile(testParseOpts(delB, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const b = 2;\n" {
		t.Fatalf("initial delB = %v", sf)
	}
	delCache.RetainOnlySourceSnapshots(map[string]struct{}{delA: {}, delB: {}})
	genBeforeDelete := delCache.sourceGeneration.Load()
	delFS.mu.Lock()
	delFS.contents[delA] = "export const a = 'new';\n"
	delFS.contents[delB] = "export const b = 'new';\n"
	delFS.mu.Unlock()

	delCache.DeleteSourceSnapshot(delA)
	if delCache.sourceGeneration.Load() != genBeforeDelete {
		t.Fatal("DeleteSourceSnapshot allocated a new sourceSnapshotGeneration instead of deleting in-place")
	}
	delDeadline := time.Now().Add(5 * time.Second)
	for delARef.Value() != nil {
		if time.Now().After(delDeadline) {
			t.Fatal("DeleteSourceSnapshot did not release deleted raw source buffer")
		}
		runtime.GC()
		runtime.Gosched()
	}
	delRO := WithReadOnlySourceSnapshots(hostfs.CreateCompilerHost("/del", delFS), delCache)
	if sf := delRO.GetSourceFile(testParseOpts(delB, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const b = 2;\n" {
		t.Fatalf("sibling delB lost after deleting delA: %v", sf)
	}
	if sf := delRO.GetSourceFile(testParseOpts(delA, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const a = 'new';\n" {
		t.Fatalf("deleted delA still returned stale snapshot: %v", sf)
	}

	// Deleting from an OverlaySources view never mutates its parent base cache.
	ovBaseCache := NewParseCache()
	ovBaseFS := newMemoryReadFS(map[string]string{delA: "export const baseA = 1;\n"})
	if text, ok := ovBaseCache.ReadSourceText(ovBaseFS, delA); !ok || text != "export const baseA = 1;\n" {
		t.Fatalf("ovBaseCache seed: (%q, %v)", text, ok)
	}
	ovChildFS := hostfs.NewTypedOverlayVFS(ovBaseFS, map[string]string{delB: "export const childB = 1;\n"})
	ovChildCache := ovBaseCache.OverlaySources(ovChildFS)
	if text, ok := ovChildCache.ReadSourceText(ovChildFS, delB); !ok || text != "export const childB = 1;\n" {
		t.Fatalf("ovChildCache seed: (%q, %v)", text, ok)
	}
	ovChildCache.DeleteSourceSnapshot(delA)
	ovChildCache.DeleteSourceSnapshot(delB)
	ovBaseFS.mu.Lock()
	ovBaseFS.contents[delA] = "export const baseA = 2;\n"
	ovBaseFS.mu.Unlock()
	if text, ok := ovBaseCache.ReadSourceText(ovBaseFS, delA); !ok || text != "export const baseA = 1;\n" {
		t.Fatalf("DeleteSourceSnapshot on overlay mutated parent base cache: (%q, %v)", text, ok)
	}

	// SnapshotReader pins the captured generation so subsequent DeleteSourceSnapshot
	// and InvalidateSourceSnapshots calls keep the reader's first-read view immutable,
	// including under concurrent SnapshotReader + DeleteSourceSnapshot access (-race).
	pinFS := newMemoryReadFS(map[string]string{
		delA: "export const pinnedA = 1;\n",
		delB: "export const pinnedB = 1;\n",
	})
	pinCache := NewParseCache()
	pinHost := WithSourceSnapshots(hostfs.CreateCompilerHost("/del", pinFS), pinCache)
	if sf := pinHost.GetSourceFile(testParseOpts(delA, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const pinnedA = 1;\n" {
		t.Fatalf("pin seed delA = %v", sf)
	}
	if sf := pinHost.GetSourceFile(testParseOpts(delB, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const pinnedB = 1;\n" {
		t.Fatalf("pin seed delB = %v", sf)
	}
	pinReader := pinCache.SnapshotReader(pinFS)
	if text, ok := pinReader(delA); !ok || text != "export const pinnedA = 1;\n" {
		t.Fatalf("pinReader initial delA = (%q, %v)", text, ok)
	}
	pinFS.mu.Lock()
	pinFS.contents[delA] = "export const pinnedA = 2;\n"
	pinFS.contents[delB] = "export const pinnedB = 2;\n"
	pinFS.mu.Unlock()
	pinCache.DeleteSourceSnapshot(delA)
	if text, ok := pinReader(delA); !ok || text != "export const pinnedA = 1;\n" {
		t.Fatalf("DeleteSourceSnapshot mutated pinned SnapshotReader delA: (%q, %v)", text, ok)
	}
	pinCache.InvalidateSourceSnapshots()
	if text, ok := pinReader(delA); !ok || text != "export const pinnedA = 1;\n" {
		t.Fatalf("InvalidateSourceSnapshots mutated pinned SnapshotReader delA: (%q, %v)", text, ok)
	}
	if text, ok := pinReader(delB); !ok || text != "export const pinnedB = 1;\n" {
		t.Fatalf("InvalidateSourceSnapshots mutated pinned SnapshotReader delB: (%q, %v)", text, ok)
	}

	// Concurrent SnapshotReader + DeleteSourceSnapshot on a fresh generation stays race-free
	// and every returned reader stays self-consistent across repeated reads.
	raceFS := newMemoryReadFS(map[string]string{delA: "export const r = 1;\n"})
	raceCache := NewParseCache()
	if text, ok := raceCache.ReadSourceText(raceFS, delA); !ok || text != "export const r = 1;\n" {
		t.Fatalf("race seed = (%q, %v)", text, ok)
	}
	raceFS.mu.Lock()
	raceFS.contents[delA] = "export const r = 2;\n"
	raceFS.mu.Unlock()
	var raceWG sync.WaitGroup
	raceWG.Add(2)
	go func() {
		defer raceWG.Done()
		r := raceCache.SnapshotReader(raceFS)
		first, ok := r(delA)
		if !ok {
			t.Errorf("concurrent SnapshotReader first read failed")
			return
		}
		for range 16 {
			if again, ok := r(delA); !ok || again != first {
				t.Errorf("concurrent SnapshotReader drifted from %q to %q (ok=%v)", first, again, ok)
				return
			}
		}
	}()
	go func() {
		defer raceWG.Done()
		raceCache.DeleteSourceSnapshot(delA)
	}()
	raceWG.Wait()
}

func TestParseCacheNestedOverlaySourcesChain(t *testing.T) {
	const (
		baseOnly = "/nested/base.ts"
		coldBase = "/nested/cold.ts"
		ov1File  = "/nested/ov1.ts"
		ov2File  = "/nested/ov2.ts"
		ov3File  = "/nested/ov3.ts"
	)

	disk := newMemoryReadFS(map[string]string{
		baseOnly: "export const base = 1;\n",
		coldBase: "export const cold = 1;\n",
		ov1File:  "export const ov1 = 'disk';\n",
		ov2File:  "export const ov2 = 'disk';\n",
		ov3File:  "export const ov3 = 'disk';\n",
	})
	baseCache := NewParseCache()
	if text, ok := baseCache.ReadSourceText(disk, baseOnly); !ok || text != "export const base = 1;\n" {
		t.Fatalf("seed baseOnly = (%q, %v)", text, ok)
	}

	// Build a 3-level overlay chain: disk -> ov1 -> ov2 -> ov3.
	ov1 := hostfs.NewTypedOverlayVFS(disk, map[string]string{
		ov1File: "export const ov1 = 'v1';\n",
		ov2File: "export const ov2 = 'v1';\n",
	})
	ov1Cache := baseCache.OverlaySources(ov1)
	if text, ok := ov1Cache.ReadSourceText(ov1, ov1File); !ok || text != "export const ov1 = 'v1';\n" {
		t.Fatalf("seed ov1File = (%q, %v)", text, ok)
	}

	ov2 := hostfs.NewTypedOverlayVFS(ov1, map[string]string{
		ov2File: "export const ov2 = 'v2';\n",
	})
	ov2Cache := ov1Cache.OverlaySources(ov2)
	if text, ok := ov2Cache.ReadSourceText(ov2, ov2File); !ok || text != "export const ov2 = 'v2';\n" {
		t.Fatalf("seed ov2File = (%q, %v)", text, ok)
	}

	ov3 := hostfs.NewTypedOverlayVFS(ov2, map[string]string{
		ov3File: "export const ov3 = 'v3';\n",
	})
	ov3Cache := ov2Cache.OverlaySources(ov3)
	if text, ok := ov3Cache.ReadSourceText(ov3, ov3File); !ok || text != "export const ov3 = 'v3';\n" {
		t.Fatalf("seed ov3File = (%q, %v)", text, ok)
	}

	// Mutate underlying disk bytes after baseOnly was captured.
	disk.mu.Lock()
	disk.contents[baseOnly] = "export const base = 2;\n"
	disk.mu.Unlock()

	// Both 2-level (ov2Cache) and 3-level (ov3Cache) views must resolve unchanged
	// base files from baseCache without re-reading disk.
	for name, tc := range map[string]struct {
		fs    *hostfs.OverlayVFS
		cache *ParseCache
	}{
		"2-level": {fs: ov2, cache: ov2Cache},
		"3-level": {fs: ov3, cache: ov3Cache},
	} {
		t.Run(name+" unchanged base and mid-layer reads", func(t *testing.T) {
			if text, ok := tc.cache.ReadSourceText(tc.fs, baseOnly); !ok || text != "export const base = 1;\n" {
				t.Fatalf("ReadSourceText(baseOnly) = (%q, %v), want cached base v1", text, ok)
			}
			if text, ok := tc.cache.ReadSourceText(tc.fs, ov1File); !ok || text != "export const ov1 = 'v1';\n" {
				t.Fatalf("ReadSourceText(ov1File) = (%q, %v), want ov1 snapshot", text, ok)
			}
			if text, ok := tc.cache.ReadSourceText(tc.fs, ov2File); !ok || text != "export const ov2 = 'v2';\n" {
				t.Fatalf("ReadSourceText(ov2File) = (%q, %v), want ov2 snapshot", text, ok)
			}
		})
	}
	disk.mu.Lock()
	baseReads := disk.reads[baseOnly]
	disk.mu.Unlock()
	if baseReads != 1 {
		t.Fatalf("disk reads for baseOnly = %d, want 1 (shared across nested overlays)", baseReads)
	}

	// A cold unchanged base read through ov3Cache publishes into baseCache's generation
	// so ov2Cache, ov1Cache, and baseCache all reuse it without another disk read.
	if text, ok := ov3Cache.ReadSourceText(ov3, coldBase); !ok || text != "export const cold = 1;\n" {
		t.Fatalf("ov3 ReadSourceText(coldBase) = (%q, %v)", text, ok)
	}
	disk.mu.Lock()
	disk.contents[coldBase] = "export const cold = 2;\n"
	disk.mu.Unlock()
	for label, got := range map[string]string{
		"base": func() string { s, _ := baseCache.ReadSourceText(disk, coldBase); return s }(),
		"ov1":  func() string { s, _ := ov1Cache.ReadSourceText(ov1, coldBase); return s }(),
		"ov2":  func() string { s, _ := ov2Cache.ReadSourceText(ov2, coldBase); return s }(),
	} {
		if got != "export const cold = 1;\n" {
			t.Fatalf("%s did not share coldBase snapshot published via ov3: got %q", label, got)
		}
	}
	disk.mu.Lock()
	coldReads := disk.reads[coldBase]
	disk.mu.Unlock()
	if coldReads != 1 {
		t.Fatalf("disk reads for coldBase = %d, want 1", coldReads)
	}

	// WithReadOnlySourceSnapshots on 2-level and 3-level overlays must hit base
	// and intermediate overlay snapshots via generation.lookup without reading disk.
	roHost2 := WithReadOnlySourceSnapshots(hostfs.CreateCompilerHost("/nested", ov2), ov2Cache)
	roHost3 := WithReadOnlySourceSnapshots(hostfs.CreateCompilerHost("/nested", ov3), ov3Cache)
	for _, host := range []compiler.CompilerHost{roHost2, roHost3} {
		if sf := host.GetSourceFile(testParseOpts(baseOnly, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const base = 1;\n" {
			t.Fatalf("read-only nested overlay GetSourceFile(baseOnly) = %v, want cached v1", sf)
		}
		if sf := host.GetSourceFile(testParseOpts(ov1File, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const ov1 = 'v1';\n" {
			t.Fatalf("read-only nested overlay GetSourceFile(ov1File) = %v, want ov1 v1", sf)
		}
		if sf := host.GetSourceFile(testParseOpts(ov2File, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const ov2 = 'v2';\n" {
			t.Fatalf("read-only nested overlay GetSourceFile(ov2File) = %v, want ov2 v2", sf)
		}
	}
	if sf := roHost3.GetSourceFile(testParseOpts(ov3File, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const ov3 = 'v3';\n" {
		t.Fatalf("read-only ov3 GetSourceFile(ov3File) = %v, want ov3 v3", sf)
	}
	disk.mu.Lock()
	baseReadsAfterRO := disk.reads[baseOnly]
	disk.mu.Unlock()
	if baseReadsAfterRO != 1 {
		t.Fatalf("WithReadOnlySourceSnapshots re-read baseOnly from disk (%d reads)", baseReadsAfterRO)
	}

	// RetainOnlySourceSnapshots on 3-level overlay retains snapshots across all
	// chain levels without mutating parent caches.
	retained := ov3Cache.RetainOnlySourceSnapshots(map[string]struct{}{
		baseOnly: {},
		ov1File:  {},
		ov2File:  {},
		ov3File:  {},
	})
	if len(retained) != 4 {
		t.Fatalf("ov3 RetainOnlySourceSnapshots retained %v, want all 4 files across chain", retained)
	}
	roAfterRetain := WithReadOnlySourceSnapshots(hostfs.CreateCompilerHost("/nested", ov3), ov3Cache)
	if sf := roAfterRetain.GetSourceFile(testParseOpts(baseOnly, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const base = 1;\n" {
		t.Fatalf("retained baseOnly = %v, want v1", sf)
	}
	if sf := roAfterRetain.GetSourceFile(testParseOpts(coldBase, ast.ExternalModuleIndicatorOptions{})); sf == nil || sf.Text() != "export const cold = 2;\n" {
		t.Fatalf("dropped coldBase should fall through to disk v2, got %v", sf)
	}
	// Parent baseCache and ov1Cache still retain coldBase v1 untouched.
	if text, ok := baseCache.ReadSourceText(disk, coldBase); !ok || text != "export const cold = 1;\n" {
		t.Fatalf("ov3 RetainOnlySourceSnapshots mutated baseCache coldBase: (%q, %v)", text, ok)
	}
	if text, ok := ov1Cache.ReadSourceText(ov1, coldBase); !ok || text != "export const cold = 1;\n" {
		t.Fatalf("ov3 RetainOnlySourceSnapshots mutated ov1Cache coldBase: (%q, %v)", text, ok)
	}
}
