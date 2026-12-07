package program

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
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
// Program pointer identity is generation identity. Reparse/rebuild operations
// create a new Program rather than replacing files or services in place, so a
// prepared lint plan can bind to one exact source world.
type Program struct {
	source sourceBackend
	types  typeBackend
	cache  *derivedCache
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
	resolveModuleName(moduleName string, containingFile string, mode core.ResolutionMode) *module.ResolvedModule
	resolutionRedirect(file *ast.SourceFile) (module.ResolvedProjectReference, string)
	projectReferenceDtsData() *projectReferenceDtsData
	sourceFileForResolvedModule(fileName string) *ast.SourceFile
	sourceFile(fileName string) *ast.SourceFile
	sourceFileByPath(path tspath.Path) *ast.SourceFile
	knownSourceFileName(fileName string) string
	sourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData
	syntacticDiagnostics(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic
	isSourceFileDefaultLibrary(file *ast.SourceFile) bool
	isSourceFileFromExternalLibrary(file *ast.SourceFile) bool
	contentMapperExtensions() []string
	packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.Path][]string
	sourceFilePackageNames() []PackageNameEntry
}

// typeBackend is an optional private capability adapter. Its absence is not a
// backend kind exposed to callers: the public facade simply cannot provide a
// checker or program-wide type diagnostics for that source generation.
type typeBackend interface {
	CompilerQueries
	typeCheckerForFile(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func())
	typeCheckerForFileExclusive(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func())
	noEmitDiagnostics(ctx context.Context) []*ast.Diagnostic
	hasReclaimableCheckerPool() bool
	configuredCheckerCount() int
	configureReclaimableTargets(targetCount int, targetPaths []string)
	shrinkCheckersAfterNative(anchor *ast.SourceFile)
}

