package utils

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

// shadowCacheCorpus holds files whose scopes the cache has to key apart. Each
// one is asked about every name any of them binds, so a source that never
// mentions a name still exercises the "file declares nothing" fast path for it.
var shadowCacheCorpus = []string{
	// Nothing declares the name: the index alone has to answer, for every
	// node in the file.
	`Promise.resolve(1); function f() { return Promise.resolve(2); } const g = () => Promise.reject(3);`,

	// One scope shadows and a sibling does not, which is what a per-name
	// file-wide cache would get wrong.
	`function outer() { const Promise = 1; return Promise; }
Promise.resolve(1);
function other() { return Promise.resolve(2); }`,

	// Two references in the same block share one answer.
	`{ const Promise = 1; Promise; Promise; }
{ Promise; Promise; }`,

	// Hoisted declarations reach backwards within their scope.
	`function f() { Promise; var Promise; }
function g() { Promise; }
function h() { Promise; { var Promise; } }`,

	// A function's parameter environment is not its body's variable
	// environment, so entry has to be part of the key.
	`function f(a = Promise) { var Promise; return Promise; }`,
	`function f(a = Promise, Promise = 1) { return Promise; }`,

	// A parameter decorator escapes the decorated function's scope.
	`class C { m(@dec(Promise) x: number) { var Promise; } }`,
	`class C { m(@dec(Promise) x: number, Promise: any) { } }`,
	`class C { m(@dec(() => Promise) x: number, Promise: any) { } }`,

	// A class expression's own name is in scope for its body but not for a
	// scope created inside its decorators.
	`const k = class Promise { m() { return Promise; } };`,
	`class Promise { m(@dec(() => Promise) x: number) { } }`,
	`class C { m(@dec(Promise) x = Promise, @dec(() => Promise) y = (() => Promise)(), Promise: any) {} }`,
	`const k = (@dec(() => Promise) class Promise { m() { return Promise; } });`,
	`const k = (@dec(() => (() => Promise)()) class Promise { m() { return Promise; } });`,
	`const k = (@dec(foo(Promise, () => Promise)) class Promise { m() { return Promise; } });`,
	`const f = () => { for (;;) function Promise() {} return Promise; };`,
	`const f = function Promise() { return () => Promise; };`,

	// Namespace bodies, case blocks, catch clauses, enums, static blocks and
	// the three `for` heads are all scopes IsShadowed inspects.
	`namespace N { const Promise = 1; Promise; } Promise;`,
	`namespace N { var Promise = 1; { Promise; } } Promise;`,
	`switch (a) { case 1: const Promise = 1; case 2: Promise; } Promise;`,
	`try { Promise; } catch (Promise) { Promise; }`,
	`enum Promise { A = Promise.B } Promise;`,
	`class C { static { var Promise; Promise; } m() { return Promise; } }`,
	`for (var Promise = 0; Promise; Promise++) Promise;`,
	`for (const Promise in o) Promise;`,
	`for (let Promise of o) Promise;`,

	// Member names must stay out of the declaration index, or every file with
	// an unrelated `Promise` property would pay for the walk — and, more
	// importantly, must not be mistaken for bindings.
	`const helper = { Promise: 1, Promise() {} }; Promise.resolve(1);`,
	`class C { Promise = 1; Promise2() {} } Promise.resolve(1);`,
	`enum E { Promise } Promise.resolve(1);`,
	`interface I { Promise: number } Promise.resolve(1);`,
	`function f<Promise>() { return Promise; } Promise.resolve(1);`,

	// `undefined` travels the same path from the mock-factory suggestions.
	`function f() { const undefined = 1; return undefined; } undefined;`,
	`const o = { undefined: 1 }; undefined;`,

	// The source-file arm is now answered once per name for the whole file, so
	// each of its three ingredients needs a case: a top-level declaration, a
	// `var` hoisted out of a nested block, and a function declaration hoisted
	// out of one. Each file also asks from several scopes of its own.
	`const Promise = 1;
function f() { return Promise; }
function g() { { return Promise; } }
Promise;`,
	`{ var Promise = 1; }
function f() { return Promise; }
Promise;`,
	`if (b) function Promise() {}
function f() { return Promise; }
Promise;`,
	`switch (a) { case 1: { var Promise = 1; } }
function f() { return Promise; }
Promise;`,
	// The same shapes with nothing at file scope, so the arm has to answer
	// false while inner scopes still decide for themselves.
	`function f() { { var Promise = 1; } return Promise; }
function g() { return Promise; }
Promise;`,

	// Nested functions, so the walk crosses several scopes before the file.
	`function a() { function b() { function c() { return Promise; } } var Promise; }`,
	`function a() { const Promise = 1; return function b() { return function c() { return Promise; }; }; }`,
	`function unrelated(Promise) {}
function setup() { const a = () => Promise.resolve(1); const b = () => Promise.resolve(2); }`,
	`function f(a = (() => Promise)()) { var Promise; const b = () => Promise; const c = () => Promise; }`,
	`function outer() { { var Promise; } const a = () => Promise; const b = () => Promise; }
function sibling() { const a = () => Promise; const b = () => Promise; }`,
	`function outer() { const a = () => Promise; const b = () => Promise; function Promise() {} }`,
	`function unrelated(Promise) {}
namespace N { const a = () => Promise; const b = () => Promise; }
switch (x) { case 0: (() => Promise)(); break; default: (() => Promise)(); }
class C { static { (() => Promise)(); (() => Promise)(); } }`,
}

