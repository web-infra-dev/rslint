package program

import (
	"context"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/programresolver"
)

// Program is rslint's immutable facade over one complete source generation.
// Parser, filesystem, package, module-resolution, syntax, and optional type
// services are exposed through one contract. Which private adapter supplies
// them is deliberately not observable outside this package.
//
// Each rebuild creates a new Program. A prepared lint plan binds to that
// exact instance. Per-rule read trackers use distinct facade pointers while
// sharing the same immutable generation.
type Program struct {
	source          sourceBackend
	types           typeBackend
	cache           *derivedCache
	universeCache   *derivedCache
	fsCache         *derivedValueCache
	externalTracker *ExternalReadTracker
}

// SharedFSCache stores immutable pure-FS derived values shared across Programs
// backed by the same immutable filesystem generation (for example, sibling
// tsconfig projects or streamed batches from one load session).
//
// Its zero value is ready to use. Callers must only attach one SharedFSCache
// to Programs observing the same immutable VFS generation; mutating the
// underlying filesystem requires a new SharedFSCache.
type SharedFSCache struct {
	values derivedValueCache
}

// NewSharedFSCache creates an empty generation-scoped cache for pure-FS
// derived queries via CachedByFS.
func NewSharedFSCache() *SharedFSCache {
	return &SharedFSCache{}
}

// WithSharedFSCache returns a shallow Program facade sharing p's source
// generation, type services, derived cache, and universe cache while routing
// pure-FS CachedByFS queries through cache.
func (p *Program) WithSharedFSCache(cache *SharedFSCache) *Program {
	if !p.IsValid() || cache == nil {
		return p
	}
	view := *p
	view.fsCache = &cache.values
	return &view
}

// WithExternalReadTracker returns a shallow Program facade sharing p's source
// generation, type services, and derived cache while recording external
// filesystem, package, module-resolution, and cross-file queries in tracker.
func (p *Program) WithExternalReadTracker(tracker *ExternalReadTracker) *Program {
	if !p.IsValid() || tracker == nil {
		return p
	}
	view := *p
	view.externalTracker = tracker
	return &view
}

// ObserveRuleAccess makes the whole source universe a dependency as soon as
// a rule obtains it, including when a new query has no explicit read hook.
func (p *Program) ObserveRuleAccess() {
	if p != nil && p.externalTracker != nil {
		p.externalTracker.program.Store(true)
	}
}

func (p *Program) noteExternalFSRead() {
	if p != nil && p.externalTracker != nil {
		p.externalTracker.externalFS.Add(1)
	}
}

// ProjectKey identifies a loader's validated metadata generation and the
// immutable parsed command line that supplied roots, options and diagnostics.
// Equal keys still require the same ordered source files. The zero value
// grants no reuse. Keeping the key never keeps the config or host alive.
type ProjectKey struct {
	generation *byte
	config     weak.Pointer[tsoptions.ParsedCommandLine]
}

func (p *Program) ProjectKey() ProjectKey {
	if !p.IsValid() {
		return ProjectKey{}
	}
	return p.cache.projectKey
}

// sourceBackend is the private Adapter side of the facade. It intentionally
// contains only source-generation capabilities; lint selection, rule config,
// checker eligibility, type-check policy, diagnostics delivery, and fixes
// belong to the lint plan or its caller.
type sourceBackend interface {
	sourceFiles() []*ast.SourceFile
	rootFileNames() []string
	firstPartySourceFiles(p *Program) []*ast.SourceFile
	ownsSourceFile(file *ast.SourceFile) bool
	compilerOptions() *core.CompilerOptions
	fileSystem() vfs.FS
	workingDirectory() string
	defaultLibraryPath() string
	nearestPackageJSONDirectory(directory string) string
	fileExists(path string) bool
	modeForUsageLocation(sourceFile ast.HasFileName, location *ast.StringLiteralLike) core.ResolutionMode
	resolvedModule(sourceFile ast.HasFileName, moduleName string, mode core.ResolutionMode) *module.ResolvedModule
	resolveModuleName(moduleName string, containingFile string, mode core.ResolutionMode, redirect module.ResolvedProjectReference) *module.ResolvedModule
	resolutionRedirect(file *ast.SourceFile) (module.ResolvedProjectReference, string)
	resolutionFS() vfs.FS
	sourceFileForResolvedModule(fileName string) *ast.SourceFile
	sourceFile(fileName string) *ast.SourceFile
	sourceFileByPath(path tspath.PathKey) *ast.SourceFile
	knownSourceFileName(fileName string) string
	sourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData
	syntacticDiagnostics(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic
	isSourceFileDefaultLibrary(file *ast.SourceFile) bool
	isSourceFileFromExternalLibrary(file *ast.SourceFile) bool
	contentMapperExtensions() []string
	contentMapperResolution(redirect module.ResolvedProjectReference) *module.ContentMapperResolution
	packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.PathKey][]string
	sourceFilePackageNames() []PackageNameEntry
	packageNames(getSourceFile func(string) *ast.SourceFile) (map[tspath.PathKey][]string, []PackageNameEntry)
	universeFiles() []ModuleFileIdentity
	hasUniverseFile(path tspath.PathKey) bool
	universeFileView(p *Program, path tspath.PathKey, ownedFile *ast.SourceFile) (UniverseFileView, bool)
	universeTargetForPath(resolvedPath string) (ResolvedModuleTarget, bool)
	universeFileNameByPath(path tspath.PathKey) string
}

// typeBackend is an optional private capability adapter. Its absence is not a
// backend kind exposed to callers: the public facade simply cannot provide a
// checker or program-wide type diagnostics for that source generation.
type typeBackend interface {
	CompilerQueries
	typeCheckerForFile(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func())
	typeCheckerForFileExclusive(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func())
	noEmitDiagnostics(ctx context.Context, maxWorkers int) []*ast.Diagnostic
	hasReclaimableCheckerPool() bool
	configuredCheckerCount() int
	checkerSlotForFile(file *ast.SourceFile) (int, bool)
	configureReclaimableTargets(targetCount int, targetPaths []string)
	shrinkCheckersAfterNative(anchor *ast.SourceFile) (int, int)
	enableNativeShardReclamation()
	reclaimNativeShardChecker(file *ast.SourceFile) bool
}

type compilerBackend struct {
	raw              *compiler.Program
	cache            *derivedCache
	resolutionFSOnce sync.Once
	resFS            vfs.FS
	resolverOnce     sync.Once
	resolver         programresolver.ProgramModuleResolver
}

func tryToRootedPath(rawPath string, cwd tspath.RootedDirectoryPath) (tspath.RootedPath, bool) {
	if rawPath == "" {
		return "", false
	}
	if tspath.PathIsAbsolute(rawPath) {
		return tspath.TryRootedPathFromAbsolute(rawPath)
	}
	if cwd == "" {
		return "", false
	}
	return tspath.TryRootedPathFromAbsolute(tspath.GetNormalizedAbsolutePath(rawPath, cwd))
}

func tryToRootedFilePath(rawPath string, cwd tspath.RootedDirectoryPath) (tspath.RootedFilePath, bool) {
	p, ok := tryToRootedPath(rawPath, cwd)
	return tspath.RootedFilePathFromPath(p), ok
}

func tryToRootedDirectoryPath(rawPath string, cwd tspath.RootedDirectoryPath) (tspath.RootedDirectoryPath, bool) {
	p, ok := tryToRootedPath(rawPath, cwd)
	return tspath.RootedDirectoryPathFromPath(p), ok
}

// IsValid reports whether Program was created by this package. The zero value
// is invalid and is rejected at linter boundaries before callbacks run.
func (p *Program) IsValid() bool {
	return p != nil && p.source != nil && p.cache != nil
}

