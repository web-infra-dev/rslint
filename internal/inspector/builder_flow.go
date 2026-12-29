package inspector

import (
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

// Flow traversal limits prevent stack overflow and unbounded memory growth on
// cyclic loops, wide branch merges, or very large control-flow graphs.
const (
	maxFlowInfoDepth  = 16
	maxFlowInfoNodes  = 256
	maxFlowGraphNodes = 512
	maxFlowGraphEdges = 2048
)

// BuildFlowInfoWithDepth builds FlowInfo with a depth limit to avoid infinite
// recursion. Flow graphs can have cycles (loops) and wide fan-in labels, so
// traversal also tracks active cycles and enforces bounded depth and node caps.
func (b *Builder) BuildFlowInfoWithDepth(flow *ast.FlowNode, depth int) *FlowInfo {
	if flow == nil || depth <= 0 {
		return nil
	}
	if depth > maxFlowInfoDepth {
		depth = maxFlowInfoDepth
	}
	var visits int
	return b.buildFlowInfoWithDepth(flow, depth, nil, &visits)
}

func (b *Builder) buildFlowInfoWithDepth(flow *ast.FlowNode, depth int, active map[*ast.FlowNode]struct{}, visits *int) *FlowInfo {
	if flow == nil || depth <= 0 || *visits >= maxFlowInfoNodes {
		return nil
	}
	*visits++

	info := &FlowInfo{
		Flags:     uint32(flow.Flags),
		FlagNames: GetFlowFlagNames(flow.Flags),
	}
	// Build shallow node info if present
	if flow.Node != nil {
		info.Node = b.BuildShallowNodeInfo(flow.Node)
	}
	if depth <= 1 || *visits >= maxFlowInfoNodes {
		return info
	}
	if _, seen := active[flow]; seen {
		return info
	}
	if active == nil {
		active = make(map[*ast.FlowNode]struct{}, 4)
	}
	active[flow] = struct{}{}
	defer delete(active, flow)

	if flow.Antecedent != nil {
		info.Antecedent = b.buildFlowInfoWithDepth(flow.Antecedent, depth-1, active, visits)
	}
	if flow.Antecedents != nil && *visits < maxFlowInfoNodes {
		info.Antecedents = make([]*FlowInfo, 0)
		var seenLists map[*ast.FlowList]struct{}
		steps := 0
		for list := flow.Antecedents; list != nil && *visits < maxFlowInfoNodes; list = list.Next {
			steps++
			if steps > maxFlowInfoNodes {
				if seenLists == nil {
					seenLists = make(map[*ast.FlowList]struct{})
				}
				if _, dup := seenLists[list]; dup {
					break
				}
				seenLists[list] = struct{}{}
				if len(seenLists) >= maxFlowInfoNodes {
					break
				}
			}
			if list.Flow != nil {
				if ant := b.buildFlowInfoWithDepth(list.Flow, depth-1, active, visits); ant != nil {
					info.Antecedents = append(info.Antecedents, ant)
				}
			}
		}
	}
	return info
}

// BuildShallowFlowInfo builds minimal FlowInfo for nested flow nodes (depth=1, no antecedents)
func (b *Builder) BuildShallowFlowInfo(flow *ast.FlowNode) *FlowInfo {
	return b.BuildFlowInfoWithDepth(flow, 1)
}

// BuildFlowInfo builds FlowInfo from a FlowNode
// Uses depth=4 for the top-level flow to show a reasonable chain while avoiding cycles
// Also builds the complete flow graph for visualization
func (b *Builder) BuildFlowInfo(flow *ast.FlowNode) *FlowInfo {
	// Build with depth limit of 4 (top level + 3 nested levels)
	info := b.BuildFlowInfoWithDepth(flow, 4)
	if info != nil {
		// Build the bounded flow graph and attach to top-level
		info.Graph = b.BuildFlowGraph(flow)
	}
	return info
}

// flowNodeId returns a unique ID for a FlowNode using its pointer address
func flowNodeId(flow *ast.FlowNode) uint64 {
	return uint64(uintptr(unsafe.Pointer(flow)))
}

// BuildFlowGraph builds a bounded flow graph by BFS from flow. Every emitted
// edge connects nodes present in Nodes, and every returned node has a directed
// path of emitted edges to flow (no isolated/disconnected nodes). Truncated is
// set to true iff at least one reachable node or edge was omitted due to the
// node or edge cap.
func (b *Builder) BuildFlowGraph(flow *ast.FlowNode) *FlowGraph {
	if flow == nil {
		return nil
	}

	visited := make(map[*ast.FlowNode]struct{})
	nodes := make([]*FlowGraphNode, 0)
	edges := make([]*FlowEdge, 0)
	truncated := false

	// BFS to traverse reachable nodes within bounds
	queue := []*ast.FlowNode{flow}
	visited[flow] = struct{}{}

	addAntecedent := func(antecedent, current *ast.FlowNode) {
		if antecedent == nil {
			return
		}
		if len(edges) >= maxFlowGraphEdges {
			truncated = true
			return
		}
		if _, seen := visited[antecedent]; !seen {
			if len(visited) >= maxFlowGraphNodes {
				truncated = true
				return
			}
			visited[antecedent] = struct{}{}
			queue = append(queue, antecedent)
		}
		edges = append(edges, &FlowEdge{
			From: flowNodeId(antecedent),
			To:   flowNodeId(current),
		})
	}

	for head := 0; head < len(queue); head++ {
		current := queue[head]
		queue[head] = nil

		// Build node info
		node := &FlowGraphNode{
			Id:        flowNodeId(current),
			Flags:     uint32(current.Flags),
			FlagNames: GetFlowFlagNames(current.Flags),
		}
		if current.Node != nil {
			node.NodePos = current.Node.Pos()
			node.NodeEnd = current.Node.End()
			node.NodeKindName = current.Node.Kind.String()
			// Extract source text from the node's own SourceFile rather than
			// b.sourceFile, because a flow node may belong to another file or
			// be synthetic/detached.
			if nodeFile := ast.GetSourceFileOfNode(current.Node); nodeFile != nil {
				text := nodeFile.Text()
				pos, end := current.Node.Pos(), current.Node.End()
				if pos >= 0 && end >= pos && end <= len(text) && scanner.SkipTrivia(text, pos) <= end {
					node.NodeText = scanner.GetSourceTextOfNodeFromSourceFile(nodeFile, current.Node, false)
				}
			}
		}
		nodes = append(nodes, node)

		// Process antecedent
		addAntecedent(current.Antecedent, current)

		// Process antecedents (for labels)
		if current.Antecedents != nil {
			steps := 0
			for list := current.Antecedents; list != nil; list = list.Next {
				steps++
				if steps > maxFlowGraphEdges {
					if list.Flow != nil {
						truncated = true
					}
					break
				}
				addAntecedent(list.Flow, current)
			}
		}
	}

	return &FlowGraph{
		Nodes:     nodes,
		Edges:     edges,
		Truncated: truncated,
	}
}
