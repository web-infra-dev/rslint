//go:build windows

package loader

import (
	"path/filepath"
	"syscall"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

func osStatFileID(fsys vfs.FS, path tspath.RootedPath, info vfs.FileInfo) (statFileID, bool) {
	if info == nil {
		return statFileID{}, false
	}
	if _, ok := info.Sys().(*syscall.Win32FileAttributeData); !ok {
		return statFileID{}, false
	}
	ioPath := statIOPath(fsys, path)
	if id, ok := windowsFileID(ioPath); ok {
		return id, true
	}
	if fsys != nil {
		if resolved := fsys.Realpath(path); resolved != "" && resolved != ioPath {
			if id, ok := windowsFileID(resolved); ok {
				return id, true
			}
		}
	}
	return statFileID{}, false
}

func windowsFileID(path tspath.RootedPath) (statFileID, bool) {
	native := filepath.FromSlash(path.AsString())
	pathPtr, err := syscall.UTF16PtrFromString(native)
	if err != nil {
		return statFileID{}, false
	}
	const shareMode = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	handle, err := syscall.CreateFile(
		pathPtr,
		0,
		shareMode,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return statFileID{}, false
	}
	defer func() {
		_ = syscall.CloseHandle(handle)
	}()
	var data syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &data); err != nil {
		return statFileID{}, false
	}
	return statFileID{
		dev: uint64(data.VolumeSerialNumber),
		ino: uint64(data.FileIndexHigh)<<32 | uint64(data.FileIndexLow),
	}, true
}
