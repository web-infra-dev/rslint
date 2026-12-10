package estree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestWithTreeBasicsRangesAndCleanup(t *testing.T) {
	var builder Builder

	// Multi-byte UTF-8 comment + Unicode identifier: Tree ranges must be exact UTF-8 byte offsets.
	text := "// 😀\nexport const 变量: unknown = v as string;\n"
	file := source("/unicode.ts", text)

	var seenTypes []string
	var unknownRange [2]int
	var asRange [2]int
	var rootParent NodeID = 999

	err := builder.WithTree(file, TreeOptions{SourceType: "module"}, func(tree *Tree) {
		if tree.Root() == NoNode {
			t.Fatal("expected non-empty root")
		}
		rootParent = tree.Parent(tree.Root())

		var walk func(NodeID)
		walk = func(id NodeID) {
			tid := tree.Type(id)
			seenTypes = append(seenTypes, tid.String())
			r := tree.Range(id)
			switch tid {
			case typeTSUnknownKeyword:
				unknownRange = [2]int{r.Pos(), r.End()}
			case typeTSAsExpression:
				asRange = [2]int{r.Pos(), r.End()}
				// Verify Parent/ParentField and Field lookup.
				parent := tree.Parent(id)
				if tree.Type(parent) != typeVariableDeclarator {
					t.Fatalf("TSAsExpression parent = %s, want VariableDeclarator", tree.Type(parent))
				}
				initField, _ := FieldIDByName("init")
				if tree.ParentField(id) != initField {
					t.Fatalf("TSAsExpression parentField = %s, want init", tree.ParentField(id))
				}
				typeAnnField, _ := FieldIDByName("typeAnnotation")
				ann := tree.Field(id, typeAnnField)
				if ann.Kind != ValueNode || tree.Type(ann.Node) != typeTSStringKeyword {
					t.Fatalf("TSAsExpression.typeAnnotation = %+v, want TSStringKeyword", ann)
				}
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				if tree.Parent(child) != id {
					t.Fatalf("child %s parent mismatch", tree.Type(child))
				}
				walk(child)
				return false
			})
		}
		walk(tree.Root())
	})
	if err != nil {
		t.Fatalf("WithTree failed: %v", err)
	}
	if rootParent != NoNode {
		t.Fatalf("Program parent = %d, want NoNode", rootParent)
	}
	if got := text[unknownRange[0]:unknownRange[1]]; got != "unknown" {
		t.Fatalf("TSUnknownKeyword slice = %q, want %q", got, "unknown")
	}
	if got := text[asRange[0]:asRange[1]]; got != "v as string" {
		t.Fatalf("TSAsExpression slice = %q, want %q", got, "v as string")
	}
	// Deferred clearSource must have wiped all staged source strings.
	assertClearedProjectionStrings(t, &builder)
	if builder.p.file != nil || builder.p.text != "" || builder.p.triviaStarts != nil {
		t.Fatal("WithTree retained source references after return")
	}
	if len(seenTypes) == 0 {
		t.Fatal("expected visited nodes")
	}
}

