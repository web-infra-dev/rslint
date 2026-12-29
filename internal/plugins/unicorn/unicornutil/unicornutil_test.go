package unicornutil

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

func TestArrayClassificationQueryOrder(t *testing.T) {
	for _, arrayFirst := range []bool{false, true} {
		name := "indexed-first"
		if arrayFirst {
			name = "array-first"
		}
		t.Run(name, func(t *testing.T) {
			testRule := rule.Rule{
				Name: "test/array-classification",
				Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
					return rule.RuleListeners{ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "value" || node.Parent.Kind != ast.KindCallExpression {
							return
						}
						var isArray, skipIndexed bool
						if arrayFirst {
							isArray = IsArray(ctx, node)
							skipIndexed = ShouldSkipKnownNonArrayReceiver(ctx, node)
						} else {
							skipIndexed = ShouldSkipKnownNonArrayReceiver(ctx, node)
							isArray = IsArray(ctx, node)
						}
						// A typed array is an indexed collection, but never a plain
						// array. Sharing a file cache must not mix those two answers.
						if isArray || skipIndexed || !IsKnownNonArray(ctx, node) || !IsIndexedCollection(ctx, node) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Typed array classification depends on query order."})
						}
					}}
				},
			}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
				[]rule_tester.ValidTestCase{
					{Code: "const value = new Uint8Array(); use(value);", FileName: "file.js"},
					{Code: "const value = Uint8Array.of(...input); use(value);", FileName: "file.js"},
					{Code: "const value = Float32Array.from(input); use(value);", FileName: "file.js"},
				}, nil)
		})
	}
}

func TestArrayCacheIsolationWithAndWithoutTypeChecker(t *testing.T) {
	for _, stringFirst := range []bool{false, true} {
		name := "checker-first"
		if stringFirst {
			name = "string-first"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				code       string
				wantNonIdx bool
			}{
				{
					name:       "inferred-set",
					code:       "function getBox() { return new Set<number>(); } const value = getBox(); check(value.join());",
					wantNonIdx: true,
				},
				{
					name:       "inferred-array",
					code:       "function getArr() { return [1, 2]; } const value = getArr(); check(value.join());",
					wantNonIdx: false,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					testRule := rule.Rule{
						Name: "test/array-cache-isolation",
						Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
							evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(ctx.TypeChecker, ctx.SourceFile, ctx.Refs)
							evaluator.GlobalAccess = ctx.Globals.Access
							seen := false
							return rule.RuleListeners{
								ast.KindCallExpression: func(node *ast.Node) {
									callee := node.Expression()
									if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
										return
									}
									seen = true
									joinCall := node.Arguments()[0]
									receiver := joinCall.Expression().AsPropertyAccessExpression().Expression
									noCheckerCtx := ctx
									noCheckerCtx.TypeChecker = nil
									var gotString, gotNonIdx, gotNoCheckerNonIdx bool
									if stringFirst {
										gotString = IsString(ctx, joinCall, evaluator)
										gotNoCheckerNonIdx = IsKnownNonIndexedCollection(noCheckerCtx, receiver)
										gotNonIdx = IsKnownNonIndexedCollection(ctx, receiver)
									} else {
										gotNonIdx = IsKnownNonIndexedCollection(ctx, receiver)
										gotNoCheckerNonIdx = IsKnownNonIndexedCollection(noCheckerCtx, receiver)
										gotString = IsString(ctx, joinCall, evaluator)
									}
									// Clearing ctx.TypeChecker locally (both directly and inside IsString)
									// must never poison or read checker-backed cache entries on the shared FileCache.
									if gotString {
										ctx.ReportNode(joinCall, rule.RuleMessage{Id: "string", Description: "IsString unexpectedly used checker-cached array result."})
									}
									if gotNoCheckerNonIdx {
										ctx.ReportNode(receiver, rule.RuleMessage{Id: "no-checker", Description: "No-checker IsKnownNonIndexedCollection unexpectedly read checker-cached entry."})
									}
									if gotNonIdx != tc.wantNonIdx {
										ctx.ReportNode(receiver, rule.RuleMessage{Id: "non-indexed", Description: "IsKnownNonIndexedCollection cache was poisoned by no-checker lookup."})
									}
								},
								rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
									if !seen {
										ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
									}
								},
							}
						},
					}
					rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
						[]rule_tester.ValidTestCase{{Code: tc.code, FileName: "cache.ts"}}, nil)
				})
			}
		})
	}
}