type compilerBackend struct {
	raw   *compiler.Program
	cache *derivedCache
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
	programs := make([]*Program, len(rawPrograms))
	caches := make(map[*compiler.Program]*derivedCache, len(rawPrograms))
	for index, raw := range rawPrograms {
		if raw == nil {
			continue
		}
		cache := caches[raw]
		if cache == nil {
			cache = &derivedCache{values: make(map[any]*derivedValue)}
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
	file := p.GetSourceFile(source.FileName())
	return file != nil && file.Path() == source.Path()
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

func (p *Program) FS() vfs.FS {
	if !p.IsValid() {
		return nil
	}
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
	return p.source.nearestPackageJSONDirectory(directory)
}

func (p *Program) FileExists(path string) bool {
	return p.IsValid() && p.source.fileExists(path)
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
	return p.source.resolveModuleName(moduleName, containingFile, mode)
}

func (p *Program) GetSourceFileForResolvedModule(fileName string) *ast.SourceFile {
	if !p.IsValid() {
		return nil
	}
	if file := p.source.sourceFileByPath(tspath.Path(fileName)); file != nil {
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
	if file := p.source.sourceFileByPath(tspath.Path(fileName)); file != nil {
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

// ShrinkCheckersAfterNative retains only anchor's checker when p uses a
// reclaimable one-shot checker pool, releasing extra checker instances for GC
// before single-anchor plugin type-service sessions execute.
func (p *Program) ShrinkCheckersAfterNative(anchor *ast.SourceFile) {
	if p.IsValid() && p.types != nil {
		p.types.shrinkCheckersAfterNative(anchor)
	}
}

// NoEmitDiagnostics returns program-wide type diagnostics when this source
// generation supports them. An unavailable capability produces no diagnostics.
// The first complete (non-canceled) result is cached for this immutable
// generation so repeated runs reusing the same Program or LintPlan return
// stable diagnostics even after lint rules query the shared checker.
func (p *Program) NoEmitDiagnostics(ctx context.Context) []*ast.Diagnostic {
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
		fs := p.FS()
		if options == nil || options.NoLib.IsTrue() || fs == nil {
			return
		}
		cwd := p.CurrentDirectory()
		caseSensitive := fs.UseCaseSensitiveFileNames()
		defaultLibDir := p.DefaultLibraryPath()
		if options.Lib == nil {
			lib := tspath.CombinePaths(defaultLibDir, tsoptions.GetDefaultLibFileName(options))
			p.cache.defaultLibPaths = map[tspath.Path]struct{}{
				tspath.ToPath(lib, cwd, caseSensitive): {},
			}
			return
		}
		paths := make(map[tspath.Path]struct{}, len(options.Lib))
		for _, library := range options.Lib {
			if name, ok := tsoptions.GetLibFileName(library); ok {
				lib := tspath.CombinePaths(defaultLibDir, name)
				paths[tspath.ToPath(lib, cwd, caseSensitive)] = struct{}{}
			}
		}
		if len(paths) > 0 {
			p.cache.defaultLibPaths = paths
		}
	})
	_, ok := p.cache.defaultLibPaths[file.Path()]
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
	for _, sf := range p.SourceFiles() {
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
				roots := p.RootFileNames()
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
	if file := p.source.sourceFileByPath(tspath.Path(fileName)); file != nil {
		return file
	}
	return p.source.sourceFileForResolvedModule(fileName)
}

func (p *Program) resolveRootSourceFile(root string, extraExtensions []string) *ast.SourceFile {
	absPath := tspath.GetNormalizedAbsolutePath(root, p.CurrentDirectory())
	if tspath.HasExtension(absPath) {
		return p.lookupRootSourceFile(absPath)
	}
	options := p.Options()
	if options != nil && options.AllowNonTsExtensions.IsTrue() {
		if p.FileExists(absPath) {
			return p.lookupRootSourceFile(absPath)
		}
		return nil
	}
	supported := tsoptions.GetSupportedExtensions(options, extraExtensions)
	if len(supported) > 0 {
		for _, ext := range supported[0] {
			candidate := absPath + ext
			if p.FileExists(candidate) {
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
	Path tspath.Path
	Name string
}

// PackageNamesForSourceFile returns package identities reconstructed from the
// source generation's module and type-reference resolution caches.
func (p *Program) PackageNamesForSourceFile(file *ast.SourceFile) []string {
	if !p.OwnsSourceFile(file) {
		return nil
	}
	names := Cached(p, packageNamesCacheKey{}, func() map[tspath.Path][]string {
		return p.source.packageNamesBySourceFile(p.GetSourceFileForResolvedModule)
	})
	return names[file.Path()]
}

// SourceFilePackageNames returns canonical-path-to-package-name mappings in
// program discovery order (matching TypeScript's sourceFileToPackageName),
// preserving redirected duplicate package installs alongside retained files.
func (p *Program) SourceFilePackageNames() []PackageNameEntry {
	if !p.IsValid() {
		return nil
	}
	return Cached(p, orderedPackageNamesCacheKey{}, func() []PackageNameEntry {
		return p.source.sourceFilePackageNames()
	})
}

func packageNamesFromResolutions(
	getSourceFile func(string) *ast.SourceFile,
	moduleResolutions map[tspath.Path]module.ModeAwareCache[*module.ResolvedModule],
	typeResolutions map[tspath.Path]module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
	resolveModulePackageID func(tspath.Path, module.ModeAwareCacheKey, *module.ResolvedModule) module.PackageId,
	resolveTypePackageID func(tspath.Path, module.ModeAwareCacheKey, *module.ResolvedTypeReferenceDirective) module.PackageId,
) map[tspath.Path][]string {
	names := make(map[tspath.Path][]string)
	add := func(fileName string, packageID module.PackageId) {
		if packageID.Name == "" {
			return
		}
		file := getSourceFile(fileName)
		if file == nil {
			return
		}
		name := packageID.PackageName()
		if !slices.Contains(names[file.Path()], name) {
			names[file.Path()] = append(names[file.Path()], name)
		}
	}
	for containingPath, resolutions := range moduleResolutions {
		for key, resolution := range resolutions {
			if resolution != nil {
				pkgID := resolution.PackageId
				if resolveModulePackageID != nil {
					pkgID = resolveModulePackageID(containingPath, key, resolution)
				}
				add(resolution.ResolvedFileName, pkgID)
			}
		}
	}
	for containingPath, resolutions := range typeResolutions {
		for key, resolution := range resolutions {
			if resolution != nil {
				pkgID := resolution.PackageId
				if resolveTypePackageID != nil {
					pkgID = resolveTypePackageID(containingPath, key, resolution)
				}
				add(resolution.ResolvedFileName, pkgID)
			}
		}
	}
	return names
}

type traceRecoveryKey struct {
	containingDir  string
	fromInferred   bool
	name           string
	mode           core.ResolutionMode
	redirectConfig string
}

// packageIDRecoverer recovers PackageId values omitted by tsgo's
// loadNodeModuleFromDirectory (resolveTypeReferenceDirective,
// resolveFromTypeRoot, and nodeLoadModuleByRelativeName) by lazily tracing the
// exact resolution through tsgo's own module.Resolver only when a resolved entry
// has an empty PackageId and could plausibly have used a directory manifest.
type packageIDRecoverer struct {
	raw           *compiler.Program
	compareOpts   tspath.ComparePathsOptions
	traceResolver *module.Resolver
	parsedPaths   map[*core.CompilerOptions]*module.ParsedPatterns
	moduleCache   map[traceRecoveryKey]module.PackageId
	typeRefCache  map[traceRecoveryKey]module.PackageId
}

func newPackageIDRecoverer(raw *compiler.Program, compareOpts tspath.ComparePathsOptions) *packageIDRecoverer {
	return &packageIDRecoverer{
		raw:         raw,
		compareOpts: compareOpts,
	}
}

func (r *packageIDRecoverer) getTraceResolver() *module.Resolver {
	if r.traceResolver != nil {
		return r.traceResolver
	}
	var opts *core.CompilerOptions
	if rawOpts := r.raw.Options(); rawOpts != nil {
		opts = rawOpts.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	r.traceResolver = module.NewResolver(
		r.raw.Host(),
		opts,
		"",
		"",
		r.raw.CommandLine().ContentMapperExtensions(),
	)
	return r.traceResolver
}

func (r *packageIDRecoverer) getParsedPaths(opts *core.CompilerOptions) *module.ParsedPatterns {
	if opts == nil || opts.Paths.Size() == 0 {
		return nil
	}
	if r.parsedPaths == nil {
		r.parsedPaths = make(map[*core.CompilerOptions]*module.ParsedPatterns)
	}
	if cached, ok := r.parsedPaths[opts]; ok {
		return cached
	}
	parsed := module.TryParsePatterns(opts.Paths)
	r.parsedPaths[opts] = parsed
	return parsed
}

func (r *packageIDRecoverer) modulePackageID(
	optionsForFile *core.CompilerOptions,
	redirect module.ResolvedProjectReference,
	containingFile string,
	moduleName string,
	mode core.ResolutionMode,
	res *module.ResolvedModule,
) module.PackageId {
	if res == nil || !res.IsResolved() {
		return module.PackageId{}
	}
	if res.PackageId.Name != "" {
		return res.PackageId
	}
	if moduleName == "" || containingFile == "" {
		return module.PackageId{}
	}
	containingDir := tspath.GetDirectoryPath(containingFile)
	// Fast path: tsgo's loadNodeModuleFromDirectory is reachable for module
	// imports only via relative/rootDirs directory lookups, matching tsconfig
	// paths, or custom typeRoots.
	if tspath.IsExternalModuleNameRelative(moduleName) {
		candidate := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(moduleName, containingDir))
		hasRootDirs := optionsForFile != nil && len(optionsForFile.RootDirs) > 0
		if !hasRootDirs && r.raw.GetPackageJsonInfo(tspath.CombinePaths(candidate, "package.json")) == nil {
			return module.PackageId{}
		}
	} else {
		hasTypeRoots := optionsForFile != nil && optionsForFile.TypeRoots != nil
		matchesPaths := false
		if parsed := r.getParsedPaths(optionsForFile); parsed != nil {
			matched := module.MatchPatternOrExact(parsed, moduleName)
			matchesPaths = matched.IsValid()
		}
		if !hasTypeRoots && !matchesPaths {
			return module.PackageId{}
		}
	}

	var redirectConfig string
	if redirect != nil {
		redirectConfig = redirect.ConfigName()
	}
	key := traceRecoveryKey{
		containingDir:  containingDir,
		name:           moduleName,
		mode:           mode,
		redirectConfig: redirectConfig,
	}
	if r.moduleCache != nil {
		if cached, ok := r.moduleCache[key]; ok {
			return cached
		}
	}
	tracedRes, trace := r.getTraceResolver().ResolveModuleName(moduleName, containingFile, mode, redirect)
	var recovered module.PackageId
	if tracedRes != nil && tracedRes.IsResolved() &&
		tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
		if tracedRes.PackageId.Name != "" {
			recovered = tracedRes.PackageId
		} else {
			var suffixes []string
			if optionsForFile != nil {
				suffixes = optionsForFile.ModuleSuffixes
			}
			recovered = packageIDFromResolutionTrace(r.raw, trace, suffixes, r.compareOpts.UseCaseSensitiveFileNames)
		}
	}
	if r.moduleCache == nil {
		r.moduleCache = make(map[traceRecoveryKey]module.PackageId)
	}
	r.moduleCache[key] = recovered
	return recovered
}

func (r *packageIDRecoverer) typeRefPackageID(
	optionsForFile *core.CompilerOptions,
	redirect module.ResolvedProjectReference,
	containingFile string,
	typeRefName string,
	mode core.ResolutionMode,
	res *module.ResolvedTypeReferenceDirective,
) module.PackageId {
	if res == nil || !res.IsResolved() {
		return module.PackageId{}
	}
	if res.PackageId.Name != "" {
		return res.PackageId
	}
	if typeRefName == "" || containingFile == "" {
		return module.PackageId{}
	}
	containingDir := tspath.GetDirectoryPath(containingFile)
	if !res.Primary {
		if !tspath.IsExternalModuleNameRelative(typeRefName) {
			return module.PackageId{}
		}
		candidate := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(typeRefName, containingDir))
		if r.raw.GetPackageJsonInfo(tspath.CombinePaths(candidate, "package.json")) == nil {
			return module.PackageId{}
		}
	}

	var redirectConfig string
	if redirect != nil {
		redirectConfig = redirect.ConfigName()
	}
	key := traceRecoveryKey{
		containingDir:  containingDir,
		fromInferred:   strings.HasSuffix(containingFile, module.InferredTypesContainingFile),
		name:           typeRefName,
		mode:           mode,
		redirectConfig: redirectConfig,
	}
	if r.typeRefCache != nil {
		if cached, ok := r.typeRefCache[key]; ok {
			return cached
		}
	}
	tracedRes, trace := r.getTraceResolver().ResolveTypeReferenceDirective(typeRefName, containingFile, mode, redirect)
	var recovered module.PackageId
	if tracedRes != nil && tracedRes.IsResolved() &&
		tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
		if tracedRes.PackageId.Name != "" {
			recovered = tracedRes.PackageId
		} else {
			var suffixes []string
			if optionsForFile != nil {
				suffixes = optionsForFile.ModuleSuffixes
			}
			recovered = packageIDFromResolutionTrace(r.raw, trace, suffixes, r.compareOpts.UseCaseSensitiveFileNames)
		}
	}
	if r.typeRefCache == nil {
		r.typeRefCache = make(map[traceRecoveryKey]module.PackageId)
	}
	r.typeRefCache[key] = recovered
	return recovered
}

// packageIDFromResolutionTrace inspects the trace emitted by tsgo's resolver up
// to the first accepted file (`File_0_exists_use_it_as_a_name_resolution_result`),
// matching the exact directory package.json that loadNodeModuleFromDirectory
// consulted and slicing SubModuleName from the pre-realpath winning file path
// exactly as TypeScript's withPackageId does.
func packageIDFromResolutionTrace(
	raw *compiler.Program,
	trace []module.DiagAndArgs,
	moduleSuffixes []string,
	caseSensitive bool,
) module.PackageId {
	var activePkgDir string
	var activePkgJsonPath string
	var targets []string
	var expectTypesVersionsPattern bool
	var typesVersionsRemaining int

	reset := func() {
		activePkgDir = ""
		activePkgJsonPath = ""
		targets = nil
		expectTypesVersionsPattern = false
		typesVersionsRemaining = 0
	}

	var winningFile string
	for _, entry := range trace {
		switch entry.Message {
		case diagnostics.File_0_exists_use_it_as_a_name_resolution_result:
			if len(entry.Args) >= 1 {
				if s, ok := entry.Args[0].(string); ok {
					winningFile = s
				}
			}
		case diagnostics.Found_package_json_at_0,
			diagnostics.File_0_exists_according_to_earlier_cached_lookups:
			if len(entry.Args) >= 1 {
				if pkgJsonPath, ok := entry.Args[0].(string); ok && strings.HasSuffix(pkgJsonPath, "/package.json") {
					activePkgJsonPath = pkgJsonPath
					activePkgDir = tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgJsonPath))
					targets = nil
					expectTypesVersionsPattern = false
					typesVersionsRemaining = 0
				}
			}
		case diagnostics.X_package_json_has_0_field_1_that_references_2:
			if activePkgDir != "" && len(entry.Args) >= 3 {
				if target, ok := entry.Args[2].(string); ok && target != "" {
					targets = append(targets, tspath.NormalizePath(target))
				}
			}
		case diagnostics.X_package_json_has_a_typesVersions_entry_0_that_matches_compiler_version_1_looking_for_a_pattern_to_match_module_name_2:
			if activePkgDir != "" {
				expectTypesVersionsPattern = true
				typesVersionsRemaining = 0
			}
		case diagnostics.Module_name_0_matched_pattern_1:
			if expectTypesVersionsPattern {
				expectTypesVersionsPattern = false
				if len(entry.Args) >= 2 {
					if pattern, ok := entry.Args[1].(string); ok {
						if info := raw.GetPackageJsonInfo(activePkgJsonPath); info != nil && info.Exists() {
							if vp := info.Contents.GetVersionPaths(nil); vp.Exists() {
								if paths := vp.GetPaths(); paths != nil {
									typesVersionsRemaining = len(paths.GetOrZero(pattern))
								}
							}
						}
					}
				}
			}
		case diagnostics.Trying_substitution_0_candidate_module_location_Colon_1:
			if typesVersionsRemaining > 0 && activePkgDir != "" {
				typesVersionsRemaining--
				if len(entry.Args) >= 2 {
					if relPath, ok := entry.Args[1].(string); ok && relPath != "" {
						targets = append(targets, tspath.NormalizePath(tspath.CombinePaths(activePkgDir, relPath)))
					}
				}
			} else {
				reset()
			}
		case diagnostics.Resolving_module_0_from_1,
			diagnostics.Resolving_with_primary_search_path_0,
			diagnostics.Looking_up_in_node_modules_folder_initial_location_0,
			diagnostics.Loading_module_0_from_node_modules_folder_target_file_types_Colon_1,
			diagnostics.Loading_0_from_the_root_dir_1_candidate_location_2:
			reset()
		}
		if winningFile != "" {
			break
		}
	}

	if winningFile == "" || activePkgDir == "" {
		return module.PackageId{}
	}
	normWinning := tspath.NormalizePath(winningFile)
	if !winningFileMatchesDirectoryLoad(normWinning, activePkgDir, targets, moduleSuffixes, caseSensitive) {
		return module.PackageId{}
	}
	info := raw.GetPackageJsonInfo(activePkgJsonPath)
	if info == nil || !info.Exists() {
		return module.PackageId{}
	}
	name, ok := info.Contents.Name.GetValue()
	if !ok || name == "" {
		return module.PackageId{}
	}
	version, ok := info.Contents.Version.GetValue()
	if !ok || version == "" {
		return module.PackageId{}
	}
	// Match TypeScript's withPackageId / tsgo's getPackageId: slice directly
	// past PackageDirectory + "/" on the pre-realpath resolved file path.
	var subModuleName string
	if strings.HasSuffix(activePkgDir, "/") {
		if len(normWinning) > len(activePkgDir) {
			subModuleName = normWinning[len(activePkgDir):]
		}
	} else if len(normWinning) > len(activePkgDir)+1 {
		subModuleName = normWinning[len(activePkgDir)+1:]
	}
	return module.PackageId{
		Name:          name,
		Version:       version,
		SubModuleName: subModuleName,
	}
}

func winningFileMatchesDirectoryLoad(
	winning string,
	pkgDir string,
	targets []string,
	moduleSuffixes []string,
	caseSensitive bool,
) bool {
	canonWinning := tspath.GetCanonicalFileName(winning, caseSensitive)
	var canonSuffixes []string
	if len(moduleSuffixes) > 0 {
		canonSuffixes = make([]string, len(moduleSuffixes))
		for i, s := range moduleSuffixes {
			canonSuffixes[i] = tspath.GetCanonicalFileName(s, caseSensitive)
		}
	}
	for _, target := range targets {
		if winningFileMatchesTarget(canonWinning, target, canonSuffixes, caseSensitive) {
			return true
		}
	}
	indexTarget := tspath.GetCanonicalFileName(tspath.CombinePaths(pkgDir, "index"), caseSensitive)
	return matchesBaseWithSuffixAndExt(canonWinning, indexTarget, canonSuffixes)
}

func winningFileMatchesTarget(
	canonWinning string,
	target string,
	canonSuffixes []string,
	caseSensitive bool,
) bool {
	canonTarget := tspath.GetCanonicalFileName(tspath.RemoveTrailingDirectorySeparator(target), caseSensitive)
	if canonTarget == "" {
		return false
	}
	if matchesBaseWithSuffixAndExt(canonWinning, canonTarget, canonSuffixes) {
		return true
	}
	if matchesBaseWithSuffixAndExt(canonWinning, tspath.CombinePaths(canonTarget, "index"), canonSuffixes) {
		return true
	}
	if base := stripTargetExtension(canonTarget); base != "" {
		return matchesBaseWithSuffixAndExt(canonWinning, base, canonSuffixes)
	}
	return false
}

func matchesBaseWithSuffixAndExt(canonWinning string, canonBase string, canonSuffixes []string) bool {
	if canonWinning == canonBase {
		return true
	}
	checkSuffix := func(suffix string) bool {
		prefix := canonBase + suffix
		if canonWinning == prefix {
			return true
		}
		if !strings.HasPrefix(canonWinning, prefix) {
			return false
		}
		rest := canonWinning[len(prefix):]
		return len(rest) > 0 && rest[0] == '.' && !strings.Contains(rest, "/")
	}
	if len(canonSuffixes) == 0 {
		return checkSuffix("")
	}
	for _, suffix := range canonSuffixes {
		if checkSuffix(suffix) {
			return true
		}
	}
	return false
}

func stripTargetExtension(target string) string {
	if ext := tspath.TryGetExtensionFromPath(target); ext != "" {
		return target[:len(target)-len(ext)]
	}
	base := tspath.GetBaseFileName(target)
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		return target[:len(target)-(len(base)-dot)]
	}
	return ""
}

func (b *compilerBackend) sourceFiles() []*ast.SourceFile { return b.raw.SourceFiles() }
func (b *compilerBackend) rootFileNames() []string        { return b.raw.CommandLine().FileNames() }
func (b *compilerBackend) ownsSourceFile(file *ast.SourceFile) bool {
	return b.raw.GetSourceFileByPath(file.Path()) == file
}
func (b *compilerBackend) compilerOptions() *core.CompilerOptions { return b.raw.Options() }
func (b *compilerBackend) fileSystem() vfs.FS                     { return b.raw.Host().FS() }
func (b *compilerBackend) workingDirectory() string               { return b.raw.Host().GetCurrentDirectory() }
func (b *compilerBackend) defaultLibraryPath() string             { return b.raw.Host().DefaultLibraryPath() }
func (b *compilerBackend) nearestPackageJSONDirectory(directory string) string {
	return b.raw.GetNearestAncestorDirectoryWithPackageJson(directory)
}
func (b *compilerBackend) fileExists(path string) bool { return b.raw.FileExists(path) }
func (b *compilerBackend) modeForUsageLocation(file ast.HasFileName, location *ast.StringLiteralLike) core.ResolutionMode {
	return b.raw.GetModeForUsageLocation(file, location)
}
func (b *compilerBackend) resolvedModule(file ast.HasFileName, name string, mode core.ResolutionMode) *module.ResolvedModule {
	return b.raw.GetResolvedModule(file, name, mode)
}
func (b *compilerBackend) resolveModuleName(name string, containingFile string, mode core.ResolutionMode) *module.ResolvedModule {
	return b.raw.ResolveModuleName(name, containingFile, mode)
}
func (b *compilerBackend) resolutionRedirect(file *ast.SourceFile) (module.ResolvedProjectReference, string) {
	var ref module.ResolvedProjectReference
	if redirect := b.raw.GetRedirectForResolution(file); redirect != nil {
		ref = redirect
	}
	return ref, b.raw.GetSourceOfProjectReferenceIfOutputIncluded(file)
}
func (b *compilerBackend) sourceFileForResolvedModule(fileName string) *ast.SourceFile {
	return b.raw.GetSourceFileForResolvedModule(fileName)
}
func (b *compilerBackend) sourceFile(fileName string) *ast.SourceFile {
	return b.raw.GetSourceFile(fileName)
}
func (b *compilerBackend) sourceFileByPath(path tspath.Path) *ast.SourceFile {
	return b.raw.GetSourceFileByPath(path)
}
func (b *compilerBackend) sourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData {
	return b.raw.GetSourceFileMetaData(file.Path())
}
func (b *compilerBackend) syntacticDiagnostics(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic {
	return b.raw.GetSyntacticDiagnostics(ctx, file)
}
func (b *compilerBackend) isSourceFileDefaultLibrary(file *ast.SourceFile) bool {
	return b.raw.IsSourceFileDefaultLibrary(file.Path())
}
func (b *compilerBackend) isSourceFileFromExternalLibrary(file *ast.SourceFile) bool {
	return b.raw.IsSourceFileFromExternalLibrary(file)
}
func (b *compilerBackend) contentMapperExtensions() []string {
	return b.raw.CommandLine().ContentMapperExtensions()
}
func (b *compilerBackend) knownSourceFileName(string) string { return "" }
func (b *compilerBackend) resolutionContextForPath(path tspath.Path, defaultFile string) (*core.CompilerOptions, module.ResolvedProjectReference, string) {
	if sf := b.raw.GetSourceFileByPath(path); sf != nil {
		var redirect module.ResolvedProjectReference
		if r := b.raw.GetRedirectForResolution(sf); r != nil {
			redirect = r
		}
		containingFile := sf.FileName()
		if src := b.raw.GetSourceOfProjectReferenceIfOutputIncluded(sf); src != "" {
			containingFile = src
		}
		return module.GetCompilerOptionsWithRedirect(b.raw.Options(), redirect), redirect, containingFile
	}
	return b.raw.Options(), nil, defaultFile
}

func (b *compilerBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.Path][]string {
	currDir := b.raw.Host().GetCurrentDirectory()
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: b.raw.Host().FS().UseCaseSensitiveFileNames(),
		CurrentDirectory:          currDir,
	}
	autoDir := currDir
	if opts := b.raw.Options(); opts != nil && opts.ConfigFilePath != "" {
		autoDir = tspath.GetDirectoryPath(opts.ConfigFilePath)
	}
	autoContainingFile := tspath.CombinePaths(autoDir, module.InferredTypesContainingFile)
	recoverer := newPackageIDRecoverer(b.raw, compareOpts)
	return packageNamesFromResolutions(
		getSourceFile,
		b.raw.GetResolvedModules(),
		b.raw.GetResolvedTypeReferenceDirectives(),
		func(containingPath tspath.Path, key module.ModeAwareCacheKey, res *module.ResolvedModule) module.PackageId {
			opts, redirect, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return recoverer.modulePackageID(opts, redirect, file, key.Name, key.Mode, res)
		},
		func(containingPath tspath.Path, key module.ModeAwareCacheKey, res *module.ResolvedTypeReferenceDirective) module.PackageId {
			opts, redirect, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return recoverer.typeRefPackageID(opts, redirect, file, key.Name, key.Mode, res)
		},
	)
}

func (b *compilerBackend) sourceFilePackageNames() []PackageNameEntry {
	raw := b.raw
	resolvedModules := raw.GetResolvedModules()
	typeResolutions := raw.GetResolvedTypeReferenceDirectives()
	if len(resolvedModules) == 0 && len(typeResolutions) == 0 {
		return nil
	}

	var maxDepth int
	if opts := raw.Options(); opts != nil && opts.MaxNodeModuleJsDepth != nil {
		maxDepth = *opts.MaxNodeModuleJsDepth
	}

	currDir := raw.Host().GetCurrentDirectory()
	caseSensitive := raw.Host().FS().UseCaseSensitiveFileNames()
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: caseSensitive,
		CurrentDirectory:          currDir,
	}
	toPath := func(fileName string) tspath.Path {
		return tspath.ToPath(fileName, currDir, caseSensitive)
	}
	autoDir := currDir
	if opts := raw.Options(); opts != nil && opts.ConfigFilePath != "" {
		autoDir = tspath.GetDirectoryPath(opts.ConfigFilePath)
	}
	autoContainingFile := tspath.CombinePaths(autoDir, module.InferredTypesContainingFile)
	defaultLibDir := tspath.GetNormalizedAbsolutePath(raw.Host().DefaultLibraryPath(), currDir)
	recoverer := newPackageIDRecoverer(raw, compareOpts)

	libSourceFile := func(libFileName string) *ast.SourceFile {
		if libFileName == "" {
			return nil
		}
		if opts := raw.Options(); opts != nil && opts.LibReplacement.IsTrue() && libFileName != "lib.d.ts" {
			resolveFrom := tspath.CombinePaths(autoDir, "__lib_node_modules_lookup_"+libFileName+"__.ts")
			if fileMods := resolvedModules[toPath(resolveFrom)]; len(fileMods) > 0 {
				for _, res := range fileMods {
					if res != nil && res.IsResolved() {
						if sf := raw.GetSourceFileByPath(toPath(res.ResolvedFileName)); sf != nil {
							return sf
						}
					}
				}
			}
		}
		return raw.GetSourceFileByPath(toPath(tspath.CombinePaths(defaultLibDir, libFileName)))
	}

	var entries []PackageNameEntry
	seenPaths := make(map[tspath.Path]bool)
	lowestDepth := make(map[*ast.SourceFile]int)

	var visitFile func(file *ast.SourceFile, depth int)
	recordAndVisit := func(fileName string, packageID module.PackageId, depth int) {
		if fileName == "" {
			return
		}
		path := toPath(fileName)
		// Only files actually admitted into the Program belong in
		// sourceFileToPackageName (excludes e.g. JS-only packages when allowJs
		// is false, elided imports, and unloaded files).
		target := raw.GetSourceFileByPath(path)
		if target == nil {
			return
		}
		if !seenPaths[path] {
			seenPaths[path] = true
			if packageID.Name != "" {
				entries = append(entries, PackageNameEntry{
					Path: path,
					Name: packageID.PackageName(),
				})
			}
		}
		// Redirected duplicate package installs share target's SourceFile with
		// target.Path() != path; neither TypeScript nor tsgo traverses subtasks
		// through a redirected duplicate.
		if target.Path() == path {
			visitFile(target, depth)
		}
	}
	visitModuleRes := func(
		file *ast.SourceFile,
		optionsForFile *core.CompilerOptions,
		redirect module.ResolvedProjectReference,
		containingFile string,
		moduleName string,
		mode core.ResolutionMode,
		res *module.ResolvedModule,
		depth int,
	) {
		if res == nil || !res.IsResolved() {
			return
		}
		resolvedFileName := res.ResolvedFileName
		isJsFile := !res.ResolvedUsingExtraExtensions &&
			!tspath.FileExtensionIsOneOf(resolvedFileName, tspath.SupportedTSExtensionsWithJsonFlat) &&
			raw.GetRedirectForResolution(ast.NewHasFileName(resolvedFileName, toPath(resolvedFileName))) == nil
		if isJsFile && (optionsForFile == nil || !optionsForFile.GetAllowJS()) {
			return
		}
		if optionsForFile != nil && module.GetResolutionDiagnostic(optionsForFile, res, file) != nil {
			return
		}
		nextDepth := depth
		if res.IsExternalLibraryImport {
			nextDepth++
		}
		isJsFileFromNodeModules := res.IsExternalLibraryImport && isJsFile && strings.Contains(resolvedFileName, "/node_modules/")
		if isJsFileFromNodeModules && nextDepth > maxDepth {
			return
		}
		pkgID := recoverer.modulePackageID(optionsForFile, redirect, containingFile, moduleName, mode, res)
		recordAndVisit(resolvedFileName, pkgID, nextDepth)
	}
	visitTypeRes := func(
		optionsForFile *core.CompilerOptions,
		redirect module.ResolvedProjectReference,
		containingFile string,
		typeRefName string,
		mode core.ResolutionMode,
		res *module.ResolvedTypeReferenceDirective,
		depth int,
	) {
		if res == nil || !res.IsResolved() {
			return
		}
		nextDepth := depth
		if res.IsExternalLibraryImport {
			nextDepth++
		}
		pkgID := recoverer.typeRefPackageID(optionsForFile, redirect, containingFile, typeRefName, mode, res)
		recordAndVisit(res.ResolvedFileName, pkgID, nextDepth)
	}
	visitImplicit := func(
		file *ast.SourceFile,
		optionsForFile *core.CompilerOptions,
		redirect module.ResolvedProjectReference,
		containingFile string,
		name string,
		depth int,
	) {
		if name == "" {
			return
		}
		fileMods := resolvedModules[file.Path()]
		if len(fileMods) == 0 {
			return
		}
		mode := raw.GetDefaultResolutionModeForFile(file)
		if res := fileMods[module.ModeAwareCacheKey{Name: name, Mode: mode}]; res != nil {
			visitModuleRes(file, optionsForFile, redirect, containingFile, name, mode, res, depth)
			return
		}
		for key, res := range fileMods {
			if key.Name == name && res != nil {
				visitModuleRes(file, optionsForFile, redirect, containingFile, name, key.Mode, res, depth)
				return
			}
		}
	}

	visitFile = func(file *ast.SourceFile, depth int) {
		if file == nil {
			return
		}
		if prev, ok := lowestDepth[file]; ok && depth >= prev {
			return
		}
		lowestDepth[file] = depth
		seenPaths[file.Path()] = true

		var redirect module.ResolvedProjectReference
		if r := raw.GetRedirectForResolution(file); r != nil {
			redirect = r
		}
		optionsForFile := module.GetCompilerOptionsWithRedirect(raw.Options(), redirect)
		containingFile := file.FileName()
		if src := raw.GetSourceOfProjectReferenceIfOutputIncluded(file); src != "" {
			containingFile = src
		}
		noResolve := optionsForFile != nil && optionsForFile.NoResolve.IsTrue()
		if !noResolve {
			for _, ref := range file.ReferencedFiles {
				visitFile(raw.GetSourceFileFromReference(file, ref), depth)
			}
			for _, ref := range file.TypeReferenceDirectives {
				mode := ref.ResolutionMode
				if mode == core.ResolutionModeNone {
					mode = raw.GetDefaultResolutionModeForFile(file)
				}
				visitTypeRes(optionsForFile, redirect, containingFile, ref.FileName, mode, raw.GetResolvedTypeReferenceDirectiveFromTypeReferenceDirective(ref, file), depth)
			}
		}
		// Triple-slash lib references run before module imports (and even under
		// `noResolve: true`), matching TypeScript's findSourceFileWorker order.
		if raw.Options() == nil || !raw.Options().NoLib.IsTrue() {
			for _, ref := range file.LibReferenceDirectives {
				if libFileName, ok := tsoptions.GetLibFileName(ref.FileName); ok {
					visitFile(libSourceFile(libFileName), depth)
				}
			}
		}
		if !noResolve {
			isJS := ast.IsSourceFileJS(file)
			if optionsForFile != nil && optionsForFile.ImportHelpers.IsTrue() &&
				(isJS || (!file.IsDeclarationFile && (optionsForFile.GetIsolatedModules() || ast.IsExternalModule(file)))) {
				visitImplicit(file, optionsForFile, redirect, containingFile, "tslib", depth)
			}
			if optionsForFile != nil && (isJS || file.ScriptKind == core.ScriptKindTSX) {
				if jsxImport := ast.GetJSXRuntimeImport(ast.GetJSXImplicitImportBase(optionsForFile, file), optionsForFile); jsxImport != "" {
					visitImplicit(file, optionsForFile, redirect, containingFile, jsxImport, depth)
				}
			}
			for _, imp := range file.Imports() {
				if !ast.IsInJSFile(imp) && imp.Flags&ast.NodeFlagsJSDoc != 0 {
					continue
				}
				mode := raw.GetModeForUsageLocation(file, imp)
				visitModuleRes(file, optionsForFile, redirect, containingFile, imp.Text(), mode, raw.GetResolvedModuleFromModuleSpecifier(file, imp), depth)
			}
		}
		for _, sup := range file.SupplementalSourceFiles() {
			visitFile(sup, depth)
		}
	}

	rootNames := raw.CommandLine().FileNames()
	for _, rootName := range rootNames {
		visitFile(raw.GetSourceFile(rootName), 0)
	}

	// Match TypeScript's createProgram order: root files -> automatic type
	// directives (`compilerOptions.types` / `@types/*`, even under `noResolve`)
	// -> program-level `compilerOptions.lib` / default lib files.
	if len(rootNames) > 0 {
		autoPath := toPath(autoContainingFile)
		if autoRes := typeResolutions[autoPath]; len(autoRes) > 0 {
			for _, name := range module.GetAutomaticTypeDirectiveNames(raw.Options(), raw.Host()) {
				visitTypeRes(raw.Options(), nil, autoContainingFile, name, core.ResolutionModeNone, autoRes[module.ModeAwareCacheKey{Name: name, Mode: core.ResolutionModeNone}], 0)
			}
		}
		if raw.Options() == nil || !raw.Options().NoLib.IsTrue() {
			opts := raw.Options()
			if opts == nil || opts.Lib == nil {
				visitFile(libSourceFile(tsoptions.GetDefaultLibFileName(opts)), 0)
			} else {
				for _, lib := range opts.Lib {
					if libFileName, ok := tsoptions.GetLibFileName(lib); ok {
						visitFile(libSourceFile(libFileName), 0)
					}
				}
			}
		}
	}

	return entries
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
func (b *compilerBackend) noEmitDiagnostics(ctx context.Context) []*ast.Diagnostic {
	return collectNoEmitDiagnostics(ctx, b)
}
func (b *compilerBackend) hasReclaimableCheckerPool() bool {
	_, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool)
	return ok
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
	if b.raw.SingleThreaded() {
		return 1
	}
	if configured := b.raw.Options().Checkers; configured != nil {
		return max(1, *configured)
	}
	return defaultMaxCheckers
}
func (b *compilerBackend) shrinkCheckersAfterNative(anchor *ast.SourceFile) {
	if pool, ok := b.raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
		pool.ShrinkToAnchor(anchor)
	}
}

