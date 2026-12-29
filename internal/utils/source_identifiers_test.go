package utils

// cspell:ignore romise omise Promis allback llback erload mred

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func parseTestSourceFile(src string, fileName string, scriptKind core.ScriptKind) *ast.SourceFile {
	return tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath(fileName),
		PathKey:  tspath.PathKey(fileName),
	}, src, scriptKind)
}

func TestSourceFileMayHaveIdentifier_Soundness(t *testing.T) {
	tests := []struct {
		name       string
		code       string
		target     string
		fileName   string
		scriptKind core.ScriptKind
		wantExact  bool // expected sf.HasIdentifier(target)
	}{
		// Plain identifiers and literals
		{name: "plain identifier", code: `const x = Promise;`, target: "Promise", wantExact: true},
		{name: "property access", code: `obj.Promise();`, target: "Promise", wantExact: true},
		{name: "private identifier", code: `class C { #Promise = 1; }`, target: "#Promise", wantExact: true},
		{name: "string literal double", code: `const s = "Promise";`, target: "Promise", wantExact: true},
		{name: "string literal single", code: `const s = 'Promise';`, target: "Promise", wantExact: true},
		{name: "template literal", code: "const s = `Promise`;", target: "Promise", wantExact: true},

		// Unicode escapes in identifiers & private identifiers
		{name: "identifier unicode escape start", code: `const x = \u0050romise;`, target: "Promise", wantExact: true},
		{name: "identifier extended unicode escape", code: `const x = \u{50}romise;`, target: "Promise", wantExact: true},
		{name: "identifier extended unicode leading zeros", code: `const x = \u{000000000050}romise;`, target: "Promise", wantExact: true},
		{name: "identifier unicode escape middle", code: `const x = P\u0072omise;`, target: "Promise", wantExact: true},
		{name: "identifier unicode escape end", code: `const x = Promis\u0065;`, target: "Promise", wantExact: true},
		{name: "private identifier unicode escape", code: `class C { #\u0050romise = 1; }`, target: "#Promise", wantExact: true},
		{name: "escaped identifier alongside substring false match", code: `const myPromise = 1; const x = \u0050romise;`, target: "Promise", wantExact: true},

		// Unicode escapes in strings and templates (including non-ASCII & surrogates)
		{name: "string unicode escape", code: `const s = "\u0050romise";`, target: "Promise", wantExact: true},
		{name: "string extended unicode escape", code: `const s = "\u{50}romise";`, target: "Promise", wantExact: true},
		{name: "template unicode escape", code: "const s = `\\u0050romise`;", target: "Promise", wantExact: true},
		{name: "string surrogate pair escape", code: `const s = "\uD83D\uDE00";`, target: "😀", wantExact: true},
		{name: "string astral extended escape", code: `const s = "\u{1F600}";`, target: "😀", wantExact: true},

		// Hex escapes
		{name: "string hex escape", code: `const s = "\x50romise";`, target: "Promise", wantExact: true},
		{name: "template hex escape", code: "const s = `\\x50romise`;", target: "Promise", wantExact: true},
		{name: "string latin-1 hex escape", code: `const s = "caf\xe9";`, target: "café", wantExact: true},

		// Octal escapes (including sloppy-mode JS)
		{name: "string octal escape TS", code: `const s = "\120romise";`, target: "Promise", wantExact: true},
		{name: "string octal escape sloppy JS", code: `const s = "\120romise";`, target: "Promise", fileName: "/sloppy.js", scriptKind: core.ScriptKindJS, wantExact: true},
		{name: "string nul escape", code: `const s = "\0";`, target: "\x00", wantExact: true},
		{name: "string nul followed by 8", code: `const s = "\08";`, target: "\x008", wantExact: true},
		{name: "string octal 012 followed by 0", code: `const s = "\0120";`, target: "\n0", wantExact: true},
		{name: "string octal latin-1", code: `const s = "caf\351";`, target: "café", wantExact: true},
		{name: "string octal 2-digit 47", code: `const s = "\47";`, target: "'", wantExact: true},

		// Identity escapes (including unterminated strings and \8 / \9 / non-ASCII)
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

		// Control character escapes when target contains control chars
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
		{name: "numeric overflow 256-digit hex to Infinity", code: `const x = 0x` + strings.Repeat("f", 256) + `;`, target: "Infinity", wantExact: true},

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

		// Syntax-error recovery: numeric literal immediately followed by identifier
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
		{name: "scientific plus underscore digit followed by ident", code: `const x = 1e+_5Promise;`, target: "Promise", wantExact: true},
		{name: "dot float scientific plus underscore followed by ident", code: `const x = .5e+_Promise;`, target: "Promise", wantExact: true},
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
			fileName := tc.fileName
			if fileName == "" {
				fileName = "/test.ts"
			}
			scriptKind := tc.scriptKind
			if scriptKind == core.ScriptKindUnknown {
				scriptKind = core.ScriptKindTS
			}
			sf := parseTestSourceFile(tc.code, fileName, scriptKind)
			gotSingle := SourceFileMayHaveIdentifier(sf, tc.target)
			gotAny := SourceFileMayHaveAnyIdentifier(sf, "nonexistent_sentinel_name", tc.target)
			matchCalls := map[string]int{}
			gotMatching := SourceFileMayHaveMatchingIdentifier(
				sf,
				[]string{"nonexistent_sentinel_name", tc.target},
				func(name string) bool {
					matchCalls[name]++
					return name == tc.target
				},
			)
			exact := sf.HasIdentifier(tc.target)

			if exact != tc.wantExact {
				t.Fatalf("unexpected oracle sf.HasIdentifier(%q) = %v, want %v (code: %q)", tc.target, exact, tc.wantExact, tc.code)
			}
			if exact && !gotSingle {
				t.Fatalf("FALSE NEGATIVE: SourceFileMayHaveIdentifier(%q) = false, but sf.HasIdentifier = true (code: %q)", tc.target, tc.code)
			}
			if exact && !gotAny {
				t.Fatalf("FALSE NEGATIVE: SourceFileMayHaveAnyIdentifier(%q) = false, but sf.HasIdentifier = true (code: %q)", tc.target, tc.code)
			}
			if exact && !gotMatching {
				t.Fatalf("FALSE NEGATIVE: SourceFileMayHaveMatchingIdentifier(%q) = false, but sf.HasIdentifier = true (code: %q)", tc.target, tc.code)
			}
			for name, count := range matchCalls {
				if count > 1 {
					t.Fatalf("match(%q) invoked %d times, want at most 1 (code: %q)", name, count, tc.code)
				}
			}
		})
	}
}

