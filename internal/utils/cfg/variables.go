package cfg

// cspell:ignore worklist

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// VariableWrite identifies an assignment to a caller-resolved variable.
type VariableWrite struct {
	Node     *ast.Node
	Variable int
}

type variableEvent struct {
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
// Optional safeRead identifies identifier reads inside try blocks that are
// provably incapable of throwing so they do not synthesize spurious exception
// edges. Repeated input nodes and CFG copies of a write share one result;
// unreachable writes are excluded. The result order is unspecified. Inputs and
// compiler data are not modified.
//
// Restricted single-variable queries with identifier-only reads reuse binder
// flow. Other queries use the shared CFG's evaluation order and batched
// backward liveness.
func DeadWrites(
	root *ast.Node,
	reads map[*ast.Node]int,
	writes []VariableWrite,
	variableCount int,
	safeRead func(*ast.Node) bool,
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
	return deadWritesFromCFG(root, reads, writes, variableCount, hasExpressionReads, safeRead)
}

func deadWritesFromCFG(
	root *ast.Node,
	reads map[*ast.Node]int,
	writes []VariableWrite,
	variableCount int,
	hasExpressionReads bool,
	safeRead func(*ast.Node) bool,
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
	var finallyEntries map[*ast.Node][]*variableBlock
	b := newBuilder(hooks, nil)
	b.safeRead = safeRead
	b.inlineStatic = true
	b.onFinallyEntry = func(finallyBlock *ast.Node, normalEntry *variableBlock) {
		if finallyEntries == nil {
			finallyEntries = make(map[*ast.Node][]*variableBlock)
		}
		finallyEntries[finallyBlock] = append(finallyEntries[finallyBlock], normalEntry)
	}
	graph := b.build(root)
	words := (variableCount + 63) / 64
	liveIn := solveWriteLiveness(graph, variableCount)

	var readsByVar [][]*ast.Node
	var result []*ast.Node
	for index, write := range writes {
		if !dead[index] {
			continue
		}
		if len(finallyEntries) > 0 && liveIn != nil &&
			canEscapeCatchToFinally(write.Node, write.Variable, root, finallyEntries, reads, &readsByVar, variableCount, liveIn, words) {
			continue
		}
		result = append(result, write.Node)
	}
	return result
}

// canEscapeCatchToFinally reports whether write sits inside the `catch` block
// of an enclosing `try…catch…finally` in root whose `finally` block has a
// reachable live read of variable. Any exception thrown later in `catch` runs
// `finally` and can observe the written value, parallel to how `try`-block
// writes can escape to `catch`.
func canEscapeCatchToFinally(
	node *ast.Node,
	variable int,
	root *ast.Node,
	finallyEntries map[*ast.Node][]*variableBlock,
	reads map[*ast.Node]int,
	readsByVar *[][]*ast.Node,
	variableCount int,
	liveIn []uint64,
	words int,
) bool {
	word, bit := variable/64, uint64(1)<<(variable%64)
	previous := node
	for current := node.Parent; current != nil && current != root; current = current.Parent {
		if current.Kind == ast.KindTryStatement {
			stmt := current.AsTryStatement()
			if stmt.CatchClause == previous && stmt.FinallyBlock != nil {
				entries := finallyEntries[stmt.FinallyBlock]
				liveAtEntry := false
				for _, entry := range entries {
					if entry.Reachable && liveIn[entry.Index()*words+word]&bit != 0 {
						liveAtEntry = true
						break
					}
				}
				if liveAtEntry {
					if *readsByVar == nil {
						grouped := make([][]*ast.Node, variableCount)
						for read, v := range reads {
							grouped[v] = append(grouped[v], read)
						}
						*readsByVar = grouped
					}
					fbPos, fbEnd := stmt.FinallyBlock.Pos(), stmt.FinallyBlock.End()
					for _, read := range (*readsByVar)[variable] {
						if fbPos <= read.Pos() && read.End() <= fbEnd {
							return true
						}
					}
				}
			}
		}
		previous = current
	}
	return false
}

// solveWriteLiveness solves backward liveness for all variables together. Each
// variable occupies one bit, avoiding a scan of every event for every symbol.
// It returns the per-block live-in bit sets (nil for the single-block fast path).
func solveWriteLiveness(graph *Graph[variableEvent], variableCount int) []uint64 {
	words := (variableCount + 63) / 64
	blocks := graph.Blocks
	if len(blocks) == 1 && len(blocks[0].Successors) == 0 {
		markVariableBlockDead(blocks[0], make([]uint64, words))
		return nil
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

	// A block's live-in set only grows. Propagate it to predecessors, retaining
	// each predecessor's use set and killing values it defines. A block can be
	// queued again after it is popped, which is necessary for loop back edges.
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

	for i, blk := range blocks {
		markVariableBlockDead(blk, liveOut[i*words:(i+1)*words])
	}
	return liveIn
}

// markVariableBlockDead visits each event once instead of searching forward from every
// assignment. live starts at the block's exit and is consumed as scratch.
func markVariableBlockDead(blk *variableBlock, live []uint64) {
	for i := len(blk.Events) - 1; i >= 0; i-- {
		e := blk.Events[i]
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
