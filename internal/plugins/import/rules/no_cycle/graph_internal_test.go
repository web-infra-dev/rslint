package no_cycle

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	graph_utils "github.com/web-infra-dev/rslint/internal/utils/graph"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// The rule's fixtures can only describe graphs someone is willing to write out
// as files, which in practice means short chains back to the linted file. The
// component numbering they exercise is a fraction of what the rule depends on,
// so the shapes that decide whether it is right — a component reached but not
// joined, a cross edge into a finished component, components sharing a member —
// are given to computeGroups directly here, as adjacency lists.
//
// Only the partition is contractual. Which number a component gets is an
// artifact of the order the traversal happens to finish in, and nothing reads
// the numbers for anything but equality.

// graphFor builds the part of a moduleGraph that tarjanVisit reads. -1 stands
// for a reference that resolves to nothing the rule follows.
func graphFor(adjacency [][]int32) *moduleGraph {
	count := len(adjacency)
	graph := &moduleGraph{
		nodes:     make([]moduleNode, count),
		group:     make([]int32, count),
		explored:  make([]atomic.Bool, count),
		nodeState: make([]atomic.Uint32, count),
		nodeOnce:  make([]sync.Once, count),
		nextGroup: 1,
	}
	for node, edges := range adjacency {
		graph.nodes[node].edge = edges
		graph.nodeState[node].Store(nodePopulated)
	}
	return graph
}

func computeGroups(graph *moduleGraph) {
	for root := range len(graph.nodes) {
		if graph.group[root] == 0 {
			graph.tarjanVisit(int32(root), nil)
		}
	}
}

// componentsOf reads a numbering back as the partition it describes: each
// component's members ascending, the components ordered by their first member.
func componentsOf(group []int32) [][]int {
	byNumber := make(map[int32][]int, len(group))
	for node, number := range group {
		byNumber[number] = append(byNumber[number], node)
	}
	components := make([][]int, 0, len(byNumber))
	for _, members := range byNumber {
		components = append(components, members)
	}
	slices.SortFunc(components, func(a, b []int) int { return a[0] - b[0] })
	return components
}

