package output

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"math"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"
	"unicode"

	"github.com/fatih/color"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func newTestReport(diagnostics []Diagnostic, summary Summary) Report {
	return newTestReportForMode(ModeLint, diagnostics, 0, summary)
}

func newTestReportForMode(mode Mode, diagnostics []Diagnostic, typeErrors int, summary Summary) Report {
	counts := Counts{}
	for _, diagnostic := range diagnostics {
		switch diagnostic.Severity {
		case SeverityError:
			counts.Errors++
		case SeverityWarning:
			counts.Warnings++
		}
	}
	counts.TypeErrors = typeErrors
	counts.LintErrors = counts.Errors - typeErrors
	outcome := Outcome{Kind: OutcomePassed}
	if counts.Errors > 0 {
		outcome.Kind = OutcomeDiagnosticsFailed
	}
	return NewReport(mode, diagnostics, counts, &summary, outcome)
}

func renderTest(dst io.Writer, report Report, outcome Outcome, options Options) error {
	report.outcome = outcome
	return Render(dst, report, options)
}

func TestParseFormat(t *testing.T) {
	tests := []struct {
		value string
		want  Format
	}{
		{"default", FormatDefault},
		{"jsonline", FormatJSONLine},
		{"github", FormatGitHub},
		{"gitlab", FormatGitLab},
	}
	for _, test := range tests {
		got, err := ParseFormat(test.value)
		if err != nil || got != test.want {
			t.Errorf("ParseFormat(%q) = %v, %v; want %v", test.value, got, err, test.want)
		}
	}
	if _, err := ParseFormat("stylish"); err == nil {
		t.Fatal("expected invalid format to fail")
	}
	if _, err := ParseFormat(""); err == nil {
		t.Fatal("expected an explicitly empty format to fail")
	}
}

func TestNewReportOwnsDiagnosticSnapshot(t *testing.T) {
	lineStarts := []int{0}
	source, err := NewDiagnosticSource("before", lineStarts)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := []Diagnostic{{RuleName: "before", Source: source, Severity: SeverityError}}
	counts := Counts{Errors: 1, LintErrors: 1}
	report := NewReport(ModeLint, diagnostics, counts, &Summary{}, Outcome{Kind: OutcomeDiagnosticsFailed})
	lineStarts[0] = 1
	diagnostics[0].Severity = SeverityWarning
	diagnostics[0].RuleName = "after"
	if report.diagnostics[0].RuleName != "before" || report.Counts() != counts ||
		report.Outcome().Kind != OutcomeDiagnosticsFailed ||
		report.diagnostics[0].Source.lineStarts[0] != 0 {
		t.Fatalf("report changed after caller mutation: diagnostic=%+v counts=%+v", report.diagnostics[0], report.Counts())
	}

	owned := []Diagnostic{{RuleName: "owned-rule", Source: source, Severity: SeverityWarning}}
	ownedSummary := Summary{Files: 3, Rules: 5, Threads: 2}
	ownedCounts := Counts{Warnings: 1}
	ownedReport := NewReportFromOwnedDiagnostics(
		ModeLint,
		owned,
		ownedCounts,
		&ownedSummary,
		Outcome{Kind: OutcomePassed},
	)
	ownedSummary.Files = 99
	if &ownedReport.diagnostics[0] != &owned[0] {
		t.Fatal("NewReportFromOwnedDiagnostics cloned an owned diagnostic slice")
	}
	if ownedReport.summary.Files != 3 || ownedReport.Counts() != ownedCounts {
		t.Fatalf("owned report lost summary snapshot or counts: summary=%+v counts=%+v", ownedReport.summary, ownedReport.Counts())
	}
}

func TestNewDiagnosticSourceValidatesStructuralLineStarts(t *testing.T) {
	for _, test := range []struct {
		name       string
		text       string
		lineStarts []int
	}{
		{name: "missing"},
		{name: "nonzero first", text: "x", lineStarts: []int{1}},
		{name: "negative", text: "x", lineStarts: []int{0, -1}},
		{name: "past text", text: "x", lineStarts: []int{0, 2}},
		{name: "duplicate", text: "x", lineStarts: []int{0, 0}},
		{name: "decreasing", text: "abc", lineStarts: []int{0, 2, 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewDiagnosticSource(test.text, test.lineStarts); err == nil {
				t.Fatal("invalid line starts were accepted")
			}
		})
	}

	for _, test := range []struct {
		name       string
		text       string
		lineStarts []int
	}{
		{name: "empty", lineStarts: []int{0}},
		{name: "LF", text: "a\nb", lineStarts: []int{0, 2}},
		{name: "CR", text: "a\rb", lineStarts: []int{0, 2}},
		{name: "CRLF", text: "a\r\nb", lineStarts: []int{0, 3}},
		{name: "line separator", text: "a\u2028b", lineStarts: []int{0, 4}},
		{name: "paragraph separator", text: "a\u2029b", lineStarts: []int{0, 4}},
		{name: "trailing line", text: "x\n", lineStarts: []int{0, 2}},
		// The producer owns line-break semantics. Output accepts any bounded,
		// ordered map and separately verifies each projected diagnostic line.
		{name: "producer metadata", text: "a\nb", lineStarts: []int{0, 3}},
	} {
		t.Run("valid "+test.name, func(t *testing.T) {
			source, err := NewDiagnosticSource(test.text, test.lineStarts)
			if err != nil {
				t.Fatalf("valid line starts were rejected: %v", err)
			}
			wantLineStarts := make([]int32, len(test.lineStarts))
			for i, start := range test.lineStarts {
				wantLineStarts[i] = int32(start)
			}
			if !slices.Equal(source.lineStarts, wantLineStarts) {
				t.Fatalf("compact lineStarts = %v, want %v", source.lineStarts, wantLineStarts)
			}
		})
	}

	if _, err := newDiagnosticSource("0123456789", []int32{0, 5}, 8); err == nil {
		t.Fatal("oversized source text was accepted")
	}
}

func TestRenderDefaultAcceptsStructurallySafeProducerMap(t *testing.T) {
	rendered := renderDefaultLineBreakFixture(t, "ab", []int{0, 1}, Diagnostic{
		Range: TextRange{Start: 1, End: 2},
		Start: Position{Line: 1}, End: Position{Line: 1, Column: 1},
	}, false)
	if !strings.Contains(rendered, "  │ 1 │  a\n  │ 2 │  b\n") {
		t.Fatalf("rendered output = %q", rendered)
	}
}

func TestRenderDefaultLineBreaks(t *testing.T) {
	for _, test := range []struct{ name, separator string }{
		{"LF", "\n"}, {"CRLF", "\r\n"}, {"CR", "\r"},
		{"line separator", "\u2028"}, {"paragraph separator", "\u2029"},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := "a" + test.separator + "b\n"
			secondLineStart := 1 + len(test.separator)
			rendered := renderDefaultLineBreakFixture(t, text, []int{0, secondLineStart, len(text)}, Diagnostic{
				Range: TextRange{Start: secondLineStart, End: secondLineStart + 1},
				Start: Position{Line: 1}, End: Position{Line: 1, Column: 1},
			}, false)
			if !strings.Contains(rendered, "  │ 1 │  a\n  │ 2 │  b\n  │ 3 │  \n") {
				t.Fatalf("code frame = %q", rendered)
			}
		})
	}
}

func TestRenderDefaultCodeFrameRows(t *testing.T) {
	const functionLine = "function f(){\r"
	const functionText = functionLine + ";\n}"
	const unicodeLine = " 😀x\u2028"
	const unicodeText = unicodeLine + "\u3000🍎y\r\n z"
	colors := newColorScheme(true)
	for _, test := range []struct {
		name, text string
		lineStarts []int
		diagnostic Diagnostic
		rows       []string
	}{
		{
			name: "bare CR and LF", text: functionText,
			lineStarts: []int{0, len(functionLine), len(functionLine + ";\n")},
			diagnostic: Diagnostic{Range: TextRange{End: len(functionText)}, End: Position{Line: 2, Column: 1}},
			rows:       []string{colors.errorText.wrap("function f(){"), colors.errorText.wrap(";"), colors.errorText.wrap("}")},
		},
		{
			name: "UTF-16 columns and mixed indentation", text: unicodeText,
			lineStarts: []int{0, len(unicodeLine), len(unicodeLine + "\u3000🍎y\r\n")},
			diagnostic: Diagnostic{
				Range: TextRange{Start: len(" 😀"), End: len(unicodeLine + "\u3000🍎")},
				Start: Position{Column: 3}, End: Position{Line: 1, Column: 3},
			},
			rows: []string{"😀" + colors.errorText.wrap("x"), "\u3000" + colors.errorText.wrap("🍎") + "y", "z"},
		},
		{
			name: "invalid byte after indentation", text: " \x80x",
			lineStarts: []int{0},
			diagnostic: Diagnostic{Range: TextRange{Start: 2, End: 3}, Start: Position{Column: 2}, End: Position{Column: 3}},
			rows:       []string{"\x80" + colors.errorText.wrap("x")},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			rendered := renderDefaultLineBreakFixture(t, test.text, test.lineStarts, test.diagnostic, true)
			location := colors.fileName.wrap(fmt.Sprintf("test.ts:%d:%d", test.diagnostic.Start.Line+1, test.diagnostic.Start.Column+1))
			var frame strings.Builder
			for i, row := range test.rows {
				frame.WriteString("  " + colors.borderText.wrap("│ ") + colors.dimText.wrap(strconv.Itoa(i+1)) +
					colors.borderText.wrap(" │") + "  " + row + "\n")
			}
			if !strings.Contains(rendered, location) || !strings.Contains(rendered, frame.String()) {
				t.Fatalf("wrong location or code frame: %q", rendered)
			}
		})
	}
}

