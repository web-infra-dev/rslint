//go:build !unix && !windows

package loader

import (
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

func osStatFileID(_ vfs.FS, _ tspath.RootedPath, _ vfs.FileInfo) (statFileID, bool) {
	return statFileID{}, false
}
