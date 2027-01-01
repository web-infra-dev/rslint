package valid_expect_in_promise

// cspell:ignore atch finall

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
)

func TestResolveFunctionCachesPositiveAndNegativeSymbols(t *testing.T) {
	code := `
function check(x: number) { expect(x).toBe(1); }
type check = (x: number) => void;
let mutableHandler = (x: number) => { expect(x).toBe(1); };
mutableHandler = () => {};
load().then(check);
load().then(check);
load().then(mutableHandler);
load().then(mutableHandler);
`
	sourceFile := parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: "/resolve-cache.test.ts",
			PathKey:  "/resolve-cache.test.ts",
		},
		code,
		core.ScriptKindTS,
	)
	binder.BindSourceFile(sourceFile)
	refs := ruleruntime.NewRefStore(sourceFile, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{})

	a := &analyzer{
		ctx: rule.RuleContext{
			SourceFile: sourceFile,
			Refs:       refs,
		},
		resolvedFunctions: map[*ast.Symbol]*ast.Node{},
	}

	var checkIds, mutableIds []*ast.Node
	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			call := node.AsCallExpression()
			if call.Arguments != nil && len(call.Arguments.Nodes) == 1 {
				arg := call.Arguments.Nodes[0]
				if arg.Kind == ast.KindIdentifier {
					switch arg.AsIdentifier().Text {
					case "check":
						checkIds = append(checkIds, arg)
					case "mutableHandler":
						mutableIds = append(mutableIds, arg)
					}
				}
			}
		}
		return node.ForEachChild(walk)
	}
	sourceFile.AsNode().ForEachChild(walk)

	if len(checkIds) != 2 || len(mutableIds) != 2 {
		t.Fatalf("expected 2 check and 2 mutableHandler refs, got %d and %d", len(checkIds), len(mutableIds))
	}

	firstCheck := a.resolveFunction(checkIds[0])
	if firstCheck == nil || firstCheck.Kind != ast.KindFunctionDeclaration {
		t.Fatalf("expected FunctionDeclaration for check, got %v", firstCheck)
	}
	if secondCheck := a.resolveFunction(checkIds[1]); secondCheck != firstCheck {
		t.Fatalf("expected cached FunctionDeclaration on second lookup, got %v", secondCheck)
	}
	if got := a.resolveFunction(mutableIds[0]); got != nil {
		t.Fatalf("expected nil for mutableHandler, got %v", got)
	}
	if got := a.resolveFunction(mutableIds[1]); got != nil {
		t.Fatalf("expected cached nil for mutableHandler, got %v", got)
	}

	checkSym := refs.Resolve(checkIds[0])
	mutableSym := refs.Resolve(mutableIds[0])
	if resolved, cached := a.resolvedFunctions[checkSym]; !cached || resolved != firstCheck {
		t.Fatalf("expected positive cache entry for checkSym, got cached=%t resolved=%v", cached, resolved)
	}
	if resolved, cached := a.resolvedFunctions[mutableSym]; !cached || resolved != nil {
		t.Fatalf("expected negative cache entry for mutableSym, got cached=%t resolved=%v", cached, resolved)
	}
}

