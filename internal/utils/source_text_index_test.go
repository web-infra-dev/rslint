package utils

// cspell:ignore romise omise Promis allback llback erload mred ntch ilter atch catc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func parseSource(src string, fileName string, scriptKind core.ScriptKind) *ast.SourceFile {
	return tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath(fileName),
		PathKey:  tspath.PathKey(fileName),
	}, src, scriptKind)
}

func astContainsJSX(sf *ast.SourceFile) bool {
	if sf == nil {
		return false
	}
	found := false
	var walk func(*ast.Node) bool
	walk = func(n *ast.Node) bool {
		if found || n == nil {
			return true
		}
		switch n.Kind {
		case ast.KindJsxElement,
			ast.KindJsxSelfClosingElement,
			ast.KindJsxOpeningElement,
			ast.KindJsxClosingElement,
			ast.KindJsxFragment,
			ast.KindJsxOpeningFragment,
			ast.KindJsxClosingFragment,
			ast.KindJsxText,
			ast.KindJsxExpression,
			ast.KindJsxAttribute,
			ast.KindJsxAttributes,
			ast.KindJsxSpreadAttribute,
			ast.KindJsxNamespacedName:
			found = true
			return true
		}
		n.ForEachChild(walk)
		return found
	}
	walk(sf.AsNode())
	return found
}

