package exactcase

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

type countingEntriesFS struct {
	vfs.FS
	entries map[string]vfs.Entries
	mu      sync.Mutex
	calls   map[string]int
}

func (f *countingEntriesFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}

func (f *countingEntriesFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	key := strings.ToLower(path.AsString())
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[key]++
	f.mu.Unlock()
	return f.entries[key]
}

func (f *countingEntriesFS) callCount(dir string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[strings.ToLower(dir)]
}

func TestExactCaseVerifierPrefixMemoizationAndStrictness(t *testing.T) {
	t.Parallel()

	// Deliberately provide unsorted entries to verify sorting + binary search.
	fsys := &countingEntriesFS{
		entries: map[string]vfs.Entries{
			"/":                       {Directories: []string{"zeta", "Repo", "alpha"}},
			"/repo":                   {Directories: []string{"src", "dist"}},
			"/repo/src":               {Directories: []string{"features", "common"}},
			"/repo/src/features":      {Directories: []string{"auth", "billing"}},
			"/repo/src/features/auth": {Directories: []string{"hooks", "components"}},
			"/repo/src/features/auth/hooks": {
				Files: []string{"useSession.ts", "useAuth.ts", "index.ts"},
			},
			"/repo/src/features/auth/components": {
				Files: []string{"Signup.ts", "Login.ts", "Button.ts", "Avatar.ts"},
			},
		},
	}

	v := NewExactCaseVerifier()
	const cwd = "/Repo"

	// Check multiple sibling files in components/ and sibling hooks/ directory.
	for _, file := range []string{
		"/Repo/src/features/auth/components/Login.ts",
		"/Repo/src/features/auth/components/Signup.ts",
		"/Repo/src/features/auth/components/Button.ts",
		"/Repo/src/features/auth/components/Avatar.ts",
		"/Repo/src/features/auth/hooks/useAuth.ts",
		"/Repo/src/features/auth/hooks/useSession.ts",
		"/Repo/src/features/auth/hooks/index.ts",
	} {
		if !v.HasExactCase(fsys, file, cwd, false) {
			t.Fatalf("HasExactCase(%q, strict=false) = false, want true", file)
		}
	}

	// Each ancestor directory up to cwd must be read at most once; root "/"
	// must not be read in non-strict mode because checks stop at cwd.
	for _, dir := range []string{
		"/Repo",
		"/Repo/src",
		"/Repo/src/features",
		"/Repo/src/features/auth",
		"/Repo/src/features/auth/components",
		"/Repo/src/features/auth/hooks",
	} {
		if got := fsys.callCount(dir); got != 1 {
			t.Fatalf("GetAccessibleEntries(%q) called %d times, want 1", dir, got)
		}
	}
	if got := fsys.callCount("/"); got != 0 {
		t.Fatalf("non-strict check unexpectedly read root '/': %d calls", got)
	}

	// Wrong file casing fails without losing memoized prefix state.
	if v.HasExactCase(fsys, "/Repo/src/features/auth/components/login.ts", cwd, false) {
		t.Fatal("wrong file case unexpectedly passed")
	}
	if v.HasExactCase(fsys, "/Repo/src/FEATURES/auth/components/Login.ts", cwd, false) {
		t.Fatal("wrong intermediate directory case unexpectedly passed")
	}

	// Relaxed mode accepts wrong cwd casing; strict mode and different cwd reject it.
	const wrongCwdCase = "/repo/src/features/auth/components/Login.ts"
	if !v.HasExactCase(fsys, wrongCwdCase, cwd, false) {
		t.Fatal("relaxed mode must stop at case-insensitive cwd match")
	}
	if v.HasExactCase(fsys, wrongCwdCase, cwd, true) {
		t.Fatal("strict mode must reject wrong cwd casing")
	}
	if v.HasExactCase(fsys, wrongCwdCase, "/", false) {
		t.Fatal("relaxed mode with cwd=/ must reject wrong /repo casing")
	}
	// Earlier failures must not poison a subsequent relaxed check.
	if !v.HasExactCase(fsys, wrongCwdCase, cwd, false) {
		t.Fatal("strict failure poisoned later relaxed check")
	}
	// Strict checks share prefix results regardless of cwd.
	beforeRootCalls := fsys.callCount("/")
	if v.HasExactCase(fsys, wrongCwdCase, "/other", true) {
		t.Fatal("strict mode with distinct cwd must still reject wrong cwd casing")
	}
	if got := fsys.callCount("/"); got != beforeRootCalls {
		t.Fatalf("strict mode re-read '/' for distinct cwd (%d -> %d)", beforeRootCalls, got)
	}
}

