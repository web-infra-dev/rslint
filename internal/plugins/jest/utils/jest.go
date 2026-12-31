package utils

import (
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type JestFnType = testFramework.FnKind

type JestImportMode = testFramework.ReferenceMode

const (
	JEST_GLOBAL_MODE = testFramework.ReferenceModeGlobal
	JEST_IMPORT_MODE = testFramework.ReferenceModeImport
)

const (
	JestFnTypeExpect   JestFnType = "expect"
	JestFnTypeDescribe            = testFramework.FnKindDescribe
	JestFnTypeHook                = testFramework.FnKindHook
	JestFnTypeJest     JestFnType = "jest"
	JestFnTypeTest                = testFramework.FnKindTest
	JestFnTypeUnknown             = testFramework.FnKindUnknown
)

var JEST_METHOD_NAMES = map[string]bool{
	"afterAll":   true,
	"afterEach":  true,
	"beforeAll":  true,
	"beforeEach": true,
	"describe":   true,
	"expect":     true,
	"fdescribe":  true,
	"fit":        true,
	"it":         true,
	"jest":       true,
	"test":       true,
	"xdescribe":  true,
	"xit":        true,
	"xtest":      true,
}

var jestBlockGlobalNames = [...]string{
	"describe",
	"fdescribe",
	"fit",
	"it",
	"test",
	"xdescribe",
	"xit",
	"xtest",
}

var jestTestGlobalNames = [...]string{
	"fit",
	"it",
	"test",
	"xit",
	"xtest",
}

var jestDescribeGlobalNames = [...]string{
	"describe",
	"fdescribe",
	"xdescribe",
}

var jestHookGlobalNames = [...]string{
	"afterAll",
	"afterEach",
	"beforeAll",
	"beforeEach",
}

var EQUALITY_METHOD_NAMES = map[string]bool{
	"toBe":          true,
	"toEqual":       true,
	"toStrictEqual": true,
}

var INLINE_SNAPSHOT_MATCHERS = map[string]bool{
	"toMatchInlineSnapshot":              true,
	"toThrowErrorMatchingInlineSnapshot": true,
}

var EXPECT_MODIFIER_NAMES = map[string]bool{
	"not":      true,
	"rejects":  true,
	"resolves": true,
}

// VALID_JEST_FN_CALL_CHAINS mirrors ValidJestFnCallChains in eslint-plugin-jest
// v29.16.6 src/rules/utils/parseJestFnCall.ts.
var VALID_JEST_FN_CALL_CHAINS = map[string]bool{
	"afterAll":                          true,
	"afterEach":                         true,
	"beforeAll":                         true,
	"beforeEach":                        true,
	"describe":                          true,
	"describe.each":                     true,
	"describe.only":                     true,
	"describe.only.each":                true,
	"describe.skip":                     true,
	"describe.skip.each":                true,
	"fdescribe":                         true,
	"fdescribe.each":                    true,
	"xdescribe":                         true,
	"xdescribe.each":                    true,
	"it":                                true,
	"it.concurrent":                     true,
	"it.concurrent.failing":             true,
	"it.concurrent.each":                true,
	"it.concurrent.failing.each":        true,
	"it.concurrent.failing.only.each":   true,
	"it.concurrent.failing.skip.each":   true,
	"it.concurrent.only.each":           true,
	"it.concurrent.skip.each":           true,
	"it.each":                           true,
	"it.failing":                        true,
	"it.failing.each":                   true,
	"it.only":                           true,
	"it.only.each":                      true,
	"it.only.failing":                   true,
	"it.only.failing.each":              true,
	"it.skip":                           true,
	"it.skip.each":                      true,
	"it.skip.failing":                   true,
	"it.skip.failing.each":              true,
	"it.todo":                           true,
	"fit":                               true,
	"fit.each":                          true,
	"fit.failing":                       true,
	"fit.failing.each":                  true,
	"xit":                               true,
	"xit.each":                          true,
	"xit.failing":                       true,
	"xit.failing.each":                  true,
	"test":                              true,
	"test.concurrent":                   true,
	"test.concurrent.failing":           true,
	"test.concurrent.each":              true,
	"test.concurrent.failing.each":      true,
	"test.concurrent.failing.only.each": true,
	"test.concurrent.failing.skip.each": true,
	"test.concurrent.only.each":         true,
	"test.concurrent.skip.each":         true,
	"test.each":                         true,
	"test.failing":                      true,
	"test.failing.each":                 true,
	"test.only":                         true,
	"test.only.each":                    true,
	"test.only.failing":                 true,
	"test.only.failing.each":            true,
	"test.skip":                         true,
	"test.skip.each":                    true,
	"test.skip.failing":                 true,
	"test.skip.failing.each":            true,
	"test.todo":                         true,
	"xtest":                             true,
	"xtest.each":                        true,
	"xtest.failing":                     true,
	"xtest.failing.each":                true,
}

// ParsedJestFnMemberEntry is the Jest-facing name for a shared member-chain
// entry.
type ParsedJestFnMemberEntry = testFramework.MemberEntry

func JoinJestFnMemberEntries(entries []ParsedJestFnMemberEntry) string {
	return testFramework.JoinMemberEntries(entries)
}

// JestFnMemberEntriesRange returns the source range spanning the first through
// last member entry nodes in a parsed jest/expect call chain.
func JestFnMemberEntriesRange(sourceFile *ast.SourceFile, entries []ParsedJestFnMemberEntry) (core.TextRange, bool) {
	return testFramework.MemberEntriesRange(sourceFile, entries)
}

func GetJestKind(name string) JestFnType {
	switch name {
	case "describe", "fdescribe", "xdescribe":
		return JestFnTypeDescribe
	case "fit", "it", "test", "xit", "xtest":
		return JestFnTypeTest
	case "jest":
		return JestFnTypeJest
	case "expect":
		return JestFnTypeExpect
	default:
		if testFramework.IsHookName(name) {
			return JestFnTypeHook
		}
		return JestFnTypeUnknown
	}
}

func GetJestFnMemberEntries(node *ast.Node) []ParsedJestFnMemberEntry {
	return testFramework.GetMemberEntries(node)
}

// DefaultJestVersion is used when the Jest version cannot be resolved from settings or package.json.
const DefaultJestVersion = "29.0.0"

// JestVersionMajor extracts the major version number from an npm version or range (e.g. "^29.0.0", "~27.1.0").
// It returns 29 when the version cannot be parsed, matching the historical default of Jest 29.
func JestVersionMajor(v string) int {
	const fallback = 29
	s := ecmascript.StringTrim(v)
	if s == "" {
		return fallback
	}
	low := ecmascript.StringToLowerCase(s)
	if strings.HasPrefix(low, "workspace:") || strings.HasPrefix(low, "file:") || strings.HasPrefix(low, "link:") {
		return fallback
	}
	if low == "latest" || low == "*" {
		return fallback
	}
	if strings.HasPrefix(low, "npm:") {
		if at := strings.LastIndexByte(s, '@'); at >= 0 && at+1 < len(s) {
			s = ecmascript.StringTrim(s[at+1:])
		} else {
			return fallback
		}
	}
	// Remove leading range operators
	for {
		changed := false
		if strings.HasPrefix(s, ">=") {
			s = ecmascript.StringTrim(s[2:])
			changed = true
		} else if strings.HasPrefix(s, "<=") {
			s = ecmascript.StringTrim(s[2:])
			changed = true
		} else if strings.HasPrefix(s, ">") || strings.HasPrefix(s, "<") {
			s = ecmascript.StringTrim(s[1:])
			changed = true
		} else if strings.HasPrefix(s, "^") || strings.HasPrefix(s, "~") {
			s = ecmascript.StringTrim(s[1:])
			changed = true
		}
		if !changed {
			break
		}
	}
	s = strings.TrimLeft(s, "vV")
	if s == "" {
		return fallback
	}
	major, _, _ := strings.Cut(s, ".")
	firstNonDigit := strings.IndexFunc(major, func(r rune) bool {
		return r < '0' || r > '9'
	})
	if firstNonDigit >= 0 {
		major = major[:firstNonDigit]
	}
	n, err := strconv.Atoi(major)
	if err != nil {
		return fallback
	}
	return n
}

// ApplyGlobalJestAlias maps settings.jest.globalAliases so that e.g. `context` is treated as
// `describe`, matching eslint-plugin-jest.
func ApplyGlobalJestAlias(name string, settings map[string]interface{}) string {
	if name == "" {
		return name
	}
	ga := globalJestAliases(settings)
	for canonStr, aliasesVal := range ga {
		if !JEST_METHOD_NAMES[canonStr] {
			continue
		}
		list, ok := aliasesVal.([]interface{})
		if !ok {
			continue
		}
		for _, a := range list {
			alias, ok := a.(string)
			if ok && alias == name {
				return canonStr
			}
		}
	}
	return name
}

// globalJestAliases returns settings.jest.globalAliases, or nil when it is
// absent or malformed.
func globalJestAliases(settings map[string]interface{}) map[string]interface{} {
	if settings == nil {
		return nil
	}
	jm, ok := settings["jest"].(map[string]interface{})
	if !ok {
		return nil
	}
	ga, _ := jm["globalAliases"].(map[string]interface{})
	return ga
}

const maxGlobalAliasPreFilterNames = 8

type jestAliasGroup struct {
	names    []string
	tooLarge bool
}

func (g *jestAliasGroup) add(alias string) {
	if g.tooLarge || slices.Contains(g.names, alias) {
		return
	}
	if len(g.names) >= maxGlobalAliasPreFilterNames {
		g.names = nil
		g.tooLarge = true
		return
	}
	g.names = append(g.names, alias)
}

type jestGlobalAliasIndex struct {
	aliasToCanon    map[string]string
	allAliases      jestAliasGroup
	blockAliases    jestAliasGroup
	testAliases     jestAliasGroup
	describeAliases jestAliasGroup
	hookAliases     jestAliasGroup
	expectAliases   jestAliasGroup
	jestAliases     jestAliasGroup
}

type jestGlobalAliasIndexKey struct{}

func buildGlobalJestAliasIndex(settings map[string]interface{}) jestGlobalAliasIndex {
	ga := globalJestAliases(settings)
	if len(ga) == 0 {
		return jestGlobalAliasIndex{}
	}
	var idx jestGlobalAliasIndex
	for canonStr, aliasesVal := range ga {
		if !JEST_METHOD_NAMES[canonStr] {
			continue
		}
		list, ok := aliasesVal.([]interface{})
		if !ok {
			continue
		}
		kind := GetJestKind(canonStr)
		for _, a := range list {
			alias, ok := a.(string)
			if !ok || alias == "" {
				continue
			}
			if idx.aliasToCanon == nil {
				idx.aliasToCanon = make(map[string]string, len(ga))
			}
			idx.aliasToCanon[alias] = canonStr
			if !JEST_METHOD_NAMES[alias] {
				idx.allAliases.add(alias)
			}
			switch kind {
			case JestFnTypeDescribe:
				if !slices.Contains(jestBlockGlobalNames[:], alias) {
					idx.blockAliases.add(alias)
				}
				if !slices.Contains(jestDescribeGlobalNames[:], alias) {
					idx.describeAliases.add(alias)
				}
			case JestFnTypeTest:
				if !slices.Contains(jestBlockGlobalNames[:], alias) {
					idx.blockAliases.add(alias)
				}
				if !slices.Contains(jestTestGlobalNames[:], alias) {
					idx.testAliases.add(alias)
				}
			case JestFnTypeHook:
				if !slices.Contains(jestHookGlobalNames[:], alias) {
					idx.hookAliases.add(alias)
				}
			case JestFnTypeExpect:
				if alias != "expect" {
					idx.expectAliases.add(alias)
				}
			case JestFnTypeJest:
				if alias != "jest" {
					idx.jestAliases.add(alias)
				}
			}
		}
	}
	return idx
}

func globalJestAliasIndexForContext(ctx rule.RuleContext) jestGlobalAliasIndex {
	if len(globalJestAliases(ctx.Settings)) == 0 {
		return jestGlobalAliasIndex{}
	}
	if env := ctx.Environment(); env != nil && env.Settings != nil {
		return rule.CachedByEnvironment(ctx, jestGlobalAliasIndexKey{}, func() jestGlobalAliasIndex {
			return buildGlobalJestAliasIndex(env.Settings)
		})
	}
	return buildGlobalJestAliasIndex(ctx.Settings)
}

type jestSignalMask uint8

const (
	jestSignalDescribe jestSignalMask = 1 << iota
	jestSignalTest
	jestSignalHook
	jestSignalExpect
	jestSignalUtilities
	jestSignalGlobalsModule

	jestSignalBlock = jestSignalDescribe | jestSignalTest
	jestSignalCall  = jestSignalDescribe | jestSignalTest | jestSignalHook | jestSignalExpect | jestSignalUtilities
)

type jestFileSignals struct {
	known jestSignalMask
	value jestSignalMask
}

type jestFileSignalsKey struct{}

func jestSignalsForContext(ctx rule.RuleContext) *jestFileSignals {
	return rule.CachedByFile(ctx, jestFileSignalsKey{}, func() *jestFileSignals {
		return &jestFileSignals{}
	})
}

func (s *jestFileSignals) hasBit(ctx rule.RuleContext, bit jestSignalMask) bool {
	if s.known&bit != 0 {
		return s.value&bit != 0
	}
	var present bool
	switch bit {
	case jestSignalDescribe:
		present = internalUtils.SourceFileMayHaveAnyIdentifierInContext(ctx, jestDescribeGlobalNames[:]...)
	case jestSignalTest:
		present = internalUtils.SourceFileMayHaveAnyIdentifierInContext(ctx, jestTestGlobalNames[:]...)
	case jestSignalHook:
		present = internalUtils.SourceFileMayHaveAnyIdentifierInContext(ctx, jestHookGlobalNames[:]...)
	case jestSignalExpect:
		present = internalUtils.SourceFileMayHaveIdentifierInContext(ctx, "expect")
	case jestSignalUtilities:
		present = internalUtils.SourceFileMayHaveIdentifierInContext(ctx, "jest")
	case jestSignalGlobalsModule:
		present = internalUtils.SourceFileMayHaveIdentifierInContext(ctx, JestGlobalsModule)
	}
	s.known |= bit
	if present {
		s.value |= bit
	}
	return present
}

func (s *jestFileSignals) hasAny(ctx rule.RuleContext, mask jestSignalMask) bool {
	if s.value&mask != 0 {
		return true
	}
	remaining := mask &^ s.known
	if remaining == 0 {
		return false
	}
	for _, bit := range [...]jestSignalMask{
		jestSignalDescribe,
		jestSignalTest,
		jestSignalHook,
		jestSignalExpect,
		jestSignalUtilities,
		jestSignalGlobalsModule,
	} {
		if remaining&bit != 0 && s.hasBit(ctx, bit) {
			return true
		}
	}
	return false
}

func mayContainJest(ctx rule.RuleContext, mask jestSignalMask, extra jestAliasGroup) bool {
	if ctx.SourceFile == nil {
		return true
	}
	if extra.tooLarge {
		return true
	}
	signals := jestSignalsForContext(ctx)
	if signals.hasAny(ctx, mask|jestSignalGlobalsModule) {
		return true
	}
	return len(extra.names) > 0 && internalUtils.SourceFileMayHaveAnyIdentifierInContext(ctx, extra.names...)
}

// MayContainJestCall reports whether ctx.SourceFile may contain any Jest API
// call (via default globals, configured settings.jest.globalAliases, or
// imports/requires from "@jest/globals"). Returning false guarantees that
// ParseFnCall returns nil for every call in the file.
func MayContainJestCall(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalCall, globalJestAliasIndexForContext(ctx).allAliases)
}

