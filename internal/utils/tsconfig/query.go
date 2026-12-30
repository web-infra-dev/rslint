package tsconfig

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/program"
)

type tsconfigCacheKey struct{}

type tsconfigEntry struct {
	key     string
	once    sync.Once
	done    atomic.Bool
	options *core.CompilerOptions
}

// extendedConfigCache shares parsed base configs across tsconfig.Read calls
// scoped to the same immutable FS generation (tsconfigCache). Parsing runs
// outside sync.Map so cyclic or cross-cyclic extends graphs never deadlock
// across concurrent goroutines, and cycle-truncated parses touching the active
// resolutionStack are never cached.
type extendedConfigCache struct {
	entries sync.Map // string (exact normalized fileName) -> *tsoptions.ExtendedConfigCacheEntry
}

var _ tsoptions.ExtendedConfigCache = (*extendedConfigCache)(nil)

func (c *extendedConfigCache) GetExtendedConfig(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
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
	if stored, ok := c.entries.Load(key); ok {
		if cached, _ := stored.(*tsoptions.ExtendedConfigCacheEntry); cached != nil && !touchesStack(cached) {
			return cached
		}
	}
	parsed := tsoptions.ParseExtendedConfig(fileName, path, resolutionStack, fs, c)
	if touchesStack(parsed) {
		return parsed
	}
	actual, _ := c.entries.LoadOrStore(strings.Clone(key), parsed)
	entry, _ := actual.(*tsoptions.ExtendedConfigCacheEntry)
	return entry
}

type tsconfigCache struct {
	byFile   sync.Map // string (normalized absolute path) -> *tsconfigEntry
	byDir    sync.Map // string (normalized absolute directory) -> *tsconfigEntry
	extended extendedConfigCache
}

func newTsconfigCache() *tsconfigCache {
	return &tsconfigCache{}
}

func tsconfigCacheFor(p *program.Program) *tsconfigCache {
	return program.CachedByFS(p, tsconfigCacheKey{}, newTsconfigCache)
}

func getOrCreateTsconfigEntry(m *sync.Map, key string) *tsconfigEntry {
	if stored, ok := m.Load(key); ok {
		entry, _ := stored.(*tsconfigEntry)
		return entry
	}
	// Detach stored keys from caller buffers (e.g., SourceFile.Text()) only on
	// miss, and retain the detached key on the entry so parsing/walking never
	// aliases a borrowed buffer even when another goroutine initializes entry.
	detached := strings.Clone(key)
	candidate := &tsconfigEntry{key: detached}
	actual, _ := m.LoadOrStore(detached, candidate)
	entry, _ := actual.(*tsconfigEntry)
	return entry
}

func isRelativeSegment(p string, start, end int) bool {
	switch end - start {
	case 0:
		return true
	case 1:
		return p[start] == '.'
	case 2:
		return p[start] == '.' && p[start+1] == '.'
	default:
		return false
	}
}

// isNormalizedAbsolutePath reports whether p is already a normalized absolute
// POSIX or drive-letter path whose tspath.ResolvePath(cwd, p) equals p.
func isNormalizedAbsolutePath(p string) bool {
	n := len(p)
	if n == 0 {
		return false
	}
	var start int
	switch {
	case p[0] == '/':
		if n == 1 {
			return true
		}
		if p[1] == '/' {
			return false
		}
		start = 1
	case n >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && p[2] == '/':
		if n == 3 {
			return true
		}
		start = 3
	default:
		return false
	}
	if p[n-1] == '/' {
		return false
	}
	segStart := start
	for i := start; i < n; i++ {
		switch p[i] {
		case '\\':
			return false
		case '/':
			if isRelativeSegment(p, segStart, i) {
				return false
			}
			segStart = i + 1
		}
	}
	return !isRelativeSegment(p, segStart, n)
}

func resolvePath(cwd, fileName string) string {
	if isNormalizedAbsolutePath(fileName) {
		return fileName
	}
	return tspath.ResolvePath(cwd, fileName)
}

// noDirScanFS suppresses directory enumeration when parsing a tsconfig solely
// for its CompilerOptions. tsoptions.GetParsedCommandLineOfConfigFile only
// calls GetAccessibleEntries from getFileNamesFromConfigSpecs ->
// vfsmatch.ReadDirectory, whose file list Read discards; extends, paths,
// baseUrl, and compiler options use only ReadFile, FileExists,
// DirectoryExists, and Realpath.
type noDirScanFS struct {
	vfs.FS
}

func (noDirScanFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return vfs.Entries{}
}

func (e *tsconfigEntry) buildRead(p *program.Program, extended tsoptions.ExtendedConfigCache) {
	e.once.Do(func() {
		if rooted, ok := tspath.TryRootedFilePathFromAbsolute(e.key); ok {
			parsed, _ := tsoptions.GetParsedCommandLineOfConfigFile(rooted, &core.CompilerOptions{}, nil, tsoptions.NewDefaultParseConfigHost(noDirScanFS{p.FS()}), extended)
			if parsed != nil {
				e.options = parsed.CompilerOptions()
			}
		}
		e.done.Store(true)
	})
}

func (e *tsconfigEntry) buildFindNearest(p *program.Program) {
	e.once.Do(func() {
		config, found := tspath.ForEachAncestorDirectory(e.key, func(directory string) (string, bool) {
			config := tspath.ResolvePath(directory, "tsconfig.json")
			rooted, ok := tspath.TryRootedFilePathFromAbsolute(config)
			return config, ok && p.FS().FileExists(rooted)
		})
		if found {
			e.options = Read(p, config)
		}
		e.done.Store(true)
	})
}

// Read parses an explicit config through this generation's FS.
// Returned options are cached and must be treated as immutable.
func Read(p *program.Program, fileName string) *core.CompilerOptions {
	if p.FS() == nil {
		return nil
	}
	fileName = resolvePath(p.CurrentDirectory(), fileName)
	cache := tsconfigCacheFor(p)
	entry := getOrCreateTsconfigEntry(&cache.byFile, fileName)
	if !entry.done.Load() {
		entry.buildRead(p, &cache.extended)
	}
	return entry.options
}

// FindNearest reads the nearest tsconfig using the same immutable
// FS and tsgo config parser, including extends. It does not create a Program.
func FindNearest(p *program.Program, fileName string) *core.CompilerOptions {
	if p.FS() == nil {
		return nil
	}
	directory := tspath.GetDirectoryPath(resolvePath(p.CurrentDirectory(), fileName))
	cache := tsconfigCacheFor(p)
	entry := getOrCreateTsconfigEntry(&cache.byDir, directory)
	if !entry.done.Load() {
		entry.buildFindNearest(p)
	}
	return entry.options
}
