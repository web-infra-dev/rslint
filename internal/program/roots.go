package program

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// RootOptions describes one parser/binder-built source universe.
// RootFileNames are parsed exactly; imports may resolve to paths, but the
// source Program does not recursively materialize an import closure.
type RootOptions struct {
	RootFileNames    []string
	Host             compiler.CompilerHost
	CurrentDirectory string
	CompilerOptions  *core.CompilerOptions
	SingleThreaded   bool
	// KnownRootPaths optionally records normalized file names from the complete
	// unbound source universe when roots are streamed in batches, preserving
	// relative path fallback resolution across batch boundaries without loading
	// sibling ASTs.
	KnownRootPaths map[tspath.PathKey]string
	// LazyImports defers direct-import resolution per file until queried
	// instead of resolving imports during NewFromRoots. The default (false)
	// resolves direct imports eagerly so the returned Program remains strictly
	// immutable even if disk files change or filesystem caches are invalidated
	// later. Enable LazyImports only when the underlying filesystem view stays
	// valid and is not invalidated during the Program's lifetime (for example
	// OneShot streaming CLI loads or immutable in-memory filesystems).
	LazyImports bool
}

type parsedResolutionHost struct {
	fs               vfs.FS
	currentDirectory tspath.RootedDirectoryPath
}

func (h *parsedResolutionHost) FS() vfs.FS { return h.fs }
func (h *parsedResolutionHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return h.currentDirectory
}

func resolveRootCurrentDirectory(explicit string, host compiler.CompilerHost, rootFileNames []string) tspath.RootedDirectoryPath {
	if explicit != "" {
		if dir, ok := tryToRootedDirectoryPath(explicit, ""); ok {
			return dir
		}
	}
	if h, ok := host.(interface {
		GetCurrentDirectory() tspath.RootedDirectoryPath
	}); ok {
		if dir := h.GetCurrentDirectory(); dir != "" {
			return dir
		}
	}
	if h, ok := host.(interface{ GetCurrentDirectory() string }); ok {
		if raw := h.GetCurrentDirectory(); raw != "" {
			if dir, ok := tryToRootedDirectoryPath(raw, ""); ok {
				return dir
			}
		}
	}
	for _, root := range rootFileNames {
		if file, ok := tspath.TryRootedFilePathFromAbsolute(root); ok {
			return file.Directory()
		}
	}
	return tspath.RootedDirectoryPathFromNormalized("/")
}

// SourceOnlyCompilerOptions returns fresh settings for already-selected gap
// roots. CLI root parsing and CLI/API/LSP compiler compatibility construction
// share this syntax and module-resolution policy. Imports may resolve to paths,
// but neither dependencies nor default libraries extend the root universe.
// Hosts, root admission, scheduling and generation lifetimes belong to callers;
// these settings do not decide the Program facade's checker capability.
func SourceOnlyCompilerOptions() *core.CompilerOptions {
	return &core.CompilerOptions{
		Target:    core.ScriptTargetESNext,
		Module:    core.ModuleKindESNext,
		Jsx:       core.JsxEmitPreserve,
		AllowJs:   core.TSTrue,
		NoLib:     core.TSTrue,
		NoResolve: core.TSTrue,
	}
}

type parsedRedirect struct {
	redirect   module.ResolvedProjectReference
	sourcePath string
}

type lazyResolvedModules struct {
	once    sync.Once
	modules module.ModeAwareCache[*module.ResolvedModule]
}

type parsedBackend struct {
	host                       compiler.CompilerHost
	fs                         vfs.FS
	currentDirectory           tspath.RootedDirectoryPath
	options                    *core.CompilerOptions
	contentMappers             *module.ContentMapperResolution
	resolver                   *module.DefaultResolver
	files                      []*ast.SourceFile
	metadataByPath             map[tspath.PathKey]ast.SourceFileMetaData
	sourcesByPath              map[tspath.PathKey]*ast.SourceFile
	knownRootPaths             map[tspath.PathKey]string
	defaultLibPaths            map[tspath.PathKey]struct{}
	redirectsByPath            map[tspath.PathKey]parsedRedirect
	lazyImports                bool
	resolvedModules            map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule]
	lazyResolvedModules        collections.SyncMap[tspath.PathKey, *lazyResolvedModules]
	syntacticDiagnosticsByPath map[tspath.PathKey][]*ast.Diagnostic
}