// shadowCacheNames are asked of every file in the corpus.
var shadowCacheNames = []string{"Promise", "undefined", "N", "C", "f", "a", "Promise2", "Missing"}

// TestShadowCacheMatchesIsShadowed is the differential the cache has to pass:
// for every identifier of every corpus file and every name, the cached answer
// and utils.IsShadowed must agree. Asking at every node — not only at the ones
// a rule would ask about — is what covers the scope and entry keying, since two
// nodes that share a cache entry must genuinely share an answer.
func TestShadowCacheMatchesIsShadowed(t *testing.T) {
	for _, bound := range []bool{false, true} {
		mode := "unbound"
		if bound {
			mode = "bound"
		}
		t.Run(mode, func(t *testing.T) {
			for _, code := range shadowCacheCorpus {
				t.Run(code, func(t *testing.T) {
					sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
						FileName: "/test.ts",
						PathKey:  "/test.ts",
					}, code, core.ScriptKindTS)
					if bound {
						binder.BindSourceFile(sourceFile)
					}

					identifiers := collectIdentifierNodes(sourceFile.AsNode())
					if len(identifiers) == 0 {
						t.Fatal("corpus entry has no identifiers")
					}

					for _, name := range shadowCacheNames {
						// One cache per name is not how a rule uses it, so share a
						// single cache across every name as well.
						cache := NewShadowCache(sourceFile)
						for _, node := range identifiers {
							want := IsShadowed(node, name)
							// Ask twice: the first call fills the entry, the second has
							// to read it back unchanged.
							for attempt := range 2 {
								if got := cache.IsShadowed(node, name); got != want {
									t.Fatalf("cache.IsShadowed(%q at %d, attempt %d) = %v, IsShadowed = %v",
										node.Text(), node.Pos(), attempt, got, want)
								}
							}
						}
					}
				})
			}
		})
	}
}

// TestShadowCacheDeclaresName locks the index down to bindings a scope walk can
// find, since a member name that leaked into it would take every file with an
// unrelated property of that name off the fast path.
func TestShadowCacheDeclaresName(t *testing.T) {
	tests := []struct {
		code     string
		declares bool
	}{
		{`const Promise = 1;`, true},
		{`let Promise;`, true},
		{`var Promise;`, true},
		{`function Promise() {}`, true},
		{`class Promise {}`, true},
		{`enum Promise {}`, true},
		{`namespace Promise {}`, true},
		{`import Promise from "m";`, true},
		{`import { x as Promise } from "m";`, true},
		{`import * as Promise from "m";`, true},
		{`function f(Promise) {}`, true},
		{`try {} catch (Promise) {}`, true},
		{`const { Promise } = o;`, true},
		{`const { x: Promise } = o;`, true},
		{`type Promise = number;`, true},
		{`interface Promise {}`, true},
		{`const \u0050\u0072\u006f\u006d\u0069\u0073\u0065 = 1;`, true},
		{`var \u{50}\u{72}\u{6f}\u{6d}\u{69}\u{73}\u{65};`, true},

		{`Promise.resolve(1);`, false},
		{`const o = { \u0050\u0072\u006f\u006d\u0069\u0073\u0065: 1 };`, false},
		{`const o = { Promise: 1 };`, false},
		{`const o = { Promise() {} };`, false},
		{`const { Promise: renamed } = o;`, false},
		{`class C { Promise = 1; }`, false},
		{`class C { Promise() {} }`, false},
		{`class C { get Promise() { return 1; } }`, false},
		{`interface I { Promise: number }`, false},
		{`enum E { Promise }`, false},
		{`function f<Promise>() {}`, false},
		{`const jsx = <div Promise="x" />;`, false},
	}

	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.tsx",
				PathKey:  "/test.tsx",
			}, test.code, core.ScriptKindTSX)
			cache := NewShadowCache(sourceFile)
			if got := cache.DeclaresName("Promise"); got != test.declares {
				t.Errorf("DeclaresName() = %v, want %v", got, test.declares)
			}
		})
	}
}

