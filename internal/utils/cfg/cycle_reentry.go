package cfg

// Entering a closed component never reaches a normal exit, but can
// mark blocks skipped when a previous search closed at a different
// header. Without switch barriers only the first header is missing.
func (p *cyclePaths[E]) reenter(index, root int) {
	if index == root || p.state[index].flags&cycleQueried != 0 {
		return
	}
	if p.state[root].flags&cycleClipped == 0 {
		p.blocks[root].flags |= pathCyclic
		return
	}
	p.state[index].flags |= cycleQueried
	// With one active header and no nested barriers, every path back
	// to the header closes through the barrier before this entry.
	// Earlier detours close without a barrier. Mark the strict suffix
	// and let all such entries share the search beyond the header.
	if h := p.dead[index].clippedAt; h != 0 && p.state[index].flags&cycleNestedBarrier == 0 {
		header := int(h - 1)
		p.expand(index, header, root, cycleQueried)
		p.reenter(header, root)
		return
	}
	if p.queries == nil {
		p.queries = make(map[int][]int)
	}
	p.queries[root] = append(p.queries[root], index)
	// Search for a path back to this entry. A switch on that path
	// can expose a member clipped by the original traversal.
	p.expand(index, root, root, cycleReached)
}

// Share suffixes across entries. cycleQueried marks a proven cycle
// up to its header. cycleReached records candidates for a later read.
func (p *cyclePaths[E]) expand(index, stop, root int, flag uint16) {
	// Two clipped members with the same sole header cannot meet a
	// different active frame. A path between them avoiding that header
	// closes through the entry barrier, even if it has nested detours.
	clipped := p.dead[index].clippedAt == int32(stop+1)
	start := index
	const returns = cycleReturns | cycleReturnsAcrossBarrier
	var visit func(int, bool)
	visit = func(index int, open bool) {
		p.visits++
		var back uint16
		block := p.graph.Blocks[index]
		edges := p.edges[index]
		for i, next := range block.Successors {
			if next == nil || !next.Reachable || p.entry(next.Index()) != root || p.skipRetry(edges, i) {
				continue
			}
			v := next.Index()
			barrier := block.crossesBarrier(i)
			if flag == cycleQueried || clipped && p.dead[v].clippedAt == int32(stop+1) {
				p.blocks[v].flags |= pathCyclic
			}
			marks := flag
			if open && v != start && !barrier {
				// A strict successor can return to the prefix. Only a
				// clipped single-entry suffix needs reopening at a join.
				p.blocks[v].flags |= pathCyclic
				if p.state[v].flags&(cycleAfterBarrier|cycleReached) != cycleReached {
					marks |= cycleOpenPrefix
				}
			}
			if v == start {
				p.state[v].flags |= flag
				back |= cycleReturns
			} else {
				if p.state[v].flags&marks != marks && (v != stop || flag != cycleQueried) {
					p.state[v].flags |= marks
					// A clipped suffix ends at its own header. Otherwise
					// the root can lead back to start, but the original
					// traversal already covered its forward edges.
					if v != stop || !clipped {
						visit(v, v != stop && marks&cycleOpenPrefix != 0)
					}
				}
				back |= p.state[v].flags & returns
			}
			if barrier && (v == start || p.state[v].flags&cycleReturns != 0) {
				back |= cycleReturnsAcrossBarrier
			}
		}
		// A return path through a switch after this block lifts an
		// earlier barrier. Share only completed paths to this entry.
		if back != 0 && index != start {
			if back&cycleReturnsAcrossBarrier != 0 {
				p.blocks[index].flags |= pathCyclic
			}
			if p.state[index].flags&returns == 0 {
				p.path = append(p.path, index)
			}
			p.state[index].flags |= back
		}
	}
	visit(index, flag == cycleReached)
	for _, v := range p.path {
		p.state[v].flags &^= returns
	}
	p.path = p.path[:0]
}

// Entries into the same closed component can only add marks.
// Replay each entry at most once with the original ordered walk, and
// only when a later read needs to observe its effects. The walk marks
// every affected block together, regardless of the number of switches.
func (p *cyclePaths[E]) marked(id int) bool {
	if p.blocks[id].flags&pathCyclic != 0 {
		return true
	}
	if len(p.queries) == 0 || p.state[id].flags&cycleReached == 0 {
		return false
	}
	root := p.entry(id)
	// A cycle entering this block across a barrier can mark it only
	// by crossing another barrier before returning to its header.
	if p.state[id].flags&cycleAfterBarrier != 0 && p.state[root].flags&cyclePairedBarriers == 0 {
		return false
	}
	pending := p.queries[root]
	for len(pending) > 0 {
		// A walk never marks its own entry. A clipped member with a
		// sole header must close through that header. Starting there
		// repeats the original clipping and cannot expose a new mark.
		if len(pending) == 1 && (pending[0] == id || int(p.dead[id].clippedAt) == pending[0]+1) {
			break
		}
		p.count(pending[0], -1)
		pending = pending[1:]
		if p.blocks[id].flags&pathCyclic != 0 {
			break
		}
	}
	p.queries[root] = pending
	return p.blocks[id].flags&pathCyclic != 0
}