func TestSourceFileMayHaveIdentifier_NilAndEmpty(t *testing.T) {
	if !SourceFileMayHaveIdentifier(nil, "Promise") {
		t.Fatal("expected nil SourceFile to return true conservatively")
	}
	if !SourceFileMayHaveAnyIdentifier(nil, "Promise", "Array") {
		t.Fatal("expected nil SourceFile with non-empty names to return true conservatively")
	}
	if SourceFileMayHaveAnyIdentifier(nil) {
		t.Fatal("expected empty names list to return false even for nil SourceFile")
	}
	sf := parseTestSourceFile(`const x = 1;`, "/test.ts", core.ScriptKindTS)
	if SourceFileMayHaveAnyIdentifier(sf) {
		t.Fatal("expected empty names list to return false")
	}
	if couldBeNormalizedNumericLiteral("", "") {
		t.Fatal("expected empty name not to be treated as numeric literal")
	}
	if SourceTextMayContainEscapedIdentifier(`const s = "hello\nworld";`, "then", "catch", "finally") {
		t.Fatal("expected ordinary newline escape not to match promise chain names")
	}
	if !SourceTextMayContainEscapedIdentifier(`promise["\x74hen"](fn)`, "then", "catch", "finally") {
		t.Fatal("expected hex escape to match promise chain names")
	}
	// Verify sloppy-mode JS octal escape diagnostics and soundness directly.
	sloppyOctal := parseTestSourceFile(`var s = "\120romise";`, "/sloppy.js", core.ScriptKindJS)
	t.Logf("sloppy JS octal escape: diagnostics=%d jsDocDiagnostics=%d hasIdentifier=%v",
		len(sloppyOctal.Diagnostics()), len(sloppyOctal.JSDocDiagnostics()), sloppyOctal.HasIdentifier("Promise"))
	if !SourceFileMayHaveIdentifier(sloppyOctal, "Promise") {
		t.Fatal("expected sloppy JS octal escape to be detected")
	}
}

