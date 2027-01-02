package checkerpool

import (
	"cmp"
	"math"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/web-infra-dev/rslint/internal/program"
)

// Empirical FENNEL operating points matching tsgo's compiler/checkerpool.go
// cross-project sweeps across 2, 4, and 8 checkers:
//   - Source-dominated graphs prioritize source files in descending weight order
//     with a 12x balance penalty multiplier.
//   - Declaration-heavy graphs with >= 4 checkers preserve program discovery
//     order with 4x source-file weighting and a 16x balance penalty multiplier.
//   - Declaration-heavy graphs with < 4 checkers preserve program order with
//     unmodified source-file weighting and an unscaled 1x FENNEL penalty.
const (
	fennelSourceFileWeightMultiplier   = 4
	fennelBalancePenaltyMultiplier     = 16
	fennelPrioritizedSourcePenalty     = 12
	fennelStrongBalanceMinCheckerCount = 4
)

type fennelPolicy struct {
	prioritizeSourceFiles      bool
	sourceFileWeightMultiplier int64
	balancePenaltyMultiplier   int
}

func selectFennelPolicy(totalBaseWeight, declarationBaseWeight int64, checkerCount int, activeEdges int) fennelPolicy {
	// With zero active import edges there is no locality trade-off; pure
	// descending-weight ordering reduces weighted FENNEL directly to exact
	// Graham LPT regardless of declaration ratio or input file order.
	if activeEdges == 0 {
		return fennelPolicy{
			prioritizeSourceFiles:      true,
			sourceFileWeightMultiplier: 1,
			balancePenaltyMultiplier:   1,
		}
	}
	if declarationBaseWeight*int64(checkerCount)*2 <= totalBaseWeight {
		return fennelPolicy{
			prioritizeSourceFiles:      true,
			sourceFileWeightMultiplier: 1,
			balancePenaltyMultiplier:   fennelPrioritizedSourcePenalty,
		}
	}
	if checkerCount >= fennelStrongBalanceMinCheckerCount {
		return fennelPolicy{
			sourceFileWeightMultiplier: fennelSourceFileWeightMultiplier,
			balancePenaltyMultiplier:   fennelBalancePenaltyMultiplier,
		}
	}
	return fennelPolicy{
		sourceFileWeightMultiplier: 1,
		balancePenaltyMultiplier:   1,
	}
}

// importAdjacencyGraph stores an undirected in-program import graph over a
// compact slice of source files [0..n-1] in compressed sparse row (CSR) form,
// keeping graph construction and FENNEL neighborhood scans O(V + E) with a
// constant number of flat allocations.
type importAdjacencyGraph struct {
	offsets   []int // len == n+1; neighbors of u are neighbors[offsets[u]:offsets[u+1]]
	neighbors []int
}

func (g *importAdjacencyGraph) neighborsOf(u int) []int {
	if g == nil || u < 0 || u+1 >= len(g.offsets) {
		return nil
	}
	return g.neighbors[g.offsets[u]:g.offsets[u+1]]
}

func (g *importAdjacencyGraph) empty() bool {
	return g == nil || len(g.neighbors) == 0
}