// NewFromCompiler adapts a ts-go Program into rslint's Program facade. The
// constructor name describes assembly only; consumers cannot recover or test
// which adapter backs the returned Program. Derived caches remain shared for
// the raw generation's lifetime, including gaps between temporary facades.
func NewFromCompiler(raw *compiler.Program) *Program {
	if raw == nil {
		return nil
	}
	cache := cacheForCompiler(raw)
	backend := &compilerBackend{raw: raw, cache: cache}
	return &Program{source: backend, types: backend, cache: cache}
}

// NewSourceOnlyFromCompiler adapts a ts-go Program into a source-only rslint
// Program facade without checker or program-diagnostics capabilities. Callers
// use this when a compiler container holds a standalone fallback document (for
// example LSP hasTypeInfo=false) so neither native rules nor plugins borrow
// type services from it.
func NewSourceOnlyFromCompiler(raw *compiler.Program) *Program {
	if raw == nil {
		return nil
	}
	cache := cacheForCompiler(raw)
	backend := &compilerBackend{raw: raw, cache: cache}
	return &Program{source: backend, cache: cache}
}

// NewFromCompilers adapts programs in stable input order.
func NewFromCompilers(rawPrograms []*compiler.Program) []*Program {
	programs := make([]*Program, len(rawPrograms))
	for index, raw := range rawPrograms {
		programs[index] = NewFromCompiler(raw)
	}
	return programs
}

// NewOwnedFromCompilers adapts freshly constructed compiler generations for a
// load pass that retains their complete facade set. The facades own derived
// caches directly; duplicate raw inputs share a cache within this call, while
// separate calls create independent caches. The caller must reuse these
// facades for this load pass rather than adapting their raw inputs again.
// Callers that reuse raw generations across facade lifetimes use NewFromCompiler.
func NewOwnedFromCompilers(rawPrograms []*compiler.Program) []*Program {
	return NewOwnedFromProjectPlan(rawPrograms, nil)
}

// NewOwnedFromProjectPlan lets the loader certify the immutable filesystem
// inputs of a reusable project plan at construction time. Referenced projects,
// content mappers and wildcard type discovery introduce additional config,
// mapping or directory inputs outside the parsed command line. Files dropped
// by package ID deduplication can still change other files' dependency depth.
func NewOwnedFromProjectPlan(rawPrograms []*compiler.Program, generation *byte) []*Program {
	return NewOwnedFromProjectPlanWithSharedFSCache(rawPrograms, generation, nil)
}

// NewOwnedFromProjectPlanWithSharedFSCache behaves like NewOwnedFromProjectPlan
// and, when sharedFSCache is non-nil, attaches sharedFSCache directly to every
// created facade without allocating per-VFS derivedValueCache entries or
// performing a follow-up shallow Program copy via WithSharedFSCache.
func NewOwnedFromProjectPlanWithSharedFSCache(
	rawPrograms []*compiler.Program,
	generation *byte,
	sharedFSCache *SharedFSCache,
) []*Program {
	programs := make([]*Program, len(rawPrograms))
	caches := make(map[*compiler.Program]*derivedCache, len(rawPrograms))
	var fsCaches map[vfs.FS]*derivedValueCache
	if sharedFSCache == nil && len(rawPrograms) > 1 {
		fsCaches = make(map[vfs.FS]*derivedValueCache, 1)
	}
	for index, raw := range rawPrograms {
		if raw == nil {
			continue
		}
		cache := caches[raw]
		if cache == nil {
			cache = &derivedCache{}
			if generation != nil {
				config := raw.CommandLine()
				if len(config.ProjectReferences()) == 0 && len(config.ContentMapperExtensions()) == 0 &&
					!config.CompilerOptions().UsesWildcardTypes() && len(raw.DuplicateSourceFiles()) == 0 {
					cache.projectKey = ProjectKey{generation: generation, config: weak.Make(config)}
				}
			}
			caches[raw] = cache
		}
		var fsCache *derivedValueCache
		if sharedFSCache != nil {
			fsCache = &sharedFSCache.values
		} else if fsCaches != nil {
			if host := raw.Host(); !isNilInterface(host) {
				if fsys := host.FS(); !isNilInterface(fsys) && isComparableInterfaceValue(fsys) {
					fsCache = fsCaches[fsys]
					if fsCache == nil {
						fsCache = &derivedValueCache{}
						fsCaches[fsys] = fsCache
					}
				}
			}
		}
		backend := &compilerBackend{raw: raw, cache: cache}
		programs[index] = &Program{source: backend, types: backend, cache: cache, fsCache: fsCache}
	}
	return programs
}

// SourceFiles returns the complete immutable source universe in stable order.
// The returned slice and ASTs are read-only for the Program's lifetime.
func (p *Program) SourceFiles() []*ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	return p.source.sourceFiles()
}

// RootFileNames returns the source roots that define ownership. Dependencies
// present only because resolution loaded them are not roots.
func (p *Program) RootFileNames() []string {
	if !p.IsValid() {
		return nil
	}
	return p.source.rootFileNames()
}

// OwnsSourceFile reports whether file is the exact AST generation exposed by
// this Program.
func (p *Program) OwnsSourceFile(file *ast.SourceFile) bool {
	return p.IsValid() && file != nil && p.source.ownsSourceFile(file)
}

// ownsSourceReference accepts the small HasFileName contract used by ts-go's
// resolution helpers while preserving Program generation identity whenever
// the concrete value is a SourceFile. A same-path AST from another parse must
// never borrow this Program's cached module answers.
func (p *Program) ownsSourceReference(source ast.HasFileName) bool {
	if !p.IsValid() || source == nil {
		return false
	}
	if file, ok := source.(*ast.SourceFile); ok {
		return p.OwnsSourceFile(file)
	}
	file := p.lookupSourceFileRaw(source.FileName().AsString())
	return file != nil && file.PathKey() == source.PathKey()
}

func (p *Program) Options() *core.CompilerOptions {
	if !p.IsValid() {
		return nil
	}
	return p.source.compilerOptions()
}

// ResolutionProjectFor returns the effective project-reference redirect,
// compiler options, and containing filename for sourceFile, matching
// TypeScript's own file loader when linting files from referenced projects.
func (p *Program) ResolutionProjectFor(sourceFile *ast.SourceFile) (module.ResolvedProjectReference, *core.CompilerOptions, string) {
	if !p.IsValid() || sourceFile == nil {
		return nil, nil, ""
	}
	p.noteExternalFSRead()
	redirect, fileName := p.source.resolutionRedirect(sourceFile)
	return redirect, module.GetCompilerOptionsWithRedirect(p.source.compilerOptions(), redirect), fileName
}

// ContentMapperExtensions returns any extra extensions configured by content
// mappers for module resolution.
func (p *Program) ContentMapperExtensions() []string {
	if !p.IsValid() {
		return nil
	}
	return p.source.contentMapperExtensions()
}

// ContentMapperResolutionFor returns the complete content-mapper module
// resolution configuration (extensions, include-honoring file matcher, and
// referenced projects' mapped sources) for redirect, or for the root project
// when redirect is nil. The returned value holds no reference to *compiler.Program.
func (p *Program) ContentMapperResolutionFor(redirect module.ResolvedProjectReference) *module.ContentMapperResolution {
	if !p.IsValid() {
		return nil
	}
	return p.source.contentMapperResolution(redirect)
}

func (p *Program) FS() vfs.FS {
	if !p.IsValid() {
		return nil
	}
	p.noteExternalFSRead()
	return p.source.fileSystem()
}

// CaseSensitivity returns the host filesystem's case sensitivity without
// recording an external filesystem read. Like CurrentDirectory and Options, it
// is an immutable property of the Program host rather than a file probe.
func (p *Program) CaseSensitivity() tspath.CaseSensitivity {
	if !p.IsValid() {
		return tspath.CaseSensitive
	}
	if fsys := p.source.fileSystem(); fsys != nil {
		return fsys.CaseSensitivity()
	}
	return tspath.CaseSensitive
}