func TestSourceFileMayHaveIdentifier_PrecisionAndZeroASTWalk(t *testing.T) {
	// Every case below must return want without triggering SourceFile.HasIdentifier's
	// AST walk / map allocation. We verify zero allocations on genuinely cold
	// SourceFiles via testing.AllocsPerRun.
	cases := []struct {
		name   string
		code   string
		target string
		want   bool
	}{
		// Plain miss
		{name: "plain miss", code: `export function add(a: number, b: number) { return a + b; }`, target: "Promise", want: false},
		// Boundary precision: substrings inside longer identifiers must reject cleanly
		{name: "myPromise rejected", code: `const myPromise = 1; const PromiseLike = 2;`, target: "Promise", want: false},
		{name: "lineNumber rejected for Number", code: `const lineNumber = 1; const columnNumber = 2;`, target: "Number", want: false},
		{name: "isNaN rejected for NaN", code: `if (isNaN(x)) {}`, target: "NaN", want: false},
		{name: "Uint8Array rejected for Array", code: `const buf = new Uint8Array(8); type A = ReadonlyArray<string>;`, target: "Array", want: false},
		{name: "globalThis rejected for global", code: `const g = globalThis; const globalState = 1;`, target: "global", want: false},
		{name: "modules rejected for module", code: `const modules = []; const submodule = 1;`, target: "module", want: false},
		{name: "required rejected for require", code: `const required = true; const requires = false;`, target: "require", want: false},
		{name: "evaluate rejected for eval", code: `function evaluate(medieval: number) { return medieval; }`, target: "eval", want: false},
		{name: "first/parse/vars rejected for rs", code: `const first = parse(vars, chars);`, target: "rs", want: false},
		{name: "windowId rejected for window", code: `const windowId = mainWindow();`, target: "window", want: false},
		{name: "documentUri rejected for document", code: `const documentUri = documented();`, target: "document", want: false},
		{name: "expected rejected for expect", code: `const expected = unexpected();`, target: "expect", want: false},
		{name: "assertions rejected for assert", code: `const assertions = reassert();`, target: "assert", want: false},
		// Common backslash escapes that MUST NOT trigger HasIdentifier AST walk
		{name: "common string escapes", code: `const s = "hello\nworld\t\"quoted\"\'single\'\r\b\f\v\0";`, target: "Promise", want: false},
		{name: "windows path double backslashes", code: `const p = "C:\\Users\\Promise\\docs";`, target: "document", want: false},
		{name: "regex string double backslashes", code: `const r = new RegExp("\\d+\\s+\\w+");`, target: "document", want: false},
		{name: "ANSI hex escape", code: `const s = "\x1b[31mred\x1b[0m";`, target: "Promise", want: false},
		{name: "unicode control/BOM/emoji escapes", code: `const s = "\u001b\u200b\uFEFF\uD83D\uDE00\u{1F600}";`, target: "Promise", want: false},
		{name: "regex literal escapes", code: `const re = /\d+\s+\w+\D\S\W\B/; const re2 = /(\w)\1/;`, target: "Promise", want: false},
		{name: "regex literal escapes vs exports", code: `const re = /\s+/; const re2 = /\d+/;`, target: "exports", want: false},
		{name: "regex literal escapes vs window", code: `const re = /\w+/;`, target: "window", want: false},
		{name: "unicode range table escapes rejected", code: `const re = /[\u0041-\u005a\u0061-\u007a]/; const hex = "\x41-\x5a";`, target: "Math", want: false},
		{name: "windows comment path with backslash u", code: "// C:\\users\\foo\\bar\nconst x = 1;", target: "Promise", want: false},
		{name: "trailing backslash comment", code: `const x = 1; // \`, target: "Promise", want: false},
		// Infinity without scientific notation or long digit literal avoids HasIdentifier
		{name: "Infinity miss on plain code", code: `const x = 42; export function f(a: number) { return a + 1; }`, target: "Infinity", want: false},
		// JSDoc @callback in TS file is not reparsed and avoids HasIdentifier
		{name: "TS jsdoc callback does not trigger HasIdentifier", code: "/** @callback F\n * @param {number} a-b\n */\nexport const x = 1;\n", target: "a_b", want: false},
		// Fallbacks (escaped hits, line continuations, parse diagnostics) also NEVER trigger HasIdentifier
		{name: "escaped identifier hit zero allocs", code: `const x = \u0050romise;`, target: "Promise", want: true},
		{name: "line continuation fallback zero allocs", code: "const s = \"hello\\\nworld\";", target: "Promise", want: true},
		{name: "parse diagnostic fallback zero allocs", code: `const x = 1e+_Promise;`, target: "Promise", want: true},
		// Verbatim hits must ALSO avoid triggering HasIdentifier AST walk
		{name: "verbatim identifier hit", code: `const p = new Promise(() => {});`, target: "Promise", want: true},
		{name: "verbatim comment hit", code: `// Promise\nconst x = 1;`, target: "Promise", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Prepare 2 genuinely cold SourceFiles: one for AllocsPerRun's warmup,
			// one for the measured run. If SourceFile.HasIdentifier were ever
			// called on the cold file, collectIdentifiersForSourceFile would
			// allocate its map and allocs would be > 0.
			cold := [2]*ast.SourceFile{
				parseTestSourceFile(tc.code, "/cold0.ts", core.ScriptKindTS),
				parseTestSourceFile(tc.code, "/cold1.ts", core.ScriptKindTS),
			}
			idx := 0
			var got bool
			allocs := testing.AllocsPerRun(1, func() {
				got = SourceFileMayHaveIdentifier(cold[idx], tc.target)
				idx++
			})
			if got != tc.want {
				t.Fatalf("SourceFileMayHaveIdentifier(%q) = %v, want %v", tc.target, got, tc.want)
			}
			if allocs != 0 {
				t.Fatalf("SourceFileMayHaveIdentifier(%q) allocated %.0f times on cold SourceFile (triggered AST walk?)", tc.target, allocs)
			}
		})
	}
}