func renderDefaultLineBreakFixture(
	t *testing.T,
	text string,
	lineStarts []int,
	diagnostic Diagnostic,
	colorEnabled bool,
) string {
	t.Helper()
	source, err := NewDiagnosticSource(text, lineStarts)
	if err != nil {
		t.Fatal(err)
	}
	diagnostic.FilePath = "/repo/test.ts"
	diagnostic.RuleName = "test-rule"
	diagnostic.Message = "test message"
	diagnostic.Source = source
	diagnostic.Severity = SeverityError
	report := newTestReport([]Diagnostic{diagnostic}, Summary{})
	var rendered bytes.Buffer
	if err := Render(&rendered, report, Options{
		Format:           FormatDefault,
		ColorEnabled:     colorEnabled,
		CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
		CaseSensitivity:  tspath.CaseSensitive,
	}); err != nil {
		t.Fatal(err)
	}
	return rendered.String()
}

func TestOutcomeFailed(t *testing.T) {
	if (Outcome{Kind: OutcomePassed}).Failed() {
		t.Fatal("passed outcome reported failure")
	}
	if !(Outcome{Kind: OutcomeDiagnosticsFailed}).Failed() ||
		!(Outcome{Kind: OutcomeWarningLimitExceeded}).Failed() {
		t.Fatal("failed outcome reported success")
	}
}

func TestSummaryText(t *testing.T) {
	tests := []struct {
		name     string
		report   Report
		outcome  Outcome
		expected string
	}{
		{
			name: "lint passed",
			report: newTestReport(nil, Summary{
				Files: 2, Rules: 3, Threads: 4,
			}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success Lint passed in 12ms (2 files, 3 rules, 4 threads)\n",
		},
		{
			name: "lint passed with warnings",
			report: newTestReport([]Diagnostic{
				{Severity: SeverityWarning},
				{Severity: SeverityWarning},
			}, Summary{
				Files: 2, Rules: 3, Threads: 4,
			}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success Lint passed with 2 warnings in 12ms (2 files, 3 rules, 4 threads)\n",
		},
		{
			name: "lint passed after applying fixes",
			report: newTestReport(nil, Summary{
				Files: 2, Rules: 3, Threads: 4, FixedIssues: 2,
			}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success Lint passed after applying 2 fixes in 12ms (2 files, 3 rules, 4 threads)\n",
		},
		{
			name: "lint passed with warning and fix",
			report: newTestReport([]Diagnostic{
				{Severity: SeverityWarning},
			}, Summary{
				Files: 1, Rules: 1, Threads: 1, FixedIssues: 1,
			}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success Lint passed with 1 warning after applying 1 fix in 12ms (1 file, 1 rule, 1 thread)\n",
		},
		{
			name: "lint failed with fix",
			report: newTestReport([]Diagnostic{
				{Severity: SeverityError},
				{Severity: SeverityWarning},
			}, Summary{
				Files: 5, Rules: 7, Threads: 2, FixedIssues: 3,
			}),
			outcome:  Outcome{Kind: OutcomeDiagnosticsFailed},
			expected: "error   Lint failed with 1 error and 1 warning after applying 3 fixes in 12ms (5 files, 7 rules, 2 threads)\n",
		},
		{
			name: "lint and type check failed",
			report: newTestReportForMode(ModeLintAndTypeCheck, []Diagnostic{
				{Severity: SeverityError},
				{Severity: SeverityError},
				{Severity: SeverityError},
				{Severity: SeverityWarning},
			}, 1, Summary{
				Files: 9, Rules: 8, Threads: 2,
			}),
			outcome:  Outcome{Kind: OutcomeDiagnosticsFailed},
			expected: "error   Lint and type check failed with 2 lint errors, 1 TypeScript error, and 1 warning in 12ms (9 files, 8 rules, 2 threads)\n",
		},
		{
			name: "lint and type check passed",
			report: newTestReportForMode(ModeLintAndTypeCheck, nil, 0, Summary{
				Files: 9, Rules: 8, Threads: 2,
			}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success Lint and type check passed in 12ms (9 files, 8 rules, 2 threads)\n",
		},
		{
			name: "lint and type check failed after applying fixes",
			report: newTestReportForMode(ModeLintAndTypeCheck, []Diagnostic{
				{Severity: SeverityError},
				{Severity: SeverityError},
			}, 1, Summary{
				Files: 9, Rules: 8, Threads: 2, FixedIssues: 2,
			}),
			outcome:  Outcome{Kind: OutcomeDiagnosticsFailed},
			expected: "error   Lint and type check failed with 1 lint error and 1 TypeScript error after applying 2 fixes in 12ms (9 files, 8 rules, 2 threads)\n",
		},
		{
			name: "lint and type check warning limit exceeded",
			report: newTestReportForMode(ModeLintAndTypeCheck, []Diagnostic{
				{Severity: SeverityWarning},
				{Severity: SeverityWarning},
			}, 0, Summary{
				Files: 9, Rules: 8, Threads: 2,
			}),
			outcome: Outcome{Kind: OutcomeWarningLimitExceeded, WarningLimit: 1},
			expected: "error   Lint and type check failed in 12ms: 2 warnings exceeded the configured limit of 1 " +
				"(9 files, 8 rules, 2 threads)\n",
		},
		{
			name: "type check only failed",
			report: newTestReportForMode(ModeTypeCheckOnly, []Diagnostic{
				{Severity: SeverityError},
			}, 1, Summary{
				Files: 1, Threads: 2,
			}),
			outcome:  Outcome{Kind: OutcomeDiagnosticsFailed},
			expected: "error   Type check failed with 1 TypeScript error in 12ms (1 file, 2 threads)\n",
		},
		{
			name: "type check only passed",
			report: newTestReportForMode(ModeTypeCheckOnly, nil, 0, Summary{
				Files: 1, Threads: 2,
			}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success Type check passed in 12ms (1 file, 2 threads)\n",
		},
		{
			name: "warning limit exceeded",
			report: newTestReport([]Diagnostic{
				{Severity: SeverityWarning},
				{Severity: SeverityWarning},
			}, Summary{
				Files: 2, Rules: 3, Threads: 4,
			}),
			outcome: Outcome{Kind: OutcomeWarningLimitExceeded, WarningLimit: 0},
			expected: "error   Lint failed in 12ms: 2 warnings exceeded the configured limit of 0 " +
				"(2 files, 3 rules, 4 threads)\n",
		},
		{
			name: "warning limit exceeded after applying fixes",
			report: newTestReport([]Diagnostic{
				{Severity: SeverityWarning},
				{Severity: SeverityWarning},
			}, Summary{
				Files: 2, Rules: 3, Threads: 4, FixedIssues: 1,
			}),
			outcome: Outcome{Kind: OutcomeWarningLimitExceeded, WarningLimit: 0},
			expected: "error   Lint failed after applying 1 fix in 12ms: 2 warnings exceeded the configured limit of 0 " +
				"(2 files, 3 rules, 4 threads)\n",
		},
		{
			name:     "empty lint",
			report:   newTestReport(nil, Summary{Threads: 4}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success No files to lint in 12ms\n",
		},
		{
			name:     "empty combined",
			report:   newTestReportForMode(ModeLintAndTypeCheck, nil, 0, Summary{Threads: 4}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success No files to lint or type check in 12ms\n",
		},
		{
			name:     "empty type check",
			report:   newTestReportForMode(ModeTypeCheckOnly, nil, 0, Summary{Threads: 4}),
			outcome:  Outcome{Kind: OutcomePassed},
			expected: "success No files to type check in 12ms\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := bufio.NewWriter(&buf)
			test.report.outcome = test.outcome
			renderSummary(w, test.report, 12*time.Millisecond, newColorScheme(false))
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); got != test.expected {
				t.Fatalf("summary:\n got: %q\nwant: %q", got, test.expected)
			}
		})
	}
}

func TestSummaryDetailsAreOneDimSpan(t *testing.T) {
	tests := []struct {
		name    string
		report  Report
		details string
	}{
		{
			name: "lint details",
			report: newTestReport(nil, Summary{
				Files: 2, Rules: 3, Threads: 4,
			}),
			details: "(2 files, 3 rules, 4 threads)",
		},
		{
			name: "lint and type-check details",
			report: newTestReportForMode(ModeLintAndTypeCheck, nil, 0, Summary{
				Files: 2, Rules: 3, Threads: 1,
			}),
			details: "(2 files, 3 rules, 1 thread)",
		},
		{
			name: "type-check-only details",
			report: newTestReportForMode(ModeTypeCheckOnly, nil, 0, Summary{
				Files: 2, Threads: 4,
			}),
			details: "(2 files, 4 threads)",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := bufio.NewWriter(&buf)
			renderSummary(w, test.report, 12*time.Millisecond, newColorScheme(true))
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			wantSpan := "\x1b[2m" + test.details + "\x1b[22m"
			if !strings.Contains(buf.String(), wantSpan) {
				t.Fatalf("details are not one dim span:\n%s", buf.String())
			}
		})
	}
}

func TestLifecycleColors(t *testing.T) {
	colors := newColorScheme(true)
	options := Options{Format: FormatDefault, ColorEnabled: true}
	var buf bytes.Buffer
	if err := RenderStart(&buf, ModeLint, options); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), colors.startText.wrap("start")+"   Linting...\n"; got != want {
		t.Fatalf("start output:\n got: %q\nwant: %q", got, want)
	}
	if got, want := buf.String(), "\x1b[36;1m"+"start"+"\x1b[0;22m   Linting...\n"; got != want {
		t.Fatalf("start ANSI contract:\n got: %q\nwant: %q", got, want)
	}

	buf.Reset()
	w := bufio.NewWriter(&buf)
	report := newTestReport(nil, Summary{Files: 2, Rules: 3, Threads: 4})
	renderSummary(w, report, 12*time.Millisecond, colors)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want := colors.successText.wrap("success") + " Lint passed in 12ms " +
		colors.dimText.wrap("(2 files, 3 rules, 4 threads)") + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("completed output:\n got: %q\nwant: %q", got, want)
	}
	if got, want := buf.String(), "\x1b[32;1m"+"success"+"\x1b[0;22m Lint passed in 12ms "+
		"\x1b[2m(2 files, 3 rules, 4 threads)\x1b[22m\n"; got != want {
		t.Fatalf("success ANSI contract:\n got: %q\nwant: %q", got, want)
	}

	buf.Reset()
	w = bufio.NewWriter(&buf)
	report = newTestReport([]Diagnostic{{Severity: SeverityError}}, Summary{
		Files: 2, Rules: 3, Threads: 4,
	})
	renderSummary(w, report, 12*time.Millisecond, colors)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "\x1b[31;1m"+"error"+"\x1b[0;22m   Lint failed with "+
		"\x1b[31;1m1\x1b[0;22m error in 12ms "+
		"\x1b[2m(2 files, 3 rules, 4 threads)\x1b[22m\n"; got != want {
		t.Fatalf("error ANSI contract:\n got: %q\nwant: %q", got, want)
	}

	buf.Reset()
	w = bufio.NewWriter(&buf)
	report = newTestReportForMode(ModeLintAndTypeCheck, []Diagnostic{
		{Severity: SeverityError},
		{Severity: SeverityError},
		{Severity: SeverityError},
		{Severity: SeverityWarning},
	}, 1, Summary{Files: 2, Rules: 3, Threads: 4})
	renderSummary(w, report, 12*time.Millisecond, colors)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want = colors.errorText.wrap("error") + "   Lint and type check failed with " +
		colors.errorText.wrap("2") + " lint errors, " +
		colors.errorText.wrap("1") + " TypeScript error, and " +
		colors.warnText.wrap("1") + " warning in 12ms " +
		colors.dimText.wrap("(2 files, 3 rules, 4 threads)") + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("mixed diagnostics ANSI contract:\n got: %q\nwant: %q", got, want)
	}

	buf.Reset()
	w = bufio.NewWriter(&buf)
	report = newTestReport([]Diagnostic{
		{Severity: SeverityWarning},
		{Severity: SeverityWarning},
	}, Summary{Files: 2, Rules: 3, Threads: 4})
	renderSummary(w, report, 12*time.Millisecond, colors)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want = colors.successText.wrap("success") + " Lint passed with " +
		colors.warnText.wrap("2") + " warnings in 12ms " +
		colors.dimText.wrap("(2 files, 3 rules, 4 threads)") + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("warning success ANSI contract:\n got: %q\nwant: %q", got, want)
	}

	buf.Reset()
	w = bufio.NewWriter(&buf)
	report.outcome = Outcome{Kind: OutcomeWarningLimitExceeded, WarningLimit: 0}
	renderSummary(w, report, 12*time.Millisecond, colors)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want = colors.errorText.wrap("error") + "   Lint failed in 12ms: " +
		colors.warnText.wrap("2") + " warnings exceeded the configured limit of 0 " +
		colors.dimText.wrap("(2 files, 3 rules, 4 threads)") + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("warning limit ANSI contract:\n got: %q\nwant: %q", got, want)
	}
}

