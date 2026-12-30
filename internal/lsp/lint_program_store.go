package lsp

import (
	"cmp"
	"context"
	"maps"
	"runtime"
	"slices"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

// Memory-weighted residency parameters for background open tabs. Active
// borrowed Programs are never evicted early; least-recently-used idle
// background Programs drop their heavy compiler state while retaining a tiny
// path-only summary so unrelated edits do not thrash them and evicted tabs
// rebuild transparently on demand.
const (
	// defaultMaxResidentPrograms is a safety count cap for tiny packages so
	// residency stays bounded even when individual Programs have small graphs.
	defaultMaxResidentPrograms = 32
	// minResidentPrograms keeps at least two recently-used Programs resident
	// under memory-weighted eviction so switching between two large projects
	// does not thrash, unless maxPrograms is explicitly configured lower.
	minResidentPrograms = 2

	lspMemoryGiB = uint64(1) << 30

	constrainedLSPMemoryBudget = 1200
	defaultLSPMemoryBudget     = 1800
	standardLSPMemoryBudget    = 3000
	maxLSPMemoryBudget         = 5400

	// lspProgramBaseWeight prices a single-checker resident Program's baseline
	// heap cost (checker tables + shared-library symbol state) in file-equivalent
	// units matching internal/linter's memory budget calibration (~1 MiB/unit).
	lspProgramBaseWeight = 150

	// substantialEvictionGCWeight is the minimum dropped weight in one prune or
	// invalidation before requesting an asynchronous runtime.GC(). Smaller
	// evictions rely on Go's normal GC and GOMEMLIMIT pacing.
	substantialEvictionGCWeight = 1000
)

var (
	lspHostMemoryLimit       = sysmem.EffectiveMemoryLimit
	programEvictionGCRunning atomic.Bool
)

func computeLSPResidentMemoryBudget(limit sysmem.MemoryLimit) int {
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*lspMemoryGiB):
		return constrainedLSPMemoryBudget
	case !limit.Known || limit.Bytes <= 8*lspMemoryGiB:
		return defaultLSPMemoryBudget
	case limit.Bytes <= 16*lspMemoryGiB:
		span := standardLSPMemoryBudget - defaultLSPMemoryBudget
		return defaultLSPMemoryBudget + int((limit.Bytes-8*lspMemoryGiB)*uint64(span)/(8*lspMemoryGiB))
	case limit.Bytes < 48*lspMemoryGiB:
		span := maxLSPMemoryBudget - standardLSPMemoryBudget
		return standardLSPMemoryBudget + int((limit.Bytes-16*lspMemoryGiB)*uint64(span)/(32*lspMemoryGiB))
	default:
		return maxLSPMemoryBudget
	}
}

func defaultLSPResidentMemoryBudget() int {
	return computeLSPResidentMemoryBudget(lspHostMemoryLimit())
}

func lspProgramMemoryWeight(p *compiler.Program) int {
	if p == nil {
		return lspProgramBaseWeight
	}
	nonDefaultLibCount := 0
	for _, sf := range p.GetSourceFiles() {
		if sf == nil || !p.IsSourceFileDefaultLibrary(sf.PathKey()) {
			nonDefaultLibCount++
		}
	}
	return lspProgramBaseWeight + nonDefaultLibCount
}

func triggerProgramEvictionGCIfNeeded(evictedWeight int) {
	if evictedWeight < substantialEvictionGCWeight {
		return
	}
	if !programEvictionGCRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer programEvictionGCRunning.Store(false)
		runtime.GC()
	}()
}

// lintProgramStore owns the configured Programs selected by open documents.
// Explicit and discovered projects share the same editor construction semantics.
type lintProgramStore struct {
	server              *Server
	generation          uint64
	accessSeq           uint64
	maxPrograms         int
	memoryBudget        int
	documentPrograms    map[lsproto.DocumentUri]lintProgramKey
	parseCache          *hostfs.ParseCache
	coverage            *lintProgramCoverage
	programs            map[lintProgramKey]*lintProgramState
	evictedPrograms     map[lintProgramKey]*evictedProgramDeps
	projectMetadata     map[string]*lintProjectMetadata
	observedRootConfigs map[string]struct{}
}

type lintProgramKey = tspath.PathKey

type programStoreUpdate struct {
	fullRefresh    bool
	affectedOwners []lsproto.DocumentUri
}

type watchedFilesUpdate struct {
	fullRefresh    bool
	affectedOwners []lsproto.DocumentUri
	changedPaths   []lsproto.DocumentUri
}

func (u watchedFilesUpdate) needsRefresh() bool {
	return u.fullRefresh || len(u.affectedOwners) > 0 || len(u.changedPaths) > 0
}

// projectRootIdentity freezes one project directory's lexical and physical
// identities at build time so canonical-path events under a symlinked
// workspace root (such as macOS /var -> /private/var) project cleanly back
// into the project's lexical path space without raw byte slicing.
type projectRootIdentity struct {
	lexical         string
	canonical       string
	lexicalKey      tspath.PathKey
	canonicalKey    tspath.PathKey
	caseSensitivity tspath.CaseSensitivity
}

type projectCommandLine struct {
	commandLine *tsoptions.ParsedCommandLine
	root        projectRootIdentity
}

type lintProgramState struct {
	program    *compiler.Program
	tracker    *lintTrackingFS
	sources    *hostfs.ProgramSourceLookup
	overlayFS  *frozenLintTargetOverlayFS
	dirtyFiles map[tspath.PathKey]struct{}
	// A detached typed request keeps the compiler host's filesystem immutable
	// until its finalizer returns to the dispatch loop.
	borrowers    int
	lastUsed     uint64
	memoryWeight int
	root         projectRootIdentity
	commandLines []projectCommandLine
	// Sources that were symlink-aliased (or outside root) at build time map
	// their lexical/source PathKeys to their build-time canonical PathKey so
	// eviction needs zero disk I/O and replacement invalidates cleanly.
	aliasedSourceKeys map[tspath.PathKey]tspath.PathKey
	// Physical PathKeys belonging to any symlink-aliased source or shared by
	// multiple SourceFiles in this Program. Content changes matching one of
	// these keys rebuild rather than incrementally updating only one path.
	aliasedPhysicalKeys map[tspath.PathKey]struct{}
	// Failed lookups close the gap between a file appearing and the client's
	// corresponding watcher notification; seenFiles tracks exact observed files
	// for redirected symlinked dependencies.
	failedLookups            map[tspath.PathKey]struct{}
	seenFiles                map[tspath.PathKey]struct{}
	selectedSourceIdentities map[tspath.PathKey]tspath.PathKey
	metadata                 *lintProjectMetadata
}

// evictedProgramDeps retains lightweight config/path dependency metadata for
// open tabs whose resident Program was evicted by the residency cap. It holds
// no *compiler.Program, checker, overlay, source AST, or VFS refs.
type evictedProgramDeps struct {
	root          projectRootIdentity
	commandLines  []projectCommandLine
	sourcePaths   map[tspath.PathKey]struct{}
	failedLookups map[tspath.PathKey]struct{}
}

type lintProgramRequest struct {
	store             *lintProgramStore
	storeGeneration   uint64
	ctx               context.Context
	uri               lsproto.DocumentUri
	overlayFiles      map[string]string
	overlayFS         *frozenLintTargetOverlayFS
	discoveryFS       *lintTrackingFS
	target            target.File
	freshOnly         bool
	overlayPrepared   bool
	usedKey           lintProgramKey
	usedState         *lintProgramState
	borrowedState     *lintProgramState
	previousOwner     lintProgramKey
	projectMetadata   map[string]*lintProjectMetadata
	transientMetadata map[string]struct{}
}

func newLintProgramStore(server *Server) *lintProgramStore {
	return &lintProgramStore{
		server:              server,
		maxPrograms:         defaultMaxResidentPrograms,
		memoryBudget:        defaultLSPResidentMemoryBudget(),
		documentPrograms:    make(map[lsproto.DocumentUri]lintProgramKey),
		parseCache:          hostfs.NewParseCache(),
		coverage:            newLintProgramCoverage(server),
		programs:            make(map[lintProgramKey]*lintProgramState),
		evictedPrograms:     make(map[lintProgramKey]*evictedProgramDeps),
		projectMetadata:     make(map[string]*lintProjectMetadata),
		observedRootConfigs: make(map[string]struct{}),
	}
}

