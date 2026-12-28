// cspell:ignore globrex
package nodeutil

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

// GlobMatcher keeps literal names out of the regexp engine, matches
// pure-ASCII wildcard patterns directly without allocations, and falls back
// to pooled esregexp matching for optional-slash or non-ASCII patterns.
type GlobMatcher struct {
	literal      string
	literalASCII bool
	nonASCII     bool
	asciiRuns    [][]globSegment
	expression   *esregexp.RegExp
}

// globSegment matches a single '/'-delimited segment composed of literals and
// single-star wildcards ([^/]*) in linear time with zero allocations.
type globSegment struct {
	prefix  string
	middles []string
	suffix  string
	hasStar bool
}

func (seg globSegment) match(s string) bool {
	if !seg.hasStar {
		return s == seg.prefix
	}
	if len(s) < len(seg.prefix)+len(seg.suffix) {
		return false
	}
	if !strings.HasPrefix(s, seg.prefix) || !strings.HasSuffix(s, seg.suffix) {
		return false
	}
	if len(seg.middles) == 0 {
		return true
	}
	s = s[len(seg.prefix) : len(s)-len(seg.suffix)]
	for _, mid := range seg.middles {
		idx := strings.Index(s, mid)
		if idx < 0 {
			return false
		}
		s = s[idx+len(mid):]
	}
	return true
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
	var runs [][]globSegment
	var curRun []globSegment
	var curSeg globSegment
	hasCurSeg := false
	litStart := -1

	flushLit := func(end int) {
		if litStart < 0 || end <= litStart {
			litStart = -1
			return
		}
		lit := pattern[litStart:end]
		litStart = -1
		if !curSeg.hasStar {
			curSeg.prefix = lit
		} else {
			curSeg.suffix = lit
		}
		hasCurSeg = true
	}

	finishSeg := func() {
		curRun = append(curRun, curSeg)
		curSeg = globSegment{}
		hasCurSeg = false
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
				// Globstar consumes its following '/' if any. Collapse adjacent
				// globstar wildcards that have no intervening segment.
				if len(runs) == 0 || len(curRun) > 0 {
					runs = append(runs, curRun)
					curRun = nil
				}
				hasCurSeg = false
				i++ // A globstar includes its following separator.
			} else {
				if curSeg.hasStar && curSeg.suffix != "" {
					curSeg.middles = append(curSeg.middles, curSeg.suffix)
					curSeg.suffix = ""
				}
				curSeg.hasStar = true
				hasCurSeg = true
			}
		case '/':
			if i+1 < len(pattern) && pattern[i+1] == '/' {
				// Optional slash (/?) from repeated separators: defer to esregexp.
				return nil
			}
			flushLit(i)
			finishSeg()
			hasCurSeg = true
		default:
			if litStart < 0 {
				litStart = i
			}
		}
	}
	flushLit(len(pattern))
	if hasCurSeg {
		finishSeg()
	}
	runs = append(runs, curRun)
	return &GlobMatcher{asciiRuns: runs}
}

func matchExactRun(run []globSegment, s string) bool {
	for i, segPat := range run {
		slash := strings.IndexByte(s, '/')
		if i == len(run)-1 {
			if slash >= 0 {
				return false
			}
			return segPat.match(s)
		}
		if slash < 0 || !segPat.match(s[:slash]) {
			return false
		}
		s = s[slash+1:]
	}
	return false
}

func matchPrefixRun(run []globSegment, s string) (string, bool) {
	for _, segPat := range run {
		slash := strings.IndexByte(s, '/')
		if slash < 0 || !segPat.match(s[:slash]) {
			return "", false
		}
		s = s[slash+1:]
	}
	return s, true
}

func matchGlobRuns(runs [][]globSegment, s string) bool {
	if len(runs) == 1 {
		return matchExactRun(runs[0], s)
	}

	// Prefix run before the first globstar: every segment must end with '/'.
	for _, segPat := range runs[0] {
		slash := strings.IndexByte(s, '/')
		if slash < 0 || !segPat.match(s[:slash]) {
			return false
		}
		s = s[slash+1:]
	}

	// Suffix run after the last globstar: match segments from the right.
	suffixRun := runs[len(runs)-1]
	hasMiddle := len(runs) > 2
	if len(suffixRun) > 0 {
		for i := len(suffixRun) - 1; i >= 0; i-- {
			slash := strings.LastIndexByte(s, '/')
			if i > 0 {
				if slash < 0 || !suffixRun[i].match(s[slash+1:]) {
					return false
				}
				s = s[:slash]
			} else {
				if slash < 0 {
					if !suffixRun[0].match(s) {
						return false
					}
					return !hasMiddle
				}
				if !suffixRun[0].match(s[slash+1:]) {
					return false
				}
				// Retain the terminating '/' so middle runs can require a '/'.
				s = s[:slash+1]
			}
		}
	}

	// Middle runs between globstar wildcards: greedy earliest match is always optimal.
	for _, midRun := range runs[1 : len(runs)-1] {
		if len(midRun) == 1 {
			pat := midRun[0]
			for {
				slash := strings.IndexByte(s, '/')
				if slash < 0 {
					return false
				}
				if pat.match(s[:slash]) {
					s = s[slash+1:]
					break
				}
				s = s[slash+1:]
			}
			continue
		}
		matched := false
		for len(s) > 0 {
			if rest, ok := matchPrefixRun(midRun, s); ok {
				s = rest
				matched = true
				break
			}
			slash := strings.IndexByte(s, '/')
			if slash < 0 {
				return false
			}
			s = s[slash+1:]
		}
		if !matched {
			return false
		}
	}
	return true
}

// Match compares a module name or path without normalizing its separators.
func (matcher *GlobMatcher) Match(name string) bool {
	if matcher.asciiRuns != nil {
		return matchGlobRuns(matcher.asciiRuns, name)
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
