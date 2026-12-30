package no_cycle

import (
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	graph_utils "github.com/web-infra-dev/rslint/internal/utils/graph"
)

// This file owns the rule's dependency graph: how one is built from the
// effective source set's detached module edges, and every question the rule
// asks of it — including the search, which is a property of the graph rather
// than of the file that started it. no_cycle.go holds what is left: option
// parsing, the per-file entry point, and the message.

// graphKey identifies one shape of the dependency graph. The edges themselves
// come from Program's generic module graph, so only what turns an edge into a
// graph edge belongs here. For searches using this graph, maxDepth bounds the
// search rather than changing its edges.
type graphKey struct {
	settings           string
	referenceKinds     program.ModuleReferenceKinds
	ignoreExternal     bool
	allowUnsafeDynamic bool
}

// moduleNode holds one file's detached edges together with the dense targets
// they resolve to. Both are derived from the file's syntax and resolution, so
// the whole node is a property of the universe generation and retains zero
// *ast.SourceFile or *ast.Node pointers.
type moduleNode struct {
	edges []program.ModuleEdge
	// edge[i] is the node that edges[i] points at, or -1 when the reference is
	// type-only, unresolved, or excluded by ignoreExternal.
	edge []int32
	// expand[i] is edge[i] with the targets allowUnsafeDynamicCyclicDependency
	// withholds cleared. It is the edge set detectCycle walks; when the option
	// is off it is edge itself.
	expand []int32
}

const (
	nodeUnclaimed uint32 = iota
	nodePopulating
	nodePopulated
)

const (
	nodeExclusionUnknown uint32 = iota
	nodeIncluded
	nodeExcluded
)

type moduleGraph struct {
	nodes []moduleNode
	index map[tspath.PathKey]int32
	// group[i] is i's strongly connected component over edge — over the whole
	// edge set, never over the smaller expand. A reference can only close a
	// cycle when its target reaches the importer again, which puts the two in
	// one group, so a file whose every target sits in another group needs no
	// search at all.
	//
	// Unexplored nodes have group[i] == 0. Multi-node SCCs and singletons with
	// a self-loop receive a unique positive ID (> 0). Acyclic singleton SCCs
	// (len(members) == 1 with no self-loop) receive a unique negative ID (< 0),
	// preserving exact SCC partition identity while letting hasCyclicCandidate,
	// isReportCandidate, and detectCycle reject acyclic singletons in O(1)
	// without scanning their outgoing edges.
	//
	// Computing the groups over the larger of the two edge sets is what lets
	// detectCycle confine itself to one group under either configuration: a
	// route walked over expand is also a route over edge, so its every file
	// both reaches the importer and is reached from it, which is what sharing
	// its group means. A group can therefore hold files no expand route
	// reaches, but never miss one that a route does.
	group []int32

	// explored[i] becomes true only after node i and every node reachable from
	// it over edge have had their nodes[v] and group[v] finalized. Once
	// explored[i].Load() observes true, callers inspect i's reachable subgraph
	// without acquiring mu.
	explored []atomic.Bool

	// nodeState and nodeOnce coordinate lock-free cooperative population of
	// nodes[i] before Tarjan acquires mu. A worker claiming nodeState[i] via
	// nodeUnclaimed->nodePopulating calls ensureNodePopulated, which populates
	// nodes[i] inside nodeOnce[i].Do and publishes nodePopulated. Observing
	// nodePopulated (or returning from ensureNodePopulated) establishes a
	// happens-before edge to the completed immutable nodes[i].
	nodeState []atomic.Uint32
	nodeOnce  []sync.Once

	// settings, ignoreExternal, and excluded lazily evaluate fileIsExcluded on
	// demand for visited targets rather than scanning every file in the
	// universe upfront in newModuleGraph.
	settings       *import_utils.ModuleSettings
	excluded       []atomic.Uint32
	referenceKinds program.ModuleReferenceKinds
	ignoreExternal bool

	allowUnsafeDynamic bool

	mu        sync.Mutex
	nextGroup int32
}

