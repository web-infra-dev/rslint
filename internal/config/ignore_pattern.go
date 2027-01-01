package config

import (
	"math"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config/internal/globmatch"
)

// GlobalIgnoreMatcher is the config-candidate discovery view of authored
// global-ignore policy. It shares the private config-target resolver and policy
// with TargetMatcher, while exposing only the operations candidate discovery
// needs. Callers supply lexical paths plus an optional canonical fallback.
type GlobalIgnoreMatcher struct {
	resolver *configTargetResolver
}

func NewGlobalIgnoreMatcher(config RslintConfig, configDir string, fsys vfs.FS) GlobalIgnoreMatcher {
	return GlobalIgnoreMatcher{
		resolver: newGlobalIgnoreTargetResolver(config, configDir, fsys, nil),
	}
}

// NewGlobalIgnoreMatcherWithPathSpaces reuses authored bases already frozen by
// the config discovery transaction.
func NewGlobalIgnoreMatcherWithPathSpaces(config RslintConfig, configDir string, fsys vfs.FS, spaces *PathSpaceSnapshot) (GlobalIgnoreMatcher, error) {
	if err := validateConfigPathSpaces(config, configDir, spaces); err != nil {
		return GlobalIgnoreMatcher{}, err
	}
	return GlobalIgnoreMatcher{
		resolver: newGlobalIgnoreTargetResolver(config, configDir, fsys, spaces.bases),
	}, nil
}

// BlocksDirectory reports whether global ignores form an absolute traversal
// boundary at directory.
func (matcher GlobalIgnoreMatcher) BlocksDirectory(directory string, canonicalDirectory string) bool {
	return matcher.resolver != nil && matcher.resolver.blocksDirectory(directory, canonicalDirectory)
}

// CanPruneDirectory also recognizes file covers with no reachable authored
// negation. Git sources cannot override authored exclusions beneath them.
func (matcher GlobalIgnoreMatcher) CanPruneDirectory(directory string, canonicalDirectory string) bool {
	return matcher.resolver != nil && matcher.resolver.canPruneDirectory(directory, canonicalDirectory)
}

// ReopensDirectoryNode reports whether the ordered authored global-ignore
// patterns leave directory itself re-included. A pattern must match the current
// node: `!dir`, `!dir/`, and `!dir/**` reopen dir, while `!dir/**/*` and
// `!dir/file.ts` do not. Descendant patterns can still reopen a matching child.
//
// Positive authored directory blocks remain absolute under rslint's existing
// semantics and are checked by BlocksDirectory before callers consult this
// method.
func (matcher GlobalIgnoreMatcher) ReopensDirectoryNode(directory string, canonicalDirectory string) bool {
	return matcher.resolver != nil && matcher.resolver.reopensDirectory(directory, canonicalDirectory)
}

// MayReopenGitDescendants keeps source collection conservative when an
// authored file negation can make the target walker enter a Git-ignored tree.
// It does not authorize loading a hidden config module or reading hidden Git
// sources; those retain their separate directory-node and raw cursor gates.
func (matcher GlobalIgnoreMatcher) MayReopenGitDescendants(directory string, canonicalDirectory string) bool {
	if matcher.resolver == nil || len(matcher.resolver.globalEntryIndexes) == 0 || matcher.BlocksDirectory(directory, canonicalDirectory) {
		return false
	}
	resolver := matcher.resolver
	var matchBuf [4]configTargetMatch
	target, matches := resolver.resolvePathSpacesInto(directory, canonicalDirectory, true, matchBuf[:0])
	for _, index := range resolver.globalEntryIndexes {
		entry := resolver.entries[index]
		if entry.configArrayBaseIndex >= 0 {
			relation := resolver.entryDirectoryRelation(entry, matches, target)
			if relation == scopedDirectoryOutside {
				continue
			}
			if relation == scopedDirectoryDescendantsOnly {
				for _, group := range entry.ignorePatternGroups {
					if len(group.negationReach.prefixes) > 0 {
						return true
					}
				}
				continue
			}
		}
		match := &matches[entry.baseIndex]
		withinBase, atBase := resolver.configTargetMatchWithinBase(match)
		containsBase := atBase || (!withinBase && resolver.targetContainsBase(match, entry.baseIndex, target))
		for _, group := range entry.ignorePatternGroups {
			// Every negation in this base can reach one of its descendants.
			if containsBase && len(group.negationReach.prefixes) > 0 {
				return true
			}
			relative, ok := targetPathForPatternGroup(match, group.patterns)
			if ok && group.negationReach.overlaps(relative) {
				return true
			}
		}
	}
	return false
}

// IgnoresFile reports whether global ignores exclude a frozen config candidate.
func (matcher GlobalIgnoreMatcher) IgnoresFile(file PathIdentity) bool {
	if matcher.resolver == nil {
		return false
	}
	var matchBuf [4]configTargetMatch
	target, matches := matcher.resolver.resolvePathSpacesWithCanonicalParentInto(file.Path, file.CanonicalPath, file.CanonicalParentPath, false, matchBuf[:0])
	return matcher.resolver.globallyIgnores(target, matches, false)
}

