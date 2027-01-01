package output

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type defaultFormatter struct {
	colors colorScheme

	// These spans are fixed for the lifetime of one render.
	messageBar, frameHeading, frameHeadingEnd string
	lineLeft, lineRight, frameBottom          string

	numBuf      [24]byte
	lastLineBuf [24]byte
}

const (
	statusLabelWidth = 7
	spaceChunk       = "                                                                "
	dotChunk         = "................................................................"
)

func writeRepeated(w *bufio.Writer, chunk string, count int) {
	for count > len(chunk) {
		_, _ = w.WriteString(chunk)
		count -= len(chunk)
	}
	if count > 0 {
		_, _ = w.WriteString(chunk[:count])
	}
}

// RenderStart writes the interactive lifecycle prefix for the default format.
// Machine-readable formats intentionally remain diagnostics-only.
func RenderStart(dst io.Writer, mode Mode, options Options) error {
	if options.Format != FormatDefault {
		return nil
	}
	colors := newColorScheme(options.ColorEnabled)
	return renderStatusLine(dst, "start", colors.startText, startMessage(mode), "")
}

// RenderAbort writes a terminal status for a run that started but could not
// produce a complete report. Cancellation is filtered by the CLI and does not
// enter this presentation path.
func RenderAbort(dst io.Writer, mode Mode, startedAt time.Time, reason string, options Options) error {
	if options.Format != FormatDefault {
		return nil
	}
	colors := newColorScheme(options.ColorEnabled)
	message := fmt.Sprintf("%s failed in %s: %s", ongoingAction(mode), formatElapsed(time.Since(startedAt)), reason)
	return renderStatusLine(dst, "error", colors.errorText, message, "")
}

func (f *defaultFormatter) begin(w *bufio.Writer, _ Report, hasVisibleDiagnostics bool) error {
	if !hasVisibleDiagnostics {
		return nil
	}
	f.messageBar = f.colors.borderText.wrap("│")
	f.frameHeading = f.colors.borderText.wrap("╭─┴──────────(")
	f.frameHeadingEnd = f.colors.borderText.wrap(")─────")
	f.lineLeft = f.colors.borderText.wrap("│ ")
	f.lineRight = f.colors.borderText.wrap(" │")
	f.frameBottom = f.colors.borderText.wrap("╰────────────────────────────────")
	return w.WriteByte('\n')
}

func (f *defaultFormatter) finish(w *bufio.Writer, report Report) error {
	// Preserve the existing timing boundary: diagnostics are flushed to the
	// real destination before the completed-status duration is measured.
	if err := w.Flush(); err != nil {
		return err
	}
	elapsed := time.Duration(0)
	if !report.summary.StartedAt.IsZero() {
		elapsed = time.Since(report.summary.StartedAt)
	}
	renderSummary(w, report, elapsed, f.colors)
	return nil
}

func renderSummary(w *bufio.Writer, report Report, elapsed time.Duration, colors colorScheme) {
	if report.outcome.Kind == OutcomePassed && report.summary.Files == 0 && report.counts.Errors == 0 && report.counts.Warnings == 0 {
		message := fmt.Sprintf("%s in %s", emptyMessage(report.mode), formatElapsed(elapsed))
		_ = renderStatusLine(w, "success", colors.successText, message, "")
		return
	}

	subject := completedSubject(report.mode)
	fixes := ""
	if report.summary.FixedIssues > 0 {
		fixes = fmt.Sprintf(" after applying %d %s",
			report.summary.FixedIssues,
			pluralize(report.summary.FixedIssues, "fix", "fixes"),
		)
	}

	var label, message string
	var labelColor colorSpan
	switch report.outcome.Kind {
	case OutcomeDiagnosticsFailed:
		label = "error"
		labelColor = colors.errorText
		message = fmt.Sprintf("%s failed with %s%s in %s",
			subject,
			findingSummary(report, colors),
			fixes,
			formatElapsed(elapsed),
		)
	case OutcomeWarningLimitExceeded:
		label = "error"
		labelColor = colors.errorText
		message = fmt.Sprintf("%s failed%s in %s: %s %s exceeded the configured limit of %d",
			subject,
			fixes,
			formatElapsed(elapsed),
			colors.warnText.wrap(strconv.Itoa(report.counts.Warnings)),
			pluralize(report.counts.Warnings, "warning", "warnings"),
			report.outcome.WarningLimit,
		)
	case OutcomeFailed:
		label = "error"
		labelColor = colors.errorText
		message = fmt.Sprintf("%s failed%s in %s", subject, fixes, formatElapsed(elapsed))
	default:
		label = "success"
		labelColor = colors.successText
		warningSummary := ""
		if report.counts.Warnings > 0 {
			warningSummary = fmt.Sprintf(" with %s %s",
				colors.warnText.wrap(strconv.Itoa(report.counts.Warnings)),
				pluralize(report.counts.Warnings, "warning", "warnings"),
			)
		}
		message = fmt.Sprintf("%s passed%s%s in %s",
			subject,
			warningSummary,
			fixes,
			formatElapsed(elapsed),
		)
	}

	_ = renderStatusLine(w, label, labelColor, message, colors.dimText.wrap(summaryDetails(report)))
}

