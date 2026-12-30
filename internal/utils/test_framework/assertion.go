package test_framework

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

// ResolvedAssertionOptions holds compiled assertion matching state for one
// rule run.
type ResolvedAssertionOptions struct {
	Matcher                AssertMatcher
	AdditionalTestBlockSet map[string]struct{}
}

type cachedAssertionOptions struct {
	hasAssertNames         bool
	matcher                AssertMatcher
	additionalTestBlockSet map[string]struct{}
}

type assertPattern struct {
	re           *esregexp.RegExp
	asciiLiteral string
	asciiRoot    string
}

// AssertMatcher matches callee names against eslint-plugin-jest's star-pattern
// syntax, using an ASCII literal fast path when patterns contain no wildcards,
// regexp metacharacters, or non-ASCII text.
type AssertMatcher struct {
	patterns    []assertPattern
	hasFallback bool
}

// ResolveAssertionFunctionOptions returns compiled assertion options for a rule
// run. When options is empty, it returns defaultMatcher with zero allocations;
// otherwise it caches the option-derived matcher and test-block set via
// rule.CachedByOptions without baking in framework-specific defaults.
func ResolveAssertionFunctionOptions(
	ctx rule.RuleContext,
	options []any,
	defaultMatcher AssertMatcher,
) ResolvedAssertionOptions {
	if len(options) == 0 {
		return ResolvedAssertionOptions{Matcher: defaultMatcher}
	}
	cached := rule.CachedByOptions(ctx, options, func() cachedAssertionOptions {
		var out cachedAssertionOptions
		optsMap, _ := options[0].(map[string]interface{})
		if raw, ok := optsMap["assertFunctionNames"].([]interface{}); ok {
			out.hasAssertNames = true
			out.matcher = CompileAssertMatcher(stringList(raw))
		}
		if raw, ok := optsMap["additionalTestBlockFunctions"].([]interface{}); ok {
			names := stringList(raw)
			if len(names) > 0 {
				out.additionalTestBlockSet = make(map[string]struct{}, len(names))
				for _, name := range names {
					out.additionalTestBlockSet[name] = struct{}{}
				}
			}
		}
		return out
	})
	matcher := defaultMatcher
	if cached.hasAssertNames {
		matcher = cached.matcher
	}
	return ResolvedAssertionOptions{
		Matcher:                matcher,
		AdditionalTestBlockSet: cached.additionalTestBlockSet,
	}
}

func stringList(raw []interface{}) []string {
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		if text, ok := value.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// CompileAssertMatcher compiles eslint-plugin-jest's star-pattern syntax into
// an AssertMatcher with ASCII literal fast paths.
func CompileAssertMatcher(patterns []string) AssertMatcher {
	matcher := AssertMatcher{patterns: make([]assertPattern, 0, len(patterns))}
	for _, p := range patterns {
		compiled := assertPattern{re: compileAssertPattern(p)}
		if isASCIILiteralAssertPattern(p) {
			compiled.asciiLiteral = p
			compiled.asciiRoot = p
			if dot := strings.IndexByte(p, '.'); dot >= 0 {
				compiled.asciiRoot = p[:dot]
			}
		} else {
			matcher.hasFallback = true
		}
		matcher.patterns = append(matcher.patterns, compiled)
	}
	return matcher
}

func compileAssertPattern(pattern string) *esregexp.RegExp {
	segments := strings.Split(pattern, ".")
	parts := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment == "**" {
			parts = append(parts, `[a-zA-Z0-9.]*`)
		} else {
			parts = append(parts, strings.ReplaceAll(segment, "*", `[a-zA-Z0-9]*`))
		}
	}

	// Other regular-expression characters are intentionally preserved because
	// upstream passes configured patterns directly to RegExp.
	re, err := esregexp.Compile(`^(?:`+strings.Join(parts, `\.`)+`)(?:\.|$)`, "iu")
	if err != nil {
		return nil
	}
	return re
}