func TestShadowCacheUnicodeEscapedBindingsAndStringLiteralCalls(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/unicode.ts",
		PathKey:  "/unicode.ts",
	}, `var \u0061 = 1; function run(\u{50}\u{72}\u{6f}\u{6d}\u{69}\u{73}\u{65}: unknown) { return a ?? Promise; }`, core.ScriptKindTS)

	cache := NewShadowCache(sourceFile)
	identifiers := collectIdentifierNodes(sourceFile.AsNode())
	if len(identifiers) == 0 {
		t.Fatal("expected identifier nodes")
	}

	for _, name := range []string{"a", "Promise", "run", "undefined", "missing"} {
		for _, ident := range identifiers {
			if got, want := cache.IsShadowed(ident, name), IsShadowed(ident, name); got != want {
				t.Fatalf("cache.IsShadowed(%q at %d, %q) = %v, want %v",
					ident.Text(), ident.Pos(), name, got, want)
			}
		}
	}

	// Regression for review Finding 2: a freshly parsed file containing string
	// literal `"undefined"` plus 1,000 unrelated calls must index only the
	// declared binding names (`f`, `value`) and must not allocate a second
	// compiler-wide identifier+literal set across all 1,000 calls.
	var b strings.Builder
	b.WriteString("function f(value) { return typeof value === \"undefined\"; }\n")
	for i := range 1000 {
		fmt.Fprintf(&b, "record(\"event-%d\");\n", i)
	}
	typeofCode := b.String()
	parseFresh := func() (*ast.SourceFile, *ast.Node) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/typeof.js",
			PathKey:  "/typeof.js",
		}, typeofCode, core.ScriptKindJS)
		expr := sf.Statements.Nodes[0].Body().AsBlock().Statements.Nodes[0].AsReturnStatement().Expression
		return sf, expr
	}

	typeofFile, binaryExpr := parseFresh()
	typeofCache := NewShadowCache(typeofFile)
	if typeofCache.IsShadowed(binaryExpr, "undefined") {
		t.Fatal("expected undefined not to be shadowed")
	}
	if len(typeofCache.names) != 2 || !typeofCache.names["f"] || !typeofCache.names["value"] {
		t.Fatalf("declaration index = %v, want only {f, value}", typeofCache.names)
	}

	const runs = 10
	type coldShadowTarget struct {
		sf   *ast.SourceFile
		expr *ast.Node
	}
	fresh := make([]coldShadowTarget, 0, runs+1)
	for range runs + 1 {
		sf, expr := parseFresh()
		fresh = append(fresh, coldShadowTarget{sf: sf, expr: expr})
	}
	cursor := 0
	allocs := testing.AllocsPerRun(runs, func() {
		target := fresh[cursor]
		cursor++
		c := NewShadowCache(target.sf)
		if c.IsShadowed(target.expr, "undefined") {
			panic("unexpected shadow")
		}
	})
	if allocs > 6 {
		t.Fatalf("cold ShadowCache lookup on fresh 1,000-call file allocated %.1f objects/op, want <= 6 (no file-wide literal index)", allocs)
	}
}

func BenchmarkShadowCacheSingleTypeofUndefinedIn1000CallFile(b *testing.B) {
	var src strings.Builder
	src.WriteString("function f(value) { return typeof value === \"undefined\"; }\n")
	for i := range 1000 {
		fmt.Fprintf(&src, "record(\"event-%d\");\n", i)
	}
	code := src.String()

	const batchSize = 64
	type coldShadowTarget struct {
		sf   *ast.SourceFile
		expr *ast.Node
	}
	batch := make([]coldShadowTarget, 0, batchSize)

	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		if i%batchSize == 0 {
			b.StopTimer()
			clear(batch)
			batch = batch[:0]
			count := min(batchSize, b.N-i)
			for range count {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/typeof.js",
					PathKey:  "/typeof.js",
				}, code, core.ScriptKindJS)
				batch = append(batch, coldShadowTarget{
					sf:   sf,
					expr: sf.Statements.Nodes[0].Body().AsBlock().Statements.Nodes[0].AsReturnStatement().Expression,
				})
			}
			b.StartTimer()
		}
		target := batch[i%batchSize]
		cache := NewShadowCache(target.sf)
		if cache.IsShadowed(target.expr, "undefined") {
			b.Fatal("unexpected shadow")
		}
	}
}

