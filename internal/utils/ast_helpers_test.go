package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestResolveContextualParametersTracksEnclosingFunctions(t *testing.T) {
	const code = `const tree = { value: first, child: { value: second } };
	function build() {
		const nested = () => inner;
		const other = () => sibling;
		return outer;
	}`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts", PathKey: "/test.ts",
	}, code, core.ScriptKindTS)
	ctx := rule.RuleContext{}.WithFileCache(rule.NewFileCache())
	// Sibling queries, repeated queries and exits can arrive in a different
	// order from the source, including when multiple rules share the cache.
	for _, name := range []string{"first", "second", "inner", "inner", "sibling", "outer", "inner", "second", "outer", "first"} {
		node := findNodeWithText(t, sf, name)
		if got, want := ResolveContextualParameters(&ctx, node), GetParentFunctionNode(node); got != want {
			t.Fatalf("%s: got enclosing function %p, want %p", name, got, want)
		}
	}
}

func TestResolveEnclosingParametersReusesSharedAncestors(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts", PathKey: "/test.ts",
	}, "const tree = { value: first, child: { value: second } };", core.ScriptKindTS)
	first := findNodeWithText(t, sf, "first")
	second := findNodeWithText(t, sf, "second")
	// The previous path is retained through parent links. Walking top-level
	// properties needs no extra storage, regardless of object nesting.
	if allocs := testing.AllocsPerRun(100, func() {
		var p contextualParameters
		p.moveTo(nil, first.Parent)
		p.moveTo(nil, second.Parent)
	}); allocs != 0 {
		t.Fatalf("top-level lookups allocated %v times", allocs)
	}
}

func TestResolveObjectLiteralContext(t *testing.T) {
	const code = `const plain = {
		child: { value: first },
		typed: { value: second } satisfies Box,
		paren: ({ value: parenthesized }),
		frozen: { value: asserted } as const,
		wrapped: (({ value: inner } as const)!),
		rows: [flag ? { value: leftRow } : { value: rightRow }],
		items: [{ value: typedRow }] satisfies Box[],
		methods: { read(a: number = seed, b: number = a) {} },
		holder: class { field = { value: fieldValue }; },
		after: ({ value: afterField } as const),
		factory: () => { const nested = { value: third }; },
		last: { value: fourth }
	};
	const annotated: Tree = { child: { value: fifth } };
	const { child } = { child: { value: sixth } };
	const frozen = ({ child: { value: seventh } } as const);
	const checked: Tree = ({ child: { value: eighth } } as const);
	class Holder {
		field = { child: { value: ninth } };
		static field = { child: { value: tenth } };
	}
	export default { child: { value: exported } };`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts", PathKey: "/test.ts",
	}, code, core.ScriptKindTS)
	ctx := rule.RuleContext{}.WithFileCache(rule.NewFileCache())
	// Only nested property values need an explicit nil context. Wrappers
	// can preserve it, whereas a satisfies expression supplies its own.
	for _, tc := range []struct {
		name                 string
		untyped, pushContext bool
	}{
		{"first", true, true}, {"second", false, false},
		{"parenthesized", true, true}, {"asserted", true, true}, {"inner", true, true},
		{"leftRow", true, true}, {"rightRow", true, true}, {"typedRow", false, false},
		{"fieldValue", true, false}, {"afterField", true, true},
		{"third", true, false}, {"fourth", true, true},
		{"fifth", false, false}, {"sixth", false, false},
		{"seventh", true, true}, {"eighth", false, false},
		{"ninth", true, true}, {"tenth", false, false},
		{"exported", true, true}, {"first", true, true},
	} {
		literal := findNodeWithText(t, sf, tc.name).Parent.Parent
		untyped, pushContext := ResolveObjectLiteralContext(&ctx, literal)
		if untyped != tc.untyped || pushContext != tc.pushContext {
			t.Errorf("%s: got untyped=%t, pushContext=%t, want %t, %t", tc.name, untyped, pushContext, tc.untyped, tc.pushContext)
		}
	}

	method := findNodeWithText(t, sf, "read").Parent
	for _, param := range method.Parameters() {
		untyped, push := ResolveObjectLiteralContext(&ctx, method)
		if !untyped || !push || contextualParametersFor(&ctx).scope.function != method {
			t.Fatal("a default must use its object's context without leaving the method")
		}
		ResolveContextualParameters(&ctx, param.Initializer())
	}
}