func TestComputeGroups(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		adjacency [][]int32
		want      [][]int
	}{
		{
			name:      "a graph with no files has no components",
			adjacency: [][]int32{},
			want:      [][]int{},
		},
		{
			name:      "files that import nothing each stand alone",
			adjacency: [][]int32{nil, nil, nil},
			want:      [][]int{{0}, {1}, {2}},
		},
		{
			name:      "references the rule does not follow are not edges",
			adjacency: [][]int32{{-1, -1}, {-1}},
			want:      [][]int{{0}, {1}},
		},
		{
			name:      "a file importing itself is still one component",
			adjacency: [][]int32{{0}},
			want:      [][]int{{0}},
		},
		{
			name:      "a chain joins nothing",
			adjacency: [][]int32{{1}, {2}, nil},
			want:      [][]int{{0}, {1}, {2}},
		},
		{
			name:      "two files importing each other share a component",
			adjacency: [][]int32{{1}, {0}},
			want:      [][]int{{0, 1}},
		},
		{
			name:      "a three file cycle shares a component",
			adjacency: [][]int32{{1}, {2}, {0}},
			want:      [][]int{{0, 1, 2}},
		},
		{
			// Two cycles through one shared file are one component, not two:
			// every member reaches every other through it.
			name:      "cycles sharing a file are one component",
			adjacency: [][]int32{{1}, {0, 2}, {1}},
			want:      [][]int{{0, 1, 2}},
		},
		{
			// The regression this shape exists for: 3 is visited after the
			// component {1,2} has already been closed and popped, and its edge
			// into 1 must not pull 3 — and through it the root 0 — into that
			// component. Reaching a component is not joining it, which is the
			// whole premise of the rule's pruning.
			name:      "an edge into a closed component does not join it",
			adjacency: [][]int32{{1, 3}, {2}, {1}, {1}},
			want:      [][]int{{0}, {1, 2}, {3}},
		},
		{
			name:      "components joined by a one way edge stay apart",
			adjacency: [][]int32{{1}, {0, 2}, {3}, {2}},
			want:      [][]int{{0, 1}, {2, 3}},
		},
		{
			// Nothing connects these, so the traversal reaches the second only
			// by starting a new root.
			name:      "components in separate roots are found",
			adjacency: [][]int32{{1}, {0}, {3}, {2}},
			want:      [][]int{{0, 1}, {2, 3}},
		},
		{
			name:      "duplicate edges to the same target stay one component",
			adjacency: [][]int32{{1, 1}, {0, 0}},
			want:      [][]int{{0, 1}},
		},
		{
			name:      "cross edge to an active stack member within the same SCC",
			adjacency: [][]int32{{1, 2}, {3}, {3}, {0}},
			want:      [][]int{{0, 1, 2, 3}},
		},
		{
			// Tarjan's own worked example, renumbered from zero: a graph with
			// nested back edges, cross edges between components, and a self
			// loop, all at once.
			name: "the classic worked example",
			adjacency: [][]int32{
				{1},
				{2},
				{0},
				{1, 2, 4},
				{3, 5},
				{2, 6},
				{5},
				{4, 6, 7},
			},
			want: [][]int{{0, 1, 2}, {3, 4}, {5, 6}, {7}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			graph := graphFor(tt.adjacency)
			computeGroups(graph)

			if len(graph.group) != len(tt.adjacency) {
				t.Fatalf("numbered %d files, want %d", len(graph.group), len(tt.adjacency))
			}
			got := componentsOf(graph.group)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("components = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestComputeGroupsHandlesADeepChain locks in that the depth of an import chain
// is bounded by the heap rather than by the goroutine stack, which is why the
// traversal carries its own stack. The chain is far longer than any real
// project's, and a recursive traversal of it is not something this test can
// prove impossible — it fixes the answer for a shape nobody would write out as
// fixtures.
func TestComputeGroupsHandlesADeepChain(t *testing.T) {
	t.Parallel()

	const files = 100_000
	// One backing array for every edge list, so the chain costs one allocation
	// rather than one per file.
	backing := make([]int32, files)
	adjacency := make([][]int32, files)
	for node := range files - 1 {
		backing[node] = int32(node + 1)
		adjacency[node] = backing[node : node+1]
	}

	graph := graphFor(adjacency)
	computeGroups(graph)

	seen := make(map[int32]bool, files)
	for _, number := range graph.group {
		seen[number] = true
	}
	if len(seen) != files {
		t.Fatalf("a chain produced %d components, want %d", len(seen), files)
	}
}

// TestWithheldDynamicEdges locks in what allowUnsafeDynamicCyclicDependency
// withholds: a target, not a reference. A file that both imports a module
// dynamically and imports it outright stops reaching it either way, which is
// what upstream does and what the whole-file wording of the option means.
func TestWithheldDynamicEdges(t *testing.T) {
	t.Parallel()

	dynamic := program.ModuleEdge{Kind: program.ModuleReferenceDynamicImport}
	static := program.ModuleEdge{Kind: program.ModuleReferenceImport}

	t.Run("a file with no dynamic import keeps its own edges", func(t *testing.T) {
		t.Parallel()

		node := &moduleNode{edges: []program.ModuleEdge{static, static}, edge: []int32{1, 2}}
		expand := withheldDynamicEdges(node)
		if &expand[0] != &node.edge[0] {
			t.Fatal("expected the edge slice itself, not a copy")
		}
	})

	t.Run("a dynamically imported target is withheld", func(t *testing.T) {
		t.Parallel()

		node := &moduleNode{edges: []program.ModuleEdge{dynamic, static}, edge: []int32{1, 2}}
		if got := withheldDynamicEdges(node); !reflect.DeepEqual(got, []int32{-1, 2}) {
			t.Fatalf("expand = %v, want [-1 2]", got)
		}
	})

	t.Run("a static reference to a withheld target is withheld too", func(t *testing.T) {
		t.Parallel()

		node := &moduleNode{edges: []program.ModuleEdge{static, dynamic, static}, edge: []int32{1, 1, 2}}
		if got := withheldDynamicEdges(node); !reflect.DeepEqual(got, []int32{-1, -1, 2}) {
			t.Fatalf("expand = %v, want [-1 -1 2]", got)
		}
	})

	t.Run("an unfollowed dynamic reference withholds nothing", func(t *testing.T) {
		t.Parallel()

		node := &moduleNode{edges: []program.ModuleEdge{dynamic, static}, edge: []int32{-1, 2}}
		if got := withheldDynamicEdges(node); !reflect.DeepEqual(got, []int32{-1, 2}) {
			t.Fatalf("expand = %v, want [-1 2]", got)
		}
	})
}

func TestTarjanVisitIncrementalOrderIndependence(t *testing.T) {
	t.Parallel()

	// Classic Tarjan graph plus a disconnected component {8, 9} that should
	// remain unvisited until explicitly requested.
	adjacency := [][]int32{
		{1},
		{2},
		{0},
		{1, 2, 4},
		{3, 5},
		{2, 6},
		{5},
		{4, 6, 7},
		{9},
		{8},
	}
	wantAll := [][]int{{0, 1, 2}, {3, 4}, {5, 6}, {7}, {8, 9}}

	for name, order := range map[string][]int32{
		"reverse":      {7, 6, 5, 4, 3, 2, 1, 0},
		"middle-first": {3, 7, 0, 5},
		"bottom-up":    {0, 5, 3, 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			graph := graphFor(adjacency)
			for _, root := range order {
				graph.tarjanVisit(root, nil)
			}
			for node := range 8 {
				if !graph.explored[node].Load() || graph.group[node] == 0 {
					t.Fatalf("reachable node %d was not finalized (explored=%t, group=%d)", node, graph.explored[node].Load(), graph.group[node])
				}
			}
			// Disconnected nodes 8 and 9 must remain unexplored until requested.
			for _, node := range []int32{8, 9} {
				if graph.explored[node].Load() || graph.group[node] != 0 {
					t.Fatalf("disconnected node %d was visited prematurely (explored=%t, group=%d)", node, graph.explored[node].Load(), graph.group[node])
				}
			}
			graph.tarjanVisit(8, nil)
			for _, node := range []int32{8, 9} {
				if !graph.explored[node].Load() || graph.group[node] == 0 {
					t.Fatalf("node %d was not finalized after visiting root 8 (explored=%t, group=%d)", node, graph.explored[node].Load(), graph.group[node])
				}
			}
			if got := componentsOf(graph.group); !reflect.DeepEqual(got, wantAll) {
				t.Fatalf("incremental components = %v, want %v", got, wantAll)
			}
		})
	}
}

func TestTarjanVisitPanicRestoresScratch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		prepareCount int
	}{
		{name: "dense", prepareCount: 3},
		{name: "sparse", prepareCount: maxPooledTarjanNodes + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adjacency := [][]int32{{1}, {2}, {0}}
			graph := graphFor(adjacency)

			// Pass the exact same scratch explicitly to both searches so the
			// test deterministically catches any missing reset regardless of
			// sync.Pool scheduling or GC.
			scratch := &tarjanScratch{}
			scratch.prepare(tc.prepareCount)

			panicked := false
			func() {
				defer func() {
					if r := recover(); r != nil {
						panicked = true
					}
				}()
				graph.tarjanVisitWithScratch(0, func(node int32) {
					if node == 2 {
						panic("injected prepareNode failure")
					}
				}, scratch)
			}()
			if !panicked {
				t.Fatal("expected prepareNode panic")
			}

			for i, idx := range scratch.visitIndex {
				if idx != 0 {
					t.Fatalf("scratch.visitIndex[%d] = %d after panic, want 0", i, idx)
				}
			}
			if len(scratch.visitMap) != 0 {
				t.Fatalf("len(scratch.visitMap) = %d after panic, want 0", len(scratch.visitMap))
			}
			if len(scratch.touched) != 0 || len(scratch.component) != 0 || len(scratch.pending) != 0 {
				t.Fatalf("scratch buffers not cleared after panic: touched=%d component=%d pending=%d",
					len(scratch.touched), len(scratch.component), len(scratch.pending))
			}

			// Reusing the exact same scratch must compute the full SCC cleanly.
			scratch.prepare(tc.prepareCount)
			graph.tarjanVisitWithScratch(0, nil, scratch)
			if got := componentsOf(graph.group); !reflect.DeepEqual(got, [][]int{{0, 1, 2}}) {
				t.Fatalf("components after panic recovery = %v, want [[0 1 2]]", got)
			}
		})
	}
}