func (s *lintProgramStore) Usable() bool {
	return s != nil && !s.coverage.disabled
}

func (s *lintProgramStore) Request(
	ctx context.Context,
	uri lsproto.DocumentUri,
	target target.File,
) (lintProgramLoader, lintProjectMetadataLoader, func()) {
	request := s.request(ctx, uri, target)
	return request.load, request.loadMetadata, request.finalize
}

func (s *lintProgramStore) request(
	ctx context.Context,
	uri lsproto.DocumentUri,
	target target.File,
) *lintProgramRequest {
	target.Path = tspath.NormalizePath(target.Path)
	if target.CanonicalPath != "" {
		target.CanonicalPath = tspath.NormalizePath(target.CanonicalPath)
	}
	if target.CanonicalParentPath != "" {
		target.CanonicalParentPath = tspath.NormalizePath(target.CanonicalParentPath)
	}
	return &lintProgramRequest{
		store:             s,
		storeGeneration:   s.generation,
		ctx:               ctx,
		uri:               uri,
		target:            target,
		previousOwner:     s.documentPrograms[uri],
		projectMetadata:   make(map[string]*lintProjectMetadata),
		transientMetadata: make(map[string]struct{}),
	}
}

func (r *lintProgramRequest) key(configPath string) lintProgramKey {
	return lintProgramLexicalPathID(configPath, r.store.server.fs)
}

func (r *lintProgramRequest) createProgram(metadata *lintProjectMetadata, fsys vfs.FS) (*compiler.Program, error) {
	commandLine := singleCheckerLintCommandLine(metadata.commandLine)
	host := hostfs.WithASTCache(hostfs.CreateCompilerHost(tspath.GetDirectoryPath(metadata.configPath), fsys), r.store.parseCache)
	return hostfs.CreateProgramFromParsedConfigLenientWithProjectReferences(false, commandLine,
		newLintProjectReferenceHost(host, r.projectMetadata))
}

func (r *lintProgramRequest) loadMetadata(
	configFileName string,
) (*lintProjectMetadata, bool, error) {
	metadata, err := r.metadata(configFileName)
	return metadata, err == nil && metadata != nil, err
}

func (r *lintProgramRequest) prepareOverlay() {
	if r.overlayPrepared {
		return
	}
	r.overlayPrepared = true
	server := r.store.server
	content, open := server.documents[r.uri]
	files, aliasesConflict := server.currentEditorOverlayFilesForFrozenTarget(r.uri, r.target, content, open)
	r.overlayFiles = files
	r.overlayFS = newFrozenLintTargetOverlayFS(server.fs, files, r.target)
	r.discoveryFS = newLintTrackingFS(r.overlayFS)
	if aliasesConflict {
		r.store.Invalidate()
		r.freshOnly = true
	}
}

// freshFS shares repeated disk and projected-overlay queries within one
// observation. A new view after watcher registration or an editor event keeps
// cached misses and symlink identities out of the next observation.
func (r *lintProgramRequest) freshFS() vfs.FS {
	return newCachedLintTargetOverlayFS(r.store.server.fs, r.overlayFiles, r.target)
}

func (r *lintProgramRequest) metadata(
	configFileName string,
) (*lintProjectMetadata, error) {
	r.prepareOverlay()
	configFileName = tspath.NormalizePath(configFileName)
	if metadata := r.projectMetadata[configFileName]; metadata != nil {
		return metadata, nil
	}
	if !r.freshOnly && r.store.Usable() {
		if state := r.store.programs[r.key(configFileName)]; state != nil && state.metadata != nil {
			r.projectMetadata[configFileName] = state.metadata
			return state.metadata, nil
		}
		if metadata := r.store.projectMetadata[configFileName]; metadata != nil {
			r.projectMetadata[configFileName] = metadata
			return metadata, nil
		}
	}

	r.store.observedRootConfigs[configFileName] = struct{}{}
	metadata, retain, err := r.parseProjectMetadata(configFileName)
	if err != nil {
		return nil, err
	}
	r.projectMetadata[configFileName] = metadata
	if retain {
		r.store.projectMetadata[configFileName] = metadata
	} else {
		r.transientMetadata[configFileName] = struct{}{}
	}
	return metadata, nil
}

func (r *lintProgramRequest) parseProjectMetadata(
	configFileName string,
) (*lintProjectMetadata, bool, error) {
	if r.freshOnly || !r.store.Usable() {
		metadata, err := parseStandaloneLintProject(
			configFileName,
			r.overlayFS,
			r.store.server.fs,
		)
		return metadata, false, err
	}

	for attempt := range 2 {
		tracker := newLintTrackingFS(r.freshFS())
		metadata, err := parseStandaloneLintProject(
			configFileName,
			tracker,
			r.store.server.fs,
		)
		if err != nil {
			return nil, false, err
		}
		lookups := tracker.drain()
		added, safe := r.store.ensureCoverage(
			r.ctx,
			lookups.seenFiles,
			tspath.GetDirectoryPath(configFileName),
		)
		if err := r.ctx.Err(); err != nil {
			return nil, false, err
		}
		if !safe {
			r.freshOnly = true
			return metadata, false, nil
		}
		if added && attempt == 0 {
			continue
		}
		if added {
			// The second parse expanded watcher coverage again. Serve this
			// request, but do not retain metadata from the uncovered interval.
			return metadata, false, nil
		}
		return metadata, true, nil
	}
	panic("unreachable")
}

func (r *lintProgramRequest) load(
	metadata *lintProjectMetadata,
) (*compiler.Program, *ast.SourceFile, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, nil, err
	}
	r.prepareOverlay()
	configFileName := metadata.configPath
	if r.freshOnly || !r.store.Usable() {
		return r.loadFresh(metadata)
	}

	state := r.store.programs[r.key(configFileName)]
	if state == nil || !r.matchesMetadata(state, metadata) {
		return r.rebuild(configFileName, metadata)
	}
	targetSource := state.sources.SourceFileForTarget(
		r.target.Path,
		r.target.CanonicalPath,
	)
	if content, open := r.store.server.documents[r.uri]; open {
		r.store.markStateSourceContent(state, targetSource, content)
	}
	if state.borrowers != 0 {
		// Reuse an unchanged Program without replacing its frozen filesystem
		// while another document can still query it.
		if len(state.dirtyFiles) == 0 {
			return r.result(configFileName, state)
		}
		return r.rebuild(configFileName, metadata)
	}
	// Cache filesystem queries only within this editor observation. The stable
	// host must see a fresh view on every request, including incremental updates.
	state.tracker.Inner = r.freshFS()
	if len(state.dirtyFiles) == 0 {
		return r.result(configFileName, state)
	}

	state.tracker.reset()
	program := state.program
	allGraphsReused := true
	for _, dirtyPath := range sortedLintProgramPaths(state.dirtyFiles) {
		oldSourceFile := program.GetSourceFileByPath(dirtyPath)
		if oldSourceFile == nil {
			return r.rebuild(configFileName, state.metadata)
		}
		updated, newSourceFile, graphReused, err :=
			program.UpdateProgram(r.ctx, dirtyPath, program.Host(), nil, nil)
		if err != nil {
			if r.ctx.Err() != nil {
				return nil, nil, err
			}
			return r.rebuild(configFileName, state.metadata)
		}
		if updated == nil {
			return r.rebuild(configFileName, state.metadata)
		}
		updated.BindSourceFiles()
		if graphReused &&
			!lintProgramGraphReusable(program, updated, oldSourceFile, newSourceFile) {
			return r.rebuild(configFileName, state.metadata)
		}
		program = updated
		if !graphReused {
			allGraphsReused = false
			clear(state.failedLookups)
			clear(state.seenFiles)
			clear(state.selectedSourceIdentities)
			break
		}
	}

	state.program = program
	state.overlayFS = r.overlayFS
	if allGraphsReused {
		state.sources.UpdateProgramForReusedGraph(program, r.overlayFS)
	} else {
		state.memoryWeight = lspProgramMemoryWeight(program)
		state.sources = hostfs.NewProgramSourceLookup(program, r.overlayFS)
		state.recordAliasedSources(state.tracker.Inner, r.store.server.fs)
		state.recordProjectReferences(state.tracker.Inner, r.store.server.fs)
	}
	clear(state.dirtyFiles)
	added, safe := r.cover(state)
	if !safe {
		return program, state.sources.SourceFileForTarget(
			r.target.Path,
			r.target.CanonicalPath,
		), nil
	}
	if added {
		return r.rebuild(configFileName, state.metadata)
	}
	return r.result(configFileName, state)
}