func TestExactCaseVerifierEdgePathsAndConcurrency(t *testing.T) {
	t.Parallel()

	fsys := &countingEntriesFS{
		entries: map[string]vfs.Entries{
			"c:/":                {Directories: []string{"Work"}},
			"c:/work":            {Files: []string{"App.ts"}},
			"//server/":          {Directories: []string{"share"}},
			"//server/share":     {Directories: []string{"Pkg"}},
			"//server/share/":    {Directories: []string{"Pkg"}},
			"//server/share/pkg": {Files: []string{"Index.ts"}},
			"/":                  {Directories: []string{"a"}},
			"/a":                 {Files: []string{"f0.ts", "f1.ts", "f2.ts", "f3.ts"}},
		},
	}

	v := NewExactCaseVerifier()

	// Edge cases: empty path, roots, relative paths, nil FS, nil receiver.
	for _, tc := range []struct {
		path, cwd string
		strict    bool
		fs        vfs.FS
		want      bool
	}{
		{"", "/a", false, fsys, true},
		{"/", "/", true, fsys, true},
		{"C:/", "C:/", true, fsys, true},
		{"//server/share/", "//server/share/", true, fsys, true},
		{"bare.ts", "/", true, fsys, true},
		{"relative/file.ts", "/", true, fsys, false},
		{"/a/f0.ts", "/", true, nil, false},
		{"C:/Work/App.ts", "C:/Work", true, fsys, true},
		{"C:/work/App.ts", "C:/Work", true, fsys, false},
		{"C:/work/App.ts", "C:/Work", false, fsys, true},
		{"//server/share/Pkg/Index.ts", "//server/share/Pkg", true, fsys, true},
		{"//server/share/pkg/Index.ts", "//server/share/Pkg", true, fsys, false},
	} {
		if got := v.HasExactCase(tc.fs, tc.path, tc.cwd, tc.strict); got != tc.want {
			t.Errorf("HasExactCase(%q, cwd=%q, strict=%v) = %v, want %v", tc.path, tc.cwd, tc.strict, got, tc.want)
		}
	}

	var nilVerifier *ExactCaseVerifier
	if !nilVerifier.HasExactCase(fsys, "/a/f0.ts", "/", true) {
		t.Fatal("nil ExactCaseVerifier failed valid exact-case check")
	}

	// Verify caller-supplied unsorted slices are not mutated in place.
	origFiles := []string{"z.ts", "a.ts", "m.ts"}
	unsortedFS := &countingEntriesFS{
		entries: map[string]vfs.Entries{
			"/":    {Directories: []string{"dir"}},
			"/dir": {Files: origFiles},
		},
	}
	v2 := NewExactCaseVerifier()
	if !v2.HasExactCase(unsortedFS, "/dir/a.ts", "/", true) || !v2.HasExactCase(unsortedFS, "/dir/z.ts", "/", true) {
		t.Fatal("unsorted directory listing check failed")
	}
	if !slices.Equal(origFiles, []string{"z.ts", "a.ts", "m.ts"}) {
		t.Fatalf("ExactCaseVerifier mutated caller's entries slice: %v", origFiles)
	}

	// Verify concurrent checks across many goroutines are race-free and read each directory once.
	concurrentFS := &countingEntriesFS{
		entries: map[string]vfs.Entries{
			"/":         {Directories: []string{"root"}},
			"/root":     {Directories: []string{"sub"}},
			"/root/sub": {Files: []string{"f0.ts", "f1.ts", "f2.ts", "f3.ts"}},
		},
	}
	cv := NewExactCaseVerifier()
	var failed atomic.Bool
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range 50 {
				file := fmt.Sprintf("/root/sub/f%d.ts", (g+i)%4)
				if !cv.HasExactCase(concurrentFS, file, "/root", false) {
					failed.Store(true)
				}
				if cv.HasExactCase(concurrentFS, "/root/sub/F0.ts", "/root", true) {
					failed.Store(true)
				}
			}
		})
	}
	wg.Wait()
	if failed.Load() {
		t.Fatal("concurrent HasExactCase produced unexpected result")
	}
	if got := concurrentFS.callCount("/root/sub"); got != 1 {
		t.Fatalf("concurrent GetAccessibleEntries(/root/sub) = %d, want 1", got)
	}
}

