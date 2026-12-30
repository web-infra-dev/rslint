package lsp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// speculativeFixSession retains request-local metadata, ASTs, and the previous
// round's Program across speculative fix-all rounds within one request. Round 0
// always builds against the current filesystem through a read-through AST cache
// (so closed dependency edits on disk are never missed and unrelated resident
// Programs are never scanned); Round 1+ derives from Round 0's Program via
// ReuseProgram. It is discarded when handleFixAllCodeAction returns and never
// mutates lintProgramStore or its shared ParseCache.
type speculativeFixSession struct {
	localParseCache *hostfs.ParseCache
	parsedMetadata  map[lintProgramKey]*lintProjectMetadata

	prevProgram      *compiler.Program
	prevSourceFile   *ast.SourceFile
	prevConfigDir    string
	prevPolicy       config.ProjectPolicy
	prevConfigPaths  []string
	prevAliasChecked bool
	prevCanReuse     bool
}

func (s *speculativeFixSession) matchesSnapshot(snapshot documentLintSnapshot) bool {
	return s.prevPolicy.ProjectDisabled == snapshot.projectPolicy.ProjectDisabled &&
		s.prevPolicy.ServiceRootDirectory == snapshot.projectPolicy.ServiceRootDirectory &&
		slices.Equal(s.prevConfigPaths, snapshot.typeScriptConfigPaths)
}

func (s *speculativeFixSession) recordProgram(
	program *compiler.Program,
	sourceFile *ast.SourceFile,
	configDir string,
	snapshot documentLintSnapshot,
) {
	s.prevProgram = program
	s.prevSourceFile = sourceFile
	s.prevConfigDir = configDir
	s.prevPolicy = snapshot.projectPolicy
	s.prevConfigPaths = slices.Clone(snapshot.typeScriptConfigPaths)
	s.prevAliasChecked = false
	s.prevCanReuse = false
}

// speculativeLintEnvironment captures the base filesystem identity, process
// directory, open-editor text, and read-only shared ParseCache used to build
// isolated fix-all generations.
type speculativeLintEnvironment struct {
	baseFS           vfs.FS
	processCwd       string
	openFiles        map[string]string
	aliasesConflict  bool
	sharedParseCache *hostfs.ParseCache
	session          *speculativeFixSession
}

func (s *Server) freezeSpeculativeLintEnvironment(
	uri lsproto.DocumentUri,
	target target.File,
) speculativeLintEnvironment {
	openFiles, aliasesConflict := s.currentEditorOverlayFilesForFrozenTarget(uri, target, "", false)
	env := speculativeLintEnvironment{
		baseFS:          s.fs,
		processCwd:      s.cwd,
		openFiles:       openFiles,
		aliasesConflict: aliasesConflict,
	}
	if s.lintPrograms != nil {
		env.sharedParseCache = s.lintPrograms.parseCache
	}
	return env
}

func tryReuseSpeculativeProgram(
	prevProgram *compiler.Program,
	prevSourceFile *ast.SourceFile,
	configDir string,
	overlayFS vfs.FS,
	sharedParseCache *hostfs.ParseCache,
) (*compiler.Program, *ast.SourceFile, bool) {
	if prevProgram == nil || prevSourceFile == nil {
		return nil, nil, false
	}
	baseHost := hostfs.CreateCompilerHost(configDir, overlayFS)
	// Keep sharedParseCache strictly read-only and skip local caching for
	// speculative target revisions so edited buffers never pollute any cache.
	host := hostfs.WithReadThroughASTCache(baseHost, sharedParseCache, nil)
	updated, newFile, reused := prevProgram.ReuseProgram(prevSourceFile.PathKey(), host, nil, nil)
	if !reused || updated == nil || newFile == nil {
		return nil, nil, false
	}
	updated.BindSourceFiles()
	if !lintProgramGraphReusable(prevProgram, updated, prevSourceFile, newFile) {
		return nil, nil, false
	}
	return updated, newFile, true
}