// matchesMetadata checks only snapshots this request has already observed.
// Watchers still own invalidation; a newly observed reference may not be
// discarded merely because the resident root snapshot is unchanged.
func (r *lintProgramRequest) matchesMetadata(state *lintProgramState, root *lintProjectMetadata) bool {
	if state.metadata != root || len(r.transientMetadata) != 0 {
		return false
	}
	rootPath := lintProgramLexicalPathID(root.configPath, r.store.server.fs)
	for _, metadata := range r.projectMetadata {
		path := lintProgramLexicalPathID(metadata.configPath, r.store.server.fs)
		if path == rootPath {
			continue
		}
		if built, referenced := state.program.GetResolvedProjectReferenceFor(path); referenced &&
			!lintProjectSnapshotsEqual(metadata.commandLine, built, r.store.server.fs) {
			return false
		}
	}
	return true
}

func (r *lintProgramRequest) loadFresh(
	metadata *lintProjectMetadata,
) (*compiler.Program, *ast.SourceFile, error) {
	program, err := r.createProgram(metadata, r.freshFS())
	if err != nil {
		return nil, nil, err
	}
	return program, sourceFileForTarget(program, r.target, r.overlayFS), nil
}

func (r *lintProgramRequest) rebuild(
	configFileName string,
	metadata *lintProjectMetadata,
) (*compiler.Program, *ast.SourceFile, error) {
	delete(r.store.programs, r.key(configFileName))
	if metadata == nil {
		var err error
		metadata, err = r.metadata(configFileName)
		if err != nil {
			return nil, nil, err
		}
	}
	// A selected reference may also predate stable watcher coverage. The host
	// can retain any successful metadata from this request, so none of those
	// snapshots may cross the request boundary while coverage is unsettled.
	if r.freshOnly || !r.store.Usable() || len(r.transientMetadata) != 0 {
		program, err := r.createProgram(metadata, r.freshFS())
		if err != nil {
			return nil, nil, err
		}
		return program, sourceFileForTarget(program, r.target, r.overlayFS), nil
	}

	r.store.coverage.prepareProgram(r.ctx, tspath.GetDirectoryPath(configFileName))

	// Register any dependencies outside the prepared coverage, then rebuild
	// once so no filesystem change can fall into the registration gap.
	for attempt := range 2 {
		if err := r.ctx.Err(); err != nil {
			return nil, nil, err
		}
		// Each retry starts after watcher registration with a fresh filesystem
		// view, so cached misses cannot hide a change in the registration gap.
		tracker := newLintTrackingFS(r.freshFS())
		program, err := r.createProgram(metadata, tracker)
		if err != nil {
			return nil, nil, err
		}
		state := &lintProgramState{
			program:                  program,
			tracker:                  tracker,
			sources:                  hostfs.NewProgramSourceLookup(program, r.overlayFS),
			overlayFS:                r.overlayFS,
			dirtyFiles:               make(map[tspath.PathKey]struct{}),
			memoryWeight:             lspProgramMemoryWeight(program),
			root:                     newProjectRootIdentity(program.GetCurrentDirectory().AsString(), tracker.Inner, r.store.server.fs),
			failedLookups:            make(map[tspath.PathKey]struct{}),
			seenFiles:                make(map[tspath.PathKey]struct{}),
			selectedSourceIdentities: make(map[tspath.PathKey]tspath.PathKey),
			metadata:                 metadata,
		}
		sourceFile := state.sources.SourceFileForTarget(
			r.target.Path,
			r.target.CanonicalPath,
		)
		if sourceFile == nil {
			// A fallback probe that did not contain this target must not make an
			// unrelated Program resident. Previously selected resident Programs
			// are handled by load and remain available to their documents.
			return program, nil, nil
		}
		added, safe := r.cover(state)
		if !safe {
			return program, sourceFile, nil
		}
		if added && attempt == 0 {
			continue
		}
		if added {
			// Lazy compiler reads expanded coverage again. Serve this Program
			// once, but do not retain it across the uncovered interval.
			return program, sourceFile, nil
		}
		state.recordAliasedSources(tracker.Inner, r.store.server.fs)
		state.recordProjectReferences(tracker.Inner, r.store.server.fs)
		r.store.deleteProjectMetadata(configFileName)
		key := r.key(configFileName)
		delete(r.store.evictedPrograms, key)
		r.store.programs[key] = state
		return r.result(configFileName, state)
	}
	panic("unreachable")
}

func (r *lintProgramRequest) result(
	configFileName string,
	state *lintProgramState,
) (*compiler.Program, *ast.SourceFile, error) {
	sourceFile := state.sources.SourceFileForTarget(
		r.target.Path,
		r.target.CanonicalPath,
	)
	if sourceFile != nil {
		if r.borrowedState != state {
			if r.borrowedState != nil {
				r.borrowedState.borrowers--
			}
			state.borrowers++
			r.borrowedState = state
		}
		state.rememberSelectedTarget(r.target, r.store.server.fs)
		r.store.accessSeq++
		state.lastUsed = r.store.accessSeq
		r.usedKey = r.key(configFileName)
		r.usedState = state
	}
	return state.program, sourceFile, nil
}

// Required coverage gates cache retention. An abandoned request cannot verify
// new inputs, but says nothing about the client's watcher capability. Keep
// acknowledged watches and let the next request rebuild and retry coverage.
func (s *lintProgramStore) ensureCoverage(ctx context.Context, files []string, directory string) (added bool, safe bool) {
	added, safe, _ = s.coverage.ensure(ctx, files, directory)
	if !safe {
		if ctx.Err() == nil {
			s.coverage.disabled = true
		}
		s.Invalidate()
	}
	return added, safe
}

func (r *lintProgramRequest) cover(state *lintProgramState) (added bool, safe bool) {
	return r.coverWithContext(r.ctx, state)
}

func (r *lintProgramRequest) coverWithContext(ctx context.Context, state *lintProgramState) (added bool, safe bool) {
	lookups := state.tracker.drain()
	state.recordLookups(lookups, state.tracker.Inner, r.store.server.fs)
	return r.store.ensureCoverage(ctx, lookups.seenFiles, state.program.GetCurrentDirectory().AsString())
}

// finalizeCtx detaches delayed finalization from a completed per-request
// context (such as textDocument/codeAction) while still canceling when
// dispatchLoop shuts down.
func (r *lintProgramRequest) finalizeCtx() context.Context {
	if r.store != nil && r.store.server != nil {
		if r.store.server.dispatchCtx != nil {
			return r.store.server.dispatchCtx
		}
		if r.store.server.backgroundCtx != nil {
			return r.store.server.backgroundCtx
		}
	}
	return r.ctx
}

