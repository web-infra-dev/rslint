package reactutil

import (
	"runtime"
	"sync"
	"weak"

	"github.com/web-infra-dev/rslint/internal/rule"
)

type componentWrapperSpec struct {
	Object                string
	Property              string
	UsesPragmaPlaceholder bool
}

// ReactSettings holds the immutable React plugin settings parsed once per
// [rule.RuleEnvironment] and shared across files and rules without observing
// the Program (preserving autofix cache purity).
//
// All returned slices are read-only and clipped to `[:len:len]` so callers
// cannot overwrite shared backing arrays when appending.
type ReactSettings struct {
	Version               [3]int
	Pragma                string
	Fragment              string
	CreateClass           string
	PropWrappers          []PropWrapperEntry
	validatedPragma       string
	defaultPragmaWrappers []ComponentWrapperEntry
	userCompWrappers      []componentWrapperSpec
}

var defaultReactSettings = ReactSettings{
	Version:               [3]int{999, 999, 999},
	Pragma:                DefaultReactPragma,
	Fragment:              DefaultReactFragment,
	CreateClass:           DefaultReactCreateClass,
	validatedPragma:       DefaultReactPragma,
	defaultPragmaWrappers: defaultReactComponentWrappers[:len(defaultReactComponentWrappers):len(defaultReactComponentWrappers)],
}

type reactSettingsFileKey struct {
	env *rule.RuleEnvironment
}

var reactSettingsEnvCache sync.Map // weak.Pointer[rule.RuleEnvironment] -> *ReactSettings

// GetReactSettings returns the parsed React plugin settings for ctx.
//
//   - When ctx.Settings is empty or contains no React-related keys, returns
//     the shared read-only default singleton with zero allocations.
//   - When ctx has a bound [rule.RuleEnvironment] with non-nil Settings,
//     caches the parsed *ReactSettings across files by weak environment
//     identity (with [runtime.AddCleanup] GC eviction) and per-file in
//     [rule.FileCache], without touching Program.
//   - For manually constructed contexts without a bound environment, parses
//     ctx.Settings directly so mutable test maps never alias.
func GetReactSettings(ctx rule.RuleContext) *ReactSettings {
	if len(ctx.Settings) == 0 {
		return &defaultReactSettings
	}
	if env := ctx.Environment(); env != nil && env.Settings != nil {
		return rule.CachedByFile(ctx, reactSettingsFileKey{env: env}, func() *ReactSettings {
			return cachedReactSettingsForEnv(env)
		})
	}
	return parseReactSettings(ctx.Settings)
}

func cachedReactSettingsForEnv(env *rule.RuleEnvironment) *ReactSettings {
	key := weak.Make(env)
	if stored, ok := reactSettingsEnvCache.Load(key); ok {
		if cached, ok := stored.(*ReactSettings); ok {
			return cached
		}
	}
	parsed := parseReactSettings(env.Settings)
	if stored, loaded := reactSettingsEnvCache.LoadOrStore(key, parsed); loaded {
		if existing, ok := stored.(*ReactSettings); ok {
			return existing
		}
	}
	runtime.AddCleanup(env, func(dead weak.Pointer[rule.RuleEnvironment]) {
		reactSettingsEnvCache.Delete(dead)
	}, key)
	return parsed
}

func parseReactSettings(settings map[string]interface{}) *ReactSettings {
	if len(settings) == 0 {
		return &defaultReactSettings
	}
	_, hasReact := settings["react"]
	rawCompWrappers, hasCompWrappers := settings["componentWrapperFunctions"]
	_, hasPropWrappers := settings["propWrapperFunctions"]
	if !hasReact && !hasCompWrappers && !hasPropWrappers {
		return &defaultReactSettings
	}

	major, minor, patch := ParseReactVersion(settings)
	pragma := GetReactPragma(settings)
	fragment := GetReactFragmentPragma(settings)
	createClass := GetReactCreateClass(settings)
	validatedPragma := pragma
	if !isJavaScriptIdentifier(validatedPragma) {
		validatedPragma = DefaultReactPragma
	}

	propWrappers := GetPropWrapperFunctions(settings)
	if len(propWrappers) > 0 {
		propWrappers = propWrappers[:len(propWrappers):len(propWrappers)]
	}

	var userSpecs []componentWrapperSpec
	if hasCompWrappers {
		userSpecs = parseComponentWrapperSpecs(rawCompWrappers)
	}

	defaultWrappers := materializeComponentWrappers(validatedPragma, userSpecs)

	return &ReactSettings{
		Version:               [3]int{major, minor, patch},
		Pragma:                pragma,
		Fragment:              fragment,
		CreateClass:           createClass,
		PropWrappers:          propWrappers,
		validatedPragma:       validatedPragma,
		defaultPragmaWrappers: defaultWrappers,
		userCompWrappers:      userSpecs,
	}
}