func TestEnsureExploredAbovePoolLimitUsesSparsePrefetchAndTarjan(t *testing.T) {
	const (
		totalNodes = maxPooledTarjanNodes + 1
		entries    = 512
		leaf       = 0
	)
	adjacency := make([][]int32, totalNodes)
	leafEdge := []int32{leaf}
	for i := 1; i <= entries; i++ {
		adjacency[i] = leafEdge
	}

	graph := graphFor(adjacency)
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			for i := 0; i <= entries; i++ {
				graph.group[i] = 0
				graph.explored[i].Store(false)
			}
			graph.nextGroup = 1
			b.StartTimer()
			for i := 1; i <= entries; i++ {
				graph.ensureExplored(program.ModuleGraph{}, int32(i))
			}
		}
	})
	if graph.group[leaf] == 0 {
		t.Fatal("leaf was not explored")
	}
	for i := 1; i <= entries; i++ {
		if graph.group[i] == 0 || graph.group[i] == graph.group[leaf] {
			t.Fatalf("entry %d got unexpected group %d (leaf=%d)", i, graph.group[i], graph.group[leaf])
		}
	}
	if graph.group[totalNodes-1] != 0 {
		t.Fatal("unreferenced tail node should remain unexplored")
	}
	// Both prefetchReachable and tarjanVisit switch to pooled sparse maps above
	// maxPooledTarjanNodes, keeping 512 full ensureExplored calls well under 1 MiB.
	if bytesPerOp := res.AllocedBytesPerOp(); bytesPerOp > 1024*1024 {
		t.Fatalf("512 ensureExplored calls over %d-node graph allocated %d B/op (want <= 1 MiB)", totalNodes, bytesPerOp)
	}
}

