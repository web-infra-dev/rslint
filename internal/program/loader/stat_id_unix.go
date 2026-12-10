//go:build unix

package loader

import (
	"syscall"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

func osStatFileID(_ vfs.FS, _ tspath.RootedPath, info vfs.FileInfo) (statFileID, bool) {
	if info == nil {
		return statFileID{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return statFileID{}, false
	}
	return statFileID{
		dev: statUint64(st.Dev),
		ino: statUint64(st.Ino),
	}, true
}

func statUint64[T ~int32 | ~uint32 | ~int64 | ~uint64](v T) uint64 {
	return uint64(v)
}
