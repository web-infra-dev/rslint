package cfg

// cspell:ignore worklist

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// VariableWrite identifies an assignment to a caller-resolved variable.
type VariableWrite struct {
	Node     *ast.Node
	Variable int
}

// IdentifierSafety supplies semantic predicates for identifier accesses inside
// `try` and `catch` blocks. A nil receiver or nil field falls back
// conservatively to treating identifier accesses as potentially throwing.
type IdentifierSafety struct {
	Read  func(*ast.Node) bool
	Write func(*ast.Node) bool
}

type variableEvent struct {
	// Nonnegative values identify a variable read (write == nil) or write
	// (write != nil). Negative values encode a `finallyCall` index as ^callID.
	variable int
	write    *bool
}

type variableBlock = Block[variableEvent]

// DeadWrites returns the reachable assignments whose values are never read
// before being overwritten or leaving root. Class static blocks and static
// field initializers are evaluated inline in their enclosing root (matching
// RunsSynchronouslyIn). Reads map each read site to at most one
// caller-resolved variable index in [0, variableCount); sites may be identifier
// nodes or non-identifier AST nodes visited via Builder.expr before their
// children (such as JSX opening/fragment nodes for implicit factory reads).
// Writes associate identifier nodes with variable indices. References must
// belong to root; binding, export and capture policy stays with the caller.
// Optional safety identifies identifier reads and writes that are provably
// incapable of throwing so they do not synthesize spurious exception paths.
// Repeated input nodes and CFG copies of a write share one result; unreachable
// writes are excluded. The result order is unspecified. Inputs and compiler
// data are not modified.
//
// Restricted single-variable queries with identifier-only reads reuse binder
// flow. Other queries use the shared CFG's evaluation order and batched
// backward liveness.
func DeadWrites(
	root *ast.Node,
	reads map[*ast.Node]int,
	writes []VariableWrite,
	variableCount int,
	safety *IdentifierSafety,
) []*ast.Node {
	if len(writes) == 0 {
		return nil
	}
	hasExpressionReads := false
	for read := range reads {
		if read.Kind != ast.KindIdentifier {
			hasExpressionReads = true
			break
		}
	}
	if variableCount == 1 && !hasExpressionReads {
		if dead, ok := deadWritesFromBinder(root, reads, writes); ok {
			return dead
		}
	}
	return deadWritesFromCFG(root, reads, writes, variableCount, hasExpressionReads, safety)
}

func deadWritesFromCFG(
	root *ast.Node,
	reads map[*ast.Node]int,
	writes []VariableWrite,
	variableCount int,
	hasExpressionReads bool,
	safety *IdentifierSafety,
) []*ast.Node {
	// Only the last occurrence of a repeated input node is used. All CFG copies
	// of that write point at one flag, so a read from any copy keeps it live.
	indices := make(map[*ast.Node]int, len(writes))
	dead := make([]bool, len(writes))
	for index, write := range writes {
		indices[write.Node] = index
	}
	hooks := Hooks[variableEvent]{
		Read: func(b *Builder[variableEvent], node *ast.Node) {
			if b.Current().Reachable {
				if variable, ok := reads[node]; ok {
					b.Emit(variableEvent{variable: variable})
				}
			}
		},
		Write: func(b *Builder[variableEvent], node *ast.Node) {
			if b.Current().Reachable {
				if index, ok := indices[node]; ok {
					dead[index] = true
					b.Emit(variableEvent{variable: writes[index].Variable, write: &dead[index]})
				}
			}
		},
	}
	if hasExpressionReads {
		hooks.Expression = func(b *Builder[variableEvent], node *ast.Node) {
			if node.Kind != ast.KindIdentifier && b.Current().Reachable {
				if variable, ok := reads[node]; ok {
					b.Emit(variableEvent{variable: variable})
				}
			}
		}
	}
	b := newBuilder(hooks, nil)
	var safeWrite func(*ast.Node) bool
	if safety != nil {
		b.safeRead = safety.Read
		safeWrite = safety.Write
	}
	b.inlineStatic = true
	b.catchFinally = &catchFinallyTracker[variableEvent]{
		safeWrite:      safeWrite,
		currentFinally: -1,
		onCall: func(b *Builder[variableEvent], callID int) {
			encoded := ^callID
			if events := b.cur.Events; len(events) > 0 && events[len(events)-1].variable == encoded {
				return
			}
			b.Emit(variableEvent{variable: encoded})
		},
	}
	graph := b.build(root)
	solveWriteLiveness(graph, variableCount, b.catchFinally)

	var result []*ast.Node
	for index, write := range writes {
		if dead[index] {
			result = append(result, write.Node)
		}
	}
	return result
}

