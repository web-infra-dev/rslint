package main

import (
	"context"
	"fmt"
	"io"
	"unicode/utf8"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/output"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type cancellationAwareWriter struct {
	ctx context.Context
	dst io.Writer
}

func (w cancellationAwareWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.dst.Write(p)
}

// renderLintReport keeps cancellation policy in the command layer while the
// output package remains responsible only for presentation. Besides checking
// before rendering starts, the writer check prevents a cancellation observed
// after diagnostics flush from being followed by a completed status.
func renderLintReport(
	ctx context.Context,
	dst io.Writer,
	report output.Report,
	options output.Options,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return output.Render(cancellationAwareWriter{ctx: ctx, dst: dst}, report, options)
}

type lintReportInput struct {
	Mode               output.Mode
	Diagnostics        []rule.RuleDiagnostic
	Summary            *output.Summary
	MaxWarnings        int
	Failed             bool
	IncludeSource      bool
	Quiet              bool
	ConsumeDiagnostics bool
}

// assembleLintReport is the command-owned projection from completed linter
// diagnostics to the presentation contract. It performs no filesystem or
// Program queries: every run-level fact must already be frozen by its owner.
func assembleLintReport(input lintReportInput) (output.Report, error) {
	var diagnostics []output.Diagnostic
	if len(input.Diagnostics) > 0 {
		diagnostics = make([]output.Diagnostic, len(input.Diagnostics))
	}
	var (
		sourceCursor     lintReportSourceCursor
		sourceCursorUsed *lintReportSourceCursor
		posCursor        lintReportPositionCursor
	)
	if input.IncludeSource {
		sourceCursorUsed = &sourceCursor
	}
	counts := output.Counts{}
	for index := range input.Diagnostics {
		diagnostic := &input.Diagnostics[index]
		diagSourceCursor := sourceCursorUsed
		if input.Quiet && diagnostic.Severity != rule.SeverityError {
			diagSourceCursor = nil
		}
		projected, err := projectLintReportDiagnostic(diagnostic, diagSourceCursor, &posCursor)
		if err != nil {
			return output.Report{}, err
		}
		typeScriptOrigin, err := lintReportDiagnosticHasTypeScriptOrigin(diagnostic.Origin)
		if err != nil {
			return output.Report{}, fmt.Errorf(
				"diagnostic %q for %q: %w",
				diagnostic.RuleName,
				diagnostic.FilePath,
				err,
			)
		}
		if input.ConsumeDiagnostics {
			*diagnostic = rule.RuleDiagnostic{}
		}
		diagnostics[index] = projected
		switch projected.Severity {
		case output.SeverityError:
			counts.Errors++
			if input.Mode != output.ModeLint && typeScriptOrigin {
				counts.TypeErrors++
			}
		case output.SeverityWarning:
			counts.Warnings++
		}
	}
	counts.LintErrors = counts.Errors - counts.TypeErrors
	outcome := lintReportOutcome(counts, input.MaxWarnings)
	if input.Failed && outcome.Kind == output.OutcomePassed {
		outcome.Kind = output.OutcomeFailed
	}
	return output.NewReportFromOwnedDiagnostics(input.Mode, diagnostics, counts, input.Summary, outcome), nil
}

// lintReportSourceCursor reuses the projected DiagnosticSource across
// consecutive diagnostics for the same file and source text. CLI diagnostics
// are sorted by FilePath before report assembly, so keeping only the active
// file on the stack avoids allocating and retaining a per-file map.
type lintReportSourceCursor struct {
	lastFilePath string
	lastText     string
	lastSource   *output.DiagnosticSource
}

func (c *lintReportSourceCursor) resolve(
	diagnostic *rule.RuleDiagnostic,
	text string,
) (*output.DiagnosticSource, error) {
	if c.lastSource != nil && diagnostic.FilePath == c.lastFilePath && text == c.lastText {
		return c.lastSource, nil
	}
	compilerLineStarts := scanner.GetECMALineStarts(diagnostic.SourceFile)
	projectedSource, err := output.NewDiagnosticSource(text, compilerLineStarts)
	if err != nil {
		return nil, fmt.Errorf(
			"diagnostic %q for %q has invalid source metadata: %w",
			diagnostic.RuleName,
			diagnostic.FilePath,
			err,
		)
	}
	c.lastFilePath = diagnostic.FilePath
	c.lastText = text
	c.lastSource = projectedSource
	return projectedSource, nil
}

// lintReportPositionCursor caches the active file's line starts and a
// monotonic per-line byte->UTF-16 column cursor across diagnostics in the same
// file, eliminating redundant dual GetECMALineAndUTF16CharacterOfPosition scans
// and quadratic rescanning on long/minified lines.
type lintReportPositionCursor struct {
	hasFile      bool
	text         string
	lineMap      []core.TextPos
	lastLine     int
	lineBytePos  int
	lineUTF16Col int
}

func (c *lintReportPositionCursor) bind(sourceFile ast.SourceFileLike, text string) {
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

func (c *lintReportPositionCursor) lineAndUTF16Column(sourceFile ast.SourceFileLike, pos int) (int, int) {
	lineMap := c.lineMap
	n := len(lineMap)
	if n == 0 || pos < 0 || pos > len(c.text) {
		line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(sourceFile, pos)
		return line, int(col)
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
			l, col := scanner.GetECMALineAndUTF16CharacterOfPosition(sourceFile, pos)
			return l, int(col)
		}
		if line != c.lastLine {
			c.lastLine = line
			c.lineBytePos = int(lineMap[line])
			c.lineUTF16Col = 0
		}
	}
	if pos == c.lineBytePos {
		return line, c.lineUTF16Col
	}
	if pos < len(c.text) && !utf8.RuneStart(c.text[pos]) {
		return line, int(core.UTF16Len(c.text[int(lineMap[line]):pos]))
	}
	if pos > c.lineBytePos {
		c.lineUTF16Col += int(core.UTF16Len(c.text[c.lineBytePos:pos]))
		c.lineBytePos = pos
		return line, c.lineUTF16Col
	}
	lineStart := int(lineMap[line])
	if c.lineBytePos-pos <= pos-lineStart {
		c.lineUTF16Col -= int(core.UTF16Len(c.text[pos:c.lineBytePos]))
	} else {
		c.lineUTF16Col = int(core.UTF16Len(c.text[lineStart:pos]))
	}
	c.lineBytePos = pos
	return line, c.lineUTF16Col
}