type parsedResult struct {
	file                 *ast.SourceFile
	metadata             ast.SourceFileMetaData
	resolvedModules      module.ModeAwareCache[*module.ResolvedModule]
	syntacticDiagnostics []*ast.Diagnostic
	err                  error
}

// NewFromRoots parses, resolves direct imports for (eagerly by default, or
// lazily per file when opts.LazyImports is true), and binds one immutable
// source universe. The returned Program owns its source-file slice and AST
// generation; callers must build a new Program after source changes.
func NewFromRoots(opts RootOptions) (*Program, error) {
	if isNilInterface(opts.Host) {
		return nil, errors.New("program: root construction requires a compiler host")
	}
	if opts.CompilerOptions == nil {
		return nil, errors.New("program: root construction requires compiler options")
	}
	fs := opts.Host.FS()
	if isNilInterface(fs) {
		return nil, errors.New("program: root construction requires a filesystem")
	}
	currentDirectory := resolveRootCurrentDirectory(opts.CurrentDirectory, opts.Host, opts.RootFileNames)
	rootFileNames, err := normalizeRootFileNames(opts.RootFileNames, currentDirectory, fs)
	if err != nil {
		return nil, err
	}

	var resolvedModules map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule]
	if !opts.LazyImports {
		resolvedModules = make(map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule], len(rootFileNames))
	}
	backend := &parsedBackend{
		host:             opts.Host,
		fs:               fs,
		currentDirectory: currentDirectory,
		options:          opts.CompilerOptions,
		resolver: module.NewResolver(module.ResolverOptions{
			Host:            &parsedResolutionHost{fs: fs, currentDirectory: currentDirectory},
			CompilerOptions: opts.CompilerOptions,
		}),
		metadataByPath:  make(map[tspath.PathKey]ast.SourceFileMetaData, len(rootFileNames)),
		sourcesByPath:   make(map[tspath.PathKey]*ast.SourceFile, len(rootFileNames)),
		knownRootPaths:  opts.KnownRootPaths,
		lazyImports:     opts.LazyImports,
		resolvedModules: resolvedModules,
	}
	results := make([]parsedResult, len(rootFileNames))

	parse := func(index int) {
		rootFileName := rootFileNames[index]
		file, metadata := backend.parse(rootFileName)
		if file == nil {
			results[index].err = fmt.Errorf("program: could not read root %q", rootFileName)
			return
		}
		syntacticDiagnostics := backend.computeSyntacticDiagnostics(file)
		var fileResolved module.ModeAwareCache[*module.ResolvedModule]
		if !opts.LazyImports {
			fileResolved = backend.resolveImports(file, metadata, nil, "")
		}
		binder.BindSourceFile(file)
		results[index] = parsedResult{
			file:                 file,
			metadata:             metadata,
			resolvedModules:      fileResolved,
			syntacticDiagnostics: syntacticDiagnostics,
		}
	}

	workerCount := min(runtime.GOMAXPROCS(0), len(results))
	if opts.SingleThreaded || workerCount < 2 {
		for index := range results {
			parse(index)
		}
	} else {
		chunkSize := (len(results) + workerCount - 1) / workerCount
		work := core.NewWorkGroup(0)
		for worker := range workerCount {
			start := worker * chunkSize
			end := min(start+chunkSize, len(results))
			if start >= end {
				continue
			}
			work.Queue(func() {
				for index := start; index < end; index++ {
					parse(index)
				}
			})
		}
		work.RunAndWait()
	}

	backend.files = make([]*ast.SourceFile, 0, len(results))
	for _, result := range results {
		if result.err != nil {
			return nil, result.err
		}
		if previous := backend.sourcesByPath[result.file.PathKey()]; previous != nil {
			if previous != result.file {
				return nil, fmt.Errorf(
					"program: source universe contains different ASTs for path %q",
					result.file.PathKey(),
				)
			}
			continue
		}
		backend.install(result.file, result.metadata, result.resolvedModules, result.syntacticDiagnostics)
		backend.files = append(backend.files, result.file)
	}
	return &Program{source: backend, cache: &derivedCache{}}, nil
}

