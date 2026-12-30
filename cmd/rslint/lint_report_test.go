package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/output"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type gatedStartWriter struct {
	entered chan<- string
	release <-chan struct{}
}

type cancelAfterWriteWriter struct {
	dst    *bytes.Buffer
	cancel context.CancelFunc
}

func (w cancelAfterWriteWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	w.cancel()
	return n, err
}

func (w gatedStartWriter) Write(p []byte) (int, error) {
	w.entered <- string(p)
	<-w.release
	return len(p), nil
}

func TestLintReportOutcome(t *testing.T) {
	tests := []struct {
		name        string
		counts      output.Counts
		maxWarnings int
		want        output.Outcome
	}{
		{
			name:        "warnings below limit",
			counts:      output.Counts{Warnings: 1},
			maxWarnings: 2,
			want:        output.Outcome{Kind: output.OutcomePassed},
		},
		{
			name:        "warnings equal limit",
			counts:      output.Counts{Warnings: 2},
			maxWarnings: 2,
			want:        output.Outcome{Kind: output.OutcomePassed},
		},
		{
			name:        "warnings exceed limit",
			counts:      output.Counts{Warnings: 3},
			maxWarnings: 2,
			want: output.Outcome{
				Kind:         output.OutcomeWarningLimitExceeded,
				WarningLimit: 2,
			},
		},
		{
			name:        "disabled warning limit",
			counts:      output.Counts{Warnings: 3},
			maxWarnings: -1,
			want:        output.Outcome{Kind: output.OutcomePassed},
		},
		{
			name:        "diagnostics take priority over warning limit",
			counts:      output.Counts{Errors: 1, Warnings: 3},
			maxWarnings: 0,
			want:        output.Outcome{Kind: output.OutcomeDiagnosticsFailed},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := lintReportOutcome(test.counts, test.maxWarnings); got != test.want {
				t.Fatalf("lintReportOutcome(%+v, %d) = %+v, want %+v", test.counts, test.maxWarnings, got, test.want)
			}
		})
	}
}