func TestTarjanVisitAbovePoolLimitUsesSparseIndex(t *testing.T) {
	const (
		totalNodes = maxPooledTarjanNodes + 1
		entries    = 512
		leaf       = 0
	)
	// Node 0 is the shared leaf; nodes 1..512 each import leaf; remaining
	// 65,024 nodes are unreferenced.
	adjacency := make([][]int32, totalNodes)
	leafEdge := []int32{leaf}
	for i := 1; i <= entries; i++ {
		adjacency[i] = leafEdge
	}

	graph := graphFor(adjacency)
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			for i := 0; i <= entries; i++ {
				graph.group[i] = 0
				graph.explored[i].Store(false)
			}
			graph.nextGroup = 1
			b.StartTimer()
			for i := 1; i <= entries; i++ {
				graph.tarjanVisit(int32(i), nil)
			}
		}
	})
	if graph.group[leaf] == 0 {
		t.Fatal("leaf was not explored")
	}
	for i := 1; i <= entries; i++ {
		if graph.group[i] == 0 || graph.group[i] == graph.group[leaf] {
			t.Fatalf("entry %d got unexpected group %d (leaf=%d)", i, graph.group[i], graph.group[leaf])
		}
	}
	if graph.group[totalNodes-1] != 0 {
		t.Fatal("unreferenced tail node should remain unexplored")
	}
	// Previously, crossing maxPooledTarjanNodes allocated 512 * 256 KiB (~128 MiB)
	// of dense visitIndex slices per pass. With the sparse visitMap, 512 searches
	// allocate O(visited) bytes (well under 1 MiB).
	if bytesPerOp := res.AllocedBytesPerOp(); bytesPerOp > 1024*1024 {
		t.Fatalf("512 searches over %d-node graph allocated %d B/op (want <= 1 MiB)", totalNodes, bytesPerOp)
	}
}

func TestEnsureExploredHandlesUnreferencedFilesWithoutRetainingScratch(t *testing.T) {
	t.Parallel()

	const root = "/no-cycle-tarjan-release"
	fileA := tspath.ResolvePath(root, "a.ts")
	fileB := tspath.ResolvePath(root, "b.ts")
	fileGlobals := tspath.ResolvePath(root, "globals.d.ts")
	fileIgnored := tspath.ResolvePath(root, "ignored.ts")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileA:       `import "./b"; export const a = 1;`,
		fileB:       `import "./a"; export const b = 1;`,
		fileGlobals: `declare global { interface Window { customFlag?: boolean } } export {};`,
		fileIgnored: `export const ignored = 1;`,
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{fileA, fileB, fileGlobals, fileIgnored},
		Host:          hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	settings := import_utils.SettingsFor(program.BindContext(rule.RuleContext{
		Settings: map[string]interface{}{
			"import/ignore": []interface{}{`/ignored\.ts$`},
		},
	}, p))
	opts := ruleOptions{
		maxDepth:       unlimitedDepth,
		referenceKinds: program.ESModuleReferences,
	}
	sourceGraph := p.ModuleGraph()
	graph := newModuleGraph(sourceGraph, settings, opts)

	if len(graph.index) != 4 {
		t.Fatalf("indexed universe node count = %d, want 4", len(graph.index))
	}
	idxA := graph.index[p.GetSourceFile(fileA).PathKey()]
	idxB := graph.index[p.GetSourceFile(fileB).PathKey()]
	idxGlobals := graph.index[p.GetSourceFile(fileGlobals).PathKey()]
	idxIgnored := graph.index[p.GetSourceFile(fileIgnored).PathKey()]

	// Exclusion is evaluated lazily: unvisited files stay unknown upfront.
	for _, idx := range []int32{idxA, idxB, idxGlobals, idxIgnored} {
		if got := graph.excluded[idx].Load(); got != nodeExclusionUnknown {
			t.Fatalf("node %d exclusion state = %d before exploration, want nodeExclusionUnknown", idx, got)
		}
	}
	if _, ok := graph.lookupIncludedNode(sourceGraph, p.GetSourceFile(fileIgnored).PathKey(), ""); ok {
		t.Fatal("ignored.ts must be excluded when looked up lazily")
	}
	if got := graph.excluded[idxIgnored].Load(); got != nodeExcluded {
		t.Fatalf("ignored.ts exclusion state = %d, want nodeExcluded", got)
	}

	// Exploring component {a, b} leaves unreferenced globals.d.ts unexplored,
	// yet moduleGraph stores only finalized component IDs (zero Tarjan buffers).
	graph.ensureExplored(sourceGraph, idxA)
	if !graph.explored[idxA].Load() || !graph.explored[idxB].Load() || graph.explored[idxGlobals].Load() {
		t.Fatalf("unexpected explored flags: a=%t b=%t globals=%t", graph.explored[idxA].Load(), graph.explored[idxB].Load(), graph.explored[idxGlobals].Load())
	}
	if graph.group[idxA] <= 0 || graph.group[idxA] != graph.group[idxB] || graph.group[idxGlobals] != 0 {
		t.Fatalf("unexpected SCC groups after partial search: a=%d b=%d globals=%d", graph.group[idxA], graph.group[idxB], graph.group[idxGlobals])
	}
	if got := graph.excluded[idxGlobals].Load(); got != nodeExclusionUnknown {
		t.Fatalf("unreferenced globals.d.ts exclusion state = %d, want nodeExclusionUnknown", got)
	}

	// Verify pooled scratch returned clean (zeroed visitIndex and empty stacks)
	// and can also explore the remaining unreferenced node without leaking state.
	graph.ensureExplored(sourceGraph, idxGlobals)
	if !graph.explored[idxGlobals].Load() || graph.group[idxGlobals] >= 0 || graph.group[idxGlobals] == graph.group[idxA] {
		t.Fatalf("unexpected SCC groups after full search: a=%d b=%d globals=%d", graph.group[idxA], graph.group[idxB], graph.group[idxGlobals])
	}

	// Subsequent ensureExplored and direct tarjanVisit calls remain safe no-ops.
	for _, idx := range []int32{idxA, idxB, idxGlobals} {
		graph.ensureExplored(sourceGraph, idx)
		graph.tarjanVisit(idx, nil)
	}
}