const (
	maxPooledTarjanNodes      = 65536
	maxPooledTarjanMapEntries = 4096
)

// tarjanScratch holds transient per-search buffers for iterative Tarjan SCC
// exploration. Keeping these buffers in a pool instead of on moduleGraph
// ensures the cached graph retains only finalized component IDs, even when
// unreferenced files (such as ambient declarations) are never visited.
//
// Projects up to maxPooledTarjanNodes use a pooled dense visitIndex slice for
// direct O(1) indexing; larger projects switch to a sparse visitMap so each
// search allocates proportionally to the nodes it actually visits instead of
// allocating a full-program visit slice per search.
type tarjanScratch struct {
	visitIndex []int32
	visitMap   map[int32]int32
	component  []int32
	pending    []groupFrame
	touched    []int32
	useMap     bool
}

var tarjanScratchPool sync.Pool

func acquireTarjanScratch(count int) *tarjanScratch {
	s, _ := tarjanScratchPool.Get().(*tarjanScratch)
	if s == nil {
		s = &tarjanScratch{}
	}
	s.prepare(count)
	return s
}

func (s *tarjanScratch) prepare(count int) {
	if count > maxPooledTarjanNodes {
		s.useMap = true
		if s.visitMap == nil {
			s.visitMap = make(map[int32]int32, 16)
		}
		return
	}
	s.useMap = false
	if cap(s.visitIndex) < count {
		s.visitIndex = make([]int32, count)
	} else {
		s.visitIndex = s.visitIndex[:count]
	}
}

func (s *tarjanScratch) getVisitIndex(node int32) int32 {
	if s.useMap {
		return s.visitMap[node]
	}
	return s.visitIndex[node]
}

func (s *tarjanScratch) setVisitIndex(node, index int32) {
	if s.useMap {
		s.visitMap[node] = index
		return
	}
	s.touched = append(s.touched, node)
	s.visitIndex[node] = index
}

func (s *tarjanScratch) reset() {
	if s.useMap {
		if len(s.visitMap) > maxPooledTarjanMapEntries {
			s.visitMap = nil
		} else {
			clear(s.visitMap)
		}
		s.useMap = false
	} else {
		for _, node := range s.touched {
			s.visitIndex[node] = 0
		}
		s.touched = s.touched[:0]
	}
	s.component = s.component[:0]
	s.pending = s.pending[:0]
}

func releaseTarjanScratch(s *tarjanScratch) {
	if cap(s.visitIndex) > maxPooledTarjanNodes {
		s.visitIndex = nil
	}
	if cap(s.component) > maxPooledTarjanNodes {
		s.component = nil
	}
	if cap(s.pending) > maxPooledTarjanNodes {
		s.pending = nil
	}
	if cap(s.touched) > maxPooledTarjanNodes {
		s.touched = nil
	}
	tarjanScratchPool.Put(s)
}

type directTargetsKey struct {
	pathKey tspath.PathKey
	kinds   program.ModuleReferenceKinds
}

type directCyclesKey struct {
	pathKey        tspath.PathKey
	kinds          program.ModuleReferenceKinds
	settings       string
	ignoreExternal bool
}

type directCycle struct {
	refIndex      int
	targetPathKey tspath.PathKey
	dynamic       bool
	dynamicBack   bool
}