func TestAssembleLintReportProjectsCountsAndOutcomeOnce(t *testing.T) {
	errorDiagnostic, comparePaths := createTestDiagnostic(t, "const value = 1;\n", 6, 11)
	errorDiagnostic.Origin = rule.DiagnosticOriginTypeScript
	warningDiagnostic := errorDiagnostic
	warningDiagnostic.RuleName = "warning-rule"
	warningDiagnostic.Message.Description = "warning message"
	warningDiagnostic.Severity = rule.SeverityWarning
	warningDiagnostic.Origin = rule.DiagnosticOriginLint

	report, err := assembleLintReport(lintReportInput{
		Mode:        output.ModeLintAndTypeCheck,
		Diagnostics: []rule.RuleDiagnostic{errorDiagnostic, warningDiagnostic},
		MaxWarnings: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := report.Counts(), (output.Counts{
		Errors: 1, Warnings: 1, TypeErrors: 1,
	}); got != want {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}
	if got := report.Outcome(); got.Kind != output.OutcomeDiagnosticsFailed {
		t.Fatalf("outcome = %+v, want diagnostic failure precedence", got)
	}

	var rendered bytes.Buffer
	if err := output.Render(&rendered, report, output.Options{
		Format:           output.FormatJSONLine,
		CurrentDirectory: comparePaths,
		CaseSensitivity:  tspath.CaseSensitive,
	}); err != nil {
		t.Fatal(err)
	}
	got := rendered.String()
	if !strings.Contains(got, `"message":"Test diagnostic"`) ||
		!strings.Contains(got, `"message":"warning message"`) ||
		!strings.Contains(got, `"line":1`) {
		t.Fatalf("projected machine report = %q", got)
	}
}

func TestAssembleLintReportQuietSkipsWarningSourceProjection(t *testing.T) {
	sfWarn := &benchTextSourceFile{text: "const warnOnly = 1;\n"}
	sfErr := &benchTextSourceFile{text: "const errOnly = 2;\n"}

	diagnostics := []rule.RuleDiagnostic{
		{
			RuleName:   "warn-rule",
			SourceFile: sfWarn,
			FilePath:   "/repo/warn.ts",
			Range:      core.NewTextRange(6, 14),
			Message:    rule.RuleMessage{Id: "w", Description: "warning message"},
			Severity:   rule.SeverityWarning,
			Origin:     rule.DiagnosticOriginLint,
		},
		{
			RuleName:   "err-rule",
			SourceFile: sfErr,
			FilePath:   "/repo/err.ts",
			Range:      core.NewTextRange(6, 13),
			Message:    rule.RuleMessage{Id: "e", Description: "error message"},
			Severity:   rule.SeverityError,
			Origin:     rule.DiagnosticOriginLint,
		},
	}

	report, err := assembleLintReport(lintReportInput{
		Mode:          output.ModeLint,
		Diagnostics:   diagnostics,
		Summary:       &output.Summary{Files: 2, Rules: 2, Threads: 1},
		MaxWarnings:   0,
		IncludeSource: true,
		Quiet:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := report.Counts(), (output.Counts{Errors: 1, LintErrors: 1, Warnings: 1}); got != want {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}

	var rendered bytes.Buffer
	if err := output.Render(&rendered, report, output.Options{
		Format:           output.FormatDefault,
		CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
		CaseSensitivity:  tspath.CaseSensitive,
		Quiet:            true,
	}); err != nil {
		t.Fatal(err)
	}
	out := rendered.String()
	if !strings.Contains(out, "error message") || !strings.Contains(out, "const errOnly = 2;") {
		t.Fatalf("quiet default report missing error code frame:\n%s", out)
	}
	if strings.Contains(out, "warning message") || strings.Contains(out, "const warnOnly = 1;") {
		t.Fatalf("quiet default report rendered warning:\n%s", out)
	}

	// Verify warning-only quiet report preserves --max-warnings failure outcome
	// while still avoiding DiagnosticSource retention for the skipped warning.
	warnOnlyReport, err := assembleLintReport(lintReportInput{
		Mode:          output.ModeLint,
		Diagnostics:   diagnostics[:1],
		Summary:       &output.Summary{Files: 1, Rules: 1, Threads: 1},
		MaxWarnings:   0,
		IncludeSource: true,
		Quiet:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := warnOnlyReport.Outcome(); got.Kind != output.OutcomeWarningLimitExceeded {
		t.Fatalf("quiet warning-only outcome = %+v, want OutcomeWarningLimitExceeded", got)
	}
	rendered.Reset()
	if err := output.Render(&rendered, warnOnlyReport, output.Options{
		Format:           output.FormatDefault,
		CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
		CaseSensitivity:  tspath.CaseSensitive,
		Quiet:            true,
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered.String(), "1 warning exceeded the configured limit of 0") {
		t.Fatalf("quiet warning-limit summary missing:\n%s", rendered.String())
	}
}

func TestFilterQuietDiagnosticsPreservesCountsOrderValidationAndReclaimsSources(t *testing.T) {
	sfErr1 := &benchTextSourceFile{text: "const errOne = 1;\n"}
	sfErr2 := &benchTextSourceFile{text: "const errTwo = 2;\n"}
	diags, weakWarn := func() ([]rule.RuleDiagnostic, weak.Pointer[benchTextSourceFile]) {
		sfWarn := &benchTextSourceFile{text: "const warnOnly = 1;\n"}
		return []rule.RuleDiagnostic{
			{
				RuleName:   "warn-a",
				SourceFile: sfWarn,
				FilePath:   "/repo/w1.ts",
				Range:      core.NewTextRange(6, 14),
				Message:    rule.RuleMessage{Id: "w", Description: "warn a"},
				Severity:   rule.SeverityWarning,
				Origin:     rule.DiagnosticOriginLint,
			},
			{
				RuleName:   "err-1",
				SourceFile: sfErr1,
				FilePath:   "/repo/e1.ts",
				Range:      core.NewTextRange(6, 12),
				Message:    rule.RuleMessage{Id: "e1", Description: "err one"},
				Severity:   rule.SeverityError,
				Origin:     rule.DiagnosticOriginLint,
			},
			{
				RuleName:   "off-rule",
				SourceFile: sfWarn,
				FilePath:   "/repo/w2.ts",
				Range:      core.NewTextRange(6, 14),
				Message:    rule.RuleMessage{Id: "o", Description: "off"},
				Severity:   rule.SeverityOff,
				Origin:     rule.DiagnosticOriginLint,
			},
			{
				RuleName:   "warn-b",
				SourceFile: sfWarn,
				FilePath:   "/repo/w3.ts",
				Range:      core.NewTextRange(6, 14),
				Message:    rule.RuleMessage{Id: "w", Description: "warn b"},
				Severity:   rule.SeverityWarning,
				Origin:     rule.DiagnosticOriginLint,
			},
			{
				RuleName:   "err-2",
				SourceFile: sfErr2,
				FilePath:   "/repo/e2.ts",
				Range:      core.NewTextRange(6, 12),
				Message:    rule.RuleMessage{Id: "e2", Description: "err two"},
				Severity:   rule.SeverityError,
				Origin:     rule.DiagnosticOriginLint,
			},
		}, weak.Make(sfWarn)
	}()

	filtered, hiddenWarnings, err := filterQuietDiagnostics(diags)
	if err != nil {
		t.Fatal(err)
	}
	if hiddenWarnings != 2 {
		t.Fatalf("hiddenWarnings = %d, want 2", hiddenWarnings)
	}
	if len(filtered) != 2 || filtered[0].RuleName != "err-1" || filtered[1].RuleName != "err-2" {
		t.Fatalf("filtered diagnostics = %+v, want [err-1 err-2]", filtered)
	}
	// Tail slots of diags must have been cleared so skipped warning sources can be collected.
	runtime.GC()
	runtime.GC()
	if weakWarn.Value() != nil {
		t.Fatal("filtered warning SourceFile remained reachable in backing slice tail")
	}
	runtime.KeepAlive(diags)

	// Malformed warning is still rejected by filterQuietDiagnostics.
	_, _, err = filterQuietDiagnostics([]rule.RuleDiagnostic{{
		RuleName: "broken-warn",
		FilePath: "/repo/broken.ts",
		Severity: rule.SeverityWarning,
		Origin:   rule.DiagnosticOriginLint,
	}})
	if err == nil || !strings.Contains(err.Error(), "has no source file") {
		t.Fatalf("filterQuietDiagnostics malformed warning error = %v, want missing source file", err)
	}

	// Unknown severity is kept so assembleLintReport rejects it identically.
	unknownDiag := rule.RuleDiagnostic{
		RuleName:   "unknown-sev",
		SourceFile: sfErr1,
		FilePath:   "/repo/e1.ts",
		Range:      core.NewTextRange(0, 5),
		Severity:   rule.DiagnosticSeverity(255),
		Origin:     rule.DiagnosticOriginLint,
	}
	keptUnknown, hidden, err := filterQuietDiagnostics([]rule.RuleDiagnostic{unknownDiag})
	if err != nil || hidden != 0 || len(keptUnknown) != 1 {
		t.Fatalf("unknown severity filter = (%d, %d, %v), want (1, 0, nil)", len(keptUnknown), hidden, err)
	}
	if _, err := assembleLintReport(lintReportInput{
		Mode:        output.ModeLint,
		Diagnostics: keptUnknown,
		Quiet:       true,
	}); err == nil || !strings.Contains(err.Error(), "invalid diagnostic severity 255") {
		t.Fatalf("assembleLintReport unknown severity error = %v, want invalid severity", err)
	}
}

func TestCLIQuietWithMaxWarningsAndMixedDiagnostics(t *testing.T) {
	dir := t.TempDir()
	warnFile := filepath.Join(dir, "warn.js")
	errFile := filepath.Join(dir, "err.js")
	if err := os.WriteFile(warnFile, []byte("debugger;\ndebugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(errFile, []byte("var x = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Warnings-only with --quiet and --max-warnings=0 fails identically in default & jsonline formats.
	warnOnlyBase := lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"*.js"},
			Rules: rslintconfig.Rules{"no-debugger": "warn"},
		}}),
		Quiet:          true,
		MaxWarnings:    0,
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{warnFile},
	}

	defaultArgs := warnOnlyBase
	defaultArgs.Format = "default"
	code, stdout, stderr := runLintCommandForTest(t, dir, defaultArgs)
	if code != 1 {
		t.Fatalf("quiet default max-warnings exit = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, "no-debugger") {
		t.Fatalf("quiet default output rendered hidden warning:\n%s", stdout)
	}
	if !strings.Contains(stdout, "2 warnings exceeded the configured limit of 0") {
		t.Fatalf("quiet default output missing warning-limit summary:\n%s", stdout)
	}

	machineArgs := warnOnlyBase
	machineArgs.Format = "jsonline"
	code, stdout, stderr = runLintCommandForTest(t, dir, machineArgs)
	if code != 1 {
		t.Fatalf("quiet jsonline max-warnings exit = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("quiet jsonline stdout rendered hidden warnings: %q", stdout)
	}
	if !strings.Contains(stderr, "Rslint found too many warnings (maximum: 0).") {
		t.Fatalf("quiet jsonline stderr missing legacy warning-limit line: %q", stderr)
	}

	// Warnings within budget pass with exit 0 while still reporting hidden warning count in summary.
	withinLimit := defaultArgs
	withinLimit.MaxWarnings = 2
	code, stdout, stderr = runLintCommandForTest(t, dir, withinLimit)
	if code != 0 {
		t.Fatalf("quiet within-limit exit = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, "no-debugger") || !strings.Contains(stdout, "2 warnings") {
		t.Fatalf("quiet within-limit output unexpected:\n%s", stdout)
	}

	// Mixed errors and warnings render only errors while preserving total warning count.
	mixedArgs := lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"*.js"},
			Rules: rslintconfig.Rules{
				"no-debugger": "warn",
				"no-var":      "error",
			},
		}}),
		Format:         "default",
		Quiet:          true,
		MaxWarnings:    -1,
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{warnFile, errFile},
	}
	code, stdout, stderr = runLintCommandForTest(t, dir, mixedArgs)
	if code != 1 {
		t.Fatalf("quiet mixed exit = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "no-var") || strings.Contains(stdout, "no-debugger") {
		t.Fatalf("quiet mixed output filtering wrong:\n%s", stdout)
	}
	if !strings.Contains(stdout, "1 error") || !strings.Contains(stdout, "2 warnings") {
		t.Fatalf("quiet mixed summary counts wrong:\n%s", stdout)
	}
}

func TestAssembleLintReportQuietPreallocatesVisibleDiagnostics(t *testing.T) {
	baseErrors := buildBenchmarkLintReportDiagnostics(20, 10, 50)
	for i := range baseErrors {
		baseErrors[i].Severity = rule.SeverityError
	}
	scratch := make([]rule.RuleDiagnostic, len(baseErrors))

	// Pre-filtered errors-only quiet report should allocate the diagnostic slice once,
	// matching non-quiet assembly.
	allocs := testing.AllocsPerRun(5, func() {
		copy(scratch, baseErrors)
		filtered, hidden, err := filterQuietDiagnostics(scratch)
		if err != nil || hidden != 0 {
			t.Fatalf("filterQuietDiagnostics = (%d, %v), want (0, nil)", hidden, err)
		}
		report, err := assembleLintReport(lintReportInput{
			Mode:               output.ModeLint,
			Diagnostics:        filtered,
			MaxWarnings:        -1,
			HiddenWarnings:     hidden,
			Quiet:              true,
			ConsumeDiagnostics: true,
		})
		if err != nil || report.Counts().Errors != len(baseErrors) {
			t.Fatalf("assembleLintReport errors = %d, err = %v", report.Counts().Errors, err)
		}
	})
	if allocs > 1 {
		t.Fatalf("quiet errors-only report allocs = %v, want <= 1", allocs)
	}

	// Unfiltered warnings-only quiet report must still perform zero allocations.
	baseWarnings := buildBenchmarkLintReportDiagnostics(20, 10, 50)
	warnAllocs := testing.AllocsPerRun(5, func() {
		copy(scratch, baseWarnings)
		report, err := assembleLintReport(lintReportInput{
			Mode:               output.ModeLint,
			Diagnostics:        scratch,
			MaxWarnings:        -1,
			Quiet:              true,
			ConsumeDiagnostics: true,
		})
		if err != nil || report.Counts().Warnings != len(baseWarnings) {
			t.Fatalf("assembleLintReport warnings = %d, err = %v", report.Counts().Warnings, err)
		}
	})
	if warnAllocs != 0 {
		t.Fatalf("quiet warnings-only report allocs = %v, want 0", warnAllocs)
	}
}

func TestAssembleLintReportRejectsIncompleteDomainDiagnostic(t *testing.T) {
	_, err := assembleLintReport(lintReportInput{
		Mode: output.ModeLint,
		Diagnostics: []rule.RuleDiagnostic{{
			RuleName: "broken",
			FilePath: "/repo/broken.ts",
			Severity: rule.SeverityError,
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "has no source file") {
		t.Fatalf("assemble error = %v, want missing source rejection", err)
	}
}

func TestAssembleLintReportRejectsUnknownDiagnosticClassifications(t *testing.T) {
	diagnostic, _ := createTestDiagnostic(t, "const value = 1;\n", 6, 11)
	for _, test := range []struct {
		name   string
		mutate func(*rule.RuleDiagnostic)
		want   string
	}{
		{
			name: "severity",
			mutate: func(diagnostic *rule.RuleDiagnostic) {
				diagnostic.Severity = rule.DiagnosticSeverity(255)
			},
			want: "invalid diagnostic severity 255",
		},
		{
			name: "origin",
			mutate: func(diagnostic *rule.RuleDiagnostic) {
				diagnostic.Origin = rule.DiagnosticOrigin(255)
			},
			want: "invalid diagnostic origin 255",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := diagnostic
			test.mutate(&invalid)
			_, err := assembleLintReport(lintReportInput{
				Mode:        output.ModeLint,
				Diagnostics: []rule.RuleDiagnostic{invalid},
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("assemble error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRenderLintReportStopsBeforeCompletedStatusAfterCancellation(t *testing.T) {
	t.Run("canceled before report", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var dst bytes.Buffer
		report, reportErr := assembleLintReport(lintReportInput{
			Mode:    output.ModeLint,
			Summary: &output.Summary{},
		})
		if reportErr != nil {
			t.Fatal(reportErr)
		}
		err := renderLintReport(
			ctx,
			&dst,
			report,
			output.Options{Format: output.FormatDefault},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("render error = %v, want context.Canceled", err)
		}
		if dst.Len() != 0 {
			t.Fatalf("canceled report wrote output: %q", dst.String())
		}
	})

	t.Run("canceled after diagnostics flush", func(t *testing.T) {
		diagnostic, comparePaths := createTestDiagnostic(t, "debugger;\n", 0, 8)
		report, reportErr := assembleLintReport(lintReportInput{
			Mode:        output.ModeLint,
			Diagnostics: []rule.RuleDiagnostic{diagnostic},
			Summary: &output.Summary{
				Files:     1,
				Rules:     1,
				Threads:   1,
				StartedAt: time.Now(),
			},
			MaxWarnings:   -1,
			IncludeSource: true,
		})
		if reportErr != nil {
			t.Fatal(reportErr)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var dst bytes.Buffer
		err := renderLintReport(
			ctx,
			cancelAfterWriteWriter{dst: &dst, cancel: cancel},
			report,
			output.Options{
				Format:           output.FormatDefault,
				CurrentDirectory: comparePaths,
				CaseSensitivity:  tspath.CaseSensitive,
			},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("render error = %v, want context.Canceled", err)
		}
		got := dst.String()
		if !strings.Contains(got, "test-rule") {
			t.Fatalf("test did not reach the diagnostics flush: %q", got)
		}
		if strings.Contains(got, "Lint failed") || strings.Contains(got, "success") {
			t.Fatalf("canceled report committed a completed status: %q", got)
		}
	})
}

func TestCLIWarningLimitStatusAndMachineCompatibility(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "index.js")
	if err := os.WriteFile(filePath, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseArgs := lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"*.js"},
			Rules: rslintconfig.Rules{"no-debugger": "warn"},
		}}),
		MaxWarnings:    0,
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{filePath},
	}

	defaultArgs := baseArgs
	defaultArgs.Format = "default"
	code, stdout, stderr := runLintCommandForTest(t, dir, defaultArgs)
	if code != 1 {
		t.Fatalf("default warning-limit exit = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.HasPrefix(stdout, "start   Linting...\n\n") ||
		!strings.Contains(stdout, "error   Lint failed in ") ||
		!strings.Contains(stdout, "1 warning exceeded the configured limit of 0") {
		t.Fatalf("default warning-limit output = %q", stdout)
	}
	if strings.Contains(stdout, "success") || strings.Contains(stderr, "too many warnings") {
		t.Fatalf("default warning-limit produced conflicting output: stdout=%q stderr=%q", stdout, stderr)
	}

	machineArgs := baseArgs
	machineArgs.Format = "jsonline"
	machineArgs.Timing = true
	code, stdout, stderr = runLintCommandForTest(t, dir, machineArgs)
	if code != 1 {
		t.Fatalf("machine warning-limit exit = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, "start   ") || strings.Contains(stdout, "Lint failed") || !strings.HasPrefix(stdout, "{") {
		t.Fatalf("machine stdout changed shape: %q", stdout)
	}
	legacy := "Rslint found too many warnings (maximum: 0)."
	if !strings.Contains(stderr, legacy) {
		t.Fatalf("machine warning-limit stderr lost legacy message: %q", stderr)
	}
	if table := strings.Index(stderr, "Rule "); table < strings.Index(stderr, legacy) {
		t.Fatalf("timing table was not emitted last: %q", stderr)
	}
}

func TestCLIEmptyDefaultCompletesButMachineFormatStaysSilent(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "ignored.js")
	if err := os.WriteFile(filePath, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseArgs := lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{
			{Ignores: []string{"ignored.js"}},
			{Rules: rslintconfig.Rules{"no-debugger": "error"}},
		}),
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{filePath},
	}

	defaultArgs := baseArgs
	defaultArgs.Format = "default"
	code, stdout, _ := runLintCommandForTest(t, dir, defaultArgs)
	if code != 0 || !strings.HasPrefix(stdout, "start   Linting...\n") ||
		!strings.Contains(stdout, "success No files to lint in ") {
		t.Fatalf("default empty result: code=%d stdout=%q", code, stdout)
	}

	machineArgs := baseArgs
	machineArgs.Format = "jsonline"
	code, stdout, _ = runLintCommandForTest(t, dir, machineArgs)
	if code != 0 || stdout != "" {
		t.Fatalf("machine empty result changed: code=%d stdout=%q", code, stdout)
	}
}

func TestTypeCheckOnlyTimingDoesNotEmitRuleTable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, "index.ts"),
		[]byte("export const value: number = 1;\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "tsconfig.json"),
		[]byte(`{"files":["index.ts"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
				},
			},
		}}),
		TypeCheck:      true,
		TypeCheckOnly:  true,
		Timing:         true,
		Format:         "default",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 0 {
		t.Fatalf("type-check-only exit = %d, stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.HasPrefix(stdout, "start   Type checking...\n") ||
		!strings.Contains(stdout, "success Type check passed in ") ||
		!strings.Contains(stdout, "(1 file, 1 thread)") ||
		strings.Contains(stdout, "rule") {
		t.Fatalf("type-check-only lifecycle output = %q", stdout)
	}
	if stderr != "" {
		t.Fatalf("type-check-only --timing emitted a rule table: %q", stderr)
	}
}

func TestDefaultStartWriterCompletesBeforePostStartWarnings(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "ignored.js")
	if err := os.WriteFile(filePath, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdoutFile, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stdoutFile.Close()
	stderrFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stderrFile.Close()

	t.Chdir(dir)
	originalStdout, originalStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdoutFile, stderrFile
	defer func() { os.Stdout, os.Stderr = originalStdout, originalStderr }()

	startEntered := make(chan string, 1)
	releaseStart := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(releaseStart)
		}
	}()
	codeCh := make(chan int, 1)
	args := lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{
			{Ignores: []string{"ignored.js"}},
			{Rules: rslintconfig.Rules{"no-debugger": "error"}},
		}),
		Format:         "default",
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{filePath},
		StartWriter: gatedStartWriter{
			entered: startEntered,
			release: releaseStart,
		},
	}
	prepareCommandCatalogForTest(tspath.NormalizePath(dir), &args)
	go func() {
		codeCh <- handleLintCommand(args, context.Background(), nil)
	}()

	select {
	case start := <-startEntered:
		if start != "start   Linting...\n" {
			t.Fatalf("start output = %q", start)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("start writer was not called")
	}
	if err := stderrFile.Sync(); err != nil {
		t.Fatal(err)
	}
	stderrInfo, err := stderrFile.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if stderrInfo.Size() != 0 {
		t.Fatalf("post-start warning was written before start acknowledgement; stderr bytes=%d", stderrInfo.Size())
	}

	close(releaseStart)
	released = true
	var code int
	select {
	case code = <-codeCh:
	case <-time.After(5 * time.Second):
		t.Fatal("lint command did not complete after start acknowledgement")
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if err := stderrFile.Sync(); err != nil {
		t.Fatal(err)
	}
	stderr, err := os.ReadFile(stderrFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stderr), "warning: ignored.js is ignored because of a matching ignore pattern") {
		t.Fatalf("post-start warning missing after acknowledgement: %q", stderr)
	}
	if err := stdoutFile.Sync(); err != nil {
		t.Fatal(err)
	}
	stdout, err := os.ReadFile(stdoutFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stdout), "success No files to lint in ") {
		t.Fatalf("terminal status missing after acknowledgement: %q", stdout)
	}
}

func TestLintReportFileCountUsesCanonicalUnion(t *testing.T) {
	targets := []target.File{
		{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/a.ts", CanonicalPath: "/physical/a.ts"}},
		{PathIdentity: rslintconfig.PathIdentity{Path: "/repo/b.ts", CanonicalPath: "/physical/b.ts"}},
		// A second lexical spelling of the same physical target must not count.
		{PathIdentity: rslintconfig.PathIdentity{Path: "/alias/a.ts", CanonicalPath: "/physical/a.ts"}},
	}
	roots := []string{
		rslintconfig.ExactPathID("/physical/b.ts"),
		rslintconfig.ExactPathID("/physical/c.ts"),
		rslintconfig.ExactPathID("/physical/c.ts"),
	}

	tests := []struct {
		name string
		mode output.Mode
		want int
	}{
		{name: "lint targets", mode: output.ModeLint, want: 2},
		{name: "type-check roots", mode: output.ModeTypeCheckOnly, want: 2},
		{name: "combined union", mode: output.ModeLintAndTypeCheck, want: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := lintReportFileCount(test.mode, targets, roots); got != test.want {
				t.Fatalf("lintReportFileCount() = %d, want %d", got, test.want)
			}
		})
	}
}

func TestAssembleLintReportConsumesDiagnosticsAndReclaimsSources(t *testing.T) {
	buildDiagnostics := func() ([]rule.RuleDiagnostic, []weak.Pointer[benchTextSourceFile]) {
		diagnostics := make([]rule.RuleDiagnostic, 0, 6)
		weakSources := make([]weak.Pointer[benchTextSourceFile], 0, 3)
		for fileIndex := range 3 {
			text := strings.Repeat(fmt.Sprintf("const item%d = %d;\n", fileIndex, fileIndex), 8)
			sf := &benchTextSourceFile{text: text}
			_ = sf.ECMALineMap()
			weakSources = append(weakSources, weak.Make(sf))
			filePath := fmt.Sprintf("/repo/src/f%d.ts", fileIndex)
			for diagIndex := range 2 {
				offset := diagIndex * len("const item0 = 0;\n")
				diagnostics = append(diagnostics, rule.RuleDiagnostic{
					RuleName:   "test-rule",
					SourceFile: sf,
					FilePath:   filePath,
					Range:      core.NewTextRange(offset+6, offset+11),
					Message:    rule.RuleMessage{Id: "id", Description: "unused"},
					Severity:   rule.SeverityWarning,
				})
			}
		}
		return diagnostics, weakSources
	}

	t.Run("preserves caller slice by default", func(t *testing.T) {
		diagnostics, _ := buildDiagnostics()
		if _, err := assembleLintReport(lintReportInput{
			Mode:        output.ModeLint,
			Diagnostics: diagnostics,
			MaxWarnings: -1,
		}); err != nil {
			t.Fatal(err)
		}
		for i, d := range diagnostics {
			if d.SourceFile == nil || d.RuleName == "" {
				t.Fatalf("diagnostics[%d] was cleared when ConsumeDiagnostics=false: %+v", i, d)
			}
		}
	})

	for _, includeSource := range []bool{false, true} {
		name := "machine_format"
		if includeSource {
			name = "default_format"
		}
		t.Run("consumes and releases sources in "+name, func(t *testing.T) {
			diagnostics, weakSources := buildDiagnostics()
			var summary *output.Summary
			if includeSource {
				summary = &output.Summary{Files: 3, Rules: 1, Threads: 1}
			}
			report, err := assembleLintReport(lintReportInput{
				Mode:               output.ModeLint,
				Diagnostics:        diagnostics,
				Summary:            summary,
				MaxWarnings:        -1,
				IncludeSource:      includeSource,
				ConsumeDiagnostics: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			for i, d := range diagnostics {
				if d.SourceFile != nil || d.FilePath != "" || d.RuleName != "" {
					t.Fatalf("diagnostics[%d] was not cleared: %+v", i, d)
				}
			}

			// Even while diagnostics and report remain live, every benchTextSourceFile
			// must be unreachable and collected.
			runtime.GC()
			runtime.GC()
			for i, wp := range weakSources {
				if wp.Value() != nil {
					t.Fatalf("sourceFile[%d] remained reachable after ConsumeDiagnostics", i)
				}
			}
			runtime.KeepAlive(diagnostics)
			runtime.KeepAlive(report)
		})
	}
}

func TestAssembleLintReportSourceCacheCursorAndFallback(t *testing.T) {
	sfA1 := &benchTextSourceFile{text: "const alpha = 1;\nconst beta = 2;\n"}
	sfB := &benchTextSourceFile{text: "const gamma = 3;\n"}
	sfA2 := &benchTextSourceFile{text: "let delta = 4;\n"}

	// Verify consecutive same-file diagnostics reuse one DiagnosticSource
	// allocation via the stack cursor without allocating a per-file map.
	var cursor lintReportSourceCursor
	firstSource, err := cursor.resolve(&rule.RuleDiagnostic{
		RuleName:   "r1",
		SourceFile: sfA1,
		FilePath:   "/repo/a.ts",
	}, sfA1.Text())
	if err != nil {
		t.Fatal(err)
	}
	secondSource, err := cursor.resolve(&rule.RuleDiagnostic{
		RuleName:   "r2",
		SourceFile: sfA1,
		FilePath:   "/repo/a.ts",
	}, sfA1.Text())
	if err != nil {
		t.Fatal(err)
	}
	if firstSource != secondSource {
		t.Fatal("consecutive diagnostics for the same file and text did not reuse DiagnosticSource")
	}
	refreshedSource, err := cursor.resolve(&rule.RuleDiagnostic{
		RuleName:   "r5",
		SourceFile: sfA2,
		FilePath:   "/repo/a.ts",
	}, sfA2.Text())
	if err != nil {
		t.Fatal(err)
	}
	if refreshedSource == firstSource {
		t.Fatal("changed text for the same path reused stale DiagnosticSource")
	}

	diagnostics := []rule.RuleDiagnostic{
		{
			RuleName:   "r1",
			SourceFile: sfA1,
			FilePath:   "/repo/a.ts",
			Range:      core.NewTextRange(6, 11),
			Message:    rule.RuleMessage{Id: "1", Description: "alpha"},
			Severity:   rule.SeverityError,
		},
		// Consecutive same-file hit via stack cursor.
		{
			RuleName:   "r2",
			SourceFile: sfA1,
			FilePath:   "/repo/a.ts",
			Range:      core.NewTextRange(23, 27),
			Message:    rule.RuleMessage{Id: "2", Description: "beta"},
			Severity:   rule.SeverityError,
		},
		// Switch file, then return to /repo/a.ts (out-of-order input rendering).
		{
			RuleName:   "r3",
			SourceFile: sfB,
			FilePath:   "/repo/b.ts",
			Range:      core.NewTextRange(6, 11),
			Message:    rule.RuleMessage{Id: "3", Description: "gamma"},
			Severity:   rule.SeverityError,
		},
		{
			RuleName:   "r4",
			SourceFile: sfA1,
			FilePath:   "/repo/a.ts",
			Range:      core.NewTextRange(6, 11),
			Message:    rule.RuleMessage{Id: "4", Description: "alpha again"},
			Severity:   rule.SeverityError,
		},
		// Same path with different text invalidates the cursor and projects fresh text.
		{
			RuleName:   "r5",
			SourceFile: sfA2,
			FilePath:   "/repo/a.ts",
			Range:      core.NewTextRange(4, 9),
			Message:    rule.RuleMessage{Id: "5", Description: "delta"},
			Severity:   rule.SeverityError,
		},
	}

	report, err := assembleLintReport(lintReportInput{
		Mode:          output.ModeLint,
		Diagnostics:   diagnostics,
		Summary:       &output.Summary{Files: 2, Rules: 5, Threads: 1},
		MaxWarnings:   -1,
		IncludeSource: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := output.Render(&rendered, report, output.Options{
		Format:           output.FormatDefault,
		CurrentDirectory: tspath.RootedDirectoryPathFromAbsolute("/repo"),
		CaseSensitivity:  tspath.CaseSensitive,
	}); err != nil {
		t.Fatal(err)
	}
	out := rendered.String()
	for _, snippet := range []string{"const alpha = 1;", "const beta = 2;", "const gamma = 3;", "let delta = 4;"} {
		if !strings.Contains(out, snippet) {
			t.Fatalf("rendered default report missing %q:\n%s", snippet, out)
		}
	}
}

func TestAssembleLintReportPositionCursorParity(t *testing.T) {
	sfMulti := &benchTextSourceFile{text: "😀a\r\n中é\nb\u2028𝄞c\u2029end"}
	sfMin := &benchTextSourceFile{text: strings.Repeat("/*😀中*/let x=1;", 40)}

	var diags []rule.RuleDiagnostic
	// Forward on minified single line.
	step := len("/*😀中*/let x=1;")
	for i := range 40 {
		off := i * step
		diags = append(diags, rule.RuleDiagnostic{
			RuleName:   "r",
			SourceFile: sfMin,
			FilePath:   "/repo/min.js",
			Range:      core.NewTextRange(off+len("/*😀中*/"), off+step-1),
			Message:    rule.RuleMessage{Id: "id", Description: "msg"},
			Severity:   rule.SeverityWarning,
		})
	}
	// Reverse & unsorted on multi-line Unicode/CRLF/LS/PS.
	var starts []int
	for i := range sfMulti.text {
		starts = append(starts, i)
	}
	starts = append(starts, len(sfMulti.text))
	for i := len(starts) - 2; i >= 0; i-- {
		diags = append(diags, rule.RuleDiagnostic{
			RuleName:   "r",
			SourceFile: sfMulti,
			FilePath:   "/repo/multi.ts",
			Range:      core.NewTextRange(starts[i], starts[min(i+2, len(starts)-1)]),
			Message:    rule.RuleMessage{Id: "id", Description: "msg"},
			Severity:   rule.SeverityError,
		})
	}
	// Switch back to minified in reverse.
	for i := 39; i >= 0; i -= 4 {
		off := i * step
		diags = append(diags, rule.RuleDiagnostic{
			RuleName:   "r",
			SourceFile: sfMin,
			FilePath:   "/repo/min.js",
			Range:      core.NewTextRange(off, off+step),
			Message:    rule.RuleMessage{Id: "id", Description: "msg"},
			Severity:   rule.SeverityWarning,
		})
	}

	var posCursor utils.LineColumnCursor
	for i := range diags {
		d := &diags[i]
		got, err := projectLintReportDiagnostic(d, nil, &posCursor)
		if err != nil {
			t.Fatalf("diag[%d]: %v", i, err)
		}
		wantSL, wantSC := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
		wantEL, wantEC := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.End())
		if got.Start.Line != wantSL || got.Start.Column != int(wantSC) ||
			got.End.Line != wantEL || got.End.Column != int(wantEC) {
			t.Fatalf("diag[%d] pos = (%d:%d..%d:%d), want (%d:%d..%d:%d)",
				i, got.Start.Line, got.Start.Column, got.End.Line, got.End.Column,
				wantSL, wantSC, wantEL, wantEC)
		}
	}
}

type benchTextSourceFile struct {
	text     string
	lineOnce sync.Once
	lineMap  []core.TextPos
}

func (f *benchTextSourceFile) Text() string { return f.text }

func (f *benchTextSourceFile) ECMALineMap() []core.TextPos {
	f.lineOnce.Do(func() {
		f.lineMap = core.ComputeECMALineStarts(f.text)
	})
	return f.lineMap
}

func buildBenchmarkLintReportDiagnostics(fileCount, diagsPerFile, linesPerFile int) []rule.RuleDiagnostic {
	var builder strings.Builder
	for line := range linesPerFile {
		fmt.Fprintf(&builder, "export const value%03d = %d;\n", line, line)
	}
	sourceText := builder.String()
	lineLen := len("export const value000 = 0;\n")

	diagnostics := make([]rule.RuleDiagnostic, 0, fileCount*diagsPerFile)
	for fileIndex := range fileCount {
		filePath := fmt.Sprintf("/repo/packages/pkg-%03d/src/file-%04d.ts", fileIndex%20, fileIndex)
		sourceFile := &benchTextSourceFile{text: sourceText}
		// Pre-warm ECMALineMap once per file just as rule listeners / position lookups do.
		_ = sourceFile.ECMALineMap()
		for diagIndex := range diagsPerFile {
			lineOffset := (diagIndex % linesPerFile) * lineLen
			diagnostics = append(diagnostics, rule.RuleDiagnostic{
				RuleName:   "@typescript-eslint/no-unused-vars",
				SourceFile: sourceFile,
				FilePath:   filePath,
				Range:      core.NewTextRange(lineOffset+13, lineOffset+21),
				Message:    rule.RuleMessage{Id: "unusedVar", Description: "Identifier is assigned a value but never used."},
				Severity:   rule.SeverityWarning,
				Origin:     rule.DiagnosticOriginLint,
			})
		}
	}
	return diagnostics
}

func BenchmarkAssembleLintReport(b *testing.B) {
	const (
		fileCount    = 500
		diagsPerFile = 20
		linesPerFile = 200
	)
	baseDiagnostics := buildBenchmarkLintReportDiagnostics(fileCount, diagsPerFile, linesPerFile)
	scratch := make([]rule.RuleDiagnostic, len(baseDiagnostics))
	summary := &output.Summary{
		Files:   fileCount,
		Rules:   50,
		Threads: 8,
	}

	b.Run("machine_no_source", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			copy(scratch, baseDiagnostics)
			b.StartTimer()
			report, err := assembleLintReport(lintReportInput{
				Mode:               output.ModeLint,
				Diagnostics:        scratch,
				MaxWarnings:        -1,
				ConsumeDiagnostics: true,
			})
			if err != nil || report.Counts().Warnings != len(baseDiagnostics) {
				b.Fatalf("assembleLintReport failed: %v", err)
			}
		}
	})

	b.Run("default_include_source", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			copy(scratch, baseDiagnostics)
			b.StartTimer()
			report, err := assembleLintReport(lintReportInput{
				Mode:               output.ModeLint,
				Diagnostics:        scratch,
				Summary:            summary,
				MaxWarnings:        -1,
				IncludeSource:      true,
				ConsumeDiagnostics: true,
			})
			if err != nil || report.Counts().Warnings != len(baseDiagnostics) {
				b.Fatalf("assembleLintReport failed: %v", err)
			}
		}
	})

	b.Run("quiet_pre_sort_filter_and_assemble", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			copy(scratch, baseDiagnostics)
			b.StartTimer()
			filtered, hiddenWarnings, err := filterQuietDiagnostics(scratch)
			if err != nil {
				b.Fatalf("filterQuietDiagnostics failed: %v", err)
			}
			report, err := assembleLintReport(lintReportInput{
				Mode:               output.ModeLint,
				Diagnostics:        filtered,
				Summary:            summary,
				MaxWarnings:        -1,
				HiddenWarnings:     hiddenWarnings,
				IncludeSource:      true,
				Quiet:              true,
				ConsumeDiagnostics: true,
			})
			if err != nil || report.Counts().Warnings != len(baseDiagnostics) {
				b.Fatalf("assembleLintReport failed: %v", err)
			}
		}
	})

	errorDiagnostics := make([]rule.RuleDiagnostic, len(baseDiagnostics))
	copy(errorDiagnostics, baseDiagnostics)
	for i := range errorDiagnostics {
		errorDiagnostics[i].Severity = rule.SeverityError
	}

	b.Run("quiet_pre_sort_filter_and_assemble_errors_only", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			copy(scratch, errorDiagnostics)
			b.StartTimer()
			filtered, hiddenWarnings, err := filterQuietDiagnostics(scratch)
			if err != nil {
				b.Fatalf("filterQuietDiagnostics failed: %v", err)
			}
			report, err := assembleLintReport(lintReportInput{
				Mode:               output.ModeLint,
				Diagnostics:        filtered,
				MaxWarnings:        -1,
				HiddenWarnings:     hiddenWarnings,
				Quiet:              true,
				ConsumeDiagnostics: true,
			})
			if err != nil || report.Counts().Errors != len(errorDiagnostics) {
				b.Fatalf("assembleLintReport failed: %v", err)
			}
		}
	})
}
