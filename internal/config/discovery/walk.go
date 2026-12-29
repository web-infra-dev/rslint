package discovery

import (
	"runtime"
	"slices"
	"sort"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/gitignore"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type discoveryWalkNode struct {
	directory          string
	canonicalDirectory string
	ownerDir           string
	ownerPath          string
	ignoreMatcher      rslintconfig.GlobalIgnoreMatcher
	configReachable    bool
	configFailed       bool
	gitEntryBlocked    bool
	gitCursor          gitignore.Cursor
	targets            *discoveryTargetTrie
	recursive          bool
	ignoreBlockChecked bool
	pendingGitMarker   bool
	prefetchedEntries  *hostfs.AccessibleDirectoryEntries
}
type suspendedDiscoveryNode struct {
	node      discoveryWalkNode
	candidate configCandidate
}

type discoveryWalkResult struct {
	children           []discoveryWalkNode
	files              []string
	pending            *suspendedDiscoveryNode
	candidateToAdopt   *configLoadState
	configFailed       bool
	directoriesVisited int
	directoriesPruned  int
	err                error
}
type discoveryWalkStats struct {
	directoriesVisited int
	directoriesPruned  int
}

type visitedDirectory struct {
	directory string
	canonical string
}

type adoptedConfigCandidate struct {
	state     *configLoadState
	directory string
	recursive bool
}

type discoveryWorkerState struct {
	visitedDirs        []visitedDirectory
	adopted            []adoptedConfigCandidate
	suspended          []suspendedDiscoveryNode
	files              []string
	directoriesVisited int
	directoriesPruned  int
	configFailed       bool
	err                error
}

// discoveryWalkPool is a persistent fixed-size worker pool that processes
// directory trees wave by wave without spawning or tearing down goroutines per
// depth. Workers descend freely across subdirectories and only pause a subtree
// when an unloaded config candidate is discovered; once every reachable node in
// the wave finishes, the coordinator deterministically merges state, loads all
// suspended candidates in one batch, and feeds the resumed nodes into the next
// wave on the same workers.
type discoveryWalkPool struct {
	mu       sync.Mutex
	workCond *sync.Cond
	doneCond *sync.Cond
	queue    []discoveryWalkNode
	pending  int
	closed   bool
	workers  int
	wg       sync.WaitGroup
}

func newDiscoveryWalkPool(workers int) *discoveryWalkPool {
	if workers < 1 {
		workers = 1
	}
	p := &discoveryWalkPool{workers: workers}
	p.workCond = sync.NewCond(&p.mu)
	p.doneCond = sync.NewCond(&p.mu)
	return p
}

func (p *discoveryWalkPool) start(runNode func(workerID int, node discoveryWalkNode) []discoveryWalkNode) {
	if p.workers <= 1 {
		return
	}
	p.wg.Add(p.workers)
	for workerID := range p.workers {
		go func(id int) {
			defer p.wg.Done()
			for {
				p.mu.Lock()
				for len(p.queue) == 0 && !p.closed {
					p.workCond.Wait()
				}
				if p.closed {
					p.mu.Unlock()
					return
				}
				n := len(p.queue) - 1
				node := p.queue[n]
				p.queue[n] = discoveryWalkNode{}
				p.queue = p.queue[:n]
				p.mu.Unlock()

				children := runNode(id, node)

				p.mu.Lock()
				if len(children) > 0 {
					p.queue = append(p.queue, children...)
					p.pending += len(children)
				}
				p.pending--
				if p.pending == 0 {
					p.doneCond.Signal()
				} else if len(children) > 0 {
					if len(children) == 1 {
						p.workCond.Signal()
					} else {
						p.workCond.Broadcast()
					}
				}
				p.mu.Unlock()
			}
		}(workerID)
	}
}