func (p *Program) CurrentDirectory() string {
	if !p.IsValid() {
		return ""
	}
	return p.source.workingDirectory()
}

func (p *Program) DefaultLibraryPath() string {
	if !p.IsValid() {
		return ""
	}
	return p.source.defaultLibraryPath()
}

func (p *Program) NearestPackageJSONDirectory(directory string) string {
	if !p.IsValid() {
		return ""
	}
	p.noteExternalFSRead()
	return p.source.nearestPackageJSONDirectory(directory)
}

func (p *Program) FileExists(path string) bool {
	if !p.IsValid() {
		return false
	}
	p.noteExternalFSRead()
	return p.source.fileExists(path)
}

func (p *Program) GetModeForUsageLocation(sourceFile ast.HasFileName, location *ast.StringLiteralLike) core.ResolutionMode {
	if !p.ownsSourceReference(sourceFile) {
		return core.ResolutionModeNone
	}
	return p.source.modeForUsageLocation(sourceFile, location)
}

func (p *Program) GetResolvedModule(sourceFile ast.HasFileName, moduleName string, mode core.ResolutionMode) *module.ResolvedModule {
	if !p.ownsSourceReference(sourceFile) {
		return nil
	}
	p.noteExternalFSRead()
	return p.source.resolvedModule(sourceFile, moduleName, mode)
}

func (p *Program) GetResolvedModuleFromModuleSpecifier(sourceFile ast.HasFileName, specifier *ast.StringLiteralLike) *module.ResolvedModule {
	if !p.IsValid() || sourceFile == nil || specifier == nil {
		return nil
	}
	mode := p.GetModeForUsageLocation(sourceFile, specifier)
	return p.GetResolvedModule(sourceFile, specifier.Text(), mode)
}

func (p *Program) ResolveModuleName(moduleName string, containingFile string, mode core.ResolutionMode) *module.ResolvedModule {
	if !p.IsValid() {
		return nil
	}
	p.noteExternalFSRead()
	var redirect module.ResolvedProjectReference
	if sf := p.GetSourceFile(containingFile); sf != nil {
		var resolvedContaining string
		redirect, _, resolvedContaining = p.ResolutionProjectFor(sf)
		if resolvedContaining != "" {
			containingFile = resolvedContaining
		}
	}
	return p.source.resolveModuleName(moduleName, containingFile, mode, redirect)
}

func (p *Program) GetSourceFileForResolvedModule(fileName string) *ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	p.noteExternalFSRead()
	if file := p.source.sourceFileByPath(tspath.PathKey(fileName)); file != nil {
		return file
	}
	if cached, ok := p.cache.resolvedModuleFiles.Load(fileName); ok {
		file, _ := cached.(*ast.SourceFile)
		return file
	}
	file := p.source.sourceFileForResolvedModule(fileName)
	p.cache.resolvedModuleFiles.Store(strings.Clone(fileName), file)
	return file
}

func (p *Program) GetSourceFile(fileName string) *ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	return p.lookupSourceFileRaw(fileName)
}

func (p *Program) lookupSourceFileRaw(fileName string) *ast.SourceFile {
	if file := p.source.sourceFileByPath(tspath.PathKey(fileName)); file != nil {
		return file
	}
	return p.source.sourceFile(fileName)
}

func (p *Program) SourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData {
	if !p.OwnsSourceFile(file) {
		return ast.SourceFileMetaData{}
	}
	return p.source.sourceFileMetadata(file)
}

// SyntacticDiagnostics returns the complete syntax diagnostics for file under
// the same options and source host that produced its AST.
func (p *Program) SyntacticDiagnostics(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic {
	if !p.OwnsSourceFile(file) {
		return nil
	}
	return p.source.syntacticDiagnostics(ctx, file)
}

// CanProvideTypeChecker reports a source capability, not lint eligibility.
// The lint plan independently decides whether one file may run a type-aware
// rule; callers must never infer policy from this method.
func (p *Program) CanProvideTypeChecker(file *ast.SourceFile) bool {
	return p.IsValid() && p.types != nil && p.OwnsSourceFile(file)
}

// CanProvideProgramDiagnostics reports whether this source generation can run
// a complete tsc-style no-emit diagnostic pass. Callers use this capability to
// coordinate diagnostic ownership; it does not reveal how the Program was
// constructed and does not grant per-file rule eligibility.
func (p *Program) CanProvideProgramDiagnostics() bool {
	return p.IsValid() && p.types != nil
}

// TypeCheckerForFile acquires a checker when the source generation can provide
// one. The returned release function is always safe to call.
func (p *Program) TypeCheckerForFile(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	if !p.CanProvideTypeChecker(file) {
		return nil, func() {}
	}
	return p.types.typeCheckerForFile(ctx, file)
}

func (p *Program) TypeCheckerForFileExclusive(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	if !p.CanProvideTypeChecker(file) {
		return nil, func() {}
	}
	return p.types.typeCheckerForFileExclusive(ctx, file)
}

// HasReclaimableCheckerPool reports whether p owns a one-shot reclaimable
// checker pool whose planned size and post-native shrinking may drive pipeline
// scheduling.
func (p *Program) HasReclaimableCheckerPool() bool {
	return p.IsValid() && p.types != nil && p.types.hasReclaimableCheckerPool()
}

// ConfigureReclaimableTargets updates the planned checker count and target
// partition paths of an uninitialized reclaimable checker pool once exact
// project-to-target bindings have been resolved.
func (p *Program) ConfigureReclaimableTargets(targetCount int, targetPaths []string) {
	if p.IsValid() && p.types != nil {
		p.types.configureReclaimableTargets(targetCount, targetPaths)
	}
}

// ConfiguredCheckerCount returns the active or planned checker-pool size for p
// without eagerly instantiating checkers.
func (p *Program) ConfiguredCheckerCount() int {
	if !p.IsValid() || p.types == nil {
		return 0
	}
	return p.types.configuredCheckerCount()
}

// CheckerSlotForFile returns the precomputed checker shard slot index for file
// when p's checker pool supports lock-free slot lookup without materializing
// checker instances (reporting ok == false for non-reclaimable pools).
func (p *Program) CheckerSlotForFile(file *ast.SourceFile) (int, bool) {
	if !p.CanProvideTypeChecker(file) {
		return 0, false
	}
	return p.types.checkerSlotForFile(file)
}

// ShrinkCheckersAfterNative retains only anchor's checker when p uses a
// reclaimable one-shot checker pool, releasing extra checker instances for GC
// before single-anchor plugin type-service sessions execute. It returns the
// number of checker slots dropped and the number of materialized checker
// instances actually released.
func (p *Program) ShrinkCheckersAfterNative(anchor *ast.SourceFile) (slotsDropped int, materializedDropped int) {
	if p.IsValid() && p.types != nil {
		return p.types.shrinkCheckersAfterNative(anchor)
	}
	return 0, 0
}

// EnableNativeShardReclamation opts a reclaimable one-shot checker pool into
// dropping each native lint shard's checker as soon as that shard finishes its
// final file on pure-native observations.
func (p *Program) EnableNativeShardReclamation() {
	if p.IsValid() && p.types != nil {
		p.types.enableNativeShardReclamation()
	}
}

// ReclaimNativeShardChecker drops the checker associated with file when native
// shard reclamation is enabled on p's reclaimable checker pool, reporting
// whether a live checker was actually reclaimed.
func (p *Program) ReclaimNativeShardChecker(file *ast.SourceFile) bool {
	if p.IsValid() && p.types != nil {
		return p.types.reclaimNativeShardChecker(file)
	}
	return false
}

// NoEmitDiagnostics returns program-wide type diagnostics when this source
// generation supports them. An unavailable capability produces no diagnostics.
// The first complete (non-canceled) result is cached for this immutable
// generation so repeated runs reusing the same Program or LintPlan return
// stable diagnostics even after lint rules query the shared checker.
func (p *Program) NoEmitDiagnostics(ctx context.Context) []*ast.Diagnostic {
	return p.NoEmitDiagnosticsWithWorkers(ctx, 0)
}

// NoEmitDiagnosticsWithWorkers behaves like NoEmitDiagnostics while capping
// parallel checker prewarming and grouped file diagnostic workers to maxWorkers
// when maxWorkers > 0 (0 leaves worker concurrency unbounded).
func (p *Program) NoEmitDiagnosticsWithWorkers(ctx context.Context, maxWorkers int) []*ast.Diagnostic {
	p.noteExternalFSRead()
	if !p.IsValid() || p.types == nil {
		return nil
	}
	var done <-chan struct{}
	if ctx != nil {
		if ctx.Err() != nil {
			return nil
		}
		done = ctx.Done()
	}
	if p.cache.noEmitReady.Load() {
		return slices.Clone(p.cache.noEmitDiags)
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			return nil
		}
		p.cache.noEmitMu.Lock()
		if p.cache.noEmitReady.Load() {
			diags := slices.Clone(p.cache.noEmitDiags)
			p.cache.noEmitMu.Unlock()
			return diags
		}
		wait := p.cache.noEmitActive
		if wait == nil {
			wait = make(chan struct{})
			p.cache.noEmitActive = wait
			p.cache.noEmitMu.Unlock()

			completed := false
			var diags []*ast.Diagnostic
			defer func() {
				p.cache.noEmitMu.Lock()
				if completed {
					p.cache.noEmitDiags = slices.Clone(diags)
					p.cache.noEmitReady.Store(true)
				}
				p.cache.noEmitActive = nil
				close(wait)
				p.cache.noEmitMu.Unlock()
			}()

			diags = p.types.noEmitDiagnostics(ctx, maxWorkers)
			if ctx != nil && ctx.Err() != nil {
				return nil
			}
			completed = true
			return diags
		}
		p.cache.noEmitMu.Unlock()

		select {
		case <-wait:
		case <-done:
			return nil
		}
	}
}