// buildImportAdjacencyGraph constructs an undirected import graph from raw's
// precomputed module resolutions restricted to files. Multiple resolved entries
// between the same pair add parallel edges, strengthening their affinity just
// as in tsgo's compiler.checkerPool. Self-imports and unresolved/external
// targets are ignored.
func buildImportAdjacencyGraph(raw *compiler.Program, files []*ast.SourceFile) importAdjacencyGraph {
	n := len(files)
	if raw == nil || n <= 1 {
		return importAdjacencyGraph{}
	}
	resolvedByFile := raw.GetResolvedModules()
	if len(resolvedByFile) == 0 {
		return importAdjacencyGraph{}
	}
	fileIndices := make(map[*ast.SourceFile]int, n)
	for i, sf := range files {
		if sf != nil {
			fileIndices[sf] = i
		}
	}
	type undirectedEdge struct {
		u int
		v int
	}
	degrees := make([]int, n)
	edges := make([]undirectedEdge, 0, n*2)
	for u, sf := range files {
		if sf == nil {
			continue
		}
		resolvedModules := resolvedByFile[sf.PathKey()]
		if len(resolvedModules) == 0 {
			continue
		}
		for _, resolved := range resolvedModules {
			if resolved == nil || !resolved.IsResolved() {
				continue
			}
			importedFile := raw.GetSourceFileForResolvedModule(resolved)
			if importedFile == nil {
				continue
			}
			v, ok := fileIndices[importedFile]
			if !ok || v == u {
				continue
			}
			edges = append(edges, undirectedEdge{u: u, v: v})
			degrees[u]++
			degrees[v]++
		}
	}
	if len(edges) == 0 {
		return importAdjacencyGraph{}
	}
	offsets := make([]int, n+1)
	for i := range n {
		offsets[i+1] = offsets[i] + degrees[i]
	}
	// Reuse degrees as per-vertex write cursors to avoid an extra allocation.
	copy(degrees, offsets[:n])
	neighbors := make([]int, len(edges)*2)
	for _, e := range edges {
		neighbors[degrees[e.u]] = e.v
		degrees[e.u]++
		neighbors[degrees[e.v]] = e.u
		degrees[e.v]++
	}
	return importAdjacencyGraph{
		offsets:   offsets,
		neighbors: neighbors,
	}
}

// countActiveBucketEdges returns the exact count of undirected edges active
// while assigning bucket (identified by bucketID[u] == bid): internal edges
// between two vertices in bucket plus cross edges from bucket to already-placed
// vertices (associations[v] >= 0).
func countActiveBucketEdges(graph *importAdjacencyGraph, associations []int, bucketID []uint8, bucket []int, bid uint8) int {
	if graph.empty() || len(bucket) == 0 {
		return 0
	}
	doubleInternal := 0
	cross := 0
	for _, u := range bucket {
		for _, v := range graph.neighborsOf(u) {
			if associations[v] >= 0 {
				cross++
			} else if bucketID[v] == bid {
				doubleInternal++
			}
		}
	}
	return doubleInternal/2 + cross
}

// computeBucketVertexWeights computes per-vertex weights into out (indexed by
// global vertex index). When includeImportFanout is true (the bucket has
// active in-program import edges), weights combine local syntax weight (with
// optional sourceMultiplier on non-declaration files) and normalized syntactic
// import fanout (one import unit = totalBaseWeight / totalImports), capped per
// file at 25% of one checker's base-weight share so a barrel/index file
// concentrating imports cannot saturate an entire checker bin and force all of
// its leaf modules onto sibling checkers. When includeImportFanout is false
// (zero active edges), pure local syntax weights are written so a lone
// ambient/unresolved import cannot dominate the bucket.
func computeBucketVertexWeights(
	files []*ast.SourceFile,
	indices []int,
	checkerCount int,
	sourceMultiplier int64,
	includeImportFanout bool,
	out []int64,
) {
	if len(indices) == 0 {
		return
	}
	var totalBase int64
	var totalImports int64
	for _, idx := range indices {
		sf := files[idx]
		w := program.FileSyntaxWeight(sf)
		if sourceMultiplier != 1 && !sf.IsDeclarationFile {
			w *= sourceMultiplier
		}
		out[idx] = w
		if includeImportFanout {
			totalBase += w
			totalImports += int64(len(sf.Imports()))
		}
	}
	if !includeImportFanout || totalImports == 0 {
		return
	}
	importWeight := max(totalBase/totalImports, 1)
	var maxImportExtraPerFile int64
	if checkerCount > 0 {
		maxImportExtraPerFile = max(totalBase/int64(4*checkerCount), 1)
	}
	for _, idx := range indices {
		if ic := len(files[idx].Imports()); ic > 0 {
			extra := int64(ic) * importWeight
			if maxImportExtraPerFile > 0 && extra > maxImportExtraPerFile {
				extra = maxImportExtraPerFile
			}
			out[idx] += extra
		}
	}
}

