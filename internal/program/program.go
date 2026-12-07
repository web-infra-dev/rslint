package program

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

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
// NameUTF16 is set only when UTF-16 subpath slicing leaves an unpaired
// surrogate so JS consumers can reconstruct the exact code unit sequence.
type PackageNameEntry struct {
	Path      tspath.Path
	Name      string
	NameUTF16 []uint16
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

type singleTypeRootKey struct {
	opts     *core.CompilerOptions
	typeRoot string
}

type recoveredPackageID struct {
	id        module.PackageId
	nameUTF16 []uint16
}

var errReadOnlySnapshotFS = errors.New("program snapshot fs is read-only")

// programSnapshotFS implements vfs.FS purely from a compiler.Program's frozen
// in-memory state (loaded source files, symlink original paths, and cached
// package.json entries) so PackageId recovery and automatic type directive
// discovery never read live disk state.
type programSnapshotFS struct {
	raw            *compiler.Program
	currDir        string
	caseSensitive  bool
	frozenPkgCache *compiler.FrozenPackageJsonInfoCache
	extraFiles     map[tspath.Path]bool
	knownDirs      map[tspath.Path]bool
	realPaths      map[tspath.Path]string
	origPaths      []string
	childDirsBuilt bool
	childDirs      map[tspath.Path][]string
}

func newProgramSnapshotFS(
	raw *compiler.Program,
) (*programSnapshotFS, *compiler.FrozenPackageJsonInfoCache) {
	currDir := raw.Host().GetCurrentDirectory()
	caseSensitive := raw.Host().FS().UseCaseSensitiveFileNames()
	fileHint := len(raw.SourceFiles())
	fs := &programSnapshotFS{
		raw:           raw,
		currDir:       currDir,
		caseSensitive: caseSensitive,
		knownDirs:     make(map[tspath.Path]bool, fileHint),
	}
	fs.addDirPath(fs.toPath(currDir))
	for _, sf := range raw.SourceFiles() {
		fs.addDirPath(tspath.Path(tspath.GetDirectoryPath(string(sf.Path()))))
	}
	for _, fileMods := range raw.GetResolvedModules() {
		for _, res := range fileMods {
			if res == nil || res.OriginalPath == "" || !res.IsResolved() {
				continue
			}
			fs.addSymlinkFile(res.OriginalPath, res.ResolvedFileName)
		}
	}
	for _, fileTypes := range raw.GetResolvedTypeReferenceDirectives() {
		for _, res := range fileTypes {
			if res == nil || res.OriginalPath == "" || !res.IsResolved() {
				continue
			}
			fs.addSymlinkFile(res.OriginalPath, res.ResolvedFileName)
		}
	}
	frozenPkgCache := compiler.NewFrozenPackageJsonInfoCache(raw, func(key tspath.Path) {
		fs.addDirPath(tspath.Path(tspath.GetDirectoryPath(string(key))))
	})
	fs.frozenPkgCache = frozenPkgCache
	return fs, frozenPkgCache
}

func (s *programSnapshotFS) toPath(fileName string) tspath.Path {
	return tspath.ToPath(fileName, s.currDir, s.caseSensitive)
}

func (s *programSnapshotFS) addSymlinkFile(originalPath string, resolvedFileName string) {
	norm := tspath.NormalizePath(originalPath)
	p := s.toPath(norm)
	if s.extraFiles == nil {
		s.extraFiles = make(map[tspath.Path]bool)
		s.realPaths = make(map[tspath.Path]string)
	}
	if !s.extraFiles[p] {
		s.extraFiles[p] = true
		s.origPaths = append(s.origPaths, norm)
		s.addDirPath(tspath.Path(tspath.GetDirectoryPath(string(p))))
	}
	s.realPaths[p] = resolvedFileName
}

func (s *programSnapshotFS) addDirPath(dir tspath.Path) {
	cur := tspath.Path(tspath.RemoveTrailingDirectorySeparator(string(dir)))
	for cur != "" {
		if s.knownDirs[cur] {
			return
		}
		s.knownDirs[cur] = true
		parent := tspath.Path(tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(string(cur))))
		if parent == cur {
			return
		}
		cur = parent
	}
}

func (s *programSnapshotFS) ensureChildDirs() {
	if s.childDirsBuilt {
		return
	}
	s.childDirsBuilt = true
	s.childDirs = make(map[tspath.Path][]string)
	seen := make(map[tspath.Path]bool, len(s.knownDirs))
	addChildDirs := func(dir string) {
		if dir == "" {
			return
		}
		cur := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir))
		for cur != "" {
			p := s.toPath(cur)
			if seen[p] {
				return
			}
			seen[p] = true
			parent := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(cur))
			if parent == cur {
				return
			}
			parentPath := s.toPath(parent)
			s.childDirs[parentPath] = append(s.childDirs[parentPath], tspath.GetBaseFileName(cur))
			cur = parent
		}
	}
	addChildDirs(s.currDir)
	for _, sf := range s.raw.SourceFiles() {
		addChildDirs(tspath.GetDirectoryPath(tspath.NormalizePath(sf.FileName())))
	}
	for _, orig := range s.origPaths {
		addChildDirs(tspath.GetDirectoryPath(orig))
	}
	s.frozenPkgCache.Range(func(key tspath.Path, meta compiler.PackageJsonMeta) bool {
		// Record meta.PackageDirectory before falling back to key so childDirs
		// keeps original directory casing on case-insensitive filesystems.
		if meta.DirectoryExists || meta.Exists {
			if meta.PackageDirectory != "" {
				addChildDirs(meta.PackageDirectory)
			} else {
				addChildDirs(tspath.GetDirectoryPath(string(key)))
			}
		}
		return true
	})
}

