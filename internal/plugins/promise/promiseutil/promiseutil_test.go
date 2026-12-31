package promiseutil

// cspell:ignore romise esolve atch inally ithResolvers

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func parseTS(src string) *ast.SourceFile {
	return tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/test.ts"),
		PathKey:  tspath.PathKey("/test.ts"),
	}, src, core.ScriptKindTS)
}

func TestMayHavePromiseSignalsSoundness(t *testing.T) {
	tests := []struct {
		name             string
		code             string
		wantThen         bool
		wantFinally      bool
		wantPromise      bool
		wantThenOrCatch  bool
		wantPromiseLike  bool
		wantStaticOrWith bool
	}{
		{
			name: "plain code without promise identifiers",
			code: `export function add(a: number, b: number) { return a + b; }`,
		},
		{
			name:             "async function with Promise return type only",
			code:             `export async function load(): Promise<number> { return 42; }`,
			wantPromise:      true,
			wantPromiseLike:  false,
			wantStaticOrWith: false,
		},
		{
			name:             "Promise.resolve call",
			code:             `export const p = Promise.resolve(1);`,
			wantPromise:      true,
			wantPromiseLike:  true,
			wantStaticOrWith: true,
		},
		{
			name:             "Promise.withResolvers call",
			code:             `export const r = Promise.withResolvers();`,
			wantPromise:      true,
			wantPromiseLike:  false,
			wantStaticOrWith: true,
		},
		{
			name:             "unicode-escaped then",
			code:             `p.\u0074hen(ok);`,
			wantThen:         true,
			wantThenOrCatch:  true,
			wantPromiseLike:  true,
			wantStaticOrWith: true, // conservative match for "\u0074h" against "withResolvers"
		},
		{
			name:            "unicode-escaped catch",
			code:            `p.\u0063atch(err => err);`,
			wantThenOrCatch: true,
			wantPromiseLike: true,
		},
		{
			name:            "unicode-escaped finally",
			code:            `p.\u0066inally(done);`,
			wantFinally:     true,
			wantPromiseLike: true,
		},
		{
			name:            "private #then call",
			code:            `class C { #then(fn: unknown) {} run() { this.#then(ok); } }`,
			wantThen:        true,
			wantThenOrCatch: true,
			wantPromiseLike: true,
		},
		{
			name:             "private unicode-escaped #\\u0074hen call",
			code:             `class C { #\u0074hen(fn: unknown) {} run() { this.#\u0074hen(ok); } }`,
			wantThen:         true,
			wantThenOrCatch:  true,
			wantPromiseLike:  true,
			wantStaticOrWith: true, // conservative match for "\u0074h" against "withResolvers"
		},
		{
			name:             "unicode-escaped Promise and resolve",
			code:             `\u0050romise.\u0072esolve(1);`,
			wantPromise:      true,
			wantPromiseLike:  true,
			wantStaticOrWith: true,
		},
		{
			name:            "computed identifier [then]",
			code:            `const then = "x"; p[then](ok);`,
			wantThen:        true,
			wantThenOrCatch: true,
			wantPromiseLike: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sf := parseTS(tc.code)
			ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
			// Run twice to verify both uncached and FileCache-memoized reads agree.
			for pass := range 2 {
				if got := MayHaveThen(ctx); got != tc.wantThen {
					t.Errorf("pass %d: MayHaveThen() = %v, want %v", pass, got, tc.wantThen)
				}
				if got := MayHaveFinally(ctx); got != tc.wantFinally {
					t.Errorf("pass %d: MayHaveFinally() = %v, want %v", pass, got, tc.wantFinally)
				}
				if got := MayHavePromise(ctx); got != tc.wantPromise {
					t.Errorf("pass %d: MayHavePromise() = %v, want %v", pass, got, tc.wantPromise)
				}
				if got := MayHaveThenOrCatch(ctx); got != tc.wantThenOrCatch {
					t.Errorf("pass %d: MayHaveThenOrCatch() = %v, want %v", pass, got, tc.wantThenOrCatch)
				}
				if got := MayHavePromiseLikeCall(ctx); got != tc.wantPromiseLike {
					t.Errorf("pass %d: MayHavePromiseLikeCall() = %v, want %v", pass, got, tc.wantPromiseLike)
				}
				if got := MayHavePromiseStaticOrWithResolvers(ctx); got != tc.wantStaticOrWith {
					t.Errorf("pass %d: MayHavePromiseStaticOrWithResolvers() = %v, want %v", pass, got, tc.wantStaticOrWith)
				}
			}
		})
	}
}

