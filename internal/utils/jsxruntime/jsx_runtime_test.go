package jsxruntime

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsParser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

func parseTSXForJSXRuntime(code string) *ast.SourceFile {
	return tsParser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/virtual/app.tsx",
		PathKey:  "/virtual/app.tsx",
	}, code, core.ScriptKindTSX)
}

func TestJSXFactoryRoot(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{input: "", want: ""},
		{input: "React.createElement", want: "React"},
		{input: "preact.h", want: "preact"},
		{input: "h", want: "h"},
		{input: "  preact . h  ", want: "preact"},
		{input: "a.b.c", want: "a"},
		{input: "$h._make", want: "$h"},
		{input: "h-make", want: ""},
		{input: "123", want: ""},
		{input: ".h", want: ""},
		{input: "h.", want: ""},
	}
	for _, tc := range cases {
		if got := JSXFactoryRoot(tc.input); got != tc.want {
			t.Errorf("JSXFactoryRoot(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestResolveJSXRuntime(t *testing.T) {
	configured := func(opts *core.CompilerOptions) *core.CompilerOptions {
		opts.ConfigFilePath = "/virtual/tsconfig.json"
		return opts
	}

	cases := []struct {
		name string
		opts *core.CompilerOptions
		code string
		want JSXRuntime
	}{
		{
			name: "react-jsx clears factory and fragment",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReactJSX}),
			code: "export const el = <div />;",
			want: JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react-jsxdev clears factory and fragment",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReactJSXDev}),
			code: "export const el = <div />;",
			want: JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react-jsx ignores stale jsxFactory, jsxFragmentFactory, and reactNamespace (TS5089)",
			opts: configured(&core.CompilerOptions{
				Jsx:                core.JsxEmitReactJSX,
				JsxFactory:         "preact.h",
				JsxFragmentFactory: "preact.Fragment",
				ReactNamespace:     "CustomNS",
			}),
			code: "/** @jsx h */\n/** @jsxFrag Frag */\nexport const el = <></>;",
			want: JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "preserve with jsxImportSource selects automatic and ignores stale jsxFactory",
			opts: configured(&core.CompilerOptions{
				Jsx:             core.JsxEmitPreserve,
				JsxImportSource: "preact",
				JsxFactory:      "h",
			}),
			code: "export const el = <div />;",
			want: JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react with @jsxRuntime automatic selects automatic",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact}),
			code: "/** @jsxRuntime automatic */\nexport const el = <div />;",
			want: JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react with @jsxImportSource selects automatic",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact}),
			code: "/** @jsxImportSource preact */\n/** @jsx h */\nexport const el = <div />;",
			want: JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "syntax-only @jsxRuntime automatic has known empty factories",
			opts: nil,
			code: "/** @jsxRuntime automatic */\nexport const el = <div />;",
			want: JSXRuntime{Automatic: true, Configured: false, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react-jsx overridden by @jsxRuntime classic",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReactJSX}),
			code: "/** @jsxRuntime classic */\nexport const el = <div />;",
			want: JSXRuntime{Automatic: false, Factory: "React", Fragment: "", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react-jsx overridden by @jsxRuntime classic with @jsx and @jsxFrag",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReactJSX}),
			code: "/** @jsxRuntime classic */\n/** @jsx h */\n/** @jsxFrag Frag */\nexport const el = <></>;",
			want: JSXRuntime{Automatic: false, Factory: "h", directFactory: true, Fragment: "Frag", directFragment: true, Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "classic react defaults to React",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact}),
			code: "export const el = <div />;",
			want: JSXRuntime{Factory: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "bare preserve defaults to React",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitPreserve}),
			code: "export const el = <div />;",
			want: JSXRuntime{Factory: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "classic custom jsxFactory without jsxFragmentFactory keeps namespace Fragment",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact, JsxFactory: "h"}),
			code: "export const el = <></>;",
			want: JSXRuntime{Factory: "h", directFactory: true, Fragment: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "classic custom jsxFactory and jsxFragmentFactory sharing root preserves both",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitPreserve, JsxFactory: "preact.h", JsxFragmentFactory: "preact.Fragment"}),
			code: "export const el = <></>;",
			want: JSXRuntime{Factory: "preact", Fragment: "preact", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "classic reactNamespace fallback",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact, ReactNamespace: "CustomNS"}),
			code: "export const el = <></>;",
			want: JSXRuntime{Factory: "CustomNS", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "syntax-only without pragmas marks factories unknown",
			opts: nil,
			code: "export const el = <div />;",
			want: JSXRuntime{Factory: "React", Configured: false, FactoryKnown: false, FragmentKnown: false},
		},
		{
			name: "syntax-only with @jsx but no @jsxFrag marks only factory known",
			opts: nil,
			code: "/** @jsx h */\nexport const el = <></>;",
			want: JSXRuntime{Factory: "h", directFactory: true, Fragment: "React", Configured: false, FactoryKnown: true, FragmentKnown: false},
		},
		{
			name: "unparseable @jsx falls back to jsxFactory while @jsxFrag suppresses jsxFragmentFactory",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact, JsxFactory: "h", JsxFragmentFactory: "ConfigFrag"}),
			code: "/** @jsx h-make */\n/** @jsxFrag bad-frag */\nexport const el = <></>;",
			want: JSXRuntime{Factory: "h", directFactory: true, Fragment: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "non-leading @jsxRuntime automatic comment is ignored",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact}),
			code: "const x = 1;\n/** @jsxRuntime automatic */\nexport const el = <div />;",
			want: JSXRuntime{Factory: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "react-native defaults to React factory",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReactNative}),
			code: "export const el = <div />;",
			want: JSXRuntime{Factory: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "last pragma wins for @jsxRuntime and @jsx",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact}),
			code: "/** @jsxRuntime automatic */\n/** @jsxRuntime classic */\n/** @jsx a */\n/** @jsx b */\nexport const el = <div />;",
			want: JSXRuntime{Factory: "b", directFactory: true, Fragment: "React", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "unparseable jsxFactory ignores reactNamespace (TS5053) while fragment uses reactNamespace",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact, JsxFactory: "bad-factory", ReactNamespace: "CustomNS"}),
			code: "export const el = <></>;",
			want: JSXRuntime{Factory: "React", Fragment: "CustomNS", Configured: true, FactoryKnown: true, FragmentKnown: true},
		},
		{
			name: "preserveConstEnums propagates from compiler options",
			opts: configured(&core.CompilerOptions{Jsx: core.JsxEmitReact, PreserveConstEnums: core.TSTrue}),
			code: "export const el = <div />;",
			want: JSXRuntime{Factory: "React", Configured: true, FactoryKnown: true, FragmentKnown: true, PreserveConstEnums: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sf := parseTSXForJSXRuntime(tc.code)
			got := ResolveJSXRuntime(tc.opts, sf)
			if got != tc.want {
				t.Fatalf("ResolveJSXRuntime() = %+v, want %+v", got, tc.want)
			}
			if got.DirectFactory() != tc.want.directFactory || got.DirectFragment() != tc.want.directFragment {
				t.Fatalf("DirectFactory/DirectFragment = (%v, %v), want (%v, %v)", got.DirectFactory(), got.DirectFragment(), tc.want.directFactory, tc.want.directFragment)
			}
		})
	}
}