// MayContainJestBlock reports whether ctx.SourceFile may contain a Jest
// describe or test block (via default globals, configured
// settings.jest.globalAliases, or imports/requires from "@jest/globals").
// Returning false guarantees no call in the file parses as JestFnTypeDescribe
// or JestFnTypeTest.
func MayContainJestBlock(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalBlock, globalJestAliasIndexForContext(ctx).blockAliases)
}

// MayContainJestTest reports whether ctx.SourceFile may contain a Jest test
// block (it/test/fit/xit/xtest, configured globalAliases, or "@jest/globals").
func MayContainJestTest(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalTest, globalJestAliasIndexForContext(ctx).testAliases)
}

// MayContainJestDescribe reports whether ctx.SourceFile may contain a Jest
// describe block (describe/fdescribe/xdescribe, configured globalAliases, or
// "@jest/globals").
func MayContainJestDescribe(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalDescribe, globalJestAliasIndexForContext(ctx).describeAliases)
}

// MayContainJestHook reports whether ctx.SourceFile may contain a Jest
// lifecycle hook (beforeAll/beforeEach/afterEach/afterAll, configured
// globalAliases, or "@jest/globals").
func MayContainJestHook(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalHook, globalJestAliasIndexForContext(ctx).hookAliases)
}

// MayContainJestExpect reports whether ctx.SourceFile may contain a Jest
// expect call (expect, configured globalAliases, or "@jest/globals").
func MayContainJestExpect(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalExpect, globalJestAliasIndexForContext(ctx).expectAliases)
}

