package checkerpool

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestSelectFennelPolicyRegimes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		totalBase   int64
		declBase    int64
		checkers    int
		activeEdges int
		want        fennelPolicy
	}{
		{
			name:        "zero-edges-uses-lpt-descending-order",
			totalBase:   1000,
			declBase:    900,
			checkers:    4,
			activeEdges: 0,
			want: fennelPolicy{
				prioritizeSourceFiles:      true,
				sourceFileWeightMultiplier: 1,
				balancePenaltyMultiplier:   1,
			},
		},
		{
			name:        "source-dominated-2-checkers",
			totalBase:   1000,
			declBase:    100,
			checkers:    2,
			activeEdges: 20,
			want: fennelPolicy{
				prioritizeSourceFiles:      true,
				sourceFileWeightMultiplier: 1,
				balancePenaltyMultiplier:   fennelPrioritizedSourcePenalty,
			},
		},
		{
			name:        "source-dominated-boundary-4-checkers",
			totalBase:   1000,
			declBase:    125,
			checkers:    4,
			activeEdges: 20,
			want: fennelPolicy{
				prioritizeSourceFiles:      true,
				sourceFileWeightMultiplier: 1,
				balancePenaltyMultiplier:   fennelPrioritizedSourcePenalty,
			},
		},
		{
			name:        "declaration-heavy-2-checkers",
			totalBase:   1000,
			declBase:    400,
			checkers:    2,
			activeEdges: 20,
			want: fennelPolicy{
				prioritizeSourceFiles:      false,
				sourceFileWeightMultiplier: 1,
				balancePenaltyMultiplier:   1,
			},
		},
		{
			name:        "declaration-heavy-4-checkers",
			totalBase:   1000,
			declBase:    400,
			checkers:    4,
			activeEdges: 20,
			want: fennelPolicy{
				prioritizeSourceFiles:      false,
				sourceFileWeightMultiplier: fennelSourceFileWeightMultiplier,
				balancePenaltyMultiplier:   fennelBalancePenaltyMultiplier,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := selectFennelPolicy(tc.totalBase, tc.declBase, tc.checkers, tc.activeEdges); got != tc.want {
				t.Fatalf("selectFennelPolicy(%d, %d, %d, %d) = %+v, want %+v",
					tc.totalBase, tc.declBase, tc.checkers, tc.activeEdges, got, tc.want)
			}
		})
	}
}

func TestComputeBucketImportFanoutWeights(t *testing.T) {
	t.Parallel()

	const root = "/fennel-fanout-weights"
	aPath := tspath.ResolvePath(root, "a.ts")
	bPath := tspath.ResolvePath(root, "b.ts")
	cPath := tspath.ResolvePath(root, "c.ts")
	dPath := tspath.ResolvePath(root, "types.d.ts")
	entries := map[string]string{
		aPath: "export const a = 1;\n",
		bPath: "import { a } from './a';\nexport const b = a + 1;\n",
		cPath: "import { a } from './a';\nimport { b } from './b';\nimport { D } from './types';\nexport const c: D = a + b;\n",
		dPath: "export type D = number;\n",
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue},
		[]string{aPath, bPath, cPath, dPath},
		host,
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	files := raw.SourceFiles()
	indices := make([]int, len(files))
	for i := range files {
		indices[i] = i
	}

	out := make([]int64, len(files))
	computeBucketVertexWeights(files, indices, 2, 1, true, out)
	var idxA, idxB, idxC, idxD int
	for i, sf := range files {
		switch sf.FileName().AsString() {
		case aPath:
			idxA = i
		case bPath:
			idxB = i
		case cPath:
			idxC = i
		case dPath:
			idxD = i
		}
	}
	if out[idxA] != program.FileSyntaxWeight(files[idxA]) {
		t.Fatalf("zero-import file weight = %d, want base syntax weight %d", out[idxA], program.FileSyntaxWeight(files[idxA]))
	}
	if out[idxC] <= out[idxB] || out[idxB] <= out[idxA] {
		t.Fatalf("expected import-fanout weights c(%d) > b(%d) > a(%d)", out[idxC], out[idxB], out[idxA])
	}

	// Verify includeImportFanout=false preserves pure local syntax weights even
	// when files carry import declarations (zero active edges).
	outSyntaxOnly := make([]int64, len(files))
	computeBucketVertexWeights(files, indices, 2, 1, false, outSyntaxOnly)
	for i, sf := range files {
		if want := program.FileSyntaxWeight(sf); outSyntaxOnly[i] != want {
			t.Fatalf("syntax-only weight[%d] = %d, want %d", i, outSyntaxOnly[i], want)
		}
	}

	// Verify sourceMultiplier applies to non-declaration files before import normalization.
	outScaled := make([]int64, len(files))
	computeBucketVertexWeights(files, indices, 2, fennelSourceFileWeightMultiplier, true, outScaled)
	if outScaled[idxD] != program.FileSyntaxWeight(files[idxD]) {
		t.Fatalf("declaration file weight should not be multiplied: got %d, want %d", outScaled[idxD], program.FileSyntaxWeight(files[idxD]))
	}
	if outScaled[idxA] != program.FileSyntaxWeight(files[idxA])*fennelSourceFileWeightMultiplier {
		t.Fatalf("source file weight = %d, want %dx base %d", outScaled[idxA], fennelSourceFileWeightMultiplier, program.FileSyntaxWeight(files[idxA])*fennelSourceFileWeightMultiplier)
	}
	if outScaled[idxC] <= out[idxC] {
		t.Fatalf("expected sourceMultiplier to increase normalized import weight for c: %d <= %d", outScaled[idxC], out[idxC])
	}
}