func TestOutermostParenthesizedExpression(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "consume((((value)))); consume(plain);", core.ScriptKindTS)

	value := findNodeWithText(t, sourceFile, "value")
	outer := OutermostParenthesizedExpression(value)
	if got := TrimmedNodeText(sourceFile, outer); got != "(((value)))" {
		t.Fatalf("OutermostParenthesizedExpression(value) = %q, want %q", got, "(((value)))")
	}
	if outer.Parent == nil || !ast.IsCallExpression(outer.Parent) {
		t.Fatal("outermost parentheses should remain the direct call argument")
	}

	plain := findNodeWithText(t, sourceFile, "plain")
	if got := OutermostParenthesizedExpression(plain); got != plain {
		t.Fatal("unparenthesized node should be returned unchanged")
	}
	if got := OutermostParenthesizedExpression(nil); got != nil {
		t.Fatal("nil input should return nil")
	}
}

func TestESTreeCallCallee(t *testing.T) {
	tests := []struct {
		name       string
		code       string
		scriptKind core.ScriptKind
		wantText   string
		wantNil    bool
	}{
		{name: "plain member", code: `P.shape({})`, scriptKind: core.ScriptKindTS, wantText: "P.shape"},
		{name: "optional call", code: `P.shape?.({})`, scriptKind: core.ScriptKindTS, wantText: "P.shape"},
		{name: "optional receiver", code: `P?.shape({})`, scriptKind: core.ScriptKindTS, wantText: "P?.shape"},
		{name: "parenthesized member optional call", code: `(P.shape)?.({})`, scriptKind: core.ScriptKindTS, wantText: "P.shape"},
		{name: "parenthesized optional receiver", code: `(P?.shape)({})`, scriptKind: core.ScriptKindTS, wantNil: true},
		{name: "parenthesized optional receiver and call", code: `(P?.shape)?.({})`, scriptKind: core.ScriptKindTS, wantNil: true},
		{name: "authored TypeScript assertion", code: `(P.shape as any)({})`, scriptKind: core.ScriptKindTS, wantText: "P.shape as any"},
		{name: "JSDoc type member", code: `/** @type {any} */ (P.shape)({})`, scriptKind: core.ScriptKindJS, wantText: "P.shape"},
		{name: "JSDoc type optional receiver", code: `/** @type {any} */ (P?.shape)({})`, scriptKind: core.ScriptKindJS, wantNil: true},
		{name: "bare JSDoc satisfies optional receiver", code: `/** @satisfies {any} */ P?.shape({})`, scriptKind: core.ScriptKindJS, wantText: "P?.shape"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/case.ts",
				PathKey:  "/case.ts",
			}, test.code, test.scriptKind)
			var call *ast.Node
			VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
				if call == nil && node.Kind == ast.KindCallExpression {
					call = node
				}
				return true
			})
			if call == nil {
				t.Fatal("expected a call expression")
			}

			callee := ESTreeCallCallee(call.AsCallExpression().Expression)
			if test.wantNil {
				if callee != nil {
					t.Fatalf("ESTreeCallCallee() = %q, want nil", TrimmedNodeText(sourceFile, callee))
				}
				return
			}
			if callee == nil {
				t.Fatal("ESTreeCallCallee() = nil")
			}
			if got := TrimmedNodeText(sourceFile, callee); got != test.wantText {
				t.Fatalf("ESTreeCallCallee() = %q, want %q", got, test.wantText)
			}
		})
	}

	if got := ESTreeCallCallee(nil); got != nil {
		t.Fatal("nil input should return nil")
	}
}

