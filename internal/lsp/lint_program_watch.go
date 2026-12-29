package lsp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/nativepath"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/trackingvfs"

	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// lintTrackingFS keeps the CompilerHost stable while swapping the upstream
// tracking wrapper after each Program generation.
type lintTrackingFS struct {
	*trackingvfs.FS
	failedLookups *collections.SyncSet[string]
}

var (
	_ hostfs.AccessibleDirectoryEntriesFS = (*lintTrackingFS)(nil)
	_ hostfs.OverlayManifestFS            = (*lintTrackingFS)(nil)
)

func (fs *lintTrackingFS) HasOverlayPackageJSON(probe hostfs.OverlayManifestProbe) bool {
	return fs != nil && fs.FS != nil && probe.Has(fs.Inner)
}

type lintProgramLookups struct {
	seenFiles     []string
	failedLookups []string
}

func newLintTrackingFS(inner vfs.FS) *lintTrackingFS {
	fs := &lintTrackingFS{}
	fs.replace(inner)
	return fs
}

func (fs *lintTrackingFS) replace(inner vfs.FS) {
	fs.FS = &trackingvfs.FS{Inner: inner}
	fs.failedLookups = &collections.SyncSet[string]{}
}

func (fs *lintTrackingFS) reset() {
	fs.replace(fs.Inner)
}

func (fs *lintTrackingFS) drain() lintProgramLookups {
	tracker := fs.FS
	failedLookups := fs.failedLookups
	fs.reset()
	rawSeen := tracker.SeenFiles.ToSlice()
	seenFiles := make([]string, len(rawSeen))
	for i, path := range rawSeen {
		seenFiles[i] = path.AsString()
	}
	return lintProgramLookups{
		seenFiles:     seenFiles,
		failedLookups: failedLookups.ToSlice(),
	}
}

func (fs *lintTrackingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	content, ok := fs.FS.ReadFile(path)
	if !ok {
		fs.failedLookups.Add(path.AsString())
	}
	return content, ok
}

// Source metadata must come from the same editor layer as ReadFile.
func (fs *lintTrackingFS) ReadSourceBOM(path string) (bool, error) {
	fs.SeenFiles.Add(lspToRootedPath(path))
	return utils.ReadSourceBOM(fs.Inner, path)
}

func (fs *lintTrackingFS) FileExists(path tspath.RootedFilePath) bool {
	exists := fs.FS.FileExists(path)
	if !exists {
		fs.failedLookups.Add(path.AsString())
	}
	return exists
}

const lintProgramDirectoryWatchName = "__rslint_watch__"

func lintProgramDirectoryWatchInput(path string) string {
	return tspath.CombinePaths(path, lintProgramDirectoryWatchName)
}

func lintProgramDirectoryWatchRootedPath(path string) tspath.RootedPath {
	return lspToRootedPath(lintProgramDirectoryWatchInput(path))
}

// containsPath includes failed file probes and directory enumeration. Opening an
// unsaved dependency can satisfy a previous miss without any disk notification.
func (lookups lintProgramLookups) containsPath(fileName string, fs vfs.FS) bool {
	if fileName == "" {
		return false
	}
	path := lintProgramLexicalPathID(fileName, fs)
	for _, name := range lookups.seenFiles {
		if path == lintProgramLexicalPathID(name, fs) {
			return true
		}
		if tspath.GetBaseFileName(name) == lintProgramDirectoryWatchName {
			directory := lintProgramLexicalPathID(tspath.GetDirectoryPath(name), fs)
			if strings.HasPrefix(string(path), strings.TrimSuffix(string(directory), "/")+"/") {
				return true
			}
		}
	}
	return false
}

func (fs *lintTrackingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	exists := fs.Inner.DirectoryExists(path)
	if !exists {
		fs.failedLookups.Add(path.AsString())
		fs.SeenFiles.Add(lintProgramDirectoryWatchRootedPath(path.AsString()))
	}
	return exists
}

func (fs *lintTrackingFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	fs.SeenFiles.Add(lintProgramDirectoryWatchRootedPath(path.AsString()))
	return fs.Inner.GetAccessibleEntries(path)
}