// ReopensGitignoredFile applies authored global ignores to an initially blocked
// file. Keeping a directory walk open for a possible exception is not admission.
func (matcher GlobalIgnoreMatcher) ReopensGitignoredFile(file PathIdentity) bool {
	if matcher.resolver == nil {
		return false
	}
	var matchBuf [4]configTargetMatch
	target, matches := matcher.resolver.resolvePathSpacesWithCanonicalParentInto(file.Path, file.CanonicalPath, file.CanonicalParentPath, false, matchBuf[:0])
	return !matcher.resolver.globallyIgnores(target, matches, true)
}

// dirKind classifies an ignore pattern by how it bears on DIRECTORY decisions.
// It is derived once at parse time, replacing the per-call suffix-sniffing the
// pre-refactor linter did via isFileLevelPattern (and isDirPathBlocked, which
// called it) on every directory check.
type dirKind uint8

const (
	// dirNone: the pattern does not authorize any directory-level handling.
	// Pure file patterns (`*.log`) and single-level patterns (`dir/*`).
	dirNone dirKind = iota
	// dirAbsoluteBlock: an ESLint directory-level block (`dir/**`, bare names
	// like `**/build`). Blocks both the lint decision (GetConfigForFile) and
	// the walk; `!` negation can NEVER re-include inside it.
	dirAbsoluteBlock
	// dirFileLevelCover: a gitignore directory pattern in file-level form
	// (`dir/**/*`). It covers the whole subtree for WALK pruning, but `!` can
	// still re-include individual files (so pruning must be negation-aware).
	dirFileLevelCover
)

// IgnorePattern is a parsed ignore pattern that carries the structural metadata
// a raw glob string would otherwise force every consumer to re-derive:
//   - Negated: the gitignore/ESLint `!` re-include flag.
//   - Kind: the directory role (see dirKind), classified once here instead of
//     by suffix inspection at each call site.
//
// Glob is the normalized, `!`-stripped matcher fed to doublestar. For collected
// Git rules, its prefix ending at GitNodeGlobEnd is the original path-node
// matcher and the complete Glob is its conservative subtree projection. Keeping
// both views in one string avoids doubling the hot IgnorePattern's string
// headers. GitDirectoryOnly and GitContentsOnly retain the two Git-only roles.
type IgnorePattern struct {
	Glob             string
	GitNodeGlobEnd   int
	Negated          bool
	Kind             dirKind
	CaseInsensitive  bool
	GitPattern       bool
	GitDirectoryOnly bool
	GitContentsOnly  bool
	matchKind        globmatch.Kind
	suffixLen        uint8 // literal suffix after a directory wildcard
}

// prepareIgnorePatterns specializes an owned slice before the resolver or Git
// policy publishes it. Direct lookups keep the zero-value doublestar fallback.
func prepareIgnorePatterns(patterns []IgnorePattern) {
	for i := range patterns {
		patterns[i].prepare()
	}
}

func (p *IgnorePattern) prepare() {
	// Git projections were folded together with their node boundary.
	if p.CaseInsensitive && !p.GitPattern {
		p.Glob = strings.ToLower(p.Glob)
	}
	kind, suffixStart := globmatch.Classify(p.Glob)
	p.matchKind = kind
	if suffixStart > 0 {
		// Use the general matcher if the suffix does not fit the compact
		// representation. The selector compiler keeps a full-width offset.
		length := len(p.Glob) - suffixStart
		if length > math.MaxUint8 {
			p.matchKind = globmatch.KindFallback
		} else {
			p.suffixLen = uint8(length)
		}
	}
}

func (p IgnorePattern) matcher() globmatch.Compiled {
	return globmatch.FromClassified(p.Glob, p.matchKind, len(p.Glob)-int(p.suffixLen))
}

// ParseIgnorePattern parses one raw ignore string (user config or a
// gitignore-converted glob) into the structured form. This is the SINGLE place
// that derives directory role / negation from the string; downstream code reads
// fields.
//
// PRINCIPLE: the directory role (Kind) is classified from the suffix of the RAW
// body (after stripping `!`); Glob is separately normalized as the matcher. Kind
// keys on the raw body — never the normalized Glob — because that is what the
// pre-refactor isFileLevelPattern sniffed; classifying the normalized form would
// drift for any pattern whose suffix class changes under normalization. Suffix
// → role (empty raw body → none):
//
//	`X/**/*`              → fileLevelCover (gitignore dir, prunable, `!`-aware)
//	`X/*` (not `X/**`)    → none           (single level, not subtree coverage)
//	`X/**`, bare, `*.log` → absoluteBlock   (ESLint dir-level, `!`-proof)
//
// Two normalize-sensitive cases fall out of "classify the raw suffix", both
// required for byte-equivalence with the pre-refactor linter:
//   - `./*` (Glob normalizes to bare `*`): raw ends `/*` → none. Classifying the
//     Glob would make it absoluteBlock, blocking every top-level dir while
//     isFileIgnored of `*` stays false for nested files — silently dropping them.
//   - `foo/..` (Glob normalizes to ""): raw is non-empty with no dir suffix →
//     absoluteBlock with an empty Glob. Pre-refactor isDirPathBlocked also kept
//     it absolute, its empty glob matching the empty leading segment of an
//     absolute dir path. (A literal empty / `!`-only pattern is the none case,
//     so the empty guard keys on body == "", not Glob == "".)
func ParseIgnorePattern(raw string) IgnorePattern {
	p := IgnorePattern{}
	body := raw
	if strings.HasPrefix(body, "!") {
		p.Negated = true
		body = body[1:]
	}
	p.Glob = normalizePattern(body)
	switch {
	case body == "":
		p.Kind = dirNone
	case strings.HasSuffix(body, "/**/*"):
		p.Kind = dirFileLevelCover
	case strings.HasSuffix(body, "/*") && !strings.HasSuffix(body, "/**"):
		p.Kind = dirNone
	default:
		p.Kind = dirAbsoluteBlock
	}
	return p
}

