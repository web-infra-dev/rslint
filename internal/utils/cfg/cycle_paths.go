package cfg

import "math"

// cyclePaths mirrors the traversal and caching order used by ESLint's
// countPathsFromStart/countPathsToEnd helpers. That order is observable: once
// a shared successor is cached, a later switch clause may no longer walk the
// back edge that marked an earlier clause as cyclic.
type cyclePaths[E any] struct {
	graph   *Graph[E]
	edges   map[int][]pathEdge[E]
	blocks  []pathBlockState
	state   []cycleBlockState
	path    []int
	visits  int
	dead    []cycleMemo
	queries map[int][]int
}

// A failed search depends on its still-active loop headers. The
// shallowest determines how far a cycle mark can travel. The deepest
// frame identifies the stack prefix that must survive for reuse.
type activeHeaders struct {
	first, last int
	nested      *headerLink
}

// A join keeps a snapshot of the outer dependencies. Extending it or
// closing an inner loop must leave every earlier snapshot intact.
type headerLink struct {
	depth int
	size  int // Retained length, used to merge into the longer list.
	outer *headerLink
	limit int // Deepest live depth in outer when this link was added.
}

func (d activeHeaders) size() int {
	if d.nested == nil {
		return 1
	}
	return d.nested.size
}

type deadPath struct {
	activeHeaders
	frame          int // Visit of the deepest active header, or zero for none.
	crossed        int // Shallowest header reached through a barrier below this block.
	pending        *pendingCycle
	barrier        bool // A back edge crosses a switch barrier.
	nestedBarrier  bool // A nested loop can cross a switch barrier.
	pairedBarriers bool // Two barriers can occur on a single cycle.
}

func (d deadPath) valid(path []int, state []cycleMemo) bool {
	return d.frame != 0 && d.last < len(path) && state[path[d.last]].visit == d.frame
}

// A label may point past an inner loop that has already closed. Keep
// the live upper bound of each snapshot when iterating its dependencies.
func (d activeHeaders) depths(yield func(int) bool) {
	for h, limit := d.nested, d.last; h != nil; h = h.outer {
		if h.depth <= limit && !yield(h.depth) {
			return
		}
		limit = min(limit, h.limit)
	}
}

func (d *activeHeaders) addHeader(depth int) {
	if depth == d.first || depth == d.last {
		return
	}
	if depth < d.first {
		d.first, depth = depth, d.first
	} else if depth < d.last {
		for existing := range d.depths {
			if existing == depth {
				return
			}
		}
	}
	d.nested = &headerLink{depth: depth, size: d.size() + 1, outer: d.nested, limit: d.last}
	d.last = max(d.last, depth)
}

func (d *activeHeaders) merge(child activeHeaders) {
	if d.first < 0 || *d == child {
		*d = child
		return
	}
	if d.size() < child.size() {
		*d, child = child, *d
	}
	// A diamond commonly joins two views of the same outer list.
	// Align their tails by length and stop at a shared live suffix.
	base, limit := d.nested, d.last
	d.addHeader(child.first)
	for h, bound := child.nested, child.last; h != nil; h = h.outer {
		for base.size > h.size {
			limit = min(limit, base.limit)
			base = base.outer
		}
		if base == h && limit >= bound {
			break
		}
		if h.depth <= bound {
			d.addHeader(h.depth)
		}
		bound = min(bound, h.limit)
	}
}

func (d *activeHeaders) popHeader() {
	closed := d.last
	// A newly added inner header can restore the outer snapshot
	// directly. Labels may instead close a link deeper in the list.
	if h := d.nested; h.depth == closed && h.limit < closed {
		d.last, d.nested = h.limit, h.outer
		return
	}
	last := d.first
	for depth := range d.depths {
		if depth < closed {
			last = max(last, depth)
		}
	}
	d.last = last
	for d.nested != nil && d.nested.depth > last {
		d.nested = d.nested.outer
	}
}

// A switch can reach the same suffix through a break and a fallthrough.
// Defer only the marks clipped by the first arm. A less restrictive arm
// can then apply those marks without walking nested loops again.
type pendingCycle struct {
	block           *pathBlockState
	header, barrier int
	children        []*pendingCycle
}

func (m *pendingCycle) mark(barrier int) {
	if m == nil || barrier >= m.barrier {
		return
	}
	m.barrier = barrier
	if barrier <= m.header {
		m.block.flags |= pathCyclic
	}
	for _, child := range m.children {
		child.mark(barrier)
	}
}

// Only a back edge requires stack generations and component links.
// Keep acyclic graphs on the compact per-block state.
type cycleMemo struct {
	cached    *deadPath
	visit     int
	lastExit  int // Visit counter when this block last finished a walk.
	incoming  int32
	lastJoin  int32
	ancestor  int32 // One-based index of the first active dependency.
	clippedAt int32 // Sole header of a clipped suffix, before path compression.
}