func TestPartitionFilesWithFENNELClusterLocalityDeterminismAndTargetIsolation(t *testing.T) {
	t.Parallel()

	const root = "/fennel-cluster-locality"
	const clusters = 4
	const perCluster = 16
	entries := make(map[string]string, clusters*(perCluster+1)+1)
	roots := make([]string, 0, clusters*(perCluster+1)+1)

	// Build 4 disconnected feature clusters. Each cluster has:
	// - a barrel entrypoint importing all 15 feature files
	// - 15 feature modules with staggered sizes importing their predecessors
	//   and a cluster-private declaration file (kept out of targetFiles to
	//   verify non-target co-location with importing targets).
	clusterFiles := make([][]string, clusters)
	clusterDecls := make([]string, clusters)
	for cl := range clusters {
		declPath := tspath.ResolvePath(root, fmt.Sprintf("cluster_%d/types.d.ts", cl))
		entries[declPath] = fmt.Sprintf("export interface C%dModel { id: number; tag: string; }\n", cl)
		roots = append(roots, declPath)
		clusterDecls[cl] = declPath

		var barrel strings.Builder
		for i := range perCluster - 1 {
			filePath := tspath.ResolvePath(root, fmt.Sprintf("cluster_%d/mod_%02d.ts", cl, i))
			var body strings.Builder
			fmt.Fprintf(&body, "import type { C%dModel } from './types';\n", cl)
			for prev := max(0, i-3); prev < i; prev++ {
				fmt.Fprintf(&body, "import { fn_%d_%02d } from './mod_%02d';\n", cl, prev, prev)
			}
			// Staggered realistic sizes so clusters interleave cleanly by descending weight.
			for line := range 6 + (perCluster - i) {
				fmt.Fprintf(&body, "export const c%d_m%02d_v%d: number = %d;\n", cl, i, line, line)
			}
			fmt.Fprintf(&body, "export function fn_%d_%02d(m: C%dModel): number { return m.id + %d", cl, i, cl, i)
			for prev := max(0, i-3); prev < i; prev++ {
				fmt.Fprintf(&body, " + fn_%d_%02d(m)", cl, prev)
			}
			body.WriteString("; }\n")
			entries[filePath] = body.String()
			roots = append(roots, filePath)
			clusterFiles[cl] = append(clusterFiles[cl], filePath)
			fmt.Fprintf(&barrel, "export { fn_%d_%02d } from './mod_%02d';\n", cl, i, i)
		}
		barrelPath := tspath.ResolvePath(root, fmt.Sprintf("cluster_%d/index.ts", cl))
		entries[barrelPath] = barrel.String()
		roots = append(roots, barrelPath)
		clusterFiles[cl] = append(clusterFiles[cl], barrelPath)
	}
	// Add a huge unrelated ambient .d.ts file to verify target isolation.
	hugeDecl := tspath.ResolvePath(root, "huge_ambient.d.ts")
	entries[hugeDecl] = strings.Repeat("export declare const ambientSym: number;\n", 600)
	roots = append(roots, hugeDecl)

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{Module: core.ModuleKindESNext, Strict: core.TSTrue, NoLib: core.TSTrue},
		roots,
		host,
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	files := raw.SourceFiles()
	targetFiles := make(map[*ast.SourceFile]struct{}, clusters*perCluster)
	for cl := range clusters {
		for _, p := range clusterFiles[cl] {
			sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(p))
			if sf == nil {
				t.Fatalf("missing source file %q", p)
			}
			targetFiles[sf] = struct{}{}
		}
	}

	assoc := partitionFilesWithFENNEL(raw, files, 4, targetFiles)

	// 1. All 4 checkers must be balanced across the 64 target files despite huge_ambient.d.ts.
	slotCounts := make([]int, 4)
	for sf := range targetFiles {
		slot, ok := assoc[sf]
		if !ok || slot < 0 || slot >= 4 {
			t.Fatalf("target %q has invalid slot %d (ok=%v)", sf.FileName(), slot, ok)
		}
		slotCounts[slot]++
	}
	slices.Sort(slotCounts)
	if slotCounts[0] < 14 || slotCounts[3] > 18 {
		t.Fatalf("target slot counts = %v, want balanced around 16 per checker", slotCounts)
	}

	// 2. Measure intra-cluster cut edges across targets: FENNEL must achieve
	// strong locality (far below the ~75% cut rate of blind partitioning).
	graph := buildImportAdjacencyGraph(raw, files)
	fileIdx := make(map[*ast.SourceFile]int, len(files))
	for i, sf := range files {
		fileIdx[sf] = i
	}
	totalTargetEdges := 0
	cutTargetEdges := 0
	for sf := range targetFiles {
		u := fileIdx[sf]
		for _, v := range graph.neighborsOf(u) {
			other := files[v]
			if _, ok := targetFiles[other]; !ok || u >= v {
				continue
			}
			totalTargetEdges++
			if assoc[sf] != assoc[other] {
				cutTargetEdges++
			}
		}
	}
	if totalTargetEdges == 0 {
		t.Fatal("fixture expected positive target-to-target import edges")
	}
	if cutTargetEdges*10 > totalTargetEdges {
		t.Fatalf("FENNEL cut %d / %d target edges (%.1f%%), want <= 10%%",
			cutTargetEdges, totalTargetEdges, float64(cutTargetEdges)*100/float64(totalTargetEdges))
	}

	// 3. Each non-target cluster declaration file must co-locate with the
	// dominant checker of its importing cluster.
	for cl := range clusters {
		bySlot := make([]int, 4)
		for _, p := range clusterFiles[cl] {
			sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(p))
			bySlot[assoc[sf]]++
		}
		dominantSlot := 0
		for s := 1; s < 4; s++ {
			if bySlot[s] > bySlot[dominantSlot] {
				dominantSlot = s
			}
		}
		declSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(clusterDecls[cl]))
		if got := assoc[declSF]; got != dominantSlot {
			t.Fatalf("cluster %d non-target decl assigned to slot %d, want dominant cluster slot %d (cluster dist=%v)",
				cl, got, dominantSlot, bySlot)
		}
	}

	// 4. Partitioning must be 100% deterministic across repeated calls even
	// though compiler.Program.GetResolvedModules() iterates Go maps.
	for iter := range 20 {
		again := partitionFilesWithFENNEL(raw, files, 4, targetFiles)
		for _, sf := range files {
			if again[sf] != assoc[sf] {
				t.Fatalf("iter %d: nondeterministic assignment for %q: got %d, want %d",
					iter, sf.FileName(), again[sf], assoc[sf])
			}
		}
	}
}