func TestClassifyArrayIdentifierUsingBindings(t *testing.T) {
	// `const`, `using`, and `await using` are all immutable bindings and follow
	// their initializers consistently across both `.ts` and `.js`, even without
	// a TypeChecker.
	for _, file := range []string{"case.ts", "case.js"} {
		for _, tc := range []struct {
			name string
			code string
			want bool
		}{
			{
				name: "const-set-is-non-indexed",
				code: "async function run() { const value = new Set(); check(value); }",
				want: true,
			},
			{
				name: "using-set-is-non-indexed-without-checker",
				code: "async function run() { using value = new Set(); check(value); }",
				want: true,
			},
			{
				name: "await-using-set-is-non-indexed-without-checker",
				code: "async function run() { await using value = new Set(); check(value); }",
				want: true,
			},
			{
				name: "let-set-stays-unknown-without-checker",
				code: "async function run() { let value = new Set(); check(value); }",
				want: false,
			},
		} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				testRule := rule.Rule{
					Name: "test/using-const-like",
					Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
						ctx.TypeChecker = nil
						seen := false
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								callee := node.Expression()
								if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
									return
								}
								seen = true
								arg := node.Arguments()[0]
								if IsKnownNonArray(ctx, arg) != tc.want ||
									IsKnownNonIndexedCollection(ctx, arg) != tc.want ||
									IsKnownNonIndexedCollectionWithOptions(ctx, arg, ArrayReceiverOptions{}) != tc.want {
									ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Unexpected using/await using classification."})
								}
							},
							rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
								if !seen {
									ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
								}
							},
						}
					},
				}
				rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
					[]rule_tester.ValidTestCase{{Code: tc.code, FileName: file}}, nil)
			})
		}

		// `IsKnownNonString` must keep `new CustomClass()` unknown (preserving
		// `prefer-includes` safety on custom classes), while opt-in
		// `StringReceiverOptions` classifies local non-String classes and objects.
		t.Run(file+"/using-class-non-string-options-without-checker", func(t *testing.T) {
			for _, tc := range []struct {
				name           string
				code           string
				wantDefault    bool
				wantWithSyntax bool
			}{
				{
					name:           "new-catalog",
					code:           "class Catalog {} const catalog = new Catalog(); check(catalog);",
					wantDefault:    false,
					wantWithSyntax: true,
				},
				{
					name:           "using-page",
					code:           "class Page {} async function run() { using value = new Page(); check(value); }",
					wantDefault:    false,
					wantWithSyntax: true,
				},
				{
					name:           "await-using-page",
					code:           "class Page {} async function run() { await using value = new Page(); check(value); }",
					wantDefault:    false,
					wantWithSyntax: true,
				},
				{
					name:           "object-literal",
					code:           "check(({ slice(start, end) { return end; } }));",
					wantDefault:    false,
					wantWithSyntax: true,
				},
				{
					name:           "const-object-literal",
					code:           "const page = { slice(start, end) { return end; } }; check(page);",
					wantDefault:    false,
					wantWithSyntax: true,
				},
				{
					name:           "string-subclass",
					code:           "class CustomString extends String {} check(new CustomString('a'));",
					wantDefault:    false,
					wantWithSyntax: false,
				},
				{
					name:           "class-this",
					code:           "class Page { read() { check(this); } }",
					wantDefault:    false,
					wantWithSyntax: true,
				},
				{
					name:           "string-subclass-this",
					code:           "class CustomString extends String { read() { check(this); } }",
					wantDefault:    false,
					wantWithSyntax: false,
				},
				{
					name:           "object-method-this",
					code:           "const page = { read() { check(this); } };",
					wantDefault:    false,
					wantWithSyntax: true,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					testRule := rule.Rule{
						Name: "test/using-non-string",
						Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
							ctx.TypeChecker = nil
							seen := false
							return rule.RuleListeners{
								ast.KindCallExpression: func(node *ast.Node) {
									callee := node.Expression()
									if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
										return
									}
									seen = true
									arg := node.Arguments()[0]
									if IsKnownNonString(ctx, arg) != tc.wantDefault ||
										IsKnownNonStringWithAnnotations(ctx, arg) != tc.wantDefault {
										ctx.ReportNode(node, rule.RuleMessage{Id: "default-non-string", Description: "Unexpected default IsKnownNonString result."})
									}
									if IsKnownNonStringWithOptions(ctx, arg, StringReceiverOptions{
										CheckClassSyntax:  true,
										CheckObjectSyntax: true,
									}) != tc.wantWithSyntax {
										ctx.ReportNode(node, rule.RuleMessage{Id: "syntax-non-string", Description: "Unexpected IsKnownNonStringWithOptions result."})
									}
								},
								rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
									if !seen {
										ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
									}
								},
							}
						},
					}
					rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
						[]rule_tester.ValidTestCase{{Code: tc.code, FileName: file}}, nil)
				})
			}
		})

		// Disposable Array subclasses must not be ruled out as non-arrays, while
		// non-array disposable classes stay guarded and unknown external resources
		// stay unknown when ancestry is unavailable.
		t.Run(file+"/using-disposable-class-ancestry", func(t *testing.T) {
			for _, tc := range []struct {
				name        string
				code        string
				wantNonArr  bool
				wantIsArray bool
			}{
				{
					name:        "disposable-array-subclass",
					code:        "class Batch extends Array { [Symbol.dispose]() { this.length = 0; } } function run() { using items = new Batch([1, 2], [3]); check(items); }",
					wantNonArr:  false,
					wantIsArray: true,
				},
				{
					name:        "async-disposable-non-array-class",
					code:        "class View { [Symbol.asyncDispose]() {} } async function run() { await using view = new View(); check(view); }",
					wantNonArr:  true,
					wantIsArray: false,
				},
				{
					name:        "unknown-external-disposable-without-checker",
					code:        "function run() { using resource = new ExternalDisposable(); check(resource); }",
					wantNonArr:  false,
					wantIsArray: false,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					testRule := rule.Rule{
						Name: "test/using-class-ancestry",
						Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
							ctx.TypeChecker = nil
							seen := false
							return rule.RuleListeners{
								ast.KindCallExpression: func(node *ast.Node) {
									callee := node.Expression()
									if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
										return
									}
									seen = true
									arg := node.Arguments()[0]
									if IsKnownNonArray(ctx, arg) != tc.wantNonArr ||
										IsKnownNonIndexedCollection(ctx, arg) != tc.wantNonArr ||
										ShouldSkipKnownNonArrayReceiver(ctx, arg) != tc.wantNonArr ||
										IsArray(ctx, arg) != tc.wantIsArray ||
										IsIndexedCollection(ctx, arg) != tc.wantIsArray {
										ctx.ReportNode(node, rule.RuleMessage{Id: "ancestry", Description: "Unexpected disposable class ancestry classification."})
									}
								},
								rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
									if !seen {
										ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
									}
								},
							}
						},
					}
					rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
						[]rule_tester.ValidTestCase{{Code: tc.code, FileName: file}}, nil)
				})
			}
		})
	}

	// Malformed interface heritage expressions (e.g. `extends base()`) must return
	// unknown instead of panicking on TypeReferenceNode casts.
	t.Run("invalid-interface-heritage-no-panic", func(t *testing.T) {
		testRule := rule.Rule{
			Name: "test/invalid-interface-heritage",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				ctx.TypeChecker = nil
				seen := false
				checkNonDOM := NewNonDOMNodeCheck(ctx)
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						callee := node.Expression()
						if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
							return
						}
						seen = true
						arg := node.Arguments()[0]
						if IsKnownNonString(ctx, arg) ||
							IsKnownNonStringWithOptions(ctx, arg, StringReceiverOptions{CheckClassSyntax: true, CheckObjectSyntax: true}) ||
							IsKnownNonStringSyntax(ctx, arg) ||
							IsKnownNonStringWithAnnotations(ctx, arg) ||
							checkNonDOM(arg) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "heritage", Description: "Invalid interface heritage must stay unknown."})
						}
					},
					rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
						if !seen {
							ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
						}
					},
				}
			},
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{{
				Code:     "declare function base(): any; interface Items extends base() { slice(start: number, end: number): number[]; } declare const items: Items; check(items);",
				FileName: "invalid-heritage.ts",
			}}, nil)
	})

	t.Run("await-using-explicit-annotation", func(t *testing.T) {
		testRule := rule.Rule{
			Name: "test/using-annotation",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				ctx.TypeChecker = nil
				seen := false
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						callee := node.Expression()
						if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
							return
						}
						seen = true
						if !IsKnownNonIndexedCollection(ctx, node.Arguments()[0]) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Expected annotated await using to be non-indexed."})
						}
					},
					rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
						if !seen {
							ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
						}
					},
				}
			},
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{{Code: "async function run() { await using value: Set<number> = getResource(); check(value); }", FileName: "case.ts"}}, nil)
	})

	// Explicit ConstOnlyBindings keeps upstream's `kind === 'const'` semantics
	// consistently across `.js` and `.ts`, rejecting both `using` and `await using`.
	t.Run("const-only-bindings-rejects-using-and-await-using", func(t *testing.T) {
		for _, file := range []string{"case.js", "case.ts"} {
			t.Run(file, func(t *testing.T) {
				testRule := rule.Rule{
					Name: "test/const-only-using",
					Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
						ctx.TypeChecker = nil
						seen := false
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								callee := node.Expression()
								if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
									return
								}
								seen = true
								if ShouldSkipKnownNonArrayReceiverWithOptions(ctx, node.Arguments()[0], ArrayReceiverOptions{ConstOnlyBindings: true}) {
									ctx.ReportNode(node, rule.RuleMessage{Id: "using", Description: "ConstOnlyBindings must not follow using/await using."})
								}
							},
							rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
								if !seen {
									ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
								}
							},
						}
					},
				}
				rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
					[]rule_tester.ValidTestCase{
						{Code: "async function run() { using value = new Set(); check(value); }", FileName: file},
						{Code: "async function run() { await using value = new Set(); check(value); }", FileName: file},
					}, nil)
			})
		}
	})

	// IsString keeps its `const`-only policy consistent between direct identifiers and `.join()`.
	t.Run("string-join-ignores-using", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			want bool
		}{
			{name: "const-join", code: "async function run() { const value = [1, 2]; check(value.join()); }", want: true},
			{name: "using-join", code: "async function run() { using value = [1, 2]; check(value.join()); }", want: false},
			{name: "await-using-join", code: "async function run() { await using value = [1, 2]; check(value.join()); }", want: false},
			{name: "using-string", code: "async function run() { using value = 'a'; check(value); }", want: false},
			{name: "await-using-string", code: "async function run() { await using value = 'a'; check(value); }", want: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testRule := rule.Rule{
					Name: "test/string-using",
					Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
						evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(ctx.TypeChecker, ctx.SourceFile, ctx.Refs)
						evaluator.GlobalAccess = ctx.Globals.Access
						seen := false
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								callee := node.Expression()
								if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
									return
								}
								seen = true
								if IsString(ctx, node.Arguments()[0], evaluator) != tc.want {
									ctx.ReportNode(node, rule.RuleMessage{Id: "string-using", Description: "IsString must treat using/await using consistently."})
								}
							},
							rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
								if !seen {
									ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing check call."})
								}
							},
						}
					},
				}
				rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
					[]rule_tester.ValidTestCase{{Code: tc.code, FileName: "case.ts"}}, nil)
			})
		}
	})
}

