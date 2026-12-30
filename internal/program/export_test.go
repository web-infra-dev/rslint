package program

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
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

// ECMAPrefixLineCursorResultForTest reports the computed 0-based lines and
// scan statistics for a sequence of cursor queries.
type ECMAPrefixLineCursorResultForTest struct {
	Lines             []int
	ScannedBytes      int
	FellBackToLineMap bool
}

// ECMAPrefixLineOfPositionsForTest runs ecmaPrefixLineCursor over positions in
// the supplied order so external tests can verify parity with
// scanner.GetECMALineOfPosition and linear scan bounds on monotonic and
// non-monotonic queries. When file is non-nil, backward queries reuse the
// file's cached ECMAScript line map just as resolveEdges does.
func ECMAPrefixLineOfPositionsForTest(file ast.SourceFileLike, text string, positions []int) ECMAPrefixLineCursorResultForTest {
	if file != nil && text == "" {
		text = file.Text()
	}
	cursor := ecmaPrefixLineCursor{file: file, text: text}
	lines := make([]int, len(positions))
	for i, pos := range positions {
		lines[i] = cursor.lineOfPosition(pos)
	}
	return ECMAPrefixLineCursorResultForTest{
		Lines:             lines,
		ScannedBytes:      cursor.scannedBytes,
		FellBackToLineMap: cursor.lineStarts != nil,
	}
}
