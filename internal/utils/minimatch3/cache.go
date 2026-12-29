package minimatch3

import "sync/atomic"

// Bound compiled glob retention in option caches so pathological brace
// expansions match on demand instead of pinning large compiled state.
const (
	maxCachedGlobBytes      = 4 << 10
	maxCachedGlobExpansions = 64
	maxCachedGlobParts      = 512
)

// CompiledGlob holds a glob pattern together with a pre-compiled Matcher when
// the pattern stays within the cache admission cap. Patterns exceeding the cap
// still match identically on demand.
type CompiledGlob struct {
	pattern string
	options Options
	matcher *Matcher
}

var globCompileCounter atomic.Pointer[atomic.Int64]

// WithGlobCompileCounterForTest attaches a counter for minimatch3.New
// compilations performed through CompiledGlob, CompiledGlobRe, and
// GlobMatcherCache and returns a reader plus cleanup function. Intended for
// deterministic tests only.
func WithGlobCompileCounterForTest() (compiles func() int64, cleanup func()) {
	var counter atomic.Int64
	prev := globCompileCounter.Swap(&counter)
	return counter.Load, func() {
		globCompileCounter.Store(prev)
	}
}

func compileMinimatch(pattern string, options Options) *Matcher {
	if counter := globCompileCounter.Load(); counter != nil {
		counter.Add(1)
	}
	return New(pattern, options)
}

func withinGlobCacheCap(m *Matcher) bool {
	return m.ExpansionCount() <= maxCachedGlobExpansions && m.CompiledPartCount() <= maxCachedGlobParts
}

// CompileGlob compiles pattern into a CompiledGlob, retaining the compiled
// matcher only when it stays within the admission limits.
func CompileGlob(pattern string, options Options) CompiledGlob {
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
// RegexpMatcher (MakeRe API) when the pattern stays within the cache admission
// cap. Patterns exceeding the cap compile on demand with identical MakeRe
// semantics.
type CompiledGlobRe struct {
	pattern string
	options Options
	re      *RegexpMatcher
	cached  bool
}

// CompileGlobRe compiles pattern via minimatch3's MakeRe API, retaining the
// compiled RegexpMatcher only when it stays within the admission limits.
func CompileGlobRe(pattern string, options Options) CompiledGlobRe {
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
	options Options
}

// GlobMatcherCache lazily compiles and reuses matchers for uncached
// CompiledGlob and CompiledGlobRe values within a single file's rule
// execution. Because callers own the cache in per-file state, oversized
// matchers are compiled at most once per file and released once linting that
// file finishes.
// The zero value is ready for use and allocates nothing when all globs hit
// their pre-compiled matcher.
type GlobMatcherCache struct {
	matchers map[globCacheKey]*Matcher
	regexps  map[globCacheKey]*RegexpMatcher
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
			c.matchers = make(map[globCacheKey]*Matcher, 4)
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
			c.regexps = make(map[globCacheKey]*RegexpMatcher, 4)
		}
		c.regexps[key] = re
	}
	return re.Test(path)
}