func TestJSXRuntimeRequiresUnknownName(t *testing.T) {
	t.Run("automatic syntax-only does not require unknown name", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("/** @jsxRuntime automatic */\nexport const el = <><div /></>;")
		rt := ResolveJSXRuntime(nil, sf)
		if rt.RequiresUnknownName(sf) {
			t.Fatal("expected automatic runtime to never require unknown factory name")
		}
	})

	t.Run("syntax-only @jsx covers elements without fragments", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("/** @jsx h */\nexport const el = <div />;")
		rt := ResolveJSXRuntime(nil, sf)
		if rt.RequiresUnknownName(sf) {
			t.Fatal("expected @jsx alone to suffice when file has no fragments")
		}
	})

	t.Run("syntax-only @jsx without @jsxFrag requires unknown fragment when file has fragment", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("/** @jsx h */\nexport const el = <></>;")
		rt := ResolveJSXRuntime(nil, sf)
		if !rt.RequiresUnknownName(sf) {
			t.Fatal("expected fragment without @jsxFrag to require unknown fragment name")
		}
	})

	t.Run("nil file, no JSX, and configured tsconfig never require unknown name", func(t *testing.T) {
		unconfigured := ResolveJSXRuntime(nil, parseTSXForJSXRuntime("export const x = 1;"))
		if unconfigured.RequiresUnknownName(nil) {
			t.Fatal("expected nil file to return false")
		}
		if unconfigured.RequiresUnknownName(parseTSXForJSXRuntime("export const x = 1;")) {
			t.Fatal("expected non-JSX file to return false")
		}
		configured := ResolveJSXRuntime(&core.CompilerOptions{ConfigFilePath: "/virtual/tsconfig.json"}, parseTSXForJSXRuntime("export const el = <></>;"))
		if configured.RequiresUnknownName(parseTSXForJSXRuntime("export const el = <></>;")) {
			t.Fatal("expected configured tsconfig to return false")
		}
	})
}

