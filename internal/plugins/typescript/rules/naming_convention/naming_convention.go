package naming_convention

import (
	"cmp"
	_ "embed"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed naming_convention.schema.json
var schemaJSON []byte

// NamingConventionRule is the exported rule for registration.
var NamingConventionRule = rule.CreateRule(rule.Rule{
	Name:   "naming-convention",
	Schema: rule.NewSchema(schemaJSON),
	Run:    run,
})

// ---- Enums ----

type predefinedFormat int

const (
	formatCamelCase predefinedFormat = iota
	formatStrictCamelCase
	formatPascalCase
	formatStrictPascalCase
	formatSnakeCase
	formatUpperCase
)

func parseFormatName(s string) (predefinedFormat, bool) {
	switch s {
	case "camelCase":
		return formatCamelCase, true
	case "strictCamelCase":
		return formatStrictCamelCase, true
	case "PascalCase":
		return formatPascalCase, true
	case "StrictPascalCase":
		return formatStrictPascalCase, true
	case "snake_case":
		return formatSnakeCase, true
	case "UPPER_CASE":
		return formatUpperCase, true
	default:
		return 0, false
	}
}

func formatName(format predefinedFormat) string {
	switch format {
	case formatCamelCase:
		return "camelCase"
	case formatStrictCamelCase:
		return "strictCamelCase"
	case formatPascalCase:
		return "PascalCase"
	case formatStrictPascalCase:
		return "StrictPascalCase"
	case formatSnakeCase:
		return "snake_case"
	case formatUpperCase:
		return "UPPER_CASE"
	default:
		return ""
	}
}

type underscoreOption int

const (
	underscoreNone underscoreOption = iota // not specified — no check, no stripping
	underscoreForbid
	underscoreAllow
	underscoreRequire
	underscoreRequireDouble
	underscoreAllowDouble
	underscoreAllowSingleOrDouble
)

func parseUnderscoreOption(s string) underscoreOption {
	switch s {
	case "forbid":
		return underscoreForbid
	case "allow":
		return underscoreAllow
	case "require":
		return underscoreRequire
	case "requireDouble":
		return underscoreRequireDouble
	case "allowDouble":
		return underscoreAllowDouble
	case "allowSingleOrDouble":
		return underscoreAllowSingleOrDouble
	default:
		return underscoreAllow
	}
}

type selectorKind int

const (
	// Individual selectors
	selectorVariable selectorKind = 1 << iota
	selectorFunction
	selectorParameter
	selectorClassProperty
	selectorObjectLiteralProperty
	selectorTypeProperty
	selectorParameterProperty
	selectorEnumMember
	selectorClassMethod
	selectorObjectLiteralMethod
	selectorTypeMethod
	selectorClassicAccessor
	selectorAutoAccessor
	selectorClass
	selectorInterface
	selectorTypeAlias
	selectorEnum
	selectorTypeParameter
	selectorImport
)

// Group selectors
const (
	selectorVariableLike = selectorVariable | selectorFunction | selectorParameter
	selectorMemberLike   = selectorClassProperty | selectorObjectLiteralProperty | selectorTypeProperty |
		selectorParameterProperty | selectorEnumMember | selectorClassMethod | selectorObjectLiteralMethod |
		selectorTypeMethod | selectorClassicAccessor | selectorAutoAccessor
	selectorTypeLike        = selectorClass | selectorInterface | selectorTypeAlias | selectorEnum | selectorTypeParameter
	selectorMethod          = selectorClassMethod | selectorObjectLiteralMethod | selectorTypeMethod
	selectorProperty        = selectorClassProperty | selectorObjectLiteralProperty | selectorTypeProperty
	selectorAccessor        = selectorClassicAccessor | selectorAutoAccessor
	selectorDefault         = selectorVariableLike | selectorMemberLike | selectorTypeLike | selectorImport
	selectorUnusedSupported = selectorVariableLike | selectorTypeLike
)

func parseSelectorKind(s string) (selectorKind, bool) {
	switch s {
	case "variable":
		return selectorVariable, true
	case "function":
		return selectorFunction, true
	case "parameter":
		return selectorParameter, true
	case "classProperty":
		return selectorClassProperty, true
	case "objectLiteralProperty":
		return selectorObjectLiteralProperty, true
	case "typeProperty":
		return selectorTypeProperty, true
	case "parameterProperty":
		return selectorParameterProperty, true
	case "enumMember":
		return selectorEnumMember, true
	case "classMethod":
		return selectorClassMethod, true
	case "objectLiteralMethod":
		return selectorObjectLiteralMethod, true
	case "typeMethod":
		return selectorTypeMethod, true
	case "classicAccessor":
		return selectorClassicAccessor, true
	case "autoAccessor":
		return selectorAutoAccessor, true
	case "class":
		return selectorClass, true
	case "interface":
		return selectorInterface, true
	case "typeAlias":
		return selectorTypeAlias, true
	case "enum":
		return selectorEnum, true
	case "typeParameter":
		return selectorTypeParameter, true
	case "import":
		return selectorImport, true
	// Group selectors
	case "default":
		return selectorDefault, true
	case "variableLike":
		return selectorVariableLike, true
	case "memberLike":
		return selectorMemberLike, true
	case "typeLike":
		return selectorTypeLike, true
	case "method":
		return selectorMethod, true
	case "property":
		return selectorProperty, true
	case "accessor":
		return selectorAccessor, true
	default:
		return 0, false
	}
}

type modifierKind int

const (
	modifierConst modifierKind = 1 << iota
	modifierReadonly
	modifierStatic
	modifierPublic
	modifierProtected
	modifierPrivate
	modifierHashPrivate
	modifierAbstract
	modifierDestructured
	modifierGlobal
	modifierExported
	modifierUnused
	modifierRequiresQuotes
	modifierOverride
	modifierAsync
	modifierDefault
	modifierNamespace
)

func parseModifier(s string) (modifierKind, bool) {
	switch s {
	case "const":
		return modifierConst, true
	case "readonly":
		return modifierReadonly, true
	case "static":
		return modifierStatic, true
	case "public":
		return modifierPublic, true
	case "protected":
		return modifierProtected, true
	case "private":
		return modifierPrivate, true
	case "#private":
		return modifierHashPrivate, true
	case "abstract":
		return modifierAbstract, true
	case "destructured":
		return modifierDestructured, true
	case "global":
		return modifierGlobal, true
	case "exported":
		return modifierExported, true
	case "unused":
		return modifierUnused, true
	case "requiresQuotes":
		return modifierRequiresQuotes, true
	case "override":
		return modifierOverride, true
	case "async":
		return modifierAsync, true
	case "default":
		return modifierDefault, true
	case "namespace":
		return modifierNamespace, true
	default:
		return 0, false
	}
}

type typeModifierKind int

const (
	typeModBoolean typeModifierKind = 1 << iota
	typeModString
	typeModNumber
	typeModFunction
	typeModArray
)

func parseTypeModifier(s string) (typeModifierKind, bool) {
	switch s {
	case "boolean":
		return typeModBoolean, true
	case "string":
		return typeModString, true
	case "number":
		return typeModNumber, true
	case "function":
		return typeModFunction, true
	case "array":
		return typeModArray, true
	default:
		return 0, false
	}
}

// ---- Normalized config types ----

type matchRegex struct {
	regex *esregexp.RegExp
	match bool
}

type normalizedSelector struct {
	selector           selectorKind
	modifiers          modifierKind
	types              typeModifierKind
	filter             *matchRegex
	format             []predefinedFormat // nil means "no format check" (format: null)
	custom             *matchRegex
	leadingUnderscore  underscoreOption
	trailingUnderscore underscoreOption
	prefix             []string
	suffix             []string
	modifierWeight     int
	formatNull         bool
	hasTypes           bool
}

type namingOptionsCacheKey struct {
	// A Go pointer in the map key keeps the slice backing array alive, so the
	// allocator cannot reuse this identity for another config.
	first  *any
	length int
}

const individualSelectorCount = 19

type parsedNamingOptions struct {
	selectorsByKind [individualSelectorCount][]normalizedSelector
	neededModifiers [individualSelectorCount]modifierKind
	activeSelectors selectorKind
	listenerCount   int
	allModifiers    modifierKind
}

const maxCachedNamingOptions = 64

var namingOptionsCache = struct {
	sync.RWMutex
	entries map[namingOptionsCacheKey]*parsedNamingOptions
	keys    [maxCachedNamingOptions]namingOptionsCacheKey
	next    int
}{
	entries: make(map[namingOptionsCacheKey]*parsedNamingOptions),
}

var (
	defaultNamingOptionsOnce sync.Once
	defaultNamingOptions     *parsedNamingOptions
)

// getParsedNamingOptions parses each immutable config-resolver option slice once.
// Files with the same matched config shape share that exact slice, so a project
// normally has only a handful of entries even when the rule runs on thousands
// of files. The bounded cache also prevents repeated regexp compilation.
func getParsedNamingOptions(options []any) *parsedNamingOptions {
	if len(options) == 0 {
		defaultNamingOptionsOnce.Do(func() {
			defaultNamingOptions = buildParsedNamingOptions(options)
		})
		return defaultNamingOptions
	}

	key := namingOptionsCacheKey{first: &options[0], length: len(options)}
	namingOptionsCache.RLock()
	parsed, ok := namingOptionsCache.entries[key]
	namingOptionsCache.RUnlock()
	if ok {
		return parsed
	}

	parsed = buildParsedNamingOptions(options)
	namingOptionsCache.Lock()
	defer namingOptionsCache.Unlock()
	if existing, ok := namingOptionsCache.entries[key]; ok {
		return existing
	}
	if len(namingOptionsCache.entries) == maxCachedNamingOptions {
		delete(namingOptionsCache.entries, namingOptionsCache.keys[namingOptionsCache.next])
	}
	namingOptionsCache.entries[key] = parsed
	namingOptionsCache.keys[namingOptionsCache.next] = key
	namingOptionsCache.next = (namingOptionsCache.next + 1) % maxCachedNamingOptions
	return parsed
}

const quotingSelectors = selectorProperty | selectorMethod | selectorAccessor | selectorEnumMember

// supportedModifiersForSelector returns the exact modifiers an individual
// selector can receive at runtime, matching upstream typescript-eslint's
// per-selector handlers.
func supportedModifiersForSelector(sk selectorKind) modifierKind {
	switch sk {
	case selectorVariable:
		return modifierConst | modifierDestructured | modifierExported | modifierGlobal | modifierUnused | modifierAsync
	case selectorFunction:
		return modifierExported | modifierGlobal | modifierUnused | modifierAsync
	case selectorParameter:
		return modifierDestructured | modifierUnused
	case selectorClassProperty:
		return modifierPublic | modifierProtected | modifierPrivate | modifierHashPrivate |
			modifierStatic | modifierReadonly | modifierAbstract | modifierOverride | modifierRequiresQuotes
	case selectorObjectLiteralProperty:
		return modifierPublic | modifierRequiresQuotes
	case selectorTypeProperty:
		return modifierPublic | modifierReadonly | modifierRequiresQuotes
	case selectorParameterProperty:
		return modifierPublic | modifierProtected | modifierPrivate | modifierReadonly | modifierOverride
	case selectorEnumMember:
		return modifierRequiresQuotes
	case selectorClassMethod:
		return modifierPublic | modifierProtected | modifierPrivate | modifierHashPrivate |
			modifierStatic | modifierReadonly | modifierAbstract | modifierOverride | modifierAsync | modifierRequiresQuotes
	case selectorObjectLiteralMethod:
		return modifierPublic | modifierAsync | modifierRequiresQuotes
	case selectorTypeMethod:
		return modifierPublic | modifierRequiresQuotes
	case selectorClassicAccessor, selectorAutoAccessor:
		return modifierPublic | modifierProtected | modifierPrivate | modifierHashPrivate |
			modifierStatic | modifierAbstract | modifierOverride | modifierRequiresQuotes
	case selectorClass:
		return modifierAbstract | modifierExported | modifierUnused
	case selectorInterface, selectorTypeAlias, selectorEnum:
		return modifierExported | modifierUnused
	case selectorTypeParameter:
		return modifierUnused
	case selectorImport:
		return modifierDefault | modifierNamespace
	default:
		return 0
	}
}

func selectorApplicableToIndividual(sel *normalizedSelector, individual selectorKind, supportedMods modifierKind, supportsTypes bool) bool {
	if sel.selector&individual == 0 {
		return false
	}
	// If the option requires any modifier that this individual selector can
	// never carry, it can never match at runtime.
	if sel.modifiers&^supportedMods != 0 {
		return false
	}
	// An explicitly empty `types: []` list matches no type on selectors that
	// support type checks (whereas selectors that do not support `types` ignore
	// the `types` option, matching upstream isCorrectType).
	if supportsTypes && sel.hasTypes && sel.types == 0 {
		return false
	}
	return true
}

func buildParsedNamingOptions(options []any) *parsedNamingOptions {
	allSelectors := parseOptions(options)
	parsed := &parsedNamingOptions{}
	var bucketCounts [individualSelectorCount]int
	total := 0
	for index := range individualSelectorCount {
		individual := selectorKind(1 << index)
		supportedMods := supportedModifiersForSelector(individual)
		supportsTypes := selectorSupportsTypes(individual)
		for i := range allSelectors {
			if selectorApplicableToIndividual(&allSelectors[i], individual, supportedMods, supportsTypes) {
				bucketCounts[index]++
			}
		}
		total += bucketCounts[index]
	}
	if total == 0 {
		return parsed
	}

	backing := make([]normalizedSelector, 0, total)
	for index := range individualSelectorCount {
		count := bucketCounts[index]
		if count == 0 {
			continue
		}
		individual := selectorKind(1 << index)
		supportedMods := supportedModifiersForSelector(individual)
		supportsTypes := selectorSupportsTypes(individual)
		start := len(backing)
		for i := range allSelectors {
			sel := allSelectors[i]
			if !selectorApplicableToIndividual(&sel, individual, supportedMods, supportsTypes) {
				continue
			}
			// Keep modifierWeight (already computed from option.types) matching
			// upstream normalizeOption, while only enforcing type checks on
			// individual selectors that actually support types.
			if !supportsTypes {
				sel.types = 0
				sel.hasTypes = false
			}
			backing = append(backing, sel)
		}
		bucket := backing[start : start+count : start+count]
		// Sort each individual selector's applicable configs independently so
		// unrelated selectors never compare against each other. Within one
		// individual selector, every distinct selectorKind has a unique rank
		// (individual < method/property/accessor < variableLike/memberLike/typeLike < default),
		// so comparing (rank, -modifierWeight) is a strict weak ordering and
		// SortStableFunc preserves option order for equal selector & weight.
		slices.SortStableFunc(bucket, func(a, b normalizedSelector) int {
			if c := cmp.Compare(selectorSpecificityRank(a.selector), selectorSpecificityRank(b.selector)); c != 0 {
				return c
			}
			return cmp.Compare(b.modifierWeight, a.modifierWeight)
		})
		// Truncate unreachable selectors shadowed by an unconditional match
		// before computing neededModifiers/allModifiers, so dead tail rules
		// (e.g. a `default` rule with `unused`/`exported` behind an
		// unconditional individual override) never trigger modifier collection.
		var needed modifierKind
		for i := range bucket {
			sel := &bucket[i]
			needed |= sel.modifiers
			if sel.modifiers == 0 && sel.filter == nil && sel.types == 0 {
				bucket = bucket[: i+1 : i+1]
				break
			}
		}
		// Exported declarations never receive the unused modifier, even when
		// the selector does not explicitly mention exported.
		if needed&modifierUnused != 0 && supportedMods&modifierExported != 0 {
			needed |= modifierExported
		}
		parsed.selectorsByKind[index] = bucket
		parsed.neededModifiers[index] = needed
		parsed.activeSelectors |= individual
		parsed.allModifiers |= needed
	}
	for _, binding := range namingListenerBindings {
		if parsed.activeSelectors&binding.selectors != 0 {
			parsed.listenerCount++
		}
	}
	return parsed
}

// selectorSpecificityRank orders selector kinds from narrowest to broadest
// within a single individual selector's bucket.
func selectorSpecificityRank(sk selectorKind) int {
	if bits.OnesCount(uint(sk)) == 1 {
		return 0
	}
	switch sk {
	case selectorMethod, selectorProperty, selectorAccessor:
		return 1
	case selectorDefault:
		return 3
	default:
		return 2
	}
}

// ---- Format checking functions ----
// These port typescript-eslint's character-based implementation (derived from
// tslint-consistent-codestyle), NOT a regex. The difference is load-bearing:
//   - empty strings are considered valid for every format (supports names that
//     trim down to "" after leadingUnderscore: "allow", e.g. a lone `_`)
//   - characters that are neither upper nor lowercase letters (e.g. `$`, digits)
//     are treated neutrally and pass both camelCase and PascalCase first-char
//     checks, matching JS `c === c.toLowerCase() && c === c.toUpperCase()`.
// See: https://github.com/typescript-eslint/typescript-eslint/blob/v6.21.0/packages/eslint-plugin/src/rules/naming-convention-utils/format.ts

func isUppercaseRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r >= 'A' && r <= 'Z'
	}
	// Upstream reads one UTF-16 code unit, and a lone surrogate has no case,
	// so a character outside the BMP counts as neither upper nor lower case.
	if r > 0xFFFF {
		return false
	}
	c := string(r)
	return ecmascript.StringToUpperCase(c) == c && ecmascript.StringToLowerCase(c) != c
}

