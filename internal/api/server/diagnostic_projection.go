package server

import (
	"cmp"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type lintDiagnosticProjection struct {
	diagnostics         []api.Diagnostic
	errorCount          int
	warningCount        int
	fixableErrorCount   int
	fixableWarningCount int
}

func projectLintDiagnostics(diagnostics []rule.RuleDiagnostic) lintDiagnosticProjection {
	projection := lintDiagnosticProjection{
		diagnostics: make([]api.Diagnostic, 0, len(diagnostics)),
	}
	for _, diagnostic := range diagnostics {
		projected := projectLintDiagnostic(diagnostic)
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

func projectLintDiagnostic(diagnostic rule.RuleDiagnostic) api.Diagnostic {
	startLine, startColumn := scanner.GetECMALineAndUTF16CharacterOfPosition(
		diagnostic.SourceFile,
		diagnostic.Range.Pos(),
	)
	endLine, endColumn := scanner.GetECMALineAndUTF16CharacterOfPosition(
		diagnostic.SourceFile,
		diagnostic.Range.End(),
	)
	projected := api.Diagnostic{
		RuleName:  diagnostic.RuleName,
		MessageId: diagnostic.Message.Id,
		Message:   diagnostic.Message.Description,
		FilePath:  diagnostic.FilePath,
		Range: api.Range{
			Start: api.Position{Line: startLine + 1, Column: int(startColumn) + 1},
			End:   api.Position{Line: endLine + 1, Column: int(endColumn) + 1},
		},
		Severity: diagnostic.Severity.String(),
	}

	text := diagnostic.SourceFile.Text()
	if diagnostic.FixesPtr != nil && len(*diagnostic.FixesPtr) > 0 {
		projected.Fixes = projectLintFixes(text, *diagnostic.FixesPtr)
	}
	if diagnostic.Suggestions != nil && len(*diagnostic.Suggestions) > 0 {
		suggestions := make([]api.Suggestion, 0, len(*diagnostic.Suggestions))
		for _, suggestion := range *diagnostic.Suggestions {
			projectedFixes := projectLintFixes(text, suggestion.FixesArr)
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
// text that was linted. Edits with inverted, below-BOM (<-1), negative-end
// (including core.UndefinedTextRange() = [-1, -1]), or overlapping byte ranges
// are dropped (returning nil) rather than emitting corrupt text.
func projectLintFixes(text string, fixes []rule.RuleFix) []api.Fix {
	if len(fixes) == 0 {
		return nil
	}
	if len(fixes) == 1 {
		fix := fixes[0]
		if fix.Range.Pos() < -1 || fix.Range.End() < 0 || fix.Range.Pos() > fix.Range.End() {
			return nil
		}
		return []api.Fix{{
			Text:     fix.Text,
			StartPos: byteOffsetToUTF16(text, fix.Range.Pos()),
			EndPos:   byteOffsetToUTF16(text, fix.Range.End()),
		}}
	}

	sorted := slices.Clone(fixes)
	slices.SortStableFunc(sorted, func(a, b rule.RuleFix) int {
		if posCmp := cmp.Compare(a.Range.Pos(), b.Range.Pos()); posCmp != 0 {
			return posCmp
		}
		return cmp.Compare(a.Range.End(), b.Range.End())
	})

	startByte := sorted[0].Range.Pos()
	lastByte := startByte
	var merged strings.Builder
	for _, fix := range sorted {
		pos := fix.Range.Pos()
		end := fix.Range.End()
		if pos < -1 || end < 0 || pos > end || pos < lastByte {
			return nil
		}
		gapStart := min(max(lastByte, 0), len(text))
		gapEnd := min(max(pos, gapStart), len(text))
		merged.WriteString(text[gapStart:gapEnd])
		merged.WriteString(fix.Text)
		lastByte = end
	}

	return []api.Fix{{
		Text:     merged.String(),
		StartPos: byteOffsetToUTF16(text, startByte),
		EndPos:   byteOffsetToUTF16(text, lastByte),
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