// IsSourceFileDefaultLibrary answers against the source generation's compiler
// options and host without exposing its private adapter.
func (p *Program) IsSourceFileDefaultLibrary(file *ast.SourceFile) bool {
	if !p.OwnsSourceFile(file) || !file.IsDeclarationFile {
		return false
	}
	return p.isOwnedSourceFileDefaultLibrary(file)
}

func (p *Program) isOwnedSourceFileDefaultLibrary(file *ast.SourceFile) bool {
	if !file.IsDeclarationFile {
		return false
	}
	if p.source.isSourceFileDefaultLibrary(file) {
		return true
	}
	p.cache.defaultLibOnce.Do(func() {
		options := p.Options()
		fs := p.source.fileSystem()
		if options == nil || options.NoLib.IsTrue() || fs == nil {
			return
		}
		cwd, _ := tryToRootedDirectoryPath(p.CurrentDirectory(), "")
		caseSensitivity := fs.CaseSensitivity()
		defaultLibDir := p.DefaultLibraryPath()
		if options.Lib == nil {
			lib := tspath.CombinePaths(defaultLibDir, tsoptions.GetDefaultLibFileName(options))
			if rooted, ok := tryToRootedPath(lib, cwd); ok {
				p.cache.defaultLibPaths = map[tspath.PathKey]struct{}{
					caseSensitivity.PathKey(rooted): {},
				}
			}
			return
		}
		paths := make(map[tspath.PathKey]struct{}, len(options.Lib))
		for _, library := range options.Lib {
			if name, ok := tsoptions.GetLibFileName(library); ok {
				lib := tspath.CombinePaths(defaultLibDir, name)
				if rooted, ok := tryToRootedPath(lib, cwd); ok {
					paths[caseSensitivity.PathKey(rooted)] = struct{}{}
				}
			}
		}
		if len(paths) > 0 {
			p.cache.defaultLibPaths = paths
		}
	})
	_, ok := p.cache.defaultLibPaths[file.PathKey()]
	return ok
}

// NonDefaultLibrarySourceFileCount returns the number of source files in p
// that are not bundled default libraries, caching the result for p's source
// generation so repeated admission checks pay O(1) with zero allocations.
func (p *Program) NonDefaultLibrarySourceFileCount() int {
	if !p.IsValid() {
		return 0
	}
	if cached := p.cache.nonDefaultLibCount.Load(); cached > 0 {
		return int(cached - 1)
	}
	count := 0
	for _, sf := range p.source.sourceFiles() {
		if sf == nil || !p.isOwnedSourceFileDefaultLibrary(sf) {
			count++
		}
	}
	p.cache.nonDefaultLibCount.Store(int32(count + 1))
	return count
}

// NonDefaultLibrarySourceFiles returns all non-default-library source files in
// p (both first-party files and external/imported .d.ts files) in stable
// SourceFiles order so admission tracks shared ASTs across Programs while
// pricing each Program's complete non-default-library graph consistently with
// NonDefaultLibrarySourceFileCount.
func (p *Program) NonDefaultLibrarySourceFiles() []*ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	all := p.source.sourceFiles()
	if len(all) == 0 {
		return nil
	}
	out := make([]*ast.SourceFile, 0, len(all))
	for _, sf := range all {
		if sf == nil || p.isOwnedSourceFileDefaultLibrary(sf) {
			continue
		}
		out = append(out, sf)
	}
	if p.cache.nonDefaultLibCount.Load() == 0 {
		p.cache.nonDefaultLibCount.Store(int32(len(out) + 1))
	}
	return out
}

// FirstPartySourceFiles returns all non-default-library, non-external-library
// implementation source files in p plus any first-party declaration files that
// are direct roots of p, pricing both implementation graphs and declaration-only
// projects accurately without inflating consumers of emitted workspace .d.ts outputs.
func (p *Program) FirstPartySourceFiles() []*ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	return p.source.firstPartySourceFiles(p)
}

func (p *Program) lookupRootSourceFile(fileName string) *ast.SourceFile {
	if file := p.source.sourceFileByPath(tspath.PathKey(fileName)); file != nil {
		return file
	}
	return p.source.sourceFileForResolvedModule(fileName)
}

func (p *Program) resolveRootSourceFile(root string, extraExtensions []string) *ast.SourceFile {
	cwd, _ := tryToRootedDirectoryPath(p.CurrentDirectory(), "")
	absPath := tspath.GetNormalizedAbsolutePath(root, cwd)
	if tspath.HasExtension(absPath) {
		return p.lookupRootSourceFile(absPath)
	}
	options := p.Options()
	if options != nil && options.AllowNonTsExtensions.IsTrue() {
		if p.source.fileExists(absPath) {
			return p.lookupRootSourceFile(absPath)
		}
		return nil
	}
	supported := tsoptions.GetSupportedExtensions(options, extraExtensions)
	if len(supported) > 0 {
		for _, ext := range supported[0] {
			candidate := absPath + ext
			if p.source.fileExists(candidate) {
				return p.lookupRootSourceFile(candidate)
			}
		}
	}
	return p.lookupRootSourceFile(absPath)
}

func (p *Program) IsSourceFileFromExternalLibrary(file *ast.SourceFile) bool {
	return p.OwnsSourceFile(file) && p.source.isSourceFileFromExternalLibrary(file)
}

// PackageNameEntry maps a canonical source file path (including redirected
// duplicate package installs) to its npm package name in discovery order.
type PackageNameEntry struct {
	Path tspath.PathKey
	Name string
}