// Matches JS `name[0] === name[0].toUpperCase()`: returns true for uppercase
// letters AND for characters with no case distinction (e.g. `$`, digits) —
// a character outside the BMP among them, since upstream indexes one UTF-16
// code unit and a lone surrogate is its own uppercase.
func firstIsUpper(name string) bool {
	if len(name) == 0 {
		return true
	}
	if b := name[0]; b < utf8.RuneSelf {
		return b < 'a' || b > 'z'
	}
	r, _ := utf8.DecodeRuneInString(name)
	if r > 0xFFFF {
		return true
	}
	c := string(r)
	return ecmascript.StringToUpperCase(c) == c
}

// Matches JS `name[0] === name[0].toLowerCase()`: symmetric to firstIsUpper.
func firstIsLower(name string) bool {
	if len(name) == 0 {
		return true
	}
	if b := name[0]; b < utf8.RuneSelf {
		return b < 'A' || b > 'Z'
	}
	r, _ := utf8.DecodeRuneInString(name)
	if r > 0xFFFF {
		return true
	}
	c := string(r)
	return ecmascript.StringToLowerCase(c) == c
}

func checkPascalCase(name string) bool {
	if len(name) == 0 {
		return true
	}
	return firstIsUpper(name) && strings.IndexByte(name, '_') < 0
}

func checkStrictPascalCase(name string) bool {
	if len(name) == 0 {
		return true
	}
	return firstIsUpper(name) && hasStrictCamelHumps(name, true)
}

func checkCamelCase(name string) bool {
	if len(name) == 0 {
		return true
	}
	return firstIsLower(name) && strings.IndexByte(name, '_') < 0
}

func checkStrictCamelCase(name string) bool {
	if len(name) == 0 {
		return true
	}
	return firstIsLower(name) && hasStrictCamelHumps(name, false)
}

// hasStrictCamelHumps ports the typescript-eslint algorithm: no leading `_`,
// no internal `_`, and no two consecutive uppercase letters (case-distinct
// runs must alternate). `isUpper` tracks whether the *next* run is expected
// to be uppercase; on a mismatch we flip, on a match of two uppercase runs
// we reject.
func hasStrictCamelHumps(name string, isUpper bool) bool {
	if len(name) == 0 {
		return true
	}
	if name[0] == '_' {
		return false
	}
	i := 1
	if name[0] >= utf8.RuneSelf {
		var r rune
		r, i = utf8.DecodeRuneInString(name)
		// In UTF-16, a non-BMP character occupies two surrogates; upstream's loop
		// starts at index 1 and sees the caseless low surrogate, flipping isUpper
		// to false before checking the next character.
		if r > 0xFFFF {
			isUpper = false
		}
	}
	for i < len(name) {
		var charIsUpper bool
		if b := name[i]; b < utf8.RuneSelf {
			if b == '_' {
				return false
			}
			charIsUpper = b >= 'A' && b <= 'Z'
			i++
		} else {
			r, size := utf8.DecodeRuneInString(name[i:])
			charIsUpper = isUppercaseRune(r)
			i += size
		}
		if isUpper == charIsUpper {
			if isUpper {
				return false
			}
		} else {
			isUpper = !isUpper
		}
	}
	return true
}

func isLowerCaseString(name string) bool {
	for i := range len(name) {
		c := name[i]
		if c >= utf8.RuneSelf {
			return name == ecmascript.StringToLowerCase(name)
		}
		if c >= 'A' && c <= 'Z' {
			return false
		}
	}
	return true
}

func isUpperCaseString(name string) bool {
	for i := range len(name) {
		c := name[i]
		if c >= utf8.RuneSelf {
			return name == ecmascript.StringToUpperCase(name)
		}
		if c >= 'a' && c <= 'z' {
			return false
		}
	}
	return true
}

func checkSnakeCase(name string) bool {
	if len(name) == 0 {
		return true
	}
	return isLowerCaseString(name) && validateSnakeUnderscores(name)
}

func checkUpperCase(name string) bool {
	if len(name) == 0 {
		return true
	}
	return isUpperCaseString(name) && validateSnakeUnderscores(name)
}

// validateSnakeUnderscores rejects leading `_`, adjacent `__`, and trailing `_`.
func validateSnakeUnderscores(name string) bool {
	if len(name) == 0 {
		return true
	}
	return name[0] != '_' && name[len(name)-1] != '_' && !strings.Contains(name, "__")
}

