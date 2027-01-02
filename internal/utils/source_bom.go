package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
)

// BOM is U+FEFF encoded in the UTF-8 strings rslint uses for source text.
const BOM = sourcebom.BOM

// BOMSource is implemented by a VFS layer that knows whether the text it hands
// out for a path began with a byte order mark.
type BOMSource = sourcebom.BOMSource

// SourceHasBOM supplies native rules with their boolean view of the source.
func SourceHasBOM(fileSystem vfs.FS, path string) bool {
	return sourcebom.SourceHasBOM(fileSystem, path)
}

// SourceFileHasBOM reports whether file's original source began with a Unicode
// byte order mark.
func SourceFileHasBOM(fileSystem vfs.FS, file *ast.SourceFile) bool {
	return sourcebom.SourceFileHasBOM(fileSystem, file)
}

// ReadSourceBOM asks the VFS layer that supplied the text, or probes the
// original file when its text came from disk.
func ReadSourceBOM(fileSystem vfs.FS, path string) (bool, error) {
	return sourcebom.ReadSourceBOM(fileSystem, path)
}

// RestoreSourceBOM reconstructs the complete source text after a VFS or parser
// has removed its encoding byte order mark.
func RestoreSourceBOM(fileSystem vfs.FS, path string, text string) (string, error) {
	return sourcebom.RestoreSourceBOM(fileSystem, path, text)
}
