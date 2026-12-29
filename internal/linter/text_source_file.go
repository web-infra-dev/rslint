package linter

import (
	"sync"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
)

// textSourceFile is a lightweight ast.SourceFileLike backed only by raw
// source text — no strong AST, scope, or type references. Plugin diagnostics
// and completed native observations use it to retain source frames
// independently of Program generations. Position conversion needs only Text() +
// ECMALineMap().
type textSourceFile struct {
	text     string
	source   weak.Pointer[ast.SourceFile]
	lineOnce sync.Once
	lineMap  []core.TextPos
}

func newTextSourceFile(text string) *textSourceFile {
	return &textSourceFile{text: text}
}

func newTextSourceFileFromSource(file *ast.SourceFile) *textSourceFile {
	return &textSourceFile{
		text:   file.Text(),
		source: weak.Make(file),
	}
}

// A source owns its text projection, with no strong reference back to the AST.
// This preserves exact-source identity across concurrent native/plugin
// producers without a long-lived map whose strong keys retain completed
// sources, and keeps line-map computation lazy until a diagnostic actually
// formats a position.
var diagnosticTextKey = ast.NewSourceFileDataKey[*textSourceFile]()

func diagnosticTextSource(source ast.SourceFileLike) ast.SourceFileLike {
	if _, ok := source.(*textSourceFile); ok {
		return source
	}
	file, ok := source.(*ast.SourceFile)
	if !ok || file == nil {
		return source
	}
	return file.GetOrComputeData(diagnosticTextKey, newTextSourceFileFromSource)
}

// diagnosticSourceDetacher caches the last converted (*ast.SourceFile ->
// *textSourceFile) mapping across consecutive diagnostics from the same file,
// avoiding per-diagnostic mutex acquisitions in SourceFile.GetOrComputeData.
// Not safe for concurrent use; callers own one instance per serial shard/loop.
type diagnosticSourceDetacher struct {
	lastSource *ast.SourceFile
	lastText   ast.SourceFileLike
}

func (d *diagnosticSourceDetacher) detach(source ast.SourceFileLike) ast.SourceFileLike {
	if _, ok := source.(*textSourceFile); ok {
		return source
	}
	file, ok := source.(*ast.SourceFile)
	if !ok || file == nil {
		return source
	}
	if file == d.lastSource {
		return d.lastText
	}
	text := file.GetOrComputeData(diagnosticTextKey, newTextSourceFileFromSource)
	d.lastSource = file
	d.lastText = text
	return text
}

func (d *diagnosticSourceDetacher) reset() {
	d.lastSource = nil
	d.lastText = nil
}

func (f *textSourceFile) Text() string { return f.text }

func (f *textSourceFile) ECMALineMap() []core.TextPos {
	f.lineOnce.Do(func() {
		// Reuse the SourceFile's []core.TextPos line map (a scalar slice with
		// no references back to the AST) if the SourceFile is still live; once
		// collected, compute it lazily from f.text.
		if sf := f.source.Value(); sf != nil {
			f.lineMap = sf.ECMALineMap()
		} else {
			f.lineMap = core.ComputeECMALineStarts(f.text)
		}
		f.source = weak.Pointer[ast.SourceFile]{}
	})
	return f.lineMap
}
