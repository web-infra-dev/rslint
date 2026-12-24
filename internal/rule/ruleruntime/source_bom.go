package ruleruntime

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var _ rule.SourceBOMBackend = (*SourceBOM)(nil)

// SourceBOM lazily answers whether one file's source text began with a Unicode
// byte order mark. The text a rule sees never contains the mark — see
// [utils.BOMSource] — so this is the only witness, and answering costs a read
// of the file's own bytes whenever the text came off disk without a BOM-aware
// VFS. One store per file is shared by every rule on it, and a file no rule
// asks about pays nothing.
type SourceBOM struct {
	fs       vfs.FS
	file     *ast.SourceFile
	path     string
	once     sync.Once
	observed bool
	has      bool
}

// NewSourceBOM returns the store for one file. A nil file system yields a
// store that answers false, which is what a context with no program has to
// say.
func NewSourceBOM(fileSystem vfs.FS, path string) *rule.SourceBOM {
	return rule.WrapSourceBOM(&SourceBOM{fs: fileSystem, path: path})
}

// NewSourceBOMForFile returns the store for one parsed source file. When
// fileSystem does not implement [utils.BOMSource], forwarding the parsed file
// lets [utils.SourceFileHasBOM] avoid reopening unchanged, unmarked ASCII disk
// files while still recording the BOM observation.
func NewSourceBOMForFile(fileSystem vfs.FS, file *ast.SourceFile) *rule.SourceBOM {
	return rule.WrapSourceBOM(&SourceBOM{fs: fileSystem, file: file})
}

// Observed reports whether Value was ever queried on this store. Stores belong
// to one serial lintFile pass, so reading Observed after lintFile finishes is
// synchronization-free.
func (s *SourceBOM) Observed() bool {
	return s != nil && s.observed
}

// Value reports whether the file's source text began with a byte order mark.
func (s *SourceBOM) Value() bool {
	if s == nil || s.fs == nil {
		return false
	}
	s.once.Do(func() {
		s.observed = true
		if s.file != nil {
			s.has = utils.SourceFileHasBOM(s.fs, s.file)
			return
		}
		s.has = utils.SourceHasBOM(s.fs, s.path)
	})
	return s.has
}
