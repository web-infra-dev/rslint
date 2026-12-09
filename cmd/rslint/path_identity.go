package main

import (
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
)

// These live-filesystem helpers reconcile compiler-owned paths from TypeScript
// diagnostics. Frozen target/config paths use config.ExactPathID directly;
// Program-root projection belongs to the loader.
func authoritativeFilesystemPath(filePath string, fsys vfs.FS) string {
	filePath = tspath.NormalizePath(filePath)
	if fsys != nil {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := fsys.Realpath(rooted); realPath != "" {
				return tspath.NormalizePath(realPath.AsString())
			}
		}
	}
	return filePath
}

func canonicalFilesystemPathID(filePath string, fsys vfs.FS) string {
	return rslintconfig.ExactPathID(authoritativeFilesystemPath(filePath, fsys))
}