func projectLintReportDiagnostic(
	diagnostic *rule.RuleDiagnostic,
	sourceCursor *lintReportSourceCursor,
	posCursor *lintReportPositionCursor,
) (output.Diagnostic, error) {
	if diagnostic.SourceFile == nil {
		return output.Diagnostic{}, fmt.Errorf(
			"diagnostic %q for %q has no source file",
			diagnostic.RuleName,
			diagnostic.FilePath,
		)
	}
	start, end := diagnostic.Range.Pos(), diagnostic.Range.End()
	text := diagnostic.SourceFile.Text()
	if start < 0 || end < start || end > len(text) {
		return output.Diagnostic{}, fmt.Errorf(
			"diagnostic %q for %q has invalid range [%d,%d) for source length %d",
			diagnostic.RuleName,
			diagnostic.FilePath,
			start,
			end,
			len(text),
		)
	}
	severity, err := projectLintReportSeverity(diagnostic.Severity)
	if err != nil {
		return output.Diagnostic{}, fmt.Errorf(
			"diagnostic %q for %q: %w",
			diagnostic.RuleName,
			diagnostic.FilePath,
			err,
		)
	}
	posCursor.bind(diagnostic.SourceFile, text)
	startLine, startColumn := posCursor.lineAndUTF16Column(diagnostic.SourceFile, start)
	endLine, endColumn := posCursor.lineAndUTF16Column(diagnostic.SourceFile, end)
	var projectedSource *output.DiagnosticSource
	if sourceCursor != nil {
		projectedSource, err = sourceCursor.resolve(diagnostic, text)
		if err != nil {
			return output.Diagnostic{}, err
		}
	}
	return output.Diagnostic{
		FilePath:     diagnostic.FilePath,
		RuleName:     diagnostic.RuleName,
		Message:      diagnostic.Message.Description,
		Range:        output.TextRange{Start: start, End: end},
		Start:        output.Position{Line: startLine, Column: startColumn},
		End:          output.Position{Line: endLine, Column: endColumn},
		Source:       projectedSource,
		Severity:     severity,
		PreFormatted: diagnostic.PreFormatted,
	}, nil
}

func lintReportDiagnosticHasTypeScriptOrigin(origin rule.DiagnosticOrigin) (bool, error) {
	switch origin {
	case rule.DiagnosticOriginLint, rule.DiagnosticOriginPluginFailure:
		return false, nil
	case rule.DiagnosticOriginTypeScript:
		return true, nil
	default:
		return false, fmt.Errorf("invalid diagnostic origin %d", origin)
	}
}

func projectLintReportSeverity(severity rule.DiagnosticSeverity) (output.Severity, error) {
	switch severity {
	case rule.SeverityError:
		return output.SeverityError, nil
	case rule.SeverityWarning:
		return output.SeverityWarning, nil
	case rule.SeverityOff:
		return output.SeverityOff, nil
	default:
		return output.SeverityOff, fmt.Errorf("invalid diagnostic severity %d", severity)
	}
}

func projectLintRuleTimings(timings map[string]linter.RuleTiming) map[string]output.RuleTiming {
	projected := make(map[string]output.RuleTiming, len(timings))
	for name, timing := range timings {
		projected[name] = output.RuleTiming{
			Kind:  timing.Kind,
			Time:  timing.Time,
			Files: timing.Files,
		}
	}
	return projected
}

// lintReportOutcome is the command-owned exit policy. The returned value is
// also passed to the output renderer so the status line and exit code consume
// one decision.
func lintReportOutcome(counts output.Counts, maxWarnings int) output.Outcome {
	switch {
	case counts.Errors > 0:
		return output.Outcome{Kind: output.OutcomeDiagnosticsFailed}
	case maxWarnings >= 0 && counts.Warnings > maxWarnings:
		return output.Outcome{
			Kind:         output.OutcomeWarningLimitExceeded,
			WarningLimit: maxWarnings,
		}
	default:
		return output.Outcome{Kind: output.OutcomePassed}
	}
}

// lintReportFileCount returns the user-visible number of distinct files. Lint
// targets and compiler roots describe different phases, so combined mode uses
// their canonical union rather than either execution count or max(set sizes).
func lintReportFileCount(
	mode output.Mode,
	lintTargets []target.File,
	typeCheckedRootIDs []string,
) int {
	seen := make(map[string]struct{}, len(lintTargets)+len(typeCheckedRootIDs))
	if mode != output.ModeTypeCheckOnly {
		for _, lintTarget := range lintTargets {
			path := lintTarget.CanonicalPath
			if path == "" {
				path = lintTarget.Path
			}
			// A target.Plan has already frozen physical identity for this run.
			// Re-resolving it against the live filesystem here could make the
			// reported count disagree with the files the pipeline actually used.
			seen[rslintconfig.ExactPathID(path)] = struct{}{}
		}
	}
	if mode != output.ModeLint {
		for _, rootID := range typeCheckedRootIDs {
			seen[rootID] = struct{}{}
		}
	}
	return len(seen)
}