type cycleBlockState struct {
	activeAt int32
	flags    uint16
}

const (
	cycleThrown uint16 = 1 << iota
	cycleToKnown
	cycleToEnd
	cycleClosed
	cycleClipped
	cycleQueried
	cycleReached
	cycleNestedBarrier
	cyclePairedBarriers
	cycleAfterBarrier
	cycleOpenPrefix
	cycleReturns
	cycleReturnsAcrossBarrier
)

func newCyclePaths[E any](graph *Graph[E], blocks []pathBlockState, edges map[int][]pathEdge[E]) *cyclePaths[E] {
	blockCount := len(graph.Blocks)
	paths := &cyclePaths[E]{
		graph:  graph,
		edges:  edges,
		blocks: blocks,
		state:  make([]cycleBlockState, blockCount),
		path:   make([]int, 0, blockCount),
	}
	for index := range paths.state {
		paths.state[index].activeAt = -1
	}
	for _, block := range graph.ThrownBlocks {
		if block != nil && block.Reachable {
			paths.state[block.Index()].flags |= cycleThrown
		}
	}
	return paths
}

// A second traversal of a suffix under the same active header
// must first pass through a join. Cache only those vertices.
func (p *cyclePaths[E]) initMemo() {
	p.dead = make([]cycleMemo, len(p.state))
	for _, b := range p.graph.Blocks {
		if !b.Reachable {
			continue
		}
		for _, next := range b.Successors {
			if next == nil || !next.Reachable {
				continue
			}
			p.dead[next.Index()].incoming++
		}
	}
	for depth, member := range p.path {
		p.enter(member, depth)
	}
}

// A clipped mark can only be released through a join reached
// after the barrier. A shared prefix before it still crosses it.
func (p *cyclePaths[E]) enter(index, depth int) {
	memo := &p.dead[index]
	memo.visit = p.visits
	if memo.cached != nil {
		*memo.cached = deadPath{}
	}
	memo.lastJoin = -1
	if memo.incoming > 1 {
		memo.lastJoin = int32(depth)
	} else if depth > 0 {
		memo.lastJoin = p.dead[p.path[depth-1]].lastJoin
	}
}

// Dependencies point from a completed search to an active ancestor.
// Following them reaches either a cached normal exit or a closed loop.
func (p *cyclePaths[E]) entry(index int) int {
	if p.dead == nil {
		return index
	}
	if parent := p.dead[index].ancestor; parent != 0 {
		root := p.entry(int(parent - 1))
		p.dead[index].ancestor = int32(root + 1)
		return root
	}
	return index
}

func (b *Block[E]) crossesBarrier(edge int) bool {
	return edge < len(b.cycleBarrier) && b.cycleBarrier[edge]
}

// A second route through a shared finally is only needed if the
// first route failed. Both cycle walks must see the same successors.
func (p *cyclePaths[E]) skipRetry(edges []pathEdge[E], i int) bool {
	if edges == nil {
		return false
	}
	for _, target := range edges[i].retryAfter {
		if p.state[target].flags&cycleToEnd != 0 {
			return true
		}
	}
	return false
}

func (p *cyclePaths[E]) countToEnd(index int) bool {
	if flags := p.state[index].flags; flags&cycleToKnown != 0 {
		return flags&cycleToEnd != 0
	}
	root := p.entry(index)
	if p.state[root].flags&cycleClosed != 0 {
		p.reenter(index, root)
		return false
	}
	hasPath, _ := p.count(index, -1)
	return hasPath
}