// ParseIgnorePatterns parses a list of raw ignore strings. Prefer parsing once
// per ignore set (it is fixed for a config / walk) and reusing the result — the
// directory walks (lint-target discovery and the gitignore scan) hoist it out of their
// loops. The per-file GetConfigForFile path re-derives it, which is no costlier
// than the pre-refactor code (that normalized every pattern inside each matcher
// per file); centralizing the normalization here folds that work into one pass.
func ParseIgnorePatterns(raw []string) []IgnorePattern {
	if len(raw) == 0 {
		return nil
	}
	out := make([]IgnorePattern, len(raw))
	for i, s := range raw {
		out[i] = ParseIgnorePattern(s)
	}
	return out
}

// isFileIgnored evaluates patterns sequentially (later overrides earlier; `!`
// re-includes), aligned with ESLint v10. Matches only the cwd-relative path —
// never the absolute path — so `**/`-prefixed patterns can't hit system dirs.
func isFileIgnored(filePath string, patterns []IgnorePattern, cwd string) bool {
	matchPath := newFileMatchPath(filePath, cwd)
	return matchPath.isIgnored(patterns)
}

func (path *fileMatchPath) isIgnored(patterns []IgnorePattern) bool {
	return path.applyIgnorePatterns(patterns, false)
}

// applyIgnorePatterns applies one ordered pattern segment on top of an
// existing ignore state. This is used when a flat config contains global
// ignore entries authored from different base directories: each segment gets
// its own target-relative path, while later matches still override earlier
// segments exactly as one flat ordered list would.
func (path *fileMatchPath) applyIgnorePatterns(patterns []IgnorePattern, ignored bool) bool {
	if len(patterns) == 0 {
		return ignored
	}
	normalizedPath, unixPath := path.normalizedPaths()
	if path.cwd != "" && pathEscapesCwd(unixPath) && hasCaseInsensitivePattern(patterns) {
		// On Windows and case-insensitive macOS volumes, callers may supply a
		// canonical path whose drive/share or directory casing differs from
		// cwd. A case-sensitive relative conversion then manufactures ../ even
		// though both paths name the same tree. Re-resolve only on that uncommon
		// fallback so the normal hot path pays no extra pattern scan.
		normalizedPath = normalizePathWithCaseSensitivity(path.original, path.cwd, false)
		unixPath = strings.ReplaceAll(normalizedPath, "\\", "/")
	}
	return applyFileIgnorePatternsNormalized(normalizedPath, unixPath, patterns, ignored)
}

// applyIgnorePatternGroup evaluates one pre-grouped segment against a single
// target coordinate. Collected Git rules share one path-state evaluation;
// authored rules retain their ordered last-match-wins behavior.
func applyIgnorePatternGroup(
	patterns []IgnorePattern,
	normalizedPath string,
	unixPath string,
	ignored bool,
) bool {
	if len(patterns) == 0 {
		return ignored
	}
	if patterns[0].GitPattern {
		gitState := newGitIgnorePathState(unixPath)
		groupIgnored := gitState.evaluate(patterns)
		if gitState.matched {
			return groupIgnored
		}
		return ignored
	}
	for index := range patterns {
		pattern := patterns[index]
		matched := ignorePatternMatches(pattern, normalizedPath)
		if !matched && unixPath != normalizedPath {
			matched = ignorePatternMatches(pattern, unixPath)
		}
		if matched {
			ignored = !pattern.Negated
		}
	}
	return ignored
}

func (path *fileMatchPath) pathsForPatternGroup(patterns []IgnorePattern) (string, string, bool) {
	normalizedPath, unixPath := path.normalizedPaths()
	if path.cwd != "" && pathEscapesCwd(unixPath) && hasCaseInsensitivePattern(patterns) {
		normalizedPath = normalizePathWithCaseSensitivity(path.original, path.cwd, false)
		unixPath = strings.ReplaceAll(normalizedPath, "\\", "/")
	}
	return normalizedPath, unixPath, true
}

func pathEscapesCwd(path string) bool {
	return path == ".." ||
		strings.HasPrefix(path, "../") ||
		tspath.PathIsAbsolute(path)
}

func hasCaseInsensitivePattern(patterns []IgnorePattern) bool {
	for _, pattern := range patterns {
		if pattern.CaseInsensitive {
			return true
		}
	}
	return false
}

// ignorePatternMatches reports whether path matches pattern.Glob, applying the
// case fold for case-insensitive patterns.
func ignorePatternMatches(pattern IgnorePattern, path string) bool {
	if pattern.CaseInsensitive {
		path = strings.ToLower(path)
		if pattern.matchKind == globmatch.KindUnprepared {
			pattern.Glob = strings.ToLower(pattern.Glob)
		}
	}
	return pattern.matcher().Match(path)
}