func TestArrayFactoryReturnAnnotationsWithoutChecker(t *testing.T) {
	for _, test := range []struct {
		name, code, file string
		nonArray         bool
	}{
		{"object", "function make(): {length: number} { return {length: 0}; } const value = make(); check(value);", "case.ts", true},
		{"alias", "function make(): Set<number> { return new Set(); } const factory = make; const value = factory(); check(value);", "case.ts", true},
		{"arrow", "const make = (): {length: number} => ({length: 0}); const value = make(); check(value);", "case.ts", true},
		{"jsdoc", "/** @returns {{length: number}} */ function make() { return {length: 0}; } const value = make(); check(value);", "case.js", true},
		{"jsdoc-arrow", "/** @returns {{length: number}} */ const make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"let-arrow", "let make = (): {length: number} => ({length: 0}); const value = make(); check(value);", "case.ts", true},
		{"var-alias", "function make(): Set<number> { return new Set(); } var factory = make; const value = factory(); check(value);", "case.ts", true},
		{"callable-binding", "const make: () => {length: number} = () => ({length: 0}); const value = make(); check(value);", "case.ts", true},
		{"generic-callable-binding", "const id: <T extends {length: number}>(x: T) => T = x => x; const value = id([1, 2]); check(value);", "case.ts", false},
		{"declared-generic-callable", "declare const copy: <T extends {length: number}>(x: T) => T; const value = copy([1, 2]); check(value);", "case.ts", false},
		{"generic-arrow", "const id = <T extends {length: number}>(x: T): T => x; const value = id([1, 2]); check(value);", "case.ts", false},
		{"generic-function", "function id<T extends {length: number}>(x: T): T { return x; } const value = id([1, 2]); check(value);", "case.ts", false},
		{"ts-arrow-beats-jsdoc", "/** @returns {{length: number}} */ const get = (): number[] => [1, 2]; const value = get(); check(value);", "case.ts", false},
		{"ts-fn-expr-beats-jsdoc", "/** @returns {{length: number}} */ const get = function(): number[] { return [1, 2]; }; const value = get(); check(value);", "case.ts", false},
		{"ts-non-array-arrow-beats-jsdoc", "/** @returns {number[]} */ const get = (): {length: number} => ({length: 1}); const value = get(); check(value);", "case.ts", true},
		{"ts-any-arrow-beats-jsdoc", "/** @returns {{length: number}} */ const get = (): any => [1, 2]; const value = get(); check(value);", "case.ts", false},
		{"ts-assertion-beats-jsdoc", "/** @returns {{length: number}} */ const get = (() => [1, 2]) as () => number[]; const value = get(); check(value);", "case.ts", false},
		{"ts-alias-beats-jsdoc", "function base(): number[] { return [1, 2]; } /** @returns {{length: number}} */ const get = base; const value = get(); check(value);", "case.ts", false},
		{"jsdoc-type-on-alias", "function load(): any { return {}; } /** @type {() => {length: number}} */ const rows = load; const value = rows(); check(value);", "case.ts", true},
		{"unannotated-alias-skips-target-jsdoc", "/** @returns {{length: number}} */ function load() { return [1, 2]; } const read = load; const value = read(); check(value);", "case.js", false},
		{"non-null-callee-skips-jsdoc", "/** @type {() => {length: number}} */ let load = [() => [1, 2]].at(0); const value = load!(); check(value);", "case.ts", false},
		{"satisfies-callee-skips-jsdoc", "/** @type {() => {length: number}} */ const load = () => [1, 2]; const value = (load satisfies () => unknown)(); check(value);", "case.ts", false},
		{"ts-as-callable-skips-jsdoc", "function load() { return [1, 2]; } /** @type {() => {length: number}} */ const read = load as () => number[]; const value = read(); check(value);", "case.ts", false},
		{"ts-angle-assertion-skips-jsdoc", "function load() { return [1, 2]; } /** @type {() => {length: number}} */ const read = <() => number[]>load; const value = read(); check(value);", "case.ts", false},
		{"ts-as-any-skips-jsdoc", "function load() { return [1, 2]; } /** @type {() => {length: number}} */ const read = load as any; const value = read(); check(value);", "case.ts", false},
		{"jsdoc-callable", "/** @type {function(): {length: number}} */ const make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"jsdoc-callable-multiline", "/**\n * @type {function(number): {\n *   length: number\n * }}\n */ const make = n => ({length: n}); const value = make(0); check(value);", "case.js", true},
		{"jsdoc-callable-reference", "class Result { length = 0; }\n/** @type {function(): Result} */\nconst make = () => new Result(); const value = make(); check(value);", "case.js", true},
		{"jsdoc-callable-array", "/** @type {function(): number[]} */ const make = () => [1]; const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-typed-array", "/** @type {function(): Uint8Array} */ const make = () => new Uint8Array(); const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-unknown", "/** @type {function(): any} */ const make = () => ({}); const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-malformed", "/** @type {function} */ const make = () => ({}); const value = make(); check(value);", "case.js", false},
		{"jsdoc-callable-let", "/** @type {() => {length: number}} */ let make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"jsdoc-var", "/** @returns {{length: number}} */ var make = () => ({length: 0}); const value = make(); check(value);", "case.js", true},
		{"jsdoc-template-object", "/** @template T\n * @param {T} item\n * @returns {{length: number, with: (index: number, value: T) => T}}\n */ function makeBox(item) { return {length: 1, with(index, value) { return item; }}; } const box = makeBox(1); check(box);", "case.js", true},
		{"jsdoc-template-arrow-object", "/** @template T\n * @param {T} item\n * @returns {{length: number, with: (index: number, value: T) => T}}\n */ const makeBox = item => ({length: 1, with(index, value) { return item; }}); const box = makeBox(1); check(box);", "case.js", true},
		{"jsdoc-template-array", "/** @template T\n * @param {T} item\n * @returns {T[]}\n */ function makeArray(item) { return [item]; } const xs = makeArray(1); check(xs);", "case.js", false},
		{"reassigned-function", "/** @returns {Set<number>} */ function make() { return new Set(); } make = () => [1]; const value = make(); check(value);", "case.js", false},
		{"reassigned-let", "let make = (): Set<number> => new Set(); make = () => [1]; const value = make(); check(value);", "case.ts", false},
		{"reassigned-callable", "/** @type {function(): Set<number>} */ var make = () => new Set(); make = () => [1]; const value = make(); check(value);", "case.js", false},
		{"destructuring-write", "/** @returns {Set<number>} */ function make() { return new Set(); } [make] = [() => [1]]; const value = make(); check(value);", "case.js", false},
		{"loop-write", "/** @returns {Set<number>} */ function make() { return new Set(); } for (make of [() => [1]]) {} const value = make(); check(value);", "case.js", false},
		{"array", "function make(): number[] { return []; } const value = make(); check(value);", "case.ts", false},
		{"typed-array", "function make(): Int8Array { return new Int8Array(); } const value = make(); check(value);", "case.ts", false},
		{"jsdoc-array", "/** @returns {number[]} */ function make() { return []; } const value = make(); check(value);", "case.js", false},
		{"unknown", "function make(): any { return {}; } const value = make(); check(value);", "case.ts", false},
		{"cycle", "const make = alias; const alias = make; const value = make(); check(value);", "case.ts", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRule := rule.Rule{Name: "test/factory-return", Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				ctx.TypeChecker = nil
				seen := false
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						callee := node.Expression()
						if !ast.IsIdentifier(callee) || callee.Text() != "check" || len(node.Arguments()) != 1 {
							return
						}
						seen = true
						if IsKnownNonIndexedCollection(ctx, node.Arguments()[0]) != test.nonArray {
							ctx.ReportNode(node, rule.RuleMessage{Id: "classification", Description: "Incorrect factory return classification."})
						}
					},
					rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
						if !seen {
							ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing classification input."})
						}
					},
				}
			}}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule, []rule_tester.ValidTestCase{{Code: test.code, FileName: test.file}}, nil)
		})
	}
}

func parseTestSource(code string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)
}

func parseTestJavaScript(code string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.js",
		PathKey:  "/test.js",
	}, code, core.ScriptKindJS)
}

func findTestNode(t *testing.T, sourceFile *ast.SourceFile, text string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if utils.TrimmedNodeText(sourceFile, node) == text {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(sourceFile.AsNode())
	if found == nil {
		t.Fatalf("missing node with text %q", text)
	}
	return found
}

func findTestCall(t *testing.T, sourceFile *ast.SourceFile, text string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if ast.IsCallExpression(node) && utils.TrimmedNodeText(sourceFile, node) == text {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(sourceFile.AsNode())
	if found == nil {
		t.Fatalf("missing call with text %q", text)
	}
	return found
}

func TestIsStaticPrimitiveArgument(t *testing.T) {
	sourceFile := parseTestSource(`
consume("value");
consume(1);
consume(null);
consume(undefined);
consume(void 0);
consume(1n);
consume({});
consume(value);
`)
	evaluator := staticeval.NewStaticStringEvaluatorWithoutScope()

	for _, test := range []struct {
		text string
		want bool
	}{
		{text: `"value"`, want: true},
		{text: "1", want: true},
		{text: "null", want: true},
		// Without scope info, identifier `undefined` may be shadowed.
		{text: "undefined", want: false},
		{text: "void 0", want: true},
		{text: "1n", want: false},
		{text: "{}", want: false},
		{text: "value", want: false},
	} {
		node := findTestNode(t, sourceFile, test.text)
		if got := IsStaticPrimitiveArgument(evaluator, node); got != test.want {
			t.Fatalf("IsStaticPrimitiveArgument(%q) = %v, want %v", test.text, got, test.want)
		}
	}

	if IsStaticPrimitiveArgument(evaluator, nil) {
		t.Fatal("nil expression must not be treated as a static primitive")
	}
	if IsStaticPrimitiveArgument(nil, findTestNode(t, sourceFile, "1")) {
		t.Fatal("nil evaluator must not treat an expression as a static primitive")
	}

	// With a scoped evaluator, unshadowed `undefined` and const nullish aliases
	// evaluate to primitives, while shadowed `undefined`, BigInt, and Symbol do not.
	for _, tc := range []struct {
		name string
		code string
		want bool
	}{
		{name: "global-undefined", code: "consume(undefined);", want: true},
		{name: "parenthesized-undefined", code: "consume((undefined));", want: true},
		{name: "const-undefined", code: "const u = undefined; consume(u);", want: true},
		{name: "const-null", code: "const n = null; consume(n);", want: true},
		{name: "const-void", code: "const v = void 0; consume(v);", want: true},
		{name: "conditional-undefined", code: "consume(true ? undefined : 1);", want: true},
		{name: "shadowed-undefined", code: "function f(undefined) { consume(undefined); }", want: false},
		{name: "bigint-literal", code: "consume(1n);", want: false},
		{name: "symbol-call", code: "consume(Symbol.iterator);", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testRule := rule.Rule{
				Name: "test/static-primitive",
				Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
					scoped := staticeval.NewStaticStringEvaluatorWithReferenceResolver(ctx.TypeChecker, ctx.SourceFile, ctx.Refs)
					scoped.GlobalAccess = ctx.Globals.Access
					seen := false
					return rule.RuleListeners{
						ast.KindCallExpression: func(node *ast.Node) {
							callee := node.Expression()
							if !ast.IsIdentifier(callee) || callee.Text() != "consume" || len(node.Arguments()) != 1 {
								return
							}
							seen = true
							if got := IsStaticPrimitiveArgument(scoped, node.Arguments()[0]); got != tc.want {
								ctx.ReportNode(node, rule.RuleMessage{Id: "mismatch", Description: "IsStaticPrimitiveArgument mismatch"})
							}
						},
						rule.ListenerOnExit(ast.KindEndOfFile): func(node *ast.Node) {
							if !seen {
								ctx.ReportNode(node, rule.RuleMessage{Id: "missing", Description: "Missing consume call"})
							}
						},
					}
				},
			}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
				[]rule_tester.ValidTestCase{{Code: tc.code, FileName: "case.js"}}, nil)
		})
	}
}