func checkFormat(name string, format predefinedFormat) bool {
	switch format {
	case formatCamelCase:
		return checkCamelCase(name)
	case formatStrictCamelCase:
		return checkStrictCamelCase(name)
	case formatPascalCase:
		return checkPascalCase(name)
	case formatStrictPascalCase:
		return checkStrictPascalCase(name)
	case formatSnakeCase:
		return checkSnakeCase(name)
	case formatUpperCase:
		return checkUpperCase(name)
	default:
		return true
	}
}

// ---- Options parsing ----

func parseOptions(options []any) []normalizedSelector {
	if len(options) == 0 {
		return getDefaultConfig()
	}

	var selectors []normalizedSelector
	for _, opt := range options {
		optMap, ok := opt.(map[string]interface{})
		if !ok {
			continue
		}
		selectors = append(selectors, parseOneSelector(optMap)...)
	}

	return selectors
}

func getDefaultConfig() []normalizedSelector {
	return parseOptions([]any{
		map[string]interface{}{
			"selector":           "default",
			"format":             []interface{}{"camelCase"},
			"leadingUnderscore":  "allow",
			"trailingUnderscore": "allow",
		},
		map[string]interface{}{
			"selector": "import",
			"format":   []interface{}{"camelCase", "PascalCase"},
		},
		map[string]interface{}{
			"selector":           "variable",
			"format":             []interface{}{"camelCase", "UPPER_CASE"},
			"leadingUnderscore":  "allow",
			"trailingUnderscore": "allow",
		},
		map[string]interface{}{
			"selector": "typeLike",
			"format":   []interface{}{"PascalCase"},
		},
	})
}

func parseOneSelector(optMap map[string]interface{}) []normalizedSelector {
	// Parse selector(s) - can be a string or array of strings
	var selectorKinds []selectorKind
	switch v := optMap["selector"].(type) {
	case string:
		if sk, ok := parseSelectorKind(v); ok {
			selectorKinds = append(selectorKinds, sk)
		}
	case []interface{}:
		for _, s := range v {
			if str, ok := s.(string); ok {
				if sk, ok := parseSelectorKind(str); ok {
					selectorKinds = append(selectorKinds, sk)
				}
			}
		}
	}

	if len(selectorKinds) == 0 {
		return nil
	}

	// Parse format
	var formats []predefinedFormat
	formatNull := false
	if formatVal, exists := optMap["format"]; exists {
		if formatVal == nil {
			formatNull = true
		} else if arr, ok := formatVal.([]interface{}); ok {
			for _, f := range arr {
				if str, ok := f.(string); ok {
					if pf, ok := parseFormatName(str); ok {
						formats = append(formats, pf)
					}
				}
			}
		}
	}

	// Parse modifiers
	var mods modifierKind
	if modsVal, ok := optMap["modifiers"].([]interface{}); ok {
		for _, m := range modsVal {
			if str, ok := m.(string); ok {
				if mk, ok := parseModifier(str); ok {
					mods |= mk
				}
			}
		}
	}

	// Parse types
	var types typeModifierKind
	hasTypes := false
	if typesVal, ok := optMap["types"].([]interface{}); ok {
		hasTypes = true
		for _, t := range typesVal {
			if str, ok := t.(string); ok {
				if tk, ok := parseTypeModifier(str); ok {
					types |= tk
				}
			}
		}
	}

	// Parse filter
	var filter *matchRegex
	if filterVal, exists := optMap["filter"]; exists {
		filter = parseMatchRegex(filterVal)
	}

	// Parse custom
	var custom *matchRegex
	if customVal, exists := optMap["custom"]; exists {
		custom = parseMatchRegex(customVal)
	}

	// Parse underscores — when not specified, use underscoreNone (no check, no strip),
	// matching the original ESLint rule behavior where omitted options mean no processing.
	leadingUnderscore := underscoreNone
	if v, ok := optMap["leadingUnderscore"].(string); ok {
		leadingUnderscore = parseUnderscoreOption(v)
	}

	trailingUnderscore := underscoreNone
	if v, ok := optMap["trailingUnderscore"].(string); ok {
		trailingUnderscore = parseUnderscoreOption(v)
	}

	// Parse prefix/suffix
	var prefix, suffix []string
	if arr, ok := optMap["prefix"].([]interface{}); ok {
		for _, p := range arr {
			if s, ok := p.(string); ok {
				prefix = append(prefix, s)
			}
		}
	}
	if arr, ok := optMap["suffix"].([]interface{}); ok {
		for _, s := range arr {
			if str, ok := s.(string); ok {
				suffix = append(suffix, str)
			}
		}
	}

	weight := calculateWeight(mods, types, filter)
	result := make([]normalizedSelector, 0, len(selectorKinds))
	for _, sk := range selectorKinds {
		result = append(result, normalizedSelector{
			selector:           sk,
			modifiers:          mods,
			types:              types,
			filter:             filter,
			format:             formats,
			custom:             custom,
			leadingUnderscore:  leadingUnderscore,
			trailingUnderscore: trailingUnderscore,
			prefix:             prefix,
			suffix:             suffix,
			modifierWeight:     weight,
			formatNull:         formatNull,
			hasTypes:           hasTypes,
		})
	}
	return result
}

// selectorSupportsTypes returns true if the given individual selector supports the types option.
func selectorSupportsTypes(sk selectorKind) bool {
	const typeSupportedSelectors = selectorVariable | selectorParameter |
		selectorClassProperty | selectorObjectLiteralProperty | selectorTypeProperty |
		selectorParameterProperty | selectorClassicAccessor | selectorAutoAccessor
	return sk&typeSupportedSelectors != 0
}

func parseMatchRegex(val interface{}) *matchRegex {
	if val == nil {
		return nil
	}
	switch v := val.(type) {
	case string:
		re, err := esregexp.Compile(v, "u")
		if err != nil {
			return nil
		}
		return &matchRegex{regex: re, match: true}
	case map[string]interface{}:
		regexStr, _ := v["regex"].(string)
		matchVal := true
		if m, ok := v["match"].(bool); ok {
			matchVal = m
		}
		re, err := esregexp.Compile(regexStr, "u")
		if err != nil {
			return nil
		}
		return &matchRegex{regex: re, match: matchVal}
	}
	return nil
}

// calculateWeight mirrors the original ESLint rule's modifierWeight
// calculation. It is used only to break ties between selectors that target
// the exact same selector kind — selector-kind specificity itself is decided
// separately (see buildParsedNamingOptions' per-selector sort), never by this
// weight.
func calculateWeight(mods modifierKind, types typeModifierKind, filter *matchRegex) int {
	weight := 0

	// Raw bitmask value (not bitcount): higher-valued modifiers (e.g.,
	// unused=2048) take priority over lower-valued ones (e.g.,
	// destructured=256). Shift types past the modifier bit range so the two
	// don't collide (both modifierKind and typeModifierKind start at 1<<0).
	weight |= int(mods)
	weight |= int(types) << 17

	// Give selectors with a filter the highest priority among same-kind
	// selectors.
	if filter != nil {
		weight |= 1 << 30
	}
	return weight
}

// ---- Message helpers ----

func selectorTypeToMessageString(sk selectorKind) string {
	switch sk {
	case selectorVariable:
		return "Variable"
	case selectorFunction:
		return "Function"
	case selectorParameter:
		return "Parameter"
	case selectorClassProperty:
		return "Class Property"
	case selectorObjectLiteralProperty:
		return "Object Literal Property"
	case selectorTypeProperty:
		return "Type Property"
	case selectorParameterProperty:
		return "Parameter Property"
	case selectorEnumMember:
		return "Enum Member"
	case selectorClassMethod:
		return "Class Method"
	case selectorObjectLiteralMethod:
		return "Object Literal Method"
	case selectorTypeMethod:
		return "Type Method"
	case selectorClassicAccessor:
		return "Classic Accessor"
	case selectorAutoAccessor:
		return "Auto Accessor"
	case selectorClass:
		return "Class"
	case selectorInterface:
		return "Interface"
	case selectorTypeAlias:
		return "Type Alias"
	case selectorEnum:
		return "Enum"
	case selectorTypeParameter:
		return "Type Parameter"
	case selectorImport:
		return "Import"
	default:
		return "Identifier"
	}
}

func doesNotMatchFormatMessage(typeName, name string, formats []predefinedFormat) rule.RuleMessage {
	var fmtNames []string
	for _, f := range formats {
		fmtNames = append(fmtNames, formatName(f))
	}
	return rule.RuleMessage{
		Id:          "doesNotMatchFormat",
		Description: fmt.Sprintf("%s name `%s` must match one of the following formats: %s", typeName, name, strings.Join(fmtNames, ", ")),
	}
}

func doesNotMatchFormatTrimmedMessage(typeName, name, processedName string, formats []predefinedFormat) rule.RuleMessage {
	var fmtNames []string
	for _, f := range formats {
		fmtNames = append(fmtNames, formatName(f))
	}
	return rule.RuleMessage{
		Id:          "doesNotMatchFormatTrimmed",
		Description: fmt.Sprintf("%s name `%s` trimmed as `%s` must match one of the following formats: %s", typeName, name, processedName, strings.Join(fmtNames, ", ")),
	}
}

func missingAffixMessage(typeName, name, position string, affixes []string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "missingAffix",
		Description: fmt.Sprintf("%s name `%s` must have one of the following %ses: %s", typeName, name, position, strings.Join(affixes, ", ")),
	}
}

func satisfyCustomMessage(typeName, name string, regexMatch bool, regex string) rule.RuleMessage {
	matchStr := "match"
	if !regexMatch {
		matchStr = "not match"
	}
	return rule.RuleMessage{
		Id:          "satisfyCustom",
		Description: fmt.Sprintf("%s name `%s` must %s the RegExp: /%s/u", typeName, name, matchStr, regex),
	}
}

func unexpectedUnderscoreMessage(typeName, name, position string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedUnderscore",
		Description: fmt.Sprintf("%s name `%s` must not have a %s underscore.", typeName, name, position),
	}
}

func missingUnderscoreMessage(typeName, name string, count int, position string) rule.RuleMessage {
	countWord := "one"
	if count == 2 {
		countWord = "two"
	}
	return rule.RuleMessage{
		Id:          "missingUnderscore",
		Description: fmt.Sprintf("%s name `%s` must have %s %s underscore(s).", typeName, name, countWord, position),
	}
}

// ---- Validation logic ----

type validationResult struct {
	valid   bool
	message *rule.RuleMessage
}