// directCyclesFor answers maxDepth: 1 without constructing the whole graph.
// At that depth the search only visits the initial target, so a report needs
// a direct edge back to self, which also proves the two share a component.
// Cache both positive and empty answers to avoid rescanning a high-degree
// file on later lint passes. Keep source order and duplicates for reporting.
func directCyclesFor(
	ctx rule.RuleContext,
	sourceGraph program.ModuleGraph,
	settings *import_utils.ModuleSettings,
	opts ruleOptions,
	edges []program.ModuleEdge,
) []directCycle {
	self := ctx.SourceFile.PathKey()
	selfFileName := ctx.SourceFile.FileName().AsString()
	key := directCyclesKey{pathKey: self, kinds: opts.referenceKinds, settings: settings.Key(), ignoreExternal: opts.ignoreExternal}
	return program.CachedByUniverse(program.FromContext(&ctx), key, func() []directCycle {
		if fileIsExcluded(settings, opts, selfFileName) {
			return nil
		}
		var cycles []directCycle
		type backEdge struct{ dynamic, found bool }
		checked := make(map[tspath.PathKey]backEdge)
		for i := range edges {
			edge := &edges[i]
			if edge.TypeOnly || edge.TargetPathKey == "" || edge.TargetPathKey == self || !import_utils.HasAuthoredModuleAttributes(edge.Attributes) {
				continue
			}
			back, known := checked[edge.TargetPathKey]
			if !known {
				// An excluded target cannot close a cycle. Avoid collecting its
				// references, especially for large external export files.
				if !fileIsExcluded(settings, opts, edge.ResolvedPath) {
					targets := directTargetsFor(ctx, sourceGraph, edge.TargetPathKey, opts.referenceKinds)
					back.dynamic, back.found = targets[self]
				}
				checked[edge.TargetPathKey] = back
			}
			if back.found {
				cycles = append(cycles, directCycle{
					refIndex:      i,
					targetPathKey: edge.TargetPathKey,
					dynamic:       edge.Dynamic(),
					dynamicBack:   back.dynamic,
				})
			}
		}
		return cycles
	})
}

// directTargetsFor indexes a file only when a depth-one search reaches it.
// Sharing this set avoids repeatedly scanning a high-degree target for each
// of its importers. The value records whether any runtime reference to a
// target is dynamic: the unsafe option withholds that target's static edges
// too. This set does not apply settings or unsafe, so its key only needs the
// selected syntax kinds. Neither cache retains a Program or SourceFile.
func directTargetsFor(
	ctx rule.RuleContext,
	sourceGraph program.ModuleGraph,
	pathKey tspath.PathKey,
	kinds program.ModuleReferenceKinds,
) map[tspath.PathKey]bool {
	return program.CachedByUniverse(program.FromContext(&ctx), directTargetsKey{pathKey: pathKey, kinds: kinds}, func() map[tspath.PathKey]bool {
		var targets map[tspath.PathKey]bool
		edges := sourceGraph.FileReferences(pathKey, kinds)
		for i := range edges {
			edge := &edges[i]
			if edge.TypeOnly || edge.TargetPathKey == "" || !import_utils.HasAuthoredModuleAttributes(edge.Attributes) {
				continue
			}
			if targets == nil {
				targets = make(map[tspath.PathKey]bool)
			}
			targets[edge.TargetPathKey] = targets[edge.TargetPathKey] || edge.Dynamic()
		}
		return targets
	})
}

// moduleGraphFor returns the universe's dependency graph for these options,
// initializing its file index on the first file that asks for it.
// Individual nodes and their strongly connected components are populated
// on demand by ensureExplored.
func moduleGraphFor(ctx rule.RuleContext, sourceGraph program.ModuleGraph, settings *import_utils.ModuleSettings, opts ruleOptions) *moduleGraph {
	key := graphKey{
		settings:           settings.Key(),
		referenceKinds:     opts.referenceKinds,
		ignoreExternal:     opts.ignoreExternal,
		allowUnsafeDynamic: opts.allowUnsafeDynamicCyclicDependency,
	}
	return program.CachedByUniverse(program.FromContext(&ctx), key, func() *moduleGraph {
		return newModuleGraph(sourceGraph, settings, opts)
	})
}

