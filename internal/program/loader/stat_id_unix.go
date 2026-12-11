//go:build unix

package loader

import (
	"syscall"

	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

func osNativeStatIdentity(info vfs.FileInfo) (statIdentity, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return statIdentity{}, false
	}
	return statIdentity{
		id: statFileID{
			kind: statIDNative,
			dev:  statUint64(st.Dev),
			ino:  statUint64(st.Ino),
		},
		hasID: true,
	}, true
}

func statUint64[T ~int32 | ~uint32 | ~int64 | ~uint64](v T) uint64 {
	return uint64(v)
}
