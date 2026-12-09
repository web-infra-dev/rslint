package main

import (
	"context"
	"fmt"
	"io"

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
	var sourceCache *lintReportSourceCache
	if input.IncludeSource {
		sourceCache = &lintReportSourceCache{
			byPath: make(map[string]lintReportSourceProjection),
		}
	}
	counts := output.Counts{}
	for index := range input.Diagnostics {
		diagnostic := &input.Diagnostics[index]
		projected, err := projectLintReportDiagnostic(diagnostic, sourceCache)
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

type lintReportSourceProjection struct {
	text   string
	source *output.DiagnosticSource
}

type lintReportSourceCache struct {
	lastFilePath string
	lastText     string
	lastSource   *output.DiagnosticSource
	byPath       map[string]lintReportSourceProjection
}

func (c *lintReportSourceCache) resolve(
	diagnostic *rule.RuleDiagnostic,
	text string,
) (*output.DiagnosticSource, error) {
	if c.lastSource != nil && diagnostic.FilePath == c.lastFilePath && text == c.lastText {
		return c.lastSource, nil
	}
	sourceProjection, cached := c.byPath[diagnostic.FilePath]
	var projectedSource *output.DiagnosticSource
	if !cached || sourceProjection.text != text {
		compilerLineStarts := scanner.GetECMALineStarts(diagnostic.SourceFile)
		var err error
		projectedSource, err = output.NewDiagnosticSource(text, compilerLineStarts)
		if err != nil {
			return nil, fmt.Errorf(
				"diagnostic %q for %q has invalid source metadata: %w",
				diagnostic.RuleName,
				diagnostic.FilePath,
				err,
			)
		}
		c.byPath[diagnostic.FilePath] = lintReportSourceProjection{
			text:   text,
			source: projectedSource,
		}
	} else {
		projectedSource = sourceProjection.source
	}
	c.lastFilePath = diagnostic.FilePath
	c.lastText = text
	c.lastSource = projectedSource
	return projectedSource, nil
}

func projectLintReportDiagnostic(
	diagnostic *rule.RuleDiagnostic,
	sourceCache *lintReportSourceCache,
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
	startLine, startColumn := scanner.GetECMALineAndUTF16CharacterOfPosition(diagnostic.SourceFile, start)
	endLine, endColumn := scanner.GetECMALineAndUTF16CharacterOfPosition(diagnostic.SourceFile, end)
	var projectedSource *output.DiagnosticSource
	if sourceCache != nil {
		projectedSource, err = sourceCache.resolve(diagnostic, text)
		if err != nil {
			return output.Diagnostic{}, err
		}
	}
	return output.Diagnostic{
		FilePath:     diagnostic.FilePath,
		RuleName:     diagnostic.RuleName,
		Message:      diagnostic.Message.Description,
		Range:        output.TextRange{Start: start, End: end},
		Start:        output.Position{Line: startLine, Column: int(startColumn)},
		End:          output.Position{Line: endLine, Column: int(endColumn)},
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
