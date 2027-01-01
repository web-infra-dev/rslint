package estree

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func source(path, text string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: tspath.RootedFilePath(path), PathKey: tspath.PathKey(path)}, text, core.GetScriptKindFromFileName(tspath.RootedFilePath(path)))
}

type nativeSyntaxState struct {
	kind       ast.Kind
	flags      ast.NodeFlags
	parent     *ast.Node
	start, end int
	children   []*ast.Node
}

func snapshotNativeSyntax(file *ast.SourceFile) map[*ast.Node]nativeSyntaxState {
	states := make(map[*ast.Node]nativeSyntaxState)
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		state := nativeSyntaxState{kind: node.Kind, flags: node.Flags, parent: node.Parent, start: node.Pos(), end: node.End()}
		node.ForEachChild(func(child *ast.Node) bool {
			state.children = append(state.children, child)
			return visit(child)
		})
		states[node] = state
		return false
	}
	visit(file.AsNode())
	return states
}

// fallbackVisitorKeyTypes lists ESTree types built by upstream's generic
// deeplyCopy conversion that have no canonical @typescript-eslint/visitor-keys
// entries. Checked by name so later canonical schemas can be appended freely.
var fallbackVisitorKeyTypes = map[string]bool{
	"TSImportKeyword":        true,
	"TSJSDocAllType":         true,
	"TSJSDocNullableType":    true,
	"TSJSDocNonNullableType": true,
}

func TestSchemaMatchesNodeDecoder(t *testing.T) {
	data, err := os.ReadFile("../../../../packages/rslint/src/languages/js/frame-schema.ts")
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(data, []byte("= [")) + 2
	if start < 2 {
		t.Fatal("missing Node schema table")
	}
	end := bytes.Index(data[start:], []byte(";")) + start
	text := strings.ReplaceAll(string(data[start:end]), "'", "\"")
	text = regexp.MustCompile(`,\s*]`).ReplaceAllString(text, "]")
	var actual [][]json.RawMessage
	if err := json.Unmarshal([]byte(text), &actual); err != nil {
		t.Fatal(err)
	}
	if len(actual) != len(schemas) {
		t.Fatalf("schema count %d != %d", len(actual), len(schemas))
	}
	for index, schema := range schemas {
		var name string
		var fields []string
		if err := json.Unmarshal(actual[index][0], &name); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(actual[index][1], &fields); err != nil {
			t.Fatal(err)
		}
		if name != schema.name || !reflect.DeepEqual(fields, schema.fields) {
			t.Fatalf("schema %d drifted: %s %v", index, name, fields)
		}
	}
}

// frameVisitorKeysPath records every schema's child keys and the fallback
// types for packages/rslint/tests/languages/js/visitor-keys.test.ts, which
// checks them against @typescript-eslint/visitor-keys and
// FRAME_FALLBACK_CHILD_KEYS. Comparing with npm packages on the JavaScript
// side keeps every input of this test in the repository, where the go test
// result cache tracks it.
const frameVisitorKeysPath = "testdata/frame_visitor_keys.json"

type frameVisitorKeys struct {
	FallbackTypes []string            `json:"fallbackTypes"`
	VisitorKeys   map[string][]string `json:"visitorKeys"`
}