func TestShadowCacheReusesOuterDeclarationScans(t *testing.T) {
	for _, test := range []struct {
		code string
		kind shadowScanKind
	}{
		{`function outer() { const a = () => Promise; const b = () => Promise; }`, shadowScanBlock},
		{`function outer() { const a = () => Promise; const b = () => Promise; }`, shadowScanHoistedVar},
		{`function outer(value) { const a = () => Promise; const b = () => Promise; }`, shadowScanParameters},
		{`namespace N { const a = () => Promise; const b = () => Promise; }`, shadowScanModuleBlock},
		{`switch (value) { case 1: const a = () => Promise; break; default: const b = () => Promise; }`, shadowScanCaseBlock},
		{`class C { static { const a = () => Promise; const b = () => Promise; } }`, shadowScanHoistedVar},
	} {
		t.Run(fmt.Sprintf("%d/%s", test.kind, test.code), func(t *testing.T) {
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts", PathKey: "/test.ts",
			}, "function unrelated(Promise) {}\n"+test.code, core.ScriptKindTS)
			var references []*ast.Node
			for _, node := range collectIdentifierNodes(source.AsNode()) {
				if node.Text() == "Promise" && node.Parent.Kind == ast.KindArrowFunction {
					references = append(references, node)
				}
			}
			if len(references) != 2 {
				t.Fatalf("got %d references, want 2", len(references))
			}
			cache := NewShadowCache(source)
			if cache.IsShadowed(references[0], "Promise") {
				t.Fatal("sibling parameter must not shadow Promise")
			}
			for outer := references[0].Parent.Parent; outer != nil; outer = outer.Parent {
				key := shadowScanKey{node: outer, name: "Promise", kind: test.kind}
				if result, ok := cache.scans[key]; ok {
					if result {
						t.Fatal("outer declaration scan must be negative")
					}
					// A sentinel proves the second sibling reads the cache instead of rescanning the AST.
					cache.scans[key] = true
					if !cache.IsShadowed(references[1], "Promise") {
						t.Fatal("second sibling did not reuse the outer declaration scan")
					}
					return
				}
			}
			t.Fatal("missing cached outer declaration scan")
		})
	}
}

func BenchmarkShadowCacheSiblingFactories(b *testing.B) {
	for _, wrapper := range []struct{ name, prefix, suffix string }{
		{"top-level", "", ""},
		{"describe", "describe('suite', () => {\n", "});"},
		{"setup", "function setup() {\n", "}"},
	} {
		for _, size := range []int{1000, 2000, 4000} {
			b.Run(fmt.Sprintf("%s/%d", wrapper.name, size), func(b *testing.B) {
				code := "function unrelated(Promise) {}\n" + wrapper.prefix +
					strings.Repeat("rs.doMock('m', () => Promise.resolve({}));\n", size) + wrapper.suffix
				source := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/bench.ts", PathKey: "/bench.ts",
				}, code, core.ScriptKindTS)
				var references []*ast.Node
				for _, node := range collectIdentifierNodes(source.AsNode()) {
					if node.Text() == "Promise" && node.Parent.Kind == ast.KindPropertyAccessExpression {
						references = append(references, node)
					}
				}
				if len(references) != size {
					b.Fatalf("got %d references, want %d", len(references), size)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					cache := NewShadowCache(source)
					for _, reference := range references {
						if cache.IsShadowed(reference, "Promise") {
							b.Fatal("unrelated parameter must not shadow Promise")
						}
					}
				}
			})
		}
	}
}

func collectIdentifierNodes(root *ast.Node) []*ast.Node {
	var identifiers []*ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindIdentifier {
			identifiers = append(identifiers, node)
		}
		node.ForEachChild(visit)
		return false
	}
	root.ForEachChild(visit)
	return identifiers
}

