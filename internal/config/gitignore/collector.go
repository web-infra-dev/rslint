package gitignore

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/config/internal/globmatch"
	ignore "github.com/web-infra-dev/rslint/internal/utils/gitignore"
)

// Pattern retains the path-node semantics of one repository-relative Git rule.
type Pattern struct {
	Glob          string
	NodeGlob      string
	Negated       bool
	DirectoryOnly bool
	ContentsOnly  bool
}

func normalizeGlobPath(path string) string {
	return strings.ReplaceAll(tspath.NormalizePath(path), "\\", "/")
}

func patternGlobs(patterns []Pattern) []string {
	if len(patterns) == 0 {
		return nil
	}
	globs := make([]string, len(patterns))
	for index, pattern := range patterns {
		globs[index] = pattern.Glob
	}
	return globs
}

type compiledNodePattern struct {
	glob    globmatch.Compiled
	negated bool
}

type gitignorePruneRule struct {
	patterns []compiledNodePattern
}

func compileGitignorePruneRule(patterns []Pattern, useCaseSensitive bool) gitignorePruneRule {
	if len(patterns) == 0 {
		return gitignorePruneRule{}
	}
	compiled := make([]compiledNodePattern, len(patterns))
	for index, pattern := range patterns {
		compiled[index] = compileNodePattern(pattern, useCaseSensitive)
	}
	return gitignorePruneRule{patterns: compiled}
}

func compileNodePattern(pattern Pattern, useCaseSensitive bool) compiledNodePattern {
	glob := pattern.NodeGlob
	if pattern.ContentsOnly {
		// Git's trailing /** matches only contents. Requiring one final
		// component keeps the prefix directory itself reachable.
		glob += "/*"
	}
	if !useCaseSensitive {
		glob = strings.ToLower(glob)
	}
	return compiledNodePattern{
		glob:    globmatch.Compile(glob),
		negated: pattern.Negated,
	}
}

// Cursor is an immutable, filesystem-independent view of the .gitignore
// sources on one repository directory chain. It deliberately
// separates two questions:
//
//   - Enter reports whether the already-observed Git patterns ignore one
//     directory node. Config discovery may still reopen that node with a later
//     authored global-ignore negation.
//   - SourceReachable reports whether raw Git traversal can read the current
//     directory's .gitignore. Authored config never changes this state; only a
//     new repository boundary creates a new cursor/root.
//
// Values are safe to copy between discovery workers. Enter only changes scalar
// state; AppendSource clones the rule slice before extending it, so siblings
// never share a writable backing array.
type Cursor struct {
	rootDir          string
	rootPath         filesystemPath
	rootRestPrefix   string
	useCaseSensitive bool
	fastPathSafe     bool
	sourceReachable  bool
	rules            []gitignorePruneRule
}

// NewCursor starts a repository-scoped Git view. Its root is source-reachable.
func NewCursor(repositoryRoot string, useCaseSensitive bool) Cursor {
	repositoryRoot = normalizeGlobPath(repositoryRoot)
	rootPath := splitFilesystemPath(repositoryRoot)
	rootRestPrefix := ""
	if rootPath.rest != "" {
		rootRestPrefix = rootPath.rest + "/"
	}
	return Cursor{
		rootDir:          repositoryRoot,
		rootPath:         rootPath,
		rootRestPrefix:   rootRestPrefix,
		useCaseSensitive: useCaseSensitive,
		fastPathSafe:     repositoryRoot != "" && isCompleteVolumeRoot(rootPath.root),
		sourceReachable:  repositoryRoot != "",
	}
}

// isCompleteVolumeRoot reports whether root is a complete POSIX, Windows drive,
// or UNC share volume root that cannot be extended into a deeper volume root
// when clean relative path segments are appended (unlike partial UNC servers
// such as "//server", file URLs such as "file:///", or untitled roots "^/").
func isCompleteVolumeRoot(root string) bool {
	if root == "/" {
		return true
	}
	if len(root) == 3 && root[1] == ':' && root[2] == '/' {
		return true
	}
	if len(root) >= 6 && strings.HasPrefix(root, "//") && strings.HasSuffix(root, "/") {
		body := root[2 : len(root)-1]
		slash := strings.IndexByte(body, '/')
		return slash > 0 && slash < len(body)-1 && strings.IndexByte(body[slash+1:], '/') < 0
	}
	return false
}

// SourceReachable reports whether raw Git traversal permits reading the
// current directory's .gitignore.
func (cursor Cursor) SourceReachable() bool {
	return cursor.sourceReachable
}

// RootDirectory returns the path space in which AppendSourcePatterns projects
// its globs. It is immutable for the cursor's lifetime.
func (cursor Cursor) RootDirectory() string {
	return cursor.rootDir
}

// BlockSourceTraversal preserves already-observed matching rules while making
// .gitignore sources at the current directory and its descendants unreachable.
// A new repository boundary starts a fresh cursor.
func (cursor Cursor) BlockSourceTraversal() Cursor {
	cursor.sourceReachable = false
	return cursor
}