// solveWriteLiveness solves backward liveness for all variables together. Each
// variable occupies one bit, avoiding a scan of every event for every symbol.
// Functions without `try...finally` run a single flat backward worklist;
// functions with `try...finally` run exact per-region (gen, through)
// bottom-up summarization followed by a single top-down marking pass.
func solveWriteLiveness(
	graph *Graph[variableEvent],
	variableCount int,
	cf *catchFinallyTracker[variableEvent],
) {
	words := (variableCount + 63) / 64
	blocks := graph.Blocks
	if cf != nil && len(cf.regions) > 0 {
		solveFinallyLiveness(blocks, variableCount, words, cf)
		return
	}
	if len(blocks) == 1 && len(blocks[0].Successors) == 0 {
		markVariableBlockDead(blocks[0], make([]uint64, words), nil, words)
		return
	}

	size := len(blocks) * words
	storage := make([]uint64, 3*size)
	def, liveIn, liveOut := storage[:size], storage[size:2*size], storage[2*size:]
	offsets, predecessors, queue := buildVariablePredecessors(blocks)
	queued := make([]bool, len(blocks))
	for i, blk := range blocks {
		start := i * words
		// Starting with no live-out values leaves exactly the reads that occur
		// before the first write of their variable (the block's use set).
		for j := len(blk.Events) - 1; j >= 0; j-- {
			e := blk.Events[j]
			if e.variable < 0 {
				continue
			}
			word, bit := start+e.variable/64, uint64(1)<<(e.variable%64)
			if e.write == nil {
				liveIn[word] |= bit
			} else {
				def[word] |= bit
				liveIn[word] &^= bit
			}
		}
		for _, bits := range liveIn[start : start+words] {
			if bits != 0 {
				queue = append(queue, i)
				queued[i] = true
				break
			}
		}
	}

	propagateWriteLiveness(words, def, liveIn, liveOut, offsets, predecessors, queue, queued)
	for i, blk := range blocks {
		markVariableBlockDead(blk, liveOut[i*words:(i+1)*words], nil, words)
	}
}

// propagateWriteLiveness drains queue backward over normal CFG predecessors.
// A block's live-in set only grows; it may be re-queued for loop back edges.
func propagateWriteLiveness(
	words int,
	def, liveIn, liveOut []uint64,
	offsets, predecessors, queue []int,
	queued []bool,
) {
	for len(queue) != 0 {
		index := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		queued[index] = false
		for _, predecessor := range predecessors[offsets[index]:offsets[index+1]] {
			changed := false
			for word, bits := range liveIn[index*words : (index+1)*words] {
				at := predecessor*words + word
				liveOut[at] |= bits
				incoming := liveIn[at] | (bits &^ def[at])
				if incoming != liveIn[at] {
					liveIn[at] = incoming
					changed = true
				}
			}
			if changed && !queued[predecessor] {
				queue = append(queue, predecessor)
				queued[predecessor] = true
			}
		}
	}
}

// regionExit records variables with a def-clear path from a `finally` region's
// entry to an exit leaving that region. Exit keys are encoded as:
//   - 0             : normal completion (`endBlock`)
//   - blkIdx + 1    : external target block (`blockOwner[blkIdx] != r`)
//   - -(callID + 1) : external `finallyCall` targeting an enclosing `finally`.
type regionExit struct {
	key     int
	through []uint64
}

type regionSummary struct {
	gen   []uint64
	exits []regionExit
}

type localBackEdge struct {
	pred      int
	mask      []uint64 // nil means all-ones (ordinary CFG edge)
	defBefore []uint64 // nil means full block def (end-of-block edge)
}

type localExitSeed struct {
	pred      int
	mask      []uint64 // nil means all-ones
	defBefore []uint64 // nil means full block def
}

type localRegionGraph struct {
	localDef     []uint64
	localGenInit []uint64
	backEdges    [][]localBackEdge
	exitSeeds    map[int][]localExitSeed
	exitKeys     []int
}