func TestModuleGraphDetachesSourceFilesAndText(t *testing.T) {
	type textSpan struct {
		base uintptr
		end  uintptr
	}

	var (
		weakFiles     []weak.Pointer[ast.SourceFile]
		spans         []textSpan
		retainedGraph *moduleGraph
		idxA          int32
		idxB          int32
		opts          ruleOptions
	)

	func() {
		const root = "/no-cycle-detach"
		fileA := tspath.ResolvePath(root, "a.ts")
		fileB := tspath.ResolvePath(root, "b.ts")
		fileC := tspath.ResolvePath(root, "c.ts")

		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			fileA: strings.Join([]string{
				`export const a = 1;`,
				`import "./b";`,
			}, "\n"),
			fileB: strings.Join([]string{
				`export const b = 1;`,
				``,
				`import "./c";`,
			}, "\n"),
			fileC: strings.Join([]string{
				`export const c = 1;`,
				`export const c2 = 2;`,
				`export const c3 = 3;`,
				`import("./a");`,
			}, "\n"),
		})
		p, err := program.NewFromRoots(program.RootOptions{
			RootFileNames: []string{fileA, fileB, fileC},
			Host:          hostfs.CreateCompilerHost(root, fs),
			CompilerOptions: &core.CompilerOptions{
				NoLib:            core.TSTrue,
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
			},
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}

		for _, sf := range p.SourceFiles() {
			weakFiles = append(weakFiles, weak.Make(sf))
			txt := sf.Text()
			if len(txt) > 0 {
				base := uintptr(unsafe.Pointer(unsafe.StringData(txt)))
				spans = append(spans, textSpan{base: base, end: base + uintptr(len(txt))})
			}
		}

		settings := import_utils.SettingsFor(program.BindContext(rule.RuleContext{}, p))
		opts = ruleOptions{
			maxDepth:       unlimitedDepth,
			referenceKinds: program.ESModuleReferences,
		}
		sourceGraph := p.ModuleGraph()
		retainedGraph = newModuleGraph(sourceGraph, settings, opts)
		idxA = retainedGraph.index[p.GetSourceFile(fileA).PathKey()]
		idxB = retainedGraph.index[p.GetSourceFile(fileB).PathKey()]
		retainedGraph.ensureExplored(sourceGraph, idxA)
	}()

	for _, node := range retainedGraph.nodes {
		for _, edge := range node.edges {
			if edge.Attributes.Node != nil {
				t.Errorf("edge %q retained Attributes.Node != nil", edge.SpecifierText)
			}
			for _, s := range []string{edge.SpecifierText, edge.ResolvedPath, edge.TargetPathKey.AsString(), edge.Attributes.Key()} {
				if s == "" {
					continue
				}
				ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
				for _, span := range spans {
					if ptr >= span.base && ptr < span.end {
						t.Errorf("moduleGraph edge string %q aliases SourceFile.Text()", s)
					}
				}
			}
		}
	}

	deadline := time.Now().Add(10 * time.Second)
	collected := false
	for time.Now().Before(deadline) {
		alive := 0
		for _, wp := range weakFiles {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			collected = true
			break
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if !collected {
		t.Fatal("no_cycle moduleGraph pinned *ast.SourceFile across GC")
	}

	// Verify route materialization still produces exact 1-based lines after GC.
	scratch := acquireBFSScratch(len(retainedGraph.nodes))
	defer releaseBFSScratch(scratch)
	route, found := retainedGraph.detectCycle(opts, idxA, scratch, idxB)
	want := []routeStep{{value: "./c", line: 3}}
	if !found || !reflect.DeepEqual(route, want) {
		t.Fatalf("detectCycle after GC = (%+v, %v), want (%+v, true)", route, found, want)
	}
	runtime.KeepAlive(retainedGraph)
}

func TestModuleGraphConcurrentPrefetchAndExploreRaceFree(t *testing.T) {
	t.Parallel()

	const (
		root      = "/no-cycle-concurrent"
		fileCount = 48
		batchSize = 4
		workers   = 16
	)

	// Build a 48-file graph with multiple cycles, overlapping figure-eight
	// cycles, a dynamic import cycle edge, cross edges between SCCs, and
	// acyclic chains spanning across all streamed batches.
	edges := map[int][]int{
		// 4-cycle: 0 -> 1 -> 2 -> 3 -> 0, with cross edge 2 -> 4
		0: {1},
		1: {2},
		2: {3, 4},
		3: {0},
		// Figure-eight SCC: {4, 5, 6, 7, 8} with cross edge 6 -> 9
		4: {5},
		5: {6, 7},
		6: {4, 9},
		7: {8},
		8: {5},
		// 6-cycle: 9 -> 10 -> 11 -> 12 -> 13 -> 14 -> 9 with tail 12 -> 21 -> 22
		9:  {10},
		10: {11},
		11: {12},
		12: {13, 21},
		13: {14},
		14: {9},
		// Chains feeding into cycles
		15: {16},
		16: {0},
		17: {18},
		18: {4},
		19: {20},
		20: {9},
		21: {22},
	}
	for i := 23; i < fileCount-1; i++ {
		edges[i] = append(edges[i], i+1)
		if i+5 < fileCount {
			edges[i] = append(edges[i], i+5)
		}
	}

	rootFiles := make([]string, fileCount)
	overlay := make(map[string]string, fileCount)
	for i := range fileCount {
		name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		rootFiles[i] = name
		var b strings.Builder
		fmt.Fprintf(&b, "export const v%d = %d;\n", i, i)
		for _, target := range edges[i] {
			if i == 14 && target == 9 {
				fmt.Fprintf(&b, "export const dyn = import('./f_%02d');\n", target)
			} else {
				fmt.Fprintf(&b, "import './f_%02d';\n", target)
			}
		}
		overlay[name] = b.String()
	}

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	compilerOpts := &core.CompilerOptions{
		NoLib:            core.TSTrue,
		Module:           core.ModuleKindESNext,
		ModuleResolution: core.ModuleResolutionKindBundler,
	}

	monoProg, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   rootFiles,
		Host:            hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: compilerOpts,
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("monolithic NewFromRoots: %v", err)
	}

	universe, err := program.NewRootUniverse(program.RootUniverseOptions{
		RootFileNames:   rootFiles,
		Host:            hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: compilerOpts,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	batches := make([]*program.Program, 0, fileCount/batchSize)
	for start := 0; start < fileCount; start += batchSize {
		batchProg, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   rootFiles[start : start+batchSize],
			CompilerOptions: compilerOpts,
			Universe:        universe,
		})
		if err != nil {
			t.Fatalf("batch NewFromRoots(%d): %v", start, err)
		}
		batches = append(batches, batchProg)
	}

	opts := ruleOptions{
		maxDepth:       unlimitedDepth,
		referenceKinds: program.ESModuleReferences,
	}
	monoSettings := import_utils.SettingsFor(program.BindContext(rule.RuleContext{}, monoProg))
	monoGraph := newModuleGraph(monoProg.ModuleGraph(), monoSettings, opts)
	for i := range int32(fileCount) {
		monoGraph.ensureExplored(monoProg.ModuleGraph(), i)
	}

	streamSettings := import_utils.SettingsFor(program.BindContext(rule.RuleContext{}, batches[0]))
	streamGraph := newModuleGraph(batches[0].ModuleGraph(), streamSettings, opts)

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := range workers {
		go func(workerID int) {
			defer wg.Done()
			<-start
			// Each worker visits all nodes in a distinct stepped order using
			// the batch Program owning each node so concurrent workers contend
			// on prefetchReachable, ensureNodePopulated, and tarjanVisit.
			stride := (workerID*2 + 1) % fileCount
			if stride == 0 {
				stride = 1
			}
			for step := range fileCount {
				idx := (workerID*3 + step*stride) % fileCount
				streamGraph.ensureExplored(batches[idx/batchSize].ModuleGraph(), int32(idx))
			}
		}(w)
	}
	close(start)
	wg.Wait()

	for i := range fileCount {
		if !streamGraph.explored[i].Load() {
			t.Fatalf("node %d was not marked explored", i)
		}
		if got := streamGraph.nodeState[i].Load(); got != nodePopulated {
			t.Fatalf("node %d state = %d, want nodePopulated (%d)", i, got, nodePopulated)
		}
	}

	wantComponents := componentsOf(monoGraph.group)
	gotComponents := componentsOf(streamGraph.group)
	if !reflect.DeepEqual(gotComponents, wantComponents) {
		t.Fatalf("SCC partition mismatch:\ngot =%v\nwant=%v", gotComponents, wantComponents)
	}

	for i := range int32(fileCount) {
		wantNode := &monoGraph.nodes[i]
		gotNode := &streamGraph.nodes[i]
		if !reflect.DeepEqual(gotNode.edge, wantNode.edge) {
			t.Fatalf("node %d edges mismatch: got=%v want=%v", i, gotNode.edge, wantNode.edge)
		}
		for _, target := range wantNode.edge {
			if target < 0 {
				continue
			}
			wantScratch := acquireBFSScratch(len(monoGraph.nodes))
			wantRoute, wantFound := monoGraph.detectCycle(opts, i, wantScratch, target)
			releaseBFSScratch(wantScratch)

			gotScratch := acquireBFSScratch(len(streamGraph.nodes))
			gotRoute, gotFound := streamGraph.detectCycle(opts, i, gotScratch, target)
			releaseBFSScratch(gotScratch)
			if gotFound != wantFound || !reflect.DeepEqual(gotRoute, wantRoute) {
				t.Fatalf("detectCycle(%d -> %d) mismatch: got=(%+v, %v) want=(%+v, %v)", i, target, gotRoute, gotFound, wantRoute, wantFound)
			}
		}
	}
}