func TestClassicJSXRuntimeWithReactSettings(t *testing.T) {
	t.Run("unparseable @jsx falls back to settings and invalid @jsxFrag falls back to namespace", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("/** @jsx h-make */\n/** @jsxFrag bad-frag */\nexport const el = <></>;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings: map[string]interface{}{
				"react": map[string]interface{}{
					"pragma": "preact.h",
				},
			},
		}
		got := ClassicJSXRuntimeWithReactSettings(ctx)
		want := JSXRuntime{
			Factory:       "preact",
			Fragment:      "React",
			Configured:    false,
			FactoryKnown:  false,
			FragmentKnown: false,
		}
		if got != want {
			t.Fatalf("ClassicJSXRuntimeWithReactSettings() = %+v, want %+v", got, want)
		}
	})

	t.Run("explicit automatic settings mark Automatic without setting compiler FactoryKnown", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <div />;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings: map[string]interface{}{
				"react": map[string]interface{}{
					"runtime": "automatic",
					"pragma":  "h",
				},
			},
		}
		got := ClassicJSXRuntimeWithReactSettings(ctx)
		want := JSXRuntime{
			Automatic: true,
		}
		if got != want {
			t.Fatalf("ClassicJSXRuntimeWithReactSettings() = %+v, want %+v", got, want)
		}
	})

	t.Run("ResolveJSXRuntime handles nil source file safely", func(t *testing.T) {
		auto := ResolveJSXRuntime(&core.CompilerOptions{
			ConfigFilePath: "/virtual/tsconfig.json",
			Jsx:            core.JsxEmitReactJSX,
		}, nil)
		wantAuto := JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true}
		if auto != wantAuto {
			t.Fatalf("ResolveJSXRuntime(react-jsx, nil) = %+v, want %+v", auto, wantAuto)
		}
		classic := ResolveJSXRuntime(&core.CompilerOptions{
			ConfigFilePath: "/virtual/tsconfig.json",
			Jsx:            core.JsxEmitReact,
			JsxFactory:     "h",
		}, nil)
		wantClassic := JSXRuntime{Factory: "h", directFactory: true, Fragment: "React", Configured: true, FactoryKnown: true, FragmentKnown: true}
		if classic != wantClassic {
			t.Fatalf("ResolveJSXRuntime(react, nil) = %+v, want %+v", classic, wantClassic)
		}
	})

	t.Run("@jsxImportSource overrides classic settings while bare @jsxImportSource is ignored", func(t *testing.T) {
		settings := map[string]interface{}{
			"react": map[string]interface{}{"runtime": "classic", "pragma": "h"},
		}
		withSource := parseTSXForJSXRuntime("/** @jsxImportSource preact */\nexport const el = <div />;")
		got := ClassicJSXRuntimeWithReactSettings(rule.RuleContext{SourceFile: withSource, Settings: settings})
		want := JSXRuntime{Automatic: true, FactoryKnown: true, FragmentKnown: true}
		if got != want {
			t.Fatalf("ClassicJSXRuntimeWithReactSettings(@jsxImportSource preact) = %+v, want %+v", got, want)
		}

		bare := parseTSXForJSXRuntime("/** @jsxImportSource */\nexport const el = <div />;")
		gotEmpty := ClassicJSXRuntimeWithReactSettings(rule.RuleContext{SourceFile: bare, Settings: settings})
		wantEmpty := JSXRuntime{Factory: "h", directFactory: true, Fragment: "React"}
		if gotEmpty != wantEmpty {
			t.Fatalf("ClassicJSXRuntimeWithReactSettings(bare @jsxImportSource) = %+v, want %+v", gotEmpty, wantEmpty)
		}
	})

	t.Run("unparseable or whitespace settings.react pragma/fragment do not activate classic React", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <div />;")
		for _, settings := range []map[string]interface{}{
			{"react": map[string]interface{}{"pragma": "   "}},
			{"react": map[string]interface{}{"pragma": "123"}},
			{"react": map[string]interface{}{"fragment": "bad-frag"}},
		} {
			got := ClassicJSXRuntimeWithReactSettings(rule.RuleContext{SourceFile: sf, Settings: settings})
			if got != (JSXRuntime{}) {
				t.Fatalf("ClassicJSXRuntimeWithReactSettings(%v) = %+v, want zero JSXRuntime", settings, got)
			}
		}
	})

	t.Run("unconfigured programmatic CompilerOptions keep FactoryKnown and FragmentKnown symmetric", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <></>;")
		got := ResolveJSXRuntime(&core.CompilerOptions{
			Jsx:                core.JsxEmitReact,
			JsxFactory:         "h",
			JsxFragmentFactory: "Frag",
		}, sf)
		want := JSXRuntime{
			Factory:        "h",
			directFactory:  true,
			Fragment:       "Frag",
			directFragment: true,
			Configured:     false,
			FactoryKnown:   false,
			FragmentKnown:  false,
		}
		if got != want {
			t.Fatalf("ResolveJSXRuntime(unconfigured opts) = %+v, want %+v", got, want)
		}
	})
}