func TestSourceTextIndex_IdentifierSoundness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		code       string
		target     string
		fileName   string
		scriptKind core.ScriptKind
		wantExact  bool
	}{
		// Plain identifiers, private identifiers, strings, templates
		{name: "plain identifier", code: `const x = Promise;`, target: "Promise", wantExact: true},
		{name: "property access", code: `obj.Promise();`, target: "Promise", wantExact: true},
		{name: "private identifier", code: `class C { #Promise = 1; }`, target: "#Promise", wantExact: true},
		{name: "string literal double", code: `const s = "Promise";`, target: "Promise", wantExact: true},
		{name: "string literal single", code: `const s = 'Promise';`, target: "Promise", wantExact: true},
		{name: "template literal", code: "const s = `Promise`;", target: "Promise", wantExact: true},
		{name: "module specifier scoped", code: `import { test } from "@rstest/core";`, target: "@rstest/core", wantExact: true},
		{name: "module specifier subpath", code: `import { test } from "rstack/test";`, target: "rstack/test", wantExact: true},
		{name: "module specifier escaped", code: `import { test } from "@r\u0073test/core";`, target: "@rstest/core", wantExact: true},
		{name: "string with hyphen and digit-leading sub-word", code: `const s = "foo-123";`, target: "foo-123", wantExact: true},
		{name: "string with interior zero sub-word", code: `const s = "a-0-b";`, target: "a-0-b", wantExact: true},

		// Unicode escapes in identifiers & private identifiers
		{name: "identifier unicode escape start", code: `const x = \u0050romise;`, target: "Promise", wantExact: true},
		{name: "identifier extended unicode escape", code: `const x = \u{50}romise;`, target: "Promise", wantExact: true},
		{name: "identifier extended unicode leading zeros", code: `const x = \u{000000000050}romise;`, target: "Promise", wantExact: true},
		{name: "identifier unicode escape middle", code: `const x = P\u0072omise;`, target: "Promise", wantExact: true},
		{name: "identifier unicode escape end", code: `const x = Promis\u0065;`, target: "Promise", wantExact: true},
		{name: "identifier unicode escape at EOF", code: `const x = Promis\u0065`, target: "Promise", wantExact: true},
		{name: "single char identifier unicode escape", code: `const x = \u0050;`, target: "P", wantExact: true},
		{name: "single char identifier unicode escape EOF", code: `const x = \u0050`, target: "P", wantExact: true},
		{name: "private identifier unicode escape", code: `class C { #\u0050romise = 1; }`, target: "#Promise", wantExact: true},
		{name: "escaped identifier alongside substring false match", code: `const myPromise = 1; const x = \u0050romise;`, target: "Promise", wantExact: true},

		// Unicode escapes in strings and templates (including non-ASCII & surrogates)
		{name: "string unicode escape", code: `const s = "\u0050romise";`, target: "Promise", wantExact: true},
		{name: "string extended unicode escape", code: `const s = "\u{50}romise";`, target: "Promise", wantExact: true},
		{name: "template unicode escape", code: "const s = `\\u0050romise`;", target: "Promise", wantExact: true},
		{name: "string surrogate pair escape", code: `const s = "\uD83D\uDE00";`, target: "😀", wantExact: true},
		{name: "string astral extended escape", code: `const s = "\u{1F600}";`, target: "😀", wantExact: true},
		{name: "string ascii unicode escape before non-ASCII", code: "const s = \"\\u0061é\";", target: "aé", wantExact: true},
		{name: "string non-ASCII before ascii unicode escape", code: "const s = \"é\\u0061\";", target: "éa", wantExact: true},
		{name: "string unicode escape for hyphen end", code: `const s = "a\u002d";`, target: "a-", wantExact: true},
		{name: "string unicode escape for newline", code: `const s = "a\u000a";`, target: "a\n", wantExact: true},

		// Hex escapes
		{name: "string hex escape", code: `const s = "\x50romise";`, target: "Promise", wantExact: true},
		{name: "template hex escape", code: "const s = `\\x50romise`;", target: "Promise", wantExact: true},
		{name: "string latin-1 hex escape", code: `const s = "caf\xe9";`, target: "café", wantExact: true},
		{name: "string hex escape single char", code: `const s = "\x50";`, target: "P", wantExact: true},

		// Octal escapes (including sloppy-mode JS)
		{name: "string octal escape TS", code: `const s = "\120romise";`, target: "Promise", wantExact: true},
		{name: "string octal escape sloppy JS", code: `const s = "\120romise";`, target: "Promise", fileName: "/sloppy.js", scriptKind: core.ScriptKindJS, wantExact: true},
		{name: "string nul escape", code: `const s = "\0";`, target: "\x00", wantExact: true},
		{name: "string nul followed by 8", code: `const s = "\08";`, target: "\x008", wantExact: true},
		{name: "string octal 012 followed by 0", code: `const s = "\0120";`, target: "\n0", wantExact: true},
		{name: "string octal latin-1", code: `const s = "caf\351";`, target: "café", wantExact: true},
		{name: "string octal 2-digit 47", code: `const s = "\47";`, target: "'", wantExact: true},

		// Identity escapes
		{name: "identity escape start", code: `const s = "\Promise";`, target: "Promise", wantExact: true},
		{name: "identity escape middle", code: `const s = "Pro\mise";`, target: "Promise", wantExact: true},
		{name: "identity escape end before quote", code: `const s = "Promis\e";`, target: "Promise", wantExact: true},
		{name: "identity escape end at EOF", code: `const s = "Promis\e`, target: "Promise", wantExact: true},
		{name: "identity escape end at newline", code: "const s = \"Promis\\e\nconst y = 1;", target: "Promise", wantExact: true},
		{name: "identity escape end before line continuation", code: "const s = \"Promis\\e\\\n\";", target: "Promise", wantExact: true},
		{name: "consecutive identity escapes", code: `const s = "\P\o";`, target: "Po", wantExact: true},
		{name: "invalid decimal escape 8", code: `const s = "a\8b";`, target: "a8b", wantExact: true},
		{name: "invalid decimal escape 9", code: `const s = "a\9b";`, target: "a9b", wantExact: true},
		{name: "non-ASCII identity escape", code: "const s = \"caf\\\u00e9\";", target: "café", wantExact: true},

		// Line continuations
		{name: "line continuation LF", code: "const s = \"Pro\\\nmise\";", target: "Promise", wantExact: true},
		{name: "line continuation CRLF", code: "const s = \"Pro\\\r\nmise\";", target: "Promise", wantExact: true},
		{name: "line continuation CR", code: "const s = \"Pro\\\rmise\";", target: "Promise", wantExact: true},
		{name: "line continuation LS", code: "const s = \"Pro\\\u2028mise\";", target: "Promise", wantExact: true},
		{name: "line continuation PS", code: "const s = \"Pro\\\u2029mise\";", target: "Promise", wantExact: true},
		{name: "line continuation leading", code: "const s = \"\\\nPromise\";", target: "Promise", wantExact: true},
		{name: "line continuation trailing", code: "const s = \"Promise\\\n\";", target: "Promise", wantExact: true},

		// Backslash runs (odd & even) and malformed escape sequences
		{name: "escaped backslash in target", code: `const s = "a\\b";`, target: `a\b`, wantExact: true},
		{name: "quadruple backslash in target", code: `const s = "a\\\\b";`, target: `a\\b`, wantExact: true},
		{name: "triple backslash plus line continuation", code: "const s = \"a\\\\\\\nb\";", target: `a\b`, wantExact: true},
		{name: "triple backslash plus quote", code: `const s = "a\\\"b";`, target: `a\"b`, wantExact: true},
		{name: "syntax error double backslash unicode ident", code: `\\u0050romise`, target: "Promise", wantExact: true},
		{name: "invalid u escape immediately before valid u escape", code: `const s = "\u\u0050";`, target: `\uP`, wantExact: true},
		{name: "escaped backslash does not create escape", code: `const s = "\\Promise";`, target: "Promise", wantExact: false},

		// Control character escapes
		{name: "newline escape", code: `const s = "a\nb";`, target: "a\nb", wantExact: true},
		{name: "tab escape", code: `const s = "a\tb";`, target: "a\tb", wantExact: true},
		{name: "cr escape", code: `const s = "a\rb";`, target: "a\rb", wantExact: true},
		{name: "backspace escape", code: `const s = "a\bb";`, target: "a\bb", wantExact: true},
		{name: "formfeed escape", code: `const s = "a\fb";`, target: "a\fb", wantExact: true},
		{name: "vertical tab escape", code: `const s = "a\vb";`, target: "a\vb", wantExact: true},
		{name: "single quote escape", code: `const s = 'a\'b';`, target: "a'b", wantExact: true},
		{name: "double quote escape", code: `const s = "a\"b";`, target: `a"b`, wantExact: true},

		// Template literal CRLF / CR normalization
		{name: "template CRLF to LF", code: "const s = `a\r\nb`;", target: "a\nb", wantExact: true},
		{name: "template CR to LF", code: "const s = `a\rb`;", target: "a\nb", wantExact: true},
		{name: "template escaped byte before CRLF", code: "const s = `a\\u0062\r\nc`;", target: "ab\nc", wantExact: true},

		// Numeric & BigInt literal normalization
		{name: "numeric separator", code: `const x = 1_000;`, target: "1000", wantExact: true},
		{name: "hex numeric literal", code: `const x = 0x10;`, target: "16", wantExact: true},
		{name: "binary numeric literal", code: `const x = 0b10;`, target: "2", wantExact: true},
		{name: "octal numeric literal", code: `const x = 0o10;`, target: "8", wantExact: true},
		{name: "legacy octal literal", code: `const x = 010;`, target: "8", wantExact: true},
		{name: "leading dot float", code: `const x = .5;`, target: "0.5", wantExact: true},
		{name: "scientific notation", code: `const x = 1e2;`, target: "100", wantExact: true},
		{name: "bigint separator", code: `const x = 1_0n;`, target: "10n", wantExact: true},
		{name: "bigint binary", code: `const x = 0b10n;`, target: "2n", wantExact: true},
		{name: "bigint hex uppercase", code: `const x = 0XAn;`, target: "0xan", wantExact: true},
		{name: "numeric overflow scientific to Infinity", code: `const x = 1e400;`, target: "Infinity", wantExact: true},
		{name: "numeric overflow dot scientific to Infinity", code: `const x = 1.e400;`, target: "Infinity", wantExact: true},
		{name: "numeric overflow 309-digit decimal to Infinity", code: `const x = 2` + strings.Repeat("0", 308) + `;`, target: "Infinity", wantExact: true},
		{name: "numeric overflow 309-digit decimal with separators to Infinity", code: `const x = 2` + strings.Repeat("_0", 308) + `;`, target: "Infinity", wantExact: true},
		{name: "numeric overflow 256-digit hex to Infinity", code: `const x = 0x` + strings.Repeat("f", 256) + `;`, target: "Infinity", wantExact: true},
		{name: "numeric overflow 256-digit hex with separators to Infinity", code: `const x = 0x` + strings.Repeat("f_", 255) + `f;`, target: "Infinity", wantExact: true},
		{name: "numeric overflow 1025-digit binary to Infinity", code: `const x = 0b1` + strings.Repeat("0", 1024) + `;`, target: "Infinity", wantExact: true},

		// JSDoc reparser synthesis (JS files)
		{
			name:       "jsdoc callback invalid param name",
			code:       "/** @callback F\n * @param {number} a-b\n */\nconst x = 1;\n",
			target:     "a_b",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "jsdoc overload invalid param name",
			code:       "/** @overload\n * @param {number} a-b\n */\nfunction f(x) {}\n",
			target:     "a_b",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "jsdoc callback unicode escape mid-tag name",
			code:       "/** @c\\u0061llback F\n * @param {number} b-c\n */\nconst x = 1;\n",
			target:     "b_c",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "jsdoc overload unicode escape mid-tag name",
			code:       "/** @o\\u0076erload\n * @param {number} b-c\n */\nfunction f(x) {}\n",
			target:     "b_c",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "jsdoc callback unicode tag name not reparsed",
			code:       "/** @\\u0063allback F\n * @param {number} a-b\n */\nconst x = 1;\n",
			target:     "a_b",
			fileName:   "/test.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  false,
		},

		// Syntax-error recovery
		{name: "decimal followed by ident", code: `const x = 123Promise;`, target: "Promise", wantExact: true},
		{name: "hex followed by ident", code: `const x = 0xFFPromise;`, target: "Promise", wantExact: true},
		{name: "binary followed by ident", code: `const x = 0b10Promise;`, target: "Promise", wantExact: true},
		{name: "octal followed by ident", code: `const x = 0o77Promise;`, target: "Promise", wantExact: true},
		{name: "bigint followed by ident", code: `const x = 123nPromise;`, target: "Promise", wantExact: true},
		{name: "separator number followed by ident", code: `const x = 1_000Promise;`, target: "Promise", wantExact: true},
		{name: "leading dot float followed by ident", code: `const x = .5Promise;`, target: "Promise", wantExact: true},
		{name: "scientific followed by ident", code: `const x = 1e+5Promise;`, target: "Promise", wantExact: true},
		{name: "scientific plus underscore followed by ident", code: `const x = 1e+_Promise;`, target: "Promise", wantExact: true},
		{name: "scientific minus underscore followed by ident", code: `const x = 1e-_Promise;`, target: "Promise", wantExact: true},
		{name: "malformed dot-e followed by ident", code: `const x = 1.ePromise;`, target: "Promise", wantExact: true},
		{name: "malformed dot-E followed by ident", code: `const x = 1.EPromise;`, target: "Promise", wantExact: true},
		{name: "malformed dot-underscore followed by ident", code: `const x = 1._Promise;`, target: "Promise", wantExact: true},
		{name: "number followed by escaped ident", code: `const x = 1\u0050romise;`, target: "Promise", wantExact: true},
		{name: "ident immediately before private ident", code: `a#foo`, target: "#foo", wantExact: true},

		// Unterminated & malformed JSDoc truncation on JS/JSX files
		{
			name:       "unterminated jsdoc typedef truncation JS",
			code:       `/** @typedef {number} PromiseXX`,
			target:     "Promise",
			fileName:   "/unterminated.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "unterminated jsdoc typedef truncation JSX",
			code:       `/** @typedef {number} PromiseXX`,
			target:     "Promise",
			fileName:   "/unterminated.jsx",
			scriptKind: core.ScriptKindJSX,
			wantExact:  true,
		},
		{
			name:       "unterminated jsdoc escaped string truncation JS",
			code:       `/** @typedef {"Promis\eXX`,
			target:     "Promise",
			fileName:   "/unterminated-str.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "unterminated jsdoc callback @this truncation JS",
			code:       "/** @callback F\n * @thisXX",
			target:     "this",
			fileName:   "/unterminated-this.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},
		{
			name:       "terminated jsdoc parse error inside JS typedef",
			code:       `/** @typedef {1e+_Promise} T */`,
			target:     "Promise",
			fileName:   "/jsdoc-err.js",
			scriptKind: core.ScriptKindJS,
			wantExact:  true,
		},

		// Empty target
		{name: "empty string literal", code: `const s = "";`, target: "", wantExact: true},
		{name: "empty target without empty literal", code: `const x = 1;`, target: "", wantExact: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fileName := tc.fileName
			if fileName == "" {
				fileName = "/test.ts"
			}
			scriptKind := tc.scriptKind
			if scriptKind == core.ScriptKindUnknown {
				scriptKind = core.ScriptKindTS
			}
			sf := parseSource(tc.code, fileName, scriptKind)
			idx := BuildSourceTextIndex(sf)

			gotSingle := idx.MayHaveIdentifier(tc.target)
			gotAny := idx.MayHaveAnyIdentifier("nonexistent_sentinel_name", tc.target)
			matchCalls := map[string]int{}
			gotMatching := idx.MayHaveMatchingIdentifier(
				[]string{"nonexistent_sentinel_name", tc.target},
				func(name string) bool {
					matchCalls[name]++
					return name == tc.target
				},
			)
			refSingle := SourceFileMayHaveIdentifier(sf, tc.target)
			exact := sf.HasIdentifier(tc.target)

			if exact != tc.wantExact {
				t.Fatalf("unexpected oracle sf.HasIdentifier(%q) = %v, want %v (code: %q)", tc.target, exact, tc.wantExact, tc.code)
			}
			if exact && !gotSingle {
				t.Fatalf("FALSE NEGATIVE: MayHaveIdentifier(%q) = false, but sf.HasIdentifier = true (ref=%v, code: %q)", tc.target, refSingle, tc.code)
			}
			if exact && !gotAny {
				t.Fatalf("FALSE NEGATIVE: MayHaveAnyIdentifier(%q) = false, but sf.HasIdentifier = true (code: %q)", tc.target, tc.code)
			}
			if exact && !gotMatching {
				t.Fatalf("FALSE NEGATIVE: MayHaveMatchingIdentifier(%q) = false, but sf.HasIdentifier = true (code: %q)", tc.target, tc.code)
			}
			for name, count := range matchCalls {
				if count > 1 {
					t.Fatalf("match(%q) invoked %d times, want at most 1 (code: %q)", name, count, tc.code)
				}
			}
		})
	}
}