func TestLifecycleTextByMode(t *testing.T) {
	for _, test := range []struct {
		name       string
		mode       Mode
		start      string
		abortStart string
	}{
		{name: "lint", mode: ModeLint, start: "start   Linting...\n", abortStart: "error   Linting failed in "},
		{
			name:       "combined",
			mode:       ModeLintAndTypeCheck,
			start:      "start   Linting and type checking...\n",
			abortStart: "error   Linting and type checking failed in ",
		},
		{
			name:       "type-check-only",
			mode:       ModeTypeCheckOnly,
			start:      "start   Type checking...\n",
			abortStart: "error   Type checking failed in ",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := Options{Format: FormatDefault}
			var buf bytes.Buffer
			if err := RenderStart(&buf, test.mode, options); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); got != test.start {
				t.Fatalf("start output = %q, want %q", got, test.start)
			}

			buf.Reset()
			if err := RenderAbort(&buf, test.mode, time.Now().Add(-12*time.Millisecond), "boom", options); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); !strings.HasPrefix(got, test.abortStart) || !strings.HasSuffix(got, ": boom\n") {
				t.Fatalf("abort output = %q", got)
			}
		})
	}
}

func TestRenderValidationFailureLeavesLifecycleRecoverable(t *testing.T) {
	options := Options{Format: FormatDefault}
	var buf bytes.Buffer
	if err := RenderStart(&buf, ModeLint, options); err != nil {
		t.Fatal(err)
	}
	report := newTestReport([]Diagnostic{{
		RuleName: "broken",
		FilePath: "index.ts",
		Severity: SeverityError,
	}}, Summary{StartedAt: time.Now()})
	err := renderTest(&buf, report, Outcome{Kind: OutcomeDiagnosticsFailed}, options)
	if err == nil {
		t.Fatal("renderTest() succeeded for a diagnostic without a source file")
	}
	if got, want := buf.String(), "start   Linting...\n"; got != want {
		t.Fatalf("validation failure partially rendered a report:\n got: %q\nwant: %q", got, want)
	}
	if err := RenderAbort(&buf, ModeLint, time.Now(), "writing lint report: "+err.Error(), options); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(got, "\nerror   Linting failed in <1ms: writing lint report: diagnostic") {
		t.Fatalf("validation failure did not leave a terminal lifecycle status: %q", got)
	}
}

func TestMachineFormatsHaveNoLifecycleOutput(t *testing.T) {
	for _, format := range []Format{FormatJSONLine, FormatGitHub, FormatGitLab} {
		options := Options{Format: format, ColorEnabled: true}
		var buf bytes.Buffer
		if err := RenderStart(&buf, ModeLint, options); err != nil {
			t.Fatal(err)
		}
		if err := RenderAbort(&buf, ModeLint, time.Now(), "boom", options); err != nil {
			t.Fatal(err)
		}
		if buf.Len() != 0 {
			t.Fatalf("%s lifecycle output = %q, want empty", format, buf.String())
		}
	}
}

func TestMachineFormatsHaveNoLeadingBlankLine(t *testing.T) {
	diagnostic, currentDir := createOutputTestDiagnostic(t, SeverityWarning)
	report := newTestReport([]Diagnostic{diagnostic}, Summary{})

	for _, format := range []Format{FormatJSONLine, FormatGitHub, FormatGitLab} {
		t.Run(format.String(), func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderTest(&buf, report, Outcome{Kind: OutcomePassed}, Options{
				Format:           format,
				CurrentDirectory: currentDir,
				CaseSensitivity:  tspath.CaseSensitive,
			}); err != nil {
				t.Fatal(err)
			}
			if len(buf.Bytes()) == 0 || buf.Bytes()[0] == '\n' {
				t.Fatalf("unexpected leading blank line: %q", buf.String())
			}
			if strings.Contains(buf.String(), "Found ") {
				t.Fatalf("machine format contains summary: %q", buf.String())
			}
		})
	}
}

func TestGitHubEscapesEveryWorkflowCommandField(t *testing.T) {
	diagnostic, currentDir := createOutputTestDiagnostic(t, SeverityWarning)
	diagnostic.RuleName = "rule%,:\r\n::warning"
	diagnostic.Message = "message%\r\n::error"

	var buf bytes.Buffer
	if err := renderTest(&buf, newTestReport([]Diagnostic{diagnostic}, Summary{}), Outcome{Kind: OutcomePassed}, Options{
		Format: FormatGitHub, CurrentDirectory: currentDir, CaseSensitivity: tspath.CaseSensitive,
	}); err != nil {
		t.Fatal(err)
	}
	want := "::warning file=index.ts,line=1,endLine=1,col=7,endColumn=12,title=rule%25%2C%3A%0D%0A%3A%3A" +
		"warning::message%25%0D%0A::error\n"
	if got := buf.String(); got != want {
		t.Fatalf("GitHub output:\n got: %q\nwant: %q", got, want)
	}
}

func TestColorSchemeMatchesFatihColor(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		scheme := newColorScheme(enabled)
		check := func(name string, span colorSpan, attrs ...color.Attribute) {
			t.Helper()
			ref := color.New(attrs...)
			if enabled {
				ref.EnableColor()
			} else {
				ref.DisableColor()
			}
			for _, sample := range []string{"", "sample", " %s 123 "} {
				want := ref.Sprintf("%s", sample)
				if got := span.wrap(sample); got != want {
					t.Errorf("enabled=%v %s.wrap(%q) = %q, want %q", enabled, name, sample, got, want)
				}
				var buf bytes.Buffer
				w := bufio.NewWriter(&buf)
				span.writeString(w, sample)
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				if got := buf.String(); got != want {
					t.Errorf("enabled=%v %s.writeString(%q) = %q, want %q", enabled, name, sample, got, want)
				}
				buf.Reset()
				span.writeBytes(w, []byte(sample))
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				if got := buf.String(); got != want {
					t.Errorf("enabled=%v %s.writeBytes(%q) = %q, want %q", enabled, name, sample, got, want)
				}
			}
		}
		check("ruleName", scheme.ruleName, color.FgHiGreen)
		check("fileName", scheme.fileName, color.FgCyan, color.Italic)
		check("startText", scheme.startText, color.FgCyan, color.Bold)
		check("errorText", scheme.errorText, color.FgRed, color.Bold)
		check("successText", scheme.successText, color.FgGreen, color.Bold)
		check("dimText", scheme.dimText, color.Faint)
		check("borderText", scheme.borderText, color.Faint)
		check("warnText", scheme.warnText, color.FgYellow)
	}
}