type finallySolver struct {
	blocks     []*variableBlock
	regions    []finallyRegion[variableEvent]
	calls      []finallyCall[variableEvent]
	callUsed   []bool
	blockOwner []int
	callParent []int
	words      int
	allOnes    []uint64

	ownerBlocks [][]int
	localIndex  []int

	summaries       []regionSummary
	callSummaries   []regionSummary
	callSummaryDone []bool
}

// solveFinallyLiveness computes exact backward liveness across arbitrarily
// nested `try`/`catch`/`finally` blocks without duplicating `finally` layouts:
//
//  1. Blocks are partitioned strictly by their innermost owning `finally`
//     region (`-1` for top-level), so total blocks across all regions equal N.
//  2. Pass 1 walks regions bottom-up (`R-1` down to `0`), computing each
//     region's exact `(gen, through[exit])` summary with sparse per-exit
//     resets.
//  3. Pass 2 walks regions top-down (`-1`, `0`, ..., `R-1`), solving each
//     region once against its callers' union normal-exit liveness and already
//     finalized ancestor exit liveness, then marking dead writes in each block.
func solveFinallyLiveness(
	blocks []*variableBlock,
	variableCount, words int,
	cf *catchFinallyTracker[variableEvent],
) {
	allOnes := make([]uint64, words)
	for w := range words {
		allOnes[w] = ^uint64(0)
	}
	if rem := variableCount % 64; rem != 0 {
		allOnes[words-1] = (uint64(1) << rem) - 1
	}

	regionCount := len(cf.regions)
	ownerBlocks := make([][]int, regionCount+1)
	localIndex := make([]int, len(blocks))
	for bi := range blocks {
		slot := cf.blockOwner[bi] + 1
		localIndex[bi] = len(ownerBlocks[slot])
		ownerBlocks[slot] = append(ownerBlocks[slot], bi)
	}

	callParent := make([]int, len(cf.calls))
	callsByParent := make([][]int, regionCount+1)
	for callID, c := range cf.calls {
		p := cf.regions[c.finallyID].parentID
		callParent[callID] = p
		callsByParent[p+1] = append(callsByParent[p+1], callID)
	}

	s := finallySolver{
		blocks:          blocks,
		regions:         cf.regions,
		calls:           cf.calls,
		callUsed:        cf.callUsed,
		blockOwner:      cf.blockOwner,
		callParent:      callParent,
		words:           words,
		allOnes:         allOnes,
		ownerBlocks:     ownerBlocks,
		localIndex:      localIndex,
		summaries:       make([]regionSummary, regionCount),
		callSummaries:   make([]regionSummary, len(cf.calls)),
		callSummaryDone: make([]bool, len(cf.calls)),
	}

	// Pass 1: bottom-up summarization (`R-1` down to `0`).
	regionGraphs := make([]*localRegionGraph, regionCount)
	for r := regionCount - 1; r >= 0; r-- {
		if s.regions[r].entry == nil || !s.regions[r].entry.Reachable {
			continue
		}
		g := s.buildLocalGraph(r)
		regionGraphs[r] = g
		s.summarizeRegion(r, g)
	}

	// Pass 2: top-down liveness propagation and dead-write marking (`-1` .. `R-1`).
	blockLiveIn := make([]uint64, len(blocks)*words)
	regionNormalExitLive := make([][]uint64, regionCount)
	callLive := make([][]uint64, len(cf.calls))
	callLiveDone := make([]bool, len(cf.calls))
	liveOutBuf := make([]uint64, words)

	for r := -1; r < regionCount; r++ {
		var g *localRegionGraph
		if r < 0 {
			g = s.buildLocalGraph(-1)
		} else {
			g = regionGraphs[r]
			if g == nil {
				continue
			}
		}

		regionBlocks := s.ownerBlocks[r+1]
		count := len(regionBlocks)
		localIn := make([]uint64, count*words)
		copy(localIn, g.localGenInit)
		queue := make([]int, 0, count)
		queued := make([]bool, count)

		for li := range count {
			if !isAllZero(localIn[li*words : (li+1)*words]) {
				queue = append(queue, li)
				queued[li] = true
			}
		}

		for _, exitKey := range g.exitKeys {
			var extLive []uint64
			switch {
			case exitKey == 0:
				extLive = regionNormalExitLive[r]
			case exitKey > 0:
				bi := exitKey - 1
				extLive = blockLiveIn[bi*words : (bi+1)*words]
			default:
				extLive = callLive[-exitKey-1]
			}
			if isAllZero(extLive) {
				continue
			}
			for _, seed := range g.exitSeeds[exitKey] {
				li := seed.pred
				start := li * words
				def := g.localDef[start : start+words]
				if seed.defBefore != nil {
					def = seed.defBefore
				}
				changed := false
				for w, bits := range extLive {
					if seed.mask != nil {
						bits &= seed.mask[w]
					}
					incoming := localIn[start+w] | (bits &^ def[w])
					if incoming != localIn[start+w] {
						localIn[start+w] = incoming
						changed = true
					}
				}
				if changed && !queued[li] {
					queue = append(queue, li)
					queued[li] = true
				}
			}
		}

		drainLocalWorklist(words, g.localDef, localIn, g.backEdges, queue, queued)

		for li, bi := range regionBlocks {
			copy(blockLiveIn[bi*words:(bi+1)*words], localIn[li*words:(li+1)*words])
		}

		var evalCallLive func(callID int) []uint64
		evalCallLive = func(callID int) []uint64 {
			if callLiveDone[callID] {
				return callLive[callID]
			}
			callLiveDone[callID] = true
			c := s.calls[callID]
			targetRegion := c.finallyID
			var contLive []uint64
			if c.nextCallID >= 0 {
				if s.callParent[c.nextCallID] == r {
					contLive = evalCallLive(c.nextCallID)
				} else {
					contLive = callLive[c.nextCallID]
				}
			} else if c.dest != nil && c.dest.Reachable {
				di := c.dest.Index()
				contLive = blockLiveIn[di*words : (di+1)*words]
			}
			if s.callUsed[callID] && !isAllZero(contLive) {
				if regionNormalExitLive[targetRegion] == nil {
					regionNormalExitLive[targetRegion] = make([]uint64, words)
				}
				orBits(regionNormalExitLive[targetRegion], contLive)
			}
			sum := &s.summaries[targetRegion]
			res := make([]uint64, words)
			if sum.gen != nil {
				copy(res, sum.gen)
			}
			for _, ex := range sum.exits {
				var targetLive []uint64
				switch {
				case ex.key == 0:
					targetLive = contLive
				case ex.key > 0:
					bi := ex.key - 1
					targetLive = blockLiveIn[bi*words : (bi+1)*words]
				default:
					innerCallID := -ex.key - 1
					if s.callParent[innerCallID] == r {
						targetLive = evalCallLive(innerCallID)
					} else {
						targetLive = callLive[innerCallID]
					}
				}
				if targetLive != nil {
					for w := range words {
						res[w] |= ex.through[w] & targetLive[w]
					}
				}
			}
			if isAllZero(res) {
				return nil
			}
			callLive[callID] = res
			return res
		}

		for _, callID := range callsByParent[r+1] {
			evalCallLive(callID)
		}

		for _, bi := range regionBlocks {
			blk := s.blocks[bi]
			if !blk.Reachable {
				continue
			}
			clear(liveOutBuf)
			if r >= 0 && blk == s.regions[r].endBlock {
				if exitLive := regionNormalExitLive[r]; exitLive != nil {
					copy(liveOutBuf, exitLive)
				}
			} else {
				for _, successor := range blk.Successors {
					if !successor.Reachable {
						continue
					}
					si := successor.Index()
					orBits(liveOutBuf, blockLiveIn[si*words:(si+1)*words])
				}
			}
			markVariableBlockDead(blk, liveOutBuf, callLive, words)
		}
	}
}

