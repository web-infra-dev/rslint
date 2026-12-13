package cfg

import "container/heap"

// PathAnalysis answers graph-shape questions shared by rules that consume an
// ESLint-style code path. Thrown exits are deliberately excluded from final
// paths, matching ESLint analyses that treat thrown segments separately.
//
// All per-block state is indexed by Block.Index, so ordinary queries do not
// allocate or hash block pointers.
type PathAnalysis[E any] struct {
	graph        *Graph[E]
	blocks       []pathBlockState
	cyclePaths   *cyclePaths[E]
	shortestExit int
	finalPaths   uint8
	hasFinal     bool
	hasExit      bool
}

type pathBlockState struct {
	shortest int32
	flags    uint8
	paths    uint8
}

const (
	pathFinal uint8 = 1 << iota
	pathThrown
	pathExit
	pathCyclic
	pathOnEveryFinal
	pathCounting
	pathCountKnown
	pathNoExit
)

// AnalyzePaths computes reachability-derived path information for graph.
func AnalyzePaths[E any](graph *Graph[E]) *PathAnalysis[E] {
	if graph == nil || len(graph.Blocks) == 0 {
		return &PathAnalysis[E]{}
	}

	var queue *distanceQueue
	if len(graph.Finalizers) != 0 {
		// The path view can add two terminal blocks.
		queue = &distanceQueue{labels: make([]distanceLabel, len(graph.Blocks)+2)}
	}
	graph, edges := projectFinalizers(graph, queue)
	blockCount := len(graph.Blocks)
	analysis := &PathAnalysis[E]{
		graph:  graph,
		blocks: make([]pathBlockState, blockCount),
	}
	for _, block := range graph.ThrownBlocks {
		if block != nil && block.Reachable {
			analysis.blocks[block.Index()].flags |= pathThrown | pathExit
			analysis.hasExit = true
		}
	}
	for _, block := range graph.FinalBlocks {
		if block != nil && block.Reachable {
			analysis.blocks[block.Index()].flags |= pathExit
			analysis.hasExit = true
			if analysis.blocks[block.Index()].flags&pathThrown != 0 {
				continue
			}
			analysis.blocks[block.Index()].flags |= pathFinal
			analysis.hasFinal = true
		}
	}

	// An invocation with no outgoing summary edge never completes.
	// A hidden infinite loop is not an ordinary leaf of the code path.
	for index, exits := range edges {
		if len(exits) == 0 {
			analysis.blocks[index].flags |= pathNoExit
		}
	}
	analysis.cyclePaths = newCyclePaths(graph, analysis.blocks, edges)
	analysis.cyclePaths.countToEnd(0)
	analysis.finalPaths = analysis.countFinalPaths(0, edges)
	analysis.findShortestPaths(graph, edges, queue)
	analysis.findFinalPathDominators(graph)
	return analysis
}

// IsCyclic reports whether block belongs to a reachable graph cycle.
func (a *PathAnalysis[E]) IsCyclic(block *Block[E]) bool {
	if a == nil || block == nil || block.Index() >= len(a.blocks) {
		return false
	}
	if a.cyclePaths != nil {
		a.cyclePaths.countToEnd(block.Index())
		return a.cyclePaths.marked(block.Index())
	}
	return a.blocks[block.Index()].flags&pathCyclic != 0
}

// IsOnEveryFinalPath reports whether every non-throwing path from the graph
// entry to a final block passes through block. It is true when the graph has no
// non-throwing final path, matching the vacuous path-count comparison used by
// ESLint consumers.
func (a *PathAnalysis[E]) IsOnEveryFinalPath(block *Block[E]) bool {
	return a != nil && block != nil && block.Index() < len(a.blocks) && a.blocks[block.Index()].flags&pathOnEveryFinal != 0
}

// IsExit reports whether block is a reachable final segment, including an
// uncaught thrown segment. ESLint includes thrown segments in codePath's
// finalSegments even though path counting deliberately assigns them zero
// paths.
func (a *PathAnalysis[E]) IsExit(block *Block[E]) bool {
	return a != nil && block != nil && block.Index() < len(a.blocks) && a.blocks[block.Index()].flags&pathExit != 0
}

// ShortestPathFromStart returns the number of blocks on the shortest path from
// the graph entry to block. The second result is false for an unreachable or
// unknown block.
func (a *PathAnalysis[E]) ShortestPathFromStart(block *Block[E]) (int, bool) {
	if a == nil || block == nil || block.Index() >= len(a.blocks) {
		return 0, false
	}
	distance := a.blocks[block.Index()].shortest
	return int(distance), distance != 0
}

