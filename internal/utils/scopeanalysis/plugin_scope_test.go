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
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func parseFixtureFile(fileName, source string) *ast.SourceFile {
	rooted := tspath.RootedFilePath(fileName)
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.PathKey(fileName),
	}, source, core.GetScriptKindFromFileName(rooted))
}

func TestResolveScopeLibs(t *testing.T) {
	cases := []struct {
		name    string
		options *core.CompilerOptions
		want    []string
	}{
		{name: "nil options default", options: nil, want: []string{"es2026.full"}},
		{name: "omitted target default", options: &core.CompilerOptions{}, want: []string{"es2026.full"}},
		{name: "noLib with omitted libs", options: &core.CompilerOptions{NoLib: core.TSTrue}, want: []string{}},
		{name: "noLib overrides explicit libs", options: &core.CompilerOptions{NoLib: core.TSTrue, Lib: []string{"es2022"}}, want: []string{}},
		{name: "ES5 target", options: &core.CompilerOptions{Target: core.ScriptTargetES5}, want: []string{"lib"}},
		{name: "ES2015 target", options: &core.CompilerOptions{Target: core.ScriptTargetES2015}, want: []string{"es6"}},
		{name: "ES2022 target", options: &core.CompilerOptions{Target: core.ScriptTargetES2022}, want: []string{"es2022.full"}},
		{name: "ES2025 target", options: &core.CompilerOptions{Target: core.ScriptTargetES2025}, want: []string{"es2025.full"}},
		{name: "ES2026 target", options: &core.CompilerOptions{Target: core.ScriptTargetES2026}, want: []string{"es2026.full"}},
		{name: "ESNext target", options: &core.CompilerOptions{Target: core.ScriptTargetESNext}, want: []string{"esnext.full"}},
		{
			name:    "explicit libs filter unknown entries and deduplicate canonical names",
			options: &core.CompilerOptions{Lib: []string{"lib.ES2022.d.ts", "dom", "ES2021", "es6", "es2015", "DOM", "lib.custom.d.ts", "nonexistent", "lib.d.ts", "custom.d.ts"}},
			want:    []string{"es2022", "dom", "es2021", "es2015"},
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

	t.Run("extractScopeLibName handles lib.d.ts and canonical tsgo libs", func(t *testing.T) {
		if got, ok := extractScopeLibName("lib.d.ts"); !ok || got != "lib" {
			t.Fatalf("extractScopeLibName(lib.d.ts) = (%q, %v), want (\"lib\", true)", got, ok)
		}
		for _, lib := range tsoptions.Libs {
			got := ResolveScopeLibs(&core.CompilerOptions{Lib: []string{lib}})
			if len(got) != 1 || got[0] == "" {
				t.Fatalf("ResolveScopeLibs(%q) = %#v, want single non-empty canonical lib", lib, got)
			}
		}
		for target := range tsoptions.TargetToLibMap() {
			got := ResolveScopeLibs(&core.CompilerOptions{Target: target})
			if len(got) != 1 || got[0] == "" {
				t.Fatalf("ResolveScopeLibs(target=%d) = %#v, want single non-empty canonical lib", target, got)
			}
		}
	})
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

	t.Run("JSON source files never project JSX pragma or fragment", func(t *testing.T) {
		sf := parseFixtureFile("/repo/data.json", `{"ok": true}`)
		for _, typed := range []bool{false, true} {
			got := ResolvePluginScope(nil, sf, typed)
			if got == nil || !got.TypeScript || got.JSXPragma != nil || got.JSXFragment != nil {
				t.Fatalf("JSON scope (typed=%v) = %+v, want TypeScript=true with nil JSXPragma/JSXFragment", typed, got)
			}
		}
	})

	t.Run("typed programmatic classic JSX does not inject syntax-only Fragment fallback", func(t *testing.T) {
		sf := parseFixtureFile("/repo/view.tsx", "export const v = <></>;\n")
		opts := &core.CompilerOptions{Jsx: core.JsxEmitReact, Lib: []string{"es2022"}}
		got := ResolvePluginScope(opts, sf, true)
		if got == nil || !got.TypeScript || got.JSXPragma == nil || *got.JSXPragma != "React" || got.JSXFragment != nil || !slices.Equal(got.Lib, []string{"es2022"}) {
			t.Fatalf("typed programmatic TSX scope = %+v, want JSXPragma=React, JSXFragment=nil, Lib=[es2022]", got)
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
