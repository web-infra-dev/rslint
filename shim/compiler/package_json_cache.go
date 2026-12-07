package compiler

import (
	"unicode/utf8"
	_ "unsafe"

	"github.com/microsoft/TypeScript/tsc/internal/ast"
	"github.com/microsoft/TypeScript/tsc/internal/compiler"
	"github.com/microsoft/TypeScript/tsc/internal/core"
	"github.com/microsoft/TypeScript/tsc/internal/diagnostics"
	"github.com/microsoft/TypeScript/tsc/internal/module"
	"github.com/microsoft/TypeScript/tsc/internal/packagejson"
	"github.com/microsoft/TypeScript/tsc/internal/tspath"
)

//go:linkname fileIncludeReasonToDiagnostic github.com/microsoft/TypeScript/tsc/internal/compiler.(*FileIncludeReason).toDiagnostic
func fileIncludeReasonToDiagnostic(reason *compiler.FileIncludeReason, program *compiler.Program, relativeFileName bool) *ast.Diagnostic

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// HasNonASCIIPackageDirectory reports whether any cached package.json entry in
// program has a non-ASCII PackageDirectory, without allocating a frozen copy of
// the cache. When both the winning target path and all cached package
// directories are pure ASCII, tsgo's UTF-8 byte slicing of SubModuleName is
// guaranteed identical to TypeScript's UTF-16 slicing.
func HasNonASCIIPackageDirectory(program *compiler.Program) bool {
	found := false
	program.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
		if entry != nil && entry.Exists() && (!isASCIIString(entry.PackageDirectory) || !isASCIIString(string(key))) {
			found = true
			return false
		}
		return true
	})
	return found
}

func automaticTypeDirectiveNameFromReason(program *compiler.Program, reason *compiler.FileIncludeReason) (string, bool) {
	if reason == nil {
		return "", false
	}
	diag := fileIncludeReasonToDiagnostic(reason, program, false)
	if diag == nil {
		return "", false
	}
	switch diag.MessageKey() {
	case diagnostics.Entry_point_for_implicit_type_library_0.Key(),
		diagnostics.Entry_point_for_implicit_type_library_0_with_packageId_1.Key(),
		diagnostics.Entry_point_of_type_library_0_specified_in_compilerOptions.Key(),
		diagnostics.Entry_point_of_type_library_0_specified_in_compilerOptions_with_packageId_1.Key():
		args := diag.MessageArgs()
		if len(args) > 0 {
			return args[0], true
		}
	}
	return "", false
}

// AutomaticTypeDirectiveFirstReason reports the automatic type directive name
// that first introduced path into program, if its first include reason was an
// automatic type directive.
func AutomaticTypeDirectiveFirstReason(program *compiler.Program, path tspath.Path) (string, bool) {
	reasons := program.GetIncludeReasons()[path]
	if len(reasons) == 0 {
		return "", false
	}
	return automaticTypeDirectiveNameFromReason(program, reasons[0])
}

// AutomaticTypeDirectiveReasons returns every automatic type directive name
// recorded in program's include reasons for path, in discovery order.
func AutomaticTypeDirectiveReasons(program *compiler.Program, path tspath.Path) []string {
	reasons := program.GetIncludeReasons()[path]
	if len(reasons) == 0 {
		return nil
	}
	var names []string
	for _, reason := range reasons {
		if name, ok := automaticTypeDirectiveNameFromReason(program, reason); ok {
			names = append(names, name)
		}
	}
	return names
}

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
