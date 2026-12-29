package lsp

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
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
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/discovery"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
	return lspProgramBaseWeight + lintprogram.NewFromCompiler(p).NonDefaultLibrarySourceFileCount()
}

func triggerProgramEvictionGC() {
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
	// for redirected symlinked dependencies; seenDirs tracks directories whose
	// entries were enumerated (e.g. sibling-extension rules and glob walks);
	// extendedConfigs tracks inherited `extends` config paths; unresolvedSymlinks
	// tracks broken symlink paths observed during failed lookups/dir walks.
	failedLookups            map[tspath.PathKey]struct{}
	seenFiles                map[tspath.PathKey]struct{}
	seenDirs                 map[tspath.PathKey]struct{}
	extendedConfigs          map[tspath.PathKey]struct{}
	unresolvedSymlinks       map[tspath.PathKey]string
	selectedSourceIdentities map[tspath.PathKey]tspath.PathKey
	metadata                 *lintProjectMetadata
}

// evictedProgramDeps retains lightweight config/path dependency metadata for
// open tabs whose resident Program was evicted by the residency cap. It holds
// no *compiler.Program, checker, overlay, source AST, or VFS refs.
type evictedProgramDeps struct {
	root               projectRootIdentity
	commandLines       []projectCommandLine
	sourcePaths        map[tspath.PathKey]struct{}
	failedLookups      map[tspath.PathKey]struct{}
	seenDirs           map[tspath.PathKey]struct{}
	extendedConfigs    map[tspath.PathKey]struct{}
	unresolvedSymlinks map[tspath.PathKey]string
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

	r.store.recordObservedRootConfig(configFileName, r.overlayFS)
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
		metadata.recordParseLookups(lookups, tracker.Inner, r.store.server.fs, tspath.GetDirectoryPath(configFileName))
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
			clear(state.seenDirs)
			clear(state.unresolvedSymlinks)
			clear(state.selectedSourceIdentities)
			state.seedMetadataDeps(state.metadata)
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
			seenDirs:                 make(map[tspath.PathKey]struct{}),
			extendedConfigs:          make(map[tspath.PathKey]struct{}),
			unresolvedSymlinks:       make(map[tspath.PathKey]string),
			selectedSourceIdentities: make(map[tspath.PathKey]tspath.PathKey),
			metadata:                 metadata,
		}
		state.seedMetadataDeps(metadata)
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
	programs := s.retainParseCache()
	if len(s.documentPrograms) == 0 && len(programs) == 0 {
		clear(s.projectMetadata)
		clear(s.observedRootConfigs)
		clear(s.evictedPrograms)
	}
	if evictedWeight >= substantialEvictionGCWeight {
		triggerProgramEvictionGC()
	}
}

func (s *lintProgramStore) retainParseCache() []*compiler.Program {
	programs := make([]*compiler.Program, 0, len(s.programs))
	for _, state := range s.programs {
		programs = append(programs, state.program)
	}
	s.parseCache.RetainOnlyKeepingBundled(programs)
	return programs
}

func (s *lintProgramStore) DidOpen(
	uri lsproto.DocumentUri,
	content string,
	existedOnDisk bool,
) []lsproto.DocumentUri {
	if !isDiskDocumentURI(uri) {
		return nil
	}
	filePath := uriToPath(uri)
	if _, ok := lspTryRootedFilePath(filePath); !ok {
		// Non-disk buffers cannot enter configured disk projects.
		return nil
	}
	if !existedOnDisk {
		s.Invalidate()
		return nil
	}
	return s.markContent(filePath, content, true)
}

func (s *lintProgramStore) DidChange(uri lsproto.DocumentUri, content string) []lsproto.DocumentUri {
	if !isDiskDocumentURI(uri) {
		return nil
	}
	filePath := uriToPath(uri)
	if _, ok := lspTryRootedFilePath(filePath); !ok {
		return nil
	}
	return s.markContent(filePath, content, false)
}