func validate(name string, sel *normalizedSelector, requiresQuotes bool, idSelector selectorKind) validationResult {
	// Filter is checked in validateIdentifier as part of selector matching,
	// not here, so that non-matching filters cause the selector to be skipped
	// (allowing the next selector in specificity order to match).

	processedName := name

	// 3. Validate leading underscore
	if sel.leadingUnderscore != underscoreNone {
		var result validationResult
		processedName, result = validateUnderscore(true, processedName, idSelector, name, sel.leadingUnderscore)
		if !result.valid {
			return result
		}
	}

	// 4. Validate trailing underscore
	if sel.trailingUnderscore != underscoreNone {
		var result validationResult
		processedName, result = validateUnderscore(false, processedName, idSelector, name, sel.trailingUnderscore)
		if !result.valid {
			return result
		}
	}

	// 5. Validate prefix
	if len(sel.prefix) > 0 {
		found := false
		for _, p := range sel.prefix {
			if strings.HasPrefix(processedName, p) {
				processedName = processedName[len(p):]
				found = true
				break
			}
		}
		if !found {
			msg := missingAffixMessage(selectorTypeToMessageString(idSelector), name, "prefix", sel.prefix)
			return validationResult{valid: false, message: &msg}
		}
	}

	// 6. Validate suffix
	if len(sel.suffix) > 0 {
		found := false
		for _, s := range sel.suffix {
			if strings.HasSuffix(processedName, s) {
				processedName = processedName[:len(processedName)-len(s)]
				found = true
				break
			}
		}
		if !found {
			msg := missingAffixMessage(selectorTypeToMessageString(idSelector), name, "suffix", sel.suffix)
			return validationResult{valid: false, message: &msg}
		}
	}

	// 7. Validate custom regex (against processed name, after stripping underscores and affixes)
	if sel.custom != nil {
		matches, err := sel.custom.regex.TestOrError(processedName)
		if err == nil && sel.custom.match != matches {
			msg := satisfyCustomMessage(selectorTypeToMessageString(idSelector), name, sel.custom.match, sel.custom.regex.Source())
			return validationResult{valid: false, message: &msg}
		}
	}

	// 8. Validate format
	if sel.formatNull {
		return validationResult{valid: true}
	}

	if len(sel.format) == 0 {
		return validationResult{valid: true}
	}

	// If the identifier doesn't require quoting, check format normally.
	// If it does require quoting, skip format checks (name can never match any predefined format)
	// and fall through to report an error.
	if !requiresQuotes {
		for _, f := range sel.format {
			if checkFormat(processedName, f) {
				return validationResult{valid: true}
			}
		}
	}

	// Format check failed
	typeName := selectorTypeToMessageString(idSelector)
	if processedName != name {
		msg := doesNotMatchFormatTrimmedMessage(typeName, name, processedName, sel.format)
		return validationResult{valid: false, message: &msg}
	}
	msg := doesNotMatchFormatMessage(typeName, name, sel.format)
	return validationResult{valid: false, message: &msg}
}

func validateUnderscore(isLeading bool, processedName string, idSelector selectorKind, originalName string, option underscoreOption) (string, validationResult) {
	position := "trailing"
	if isLeading {
		position = "leading"
	}

	switch option {
	case underscoreForbid:
		if isLeading {
			if len(processedName) > 0 && processedName[0] == '_' {
				msg := unexpectedUnderscoreMessage(selectorTypeToMessageString(idSelector), originalName, position)
				return processedName, validationResult{valid: false, message: &msg}
			}
		} else {
			if len(processedName) > 0 && processedName[len(processedName)-1] == '_' {
				msg := unexpectedUnderscoreMessage(selectorTypeToMessageString(idSelector), originalName, position)
				return processedName, validationResult{valid: false, message: &msg}
			}
		}
	case underscoreRequire:
		if isLeading {
			if len(processedName) == 0 || processedName[0] != '_' {
				msg := missingUnderscoreMessage(selectorTypeToMessageString(idSelector), originalName, 1, position)
				return processedName, validationResult{valid: false, message: &msg}
			}
			processedName = processedName[1:]
		} else {
			if len(processedName) == 0 || processedName[len(processedName)-1] != '_' {
				msg := missingUnderscoreMessage(selectorTypeToMessageString(idSelector), originalName, 1, position)
				return processedName, validationResult{valid: false, message: &msg}
			}
			processedName = processedName[:len(processedName)-1]
		}
	case underscoreRequireDouble:
		if isLeading {
			if !strings.HasPrefix(processedName, "__") {
				msg := missingUnderscoreMessage(selectorTypeToMessageString(idSelector), originalName, 2, position)
				return processedName, validationResult{valid: false, message: &msg}
			}
			processedName = processedName[2:]
		} else {
			if !strings.HasSuffix(processedName, "__") {
				msg := missingUnderscoreMessage(selectorTypeToMessageString(idSelector), originalName, 2, position)
				return processedName, validationResult{valid: false, message: &msg}
			}
			processedName = processedName[:len(processedName)-2]
		}
	case underscoreAllow:
		// Strip single underscore if present
		if isLeading {
			if len(processedName) > 0 && processedName[0] == '_' {
				processedName = processedName[1:]
			}
		} else {
			if len(processedName) > 0 && processedName[len(processedName)-1] == '_' {
				processedName = processedName[:len(processedName)-1]
			}
		}
	case underscoreAllowDouble:
		// Strip double underscore if present
		if isLeading {
			if strings.HasPrefix(processedName, "__") {
				processedName = processedName[2:]
			} else if len(processedName) > 0 && processedName[0] == '_' {
				processedName = processedName[1:]
			}
		} else {
			if strings.HasSuffix(processedName, "__") {
				processedName = processedName[:len(processedName)-2]
			} else if len(processedName) > 0 && processedName[len(processedName)-1] == '_' {
				processedName = processedName[:len(processedName)-1]
			}
		}
	case underscoreAllowSingleOrDouble:
		// Strip up to two underscores if present
		if isLeading {
			if strings.HasPrefix(processedName, "__") {
				processedName = processedName[2:]
			} else if len(processedName) > 0 && processedName[0] == '_' {
				processedName = processedName[1:]
			}
		} else {
			if strings.HasSuffix(processedName, "__") {
				processedName = processedName[:len(processedName)-2]
			} else if len(processedName) > 0 && processedName[len(processedName)-1] == '_' {
				processedName = processedName[:len(processedName)-1]
			}
		}
	}

	return processedName, validationResult{valid: true}
}

// ---- Type checking helpers ----

// unmatchableIntrinsicTypeFlags are non-union intrinsic types that can never
// satisfy any of the five naming-convention `types` modifiers (`boolean`,
// `string`, `number`, `function`, `array`) under either strictNullChecks mode.
const unmatchableIntrinsicTypeFlags = checker.TypeFlagsAny |
	checker.TypeFlagsUnknown |
	checker.TypeFlagsNull |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoid |
	checker.TypeFlagsNever

// checkTypeMatchCached evaluates a selector's `types` mask against an
// identifier's already-resolved non-nullable type, caching each category's
// check result in (resolvedTypes, matchedTypes) across multiple selectors for
// the same identifier.
func checkTypeMatchCached(
	ch *checker.Checker,
	nonNullable *checker.Type,
	types typeModifierKind,
	resolvedTypes *typeModifierKind,
	matchedTypes *typeModifierKind,
) bool {
	if types&*matchedTypes != 0 {
		return true
	}
	if types&primitiveTypeModMask != 0 && *resolvedTypes&primitiveTypeModMask == 0 {
		*matchedTypes |= resolvePrimitiveTypeModifier(ch, nonNullable)
		*resolvedTypes |= primitiveTypeModMask
		if types&*matchedTypes != 0 {
			return true
		}
	}
	if types&typeModFunction != 0 && *resolvedTypes&typeModFunction == 0 {
		*resolvedTypes |= typeModFunction
		if isFunctionType(ch, nonNullable) {
			*matchedTypes |= typeModFunction
			return true
		}
	}
	if types&typeModArray != 0 && *resolvedTypes&typeModArray == 0 {
		*resolvedTypes |= typeModArray
		if isArrayType(ch, nonNullable) {
			*matchedTypes |= typeModArray
			return true
		}
	}
	return false
}

const primitiveTypeModMask = typeModBoolean | typeModString | typeModNumber

const primitiveTypeCandidateFlags = checker.TypeFlagsBooleanLike |
	checker.TypeFlagsString |
	checker.TypeFlagsStringLiteral |
	checker.TypeFlagsTemplateLiteral |
	checker.TypeFlagsStringMapping |
	checker.TypeFlagsNumber |
	checker.TypeFlagsNumberLiteral |
	checker.TypeFlagsSubstitution |
	checker.TypeFlagsUnion

const definitelyNonNullableStrictFlags = checker.TypeFlagsString |
	checker.TypeFlagsStringLiteral |
	checker.TypeFlagsNumber |
	checker.TypeFlagsNumberLiteral |
	checker.TypeFlagsBigInt |
	checker.TypeFlagsBigIntLiteral |
	checker.TypeFlagsBoolean |
	checker.TypeFlagsBooleanLiteral |
	checker.TypeFlagsESSymbol |
	checker.TypeFlagsUniqueESSymbol |
	checker.TypeFlagsEnum |
	checker.TypeFlagsEnumLiteral |
	checker.TypeFlagsObject |
	checker.TypeFlagsNonPrimitive

// nonNullableType returns ch.GetNonNullableType(t), skipping the checker's
// TypeFacts walk (which resolves object members to test empty/function facts)
// when t or all union constituents are provably non-nullable.
func nonNullableType(ch *checker.Checker, t *checker.Type) *checker.Type {
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		if flags&checker.TypeFlagsBoolean != 0 {
			return t
		}
		for _, part := range t.Types() {
			if checker.Type_flags(part)&definitelyNonNullableStrictFlags == 0 {
				return ch.GetNonNullableType(t)
			}
		}
		return t
	}
	if flags&definitelyNonNullableStrictFlags != 0 {
		return t
	}
	return ch.GetNonNullableType(t)
}

// resolvePrimitiveTypeModifier maps a non-nullable type to the primitive
// typeModifierKind (boolean, string, or number) matching upstream's:
//
//	checker.typeToString(checker.getWidenedType(checker.getBaseTypeOfLiteralType(type)))
//
// In TypeScript's type printer, a type formats as "boolean", "string", or
// "number" iff after reduction it carries the corresponding intrinsic flag
// (and no alias for boolean, which getBaseTypeOfLiteralType strips), except
// for non-NoInfer substitution types which unwrap to their base type during
// printing. Checking the flags directly matches upstream semantics while
// avoiding TypeToString allocations on non-primitives.
func resolvePrimitiveTypeModifier(ch *checker.Checker, t *checker.Type) typeModifierKind {
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsEnumLike != 0 || flags&primitiveTypeCandidateFlags == 0 {
		return 0
	}
	if flags&checker.TypeFlagsBoolean != 0 {
		return typeModBoolean
	}
	if flags&checker.TypeFlagsUnion == 0 {
		switch {
		case flags&checker.TypeFlagsSubstitution != 0:
			return primitiveModifierFromTypeString(ch, ch.GetWidenedType(ch.GetBaseTypeOfLiteralType(t)))
		case flags&checker.TypeFlagsStringLike != 0:
			return typeModString
		case flags&(checker.TypeFlagsNumber|checker.TypeFlagsNumberLiteral) != 0:
			return typeModNumber
		case flags&checker.TypeFlagsBooleanLiteral != 0:
			return typeModBoolean
		}
		return 0
	}

	widened := ch.GetReducedType(ch.GetWidenedType(ch.GetBaseTypeOfLiteralType(t)))
	if widened == nil {
		return 0
	}
	switch wFlags := checker.Type_flags(widened); {
	case wFlags&checker.TypeFlagsSubstitution != 0:
		return primitiveModifierFromTypeString(ch, widened)
	case wFlags&checker.TypeFlagsBoolean != 0:
		return typeModBoolean
	case wFlags&checker.TypeFlagsString != 0:
		return typeModString
	case wFlags&checker.TypeFlagsNumber != 0:
		return typeModNumber
	default:
		return 0
	}
}