func TestDefaultFormatterByteParityAndZeroAllocs(t *testing.T) {
	// Build a 105-line source so we exercise 1-, 2-, and 3-digit line numbers,
	// digit-width padding, folded spans, and indentation trimming.
	var sb strings.Builder
	lineStarts := []int{0}
	for i := 1; i <= 105; i++ {
		fmt.Fprintf(&sb, "    const line_%03d = %d;\n", i, i)
		lineStarts = append(lineStarts, sb.Len())
	}
	sourceText := sb.String()
	source, err := NewDiagnosticSource(sourceText, lineStarts)
	if err != nil {
		t.Fatal(err)
	}

	makeDiag := func(ruleName, message string, severity Severity, preFormatted bool, startLine, endLine int) Diagnostic {
		start := lineStarts[startLine] + 4
		end := lineStarts[endLine] + 18
		return Diagnostic{
			FilePath:     "/repo/src/nested/example.ts",
			RuleName:     ruleName,
			Message:      message,
			Range:        TextRange{Start: start, End: end},
			Start:        Position{Line: startLine, Column: 4},
			End:          Position{Line: endLine, Column: 18},
			Source:       source,
			Severity:     severity,
			PreFormatted: preFormatted,
		}
	}

	longRule := strings.Repeat("long-rule-segment/", 5) + "end" // > 64 bytes to exercise chunked writeRepeated
	diagnostics := []Diagnostic{
		makeDiag("no-unused-vars", "Single line warning.", SeverityWarning, false, 8, 9),                     // crosses 9 -> 10
		makeDiag("no-unused-vars", "Same rule back-to-back.\nSecond line.\n", SeverityError, false, 98, 99),  // crosses 99 -> 100
		makeDiag(longRule, "Multiline with long rule.\nLine two.\nLine three.", SeverityError, false, 5, 12), // folded frame
		makeDiag("preformatted-rule", "Header line\n  indented detail", SeverityWarning, true, 0, 0),
		makeDiag("", "Empty rule name with SeverityOff.", SeverityOff, false, 104, 104),
	}

	// Reference renderer using fatih/color.SprintfFunc + strconv.Itoa + strings.Repeat.
	referenceDiagnostic := func(d *Diagnostic, relativePath string, colorEnabled bool) string {
		pin := func(attrs ...color.Attribute) func(string, ...any) string {
			c := color.New(attrs...)
			if colorEnabled {
				c.EnableColor()
			} else {
				c.DisableColor()
			}
			return c.SprintfFunc()
		}
		ruleColor := pin(color.FgHiGreen)
		fileColor := pin(color.FgCyan, color.Italic)
		errColor := pin(color.FgRed, color.Bold)
		warnColor := pin(color.FgYellow)
		dimColor := pin(color.Faint)
		borderColor := pin(color.Faint)
		textSpan := func(style func(string, ...any) string, val string) string {
			if colorEnabled {
				return style("%s", val)
			}
			return val
		}

		var out strings.Builder
		messageBar := borderColor("│")
		frameHeading := borderColor("╭─┴──────────(")
		frameHeadingEnd := borderColor(")─────")
		lineLeft := borderColor("│ ")
		lineRight := borderColor(" │")
		frameBottom := borderColor("╰────────────────────────────────")

		out.WriteByte(' ')
		out.WriteString(ruleColor(" %s ", d.RuleName))
		out.WriteString(" — ")
		sevColor := warnColor
		if d.Severity == SeverityError {
			sevColor = errColor
		}
		out.WriteString(sevColor("[%s] ", d.Severity.String()))

		msgStart := 0
		for i, ch := range d.Message {
			if ch == '\n' {
				out.WriteString(d.Message[msgStart : i+1])
				msgStart = i + 1
				if d.PreFormatted {
					out.WriteString("  ")
				} else {
					out.WriteString("    ")
					out.WriteString(messageBar)
					out.WriteString(strings.Repeat(" ", len(d.RuleName)+1))
				}
			}
		}
		if msgStart <= len(d.Message) {
			out.WriteString(d.Message[msgStart:])
		}

		out.WriteString("\n  ")
		out.WriteString(frameHeading)
		out.WriteByte(' ')
		loc := relativePath + ":" + strconv.Itoa(d.Start.Line+1) + ":" + strconv.Itoa(d.Start.Column+1)
		out.WriteString(textSpan(fileColor, loc))
		out.WriteByte(' ')
		out.WriteString(frameHeadingEnd)
		out.WriteByte('\n')

		lm := d.Source.lineStarts
		txt := d.Source.text
		lineText := func(line int) string {
			if line+1 < len(lm) {
				return txt[lm[line]:lm[line+1]]
			}
			return txt[lm[line]:]
		}
		boxStart := max(d.Start.Line-1, 0)
		boxEnd := min(d.End.Line+1, len(lm)-1)
		indentSize := math.MaxInt
		for line := boxStart; line <= boxEnd && indentSize != 0; line++ {
			raw := lineText(line)
			if content := strings.TrimLeftFunc(raw, unicode.IsSpace); content != "" {
				indentSize = min(indentSize, len(raw)-len(content))
			}
		}
		lastNum := strconv.Itoa(boxEnd + 1)
		shouldFold := boxEnd-boxStart >= 4
		for line := boxStart; line <= boxEnd; line++ {
			if shouldFold && boxStart+1 < line && line < boxEnd-1 {
				out.WriteString("  " + lineLeft + textSpan(dimColor, strings.Repeat(".", len(lastNum))) + lineRight + "\n")
				line = boxEnd - 1
			}
			out.WriteString("  " + lineLeft)
			if line == boxEnd {
				out.WriteString(textSpan(dimColor, lastNum))
			} else {
				num := strconv.Itoa(line + 1)
				if len(num) < len(lastNum) {
					out.WriteByte(' ')
				}
				out.WriteString(textSpan(dimColor, num))
			}
			out.WriteString(lineRight + "  ")
			if content := strings.TrimRightFunc(lineText(line), unicode.IsSpace); content != "" {
				lineStart := int(lm[line])
				lineTextStart := lineStart
				for offset := range content {
					if offset > indentSize {
						break
					}
					lineTextStart = lineStart + offset
				}
				lineTextEnd := lineStart + len(content)
				uStart := max(lineTextStart, d.Range.Start)
				if d.Start.Line < line {
					uStart = lineTextEnd - len(strings.TrimLeftFunc(content, unicode.IsSpace))
				}
				uEnd := min(lineTextEnd, d.Range.End)
				if uStart < uEnd {
					out.WriteString(txt[lineTextStart:uStart])
					out.WriteString(textSpan(sevColor, txt[uStart:uEnd]))
					out.WriteString(txt[uEnd:lineTextEnd])
				} else {
					out.WriteString(txt[lineTextStart:lineTextEnd])
				}
			}
			out.WriteByte('\n')
		}
		out.WriteString("  " + frameBottom + "\n\n")
		return out.String()
	}

	for _, colorEnabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("color_%v", colorEnabled), func(t *testing.T) {
			f, err := newFormatter(Options{Format: FormatDefault, ColorEnabled: colorEnabled})
			if err != nil {
				t.Fatal(err)
			}
			var gotBuf bytes.Buffer
			w := bufio.NewWriter(&gotBuf)
			if err := f.begin(w, Report{}, true); err != nil {
				t.Fatal(err)
			}
			var wantBuf strings.Builder
			wantBuf.WriteByte('\n')
			for i := range diagnostics {
				if err := f.diagnostic(w, &diagnostics[i], "src/nested/example.ts"); err != nil {
					t.Fatal(err)
				}
				wantBuf.WriteString(referenceDiagnostic(&diagnostics[i], "src/nested/example.ts", colorEnabled))
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if gotBuf.String() != wantBuf.String() {
				t.Fatalf("default formatter parity mismatch (color=%v):\n got: %q\nwant: %q", colorEnabled, gotBuf.String(), wantBuf.String())
			}

			if !raceDetectorEnabled() {
				discard := bufio.NewWriterSize(io.Discard, outputBufferSize)
				if err := f.diagnostic(discard, &diagnostics[2], "src/nested/example.ts"); err != nil {
					t.Fatal(err)
				}
				if allocs := testing.AllocsPerRun(100, func() {
					for i := range diagnostics {
						if err := f.diagnostic(discard, &diagnostics[i], "src/nested/example.ts"); err != nil {
							t.Fatal(err)
						}
					}
				}); allocs != 0 {
					t.Fatalf("defaultFormatter.diagnostic (color=%v) allocated %.1f objects per batch, want 0", colorEnabled, allocs)
				}
			}
		})
	}
}

