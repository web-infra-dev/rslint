package utils

import (
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

// Bound compiled glob retention in option caches so pathological brace
// expansions match on demand instead of pinning large compiled state.
const (
	maxCachedGlobBytes      = 4 << 10
	maxCachedGlobExpansions = 64
	maxCachedGlobParts      = 512
	maxStringKeyCacheSize   = 16
)

// CompiledGlob holds a glob pattern together with a pre-compiled
// minimatch3.Matcher when the pattern stays within the cache admission cap.
// Patterns exceeding the cap still match identically on demand.
type CompiledGlob struct {
	pattern string
	options minimatch3.Options
	matcher *minimatch3.Matcher
}

var globCompileCounter atomic.Pointer[atomic.Int64]

// WithGlobCompileCounterForTest attaches a counter for minimatch3.New
// compilations performed through CompiledGlob and GlobMatcherCache and returns
// a reader plus cleanup function. Intended for deterministic tests only.
func WithGlobCompileCounterForTest() (compiles func() int64, cleanup func()) {
	var counter atomic.Int64
	prev := globCompileCounter.Swap(&counter)
	return counter.Load, func() {
		globCompileCounter.Store(prev)
	}
}

func compileMinimatch(pattern string, options minimatch3.Options) *minimatch3.Matcher {
	if counter := globCompileCounter.Load(); counter != nil {
		counter.Add(1)
	}
	return minimatch3.New(pattern, options)
}

func withinGlobCacheCap(m *minimatch3.Matcher) bool {
	return m.ExpansionCount() <= maxCachedGlobExpansions && m.CompiledPartCount() <= maxCachedGlobParts
}

// CompileGlob compiles pattern into a CompiledGlob, retaining the compiled
// matcher only when it stays within the admission limits.
func CompileGlob(pattern string, options minimatch3.Options) CompiledGlob {
	g := CompiledGlob{pattern: pattern, options: options}
	if len(pattern) > maxCachedGlobBytes {
		return g
	}
	m := compileMinimatch(pattern, options)
	if !withinGlobCacheCap(m) {
		return g
	}
	g.matcher = m
	return g
}

// Match reports whether path matches g.
func (g CompiledGlob) Match(path string) bool {
	if g.matcher != nil {
		return g.matcher.Match(path)
	}
	return compileMinimatch(g.pattern, g.options).Match(path)
}

// Cached reports whether g retained a pre-compiled matcher.
func (g CompiledGlob) Cached() bool {
	return g.matcher != nil
}

// CompiledGlobRe holds a glob pattern together with a pre-compiled
// minimatch3.RegexpMatcher (MakeRe API) when the pattern stays within the
// cache admission cap. Patterns exceeding the cap compile on demand with
// identical MakeRe semantics.
type CompiledGlobRe struct {
	pattern string
	options minimatch3.Options
	re      *minimatch3.RegexpMatcher
	cached  bool
}

// CompileGlobRe compiles pattern via minimatch3's MakeRe API, retaining the
// compiled RegexpMatcher only when it stays within the admission limits.
func CompileGlobRe(pattern string, options minimatch3.Options) CompiledGlobRe {
	g := CompiledGlobRe{pattern: pattern, options: options}
	if len(pattern) > maxCachedGlobBytes {
		return g
	}
	m := compileMinimatch(pattern, options)
	if !withinGlobCacheCap(m) {
		return g
	}
	g.re = m.MakeRe()
	g.cached = true
	return g
}

// Test reports whether path matches g using MakeRe semantics.
func (g CompiledGlobRe) Test(path string) bool {
	if g.cached {
		return g.re.Test(path)
	}
	return compileMinimatch(g.pattern, g.options).MakeRe().Test(path)
}

// Cached reports whether g stayed within the admission cap (retaining either a
// pre-compiled RegexpMatcher or the cached non-matching state for empty,
// commented, or invalid patterns).
func (g CompiledGlobRe) Cached() bool {
	return g.cached
}

type globCacheKey struct {
	pattern string
	options minimatch3.Options
}

// GlobMatcherCache lazily compiles and reuses matchers for uncached
// CompiledGlob and CompiledGlobRe values within a single file's rule
// execution. Because callers own the cache in per-file state, oversized
// matchers are compiled at most once per file and released once linting that
// file finishes.
// The zero value is ready for use and allocates nothing when all globs hit
// their pre-compiled matcher.
type GlobMatcherCache struct {
	matchers map[globCacheKey]*minimatch3.Matcher
	regexps  map[globCacheKey]*minimatch3.RegexpMatcher
}

// Match reports whether path matches g, lazily caching matchers for uncached
// patterns in c for the lifetime of the cache.
func (c *GlobMatcherCache) Match(g CompiledGlob, path string) bool {
	if g.matcher != nil {
		return g.matcher.Match(path)
	}
	if c == nil {
		return g.Match(path)
	}
	key := globCacheKey{pattern: g.pattern, options: g.options}
	m := c.matchers[key]
	if m == nil {
		m = compileMinimatch(g.pattern, g.options)
		if c.matchers == nil {
			c.matchers = make(map[globCacheKey]*minimatch3.Matcher, 4)
		}
		c.matchers[key] = m
	}
	return m.Match(path)
}

// TestRe reports whether path matches g using MakeRe semantics, lazily caching
// uncached RegexpMatcher values in c for the lifetime of the cache.
func (c *GlobMatcherCache) TestRe(g CompiledGlobRe, path string) bool {
	if g.cached {
		return g.re.Test(path)
	}
	if c == nil {
		return g.Test(path)
	}
	key := globCacheKey{pattern: g.pattern, options: g.options}
	re, ok := c.regexps[key]
	if !ok {
		re = compileMinimatch(g.pattern, g.options).MakeRe()
		if c.regexps == nil {
			c.regexps = make(map[globCacheKey]*minimatch3.RegexpMatcher, 4)
		}
		c.regexps[key] = re
	}
	return re.Test(path)
}

// EncodeStringSliceKey encodes values into an unambiguous length-prefixed
// cache key (<len>:<value>...) so literal separators such as NUL bytes inside
// values cannot collide with element boundaries.
func EncodeStringSliceKey(values []string) string {
	if len(values) == 0 {
		return ""
	}
	total := 0
	for _, v := range values {
		total += len(v) + 8
	}
	var b strings.Builder
	b.Grow(total)
	var lenBuf [20]byte
	for _, v := range values {
		b.Write(strconv.AppendInt(lenBuf[:0], int64(len(v)), 10))
		b.WriteByte(':')
		b.WriteString(v)
	}
	return b.String()
}

// pathGroupOptions parses import/order and import/extensions' minimatch
// patternOptions. An omitted options object disables comments; an explicit {}
// does not.
func pathGroupOptions(raw any) minimatch3.Options {
	options := minimatch3.Options{NoComment: true}
	if values, ok := raw.(map[string]any); ok {
		// cspell:ignore nonegate nocomment noext nobrace nonull
		options.NoNegate = pathGroupOption(values["nonegate"])
		options.NoComment = pathGroupOption(values["nocomment"])
		options.NoCase = pathGroupOption(values["nocase"])
		options.MatchBase = pathGroupOption(values["matchBase"])
		options.NoGlobStar = pathGroupOption(values["noglobstar"])
		options.NoExt = pathGroupOption(values["noext"])
		options.NoBrace = pathGroupOption(values["nobrace"])
		options.Dot = pathGroupOption(values["dot"])
		options.Partial = pathGroupOption(values["partial"])
		options.FlipNegate = pathGroupOption(values["flipNegate"])
		options.NoNull = pathGroupOption(values["nonull"])
	}
	return options
}

// NewPathGroupMatcher shares import/order and import/extensions' minimatch
// options. An omitted options object disables comments; an explicit {} does not.
func NewPathGroupMatcher(pattern string, raw any) *minimatch3.Matcher {
	return compileMinimatch(pattern, pathGroupOptions(raw))
}

// CompilePathGroupGlob compiles a pathGroups/pathGroupOverrides glob respecting
// the option-cache admission cap.
func CompilePathGroupGlob(pattern string, raw any) CompiledGlob {
	return CompileGlob(pattern, pathGroupOptions(raw))
}

// patternOptions is an unrestricted JSON object upstream; minimatch coerces
// option values using JavaScript truthiness rather than requiring booleans.
func pathGroupOption(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case float64:
		return value != 0
	case int:
		return value != 0
	default:
		return true
	}
}