func TestSourceMayContainPromiseChain(t *testing.T) {
	testCases := []struct {
		source string
		want   bool
	}{
		{source: `test("case", () => expect(value).toBe(1))`, want: false},
		{source: `promise.then(value => expect(value).toBe(1))`, want: true},
		{source: `promise.catch(error => expect(error).toBeDefined())`, want: true},
		{source: "promise. // returns { ok: boolean }\n  catch(error => expect(error).toBeDefined())", want: true},
		{source: "promise. // }\n  finally(() => expect(cleanup).toHaveBeenCalled())", want: true},
		{source: "promise?. // }\n  catch(error => expect(error).toBeDefined())", want: true},
		{source: `promise.finally(() => expect(cleanup).toHaveBeenCalled())`, want: true},
		{source: `promise["then"](value => expect(value).toBe(1))`, want: true},
		{source: "promise[`finally`](() => expect(cleanup).toHaveBeenCalled())", want: true},
		{source: `promise["\x74hen"](value => expect(value).toBe(1))`, want: true},
		{source: `promise["\x63atch"](error => expect(error).toBeDefined())`, want: true},
		{source: `promise["finall\u0079"](() => expect(cleanup).toHaveBeenCalled())`, want: true},
		// A key behind parentheses is the one chain the identifier table cannot
		// answer, because the parser interns only a key that is a literal itself.
		{source: `promise[("then")](value => expect(value).toBe(1))`, want: true},
		{source: `promise[ /* c */ ("finally") ](() => expect(cleanup).toHaveBeenCalled())`, want: true},
		{source: "promise[\uFEFF(\"then\")](value => expect(value).toBe(1))", want: true},
		{source: "promise[// c\u2028(\"catch\")](error => expect(error).toBeDefined())", want: true},
		{source: `promise[("\x74hen")](value => expect(value).toBe(1))`, want: true},
		{source: `const text = "then"`, want: false},
		{source: `const catchError = () => {}`, want: false},
		{source: `const text = "\x74hen"`, want: false},
		{source: `promise.then()`, want: false},
		{source: `promise.catch(onRejected, extra)`, want: false},
		// The `catch` of a try/catch is a keyword token, so it never reaches the
		// identifier table and must not open the walk.
		{source: `test("case", () => { try { run() } catch (error) { fail(error) } })`, want: false},
		// A backslash alone is not a bracket access; only an escaped bracket key
		// needs the walk.
		{source: `test("case", () => expect(text).toMatch(/\d+/))`, want: false},
		{source: `test("case", () => expect(text).toBe("a\tb"))`, want: false},
		// A bracket access keyed by an unrelated literal stays out.
		{source: `test("case", () => expect(map["other"]).toBe(1))`, want: false},
		// A bracket paired with a member name the file only spells in text stays
		// out without a walk, because no bracket opens on a parenthesis.
		{source: `test("case", () => expect(map["other"]).toBe("then"))`, want: false},
		// A parenthesized bracket key that is not a chain costs one walk and
		// still stays out.
		{source: `test("case", () => expect(rows[(index + 1)]).toBe("then"))`, want: false},
		{source: `test("case", () => expect(rows[(index + 1)]).toBe(1))`, want: false},
	}

	for _, testCase := range testCases {
		sourceFile := parser.ParseSourceFile(
			ast.SourceFileParseOptions{
				FileName: "/source.test.ts",
				PathKey:  "/source.test.ts",
			},
			testCase.source,
			core.ScriptKindTS,
		)
		if got := sourceMayContainPromiseChain(rule.RuleContext{SourceFile: sourceFile}); got != testCase.want {
			t.Errorf(
				"cold sourceMayContainPromiseChain(%q) = %t, want %t",
				testCase.source,
				got,
				testCase.want,
			)
		}
		warmCtx := (rule.RuleContext{SourceFile: sourceFile}).WithFileCache(rule.NewFileCache())
		_ = internalUtils.SourceTextIndexFor(warmCtx)
		if got := sourceMayContainPromiseChain(warmCtx); got != testCase.want {
			t.Errorf(
				"warm sourceMayContainPromiseChain(%q) = %t, want %t",
				testCase.source,
				got,
				testCase.want,
			)
		}
	}
}

func TestSourceMayContainPromiseChainKeepsUnknownSourceFile(t *testing.T) {
	if !sourceMayContainPromiseChain(rule.RuleContext{}) {
		t.Error("nil source file must conservatively keep the rule enabled")
	}
}