func TestSourceFileMayHaveAnyIdentifier_ZeroAllocsOnColdFiles(t *testing.T) {
	code := `
export function formatPath(lineNumber: number, globalThisRef: unknown) {
	const msg = "line\t" + lineNumber + "\n" + "C:\\Users\\docs\\file";
	const re = /\d+\s+\w+/g;
	const ansi = "\x1b[32m\u200b\uFEFF";
	return msg.replace(re, ansi);
}
`
	cold := [2]*ast.SourceFile{
		parseTestSourceFile(code, "/cold0.ts", core.ScriptKindTS),
		parseTestSourceFile(code, "/cold1.ts", core.ScriptKindTS),
	}
	idx := 0
	var got bool
	allocs := testing.AllocsPerRun(1, func() {
		got = SourceFileMayHaveAnyIdentifier(cold[idx], "RegExp", "global", "window", "self", "Promise", "document")
		idx++
	})
	if got {
		t.Fatal("expected false for file without any standalone target identifier")
	}
	if allocs != 0 {
		t.Fatalf("SourceFileMayHaveAnyIdentifier allocated %.0f times on cold SourceFile", allocs)
	}
}

func TestSourceFileMayHaveMatchingIdentifier(t *testing.T) {
	t.Run("non-matching file never invokes match and allocates nothing", func(t *testing.T) {
		code := `
export function formatPath(lineNumber: number, globalThisRef: unknown) {
	const msg = "line\t" + lineNumber + "\n" + "C:\\Users\\docs\\file";
	const re = /\d+\s+\w+/g;
	return msg.replace(re, "");
}
`
		names := []string{"RegExp", "global", "window", "self", "Promise", "document"}
		cold := [2]*ast.SourceFile{
			parseTestSourceFile(code, "/cold0.ts", core.ScriptKindTS),
			parseTestSourceFile(code, "/cold1.ts", core.ScriptKindTS),
		}
		idx := 0
		matchCalls := 0
		var got bool
		allocs := testing.AllocsPerRun(1, func() {
			got = SourceFileMayHaveMatchingIdentifier(cold[idx], names, func(string) bool {
				matchCalls++
				return true
			})
			idx++
		})
		if got {
			t.Fatal("expected false for non-matching file")
		}
		if matchCalls != 0 {
			t.Fatalf("match called %d times on non-matching file, want 0", matchCalls)
		}
		if allocs != 0 {
			t.Fatalf("SourceFileMayHaveMatchingIdentifier allocated %.0f times, want 0", allocs)
		}
	})

	t.Run("defers match until verbatim hit and stops on first declared match", func(t *testing.T) {
		code := "//" + strings.Repeat("x", 65536) + "\nwindow; globalThis; self;\n"
		sf := parseTestSourceFile(code, "/long.ts", core.ScriptKindTS)
		names := []string{"Math", "JSON", "window", "globalThis", "self"}
		var checked []string
		got := SourceFileMayHaveMatchingIdentifier(sf, names, func(name string) bool {
			checked = append(checked, name)
			return name == "globalThis"
		})
		if !got {
			t.Fatal("expected true for declared globalThis")
		}
		if want := []string{"window", "globalThis"}; !slices.Equal(checked, want) {
			t.Fatalf("match checked %v, want %v (must skip non-occurring Math/JSON and stop before self)", checked, want)
		}
	})

	t.Run("rejected verbatim match is not re-checked on escape fallback", func(t *testing.T) {
		code := "window; const escaped = M\\u0061th;\n"
		sf := parseTestSourceFile(code, "/escaped.ts", core.ScriptKindTS)
		names := []string{"window", "JSON", "Math", "Reflect"}
		var checked []string
		got := SourceFileMayHaveMatchingIdentifier(sf, names, func(name string) bool {
			checked = append(checked, name)
			return name == "Math"
		})
		if !got {
			t.Fatal("expected true for unicode-escaped Math")
		}
		if want := []string{"window", "Math"}; !slices.Equal(checked, want) {
			t.Fatalf("match checked %v, want %v", checked, want)
		}
	})

	t.Run("parse diagnostics fall back conservatively to match", func(t *testing.T) {
		sf := parseTestSourceFile("const = ;", "/broken.ts", core.ScriptKindTS)
		var checked []string
		got := SourceFileMayHaveMatchingIdentifier(sf, []string{"a", "b", "c"}, func(name string) bool {
			checked = append(checked, name)
			return name == "b"
		})
		if !got {
			t.Fatal("expected true on parse diagnostics when match succeeds")
		}
		if want := []string{"a", "b"}; !slices.Equal(checked, want) {
			t.Fatalf("match checked %v, want %v", checked, want)
		}
	})

	t.Run("empty names, nil match, and nil sourceFile", func(t *testing.T) {
		sf := parseTestSourceFile("Math;", "/ok.ts", core.ScriptKindTS)
		if SourceFileMayHaveMatchingIdentifier(sf, nil, func(string) bool { return true }) {
			t.Fatal("empty names returned true")
		}
		if SourceFileMayHaveMatchingIdentifier(sf, []string{"Math"}, nil) {
			t.Fatal("nil match returned true")
		}
		if !SourceFileMayHaveMatchingIdentifier(nil, []string{"Math"}, func(name string) bool { return name == "Math" }) {
			t.Fatal("nil sourceFile with matching predicate returned false")
		}
	})

	t.Run("single-pass escape scan on review fixture with zero allocs", func(t *testing.T) {
		code := `const data = "` + strings.Repeat(`\n`, 16384) + `";` + "\nexport const clock = /^\\d\\d:\\d\\d$/;"
		noObjCallsNames := []string{
			"Math", "JSON", "window", "globalThis", "self",
			"global", "Reflect", "Intl", "Atomics", "Temporal",
		}
		documentNames := []string{"document", "globalThis", "window", "self", "global"}

		t.Run("no_obj_calls undeclared window", func(t *testing.T) {
			cold := [2]*ast.SourceFile{
				parseTestSourceFile(code, "/cold0.js", core.ScriptKindJS),
				parseTestSourceFile(code, "/cold1.js", core.ScriptKindJS),
			}
			idx := 0
			var checked [4]string
			checkedLen := 0
			var got bool
			allocs := testing.AllocsPerRun(1, func() {
				checkedLen = 0
				got = SourceFileMayHaveMatchingIdentifier(cold[idx], noObjCallsNames, func(name string) bool {
					if checkedLen < len(checked) {
						checked[checkedLen] = name
					}
					checkedLen++
					return false
				})
				idx++
			})
			if got {
				t.Fatal("expected false when no escape-matching candidate is declared")
			}
			if want := []string{"window"}; checkedLen != len(want) || !slices.Equal(checked[:checkedLen], want) {
				t.Fatalf("match checked %v (count=%d), want %v", checked[:min(checkedLen, len(checked))], checkedLen, want)
			}
			if allocs != 0 {
				t.Fatalf("SourceFileMayHaveMatchingIdentifier allocated %.0f times, want 0", allocs)
			}
		})

		t.Run("no_obj_calls declared window", func(t *testing.T) {
			sf := parseTestSourceFile(code, "/clock.js", core.ScriptKindJS)
			var checked []string
			got := SourceFileMayHaveMatchingIdentifier(sf, noObjCallsNames, func(name string) bool {
				checked = append(checked, name)
				return name == "window"
			})
			if !got {
				t.Fatal("expected true when escape-matching candidate window is declared")
			}
			if want := []string{"window"}; !slices.Equal(checked, want) {
				t.Fatalf("match checked %v, want %v", checked, want)
			}
		})

		t.Run("no_document_cookie undeclared document and window", func(t *testing.T) {
			cold := [2]*ast.SourceFile{
				parseTestSourceFile(code, "/cold0.js", core.ScriptKindJS),
				parseTestSourceFile(code, "/cold1.js", core.ScriptKindJS),
			}
			idx := 0
			var checked [4]string
			checkedLen := 0
			var got bool
			allocs := testing.AllocsPerRun(1, func() {
				checkedLen = 0
				got = SourceFileMayHaveMatchingIdentifier(cold[idx], documentNames, func(name string) bool {
					if checkedLen < len(checked) {
						checked[checkedLen] = name
					}
					checkedLen++
					return false
				})
				idx++
			})
			if got {
				t.Fatal("expected false when neither document nor window is declared")
			}
			if want := []string{"document", "window"}; checkedLen != len(want) || !slices.Equal(checked[:checkedLen], want) {
				t.Fatalf("match checked %v (count=%d), want %v", checked[:min(checkedLen, len(checked))], checkedLen, want)
			}
			if allocs != 0 {
				t.Fatalf("SourceFileMayHaveMatchingIdentifier allocated %.0f times, want 0", allocs)
			}
		})
	})

	t.Run("single-pass escape scan continues after rejection and stops on exhaustion", func(t *testing.T) {
		t.Run("rejects earlier escape candidate then matches later escape", func(t *testing.T) {
			code := "const re = /^\\d\\d:\\d\\d$/;\nconst x = M\\u0061th;\n"
			sf := parseTestSourceFile(code, "/multi.ts", core.ScriptKindTS)
			var checked []string
			got := SourceFileMayHaveMatchingIdentifier(sf, []string{"window", "JSON", "Math", "Reflect"}, func(name string) bool {
				checked = append(checked, name)
				return name == "Math"
			})
			if !got {
				t.Fatal("expected true for unicode-escaped Math after window rejection")
			}
			if want := []string{"window", "Math"}; !slices.Equal(checked, want) {
				t.Fatalf("match checked %v, want %v", checked, want)
			}
		})

		t.Run("stops scanning once all candidates are rejected", func(t *testing.T) {
			code := "const a = /^\\d\\d$/;\nconst b = /^\\s\\s$/;\nconst tail = \"" + strings.Repeat(`\n`, 16384) + "\";\nconst c = /^\\d\\d$/;\n"
			sf := parseTestSourceFile(code, "/exhausted.ts", core.ScriptKindTS)
			var checked []string
			got := SourceFileMayHaveMatchingIdentifier(sf, []string{"window", "self"}, func(name string) bool {
				checked = append(checked, name)
				return false
			})
			if got {
				t.Fatal("expected false when all candidates are rejected")
			}
			if want := []string{"window", "self"}; !slices.Equal(checked, want) {
				t.Fatalf("match checked %v, want %v", checked, want)
			}
		})

		t.Run("line continuation checks each remaining candidate at most once", func(t *testing.T) {
			for _, tc := range []struct {
				name string
				code string
			}{
				{name: "LF", code: "const a = \"x\\\ny\";\nconst b = \"p\\\nq\";\n"},
				{name: "LS", code: "const a = \"x\\\u2028y\";\nconst b = \"p\\\u2029q\";\n"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					sf := parseTestSourceFile(tc.code, "/line-continuation.ts", core.ScriptKindTS)
					var checked []string
					got := SourceFileMayHaveMatchingIdentifier(sf, []string{"Math", "JSON", "window"}, func(name string) bool {
						checked = append(checked, name)
						return false
					})
					if got {
						t.Fatal("expected false when match rejects all candidates")
					}
					if want := []string{"Math", "JSON", "window"}; !slices.Equal(checked, want) {
						t.Fatalf("match checked %v, want %v", checked, want)
					}
				})
			}
		})

		t.Run("backslash, control, surrogate, non-ASCII, and EOF escapes only test matching candidates", func(t *testing.T) {
			// Backslash run + control escape
			sfSlash := parseTestSourceFile("const a = \"x\\\\y\";\nconst b = \"p\\\\q\";\nconst c = \"m\\tn\\to\";\n", "/slash.ts", core.ScriptKindTS)
			var checkedSlash []string
			if SourceFileMayHaveMatchingIdentifier(sfSlash, []string{`a\b`, "a\tb", "Math"}, func(name string) bool {
				checkedSlash = append(checkedSlash, name)
				return false
			}) {
				t.Fatal("expected false")
			}
			if want := []string{`a\b`, "a\tb"}; !slices.Equal(checkedSlash, want) {
				t.Fatalf("match checked %v, want %v", checkedSlash, want)
			}

			// Surrogate escape skips ASCII-only candidates
			sfSurrogate := parseTestSourceFile(`const s = "\uD83D\uDE00";`, "/surrogate.ts", core.ScriptKindTS)
			var checkedSurrogate []string
			if !SourceFileMayHaveMatchingIdentifier(sfSurrogate, []string{"Math", "😀", "café"}, func(name string) bool {
				checkedSurrogate = append(checkedSurrogate, name)
				return name == "café"
			}) {
				t.Fatal("expected true for non-ASCII candidate on surrogate escape")
			}
			if want := []string{"😀", "café"}; !slices.Equal(checkedSurrogate, want) {
				t.Fatalf("match checked %v, want %v", checkedSurrogate, want)
			}

			// Non-ASCII identity escape only tests candidates containing that rune
			sfNonASCII := parseTestSourceFile("const s = \"caf\\\u00e9\";", "/non-ascii.ts", core.ScriptKindTS)
			var checkedNonASCII []string
			if !SourceFileMayHaveMatchingIdentifier(sfNonASCII, []string{"Math", "😀", "café"}, func(name string) bool {
				checkedNonASCII = append(checkedNonASCII, name)
				return name == "café"
			}) {
				t.Fatal("expected true for non-ASCII identity escape")
			}
			if want := []string{"café"}; !slices.Equal(checkedNonASCII, want) {
				t.Fatalf("match checked %v, want %v", checkedNonASCII, want)
			}

			// Unicode escape at EOF only tests candidates ending with the decoded byte
			sfEOF := parseTestSourceFile(`const x = Mat\u0068`, "/eof.ts", core.ScriptKindTS)
			var checkedEOF []string
			if !SourceFileMayHaveMatchingIdentifier(sfEOF, []string{"JSON", "Math", "Reflect"}, func(name string) bool {
				checkedEOF = append(checkedEOF, name)
				return name == "Math"
			}) {
				t.Fatal("expected true for EOF unicode escape")
			}
			if want := []string{"Math"}; !slices.Equal(checkedEOF, want) {
				t.Fatalf("match checked %v, want %v", checkedEOF, want)
			}
		})

		t.Run("more than 64 candidates tracks rejections beyond bitmask", func(t *testing.T) {
			names := make([]string, 70)
			for i := range names {
				names[i] = fmt.Sprintf("item%02d", i)
			}
			names[66] = "window"
			names[68] = "Math"
			sf := parseTestSourceFile("const a = /^\\d\\d$/;\nconst b = /^\\d\\d$/;\nconst c = M\\u0061th;\n", "/many.ts", core.ScriptKindTS)
			var checked []string
			got := SourceFileMayHaveMatchingIdentifier(sf, names, func(name string) bool {
				checked = append(checked, name)
				return name == "Math"
			})
			if !got {
				t.Fatal("expected true for candidate at index 68")
			}
			if want := []string{"window", "Math"}; !slices.Equal(checked, want) {
				t.Fatalf("match checked %v, want %v", checked, want)
			}
		})
	})
}