func TestMayHavePromiseSignalsMemoizedLargePrefix(t *testing.T) {
	prefix := strings.Repeat("emit(0);\n", 4096)

	t.Run("positive hits reuse cached signal bits without re-querying sourceindex", func(t *testing.T) {
		sf := parseTS(prefix + "Promise.resolve(1).then(value => value);\n")
		ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())

		checkAll := func() {
			t.Helper()
			if !MayHaveThen(ctx) || !MayHavePromise(ctx) ||
				!MayHaveThenOrCatch(ctx) || !MayHaveThenCatchOrFinally(ctx) ||
				!MayHavePromiseLikeCall(ctx) || !MayHavePromiseStaticOrWithResolvers(ctx) ||
				MayHaveFinally(ctx) {
				t.Fatal("unexpected promise signal classification")
			}
		}

		// Warm the per-file signal bitmask.
		checkAll()

		cache := ctx.FileCache()
		if cache.SourceIndex() == nil {
			t.Fatal("expected initial signal evaluation to promote SourceTextIndex")
		}
		// Clear only the cached SourceTextIndex pointer while keeping the
		// FileCache and signal bitmask intact: cached hits must not re-probe
		// or re-build SourceTextIndex.
		cache.SetSourceIndex(nil)
		probesBefore := cache.BumpSourceIndexProbes(0)

		allocs := testing.AllocsPerRun(100, func() {
			checkAll()
		})
		if cache.SourceIndex() != nil || cache.BumpSourceIndexProbes(0) != probesBefore {
			t.Fatal("cached positive promise signal queries re-probed SourceTextIndex instead of using cached bits")
		}
		if allocs != 0 {
			t.Fatalf("cached promiseutil signal queries allocated %.1f times, want 0", allocs)
		}
	})

	t.Run("negative misses reuse cached signal bits across all helpers", func(t *testing.T) {
		sf := parseTS(prefix)
		ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())

		checkNone := func() {
			t.Helper()
			if MayHaveThen(ctx) || MayHavePromise(ctx) ||
				MayHaveThenOrCatch(ctx) || MayHaveThenCatchOrFinally(ctx) ||
				MayHavePromiseLikeCall(ctx) || MayHavePromiseStaticOrWithResolvers(ctx) ||
				MayHaveFinally(ctx) {
				t.Fatal("expected all promise signals to be false on plain file")
			}
		}

		checkNone()
		cache := ctx.FileCache()
		if cache.SourceIndex() == nil {
			t.Fatal("expected initial miss evaluation to promote SourceTextIndex")
		}
		cache.SetSourceIndex(nil)
		probesBefore := cache.BumpSourceIndexProbes(0)

		checkNone()
		if cache.SourceIndex() != nil || cache.BumpSourceIndexProbes(0) != probesBefore {
			t.Fatal("cached negative promise signal queries re-probed SourceTextIndex instead of using cached bits")
		}
	})
}

func BenchmarkMayHavePromiseSignals_LargePrefixCached(b *testing.B) {
	code := strings.Repeat("emit(0);\n", 4096) + "Promise.resolve(1).then(value => value);\n"
	sf := parseTS(code)
	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
	// Warm the per-file signal bitmask.
	if !MayHaveThen(ctx) || !MayHavePromise(ctx) {
		b.Fatal("expected promise signals")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !MayHaveThen(ctx) || !MayHavePromise(ctx) ||
			!MayHaveThenOrCatch(ctx) || !MayHaveThenCatchOrFinally(ctx) ||
			!MayHavePromiseLikeCall(ctx) {
			b.Fatal("unexpected false")
		}
	}
}