func bucketBaseWeightTotals(files []*ast.SourceFile, indices []int) (totalBase, declBase int64) {
	for _, idx := range indices {
		sf := files[idx]
		w := program.FileSyntaxWeight(sf)
		totalBase += w
		if sf.IsDeclarationFile {
			declBase += w
		}
	}
	return totalBase, declBase
}

// partitionFilesWithFENNEL partitions files across checkerCount checker slots
// using weighted FENNEL streaming graph partitioning with calibrated
// import-fanout vertex weighting.
//
// Active targets (targetFiles when non-empty, otherwise non-declaration files)
// are partitioned first with their own isolated balance cap so heavy non-target
// libraries can never skew or collapse active target parallelism. Remaining
// non-target/declaration files are then assigned with affinity to their already-
// placed target importers under an independent balance cap. When a program has
// zero import edges, weighted FENNEL cleanly reduces to deterministic Graham LPT.
func partitionFilesWithFENNEL(
	raw *compiler.Program,
	files []*ast.SourceFile,
	checkerCount int,
	targetFiles map[*ast.SourceFile]struct{},
) map[*ast.SourceFile]int {
	ordered := make([]*ast.SourceFile, 0, len(files))
	for _, sf := range files {
		if sf != nil {
			ordered = append(ordered, sf)
		}
	}
	n := len(ordered)
	if n == 0 {
		return nil
	}

	const (
		bidPrimary uint8 = 1
		bidRest    uint8 = 2
	)
	bucketID := make([]uint8, n)
	var primaryBucket, restBucket []int
	if len(targetFiles) > 0 {
		primaryBucket = make([]int, 0, len(targetFiles))
		for i, sf := range ordered {
			if _, ok := targetFiles[sf]; ok {
				bucketID[i] = bidPrimary
				primaryBucket = append(primaryBucket, i)
			} else {
				bucketID[i] = bidRest
				restBucket = append(restBucket, i)
			}
		}
	}
	if len(primaryBucket) == 0 {
		restBucket = restBucket[:0]
		for i, sf := range ordered {
			if !sf.IsDeclarationFile {
				bucketID[i] = bidPrimary
				primaryBucket = append(primaryBucket, i)
			} else {
				bucketID[i] = bidRest
				restBucket = append(restBucket, i)
			}
		}
		if len(primaryBucket) == 0 {
			primaryBucket = restBucket
			restBucket = nil
			for _, idx := range primaryBucket {
				bucketID[idx] = bidPrimary
			}
		}
	}

	graph := buildImportAdjacencyGraph(raw, ordered)
	associations := make([]int, n)
	for i := range associations {
		associations[i] = -1
	}
	vertexWeights := make([]int64, n)

	// Stage 1: Partition active primary targets with isolated load balance.
	primaryEdges := countActiveBucketEdges(&graph, associations, bucketID, primaryBucket, bidPrimary)
	primaryTotalBase, primaryDeclBase := bucketBaseWeightTotals(ordered, primaryBucket)
	primaryPolicy := selectFennelPolicy(primaryTotalBase, primaryDeclBase, checkerCount, primaryEdges)
	computeBucketVertexWeights(ordered, primaryBucket, checkerCount, primaryPolicy.sourceFileWeightMultiplier, primaryEdges > 0, vertexWeights)
	primarySlotWeights := make([]int64, checkerCount)
	assignFennelBucket(
		ordered,
		&graph,
		associations,
		primaryBucket,
		vertexWeights,
		primarySlotWeights,
		primaryPolicy,
		primaryEdges,
		nil,
		nil,
	)

	// Stage 2: Co-locate remaining non-target/declaration files with their
	// already-placed importers while keeping non-target load balanced.
	if len(restBucket) > 0 {
		restEdges := countActiveBucketEdges(&graph, associations, bucketID, restBucket, bidRest)
		restTotalBase, restDeclBase := bucketBaseWeightTotals(ordered, restBucket)
		restPolicy := selectFennelPolicy(restTotalBase, restDeclBase, checkerCount, restEdges)
		computeBucketVertexWeights(ordered, restBucket, checkerCount, restPolicy.sourceFileWeightMultiplier, restEdges > 0, vertexWeights)
		restSlotWeights := make([]int64, checkerCount)
		assignFennelBucket(
			ordered,
			&graph,
			associations,
			restBucket,
			vertexWeights,
			restSlotWeights,
			restPolicy,
			restEdges,
			nil,
			nil,
		)
	}

	result := make(map[*ast.SourceFile]int, n)
	for i, sf := range ordered {
		result[sf] = associations[i]
	}
	return result
}