func TestGitHubFormatterByteParityAndZeroAllocs(t *testing.T) {
	refEscapeData := func(v string) string {
		v = strings.ReplaceAll(v, "%", "%25")
		v = strings.ReplaceAll(v, "\r", "%0D")
		v = strings.ReplaceAll(v, "\n", "%0A")
		return v
	}
	refEscapeProperty := func(v string) string {
		v = strings.ReplaceAll(v, "%", "%25")
		v = strings.ReplaceAll(v, "\r", "%0D")
		v = strings.ReplaceAll(v, "\n", "%0A")
		v = strings.ReplaceAll(v, ":", "%3A")
		v = strings.ReplaceAll(v, ",", "%2C")
		return v
	}
	refLine := func(d *Diagnostic, rel string) string {
		sev := "notice"
		switch d.Severity {
		case SeverityError:
			sev = "error"
		case SeverityWarning:
			sev = "warning"
		}
		return fmt.Sprintf("::%s file=%s,line=%d,endLine=%d,col=%d,endColumn=%d,title=%s::%s\n",
			sev, refEscapeProperty(rel), d.Start.Line+1, d.End.Line+1, d.Start.Column+1, d.End.Column+1,
			refEscapeProperty(d.RuleName), refEscapeData(d.Message))
	}

	cases := []struct {
		name string
		rel  string
		diag Diagnostic
	}{
		{
			name: "plain error",
			rel:  "src/index.ts",
			diag: Diagnostic{
				RuleName: "no-unused-vars",
				Message:  "Variable x is unused.",
				Severity: SeverityError,
				Start:    Position{Line: 9, Column: 4},
				End:      Position{Line: 9, Column: 12},
			},
		},
		{
			name: "all special chars and already escaped tokens",
			rel:  "%dir:with,comma\r\n%25/file.ts",
			diag: Diagnostic{
				RuleName: "%,:\r\n%25%0A:rule,",
				Message:  "%\r\n%25%0D:still-colon,still-comma\nend%",
				Severity: SeverityWarning,
				Start:    Position{Line: 0, Column: 0},
				End:      Position{Line: 123, Column: 456},
			},
		},
		{
			name: "empty fields and notice severity",
			rel:  "",
			diag: Diagnostic{
				RuleName: "",
				Message:  "",
				Severity: SeverityOff,
				Start:    Position{Line: 0, Column: 0},
				End:      Position{Line: 0, Column: 0},
			},
		},
		{
			name: "unicode and consecutive escapes",
			rel:  "src/日本語/😀:a,,b.tsx",
			diag: Diagnostic{
				RuleName: "plugin/规则%%::,,",
				Message:  "line1\r\r\n\n😀%%done",
				Severity: SeverityError,
				Start:    Position{Line: 42, Column: 7},
				End:      Position{Line: 44, Column: 19},
			},
		},
	}

	f, err := newFormatter(Options{Format: FormatGitHub})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBuf bytes.Buffer
			w := bufio.NewWriter(&gotBuf)
			if err := f.diagnostic(w, &tc.diag, tc.rel); err != nil {
				t.Fatal(err)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			want := refLine(&tc.diag, tc.rel)
			if gotBuf.String() != want {
				t.Fatalf("GitHub parity mismatch:\n got: %q\nwant: %q", gotBuf.String(), want)
			}
		})
	}

	if !raceDetectorEnabled() {
		discard := bufio.NewWriterSize(io.Discard, outputBufferSize)
		if err := f.diagnostic(discard, &cases[1].diag, cases[1].rel); err != nil {
			t.Fatal(err)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			for i := range cases {
				if err := f.diagnostic(discard, &cases[i].diag, cases[i].rel); err != nil {
					t.Fatal(err)
				}
			}
		}); allocs != 0 {
			t.Fatalf("githubFormatter.diagnostic allocated %.1f objects per batch, want 0", allocs)
		}
	}
}

func TestGitLabFingerprintParityAndScratchReset(t *testing.T) {
	type tuple struct {
		file, rule, msg                    string
		startLine, startCol, endLine, endC int
	}
	largeMsg := strings.Repeat("x", maxGitLabScratchCap+512)
	inputs := []tuple{
		{"a.ts", "rule", "msg", 1, 1, 1, 5},
		{"a.ts", "rule", "msg", 1, 1, 1, 5},        // duplicate -> :1
		{"a.ts", "rule", "msg", 1, 1, 1, 5},        // duplicate -> :2
		{"a.ts", "rule", "msg:1", 1, 1, 5, 1},      // unsalted tuple matches a.ts salted :1 -> collides and salts to :1
		{"f.ts", "rule", "msg", 1, 1, 1, 5},        // base
		{"f.ts", "rule", "msg", 1, 1, 1, 5},        // salted :1 -> f.ts:rule:msg:1:1:1:5:1
		{"f.ts", "rule", "msg:1", 1, 1, 5, 1},      // unsalted == f.ts:rule:msg:1:1:1:5:1 -> collides -> :1
		{"f.ts", "rule", "msg", 1, 1, 1, 5},        // salted :2
		{"big.ts", "rule", largeMsg, 10, 2, 10, 9}, // exceeds maxGitLabScratchCap -> drops scratch
		{"big.ts", "rule", largeMsg, 10, 2, 10, 9}, // duplicate oversized -> salts cleanly
		{"small.ts", "rule", "after-big", 2, 3, 2, 8},
	}

	// Reference implementation using fmt.Sprintf + md5.Sum + hex.EncodeToString.
	refNextSalt := make(map[string]int)
	refEmitted := make(map[[md5.Size]byte]struct{})
	refFingerprint := func(in tuple) string {
		base := fmt.Sprintf("%s:%s:%s:%d:%d:%d:%d", in.file, in.rule, in.msg, in.startLine, in.startCol, in.endLine, in.endC)
		for salt := refNextSalt[base]; ; salt++ {
			val := base
			if salt > 0 {
				val += ":" + strconv.Itoa(salt)
			}
			sum := md5.Sum([]byte(val))
			if _, ok := refEmitted[sum]; ok {
				continue
			}
			refEmitted[sum] = struct{}{}
			if salt > 0 {
				refNextSalt[base] = salt + 1
			}
			return hex.EncodeToString(sum[:])
		}
	}

	state := newGitLabFingerprintState()
	for i, in := range inputs {
		got := state.fingerprint(in.file, in.rule, in.msg, in.startLine, in.startCol, in.endLine, in.endC)
		want := refFingerprint(in)
		if got != want {
			t.Fatalf("case %d: fingerprint = %q, want %q", i, got, want)
		}
		if len(in.msg) > maxGitLabScratchCap && state.scratch != nil {
			t.Fatalf("case %d: oversized scratch buffer was retained (cap=%d)", i, cap(state.scratch))
		}
	}
	if state.scratch == nil || cap(state.scratch) > maxGitLabScratchCap {
		t.Fatalf("small post-oversized scratch state unexpected: nil=%v cap=%d", state.scratch == nil, cap(state.scratch))
	}
}

func TestJSONLineProtocol(t *testing.T) {
	diagnostic, currentDir := createOutputTestDiagnostic(t, SeverityWarning)
	escaped := diagnostic
	escaped.Message = "<>&\u2028"
	var buf bytes.Buffer
	if err := renderTest(&buf, newTestReport([]Diagnostic{escaped, diagnostic}, Summary{}), Outcome{Kind: OutcomePassed}, Options{
		Format: FormatJSONLine, CurrentDirectory: currentDir, CaseSensitivity: tspath.CaseSensitive,
	}); err != nil {
		t.Fatal(err)
	}
	want := `{"ruleName":"test-rule","message":"\u003c\u003e\u0026\u2028","filePath":"index.ts","range":{"start":{"line":1,"column":7},"end":{"line":1,"column":12}},"severity":"warn"}` + "\n" +
		`{"ruleName":"test-rule","message":"test message","filePath":"index.ts","range":{"start":{"line":1,"column":7},"end":{"line":1,"column":12}},"severity":"warn"}` + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("JSON line output:\n got: %q\nwant: %q", got, want)
	}

	parityCases := []struct {
		name       string
		ruleName   string
		filePath   string
		message    string
		severity   Severity
		start, end Position
	}{
		{
			name:     "html and quotes",
			ruleName: `plugin/<rule>&"quote"`,
			filePath: `dir/"file"&<1>.tsx`,
			message:  `<div class="a">'single' & \backslash\</div>`,
			severity: SeverityError,
			start:    Position{Line: 0, Column: 0},
			end:      Position{Line: 2, Column: 14},
		},
		{
			name:     "control characters",
			ruleName: "ctrl-rule",
			filePath: "src/ctrl.ts",
			message:  "\x00\x01\x07\b\f\n\r\t\x1f\x7f",
			severity: SeverityWarning,
			start:    Position{Line: 4, Column: 1},
			end:      Position{Line: 4, Column: 9},
		},
		{
			name:     "line separators and surrogate-pair emojis",
			ruleName: "unicode-rule",
			filePath: "src/日本語/🧪.ts",
			message:  "line\u2028sep\u2029emoji 😀 🧪 𝌆 end",
			severity: SeverityOff,
			start:    Position{Line: 10, Column: 3},
			end:      Position{Line: 12, Column: 8},
		},
	}

	formatter := newJSONLineFormatter()
	for _, tc := range parityCases {
		t.Run(tc.name, func(t *testing.T) {
			d := Diagnostic{
				RuleName: tc.ruleName,
				FilePath: tc.filePath,
				Message:  tc.message,
				Severity: tc.severity,
				Start:    tc.start,
				End:      tc.end,
			}
			var gotBuf bytes.Buffer
			writer := bufio.NewWriter(&gotBuf)
			if err := formatter.diagnostic(writer, &d, tc.filePath); err != nil {
				t.Fatal(err)
			}
			if err := writer.Flush(); err != nil {
				t.Fatal(err)
			}

			expectedRow := jsonDiagnostic{
				RuleName: tc.ruleName,
				Message:  tc.message,
				FilePath: tc.filePath,
				Range: jsonRange{
					Start: jsonLocation{Line: tc.start.Line + 1, Column: tc.start.Column + 1},
					End:   jsonLocation{Line: tc.end.Line + 1, Column: tc.end.Column + 1},
				},
				Severity: tc.severity.String(),
			}
			marshaled, err := json.Marshal(&expectedRow)
			if err != nil {
				t.Fatal(err)
			}
			wantBytes := append(marshaled, '\n')
			if !bytes.Equal(gotBuf.Bytes(), wantBytes) {
				t.Fatalf("parity mismatch:\n got: %q\nwant: %q", gotBuf.Bytes(), wantBytes)
			}
		})
	}

	if !raceDetectorEnabled() {
		discardWriter := bufio.NewWriterSize(io.Discard, outputBufferSize)
		if err := formatter.diagnostic(discardWriter, &escaped, "index.ts"); err != nil {
			t.Fatal(err)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if err := formatter.diagnostic(discardWriter, &escaped, "index.ts"); err != nil {
				t.Fatal(err)
			}
		}); allocs != 0 {
			t.Fatalf("jsonLineFormatter.diagnostic allocated %.1f objects/call, want 0", allocs)
		}
	}
}

func raceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" {
			return setting.Value == "true"
		}
	}
	return false
}

