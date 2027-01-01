package loader

import (
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

type effectiveDirCache struct {
	entries sync.Map // tspath.RootedDirectoryPath -> tspath.RootedDirectoryPath
}

type localModuleResKey struct {
	effectiveDir tspath.RootedDirectoryPath
	moduleName   string
	mode         core.ResolutionMode
}

type singleFlightEntry[V any] struct {
	once sync.Once
	done atomic.Bool
	val  V
	err  error
}

type singleFlightCache[K comparable, V any] struct {
	entries sync.Map // K -> *singleFlightEntry[V]
}

func (c *singleFlightCache[K, V]) getOrCompute(
	key K,
	cloneKey func(K) K,
	compute func() (V, error),
) (V, error) {
	var entry *singleFlightEntry[V]
	if cached, ok := c.entries.Load(key); ok {
		entry = cached.(*singleFlightEntry[V]) //nolint:forcetypeassert // Private map stores only *singleFlightEntry[V].
		if entry.done.Load() {
			return entry.val, entry.err
		}
	} else {
		if cloneKey != nil {
			key = cloneKey(key)
		}
		actual, _ := c.entries.LoadOrStore(key, &singleFlightEntry[V]{})
		entry = actual.(*singleFlightEntry[V]) //nolint:forcetypeassert // Private map stores only *singleFlightEntry[V].
	}
	entry.once.Do(func() {
		defer func() {
			if !entry.done.Load() {
				c.entries.CompareAndDelete(key, entry)
			}
		}()
		entry.val, entry.err = compute()
		if entry.err != nil {
			c.entries.CompareAndDelete(key, entry)
		}
		entry.done.Store(true)
	})
	if !entry.done.Load() {
		return compute()
	}
	return entry.val, entry.err
}

// newProgramModuleResolver wraps TypeScript's per-Program DefaultResolver with
// non-relative ancestor-directory canonicalization and single-flight
// deduplication scoped strictly to one Program. Each Program retains its own
// private packagejson.InfoCache and resolution state, so sibling Programs never
// share mutable caches or manifest entries.
func newProgramModuleResolver(opts module.ResolverOptions) module.Resolver {
	if opts.Host == nil || opts.Host.FS() == nil {
		return module.NewResolver(opts)
	}
	if opts.CompilerOptions != nil && opts.CompilerOptions.TraceResolution.IsTrue() {
		return module.NewResolver(opts)
	}
	if !isNodeLikeModuleResolution(opts.CompilerOptions) {
		return module.NewResolver(opts)
	}
	return &acceleratingModuleResolver{
		inner:           module.NewResolver(opts),
		fs:              opts.Host.FS(),
		typingsLocation: opts.TypingsLocation,
	}
}

type acceleratingModuleResolver struct {
	inner           *module.DefaultResolver
	fs              vfs.FS
	typingsLocation tspath.RootedDirectoryPath
	effectiveDirs   effectiveDirCache
	localCache      singleFlightCache[localModuleResKey, *module.ResolvedModule]
}

var _ module.Resolver = (*acceleratingModuleResolver)(nil)

func (r *acceleratingModuleResolver) BaseDirectory() tspath.RootedDirectoryPath {
	return r.inner.BaseDirectory()
}

func (r *acceleratingModuleResolver) GetResolutionData() *module.ResolutionData {
	return r.inner.GetResolutionData()
}

func (r *acceleratingModuleResolver) ResolveTypeReferenceDirective(
	typeReferenceDirectiveName string,
	containingFile tspath.RootedFilePath,
	resolutionMode core.ResolutionMode,
	redirectedReference module.ResolvedProjectReference,
) (*module.ResolvedTypeReferenceDirective, []module.DiagAndArgs) {
	return r.inner.ResolveTypeReferenceDirective(typeReferenceDirectiveName, containingFile, resolutionMode, redirectedReference)
}

func (r *acceleratingModuleResolver) ResolveModuleName(
	moduleName string,
	containingFile tspath.RootedFilePath,
	resolutionMode core.ResolutionMode,
	redirectedReference module.ResolvedProjectReference,
) (*module.ResolvedModule, []module.DiagAndArgs, error) {
	if hasRedirectedReference(redirectedReference) || !isCanonicalNonRelativeModuleName(moduleName) {
		return r.inner.ResolveModuleName(moduleName, containingFile, resolutionMode, redirectedReference)
	}
	dir := containingFile.Directory()
	if tspath.IsEncodedDynamicFileName(dir.AsString()) {
		return r.inner.ResolveModuleName(moduleName, containingFile, resolutionMode, redirectedReference)
	}
	return r.resolveCanonicalNonRelative(moduleName, dir, resolutionMode)
}

func (r *acceleratingModuleResolver) ResolveModuleNameFromDirectory(
	moduleName string,
	containingDirectory tspath.RootedDirectoryPath,
	resolutionMode core.ResolutionMode,
) (*module.ResolvedModule, []module.DiagAndArgs, error) {
	if !isCanonicalNonRelativeModuleName(moduleName) || tspath.IsEncodedDynamicFileName(containingDirectory.AsString()) {
		return r.inner.ResolveModuleNameFromDirectory(moduleName, containingDirectory, resolutionMode)
	}
	return r.resolveCanonicalNonRelative(moduleName, containingDirectory, resolutionMode)
}

func (r *acceleratingModuleResolver) resolveCanonicalNonRelative(
	moduleName string,
	containingDirectory tspath.RootedDirectoryPath,
	resolutionMode core.ResolutionMode,
) (*module.ResolvedModule, []module.DiagAndArgs, error) {
	effDir := r.effectiveDirs.resolve(r.fs, containingDirectory, r.typingsLocation)
	key := localModuleResKey{
		effectiveDir: effDir,
		moduleName:   moduleName,
		mode:         resolutionMode,
	}
	resolved, err := r.localCache.getOrCompute(
		key,
		func(k localModuleResKey) localModuleResKey {
			k.moduleName = strings.Clone(k.moduleName)
			return k
		},
		func() (*module.ResolvedModule, error) {
			res, _, err := r.inner.ResolveModuleNameFromDirectory(moduleName, effDir, resolutionMode)
			return res, err
		},
	)
	return resolved, nil, err
}

func (c *effectiveDirCache) resolve(
	fs vfs.FS,
	dir tspath.RootedDirectoryPath,
	typingsLocation tspath.RootedDirectoryPath,
) tspath.RootedDirectoryPath {
	if cached, ok := c.entries.Load(dir); ok {
		return cached.(tspath.RootedDirectoryPath) //nolint:forcetypeassert // Private map stores only tspath.RootedDirectoryPath.
	}
	if isEffectiveDirBoundary(fs, dir, typingsLocation) {
		cloned := tspath.RootedDirectoryPath(strings.Clone(dir.AsString()))
		c.entries.Store(cloned, cloned)
		return cloned
	}
	parent := dir.AsPath().Directory()
	if parent == dir {
		cloned := tspath.RootedDirectoryPath(strings.Clone(dir.AsString()))
		c.entries.Store(cloned, cloned)
		return cloned
	}
	result := c.resolve(fs, parent, typingsLocation)
	clonedDir := tspath.RootedDirectoryPath(strings.Clone(dir.AsString()))
	c.entries.Store(clonedDir, result)
	return result
}

func isEffectiveDirBoundary(
	fs vfs.FS,
	dir tspath.RootedDirectoryPath,
	typingsLocation tspath.RootedDirectoryPath,
) bool {
	parent := dir.AsPath().Directory()
	if parent == dir {
		return true
	}
	if typingsLocation != "" && fs.CaseSensitivity().ComparePaths(dir.AsPath(), typingsLocation.AsPath()) == 0 {
		return true
	}
	if tspath.ComparePaths(dir.BaseName(), "node_modules", tspath.CaseInsensitive) == 0 ||
		tspath.ComparePaths(parent.BaseName(), "node_modules", tspath.CaseInsensitive) == 0 {
		return true
	}
	if fs.FileExists(dir.ResolveFile("package.json")) {
		return true
	}
	if fs.DirectoryExists(dir.ResolveDirectory("node_modules")) {
		return true
	}
	return false
}

func isNodeLikeModuleResolution(options *core.CompilerOptions) bool {
	if options == nil || options.ModuleResolution == core.ModuleResolutionKindClassic {
		return false
	}
	switch options.GetModuleResolutionKind() {
	case core.ModuleResolutionKindNode10,
		core.ModuleResolutionKindNode16,
		core.ModuleResolutionKindNodeNext,
		core.ModuleResolutionKindBundler:
		return true
	default:
		return false
	}
}

// hasRedirectedReference reports whether ref carries an active project-reference
// redirect. fileLoader passes a typed-nil *tsoptions.ParsedCommandLine into the
// module.ResolvedProjectReference interface when no redirect applies, which
// compares non-nil as an interface value.
func hasRedirectedReference(ref module.ResolvedProjectReference) bool {
	if ref == nil {
		return false
	}
	if pcl, ok := ref.(*tsoptions.ParsedCommandLine); ok {
		return pcl != nil
	}
	return true
}

func isCanonicalNonRelativeModuleName(moduleName string) bool {
	return moduleName != "" &&
		!tspath.IsExternalModuleNameRelative(moduleName) &&
		!tspath.PathIsRelative(moduleName) &&
		!tspath.IsRootedDiskPath(moduleName) &&
		!tspath.PathIsAbsolute(moduleName)
}