func isFileIgnoredNormalized(path string, unixPath string, patterns []IgnorePattern) bool {
	return applyFileIgnorePatternsNormalized(path, unixPath, patterns, false)
}

func applyFileIgnorePatternsNormalized(path string, unixPath string, patterns []IgnorePattern, ignored bool) bool {
	for index := 0; index < len(patterns); {
		p := patterns[index]
		if p.GitPattern {
			end := index + 1
			for end < len(patterns) && patterns[end].GitPattern {
				end++
			}
			gitState := newGitIgnorePathState(unixPath)
			groupIgnored := gitState.evaluate(patterns[index:end])
			if gitState.matched {
				ignored = groupIgnored
			}
			index = end
			continue
		}
		matched := ignorePatternMatches(p, path)
		if !matched && unixPath != path {
			matched = ignorePatternMatches(p, unixPath)
		}
		if matched {
			ignored = !p.Negated
		}
		index++
	}
	return ignored
}

// gitIgnorePathState evaluates a contiguous group of collected Git rules
// against every concrete node on one target path. Rules are visited in reverse:
// the first match for a node is its final Git decision. A negation resolves only
// the node it actually matches; an unresolved parent can therefore still be
// ignored by an earlier positive rule. This is the Git distinction erased by
// the historical !dir/**/* projection.
//
// Authored config patterns are evaluated after the complete Git group and may
// still intentionally override its final decision as a separate config layer.
type gitIgnorePathState struct {
	path                   string
	lowerPath              string
	fileDepth              int
	minimumDepth           int
	unresolved             int
	resolvedDepths         uint64
	resolvedDepthsOverflow []bool
	matched                bool
}

func newGitIgnorePathState(path string) gitIgnorePathState {
	path = strings.Trim(path, "/")
	if path == "." {
		path = ""
	} else if strings.HasPrefix(path, "./") ||
		strings.Contains(path, "//") ||
		strings.Contains(path, "/./") ||
		strings.HasSuffix(path, "/.") {
		// The normal path enters through normalizePath and never needs this
		// branch. Keep the cwd-less fallback equivalent to the former
		// component builder for redundant separators and "." components.
		parts := strings.Split(path, "/")
		filtered := parts[:0]
		for _, part := range parts {
			if part != "" && part != "." {
				filtered = append(filtered, part)
			}
		}
		path = strings.Join(filtered, "/")
	}
	depth := -1
	if path != "" {
		depth = strings.Count(path, "/")
	}
	return gitIgnorePathState{
		path:       path,
		fileDepth:  depth,
		unresolved: depth + 1,
	}
}

func (state *gitIgnorePathState) evaluate(patterns []IgnorePattern) bool {
	for index := len(patterns) - 1; index >= 0 && state.unresolved > 0; index-- {
		if state.apply(&patterns[index]) {
			return true
		}
	}
	return false
}

// apply reports whether pattern is the final positive decision for any still
// unresolved path node. That is enough to ignore the target immediately:
// reverse traversal guarantees no earlier rule can override that node.
func (state *gitIgnorePathState) apply(pattern *IgnorePattern) bool {
	if state.fileDepth < 0 {
		return false
	}
	path := state.path
	if pattern.CaseInsensitive {
		if state.lowerPath == "" {
			state.lowerPath = strings.ToLower(path)
		}
		path = state.lowerPath
	}

	if basenameGlob, ok := gitIgnoreRootBasenameGlob(pattern); ok {
		return state.applyRootBasename(pattern, path, basenameGlob)
	}

	// A non-directory-only rule may name the target file itself. Its subtree
	// projection separately tells us whether any ancestor can match.
	if !pattern.GitDirectoryOnly &&
		!state.depthResolved(state.fileDepth) &&
		gitIgnorePatternMatchesNode(pattern, path) {
		if state.applyDepth(state.fileDepth, pattern.Negated) {
			return true
		}
		if state.unresolved == 0 {
			return false
		}
	}

	// Glob is the node pattern's conservative subtree projection. One match
	// against the complete target cheaply rejects the overwhelmingly common
	// case where this rule cannot name any ancestor.
	if !pattern.matcher().Match(path) {
		return false
	}

	end := strings.LastIndexByte(path, '/')
	for depth := state.fileDepth - 1; depth >= 0 && end >= 0; depth-- {
		node := path[:end]
		if !state.depthResolved(depth) &&
			gitIgnorePatternMatchesNode(pattern, node) {
			if state.applyDepth(depth, pattern.Negated) {
				return true
			}
			if state.unresolved == 0 {
				return false
			}
		}
		end = strings.LastIndexByte(node, '/')
	}
	return false
}

// gitIgnoreRootBasenameGlob recognizes the dominant .gitignore shape:
// an unrooted, single-component rule from the config root. Matching its small
// basename glob against path components avoids repeatedly running a **/ glob
// over growing full-path prefixes. A rooted "/**/name" rule has the same
// config-root semantics and is safe to take through this path too.
func gitIgnoreRootBasenameGlob(pattern *IgnorePattern) (string, bool) {
	const prefix = "**/"
	nodeGlob := gitIgnoreNodeGlob(pattern)
	if !strings.HasPrefix(nodeGlob, prefix) ||
		strings.HasSuffix(nodeGlob, "/**") {
		return "", false
	}
	glob := strings.TrimPrefix(nodeGlob, prefix)
	return glob, glob != "" && !strings.Contains(glob, "/")
}