func parseComponentWrapperSpecs(raw interface{}) []componentWrapperSpec {
	var specs []componentWrapperSpec
	add := func(v interface{}) {
		switch e := v.(type) {
		case string:
			if e != "" {
				specs = append(specs, componentWrapperSpec{Property: e})
			}
		case map[string]interface{}:
			prop, _ := e["property"].(string)
			if prop == "" {
				return
			}
			obj, _ := e["object"].(string)
			if obj == "<pragma>" {
				specs = append(specs, componentWrapperSpec{Property: prop, UsesPragmaPlaceholder: true})
			} else {
				specs = append(specs, componentWrapperSpec{Object: obj, Property: prop})
			}
		}
	}
	switch r := raw.(type) {
	case []interface{}:
		for _, v := range r {
			add(v)
		}
	default:
		add(r)
	}
	return specs
}

func materializeComponentWrappers(pragma string, specs []componentWrapperSpec) []ComponentWrapperEntry {
	resolvedPragma := pragma
	if resolvedPragma == "" {
		resolvedPragma = DefaultReactPragma
	}
	base := DefaultComponentWrappers(resolvedPragma)
	if len(specs) == 0 {
		return base
	}
	out := make([]ComponentWrapperEntry, 0, len(base)+len(specs))
	out = append(out, base...)
	for _, spec := range specs {
		obj := spec.Object
		if spec.UsesPragmaPlaceholder {
			obj = resolvedPragma
		}
		out = append(out, ComponentWrapperEntry{
			Object:           obj,
			Property:         spec.Property,
			IsUserConfigured: true,
		})
	}
	return out[:len(out):len(out)]
}

// EffectivePragma resolves the active React pragma for ctx, honoring file-level
// `@jsx` comment annotations ahead of `settings.react.pragma`, matching
// [GetReactPragmaFromContext].
func (s *ReactSettings) EffectivePragma(ctx rule.RuleContext) string {
	if ctx.SourceFile != nil {
		annotation := ctx.SourceFile.GetOrComputeData(jsxPragmaAnnotationKey, jsxAnnotationPragma)
		if annotation.found {
			if isJavaScriptIdentifier(annotation.name) {
				return annotation.name
			}
			return DefaultReactPragma
		}
	}
	return s.validatedPragma
}

// VersionLessThan reports whether the configured React version is strictly
// less than major.minor.patch, matching [ReactVersionLessThan].
func (s *ReactSettings) VersionLessThan(major, minor, patch int) bool {
	if s.Version[0] != major {
		return s.Version[0] < major
	}
	if s.Version[1] != minor {
		return s.Version[1] < minor
	}
	return s.Version[2] < patch
}

// ComponentWrappers returns the component wrapper list for the given effective
// pragma, mirroring [GetComponentWrapperFunctions]. For files whose pragma
// matches the configured default (the common case without a `@jsx` override),
// returns the precomputed read-only slice with zero allocations.
func (s *ReactSettings) ComponentWrappers(pragma string) []ComponentWrapperEntry {
	resolvedPragma := pragma
	if resolvedPragma == "" {
		resolvedPragma = DefaultReactPragma
	}
	if resolvedPragma == s.validatedPragma {
		return s.defaultPragmaWrappers
	}
	return materializeComponentWrappers(resolvedPragma, s.userCompWrappers)
}
