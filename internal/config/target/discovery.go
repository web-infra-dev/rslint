package target

import (
	"path"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type lintWalkRoot struct {
	order                int
	configDir            string
	scanRoot             string
	normalizedScanRoot   string
	resolvedAllowDirs    []rslintconfig.DirectoryIdentity
	directWalkRoot       rslintconfig.DirectoryIdentity
	gitWalkRoot          rslintconfig.DirectoryIdentity
	directWalkProjection bool
	targetMatcher        rslintconfig.TargetMatcher
	allowFileSet         map[string]*explicitLintTarget
	stopWalkDirs         []string
	useCaseSensitive     bool
	fsys                 vfs.FS
	pathSpaces           *rslintconfig.PathSpaceSnapshot

	ownerIndex             *OwnerIndex
	assignedExplicitOwners map[tspath.PathKey]string
}

type lintWalkJob struct {
	root     *lintWalkRoot
	walkPath string
}

type walkedTarget struct {
	order int
	file  File
}

const targetMatchSlabSize = 64

type targetMatchSlab struct {
	chunk []rslintconfig.TargetMatch
}

func (s *targetMatchSlab) alloc(match rslintconfig.TargetMatch) *rslintconfig.TargetMatch {
	if s == nil {
		ptr := new(rslintconfig.TargetMatch)
		*ptr = match
		return ptr
	}
	if len(s.chunk) == 0 {
		s.chunk = make([]rslintconfig.TargetMatch, targetMatchSlabSize)
	}
	ptr := &s.chunk[0]
	*ptr = match
	s.chunk = s.chunk[1:]
	return ptr
}

func exactPathComparisonKey(filePath string) string {
	return hostfs.PathKey(tspath.NormalizePath(filePath), "", tspath.CaseSensitive).AsString()
}

func isDirectNormalizedChild(dir, normalizedChild string, useCaseSensitive bool) bool {
	normalizedDir := tspath.NormalizePath(dir)
	if len(normalizedDir) > tspath.GetRootLength(normalizedDir) {
		normalizedDir = tspath.RemoveTrailingDirectorySeparator(normalizedDir)
	}
	parent := tspath.GetDirectoryPath(normalizedChild)
	if len(parent) > tspath.GetRootLength(parent) {
		parent = tspath.RemoveTrailingDirectorySeparator(parent)
	}
	if useCaseSensitive {
		return parent == normalizedDir
	}
	return tspath.CaseInsensitive.Canonicalize(parent) == tspath.CaseInsensitive.Canonicalize(normalizedDir)
}

func normalizeDiscoveredTarget(target File, configDir string) File {
	target.Path = tspath.NormalizePath(target.Path)
	if target.CanonicalPath == "" {
		target.CanonicalPath = target.Path
	} else {
		target.CanonicalPath = tspath.NormalizePath(target.CanonicalPath)
	}
	if target.CanonicalParentPath == "" {
		target.CanonicalParentPath = tspath.GetDirectoryPath(target.CanonicalPath)
	} else {
		target.CanonicalParentPath = tspath.NormalizePath(target.CanonicalParentPath)
	}
	target.ConfigDirectory = configDir
	return target
}

func buildAllowFileSet(explicitFiles []*explicitLintTarget) map[string]*explicitLintTarget {
	if explicitFiles == nil {
		return nil
	}
	allowFileSet := make(map[string]*explicitLintTarget, len(explicitFiles))
	for _, explicitFile := range explicitFiles {
		if explicitFile == nil {
			continue
		}
		key := exactPathComparisonKey(explicitFile.target.Path)
		if _, exists := allowFileSet[key]; !exists {
			allowFileSet[key] = explicitFile
		}
	}
	return allowFileSet
}

func collectExplicitTargets(
	explicitFiles []*explicitLintTarget,
	configDir string,
	scanRoot string,
	useCaseSensitive bool,
	targetMatcher rslintconfig.TargetMatcher,
) []File {
	if len(explicitFiles) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(explicitFiles))
	targets := make([]File, 0, len(explicitFiles))
	for _, explicitFile := range explicitFiles {
		if explicitFile == nil {
			continue
		}
		key := exactPathComparisonKey(explicitFile.target.Path)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		if explicitFile.selectedBy(configDir, scanRoot, useCaseSensitive, targetMatcher) {
			targets = append(targets, normalizeDiscoveredTarget(explicitFile.target, configDir))
		}
	}
	return targets
}