func (p *discoveryWalkPool) runWave(
	nodes []discoveryWalkNode,
	runNode func(workerID int, node discoveryWalkNode) []discoveryWalkNode,
) {
	if len(nodes) == 0 {
		return
	}
	if p.workers <= 1 {
		stack := make([]discoveryWalkNode, 0, len(nodes))
		for i := len(nodes) - 1; i >= 0; i-- {
			stack = append(stack, nodes[i])
		}
		for len(stack) > 0 {
			n := len(stack) - 1
			node := stack[n]
			stack[n] = discoveryWalkNode{}
			stack = stack[:n]
			children := runNode(0, node)
			for i := len(children) - 1; i >= 0; i-- {
				stack = append(stack, children[i])
			}
		}
		return
	}
	p.mu.Lock()
	for i := len(nodes) - 1; i >= 0; i-- {
		p.queue = append(p.queue, nodes[i])
	}
	p.pending += len(nodes)
	if len(nodes) == 1 {
		p.workCond.Signal()
	} else {
		p.workCond.Broadcast()
	}
	for p.pending > 0 {
		p.doneCond.Wait()
	}
	p.mu.Unlock()
}

func (p *discoveryWalkPool) close() {
	if p.workers <= 1 {
		return
	}
	p.mu.Lock()
	p.closed = true
	p.workCond.Broadcast()
	p.mu.Unlock()
	p.wg.Wait()
}