func isSpeculativeTargetUnaliased(
	program *compiler.Program,
	sourceFile *ast.SourceFile,
	target target.File,
	lookupFS vfs.FS,
	baseFS vfs.FS,
) bool {
	if program == nil || sourceFile == nil {
		return false
	}
	if lookupFS == nil {
		lookupFS = baseFS
	}
	targetPath := tspath.NormalizePath(target.Path)
	targetCanonical := target.CanonicalPath
	if targetCanonical == "" {
		targetCanonical = targetPath
	} else {
		targetCanonical = tspath.NormalizePath(targetCanonical)
	}
	root := newProjectRootIdentity(program.GetCurrentDirectory().AsString(), lookupFS, baseFS)
	if !root.isUnaliasedPath(targetPath, targetCanonical, baseFS) {
		return false
	}
	targetPhysID := lintProgramLexicalPathID(targetCanonical, baseFS)
	cs := hostfs.VFSCaseSensitivity(baseFS)
	caseSensitive := cs.IsCaseSensitive()
	entryKey := func(name string) string {
		if caseSensitive {
			return name
		}
		return cs.Canonicalize(name)
	}
	canonicalDirs := make(map[string]string)
	dirEntriesByCanonical := make(map[string]canonicalDirEntries)
	loadDirEntries := func(canonicalDir string) canonicalDirEntries {
		if info, ok := dirEntriesByCanonical[canonicalDir]; ok {
			return info
		}
		var info canonicalDirEntries
		if lookupFS != nil {
			if rootedDir, ok := tspath.TryRootedPathFromAbsolute(canonicalDir); ok {
				entries := lookupFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromPath(rootedDir))
				if entries.Symlinks != nil && len(entries.Files) > 0 {
					info.valid = true
					info.files = make(map[string]struct{}, len(entries.Files))
					for _, name := range entries.Files {
						info.files[entryKey(name)] = struct{}{}
					}
					if len(entries.Symlinks) > 0 {
						info.symlinks = make(map[string]struct{}, len(entries.Symlinks))
						for name := range entries.Symlinks {
							info.symlinks[entryKey(name)] = struct{}{}
						}
					}
				}
			}
		}
		dirEntriesByCanonical[canonicalDir] = info
		return info
	}

	for _, sf := range program.GetSourceFiles() {
		if sf == nil || sf == sourceFile {
			continue
		}
		lexical := tspath.NormalizePath(sf.FileName().AsString())
		if bundled.IsBundled(lexical) || !tspath.IsRootedDiskPath(lexical) {
			continue
		}
		if lintProgramLexicalPathID(lexical, baseFS) == targetPhysID {
			return false
		}
		dir := tspath.GetDirectoryPath(lexical)
		base := tspath.GetBaseFileName(lexical)
		canonicalDir, ok := canonicalDirs[dir]
		if !ok {
			canonicalDir = canonicalDirectoryForAliasScan(dir, lookupFS)
			canonicalDirs[dir] = canonicalDir
		}
		candidate := tspath.CombinePaths(canonicalDir, base)
		canonical := candidate
		entries := loadDirEntries(canonicalDir)
		needsFileRealpath := true
		if entries.valid {
			baseKey := entryKey(base)
			_, isListed := entries.files[baseKey]
			_, isSymlink := entries.symlinks[baseKey]
			if isListed && !isSymlink {
				needsFileRealpath = false
			}
		}
		if needsFileRealpath {
			if realPath := hostfs.VFSRealpath(lookupFS, candidate); realPath != "" {
				canonical = tspath.NormalizePath(realPath)
			}
		}
		if lintProgramLexicalPathID(canonical, baseFS) == targetPhysID {
			return false
		}
	}
	return true
}