func prepareLintWalkRoot(
	order int,
	configDir string,
	scanRoot string,
	fsys vfs.FS,
	targetMatcher rslintconfig.TargetMatcher,
	allowFileSet map[string]*explicitLintTarget,
	allowDirs []rslintconfig.DirectoryIdentity,
	stopDirs []string,
	useCaseSensitive bool,
	pathSpaces *rslintconfig.PathSpaceSnapshot,
	ownerIndex *OwnerIndex,
	assignedExplicitOwners map[tspath.PathKey]string,
) []lintWalkJob {
	if scanRoot == "" {
		scanRoot = configDir
	}
	directWalkRoot := frozenWalkRoot(scanRoot, allowDirs, pathSpaces)
	gitWalkRoot := directWalkRoot
	if len(allowDirs) == 1 {
		gitWalkRoot = allowDirs[0]
	}
	directWalkProjection := allowDirs == nil
	if len(allowDirs) == 1 &&
		rslintconfig.ExactPathID(allowDirs[0].LexicalPath) == rslintconfig.ExactPathID(scanRoot) {
		directWalkRoot = allowDirs[0]
		directWalkProjection = true
	}

	normalizedScanRoot := normalizeWalkPath(scanRoot)
	root := &lintWalkRoot{
		order:                  order,
		configDir:              configDir,
		scanRoot:               scanRoot,
		normalizedScanRoot:     normalizedScanRoot,
		resolvedAllowDirs:      allowDirs,
		directWalkRoot:         directWalkRoot,
		gitWalkRoot:            gitWalkRoot,
		directWalkProjection:   directWalkProjection,
		targetMatcher:          targetMatcher,
		allowFileSet:           allowFileSet,
		stopWalkDirs:           normalizeStopWalkDirs(normalizedScanRoot, stopDirs, useCaseSensitive),
		useCaseSensitive:       useCaseSensitive,
		fsys:                   fsys,
		pathSpaces:             pathSpaces,
		ownerIndex:             ownerIndex,
		assignedExplicitOwners: assignedExplicitOwners,
	}

	walkRoots := discoverWalkRoots(directWalkRoot, allowDirs)
	walkRoots = filterInitialWalkRoots(
		walkRoots,
		func(walkPath string) bool {
			fullPath := tspath.NormalizePath(tspath.CombinePaths(root.normalizedScanRoot, walkPath))
			return root.allProjectedDirectoriesMatch(
				fullPath, root.physicalWalkPath(walkPath, fullPath),
				func(directory rslintconfig.DirectoryIdentity) bool {
					return rslintconfig.IsDefaultExcludedPath(directory.LexicalPath, root.scanRoot, root.useCaseSensitive)
				},
			)
		},
		func(walkPath string) bool {
			fullPath := tspath.NormalizePath(tspath.CombinePaths(root.normalizedScanRoot, walkPath))
			return root.allProjectedDirectoriesMatch(
				fullPath, root.physicalWalkPath(walkPath, fullPath),
				root.targetMatcher.CanPruneDirectory,
			)
		},
		root.stopWalkDirs,
		useCaseSensitive,
	)
	if len(walkRoots) == 0 {
		return nil
	}
	jobs := make([]lintWalkJob, len(walkRoots))
	for i, walkPath := range walkRoots {
		jobs[i] = lintWalkJob{root: root, walkPath: walkPath}
	}
	return jobs
}