// partitionFullProgramFilesWithFENNEL assigns full-program files across checker
// slots using weighted FENNEL graph partitioning with separate per-phase weight
// vectors (lint, semantic, declaration) so each file only contributes load to
// the passes that actually process it while tightly-coupled import clusters
// co-locate onto the same checker:
//  1. bound lint targets (targetBucket) -> weighted FENNEL on lint weight
//     (import-fanout weighted), updating lint plus semantic and/or declaration
//     weights if the file participates in those passes
//  2. semantically checked declaration-eligible files (checkedDeclBucket) ->
//     dual-pass weighted FENNEL balancing both semantic (import-fanout weighted)
//     and declaration (syntax weighted) loads with affinity to already-placed
//     neighbors, breaking ties on minimum combined two-pass peak load
//  3. semantically checked non-declaration files (checkedOtherBucket) ->
//     weighted FENNEL on semantic weight with affinity to already-placed
//     neighbors, updating semantic weight only
//  4. remaining declaration-eligible files that skip semantic checks, such as
//     // @ts-nocheck sources (declarationBucket) -> weighted FENNEL on
//     declaration syntax weight with affinity to already-placed neighbors,
//     updating declaration weight only
//
// Semantic weights share one calibrated import-fanout unit across all checked
// buckets so cross-bucket load accounting stays unit-consistent. When zero
// import edges exist, every bucket reduces identically to deterministic
// per-phase Graham LPT.
func partitionFullProgramFilesWithFENNEL(
	raw *compiler.Program,
	files []*ast.SourceFile,
	checkerCount int,
	targetFiles map[*ast.SourceFile]struct{},
	isChecked func(*ast.SourceFile) bool,
	isDeclarationEligible func(*ast.SourceFile) bool,
) map[*ast.SourceFile]int {
	const (
		bidTarget       uint8 = 1
		bidCheckedDecl  uint8 = 2
		bidCheckedOther uint8 = 3
		bidDeclaration  uint8 = 4
	)

	var (
		ordered            []*ast.SourceFile
		bucketID           []uint8
		fileChecked        []bool
		fileDeclEligible   []bool
		targetBucket       []int
		checkedDeclBucket  []int
		checkedOtherBucket []int
		declarationBucket  []int
		allCheckedIndices  []int
	)
	ordered = make([]*ast.SourceFile, 0, len(files))
	bucketID = make([]uint8, 0, len(files))
	fileChecked = make([]bool, 0, len(files))
	fileDeclEligible = make([]bool, 0, len(files))
	if len(targetFiles) > 0 {
		targetBucket = make([]int, 0, len(targetFiles))
	}

	for _, sf := range files {
		if sf == nil {
			continue
		}
		checked := isChecked != nil && isChecked(sf)
		declEligible := isDeclarationEligible != nil && isDeclarationEligible(sf)
		var bid uint8
		if len(targetFiles) > 0 {
			if _, ok := targetFiles[sf]; ok {
				bid = bidTarget
			}
		}
		if bid == 0 {
			switch {
			case checked && declEligible:
				bid = bidCheckedDecl
			case checked:
				bid = bidCheckedOther
			case declEligible:
				bid = bidDeclaration
			default:
				continue
			}
		}
		idx := len(ordered)
		ordered = append(ordered, sf)
		bucketID = append(bucketID, bid)
		fileChecked = append(fileChecked, checked)
		fileDeclEligible = append(fileDeclEligible, declEligible)
		switch bid {
		case bidTarget:
			targetBucket = append(targetBucket, idx)
		case bidCheckedDecl:
			checkedDeclBucket = append(checkedDeclBucket, idx)
		case bidCheckedOther:
			checkedOtherBucket = append(checkedOtherBucket, idx)
		case bidDeclaration:
			declarationBucket = append(declarationBucket, idx)
		}
		if checked {
			allCheckedIndices = append(allCheckedIndices, idx)
		}
	}

	n := len(ordered)
	if n == 0 {
		return partitionFilesWithFENNEL(raw, files, checkerCount, nil)
	}

	graph := buildImportAdjacencyGraph(raw, ordered)
	associations := make([]int, n)
	for i := range associations {
		associations[i] = -1
	}

	// Precompute consistent per-pass vertex weights:
	// - declVertexWeights: pure local syntax weight (declaration checks inspect
	//   exported signatures rather than side-effect import fanout).
	// - semVertexWeights: tsgo-calibrated import-fanout weights computed across
	//   all semantically checked files using one shared unit.
	declVertexWeights := make([]int64, n)
	for i, sf := range ordered {
		declVertexWeights[i] = program.FileSyntaxWeight(sf)
	}

	semVertexWeights := make([]int64, n)
	var semPolicy fennelPolicy
	if len(allCheckedIndices) > 0 {
		semActiveEdges := 0
		if !graph.empty() {
			for _, u := range allCheckedIndices {
				for _, v := range graph.neighborsOf(u) {
					if fileChecked[v] {
						semActiveEdges++
					}
				}
			}
			semActiveEdges /= 2
		}
		semTotalBase, semDeclBase := bucketBaseWeightTotals(ordered, allCheckedIndices)
		semPolicy = selectFennelPolicy(semTotalBase, semDeclBase, checkerCount, semActiveEdges)
		computeBucketVertexWeights(ordered, allCheckedIndices, checkerCount, semPolicy.sourceFileWeightMultiplier, semActiveEdges > 0, semVertexWeights)
	}

	lintWeights := make([]int64, checkerCount)
	semanticWeights := make([]int64, checkerCount)
	declWeights := make([]int64, checkerCount)

	// Bucket 1: Bound lint targets.
	if len(targetBucket) > 0 {
		targetEdges := countActiveBucketEdges(&graph, associations, bucketID, targetBucket, bidTarget)
		targetTotalBase, targetDeclBase := bucketBaseWeightTotals(ordered, targetBucket)
		targetPolicy := selectFennelPolicy(targetTotalBase, targetDeclBase, checkerCount, targetEdges)
		lintVertexWeights := make([]int64, n)
		computeBucketVertexWeights(ordered, targetBucket, checkerCount, targetPolicy.sourceFileWeightMultiplier, targetEdges > 0, lintVertexWeights)
		assignFennelBucket(
			ordered,
			&graph,
			associations,
			targetBucket,
			lintVertexWeights,
			lintWeights,
			targetPolicy,
			targetEdges,
			func(u int) []int64 {
				switch {
				case fileChecked[u]:
					return semanticWeights
				case fileDeclEligible[u]:
					return declWeights
				default:
					return nil
				}
			},
			func(u int, slot int) {
				if fileChecked[u] {
					semanticWeights[slot] += semVertexWeights[u]
				}
				if fileDeclEligible[u] {
					declWeights[slot] += declVertexWeights[u]
				}
			},
		)
	}

	// Bucket 2: Semantically checked + declaration-eligible files.
	if len(checkedDeclBucket) > 0 {
		cdEdges := countActiveBucketEdges(&graph, associations, bucketID, checkedDeclBucket, bidCheckedDecl)
		cdPolicy := semPolicy
		if cdEdges == 0 {
			cdPolicy = selectFennelPolicy(0, 0, checkerCount, 0)
		}
		assignFennelCheckedDeclBucket(
			ordered,
			&graph,
			associations,
			checkedDeclBucket,
			semVertexWeights,
			declVertexWeights,
			semanticWeights,
			declWeights,
			cdPolicy,
			cdEdges,
		)
	}

	// Bucket 3: Semantically checked non-declaration files.
	if len(checkedOtherBucket) > 0 {
		coEdges := countActiveBucketEdges(&graph, associations, bucketID, checkedOtherBucket, bidCheckedOther)
		coPolicy := semPolicy
		if coEdges == 0 {
			coPolicy = selectFennelPolicy(0, 0, checkerCount, 0)
		}
		assignFennelBucket(
			ordered,
			&graph,
			associations,
			checkedOtherBucket,
			semVertexWeights,
			semanticWeights,
			coPolicy,
			coEdges,
			nil,
			nil,
		)
	}

	// Bucket 4: Declaration-only files (e.g. // @ts-nocheck under declaration emit).
	if len(declarationBucket) > 0 {
		declEdges := countActiveBucketEdges(&graph, associations, bucketID, declarationBucket, bidDeclaration)
		declTotalBase, declDeclBase := bucketBaseWeightTotals(ordered, declarationBucket)
		declPolicy := selectFennelPolicy(declTotalBase, declDeclBase, checkerCount, declEdges)
		assignFennelBucket(
			ordered,
			&graph,
			associations,
			declarationBucket,
			declVertexWeights,
			declWeights,
			declPolicy,
			declEdges,
			nil,
			nil,
		)
	}

	result := make(map[*ast.SourceFile]int, n)
	for i, sf := range ordered {
		result[sf] = associations[i]
	}
	return result
}