func TestQuietFiltersRenderingButNotCounts(t *testing.T) {
	diagnostic := Diagnostic{Severity: SeverityWarning}
	report := newTestReport([]Diagnostic{diagnostic}, Summary{
		Threads: 1,
	})
	if report.Counts().Warnings != 1 {
		t.Fatalf("warning count = %d", report.Counts().Warnings)
	}

	for _, test := range []struct {
		format Format
		want   string
	}{
		{FormatJSONLine, ""},
		{FormatGitHub, ""},
		{FormatGitLab, "[]\n"},
	} {
		var buf bytes.Buffer
		if err := renderTest(&buf, report, Outcome{Kind: OutcomePassed}, Options{Format: test.format, Quiet: true}); err != nil {
			t.Fatal(err)
		}
		if got := buf.String(); got != test.want {
			t.Fatalf("%s quiet output = %q, want %q", test.format, got, test.want)
		}
	}

	var defaultBuf bytes.Buffer
	if err := renderTest(&defaultBuf, report, Outcome{Kind: OutcomePassed}, Options{Format: FormatDefault, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(defaultBuf.String(), "\n") {
		t.Fatalf("quiet warning-only default report has a stray blank line: %q", defaultBuf.String())
	}
	if !strings.Contains(defaultBuf.String(), "1 warning") {
		t.Fatalf("summary lost hidden warning count: %q", defaultBuf.String())
	}

	var lifecycle bytes.Buffer
	options := Options{Format: FormatDefault, Quiet: true}
	if err := RenderStart(&lifecycle, ModeLint, options); err != nil {
		t.Fatal(err)
	}
	if err := renderTest(&lifecycle, report, Outcome{
		Kind:         OutcomeWarningLimitExceeded,
		WarningLimit: 0,
	}, options); err != nil {
		t.Fatal(err)
	}
	if got := lifecycle.String(); strings.Contains(got, "\n\n") ||
		!strings.Contains(got, "1 warning exceeded the configured limit of 0") {
		t.Fatalf("quiet lifecycle output = %q", got)
	}
}

func TestGitLabEmptyAndFingerprintCollisions(t *testing.T) {
	var empty bytes.Buffer
	if err := renderTest(&empty, newTestReport(nil, Summary{}), Outcome{Kind: OutcomePassed}, Options{Format: FormatGitLab}); err != nil {
		t.Fatal(err)
	}
	if empty.String() != "[]\n" {
		t.Fatalf("empty GitLab report = %q", empty.String())
	}

	state := newGitLabFingerprintState()
	fingerprints := []string{
		state.fingerprint("f.ts", "rule", "msg", 1, 1, 1, 5),
		state.fingerprint("f.ts", "rule", "msg", 1, 1, 1, 5),
		// Its unsalted tuple equals the previous diagnostic's salted tuple.
		state.fingerprint("f.ts", "rule", "msg:1", 1, 1, 5, 1),
	}
	want := []string{"6053c2252e310355d31d08bc4b068081", "585b6c04ab8cfae5c5c8f555dd3a4dfc", "b503faaac9b2f02ffc8ac07908fdd4d2"}
	if !slices.Equal(fingerprints, want) {
		t.Fatalf("fingerprints = %q, want %q", fingerprints, want)
	}

	diagnostic, currentDir := createOutputTestDiagnostic(t, SeverityError)
	var rendered bytes.Buffer
	if err := renderTest(&rendered, newTestReport([]Diagnostic{diagnostic}, Summary{}), Outcome{Kind: OutcomePassed}, Options{
		Format: FormatGitLab, CurrentDirectory: currentDir, CaseSensitivity: tspath.CaseSensitive,
	}); err != nil {
		t.Fatal(err)
	}
	var issues []map[string]any
	if err := json.Unmarshal(rendered.Bytes(), &issues); err != nil || len(issues) != 1 {
		t.Fatalf("invalid GitLab JSON: %v, %s", err, rendered.String())
	}
}

func TestRenderDefaultRequiresSummary(t *testing.T) {
	report := NewReport(ModeLint, nil, Counts{}, nil, Outcome{Kind: OutcomePassed})
	var rendered bytes.Buffer
	if err := Render(&rendered, report, Options{Format: FormatDefault}); err == nil {
		t.Fatal("default render accepted a diagnostics-only report")
	}
	if rendered.Len() != 0 {
		t.Fatalf("invalid default report wrote %q", rendered.String())
	}
}

func TestRenderDefaultValidatesAllSourcesBeforeWriting(t *testing.T) {
	valid, currentDir := createOutputTestDiagnostic(t, SeverityError)
	start := valid.Range.Start
	tests := []struct {
		name   string
		mutate func(*Diagnostic)
	}{
		{name: "missing source", mutate: func(d *Diagnostic) { d.Source = nil }},
		{name: "negative start", mutate: func(d *Diagnostic) { d.Range = TextRange{Start: -1} }},
		{name: "reversed", mutate: func(d *Diagnostic) { d.Range = TextRange{Start: start + 1, End: start} }},
		{name: "past source", mutate: func(d *Diagnostic) {
			d.Range = TextRange{Start: start, End: len(d.Source.text) + 1}
		}},
		{name: "inconsistent start", mutate: func(d *Diagnostic) { d.Start.Line++ }},
		{name: "inconsistent end", mutate: func(d *Diagnostic) { d.End.Line++ }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bad := valid
			test.mutate(&bad)
			var buf bytes.Buffer
			err := renderTest(&buf, newTestReport([]Diagnostic{valid, bad}, Summary{}), Outcome{Kind: OutcomePassed}, Options{
				Format: FormatDefault, CurrentDirectory: currentDir, CaseSensitivity: tspath.CaseSensitive,
			})
			if err == nil {
				t.Fatal("expected invalid diagnostic to fail")
			}
			if buf.Len() != 0 {
				t.Fatalf("invalid report wrote partial output: %q", buf.String())
			}
		})
	}
}

func TestMachineFormatsConsumeProjectedLocationsWithoutSource(t *testing.T) {
	diagnostic, currentDir := createOutputTestDiagnostic(t, SeverityError)
	diagnostic.Source = nil
	report := newTestReport([]Diagnostic{diagnostic}, Summary{})
	for _, format := range []Format{FormatJSONLine, FormatGitHub, FormatGitLab} {
		t.Run(format.String(), func(t *testing.T) {
			var rendered bytes.Buffer
			if err := Render(&rendered, report, Options{
				Format:           format,
				CurrentDirectory: currentDir,
				CaseSensitivity:  tspath.CaseSensitive,
			}); err != nil {
				t.Fatal(err)
			}
			if rendered.Len() == 0 {
				t.Fatal("machine formatter emitted no diagnostic")
			}
		})
	}
}

func TestRenderValidatesAllProjectedLocationsBeforeWriting(t *testing.T) {
	valid, currentDir := createOutputTestDiagnostic(t, SeverityError)
	for _, test := range []struct {
		name   string
		mutate func(*Diagnostic)
	}{
		{name: "negative", mutate: func(diagnostic *Diagnostic) { diagnostic.End.Column = -1 }},
		{name: "overflow", mutate: func(diagnostic *Diagnostic) { diagnostic.End.Column = math.MaxInt }},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := valid
			test.mutate(&invalid)
			for _, format := range []Format{FormatDefault, FormatJSONLine, FormatGitHub, FormatGitLab} {
				t.Run(format.String(), func(t *testing.T) {
					var rendered bytes.Buffer
					err := Render(
						&rendered,
						newTestReport([]Diagnostic{valid, invalid}, Summary{}),
						Options{Format: format, CurrentDirectory: currentDir, CaseSensitivity: tspath.CaseSensitive},
					)
					if err == nil {
						t.Fatal("invalid projected location was accepted")
					}
					if rendered.Len() != 0 {
						t.Fatalf("invalid report wrote partial output: %q", rendered.String())
					}
				})
			}
		})
	}
}