func (r *lintWalkRoot) physicalWalkPath(walkPath string, fullPath string) string {
	for current := fullPath; current != ""; current = tspath.GetDirectoryPath(current) {
		if rslintconfig.ExactPathID(current) == rslintconfig.ExactPathID(r.directWalkRoot.LexicalPath) {
			break
		}
		if physical, frozen := r.pathSpaces.PhysicalDirectory(current); frozen {
			relative, within := rslintconfig.RelativePathWithinConfigRoot(fullPath, current, true)
			if within {
				return tspath.ResolvePath(physical, relative)
			}
		}
		if parent := tspath.GetDirectoryPath(current); parent == current {
			break
		}
	}
	return tspath.ResolvePath(r.directWalkRoot.CanonicalPath, walkPath)
}

func (r *lintWalkRoot) allProjectedDirectoriesMatch(
	fullPath string,
	physicalPath string,
	predicate func(rslintconfig.DirectoryIdentity) bool,
) bool {
	if r.directWalkProjection {
		return predicate(rslintconfig.DirectoryIdentity{LexicalPath: fullPath, CanonicalPath: physicalPath})
	}
	projections := projectPathThroughRequestedDirectories(
		fullPath, physicalPath, r.resolvedAllowDirs, r.useCaseSensitive,
	)
	if len(projections) == 0 {
		return false
	}
	for _, projection := range projections {
		if !predicate(rslintconfig.DirectoryIdentity{LexicalPath: projection, CanonicalPath: physicalPath}) {
			return false
		}
	}
	return true
}