// MayContainJestUtilities reports whether ctx.SourceFile may reference Jest's
// `jest` utilities object (jest, configured globalAliases, or "@jest/globals").
func MayContainJestUtilities(ctx rule.RuleContext) bool {
	return mayContainJest(ctx, jestSignalUtilities, globalJestAliasIndexForContext(ctx).jestAliases)
}

// hookGlobalAliases returns the names settings.jest.globalAliases maps to a
// lifecycle hook.
func hookGlobalAliases(settings map[string]interface{}) []string {
	var aliases []string
	for canonical, aliasesVal := range globalJestAliases(settings) {
		if !testFramework.IsHookName(canonical) {
			continue
		}
		list, _ := aliasesVal.([]interface{})
		for _, a := range list {
			if alias, ok := a.(string); ok && alias != "" {
				aliases = append(aliases, alias)
			}
		}
	}
	return aliases
}

// jestVersionFromSettings returns the Jest version from rslint settings (ESLint style settings.jest.version).
func jestVersionFromSettings(settings map[string]interface{}) (string, bool) {
	if settings == nil {
		return "", false
	}
	raw, ok := settings["jest"]
	if !ok {
		return "", false
	}
	m, ok := raw.(map[string]interface{})
	if !ok {
		return "", false
	}
	var ver string
	switch v := m["version"].(type) {
	case string:
		ver = v
	case float64:
		// JSON numbers decode into interface{} as float64; treat them as a major version.
		ver = strconv.Itoa(int(v))
	case int:
		ver = strconv.Itoa(v)
	case int64:
		ver = strconv.FormatInt(v, 10)
	default:
		return "", false
	}
	ver = ecmascript.StringTrim(ver)
	if ver == "" {
		return "", false
	}
	return ver, true
}

