package program

import (
	"context"
	"slices"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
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

type defaultLibTypeGlobalsKey struct{}

type defaultLibTypeGlobals struct {
	hasDefaultLibs bool
	names          map[string]struct{}
}

// DefaultLibraryTypeGlobal reports whether `name` is declared as a type-capable
// top-level global (`interface`, `type`, `class`, `enum`, or `namespace`) in
// this Program's effective default TypeScript library files.
//
// `configured` is true whenever this Program reflects an explicit TypeScript
// library configuration (either default library files were loaded, or a
// tsconfig explicitly disabled them via `noLib: true` / `lib: []`). When
// `configured` is false (such as a source-only Program with no tsconfig), the
// caller may fall back to a static default library table.
func (p *Program) DefaultLibraryTypeGlobal(name string) (matched bool, configured bool) {
	if !p.IsValid() || name == "" {
		return false, false
	}
	cached := Cached(p, defaultLibTypeGlobalsKey{}, func() defaultLibTypeGlobals {
		var names map[string]struct{}
		hasDefaultLibs := false
		for _, sf := range p.SourceFiles() {
			if sf == nil || !p.IsSourceFileDefaultLibrary(sf) {
				continue
			}
			hasDefaultLibs = true
			if sf.Statements == nil {
				continue
			}
			if names == nil {
				names = make(map[string]struct{}, 256)
			}
			collectDefaultLibTypeNames(sf.Statements.Nodes, names)
		}
		return defaultLibTypeGlobals{
			hasDefaultLibs: hasDefaultLibs,
			names:          names,
		}
	})
	if cached.hasDefaultLibs {
		_, ok := cached.names[name]
		return ok, true
	}
	if opts := p.Options(); opts != nil && opts.ConfigFilePath != "" &&
		(opts.NoLib.IsTrue() || (opts.Lib != nil && len(opts.Lib) == 0)) {
		return false, true
	}
	return false, false
}

func collectDefaultLibTypeNames(statements []*ast.Node, names map[string]struct{}) {
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindClassDeclaration,
			ast.KindEnumDeclaration:
			if id := stmt.Name(); id != nil && ast.IsIdentifier(id) {
				names[id.Text()] = struct{}{}
			}
		case ast.KindModuleDeclaration:
			if ast.IsGlobalScopeAugmentation(stmt) {
				if body := stmt.Body(); body != nil && body.Kind == ast.KindModuleBlock {
					if block := body.AsModuleBlock(); block != nil && block.Statements != nil {
						collectDefaultLibTypeNames(block.Statements.Nodes, names)
					}
				}
				continue
			}
			if stmt.Parent == nil || stmt.Parent.Kind != ast.KindModuleDeclaration {
				if id := stmt.Name(); id != nil && ast.IsIdentifier(id) {
					names[id.Text()] = struct{}{}
				}
			}
		}
	}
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

func packageNamesFromResolutions(
	getSourceFile func(string) *ast.SourceFile,
	moduleResolutions map[tspath.Path]module.ModeAwareCache[*module.ResolvedModule],
	typeResolutions map[tspath.Path]module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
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
	for _, resolutions := range moduleResolutions {
		for _, resolution := range resolutions {
			if resolution != nil {
				add(resolution.ResolvedFileName, resolution.PackageId)
			}
		}
	}
	for _, resolutions := range typeResolutions {
		for _, resolution := range resolutions {
			if resolution != nil {
				add(resolution.ResolvedFileName, resolution.PackageId)
			}
		}
	}
	return names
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
func (b *compilerBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.Path][]string {
	return packageNamesFromResolutions(
		getSourceFile,
		b.raw.GetResolvedModules(),
		b.raw.GetResolvedTypeReferenceDirectives(),
	)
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
	return packageNamesFromResolutions(getSourceFile, s.resolvedModules, nil)
}
