package scopeanalysis

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestJSXRuntimeForWithParserOptionsJSXPragma(t *testing.T) {
	t.Parallel()

	t.Run("uses parserOptions jsxPragma and jsxFragmentName when tsconfig leaves JSX unspecified", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <><div /></>;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			LanguageOptions: rule.LanguageOptions{
				JSXPragma:          "h",
				JSXPragmaSet:       true,
				JSXFragmentName:    "Fragment",
				JSXFragmentNameSet: true,
			},
		}
		got := JSXRuntimeFor(ctx)
		if got.Automatic || got.Factory != "h" || got.Fragment != "Fragment" {
			t.Fatalf("JSXRuntimeFor() = %+v, want classic Factory=h Fragment=Fragment", got)
		}
	})

	t.Run("parserOptions jsxPragma null selects automatic runtime", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <div />;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			LanguageOptions: rule.LanguageOptions{
				JSXPragmaSet: true,
			},
		}
		got := JSXRuntimeFor(ctx)
		if !got.Automatic || got.Factory != "" || got.Fragment != "" {
			t.Fatalf("JSXRuntimeFor() = %+v, want automatic with empty Factory/Fragment", got)
		}
	})

	t.Run("per-file @jsx pragma overrides parserOptions jsxPragma", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("/** @jsx customH */\nexport const el = <div />;")
		ctx := rule.RuleContext{
			SourceFile: sf,
			LanguageOptions: rule.LanguageOptions{
				JSXPragma:    "h",
				JSXPragmaSet: true,
			},
		}
		got := JSXRuntimeFor(ctx)
		if got.Automatic || got.Factory != "customH" {
			t.Fatalf("JSXRuntimeFor() = %+v, want Factory=customH", got)
		}
	})

	t.Run("ResolvePluginScopeWithLanguageOptions forwards jsxPragma and jsxFragmentName", func(t *testing.T) {
		sf := parseTSXForJSXRuntime("export const el = <><div /></>;")
		scope := ResolvePluginScopeWithLanguageOptions(nil, sf, false, nil, rule.LanguageOptions{
			JSXPragma:          "h",
			JSXPragmaSet:       true,
			JSXFragmentName:    "Frag",
			JSXFragmentNameSet: true,
		})
		if scope == nil || scope.JSXPragma == nil || *scope.JSXPragma != "h" || scope.JSXFragment == nil || *scope.JSXFragment != "Frag" {
			t.Fatalf("ResolvePluginScopeWithLanguageOptions() = %+v, want JSXPragma=h JSXFragment=Frag", scope)
		}

		autoScope := ResolvePluginScopeWithLanguageOptions(&core.CompilerOptions{}, sf, false, nil, rule.LanguageOptions{
			JSXPragmaSet: true,
		})
		if autoScope == nil || autoScope.JSXPragma != nil || autoScope.JSXFragment != nil {
			t.Fatalf("ResolvePluginScopeWithLanguageOptions(null) = %+v, want nil JSXPragma/JSXFragment", autoScope)
		}
	})
}
