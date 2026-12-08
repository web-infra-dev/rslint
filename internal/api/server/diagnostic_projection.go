package server

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/linter"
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
// text that was linted. Ordering and range validation are shared with
// linter.ApplyRuleFixes via linter.NormalizeRuleFixes so preview and autofix
// agree on tie-breaking and invalid/past-EOF edits.
func projectLintFixes(text string, fixes []rule.RuleFix) []api.Fix {
	normalized, ok := linter.NormalizeRuleFixes(len(text), fixes)
	if !ok {
		return nil
	}
	if len(normalized) == 1 {
		fix := normalized[0]
		startByte, endByte := fix.Range.Pos(), fix.Range.End()
		startUTF16 := byteOffsetToUTF16(text, startByte)
		var endUTF16 int
		switch {
		case endByte == startByte:
			endUTF16 = startUTF16
		case startByte >= 0:
			endUTF16 = startUTF16 + int(core.UTF16Len(text[startByte:endByte]))
		default:
			endUTF16 = byteOffsetToUTF16(text, endByte)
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
	startUTF16 := byteOffsetToUTF16(text, startByte)
	var endUTF16 int
	switch {
	case lastByte == startByte:
		endUTF16 = startUTF16
	case startByte >= 0:
		endUTF16 = startUTF16 + int(core.UTF16Len(text[startByte:lastByte]))
	default:
		endUTF16 = byteOffsetToUTF16(text, lastByte)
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
