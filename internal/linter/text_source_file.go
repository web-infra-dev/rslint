package linter

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
)

// textSourceFile is a lightweight ast.SourceFileLike backed only by raw
// source text — no AST, scope, or types. Plugin diagnostics and completed
// native observations use it to retain source frames independently of Program
// generations. Position conversion needs only Text() + ECMALineMap().
type textSourceFile struct {
	text       string
	hasLineMap bool
	lineOnce   sync.Once
	lineMap    []core.TextPos
}

func newTextSourceFile(text string) *textSourceFile {
	return &textSourceFile{text: text}
}

func newTextSourceFileWithLineMap(text string, lineMap []core.TextPos) *textSourceFile {
	return &textSourceFile{
		text:       text,
		hasLineMap: lineMap != nil,
		lineMap:    lineMap,
	}
}

// A source owns its text projection, with no reference back to the AST. This
// preserves exact-source identity across concurrent native/plugin producers
// without a long-lived map whose strong keys retain completed sources.
var diagnosticTextKey = ast.NewSourceFileDataKey[*textSourceFile]()

func diagnosticTextSource(source ast.SourceFileLike) ast.SourceFileLike {
	file, ok := source.(*ast.SourceFile)
	if !ok || file == nil {
		return source
	}
	return file.GetOrComputeData(diagnosticTextKey, func(file *ast.SourceFile) *textSourceFile {
		// Reuse the SourceFile's []core.TextPos line map (scalar slice with no
		// references back to the AST) so position formatting avoids recomputing
		// ECMALineStarts across detached diagnostic sources.
		return newTextSourceFileWithLineMap(file.Text(), file.ECMALineMap())
	})
}

func (f *textSourceFile) Text() string { return f.text }

func (f *textSourceFile) ECMALineMap() []core.TextPos {
	if f.hasLineMap {
		return f.lineMap
	}
	f.lineOnce.Do(func() {
		f.lineMap = core.ComputeECMALineStarts(f.text)
	})
	return f.lineMap
}