func (state *gitIgnorePathState) applyRootBasename(pattern *IgnorePattern, path string, glob string) bool {
	var end int
	depth := state.fileDepth
	if pattern.GitDirectoryOnly {
		end = strings.LastIndexByte(path, '/')
		depth--
	} else {
		start := strings.LastIndexByte(path, '/') + 1
		if !state.depthResolved(depth) &&
			MatchGlob(glob, path[start:]) {
			if state.applyDepth(depth, pattern.Negated) {
				return true
			}
			if state.unresolved == 0 {
				return false
			}
		}
		end = start - 1
		depth--
	}
	if end < 0 {
		return false
	}

	// A literal component is common enough to avoid both doublestar and glob
	// matching entirely. Wildcard components first use the subtree projection
	// to reject non-matches, then inspect only the candidate's ancestors.
	literal := !strings.ContainsAny(glob, "*?[{")
	if !literal && !pattern.matcher().Match(path) {
		return false
	}
	for depth >= 0 && state.unresolved > 0 {
		start := strings.LastIndexByte(path[:end], '/') + 1
		component := path[start:end]
		if !state.depthResolved(depth) &&
			((literal && component == glob) || (!literal && MatchGlob(glob, component))) {
			if state.applyDepth(depth, pattern.Negated) {
				return true
			}
		}
		if start == 0 {
			break
		}
		end = start - 1
		depth--
	}
	return false
}

func (state *gitIgnorePathState) applyDepth(depth int, negated bool) bool {
	// A source can decide descendants, never its containing directory or
	// ancestors. Both the basename fast path and general matcher share this gate.
	if depth < state.minimumDepth {
		return false
	}
	state.matched = true
	if !negated {
		return true
	}
	state.resolveDepth(depth)
	return false
}

func (state *gitIgnorePathState) depthResolved(depth int) bool {
	if depth < 64 {
		return state.resolvedDepths&(uint64(1)<<uint(depth)) != 0
	}
	index := depth - 64
	return index < len(state.resolvedDepthsOverflow) &&
		state.resolvedDepthsOverflow[index]
}

func (state *gitIgnorePathState) resolveDepth(depth int) {
	if state.depthResolved(depth) {
		return
	}
	state.unresolved--
	if depth < 64 {
		state.resolvedDepths |= uint64(1) << uint(depth)
		return
	}
	index := depth - 64
	if index >= len(state.resolvedDepthsOverflow) {
		state.resolvedDepthsOverflow = append(
			state.resolvedDepthsOverflow,
			make([]bool, index-len(state.resolvedDepthsOverflow)+1)...,
		)
	}
	state.resolvedDepthsOverflow[index] = true
}

func gitIgnorePatternMatchesNode(pattern *IgnorePattern, path string) bool {
	if pattern.GitContentsOnly {
		// Glob is NodeGlob with a required final component (/**/*), which
		// expresses Git's true trailing-/** semantics without ambiguity when
		// an earlier doublestar can match the same complete path.
		return pattern.matcher().Match(path)
	}
	return MatchGlob(gitIgnoreNodeGlob(pattern), path)
}

func gitIgnoreNodeGlob(pattern *IgnorePattern) string {
	if pattern.GitNodeGlobEnd <= 0 || pattern.GitNodeGlobEnd > len(pattern.Glob) {
		return ""
	}
	return pattern.Glob[:pattern.GitNodeGlobEnd]
}

// isDirAbsolutelyBlocked reports whether dirPath (or an ancestor segment) is
// matched by a positive directory-level pattern (`dir/**`, bare names). This is
// the ESLint "directory blocking is absolute and cannot be negated" semantics —
// `!` and file-level patterns are excluded by Kind. Shared by GetConfigForFile
// (lint) and canPruneDir (walk).
func isDirAbsolutelyBlocked(dirPath string, patterns []IgnorePattern) bool {
	return isDirAbsolutelyBlockedAboveFloor(dirPath, patterns, 0)
}

// Only ancestors deeper than the config array's scope can block the target.
// Keep rule order so a block on a parent can skip all remaining rules.
func isDirAbsolutelyBlockedAboveFloor(dirPath string, patterns []IgnorePattern, minimumDepth int) bool {
	var probes []string
	var lowerDirPath string
	var lowerDirReady bool
	var lowerProbes []string
	first := true
	for _, p := range patterns {
		if p.Negated || p.Kind != dirAbsoluteBlock {
			continue
		}
		targetDir := dirPath
		if p.CaseInsensitive {
			if !lowerDirReady {
				lowerDirPath = strings.ToLower(dirPath)
				lowerDirReady = true
			}
			targetDir = lowerDirPath
			if p.matchKind == globmatch.KindUnprepared {
				p.Glob = strings.ToLower(p.Glob)
			}
		}
		// The common unscoped, single-rule case needs no candidate list.
		if first && minimumDepth == 0 {
			first = false
			if directoryPatternAbsolutelyBlocksFolded(p, targetDir) {
				return true
			}
			continue
		}
		var targetProbes []string
		if p.CaseInsensitive {
			if lowerProbes == nil {
				lowerProbes = directoryBlockProbes(targetDir, minimumDepth)
				if len(lowerProbes) == 0 {
					return false
				}
			}
			targetProbes = lowerProbes
		} else {
			if probes == nil {
				probes = directoryBlockProbes(dirPath, minimumDepth)
				if len(probes) == 0 {
					return false
				}
			}
			targetProbes = probes
		}
		m := p.matcher()
		for _, probe := range targetProbes {
			dir := probe[:len(probe)-len("/x")]
			if m.Match(dir) || m.Match(probe) {
				return true
			}
		}
	}
	return false
}