func TestSourceTextIndex_JSXSoundnessAndPrecision(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		code       string
		wantJSX    bool
		wantMay    bool
	}{
		// Non-JSX language variants
		{name: "ts with angle brackets and slash", fileName: "/a.ts", scriptKind: core.ScriptKindTS, code: "export const x = a < b && c > d / 2;", wantJSX: false, wantMay: false},
		{name: "mts with generics", fileName: "/a.mts", scriptKind: core.ScriptKindTS, code: "export type T = Array<string>;", wantJSX: false, wantMay: false},

		// Diagnostic-free JSX / TSX without JSX
		{name: "tsx plain code", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const x = 1 + 2;", wantJSX: false, wantMay: false},
		{name: "tsx comparison less-than only", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const x = a < b;", wantJSX: false, wantMay: false},
		{name: "tsx comparison less and greater without slash", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const x = a < b && c > d;", wantJSX: false, wantMay: false},
		{name: "jsx comparison less-than only", fileName: "/a.jsx", scriptKind: core.ScriptKindJSX, code: "export const x = a < b;", wantJSX: false, wantMay: false},
		{name: "js plain code", fileName: "/a.js", scriptKind: core.ScriptKindJS, code: "export const x = a < b && c > d;", wantJSX: false, wantMay: false},

		// Valid JSX forms (ALL must return wantMay: true)
		{name: "tsx self closing", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <div />;", wantJSX: true, wantMay: true},
		{name: "tsx spaced self closing", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <Foo / >;", wantJSX: true, wantMay: true},
		{name: "tsx multiline commented self closing", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <Foo /* c */ / /* c */ >;", wantJSX: true, wantMay: true},
		{name: "tsx element open and close", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <div>hello</div>;", wantJSX: true, wantMay: true},
		{name: "tsx fragment", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <>hi</>;", wantJSX: true, wantMay: true},
		{name: "tsx empty fragment", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <></>;", wantJSX: true, wantMay: true},
		{name: "tsx member tag", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <UI.Button />;", wantJSX: true, wantMay: true},
		{name: "tsx namespaced tag", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "export const C = () => <svg:path />;", wantJSX: true, wantMay: true},
		{name: "jsx element", fileName: "/a.jsx", scriptKind: core.ScriptKindJSX, code: "export const C = () => <span />;", wantJSX: true, wantMay: true},
		{name: "js with jsx", fileName: "/a.js", scriptKind: core.ScriptKindJS, code: "export const C = () => <div />;", wantJSX: true, wantMay: true},

		// Incomplete / parse-error JSX forms (MUST return wantMay: true whenever AST has JSX!)
		{name: "tsx unclosed opening element", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "const x = <div>", wantJSX: true, wantMay: true},
		{name: "tsx incomplete tag no greater-than", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "const x = <div", wantJSX: true, wantMay: true},
		{name: "tsx unclosed fragment", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "const x = <>", wantJSX: true, wantMay: true},
		{name: "tsx syntax error without less-than", fileName: "/a.tsx", scriptKind: core.ScriptKindTSX, code: "const = ;", wantJSX: false, wantMay: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parseSource(tc.code, tc.fileName, tc.scriptKind)
			hasJSX := astContainsJSX(sf)
			if hasJSX != tc.wantJSX {
				t.Fatalf("unexpected AST JSX oracle = %v, want %v (code: %q)", hasJSX, tc.wantJSX, tc.code)
			}
			idx := BuildSourceTextIndex(sf)
			got := idx.MayHaveJSX(sf)
			if hasJSX && !got {
				t.Fatalf("FALSE NEGATIVE: MayHaveJSX = false, but AST contains JSX (code: %q)", tc.code)
			}
			if got != tc.wantMay {
				t.Fatalf("MayHaveJSX = %v, want %v (code: %q)", got, tc.wantMay, tc.code)
			}
			// Verify context helper matches.
			ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
			if gotCtx := SourceFileMayHaveJSXInContext(ctx); gotCtx != got {
				t.Fatalf("SourceFileMayHaveJSXInContext = %v, want %v", gotCtx, got)
			}
		})
	}
}

func TestSourceTextIndex_PrecisionAndNilSafety(t *testing.T) {
	t.Parallel()

	// Nil receiver and nil SourceFile safety
	var nilIdx *SourceTextIndex
	if !nilIdx.MayHaveIdentifier("Promise") {
		t.Fatal("nil index must conservatively return true for MayHaveIdentifier")
	}
	if !nilIdx.MayHaveAnyIdentifier("Promise", "Array") {
		t.Fatal("nil index must conservatively return true for non-empty MayHaveAnyIdentifier")
	}
	if nilIdx.MayHaveAnyIdentifier() {
		t.Fatal("nil index must return false for empty MayHaveAnyIdentifier")
	}
	if nilIdx.MayHaveJSX(nil) {
		t.Fatal("nil index with nil SourceFile must return false for MayHaveJSX")
	}
	if !BuildSourceTextIndex(nil).MayHaveIdentifier("Promise") {
		t.Fatal("Build(nil) must conservatively return true for MayHaveIdentifier")
	}
	if BuildSourceTextIndex(nil).MayHaveAnyIdentifier() {
		t.Fatal("Build(nil) must return false for empty MayHaveAnyIdentifier")
	}
	if BuildSourceTextIndex(nil).MayHaveJSX(nil) {
		t.Fatal("Build(nil).MayHaveJSX(nil) must return false")
	}

	// Empty diagnostic-free file
	emptySF := parseSource("", "/empty.ts", core.ScriptKindTS)
	emptyIdx := BuildSourceTextIndex(emptySF)
	if emptyIdx.MayHaveIdentifier("Promise") {
		t.Fatal("empty file should not match Promise")
	}
	if !emptyIdx.MayHaveIdentifier("") {
		t.Fatal("empty target should match conservatively")
	}
	if emptyIdx.MayHaveJSX(emptySF) {
		t.Fatal("empty .ts file should not have JSX")
	}

	// Precision cases matching source_identifiers_test.go (no AST walk, sharp rejection)
	cases := []struct {
		name   string
		code   string
		target string
		want   bool
	}{
		{name: "plain miss", code: `export function add(a: number, b: number) { return a + b; }`, target: "Promise", want: false},
		{name: "substring rejection myPromise", code: `const myPromise = 1; const PromiseLike = 2;`, target: "Promise", want: false},
		{name: "substring rejection isNaN", code: `if (isNaN(x)) {}`, target: "NaN", want: false},
		{name: "substring rejection globalThis", code: `const g = globalThis;`, target: "global", want: false},
		{name: "substring rejection rstest words", code: `const first = parse(vars, chars);`, target: "rs", want: false},
		{name: "common string escapes", code: `const s = "hello\nworld\t\"quoted\"\'single\'\r\b\f\v\0";`, target: "Promise", want: false},
		{name: "windows path double backslashes", code: `const p = "C:\\Users\\Promise\\docs";`, target: "document", want: false},
		{name: "regex literal escapes vs Promise", code: `const re = /\d+\s+\w+\D\S\W\B/; const re2 = /(\w)\1/;`, target: "Promise", want: false},
		{name: "regex literal escapes vs exports", code: `const re = /\s+/; const re2 = /\d+/;`, target: "exports", want: false},
		{name: "regex literal escapes vs window", code: `const re = /\w+/;`, target: "window", want: false},
		{name: "regex literal escapes vs scoped module", code: `const re = /\s+\d+\w+/;`, target: "@rstest/core", want: false},
		{name: "unicode range table escapes rejected", code: `const re = /[\u0041-\u005a\u0061-\u007a]/; const hex = "\x41-\x5a";`, target: "Math", want: false},
		{name: "unicode control/BOM/emoji escapes", code: `const s = "\u001b\u200b\uFEFF\uD83D\uDE00\u{1F600}";`, target: "Promise", want: false},
		{name: "windows comment path with backslash u", code: "// C:\\users\\foo\\bar\nconst x = 1;", target: "Promise", want: false},
		{name: "trailing backslash comment", code: `const x = 1; // \`, target: "Promise", want: false},
		{name: "Infinity miss on plain code", code: `const x = 42; export function f(a: number) { return a + 1; }`, target: "Infinity", want: false},
		{name: "Infinity miss on property access .error without digits", code: `export function f(obj: { error: string }) { return obj.error; }`, target: "Infinity", want: false},
		{name: "TS jsdoc callback does not match a_b", code: "/** @callback F\n * @param {number} a-b\n */\nexport const x = 1;\n", target: "a_b", want: false},
		{name: "scoped module miss when parts absent", code: `export const core = 1; export const x = 2 / 1;`, target: "@rstest/core", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parseSource(tc.code, "/cold.ts", core.ScriptKindTS)
			idx := BuildSourceTextIndex(sf)
			if got := idx.MayHaveIdentifier(tc.target); got != tc.want {
				t.Fatalf("MayHaveIdentifier(%q) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
}

func TestSourceTextIndex_ForCachingAndZeroQueryAllocs(t *testing.T) {
	code := `
export function formatPath(lineNumber: number, globalThisRef: unknown) {
	const msg = "line\t" + lineNumber + "\n" + "C:\\Users\\docs\\file";
	const re = /\d+\s+\w+/g;
	const ansi = "\x1b[32m\u200b\uFEFF";
	return msg.replace(re, ansi);
}
`
	sf := parseSource(code, "/cached.ts", core.ScriptKindTS)
	cache := rule.NewFileCache()
	ctx1 := (rule.RuleContext{SourceFile: sf}).WithFileCache(cache)
	ctx2 := (rule.RuleContext{SourceFile: sf}).WithFileCache(cache)

	idx1 := SourceTextIndexFor(ctx1)
	idx2 := SourceTextIndexFor(ctx2)
	if idx1 != idx2 {
		t.Fatal("expected SourceTextIndexFor to share one instance per FileCache")
	}

	other := SourceTextIndexFor((rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache()))
	if other == idx1 {
		t.Fatal("expected distinct FileCache instances not to share a SourceTextIndex")
	}

	// Context without FileCache builds cleanly without panicking.
	uncached := SourceTextIndexFor(rule.RuleContext{SourceFile: sf})
	if uncached == nil || uncached.MayHaveIdentifier("Promise") {
		t.Fatal("expected uncached For(ctx) to return a working index")
	}

	// Queries against a built index must allocate 0 bytes.
	names := []string{"RegExp", "global", "window", "self", "Promise", "document", "@rstest/core"}
	allocs := testing.AllocsPerRun(100, func() {
		if idx1.MayHaveAnyIdentifier(names...) {
			t.Fatal("unexpected match")
		}
		if idx1.MayHaveJSX(sf) {
			t.Fatal("unexpected JSX match")
		}
		if idx1.MayHaveMatchingIdentifier(names, func(string) bool { return true }) {
			t.Fatal("unexpected matching identifier")
		}
	})
	if allocs != 0 {
		t.Fatalf("queries on built SourceTextIndex allocated %.1f times, want 0", allocs)
	}
}

func TestSourceTextIndex_DenseAndNumericTablesNoFalsePositives(t *testing.T) {
	t.Parallel()

	t.Run("4096 distinct numeric literals do not saturate identifier Bloom filter", func(t *testing.T) {
		t.Parallel()
		var sb strings.Builder
		for i := range 4096 {
			fmt.Fprintf(&sb, "emit(%d);\n", i)
		}
		sf := parseSource(sb.String(), "/numeric_table.ts", core.ScriptKindTS)
		idx := BuildSourceTextIndex(sf)

		for _, absent := range []string{"Math", "JSON", "it", "test", "describe", "window", "Promise"} {
			if idx.MayHaveIdentifier(absent) {
				t.Fatalf("unexpected false positive for absent %q on 4096-number file", absent)
			}
		}
		for _, present := range []string{"emit", "0", "4095"} {
			if !idx.MayHaveIdentifier(present) {
				t.Fatalf("FALSE NEGATIVE for present %q on 4096-number file", present)
			}
		}
	})

	t.Run("4096 distinct identifiers confirm Bloom hits with zero false positives and zero false negatives", func(t *testing.T) {
		t.Parallel()
		var sb strings.Builder
		for i := range 4096 {
			fmt.Fprintf(&sb, "fn%d();\n", i)
		}
		sf := parseSource(sb.String(), "/dense_identifiers.ts", core.ScriptKindTS)
		idx := BuildSourceTextIndex(sf)

		for _, absent := range []string{"Math", "JSON", "it", "test", "describe", "window", "Promise"} {
			if idx.MayHaveIdentifier(absent) {
				t.Fatalf("unexpected false positive for absent %q on dense 4096-identifier file", absent)
			}
		}
		for _, present := range []string{"fn0", "fn2048", "fn4095"} {
			if !idx.MayHaveIdentifier(present) {
				t.Fatalf("FALSE NEGATIVE for present %q on dense 4096-identifier file", present)
			}
		}

		// Even when the Bloom filter is saturated, escaped identifiers must never be missed.
		sb.WriteString("const escaped = M\\u0061th;\n")
		escapedSF := parseSource(sb.String(), "/dense_escaped.ts", core.ScriptKindTS)
		escapedIdx := BuildSourceTextIndex(escapedSF)
		if !escapedIdx.MayHaveIdentifier("Math") {
			t.Fatal("FALSE NEGATIVE for escaped Math on dense 4096-identifier file")
		}

		// Small multi-name sets (<= 10) still confirm verbatim hits on a dense
		// file so targeted pre-filters keep zero false positives.
		smallAbsent := []string{"Math", "JSON", "Reflect", "Atomics", "Intl", "window", "self", "global", "globalThis"}
		smallMatchCalls := 0
		if idx.MayHaveMatchingIdentifier(smallAbsent, func(string) bool {
			smallMatchCalls++
			return true
		}) {
			t.Fatal("unexpected false positive for <=10 absent names on dense 4096-identifier file")
		}
		if smallMatchCalls != 0 {
			t.Fatalf("match called %d times for <=10 absent names on dense file, want 0", smallMatchCalls)
		}

		// Large multi-name sets (> 10) on a saturated Bloom filter skip per-name
		// full-text confirmation and delegate conservatively to match(name) on
		// the first Bloom-hitting candidate.
		largeAbsent := []string{
			"AbortController", "AbortSignal", "AggregateError", "Blob", "BroadcastChannel",
			"DOMException", "Event", "EventTarget", "FinalizationRegistry", "FormData",
			"Headers", "MessageChannel", "Request", "Response", "WeakRef",
		}
		largeMatchCalls := 0
		if !idx.MayHaveMatchingIdentifier(largeAbsent, func(string) bool {
			largeMatchCalls++
			return true
		}) {
			t.Fatal("expected large candidate set on saturated Bloom filter to short-circuit conservatively")
		}
		if largeMatchCalls != 1 {
			t.Fatalf("match called %d times before conservative short-circuit, want 1", largeMatchCalls)
		}
		// When match rejects every candidate, MayHaveMatchingIdentifier must still return false.
		rejectedCalls := 0
		if idx.MayHaveMatchingIdentifier(largeAbsent, func(string) bool {
			rejectedCalls++
			return false
		}) {
			t.Fatal("MayHaveMatchingIdentifier returned true even though match rejected every candidate")
		}
		if rejectedCalls == 0 {
			t.Fatal("expected Bloom-hitting candidates on saturated filter to consult match without verbatim rejection")
		}
	})
}

func TestSourceFileMayHaveJSXInContext_SkipsIndexOnNonJSXFiles(t *testing.T) {
	sf := parseSource(strings.Repeat("emit(0);\n", 4096), "/plain.ts", core.ScriptKindTS)
	// Use an uncached RuleContext so every AllocsPerRun iteration exercises the
	// first lookup instead of hitting a FileCache populated during warm-up.
	ctx := rule.RuleContext{SourceFile: sf}

	allocs := testing.AllocsPerRun(10, func() {
		if SourceFileMayHaveJSXInContext(ctx) {
			t.Fatal("expected false for plain .ts file")
		}
	})
	if allocs != 0 {
		t.Fatalf("SourceFileMayHaveJSXInContext allocated %.1f times on non-JSX .ts file (built SourceTextIndex unnecessarily?)", allocs)
	}
}

func TestSourceTextIndex_MayHaveMatchingIdentifierLazy(t *testing.T) {
	t.Parallel()

	sf := parseSource("window; globalThis; self;\n", "/lazy.ts", core.ScriptKindTS)
	idx := BuildSourceTextIndex(sf)
	names := []string{"Math", "JSON", "window", "globalThis", "self"}
	var checked []string
	got := idx.MayHaveMatchingIdentifier(names, func(name string) bool {
		checked = append(checked, name)
		return name == "globalThis"
	})
	if !got {
		t.Fatal("expected true for globalThis")
	}
	if want := []string{"window", "globalThis"}; !slices.Equal(checked, want) {
		t.Fatalf("match checked %v, want %v", checked, want)
	}

	// Diagnostics fall back to checking match in order.
	broken := parseSource("const = ;", "/broken.ts", core.ScriptKindTS)
	brokenIdx := BuildSourceTextIndex(broken)
	checked = nil
	if !brokenIdx.MayHaveMatchingIdentifier([]string{"a", "b", "c"}, func(name string) bool {
		checked = append(checked, name)
		return name == "b"
	}) {
		t.Fatal("expected true on diagnostics when match returns true")
	}
	if want := []string{"a", "b"}; !slices.Equal(checked, want) {
		t.Fatalf("diagnostics match checked %v, want %v", checked, want)
	}
}

// TestSourceTextIndex_RandomizedSoundness constructs randomized JS/TS/TSX/JSX
// files mixing verbatim identifiers, escapes, line continuations, numbers,
// template literals, JSDoc, JSX, and syntax errors, and asserts ZERO false
// negatives against sf.HasIdentifier and AST JSX presence.
func TestSourceTextIndex_RandomizedSoundness(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(0x5eed1234, 0x9e3779b9))
	fragments := []string{
		`const foo = 1;`,
		`const bar_baz = "hello\nworld";`,
		`const p = \u0050romise;`,
		`const q = P\u{72}omise;`,
		`const r = Promis\u0065;`,
		`const h = "\x74hen";`,
		`const o = "\120romise";`,
		`const id = "Pro\mise";`,
		"const lc = \"ca\\\ntch\";",
		"const lcr = \"ca\\\r\ntch\";",
		"const tmpl = `line1\r\nline2`;",
		`const n1 = 1_000;`,
		`const n2 = 0x10;`,
		`const n3 = 1e400;`,
		`const n4 = .5;`,
		`const n5 = 0b10n;`,
		`const re = /\d+\s+\w+[\u0041-\u005a]/g;`,
		`class C { #priv = 1; #\u0061bc = 2; }`,
		`import { test } from "@rstest/core";`,
		`import { it } from "rstack/test";`,
		`const emoji = "\uD83D\uDE00";`,
		`const cafe = "caf\xe9";`,
		`const esc = "a\\b";`,
		`const cmp = a < b && c > d;`,
		`const jsx1 = <div />;`,
		`const jsx2 = <Foo / >;`,
		`const jsx3 = <><span>{x}</span></>;`,
		`/** @callback F * @param {number} a-b */`,
		`const broken = 123Promise;`,
		`const unclosed = <div`,
	}
	kinds := []struct {
		ext  string
		kind core.ScriptKind
	}{
		{".ts", core.ScriptKindTS},
		{".tsx", core.ScriptKindTSX},
		{".js", core.ScriptKindJS},
		{".jsx", core.ScriptKindJSX},
	}
	extraProbes := []string{
		"Promise", "then", "catch", "finally", "Infinity", "1000", "16", "0.5", "2n",
		"@rstest/core", "rstack/test", "#priv", "#abc", "😀", "café", `a\b`, "a_b", "line1\nline2",
	}

	for iter := range 200 {
		k := kinds[rng.IntN(len(kinds))]
		var sb strings.Builder
		count := 1 + rng.IntN(5)
		for range count {
			sb.WriteString(fragments[rng.IntN(len(fragments))])
			sb.WriteByte('\n')
		}
		src := sb.String()
		sf := parseSource(src, fmt.Sprintf("/fuzz_%d%s", iter, k.ext), k.kind)
		idx := BuildSourceTextIndex(sf)

		// Collect every AST identifier/literal text directly as the ground-truth set.
		var oracleNames []string
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier,
				ast.KindPrivateIdentifier,
				ast.KindStringLiteral,
				ast.KindNumericLiteral,
				ast.KindBigIntLiteral,
				ast.KindNoSubstitutionTemplateLiteral:
				oracleNames = append(oracleNames, n.Text())
			}
			n.ForEachChild(walk)
			return false
		}
		walk(sf.AsNode())

		for _, name := range oracleNames {
			if !idx.MayHaveIdentifier(name) {
				t.Fatalf("iter %d (%s): FALSE NEGATIVE for AST name %q in:\n%s", iter, k.ext, name, src)
			}
		}
		for _, probe := range extraProbes {
			if sf.HasIdentifier(probe) && !idx.MayHaveIdentifier(probe) {
				t.Fatalf("iter %d (%s): FALSE NEGATIVE for probe %q in:\n%s", iter, k.ext, probe, src)
			}
		}
		if astContainsJSX(sf) && !idx.MayHaveJSX(sf) {
			t.Fatalf("iter %d (%s): FALSE NEGATIVE for MayHaveJSX in:\n%s", iter, k.ext, src)
		}
	}
}

func BenchmarkSourceTextIndex_MultiRuleMisses(b *testing.B) {
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "export function fn%d(lineNumber: number) { return \"row\\t\" + lineNumber + \"\\n\" + /[\\u0041-\\u005a]\\s+\\d+/.match(\"\\x1b\"); }\n", i)
	}
	sf := parseSource(sb.String(), "/bench.ts", core.ScriptKindTS)
	querySets := [][]string{
		{"test", "it", "describe", "beforeAll", "beforeEach", "afterEach", "afterAll", "expect", "assert", "@rstest/core", "rstack/test", "@rstest/playwright", "rstest"},
		{"Math", "JSON", "window", "globalThis", "self", "global", "Reflect", "Intl", "Atomics", "Temporal"},
		{"then", "catch", "finally", "Promise", "all", "allSettled", "any", "race", "reject", "resolve", "withResolvers"},
		{"hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable"},
		{"undefined", "NaN", "Infinity", "arguments", "eval", "globalThis"},
	}

	b.Run("SourceTextIndex_BuildAndQueryAll", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			idx := BuildSourceTextIndex(sf)
			for _, set := range querySets {
				if idx.MayHaveAnyIdentifier(set...) {
					for _, name := range set {
						if idx.MayHaveIdentifier(name) {
							b.Fatalf("unexpected match for %q", name)
						}
					}
					b.Fatal("unexpected match")
				}
			}
		}
	})

	b.Run("SourceFileMayHaveAnyIdentifier_Repeated", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, set := range querySets {
				if SourceFileMayHaveAnyIdentifier(sf, set...) {
					b.Fatal("unexpected match")
				}
			}
		}
	})

	b.Run("Adaptive_SingleProbe", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
			if SourceFileMayHaveIdentifierInContext(ctx, "Promise") {
				b.Fatal("unexpected match")
			}
		}
	})

	b.Run("Adaptive_MultiRuleAllSets", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
			for _, set := range querySets {
				if SourceFileMayHaveAnyIdentifierInContext(ctx, set...) {
					b.Fatal("unexpected match")
				}
			}
		}
	})

	b.Run("Adaptive_EarlyHitMultiName", func(b *testing.B) {
		earlySF := parseSource("xs.every(fn);\n"+sb.String(), "/early.ts", core.ScriptKindTS)
		methods := []string{
			"every", "filter", "find", "findLast", "findIndex", "findLastIndex",
			"flatMap", "forEach", "map", "reduce", "reduceRight", "some",
		}
		b.ReportAllocs()
		for b.Loop() {
			var cache rule.FileCache
			ctx := (rule.RuleContext{SourceFile: earlySF}).WithFileCache(&cache)
			if !SourceFileMayHaveAnyIdentifierInContext(ctx, methods...) {
				b.Fatal("expected early match")
			}
		}
	})

	b.Run("HotToken_PresentHit", func(b *testing.B) {
		idx := BuildSourceTextIndex(sf)
		b.ReportAllocs()
		for b.Loop() {
			if !idx.MayHaveIdentifier("return") || !idx.MayHaveIdentifier("function") || !idx.MayHaveIdentifier("export") {
				b.Fatal("expected hit")
			}
		}
	})

	b.Run("HotToken_AbsentMiss", func(b *testing.B) {
		idx := BuildSourceTextIndex(sf)
		b.ReportAllocs()
		for b.Loop() {
			if idx.MayHaveIdentifier("Promise") || idx.MayHaveIdentifier("await") || idx.MayHaveIdentifier("require") {
				b.Fatal("unexpected hit")
			}
		}
	})
}

