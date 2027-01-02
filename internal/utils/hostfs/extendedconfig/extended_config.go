package extendedconfig

import (
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// GetExtendedConfig shares parsed base tsconfig entries in entries across
// calls scoped to the same immutable FS generation. Parsing runs outside
// sync.Map so cyclic or cross-cyclic extends graphs never deadlock across
// concurrent goroutines, and cycle-truncated parses touching the active
// resolutionStack are never cached or returned from cache.
func GetExtendedConfig(
	entries *sync.Map,
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
	cache tsoptions.ExtendedConfigCache,
) *tsoptions.ExtendedConfigCacheEntry {
	key := fileName.AsString()
	touchesStack := func(entry *tsoptions.ExtendedConfigCacheEntry) bool {
		if len(resolutionStack) == 0 || entry == nil {
			return false
		}
		cs := fs.CaseSensitivity()
		for _, name := range entry.ExtendedFileNames() {
			if slices.Contains(resolutionStack, cs.PathKey(name.AsPath())) {
				return true
			}
		}
		return false
	}
	if entries != nil {
		if stored, ok := entries.Load(key); ok {
			if cached, _ := stored.(*tsoptions.ExtendedConfigCacheEntry); cached != nil && !touchesStack(cached) {
				return cached
			}
		}
	}
	parsed := tsoptions.ParseExtendedConfig(fileName, path, resolutionStack, fs, cache)
	if entries == nil || touchesStack(parsed) {
		return parsed
	}
	actual, _ := entries.LoadOrStore(strings.Clone(key), parsed)
	entry, _ := actual.(*tsoptions.ExtendedConfigCacheEntry)
	return entry
}

// ExtendedConfigCache is a zero-value-ready tsoptions.ExtendedConfigCache
// scoped to a single immutable FS generation or LSP request.
type ExtendedConfigCache struct {
	entries sync.Map
}

var _ tsoptions.ExtendedConfigCache = (*ExtendedConfigCache)(nil)

func (c *ExtendedConfigCache) GetExtendedConfig(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
) *tsoptions.ExtendedConfigCacheEntry {
	return GetExtendedConfig(&c.entries, fileName, path, resolutionStack, fs, c)
}

// Clear drops all cached entries so a retry can re-read configs fresh.
func (c *ExtendedConfigCache) Clear() {
	c.entries.Clear()
}