func newModuleGraph(sourceGraph program.ModuleGraph, settings *import_utils.ModuleSettings, opts ruleOptions) *moduleGraph {
	files := sourceGraph.UniverseFiles()
	count := len(files)
	graph := &moduleGraph{
		nodes:              make([]moduleNode, count),
		index:              make(map[tspath.PathKey]int32, count),
		group:              make([]int32, count),
		explored:           make([]atomic.Bool, count),
		nodeState:          make([]atomic.Uint32, count),
		nodeOnce:           make([]sync.Once, count),
		settings:           settings,
		excluded:           make([]atomic.Uint32, count),
		referenceKinds:     opts.referenceKinds,
		ignoreExternal:     opts.ignoreExternal,
		allowUnsafeDynamic: opts.allowUnsafeDynamicCyclicDependency,
		nextGroup:          1,
	}
	for i, file := range files {
		if file.PathKey == "" {
			continue
		}
		graph.index[file.PathKey] = int32(i)
	}
	return graph
}

func (graph *moduleGraph) isNodeExcluded(nodeIdx int32, fileName string) bool {
	if graph.settings == nil || nodeIdx < 0 || int(nodeIdx) >= len(graph.excluded) {
		return false
	}
	switch graph.excluded[nodeIdx].Load() {
	case nodeIncluded:
		return false
	case nodeExcluded:
		return true
	}
	if isFileExcluded(graph.settings, graph.ignoreExternal, fileName) {
		graph.excluded[nodeIdx].Store(nodeExcluded)
		return true
	}
	graph.excluded[nodeIdx].Store(nodeIncluded)
	return false
}

// lookupIncludedNode resolves pathKey to its dense node index if the file
// exists in the universe and is not excluded. checkedFileName is the caller's
// normalized filename that already passed !fileIsExcluded, avoiding a second
// regex/path check when it matches the universe entry verbatim.
func (graph *moduleGraph) lookupIncludedNode(sourceGraph program.ModuleGraph, pathKey tspath.PathKey, checkedFileName string) (int32, bool) {
	idx, ok := graph.index[pathKey]
	if !ok {
		return 0, false
	}
	files := sourceGraph.UniverseFiles()
	if int(idx) < len(files) {
		if checkedFileName != "" && files[idx].FileName == checkedFileName {
			if int(idx) < len(graph.excluded) {
				graph.excluded[idx].Store(nodeIncluded)
			}
			return idx, true
		}
		if graph.isNodeExcluded(idx, files[idx].FileName) {
			return 0, false
		}
	}
	return idx, true
}

// prefetchScratch mirrors tarjanScratch's dense-vs-sparse sizing strategy:
// projects up to maxPooledTarjanNodes use a pooled dense bitset with O(touched)
// reset, while larger projects switch to a pooled sparse visitedMap so each
// search allocates proportionally to the nodes it actually visits.
type prefetchScratch struct {
	visitedWords []uint64
	touchedWords []int
	visitedMap   map[int32]struct{}
	stack        []int32
	useMap       bool
}

var prefetchScratchPool sync.Pool

func acquirePrefetchScratch(count int) *prefetchScratch {
	s, _ := prefetchScratchPool.Get().(*prefetchScratch)
	if s == nil {
		s = &prefetchScratch{}
	}
	s.prepare(count)
	return s
}

func (s *prefetchScratch) prepare(count int) {
	if count > maxPooledTarjanNodes {
		s.useMap = true
		if s.visitedMap == nil {
			s.visitedMap = make(map[int32]struct{}, 16)
		}
		return
	}
	s.useMap = false
	words := (count + 63) / 64
	if cap(s.visitedWords) < words {
		s.visitedWords = make([]uint64, words)
	} else {
		s.visitedWords = s.visitedWords[:words]
	}
}