// PackageNamesForSourceFile returns package identities reconstructed from the
// source generation's module and type-reference resolution caches.
func (p *Program) PackageNamesForSourceFile(file *ast.SourceFile) []string {
	if !p.OwnsSourceFile(file) {
		return nil
	}
	p.noteExternalFSRead()
	if p.cache.pkgNamesByFileDone.Load() {
		return p.cache.pkgNamesByFile[file.PathKey()]
	}
	p.cache.pkgNamesMu.Lock()
	if !p.cache.pkgNamesByFileDone.Load() {
		p.cache.pkgNamesByFile = p.source.packageNamesBySourceFile(p.GetSourceFileForResolvedModule)
		p.cache.pkgNamesByFileDone.Store(true)
	}
	names := p.cache.pkgNamesByFile
	p.cache.pkgNamesMu.Unlock()
	return names[file.PathKey()]
}

// SourceFilePackageNames returns canonical-path-to-package-name mappings in
// program discovery order (matching TypeScript's sourceFileToPackageName),
// preserving redirected duplicate package installs alongside retained files.
func (p *Program) SourceFilePackageNames() []PackageNameEntry {
	if !p.IsValid() {
		return nil
	}
	p.noteExternalFSRead()
	if p.cache.pkgNamesOrderDone.Load() {
		return p.cache.pkgNamesOrder
	}
	p.cache.pkgNamesMu.Lock()
	if !p.cache.pkgNamesOrderDone.Load() {
		p.cache.pkgNamesOrder = p.source.sourceFilePackageNames()
		p.cache.pkgNamesOrderDone.Store(true)
	}
	entries := p.cache.pkgNamesOrder
	p.cache.pkgNamesMu.Unlock()
	return entries
}

// PackageNames returns both per-source-file package identities and ordered
// canonical-path package entries, sharing a single package.json cache lookup
// when neither projection has been materialized yet.
// The returned map and slices are shared read-only cached views owned by this
// Program generation and must not be mutated by callers.
func (p *Program) PackageNames() (map[tspath.PathKey][]string, []PackageNameEntry) {
	if !p.IsValid() {
		return nil, nil
	}
	p.noteExternalFSRead()
	if p.cache.pkgNamesByFileDone.Load() && p.cache.pkgNamesOrderDone.Load() {
		return p.cache.pkgNamesByFile, p.cache.pkgNamesOrder
	}
	p.cache.pkgNamesMu.Lock()
	byFileDone := p.cache.pkgNamesByFileDone.Load()
	orderDone := p.cache.pkgNamesOrderDone.Load()
	switch {
	case !byFileDone && !orderDone:
		byFile, ordered := p.source.packageNames(p.GetSourceFileForResolvedModule)
		p.cache.pkgNamesByFile = byFile
		p.cache.pkgNamesOrder = ordered
		p.cache.pkgNamesByFileDone.Store(true)
		p.cache.pkgNamesOrderDone.Store(true)
	case !byFileDone:
		p.cache.pkgNamesByFile = p.source.packageNamesBySourceFile(p.GetSourceFileForResolvedModule)
		p.cache.pkgNamesByFileDone.Store(true)
	case !orderDone:
		p.cache.pkgNamesOrder = p.source.sourceFilePackageNames()
		p.cache.pkgNamesOrderDone.Store(true)
	}
	byFile, ordered := p.cache.pkgNamesByFile, p.cache.pkgNamesOrder
	p.cache.pkgNamesMu.Unlock()
	return byFile, ordered
}

func (b *compilerBackend) getResolver() programresolver.ProgramModuleResolver {
	b.resolverOnce.Do(func() {
		inner := compiler.Program_newResolver(b.raw)
		b.resolver = programresolver.WrapProgramModuleResolver(inner, b.resolutionFS(), b.raw.Options(), "")
	})
	return b.resolver
}