type stringKeyCacheEntry[V any] struct {
	key   string
	value V
}

// StringKeyCache caches a bounded set of values keyed by a runtime string
// (such as cwd or resolved basePath) inside an option-cached struct.
// The common single-key case hits an atomic pointer with zero locks and zero
// allocations.
type StringKeyCache[V any] struct {
	last    atomic.Pointer[stringKeyCacheEntry[V]]
	mu      sync.Mutex
	entries map[string]*stringKeyCacheEntry[V]
	order   [maxStringKeyCacheSize]string
	next    int
}

// GetOrBuild returns the cached value for key or invokes build to create it.
func (c *StringKeyCache[V]) GetOrBuild(key string, build func() V) V {
	if hit := c.last.Load(); hit != nil && hit.key == key {
		return hit.value
	}
	c.mu.Lock()
	if hit, ok := c.entries[key]; ok {
		c.last.Store(hit)
		c.mu.Unlock()
		return hit.value
	}
	c.mu.Unlock()

	val := build()
	clonedKey := strings.Clone(key)
	entry := &stringKeyCacheEntry[V]{key: clonedKey, value: val}

	c.mu.Lock()
	if existing, ok := c.entries[clonedKey]; ok {
		c.last.Store(existing)
		c.mu.Unlock()
		return existing.value
	}
	if c.entries == nil {
		c.entries = make(map[string]*stringKeyCacheEntry[V], 4)
	}
	if len(c.entries) == maxStringKeyCacheSize {
		delete(c.entries, c.order[c.next])
	}
	c.entries[clonedKey] = entry
	c.order[c.next] = clonedKey
	c.next = (c.next + 1) % maxStringKeyCacheSize
	c.last.Store(entry)
	c.mu.Unlock()
	return val
}
