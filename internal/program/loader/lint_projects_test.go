package loader

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func assertServicePlanParity(t *testing.T, seqPlan, parPlan projectPlan, files []target.File) {
	t.Helper()
	if len(seqPlan.specs) != len(parPlan.specs) {
		t.Fatalf("spec count mismatch: parallel=%d, singleThreaded=%d", len(parPlan.specs), len(seqPlan.specs))
	}
	for i := range seqPlan.specs {
		if seqPlan.specs[i].tsconfigPath != parPlan.specs[i].tsconfigPath ||
			seqPlan.specs[i].programCwd != parPlan.specs[i].programCwd ||
			seqPlan.specs[i].sourceReferences != parPlan.specs[i].sourceReferences {
			t.Fatalf("spec[%d] mismatch:\n parallel=%+v\n sequential=%+v", i, parPlan.specs[i], seqPlan.specs[i])
		}
	}
	for _, f := range files {
		if got, want := parPlan.targetProjects[f], seqPlan.targetProjects[f]; !slices.Equal(got, want) {
			t.Fatalf("targetProjects[%q]: parallel=%v, singleThreaded=%v", f.Path, got, want)
		}
	}
}

func TestPreParseServiceConfigsDeepSolutionBFSAndEnvDTS(t *testing.T) {
	t.Run("4-level solution with env.d.ts and cycles", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		const numLeaves = 6
		fixture := map[string]string{
			"tsconfig.base.json": `{"compilerOptions":{"noLib":true,"composite":true}}`,
			"tsconfig.json":      `{"files":[],"references":[{"path":"./level1/tsconfig.solution.json"}]}`,
			// Intermediate solution that ALSO includes a direct file (env.d.ts)
			// must still expand its project references in the BFS loop.
			"level1/env.d.ts":               "declare const __ENV__: string;\n",
			"level1/tsconfig.solution.json": `{"extends":"../tsconfig.base.json","files":["env.d.ts"],"references":[{"path":"./level2/tsconfig.solution.json"}]}`,
		}
		level2Refs := make([]string, 0, numLeaves+1)
		targetPaths := make([]string, 0, numLeaves+1)
		for i := range numLeaves {
			pkg := fmt.Sprintf("level1/level2/pkg%02d", i)
			cfgRel := pkg + "/tsconfig.app.json"
			fileRel := pkg + "/src/index.ts"
			level2Refs = append(level2Refs, fmt.Sprintf(`{"path":"./pkg%02d/tsconfig.app.json"}`, i))
			fixture[fileRel] = fmt.Sprintf("export const v = %d;\n", i)
			targetPaths = append(targetPaths, tspath.ResolvePath(root, fileRel))

			var extraRefs string
			switch i {
			case 0:
				extraRefs = `,"references":[{"path":"../pkg01/tsconfig.app.json"}]`
			case 1:
				extraRefs = `,"references":[{"path":"../pkg00/tsconfig.app.json"}]`
			}
			fixture[cfgRel] = fmt.Sprintf(
				`{"extends":"../../../tsconfig.base.json","files":["src/index.ts"]%s}`,
				extraRefs,
			)
		}
		// Include a cycle back to level1 to ensure BFS cycle safety.
		level2Refs = append(level2Refs, `{"path":"../tsconfig.solution.json"}`)
		fixture["level1/level2/tsconfig.solution.json"] = fmt.Sprintf(
			`{"files":[],"references":[%s]}`,
			strings.Join(level2Refs, ","),
		)
		targetPaths = append(targetPaths, tspath.ResolvePath(root, "level1/env.d.ts"))
		writeProgramBuildFixture(t, root, fixture)

		disk := bundled.WrapFS(osvfs.FS())
		files := make([]target.File, len(targetPaths))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(targetPaths))
		serviceTargets := make([]serviceTargetEntry, len(targetPaths))
		cs := hostfs.VFSCaseSensitivity(disk)
		for i, p := range targetPaths {
			files[i] = testLintTarget(disk, root, p)
			policies[files[i]] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
			norm := tspath.NormalizePath(p)
			serviceTargets[i] = serviceTargetEntry{
				file:     files[i],
				root:     root,
				normPath: norm,
				fileKey:  hostfs.PathKey(norm, "", cs),
			}
		}

		// Verify preParseServiceConfigs expands all the way down to depth-3 leaf
		// configs through level1 (even though level1 includes env.d.ts).
		preSession := NewSession(disk)
		discovery := hostfs.NewTypeScriptProjectDiscovery(disk, func(path string) (*tsoptions.ParsedCommandLine, error) {
			return preSession.context.parsePlanConfig(tspath.GetDirectoryPath(path), path, nil)
		})
		preParsed := preSession.preParseServiceConfigs(discovery, nil, serviceTargets, cs)
		for i := range numLeaves {
			leafCfg := tspath.ResolvePath(root, fmt.Sprintf("level1/level2/pkg%02d/tsconfig.app.json", i))
			res, ok := preParsed[leafCfg]
			if !ok || res.err != nil || res.parsed == nil {
				t.Fatalf("expected depth-3 leaf config %q to be pre-parsed by BFS, got ok=%v res=%+v", leafCfg, ok, res)
			}
		}

		seqPlan, err := NewSession(disk).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("sequential prepareProjectPlan: %v", err)
		}
		parPlan, err := NewSession(disk).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: false,
		})
		if err != nil {
			t.Fatalf("parallel prepareProjectPlan: %v", err)
		}
		assertServicePlanParity(t, seqPlan, parPlan, files)
		// 6 leaf configs + level1/tsconfig.solution.json owning env.d.ts.
		if len(parPlan.specs) != numLeaves+1 {
			t.Fatalf("discovered %d projects, want %d", len(parPlan.specs), numLeaves+1)
		}
	})

	t.Run("chain deeper than maxSpeculativeRefDepth respects depth cap with parity", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		const depth = 10
		fixture := map[string]string{
			"tsconfig.base.json": `{"compilerOptions":{"noLib":true,"composite":true}}`,
		}
		curDir := ""
		for level := range depth {
			nextDir := fmt.Sprintf("d%02d", level+1)
			var cfgRel string
			if level == 0 {
				cfgRel = "tsconfig.json"
			} else {
				cfgRel = curDir + "/tsconfig.solution.json"
			}
			nextCfg := fmt.Sprintf("./%s/tsconfig.solution.json", nextDir)
			if level == depth-1 {
				nextCfg = fmt.Sprintf("./%s/tsconfig.app.json", nextDir)
			}
			fixture[cfgRel] = fmt.Sprintf(`{"files":[],"references":[{"path":%q}]}`, nextCfg)
			if curDir == "" {
				curDir = nextDir
			} else {
				curDir = curDir + "/" + nextDir
			}
		}
		leafCfgRel := curDir + "/tsconfig.app.json"
		fileARel := curDir + "/a.ts"
		fileBRel := curDir + "/b.ts"
		fixture[leafCfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":["a.ts","b.ts"]}`
		fixture[fileARel] = "export const a = 1;\n"
		fixture[fileBRel] = "export const b = 2;\n"
		writeProgramBuildFixture(t, root, fixture)

		disk := bundled.WrapFS(osvfs.FS())
		files := []target.File{
			testLintTarget(disk, root, tspath.ResolvePath(root, fileARel)),
			testLintTarget(disk, root, tspath.ResolvePath(root, fileBRel)),
		}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			files[0]: {ServiceRootDirectory: root},
			files[1]: {ServiceRootDirectory: root},
		}
		cs := hostfs.VFSCaseSensitivity(disk)
		serviceTargets := make([]serviceTargetEntry, len(files))
		for i, f := range files {
			norm := tspath.NormalizePath(f.Path)
			serviceTargets[i] = serviceTargetEntry{
				file:     f,
				root:     root,
				normPath: norm,
				fileKey:  hostfs.PathKey(norm, "", cs),
			}
		}

		// Depth 10 exceeds maxSpeculativeRefDepth (8), so preParseServiceConfigs
		// must stop at depth 8 rather than walking unboundedly.
		preSession := NewSession(disk)
		discovery := hostfs.NewTypeScriptProjectDiscovery(disk, func(path string) (*tsoptions.ParsedCommandLine, error) {
			return preSession.context.parsePlanConfig(tspath.GetDirectoryPath(path), path, nil)
		})
		preParsed := preSession.preParseServiceConfigs(discovery, nil, serviceTargets, cs)
		if _, exists := preParsed[tspath.ResolvePath(root, leafCfgRel)]; exists {
			t.Fatalf("depth-%d leaf config should not be pre-parsed beyond maxSpeculativeRefDepth=%d",
				depth, maxSpeculativeRefDepth)
		}

		// Full discovery still resolves depth 10 with exact sequential parity.
		seqPlan, err := NewSession(disk).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("sequential prepareProjectPlan: %v", err)
		}
		parPlan, err := NewSession(disk).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: false,
		})
		if err != nil {
			t.Fatalf("parallel prepareProjectPlan: %v", err)
		}
		assertServicePlanParity(t, seqPlan, parPlan, files)
		wantLeaf := tspath.ResolvePath(root, leafCfgRel)
		if len(parPlan.specs) != 1 || parPlan.specs[0].tsconfigPath != wantLeaf {
			t.Fatalf("selected specs = %+v, want [%s]", parPlan.specs, wantLeaf)
		}
	})
}

