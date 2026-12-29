package minimatch3_test

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

func TestCompiledGlobAndCacheParity(t *testing.T) {
	compiles, cleanup := minimatch3.WithGlobCompileCounterForTest()
	defer cleanup()

	opts := minimatch3.Options{MatchBase: true, Dot: true, NoCase: true}
	small := minimatch3.CompileGlob("*.tsx", opts)
	if !small.Cached() {
		t.Fatal("expected small glob to be cached")
	}
	if got := compiles(); got != 1 {
		t.Fatalf("compiles after CompileGlob(small) = %d, want 1", got)
	}

	var cache minimatch3.GlobMatcherCache
	if !cache.Match(small, "dir/.Button.TSX") {
		t.Fatal("expected small glob to match dir/.Button.TSX")
	}
	if cache.Match(small, "dir/Button.js") {
		t.Fatal("expected small glob not to match dir/Button.js")
	}
	if got := compiles(); got != 1 {
		t.Fatalf("compiles after matching cached glob = %d, want 1", got)
	}

	// Oversized brace expansion (>64 expansions) is not pinned in CompiledGlob,
	// but GlobMatcherCache compiles it at most once per cache lifetime.
	bigPattern := "{a,b}{c,d}{e,f}{g,h}{i,j}{k,l}{m,n}"
	big := minimatch3.CompileGlob(bigPattern, minimatch3.Options{NoCase: true})
	if big.Cached() {
		t.Fatal("expected oversized brace expansion not to be pinned in CompiledGlob")
	}
	before := compiles()
	for range 5 {
		if !cache.Match(big, "ACEGIKM") {
			t.Fatal("expected oversized glob to match ACEGIKM with NoCase")
		}
		if cache.Match(big, "ZZZZZZZ") {
			t.Fatal("expected oversized glob not to match ZZZZZZZ")
		}
	}
	if got := compiles() - before; got != 1 {
		t.Fatalf("oversized glob compiled %d times in one GlobMatcherCache, want 1", got)
	}

	// Oversized byte-length pattern (>4KiB) still matches identically.
	longPattern := strings.Repeat("a", 5000) + "*"
	longGlob := minimatch3.CompileGlob(longPattern, minimatch3.Options{})
	if longGlob.Cached() {
		t.Fatal("expected >4KiB pattern not to be cached")
	}
	if !cache.Match(longGlob, strings.Repeat("a", 5000)+"xyz") {
		t.Fatal("expected >4KiB pattern to match")
	}
}

func TestCompiledGlobReAndCacheParity(t *testing.T) {
	compiles, cleanup := minimatch3.WithGlobCompileCounterForTest()
	defer cleanup()

	smallRe := minimatch3.CompileGlobRe("src/**/*.ts", minimatch3.Options{NoCase: true})
	if !smallRe.Cached() {
		t.Fatal("expected small CompiledGlobRe to be cached")
	}
	if got := compiles(); got != 1 {
		t.Fatalf("compiles after small CompileGlobRe = %d, want 1", got)
	}
	var cache minimatch3.GlobMatcherCache
	if !cache.TestRe(smallRe, "SRC/foo/bar.TS") {
		t.Fatal("expected small CompiledGlobRe to match SRC/foo/bar.TS")
	}
	if got := compiles(); got != 1 {
		t.Fatalf("compiles after TestRe(small) = %d, want 1", got)
	}

	bigPattern := "{a,b}{c,d}{e,f}{g,h}{i,j}{k,l}{m,n}"
	bigRe := minimatch3.CompileGlobRe(bigPattern, minimatch3.Options{})
	if bigRe.Cached() {
		t.Fatal("expected oversized CompiledGlobRe not to be cached")
	}
	before := compiles()
	for range 4 {
		if !cache.TestRe(bigRe, "acegikm") {
			t.Fatal("expected oversized CompiledGlobRe to match acegikm")
		}
	}
	if got := compiles() - before; got != 1 {
		t.Fatalf("oversized CompiledGlobRe compiled %d times in one cache, want 1", got)
	}
}