func (r *lintProgramRequest) finalize() {
	if r.borrowedState != nil {
		r.borrowedState.borrowers--
		r.borrowedState = nil
	}
	defer r.store.prune()
	// A detached semantic borrower may finish after a configuration invalidation
	// or another owner selection. It can cover only its own resident state.
	if r.usedState != nil && r.store.programs[r.usedKey] != r.usedState {
		return
	}
	_, open := r.store.server.documents[r.uri]
	updateOwner := open && r.storeGeneration == r.store.generation && r.store.documentPrograms[r.uri] == r.previousOwner
	if updateOwner {
		delete(r.store.documentPrograms, r.uri)
	}
	if !r.store.Usable() || (r.store.server != nil && r.store.server.shuttingDown.Load()) {
		return
	}
	ctx := r.finalizeCtx()
	if ctx.Err() != nil {
		return
	}
	if updateOwner && r.discoveryFS != nil {
		lookups := r.discoveryFS.drain()
		added, safe := r.store.ensureCoverage(ctx, lookups.seenFiles, r.store.server.cwd)
		if !safe {
			return
		}
		if added {
			// Re-select after registering missing-config probes, closing the interval
			// in which a new config could appear before its watcher became active.
			r.store.Invalidate()
			_ = r.store.server.RefreshDiagnostics(ctx)
			return
		}
	}
	if r.usedState == nil {
		return
	}
	// Covering drains and resets the shared filesystem tracker. The last
	// borrower can cover all reads from this frozen Program.
	if r.usedState.borrowers == 0 {
		if !updateOwner && !r.store.hasProgramOwner(r.usedKey) {
			return
		}
		added, safe := r.coverWithContext(ctx, r.usedState)
		if !safe || added {
			delete(r.store.programs, r.usedKey)
			return
		}
	}
	if _, open := r.store.server.documents[r.uri]; updateOwner && open && r.store.programs[r.usedKey] == r.usedState {
		r.store.documentPrograms[r.uri] = r.usedKey
	}
}

func (s *Server) releaseDocumentProgram(uri lsproto.DocumentUri) {
	if s.lintPrograms != nil {
		delete(s.lintPrograms.documentPrograms, uri)
		s.lintPrograms.prune()
	}
}

func (s *lintProgramState) programMemoryWeight() int {
	if s.memoryWeight <= 0 {
		s.memoryWeight = lspProgramMemoryWeight(s.program)
	}
	return s.memoryWeight
}

// prune bounds Program and parsed-source residency to document ownership,
// requests still establishing ownership of a borrowed state, and the
// memory-weighted least-recently-used background residency budget.
func (s *lintProgramStore) prune() {
	live := make(map[lintProgramKey]bool, len(s.documentPrograms))
	for _, key := range s.documentPrograms {
		live[key] = true
	}
	for key := range s.evictedPrograms {
		if !live[key] {
			delete(s.evictedPrograms, key)
		}
	}
	evictedWeight := 0
	for key, state := range s.programs {
		if !live[key] && state.borrowers == 0 {
			evictedWeight += state.programMemoryWeight()
			delete(s.programs, key)
			delete(s.evictedPrograms, key)
			if state.metadata != nil {
				s.deleteProjectMetadata(state.metadata.configPath)
			}
		}
	}
	if len(s.programs) > 0 && (s.maxPrograms > 0 || s.memoryBudget > 0) {
		// Retain the most-recently-used Programs that fit within both the
		// memory-weighted budget (subject to a residency floor of 2 Programs)
		// and the hard maxPrograms safety/test cap. Borrowed Programs outside
		// the retained set stay alive until their final borrower ends while
		// still charging their live weight against remaining idle headroom.
		ordered := make([]lintProgramKey, 0, len(s.programs))
		for key := range s.programs {
			ordered = append(ordered, key)
		}
		slices.SortFunc(ordered, func(a, b lintProgramKey) int {
			if c := cmp.Compare(s.programs[b].lastUsed, s.programs[a].lastUsed); c != 0 {
				return c
			}
			return cmp.Compare(b, a)
		})
		minFloor := minResidentPrograms
		if s.maxPrograms > 0 && s.maxPrograms < minFloor {
			minFloor = s.maxPrograms
		}
		retainedCount := 0
		retainedWeight := 0
		for _, key := range ordered {
			state := s.programs[key]
			weight := state.programMemoryWeight()
			overCount := s.maxPrograms > 0 && retainedCount >= s.maxPrograms
			overBudget := s.memoryBudget > 0 && retainedCount >= minFloor && retainedWeight+weight > s.memoryBudget
			if !overCount && !overBudget {
				retainedCount++
				retainedWeight += weight
				continue
			}
			if state.borrowers != 0 {
				retainedCount++
				retainedWeight += weight
				continue
			}
			evictedWeight += weight
			delete(s.programs, key)
			if state.metadata != nil {
				s.deleteProjectMetadata(state.metadata.configPath)
			}
			if live[key] {
				s.evictedPrograms[key] = newEvictedProgramDeps(state, s.server.fs)
			}
		}
	}
	programs := make([]*compiler.Program, 0, len(s.programs))
	for _, state := range s.programs {
		programs = append(programs, state.program)
	}
	s.parseCache.RetainOnlyKeepingBundled(programs)
	if len(s.documentPrograms) == 0 && len(programs) == 0 {
		clear(s.projectMetadata)
		clear(s.observedRootConfigs)
		clear(s.evictedPrograms)
	}
	triggerProgramEvictionGCIfNeeded(evictedWeight)
}

func (s *lintProgramStore) DidOpen(
	uri lsproto.DocumentUri,
	content string,
	existedOnDisk bool,
) []lsproto.DocumentUri {
	affected, _ := s.didOpenWithIdentity(uri, content, existedOnDisk)
	return affected
}

func (s *lintProgramStore) didOpenWithIdentity(
	uri lsproto.DocumentUri,
	content string,
	existedOnDisk bool,
) ([]lsproto.DocumentUri, *config.PathIdentity) {
	if !isDiskDocumentURI(uri) {
		return nil, nil
	}
	filePath := uriToPath(uri)
	if _, ok := lspTryRootedFilePath(filePath); !ok {
		// Non-disk buffers cannot enter configured disk projects.
		return nil, nil
	}
	if !existedOnDisk {
		s.Invalidate()
		return nil, nil
	}
	return s.markContentWithIdentity(filePath, content, true)
}

func (s *lintProgramStore) DidChange(uri lsproto.DocumentUri, content string) []lsproto.DocumentUri {
	affected, _ := s.didChangeWithIdentity(uri, content)
	return affected
}

func (s *lintProgramStore) didChangeWithIdentity(
	uri lsproto.DocumentUri,
	content string,
) ([]lsproto.DocumentUri, *config.PathIdentity) {
	if !isDiskDocumentURI(uri) {
		return nil, nil
	}
	filePath := uriToPath(uri)
	if _, ok := lspTryRootedFilePath(filePath); !ok {
		return nil, nil
	}
	return s.markContentWithIdentity(filePath, content, false)
}

func (s *lintProgramStore) DidSave(uri lsproto.DocumentUri, open bool) programStoreUpdate {
	if !isDiskDocumentURI(uri) {
		return programStoreUpdate{}
	}
	filePath := tspath.NormalizePath(uriToPath(uri))
	if !open || !isLintableScriptFile(uri) || s.isObservedRootConfig(filePath) {
		s.Invalidate()
		return programStoreUpdate{fullRefresh: true}
	}
	owners := s.markSavedContent(filePath, uri, s.server.documents[uri], s.server.fs)
	return programStoreUpdate{affectedOwners: owners}
}

func (s *lintProgramStore) DidClose(uri lsproto.DocumentUri) []lsproto.DocumentUri {
	delete(s.documentPrograms, uri)
	defer s.prune()
	if !isDiskDocumentURI(uri) {
		return nil
	}
	filePath := uriToPath(uri)
	rooted, ok := lspTryRootedFilePath(filePath)
	if !ok {
		return nil
	}
	if s.server.fs == nil {
		s.Invalidate()
		return nil
	}
	content, ok := s.server.fs.ReadFile(rooted)
	if !ok {
		s.Invalidate()
		return nil
	}
	return s.markContent(filePath, content, false)
}

// DidChangeWatchedFiles returns whether diagnostics need to be refreshed. A
// custom project path may previously have failed to resolve, leaving no
// resident Program even though a filesystem change alters its lint policy.
func (s *lintProgramStore) DidChangeWatchedFiles(
	changes []*lsproto.FileEvent,
) bool {
	return s.didChangeWatchedFiles(changes).needsRefresh()
}