func TestIsNodeValueNotFunction(t *testing.T) {
	if IsNodeValueNotFunction(nil) {
		t.Fatal("nil node must not be classified as non-function")
	}

	tsSource := parseTestSource(`
consume((123));
consume((("abc")));
consume((null));
consume((undefined));
consume((getPredicate()));
consume((cb.bind(thisArg)));
consume((fn));
consume(('a' as any));
consume((!flag));
consume((typeof x));
consume((void 0));
`)
	for _, test := range []struct {
		call string
		want bool
	}{
		{call: `consume((123))`, want: true},
		{call: `consume((("abc")))`, want: true},
		{call: `consume((null))`, want: true},
		{call: `consume((undefined))`, want: true},
		{call: `consume((getPredicate()))`, want: true},
		{call: `consume((cb.bind(thisArg)))`, want: false},
		{call: `consume((fn))`, want: false},
		// TSAsExpression stays unknown (matching ESTree / upstream).
		{call: `consume(('a' as any))`, want: false},
		{call: `consume((!flag))`, want: true},
		{call: `consume((typeof x))`, want: true},
		{call: `consume((void 0))`, want: true},
	} {
		call := findTestCall(t, tsSource, test.call)
		if got := IsNodeValueNotFunction(call.Arguments()[0]); got != test.want {
			t.Fatalf("IsNodeValueNotFunction(%s) = %v, want %v", test.call, got, test.want)
		}
	}

	jsSource := parseTestJavaScript(`
consume(/** @type {any} */ (123));
consume(/** @type {any} */ (fn));
`)
	for _, test := range []struct {
		call string
		want bool
	}{
		{call: `consume(/** @type {any} */ (123))`, want: true},
		{call: `consume(/** @type {any} */ (fn))`, want: false},
	} {
		call := findTestCall(t, jsSource, test.call)
		if got := IsNodeValueNotFunction(call.Arguments()[0]); got != test.want {
			t.Fatalf("IsNodeValueNotFunction(%s) = %v, want %v", test.call, got, test.want)
		}
	}
}

func TestPlainParameterIdentifierAndIsSameIdentifier(t *testing.T) {
	sourceFile := parseTestSource(`
array.flatMap((value?: unknown) => ((value)));
array.flatMap((value = []) => value);
array.flatMap((...values) => values);
array.flatMap(([value]) => value);
array.flatMap((asserted: unknown) => asserted!);
`)

	typedArrow := findTestNode(t, sourceFile, "(value?: unknown) => ((value))")
	typedParameter := typedArrow.Parameters()[0]
	identifier := PlainParameterIdentifier(typedParameter)
	if identifier == nil || identifier.Text() != "value" {
		t.Fatal("typed optional parameter should expose its identifier")
	}
	if !IsSameIdentifier(identifier, typedArrow.Body()) {
		t.Fatal("parenthesized body identifier should match the parameter")
	}

	for _, parameterText := range []string{"value = []", "...values", "[value]"} {
		parameter := findTestNode(t, sourceFile, parameterText)
		if got := PlainParameterIdentifier(parameter); got != nil {
			t.Fatalf("PlainParameterIdentifier(%q) = %q, want nil",
				parameterText, got.Text())
		}
	}

	assertedArrow := findTestNode(t, sourceFile, "(asserted: unknown) => asserted!")
	if IsSameIdentifier(
		PlainParameterIdentifier(assertedArrow.Parameters()[0]),
		assertedArrow.Body(),
	) {
		t.Fatal("TypeScript assertion wrappers must not be transparent")
	}
}

func TestNodeMatchesPathNestedBoundaries(t *testing.T) {
	tests := []struct {
		text, path string
		want       bool
	}{
		{text: "utils.deep.flat", path: "utils.deep.flat", want: true},
		{text: "utils.deep.flat", path: "utils..deep.flat"},
		{text: "(utils.deep).flat", path: "utils.deep.flat", want: true},
		{text: "utils?.deep.flat", path: "utils.deep.flat"},
		{text: "utils.deep?.flat", path: "utils.deep.flat"},
		{text: `utils["deep"].flat`, path: "utils.deep.flat"},
		{text: "(utils)", path: "\uFEFF utils\u00A0", want: true},
		{text: "utils", path: "utils.deep"},
		{text: "utils", path: ""},
		{text: "utils.deep", path: "utils"},
		{text: "utils()", path: "utils"},
		{text: "utils()", path: "utils.deep"},
		{text: "utils as unknown", path: "utils"},
		{text: "this", path: "this", want: true},
		{text: "this", path: "this.deep"},
		{text: "super", path: "super", want: true},
		{text: "super", path: "super.deep"},
		{text: "import.meta", path: "import.meta", want: true},
		{text: "import.meta", path: "import"},
		{text: "import.meta.last", path: "import.meta.last", want: true},
	}
	for _, test := range tests {
		sourceFile := parseTestSource(test.text + ";")
		if test.text == "super" {
			sourceFile = parseTestSource("class A extends B { method() { super.call(); } }")
		}
		node := findTestNode(t, sourceFile, test.text)
		if got := NodeMatchesPath(node, test.path); got != test.want {
			t.Fatalf("NodeMatchesPath(%q, %q) = %v, want %v", test.text, test.path, got, test.want)
		}
	}
}

func TestJSDocWrappersAreTransparentInMemberPaths(t *testing.T) {
	sourceFile := parseTestJavaScript(`
(/** @type {any} */ utils).deep.flat(value);
(/** @type {typeof Array} */ Array).prototype.concat.apply([], value);
`)

	flattenCall := findTestCall(
		t,
		sourceFile,
		`(/** @type {any} */ utils).deep.flat(value)`,
	)
	if !NodeMatchesPath(flattenCall.AsCallExpression().Expression, "utils.deep.flat") {
		t.Fatal("JSDoc wrapper in a configured-function path should be transparent")
	}

	applyCall := findTestCall(
		t,
		sourceFile,
		`(/** @type {typeof Array} */ Array).prototype.concat.apply([], value)`,
	)
	twoArguments := 2
	matched, ok := MatchDotMethodCall(applyCall, DotMethodCallOptions{
		Method:          "apply",
		ArgumentsLength: &twoArguments,
	})
	if !ok || !IsArrayPrototypeProperty(matched.Object, "concat") {
		t.Fatal("JSDoc wrapper in Array.prototype.concat should be transparent")
	}
}

