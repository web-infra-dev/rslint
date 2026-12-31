package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestSourceFileMayHaveJSXInContext(t *testing.T) {
	t.Parallel()

	if SourceFileMayHaveJSXInContext(rule.RuleContext{}) {
		t.Fatal("SourceFileMayHaveJSXInContext(nil) = true, want false")
	}

	tests := []struct {
		name       string
		fileName   string
		code       string
		scriptKind core.ScriptKind
		want       bool
	}{
		{name: "ts with angle bracket", fileName: "/a.ts", code: "const x = a < b;", scriptKind: core.ScriptKindTS, want: false},
		{name: "tsx without angle bracket", fileName: "/a.tsx", code: "const x = 1;", scriptKind: core.ScriptKindTSX, want: false},
		{name: "tsx with jsx", fileName: "/a.tsx", code: "const x = <div />;", scriptKind: core.ScriptKindTSX, want: true},
		{name: "jsx with comparison only", fileName: "/a.jsx", code: "const x = a < b;", scriptKind: core.ScriptKindJSX, want: false},
		{name: "jsx with comparison and tag chars", fileName: "/a.jsx", code: "const x = a < b && b > a / 2;", scriptKind: core.ScriptKindJSX, want: true},
		{name: "js without angle bracket", fileName: "/a.js", code: "const x = 1;", scriptKind: core.ScriptKindJS, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(tc.fileName),
				PathKey:  tspath.PathKey(tc.fileName),
			}, tc.code, tc.scriptKind)
			if got := SourceFileMayHaveJSXInContext(rule.RuleContext{SourceFile: sf}); got != tc.want {
				t.Fatalf("SourceFileMayHaveJSXInContext(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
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

func TestIsJSDocSyntaxNodeParity(t *testing.T) {
	t.Parallel()

	if IsJSDocSyntaxNode(nil) {
		t.Fatal("IsJSDocSyntaxNode(nil) = true, want false")
	}
	if IsInJSDocSyntax(nil) {
		t.Fatal("IsInJSDocSyntax(nil) = true, want false")
	}

	// Verify exact bit-for-bit parity with ast.IsJSDocNode across every ast.Kind.
	for kind := ast.Kind(0); kind <= ast.KindCount; kind++ {
		plain := &ast.Node{Kind: kind}
		want := ast.IsJSDocNode(plain)
		if got := IsJSDocSyntaxNode(plain); got != want {
			t.Fatalf("IsJSDocSyntaxNode(Kind=%d) = %v, want %v (ast.IsJSDocNode)", kind, got, want)
		}
		if got := IsInJSDocSyntax(plain); got != want {
			t.Fatalf("IsInJSDocSyntax(Kind=%d) = %v, want %v (ast.IsJSDocNode)", kind, got, want)
		}

		withJSDocFlag := &ast.Node{Kind: kind, Flags: ast.NodeFlagsJSDoc}
		if !IsJSDocSyntaxNode(withJSDocFlag) {
			t.Fatalf("IsJSDocSyntaxNode(Kind=%d, NodeFlagsJSDoc) = false, want true", kind)
		}
		if !IsInJSDocSyntax(withJSDocFlag) {
			t.Fatalf("IsInJSDocSyntax(Kind=%d, NodeFlagsJSDoc) = false, want true", kind)
		}

		withReparsedFlag := &ast.Node{Kind: kind, Flags: ast.NodeFlagsReparsed}
		if !IsJSDocSyntaxNode(withReparsedFlag) {
			t.Fatalf("IsJSDocSyntaxNode(Kind=%d, NodeFlagsReparsed) = false, want true", kind)
		}
	}

	// Explicitly check range boundaries around KindFirstJSDocNode and KindLastJSDocNode.
	for _, tc := range []struct {
		kind ast.Kind
		want bool
	}{
		{ast.KindFirstJSDocNode - 1, false},
		{ast.KindFirstJSDocNode, true},
		{ast.KindLastJSDocNode, true},
		{ast.KindLastJSDocNode + 1, false},
	} {
		node := &ast.Node{Kind: tc.kind}
		if got := IsJSDocSyntaxNode(node); got != tc.want {
			t.Fatalf("IsJSDocSyntaxNode(Kind=%d) = %v, want %v", tc.kind, got, tc.want)
		}
	}
}

func TestIsNonReferenceIdentifier(t *testing.T) {
	t.Parallel()

	if IsNonReferenceIdentifier(nil) {
		t.Fatal("IsNonReferenceIdentifier(nil) = true, want false")
	}

	source := `
import data from "./data.json" with { type: "json" };
export { data } from "./data.json" with { integrity: "sha256" };
type Alias = TargetType;
const typed: Record<string, number> = {};
const el1 = <div className={val} />;
const el2 = <span><custom-element /></span>;
const el3 = <parseInt />;
const el4 = <MyComponent />;
const el5 = <MemberComp.sub />;
const el6 = <svg:path xml:lang="en" />;
const el7 = <this />;
const el8 = <lowerMember.bar />;
const el9 = <UpperMember.Bar />;
const obj = { propKey: refVal, shorthandRef };
`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/case.tsx",
		PathKey:  "/case.tsx",
	}, source, core.ScriptKindTSX)

	findIdent := func(name string) *ast.Node {
		t.Helper()
		var found *ast.Node
		VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
			if found == nil && node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == name {
				found = node
			}
			return found == nil
		})
		if found == nil {
			t.Fatalf("identifier %q not found", name)
		}
		return found
	}

	tests := []struct {
		name string
		want bool
	}{
		// Import attribute keys are not references.
		{name: "type", want: true},
		{name: "integrity", want: true},
		// Type-position references remain references (false) for rules that track type refs.
		{name: "TargetType", want: false},
		{name: "Record", want: false},
		// Intrinsic JSX tags and JSX attribute names are not references.
		{name: "div", want: true},
		{name: "className", want: true},
		{name: "val", want: false},
		{name: "span", want: true},
		{name: "custom-element", want: true},
		{name: "parseInt", want: true},
		// Component JSX tags and member roots are references; member properties are not.
		{name: "MyComponent", want: false},
		{name: "MemberComp", want: false},
		{name: "sub", want: true},
		{name: "lowerMember", want: false},
		{name: "bar", want: true},
		{name: "UpperMember", want: false},
		{name: "Bar", want: true},
		// JSX namespaced names (both element tags and attributes) are not references.
		{name: "svg", want: true},
		{name: "path", want: true},
		{name: "xml", want: true},
		{name: "lang", want: true},
		// Property keys vs value references and shorthand properties.
		{name: "propKey", want: true},
		{name: "refVal", want: false},
		{name: "shorthandRef", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsNonReferenceIdentifier(findIdent(tt.name)); got != tt.want {
				t.Errorf("IsNonReferenceIdentifier(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}

	// Non-identifier JSX tag names (`<this />`, `<lowerMember.bar />`, `<UpperMember.Bar />`)
	// must not panic when passed directly.
	jsxTagNodes := map[string]*ast.Node{}
	VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindJsxSelfClosingElement {
			tag := node.AsJsxSelfClosingElement().TagName
			if tag != nil {
				jsxTagNodes[TrimmedNodeText(sourceFile, tag)] = tag
			}
		}
		return true
	})
	for _, tagText := range []string{"this", "lowerMember.bar", "UpperMember.Bar"} {
		t.Run("non-ident jsx tag "+tagText, func(t *testing.T) {
			t.Parallel()
			tagNode := jsxTagNodes[tagText]
			if tagNode == nil {
				t.Fatalf("missing JSX tag node %q", tagText)
			}
			if IsNonReferenceIdentifier(tagNode) {
				t.Errorf("IsNonReferenceIdentifier(%q) = true, want false", tagText)
			}
		})
	}
}

func TestIsImportTypeSyntax(t *testing.T) {
	t.Parallel()

	if IsImportTypeSyntax(nil) {
		t.Fatal("IsImportTypeSyntax(nil) = true, want false")
	}

	source := `
type T1 = import("pkg").DirectQual;
type T2 = typeof import("pkg").DeepA.DeepB;
type T3 = import(ArgMissing).Box;
type T4 = import((ParenArg)).Box;
type T5 = import("pkg", { with: { type: AttrVal } }).AttrQual;
type T5b = import("pkg", { with: { type: "" as typeof AttrAsType } }).AttrAsQual;
type T5c = import("pkg", { with: { type: ("" satisfies typeof AttrSatType)! } }).AttrSatQual;
type T5d = import("pkg", { with: { type: attrCall<typeof AttrCallType>() } }).AttrCallQual;
type T5e = import("pkg", { with: { type: AttrCondFlag ? AttrCondThen : AttrNullishLeft ?? AttrNullishRight } }).AttrCondQual;
type T5f = import("pkg", { with: { type: (() => { return attrIife<typeof AttrIifeType>(); })() } }).AttrIifeQual;
type T5g = import("outer", { with: { type: "" as import("inner").NestedAttrQ<typeof NestedAttrArg> } }).NestedOuterQ;
type T6 = import("pkg").Box<TypeArgDirect>;
type T6b = import("pkg").X<{ x: typeof TypeArgProp }>;
type T6c = import("pkg").X<typeof TypeArgQuery>;
type T7 = import("pkg").Box<OuterGeneric<InnerGeneric>>;
type T8 = import("outer").OuterQ<import("inner").InnerQ<InnerTypeArg>>;
function fn(param: NormalParamType<NestedParamArg>) {
  const local: LocalType = valueRef;
  return local + param;
}
`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/import_type.ts",
		PathKey:  "/import_type.ts",
	}, source, core.ScriptKindTS)

	findIdent := func(name string) *ast.Node {
		t.Helper()
		var found *ast.Node
		VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
			if found == nil && node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == name {
				found = node
			}
			return found == nil
		})
		if found == nil {
			t.Fatalf("identifier %q not found", name)
		}
		return found
	}

	tests := []struct {
		name string
		want bool
	}{
		{name: "DirectQual", want: true},
		{name: "DeepA", want: true},
		{name: "DeepB", want: true},
		{name: "ArgMissing", want: true},
		{name: "ParenArg", want: true},
		{name: "type", want: true},
		{name: "AttrVal", want: true},
		{name: "AttrQual", want: true},
		{name: "AttrAsType", want: true},
		{name: "AttrAsQual", want: true},
		{name: "AttrSatType", want: true},
		{name: "AttrSatQual", want: true},
		{name: "attrCall", want: true},
		{name: "AttrCallType", want: true},
		{name: "AttrCallQual", want: true},
		{name: "AttrCondFlag", want: true},
		{name: "AttrCondThen", want: true},
		{name: "AttrNullishLeft", want: true},
		{name: "AttrNullishRight", want: true},
		{name: "AttrCondQual", want: true},
		{name: "attrIife", want: true},
		{name: "AttrIifeType", want: true},
		{name: "AttrIifeQual", want: true},
		{name: "NestedAttrQ", want: true},
		{name: "NestedAttrArg", want: true},
		{name: "NestedOuterQ", want: true},
		{name: "OuterQ", want: true},
		{name: "InnerQ", want: true},
		// Type arguments of ImportType remain ordinary references.
		{name: "TypeArgDirect", want: false},
		{name: "TypeArgProp", want: false},
		{name: "TypeArgQuery", want: false},
		{name: "OuterGeneric", want: false},
		{name: "InnerGeneric", want: false},
		{name: "InnerTypeArg", want: false},
		// Ordinary type and expression identifiers outside ImportType stop early.
		{name: "NormalParamType", want: false},
		{name: "NestedParamArg", want: false},
		{name: "LocalType", want: false},
		{name: "valueRef", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ident := findIdent(tc.name)
			if got := IsImportTypeSyntax(ident); got != tc.want {
				t.Errorf("IsImportTypeSyntax(%q) = %v, want %v", tc.name, got, tc.want)
			}
			if got := IsImportTypeSyntaxInFile(sourceFile, ident); got != tc.want {
				t.Errorf("IsImportTypeSyntaxInFile(%q) = %v, want %v", tc.name, got, tc.want)
			}
			if got := IsImportTypeSyntaxInFile(nil, ident); got != tc.want {
				t.Errorf("IsImportTypeSyntaxInFile(nil, %q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	t.Run("JSDoc import type parity in JS and TS files", func(t *testing.T) {
		t.Parallel()
		const jsCode = "/** @type {import(\"pkg\").JsDocQual<JsDocArg>} */\nconst jsVal = 1;\n"
		jsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jsdoc_import_type.js",
			PathKey:  "/jsdoc_import_type.js",
		}, jsCode, core.ScriptKindJS)

		var foundQual, foundArg, foundVal bool
		VisitDescendants(jsFile.AsNode(), func(node *ast.Node) bool {
			if node.Kind == ast.KindIdentifier {
				switch node.AsIdentifier().Text {
				case "JsDocQual":
					foundQual = true
					if !IsImportTypeSyntax(node) || !IsImportTypeSyntaxInFile(jsFile, node) {
						t.Error("expected reparsed JSDoc ImportType qualifier to return true")
					}
				case "JsDocArg":
					foundArg = true
					if IsImportTypeSyntax(node) || IsImportTypeSyntaxInFile(jsFile, node) {
						t.Error("expected reparsed JSDoc ImportType type argument to return false")
					}
				case "jsVal":
					foundVal = true
					if IsImportTypeSyntax(node) || IsImportTypeSyntaxInFile(jsFile, node) {
						t.Error("expected executable identifier outside JSDoc ImportType to return false")
					}
				}
			}
			return true
		})
		if !foundQual || !foundArg || !foundVal {
			t.Fatalf("missing JSDoc nodes: qual=%v arg=%v val=%v", foundQual, foundArg, foundVal)
		}

		// Also check raw JSDoc nodes accessed via node.JSDoc(sf) in a TS file.
		tsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jsdoc_import_type.ts",
			PathKey:  "/jsdoc_import_type.ts",
		}, jsCode, core.ScriptKindTS)
		var sawRawQual, sawRawArg bool
		for _, doc := range tsFile.Statements.Nodes[0].JSDoc(tsFile) {
			VisitDescendants(doc, func(node *ast.Node) bool {
				if node.Kind == ast.KindIdentifier {
					switch node.AsIdentifier().Text {
					case "JsDocQual":
						sawRawQual = true
						if !IsImportTypeSyntax(node) || !IsImportTypeSyntaxInFile(tsFile, node) {
							t.Error("expected raw TS JSDoc ImportType qualifier to return true")
						}
					case "JsDocArg":
						sawRawArg = true
						if IsImportTypeSyntax(node) || IsImportTypeSyntaxInFile(tsFile, node) {
							t.Error("expected raw TS JSDoc ImportType type argument to return false")
						}
					}
				}
				return true
			})
		}
		if !sawRawQual || !sawRawArg {
			t.Fatalf("missing raw TS JSDoc nodes: qual=%v arg=%v", sawRawQual, sawRawArg)
		}
	})

	t.Run("dynamic import without ImportType caches empty spans", func(t *testing.T) {
		t.Parallel()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/dynamic_only.ts",
			PathKey:  "/dynamic_only.ts",
		}, `const p = import("./mod"); const v = p;`, core.ScriptKindTS)
		if spans := getImportTypeSpans(sf); len(spans) != 0 {
			t.Fatalf("expected 0 ImportType spans for runtime import(), got %v", spans)
		}
		VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
			if node.Kind == ast.KindIdentifier && IsImportTypeSyntaxInFile(sf, node) {
				t.Errorf("unexpected true for %q in file without ImportType", node.AsIdentifier().Text)
			}
			return true
		})
	})
}