// Enter advances to directory and reports whether the already-observed raw Git
// patterns ignore that exact directory node. The returned cursor keeps raw
// source reachability monotonic: a negation below an ignored parent cannot make
// nested .gitignore sources visible.
func (cursor Cursor) Enter(directory string) (Cursor, bool) {
	relative, ok := cursor.relativeDir(directory)
	if !ok {
		next := cursor
		next.sourceReachable = false
		return next, true
	}
	blocked := relative != "" && cursor.blocksRelativeDirectoryNode(relative)
	next := cursor
	next.sourceReachable = cursor.sourceReachable && !blocked
	return next, blocked
}

// AppendSource extends the cursor with directory's .gitignore and returns the
// source projected into the repository root's path space. Callers keep the
// source IO path separate and pass the matching-space directory explicitly so
// lexical and canonical discovery routes cannot be mixed accidentally.
func (cursor Cursor) AppendSource(directory string, content string) (Cursor, []string) {
	next, patterns := cursor.AppendSourcePatterns(directory, content)
	return next, patternGlobs(patterns)
}

// AppendSourcePatterns preserves the directory-node matcher used by both the
// raw cursor and final file decisions.
func (cursor Cursor) AppendSourcePatterns(directory string, content string) (Cursor, []Pattern) {
	if !cursor.sourceReachable {
		return cursor, nil
	}
	relative, ok := cursor.relativeDir(directory)
	if !ok {
		next := cursor
		next.sourceReachable = false
		return next, nil
	}

	patterns := convertGitignoreToPatterns(content, relative)
	return cursor.appendPatterns(patterns), patterns
}

func (cursor Cursor) appendPatterns(patterns []Pattern) Cursor {
	if len(patterns) == 0 {
		return cursor
	}
	return cursor.appendRule(compileGitignorePruneRule(patterns, cursor.useCaseSensitive))
}

func (cursor Cursor) appendRule(rule gitignorePruneRule) Cursor {
	next := cursor
	if len(rule.patterns) > 0 {
		next.rules = append(
			append([]gitignorePruneRule(nil), cursor.rules...),
			rule,
		)
	}
	return next
}

// blocksRelativeDirectoryNode matches only the current directory node. Parent
// reachability is already enforced by the recursive walk, the explicit-chain
// prunedDirs set, or Cursor.sourceReachable. Re-evaluating an ancestor here
// would incorrectly let !parent/ re-include an independently ignored child
// directory.
func (cursor Cursor) blocksRelativeDirectoryNode(relative string) bool {
	if cursor.rootDir == "" || relative == "" || len(cursor.rules) == 0 {
		return false
	}
	candidate := relative
	if !cursor.useCaseSensitive {
		candidate = strings.ToLower(relative)
	}
	lastSlash := strings.LastIndexByte(candidate, '/')
	baseName := candidate[lastSlash+1:]
	for ruleIndex := len(cursor.rules) - 1; ruleIndex >= 0; ruleIndex-- {
		patterns := cursor.rules[ruleIndex].patterns
		for patternIndex := len(patterns) - 1; patternIndex >= 0; patternIndex-- {
			if patterns[patternIndex].glob.MatchSplit(candidate, baseName, lastSlash) {
				return !patterns[patternIndex].negated
			}
		}
	}
	return false
}

func (cursor Cursor) relativeDir(directory string) (string, bool) {
	if cursor.fastPathSafe {
		caseInsensitive := cursor.rootPath.caseInsensitive || !cursor.useCaseSensitive
		if equalFilesystemPath(directory, cursor.rootDir, caseInsensitive) {
			return "", true
		}
		if strings.HasSuffix(cursor.rootDir, "/") {
			if len(directory) > len(cursor.rootDir) &&
				equalFilesystemPath(directory[:len(cursor.rootDir)], cursor.rootDir, caseInsensitive) {
				if rel := directory[len(cursor.rootDir):]; isCleanRelativePath(rel) {
					return rel, true
				}
			}
		} else if len(directory) > len(cursor.rootDir) &&
			directory[len(cursor.rootDir)] == '/' &&
			equalFilesystemPath(directory[:len(cursor.rootDir)], cursor.rootDir, caseInsensitive) {
			if rel := directory[len(cursor.rootDir)+1:]; isCleanRelativePath(rel) {
				return rel, true
			}
		}
	}
	return relativeDirFromSplit(cursor.rootPath, cursor.rootRestPrefix, normalizeGlobPath(directory), cursor.useCaseSensitive)
}

func isCleanRelativePath(s string) bool {
	if s == "" || s[0] == '/' || s[len(s)-1] == '/' {
		return false
	}
	for i := range len(s) {
		switch s[i] {
		case '\\':
			return false
		case '/':
			if i+1 < len(s) && s[i+1] == '/' {
				return false
			}
		case '.':
			if i == 0 || s[i-1] == '/' {
				if i+1 == len(s) || s[i+1] == '/' {
					return false
				}
				if s[i+1] == '.' && (i+2 == len(s) || s[i+2] == '/') {
					return false
				}
			}
		}
	}
	return true
}