func TestMaxPredictedRefPositionBoundedUnmatchedSpeculation(t *testing.T) {
	const root = "/workspace"
	const numRefs = 100
	rawRefs := make([]tspath.RootedFilePath, numRefs)
	for i := range numRefs {
		rawRefs[i] = tspath.RootedFilePathFromAbsolute(fmt.Sprintf("%s/packages/p%03d/tsconfig.json", root, i))
	}
	makeTarget := func(p string) serviceTargetEntry {
		return serviceTargetEntry{
			normPath: p,
			fileKey:  hostfs.PathKey(p, "", tspath.CaseSensitive),
		}
	}

	t.Run("2 unmatched targets in 100-ref solution bound wave to distinct target count", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(root + "/shared/a.ts"),
			makeTarget(root + "/shared/b.ts"),
		}
		got := maxPredictedRefPosition(rawRefs, targets, []int{0, 1}, tspath.CaseSensitive)
		if got != 1 {
			t.Fatalf("maxPredictedRefPosition = %d, want 1 (2-ref wave, not all 100)", got)
		}
	})

	t.Run("unmatched targets scale smoothly up to full solution", func(t *testing.T) {
		targets := make([]serviceTargetEntry, numRefs)
		indexes := make([]int, numRefs)
		for i := range targets {
			targets[i] = makeTarget(fmt.Sprintf("%s/shared/f%03d.ts", root, i))
			indexes[i] = i
		}
		if got := maxPredictedRefPosition(rawRefs, targets[:10], indexes[:10], tspath.CaseSensitive); got != 9 {
			t.Fatalf("10 unmatched maxPredictedRefPosition = %d, want 9", got)
		}
		if got := maxPredictedRefPosition(rawRefs, targets, indexes, tspath.CaseSensitive); got != numRefs-1 {
			t.Fatalf("full unmatched maxPredictedRefPosition = %d, want %d", got, numRefs-1)
		}
	})

	t.Run("matched target plus unmatched target does not jump to end of 100-ref solution", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(root + "/packages/p050/src/index.ts"),
			makeTarget(root + "/shared/outside.ts"),
		}
		got := maxPredictedRefPosition(rawRefs, targets, []int{0, 1}, tspath.CaseSensitive)
		if got != 50 {
			t.Fatalf("matched+unmatched maxPredictedRefPosition = %d, want 50", got)
		}
	})

	t.Run("duplicate single target stays lazy", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(root + "/shared/a.ts"),
			makeTarget(root + "/shared/a.ts"),
		}
		got := maxPredictedRefPosition(rawRefs, targets, []int{0, 1}, tspath.CaseSensitive)
		if got != -1 {
			t.Fatalf("duplicate single target maxPredictedRefPosition = %d, want -1", got)
		}
	})

	t.Run("end-to-end 2-file outside query in 100-ref monorepo avoids parsing all 100 tsconfigs", func(t *testing.T) {
		dir := tspath.NormalizePath(t.TempDir())
		fixture := map[string]string{
			"shared/a.ts": "export const a = 1;\n",
			"shared/b.ts": "export const b = 2;\n",
		}
		refs := make([]string, 0, numRefs)
		for i := range numRefs {
			cfgRel := fmt.Sprintf("packages/p%03d/tsconfig.json", i)
			refs = append(refs, fmt.Sprintf(`{"path":"./%s"}`, cfgRel))
			if i == 0 {
				fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":["../../shared/a.ts","../../shared/b.ts"]}`
			} else {
				fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":[]}`
			}
		}
		fixture["tsconfig.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(refs, ","))
		writeProgramBuildFixture(t, dir, fixture)

		disk := bundled.WrapFS(osvfs.FS())
		files := []target.File{
			testLintTarget(disk, dir, tspath.ResolvePath(dir, "shared/a.ts")),
			testLintTarget(disk, dir, tspath.ResolvePath(dir, "shared/b.ts")),
		}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			files[0]: {ServiceRootDirectory: dir},
			files[1]: {ServiceRootDirectory: dir},
		}

		run := func(singleThreaded bool) (projectPlan, int) {
			var jsonReads atomic.Int32
			countingFS := &parallelProgramTestFS{
				FS: disk,
				readFile: func(path tspath.RootedFilePath) (string, bool) {
					if strings.HasSuffix(path.AsString(), ".json") {
						jsonReads.Add(1)
					}
					return disk.ReadFile(path)
				},
			}
			plan, err := NewSession(countingFS).prepareProjectPlan(ProjectBuildRequest{
				Targets: target.Plan{Files: files}, Policies: policies,
				Scope: ActiveOwners, SingleThreaded: singleThreaded,
			})
			if err != nil {
				t.Fatalf("singleThreaded=%v prepareProjectPlan: %v", singleThreaded, err)
			}
			return plan, int(jsonReads.Load())
		}

		seqPlan, seqReads := run(true)
		parPlan, parReads := run(false)
		assertServicePlanParity(t, seqPlan, parPlan, files)
		if parReads > 4 {
			t.Fatalf("2-file outside query in 100-ref monorepo read %d configs in parallel (sequential=%d), want <= 4",
				parReads, seqReads)
		}
	})
}