func TestShouldAddParenthesesToMemberExpressionObject(t *testing.T) {
	tests := []struct {
		name string
		code string
		want bool
	}{
		{name: "identifier", code: "consume(value)", want: false},
		{name: "call", code: "consume(getValue())", want: false},
		{name: "dynamic import", code: "consume(import('value'))", want: true},
		{name: "function expression", code: "consume(function(){})", want: false},
		{name: "new with arguments", code: "consume(new Value())", want: false},
		{name: "new without arguments", code: "consume(new Value)", want: true},
		{name: "decimal integer", code: "consume(1)", want: true},
		{name: "decimal fraction", code: "consume(1.5)", want: false},
		{name: "hex integer", code: "consume(0x1)", want: false},
		{name: "object", code: "consume({value: 1})", want: true},
		{name: "class", code: "consume(class {})", want: true},
		{name: "arrow", code: "consume(value => value)", want: true},
		{name: "conditional", code: "consume(flag ? left : right)", want: true},
		{name: "update", code: "consume(++value)", want: true},
		{name: "string", code: `consume("value")`, want: false},
		{name: "regular expression", code: "consume(/value/)", want: false},
		{name: "bigint", code: "consume(1n)", want: false},
		{name: "template", code: "consume(`value`)", want: false},
		{name: "boolean", code: "consume(true)", want: false},
		{name: "null", code: "consume(null)", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseTestSource(test.code)
			call := findTestCall(t, sourceFile, test.code)
			if !ast.IsCallExpression(call) || len(call.Arguments()) != 1 {
				t.Fatalf("%q is not a one-argument call", test.code)
			}
			if got := ShouldAddParenthesesToMemberExpressionObject(
				sourceFile,
				call.Arguments()[0],
			); got != test.want {
				t.Fatalf("ShouldAddParenthesesToMemberExpressionObject(%q) = %v, want %v",
					test.code, got, test.want)
			}
		})
	}
	for _, test := range []struct {
		code string
		call string
		want bool
	}{
		{`target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, true},
		{`!target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, false},
		{`const f = () => target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, true},
		{`if (target({pattern: /x/}.pattern)) {}`, `target({pattern: /x/}.pattern)`, false},
		{`target(function() {});`, `target(function() {})`, true},
		{`target(import("x"));`, `target(import("x"))`, false},
		{`target((value as RegExp)!);`, `target((value as RegExp)!)`, false},
	} {
		t.Run(test.code, func(t *testing.T) {
			source := parseTestSource(test.code)
			call := findTestCall(t, source, test.call)
			if got := ShouldAddParenthesesToMemberExpressionObjectAt(source, utils.ESTreeRuntimeExpression(call.Arguments()[0]), call.Expression()); got != test.want {
				t.Fatalf("parentheses at replacement position = %v, want %v", got, test.want)
			}
		})
	}
}

func TestSpaceAroundKeywordFixesUsesESTreeTokenClasses(t *testing.T) {
	tests := []struct {
		name       string
		code       string
		target     string
		javascript bool
		wantFixes  int
		wantOutput string
	}{
		{
			name:       "TypeScript as after",
			code:       "const result = consume(value)as unknown;",
			target:     "consume(value)",
			wantFixes:  1,
			wantOutput: "const result = consume(value) as unknown;",
		},
		{
			name:       "TypeScript satisfies after",
			code:       "const result = consume(value)satisfies unknown;",
			target:     "consume(value)",
			wantFixes:  1,
			wantOutput: "const result = consume(value) satisfies unknown;",
		},
		{
			name:       "ECMAScript keyword after",
			code:       "const result = consume(value)instanceof Array;",
			target:     "consume(value)",
			wantFixes:  1,
			wantOutput: "const result = consume(value) instanceof Array;",
		},
		{
			name:       "contextual of before",
			code:       "for (const item of[].concat(value)) {}",
			target:     "[].concat(value)",
			wantFixes:  1,
			wantOutput: "for (const item of [].concat(value)) {}",
		},
		{
			name:       "contextual await before",
			code:       "async function consume() { await[].concat(value); }",
			target:     "[].concat(value)",
			wantFixes:  1,
			wantOutput: "async function consume() { await [].concat(value); }",
		},
		{
			name:       "JSDoc type cast inside parentheses",
			code:       "function clock(){return(/** @type {number} */ (consume(value)));}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  1,
			wantOutput: "function clock(){return (/** @type {number} */ (consume(value)));}",
		},
		{
			name:       "JSDoc type cast between keywords",
			code:       "function clock(){return(/** @type {number} */ (consume(value)))in {};}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  2,
			wantOutput: "function clock(){return (/** @type {number} */ (consume(value))) in {};}",
		},
		{
			name:       "JSDoc satisfies cast inside parentheses",
			code:       "function clock(){return(/** @satisfies {number} */ (consume(value)));}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  1,
			wantOutput: "function clock(){return (/** @satisfies {number} */ (consume(value)));}",
		},
		{
			name:       "nested JSDoc casts",
			code:       "function clock(){return(/** @type {number} */ (/** @satisfies {number} */ (consume(value))));}",
			target:     "consume(value)",
			javascript: true,
			wantFixes:  1,
			wantOutput: "function clock(){return (/** @type {number} */ (/** @satisfies {number} */ (consume(value))));}",
		},
		{
			name:       "existing JSDoc keyword spacing",
			code:       "function clock(){return (/** @type {number} */ (consume(value))) in {};}",
			target:     "consume(value)",
			javascript: true,
		},
		{
			name:   "authored TypeScript as is a boundary",
			code:   "function clock(){return(consume(value) as number);}",
			target: "consume(value)",
		},
		{
			name:   "authored TypeScript satisfies is a boundary",
			code:   "function clock(){return(consume(value) satisfies number);}",
			target: "consume(value)",
		},
		{
			name:   "authored TypeScript non-null assertion is a boundary",
			code:   "function clock(){return(consume(value)!);}",
			target: "consume(value)",
		},
		{
			name:       "start and end of file boundaries",
			code:       `target()`,
			target:     `target()`,
			wantFixes:  0,
			wantOutput: `target()`,
		},
		{
			name:       "adjacent non-ASCII UTF-8 bytes and punctuation",
			code:       `const x = "🧪"+target()+1;`,
			target:     `target()`,
			wantFixes:  0,
			wantOutput: `const x = "🧪"+target()+1;`,
		},
		{
			name:       "adjacent uppercase identifier is not a keyword",
			code:       `FOO(target())`,
			target:     `target()`,
			wantFixes:  0,
			wantOutput: `FOO(target())`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseTestSource(test.code)
			if test.javascript {
				sourceFile = parseTestJavaScript(test.code)
			}
			node := findTestCall(t, sourceFile, test.target)
			fixes := SpaceAroundKeywordFixes(sourceFile, node)
			if len(fixes) != test.wantFixes {
				t.Fatalf("SpaceAroundKeywordFixes(%q) returned %d fixes, want %d",
					test.code, len(fixes), test.wantFixes)
			}
			for _, fix := range fixes {
				if fix.Text != " " {
					t.Fatalf("SpaceAroundKeywordFixes(%q) inserted %q, want one space",
						test.code, fix.Text)
				}
			}
			output := test.code
			for i := len(fixes) - 1; i >= 0; i-- {
				fix := fixes[i]
				output = output[:fix.Range.Pos()] + fix.Text + output[fix.Range.End():]
			}
			wantOutput := test.wantOutput
			if wantOutput == "" {
				wantOutput = test.code
			}
			if output != wantOutput {
				t.Fatalf("SpaceAroundKeywordFixes(%q) produced %q, want %q", test.code, output, wantOutput)
			}
		})
	}
}

func TestNeedsSemicolonBeforeExpressionBoundary(t *testing.T) {
	for _, test := range []struct {
		previous    string
		replacement string
		want        bool
	}{
		{"const value = function() {}", "(1)", true},
		{"const value = () => {}", "(1)", false},
		{"const value = class {}", "(1)", true},
		{"value = {}", "(1)", true},
		{"value++", "(1)", false},
		{"value--", "(1)", false},
		{"value++", "+1", true},
		{"value--", "-1", true},
		{"function value() {}", "(1)", false},
		{"class Value {}", "(1)", false},
		{"{}", "(1)", false},
	} {
		t.Run(test.previous+"/"+test.replacement, func(t *testing.T) {
			source := parseTestJavaScript(test.previous + "\n1.0.toString()")
			node := findTestNode(t, source, "1.0")
			if got := NeedsSemicolonBefore(source, node, test.replacement); got != test.want {
				t.Fatalf("NeedsSemicolonBefore numeric receiver = %v, want %v", got, test.want)
			}
		})
	}
	for _, code := range []string{
		"if (ready) 1.0.toString()", "while (ready) 1.0.toString()",
		"result = 1.0.toString()", "consume(1.0.toString())", "(1.0).toString()",
	} {
		source := parseTestJavaScript(code)
		if NeedsSemicolonBefore(source, findTestNode(t, source, "1.0"), "(1)") {
			t.Errorf("unexpected statement separator in %q", code)
		}
	}
}

func TestNeedsSemicolonAfterStatement(t *testing.T) {
	for _, test := range []struct {
		code         string
		callWant     bool
		binaryWant   bool
		sameLineWant bool
	}{
		{"value++", false, true, true},
		{"var value = {}", true, true, true},
		{"export default value", true, true, true},
		{"function f() { return", false, false, true},
		{"function f() { throw value", true, true, true},
		{"do {} while (ready)", false, false, true},
		{"while (ready) { break", false, false, true},
		{"while (ready) { continue", false, false, true},
		{"outer: while (ready) { break outer", false, false, true},
		{"debugger", false, false, true},
		{"while (ready) {}", false, false, false},
		{"function f() {}", false, false, false},
		{"value++;", false, false, false},
	} {
		source := parseTestJavaScript(test.code)
		last, ok := utils.TokenBeforePosition(source, len(test.code))
		if !ok {
			t.Fatalf("missing last token in %q", test.code)
		}
		for _, following := range []string{"[0]", "(value)", "`template`"} {
			if got := NeedsSemicolonAfter(source, last, following, false); got != test.callWant {
				t.Errorf("NeedsSemicolonAfter(%q, %q) = %t, want %t", test.code, following, got, test.callWant)
			}
		}
		for _, following := range []string{"/regexp/", "+1", "-1", "<T>value"} {
			if got := NeedsSemicolonAfter(source, last, following, false); got != test.binaryWant {
				t.Errorf("NeedsSemicolonAfter(%q, %q) = %t, want %t", test.code, following, got, test.binaryWant)
			}
		}
		if got := NeedsSemicolonAfter(source, last, "value", true); got != test.sameLineWant {
			t.Errorf("same-line separator after %q = %t, want %t", test.code, got, test.sameLineWant)
		}
		if NeedsSemicolonAfter(source, last, "value", false) {
			t.Errorf("unexpected separator before a new line after %q", test.code)
		}
		for _, following := range []string{"", ";", "}"} {
			for _, sameLine := range []bool{false, true} {
				if NeedsSemicolonAfter(source, last, following, sameLine) {
					t.Errorf("unexpected separator before %q after %q", following, test.code)
				}
			}
		}
	}
}

func TestNeedsSemicolonAfterReplacement(t *testing.T) {
	for _, test := range []struct {
		name string
		code string
		want bool
	}{
		{"postfix update before array", "ids.a = next++\n[...values].forEach(fn)", true},
		{"arrow before call", "ids.fn = () => {}\n(fn)()", true},
		{"arrow before template", "ids.fn = () => {}\n`tag`", true},
		{"arrow before regexp", "ids.fn = () => {}\n/re/.test(s)", true},
		{"arrow before unary plus", "ids.fn = () => {}\n+x", true},
		{"arrow before unary minus", "ids.fn = () => {}\n-x", true},
		{"arrow before leading dot decimal", "ids.fn = () => {}\n.5", true},
		{"arrow before less-than/jsx", "ids.fn = () => {}\n<Widget />", true},
		{"trailing comment before array", "ids.a = next++ // keep\n[...values].forEach(fn)", true},
		{"embedded if body before array", "if (cond) ids.a = next++\n[...values].forEach(fn)", true},
		{"explicit semicolon", "ids.a = next++;\n[...values].forEach(fn)", false},
		{"parenthesized assignment", "(ids.a = next++)\n[...values].forEach(fn)", false},
		{"next line identifier", "ids.a = next++\nconsole.log(1)", false},
		{"next line prefix increment", "ids.a = 1\n++next", false},
		{"next line prefix decrement", "ids.a = 1\n--next", false},
		{"end of block", "{ ids.a = next++ }", false},
		{"end of file", "ids.a = next++", false},
		{"do-while without semicolon", "do ids.a = next++ while (false)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := parseTestSource(test.code)
			var target *ast.Node
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindBinaryExpression && node.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
					target = node
					return true
				}
				return node.ForEachChild(visit)
			}
			source.AsNode().ForEachChild(visit)
			if target == nil {
				t.Fatalf("missing assignment in %q", test.code)
			}
			if got := NeedsSemicolonAfterReplacement(source, target); got != test.want {
				t.Errorf("NeedsSemicolonAfterReplacement(%q) = %t, want %t", test.code, got, test.want)
			}
		})
	}
}

func TestNeedsSemicolonBeforeTypeScriptBoundary(t *testing.T) {
	for _, test := range []struct {
		previous string
		want     bool
	}{
		{"value<string>", true},
		{"value<Array<string>>", true},
		{"value<Map<string, Array<number>>>", true},
		{"new Foo<string>", true},
		{"value!", true},
		{"value!.property!", true},
		{"value<string>;", false},
		{"value!;", false},
		{"type Value = Box<string>", false},
		{"interface Value<T> {}", false},
		{"function value<T>() {}", false},
	} {
		t.Run(test.previous, func(t *testing.T) {
			source := parseTestSource(test.previous + "\n1.0.toString()")
			node := findTestNode(t, source, "1.0")
			for _, replacement := range []string{"(1)", "<number>1"} {
				if got := NeedsSemicolonBefore(source, node, replacement); got != test.want {
					t.Errorf("NeedsSemicolonBefore(%q) = %v, want %v", replacement, got, test.want)
				}
			}
		})
	}
}

func TestIsSameReference(t *testing.T) {
	for _, test := range []struct {
		left, right string
		want        bool
	}{
		{`a["b" + "c"]`, `a.bc`, true},
		{`a[1 + 1]`, `a[2]`, true},
		{`a[key]`, `a[key]`, true},
		{`a[key]`, `a.other`, false},
		{`a.b`, `a["b" as string]`, false},
		{`a?.b`, `(a as Box).b`, true},
		{`a.#b`, `a.#b`, true},
		{`a.#b`, `a.b`, false},
		{`a()`, `a()`, false},
		{`this.a`, `this.a`, true},
		{`a[unknown + "b"]`, `a[unknown + "b"]`, false},
	} {
		t.Run(test.left+"/"+test.right, func(t *testing.T) {
			source := parseTestSource("const left = " + test.left + "; const right = " + test.right + ";")
			left := source.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			right := source.Statements.Nodes[1].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			if got := IsSameReference(left, right); got != test.want {
				t.Fatalf("IsSameReference = %v, want %v", got, test.want)
			}
		})
	}
	if IsSameReference(nil, nil) {
		t.Fatal("nil references must not match")
	}
}

