package lsp

import (
	"cmp"
	"context"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/budget"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/extendedconfig"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/programresolver"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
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

	// defaultMaxProjectMetadata bounds retained rejected-candidate and
	// project-reference metadata entries while at least one tab stays open so
	// repeated project discovery across monorepo packages cannot grow
	// projectMetadata unboundedly.
	defaultMaxProjectMetadata = 128
)

var (
	lspHostMemoryLimit       = sysmem.EffectiveMemoryLimit
	programEvictionGCRunning atomic.Bool
)

func computeLSPResidentMemoryBudget(limit sysmem.MemoryLimit) int {
	memBytes := budget.EffectiveMemoryBytes(limit)
	switch {
	case memBytes <= budget.ConstrainedMemoryBytes:
		return constrainedLSPMemoryBudget
	case memBytes <= budget.DefaultMemoryBytes:
		return defaultLSPMemoryBudget
	case memBytes <= 16*lspMemoryGiB:
		span := standardLSPMemoryBudget - defaultLSPMemoryBudget
		return defaultLSPMemoryBudget + int((memBytes-budget.DefaultMemoryBytes)*uint64(span)/(16*lspMemoryGiB-budget.DefaultMemoryBytes))
	case memBytes < 48*lspMemoryGiB:
		span := maxLSPMemoryBudget - standardLSPMemoryBudget
		return standardLSPMemoryBudget + int((memBytes-16*lspMemoryGiB)*uint64(span)/(32*lspMemoryGiB))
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
	return lspProgramBaseWeight + lintprogram.WeightedSourceFileUnits(lintprogram.NewFromCompiler(p))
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

type cachedProjectMetadata struct {
	metadata *lintProjectMetadata
	lastUsed uint64
}

// lintProgramStore owns the configured Programs selected by open documents.
// Explicit and discovered projects share the same editor construction semantics.
type lintProgramStore struct {
	server              *Server
	generation          uint64
	accessSeq           uint64
	maxPrograms         int
	maxProjectMetadata  int
	memoryBudget        int
	documentPrograms    map[lsproto.DocumentUri]lintProgramKey
	parseCache          *projectfs.ParseCache
	coverage            *lintProgramCoverage
	programs            map[lintProgramKey]*lintProgramState
	detachedBorrowed    map[*lintProgramState]struct{}
	evictedPrograms     map[lintProgramKey]*evictedProgramDeps
	projectMetadata     map[string]cachedProjectMetadata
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

type pendingBorrowedUpdate struct {
	id                          *eventPathIdentity
	invalidatePossibleNewSource bool
}

type lintProgramState struct {
	program       *compiler.Program
	tracker       *lintTrackingFS
	sources       *projectfs.ProgramSourceLookup
	overlayFS     *frozenLintTargetOverlayFS
	dirtyFiles    map[tspath.PathKey]struct{}
	bomDirtyFiles map[tspath.PathKey]struct{}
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
	// Non-evicting content updates observed while borrowers > 0. Re-checked in
	// finalize() once the last borrower drains state.tracker into seenFiles /
	// failedLookups so late reads of updated external files never leave stale
	// CachedByFS / Cached / CachedByUniverse entries on cacheForCompiler(program).
	pendingBorrowedUpdates map[tspath.PathKey]pendingBorrowedUpdate
	ownerDocGenerations    map[lsproto.DocumentUri]uint64
	metadata               *lintProjectMetadata
}

// evictedProgramDeps retains lightweight config/path dependency metadata for
// open tabs whose resident Program was evicted by the residency cap. It holds
// no *compiler.Program, checker, overlay, source AST, or VFS refs.
type evictedProgramDeps struct {
	root                projectRootIdentity
	commandLines        []projectCommandLine
	sourcePaths         map[tspath.PathKey]struct{}
	failedLookups       map[tspath.PathKey]struct{}
	ownerDocGenerations map[lsproto.DocumentUri]uint64
}

type lintProgramRequest struct {
	store             *lintProgramStore
	storeGeneration   uint64
	docGeneration     uint64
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
	extendedConfigs   extendedconfig.ExtendedConfigCache
}

func newLintProgramStore(server *Server) *lintProgramStore {
	return &lintProgramStore{
		server:              server,
		maxPrograms:         defaultMaxResidentPrograms,
		maxProjectMetadata:  defaultMaxProjectMetadata,
		memoryBudget:        defaultLSPResidentMemoryBudget(),
		documentPrograms:    make(map[lsproto.DocumentUri]lintProgramKey),
		parseCache:          projectfs.NewParseCache(),
		coverage:            newLintProgramCoverage(server),
		programs:            make(map[lintProgramKey]*lintProgramState),
		detachedBorrowed:    make(map[*lintProgramState]struct{}),
		evictedPrograms:     make(map[lintProgramKey]*evictedProgramDeps),
		projectMetadata:     make(map[string]cachedProjectMetadata),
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
	var docGeneration uint64
	if s.server != nil {
		docGeneration = s.server.docGeneration[uri]
	}
	return &lintProgramRequest{
		store:             s,
		storeGeneration:   s.generation,
		docGeneration:     docGeneration,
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
	host := projectfs.WithASTCache(hostfs.CreateCompilerHost(tspath.GetDirectoryPath(metadata.configPath), fsys), r.store.parseCache)
	return projectfs.CreateProgramFromParsedConfigLenientWithFactories(
		false,
		commandLine,
		newLintProjectReferenceHost(host, r.projectMetadata),
		true,
		compiler.ProgramFactories{CreateModuleResolver: programresolver.NewProgramModuleResolver},
	)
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
	if aliasesConflict {
		r.store.invalidateExcluding(r.uri)
		r.freshOnly = true
	}
}

// discoveryFilesystem lazily creates the single-observation tracking view used
// only when project-service discovery runs. Explicit-tsconfig requests never
// pay for an unused cached overlay snapshot.
func (r *lintProgramRequest) discoveryFilesystem() *lintTrackingFS {
	r.prepareOverlay()
	if r.discoveryFS == nil {
		r.discoveryFS = newLintTrackingFS(r.freshFS())
	}
	return r.discoveryFS
}

// freshFS shares repeated disk and projected-overlay queries within one
// observation. A new view after watcher registration or an editor event keeps
// cached misses and symlink identities out of the next observation.
func (r *lintProgramRequest) freshFS() vfs.FS {
	r.prepareOverlay()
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
		if entry := r.store.projectMetadata[configFileName]; entry.metadata != nil {
			r.store.accessSeq++
			entry.lastUsed = r.store.accessSeq
			r.store.projectMetadata[configFileName] = entry
			r.projectMetadata[configFileName] = entry.metadata
			return entry.metadata, nil
		}
	}

	r.store.observedRootConfigs[configFileName] = struct{}{}
	metadata, retain, err := r.parseProjectMetadata(configFileName)
	if err != nil {
		return nil, err
	}
	r.projectMetadata[configFileName] = metadata
	if retain {
		r.store.accessSeq++
		r.store.projectMetadata[configFileName] = cachedProjectMetadata{
			metadata: metadata,
			lastUsed: r.store.accessSeq,
		}
	} else {
		r.transientMetadata[configFileName] = struct{}{}
	}
	return metadata, nil
}

func (r *lintProgramRequest) parseProjectMetadata(
	configFileName string,
) (*lintProjectMetadata, bool, error) {
	if r.freshOnly || !r.store.Usable() {
		metadata, err := parseStandaloneLintProjectWithCache(
			configFileName,
			r.freshFS(),
			r.store.server.fs,
			&r.extendedConfigs,
		)
		return metadata, false, err
	}

	for attempt := range 2 {
		tracker := newLintTrackingFS(r.freshFS())
		metadata, err := parseStandaloneLintProjectWithCache(
			configFileName,
			tracker,
			r.store.server.fs,
			&r.extendedConfigs,
		)
		if err != nil {
			r.extendedConfigs.Clear()
			return nil, false, err
		}
		lookups := tracker.drain()
		added, safe := r.store.ensureCoverageExcluding(
			r.ctx,
			lookups.seenFiles,
			tspath.GetDirectoryPath(configFileName),
			r.uri,
		)
		if err := r.ctx.Err(); err != nil {
			r.extendedConfigs.Clear()
			return nil, false, err
		}
		if !safe {
			r.extendedConfigs.Clear()
			r.freshOnly = true
			return metadata, false, nil
		}
		if added {
			// Drop any cached extended configs parsed during the uncovered
			// interval so the retry and later parses re-read fresh from disk.
			r.extendedConfigs.Clear()
			if attempt == 0 {
				continue
			}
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
	if state == nil || !r.matchesMetadata(state, metadata) || len(state.pendingBorrowedUpdates) != 0 {
		return r.rebuild(configFileName, metadata)
	}
	targetSource := state.sources.SourceFileForTarget(
		r.target.Path,
		r.target.CanonicalPath,
	)
	content, open := r.store.server.documents[r.uri]
	var hasBOM bool
	if open {
		var decodedText string
		decodedText, hasBOM = decodeEditorContent(content)
		r.store.markStateSourceContent(state, targetSource, decodedText, nil)
	}
	if state.borrowers != 0 {
		// Reuse an unchanged Program without replacing its frozen filesystem
		// while another document can still query it. A BOM-only flip on any
		// tracked source (or on the current target) still rebuilds so
		// BOM-sensitive rules and JS plugins observe the new BOM without
		// mutating the borrowed view.
		if len(state.dirtyFiles) == 0 &&
			len(state.bomDirtyFiles) == 0 &&
			(!open || !state.sourceBOMFlipped(targetSource, func() bool { return hasBOM })) {
			return r.result(configFileName, state)
		}
		return r.rebuild(configFileName, metadata)
	}
	// Cache filesystem queries only within this editor observation. The stable
	// host must see a fresh view on every request, including incremental updates.
	state.tracker.Inner = r.freshFS()
	clear(state.bomDirtyFiles)
	if len(state.dirtyFiles) == 0 {
		state.overlayFS = r.overlayFS
		state.sources.UpdateProgramForReusedGraph(state.program, r.overlayFS)
		return r.result(configFileName, state)
	}

	state.tracker.reset()
	program := state.program
	allGraphsReused := true
	declarationChanged := false
	for _, dirtyPath := range sortedLintProgramPaths(state.dirtyFiles) {
		oldSourceFile := program.GetSourceFileByPath(dirtyPath)
		if oldSourceFile == nil {
			return r.rebuild(configFileName, state.metadata)
		}
		updated, newSourceFile, graphReused, err :=
			program.UpdateProgram(r.ctx, dirtyPath, program.Host(), nil, programresolver.NewProgramModuleResolver)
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
		if oldSourceFile.IsDeclarationFile || (newSourceFile != nil && newSourceFile.IsDeclarationFile) {
			declarationChanged = true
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
		if declarationChanged {
			state.memoryWeight = lspProgramMemoryWeight(program)
		}
		state.sources.UpdateProgramForReusedGraph(program, r.overlayFS)
	} else {
		state.memoryWeight = lspProgramMemoryWeight(program)
		state.sources = projectfs.NewProgramSourceLookup(program, r.overlayFS)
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
	fs := r.freshFS()
	program, err := r.createProgram(metadata, fs)
	if err != nil {
		return nil, nil, err
	}
	return program, sourceFileForTarget(program, r.target, fs), nil
}

func (s *lintProgramStore) removeResidentProgram(key lintProgramKey) {
	if old := s.programs[key]; old != nil {
		if old.borrowers > 0 {
			if s.detachedBorrowed == nil {
				s.detachedBorrowed = make(map[*lintProgramState]struct{})
			}
			s.detachedBorrowed[old] = struct{}{}
		}
		delete(s.programs, key)
	}
}

func (s *lintProgramStore) preserveEvictedProgramDeps(key lintProgramKey, state *lintProgramState) lintProgramLookups {
	if state == nil {
		return lintProgramLookups{}
	}
	var lookups lintProgramLookups
	var lookupFS vfs.FS
	if state.tracker != nil {
		if state.tracker.FS != nil {
			lookupFS = state.tracker.Inner
		}
		if state.borrowers == 0 {
			lookups = state.tracker.drain()
			if state.program != nil && (len(lookups.seenFiles) > 0 || len(lookups.failedLookups) > 0) {
				state.recordLookups(lookups, lookupFS, s.server.fs)
			}
		} else {
			lookups = state.snapshotTrackerLookups()
		}
	}
	existing := s.evictedPrograms[key]
	if existing == nil {
		existing = newEvictedProgramDeps(state, s.server.fs)
		s.evictedPrograms[key] = existing
	} else {
		existing.mergeLookupsFrom(state)
	}
	s.mergeOwnerDocGenerations(&existing.ownerDocGenerations, state.ownerDocGenerations, key)
	if state.borrowers > 0 && (len(lookups.seenFiles) > 0 || len(lookups.failedLookups) > 0) {
		if existing.sourcePaths == nil {
			existing.sourcePaths = make(map[tspath.PathKey]struct{})
		}
		if existing.failedLookups == nil {
			existing.failedLookups = make(map[tspath.PathKey]struct{})
		}
		state.copyLookupsInto(lookups, lookupFS, s.server.fs, existing.sourcePaths, existing.failedLookups)
	}
	return lookups
}

func (s *lintProgramStore) invalidateStateOwnerDocGenerations(
	state *lintProgramState,
	excludeURI lsproto.DocumentUri,
) {
	if s == nil || s.server == nil || !s.server.initialized || state == nil || len(state.ownerDocGenerations) == 0 {
		return
	}
	server := s.server
	uris := slices.Sorted(maps.Keys(state.ownerDocGenerations))
	for _, uri := range uris {
		if uri == excludeURI {
			continue
		}
		if _, open := server.documents[uri]; !open {
			continue
		}
		if server.docGeneration[uri] != state.ownerDocGenerations[uri] {
			continue
		}
		server.invalidateMatchedPendingDocument(uri)
	}
}

func (r *lintProgramRequest) coverDetachedReplacedState(prev *lintProgramState, seenFiles []string) {
	if len(seenFiles) == 0 || !r.store.Usable() {
		return
	}
	if r.ctx.Err() != nil {
		r.store.invalidateStateOwnerDocGenerations(prev, r.uri)
		return
	}
	prevDir := ""
	if prev.program != nil {
		prevDir = prev.program.GetCurrentDirectory().AsString()
	}
	added, safe := r.store.ensureCoverageExcluding(r.ctx, seenFiles, prevDir, r.uri)
	if !safe || added {
		r.store.invalidateStateOwnerDocGenerations(prev, r.uri)
	}
}

func (r *lintProgramRequest) rebuild(
	configFileName string,
	metadata *lintProjectMetadata,
) (*compiler.Program, *ast.SourceFile, error) {
	key := r.key(configFileName)
	if prev := r.store.programs[key]; prev != nil && r.store.hasProgramOwner(key) {
		lookups := r.store.preserveEvictedProgramDeps(key, prev)
		if prev.borrowers > 0 && len(lookups.seenFiles) > 0 && r.store.Usable() {
			r.coverDetachedReplacedState(prev, lookups.seenFiles)
		}
	}
	r.store.removeResidentProgram(key)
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
		fs := r.freshFS()
		program, err := r.createProgram(metadata, fs)
		if err != nil {
			return nil, nil, err
		}
		return program, sourceFileForTarget(program, r.target, fs), nil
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
			sources:                  projectfs.NewProgramSourceLookup(program, r.overlayFS),
			overlayFS:                r.overlayFS,
			dirtyFiles:               make(map[tspath.PathKey]struct{}),
			bomDirtyFiles:            make(map[tspath.PathKey]struct{}),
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
		if prev := r.store.programs[key]; prev != nil && r.store.hasProgramOwner(key) {
			lookups := r.store.preserveEvictedProgramDeps(key, prev)
			if prev.borrowers > 0 && len(lookups.seenFiles) > 0 && r.store.Usable() {
				r.coverDetachedReplacedState(prev, lookups.seenFiles)
				if !r.store.Usable() {
					return program, sourceFile, nil
				}
			}
		}
		if evicted := r.store.evictedPrograms[key]; evicted != nil {
			if r.store.hasProgramOwner(key) {
				if len(evicted.sourcePaths) > 0 {
					maps.Copy(state.seenFiles, evicted.sourcePaths)
				}
				if len(evicted.failedLookups) > 0 {
					maps.Copy(state.failedLookups, evicted.failedLookups)
				}
				r.store.mergeOwnerDocGenerations(&state.ownerDocGenerations, evicted.ownerDocGenerations, key)
			}
			delete(r.store.evictedPrograms, key)
		}
		r.store.removeResidentProgram(key)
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
				if r.borrowedState.borrowers == 0 {
					delete(r.store.detachedBorrowed, r.borrowedState)
				}
			}
			state.borrowers++
			r.borrowedState = state
		}
		state.rememberSelectedTarget(r.target, r.store.server.fs)
		if state.ownerDocGenerations == nil {
			state.ownerDocGenerations = make(map[lsproto.DocumentUri]uint64)
		}
		state.ownerDocGenerations[r.uri] = r.docGeneration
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
	return s.ensureCoverageExcluding(ctx, files, directory, "")
}

func (s *lintProgramStore) ensureCoverageExcluding(
	ctx context.Context,
	files []string,
	directory string,
	excludeURI lsproto.DocumentUri,
) (added bool, safe bool) {
	added, safe, _ = s.coverage.ensure(ctx, files, directory)
	if !safe {
		if ctx.Err() == nil {
			s.coverage.disabled = true
		}
		s.invalidateExcluding(excludeURI)
	}
	return added, safe
}

func (r *lintProgramRequest) cover(state *lintProgramState) (added bool, safe bool) {
	return r.coverWithContextExcluding(r.ctx, state, r.uri)
}

func (r *lintProgramRequest) coverWithContext(ctx context.Context, state *lintProgramState) (added bool, safe bool) {
	return r.coverWithContextExcluding(ctx, state, "")
}

func (r *lintProgramRequest) coverWithContextExcluding(
	ctx context.Context,
	state *lintProgramState,
	excludeURI lsproto.DocumentUri,
) (added bool, safe bool) {
	lookups := state.tracker.drain()
	state.recordLookups(lookups, state.tracker.Inner, r.store.server.fs)
	return r.store.ensureCoverageExcluding(ctx, lookups.seenFiles, state.program.GetCurrentDirectory().AsString(), excludeURI)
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

func (s *Server) invalidateMatchedPendingDocument(uri lsproto.DocumentUri) {
	if s.docGeneration == nil {
		s.docGeneration = make(map[lsproto.DocumentUri]uint64)
	}
	s.docGeneration[uri]++
	delete(s.diagnostics, uri)
	delete(s.diagnosticInputs, uri)
	delete(s.codeActionSuppressed, uri)
	if result := s.pendingDiagnosticResult; result != nil && result.uri == uri {
		result.close()
		s.pendingDiagnosticResult = nil
	}
	s.queueDiagnostics(uri)
}

func (r *lintProgramRequest) requeueMatchedPendingOwners(
	updateOwner bool,
	open bool,
	replaced bool,
	includePeerBorrowers bool,
) {
	if r.store == nil || r.store.server == nil || !r.store.server.initialized {
		return
	}
	server := r.store.server
	invalidateIfCurrent := func(uri lsproto.DocumentUri, expectedGen uint64, checkGen bool) {
		if _, isOpen := server.documents[uri]; !isOpen {
			return
		}
		if checkGen && server.docGeneration[uri] != expectedGen {
			return
		}
		server.invalidateMatchedPendingDocument(uri)
	}
	if !includePeerBorrowers && r.usedState != nil && r.usedState.borrowers > 0 {
		if open && (updateOwner || r.store.documentPrograms[r.uri] == r.usedKey) {
			invalidateIfCurrent(r.uri, r.docGeneration, true)
		}
		return
	}
	var candidates []lsproto.DocumentUri
	seen := make(map[lsproto.DocumentUri]struct{})
	addCandidate := func(uri lsproto.DocumentUri) {
		if _, exists := seen[uri]; !exists {
			seen[uri] = struct{}{}
			candidates = append(candidates, uri)
		}
	}
	if r.usedState != nil {
		for uri := range r.usedState.ownerDocGenerations {
			addCandidate(uri)
		}
	}
	if !replaced {
		for _, owner := range r.store.ownersForKeys(map[lintProgramKey]struct{}{r.usedKey: {}}) {
			addCandidate(owner)
		}
	}
	if updateOwner && open {
		addCandidate(r.uri)
	}
	slices.Sort(candidates)
	for _, uri := range candidates {
		if r.usedState != nil {
			if expectedGen, tracked := r.usedState.ownerDocGenerations[uri]; tracked {
				invalidateIfCurrent(uri, expectedGen, true)
				continue
			}
		}
		if uri == r.uri {
			invalidateIfCurrent(uri, r.docGeneration, true)
			continue
		}
		invalidateIfCurrent(uri, 0, false)
	}
}

func (r *lintProgramRequest) evictMatchedPendingState(updateOwner bool, open bool) {
	if r.store.programs[r.usedKey] == r.usedState {
		delete(r.store.programs, r.usedKey)
		if r.usedState.metadata != nil {
			r.store.deleteProjectMetadata(r.usedState.metadata.configPath)
		}
	}
	r.requeueMatchedPendingOwners(updateOwner, open, false, false)
}

func (s *lintProgramStore) mergeOwnerDocGenerations(
	dst *map[lsproto.DocumentUri]uint64,
	src map[lsproto.DocumentUri]uint64,
	key lintProgramKey,
) {
	if s == nil || s.server == nil || len(src) == 0 {
		return
	}
	for uri, gen := range src {
		if _, open := s.server.documents[uri]; !open {
			continue
		}
		if s.documentPrograms[uri] != key {
			continue
		}
		if s.server.docGeneration[uri] != gen {
			continue
		}
		if *dst == nil {
			*dst = make(map[lsproto.DocumentUri]uint64, len(src))
		}
		if _, exists := (*dst)[uri]; !exists {
			(*dst)[uri] = gen
		}
	}
}

func (s *lintProgramStore) pruneOwnerDocGenerations(key lintProgramKey, state *lintProgramState) {
	if state == nil || state.borrowers != 0 || len(state.ownerDocGenerations) == 0 {
		return
	}
	for uri := range state.ownerDocGenerations {
		if _, open := s.server.documents[uri]; !open || s.documentPrograms[uri] != key {
			delete(state.ownerDocGenerations, uri)
		}
	}
}

func (r *lintProgramRequest) carryForwardReplacedStateLookups(updateOwner bool, open bool) {
	var lookups lintProgramLookups
	var lookupFS vfs.FS
	if r.usedState.tracker != nil {
		if r.usedState.tracker.FS != nil {
			lookupFS = r.usedState.tracker.Inner
		}
		if r.usedState.borrowers == 0 {
			lookups = r.usedState.tracker.drain()
			if r.usedState.program != nil {
				r.usedState.recordLookups(lookups, lookupFS, r.store.server.fs)
			}
		} else {
			lookups = r.usedState.snapshotTrackerLookups()
		}
	}
	current := r.store.programs[r.usedKey]
	evicted := r.store.evictedPrograms[r.usedKey]
	if current == nil && evicted == nil {
		if len(lookups.seenFiles) > 0 || (updateOwner && open) || r.store.hasProgramOwner(r.usedKey) {
			r.requeueMatchedPendingOwners(updateOwner, open, true, true)
		}
		return
	}
	if len(lookups.seenFiles) > 0 && r.store.Usable() {
		ctx := r.finalizeCtx()
		if ctx.Err() != nil {
			r.requeueMatchedPendingOwners(updateOwner, open, true, true)
		} else {
			currentDir := ""
			if r.usedState.program != nil {
				currentDir = r.usedState.program.GetCurrentDirectory().AsString()
			}
			added, safe := r.store.ensureCoverage(ctx, lookups.seenFiles, currentDir)
			if !safe || added {
				r.requeueMatchedPendingOwners(updateOwner, open, true, true)
				return
			}
		}
	}
	if current != nil {
		current.mergeLookupsFrom(r.usedState)
		r.store.mergeOwnerDocGenerations(&current.ownerDocGenerations, r.usedState.ownerDocGenerations, r.usedKey)
		if r.usedState.borrowers > 0 && (len(lookups.seenFiles) > 0 || len(lookups.failedLookups) > 0) {
			if current.seenFiles == nil {
				current.seenFiles = make(map[tspath.PathKey]struct{})
			}
			if current.failedLookups == nil {
				current.failedLookups = make(map[tspath.PathKey]struct{})
			}
			r.usedState.copyLookupsInto(lookups, lookupFS, r.store.server.fs, current.seenFiles, current.failedLookups)
		}
		return
	}
	evicted.mergeLookupsFrom(r.usedState)
	r.store.mergeOwnerDocGenerations(&evicted.ownerDocGenerations, r.usedState.ownerDocGenerations, r.usedKey)
	if r.usedState.borrowers > 0 && (len(lookups.seenFiles) > 0 || len(lookups.failedLookups) > 0) {
		if evicted.sourcePaths == nil {
			evicted.sourcePaths = make(map[tspath.PathKey]struct{})
		}
		if evicted.failedLookups == nil {
			evicted.failedLookups = make(map[tspath.PathKey]struct{})
		}
		r.usedState.copyLookupsInto(lookups, lookupFS, r.store.server.fs, evicted.sourcePaths, evicted.failedLookups)
	}
}

func (r *lintProgramRequest) finalize() {
	if r.borrowedState != nil {
		r.borrowedState.borrowers--
		if r.borrowedState.borrowers == 0 {
			delete(r.store.detachedBorrowed, r.borrowedState)
		}
		r.borrowedState = nil
	}
	defer r.store.prune()
	// A detached semantic borrower may finish after a configuration invalidation
	// or another owner selection. It can cover only its own resident state.
	if r.usedState != nil && r.store.programs[r.usedKey] != r.usedState {
		if r.storeGeneration != r.store.generation ||
			r.store.server == nil || r.store.server.shuttingDown.Load() {
			return
		}
		_, open := r.store.server.documents[r.uri]
		updateOwner := open && r.store.documentPrograms[r.uri] == r.previousOwner
		if len(r.usedState.pendingBorrowedUpdates) > 0 {
			var matched bool
			if r.usedState.borrowers == 0 {
				matched = r.usedState.consumePendingBorrowedUpdatesMatchIncludingTracker(r.store.server.fs)
			} else {
				matched = r.usedState.matchesPendingBorrowedUpdates(r.store.server.fs)
			}
			if matched {
				r.requeueMatchedPendingOwners(updateOwner, open, true, false)
				return
			}
		}
		r.carryForwardReplacedStateLookups(updateOwner, open)
		return
	}
	_, open := r.store.server.documents[r.uri]
	updateOwner := open && r.storeGeneration == r.store.generation && r.store.documentPrograms[r.uri] == r.previousOwner
	if updateOwner {
		delete(r.store.documentPrograms, r.uri)
		if r.previousOwner != "" && r.previousOwner != r.usedKey {
			if prevState := r.store.programs[r.previousOwner]; prevState != nil && prevState.borrowers == 0 {
				delete(prevState.ownerDocGenerations, r.uri)
			}
			if prevEvicted := r.store.evictedPrograms[r.previousOwner]; prevEvicted != nil {
				delete(prevEvicted.ownerDocGenerations, r.uri)
			}
		}
	}
	if !r.store.Usable() || (r.store.server != nil && r.store.server.shuttingDown.Load()) {
		return
	}
	ctx := r.finalizeCtx()
	if ctx.Err() != nil {
		if r.usedState != nil && len(r.usedState.pendingBorrowedUpdates) > 0 {
			if r.usedState.borrowers == 0 {
				if r.usedState.consumePendingBorrowedUpdatesMatchIncludingTracker(r.store.server.fs) {
					r.evictMatchedPendingState(updateOwner, open)
				}
			} else if r.usedState.matchesPendingBorrowedUpdates(r.store.server.fs) {
				r.requeueMatchedPendingOwners(updateOwner, open, false, false)
			}
		}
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
		owned := updateOwner || r.store.hasProgramOwner(r.usedKey)
		var added, safe bool
		if owned {
			added, safe = r.coverWithContext(ctx, r.usedState)
		} else {
			if len(r.usedState.pendingBorrowedUpdates) == 0 {
				return
			}
			if r.usedState.tracker != nil {
				lookups := r.usedState.tracker.drain()
				r.usedState.recordLookups(lookups, r.usedState.tracker.Inner, r.store.server.fs)
			}
			safe = true
		}
		matchedPending := r.usedState.consumePendingBorrowedUpdatesMatch()
		if !safe || added || matchedPending {
			if matchedPending {
				r.evictMatchedPendingState(updateOwner, open)
			} else if r.store.programs[r.usedKey] == r.usedState {
				delete(r.store.programs, r.usedKey)
			}
			return
		}
		if !owned {
			return
		}
	} else if len(r.usedState.pendingBorrowedUpdates) > 0 &&
		r.usedState.matchesPendingBorrowedUpdates(r.store.server.fs) {
		if _, open := r.store.server.documents[r.uri]; updateOwner && open && r.store.programs[r.usedKey] == r.usedState {
			r.store.documentPrograms[r.uri] = r.usedKey
		}
		r.requeueMatchedPendingOwners(updateOwner, open, false, false)
		return
	}
	if _, open := r.store.server.documents[r.uri]; updateOwner && open && r.store.programs[r.usedKey] == r.usedState {
		r.store.documentPrograms[r.uri] = r.usedKey
	}
	if r.store.programs[r.usedKey] == r.usedState {
		r.store.pruneOwnerDocGenerations(r.usedKey, r.usedState)
	}
}

func (s *Server) releaseDocumentProgram(uri lsproto.DocumentUri) {
	if s.lintPrograms != nil {
		if key, owned := s.lintPrograms.documentPrograms[uri]; owned {
			delete(s.lintPrograms.documentPrograms, uri)
			if state := s.lintPrograms.programs[key]; state != nil && state.borrowers == 0 {
				delete(state.ownerDocGenerations, uri)
			}
			if evicted := s.lintPrograms.evictedPrograms[key]; evicted != nil {
				delete(evicted.ownerDocGenerations, uri)
			}
		}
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
				s.preserveEvictedProgramDeps(key, state)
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
	} else if s.maxProjectMetadata > 0 && len(s.projectMetadata) > s.maxProjectMetadata {
		ordered := make([]string, 0, len(s.projectMetadata))
		for configPath := range s.projectMetadata {
			ordered = append(ordered, configPath)
		}
		slices.SortFunc(ordered, func(a, b string) int {
			if c := cmp.Compare(s.projectMetadata[b].lastUsed, s.projectMetadata[a].lastUsed); c != 0 {
				return c
			}
			return cmp.Compare(b, a)
		})
		for _, configPath := range ordered[s.maxProjectMetadata:] {
			delete(s.projectMetadata, configPath)
		}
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
	return s.markEditorContentWithIdentity(filePath, content, true)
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
	return s.markEditorContentWithIdentity(filePath, content, false)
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
	if key, owned := s.documentPrograms[uri]; owned {
		delete(s.documentPrograms, uri)
		if state := s.programs[key]; state != nil && state.borrowers == 0 {
			delete(state.ownerDocGenerations, uri)
		}
		if evicted := s.evictedPrograms[key]; evicted != nil {
			delete(evicted.ownerDocGenerations, uri)
		}
	}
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
	var bomResolved, diskHasBOM bool
	hasBOM := func() bool {
		if !bomResolved {
			bomResolved = true
			diskHasBOM = utils.SourceHasBOM(s.server.fs, filePath)
		}
		return diskHasBOM
	}
	return s.markDecodedContent(filePath, content, hasBOM, false)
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
			batchFS = projectfs.CachedFS(s.server.fs)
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
	return s.invalidateExcluding("")
}

func (s *lintProgramStore) invalidateExcluding(excludeURI lsproto.DocumentUri) bool {
	s.generation++
	evictedWeight := 0
	var pendingInvalidations map[lsproto.DocumentUri]struct{}
	var borrowedInputsToClear []lsproto.DocumentUri
	collectState := func(state *lintProgramState) {
		if state == nil || s.server == nil {
			return
		}
		if len(state.pendingBorrowedUpdates) > 0 {
			if !s.server.initialized {
				return
			}
			for uri, expectedGen := range state.ownerDocGenerations {
				if uri == excludeURI {
					continue
				}
				if _, open := s.server.documents[uri]; !open {
					continue
				}
				if s.server.docGeneration[uri] != expectedGen {
					continue
				}
				if pendingInvalidations == nil {
					pendingInvalidations = make(map[lsproto.DocumentUri]struct{})
				}
				pendingInvalidations[uri] = struct{}{}
			}
			return
		}
		if state.borrowers > 0 && len(s.server.diagnosticInputs) > 0 {
			for uri, expectedGen := range state.ownerDocGenerations {
				if uri == excludeURI {
					continue
				}
				if s.server.docGeneration[uri] == expectedGen {
					borrowedInputsToClear = append(borrowedInputsToClear, uri)
				}
			}
		}
	}
	for _, state := range s.programs {
		if state != nil {
			evictedWeight += state.programMemoryWeight()
		}
		collectState(state)
	}
	for state := range s.detachedBorrowed {
		collectState(state)
	}
	hadState := len(s.programs) != 0 ||
		len(s.evictedPrograms) != 0 ||
		len(s.projectMetadata) != 0 ||
		len(s.observedRootConfigs) != 0
	clear(s.programs)
	clear(s.detachedBorrowed)
	clear(s.evictedPrograms)
	clear(s.documentPrograms)
	s.parseCache.RetainOnlyKeepingBundled(nil)
	clear(s.projectMetadata)
	clear(s.observedRootConfigs)
	if len(pendingInvalidations) > 0 {
		for _, uri := range slices.Sorted(maps.Keys(pendingInvalidations)) {
			s.server.invalidateMatchedPendingDocument(uri)
		}
	}
	for _, uri := range borrowedInputsToClear {
		if _, alreadyInvalidated := pendingInvalidations[uri]; !alreadyInvalidated {
			delete(s.server.diagnosticInputs, uri)
		}
	}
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

func (id *eventPathIdentity) detachFS(baseFS vfs.FS) *eventPathIdentity {
	if id == nil || hostfs.SameComparableFS(id.fs, baseFS) {
		return id
	}
	cloned := *id
	cloned.fs = baseFS
	return &cloned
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
	decodedText string,
	hasBOM func() bool,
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
			disk = projectfs.CachedFS(s.server.fs)
		}
		return disk
	}
	if opts.invalidatePossibleNewSource {
		for configFileName, entry := range s.projectMetadata {
			metadata := entry.metadata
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
			s.removeResidentProgram(configFileName)
			if state.metadata != nil {
				s.deleteProjectMetadata(state.metadata.configPath)
			}
			if retainEvicted && s.hasProgramOwner(configFileName) {
				s.preserveEvictedProgramDeps(configFileName, state)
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
			if s.markStateSourceContent(state, sourceFile, decodedText, hasBOM) || opts.includeUnchangedOwners {
				changed[configFileName] = struct{}{}
			}
			continue
		}
		if state.seenFileMatches(id) ||
			state.trackerSeenFileMatches(id, s.server.fs) ||
			(opts.invalidatePossibleNewSource &&
				(matchesCommandLines(state.commandLines, id) ||
					state.failedLookupMatches(id) ||
					state.trackerFailedLookupMatches(id, s.server.fs))) {
			evictProgram(false)
			continue
		}
		if state.borrowers > 0 {
			state.recordPendingBorrowedUpdate(id.detachFS(s.server.fs), opts.invalidatePossibleNewSource)
		}
	}
	var detachedAffected []lsproto.DocumentUri
	for state := range s.detachedBorrowed {
		if state.borrowers <= 0 {
			continue
		}
		if s.detachedStateMatchesContentUpdate(state, id, decodedText, hasBOM, fsys, opts) {
			for uri, expectedGen := range state.ownerDocGenerations {
				if _, open := s.server.documents[uri]; !open {
					continue
				}
				if s.server.docGeneration[uri] != expectedGen {
					continue
				}
				detachedAffected = append(detachedAffected, uri)
			}
		}
		state.recordPendingBorrowedUpdate(id.detachFS(s.server.fs), opts.invalidatePossibleNewSource)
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
	affected := s.ownersForKeys(changed)
	if len(detachedAffected) > 0 {
		seen := make(map[lsproto.DocumentUri]struct{}, len(affected)+len(detachedAffected))
		for _, uri := range affected {
			seen[uri] = struct{}{}
		}
		for _, uri := range detachedAffected {
			if _, exists := seen[uri]; !exists {
				seen[uri] = struct{}{}
				affected = append(affected, uri)
			}
		}
		slices.Sort(affected)
	}
	return affected, id.resolvedPathIdentity()
}

func (s *lintProgramStore) detachedStateMatchesContentUpdate(
	state *lintProgramState,
	id *eventPathIdentity,
	decodedText string,
	hasBOM func() bool,
	fsys vfs.FS,
	opts contentUpdateOptions,
) bool {
	if state == nil {
		return false
	}
	previousIdentity, identityKnown := state.selectedSourceIdentities[id.lexicalID]
	if identityKnown && previousIdentity != id.physical() {
		return true
	}
	if len(state.aliasedPhysicalKeys) > 0 {
		if _, aliasedPhysical := state.aliasedPhysicalKeys[id.physical()]; aliasedPhysical {
			return true
		}
	}
	if sourceFile := s.sourceFileForContentUpdate(state, id); sourceFile != nil {
		if !identityKnown && !state.sourceIdentityMatchesUnaliased(sourceFile, id, fsys) {
			return true
		}
		return opts.includeUnchangedOwners ||
			sourceFile.Text() != decodedText ||
			state.sourceBOMFlipped(sourceFile, hasBOM)
	}
	return state.seenFileMatches(id) ||
		state.trackerSeenFileMatches(id, s.server.fs) ||
		(opts.invalidatePossibleNewSource &&
			(matchesCommandLines(state.commandLines, id) ||
				state.failedLookupMatches(id) ||
				state.trackerFailedLookupMatches(id, s.server.fs)))
}

func decodeEditorContent(content string) (decodedText string, hasBOM bool) {
	return strings.CutPrefix(content, utils.BOM)
}

func (s *lintProgramStore) markDecodedContent(
	fileName string,
	decodedText string,
	hasBOM func() bool,
	invalidatePossibleNewSource bool,
) []lsproto.DocumentUri {
	affected, _ := s.markDecodedContentWithIdentity(fileName, decodedText, hasBOM, invalidatePossibleNewSource)
	return affected
}

func (s *lintProgramStore) markEditorContentWithIdentity(
	fileName string,
	rawContent string,
	invalidatePossibleNewSource bool,
) ([]lsproto.DocumentUri, *config.PathIdentity) {
	decodedText, hasBOM := decodeEditorContent(rawContent)
	return s.markDecodedContentWithIdentity(fileName, decodedText, func() bool { return hasBOM }, invalidatePossibleNewSource)
}

func (s *lintProgramStore) markDecodedContentWithIdentity(
	fileName string,
	decodedText string,
	hasBOM func() bool,
	invalidatePossibleNewSource bool,
) ([]lsproto.DocumentUri, *config.PathIdentity) {
	fileName = tspath.NormalizePath(fileName)
	if !config.IsSupportedLintFile(fileName) || s.isObservedRootConfig(fileName) {
		s.Invalidate()
		return nil, nil
	}
	return s.applyContentUpdate(fileName, decodedText, hasBOM, contentUpdateOptions{
		invalidatePossibleNewSource: invalidatePossibleNewSource,
		preserveContainedMetadata:   invalidatePossibleNewSource,
	})
}

func (s *lintProgramStore) markSavedContent(
	fileName string,
	uri lsproto.DocumentUri,
	rawContent string,
	fsys vfs.FS,
) []lsproto.DocumentUri {
	decodedText, hasBOM := decodeEditorContent(rawContent)
	affected, _ := s.applyContentUpdate(fileName, decodedText, func() bool { return hasBOM }, contentUpdateOptions{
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

func (s *lintProgramState) sourceBOMFlipped(sourceFile *ast.SourceFile, hasBOM func() bool) bool {
	if sourceFile == nil || hasBOM == nil || s.tracker == nil || s.tracker.Inner == nil {
		return false
	}
	return utils.SourceHasBOM(s.tracker.Inner, sourceFile.FileName().AsString()) != hasBOM()
}

func (s *lintProgramStore) markStateSourceContent(
	state *lintProgramState,
	sourceFile *ast.SourceFile,
	decodedText string,
	hasBOM func() bool,
) bool {
	if sourceFile == nil {
		return false
	}
	pathKey := sourceFile.PathKey()
	if sourceFile.Text() == decodedText {
		_, wasDirty := state.dirtyFiles[pathKey]
		delete(state.dirtyFiles, pathKey)
		bomFlipped := false
		if hasBOM != nil {
			bomFlipped = state.sourceBOMFlipped(sourceFile, hasBOM)
			if bomFlipped {
				if state.bomDirtyFiles == nil {
					state.bomDirtyFiles = make(map[tspath.PathKey]struct{})
				}
				state.bomDirtyFiles[pathKey] = struct{}{}
			} else {
				delete(state.bomDirtyFiles, pathKey)
			}
		}
		return wasDirty || bomFlipped
	}
	delete(state.bomDirtyFiles, pathKey)
	if state.dirtyFiles == nil {
		state.dirtyFiles = make(map[tspath.PathKey]struct{})
	}
	state.dirtyFiles[pathKey] = struct{}{}
	return true
}

func forEachFailedLookupKey(
	fileName string,
	currentDirectory string,
	cs tspath.CaseSensitivity,
	lookupFS vfs.FS,
	visit func(tspath.PathKey) bool,
) bool {
	if !visit(hostfs.PathKey(fileName, currentDirectory, cs)) {
		return false
	}
	resolved := tspath.NormalizePath(fileName)
	if currentDirectory != "" && !tspath.IsRootedDiskPath(resolved) && !tspath.IsDynamicFileName(resolved) {
		resolved = tspath.ResolvePath(currentDirectory, resolved)
	}
	if tspath.IsRootedDiskPath(resolved) {
		canonical := tspath.NormalizePath(config.FreezeFileIdentity(resolved, lookupFS).CanonicalPath)
		if canonical != "" && canonical != resolved {
			if !visit(hostfs.PathKey(canonical, currentDirectory, cs)) {
				return false
			}
		}
	}
	return true
}

func (s *lintProgramState) forEachSeenFileKey(
	fileName string,
	currentDirectory string,
	cs tspath.CaseSensitivity,
	resolver *canonicalSourcePathResolver,
	visit func(tspath.PathKey) bool,
) bool {
	if !visit(hostfs.PathKey(fileName, currentDirectory, cs)) {
		return false
	}
	resolved := tspath.NormalizePath(fileName)
	if currentDirectory != "" && !tspath.IsRootedDiskPath(resolved) && !tspath.IsDynamicFileName(resolved) {
		resolved = tspath.ResolvePath(currentDirectory, resolved)
	}
	if bundled.IsBundled(resolved) || !tspath.IsRootedDiskPath(resolved) {
		return true
	}
	var canonical string
	if s.overlayFS != nil {
		pathID := lspLexicalPathID(resolved, resolver.caseSensitive)
		if pathID == s.overlayFS.lexicalPathID || pathID == s.overlayFS.canonicalPathID {
			canonical = s.overlayFS.canonicalPath
		}
	}
	if canonical == "" {
		canonical = resolver.resolveCanonicalPath(resolved)
	}
	if canonical != "" && canonical != resolved {
		if !visit(hostfs.PathKey(canonical, currentDirectory, cs)) {
			return false
		}
	}
	return true
}

func (s *lintProgramState) mergeLookupsFrom(other *lintProgramState) {
	if s == nil || other == nil {
		return
	}
	if len(other.seenFiles) > 0 {
		if s.seenFiles == nil {
			s.seenFiles = make(map[tspath.PathKey]struct{}, len(other.seenFiles))
		}
		maps.Copy(s.seenFiles, other.seenFiles)
	}
	if len(other.failedLookups) > 0 {
		if s.failedLookups == nil {
			s.failedLookups = make(map[tspath.PathKey]struct{}, len(other.failedLookups))
		}
		maps.Copy(s.failedLookups, other.failedLookups)
	}
}

func (d *evictedProgramDeps) mergeLookupsFrom(other *lintProgramState) {
	if d == nil || other == nil {
		return
	}
	if len(other.seenFiles) > 0 {
		if d.sourcePaths == nil {
			d.sourcePaths = make(map[tspath.PathKey]struct{}, len(other.seenFiles))
		}
		maps.Copy(d.sourcePaths, other.seenFiles)
	}
	if len(other.failedLookups) > 0 {
		if d.failedLookups == nil {
			d.failedLookups = make(map[tspath.PathKey]struct{}, len(other.failedLookups))
		}
		maps.Copy(d.failedLookups, other.failedLookups)
	}
}

func (s *lintProgramState) snapshotTrackerLookups() lintProgramLookups {
	if s == nil || s.tracker == nil {
		return lintProgramLookups{}
	}
	var lookups lintProgramLookups
	if s.tracker.FS != nil && !s.tracker.SeenFiles.IsEmpty() {
		rawSeen := s.tracker.SeenFiles.ToSlice()
		lookups.seenFiles = make([]string, len(rawSeen))
		for i, path := range rawSeen {
			lookups.seenFiles[i] = path.AsString()
		}
	}
	if s.tracker.failedLookups != nil && !s.tracker.failedLookups.IsEmpty() {
		lookups.failedLookups = s.tracker.failedLookups.ToSlice()
	}
	return lookups
}

func (s *lintProgramState) copyLookupsInto(
	lookups lintProgramLookups,
	lookupFS vfs.FS,
	baseFS vfs.FS,
	seenTarget map[tspath.PathKey]struct{},
	failedTarget map[tspath.PathKey]struct{},
) {
	if s == nil || s.program == nil {
		return
	}
	if lookupFS == nil {
		lookupFS = baseFS
	}
	cs := hostfs.VFSCaseSensitivity(baseFS)
	currentDirectory := s.program.GetCurrentDirectory().AsString()
	for _, fileName := range lookups.failedLookups {
		if fileName == "" {
			continue
		}
		forEachFailedLookupKey(fileName, currentDirectory, cs, lookupFS, func(key tspath.PathKey) bool {
			failedTarget[key] = struct{}{}
			return true
		})
	}
	if len(lookups.seenFiles) > 0 {
		resolver := newCanonicalSourcePathResolver(lookupFS, baseFS)
		for _, fileName := range lookups.seenFiles {
			if fileName == "" || tspath.GetBaseFileName(fileName) == lintProgramDirectoryWatchName {
				continue
			}
			s.forEachSeenFileKey(fileName, currentDirectory, cs, &resolver, func(key tspath.PathKey) bool {
				seenTarget[key] = struct{}{}
				return true
			})
		}
	}
}

func (s *lintProgramState) recordLookups(
	lookups lintProgramLookups,
	lookupFS vfs.FS,
	baseFS vfs.FS,
) {
	if s.seenFiles == nil {
		s.seenFiles = make(map[tspath.PathKey]struct{})
	}
	if s.failedLookups == nil {
		s.failedLookups = make(map[tspath.PathKey]struct{})
	}
	s.copyLookupsInto(lookups, lookupFS, baseFS, s.seenFiles, s.failedLookups)
}

func pathOrAncestorMatches(path tspath.PathKey, match func(tspath.PathKey) bool) bool {
	if match(path) {
		return true
	}
	for directory := path.Parent(); directory != ""; {
		if match(directory) {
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

func failedLookupPathSetMatches(failedLookups map[tspath.PathKey]struct{}, path tspath.PathKey) bool {
	return pathOrAncestorMatches(path, func(candidate tspath.PathKey) bool {
		_, ok := failedLookups[candidate]
		return ok
	})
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

// trackerSeenFileMatches performs a non-destructive read-only check over the
// live tracking VFS so updates arriving while borrowers > 0 observe files read
// by active borrowers without racing on drain()/reset().
func (s *lintProgramState) trackerSeenFileMatches(id *eventPathIdentity, baseFS vfs.FS) bool {
	if s.tracker == nil || s.tracker.FS == nil || s.tracker.SeenFiles.IsEmpty() {
		return false
	}
	if tspath.GetBaseFileName(id.fileName) != lintProgramDirectoryWatchName {
		if rooted, ok := tspath.TryRootedPathFromNormalized(id.fileName); ok && s.tracker.SeenFiles.Has(rooted) {
			return true
		}
	}
	eventKeys := make(map[tspath.PathKey]struct{}, 4)
	matchesProjectRoots(s.root, s.commandLines, id, func(key tspath.PathKey) bool {
		eventKeys[key] = struct{}{}
		return false
	})
	cs := hostfs.VFSCaseSensitivity(baseFS)
	currentDirectory := ""
	if s.program != nil {
		currentDirectory = s.program.GetCurrentDirectory().AsString()
	}
	lookupFS := baseFS
	if s.tracker.FS != nil && s.tracker.Inner != nil {
		lookupFS = s.tracker.Inner
	}
	resolver := newCanonicalSourcePathResolver(lookupFS, baseFS)
	matched := false
	s.tracker.SeenFiles.Range(func(raw tspath.RootedPath) bool {
		fileName := raw.AsString()
		if fileName == "" || tspath.GetBaseFileName(fileName) == lintProgramDirectoryWatchName {
			return true
		}
		return s.forEachSeenFileKey(fileName, currentDirectory, cs, &resolver, func(key tspath.PathKey) bool {
			if _, ok := eventKeys[key]; ok {
				matched = true
				return false
			}
			return true
		})
	})
	return matched
}

// trackerFailedLookupMatches performs a non-destructive read-only check over
// pending failed lookups recorded by active borrowers.
func (s *lintProgramState) trackerFailedLookupMatches(id *eventPathIdentity, baseFS vfs.FS) bool {
	if s.tracker == nil || s.tracker.failedLookups == nil || s.tracker.failedLookups.IsEmpty() {
		return false
	}
	if s.tracker.failedLookups.Has(id.fileName) {
		return true
	}
	ancestorKeys := make(map[tspath.PathKey]struct{}, 8)
	matchesProjectRoots(s.root, s.commandLines, id, func(path tspath.PathKey) bool {
		pathOrAncestorMatches(path, func(candidate tspath.PathKey) bool {
			ancestorKeys[candidate] = struct{}{}
			return false
		})
		return false
	})
	cs := hostfs.VFSCaseSensitivity(baseFS)
	currentDirectory := ""
	if s.program != nil {
		currentDirectory = s.program.GetCurrentDirectory().AsString()
	}
	lookupFS := baseFS
	if s.tracker.FS != nil && s.tracker.Inner != nil {
		lookupFS = s.tracker.Inner
	}
	matched := false
	s.tracker.failedLookups.Range(func(fileName string) bool {
		if fileName == "" {
			return true
		}
		return forEachFailedLookupKey(fileName, currentDirectory, cs, lookupFS, func(failedKey tspath.PathKey) bool {
			if _, ok := ancestorKeys[failedKey]; ok {
				matched = true
				return false
			}
			return true
		})
	})
	return matched
}

func (s *lintProgramState) recordPendingBorrowedUpdate(id *eventPathIdentity, invalidatePossibleNewSource bool) {
	if id == nil {
		return
	}
	if s.pendingBorrowedUpdates == nil {
		s.pendingBorrowedUpdates = make(map[tspath.PathKey]pendingBorrowedUpdate)
	}
	prev := s.pendingBorrowedUpdates[id.lexicalID]
	s.pendingBorrowedUpdates[id.lexicalID] = pendingBorrowedUpdate{
		id:                          id,
		invalidatePossibleNewSource: prev.invalidatePossibleNewSource || invalidatePossibleNewSource,
	}
}

func (s *lintProgramState) matchesPendingBorrowedUpdates(baseFS vfs.FS) bool {
	if len(s.pendingBorrowedUpdates) == 0 {
		return false
	}
	for _, pending := range s.pendingBorrowedUpdates {
		if s.seenFileMatches(pending.id) ||
			s.trackerSeenFileMatches(pending.id, baseFS) ||
			(pending.invalidatePossibleNewSource &&
				(s.failedLookupMatches(pending.id) ||
					s.trackerFailedLookupMatches(pending.id, baseFS))) {
			return true
		}
	}
	return false
}

func (s *lintProgramState) consumePendingBorrowedUpdatesMatchIncludingTracker(baseFS vfs.FS) bool {
	if len(s.pendingBorrowedUpdates) == 0 {
		return false
	}
	matched := s.matchesPendingBorrowedUpdates(baseFS)
	clear(s.pendingBorrowedUpdates)
	return matched
}

func (s *lintProgramState) consumePendingBorrowedUpdatesMatch() bool {
	if len(s.pendingBorrowedUpdates) == 0 {
		return false
	}
	matched := false
	for _, pending := range s.pendingBorrowedUpdates {
		if s.seenFileMatches(pending.id) ||
			(pending.invalidatePossibleNewSource && s.failedLookupMatches(pending.id)) {
			matched = true
			break
		}
	}
	clear(s.pendingBorrowedUpdates)
	return matched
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