func (s *lintProgramStore) DidSave(uri lsproto.DocumentUri, open bool) programStoreUpdate {
	if !isDiskDocumentURI(uri) {
		return programStoreUpdate{}
	}
	filePath := tspath.NormalizePath(uriToPath(uri))
	if !open || !isLintableScriptFile(uri) || s.isObservedRootConfig(filePath, s.server.fs) {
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
	addOwner := func(owner lsproto.DocumentUri) {
		if _, seen := affectedSet[owner]; !seen {
			affectedSet[owner] = struct{}{}
			update.affectedOwners = append(update.affectedOwners, owner)
		}
	}
	fullInvalidate := func() watchedFilesUpdate {
		invalidated := s.Invalidate()
		update.fullRefresh = invalidated ||
			len(update.affectedOwners) > 0 ||
			len(update.changedPaths) > 0 ||
			len(s.server.documents) > 0
		return update
	}

	var batchFS vfs.FS
	getBatchFS := func() vfs.FS {
		if batchFS == nil && s.server.fs != nil {
			batchFS = cachedvfs.From(s.server.fs)
		}
		return batchFS
	}

	hasUntrackedOpenDocs := s.hasUntrackedLintableDocument()
	affectedProgramKeys := make(map[lintProgramKey]struct{})
	evictedAny := false
	evictedWeight := 0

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
				addOwner(owner)
			}
			update.changedPaths = append(update.changedPaths, uri)
			continue
		}

		if !isDiskDocumentURI(change.Uri) {
			return fullInvalidate()
		}
		filePath := tspath.NormalizePath(uriToPath(change.Uri))
		rootedPath, ok := lspTryRootedFilePath(filePath)
		if !ok {
			return fullInvalidate()
		}
		fsys := getBatchFS()
		id := newEventPathIdentity(filePath, fsys)
		if s.isGlobalWatchConfigPath(id, string(change.Uri)) {
			return fullInvalidate()
		}

		isScript := config.IsSupportedLintFile(filePath)

		switch change.Type {
		case lsproto.FileChangeTypeCreated:
			// Newly created directories or script files can satisfy tsconfig
			// globs, revive initially-broken symlinks, or change project
			// selection priority.
			if isScript || (fsys != nil && fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedPath.AsPath()))) {
				return fullInvalidate()
			}
			parentID := newEventPathIdentity(tspath.GetDirectoryPath(filePath), fsys)
			evicted, weight, recheckPriority := s.invalidateAffectedForWatchedNonScriptEvent(id, parentID, fsys, true, affectedProgramKeys)
			if evicted {
				evictedAny = true
				evictedWeight += weight
			}
			if recheckPriority {
				update.fullRefresh = true
			}
			if hasUntrackedOpenDocs {
				update.changedPaths = append(update.changedPaths, change.Uri)
			}

		case lsproto.FileChangeTypeDeleted:
			// Deleted directories no longer exist on disk and may contain dots
			// (e.g. config.v1). Check whether the deleted path matches or is a
			// prefix of any tracked config, extended config, file, or directory.
			if s.matchesTrackedDirectoryPrefix(id) {
				return fullInvalidate()
			}
			parentID := newEventPathIdentity(tspath.GetDirectoryPath(filePath), fsys)
			if isScript {
				// Deleting a sibling script (e.g. index.ts next to index.js)
				// can switch project ownership under higher-priority tsconfigs.
				if s.matchesCachedProjectMetadata(id, fsys) || s.hasOpenSiblingScriptWithSameStem(filePath, fsys) {
					return fullInvalidate()
				}
				evicted, weight := s.invalidateAffectedProgramsForWatchedScript(id, parentID, fsys, affectedProgramKeys)
				if evicted {
					evictedAny = true
					evictedWeight += weight
				}
				if hasUntrackedOpenDocs {
					update.changedPaths = append(update.changedPaths, change.Uri)
				}
				continue
			}
			evicted, weight, recheckPriority := s.invalidateAffectedForWatchedNonScriptEvent(id, parentID, fsys, false, affectedProgramKeys)
			if evicted {
				evictedAny = true
				evictedWeight += weight
			}
			if recheckPriority {
				update.fullRefresh = true
			}
			if hasUntrackedOpenDocs {
				update.changedPaths = append(update.changedPaths, change.Uri)
			}

		default: // FileChangeTypeChanged (non-open) or unknown type
			if fsys != nil && fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedPath.AsPath())) {
				return fullInvalidate()
			}
			if isScript {
				s.invalidateMatchingProjectMetadata(id, fsys)
				evicted, weight := s.invalidateAffectedProgramsForWatchedScript(id, nil, fsys, affectedProgramKeys)
				if evicted {
					evictedAny = true
					evictedWeight += weight
				}
				if hasUntrackedOpenDocs {
					update.changedPaths = append(update.changedPaths, change.Uri)
				}
				continue
			}
			// Inherited `extends` configs (which may lack a .json extension,
			// such as `./tsconfig.base`) invalidate their owning projects and
			// trigger an open-document refresh so candidate project priority is
			// re-evaluated cleanly (while keeping unaffected Programs resident).
			if evicted, weight, matched := s.invalidateAffectedForWatchedExtendedConfig(id, fsys, affectedProgramKeys); matched {
				update.fullRefresh = true
				if evicted {
					evictedAny = true
					evictedWeight += weight
				}
				if hasUntrackedOpenDocs {
					update.changedPaths = append(update.changedPaths, change.Uri)
				}
				// Any remaining non-extending Program referencing the same path
				// (e.g. via seenFiles or aliasedPhysicalKeys) falls through below.
			}
			// Non-script file (e.g. README.md, CSS, source maps, or a symlinked
			// generated declaration target / content-mapper input): invalidate
			// only when a tracked Program or metadata actually depends on it.
			if s.anyProgramOrMetadataMatches(id, fsys) {
				return fullInvalidate()
			}
			if hasUntrackedOpenDocs {
				update.changedPaths = append(update.changedPaths, change.Uri)
			}
		}
	}

	for _, owner := range s.ownersForKeys(affectedProgramKeys) {
		addOwner(owner)
	}
	if evictedAny {
		s.retainParseCache()
		if evictedWeight >= substantialEvictionGCWeight {
			triggerProgramEvictionGC()
		}
	}
	return update
}

func (s *lintProgramStore) isGlobalWatchConfigPath(id *eventPathIdentity, uri string) bool {
	if isTsConfigURI(uri) || isGitignoreURI(uri) || isGitMarkerURI(uri) {
		return true
	}
	baseName := tspath.GetBaseFileName(id.fileName)
	if strings.EqualFold(baseName, "package.json") || hasJSONConfigExtension(baseName) || isRslintConfigBaseName(baseName) {
		return true
	}
	return s.isObservedRootConfigIdentity(id)
}

func hasJSONConfigExtension(baseName string) bool {
	dot := strings.LastIndexByte(baseName, '.')
	if dot < 0 {
		return false
	}
	ext := baseName[dot:]
	return strings.EqualFold(ext, ".json") || strings.EqualFold(ext, ".jsonc")
}

func isRslintConfigBaseName(baseName string) bool {
	for _, name := range discovery.AutoJSConfigFileNames {
		if strings.EqualFold(baseName, name) {
			return true
		}
	}
	lower := strings.ToLower(baseName)
	return strings.HasPrefix(lower, "rslint.config.") || lower == "rslint.json"
}