func TestSingletonSCCFastRejectMarker(t *testing.T) {
	t.Parallel()

	// 0 -> 1 (acyclic singleton), 1 -> 2 (acyclic singleton),
	// 2 -> 3 & 3 -> 2 (2-node cycle), 4 -> 4 (self-loop singleton),
	// 5 -> 4 (acyclic singleton pointing to self-loop).
	adjacency := [][]int32{
		{1},
		{2},
		{3},
		{2},
		{4},
		{4},
	}
	graph := graphFor(adjacency)
	for i := range graph.nodes {
		graph.nodes[i].edges = make([]program.ModuleEdge, len(graph.nodes[i].edge))
		graph.nodes[i].expand = graph.nodes[i].edge
	}
	computeGroups(graph)

	// Acyclic singletons receive unique negative IDs and reject in O(1).
	for _, node := range []int32{0, 1, 5} {
		if graph.group[node] >= 0 {
			t.Fatalf("acyclic singleton %d got group %d, want < 0", node, graph.group[node])
		}
		if graph.hasCyclicCandidate(ruleOptions{}, node) {
			t.Fatalf("acyclic singleton %d unexpectedly reported hasCyclicCandidate=true", node)
		}
		if graph.isReportCandidate(ruleOptions{}, node, 0) {
			t.Fatalf("acyclic singleton %d unexpectedly reported isReportCandidate=true", node)
		}
	}
	if graph.group[0] == graph.group[1] || graph.group[1] == graph.group[5] || graph.group[0] == graph.group[5] {
		t.Fatalf("acyclic singletons must retain distinct group IDs: %v", []int32{graph.group[0], graph.group[1], graph.group[5]})
	}

	// Self-loop singleton keeps a positive ID, but self-imports are still not
	// reportable by import/no-cycle.
	if graph.group[4] <= 0 {
		t.Fatalf("self-loop singleton 4 got group %d, want > 0", graph.group[4])
	}
	if graph.hasCyclicCandidate(ruleOptions{}, 4) || graph.isReportCandidate(ruleOptions{}, 4, 0) {
		t.Fatal("self-loop singleton must not be a cycle report candidate")
	}

	// Multi-node SCC keeps a shared positive ID and reports candidates.
	if graph.group[2] <= 0 || graph.group[2] != graph.group[3] {
		t.Fatalf("2-node cycle got groups (%d, %d), want matching > 0", graph.group[2], graph.group[3])
	}
	if !graph.hasCyclicCandidate(ruleOptions{}, 2) || !graph.isReportCandidate(ruleOptions{}, 2, 0) {
		t.Fatal("2-node cycle member 2 must be a report candidate")
	}
}