// isASCIILiteralAssertPattern recognizes the overwhelmingly common option
// shape (`expect`, `assert`, `expectSaga`, or a dotted identifier chain). Its
// regexp is an anchored, case-insensitive literal prefix followed by a dot or
// the end of the callee name, so ASCII callees can be answered without entering
// the backtracking regexp engine. Patterns with wildcards, regexp syntax, `$`,
// or non-ASCII text keep the JavaScript regexp path unchanged.
func isASCIILiteralAssertPattern(pattern string) bool {
	if pattern == "" {
		return false
	}
	segmentLength := 0
	for i := range len(pattern) {
		c := pattern[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '_':
			segmentLength++
		case c == '.' && segmentLength > 0:
			segmentLength = 0
		default:
			return false
		}
	}
	return segmentLength > 0
}

// Matches reports whether name matches one of the compiled assertion patterns.
func (matcher AssertMatcher) Matches(name string) bool {
	if name == "" {
		return false
	}
	ascii := isASCII(name)
	for _, pattern := range matcher.patterns {
		if ascii && pattern.asciiLiteral != "" {
			if hasASCIIFoldedPrefix(name, pattern.asciiLiteral) {
				return true
			}
			continue
		}
		if pattern.re != nil && pattern.re.TestOrTimeout(name) {
			return true
		}
	}
	return false
}

// MayMatchCallee rejects an ordinary call from the configured-pattern path by
// looking only at its first identifier. It is deliberately conservative: a
// dynamic root, non-ASCII root, or any non-literal pattern falls back to the
// full callee-name construction and regexp match.
func (matcher AssertMatcher) MayMatchCallee(expr *ast.Node) bool {
	if matcher.hasFallback {
		return true
	}
	return matcher.mayMatchCalleeRoot(ResolveFirstIdentifier(expr))
}

// MayMatchCalleeWithCache behaves like MayMatchCallee while resolving the
// callee's first identifier through cache for O(1) amortized lookups on long
// chained calls. A nil cache falls back to uncached zero-allocation lookup.
func (matcher AssertMatcher) MayMatchCalleeWithCache(expr *ast.Node, cache *FirstIdentifierCache) bool {
	if matcher.hasFallback {
		return true
	}
	return matcher.mayMatchCalleeRoot(cache.Resolve(expr))
}

func (matcher AssertMatcher) mayMatchCalleeRoot(root *ast.Node) bool {
	if root == nil || root.Kind != ast.KindIdentifier {
		return true
	}
	name := root.AsIdentifier().Text
	if !isASCII(name) {
		return true
	}
	for _, pattern := range matcher.patterns {
		if asciiEqualFold(name, pattern.asciiRoot) {
			return true
		}
	}
	return false
}

func hasASCIIFoldedPrefix(name string, prefix string) bool {
	if len(name) < len(prefix) || !asciiEqualFold(name[:len(prefix)], prefix) {
		return false
	}
	return len(name) == len(prefix) || name[len(prefix)] == '.'
}

func asciiEqualFold(left string, right string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range len(left) {
		a, b := left[i], right[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isASCII(value string) bool {
	for i := range len(value) {
		if value[i] >= 0x80 {
			return false
		}
	}
	return true
}

// subjectMutatingChaiMatchers are the Chai matchers that replace the assertion
// object's current value. A matcher written after one of them asserts on that
// new value, so a rule that reasons about the value passed to expect() must
// stop walking the chain when it reaches one.
var subjectMutatingChaiMatchers = map[string]bool{
	"property":                  true,
	"ownProperty":               true,
	"haveOwnProperty":           true,
	"ownPropertyDescriptor":     true,
	"haveOwnPropertyDescriptor": true,
	"toContain":                 true,
	"toThrow":                   true,
	"toThrowError":              true,
	"throw":                     true,
	"throws":                    true,
	"Throw":                     true,
}

// IsSubjectMutatingChaiMatcher reports whether a matcher replaces the assertion
// object's current value, ending the chain for rules that target the original
// subject.
func IsSubjectMutatingChaiMatcher(name string) bool {
	return subjectMutatingChaiMatchers[name]
}