func (coordinator *discoveryCoordinator) walkDirectories(roots []discoveryWalkNode, discoverConfigs bool) error {
	if len(roots) == 0 {
		return nil
	}

	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	if coordinator.request.SingleThreaded {
		workers = 1
	}

	workerStates := make([]discoveryWorkerState, workers)
	runNode := func(workerID int, node discoveryWalkNode) []discoveryWalkNode {
		st := &workerStates[workerID]
		st.visitedDirs = append(st.visitedDirs, visitedDirectory{
			directory: node.directory,
			canonical: node.canonicalDirectory,
		})
		result := coordinator.processWalkNode(node, discoverConfigs)
		if result.err != nil {
			if st.err == nil {
				st.err = result.err
			}
			return nil
		}
		st.directoriesVisited += result.directoriesVisited
		st.directoriesPruned += result.directoriesPruned
		if result.configFailed {
			st.configFailed = true
		}
		if len(result.files) > 0 {
			st.files = append(st.files, result.files...)
		}
		if result.candidateToAdopt != nil {
			st.adopted = append(st.adopted, adoptedConfigCandidate{
				state:     result.candidateToAdopt,
				directory: node.directory,
				recursive: node.recursive,
			})
		}
		if result.pending != nil {
			st.suspended = append(st.suspended, *result.pending)
			return nil
		}
		return result.children
	}

	pool := newDiscoveryWalkPool(workers)
	pool.start(runNode)
	defer pool.close()

	wave := append([]discoveryWalkNode(nil), roots...)
	sort.Slice(wave, func(i, j int) bool { return wave[i].directory < wave[j].directory })

	for len(wave) > 0 {
		if err := coordinator.ctx.Err(); err != nil {
			return err
		}
		pool.runWave(wave, runNode)

		var firstErr error
		var adopted []adoptedConfigCandidate
		var suspended []suspendedDiscoveryNode
		newPhysical := make(map[string]string)

		for i := range workerStates {
			st := &workerStates[i]
			if st.err != nil && firstErr == nil {
				firstErr = st.err
			}
			for _, visited := range st.visitedDirs {
				if _, exists := coordinator.physicalDirectories[visited.directory]; !exists {
					if prev, seen := newPhysical[visited.directory]; !seen || visited.canonical < prev {
						newPhysical[visited.directory] = visited.canonical
					}
				}
			}
			coordinator.walkStats.directoriesVisited += st.directoriesVisited
			coordinator.walkStats.directoriesPruned += st.directoriesPruned
			if st.configFailed {
				coordinator.targetConfigFailure = true
			}
			for _, file := range st.files {
				coordinator.reachableFiles[file] = true
			}
			adopted = append(adopted, st.adopted...)
			suspended = append(suspended, st.suspended...)

			st.visitedDirs = st.visitedDirs[:0]
			st.adopted = st.adopted[:0]
			st.suspended = st.suspended[:0]
			st.files = st.files[:0]
			st.directoriesVisited = 0
			st.directoriesPruned = 0
			st.configFailed = false
			st.err = nil
		}
		for dir, canonical := range newPhysical {
			coordinator.physicalDirectories[dir] = canonical
		}
		if firstErr != nil {
			return firstErr
		}

		if len(adopted) > 1 {
			sort.Slice(adopted, func(i, j int) bool {
				if adopted[i].directory != adopted[j].directory {
					return adopted[i].directory < adopted[j].directory
				}
				if adopted[i].state.candidate.path != adopted[j].state.candidate.path {
					return adopted[i].state.candidate.path < adopted[j].state.candidate.path
				}
				return !adopted[i].recursive && adopted[j].recursive
			})
		}
		for _, item := range adopted {
			if err := coordinator.adoptCandidate(item.state, false); err != nil {
				return err
			}
			candidate := item.state.candidate
			coordinator.draft.addDirectory(candidate.directory, rslintconfig.DirectoryIdentity{
				LexicalPath: candidate.directory, CanonicalPath: candidate.physicalDirectory,
			}, item.recursive)
		}

		if len(suspended) == 0 {
			return nil
		}

		// Sort suspended nodes deterministically so module-loader batch ordering
		// and catalog adoption remain independent of worker completion order.
		if len(suspended) > 1 {
			sort.Slice(suspended, func(i, j int) bool {
				if suspended[i].node.directory != suspended[j].node.directory {
					return suspended[i].node.directory < suspended[j].node.directory
				}
				if suspended[i].candidate.path != suspended[j].candidate.path {
					return suspended[i].candidate.path < suspended[j].candidate.path
				}
				return !suspended[i].node.recursive && suspended[j].node.recursive
			})
		}
		candidates := make([]configCandidate, len(suspended))
		for i, item := range suspended {
			candidates[i] = item.candidate
		}
		if err := coordinator.modules.loadCandidates(candidates); err != nil {
			return err
		}

		// Overlapping requested roots are intentionally independent routes. The
		// same lexical directory can carry inherited Git state on one route and
		// explicit-root reachability on another, so directory-only deduplication
		// would be incorrect.
		next := make([]discoveryWalkNode, 0, len(suspended))
		for _, item := range suspended {
			state := coordinator.modules.state(item.candidate.path)
			if state != nil && state.failure == nil {
				if err := coordinator.adoptCandidate(state, false); err != nil {
					return err
				}
				coordinator.draft.addDirectory(state.candidate.directory, rslintconfig.DirectoryIdentity{
					LexicalPath: state.candidate.directory, CanonicalPath: state.candidate.physicalDirectory,
				}, item.node.recursive)
				item.node.ownerDir = state.candidate.directory
				item.node.ownerPath = state.candidate.path
				item.node.ignoreMatcher = state.ignoreMatcher
				item.node.configFailed = false
				item.node.ignoreBlockChecked = false
			} else if state != nil && state.failure != nil {
				item.node.configFailed = true
				item.node.ignoreBlockChecked = true
			}
			next = append(next, item.node)
		}
		wave = next
	}
	return nil
}