func normalizeRootFileNames(rootFileNames []string, currentDirectory tspath.RootedDirectoryPath, fs vfs.FS) ([]tspath.RootedFilePath, error) {
	normalized := make([]tspath.RootedFilePath, 0, len(rootFileNames))
	seen := make(map[tspath.PathKey]tspath.RootedFilePath, len(rootFileNames))
	caseSensitivity := fs.CaseSensitivity()
	for _, rootFileName := range rootFileNames {
		absolute := tspath.ToRootedFilePath(rootFileName, currentDirectory)
		path := caseSensitivity.PathKey(absolute.AsPath())
		if previous, duplicate := seen[path]; duplicate {
			if previous != absolute {
				return nil, fmt.Errorf(
					"program: roots %q and %q have the same path identity %q",
					previous,
					absolute,
					path,
				)
			}
			continue
		}
		seen[path] = absolute
		normalized = append(normalized, absolute)
	}
	return normalized, nil
}

func isNilInterface(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}

// NewFromBoundSources creates a source-only rslint Program from an already-
// bound subset of one ts-go Program. The ts-go Program supplies
// non-type source services and ownership validation, but is deliberately not
// exposed through the returned facade: files never gain type-aware rule
// eligibility merely because construction reused source services from ts-go.
func NewFromBoundSources(
	typeScript *compiler.Program,
	files []*ast.SourceFile,
) (*Program, error) {
	if typeScript == nil {
		return nil, errors.New("program: bound-source construction requires source services")
	}
	options := typeScript.Options()
	if options == nil {
		return nil, errors.New("program: bound-source construction requires compiler options")
	}
	host := typeScript.Host()
	if isNilInterface(host) {
		return nil, errors.New("program: bound-source construction requires a compiler host")
	}
	fs := host.FS()
	if isNilInterface(fs) {
		return nil, errors.New("program: bound-source construction requires a filesystem")
	}
	currentDirectory := typeScript.GetCurrentDirectory()

	contentMappers := buildContentMapperResolution(typeScript, nil)
	backend := &parsedBackend{
		host:             host,
		fs:               fs,
		currentDirectory: currentDirectory,
		options:          options,
		contentMappers:   contentMappers,
		resolver: module.NewResolver(module.ResolverOptions{
			Host:            &parsedResolutionHost{fs: fs, currentDirectory: currentDirectory},
			CompilerOptions: options,
			ContentMappers:  contentMappers,
		}),
		metadataByPath:  make(map[tspath.PathKey]ast.SourceFileMetaData, len(files)),
		sourcesByPath:   make(map[tspath.PathKey]*ast.SourceFile, len(files)),
		resolvedModules: make(map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule], len(files)),
	}
	normalized, err := normalizeSourceFiles(files)
	if err != nil {
		return nil, err
	}
	for _, file := range normalized {
		if !file.IsBound() {
			return nil, fmt.Errorf("program: source %q is not bound", file.FileName())
		}
		if typeScript.GetSourceFile(file.FileName()) != file {
			return nil, fmt.Errorf("program: source services do not own source %q", file.FileName())
		}
		if typeScript.IsSourceFileDefaultLibrary(file.PathKey()) {
			if backend.defaultLibPaths == nil {
				backend.defaultLibPaths = make(map[tspath.PathKey]struct{})
			}
			backend.defaultLibPaths[file.PathKey()] = struct{}{}
		}
		var redirect module.ResolvedProjectReference
		if r := typeScript.GetRedirectForResolution(file); r != nil {
			redirect = r
		}
		sourcePath := typeScript.GetSourceOfProjectReferenceIfOutputIncluded(file).AsString()
		if redirect != nil || (sourcePath != "" && sourcePath != file.FileName().AsString()) {
			if backend.redirectsByPath == nil {
				backend.redirectsByPath = make(map[tspath.PathKey]parsedRedirect)
			}
			backend.redirectsByPath[file.PathKey()] = parsedRedirect{
				redirect:   redirect,
				sourcePath: sourcePath,
			}
		}
		metadata := backend.sourceFileMetaData(file.FileName())
		backend.install(
			file,
			metadata,
			backend.resolveImports(file, metadata, redirect, sourcePath),
			backend.computeSyntacticDiagnostics(file),
		)
	}
	backend.files = normalized
	return &Program{source: backend, cache: &derivedCache{}}, nil
}