func (s *prefetchScratch) markVisited(node int32) bool {
	if s.useMap {
		if _, seen := s.visitedMap[node]; seen {
			return false
		}
		s.visitedMap[node] = struct{}{}
		return true
	}
	word := int(node) >> 6
	bit := uint64(1) << (uint(node) & 63)
	if s.visitedWords[word]&bit != 0 {
		return false
	}
	if s.visitedWords[word] == 0 {
		s.touchedWords = append(s.touchedWords, word)
	}
	s.visitedWords[word] |= bit
	return true
}

func (s *prefetchScratch) reset() {
	if s.useMap {
		if len(s.visitedMap) > maxPooledTarjanMapEntries {
			s.visitedMap = nil
		} else {
			clear(s.visitedMap)
		}
		s.useMap = false
	} else {
		for _, word := range s.touchedWords {
			s.visitedWords[word] = 0
		}
		s.touchedWords = s.touchedWords[:0]
	}
	s.stack = s.stack[:0]
}

func releasePrefetchScratch(s *prefetchScratch) {
	if cap(s.visitedWords) > maxPooledTarjanNodes/64 {
		s.visitedWords = nil
	}
	if cap(s.touchedWords) > maxPooledTarjanNodes/64 {
		s.touchedWords = nil
	}
	if cap(s.stack) > maxPooledTarjanNodes {
		s.stack = nil
	}
	prefetchScratchPool.Put(s)
}

func (graph *moduleGraph) ensureNodePopulated(
	sourceGraph program.ModuleGraph,
	files []program.ModuleFileIdentity,
	nodeIdx int32,
) *moduleNode {
	if graph.nodeState[nodeIdx].Load() == nodePopulated {
		return &graph.nodes[nodeIdx]
	}
	graph.nodeState[nodeIdx].CompareAndSwap(nodeUnclaimed, nodePopulating)
	graph.nodeOnce[nodeIdx].Do(func() {
		graph.populateNode(sourceGraph, files, nodeIdx, files[nodeIdx].PathKey)
		graph.nodeState[nodeIdx].Store(nodePopulated)
	})
	return &graph.nodes[nodeIdx]
}

// prefetchReachable cooperatively populates reachable nodes outside graph.mu
// so concurrent lint workers parse and resolve out-of-batch files in parallel
// across cores instead of serializing behind Tarjan's mutex. Nodes actively
// being populated by another worker (nodePopulating) are skipped without
// blocking so this worker steals unclaimed deeper nodes.
func (graph *moduleGraph) prefetchReachable(
	sourceGraph program.ModuleGraph,
	files []program.ModuleFileIdentity,
	self int32,
) {
	if graph.explored[self].Load() {
		return
	}
	s := acquirePrefetchScratch(len(graph.nodes))
	defer func() {
		s.reset()
		releasePrefetchScratch(s)
	}()

	s.markVisited(self)
	s.stack = append(s.stack, self)
	for len(s.stack) > 0 {
		last := len(s.stack) - 1
		v := s.stack[last]
		s.stack = s.stack[:last]
		if graph.explored[v].Load() {
			continue
		}
		var node *moduleNode
		switch graph.nodeState[v].Load() {
		case nodeUnclaimed:
			if !graph.nodeState[v].CompareAndSwap(nodeUnclaimed, nodePopulating) {
				if graph.nodeState[v].Load() != nodePopulated {
					continue
				}
				node = &graph.nodes[v]
			} else {
				node = graph.ensureNodePopulated(sourceGraph, files, v)
			}
		case nodePopulated:
			node = &graph.nodes[v]
		default:
			// Another worker is actively populating v; skip without blocking.
			continue
		}
		for _, target := range node.edge {
			if target >= 0 && !graph.explored[target].Load() && s.markVisited(target) {
				s.stack = append(s.stack, target)
			}
		}
	}
}