func (s *lintProgramStore) hasUntrackedLintableDocument() bool {
	if s.server == nil {
		return false
	}
	for uri := range s.server.documents {
		if isLintableScriptFile(uri) && !s.hasTrackedProgram(uri) {
			return true
		}
	}
	return false
}

func (s *lintProgramStore) hasOpenSiblingScriptWithSameStem(filePath string, fsys vfs.FS) bool {
	if s.server == nil || len(s.server.documents) == 0 {
		return false
	}
	targetBase := tspath.GetBaseFileName(filePath)
	targetStem := scriptFileStem(targetBase)
	if targetStem == "" {
		return false
	}
	targetDir := tspath.GetDirectoryPath(filePath)
	targetDirID := lintProgramLexicalPathID(targetDir, s.server.fs)
	var targetCanonDirID tspath.PathKey
	targetCanonResolved := false
	for uri := range s.server.documents {
		if !isDiskDocumentURI(uri) || !isLintableScriptFile(uri) {
			continue
		}
		docPath := tspath.NormalizePath(uriToPath(uri))
		docBase := tspath.GetBaseFileName(docPath)
		if !strings.EqualFold(scriptFileStem(docBase), targetStem) {
			continue
		}
		docDir := tspath.GetDirectoryPath(docPath)
		if lintProgramLexicalPathID(docDir, s.server.fs) == targetDirID {
			return true
		}
		if !targetCanonResolved {
			targetCanonResolved = true
			targetCanonDirID = lintProgramLexicalPathID(canonicalDirectoryForAliasScan(targetDir, fsys), s.server.fs)
		}
		docCanonDirID := lintProgramLexicalPathID(canonicalDirectoryForAliasScan(docDir, fsys), s.server.fs)
		if docCanonDirID == targetCanonDirID {
			return true
		}
	}
	return false
}

func scriptFileStem(baseName string) string {
	lower := strings.ToLower(baseName)
	for _, suffix := range []string{".d.ts", ".d.mts", ".d.cts", ".tsx", ".ts", ".mts", ".cts", ".jsx", ".js", ".mjs", ".cjs"} {
		if strings.HasSuffix(lower, suffix) {
			return baseName[:len(baseName)-len(suffix)]
		}
	}
	return ""
}

func (s *lintProgramStore) stateMatchesWatchedPath(state *lintProgramState, id *eventPathIdentity) bool {
	if previousIdentity, identityKnown := state.selectedSourceIdentities[id.lexicalID]; identityKnown && previousIdentity != id.physical() {
		return true
	}
	if len(state.aliasedPhysicalKeys) > 0 {
		if _, aliasedPhysical := state.aliasedPhysicalKeys[id.physical()]; aliasedPhysical {
			return true
		}
	}
	if state.program != nil && matchesProjectRoots(state.root, state.commandLines, id, func(key tspath.PathKey) bool {
		return state.program.GetSourceFileByPath(key) != nil
	}) {
		return true
	}
	return state.seenFileMatches(id) ||
		state.failedLookupMatches(id) ||
		state.extendedConfigMatches(id) ||
		matchesCommandLines(state.commandLines, id)
}

func (s *lintProgramStore) metadataMatchesExtendedConfig(metadata *lintProjectMetadata, id *eventPathIdentity, fsys vfs.FS) bool {
	if metadata == nil || len(metadata.extendedConfigs) == 0 {
		return false
	}
	root := newProjectRootIdentity(tspath.GetDirectoryPath(metadata.configPath), fsys, s.server.fs)
	return matchesProjectRoots(root, nil, id, func(key tspath.PathKey) bool {
		_, ok := metadata.extendedConfigs[key]
		return ok
	})
}

func (s *lintProgramStore) metadataMatchesSeenDir(metadata *lintProjectMetadata, parentID *eventPathIdentity, fsys vfs.FS) bool {
	if metadata == nil || parentID == nil || len(metadata.seenDirs) == 0 {
		return false
	}
	root := newProjectRootIdentity(tspath.GetDirectoryPath(metadata.configPath), fsys, s.server.fs)
	return matchesProjectRoots(root, nil, parentID, func(key tspath.PathKey) bool {
		_, ok := metadata.seenDirs[key]
		return ok
	})
}

func (s *lintProgramStore) metadataMatchesFailedLookup(metadata *lintProjectMetadata, id *eventPathIdentity, fsys vfs.FS) bool {
	if metadata == nil || len(metadata.failedLookups) == 0 {
		return false
	}
	root := newProjectRootIdentity(tspath.GetDirectoryPath(metadata.configPath), fsys, s.server.fs)
	return matchesProjectRoots(root, nil, id, func(path tspath.PathKey) bool {
		return failedLookupPathSetMatches(metadata.failedLookups, path)
	})
}

func (s *lintProgramStore) invalidateAffectedForWatchedExtendedConfig(
	id *eventPathIdentity,
	fsys vfs.FS,
	affectedKeys map[lintProgramKey]struct{},
) (evictedAny bool, evictedWeight int, matched bool) {
	for configFileName, metadata := range s.projectMetadata {
		if s.metadataMatchesExtendedConfig(metadata, id, fsys) {
			delete(s.projectMetadata, configFileName)
			matched = true
		}
	}
	for configKey, state := range s.programs {
		if !state.extendedConfigMatches(id) {
			continue
		}
		matched = true
		evictedAny = true
		evictedWeight += state.programMemoryWeight()
		delete(s.programs, configKey)
		if state.metadata != nil {
			s.deleteProjectMetadata(state.metadata.configPath)
		}
		affectedKeys[configKey] = struct{}{}
	}
	for configKey, deps := range s.evictedPrograms {
		if !deps.matchesExtendedConfig(id) {
			continue
		}
		matched = true
		delete(s.evictedPrograms, configKey)
		affectedKeys[configKey] = struct{}{}
	}
	return evictedAny, evictedWeight, matched
}