func normalizeSourceFiles(files []*ast.SourceFile) ([]*ast.SourceFile, error) {
	normalized := make([]*ast.SourceFile, 0, len(files))
	seenPaths := make(map[tspath.PathKey]*ast.SourceFile, len(files))
	for _, file := range files {
		if file == nil {
			continue
		}
		path := file.PathKey()
		if path == "" {
			return nil, fmt.Errorf("program: source %q has no Path", file.FileName())
		}
		if previous, duplicate := seenPaths[path]; duplicate {
			if previous != file {
				return nil, fmt.Errorf("program: source universe contains different ASTs for path %q", path)
			}
			continue
		}
		seenPaths[path] = file
		normalized = append(normalized, file)
	}
	return normalized, nil
}

func (p *parsedBackend) sourceFileMetaData(fileName tspath.RootedFilePath) ast.SourceFileMetaData {
	packageJSONScope := p.resolver.GetPackageScopeForPath(fileName.Directory())
	moduleResolutionKind := p.options.GetModuleResolutionKind()

	var packageJSONType string
	var packageJSONDirectory tspath.RootedDirectoryPath
	if packageJSONScope.Exists() {
		packageJSONDirectory = packageJSONScope.PackageDirectory.AsDirectoryPath()
		if value, ok := packageJSONScope.Contents.Type.GetValue(); ok {
			hasExplicitFormat := fileName.ExtensionIsOneOf([]string{
				tspath.ExtensionMts,
				tspath.ExtensionCts,
				tspath.ExtensionMjs,
				tspath.ExtensionCjs,
			})
			usesNodeFormat := core.ModuleResolutionKindNode16 <= moduleResolutionKind &&
				moduleResolutionKind <= core.ModuleResolutionKindNodeNext
			if (!hasExplicitFormat && usesNodeFormat) || fileName.ContainsLowercaseDirectorySequence("/node_modules/") {
				packageJSONType = value
			}
		}
	}

	return ast.SourceFileMetaData{
		PackageJsonType:      packageJSONType,
		PackageJsonDirectory: packageJSONDirectory,
		ImpliedNodeFormat:    ast.GetImpliedNodeFormatForFile(fileName, packageJSONType),
	}
}

func (p *parsedBackend) parse(fileName tspath.RootedFilePath) (*ast.SourceFile, ast.SourceFileMetaData) {
	metadata := p.sourceFileMetaData(fileName)
	file := p.host.GetSourceFile(ast.SourceFileParseOptions{
		FileName:                       fileName,
		PathKey:                        p.fs.CaseSensitivity().PathKey(fileName.AsPath()),
		ExternalModuleIndicatorOptions: ast.GetExternalModuleIndicatorOptions(fileName, p.options, metadata),
	})
	return file, metadata
}

func hasResolvableImports(file *ast.SourceFile) bool {
	if len(file.Imports()) > 0 {
		return true
	}
	for _, augmentation := range file.ModuleAugmentations {
		if augmentation.Kind == ast.KindStringLiteral {
			return true
		}
	}
	return false
}

