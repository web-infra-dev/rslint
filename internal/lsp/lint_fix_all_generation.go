package lsp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// speculativeResidentProgram captures an immutable view of a resident Program
// eligible to seed round 0 of source.fixAll without mutating lintProgramStore.
type speculativeResidentProgram struct {
	state      *lintProgramState
	program    *compiler.Program
	sourceFile *ast.SourceFile
	metadata   *lintProjectMetadata
	overlayFS  *frozenLintTargetOverlayFS
	clean      bool
	configDir  string
}

func (r *speculativeResidentProgram) canReuseDirectly(
	target target.File,
	content string,
	files map[string]string,
	baseFS vfs.FS,
) bool {
	if !r.clean || r.overlayFS == nil || r.sourceFile == nil {
		return false
	}
	if r.sourceFile.Text() != strings.TrimPrefix(content, utils.BOM) {
		return false
	}
	caseSensitive := true
	if baseFS != nil {
		caseSensitive = baseFS.CaseSensitivity().IsCaseSensitive()
	}
	canonical := target.CanonicalPath
	if canonical == "" {
		canonical = target.Path
	}
	if r.overlayFS.lexicalPathID != lspLexicalPathID(target.Path, caseSensitive) ||
		r.overlayFS.canonicalPathID != lspLexicalPathID(canonical, caseSensitive) {
		return false
	}
	return maps.Equal(r.overlayFS.overlayFiles, files)
}

// speculativeFixSession retains request-local metadata, ASTs, and the previous
// round's Program across speculative fix-all rounds. It is discarded as soon as
// handleFixAllCodeAction returns and never writes into lintProgramStore.
type speculativeFixSession struct {
	localParseCache  *hostfs.ParseCache
	residentMetadata map[lintProgramKey]*lintProjectMetadata
	parsedMetadata   map[lintProgramKey]*lintProjectMetadata
	residentPrograms map[lintProgramKey]*speculativeResidentProgram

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
	aliasChecked bool,
	canReuse bool,
) {
	s.prevProgram = program
	s.prevSourceFile = sourceFile
	s.prevConfigDir = configDir
	s.prevPolicy = snapshot.projectPolicy
	s.prevConfigPaths = slices.Clone(snapshot.typeScriptConfigPaths)
	s.prevAliasChecked = aliasChecked
	s.prevCanReuse = canReuse
}

// speculativeLintEnvironment captures the base filesystem identity, process
// directory, open-editor text, and read-only resident cache seeds used to build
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
		if s.lintPrograms.Usable() && !aliasesConflict && isDiskDocumentURI(uri) {
			env.session = s.captureSpeculativeFixSession(uri, target, openFiles)
		}
	}
	return env
}

func (s *Server) captureSpeculativeFixSession(
	uri lsproto.DocumentUri,
	target target.File,
	openFiles map[string]string,
) *speculativeFixSession {
	store := s.lintPrograms
	if store == nil || !store.Usable() {
		return nil
	}
	// If a non-lintable file (such as an unsaved tsconfig.json) is open in
	// s.documents, skip resident metadata/Program reuse so overlay edits to
	// configs are observed fresh from overlayFS.
	for docURI := range s.documents {
		if docURI == uri || !isDiskDocumentURI(docURI) {
			continue
		}
		if !config.IsSupportedLintFile(uriToPath(docURI)) {
			return nil
		}
	}
	targetPath := tspath.NormalizePath(target.Path)
	targetCanonical := target.CanonicalPath
	if targetCanonical == "" {
		targetCanonical = targetPath
	} else {
		targetCanonical = tspath.NormalizePath(targetCanonical)
	}
	targetLexID := lintProgramLexicalPathID(targetPath, s.fs)
	targetPhysID := lintProgramLexicalPathID(targetCanonical, s.fs)

	session := &speculativeFixSession{
		localParseCache: hostfs.NewParseCache(),
	}
	metadataCompatible := func(metadata *lintProjectMetadata) bool {
		if metadata == nil {
			return false
		}
		// If the target or another open file is absent from metadata's root
		// set yet matches its command-line glob, re-parse metadata from the
		// overlay instead of reusing a stale file list.
		if !metadata.Contains(targetPath, targetCanonical) &&
			(commandLinePossiblyMatchesFileName(metadata.commandLine, targetPath) ||
				(targetCanonical != targetPath && commandLinePossiblyMatchesFileName(metadata.commandLine, targetCanonical))) {
			return false
		}
		for filePath := range openFiles {
			if !metadata.Contains(filePath, "") &&
				commandLinePossiblyMatchesFileName(metadata.commandLine, filePath) {
				return false
			}
		}
		return true
	}

	if len(store.projectMetadata) > 0 || len(store.programs) > 0 {
		session.residentMetadata = make(map[lintProgramKey]*lintProjectMetadata, len(store.projectMetadata)+len(store.programs))
		for configPath, metadata := range store.projectMetadata {
			if metadataCompatible(metadata) {
				session.residentMetadata[lintProgramLexicalPathID(configPath, s.fs)] = metadata
			}
		}
		for key, state := range store.programs {
			if state == nil || state.metadata == nil {
				continue
			}
			if metadataCompatible(state.metadata) {
				session.residentMetadata[key] = state.metadata
			}
		}
	}

	for key, state := range store.programs {
		if state == nil || state.program == nil || state.metadata == nil || state.sources == nil {
			continue
		}
		if session.residentMetadata[key] != state.metadata {
			continue
		}
		targetSource := state.sources.SourceFileForTarget(targetPath, targetCanonical)
		if targetSource == nil {
			continue
		}
		if prevPhys, known := state.selectedSourceIdentities[targetLexID]; known && prevPhys != targetPhysID {
			continue
		}
		if _, aliased := state.aliasedPhysicalKeys[targetPhysID]; aliased {
			continue
		}
		if _, aliased := state.aliasedSourceKeys[targetSource.PathKey()]; aliased {
			continue
		}
		if _, aliased := state.aliasedSourceKeys[targetLexID]; aliased {
			continue
		}
		if !state.root.isUnaliasedPath(targetPath, targetCanonical, s.fs) {
			continue
		}
		clean := len(state.dirtyFiles) == 0
		if !clean {
			if len(state.dirtyFiles) != 1 {
				continue
			}
			if _, onlyTarget := state.dirtyFiles[targetSource.PathKey()]; !onlyTarget {
				continue
			}
		}
		if !residentStateMatchesOpenFiles(state, openFiles, s.fs) {
			continue
		}
		if session.residentPrograms == nil {
			session.residentPrograms = make(map[lintProgramKey]*speculativeResidentProgram, 1)
		}
		session.residentPrograms[key] = &speculativeResidentProgram{
			state:      state,
			program:    state.program,
			sourceFile: targetSource,
			metadata:   state.metadata,
			overlayFS:  state.overlayFS,
			clean:      clean,
			configDir:  tspath.GetDirectoryPath(state.metadata.configPath),
		}
	}
	return session
}