func acquireSpeculativeGeneration(
	ctx context.Context,
	content string,
	snapshot documentLintSnapshot,
	environment speculativeLintEnvironment,
) (linter.Generation, linter.ReleaseFunc, error) {
	if err := ctx.Err(); err != nil {
		return linter.Generation{}, nil, err
	}
	if snapshot.unavailable {
		return emptyLintGeneration(environment.processCwd), nil, nil
	}
	if !snapshot.configResolved {
		snapshot = resolveDocumentLintSnapshotConfig(snapshot, environment.baseFS)
	}
	target := snapshot.target
	if isDefaultExcludedLintPath(target.Path, environment.processCwd, environment.baseFS) ||
		snapshot.resolvedConfig.GloballyIgnored {
		return emptyLintGeneration(environment.processCwd), nil, nil
	}
	if snapshot.projectPolicyError != nil {
		return linter.Generation{}, nil, &documentProjectConfigError{cause: snapshot.projectPolicyError}
	}

	aliasesConflict := environment.aliasesConflict
	files := make(map[string]string, len(environment.openFiles)+2)
	for path, text := range environment.openFiles {
		files[path] = text
	}
	canonicalTarget := target.CanonicalPath
	if canonicalTarget == "" {
		canonicalTarget = target.Path
	}
	if prev, exists := environment.openFiles[hostfs.NormalizeAbsoluteDrive(tspath.NormalizePath(canonicalTarget))]; exists && prev != content {
		aliasesConflict = true
	}
	addEditorOverlayTarget(files, target, content)
	// Cache path queries only within this observation; the next fix round must
	// see its new editor text and fresh filesystem results.
	overlayFS := newCachedLintTargetOverlayFS(environment.baseFS, files, target)

	newGeneration := func(program *compiler.Program, sourceFile *ast.SourceFile, hasTypeInfo bool) linter.Generation {
		readText := func(path string, _ ast.SourceFileLike) (string, error) {
			if path != target.Path {
				return "", fmt.Errorf("unexpected LSP fix-all target %q", path)
			}
			return content, nil
		}
		return newLintGeneration(
			program,
			sourceFile,
			target,
			environment.processCwd,
			hasTypeInfo,
			snapshot.resolvedConfig.EnabledRules,
			pluginFileConfigForLintSnapshot(snapshot),
			readText,
		)
	}

	session := environment.session
	if session != nil && !aliasesConflict && session.prevProgram != nil && session.prevSourceFile != nil && session.matchesSnapshot(snapshot) {
		if !session.prevAliasChecked {
			session.prevAliasChecked = true
			session.prevCanReuse = isSpeculativeTargetUnaliased(
				session.prevProgram,
				session.prevSourceFile,
				target,
				overlayFS,
				environment.baseFS,
			)
		}
		if session.prevCanReuse {
			if updated, newFile, reused := tryReuseSpeculativeProgram(
				session.prevProgram,
				session.prevSourceFile,
				session.prevConfigDir,
				overlayFS,
				environment.sharedParseCache,
			); reused {
				session.prevProgram = updated
				session.prevSourceFile = newFile
				return newGeneration(updated, newFile, true), nil, nil
			}
		}
	}

	request := newStandaloneLintProjectRequestWithFS(target, overlayFS)
	request.sharedParseCache = environment.sharedParseCache
	if session != nil {
		request.localParseCache = session.localParseCache
	}
	loaders := request.loaders()
	if session != nil && !aliasesConflict {
		loaders.metadata = func(tsConfigPath string) (*lintProjectMetadata, bool, error) {
			tsConfigPath = tspath.NormalizePath(tsConfigPath)
			if metadata := request.projects[tsConfigPath]; metadata != nil {
				return metadata, true, nil
			}
			key := lintProgramLexicalPathID(tsConfigPath, environment.baseFS)
			if metadata := session.parsedMetadata[key]; metadata != nil {
				request.projects[tsConfigPath] = metadata
				return metadata, true, nil
			}
			metadata, available, err := request.loadMetadata(tsConfigPath)
			if err == nil && available && metadata != nil {
				if session.parsedMetadata == nil {
					session.parsedMetadata = make(map[lintProgramKey]*lintProjectMetadata)
				}
				session.parsedMetadata[key] = metadata
			}
			return metadata, available, err
		}
		loaders.program = func(metadata *lintProjectMetadata) (*compiler.Program, *ast.SourceFile, error) {
			program, sourceFile, err := request.program(metadata)
			if err == nil && program != nil && sourceFile != nil {
				session.recordProgram(program, sourceFile, tspath.GetDirectoryPath(metadata.configPath), snapshot)
			}
			return program, sourceFile, err
		}
	}

	program, sourceFile, hasTypeInfo, err := acquireLintProgram(
		snapshot.typeScriptConfigPaths,
		snapshot.projectPolicy,
		target,
		overlayFS,
		loaders,
	)
	if err != nil {
		return linter.Generation{}, nil, err
	}
	if sourceFile == nil {
		return emptyLintGeneration(environment.processCwd), nil, nil
	}
	return newGeneration(program, sourceFile, hasTypeInfo), nil, nil
}