func TestPartitionFullProgramFilesWithFENNELLocalityAndDualPassBalance(t *testing.T) {
	t.Parallel()

	const root = "/fennel-full-program-locality"
	const clusters = 4
	const perCluster = 16
	entries := make(map[string]string, clusters*perCluster)
	roots := make([]string, 0, clusters*perCluster)
	for cl := range clusters {
		var barrel strings.Builder
		for i := range perCluster - 1 {
			p := tspath.ResolvePath(root, fmt.Sprintf("pkg_%d/m_%02d.ts", cl, i))
			var body strings.Builder
			for prev := max(0, i-2); prev < i; prev++ {
				fmt.Fprintf(&body, "import { v_%d_%02d } from './m_%02d';\n", cl, prev, prev)
			}
			for line := range 6 + (perCluster - i) {
				fmt.Fprintf(&body, "export const x_%d_%02d_%d = %d;\n", cl, i, line, line)
			}
			fmt.Fprintf(&body, "export const v_%d_%02d = %d", cl, i, i)
			for prev := max(0, i-2); prev < i; prev++ {
				fmt.Fprintf(&body, " + v_%d_%02d", cl, prev)
			}
			body.WriteString(";\n")
			entries[p] = body.String()
			roots = append(roots, p)
			fmt.Fprintf(&barrel, "export { v_%d_%02d } from './m_%02d';\n", cl, i, i)
		}
		bp := tspath.ResolvePath(root, fmt.Sprintf("pkg_%d/index.ts", cl))
		entries[bp] = barrel.String()
		roots = append(roots, bp)
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{Module: core.ModuleKindESNext, Declaration: core.TSTrue, NoLib: core.TSTrue},
		roots,
		host,
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	files := raw.SourceFiles()
	assoc := partitionFullProgramFilesWithFENNEL(
		raw,
		files,
		4,
		nil,
		func(sf *ast.SourceFile) bool { return sf != nil && !raw.SkipTypeChecking(sf, false) },
		func(sf *ast.SourceFile) bool { return isDeclarationDiagnosticEligible(raw, sf) },
	)

	slotCounts := make([]int, 4)
	for _, sf := range files {
		slotCounts[assoc[sf]]++
	}
	slices.Sort(slotCounts)
	if slotCounts[0] < 14 || slotCounts[3] > 18 {
		t.Fatalf("full-program dual-pass slot counts = %v, want balanced around 16 per checker", slotCounts)
	}

	graph := buildImportAdjacencyGraph(raw, files)
	totalEdges := 0
	cutEdges := 0
	for u, sf := range files {
		for _, v := range graph.neighborsOf(u) {
			if u >= v {
				continue
			}
			totalEdges++
			if assoc[sf] != assoc[files[v]] {
				cutEdges++
			}
		}
	}
	if totalEdges == 0 || cutEdges*10 > totalEdges {
		t.Fatalf("full-program dual-pass FENNEL cut %d / %d edges, want <= 10%%", cutEdges, totalEdges)
	}
}

func TestPartitionAmbientImportWithoutResolvedEdgesStaysBalanced(t *testing.T) {
	t.Parallel()

	const root = "/fennel-ambient-zero-edges"
	const fileCount = 32
	entries := make(map[string]string, fileCount+1)
	roots := make([]string, 0, fileCount+1)
	ambientDecl := tspath.ResolvePath(root, "ambient.d.ts")
	entries[ambientDecl] = "declare module 'virtual-ambient' { export const flag: number; }\n"
	roots = append(roots, ambientDecl)
	tsPaths := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		if i == 0 {
			entries[p] = "import { flag } from 'virtual-ambient';\nexport const v0: number = flag;\n"
		} else {
			entries[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		roots = append(roots, p)
		tsPaths = append(tsPaths, p)
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{
			Module:       core.ModuleKindESNext,
			SkipLibCheck: core.TSTrue,
			NoLib:        core.TSTrue,
		},
		roots,
		host,
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	files := raw.SourceFiles()
	targetFiles := make(map[*ast.SourceFile]struct{}, fileCount)
	for _, p := range tsPaths {
		sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(p))
		if sf == nil {
			t.Fatalf("missing source file %q", p)
		}
		targetFiles[sf] = struct{}{}
	}

	checkBalanced := func(label string, assoc map[*ast.SourceFile]int) {
		t.Helper()
		counts := make([]int, 2)
		for sf := range targetFiles {
			counts[assoc[sf]]++
		}
		slices.Sort(counts)
		if counts[0] < 14 || counts[1] > 18 {
			t.Fatalf("%s ambient-import 2-checker split = %v, want balanced around [16 16] (not [1 31])", label, counts)
		}
	}

	checkBalanced("targeted", partitionFilesWithFENNEL(raw, files, 2, targetFiles))
	checkBalanced("full-program", partitionFullProgramFilesWithFENNEL(
		raw,
		files,
		2,
		nil,
		func(sf *ast.SourceFile) bool { return sf != nil && !raw.SkipTypeChecking(sf, false) },
		nil,
	))
	checkBalanced("full-program-bound-targets", partitionFullProgramFilesWithFENNEL(
		raw,
		files,
		2,
		targetFiles,
		func(sf *ast.SourceFile) bool { return sf != nil && !raw.SkipTypeChecking(sf, false) },
		nil,
	))
}

func TestPartitionBarrelHubLeavesRoomForImportedLeafModules(t *testing.T) {
	t.Parallel()

	const root = "/fennel-barrel-star-hub"
	const leafCount = 31
	entries := make(map[string]string, leafCount+1)
	roots := make([]string, 0, leafCount+1)
	leafPaths := make([]string, 0, leafCount)

	var barrel strings.Builder
	for i := range leafCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("leaf_%02d.ts", i))
		var body strings.Builder
		for c := range 40 {
			fmt.Fprintf(&body, "export const m%02d_c%02d: number = %d;\n", i, c, c)
		}
		entries[p] = body.String()
		roots = append(roots, p)
		leafPaths = append(leafPaths, p)
		fmt.Fprintf(&barrel, "export { m%02d_c00 } from './leaf_%02d';\n", i, i)
	}
	barrelPath := tspath.ResolvePath(root, "index.ts")
	entries[barrelPath] = barrel.String()
	roots = append(roots, barrelPath)

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{
			Module:       core.ModuleKindESNext,
			SkipLibCheck: core.TSTrue,
			NoLib:        core.TSTrue,
		},
		roots,
		host,
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	files := raw.SourceFiles()
	barrelSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(barrelPath))
	if barrelSF == nil {
		t.Fatal("missing barrel index.ts")
	}
	leafSFs := make([]*ast.SourceFile, 0, leafCount)
	targetFiles := make(map[*ast.SourceFile]struct{}, leafCount+1)
	targetFiles[barrelSF] = struct{}{}
	for _, p := range leafPaths {
		sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(p))
		if sf == nil {
			t.Fatalf("missing leaf %q", p)
		}
		leafSFs = append(leafSFs, sf)
		targetFiles[sf] = struct{}{}
	}

	verifyBarrelSplit := func(label string, assoc map[*ast.SourceFile]int) {
		t.Helper()
		barrelSlot := assoc[barrelSF]
		localLeaves := 0
		remoteLeaves := 0
		for _, sf := range leafSFs {
			if assoc[sf] == barrelSlot {
				localLeaves++
			} else {
				remoteLeaves++
			}
		}
		if localLeaves < 8 || remoteLeaves < 8 {
			t.Fatalf("%s barrel split = %d local / %d remote leaves (barrel slot %d), want balanced leaves on both checkers with local barrel edges",
				label, localLeaves, remoteLeaves, barrelSlot)
		}
	}

	verifyBarrelSplit("targeted", partitionFilesWithFENNEL(raw, files, 2, targetFiles))
	verifyBarrelSplit("full-program", partitionFullProgramFilesWithFENNEL(
		raw,
		files,
		2,
		nil,
		func(sf *ast.SourceFile) bool { return sf != nil && !raw.SkipTypeChecking(sf, false) },
		nil,
	))
	verifyBarrelSplit("full-program-bound-targets", partitionFullProgramFilesWithFENNEL(
		raw,
		files,
		2,
		targetFiles,
		func(sf *ast.SourceFile) bool { return sf != nil && !raw.SkipTypeChecking(sf, false) },
		nil,
	))
}