func (s *lintProgramStore) didChangeWatchedFiles(
	changes []*lsproto.FileEvent,
) watchedFilesUpdate {
	var update watchedFilesUpdate
	affectedSet := make(map[lsproto.DocumentUri]struct{})
	var batchFS vfs.FS
	getBatchFS := func() vfs.FS {
		if batchFS == nil && s.server.fs != nil {
			batchFS = cachedvfs.From(s.server.fs)
		}
		return batchFS
	}
	for _, change := range changes {
		if change == nil {
			continue
		}
		if s.isOpenSourceOverlayWatchChange(change) {
			uri := change.Uri
			owners := s.markSavedContent(
				uriToPath(uri),
				uri,
				s.server.documents[uri],
				getBatchFS(),
			)
			for _, owner := range owners {
				if _, seen := affectedSet[owner]; !seen {
					affectedSet[owner] = struct{}{}
					update.affectedOwners = append(update.affectedOwners, owner)
				}
			}
			update.changedPaths = append(update.changedPaths, uri)
			continue
		}
		invalidated := s.Invalidate()
		update.fullRefresh = invalidated ||
			len(update.affectedOwners) > 0 ||
			len(update.changedPaths) > 0 ||
			len(s.server.documents) > 0
		return update
	}
	return update
}

func (s *lintProgramStore) isOpenSourceOverlayWatchChange(
	change *lsproto.FileEvent,
) bool {
	if change == nil || change.Type != lsproto.FileChangeTypeChanged {
		return false
	}
	uri := change.Uri
	_, open := s.server.documents[uri]
	return open && isDiskDocumentURI(uri) && isLintableScriptFile(uri)
}

func (s *lintProgramStore) Invalidate() bool {
	s.generation++
	evictedWeight := 0
	for _, state := range s.programs {
		evictedWeight += state.programMemoryWeight()
	}
	hadState := len(s.programs) != 0 ||
		len(s.evictedPrograms) != 0 ||
		len(s.projectMetadata) != 0 ||
		len(s.observedRootConfigs) != 0
	clear(s.programs)
	clear(s.evictedPrograms)
	clear(s.documentPrograms)
	s.parseCache.RetainOnlyKeepingBundled(nil)
	clear(s.projectMetadata)
	clear(s.observedRootConfigs)
	triggerProgramEvictionGCIfNeeded(evictedWeight)
	return hadState
}

func (s *lintProgramStore) deleteProjectMetadata(configPath string) {
	if configPath == "" || len(s.projectMetadata) == 0 {
		return
	}
	delete(s.projectMetadata, configPath)
	targetKey := lintProgramLexicalPathID(configPath, s.server.fs)
	for key := range s.projectMetadata {
		if lintProgramLexicalPathID(key, s.server.fs) == targetKey {
			delete(s.projectMetadata, key)
		}
	}
}

func (s *lintProgramStore) isObservedRootConfig(filePath string) bool {
	if len(s.observedRootConfigs) == 0 || filePath == "" {
		return false
	}
	targetID := lintProgramLexicalPathID(filePath, s.server.fs)
	for configPath := range s.observedRootConfigs {
		if lintProgramLexicalPathID(configPath, s.server.fs) == targetID {
			return true
		}
	}
	return false
}

func (s *lintProgramStore) hasProgramOwner(target lintProgramKey) bool {
	for _, key := range s.documentPrograms {
		if key == target {
			return true
		}
	}
	return false
}

func (s *lintProgramStore) hasTrackedProgram(uri lsproto.DocumentUri) bool {
	key, owned := s.documentPrograms[uri]
	if !owned {
		return false
	}
	if _, resident := s.programs[key]; resident {
		return true
	}
	_, evicted := s.evictedPrograms[key]
	return evicted
}

func (s *lintProgramStore) ownersForKeys(keys map[lintProgramKey]struct{}) []lsproto.DocumentUri {
	if len(keys) == 0 {
		return nil
	}
	var documents []lsproto.DocumentUri
	for uri, key := range s.documentPrograms {
		if _, affected := keys[key]; affected {
			documents = append(documents, uri)
		}
	}
	return documents
}

type eventPathIdentity struct {
	fs                vfs.FS
	fileName          string
	lexicalID         tspath.PathKey
	canonicalResolved bool
	identity          config.PathIdentity
	canonicalPath     string
	physicalID        tspath.PathKey
}

func newEventPathIdentity(fileName string, fs vfs.FS) *eventPathIdentity {
	fileName = tspath.NormalizePath(fileName)
	return &eventPathIdentity{
		fs:        fs,
		fileName:  fileName,
		lexicalID: lintProgramLexicalPathID(fileName, fs),
	}
}

func (id *eventPathIdentity) resolveCanonical() {
	if id.canonicalResolved {
		return
	}
	id.canonicalResolved = true
	id.canonicalPath = id.fileName
	id.identity = config.PathIdentity{
		Path:                id.fileName,
		CanonicalPath:       id.fileName,
		CanonicalParentPath: tspath.GetDirectoryPath(id.fileName),
	}
	if id.fs != nil {
		// An unsaved dependency can live beneath a directory alias even when
		// its missing suffix cannot be resolved by disk Realpath.
		id.identity = config.FreezeFileIdentity(id.fileName, id.fs)
		id.canonicalPath = tspath.NormalizePath(id.identity.CanonicalPath)
	}
	id.physicalID = lintProgramLexicalPathID(id.canonicalPath, id.fs)
}

func (id *eventPathIdentity) resolvedPathIdentity() *config.PathIdentity {
	if !id.canonicalResolved {
		return nil
	}
	identity := id.identity
	return &identity
}

func (id *eventPathIdentity) canonical() string {
	id.resolveCanonical()
	return id.canonicalPath
}

func (id *eventPathIdentity) physical() tspath.PathKey {
	id.resolveCanonical()
	return id.physicalID
}

func newProjectRootIdentity(cwd string, lookupFS vfs.FS, baseFS vfs.FS) projectRootIdentity {
	if lookupFS == nil {
		lookupFS = baseFS
	}
	cwdIdentity := config.FreezeFileIdentity(cwd, lookupFS)
	return projectRootIdentity{
		lexical:         cwdIdentity.Path,
		canonical:       cwdIdentity.CanonicalPath,
		lexicalKey:      lintProgramLexicalPathID(cwdIdentity.Path, baseFS),
		canonicalKey:    lintProgramLexicalPathID(cwdIdentity.CanonicalPath, baseFS),
		caseSensitivity: hostfs.VFSCaseSensitivity(baseFS),
	}
}

func (r projectRootIdentity) projectPath(path string) (string, tspath.PathKey, bool) {
	if path == "" || r.lexical == "" || r.canonical == "" || r.lexicalKey == r.canonicalKey {
		return "", "", false
	}
	rel, within := config.RelativePathWithinConfigRoot(path, r.canonical, r.caseSensitivity.IsCaseSensitive())
	if !within {
		return "", "", false
	}
	projected := r.lexical
	if rel != "" {
		projected = tspath.NormalizePath(tspath.CombinePaths(r.lexical, rel))
	}
	return projected, hostfs.PathKey(projected, "", r.caseSensitivity), true
}

func (r projectRootIdentity) matchesProjectedKey(id *eventPathIdentity, match func(tspath.PathKey) bool) bool {
	if _, key, ok := r.projectPath(id.fileName); ok && key != id.lexicalID && match(key) {
		return true
	}
	if canonical := id.canonical(); canonical != id.fileName {
		if _, key, ok := r.projectPath(canonical); ok && key != id.lexicalID && match(key) {
			return true
		}
	}
	return false
}