func (s *programSnapshotFS) UseCaseSensitiveFileNames() bool { return s.caseSensitive }
func (s *programSnapshotFS) FileExists(path string) bool {
	p := s.toPath(path)
	if s.raw.GetSourceFileByPath(p) != nil || s.extraFiles[p] {
		return true
	}
	if strings.HasSuffix(string(p), "/package.json") {
		if meta, ok := s.frozenPkgCache.Lookup(p); ok && meta.Exists {
			return true
		}
	}
	return false
}
func (s *programSnapshotFS) ReadFile(path string) (string, bool) {
	p := s.toPath(path)
	if strings.HasSuffix(string(p), "/package.json") {
		if meta, ok := s.frozenPkgCache.Lookup(p); ok && meta.Exists && meta.TypingsNull {
			return `{"typings":null}`, true
		}
	}
	return "", false
}
func (s *programSnapshotFS) WriteFile(string, string) error  { return errReadOnlySnapshotFS }
func (s *programSnapshotFS) AppendFile(string, string) error { return errReadOnlySnapshotFS }
func (s *programSnapshotFS) Remove(string) error             { return errReadOnlySnapshotFS }
func (s *programSnapshotFS) Chtimes(string, time.Time, time.Time) error {
	return errReadOnlySnapshotFS
}
func (s *programSnapshotFS) DirectoryExists(path string) bool {
	return s.knownDirs[s.toPath(tspath.RemoveTrailingDirectorySeparator(path))]
}
func (s *programSnapshotFS) GetAccessibleEntries(dir string) vfs.Entries {
	s.ensureChildDirs()
	dirs := s.childDirs[s.toPath(tspath.RemoveTrailingDirectorySeparator(dir))]
	if len(dirs) == 0 {
		return vfs.Entries{}
	}
	out := slices.Clone(dirs)
	slices.SortFunc(out, compareUTF16)
	return vfs.Entries{Directories: out}
}
func (s *programSnapshotFS) Stat(string) vfs.FileInfo              { return nil }
func (s *programSnapshotFS) WalkDir(string, vfs.WalkDirFunc) error { return nil }
func (s *programSnapshotFS) Realpath(path string) string {
	if len(s.realPaths) == 0 {
		return path
	}
	if rp, ok := s.realPaths[s.toPath(path)]; ok {
		return rp
	}
	return path
}

type programSnapshotHost struct {
	fs      vfs.FS
	currDir string
}

func (h *programSnapshotHost) FS() vfs.FS                  { return h.fs }
func (h *programSnapshotHost) GetCurrentDirectory() string { return h.currDir }

// packageIDRecoverer recovers PackageId values omitted by tsgo's
// loadNodeModuleFromDirectory (resolveTypeReferenceDirective,
// resolveFromTypeRoot, and nodeLoadModuleByRelativeName) and corrects UTF-16
// subpath slicing by tracing the exact resolution through tsgo's own
// module.Resolver against a lazily constructed frozen in-memory snapshot.
type packageIDRecoverer struct {
	raw                      *compiler.Program
	compareOpts              tspath.ComparePathsOptions
	frozenPkgCache           *compiler.FrozenPackageJsonInfoCache
	snapshotHost             module.ResolutionHost
	traceResolvers           map[*core.CompilerOptions]*module.Resolver
	noTypeRootsResolvers     map[*core.CompilerOptions]*module.Resolver
	singleTypeRootResolvers  map[singleTypeRootKey]*module.Resolver
	parsedPaths              map[*core.CompilerOptions]*module.ParsedPatterns
	moduleCache              map[traceRecoveryKey]recoveredPackageID
	typeRefCache             map[traceRecoveryKey]recoveredPackageID
	hasNonASCIIPkgDirChecked bool
	hasNonASCIIPkgDir        bool
}

func newPackageIDRecoverer(raw *compiler.Program, compareOpts tspath.ComparePathsOptions) *packageIDRecoverer {
	return &packageIDRecoverer{
		raw:         raw,
		compareOpts: compareOpts,
	}
}

func (r *packageIDRecoverer) ensureSnapshot() {
	if r.snapshotHost != nil {
		return
	}
	snapshotFS, frozenPkgCache := newProgramSnapshotFS(r.raw)
	r.frozenPkgCache = frozenPkgCache
	r.snapshotHost = &programSnapshotHost{
		fs:      snapshotFS,
		currDir: r.compareOpts.CurrentDirectory,
	}
}

func (r *packageIDRecoverer) getSnapshotHost() module.ResolutionHost {
	r.ensureSnapshot()
	return r.snapshotHost
}