func primitiveModifierFromTypeString(ch *checker.Checker, t *checker.Type) typeModifierKind {
	if t == nil {
		return 0
	}
	switch ch.TypeToString(t) {
	case "boolean":
		return typeModBoolean
	case "string":
		return typeModString
	case "number":
		return typeModNumber
	default:
		return 0
	}
}

func isFunctionType(ch *checker.Checker, t *checker.Type) bool {
	if utils.IsUnionType(t) {
		for _, part := range t.Types() {
			if len(utils.GetCallSignatures(ch, part)) == 0 {
				return false
			}
		}
		return true
	}
	return len(utils.GetCallSignatures(ch, t)) > 0
}

func isArrayType(ch *checker.Checker, t *checker.Type) bool {
	if utils.IsUnionType(t) {
		for _, part := range t.Types() {
			if !checker.Checker_isArrayOrTupleType(ch, part) {
				return false
			}
		}
		return true
	}
	return checker.Checker_isArrayOrTupleType(ch, t)
}

// ---- Modifier detection helpers ----

func getModifiers(
	ctx *rule.RuleContext,
	node *ast.Node,
	nameNode *ast.Node,
	sel selectorKind,
	name string,
	reExports *reExportIndex,
	destructured bool,
	refInfo *referencedInfo,
	needed modifierKind,
) modifierKind {
	var mods modifierKind

	const flagModifiers = modifierPublic | modifierProtected | modifierPrivate |
		modifierStatic | modifierReadonly | modifierAbstract | modifierAsync |
		modifierOverride | modifierExported
	var flags ast.ModifierFlags
	if needed&flagModifiers != 0 {
		if sel == selectorVariable {
			// For variable declarations, `export` lives on the enclosing
			// VariableStatement (`async` lives on the initializer below).
			if needed&modifierExported != 0 {
				flags = ast.GetCombinedModifierFlags(node)
			}
		} else {
			flags = node.ModifierFlags()
		}
	}

	// Access modifiers
	if needed&modifierPublic != 0 && flags&ast.ModifierFlagsPublic != 0 {
		mods |= modifierPublic
	}
	if needed&modifierProtected != 0 && flags&ast.ModifierFlagsProtected != 0 {
		mods |= modifierProtected
	}
	if needed&modifierPrivate != 0 && flags&ast.ModifierFlagsPrivate != 0 {
		mods |= modifierPrivate
	}

	// Other modifiers
	if needed&modifierStatic != 0 && flags&ast.ModifierFlagsStatic != 0 {
		mods |= modifierStatic
	}
	if needed&modifierReadonly != 0 && flags&ast.ModifierFlagsReadonly != 0 {
		mods |= modifierReadonly
	}
	if needed&modifierAbstract != 0 && flags&ast.ModifierFlagsAbstract != 0 {
		mods |= modifierAbstract
	}
	if needed&modifierAsync != 0 && flags&ast.ModifierFlagsAsync != 0 {
		mods |= modifierAsync
	}

	// Detect async modifier from function expression/arrow function initializer.
	// For `AsyncBar = async () => {}` (class property or object literal property)
	// and `const asyncFoo = async () => {}` (variable), the async flag is on
	// the initializer, not on the declaration itself.
	if needed&modifierAsync != 0 && mods&modifierAsync == 0 {
		switch node.Kind {
		case ast.KindPropertyDeclaration:
			if init := node.AsPropertyDeclaration().Initializer; init != nil {
				if ast.IsArrowFunction(init) || ast.IsFunctionExpression(init) {
					if init.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
						mods |= modifierAsync
					}
				}
			}
		case ast.KindPropertyAssignment:
			if init := node.AsPropertyAssignment().Initializer; init != nil {
				if ast.IsArrowFunction(init) || ast.IsFunctionExpression(init) {
					if init.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
						mods |= modifierAsync
					}
				}
			}
		case ast.KindVariableDeclaration:
			if init := node.AsVariableDeclaration().Initializer; init != nil {
				if ast.IsArrowFunction(init) || ast.IsFunctionExpression(init) {
					if init.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
						mods |= modifierAsync
					}
				}
			}
		}
	}

	if needed&modifierOverride != 0 && flags&ast.ModifierFlagsOverride != 0 {
		mods |= modifierOverride
	}
	// Accessor keyword check is handled by the selector system, not as a modifier

	// Hash private (ECMAScript private)
	if needed&modifierHashPrivate != 0 && nameNode != nil && nameNode.Kind == ast.KindPrivateIdentifier {
		mods |= modifierHashPrivate
	}

	// Default accessibility: members (other than enumMember, which only carries
	// requiresQuotes in upstream) default to public when no explicit access
	// modifier or `#private` identifier is present.
	if needed&modifierPublic != 0 && sel&(selectorMemberLike&^selectorEnumMember) != 0 &&
		flags&(ast.ModifierFlagsPublic|ast.ModifierFlagsProtected|ast.ModifierFlagsPrivate) == 0 &&
		(nameNode == nil || nameNode.Kind != ast.KindPrivateIdentifier) {
		mods |= modifierPublic
	}

	// Export check: direct export (`export ...` / `export default (...)`), or
	// local re-export (`export { name }` / `export default name`) resolved via
	// the file's ESLint lexical scope tree.
	if needed&modifierExported != 0 && (flags&ast.ModifierFlagsExport != 0 ||
		isDirectDefaultExport(node) ||
		reExports.isReExported(ctx, node, sel, name)) {
		mods |= modifierExported
	}

	// Global check
	if needed&modifierGlobal != 0 && isGlobalScope(node, sel) {
		mods |= modifierGlobal
	}

	// Destructured check (per-identifier, set during extraction)
	if needed&modifierDestructured != 0 && destructured {
		mods |= modifierDestructured
	}

	// Unused check - only scope-participating declarations (not members or
	// imports) can be unused.
	// - FunctionExpression's internal name lives in FunctionExpressionNameScope,
	//   which upstream's collectUnusedVariables skips (never `unused`).
	// - ClassExpression resolves `unused` independently of `exported` by walking
	//   outward from its enclosing lexical scope, matching upstream's
	//   `isUnused(id.name, getScope(node).upper)`.
	// - All other declarations are never `unused` when exported; otherwise check
	//   references to the declaration's own identifier symbol.
	if needed&modifierUnused != 0 && sel&selectorUnusedSupported != 0 {
		switch node.Kind {
		case ast.KindFunctionExpression:
			// Upstream skips FunctionExpressionNameScope when collecting unused variables.
		case ast.KindClassExpression:
			if isClassExpressionOuterUnused(ctx, node, name, reExports, refInfo) {
				mods |= modifierUnused
			}
		default:
			if mods&modifierExported == 0 && isUnusedByNameNode(ctx, nameNode, refInfo) {
				mods |= modifierUnused
			}
		}
	}

	// Const check for variables only (upstream never attaches `const` to enums;
	// uses tsgo's IsVarConst so `await using` does not match NodeFlagsConst).
	if needed&modifierConst != 0 && sel&selectorVariable != 0 {
		if ast.IsVariableDeclaration(node) && ast.IsVarConst(node) {
			mods |= modifierConst
		}
	}

	// requiresQuotes check for members
	if needed&modifierRequiresQuotes != 0 && sel&quotingSelectors != 0 {
		if requiresQuoting(nameNode) {
			mods |= modifierRequiresQuotes
		}
	}

	// Import modifier detection (default vs named vs namespace)
	if sel&selectorImport != 0 && needed&(modifierDefault|modifierNamespace) != 0 {
		switch node.Kind {
		case ast.KindImportClause:
			// `import Foo from ...` is a default import
			if needed&modifierDefault != 0 {
				mods |= modifierDefault
			}
		case ast.KindNamespaceImport:
			// `import * as Foo from ...` is a namespace import
			if needed&modifierNamespace != 0 {
				mods |= modifierNamespace
			}
		case ast.KindImportSpecifier:
			// `import { default as Foo } from ...` is also a default import
			importSpec := node.AsImportSpecifier()
			if needed&modifierDefault != 0 && importSpec.PropertyName != nil && importSpec.PropertyName.Kind == ast.KindIdentifier {
				if importSpec.PropertyName.AsIdentifier().Text == "default" {
					mods |= modifierDefault
				}
			}
		}
	}

	return mods
}

// isDirectDefaultExport reports whether an expression declaration such as
// `export default (class widget {})` or `export default (function fn() {})`
// (including JS JSDoc cast wrappers) is directly wrapped by an ES `export
// default` assignment.
func isDirectDefaultExport(node *ast.Node) bool {
	if node == nil || (node.Kind != ast.KindClassExpression && node.Kind != ast.KindFunctionExpression) {
		return false
	}
	p := utils.ESTreeParent(node)
	if p == nil || p.Kind != ast.KindExportAssignment {
		return false
	}
	ea := p.AsExportAssignment()
	return ea != nil && !ea.IsExportEquals
}

// isGlobalScope reports whether node's lexical scope in @typescript-eslint/scope-manager
// is `global` or `module`. Upstream only attaches the `global` modifier to `variable`
// (`isGlobal(getScope(node))`) and `function` (`isGlobal(getScope(node).upper)`).
func isGlobalScope(node *ast.Node, sel selectorKind) bool {
	if node == nil {
		return false
	}

	var cur *ast.Node
	switch sel {
	case selectorVariable:
		if !ast.IsVariableDeclaration(node) {
			return false
		}
		cur = node.Parent
	case selectorFunction:
		// Named FunctionExpressions always nest a FunctionExpressionNameScope
		// between the enclosing scope and FunctionScope, so upstream's
		// `isGlobal(getScope(node).upper)` is always false for them.
		if node.Kind != ast.KindFunctionDeclaration {
			return false
		}
		cur = node.Parent
	default:
		return false
	}

	for cur != nil {
		switch cur.Kind {
		case ast.KindSourceFile:
			return true
		case ast.KindVariableDeclarationList,
			ast.KindVariableStatement,
			ast.KindIfStatement,
			ast.KindWhileStatement,
			ast.KindDoStatement,
			ast.KindLabeledStatement:
			cur = cur.Parent
		case ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement:
			// Upstream Referencer only nests a ForScope when the loop initializer
			// is a block-scoped VariableDeclaration (let/const/using/await using).
			init := cur.Initializer()
			if init != nil && init.Kind == ast.KindVariableDeclarationList && !utils.IsVarKeyword(init) {
				return false
			}
			cur = cur.Parent
		default:
			return false
		}
	}

	return false
}