func TestBFSScratchPoolingCapAndSparseCycle(t *testing.T) {
	t.Parallel()

	// Oversized queue slices are dropped on resetForPool so giant graphs never
	// pin memory in bfsScratchPool, while normal-sized slices keep their backing
	// capacity for reuse. Test directly on a test-owned scratch so no field is
	// read after returning the buffer to sync.Pool.
	var s bfsScratch
	s.visited.Reset(16)
	s.queue = make([]queuedModule, 3, 16)
	s.resetForPool()
	if len(s.queue) != 0 || cap(s.queue) != 16 {
		t.Fatalf("bounded BFS queue after resetForPool: len=%d cap=%d, want len=0 cap=16", len(s.queue), cap(s.queue))
	}
	s.queue = make([]queuedModule, 0, maxPooledBFSQueue+1)
	s.resetForPool()
	if s.queue != nil {
		t.Fatalf("oversized BFS queue was not dropped by resetForPool (cap=%d)", cap(s.queue))
	}

	// Sparse-mode cycle detection (> DefaultDenseThreshold nodes) reuses
	// EpochVisited in sparse mode and finds exact routes.
	const totalNodes = graph_utils.DefaultDenseThreshold + 10
	a := int32(graph_utils.DefaultDenseThreshold + 2)
	b := int32(graph_utils.DefaultDenseThreshold + 5)
	c := int32(graph_utils.DefaultDenseThreshold + 8)
	adjacency := make([][]int32, totalNodes)
	adjacency[a] = []int32{b, b}
	adjacency[b] = []int32{c}
	adjacency[c] = []int32{a}

	graph := graphFor(adjacency)
	graph.nodes[a].edges = []program.ModuleEdge{
		{SpecifierText: "./b", Line: 1},
		{SpecifierText: "./b", Line: 2},
	}
	graph.nodes[a].expand = graph.nodes[a].edge
	graph.nodes[b].edges = []program.ModuleEdge{{SpecifierText: "./c", Line: 7}}
	graph.nodes[b].expand = graph.nodes[b].edge
	graph.nodes[c].edges = []program.ModuleEdge{{SpecifierText: "./a", Line: 11}}
	graph.nodes[c].expand = graph.nodes[c].edge
	graph.tarjanVisit(a, nil)

	opts := ruleOptions{maxDepth: unlimitedDepth}
	scratch := acquireBFSScratch(len(graph.nodes))
	defer releaseBFSScratch(scratch)

	route, found := graph.detectCycle(opts, a, scratch, b)
	want := []routeStep{{value: "./c", line: 7}}
	if !found || !reflect.DeepEqual(route, want) {
		t.Fatalf("first sparse detectCycle = (%+v, %v), want (%+v, true)", route, found, want)
	}
	// Shared scratch.visited suppresses duplicate references to the same target.
	if route2, found2 := graph.detectCycle(opts, a, scratch, b); found2 || route2 != nil {
		t.Fatalf("duplicate target detectCycle = (%+v, %v), want (nil, false)", route2, found2)
	}
}