func directoryPatternAbsolutelyBlocksFolded(pattern IgnorePattern, dirPath string) bool {
	m := pattern.matcher()
	if m.Match(dirPath) || m.Match(dirPath+"/x") {
		return true
	}
	for slash := strings.IndexByte(dirPath, '/'); slash >= 0; {
		partial := dirPath[:slash]
		if m.Match(partial) || m.Match(partial+"/x") {
			return true
		}
		next := strings.IndexByte(dirPath[slash+1:], '/')
		if next < 0 {
			break
		}
		slash += next + 1
	}
	return false
}

// dirBlockIndex pre-filters, deduplicates, and indexes positive
// dirAbsoluteBlock patterns within one ignorePatternCoordinateGroup. Because
// absolute directory blocking is an order-independent boolean OR over positive
// directory-level patterns that share one CaseInsensitive flag, exact literal,
// subtree, any-depth segment, and rooted first-segment dispatch preserve exact
// doublestar parity while avoiding O(P × D) scans.
type dirBlockIndex struct {
	caseInsensitive      bool
	literals             map[string]struct{}
	subtrees             map[string]struct{}
	anyDepthSubtreeSegs  map[string]struct{}
	anyDepthBasenameSegs map[string]struct{}
	byFirstSeg           map[string][]IgnorePattern
	unrooted             []IgnorePattern
}

func buildDirBlockIndex(patterns []IgnorePattern) *dirBlockIndex {
	if len(patterns) == 0 {
		return nil
	}
	caseInsensitive := patterns[0].CaseInsensitive
	var idx *dirBlockIndex
	var seen map[string]struct{}
	for _, p := range patterns {
		if p.Negated || p.Kind != dirAbsoluteBlock {
			continue
		}
		if p.matchKind == globmatch.KindUnprepared {
			if p.CaseInsensitive {
				p.Glob = strings.ToLower(p.Glob)
			}
			p.prepare()
		}
		if idx == nil {
			idx = &dirBlockIndex{caseInsensitive: caseInsensitive}
			seen = make(map[string]struct{})
		}
		if _, dup := seen[p.Glob]; dup {
			continue
		}
		seen[p.Glob] = struct{}{}

		switch p.matchKind {
		case globmatch.KindLiteral:
			if idx.literals == nil {
				idx.literals = make(map[string]struct{})
			}
			idx.literals[p.Glob] = struct{}{}
			if strings.HasSuffix(p.Glob, "/x") {
				idx.literals[p.Glob[:len(p.Glob)-len("/x")]] = struct{}{}
			}
			continue
		case globmatch.KindSubtree:
			prefix := p.Glob[:len(p.Glob)-len("/**")]
			if !strings.HasSuffix(prefix, "/x") {
				if idx.subtrees == nil {
					idx.subtrees = make(map[string]struct{})
				}
				idx.subtrees[prefix] = struct{}{}
				continue
			}
		case globmatch.KindAnyDepthSubtree:
			seg := p.Glob[len("**/") : len(p.Glob)-len("/**")]
			if strings.IndexByte(seg, '/') < 0 && seg != "x" {
				if idx.anyDepthSubtreeSegs == nil {
					idx.anyDepthSubtreeSegs = make(map[string]struct{})
				}
				idx.anyDepthSubtreeSegs[seg] = struct{}{}
				continue
			}
		case globmatch.KindAnyDepthBasename:
			seg := p.Glob[len("**/"):]
			if seg != "x" {
				if idx.anyDepthBasenameSegs == nil {
					idx.anyDepthBasenameSegs = make(map[string]struct{})
				}
				idx.anyDepthBasenameSegs[seg] = struct{}{}
				continue
			}
		}

		if firstSeg, ok := rootedLiteralFirstSegment(p.Glob); ok {
			if idx.byFirstSeg == nil {
				idx.byFirstSeg = make(map[string][]IgnorePattern)
			}
			idx.byFirstSeg[firstSeg] = append(idx.byFirstSeg[firstSeg], p)
		} else {
			idx.unrooted = append(idx.unrooted, p)
		}
	}
	return idx
}

// rootedLiteralFirstSegment returns the exact literal first path segment of
// glob when glob can only match candidates starting with that exact segment.
func rootedLiteralFirstSegment(glob string) (string, bool) {
	firstSeg := glob
	if slash := strings.IndexByte(glob, '/'); slash >= 0 {
		firstSeg = glob[:slash]
	}
	if firstSeg == "" || !globmatch.IsExactDoublestarLiteral(firstSeg) {
		return "", false
	}
	return firstSeg, true
}

