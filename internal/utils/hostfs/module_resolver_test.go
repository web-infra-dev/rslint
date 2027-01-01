package hostfs

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
)

type moduleResTestHost struct {
	fs  vfs.FS
	cwd tspath.RootedDirectoryPath
}

func (h *moduleResTestHost) FS() vfs.FS                                      { return h.fs }
func (h *moduleResTestHost) GetCurrentDirectory() tspath.RootedDirectoryPath { return h.cwd }

func TestProgramModuleResolverBypassAndPackageScope(t *testing.T) {
	t.Parallel()

	const root = "/resolver-bypass"
	files := map[string]string{
		root + "/package.json":                  `{"name":"app","type":"module"}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":   `export declare const x: number;`,
		root + "/src/a/f1.ts":                   `import { x } from "dep"; export const a = x;`,
	}
	fs := NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	host := &moduleResTestHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)}

	t.Run("TraceResolution bypass", func(t *testing.T) {
		t.Parallel()
		r := NewProgramModuleResolver(module.ResolverOptions{
			Host: host,
			CompilerOptions: &core.CompilerOptions{
				ModuleResolution: core.ModuleResolutionKindBundler,
				TraceResolution:  core.TSTrue,
			},
		})
		if _, wrapped := r.(*acceleratingModuleResolver); wrapped {
			t.Fatal("TraceResolution=true must bypass acceleratingModuleResolver")
		}
	})

	t.Run("ModuleResolutionKindClassic bypass", func(t *testing.T) {
		t.Parallel()
		r := NewProgramModuleResolver(module.ResolverOptions{
			Host: host,
			CompilerOptions: &core.CompilerOptions{
				ModuleResolution: core.ModuleResolutionKindClassic,
			},
		})
		if _, wrapped := r.(*acceleratingModuleResolver); wrapped {
			t.Fatal("ModuleResolutionKindClassic must bypass acceleratingModuleResolver")
		}
	})

	t.Run("typed-nil ParsedCommandLine does not disable canonicalization", func(t *testing.T) {
		t.Parallel()
		var nilPCL *tsoptions.ParsedCommandLine
		var ref module.ResolvedProjectReference = nilPCL
		if hasRedirectedReference(ref) {
			t.Fatal("typed-nil *tsoptions.ParsedCommandLine should not count as an active redirect")
		}
		if hasRedirectedReference(nil) {
			t.Fatal("nil interface should not count as an active redirect")
		}
	})

	t.Run("acceleratingModuleResolver delegates GetPackageScopeForPath", func(t *testing.T) {
		t.Parallel()
		r := NewProgramModuleResolver(module.ResolverOptions{
			Host:            host,
			CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
		})
		accel, ok := r.(*acceleratingModuleResolver)
		if !ok {
			t.Fatalf("expected *acceleratingModuleResolver, got %T", r)
		}
		scope := accel.GetPackageScopeForPath(tspath.RootedDirectoryPathFromAbsolute(root + "/src/a"))
		if scope == nil || !scope.Exists() || scope.PackageDirectory.AsDirectoryPath().AsString() != root {
			t.Fatalf("GetPackageScopeForPath = %+v, want root %q", scope, root)
		}
	})
}

func TestSingleFlightCachePropagatesErrorsAndRetriesAfterFailure(t *testing.T) {
	t.Parallel()

	var cache singleFlightCache[string, int]
	boom := errors.New("transient resolution failure")

	const workers = 8
	leaderEntered := make(chan struct{})
	releaseLeader := make(chan struct{})
	var calls atomic.Int32
	var wg sync.WaitGroup
	errs := make([]error, workers)
	wg.Go(func() {
		_, err := cache.getOrCompute("k", nil, func(string) (int, error) {
			if calls.Add(1) == 1 {
				close(leaderEntered)
				<-releaseLeader
			}
			return 0, boom
		})
		errs[0] = err
	})
	<-leaderEntered
	followersStarted := make(chan struct{}, workers-1)
	for i := 1; i < workers; i++ {
		idx := i
		wg.Go(func() {
			followersStarted <- struct{}{}
			_, err := cache.getOrCompute("k", nil, func(string) (int, error) {
				calls.Add(1)
				return 0, boom
			})
			errs[idx] = err
		})
	}
	for range workers - 1 {
		<-followersStarted
	}
	close(releaseLeader)
	wg.Wait()

	for i, err := range errs {
		if !errors.Is(err, boom) {
			t.Fatalf("worker %d err = %v, want %v", i, err, boom)
		}
	}

	val, err := cache.getOrCompute("k", nil, func(string) (int, error) {
		return 42, nil
	})
	if err != nil || val != 42 {
		t.Fatalf("retry after failure = (%d, %v), want (42, nil)", val, err)
	}
	cachedVal, cachedErr := cache.getOrCompute("k", nil, func(string) (int, error) {
		t.Fatal("cache hit unexpectedly re-ran compute")
		return 0, nil
	})
	if cachedErr != nil || cachedVal != 42 {
		t.Fatalf("cached lookup = (%d, %v), want (42, nil)", cachedVal, cachedErr)
	}
}

func TestSingleFlightCachePanicReentersSingleFlightAndClonesKey(t *testing.T) {
	t.Parallel()

	var cache singleFlightCache[string, int]

	const followers = 6
	leaderEntered := make(chan struct{})
	releaseLeader := make(chan struct{})
	retryEntered := make(chan struct{})
	releaseRetry := make(chan struct{})

	var calls atomic.Int32
	var cloneCalls atomic.Int32
	var sawRawKey atomic.Bool
	var leaderPanicked atomic.Bool
	var wg sync.WaitGroup

	// Leader panics after followers have joined on the in-flight entry.
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				leaderPanicked.Store(true)
			}
		}()
		_, _ = cache.getOrCompute("raw", func(s string) string {
			cloneCalls.Add(1)
			return "cloned:" + s
		}, func(k string) (int, error) {
			if k == "raw" {
				sawRawKey.Store(true)
			}
			if calls.Add(1) == 1 {
				close(leaderEntered)
				<-releaseLeader
				panic("transient panic")
			}
			return 0, nil
		})
	})

	<-leaderEntered
	vals := make([]int, followers)
	errs := make([]error, followers)
	followersWaiting := make(chan struct{}, followers)
	for i := range followers {
		idx := i
		wg.Go(func() {
			followersWaiting <- struct{}{}
			vals[idx], errs[idx] = cache.getOrCompute("raw", func(s string) string {
				cloneCalls.Add(1)
				return "cloned:" + s
			}, func(k string) (int, error) {
				if k == "raw" {
					sawRawKey.Store(true)
				}
				if calls.Add(1) == 2 {
					close(retryEntered)
					<-releaseRetry
				}
				return 99, nil
			})
		})
	}
	for range followers {
		<-followersWaiting
	}
	// Let leader panic and evict its entry; followers must re-enter single-flight
	// so only ONE follower executes compute.
	close(releaseLeader)
	<-retryEntered
	close(releaseRetry)
	wg.Wait()

	if !leaderPanicked.Load() {
		t.Fatal("expected leader to propagate panic")
	}
	if sawRawKey.Load() {
		t.Fatal("compute observed raw non-cloned key")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("compute calls = %d, want 2 (1 panicking leader + 1 single-flight retry)", got)
	}
	for i := range followers {
		if errs[i] != nil || vals[i] != 99 {
			t.Fatalf("follower %d = (%d, %v), want (99, nil)", i, vals[i], errs[i])
		}
	}
	// Warm hit must return cached value without invoking compute or cloneKey.
	clonesBefore := cloneCalls.Load()
	if got, err := cache.getOrCompute("cloned:raw", func(s string) string {
		cloneCalls.Add(1)
		return s
	}, func(string) (int, error) {
		t.Fatal("warm hit re-ran compute")
		return 0, nil
	}); err != nil || got != 99 {
		t.Fatalf("warm hit = (%d, %v), want (99, nil)", got, err)
	}
	if cloneCalls.Load() != clonesBefore {
		t.Fatal("warm hit unexpectedly called cloneKey")
	}

	// Verify contended Load hit (where cloneKey returns an equal key with a
	// fresh backing array, like strings.Clone) still clones before compute.
	t.Run("contended Load hit clones key before retry compute", func(t *testing.T) {
		t.Parallel()
		var equalKeyCache singleFlightCache[string, int]
		backing := []byte("prefix:module-name:suffix")
		rawKey := string(backing[7:18])
		rawPtr := unsafe.StringData(rawKey)

		leaderIn := make(chan struct{})
		release := make(chan struct{})
		followerJoined := make(chan struct{})
		var observedRawPtr atomic.Bool
		var retryCalls atomic.Int32
		var innerWG sync.WaitGroup

		innerWG.Go(func() {
			defer func() { _ = recover() }()
			_, _ = equalKeyCache.getOrCompute(rawKey, strings.Clone, func(k string) (int, error) {
				if unsafe.StringData(k) == rawPtr {
					observedRawPtr.Store(true)
				}
				close(leaderIn)
				<-release
				panic("leader panic")
			})
		})
		<-leaderIn
		innerWG.Go(func() {
			close(followerJoined)
			got, err := equalKeyCache.getOrCompute(rawKey, strings.Clone, func(k string) (int, error) {
				retryCalls.Add(1)
				if unsafe.StringData(k) == rawPtr {
					observedRawPtr.Store(true)
				}
				return 7, nil
			})
			if err != nil || got != 7 {
				t.Errorf("follower retry = (%d, %v), want (7, nil)", got, err)
			}
		})
		<-followerJoined
		close(release)
		innerWG.Wait()

		if observedRawPtr.Load() {
			t.Fatal("compute observed raw non-cloned string backing pointer")
		}
		if retryCalls.Load() != 1 {
			t.Fatalf("retry compute calls = %d, want 1", retryCalls.Load())
		}
	})
}

func TestNewProgramModuleResolverHandlesTypedNilHost(t *testing.T) {
	t.Parallel()

	var nilHost *moduleResTestHost
	for _, tc := range []struct {
		name string
		host module.ResolutionHost
	}{
		{name: "untyped nil host", host: nil},
		{name: "typed nil host", host: nilHost},
		{name: "host with nil FS", host: &moduleResTestHost{fs: nil, cwd: tspath.RootedDirectoryPathFromAbsolute("/repo")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := NewProgramModuleResolver(module.ResolverOptions{
				Host:            tc.host,
				CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
			})
			if r != nil {
				t.Fatalf("expected nil resolver for %s, got %T", tc.name, r)
			}
		})
	}
}
