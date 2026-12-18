package program

import (
	"context"
	"reflect"
	"slices"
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
	externalTracker *ExternalReadTracker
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
	projectReferenceDtsData() *projectReferenceDtsData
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
}

// CheckerPoolID is an opaque comparable identity for a Program's underlying
// checker pool. Distinct facades wrapping the same compiler/checker pool return
// equal IDs. Callers must not retain CheckerPoolID values past preparation, as
// they reference the underlying pool or compiler.
type CheckerPoolID struct {
	key any
}

// typeBackend is an optional private capability adapter. Its absence is not a
// backend kind exposed to callers: the public facade simply cannot provide a
// checker or program-wide type diagnostics for that source generation.
type typeBackend interface {
	CompilerQueries
	typeCheckerForFile(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func())
	typeCheckerForFileExclusive(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func())
	noEmitDiagnostics(ctx context.Context) []*ast.Diagnostic
	checkerPoolIdentity() CheckerPoolID
	hasReclaimableCheckerPool() bool
	canRunElasticNativeLint() bool
	hasRetainedPrimaryChecker() bool
	populatedCheckerCount() int
	configuredCheckerCount() int
	configureReclaimableTargets(targetCount int, targetPaths []string)
	ensureElasticCheckerPool() int
	shrinkCheckersAfterNative(anchor *ast.SourceFile)
	runElasticNativeLint(ctx context.Context, files []*ast.SourceFile, opts ElasticNativeLintOptions, newWorker func() func(fileIndex int, chk *checker.Checker)) bool
}