func (s *finallySolver) composeCall(r, callID int) regionSummary {
	if s.callSummaryDone[callID] {
		return s.callSummaries[callID]
	}
	s.callSummaryDone[callID] = true
	c := s.calls[callID]
	targetRegion := c.finallyID
	if s.regions[targetRegion].entry == nil || !s.regions[targetRegion].entry.Reachable {
		return regionSummary{}
	}
	sum := &s.summaries[targetRegion]
	var gen []uint64
	if sum.gen != nil {
		gen = make([]uint64, s.words)
		copy(gen, sum.gen)
	}
	addGen := func(mask, src []uint64) {
		if isAllZero(mask) || isAllZero(src) {
			return
		}
		if gen == nil {
			gen = make([]uint64, s.words)
		}
		for w := range s.words {
			gen[w] |= mask[w] & src[w]
		}
	}

	var exits []regionExit
	var exitIndex map[int]int
	addExit := func(key int, mask, src []uint64) {
		if isAllZero(mask) {
			return
		}
		idx := -1
		if exitIndex != nil {
			if found, ok := exitIndex[key]; ok {
				idx = found
			}
		} else {
			for i := range exits {
				if exits[i].key == key {
					idx = i
					break
				}
			}
		}
		if idx < 0 {
			bits := make([]uint64, s.words)
			if src != nil {
				for w := range s.words {
					bits[w] = mask[w] & src[w]
				}
			} else {
				copy(bits, mask)
			}
			if isAllZero(bits) {
				return
			}
			idx = len(exits)
			exits = append(exits, regionExit{key: key, through: bits})
			if exitIndex != nil {
				exitIndex[key] = idx
			} else if len(exits) >= 8 {
				exitIndex = make(map[int]int, len(exits))
				for i := range exits {
					exitIndex[exits[i].key] = i
				}
			}
			return
		}
		dst := exits[idx].through
		if src != nil {
			for w := range s.words {
				dst[w] |= mask[w] & src[w]
			}
		} else {
			orBits(dst, mask)
		}
	}

	for _, ex := range sum.exits {
		switch {
		case ex.key == 0:
			if c.nextCallID >= 0 {
				if s.callParent[c.nextCallID] == r {
					nextSum := s.composeCall(r, c.nextCallID)
					addGen(ex.through, nextSum.gen)
					for _, nex := range nextSum.exits {
						addExit(nex.key, ex.through, nex.through)
					}
				} else {
					addExit(-(c.nextCallID + 1), ex.through, nil)
				}
			} else if c.dest != nil && c.dest.Reachable {
				addExit(c.dest.Index()+1, ex.through, nil)
			}
		case ex.key < 0:
			innerCallID := -ex.key - 1
			if s.callParent[innerCallID] == r {
				subSum := s.composeCall(r, innerCallID)
				addGen(ex.through, subSum.gen)
				for _, sex := range subSum.exits {
					addExit(sex.key, ex.through, sex.through)
				}
			} else {
				addExit(ex.key, ex.through, nil)
			}
		default:
			addExit(ex.key, ex.through, nil)
		}
	}

	if isAllZero(gen) {
		gen = nil
	}
	res := regionSummary{gen: gen, exits: exits}
	s.callSummaries[callID] = res
	return res
}