func TestSourceTextIndex_AdaptivePromotionAndZeroAllocSingleRule(t *testing.T) {
	var sb strings.Builder
	for i := range 60 {
		fmt.Fprintf(&sb, "export function fn%d(a: number) { return a + %d; }\n", i, i)
	}
	sf := parseSource(sb.String(), "/adaptive.ts", core.ScriptKindTS)

	// 1..8 single probes stay zero-alloc and do NOT build SourceTextIndex.
	cache := rule.NewFileCache()
	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(cache)
	if PeekSourceTextIndex(ctx) != nil {
		t.Fatal("fresh FileCache must have nil Peek(ctx)")
	}
	probes := []string{"Promise", "RegExp", "eval", "Symbol", "Proxy", "Reflect", "WeakMap", "WeakSet"}
	for i, name := range probes {
		if SourceFileMayHaveIdentifierInContext(ctx, name) {
			t.Fatalf("unexpected hit for %q", name)
		}
		if PeekSourceTextIndex(ctx) != nil {
			t.Fatalf("probe #%d (%q) promoted SourceTextIndex early", i+1, name)
		}
	}
	// Probe #9 exceeds threshold and promotes to SourceTextIndex.
	if SourceFileMayHaveIdentifierInContext(ctx, "Map") {
		t.Fatal("unexpected hit for Map")
	}
	idx := PeekSourceTextIndex(ctx)
	if idx == nil {
		t.Fatal("probe #9 did not promote SourceTextIndex")
	}
	if SourceTextIndexFor(ctx) != idx {
		t.Fatal("For(ctx) did not return promoted SourceTextIndex")
	}
	// Subsequent probes hit the promoted index.
	if !SourceFileMayHaveIdentifierInContext(ctx, "return") {
		t.Fatal("expected hit for present hot token return after promotion")
	}

	// A single large multi-name query (>8 names) where all candidates miss
	// promotes after exhausting the 8-probe cold budget.
	largeCache := rule.NewFileCache()
	largeCtx := (rule.RuleContext{SourceFile: sf}).WithFileCache(largeCache)
	largeNames := []string{"Promise", "RegExp", "eval", "Symbol", "Proxy", "Reflect", "WeakMap", "WeakSet", "Map"}
	if SourceFileMayHaveAnyIdentifierInContext(largeCtx, largeNames...) {
		t.Fatal("unexpected hit for largeNames")
	}
	if PeekSourceTextIndex(largeCtx) == nil {
		t.Fatal("9-name all-miss MayHaveAnyIdentifierInContext did not promote")
	}

	// Matching multi-name query (>8 names) where all candidates miss also promotes.
	matchCache := rule.NewFileCache()
	matchCtx := (rule.RuleContext{SourceFile: sf}).WithFileCache(matchCache)
	if SourceFileMayHaveMatchingIdentifierInContext(matchCtx, largeNames, func(string) bool { return true }) {
		t.Fatal("unexpected hit for MayHaveMatchingIdentifierInContext")
	}
	if PeekSourceTextIndex(matchCtx) == nil {
		t.Fatal("9-name all-miss MayHaveMatchingIdentifierInContext did not promote")
	}

	// Cold 12-name query where candidate 0 ("every") hits early at byte 3 stays
	// zero-alloc and does NOT build SourceTextIndex, while an all-miss 12-name
	// query promotes after the 8th miss.
	twelveNames := []string{
		"every", "filter", "find", "findLast", "findIndex", "findLastIndex",
		"flatMap", "forEach", "map", "reduce", "reduceRight", "some",
	}
	earlyHitSF := parseSource("xs.every(fn);\n"+sb.String(), "/early_hit.ts", core.ScriptKindTS)
	earlyCache := rule.NewFileCache()
	earlyCtx := (rule.RuleContext{SourceFile: earlyHitSF}).WithFileCache(earlyCache)
	if !SourceFileMayHaveAnyIdentifierInContext(earlyCtx, twelveNames...) {
		t.Fatal("expected early hit for \"every\"")
	}
	if PeekSourceTextIndex(earlyCtx) != nil {
		t.Fatal("12-name cold call with candidate-0 hit unexpectedly built SourceTextIndex")
	}
	if got := bumpPreFilterProbes(earlyCache.PreFilterSlot(), 0); got != 1 {
		t.Fatalf("12-name cold call with candidate-0 hit charged %d probes, want 1", got)
	}
	earlyAllocs := testing.AllocsPerRun(50, func() {
		var localCache rule.FileCache
		localCtx := (rule.RuleContext{SourceFile: earlyHitSF}).WithFileCache(&localCache)
		if !SourceFileMayHaveAnyIdentifierInContext(localCtx, twelveNames...) {
			t.Fatal("expected early hit")
		}
		if PeekSourceTextIndex(localCtx) != nil {
			t.Fatal("unexpected SourceTextIndex build on early hit")
		}
	})
	if earlyAllocs != 0 {
		t.Fatalf("12-name cold call with candidate-0 hit allocated %.1f times, want 0", earlyAllocs)
	}

	// Same 12 names when all 12 miss promotes after the 8th miss (on probe #9).
	allMissCache := rule.NewFileCache()
	allMissCtx := (rule.RuleContext{SourceFile: sf}).WithFileCache(allMissCache)
	if SourceFileMayHaveAnyIdentifierInContext(allMissCtx, twelveNames...) {
		t.Fatal("unexpected hit when all 12 names are absent")
	}
	if PeekSourceTextIndex(allMissCtx) == nil {
		t.Fatal("12-name all-miss cold call did not promote SourceTextIndex")
	}
	if got := bumpPreFilterProbes(allMissCache.PreFilterSlot(), 0); got != 9 {
		t.Fatalf("12-name all-miss cold call charged %d probes before promotion, want 9", got)
	}

	// Escaped candidate 0 in a 12-name cold call must never produce a false
	// negative even though candidates 0..7 miss verbatim before promotion.
	escapedEarlySF := parseSource("const x = \\u0065very;\n"+sb.String(), "/escaped_early.ts", core.ScriptKindTS)
	escapedEarlyCtx := (rule.RuleContext{SourceFile: escapedEarlySF}).WithFileCache(rule.NewFileCache())
	if !SourceFileMayHaveAnyIdentifierInContext(escapedEarlyCtx, twelveNames...) {
		t.Fatal("FALSE NEGATIVE for escaped candidate 0 in 12-name cold call")
	}
	if PeekSourceTextIndex(escapedEarlyCtx) == nil {
		t.Fatal("expected escaped candidate 0 in 12-name cold call to promote after 8 verbatim misses")
	}

	// Partial cold budget (6 prior probes): hit on candidate 1 (probe #8) does
	// not promote; miss through candidate 1 promotes on candidate 2 (probe #9).
	partialHitSF := parseSource("xs.filter(fn);\n"+sb.String(), "/partial_hit.ts", core.ScriptKindTS)
	partialHitCache := rule.NewFileCache()
	bumpPreFilterProbes(partialHitCache.PreFilterSlot(), 6)
	partialHitCtx := (rule.RuleContext{SourceFile: partialHitSF}).WithFileCache(partialHitCache)
	if !SourceFileMayHaveAnyIdentifierInContext(partialHitCtx, twelveNames...) {
		t.Fatal("expected hit on candidate 1 within remaining cold budget")
	}
	if PeekSourceTextIndex(partialHitCtx) != nil {
		t.Fatal("hit at exact threshold probe #8 unexpectedly promoted SourceTextIndex")
	}

	// Cold 12-name MayHaveMatchingIdentifierInContext:
	// (a) early hit stays zero-alloc and does not build SourceTextIndex;
	// (b) rejected verbatim hit before promotion is never passed to match twice
	//     and an escaped earlier candidate is still caught after promotion.
	earlyMatchAllocs := testing.AllocsPerRun(50, func() {
		var localCache rule.FileCache
		localCtx := (rule.RuleContext{SourceFile: earlyHitSF}).WithFileCache(&localCache)
		if !SourceFileMayHaveMatchingIdentifierInContext(localCtx, twelveNames, func(name string) bool {
			return name == "every"
		}) {
			t.Fatal("expected early matching hit")
		}
		if PeekSourceTextIndex(localCtx) != nil {
			t.Fatal("unexpected SourceTextIndex build on early matching hit")
		}
	})
	if earlyMatchAllocs != 0 {
		t.Fatalf("12-name cold MayHaveMatchingIdentifierInContext early hit allocated %.1f times, want 0", earlyMatchAllocs)
	}

	rejectedThenEscapedSF := parseSource("xs.every(fn); const y = \\u0066ilter;\n"+sb.String(), "/rejected_escaped.ts", core.ScriptKindTS)
	rejectedThenEscapedCtx := (rule.RuleContext{SourceFile: rejectedThenEscapedSF}).WithFileCache(rule.NewFileCache())
	matchCalls := map[string]int{}
	if !SourceFileMayHaveMatchingIdentifierInContext(rejectedThenEscapedCtx, twelveNames, func(name string) bool {
		matchCalls[name]++
		return name == "filter"
	}) {
		t.Fatal("FALSE NEGATIVE for escaped \"filter\" after rejected verbatim \"every\"")
	}
	if matchCalls["every"] != 1 {
		t.Fatalf("match(\"every\") called %d times, want 1", matchCalls["every"])
	}
	if matchCalls["filter"] != 1 {
		t.Fatalf("match(\"filter\") called %d times, want 1", matchCalls["filter"])
	}

	// Edge cases: empty names and nil FileCache.
	if SourceFileMayHaveAnyIdentifierInContext(earlyCtx) {
		t.Fatal("empty MayHaveAnyIdentifierInContext must return false")
	}
	if !SourceFileMayHaveAnyIdentifierInContext(rule.RuleContext{SourceFile: earlyHitSF}, twelveNames...) {
		t.Fatal("nil FileCache MayHaveAnyIdentifierInContext must still match")
	}
	if SourceFileMayHaveAnyIdentifierInContext(rule.RuleContext{SourceFile: sf}, twelveNames...) {
		t.Fatal("nil FileCache MayHaveAnyIdentifierInContext unexpectedly matched")
	}

	// Single-rule run with a pre-allocated FileCache allocates 0 times.
	allocs := testing.AllocsPerRun(50, func() {
		localCache := rule.FileCache{}
		localCtx := (rule.RuleContext{SourceFile: sf}).WithFileCache(&localCache)
		if SourceFileMayHaveIdentifierInContext(localCtx, "Promise") {
			t.Fatal("unexpected hit")
		}
		if !SourceFileMayHaveIdentifierInContext(localCtx, "return") {
			t.Fatal("expected hit")
		}
	})
	if allocs != 0 {
		t.Fatalf("low-probe single-rule pass allocated %.1f times, want 0", allocs)
	}

	// JSX-only queries on a .tsx file memoize directly on FileCache without
	// building a full SourceTextIndex.
	tsxSF := parseSource("export const C = () => <div />;\n", "/comp.tsx", core.ScriptKindTSX)
	tsxCache := rule.NewFileCache()
	tsxCtx := (rule.RuleContext{SourceFile: tsxSF}).WithFileCache(tsxCache)
	for range 20 {
		if !SourceFileMayHaveJSXInContext(tsxCtx) {
			t.Fatal("expected JSX match on .tsx file")
		}
	}
	if PeekSourceTextIndex(tsxCtx) != nil {
		t.Fatal("JSX-only queries unnecessarily built SourceTextIndex")
	}
}

