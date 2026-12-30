package utils

import (
	"unicode/utf8"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type lineColumnCursorFileKey struct{}

// LineCursorFor returns the per-file LineColumnCursor bound to ctx.SourceFile.
// Rules performing monotonic position lookups can share one cursor per file via
// ctx's FileCache, avoiding repeated binary searches and O(N^2) UTF-16 scans
// on long or minified lines. Contexts without a FileCache receive a fresh
// cursor bound to ctx.SourceFile.
func LineCursorFor(ctx rule.RuleContext) *LineColumnCursor {
	return rule.CachedByFile(ctx, lineColumnCursorFileKey{}, func() *LineColumnCursor {
		cursor := &LineColumnCursor{}
		cursor.Bind(ctx.SourceFile)
		return cursor
	})
}

// LineColumnCursor caches the active source file's ECMAScript line starts and a
// monotonic per-line byte-to-UTF-16 column cursor across consecutive position
// lookups in the same file, avoiding redundant binary searches and quadratic
// UTF-16 scans on long or minified lines.
//
// Returned line and character coordinates are 0-based, matching
// scanner.GetECMALineAndUTF16CharacterOfPosition.
type LineColumnCursor struct {
	hasFile      bool
	text         string
	lineMap      []core.TextPos
	lastLine     int
	lineBytePos  int
	lineUTF16Col int
}

// Bind associates the cursor with sourceFile if it differs from the currently
// bound file (compared by backing string pointer and length). Passing nil
// resets the cursor.
func (c *LineColumnCursor) Bind(sourceFile ast.SourceFileLike) {
	if sourceFile == nil {
		c.hasFile = false
		c.text = ""
		c.lineMap = nil
		c.lastLine = 0
		c.lineBytePos = 0
		c.lineUTF16Col = 0
		return
	}
	text := sourceFile.Text()
	if c.hasFile && len(text) == len(c.text) && (len(text) == 0 || unsafe.StringData(text) == unsafe.StringData(c.text)) {
		return
	}
	c.hasFile = true
	c.text = text
	c.lineMap = scanner.GetECMALineStarts(sourceFile)
	c.lastLine = 0
	if len(c.lineMap) > 0 {
		c.lineBytePos = int(c.lineMap[0])
	} else {
		c.lineBytePos = 0
	}
	c.lineUTF16Col = 0
}

func (c *LineColumnCursor) lineOf(pos int) (int, bool) {
	lineMap := c.lineMap
	n := len(lineMap)
	if n == 0 || pos < 0 || pos > len(c.text) {
		return 0, false
	}
	line := c.lastLine
	switch {
	case line < n && pos >= int(lineMap[line]) && (line+1 == n || pos < int(lineMap[line+1])):
	case line+1 < n && pos >= int(lineMap[line+1]) && (line+2 == n || pos < int(lineMap[line+2])):
		line++
		c.lastLine = line
		c.lineBytePos = int(lineMap[line])
		c.lineUTF16Col = 0
	default:
		line = scanner.ComputeLineOfPosition(lineMap, pos)
		if line < 0 || pos < int(lineMap[line]) {
			return 0, false
		}
		if line != c.lastLine {
			c.lastLine = line
			c.lineBytePos = int(lineMap[line])
			c.lineUTF16Col = 0
		}
	}
	return line, true
}

// Line returns the 0-based ECMAScript line number of byte offset pos in
// sourceFile without computing a UTF-16 column, matching
// scanner.ComputeLineOfPosition(sourceFile.ECMALineMap(), pos).
func (c *LineColumnCursor) Line(sourceFile ast.SourceFileLike, pos int) int {
	if sourceFile == nil {
		return 0
	}
	c.Bind(sourceFile)
	if line, ok := c.lineOf(pos); ok {
		return line
	}
	l, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(sourceFile, pos)
	return l
}

// LineAndUTF16Column returns the 0-based ECMAScript line and UTF-16 code-unit
// column of byte offset pos in sourceFile, matching
// scanner.GetECMALineAndUTF16CharacterOfPosition.
func (c *LineColumnCursor) LineAndUTF16Column(sourceFile ast.SourceFileLike, pos int) (int, int) {
	if sourceFile == nil {
		return 0, 0
	}
	c.Bind(sourceFile)
	line, ok := c.lineOf(pos)
	if !ok {
		l, col := scanner.GetECMALineAndUTF16CharacterOfPosition(sourceFile, pos)
		return l, int(col)
	}
	if pos == c.lineBytePos {
		return line, c.lineUTF16Col
	}
	if pos < len(c.text) && !utf8.RuneStart(c.text[pos]) {
		return line, int(core.UTF16Len(c.text[int(c.lineMap[line]):pos]))
	}
	if pos > c.lineBytePos {
		c.lineUTF16Col += int(core.UTF16Len(c.text[c.lineBytePos:pos]))
		c.lineBytePos = pos
		return line, c.lineUTF16Col
	}
	lineStart := int(c.lineMap[line])
	if c.lineBytePos-pos <= pos-lineStart {
		c.lineUTF16Col -= int(core.UTF16Len(c.text[pos:c.lineBytePos]))
	} else {
		c.lineUTF16Col = int(core.UTF16Len(c.text[lineStart:pos]))
	}
	c.lineBytePos = pos
	return line, c.lineUTF16Col
}