func (s *finallySolver) buildLocalGraph(r int) *localRegionGraph {
	regionBlocks := s.ownerBlocks[r+1]
	count := len(regionBlocks)
	words := s.words
	g := &localRegionGraph{
		localDef:     make([]uint64, count*words),
		localGenInit: make([]uint64, count*words),
		backEdges:    make([][]localBackEdge, count),
	}
	addExitSeed := func(key int, seed localExitSeed) {
		if g.exitSeeds == nil {
			g.exitSeeds = make(map[int][]localExitSeed)
		}
		if _, exists := g.exitSeeds[key]; !exists {
			g.exitKeys = append(g.exitKeys, key)
		}
		g.exitSeeds[key] = append(g.exitSeeds[key], seed)
	}

	defSoFar := make([]uint64, words)
	for li, bi := range regionBlocks {
		blk := s.blocks[bi]
		if !blk.Reachable {
			continue
		}
		start := li * words
		hasCall := false
		for j := len(blk.Events) - 1; j >= 0; j-- {
			e := blk.Events[j]
			if e.variable < 0 {
				hasCall = true
				callID := ^e.variable
				if s.callParent[callID] == r {
					if cs := s.composeCall(r, callID); cs.gen != nil {
						orBits(g.localGenInit[start:start+words], cs.gen)
					}
				}
				continue
			}
			word, bit := e.variable/64, uint64(1)<<(e.variable%64)
			if e.write == nil {
				g.localGenInit[start+word] |= bit
			} else {
				g.localDef[start+word] |= bit
				g.localGenInit[start+word] &^= bit
			}
		}

		if hasCall {
			clear(defSoFar)
			fullDef := g.localDef[start : start+words]
			var seenFullDefCalls map[int]struct{}
			for _, e := range blk.Events {
				if e.variable >= 0 {
					if e.write != nil {
						defSoFar[e.variable/64] |= uint64(1) << (e.variable % 64)
					}
					continue
				}
				callID := ^e.variable
				isLocal := s.callParent[callID] == r
				var cs regionSummary
				if isLocal {
					cs = s.composeCall(r, callID)
					if len(cs.exits) == 0 {
						continue
					}
				}
				var defBefore []uint64
				if !slices.Equal(defSoFar, fullDef) {
					defBefore = make([]uint64, words)
					copy(defBefore, defSoFar)
				} else {
					if seenFullDefCalls != nil {
						if _, dup := seenFullDefCalls[callID]; dup {
							continue
						}
					} else {
						seenFullDefCalls = make(map[int]struct{}, 4)
					}
					seenFullDefCalls[callID] = struct{}{}
				}
				if isLocal {
					for _, ex := range cs.exits {
						if ex.key > 0 && s.blockOwner[ex.key-1] == r {
							targetBlk := ex.key - 1
							if s.blocks[targetBlk].Reachable {
								targetLocal := s.localIndex[targetBlk]
								g.backEdges[targetLocal] = append(g.backEdges[targetLocal], localBackEdge{
									pred:      li,
									mask:      ex.through,
									defBefore: defBefore,
								})
							}
						} else {
							addExitSeed(ex.key, localExitSeed{
								pred:      li,
								mask:      ex.through,
								defBefore: defBefore,
							})
						}
					}
				} else {
					addExitSeed(-(callID + 1), localExitSeed{
						pred:      li,
						defBefore: defBefore,
					})
				}
			}
		}

		if r >= 0 && blk == s.regions[r].endBlock {
			addExitSeed(0, localExitSeed{pred: li})
		} else {
			for _, successor := range blk.Successors {
				if !successor.Reachable {
					continue
				}
				si := successor.Index()
				if s.blockOwner[si] == r {
					targetLocal := s.localIndex[si]
					g.backEdges[targetLocal] = append(g.backEdges[targetLocal], localBackEdge{pred: li})
				} else {
					addExitSeed(si+1, localExitSeed{pred: li})
				}
			}
		}
	}
	return g
}