func (b *compilerBackend) sourceFiles() []*ast.SourceFile { return b.raw.SourceFiles() }
func (b *compilerBackend) rootFileNames() []string {
	rawNames := b.raw.CommandLine().FileNames()
	names := make([]string, len(rawNames))
	for i, name := range rawNames {
		names[i] = name.AsString()
	}
	return names
}
func (b *compilerBackend) firstPartySourceFiles(p *Program) []*ast.SourceFile {
	all := b.raw.SourceFiles()
	cmd := b.raw.CommandLine()
	capHint := 0
	if cmd != nil {
		capHint = min(len(all), len(cmd.FileNames()))
	}
	out := make([]*ast.SourceFile, 0, capHint)
	var (
		filePaths      *collections.Set[tspath.PathKey]
		filePathsInit  bool
		hasProjectRefs bool
		fallbackBuilt  bool
		fallbackRoots  map[*ast.SourceFile]struct{}
	)
	for _, sf := range all {
		if sf == nil || p.isOwnedSourceFileDefaultLibrary(sf) || b.raw.IsSourceFileFromExternalLibrary(sf) {
			continue
		}
		if sf.IsDeclarationFile {
			if cmd == nil {
				continue
			}
			if !filePathsInit {
				filePathsInit = true
				filePaths = cmd.FilePaths()
				hasProjectRefs = len(cmd.ProjectReferences()) > 0
			}
			isRoot := filePaths != nil && filePaths.Has(sf.PathKey())
			if !isRoot && filePaths != nil {
				for _, target := range b.raw.GetRedirectTargets(sf.PathKey()) {
					if filePaths.Has(b.raw.PathKeyForFileName(target)) {
						isRoot = true
						break
					}
				}
			}
			if !isRoot && hasProjectRefs && filePaths != nil {
				if src := b.raw.GetSourceOfProjectReferenceIfOutputIncluded(sf); src != "" && src != sf.FileName() {
					isRoot = filePaths.Has(b.raw.PathKeyForFileName(src))
				}
			}
			if !isRoot {
				if !fallbackBuilt {
					fallbackBuilt = true
					rawNames := cmd.FileNames()
					var extraExtensions []string
					var extraLoaded bool
					for _, r := range rawNames {
						rawStr := r.AsString()
						if tspath.HasExtension(rawStr) && (!hasProjectRefs || b.raw.GetProjectReferenceFromSource(b.raw.PathKeyForFileName(r)) == nil) {
							continue
						}
						if !extraLoaded {
							extraExtensions = b.contentMapperExtensions()
							extraLoaded = true
						}
						if resolved := p.resolveRootSourceFile(rawStr, extraExtensions); resolved != nil {
							if fallbackRoots == nil {
								fallbackRoots = make(map[*ast.SourceFile]struct{})
							}
							fallbackRoots[resolved] = struct{}{}
						}
					}
				}
				_, isRoot = fallbackRoots[sf]
			}
			if !isRoot {
				continue
			}
		}
		out = append(out, sf)
	}
	return out
}
func (b *compilerBackend) ownsSourceFile(file *ast.SourceFile) bool {
	return b.raw.GetSourceFileByPath(file.PathKey()) == file
}
func (b *compilerBackend) compilerOptions() *core.CompilerOptions { return b.raw.Options() }
func (b *compilerBackend) fileSystem() vfs.FS                     { return b.raw.Host().FS() }
func (b *compilerBackend) workingDirectory() string               { return b.raw.GetCurrentDirectory().AsString() }
func (b *compilerBackend) defaultLibraryPath() string {
	return b.raw.Host().DefaultLibraryPath().AsString()
}
func (b *compilerBackend) nearestPackageJSONDirectory(directory string) string {
	dir, ok := tryToRootedDirectoryPath(directory, b.raw.GetCurrentDirectory())
	if !ok {
		return ""
	}
	scope := b.getResolver().GetPackageScopeForPath(dir)
	if scope != nil && scope.Exists() {
		return scope.PackageDirectory.AsDirectoryPath().AsString()
	}
	return ""
}
func (b *compilerBackend) fileExists(path string) bool {
	file, ok := tryToRootedFilePath(path, b.raw.GetCurrentDirectory())
	if !ok {
		return false
	}
	return b.raw.FileExists(file)
}
func (b *compilerBackend) modeForUsageLocation(file ast.HasFileName, location *ast.StringLiteralLike) core.ResolutionMode {
	return b.raw.GetModeForUsageLocation(file, location)
}
func (b *compilerBackend) resolvedModule(file ast.HasFileName, name string, mode core.ResolutionMode) *module.ResolvedModule {
	return b.raw.GetResolvedModule(file, name, mode)
}
func (b *compilerBackend) resolveModuleName(name string, containingFile string, mode core.ResolutionMode, redirect module.ResolvedProjectReference) *module.ResolvedModule {
	file, ok := tryToRootedFilePath(containingFile, b.raw.GetCurrentDirectory())
	if !ok {
		return nil
	}
	resolved, _, _ := b.getResolver().ResolveModuleName(name, file, mode, redirect)
	return resolved
}
func (b *compilerBackend) resolutionRedirect(file *ast.SourceFile) (module.ResolvedProjectReference, string) {
	var ref module.ResolvedProjectReference
	if redirect := b.raw.GetRedirectForResolution(file); redirect != nil {
		ref = redirect
	}
	return ref, b.raw.GetSourceOfProjectReferenceIfOutputIncluded(file).AsString()
}
func (b *compilerBackend) sourceFileForResolvedModule(fileName string) *ast.SourceFile {
	file, ok := tryToRootedFilePath(fileName, b.raw.GetCurrentDirectory())
	if !ok {
		return nil
	}
	return b.raw.GetSourceFileForResolvedModule(&module.ResolvedModule{
		ResolvedFileName: file,
		ResolvedPath:     b.raw.PathKeyForFileName(file),
	})
}
func (b *compilerBackend) sourceFile(fileName string) *ast.SourceFile {
	file, ok := tryToRootedFilePath(fileName, b.raw.GetCurrentDirectory())
	if !ok {
		return nil
	}
	return b.raw.GetSourceFile(file)
}
func (b *compilerBackend) sourceFileByPath(path tspath.PathKey) *ast.SourceFile {
	return b.raw.GetSourceFileByPath(path)
}
func (b *compilerBackend) sourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData {
	return b.raw.GetSourceFileMetaData(file.PathKey())
}
func (b *compilerBackend) syntacticDiagnostics(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic {
	return b.raw.GetSyntacticDiagnostics(ctx, file)
}
func (b *compilerBackend) isSourceFileDefaultLibrary(file *ast.SourceFile) bool {
	return b.raw.IsSourceFileDefaultLibrary(file.PathKey())
}
func (b *compilerBackend) isSourceFileFromExternalLibrary(file *ast.SourceFile) bool {
	return b.raw.IsSourceFileFromExternalLibrary(file)
}
func (b *compilerBackend) contentMapperExtensions() []string {
	return b.raw.CommandLine().ContentMapperExtensions()
}
func (b *compilerBackend) contentMapperResolution(redirect module.ResolvedProjectReference) *module.ContentMapperResolution {
	b.cache.contentMapperRefsOnce.Do(func() {
		b.cache.contentMapperRefSources, b.cache.contentMapperRefExts = contentMappedProjectReferenceSources(b.raw)
	})
	return composeContentMapperResolution(
		b.raw.CommandLine(),
		redirect,
		b.cache.contentMapperRefSources,
		b.cache.contentMapperRefExts,
	)
}

func contentMappedProjectReferenceSources(raw *compiler.Program) (*collections.Set[tspath.PathKey], []string) {
	if raw == nil {
		return nil, nil
	}
	var sources *collections.Set[tspath.PathKey]
	var extensions []string
	raw.RangeResolvedProjectReference(func(_ tspath.PathKey, config *tsoptions.ParsedCommandLine, _ *tsoptions.ParsedCommandLine, _ int) bool {
		if config == nil {
			return true
		}
		configExtensions := config.ContentMapperExtensions()
		if len(configExtensions) == 0 {
			return true
		}
		for _, ext := range configExtensions {
			if !slices.Contains(extensions, ext) {
				extensions = append(extensions, ext)
			}
		}
		for path, ref := range config.SourceToProjectReference() {
			if config.GetContentMapperForFileName(ref.Source) != nil {
				if sources == nil {
					sources = &collections.Set[tspath.PathKey]{}
				}
				sources.Add(path)
			}
		}
		return true
	})
	return sources, slices.Clip(extensions)
}

func composeContentMapperResolution(
	root *tsoptions.ParsedCommandLine,
	redirect module.ResolvedProjectReference,
	projectReferenceSources *collections.Set[tspath.PathKey],
	projectReferenceExtensions []string,
) *module.ContentMapperResolution {
	var res module.ContentMapperResolution
	if redirect != nil && redirect.CompilerOptions() != nil {
		res.Extensions = redirect.ContentMapperExtensions()
		res.FileMatcher = redirect.ContentMapperFileMatcher()
	} else if root != nil {
		res.Extensions = root.ContentMapperExtensions()
		res.FileMatcher = root.ContentMapperFileMatcher()
	}
	res.ProjectReferenceSources = projectReferenceSources
	res.ProjectReferenceExtensions = projectReferenceExtensions
	if len(res.Extensions) == 0 && len(res.ProjectReferenceExtensions) == 0 && res.ProjectReferenceSources.Len() == 0 {
		return nil
	}
	return &res
}

func buildContentMapperResolution(raw *compiler.Program, redirect module.ResolvedProjectReference) *module.ContentMapperResolution {
	if raw == nil {
		return nil
	}
	sources, extensions := contentMappedProjectReferenceSources(raw)
	return composeContentMapperResolution(raw.CommandLine(), redirect, sources, extensions)
}
func (b *compilerBackend) knownSourceFileName(string) string   { return "" }
func (b *compilerBackend) universeFiles() []ModuleFileIdentity { return nil }
func (b *compilerBackend) hasUniverseFile(tspath.PathKey) bool { return false }
func (b *compilerBackend) universeFileView(p *Program, path tspath.PathKey, ownedFile *ast.SourceFile) (UniverseFileView, bool) {
	file := ownedFile
	if file == nil {
		file = b.sourceFileByPath(path)
	}
	if file == nil {
		return UniverseFileView{}, false
	}
	return ownedUniverseFileView(p, b, file), true
}
func (b *compilerBackend) universeTargetForPath(string) (ResolvedModuleTarget, bool) {
	return ResolvedModuleTarget{}, false
}
func (b *compilerBackend) universeFileNameByPath(tspath.PathKey) string { return "" }

func ownedUniverseFileView(p *Program, backend sourceBackend, file *ast.SourceFile) UniverseFileView {
	return UniverseFileView{
		File:                    file,
		PathKey:                 file.PathKey(),
		Metadata:                backend.sourceFileMetadata(file),
		HasSyntacticDiagnostics: len(backend.syntacticDiagnostics(context.Background(), file)) != 0,
		ResolutionMode: func(specifier *ast.StringLiteralLike) core.ResolutionMode {
			if specifier == nil || !ast.IsStringLiteralLike(specifier) {
				return core.ResolutionModeNone
			}
			return resolutionMode(p, file, specifier)
		},
	}
}

// tsgo's DeclarationTransformer calls unlocked EmitResolver.*Unsafe methods
// when isolatedDeclarations is enabled. Gate checker borrows with a shared
// read lock and declaration emit with an exclusive write lock only under that
// compiler option so lock order stays strictly isolatedDeclMu -> checker mutex.
func (b *compilerBackend) isolatedDeclReadLock() func() {
	if b.cache == nil || !b.raw.Options().IsolatedDeclarations.IsTrue() {
		return nil
	}
	b.cache.isolatedDeclMu.RLock()
	return b.cache.isolatedDeclMu.RUnlock
}

func (b *compilerBackend) isolatedDeclWriteLock() func() {
	if b.cache == nil || !b.raw.Options().IsolatedDeclarations.IsTrue() {
		return nil
	}
	b.cache.isolatedDeclMu.Lock()
	return b.cache.isolatedDeclMu.Unlock
}

func (b *compilerBackend) withIsolatedDeclReadLock(
	acquire func() (*checker.Checker, func()),
) (*checker.Checker, func()) {
	unlock := b.isolatedDeclReadLock()
	if unlock == nil {
		return acquire()
	}
	acquired := false
	defer func() {
		if !acquired {
			unlock()
		}
	}()
	c, release := acquire()
	acquired = true
	return c, sync.OnceFunc(func() {
		defer unlock()
		if release != nil {
			release()
		}
	})
}

func (b *compilerBackend) typeCheckerForFile(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	return b.withIsolatedDeclReadLock(func() (*checker.Checker, func()) {
		return b.raw.GetTypeCheckerForFile(ctx, file)
	})
}
func (b *compilerBackend) typeCheckerForFileExclusive(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	return b.withIsolatedDeclReadLock(func() (*checker.Checker, func()) {
		return b.raw.GetTypeCheckerForFileExclusive(ctx, file)
	})
}
func (b *compilerBackend) noEmitDiagnostics(ctx context.Context, maxWorkers int) []*ast.Diagnostic {
	return collectNoEmitDiagnostics(ctx, b, maxWorkers)
}
func (b *compilerBackend) hasReclaimableCheckerPool() bool {
	_, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool)
	return ok
}
func (b *compilerBackend) configureReclaimableTargets(targetCount int, targetPaths []string) {
	if pool, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
		pool.ConfigureBoundTargets(targetCount, targetPaths)
	}
}
func (b *compilerBackend) configuredCheckerCount() int {
	if pool, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
		return pool.CheckerCount()
	}
	if b.raw.SingleThreaded() {
		return 1
	}
	if configured := b.raw.Options().Checkers; configured != nil {
		return max(1, *configured)
	}
	return DefaultMaxCheckers
}
func (b *compilerBackend) checkerSlotForFile(file *ast.SourceFile) (int, bool) {
	if pool, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
		return pool.CheckerSlotForFile(file), true
	}
	return 0, false
}
func (b *compilerBackend) shrinkCheckersAfterNative(anchor *ast.SourceFile) (int, int) {
	if pool, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
		return pool.ShrinkToAnchor(anchor)
	}
	return 0, 0
}
func (b *compilerBackend) enableNativeShardReclamation() {
	if pool, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
		pool.EnableNativeShardReclamation()
	}
}
func (b *compilerBackend) reclaimNativeShardChecker(file *ast.SourceFile) bool {
	if pool, ok := b.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
		return pool.ReclaimShardChecker(file)
	}
	return false
}