func TestJSXRuntimeForWithReactSettings(t *testing.T) {
	t.Run("settings pragma and fragment override unconfigured fallback", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <></>;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings: map[string]interface{}{
				"react": map[string]interface{}{
					"pragma":   "preact.h",
					"fragment": "Frag",
				},
			},
		}.WithFileCache(rule.NewFileCache())
		got := JSXRuntimeFor(ctx)
		want := JSXRuntime{
			Factory:        "preact",
			Fragment:       "Frag",
			directFragment: true,
		}
		if got != want {
			t.Fatalf("JSXRuntimeFor() = %+v, want %+v", got, want)
		}
		// CompilerJSXRuntimeFor ignores lint-only settings.react overrides.
		compiler := CompilerJSXRuntimeFor(ctx)
		wantCompiler := JSXRuntime{Factory: "React"}
		if compiler != wantCompiler {
			t.Fatalf("CompilerJSXRuntimeFor() = %+v, want %+v", compiler, wantCompiler)
		}
	})

	t.Run("settings automatic overrides bare fallback while compiler runtime stays classic", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <div />;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings: map[string]interface{}{
				"react": map[string]interface{}{"runtime": "automatic", "pragma": "h"},
			},
		}.WithFileCache(rule.NewFileCache())
		got := JSXRuntimeFor(ctx)
		want := JSXRuntime{Automatic: true}
		if got != want {
			t.Fatalf("JSXRuntimeFor() = %+v, want %+v", got, want)
		}
		compiler := CompilerJSXRuntimeFor(ctx)
		wantCompiler := JSXRuntime{Factory: "React"}
		if compiler != wantCompiler {
			t.Fatalf("CompilerJSXRuntimeFor() = %+v, want %+v", compiler, wantCompiler)
		}
	})

	t.Run("file factories take precedence over lint-only automatic JSX", func(t *testing.T) {
		settings := map[string]any{"react": map[string]any{"runtime": "automatic"}}
		for _, directive := range []string{"/** @jsx h */", "/** @jsxFrag Frag */"} {
			sf := parseTSXForJSXRuntime(directive + "\nexport const el = <></>;")
			ctx := rule.RuleContext{SourceFile: sf, Settings: settings}
			want := ResolveJSXRuntime(nil, sf)
			if got := JSXRuntimeFor(ctx); got != want {
				t.Errorf("%s resolved to %+v, want %+v", directive, got, want)
			}
			if !ClassicJSXRuntimeWithReactSettings(ctx).Automatic {
				t.Errorf("core JS rules must honor the explicit automatic setting with %s", directive)
			}
		}
	})

	t.Run("file @jsx pragma takes precedence over settings.react.pragma", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("/** @jsx custom.h */\nexport const el = <div />;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings: map[string]interface{}{
				"react": map[string]interface{}{"pragma": "preact.h", "fragment": "Frag"},
			},
		}
		got := JSXRuntimeFor(ctx)
		want := JSXRuntime{
			Factory:        "custom",
			Fragment:       "Frag",
			directFragment: true,
			FactoryKnown:   true,
		}
		if got != want {
			t.Fatalf("JSXRuntimeFor() = %+v, want %+v", got, want)
		}
	})

	t.Run("explicit tsconfig JSX options win over settings.react in JSXRuntimeFor", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <div />;")
		classicOpts := &core.CompilerOptions{
			ConfigFilePath: "/virtual/tsconfig.json",
			Jsx:            core.JsxEmitReact,
		}
		gotClassic := resolveJSXRuntime(classicOpts, sf, map[string]interface{}{
			"react": map[string]interface{}{"runtime": "automatic", "pragma": "h"},
		}, true, false)
		wantClassic := JSXRuntime{
			Factory:       "React",
			Configured:    true,
			FactoryKnown:  true,
			FragmentKnown: true,
		}
		if gotClassic != wantClassic {
			t.Fatalf("resolveJSXRuntime(preferCompiler, jsx=react) = %+v, want %+v", gotClassic, wantClassic)
		}

		autoOpts := &core.CompilerOptions{
			ConfigFilePath: "/virtual/tsconfig.json",
			Jsx:            core.JsxEmitReactJSX,
		}
		gotAuto := resolveJSXRuntime(autoOpts, sf, map[string]interface{}{
			"react": map[string]interface{}{"runtime": "classic", "pragma": "h"},
		}, true, false)
		wantAuto := JSXRuntime{
			Automatic:     true,
			Configured:    true,
			FactoryKnown:  true,
			FragmentKnown: true,
		}
		if gotAuto != wantAuto {
			t.Fatalf("resolveJSXRuntime(preferCompiler, jsx=react-jsx) = %+v, want %+v", gotAuto, wantAuto)
		}

		preserveOpts := &core.CompilerOptions{
			ConfigFilePath: "/virtual/tsconfig.json",
			Jsx:            core.JsxEmitPreserve,
		}
		gotPreserve := resolveJSXRuntime(preserveOpts, sf, map[string]interface{}{
			"react": map[string]interface{}{"runtime": "automatic"},
		}, true, false)
		wantPreserve := JSXRuntime{
			Automatic:     true,
			Configured:    true,
			FactoryKnown:  true,
			FragmentKnown: true,
		}
		if gotPreserve != wantPreserve {
			t.Fatalf("resolveJSXRuntime(preferCompiler, jsx=preserve) = %+v, want %+v", gotPreserve, wantPreserve)
		}
	})

	t.Run("MayRequireBinding guards compiler JSX bindings across configured and unconfigured modes", func(t *testing.T) {
		auto := JSXRuntime{Automatic: true, Configured: true, FactoryKnown: true, FragmentKnown: true}
		if auto.MayRequireBinding("React", true) {
			t.Fatal("automatic compiler runtime must not require bindings")
		}
		preserve := JSXRuntime{Factory: "React", Configured: true, FactoryKnown: true, FragmentKnown: true}
		if !preserve.MayRequireBinding("React", false) {
			t.Fatal("configured preserve must protect compiler factory binding")
		}
		if preserve.MayRequireBinding("Unused", true) {
			t.Fatal("configured preserve must not protect unrelated binding")
		}
		unconfigured := JSXRuntime{Factory: "React"}
		if !unconfigured.MayRequireBinding("AnyValue", false) {
			t.Fatal("unconfigured file must protect unknown value bindings")
		}
		knownFactory := JSXRuntime{Factory: "h", FactoryKnown: true}
		if knownFactory.MayRequireBinding("Props", false) || !knownFactory.MayRequireBinding("Frag", true) {
			t.Fatal("only shorthand fragments may require an unknown fragment binding")
		}
	})
}

