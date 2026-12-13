package cfg

import (
	"slices"
)

// ESLint observes a finally's AST on the abrupt segment when it also
// runs on normal completion. Keep that invocation visible and replace
// the other invocation by its exits. Reconnecting a shared end to both
// callers would let a pending throw fall through the try statement.
//
// Compute exits from inner to outer. A nested invocation contributes
// only its summarized edges, so an outer walk never re-enters its body.
// The original graph and its events are left intact for dataflow users.
func projectFinalizers[E any](g *Graph[E], queue *distanceQueue) (*Graph[E], map[int][]pathEdge[E]) {
	if len(g.Finalizers) == 0 {
		return g, nil
	}
	view := *g
	view.Blocks = append([]*Block[E](nil), g.Blocks...)
	view.FinalBlocks = nil
	view.ThrownBlocks = nil
	weights := make(map[int][]pathEdge[E])
	// Returns and throws from an unobserved invocation still contribute
	// to the path count and shortest exit, but have no observable events.
	terminal := func() *Block[E] {
		block := &Block[E]{index: int32(len(view.Blocks)), Reachable: true}
		view.Blocks = append(view.Blocks, block)
		return block
	}
	returned, thrown := terminal(), terminal()
	shortcuts := make(map[int][]pathEdge[E], 2*len(g.Finalizers))
	visits := make([]summaryVisit, len(view.Blocks))
	for _, f := range g.Finalizers {
		exits := summarizeFinally(f, shortcuts, returned, thrown, visits, queue, view.Blocks)
		// ESLint groups abrupt completions in one segment. A catch's
		// first implicit throw instead shares its fallthrough segment.
		// Keep those joins local to this view, never the event graph.
		var visible *Block[E]
		for _, group := range [][2]*Block[E]{{f.normal, f.implicit}, {f.returned, f.thrown}} {
			first, second := group[0], group[1]
			if first == nil {
				first, second = second, nil
			}
			if first == nil {
				continue
			}
			site := *first
			if second != nil {
				site.Successors = slices.Concat(first.Successors, second.Successors)
				site.final = first.final || second.final
				site.thrown = first.thrown || second.thrown
				alias := *second
				alias.Successors = []*Block[E]{first}
				alias.final, alias.thrown = false, false
				view.Blocks[second.Index()] = &alias
				weights[second.Index()] = []pathEdge[E]{{to: first, paths: 1}}
			}
			edges := resumePaths(exits, f.End, &site, returned, thrown)
			shortcuts[first.Index()] = edges
			if second != nil {
				shortcuts[second.Index()] = edges
			}
			if first != f.normal || f.returned == nil && f.thrown == nil {
				visible = &site
				continue
			}
			site.Successors = nil
			weights[first.Index()] = edges
			for _, edge := range edges {
				if edge.to == returned {
					returned.final = true
				}
				if edge.to == thrown {
					thrown.thrown = true
				}
				site.Successors = append(site.Successors, edge.to)
				site.cycleBarrier = append(site.cycleBarrier, edge.barrier)
			}
			view.Blocks[first.Index()] = &site
		}
		// Call sites stand in for the first block of the body. Entering
		// the visible body must not add a step to the shortest path.
		call := *visible
		call.Successors = []*Block[E]{f.Entry}
		call.final, call.thrown = false, false
		view.Blocks[call.Index()] = &call
		weights[call.Index()] = []pathEdge[E]{{to: f.Entry, paths: 1}}
		end := *f.End
		end.Successors = visible.Successors
		end.final, end.thrown = visible.final, visible.thrown
		view.Blocks[end.Index()] = &end
	}
	for _, block := range view.Blocks {
		if block.final {
			view.FinalBlocks = append(view.FinalBlocks, block)
		}
		if block.thrown {
			view.ThrownBlocks = append(view.ThrownBlocks, block)
		}
	}
	return &view, weights
}

type pathEdge[E any] struct {
	to      *Block[E]
	length  int32
	paths   uint8
	barrier bool
	// Revisit a join through a different switch route only if its
	// first traversal failed to reach a normal exit.
	retryAfter []int
}

// Only reaching the end without an override resumes the pending completion.
func resumePaths[E any](exits []pathEdge[E], end, caller, returned, thrown *Block[E]) []pathEdge[E] {
	var edges []pathEdge[E]
	for _, exit := range exits {
		if i := slices.Index(exit.retryAfter, end.Index()); i >= 0 {
			// An exit through the end of the body depends on the caller.
			conditions := slices.Delete(slices.Clone(exit.retryAfter), i, i+1)
			if caller.final && !caller.thrown {
				conditions = append(conditions, returned.Index())
			}
			for _, next := range caller.Successors {
				if next.Reachable {
					conditions = append(conditions, next.Index())
				}
			}
			exit.retryAfter = conditions
		}
		if exit.to != end {
			edges = append(edges, exit)
			continue
		}
		if caller.thrown {
			exit.to = thrown
			edges = append(edges, exit)
			exit.paths = 0
		} else if caller.final {
			exit.to = returned
			edges = append(edges, exit)
			exit.paths = 0
		}
		exit.length++
		for _, next := range caller.Successors {
			if next.Reachable {
				exit.to = next
				edges = append(edges, exit)
			}
		}
	}
	return edges
}