func (coordinator *discoveryCoordinator) processWalkNode(node discoveryWalkNode, discoverConfigs bool) discoveryWalkResult {
	if err := coordinator.ctx.Err(); err != nil {
		return discoveryWalkResult{err: err}
	}
	result := discoveryWalkResult{}
	walkGovernsFailure := node.targets == nil || node.recursive
	recordPrunedFailure := func(targets *discoveryTargetTrie) {
		if node.configFailed && (walkGovernsFailure || (targets != nil && targets.hasScannedSubtree)) {
			result.configFailed = true
		}
	}
	if !node.ignoreBlockChecked && node.ignoreMatcher.BlocksDirectory(node.directory, node.canonicalDirectory) {
		result.directoriesPruned = 1
		recordPrunedFailure(node.targets)
		return result
	}

	walkTargets := node.targets
	needConfigCheck := discoverConfigs &&
		node.configReachable &&
		rslintconfig.ExactPathID(node.directory) != rslintconfig.ExactPathID(node.ownerDir)
	willExpandChildren := walkTargets == nil || len(walkTargets.children) > 0 || node.recursive

	// Read directory entries once per non-pruned directory so .git marker,
	// rslint.config.*, .gitignore, and child-directory enumeration share one
	// VFSGetAccessibleEntries call. Skip speculative reads for Git-blocked
	// roots that cannot reopen descendants (they must not be expanded).
	var entries hostfs.AccessibleDirectoryEntries
	hasEntries := false
	if node.prefetchedEntries != nil {
		entries = *node.prefetchedEntries
		node.prefetchedEntries = nil
		hasEntries = true
	} else {
		gitAlreadyPrunable := !node.pendingGitMarker &&
			(node.gitEntryBlocked || !node.gitCursor.SourceReachable()) &&
			!node.ignoreMatcher.MayReopenGitDescendants(node.directory, node.canonicalDirectory)
		if !gitAlreadyPrunable && (willExpandChildren || needConfigCheck || node.pendingGitMarker) {
			entries = hostfs.VFSGetAccessibleEntriesWithCompleteness(coordinator.fs, node.canonicalDirectory)
			hasEntries = true
		}
	}

	if node.pendingGitMarker {
		if hasEntries {
			node.gitCursor = coordinator.git.ResolveMarkerWithEntries(node.gitCursor, node.canonicalDirectory, entries)
		} else {
			node.gitCursor = coordinator.git.ResolveMarker(node.gitCursor, node.canonicalDirectory)
		}
		node.pendingGitMarker = false
	}

	if needConfigCheck {
		var candidate configCandidate
		var found bool
		if hasEntries {
			candidate, found = coordinator.findCandidateForOwnerWithEntries(
				node.directory,
				node.ownerPath,
				node.canonicalDirectory,
				entries,
			)
		} else {
			candidate, found = coordinator.findCandidateForOwner(
				node.directory,
				node.ownerPath,
				node.canonicalDirectory,
			)
		}
		if found {
			state := coordinator.modules.state(candidate.path)
			if state == nil {
				if hasEntries {
					entriesCopy := entries
					node.prefetchedEntries = &entriesCopy
				}
				result.pending = &suspendedDiscoveryNode{node: node, candidate: candidate}
				return result
			}
			if state.failure == nil {
				result.candidateToAdopt = state
				node.ownerDir = state.candidate.directory
				node.ownerPath = state.candidate.path
				node.ignoreMatcher = state.ignoreMatcher
				node.configFailed = false
			} else {
				node.configFailed = true
			}
		}
	}
	if node.configFailed && walkGovernsFailure {
		result.configFailed = true
	}
	result.directoriesVisited = 1
	if hasEntries {
		node.gitCursor = coordinator.git.ObserveWithEntries(node.gitCursor, node.canonicalDirectory, entries)
	} else {
		node.gitCursor = coordinator.git.Observe(node.gitCursor, node.canonicalDirectory)
	}
	node.gitEntryBlocked = node.gitEntryBlocked || !node.gitCursor.SourceReachable()
	// A supplied directory may select its own config while remaining a raw Git
	// traversal boundary. That ownership exception does not authorize searching
	// its hidden children for another repository.
	if node.gitEntryBlocked && !node.ignoreMatcher.MayReopenGitDescendants(node.directory, node.canonicalDirectory) {
		result.directoriesPruned = 1
		recordPrunedFailure(node.targets)
		return result
	}
	if walkTargets != nil {
		if node.configFailed && walkTargets.hasScannedFiles {
			result.configFailed = true
		}
		for _, file := range walkTargets.files {
			if !node.gitEntryBlocked || node.ignoreMatcher.ReopensGitignoredFile(*file) {
				result.files = append(result.files, file.Path)
			}
		}
	}
	if !willExpandChildren {
		return result
	}

	if !hasEntries {
		entries.Entries = hostfs.VFSGetAccessibleEntries(coordinator.fs, node.canonicalDirectory)
	}
	directories := entries.Directories
	if len(directories) > 1 && !slices.IsSorted(directories) {
		directories = append([]string(nil), directories...)
		sort.Strings(directories)
	}
	parentRealPath := ""
	if entries.Symlinks == nil && len(directories) > 0 {
		parentRealPath = node.canonicalDirectory
	}
	useCaseSensitive := hostfs.VFSCaseSensitive(coordinator.fs)
	children := make([]discoveryWalkNode, 0, len(directories))
	for _, name := range directories {
		var childTargets *discoveryTargetTrie
		if walkTargets != nil {
			childTargets = walkTargets.child(name, useCaseSensitive)
			if childTargets == nil && !node.recursive {
				continue
			}
		}
		if rslintconfig.IsDefaultExcludedPath(name, "", useCaseSensitive) {
			continue
		}
		if child, ok := coordinator.resolveWalkChild(node, name, parentRealPath, entries.Entries, childTargets, &result); ok {
			children = append(children, child)
		} else {
			recordPrunedFailure(childTargets)
		}
	}
	result.children = children
	return result
}

