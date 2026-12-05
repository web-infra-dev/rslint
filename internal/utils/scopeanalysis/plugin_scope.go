package scopeanalysis

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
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
// CompilerOptions (reusing tsgo's default-lib mapping). Always returns a
// non-nil slice so explicit `"lib": []` is distinguishable from omitted libs.
func ResolveScopeLibs(options *core.CompilerOptions) []string {
	if options != nil && options.Lib != nil {
		libs := make([]string, 0, len(options.Lib))
		for _, file := range options.Lib {
			if mapped, ok := tsoptions.GetLibFileName(file); ok {
				file = mapped
			}
			if name, ok := extractScopeLibName(file); ok {
				libs = append(libs, name)
			}
		}
		return libs
	}
	if options == nil {
		options = &core.CompilerOptions{}
	}
	name := "lib"
	if extracted, ok := extractScopeLibName(tsoptions.GetDefaultLibFileName(options)); ok {
		name = extracted
	}
	return []string{name}
}

func extractScopeLibName(file string) (string, bool) {
	lower := ecmascript.StringToLowerCase(file)
	rest, ok := strings.CutPrefix(lower, "lib.")
	if !ok {
		return "", false
	}
	for _, suffix := range [...]string{".d.ts", ".d.mts", ".d.cts"} {
		if name, ok := strings.CutSuffix(rest, suffix); ok && name != "" {
			return name, true
		}
	}
	return "", false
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
	if file == nil && !typed {
		return nil
	}
	useTS := typed || (file != nil && !ast.IsSourceFileJS(file))
	if !useTS {
		return &PluginScope{}
	}
	scope := &PluginScope{TypeScript: true}
	if file != nil && file.LanguageVariant == core.LanguageVariantJSX {
		jsx := ResolveJSXRuntime(options, file)
		if !jsx.Automatic {
			if jsx.Factory != "" {
				f := strings.Clone(jsx.Factory)
				scope.JSXPragma = &f
			}
			if jsx.Fragment != "" {
				frag := strings.Clone(jsx.Fragment)
				scope.JSXFragment = &frag
			} else if !jsx.Configured && !jsx.FactoryKnown && !jsx.FragmentKnown {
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