type referencedInfo struct {
	symbols        map[*ast.Symbol]bool
	shorthandNames map[string]bool // names used in shorthand property assignments
}

func getReferencedInfo(ctx *rule.RuleContext) *referencedInfo {
	if ctx.Refs != nil {
		return nil
	}
	return collectReferencedSymbols(ctx)
}

// collectReferencedSymbols walks the source file and collects all symbols that are referenced
// (i.e., used in a non-declaration context). This is used to detect the "unused" modifier.
//
// The symbol set is only ever queried for symbols of declaration names in this file,
// and any reference resolving to such a symbol is an identifier with the same text as
// the declared name. So the walk first gathers all declaration-name texts in one
// pure-syntax pass, then consults the checker only for identifiers matching one of
// them — GetSymbolAtLocation is expensive (property accesses trigger lazy type
// checking; failed resolutions trigger spelling suggestions).
func collectReferencedSymbols(ctx *rule.RuleContext) *referencedInfo {
	if ctx.TypeChecker == nil {
		return nil
	}

	declNames := make(map[string]bool)
	var collectDeclNames func(node *ast.Node)
	collectDeclNames = func(node *ast.Node) {
		if node == nil {
			return
		}
		if node.Kind == ast.KindIdentifier && node.Parent != nil &&
			ast.GetNameOfDeclaration(node.Parent) == node {
			declNames[node.AsIdentifier().Text] = true
		}
		node.ForEachChild(func(child *ast.Node) bool {
			collectDeclNames(child)
			return false
		})
	}
	collectDeclNames(&ctx.SourceFile.Node)

	info := &referencedInfo{
		symbols:        make(map[*ast.Symbol]bool),
		shorthandNames: make(map[string]bool),
	}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if node == nil {
			return
		}

		if node.Kind == ast.KindIdentifier {
			parent := node.Parent
			isDeclarationName := parent != nil && ast.GetNameOfDeclaration(parent) == node
			if !isDeclarationName && declNames[node.AsIdentifier().Text] {
				sym := ctx.TypeChecker.GetSymbolAtLocation(node)
				if sym != nil {
					info.symbols[sym] = true
				}
			}
		}
		// ShorthandPropertyAssignment `{ foo }` references the variable `foo`,
		// but GetSymbolAtLocation returns the property symbol, not the variable
		// symbol. Track names so isUnused can check by name as fallback.
		if node.Kind == ast.KindShorthandPropertyAssignment {
			nameNode := ast.GetNameOfDeclaration(node)
			if nameNode != nil && nameNode.Kind == ast.KindIdentifier {
				info.shorthandNames[nameNode.AsIdentifier().Text] = true
			}
		}

		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}

	walk(&ctx.SourceFile.Node)
	return info
}

// isUnusedByNameNode checks if a specific identifier node is unused by looking up
// its symbol directly, rather than going through the declaration node.
// This correctly handles individual bindings in destructuring patterns.
func isUnusedByNameNode(ctx *rule.RuleContext, nameNode *ast.Node, refInfo *referencedInfo) bool {
	if nameNode == nil {
		return false
	}
	if ctx.Refs != nil {
		symbol := utils.BindingNameSymbol(nameNode)
		return symbol != nil && len(ctx.Refs.References(symbol)) == 0
	}
	if refInfo == nil || ctx.TypeChecker == nil {
		return false
	}

	symbol := ctx.TypeChecker.GetSymbolAtLocation(nameNode)
	if symbol == nil {
		return false
	}

	if refInfo.symbols[symbol] {
		return false
	}

	// Shorthand property fallback: `{ foo }` references variable `foo` but
	// GetSymbolAtLocation on the shorthand returns the property symbol.
	// Check by name to catch this case.
	if nameNode.Kind == ast.KindIdentifier && refInfo.shorthandNames[nameNode.AsIdentifier().Text] {
		return false
	}

	return true
}

func requiresQuoting(nameNode *ast.Node) bool {
	if nameNode == nil {
		return false
	}

	if nameNode.Kind == ast.KindComputedPropertyName {
		return true
	}

	if nameNode.Kind == ast.KindStringLiteral {
		// Only requires quoting if the string value is not a valid JS identifier
		text := nameNode.AsStringLiteral().Text
		return !scanner.IsValidIdentifier(text)
	}

	if nameNode.Kind == ast.KindNumericLiteral {
		// Numeric literals are never valid identifiers
		return true
	}

	return false
}

// ---- Name extraction helper ----

// getNameFromNode extracts the name string from a statically-named member
// key node. Returns ("", false) for computed property names, matching the
// original ESLint rule which skips all computed members via [computed = false].
func getNameFromNode(nameNode *ast.Node) (string, bool) {
	switch nameNode.Kind {
	case ast.KindIdentifier:
		return nameNode.AsIdentifier().Text, true
	case ast.KindComputedPropertyName:
		// The original ESLint rule uses [computed = false] selectors to skip
		// all computed members — even string literal computed names like ["foo"].
		return "", false
	case ast.KindStringLiteral:
		return nameNode.AsStringLiteral().Text, true
	case ast.KindNumericLiteral:
		return nameNode.Text(), true
	case ast.KindPrivateIdentifier:
		// Strip the '#' prefix from private identifiers
		return strings.TrimPrefix(nameNode.Text(), "#"), true
	default:
		return "", false
	}
}

// ---- Identifier extraction from different node types ----

type identifierInfo struct {
	name         string
	node         *ast.Node // the name node for reporting
	declNode     *ast.Node // the declaration node for modifier detection
	selector     selectorKind
	destructured bool // whether this identifier comes from a destructured binding (without rename)
}

func getIdentifierFromNode(node *ast.Node, result []identifierInfo) []identifierInfo {
	switch node.Kind {
	case ast.KindVariableStatement:
		return getIdentifiersFromVariableStatement(node, result)
	case ast.KindForOfStatement, ast.KindForInStatement, ast.KindForStatement:
		return getIdentifiersFromForLoopInitializer(node, result)
	case ast.KindFunctionDeclaration:
		return getIdentifiersFromFunctionDeclaration(node, result)
	case ast.KindFunctionExpression:
		return getIdentifiersFromFunctionExpression(node, result)
	case ast.KindParameter:
		return getIdentifiersFromParameter(node, result)
	case ast.KindClassDeclaration:
		return getIdentifiersFromClassDeclaration(node, result)
	case ast.KindClassExpression:
		return getIdentifiersFromClassExpression(node, result)
	case ast.KindInterfaceDeclaration:
		return getIdentifiersFromInterfaceDeclaration(node, result)
	case ast.KindTypeAliasDeclaration:
		return getIdentifiersFromTypeAliasDeclaration(node, result)
	case ast.KindEnumDeclaration:
		return getIdentifiersFromEnumDeclaration(node, result)
	case ast.KindEnumMember:
		return getIdentifiersFromEnumMember(node, result)
	case ast.KindTypeParameter:
		return getIdentifiersFromTypeParameter(node, result)
	case ast.KindPropertyDeclaration:
		return getIdentifiersFromPropertyDeclaration(node, result)
	case ast.KindMethodDeclaration:
		return getIdentifiersFromMethodDeclaration(node, result)
	case ast.KindGetAccessor, ast.KindSetAccessor:
		return getIdentifiersFromAccessorDeclaration(node, result)
	case ast.KindPropertySignature:
		return getIdentifiersFromPropertySignature(node, result)
	case ast.KindMethodSignature:
		return getIdentifiersFromMethodSignature(node, result)
	case ast.KindPropertyAssignment:
		return getIdentifiersFromPropertyAssignment(node, result)
	case ast.KindShorthandPropertyAssignment:
		return getIdentifiersFromShorthandPropertyAssignment(node, result)
	case ast.KindImportClause:
		return getIdentifiersFromImportClause(node, result)
	case ast.KindImportSpecifier:
		return getIdentifiersFromImportSpecifier(node, result)
	case ast.KindNamespaceImport:
		return getIdentifiersFromNamespaceImport(node, result)
	default:
		return result
	}
}

func getIdentifiersFromVariableStatement(node *ast.Node, result []identifierInfo) []identifierInfo {
	varStmt := node.AsVariableStatement()
	if varStmt == nil {
		return result
	}
	return getIdentifiersFromVariableDeclarationList(varStmt.DeclarationList, result)
}

// getIdentifiersFromForLoopInitializer extracts variable identifiers from
// for-of, for-in, and for statement initializers (e.g., `for (const x of arr)`).
// These are VariableDeclarationLists that are NOT inside a VariableStatement.
func getIdentifiersFromForLoopInitializer(node *ast.Node, result []identifierInfo) []identifierInfo {
	return getIdentifiersFromVariableDeclarationList(node.Initializer(), result)
}

func getIdentifiersFromVariableDeclarationList(declListNode *ast.Node, result []identifierInfo) []identifierInfo {
	if declListNode == nil || declListNode.Kind != ast.KindVariableDeclarationList {
		return result
	}
	declList := declListNode.AsVariableDeclarationList()
	if declList == nil || declList.Declarations == nil {
		return result
	}

	for _, decl := range declList.Declarations.Nodes {
		if decl == nil {
			continue
		}
		nameNode := decl.Name()
		if nameNode == nil {
			continue
		}

		switch nameNode.Kind {
		case ast.KindIdentifier:
			result = append(result, identifierInfo{
				name:     nameNode.AsIdentifier().Text,
				node:     nameNode,
				declNode: decl,
				selector: selectorVariable,
			})
		case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
			start := len(result)
			result = getIdentifiersFromBindingPattern(nameNode, result)
			for i := start; i < len(result); i++ {
				result[i].declNode = decl
			}
		}
	}
	return result
}

func getIdentifiersFromBindingPattern(pattern *ast.Node, result []identifierInfo) []identifierInfo {
	elements := ast.GetElementsOfBindingOrAssignmentPattern(pattern)
	for _, elem := range elements {
		if elem.Kind == ast.KindBindingElement {
			nameNode := elem.Name()
			if nameNode == nil {
				continue
			}
			// A binding element is "destructured" only if it's a non-rest shorthand
			// property in an OBJECT pattern, matching upstream `isDestructured`.
			// e.g., `{ foo }` and `{ foo = 1 }` → destructured;
			// `{ bar: foo }`, `{ ...rest }`, `[foo]` → NOT.
			bindingElem := elem.AsBindingElement()
			isDestructuredBinding := pattern.Kind == ast.KindObjectBindingPattern &&
				bindingElem.PropertyName == nil &&
				bindingElem.DotDotDotToken == nil
			switch nameNode.Kind {
			case ast.KindIdentifier:
				result = append(result, identifierInfo{
					name:         nameNode.AsIdentifier().Text,
					node:         nameNode,
					selector:     selectorVariable,
					destructured: isDestructuredBinding,
				})
			case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
				result = getIdentifiersFromBindingPattern(nameNode, result)
			}
		}
	}

	return result
}

func getIdentifiersFromFunctionDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorFunction,
	})
}

func getIdentifiersFromFunctionExpression(node *ast.Node, result []identifierInfo) []identifierInfo {
	// Only named function expressions have a name to check.
	// Use the function expression's own Name() rather than GetNameOfDeclaration(),
	// because GetNameOfDeclaration() for anonymous function expressions returns the
	// parent assignment target (e.g., the variable name), which would cause duplicates
	// with the VariableStatement/PropertyAssignment handlers.
	nameNode := node.AsFunctionExpression().Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		declNode: node, // Use the FunctionExpression for modifier detection (async, etc.)
		selector: selectorFunction,
	})
}

func getIdentifiersFromParameter(node *ast.Node, result []identifierInfo) []identifierInfo {
	// Parameters of type-only signatures (function types, call/construct/method
	// signatures, index signatures, ...) create no binding, so real
	// @typescript-eslint/naming-convention never validates their names. Only
	// parameters of an actual function-like declaration/expression are checked.
	if !ast.IsFunctionLikeDeclaration(node.Parent) {
		return result
	}

	// Check if this is a parameter property (constructor parameter with access modifier, readonly, or override)
	isParamProp := ast.IsParameterPropertyDeclaration(node, node.Parent)

	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	sel := selectorParameter
	if isParamProp {
		sel = selectorParameterProperty
	}

	switch nameNode.Kind {
	case ast.KindIdentifier:
		return append(result, identifierInfo{
			name:     nameNode.AsIdentifier().Text,
			node:     nameNode,
			selector: sel,
		})
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		start := len(result)
		result = getIdentifiersFromBindingPattern(nameNode, result)
		for i := start; i < len(result); i++ {
			result[i].selector = sel
		}
		return result
	}
	return result
}

func getIdentifiersFromClassDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorClass,
	})
}

func getIdentifiersFromClassExpression(node *ast.Node, result []identifierInfo) []identifierInfo {
	// Only named class expressions have a name to check.
	// Use the class expression's own Name() rather than GetNameOfDeclaration(),
	// because GetNameOfDeclaration() for anonymous class expressions returns the
	// parent assignment target (e.g., the variable name), which would incorrectly
	// apply the `class` selector to variable-inferred names such as
	// `const clz = class extends Base {}` (real @typescript-eslint/naming-convention
	// never flags this — it only validates the class's own identifier, if any).
	nameNode := node.AsClassExpression().Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorClass,
	})
}

func getIdentifiersFromInterfaceDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorInterface,
	})
}

func getIdentifiersFromTypeAliasDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorTypeAlias,
	})
}

func getIdentifiersFromEnumDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorEnum,
	})
}

func getIdentifiersFromEnumMember(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: selectorEnumMember,
	})
}

func getIdentifiersFromTypeParameter(node *ast.Node, result []identifierInfo) []identifierInfo {
	// Only check type parameters inside declaration containers
	// (e.g., `function fn<T>`, `class C<T>`, `interface I<T>`, `type T<U>`).
	// Skip type parameters in mapped types (`{ [K in T]: V }`) and infer
	// types (`infer U`), matching the original ESLint rule's
	// `TSTypeParameterDeclaration > TSTypeParameter` selector.
	if node.Parent != nil && (node.Parent.Kind == ast.KindMappedType || node.Parent.Kind == ast.KindInferType) {
		return result
	}

	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorTypeParameter,
	})
}

func getIdentifiersFromPropertyDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	// Check if this is an accessor property
	if node.ModifierFlags()&ast.ModifierFlagsAccessor != 0 {
		return append(result, identifierInfo{
			name:     name,
			node:     nameNode,
			selector: selectorAutoAccessor,
		})
	}

	// Check if the property has a function value (making it a method-like property)
	propDecl := node.AsPropertyDeclaration()
	if propDecl.Initializer != nil {
		if ast.IsArrowFunction(propDecl.Initializer) || ast.IsFunctionExpression(propDecl.Initializer) {
			return append(result, identifierInfo{
				name:     name,
				node:     nameNode,
				selector: selectorClassMethod,
			})
		}
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: selectorClassProperty,
	})
}

func getIdentifiersFromMethodDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	// Determine if this is class method or object literal method
	parent := node.Parent
	sel := selectorClassMethod
	if parent != nil && parent.Kind == ast.KindObjectLiteralExpression {
		sel = selectorObjectLiteralMethod
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: sel,
	})
}

func getIdentifiersFromAccessorDeclaration(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: selectorClassicAccessor,
	})
}

func getIdentifiersFromPropertySignature(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	// Check if the property has a function type annotation (e.g., `method: () => void`)
	// If so, classify as typeMethod instead of typeProperty
	sel := selectorTypeProperty
	propSig := node.AsPropertySignatureDeclaration()
	if propSig.Type != nil && propSig.Type.Kind == ast.KindFunctionType {
		sel = selectorTypeMethod
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: sel,
	})
}

func getIdentifiersFromMethodSignature(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: selectorTypeMethod,
	})
}

func getIdentifiersFromPropertyAssignment(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil {
		return result
	}

	name, ok := getNameFromNode(nameNode)
	if !ok {
		return result
	}

	propAssignment := node.AsPropertyAssignment()
	if propAssignment.Initializer != nil {
		if ast.IsArrowFunction(propAssignment.Initializer) || ast.IsFunctionExpression(propAssignment.Initializer) {
			return append(result, identifierInfo{
				name:     name,
				node:     nameNode,
				selector: selectorObjectLiteralMethod,
			})
		}
	}

	return append(result, identifierInfo{
		name:     name,
		node:     nameNode,
		selector: selectorObjectLiteralProperty,
	})
}

func getIdentifiersFromShorthandPropertyAssignment(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}

	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorObjectLiteralProperty,
	})
}

func getIdentifiersFromImportClause(node *ast.Node, result []identifierInfo) []identifierInfo {
	// Default import: `import Foo from ...`
	importClause := node.AsImportClause()
	if importClause.Name() != nil && importClause.Name().Kind == ast.KindIdentifier {
		return append(result, identifierInfo{
			name:     importClause.Name().AsIdentifier().Text,
			node:     importClause.Name(),
			selector: selectorImport,
		})
	}
	return result
}

func getIdentifiersFromImportSpecifier(node *ast.Node, result []identifierInfo) []identifierInfo {
	importSpec := node.AsImportSpecifier()

	// The import selector only matches default and namespace imports, NOT named imports.
	// `import { default as foo }` is a default import (propertyName is "default").
	// `import { foo }` is a named import and should NOT be matched by the import selector.
	isDefaultImport := importSpec.PropertyName != nil &&
		importSpec.PropertyName.Kind == ast.KindIdentifier &&
		importSpec.PropertyName.AsIdentifier().Text == "default"
	if !isDefaultImport {
		return result
	}

	localName := importSpec.Name()
	if localName == nil || localName.Kind != ast.KindIdentifier {
		return result
	}

	return append(result, identifierInfo{
		name:     localName.AsIdentifier().Text,
		node:     localName,
		selector: selectorImport,
	})
}

func getIdentifiersFromNamespaceImport(node *ast.Node, result []identifierInfo) []identifierInfo {
	nameNode := node.AsNamespaceImport().Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return result
	}
	return append(result, identifierInfo{
		name:     nameNode.AsIdentifier().Text,
		node:     nameNode,
		selector: selectorImport,
	})
}

// ---- Re-export resolution ----

// reExportIndex lazily resolves local `export { ... }` / `export default <ident>`
// reference sites against the file's ESLint lexical scope tree so `modifierExported`
// matches upstream's `isExported` without scanning expressions in files that have
// no local re-exports.
type reExportIndex struct {
	refs  []*ast.Node
	names map[string]bool

	resolved bool
	mgr      *scope.Manager
	bindings map[*scope.Scope]map[string]bool
}

func collectReExports(sourceFile *ast.SourceFile) *reExportIndex {
	if sourceFile == nil || sourceFile.Statements == nil {
		return nil
	}
	var idx *reExportIndex
	collectReExportsFromStatements(sourceFile.Statements.Nodes, &idx)
	return idx
}

func collectReExportsFromStatements(stmts []*ast.Node, idx **reExportIndex) {
	addRef := func(refID *ast.Node) {
		if *idx == nil {
			*idx = &reExportIndex{names: make(map[string]bool)}
		}
		(*idx).refs = append((*idx).refs, refID)
		(*idx).names[refID.AsIdentifier().Text] = true
	}
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindExportDeclaration:
			ed := stmt.AsExportDeclaration()
			if ed == nil || ed.ModuleSpecifier != nil || ed.ExportClause == nil ||
				ed.ExportClause.Kind != ast.KindNamedExports {
				continue
			}
			namedExports := ed.ExportClause.AsNamedExports()
			if namedExports == nil || namedExports.Elements == nil {
				continue
			}
			for _, element := range namedExports.Elements.Nodes {
				spec := element.AsExportSpecifier()
				if spec == nil {
					continue
				}
				// The local name is PropertyName if aliased, otherwise Name.
				localName := spec.Name()
				if spec.PropertyName != nil {
					localName = spec.PropertyName
				}
				if localName != nil && localName.Kind == ast.KindIdentifier {
					addRef(localName)
				}
			}
		case ast.KindExportAssignment:
			// Handle `export default name;` (excluding CommonJS `export = name;`)
			ea := stmt.AsExportAssignment()
			if ea == nil || ea.IsExportEquals || ea.Expression == nil {
				continue
			}
			if expr := utils.ESTreeRuntimeExpression(ea.Expression); expr != nil && expr.Kind == ast.KindIdentifier {
				addRef(expr)
			}
		case ast.KindModuleDeclaration:
			// Ambient modules (`declare module "m" { ... }`), `declare global`,
			// and namespaces can contain local `export { ... }` / `export default`.
			md := stmt.AsModuleDeclaration()
			for md != nil && md.Body != nil && md.Body.Kind == ast.KindModuleDeclaration {
				md = md.Body.AsModuleDeclaration()
			}
			if md != nil && md.Body != nil && md.Body.Kind == ast.KindModuleBlock {
				if mb := md.Body.AsModuleBlock(); mb != nil && mb.Statements != nil {
					collectReExportsFromStatements(mb.Statements.Nodes, idx)
				}
			}
		}
	}
}