func (s *lintProgramStore) invalidateAffectedForWatchedNonScriptEvent(
	id *eventPathIdentity,
	parentID *eventPathIdentity,
	fsys vfs.FS,
	isCreate bool,
	affectedKeys map[lintProgramKey]struct{},
) (evictedAny bool, evictedWeight int, recheckPriority bool) {
	for configFileName, metadata := range s.projectMetadata {
		if metadata == nil {
			continue
		}
		if s.metadataMatchesExtendedConfig(metadata, id, fsys) ||
			s.metadataMatchesSeenDir(metadata, parentID, fsys) ||
			s.metadataMatchesFailedLookup(metadata, id, fsys) ||
			(isCreate && hasResolvedUnresolvedSymlink(metadata.unresolvedSymlinks, fsys)) ||
			metadata.Contains(id.fileName, id.canonical()) ||
			commandLinePossiblyMatchesFileName(metadata.commandLine, id.fileName) {
			delete(s.projectMetadata, configFileName)
			recheckPriority = true
		}
	}
	for configKey, state := range s.programs {
		extMatched := state.extendedConfigMatches(id)
		matched := extMatched ||
			s.stateMatchesWatchedPath(state, id) ||
			state.seenDirMatches(parentID) ||
			(isCreate && hasResolvedUnresolvedSymlink(state.unresolvedSymlinks, fsys))
		if !matched {
			continue
		}
		if extMatched {
			recheckPriority = true
		}
		evictedAny = true
		evictedWeight += state.programMemoryWeight()
		delete(s.programs, configKey)
		if state.metadata != nil {
			s.deleteProjectMetadata(state.metadata.configPath)
		}
		affectedKeys[configKey] = struct{}{}
	}
	for configKey, deps := range s.evictedPrograms {
		extMatched := deps.matchesExtendedConfig(id)
		matched := extMatched ||
			deps.matchesSourcePath(id) ||
			deps.matchesFailedLookup(id) ||
			deps.matchesSeenDir(parentID) ||
			matchesCommandLines(deps.commandLines, id) ||
			(isCreate && hasResolvedUnresolvedSymlink(deps.unresolvedSymlinks, fsys))
		if !matched {
			continue
		}
		if extMatched {
			recheckPriority = true
		}
		delete(s.evictedPrograms, configKey)
		affectedKeys[configKey] = struct{}{}
	}
	return evictedAny, evictedWeight, recheckPriority
}

func (s *lintProgramStore) matchesCachedProjectMetadata(id *eventPathIdentity, fsys vfs.FS) bool {
	for _, metadata := range s.projectMetadata {
		if metadata == nil {
			continue
		}
		if s.metadataMatchesExtendedConfig(metadata, id, fsys) ||
			s.metadataMatchesFailedLookup(metadata, id, fsys) ||
			metadata.Contains(id.fileName, id.canonical()) ||
			commandLinePossiblyMatchesFileName(metadata.commandLine, id.fileName) {
			return true
		}
		root := newProjectRootIdentity(tspath.GetDirectoryPath(metadata.configPath), fsys, s.server.fs)
		if commandLineMatchesEventPath(metadata.commandLine, root, id) {
			return true
		}
	}
	return false
}

func (s *lintProgramStore) invalidateMatchingProjectMetadata(id *eventPathIdentity, fsys vfs.FS) {
	for configFileName, metadata := range s.projectMetadata {
		if metadata == nil {
			continue
		}
		if s.metadataMatchesExtendedConfig(metadata, id, fsys) ||
			s.metadataMatchesFailedLookup(metadata, id, fsys) ||
			metadata.Contains(id.fileName, id.canonical()) ||
			commandLinePossiblyMatchesFileName(metadata.commandLine, id.fileName) {
			delete(s.projectMetadata, configFileName)
			continue
		}
		root := newProjectRootIdentity(tspath.GetDirectoryPath(metadata.configPath), fsys, s.server.fs)
		if commandLineMatchesEventPath(metadata.commandLine, root, id) {
			delete(s.projectMetadata, configFileName)
		}
	}
}

func (s *lintProgramStore) anyProgramOrMetadataMatches(id *eventPathIdentity, fsys vfs.FS) bool {
	if s.matchesCachedProjectMetadata(id, fsys) {
		return true
	}
	for _, state := range s.programs {
		if s.stateMatchesWatchedPath(state, id) {
			return true
		}
	}
	for _, deps := range s.evictedPrograms {
		if deps.matchesSourcePath(id) ||
			deps.matchesFailedLookup(id) ||
			deps.matchesExtendedConfig(id) ||
			matchesCommandLines(deps.commandLines, id) {
			return true
		}
	}
	return false
}