func TestRenderReturnsWriterError(t *testing.T) {
	want := errors.New("destination full")
	emptyReport := newTestReport(nil, Summary{})
	err := renderTest(failingWriter{err: want}, emptyReport, Outcome{Kind: OutcomePassed}, Options{Format: FormatGitLab})
	if !errors.Is(err, want) {
		t.Fatalf("Render error = %v, want %v", err, want)
	}

	// When the caller supplies an already-sized *bufio.Writer (>= outputBufferSize),
	// Render must reuse and flush that writer directly rather than leaving bytes
	// buffered or hiding flush errors.
	t.Run("reuses_and_flushes_caller_buffered_writer", func(t *testing.T) {
		var delivered bytes.Buffer
		callerWriter := bufio.NewWriterSize(&delivered, outputBufferSize)
		if renderErr := renderTest(callerWriter, emptyReport, Outcome{Kind: OutcomePassed}, Options{Format: FormatGitLab}); renderErr != nil {
			t.Fatal(renderErr)
		}
		if delivered.String() != "[]\n" || callerWriter.Buffered() != 0 {
			t.Fatalf("delivered = %q (%d bytes buffered), want %q (0 buffered)",
				delivered.String(), callerWriter.Buffered(), "[]\n")
		}

		failingCallerWriter := bufio.NewWriterSize(failingWriter{err: want}, outputBufferSize)
		gotErr := renderTest(failingCallerWriter, emptyReport, Outcome{Kind: OutcomePassed}, Options{Format: FormatGitLab})
		if !errors.Is(gotErr, want) || gotErr.Error() != want.Error() {
			t.Fatalf("Render with failing caller *bufio.Writer = %v, want %q", gotErr, want.Error())
		}
	})

	// An oversized row (> outputBufferSize) flushes inside diagnostic() and caches
	// the sticky destination error on bufio.Writer. Render must report that
	// failure once rather than joining it with the identical cached Flush error,
	// and streaming JSON formatters must also report the failure directly from
	// diagnostic().
	largeDiag, currentDir := createOutputTestDiagnostic(t, SeverityError)
	largeDiag.Message = strings.Repeat("x", outputBufferSize+4096)
	largeReport := newTestReport([]Diagnostic{largeDiag}, Summary{})
	for _, format := range []Format{FormatDefault, FormatJSONLine, FormatGitHub, FormatGitLab} {
		t.Run("oversized_"+format.String(), func(t *testing.T) {
			gotErr := renderTest(failingWriter{err: want}, largeReport, Outcome{Kind: OutcomeDiagnosticsFailed}, Options{
				Format:           format,
				CurrentDirectory: currentDir,
				CaseSensitivity:  tspath.CaseSensitive,
			})
			if !errors.Is(gotErr, want) {
				t.Fatalf("Render(%s) error = %v, want %v", format, gotErr, want)
			}
			if gotErr.Error() != want.Error() {
				t.Fatalf("Render(%s) duplicated sticky write error: got %q, want %q", format, gotErr.Error(), want.Error())
			}

			if format == FormatJSONLine || format == FormatGitLab {
				selected, fmtErr := newFormatter(Options{Format: format})
				if fmtErr != nil {
					t.Fatal(fmtErr)
				}
				directWriter := bufio.NewWriterSize(failingWriter{err: want}, outputBufferSize)
				if beginErr := selected.begin(directWriter, largeReport, true); beginErr != nil {
					t.Fatal(beginErr)
				}
				directErr := selected.diagnostic(directWriter, &largeDiag, "index.ts")
				if !errors.Is(directErr, want) || directErr.Error() != want.Error() {
					t.Fatalf("%s diagnostic() error = %v, want %q", format, directErr, want.Error())
				}
			}
		})
	}

	// An io.Writer may return an error struct containing an interface whose
	// dynamic value is a slice (e.g. template.ExecError wrapping scanner.ErrorList).
	// Comparing two such values panics at runtime, so Render must never pass
	// arbitrary destination errors as the target of errors.Is.
	var list scanner.ErrorList
	list.Add(token.Position{}, "sink closed")
	nonComparableErr := template.ExecError{Name: "sink", Err: list}
	smallDiag, _ := createOutputTestDiagnostic(t, SeverityError)
	smallDiag.FilePath = largeDiag.FilePath
	smallReport := newTestReport([]Diagnostic{smallDiag}, Summary{})
	for _, reportCase := range []struct {
		name             string
		report           Report
		prebufferAtLeast int
	}{
		{name: "oversized", report: largeReport},
		{name: "buffered", report: smallReport},
		{name: "caller_bufio", report: smallReport, prebufferAtLeast: outputBufferSize},
	} {
		for _, format := range []Format{FormatDefault, FormatJSONLine, FormatGitHub, FormatGitLab} {
			t.Run("non_comparable_"+reportCase.name+"_"+format.String(), func(t *testing.T) {
				reader, writer := io.Pipe()
				defer writer.Close()
				_ = reader.CloseWithError(nonComparableErr)
				var dst io.Writer = writer
				if reportCase.prebufferAtLeast > 0 {
					dst = bufio.NewWriterSize(writer, reportCase.prebufferAtLeast)
				}
				gotErr := renderTest(dst, reportCase.report, Outcome{Kind: OutcomeDiagnosticsFailed}, Options{
					Format:           format,
					CurrentDirectory: currentDir,
					CaseSensitivity:  tspath.CaseSensitive,
				})
				var execErr template.ExecError
				if !errors.As(gotErr, &execErr) {
					t.Fatalf("Render(%s) error = %T (%v), want template.ExecError", format, gotErr, gotErr)
				}
				if gotErr.Error() != nonComparableErr.Error() {
					t.Fatalf("Render(%s) error = %q, want %q", format, gotErr.Error(), nonComparableErr.Error())
				}
			})
		}
	}

	// Genuinely distinct formatter/encoding and flush errors must both be
	// preserved without comparing destination error values.
	primaryErr := errors.New("encode failed")
	buffered := bufio.NewWriter(failingWriter{err: nonComparableErr})
	if _, writeErr := buffered.WriteString("pending"); writeErr != nil {
		t.Fatal(writeErr)
	}
	joined := flushAfterFormatterError(primaryErr, buffered)
	var joinedExecErr template.ExecError
	if !errors.Is(joined, primaryErr) || !errors.As(joined, &joinedExecErr) {
		t.Fatalf("flushAfterFormatterError(%v, flush=%v) = %v, want both errors preserved", primaryErr, nonComparableErr, joined)
	}
}

func emitLargeThenSmallRowForRetentionTest(t *testing.T, selected formatter, writer *bufio.Writer) {
	t.Helper()
	if err := selected.begin(writer, Report{}, true); err != nil {
		t.Fatal(err)
	}
	large := Diagnostic{
		RuleName: "large-rule",
		FilePath: "/repo/a.ts",
		Message:  strings.Clone(strings.Repeat("m", 1<<20)),
		Severity: SeverityError,
		Start:    Position{Line: 0, Column: 0},
		End:      Position{Line: 0, Column: 5},
	}
	if err := selected.diagnostic(writer, &large, "a.ts"); err != nil {
		t.Fatal(err)
	}
	large = Diagnostic{}

	small := Diagnostic{
		RuleName: "small-rule",
		FilePath: "/repo/b.ts",
		Message:  strings.Repeat("s", 140),
		Severity: SeverityWarning,
		Start:    Position{Line: 1, Column: 2},
		End:      Position{Line: 1, Column: 6},
	}
	if err := selected.diagnostic(writer, &small, "b.ts"); err != nil {
		t.Fatal(err)
	}
	if err := selected.finish(writer, Report{}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestMachineJSONFormattersDoNotRetainLargeRowBuffers(t *testing.T) {
	const (
		formatterCount   = 16
		maxRetainedBytes = 1 << 20 // 16 retained 1 MiB scratch buffers would hold >= 16 MiB
	)
	for _, format := range []Format{FormatJSONLine, FormatGitLab} {
		t.Run("retention_"+format.String(), func(t *testing.T) {
			// Allocate one production-sized destination buffer before taking the
			// heap baseline so only extra memory retained by the live formatters
			// themselves is measured after emitting a 1 MiB row followed by a 140 B row.
			sharedWriter := bufio.NewWriterSize(io.Discard, outputBufferSize)
			formatters := make([]formatter, formatterCount)
			for i := range formatters {
				selected, err := newFormatter(Options{Format: format})
				if err != nil {
					t.Fatal(err)
				}
				formatters[i] = selected
			}

			runtime.GC()
			runtime.GC()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)

			for _, selected := range formatters {
				emitLargeThenSmallRowForRetentionTest(t, selected, sharedWriter)
			}

			runtime.GC()
			runtime.GC()
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(formatters)
			runtime.KeepAlive(sharedWriter)

			if retained := int64(after.HeapAlloc) - int64(before.HeapAlloc); retained > maxRetainedBytes {
				t.Fatalf("%s retained %d bytes on live heap across %d formatters after 1 MiB row, want <= %d",
					format, retained, formatterCount, maxRetainedBytes)
			}
		})
	}

	largeMessage := strings.Repeat("m", 1<<20)
	smallMessage := strings.Repeat("s", 140)
	diagnostics := []Diagnostic{
		{
			RuleName: "large-rule",
			FilePath: "/repo/a.ts",
			Message:  largeMessage,
			Severity: SeverityError,
			Start:    Position{Line: 0, Column: 0},
			End:      Position{Line: 0, Column: 5},
		},
		{
			RuleName: "small-rule",
			FilePath: "/repo/b.ts",
			Message:  smallMessage,
			Severity: SeverityWarning,
			Start:    Position{Line: 1, Column: 2},
			End:      Position{Line: 1, Column: 6},
		},
	}

	report := NewReport(ModeLint, diagnostics, Counts{Errors: 1, LintErrors: 1, Warnings: 1}, nil, Outcome{Kind: OutcomeDiagnosticsFailed})
	for _, format := range []Format{FormatJSONLine, FormatGitLab} {
		t.Run("serialize_"+format.String(), func(t *testing.T) {
			var out bytes.Buffer
			if err := Render(&out, report, Options{
				Format:           format,
				CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
				CaseSensitivity:  tspath.CaseSensitive,
			}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), largeMessage) || !strings.Contains(out.String(), smallMessage) {
				t.Fatalf("rendered %s output missing large or small diagnostic", format)
			}
		})
	}
}