// ensureExplored populates the outgoing edges and finalizes the strongly
// connected components for self and every file reachable from it over edge.
// Because Tarjan closes every SCC completely before returning from its root,
// exploring only reachable roots yields the exact same component partition for
// all visited nodes while avoiding collecting or resolving unreachable files
// (such as default libraries or unreferenced type declarations).
func (graph *moduleGraph) ensureExplored(sourceGraph program.ModuleGraph, self int32) {
	if graph.explored[self].Load() {
		return
	}
	files := sourceGraph.UniverseFiles()
	graph.prefetchReachable(sourceGraph, files, self)
	if graph.explored[self].Load() {
		return
	}
	graph.mu.Lock()
	defer graph.mu.Unlock()
	if graph.explored[self].Load() {
		return
	}
	graph.tarjanVisit(self, func(nodeIdx int32) {
		graph.ensureNodePopulated(sourceGraph, files, nodeIdx)
	})
}

func (graph *moduleGraph) populateNode(sourceGraph program.ModuleGraph, files []program.ModuleFileIdentity, nodeIdx int32, pathKey tspath.PathKey) {
	edges := sourceGraph.FileReferences(pathKey, graph.referenceKinds)
	if len(edges) == 0 {
		return
	}
	var edge []int32
	for r := range edges {
		if edges[r].TypeOnly || edges[r].TargetPathKey == "" || !import_utils.HasAuthoredModuleAttributes(edges[r].Attributes) {
			continue
		}
		target, ok := graph.index[edges[r].TargetPathKey]
		if !ok || (int(target) < len(files) && graph.isNodeExcluded(target, files[target].FileName)) {
			continue
		}
		if edge == nil {
			edge = make([]int32, len(edges))
			for j := range edge {
				edge[j] = -1
			}
		}
		edge[r] = target
	}
	if edge == nil {
		return
	}
	node := &graph.nodes[nodeIdx]
	node.edges = edges
	node.edge = edge
	node.expand = edge
	if graph.allowUnsafeDynamic {
		node.expand = withheldDynamicEdges(node)
	}
}

// fileIsExcluded reports whether every edge into fileName is dropped: its path
// is covered by `import/ignore`, or ignoreExternal is set and the path is
// external.
func fileIsExcluded(settings *import_utils.ModuleSettings, opts ruleOptions, fileName string) bool {
	return isFileExcluded(settings, opts.ignoreExternal, fileName)
}

func isFileExcluded(settings *import_utils.ModuleSettings, ignoreExternal bool, fileName string) bool {
	if settings.IsIgnoredPath(fileName) {
		return true
	}
	return ignoreExternal && settings.IsExternalPath("", fileName)
}

// withheldDynamicEdges applies allowUnsafeDynamicCyclicDependency: a file's
// dynamically imported targets are not followed out of that file, whichever
// reference reaches them.
func withheldDynamicEdges(node *moduleNode) []int32 {
	var withheld map[int32]bool
	for r, target := range node.edge {
		if target < 0 || !node.edges[r].Dynamic() {
			continue
		}
		if withheld == nil {
			withheld = make(map[int32]bool)
		}
		withheld[target] = true
	}
	if withheld == nil {
		return node.edge
	}

	expand := make([]int32, len(node.edge))
	copy(expand, node.edge)
	for r, target := range expand {
		if target >= 0 && withheld[target] {
			expand[r] = -1
		}
	}
	return expand
}

// tarjanVisit assigns every file reachable from root its strongly connected
// component over edge, running Tarjan from an explicit stack so that a deep
// import chain cannot exhaust the goroutine stack. Component IDs start at 1 so
// group[v] == 0 unambiguously marks an unexplored node; any node with
// group[v] == 0 and visitIndex[v] > 0 is currently on the active Tarjan stack.
func (graph *moduleGraph) tarjanVisit(root int32, prepareNode func(node int32)) {
	if graph.group[root] != 0 {
		return
	}
	s := acquireTarjanScratch(len(graph.nodes))
	defer releaseTarjanScratch(s)
	graph.tarjanVisitWithScratch(root, prepareNode, s)
}

