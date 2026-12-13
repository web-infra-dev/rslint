package target

import (
	"path"
	"runtime"
	"sort"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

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
	if allowDirs == nil {
		return discoverLintTargetsWithinRoot(
			config, configDir, scanRoot, fsys, explicitFiles, nil, stopDirs, singleThreaded, pathSpaces, gitPolicy,
		)
	}

	targets := []File{}
	if explicitFiles != nil {
		targets = discoverLintTargetsWithinRoot(
			config, configDir, scanRoot, fsys, explicitFiles, nil, stopDirs, singleThreaded, pathSpaces, gitPolicy,
		)
	}
	if len(allowDirs) == 0 {
		return targets
	}

	useCaseSensitive := hostfs.VFSCaseSensitive(fsys)
	targetMatcher := mustTargetMatcher(config, configDir, fsys, pathSpaces, gitPolicy)
	for _, root := range allowDirs {
		if rslintconfig.IsDefaultExcludedPath(root.LexicalPath, scanRoot, useCaseSensitive) ||
			targetMatcher.CanPruneDirectory(root) {
			continue
		}
		targets = append(targets, discoverLintTargetsWithinRoot(
			config,
			configDir,
			root.LexicalPath,
			fsys,
			nil,
			[]rslintconfig.DirectoryIdentity{root},
			stopDirs,
			singleThreaded,
			pathSpaces,
			gitPolicy,
		)...)
	}

	seen := make(map[string]struct{}, len(targets))
	deduplicated := targets[:0]
	for _, target := range targets {
		key := rslintconfig.ExactPathID(target.Path)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		deduplicated = append(deduplicated, target)
	}
	sort.Slice(deduplicated, func(i, j int) bool {
		return deduplicated[i].Path < deduplicated[j].Path
	})
	return deduplicated
}