// count returns normal-exit reachability and the active ancestors reached
// along this branch. The order is observable for successful paths.
func (p *cyclePaths[E]) count(index, barrierStart int) (bool, deadPath) {
	state := &p.state[index]
	if active := state.activeAt; active >= 0 {
		if p.dead == nil {
			p.initMemo()
		}
		return false, deadPath{activeHeaders: activeHeaders{first: int(active), last: int(active)}, frame: p.dead[index].visit, crossed: math.MaxInt}
	}
	if state.flags&cycleToKnown != 0 {
		return state.flags&cycleToEnd != 0, deadPath{}
	}
	if p.dead != nil && len(p.path) != 0 {
		// A predecessor explored by the cached walk can re-enter the
		// loop through a different block. Replay it in that case. A
		// predecessor new to the walk cannot be on a returning path.
		memo := &p.dead[index]
		parent := &p.dead[p.path[len(p.path)-1]]
		if cached := memo.cached; cached != nil && parent.lastExit < memo.visit && cached.valid(p.path, p.dead) {
			cached.pending.mark(barrierStart)
			return false, *cached
		}
	}

	depth := len(p.path)
	p.visits++
	state.activeAt = int32(depth)
	firstVisit := p.dead == nil || p.dead[index].visit == 0
	if p.dead != nil {
		p.enter(index, depth)
	}
	p.path = append(p.path, index)
	result := deadPath{activeHeaders: activeHeaders{first: -1}, crossed: math.MaxInt}
	header := false
	// An uncaught throw is not a path to a normal exit. A yield is different:
	// it also has a reachable resumption successor, which must still be walked
	// to discover a loop back edge.
	block := p.graph.Blocks[index]
	hasPath := p.blocks[index].flags&pathFinal != 0
	hasSuccessor := false
	edges := p.edges[index]
	for successorIndex, successor := range block.Successors {
		if successor == nil || !successor.Reachable {
			continue
		}
		hasSuccessor = true
		if p.skipRetry(edges, successorIndex) {
			continue
		}
		nextBarrier := barrierStart
		if block.crossesBarrier(successorIndex) {
			nextBarrier = len(p.path)
		}
		childHasPath, child := p.count(successor.Index(), nextBarrier)
		hasPath = hasPath || childHasPath
		// Only barriers on the same cycle can lift a clipped mark.
		// A second switch in a detour closing below this edge cannot.
		result.pairedBarriers = result.pairedBarriers || child.pairedBarriers || nextBarrier != barrierStart && child.crossed <= depth
		result.barrier = result.barrier || child.barrier || nextBarrier != barrierStart && child.frame != 0
		// ESLint excludes the repeated header from the cycle.
		if child.frame == 0 {
			continue
		}
		result.nestedBarrier = result.nestedBarrier || child.nestedBarrier
		if child.last == depth {
			header = true
			if child.nested == nil {
				continue
			}
			child.popHeader()
		}
		result.merge(child.activeHeaders)
		if nextBarrier != barrierStart {
			result.crossed = min(result.crossed, child.first)
		} else {
			if child.crossed < depth {
				result.crossed = min(result.crossed, child.crossed)
			}
			if child.pending != nil && int(p.dead[index].lastJoin) >= barrierStart {
				if result.pending == nil {
					result.pending = &pendingCycle{block: &p.blocks[index], header: -1, barrier: barrierStart}
				}
				result.pending.children = append(result.pending.children, child.pending)
			}
		}
	}
	if !hasSuccessor && state.flags&cycleThrown == 0 && p.blocks[index].flags&pathNoExit == 0 {
		hasPath = true
	}
	p.path = p.path[:depth]
	state.activeAt = -1
	if p.dead != nil {
		p.dead[index].lastExit = p.visits
	}

	if result.first >= 0 {
		result.nestedBarrier = result.nestedBarrier || header && result.barrier
		deepest := result.last
		result.frame = p.dead[p.path[deepest]].visit
		if result.crossed < depth || barrierStart <= deepest {
			p.blocks[index].flags |= pathCyclic
		} else if !hasPath && p.blocks[index].flags&pathCyclic == 0 && int(p.dead[index].lastJoin) >= barrierStart {
			if result.pending == nil {
				result.pending = &pendingCycle{block: &p.blocks[index], barrier: barrierStart}
			}
			result.pending.header = deepest
		}
	}
	// Follow the shallowest active dependency to the entry of a
	// non-returning component. Every path to an earlier frame also
	// witnesses a path back from that frame.
	// Link on first completion only. Every parent then finishes later
	// than its children, even if a subsequent query reverses the cycle.
	if firstVisit && !hasPath && block.Reachable {
		if result.first >= 0 {
			p.dead[index].ancestor = int32(p.path[result.first] + 1)
			// No join since the switch means every path into this suffix
			// uses the same barrier, unless it starts inside the suffix.
			if int(p.dead[index].lastJoin) < barrierStart {
				state.flags |= cycleAfterBarrier
			}
			// Keep the sole active header of a clipped suffix. It
			// may differ from its component root after path compression.
			// A header itself can be marked by a later entry from inside.
			if barrierStart > result.first && result.nested == nil &&
				!header && p.blocks[index].flags&pathCyclic == 0 {
				p.dead[index].clippedAt = p.dead[index].ancestor
				if result.nestedBarrier {
					state.flags |= cycleNestedBarrier
				}
			}
		} else if header {
			if result.barrier {
				state.flags |= cycleClipped
				if result.pairedBarriers {
					state.flags |= cyclePairedBarriers
				}
			}
			state.flags |= cycleClosed
		}
	}
	if hasPath || !block.Reachable || !header && result.first < 0 {
		state.flags |= cycleToKnown
		if hasPath {
			state.flags |= cycleToEnd
		}
	} else if result.first >= 0 {
		p.remember(index, result, header)
	}
	return hasPath, result
}

// Cache a failed walk only at a join with another incoming path.
// A back edge to the active header cannot consume the cached answer.
func (p *cyclePaths[E]) remember(index int, result deadPath, header bool) {
	memo := &p.dead[index]
	incoming := memo.incoming
	if header {
		incoming--
	}
	if incoming > 1 {
		if memo.cached == nil {
			memo.cached = new(deadPath)
		}
		*memo.cached = result
	}
}