func residentStateMatchesOpenFiles(
	state *lintProgramState,
	openFiles map[string]string,
	baseFS vfs.FS,
) bool {
	for filePath, text := range openFiles {
		if sf := state.sources.SourceFileForCandidate(filePath, ""); sf != nil {
			if state.overlayFS != nil {
				if prev, ok := state.overlayFS.overlayFiles[filePath]; ok {
					if prev != text {
						return false
					}
					continue
				}
			}
			if sf.Text() != text {
				return false
			}
			continue
		}
		key := lintProgramLexicalPathID(filePath, baseFS)
		if _, seen := state.seenFiles[key]; seen {
			return false
		}
		if failedLookupPathSetMatches(state.failedLookups, key) {
			return false
		}
	}
	return true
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

func matchesResidentProjectReferences(
	program *compiler.Program,
	projects map[string]*lintProjectMetadata,
	rootKey lintProgramKey,
	baseFS vfs.FS,
) bool {
	for _, metadata := range projects {
		path := lintProgramLexicalPathID(metadata.configPath, baseFS)
		if path == rootKey {
			continue
		}
		if built, referenced := program.GetResolvedProjectReferenceFor(path); referenced &&
			!lintProjectSnapshotsEqual(metadata.commandLine, built, baseFS) {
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
	var release linter.ReleaseFunc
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
			if metadata := session.residentMetadata[key]; metadata != nil {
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
			key := lintProgramLexicalPathID(metadata.configPath, environment.baseFS)
			configDir := tspath.GetDirectoryPath(metadata.configPath)
			if resident := session.residentPrograms[key]; resident != nil &&
				resident.metadata == metadata &&
				resident.program != session.prevProgram &&
				matchesResidentProjectReferences(resident.program, request.projects, key, environment.baseFS) {
				if resident.canReuseDirectly(target, content, files, environment.baseFS) {
					resident.state.borrowers++
					var once sync.Once
					release = func() {
						once.Do(func() {
							resident.state.borrowers--
						})
					}
					session.recordProgram(resident.program, resident.sourceFile, resident.configDir, snapshot, true, true)
					return resident.program, resident.sourceFile, nil
				}
				if updated, newFile, reused := tryReuseSpeculativeProgram(
					resident.program,
					resident.sourceFile,
					resident.configDir,
					overlayFS,
					environment.sharedParseCache,
				); reused {
					session.recordProgram(updated, newFile, resident.configDir, snapshot, true, true)
					return updated, newFile, nil
				}
			}
			program, sourceFile, err := request.program(metadata)
			if err == nil && program != nil && sourceFile != nil {
				session.recordProgram(program, sourceFile, configDir, snapshot, false, false)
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
		if release != nil {
			release()
		}
		return linter.Generation{}, nil, err
	}
	if sourceFile == nil {
		if release != nil {
			release()
		}
		return emptyLintGeneration(environment.processCwd), nil, nil
	}
	return newGeneration(program, sourceFile, hasTypeInfo), release, nil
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