func (s *finallySolver) summarizeRegion(r int, g *localRegionGraph) {
	count := len(s.ownerBlocks[r+1])
	words := s.words
	entryLocal := s.localIndex[s.regions[r].entry.Index()]

	// 1. Compute pure `gen` of region `r` (empty liveness on all exits).
	localIn := make([]uint64, count*words)
	copy(localIn, g.localGenInit)
	queue := make([]int, 0, count)
	queued := make([]bool, count)
	for li := range count {
		if !isAllZero(localIn[li*words : (li+1)*words]) {
			queue = append(queue, li)
			queued[li] = true
		}
	}
	drainLocalWorklist(words, g.localDef, localIn, g.backEdges, queue, queued)
	if entryGen := localIn[entryLocal*words : (entryLocal+1)*words]; !isAllZero(entryGen) {
		res := make([]uint64, words)
		copy(res, entryGen)
		s.summaries[r].gen = res
	}

	// 2. Compute `through[r, exitKey]` for each distinct exit using sparse resets.
	if len(g.exitKeys) == 0 {
		return
	}
	clear(localIn)
	touched := make([]int, 0, 16)
	isTouched := make([]bool, count)
	for _, exitKey := range g.exitKeys {
		queue = queue[:0]
		for _, seed := range g.exitSeeds[exitKey] {
			li := seed.pred
			start := li * words
			def := g.localDef[start : start+words]
			if seed.defBefore != nil {
				def = seed.defBefore
			}
			changed := false
			for w := range words {
				bits := s.allOnes[w]
				if seed.mask != nil {
					bits = seed.mask[w]
				}
				incoming := localIn[start+w] | (bits &^ def[w])
				if incoming != localIn[start+w] {
					localIn[start+w] = incoming
					changed = true
				}
			}
			if changed {
				if !isTouched[li] {
					isTouched[li] = true
					touched = append(touched, li)
				}
				if !queued[li] {
					queue = append(queue, li)
					queued[li] = true
				}
			}
		}

		for len(queue) != 0 {
			li := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			queued[li] = false
			src := localIn[li*words : (li+1)*words]
			for _, edge := range g.backEdges[li] {
				pred := edge.pred
				pStart := pred * words
				def := g.localDef[pStart : pStart+words]
				if edge.defBefore != nil {
					def = edge.defBefore
				}
				changed := false
				for w, bits := range src {
					if edge.mask != nil {
						bits &= edge.mask[w]
					}
					incoming := localIn[pStart+w] | (bits &^ def[w])
					if incoming != localIn[pStart+w] {
						localIn[pStart+w] = incoming
						changed = true
					}
				}
				if changed {
					if !isTouched[pred] {
						isTouched[pred] = true
						touched = append(touched, pred)
					}
					if !queued[pred] {
						queue = append(queue, pred)
						queued[pred] = true
					}
				}
			}
		}

		if entryThru := localIn[entryLocal*words : (entryLocal+1)*words]; !isAllZero(entryThru) {
			res := make([]uint64, words)
			copy(res, entryThru)
			s.summaries[r].exits = append(s.summaries[r].exits, regionExit{key: exitKey, through: res})
		}

		for _, li := range touched {
			clear(localIn[li*words : (li+1)*words])
			isTouched[li] = false
		}
		touched = touched[:0]
	}
}

