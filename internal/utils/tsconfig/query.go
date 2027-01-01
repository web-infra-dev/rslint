package tsconfig

import (
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
)

type tsconfigCacheKey struct{}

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
	return hostfs.GetExtendedConfig(&c.entries, fileName, path, resolutionStack, fs, c)
}

type tsconfigCache struct {
	byFile   singleflight.Map[string, *core.CompilerOptions]
	byDir    singleflight.Map[string, *core.CompilerOptions]
	extended extendedConfigCache
}

func newTsconfigCache() *tsconfigCache {
	return &tsconfigCache{}
}

func tsconfigCacheFor(p *program.Program) *tsconfigCache {
	return program.CachedByFS(p, tsconfigCacheKey{}, newTsconfigCache)
}

func resolvePath(cwd, fileName string) string {
	if _, ok := tspath.TryRootedPathFromNormalized(fileName); ok {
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

// Read parses an explicit config through this generation's FS.
// Returned options are cached and must be treated as immutable.
func Read(p *program.Program, fileName string) *core.CompilerOptions {
	if p.FS() == nil {
		return nil
	}
	fileName = resolvePath(p.CurrentDirectory(), fileName)
	cache := tsconfigCacheFor(p)
	if options, ok := cache.byFile.Load(fileName); ok {
		return options
	}
	// Detach stored keys from caller buffers (e.g., SourceFile.Text()) only on
	// miss so parsing never aliases a borrowed buffer.
	detached := strings.Clone(fileName)
	return cache.byFile.Get(detached, func() *core.CompilerOptions {
		if rooted, ok := tspath.TryRootedFilePathFromAbsolute(detached); ok {
			parsed, _ := tsoptions.GetParsedCommandLineOfConfigFile(
				rooted,
				&core.CompilerOptions{},
				nil,
				tsoptions.NewDefaultParseConfigHost(noDirScanFS{p.FS()}),
				&cache.extended,
			)
			if parsed != nil {
				return parsed.CompilerOptions()
			}
		}
		return nil
	})
}

// FindNearest reads the nearest tsconfig using the same immutable
// FS and tsgo config parser, including extends. It does not create a Program.
func FindNearest(p *program.Program, fileName string) *core.CompilerOptions {
	if p.FS() == nil {
		return nil
	}
	directory := tspath.GetDirectoryPath(resolvePath(p.CurrentDirectory(), fileName))
	cache := tsconfigCacheFor(p)
	if options, ok := cache.byDir.Load(directory); ok {
		return options
	}
	detached := strings.Clone(directory)
	return cache.byDir.Get(detached, func() *core.CompilerOptions {
		config, found := tspath.ForEachAncestorDirectory(detached, func(dir string) (string, bool) {
			config := tspath.ResolvePath(dir, "tsconfig.json")
			rooted, ok := tspath.TryRootedFilePathFromAbsolute(config)
			return config, ok && p.FS().FileExists(rooted)
		})
		if found {
			return Read(p, config)
		}
		return nil
	})
}