func matchesProjectRoots(
	root projectRootIdentity,
	commandLines []projectCommandLine,
	id *eventPathIdentity,
	match func(tspath.PathKey) bool,
) bool {
	if match(id.lexicalID) {
		return true
	}
	if _, key, ok := root.projectPath(id.fileName); ok && key != id.lexicalID && match(key) {
		return true
	}
	if physical := id.physical(); physical != id.lexicalID && match(physical) {
		return true
	}
	if canonical := id.canonical(); canonical != id.fileName {
		if _, key, ok := root.projectPath(canonical); ok && key != id.lexicalID && match(key) {
			return true
		}
	}
	for i := 1; i < len(commandLines); i++ {
		if commandLines[i].root.matchesProjectedKey(id, match) {
			return true
		}
	}
	return false
}

func (r projectRootIdentity) isUnaliasedPath(lexical string, canonical string, fs vfs.FS) bool {
	if lintProgramLexicalPathID(lexical, fs) == lintProgramLexicalPathID(canonical, fs) {
		return true
	}
	if r.lexical == "" || r.canonical == "" || r.lexicalKey == r.canonicalKey {
		return false
	}
	cs := hostfs.VFSCaseSensitivity(fs)
	caseSensitive := cs.IsCaseSensitive()
	lexRel, lexWithin := config.RelativePathWithinConfigRoot(lexical, r.lexical, caseSensitive)
	physRel, physWithin := config.RelativePathWithinConfigRoot(canonical, r.canonical, caseSensitive)
	return lexWithin && physWithin && tspath.ComparePaths(lexRel, physRel, cs) == 0
}

func commandLinePossiblyMatchesFileName(
	commandLine *tsoptions.ParsedCommandLine,
	fileName string,
) bool {
	if commandLine == nil {
		return false
	}
	if rooted, ok := lspTryRootedFilePath(fileName); ok && commandLine.PossiblyMatchesFileName(rooted) {
		return true
	}
	if normalized := hostfs.NormalizeAbsoluteDrive(fileName); normalized != fileName {
		if rooted, ok := lspTryRootedFilePath(normalized); ok && commandLine.PossiblyMatchesFileName(rooted) {
			return true
		}
	}
	return false
}

func commandLineMatchesEventPath(
	commandLine *tsoptions.ParsedCommandLine,
	root projectRootIdentity,
	id *eventPathIdentity,
) bool {
	if commandLine == nil {
		return false
	}
	if commandLinePossiblyMatchesFileName(commandLine, id.fileName) {
		return true
	}
	if projected, _, ok := root.projectPath(id.fileName); ok && projected != id.fileName && commandLinePossiblyMatchesFileName(commandLine, projected) {
		return true
	}
	if canonical := id.canonical(); canonical != id.fileName {
		if commandLinePossiblyMatchesFileName(commandLine, canonical) {
			return true
		}
		if projected, _, ok := root.projectPath(canonical); ok && projected != id.fileName && projected != canonical && commandLinePossiblyMatchesFileName(commandLine, projected) {
			return true
		}
	}
	return false
}

func matchesCommandLines(commandLines []projectCommandLine, id *eventPathIdentity) bool {
	for _, entry := range commandLines {
		if commandLineMatchesEventPath(entry.commandLine, entry.root, id) {
			return true
		}
	}
	return false
}

func (s *lintProgramState) recordProjectReferences(lookupFS vfs.FS, baseFS vfs.FS) {
	if s.program == nil {
		s.commandLines = nil
		return
	}
	commandLines := make([]projectCommandLine, 0, 1)
	if cl := s.program.CommandLine(); cl != nil {
		commandLines = append(commandLines, projectCommandLine{commandLine: cl, root: s.root})
	}
	s.program.RangeResolvedProjectReference(func(_ tspath.PathKey, parsed, _ *tsoptions.ParsedCommandLine, _ int) bool {
		if parsed == nil {
			return true
		}
		refDir := parsed.BaseDirectory().AsString()
		if refDir == "" {
			if cfg := parsed.ConfigFileName().AsString(); cfg != "" {
				refDir = tspath.GetDirectoryPath(cfg)
			}
		}
		var refRoot projectRootIdentity
		if refDir != "" {
			refRoot = newProjectRootIdentity(refDir, lookupFS, baseFS)
		}
		commandLines = append(commandLines, projectCommandLine{commandLine: parsed, root: refRoot})
		return true
	})
	s.commandLines = commandLines
}

type contentUpdateOptions struct {
	invalidatePossibleNewSource bool
	includeUnchangedOwners      bool
	preserveContainedMetadata   bool
	ownerURI                    lsproto.DocumentUri
	fs                          vfs.FS
}

func (s *lintProgramStore) applyContentUpdate(
	fileName string,
	content string,
	opts contentUpdateOptions,
) ([]lsproto.DocumentUri, *config.PathIdentity) {
	fileName = tspath.NormalizePath(fileName)
	fsys := opts.fs
	if fsys == nil {
		fsys = s.server.fs
	}
	id := newEventPathIdentity(fileName, fsys)
	// Allocate only while building a cold source index or resolving config
	// directories. Warm lookups keep the Program's normal filesystem; cold
	// lookups share disk queries for this event.
	var disk vfs.FS
	if opts.fs != nil {
		disk = opts.fs
	}
	getDisk := func() vfs.FS {
		if disk == nil && s.server.fs != nil {
			disk = cachedvfs.From(s.server.fs)
		}
		return disk
	}
	if opts.invalidatePossibleNewSource {
		for configFileName, metadata := range s.projectMetadata {
			if metadata == nil {
				continue
			}
			if opts.preserveContainedMetadata && metadata.Contains(id.fileName, id.canonical()) {
				continue
			}
			if commandLinePossiblyMatchesFileName(metadata.commandLine, id.fileName) {
				delete(s.projectMetadata, configFileName)
				continue
			}
			root := newProjectRootIdentity(tspath.GetDirectoryPath(metadata.configPath), getDisk(), s.server.fs)
			if commandLineMatchesEventPath(metadata.commandLine, root, id) {
				delete(s.projectMetadata, configFileName)
			}
		}
	}
	changed := make(map[lintProgramKey]struct{})
	if opts.ownerURI != "" {
		if ownerKey, owned := s.documentPrograms[opts.ownerURI]; owned {
			changed[ownerKey] = struct{}{}
		}
	}
	for configFileName, state := range s.programs {
		evictProgram := func(retainEvicted bool) {
			delete(s.programs, configFileName)
			if state.metadata != nil {
				s.deleteProjectMetadata(state.metadata.configPath)
			}
			if retainEvicted && s.hasProgramOwner(configFileName) {
				s.evictedPrograms[configFileName] = newEvictedProgramDeps(state, s.server.fs)
			}
			changed[configFileName] = struct{}{}
		}
		previousIdentity, identityKnown :=
			state.selectedSourceIdentities[id.lexicalID]
		if identityKnown && previousIdentity != id.physical() {
			evictProgram(false)
			continue
		}
		if len(state.aliasedPhysicalKeys) > 0 {
			if _, aliasedPhysical := state.aliasedPhysicalKeys[id.physical()]; aliasedPhysical {
				evictProgram(true)
				continue
			}
		}
		sourceFile := s.sourceFileForContentUpdate(state, id)
		if sourceFile != nil {
			if !identityKnown && !state.sourceIdentityMatchesUnaliased(sourceFile, id, fsys) {
				evictProgram(!opts.invalidatePossibleNewSource)
				continue
			}
			if s.markStateSourceContent(state, sourceFile, content) || opts.includeUnchangedOwners {
				changed[configFileName] = struct{}{}
			}
			continue
		}
		if state.seenFileMatches(id) ||
			(opts.invalidatePossibleNewSource &&
				(matchesCommandLines(state.commandLines, id) ||
					state.failedLookupMatches(id))) {
			evictProgram(false)
		}
	}
	for configKey, deps := range s.evictedPrograms {
		if deps.matchesSourcePath(id) ||
			(opts.invalidatePossibleNewSource &&
				(matchesCommandLines(deps.commandLines, id) || deps.matchesFailedLookup(id))) {
			changed[configKey] = struct{}{}
		}
	}
	// Report ownership affected by this update without making the Program store
	// responsible for diagnostic scheduling or publication. Unowned documents
	// have no resident graph with which to establish dependency membership.
	return s.ownersForKeys(changed), id.resolvedPathIdentity()
}