func (fs *lintTrackingFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	fs.SeenFiles.Add(lintProgramDirectoryWatchRootedPath(path.AsString()))
	return hostfs.GetAccessibleEntriesWithCompleteness(fs.Inner, path)
}

func isDiskPathRoot(path string) bool {
	rootLength := tspath.GetEncodedRootLength(path)
	return rootLength > 0 && rootLength == len(path)
}

func (fs *lintTrackingFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	info := fs.Inner.Stat(path)
	if info != nil && info.IsDir() {
		if !isDiskPathRoot(path.AsString()) {
			fs.SeenFiles.Add(lintProgramDirectoryWatchRootedPath(path.AsString()))
		}
	} else {
		fs.SeenFiles.Add(path)
		if info == nil {
			fs.failedLookups.Add(path.AsString())
		}
	}
	return info
}

func (fs *lintTrackingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	realPath := fs.Inner.Realpath(path)
	if fs.Inner.DirectoryExists(tspath.RootedDirectoryPathFromPath(path)) {
		if !isDiskPathRoot(path.AsString()) {
			fs.SeenFiles.Add(lintProgramDirectoryWatchRootedPath(path.AsString()))
		}
		if realPath != "" && !isDiskPathRoot(realPath.AsString()) {
			fs.SeenFiles.Add(lintProgramDirectoryWatchRootedPath(realPath.AsString()))
		}
	} else {
		fs.SeenFiles.Add(path)
		if realPath != "" {
			fs.SeenFiles.Add(realPath)
		}
	}
	return realPath
}

// lintProgramCoverage maps standalone compiler reads through tsgo's own
// resolution watcher policy. It contains no Program lifecycle state.
type lintProgramCoverage struct {
	server                 *Server
	watchFiles             func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error
	coveredWatchers        map[string]struct{}
	relativePatternSupport bool
	disabled               bool
	nextWatcherID          uint64
}

func newLintProgramCoverage(server *Server) *lintProgramCoverage {
	relativePatternSupport := false
	if server.initializeParams != nil {
		capabilities := server.initializeParams.Capabilities
		if capabilities != nil &&
			capabilities.Workspace != nil &&
			capabilities.Workspace.DidChangeWatchedFiles != nil {
			relativePatternSupport = ptrIsTrue(
				capabilities.Workspace.DidChangeWatchedFiles.RelativePatternSupport,
			)
		}
	}
	return &lintProgramCoverage{
		server:                 server,
		watchFiles:             server.WatchFiles,
		coveredWatchers:        make(map[string]struct{}),
		relativePatternSupport: relativePatternSupport,
	}
}

// prepareProgram covers predictable module lookup locations before the first
// source read. Keep using the resolution mapper: ancestors need node_modules
// watchers, never recursive watchers for the ancestor directories themselves.
// Dependencies discovered outside this coverage still use the rebuild retry.
func (c *lintProgramCoverage) prepareProgram(ctx context.Context, currentDirectory string) {
	var inputs []string
	tspath.ForEachAncestorDirectory(currentDirectory, func(directory string) (bool, bool) {
		inputs = append(inputs, lintProgramDirectoryWatchInput(tspath.CombinePaths(directory, "node_modules")))
		return false, false
	})
	if c.server.defaultLibraryPath != "" {
		inputs = append(inputs, lintProgramDirectoryWatchInput(c.server.defaultLibraryPath))
	}
	// This is speculative coverage. ensure records only acknowledged watches;
	// the normal post-build check still covers every actual read on failure.
	_, _, _ = c.ensure(ctx, inputs, currentDirectory)
}

