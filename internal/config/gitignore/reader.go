package gitignore

import (
	"sort"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// Source is one observed .gitignore in physical repository coordinates.
type Source struct {
	Directory string
	Patterns  []Pattern
}

// Snapshot owns the Git observations of one request. Empty roots and missing
// sources remain meaningful: they establish boundaries and source coverage.
type Snapshot struct {
	Roots                   []string
	Sources                 []Source
	CoveredDirectories      []string
	BlockedDirectoryEntries []string
	UseCaseSensitive        bool
}

type loadedSource struct {
	source Source
	rule   gitignorePruneRule
}

type sourceEntry struct {
	dir  string
	load func() loadedSource // nil when proven absent from directory entries
}

// Reader observes Git metadata once per request. It never resolves paths:
// callers pass the physical directory identities frozen at their boundary.
// Same-directory observations share one initializer; unrelated directories may
// perform IO concurrently. The mutex protects publication, never filesystem IO.
type Reader struct {
	fs               vfs.FS
	useCaseSensitive bool
	mu               sync.Mutex
	markers          map[tspath.PathKey]func() bool
	sources          map[tspath.PathKey]sourceEntry
	roots            map[tspath.PathKey]string
	covered          map[tspath.PathKey]string
	blockedEntries   map[tspath.PathKey]string
	ancestors        map[tspath.PathKey]Cursor
}

func NewReader(fsys vfs.FS) *Reader {
	return &Reader{
		fs: fsys, useCaseSensitive: fsys == nil || fsys.CaseSensitivity().IsCaseSensitive(),
		markers: make(map[tspath.PathKey]func() bool), sources: make(map[tspath.PathKey]sourceEntry),
		roots: make(map[tspath.PathKey]string), covered: make(map[tspath.PathKey]string),
		blockedEntries: make(map[tspath.PathKey]string),
		ancestors:      make(map[tspath.PathKey]Cursor),
	}
}

func markerFalse() bool { return false }

// HasUsableDirectoryEntries reports whether entries came from a complete,
// readable, non-empty directory listing. Empty listings (for example, from an
// execute-only directory or a partial mock FS) and partial overlay listings
// merged over an existing base directory return false so callers fall back to
// direct stat/read probes.
func HasUsableDirectoryEntries(entries hostfs.AccessibleDirectoryEntries) bool {
	return entries.IsComplete()
}

// FindEntryName searches names for target while respecting filesystem case
// sensitivity.
func FindEntryName(names []string, target string, useCaseSensitive bool) bool {
	for _, name := range names {
		if name == target || (!useCaseSensitive && strings.EqualFold(name, target)) {
			return true
		}
	}
	return false
}

func hasSymlinkEntryName(symlinks map[string]struct{}, target string, useCaseSensitive bool) bool {
	if len(symlinks) == 0 {
		return false
	}
	if _, ok := symlinks[target]; ok {
		return true
	}
	if useCaseSensitive {
		return false
	}
	for name := range symlinks {
		if strings.EqualFold(name, target) {
			return true
		}
	}
	return false
}

func (reader *Reader) pathID(path string) tspath.PathKey {
	return DirectoryPathID(path, reader.useCaseSensitive)
}

func (reader *Reader) hasMarker(directory string) bool {
	id := reader.pathID(directory)
	reader.mu.Lock()
	load, ok := reader.markers[id]
	if !ok {
		marker := tspath.CombinePaths(directory, ".git")
		load = sync.OnceValue(func() bool {
			return hostfs.VFSDirectoryExists(reader.fs, marker) || hostfs.VFSFileExists(reader.fs, marker)
		})
		reader.markers[id] = load
	}
	reader.mu.Unlock()
	return load()
}

func (reader *Reader) hasMarkerWithEntries(directory string, entries hostfs.AccessibleDirectoryEntries) bool {
	if !HasUsableDirectoryEntries(entries) {
		return reader.hasMarker(directory)
	}
	if FindEntryName(entries.Directories, ".git", reader.useCaseSensitive) ||
		FindEntryName(entries.Files, ".git", reader.useCaseSensitive) ||
		hasSymlinkEntryName(entries.Symlinks, ".git", reader.useCaseSensitive) {
		// Confirm any listed .git entry via VFS so inaccessible entries (for
		// example, inside a list-only 0444 directory where stat fails with
		// EACCES) and synthetic CaseSensitivity() wrappers match direct
		// hasMarker probes.
		return reader.hasMarker(directory)
	}
	id := reader.pathID(directory)
	reader.mu.Lock()
	if load, ok := reader.markers[id]; ok {
		reader.mu.Unlock()
		return load()
	}
	reader.markers[id] = markerFalse
	reader.mu.Unlock()
	return false
}

func (reader *Reader) newRoot(directory string) Cursor {
	reader.mu.Lock()
	reader.roots[reader.pathID(directory)] = directory
	reader.mu.Unlock()
	return NewCursor(directory, reader.useCaseSensitive)
}

// Ancestors finds the nearest .git directory or file, falling back to the
// filesystem volume root. It observes only the chain above physicalDir; the
// caller decides whether to Observe physicalDir itself.
func (reader *Reader) Ancestors(physicalDir string) Cursor {
	physicalDir = normalizeGlobPath(physicalDir)
	id := reader.pathID(physicalDir)
	reader.mu.Lock()
	if cursor, exists := reader.ancestors[id]; exists {
		reader.mu.Unlock()
		return cursor
	}
	reader.mu.Unlock()
	root := reader.RootDirectory(physicalDir)
	chain := []string{physicalDir}
	for current := physicalDir; reader.pathID(current) != reader.pathID(root); {
		parent := parentDir(current)
		if parent == "" || parent == current {
			break
		}
		chain = append(chain, parent)
		current = parent
	}
	cursor := reader.newRoot(chain[len(chain)-1])
	for index := len(chain) - 1; index >= 0; index-- {
		if index < len(chain)-1 {
			cursor, _ = reader.Enter(cursor, chain[index])
		}
		if index > 0 {
			cursor = reader.Observe(cursor, chain[index])
		}
	}
	reader.mu.Lock()
	reader.ancestors[id] = cursor
	reader.mu.Unlock()
	return cursor
}

// RootDirectory locates a boundary without observing any .gitignore source.
// Config discovery uses this while independently searching for authored
// configuration above or outside the Git chain.
func (reader *Reader) RootDirectory(physicalDir string) string {
	current := normalizeGlobPath(physicalDir)
	for !reader.hasMarker(current) {
		parent := parentDir(current)
		if parent == "" || parent == current {
			break
		}
		current = parent
	}
	reader.newRoot(current)
	return current
}

// Enter checks the directory entry against the current repository's rules.
// The returned cursor describes the interior repository; blocked separately
// preserves the outer admission decision, which callers must honor before IO.
func (reader *Reader) Enter(parent Cursor, physicalDir string) (Cursor, bool) {
	physicalDir = normalizeGlobPath(physicalDir)
	next, blocked := reader.enterWithoutMarker(parent, physicalDir)
	if reader.hasMarker(physicalDir) {
		return reader.newRoot(physicalDir), blocked
	}
	return next, blocked
}

// EnterWithoutMarker evaluates the outer repository's rules and records any
// blocked directory entry without probing physicalDir/.git. Callers that admit
// physicalDir must call ResolveMarker or ResolveMarkerWithEntries before
// observing physicalDir's .gitignore or descending into its children.
func (reader *Reader) EnterWithoutMarker(parent Cursor, physicalDir string) (Cursor, bool) {
	return reader.enterWithoutMarker(parent, normalizeGlobPath(physicalDir))
}

func (reader *Reader) enterWithoutMarker(parent Cursor, physicalDir string) (Cursor, bool) {
	next, blocked := parent.Enter(physicalDir)
	if blocked {
		reader.mu.Lock()
		reader.blockedEntries[reader.pathID(physicalDir)] = physicalDir
		reader.mu.Unlock()
	}
	return next, blocked
}

// ResolveMarker promotes cursor to a fresh repository root when physicalDir
// contains a .git directory or file marker.
func (reader *Reader) ResolveMarker(cursor Cursor, physicalDir string) Cursor {
	physicalDir = normalizeGlobPath(physicalDir)
	if reader.hasMarker(physicalDir) {
		return reader.newRoot(physicalDir)
	}
	return cursor
}

// ResolveMarkerWithEntries promotes cursor to a fresh repository root when
// physicalDir contains a .git marker, reusing pre-fetched directory entries
// to avoid stat calls when the directory listing is complete.
func (reader *Reader) ResolveMarkerWithEntries(cursor Cursor, physicalDir string, entries hostfs.AccessibleDirectoryEntries) Cursor {
	physicalDir = normalizeGlobPath(physicalDir)
	if reader.hasMarkerWithEntries(physicalDir, entries) {
		return reader.newRoot(physicalDir)
	}
	return cursor
}

// Observe freezes local source availability, including a proven raw traversal
// block. Authored config negations never make a hidden Git source readable.
// Cursors come from this reader's frozen boundary walk, so one physical source
// always has the same repository-root coordinate, even on overlapping routes.
func (reader *Reader) Observe(cursor Cursor, physicalDir string) Cursor {
	return reader.observe(cursor, physicalDir, vfs.Entries{}, false)
}

// ObserveWithEntries behaves like Observe while reusing pre-fetched directory
// entries to skip ReadFile on directories proven not to contain a .gitignore.
func (reader *Reader) ObserveWithEntries(cursor Cursor, physicalDir string, entries hostfs.AccessibleDirectoryEntries) Cursor {
	return reader.observe(cursor, physicalDir, entries.Entries, HasUsableDirectoryEntries(entries))
}

func (reader *Reader) observe(cursor Cursor, physicalDir string, entries vfs.Entries, useEntries bool) Cursor {
	physicalDir = normalizeGlobPath(physicalDir)
	id := reader.pathID(physicalDir)

	entriesHaveGitignore := true
	if useEntries && cursor.SourceReachable() {
		entriesHaveGitignore = FindEntryName(entries.Files, ".gitignore", reader.useCaseSensitive)
	}

	reader.mu.Lock()
	reader.covered[id] = physicalDir
	if !cursor.SourceReachable() {
		reader.mu.Unlock()
		return cursor
	}
	entry, ok := reader.sources[id]
	if !ok {
		relative, within := cursor.relativeDir(physicalDir)
		if !within {
			reader.mu.Unlock()
			cursor.sourceReachable = false
			return cursor
		}
		if !entriesHaveGitignore {
			entry = sourceEntry{dir: physicalDir}
		} else {
			useCaseSensitive := reader.useCaseSensitive
			entry = sourceEntry{
				dir: physicalDir,
				load: sync.OnceValue(func() loadedSource {
					source := Source{Directory: physicalDir}
					var rule gitignorePruneRule
					if reader.fs != nil {
						if rooted, ok := tspath.TryRootedFilePathFromAbsolute(tspath.CombinePaths(physicalDir, ".gitignore")); ok {
							if content, exists := reader.fs.ReadFile(rooted); exists {
								source.Patterns = convertGitignoreToPatterns(content, relative)
								rule = compileGitignorePruneRule(source.Patterns, useCaseSensitive)
							}
						}
					}
					return loadedSource{source: source, rule: rule}
				}),
			}
		}
		reader.sources[id] = entry
	}
	reader.mu.Unlock()
	if entry.load == nil {
		return cursor
	}
	loaded := entry.load()
	if len(loaded.source.Patterns) == 0 {
		return cursor
	}
	if cursor.useCaseSensitive == reader.useCaseSensitive {
		return cursor.appendRule(loaded.rule)
	}
	return cursor.appendPatterns(loaded.source.Patterns)
}

// Snapshot returns detached, deterministically ordered data. Later reader
// observations cannot change an already compiled policy. It waits for source
// observations published at the snapshot boundary without holding the mutex.
func (reader *Reader) Snapshot() Snapshot {
	reader.mu.Lock()
	snapshot := Snapshot{UseCaseSensitive: reader.useCaseSensitive}
	for _, root := range reader.roots {
		snapshot.Roots = append(snapshot.Roots, root)
	}
	entries := make([]sourceEntry, 0, len(reader.sources))
	for _, entry := range reader.sources {
		entries = append(entries, entry)
	}
	for _, directory := range reader.covered {
		snapshot.CoveredDirectories = append(snapshot.CoveredDirectories, directory)
	}
	for _, directory := range reader.blockedEntries {
		snapshot.BlockedDirectoryEntries = append(snapshot.BlockedDirectoryEntries, directory)
	}
	reader.mu.Unlock()
	for _, entry := range entries {
		if entry.load == nil {
			snapshot.Sources = append(snapshot.Sources, Source{Directory: entry.dir})
			continue
		}
		source := entry.load().source
		source.Patterns = append([]Pattern(nil), source.Patterns...)
		snapshot.Sources = append(snapshot.Sources, source)
	}
	sort.Strings(snapshot.Roots)
	sort.Strings(snapshot.CoveredDirectories)
	sort.Strings(snapshot.BlockedDirectoryEntries)
	sort.Slice(snapshot.Sources, func(i, j int) bool { return snapshot.Sources[i].Directory < snapshot.Sources[j].Directory })
	return snapshot
}

// ParentDirectory stops at filesystem volume boundaries, including UNC shares.
func ParentDirectory(directory string) string { return parentDir(directory) }

// DirectoryPathID makes root spellings with or without a trailing slash share
// one identity while preserving filesystem and drive roots.
func DirectoryPathID(directory string, useCaseSensitive bool) tspath.PathKey {
	directory = normalizeGlobPath(directory)
	if directory != "/" && (len(directory) != 3 || directory[1] != ':') {
		directory = strings.TrimSuffix(directory, "/")
	}
	normalized := hostfs.NormalizeAbsoluteDrive(directory)
	cs := hostfs.CaseSensitivityFromBool(useCaseSensitive)
	if rooted, ok := tspath.TryRootedPathFromAbsolute(normalized); ok {
		return cs.PathKey(rooted)
	}
	return tspath.PathKey(cs.Canonicalize(normalized))
}