func TestSchemaVisitorKeysMatchNodeContract(t *testing.T) {
	want := frameVisitorKeys{
		FallbackTypes: []string{},
		VisitorKeys:   make(map[string][]string, len(schemas)),
	}
	for name := range fallbackVisitorKeyTypes {
		if _, ok := typeIDs[name]; !ok {
			t.Fatalf("fallbackVisitorKeyTypes names unknown schema %s", name)
		}
		want.FallbackTypes = append(want.FallbackTypes, name)
	}
	slices.Sort(want.FallbackTypes)
	for id := range schemas {
		want.VisitorKeys[schemas[id].name] = append([]string{}, schemas[id].visitorKeys...)
	}
	if os.Getenv("RSLINT_UPDATE_VISITOR_KEYS") != "" {
		data, err := json.MarshalIndent(want, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(frameVisitorKeysPath, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(frameVisitorKeysPath)
	if err != nil {
		t.Fatal(err)
	}
	var got frameVisitorKeys
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(got, want) {
		return
	}
	var drift []string
	if !slices.Equal(got.FallbackTypes, want.FallbackTypes) {
		drift = append(drift, fmt.Sprintf("fallbackTypes = %v, want %v", got.FallbackTypes, want.FallbackTypes))
	}
	for name, keys := range want.VisitorKeys {
		if gotKeys, ok := got.VisitorKeys[name]; !ok || !slices.Equal(gotKeys, keys) {
			drift = append(drift, fmt.Sprintf("%s = %v, want %v", name, gotKeys, keys))
		}
	}
	for name := range got.VisitorKeys {
		if _, ok := want.VisitorKeys[name]; !ok {
			drift = append(drift, name+" is not a schema")
		}
	}
	slices.Sort(drift)
	t.Fatalf("%s drifted from the Go schemas:\n%s\nregenerate it with RSLINT_UPDATE_VISITOR_KEYS=1 go test ./internal/languages/js/estree -run '^TestSchemaVisitorKeysMatchNodeContract$' && pnpm exec rs fmt internal/languages/js/estree/testdata/frame_visitor_keys.json", frameVisitorKeysPath, strings.Join(drift, "\n"))
}

func TestSupportedSyntaxAndFrameOwnership(t *testing.T) {
	t.Run("shebang trivia is projected as comment kind 2 with UTF-16 range", func(t *testing.T) {
		file := source("/cli.js", "#!/usr/bin/env node 😀\n// trailing\nconst x = 1;\n")
		var offsets utf16Offsets
		offsets.reset(context.Background(), file.Text())
		_, comments := scanTokensAndCommentsInto(context.Background(), scanner.NewScanner(), file, false, offsets, nil, nil, nil, maxWireFrameSize)
		if len(comments) != 2 {
			t.Fatalf("comments = %#v, want 2 (shebang + line)", comments)
		}
		// "#!/usr/bin/env node 😀" is 20 ASCII code units + 2 UTF-16 surrogate code units = 22.
		if comments[0] != (projectedComment{kind: 2, start: 0, end: 22}) {
			t.Fatalf("shebang comment = %+v, want {kind:2 start:0 end:22}", comments[0])
		}
		if comments[1].kind != 0 || comments[1].start != 23 {
			t.Fatalf("trailing comment = %+v, want kind=0 start=23", comments[1])
		}
		for _, tc := range []struct {
			name    string
			src     string
			wantEnd uint32
		}{
			{name: "crlf", src: "#!/usr/bin/env node\r\nconst x = 1;\n", wantEnd: 19},
			{name: "eof-only", src: "#!/usr/bin/env node", wantEnd: 19},
			{name: "empty", src: "#!\n", wantEnd: 2},
			{name: "ends-with-star-slash", src: "#!/usr/bin/env node */\nconst x = 1;\n", wantEnd: 22},
		} {
			f := source("/"+tc.name+".js", tc.src)
			offsets.reset(context.Background(), f.Text())
			_, c := scanTokensAndCommentsInto(context.Background(), scanner.NewScanner(), f, false, offsets, nil, nil, nil, maxWireFrameSize)
			if len(c) != 1 || c[0] != (projectedComment{kind: 2, start: 0, end: tc.wantEnd}) {
				t.Fatalf("%s: comments = %#v, want [{kind:2 start:0 end:%d}]", tc.name, c, tc.wantEnd)
			}
		}
	})
	t.Run("token covers preserve source order and repeated positions", func(t *testing.T) {
		file := source("/covers.ts", "first; second;")
		covers := []tokenCover{
			{start: 7, end: 13, kind: ast.KindIdentifier, typeCode: tokenJSXIdentifier},
			{start: 0, end: 5, kind: ast.KindIdentifier, typeCode: tokenIdentifier},
			{start: 7, end: 13, kind: ast.KindIdentifier, typeCode: tokenKeyword},
		}
		var offsets utf16Offsets
		offsets.reset(context.Background(), file.Text())
		tokens, _ := scanTokensAndCommentsInto(context.Background(), scanner.NewScanner(), file, true, offsets, covers, nil, nil, maxWireFrameSize)
		if len(tokens) != 4 || tokens[0].typeCode != tokenIdentifier || tokens[2].typeCode != tokenKeyword {
			t.Fatalf("token cover precedence changed: %v", tokens)
		}
	})
	cases := map[string]string{
		"/basic.js":     "'use strict'; const [, value = fallback, ...rest] = tuple; ({ value = 1, ...other } = input); (a?.b).c; a?.b.c?.();",
		"/functions.js": "async function* f(...items) { yield* items; } const o = { get x() { return 1 }, set x(v) {}, async f(v) { return v } };",
		"/templates.js": "const x = `a${ `b${c}` }d`; tag`\\unicode`; const r = /a[\\/]/giu; const n = 0x20000000000001; const b = 0x10n; const s = '\\uD800';",
		"/control.js":   "outer: for (let i = 0; i < 2; i++) { if (i) continue outer; } try { throw 1 } catch ({a}) { while (a) break; } finally {} switch(x) { case 1: break; default: break; }",
		"/class.ts":     "@deco abstract class C<T> extends Base<T> implements I<T> { abstract f(x?: T): T; accessor x = 1; readonly y!: T; constructor(public a: T) {} static { init() } }",
		"/types.ts":     "export interface I<T extends string = string> extends Base<T> { readonly x?: T; f<U>(x: U): T; [key: string]: T; new(x: T): I<T> } type A<T> = { -readonly [K in keyof T as K]-?: T[K] }; type B = (x: number) => string; type C = [a: string, ...rest: number[]]; type D<T> = T extends infer U ? U : never;",
		"/modules.ts":   "import type { Foo as F } from 'a'; export type { F }; export * as ns from 'a'; export as namespace N; import X = require('x'); export = X; namespace A.B { export const x = 1 } enum E { A, B = 2 }",
		"/jsx.tsx":      "const x = <A.B ns:x='&amp;amp;' {...p}>x\r\ny&amp;{/* hi */}{value}<><input /></></A.B>;",
		"/jsdoc.js":     "/** @template T\n * @this {Object}\n * @param {string} x\n * @returns {number} */ function f(x) { return 1 } /** @type {number} */ (value); /** @satisfies {string} */ (other);",
		"/unicode.tsx":  "/* 世界😀 */ const café = <A 字段='😃'>{`世界${value}`}</A>; const lone = '\\uD800';",
		"/trivia.js":    "/*" + strings.Repeat("x", 128) + "*/ value.first.second;",
	}
	var builder Builder
	for path, text := range cases {
		t.Run(path, func(t *testing.T) {
			file := source(path, text)
			original := snapshotNativeSyntax(file)
			data, err := builder.Build(context.Background(), file, Options{SourceType: "module"})
			if err != nil {
				t.Fatal(err)
			}
			if file.Text() != text || !reflect.DeepEqual(original, snapshotNativeSyntax(file)) {
				t.Fatal("projection changed native source syntax")
			}
			saved := bytes.Clone(data)
			if builder.p.file != nil || builder.p.text != "" || builder.p.sourceType != "" || len(builder.p.offsets.entries) != 0 || len(builder.p.stringIDs) != 0 || builder.p.triviaStarts != nil {
				t.Fatal("builder retained source graph")
			}
			assertClearedProjectionStrings(t, &builder)
			builder.Reset()
			if len(builder.p.stringIDs) != 0 || len(builder.p.tokenCovers) != 0 || builder.p.scan.Text() != "" {
				t.Fatal("reset builder retained source indexes")
			}
			next, err := builder.Build(context.Background(), source("/next.js", "next()"), Options{SourceType: "script"})
			if err != nil {
				t.Fatal(err)
			}
			next[len(next)-1] ^= 1
			if !bytes.Equal(data, saved) {
				t.Fatal("builder output aliases reusable scratch")
			}
			if !bytes.HasSuffix(data, []byte(text)) {
				t.Fatal("frame source changed")
			}
		})
	}
}

func TestProjectionExpressionChains(t *testing.T) {
	const count = 6000
	for _, fixture := range []struct {
		name, text, wrapper string
		maxListWords        int
	}{
		{"comma", strings.Repeat("a,", count-1) + "a;", "SequenceExpression", count + 8},
		{"optional", "a" + strings.Repeat("?.b", count) + ";", "ChainExpression", 8},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var builder Builder
			data, err := builder.Build(context.Background(), source("/chain.js", fixture.text), Options{SourceType: "module"})
			if err != nil {
				t.Fatal(err)
			}
			wrappers := 0
			for _, node := range builder.p.nodes {
				if node.typeID == typeIDs[fixture.wrapper] {
					wrappers++
				}
			}
			if wrappers != 1 || len(builder.p.lists) > fixture.maxListWords {
				t.Fatalf("chain retained intermediate records: wrappers=%d, list words=%d", wrappers, len(builder.p.lists))
			}
			t.Logf("source=%d bytes, frame=%d bytes, nodes=%d, list words=%d", len(fixture.text), len(data), len(builder.p.nodes), len(builder.p.lists))
		})
	}
}

func TestProjectionCancellationAndFailure(t *testing.T) {
	var builder Builder
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if data, err := builder.Build(ctx, source("/file.ts", "const x = 1"), Options{SourceType: "module"}); data != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled build = %v/%v", data, err)
	}
	for _, mode := range []string{"panic", "error", "cancel"} {
		t.Run("allocator "+mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			allocErr := errors.New("output allocator error")
			var data []byte
			var err error
			var panicked any
			func() {
				defer func() { panicked = recover() }()
				data, err = builder.BuildInto(ctx, source("/file.ts", "const text = 'staged string';"), Options{SourceType: "module"}, func(size int) ([]byte, error) {
					switch mode {
					case "panic":
						panic("output allocator failure")
					case "error":
						return nil, allocErr
					default:
						cancel()
						return make([]byte, size), nil
					}
				})
			}()
			switch mode {
			case "panic":
				if panicked != "output allocator failure" {
					t.Fatalf("allocator panic = %v, want re-panicked sentinel", panicked)
				}
			case "error":
				if data != nil || !errors.Is(err, allocErr) {
					t.Fatalf("allocator error = %v/%v, want %v", data, err, allocErr)
				}
			case "cancel":
				if data != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("allocator cancel = %v/%v, want context.Canceled", data, err)
				}
			}
			assertClearedProjectionStrings(t, &builder)
		})
	}
	t.Run("nil context", func(t *testing.T) {
		// Cover both UTF-16 offset indexing (multi-byte runes) and token scanning (>1024 tokens).
		code := "const café = '世界😀';\n" + strings.Repeat("const a = 1 + 2;\n", 200)
		//nolint:staticcheck // Deliberately testing nil context tolerance.
		data, err := builder.Build(nil, source("/nil-ctx.ts", code), Options{SourceType: "module"})
		if err != nil || len(data) == 0 {
			t.Fatalf("Build(nil ctx) = (%d bytes, %v), want valid frame", len(data), err)
		}
	})
	t.Run("unexpected runtime panic propagates", func(t *testing.T) {
		var panicked any
		func() {
			defer func() { panicked = recover() }()
			_, _ = builder.Build(context.Background(), nil, Options{SourceType: "module"})
		}()
		if panicked == nil {
			t.Fatal("expected nil SourceFile dereference to panic instead of returning a projection error")
		}
		assertClearedProjectionStrings(t, &builder)
	})
	t.Run("cancel while encoding strings", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		probe := &cancelOnProjectionCheck{Context: ctx, cancel: cancel, remaining: 1 << 30}
		text := "const text = '" + strings.Repeat(`\u4e16\u754c\uD83D\uDE00`, 8192) + "';"
		data, err := builder.BuildInto(probe, source("/file.ts", text), Options{SourceType: "module"}, func(size int) ([]byte, error) {
			probe.remaining = 8
			return make([]byte, size), nil
		})
		if data != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("string encoding cancellation = %v/%v", data, err)
		}
		assertClearedProjectionStrings(t, &builder)
	})
	file := source("/file.ts", "const x = 1")
	file.Statements.Nodes[0].Kind = ast.KindUnknown
	if data, err := builder.Build(context.Background(), file, Options{SourceType: "module"}); data != nil || err == nil {
		t.Fatal("unsupported syntax became a successful tree")
	}
	if data, err := builder.Build(context.Background(), source("/file.ts", "const x = 1"), Options{SourceType: "commonjs", HasBOM: true}); err != nil || binary.LittleEndian.Uint32(data) != frameFlagHasBOM|frameFlagStrictPostOrder {
		t.Fatal("builder cannot recover after a failure")
	}
	for _, after := range []int{2, 5, 12} {
		ctx, cancel := context.WithCancel(context.Background())
		ctx = &cancelOnProjectionCheck{Context: ctx, cancel: cancel, remaining: after}
		file := source("/file.ts", strings.Repeat("const value = { key: 'text' };\n", 500))
		data, err := builder.Build(ctx, file, Options{SourceType: "module"})
		cancel()
		if data != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-projection cancellation at %d = %v/%v", after, data, err)
		}
		if builder.p.file != nil || builder.p.ctx != nil || builder.p.text != "" || len(builder.p.offsets.entries) != 0 || len(builder.p.stringIDs) != 0 || len(builder.p.tokenCovers) != 0 || len(builder.p.stringSrcOffsets) != 0 {
			t.Fatal("canceled projection retained generation references")
		}
		assertClearedProjectionStrings(t, &builder)
	}
}