// ShortestExitPathFromStart returns the number of blocks on the shortest path
// from the graph entry to any reachable final segment, thrown exits included.
func (a *PathAnalysis[E]) ShortestExitPathFromStart() (int, bool) {
	if a == nil || !a.hasExit {
		return 0, false
	}
	return a.shortestExit, true
}

// HasSingleFinalPath reports whether exactly one non-thrown path reaches a
// final block. The count saturates at two because consumers asking about a
// detached ESLint code-path segment only need to distinguish zero, one, and
// multiple paths.
func (a *PathAnalysis[E]) HasSingleFinalPath() bool {
	return a != nil && a.finalPaths == 1
}

func (a *PathAnalysis[E]) countFinalPaths(index int, edges map[int][]pathEdge[E]) uint8 {
	state := &a.blocks[index]
	if state.flags&pathCounting != 0 {
		return 0
	}
	if state.flags&pathCountKnown != 0 {
		return state.paths
	}
	state.flags |= pathCounting
	count := uint8(0)
	if state.flags&pathThrown == 0 {
		if state.flags&pathFinal != 0 {
			count = 1
		} else {
			weights := edges[index]
			for i, successor := range a.graph.Blocks[index].Successors {
				if successor == nil || !successor.Reachable {
					continue
				}
				paths := uint8(1)
				if weights != nil {
					paths = weights[i].paths
				}
				if paths != 0 {
					count += paths * a.countFinalPaths(successor.Index(), edges)
				}
				if count > 1 {
					count = 2
					break
				}
			}
		}
	}
	state.flags &^= pathCounting
	state.flags |= pathCountKnown
	state.paths = count
	return count
}

// Ordinary edges cost one block. A summary can skip many blocks at once,
// so FIFO discovery order only gives shortest distances on the plain graph.
// Use Dijkstra for both the nested summaries and the resulting weighted graph.
type distanceLabel struct {
	block    int32
	distance int32
	position int32
}

type distanceQueue struct {
	labels []distanceLabel
	items  []*distanceLabel
}

func (q *distanceQueue) Len() int           { return len(q.items) }
func (q *distanceQueue) Less(i, j int) bool { return q.items[i].distance < q.items[j].distance }
func (q *distanceQueue) Swap(i, j int) {
	q.items[i], q.items[j] = q.items[j], q.items[i]
	q.items[i].position, q.items[j].position = int32(i), int32(j)
}
func (q *distanceQueue) Push(value any) {
	label, _ := value.(*distanceLabel)
	label.position = int32(len(q.items))
	q.items = append(q.items, label)
}
func (q *distanceQueue) Pop() any {
	last := len(q.items) - 1
	item := q.items[last]
	q.items = q.items[:last]
	return item
}

func (q *distanceQueue) next() *distanceLabel {
	label, _ := heap.Pop(q).(*distanceLabel)
	return label
}

func (q *distanceQueue) offer(index int, distance int32) {
	label := &q.labels[index]
	if label.distance == 0 {
		label.block, label.distance = int32(index), distance
		heap.Push(q, label)
	} else if distance < label.distance {
		label.distance = distance
		heap.Fix(q, int(label.position))
	}
}

func (a *PathAnalysis[E]) findShortestPaths(graph *Graph[E], edges map[int][]pathEdge[E], queue *distanceQueue) {
	if queue == nil {
		pending := a.cyclePaths.path[:1]
		pending[0] = 0
		a.blocks[0].shortest = 1
		for head := 0; head < len(pending); head++ {
			i := pending[head]
			for _, next := range graph.Blocks[i].Successors {
				if next == nil || !next.Reachable || a.blocks[next.Index()].shortest != 0 {
					continue
				}
				a.blocks[next.Index()].shortest = a.blocks[i].shortest + 1
				pending = append(pending, next.Index())
			}
		}
	} else {
		clear(queue.labels)
		queue.offer(0, 1)
		for queue.Len() != 0 {
			label := queue.next()
			index := int(label.block)
			a.blocks[index].shortest = label.distance
			if weighted := edges[index]; weighted != nil {
				for _, edge := range weighted {
					queue.offer(edge.to.Index(), label.distance+edge.length)
				}
			} else {
				for _, next := range graph.Blocks[index].Successors {
					if next != nil && next.Reachable {
						queue.offer(next.Index(), label.distance+1)
					}
				}
			}
		}
	}

	for index := range a.blocks {
		distance := a.blocks[index].shortest
		if distance == 0 {
			continue
		}
		if a.blocks[index].flags&pathExit != 0 && (a.shortestExit == 0 || int(distance) < a.shortestExit) {
			a.shortestExit = int(distance)
		}
	}
}