func TestSourceMayContainPromiseChain_TryCatchDoesNotAllocateOrWalk(t *testing.T) {
	code := `test("case", () => { try { run("hello\nworld"); expect(text).toMatch(/\d+/); } catch (error) { fail(error); } finally { cleanup(); } })`
	cold := [2]*ast.SourceFile{
		parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/cold0.test.ts", PathKey: "/cold0.test.ts"}, code, core.ScriptKindTS),
		parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/cold1.test.ts", PathKey: "/cold1.test.ts"}, code, core.ScriptKindTS),
	}
	idx := 0
	var got bool
	allocs := testing.AllocsPerRun(1, func() {
		got = sourceMayContainPromiseChain(rule.RuleContext{SourceFile: cold[idx]})
		idx++
	})
	if got {
		t.Fatal("try/catch/finally keywords must not be treated as a promise chain")
	}
	if allocs != 0 {
		t.Fatalf("cold sourceMayContainPromiseChain allocated %.0f times on try/catch/finally file", allocs)
	}
	warmCtx := (rule.RuleContext{SourceFile: cold[0]}).WithFileCache(rule.NewFileCache())
	_ = internalUtils.SourceTextIndexFor(warmCtx)
	warmAllocs := testing.AllocsPerRun(10, func() {
		if sourceMayContainPromiseChain(warmCtx) {
			t.Fatal("warm try/catch/finally must not be treated as a promise chain")
		}
	})
	if warmAllocs != 0 {
		t.Fatalf("warm sourceMayContainPromiseChain allocated %.0f times on try/catch/finally file", warmAllocs)
	}
	if hasPromiseMemberVerbatim(code, "catch", true) || hasPromiseMemberVerbatim(code, "finally", true) {
		t.Fatal("try/catch/finally keywords must not open the AST walk")
	}
	allman := "try {\n  run();\n}\ncatch (error) {\n  fail(error);\n}\nfinally {\n  cleanup();\n}\n"
	if hasPromiseMemberVerbatim(allman, "catch", true) || hasPromiseMemberVerbatim(allman, "finally", true) {
		t.Fatal("Allman-style try/catch/finally keywords must not open the AST walk")
	}
	for _, commentBrace := range []string{
		"promise. // returns { ok: boolean }\n  catch(fn)",
		"promise. <!-- }\n  catch(fn)",
		"promise.\n--> }\n  catch(fn)",
		"#!/usr/bin/env node }\ncatch(fn)",
	} {
		if !hasPromiseMemberVerbatim(commentBrace, "catch", true) {
			t.Fatalf("comment ending in '}' must not hide promise member in %q", commentBrace)
		}
	}
}

func BenchmarkSourceMayContainPromiseChain(b *testing.B) {
	var plainSB strings.Builder
	for i := range 100 {
		fmt.Fprintf(&plainSB, `test("case %d", () => {
  const input = "row\t%d\nval";
  const matched = input.match(/\d+/);
  expect(matched?.[0]).toBe("%d");
});
`, i, i, i)
	}

	var tryCatchAllSB strings.Builder
	for i := range 100 {
		fmt.Fprintf(&tryCatchAllSB, `test("case %d", () => {
  try {
    run("row\t%d\nval");
    expect(check(/\d+/)).toBe(true);
  } catch (err) {
    expect(err).toBeInstanceOf(Error);
  } finally {
    cleanup(%d);
  }
});
`, i, i, i)
	}

	var singleTryCatchNoEscSB strings.Builder
	singleTryCatchNoEscSB.WriteString(`test("case 0", () => {
  try { run(); } catch (err) { expect(err).toBeDefined(); }
});
`)
	for i := 1; i < 200; i++ {
		fmt.Fprintf(&singleTryCatchNoEscSB, `test("case %d", () => {
  const input = "row-%d-val";
  expect(input.length).toBe(%d);
});
`, i, i, i)
	}

	var promiseChainSB strings.Builder
	for i := range 100 {
		fmt.Fprintf(&promiseChainSB, `test("case %d", () => {
  const input = "row\t%d\nval";
  expect(input).toBeDefined();
});
`, i, i)
	}
	promiseChainSB.WriteString(`test("async", () => {
  return fetchData().then((v) => expect(v).toBe(1));
});
`)

	cases := []struct {
		name string
		src  string
		want bool
	}{
		{"Plain100", plainSB.String(), false},
		{"TryCatchAll100", tryCatchAllSB.String(), false},
		{"SingleTryCatchNoEscapes200", singleTryCatchNoEscSB.String(), false},
		{"PromiseChainAtEnd100", promiseChainSB.String(), true},
	}

	for _, tc := range cases {
		sf := parser.ParseSourceFile(
			ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath("/" + tc.name + ".test.ts"),
				PathKey:  tspath.PathKey("/" + tc.name + ".test.ts"),
			},
			tc.src,
			core.ScriptKindTS,
		)
		coldCtx := rule.RuleContext{SourceFile: sf}
		warmCtx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
		_ = internalUtils.SourceTextIndexFor(warmCtx)

		b.Run(tc.name+"/Cold", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if got := sourceMayContainPromiseChain(coldCtx); got != tc.want {
					b.Fatalf("got %v want %v", got, tc.want)
				}
			}
		})
		b.Run(tc.name+"/WarmIndex", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if got := sourceMayContainPromiseChain(warmCtx); got != tc.want {
					b.Fatalf("got %v want %v", got, tc.want)
				}
			}
		})
	}
}