func drainLocalWorklist(
	words int,
	localDef, localIn []uint64,
	backEdges [][]localBackEdge,
	queue []int,
	queued []bool,
) {
	for len(queue) != 0 {
		li := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		queued[li] = false
		src := localIn[li*words : (li+1)*words]
		for _, edge := range backEdges[li] {
			pred := edge.pred
			pStart := pred * words
			def := localDef[pStart : pStart+words]
			if edge.defBefore != nil {
				def = edge.defBefore
			}
			changed := false
			for w, bits := range src {
				if edge.mask != nil {
					bits &= edge.mask[w]
				}
				incoming := localIn[pStart+w] | (bits &^ def[w])
				if incoming != localIn[pStart+w] {
					localIn[pStart+w] = incoming
					changed = true
				}
			}
			if changed && !queued[pred] {
				queue = append(queue, pred)
				queued[pred] = true
			}
		}
	}
}

func orBits(dst, src []uint64) {
	for w, bits := range src {
		dst[w] |= bits
	}
}

func isAllZero(bits []uint64) bool {
	for _, w := range bits {
		if w != 0 {
			return false
		}
	}
	return true
}

// markVariableBlockDead visits each event once instead of searching forward from every
// assignment. live starts at the block's exit and is consumed as scratch.
func markVariableBlockDead(blk *variableBlock, live []uint64, callLive [][]uint64, words int) {
	for i := len(blk.Events) - 1; i >= 0; i-- {
		e := blk.Events[i]
		if e.variable < 0 {
			callID := ^e.variable
			if callID < len(callLive) && callLive[callID] != nil {
				for w := range words {
					live[w] |= callLive[callID][w]
				}
			}
			continue
		}
		word, bit := e.variable/64, uint64(1)<<(e.variable%64)
		if e.write == nil {
			live[word] |= bit
		} else {
			if live[word]&bit != 0 {
				*e.write = false
			}
			live[word] &^= bit
		}
	}
}

// buildVariablePredecessors stores reachable successor edges in reverse as a compact
// adjacency list. scratch is reused as the worklist, with at most one pending
// entry per block.
func buildVariablePredecessors(blocks []*variableBlock) (offsets []int, predecessors []int, scratch []int) {
	offsets = make([]int, len(blocks)+1)
	for _, blk := range blocks {
		for _, successor := range blk.Successors {
			if successor.Reachable {
				offsets[successor.Index()+1]++
			}
		}
	}
	for i := 1; i < len(offsets); i++ {
		offsets[i] += offsets[i-1]
	}

	predecessors = make([]int, offsets[len(blocks)])
	scratch = make([]int, len(blocks))
	copy(scratch, offsets[:len(blocks)])
	for predecessor, blk := range blocks {
		for _, successor := range blk.Successors {
			if !successor.Reachable {
				continue
			}
			index := successor.Index()
			predecessors[scratch[index]] = predecessor
			scratch[index]++
		}
	}
	return offsets, predecessors, scratch[:0]
}