// assertTokenBoundaries checks that every token whose boundaries the scanner
// cannot recover by itself (templates, regexps, JSX text, compound '>'
// operators and split JSDoc '*' / '?' prefixes) keeps its syntax span in
// the projected token stream, including tokens inside subtrees omitted from the
// ESTree. Inputs must be ASCII.
func assertTokenBoundaries(t *testing.T, builder *Builder, file *ast.SourceFile) {
	t.Helper()
	ends := make(map[uint32]uint32, len(builder.tokens))
	for _, token := range builder.tokens {
		ends[token.start] = token.end
	}
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if node.Flags&(ast.NodeFlagsJSDoc|ast.NodeFlagsReparsed) == 0 {
			start := -1
			wantEnd := node.End()
			switch node.Kind {
			case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
				start = node.Pos()
			case ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
				ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail,
				ast.KindGreaterThanEqualsToken, ast.KindGreaterThanGreaterThanToken,
				ast.KindGreaterThanGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanEqualsToken,
				ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
				start = scanner.GetTokenPosOfNode(node, file, false)
			case ast.KindJSDocAllType:
				start = scanner.SkipTrivia(file.Text(), node.Pos())
				wantEnd = start + 1
			case ast.KindJSDocNullableType:
				if operand := node.Type(); operand == nil || operand.Pos() != node.Pos() {
					start = scanner.SkipTrivia(file.Text(), node.Pos())
					wantEnd = start + 1
				}
			}
			if start >= 0 {
				if end, ok := ends[uint32(start)]; !ok || end != uint32(wantEnd) {
					t.Errorf("%s: %s [%d,%d] has projected token end %d (present %v); tokens %v",
						file.FileName(), node.Kind, start, wantEnd, end, ok, builder.tokens)
				}
			}
		}
		node.ForEachChild(visit)
		return false
	}
	file.AsNode().ForEachChild(visit)
}

