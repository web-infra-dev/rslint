package config

import (
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config/gitignore"
	"github.com/web-infra-dev/rslint/internal/config/internal/globmatch"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type gitCompiledFileRule struct {
	glob            globmatch.Compiled
	negated         bool
	caseInsensitive bool
	basenameOnly    bool
}

type gitPolicySource struct {
	patterns      []IgnorePattern
	negationReach negReach
	fileRules     []gitCompiledFileRule
}

type gitDirectoryPlan struct {
	outsideRepo     bool
	fallback        bool
	ancestorIgnored bool
	root            string
	fileRuleGroups  [][]gitCompiledFileRule
}

// GitPolicy is the immutable Git observation and matcher generation shared by
// discovery, target selection and effective configuration. It owns no VFS or
// config owner: all paths are physical and all observations precede matching.
type GitPolicy struct {
	useCaseSensitive bool
	roots            map[tspath.PathKey]string
	sources          map[tspath.PathKey]gitPolicySource
	covered          map[tspath.PathKey]struct{}
	blockedEntries   map[tspath.PathKey]struct{}
	dirPlans         sync.Map
}

func NewGitPolicy(snapshot gitignore.Snapshot) *GitPolicy {
	policy := &GitPolicy{
		useCaseSensitive: snapshot.UseCaseSensitive,
		roots:            make(map[tspath.PathKey]string),
		sources:          make(map[tspath.PathKey]gitPolicySource),
		covered:          make(map[tspath.PathKey]struct{}),
		blockedEntries:   make(map[tspath.PathKey]struct{}),
	}
	for _, directory := range snapshot.Roots {
		policy.roots[policy.pathID(directory)] = tspath.NormalizePath(directory)
	}
	for _, source := range snapshot.Sources {
		if len(source.Patterns) == 0 {
			continue
		}
		patterns := parseCollectedGitignorePatterns(source.Patterns, !snapshot.UseCaseSensitive)
		prepareIgnorePatterns(patterns)
		policy.sources[policy.pathID(source.Directory)] = gitPolicySource{
			patterns:      patterns,
			negationReach: buildNegReach(patterns),
			fileRules:     compileGitFileRules(patterns),
		}
	}
	for _, directory := range snapshot.CoveredDirectories {
		policy.covered[policy.pathID(directory)] = struct{}{}
	}
	for _, directory := range snapshot.BlockedDirectoryEntries {
		policy.blockedEntries[policy.pathID(directory)] = struct{}{}
	}
	return policy
}

// ClearDirectoryPlans discards cached per-directory gitignore evaluation
// plans while retaining the immutable Git roots and compiled rules. Safe for
// concurrent use with matching calls.
func (policy *GitPolicy) ClearDirectoryPlans() {
	if policy == nil {
		return
	}
	policy.dirPlans.Clear()
}

// blocksDirectoryEntry retains the outer walk's admission decision even when
// another input independently establishes this directory as a Git root.
func (policy *GitPolicy) blocksDirectoryEntry(physicalDir string) bool {
	if policy == nil {
		return false
	}
	_, blocked := policy.blockedEntries[policy.pathID(physicalDir)]
	return blocked
}

// blockedDirectoryOnRoute finds the nearest raw admission restriction within
// the scan entry's initial repository, including across later nested roots.
func (policy *GitPolicy) blockedDirectoryOnRoute(physicalDir, scanRoot string) string {
	if policy == nil || len(policy.blockedEntries) == 0 {
		return ""
	}
	root, _ := policy.repository(scanRoot, true)
	if root == "" {
		return ""
	}
	rootID := policy.pathID(root)
	for current := physicalDir; current != "" && policy.pathID(current) != rootID; current = gitignore.ParentDirectory(current) {
		if policy.blocksDirectoryEntry(current) {
			return current
		}
	}
	return ""
}

func (policy *GitPolicy) pathID(path string) tspath.PathKey {
	return gitignore.DirectoryPathID(path, policy.useCaseSensitive)
}

// CoversDirectory reports a completed chain observation for this exact
// physical directory. A known root does not imply coverage of its descendants.
func (policy *GitPolicy) CoversDirectory(physicalDir string) bool {
	if policy == nil {
		return false
	}
	_, covered := policy.covered[policy.pathID(physicalDir)]
	return covered
}

// repository locates the nearest observed root without allocating per-target
// source lists. Sources are evaluated directly along the same ancestor chain.
func (policy *GitPolicy) repository(physicalPath string, directory bool) (string, string) {
	if policy == nil {
		return "", ""
	}
	start := physicalPath
	if !directory {
		start = tspath.GetDirectoryPath(start)
	}
	for current := start; current != ""; current = gitignore.ParentDirectory(current) {
		if root, exists := policy.roots[policy.pathID(current)]; exists {
			return root, start
		}
	}
	return "", ""
}

func compileGitFileRules(patterns []IgnorePattern) []gitCompiledFileRule {
	var rules []gitCompiledFileRule
	for i := len(patterns) - 1; i >= 0; i-- {
		pattern := &patterns[i]
		if pattern.GitDirectoryOnly {
			continue
		}
		if basenameGlob, ok := gitIgnoreRootBasenameGlob(pattern); ok {
			rules = append(rules, gitCompiledFileRule{
				glob:            globmatch.Compile(basenameGlob),
				negated:         pattern.Negated,
				caseInsensitive: pattern.CaseInsensitive,
				basenameOnly:    true,
			})
			continue
		}
		var glob globmatch.Compiled
		if pattern.GitContentsOnly {
			glob = pattern.matcher()
		} else {
			glob = globmatch.Compile(gitIgnoreNodeGlob(pattern))
		}
		rules = append(rules, gitCompiledFileRule{
			glob:            glob,
			negated:         pattern.Negated,
			caseInsensitive: pattern.CaseInsensitive,
			basenameOnly:    false,
		})
	}
	return rules
}

func cleanGitFileDirectoryAndBase(physicalPath string) (string, string, bool) {
	if strings.IndexByte(physicalPath, '\\') >= 0 {
		return "", "", false
	}
	lastSlash := strings.LastIndexByte(physicalPath, '/')
	if lastSlash < 0 {
		return "", "", false
	}
	baseName := physicalPath[lastSlash+1:]
	if baseName == "" || baseName == "." || baseName == ".." {
		return "", "", false
	}
	check := physicalPath
	if strings.HasPrefix(check, "//") {
		check = check[1:]
	}
	if strings.Contains(check, "//") ||
		strings.Contains(physicalPath, "/./") ||
		strings.Contains(physicalPath, "/../") ||
		strings.HasPrefix(physicalPath, "./") ||
		strings.HasPrefix(physicalPath, "../") {
		return "", "", false
	}
	directory := tspath.GetDirectoryPath(physicalPath)
	if directory == "" || directory == physicalPath {
		return "", "", false
	}
	return directory, baseName, true
}

func fastRelativeWithinRoot(physicalPath, root string, useCaseSensitive bool) (string, bool) {
	if root == "/" && strings.HasPrefix(physicalPath, "/") {
		return physicalPath[1:], true
	}
	if len(physicalPath) > len(root) && physicalPath[len(root)] == '/' && strings.HasPrefix(physicalPath, root) {
		return physicalPath[len(root)+1:], true
	}
	return RelativePathWithinConfigRoot(physicalPath, root, useCaseSensitive)
}

func (policy *GitPolicy) buildDirectoryPlan(directory string) gitDirectoryPlan {
	var root string
	for current := directory; current != ""; current = gitignore.ParentDirectory(current) {
		if r, exists := policy.roots[policy.pathID(current)]; exists {
			root = r
			break
		}
	}
	if root == "" {
		return gitDirectoryPlan{outsideRepo: true}
	}
	dirRelative, within := RelativePathWithinConfigRoot(directory, root, policy.useCaseSensitive)
	if !within {
		return gitDirectoryPlan{fallback: true}
	}
	if dirRelative == "." ||
		strings.HasPrefix(dirRelative, "./") ||
		strings.HasPrefix(dirRelative, "../") ||
		strings.Contains(dirRelative, "//") ||
		strings.Contains(dirRelative, "/./") ||
		strings.Contains(dirRelative, "/../") ||
		strings.HasSuffix(dirRelative, "/") ||
		strings.HasSuffix(dirRelative, "/.") ||
		strings.HasSuffix(dirRelative, "/..") ||
		strings.IndexByte(dirRelative, '\\') >= 0 {
		return gitDirectoryPlan{fallback: true}
	}

	dirDepth := -1
	if dirRelative != "" {
		dirDepth = strings.Count(dirRelative, "/")
	}
	fileDepth := dirDepth + 1

	type activeSource struct {
		source       gitPolicySource
		minimumDepth int
	}
	var active []activeSource
	minimumDepth := fileDepth
	rootID := policy.pathID(root)
	for current := directory; current != ""; current = gitignore.ParentDirectory(current) {
		id := policy.pathID(current)
		if source, exists := policy.sources[id]; exists {
			active = append(active, activeSource{
				source:       source,
				minimumDepth: minimumDepth,
			})
		}
		if id == rootID {
			break
		}
		minimumDepth--
	}
	if len(active) == 0 {
		return gitDirectoryPlan{root: root}
	}

	if dirDepth >= 0 {
		dirState := newGitIgnorePathState(dirRelative + "/x")
		dirState.resolveDepth(dirState.fileDepth)
		for _, item := range active {
			if item.minimumDepth > dirDepth {
				continue
			}
			dirState.minimumDepth = item.minimumDepth
			if dirState.evaluate(item.source.patterns) {
				return gitDirectoryPlan{ancestorIgnored: true}
			}
			if dirState.unresolved == 0 {
				break
			}
		}
	}

	var groups [][]gitCompiledFileRule
	for _, item := range active {
		if len(item.source.fileRules) > 0 {
			groups = append(groups, item.source.fileRules)
		}
	}
	return gitDirectoryPlan{
		root:           root,
		fileRuleGroups: groups,
	}
}

func (policy *GitPolicy) directoryPlan(directory string) *gitDirectoryPlan {
	if cached, ok := policy.dirPlans.Load(directory); ok {
		return cached.(*gitDirectoryPlan) //nolint:forcetypeassert
	}
	return policy.initDirectoryPlan(directory)
}

func (policy *GitPolicy) initDirectoryPlan(directory string) *gitDirectoryPlan {
	plan := policy.buildDirectoryPlan(directory)
	actual, _ := policy.dirPlans.LoadOrStore(directory, &plan)
	return actual.(*gitDirectoryPlan) //nolint:forcetypeassert
}

// IgnoresFile applies the frozen Git rules to a file's directory entry.
// Files with a config owner use TargetMatcher so authored negations also apply.
func (policy *GitPolicy) IgnoresFile(file PathIdentity) bool {
	return policy.ignored(GitPath(file))
}

func isCleanGitDirectory(directory string) bool {
	if directory == "" || strings.IndexByte(directory, '\\') >= 0 || strings.IndexByte(directory, '/') < 0 {
		return false
	}
	check := directory
	if strings.HasPrefix(check, "//") {
		check = check[1:]
	}
	if strings.Contains(check, "//") ||
		strings.Contains(directory, "/./") ||
		strings.Contains(directory, "/../") ||
		strings.HasPrefix(directory, "./") ||
		strings.HasPrefix(directory, "../") ||
		strings.HasSuffix(directory, "/.") ||
		strings.HasSuffix(directory, "/..") ||
		directory == "." || directory == ".." {
		return false
	}
	if len(directory) > 1 && strings.HasSuffix(directory, "/") {
		return len(directory) == tspath.GetRootLength(directory)
	}
	return true
}

func (policy *GitPolicy) directoryPlanForWalk(directory string) *gitDirectoryPlan {
	if policy == nil || !isCleanGitDirectory(directory) {
		return nil
	}
	return policy.directoryPlan(directory)
}

func (policy *GitPolicy) ignoredWithDirectoryPlan(physicalPath string, cachedDir string, cachedPlan *gitDirectoryPlan) bool {
	if policy == nil {
		return false
	}
	if cachedPlan != nil {
		var baseName string
		matched := false
		if strings.HasSuffix(cachedDir, "/") {
			if strings.HasPrefix(physicalPath, cachedDir) {
				baseName = physicalPath[len(cachedDir):]
				matched = true
			}
		} else if len(physicalPath) > len(cachedDir)+1 &&
			physicalPath[len(cachedDir)] == '/' &&
			strings.HasPrefix(physicalPath, cachedDir) {
			baseName = physicalPath[len(cachedDir)+1:]
			matched = true
		}
		if matched && baseName != "" && baseName != "." && baseName != ".." &&
			strings.IndexByte(baseName, '/') < 0 && strings.IndexByte(baseName, '\\') < 0 {
			return policy.ignoredWithPlan(physicalPath, baseName, cachedPlan)
		}
	}
	return policy.ignored(physicalPath)
}

func (policy *GitPolicy) ignored(physicalPath string) bool {
	if policy == nil {
		return false
	}
	directory, baseName, ok := cleanGitFileDirectoryAndBase(physicalPath)
	if !ok {
		return policy.ignoredUncached(physicalPath)
	}
	return policy.ignoredWithPlan(physicalPath, baseName, policy.directoryPlan(directory))
}

func (policy *GitPolicy) ignoredWithPlan(physicalPath string, baseName string, plan *gitDirectoryPlan) bool {
	if plan.fallback {
		return policy.ignoredUncached(physicalPath)
	}
	if plan.outsideRepo {
		return false
	}
	if plan.ancestorIgnored {
		return true
	}
	if len(plan.fileRuleGroups) == 0 {
		return false
	}

	var (
		lowerBase     string
		lowerBaseInit bool
		relative      string
		relativeInit  bool
		lowerRel      string
		lowerRelInit  bool
	)
	for _, rules := range plan.fileRuleGroups {
		for i := range rules {
			rule := &rules[i]
			var candidate string
			if rule.basenameOnly {
				candidate = baseName
				if rule.caseInsensitive {
					if !lowerBaseInit {
						lowerBase = strings.ToLower(baseName)
						lowerBaseInit = true
					}
					candidate = lowerBase
				}
			} else {
				if !relativeInit {
					var within bool
					relative, within = fastRelativeWithinRoot(physicalPath, plan.root, policy.useCaseSensitive)
					if !within {
						return false
					}
					relativeInit = true
				}
				candidate = relative
				if rule.caseInsensitive {
					if !lowerRelInit {
						lowerRel = strings.ToLower(relative)
						lowerRelInit = true
					}
					candidate = lowerRel
				}
			}
			if rule.glob.Match(candidate) {
				return !rule.negated
			}
		}
	}
	return false
}

func (policy *GitPolicy) ignoredUncached(physicalPath string) bool {
	root, directory := policy.repository(physicalPath, false)
	if root == "" {
		return false
	}
	relative, within := RelativePathWithinConfigRoot(physicalPath, root, policy.useCaseSensitive)
	if !within {
		return false
	}
	state := newGitIgnorePathState(relative)
	// The containing source starts at the file node. Each parent source can
	// decide one more ancestor node, while never deciding its own directory.
	state.minimumDepth = state.fileDepth
	rootID := policy.pathID(root)
	for current := directory; current != ""; current = gitignore.ParentDirectory(current) {
		id := policy.pathID(current)
		if source, exists := policy.sources[id]; exists && state.evaluate(source.patterns) {
			return true
		}
		if id == rootID {
			break
		}
		state.minimumDepth--
	}
	return false
}

func (policy *GitPolicy) directoryCoverage(physicalDir string) (covered, negationCanReach bool) {
	root, directory := policy.repository(physicalDir, true)
	if root == "" {
		return false, false
	}
	relative, within := RelativePathWithinConfigRoot(physicalDir, root, policy.useCaseSensitive)
	if !within || relative == "" {
		return false, false
	}
	minimumDepth := 1 + strings.Count(relative, "/")
	rootID := policy.pathID(root)
	for current := directory; current != ""; current = gitignore.ParentDirectory(current) {
		id := policy.pathID(current)
		source := policy.sources[id]
		negationCanReach = negationCanReach || source.negationReach.overlaps(relative)
		if !covered {
			var probe string
			for _, pattern := range source.patterns {
				if pattern.Negated || pattern.Kind != dirFileLevelCover {
					continue
				}
				if probe == "" {
					probe = relative + "/x"
				}
				if ignorePatternMatches(pattern, probe) {
					// The projection also matches a directory-only wildcard's
					// synthetic leaf. Verify actual directory nodes before treating
					// that as coverage of every file in the directory.
					state := newGitIgnorePathState(probe)
					state.minimumDepth = minimumDepth
					if state.apply(&pattern) {
						covered = true
						break
					}
				}
			}
		}
		if id == rootID {
			break
		}
		minimumDepth--
	}
	return covered, negationCanReach
}

// GitPath preserves the original directory entry name even for a leaf symlink
// whose target belongs to another repository.
func GitPath(target PathIdentity) string {
	parent := target.CanonicalParentPath
	if parent == "" {
		parent = tspath.GetDirectoryPath(target.Path)
	}
	return tspath.CombinePaths(parent, tspath.GetBaseFileName(target.Path))
}

// CollectGitPolicy is the direct-configuration entrypoint. It observes only
// supplied file chains and recursive roots; callers supply any implicit cwd
// root explicitly. Authored configuration is never modified.
func CollectGitPolicy(
	authored RslintConfig,
	configDirectory string,
	fsys vfs.FS,
	files []PathIdentity,
	directories []DirectoryIdentity,
) *GitPolicy {
	reader := gitignore.NewReader(fsys)
	for _, file := range files {
		directory := tspath.GetDirectoryPath(GitPath(file))
		reader.Observe(reader.Ancestors(directory), directory)
	}
	matcher := NewGlobalIgnoreMatcher(authored, configDirectory, fsys)
	var visit func(string, string, gitignore.Cursor, bool)
	visit = func(lexical, physical string, cursor gitignore.Cursor, pendingMarker bool) {
		useCaseSensitive := hostfs.VFSCaseSensitive(fsys)
		if IsDefaultExcludedPath(lexical, "", useCaseSensitive) || matcher.CanPruneDirectory(lexical, physical) {
			return
		}
		if fsys == nil {
			if pendingMarker {
				cursor = reader.ResolveMarker(cursor, physical)
			}
			reader.Observe(cursor, physical)
			return
		}
		entries := hostfs.VFSGetAccessibleEntriesWithCompleteness(fsys, physical)
		if pendingMarker {
			cursor = reader.ResolveMarkerWithEntries(cursor, physical, entries)
		}
		cursor = reader.ObserveWithEntries(cursor, physical, entries)
		for _, name := range entries.Directories {
			if excludedGitDirectory(name, useCaseSensitive) {
				continue
			}
			childLexical := tspath.CombinePaths(lexical, name)
			if entries.Symlinks != nil {
				if _, symlink := entries.Symlinks[name]; symlink {
					continue
				}
			} else {
				if resolved := hostfs.VFSRealpath(fsys, tspath.CombinePaths(physical, name)); resolved != "" &&
					!PathsEqual(resolved, tspath.CombinePaths(physical, name), useCaseSensitive) {
					continue
				}
			}
			childPhysical := tspath.CombinePaths(physical, name)
			if cursor.SourceReachable() {
				childCursor, entryBlocked := reader.EnterWithoutMarker(cursor, childPhysical)
				if entryBlocked && !matcher.MayReopenGitDescendants(childLexical, childPhysical) {
					reader.Observe(childCursor.BlockSourceTraversal(), childPhysical)
					continue
				}
				visit(childLexical, childPhysical, childCursor, true)
			} else {
				childCursor, entryBlocked := reader.Enter(cursor, childPhysical)
				if (entryBlocked || !childCursor.SourceReachable()) && !matcher.MayReopenGitDescendants(childLexical, childPhysical) {
					reader.Observe(childCursor.BlockSourceTraversal(), childPhysical)
					continue
				}
				visit(childLexical, childPhysical, childCursor, false)
			}
		}
	}
	for _, directory := range directories {
		physical := directory.CanonicalPath
		if physical == "" {
			physical = directory.LexicalPath
		}
		cursor := reader.Ancestors(physical)
		if !cursor.SourceReachable() && !matcher.MayReopenGitDescendants(directory.LexicalPath, physical) {
			reader.Observe(cursor, physical)
			continue
		}
		visit(directory.LexicalPath, physical, cursor, false)
	}
	return NewGitPolicy(reader.Snapshot())
}

func excludedGitDirectory(name string, useCaseSensitive bool) bool {
	for _, excluded := range utils.DefaultExcludeDirNames {
		if name == excluded || (!useCaseSensitive && strings.EqualFold(name, excluded)) {
			return true
		}
	}
	return false
}

func parseCollectedGitignorePatterns(collected []gitignore.Pattern, caseInsensitive bool) []IgnorePattern {
	patterns := make([]IgnorePattern, 0, len(collected))
	parse := func(raw string) IgnorePattern {
		pattern := ParseIgnorePattern(raw)
		pattern.CaseInsensitive = caseInsensitive
		return pattern
	}
	for _, source := range collected {
		body := source.Glob
		if source.Negated {
			body = strings.TrimPrefix(body, "!")
		}
		nodeGlob := normalizePattern(source.NodeGlob)
		if body == "" || nodeGlob == "" {
			continue
		}

		// Every Git rule can match a directory node, including a rule without a
		// trailing slash (for example "build"). Keep a subtree projection for
		// sound walk pruning. The original node matcher remains a prefix of that
		// projection and GitNodeGlobEnd records its boundary.
		projection := body
		if strings.HasSuffix(projection, "/**") && !strings.HasSuffix(projection, "/**/*") {
			projection += "/*"
		} else if !strings.HasSuffix(projection, "/**/*") {
			projection += "/**/*"
		}
		if source.Negated {
			projection = "!" + projection
		}
		pattern := parse(projection)
		pattern.GitPattern = true
		pattern.GitDirectoryOnly = source.DirectoryOnly
		pattern.GitContentsOnly = source.ContentsOnly
		if caseInsensitive {
			// Git patterns are immutable after parsing. Fold them once here;
			// the per-file matcher then only needs to fold the target path once,
			// rather than allocating lower-case copies for every pattern/node.
			pattern.Glob = strings.ToLower(pattern.Glob)
			nodeGlob = strings.ToLower(nodeGlob)
		}
		if !strings.HasPrefix(pattern.Glob, nodeGlob) {
			// Collected patterns always satisfy this compact-representation
			// invariant. Reject an inconsistent manually constructed value
			// instead of slicing an unrelated projection at match time.
			continue
		}
		pattern.GitNodeGlobEnd = len(nodeGlob)
		patterns = append(patterns, pattern)
	}
	return patterns
}