func TestResolveJSXFactoryBinding(t *testing.T) {
	findFirstJSX := func(t *testing.T, sf *ast.SourceFile) *ast.Node {
		t.Helper()
		var found *ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindJsxSelfClosingElement || node.Kind == ast.KindJsxOpeningElement || node.Kind == ast.KindJsxFragment {
				found = node
				return true
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if found == nil {
			t.Fatal("no JSX node found in fixture")
		}
		return found
	}

	t.Run("parameter default skips body declaration", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("import React from 'react';\nexport function f(a = <div />) { const React = {}; return [a, React]; }")
		manager := scope.Build(sf, scope.Options{})
		decls, resolved := ResolveJSXFactoryBinding(manager, findFirstJSX(t, sf), "React", false)
		if !resolved || len(decls) != 1 || decls[0].Kind != scope.DefImport {
			t.Fatalf("expected outer import binding, got (%v, %v)", decls, resolved)
		}
	})

	t.Run("switch discriminant skips switch block declaration", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("import React from 'react';\nswitch (<div />) { case 1: const React = {}; break; }")
		manager := scope.Build(sf, scope.Options{})
		decls, resolved := ResolveJSXFactoryBinding(manager, findFirstJSX(t, sf), "React", false)
		if !resolved || len(decls) != 1 || decls[0].Kind != scope.DefImport {
			t.Fatalf("expected outer import binding, got (%v, %v)", decls, resolved)
		}
	})

	t.Run("class/method/parameter decorators and computed method names escape inner scopes", func(t *testing.T) {
		for _, code := range []string{
			"import React from 'react';\nexport const C = @dec(<div />) class React {};",
			"import React from 'react';\nexport class C { @dec(<div />) m(React: unknown) { return React; } }",
			"import React from 'react';\nexport class C { m(@dec(<div />) React: unknown) { return React; } }",
			"import React from 'react';\nexport class C { [String(<div />)](React: unknown) { return React; } }",
		} {
			sf := parseTSXForJSXRuntime(code)
			manager := scope.Build(sf, scope.Options{})
			decls, resolved := ResolveJSXFactoryBinding(manager, findFirstJSX(t, sf), "React", false)
			if !resolved || len(decls) != 1 || decls[0].Kind != scope.DefImport {
				t.Fatalf("for %q: expected outer import binding, got (%v, %v)", code, decls, resolved)
			}
		}
	})

	t.Run("non-instantiated namespace is skipped while instantiated namespace shadows", func(t *testing.T) {
		nonInst := parseTSXForJSXRuntime("import React from 'react';\nnamespace N { namespace React { export type X = number; } export const el = <div />; }")
		decls, resolved := ResolveJSXFactoryBinding(scope.Build(nonInst, scope.Options{}), findFirstJSX(t, nonInst), "React", false)
		if !resolved || len(decls) != 1 || decls[0].Kind != scope.DefImport {
			t.Fatalf("expected non-instantiated namespace to be skipped, got (%v, %v)", decls, resolved)
		}

		constEnumNS := parseTSXForJSXRuntime("import React from 'react';\nnamespace N { namespace React { export const enum E { A = 1 } } export const el = <div />; }")
		declsNoPreserve, _ := ResolveJSXFactoryBinding(scope.Build(constEnumNS, scope.Options{}), findFirstJSX(t, constEnumNS), "React", false)
		if len(declsNoPreserve) != 1 || declsNoPreserve[0].Kind != scope.DefImport {
			t.Fatalf("expected const-enum-only namespace to be skipped when preserveConstEnums=false, got %v", declsNoPreserve)
		}
		declsPreserve, _ := ResolveJSXFactoryBinding(scope.Build(constEnumNS, scope.Options{}), findFirstJSX(t, constEnumNS), "React", true)
		if len(declsPreserve) != 1 || declsPreserve[0].Kind != scope.DefNamespaceName {
			t.Fatalf("expected const-enum namespace to shadow when preserveConstEnums=true, got %v", declsPreserve)
		}
	})

	t.Run("only emitted enums shadow a factory", func(t *testing.T) {
		for _, tc := range []struct {
			declaration string
			preserve    bool
			want        scope.DefKind
		}{
			{"const enum h { A }", false, scope.DefImport},
			{"const enum h { A }", true, scope.DefEnumName},
			{"enum h { A }", false, scope.DefEnumName},
		} {
			sf := parseTSXForJSXRuntime("import {h} from './ui'; function view() { " + tc.declaration + " return <box n={h.A} />; }")
			decls, resolved := ResolveJSXFactoryBinding(scope.Build(sf, scope.Options{}), findFirstJSX(t, sf), "h", tc.preserve)
			if !resolved || len(decls) != 1 || decls[0].Kind != tc.want {
				t.Errorf("%s with preserveConstEnums=%v: got (%v, %v), want kind %v", tc.declaration, tc.preserve, decls, resolved, tc.want)
			}
		}
	})

	t.Run("implicit arguments stops lookup while unresolved global returns false", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export function f() { return <div />; }")
		manager := scope.Build(sf, scope.Options{})
		jsx := findFirstJSX(t, sf)
		if decls, resolved := ResolveJSXFactoryBinding(manager, jsx, "arguments", false); !resolved || len(decls) != 0 {
			t.Fatalf("expected implicit arguments to resolve with empty decls, got (%v, %v)", decls, resolved)
		}
		if decls, resolved := ResolveJSXFactoryBinding(manager, jsx, "React", false); resolved || len(decls) != 0 {
			t.Fatalf("expected unresolved global to return (nil, false), got (%v, %v)", decls, resolved)
		}
	})

	t.Run("ambient declarations are walked past to reach the outer emitted import", func(t *testing.T) {
		for _, code := range []string{
			"import * as React from './factory.js';\nexport namespace Example {\n  declare const React: typeof React;\n  export const view = <div />;\n}",
			"import * as React from './factory.js';\nexport namespace Example {\n  declare function React(): void;\n  export const view = <div />;\n}",
			"import * as React from './factory.js';\nexport namespace Example {\n  declare class React {}\n  export const view = <div />;\n}",
			"import * as React from './factory.js';\nexport namespace Example {\n  declare namespace React { const createElement: any; }\n  export const view = <div />;\n}",
		} {
			sf := parseTSXForJSXRuntime(code)
			manager := scope.Build(sf, scope.Options{})
			jsx := findFirstJSX(t, sf)
			decls, resolved := ResolveJSXFactoryBinding(manager, jsx, "React", false)
			if !resolved || len(decls) != 1 || decls[0].Kind != scope.DefImport {
				t.Fatalf("for %q: expected outer import binding, got (%v, %v)", code, decls, resolved)
			}
			var ambientSeen, emittedSeen int
			WalkJSXFactoryBindings(manager, jsx, "React", false, func(_ []*scope.Variable, emitted bool) {
				if emitted {
					emittedSeen++
				} else {
					ambientSeen++
				}
			})
			if ambientSeen != 1 || emittedSeen != 1 {
				t.Fatalf("for %q: expected 1 ambient + 1 emitted visit, got ambient=%d emitted=%d", code, ambientSeen, emittedSeen)
			}
		}
	})

	t.Run("function overload with emitted implementation stops lookup at implementation scope", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("import React from 'react';\nexport function outer() {\n  function React(x: number): void;\n  function React(x: any) { return x; }\n  return <div />;\n}")
		manager := scope.Build(sf, scope.Options{})
		decls, resolved := ResolveJSXFactoryBinding(manager, findFirstJSX(t, sf), "React", false)
		if !resolved || len(decls) != 2 || decls[0].Kind != scope.DefFunctionName {
			t.Fatalf("expected local function binding, got (%v, %v)", decls, resolved)
		}
	})

	t.Run("nested ambient declarations visit only the nearest ambient binding and the runtime import", func(t *testing.T) {
		sf := parseTSXForJSXRuntime(`import * as React from './factory.js';
type Factory = typeof React;
export namespace Outer {
  declare const React: Factory;
  export namespace Inner {
    declare const React: Factory;
    export const view = <div />;
  }
}`)
		manager := scope.Build(sf, scope.Options{})
		var ambientScopes []*scope.Scope
		var emittedKinds []scope.DefKind
		resolved := WalkJSXFactoryBindings(manager, findFirstJSX(t, sf), "React", false, func(decls []*scope.Variable, emitted bool) {
			if emitted {
				emittedKinds = append(emittedKinds, decls[0].Kind)
			} else {
				ambientScopes = append(ambientScopes, decls[0].Scope)
			}
		})
		if !resolved || len(emittedKinds) != 1 || emittedKinds[0] != scope.DefImport {
			t.Fatalf("expected outer runtime import, got resolved=%v emitted=%v", resolved, emittedKinds)
		}
		if len(ambientScopes) != 1 || ambientScopes[0].Block == nil || ambientScopes[0].Block.Name().Text() != "Inner" {
			t.Fatalf("expected only nearest ambient scope Inner, got %d scopes", len(ambientScopes))
		}
	})
}

func TestJSXRuntimeForCachesPerFile(t *testing.T) {
	sf := parseTSXForJSXRuntime("/** @jsx h */\nexport const el = <div />;")
	ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
	first := JSXRuntimeFor(ctx)
	second := JSXRuntimeFor(ctx)
	if first != second || first.Factory != "h" {
		t.Fatalf("unexpected cached JSXRuntimeFor results: %+v vs %+v", first, second)
	}
}

func TestProductionRulesUseSharedJSXRuntime(t *testing.T) {
	root := moduleRoot(t)
	forbidden := []string{
		".JsxFactory",
		".JsxFragmentFactory",
		".JsxImportSource",
		".ReactNamespace",
	}
	var violations []string
	for _, dir := range []string{"internal/rules", "internal/plugins"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for index, line := range strings.Split(string(contents), "\n") {
				for _, token := range forbidden {
					if strings.Contains(line, token) {
						violations = append(violations, rel+":"+strconv.Itoa(index+1)+" ("+token+")")
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(violations) != 0 {
		t.Fatalf("rules must resolve JSX runtime/factories through jsxruntime instead of reading compiler JSX fields directly:\n  %s", strings.Join(violations, "\n  "))
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find go.mod")
		}
		dir = parent
	}
}