func BenchmarkSourceFileMayHaveIdentifier_ColdMissWithEscapes(b *testing.B) {
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "export function fn%d(lineNumber: number) { return \"row\\t\" + lineNumber + \"\\n\" + /\\s+\\d+/.test(\"\\x1b\"); }\n", i)
	}
	src := sb.String()
	const poolSize = 64
	coldFiles := make([]*ast.SourceFile, poolSize)
	for i := range poolSize {
		coldFiles[i] = parseTestSourceFile(src, "/bench.ts", core.ScriptKindTS)
	}
	b.ReportAllocs()
	b.ResetTimer()
	idx := 0
	for b.Loop() {
		sf := coldFiles[idx&(poolSize-1)]
		idx++
		if SourceFileMayHaveIdentifier(sf, "Promise") {
			b.Fatal("unexpected true")
		}
	}
}

func BenchmarkSourceFileMayHaveAnyIdentifier_ColdMissWithEscapes(b *testing.B) {
	var sb strings.Builder
	for i := range 80 {
		fmt.Fprintf(&sb, "export function fn%d(lineNumber: number) { return \"row\\t\" + lineNumber + \"\\n\" + /[\\u0041-\\u005a]\\s+\\d+/.test(\"\\x1b\"); }\n", i)
	}
	src := sb.String()
	const poolSize = 64
	coldFiles := make([]*ast.SourceFile, poolSize)
	for i := range poolSize {
		coldFiles[i] = parseTestSourceFile(src, "/bench.ts", core.ScriptKindTS)
	}

	b.Run("2_names_RegExp_globalThis", func(b *testing.B) {
		b.ReportAllocs()
		idx := 0
		for b.Loop() {
			sf := coldFiles[idx&(poolSize-1)]
			idx++
			if SourceFileMayHaveAnyIdentifier(sf, "RegExp", "globalThis") {
				b.Fatal("unexpected true")
			}
		}
	})

	b.Run("6_names_noObjCalls_declared", func(b *testing.B) {
		b.ReportAllocs()
		idx := 0
		for b.Loop() {
			sf := coldFiles[idx&(poolSize-1)]
			idx++
			if SourceFileMayHaveAnyIdentifier(sf, "Math", "JSON", "globalThis", "Reflect", "Intl", "Atomics") {
				b.Fatal("unexpected true")
			}
		}
	})
}