// matches reports whether dirPath (or an ancestor deeper than minimumDepth) is
// matched by any indexed positive dirAbsoluteBlock pattern. When onlySelf is
// true (and minimumDepth == 0), the caller has already proven that dirPath's
// exact parent in the same coordinate space is not blocked, so only dirPath
// itself and dirPath+"/x" need probing.
func (idx *dirBlockIndex) matches(dirPath string, minimumDepth int, onlySelf bool) bool {
	if idx == nil {
		return false
	}
	if idx.caseInsensitive {
		dirPath = strings.ToLower(dirPath)
	}
	if minimumDepth > 0 && 1+strings.Count(dirPath, "/") <= minimumDepth {
		return false
	}
	if onlySelf && minimumDepth == 0 {
		if len(idx.literals) > 0 {
			if _, ok := idx.literals[dirPath]; ok {
				return true
			}
		}
		if len(idx.subtrees) > 0 {
			if _, ok := idx.subtrees[dirPath]; ok {
				return true
			}
		}
		if len(idx.anyDepthSubtreeSegs) > 0 || len(idx.anyDepthBasenameSegs) > 0 {
			lastSeg := dirPath[strings.LastIndexByte(dirPath, '/')+1:]
			if _, ok := idx.anyDepthSubtreeSegs[lastSeg]; ok {
				return true
			}
			if _, ok := idx.anyDepthBasenameSegs[lastSeg]; ok {
				return true
			}
		}
		var bucket []IgnorePattern
		if len(idx.byFirstSeg) > 0 {
			firstSeg := dirPath
			if slash := strings.IndexByte(dirPath, '/'); slash >= 0 {
				firstSeg = dirPath[:slash]
			}
			bucket = idx.byFirstSeg[firstSeg]
		}
		if len(bucket) == 0 && len(idx.unrooted) == 0 {
			return false
		}
		probe := dirPath + "/x"
		for i := range bucket {
			m := bucket[i].matcher()
			if m.Match(dirPath) || m.Match(probe) {
				return true
			}
		}
		for i := range idx.unrooted {
			m := idx.unrooted[i].matcher()
			if m.Match(dirPath) || m.Match(probe) {
				return true
			}
		}
		return false
	}

	if len(idx.anyDepthSubtreeSegs) > 0 || len(idx.anyDepthBasenameSegs) > 0 ||
		len(idx.literals) > 0 || len(idx.subtrees) > 0 {
		segIdx := 0
		for start := 0; ; segIdx++ {
			next := strings.IndexByte(dirPath[start:], '/')
			end := len(dirPath)
			if next >= 0 {
				end = start + next
			}
			seg := dirPath[start:end]
			if len(idx.anyDepthSubtreeSegs) > 0 {
				if _, ok := idx.anyDepthSubtreeSegs[seg]; ok {
					return true
				}
			}
			if segIdx >= minimumDepth && len(idx.anyDepthBasenameSegs) > 0 {
				if _, ok := idx.anyDepthBasenameSegs[seg]; ok {
					return true
				}
			}
			prefix := dirPath[:end]
			if len(idx.subtrees) > 0 {
				if _, ok := idx.subtrees[prefix]; ok {
					return true
				}
			}
			if segIdx >= minimumDepth && len(idx.literals) > 0 {
				if _, ok := idx.literals[prefix]; ok {
					return true
				}
			}
			if next < 0 {
				break
			}
			start = end + 1
		}
	}

	var bucket []IgnorePattern
	if len(idx.byFirstSeg) > 0 {
		firstSeg := dirPath
		if slash := strings.IndexByte(dirPath, '/'); slash >= 0 {
			firstSeg = dirPath[:slash]
		}
		bucket = idx.byFirstSeg[firstSeg]
	}
	if len(bucket) == 0 && len(idx.unrooted) == 0 {
		return false
	}
	if minimumDepth == 0 && len(bucket)+len(idx.unrooted) == 1 {
		var p IgnorePattern
		if len(bucket) == 1 {
			p = bucket[0]
		} else {
			p = idx.unrooted[0]
		}
		return directoryPatternAbsolutelyBlocksFolded(p, dirPath)
	}
	probes := directoryBlockProbes(dirPath, minimumDepth)
	for i := range bucket {
		m := bucket[i].matcher()
		for _, probe := range probes {
			dir := probe[:len(probe)-len("/x")]
			if m.Match(dir) || m.Match(probe) {
				return true
			}
		}
	}
	for i := range idx.unrooted {
		m := idx.unrooted[i].matcher()
		for _, probe := range probes {
			dir := probe[:len(probe)-len("/x")]
			if m.Match(dir) || m.Match(probe) {
				return true
			}
		}
	}
	return false
}