func TestWithTreePanicAndErrorCleanup(t *testing.T) {
	var builder Builder

	// Invalid sourceType returns error without corrupting builder.
	if err := builder.WithTree(source("/a.ts", "const x = 1;"), TreeOptions{SourceType: "bogus"}, func(*Tree) {
		t.Fatal("callback must not run on invalid sourceType")
	}); err == nil {
		t.Fatal("expected error for invalid sourceType")
	}

	// Resilient treeMode: unsupported or invalid-type constructs (JSDoc types the
	// native walker skips, import(null), malformed literals/headers) must
	// degrade locally rather than aborting the file and silencing diagnostics on
	// later statements.
	sourceField, _ := FieldIDByName("source")
	for _, tc := range []struct {
		name      string
		code      string
		wantTypes []TypeID
	}{
		{"/import_name.ts", "type Name = 'pkg';\ntype T = import(Name);\ndebugger;", []TypeID{typeTSImportType, typeDebuggerStatement}},
		{"/import_null.ts", "type D = import(null);\ndebugger;", []TypeID{typeTSImportType, typeDebuggerStatement}},
		{"/import_paren_null.ts", "type D = import((null)).Foo;\ndebugger;", []TypeID{typeTSImportType, typeDebuggerStatement}},
		{"/import_paren_name.ts", "type Name = 'pkg';\ntype T = import((Name)).Foo;\ndebugger;", []TypeID{typeTSImportType, typeDebuggerStatement}},
		{"/import_template.ts", "type T = import(`a${string}b`);\ndebugger;", []TypeID{typeTSImportType, typeDebuggerStatement}},
		{"/jsdoc_nullable.ts", "type T = ?number;\ndebugger;", []TypeID{typeTSTypeAliasDeclaration, typeDebuggerStatement}},
		{"/bad_bigint.ts", "const x = 0xn;\ndebugger;", []TypeID{typeDebuggerStatement}},
		{"/leading_zero_bigint.ts", "const x = 0_10n;\ndebugger;", []TypeID{typeLiteral, typeDebuggerStatement}},
		{"/bad_num.ts", "const x = 0x;\ndebugger;", []TypeID{typeDebuggerStatement}},
		{"/missing_brace.ts", "class C\ndebugger;", []TypeID{typeDebuggerStatement}},
	} {
		if err := builder.WithTree(source(tc.name, tc.code), TreeOptions{SourceType: "module"}, func(tree *Tree) {
			seen := make(map[TypeID]bool)
			var walk func(NodeID)
			walk = func(id NodeID) {
				tid := tree.Type(id)
				seen[tid] = true
				if (tc.name == "/import_name.ts" || tc.name == "/import_null.ts" || tc.name == "/import_paren_null.ts" || tc.name == "/import_paren_name.ts" || tc.name == "/import_template.ts") && tid == typeTSImportType {
					if got := tree.Field(id, sourceField); got.Kind != ValueUndefined {
						t.Fatalf("%s TSImportType.source = %+v, want ValueUndefined", tc.name, got)
					}
				}
				if tc.name == "/leading_zero_bigint.ts" && tid == typeLiteral {
					valueField, _ := FieldIDByName("value")
					if got := tree.Field(id, valueField); got.Kind != ValueNull {
						t.Fatalf("leading-zero BigInt 0_10n must degrade to ValueNull, got %+v", got)
					}
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			for _, want := range tc.wantTypes {
				if !seen[want] {
					t.Fatalf("%s: expected projected %s, saw %v", tc.name, want, seen)
				}
			}
		}); err != nil {
			t.Fatalf("%s: unexpected error %v", tc.name, err)
		}
		assertClearedProjectionStrings(t, &builder)
	}

	// Malformed import-type options in treeMode must not leave orphan nodes or inverted spans in Tree.
	for _, tc := range []struct {
		name string
		code string
	}{
		{"/bad_import_opts_unclosed.ts", `type T = import("a", { with: { type: "json" }`},
		{"/bad_import_opts_empty.ts", `type T = import(("./m"), { });`},
		{"/bad_import_opts_comma.ts", `type T = import("./m", { , });`},
		{"/bad_import_opts_colon.ts", `type T = import("./m", { : { type: "json" } });`},
		{"/bad_import_unclosed_paren.ts", `type T = import(("./m"`},
		{"/bad_import_empty_paren.ts", `type T = import(())`},
		{"/bad_import_dangling_paren.ts", `type T = import((`},
	} {
		if err := builder.WithTree(source(tc.name, tc.code), TreeOptions{SourceType: "module"}, func(tree *Tree) {
			visited := 0
			var walk func(NodeID)
			walk = func(id NodeID) {
				visited++
				r := tree.Range(id)
				if r.Pos() < 0 || r.End() < r.Pos() || r.End() > len(tc.code)+1 {
					t.Fatalf("%s: node %s has invalid range [%d, %d]", tc.name, tree.Type(id), r.Pos(), r.End())
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			if visited != tree.NodeCount() {
				t.Fatalf("%s: malformed import left orphan nodes: visited=%d NodeCount=%d", tc.name, visited, tree.NodeCount())
			}
		}); err != nil {
			t.Fatalf("WithTree(%s) failed: %v", tc.name, err)
		}
	}

	// Wire-mode Build() remains strict on malformed syntax.
	for _, tc := range []struct {
		name string
		code string
	}{
		{"/wire_leading_zero_bigint.ts", "const x = 0_10n;"},
		{"/wire_bad_bigint.ts", "const x = 0xn;"},
		{"/wire_import_empty_opts.ts", `type T = import(("./m"), { });`},
		{"/wire_import_comma_opts.ts", `type T = import("./m", { , });`},
		{"/wire_import_colon_opts.ts", `type T = import("./m", { : { type: "json" } });`},
	} {
		if _, err := builder.Build(context.Background(), source(tc.name, tc.code), Options{SourceType: "module"}); err == nil {
			t.Fatalf("Build(%s) succeeded, want error in strict wire mode", tc.name)
		}
		assertClearedProjectionStrings(t, &builder)
	}

	// JS JSDoc modifiers/heritage/prologue-declarations must be skipped in both Build and WithTree.
	nameField, _ := FieldIDByName("name")
	keyField, _ := FieldIDByName("key")
	implField, _ := FieldIDByName("implements")
	directiveField, _ := FieldIDByName("directive")
	jsCtor := "class C { /** @private */ constructor() {} }"
	if _, err := builder.Build(context.Background(), source("/jsdoc_ctor.js", jsCtor), Options{SourceType: "module"}); err != nil {
		t.Fatalf("Build(jsdoc_ctor.js) failed: %v", err)
	}
	if err := builder.WithTree(source("/jsdoc_ctor.js", jsCtor), TreeOptions{SourceType: "module"}, func(tree *Tree) {
		foundCtor := false
		var walk func(NodeID)
		walk = func(id NodeID) {
			if tree.Type(id) == typeMethodDefinition {
				k := tree.Field(id, keyField)
				if k.Kind == ValueNode && tree.Field(k.Node, nameField).Str == "constructor" {
					foundCtor = true
				}
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if !foundCtor {
			t.Fatal("expected constructor MethodDefinition with Identifier key in JS file with JSDoc @private")
		}
	}); err != nil {
		t.Fatalf("WithTree(jsdoc_ctor.js) failed: %v", err)
	}
	jsImpl := "/** @implements {Foo} */ class C {}"
	if _, err := builder.Build(context.Background(), source("/jsdoc_impl.js", jsImpl), Options{SourceType: "module"}); err != nil {
		t.Fatalf("Build(jsdoc_impl.js) failed: %v", err)
	}
	if err := builder.WithTree(source("/jsdoc_impl.js", jsImpl), TreeOptions{SourceType: "module"}, func(tree *Tree) {
		foundClass := false
		var walk func(NodeID)
		walk = func(id NodeID) {
			if tree.Type(id) == typeClassDeclaration {
				if got := tree.Field(id, implField); got.Kind != ValueUndefined {
					t.Fatalf("JS @implements ClassDeclaration.implements = %+v, want ValueUndefined", got)
				}
				foundClass = true
			}
			if tree.Type(id) == typeTSClassImplements {
				t.Fatal("JS @implements must not emit TSClassImplements")
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if !foundClass {
			t.Fatal("expected ClassDeclaration")
		}
	}); err != nil {
		t.Fatalf("WithTree(jsdoc_impl.js) failed: %v", err)
	}
	jsDirective := "/** @typedef {number} T */\n\"use strict\";"
	if _, err := builder.Build(context.Background(), source("/jsdoc_directive.js", jsDirective), Options{SourceType: "script"}); err != nil {
		t.Fatalf("Build(jsdoc_directive.js) failed: %v", err)
	}
	if err := builder.WithTree(source("/jsdoc_directive.js", jsDirective), TreeOptions{SourceType: "script"}, func(tree *Tree) {
		foundDirective := false
		var walk func(NodeID)
		walk = func(id NodeID) {
			if tree.Type(id) == typeExpressionStatement {
				if got := tree.Field(id, directiveField); got.Kind == ValueString && got.Str == "use strict" {
					foundDirective = true
				}
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if !foundDirective {
			t.Fatal("expected leading @typedef followed by \"use strict\" to preserve ExpressionStatement.directive")
		}
	}); err != nil {
		t.Fatalf("WithTree(jsdoc_directive.js) failed: %v", err)
	}

	// An omitted (JavaScript) or degraded (tree-mode JSDoc type) annotation must
	// not stretch Identifier.end past the identifier token.
	varAnnCode := "let x: ?number;"
	for _, tc := range []struct{ path, want string }{
		{"/omitted_ann.js", "x"},
		{"/degraded_ann.ts", "x"},
	} {
		if err := builder.WithTree(source(tc.path, varAnnCode), TreeOptions{SourceType: "module"}, func(tree *Tree) {
			found := false
			var walk func(NodeID)
			walk = func(id NodeID) {
				if tree.Type(id) == typeIdentifier && tree.Field(id, nameField).Str == "x" {
					r := tree.Range(id)
					if got := varAnnCode[r.Pos():r.End()]; got != tc.want {
						t.Fatalf("%s: Identifier range = %q, want %q", tc.path, got, tc.want)
					}
					found = true
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			if !found {
				t.Fatalf("%s: expected Identifier x", tc.path)
			}
		}); err != nil {
			t.Fatalf("WithTree(%s) failed: %v", tc.path, err)
		}
	}

	// Panic inside fn must NOT be swallowed by WithTree, and must still clear strings.
	sentinel := errors.New("callback panic")
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = builder.WithTree(source("/ok.ts", "const s = 'hello';"), TreeOptions{SourceType: "module"}, func(*Tree) {
			panic(sentinel)
		})
	}()
	if err, ok := recovered.(error); !ok || !errors.Is(err, sentinel) {
		t.Fatalf("recovered = %v, want %v", recovered, sentinel)
	}
	assertClearedProjectionStrings(t, &builder)
	if builder.p.file != nil || builder.p.text != "" {
		t.Fatal("WithTree retained source references after callback panic")
	}
}

func TestWithTreeResetBoundsLinksAndScratch(t *testing.T) {
	text := strings.Repeat("const value = { key: 'text' };\n", 20_000)
	var builder Builder
	if err := builder.WithTree(source("/large.ts", text), TreeOptions{SourceType: "module"}, func(tree *Tree) {
		if tree.NodeCount() == 0 {
			t.Fatal("expected nodes")
		}
	}); err != nil {
		t.Fatal(err)
	}
	builder.Reset()
	retained := uintptr(0)
	for _, buffer := range []any{
		builder.p.nodes,
		builder.p.values,
		builder.p.lists,
		builder.p.strings,
		builder.p.numbers,
		builder.tokens,
		builder.comments,
		builder.p.tokenCovers,
		builder.p.offsets.entries,
		builder.p.links,
		builder.p.listScratch,
	} {
		value := reflect.ValueOf(buffer)
		retained += uintptr(value.Cap()) * value.Type().Elem().Size()
	}
	if retained > 4<<20 {
		t.Fatalf("oversized scratch survived Reset: %d bytes", retained)
	}
	assertClearedProjectionStrings(t, &builder)
}

func TestWithTreeLiteralsTemplatesSparseAndUndefined(t *testing.T) {
	var builder Builder

	// 1. Sparse array holes and listOffset == 0 (first list emitted in a minimal file).
	if err := builder.WithTree(source("/sparse.ts", "[1, , 3];"), TreeOptions{SourceType: "module"}, func(tree *Tree) {
		var literals []NodeID
		var walk func(NodeID)
		walk = func(id NodeID) {
			if tree.Type(id) == typeLiteral {
				literals = append(literals, id)
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if len(literals) != 2 {
			t.Fatalf("expected 2 literals, got %d", len(literals))
		}
		list, idx0, ok0 := tree.SiblingList(literals[0])
		if !ok0 || idx0 != 0 || list.Len() != 3 || list.At(1) != NoNode {
			t.Fatalf("first literal sibling list = (%d, %v, len=%d, hole=%d)", idx0, ok0, list.Len(), list.At(1))
		}
		_, idx1, ok1 := tree.SiblingList(literals[1])
		if !ok1 || idx1 != 2 {
			t.Fatalf("second literal sibling index = (%d, %v), want (2, true)", idx1, ok1)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// 2. BigInt, RegExp (valid, /v flag, invalid flags), TemplateElement, and hidden $-fields.
	if _, ok := FieldIDByName("$regexPattern"); ok {
		t.Fatal("internal $regexPattern must not be exposed")
	}
	if _, ok := FieldIDByName("$cooked"); ok {
		t.Fatal("internal $cooked must not be exposed")
	}

	valueField, _ := FieldIDByName("value")
	regexField, _ := FieldIDByName("regex")
	code := "const a = 0x10n; const b = /foo/ig; const c = /[a-z]/v; const d = tag`\\unicode`;"
	if err := builder.WithTree(source("/literals.ts", code), TreeOptions{SourceType: "module"}, func(tree *Tree) {
		var sawBigInt, sawRegex, sawVFlag, sawInvalidCooked bool
		var walk func(NodeID)
		walk = func(id NodeID) {
			switch tree.Type(id) {
			case typeLiteral:
				val := tree.Field(id, valueField)
				reg := tree.Field(id, regexField)
				switch val.Kind {
				case ValueBigInt:
					if val.Str != "16" {
						t.Fatalf("bigint value = %q, want 16", val.Str)
					}
					sawBigInt = true
				case ValueRegExp:
					if reg.Kind != ValueRegexObject {
						t.Fatalf("regex literal missing regex object: %+v", reg)
					}
					pat, flags, ok := tree.RegexInfo(id)
					if !ok {
						t.Fatal("RegexInfo returned ok=false")
					}
					if pat == "foo" && flags == "ig" {
						sawRegex = true
					} else if pat == "[a-z]" && flags == "v" {
						sawVFlag = true
					}
				}
			case typeTemplateElement:
				tv := tree.Field(id, valueField)
				if tv.Kind != ValueTemplateValue {
					t.Fatalf("TemplateElement.value kind = %d, want ValueTemplateValue", tv.Kind)
				}
				_, cookedNull, raw, ok := tree.TemplateValue(id)
				if !ok || !cookedNull || raw != `\unicode` {
					t.Fatalf("TemplateValue = (cookedNull=%v, raw=%q, ok=%v)", cookedNull, raw, ok)
				}
				sawInvalidCooked = true
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if !sawBigInt || !sawRegex || !sawVFlag || !sawInvalidCooked {
			t.Fatalf("missing literal/template checks: bigint=%v regex=%v v=%v cooked=%v", sawBigInt, sawRegex, sawVFlag, sawInvalidCooked)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Absent TS fields stay ValueUndefined (not ValueNull), and JS/TS sourceType & JSDoc/rest fixes.
	typeAnnField, _ := FieldIDByName("typeAnnotation")
	returnTypeField, _ := FieldIDByName("returnType")
	accField, _ := FieldIDByName("accessibility")
	phaseField, _ := FieldIDByName("phase")
	sourceTypeField, _ := FieldIDByName("sourceType")
	optionalField, _ := FieldIDByName("optional")

	if err := builder.WithTree(source("/ts_undef.ts", "function f(x) {} class C { m() {} } type F = (...args?: number[]) => void;"), TreeOptions{SourceType: "commonjs"}, func(tree *Tree) {
		if got := tree.Field(tree.Root(), sourceTypeField); got.Kind != ValueString || got.Str != "script" {
			t.Fatalf("TS commonjs Program.sourceType = %+v, want script", got)
		}
		var walk func(NodeID)
		walk = func(id NodeID) {
			switch tree.Type(id) {
			case typeFunctionDeclaration:
				if got := tree.Field(id, returnTypeField); got.Kind != ValueUndefined {
					t.Fatalf("unannotated FunctionDeclaration.returnType = %+v, want ValueUndefined", got)
				}
			case typeMethodDefinition:
				if got := tree.Field(id, accField); got.Kind != ValueUndefined {
					t.Fatalf("MethodDefinition.accessibility = %+v, want ValueUndefined", got)
				}
			case typeIdentifier:
				parent := tree.Parent(id)
				if tree.Type(parent) == typeRestElement {
					if got := tree.Field(id, optionalField); got.Kind != ValueBool || got.Bool {
						t.Fatalf("RestElement.argument.optional = %+v, want false", got)
					}
					if got := tree.Field(id, typeAnnField); got.Kind != ValueUndefined {
						t.Fatalf("unannotated Identifier.typeAnnotation = %+v, want ValueUndefined", got)
					}
				}
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
	}); err != nil {
		t.Fatal(err)
	}

	jsText := "import x from 'a';\nimport defer * as ns from 'b';\nclass C {\n  /** @template T */\n  m(x) {}\n}\n"
	if err := builder.WithTree(source("/mod.cjs", jsText), TreeOptions{SourceType: "commonjs"}, func(tree *Tree) {
		if got := tree.Field(tree.Root(), sourceTypeField); got.Kind != ValueString || got.Str != "commonjs" {
			t.Fatalf("JS commonjs Program.sourceType = %+v, want commonjs", got)
		}
		var sawPlainImport, sawDeferImport bool
		var walk func(NodeID)
		walk = func(id NodeID) {
			switch tree.Type(id) {
			case typeImportDeclaration:
				got := tree.Field(id, phaseField)
				switch got.Kind {
				case ValueUndefined:
					sawPlainImport = true
				case ValueString:
					if got.Str != "defer" {
						t.Fatalf("JS import defer phase = %q, want defer", got.Str)
					}
					sawDeferImport = true
				default:
					t.Fatalf("unexpected JS ImportDeclaration.phase = %+v", got)
				}
			case typeFunctionExpression:
				r := tree.Range(id)
				if got := jsText[r.Pos():r.End()]; got != "(x) {}" {
					t.Fatalf("JS JSDoc @template method FunctionExpression = %q, want %q", got, "(x) {}")
				}
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if !sawPlainImport || !sawDeferImport {
			t.Fatalf("JS import phase checks missing: plain=%v defer=%v", sawPlainImport, sawDeferImport)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// 4. ES2025 + Annex B RegExp validation: distinct-alternative duplicate capture
	// names, valid `/v` patterns, and legacy Annex B escapes yield ValueRegExp,
	// while same-alternative duplicates, unknown named backrefs, and invalid `/v`
	// sets yield ValueNull.
	for _, tc := range []struct {
		code string
		want ValueKind
	}{
		{`const r = /(?<k>a)|(?<k>b)/;`, ValueRegExp},
		{`const r = /(?<x>a)(?<x>b)/;`, ValueNull},
		{`const r = /(?:(?<k>a)|(?<k>b))(?<k>c)/;`, ValueNull},
		{`const r = /[[A--B]]/v;`, ValueRegExp},
		{`const r = /[[A&&&]]/v;`, ValueNull},
		{`const r = /(?i:foo)bar/;`, ValueRegExp},
		{`const r = /\p{Letter}/;`, ValueRegExp},
		{`const r = /\k<foo>/;`, ValueRegExp},
		{`const r = /\01/;`, ValueRegExp},
		{`const r = /[\1]/;`, ValueRegExp},
		{`const r = /\u{61}/;`, ValueRegExp},
		{`const r = /\u{NOT_HEX}/;`, ValueRegExp},
		{`const r = /\p{Script=Garay}/v;`, ValueRegExp},
		{`const r = /\p{sc=Gara}/u;`, ValueRegExp},
		// cspell:ignore Beria
		{`const r = /\p{Script=Beria_Erfe}/v;`, ValueRegExp},
		{`const r = /\p{General_Category=Garay}/v;`, ValueNull},
		{`const r = /(?<a>x)\k<b>/;`, ValueNull},
		{`const r = /a/gg;`, ValueNull},
		{`const r = /a/z;`, ValueNull},
		{`const r = /a/uv;`, ValueNull},
		{`const r = /abc`, ValueNull},
		{"const r = /a\u2028b/;", ValueNull},
		{"const r = /a\u2029b/u;", ValueNull},
	} {
		if err := builder.WithTree(source("/regex_valid.ts", tc.code), TreeOptions{SourceType: "module"}, func(tree *Tree) {
			found := false
			var walk func(NodeID)
			walk = func(id NodeID) {
				if tree.Type(id) == typeLiteral {
					if val := tree.Field(id, valueField); val.Kind != tc.want {
						t.Fatalf("%s: Literal.value = %+v, want kind %d", tc.code, val, tc.want)
					}
					found = true
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			if !found {
				t.Fatalf("%s: expected Literal node", tc.code)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}

	// TS preserves CRLF/CR in TemplateElement.value.raw (@typescript-eslint/parser),
	// whereas JS normalizes them to LF (espree) — for both plain and interpolated templates.
	for _, tc := range []struct {
		file     string
		wantRaws []string
	}{
		{"/tpl_crlf.ts", []string{"a\r\nb\rc", "x\r\n", "y\rz"}},
		{"/tpl_crlf.js", []string{"a\nb\nc", "x\n", "y\nz"}},
	} {
		if err := builder.WithTree(source(tc.file, "const s = `a\r\nb\rc`; const t = `x\r\n${1}y\rz`;"), TreeOptions{SourceType: "module"}, func(tree *Tree) {
			var gotRaws []string
			var walk func(NodeID)
			walk = func(id NodeID) {
				if tree.Type(id) == typeTemplateElement {
					_, _, raw, ok := tree.TemplateValue(id)
					if !ok {
						t.Fatalf("%s: TemplateValue returned ok=false", tc.file)
					}
					gotRaws = append(gotRaws, raw)
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			if !reflect.DeepEqual(gotRaws, tc.wantRaws) {
				t.Fatalf("%s: TemplateElement.value.raw = %q, want %q", tc.file, gotRaws, tc.wantRaws)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 5. Bounds safety on invalid NodeIDs/FieldIDs and defensive clone on TriggerKinds.
	if err := builder.WithTree(source("/bounds.ts", `const a = [1, 2]; const b = [3];`), TreeOptions{SourceType: "module"}, func(tree *Tree) {
		if tree.Type(NoNode) != UnknownType || tree.Type(NodeID(99999)) != UnknownType {
			t.Fatal("invalid NodeID did not return UnknownType")
		}
		if tree.Parent(NoNode) != NoNode || tree.ParentField(NoNode) != NoField {
			t.Fatal("invalid NodeID Parent/ParentField not sentinel")
		}
		if _, _, ok := tree.SiblingList(NoNode); ok {
			t.Fatal("NoNode must not have a sibling list")
		}
		if got := tree.Field(tree.Root(), FieldID(250)); got.Kind != ValueUndefined {
			t.Fatalf("out-of-range FieldID = %+v, want ValueUndefined", got)
		}
	}); err != nil {
		t.Fatal(err)
	}
	kinds, ok := TriggerKinds(typeMemberExpression)
	if !ok || len(kinds) == 0 {
		t.Fatal("MemberExpression should be in triggerKindsTable")
	}
	orig := kinds[0]
	kinds[0] = ast.KindUnknown
	kinds2, _ := TriggerKinds(typeMemberExpression)
	if kinds2[0] != orig {
		t.Fatal("TriggerKinds returned mutable package-global slice")
	}
	for _, tid := range []TypeID{typeTSJSDocAllType, typeTSJSDocNullableType, typeTSJSDocNonNullableType} {
		kinds, ok := TriggerKinds(tid)
		if !ok || len(kinds) != 0 {
			t.Fatalf("TriggerKinds(%s) = (%v, %v), want ([], true)", tid, kinds, ok)
		}
	}

	// 6. Malformed error-recovery inputs must not underflow ranges or panic with runtime errors.
	for _, bad := range []struct {
		name string
		code string
	}{
		{"/unterminated_jsx.tsx", `<A x="`},
		{"/unterminated_tpl.ts", "`abc"},
		{"/unterminated_dir.ts", `"`},
		{"/empty_jsx_expr.tsx", `const x = <div>{}</div>;`},
	} {
		_ = builder.WithTree(source(bad.name, bad.code), TreeOptions{SourceType: "module"}, func(tree *Tree) {
			var check func(NodeID)
			check = func(id NodeID) {
				r := tree.Range(id)
				if r.Pos() < 0 || r.End() < r.Pos() || r.End() > len(bad.code)+1 {
					t.Fatalf("%s: invalid range [%d, %d] for len %d", bad.name, r.Pos(), r.End(), len(bad.code))
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					check(child)
					return false
				})
			}
			check(tree.Root())
		})
	}
}

func TestWithTreeTSESTreeJS(t *testing.T) {
	var builder Builder
	importKindField, ok := FieldIDByName("importKind")
	if !ok {
		t.Fatal("missing importKind field ID")
	}
	optionalField, ok := FieldIDByName("optional")
	if !ok {
		t.Fatal("missing optional field ID")
	}
	decoratorsField, ok := FieldIDByName("decorators")
	if !ok {
		t.Fatal("missing decorators field ID")
	}
	implementsField, ok := FieldIDByName("implements")
	if !ok {
		t.Fatal("missing implements field ID")
	}
	sourceTypeField, ok := FieldIDByName("sourceType")
	if !ok {
		t.Fatal("missing sourceType field ID")
	}
	valueField, ok := FieldIDByName("value")
	if !ok {
		t.Fatal("missing value field ID")
	}

	jsSrc := source("/typed.js", "import 'node:path';\nconst f = (x) => x;\nclass C {}\nconst s = `a\r\nb`;\n")
	for _, tsESTree := range []bool{false, true} {
		if err := builder.WithTree(jsSrc, TreeOptions{SourceType: "module", TSESTree: tsESTree}, func(tree *Tree) {
			var sawImport, sawIdent, sawClass, sawTpl bool
			var walk func(NodeID)
			walk = func(id NodeID) {
				switch tree.Type(id) {
				case typeImportDeclaration:
					sawImport = true
					v := tree.Field(id, importKindField)
					if tsESTree {
						if v.Kind != ValueString || v.Str != "value" {
							t.Fatalf("TSESTree JS ImportDeclaration.importKind = %+v, want \"value\"", v)
						}
					} else if v.Kind != ValueUndefined {
						t.Fatalf("Espree JS ImportDeclaration.importKind = %+v, want undefined", v)
					}
				case typeIdentifier:
					sawIdent = true
					v := tree.Field(id, optionalField)
					if tsESTree {
						if v.Kind != ValueBool || v.Bool {
							t.Fatalf("TSESTree JS Identifier.optional = %+v, want false", v)
						}
					} else if v.Kind != ValueUndefined {
						t.Fatalf("Espree JS Identifier.optional = %+v, want undefined", v)
					}
				case typeClassDeclaration:
					sawClass = true
					dec := tree.Field(id, decoratorsField)
					impl := tree.Field(id, implementsField)
					if tsESTree {
						if dec.Kind != ValueList || impl.Kind != ValueList {
							t.Fatalf("TSESTree JS ClassDeclaration decorators/implements = (%+v, %+v), want lists", dec, impl)
						}
					} else if dec.Kind != ValueUndefined || impl.Kind != ValueUndefined {
						t.Fatalf("Espree JS ClassDeclaration decorators/implements = (%+v, %+v), want undefined", dec, impl)
					}
				case typeTemplateElement:
					sawTpl = true
					_, _, raw, ok := tree.TemplateValue(id)
					if !ok {
						t.Fatal("TemplateValue returned ok=false")
					}
					want := "a\nb"
					if tsESTree {
						want = "a\r\nb"
					}
					if raw != want {
						t.Fatalf("TSESTree=%v TemplateElement.value.raw = %q, want %q", tsESTree, raw, want)
					}
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			if !sawImport || !sawIdent || !sawClass || !sawTpl {
				t.Fatalf("TSESTree=%v missing expected nodes: import=%v ident=%v class=%v tpl=%v", tsESTree, sawImport, sawIdent, sawClass, sawTpl)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}

	jsxSrc := source("/typed.jsx", "const el = <p>a&amp;b\r\nc</p>;")
	for _, tc := range []struct {
		tsESTree bool
		wantText string
	}{
		{false, "a&b\nc"},
		{true, "a&b\r\nc"},
	} {
		if err := builder.WithTree(jsxSrc, TreeOptions{SourceType: "module", TSESTree: tc.tsESTree}, func(tree *Tree) {
			found := false
			var walk func(NodeID)
			walk = func(id NodeID) {
				if tree.Type(id) == typeJSXText {
					found = true
					v := tree.Field(id, valueField)
					if v.Kind != ValueString || v.Str != tc.wantText {
						t.Fatalf("TSESTree=%v JSXText.value = %+v, want %q", tc.tsESTree, v, tc.wantText)
					}
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
			if !found {
				t.Fatalf("TSESTree=%v missing JSXText node", tc.tsESTree)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}

	cjsSrc := source("/common.cjs", "module.exports = 1;")
	for _, tc := range []struct {
		tsESTree       bool
		wantSourceType string
	}{
		{false, "commonjs"},
		{true, "script"},
	} {
		if err := builder.WithTree(cjsSrc, TreeOptions{SourceType: "commonjs", TSESTree: tc.tsESTree}, func(tree *Tree) {
			v := tree.Field(tree.Root(), sourceTypeField)
			if v.Kind != ValueString || v.Str != tc.wantSourceType {
				t.Fatalf("TSESTree=%v Program.sourceType = %+v, want %q", tc.tsESTree, v, tc.wantSourceType)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTriggerKindsSoundness(t *testing.T) {
	corpus := map[string]string{
		"/js.js": `
			'use strict';
			with (obj) { debugger; ; }
			label: for (let i = 0; i < 1; i++) { if (i) continue label; else break label; }
			for (const k in obj) {}
			for await (const v of iter) {}
			while (a) {}
			do {} while (b);
			switch (x) { case 1: break; default: break; }
			try { throw new Error(); } catch (e) {} finally {}
			async function* gen(a = 1, ...rest) { yield await a; }
			const arrow = () => ({ a: 1, ...spread, m() {} });
			const arr = [1, , 2];
			const tpl = tag` + "`a${1}b`" + `;
			const lit = ` + "`plain`" + `;
			const u = typeof x + void y + delete z.a + ++i + i-- + (a ? b : c) + (a, b) + (a && b);
			a = 1;
			a?.b?.()!.c;
			import('mod');
			class C extends B { #p = 1; static { super.m(); } m() { return import.meta; } }
			import Def, * as NS from 'a' with { type: 'json' };
			import { x as y } from 'b';
			export { y as z } from 'b';
			export * as all from 'b';
			export default class {}
		`,
		"/ts.ts": `
			@dec abstract class AC<T extends string = string> extends Base<T> implements I<T> {
				abstract am(): void;
				abstract ap: number;
				abstract accessor aa: string;
				accessor acc = 1;
				readonly prop!: T;
				constructor(public p: number) {}
			}
			declare function df<T>(x: T): T;
			export interface I<T> extends Base<T> {
				readonly a?: T;
				m<U>(x: U): T;
				[k: string]: T;
				(x: number): void;
				new (x: number): I<T>;
			}
			export type Alias<T> = { -readonly [K in keyof T as K]-?: T[K] };
			type Kw = string | number | boolean | any | unknown | void | undefined | never | object | symbol | bigint | intrinsic | null;
			type Compound<T> = [label: T, T?, ...T[]] & (T extends infer U ? U[] : 'lit') & ` + "`a-${string}`" + ` & typeof ns.x & keyof T & this;
			type Fn = (x: unknown) => x is string;
			type Ctor = abstract new (x: number) => object;
			type Imp = import('pkg', { with: { 'resolution-mode': 'import' } }).X<string>;
			const importInstance = import<string>;
			const a = v as unknown as string;
			const b = v!;
			const c = v satisfies unknown;
			const d = <string>v;
			const inst = fn<string>;
			const enum CE { A, B = 1 }
			namespace A.B { export const x = 1; }
			import Eq = require('eq');
			export = Eq;
			export as namespace GlobalNS;
		`,
		"/jsdoc_types.ts": `
			type JSDocTypes = ?number | number! | *;
		`,
		"/jsx.tsx": `
			const el = <A.B ns:attr="v" {...spread}>text<>{val}{/* c */}</><self /></A.B>;
		`,
	}

	var builder Builder
	for path, text := range corpus {
		file := source(path, text)
		visitedKinds := make(map[ast.Kind]bool)
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if expression := utils.JSDocTypeCastExpression(node); expression != nil {
				visit(expression)
				return false
			}
			if utils.IsJSDocSyntaxNode(node) {
				return false
			}
			visitedKinds[node.Kind] = true
			node.ForEachChild(visit)
			return false
		}
		// Match internal/linter/linter.go: starts at file.Node.ForEachChild.
		file.Node.ForEachChild(visit)

		if err := builder.WithTree(file, TreeOptions{SourceType: "module"}, func(tree *Tree) {
			var check func(NodeID)
			check = func(id NodeID) {
				tid := tree.Type(id)
				if kinds, ok := TriggerKinds(tid); ok {
					matched := false
					for _, k := range kinds {
						if visitedKinds[k] {
							matched = true
							break
						}
					}
					if !matched {
						t.Errorf("%s: projected %s but none of its TriggerKinds %v were visited by linter traversal", path, tid, kinds)
					}
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					check(child)
					return false
				})
			}
			check(tree.Root())
		}); err != nil {
			t.Fatalf("%s: WithTree failed: %v", path, err)
		}
	}
}

func TestVisitorKeysMatchTypeScriptESLint(t *testing.T) {
	for name := range fallbackVisitorKeyTypes {
		if _, ok := typeIDs[name]; !ok {
			t.Fatalf("fallbackVisitorKeyTypes names unknown schema %s", name)
		}
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	// The go test result cache only tracks files and environment variables this
	// process reads under the module root, not reads made by the node
	// subprocess. Read frame-schema.ts here and pipe it to node, record every
	// node_modules entry node may resolve the packages from (before a possible
	// skip), and open the modules node loaded. Inputs reachable only outside the
	// repository (for example global Node folders) stay untracked; rerun with
	// -count=1 after changing those.
	packageDirectory, err := os.Getwd()
	if err != nil {
		t.Fatalf("locate visitor keys test: %v", err)
	}
	repositoryRoot := filepath.Clean(filepath.Join(packageDirectory, "..", "..", "..", ".."))
	schemaPath := filepath.Join(repositoryRoot, "packages", "rslint", "src", "languages", "js", "frame-schema.ts")
	schemaSource, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("reading frame-schema.ts failed: %v", err)
	}
	resolutionRoots := []string{
		packageDirectory,
		filepath.Join(repositoryRoot, "packages", "rslint"),
		filepath.Join(repositoryRoot, "packages", "rslint-test-tools"),
	}
	nodePackages := []string{"@typescript-eslint/visitor-keys", "typescript"}
	// NODE_OPTIONS changes how node runs; NODE_PATH, read here, adds lookup
	// directories.
	_ = os.Getenv("NODE_OPTIONS")
	moduleDirectories := nodeModuleDirectories(packageDirectory, repositoryRoot, resolutionRoots)
	recordNodeModuleEntries(moduleDirectories, nodePackages)
	script := `
const fs = require("fs");
const roots = process.argv.slice(1);
let vkPath, tsPath;
try {
  vkPath = require.resolve("@typescript-eslint/visitor-keys", { paths: roots });
  tsPath = require.resolve("typescript", { paths: roots });
} catch {
  process.exit(0);
}
const ts = require(tsPath);
const { outputText } = ts.transpileModule(fs.readFileSync(0, "utf8"), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 }
});
const mod = { exports: {} };
new Function("exports", "module", outputText)(mod.exports, mod);
const visitorKeys = require(vkPath).visitorKeys;
process.stdout.write(JSON.stringify({
  visitorKeys,
  fallbackChildKeys: mod.exports.FRAME_FALLBACK_CHILD_KEYS,
  loadedModules: Object.keys(require.cache)
}));
`
	command := exec.Command("node", append([]string{"-e", script}, resolutionRoots...)...)
	command.Stdin = bytes.NewReader(schemaSource)
	out, err := command.Output()
	if err != nil {
		t.Fatalf("loading visitor keys and frame-schema.ts failed: %v", err)
	}
	if len(out) == 0 {
		t.Skip("@typescript-eslint/visitor-keys or typescript not resolvable")
	}
	var payload struct {
		VisitorKeys       map[string][]string `json:"visitorKeys"`
		FallbackChildKeys map[string][]string `json:"fallbackChildKeys"`
		LoadedModules     []string            `json:"loadedModules"`
	}
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatal(err)
	}
	recordLoadedModules(t, repositoryRoot, moduleDirectories, nodePackages, payload.LoadedModules)
	if payload.FallbackChildKeys == nil {
		t.Fatal("missing FRAME_FALLBACK_CHILD_KEYS export")
	}
	for id := range schemas {
		name := schemas[id].name
		want, ok := payload.VisitorKeys[name]
		fallbackKeys, hasFallback := payload.FallbackChildKeys[name]
		if fallbackVisitorKeyTypes[name] {
			// Upstream builds these with deeplyCopy; ESLint's getKeys fallback
			// reaches exactly the schema fields that hold child nodes.
			if ok {
				t.Errorf("%s now has upstream visitor keys %v; drop the fallback", name, want)
			}
			if !hasFallback {
				t.Errorf("%s missing from Node FRAME_FALLBACK_CHILD_KEYS", name)
			} else if !slices.Equal(fallbackKeys, schemas[id].visitorKeys) {
				t.Errorf("%s fallback child keys: Node %v, Go %v", name, fallbackKeys, schemas[id].visitorKeys)
			}
			delete(payload.FallbackChildKeys, name)
			continue
		}
		if hasFallback {
			t.Errorf("%s has unexpected Node FRAME_FALLBACK_CHILD_KEYS entry %v", name, fallbackKeys)
		}
		if !ok {
			t.Fatalf("missing upstream visitor keys for %s", name)
		}
		if !slices.Equal(schemas[id].visitorKeys, want) {
			t.Errorf("%s visitorKeys = %v, want %v", name, schemas[id].visitorKeys, want)
		}
	}
	if len(payload.FallbackChildKeys) != 0 {
		t.Fatalf("Node FRAME_FALLBACK_CHILD_KEYS names unknown schemas: %v", payload.FallbackChildKeys)
	}
}

// nodeModuleDirectories lists the directories node searches for packages:
// node_modules under every root and its ancestors up to repositoryRoot, then
// each NODE_PATH entry (relative entries resolve against workingDirectory, the
// cwd node inherits).
func nodeModuleDirectories(workingDirectory, repositoryRoot string, roots []string) []string {
	seen := make(map[string]bool)
	var directories []string
	add := func(directory string) {
		if !seen[directory] {
			seen[directory] = true
			directories = append(directories, directory)
		}
	}
	for _, root := range roots {
		for directory := filepath.Clean(root); ; directory = filepath.Dir(directory) {
			add(filepath.Join(directory, "node_modules"))
			if directory == repositoryRoot || filepath.Dir(directory) == directory {
				break
			}
		}
	}
	for _, directory := range filepath.SplitList(os.Getenv("NODE_PATH")) {
		if directory == "" {
			continue
		}
		if !filepath.IsAbs(directory) {
			directory = filepath.Join(workingDirectory, directory)
		}
		add(filepath.Clean(directory))
	}
	return directories
}

// recordNodeModuleEntries stats each lookup directory (which may itself be a
// link to a shared installation), each package entry in it, and the
// package.json reached through that entry. go test records the stats as cache
// inputs, so installing, removing, or retargeting a package or node_modules
// link (or changing a manifest) invalidates a cached result, including a
// cached skip.
func recordNodeModuleEntries(directories, packages []string) {
	for _, directory := range directories {
		_, _ = os.Lstat(directory)
		for _, name := range packages {
			entry := filepath.Join(directory, filepath.FromSlash(name))
			_, _ = os.Lstat(entry)
			_, _ = os.Stat(filepath.Join(entry, "package.json"))
		}
	}
}

// recordLoadedModules opens every module node loaded (including the file that
// holds the visitor-key table), the package.json of each package on its path,
// and every node_modules and scope directory on its path below repositoryRoot.
// go test hashes opened directories by their entries, so editing a module or
// manifest, or retargeting any package link in the dependency chain,
// invalidates a cached result.
//
// node reports real paths, and go test ignores inputs outside the module
// root. Paths outside the repository are therefore mapped back through the
// in-repository lookup directories and package entries that link to them
// (such as node_modules symlinked to a shared installation), so go test reads
// the same files and links through repository paths.
func recordLoadedModules(t *testing.T, repositoryRoot string, directories, packages, modules []string) {
	t.Helper()
	type alias struct{ target, link string }
	var aliases []alias
	addAlias := func(link string) {
		if target, err := filepath.EvalSymlinks(link); err == nil && target != link {
			aliases = append(aliases, alias{target: target, link: link})
		}
	}
	// Prefer whole lookup directories: mapping through them also reaches the
	// dependency links inside a shared virtual store.
	for _, directory := range directories {
		addAlias(directory)
	}
	for _, directory := range directories {
		for _, name := range packages {
			addAlias(filepath.Join(directory, filepath.FromSlash(name)))
		}
	}
	within := func(path, directory string) (string, bool) {
		relative, err := filepath.Rel(directory, path)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", false
		}
		return relative, true
	}
	repositoryPath := func(path string) string {
		if _, ok := within(path, repositoryRoot); ok {
			return path
		}
		for _, alias := range aliases {
			if relative, ok := within(path, alias.target); ok {
				return filepath.Join(alias.link, relative)
			}
		}
		return path
	}

	opened := make(map[string]bool)
	open := func(path string) error {
		if opened[path] {
			return nil
		}
		opened[path] = true
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		return file.Close()
	}
	for _, module := range modules {
		module = repositoryPath(module)
		if err := open(module); err != nil {
			t.Fatalf("open module loaded by node: %v", err)
		}
		for directory := filepath.Dir(module); directory != repositoryRoot && filepath.Dir(directory) != directory; directory = filepath.Dir(directory) {
			parent := filepath.Dir(directory)
			if filepath.Base(parent) != "node_modules" && (!strings.HasPrefix(filepath.Base(parent), "@") || filepath.Base(filepath.Dir(parent)) != "node_modules") {
				continue
			}
			// directory is a package root (or a scope directory): record its
			// manifest, missing or not, and the listing that links to it.
			_ = open(filepath.Join(directory, "package.json"))
			_ = open(parent)
		}
	}
}

// TestEstreeImportBoundary ensures native Go rules stay on direct tsgo AST
// traversal: only internal/linter (JS plugin frames) and
// internal/rules/no_restricted_syntax (ESTree selectors) may import this
// package in production code.
func TestEstreeImportBoundary(t *testing.T) {
	const estreeImportPath = "github.com/web-infra-dev/rslint/internal/languages/js/estree"

	// go test runs in the package directory. Unlike runtime.Caller, this stays
	// absolute under -trimpath.
	packageDirectory, wdErr := os.Getwd()
	if wdErr != nil {
		t.Fatalf("locate boundary test: %v", wdErr)
	}
	repoRoot := filepath.Clean(filepath.Join(packageDirectory, "..", "..", "..", ".."))

	var violations []string
	for _, scanRoot := range []string{"cmd", "internal"} {
		absDir := filepath.Join(repoRoot, scanRoot)
		err := filepath.WalkDir(absDir, func(filePath string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				switch entry.Name() {
				case "testdata", "fixtures", "node_modules", ".git":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				return nil
			}
			relPath, err := filepath.Rel(repoRoot, filePath)
			if err != nil {
				return err
			}
			relPath = filepath.ToSlash(relPath)
			pkgPath := filepath.ToSlash(filepath.Dir(relPath))

			fileSet := token.NewFileSet()
			file, err := parser.ParseFile(fileSet, filePath, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				importPath, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if importPath != estreeImportPath {
					continue
				}
				if pkgPath != "internal/linter" && pkgPath != "internal/rules/no_restricted_syntax" {
					violations = append(violations, relPath+": unauthorized production import of internal/languages/js/estree")
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", scanRoot, err)
		}
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("estree import boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

func BenchmarkWithTreeWindow(b *testing.B) {
	cases := map[string]string{
		"ASCII":       strings.Repeat("function f(a) { return { value: a + 2, text: 'abc' }; }\n", 1000),
		"Unicode":     strings.Repeat("const café = { 字段: '\\uD800', text: '😃' };\n", 1000),
		"LongString":  "const text = '" + strings.Repeat("a", 1<<20) + "';",
		"LongUnicode": "const text = '" + strings.Repeat("世界😀", (1<<20)/10) + "';",
	}
	for name, text := range cases {
		file := source("/input.ts", text)
		for _, window := range []int{1, 32} {
			b.Run(fmt.Sprintf("%s/%d", name, window), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(text) * window))
				for b.Loop() {
					var builder Builder
					for range window {
						if err := builder.WithTree(file, TreeOptions{SourceType: "module"}, func(tree *Tree) {
							if tree.Root() == NoNode {
								b.Fatal("missing root")
							}
						}); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}
