package utils

import (
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

const maxStringKeyCacheSize = 16

// CompiledGlob holds a glob pattern together with a pre-compiled
// minimatch3.Matcher when the pattern stays within the cache admission cap.
type CompiledGlob = minimatch3.CompiledGlob

// CompiledGlobRe holds a glob pattern together with a pre-compiled
// minimatch3.RegexpMatcher when the pattern stays within the cache admission
// cap.
type CompiledGlobRe = minimatch3.CompiledGlobRe

// GlobMatcherCache lazily compiles and reuses matchers for uncached
// CompiledGlob and CompiledGlobRe values within a single file's rule
// execution.
type GlobMatcherCache = minimatch3.GlobMatcherCache

// WithGlobCompileCounterForTest attaches a counter for minimatch3.New
// compilations performed through CompiledGlob and GlobMatcherCache and returns
// a reader plus cleanup function. Intended for deterministic tests only.
func WithGlobCompileCounterForTest() (compiles func() int64, cleanup func()) {
	return minimatch3.WithGlobCompileCounterForTest()
}

// CompileGlob compiles pattern into a CompiledGlob, retaining the compiled
// matcher only when it stays within the admission limits.
func CompileGlob(pattern string, options minimatch3.Options) CompiledGlob {
	return minimatch3.CompileGlob(pattern, options)
}

// CompileGlobRe compiles pattern via minimatch3's MakeRe API, retaining the
// compiled RegexpMatcher only when it stays within the admission limits.
func CompileGlobRe(pattern string, options minimatch3.Options) CompiledGlobRe {
	return minimatch3.CompileGlobRe(pattern, options)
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
