//go:build !unix && !windows

package loader

import "github.com/microsoft/TypeScript/tsc/shim/vfs"

func osNativeStatIdentity(_ vfs.FileInfo) (statIdentity, bool) {
	return statIdentity{}, false
}
