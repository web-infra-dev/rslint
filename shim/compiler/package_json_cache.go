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
}

// FrozenPackageJsonInfoCache snapshots every package.json lookup cached by a
// compiler.Program during construction (both existing manifests and negative
// lookups) into an immutable lookup table so recovery never reads mutated
// manifests from a live filesystem.
type FrozenPackageJsonInfoCache struct {
	entries       map[tspath.Path]*packagejson.InfoCacheEntry
	currDir       string
	caseSensitive bool
}

func NewFrozenPackageJsonInfoCache(program *compiler.Program) *FrozenPackageJsonInfoCache {
	currDir := program.Host().GetCurrentDirectory()
	caseSensitive := program.Host().FS().UseCaseSensitiveFileNames()
	entries := make(map[tspath.Path]*packagejson.InfoCacheEntry)
	program.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
		if entry != nil {
			entries[key] = entry
		}
		return true
	})
	return &FrozenPackageJsonInfoCache{
		entries:       entries,
		currDir:       currDir,
		caseSensitive: caseSensitive,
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
	}
	return meta
}

func (f *FrozenPackageJsonInfoCache) Lookup(pkgJsonPath tspath.Path) (PackageJsonMeta, bool) {
	if f == nil {
		return PackageJsonMeta{}, false
	}
	entry, ok := f.entries[pkgJsonPath]
	if !ok || entry == nil {
		return PackageJsonMeta{}, false
	}
	return entryToMeta(entry), true
}

func (f *FrozenPackageJsonInfoCache) TypesVersionsSubstCount(pkgJsonPath tspath.Path, pattern string) int {
	if f == nil {
		return 0
	}
	entry := f.entries[pkgJsonPath]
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
	if f == nil {
		return
	}
	for k, v := range f.entries {
		if !fn(k, entryToMeta(v)) {
			return
		}
	}
}

func (f *FrozenPackageJsonInfoCache) NewResolver(
	host module.ResolutionHost,
	options *core.CompilerOptions,
) *module.Resolver {
	cache := packagejson.NewInfoCache(f.currDir, f.caseSensitive)
	for k, v := range f.entries {
		cache.Set(string(k), v)
	}
	return module.NewResolverWithOptions(host, options, "", "", module.ResolverOptions{
		PackageJsonCache: cache,
	})
}