func (r *lintWalkRoot) walkDirectory(walkPath string, out *[]walkedTarget, matchSlab *targetMatchSlab) []lintWalkJob {
	dirFullPath := tspath.NormalizePath(tspath.CombinePaths(r.normalizedScanRoot, walkPath))
	physicalDirectory := r.physicalWalkPath(walkPath, dirFullPath)

	var directProjBuf [1]string
	var dirProjections []string
	if r.directWalkProjection {
		directProjBuf[0] = dirFullPath
		dirProjections = directProjBuf[:]
	} else {
		dirProjections = projectPathThroughRequestedDirectories(
			dirFullPath, physicalDirectory, r.resolvedAllowDirs, r.useCaseSensitive,
		)
	}

	gitEntryBlocked := false
	if len(dirProjections) > 0 {
		gitEntryBlocked = true
		for _, projection := range dirProjections {
			if !r.targetMatcher.GitEntryBlocked(
				rslintconfig.DirectoryIdentity{LexicalPath: projection, CanonicalPath: physicalDirectory},
				r.gitWalkRoot,
			) {
				gitEntryBlocked = false
				break
			}
		}
	}

	if r.fsys == nil {
		return nil
	}
	accessible := hostfs.VFSGetAccessibleEntries(r.fsys, physicalDirectory)

	var childJobs []lintWalkJob
	parentRealPath := ""
	for _, name := range accessible.Directories {
		if rslintconfig.IsDefaultExcludedDirectoryName(name, r.useCaseSensitive) {
			continue
		}
		childPath := path.Join(walkPath, name)
		if isStoppedWalkPath(childPath, r.stopWalkDirs, r.useCaseSensitive) {
			continue
		}
		if isSymlinkLintDirectory(r.fsys, physicalDirectory, name, accessible.Symlinks, &parentRealPath, r.useCaseSensitive) {
			continue
		}
		childFullPath := tspath.NormalizePath(tspath.CombinePaths(r.normalizedScanRoot, childPath))
		childPhysical := tspath.CombinePaths(physicalDirectory, name)
		if strings.IndexByte(name, '\\') >= 0 && (!isDirectNormalizedChild(dirFullPath, childFullPath, r.useCaseSensitive) ||
			r.allProjectedDirectoriesMatch(
				childFullPath,
				childPhysical,
				func(directory rslintconfig.DirectoryIdentity) bool {
					return rslintconfig.IsDefaultExcludedPath(directory.LexicalPath, r.scanRoot, r.useCaseSensitive)
				},
			)) {
			continue
		}
		if r.allProjectedDirectoriesMatch(childFullPath, childPhysical, r.targetMatcher.CanPruneDirectoryEntry) {
			continue
		}
		childJobs = append(childJobs, lintWalkJob{root: r, walkPath: childPath})
	}

	if len(accessible.Files) == 0 {
		return childJobs
	}

	// Hoist directory-level default-exclusion checks out of the per-file loop.
	var nonExcludedDirProjections []string
	if len(dirProjections) == 1 {
		if !rslintconfig.IsDefaultExcludedPath(dirProjections[0], r.scanRoot, r.useCaseSensitive) {
			nonExcludedDirProjections = dirProjections
		}
	} else if len(dirProjections) > 1 {
		for _, projection := range dirProjections {
			if !rslintconfig.IsDefaultExcludedPath(projection, r.scanRoot, r.useCaseSensitive) {
				nonExcludedDirProjections = append(nonExcludedDirProjections, projection)
			}
		}
	}

	if len(nonExcludedDirProjections) == 0 && (len(dirProjections) > 0 || r.allowFileSet == nil) {
		return childJobs
	}

	// A leaf symlink changes the file identity, never its containing directory.
	canonicalParentPath := tspath.NormalizePath(physicalDirectory)
	if len(canonicalParentPath) > tspath.GetRootLength(canonicalParentPath) {
		canonicalParentPath = tspath.RemoveTrailingDirectorySeparator(canonicalParentPath)
	}

	// Hoist per-directory Git directory-plan and global-ignore directory-block
	// lookups across every file in this directory.
	dirMatcher := r.targetMatcher.ForDirectory(canonicalParentPath, gitEntryBlocked)

	// Hoist owner resolution once per directory projection; leaf symlinks whose
	// canonical directory diverges from canonicalParentPath fall back per file.
	var singleDirOwner string
	var multiDirOwners []string
	if r.ownerIndex != nil && len(nonExcludedDirProjections) > 0 && canonicalParentPath != "" {
		if len(nonExcludedDirProjections) == 1 {
			singleDirOwner, _ = r.ownerIndex.ResolveDirectory(nonExcludedDirProjections[0], canonicalParentPath)
		} else {
			multiDirOwners = make([]string, len(nonExcludedDirProjections))
			for i, projection := range nonExcludedDirProjections {
				multiDirOwners[i], _ = r.ownerIndex.ResolveDirectory(projection, canonicalParentPath)
			}
		}
	}

	for _, name := range accessible.Files {
		if !rslintconfig.IsSupportedLintFile(name) {
			continue
		}
		if rslintconfig.IsDefaultExcludedDirectoryName(name, r.useCaseSensitive) {
			continue
		}
		needsRealpath := accessible.Symlinks == nil
		if !needsRealpath {
			_, needsRealpath = accessible.Symlinks[name]
		}
		r.processFile(
			name,
			dirFullPath,
			physicalDirectory,
			canonicalParentPath,
			nonExcludedDirProjections,
			len(dirProjections) == 0,
			needsRealpath,
			&dirMatcher,
			singleDirOwner,
			multiDirOwners,
			matchSlab,
			out,
		)
	}

	return childJobs
}

