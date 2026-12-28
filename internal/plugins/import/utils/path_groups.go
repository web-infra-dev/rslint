package utils

import (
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

// CompileGlob compiles pattern into a CompiledGlob, retaining the compiled
// matcher only when it stays within the admission limits.
func CompileGlob(pattern string, options minimatch3.Options) CompiledGlob {
	g := CompiledGlob{pattern: pattern, options: options}
	if len(pattern) > maxCachedGlobBytes {
		return g
	}
	m := minimatch3.New(pattern, options)
	if m.ExpansionCount() > maxCachedGlobExpansions || m.CompiledPartCount() > maxCachedGlobParts {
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
	return minimatch3.Match(g.pattern, path, g.options)
}

// Cached reports whether g retained a pre-compiled matcher.
func (g CompiledGlob) Cached() bool {
	return g.matcher != nil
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
	return minimatch3.New(pattern, pathGroupOptions(raw))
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
