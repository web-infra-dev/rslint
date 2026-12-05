package scopeanalysis

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	jsonV2 "github.com/go-json-experiment/json"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func parseFixtureFile(fileName, source string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: fileName,
		Path:     tspath.Path(fileName),
	}, source, core.GetScriptKindFromFileName(fileName))
}

func TestResolveScopeLibs(t *testing.T) {
	cases := []struct {
		name    string
		options *core.CompilerOptions
		want    []string
	}{
		{name: "nil options default", options: nil, want: []string{"es2025.full"}},
		{name: "omitted target default", options: &core.CompilerOptions{}, want: []string{"es2025.full"}},
		{name: "ES5 target", options: &core.CompilerOptions{Target: core.ScriptTargetES5}, want: []string{"lib"}},
		{name: "ES2015 target", options: &core.CompilerOptions{Target: core.ScriptTargetES2015}, want: []string{"es6"}},
		{name: "ES2022 target", options: &core.CompilerOptions{Target: core.ScriptTargetES2022}, want: []string{"es2022.full"}},
		{name: "ESNext target", options: &core.CompilerOptions{Target: core.ScriptTargetESNext}, want: []string{"esnext.full"}},
		{
			name:    "explicit libs mixed case, short names, and module dts",
			options: &core.CompilerOptions{Lib: []string{"lib.ES2022.d.ts", "dom", "ES2021", "lib.es2023.d.mts", "lib.es2024.d.cts", "lib.d.ts", "custom.d.ts"}},
			want:    []string{"es2022", "dom", "es2021", "es2023", "es2024"},
		},
		{name: "explicit empty lib list", options: &core.CompilerOptions{Lib: []string{}}, want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveScopeLibs(tc.options)
			if got == nil {
				t.Fatal("ResolveScopeLibs returned nil")
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ResolveScopeLibs = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestResolvePluginScopeAndWireEncoding(t *testing.T) {
	t.Run("untyped JS uses eslint-scope without JSX pragma work", func(t *testing.T) {
		sf := parseFixtureFile("/repo/app.jsx", "/** @jsx h */\nexport const v = <div />;\n")
		got := ResolvePluginScope(nil, sf, false)
		if got == nil || got.TypeScript || got.JSXPragma != nil || got.JSXFragment != nil || got.Lib != nil {
			t.Fatalf("unexpected untyped JS scope: %+v", got)
		}
	})

	t.Run("typed JS upgrades to TS scope with JSX runtime and libs", func(t *testing.T) {
		sf := parseFixtureFile("/repo/app.js", "/** @jsx h */\nexport const v = <div />;\n")
		opts := &core.CompilerOptions{Jsx: core.JsxEmitReact, Lib: []string{"lib.es2022.d.ts"}}
		got := ResolvePluginScope(opts, sf, true)
		if got == nil || !got.TypeScript {
			t.Fatalf("expected TypeScript scope for typed JS, got %+v", got)
		}
		if got.JSXPragma == nil || *got.JSXPragma != "h" {
			t.Fatalf("JSXPragma = %v, want h", got.JSXPragma)
		}
		if got.JSXFragment == nil || *got.JSXFragment != "React" {
			t.Fatalf("JSXFragment = %v, want React", got.JSXFragment)
		}
		if !slices.Equal(got.Lib, []string{"es2022"}) {
			t.Fatalf("Lib = %#v, want [es2022]", got.Lib)
		}
	})

	t.Run("typed TS omits JSX fields and keeps libs", func(t *testing.T) {
		sf := parseFixtureFile("/repo/app.ts", "export const x = 1;\n")
		opts := &core.CompilerOptions{Jsx: core.JsxEmitReact, Lib: []string{"lib.es2022.d.ts"}}
		got := ResolvePluginScope(opts, sf, true)
		if got == nil || !got.TypeScript || got.JSXPragma != nil || got.JSXFragment != nil || !slices.Equal(got.Lib, []string{"es2022"}) {
			t.Fatalf("unexpected typed TS scope: %+v", got)
		}
	})

	t.Run("syntax-only TSX keeps default React and Fragment with nil libs", func(t *testing.T) {
		sf := parseFixtureFile("/repo/view.tsx", "export const v = <></>;\n")
		got := ResolvePluginScope(nil, sf, false)
		if got == nil || !got.TypeScript || got.JSXPragma == nil || *got.JSXPragma != "React" || got.JSXFragment == nil || *got.JSXFragment != "Fragment" || got.Lib != nil {
			t.Fatalf("unexpected syntax-only TSX scope: %+v", got)
		}
	})

	t.Run("typed TSX automatic JSX omits pragma and fragment", func(t *testing.T) {
		sf := parseFixtureFile("/repo/auto.tsx", "export const v = <div />;\n")
		opts := &core.CompilerOptions{Jsx: core.JsxEmitReactJSX, Lib: []string{}}
		got := ResolvePluginScope(opts, sf, true)
		if got == nil || !got.TypeScript || got.JSXPragma != nil || got.JSXFragment != nil || got.Lib == nil || len(got.Lib) != 0 {
			t.Fatalf("unexpected automatic TSX scope: %+v", got)
		}
	})

	t.Run("ClonePluginScope preserves empty non-nil Lib and detaches strings", func(t *testing.T) {
		h, frag := "h", "Frag"
		orig := &PluginScope{TypeScript: true, JSXPragma: &h, JSXFragment: &frag, Lib: []string{}}
		cloned := ClonePluginScope(orig)
		if cloned == orig || !cloned.TypeScript || *cloned.JSXPragma != "h" || *cloned.JSXFragment != "Frag" || cloned.Lib == nil || len(cloned.Lib) != 0 {
			t.Fatalf("unexpected cloned scope: %+v", cloned)
		}
	})

	// Verify both encoding/json (CLI/API) and json/v2 (LSP) omit nil Lib while
	// preserving an explicit empty `[]` slice and omitting nil JSX fields.
	for _, enc := range []struct {
		name    string
		marshal func(any) ([]byte, error)
	}{
		{name: "json-v1", marshal: json.Marshal},
		{name: "json-v2", marshal: func(v any) ([]byte, error) { return jsonV2.Marshal(v) }},
	} {
		t.Run(enc.name, func(t *testing.T) {
			plainJS, err := enc.marshal(PluginScope{})
			if err != nil {
				t.Fatal(err)
			}
			if string(plainJS) != "{}" {
				t.Fatalf("plain JS scope JSON = %s, want {}", plainJS)
			}
			syntaxTS, err := enc.marshal(PluginScope{TypeScript: true})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(syntaxTS), "lib") || strings.Contains(string(syntaxTS), "jsxPragma") {
				t.Fatalf("nil Lib/JSX fields must be omitted: %s", syntaxTS)
			}
			emptyLib, err := enc.marshal(PluginScope{TypeScript: true, Lib: []string{}})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(emptyLib), `"lib":[]`) {
				t.Fatalf("explicit empty Lib must serialize as []: %s", emptyLib)
			}
		})
	}
}