type compilerBackend struct {
	raw                     *compiler.Program
	cache                   *derivedCache
	resolverOnce            sync.Once
	resolver                *module.DefaultResolver
	contentMapperRefsOnce   sync.Once
	contentMapperRefSources *collections.Set[tspath.PathKey]
	contentMapperRefExts    []string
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
	programs := make([]*Program, len(rawPrograms))
	caches := make(map[*compiler.Program]*derivedCache, len(rawPrograms))
	for index, raw := range rawPrograms {
		if raw == nil {
			continue
		}
		cache := caches[raw]
		if cache == nil {
			cache = &derivedCache{values: make(map[any]*derivedValue)}
			if generation != nil {
				config := raw.CommandLine()
				if len(config.ProjectReferences()) == 0 && len(config.ContentMapperExtensions()) == 0 &&
					!config.CompilerOptions().UsesWildcardTypes() && len(raw.DuplicateSourceFiles()) == 0 {
					cache.projectKey = ProjectKey{generation: generation, config: weak.Make(config)}
				}
			}
			caches[raw] = cache
		}
		backend := &compilerBackend{raw: raw, cache: cache}
		programs[index] = &Program{source: backend, types: backend, cache: cache}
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
	p.cache.resolvedModuleFiles.Store(fileName, file)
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

// CanRunElasticNativeLint reports whether p owns a reclaimable checker pool
// eligible for RunElasticNativeLint (either uninitialized or previously
// initialized exclusively by RunElasticNativeLint, and not pinned to explicit
// compilerOptions.Checkers or SingleThreaded).
func (p *Program) CanRunElasticNativeLint() bool {
	return p.IsValid() && p.types != nil && p.types.canRunElasticNativeLint()
}

// CheckerPoolIdentity returns a comparable identity for p's underlying checker
// pool. Distinct facades wrapping the same compiler/checker pool return equal
// identities; source-only or invalid Programs return a facade-unique identity.
// Callers must not retain the returned value past preparation.
func (p *Program) CheckerPoolIdentity() CheckerPoolID {
	if p.IsValid() && p.types != nil {
		return p.types.checkerPoolIdentity()
	}
	return CheckerPoolID{key: p}
}

// HasRetainedPrimaryChecker reports whether p owns an elastic-only checker pool
// whose primary slot already holds a populated checker instance that will
// remain resident alongside fresh partition checkers during RunElasticNativeLint.
func (p *Program) HasRetainedPrimaryChecker() bool {
	return p.IsValid() && p.types != nil && p.types.hasRetainedPrimaryChecker()
}

// PopulatedCheckerCount returns the number of checker instances currently
// populated in p's checker pool without eagerly initializing any new checkers.
// For reclaimable checker pools this count is exact. For opaque non-reclaimable
// pools whose internal slots are unexported, it returns the clamped configured
// pool size once any checker-acquiring query has gone through Program and 0
// before then.
func (p *Program) PopulatedCheckerCount() int {
	if !p.IsValid() || p.types == nil {
		return 0
	}
	return p.types.populatedCheckerCount()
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

// EnsureElasticCheckerPool initializes an uninitialized reclaimable checker
// pool as a single-slot elastic-only pool without eagerly instantiating any
// checker. Returns the number of extra static checker slots (len(slots)-1) if
// the pool was already initialized statically, or 0 otherwise.
func (p *Program) EnsureElasticCheckerPool() int {
	if !p.IsValid() || p.types == nil {
		return 0
	}
	return p.types.ensureElasticCheckerPool()
}

// ShrinkCheckersAfterNative retains only anchor's checker when p uses a
// reclaimable one-shot checker pool, releasing extra checker instances for GC
// before single-anchor plugin type-service sessions execute.
func (p *Program) ShrinkCheckersAfterNative(anchor *ast.SourceFile) {
	if p.IsValid() && p.types != nil {
		p.types.shrinkCheckersAfterNative(anchor)
	}
}

// RunElasticNativeLint runs native lint over files using deterministic fixed
// partitions, spawning ephemeral helper checkers on demand while CPU and memory
// headroom permit. Pools initialized exclusively by RunElasticNativeLint remain
// eligible across repeated observations on the same Program. Returns false
// without invoking callbacks when p cannot use elastic mode (for example when
// its checker pool was statically initialized by --type-check or GetChecker
// before any elastic run) or when ctx is already canceled on entry (callers
// passing a cancelable context should check ctx.Err() before falling back to
// static sharding).
func (p *Program) RunElasticNativeLint(
	ctx context.Context,
	files []*ast.SourceFile,
	opts ElasticNativeLintOptions,
	newWorker func() func(fileIndex int, chk *checker.Checker),
) bool {
	if !p.IsValid() || p.types == nil {
		return false
	}
	return p.types.runElasticNativeLint(ctx, files, opts, newWorker)
}

// NoEmitDiagnostics returns program-wide type diagnostics when this source
// generation supports them. An unavailable capability produces no diagnostics.
// The first complete (non-canceled) result is cached for this immutable
// generation so repeated runs reusing the same Program or LintPlan return
// stable diagnostics even after lint rules query the shared checker.
func (p *Program) NoEmitDiagnostics(ctx context.Context) []*ast.Diagnostic {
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

			diags = p.types.noEmitDiagnostics(ctx)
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
		if !p.IsSourceFileDefaultLibrary(sf) {
			count++
		}
	}
	p.cache.nonDefaultLibCount.Store(int32(count + 1))
	return count
}

// FirstPartySourceFiles returns all non-default-library, non-external-library
// implementation source files in p plus any first-party declaration files that
// are direct roots of p, pricing both implementation graphs and declaration-only
// projects accurately without inflating consumers of emitted workspace .d.ts outputs.
func (p *Program) FirstPartySourceFiles() []*ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	all := p.SourceFiles()
	var rootFiles map[*ast.SourceFile]struct{}
	out := make([]*ast.SourceFile, 0, len(all))
	for _, sf := range all {
		if sf == nil || p.IsSourceFileDefaultLibrary(sf) || p.IsSourceFileFromExternalLibrary(sf) {
			continue
		}
		if sf.IsDeclarationFile {
			if rootFiles == nil {
				roots := p.source.rootFileNames()
				extraExtensions := p.source.contentMapperExtensions()
				rootFiles = make(map[*ast.SourceFile]struct{}, len(roots))
				for _, r := range roots {
					if resolved := p.resolveRootSourceFile(r, extraExtensions); resolved != nil {
						rootFiles[resolved] = struct{}{}
					}
				}
			}
			if _, isRoot := rootFiles[sf]; !isRoot {
				continue
			}
		}
		out = append(out, sf)
	}
	return out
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

type packageNamesCacheKey struct{}
type orderedPackageNamesCacheKey struct{}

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
	names := Cached(p, packageNamesCacheKey{}, func() map[tspath.PathKey][]string {
		return p.source.packageNamesBySourceFile(p.GetSourceFileForResolvedModule)
	})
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
	return Cached(p, orderedPackageNamesCacheKey{}, func() []PackageNameEntry {
		return p.source.sourceFilePackageNames()
	})
}

func (b *compilerBackend) getResolver() *module.DefaultResolver {
	b.resolverOnce.Do(func() {
		b.resolver = compiler.Program_newResolver(b.raw)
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
	return b.raw.GetNearestAncestorDirectoryWithPackageJson(dir).AsString()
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
	b.contentMapperRefsOnce.Do(func() {
		b.contentMapperRefSources, b.contentMapperRefExts = contentMappedProjectReferenceSources(b.raw)
	})
	return composeContentMapperResolution(
		b.raw.CommandLine(),
		redirect,
		b.contentMapperRefSources,
		b.contentMapperRefExts,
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
func (b *compilerBackend) knownSourceFileName(string) string { return "" }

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

func (b *compilerBackend) markCheckerQueried() {
	if _, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		return
	}
	b.cache.checkerQueried.Store(true)
	if shared := cacheForCompiler(b.raw); shared != b.cache {
		shared.checkerQueried.Store(true)
	}
}

func (b *compilerBackend) typeCheckerForFile(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	if ctx == nil || ctx.Err() == nil {
		b.markCheckerQueried()
	}
	return b.withIsolatedDeclReadLock(func() (*checker.Checker, func()) {
		c, release := b.raw.GetTypeCheckerForFile(ctx, file)
		if c != nil {
			b.markCheckerQueried()
		}
		return c, release
	})
}
func (b *compilerBackend) typeCheckerForFileExclusive(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	if ctx == nil || ctx.Err() == nil {
		b.markCheckerQueried()
	}
	return b.withIsolatedDeclReadLock(func() (*checker.Checker, func()) {
		c, release := b.raw.GetTypeCheckerForFileExclusive(ctx, file)
		if c != nil {
			b.markCheckerQueried()
		}
		return c, release
	})
}
func (b *compilerBackend) noEmitDiagnostics(ctx context.Context) []*ast.Diagnostic {
	return collectNoEmitDiagnostics(ctx, b)
}
func (b *compilerBackend) checkerPoolIdentity() CheckerPoolID {
	if pool := b.raw.GetCheckerPool(); pool != nil {
		if rp, ok := pool.(*reclaimableCheckerPool); ok {
			return CheckerPoolID{key: rp}
		}
		if t := reflect.TypeOf(pool); t != nil && t.Kind() == reflect.Pointer && t.Elem().Size() > 0 && !reflect.ValueOf(pool).IsNil() {
			return CheckerPoolID{key: pool}
		}
	}
	return CheckerPoolID{key: b.raw}
}
func (b *compilerBackend) hasReclaimableCheckerPool() bool {
	_, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool)
	return ok
}
func (b *compilerBackend) canRunElasticNativeLint() bool {
	pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool)
	return ok && pool.canRunElasticNativeLint()
}
func (b *compilerBackend) hasRetainedPrimaryChecker() bool {
	pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool)
	return ok && pool.hasRetainedPrimaryChecker()
}
func (b *compilerBackend) populatedCheckerCount() int {
	if pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		return pool.populatedCheckerCount()
	}
	if !b.cache.checkerQueried.Load() && !isCompilerCheckerQueried(b.raw) {
		return 0
	}
	return b.configuredCheckerCount()
}
func (b *compilerBackend) configureReclaimableTargets(targetCount int, targetPaths []string) {
	if pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		pool.ConfigureBoundTargets(targetCount, targetPaths)
	}
}
func (b *compilerBackend) configuredCheckerCount() int {
	if pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		return pool.CheckerCount()
	}
	checkerCount := defaultMaxCheckers
	if b.raw.SingleThreaded() {
		checkerCount = 1
	} else if configured := b.raw.Options().Checkers; configured != nil {
		checkerCount = *configured
	}
	return max(1, min(checkerCount, len(b.raw.SourceFiles()), maxExplicitCheckers))
}
func (b *compilerBackend) ensureElasticCheckerPool() int {
	if pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		return pool.EnsureElasticPool()
	}
	return 0
}
func (b *compilerBackend) shrinkCheckersAfterNative(anchor *ast.SourceFile) {
	if pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		pool.ShrinkToAnchor(anchor)
	}
}
func (b *compilerBackend) runElasticNativeLint(
	ctx context.Context,
	files []*ast.SourceFile,
	opts ElasticNativeLintOptions,
	newWorker func() func(fileIndex int, chk *checker.Checker),
) bool {
	pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool)
	if !ok {
		return false
	}
	return pool.runElasticNativeLint(ctx, files, opts, b.isolatedDeclReadLock, newWorker)
}