func TestLazyExclusionSkipsExcludedTargetCollectionAndIsRaceFree(t *testing.T) {
	t.Parallel()

	const root = "/no-cycle-lazy-exclusion"
	fileA := tspath.ResolvePath(root, "a.ts")
	fileB := tspath.ResolvePath(root, "b.ts")
	fileIgnored := tspath.ResolvePath(root, "ignored.ts")
	fileExternal := tspath.ResolvePath(root, "vendor/ext.ts")
	fileUnvisited := tspath.ResolvePath(root, "unvisited.ts")

	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fileA:         `import "./ignored"; import "./vendor/ext"; import "./b"; export const a = 1;`,
		fileB:         `import "./ignored"; import "./vendor/ext"; import "./a"; export const b = 1;`,
		fileIgnored:   `import "./a"; export const ig = 1;`,
		fileExternal:  `import "../a"; export const ext = 1;`,
		fileUnvisited: `export const u = 1;`,
	})
	p, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{fileA, fileB, fileIgnored, fileExternal, fileUnvisited},
		Host:          hostfs.CreateCompilerHost(root, fs),
		CompilerOptions: &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	settings := import_utils.SettingsFor(program.BindContext(rule.RuleContext{
		Settings: map[string]interface{}{
			"import/ignore":                  []interface{}{`/ignored\.ts$`},
			"import/external-module-folders": []interface{}{"vendor"},
		},
	}, p))
	opts := ruleOptions{
		maxDepth:       unlimitedDepth,
		ignoreExternal: true,
		referenceKinds: program.ESModuleReferences,
	}
	sourceGraph := p.ModuleGraph()
	graph := newModuleGraph(sourceGraph, settings, opts)

	idxA := graph.index[p.GetSourceFile(fileA).PathKey()]
	idxB := graph.index[p.GetSourceFile(fileB).PathKey()]
	idxIgnored := graph.index[p.GetSourceFile(fileIgnored).PathKey()]
	idxExternal := graph.index[p.GetSourceFile(fileExternal).PathKey()]
	idxUnvisited := graph.index[p.GetSourceFile(fileUnvisited).PathKey()]

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			graph.ensureExplored(sourceGraph, idxA)
			graph.ensureExplored(sourceGraph, idxB)
		}()
	}
	wg.Wait()

	if graph.group[idxA] <= 0 || graph.group[idxA] != graph.group[idxB] {
		t.Fatalf("expected {a, b} cycle, got groups a=%d b=%d", graph.group[idxA], graph.group[idxB])
	}
	// Excluded targets must never be populated or explored.
	for _, idx := range []int32{idxIgnored, idxExternal} {
		if graph.excluded[idx].Load() != nodeExcluded {
			t.Fatalf("node %d exclusion state = %d, want nodeExcluded", idx, graph.excluded[idx].Load())
		}
		if graph.nodeState[idx].Load() != nodeUnclaimed || graph.explored[idx].Load() {
			t.Fatalf("excluded node %d was unexpectedly populated/explored", idx)
		}
	}
	// Unvisited file must never have its exclusion predicate evaluated.
	if got := graph.excluded[idxUnvisited].Load(); got != nodeExclusionUnknown {
		t.Fatalf("unvisited node exclusion state = %d, want nodeExclusionUnknown", got)
	}
}
