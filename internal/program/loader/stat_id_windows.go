//go:build windows

package loader

import (
	"syscall"

	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

func osNativeStatIdentity(info vfs.FileInfo) (statIdentity, bool) {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || attr == nil {
		return statIdentity{}, false
	}
	return statIdentity{
		windowsInfo: unwrapEmbeddedFileInfo(info),
		winAttr: windowsAttrKey{
			uint64(attr.CreationTime.HighDateTime)<<32 | uint64(attr.CreationTime.LowDateTime),
			uint64(attr.FileSizeHigh)<<32 | uint64(attr.FileSizeLow),
		},
	}, true
}