func TestRenderRejectsUnknownFormat(t *testing.T) {
	err := renderTest(&bytes.Buffer{}, newTestReport(nil, Summary{}), Outcome{Kind: OutcomePassed}, Options{Format: Format(255)})
	if err == nil || !strings.Contains(err.Error(), "unsupported output format") {
		t.Fatalf("Render error = %v", err)
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write(_ []byte) (int, error) { return 0, w.err }

func createOutputTestDiagnostic(t *testing.T, severity Severity) (Diagnostic, tspath.RootedDirectoryPath) {
	t.Helper()
	dir := t.TempDir()
	source := "const value = 1;\n"
	projectedSource, err := NewDiagnosticSource(source, []int{0, len(source)})
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(source, "value")
	return Diagnostic{
		RuleName: "test-rule",
		FilePath: filepath.Join(dir, "index.ts"),
		Range: TextRange{
			Start: start,
			End:   start + len("value"),
		},
		Start:    Position{Line: 0, Column: start},
		End:      Position{Line: 0, Column: start + len("value")},
		Source:   projectedSource,
		Message:  "test message",
		Severity: severity,
	}, tspath.RootedDirectoryPathFromAbsolute(dir)
}

func BenchmarkJSONLineFormatter(b *testing.B) {
	diagnostic := Diagnostic{
		RuleName: "@typescript-eslint/no-unused-vars",
		FilePath: "/repo/packages/app/src/components/App.tsx",
		Range:    TextRange{Start: 42, End: 55},
		Start:    Position{Line: 3, Column: 8},
		End:      Position{Line: 3, Column: 21},
		Message:  "Unexpected '<div class=\"app\">' & unused value in component\u2028render.",
		Severity: SeverityWarning,
	}
	b.Run("row", func(b *testing.B) {
		formatter, err := newFormatter(Options{Format: FormatJSONLine})
		if err != nil {
			b.Fatal(err)
		}
		writer := bufio.NewWriterSize(io.Discard, outputBufferSize)
		if err := formatter.diagnostic(writer, &diagnostic, "packages/app/src/components/App.tsx"); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := formatter.diagnostic(writer, &diagnostic, "packages/app/src/components/App.tsx"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("render_2000", func(b *testing.B) {
		diagnostics := make([]Diagnostic, 2000)
		for i := range diagnostics {
			diagnostics[i] = diagnostic
		}
		report := NewReport(ModeLint, diagnostics, Counts{Warnings: len(diagnostics)}, nil, Outcome{Kind: OutcomePassed})
		options := Options{
			Format:           FormatJSONLine,
			CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
			CaseSensitivity:  tspath.CaseSensitive,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := Render(io.Discard, report, options); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkGitLabFormatter(b *testing.B) {
	diagnostic := Diagnostic{
		RuleName: "@typescript-eslint/no-unused-vars",
		FilePath: "/repo/packages/app/src/components/App.tsx",
		Range:    TextRange{Start: 42, End: 55},
		Start:    Position{Line: 3, Column: 8},
		End:      Position{Line: 3, Column: 21},
		Message:  "Unexpected '<div class=\"app\">' & unused value in component\u2028render.",
		Severity: SeverityWarning,
	}
	const distinctPathCount = 4096
	paths := make([]string, distinctPathCount)
	for i := range paths {
		paths[i] = "packages/app/src/components/file-" + strconv.Itoa(i) + ".tsx"
	}
	b.Run("row", func(b *testing.B) {
		formatter := newGitLabFormatter()
		writer := bufio.NewWriterSize(io.Discard, outputBufferSize)
		if err := formatter.begin(writer, Report{}, true); err != nil {
			b.Fatal(err)
		}
		for _, relPath := range paths {
			if err := formatter.diagnostic(writer, &diagnostic, relPath); err != nil {
				b.Fatal(err)
			}
		}
		clear(formatter.fingerprints.emitted)
		index := 0
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if index == distinctPathCount {
				clear(formatter.fingerprints.emitted)
				index = 0
			}
			if err := formatter.diagnostic(writer, &diagnostic, paths[index]); err != nil {
				b.Fatal(err)
			}
			index++
		}
	})
	b.Run("render_2000", func(b *testing.B) {
		diagnostics := make([]Diagnostic, 2000)
		for i := range diagnostics {
			d := diagnostic
			d.FilePath = "/repo/" + paths[i]
			diagnostics[i] = d
		}
		report := NewReport(ModeLint, diagnostics, Counts{Warnings: len(diagnostics)}, nil, Outcome{Kind: OutcomePassed})
		options := Options{
			Format:           FormatGitLab,
			CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
			CaseSensitivity:  tspath.CaseSensitive,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := Render(io.Discard, report, options); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("render_10000", func(b *testing.B) {
		diagnostics := make([]Diagnostic, 10000)
		for i := range diagnostics {
			d := diagnostic
			d.FilePath = "/repo/" + paths[i%distinctPathCount]
			d.Start.Line = i / distinctPathCount
			d.End.Line = i / distinctPathCount
			diagnostics[i] = d
		}
		report := NewReport(ModeLint, diagnostics, Counts{Warnings: len(diagnostics)}, nil, Outcome{Kind: OutcomePassed})
		options := Options{
			Format:           FormatGitLab,
			CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
			CaseSensitivity:  tspath.CaseSensitive,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := Render(io.Discard, report, options); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("render_2000_duplicates", func(b *testing.B) {
		diagnostics := make([]Diagnostic, 2000)
		for i := range diagnostics {
			d := diagnostic
			d.FilePath = "/repo/" + paths[i%100]
			diagnostics[i] = d
		}
		report := NewReport(ModeLint, diagnostics, Counts{Warnings: len(diagnostics)}, nil, Outcome{Kind: OutcomePassed})
		options := Options{
			Format:           FormatGitLab,
			CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
			CaseSensitivity:  tspath.CaseSensitive,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := Render(io.Discard, report, options); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkRenderPreallocatedWriter(b *testing.B) {
	writer := bufio.NewWriterSize(io.Discard, outputBufferSize)
	report := newTestReport(nil, Summary{})
	options := Options{Format: FormatGitLab}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := Render(writer, report, options); err != nil {
			b.Fatal(err)
		}
	}
}

func makeBenchmarkDefaultDiagnostics(b *testing.B, count int) []Diagnostic {
	b.Helper()
	sourceText := strings.Join([]string{
		"export function compute(input: number): number {",
		"  const alpha = input + 1;",
		"  const beta = alpha * 2;",
		"  const gamma = beta + 3;",
		"  const delta = gamma - 4;",
		"  const epsilon = delta * 5;",
		"  return epsilon;",
		"}",
		"",
	}, "\n")
	lineStarts := []int{0}
	for i := range len(sourceText) {
		if sourceText[i] == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	source, err := NewDiagnosticSource(sourceText, lineStarts)
	if err != nil {
		b.Fatal(err)
	}
	rules := []string{
		"@typescript-eslint/no-unused-vars",
		"no-console",
		"prefer-const",
		"eqeqeq",
	}
	messages := []string{
		"Unexpected unused variable 'alpha' in function body.",
		"Unexpected console statement.\nConsider removing it before shipping.",
	}
	diagnostics := make([]Diagnostic, count)
	for i := range diagnostics {
		severity := SeverityWarning
		if i%2 == 0 {
			severity = SeverityError
		}
		// Alternate between single-line and multi-line (folded) spans.
		startLine, endLine := 1, 1
		if i%5 == 0 {
			startLine, endLine = 1, 6
		}
		startOff := int(source.lineStarts[startLine]) + 2
		endOff := int(source.lineStarts[endLine]) + 14
		diagnostics[i] = Diagnostic{
			RuleName: rules[i%len(rules)],
			FilePath: "/repo/packages/app/src/components/file-" + strconv.Itoa(i%128) + ".tsx",
			Range:    TextRange{Start: startOff, End: endOff},
			Start:    Position{Line: startLine, Column: 2},
			End:      Position{Line: endLine, Column: 14},
			Source:   source,
			Message:  messages[i%len(messages)],
			Severity: severity,
		}
	}
	return diagnostics
}

func BenchmarkDefaultFormatter(b *testing.B) {
	for _, colorCase := range []struct {
		name    string
		enabled bool
	}{
		{name: "color", enabled: true},
		{name: "no_color", enabled: false},
	} {
		b.Run(colorCase.name, func(b *testing.B) {
			b.Run("row", func(b *testing.B) {
				diagnostics := makeBenchmarkDefaultDiagnostics(b, 16)
				formatter, err := newFormatter(Options{Format: FormatDefault, ColorEnabled: colorCase.enabled})
				if err != nil {
					b.Fatal(err)
				}
				writer := bufio.NewWriterSize(io.Discard, outputBufferSize)
				if err := formatter.begin(writer, Report{}, true); err != nil {
					b.Fatal(err)
				}
				index := 0
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					d := &diagnostics[index%len(diagnostics)]
					if err := formatter.diagnostic(writer, d, "packages/app/src/components/App.tsx"); err != nil {
						b.Fatal(err)
					}
					index++
				}
			})
			for _, count := range []int{2000, 10000} {
				b.Run("render_"+strconv.Itoa(count), func(b *testing.B) {
					diagnostics := makeBenchmarkDefaultDiagnostics(b, count)
					report := newTestReport(diagnostics, Summary{Files: 128, Rules: 4, Threads: 4})
					options := Options{
						Format:           FormatDefault,
						ColorEnabled:     colorCase.enabled,
						CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
						CaseSensitivity:  tspath.CaseSensitive,
					}
					b.ReportAllocs()
					b.ResetTimer()
					for b.Loop() {
						if err := Render(io.Discard, report, options); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}

func BenchmarkGitHubFormatter(b *testing.B) {
	diagnostics := make([]Diagnostic, 10000)
	messages := []string{
		"Unexpected unused variable 'value' in component.",
		"Invalid syntax 100%: line 1\r\nline 2, expected ':'",
	}
	rules := []string{
		"@typescript-eslint/no-unused-vars",
		"custom:rule,name%1",
	}
	for i := range diagnostics {
		severity := SeverityWarning
		if i%2 == 0 {
			severity = SeverityError
		}
		diagnostics[i] = Diagnostic{
			RuleName: rules[i%len(rules)],
			FilePath: "/repo/packages/app/src/components/file-" + strconv.Itoa(i%256) + ".tsx",
			Start:    Position{Line: (i % 500) + 1, Column: 8},
			End:      Position{Line: (i % 500) + 1, Column: 21},
			Message:  messages[i%len(messages)],
			Severity: severity,
		}
	}
	b.Run("row", func(b *testing.B) {
		formatter, err := newFormatter(Options{Format: FormatGitHub})
		if err != nil {
			b.Fatal(err)
		}
		writer := bufio.NewWriterSize(io.Discard, outputBufferSize)
		index := 0
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			d := &diagnostics[index%2]
			if err := formatter.diagnostic(writer, d, "packages/app/src/components/App.tsx"); err != nil {
				b.Fatal(err)
			}
			index++
		}
	})
	for _, count := range []int{2000, 10000} {
		b.Run("render_"+strconv.Itoa(count), func(b *testing.B) {
			report := NewReport(ModeLint, diagnostics[:count], Counts{Errors: count / 2, Warnings: count / 2}, nil, Outcome{Kind: OutcomeDiagnosticsFailed})
			options := Options{
				Format:           FormatGitHub,
				CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
				CaseSensitivity:  tspath.CaseSensitive,
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := Render(io.Discard, report, options); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