func TestSourceTextIndex_HotTokensAndTwoByteSyntax(t *testing.T) {
	t.Parallel()

	t.Run("hot tokens exact boundary and escape soundness", func(t *testing.T) {
		t.Parallel()
		// Substrings must NOT trigger hotTokenMask.
		subSF := parseSource("const beforeEachCall = 1; const myPromise = 2; const format = 3; const returned = 4;\n", "/sub.ts", core.ScriptKindTS)
		subIdx := BuildSourceTextIndex(subSF)
		for _, absent := range []string{"for", "Promise", "return", "this", "async", "await", "require", "class", "import", "length", "Object", "Array"} {
			if subIdx.MayHaveIdentifier(absent) {
				t.Fatalf("hot token %q had false positive on substring-only file", absent)
			}
		}

		// Present verbatim hot tokens at start, middle, and EOF.
		presentSF := parseSource("import x from 'y'; export async function f() { for (const a of x) { if (a.length) return this; } }\nPromise", "/present.ts", core.ScriptKindTS)
		presentIdx := BuildSourceTextIndex(presentSF)
		for _, present := range []string{"import", "export", "async", "function", "for", "length", "return", "this", "Promise"} {
			if !presentIdx.MayHaveIdentifier(present) {
				t.Fatalf("hot token %q had FALSE NEGATIVE", present)
			}
		}

		// Escaped hot token must still be caught via non-verbatim fallback.
		escSF := parseSource(`const p = \u0050romise; const r = "ret\u0075rn"; const inf = 1e400;`, "/esc.ts", core.ScriptKindTS)
		escIdx := BuildSourceTextIndex(escSF)
		for _, target := range []string{"Promise", "return", "Infinity"} {
			if !escIdx.MayHaveIdentifier(target) {
				t.Fatalf("escaped/normalized hot token %q had FALSE NEGATIVE", target)
			}
		}
	})

	t.Run("pre-filter slot probe saturation and JSX state", func(t *testing.T) {
		t.Parallel()
		var nilSlot *rule.FilePreFilterSlot
		if got := bumpPreFilterProbes(nilSlot, 3); got != 0 {
			t.Fatalf("bumpPreFilterProbes(nil, 3) = %d, want 0", got)
		}
		if _, ok := peekPreFilterJSX(nilSlot); ok {
			t.Fatal("peekPreFilterJSX(nil) must report ok=false")
		}
		setPreFilterJSX(nilSlot, true)

		var slot rule.FilePreFilterSlot
		if got := bumpPreFilterProbes(&slot, 0); got != 0 {
			t.Fatalf("bumpPreFilterProbes(0) = %d, want 0", got)
		}
		if got := bumpPreFilterProbes(&slot, -5); got != 0 {
			t.Fatalf("bumpPreFilterProbes(-5) = %d, want 0", got)
		}
		if got := bumpPreFilterProbes(&slot, 3); got != 3 {
			t.Fatalf("bumpPreFilterProbes(3) = %d, want 3", got)
		}
		setPreFilterJSX(&slot, false)
		if got, ok := peekPreFilterJSX(&slot); !ok || got {
			t.Fatalf("peekPreFilterJSX() = (%v, %v), want (false, true)", got, ok)
		}
		if got := bumpPreFilterProbes(&slot, 6); got != 9 {
			t.Fatalf("bumpPreFilterProbes(6) = %d, want 9", got)
		}
		// Bumping probes must not clobber JSX bits and vice versa.
		if got, ok := peekPreFilterJSX(&slot); !ok || got {
			t.Fatalf("peekPreFilterJSX() after probe bump = (%v, %v), want (false, true)", got, ok)
		}
		setPreFilterJSX(&slot, true)
		if got, ok := peekPreFilterJSX(&slot); !ok || !got {
			t.Fatalf("peekPreFilterJSX() = (%v, %v), want (true, true)", got, ok)
		}
		if got := bumpPreFilterProbes(&slot, 1<<20); got != ^uint16(0) {
			t.Fatalf("bumpPreFilterProbes(overflow) = %d, want %d", got, ^uint16(0))
		}
		if got := bumpPreFilterProbes(&slot, 1); got != ^uint16(0) {
			t.Fatalf("bumpPreFilterProbes(post-saturation) = %d, want %d", got, ^uint16(0))
		}
		if got, ok := peekPreFilterJSX(&slot); !ok || !got {
			t.Fatalf("peekPreFilterJSX() after saturation = (%v, %v), want (true, true)", got, ok)
		}
	})

	t.Run("MayHaveEscapedIdentifier", func(t *testing.T) {
		t.Parallel()
		plainSF := parseSource(`try { run("a\tb\n"); /\d+/.test("1"); } catch (e) {} finally {}`, "/plain.ts", core.ScriptKindTS)
		plainIdx := BuildSourceTextIndex(plainSF)
		if plainIdx.MayHaveEscapedIdentifier() {
			t.Fatal("empty MayHaveEscapedIdentifier must return false")
		}
		if plainIdx.MayHaveEscapedIdentifier("catch", "finally") {
			t.Fatal("unrelated escapes must not trigger MayHaveEscapedIdentifier")
		}
		if !plainIdx.MayHaveEscapedIdentifier("a\tb") {
			t.Fatal("expected MayHaveEscapedIdentifier hit for tab escape")
		}

		for _, tc := range []struct {
			name   string
			code   string
			target string
		}{
			{"hex escape", `promise["\x63atch"](fn)`, "catch"},
			{"unicode end escape", `promise["catc\u0068"](fn)`, "catch"},
			{"line continuation", "promise[\"cat\\\nch\"](fn)", "catch"},
			{"non-ASCII escape", `const s = "caf\xe9";`, "café"},
		} {
			sf := parseSource(tc.code, "/"+tc.name+".ts", core.ScriptKindTS)
			idx := BuildSourceTextIndex(sf)
			if !idx.MayHaveEscapedIdentifier(tc.target) {
				t.Fatalf("%s: MayHaveEscapedIdentifier(%q) = false, want true", tc.name, tc.target)
			}
		}

		var nilIdx *SourceTextIndex
		if !nilIdx.MayHaveEscapedIdentifier("catch") {
			t.Fatal("nil index must conservatively return true for non-empty names")
		}
		if nilIdx.MayHaveEscapedIdentifier() {
			t.Fatal("nil index must return false for empty names")
		}
	})

	t.Run("mayOverflowFloat64 parity", func(t *testing.T) {
		t.Parallel()
		for _, nonOverflow := range []string{
			`foo.eval(); bar.enter();`,
			`const a = 0x1e+5;`,
			`const b = 0x` + strings.Repeat("1", 100) + `z` + strings.Repeat("2", 160) + `;`,
			`const c = 0x` + strings.Repeat("0", 255) + `;`,
		} {
			if mayOverflowFloat64(nonOverflow) {
				t.Fatalf("mayOverflowFloat64(%q) = true, want false", nonOverflow)
			}
		}
		for _, src := range []string{
			`1e400`, `1.e+400`, `.5e-400`,
			`0x` + strings.Repeat("f_", 255) + `f`,
			`0x` + strings.Repeat("0", 128) + strings.Repeat("a", 128),
			`2` + strings.Repeat("_0", 308),
		} {
			if !mayOverflowFloat64(src) {
				t.Fatalf("mayOverflowFloat64(%q) = false, want true", src)
			}
		}

		// Verify hex mode resets the digit run on 0x and tracks hex digits cleanly.
		var st floatOverflowState
		st = st.stepDigit() // '0'
		if st.digits != 1 || st.inHex {
			t.Fatalf("after '0': %+v", st)
		}
		st = st.stepNonDigitIdent("0x123z", 1, '0') // 'x'
		if !st.inHex || st.digits != 0 {
			t.Fatalf("after 'x': %+v", st)
		}
		st = st.stepDigit() // '1'
		st = st.stepDigit() // '2'
		st = st.stepDigit() // '3'
		if !st.inHex || st.digits != 3 {
			t.Fatalf("after hex digits '123': %+v, want inHex=true digits=3", st)
		}
		st = st.stepNonDigitIdent("0x123z", 5, '3') // 'z' exits hex mode and clears digits
		if st.inHex || st.digits != 0 {
			t.Fatalf("after 'z': %+v, want inHex=false digits=0", st)
		}
	})
}