func (s *parsedBackend) sourceFiles() []*ast.SourceFile { return s.files }
func (s *parsedBackend) rootFileNames() []string {
	roots := make([]string, len(s.files))
	for index, file := range s.files {
		roots[index] = file.FileName().AsString()
	}
	return roots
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
	return compiler.GetModeForUsageLocation(file.FileName(), s.metadataByPath[file.PathKey()], location, options)
}
func (s *parsedBackend) resolvedModule(file ast.HasFileName, name string, mode core.ResolutionMode) *module.ResolvedModule {
	if file == nil {
		return nil
	}
	return s.resolvedModules[file.PathKey()][module.ModeAwareCacheKey{Name: name, Mode: mode}]
}
func (s *parsedBackend) resolveModuleName(name string, containingFile string, mode core.ResolutionMode, redirect module.ResolvedProjectReference) *module.ResolvedModule {
	file, ok := tryToRootedFilePath(containingFile, s.currentDirectory)
	if !ok {
		return nil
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
	if len(s.knownRootPaths) == 0 {
		return ""
	}
	rooted, ok := tryToRootedPath(fileName, s.currentDirectory)
	if !ok {
		return ""
	}
	return s.knownRootPaths[s.fs.CaseSensitivity().PathKey(rooted)]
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
func (s *parsedBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.PathKey][]string {
	return packageNamesFromResolutions(getSourceFile, s.resolvedModules, nil, nil, nil)
}
func (s *parsedBackend) sourceFilePackageNames() []PackageNameEntry {
	if len(s.resolvedModules) == 0 {
		return nil
	}
	cs := tspath.CaseInsensitive
	if s.fs != nil {
		cs = s.fs.CaseSensitivity()
	}
	var entries []PackageNameEntry
	seen := make(map[tspath.PathKey]bool)
	for _, file := range s.files {
		for _, imp := range file.Imports() {
			mode := s.modeForUsageLocation(file, imp)
			res := s.resolvedModule(file, imp.Text(), mode)
			if res == nil || !res.IsResolved() || res.PackageId.Name == "" {
				continue
			}
			path := cs.PathKey(res.ResolvedFileName.AsPath())
			if !seen[path] {
				seen[path] = true
				entries = append(entries, PackageNameEntry{
					Path: path,
					Name: res.PackageId.PackageName(),
				})
			}
		}
	}
	return entries
}