// findFinalPathDominators adds one synthetic exit reached by every final block
// and computes immediate dominators with the Cooper-Harvey-Kennedy algorithm.
// The real blocks on the synthetic exit's dominator chain are exactly those on
// every non-throwing final path.
func (a *PathAnalysis[E]) findFinalPathDominators(graph *Graph[E]) {
	blockCount := len(graph.Blocks)
	if !a.hasFinal {
		for index, block := range graph.Blocks {
			if block.Reachable {
				a.blocks[index].flags |= pathOnEveryFinal
			}
		}
		return
	}

	exit := blockCount
	predCounts := make([]int, blockCount+2)
	for index, block := range graph.Blocks {
		if !block.Reachable {
			continue
		}
		for _, successor := range block.Successors {
			if successor != nil && successor.Reachable {
				predCounts[successor.Index()+1]++
			}
		}
		if a.blocks[index].flags&pathFinal != 0 {
			predCounts[exit+1]++
		}
	}
	for index := 1; index < len(predCounts); index++ {
		predCounts[index] += predCounts[index-1]
	}
	totalPredecessors := predCounts[len(predCounts)-1]
	nodeCount := blockCount + 1
	work := make([]int, totalPredecessors+nodeCount*4)
	predecessors := work[:totalPredecessors]
	predCursor := work[totalPredecessors : totalPredecessors+nodeCount]
	postOrderStorage := work[totalPredecessors+nodeCount : totalPredecessors+nodeCount*2]
	rpoPosition := work[totalPredecessors+nodeCount*2 : totalPredecessors+nodeCount*3]
	immediate := work[totalPredecessors+nodeCount*3:]
	copy(predCursor, predCounts[:nodeCount])
	for index, block := range graph.Blocks {
		if !block.Reachable {
			continue
		}
		for _, successor := range block.Successors {
			if successor == nil || !successor.Reachable {
				continue
			}
			successorIndex := successor.Index()
			predecessors[predCursor[successorIndex]] = index
			predCursor[successorIndex]++
		}
		if a.blocks[index].flags&pathFinal != 0 {
			predecessors[predCursor[exit]] = index
			predCursor[exit]++
		}
	}

	for index := range rpoPosition {
		rpoPosition[index] = -1
		immediate[index] = -1
	}
	postOrder := postOrderStorage[:0]
	var visit func(int)
	visit = func(index int) {
		rpoPosition[index] = 0
		if index < blockCount {
			for _, successor := range graph.Blocks[index].Successors {
				if successor != nil && successor.Reachable && rpoPosition[successor.Index()] == -1 {
					visit(successor.Index())
				}
			}
			if a.blocks[index].flags&pathFinal != 0 && rpoPosition[exit] == -1 {
				visit(exit)
			}
		}
		postOrder = append(postOrder, index)
	}
	visit(0)

	for left, right := 0, len(postOrder)-1; left < right; left, right = left+1, right-1 {
		postOrder[left], postOrder[right] = postOrder[right], postOrder[left]
	}
	for index, block := range postOrder {
		rpoPosition[block] = index
	}
	immediate[0] = 0
	intersect := func(left int, right int) int {
		for left != right {
			for rpoPosition[left] > rpoPosition[right] {
				left = immediate[left]
			}
			for rpoPosition[right] > rpoPosition[left] {
				right = immediate[right]
			}
		}
		return left
	}

	changed := true
	for changed {
		changed = false
		for _, index := range postOrder[1:] {
			start := predCounts[index]
			end := predCounts[index+1]
			newImmediate := -1
			for _, predecessor := range predecessors[start:end] {
				if immediate[predecessor] == -1 {
					continue
				}
				if newImmediate == -1 {
					newImmediate = predecessor
				} else {
					newImmediate = intersect(predecessor, newImmediate)
				}
			}
			if immediate[index] != newImmediate {
				immediate[index] = newImmediate
				changed = true
			}
		}
	}

	for index := immediate[exit]; index >= 0; index = immediate[index] {
		a.blocks[index].flags |= pathOnEveryFinal
		if index == 0 {
			break
		}
	}
}