func (p *parsedBackend) resolvedModulesForPath(pathKey tspath.PathKey) module.ModeAwareCache[*module.ResolvedModule] {
	if !p.lazyImports {
		return p.resolvedModules[pathKey]
	}
	file := p.sourcesByPath[pathKey]
	if file == nil || !hasResolvableImports(file) {
		return nil
	}
	entry, ok := p.lazyResolvedModules.Load(pathKey)
	if !ok {
		entry, _ = p.lazyResolvedModules.LoadOrStore(pathKey, &lazyResolvedModules{})
	}
	entry.once.Do(func() {
		var redirect module.ResolvedProjectReference
		var sourcePath string
		if redirected, hasRedirect := p.redirectsByPath[pathKey]; hasRedirect {
			redirect = redirected.redirect
			sourcePath = redirected.sourcePath
		}
		entry.modules = p.resolveImports(file, p.metadataByPath[pathKey], redirect, sourcePath)
	})
	return entry.modules
}

func (p *parsedBackend) resolveImports(
	file *ast.SourceFile,
	metadata ast.SourceFileMetaData,
	redirect module.ResolvedProjectReference,
	sourcePath string,
) module.ModeAwareCache[*module.ResolvedModule] {
	moduleNames := append([]*ast.Node(nil), file.Imports()...)
	for _, augmentation := range file.ModuleAugmentations {
		if augmentation.Kind == ast.KindStringLiteral {
			moduleNames = append(moduleNames, augmentation)
		}
	}
	if len(moduleNames) == 0 {
		return nil
	}

	options := module.GetCompilerOptionsWithRedirect(p.options, redirect)
	containingFile := file.FileName()
	if sourcePath != "" {
		if rooted, ok := tryToRootedFilePath(sourcePath, p.currentDirectory); ok {
			containingFile = rooted
		}
	}
	resolutions := make(module.ModeAwareCache[*module.ResolvedModule], len(moduleNames))
	for _, moduleName := range moduleNames {
		name := moduleName.Text()
		if name == "" {
			continue
		}
		mode := compiler.GetModeForUsageLocation(file.FileName(), metadata, moduleName, options)
		resolved, _, _ := p.resolver.ResolveModuleName(name, containingFile, mode, redirect)
		resolutions[module.ModeAwareCacheKey{Name: name, Mode: mode}] = resolved
	}
	return resolutions
}

func (p *parsedBackend) install(
	file *ast.SourceFile,
	metadata ast.SourceFileMetaData,
	resolvedModules module.ModeAwareCache[*module.ResolvedModule],
	syntacticDiagnostics []*ast.Diagnostic,
) {
	p.metadataByPath[file.PathKey()] = metadata
	p.sourcesByPath[file.PathKey()] = file
	if resolvedModules != nil {
		p.resolvedModules[file.PathKey()] = resolvedModules
	}
	if len(syntacticDiagnostics) > 0 {
		if p.syntacticDiagnosticsByPath == nil {
			p.syntacticDiagnosticsByPath = make(map[tspath.PathKey][]*ast.Diagnostic)
		}
		p.syntacticDiagnosticsByPath[file.PathKey()] = syntacticDiagnostics
	}
}

func (p *parsedBackend) computeSyntacticDiagnostics(file *ast.SourceFile) []*ast.Diagnostic {
	diagnostics := append([]*ast.Diagnostic(nil), file.Diagnostics()...)
	diagnostics = append(diagnostics, file.JSDiagnostics()...)
	if ast.IsSourceFileJS(file) && !ast.IsCheckJSEnabledForFile(file, p.options) {
		diagnostics = append(diagnostics, compiler.GetAdditionalJSSyntacticDiagnostics(file, p.options)...)
	}
	return compiler.SortAndDeduplicateDiagnostics(diagnostics)
}

func (p *parsedBackend) sourceFile(fileName string) *ast.SourceFile {
	rooted, ok := tryToRootedPath(fileName, p.currentDirectory)
	if !ok {
		return nil
	}
	return p.sourcesByPath[p.fs.CaseSensitivity().PathKey(rooted)]
}