func (s *parsedBackend) sourceFiles() []*ast.SourceFile { return s.files }
func (s *parsedBackend) rootFileNames() []string {
	roots := make([]string, len(s.files))
	for index, file := range s.files {
		roots[index] = file.FileName().AsString()
	}
	return roots
}
func (s *parsedBackend) firstPartySourceFiles(p *Program) []*ast.SourceFile {
	out := make([]*ast.SourceFile, 0, len(s.files))
	for _, sf := range s.files {
		if sf == nil || p.isOwnedSourceFileDefaultLibrary(sf) {
			continue
		}
		out = append(out, sf)
	}
	return out
}
func (s *parsedBackend) ownsSourceFile(file *ast.SourceFile) bool {
	return s.sourcesByPath[file.PathKey()] == file
}
func (s *parsedBackend) compilerOptions() *core.CompilerOptions { return s.options }
func (s *parsedBackend) fileSystem() vfs.FS                     { return s.fs }
func (s *parsedBackend) workingDirectory() string               { return s.currentDirectory.AsString() }
func (s *parsedBackend) defaultLibraryPath() string             { return s.host.DefaultLibraryPath().AsString() }
func (s *parsedBackend) nearestPackageJSONDirectory(directory string) string {
	dir, ok := tryToRootedDirectoryPath(directory, s.currentDirectory)
	if !ok {
		return ""
	}
	if s.sharedResolver {
		// Detach from any caller AST's SourceFile.Text() before caching
		// package directory keys inside a shared resolver's packageJsonInfoCache.
		dir = tspath.RootedDirectoryPathFromNormalized(strings.Clone(dir.AsString()))
	}
	scope := s.resolver.GetPackageScopeForPath(dir)
	if scope.Exists() {
		return scope.PackageDirectory.AsDirectoryPath().AsString()
	}
	return ""
}
func (s *parsedBackend) fileExists(path string) bool {
	if s.fs == nil {
		return false
	}
	file, ok := tryToRootedFilePath(path, s.currentDirectory)
	if !ok {
		return false
	}
	return s.fs.FileExists(file)
}
func (s *parsedBackend) modeForUsageLocation(file ast.HasFileName, location *ast.StringLiteralLike) core.ResolutionMode {
	if file == nil {
		return core.ResolutionModeNone
	}
	options := s.options
	if entry, ok := s.redirectsByPath[file.PathKey()]; ok && entry.redirect != nil {
		options = module.GetCompilerOptionsWithRedirect(s.options, entry.redirect)
	}
	metadata, ok := s.metadataByPath[file.PathKey()]
	if !ok && s.universe != nil {
		metadata = s.universe.sourceFileMetaData(file.FileName())
	}
	return compiler.GetModeForUsageLocation(file.FileName(), metadata, location, options)
}
func (s *parsedBackend) resolvedModule(file ast.HasFileName, name string, mode core.ResolutionMode) *module.ResolvedModule {
	if file == nil {
		return nil
	}
	sf := s.sourcesByPath[file.PathKey()]
	if sf == nil {
		return nil
	}
	return s.resolvedModulesForFile(sf)[module.ModeAwareCacheKey{Name: name, Mode: mode}]
}
func (s *parsedBackend) resolveModuleName(name string, containingFile string, mode core.ResolutionMode, redirect module.ResolvedProjectReference) *module.ResolvedModule {
	file, ok := tryToRootedFilePath(containingFile, s.currentDirectory)
	if !ok {
		return nil
	}
	if recorded := s.ensureRecordedModuleResolutions(); len(recorded) > 0 {
		if resolved, ok := recorded[recordedModuleResolutionKey{
			containingDirectory: file.Directory(),
			moduleName:          name,
			resolutionMode:      mode,
			redirectConfigName:  redirectConfigName(redirect),
		}]; ok {
			return resolved
		}
	}
	if s.sharedResolver {
		// Detach both specifier and containing file strings from any caller
		// AST's SourceFile.Text() before caching inside a shared resolver
		// (RootUniverse or SharedResolver).
		name = strings.Clone(name)
		file = tspath.RootedFilePathFromNormalized(strings.Clone(file.AsString()))
	}
	resolved, _, _ := s.resolver.ResolveModuleName(name, file, mode, redirect)
	return resolved
}
func (s *parsedBackend) resolutionRedirect(file *ast.SourceFile) (module.ResolvedProjectReference, string) {
	if entry, ok := s.redirectsByPath[file.PathKey()]; ok {
		return entry.redirect, entry.sourcePath
	}
	return nil, file.FileName().AsString()
}
func (s *parsedBackend) sourceFileForResolvedModule(fileName string) *ast.SourceFile {
	return s.sourceFile(fileName)
}
func (s *parsedBackend) sourceFileByPath(path tspath.PathKey) *ast.SourceFile {
	return s.sourcesByPath[path]
}
func (s *parsedBackend) knownSourceFileName(fileName string) string {
	if s.universe == nil && len(s.knownRootPaths) == 0 {
		return ""
	}
	rooted, ok := tryToRootedPath(fileName, s.currentDirectory)
	if !ok {
		return ""
	}
	pathKey := s.fs.CaseSensitivity().PathKey(rooted)
	if s.universe != nil {
		if target, exists := s.universe.fileByPath[pathKey]; exists {
			return target.AsString()
		}
		return ""
	}
	return s.knownRootPaths[pathKey]
}
func (s *parsedBackend) universeFiles() []ModuleFileIdentity {
	if s.universe == nil {
		return nil
	}
	return s.universe.files
}
func (s *parsedBackend) hasUniverseFile(path tspath.PathKey) bool {
	if s.universe == nil {
		return false
	}
	_, ok := s.universe.fileByPath[path]
	return ok
}
func (s *parsedBackend) universeFileView(p *Program, path tspath.PathKey, ownedFile *ast.SourceFile) (UniverseFileView, bool) {
	file := ownedFile
	if file == nil {
		file = s.sourceFileByPath(path)
	}
	if file != nil {
		return ownedUniverseFileView(p, s, file), true
	}
	if s.universe == nil {
		return UniverseFileView{}, false
	}
	return s.universe.transientFileView(path)
}
func (s *parsedBackend) universeTargetForPath(resolvedPath string) (ResolvedModuleTarget, bool) {
	if s.universe == nil {
		return ResolvedModuleTarget{}, false
	}
	rooted, ok := tryToRootedPath(resolvedPath, s.currentDirectory)
	if !ok {
		return ResolvedModuleTarget{}, false
	}
	pathKey := s.fs.CaseSensitivity().PathKey(rooted)
	targetFile, ok := s.universe.fileByPath[pathKey]
	if !ok {
		return ResolvedModuleTarget{}, false
	}
	return ResolvedModuleTarget{
		ResolvedPath:      resolvedPath,
		TargetFileName:    targetFile.AsString(),
		TargetPathKey:     pathKey,
		TargetMetadata:    s.universe.sourceFileMetaData(targetFile),
		InUniverse:        true,
		ContentMapperStub: false,
		Resolved:          true,
	}, true
}
func (s *parsedBackend) universeFileNameByPath(path tspath.PathKey) string {
	if s.universe == nil {
		return ""
	}
	if targetFile, ok := s.universe.fileByPath[path]; ok {
		return targetFile.AsString()
	}
	return ""
}
func (s *parsedBackend) sourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData {
	return s.metadataByPath[file.PathKey()]
}
func (s *parsedBackend) syntacticDiagnostics(_ context.Context, file *ast.SourceFile) []*ast.Diagnostic {
	return s.syntacticDiagnosticsByPath[file.PathKey()]
}
func (s *parsedBackend) isSourceFileDefaultLibrary(file *ast.SourceFile) bool {
	if file == nil || len(s.defaultLibPaths) == 0 {
		return false
	}
	_, ok := s.defaultLibPaths[file.PathKey()]
	return ok
}
func (s *parsedBackend) isSourceFileFromExternalLibrary(*ast.SourceFile) bool { return false }
func (s *parsedBackend) contentMapperExtensions() []string {
	if s.contentMappers == nil {
		return nil
	}
	return s.contentMappers.Extensions
}
func (s *parsedBackend) contentMapperResolution(redirect module.ResolvedProjectReference) *module.ContentMapperResolution {
	var refSources *collections.Set[tspath.PathKey]
	var refExtensions []string
	if s.contentMappers != nil {
		refSources = s.contentMappers.ProjectReferenceSources
		refExtensions = s.contentMappers.ProjectReferenceExtensions
	}
	if redirect != nil && redirect.CompilerOptions() != nil {
		res := &module.ContentMapperResolution{
			Extensions:                 redirect.ContentMapperExtensions(),
			FileMatcher:                redirect.ContentMapperFileMatcher(),
			ProjectReferenceSources:    refSources,
			ProjectReferenceExtensions: refExtensions,
		}
		if len(res.Extensions) == 0 && len(res.ProjectReferenceExtensions) == 0 && res.ProjectReferenceSources.Len() == 0 {
			return nil
		}
		return res
	}
	return s.contentMappers
}
func addResolvedModulePackageNames(
	names map[tspath.PathKey][]string,
	getSourceFile func(string) *ast.SourceFile,
	modules module.ModeAwareCache[*module.ResolvedModule],
) {
	for _, resolution := range modules {
		if resolution == nil || resolution.PackageId.Name == "" {
			continue
		}
		target := getSourceFile(resolution.ResolvedFileName.AsString())
		if target == nil {
			continue
		}
		name := resolution.PackageId.PackageName()
		if !slices.Contains(names[target.PathKey()], name) {
			names[target.PathKey()] = append(names[target.PathKey()], name)
		}
	}
}