func TestIsSameBoundReference(t *testing.T) {
	for _, test := range []struct {
		name string
		code string
		want bool
	}{
		{
			name: "template and quoted computed key",
			code: "function f(o) { const a = o[`name`]; const b = o['name']; }",
			want: true,
		},
		{
			name: "concatenated computed key and dot property",
			code: "function f(o) { const a = o['a' + 'b']; const b = o.ab; }",
			want: true,
		},
		{
			name: "same dynamic key binding",
			code: "function f(o, k) { const a = o[k]; const b = o[k]; }",
			want: true,
		},
		{
			name: "shadowed dynamic key binding",
			code: "function f(o, k) { const a = o[k]; { const k = 1; const b = o[k]; } }",
			want: false,
		},
		{
			name: "shadowed receiver binding",
			code: "function f(o) { const a = o.name; { const o = {}; const b = o.name; } }",
			want: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRule := rule.Rule{
				Name: "test/is-same-bound-reference",
				Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
					var inits []*ast.Node
					return rule.RuleListeners{
						ast.KindVariableDeclaration: func(n *ast.Node) {
							if n.Name() != nil && (n.Name().Text() == "a" || n.Name().Text() == "b") {
								inits = append(inits, n.AsVariableDeclaration().Initializer)
							}
						},
						rule.ListenerOnExit(ast.KindSourceFile): func(n *ast.Node) {
							if len(inits) != 2 {
								ctx.ReportNode(n, rule.RuleMessage{Id: "count", Description: "expected 2 initializers"})
								return
							}
							if got := IsSameBoundReference(ctx, inits[0], inits[1]); got != test.want {
								ctx.ReportNode(n, rule.RuleMessage{Id: "mismatch", Description: "IsSameBoundReference mismatch"})
							}
						},
					}
				},
			}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule, []rule_tester.ValidTestCase{
				{Code: test.code, FileName: "file.js"},
			}, nil)
		})
	}
}