func (r *packageIDRecoverer) toPath(fileName string) tspath.Path {
	return tspath.ToPath(fileName, r.compareOpts.CurrentDirectory, r.compareOpts.UseCaseSensitiveFileNames)
}

func (r *packageIDRecoverer) getTraceResolver(optionsForFile *core.CompilerOptions) *module.Resolver {
	r.ensureSnapshot()
	if r.traceResolvers == nil {
		r.traceResolvers = make(map[*core.CompilerOptions]*module.Resolver)
	}
	if cached, ok := r.traceResolvers[optionsForFile]; ok {
		return cached
	}
	var opts *core.CompilerOptions
	if optionsForFile != nil {
		opts = optionsForFile.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	resolver := r.frozenPkgCache.NewResolver(r.snapshotHost, opts)
	r.traceResolvers[optionsForFile] = resolver
	return resolver
}

func (r *packageIDRecoverer) getNoTypeRootsTraceResolver(optionsForFile *core.CompilerOptions) *module.Resolver {
	r.ensureSnapshot()
	if r.noTypeRootsResolvers == nil {
		r.noTypeRootsResolvers = make(map[*core.CompilerOptions]*module.Resolver)
	}
	if cached, ok := r.noTypeRootsResolvers[optionsForFile]; ok {
		return cached
	}
	var opts *core.CompilerOptions
	if optionsForFile != nil {
		opts = optionsForFile.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	opts.TypeRoots = nil
	resolver := r.frozenPkgCache.NewResolver(r.snapshotHost, opts)
	r.noTypeRootsResolvers[optionsForFile] = resolver
	return resolver
}

func (r *packageIDRecoverer) getSingleTypeRootResolver(
	optionsForFile *core.CompilerOptions,
	typeRoot string,
) *module.Resolver {
	r.ensureSnapshot()
	if r.singleTypeRootResolvers == nil {
		r.singleTypeRootResolvers = make(map[singleTypeRootKey]*module.Resolver)
	}
	key := singleTypeRootKey{opts: optionsForFile, typeRoot: typeRoot}
	if cached, ok := r.singleTypeRootResolvers[key]; ok {
		return cached
	}
	var opts *core.CompilerOptions
	if optionsForFile != nil {
		opts = optionsForFile.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	opts.TypeRoots = []string{typeRoot}
	resolver := r.frozenPkgCache.NewResolver(r.snapshotHost, opts)
	r.singleTypeRootResolvers[key] = resolver
	return resolver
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

// resolveFromSingleTypeRoot runs tsgo's primary typeRoot lookup for exactly one
// configured typeRoot (with fromInferredTypesContainingFile=true so secondary
// node_modules lookup is skipped). Testing each configured typeRoot in
// isolation prevents a failed typeRoot's manifest from ever bleeding into a
// later typeRoot's resolution trace.
func (r *packageIDRecoverer) resolveFromSingleTypeRoot(
	optionsForFile *core.CompilerOptions,
	containingDir string,
	name string,
	mode core.ResolutionMode,
	typeRoot string,
	wantResolvedFile string,
) (recoveredPackageID, bool) {
	resolver := r.getSingleTypeRootResolver(optionsForFile, typeRoot)
	inferredFile := tspath.CombinePaths(containingDir, module.InferredTypesContainingFile)
	tracedRes, trace := resolver.ResolveTypeReferenceDirective(name, inferredFile, mode, nil)
	if tracedRes == nil || !tracedRes.IsResolved() {
		return recoveredPackageID{}, false
	}
	if tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(wantResolvedFile), r.compareOpts) != 0 {
		return recoveredPackageID{}, true
	}
	if tracedRes.PackageId.Name != "" {
		if !r.needsUTF16PackageIDReslice(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId) {
			return recoveredPackageID{id: tracedRes.PackageId}, true
		}
		return r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath), true
	}
	if recovered := r.packageIDFromTrace(trace, false); recovered.id.Name != "" {
		return recovered, true
	}
	return recoveredPackageID{}, true
}

func (r *packageIDRecoverer) modulePackageID(
	optionsForFile *core.CompilerOptions,
	redirect module.ResolvedProjectReference,
	containingFile string,
	moduleName string,
	mode core.ResolutionMode,
	res *module.ResolvedModule,
) recoveredPackageID {
	if res == nil || !res.IsResolved() {
		return recoveredPackageID{}
	}
	containingDir := tspath.GetDirectoryPath(containingFile)
	resliceExisting := false
	if res.PackageId.Name != "" {
		if moduleName == "" || containingFile == "" ||
			!r.needsUTF16PackageIDReslice(res.ResolvedFileName, res.OriginalPath, res.PackageId) {
			return recoveredPackageID{id: res.PackageId}
		}
		resliceExisting = true
	}
	if moduleName == "" || containingFile == "" {
		return recoveredPackageID{}
	}
	isRelative := tspath.IsExternalModuleNameRelative(moduleName)
	hasTypeRoots := optionsForFile != nil && optionsForFile.TypeRoots != nil
	if !resliceExisting {
		// Fast path: tsgo's loadNodeModuleFromDirectory is reachable for module
		// imports only via relative/rootDirs directory lookups, matching tsconfig
		// paths, or custom typeRoots.
		if isRelative {
			candidate := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(moduleName, containingDir))
			hasRootDirs := optionsForFile != nil && len(optionsForFile.RootDirs) > 0
			r.ensureSnapshot()
			meta, _ := r.frozenPkgCache.Lookup(r.toPath(tspath.CombinePaths(candidate, "package.json")))
			if !hasRootDirs && !meta.Exists {
				return recoveredPackageID{}
			}
		} else {
			matchesPaths := false
			if parsed := r.getParsedPaths(optionsForFile); parsed != nil {
				matched := module.MatchPatternOrExact(parsed, moduleName)
				matchesPaths = matched.IsValid()
			}
			if !hasTypeRoots && !matchesPaths {
				return recoveredPackageID{}
			}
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
	var recovered recoveredPackageID
	if resliceExisting {
		tracedRes, trace := r.getTraceResolver(optionsForFile).ResolveModuleName(moduleName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() &&
			tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
			recovered = r.reslicePackageIDFromTrace(trace, res.PackageId, res.ResolvedFileName, res.OriginalPath)
		} else {
			recovered = recoveredPackageID{id: res.PackageId}
		}
	} else if isRelative {
		tracedRes, trace := r.getTraceResolver(optionsForFile).ResolveModuleName(moduleName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() &&
			tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
			if tracedRes.PackageId.Name != "" {
				if !r.needsUTF16PackageIDReslice(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId) {
					recovered = recoveredPackageID{id: tracedRes.PackageId}
				} else {
					recovered = r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath)
				}
			} else {
				recovered = r.packageIDFromTrace(trace, false)
			}
		}
	} else {
		// Resolve without TypeRoots first so paths/node_modules resolutions
		// stay isolated from resolveFromTypeRoot, then isolate each configured
		// typeRoot individually if resolveFromTypeRoot handled the import.
		tracedRes, trace := r.getNoTypeRootsTraceResolver(optionsForFile).ResolveModuleName(moduleName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() {
			if tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
				if tracedRes.PackageId.Name != "" {
					if !r.needsUTF16PackageIDReslice(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId) {
						recovered = recoveredPackageID{id: tracedRes.PackageId}
					} else {
						recovered = r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath)
					}
				} else {
					recovered = r.packageIDFromTrace(trace, true)
				}
			}
		} else if hasTypeRoots && optionsForFile.NoDtsResolution != core.TSTrue {
			for _, typeRoot := range optionsForFile.TypeRoots {
				if pkgID, resolved := r.resolveFromSingleTypeRoot(optionsForFile, containingDir, moduleName, mode, typeRoot, res.ResolvedFileName); resolved {
					recovered = pkgID
					break
				}
			}
		}
	}
	if r.moduleCache == nil {
		r.moduleCache = make(map[traceRecoveryKey]recoveredPackageID)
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
) recoveredPackageID {
	if res == nil || !res.IsResolved() {
		return recoveredPackageID{}
	}
	containingDir := tspath.GetDirectoryPath(containingFile)
	resliceExisting := false
	if res.PackageId.Name != "" {
		if typeRefName == "" || containingFile == "" ||
			!r.needsUTF16PackageIDReslice(res.ResolvedFileName, res.OriginalPath, res.PackageId) {
			return recoveredPackageID{id: res.PackageId}
		}
		resliceExisting = true
	}
	if typeRefName == "" || containingFile == "" {
		return recoveredPackageID{}
	}
	if !resliceExisting && !res.Primary {
		if !tspath.IsExternalModuleNameRelative(typeRefName) {
			return recoveredPackageID{}
		}
		candidate := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(typeRefName, containingDir))
		r.ensureSnapshot()
		meta, _ := r.frozenPkgCache.Lookup(r.toPath(tspath.CombinePaths(candidate, "package.json")))
		if !meta.Exists {
			return recoveredPackageID{}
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
	var recovered recoveredPackageID
	if res.Primary && optionsForFile != nil && optionsForFile.TypeRoots != nil {
		for _, typeRoot := range optionsForFile.TypeRoots {
			if pkgID, resolved := r.resolveFromSingleTypeRoot(optionsForFile, containingDir, typeRefName, mode, typeRoot, res.ResolvedFileName); resolved {
				recovered = pkgID
				break
			}
		}
		if resliceExisting && recovered.id.Name == "" {
			recovered = recoveredPackageID{id: res.PackageId}
		}
	} else {
		tracedRes, trace := r.getTraceResolver(optionsForFile).ResolveTypeReferenceDirective(typeRefName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() &&
			tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
			if resliceExisting {
				recovered = r.reslicePackageIDFromTrace(trace, res.PackageId, res.ResolvedFileName, res.OriginalPath)
			} else if tracedRes.PackageId.Name != "" {
				if !r.needsUTF16PackageIDReslice(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId) {
					recovered = recoveredPackageID{id: tracedRes.PackageId}
				} else {
					recovered = r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath)
				}
			} else {
				recovered = r.packageIDFromTrace(trace, false)
			}
		} else if resliceExisting {
			recovered = recoveredPackageID{id: res.PackageId}
		}
	}
	if r.typeRefCache == nil {
		r.typeRefCache = make(map[traceRecoveryKey]recoveredPackageID)
	}
	r.typeRefCache[key] = recovered
	return recovered
}

func tsgoByteSubModule(normWinning string, pkgDir string) string {
	if len(normWinning) > len(pkgDir) {
		return normWinning[len(pkgDir)+1:]
	}
	return ""
}

// reslicePackageIDFromTrace preserves tsgo's authoritative PackageId identity
// (Name, Version, PeerDependencies) and only re-slices SubModuleName using
// UTF-16 code units against the exact traced package directory that produced
// existing. Matching (Name, Version, tsgoByteSubModule) plus nested-before-
// parent priority ensures parent export-map probes (resolver.go nested package
// checks) and post-file manifest lookups (typeRoots/relative node_modules
// files) never replace a nested or standalone package's identity.
func (r *packageIDRecoverer) reslicePackageIDFromTrace(
	trace []module.DiagAndArgs,
	existing module.PackageId,
	resolvedFileName string,
	originalPath string,
) recoveredPackageID {
	var candidates []string
	var parentExportProbe string
	var expectTypesVersionsPattern bool
	var typesVersionsRemaining int

	reset := func() {
		candidates = candidates[:0]
		parentExportProbe = ""
		expectTypesVersionsPattern = false
		typesVersionsRemaining = 0
	}

	prependCandidate := func(pkgJsonPath string) {
		candidates = append(candidates, "")
		copy(candidates[1:], candidates)
		candidates[0] = pkgJsonPath
	}

	promoteCandidate := func(pkgJsonPath string) {
		for i, c := range candidates {
			if c == pkgJsonPath {
				if i > 0 {
					copy(candidates[1:i+1], candidates[:i])
					candidates[0] = pkgJsonPath
				}
				return
			}
		}
	}

	var winningFile string
	for _, entry := range trace {
		switch entry.Message {
		case diagnostics.X_package_json_has_a_peerDependencies_field,
			diagnostics.Resolution_of_non_relative_name_failed_trying_with_modern_Node_resolution_features_disabled_to_see_if_npm_library_needs_configuration_update,
			diagnostics.Module_name_0_was_successfully_resolved_to_1_with_Package_ID_2,
			diagnostics.Module_name_0_was_successfully_resolved_to_1,
			diagnostics.Type_reference_directive_0_was_successfully_resolved_to_1_with_Package_ID_2_primary_Colon_3,
			diagnostics.Type_reference_directive_0_was_successfully_resolved_to_1_primary_Colon_2:
			goto done
		case diagnostics.File_0_exists_use_it_as_a_name_resolution_result:
			if winningFile == "" && len(entry.Args) >= 1 {
				if s, ok := entry.Args[0].(string); ok {
					winningFile = s
				}
			}
		case diagnostics.Found_package_json_at_0,
			diagnostics.File_0_exists_according_to_earlier_cached_lookups:
			if len(entry.Args) >= 1 {
				if pkgJsonPath, ok := entry.Args[0].(string); ok && strings.HasSuffix(pkgJsonPath, "/package.json") {
					if winningFile != "" {
						// Post-file getPackageJsonInfo (typeRoots/relative node_modules files).
						prependCandidate(pkgJsonPath)
					} else {
						pkgDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgJsonPath))
						if len(candidates) > 0 {
							prevDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(candidates[0]))
							if prevDir != pkgDir && strings.HasPrefix(prevDir, pkgDir+"/") {
								// Nested package resolution probes the parent manifest solely to
								// inspect its exports map; keep nested package ahead until exports
								// actually takes over.
								candidates = append(candidates, "")
								copy(candidates[2:], candidates[1:])
								candidates[1] = pkgJsonPath
								parentExportProbe = pkgJsonPath
							} else {
								prependCandidate(pkgJsonPath)
								parentExportProbe = ""
							}
						} else {
							candidates = append(candidates, pkgJsonPath)
							parentExportProbe = ""
						}
						expectTypesVersionsPattern = false
						typesVersionsRemaining = 0
					}
				}
			}
		case diagnostics.Using_0_subpath_1_with_target_2,
			diagnostics.Entering_conditional_exports,
			diagnostics.Export_specifier_0_does_not_exist_in_package_json_scope_at_path_1:
			if winningFile == "" && parentExportProbe != "" {
				promoteCandidate(parentExportProbe)
				parentExportProbe = ""
			}
		case diagnostics.File_0_does_not_exist,
			diagnostics.File_0_does_not_exist_according_to_earlier_cached_lookups:
			if winningFile == "" && len(entry.Args) >= 1 {
				if p, ok := entry.Args[0].(string); ok && strings.HasSuffix(p, "/package.json") {
					missingDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(p))
					if len(candidates) > 0 {
						prevDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(candidates[0]))
						if prevDir != missingDir && strings.HasPrefix(prevDir, missingDir+"/") {
							// Missing parent package.json during nested export-map probe leaves
							// the nested package.json active.
							continue
						}
					}
					reset()
				}
			}
		case diagnostics.X_package_json_has_a_typesVersions_entry_0_that_matches_compiler_version_1_looking_for_a_pattern_to_match_module_name_2:
			if winningFile == "" && len(candidates) > 0 {
				expectTypesVersionsPattern = true
				typesVersionsRemaining = 0
			}
		case diagnostics.Module_name_0_matched_pattern_1:
			if winningFile == "" && expectTypesVersionsPattern && len(candidates) > 0 {
				expectTypesVersionsPattern = false
				if len(entry.Args) >= 2 {
					if pattern, ok := entry.Args[1].(string); ok {
						typesVersionsRemaining = r.frozenPkgCache.TypesVersionsSubstCount(r.toPath(candidates[0]), pattern)
						if typesVersionsRemaining == 0 && parentExportProbe != "" {
							if count := r.frozenPkgCache.TypesVersionsSubstCount(r.toPath(parentExportProbe), pattern); count > 0 {
								promoteCandidate(parentExportProbe)
								parentExportProbe = ""
								typesVersionsRemaining = count
							}
						}
					}
				}
			}
		case diagnostics.Trying_substitution_0_candidate_module_location_Colon_1:
			if winningFile == "" {
				if typesVersionsRemaining > 0 && len(candidates) > 0 {
					typesVersionsRemaining--
				} else {
					reset()
				}
			}
		case diagnostics.Loading_module_0_from_node_modules_folder_target_file_types_Colon_1,
			diagnostics.Resolving_module_0_from_1,
			diagnostics.Resolving_with_primary_search_path_0,
			diagnostics.Looking_up_in_node_modules_folder_initial_location_0,
			diagnostics.Loading_0_from_the_root_dir_1_candidate_location_2,
			diagnostics.Module_resolution_using_rootDirs_has_failed:
			if winningFile == "" {
				reset()
			}
		}
	}