func (s *lintProgramStore) markContent(
	fileName string,
	content string,
	invalidatePossibleNewSource bool,
) []lsproto.DocumentUri {
	affected, _ := s.markContentWithIdentity(fileName, content, invalidatePossibleNewSource)
	return affected
}

func (s *lintProgramStore) markContentWithIdentity(
	fileName string,
	content string,
	invalidatePossibleNewSource bool,
) ([]lsproto.DocumentUri, *config.PathIdentity) {
	fileName = tspath.NormalizePath(fileName)
	if !config.IsSupportedLintFile(fileName) || s.isObservedRootConfig(fileName) {
		s.Invalidate()
		return nil, nil
	}
	return s.applyContentUpdate(fileName, content, contentUpdateOptions{
		invalidatePossibleNewSource: invalidatePossibleNewSource,
		preserveContainedMetadata:   invalidatePossibleNewSource,
	})
}

func (s *lintProgramStore) markSavedContent(
	fileName string,
	uri lsproto.DocumentUri,
	content string,
	fsys vfs.FS,
) []lsproto.DocumentUri {
	affected, _ := s.applyContentUpdate(fileName, content, contentUpdateOptions{
		includeUnchangedOwners: true,
		ownerURI:               uri,
		fs:                     fsys,
	})
	return affected
}

// sourceFileForContentUpdate resolves a document content event against one
// resident Program in O(1) without falling back to a full-Program canonical
// source scan across unrelated Programs. Any symlink-aliased or duplicate-
// physical source in state is already recorded in state.aliasedPhysicalKeys
// (checked before this helper), so unaliased sources are reachable via their
// exact lexical, case-folded, root-projected, or canonical candidate paths.
func (s *lintProgramStore) sourceFileForContentUpdate(
	state *lintProgramState,
	id *eventPathIdentity,
) *ast.SourceFile {
	if sourceFile := state.sources.SourceFileForCandidate(id.fileName, ""); sourceFile != nil {
		return sourceFile
	}
	if rooted, ok := tspath.TryRootedFilePathFromAbsolute(id.fileName); ok && state.program.GetSourceFile(rooted) != nil {
		if sourceFile := state.sources.SourceFileForCandidate(id.fileName, id.canonical()); sourceFile != nil {
			return sourceFile
		}
	}
	if projected, _, ok := state.root.projectPath(id.fileName); ok && projected != id.fileName {
		if sourceFile := state.sources.SourceFileForCandidate(projected, ""); sourceFile != nil {
			return sourceFile
		}
		if rooted, ok := tspath.TryRootedFilePathFromAbsolute(projected); ok && state.program.GetSourceFile(rooted) != nil {
			if sourceFile := state.sources.SourceFileForCandidate(projected, id.canonical()); sourceFile != nil {
				return sourceFile
			}
		}
	}
	if canonical := id.canonical(); canonical != id.fileName {
		if sourceFile := state.sources.SourceFileForCandidate(canonical, canonical); sourceFile != nil {
			return sourceFile
		}
		if projected, _, ok := state.root.projectPath(canonical); ok && projected != id.fileName && projected != canonical {
			if sourceFile := state.sources.SourceFileForCandidate(projected, canonical); sourceFile != nil {
				return sourceFile
			}
		}
	}
	return nil
}

func (s *lintProgramStore) markStateSourceContent(
	state *lintProgramState,
	sourceFile *ast.SourceFile,
	content string,
) bool {
	if sourceFile == nil {
		return false
	}
	if sourceFile.Text() == content {
		_, wasDirty := state.dirtyFiles[sourceFile.PathKey()]
		delete(state.dirtyFiles, sourceFile.PathKey())
		return wasDirty
	} else {
		state.dirtyFiles[sourceFile.PathKey()] = struct{}{}
		return true
	}
}

func (s *lintProgramState) recordLookups(
	lookups lintProgramLookups,
	lookupFS vfs.FS,
	baseFS vfs.FS,
) {
	if lookupFS == nil {
		lookupFS = baseFS
	}
	cs := hostfs.VFSCaseSensitivity(baseFS)
	currentDirectory := s.program.GetCurrentDirectory().AsString()
	for _, fileName := range lookups.failedLookups {
		if fileName == "" {
			continue
		}
		s.failedLookups[hostfs.PathKey(fileName, currentDirectory, cs)] = struct{}{}
		resolved := tspath.NormalizePath(fileName)
		if currentDirectory != "" && !tspath.IsRootedDiskPath(resolved) && !tspath.IsDynamicFileName(resolved) {
			resolved = tspath.ResolvePath(currentDirectory, resolved)
		}
		if tspath.IsRootedDiskPath(resolved) {
			canonical := tspath.NormalizePath(config.FreezeFileIdentity(resolved, lookupFS).CanonicalPath)
			if canonical != "" && canonical != resolved {
				s.failedLookups[hostfs.PathKey(canonical, currentDirectory, cs)] = struct{}{}
			}
		}
	}
	for _, fileName := range lookups.seenFiles {
		if fileName == "" || tspath.GetBaseFileName(fileName) == lintProgramDirectoryWatchName {
			continue
		}
		s.seenFiles[hostfs.PathKey(fileName, currentDirectory, cs)] = struct{}{}
	}
}

func failedLookupPathSetMatches(failedLookups map[tspath.PathKey]struct{}, path tspath.PathKey) bool {
	if _, ok := failedLookups[path]; ok {
		return true
	}
	for directory := path.Parent(); directory != ""; {
		if _, ok := failedLookups[directory]; ok {
			return true
		}
		parent := directory.Parent()
		if parent == directory {
			break
		}
		directory = parent
	}
	return false
}

func (s *lintProgramState) failedLookupMatches(id *eventPathIdentity) bool {
	if len(s.failedLookups) == 0 {
		return false
	}
	return matchesProjectRoots(s.root, s.commandLines, id, func(path tspath.PathKey) bool {
		return failedLookupPathSetMatches(s.failedLookups, path)
	})
}

func (s *lintProgramState) seenFileMatches(id *eventPathIdentity) bool {
	if len(s.seenFiles) == 0 {
		return false
	}
	return matchesProjectRoots(s.root, s.commandLines, id, func(key tspath.PathKey) bool {
		_, ok := s.seenFiles[key]
		return ok
	})
}

type canonicalDirEntries struct {
	valid    bool
	files    map[string]struct{}
	symlinks map[string]struct{}
}

func canonicalDirectoryForAliasScan(dir string, fsys vfs.FS) string {
	dir = tspath.NormalizePath(dir)
	if dir == "" || fsys == nil || !tspath.IsRootedDiskPath(dir) {
		return dir
	}
	if realDir := hostfs.VFSRealpath(fsys, dir); realDir != "" {
		return tspath.NormalizePath(realDir)
	}
	return tspath.NormalizePath(config.FreezeFileIdentity(dir, fsys).CanonicalPath)
}

// canonicalSourcePathResolver caches canonical directory paths and directory
// symlink listings across a program's source files so resolving each file's
// canonical disk path avoids redundant per-file VFS realpath calls.
type canonicalSourcePathResolver struct {
	lookupFS              vfs.FS
	caseSensitivity       tspath.CaseSensitivity
	caseSensitive         bool
	canonicalDirs         map[string]string
	dirEntriesByCanonical map[string]canonicalDirEntries
}

func newCanonicalSourcePathResolver(lookupFS vfs.FS, baseFS vfs.FS) canonicalSourcePathResolver {
	if lookupFS == nil {
		lookupFS = baseFS
	}
	cs := hostfs.VFSCaseSensitivity(baseFS)
	return canonicalSourcePathResolver{
		lookupFS:              lookupFS,
		caseSensitivity:       cs,
		caseSensitive:         cs.IsCaseSensitive(),
		canonicalDirs:         make(map[string]string),
		dirEntriesByCanonical: make(map[string]canonicalDirEntries),
	}
}