func TestShadowCachePathCompressionAndCallbackDelegation(t *testing.T) {
	t.Parallel()

	t.Run("left-associative sum compresses anchor path to one outer scope entry", func(t *testing.T) {
		t.Parallel()
		const terms = 512
		var b strings.Builder
		b.WriteString("const w = function window() {};\nconst total = ")
		for i := range terms {
			if i > 0 {
				b.WriteString(" + ")
			}
			b.WriteString("window.innerWidth")
		}
		b.WriteString(";\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/sum.ts",
			PathKey:  "/sum.ts",
		}, b.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		cache := NewShadowCache(sf)
		count := 0
		for _, id := range collectIdentifierNodes(sf.AsNode()) {
			if id.Text() == "window" && id.Parent != nil && id.Parent.Kind == ast.KindPropertyAccessExpression {
				count++
				if cache.IsShadowed(id, "window") {
					t.Fatal("window receiver outside named function expression must not be shadowed")
				}
			}
		}
		if count != terms {
			t.Fatalf("visited %d window nodes, want %d", count, terms)
		}
		if len(cache.shadowed) != 1 {
			t.Fatalf("shadowed entries = %d, want 1", len(cache.shadowed))
		}
	})

	t.Run("chained callbacks delegate to outer scope cache and scale linearly", func(t *testing.T) {
		t.Parallel()
		measure := func(n int) (anchorEntries, unshadowed, shadowed int) {
			var b strings.Builder
			b.WriteString("Promise.resolve()")
			for i := range n {
				switch i {
				case n / 2:
					b.WriteString(".then((window) => window.innerWidth)")
				case n/2 + 1:
					b.WriteString(".then(() => { return window.innerWidth; })")
				default:
					b.WriteString(".then(() => window.innerWidth)")
				}
			}
			b.WriteString(";\n")
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/callbacks.ts",
				PathKey:  "/callbacks.ts",
			}, b.String(), core.ScriptKindTS)
			binder.BindSourceFile(sf)

			cache := NewShadowCache(sf)
			var refs []*ast.Node
			for _, id := range collectIdentifierNodes(sf.AsNode()) {
				if id.Text() == "window" && id.Parent != nil && id.Parent.Kind == ast.KindPropertyAccessExpression {
					refs = append(refs, id)
					if cache.IsShadowed(id, "window") {
						shadowed++
					} else {
						unshadowed++
					}
				}
			}
			if len(refs) != n {
				t.Fatalf("collected %d window refs, want %d", len(refs), n)
			}
			// Verify outer SourceFile delegation: flipping the SourceFile cache
			// sentinel on a fresh cache after the first callback must propagate
			// to every subsequent unshadowed callback.
			sentinelCache := NewShadowCache(sf)
			if sentinelCache.IsShadowed(refs[0], "window") {
				t.Fatal("first callback must not be shadowed")
			}
			outerKey := shadowCacheKey{scope: sf.AsNode(), name: "window"}
			if got, ok := sentinelCache.shadowed[outerKey]; !ok || got {
				t.Fatalf("expected negative outer SourceFile cache entry, got (%v, %v)", got, ok)
			}
			sentinelCache.shadowed[outerKey] = true
			if !sentinelCache.IsShadowed(refs[len(refs)-1], "window") {
				t.Fatal("subsequent unshadowed callback did not delegate to outer SourceFile cache")
			}
			return len(cache.anchorByNode), unshadowed, shadowed
		}

		anchors128, unshadowed128, shadowed128 := measure(128)
		anchors256, unshadowed256, shadowed256 := measure(256)
		if shadowed128 != 1 || unshadowed128 != 127 {
			t.Fatalf("128 callbacks: shadowed=%d unshadowed=%d, want 1, 127", shadowed128, unshadowed128)
		}
		if shadowed256 != 1 || unshadowed256 != 255 {
			t.Fatalf("256 callbacks: shadowed=%d unshadowed=%d, want 1, 255", shadowed256, unshadowed256)
		}
		if anchors256 > anchors128*2+32 {
			t.Fatalf("anchorByNode grew super-linearly: 128=%d 256=%d", anchors128, anchors256)
		}
	})

	t.Run("block-body callbacks reuse outer scope despite unrelated for/function helper", func(t *testing.T) {
		t.Parallel()
		var b strings.Builder
		b.WriteString("function warmup(xs: number[]) { for (const x of xs) consume(x); }\nPromise.resolve()")
		for range 16 {
			b.WriteString(".then(() => { return window.innerWidth; })")
		}
		b.WriteString(";\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/block-callbacks.ts",
			PathKey:  "/block-callbacks.ts",
		}, b.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var refs []*ast.Node
		for _, id := range collectIdentifierNodes(sf.AsNode()) {
			if id.Text() == "window" && id.Parent != nil && id.Parent.Kind == ast.KindPropertyAccessExpression {
				refs = append(refs, id)
			}
		}
		cache := NewShadowCache(sf)
		if cache.IsShadowed(refs[0], "window") {
			t.Fatal("first block callback must not be shadowed")
		}
		outerKey := shadowCacheKey{scope: sf.AsNode(), name: "window"}
		if got, ok := cache.shadowed[outerKey]; !ok || got {
			t.Fatalf("expected negative outer SourceFile cache entry, got (%v, %v)", got, ok)
		}
		cache.shadowed[outerKey] = true
		if !cache.IsShadowed(refs[len(refs)-1], "window") {
			t.Fatal("subsequent block-body callback did not delegate to outer SourceFile cache")
		}
	})

	t.Run("block-body callback with for-loop hoisted function still reports shadowed", func(t *testing.T) {
		t.Parallel()
		code := `Promise.resolve().then(() => { for (;;) function window() {} return window.innerWidth; });`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/for-hoist.ts",
			PathKey:  "/for-hoist.ts",
		}, code, core.ScriptKindTS)
		binder.BindSourceFile(sf)

		cache := NewShadowCache(sf)
		checked := false
		for _, id := range collectIdentifierNodes(sf.AsNode()) {
			if id.Text() == "window" && id.Parent != nil && id.Parent.Kind == ast.KindPropertyAccessExpression {
				checked = true
				if !cache.IsShadowed(id, "window") {
					t.Fatal("for-loop hoisted function declaration must shadow window")
				}
			}
		}
		if !checked {
			t.Fatal("missing window reference")
		}
	})

	t.Run("nested blocks inside chained .then callbacks scale linearly without quadratic parent walks", func(t *testing.T) {
		t.Parallel()

		measure := func(n int) (anchorEntries, shadowedEntries int) {
			var b strings.Builder
			b.WriteString("function run(p: Promise<number | undefined>, enabled: boolean) {\n  return p")
			for i := range n {
				if i == n/2 {
					b.WriteString("\n    .then(undefined => { if (enabled) { return undefined === undefined ? 0 : undefined; } return undefined; })")
				} else {
					b.WriteString("\n    .then(x => { if (enabled) { return x === undefined ? 0 : x; } return x; })")
				}
			}
			b.WriteString(";\n}\n")
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/chained-nested-blocks.ts",
				PathKey:  "/chained-nested-blocks.ts",
			}, b.String(), core.ScriptKindTS)
			binder.BindSourceFile(sf)

			var refs []*ast.Node
			var arrows []*ast.Node
			for _, id := range collectIdentifierNodes(sf.AsNode()) {
				if id.Text() == "undefined" && id.Parent != nil && id.Parent.Kind == ast.KindBinaryExpression &&
					id.Parent.AsBinaryExpression().Right == id {
					refs = append(refs, id)
					for cur := id.Parent; cur != nil; cur = cur.Parent {
						if cur.Kind == ast.KindArrowFunction {
							arrows = append(arrows, cur)
							break
						}
					}
				}
			}
			if len(refs) != n || len(arrows) != n {
				t.Fatalf("collected %d refs / %d arrows, want %d", len(refs), len(arrows), n)
			}

			// Exact parity with IsShadowed across both forward and reverse traversal orders.
			cache := NewShadowCache(sf)
			shadowedCount := 0
			for i, ref := range refs {
				got := cache.IsShadowed(ref, "undefined")
				want := IsShadowed(ref, "undefined")
				if got != want {
					t.Fatalf("callback %d: cache.IsShadowed = %v, want %v", i, got, want)
				}
				if got {
					shadowedCount++
				}
			}
			if shadowedCount != 1 {
				t.Fatalf("shadowed callbacks = %d, want 1", shadowedCount)
			}

			revCache := NewShadowCache(sf)
			for i := len(refs) - 1; i >= 0; i-- {
				if got, want := revCache.IsShadowed(refs[i], "undefined"), IsShadowed(refs[i], "undefined"); got != want {
					t.Fatalf("reverse callback %d: cache.IsShadowed = %v, want %v", i, got, want)
				}
			}

			// Deterministic O(1)-amortized proof: after querying only the first
			// callback, every chained `.then(...)` CallExpression is already
			// path-compressed to the enclosing run() body block, AND flipping
			// the memoized outer block entry propagates to every remaining
			// unshadowed callback (proving none re-walked outer scopes).
			runBody := sf.Statements.Nodes[0].Body()
			probeCache := NewShadowCache(sf)
			if probeCache.IsShadowed(refs[0], "undefined") {
				t.Fatal("first callback must not be shadowed")
			}
			for i, arrow := range arrows {
				anchor, ok := probeCache.anchorByNode[arrow.Parent]
				if !ok || anchor.Parent != runBody {
					t.Fatalf("callback %d call expression not path-compressed to run() body after first query: ok=%v", i, ok)
				}
			}
			outerKey := shadowCacheKey{scope: runBody, name: "undefined", crossedScope: true}
			if got, ok := probeCache.shadowed[outerKey]; !ok || got {
				t.Fatalf("expected negative memoized run() body entry, got (%v, %v)", got, ok)
			}
			probeCache.shadowed[outerKey] = true
			for i := 1; i < len(refs); i++ {
				if i == n/2 {
					continue
				}
				if !probeCache.IsShadowed(refs[i], "undefined") {
					t.Fatalf("callback %d did not reuse memoized run() body entry", i)
				}
			}

			return len(cache.anchorByNode), len(cache.shadowed)
		}

		anchors128, shadowed128 := measure(128)
		anchors256, shadowed256 := measure(256)
		if anchors256 > anchors128*2+32 {
			t.Fatalf("anchorByNode grew super-linearly: 128=%d 256=%d", anchors128, anchors256)
		}
		if shadowed256 > shadowed128*2+32 {
			t.Fatalf("shadowed cache grew super-linearly: 128=%d 256=%d", shadowed128, shadowed256)
		}
	})

	countVarContainerSteps := func(block *ast.Node, cached map[*ast.Node]*ast.Node) int {
		if _, ok := cached[block]; ok {
			return 0
		}
		steps := 0
		for cur := block.Parent; cur != nil; cur = cur.Parent {
			steps++
			if _, done := classifyVarContainer(cur); done {
				return steps
			}
			if _, ok := cached[cur]; ok {
				return steps
			}
		}
		return steps
	}

	t.Run("long else-if chains path-compress enclosingVarContainer linearly", func(t *testing.T) {
		t.Parallel()

		measure := func(n int, reverse bool) (visits, varCacheEntries int) {
			var b strings.Builder
			b.WriteString("function unrelated(undefined: any) {}\n")
			b.WriteString("function f(x: number | undefined, tag: number) {\n")
			for i := range n {
				switch i {
				case 0:
					fmt.Fprintf(&b, "  if (tag === %d) { return x === undefined ? %d : x; }\n", i, i)
				case n / 2:
					fmt.Fprintf(&b, "  else if (tag === %d) { const undefined = 1; return x === undefined ? %d : x; }\n", i, i)
				default:
					fmt.Fprintf(&b, "  else if (tag === %d) { return x === undefined ? %d : x; }\n", i, i)
				}
			}
			b.WriteString("  return x;\n}\n")

			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/else-if-chain.ts",
				PathKey:  "/else-if-chain.ts",
			}, b.String(), core.ScriptKindTS)
			binder.BindSourceFile(sf)

			fnDecl := sf.Statements.Nodes[1]
			var refs []*ast.Node
			var blocks []*ast.Node
			for _, id := range collectIdentifierNodes(fnDecl) {
				if id.Text() == "undefined" && id.Parent != nil && id.Parent.Kind == ast.KindBinaryExpression &&
					id.Parent.AsBinaryExpression().Right == id {
					refs = append(refs, id)
					for cur := id.Parent; cur != nil; cur = cur.Parent {
						if cur.Kind == ast.KindBlock {
							blocks = append(blocks, cur)
							break
						}
					}
				}
			}
			if len(refs) != n || len(blocks) != n {
				t.Fatalf("collected %d refs / %d blocks, want %d", len(refs), len(blocks), n)
			}

			cache := NewShadowCache(sf)
			shadowedCount := 0
			for step := range n {
				idx := step
				if reverse {
					idx = n - 1 - step
				}
				block := blocks[idx]
				if block.Locals().Get("undefined") == nil {
					visits += countVarContainerSteps(block, cache.varContainerByNode)
				}
				got := cache.IsShadowed(refs[idx], "undefined")
				want := IsShadowed(refs[idx], "undefined")
				if got != want {
					t.Fatalf("branch %d (reverse=%v): cache.IsShadowed = %v, want %v", idx, reverse, got, want)
				}
				if got {
					shadowedCount++
				} else {
					if container, ok := cache.varContainerByNode[block]; !ok || container != fnDecl {
						t.Fatalf("branch %d block not cached to enclosing function: ok=%v", idx, ok)
					}
				}
			}
			if shadowedCount != 1 {
				t.Fatalf("shadowed branches = %d, want 1", shadowedCount)
			}
			return visits, len(cache.varContainerByNode)
		}

		for _, reverse := range []bool{false, true} {
			visits128, entries128 := measure(128, reverse)
			visits256, entries256 := measure(256, reverse)
			if visits256 > visits128*3 {
				t.Fatalf("else-if chain (reverse=%v) varContainer visits grew super-linearly: 128=%d 256=%d", reverse, visits128, visits256)
			}
			if entries256 > entries128*2+32 {
				t.Fatalf("else-if chain (reverse=%v) varContainerByNode grew super-linearly: 128=%d 256=%d", reverse, entries128, entries256)
			}
		}
	})

	t.Run("deeply nested if blocks path-compress enclosingVarContainer linearly", func(t *testing.T) {
		t.Parallel()

		measure := func(n int, reverse bool) (visits, varCacheEntries int) {
			var b strings.Builder
			b.WriteString("function unrelated(undefined: any) {}\n")
			b.WriteString("function f(x: number | undefined, cond: boolean) {\n")
			for i := range n {
				b.WriteString("if (cond) { ")
				if i == n-1 {
					b.WriteString("const undefined = 1; ")
				}
				fmt.Fprintf(&b, "if (x === undefined) { return %d; } ", i)
			}
			for range n {
				b.WriteString("}")
			}
			b.WriteString("\nreturn x;\n}\n")

			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/nested-if-blocks.ts",
				PathKey:  "/nested-if-blocks.ts",
			}, b.String(), core.ScriptKindTS)
			binder.BindSourceFile(sf)

			fnDecl := sf.Statements.Nodes[1]
			var refs []*ast.Node
			var blocks []*ast.Node
			for _, id := range collectIdentifierNodes(fnDecl) {
				if id.Text() == "undefined" && id.Parent != nil && id.Parent.Kind == ast.KindBinaryExpression &&
					id.Parent.AsBinaryExpression().Right == id {
					refs = append(refs, id)
					for cur := id.Parent; cur != nil; cur = cur.Parent {
						if cur.Kind == ast.KindBlock {
							blocks = append(blocks, cur)
							break
						}
					}
				}
			}
			if len(refs) != n || len(blocks) != n {
				t.Fatalf("collected %d refs / %d blocks, want %d", len(refs), len(blocks), n)
			}

			cache := NewShadowCache(sf)
			shadowedCount := 0
			for step := range n {
				idx := step
				if reverse {
					idx = n - 1 - step
				}
				block := blocks[idx]
				if block.Locals().Get("undefined") == nil {
					visits += countVarContainerSteps(block, cache.varContainerByNode)
				}
				got := cache.IsShadowed(refs[idx], "undefined")
				want := IsShadowed(refs[idx], "undefined")
				if got != want {
					t.Fatalf("nested if %d (reverse=%v): cache.IsShadowed = %v, want %v", idx, reverse, got, want)
				}
				if got {
					shadowedCount++
				} else {
					if container, ok := cache.varContainerByNode[block]; !ok || container != fnDecl {
						t.Fatalf("nested if %d block not cached to enclosing function: ok=%v", idx, ok)
					}
				}
			}
			if shadowedCount != 1 {
				t.Fatalf("shadowed nested blocks = %d, want 1", shadowedCount)
			}
			return visits, len(cache.varContainerByNode)
		}

		for _, reverse := range []bool{false, true} {
			visits128, entries128 := measure(128, reverse)
			visits256, entries256 := measure(256, reverse)
			if visits256 > visits128*3 {
				t.Fatalf("nested if blocks (reverse=%v) varContainer visits grew super-linearly: 128=%d 256=%d", reverse, visits128, visits256)
			}
			if entries256 > entries128*2+32 {
				t.Fatalf("nested if blocks (reverse=%v) varContainerByNode grew super-linearly: 128=%d 256=%d", reverse, entries128, entries256)
			}
		}
	})
}