func TestIsSameComparisonOperand(t *testing.T) {
	for _, test := range []struct {
		left, right string
		want        bool
	}{
		{`a.b`, `a["b" as string]`, true},
		{`a["b" + "c"]`, `(a as Box).bc`, true},
		{`a[key as string]`, `a[key]`, true},
		{`fn<number>`, `fn<string>`, true},
		{`(fn<number>).value`, `fn.value`, true},
		{"`a\\u0062`", `"ab"`, true},
		{"`ab`", `"cd"`, false},
		{`a.#value`, `a["#value"]`, false},
		{`a[key]`, `a[other]`, false},
		{`a[0x2000000000000101]`, `a[+0x2000000000000101]`, true},
		{`a[0x2000000000000101]`, `a[0x2000000000000000]`, false},
		{`get()`, `get()`, false},
	} {
		t.Run(test.left+"/"+test.right, func(t *testing.T) {
			source := parseTestSource("const left = " + test.left + "; const right = " + test.right + ";")
			left := source.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			right := source.Statements.Nodes[1].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0].AsVariableDeclaration().Initializer
			if got := IsSameComparisonOperand(left, right); got != test.want {
				t.Fatalf("IsSameComparisonOperand = %v, want %v", got, test.want)
			}
		})
	}
	if IsSameComparisonOperand(nil, nil) {
		t.Fatal("nil operands must not match")
	}
}

func TestShouldSkipKnownNonArrayReceiverWithOptions(t *testing.T) {
	options := ArrayReceiverOptions{
		CheckArrayProducers:    true,
		CheckInterfaceHeritage: true,
		ReadJSDoc:              true,
	}
	for _, test := range []struct {
		name, code, file string
		wantSkip         bool
	}{
		{"jsdoc-set", "/** @param {Set<number>} x */ function f(x) { check(x); }", "file.js", true},
		{"jsdoc-array", "/** @param {number[]} x */ function f(x) { check(x); }", "file.js", false},
		{"jsdoc-cast-literal", "check(/** @type {Set<number>} */ ('abc'));", "file.js", false},
		{"object-freeze-const-object", "const obj = {}; check(Object.freeze(obj));", "file.js", true},
		{"object-seal-const-object", "const obj = {}; check(Object.seal(obj));", "file.js", true},
		{"object-freeze-proxy", "const xs = Object.freeze(new Proxy([1, 2], {})); check(xs);", "file.js", false},
		{"object-prevent-extensions-const-array", "const arr = [1]; check(Object.preventExtensions(arr));", "file.js", false},
		{"shadowed-object-freeze", "const Object = { freeze: x => [1] }; const obj = {}; check(Object.freeze(obj));", "file.js", false},
		{"interface-array-heritage", "interface CustomArray extends Array<number> {} function f(x: CustomArray) { check(x); }", "file.ts", false},
		{"interface-non-array", "interface Box { with(): void } function f(x: Box) { check(x); }", "file.ts", true},
		{"generic-callable-array", "declare const copy: <T extends { length: number }>(x: T) => T; check(copy([1, 2]));", "file.ts", false},
		{"generic-callable-non-array", "declare const copy: <T extends { length: number }>(x: T) => T; check(copy({ length: 1 }));", "file.ts", true},
		{"jsdoc-overloaded-callable-ts", "/** @type {(() => { length: number }) | (() => string)} */ const make = () => ''; check(make());", "file.ts", true},
		{"ts-arrow-beats-jsdoc", "/** @returns {{ length: number }} */ const get = (): number[] => [1, 2]; check(get());", "file.ts", false},
		{"ts-fn-expr-beats-jsdoc", "/** @returns {{ length: number }} */ const get = function (): number[] { return [1, 2]; }; check(get());", "file.ts", false},
		{"ts-non-array-arrow-beats-jsdoc", "/** @returns {number[]} */ const get = (): { length: number } => ({ length: 1 }); check(get());", "file.ts", true},
		{"ts-alias-beats-jsdoc", "function base(): number[] { return [1, 2]; } /** @returns {{ length: number }} */ const get = base; check(get());", "file.ts", false},
		{"jsdoc-type-on-alias-any", "function load(): any { return {}; } /** @type {() => { length: number }} */ const rows = load; check(rows());", "file.ts", true},
		{"param-default-ts-return", "/** @param {() => { length: number }} get */ function f(get = (): number[] => [1, 2]) { check(get()); }", "file.ts", false},
		{"param-default-ts-assertion", "/** @param {() => { length: number }} get */ function f(get = (() => [1, 2]) as () => number[]) { check(get()); }", "file.ts", false},
		{"param-default-unannotated", "/** @param {() => { length: number }} get */ function f(get = () => [1, 2]) { check(get()); }", "file.ts", true},
		{"param-default-generic-unannotated-return", "/** @param {(source: any) => { filter: Function }} get */ function f(get = <T extends { rows: any }>(x: T) => x.rows) { check(get({ rows: [] })); }", "file.ts", true},
		{"unannotated-alias-skips-target-jsdoc-ts", "/** @returns {{ length: number, with: Function }} */ function load() { return [1, 2]; } const read = load; check(read());", "file.ts", false},
		{"unannotated-alias-skips-target-jsdoc-js", "/** @returns {{ length: number, with: Function }} */ function load() { return [1, 2]; } const read = load; check(read());", "file.js", false},
		{"non-null-callee-skips-jsdoc", "/** @type {() => { length: number, with: Function }} */ let load = [() => [1, 2]].at(0); check(load!());", "file.ts", false},
		{"satisfies-callee-skips-jsdoc", "/** @type {() => { length: number, with: Function }} */ const load = () => [1, 2]; check((load satisfies () => unknown)());", "file.ts", false},
		{"optional-call-skips-jsdoc", "/** @type {() => { length: number, with: Function }} */ let load = [() => [1, 2]].at(0); check(load?.());", "file.ts", false},
		{"ts-as-callable-skips-jsdoc", "function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = load as () => number[]; check(read());", "file.ts", false},
		{"ts-angle-assertion-skips-jsdoc", "function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = <() => number[]>load; check(read());", "file.ts", false},
		{"ts-as-any-skips-jsdoc", "function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = load as any; check(read());", "file.ts", false},
		{"ts-as-value-skips-jsdoc", "/** @type {{ length: number, with: Function }} */ const xs = [1, 2] as number[]; check(xs);", "file.ts", false},
		{"jsdoc-template-object", "/** @template T\n * @param {T} item\n * @returns {{ length: number, with: (index: number, value: T) => T }}\n */ function makeBox(item) { return { length: 1, with(index, value) { return index < 0 ? item : value; } }; } check(makeBox(1));", "file.js", true},
		{"jsdoc-template-arrow-object", "/** @template T\n * @param {T} item\n * @returns {{ length: number, with: (index: number, value: T) => T }}\n */ const makeBox = item => ({ length: 1, with(index, value) { return index < 0 ? item : value; } }); check(makeBox(1));", "file.js", true},
		{"jsdoc-template-array", "/** @template T\n * @param {T} item\n * @returns {T[]}\n */ function makeArray(item) { return [item]; } check(makeArray(1));", "file.js", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRule := rule.Rule{
				Name: "test/skip-known-non-array-options",
				Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
					return rule.RuleListeners{
						ast.KindCallExpression: func(node *ast.Node) {
							if !ast.IsIdentifier(node.Expression()) || node.Expression().Text() != "check" || len(node.Arguments()) != 1 {
								return
							}
							if got := ShouldSkipKnownNonArrayReceiverWithOptions(ctx, node.Arguments()[0], options); got != test.wantSkip {
								ctx.ReportNode(node, rule.RuleMessage{Id: "mismatch", Description: "receiver skip mismatch"})
							}
						},
					}
				},
			}
			rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
				[]rule_tester.ValidTestCase{{Code: test.code, FileName: test.file}}, nil)
		})
	}

	// Nil receiver and nil SourceFile must not panic.
	if ShouldSkipKnownNonArrayReceiverWithOptions(rule.RuleContext{}, nil, options) {
		t.Fatal("nil receiver should not be skipped")
	}
	source := parseTestJavaScript("((() => {})()).with(-1, 0);")
	call := source.Statements.Nodes[0].AsExpressionStatement().Expression.AsCallExpression()
	receiver := call.Expression.AsPropertyAccessExpression().Expression
	if ShouldSkipKnownNonArrayReceiverWithOptions(rule.RuleContext{}, receiver, options) {
		t.Fatal("IIFE receiver with nil SourceFile should not be skipped")
	}
}