func renderStatusLine(
	w io.Writer,
	label string,
	labelColor colorSpan,
	message string,
	details string,
) error {
	padding := strings.Repeat(" ", statusLabelWidth-len(label)+1)
	if details == "" {
		_, err := fmt.Fprintf(w, "%s%s%s\n", labelColor.wrap(label), padding, message)
		return err
	}
	_, err := fmt.Fprintf(w, "%s%s%s %s\n", labelColor.wrap(label), padding, message, details)
	return err
}

func startMessage(mode Mode) string {
	switch mode {
	case ModeLintAndTypeCheck:
		return "Linting and type checking..."
	case ModeTypeCheckOnly:
		return "Type checking..."
	default:
		return "Linting..."
	}
}

func ongoingAction(mode Mode) string {
	switch mode {
	case ModeLintAndTypeCheck:
		return "Linting and type checking"
	case ModeTypeCheckOnly:
		return "Type checking"
	default:
		return "Linting"
	}
}

func completedSubject(mode Mode) string {
	switch mode {
	case ModeLintAndTypeCheck:
		return "Lint and type check"
	case ModeTypeCheckOnly:
		return "Type check"
	default:
		return "Lint"
	}
}

func emptyMessage(mode Mode) string {
	switch mode {
	case ModeLintAndTypeCheck:
		return "No files to lint or type check"
	case ModeTypeCheckOnly:
		return "No files to type check"
	default:
		return "No files to lint"
	}
}

func findingSummary(report Report, colors colorScheme) string {
	findings := make([]string, 0, 3)
	appendFinding := func(
		count int,
		singular string,
		plural string,
		countColor colorSpan,
	) {
		if count > 0 {
			findings = append(findings, fmt.Sprintf("%s %s",
				countColor.wrap(strconv.Itoa(count)),
				pluralize(count, singular, plural),
			))
		}
	}

	switch report.mode {
	case ModeLintAndTypeCheck:
		appendFinding(report.counts.LintErrors, "lint error", "lint errors", colors.errorText)
		appendFinding(report.counts.TypeErrors, "TypeScript error", "TypeScript errors", colors.errorText)
	case ModeTypeCheckOnly:
		appendFinding(report.counts.TypeErrors, "TypeScript error", "TypeScript errors", colors.errorText)
	default:
		appendFinding(report.counts.Errors, "error", "errors", colors.errorText)
	}
	appendFinding(report.counts.Warnings, "warning", "warnings", colors.warnText)

	switch len(findings) {
	case 0:
		return "no reported problems"
	case 1:
		return findings[0]
	case 2:
		return findings[0] + " and " + findings[1]
	default:
		return strings.Join(findings[:len(findings)-1], ", ") + ", and " + findings[len(findings)-1]
	}
}

