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

func (coordinator *discoveryCoordinator) walkDirectories(roots []discoveryWalkNode, discoverConfigs bool) error {
	queue := append([]discoveryWalkNode(nil), roots...)
	for len(queue) > 0 {
		if err := coordinator.ctx.Err(); err != nil {
			return err
		}
		sort.Slice(queue, func(i, j int) bool { return queue[i].directory < queue[j].directory })
		for _, node := range queue {
			if _, exists := coordinator.physicalDirectories[node.directory]; !exists {
				coordinator.physicalDirectories[node.directory] = node.canonicalDirectory
			}
		}
		var next []discoveryWalkNode
		var suspended []suspendedDiscoveryNode
		var candidates []configCandidate
		results := coordinator.processWalkFrontier(queue, discoverConfigs)
		// Results are indexed by the already-sorted frontier. Merging on this
		// goroutine keeps catalog state, stats, and loader batches deterministic
		// regardless of worker completion order.
		for index, result := range results {
			if result.err != nil {
				return result.err
			}
			coordinator.walkStats.directoriesVisited += result.directoriesVisited
			coordinator.walkStats.directoriesPruned += result.directoriesPruned
			if result.configFailed {
				coordinator.targetConfigFailure = true
			}
			for _, file := range result.files {
				coordinator.reachableFiles[file] = true
			}
			if result.candidateToAdopt != nil {
				if err := coordinator.adoptCandidate(result.candidateToAdopt, false); err != nil {
					return err
				}
				candidate := result.candidateToAdopt.candidate
				coordinator.draft.addDirectory(candidate.directory, rslintconfig.DirectoryIdentity{
					LexicalPath: candidate.directory, CanonicalPath: candidate.physicalDirectory,
				}, queue[index].recursive)
			}
			next = append(next, result.children...)
			if result.pending != nil {
				suspended = append(suspended, *result.pending)
				candidates = append(candidates, result.pending.candidate)
			}
		}
		if len(candidates) > 0 {
			if err := coordinator.modules.loadCandidates(candidates); err != nil {
				return err
			}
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
		}
		// Overlapping requested roots are intentionally independent routes. The
		// same lexical directory can carry inherited Git state on one route and
		// explicit-root reachability on another, so directory-only deduplication
		// would be incorrect.
		queue = next
	}
	return nil
}

func (coordinator *discoveryCoordinator) processWalkFrontier(nodes []discoveryWalkNode, discoverConfigs bool) []discoveryWalkResult {
	results := make([]discoveryWalkResult, len(nodes))
	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	if coordinator.request.SingleThreaded {
		workers = 1
	}
	if workers > len(nodes) {
		workers = len(nodes)
	}
	if workers <= 1 {
		for index, node := range nodes {
			results[index] = coordinator.processWalkNode(node, discoverConfigs)
		}
		return results
	}

	jobs := make(chan int)
	var waitGroup sync.WaitGroup
	waitGroup.Add(workers)
	for range workers {
		go func() {
			defer waitGroup.Done()
			for index := range jobs {
				results[index] = coordinator.processWalkNode(nodes[index], discoverConfigs)
			}
		}()
	}
	for index := range nodes {
		jobs <- index
	}
	close(jobs)
	waitGroup.Wait()
	return results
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