func (s *parsedBackend) sourceFiles() []*ast.SourceFile { return s.files }
func (s *parsedBackend) rootFileNames() []string {
	roots := make([]string, len(s.files))
	for index, file := range s.files {
		roots[index] = file.FileName()
	}
	return roots
}
func (s *parsedBackend) ownsSourceFile(file *ast.SourceFile) bool {
	return s.sourcesByPath[file.Path()] == file
}
func (s *parsedBackend) compilerOptions() *core.CompilerOptions { return s.options }
func (s *parsedBackend) fileSystem() vfs.FS                     { return s.fs }
func (s *parsedBackend) workingDirectory() string               { return s.currentDirectory }
func (s *parsedBackend) defaultLibraryPath() string             { return s.host.DefaultLibraryPath() }
func (s *parsedBackend) nearestPackageJSONDirectory(directory string) string {
	scope := s.resolver.GetPackageScopeForPath(directory)
	if scope.Exists() {
		return scope.PackageDirectory
	}
	return ""
}
func (s *parsedBackend) fileExists(path string) bool { return s.fs != nil && s.fs.FileExists(path) }
func (s *parsedBackend) modeForUsageLocation(file ast.HasFileName, location *ast.StringLiteralLike) core.ResolutionMode {
	if file == nil {
		return core.ResolutionModeNone
	}
	return compiler.GetModeForUsageLocation(file.FileName(), s.metadataByPath[file.Path()], location, s.options)
}
func (s *parsedBackend) resolvedModule(file ast.HasFileName, name string, mode core.ResolutionMode) *module.ResolvedModule {
	if file == nil {
		return nil
	}
	return s.resolvedModules[file.Path()][module.ModeAwareCacheKey{Name: name, Mode: mode}]
}
func (s *parsedBackend) resolveModuleName(name string, containingFile string, mode core.ResolutionMode) *module.ResolvedModule {
	resolved, _ := s.resolver.ResolveModuleName(name, containingFile, mode, nil)
	return resolved
}
func (s *parsedBackend) resolutionRedirect(file *ast.SourceFile) (module.ResolvedProjectReference, string) {
	return nil, file.FileName()
}
func (s *parsedBackend) sourceFileForResolvedModule(fileName string) *ast.SourceFile {
	return s.sourceFile(fileName)
}
func (s *parsedBackend) sourceFileByPath(path tspath.Path) *ast.SourceFile {
	return s.sourcesByPath[path]
}
func (s *parsedBackend) knownSourceFileName(fileName string) string {
	if len(s.knownRootPaths) == 0 {
		return ""
	}
	path := tspath.ToPath(fileName, s.currentDirectory, s.fs.UseCaseSensitiveFileNames())
	return s.knownRootPaths[path]
}
func (s *parsedBackend) sourceFileMetadata(file *ast.SourceFile) ast.SourceFileMetaData {
	return s.metadataByPath[file.Path()]
}
func (s *parsedBackend) syntacticDiagnostics(_ context.Context, file *ast.SourceFile) []*ast.Diagnostic {
	return s.syntacticDiagnosticsByPath[file.Path()]
}
func (s *parsedBackend) isSourceFileDefaultLibrary(file *ast.SourceFile) bool {
	if file == nil || len(s.defaultLibPaths) == 0 {
		return false
	}
	_, ok := s.defaultLibPaths[file.Path()]
	return ok
}
func (s *parsedBackend) isSourceFileFromExternalLibrary(*ast.SourceFile) bool { return false }
func (s *parsedBackend) contentMapperExtensions() []string                    { return nil }
func (s *parsedBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.Path][]string {
	return packageNamesFromResolutions(getSourceFile, s.resolvedModules, nil, nil, nil)
}
func (s *parsedBackend) sourceFilePackageNames() []PackageNameEntry {
	if len(s.resolvedModules) == 0 {
		return nil
	}
	caseSensitive := s.fs != nil && s.fs.UseCaseSensitiveFileNames()
	var entries []PackageNameEntry
	seen := make(map[tspath.Path]bool)
	for _, file := range s.files {
		for _, imp := range file.Imports() {
			mode := s.modeForUsageLocation(file, imp)
			res := s.resolvedModule(file, imp.Text(), mode)
			if res == nil || !res.IsResolved() || res.PackageId.Name == "" {
				continue
			}
			path := tspath.ToPath(res.ResolvedFileName, s.currentDirectory, caseSensitive)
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