func TestESTreeMembers(t *testing.T) {
	t.Parallel()

	first := &ast.Node{Kind: ast.KindMethodDeclaration}
	second := &ast.Node{Kind: ast.KindPropertyDeclaration}
	empty := &ast.Node{Kind: ast.KindSemicolonClassElement}

	withoutEmpty := []*ast.Node{first, second}
	if got := ESTreeMembers(withoutEmpty); &got[0] != &withoutEmpty[0] {
		t.Fatal("member slice without empty elements should be returned unchanged")
	}

	withEmpty := []*ast.Node{empty, first, empty, second, empty}
	got := ESTreeMembers(withEmpty)
	if len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("ESTreeMembers() = %v, want [%p %p]", got, first, second)
	}
	if len(withEmpty) != 5 || withEmpty[0] != empty || withEmpty[2] != empty || withEmpty[4] != empty {
		t.Fatal("filtering members mutated the AST-owned input slice")
	}
}

func TestIsJSDocCommentSyntax(t *testing.T) {
	t.Parallel()

	if IsJSDocCommentSyntax(nil) {
		t.Fatal("IsJSDocCommentSyntax(nil) = true, want false")
	}

	jsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/case.js",
		PathKey:  "/case.js",
	}, `/**
 * @template T
 * @extends {Set<T>}
 */
export class C extends (Set) {}
/** @type {Foo} */
export const x = 1;
/** @this {Foo} */
export function f() {}
`, core.ScriptKindJS)

	var foundTemplateParam, foundReparsedType, foundThisParam bool
	VisitDescendants(jsFile.AsNode(), func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindTypeParameter:
			if !IsJSDocCommentSyntax(node) {
				t.Fatal("expected reparsed JSDoc @template TypeParameter to match IsJSDocCommentSyntax")
			}
			foundTemplateParam = true
		case ast.KindVariableDeclaration:
			if typ := node.Type(); typ != nil {
				if !IsJSDocCommentSyntax(typ) {
					t.Fatal("expected reparsed JSDoc @type annotation to match IsJSDocCommentSyntax")
				}
				foundReparsedType = true
			}
		case ast.KindParameter:
			if name := node.Name(); name != nil && name.Text() == "this" {
				if !IsJSDocCommentSyntax(node) {
					t.Fatal("expected reparsed JSDoc @this parameter to match IsJSDocCommentSyntax")
				}
				foundThisParam = true
			}
		case ast.KindClassDeclaration:
			if IsJSDocCommentSyntax(node) {
				t.Fatal("authored ClassDeclaration should not match IsJSDocCommentSyntax")
			}
		}
		return true
	})
	if !foundTemplateParam || !foundReparsedType || !foundThisParam {
		t.Fatalf("missing reparsed JSDoc nodes: template=%v type=%v this=%v", foundTemplateParam, foundReparsedType, foundThisParam)
	}

	tsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/case.ts",
		PathKey:  "/case.ts",
	}, `type Foo = number; export type Bar = ?Foo | !Foo | *;`, core.ScriptKindTS)

	var sawNullable, sawNonNullable, sawAll bool
	VisitDescendants(tsFile.AsNode(), func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindJSDocNullableType:
			sawNullable = true
			if IsJSDocCommentSyntax(node) {
				t.Fatal("source-authored ?Foo must not match IsJSDocCommentSyntax")
			}
		case ast.KindJSDocNonNullableType:
			sawNonNullable = true
			if IsJSDocCommentSyntax(node) {
				t.Fatal("source-authored !Foo must not match IsJSDocCommentSyntax")
			}
		case ast.KindJSDocAllType:
			sawAll = true
			if IsJSDocCommentSyntax(node) {
				t.Fatal("source-authored * must not match IsJSDocCommentSyntax")
			}
		}
		return true
	})
	if !sawNullable || !sawNonNullable || !sawAll {
		t.Fatalf("missing source-authored TS JSDoc types: nullable=%v nonNullable=%v all=%v", sawNullable, sawNonNullable, sawAll)
	}
}