func (graph *moduleGraph) tarjanVisitWithScratch(root int32, prepareNode func(node int32), s *tarjanScratch) {
	defer s.reset()
	if graph.group[root] != 0 {
		return
	}
	if graph.nextGroup == 0 {
		graph.nextGroup = 1
	}

	var visited int32
	s.pending = append(s.pending, groupFrame{node: root})

	for len(s.pending) > 0 {
		frame := &s.pending[len(s.pending)-1]
		node := frame.node
		if frame.edge == 0 {
			if prepareNode != nil {
				prepareNode(node)
			}
			visited++
			frame.visitIndex = visited
			frame.lowLink = visited
			s.setVisitIndex(node, visited)
			s.component = append(s.component, node)
		}

		descended := false
		edges := graph.nodes[node].edge
		for int(frame.edge) < len(edges) {
			target := edges[frame.edge]
			frame.edge++
			if target == node {
				frame.selfLoop = true
				continue
			}
			if target < 0 || graph.group[target] != 0 {
				continue
			}
			targetIndex := s.getVisitIndex(target)
			if targetIndex == 0 {
				s.pending = append(s.pending, groupFrame{node: target})
				descended = true
				break
			}
			if targetIndex < frame.lowLink {
				frame.lowLink = targetIndex
			}
		}
		if descended {
			continue
		}

		if frame.lowLink == frame.visitIndex {
			start := len(s.component) - 1
			for s.component[start] != node {
				start--
			}
			members := s.component[start:]
			groupID := graph.nextGroup
			graph.nextGroup++
			if len(members) == 1 && !frame.selfLoop {
				// Record a unique negative ID for acyclic singleton SCCs so
				// hasCyclicCandidate and isReportCandidate can fast-reject them
				// in O(1) while preserving distinct component IDs.
				graph.group[node] = -groupID
				graph.explored[node].Store(true)
			} else {
				for _, member := range members {
					graph.group[member] = groupID
				}
				// Every outgoing edge from members targets either another member of
				// this SCC or an SCC that closed strictly earlier, so publishing
				// explored after all group assignments makes the entire reachable
				// subgraph visible to lock-free readers.
				for _, member := range members {
					graph.explored[member].Store(true)
				}
			}
			s.component = s.component[:start]
		}

		childLowLink := frame.lowLink
		s.pending = s.pending[:len(s.pending)-1]
		if len(s.pending) > 0 {
			parent := &s.pending[len(s.pending)-1]
			if childLowLink < parent.lowLink {
				parent.lowLink = childLowLink
			}
		}
	}
}

type groupFrame struct {
	node       int32
	edge       int32
	visitIndex int32
	lowLink    int32
	selfLoop   bool
}

// isReportCandidate reports whether reference r of file self is one a report
// could come from, which is also the only kind the rule searches from. It has
// to be an edge this configuration keeps, it has to point at another file —
// direct self imports belong to import/no-self-import, and a dynamic import is
// not a cycle when the configuration says so — and its target has to share
// self's group, because a reported reference has a route from its target back
// to self and so leaves the two mutually reachable.
func (graph *moduleGraph) isReportCandidate(opts ruleOptions, self int32, r int) bool {
	selfGroup := graph.group[self]
	if selfGroup <= 0 {
		return false
	}
	node := &graph.nodes[self]
	target := node.edge[r]
	if target < 0 || target == self {
		return false
	}
	if opts.allowUnsafeDynamicCyclicDependency && node.edges[r].Dynamic() {
		return false
	}
	return graph.group[target] == selfGroup
}

// hasCyclicCandidate reports whether any reference of self could be reported,
// which answers nearly every file in a healthy project in O(1) from the
// singleton fast-reject marker on graph.group[self] without scanning edges or
// allocating a traversal set.
func (graph *moduleGraph) hasCyclicCandidate(opts ruleOptions, self int32) bool {
	if graph.group[self] <= 0 {
		return false
	}
	for r := range graph.nodes[self].edges {
		if graph.isReportCandidate(opts, self, r) {
			return true
		}
	}
	return false
}