func TestSourceAuthoredTypeSyntaxProjection(t *testing.T) {
	var builder Builder
	postfixField, _ := FieldIDByName("postfix")
	typeAnnotationField, _ := FieldIDByName("typeAnnotation")
	sourceField, _ := FieldIDByName("source")
	expressionField, _ := FieldIDByName("expression")

	type nodeWant struct {
		typeID     TypeID
		start, end int
		postfix    int // -1: no postfix field, 0: false, 1: true
		annotation [2]int
	}
	for _, tc := range []struct {
		path string
		text string
		want []nodeWant
	}{
		{"/prefix_nullable.ts", "type T = ?number;", []nodeWant{{typeTSJSDocNullableType, 9, 16, 0, [2]int{9, 16}}}},
		// Upstream's annotation starts one code unit before the operand's full
		// start, which is the '=' token for a postfix operator.
		{"/postfix_nullable.ts", "type T = number?;", []nodeWant{{typeTSJSDocNullableType, 9, 16, 1, [2]int{7, 15}}}},
		{"/prefix_non_nullable.ts", "type T = !number;", []nodeWant{{typeTSJSDocNonNullableType, 9, 16, 0, [2]int{9, 16}}}},
		{"/postfix_non_nullable.ts", "type T = number!;", []nodeWant{{typeTSJSDocNonNullableType, 9, 16, 1, [2]int{7, 15}}}},
		{"/nested_nullable.ts", "type T = ??number;", []nodeWant{
			{typeTSJSDocNullableType, 9, 17, 0, [2]int{9, 17}},
			{typeTSJSDocNullableType, 10, 17, 0, [2]int{10, 17}},
		}},
		{"/comment_nested_nullable.ts", "type T = /*c*/ ??number;", []nodeWant{
			{typeTSJSDocNullableType, 9, 23, 0, [2]int{15, 23}},
			{typeTSJSDocNullableType, 16, 23, 0, [2]int{16, 23}},
		}},
		{"/all_type.ts", "type T = *;", []nodeWant{{typeTSJSDocAllType, 9, 10, -1, [2]int{}}}},
		// The projection follows tsgo's tree. tsgo binds a prefix operand with
		// parseTypeOperatorOrHigher; TypeScript 6 (upstream) takes a whole type
		// after `?` ([9,25] here) and only a non-array type after `!`.
		{"/prefix_nullable_union.ts", "type T = ?number | string;", []nodeWant{{typeTSJSDocNullableType, 9, 16, 0, [2]int{9, 16}}}},
		{"/prefix_non_nullable_array.ts", "type T = !number[];", []nodeWant{{typeTSJSDocNonNullableType, 9, 18, 0, [2]int{9, 18}}}},
		{"/all_type_initializer.ts", "function f(x: *= 1) {}", []nodeWant{{typeTSJSDocAllType, 14, 15, -1, [2]int{}}}},
		{"/comment_all_type_initializer.ts", "function f(x: /*c*/ *=1) {}", []nodeWant{{typeTSJSDocAllType, 14, 21, -1, [2]int{}}}},
		{"/annotation.ts", "let x: ?string = null;", []nodeWant{{typeTSJSDocNullableType, 7, 14, 0, [2]int{7, 14}}}},
		{"/type_argument.ts", "invoke<?number>();", []nodeWant{{typeTSJSDocNullableType, 7, 14, 0, [2]int{7, 14}}}},
		{"/import_keyword.ts", "const f = import<T>;", []nodeWant{{typeTSImportKeyword, 10, 16, -1, [2]int{}}}},
		{"/import_name.ts", "type T = import(Name);", []nodeWant{{typeTSImportType, 9, 21, -1, [2]int{}}}},
		{"/import_paren_name.ts", "type T = import((Name)).Foo<string>;", []nodeWant{{typeTSImportType, 9, 35, -1, [2]int{}}}},
		{"/import_template.ts", "type T = import(`a${string}b`); const after = `c`; // comment", []nodeWant{{typeTSImportType, 9, 30, -1, [2]int{}}}},
		{"/import_nested_nullable.ts", "type T = import(??number);", []nodeWant{{typeTSImportType, 9, 25, -1, [2]int{}}}},
		{"/import_template_spans.ts", "type T = typeof import(`a${A}m${B}z`).X; const r = /x`y/;", []nodeWant{{typeTSImportType, 16, 39, -1, [2]int{}}}},
		{"/import_call_type_arguments.ts", "const p = import<`a${string}b`>('m'); const r = /`/;", nil},
	} {
		file := source(tc.path, tc.text)
		if diagnostics := file.Diagnostics(); len(diagnostics) != 0 {
			t.Fatalf("%s: tsgo reported syntax errors", tc.path)
		}
		data, err := builder.Build(context.Background(), file, Options{SourceType: "module"})
		if err != nil {
			t.Fatalf("%s: Build failed: %v", tc.path, err)
		}
		assertTokenBoundaries(t, &builder, file)
		tree := frameTree(&builder, data)
		var found []nodeWant
		visited := 0
		var walk func(NodeID)
		walk = func(id NodeID) {
			visited++
			typeID := tree.Type(id)
			if fallbackVisitorKeyTypes[typeID.String()] || typeID == typeTSImportType {
				r := tree.Range(id)
				got := nodeWant{typeID, r.Pos(), r.End(), -1, [2]int{}}
				if postfix := tree.Field(id, postfixField); postfix.Kind == ValueBool {
					got.postfix = 0
					if postfix.Bool {
						got.postfix = 1
					}
				}
				if annotation := tree.Field(id, typeAnnotationField); annotation.Kind == ValueNode {
					if tree.Type(annotation.Node) != typeTSTypeAnnotation || tree.Parent(annotation.Node) != id {
						t.Errorf("%s: %s.typeAnnotation is %s", tc.path, typeID, tree.Type(annotation.Node))
					}
					ar := tree.Range(annotation.Node)
					got.annotation = [2]int{ar.Pos(), ar.End()}
				}
				if typeID == typeTSImportType {
					if source := tree.Field(id, sourceField); source.Kind != ValueUndefined {
						t.Errorf("%s: TSImportType.source = %+v, want undefined", tc.path, source)
					}
				}
				if typeID == typeTSImportKeyword {
					parent := tree.Parent(id)
					if tree.Type(parent) != typeTSInstantiationExpression || tree.Field(parent, expressionField).Node != id {
						t.Errorf("%s: TSImportKeyword parent = %s", tc.path, tree.Type(parent))
					}
				}
				found = append(found, got)
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
		if !reflect.DeepEqual(found, tc.want) {
			t.Errorf("%s: projected %+v, want %+v", tc.path, found, tc.want)
		}
		// Omitted import() arguments only record token covers.
		if visited != tree.NodeCount() {
			t.Errorf("%s: %d of %d nodes are unreachable", tc.path, tree.NodeCount()-visited, tree.NodeCount())
		}

		// The native walker skips JSDoc kinds, so the selector tree omits them
		// (and everything beneath them) while keeping the rest of the file.
		if err := builder.WithTree(file, TreeOptions{SourceType: "module"}, func(tree *Tree) {
			var walk func(NodeID)
			walk = func(id NodeID) {
				switch typeID := tree.Type(id); typeID {
				case typeTSJSDocAllType, typeTSJSDocNullableType, typeTSJSDocNonNullableType:
					t.Errorf("%s: tree mode projected %s", tc.path, typeID)
				}
				tree.ForEachChild(id, func(child NodeID) bool {
					walk(child)
					return false
				})
			}
			walk(tree.Root())
		}); err != nil {
			t.Fatalf("%s: WithTree failed: %v", tc.path, err)
		}
	}

	// JavaScript omits every type position; the same syntax must not abort
	// the frame, must not become reachable, and must keep its tokens intact.
	for _, text := range []string{
		"type T = ?`a${string}b`; const s = `c`;",
		"type T = *; type U = number!;",
		"type T = ??number; function f(x: *=1) {}",
		"type T = /*c*/ ??number; function f(x: /*c*/ *=1) {}",
		"type T = import(`a${string}b`); const s = `c`;",
		"let x: ?`a${string}b` = null; const s = `c`;",
		"function f<T extends `a${string}`>(x: `b${T}`): `c${T}` {} const s = `d${1}`;",
		// A source-authored JSDoc type after as/satisfies looks like a JSDoc
		// cast and is dropped with its wrapper.
		"const y = x as ?`a${T}`; const z = `t${1}`;",
		"const y = x satisfies `a${T}`!; const z = `t${1}`;",
	} {
		file := source("/file.js", text)
		data, err := builder.Build(context.Background(), file, Options{SourceType: "module"})
		if err != nil {
			t.Fatalf("JS %q: Build failed: %v", text, err)
		}
		assertTokenBoundaries(t, &builder, file)
		tree := frameTree(&builder, data)
		var walk func(NodeID)
		walk = func(id NodeID) {
			if typeID := tree.Type(id); fallbackVisitorKeyTypes[typeID.String()] || typeID == typeTSImportType {
				t.Errorf("JS %q: %s is reachable", text, typeID)
			}
			tree.ForEachChild(id, func(child NodeID) bool {
				walk(child)
				return false
			})
		}
		walk(tree.Root())
	}
}

// frameTree views the records of the builder's last successful Build as a
// Tree. Build clears projected strings, so callers read structure, ranges and
// non-string scalars only.
func frameTree(builder *Builder, data []byte) *Tree {
	p := &builder.p
	root := NodeID(binary.LittleEndian.Uint32(data[4:]))
	p.linkTree(root)
	return &Tree{root: root, nodes: p.nodes, values: p.values, lists: p.lists, numbers: p.numbers, links: p.links}
}

func TestProjectionStringEncoding(t *testing.T) {
	cases := []struct {
		text  string
		units []uint16
	}{
		{"", nil},
		{"abc", []uint16{'a', 'b', 'c'}},
		{"世界", []uint16{0x4e16, 0x754c}},
		{"😀", []uint16{0xd83d, 0xde00}},
		{"\xed\xa0\x80", []uint16{0xd800}},
		{"\xed\xb0\x80", []uint16{0xdc00}},
		{"\xed\xa0\x80\xed\xb0\x80", []uint16{0xd800, 0xdc00}},
		{"\xff", []uint16{0xfffd}},
		{strings.Repeat("a", 4095) + "😀\xed\xa0\x80世界", append(slices.Repeat([]uint16{'a'}, 4095), 0xd83d, 0xde00, 0xd800, 0x4e16, 0x754c)},
	}
	for _, test := range cases {
		t.Run(fmt.Sprintf("%x", test.text[:min(len(test.text), 32)]), func(t *testing.T) {
			p := estreeProjector{ctx: context.Background(), stringIDs: make(map[string]uint32)}
			value := p.stringValue(test.text)
			data := bytes.Repeat([]byte{0xff}, p.stringBytes)
			p.encodeStrings(data)
			if value != taggedValue(tagString, 0) || int(binary.LittleEndian.Uint32(data)) != len(test.units) {
				t.Fatal("encoded string length or tag changed")
			}
			for index, expected := range test.units {
				if actual := binary.LittleEndian.Uint16(data[4+index*2:]); actual != expected {
					t.Fatalf("unit %d: got %x, want %x", index, actual, expected)
				}
			}
			if p.stringBytes%4 != 0 || p.stringValue(test.text) != value || len(p.strings) != 1 {
				t.Fatal("string alignment or deduplication changed")
			}
			for _, padding := range data[4+len(test.units)*2:] {
				if padding != 0 {
					t.Fatal("string alignment retained previous output bytes")
				}
			}
			if next := p.stringValue("next:" + test.text); next != taggedValue(tagString, 1) || p.stringValue(test.text) != value {
				t.Fatal("string references must be sequential IDs independent of record byte size")
			}
		})
	}
}

func TestProjectionOwnsUTF16Offsets(t *testing.T) {
	var offsets utf16Offsets
	texts := []string{"", "ASCII", "aé世界😀z", "a\xed\xa0\x80b\xff", strings.Repeat("é", 1000), strings.Repeat("世界😀", 1000), "ASCII again"}
	allBytes := make([]byte, 256)
	for index := range allBytes {
		allBytes[index] = byte(index)
	}
	texts = append(texts, string(allBytes))
	// Exercise scalar ends at and around every block boundary, including WTF-8
	// and invalid bytes, with ASCII gaps that must preserve the prefix delta.
	for padding := range 130 {
		texts = append(texts, strings.Repeat("a", padding)+"é世😀\xed\xa0\x80\xff"+strings.Repeat("z", 130)+"é😀")
	}
	for _, text := range texts {
		offsets.reset(context.Background(), text)
		native := ast.ComputePositionMap(text)
		for index := -1; index <= len(text)+1; index++ {
			if got, want := offsets.At(index), uint32(native.UTF8ToUTF16(index)); got != want {
				t.Fatalf("offset %d = %d, want %d", index, got, want)
			}
		}
	}
	file := source("/offsets.ts", "const 世界 = '😀';")
	cache := reflect.ValueOf(file).Elem().FieldByName("positionMap")
	if !cache.IsNil() {
		t.Fatal("fixture already populated the native position cache")
	}
	var builder Builder
	if _, err := builder.Build(context.Background(), file, Options{SourceType: "module"}); err != nil {
		t.Fatal(err)
	}
	if !cache.IsNil() {
		t.Fatal("plugin projection populated the native position cache")
	}
	if len(builder.p.offsets.entries) != 0 {
		t.Fatal("finished projection retained active offsets")
	}

	text := strings.Repeat("世界😀", 1<<18)
	offsets.reset(context.Background(), text)
	// A tiny syntax tree containing a large Unicode literal must not require
	// several times the source size just for its private offset index.
	if bytes := uintptr(cap(offsets.entries)) * reflect.TypeFor[utf16Offset]().Size(); bytes > uintptr(len(text)) {
		t.Fatalf("dense Unicode index exceeds source size: %d > %d", bytes, len(text))
	}
}

func TestProjectionSourceStringEncoding(t *testing.T) {
	text := strings.Repeat("prefix", 3) + "世界😀source text" + strings.Repeat("suffix", 3)
	value := text[18 : len(text)-18]
	for _, aliased := range []bool{true, false} {
		t.Run(strconv.FormatBool(aliased), func(t *testing.T) {
			input := value
			if !aliased {
				input = strings.Clone(value)
			}
			p := estreeProjector{ctx: context.Background(), text: text, stringIDs: make(map[string]uint32)}
			id := p.stringValue(input)
			data := make([]byte, p.stringBytes)
			p.encodeStrings(data)
			encoded := binary.LittleEndian.Uint32(data)
			if aliased {
				if len(data) != 8 || encoded != ^uint32(len(value)) || binary.LittleEndian.Uint32(data[4:]) != 18 {
					t.Fatalf("source span changed: %x", data)
				}
			} else if encoded>>31 != 0 || encoded != uint32(ecmascript.StringCodeUnitCount(value)) {
				t.Fatal("independent values must retain UTF-16 encoding")
			}
			if id != p.stringValue(strings.Clone(value)) || len(p.strings) != 1 {
				t.Fatal("representation changed string deduplication")
			}
			p.clearSource()
			if p.text != "" || len(p.strings) != 0 || len(p.stringIDs) != 0 {
				t.Fatal("source spans retained source references")
			}
		})
	}
	p := estreeProjector{text: text}
	if _, ok := p.sourceStringOffset(text[19:22]); ok {
		t.Fatal("partial UTF-8 scalars cannot use source spans")
	}
}

func TestProjectionScratchResetDropsLargeBuffers(t *testing.T) {
	t.Run("evicts large columns without discarding small ones", func(t *testing.T) {
		builder := Builder{p: estreeProjector{
			nodes:  make([]nodeRecord, 0, 1<<19),
			values: make([]uint32, 0, 128),
			lists:  make([]uint32, 0, 64),
		}}
		builder.Reset()
		if cap(builder.p.nodes) != 0 || cap(builder.p.values) != 128 || cap(builder.p.lists) != 64 {
			t.Fatal("one oversized column discarded unrelated small scratch")
		}
	})
	t.Run("clears scanner state and bounds dictionary reuse", func(t *testing.T) {
		var builder Builder
		if _, err := builder.Build(context.Background(), source("/small.ts", "// @ts-ignore\nconst value = 0xabcdef;"), Options{SourceType: "module"}); err != nil {
			t.Fatal(err)
		}
		index := builder.p.stringIDs
		builder.Reset()
		if builder.p.scan.Text() != "" || builder.p.scan.TokenValue() != "" || len(builder.p.scan.CommentDirectives()) != 0 || len(index) != 0 {
			t.Fatal("scratch retained scanner or dictionary source references")
		}
		builder.p.stringIDs["reuse probe"] = 1
		if _, ok := index["reuse probe"]; !ok {
			t.Fatal("small cleared dictionary was not reused")
		}
		delete(builder.p.stringIDs, "reuse probe")
		var text strings.Builder
		for index := range 4100 {
			fmt.Fprintf(&text, "name%d;", index)
		}
		if _, err := builder.Build(context.Background(), source("/dictionary.ts", text.String()), Options{SourceType: "module"}); err != nil {
			t.Fatal(err)
		}
		builder.Reset()
		if builder.p.stringIDs != nil || len(index) != 0 {
			t.Fatal("oversized dictionary survived reset")
		}
	})
	text := strings.Repeat("const value = { key: 'text' };\n", 20_000)
	var builder Builder
	data, err := builder.Build(context.Background(), source("/large.ts", text), Options{SourceType: "module"})
	if err != nil {
		t.Fatal(err)
	}
	saved := bytes.Clone(data)
	builder.Reset()
	retained := uintptr(0)
	for _, buffer := range []any{builder.p.nodes, builder.p.values, builder.p.lists, builder.p.strings, builder.p.stringSrcOffsets, builder.p.numbers, builder.tokens, builder.comments, builder.p.tokenCovers, builder.p.offsets.entries} {
		value := reflect.ValueOf(buffer)
		retained += uintptr(value.Cap()) * value.Type().Elem().Size()
	}
	if retained > 4<<20 {
		t.Fatalf("oversized scratch survived reset: %d bytes", retained)
	}
	assertClearedProjectionStrings(t, &builder)
	if _, err := builder.Build(context.Background(), source("/next.ts", "next()"), Options{SourceType: "script"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, saved) {
		t.Fatal("reset changed an independently owned frame")
	}
}

func assertClearedProjectionStrings(t *testing.T, builder *Builder) {
	t.Helper()
	for _, value := range builder.p.strings[:cap(builder.p.strings)] {
		if value != "" {
			t.Fatal("projection scratch retained a staged source string")
		}
	}
}

func TestProjectionCallerOwnedOutput(t *testing.T) {
	var builder Builder
	buffer := bytes.Repeat([]byte{0xff}, 4096)
	for index, text := range []string{"const café = <A x='😀' />;", "next()", "const value = '\\uD800';"} {
		file := source("/file.tsx", text)
		options := Options{SourceType: "module", HasBOM: index == 0}
		want, err := builder.Build(context.Background(), file, options)
		if err != nil {
			t.Fatal(err)
		}
		got, err := builder.BuildInto(context.Background(), file, options, func(size int) ([]byte, error) {
			return buffer[:size], nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) || &got[0] != &buffer[0] || cap(got) != len(got) {
			t.Fatal("caller buffer was not reused with exact frame bytes")
		}
		builder.Reset()
		if !bytes.Equal(got, want) {
			t.Fatal("reset changed caller-owned output")
		}
	}
}

func BenchmarkProjectionWindow(b *testing.B) {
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
						if _, err := builder.Build(context.Background(), file, Options{SourceType: "module"}); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

// Cancel at a deterministic producer checkpoint, without wall-clock races.
type cancelOnProjectionCheck struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (ctx *cancelOnProjectionCheck) Err() error {
	ctx.remaining--
	if ctx.remaining == 0 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestClassifyTokenKindTableEquivalence(t *testing.T) {
	for _, isTS := range []bool{false, true} {
		for kind := range ast.KindCount {
			got := classifyTokenKind(kind, isTS)
			want := computeTokenKind(kind, isTS)
			if got != want {
				t.Fatalf("classifyTokenKind(%v, ts=%v) = %d, want %d", kind, isTS, got, want)
			}
		}
		for _, outOfRange := range []ast.Kind{-1, ast.KindCount, ast.KindCount + 100} {
			if got, want := classifyTokenKind(outOfRange, isTS), computeTokenKind(outOfRange, isTS); got != want {
				t.Fatalf("classifyTokenKind(%d, ts=%v) = %d, want %d", outOfRange, isTS, got, want)
			}
		}
	}
	for kind := ast.KindFirstContextualKeyword; kind <= ast.KindLastContextualKeyword; kind++ {
		if !isContextualKeyword(kind) {
			t.Errorf("contextual keyword %v is missing from isContextualKeyword", kind)
		}
		if got := classifyTokenKind(kind, false); got != tokenIdentifier {
			t.Errorf("JS contextual keyword %v = %d, want tokenIdentifier (%d)", kind, got, tokenIdentifier)
		}
		if got := classifyTokenKind(kind, true); got != tokenIdentifierRaw {
			t.Errorf("TS contextual keyword %v = %d, want tokenIdentifierRaw (%d)", kind, got, tokenIdentifierRaw)
		}
	}
	for _, kind := range []ast.Kind{
		ast.KindImplementsKeyword, ast.KindInterfaceKeyword, ast.KindPackageKeyword,
		ast.KindPrivateKeyword, ast.KindProtectedKeyword, ast.KindPublicKeyword,
		ast.KindEnumKeyword,
	} {
		if got := classifyTokenKind(kind, false); got != tokenIdentifier {
			t.Errorf("JS reserved/enum keyword %v = %d, want tokenIdentifier", kind, got)
		}
		if got := classifyTokenKind(kind, true); got != tokenKeyword {
			t.Errorf("TS reserved/enum keyword %v = %d, want tokenKeyword", kind, got)
		}
	}
}

func TestProjectionEncodeStringsCachedSourceOffsetsAndASCIIFastPath(t *testing.T) {
	longASCII := strings.Repeat("abcdef0123456789", 300) // 4800 bytes (> 4096 chunk)
	longMixed := strings.Repeat("x", 4094) + "é😀\xed\xa0\x80" + strings.Repeat("y", 100)
	text := "prefix:" + "sourceASCII" + ":" + "source世界😀" + ":" + "\xff\xfe\xfd" + ":suffix"
	srcASCII := text[7:18]
	srcUnicode := text[19 : 19+len("source世界😀")]
	srcInvalidUTF8 := text[19+len("source世界😀")+1 : 19+len("source世界😀")+4]

	p := estreeProjector{ctx: context.Background(), text: text, stringIDs: make(map[string]uint32)}
	inputs := []struct {
		name     string
		val      string
		isSource bool
		offset   uint32
	}{
		{"empty", "", false, nonSourceStringOffset},
		{"shortASCII", "ab", false, nonSourceStringOffset},
		{"clonedASCII", strings.Clone("clonedASCII"), false, nonSourceStringOffset},
		{"srcASCII", srcASCII, true, 7},
		{"srcUnicode", srcUnicode, true, 19},
		{"srcInvalidUTF8", srcInvalidUTF8, false, nonSourceStringOffset},
		{"longASCII", longASCII, false, nonSourceStringOffset},
		{"longMixed", longMixed, false, nonSourceStringOffset},
		{"loneSurrogates", "\xed\xa0\x80\xed\xb0\x80", false, nonSourceStringOffset},
	}
	for i, tc := range inputs {
		id := p.stringValue(tc.val)
		if id != taggedValue(tagString, uint32(i)) {
			t.Fatalf("%s: id = %x, want %d", tc.name, id, i)
		}
		if got := p.stringSrcOffsets[i]; got != tc.offset {
			t.Fatalf("%s: cached srcOffset = %d, want %d", tc.name, got, tc.offset)
		}
	}
	data := bytes.Repeat([]byte{0xaa}, p.stringBytes)
	p.encodeStrings(data)
	cursor := 0
	for _, tc := range inputs {
		if tc.isSource {
			gotLen := binary.LittleEndian.Uint32(data[cursor:])
			gotOff := binary.LittleEndian.Uint32(data[cursor+4:])
			if gotLen != ^uint32(len(tc.val)) || gotOff != tc.offset {
				t.Fatalf("%s: encoded source span = (%x, %d), want (%x, %d)", tc.name, gotLen, gotOff, ^uint32(len(tc.val)), tc.offset)
			}
			cursor += 8
			continue
		}
		wantUnits := ecmascript.StringCodeUnits(tc.val)
		gotCount := binary.LittleEndian.Uint32(data[cursor:])
		if int(gotCount) != len(wantUnits) {
			t.Fatalf("%s: utf16 unit count = %d, want %d", tc.name, gotCount, len(wantUnits))
		}
		for idx, wantUnit := range wantUnits {
			if gotUnit := binary.LittleEndian.Uint16(data[cursor+4+idx*2:]); gotUnit != wantUnit {
				t.Fatalf("%s: unit[%d] = %04x, want %04x", tc.name, idx, gotUnit, wantUnit)
			}
		}
		rawEnd := cursor + 4 + len(wantUnits)*2
		alignedEnd := align4(rawEnd)
		for pad := rawEnd; pad < alignedEnd; pad++ {
			if data[pad] != 0 {
				t.Fatalf("%s: alignment byte at %d not zeroed: %x", tc.name, pad, data[pad])
			}
		}
		cursor = alignedEnd
	}
	if cursor != len(data) {
		t.Fatalf("encoded %d bytes, expected %d", cursor, len(data))
	}
}

func TestProjectionStrictPostOrderInvariant(t *testing.T) {
	fixtures := []struct {
		path string
		opts Options
		text string
	}{
		{
			path: "/typed_bindings.ts",
			opts: Options{SourceType: "module"},
			text: `
				const a: number = 1, { x, y: [z] }: { x: string; y: [boolean] } = obj;
				let [p, , ...rest]: number[] = arr;
				try { throw new Error(); } catch (e: unknown) { void e; }
				function fn<T>(x?: T, y: string = 'hi', ...args: T[]): T { return x!; }
				class C {
					constructor(@d1 public a: number = 1, @d2 private readonly b?: string) {}
					m(@d3 x: number, @d4 y: string = 'a', @d5 ...z: boolean[]) { return [x, y, z]; }
					n(@d6 { k }: { k: number } = { k: 1 }, @d7 [v]: [number] = [2]) { return k + v; }
				}
				const arrow = (a: number, b?: string, ...c: number[]): number => a + c.length;
				const chain = obj?.a?.b?.(1, 2)!.c;
				const seq = (1, 2, 3, 4);
				export default class D extends Base<string> implements I<number> {
					accessor f: number = 1;
				}
			`,
		},
		{
			path: "/jsx_tsx.tsx",
			opts: Options{SourceType: "module"},
			text: `
				export function App({ title }: { title: string }) {
					return <section data-testid="main" ns:attr='a&amp;b'>\n  hello {title}<this /><>frag</>\n</section>;
				}
			`,
		},
		{
			path: "/js_mode.js",
			opts: Options{SourceType: "module"},
			text: `
				'use strict';
				export function f(a, b = 1, { c } = {}, [d] = [], ...rest) {
					return [a, b, c, d, rest, a?.b?.(), (1, 2, 3)];
				}
			`,
		},
		{
			path: "/js_ts_estree.js",
			opts: Options{SourceType: "module", TSESTree: true},
			text: `
				export const f = (a, b = 1, ...rest) => ({ a, b, rest });
			`,
		},
	}

	var builder Builder
	for _, tc := range fixtures {
		t.Run(tc.path, func(t *testing.T) {
			file := source(tc.path, tc.text)
			data, err := builder.Build(context.Background(), file, tc.opts)
			if err != nil {
				t.Fatalf("Build failed: %v", err)
			}
			flags := binary.LittleEndian.Uint32(data[0:])
			if flags&frameFlagStrictPostOrder == 0 {
				t.Fatalf("header flags = %#x, missing frameFlagStrictPostOrder", flags)
			}
			root := binary.LittleEndian.Uint32(data[4:])
			count := binary.LittleEndian.Uint32(data[8:])
			valueCount := binary.LittleEndian.Uint32(data[12:])
			listWords := binary.LittleEndian.Uint32(data[16:])
			if root != count {
				t.Fatalf("root = %d, want %d (last emitted node)", root, count)
			}

			typesOff := headerSize
			startsOff := align4(typesOff + int(count)*2)
			endsOff := startsOff + int(count)*4
			valueStartsOff := endsOff + int(count)*4
			valuesOff := valueStartsOff + int(count)*4
			listsOff := valuesOff + int(valueCount)*4

			for id := uint32(1); id <= count; id++ {
				idx := int(id - 1)
				typeID := TypeID(binary.LittleEndian.Uint16(data[typesOff+idx*2:]))
				valStart := binary.LittleEndian.Uint32(data[valueStartsOff+idx*4:])
				fieldCount := len(schemas[typeID].fields)
				for f := range fieldCount {
					word := binary.LittleEndian.Uint32(data[valuesOff+(int(valStart)+f)*4:])
					tag := word >> tagShift
					payload := word & payloadMask
					switch tag {
					case tagNode:
						if payload == 0 || payload >= id {
							t.Fatalf("node %d (%s) field %s references non-post-order child %d", id, typeID, schemas[typeID].fields[f], payload)
						}
					case tagList:
						if payload >= listWords {
							t.Fatalf("node %d (%s) list offset %d out of range %d", id, typeID, payload, listWords)
						}
						length := binary.LittleEndian.Uint32(data[listsOff+int(payload)*4:])
						for j := range length {
							childID := binary.LittleEndian.Uint32(data[listsOff+(int(payload)+1+int(j))*4:])
							if childID != 0 && childID >= id {
								t.Fatalf("node %d (%s) field %s[%d] references non-post-order child %d", id, typeID, schemas[typeID].fields[f], j, childID)
							}
						}
					}
				}
			}
		})
	}
}

func TestTokenCoverPruningPreservesExactTokensAndComments(t *testing.T) {
	// Reference unpruned cover collector matching the pre-optimization behavior.
	collectUnprunedCovers := func(file *ast.SourceFile, isJS bool) []tokenCover {
		var covers []tokenCover
		text := file.Text()
		var walk func(node *ast.Node, jsxName bool)
		walk = func(node *ast.Node, jsxName bool) {
			if node == nil || isJSDocCommentSyntax(node) {
				return
			}
			var cover tokenCover
			var start int
			ok := true
			cover.kind = node.Kind
			cover.end = uint32(node.End())
			switch node.Kind {
			case ast.KindThisKeyword:
				if !isJS || !jsxName {
					ok = false
				} else {
					start = scanner.GetTokenPosOfNode(node, file, false)
					cover.typeCode = tokenJSXIdentifier
				}
			case ast.KindGreaterThanEqualsToken, ast.KindGreaterThanGreaterThanToken,
				ast.KindGreaterThanGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanEqualsToken,
				ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = tokenPunctuator
			case ast.KindJSDocAllType:
				start = scanner.SkipTrivia(text, node.Pos())
				if start < 0 || start >= node.End() || text[start] != '*' {
					ok = false
				} else {
					cover.kind = ast.KindAsteriskToken
					cover.end = uint32(start + 1)
					cover.typeCode = tokenPunctuator
				}
			case ast.KindJSDocNullableType:
				if operand := node.Type(); operand != nil && operand.Pos() == node.Pos() {
					ok = false
				} else {
					start = scanner.SkipTrivia(text, node.Pos())
					if start < 0 || start >= node.End() || text[start] != '?' {
						ok = false
					} else {
						cover.kind = ast.KindQuestionToken
						cover.end = uint32(start + 1)
						cover.typeCode = tokenPunctuator
					}
				}
			case ast.KindIdentifier:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = identTokenCode(!isJS)
				if jsxName {
					cover.typeCode = tokenJSXIdentifier
					if !isJS && node.Parent != nil && node.Parent.Kind == ast.KindJsxNamespacedName {
						cover.typeCode = tokenIdentifierRaw
					}
				}
			case ast.KindPrivateIdentifier:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = privateIdentTokenCode(!isJS)
			case ast.KindStringLiteral:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = tokenString
				if node.Parent != nil && node.Parent.Kind == ast.KindJsxAttribute {
					cover.typeCode = tokenJSXTextRaw
				}
			case ast.KindNumericLiteral, ast.KindBigIntLiteral:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = tokenNumeric
			case ast.KindRegularExpressionLiteral:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = tokenRegexp
			case ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateHead,
				ast.KindTemplateMiddle, ast.KindTemplateTail:
				start = scanner.GetTokenPosOfNode(node, file, false)
				cover.typeCode = tokenTemplate
			case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
				start = node.Pos()
				cover.typeCode = tokenJSXText
				if !isJS {
					cover.typeCode = tokenJSXTextRaw
				}
			default:
				ok = false
			}
			if ok {
				cover.start = uint32(start)
				covers = append(covers, cover)
			}
			node.ForEachChild(func(child *ast.Node) bool {
				walk(child, isOmittedJsxNameChild(node, child, jsxName))
				return false
			})
		}
		walk(file.AsNode(), false)
		return covers
	}

	cases := []struct {
		path string
		opts Options
		text string
	}{
		{
			path: "/keywords.ts",
			opts: Options{SourceType: "module"},
			text: `#!/usr/bin/env node
// line comment
/* block comment */
class C {
  #priv = 123;
  #\u0061 = 456n;
  method() {
    const foo = "bar", x = 'baz', f\u006fo = 1, i\u0066 = 2;
    const obj = {
      default: 1, if: 2, true: 3, false: 4, null: 5,
      static: 6, let: 7, yield: 8, enum: 9, implements: 10,
      interface: 11, private: 12, public: 13, protected: 14, package: 15,
      async: 16, await: 17, type: 18, from: 19, of: 20, get: 21, set: 22,
      i\u0066: 23, st\u0061tic: 24, t\u0079pe: 25,
    };
    const r = /a\/b/gi;
    const t = ` + "`a${foo}b${x}c`" + `;
    const shift = (1 >> 2) >= 0 && (1 >>> 1) === 0;
    let g: Array<Array<number>> = [];
    type Nullable = ??number;
    type Wild = *;
    function wild(p: *= 1) { return p; }
    type Self = typeof this;
    return [obj.default, obj.true, obj.null, obj.static, obj.enum, obj.type, this.#priv, r, t, shift, g];
  }
}
`,
		},
		{
			path: "/keywords.js",
			opts: Options{SourceType: "module"},
			text: `#!/usr/bin/env node
// leading
const obj = {
  default: 1, if: 2, true: 3, false: 4, null: 5,
  static: 6, let: 7, yield: 8, enum: 9, implements: 10,
  async: 11, type: 12, st\u0061tic: 13, f\u006fo: 14,
};
class K { #x = 1n; m() { return this.#x + 42 + 'hello'; } }
`,
		},
		{
			path: "/jsx_mixed.tsx",
			opts: Options{SourceType: "module"},
			text: `
const el = (
  <MyComp.Sub data-foo="a\nb" ns:bar='c&amp;d' className="z">
    leading text
    {obj.default + 123 + 'str'}
    <my-custom-el />
    <this />
    <>   </>
  </MyComp.Sub>
);
`,
		},
		{
			path: "/jsx_mixed.jsx",
			opts: Options{SourceType: "module"},
			text: `
const el = <A data-x="1\n2" ns:y='3'>\n  text\n  <this />\n  {/* c */}\n  {foo.if}\n</A>;
`,
		},
	}

	var builder Builder
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			file := source(tc.path, tc.text)
			if _, err := builder.Build(context.Background(), file, tc.opts); err != nil {
				t.Fatalf("Build failed: %v", err)
			}
			gotTokens := slices.Clone(builder.tokens)
			gotComments := slices.Clone(builder.comments)

			isJS := (file.ScriptKind == core.ScriptKindJS || file.ScriptKind == core.ScriptKindJSX) && !tc.opts.TSESTree
			var offsets utf16Offsets
			offsets.reset(context.Background(), file.Text())
			refCovers := collectUnprunedCovers(file, isJS)
			wantTokens, wantComments := scanTokensAndCommentsInto(
				context.Background(), scanner.NewScanner(), file, !isJS, offsets, refCovers, nil, nil, maxWireFrameSize,
			)
			if !slices.Equal(gotTokens, wantTokens) {
				t.Fatalf("tokens diverged:\ngot  =%v\nwant =%v", gotTokens, wantTokens)
			}
			if !slices.Equal(gotComments, wantComments) {
				t.Fatalf("comments diverged:\ngot  =%v\nwant =%v", gotComments, wantComments)
			}
		})
	}

	// Verify every scanner keyword satisfies the lowercase ASCII length>=2 guard
	// used by coverForNode before calling scanner.StringToToken.
	t.Run("all keywords satisfy lowercase guard", func(t *testing.T) {
		for kind := ast.KindFirstKeyword; kind <= ast.KindLastKeyword; kind++ {
			text := scanner.TokenToString(kind)
			if text == "" {
				continue
			}
			if len(text) < 2 || text[0] < 'a' || text[0] > 'z' {
				t.Fatalf("keyword %v (%q) violates coverForNode lowercase ASCII length>=2 guard", kind, text)
			}
		}
	})

	// Verify ordinary identifiers, numbers, bigints, private identifiers, and
	// non-JSX strings produce zero covers.
	t.Run("ordinary syntax emits zero covers", func(t *testing.T) {
		file := source("/plain.ts", `
			class Foo {
				#count = 42;
				big = 99n;
				label = "hello";
				compute(value: number, async: string, type: boolean) {
					const sum = this.#count + value;
					return sum + label.length;
				}
			}
		`)
		p := estreeProjector{
			ctx:        context.Background(),
			file:       file,
			text:       file.Text(),
			sourceType: "module",
			needTokens: true,
			stringIDs:  make(map[string]uint32),
		}
		p.offsets.reset(context.Background(), p.text)
		p.convert(file.AsNode(), false)
		if len(p.tokenCovers) != 0 {
			t.Fatalf("expected 0 tokenCovers for ordinary syntax, got %d: %+v", len(p.tokenCovers), p.tokenCovers)
		}
	})
}

func TestUTF16OffsetsWordScanBoundaries(t *testing.T) {
	var offsets utf16Offsets
	// Pure ASCII lengths around 8-byte word and 4096-byte chunk boundaries.
	for _, length := range []int{0, 1, 7, 8, 9, 15, 16, 17, 63, 64, 65, 4095, 4096, 4097, 8192, 8200} {
		text := strings.Repeat("a", length)
		offsets.reset(context.Background(), text)
		if !offsets.asciiOnly || len(offsets.entries) != 0 || offsets.delta != 0 {
			t.Fatalf("ASCII len=%d: asciiOnly=%v entries=%d delta=%d", length, offsets.asciiOnly, len(offsets.entries), offsets.delta)
		}
		if got := offsets.At(length); got != uint32(length) {
			t.Fatalf("ASCII len=%d: At(%d)=%d", length, length, got)
		}
	}
	// Non-ASCII scalars at every alignment modulo 8 and across the 4096-byte chunk boundary.
	samples := []string{"é", "世", "😀", "\xed\xa0\x80", "\xff"}
	for _, prefixLen := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 62, 63, 64, 65, 4092, 4093, 4094, 4095, 4096, 4097, 4098} {
		for _, sample := range samples {
			text := strings.Repeat("a", prefixLen) + sample + strings.Repeat("z", 19) + "😀"
			offsets.reset(context.Background(), text)
			if offsets.asciiOnly {
				t.Fatalf("prefix=%d sample=%x wrongly marked asciiOnly", prefixLen, sample)
			}
			native := ast.ComputePositionMap(text)
			// Check around prefixLen and end without O(N^2) scanning all 4096 prefix bytes.
			probes := []int{0, max(0, prefixLen-2), prefixLen, prefixLen + len(sample), prefixLen + len(sample) + 1, len(text) - 4, len(text)}
			for _, pos := range probes {
				if got, want := offsets.At(pos), uint32(native.UTF8ToUTF16(pos)); got != want {
					t.Fatalf("prefix=%d sample=%x pos=%d: got %d, want %d", prefixLen, sample, pos, got, want)
				}
			}
		}
	}
}

func TestBulkLittleEndianColumnCopy(t *testing.T) {
	u32s := []uint32{0, 1, 0x12345678, 0xffffffff, 0x80000001}
	gotU32 := make([]byte, len(u32s)*4)
	copyUint32SliceLE(gotU32, u32s)
	for i, v := range u32s {
		if got := binary.LittleEndian.Uint32(gotU32[i*4:]); got != v {
			t.Fatalf("u32[%d] = %#x, want %#x", i, got, v)
		}
	}

	f64s := []float64{0, math.Copysign(0, -1), 1.5, -1e308, 1e-308, 42}
	gotF64 := make([]byte, len(f64s)*8)
	copyFloat64SliceLE(gotF64, f64s)
	for i, v := range f64s {
		if got := binary.LittleEndian.Uint64(gotF64[i*8:]); got != math.Float64bits(v) {
			t.Fatalf("f64[%d] = %#x, want %#x", i, got, math.Float64bits(v))
		}
	}
}