done:

	if winningFile == "" {
		if originalPath != "" {
			winningFile = originalPath
		} else {
			winningFile = resolvedFileName
		}
	}
	normWinning := tspath.NormalizePath(winningFile)
	for _, pkgJsonPath := range candidates {
		meta, ok := r.frozenPkgCache.Lookup(r.toPath(pkgJsonPath))
		if !ok || !meta.Exists || meta.Name != existing.Name || meta.Version != existing.Version {
			continue
		}
		pkgDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgJsonPath))
		if tsgoByteSubModule(normWinning, pkgDir) != existing.SubModuleName {
			continue
		}
		subModule, nameUTF16 := slicePackageSubModule(existing.Name, pkgDir, normWinning)
		resliced := existing
		resliced.SubModuleName = subModule
		return recoveredPackageID{
			id:        resliced,
			nameUTF16: nameUTF16,
		}
	}
	return recoveredPackageID{id: existing}
}

// packageIDFromTrace reads the resolution trace up to the first accepted file
// (`File_0_exists_use_it_as_a_name_resolution_result`). Used only when tsgo
// omitted PackageId altogether (loadNodeModuleFromDirectory in
// resolveTypeReferenceDirective, resolveFromTypeRoot, and
// nodeLoadModuleByRelativeName).
func (r *packageIDRecoverer) packageIDFromTrace(
	trace []module.DiagAndArgs,
	stopAtNodeModules bool,
) recoveredPackageID {
	var activePkgDir string
	var activePkgJsonPath string
	var expectTypesVersionsPattern bool
	var typesVersionsRemaining int

	reset := func() {
		activePkgDir = ""
		activePkgJsonPath = ""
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
					expectTypesVersionsPattern = false
					typesVersionsRemaining = 0
				}
			}
		case diagnostics.File_0_does_not_exist,
			diagnostics.File_0_does_not_exist_according_to_earlier_cached_lookups:
			if len(entry.Args) >= 1 {
				if p, ok := entry.Args[0].(string); ok && strings.HasSuffix(p, "/package.json") {
					missingDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(p))
					if activePkgDir != "" && activePkgDir != missingDir && strings.HasPrefix(activePkgDir, missingDir+"/") {
						continue
					}
					reset()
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
						typesVersionsRemaining = r.frozenPkgCache.TypesVersionsSubstCount(r.toPath(activePkgJsonPath), pattern)
					}
				}
			}
		case diagnostics.Trying_substitution_0_candidate_module_location_Colon_1:
			if typesVersionsRemaining > 0 && activePkgDir != "" {
				typesVersionsRemaining--
			} else {
				reset()
			}
		case diagnostics.Loading_module_0_from_node_modules_folder_target_file_types_Colon_1:
			if stopAtNodeModules {
				return recoveredPackageID{}
			}
			reset()
		case diagnostics.Resolving_module_0_from_1,
			diagnostics.Resolving_with_primary_search_path_0,
			diagnostics.Looking_up_in_node_modules_folder_initial_location_0,
			diagnostics.Loading_0_from_the_root_dir_1_candidate_location_2,
			diagnostics.Module_resolution_using_rootDirs_has_failed:
			reset()
		}
		if winningFile != "" {
			break
		}
	}

	if winningFile == "" || activePkgDir == "" {
		return recoveredPackageID{}
	}
	meta, ok := r.frozenPkgCache.Lookup(r.toPath(activePkgJsonPath))
	if !ok || !meta.Exists || meta.Name == "" || meta.Version == "" {
		return recoveredPackageID{}
	}
	// Match TypeScript's withPackageId: `r.path.slice(pkgDir.length + 1)` using
	// UTF-16 code units on the pre-realpath winning file path.
	normWinning := tspath.NormalizePath(winningFile)
	subModule, nameUTF16 := slicePackageSubModule(meta.Name, activePkgDir, normWinning)
	return recoveredPackageID{
		id: module.PackageId{
			Name:          meta.Name,
			Version:       meta.Version,
			SubModuleName: subModule,
		},
		nameUTF16: nameUTF16,
	}
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func (r *packageIDRecoverer) programHasNonASCIIPkgDir() bool {
	if !r.hasNonASCIIPkgDirChecked {
		r.hasNonASCIIPkgDirChecked = true
		r.hasNonASCIIPkgDir = compiler.HasNonASCIIPackageDirectory(r.raw)
	}
	return r.hasNonASCIIPkgDir
}