func (r *canonicalSourcePathResolver) entryKey(name string) string {
	if r.caseSensitive {
		return name
	}
	return r.caseSensitivity.Canonicalize(name)
}

func (r *canonicalSourcePathResolver) loadDirEntries(canonicalDir string) canonicalDirEntries {
	if info, ok := r.dirEntriesByCanonical[canonicalDir]; ok {
		return info
	}
	var info canonicalDirEntries
	if r.lookupFS != nil {
		if rootedDir, ok := tspath.TryRootedPathFromAbsolute(canonicalDir); ok {
			entries := r.lookupFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromPath(rootedDir))
			if entries.Symlinks != nil && len(entries.Files) > 0 {
				info.valid = true
				info.files = make(map[string]struct{}, len(entries.Files))
				for _, name := range entries.Files {
					info.files[r.entryKey(name)] = struct{}{}
				}
				if len(entries.Symlinks) > 0 {
					info.symlinks = make(map[string]struct{}, len(entries.Symlinks))
					for name := range entries.Symlinks {
						info.symlinks[r.entryKey(name)] = struct{}{}
					}
				}
			}
		}
	}
	r.dirEntriesByCanonical[canonicalDir] = info
	return info
}

func (r *canonicalSourcePathResolver) resolveCanonicalPath(lexical string) string {
	dir := tspath.GetDirectoryPath(lexical)
	base := tspath.GetBaseFileName(lexical)
	canonicalDir, ok := r.canonicalDirs[dir]
	if !ok {
		canonicalDir = canonicalDirectoryForAliasScan(dir, r.lookupFS)
		r.canonicalDirs[dir] = canonicalDir
	}
	candidate := tspath.CombinePaths(canonicalDir, base)
	entries := r.loadDirEntries(canonicalDir)
	if entries.valid {
		baseKey := r.entryKey(base)
		_, isListed := entries.files[baseKey]
		_, isSymlink := entries.symlinks[baseKey]
		if isListed && !isSymlink {
			return candidate
		}
	}
	if realPath := hostfs.VFSRealpath(r.lookupFS, candidate); realPath != "" {
		return tspath.NormalizePath(realPath)
	}
	return candidate
}

func (r *canonicalSourcePathResolver) forEachDiskSource(
	program *compiler.Program,
	skip *ast.SourceFile,
	visit func(sf *ast.SourceFile, lexical string) bool,
) bool {
	for _, sf := range program.GetSourceFiles() {
		if sf == nil || sf == skip {
			continue
		}
		lexical := tspath.NormalizePath(sf.FileName().AsString())
		if bundled.IsBundled(lexical) || !tspath.IsRootedDiskPath(lexical) {
			continue
		}
		if !visit(sf, lexical) {
			return false
		}
	}
	return true
}

func (s *lintProgramState) recordAliasedSources(lookupFS vfs.FS, baseFS vfs.FS) {
	if s.program == nil {
		return
	}
	resolver := newCanonicalSourcePathResolver(lookupFS, baseFS)
	seenPhysical := make(map[tspath.PathKey]struct{}, len(s.program.GetSourceFiles()))
	var aliased map[tspath.PathKey]tspath.PathKey
	var aliasedPhysical map[tspath.PathKey]struct{}
	addAliasedPhysical := func(key tspath.PathKey) {
		if aliasedPhysical == nil {
			aliasedPhysical = make(map[tspath.PathKey]struct{})
		}
		aliasedPhysical[key] = struct{}{}
	}
	resolver.forEachDiskSource(s.program, nil, func(sf *ast.SourceFile, lexical string) bool {
		var canonical string
		if s.overlayFS != nil {
			pathID := lspLexicalPathID(lexical, resolver.caseSensitive)
			if pathID == s.overlayFS.lexicalPathID || pathID == s.overlayFS.canonicalPathID {
				canonical = s.overlayFS.canonicalPath
			}
		}
		if canonical == "" {
			canonical = resolver.resolveCanonicalPath(lexical)
		}
		canonicalKey := lintProgramLexicalPathID(canonical, baseFS)
		if _, duplicate := seenPhysical[canonicalKey]; duplicate {
			addAliasedPhysical(canonicalKey)
		} else {
			seenPhysical[canonicalKey] = struct{}{}
		}
		if !s.root.isUnaliasedPath(lexical, canonical, baseFS) {
			if aliased == nil {
				aliased = make(map[tspath.PathKey]tspath.PathKey)
			}
			aliased[sf.PathKey()] = canonicalKey
			aliased[lintProgramLexicalPathID(lexical, baseFS)] = canonicalKey
			addAliasedPhysical(canonicalKey)
		}
		return true
	})
	s.aliasedSourceKeys = aliased
	s.aliasedPhysicalKeys = aliasedPhysical
}

func (s *lintProgramState) sourceIdentityMatchesUnaliased(
	sourceFile *ast.SourceFile,
	id *eventPathIdentity,
	fs vfs.FS,
) bool {
	if _, aliasedPhys := s.aliasedPhysicalKeys[id.physical()]; aliasedPhys {
		return false
	}
	if _, wasAliased := s.aliasedSourceKeys[sourceFile.PathKey()]; wasAliased {
		return false
	}
	sourceLexical := lintProgramLexicalPathID(sourceFile.FileName().AsString(), fs)
	if sourceLexical != id.lexicalID {
		return false
	}
	if _, wasAliased := s.aliasedSourceKeys[sourceLexical]; wasAliased {
		return false
	}
	return s.root.isUnaliasedPath(id.fileName, id.canonical(), fs)
}

func newEvictedProgramDeps(state *lintProgramState, fs vfs.FS) *evictedProgramDeps {
	deps := &evictedProgramDeps{
		root:          state.root,
		commandLines:  state.commandLines,
		sourcePaths:   make(map[tspath.PathKey]struct{}),
		failedLookups: maps.Clone(state.failedLookups),
	}
	addKey := func(key tspath.PathKey) {
		if key != "" {
			deps.sourcePaths[key] = struct{}{}
		}
	}
	for lexKey, physKey := range state.selectedSourceIdentities {
		addKey(lexKey)
		addKey(physKey)
	}
	for lexKey, physKey := range state.aliasedSourceKeys {
		addKey(lexKey)
		addKey(physKey)
	}
	for physKey := range state.aliasedPhysicalKeys {
		addKey(physKey)
	}
	for seenKey := range state.seenFiles {
		addKey(seenKey)
	}
	if state.program != nil {
		for _, sf := range state.program.GetSourceFiles() {
			addKey(sf.PathKey())
			addKey(lintProgramLexicalPathID(sf.FileName().AsString(), fs))
		}
	}
	return deps
}

func (d *evictedProgramDeps) matchesSourcePath(id *eventPathIdentity) bool {
	if d == nil || len(d.sourcePaths) == 0 {
		return false
	}
	return matchesProjectRoots(d.root, d.commandLines, id, func(key tspath.PathKey) bool {
		_, ok := d.sourcePaths[key]
		return ok
	})
}

func (d *evictedProgramDeps) matchesFailedLookup(id *eventPathIdentity) bool {
	if d == nil || len(d.failedLookups) == 0 {
		return false
	}
	return matchesProjectRoots(d.root, d.commandLines, id, func(path tspath.PathKey) bool {
		return failedLookupPathSetMatches(d.failedLookups, path)
	})
}

func (s *lintProgramState) rememberSelectedTarget(
	target target.File,
	fs vfs.FS,
) {
	canonicalPath := target.CanonicalPath
	if canonicalPath == "" {
		canonicalPath = target.Path
	}
	s.selectedSourceIdentities[lintProgramLexicalPathID(target.Path, fs)] =
		hostfs.PathKey(canonicalPath, "", hostfs.VFSCaseSensitivity(fs))
}

func lintProgramLexicalPathID(fileName string, fs vfs.FS) tspath.PathKey {
	return hostfs.PathKey(fileName, "", hostfs.VFSCaseSensitivity(fs))
}

func sortedLintProgramPaths(values map[tspath.PathKey]struct{}) []tspath.PathKey {
	return slices.Sorted(maps.Keys(values))
}
