package programresolver

import (
	"reflect"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
)

// ProgramModuleResolver extends [module.Resolver] with package.json scope
// lookup supported by both [*module.DefaultResolver] and resolvers returned by
// [NewProgramModuleResolver] / [WrapProgramModuleResolver].
type ProgramModuleResolver interface {
	module.Resolver
	GetPackageScopeForPath(directory tspath.RootedDirectoryPath) *packagejson.InfoCacheEntry
}

var (
	_ ProgramModuleResolver = (*module.DefaultResolver)(nil)
	_ ProgramModuleResolver = (*acceleratingModuleResolver)(nil)
)

type effectiveDirCache struct {
	entries sync.Map // tspath.RootedDirectoryPath -> tspath.RootedDirectoryPath
}

type localModuleResKey struct {
	effectiveDir tspath.RootedDirectoryPath
	moduleName   string
	mode         core.ResolutionMode
}

type localModuleResResult struct {
	resolved *module.ResolvedModule
	err      error
}

// NewProgramModuleResolverWithScope wraps TypeScript's per-Program
// DefaultResolver with non-relative ancestor-directory canonicalization and
// single-flight deduplication scoped strictly to one Program, returning the
// stronger [ProgramModuleResolver] interface. Each Program retains its own
// private packagejson.InfoCache and resolution state, so sibling Programs never
// share mutable caches or manifest entries.
func NewProgramModuleResolverWithScope(opts module.ResolverOptions) ProgramModuleResolver {
	if isNilInterface(opts.Host) || isNilInterface(opts.Host.FS()) {
		return nil
	}
	inner := module.NewResolver(opts)
	return WrapProgramModuleResolver(inner, opts.Host.FS(), opts.CompilerOptions, opts.TypingsLocation)
}

// NewProgramModuleResolver adapts [NewProgramModuleResolverWithScope] to the
// exact [compiler.ProgramFactories.CreateModuleResolver] signature.
func NewProgramModuleResolver(opts module.ResolverOptions) module.Resolver {
	return NewProgramModuleResolverWithScope(opts)
}

// WrapProgramModuleResolver wraps an existing [*module.DefaultResolver] with
// non-relative ancestor-directory canonicalization and single-flight
// deduplication when node-like module resolution is active and tracing is off.
func WrapProgramModuleResolver(
	inner *module.DefaultResolver,
	fs vfs.FS,
	options *core.CompilerOptions,
	typingsLocation tspath.RootedDirectoryPath,
) ProgramModuleResolver {
	if inner == nil {
		return nil
	}
	if isNilInterface(fs) {
		return inner
	}
	if options != nil && options.TraceResolution.IsTrue() {
		return inner
	}
	if !isNodeLikeModuleResolution(options) {
		return inner
	}
	return &acceleratingModuleResolver{
		inner:           inner,
		fs:              fs,
		typingsLocation: typingsLocation,
	}
}

type acceleratingModuleResolver struct {
	inner           *module.DefaultResolver
	fs              vfs.FS
	typingsLocation tspath.RootedDirectoryPath
	effectiveDirs   effectiveDirCache
	localCache      singleflight.Map[localModuleResKey, localModuleResResult]
}

var _ module.Resolver = (*acceleratingModuleResolver)(nil)

func (r *acceleratingModuleResolver) BaseDirectory() tspath.RootedDirectoryPath {
	return r.inner.BaseDirectory()
}

func (r *acceleratingModuleResolver) GetResolutionData() *module.ResolutionData {
	return r.inner.GetResolutionData()
}

func (r *acceleratingModuleResolver) GetPackageScopeForPath(directory tspath.RootedDirectoryPath) *packagejson.InfoCacheEntry {
	return r.inner.GetPackageScopeForPath(directory)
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
	if cached, ok := r.localCache.Load(key); ok {
		return cached.resolved, nil, cached.err
	}
	key.moduleName = strings.Clone(key.moduleName)
	res, _ := r.localCache.GetIf(key, func() (localModuleResResult, bool) {
		resolved, _, err := r.inner.ResolveModuleNameFromDirectory(key.moduleName, key.effectiveDir, key.mode)
		return localModuleResResult{resolved: resolved, err: err}, err == nil
	})
	return res.resolved, nil, res.err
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
		cloned := cloneRootedDirectoryPath(dir)
		c.entries.Store(cloned, cloned)
		return cloned
	}
	result := c.resolve(fs, dir.AsPath().Directory(), typingsLocation)
	clonedDir := cloneRootedDirectoryPath(dir)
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

func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

func cloneRootedDirectoryPath(p tspath.RootedDirectoryPath) tspath.RootedDirectoryPath {
	return tspath.RootedDirectoryPath(strings.Clone(p.AsString()))
}
