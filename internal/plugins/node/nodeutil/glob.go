// cspell:ignore globrex
package nodeutil

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

// GlobMatcher keeps literal names out of the regexp engine, matches common
// pure-ASCII wildcard patterns directly without allocations, and falls back
// to pooled esregexp matching for complex or non-ASCII patterns.
type GlobMatcher struct {
	literal      string
	literalASCII bool
	nonASCII     bool
	asciiTokens  []globToken
	expression   *esregexp.RegExp
}

type globTokenKind uint8

const (
	globLiteral globTokenKind = iota
	globOptSlash
	globStar
	globStarStar
)

type globToken struct {
	kind globTokenKind
	lit  string
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// CompileGlob implements the non-extended, globstar-enabled patterns used by
// Node restrictions and path conversion (globrex 0.1.2). Only * and ** are
// wildcards; ?, brackets, braces and backslashes are literal. Unlike minimatch,
// stars also match empty segments, . and .., without normalizing the input.
func CompileGlob(pattern string) *GlobMatcher {
	ascii := isASCII(pattern)
	if !strings.Contains(pattern, "*") && !strings.Contains(pattern, "//") {
		return &GlobMatcher{literal: pattern, literalASCII: ascii}
	}
	if ascii {
		if matcher := compileASCIIGlob(pattern); matcher != nil {
			return matcher
		}
	}
	var source strings.Builder
	source.Grow(len(pattern) + 16)
	source.WriteByte('^')
	units := ecmascript.StringCodeUnitRunes(pattern)
	for i := 0; i < len(units); i++ {
		switch c := units[i]; c {
		case '*':
			start := i
			for i+1 < len(units) && units[i+1] == '*' {
				i++
			}
			if i > start && (start == 0 || units[start-1] == '/') && (i+1 == len(units) || units[i+1] == '/') {
				source.WriteString(`(?:[^/]*(?:/|$))*`)
				i++ // A globstar includes its following separator.
			} else {
				source.WriteString(`[^/]*`)
			}
		case '/':
			source.WriteByte('/')
			if i+1 < len(units) && units[i+1] == '/' {
				source.WriteByte('?')
			}
		default:
			if c > 0x7f {
				fmt.Fprintf(&source, `\u%04x`, c)
				continue
			}
			if strings.ContainsRune(`\^$.+?()[]{}|`, c) {
				source.WriteByte('\\')
			}
			source.WriteByte(byte(c))
		}
	}
	source.WriteByte('$')
	return &GlobMatcher{
		nonASCII:   !ascii,
		expression: esregexp.MustCompile(source.String(), ""),
	}
}

func compileASCIIGlob(pattern string) *GlobMatcher {
	var tokens []globToken
	litStart := -1
	branchCount := 0
	flushLit := func(end int) {
		if litStart >= 0 && end > litStart {
			tokens = append(tokens, globToken{kind: globLiteral, lit: pattern[litStart:end]})
		}
		litStart = -1
	}
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			flushLit(i)
			start := i
			for i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
			}
			if i > start && (start == 0 || pattern[start-1] == '/') && (i+1 == len(pattern) || pattern[i+1] == '/') {
				if len(tokens) == 0 || tokens[len(tokens)-1].kind != globStarStar {
					branchCount++
					if branchCount > 2 {
						return nil
					}
					tokens = append(tokens, globToken{kind: globStarStar})
				}
				i++ // A globstar includes its following separator.
			} else if len(tokens) == 0 || tokens[len(tokens)-1].kind != globStar {
				branchCount++
				if branchCount > 2 {
					return nil
				}
				tokens = append(tokens, globToken{kind: globStar})
			}
		case '/':
			if i+1 < len(pattern) && pattern[i+1] == '/' {
				flushLit(i)
				branchCount++
				if branchCount > 2 {
					return nil
				}
				tokens = append(tokens, globToken{kind: globOptSlash})
			} else if litStart < 0 {
				litStart = i
			}
		default:
			if litStart < 0 {
				litStart = i
			}
		}
	}
	flushLit(len(pattern))
	return &GlobMatcher{asciiTokens: tokens}
}