func (r *lintWalkRoot) processFile(
	name string,
	dirFullPath string,
	physicalDirectory string,
	canonicalParentPath string,
	nonExcludedDirProjections []string,
	noDirProjections bool,
	needsRealpath bool,
	dirMatcher *rslintconfig.DirectoryTargetMatcher,
	singleDirOwner string,
	multiDirOwners []string,
	matchSlab *targetMatchSlab,
	out *[]walkedTarget,
) {
	var fallbackBuf [1]string
	var fileProjections []string
	if noDirProjections {
		fullPath := tspath.NormalizePath(tspath.CombinePaths(dirFullPath, name))
		if strings.IndexByte(name, '\\') >= 0 && !isDirectNormalizedChild(dirFullPath, fullPath, r.useCaseSensitive) {
			return
		}
		if _, ok := r.allowFileSet[exactPathComparisonKey(fullPath)]; !ok {
			return
		}
		if rslintconfig.IsDefaultExcludedPath(fullPath, r.scanRoot, r.useCaseSensitive) {
			return
		}
		fallbackBuf[0] = fullPath
		fileProjections = fallbackBuf[:]
	}

	physicalPath := tspath.CombinePaths(physicalDirectory, name)
	canonicalPath := physicalPath
	if needsRealpath && r.fsys != nil {
		if resolved := hostfs.VFSRealpath(r.fsys, physicalPath); resolved != "" {
			canonicalPath = resolved
		}
	}
	canonicalPath = tspath.NormalizePath(canonicalPath)
	isDivergentLeafSymlink := needsRealpath && canonicalParentPath != "" &&
		tspath.GetDirectoryPath(canonicalPath) != canonicalParentPath

	emitProjection := func(projection string, hoistedOwner string, useHoistedOwner bool) {
		if r.ownerIndex != nil && len(r.assignedExplicitOwners) == 0 && useHoistedOwner && hoistedOwner != r.configDir {
			return
		}
		target := File{
			PathIdentity: rslintconfig.PathIdentity{
				Path:                projection,
				CanonicalPath:       canonicalPath,
				CanonicalParentPath: canonicalParentPath,
			},
			ConfigDirectory: r.configDir,
		}
		match := dirMatcher.MatchFile(target.Identity())
		if !match.Selected() || match.GloballyIgnored() {
			return
		}
		if r.ownerIndex != nil {
			resolvedByExplicit := false
			if len(r.assignedExplicitOwners) > 0 {
				targetID := hostfs.PathKey(target.Path, "", tspath.CaseSensitive)
				if assignedOwner, assigned := r.assignedExplicitOwners[targetID]; assigned {
					if assignedOwner != r.configDir {
						return
					}
					resolvedByExplicit = true
				}
			}
			if !resolvedByExplicit {
				ownerDir := hoistedOwner
				if !useHoistedOwner {
					ownerDir, _ = r.ownerIndex.Resolve(target.Identity())
				}
				if ownerDir != r.configDir {
					return
				}
			}
		}
		target.match = matchSlab.alloc(match)
		*out = append(*out, walkedTarget{order: r.order, file: target})
	}

	if noDirProjections {
		emitProjection(fileProjections[0], "", false)
		return
	}
	hasBackslash := strings.IndexByte(name, '\\') >= 0
	canUseHoistedOwner := !hasBackslash && canonicalParentPath != "" && !isDivergentLeafSymlink
	for i, dirProj := range nonExcludedDirProjections {
		projection := tspath.NormalizePath(tspath.CombinePaths(dirProj, name))
		if hasBackslash && (!isDirectNormalizedChild(dirProj, projection, r.useCaseSensitive) ||
			rslintconfig.IsDefaultExcludedPath(projection, r.scanRoot, r.useCaseSensitive)) {
			continue
		}
		hoistedOwner := singleDirOwner
		if len(multiDirOwners) > 0 {
			hoistedOwner = multiDirOwners[i]
		}
		emitProjection(projection, hoistedOwner, canUseHoistedOwner)
	}
}

func executeLintWalkJobs(jobs []lintWalkJob, singleThreaded bool) [][]walkedTarget {
	if len(jobs) == 0 {
		return nil
	}
	workers := targetWalkWorkers(singleThreaded)
	pool := newWorkerWalkPool[lintWalkJob](workers)
	workerTargets := make([][]walkedTarget, workers)
	workerSlabs := make([]targetMatchSlab, workers)

	// Submit in reverse so LIFO pops root 0 first when workers == 1.
	initial := make([]lintWalkJob, len(jobs))
	for i, job := range jobs {
		initial[len(jobs)-1-i] = job
	}
	pool.submitMany(initial)
	pool.run(func(workerID int, job lintWalkJob) []lintWalkJob {
		return job.root.walkDirectory(job.walkPath, &workerTargets[workerID], &workerSlabs[workerID])
	})
	return workerTargets
}