var jestDependencySections = [4]string{
	"dependencies",
	"devDependencies",
	"peerDependencies",
	"optionalDependencies",
}

type jestVersionKey string

// jestVersionFromPackage reads the "jest" dependency from an already-decoded
// package.json while preserving the strict validation of the prior struct
// unmarshal: any non-object dependency section or non-string/non-null version
// value invalidates the lookup.
func jestVersionFromPackage(pkg *packagejson.Package) string {
	if pkg == nil {
		return ""
	}
	version := ""
	found := false
	for _, section := range jestDependencySections {
		raw := pkg.Field(section)
		if raw == nil {
			continue
		}
		deps, ok := raw.(map[string]any)
		if !ok {
			return ""
		}
		for name, val := range deps {
			if val == nil {
				if !found && name == "jest" {
					found = true
				}
				continue
			}
			str, ok := val.(string)
			if !ok {
				return ""
			}
			if !found && name == "jest" {
				version = str
				found = true
			}
		}
	}
	return version
}

// readJestVersionFromPackageJson resolves the jest version from the nearest package.json (same package
// as the current source file) using the effective Program's filesystem.
func readJestVersionFromPackageJson(ctx rule.RuleContext) string {
	if ctx.SourceFile == nil {
		return ""
	}
	p := program.FromContext(&ctx)
	if !p.IsValid() {
		return ""
	}
	pkg := packagejson.FindNearest(p, ctx.SourceFile.FileName().AsString())
	if pkg == nil {
		return ""
	}
	// pkg.Directory() is already cloned and owned by packagejson.
	// Detach the cached result from package.json text before storing in SharedFSCache.
	return program.CachedByFS(p, jestVersionKey(pkg.Directory()), func() string {
		return strings.Clone(jestVersionFromPackage(pkg))
	})
}