func (c *lintProgramCoverage) ensure(
	ctx context.Context,
	seenFiles []string,
	currentDirectory string,
) (added bool, safe bool, err error) {
	if len(seenFiles) == 0 {
		return false, true, nil
	}
	if nativepath.IsNetworkPath(currentDirectory) {
		return false, false, nil
	}

	inputs := &collections.SyncMap[tspath.PathKey, tspath.RootedFilePath]{}
	cs := c.server.fs.CaseSensitivity()
	currentDirectoryPath := hostfs.PathKey(currentDirectory, currentDirectory, cs)
	watchKind := lsproto.WatchKindCreate |
		lsproto.WatchKindChange |
		lsproto.WatchKindDelete
	exactWatchers := make([]*lsproto.FileSystemWatcher, 0)
	for _, fileName := range seenFiles {
		resolvedName := tspath.NormalizePath(fileName)
		if currentDirectory != "" && !tspath.IsRootedDiskPath(resolvedName) {
			if _, ok := tspath.TryRootedFilePathFromNormalized(resolvedName); !ok {
				resolvedName = tspath.ResolvePath(currentDirectory, fileName)
			}
		}
		if nativepath.IsNetworkPath(resolvedName) {
			return false, false, nil
		}
		rootedFile, ok := lspTryRootedFilePath(resolvedName)
		if !ok {
			continue
		}
		path := cs.PathKey(rootedFile.AsPath())
		if isDiskPathRoot(path.AsString()) {
			continue
		}
		// Module detection probes package.json through every ancestor. Keep
		// those probes exact so an ancestor at the volume root does not force a
		// recursive root watcher.
		if path.BaseName() == "package.json" &&
			path.Parent().ContainsPath(currentDirectoryPath) {
			watcher := fileSystemWatcher(
				rootedFile.Directory().AsString(),
				"package.json",
				c.relativePatternSupport,
			)
			watcher.Kind = &watchKind
			exactWatchers = append(exactWatchers, watcher)
			continue
		}
		inputs.Store(path, rootedFile)
	}

	toRootedDir := func(dir string) tspath.RootedDirectoryPath {
		if dir == "" {
			return ""
		}
		return tspath.RootedDirectoryPathFromPath(lspToRootedPath(dir))
	}
	mapPatterns := project.CreateResolutionLookupGlobMapper(
		toRootedDir(c.server.cwd),
		toRootedDir(c.server.defaultLibraryPath),
		toRootedDir(currentDirectory),
		cs,
	)
	watchers := project.NewWatchedFiles(
		"rslint standalone programs",
		watchKind,
		c.relativePatternSupport,
		mapPatterns,
	).Clone(inputs).Watchers()
	if len(watchers.IgnoredPaths) != 0 {
		return false, false, nil
	}

	candidates := exactWatchers
	for _, watcher := range watchers.WorkspaceWatchers {
		// A physical compiler path may lie outside the client's workspace URI
		// (for example /private/tmp versus /tmp). Absolute glob subscriptions
		// only filter existing workspace events; URI roots also watch aliases.
		directory := strings.TrimSuffix(*watcher.GlobPattern.Pattern, "/**/*")
		if c.relativePatternSupport && tspath.IsRootedDiskPath(directory) {
			watcher = fileSystemWatcher(directory, "**/*", true)
			watcher.Kind = &watchKind
		}
		candidates = append(candidates, watcher)
	}
	candidates = append(candidates, watchers.OutsideWorkspaceWatchers...)
	newWatchers := make([]*lsproto.FileSystemWatcher, 0, len(candidates))
	newKeys := make([]string, 0, len(candidates))
	for _, watcher := range candidates {
		key := lintProgramWatcherKey(watcher)
		if _, covered := c.coveredWatchers[key]; covered {
			continue
		}
		newWatchers = append(newWatchers, watcher)
		newKeys = append(newKeys, key)
	}
	if len(newWatchers) == 0 {
		return false, true, nil
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}

	// A failed attempt keeps its ID. WatchFiles removes any possibly installed
	// registration before retrying it, so cancellation cannot accumulate watches.
	watcherID := project.WatcherID(fmt.Sprintf(
		"rslint-standalone-program-%d",
		c.nextWatcherID+1,
	))
	watchCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := c.watchFiles(watchCtx, watcherID, newWatchers); err != nil {
		return false, false, err
	}
	c.nextWatcherID++
	for _, key := range newKeys {
		c.coveredWatchers[key] = struct{}{}
	}
	return true, true, nil
}

func lintProgramWatcherKey(watcher *lsproto.FileSystemWatcher) string {
	kind := lsproto.WatchKindCreate | lsproto.WatchKindChange | lsproto.WatchKindDelete
	if watcher.Kind != nil {
		kind = *watcher.Kind
	}
	return fmt.Sprintf("%d:%s", kind, project.FileSystemWatcherGlobString(watcher))
}
