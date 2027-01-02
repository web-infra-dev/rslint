package server

import (
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type lintDiagnosticProjection struct {
	diagnostics         []api.Diagnostic
	errorCount          int
	warningCount        int
	fixableErrorCount   int
	fixableWarningCount int
}

// diagnosticProjectionCursor caches the active file's line map plus monotonic
// byte->UTF-16 and per-line byte->UTF-16-column cursors across diagnostics on
// the same file. This avoids quadratic O(N*M) re-scans from byte 0 or line start
// when a file has many diagnostics or fixes while handling unsorted offsets
// safely with exact UTF-16 semantics.
type diagnosticProjectionCursor struct {
	utils.LineColumnCursor
	hasFile      bool
	text         string
	utf16BytePos int
	utf16Pos     int
}

func (c *diagnosticProjectionCursor) bind(sourceFile ast.SourceFileLike) string {
	text := sourceFile.Text()
	if c.hasFile && len(text) == len(c.text) && (len(text) == 0 || unsafe.StringData(text) == unsafe.StringData(c.text)) {
		return text
	}
	c.Bind(sourceFile)
	c.hasFile = true
	c.text = text
	c.utf16BytePos = 0
	c.utf16Pos = 0
	return text
}

func (c *diagnosticProjectionCursor) utf16Offset(byteOffset int) int {
	if byteOffset < 0 {
		return byteOffset
	}
	if byteOffset == 0 {
		return 0
	}
	if byteOffset >= len(c.text) {
		byteOffset = len(c.text)
	}
	if byteOffset == c.utf16BytePos {
		return c.utf16Pos
	}
	if byteOffset < len(c.text) && !utf8.RuneStart(c.text[byteOffset]) {
		return int(core.UTF16Len(c.text[:byteOffset]))
	}
	if byteOffset > c.utf16BytePos {
		c.utf16Pos += int(core.UTF16Len(c.text[c.utf16BytePos:byteOffset]))
		c.utf16BytePos = byteOffset
		return c.utf16Pos
	}
	if c.utf16BytePos-byteOffset <= byteOffset {
		c.utf16Pos -= int(core.UTF16Len(c.text[byteOffset:c.utf16BytePos]))
		c.utf16BytePos = byteOffset
		return c.utf16Pos
	}
	// Far jump back near start (e.g., top-of-file import edit while scanning near EOF):
	// compute from 0 directly without resetting the advanced monotonic cursor.
	return int(core.UTF16Len(c.text[:byteOffset]))
}

func projectLintDiagnostics(diagnostics []rule.RuleDiagnostic) lintDiagnosticProjection {
	projection := lintDiagnosticProjection{
		diagnostics: make([]api.Diagnostic, 0, len(diagnostics)),
	}
	var cursor diagnosticProjectionCursor
	for _, diagnostic := range diagnostics {
		projected := projectLintDiagnosticWithCursor(diagnostic, &cursor)
		projection.diagnostics = append(projection.diagnostics, projected)

		hasFix := len(projected.Fixes) > 0
		switch diagnostic.Severity {
		case rule.SeverityError:
			projection.errorCount++
			if hasFix {
				projection.fixableErrorCount++
			}
		case rule.SeverityWarning:
			projection.warningCount++
			if hasFix {
				projection.fixableWarningCount++
			}
		}
	}
	return projection
}

func projectLintDiagnosticWithCursor(diagnostic rule.RuleDiagnostic, cursor *diagnosticProjectionCursor) api.Diagnostic {
	text := cursor.bind(diagnostic.SourceFile)
	startLine, startColumn := cursor.LineAndUTF16Column(diagnostic.SourceFile, diagnostic.Range.Pos())
	endLine, endColumn := cursor.LineAndUTF16Column(diagnostic.SourceFile, diagnostic.Range.End())
	projected := api.Diagnostic{
		RuleName:  diagnostic.RuleName,
		MessageId: diagnostic.Message.Id,
		Message:   diagnostic.Message.Description,
		FilePath:  diagnostic.FilePath,
		Range: api.Range{
			Start: api.Position{Line: startLine + 1, Column: startColumn + 1},
			End:   api.Position{Line: endLine + 1, Column: endColumn + 1},
		},
		Severity: diagnostic.Severity.String(),
	}

	if diagnostic.FixesPtr != nil && len(*diagnostic.FixesPtr) > 0 {
		projected.Fixes = projectLintFixesWithCursor(text, *diagnostic.FixesPtr, cursor)
	}
	if diagnostic.Suggestions != nil && len(*diagnostic.Suggestions) > 0 {
		suggestions := make([]api.Suggestion, 0, len(*diagnostic.Suggestions))
		for _, suggestion := range *diagnostic.Suggestions {
			projectedFixes := projectLintFixesWithCursor(text, suggestion.FixesArr, cursor)
			if len(projectedFixes) == 0 {
				continue
			}
			suggestions = append(suggestions, api.Suggestion{
				MessageId: suggestion.Message.Id,
				Message:   suggestion.Message.Description,
				Data:      suggestion.Message.Data,
				Fixes:     projectedFixes,
			})
		}
		if len(suggestions) > 0 {
			projected.Suggestions = suggestions
		}
	}
	return projected
}

// projectLintFixes projects a diagnostic or suggestion's edits into ESLint's
// single merged flat UTF-16 fix, filling gaps from the exact BOM-free source
// text that was linted. Ordering and range validation are shared with
// engine.ApplyRuleFixes via linter.NormalizeRuleFixes so preview and autofix
// agree on tie-breaking and invalid/past-EOF edits.
func projectLintFixes(text string, fixes []rule.RuleFix) []api.Fix {
	return projectLintFixesWithCursor(text, fixes, nil)
}

func projectLintFixesWithCursor(text string, fixes []rule.RuleFix, cursor *diagnosticProjectionCursor) []api.Fix {
	normalized, ok := linter.NormalizeRuleFixes(text, fixes)
	if !ok {
		return nil
	}
	toUTF16 := func(offset int) int {
		if cursor != nil {
			return cursor.utf16Offset(offset)
		}
		return byteOffsetToUTF16(text, offset)
	}
	if len(normalized) == 1 {
		fix := normalized[0]
		startByte, endByte := fix.Range.Pos(), fix.Range.End()
		startUTF16 := toUTF16(startByte)
		var endUTF16 int
		switch {
		case endByte == startByte:
			endUTF16 = startUTF16
		case startByte >= 0 && cursor != nil && cursor.utf16BytePos == startByte:
			endUTF16 = cursor.utf16Offset(endByte)
		case startByte >= 0:
			endUTF16 = startUTF16 + int(core.UTF16Len(text[startByte:endByte]))
		default:
			endUTF16 = toUTF16(endByte)
		}
		return []api.Fix{{
			Text:     fix.Text,
			StartPos: startUTF16,
			EndPos:   endUTF16,
		}}
	}

	startByte := normalized[0].Range.Pos()
	lastByte := startByte
	var merged strings.Builder
	for _, fix := range normalized {
		pos := fix.Range.Pos()
		gapStart := max(lastByte, 0)
		gapEnd := max(pos, gapStart)
		merged.WriteString(text[gapStart:gapEnd])
		merged.WriteString(fix.Text)
		lastByte = fix.Range.End()
	}

	// Endpoints are non-decreasing, so advance once from startByte to lastByte.
	startUTF16 := toUTF16(startByte)
	var endUTF16 int
	switch {
	case lastByte == startByte:
		endUTF16 = startUTF16
	case startByte >= 0 && cursor != nil && cursor.utf16BytePos == startByte:
		endUTF16 = cursor.utf16Offset(lastByte)
	case startByte >= 0:
		endUTF16 = startUTF16 + int(core.UTF16Len(text[startByte:lastByte]))
	default:
		endUTF16 = toUTF16(lastByte)
	}

	return []api.Fix{{
		Text:     merged.String(),
		StartPos: startUTF16,
		EndPos:   endUTF16,
	}}
}

// byteOffsetToUTF16 converts a byte offset within text to a flat UTF-16 code
// unit offset, the unit ESLint uses for fix and suggestion ranges. Diagnostic
// line and column positions instead count UTF-16 units from the line start.
func byteOffsetToUTF16(text string, byteOffset int) int {
	if byteOffset < 0 {
		// ESLint uses [-1, 0] to remove a byte order mark. The negative offset
		// is meaningful as-is and has no prefix text to measure.
		return byteOffset
	}
	if byteOffset == 0 {
		return 0
	}
	if byteOffset >= len(text) {
		return int(core.UTF16Len(text))
	}
	return int(core.UTF16Len(text[:byteOffset]))
}
