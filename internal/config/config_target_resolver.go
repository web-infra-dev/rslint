package config

import (
	"errors"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type targetResolverOptions struct {
	globalOnly bool
	reusable   bool
}

// configTargetResolver matches one immutable flat-config array while retaining
// the authored base of every composed entry. Most entries share the owning
// config directory; API overrideConfig entries may instead use invocation cwd.
// Each distinct base resolves the target identity once per decision, so target
// selection and effective config merging cannot drift onto different spaces.
type configTargetResolver struct {
	config             RslintConfig
	fs                 vfs.FS
	useCaseSensitive   bool
	bases              []configTargetBase
	entries            []configTargetEntry
	globalEntryIndexes []int
	gitPolicy          *GitPolicy
	directoryBlocks    publishOnceCache[configTargetIdentity, bool]
}

type configTargetBase struct {
	directory              string
	physicalDirectory      string
	physicalAliasAncestors []string
}

type configTargetEntry struct {
	baseIndex            int32
	configArrayBaseIndex int32
	selectors            *compiledEntrySelectors
	fileIgnores          *fileIgnoreMatcher
	ignorePatternGroups  []ignorePatternCoordinateGroup
}

// ignorePatternCoordinateGroup is one contiguous ignore-pattern segment whose
// decisions use the same target coordinate and matching semantics. The
// grouping is frozen with the resolver so both file matching and directory
// pruning project their path once per authored root instead of once per
// pattern.
type ignorePatternCoordinateGroup struct {
	patterns      []IgnorePattern
	negationReach negReach
}

type configTargetMatch struct {
	path      string
	directory string
	matcher   fileMatchPath
}

func (resolver *configTargetResolver) entryAppliesTo(
	entry configTargetEntry,
	matches []configTargetMatch,
	directory bool,
) bool {
	match := &matches[entry.baseIndex]
	configArrayMatch := &matches[entry.configArrayBaseIndex]
	return resolver.entryMatchesScope(match, configArrayMatch, directory)
}

func (resolver *configTargetResolver) entryMatchesScope(
	match *configTargetMatch,
	configArrayMatch *configTargetMatch,
	directory bool,
) bool {
	withinBase, atBase := resolver.configTargetMatchWithinBase(match)
	if !withinBase || (directory && atBase) {
		return false
	}
	if directory {
		_, atConfigArrayBase := resolver.configTargetMatchWithinBase(configArrayMatch)
		if atConfigArrayBase {
			return false
		}
	}
	return true
}

// entryDirectoryCandidateDepthFloor locates the ConfigArray root in the exact
// path spelling received by the existing ignore matcher. Subtracting the
// directory's depth below that root from the matcher path's depth gives the
// root's depth in the entry's path space. This remains valid across aliases and
// filesystem-free case variants without replacing the original matcher.
func (resolver *configTargetResolver) entryDirectoryCandidateDepthFloor(
	matcherPath string,
	entryMatch *configTargetMatch,
	configArrayMatch *configTargetMatch,
) int {
	entryRelative, withinEntry := RelativePathWithinConfigRoot(
		entryMatch.path,
		entryMatch.directory,
		resolver.scopeUseCaseSensitive(entryMatch.directory),
	)
	configArrayRelative, withinConfigArray := RelativePathWithinConfigRoot(
		configArrayMatch.path,
		configArrayMatch.directory,
		resolver.scopeUseCaseSensitive(configArrayMatch.directory),
	)
	if !withinEntry || !withinConfigArray {
		return 0
	}
	configArrayDepth := relativePathDepth(configArrayRelative)
	if relativePathDepth(entryRelative) <= configArrayDepth {
		return 0
	}
	matcherDepth := relativePathDepth(matcherPath)
	if matcherDepth <= configArrayDepth {
		return 0
	}
	return matcherDepth - configArrayDepth
}

func relativePathDepth(path string) int {
	if path == "" {
		return 0
	}
	return 1 + strings.Count(path, "/")
}

type scopedDirectoryRelation uint8

const (
	scopedDirectoryOutside scopedDirectoryRelation = iota
	// The current directory is outside the entry, but a descendant may enter
	// its base. Pruning must therefore account for scoped negations below it.
	scopedDirectoryDescendantsOnly
	scopedDirectoryInside
)

func (resolver *configTargetResolver) entryDirectoryRelation(
	entry configTargetEntry,
	matches []configTargetMatch,
	target configTargetIdentity,
) scopedDirectoryRelation {
	match := &matches[entry.baseIndex]
	withinBase, atBase := resolver.configTargetMatchWithinBase(match)
	if withinBase {
		if atBase {
			return scopedDirectoryDescendantsOnly
		}
		configArrayMatch := &matches[entry.configArrayBaseIndex]
		withinConfigArray, atConfigArrayBase := resolver.configTargetMatchWithinBase(configArrayMatch)
		if atConfigArrayBase || (!withinConfigArray && resolver.targetContainsBase(
			configArrayMatch,
			entry.configArrayBaseIndex,
			target,
		)) {
			return scopedDirectoryDescendantsOnly
		}
		return scopedDirectoryInside
	}
	if resolver.targetContainsBase(match, entry.baseIndex, target) {
		return scopedDirectoryDescendantsOnly
	}
	return scopedDirectoryOutside
}

func (resolver *configTargetResolver) targetContainsBase(
	match *configTargetMatch,
	baseIndex int32,
	target configTargetIdentity,
) bool {
	if _, containsBase := RelativePathWithinConfigRoot(
		match.directory,
		match.path,
		resolver.scopeUseCaseSensitive(match.directory),
	); containsBase {
		return true
	}
	if target.canonicalMatchPath != "" {
		physicalBase := resolver.bases[baseIndex].physicalDirectory
		if _, containsPhysicalBase := RelativePathWithinConfigRoot(
			physicalBase,
			target.canonicalMatchPath,
			true,
		); containsPhysicalBase {
			return true
		}
	}
	return false
}

// configTargetIdentity keeps authored matching identity separate from the
// physical directory entry used by Git policy.
type configTargetIdentity struct {
	path               string
	canonicalMatchPath string
	gitPath            string
}

type configTargetDecision struct {
	key             configMatchKey
	matched         bool
	selected        bool
	globallyIgnored bool
}

func newConfigTargetResolver(config RslintConfig, defaultDirectory string, fsys vfs.FS) *configTargetResolver {
	return newConfigTargetResolverWithOptions(config, defaultDirectory, fsys, nil, nil, targetResolverOptions{reusable: true})
}

func newOneShotConfigTargetResolver(config RslintConfig, defaultDirectory string, fsys vfs.FS) *configTargetResolver {
	return newConfigTargetResolverWithOptions(config, defaultDirectory, fsys, nil, nil, targetResolverOptions{})
}

func newGlobalIgnoreTargetResolver(
	config RslintConfig,
	defaultDirectory string,
	fsys vfs.FS,
	frozenBases map[string]configTargetBase,
) *configTargetResolver {
	return newConfigTargetResolverWithOptions(config, defaultDirectory, fsys, frozenBases, nil, targetResolverOptions{globalOnly: true, reusable: true})
}

func newOneShotGlobalIgnoreTargetResolver(
	config RslintConfig,
	defaultDirectory string,
) *configTargetResolver {
	return newConfigTargetResolverWithOptions(config, defaultDirectory, nil, nil, nil, targetResolverOptions{globalOnly: true})
}

func validateConfigPathSpaces(config RslintConfig, configDirectory string, pathSpaces *PathSpaceSnapshot) error {
	if pathSpaces == nil {
		return errors.New("path-space snapshot is required")
	}
	if _, err := pathSpaces.requireBase(configDirectory); err != nil {
		return err
	}
	for _, entry := range config {
		origin := configEntryPathOrigin(entry, configDirectory)
		if _, err := pathSpaces.requireBase(origin.directory); err != nil {
			return err
		}
		if origin.basePathScoped {
			if _, err := pathSpaces.requireBase(origin.configArrayBase); err != nil {
				return err
			}
		}
	}
	return nil
}

func newConfigTargetResolverWithBases(
	config RslintConfig,
	defaultDirectory string,
	fsys vfs.FS,
	frozenBases map[string]configTargetBase,
	gitPolicy *GitPolicy,
) *configTargetResolver {
	return newConfigTargetResolverWithOptions(config, defaultDirectory, fsys, frozenBases, gitPolicy, targetResolverOptions{reusable: true})
}

func newConfigTargetResolverWithOptions(
	config RslintConfig,
	defaultDirectory string,
	fsys vfs.FS,
	frozenBases map[string]configTargetBase,
	gitPolicy *GitPolicy,
	options targetResolverOptions,
) *configTargetResolver {
	resolver := &configTargetResolver{
		config:           config,
		gitPolicy:        gitPolicy,
		fs:               fsys,
		useCaseSensitive: hostfs.VFSCaseSensitive(fsys),
		entries:          make([]configTargetEntry, len(config)),
	}
	baseIndexByDirectory := make(map[string]int32)
	addBase := func(directory string) int32 {
		directory = normalizeAuthoredBase(directory)
		baseID := authoredBaseID(directory)
		if baseIndex, exists := baseIndexByDirectory[baseID]; exists {
			return baseIndex
		}
		frozenBase, frozen := frozenBases[baseID]
		if !frozen {
			frozenBase = freezeConfigTargetBase(directory, fsys)
		}
		baseIndex := int32(len(resolver.bases))
		baseIndexByDirectory[baseID] = baseIndex
		resolver.bases = append(resolver.bases, frozenBase)
		return baseIndex
	}
	var compiled []compiledEntrySelectors
	var fileIgnores []fileIgnoreMatcher
	if !options.globalOnly {
		selectorEntryCount := 0
		fileIgnoreEntryCount := 0
		for _, entry := range config {
			if isGlobalIgnoreEntry(entry) {
				continue
			}
			if options.reusable && hasFileSelectors(entry) {
				selectorEntryCount++
			}
			if len(entry.Ignores) > 0 {
				fileIgnoreEntryCount++
			}
		}
		if selectorEntryCount > 0 {
			compiled = make([]compiledEntrySelectors, selectorEntryCount)
		}
		if fileIgnoreEntryCount > 0 {
			fileIgnores = make([]fileIgnoreMatcher, fileIgnoreEntryCount)
		}
	}
	nextSelectorSlot := 0
	nextFileIgnoreSlot := 0
	for index, entry := range config {
		origin := configEntryPathOrigin(entry, defaultDirectory)
		baseIndex := addBase(origin.directory)
		configArrayBaseIndex := int32(-1)
		if origin.basePathScoped {
			configArrayBaseIndex = addBase(origin.configArrayBase)
		}
		resolver.entries[index] = configTargetEntry{
			baseIndex:            baseIndex,
			configArrayBaseIndex: configArrayBaseIndex,
		}
		if isGlobalIgnoreEntry(entry) {
			patterns := configEntryIgnorePatterns(entry)
			if options.reusable {
				prepareIgnorePatterns(patterns)
			}
			resolver.entries[index].ignorePatternGroups = buildIgnorePatternCoordinateGroups(patterns)
			resolver.globalEntryIndexes = append(resolver.globalEntryIndexes, index)
		} else if !options.globalOnly {
			if compiled != nil && hasFileSelectors(entry) {
				slot := nextSelectorSlot
				nextSelectorSlot++
				compiled[slot] = compileEntrySelectors(entry)
				resolver.entries[index].selectors = &compiled[slot]
			}
			if len(entry.Ignores) > 0 {
				slot := nextFileIgnoreSlot
				nextFileIgnoreSlot++
				if options.reusable {
					fileIgnores[slot] = newReusableFileIgnoreMatcher(entry.Ignores)
				} else {
					fileIgnores[slot] = newOneShotFileIgnoreMatcher(configEntryIgnorePatterns(entry))
				}
				resolver.entries[index].fileIgnores = &fileIgnores[slot]
			}
		}
	}
	return resolver
}

func freezeConfigTargetBase(directory string, fsys vfs.FS) configTargetBase {
	directory = normalizeAuthoredBase(directory)
	physicalDirectory := directory
	if realPath := hostfs.VFSRealpath(fsys, directory); realPath != "" {
		physicalDirectory = tspath.NormalizePath(realPath)
	}
	return configTargetBase{
		directory:              directory,
		physicalDirectory:      physicalDirectory,
		physicalAliasAncestors: verifiedConfigAliasAncestors(directory, physicalDirectory, fsys),
	}
}

func configEntryIgnorePatterns(entry ConfigEntry) []IgnorePattern {
	return ParseIgnorePatterns(entry.Ignores)
}

func buildIgnorePatternCoordinateGroups(patterns []IgnorePattern) []ignorePatternCoordinateGroup {
	var groups []ignorePatternCoordinateGroup
	for start := 0; start < len(patterns); {
		end := start + 1
		for end < len(patterns) && patternsShareTargetCoordinate(patterns[start], patterns[end]) {
			end++
		}
		groupPatterns := patterns[start:end]
		groups = append(groups, ignorePatternCoordinateGroup{
			patterns:      groupPatterns,
			negationReach: buildNegReach(groupPatterns),
		})
		start = end
	}
	return groups
}

func patternsShareTargetCoordinate(left IgnorePattern, right IgnorePattern) bool {
	if left.GitPattern != right.GitPattern || left.CaseInsensitive != right.CaseInsensitive {
		return false
	}
	return true
}

func (resolver *configTargetResolver) resolve(path string, canonicalPath string) configTargetDecision {
	return resolver.resolveTarget(PathIdentity{
		Path:          path,
		CanonicalPath: canonicalPath,
	})
}

func (resolver *configTargetResolver) resolveTarget(
	discovered PathIdentity,
) configTargetDecision {
	return resolver.resolveTargetWithGitEntryBlock(discovered, false)
}

type directoryMatchCache struct {
	gitDir      string
	gitPlan     *gitDirectoryPlan
	hasDirBlock bool
	dirBlockKey configTargetIdentity
	dirBlocked  bool
}

func (resolver *configTargetResolver) resolveTargetWithGitEntryBlock(discovered PathIdentity, gitEntryBlocked bool) configTargetDecision {
	return resolver.resolveTargetWithCache(discovered, gitEntryBlocked, nil)
}

func (resolver *configTargetResolver) resolveTargetWithCache(
	discovered PathIdentity,
	gitEntryBlocked bool,
	dirCache *directoryMatchCache,
) configTargetDecision {
	var matchBuf [4]configTargetMatch
	target, matches := resolver.resolvePathSpacesWithCanonicalParentInto(
		discovered.Path,
		discovered.CanonicalPath,
		discovered.CanonicalParentPath,
		false,
		matchBuf[:0],
	)

	decision := configTargetDecision{selected: isDefaultLintFile(target.path)}
	decision.globallyIgnored = resolver.globallyIgnoresWithCache(target, matches, gitEntryBlocked, dirCache)
	if decision.globallyIgnored {
		return decision
	}

	var tail []byte
	if tailEntryCount := len(resolver.config) - 64; tailEntryCount > 0 {
		tail = make([]byte, (tailEntryCount+7)/8)
	}
	for index, entry := range resolver.config {
		if isGlobalIgnoreEntry(entry) {
			continue
		}
		prepared := resolver.entries[index]
		match := &matches[prepared.baseIndex]
		if prepared.configArrayBaseIndex >= 0 && !resolver.entryAppliesTo(prepared, matches, false) {
			continue
		}
		hasSelectors := hasFileSelectors(entry)
		if hasSelectors {
			var selectorMatched bool
			if prepared.selectors != nil {
				selectorMatched = prepared.selectors.matches(&match.matcher)
			} else {
				selectorMatched = match.matcher.matchesConfigEntry(entry)
			}
			if !selectorMatched {
				continue
			}
		}
		if prepared.fileIgnores != nil && prepared.fileIgnores.isIgnored(&match.matcher) {
			continue
		}

		decision.matched = true
		if hasSelectors {
			decision.selected = true
		}
		decision.key.add(index, tail)
	}
	if tail != nil {
		decision.key.tail = string(tail)
	}
	return decision
}

func (resolver *configTargetResolver) resolvePathSpacesInto(
	path string,
	canonicalPath string,
	directory bool,
	buf []configTargetMatch,
) (configTargetIdentity, []configTargetMatch) {
	return resolver.resolvePathSpacesWithCanonicalParentInto(
		path,
		canonicalPath,
		"",
		directory,
		buf,
	)
}

func (resolver *configTargetResolver) resolvePathSpacesWithCanonicalParentInto(
	path string,
	canonicalPath string,
	canonicalParentPath string,
	directory bool,
	buf []configTargetMatch,
) (configTargetIdentity, []configTargetMatch) {
	path = tspath.NormalizePath(path)
	if canonicalPath != "" {
		canonicalPath = tspath.NormalizePath(canonicalPath)
	} else if resolver.fs != nil && resolver.needsCanonicalPath(path) {
		if realPath := hostfs.VFSRealpath(resolver.fs, path); realPath != "" {
			canonicalPath = tspath.NormalizePath(realPath)
		}
	}
	if canonicalParentPath != "" {
		canonicalParentPath = tspath.NormalizePath(canonicalParentPath)
	}
	var matches []configTargetMatch
	if len(resolver.bases) <= cap(buf) {
		matches = buf[:len(resolver.bases)]
	} else {
		matches = make([]configTargetMatch, len(resolver.bases))
	}
	for index, base := range resolver.bases {
		matchPath, matchDirectory := resolveConfigPathSpaceWithCanonicalParent(
			path,
			canonicalPath,
			canonicalParentPath,
			base.directory,
			base.physicalDirectory,
			base.physicalAliasAncestors,
			resolver.fs,
			!directory,
		)
		matches[index] = configTargetMatch{
			path:      matchPath,
			directory: matchDirectory,
			matcher:   newFileMatchPath(matchPath, matchDirectory),
		}
	}
	canonicalMatchPath := canonicalPath
	if canonicalMatchPath == "" && resolver.fs == nil {
		// Filesystem-free compatibility callers cannot distinguish a canonical
		// spelling from an ordinary lexical one. After lexical scope selection
		// has failed, allow the supplied path itself to represent a physical
		// spelling. Filesystem-aware paths still protect leaf symlinks below.
		canonicalMatchPath = path
	}
	if !directory && canonicalMatchPath != "" {
		identityAlreadyExact := canonicalMatchPath == path &&
			(canonicalParentPath == "" || canonicalParentPath == tspath.GetDirectoryPath(path))
		if !identityAlreadyExact && hasDistinctFileIdentityWithCanonicalParent(
			path,
			canonicalMatchPath,
			canonicalParentPath,
			resolver.fs,
		) {
			canonicalMatchPath = ""
		}
	}
	gitPath := canonicalPath
	if !directory {
		gitPath = GitPath(PathIdentity{Path: path, CanonicalParentPath: canonicalParentPath})
	} else if gitPath == "" {
		gitPath = path
	}
	target := configTargetIdentity{
		gitPath:            gitPath,
		path:               path,
		canonicalMatchPath: canonicalMatchPath,
	}
	return target, matches
}

func (resolver *configTargetResolver) configTargetMatchWithinBase(
	match *configTargetMatch,
) (within bool, atBase bool) {
	relative, within := RelativePathWithinConfigRoot(
		match.path,
		match.directory,
		resolver.scopeUseCaseSensitive(match.directory),
	)
	return within, within && relative == ""
}

func (resolver *configTargetResolver) scopeUseCaseSensitive(directory string) bool {
	if resolver.filesystemFreeCaseInsensitivePath(directory) {
		// Filesystem-free compatibility APIs still accept Windows drive and UNC
		// paths on every host. Their lexical containment is case-insensitive.
		return false
	}
	return resolver.useCaseSensitive
}

func (resolver *configTargetResolver) filesystemFreeCaseInsensitivePath(directory string) bool {
	return resolver.fs == nil && (strings.HasPrefix(directory, "//") ||
		(len(directory) >= 2 && directory[1] == ':'))
}

// needsCanonicalPath reports whether lexical containment can resolve every
// authored base. Git matching always uses the input's frozen parent identity.
func (resolver *configTargetResolver) needsCanonicalPath(path string) bool {
	for _, base := range resolver.bases {
		if isPathWithinNormalizedRoot(path, base.directory) {
			continue
		}
		if !isPathWithinNormalizedRoot(path, base.physicalDirectory) {
			return true
		}
	}

	return false
}

func (resolver *configTargetResolver) globallyIgnores(
	target configTargetIdentity,
	matches []configTargetMatch,
	gitEntryBlocked bool,
) bool {
	return resolver.globallyIgnoresWithCache(target, matches, gitEntryBlocked, nil)
}

func (resolver *configTargetResolver) globallyIgnoresWithCache(
	target configTargetIdentity,
	matches []configTargetMatch,
	gitEntryBlocked bool,
	dirCache *directoryMatchCache,
) bool {
	var ignored bool
	if gitEntryBlocked {
		ignored = true
	} else if dirCache != nil && dirCache.gitPlan != nil {
		ignored = resolver.gitPolicy.ignoredWithDirectoryPlan(target.gitPath, dirCache.gitDir, dirCache.gitPlan)
	} else {
		ignored = resolver.gitPolicy.ignored(target.gitPath)
	}
	if len(resolver.globalEntryIndexes) == 0 {
		return ignored
	}
	if resolver.hasAbsoluteDirectoryBlockWithCache(target, matches, true, dirCache) {
		return true
	}
	for _, entryIndex := range resolver.globalEntryIndexes {
		entry := resolver.entries[entryIndex]
		match := &matches[entry.baseIndex]
		if entry.configArrayBaseIndex >= 0 && !resolver.entryAppliesTo(entry, matches, true) {
			continue
		}
		ignored = match.applyIgnorePatternGroups(
			entry.ignorePatternGroups,
			ignored,
		)
	}
	return ignored
}

func (match *configTargetMatch) applyIgnorePatternGroups(
	groups []ignorePatternCoordinateGroup,
	ignored bool,
) bool {
	for _, group := range groups {
		patterns := group.patterns
		normalizedPath, unixPath, ok := match.matcher.pathsForPatternGroup(patterns)
		if ok {
			ignored = applyIgnorePatternGroup(patterns, normalizedPath, unixPath, ignored)
		}
	}
	return ignored
}

func (resolver *configTargetResolver) blocksDirectory(path string, canonicalPath string) bool {
	if len(resolver.globalEntryIndexes) == 0 {
		return false
	}
	var matchBuf [4]configTargetMatch
	target, matches := resolver.resolvePathSpacesInto(path, canonicalPath, true, matchBuf[:0])
	return resolver.hasAbsoluteDirectoryBlock(target, matches, false)
}

func (resolver *configTargetResolver) hasAbsoluteDirectoryBlock(
	target configTargetIdentity,
	matches []configTargetMatch,
	fileTarget bool,
) bool {
	return resolver.hasAbsoluteDirectoryBlockWithCache(target, matches, fileTarget, nil)
}

func (resolver *configTargetResolver) hasAbsoluteDirectoryBlockWithCache(
	target configTargetIdentity,
	matches []configTargetMatch,
	fileTarget bool,
	dirCache *directoryMatchCache,
) bool {
	if len(resolver.globalEntryIndexes) == 0 {
		return false
	}
	if fileTarget {
		target.path = tspath.GetDirectoryPath(target.path)
		target.gitPath = ""
		if target.canonicalMatchPath != "" {
			target.canonicalMatchPath = tspath.GetDirectoryPath(target.canonicalMatchPath)
		}
		if dirCache != nil && dirCache.hasDirBlock && dirCache.dirBlockKey == target {
			return dirCache.dirBlocked
		}
		var blocked bool
		if cached, ok := resolver.directoryBlocks.load(target); ok {
			blocked = cached
		} else {
			// Copy matches only on the cold cache-miss path so the caller's
			// stack-backed slice does not escape on every file lookup.
			matchesCopy := append([]configTargetMatch(nil), matches...)
			blocked = resolver.directoryBlocks.getOrInit(target, func() bool {
				return resolver.hasAbsoluteDirectoryBlockForDirectory(matchesCopy, true)
			})
		}
		if dirCache != nil {
			dirCache.dirBlockKey = target
			dirCache.dirBlocked = blocked
			dirCache.hasDirBlock = true
		}
		return blocked
	}
	return resolver.hasAbsoluteDirectoryBlockForDirectory(matches, false)
}

func (resolver *configTargetResolver) hasAbsoluteDirectoryBlockForDirectory(
	matches []configTargetMatch,
	fileTarget bool,
) bool {
	for _, entryIndex := range resolver.globalEntryIndexes {
		entry := resolver.entries[entryIndex]
		match := &matches[entry.baseIndex]
		directoryMatch := match
		if fileTarget {
			path := tspath.GetDirectoryPath(match.path)
			directoryMatch = &configTargetMatch{
				path:      path,
				directory: match.directory,
				matcher:   newFileMatchPath(path, match.directory),
			}
		}
		minimumDirectoryDepth := 0
		configArrayMatch := configTargetMatch{}
		if entry.configArrayBaseIndex >= 0 {
			configArrayMatch = matches[entry.configArrayBaseIndex]
			if fileTarget {
				configArrayMatch.path = tspath.GetDirectoryPath(configArrayMatch.path)
			}
			if !resolver.entryMatchesScope(directoryMatch, &configArrayMatch, true) {
				continue
			}
		}
		for _, group := range entry.ignorePatternGroups {
			relative, ok := targetPathForPatternGroup(
				directoryMatch,
				group.patterns,
			)
			if !ok {
				continue
			}
			if entry.configArrayBaseIndex >= 0 {
				minimumDirectoryDepth = resolver.entryDirectoryCandidateDepthFloor(
					relative,
					directoryMatch,
					&configArrayMatch,
				)
			}
			if isDirAbsolutelyBlockedAboveFloor(relative, group.patterns, minimumDirectoryDepth) {
				return true
			}
		}
	}
	return false
}

// canPruneDirectory proves that no global-ignore negation can select a file
// below path. Unlike the final file decision, pruning must stay conservative:
// one reachable negation in any authored path space keeps the subtree open.
func (resolver *configTargetResolver) canPruneDirectory(path string, canonicalPath string) bool {
	return resolver.canPruneDirectoryWithEntry(path, canonicalPath, false)
}

func (resolver *configTargetResolver) canPruneDirectoryWithEntry(path string, canonicalPath string, entering bool) bool {
	var matchBuf [4]configTargetMatch
	target, matches := resolver.resolvePathSpacesInto(path, canonicalPath, true, matchBuf[:0])
	fileLevelCovered, negationCanReach := resolver.gitPolicy.directoryCoverage(target.gitPath)
	if entering && resolver.gitPolicy.blocksDirectoryEntry(target.gitPath) {
		fileLevelCovered, negationCanReach = true, false
	}
	for _, entryIndex := range resolver.globalEntryIndexes {
		entry := resolver.entries[entryIndex]
		match := &matches[entry.baseIndex]
		if entry.configArrayBaseIndex >= 0 {
			relation := resolver.entryDirectoryRelation(entry, matches, target)
			if relation == scopedDirectoryOutside {
				continue
			}
			if relation == scopedDirectoryDescendantsOnly {
				for _, group := range entry.ignorePatternGroups {
					if len(group.negationReach.prefixes) > 0 {
						negationCanReach = true
						break
					}
				}
				continue
			}
		}
		_, atBase := resolver.configTargetMatchWithinBase(match)
		for _, group := range entry.ignorePatternGroups {
			if atBase && len(group.negationReach.prefixes) > 0 {
				negationCanReach = true
			}
			relative, ok := targetPathForPatternGroup(
				match,
				group.patterns,
			)
			if !ok {
				continue
			}
			minimumDirectoryDepth := 0
			if entry.configArrayBaseIndex >= 0 {
				minimumDirectoryDepth = resolver.entryDirectoryCandidateDepthFloor(
					relative,
					match,
					&matches[entry.configArrayBaseIndex],
				)
			}
			if isDirAbsolutelyBlockedAboveFloor(relative, group.patterns, minimumDirectoryDepth) {
				return true
			}
			if !negationCanReach && group.negationReach.overlaps(relative) {
				negationCanReach = true
			}
			fileLevelCovered = fileLevelCovered || hasFileLevelCover(relative, group.patterns)
		}
	}
	return fileLevelCovered && !negationCanReach
}

func targetPathForPatternGroup(
	match *configTargetMatch,
	patterns []IgnorePattern,
) (string, bool) {
	_, relative := match.matcher.normalizedPaths()
	relative = strings.TrimSuffix(relative, "/")
	if pathEscapesCwd(relative) && hasCaseInsensitivePattern(patterns) {
		relative = normalizePathWithCaseSensitivity(match.path, match.directory, false)
		relative = strings.TrimSuffix(strings.ReplaceAll(relative, "\\", "/"), "/")
	}
	return relative, relative != "" && relative != "."
}

func (resolver *configTargetResolver) reopensDirectory(path string, canonicalPath string) bool {
	if len(resolver.globalEntryIndexes) == 0 {
		return false
	}
	var matchBuf [4]configTargetMatch
	_, matches := resolver.resolvePathSpacesInto(path, canonicalPath, true, matchBuf[:0])
	reopened := false
	for _, entryIndex := range resolver.globalEntryIndexes {
		entry := resolver.entries[entryIndex]
		match := &matches[entry.baseIndex]
		if entry.configArrayBaseIndex >= 0 && !resolver.entryAppliesTo(entry, matches, true) {
			continue
		}
		for _, group := range entry.ignorePatternGroups {
			relativePath, ok := targetPathForPatternGroup(
				match,
				group.patterns,
			)
			if !ok {
				continue
			}
			for patternIndex := range group.patterns {
				pattern := &group.patterns[patternIndex]
				matched := false
				if pattern.GitPattern {
					gitPath := relativePath
					if pattern.CaseInsensitive {
						gitPath = strings.ToLower(gitPath)
					}
					matched = gitIgnorePatternMatchesNode(pattern, gitPath)
				} else {
					matched = ignorePatternMatches(*pattern, relativePath) || ignorePatternMatches(*pattern, relativePath+"/")
				}
				if matched {
					reopened = pattern.Negated
				}
			}
		}
	}
	return reopened
}