func TestExactCaseVerifierSharesSingleDetachedDirectoryBuffer(t *testing.T) {
	t.Parallel()

	const depth = 64
	entries := make(map[string]vfs.Entries, depth+1)
	cur := ""
	for i := range depth {
		seg := fmt.Sprintf("d%d", i)
		parent := cur
		if parent == "" {
			parent = "/"
		}
		entries[parent] = vfs.Entries{Directories: []string{seg}}
		cur += "/" + seg
	}
	entries[cur] = vfs.Entries{Files: []string{"leaf.ts"}}
	fsys := &countingEntriesFS{entries: entries}

	v := NewExactCaseVerifier()
	fullPath := cur + "/leaf.ts"
	inputBase := uintptr(unsafe.Pointer(unsafe.StringData(fullPath)))
	inputEnd := inputBase + uintptr(len(fullPath))

	if !v.HasExactCase(fsys, fullPath, "/", true) {
		t.Fatal("HasExactCase on 64-deep path returned false, want true")
	}

	// All non-root cached directory keys across v.dirs and v.prefixes must slice
	// one single detached buffer rather than cloning each ancestor separately.
	var sharedPtr *byte
	checkKey := func(kind, key string) {
		if key == "/" || key == "" {
			return
		}
		ptr := unsafe.StringData(key)
		addr := uintptr(unsafe.Pointer(ptr))
		if addr >= inputBase && addr < inputEnd {
			t.Fatalf("%s key %q aliases caller input path", kind, key)
		}
		if sharedPtr == nil {
			sharedPtr = ptr
			return
		}
		if ptr != sharedPtr {
			t.Fatalf("%s key %q allocated separate backing buffer (%p != %p)", kind, key, ptr, sharedPtr)
		}
	}
	v.dirs.Range(func(k string, _ *exactCaseDirEntries) bool {
		checkKey("dirs", k)
		return true
	})
	v.prefixes.Range(func(k exactCasePrefixKey, _ bool) bool {
		checkKey("prefixes", k.dir)
		return true
	})
	if sharedPtr == nil {
		t.Fatal("expected cached directory keys")
	}
}

type panicOnceEntriesFS struct {
	*countingEntriesFS
	panicDir string
	panicked atomic.Bool
}

func (f *panicOnceEntriesFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if strings.EqualFold(path.AsString(), f.panicDir) && f.panicked.CompareAndSwap(false, true) {
		panic("transient fs panic")
	}
	return f.countingEntriesFS.GetAccessibleEntries(path)
}

func TestExactCaseVerifierPanicDoesNotPoison(t *testing.T) {
	t.Parallel()

	base := &countingEntriesFS{
		entries: map[string]vfs.Entries{
			"/":         {Directories: []string{"Repo"}},
			"/repo":     {Directories: []string{"Src"}},
			"/repo/src": {Files: []string{"App.ts"}},
		},
	}

	// Panic on parent directory listing inside recursive prefix computation:
	// neither dirs["/Repo"] nor prefixes["/Repo/Src"] may be poisoned with false.
	fsys := &panicOnceEntriesFS{countingEntriesFS: base, panicDir: "/Repo"}
	v := NewExactCaseVerifier()

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = v.HasExactCase(fsys, "/Repo/Src/App.ts", "/", true)
	}()
	if recovered != "transient fs panic" {
		t.Fatalf("recovered = %#v, want transient fs panic", recovered)
	}
	if !v.HasExactCase(fsys, "/Repo/Src/App.ts", "/", true) {
		t.Fatal("retry after transient GetAccessibleEntries panic returned false, want true")
	}
}