func (s *parsedBackend) appendSourceFilePackageNames(
	file *ast.SourceFile,
	imports []*ast.Node,
	modules module.ModeAwareCache[*module.ResolvedModule],
	cs tspath.CaseSensitivity,
	seen *map[tspath.PathKey]bool,
	entries *[]PackageNameEntry,
) {
	for _, imp := range imports {
		mode := s.modeForUsageLocation(file, imp)
		res := modules[module.ModeAwareCacheKey{Name: imp.Text(), Mode: mode}]
		if res == nil || !res.IsResolved() || res.PackageId.Name == "" {
			continue
		}
		path := cs.PathKey(res.ResolvedFileName.AsPath())
		if *seen == nil {
			*seen = make(map[tspath.PathKey]bool)
		}
		if !(*seen)[path] {
			(*seen)[path] = true
			*entries = append(*entries, PackageNameEntry{
				Path: path,
				Name: res.PackageId.PackageName(),
			})
		}
	}
}

func (s *parsedBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.PathKey][]string {
	if !s.lazyModuleResolution {
		return packageNamesFromResolutions(getSourceFile, s.recordedResolvedModules, nil, nil, nil)
	}
	names := make(map[tspath.PathKey][]string)
	for _, file := range s.files {
		if modules := s.resolvedModulesForFile(file); len(modules) > 0 {
			addResolvedModulePackageNames(names, getSourceFile, modules)
		}
	}
	return names
}

func (s *parsedBackend) packageNames(getSourceFile func(string) *ast.SourceFile) (map[tspath.PathKey][]string, []PackageNameEntry) {
	names := make(map[tspath.PathKey][]string)
	if len(s.files) == 0 {
		return names, nil
	}
	cs := tspath.CaseInsensitive
	if s.fs != nil {
		cs = s.fs.CaseSensitivity()
	}
	var entries []PackageNameEntry
	var seen map[tspath.PathKey]bool
	for _, file := range s.files {
		modules := s.resolvedModulesForFile(file)
		if len(modules) == 0 {
			continue
		}
		addResolvedModulePackageNames(names, getSourceFile, modules)
		if imports := file.Imports(); len(imports) > 0 {
			s.appendSourceFilePackageNames(file, imports, modules, cs, &seen, &entries)
		}
	}
	return names, entries
}

func (s *parsedBackend) sourceFilePackageNames() []PackageNameEntry {
	if len(s.files) == 0 {
		return nil
	}
	cs := tspath.CaseInsensitive
	if s.fs != nil {
		cs = s.fs.CaseSensitivity()
	}
	var entries []PackageNameEntry
	var seen map[tspath.PathKey]bool
	for _, file := range s.files {
		imports := file.Imports()
		if len(imports) == 0 {
			continue
		}
		modules := s.resolvedModulesForFile(file)
		if len(modules) == 0 {
			continue
		}
		s.appendSourceFilePackageNames(file, imports, modules, cs, &seen, &entries)
	}
	return entries
}