func TestHasGlobalObjectPropertyWriteCachesNegativeScan(t *testing.T) {
	t.Run("caches empty result when no global object names appear", func(t *testing.T) {
		var ran int
		testRule := rule.Rule{
			Name: "test/global-object-write-cache",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				calls := 0
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						calls++
						if hasGlobalObjectPropertyWrite(ctx, "Infinity", node.Pos(), true) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "unexpected", Description: "unexpected global property write"})
						}
						// Verify the negative scan was stored in the per-file cache so
						// subsequent slice/splice calls hit the cache instead of rescanning.
						rebuilt := false
						cached := rule.CachedByFile(ctx, unnecessaryLengthGlobalObjectWritesKey{hasTypeChecker: ctx.TypeChecker != nil}, func() globalObjectPropertyWrites {
							rebuilt = true
							return globalObjectPropertyWrites{hasUnresolved: true}
						})
						if rebuilt {
							ctx.ReportNode(node, rule.RuleMessage{Id: "cache-miss", Description: "negative global-object scan was not cached"})
						}
						if cached.hasUnresolved || len(cached.byName) != 0 {
							ctx.ReportNode(node, rule.RuleMessage{Id: "non-empty-cache", Description: "cached global-object writes were not empty"})
						}
					},
					ast.KindEndOfFile: func(node *ast.Node) {
						ran = calls
						if calls != 2 {
							ctx.ReportNode(node, rule.RuleMessage{Id: "call-count", Description: "expected 2 call expressions"})
						}
					},
				}
			},
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{{Code: `[0, 1].slice(0, Infinity); [2, 3].slice(0, Infinity);`, FileName: "no-global.js"}}, nil)
		t.Cleanup(func() {
			if ran != 2 {
				t.Fatalf("expected 2 call expressions, saw %d", ran)
			}
		})
	})

	t.Run("detects escaped global object write", func(t *testing.T) {
		var ran int
		testRule := rule.Rule{
			Name: "test/global-object-write-escaped",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				calls := 0
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						calls++
						if !hasGlobalObjectPropertyWrite(ctx, "Infinity", node.Pos(), true) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "missed", Description: "expected escaped globalThis.Infinity write to be detected"})
						}
					},
					ast.KindEndOfFile: func(node *ast.Node) {
						ran = calls
						if calls != 1 {
							ctx.ReportNode(node, rule.RuleMessage{Id: "call-count", Description: "expected 1 call expression"})
						}
					},
				}
			},
		}
		// cspell:ignore fbal
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{{Code: `gl\u006fbalThis.Infinity = 1; [0, 1, 2].slice(0, Infinity);`, FileName: "escaped-global.js"}}, nil)
		t.Cleanup(func() {
			if ran != 1 {
				t.Fatalf("expected 1 call expression, saw %d", ran)
			}
		})
	})
}

func TestUnicornUtilNilRefsSafety(t *testing.T) {
	t.Parallel()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/nil-refs.ts",
		PathKey:  "/nil-refs.ts",
	}, `
const b: boolean = true;
const fn = (): boolean => true;
const arr = [1, 2];
function* gen() { yield 1; }
const it = gen();
const big: bigint = 1n;
check(b, fn(), arr, it, big, BigInt(1));
`, core.ScriptKindTS)

	ctx := rule.RuleContext{SourceFile: sf}
	var call *ast.Node
	utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		if call == nil && node.Kind == ast.KindCallExpression &&
			node.Expression().Kind == ast.KindIdentifier && node.Expression().Text() == "check" {
			call = node
			return false
		}
		return true
	})
	if call == nil {
		t.Fatal("check(...) call not found")
	}
	args := call.Arguments()
	analyzer := NewBooleanAnalyzer(&ctx)
	for _, arg := range args {
		_ = analyzer.IsExpression(arg)
		_ = IsIteratorExpression(&ctx, arg)
		_ = MayContainIteratorType(&ctx, arg)
		_ = IsBigInt(&ctx, nil, arg)
		_ = IsBigInt(nil, nil, arg)
	}
}

func TestUnicornUtilDiamondDAGLinearTime(t *testing.T) {
	const depth = 35

	buildTypeDiamond := func(base, expr string) string {
		var sb strings.Builder
		fmt.Fprintf(&sb, "type T0 = %s;\n", base)
		for i := 1; i <= depth; i++ {
			fmt.Fprintf(&sb, "type T%d = T%d | T%d;\n", i, i-1, i-1)
		}
		sb.WriteString(expr)
		return sb.String()
	}

	t.Run("boolean_source type and callable and builtin diamonds", func(t *testing.T) {
		var ran atomic.Int64
		testRule := rule.Rule{
			Name: "test/boolean-diamond",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				analyzer := NewBooleanAnalyzer(&ctx)
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						if !ast.IsIdentifier(node.Expression()) || node.Expression().Text() != "check" {
							return
						}
						ran.Add(1)
						if !analyzer.IsExpression(node.Arguments()[0]) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "expected-bool", Description: "expected expression to be proven boolean"})
						}
					},
				}
			},
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{
				{Code: buildTypeDiamond("boolean", fmt.Sprintf("declare const x: T%d; check(x);", depth)), FileName: "bool-type.ts"},
				{Code: buildTypeDiamond("() => boolean", fmt.Sprintf("declare const f: T%d; check(f());", depth)), FileName: "bool-callable.ts"},
				{Code: buildTypeDiamond("Set<number>", fmt.Sprintf("declare const s: T%d; check(s.has(1));", depth)), FileName: "bool-builtin.ts"},
			}, nil)
		t.Cleanup(func() {
			if got := ran.Load(); got < 3 {
				t.Fatalf("expected at least 3 checks, ran %d", got)
			}
		})
	})

	t.Run("iterator and iterator_type const diamonds", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("declare const cond: boolean;\nfunction* gen() { yield 1; }\nconst g0 = gen();\n")
		for i := 1; i <= depth; i++ {
			fmt.Fprintf(&sb, "const g%d = cond ? g%d : g%d;\n", i, i-1, i-1)
		}
		fmt.Fprintf(&sb, "check(g%d);\n", depth)

		var ran atomic.Int64
		testRule := rule.Rule{
			Name: "test/iterator-diamond",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						if !ast.IsIdentifier(node.Expression()) || node.Expression().Text() != "check" {
							return
						}
						ran.Add(1)
						arg := node.Arguments()[0]
						if !IsIteratorExpression(&ctx, arg) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "expected-iter", Description: "expected iterator expression"})
						}
						if !MayContainIteratorType(&ctx, arg) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "expected-iter-type", Description: "expected iterator type"})
						}
					},
				}
			},
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{{Code: sb.String(), FileName: "iter-diamond.ts"}}, nil)
		t.Cleanup(func() {
			if got := ran.Load(); got < 1 {
				t.Fatalf("expected at least 1 check, ran %d", got)
			}
		})
	})

	t.Run("bigint type, generic, const diamonds and cycle", func(t *testing.T) {
		var genericSB strings.Builder
		genericSB.WriteString("type Dup<T> = T | T;\ntype G0 = bigint;\n")
		for i := 1; i <= depth; i++ {
			fmt.Fprintf(&genericSB, "type G%d = Dup<G%d>;\n", i, i-1)
		}
		fmt.Fprintf(&genericSB, "declare const y: G%d; check(y);\n", depth)

		var constSB strings.Builder
		constSB.WriteString("declare const cond: boolean;\nconst c0 = 1n;\n")
		for i := 1; i <= depth; i++ {
			fmt.Fprintf(&constSB, "const c%d = cond ? c%d : c%d;\n", i, i-1, i-1)
		}
		fmt.Fprintf(&constSB, "check(c%d);\n", depth)

		var ran atomic.Int64
		testRule := rule.Rule{
			Name: "test/bigint-diamond",
			Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
				evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(ctx.TypeChecker, ctx.SourceFile, ctx.Refs)
				evaluator.GlobalAccess = ctx.Globals.Access
				return rule.RuleListeners{
					ast.KindCallExpression: func(node *ast.Node) {
						if !ast.IsIdentifier(node.Expression()) || node.Expression().Text() != "check" {
							return
						}
						ran.Add(1)
						if !IsBigInt(&ctx, evaluator, node.Arguments()[0]) {
							ctx.ReportNode(node, rule.RuleMessage{Id: "expected-bigint", Description: "expected bigint expression"})
						}
					},
				}
			},
		}
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &testRule,
			[]rule_tester.ValidTestCase{
				{Code: buildTypeDiamond("bigint", fmt.Sprintf("declare const x: T%d; check(x);", depth)), FileName: "bigint-type.ts"},
				{Code: genericSB.String(), FileName: "bigint-generic.ts"},
				{Code: constSB.String(), FileName: "bigint-const.ts"},
				{Code: "type Loop = Loop | bigint; declare const z: Loop; check(z);", FileName: "bigint-cycle.ts"},
			}, nil)
		t.Cleanup(func() {
			if got := ran.Load(); got < 4 {
				t.Fatalf("expected at least 4 checks, ran %d", got)
			}
		})
	})
}