// assignFennelBucket streams vertices in bucket into checker slots using
// weighted FENNEL with gamma = 3/2:
//
//	score(c) = neighborCount(c) - alpha * ((w_c + w_u)^(3/2) - w_c^(3/2))
//
// subject to a 1% balance slack cap above average total load. When activeEdges
// is zero, vertices stream in pure descending weight order with exact Graham
// LPT min-load assignment.
func assignFennelBucket(
	files []*ast.SourceFile,
	graph *importAdjacencyGraph,
	associations []int,
	bucket []int,
	vertexWeights []int64,
	slotWeights []int64,
	policy fennelPolicy,
	activeEdges int,
	tieBreakWeights func(u int) []int64,
	onAssign func(u int, slot int),
) {
	if len(bucket) == 0 || len(slotWeights) == 0 {
		return
	}
	checkerCount := len(slotWeights)

	order := bucket
	if activeEdges == 0 || policy.prioritizeSourceFiles {
		order = slices.Clone(bucket)
		separateDecl := activeEdges > 0
		slices.SortFunc(order, func(a, b int) int {
			if separateDecl && files[a].IsDeclarationFile != files[b].IsDeclarationFile {
				if !files[a].IsDeclarationFile {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(vertexWeights[b], vertexWeights[a]); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
	}

	if activeEdges == 0 {
		for _, u := range order {
			var secondary []int64
			if tieBreakWeights != nil {
				secondary = tieBreakWeights(u)
			}
			slot := minWeightSlot(slotWeights, secondary)
			associations[u] = slot
			slotWeights[slot] += vertexWeights[u]
			if onAssign != nil {
				onAssign(u, slot)
			}
		}
		return
	}

	var totalWeight int64
	var maxLoad int64
	for _, w := range slotWeights {
		totalWeight += w
		if w > maxLoad {
			maxLoad = w
		}
	}
	for _, u := range bucket {
		w := vertexWeights[u]
		totalWeight += w
		if w > maxLoad {
			maxLoad = w
		}
	}
	averageWeight := (totalWeight + int64(checkerCount) - 1) / int64(checkerCount)
	maxCheckerWeight := max(maxLoad, averageWeight+averageWeight/100)

	var alpha float64
	if totalWeight > 0 {
		totalWeightFloat := float64(totalWeight)
		alpha = float64(policy.balancePenaltyMultiplier) * float64(activeEdges) * math.Sqrt(float64(checkerCount)) /
			(totalWeightFloat * math.Sqrt(totalWeightFloat))
	}

	neighborCounts := make([]int, checkerCount)
	for _, u := range order {
		w := vertexWeights[u]
		clear(neighborCounts)
		for _, v := range graph.neighborsOf(u) {
			if c := associations[v]; c >= 0 {
				neighborCounts[c]++
			}
		}
		var secondary []int64
		if tieBreakWeights != nil {
			secondary = tieBreakWeights(u)
		}

		bestChecker := -1
		bestScore := math.Inf(-1)
		for c, cw := range slotWeights {
			if cw+w > maxCheckerWeight {
				continue
			}
			oldW := float64(cw)
			newW := float64(cw + w)
			penalty := alpha * (newW*math.Sqrt(newW) - oldW*math.Sqrt(oldW))
			score := float64(neighborCounts[c]) - penalty
			if bestChecker < 0 || score > bestScore ||
				(score == bestScore && isBetterSlotTieBreak(c, bestChecker, slotWeights, secondary)) {
				bestChecker = c
				bestScore = score
			}
		}
		if bestChecker < 0 {
			bestChecker = minWeightSlot(slotWeights, secondary)
		}
		associations[u] = bestChecker
		slotWeights[bestChecker] += w
		if onAssign != nil {
			onAssign(u, bestChecker)
		}
	}
}

// assignFennelCheckedDeclBucket streams files participating in both semantic
// and declaration passes using dual-pass weighted FENNEL. When activeEdges is
// zero it reduces directly to exact minimum combined two-pass peak Graham LPT.
func assignFennelCheckedDeclBucket(
	files []*ast.SourceFile,
	graph *importAdjacencyGraph,
	associations []int,
	bucket []int,
	semVertexWeights []int64,
	declVertexWeights []int64,
	semanticWeights []int64,
	declWeights []int64,
	policy fennelPolicy,
	activeEdges int,
) {
	if len(bucket) == 0 || len(semanticWeights) == 0 {
		return
	}
	checkerCount := len(semanticWeights)

	order := bucket
	if activeEdges == 0 || policy.prioritizeSourceFiles {
		order = slices.Clone(bucket)
		separateDecl := activeEdges > 0
		slices.SortFunc(order, func(a, b int) int {
			if separateDecl && files[a].IsDeclarationFile != files[b].IsDeclarationFile {
				if !files[a].IsDeclarationFile {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(semVertexWeights[b], semVertexWeights[a]); c != 0 {
				return c
			}
			if c := cmp.Compare(declVertexWeights[b], declVertexWeights[a]); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
	}

	if activeEdges == 0 {
		for _, u := range order {
			sw := semVertexWeights[u]
			dw := declVertexWeights[u]
			slot := minCombinedPeakSlotWeighted(semanticWeights, declWeights, sw, dw)
			associations[u] = slot
			semanticWeights[slot] += sw
			declWeights[slot] += dw
		}
		return
	}

	var totalSem, maxSem, totalDecl, maxDecl int64
	for i := range checkerCount {
		totalSem += semanticWeights[i]
		maxSem = max(maxSem, semanticWeights[i])
		totalDecl += declWeights[i]
		maxDecl = max(maxDecl, declWeights[i])
	}
	for _, u := range bucket {
		sw := semVertexWeights[u]
		dw := declVertexWeights[u]
		totalSem += sw
		maxSem = max(maxSem, sw)
		totalDecl += dw
		maxDecl = max(maxDecl, dw)
	}
	avgSem := (totalSem + int64(checkerCount) - 1) / int64(checkerCount)
	maxSemCap := max(maxSem, avgSem+avgSem/100)
	avgDecl := (totalDecl + int64(checkerCount) - 1) / int64(checkerCount)
	maxDeclCap := max(maxDecl, avgDecl+avgDecl/100)

	baseFactor := 0.5 * float64(policy.balancePenaltyMultiplier) * float64(activeEdges) * math.Sqrt(float64(checkerCount))
	var semAlpha, declAlpha float64
	if totalSem > 0 {
		f := float64(totalSem)
		semAlpha = baseFactor / (f * math.Sqrt(f))
	}
	if totalDecl > 0 {
		f := float64(totalDecl)
		declAlpha = baseFactor / (f * math.Sqrt(f))
	}

	neighborCounts := make([]int, checkerCount)
	for _, u := range order {
		sw := semVertexWeights[u]
		dw := declVertexWeights[u]
		clear(neighborCounts)
		for _, v := range graph.neighborsOf(u) {
			if c := associations[v]; c >= 0 {
				neighborCounts[c]++
			}
		}

		curSemPeak := slices.Max(semanticWeights)
		curDeclPeak := slices.Max(declWeights)

		bestChecker := -1
		bestScore := math.Inf(-1)
		var bestCombinedPeak, bestSlotPeak int64
		for c := range checkerCount {
			nextSem := semanticWeights[c] + sw
			nextDecl := declWeights[c] + dw
			if nextSem > maxSemCap || nextDecl > maxDeclCap {
				continue
			}
			oldS, newS := float64(semanticWeights[c]), float64(nextSem)
			oldD, newD := float64(declWeights[c]), float64(nextDecl)
			penalty := semAlpha*(newS*math.Sqrt(newS)-oldS*math.Sqrt(oldS)) +
				declAlpha*(newD*math.Sqrt(newD)-oldD*math.Sqrt(oldD))
			score := float64(neighborCounts[c]) - penalty
			combinedPeak := max(curSemPeak, nextSem) + max(curDeclPeak, nextDecl)
			slotPeak := max(nextSem, nextDecl)
			if bestChecker < 0 || score > bestScore ||
				(score == bestScore && cmp.Or(
					cmp.Compare(combinedPeak, bestCombinedPeak),
					cmp.Compare(slotPeak, bestSlotPeak),
					cmp.Compare(declWeights[c], declWeights[bestChecker]),
					cmp.Compare(semanticWeights[c], semanticWeights[bestChecker]),
				) < 0) {
				bestChecker = c
				bestScore = score
				bestCombinedPeak = combinedPeak
				bestSlotPeak = slotPeak
			}
		}
		if bestChecker < 0 {
			bestChecker = minCombinedPeakSlotWeighted(semanticWeights, declWeights, sw, dw)
		}
		associations[u] = bestChecker
		semanticWeights[bestChecker] += sw
		declWeights[bestChecker] += dw
	}
}

func isBetterSlotTieBreak(candidate, best int, primary, secondary []int64) bool {
	if primary[candidate] != primary[best] {
		return primary[candidate] < primary[best]
	}
	if secondary != nil && secondary[candidate] != secondary[best] {
		return secondary[candidate] < secondary[best]
	}
	return candidate < best
}

func minWeightSlot(primary, secondary []int64) int {
	bestSlot := 0
	for slot := 1; slot < len(primary); slot++ {
		if isBetterSlotTieBreak(slot, bestSlot, primary, secondary) {
			bestSlot = slot
		}
	}
	return bestSlot
}

// minCombinedPeakSlotWeighted chooses the slot minimizing the exact projected
// sequential two-pass peak load (max_i semanticWeights[i] + max_i declWeights[i])
// after placing a file with semantic weight semWeight and declaration weight
// declWeight. Ties break on the candidate slot's projected peak load, then
// current declaration weight, then current semantic weight, then lowest slot index.
func minCombinedPeakSlotWeighted(semanticWeights, declWeights []int64, semWeight, declWeight int64) int {
	if len(semanticWeights) <= 1 || len(declWeights) != len(semanticWeights) {
		return 0
	}
	curSemPeak := slices.Max(semanticWeights)
	curDeclPeak := slices.Max(declWeights)

	bestSlot := 0
	bestCombinedPeak := max(curSemPeak, semanticWeights[0]+semWeight) + max(curDeclPeak, declWeights[0]+declWeight)
	bestSlotPeak := max(semanticWeights[0]+semWeight, declWeights[0]+declWeight)
	for slot := 1; slot < len(semanticWeights); slot++ {
		nextSem := semanticWeights[slot] + semWeight
		nextDecl := declWeights[slot] + declWeight
		combinedPeak := max(curSemPeak, nextSem) + max(curDeclPeak, nextDecl)
		slotPeak := max(nextSem, nextDecl)
		if cmp.Or(
			cmp.Compare(combinedPeak, bestCombinedPeak),
			cmp.Compare(slotPeak, bestSlotPeak),
			cmp.Compare(declWeights[slot], declWeights[bestSlot]),
			cmp.Compare(semanticWeights[slot], semanticWeights[bestSlot]),
		) < 0 {
			bestSlot = slot
			bestCombinedPeak = combinedPeak
			bestSlotPeak = slotPeak
		}
	}
	return bestSlot
}
