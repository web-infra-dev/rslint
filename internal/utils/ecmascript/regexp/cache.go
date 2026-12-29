package regexp

import (
	"strings"
	"sync"

	"github.com/web-infra-dev/rslint/internal/utils"
)

// Bound process-wide retention for long-lived API and LSP hosts with a
// two-generation rotating cache (up to 2*patternCacheMaxPerGen entries). Large
// or expanding patterns still compile normally, but are not retained.
const (
	patternCacheMaxPerGen = 512
	maxCachedSourceBytes  = 4 << 10
	maxCachedRewriteBytes = 64 << 10
)

type patternKey struct {
	source string
	flags  string
}

type patternResult struct {
	pattern *compiledPattern
	err     error
}

type patternCache struct {
	cache     *utils.RotatingCache[patternKey, patternResult]
	initOnce  sync.Once
	initCache *utils.RotatingCache[patternKey, patternResult]
}

var patterns = patternCache{
	cache: utils.NewRotatingCache[patternKey, patternResult](patternCacheMaxPerGen),
}

func (c *patternCache) rotating() *utils.RotatingCache[patternKey, patternResult] {
	if c.cache != nil {
		return c.cache
	}
	c.initOnce.Do(func() {
		c.initCache = utils.NewRotatingCache[patternKey, patternResult](patternCacheMaxPerGen)
	})
	return c.initCache
}

func (c *patternCache) compile(key patternKey) (*compiledPattern, error) {
	if len(key.source)+len(key.flags) > maxCachedSourceBytes {
		return compilePattern(key)
	}
	cache := c.rotating()
	if result, ok := cache.Get(key); ok {
		return result.pattern, result.err
	}

	// A source may be a small slice of an entire linted file. Retain only the
	// pattern, including any substrings captured by parsing or error messages.
	key = patternKey{source: strings.Clone(key.source), flags: strings.Clone(key.flags)}
	pattern, err := compilePattern(key)
	if pattern != nil && len(pattern.rewritten) > maxCachedRewriteBytes {
		return pattern, err
	}

	// Expensive compilation stays outside the lock. Concurrent cold misses may
	// compile independently; publish one result and discard redundant work.
	result, _ := cache.LoadOrStore(key, patternResult{pattern: pattern, err: err})
	return result.pattern, result.err
}