type summaryVisit struct {
	active bool
	known  [2]bool
	paths  [2]uint8
}

// A shortcut preserves three independently observable properties. Distance
// counts the shortest route, multiplicity distinguishes zero, one or many
// non-throwing paths, and a switch barrier limits cycle marking. A yield,
// for example, can be resumed but contributes zero final paths.
func summarizeFinally[E any](f Finalizer[E], calls map[int][]pathEdge[E], returned, thrown *Block[E], visits []summaryVisit, queue *distanceQueue, blocks []*Block[E]) []pathEdge[E] {
	// A nested cleanup already has edges to all its exits.
	successors := func(block *Block[E], visit func(pathEdge[E])) {
		if edges, ok := calls[block.Index()]; ok {
			for _, next := range edges {
				visit(next)
			}
			return
		}
		if block.thrown {
			visit(pathEdge[E]{to: thrown})
		} else if block.final {
			visit(pathEdge[E]{to: returned, paths: 1})
		}
		paths := uint8(1)
		if block.final || block.thrown {
			paths = 0
		}
		for i, next := range block.Successors {
			if next.Reachable {
				barrier := i < len(block.cycleBarrier) && block.cycleBarrier[i]
				visit(pathEdge[E]{to: next, length: 1, paths: paths, barrier: barrier})
			}
		}
	}

	// The same join can be reached with different switch barriers.
	// An expanded DFS reuses a successful first visit, but retries a
	// failed one. The outcome can depend on code outside this body
	// (for example, the target of a break), so defer that decision.
	exitsFrom := func(starts []int) []int {
		var targets []int
		seen := make(map[int]bool)
		var collect func(int)
		collect = func(index int) {
			if seen[index] || visits[index].active {
				return
			}
			seen[index] = true
			block := blocks[index]
			if block == f.End || !f.Contains(block) {
				targets = append(targets, index)
				return
			}
			successors(block, func(next pathEdge[E]) { collect(next.to.Index()) })
		}
		for _, start := range starts {
			collect(start)
		}
		return targets
	}

	// Path multiplicity saturates at two. A new route can still be
	// significant for cycles if it bypasses a previously cached join.
	// Only switch joins need to retain these conditional traversals.
	type route struct {
		index, barrier int
	}
	retries := make(map[route][][]int)
	var exits []pathEdge[E]
	var walk func(pathEdge[E])
	walk = func(edge pathEdge[E]) {
		block := edge.to
		state := &visits[block.Index()]
		if state.active {
			return
		}
		b := 0
		if edge.barrier {
			b = 1
		}
		exit := block == f.End || !f.Contains(block)
		if !exit && state.known[1-b] && !state.known[b] && len(edge.retryAfter) == 0 {
			edge.retryAfter = exitsFrom([]int{block.Index()})
		}
		fresh := !state.known[b]
		if len(edge.retryAfter) == 0 {
			state.known[b] = true
		} else if fresh {
			key := route{block.Index(), b}
			for _, prior := range retries[key] {
				if slices.Equal(prior, edge.retryAfter) {
					fresh = false
					break
				}
			}
			if fresh {
				retries[key] = append(retries[key], edge.retryAfter)
			}
		}
		edge.paths = min(2-state.paths[b], edge.paths)
		if !fresh && edge.paths == 0 {
			return
		}
		state.paths[b] += edge.paths
		if exit {
			if fresh {
				exits = append(exits, edge)
			}
			return
		}
		state.active = true
		successors(block, func(next pathEdge[E]) {
			next.paths = min(2, edge.paths*next.paths)
			next.barrier = edge.barrier || next.barrier
			if len(edge.retryAfter) != 0 {
				next.retryAfter = edge.retryAfter
			} else if len(next.retryAfter) != 0 {
				// Translate a nested invocation's exits into this body's.
				next.retryAfter = exitsFrom(next.retryAfter)
			}
			walk(next)
		})
		state.active = false
	}
	walk(pathEdge[E]{to: f.Entry, paths: 1})

	// Each block is internal to just one body. Exits can also belong
	// to an enclosing body, so release those slots before the next walk.
	queue.offer(f.Entry.Index(), 1)
	for queue.Len() != 0 {
		label := queue.next()
		block := blocks[label.block]
		if block != f.End && f.Contains(block) {
			successors(block, func(next pathEdge[E]) {
				queue.offer(next.to.Index(), label.distance+next.length)
			})
		}
	}
	for i, edge := range exits {
		b := 0
		if edge.barrier {
			b = 1
		}
		// Only the first edge carries the multiplicity. Additional
		// routes to the same exit are for cycle discovery alone.
		exits[i].paths = visits[edge.to.Index()].paths[b]
		visits[edge.to.Index()].paths[b] = 0
		exits[i].length = queue.labels[edge.to.Index()].distance - 1
	}
	for _, edge := range exits {
		visits[edge.to.Index()] = summaryVisit{}
		queue.labels[edge.to.Index()] = distanceLabel{}
	}
	return exits
}