func (coordinator *discoveryCoordinator) resolveWalkChild(
	node discoveryWalkNode,
	name string,
	parentRealPath string,
	entries vfs.Entries,
	childTargets *discoveryTargetTrie,
	result *discoveryWalkResult,
) (discoveryWalkNode, bool) {
	if isSymlinkDirectoryChild(coordinator.fs, node.canonicalDirectory, parentRealPath, name, entries) {
		return discoveryWalkNode{}, false
	}
	child := tspath.CombinePaths(node.directory, name)
	canonicalChild := ""
	if node.canonicalDirectory != "" {
		canonicalChild = tspath.CombinePaths(node.canonicalDirectory, name)
	}
	if node.ignoreMatcher.BlocksDirectory(child, canonicalChild) {
		result.directoriesPruned++
		return discoveryWalkNode{}, false
	}
	nextCursor, entryBlocked := coordinator.git.EnterWithoutMarker(node.gitCursor, canonicalChild)
	gitBlocked := node.gitEntryBlocked || entryBlocked
	childConfigReachable := !gitBlocked || node.ignoreMatcher.ReopensDirectoryNode(child, canonicalChild)
	if gitBlocked && !node.ignoreMatcher.MayReopenGitDescendants(child, canonicalChild) {
		result.directoriesPruned++
		return discoveryWalkNode{}, false
	}
	return discoveryWalkNode{
		directory:          child,
		canonicalDirectory: canonicalChild,
		ownerDir:           node.ownerDir,
		ownerPath:          node.ownerPath,
		ignoreMatcher:      node.ignoreMatcher,
		configReachable:    childConfigReachable,
		configFailed:       node.configFailed,
		gitEntryBlocked:    gitBlocked && !childConfigReachable,
		gitCursor:          nextCursor,
		targets:            childTargets,
		recursive:          node.recursive,
		ignoreBlockChecked: true,
		pendingGitMarker:   true,
	}, true
}

func (coordinator *discoveryCoordinator) isGloballyIgnoredDirectory(ownerPath string, directory string, canonicalDirectory string) bool {
	matcher, ok := coordinator.modules.globalIgnoreMatcher(ownerPath)
	return ok && matcher.BlocksDirectory(directory, canonicalDirectory)
}

func (coordinator *discoveryCoordinator) reopensGitignoredDirectory(ownerPath string, directory string, canonicalDirectory string) bool {
	matcher, ok := coordinator.modules.globalIgnoreMatcher(ownerPath)
	return ok && matcher.ReopensDirectoryNode(directory, canonicalDirectory)
}

func (coordinator *discoveryCoordinator) isGloballyIgnoredCandidate(ownerPath string, candidate rslintconfig.PathIdentity) bool {
	matcher, ok := coordinator.modules.globalIgnoreMatcher(ownerPath)
	return ok && matcher.IgnoresFile(candidate)
}