func matchGlobTokens(tokens []globToken, s string) bool {
	for len(tokens) > 0 {
		tok := tokens[0]
		rest := tokens[1:]
		switch tok.kind {
		case globLiteral:
			if !strings.HasPrefix(s, tok.lit) {
				return false
			}
			s = s[len(tok.lit):]
			tokens = rest
		case globOptSlash:
			if len(s) > 0 && s[0] == '/' && matchGlobTokens(rest, s[1:]) {
				return true
			}
			tokens = rest
		case globStar:
			if len(rest) == 0 {
				return strings.IndexByte(s, '/') < 0
			}
			if len(rest) == 1 && rest[0].kind == globLiteral {
				lit := rest[0].lit
				return len(s) >= len(lit) &&
					strings.HasSuffix(s, lit) &&
					strings.IndexByte(s[:len(s)-len(lit)], '/') < 0
			}
			segEnd := strings.IndexByte(s, '/')
			if segEnd < 0 {
				segEnd = len(s)
			}
			if rest[0].kind == globLiteral {
				lit := rest[0].lit
				if lit == "/" {
					if segEnd == len(s) {
						return false
					}
					s = s[segEnd+1:]
					tokens = rest[1:]
					continue
				}
				afterLit := rest[1:]
				searchLimit := min(segEnd+len(lit), len(s))
				for offset := 0; offset <= segEnd; {
					rel := strings.Index(s[offset:searchLimit], lit)
					if rel < 0 {
						return false
					}
					pos := offset + rel
					if pos > segEnd {
						return false
					}
					if matchGlobTokens(afterLit, s[pos+len(lit):]) {
						return true
					}
					offset = pos + 1
				}
				return false
			}
			for i := 0; i <= segEnd; i++ {
				if matchGlobTokens(rest, s[i:]) {
					return true
				}
			}
			return false
		case globStarStar:
			if len(rest) == 0 {
				return true
			}
			if rest[0].kind == globLiteral {
				lit := rest[0].lit
				afterLit := rest[1:]
				for offset := 0; offset < len(s); {
					rel := strings.Index(s[offset:], lit)
					if rel < 0 {
						return false
					}
					pos := offset + rel
					if (pos == 0 || s[pos-1] == '/') && matchGlobTokens(afterLit, s[pos+len(lit):]) {
						return true
					}
					offset = pos + 1
				}
				return false
			}
			if matchGlobTokens(rest, s) {
				return true
			}
			for i := 0; i < len(s); {
				rel := strings.IndexByte(s[i:], '/')
				if rel < 0 {
					return matchGlobTokens(rest, "")
				}
				next := i + rel + 1
				if matchGlobTokens(rest, s[next:]) {
					return true
				}
				i = next
			}
			return false
		}
	}
	return s == ""
}

// Match compares a module name or path without normalizing its separators.
func (matcher *GlobMatcher) Match(name string) bool {
	if matcher.asciiTokens != nil {
		return matchGlobTokens(matcher.asciiTokens, name)
	}
	if matcher.expression == nil {
		if matcher.literalASCII {
			return matcher.literal == name
		}
		return ecmascript.CompareStrings(matcher.literal, name) == 0
	}
	// Non-ASCII glob patterns emit every non-ASCII code unit as a required
	// literal outside any wildcard, so pure-ASCII inputs can never match.
	if matcher.nonASCII && isASCII(name) {
		return false
	}
	if isASCII(name) {
		return matcher.expression.Test(name)
	}
	// JavaScript glob expressions have no Unicode flag: wildcards can split
	// surrogate pairs. Keep that encoding choice inside the shared matcher.
	return matcher.expression.TestRunes(ecmascript.StringCodeUnitRunes(name))
}
