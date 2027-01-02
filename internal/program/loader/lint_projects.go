package loader

import (
	"maps"
	"runtime"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

type parsedServiceConfig struct {
	parsed      *tsoptions.ParsedCommandLine
	err         error
	speculative *speculativeParseRecord
}

type serviceParseTask struct {
	path        string
	speculative bool
}

type serviceTargetEntry struct {
	file     target.File
	root     string
	normPath string
	fileKey  tspath.PathKey
}

type serviceDirProbeKey struct {
	dir  string
	root string
}

type serviceDirProbe struct {
	cursor  projectfs.ConfigProbeCursor
	cfgPath string
	targets []int
}

// discoverServiceProjects adds only directly selected configs to the existing
// construction plan. Unmatched targets get an empty candidate list and remain
// gaps even if some other target's Program imports their source files.
func (s *Session) discoverServiceProjects(
	plan *projectPlan,
	fsys vfs.FS,
	targets target.Plan,
	policies map[target.File]rslintconfig.ProjectPolicy,
	singleThreaded bool,
) error {
	if len(policies) == 0 {
		return nil
	}
	var serviceTargets []serviceTargetEntry
	cs := hostfs.VFSCaseSensitivity(fsys)
	for _, file := range targets.Files {
		root := policies[file].ServiceRootDirectory
		if root == "" {
			continue
		}
		if serviceTargets == nil {
			serviceTargets = make([]serviceTargetEntry, 0, len(targets.Files))
		}
		norm := tspath.NormalizePath(file.Path)
		serviceTargets = append(serviceTargets, serviceTargetEntry{
			file:     file,
			root:     root,
			normPath: norm,
			fileKey:  hostfs.PathKey(norm, "", cs),
		})
	}
	if len(serviceTargets) == 0 {
		return nil
	}

	// Key pre-parsed entries by exact requested path string so case-insensitive
	// filesystems preserve exact sequential path casing for tsconfigPath,
	// programCwd, FileNames(), and parse error messages.
	var preParsed map[string]parsedServiceConfig
	discovery := projectfs.NewTypeScriptProjectDiscovery(fsys, func(path string) (*tsoptions.ParsedCommandLine, error) {
		if preParsed != nil {
			if res, ok := preParsed[path]; ok {
				if res.speculative != nil {
					s.context.commitSpeculativeParse(res.speculative, plan.configDeps)
				}
				return res.parsed, res.err
			}
		}
		return s.context.parsePlanConfig(tspath.GetDirectoryPath(path), path, plan.configDeps)
	})

	if !singleThreaded && len(serviceTargets) > 1 && runtime.GOMAXPROCS(0) > 1 {
		preParsed = s.preParseServiceConfigs(discovery, plan.configDeps, serviceTargets, cs)
	}

	projects := make(map[string][]int)
	if plan.targetProjects == nil {
		plan.targetProjects = make(map[target.File][]int, len(serviceTargets))
	}
	for _, entry := range serviceTargets {
		parsed, err := discovery.Find(entry.file.Path, entry.root)
		if err != nil {
			return err
		}
		plan.targetProjects[entry.file] = nil
		if parsed == nil {
			continue
		}
		path := tspath.NormalizePath(parsed.ConfigName().AsString())
		indexes, exists := projects[path]
		if !exists {
			indexes = []int{len(plan.specs)}
			projects[path] = indexes
			if s.reuseASTsEnabled() {
				parsed = projectfs.ProjectServiceConfig(parsed)
			}
			plan.specs = append(plan.specs, projectSpec{
				tsconfigPath: path, programCwd: tspath.GetDirectoryPath(path),
				parsed: parsed, sourceReferences: true,
			})
		}
		plan.targetProjects[entry.file] = indexes
	}
	return nil
}

const maxSpeculativeRefDepth = 8

// preParseServiceConfigs concurrently parses candidate tsconfig/jsconfig files
// in deterministic phases before sequential Find runs:
//   - nearest: each target's nearest existing ancestor config (never shadowed,
//     guaranteed to be reached by sequential Find in any non-error run).
//   - directRefs + nextAncestors: fallthrough next-ancestor configs for targets
//     missed by a config without active reference search (respecting
//     disableSolutionSearching), plus predicted first-level project references
//     (respecting disableReferencedProjectLoad and
//     disableSourceOfProjectReferenceRedirect).
//   - nestedRefs (depth 2..maxSpeculativeRefDepth): general depth-bounded BFS
//     over any referenced config declaring project references (including
//     solutions that also list files such as env.d.ts), filtered to targets
//     still unresolved by definitive direct owners and guarded against cycles.
//
// Speculative directory and reference probes bypass dependency/input tracking
// and authoritative discovery caches, and speculative parses isolate
// configDependencies and compilerInputs until sequential Find actually consumes
// the pre-parsed entry. Single-target reference lookups stay lazy so early
// matches do not read unused references upfront.
func (s *Session) preParseServiceConfigs(
	discovery *projectfs.TypeScriptProjectDiscovery,
	deps *configDependencies,
	serviceTargets []serviceTargetEntry,
	cs tspath.CaseSensitivity,
) map[string]parsedServiceConfig {
	preParsed := make(map[string]parsedServiceConfig)
	isolateSpeculative := deps != nil || s.context.hasMetadataInputs()
	probeFS := s.context.rawLookupFS()
	prober := discovery.NewConfigProber(probeFS)
	caseInsensitive := !cs.IsCaseSensitive()

	parseOne := func(task serviceParseTask) parsedServiceConfig {
		dir := tspath.GetDirectoryPath(task.path)
		if task.speculative && isolateSpeculative {
			parsed, rec, err := s.context.parseSpeculativePlanConfig(dir, task.path)
			return parsedServiceConfig{parsed: parsed, err: err, speculative: rec}
		}
		parsed, err := s.context.parsePlanConfig(dir, task.path, deps)
		return parsedServiceConfig{parsed: parsed, err: err}
	}

	parseBatch := func(tasks []serviceParseTask) {
		if len(tasks) == 0 {
			return
		}
		if len(tasks) == 1 {
			preParsed[tasks[0].path] = parseOne(tasks[0])
			return
		}
		s.context.enableConcurrentProgramQueries()
		results := make([]parsedServiceConfig, len(tasks))
		workerCount := min(runtime.GOMAXPROCS(0), len(tasks))
		jobs := make(chan int, workerCount)
		var workers sync.WaitGroup
		workers.Add(workerCount)
		for range workerCount {
			go func() {
				defer workers.Done()
				for i := range jobs {
					results[i] = parseOne(tasks[i])
				}
			}()
		}
		for i := range tasks {
			jobs <- i
		}
		close(jobs)
		workers.Wait()
		for i, task := range tasks {
			preParsed[task.path] = results[i]
		}
	}

	// Phase 1 (nearest): group targets by (directory, serviceRoot) and probe
	// only the nearest existing config along each directory's ancestor walk.
	dirIndex := make(map[serviceDirProbeKey]int)
	var dirProbes []serviceDirProbe
	var nearest []serviceParseTask
	queuedNearest := make(map[string]struct{})
	for i, entry := range serviceTargets {
		dirKey := serviceDirProbeKey{
			dir:  tspath.GetDirectoryPath(entry.normPath),
			root: entry.root,
		}
		idx, ok := dirIndex[dirKey]
		if !ok {
			idx = len(dirProbes)
			dirIndex[dirKey] = idx
			cursor := prober.Start(entry.normPath, entry.root)
			cfgPath := prober.Next(&cursor)
			if cfgPath != "" {
				if _, seen := queuedNearest[cfgPath]; !seen {
					queuedNearest[cfgPath] = struct{}{}
					// On case-insensitive filesystems an earlier target may load a
					// case-variant virtual overlay config in a closer directory, so
					// later targets' fallback ancestor configs must stay isolated
					// until sequential Find actually consumes them.
					nearest = append(nearest, serviceParseTask{
						path:        cfgPath,
						speculative: caseInsensitive && idx > 0,
					})
				}
			}
			dirProbes = append(dirProbes, serviceDirProbe{
				cursor:  cursor,
				cfgPath: cfgPath,
			})
		}
		dirProbes[idx].targets = append(dirProbes[idx].targets, i)
	}
	if len(nearest) == 0 {
		return nil
	}
	parseBatch(nearest)

	// Every nearest config is guaranteed to be reached unless an earlier target
	// already fails; stop pre-parsing immediately if any nearest parse failed.
	for _, task := range nearest {
		res := preParsed[task.path]
		if res.err != nil || res.parsed == nil {
			return preParsed
		}
	}

	// Phase 2 (nextAncestors + directRefs): collect guaranteed fallthrough
	// ancestor configs and speculative first-level project references.
	var directBatch []serviceParseTask
	queuedDirect := make(map[string]struct{})
	queueDirect := func(path string, speculative bool) {
		if _, parsed := preParsed[path]; parsed {
			return
		}
		if _, seen := queuedDirect[path]; seen {
			return
		}
		queuedDirect[path] = struct{}{}
		directBatch = append(directBatch, serviceParseTask{path: path, speculative: speculative})
	}

	var refOwnersOrder []string
	refTargetsByConfig := make(map[string][]int)
	for i := range dirProbes {
		dp := &dirProbes[i]
		if dp.cfgPath == "" {
			continue
		}
		parsed := preParsed[dp.cfgPath].parsed
		opts := parsed.CompilerOptions()
		filePaths := parsed.FilePaths()
		hasRefs := len(parsed.ProjectReferences()) > 0
		disableRedirect := opts != nil && opts.DisableSourceOfProjectReferenceRedirect.IsTrue()
		disableRefLoad := opts != nil && opts.DisableReferencedProjectLoad.IsTrue()
		disableSolution := opts != nil && opts.DisableSolutionSearching.IsTrue()

		needsNextAncestor := false
		for _, targetIdx := range dp.targets {
			inDirect := filePaths.Has(serviceTargets[targetIdx].fileKey)
			if hasRefs && ((!inDirect && !disableRefLoad) || (inDirect && !disableRedirect)) {
				if _, exists := refTargetsByConfig[dp.cfgPath]; !exists {
					refOwnersOrder = append(refOwnersOrder, dp.cfgPath)
				}
				refTargetsByConfig[dp.cfgPath] = append(refTargetsByConfig[dp.cfgPath], targetIdx)
			} else if !inDirect && !disableSolution {
				needsNextAncestor = true
			}
		}
		if needsNextAncestor {
			if nextCfg := prober.Next(&dp.cursor); nextCfg != "" {
				queueDirect(nextCfg, caseInsensitive)
			}
		}
	}

	type refExpansionGroup struct {
		targets []int
		refs    []string
		visited map[tspath.PathKey]struct{}
	}
	addVisited := func(visited map[tspath.PathKey]struct{}, refStr string, parsed *tsoptions.ParsedCommandLine) {
		visited[hostfs.PathKey(refStr, "", cs)] = struct{}{}
		if cfgName := parsed.ConfigName().AsString(); cfgName != "" {
			visited[hostfs.PathKey(tspath.NormalizePath(cfgName), "", cs)] = struct{}{}
		}
	}
	isVisited := func(visited map[tspath.PathKey]struct{}, refStr string, parsed *tsoptions.ParsedCommandLine) bool {
		if _, ok := visited[hostfs.PathKey(refStr, "", cs)]; ok {
			return true
		}
		if cfgName := parsed.ConfigName().AsString(); cfgName != "" {
			if _, ok := visited[hostfs.PathKey(tspath.NormalizePath(cfgName), "", cs)]; ok {
				return true
			}
		}
		return false
	}

	// Track the furthest reference index already expanded per exact solution
	// config spelling (separate from per-group cycle detection) so shared
	// project references reached by multiple groups or waves expand any
	// additional [prevMax+1..maxPos] references in parallel without re-probing
	// already-covered prefixes or dropping case-distinct spellings.
	expandedMaxIdx := make(map[string]int)

	var frontier []refExpansionGroup
	for _, cfgPath := range refOwnersOrder {
		parsed := preParsed[cfgPath].parsed
		rawRefs := parsed.ResolvedProjectReferencePaths()
		if len(rawRefs) == 0 {
			continue
		}
		needed := refTargetsByConfig[cfgPath]
		if len(needed) <= 1 {
			continue
		}
		maxPos := maxPredictedRefPosition(rawRefs, serviceTargets, needed, cs)
		if maxPos < 0 {
			continue
		}
		prevMax := -1
		if v, ok := expandedMaxIdx[cfgPath]; ok {
			prevMax = v
		}
		if maxPos > prevMax {
			expandedMaxIdx[cfgPath] = maxPos
		}
		groupVisited := make(map[tspath.PathKey]struct{}, 2)
		addVisited(groupVisited, cfgPath, parsed)
		groupRefs := make([]string, 0, maxPos+1)
		groupSeen := make(map[string]struct{}, maxPos+1)
		for j := 0; j <= maxPos; j++ {
			refPath := rawRefs[j]
			refStr := refPath.AsString()
			if _, dup := groupSeen[refStr]; dup {
				continue
			}
			if _, parsed := preParsed[refStr]; parsed {
				groupSeen[refStr] = struct{}{}
				groupRefs = append(groupRefs, refStr)
				continue
			}
			if _, seen := queuedDirect[refStr]; seen {
				groupSeen[refStr] = struct{}{}
				groupRefs = append(groupRefs, refStr)
				continue
			}
			if j <= prevMax {
				continue
			}
			if !probeFS.FileExists(refPath) {
				continue
			}
			queueDirect(refStr, true)
			groupSeen[refStr] = struct{}{}
			groupRefs = append(groupRefs, refStr)
		}
		if len(groupRefs) > 0 {
			frontier = append(frontier, refExpansionGroup{
				targets: needed,
				refs:    groupRefs,
				visited: groupVisited,
			})
		}
	}
	parseBatch(directBatch)

	// Depth-bounded BFS expansion (depth 2..maxSpeculativeRefDepth): expand any
	// referenced config declaring project references (even if it also includes
	// direct files such as env.d.ts), filtering out targets definitively owned
	// by direct configs at the current wave and guarding against cycles.
	for depth := 2; depth <= maxSpeculativeRefDepth && len(frontier) > 0; depth++ {
		var waveBatch []serviceParseTask
		queuedWave := make(map[string]struct{})
		var nextFrontier []refExpansionGroup

		for _, group := range frontier {
			type candidateSolution struct {
				refStr string
				parsed *tsoptions.ParsedCommandLine
			}
			var candidateSolutions []candidateSolution
			var candidateParsed []*tsoptions.ParsedCommandLine
			var directOwners []*tsoptions.ParsedCommandLine
			seenInGroup := make(map[tspath.PathKey]struct{})

			for _, refStr := range group.refs {
				res, ok := preParsed[refStr]
				if !ok || res.err != nil || res.parsed == nil {
					continue
				}
				opts := res.parsed.CompilerOptions()
				hasRefs := len(res.parsed.ProjectReferences()) > 0
				if len(res.parsed.FileNames()) > 0 && (!hasRefs || (opts != nil && opts.DisableSourceOfProjectReferenceRedirect.IsTrue())) {
					directOwners = append(directOwners, res.parsed)
				}
				if hasRefs && (opts == nil || !opts.DisableReferencedProjectLoad.IsTrue()) {
					if isVisited(group.visited, refStr, res.parsed) {
						continue
					}
					refKey := hostfs.PathKey(refStr, "", cs)
					if _, dup := seenInGroup[refKey]; dup {
						continue
					}
					seenInGroup[refKey] = struct{}{}
					if cfgName := res.parsed.ConfigName().AsString(); cfgName != "" {
						cfgKey := hostfs.PathKey(tspath.NormalizePath(cfgName), "", cs)
						if cfgKey != refKey {
							if _, dup := seenInGroup[cfgKey]; dup {
								continue
							}
							seenInGroup[cfgKey] = struct{}{}
						}
					}
					candidateSolutions = append(candidateSolutions, candidateSolution{
						refStr: refStr,
						parsed: res.parsed,
					})
					candidateParsed = append(candidateParsed, res.parsed)
				}
			}
			if len(candidateSolutions) == 0 {
				continue
			}
			unresolved := filterUnresolvedTargets(group.targets, serviceTargets, directOwners)
			if len(unresolved) <= 1 {
				continue
			}
			nestedMaxPos := predictNestedSolutionMaxPositions(candidateParsed, serviceTargets, unresolved, cs)
			var nextGroupRefs []string
			nextGroupSeen := make(map[string]struct{})
			var nextVisited map[tspath.PathKey]struct{}
			for solIdx, sol := range candidateSolutions {
				maxPos := nestedMaxPos[solIdx]
				if maxPos < 0 {
					continue
				}
				if nextVisited == nil {
					nextVisited = maps.Clone(group.visited)
					if nextVisited == nil {
						nextVisited = make(map[tspath.PathKey]struct{}, len(candidateSolutions)*2)
					}
				}
				if isVisited(nextVisited, sol.refStr, sol.parsed) {
					continue
				}
				addVisited(nextVisited, sol.refStr, sol.parsed)
				prevMax := -1
				if v, ok := expandedMaxIdx[sol.refStr]; ok {
					prevMax = v
				}
				if maxPos > prevMax {
					expandedMaxIdx[sol.refStr] = maxPos
				}
				rawRefs := sol.parsed.ResolvedProjectReferencePaths()
				for j := 0; j <= maxPos; j++ {
					refPath := rawRefs[j]
					refStr := refPath.AsString()
					if _, dup := nextGroupSeen[refStr]; dup {
						continue
					}
					if _, parsed := preParsed[refStr]; parsed {
						nextGroupSeen[refStr] = struct{}{}
						nextGroupRefs = append(nextGroupRefs, refStr)
						continue
					}
					if _, seen := queuedWave[refStr]; seen {
						nextGroupSeen[refStr] = struct{}{}
						nextGroupRefs = append(nextGroupRefs, refStr)
						continue
					}
					if j <= prevMax {
						continue
					}
					if !probeFS.FileExists(refPath) {
						continue
					}
					queuedWave[refStr] = struct{}{}
					waveBatch = append(waveBatch, serviceParseTask{path: refStr, speculative: true})
					nextGroupSeen[refStr] = struct{}{}
					nextGroupRefs = append(nextGroupRefs, refStr)
				}
			}
			if len(nextGroupRefs) > 0 {
				nextFrontier = append(nextFrontier, refExpansionGroup{
					targets: unresolved,
					refs:    nextGroupRefs,
					visited: nextVisited,
				})
			}
		}
		if len(waveBatch) > 0 {
			parseBatch(waveBatch)
		}
		frontier = nextFrontier
	}
	return preParsed
}

// filterUnresolvedTargets removes targets owned by any config in directOwners
// while preserving original target order. For each owner it iterates whichever
// of owner.FilePaths() or the remaining unresolved key set is smaller, avoiding
// O(targets * directOwners) scans on wide solutions as well as scanning huge
// owner file sets when few targets remain.
func filterUnresolvedTargets(
	groupTargets []int,
	serviceTargets []serviceTargetEntry,
	directOwners []*tsoptions.ParsedCommandLine,
) []int {
	if len(directOwners) == 0 || len(groupTargets) == 0 {
		return groupTargets
	}
	unresolvedKeys := make(map[tspath.PathKey]struct{}, len(groupTargets))
	for _, targetIdx := range groupTargets {
		unresolvedKeys[serviceTargets[targetIdx].fileKey] = struct{}{}
	}
	for _, owner := range directOwners {
		if len(unresolvedKeys) == 0 {
			break
		}
		ownerFiles := owner.FilePaths()
		if ownerFiles == nil || ownerFiles.Len() == 0 {
			continue
		}
		if ownerFiles.Len() <= len(unresolvedKeys) {
			for fileKey := range ownerFiles.Keys() {
				delete(unresolvedKeys, fileKey)
			}
		} else {
			for fileKey := range unresolvedKeys {
				if ownerFiles.Has(fileKey) {
					delete(unresolvedKeys, fileKey)
				}
			}
		}
	}
	if len(unresolvedKeys) == 0 {
		return nil
	}
	unresolved := make([]int, 0, len(unresolvedKeys))
	for _, targetIdx := range groupTargets {
		if _, ok := unresolvedKeys[serviceTargets[targetIdx].fileKey]; ok {
			unresolved = append(unresolved, targetIdx)
		}
	}
	return unresolved
}

// maxPredictedRefPosition estimates the furthest reference index in rawRefs
// that any target in targetIndexes may need to scan. Building a map from each
// reference's directory to its last index and walking each distinct target
// directory upward runs in O(refs + distinctTargetDirs * depth) without
// O(targets * refs) path-component splitting. When any target sits outside
// every referenced package directory, speculative scanning is bounded by the
// number of distinct targets (the upper bound on distinct owning projects)
// rather than blindly parsing the entire solution.
func maxPredictedRefPosition(
	rawRefs []tspath.RootedFilePath,
	serviceTargets []serviceTargetEntry,
	targetIndexes []int,
	cs tspath.CaseSensitivity,
) int {
	if len(rawRefs) == 0 || len(targetIndexes) <= 1 {
		return -1
	}
	lastRefIdx := len(rawRefs) - 1
	refDirLastPos := make(map[tspath.PathKey]int, len(rawRefs))
	for pos, ref := range rawRefs {
		dir := tspath.GetDirectoryPath(ref.AsString())
		refDirLastPos[hostfs.PathKey(dir, "", cs)] = pos
	}

	seenFiles := make(map[tspath.PathKey]struct{}, len(targetIndexes))
	checkedDirs := make(map[string]struct{})
	matchedMaxPos := -1
	hasUnmatched := false
	for _, targetIdx := range targetIndexes {
		entry := &serviceTargets[targetIdx]
		if _, dup := seenFiles[entry.fileKey]; dup {
			continue
		}
		seenFiles[entry.fileKey] = struct{}{}

		targetDir := tspath.GetDirectoryPath(entry.normPath)
		if _, seen := checkedDirs[targetDir]; seen {
			continue
		}
		checkedDirs[targetDir] = struct{}{}

		bestPos := -1
		for cur := targetDir; ; {
			if pos, ok := refDirLastPos[hostfs.PathKey(cur, "", cs)]; ok {
				bestPos = pos
				break
			}
			parent := tspath.GetDirectoryPath(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
		if bestPos < 0 {
			hasUnmatched = true
			continue
		}
		if bestPos > matchedMaxPos {
			matchedMaxPos = bestPos
		}
	}
	if len(seenFiles) <= 1 {
		return -1
	}
	if hasUnmatched {
		unmatchedMax := len(seenFiles) - 1
		return min(lastRefIdx, max(matchedMaxPos, unmatchedMax))
	}
	return matchedMaxPos
}

type nestedRefDirMatch struct {
	solIdx int
	pos    int
}

type nestedRefDirGroup struct {
	matches []nestedRefDirMatch
	count   int
}

// predictNestedSolutionMaxPositions matches each distinct unresolved target to
// the nested solution(s) owning its nearest ancestor reference directory and
// returns the furthest reference index to pre-parse for each solution.
// Solutions matched by fewer than two distinct targets return -1 so
// single-target nested lookups stay lazy and preserve early-match read counts.
func predictNestedSolutionMaxPositions(
	nestedSolutions []*tsoptions.ParsedCommandLine,
	serviceTargets []serviceTargetEntry,
	targetIndexes []int,
	cs tspath.CaseSensitivity,
) []int {
	maxPos := make([]int, len(nestedSolutions))
	for i := range maxPos {
		maxPos[i] = -1
	}
	if len(nestedSolutions) == 0 || len(targetIndexes) <= 1 {
		return maxPos
	}

	refDirIndex := make(map[tspath.PathKey]int)
	var refDirGroups []nestedRefDirGroup
	for solIdx, sol := range nestedSolutions {
		for pos, ref := range sol.ResolvedProjectReferencePaths() {
			dirKey := hostfs.PathKey(tspath.GetDirectoryPath(ref.AsString()), "", cs)
			idx, ok := refDirIndex[dirKey]
			if !ok {
				idx = len(refDirGroups)
				refDirIndex[dirKey] = idx
				refDirGroups = append(refDirGroups, nestedRefDirGroup{})
			}
			entries := refDirGroups[idx].matches
			if n := len(entries); n > 0 && entries[n-1].solIdx == solIdx {
				entries[n-1].pos = pos
			} else {
				refDirGroups[idx].matches = append(entries, nestedRefDirMatch{
					solIdx: solIdx,
					pos:    pos,
				})
			}
		}
	}
	if len(refDirGroups) == 0 {
		return maxPos
	}

	// Count distinct target files per matched reference directory (capped at 2,
	// since we only need to distinguish 0, 1, and >=2 targets per solution) so
	// each matched reference directory walks its solution list once instead of
	// once per file.
	dirToGroup := make(map[string]int)
	var matchedGroups []int
	seenFiles := make(map[tspath.PathKey]struct{}, len(targetIndexes))
	for _, targetIdx := range targetIndexes {
		entry := &serviceTargets[targetIdx]
		if _, dup := seenFiles[entry.fileKey]; dup {
			continue
		}
		seenFiles[entry.fileKey] = struct{}{}

		targetDir := tspath.GetDirectoryPath(entry.normPath)
		groupIdx, cached := dirToGroup[targetDir]
		if !cached {
			groupIdx = -1
			for cur := targetDir; ; {
				if idx, ok := refDirIndex[hostfs.PathKey(cur, "", cs)]; ok {
					groupIdx = idx
					break
				}
				parent := tspath.GetDirectoryPath(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
			dirToGroup[targetDir] = groupIdx
		}
		if groupIdx < 0 {
			continue
		}
		group := &refDirGroups[groupIdx]
		if group.count == 0 {
			matchedGroups = append(matchedGroups, groupIdx)
		}
		if group.count < 2 {
			group.count++
		}
	}
	if len(matchedGroups) == 0 {
		return maxPos
	}

	matchCount := make([]int, len(nestedSolutions))
	for _, groupIdx := range matchedGroups {
		group := &refDirGroups[groupIdx]
		for _, m := range group.matches {
			matchCount[m.solIdx] += group.count
			if m.pos > maxPos[m.solIdx] {
				maxPos[m.solIdx] = m.pos
			}
		}
	}

	for i, count := range matchCount {
		if count <= 1 {
			maxPos[i] = -1
		}
	}
	return maxPos
}