type speculativeGenerationAcquire func(
	context.Context,
	string,
	documentLintSnapshot,
	speculativeLintEnvironment,
) (linter.Generation, linter.ReleaseFunc, error)

// speculativeGenerationProvider maps the pipeline-owned memory snapshot onto an
// isolated editor overlay. It never advances fix rounds and never mutates the
// resident Programs, open-document store, or diagnostics cache.
type speculativeGenerationProvider struct {
	uri             lsproto.DocumentUri
	targetPath      string
	snapshot        documentLintSnapshot
	environment     speculativeLintEnvironment
	acquire         speculativeGenerationAcquire
	originalContent string
}

func (s *Server) newSpeculativeGenerationProvider(
	uri lsproto.DocumentUri,
	originalContent string,
	snapshot documentLintSnapshot,
) *speculativeGenerationProvider {
	acquire := speculativeGenerationAcquire(acquireSpeculativeGeneration)
	if s.speculativeGeneration != nil {
		acquire = s.speculativeGeneration
	}
	environment := s.freezeSpeculativeLintEnvironment(uri, snapshot.target)
	if environment.session == nil {
		environment.session = &speculativeFixSession{
			localParseCache: hostfs.NewParseCache(),
		}
	}
	return &speculativeGenerationProvider{
		uri:             uri,
		targetPath:      snapshot.target.Path,
		snapshot:        snapshot,
		environment:     environment,
		acquire:         acquire,
		originalContent: originalContent,
	}
}

func (p *speculativeGenerationProvider) AcquireGeneration(
	ctx context.Context,
	snapshot linter.SourceSnapshot,
) (linter.Generation, linter.ReleaseFunc, error) {
	if p == nil {
		return linter.Generation{}, nil, errors.New("LSP fix-all generation provider is not configured")
	}
	if p.acquire == nil {
		return linter.Generation{}, nil, fmt.Errorf("LSP fix-all generation provider for %s is not configured", p.uri)
	}
	if err := ctx.Err(); err != nil {
		return linter.Generation{}, nil, err
	}
	content := p.originalContent
	files := snapshot.Files()
	if len(files) > 0 {
		if len(files) != 1 || files[0].Path != p.targetPath {
			return linter.Generation{}, nil, fmt.Errorf("LSP fix-all snapshot for %s must contain only %q", p.uri, p.targetPath)
		}
		content = files[0].Text
	}
	return p.acquire(ctx, content, p.snapshot, p.environment)
}

func (p *speculativeGenerationProvider) PlanGeneration(ctx context.Context, snapshot linter.SourceSnapshot) (linter.GenerationPlan, error) {
	return linter.GenerationProviderFunc(p.AcquireGeneration).PlanGeneration(ctx, snapshot)
}