func (s *lintProgramStore) invalidateAffectedProgramsForWatchedScript(
	id *eventPathIdentity,
	parentID *eventPathIdentity,
	_ vfs.FS,
	affectedKeys map[lintProgramKey]struct{},
) (evictedAny bool, evictedWeight int) {
	for configKey, state := range s.programs {
		if !s.stateMatchesWatchedPath(state, id) && !state.seenDirMatches(parentID) {
			continue
		}
		evictedAny = true
		evictedWeight += state.programMemoryWeight()
		delete(s.programs, configKey)
		if state.metadata != nil {
			s.deleteProjectMetadata(state.metadata.configPath)
		}
		affectedKeys[configKey] = struct{}{}
	}
	for configKey, deps := range s.evictedPrograms {
		if deps.matchesSourcePath(id) ||
			deps.matchesFailedLookup(id) ||
			deps.matchesExtendedConfig(id) ||
			deps.matchesSeenDir(parentID) ||
			matchesCommandLines(deps.commandLines, id) {
			delete(s.evictedPrograms, configKey)
			affectedKeys[configKey] = struct{}{}
		}
	}
	return evictedAny, evictedWeight
}

func (s *lintProgramStore) matchesTrackedDirectoryPrefix(id *eventPathIdentity) bool {
	lexID := string(id.lexicalID)
	lexPrefix := strings.TrimSuffix(lexID, "/") + "/"
	physID := string(id.physical())
	physPrefix := strings.TrimSuffix(physID, "/") + "/"
	matchesUnderDir := func(key tspath.PathKey) bool {
		k := string(key)
		return strings.HasPrefix(k, lexPrefix) || (physPrefix != lexPrefix && strings.HasPrefix(k, physPrefix))
	}
	matchesDirOrUnder := func(key tspath.PathKey) bool {
		if key == "" {
			return false
		}
		k := string(key)
		if k == lexID || strings.HasPrefix(k, lexPrefix) {
			return true
		}
		return physID != lexID && (k == physID || strings.HasPrefix(k, physPrefix))
	}
	matchesPathUnderDir := func(path string) bool {
		return path != "" && matchesUnderDir(lintProgramLexicalPathID(path, s.server.fs))
	}
	matchesRoot := func(root projectRootIdentity) bool {
		if root.lexical != "" && matchesDirOrUnder(lintProgramLexicalPathID(root.lexical, s.server.fs)) {
			return true
		}
		return root.canonical != "" && matchesDirOrUnder(lintProgramLexicalPathID(root.canonical, s.server.fs))
	}
	for configPath := range s.observedRootConfigs {
		if matchesPathUnderDir(configPath) {
			return true
		}
	}
	for configPath, metadata := range s.projectMetadata {
		if matchesPathUnderDir(configPath) {
			return true
		}
		if metadata == nil {
			continue
		}
		for key := range metadata.extendedConfigs {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range metadata.seenDirs {
			if matchesDirOrUnder(key) {
				return true
			}
		}
		for key := range metadata.failedLookups {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range metadata.unresolvedSymlinks {
			if matchesUnderDir(key) {
				return true
			}
		}
		if metadata.commandLine != nil {
			for _, fileName := range metadata.commandLine.FileNames() {
				if matchesPathUnderDir(fileName.AsString()) {
					return true
				}
			}
		}
	}
	for _, state := range s.programs {
		if matchesRoot(state.root) {
			return true
		}
		for _, cl := range state.commandLines {
			if matchesRoot(cl.root) {
				return true
			}
		}
		for key := range state.extendedConfigs {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range state.seenDirs {
			if matchesDirOrUnder(key) {
				return true
			}
		}
		for key := range state.seenFiles {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range state.failedLookups {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range state.unresolvedSymlinks {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range state.aliasedPhysicalKeys {
			if matchesUnderDir(key) {
				return true
			}
		}
		if state.program != nil {
			for _, sf := range state.program.GetSourceFiles() {
				if matchesUnderDir(sf.PathKey()) {
					return true
				}
			}
		}
	}
	for _, deps := range s.evictedPrograms {
		if matchesRoot(deps.root) {
			return true
		}
		for _, cl := range deps.commandLines {
			if matchesRoot(cl.root) {
				return true
			}
		}
		for key := range deps.extendedConfigs {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range deps.seenDirs {
			if matchesDirOrUnder(key) {
				return true
			}
		}
		for key := range deps.sourcePaths {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range deps.failedLookups {
			if matchesUnderDir(key) {
				return true
			}
		}
		for key := range deps.unresolvedSymlinks {
			if matchesUnderDir(key) {
				return true
			}
		}
	}
	if s.server != nil {
		for _, lookups := range s.server.diagnosticInputs {
			for _, fileName := range lookups.seenFiles {
				if fileName == "" {
					continue
				}
				if tspath.GetBaseFileName(fileName) == lintProgramDirectoryWatchName {
					dir := tspath.GetDirectoryPath(tspath.NormalizePath(fileName))
					if dir != "" && matchesDirOrUnder(lintProgramLexicalPathID(dir, s.server.fs)) {
						return true
					}
					continue
				}
				if matchesPathUnderDir(fileName) {
					return true
				}
			}
			for _, fileName := range lookups.failedLookups {
				if matchesPathUnderDir(fileName) {
					return true
				}
			}
		}
	}
	return false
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
	if evictedWeight >= substantialEvictionGCWeight {
		triggerProgramEvictionGC()
	}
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

func (s *lintProgramStore) recordObservedRootConfig(configFileName string, lookupFS vfs.FS) {
	normalized := tspath.NormalizePath(configFileName)
	if normalized == "" {
		return
	}
	s.observedRootConfigs[normalized] = struct{}{}
	if lookupFS == nil {
		lookupFS = s.server.fs
	}
	if tspath.IsRootedDiskPath(normalized) && lookupFS != nil {
		if canonical := tspath.NormalizePath(config.FreezeFileIdentity(normalized, lookupFS).CanonicalPath); canonical != "" && canonical != normalized {
			s.observedRootConfigs[canonical] = struct{}{}
		}
	}
}

func (s *lintProgramStore) isObservedRootConfig(filePath string, fsys vfs.FS) bool {
	if len(s.observedRootConfigs) == 0 || filePath == "" {
		return false
	}
	return s.isObservedRootConfigIdentity(newEventPathIdentity(filePath, fsys))
}

func (s *lintProgramStore) isObservedRootConfigIdentity(id *eventPathIdentity) bool {
	if len(s.observedRootConfigs) == 0 || id == nil {
		return false
	}
	for configPath := range s.observedRootConfigs {
		if lintProgramLexicalPathID(configPath, s.server.fs) == id.lexicalID {
			return true
		}
	}
	physID := id.physical()
	if physID != "" && physID != id.lexicalID {
		for configPath := range s.observedRootConfigs {
			if lintProgramLexicalPathID(configPath, s.server.fs) == physID {
				return true
			}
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
	if id.fs != nil {
		// An unsaved dependency can live beneath a directory alias even when
		// its missing suffix cannot be resolved by disk Realpath.
		id.canonicalPath = tspath.NormalizePath(config.FreezeFileIdentity(id.fileName, id.fs).CanonicalPath)
	}
	id.physicalID = lintProgramLexicalPathID(id.canonicalPath, id.fs)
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
		s.extendedConfigs = collectExtendedConfigKeys(cl, lookupFS, baseFS, s.extendedConfigs)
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
		s.extendedConfigs = addConfigPathKeys(parsed.ConfigFileName().AsString(), lookupFS, baseFS, s.extendedConfigs)
		s.extendedConfigs = collectExtendedConfigKeys(parsed, lookupFS, baseFS, s.extendedConfigs)
		return true
	})
	s.commandLines = commandLines
}

type contentUpdateOptions struct {
	fastOpenLookup              bool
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
) []lsproto.DocumentUri {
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
		var sourceFile *ast.SourceFile
		if opts.fastOpenLookup {
			sourceFile = s.sourceFileForOpen(state, id)
		} else {
			sourceFile = state.sources.SourceFileForPath(id.fileName, func() vfs.FS {
				return state.overlayFS.withBaseFS(getDisk())
			})
		}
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
	return s.ownersForKeys(changed)
}

func (s *lintProgramStore) markContent(
	fileName string,
	content string,
	invalidatePossibleNewSource bool,
) []lsproto.DocumentUri {
	fileName = tspath.NormalizePath(fileName)
	if !config.IsSupportedLintFile(fileName) {
		s.Invalidate()
		return nil
	}
	var fsys vfs.FS
	if s.server.fs != nil {
		fsys = cachedvfs.From(s.server.fs)
	}
	if s.isObservedRootConfig(fileName, fsys) {
		s.Invalidate()
		return nil
	}
	return s.applyContentUpdate(fileName, content, contentUpdateOptions{
		fastOpenLookup:              invalidatePossibleNewSource,
		invalidatePossibleNewSource: invalidatePossibleNewSource,
		preserveContainedMetadata:   invalidatePossibleNewSource,
		fs:                          fsys,
	})
}

func (s *lintProgramStore) markSavedContent(
	fileName string,
	uri lsproto.DocumentUri,
	content string,
	fsys vfs.FS,
) []lsproto.DocumentUri {
	return s.applyContentUpdate(fileName, content, contentUpdateOptions{
		includeUnchangedOwners: true,
		ownerURI:               uri,
		fs:                     fsys,
	})
}

// sourceFileForOpen avoids a canonical source scan for every unrelated
// Program when the editor opens a new target. Change and close events use the
// complete shared lookup because they normally address an existing source.
func (s *lintProgramStore) sourceFileForOpen(
	state *lintProgramState,
	id *eventPathIdentity,
) *ast.SourceFile {
	if sourceFile := state.sources.SourceFileForCandidate(id.fileName, ""); sourceFile != nil {
		return sourceFile
	}
	if canonical := id.canonical(); canonical != id.fileName {
		return state.sources.SourceFileForCandidate(canonical, canonical)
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

func (m *lintProjectMetadata) recordParseLookups(
	lookups lintProgramLookups,
	lookupFS vfs.FS,
	baseFS vfs.FS,
	currentDirectory string,
) {
	if m == nil {
		return
	}
	if m.seenDirs == nil {
		m.seenDirs = make(map[tspath.PathKey]struct{})
	}
	if m.failedLookups == nil {
		m.failedLookups = make(map[tspath.PathKey]struct{})
	}
	if m.unresolvedSymlinks == nil {
		m.unresolvedSymlinks = make(map[tspath.PathKey]string)
	}
	recordLookupDependencies(
		lookups,
		lookupFS,
		baseFS,
		currentDirectory,
		m.failedLookups,
		nil,
		m.seenDirs,
		m.unresolvedSymlinks,
	)
}

func (s *lintProgramState) seedMetadataDeps(metadata *lintProjectMetadata) {
	if metadata == nil {
		return
	}
	for k := range metadata.extendedConfigs {
		s.extendedConfigs[k] = struct{}{}
	}
	for k := range metadata.seenDirs {
		s.seenDirs[k] = struct{}{}
	}
	for k := range metadata.failedLookups {
		s.failedLookups[k] = struct{}{}
	}
	for k, v := range metadata.unresolvedSymlinks {
		s.unresolvedSymlinks[k] = v
	}
}

func (s *lintProgramState) recordLookups(
	lookups lintProgramLookups,
	lookupFS vfs.FS,
	baseFS vfs.FS,
) {
	recordLookupDependencies(
		lookups,
		lookupFS,
		baseFS,
		s.program.GetCurrentDirectory().AsString(),
		s.failedLookups,
		s.seenFiles,
		s.seenDirs,
		s.unresolvedSymlinks,
	)
}

func recordLookupDependencies(
	lookups lintProgramLookups,
	lookupFS vfs.FS,
	baseFS vfs.FS,
	currentDirectory string,
	destFailed map[tspath.PathKey]struct{},
	destSeenFiles map[tspath.PathKey]struct{},
	destSeenDirs map[tspath.PathKey]struct{},
	destUnresolvedSymlinks map[tspath.PathKey]string,
) {
	if lookupFS == nil {
		lookupFS = baseFS
	}
	cs := hostfs.VFSCaseSensitivity(baseFS)
	var failedDiskPaths []string
	var seenDirDiskPaths []string

	for _, fileName := range lookups.failedLookups {
		if fileName == "" {
			continue
		}
		destFailed[hostfs.PathKey(fileName, currentDirectory, cs)] = struct{}{}
		resolved := tspath.NormalizePath(fileName)
		if currentDirectory != "" && !tspath.IsRootedDiskPath(resolved) && !tspath.IsDynamicFileName(resolved) {
			resolved = tspath.ResolvePath(currentDirectory, resolved)
		}
		if tspath.IsRootedDiskPath(resolved) {
			failedDiskPaths = append(failedDiskPaths, resolved)
			canonical := tspath.NormalizePath(config.FreezeFileIdentity(resolved, lookupFS).CanonicalPath)
			if canonical != "" && canonical != resolved {
				destFailed[hostfs.PathKey(canonical, currentDirectory, cs)] = struct{}{}
			}
		}
	}
	for _, fileName := range lookups.seenFiles {
		if fileName == "" {
			continue
		}
		if tspath.GetBaseFileName(fileName) == lintProgramDirectoryWatchName {
			if destSeenDirs == nil {
				continue
			}
			dir := tspath.GetDirectoryPath(tspath.NormalizePath(fileName))
			if dir == "" {
				continue
			}
			if currentDirectory != "" && !tspath.IsRootedDiskPath(dir) && !tspath.IsDynamicFileName(dir) {
				dir = tspath.ResolvePath(currentDirectory, dir)
			}
			destSeenDirs[hostfs.PathKey(dir, currentDirectory, cs)] = struct{}{}
			if tspath.IsRootedDiskPath(dir) {
				seenDirDiskPaths = append(seenDirDiskPaths, dir)
				canonical := canonicalDirectoryForAliasScan(dir, lookupFS)
				if canonical != "" && canonical != dir {
					destSeenDirs[hostfs.PathKey(canonical, currentDirectory, cs)] = struct{}{}
					seenDirDiskPaths = append(seenDirDiskPaths, canonical)
				}
			}
			continue
		}
		if destSeenFiles != nil {
			destSeenFiles[hostfs.PathKey(fileName, currentDirectory, cs)] = struct{}{}
		}
	}
	if destUnresolvedSymlinks != nil && (len(failedDiskPaths) > 0 || len(seenDirDiskPaths) > 0) {
		collectUnresolvedSymlinks(
			failedDiskPaths,
			seenDirDiskPaths,
			lookupFS,
			cs,
			destFailed,
			destUnresolvedSymlinks,
		)
	}
}

// collectUnresolvedSymlinks records broken symlinks encountered during failed
// file lookups or listed directories, plus their resolved os.Readlink targets
// (handling relative and chained symlinks), so creating a non-script target
// later invalidates affected Programs cleanly.
func collectUnresolvedSymlinks(
	failedPaths []string,
	seenDirPaths []string,
	lookupFS vfs.FS,
	cs tspath.CaseSensitivity,
	destFailed map[tspath.PathKey]struct{},
	destLinks map[tspath.PathKey]string,
) {
	recordBrokenSymlink := func(linkPath string) {
		linkKey := hostfs.PathKey(linkPath, "", cs)
		if _, already := destLinks[linkKey]; already {
			return
		}
		destLinks[linkKey] = linkPath
		// Follow relative and chained symlink targets (cycle-guarded).
		cur := linkPath
		visited := map[string]struct{}{cur: {}}
		for range 40 {
			target, err := os.Readlink(filepath.FromSlash(cur))
			if err != nil || target == "" {
				break
			}
			next := target
			if !filepath.IsAbs(next) {
				next = filepath.Join(filepath.FromSlash(tspath.GetDirectoryPath(cur)), next)
			}
			next = tspath.NormalizePath(filepath.Clean(next))
			if !tspath.IsRootedDiskPath(next) {
				break
			}
			destFailed[hostfs.PathKey(next, "", cs)] = struct{}{}
			if canonical := tspath.NormalizePath(config.FreezeFileIdentity(next, lookupFS).CanonicalPath); canonical != "" && canonical != next {
				destFailed[hostfs.PathKey(canonical, "", cs)] = struct{}{}
			}
			if _, seen := visited[next]; seen {
				break
			}
			visited[next] = struct{}{}
			cur = next
		}
	}

	checkedPaths := make(map[string]struct{})
	for _, p := range failedPaths {
		for cur := p; cur != "" && tspath.IsRootedDiskPath(cur); {
			if _, seen := checkedPaths[cur]; seen {
				break
			}
			checkedPaths[cur] = struct{}{}
			info, err := os.Lstat(filepath.FromSlash(cur))
			if err != nil {
				if os.IsNotExist(err) {
					parent := tspath.GetDirectoryPath(cur)
					if parent == cur {
						break
					}
					cur = parent
					continue
				}
				break
			}
			if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				if _, statErr := os.Stat(filepath.FromSlash(cur)); statErr != nil {
					recordBrokenSymlink(cur)
				}
			}
			break
		}
	}

	checkedDirs := make(map[string]struct{}, len(seenDirPaths))
	for _, dir := range seenDirPaths {
		if _, seen := checkedDirs[dir]; seen {
			continue
		}
		checkedDirs[dir] = struct{}{}
		entries, err := os.ReadDir(filepath.FromSlash(dir))
		if err != nil {
			continue
		}
		var workingSymlinks map[string]struct{}
		workingChecked := false
		for _, entry := range entries {
			if entry.Type()&(os.ModeSymlink|os.ModeIrregular) == 0 {
				continue
			}
			if !workingChecked {
				workingChecked = true
				if lookupFS != nil {
					if rootedDir, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
						workingSymlinks = lookupFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromPath(rootedDir)).Symlinks
					}
				}
			}
			if _, working := workingSymlinks[entry.Name()]; working {
				continue
			}
			fullPath := tspath.CombinePaths(dir, entry.Name())
			if _, statErr := os.Stat(filepath.FromSlash(fullPath)); statErr != nil {
				recordBrokenSymlink(fullPath)
			}
		}
	}
}

func hasResolvedUnresolvedSymlink(links map[tspath.PathKey]string, fsys vfs.FS) bool {
	if len(links) == 0 || fsys == nil {
		return false
	}
	for _, symPath := range links {
		if hostfs.VFSStat(fsys, symPath) != nil {
			return true
		}
	}
	return false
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

func (s *lintProgramState) seenDirMatches(parentID *eventPathIdentity) bool {
	if parentID == nil || len(s.seenDirs) == 0 {
		return false
	}
	return matchesProjectRoots(s.root, s.commandLines, parentID, func(key tspath.PathKey) bool {
		_, ok := s.seenDirs[key]
		return ok
	})
}

func (s *lintProgramState) extendedConfigMatches(id *eventPathIdentity) bool {
	if len(s.extendedConfigs) == 0 {
		return false
	}
	return matchesProjectRoots(s.root, s.commandLines, id, func(key tspath.PathKey) bool {
		_, ok := s.extendedConfigs[key]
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
	if fsys == nil {
		return dir
	}
	if canonical := hostfs.VFSRealpath(fsys, dir); canonical != "" {
		canonical = tspath.NormalizePath(canonical)
		if canonical != dir || hostfs.VFSStat(fsys, dir) != nil {
			return canonical
		}
	}
	// Missing overlay-only directory: resolve via nearest existing ancestor,
	// preserving config.FreezeFileIdentity semantics.
	return config.FreezeFileIdentity(tspath.CombinePaths(dir, "_"), fsys).CanonicalParentPath
}

func (s *lintProgramState) recordAliasedSources(lookupFS vfs.FS, baseFS vfs.FS) {
	if s.program == nil {
		return
	}
	if lookupFS == nil {
		lookupFS = baseFS
	}
	sourceFiles := s.program.GetSourceFiles()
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

	seenPhysical := make(map[tspath.PathKey]struct{}, len(sourceFiles))
	var aliased map[tspath.PathKey]tspath.PathKey
	var aliasedPhysical map[tspath.PathKey]struct{}
	addAliasedPhysical := func(key tspath.PathKey) {
		if aliasedPhysical == nil {
			aliasedPhysical = make(map[tspath.PathKey]struct{})
		}
		aliasedPhysical[key] = struct{}{}
	}
	for _, sf := range sourceFiles {
		lexical := tspath.NormalizePath(sf.FileName().AsString())
		if bundled.IsBundled(lexical) || !tspath.IsRootedDiskPath(lexical) {
			continue
		}
		var canonical string
		if s.overlayFS != nil {
			pathID := lspLexicalPathID(lexical, caseSensitive)
			if pathID == s.overlayFS.lexicalPathID || pathID == s.overlayFS.canonicalPathID {
				canonical = s.overlayFS.canonicalPath
			}
		}
		if canonical == "" {
			dir := tspath.GetDirectoryPath(lexical)
			base := tspath.GetBaseFileName(lexical)
			canonicalDir, ok := canonicalDirs[dir]
			if !ok {
				canonicalDir = canonicalDirectoryForAliasScan(dir, lookupFS)
				canonicalDirs[dir] = canonicalDir
			}
			candidate := tspath.CombinePaths(canonicalDir, base)
			canonical = candidate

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
	}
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
		root:               state.root,
		commandLines:       state.commandLines,
		sourcePaths:        make(map[tspath.PathKey]struct{}),
		failedLookups:      maps.Clone(state.failedLookups),
		seenDirs:           maps.Clone(state.seenDirs),
		extendedConfigs:    maps.Clone(state.extendedConfigs),
		unresolvedSymlinks: maps.Clone(state.unresolvedSymlinks),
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

func (d *evictedProgramDeps) matchesSeenDir(parentID *eventPathIdentity) bool {
	if d == nil || parentID == nil || len(d.seenDirs) == 0 {
		return false
	}
	return matchesProjectRoots(d.root, d.commandLines, parentID, func(key tspath.PathKey) bool {
		_, ok := d.seenDirs[key]
		return ok
	})
}

func (d *evictedProgramDeps) matchesExtendedConfig(id *eventPathIdentity) bool {
	if d == nil || len(d.extendedConfigs) == 0 {
		return false
	}
	return matchesProjectRoots(d.root, d.commandLines, id, func(key tspath.PathKey) bool {
		_, ok := d.extendedConfigs[key]
		return ok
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
