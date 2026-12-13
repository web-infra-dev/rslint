package ruleruntime

import (
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// RefStoreInit is immutable initialization data supplied to RefStore by the
// resolved language defaults. Its zero value adds no reference or scope facts.
// Implicit wrapper bindings are facts, not synthetic TypeScript symbols.
type RefStoreInit struct {
	implicitWrapperBindings []string
	nonGlobalTopLevelScope  bool
	globalTopLevelScope     bool
}

func (i RefStoreInit) hasImplicitWrapperBinding(name string) bool {
	for _, candidate := range i.implicitWrapperBindings {
		if candidate == name {
			return true
		}
	}
	return false
}

var moduleRefStoreInit = RefStoreInit{nonGlobalTopLevelScope: true}

var globalProgramRefStoreInit = RefStoreInit{globalTopLevelScope: true}

var commonJSRefStoreInit = RefStoreInit{
	implicitWrapperBindings: []string{"arguments"},
	nonGlobalTopLevelScope:  true,
}

var javascriptSourceExtensions = []string{
	tspath.ExtensionJs,
	tspath.ExtensionJsx,
	tspath.ExtensionMjs,
	tspath.ExtensionCjs,
}

func isJavaScriptSourceExtension(fileName string) bool {
	ext := tspath.GetAnyExtensionFromPath(fileName, nil, tspath.CaseSensitive)
	return tspath.ExtensionIsOneOf(ext, javascriptSourceExtensions)
}

// ResolveLanguageDefaults resolves the concrete Globals and RefStore
// initialization supplied by ESLint's default language selection for fileName,
// together with effective language options.
//
// An omitted source type is filled from the filename: an exact, case-sensitive
// .cjs extension selects commonjs and every other filename selects module,
// matching ESLint. Authored sourceType then selects the inits on every
// extension. module contributes a non-global top-level scope. commonjs
// contributes writable exports and read-only global/module/require everywhere;
// on espree-parsed extensions (.js/.jsx/.mjs/.cjs) it adds the non-global
// wrapper scope and the wrapper-local arguments binding, while
// TypeScript-flavoured extensions keep a global program scope, matching
// typescript-eslint's scope manager. script forces a global program scope even
// when module syntax is present.
func ResolveLanguageDefaults(fileName string, languageOptions rule.LanguageOptions) (rule.GlobalsInit, RefStoreInit, rule.LanguageOptions) {
	if languageOptions.SourceType == "" {
		if tspath.GetAnyExtensionFromPath(fileName, nil, tspath.CaseSensitive) == tspath.ExtensionCjs {
			languageOptions.SourceType = "commonjs"
		} else {
			languageOptions.SourceType = "module"
		}
	}
	switch languageOptions.SourceType {
	case "commonjs":
		if isJavaScriptSourceExtension(fileName) {
			return rule.CommonJSGlobalsInit(), commonJSRefStoreInit, languageOptions
		}
		return rule.CommonJSGlobalsInit(), globalProgramRefStoreInit, languageOptions
	case "module":
		return rule.GlobalsInit{}, moduleRefStoreInit, languageOptions
	case "script":
		return rule.GlobalsInit{}, globalProgramRefStoreInit, languageOptions
	}
	return rule.GlobalsInit{}, RefStoreInit{}, languageOptions
}