type filesystemPath struct {
	root            string
	rest            string
	caseInsensitive bool
}

// splitFilesystemPath treats a UNC server/share pair as the volume root.
// tspath's generic root parser stops at the server, which is appropriate for
// URLs but would let filesystem traversal escape above a Windows share.
func splitFilesystemPath(path string) filesystemPath {
	path = tspath.NormalizePath(path)
	if strings.HasPrefix(path, "//") {
		serverAndRest := path[2:]
		serverEnd := strings.Index(serverAndRest, "/")
		if serverEnd < 0 {
			return filesystemPath{root: path, caseInsensitive: true}
		}

		shareStart := 2 + serverEnd + 1
		shareAndRest := path[shareStart:]
		shareEnd := strings.Index(shareAndRest, "/")
		if shareAndRest == "" {
			return filesystemPath{root: path, caseInsensitive: true}
		}

		rootEnd := len(path)
		if shareEnd >= 0 {
			rootEnd = shareStart + shareEnd
		}
		root := strings.TrimSuffix(path[:rootEnd], "/") + "/"
		rest := strings.Trim(path[rootEnd:], "/")
		return filesystemPath{root: root, rest: rest, caseInsensitive: true}
	}

	rootLength := tspath.GetRootLength(path)
	if rootLength == 0 {
		return filesystemPath{rest: strings.Trim(path, "/")}
	}

	root := path[:rootLength]
	caseInsensitive := len(root) >= 2 && root[1] == ':'
	if caseInsensitive && strings.HasSuffix(root, ":") {
		root += "/"
	}
	return filesystemPath{
		root:            root,
		rest:            strings.Trim(path[rootLength:], "/"),
		caseInsensitive: caseInsensitive,
	}
}

func joinFilesystemPath(path filesystemPath, rest string) string {
	if rest == "" {
		return path.root
	}
	if path.root == "" {
		return rest
	}
	return tspath.CombinePaths(path.root, rest)
}

func sameFilesystemRoot(left filesystemPath, right filesystemPath, useCaseSensitive bool) bool {
	if left.caseInsensitive != right.caseInsensitive {
		return false
	}
	if left.caseInsensitive || !useCaseSensitive {
		return strings.EqualFold(left.root, right.root)
	}
	return left.root == right.root
}

func equalFilesystemPath(left string, right string, caseInsensitive bool) bool {
	if caseInsensitive {
		return strings.EqualFold(left, right)
	}
	return left == right
}

// parentDir returns the parent directory of dir. Filesystem roots are returned
// as the parent of their direct children and "" as their own parent.
func parentDir(dir string) string {
	path := splitFilesystemPath(dir)
	if path.rest == "" {
		return ""
	}

	idx := strings.LastIndex(path.rest, "/")
	if idx < 0 {
		return path.root
	}
	return joinFilesystemPath(path, path.rest[:idx])
}

func relativeDir(root string, dir string, useCaseSensitive bool) (string, bool) {
	rootPath := splitFilesystemPath(root)
	rootRestPrefix := ""
	if rootPath.rest != "" {
		rootRestPrefix = rootPath.rest + "/"
	}
	return relativeDirFromSplit(rootPath, rootRestPrefix, dir, useCaseSensitive)
}

func relativeDirFromSplit(rootPath filesystemPath, rootRestPrefix string, dir string, useCaseSensitive bool) (string, bool) {
	dirPath := splitFilesystemPath(dir)
	if !sameFilesystemRoot(rootPath, dirPath, useCaseSensitive) {
		return "", false
	}
	caseInsensitive := rootPath.caseInsensitive || !useCaseSensitive
	if equalFilesystemPath(rootPath.rest, dirPath.rest, caseInsensitive) {
		return "", true
	}
	if rootPath.rest == "" {
		return dirPath.rest, true
	}

	if len(dirPath.rest) > len(rootRestPrefix) && equalFilesystemPath(rootRestPrefix, dirPath.rest[:len(rootRestPrefix)], caseInsensitive) {
		return dirPath.rest[len(rootRestPrefix):], true
	}
	return "", false
}

func convertGitignoreToGlobs(content string, baseDir string) []string {
	return patternGlobs(convertGitignoreToPatterns(content, baseDir))
}

func convertGitignoreToPatterns(content string, baseDir string) []Pattern {
	var patterns []Pattern
	for pattern := range ignore.ParseText(content, baseDir) {
		patterns = append(patterns, Pattern{
			Glob: pattern.Glob, NodeGlob: pattern.NodeGlob,
			Negated: pattern.Negated, DirectoryOnly: pattern.DirectoryOnly,
			ContentsOnly: pattern.ContentsOnly,
		})
	}
	return patterns
}
