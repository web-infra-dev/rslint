package compiler

import (
	"github.com/microsoft/TypeScript/tsc/internal/compiler"
	"github.com/microsoft/TypeScript/tsc/internal/core"
	"github.com/microsoft/TypeScript/tsc/internal/module"
	"github.com/microsoft/TypeScript/tsc/internal/packagejson"
	"github.com/microsoft/TypeScript/tsc/internal/tspath"
)

// PackageJsonMeta exposes the immutable package.json metadata needed by
// internal/program without leaking tsgo's internal packagejson package.
type PackageJsonMeta struct {
	PackageDirectory string
	DirectoryExists  bool
	Exists           bool
	Name             string
	Version          string
	TypingsNull      bool
}

// FrozenPackageJsonInfoCache snapshots every package.json lookup cached by a
// compiler.Program during construction (both existing manifests and negative
// lookups) into a single shared packagejson.InfoCache so recovery never reads
// mutated manifests from a live filesystem and never copies the cache per
// resolver.
type FrozenPackageJsonInfoCache struct {
	cache *packagejson.InfoCache
}

func NewFrozenPackageJsonInfoCache(
	program *compiler.Program,
	onDir func(key tspath.Path),
) *FrozenPackageJsonInfoCache {
	currDir := program.Host().GetCurrentDirectory()
	caseSensitive := program.Host().FS().UseCaseSensitiveFileNames()
	cache := packagejson.NewInfoCache(currDir, caseSensitive)
	program.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
		if entry == nil {
			return true
		}
		cache.Set(string(key), entry)
		if onDir != nil && (entry.DirectoryExists || entry.Exists()) {
			onDir(key)
		}
		return true
	})
	return &FrozenPackageJsonInfoCache{
		cache: cache,
	}
}

func entryToMeta(entry *packagejson.InfoCacheEntry) PackageJsonMeta {
	meta := PackageJsonMeta{
		PackageDirectory: entry.PackageDirectory,
		DirectoryExists:  entry.DirectoryExists,
		Exists:           entry.Exists(),
	}
	if entry.Exists() {
		meta.Name, _ = entry.Contents.Name.GetValue()
		meta.Version, _ = entry.Contents.Version.GetValue()
		meta.TypingsNull = entry.Contents.Typings.Null
	}
	return meta
}

func (f *FrozenPackageJsonInfoCache) Lookup(pkgJsonPath tspath.Path) (PackageJsonMeta, bool) {
	if f == nil || f.cache == nil {
		return PackageJsonMeta{}, false
	}
	entry := f.cache.Get(string(pkgJsonPath))
	if entry == nil {
		return PackageJsonMeta{}, false
	}
	return entryToMeta(entry), true
}

func (f *FrozenPackageJsonInfoCache) TypesVersionsSubstCount(pkgJsonPath tspath.Path, pattern string) int {
	if f == nil || f.cache == nil {
		return 0
	}
	entry := f.cache.Get(string(pkgJsonPath))
	if entry == nil || !entry.Exists() {
		return 0
	}
	vp := entry.Contents.GetVersionPaths(nil)
	if !vp.Exists() {
		return 0
	}
	paths := vp.GetPaths()
	if paths == nil {
		return 0
	}
	return len(paths.GetOrZero(pattern))
}

func (f *FrozenPackageJsonInfoCache) Range(fn func(key tspath.Path, meta PackageJsonMeta) bool) {
	if f == nil || f.cache == nil {
		return
	}
	f.cache.Range(func(k tspath.Path, v *packagejson.InfoCacheEntry) bool {
		if v == nil {
			return true
		}
		return fn(k, entryToMeta(v))
	})
}

func (f *FrozenPackageJsonInfoCache) NewResolver(
	host module.ResolutionHost,
	options *core.CompilerOptions,
) *module.Resolver {
	return module.NewResolverWithOptions(host, options, "", "", module.ResolverOptions{
		PackageJsonCache: f.cache,
	})
}