func summaryDetails(report Report) string {
	details := []string{
		fmt.Sprintf("%d %s", report.summary.Files, pluralize(report.summary.Files, "file", "files")),
	}
	if report.mode != ModeTypeCheckOnly {
		details = append(details,
			fmt.Sprintf("%d %s", report.summary.Rules, pluralize(report.summary.Rules, "rule", "rules")),
		)
	}
	details = append(details,
		fmt.Sprintf("%d %s", report.summary.Threads, pluralize(report.summary.Threads, "thread", "threads")),
	)
	return "(" + strings.Join(details, ", ") + ")"
}

func formatElapsed(elapsed time.Duration) string {
	if elapsed < time.Millisecond {
		return "<1ms"
	}
	return elapsed.Round(time.Millisecond).String()
}

func pluralize(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

func (f *defaultFormatter) diagnostic(w *bufio.Writer, diagnostic *Diagnostic, relativePath string) error {
	colors := &f.colors
	diagnosticStart := diagnostic.Range.Start
	diagnosticEnd := diagnostic.Range.End
	diagnosticStartLine := diagnostic.Start.Line
	diagnosticStartColumn := diagnostic.Start.Column
	diagnosticEndLine := diagnostic.End.Line

	lineMap := diagnostic.Source.lineStarts
	text := diagnostic.Source.text

	codeboxStartLine := max(diagnosticStartLine-1, 0)
	codeboxEndLine := min(diagnosticEndLine+1, len(lineMap)-1)

	_ = w.WriteByte(' ')
	if colors.ruleName.prefix != "" {
		_, _ = w.WriteString(colors.ruleName.prefix)
	}
	_ = w.WriteByte(' ')
	_, _ = w.WriteString(diagnostic.RuleName)
	_ = w.WriteByte(' ')
	if colors.ruleName.suffix != "" {
		_, _ = w.WriteString(colors.ruleName.suffix)
	}
	_, _ = w.WriteString(" — ")

	severitySpan := colors.warnText
	if diagnostic.Severity == SeverityError {
		severitySpan = colors.errorText
	}
	if severitySpan.prefix != "" {
		_, _ = w.WriteString(severitySpan.prefix)
	}
	_ = w.WriteByte('[')
	_, _ = w.WriteString(diagnostic.Severity.String())
	_, _ = w.WriteString("] ")
	if severitySpan.suffix != "" {
		_, _ = w.WriteString(severitySpan.suffix)
	}

	remaining := diagnostic.Message
	for {
		nl := strings.IndexByte(remaining, '\n')
		if nl < 0 {
			_, _ = w.WriteString(remaining)
			break
		}
		_, _ = w.WriteString(remaining[:nl+1])
		remaining = remaining[nl+1:]
		if diagnostic.PreFormatted {
			_, _ = w.WriteString("  ")
		} else {
			_, _ = w.WriteString("    ")
			_, _ = w.WriteString(f.messageBar)
			writeRepeated(w, spaceChunk, len(diagnostic.RuleName)+1)
		}
	}

	_, _ = w.WriteString("\n  ")
	_, _ = w.WriteString(f.frameHeading)
	_ = w.WriteByte(' ')
	if colors.fileName.prefix != "" {
		_, _ = w.WriteString(colors.fileName.prefix)
	}
	_, _ = w.WriteString(relativePath)
	_ = w.WriteByte(':')
	_, _ = w.Write(strconv.AppendInt(f.numBuf[:0], int64(diagnosticStartLine+1), 10))
	_ = w.WriteByte(':')
	_, _ = w.Write(strconv.AppendInt(f.numBuf[:0], int64(diagnosticStartColumn+1), 10))
	if colors.fileName.suffix != "" {
		_, _ = w.WriteString(colors.fileName.suffix)
	}
	_ = w.WriteByte(' ')
	_, _ = w.WriteString(f.frameHeadingEnd)
	_ = w.WriteByte('\n')

	// Use the same source boundaries as the projected diagnostic positions.
	indentSize := math.MaxInt
	for line := codeboxStartLine; line <= codeboxEndLine && indentSize != 0; line++ {
		raw := sourceLineText(text, lineMap, line)
		if content := trimLeftSpace(raw); content != "" {
			indentSize = min(indentSize, len(raw)-len(content))
		}
	}
	lastLineNumber := strconv.AppendInt(f.lastLineBuf[:0], int64(codeboxEndLine+1), 10)
	shouldFold := codeboxEndLine-codeboxStartLine >= 4

	for line := codeboxStartLine; line <= codeboxEndLine; line++ {
		if shouldFold && codeboxStartLine+1 < line && line < codeboxEndLine-1 {
			_, _ = w.WriteString("  ")
			_, _ = w.WriteString(f.lineLeft)
			if colors.dimText.prefix != "" {
				_, _ = w.WriteString(colors.dimText.prefix)
			}
			writeRepeated(w, dotChunk, len(lastLineNumber))
			if colors.dimText.suffix != "" {
				_, _ = w.WriteString(colors.dimText.suffix)
			}
			_, _ = w.WriteString(f.lineRight)
			_ = w.WriteByte('\n')

			line = codeboxEndLine - 1
		}

		_, _ = w.WriteString("  ")
		_, _ = w.WriteString(f.lineLeft)
		if line == codeboxEndLine {
			colors.dimText.writeBytes(w, lastLineNumber)
		} else {
			number := strconv.AppendInt(f.numBuf[:0], int64(line+1), 10)
			if pad := len(lastLineNumber) - len(number); pad > 0 {
				writeRepeated(w, spaceChunk, pad)
			}
			colors.dimText.writeBytes(w, number)
		}
		_, _ = w.WriteString(f.lineRight)
		_, _ = w.WriteString("  ")

		if content := trimRightSpace(sourceLineText(text, lineMap, line)); content != "" {
			// Cut only at a decoded character boundary. An invalid byte occupies
			// one position, just as it does when scanning the indentation.
			lineStart := int(lineMap[line])
			lineTextStart := lineStart
			if indentSize > 0 {
				if indentSize < len(content) && content[indentSize] < utf8.RuneSelf {
					lineTextStart = lineStart + indentSize
				} else {
					for offset := range content {
						if offset > indentSize {
							break
						}
						lineTextStart = lineStart + offset
					}
				}
			}
			lineTextEnd := lineStart + len(content)
			underlineStart := max(lineTextStart, diagnosticStart)
			if diagnosticStartLine < line {
				underlineStart = lineTextEnd - len(trimLeftSpace(content))
			}
			underlineEnd := min(lineTextEnd, diagnosticEnd)
			if underlineStart < underlineEnd {
				_, _ = w.WriteString(text[lineTextStart:underlineStart])
				severitySpan.writeString(w, text[underlineStart:underlineEnd])
				_, _ = w.WriteString(text[underlineEnd:lineTextEnd])
			} else {
				_, _ = w.WriteString(text[lineTextStart:lineTextEnd])
			}
		}

		_ = w.WriteByte('\n')
	}
	_, _ = w.WriteString("  ")
	_, _ = w.WriteString(f.frameBottom)
	_, _ = w.WriteString("\n\n")
	return nil
}

// trimLeftSpace matches strings.TrimLeftFunc(s, unicode.IsSpace) with an inline
// ASCII fast path for code-frame rendering.
func trimLeftSpace(s string) string {
	i := 0
	for i < len(s) {
		b := s[i]
		if b < utf8.RuneSelf {
			if b == ' ' || (b >= '\t' && b <= '\r') {
				i++
				continue
			}
			return s[i:]
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsSpace(r) {
			return s[i:]
		}
		i += size
	}
	return ""
}

// trimRightSpace matches strings.TrimRightFunc(s, unicode.IsSpace) with an
// inline ASCII fast path for code-frame rendering.
func trimRightSpace(s string) string {
	end := len(s)
	for end > 0 {
		b := s[end-1]
		if b < utf8.RuneSelf {
			if b == ' ' || (b >= '\t' && b <= '\r') {
				end--
				continue
			}
			return s[:end]
		}
		r, size := utf8.DecodeLastRuneInString(s[:end])
		if !unicode.IsSpace(r) {
			return s[:end]
		}
		end -= size
	}
	return ""
}

func sourceLineText(text string, lineMap []int32, line int) string {
	if line+1 < len(lineMap) {
		return text[lineMap[line]:lineMap[line+1]]
	}
	return text[lineMap[line]:]
}