// needsUTF16PackageIDReslice returns false only when both the winning file path
// and every cached package directory in the program are pure ASCII, which
// guarantees tsgo's UTF-8 byte slicing matches TypeScript's UTF-16 slicing.
func (r *packageIDRecoverer) needsUTF16PackageIDReslice(
	resolvedFileName string,
	originalPath string,
	pkgID module.PackageId,
) bool {
	if !utf8.ValidString(pkgID.SubModuleName) {
		return true
	}
	target := resolvedFileName
	if originalPath != "" {
		target = originalPath
	}
	if !isASCII(target) {
		return true
	}
	return r.programHasNonASCIIPkgDir()
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func slicePackageSubModule(pkgName string, activePkgDir string, normWinning string) (string, []uint16) {
	if isASCII(activePkgDir) && isASCII(normWinning) {
		start := len(activePkgDir)
		if !strings.HasSuffix(activePkgDir, "/") {
			start++
		}
		if start >= len(normWinning) {
			return "", nil
		}
		return normWinning[start:], nil
	}
	startCodeUnits := utf16Len(activePkgDir)
	if !strings.HasSuffix(activePkgDir, "/") {
		startCodeUnits++
	}
	codeUnits := utf16.Encode([]rune(normWinning))
	if startCodeUnits >= len(codeUnits) {
		return "", nil
	}
	subUnits := codeUnits[startCodeUnits:]
	subModule := string(utf16.Decode(subUnits))
	// Taking a suffix of a valid UTF-8 string's UTF-16 encoding can only leave
	// an unpaired surrogate at index 0 (when slicing through a surrogate pair).
	if len(subUnits) > 0 && 0xDC00 <= subUnits[0] && subUnits[0] <= 0xDFFF {
		prefix := utf16.Encode([]rune(pkgName))
		full := make([]uint16, 0, len(prefix)+1+len(subUnits))
		full = append(full, prefix...)
		full = append(full, '/')
		full = append(full, subUnits...)
		return subModule, full
	}
	return subModule, nil
}

// compareUTF16 compares two valid UTF-8 strings in JS UTF-16 code unit order
// (matching Array.prototype.sort() used by TypeScript's getDirectories).
func compareUTF16(a string, b string) int {
	i := 0
	for i < len(a) && i < len(b) && a[i] < utf8.RuneSelf && b[i] < utf8.RuneSelf {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
		i++
	}
	a = a[i:]
	b = b[i:]
	for len(a) > 0 && len(b) > 0 {
		ra, sa := utf8.DecodeRuneInString(a)
		rb, sb := utf8.DecodeRuneInString(b)
		if ra != rb {
			ua := ra
			if ua >= 0x10000 {
				ua = 0xD800 + ((ua - 0x10000) >> 10)
			}
			ub := rb
			if ub >= 0x10000 {
				ub = 0xD800 + ((ub - 0x10000) >> 10)
			}
			if ua != ub {
				if ua < ub {
					return -1
				}
				return 1
			}
			if ra < rb {
				return -1
			}
			return 1
		}
		a = a[sa:]
		b = b[sb:]
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// orderedAutomaticTypeDirectiveNames returns every resolved automatic type
// directive name from autoRes in TypeScript's discovery order without ever
// reading the live filesystem.
//
// Files first introduced by an automatic type directive (`includeReasons[0]`)
// appear in raw.SourceFiles() in exact GetAutomaticTypeDirectiveNames order,
// including standalone declarations (e.g. `<typeRoot>/ambient.d.ts`) whose
// triggering directory lived in a later typeRoot and therefore never entered
// snapshotFS. Any already-visited or redirected directives are merged using
// snapshotFS discovery order and per-file include reasons.
func orderedAutomaticTypeDirectiveNames(
	raw *compiler.Program,
	recoverer *packageIDRecoverer,
	autoRes module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
	seenPaths map[tspath.Path]bool,
	toPath func(string) tspath.Path,
) []string {
	if !raw.Options().UsesWildcardTypes() {
		return raw.Options().Types
	}
	resolvedAuto := make(map[string]*module.ResolvedTypeReferenceDirective, len(autoRes))
	autoTargets := make(map[tspath.Path]bool, len(autoRes))
	for key, res := range autoRes {
		if key.Mode != core.ResolutionModeNone || res == nil || !res.IsResolved() {
			continue
		}
		resolvedAuto[key.Name] = res
		autoTargets[toPath(res.ResolvedFileName)] = true
	}
	if len(resolvedAuto) == 0 {
		return nil
	}

	var caseIAutoNames []string
	caseISet := make(map[string]bool, len(resolvedAuto))
	for _, sf := range raw.SourceFiles() {
		if !autoTargets[sf.Path()] {
			continue
		}
		if name, ok := compiler.AutomaticTypeDirectiveFirstReason(raw, sf.Path()); ok && resolvedAuto[name] != nil && !caseISet[name] {
			caseISet[name] = true
			caseIAutoNames = append(caseIAutoNames, name)
		}
	}
	if len(caseIAutoNames) == len(resolvedAuto) {
		return caseIAutoNames
	}

	snapshotNames := module.GetAutomaticTypeDirectiveNames(raw.Options(), recoverer.getSnapshotHost())
	snapshotRank := make(map[string]int, len(snapshotNames))
	for i, name := range snapshotNames {
		if _, exists := snapshotRank[name]; !exists {
			snapshotRank[name] = i
		}
	}

	result := make([]string, 0, len(resolvedAuto))
	emitted := make(map[string]bool, len(resolvedAuto))
	caseIIdx := 0
	for _, name := range snapshotNames {
		res := resolvedAuto[name]
		if res == nil || emitted[name] {
			continue
		}
		if caseISet[name] {
			for caseIIdx < len(caseIAutoNames) {
				next := caseIAutoNames[caseIIdx]
				caseIIdx++
				if !emitted[next] {
					emitted[next] = true
					result = append(result, next)
				}
				if next == name {
					break
				}
			}
		} else if seenPaths[toPath(res.ResolvedFileName)] {
			emitted[name] = true
			result = append(result, name)
		}
	}
	for caseIIdx < len(caseIAutoNames) {
		next := caseIAutoNames[caseIIdx]
		caseIIdx++
		if !emitted[next] {
			emitted[next] = true
			result = append(result, next)
		}
	}

	if len(emitted) == len(resolvedAuto) {
		return result
	}

	type remainingGroup struct {
		names   []string
		minRank int
	}
	byTarget := make(map[tspath.Path][]string)
	for name, res := range resolvedAuto {
		if emitted[name] {
			continue
		}
		targetPath := toPath(res.ResolvedFileName)
		byTarget[targetPath] = append(byTarget[targetPath], name)
	}
	const noRank = int(^uint(0) >> 1)
	groups := make([]remainingGroup, 0, len(byTarget))
	for targetPath, names := range byTarget {
		var ordered []string
		if len(names) == 1 {
			ordered = names
		} else {
			inGroup := make(map[string]bool, len(names))
			for _, name := range names {
				inGroup[name] = true
			}
			added := make(map[string]bool, len(names))
			for _, reasonName := range compiler.AutomaticTypeDirectiveReasons(raw, targetPath) {
				if inGroup[reasonName] && !added[reasonName] {
					added[reasonName] = true
					ordered = append(ordered, reasonName)
				}
			}
			var rest []string
			for _, name := range names {
				if !added[name] {
					rest = append(rest, name)
				}
			}
			slices.SortFunc(rest, func(a, b string) int {
				ra, oka := snapshotRank[a]
				if !oka {
					ra = noRank
				}
				rb, okb := snapshotRank[b]
				if !okb {
					rb = noRank
				}
				if ra != rb {
					return ra - rb
				}
				return compareUTF16(a, b)
			})
			ordered = append(ordered, rest...)
		}
		minRank := noRank
		for _, name := range ordered {
			if r, ok := snapshotRank[name]; ok && r < minRank {
				minRank = r
			}
		}
		groups = append(groups, remainingGroup{names: ordered, minRank: minRank})
	}
	slices.SortFunc(groups, func(a, b remainingGroup) int {
		if a.minRank != b.minRank {
			return a.minRank - b.minRank
		}
		return compareUTF16(a.names[0], b.names[0])
	})
	for _, group := range groups {
		result = append(result, group.names...)
	}
	return result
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
			return recoverer.modulePackageID(opts, redirect, file, key.Name, key.Mode, res).id
		},
		func(containingPath tspath.Path, key module.ModeAwareCacheKey, res *module.ResolvedTypeReferenceDirective) module.PackageId {
			opts, redirect, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return recoverer.typeRefPackageID(opts, redirect, file, key.Name, key.Mode, res).id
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

	fileHint := len(raw.SourceFiles())
	entries := make([]PackageNameEntry, 0, fileHint)
	seenPaths := make(map[tspath.Path]bool, fileHint)
	lowestDepth := make(map[*ast.SourceFile]int, fileHint)

	var visitFile func(file *ast.SourceFile, depth int)
	recordAndVisit := func(fileName string, recovered recoveredPackageID, depth int) {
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
			if recovered.id.Name != "" {
				entries = append(entries, PackageNameEntry{
					Path:      path,
					Name:      recovered.id.PackageName(),
					NameUTF16: recovered.nameUTF16,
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
		if autoRes := typeResolutions[autoPath]; len(autoRes) > 0 && raw.Options() != nil {
			autoNames := orderedAutomaticTypeDirectiveNames(raw, recoverer, autoRes, seenPaths, toPath)
			for _, name := range autoNames {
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