func (r *reExportIndex) ensureResolved(ctx *rule.RuleContext) {
	if r.resolved {
		return
	}
	r.resolved = true
	r.mgr = scopeanalysis.Declarations(*ctx)
	r.bindings = make(map[*scope.Scope]map[string]bool)
	for _, refID := range r.refs {
		from := r.mgr.Acquire(refID)
		space := scope.ESLintReferenceSpace(refID)
		decls := r.mgr.ResolveFromScope(from, refID.Pos(), refID.Text(), space)
		if len(decls) == 0 || decls[0].Scope == nil {
			continue
		}
		target := decls[0].Scope
		byName := r.bindings[target]
		if byName == nil {
			byName = make(map[string]bool)
			r.bindings[target] = byName
		}
		byName[refID.Text()] = true
	}
}

func (r *reExportIndex) isReExported(
	ctx *rule.RuleContext,
	node *ast.Node,
	sel selectorKind,
	name string,
) bool {
	if r == nil || !r.names[name] || node == nil || ctx.SourceFile == nil {
		return false
	}
	r.ensureResolved(ctx)
	if len(r.bindings) == 0 {
		return false
	}

	var s *scope.Scope
	switch sel {
	case selectorVariable:
		// Matches upstream `getScope(id)`.
		s = r.mgr.Acquire(node)
	case selectorFunction, selectorClass, selectorEnum:
		// Matches upstream `getScope(node).upper`:
		// - FunctionDeclaration / ClassDeclaration / ClassExpression / EnumDeclaration
		//   each own a scope on `node`, so `.Parent` is their enclosing lexical scope.
		// - FunctionExpression owns `KindFunction` inside `KindFunctionExprName`, so
		//   `.Parent` is `KindFunctionExprName` (never an exported binding scope),
		//   matching upstream.
		if acquired := r.mgr.Acquire(node); acquired != nil {
			s = acquired.Parent
		}
	case selectorInterface, selectorTypeAlias:
		// Documented improvement over upstream: generic interfaces/type aliases
		// push a `KindType` scope on `node` (which hides them from upstream's
		// `getScope(node)`). Unwrapping that own scope resolves both generic and
		// non-generic declarations in their enclosing lexical scope.
		s = r.mgr.Acquire(node)
		if s != nil && s.Block == node {
			s = s.Parent
		}
	default:
		return false
	}
	return s != nil && r.bindings[s][name]
}

// isClassExpressionOuterUnused mirrors upstream's `isUnused(id.name, getScope(node).upper)`
// for named ClassExpressions: walk outward from the enclosing lexical scope to the
// nearest binding with the same name and report whether that binding is unused.
// Returns false when no outer binding exists or when the nearest binding is in a
// scope/kind upstream excludes from unused-variable collection.
func isClassExpressionOuterUnused(
	ctx *rule.RuleContext,
	node *ast.Node,
	name string,
	reExports *reExportIndex,
	refInfo *referencedInfo,
) bool {
	if node == nil || ctx.SourceFile == nil {
		return false
	}
	var mgr *scope.Manager
	var exportedInScope map[*scope.Scope]map[string]bool
	if reExports != nil && reExports.names[name] {
		reExports.ensureResolved(ctx)
		mgr = reExports.mgr
		exportedInScope = reExports.bindings
	} else if reExports != nil && reExports.mgr != nil {
		mgr = reExports.mgr
	} else {
		mgr = scopeanalysis.Declarations(*ctx)
	}
	acquired := mgr.Acquire(node)
	if acquired == nil {
		return false
	}
	for cur := acquired.Parent; cur != nil; cur = cur.Parent {
		decls := cur.Declarations(name)
		if len(decls) == 0 {
			continue
		}
		if cur.Kind == scope.KindFunctionExprName {
			return false
		}
		if exportedInScope[cur][name] {
			return false
		}
		for _, d := range decls {
			if isScopeDeclImplicitlyUsed(cur, d) || isScopeDeclDirectlyExported(d) {
				return false
			}
			if d.ID != nil && !isUnusedByNameNode(ctx, d.ID, refInfo) {
				return false
			}
		}
		return true
	}
	return false
}

// isScopeDeclImplicitlyUsed reports whether upstream's collectUnusedVariables
// unconditionally marks `d` as used (skipping it from unusedVariables).
func isScopeDeclImplicitlyUsed(cur *scope.Scope, d *scope.Variable) bool {
	if d == nil {
		return true
	}
	switch d.Kind {
	case scope.DefClassInnerName, scope.DefFnExprName, scope.DefEnumMember:
		return true
	case scope.DefTypeParameter:
		return cur != nil && cur.Block != nil && cur.Block.Kind == ast.KindMappedType
	case scope.DefParameter:
		if d.Parent != nil && (d.Parent.Kind == ast.KindSetAccessor || ast.IsParameterPropertyDeclaration(d.DefNode, d.Parent)) {
			return true
		}
		if cur != nil && (cur.Kind == scope.KindFunctionType || (cur.Block != nil && cur.Block.Body() == nil)) {
			return true
		}
	}
	return false
}

func isScopeDeclDirectlyExported(d *scope.Variable) bool {
	return d != nil && d.DefNode != nil && ast.GetCombinedModifierFlags(d.DefNode)&ast.ModifierFlagsExport != 0
}

// ---- Main run function ----

var namingListenerBindings = [...]struct {
	kind      ast.Kind
	selectors selectorKind
}{
	{ast.KindVariableStatement, selectorVariable},
	{ast.KindForOfStatement, selectorVariable},
	{ast.KindForInStatement, selectorVariable},
	{ast.KindForStatement, selectorVariable},
	{ast.KindFunctionDeclaration, selectorFunction},
	{ast.KindFunctionExpression, selectorFunction},
	{ast.KindParameter, selectorParameter | selectorParameterProperty},
	{ast.KindClassDeclaration, selectorClass},
	{ast.KindClassExpression, selectorClass},
	{ast.KindInterfaceDeclaration, selectorInterface},
	{ast.KindTypeAliasDeclaration, selectorTypeAlias},
	{ast.KindEnumDeclaration, selectorEnum},
	{ast.KindEnumMember, selectorEnumMember},
	{ast.KindTypeParameter, selectorTypeParameter},
	{ast.KindPropertyDeclaration, selectorAutoAccessor | selectorClassMethod | selectorClassProperty},
	{ast.KindMethodDeclaration, selectorClassMethod | selectorObjectLiteralMethod},
	{ast.KindGetAccessor, selectorClassicAccessor},
	{ast.KindSetAccessor, selectorClassicAccessor},
	{ast.KindPropertySignature, selectorTypeProperty | selectorTypeMethod},
	{ast.KindMethodSignature, selectorTypeMethod},
	{ast.KindPropertyAssignment, selectorObjectLiteralMethod | selectorObjectLiteralProperty},
	{ast.KindShorthandPropertyAssignment, selectorObjectLiteralProperty},
	{ast.KindImportClause, selectorImport},
	{ast.KindImportSpecifier, selectorImport},
	{ast.KindNamespaceImport, selectorImport},
}

func run(ctx rule.RuleContext, options []any) rule.RuleListeners {
	parsed := getParsedNamingOptions(options)

	if parsed.activeSelectors == 0 {
		return nil
	}

	var reExports *reExportIndex
	if parsed.allModifiers&modifierExported != 0 {
		reExports = collectReExports(ctx.SourceFile)
	}
	var refInfo *referencedInfo
	if parsed.allModifiers&modifierUnused != 0 {
		refInfo = getReferencedInfo(&ctx)
	}

	handleNode := func(node *ast.Node) {
		var stackBuf [8]identifierInfo
		identifiers := getIdentifierFromNode(node, stackBuf[:0])
		for _, id := range identifiers {
			idx := bits.TrailingZeros(uint(id.selector))
			selectors := parsed.selectorsByKind[idx]
			if len(selectors) == 0 {
				continue
			}
			validateIdentifier(&ctx, id, selectors, node, reExports, refInfo, parsed.neededModifiers[idx])
		}
	}

	listeners := make(rule.RuleListeners, parsed.listenerCount)
	for _, binding := range namingListenerBindings {
		if parsed.activeSelectors&binding.selectors != 0 {
			listeners[binding.kind] = handleNode
		}
	}
	return listeners
}

func validateIdentifier(
	ctx *rule.RuleContext,
	id identifierInfo,
	selectors []normalizedSelector,
	originalNode *ast.Node,
	reExports *reExportIndex,
	referencedInfo *referencedInfo,
	neededMods modifierKind,
) {
	// Use the declaration node for modifier detection if available
	modNode := originalNode
	if id.declNode != nil {
		modNode = id.declNode
	}

	var idMods modifierKind
	modsReady := neededMods == 0
	var nodeType *checker.Type
	typeResolved := false
	var resolvedTypes, matchedTypes typeModifierKind
	for i := range selectors {
		sel := &selectors[i]

		// Preserve the cheap modifier gate before configured regexes when the
		// selector actually asks for modifiers. Otherwise defer modifier work
		// until a selector has passed its filter and type predicates.
		if sel.modifiers != 0 {
			if !modsReady {
				idMods = getModifiers(ctx, modNode, id.node, id.selector, id.name, reExports, id.destructured, referencedInfo, neededMods)
				modsReady = true
			}
			if (idMods & sel.modifiers) != sel.modifiers {
				continue
			}
		}

		// Check filter match — if filter doesn't match the name, skip this
		// selector entirely so the next one in specificity order can match.
		if sel.filter != nil {
			matches, err := sel.filter.regex.TestOrError(id.name)
			if err != nil || sel.filter.match != matches {
				continue
			}
		}

		// Check type match (resolve the identifier's non-nullable type and
		// per-category type matches at most once across selectors).
		if sel.types != 0 && ctx.TypeChecker != nil {
			if !typeResolved {
				if rawType := ctx.TypeChecker.GetTypeAtLocation(id.node); rawType != nil {
					rawFlags := checker.Type_flags(rawType)
					if rawFlags&checker.TypeFlagsUnion != 0 || rawFlags&unmatchableIntrinsicTypeFlags == 0 {
						if nonNull := nonNullableType(ctx.TypeChecker, rawType); nonNull != nil && checker.Type_flags(nonNull)&checker.TypeFlagsNever == 0 {
							nodeType = nonNull
						}
					}
				}
				typeResolved = true
			}
			if nodeType == nil || !checkTypeMatchCached(ctx.TypeChecker, nodeType, sel.types, &resolvedTypes, &matchedTypes) {
				continue
			}
		}

		requiresQuotes := false
		if !sel.formatNull && len(sel.format) != 0 && id.selector&quotingSelectors != 0 {
			if modsReady && neededMods&modifierRequiresQuotes != 0 {
				requiresQuotes = idMods&modifierRequiresQuotes != 0
			} else {
				requiresQuotes = requiresQuoting(id.node)
			}
		}

		// This selector matches - validate the name
		result := validate(id.name, sel, requiresQuotes, id.selector)
		if !result.valid && result.message != nil {
			ctx.ReportNode(id.node, *result.message)
		}

		// First matching selector wins (most specific first due to sorting)
		return
	}
}
