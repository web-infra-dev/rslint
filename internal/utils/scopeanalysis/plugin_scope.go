package scopeanalysis

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// PluginScope carries Go's pre-resolved scope-analysis options for third-party
// ESLint plugin execution so the JS worker never derives TS dialect, JSX
// runtime, or TypeScript standard libraries from file extensions or compiler
// option RPCs.
//
// Inside a non-nil PluginScope, nil JSXPragma / JSXFragment omit the JSON keys
// and unambiguously disable implicit factory or fragment references (non-JSX
// files, automatic JSX, or plain eslint-scope). Nil Lib omits the key (default
// syntax-only libs); a non-nil empty slice preserves explicit `"lib": []`
// across both encoding/json and go-json-experiment/json via omitzero.
type PluginScope struct {
	TypeScript  bool     `json:"typescript,omitempty,omitzero"`
	JSXPragma   *string  `json:"jsxPragma,omitzero"`
	JSXFragment *string  `json:"jsxFragment,omitzero"`
	Lib         []string `json:"lib,omitzero"`
}

// ResolveScopeLibs derives @typescript-eslint/scope-manager lib names from
// CompilerOptions (reusing tsgo's lib and default-lib mappings). Always returns
// a non-nil slice so explicit `"lib": []` and `noLib: true` are distinguishable
// from omitted syntax-only libs.
func ResolveScopeLibs(options *core.CompilerOptions) []string {
	if options != nil && options.NoLib.IsTrue() {
		return []string{}
	}
	if options != nil && options.Lib != nil {
		libs := make([]string, 0, len(options.Lib))
		for _, file := range options.Lib {
			mapped, ok := tsoptions.GetLibFileName(file)
			if !ok {
				continue
			}
			if name, ok := extractScopeLibName(mapped); ok && !slices.Contains(libs, name) {
				libs = append(libs, name)
			}
		}
		return libs
	}
	if options == nil {
		options = &core.CompilerOptions{}
	}
	name, ok := extractScopeLibName(tsoptions.GetDefaultLibFileName(options))
	if !ok {
		name = "lib"
	}
	return []string{name}
}

func extractScopeLibName(file string) (string, bool) {
	if file == "lib.d.ts" {
		return "lib", true
	}
	rest, ok := strings.CutPrefix(file, "lib.")
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, ".d.ts")
	if !ok || name == "" {
		return "", false
	}
	return name, true
}

// ResolvePluginScope computes the complete Go-authoritative scope metadata for
// file. Its TypeScript flag matches estree.Builder's `!p.isJS` invariant
// (`typed || !ast.IsSourceFileJS(file)`).
func ResolvePluginScope(options *core.CompilerOptions, file *ast.SourceFile, typed bool) *PluginScope {
	var libs []string
	if typed {
		libs = ResolveScopeLibs(options)
	}
	return ResolvePluginScopeWithLibs(options, file, typed, libs)
}

// ResolvePluginScopeWithLibs is like ResolvePluginScope but reuses a
// program-level scope-lib slice computed once per typed Program.
func ResolvePluginScopeWithLibs(options *core.CompilerOptions, file *ast.SourceFile, typed bool, libs []string) *PluginScope {
	return ResolvePluginScopeWithLanguageOptions(options, file, typed, libs, rule.LanguageOptions{})
}

// ResolvePluginScopeWithLanguageOptions is like ResolvePluginScopeWithLibs but
// also honors `languageOptions.parserOptions.jsxPragma` and `jsxFragmentName`
// when tsconfig leaves JSX unspecified.
func ResolvePluginScopeWithLanguageOptions(options *core.CompilerOptions, file *ast.SourceFile, typed bool, libs []string, langOpts rule.LanguageOptions) *PluginScope {
	if file == nil && !typed {
		return nil
	}
	useTS := typed || (file != nil && !ast.IsSourceFileJS(file))
	if !useTS {
		return &PluginScope{}
	}
	scope := &PluginScope{TypeScript: true}
	if file != nil && file.LanguageVariant == core.LanguageVariantJSX && !ast.IsJsonSourceFile(file) {
		jsx := resolveJSXRuntimeWithLanguageOptions(options, file, nil, langOpts, true, false)
		if !jsx.Automatic {
			if jsx.Factory != "" {
				f := strings.Clone(jsx.Factory)
				scope.JSXPragma = &f
			}
			if jsx.Fragment != "" {
				frag := strings.Clone(jsx.Fragment)
				scope.JSXFragment = &frag
			} else if !typed && !jsx.Configured && !jsx.FactoryKnown && !jsx.FragmentKnown && !langOpts.JSXFragmentNameSet {
				// Syntax-only files without a tsconfig or JSX pragmas retain
				// default Fragment handling for community ESLint plugins.
				frag := "Fragment"
				scope.JSXFragment = &frag
			}
		}
	}
	if typed {
		scope.Lib = libs
	}
	return scope
}

// ClonePluginScope detaches a PluginScope from any SourceFile backing strings
// and shared lib slices for progressive/deferred plugin execution.
func ClonePluginScope(scope *PluginScope) *PluginScope {
	if scope == nil {
		return nil
	}
	cloned := &PluginScope{TypeScript: scope.TypeScript}
	if scope.JSXPragma != nil {
		pragma := strings.Clone(*scope.JSXPragma)
		cloned.JSXPragma = &pragma
	}
	if scope.JSXFragment != nil {
		fragment := strings.Clone(*scope.JSXFragment)
		cloned.JSXFragment = &fragment
	}
	if scope.Lib != nil {
		cloned.Lib = slices.Clone(scope.Lib)
		for i, lib := range cloned.Lib {
			cloned.Lib[i] = strings.Clone(lib)
		}
	}
	return cloned
}
