package promiseutil_test

// cspell:ignore romise esolve atch inally ithResolvers

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/promise/promiseutil"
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
				if got := promiseutil.MayHaveThen(ctx); got != tc.wantThen {
					t.Errorf("pass %d: MayHaveThen() = %v, want %v", pass, got, tc.wantThen)
				}
				if got := promiseutil.MayHaveFinally(ctx); got != tc.wantFinally {
					t.Errorf("pass %d: MayHaveFinally() = %v, want %v", pass, got, tc.wantFinally)
				}
				if got := promiseutil.MayHavePromise(ctx); got != tc.wantPromise {
					t.Errorf("pass %d: MayHavePromise() = %v, want %v", pass, got, tc.wantPromise)
				}
				if got := promiseutil.MayHaveThenOrCatch(ctx); got != tc.wantThenOrCatch {
					t.Errorf("pass %d: MayHaveThenOrCatch() = %v, want %v", pass, got, tc.wantThenOrCatch)
				}
				if got := promiseutil.MayHavePromiseLikeCall(ctx); got != tc.wantPromiseLike {
					t.Errorf("pass %d: MayHavePromiseLikeCall() = %v, want %v", pass, got, tc.wantPromiseLike)
				}
				if got := promiseutil.MayHavePromiseStaticOrWithResolvers(ctx); got != tc.wantStaticOrWith {
					t.Errorf("pass %d: MayHavePromiseStaticOrWithResolvers() = %v, want %v", pass, got, tc.wantStaticOrWith)
				}
			}
		})
	}
}
