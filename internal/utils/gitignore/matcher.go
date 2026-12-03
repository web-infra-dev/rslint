package gitignore

import (
	"strings"
	"sync"

	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

// Options configures Matcher construction. The zero value matches strict
// repository-relative paths case-insensitively, matching NewMatcher(patterns, false).
type Options struct {
	CaseSensitive bool
	// AllowRelativePaths disables strict relative-path rejection so callers
	// such as no-restricted-imports can match arbitrary paths containing ".",
	// "..", leading "/", or repeated "/" separators.
	AllowRelativePaths bool
	// RejectMalformedClass skips patterns containing unclosed brackets, empty
	// negated classes (`[!]`, `[^]`), or invalid ranges (`[z-a]`) instead of
	// falling back to minimatch's literal or wildcard-any handling.
	RejectMalformedClass bool
}

// Matcher applies ordered Git ignore patterns and parent exclusions, using
// minimatch for wildcard syntax, JavaScript case folding, and UTF-16 matching.
// Backslash quoting and class negation retain their glob meaning; ignore 5's
// accidental regexp escapes and class rewriting are not reproduced.
// It is immutable after construction and safe to share across files.
type Matcher struct {
	patterns           []compiledPattern
	allowRelativePaths bool
}

type segmentKind uint8

const (
	segmentPart segmentKind = iota
	// segmentLeadingGlobstar matches zero or more path segments of any value,
	// including empty segments created by leading or repeated separators.
	segmentLeadingGlobstar
	// segmentInnerGlobstar matches zero or more non-empty path segments.
	segmentInnerGlobstar
)

type patternSegment struct {
	kind segmentKind
	part minimatch3.Part
}

type compiledPattern struct {
	segments       []patternSegment
	negated        bool
	directoryOnly  bool
	contentsOnly   bool
	hasGlobstar    bool
	unrootedSingle bool
	matchAll       bool
	singlePart     minimatch3.Part
}

// Bound process-wide retention for long-lived API and LSP hosts, mirroring
// ecmascript/regexp's pattern cache.
const (
	compiledPatternCacheCapacity = 256
	maxCachedPatternBytes        = 4 << 10
)

type patternCacheKey struct {
	pattern              string
	baseDir              string
	caseSensitive        bool
	allowRelativePaths   bool
	rejectMalformedClass bool
}

type cachedPatternResult struct {
	pattern compiledPattern
	ok      bool
}

type compiledPatternCache struct {
	mu      sync.RWMutex
	entries map[patternCacheKey]cachedPatternResult
	order   [compiledPatternCacheCapacity]patternCacheKey
	next    int
}

var patternCache compiledPatternCache

func (c *compiledPatternCache) compile(raw string, baseDir string, opts Options) (compiledPattern, bool) {
	if len(raw)+len(baseDir) > maxCachedPatternBytes {
		return compilePattern(raw, baseDir, opts)
	}
	key := patternCacheKey{
		pattern:              raw,
		baseDir:              baseDir,
		caseSensitive:        opts.CaseSensitive,
		allowRelativePaths:   opts.AllowRelativePaths,
		rejectMalformedClass: opts.RejectMalformedClass,
	}
	c.mu.RLock()
	result, ok := c.entries[key]
	c.mu.RUnlock()
	if ok {
		return result.pattern, result.ok
	}

	clonedKey := patternCacheKey{
		pattern:              strings.Clone(raw),
		baseDir:              strings.Clone(baseDir),
		caseSensitive:        opts.CaseSensitive,
		allowRelativePaths:   opts.AllowRelativePaths,
		rejectMalformedClass: opts.RejectMalformedClass,
	}
	pattern, valid := compilePattern(clonedKey.pattern, clonedKey.baseDir, opts)

	c.mu.Lock()
	defer c.mu.Unlock()
	if result, ok = c.entries[clonedKey]; ok {
		return result.pattern, result.ok
	}
	if c.entries == nil {
		c.entries = make(map[patternCacheKey]cachedPatternResult, compiledPatternCacheCapacity)
	}
	if len(c.entries) == compiledPatternCacheCapacity {
		delete(c.entries, c.order[c.next])
	}
	c.entries[clonedKey] = cachedPatternResult{pattern: pattern, ok: valid}
	c.order[c.next] = clonedKey
	c.next = (c.next + 1) % compiledPatternCacheCapacity
	return pattern, valid
}

// NewMatcher accepts a list of individual patterns. An embedded newline stays
// inside its pattern; it does not introduce another rule.
func NewMatcher(patterns []string, useCaseSensitive bool) *Matcher {
	return NewMatcherWithOptions(patterns, Options{CaseSensitive: useCaseSensitive})
}

// NewMatcherWithOptions accepts a list of individual patterns with explicit
// case-sensitivity and path-validation options.
func NewMatcherWithOptions(patterns []string, options Options) *Matcher {
	matcher := &Matcher{allowRelativePaths: options.AllowRelativePaths}
	matcher.appendPatterns(patterns, "", options)
	return matcher
}

func (matcher *Matcher) appendPatterns(patterns []string, baseDir string, opts Options) {
	if len(patterns) == 0 {
		return
	}
	if matcher.patterns == nil {
		matcher.patterns = make([]compiledPattern, 0, len(patterns))
	}
	for _, line := range patterns {
		if compiled, ok := patternCache.compile(line, baseDir, opts); ok {
			matcher.patterns = append(matcher.patterns, compiled)
		}
	}
}

func compilePattern(raw string, baseDir string, opts Options) (compiledPattern, bool) {
	line, ok := normalizeIgnorePattern(raw, opts.AllowRelativePaths)
	if !ok {
		return compiledPattern{}, false
	}

	negated := false
	if strings.HasPrefix(line, "!") {
		negated = true
		line = line[1:]
	}
	if !opts.AllowRelativePaths && containsParentPathComponent(line) {
		return compiledPattern{}, false
	}

	directoryOnly := false
	if strings.HasSuffix(line, "/") {
		directoryOnly = true
		line = line[:len(line)-1]
	}

	rooted := false
	if strings.HasPrefix(line, "/") {
		rooted = true
		line = line[1:]
	} else if strings.Contains(line, "/") {
		rooted = true
	}

	if line == "" {
		return compiledPattern{}, false
	}

	hasLeadingGlobstar := !rooted
	for strings.HasPrefix(line, "**/") {
		hasLeadingGlobstar = true
		line = line[3:]
	}

	contentsOnly := false
	if (!directoryOnly || !opts.AllowRelativePaths) && strings.HasSuffix(line, "/**") {
		contentsOnly = true
		line = strings.TrimSuffix(line, "/**")
	}

	var segments []patternSegment
	hasBaseDir := false
	trimmedBase := strings.Trim(baseDir, "/")
	if trimmedBase != "" {
		for dirPart := range strings.SplitSeq(trimmedBase, "/") {
			if dirPart == "" {
				continue
			}
			hasBaseDir = true
			segments = append(segments, patternSegment{
				kind: segmentPart,
				part: minimatch3.CompileLiteralPart(dirPart, !opts.CaseSensitive),
			})
		}
	}

	// Patterns reducing to bare "**" (such as "**", "/**", "**/", "/**/", "**/**")
	// match everything at or beneath their scope.
	if line == "**" {
		if hasBaseDir {
			return finalizePattern(segments, negated, directoryOnly, true), true
		}
		segments = append(segments, patternSegment{kind: segmentLeadingGlobstar})
		return finalizePattern(segments, negated, directoryOnly, false), true
	}

	if hasLeadingGlobstar {
		segments = append(segments, patternSegment{kind: segmentLeadingGlobstar})
	}

	rawSegments := strings.Split(line, "/")
	for index, rawSeg := range rawSegments {
		if rawSeg == "**" {
			// Collapse consecutive globstar segments; a leading globstar already
			// subsumes an adjacent inner globstar.
			if len(segments) > 0 && (segments[len(segments)-1].kind == segmentLeadingGlobstar || segments[len(segments)-1].kind == segmentInnerGlobstar) {
				continue
			}
			segments = append(segments, patternSegment{kind: segmentInnerGlobstar})
			continue
		}
		isLast := index == len(rawSegments)-1
		allowEmpty := true
		if isLast && !directoryOnly && !contentsOnly && rawSeg == "*" &&
			(len(rawSegments) > 1 || (rooted && !hasLeadingGlobstar)) {
			allowEmpty = false
		}
		part, valid := minimatch3.CompilePart(rawSeg, minimatch3.PartOptions{
			NoCase:               !opts.CaseSensitive,
			NoExt:                true,
			AllowDots:            true,
			AllowEmpty:           allowEmpty,
			RejectMalformedClass: opts.RejectMalformedClass,
		})
		if !valid {
			return compiledPattern{}, false
		}
		segments = append(segments, patternSegment{kind: segmentPart, part: part})
	}

	// Trailing inner globstar immediately before contentsOnly (e.g., "a/**/**")
	// is redundant because contentsOnly already consumes one or more segments.
	if contentsOnly {
		for len(segments) > 0 && segments[len(segments)-1].kind == segmentInnerGlobstar {
			segments = segments[:len(segments)-1]
		}
	}

	return finalizePattern(segments, negated, directoryOnly, contentsOnly), true
}

func finalizePattern(segments []patternSegment, negated bool, directoryOnly bool, contentsOnly bool) compiledPattern {
	p := compiledPattern{
		segments:      segments,
		negated:       negated,
		directoryOnly: directoryOnly,
		contentsOnly:  contentsOnly,
	}
	for _, seg := range segments {
		if seg.kind != segmentPart {
			p.hasGlobstar = true
			break
		}
	}
	if !contentsOnly {
		if len(segments) == 1 && segments[0].kind == segmentLeadingGlobstar {
			p.matchAll = true
		} else if len(segments) == 2 && segments[0].kind == segmentLeadingGlobstar && segments[1].kind == segmentPart {
			p.unrootedSingle = true
			p.singlePart = segments[1].part
		}
	}
	return p
}

// Only unescaped trailing spaces are insignificant in a Git ignore pattern.
// Array entries are atomic; CRLF handling belongs exclusively to the text API.
func normalizeIgnorePattern(line string, allowRelativePaths bool) (string, bool) {
	line = strings.TrimPrefix(line, "\uFEFF")
	line = trimUnescapedTrailingWhitespace(line, " ")
	if line == "" || strings.HasPrefix(line, "#") || hasTrailingUnescapedBackslash(line) {
		return "", false
	}
	if !allowRelativePaths && strings.Contains(line, "//") {
		return "", false
	}
	return line, true
}

func hasTrailingUnescapedBackslash(line string) bool {
	backslashes := 0
	for index := len(line) - 1; index >= 0 && line[index] == '\\'; index-- {
		backslashes++
	}
	return backslashes%2 == 1
}

// NewMatcherFromText splits LF/CRLF-delimited ignore file contents into rules.
func NewMatcherFromText(content string, useCaseSensitive bool) *Matcher {
	return NewMatcherFromTextSources([]TextSource{{Text: content}}, useCaseSensitive)
}

// TextSource is ignore-file text scoped to a directory relative to the matcher root.
type TextSource struct{ BaseDir, Text string }

// NewMatcherFromTextSources combines ignore files in precedence order while
// preserving parent directory exclusions across their individual scopes.
func NewMatcherFromTextSources(sources []TextSource, useCaseSensitive bool) *Matcher {
	opts := Options{CaseSensitive: useCaseSensitive}
	matcher := &Matcher{}
	for _, source := range sources {
		lines := strings.Split(source.Text, "\n")
		for i, line := range lines {
			lines[i] = strings.TrimSuffix(line, "\r")
		}
		matcher.appendPatterns(lines, source.BaseDir, opts)
	}
	return matcher
}

// Match accepts a slash-separated path. A trailing slash marks a directory.
// Unless constructed with AllowRelativePaths, invalid paths outside the
// matching root do not match.
func (matcher *Matcher) Match(path string) bool {
	if matcher == nil || len(matcher.patterns) == 0 {
		return false
	}
	if !matcher.allowRelativePaths && !isValidStrictPath(path) {
		return false
	}

	// Walk parent directories top-down with a stack-backed segment slice so
	// matching stops at the first excluded directory without copying the path.
	var segBuf [64]string
	segs := segBuf[:0]
	for start := 0; ; {
		slash := strings.IndexByte(path[start:], '/')
		if slash < 0 {
			segs = append(segs, path[start:])
			return matcher.matchesNode(segs, false)
		}
		absSlash := start + slash
		segs = append(segs, path[start:absSlash])
		if absSlash == len(path)-1 {
			return matcher.matchesNode(segs, true)
		}
		if matcher.matchesNode(segs, true) {
			return true
		}
		start = absSlash + 1
	}
}

func (matcher *Matcher) matchesNode(segs []string, isDirectory bool) bool {
	ignored := false
	for i := range matcher.patterns {
		pattern := &matcher.patterns[i]
		// A positive rule cannot change an already ignored node, nor can
		// a negation change one that is still included.
		if pattern.negated != ignored {
			continue
		}
		if pattern.directoryOnly && !isDirectory {
			continue
		}
		if pattern.matches(segs) {
			ignored = !pattern.negated
		}
	}
	return ignored
}

func (p *compiledPattern) matches(file []string) bool {
	if p.matchAll {
		return true
	}
	if p.unrootedSingle {
		return p.singlePart.Match(file[len(file)-1])
	}
	if !p.hasGlobstar {
		if p.contentsOnly {
			if len(file) <= len(p.segments) {
				return false
			}
		} else if len(file) != len(p.segments) {
			return false
		}
		for i := range p.segments {
			if !p.segments[i].part.Match(file[i]) {
				return false
			}
		}
		return true
	}
	return matchSegments(file, p.segments, 0, 0, p.contentsOnly, nil)
}

func matchSegments(file []string, pattern []patternSegment, fi int, pi int, contentsOnly bool, failed []bool) bool {
	fl, pl := len(file), len(pattern)
	for ; fi < fl && pi < pl; fi, pi = fi+1, pi+1 {
		seg := pattern[pi]
		if seg.kind != segmentPart {
			if pi+1 == pl {
				if seg.kind == segmentInnerGlobstar {
					for _, rem := range file[fi:] {
						if rem == "" {
							return false
						}
					}
				}
				return !contentsOnly || fi < fl
			}
			if failed == nil {
				size := fl * (pl + 1)
				if size <= 256 {
					var buf [256]bool
					failed = buf[:size]
				} else {
					failed = make([]bool, size)
				}
			}
			for fr := fi; fr < fl; fr++ {
				if state := fr*(pl+1) + pi + 1; !failed[state] {
					if matchSegments(file, pattern, fr, pi+1, contentsOnly, failed) {
						return true
					}
					failed[state] = true
				}
				if seg.kind == segmentInnerGlobstar && file[fr] == "" {
					return false
				}
			}
			return false
		}
		if !seg.part.Match(file[fi]) {
			return false
		}
	}

	if pi == pl {
		if contentsOnly {
			return fi < fl
		}
		return fi == fl
	}
	if contentsOnly {
		return false
	}
	for ; pi < pl; pi++ {
		if pattern[pi].kind == segmentPart {
			return false
		}
	}
	return true
}

func isValidStrictPath(path string) bool {
	if path == "" || path[0] == '/' {
		return false
	}
	trimmed := path
	if trimmed[len(trimmed)-1] == '/' {
		trimmed = trimmed[:len(trimmed)-1]
		if trimmed == "" {
			return false
		}
	}
	for start := 0; ; {
		slash := strings.IndexByte(trimmed[start:], '/')
		var part string
		if slash < 0 {
			part = trimmed[start:]
		} else {
			part = trimmed[start : start+slash]
		}
		if part == "" || part == "." || part == ".." {
			return false
		}
		if slash < 0 {
			return true
		}
		start += slash + 1
	}
}