// queuedModule is one breadth-first search entry. It keeps a parent link into
// the queue instead of a copy of the route so far, and names the reference it
// arrived through, so a route is materialized only for a path that closes a
// cycle.
type queuedModule struct {
	node    int32
	parent  int32
	viaNode int32
	viaRef  int32
	depth   int32
}

const maxPooledBFSQueue = 4096

// bfsScratch holds reusable per-file BFS buffers (a generation-stamped visited
// set and a flat BFS queue) pooled across files to avoid per-file map and
// per-edge queue allocations during cycle detection.
type bfsScratch struct {
	visited graph_utils.EpochVisited
	queue   []queuedModule
}

var bfsScratchPool sync.Pool

func acquireBFSScratch(nodeCount int) *bfsScratch {
	s, _ := bfsScratchPool.Get().(*bfsScratch)
	if s == nil {
		s = &bfsScratch{}
	}
	s.visited.Reset(nodeCount)
	s.queue = s.queue[:0]
	return s
}

func (s *bfsScratch) resetForPool() {
	s.visited.Reset(0)
	if cap(s.queue) > maxPooledBFSQueue {
		s.queue = nil
	} else {
		s.queue = s.queue[:0]
	}
}

func releaseBFSScratch(s *bfsScratch) {
	s.resetForPool()
	bfsScratchPool.Put(s)
}

type routeStep struct {
	value string
	line  int
}

// detectCycle walks breadth-first from start looking for a way back to self
// and returns the route it arrived by. s.visited is shared across one file's
// references, so a target an earlier reference already ruled out is not
// searched again — which stays faithful because a search that leaves self's
// group can never come back into it, so the references this file skips as
// non-candidates would not have reached anything these searches visit.
//
// The walk stays inside self's group: every file on a route back to self both
// reaches self and is reached from it, which is what that group means. That
// holds under allowUnsafeDynamicCyclicDependency too, even though the walk
// then follows expand rather than edge, because expand is a subset of the edge
// set the groups were computed over — see moduleGraph.group.
func (graph *moduleGraph) detectCycle(opts ruleOptions, self int32, s *bfsScratch, start int32) ([]routeStep, bool) {
	group := graph.group[self]
	if group <= 0 || s.visited.Has(start) {
		return nil, false
	}

	queue := append(s.queue[:0], queuedModule{node: start, parent: -1, viaNode: -1, viaRef: -1})
	for head := 0; head < len(queue); head++ {
		next := queue[head]
		if !s.visited.Mark(next.node) {
			continue
		}

		for r, target := range graph.nodes[next.node].expand {
			if target < 0 || s.visited.Has(target) {
				continue
			}
			if target == self {
				route := graph.routeTo(queue, head)
				s.queue = queue[:0]
				return route, true
			}
			if int(next.depth)+1 >= opts.maxDepth {
				continue
			}
			if graph.group[target] != group {
				continue
			}
			queue = append(queue, queuedModule{
				node:    target,
				parent:  int32(head),
				viaNode: next.node,
				viaRef:  int32(r),
				depth:   next.depth + 1,
			})
		}
	}

	s.queue = queue[:0]
	return nil, false
}

// routeTo follows the parent links back from a queue entry, materializing the
// specifier and 1-based source line of every edge the search passed through.
func (graph *moduleGraph) routeTo(queue []queuedModule, index int) []routeStep {
	depth := int(queue[index].depth)
	route := make([]routeStep, depth)
	for routeIndex := depth - 1; routeIndex >= 0; routeIndex-- {
		next := queue[index]
		edge := &graph.nodes[next.viaNode].edges[next.viaRef]
		route[routeIndex] = routeStep{
			value: edge.SpecifierText,
			line:  int(edge.Line),
		}
		index = int(next.parent)
	}
	return route
}