func extractFileLevelCovers(patterns []IgnorePattern) []IgnorePattern {
	var out []IgnorePattern
	var seen map[string]struct{}
	for _, p := range patterns {
		if p.Negated || p.Kind != dirFileLevelCover {
			continue
		}
		if p.matchKind == globmatch.KindUnprepared {
			if p.CaseInsensitive {
				p.Glob = strings.ToLower(p.Glob)
			}
			p.prepare()
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		if _, dup := seen[p.Glob]; dup {
			continue
		}
		seen[p.Glob] = struct{}{}
		out = append(out, p)
	}
	return out
}

func hasFileLevelCoverPrepared(dirPath string, covers []IgnorePattern, caseInsensitive bool) bool {
	if len(covers) == 0 {
		return false
	}
	if caseInsensitive {
		dirPath = strings.ToLower(dirPath)
	}
	probe := dirPath + "/x"
	for i := range covers {
		if covers[i].matcher().Match(probe) {
			return true
		}
	}
	return false
}

// Each synthetic child also contains the directory as its prefix. Store
// only the child, reusing both strings for every remaining positive rule.
func directoryBlockProbes(dirPath string, minimumDepth int) []string {
	depth := 1 + strings.Count(dirPath, "/")
	if depth <= minimumDepth {
		return nil
	}
	probes := make([]string, 0, depth-minimumDepth)
	for depth > minimumDepth {
		probes = append(probes, dirPath+"/x")
		depth--
		if depth == 0 {
			break
		}
		dirPath = dirPath[:strings.LastIndexByte(dirPath, '/')]
	}
	return probes
}

// canPruneDir reports whether a directory walk may skip dirPath entirely. It is
// the single, negation-aware directory-prune predicate for lint-target walks.
// The pre-refactor walk pruned only absolutely-blocked directories
// (isDirPathBlocked); canPruneDir keeps that and ADDS pruning of gitignore
// file-level covers (dir/**/*). Sound: prunes only when every descendant file
// would be rejected by the linter's own ignore decision (directory block OR
// isFileIgnored), so the lint-target set is unchanged.
//
//	absolute block (dir/**) → prune, ignoring `!` (ESLint absolute semantics)
//	file-level cover (dir/**/*) → prune ONLY if no `!` reaches into the subtree
func canPruneDir(dirPath string, patterns []IgnorePattern, neg negReach) bool {
	if isDirAbsolutelyBlocked(dirPath, patterns) {
		return true
	}
	if neg.overlaps(dirPath) {
		return false
	}
	return hasFileLevelCover(dirPath, patterns)
}

func hasFileLevelCover(dirPath string, patterns []IgnorePattern) bool {
	var probe string
	for i := range patterns {
		p := patterns[i]
		if p.Negated || p.Kind != dirFileLevelCover {
			continue
		}
		// File-level `X/**/*` never matches the bare directory; probe `dir/x`.
		if probe == "" {
			probe = dirPath + "/x"
		}
		if ignorePatternMatches(p, probe) {
			return true
		}
	}
	return false
}

// negReach describes how far the `!` negations in an ignore set can re-include,
// so canPruneDir never prunes a directory whose subtree a `!` could re-include.
// Built once per ignore set via buildNegReach.
type negReach struct {
	prefixes []negPrefix
}

// negPrefix is one negation's reach: unrooted means "any depth" (conservatively
// blocks all file-level pruning); literal is the leading wildcard-free path of a
// rooted negation, used for subtree-overlap checks. caseInsensitive keeps that
// prefix anchored while applying the same case fold as final gitignore matching.
type negPrefix struct {
	unrooted        bool
	literal         string
	caseInsensitive bool
}

// buildNegReach extracts negation reaches from a parsed ignore set. Patterns
// already carry Negated + a normalized Glob, so no string re-parsing.
func buildNegReach(patterns []IgnorePattern) negReach {
	var out []negPrefix
	for i := range patterns {
		p := patterns[i]
		if !p.Negated {
			continue
		}
		// A negation with no concrete leading segment (`!**/keep`, `!*.log`,
		// empty) can re-include at any depth — literalSegmentPrefix returns ""
		// for those, and we mark them unrooted to conservatively disable
		// file-level pruning.
		if lit := literalSegmentPrefix(p.Glob); lit != "" {
			out = append(out, negPrefix{
				literal:         lit,
				caseInsensitive: p.CaseInsensitive,
			})
		} else {
			out = append(out, negPrefix{unrooted: true})
		}
	}
	return negReach{prefixes: out}
}

// overlaps reports whether any negation could re-include something in dirPath's
// subtree (so the directory must not be pruned).
func (n negReach) overlaps(dirPath string) bool {
	for _, np := range n.prefixes {
		literal := np.literal
		candidate := dirPath
		if np.caseInsensitive {
			literal = strings.ToLower(literal)
			candidate = strings.ToLower(candidate)
		}
		if np.unrooted || segPrefixEither(literal, candidate) {
			return true
		}
	}
	return false
}

// literalSegmentPrefix returns the leading path segments of pattern before the
// first glob metacharacter (`*`, `?`, `[`, `{`). For example `tests/e2e/**/*`
// → `tests/e2e`, `a/b*c/d` → `a`. Returns "" when the first segment already
// contains a metacharacter (the pattern is not anchored to a concrete path).
func literalSegmentPrefix(pattern string) string {
	i := strings.IndexAny(pattern, "*?[{")
	if i < 0 {
		return strings.TrimSuffix(pattern, "/")
	}
	prefix := pattern[:i]
	if idx := strings.LastIndex(prefix, "/"); idx >= 0 {
		return prefix[:idx]
	}
	return ""
}

// segPrefixEither reports whether a is a path-segment prefix of b or vice versa
// (e.g. "target" vs "target/keep", or "tests/e2e" vs "tests") — the negation
// target sits inside the directory, or the directory sits inside the negation's
// covered range.
func segPrefixEither(a, b string) bool {
	return segPrefix(a, b) || segPrefix(b, a)
}

// segPrefix reports whether prefix equals path or path lies under prefix/
// (segment-anchored, so "a/b" is a prefix of "a/b/c" but not of "a/bc").
func segPrefix(prefix, path string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}
