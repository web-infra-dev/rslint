package program

import (
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// SnapshotDirStatsForTest exposes internal snapshotDirListing build/read
// counters for concurrency and scaling regression tests without widening the
// production API surface.
type SnapshotDirStatsForTest struct {
	FileCandidatesBuilds int32
	DirCandidatesBuilds  int32
	LiveDirReads         int32
}

// LookupSnapshotDirStatsForTest returns the internal candidate-build and
// live-ReadDir counters for dir inside a RootUniverse snapshot FS.
func LookupSnapshotDirStatsForTest(fsys vfs.FS, dir string) (SnapshotDirStatsForTest, bool) {
	snapFS, ok := fsys.(*rootUniverseSnapshotFS)
	if !ok {
		return SnapshotDirStatsForTest{}, false
	}
	dirPath := tspath.RootedDirectoryPathFromNormalized(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir)))
	listing, ok := snapFS.dirListings[snapFS.caseSensitivity.PathKey(dirPath.AsPath())]
	if !ok {
		return SnapshotDirStatsForTest{}, false
	}
	return SnapshotDirStatsForTest{
		FileCandidatesBuilds: listing.fileCandidatesBuilds.Load(),
		DirCandidatesBuilds:  listing.dirCandidatesBuilds.Load(),
		LiveDirReads:         listing.liveDirReads.Load(),
	}, true
}