func mergeLintTargets(
	explicit []File,
	workerBatches [][]walkedTarget,
	returnNilWhenEmpty bool,
) []File {
	total := len(explicit)
	for _, batch := range workerBatches {
		total += len(batch)
	}
	if total == 0 {
		if returnNilWhenEmpty {
			return nil
		}
		return []File{}
	}

	seen := make(map[tspath.PathKey]int, total)
	result := make([]File, 0, total)
	winnerOrder := make([]int, 0, total)

	// Explicit targets establish their frozen identity before any overlapping
	// directory walk can discover the same lexical path.
	for _, target := range explicit {
		key := hostfs.PathKey(target.Path, "", tspath.CaseSensitive)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = len(result)
		result = append(result, target)
		winnerOrder = append(winnerOrder, -1)
	}

	for _, batch := range workerBatches {
		for _, item := range batch {
			key := hostfs.PathKey(item.file.Path, "", tspath.CaseSensitive)
			if idx, exists := seen[key]; exists {
				if item.order < winnerOrder[idx] ||
					(item.order == winnerOrder[idx] && item.file.Path < result[idx].Path) {
					result[idx] = item.file
					winnerOrder[idx] = item.order
				}
				continue
			}
			seen[key] = len(result)
			result = append(result, item.file)
			winnerOrder = append(winnerOrder, item.order)
		}
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Path < result[j].Path
	})
	return result
}

func discoverLintTargetsWithPreparedFiles(
	config rslintconfig.RslintConfig,
	configDir string,
	scanRoot string,
	fsys vfs.FS,
	explicitFiles []*explicitLintTarget,
	allowDirs []rslintconfig.DirectoryIdentity,
	stopDirs []string,
	singleThreaded bool,
	pathSpaces *rslintconfig.PathSpaceSnapshot,
	gitPolicy *rslintconfig.GitPolicy,
) []File {
	configDir = tspath.NormalizePath(configDir)
	scanRoot = tspath.NormalizePath(scanRoot)
	if scanRoot == "" {
		scanRoot = configDir
	}
	useCaseSensitive := hostfs.VFSCaseSensitive(fsys)
	targetMatcher := mustTargetMatcher(config, configDir, fsys, pathSpaces, gitPolicy)

	var explicitTargets []File
	if explicitFiles != nil {
		explicitTargets = collectExplicitTargets(explicitFiles, configDir, scanRoot, useCaseSensitive, targetMatcher)
		if allowDirs == nil {
			return mergeLintTargets(explicitTargets, nil, false)
		}
	}

	if allowDirs == nil {
		jobs := prepareLintWalkRoot(
			0, configDir, scanRoot, fsys, targetMatcher, nil, nil,
			stopDirs, useCaseSensitive, pathSpaces, nil, nil,
		)
		return mergeLintTargets(explicitTargets, executeLintWalkJobs(jobs, singleThreaded), false)
	}
	if len(allowDirs) == 0 {
		return mergeLintTargets(explicitTargets, nil, false)
	}

	var allJobs []lintWalkJob
	for rootOrder, root := range allowDirs {
		if rslintconfig.IsDefaultExcludedPath(root.LexicalPath, scanRoot, useCaseSensitive) ||
			targetMatcher.CanPruneDirectory(root) {
			continue
		}
		jobs := prepareLintWalkRoot(
			rootOrder,
			configDir,
			tspath.NormalizePath(root.LexicalPath),
			fsys,
			targetMatcher,
			nil,
			[]rslintconfig.DirectoryIdentity{root},
			stopDirs,
			useCaseSensitive,
			pathSpaces,
			nil,
			nil,
		)
		allJobs = append(allJobs, jobs...)
	}

	return mergeLintTargets(explicitTargets, executeLintWalkJobs(allJobs, singleThreaded), false)
}