// GetJestVersion returns the effective Jest version: explicit settings, then the nearest package.json,
// then DefaultJestVersion.
func GetJestVersion(ctx rule.RuleContext) string {
	if s, ok := jestVersionFromSettings(ctx.Settings); ok {
		return s
	}
	if v := readJestVersionFromPackageJson(ctx); v != "" {
		return v
	}

	return DefaultJestVersion
}

// IsBooleanLiteral reports whether node is a `true`/`false` literal after
// stripping parentheses and basic TS type assertions, and returns its value.
func IsBooleanLiteral(node *ast.Node) (value bool, ok bool) {
	node = UnwrapBasicTypeAssertions(node)
	if node == nil {
		return false, false
	}
	switch node.Kind {
	case ast.KindTrueKeyword:
		return true, true
	case ast.KindFalseKeyword:
		return false, true
	default:
		return false, false
	}
}

func IsMemberAccessNode(node *ast.Node) bool {
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return true
	default:
		return false
	}
}

// IsStaticExpectMatcher reports static expect APIs such as expect.any(...) or
// expect.not.stringContaining(...), but not assertion matchers like toBe.
func IsStaticExpectMatcher(matcher string, headNode *ast.Node) bool {
	if matcher == "" || headNode == nil || !IsMemberAccessNode(headNode.Parent) {
		return false
	}

	switch matcher {
	case "assertions", "hasAssertions":
		return false
	default:
		return true
	}
}