func discoverLintTargetsWithinRoot(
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
	useCaseSensitive := hostfs.VFSCaseSensitive(fsys)
	comparisonKey := func(filePath string) string {
		return hostfs.PathKey(tspath.NormalizePath(filePath), "", tspath.CaseSensitive).AsString()
	}
	configDir = tspath.NormalizePath(configDir)
	scanRoot = tspath.NormalizePath(scanRoot)
	if scanRoot == "" {
		scanRoot = configDir
	}

	resolvedAllowDirs := allowDirs
	directWalkRoot := frozenWalkRoot(scanRoot, allowDirs, pathSpaces)
	gitWalkRoot := directWalkRoot
	if len(allowDirs) == 1 {
		gitWalkRoot = allowDirs[0]
	}
	directWalkProjection := allowDirs == nil
	if len(resolvedAllowDirs) == 1 &&
		rslintconfig.ExactPathID(resolvedAllowDirs[0].LexicalPath) == rslintconfig.ExactPathID(scanRoot) {
		directWalkRoot = resolvedAllowDirs[0]
		directWalkProjection = true
	}

	targetMatcher := mustTargetMatcher(config, configDir, fsys, pathSpaces, gitPolicy)

	var allowFileSet map[string]*explicitLintTarget
	if explicitFiles != nil {
		allowFileSet = make(map[string]*explicitLintTarget, len(explicitFiles))
		for _, explicitFile := range explicitFiles {
			if explicitFile == nil {
				continue
			}
			key := comparisonKey(explicitFile.target.Path)
			if _, exists := allowFileSet[key]; !exists {
				allowFileSet[key] = explicitFile
			}
		}
	}

	var (
		matchChunk     []rslintconfig.TargetMatch
		nextMatchChunk = 8
	)
	allocTargetMatch := func(match rslintconfig.TargetMatch) *rslintconfig.TargetMatch {
		if len(matchChunk) == 0 {
			matchChunk = make([]rslintconfig.TargetMatch, nextMatchChunk)
			if nextMatchChunk < 512 {
				nextMatchChunk = min(nextMatchChunk*4, 512)
			}
		}
		slot := &matchChunk[0]
		*slot = match
		matchChunk = matchChunk[1:]
		return slot
	}

	targetFiles := []File{}
	seenTargets := make(map[string]struct{})
	addTargetWithMatch := func(target File, match rslintconfig.TargetMatch, allocMatch bool) {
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
		key := comparisonKey(target.Path)
		if _, seen := seenTargets[key]; seen {
			return
		}
		seenTargets[key] = struct{}{}
		if allocMatch {
			target.match = allocTargetMatch(match)
		}
		target.ConfigDirectory = configDir
		targetFiles = append(targetFiles, target)
	}
	addTarget := func(target File) {
		addTargetWithMatch(target, rslintconfig.TargetMatch{}, false)
	}

	addExplicitTargets := func() {
		for _, explicitFile := range allowFileSet {
			if explicitFile.selectedBy(
				configDir,
				scanRoot,
				useCaseSensitive,
				targetMatcher,
			) {
				addTarget(explicitFile.target)
			}
		}
	}

	// Literal targets establish their frozen identity before any overlapping
	// directory walk can discover the same lexical path with a later filesystem
	// observation. The file-only case then returns immediately (lint-staged).
	if allowFileSet != nil {
		addExplicitTargets()
		if allowDirs == nil {
			sort.Slice(targetFiles, func(i, j int) bool { return targetFiles[i].Path < targetFiles[j].Path })
			return targetFiles
		}
	}

	normalizedScanRoot := normalizeWalkPath(scanRoot)
	directWalkRootID := rslintconfig.ExactPathID(directWalkRoot.LexicalPath)
	physicalWalkPath := func(walkPath string) string {
		fullPath := tspath.NormalizePath(tspath.CombinePaths(normalizedScanRoot, walkPath))
		for current := fullPath; current != ""; current = tspath.GetDirectoryPath(current) {
			if rslintconfig.ExactPathID(current) == directWalkRootID {
				break
			}
			if physical, frozen := pathSpaces.PhysicalDirectory(current); frozen {
				relative, within := rslintconfig.RelativePathWithinConfigRoot(fullPath, current, true)
				if within {
					return tspath.ResolvePath(physical, relative)
				}
			}
			if parent := tspath.GetDirectoryPath(current); parent == current {
				break
			}
		}
		return tspath.ResolvePath(directWalkRoot.CanonicalPath, walkPath)
	}
	childPhysicalDirectory := func(childFullPath, parentPhysicalDir, name string) string {
		if rslintconfig.ExactPathID(childFullPath) == directWalkRootID {
			return tspath.ResolvePath(directWalkRoot.CanonicalPath, "")
		}
		if physical, frozen := pathSpaces.PhysicalDirectory(childFullPath); frozen {
			return tspath.ResolvePath(physical, "")
		}
		return tspath.ResolvePath(parentPhysicalDir, name)
	}

	type walkDirectory struct {
		walkPath    string
		fullPath    string
		physicalDir string
	}
	type matchedTarget struct {
		file  File
		match rslintconfig.TargetMatch
	}

	var (
		targetMu  sync.Mutex
		dirIgnore sync.Map // map[string]bool — pattern check cache when multiple walk roots overlap
	)

	stopWalkDirs := normalizeStopWalkDirs(normalizedScanRoot, stopDirs, useCaseSensitive)

	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	if singleThreaded {
		workers = 1
	}

	pathProjectionsForWalk := func(fullPath, physicalPath string) []string {
		if directWalkProjection {
			return []string{fullPath}
		}
		return projectPathThroughRequestedDirectories(
			fullPath, physicalPath, resolvedAllowDirs, useCaseSensitive,
		)
	}
	allProjectedDirectoriesMatch := func(
		fullPath, physicalPath string,
		predicate func(rslintconfig.DirectoryIdentity) bool,
	) bool {
		if directWalkProjection {
			return predicate(rslintconfig.DirectoryIdentity{LexicalPath: fullPath, CanonicalPath: physicalPath})
		}
		projections := pathProjectionsForWalk(fullPath, physicalPath)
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

	processFile := func(
		parentFullPath, parentPhysicalDir, name string,
		needsRealpath, gitEntryBlocked bool,
		matched *[]matchedTarget,
	) {
		fullPath := tspath.ResolvePath(parentFullPath, name)
		physicalPath := tspath.ResolvePath(parentPhysicalDir, name)
		if directWalkProjection {
			if rslintconfig.IsDefaultExcludedPath(fullPath, scanRoot, useCaseSensitive) {
				return
			}
			canonicalPath := physicalPath
			if needsRealpath && fsys != nil {
				if resolved := hostfs.VFSRealpath(fsys, physicalPath); resolved != "" {
					canonicalPath = resolved
				}
			}
			// A leaf symlink changes the file identity, never its containing directory.
			target := File{
				PathIdentity: rslintconfig.PathIdentity{
					Path:                fullPath,
					CanonicalPath:       canonicalPath,
					CanonicalParentPath: tspath.GetDirectoryPath(physicalPath),
				},
				ConfigDirectory: configDir,
			}
			match := targetMatcher.MatchFileWithGitEntryBlock(target.Identity(), gitEntryBlocked)
			if !match.Selected() || match.GloballyIgnored() {
				return
			}
			*matched = append(*matched, matchedTarget{file: target, match: match})
			return
		}

		projections := projectPathThroughRequestedDirectories(
			fullPath, physicalPath, resolvedAllowDirs, useCaseSensitive,
		)
		if len(projections) == 0 {
			if allowFileSet == nil {
				return
			}
			if _, ok := allowFileSet[comparisonKey(fullPath)]; !ok {
				return
			}
			projections = []string{fullPath}
		}
		canonicalPath := physicalPath
		if needsRealpath && fsys != nil {
			if resolved := hostfs.VFSRealpath(fsys, physicalPath); resolved != "" {
				canonicalPath = resolved
			}
		}
		// A leaf symlink changes the file identity, never its containing directory.
		canonicalParentPath := tspath.GetDirectoryPath(physicalPath)
		for _, projection := range projections {
			if rslintconfig.IsDefaultExcludedPath(projection, scanRoot, useCaseSensitive) {
				continue
			}
			if !rslintconfig.IsSupportedLintFile(projection) {
				continue
			}
			target := File{
				PathIdentity: rslintconfig.PathIdentity{
					Path:                projection,
					CanonicalPath:       canonicalPath,
					CanonicalParentPath: canonicalParentPath,
				},
				ConfigDirectory: configDir,
			}
			match := targetMatcher.MatchFileWithGitEntryBlock(target.Identity(), gitEntryBlocked)
			if !match.Selected() || match.GloballyIgnored() {
				continue
			}
			*matched = append(*matched, matchedTarget{file: target, match: match})
		}
	}

	walkRoots := discoverWalkRoots(directWalkRoot, allowDirs)
	rootInfos := make(map[string]walkDirectory, len(walkRoots))
	resolveInitialRoot := func(walkPath string) walkDirectory {
		if info, ok := rootInfos[walkPath]; ok {
			return info
		}
		info := walkDirectory{
			walkPath:    walkPath,
			fullPath:    tspath.NormalizePath(tspath.CombinePaths(normalizedScanRoot, walkPath)),
			physicalDir: physicalWalkPath(walkPath),
		}
		rootInfos[walkPath] = info
		return info
	}
	walkRoots = filterInitialWalkRoots(
		walkRoots,
		func(walkPath string) bool {
			info := resolveInitialRoot(walkPath)
			return allProjectedDirectoriesMatch(
				info.fullPath, info.physicalDir,
				func(directory rslintconfig.DirectoryIdentity) bool {
					return rslintconfig.IsDefaultExcludedPath(directory.LexicalPath, scanRoot, useCaseSensitive)
				},
			)
		},
		func(walkPath string) bool {
			info := resolveInitialRoot(walkPath)
			return allProjectedDirectoriesMatch(
				info.fullPath, info.physicalDir,
				targetMatcher.CanPruneDirectory,
			)
		},
		stopWalkDirs,
		useCaseSensitive,
	)
	if len(walkRoots) == 0 {
		sort.Slice(targetFiles, func(i, j int) bool { return targetFiles[i].Path < targetFiles[j].Path })
		return targetFiles
	}

	useDirIgnoreCache := len(walkRoots) > 1
	needWalkPath := len(stopWalkDirs) > 0 || useDirIgnoreCache

	work := func(dir walkDirectory) []walkDirectory {
		gitEntryBlocked := allProjectedDirectoriesMatch(
			dir.fullPath, dir.physicalDir,
			func(directory rslintconfig.DirectoryIdentity) bool {
				return targetMatcher.GitEntryBlocked(directory, gitWalkRoot)
			},
		)
		entries := readLintDirectory(fsys, dir.physicalDir)

		var (
			childDirs []walkDirectory
			matched   []matchedTarget
		)
		for i, e := range entries {
			if i > 0 && e.name == entries[i-1].name && e.directory == entries[i-1].directory {
				continue
			}
			name := e.name
			if e.directory {
				if rslintconfig.IsDefaultExcludedDirectoryName(name, useCaseSensitive) {
					continue
				}
				var childPath string
				if needWalkPath {
					childPath = path.Join(dir.walkPath, name)
					if isStoppedWalkPath(childPath, stopWalkDirs, useCaseSensitive) {
						continue
					}
					if useDirIgnoreCache {
						if cached, ok := dirIgnore.Load(childPath); ok {
							if blocked, _ := cached.(bool); blocked {
								continue
							}
							childFullPath := tspath.ResolvePath(dir.fullPath, name)
							childDirs = append(childDirs, walkDirectory{
								walkPath:    childPath,
								fullPath:    childFullPath,
								physicalDir: childPhysicalDirectory(childFullPath, dir.physicalDir, name),
							})
							continue
						}
					}
				}
				childFullPath := tspath.ResolvePath(dir.fullPath, name)
				childPhysical := childPhysicalDirectory(childFullPath, dir.physicalDir, name)
				blocked := allProjectedDirectoriesMatch(
					childFullPath, childPhysical,
					targetMatcher.CanPruneDirectoryEntry,
				)
				if useDirIgnoreCache {
					dirIgnore.Store(childPath, blocked)
				}
				if blocked {
					continue
				}
				childDirs = append(childDirs, walkDirectory{
					walkPath:    childPath,
					fullPath:    childFullPath,
					physicalDir: childPhysical,
				})
			} else if rslintconfig.IsSupportedLintFile(name) {
				processFile(dir.fullPath, dir.physicalDir, name, e.needsRealpath, gitEntryBlocked, &matched)
			}
		}
		if len(matched) > 0 {
			targetMu.Lock()
			for _, item := range matched {
				addTargetWithMatch(item.file, item.match, true)
			}
			targetMu.Unlock()
		}
		return childDirs
	}

	initialDirs := make([]walkDirectory, len(walkRoots))
	for i, root := range walkRoots {
		initialDirs[i] = resolveInitialRoot(root)
	}
	pool := newWalkPoolFor[walkDirectory](workers)
	pool.submitMany(initialDirs)
	pool.run(work)

	sort.Slice(targetFiles, func(i, j int) bool { return targetFiles[i].Path < targetFiles[j].Path })
	return targetFiles
}