type phase1EntriesCountingFS struct {
	vfs.FS
	fileExistsCalls atomic.Int32
	entriesCalls    atomic.Int32
}

func (f *phase1EntriesCountingFS) FileExists(path tspath.RootedFilePath) bool {
	f.fileExistsCalls.Add(1)
	return f.FS.FileExists(path)
}

func (f *phase1EntriesCountingFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	f.entriesCalls.Add(1)
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, path)
}

func TestPreParseServiceConfigsPhase1UsesAccessibleEntries(t *testing.T) {
	if runtime.GOMAXPROCS(0) <= 1 {
		t.Skip("parallel pre-parse requires GOMAXPROCS > 1")
	}

	root := tspath.NormalizePath(t.TempDir())
	fixture := map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`,
	}
	const numSubdirectories = 30
	targetPaths := make([]string, 0, numSubdirectories)
	for i := range numSubdirectories {
		rel := fmt.Sprintf("src/feature-%02d/nested/file.ts", i)
		fixture[rel] = fmt.Sprintf("export const v = %d;\n", i)
		targetPaths = append(targetPaths, tspath.ResolvePath(root, rel))
	}
	writeProgramBuildFixture(t, root, fixture)

	counter := &phase1EntriesCountingFS{FS: hostfs.NewCachedDiskFS()}
	cs := hostfs.VFSCaseSensitivity(counter)
	serviceTargets := make([]serviceTargetEntry, len(targetPaths))
	for i, p := range targetPaths {
		f := testLintTarget(counter, root, p)
		norm := tspath.NormalizePath(p)
		serviceTargets[i] = serviceTargetEntry{
			file:     f,
			root:     root,
			normPath: norm,
			fileKey:  hostfs.PathKey(norm, "", cs),
		}
	}

	session := NewSession(counter)
	discovery := hostfs.NewTypeScriptProjectDiscovery(counter, func(path string) (*tsoptions.ParsedCommandLine, error) {
		return session.context.parsePlanConfig(tspath.GetDirectoryPath(path), path, nil)
	})
	counter.fileExistsCalls.Store(0)
	counter.entriesCalls.Store(0)

	preParsed := session.preParseServiceConfigs(discovery, nil, serviceTargets, cs)
	rootCfg := tspath.ResolvePath(root, "tsconfig.json")
	if res, ok := preParsed[rootCfg]; !ok || res.err != nil || res.parsed == nil {
		t.Fatalf("expected root tsconfig %q to be pre-parsed, got ok=%v res=%+v", rootCfg, ok, res)
	}
	if counter.entriesCalls.Load() == 0 {
		t.Fatal("Phase 1 did not consult GetAccessibleEntriesWithCompleteness")
	}
	// Without AccessibleDirectoryEntriesFS, 30*2+2 = 62 directories would trigger
	// 120+ negative FileExists probes for tsconfig.json/jsconfig.json. With it,
	// only the root tsconfig.json confirmation (plus any config reads) calls FileExists.
	if got := counter.fileExistsCalls.Load(); got > 4 {
		t.Fatalf("Phase 1 FileExists calls = %d, want <= 4 when AccessibleDirectoryEntriesFS is available", got)
	}
}
