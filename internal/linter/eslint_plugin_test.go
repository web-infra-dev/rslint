package linter

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	jsonV2 "github.com/go-json-experiment/json"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/linter/engine"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/typeservice"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func pluginRule(name string, opts []any, sev rule.DiagnosticSeverity) rule.ConfiguredRule {
	return rule.ConfiguredRule{Name: name, Options: opts, Severity: sev, IsEslintPluginRule: true}
}

func TestDispatchEslintPluginRulesAsyncPublishesStructuredOutcome(t *testing.T) {
	dispatchError := errors.New("transport closed")
	outcomeCh := testDispatchEslintPluginRulesAsync(
		context.Background(),
		EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			return nil, dispatchError
		}),
		[]EslintPluginFileInput{{
			Path: "/repo/a.ts",
			Rules: []rule.ConfiguredRule{{
				Name:               "external/rule",
				Severity:           rule.SeverityError,
				IsEslintPluginRule: true,
			}},
		}},
		false,
		SuggestionsModeOff,
		nil,
	)

	var outcome EslintPluginDispatchOutcome
	select {
	case outcome = <-outcomeCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async plugin outcome")
	}
	if !errors.Is(outcome.DispatchError, dispatchError) {
		t.Fatalf("published error = %v, want %v", outcome.DispatchError, dispatchError)
	}
	if len(outcome.Diagnostics) != 1 || outcome.Diagnostics[0].RuleName != "rslint/plugin-lint-error" {
		t.Fatalf("diagnostics = %v, want dispatch failure diagnostic", outcome.Diagnostics)
	}
}

func TestBuildEslintPluginFileInput_EffectiveLanguageOptions(t *testing.T) {
	raw := map[string]any{
		"parserOptions": map[string]any{"ecmaFeatures": map[string]any{"jsx": true}},
	}
	rules := []rule.ConfiguredRule{{
		Name:               "plugin/rule",
		IsEslintPluginRule: true,
		Environment:        &rule.RuleEnvironment{},
	}}

	input := buildEslintPluginFileInput("/repo/file.cjs", "/repo", engine.PrepareRuleSet(rules, true), raw, nil, nil, nil)
	if got := input.LanguageOptions["sourceType"]; got != "commonjs" {
		t.Errorf(".cjs sourceType = %v, want commonjs", got)
	}
	if got := input.LanguageOptions["ecmaVersion"]; got != rule.LatestECMAScriptVersion {
		t.Errorf("default ecmaVersion = %v, want %d", got, rule.LatestECMAScriptVersion)
	}
	if _, ok := input.LanguageOptions["parserOptions"]; !ok {
		t.Error("raw parserOptions were not preserved")
	}
	if _, ok := raw["sourceType"]; ok {
		t.Error("building plugin input mutated the shared raw languageOptions map")
	}
	if _, ok := raw["ecmaVersion"]; ok {
		t.Error("building plugin input mutated the shared raw languageOptions map")
	}

	rules[0].Environment = &rule.RuleEnvironment{LanguageOptions: rule.LanguageOptions{
		ECMAVersion: 2020,
		SourceType:  "script",
	}}
	input = buildEslintPluginFileInput("/repo/file.unknown", "/repo", engine.PrepareRuleSet(rules, true), raw, nil, nil, nil)
	if got := input.LanguageOptions["sourceType"]; got != "script" {
		t.Errorf("authored sourceType = %v, want script", got)
	}
	if got := input.LanguageOptions["ecmaVersion"]; got != 2020 {
		t.Errorf("authored ecmaVersion = %v, want 2020", got)
	}
}

func TestBuildEslintPluginFileInputsSharedRulesKeepFileDefaults(t *testing.T) {
	compilerProgram, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"one.cjs": "exports.value = 1;",
		"two.mjs": "export const value = 1;",
	}, `{"allowJs":true}`)
	program := lintprogram.NewFromCompiler(compilerProgram)
	rules := []rule.ConfiguredRule{pluginRule("external/rule", nil, rule.SeverityWarning)}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{program},
		TargetsByProgram: [][]string{{paths["one.cjs"], paths["two.mjs"]}},
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return rules },
	})
	raw := map[string]any{"parserOptions": map[string]any{"ecmaFeatures": map[string]any{"jsx": true}}}
	inputs := BuildEslintPluginFileInputs(plan, func(path string) EslintPluginFileConfig {
		return EslintPluginFileConfig{ConfigKey: path, LanguageOptions: raw}
	})
	if len(inputs) != 2 || &inputs[0].Rules[0] != &inputs[1].Rules[0] {
		t.Fatal("files did not share their prepared plugin projection")
	}
	if inputs[0].LanguageOptions["sourceType"] != "commonjs" || inputs[1].LanguageOptions["sourceType"] != "module" ||
		inputs[0].ConfigKey != paths["one.cjs"] || inputs[1].ConfigKey != paths["two.mjs"] {
		t.Fatal("shared rules conflated file defaults or plugin routing")
	}
	inputs[0].LanguageOptions["sourceType"] = "script"
	if inputs[1].LanguageOptions["sourceType"] != "module" || raw["sourceType"] != nil {
		t.Fatal("a file's effective language options mutated another file or the config input")
	}
}

func TestDispatchEslintPlugin_EmptyShortCircuit(t *testing.T) {
	called := 0
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		called++
		return &EslintPluginLintResult{}, nil
	})
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, nil, false, "off", nil, func(rule.RuleDiagnostic) {}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if called != 0 {
		t.Errorf("expected dispatcher not called for empty files, got %d", called)
	}
}

func TestDispatchEslintPlugin_GroupsBySignature(t *testing.T) {
	// A,B share (configKey + rule + options) → one batch; C differs in
	// options → another; D differs in configKey → another. 3 batches total.
	files := []EslintPluginFileInput{
		{Path: "/a.ts", ConfigKey: "/cfg", Rules: []rule.ConfiguredRule{pluginRule("uc/x", []any{"o1"}, rule.SeverityError)}},
		{Path: "/b.ts", ConfigKey: "/cfg", Rules: []rule.ConfiguredRule{pluginRule("uc/x", []any{"o1"}, rule.SeverityError)}},
		{Path: "/c.ts", ConfigKey: "/cfg", Rules: []rule.ConfiguredRule{pluginRule("uc/x", []any{"o2"}, rule.SeverityError)}},
		{Path: "/d.ts", ConfigKey: "/other", Rules: []rule.ConfiguredRule{pluginRule("uc/x", []any{"o1"}, rule.SeverityError)}},
	}
	var (
		mu      sync.Mutex
		batches []EslintPluginLintRequest
	)
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		// dispatch is now invoked concurrently (one goroutine per batch), so the
		// shared slice needs a lock.
		mu.Lock()
		batches = append(batches, req)
		mu.Unlock()
		results := make([]EslintPluginFileResult, 0, len(req.Files))
		for _, f := range req.Files {
			results = append(results, EslintPluginFileResult{FilePath: f.Path})
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(rule.RuleDiagnostic) {}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(batches) != 3 {
		t.Fatalf("expected 3 batches, got %d", len(batches))
	}
	twoFileBatches := 0
	for _, b := range batches {
		if len(b.Files) == 2 {
			twoFileBatches++
			if b.Files[0].ConfigKey != "/cfg" {
				t.Errorf("expected the 2-file batch under /cfg, got %q", b.Files[0].ConfigKey)
			}
		}
	}
	if twoFileBatches != 1 {
		t.Errorf("expected exactly one 2-file batch (A+B), got %d", twoFileBatches)
	}
}

func TestDispatchEslintPlugin_NativeRuleContext(t *testing.T) {
	var files []EslintPluginFileInput
	for i := range pluginWindowFiles + 1 {
		files = append(files, EslintPluginFileInput{
			Path: fmt.Sprintf("/file%d.js", i), ConfigKey: "/cfg", Cwd: "/project",
			Rules:    []rule.ConfiguredRule{pluginRule("uc/x", []any{"a"}, rule.SeverityError)},
			Settings: map[string]any{"index": i},
		})
	}
	for _, change := range []string{"cwd", "config", "options"} {
		f := files[0]
		f.Path = "/" + change + ".js"
		switch change {
		case "cwd":
			f.Cwd = "/other"
		case "config":
			f.ConfigKey = "/other"
		case "options":
			f.Rules = []rule.ConfiguredRule{pluginRule("uc/x", []any{"b"}, rule.SeverityError)}
		}
		files = append(files, f)
	}

	var mu sync.Mutex
	windows := map[string]int{}
	contextByFile := map[string]string{}
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		wire, _ := req.WithFrameAttachments()
		if req.RuleContextID != "" || wire.RuleContextID == "" {
			t.Errorf("expected a rule context ID only on the native attachment transport")
		}
		mu.Lock()
		windows[wire.RuleContextID]++
		for _, file := range wire.Files {
			contextByFile[file.Path] = wire.RuleContextID
		}
		mu.Unlock()
		result := &EslintPluginLintResult{}
		for _, f := range req.Files {
			result.Results = append(result.Results, EslintPluginFileResult{FilePath: f.Path})
		}
		return result, nil
	})
	if err := testDispatchEslintPluginRules(t.Context(), dispatch, files, false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}); err != nil {
		t.Fatal(err)
	}
	if len(contextByFile) != len(files) || len(windows) != 4 {
		t.Fatalf("got %d files and %d contexts, want %d and 4", len(contextByFile), len(windows), len(files))
	}
	common := contextByFile[files[0].Path]
	if windows[common] < 2 {
		t.Fatal("the common rule context was not reused across windows")
	}
	for _, file := range files[:pluginWindowFiles+1] {
		if contextByFile[file.Path] != common {
			t.Errorf("per-file settings changed the rule context of %s", file.Path)
		}
	}
}

func TestDispatchEslintPlugin_SeverityDoesNotFragmentBatches(t *testing.T) {
	// Same configKey + rule + options, differing ONLY in severity. Severity is
	// not part of the batch key (it never goes on the wire, reattached per-file),
	// so these must share exactly ONE batch — yet each file keeps its severity.
	ta, tb := "a\n", "b\n"
	files := []EslintPluginFileInput{
		{Path: "/a.ts", ConfigKey: "/cfg", Text: &ta, Rules: []rule.ConfiguredRule{pluginRule("uc/x", []any{"o1"}, rule.SeverityError)}},
		{Path: "/b.ts", ConfigKey: "/cfg", Text: &tb, Rules: []rule.ConfiguredRule{pluginRule("uc/x", []any{"o1"}, rule.SeverityWarning)}},
	}
	var (
		mu         sync.Mutex
		batchCount int
	)
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		mu.Lock()
		batchCount++
		mu.Unlock()
		results := make([]EslintPluginFileResult, 0, len(req.Files))
		for _, f := range req.Files {
			results = append(results, EslintPluginFileResult{
				FilePath:    f.Path,
				Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 0, EndPos: 1}},
			})
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	sevByPath := map[string]rule.DiagnosticSeverity{}
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		sevByPath[d.FilePath] = d.Severity
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if batchCount != 1 {
		t.Fatalf("severity must not fragment batches: expected 1 batch, got %d", batchCount)
	}
	if sevByPath["/a.ts"] != rule.SeverityError {
		t.Errorf("/a.ts severity = %v, want Error", sevByPath["/a.ts"])
	}
	if sevByPath["/b.ts"] != rule.SeverityWarning {
		t.Errorf("/b.ts severity = %v, want Warning", sevByPath["/b.ts"])
	}
}

func TestDispatchEslintPlugin_ConcurrentBatchesAllEmitted(t *testing.T) {
	// Many distinct batches (each a different option → its own batch) are
	// dispatched concurrently. Every batch's diagnostic must be emitted exactly
	// once. The `seen` map is written from onDiagnostic WITHOUT a lock on purpose:
	// onDiagnostic must stay single-threaded (emitted after Wait), so -race would
	// catch a regression that emits concurrently.
	const n = 20
	files := make([]EslintPluginFileInput, n)
	texts := make([]string, n)
	for i := range files {
		texts[i] = "x\n"
		files[i] = EslintPluginFileInput{
			Path:      fmt.Sprintf("/f%d.ts", i),
			ConfigKey: "/cfg",
			Text:      &texts[i],
			Rules:     []rule.ConfiguredRule{pluginRule("uc/x", []any{i}, rule.SeverityError)}, // distinct options → distinct batch
		}
	}
	var (
		mu    sync.Mutex
		calls int
	)
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		results := make([]EslintPluginFileResult, 0, len(req.Files))
		for _, f := range req.Files {
			results = append(results, EslintPluginFileResult{
				FilePath:    f.Path,
				Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 0, EndPos: 1}},
			})
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	seen := map[string]int{}
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		seen[d.FilePath]++
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != n {
		t.Fatalf("expected %d batches dispatched, got %d", n, calls)
	}
	if len(seen) != n {
		t.Fatalf("expected diagnostics for all %d files, got %d distinct", n, len(seen))
	}
	for p, c := range seen {
		if c != 1 {
			t.Errorf("%s emitted %d times, want exactly 1", p, c)
		}
	}
}

func TestDispatchEslintPlugin_BatchFailureDoesNotAbortOthers(t *testing.T) {
	// One batch's dispatch fails; the others must still run and emit their
	// diagnostics (concurrent dispatch no longer aborts on the first failure),
	// and the error must still surface to the caller.
	const n = 10
	const failOn = "/f3.ts"
	files := make([]EslintPluginFileInput, n)
	texts := make([]string, n)
	for i := range files {
		texts[i] = "x\n"
		files[i] = EslintPluginFileInput{
			Path:      fmt.Sprintf("/f%d.ts", i),
			ConfigKey: "/cfg",
			Text:      &texts[i],
			Rules:     []rule.ConfiguredRule{pluginRule("uc/x", []any{i}, rule.SeverityError)},
		}
	}
	wantErr := errors.New("boom")
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		if req.Files[0].Path == failOn {
			return nil, wantErr
		}
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath:    req.Files[0].Path,
			Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 0, EndPos: 1}},
		}}}, nil
	})
	seen := map[string]int{}
	err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		seen[d.FilePath]++
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected the failing batch's error to surface, got %v", err)
	}
	if len(seen) != n-1 {
		t.Errorf("expected all %d non-failing files emitted, got %d", n-1, len(seen))
	}
	if _, ok := seen[failOn]; ok {
		t.Errorf("failing file %s must have no diagnostic", failOn)
	}
}

func TestDispatchEslintPlugin_FirstBatchErrorWins(t *testing.T) {
	// Multiple batches fail; the returned error must be the first in batch order
	// (groupEslintPluginFiles keeps first-seen order), matching the previous
	// serial "stop at the first failure" error semantics regardless of which
	// batch's goroutine finished first.
	errEarly := errors.New("early")
	errLate := errors.New("late")
	texts := make([]string, 6)
	files := make([]EslintPluginFileInput, 6)
	for i := range files {
		texts[i] = "x\n"
		files[i] = EslintPluginFileInput{
			Path:      fmt.Sprintf("/f%d.ts", i),
			ConfigKey: "/cfg",
			Text:      &texts[i],
			Rules:     []rule.ConfiguredRule{pluginRule("uc/x", []any{i}, rule.SeverityError)}, // distinct options → own batch, order f0..f5
		}
	}
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		switch req.Files[0].Path {
		case "/f2.ts":
			return nil, errEarly
		case "/f4.ts":
			return nil, errLate
		default:
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
		}
	})
	err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(rule.RuleDiagnostic) {})
	if !errors.Is(err, errEarly) {
		t.Fatalf("expected the first-in-batch-order error (f2's), got %v", err)
	}
}

func TestDispatchEslintPlugin_SeverityReattachAndClamp(t *testing.T) {
	text := "abc\n" // len 4 bytes
	files := []EslintPluginFileInput{
		{Path: "/a.ts", ConfigKey: "/cfg", Text: &text, Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityWarning)}},
	}
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: "/a.ts",
			Diagnostics: []EslintPluginDiagnostic{
				{RuleName: "uc/x", Message: "in-bounds", StartPos: 1, EndPos: 3},
				{RuleName: "uc/x", Message: "out-of-bounds", StartPos: 10, EndPos: 20},
				{RuleName: "uc/x", Message: "inverted", StartPos: 3, EndPos: 1},
			},
		}}}, nil
	})
	var diags []rule.RuleDiagnostic
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		diags = append(diags, d)
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 3 {
		t.Fatalf("expected 3 diagnostics, got %d", len(diags))
	}
	for _, d := range diags {
		if d.Severity != rule.SeverityWarning {
			t.Errorf("severity should be reattached as Warning, got %v", d.Severity)
		}
		if d.FilePath != "/a.ts" {
			t.Errorf("FilePath should be /a.ts, got %q", d.FilePath)
		}
		if d.SourceFile == nil || d.SourceFile.Text() != text {
			t.Errorf("SourceFile.Text() should equal the file text")
		}
	}
	if diags[0].Range.Pos() != 1 || diags[0].Range.End() != 3 {
		t.Errorf("in-bounds: want [1,3], got [%d,%d]", diags[0].Range.Pos(), diags[0].Range.End())
	}
	if diags[1].Range.Pos() != 4 || diags[1].Range.End() != 4 {
		t.Errorf("out-of-bounds: want clamped [4,4], got [%d,%d]", diags[1].Range.Pos(), diags[1].Range.End())
	}
	if diags[2].Range.Pos() != 3 || diags[2].Range.End() != 3 {
		t.Errorf("inverted: want normalized [3,3], got [%d,%d]", diags[2].Range.Pos(), diags[2].Range.End())
	}
}

func TestDispatchEslintPlugin_ParseErrorClasses(t *testing.T) {
	text := "x"
	mkFiles := func() []EslintPluginFileInput {
		return []EslintPluginFileInput{{Path: "/a.ts", ConfigKey: "/cfg", Text: &text, Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}}}
	}
	run := func(fr EslintPluginFileResult) []rule.RuleDiagnostic {
		dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{fr}}, nil
		})
		var diags []rule.RuleDiagnostic
		if err := testDispatchEslintPluginRules(context.Background(), dispatch, mkFiles(), false, "off", nil, func(d rule.RuleDiagnostic) {
			diags = append(diags, d)
		}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return diags
	}

	// Every abnormal parseError must surface as one visible error diagnostic.
	// oxc recovers from syntax errors (no parseError ever), so each of these is
	// a genuine worker failure that would otherwise be a silent false-green.
	abnormal := []string{
		"parse: source too large (12345 bytes)",
		"normalize: cannot normalize AST",
		"worker fs.readFile failed for /a.ts: ENOENT",
		`worker: configKey "/x" not declared in workerData.configs[]; known: []`,
		"worker exception: boom",
		"worker not initialized",
		"worker_crashed: boom",
		"task_timeout",
		"pool_degraded",
		"postMessage_failed: detached",
	}
	for _, pe := range abnormal {
		d := run(EslintPluginFileResult{FilePath: "/a.ts", ParseError: pe})
		if len(d) != 1 {
			t.Errorf("parseError %q should surface 1 diagnostic, got %d", pe, len(d))
			continue
		}
		if d[0].RuleName != "rslint/plugin-lint-error" {
			t.Errorf("parseError %q: ruleName = %q, want rslint/plugin-lint-error", pe, d[0].RuleName)
		}
		if d[0].Severity != rule.SeverityError {
			t.Errorf("parseError %q: severity = %v, want SeverityError", pe, d[0].Severity)
		}
		if !strings.Contains(d[0].Message.Description, pe) {
			t.Errorf("parseError %q: message %q should contain the parseError text", pe, d[0].Message.Description)
		}
	}

	// "shutdown" is the sole benign sentinel (graceful pool teardown racing a
	// task) → 0 diagnostics.
	if d := run(EslintPluginFileResult{FilePath: "/a.ts", ParseError: "shutdown"}); len(d) != 0 {
		t.Errorf("shutdown sentinel should yield 0 diagnostics, got %d", len(d))
	}

	// ruleErrors → one visible diagnostic per error, rebuilt precisely.
	d := run(EslintPluginFileResult{FilePath: "/a.ts", RuleErrors: []EslintPluginRuleError{{Rule: "uc/x", Message: "threw"}}})
	if len(d) != 1 {
		t.Fatalf("ruleErrors should yield 1 diagnostic, got %d", len(d))
	}
	if d[0].RuleName != "uc/x" {
		t.Errorf("ruleError ruleName = %q, want uc/x", d[0].RuleName)
	}
	if d[0].Message.Description != "rule error: threw" {
		t.Errorf("ruleError message = %q, want \"rule error: threw\"", d[0].Message.Description)
	}
	if d[0].Severity != rule.SeverityError {
		t.Errorf("ruleError severity = %v, want SeverityError", d[0].Severity)
	}
	if d[0].Range.Pos() != 0 || d[0].Range.End() != 0 {
		t.Errorf("ruleError range = [%d,%d], want [0,0]", d[0].Range.Pos(), d[0].Range.End())
	}
}

func TestDispatchEslintPlugin_Cancelled(t *testing.T) {
	text := "x"
	files := []EslintPluginFileInput{{Path: "/a.ts", ConfigKey: "/cfg", Text: &text, Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}}}
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: "/a.ts", Cancelled: true}}}, nil
	})
	err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(rule.RuleDiagnostic) {})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestDispatchEslintPlugin_MissingResultNoPanic(t *testing.T) {
	text := "x"
	files := []EslintPluginFileInput{{Path: "/a.ts", ConfigKey: "/cfg", Text: &text, Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}}}
	dispatch := EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return nil, nil //nolint:nilnil // Simulate a worker returning no response and no transport error.
	})
	outcome := testDispatchEslintPluginRulesWithOutcome(context.Background(), dispatch, files, false, "off", nil)
	want := []EslintPluginProtocolNotice{
		{Kind: EslintPluginMissingFileResult, FilePath: "/a.ts"},
	}
	if outcome.DispatchError != nil || len(outcome.Diagnostics) != 0 || !slices.Equal(outcome.Notices, want) {
		t.Errorf("missing result outcome = %+v", outcome)
	}
}

func TestTextSourceFile_LineMap(t *testing.T) {
	text := "a\nbb\r\nccc\u2028dddd\u2029eeee"
	tsf := newTextSourceFile(text)
	if tsf.Text() != text {
		t.Errorf("Text() mismatch")
	}
	want := core.ComputeECMALineStarts(text)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := tsf.ECMALineMap()
			if !slices.Equal(got, want) {
				t.Errorf("line map = %v, want %v", got, want)
			}
		}()
	}
	wg.Wait()
}

func TestDiagnosticTextSource_ReusesSourceFileLineMap(t *testing.T) {
	text := "const a = 1;\nconst b = 2;\r\nconst c = 3;\n"
	sf := pluginSyntax("/reuse.ts", text)
	want := sf.ECMALineMap()

	projected := diagnosticTextSource(sf)
	if projected == sf {
		t.Fatal("diagnosticTextSource did not detach *ast.SourceFile")
	}
	if projected.Text() != text {
		t.Fatalf("projected.Text() = %q, want %q", projected.Text(), text)
	}
	got := projected.ECMALineMap()
	if !slices.Equal(got, want) {
		t.Fatalf("projected.ECMALineMap() = %v, want %v", got, want)
	}
	if len(want) > 0 && &got[0] != &want[0] {
		t.Fatal("diagnosticTextSource recomputed line map instead of reusing *ast.SourceFile backing slice")
	}

	// Concurrent calls must stay race-free and share the same projection.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			again := diagnosticTextSource(sf)
			if again != projected {
				t.Errorf("concurrent diagnosticTextSource returned distinct projection")
			}
			if !slices.Equal(again.ECMALineMap(), want) {
				t.Errorf("concurrent ECMALineMap mismatch")
			}
		}()
	}
	wg.Wait()
}

func TestDetachedTextSourceFile_LazyLineMapAndGC(t *testing.T) {
	text := "const a = 1;\nconst b = 2;\r\nconst c = 3;\u2028const d = 4;\n"
	want := core.ComputeECMALineStarts(text)

	create := func() (ast.SourceFileLike, weak.Pointer[ast.SourceFile]) {
		sf := pluginSyntax("/lazy.ts", text)
		projected := diagnosticTextSource(sf)
		if projected == sf {
			t.Fatal("diagnosticTextSource did not detach *ast.SourceFile")
		}
		if field := reflect.ValueOf(sf).Elem().FieldByName("ecmaLineMap"); !field.IsValid() || field.Len() != 0 {
			t.Fatalf("diagnosticTextSource eagerly populated SourceFile ecmaLineMap (valid=%v, len=%d)", field.IsValid(), field.Len())
		}
		tsf, ok := projected.(*textSourceFile)
		if !ok {
			t.Fatalf("projected type = %T, want *textSourceFile", projected)
		}
		if tsf.lineMap != nil {
			t.Fatal("diagnosticTextSource eagerly populated textSourceFile.lineMap")
		}
		return projected, weak.Make(sf)
	}

	projected, weakSource := create()
	deadline := time.Now().Add(5 * time.Second)
	for weakSource.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("detached textSourceFile retained *ast.SourceFile across GC")
		}
		runtime.GC()
		runtime.Gosched()
	}

	got := projected.ECMALineMap()
	if !slices.Equal(got, want) {
		t.Fatalf("ECMALineMap() after SourceFile GC = %v, want %v", got, want)
	}
	runtime.KeepAlive(projected)
}

// TestEslintPluginSourceFile pins the rebuild-frame selection: CLI reuses the
// caller-provided SourceFile verbatim (the ts-go frame the native pass loaded —
// no re-read); LSP wraps the overlay Text, BOM-stripped to match the worker's
// req.text frame; neither -> ok=false.
func TestEslintPluginSourceFile(t *testing.T) {
	const code = "const x = 1;"

	// (a) CLI: the provided SourceFile is returned verbatim (reused, not copied).
	sf := pluginSyntax("/a.ts", code)
	if got, ok := eslintPluginSourceFile(EslintPluginFileInput{SourceFile: sf}); !ok || got != sf {
		t.Errorf("SourceFile branch must reuse the provided frame verbatim")
	}
	// (b) LSP overlay: the frame drops a leading BOM, so its offsets are the
	// worker's and the native frame's.
	withBOM := "\ufeff" + code
	if got, ok := eslintPluginSourceFile(EslintPluginFileInput{Text: &withBOM}); !ok || got.Text() != code {
		t.Errorf("overlay frame must drop the BOM: text = %q, want %q", got.Text(), code)
	}
	plain := code
	if got, ok := eslintPluginSourceFile(EslintPluginFileInput{Text: &plain}); !ok || got.Text() != code {
		t.Errorf("overlay no-BOM: text = %q, want %q", got.Text(), code)
	}
	// (c) neither SourceFile nor Text -> ok=false.
	if got, ok := eslintPluginSourceFile(EslintPluginFileInput{Path: "/a.ts"}); ok || got != nil {
		t.Errorf("no frame: got (%v,%v), want (nil,false)", got, ok)
	}
}

// TestDispatchEslintPlugin_FrameReuseOverlayAndNoFrame verifies the end-to-end
// rebuild over the three frame sources: (a) CLI reuses the native SourceFile,
// honoring byte offsets across multi-byte chars; (b) LSP overlay strips a BOM;
// (c) no frame surfaces an error instead of collapsing offsets to 0.
func TestDispatchEslintPlugin_FrameReuseOverlayAndNoFrame(t *testing.T) {
	// (a) CLI SourceFile-reuse with a multi-byte frame: the two CJK chars occupy
	// bytes 6..12 (two 3-byte runes), so a [6,12] worker offset must land on them.
	sf := pluginSyntax("/a.ts", "const 变量 = 1;")
	files := []EslintPluginFileInput{
		{Path: "/a.ts", ConfigKey: "/cfg", SourceFile: sf, Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}},
	}
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, _ EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath:    "/a.ts",
			Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 6, EndPos: 12}},
		}}}, nil
	})
	var diags []rule.RuleDiagnostic
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		diags = append(diags, d)
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 1 {
		t.Fatalf("want 1 diagnostic, got %d", len(diags))
	}
	if diags[0].SourceFile != sf {
		t.Errorf("CLI must REUSE the provided SourceFile frame, not a copy")
	}
	if diags[0].Range.Pos() != 6 || diags[0].Range.End() != 12 {
		t.Errorf("range over reused frame: want [6,12], got [%d,%d]", diags[0].Range.Pos(), diags[0].Range.End())
	}

	// (b) LSP overlay with a leading BOM. The frame drops the mark, matching the
	// worker, the native diagnostics and source.fixAll: an offset never counts
	// a byte order mark. The worker's [6,7] (the 'x') therefore lands as it
	// stands, and the fix splices the 'x' rather than the mark.
	const code = "const x = 1;"
	bomText := "\ufeff" + code
	files2 := []EslintPluginFileInput{
		{Path: "/b.ts", ConfigKey: "/cfg", Text: &bomText, Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}},
	}
	dispatch2 := EslintPluginDispatchFunc(func(_ context.Context, _ EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: "/b.ts",
			Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 6, EndPos: 7,
				Fixes: []EslintPluginFix{{Range: [2]int{6, 7}, Text: "y"}}}},
		}}}, nil
	})
	var diags2 []rule.RuleDiagnostic
	if err := testDispatchEslintPluginRules(context.Background(), dispatch2, files2, true, "eager", nil, func(d rule.RuleDiagnostic) {
		diags2 = append(diags2, d)
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags2) != 1 {
		t.Fatalf("want 1 diagnostic, got %d", len(diags2))
	}
	if diags2[0].SourceFile.Text() != code {
		t.Errorf("overlay frame must drop the BOM: got %q, want %q", diags2[0].SourceFile.Text(), code)
	}
	if diags2[0].Range.Pos() != 6 || diags2[0].Range.End() != 7 {
		t.Errorf("overlay range: worker [6,7] \u2192 want [6,7], got [%d,%d]", diags2[0].Range.Pos(), diags2[0].Range.End())
	}
	fx := diags2[0].Fixes()
	if len(fx) != 1 || fx[0].Range.Pos() != 6 || fx[0].Range.End() != 7 || fx[0].Text != "y" {
		t.Errorf("overlay fix: worker [6,7] \u2192 want [6,7]='y', got %+v", fx)
	}
	// End-to-end: applying the fix to the with-BOM overlay must replace the 'x'
	// and PRESERVE the BOM \u2014 no off-by-3 corruption.
	if fixed, _, ok := engine.ApplyRuleFixes(bomText, diags2); !ok || fixed != "\ufeff"+"const y = 1;" {
		t.Errorf("fixAll on a BOM file must preserve the BOM + replace x\u2192y, got %q", fixed)
	}

	// (c) Neither SourceFile nor Text -> surface a 'no source frame' error.
	files3 := []EslintPluginFileInput{
		{Path: "/c.ts", ConfigKey: "/cfg", Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}},
	}
	dispatch3 := EslintPluginDispatchFunc(func(_ context.Context, _ EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath:    "/c.ts",
			Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 0, EndPos: 1}},
		}}}, nil
	})
	var diags3 []rule.RuleDiagnostic
	if err := testDispatchEslintPluginRules(context.Background(), dispatch3, files3, false, "off", nil, func(d rule.RuleDiagnostic) {
		diags3 = append(diags3, d)
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags3) != 1 || diags3[0].RuleName != "rslint/plugin-lint-error" {
		t.Fatalf("no-frame should surface 1 plugin-lint-error, got %+v", diags3)
	}
	if !strings.Contains(diags3[0].Message.Description, "no source frame") {
		t.Errorf("message should mention no source frame, got %q", diags3[0].Message.Description)
	}
}

// TestEslintPluginWire_RoundTrip pins the wire JSON keys against the Node
// worker's plugin-lint-protocol.ts. A silent key drift (e.g. startPos →
// start) would drop data on the wire without a compile error, so assert every
// field explicitly: the request keys via marshal, the result fields via decode
// of a Node-shaped payload.
func TestEslintPluginWire_FrameAttachmentsPreserveBytesAndMetadata(t *testing.T) {
	frames := [][]byte{{0, 255, 1}, {}, []byte("\ufeffconst café = '😀';")}
	files := make([]EslintPluginLintFile, len(frames))
	for i, frame := range frames {
		files[i] = EslintPluginLintFile{Path: strconv.Itoa(i), Frame: frame, ConfigKey: "config", Settings: map[string]any{"x": true}}
	}
	req := EslintPluginLintRequest{Files: files, Generation: "generation", Cwd: "/proj", CollectFixes: true}
	wire, attachments := req.WithFrameAttachments()
	if !reflect.DeepEqual(attachments, frames) {
		t.Fatal("frame bytes changed")
	}
	for i, file := range wire.Files {
		if file.Frame != nil || file.FrameAttachment == nil || int(*file.FrameAttachment) != i || !reflect.DeepEqual(file.Settings, files[i].Settings) {
			t.Fatal("frame attachment projection")
		}
		if req.Files[i].FrameAttachment != nil {
			t.Fatal("request mutated")
		}
	}
	wire.Files = req.Files
	if !reflect.DeepEqual(wire, req) {
		t.Fatal("request metadata changed")
	}
}

func TestEslintPluginWire_RoundTrip(t *testing.T) {
	text := "const x = 1;"
	req := EslintPluginLintRequest{
		batchKey: "plugin-group",
		Cwd:      "/proj",
		Files: []EslintPluginLintFile{{
			Path:            "/proj/a.ts",
			Frame:           []byte(text),
			ConfigKey:       "/proj",
			LanguageOptions: map[string]any{"sourceType": "module"},
			Settings:        map[string]any{"foo": "bar"},
		}},
		Rules:           map[string]EslintPluginRuleConfig{"p/r": {Options: []any{"opt"}}},
		CollectFixes:    true,
		SuggestionsMode: "eager",
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	for _, k := range []string{"cwd", "files", "rules", "collectFixes", "suggestionsMode"} {
		if _, ok := got[k]; !ok {
			t.Errorf("request JSON missing top-level key %q", k)
		}
	}
	if _, ok := got["fix"]; ok {
		t.Error(`request JSON unexpectedly contains obsolete key "fix"`)
	}
	wire, _ := req.WithFrameAttachments()
	native, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(native, &fields); err != nil {
		t.Fatal(err)
	}
	if wire.RuleContextID == "" || fields["ruleContextId"] != wire.RuleContextID {
		t.Fatalf("native request missing ruleContextId: %s", native)
	}
	f0 := got["files"].([]any)[0].(map[string]any)
	for _, k := range []string{"path", "frame", "configKey", "languageOptions", "settings"} {
		if _, ok := f0[k]; !ok {
			t.Errorf("request file JSON missing key %q", k)
		}
	}
	if _, ok := f0["scope"]; ok {
		t.Error(`request file JSON unexpectedly contains "scope" when nil`)
	}

	// Pin Scope wire serialization across both encoding/json (CLI/API) and
	// go-json-experiment/json (LSP) for plain JS ({}), automatic JSX (omitted
	// pragma/fragment), and classic JSX (string pragma/fragment + libs).
	h, frag := "h", "Frag"
	scopeReq := EslintPluginLintRequest{
		batchKey: "plugin-group",
		Files: []EslintPluginLintFile{
			{Path: "/proj/plain.js", Frame: []byte("export {};"), Scope: &EslintPluginScope{}},
			{Path: "/proj/auto.tsx", Frame: []byte("export {};"), Scope: &EslintPluginScope{TypeScript: true, Lib: []string{}}},
			{Path: "/proj/classic.tsx", Frame: []byte("export {};"), Scope: &EslintPluginScope{TypeScript: true, JSXPragma: &h, JSXFragment: &frag, Lib: []string{"es2022"}}},
		},
	}
	for _, enc := range []struct {
		name    string
		marshal func(any) ([]byte, error)
	}{
		{name: "json-v1", marshal: json.Marshal},
		{name: "json-v2", marshal: func(v any) ([]byte, error) { return jsonV2.Marshal(v) }},
	} {
		scopeData, err := enc.marshal(scopeReq)
		if err != nil {
			t.Fatalf("marshal scope request (%s): %v", enc.name, err)
		}
		var scopeGot map[string]any
		if err := json.Unmarshal(scopeData, &scopeGot); err != nil {
			t.Fatalf("unmarshal scope request (%s): %v", enc.name, err)
		}
		if _, ok := scopeGot["ruleContextId"]; ok {
			t.Errorf("%s: inline request gained a native context ID", enc.name)
		}
		scopeFiles := scopeGot["files"].([]any)
		plainScope, ok := scopeFiles[0].(map[string]any)["scope"].(map[string]any)
		if !ok || len(plainScope) != 0 {
			t.Errorf("%s: plain JS scope = %#v (present=%v), want explicit empty object {}", enc.name, scopeFiles[0].(map[string]any)["scope"], ok)
		}
		autoScope := scopeFiles[1].(map[string]any)["scope"].(map[string]any)
		if autoScope["typescript"] != true {
			t.Errorf("%s: automatic scope.typescript = %#v, want true", enc.name, autoScope["typescript"])
		}
		if _, ok := autoScope["jsxPragma"]; ok {
			t.Errorf("%s: automatic scope.jsxPragma = %#v, want omitted", enc.name, autoScope["jsxPragma"])
		}
		if _, ok := autoScope["jsxFragment"]; ok {
			t.Errorf("%s: automatic scope.jsxFragment = %#v, want omitted", enc.name, autoScope["jsxFragment"])
		}
		if libs, ok := autoScope["lib"].([]any); !ok || len(libs) != 0 {
			t.Errorf("%s: automatic scope.lib = %#v, want explicit []", enc.name, autoScope["lib"])
		}
		classicScope := scopeFiles[2].(map[string]any)["scope"].(map[string]any)
		if classicScope["typescript"] != true || classicScope["jsxPragma"] != "h" || classicScope["jsxFragment"] != "Frag" {
			t.Errorf("%s: classic scope = %#v, want typescript=true jsxPragma=h jsxFragment=Frag", enc.name, classicScope)
		}
	}
	if _, ok := got["rules"].(map[string]any)["p/r"].(map[string]any)["options"]; !ok {
		t.Error(`request rule JSON missing key "options"`)
	}

	// Decode a Node-shaped result payload and assert each wire field maps to
	// its Go field (filePath/startPos/endPos/fixes.range/suggestions/ruleErrors).
	const resJSON = `{"results":[{"filePath":"/proj/a.ts","cancelled":false,` +
		`"diagnostics":[{"ruleName":"p/r","messageId":"mid","message":"m",` +
		`"startPos":6,"endPos":11,"fixes":[{"range":[6,11],"text":"y"}],` +
		`"suggestions":[{"messageId":"s","desc":"d","fixes":[{"range":[0,1],"text":"z"}]}]}],` +
		`"ruleErrors":[{"rule":"p/r","message":"boom"}]}]}`
	var res EslintPluginLintResult
	if err := json.Unmarshal([]byte(resJSON), &res); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("want 1 result, got %d", len(res.Results))
	}
	fr := res.Results[0]
	if fr.FilePath != "/proj/a.ts" || fr.Cancelled {
		t.Errorf("file result decode wrong: %+v", fr)
	}
	if len(fr.Diagnostics) != 1 {
		t.Fatalf("want 1 diagnostic, got %d", len(fr.Diagnostics))
	}
	d := fr.Diagnostics[0]
	if d.RuleName != "p/r" || d.MessageId != "mid" || d.Message != "m" || d.StartPos != 6 || d.EndPos != 11 {
		t.Errorf("diagnostic decode wrong: %+v", d)
	}
	if len(d.Fixes) != 1 || d.Fixes[0].Range != [2]int{6, 11} || d.Fixes[0].Text != "y" {
		t.Errorf("fix decode wrong: %+v", d.Fixes)
	}
	if len(d.Suggestions) != 1 || d.Suggestions[0].MessageId != "s" || d.Suggestions[0].Desc != "d" ||
		len(d.Suggestions[0].Fixes) != 1 || d.Suggestions[0].Fixes[0].Range != [2]int{0, 1} {
		t.Errorf("suggestion decode wrong: %+v", d.Suggestions)
	}
	if len(fr.RuleErrors) != 1 || fr.RuleErrors[0].Rule != "p/r" || fr.RuleErrors[0].Message != "boom" {
		t.Errorf("ruleErrors decode wrong: %+v", fr.RuleErrors)
	}
}

// TestDispatchEslintPlugin_MultipleRulesPerFile pins the normal object-form
// usage: one file enables SEVERAL rules of one plugin. buildEslintPluginRequest
// must carry ALL of the file's rules in the request rules map, and severity must
// reattach per rule (each diagnostic keeps its own rule's level).
func TestDispatchEslintPlugin_MultipleRulesPerFile(t *testing.T) {
	text := "x\n"
	files := []EslintPluginFileInput{{
		Path: "/a.ts", ConfigKey: "/cfg", Text: &text,
		Rules: []rule.ConfiguredRule{
			pluginRule("uc/a", []any{"o"}, rule.SeverityError),
			pluginRule("uc/b", nil, rule.SeverityWarning),
		},
	}}
	var captured EslintPluginLintRequest
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		captured = req
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: "/a.ts",
			Diagnostics: []EslintPluginDiagnostic{
				{RuleName: "uc/a", Message: "ma", StartPos: 0, EndPos: 1},
				{RuleName: "uc/b", Message: "mb", StartPos: 0, EndPos: 1},
			},
		}}}, nil
	})
	sevByRule := map[string]rule.DiagnosticSeverity{}
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		sevByRule[d.RuleName] = d.Severity
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(captured.Rules) != 2 {
		t.Fatalf("request rules map must carry both rules, got %d: %v", len(captured.Rules), captured.Rules)
	}
	if _, ok := captured.Rules["uc/a"]; !ok {
		t.Error("uc/a missing from the request rules map")
	}
	if _, ok := captured.Rules["uc/b"]; !ok {
		t.Error("uc/b missing from the request rules map")
	}
	if sevByRule["uc/a"] != rule.SeverityError {
		t.Errorf("uc/a severity = %v, want Error", sevByRule["uc/a"])
	}
	if sevByRule["uc/b"] != rule.SeverityWarning {
		t.Errorf("uc/b severity = %v, want Warning", sevByRule["uc/b"])
	}
}

// TestDispatchEslintPlugin_DeadlineExceededSurfaces pins that when a batch's
// dispatch fails with context.DeadlineExceeded (the LSP fixAll timeout firing),
// DispatchEslintPluginRules surfaces an error for which errors.Is(err,
// context.DeadlineExceeded) holds — so an integration's timeout policy can
// recognize it — while the other (completed) batches still emit their
// diagnostics. (No mutex on the emitted map on purpose: onDiagnostic stays
// single-threaded, so -race catches a regression that emits concurrently.)
func TestDispatchEslintPlugin_DeadlineExceededSurfaces(t *testing.T) {
	const n = 6
	const failOn = "/f3.ts"
	files := make([]EslintPluginFileInput, n)
	texts := make([]string, n)
	for i := range files {
		texts[i] = "x\n"
		files[i] = EslintPluginFileInput{
			Path:      fmt.Sprintf("/f%d.ts", i),
			ConfigKey: "/cfg",
			Text:      &texts[i],
			Rules:     []rule.ConfiguredRule{pluginRule("uc/x", []any{i}, rule.SeverityError)}, // distinct option → distinct batch
		}
	}
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		if req.Files[0].Path == failOn {
			return nil, context.DeadlineExceeded
		}
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath:    req.Files[0].Path,
			Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 0, EndPos: 1}},
		}}}, nil
	})
	emitted := map[string]bool{}
	err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		emitted[d.FilePath] = true
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the surfaced error to wrap context.DeadlineExceeded, got %v", err)
	}
	if len(emitted) != n-1 {
		t.Errorf("expected the %d non-failing batches to still emit, got %d", n-1, len(emitted))
	}
	if emitted[failOn] {
		t.Errorf("the timed-out batch (%s) must not emit a diagnostic", failOn)
	}
}

// TestDispatchEslintPlugin_FixAndSuggestionsRebuilt pins the full
// rebuild+clamp+emit chain for a plugin rule that returns BOTH a fix and a
// suggestion. Elsewhere only the raw json.Unmarshal touches these fields; here
// the emitted RuleDiagnostic must carry the rebuilt fix and the rebuilt
// suggestion (message + range-clamped fix).
func TestDispatchEslintPlugin_FixAndSuggestionsRebuilt(t *testing.T) {
	text := "const x = 1;\n"
	files := []EslintPluginFileInput{{
		Path: "/a.ts", ConfigKey: "/cfg", Text: &text,
		Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)},
	}}
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: "/a.ts",
			Diagnostics: []EslintPluginDiagnostic{{
				RuleName: "uc/x", Message: "m", StartPos: 6, EndPos: 7,
				Fixes:       []EslintPluginFix{{Range: [2]int{6, 7}, Text: "y"}},
				Suggestions: []EslintPluginSuggestion{{MessageId: "sid", Desc: "use z", Fixes: []EslintPluginFix{{Range: [2]int{6, 7}, Text: "z"}}}},
			}},
		}}}, nil
	})
	var got rule.RuleDiagnostic
	gotN := 0
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, true, "eager", nil, func(d rule.RuleDiagnostic) {
		got = d
		gotN++
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotN != 1 {
		t.Fatalf("expected exactly 1 diagnostic, got %d", gotN)
	}
	fixes := got.Fixes()
	if len(fixes) != 1 || fixes[0].Text != "y" || fixes[0].Range.Pos() != 6 || fixes[0].Range.End() != 7 {
		t.Errorf("fix not rebuilt correctly: %+v", fixes)
	}
	if got.Suggestions == nil || len(*got.Suggestions) != 1 {
		t.Fatalf("expected exactly 1 rebuilt suggestion, got %v", got.Suggestions)
	}
	sg := (*got.Suggestions)[0]
	if sg.Message.Id != "sid" || sg.Message.Description != "use z" {
		t.Errorf("suggestion message wrong: %+v", sg.Message)
	}
	sgFixes := sg.Fixes()
	if len(sgFixes) != 1 || sgFixes[0].Text != "z" || sgFixes[0].Range.Pos() != 6 || sgFixes[0].Range.End() != 7 {
		t.Errorf("suggestion fix not rebuilt correctly: %+v", sgFixes)
	}

	checkLosslessFix := func(t *testing.T, source, fixJSON, want string) {
		t.Helper()
		input := []EslintPluginFileInput{{
			Path: "/a.ts", ConfigKey: "/cfg", Text: &source,
			Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)},
		}}
		dispatch := EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			payload := `{"results":[{"filePath":"/a.ts","diagnostics":[{"ruleName":"uc/x","fixes":[` + fixJSON + `],"suggestions":[{"desc":"alternative","fixes":[` + fixJSON + `]}]}]}]}`
			var result EslintPluginLintResult
			if err := json.Unmarshal([]byte(payload), &result); err != nil {
				return nil, err
			}
			return &result, nil
		})
		var diagnostics []rule.RuleDiagnostic
		if err := testDispatchEslintPluginRules(context.Background(), dispatch, input, true, SuggestionsModeEager, nil, func(d rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, d)
		}); err != nil {
			t.Fatal(err)
		}
		if len(diagnostics) != 1 {
			t.Fatalf("diagnostics = %+v", diagnostics)
		}
		diagnostic := diagnostics[0]
		fixes := diagnostic.Fixes()
		if len(fixes) != 1 || fixes[0].Range.Pos() != 0 || fixes[0].Range.End() != len(source) {
			t.Fatalf("merged fix lost its atomic range: %+v", fixes)
		}
		if output, unapplied, fixed := engine.ApplyRuleFixes(source, diagnostics); output != want || len(unapplied) != 0 || !fixed {
			t.Fatalf("fixed = %q, unapplied = %d, applied = %v; want %q", output, len(unapplied), fixed, want)
		}
		if diagnostic.Suggestions == nil || len(*diagnostic.Suggestions) != 1 {
			t.Fatalf("suggestions = %+v", diagnostic.Suggestions)
		}
		suggestion := (*diagnostic.Suggestions)[0]
		if !reflect.DeepEqual(suggestion.Fixes(), fixes) {
			t.Fatalf("suggestion fix = %+v, want %+v", suggestion.Fixes(), fixes)
		}
		if output, _, fixed := engine.ApplyRuleFixes(source, []rule.RuleSuggestion{suggestion}); output != want || !fixed {
			t.Fatalf("suggestion output = %q, applied = %v; want %q", output, fixed, want)
		}
	}
	for _, tc := range []struct {
		name string
		gap  string
	}{
		{"invalid byte", "\x80"},
		{"truncated sequence", "\xe2\x82"},
		{"surrogate bytes", "\xed\xa0\x80"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "a/*" + tc.gap + "*/b"
			fixJSON := fmt.Sprintf(`{"range":[0,%d],"text":"A/*\ufffd*/B","parts":[{"text":"A"},{"sourceRange":[1,%d]},{"text":"B"}]}`, len(source), len(source)-1)
			checkLosslessFix(t, source, fixJSON, "A/*"+tc.gap+"*/B")
		})
	}
	t.Run("surrogate replacement", func(t *testing.T) {
		checkLosslessFix(t, "a", `{"range":[0,1],"text":"\ud800"}`, "\ufffd")
	})
	t.Run("surrogate replacement part", func(t *testing.T) {
		checkLosslessFix(t, "a\x80", `{"range":[0,2],"text":"\udc00\ufffd","parts":[{"text":"\udc00"},{"sourceRange":[1,2]}]}`, "\ufffd\x80")
	})
}

// TestDispatchEslintPlugin_EmitsInBatchOrderDespiteOutOfOrderCompletion pins the
// #1050 determinism invariant: batches dispatch concurrently but diagnostics are
// EMITTED in batch (input) order, keeping CLI output / --fix stable run to run.
// The goroutines here finish in REVERSE order (batch 0 sleeps longest); emission
// must still be f0,f1,f2,f3.
func TestDispatchEslintPlugin_EmitsInBatchOrderDespiteOutOfOrderCompletion(t *testing.T) {
	const n = 4
	files := make([]EslintPluginFileInput, n)
	texts := make([]string, n)
	for i := range files {
		texts[i] = "x\n"
		files[i] = EslintPluginFileInput{
			Path:      fmt.Sprintf("/f%d.ts", i),
			ConfigKey: "/cfg",
			Text:      &texts[i],
			Rules:     []rule.ConfiguredRule{pluginRule("uc/x", []any{i}, rule.SeverityError)}, // distinct option → own batch
		}
	}
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		var idx int
		_, _ = fmt.Sscanf(req.Files[0].Path, "/f%d.ts", &idx)
		// Earlier batches sleep longer, so they complete LAST.
		time.Sleep(time.Duration(n-idx) * 15 * time.Millisecond)
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath:    req.Files[0].Path,
			Diagnostics: []EslintPluginDiagnostic{{RuleName: "uc/x", Message: "m", StartPos: 0, EndPos: 1}},
		}}}, nil
	})
	var order []string
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {
		order = append(order, d.FilePath)
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"/f0.ts", "/f1.ts", "/f2.ts", "/f3.ts"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("emission order = %v, want batch order %v", order, want)
	}
}

// TestDispatchEslintPlugin_RealErrorOutranksCanceled pins that with concurrent
// batches, an earlier batch's context.Canceled (a superseded file) does not mask
// a later batch's genuine transport error — the real error surfaces.
func TestDispatchEslintPlugin_RealErrorOutranksCanceled(t *testing.T) {
	mkFile := func(i int) EslintPluginFileInput {
		txt := "x\n"
		return EslintPluginFileInput{
			Path:      fmt.Sprintf("/f%d.ts", i),
			ConfigKey: "/cfg",
			Text:      &txt,
			Rules:     []rule.ConfiguredRule{pluginRule("uc/x", []any{i}, rule.SeverityError)},
		}
	}
	files := []EslintPluginFileInput{mkFile(0), mkFile(1)}
	boom := errors.New("transport boom")
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		if req.Files[0].Path == "/f0.ts" {
			// earlier batch: cooperative cancel (worker dropped a superseded file)
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: "/f0.ts", Cancelled: true}}}, nil
		}
		return nil, boom // later batch: a real transport failure
	})
	err := testDispatchEslintPluginRules(context.Background(), dispatch, files, false, "off", nil, func(d rule.RuleDiagnostic) {})
	if !errors.Is(err, boom) {
		t.Fatalf("expected the real transport error to surface, got %v", err)
	}
}

func TestBuildEslintPluginFileInputsUsesPreparedPlan(t *testing.T) {
	compilerProgram, paths := createTestProgramWithFiles(t, map[string]string{
		"native.ts": "export const native = 1;\n",
		"plugin.ts": "export const plugin = 1;\n",
	})
	nativeFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["native.ts"]))
	pluginFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["plugin.ts"]))
	if nativeFile == nil || pluginFile == nil {
		t.Fatalf("prepared plan fixtures are missing: native=%v plugin=%v", nativeFile != nil, pluginFile != nil)
	}
	nativeRule := rule.ConfiguredRule{Name: "native/rule", Severity: rule.SeverityError}
	pluginConfiguredRule := pluginRule("external/rule", []any{"option"}, rule.SeverityWarning)
	plan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{
		{File: nativeFile, Rules: engine.PrepareRuleSet([]rule.ConfiguredRule{nativeRule}, true)},
		{File: pluginFile, Rules: engine.PrepareRuleSet([]rule.ConfiguredRule{nativeRule, pluginConfiguredRule}, true)},
	}}})

	resolveCalls := 0
	inputs := BuildEslintPluginFileInputs(plan, func(filePath string) EslintPluginFileConfig {
		resolveCalls++
		if filePath != paths["plugin.ts"] {
			t.Errorf("resolved config for %q, want only plugin.ts", filePath)
		}
		return EslintPluginFileConfig{
			ConfigKey:       "owner-key",
			LanguageOptions: map[string]any{"sourceType": "module"},
			Settings:        map[string]any{"workspace": true},
		}
	})

	if resolveCalls != 1 {
		t.Fatalf("config resolver calls = %d, want one for plugin targets only", resolveCalls)
	}
	if len(inputs) != 1 {
		t.Fatalf("plugin inputs = %d, want 1", len(inputs))
	}
	input := inputs[0]
	if input.Path != paths["plugin.ts"] || input.SourceFile != pluginFile || input.Text != nil {
		t.Errorf("input source frame = %+v, want prepared plugin.ts source", input)
	}
	if input.ConfigKey != "owner-key" || input.LanguageOptions["sourceType"] != "module" || input.Settings["workspace"] != true {
		t.Errorf("input config projection = %+v", input)
	}
	if len(input.Rules) != 1 || input.Rules[0].Name != "external/rule" {
		t.Errorf("input rules = %v, want only the plugin rule", input.Rules)
	}

	withoutConfig := BuildEslintPluginFileInputs(plan, nil)
	if len(withoutConfig) != 1 || withoutConfig[0].ConfigKey != "" {
		t.Errorf("nil config resolver inputs = %+v, want one input without a routing key", withoutConfig)
	}
}

func TestDispatchEslintPluginRulesWithOutcomeSurfacesFailure(t *testing.T) {
	goodText := "good\n"
	badText := "bad\n"
	files := []EslintPluginFileInput{
		{
			Path:      "/repo/good.ts",
			ConfigKey: "/repo",
			Text:      &goodText,
			Rules:     []rule.ConfiguredRule{pluginRule("external/rule", []any{"good"}, rule.SeverityWarning)},
		},
		{
			Path:      "/repo/bad.ts",
			ConfigKey: "/repo",
			Text:      &badText,
			Rules:     []rule.ConfiguredRule{pluginRule("external/rule", []any{"bad"}, rule.SeverityError)},
		},
	}
	dispatchError := errors.New("WorkerPool: closed")
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		file := request.Files[0]
		if file.Path == "/repo/bad.ts" {
			return nil, dispatchError
		}
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: file.Path,
			Diagnostics: []EslintPluginDiagnostic{{
				RuleName: "external/rule",
				Message:  "reported before another batch failed",
				StartPos: 0,
				EndPos:   4,
			}},
		}}}, nil
	})

	outcome := testDispatchEslintPluginRulesWithOutcome(
		context.Background(),
		dispatch,
		files,
		false,
		SuggestionsModeOff,
		nil,
	)
	if !errors.Is(outcome.DispatchError, dispatchError) {
		t.Fatalf("dispatch error = %v, want %v", outcome.DispatchError, dispatchError)
	}
	if len(outcome.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %d, want partial result plus failure: %+v", len(outcome.Diagnostics), outcome.Diagnostics)
	}
	if outcome.Diagnostics[0].RuleName != "external/rule" {
		t.Errorf("first diagnostic = %q, want successful batch result", outcome.Diagnostics[0].RuleName)
	}
	failure := outcome.Diagnostics[1]
	if failure.RuleName != "rslint/plugin-lint-error" || failure.Severity != rule.SeverityError {
		t.Errorf("failure diagnostic = %q/%v", failure.RuleName, failure.Severity)
	}
	if failure.FilePath != files[0].Path {
		t.Errorf("failure path = %q, want first input %q", failure.FilePath, files[0].Path)
	}
	if !strings.Contains(failure.Message.Description, dispatchError.Error()) {
		t.Errorf("failure message = %q, want dispatch error", failure.Message.Description)
	}
}

func TestDispatchEslintPluginRulesWithOutcomePreservesCancellation(t *testing.T) {
	dispatch := EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return nil, context.Canceled
	})
	outcome := testDispatchEslintPluginRulesWithOutcome(
		context.Background(),
		dispatch,
		[]EslintPluginFileInput{{
			Path:      "/repo/a.ts",
			ConfigKey: "/repo",
			Rules:     []rule.ConfiguredRule{pluginRule("external/rule", nil, rule.SeverityError)},
		}},
		false,
		SuggestionsModeOff,
		nil,
	)
	if !errors.Is(outcome.DispatchError, context.Canceled) {
		t.Fatalf("dispatch error = %v, want context.Canceled", outcome.DispatchError)
	}
	if len(outcome.Diagnostics) != 0 {
		t.Errorf("cancellation diagnostics = %v, want none", outcome.Diagnostics)
	}
	t.Run("frozen frame allocation after cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		released := 0
		provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
			cancel()
			return &EslintPluginBatch{
				Allocate: func(int) []byte { panic(ctx.Err()) },
				Release:  func() { released++ },
				Dispatch: func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					t.Fatal("dispatched canceled input")
					return &EslintPluginLintResult{}, nil
				},
			}, nil
		})
		outcome := DispatchEslintPluginRulesWithOutcome(ctx, provider, pluginTestFrames([]EslintPluginFileInput{{
			Path:  "/repo/a.ts",
			Rules: []rule.ConfiguredRule{pluginRule("external/rule", nil, rule.SeverityError)},
		}}), false, SuggestionsModeOff, nil)
		if released != 1 {
			t.Fatalf("released output %d times, want once", released)
		}
		if !errors.Is(outcome.DispatchError, context.Canceled) || len(outcome.Diagnostics) != 0 {
			t.Fatalf("canceled allocation outcome = %+v", outcome)
		}
	})
}

func TestDispatchEslintPluginRulesWithOutcomeReturnsProtocolNotices(t *testing.T) {
	text := "const value = 1;"
	rules := []rule.ConfiguredRule{
		pluginRule("external/throws", nil, rule.SeverityError),
		pluginRule("external/warns", nil, rule.SeverityWarning),
		pluginRule("external/healthy", nil, rule.SeverityError),
	}
	files := []EslintPluginFileInput{
		{Path: "/repo/present.ts", Text: &text, Rules: rules},
		{Path: "/repo/missing.ts", Text: &text, Rules: rules},
		{Path: "/repo/stopped.ts", Text: &text, Rules: rules},
		{Path: "/repo/bad-id.ts", Text: &text, Rules: rules},
		{Path: "/repo/mislabeled.ts", Text: &text, Rules: rules},
	}
	task := pluginTask{
		inputs:           pluginTestFrames(files),
		collectFailures:  true,
		targetPathByWire: map[string]string{"/repo/present.ts": "target/present.ts"},
	}
	outcome := task.runRaw(
		context.Background(),
		EslintPluginDispatchFunc(func(_ context.Context, _ EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
				FilePath: "/repo/present.ts",
				RuleErrors: []EslintPluginRuleError{
					{Rule: "external/throws", Message: "first exception"},
					{Rule: "external/warns"},
					{Rule: "external/throws", Message: "second exception"},
				},
				Diagnostics: []EslintPluginDiagnostic{
					{RuleName: "external/throws", Message: "finding before failure"},
				},
			}, {FilePath: "/repo/stopped.ts", ParseError: eslintPluginShutdownSentinel}, {
				FilePath: "/repo/bad-id.ts", RuleErrors: []EslintPluginRuleError{{Rule: "external/unconfigured"}},
			}, {
				FilePath: "/repo/mislabeled.ts", Diagnostics: []EslintPluginDiagnostic{{RuleName: "no-debugger", Message: "unexpected diagnostic"}},
			}}}, nil
		}),
	)
	failures, err := (ObservationResult{pluginKind: pluginObservationJoined, pluginOutcome: outcome}).PluginFailures()
	if err != nil || len(outcome.Diagnostics) != 6 {
		t.Fatalf("outcome = %+v, want four rule failures and both findings", outcome)
	}
	for _, notice := range []EslintPluginProtocolNotice{
		{Kind: EslintPluginMissingFileResult, FilePath: "/repo/missing.ts"},
		{Kind: EslintPluginUnconfiguredDiagnostic, FilePath: "/repo/mislabeled.ts", RuleName: "no-debugger"},
	} {
		if !slices.Contains(outcome.Notices, notice) {
			t.Errorf("missing notice %+v", notice)
		}
	}
	incomplete := PluginFileFailure{FileIncomplete: true, Rules: []string{"external/throws", "external/healthy"}}
	want := map[string]PluginFileFailure{
		"target/present.ts":   {Rules: []string{"external/throws"}},
		"/repo/missing.ts":    incomplete,
		"/repo/stopped.ts":    incomplete,
		"/repo/bad-id.ts":     incomplete,
		"/repo/mislabeled.ts": incomplete,
	}
	if !reflect.DeepEqual(failures, want) {
		t.Errorf("plugin failures = %+v, want %+v", failures, want)
	}
	if !slices.ContainsFunc(outcome.Diagnostics, func(d rule.RuleDiagnostic) bool {
		return d.RuleName == "no-debugger" && d.Origin == rule.DiagnosticOriginPluginFailure && d.Severity == rule.SeverityError
	}) {
		t.Error("a mislabeled diagnostic must remain visible independently of the native rule")
	}
}

func TestDispatchFailureMarksReadyFilesIncomplete(t *testing.T) {
	text := "x"
	rules := []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}
	task := pluginTask{collectFailures: true, inputs: pluginTestFrames([]EslintPluginFileInput{
		{Path: "a.js", Text: &text, Rules: rules},
		{Path: "b.js", Text: &text, Rules: rules},
	})}
	outcome := task.runRaw(t.Context(), EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return nil, errors.New("worker crashed")
	}))
	failures, err := (ObservationResult{pluginOutcome: outcome}).PluginFailures()
	if err == nil || len(failures) != 2 || !failures["a.js"].FileIncomplete || !failures["b.js"].FileIncomplete {
		t.Fatalf("dispatch failure produced failures=%v, err=%v", failures, err)
	}
}

func TestMalformedPluginFixReportsDispatchError(t *testing.T) {
	text := "x"
	rules := []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}
	task := pluginTask{collectFailures: true, inputs: pluginTestFrames([]EslintPluginFileInput{
		{Path: "complete.js", Text: &text, Rules: rules},
		{Path: "partial.js", Text: &text, Rules: rules},
	})}
	finding := EslintPluginDiagnostic{RuleName: "plugin/check", Message: "found"}
	badFix := EslintPluginDiagnostic{RuleName: "plugin/check", Fixes: []EslintPluginFix{{
		Parts: []EslintPluginFixPart{{SourceRange: &[2]int{0, 2}}},
	}}}
	outcome := task.runRaw(t.Context(), EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{
			{FilePath: "complete.js", Diagnostics: []EslintPluginDiagnostic{finding}},
			{FilePath: "partial.js", Diagnostics: []EslintPluginDiagnostic{finding, badFix}},
		}}, nil
	}))
	_, err := (ObservationResult{pluginOutcome: outcome}).PluginFailures()
	if err == nil {
		t.Fatalf("expected malformed fix panic to report a dispatch error")
	}
}

func TestDispatchEslintPluginRulesWithOutcomeSkipsEmptyInput(t *testing.T) {
	called := false
	dispatch := EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		called = true
		return &EslintPluginLintResult{}, nil
	})
	outcome := testDispatchEslintPluginRulesWithOutcome(
		context.Background(),
		dispatch,
		nil,
		false,
		SuggestionsModeOff,
		nil,
	)
	if outcome.DispatchError != nil || len(outcome.Diagnostics) != 0 {
		t.Errorf("empty dispatch outcome = %+v, want zero value", outcome)
	}
	if called {
		t.Error("dispatch called for empty input")
	}
}

func TestDispatchEslintPluginReleasesProjectedFrameAfterTransfer(t *testing.T) {
	text := "const value = '" + strings.Repeat("x", 5<<20) + "';"
	input := EslintPluginFileInput{
		Path:       "/repo/file.ts",
		Text:       &text,
		SourceFile: pluginSyntax("/repo/file.ts", text),
		Rules:      []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)},
	}
	outcome := DispatchEslintPluginRulesWithOutcome(context.Background(),
		EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			if len(request.Files) != 1 || len(request.Files[0].Frame) <= 4<<20 {
				return nil, errors.New("expected a large projected frame")
			}
			wire, frames := request.WithFrameAttachments()
			frame := weak.Make(&frames[0][0])
			// Model completed publication without mutating the request. Only the
			// transport's copy and frame-free wire metadata are needed from here.
			published := bytes.Clone(frames[0])
			runtime.GC()
			if frame.Value() != nil {
				return nil, errors.New("projected frame remains reachable after transfer")
			}
			runtime.KeepAlive(published)
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: wire.Files[0].Path}}}, nil
		}), []EslintPluginFileInput{input}, false, SuggestionsModeOff, nil)
	if outcome.DispatchError != nil {
		t.Fatal(outcome.DispatchError)
	}
}

func pluginSyntax(path, text string) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: tspath.RootedFilePath(path), PathKey: tspath.PathKey(tspath.NormalizePath(path))}, strings.TrimPrefix(text, "\ufeff"), core.GetScriptKindFromFileName(tspath.RootedFilePath(path)))
}

// Policy tests treat frozen frames as opaque bytes. Projection and output
// lifetime tests below exercise the real encoder separately.
func pluginTestFrames(inputs []EslintPluginFileInput) []EslintPluginFileInput {
	inputs = slices.Clone(inputs)
	for index := range inputs {
		if inputs[index].Frame == nil && inputs[index].FrameError == "" {
			inputs[index].Frame = []byte{0, 255, 1}
		}
	}
	return inputs
}
func testDispatchEslintPluginRules(ctx context.Context, dispatch EslintPluginDispatchFunc, inputs []EslintPluginFileInput, fixes bool, suggestions string, timing *TimingCollector, emit DiagnosticHandler) error {
	return DispatchEslintPluginRules(ctx, dispatch, pluginTestFrames(inputs), fixes, suggestions, timing, emit)
}
func testDispatchEslintPluginRulesWithOutcome(ctx context.Context, dispatch EslintPluginDispatchFunc, inputs []EslintPluginFileInput, fixes bool, suggestions string, timing *TimingCollector) EslintPluginDispatchOutcome {
	return DispatchEslintPluginRulesWithOutcome(ctx, dispatch, pluginTestFrames(inputs), fixes, suggestions, timing)
}
func testDispatchEslintPluginRulesAsync(ctx context.Context, dispatch EslintPluginDispatchFunc, inputs []EslintPluginFileInput, fixes bool, suggestions string, timing *TimingCollector) <-chan EslintPluginDispatchOutcome {
	return DispatchEslintPluginRulesAsync(ctx, dispatch, pluginTestFrames(inputs), fixes, suggestions, timing)
}

func TestDispatchEslintPluginProjectionWindowsOwnFrames(t *testing.T) {
	t.Run("bounded output blocks preserve every borrowed view", func(t *testing.T) {
		var builder pluginProjectionBuffers
		for round := range 2 {
			var frames [][]byte
			for index, size := range []int{1, 64 << 10, 1<<20 + 3, 2<<20 + 7, 32 << 10, 4<<20 + 1} {
				frame := builder.allocate(size)
				if len(frame) != size || cap(frame) != size {
					t.Fatal("output view can extend into another frame")
				}
				for offset := range frame {
					frame[offset] = byte(index + round)
				}
				frames = append(frames, frame)
				for previous, borrowed := range frames {
					for _, value := range borrowed {
						if value != byte(previous+round) {
							t.Fatal("allocation changed an earlier borrowed frame")
						}
					}
				}
			}
			capacity := 0
			for _, block := range builder.output {
				capacity += cap(block)
			}
			if capacity != builder.outputCapacity || capacity > 4<<20 {
				t.Fatal("retained output exceeded the cache bound")
			}
			builder.reset()
			for _, block := range builder.output {
				if len(block) != 0 {
					t.Fatal("reset retained a reserved output span")
				}
			}
		}
	})
	inputs := make([]EslintPluginFileInput, 65)
	for index := range inputs {
		path := fmt.Sprintf("/repo/file%d.ts", index)
		// Vary frame sizes enough to allocate several stable output blocks
		// and exceed its cache bound within each complete window.
		text := fmt.Sprintf("const value%d = %d; /*%s*/", index, index, strings.Repeat("pad ", (index%pluginWindowFiles+1)*2048))
		inputs[index] = EslintPluginFileInput{Path: path, Text: &text, SourceFile: pluginSyntax(path, text), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}}
	}
	var windows []int
	var frames [][]byte
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		windows = append(windows, len(request.Files))
		results := make([]EslintPluginFileResult, len(request.Files))
		for index, file := range request.Files {
			// Dispatch borrows newly projected bytes until it returns. A
			// retained snapshot, like shared/inline transport, owns its copy.
			frames = append(frames, bytes.Clone(file.Frame))
			results[index].FilePath = file.Path
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	ownedInputs := slices.Clone(inputs)
	if err := dispatchOneBatch(context.Background(), dispatch, ownedInputs, make(chan *pluginProjectionBuffers, 1), false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(windows, []int{32, 32, 1}) {
		t.Fatalf("unbounded windows: %v", windows)
	}
	for index, frame := range frames {
		if ownedInputs[index].SourceFile != nil || ownedInputs[index].Text != nil {
			t.Fatal("completed projection retained an owned input slot")
		}
		if !bytes.HasSuffix(frame, []byte(*inputs[index].Text)) {
			t.Fatal("later projection overwrote an earlier frame")
		}
		if inputs[index].Frame != nil {
			t.Fatal("dispatch retained a whole-group frame cache")
		}
	}
	t.Run("byte limit leaves the next output unallocated", func(t *testing.T) {
		inputs := make([]EslintPluginFileInput, 3)
		for index := range inputs {
			path := fmt.Sprintf("/repo/lookahead%d.ts", index)
			text := fmt.Sprintf("const lookahead%d = %d;", index, index)
			inputs[index] = EslintPluginFileInput{Path: path, Text: &text, SourceFile: pluginSyntax(path, text), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}}
		}
		// Frozen inputs are opaque to the scheduler. Fill the byte window so
		// the next projection must wait for the next request before allocating.
		inputs[0].Frame = make([]byte, pluginWindowBytes)
		calls := 0
		dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			calls++
			for _, file := range request.Files {
				if file.Path != inputs[0].Path {
					for _, input := range inputs[1:] {
						if file.Path == input.Path && !bytes.HasSuffix(file.Frame, []byte(*input.Text)) {
							t.Fatal("recycled storage overwrote the pending frame")
						}
					}
				}
			}
			return &EslintPluginLintResult{}, nil
		})
		allocations, releases := 0, 0
		provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
			return &EslintPluginBatch{Allocate: func(size int) []byte { allocations++; return make([]byte, size) }, Dispatch: dispatch, Release: func() { releases++ }}, nil
		})
		if err := dispatchOneBatch(context.Background(), provider, slices.Clone(inputs), make(chan *pluginProjectionBuffers, 1), false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if calls != 2 || releases != 2 || allocations != 3 {
			t.Fatalf("windows/callbacks/allocations = %d/%d/%d, want 2/2/3", calls, releases, allocations)
		}
	})
	t.Run("type eligibility leaves the frame window unchanged", func(t *testing.T) {
		text := "export const value = 1;"
		typed := EslintPluginFileInput{Path: "/repo/typed.ts", Text: &text, SourceFile: pluginSyntax("/repo/typed.ts", text), TypeServices: &EslintPluginFileTypeServices{}}
		var builder estree.Builder
		frozen := typed
		frame, err := projectPluginFrame(t.Context(), &builder, &frozen, nil)
		if err != nil {
			t.Fatalf("freeze typed input: %v", err)
		}
		frozen.Frame = frame
		large := make([]byte, pluginWindowBytes)
		for _, input := range []EslintPluginFileInput{typed, frozen} {
			// Only the ESTree frame counts against the first window. An
			// oversized ESTree frame still runs by itself.
			inputs := []EslintPluginFileInput{
				{Path: "/repo/full.ts", Frame: large[:pluginWindowBytes-len(frame)]},
				input,
				{Path: "/repo/oversize.ts", Frame: make([]byte, pluginWindowBytes+1), TypeServices: &EslintPluginFileTypeServices{}},
			}
			var windows []int
			dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				windows = append(windows, len(request.Files))
				return &EslintPluginLintResult{}, nil
			})
			if err := dispatchOneBatch(t.Context(), dispatch, inputs, make(chan *pluginProjectionBuffers, 1), false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}, func(EslintPluginProtocolNotice) {}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(windows, []int{2, 1}) {
				t.Errorf("eligible file windows = %v, want [2 1]", windows)
			}
		}
	})
}

func TestDispatchEslintPluginProjectionFailureCannotFallBack(t *testing.T) {
	current := "const current = 1;"
	stale := "const stale = 2;"
	input := EslintPluginFileInput{Path: "/repo/file.ts", Text: &stale, SourceFile: pluginSyntax("/repo/file.ts", current), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}}
	var diagnostics []rule.RuleDiagnostic
	called := false
	outcome := DispatchEslintPluginRulesWithOutcome(context.Background(), EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		called = true
		return &EslintPluginLintResult{}, nil
	}), []EslintPluginFileInput{input}, false, SuggestionsModeOff, nil)
	diagnostics = outcome.Diagnostics
	if called || len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Message.Description, "does not match Program syntax") {
		t.Fatalf("projection failure became a successful lint: %v/%+v", called, outcome)
	}
	input.Text = nil
	var builder estree.Builder
	if _, err := projectPluginFrame(context.Background(), &builder, &input, nil); err == nil {
		t.Fatal("missing snapshot accepted")
	}
	input.Text = &current
	input.SourceFile.Statements.Nodes[0].Kind = ast.KindUnknown
	if frame, err := projectPluginFrame(context.Background(), &builder, &input, nil); err == nil || frame != nil {
		t.Fatal("unknown syntax accepted")
	}
}

func TestDispatchEslintPluginHomogeneousWindowsOverlapAndKeepOrder(t *testing.T) {
	limit := dispatchConcurrency()
	inputs := make([]EslintPluginFileInput, pluginWindowFiles*(limit+3)+1)
	for index := range inputs {
		text := fmt.Sprintf("const value%d = %d;", index, index)
		path := fmt.Sprintf("/repo/%d.ts", index)
		inputs[index] = EslintPluginFileInput{Path: path, Text: &text, SourceFile: pluginSyntax(path, text), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan struct{}, limit)
	release := make(chan struct{})
	dispatch := EslintPluginDispatchFunc(func(ctx context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		before := make([][]byte, len(request.Files))
		for index, file := range request.Files {
			before[index] = bytes.Clone(file.Frame)
		}
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		results := make([]EslintPluginFileResult, len(request.Files))
		for index, file := range request.Files {
			runtime.Gosched()
			if !bytes.Equal(file.Frame, before[index]) {
				return nil, errors.New("another request reused an in-flight output buffer")
			}
			results[index] = EslintPluginFileResult{FilePath: file.Path, Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/check", Message: "diagnostic", StartPos: 0, EndPos: 1}}}
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	outcomes := make(chan EslintPluginDispatchOutcome, 1)
	go func() {
		outcomes <- DispatchEslintPluginRulesWithOutcome(ctx, dispatch, inputs, false, SuggestionsModeOff, nil)
	}()
	for range limit {
		select {
		case <-started:
		case <-ctx.Done():
			<-outcomes
			t.Fatal("homogeneous windows did not use existing dispatch concurrency")
		}
	}
	close(release)
	outcome := <-outcomes
	if outcome.DispatchError != nil || len(outcome.Diagnostics) != len(inputs) {
		t.Fatalf("outcome = %+v", outcome)
	}
	for index, diagnostic := range outcome.Diagnostics {
		if diagnostic.FilePath != inputs[index].Path {
			t.Fatal("concurrent projection windows reordered diagnostics")
		}
	}
}

func TestDispatchEslintPluginProjectionErrorsKeepFileOrder(t *testing.T) {
	inputs := make([]EslintPluginFileInput, 3)
	for index := range inputs {
		path := fmt.Sprintf("/repo/%d.ts", index)
		text := "const x = 1;"
		inputs[index] = EslintPluginFileInput{Path: path, Text: &text, SourceFile: pluginSyntax(path, text), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}}
	}
	stale := "const stale = 1;"
	inputs[1].Text = &stale
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		if len(request.Files) != 2 {
			t.Fatalf("failed file sent to worker: %+v", request.Files)
		}
		results := make([]EslintPluginFileResult, len(request.Files))
		for index, file := range request.Files {
			results[index] = EslintPluginFileResult{FilePath: file.Path, Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/check", Message: "diagnostic", StartPos: 0, EndPos: 1}}}
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	outcome := DispatchEslintPluginRulesWithOutcome(context.Background(), dispatch, inputs, false, SuggestionsModeOff, nil)
	if outcome.DispatchError != nil || len(outcome.Diagnostics) != 3 {
		t.Fatalf("outcome = %+v", outcome)
	}
	for index, diagnostic := range outcome.Diagnostics {
		if diagnostic.FilePath != inputs[index].Path {
			t.Fatalf("projection errors reordered results: %+v", outcome.Diagnostics)
		}
	}
}

// Test storage invalidates every borrowed byte at Release, independently of the
// owned-frame adapter, so result rebuilding cannot accidentally depend on it.
type testPluginBatchProvider func(context.Context) (*EslintPluginBatch, error)

func (f testPluginBatchProvider) OpenBatch(ctx context.Context) (*EslintPluginBatch, error) {
	return f(ctx)
}

func TestDispatchEslintPluginUsesBatchOwnedOutput(t *testing.T) {
	for _, failure := range []string{"", "dispatch panic"} {
		t.Run(failure, func(t *testing.T) {
			opened, released, allocated := 0, 0, 0
			inputs := make([]EslintPluginFileInput, 33)
			expected := make(map[string][]byte)
			for i := range inputs {
				path := fmt.Sprintf("/repo/owned%d.ts", i)
				text := fmt.Sprintf("const value%d = '世界😀';", i)
				file := pluginSyntax(path, text)
				inputs[i] = EslintPluginFileInput{Path: path, Text: &text, SourceFile: file, Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}}
				var b estree.Builder
				data, err := b.Build(context.Background(), file, estree.Options{SourceType: "module"})
				if err != nil {
					t.Fatal(err)
				}
				expected[path] = data
			}
			provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
				opened++
				storage := make([]byte, 64<<10)
				used := 0
				closed := false
				return &EslintPluginBatch{
					Allocate: func(size int) []byte {
						if closed {
							panic("allocation after release")
						}
						allocated++
						data := storage[used : used+size : used+size]
						used += size
						return data
					},
					Dispatch: func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
						if closed {
							panic("dispatch after release")
						}
						if failure != "" {
							panic("fixture dispatch panic")
						}
						for _, f := range req.Files {
							if !bytes.Equal(f.Frame, expected[f.Path]) {
								return nil, errors.New("provided output changed the encoded frame")
							}
						}
						return &EslintPluginLintResult{}, nil
					},
					Release: func() {
						if closed {
							panic("double output release")
						}
						closed = true
						released++
						for i := range storage {
							storage[i] = 0xee
						}
					},
				}, nil
			})
			err := dispatchOneBatch(context.Background(), provider, slices.Clone(inputs), make(chan *pluginProjectionBuffers, 1), false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}, nil, nil, nil)
			if failure == "" && err != nil {
				t.Fatal(err)
			}
			if failure != "" && err == nil {
				t.Fatal("dispatch panic was lost")
			}
			if opened != released || (failure == "" && (opened != 2 || allocated != 33)) {
				t.Fatalf("output lifetime opened/released/allocated=%d/%d/%d", opened, released, allocated)
			}
		})
	}
}

func TestDispatchEslintPlugin_IntraGroupLPTAndAntiHoLWindowsPreserveExactOutputOrder(t *testing.T) {
	// Construct a single homogeneous group with 40 small files followed by 6
	// giant >= 160 KiB files at the alphabetical tail. Concurrent dispatch must
	// schedule the giant files FIRST in bounded pluginGiantWindowFiles (3-file)
	// windows while still emitting diagnostics and notices in 100% original
	// input order.
	const smallCount = 40
	const giantCount = 6
	inputs := make([]EslintPluginFileInput, 0, smallCount+giantCount)
	expectedOrder := make([]string, 0, smallCount+giantCount)
	for i := range smallCount {
		path := fmt.Sprintf("/repo/a_small_%02d.ts", i)
		text := fmt.Sprintf("const s%d = %d;\n", i, i)
		inputs = append(inputs, EslintPluginFileInput{
			Path:       path,
			ConfigKey:  "/repo",
			Text:       &text,
			SourceFile: pluginSyntax(path, text),
			Rules:      []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityWarning)},
		})
		expectedOrder = append(expectedOrder, path)
	}
	giantBody := strings.Repeat("export const segment = 123456789;\n", 5200) // > 170 KiB
	for g := range giantCount {
		path := fmt.Sprintf("/repo/z_giant_%02d.ts", g)
		text := giantBody
		inputs = append(inputs, EslintPluginFileInput{
			Path:       path,
			ConfigKey:  "/repo",
			Text:       &text,
			SourceFile: pluginSyntax(path, text),
			Rules:      []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityWarning)},
		})
		expectedOrder = append(expectedOrder, path)
	}

	var mu sync.Mutex
	var firstWave [][]string
	waveReady := make(chan struct{})
	var giantWindowSizes []int
	var allWindowSizes []int
	var activeGiants, maxConcurrentGiants int
	resources := &pluginDispatchResources{
		slots:    make(chan struct{}, 2),
		builders: make(chan *pluginProjectionBuffers, 2),
	}
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		isGiant := len(req.Files) > 0 && strings.Contains(req.Files[0].Path, "z_giant_")
		var waitWave bool
		mu.Lock()
		allWindowSizes = append(allWindowSizes, len(req.Files))
		if len(firstWave) < 2 {
			paths := make([]string, len(req.Files))
			for idx, f := range req.Files {
				paths[idx] = f.Path
			}
			firstWave = append(firstWave, paths)
			waitWave = true
			if len(firstWave) == 2 {
				close(waveReady)
			}
		}
		if isGiant {
			giantWindowSizes = append(giantWindowSizes, len(req.Files))
			activeGiants++
			if activeGiants > maxConcurrentGiants {
				maxConcurrentGiants = activeGiants
			}
		}
		mu.Unlock()
		if waitWave {
			<-waveReady
		}
		if isGiant {
			mu.Lock()
			activeGiants--
			mu.Unlock()
		}
		results := make([]EslintPluginFileResult, len(req.Files))
		for idx, f := range req.Files {
			results[idx] = EslintPluginFileResult{
				FilePath: f.Path,
				Diagnostics: []EslintPluginDiagnostic{{
					RuleName: "plugin/check",
					Message:  f.Path,
					StartPos: 0,
					EndPos:   5,
				}},
			}
		}
		return &EslintPluginLintResult{Results: results}, nil
	})

	var gotOrder []string
	notices, err := resources.dispatch(
		context.Background(),
		dispatch,
		slices.Clone(inputs),
		false,
		SuggestionsModeOff,
		nil,
		true,
		func(d rule.RuleDiagnostic) { gotOrder = append(gotOrder, d.FilePath) },
		nil,
		nil,
		nil,
	)
	if err != nil || len(notices) != 0 {
		t.Fatalf("dispatch err=%v notices=%v", err, notices)
	}
	var firstWaveGiant []string
	var firstWaveSmall []string
	for _, batch := range firstWave {
		if len(batch) > 0 && strings.Contains(batch[0], "z_giant_") {
			firstWaveGiant = batch
		} else if len(batch) > 0 {
			firstWaveSmall = batch
		}
	}
	if len(firstWaveGiant) != pluginGiantWindowFiles {
		t.Fatalf("expected giant tail batch in first wave of size %d, got firstWave=%v", pluginGiantWindowFiles, firstWave)
	}
	if len(firstWaveSmall) == 0 {
		t.Fatalf("expected normal batch scheduled concurrently alongside giant cap in first wave, got firstWave=%v", firstWave)
	}
	if maxConcurrentGiants != 1 {
		t.Fatalf("maxConcurrentGiants = %d, want 1", maxConcurrentGiants)
	}
	slices.Sort(allWindowSizes)
	if !slices.Equal(allWindowSizes, []int{3, 3, 8, 32}) {
		t.Fatalf("all window sizes = %v, want [3 3 8 32]", allWindowSizes)
	}
	if !slices.Equal(giantWindowSizes, []int{3, 3}) {
		t.Fatalf("giant window sizes = %v, want [3 3]", giantWindowSizes)
	}
	if !slices.Equal(gotOrder, expectedOrder) {
		t.Fatalf("diagnostic output order diverged from input order: got %v, want %v", gotOrder[:5], expectedOrder[:5])
	}

	// Duplicate paths in direct DispatchEslintPluginRules calls skip LPT reordering
	// so result-map tie-breaking preserves legacy input order, while pipeline-validated
	// unique-path batches skip allocating a second seen map.
	shortText := "const x = 1;\n"
	heavyText := strings.Repeat("export const h = 1;\n", 3000) // > 48 KiB
	dupInputs := []EslintPluginFileInput{
		{Path: "/repo/dup.ts", ConfigKey: "/repo", Text: &shortText, SourceFile: pluginSyntax("/repo/dup.ts", shortText), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityWarning)}},
		{Path: "/repo/dup.ts", ConfigKey: "/repo", Text: &heavyText, SourceFile: pluginSyntax("/repo/dup.ts", heavyText), Rules: []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityWarning)}},
	}
	if shouldReorderPluginGroup(dupInputs, false) {
		t.Fatal("shouldReorderPluginGroup unexpectedly reordered duplicate paths on direct entry")
	}
	if !shouldReorderPluginGroup(dupInputs, true) {
		t.Fatal("shouldReorderPluginGroup should skip duplicate scan when caller already validated unique paths")
	}
}

func TestDispatchEslintPlugin_CancelledHeavyFilePreservesSiblingDiagnostics(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	smallText := "const a = 1;\n"
	heavyText := strings.Repeat("export const b = 1;\n", 3000) // > 48 KiB -> sorted ahead of a.js
	inputs := []EslintPluginFileInput{
		{
			Path:      "/repo/a.js",
			ConfigKey: "/repo",
			Text:      &smallText,
			Rules:     []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)},
		},
		{
			Path:      "/repo/b.js",
			ConfigKey: "/repo",
			Text:      &heavyText,
			Rules:     []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)},
		},
	}
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		if len(req.Files) != 2 || req.Files[0].Path != "/repo/b.js" {
			t.Fatalf("expected heavy /repo/b.js sorted first in 2-file batch, got %+v", req.Files)
		}
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{
			{
				FilePath: "/repo/a.js",
				Diagnostics: []EslintPluginDiagnostic{{
					RuleName: "plugin/check",
					Message:  "keep completed diagnostic",
					StartPos: 0,
					EndPos:   5,
				}},
			},
			{
				FilePath:  "/repo/b.js",
				Cancelled: true,
			},
		}}, nil
	})
	var got []rule.RuleDiagnostic
	err := testDispatchEslintPluginRules(
		context.Background(),
		dispatch,
		inputs,
		false,
		SuggestionsModeOff,
		nil,
		func(d rule.RuleDiagnostic) { got = append(got, d) },
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatch error = %v, want context.Canceled", err)
	}
	if len(got) != 1 || got[0].FilePath != "/repo/a.js" {
		t.Fatalf("diagnostics = %+v, want 1 diagnostic on /repo/a.js", got)
	}
	t.Run("records cancelled file incomplete and preserves later byte-split window diagnostics", func(t *testing.T) {
		giantText := strings.Repeat("export const g = 1;\n", 9000) // > 160 KiB -> giant 3-file batch cap
		fiveMiBFrame := make([]byte, 5<<20)                        // 5 + 5 = 10 MiB > 8 MiB pluginWindowBytes -> 2 windows!
		task := pluginTask{
			collectFailures: true,
			inputs: []EslintPluginFileInput{
				{
					Path:      "/repo/first_giant.js",
					ConfigKey: "/repo",
					Text:      &giantText,
					Frame:     fiveMiBFrame,
					Rules:     []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)},
				},
				{
					Path:      "/repo/second_giant.js",
					ConfigKey: "/repo",
					Text:      &giantText,
					Frame:     fiveMiBFrame,
					Rules:     []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)},
				},
			},
		}
		var windows int
		outcome := task.runRaw(t.Context(), EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			windows++
			if len(req.Files) != 1 {
				t.Fatalf("expected 5 MiB frames split into 1-file windows, got %d", len(req.Files))
			}
			if req.Files[0].Path == "/repo/first_giant.js" {
				return &EslintPluginLintResult{Results: []EslintPluginFileResult{
					{FilePath: "/repo/first_giant.js", Cancelled: true},
				}}, nil
			}
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{
				{
					FilePath: "/repo/second_giant.js",
					Diagnostics: []EslintPluginDiagnostic{{
						RuleName: "plugin/check",
						Message:  "window-2 diagnostic",
						StartPos: 0,
						EndPos:   6,
					}},
				},
			}}, nil
		}))
		failures, dispatchErr := (ObservationResult{pluginOutcome: outcome}).PluginFailures()
		if !errors.Is(dispatchErr, context.Canceled) {
			t.Fatalf("dispatchErr = %v, want context.Canceled", dispatchErr)
		}
		if windows != 2 {
			t.Fatalf("windows = %d, want 2", windows)
		}
		if len(outcome.Diagnostics) != 1 || outcome.Diagnostics[0].FilePath != "/repo/second_giant.js" {
			t.Fatalf("diagnostics = %+v, want 1 diagnostic on /repo/second_giant.js", outcome.Diagnostics)
		}
		if !failures["/repo/first_giant.js"].FileIncomplete {
			t.Fatalf("cancelled file missing from PluginFailures: %+v", failures)
		}
		if _, exists := failures["/repo/second_giant.js"]; exists {
			t.Fatalf("completed sibling falsely marked incomplete: %+v", failures)
		}
	})
}

func TestDispatchConcurrencyUsesEffectiveGOMAXPROCS(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	if got := dispatchConcurrency(); got != 2 {
		t.Fatalf("dispatchConcurrency() under GOMAXPROCS=1 = %d, want 2", got)
	}
	runtime.GOMAXPROCS(2)
	if got := dispatchConcurrency(); got != 3 {
		t.Fatalf("dispatchConcurrency() under GOMAXPROCS=2 = %d, want 3", got)
	}
}

func TestProjectPluginFrameSelectsTSESTreeForTypedJS(t *testing.T) {
	const text = "export const identity = (value) => value;\nexport const Example = class {};\n"
	sourceText := text
	sf := pluginSyntax("/repo/sample.js", sourceText)

	var expectedBuilder estree.Builder
	wantEspree, err := expectedBuilder.Build(t.Context(), sf, estree.Options{SourceType: "module"})
	if err != nil {
		t.Fatalf("build Espree baseline: %v", err)
	}
	expectedBuilder.Reset()
	wantTSESTree, err := expectedBuilder.Build(t.Context(), sf, estree.Options{SourceType: "module", TSESTree: true})
	if err != nil {
		t.Fatalf("build TSESTree baseline: %v", err)
	}
	if reflect.DeepEqual(wantEspree, wantTSESTree) {
		t.Fatal("Espree and TSESTree frames for JS parameter/class fixture must differ")
	}

	cases := []struct {
		name         string
		typeServices *EslintPluginFileTypeServices
		want         []byte
	}{
		{name: "untyped", typeServices: nil, want: wantEspree},
		{name: "syntax-only", typeServices: &EslintPluginFileTypeServices{SyntaxOnly: true}, want: wantEspree},
		{name: "typed", typeServices: &EslintPluginFileTypeServices{SyntaxOnly: false}, want: wantTSESTree},
	}
	var builder estree.Builder
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := EslintPluginFileInput{
				Path:         "/repo/sample.js",
				Text:         &sourceText,
				SourceFile:   sf,
				TypeServices: tc.typeServices,
			}
			got, err := projectPluginFrame(t.Context(), &builder, &input, nil)
			if err != nil {
				t.Fatalf("projectPluginFrame(%s): %v", tc.name, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("projectPluginFrame(%s) frame bytes did not match expected dialect", tc.name)
			}
		})
	}
}

func TestEslintPluginCwdBatching(t *testing.T) {
	text := "const a = 1;\n"
	sfA := pluginSyntax("/ws-a/a.ts", text)
	sfB := pluginSyntax("/ws-b/b.ts", text)
	inputs := []EslintPluginFileInput{
		{Path: "/ws-a/a.ts", ConfigKey: "/ws-a", Cwd: "/ws-a", Text: &text, SourceFile: sfA, Rules: []rule.ConfiguredRule{pluginRule("p/r", nil, rule.SeverityError)}},
		{Path: "/ws-b/b.ts", ConfigKey: "/ws-a", Cwd: "/ws-b", Text: &text, SourceFile: sfB, Rules: []rule.ConfiguredRule{pluginRule("p/r", nil, rule.SeverityError)}},
	}
	var seenCwds []string
	var mu sync.Mutex
	err := DispatchEslintPluginRules(t.Context(), EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		mu.Lock()
		seenCwds = append(seenCwds, req.Cwd)
		mu.Unlock()
		return &EslintPluginLintResult{
			Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}},
		}, nil
	}), inputs, false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {})
	if err != nil {
		t.Fatalf("DispatchEslintPluginRules: %v", err)
	}
	slices.Sort(seenCwds)
	if !slices.Equal(seenCwds, []string{"/ws-a", "/ws-b"}) {
		t.Fatalf("seenCwds = %#v, want [/ws-a /ws-b]", seenCwds)
	}
}

func TestBindPluginTypeServicesProjectsScope(t *testing.T) {
	raw, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"typed.ts":     "export const a = 1;\n",
		"syntax.ts":    "export const b = 2;\n",
		"typed_js.js":  "/** @jsx h */\nexport const v = <div />;\n",
		"syntax_js.js": "export const c = 3;\n",
	}, `{"allowJs":true,"jsx":"react","lib":["es2022"]}`)
	prog := lintprogram.NewFromCompiler(raw)
	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{prog},
		TargetsByProgram: [][]string{{paths["typed.ts"], paths["syntax.ts"], paths["typed_js.js"], paths["syntax_js.js"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{pluginRule("p/r", nil, rule.SeverityError)}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	inputs := BuildEslintPluginFileInputs(plan, func(filePath string) EslintPluginFileConfig {
		return EslintPluginFileConfig{TypeServices: filePath == paths["typed.ts"] || filePath == paths["typed_js.js"]}
	})
	lease, err := bindPluginTypeServices(t.Context(), plan, inputs)
	if err != nil {
		t.Fatalf("bindPluginTypeServices: %v", err)
	}
	defer lease.close()
	byPath := make(map[string]EslintPluginFileInput, len(inputs))
	for _, in := range inputs {
		byPath[in.Path] = in
	}

	typedTS := byPath[paths["typed.ts"]]
	if typedTS.Scope == nil || !typedTS.Scope.TypeScript || typedTS.Scope.JSXPragma != nil || typedTS.Scope.JSXFragment != nil || !slices.Equal(typedTS.Scope.Lib, []string{"es2022"}) {
		t.Fatalf("typed.ts Scope = %+v, want TS scope with lib=[es2022] and no JSX pragma", typedTS.Scope)
	}
	syntaxTS := byPath[paths["syntax.ts"]]
	if syntaxTS.Scope == nil || !syntaxTS.Scope.TypeScript || syntaxTS.Scope.Lib != nil {
		t.Fatalf("syntax.ts Scope = %+v, want TS scope with nil Lib", syntaxTS.Scope)
	}
	typedJS := byPath[paths["typed_js.js"]]
	if typedJS.Scope == nil || !typedJS.Scope.TypeScript || typedJS.Scope.JSXPragma == nil || *typedJS.Scope.JSXPragma != "h" || !slices.Equal(typedJS.Scope.Lib, []string{"es2022"}) {
		t.Fatalf("typed_js.js Scope = %+v, want upgraded TS scope with jsxPragma=h and lib=[es2022]", typedJS.Scope)
	}
	syntaxJS := byPath[paths["syntax_js.js"]]
	if syntaxJS.Scope == nil || syntaxJS.Scope.TypeScript || syntaxJS.Scope.JSXPragma != nil || syntaxJS.Scope.Lib != nil {
		t.Fatalf("syntax_js.js Scope = %+v, want plain JS scope {}", syntaxJS.Scope)
	}

	t.Run("programmatic typed TSX clears syntax-only Fragment fallback and honors NoLib", func(t *testing.T) {
		const root = "/programmatic-jsx"
		tsxPath := tspath.ResolvePath(root, "view.tsx")
		fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			tsxPath: "export const v = <></>;\n",
		})
		rawProgrammatic, err := hostfs.CreateProgramFromOptions(
			true,
			&core.CompilerOptions{Jsx: core.JsxEmitReact, NoLib: core.TSTrue},
			[]string{tsxPath},
			hostfs.CreateCompilerHost(root, fs),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		progProgrammatic := lintprogram.NewFromCompiler(rawProgrammatic)
		planProgrammatic, err := PrepareLintPlan(PrepareLintPlanOptions{
			Programs:         []*lintprogram.Program{progProgrammatic},
			TargetsByProgram: [][]string{{tsxPath}},
			SingleThreaded:   true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{pluginRule("p/r", nil, rule.SeverityError)}
			},
		})
		if err != nil {
			t.Fatalf("PrepareLintPlan: %v", err)
		}
		progInputs := BuildEslintPluginFileInputs(planProgrammatic, func(string) EslintPluginFileConfig {
			return EslintPluginFileConfig{TypeServices: true}
		})
		if len(progInputs) != 1 || progInputs[0].Scope == nil || progInputs[0].Scope.JSXFragment == nil || *progInputs[0].Scope.JSXFragment != "Fragment" {
			t.Fatalf("pre-bind Scope = %+v, want syntax-only Fragment fallback before typed binding", progInputs[0].Scope)
		}
		progLease, err := bindPluginTypeServices(t.Context(), planProgrammatic, progInputs)
		if err != nil {
			t.Fatalf("bindPluginTypeServices: %v", err)
		}
		defer progLease.close()
		got := progInputs[0].Scope
		if got == nil || !got.TypeScript || got.JSXPragma == nil || *got.JSXPragma != "React" || got.JSXFragment != nil || got.Lib == nil || len(got.Lib) != 0 {
			t.Fatalf("post-bind Scope = %+v, want TypeScript=true, JSXPragma=React, JSXFragment=nil, Lib=[]", got)
		}
	})
}

func TestRebuildEslintPluginFix_ValidatesMalformedSourceRangesWithoutPanic(t *testing.T) {
	source := "const x = 1;"
	r := func(a, b int) *[2]int { return &[2]int{a, b} }
	cases := []struct {
		name  string
		src   string
		parts []EslintPluginFixPart
	}{
		{"negative start", source, []EslintPluginFixPart{{SourceRange: r(-5, 5)}}},
		{"end past source", source, []EslintPluginFixPart{{SourceRange: r(6, 999)}}},
		{"both past source", source, []EslintPluginFixPart{{SourceRange: r(999, 1050)}}},
		{"both negative", source, []EslintPluginFixPart{{SourceRange: r(-10, -2)}}},
		{"inverted range", source, []EslintPluginFixPart{{SourceRange: r(8, 2)}}},
		{"empty source out of bounds", "", []EslintPluginFixPart{{Text: "A"}, {SourceRange: r(-1, 5)}, {Text: "B"}}},
		{"mixed valid and malformed parts", source, []EslintPluginFixPart{
			{Text: "let "},
			{SourceRange: r(6, 7)},
			{SourceRange: r(50, 10)},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			customClamp := func(p int) int {
				if p < 0 {
					return 0
				}
				if p > len(tc.src) {
					return len(tc.src)
				}
				return p
			}
			_, err := rebuildEslintPluginFix(EslintPluginFix{Range: [2]int{0, len(tc.src)}, Parts: tc.parts}, tc.src, customClamp)
			if err == nil {
				t.Fatalf("expected error for malformed sourceRange in %s, got nil", tc.name)
			}
		})
	}

	// Valid edge ranges [0, 0], [len, len], and full [0, len] succeed without error.
	clamp := func(p int) int { return min(max(p, 0), len(source)) }
	valid, err := rebuildEslintPluginFix(EslintPluginFix{
		Range: [2]int{0, len(source)},
		Parts: []EslintPluginFixPart{
			{SourceRange: r(0, 0)},
			{SourceRange: r(0, len(source))},
			{SourceRange: r(len(source), len(source))},
		},
	}, source, clamp)
	if err != nil || valid.Text != source {
		t.Fatalf("valid boundary parts = (%q, %v), want (%q, nil)", valid.Text, err, source)
	}

	// End-to-end through dispatch: malformed suggestion sourceRange also returns an error cleanly (no panic).
	text := "ab"
	input := []EslintPluginFileInput{{
		Path: "/malformed-suggestion.ts", ConfigKey: "/cfg", Text: &text,
		Rules: []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)},
	}}
	dispatch := EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: "/malformed-suggestion.ts",
			Diagnostics: []EslintPluginDiagnostic{{
				RuleName: "uc/x",
				Message:  "bad suggestion range",
				StartPos: 0,
				EndPos:   2,
				Suggestions: []EslintPluginSuggestion{{
					Desc: "suggest",
					Fixes: []EslintPluginFix{{
						Range: [2]int{0, 2},
						Parts: []EslintPluginFixPart{{SourceRange: r(2, 1)}, {Text: "Y"}},
					}},
				}},
			}},
		}}}, nil
	})
	if err := testDispatchEslintPluginRules(context.Background(), dispatch, input, true, SuggestionsModeEager, nil, func(rule.RuleDiagnostic) {}); err == nil {
		t.Fatal("expected dispatch error for malformed suggestion sourceRange")
	} else if strings.Contains(err.Error(), "panicked") {
		t.Fatalf("malformed suggestion sourceRange panicked instead of returning validation error: %v", err)
	}

	// Multi-file regression: when a malformed SourceRange occurs mid-window in
	// a multi-window batch, both subsequent files in the same window AND all
	// files in later windows must be marked FileIncomplete: true.
	const totalFiles = pluginWindowFiles + 2
	multiText := "xy"
	multiRules := []rule.ConfiguredRule{pluginRule("uc/x", nil, rule.SeverityError)}
	multiBatch := make([]EslintPluginFileInput, totalFiles)
	for i := range totalFiles {
		multiBatch[i] = EslintPluginFileInput{
			Path:      fmt.Sprintf("/multi/file_%02d.ts", i),
			ConfigKey: "/cfg",
			Text:      &multiText,
			Frame:     []byte{1},
			Rules:     multiRules,
		}
	}
	var (
		failMu       sync.Mutex
		multiFailure pluginFileFailures
	)
	multiDispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		results := make([]EslintPluginFileResult, len(req.Files))
		for i, f := range req.Files {
			fr := EslintPluginFileResult{FilePath: f.Path}
			if f.Path == "/multi/file_01.ts" {
				fr.Diagnostics = []EslintPluginDiagnostic{{
					RuleName: "uc/x",
					Message:  "bad range",
					Fixes:    []EslintPluginFix{{Range: [2]int{0, 2}, Parts: []EslintPluginFixPart{{SourceRange: r(0, 99)}}}},
				}}
			}
			results[i] = fr
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
	multiErr := dispatchOneBatch(
		context.Background(),
		multiDispatch,
		multiBatch,
		make(chan *pluginProjectionBuffers, 1),
		true,
		SuggestionsModeOff,
		nil,
		func(rule.RuleDiagnostic) {},
		nil,
		func(path string, failure PluginFileFailure) {
			failMu.Lock()
			multiFailure.add(path, failure)
			failMu.Unlock()
		},
		nil,
	)
	if multiErr == nil || strings.Contains(multiErr.Error(), "panicked") {
		t.Fatalf("multi-file malformed SourceRange error = %v, want non-panic validation error", multiErr)
	}
	if _, ok := multiFailure["/multi/file_00.ts"]; ok {
		t.Fatalf("completed earlier file /multi/file_00.ts was falsely marked incomplete: %+v", multiFailure)
	}
	for i := 1; i < totalFiles; i++ {
		path := fmt.Sprintf("/multi/file_%02d.ts", i)
		if !multiFailure[path].FileIncomplete {
			t.Fatalf("file %s (window=%d) missing FileIncomplete: %+v", path, i/pluginWindowFiles, multiFailure[path])
		}
	}
}

func TestGroupEslintPluginFiles_PreparedRuleSetCachingAndMutationSafety(t *testing.T) {
	optsA := []any{"optA"}
	optsB := []any{"optB"}
	sf0 := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/a.ts", PathKey: "/repo/a.ts"}, "export const a = 1;", core.ScriptKindTS)
	sf1 := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/b.ts", PathKey: "/repo/b.ts"}, "export const b = 2;", core.ScriptKindTS)
	sf2 := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/c.ts", PathKey: "/repo/c.ts"}, "export const c = 3;", core.ScriptKindTS)

	inputs, weakEnv := func() ([]EslintPluginFileInput, weak.Pointer[rule.RuleEnvironment]) {
		env := &rule.RuleEnvironment{Settings: map[string]any{"marker": true}}
		rulesA := []rule.ConfiguredRule{
			{Name: "p/z", Options: optsA, Severity: rule.SeverityError, IsEslintPluginRule: true, Environment: env},
			{Name: "p/a", Options: optsA, Severity: rule.SeverityWarning, IsEslintPluginRule: true, Environment: env},
		}
		rsA := engine.PrepareRuleSet(rulesA, true)
		plan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{
			{File: sf0, Rules: rsA},
			{File: sf1, Rules: rsA},
			{File: sf2, Rules: rsA},
		}}})
		built := BuildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
			return EslintPluginFileConfig{ConfigKey: "/repo"}
		})
		for i := range built {
			built[i].Cwd = "/repo"
			// Simulate finishPluginInput stripping Environment/Run into per-file slices.
			stripped := make([]rule.ConfiguredRule, len(built[i].Rules))
			for j, r := range built[i].Rules {
				stripped[j] = rule.ConfiguredRule{
					Name:               r.Name,
					Severity:           r.Severity,
					IsEslintPluginRule: true,
					Options:            r.Options,
				}
			}
			built[i].Rules = stripped
		}
		return built, weak.Make(env)
	}()
	// Severity-only mutation still shares the same batch.
	inputs[1].Rules[0].Severity = rule.SeverityWarning
	// Mutating Options invalidates the cached signature and splits into its own group.
	inputs[2].Rules[0].Options = optsB

	groups := groupEslintPluginFiles(inputs)
	if len(groups) != 2 || len(groups[0].files) != 2 || len(groups[1].files) != 1 {
		t.Fatalf("unexpected groups: len=%d sizes=[%d,%d]", len(groups), len(groups[0].files), len(groups[1].files))
	}
	for _, g := range groups {
		wantKey := eslintPluginBatchKey(g.files[0])
		wantID := eslintPluginRuleContextID(wantKey)
		if g.key != wantKey {
			t.Fatalf("group key mismatch: got %q, want %q", g.key, wantKey)
		}
		req := EslintPluginLintRequest{batchKey: g.key}
		wire, _ := req.WithFrameAttachments()
		if req.RuleContextID != "" || wire.RuleContextID != wantID {
			t.Fatalf("WithFrameAttachments ruleContextID = %q, want %q", wire.RuleContextID, wantID)
		}
	}

	// Non-serializable option falls back per-file even with shared ruleSig.
	unserializable := engine.PrepareRuleSet([]rule.ConfiguredRule{pluginRule("p/bad", []any{func() {}}, rule.SeverityError)}, true)
	badPlan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{
		{File: sf0, Rules: unserializable},
		{File: sf1, Rules: unserializable},
	}}})
	badInputs := BuildEslintPluginFileInputs(badPlan, func(string) EslintPluginFileConfig {
		return EslintPluginFileConfig{ConfigKey: "/repo"}
	})
	badGroups := groupEslintPluginFiles(badInputs)
	if len(badGroups) != 2 || badGroups[0].key != "/repo/a.ts" || badGroups[1].key != "/repo/b.ts" {
		t.Fatalf("non-serializable options did not fall back per-file: %+v", badGroups)
	}

	// Confirm preparedPluginRuleSignature retains no RuleEnvironment after releasing plan/rsA.
	for range 5 {
		runtime.GC()
		if weakEnv.Value() == nil {
			break
		}
	}
	if weakEnv.Value() != nil {
		t.Fatal("preparedPluginRuleSignature retained RuleEnvironment after stripping rules")
	}
	runtime.KeepAlive(inputs)
}

func TestQueryEslintPluginTypes_ConcurrentPooledBuilderReuse(t *testing.T) {
	compilerProgram, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export function alpha(x: number) { return x?.toString(); }\n",
		"b.ts": "export const beta = (1, 2, import.meta.url);\n",
	})
	prog := lintprogram.NewFromCompiler(compilerProgram)
	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{prog},
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{pluginRule("p/r", nil, rule.SeverityError)}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	inputs := BuildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
		return EslintPluginFileConfig{TypeServices: true}
	})
	lease, err := bindPluginTypeServices(t.Context(), plan, inputs)
	if err != nil {
		t.Fatalf("bindPluginTypeServices: %v", err)
	}
	defer lease.close()

	baseline := make([]*EslintPluginTypeProjection, len(inputs))
	for i, in := range inputs {
		sfName := in.TypeServices.Binding.SourceFileName
		res, err := QueryEslintPluginTypes(t.Context(), EslintPluginTypeRequest{
			Session:    in.TypeServices.Session,
			Generation: in.TypeServices.Binding.Generation,
			Projection: &sfName,
		})
		if err != nil {
			t.Fatalf("baseline QueryEslintPluginTypes(%s): %v", sfName, err)
		}
		baseline[i] = res.Projection
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 16 {
				idx := (worker + iter) % len(inputs)
				in := inputs[idx]
				sfName := in.TypeServices.Binding.SourceFileName
				res, err := QueryEslintPluginTypes(t.Context(), EslintPluginTypeRequest{
					Session:    in.TypeServices.Session,
					Generation: in.TypeServices.Binding.Generation,
					Projection: &sfName,
				})
				if err != nil {
					t.Errorf("concurrent QueryEslintPluginTypes(%s): %v", sfName, err)
					return
				}
				if !reflect.DeepEqual(res.Projection.OriginTables, baseline[idx].OriginTables) {
					t.Errorf("pooled builder produced divergent OriginTables for %s", sfName)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestEslintPluginDetachedSignatureCacheAndLazyRuleContextID(t *testing.T) {
	t.Run("single-file detached inline dispatch skips signature cache and digest", func(t *testing.T) {
		src := "export const x = 1;"
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/a.ts", PathKey: "/repo/a.ts"}, src, core.ScriptKindTS)
		rs := engine.PrepareRuleSet([]rule.ConfiguredRule{pluginRule("example/rule", []any{"always"}, rule.SeverityError)}, true)
		plan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{{File: sf, Rules: rs}}}})

		// Single-file BuildEslintPluginFileInputs never allocates an unshared ruleSig.
		files := BuildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
			return EslintPluginFileConfig{ConfigKey: "/repo"}
		})
		if len(files) != 1 || files[0].ruleSig != nil {
			t.Fatalf("single-file BuildEslintPluginFileInputs unexpectedly built ruleSig: %+v", files[0].ruleSig)
		}
		files[0].Text = &src
		files[0].Cwd = "/repo"
		if err := finishPluginInput(t.Context(), new(estree.Builder), &files[0], true); err != nil {
			t.Fatal(err)
		}
		if files[0].FrameError != "" || files[0].Frame == nil || files[0].ruleSig != nil {
			t.Fatalf("unexpected detached input state: err=%q frame=%v ruleSig=%v", files[0].FrameError, files[0].Frame != nil, files[0].ruleSig)
		}

		var calls int
		dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			calls++
			if req.ruleContextID != nil {
				t.Errorf("single-file inline request allocated lazy ruleContextID")
			}
			if req.RuleContextID != "" {
				t.Errorf("inline request unexpectedly populated RuleContextID = %q", req.RuleContextID)
			}
			data, err := json.Marshal(req)
			if err != nil {
				return nil, err
			}
			if bytes.Contains(data, []byte("ruleContextId")) {
				t.Errorf("serialized inline request unexpectedly contained ruleContextId: %s", data)
			}
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
		})
		if err := DispatchEslintPluginRules(t.Context(), dispatch, files, true, SuggestionsModeEager, nil, func(rule.RuleDiagnostic) {}); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("dispatch calls = %d, want 1", calls)
		}
	})

	t.Run("multi-file detached inputs skip signature cache and inline dispatch avoids hashing", func(t *testing.T) {
		srcA := "export const a = 1;"
		srcB := "export const b = 2;"
		sfA := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/a.ts", PathKey: "/repo/a.ts"}, srcA, core.ScriptKindTS)
		sfB := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/b.ts", PathKey: "/repo/b.ts"}, srcB, core.ScriptKindTS)
		rs := engine.PrepareRuleSet([]rule.ConfiguredRule{pluginRule("example/rule", []any{"always"}, rule.SeverityError)}, true)
		plan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{
			{File: sfA, Rules: rs},
			{File: sfB, Rules: rs},
		}}})

		// Detached preparation never builds ruleSig even across multiple files sharing a rule set.
		detachedInputs := buildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
			return EslintPluginFileConfig{ConfigKey: "/repo"}
		}, false)
		for i, in := range detachedInputs {
			if in.ruleSig != nil {
				t.Fatalf("detached input %d unexpectedly allocated ruleSig", i)
			}
		}

		// Joined preparation still shares one ruleSig across the 2 files.
		joinedInputs := buildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
			return EslintPluginFileConfig{ConfigKey: "/repo"}
		}, true)
		if joinedInputs[0].ruleSig == nil || joinedInputs[0].ruleSig != joinedInputs[1].ruleSig {
			t.Fatalf("joined multi-file inputs did not share ruleSig: %p vs %p", joinedInputs[0].ruleSig, joinedInputs[1].ruleSig)
		}

		// Materializing a detached plugin task also avoids computing the digest during inline dispatch.
		gen := Generation{
			Native: NativeGeneration{Cwd: "/repo", SingleThreaded: true},
			Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
			Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{ConfigKey: "/repo"} }},
		}
		task, err := materializePluginTask(t.Context(), plan, gen, SourceSnapshot{}, ObservationPolicy{}, true, false, make(pluginSourceReadSlots, 1))
		if err != nil {
			t.Fatal(err)
		}
		defer task.closeTypes()

		var captured []EslintPluginLintRequest
		var mu sync.Mutex
		outcome := task.run(t.Context(), EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			mu.Lock()
			captured = append(captured, req)
			mu.Unlock()
			res := &EslintPluginLintResult{Results: make([]EslintPluginFileResult, len(req.Files))}
			for i, f := range req.Files {
				res.Results[i] = EslintPluginFileResult{FilePath: f.Path}
			}
			return res, nil
		}))
		if outcome.DispatchError != nil {
			t.Fatal(outcome.DispatchError)
		}
		if len(captured) != 1 {
			t.Fatalf("captured requests = %d, want 1", len(captured))
		}
		if captured[0].RuleContextID != "" {
			t.Fatalf("inline dispatch populated RuleContextID = %q", captured[0].RuleContextID)
		}
		if captured[0].ruleContextID != nil && captured[0].ruleContextID.value != "" {
			t.Fatalf("inline dispatch eagerly computed digest = %q", captured[0].ruleContextID.value)
		}
	})

	t.Run("multi-window native attachment dispatch computes digest lazily and shares it across windows", func(t *testing.T) {
		const totalFiles = pluginWindowFiles + 2
		src := "export const v = 1;"
		rules := []rule.ConfiguredRule{pluginRule("example/rule", []any{"opt"}, rule.SeverityError)}
		files := make([]EslintPluginFileInput, totalFiles)
		for i := range totalFiles {
			files[i] = EslintPluginFileInput{
				Path:      fmt.Sprintf("/repo/file_%02d.ts", i),
				ConfigKey: "/repo",
				Cwd:       "/repo",
				Text:      &src,
				Frame:     []byte{1, 2, 3},
				Rules:     rules,
			}
		}
		wantKey := eslintPluginBatchKey(files[0])
		wantID := eslintPluginRuleContextID(wantKey)

		// First dispatch inline (no WithFrameAttachments): shared lazy cell must stay uncomputed.
		var (
			mu   sync.Mutex
			reqs []EslintPluginLintRequest
		)
		inlineDispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			res := &EslintPluginLintResult{Results: make([]EslintPluginFileResult, len(req.Files))}
			for i, f := range req.Files {
				res.Results[i] = EslintPluginFileResult{FilePath: f.Path}
			}
			return res, nil
		})
		if err := DispatchEslintPluginRules(t.Context(), inlineDispatch, files, false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}); err != nil {
			t.Fatal(err)
		}
		if len(reqs) < 2 {
			t.Fatalf("expected multi-window dispatch, got %d requests", len(reqs))
		}
		shared := reqs[0].ruleContextID
		if shared == nil {
			t.Fatal("expected multi-window group to attach shared lazyRuleContextID")
		}
		for i, r := range reqs {
			if r.ruleContextID != shared {
				t.Fatalf("window %d did not share lazyRuleContextID pointer", i)
			}
			if r.RuleContextID != "" {
				t.Fatalf("window %d eagerly populated RuleContextID = %q", i, r.RuleContextID)
			}
		}
		if shared.value != "" {
			t.Fatalf("shared lazyRuleContextID was eagerly computed before WithFrameAttachments: %q", shared.value)
		}

		// Calling WithFrameAttachments on window 0 computes the digest once and
		// shares it with window 1 (even if batchKey on a copy differs, proving
		// window 1 reads the cached value instead of recomputing the digest).
		wire0, frames0 := reqs[0].WithFrameAttachments()
		if wire0.RuleContextID != wantID || len(frames0) == 0 {
			t.Fatalf("window 0 WithFrameAttachments = (%q, %d frames), want %q", wire0.RuleContextID, len(frames0), wantID)
		}
		if shared.value != wantID {
			t.Fatalf("shared lazyRuleContextID.value = %q, want %q", shared.value, wantID)
		}
		copy1 := reqs[1]
		copy1.batchKey = "mutated-key-must-not-be-rehashed"
		wire1, _ := copy1.WithFrameAttachments()
		if wire1.RuleContextID != wantID {
			t.Fatalf("window 1 did not reuse cached shared digest: got %q, want %q", wire1.RuleContextID, wantID)
		}

		// Also exercise concurrent WithFrameAttachments under -race.
		nativeDispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			wire, _ := req.WithFrameAttachments()
			if wire.RuleContextID != wantID {
				return nil, fmt.Errorf("RuleContextID = %q, want %q", wire.RuleContextID, wantID)
			}
			res := &EslintPluginLintResult{Results: make([]EslintPluginFileResult, len(wire.Files))}
			for i, f := range wire.Files {
				res.Results[i] = EslintPluginFileResult{FilePath: f.Path}
			}
			return res, nil
		})
		if err := DispatchEslintPluginRules(t.Context(), nativeDispatch, files, false, SuggestionsModeOff, nil, func(rule.RuleDiagnostic) {}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMaterializePluginTask_SharedEstreeBuilderPool(t *testing.T) {
	srcA := "export function alpha(x: number) { return x + 1; }\n"
	srcB := "export const beta = [1, 2, 3].map((v) => v * 2);\n"
	sfA := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/a.ts", PathKey: "/repo/a.ts"}, srcA, core.ScriptKindTS)
	sfB := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/repo/b.ts", PathKey: "/repo/b.ts"}, srcB, core.ScriptKindTS)
	rs := engine.PrepareRuleSet([]rule.ConfiguredRule{pluginRule("example/rule", nil, rule.SeverityError)}, true)
	plan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{
		{File: sfA, Rules: rs},
		{File: sfB, Rules: rs},
	}}})
	gen := Generation{
		Native: NativeGeneration{Cwd: "/repo", SingleThreaded: true},
		Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
		Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{ConfigKey: "/repo"} }},
	}

	// Build reference frames with a fresh Builder to verify byte-identical output.
	var freshBuilder estree.Builder
	wantA, err := freshBuilder.Build(t.Context(), sfA, estree.Options{SourceType: "module"})
	if err != nil {
		t.Fatal(err)
	}
	wantB, err := freshBuilder.Build(t.Context(), sfB, estree.Options{SourceType: "module"})
	if err != nil {
		t.Fatal(err)
	}

	// Joined materialization (detached=false) must not project frames or touch estreeBuilderPool.
	joinedTask, err := materializePluginTask(t.Context(), plan, gen, SourceSnapshot{}, ObservationPolicy{}, false, false, make(pluginSourceReadSlots, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer joinedTask.closeTypes()
	for i, in := range joinedTask.inputs {
		if in.Frame != nil || in.SourceFile == nil {
			t.Fatalf("joined input %d unexpected state: frame=%v sourceFile=%v", i, in.Frame != nil, in.SourceFile != nil)
		}
	}

	// Concurrent detached materializations share estreeBuilderPool safely and match fresh builds.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				task, matErr := materializePluginTask(t.Context(), plan, gen, SourceSnapshot{}, ObservationPolicy{}, true, false, make(pluginSourceReadSlots, 1))
				if matErr != nil {
					t.Errorf("materializePluginTask(detached=true): %v", matErr)
					return
				}
				task.closeTypes()
				if len(task.inputs) != 2 || task.inputs[0].FrameError != "" || task.inputs[1].FrameError != "" {
					t.Errorf("unexpected detached task inputs: %+v", task.inputs)
					return
				}
				if !bytes.Equal(task.inputs[0].Frame, wantA) || !bytes.Equal(task.inputs[1].Frame, wantB) {
					t.Errorf("pooled detached frames diverged from fresh Builder output")
					return
				}
			}
		})
	}
	wg.Wait()
}

type nonComparableContext struct {
	context.Context
	tags []string
}

func TestPluginTypeSessionLinkedContextCachingAndCancellation(t *testing.T) {
	compilerProgram, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export const x: number = 1;\n",
	})
	prog := lintprogram.NewFromCompiler(compilerProgram)
	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{prog},
		TargetsByProgram: [][]string{{paths["a.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{pluginRule("p/r", nil, rule.SeverityError)}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	inputs := BuildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
		return EslintPluginFileConfig{TypeServices: true}
	})
	lease, err := bindPluginTypeServices(t.Context(), plan, inputs)
	if err != nil {
		t.Fatalf("bindPluginTypeServices: %v", err)
	}
	defer lease.close()

	ts := inputs[0].TypeServices
	voidReq := EslintPluginTypeRequest{
		Session:    ts.Session,
		Generation: ts.Binding.Generation,
		Queries: []typeservice.Query{{
			Scope:   ts.Binding.Scope,
			Request: &typeservice.CheckerRequest{Op: "void"},
		}},
	}
	var binPayload []byte
	binPayload = binary.LittleEndian.AppendUint16(binPayload, uint16(len(ts.Session)))
	binPayload = append(binPayload, ts.Session...)
	binPayload = binary.LittleEndian.AppendUint32(binPayload, ts.Binding.Generation)
	binPayload = append(binPayload, 0, 15) // flags=0, op=void

	// Non-comparable context and struct wrappers around one (e.g. WithoutCancel)
	// must never be cached or panic even when called repeatedly on an empty slot.
	ncCtx := nonComparableContext{Context: context.Background(), tags: []string{"test"}}
	if _, err := QueryEslintPluginTypes(ncCtx, voidReq); err != nil {
		t.Fatalf("non-comparable QueryEslintPluginTypes: %v", err)
	}
	wrappedNC := context.WithoutCancel(ncCtx)
	if _, err := QueryEslintPluginTypes(wrappedNC, voidReq); err != nil {
		t.Fatalf("wrapped non-comparable QueryEslintPluginTypes (1): %v", err)
	}
	if _, err := QueryEslintPluginTypes(wrappedNC, voidReq); err != nil {
		t.Fatalf("wrapped non-comparable QueryEslintPluginTypes (2): %v", err)
	}

	// 1. Long-lived query & batch contexts cache independently and propagate parent cancellation.
	queryParent, cancelQuery := context.WithCancelCause(context.Background())
	batchParent, cancelBatch := context.WithCancel(context.Background())
	defer cancelQuery(nil)
	defer cancelBatch()

	if _, err := QueryEslintPluginTypes(queryParent, voidReq); err != nil {
		t.Fatalf("first QueryEslintPluginTypes: %v", err)
	}
	if _, err := QueryEslintPluginTypes(queryParent, voidReq); err != nil {
		t.Fatalf("cached QueryEslintPluginTypes: %v", err)
	}
	// Calling non-comparable / wrapped contexts after a pointer context is cached must also never panic.
	if _, err := QueryEslintPluginTypes(ncCtx, voidReq); err != nil {
		t.Fatalf("non-comparable QueryEslintPluginTypes after cache: %v", err)
	}
	if _, err := QueryEslintPluginTypes(wrappedNC, voidReq); err != nil {
		t.Fatalf("wrapped non-comparable QueryEslintPluginTypes after cache: %v", err)
	}

	// Distinct batch request > 16 items exercises heap fallback + cached linkedBatch.
	batchReqs := make([]EslintPluginSyncRequest, 20)
	for i := range batchReqs {
		batchReqs[i] = EslintPluginSyncRequest{Slot: i % 16, ReqSeq: uint32(i + 1), WorkerEpoch: 1, Payload: binPayload}
	}
	okCount := 0
	QueryEslintPluginTypesBatch(batchParent, batchReqs, func(_ int, _ uint32, status uint32, body []byte) {
		if status != EslintPluginSyncStatusOK || len(body) == 0 {
			t.Errorf("unexpected batch reply: status=%d len=%d", status, len(body))
			return
		}
		okCount++
	})
	if okCount != len(batchReqs) {
		t.Fatalf("okCount = %d, want %d", okCount, len(batchReqs))
	}

	// Verify both slots populated on the session entry.
	pluginTypeSessions.RLock()
	entry := pluginTypeSessions.byID[ts.Session]
	pluginTypeSessions.RUnlock()
	if entry == nil || entry.linkedQuery.Load() == nil || entry.linkedBatch.Load() == nil {
		t.Fatalf("expected both linkedQuery and linkedBatch cached on session")
	}

	// Parent cancellation propagates exact custom cause.
	customCause := errors.New("parent rpc aborted")
	cancelQuery(customCause)
	if _, err := QueryEslintPluginTypes(queryParent, voidReq); !errors.Is(err, customCause) {
		t.Fatalf("cancelled queryParent error = %v, want %v", err, customCause)
	}
	cancelBatch()
	var cancelStatus uint32
	QueryEslintPluginTypesBatch(batchParent, batchReqs[:1], func(_ int, _ uint32, status uint32, _ []byte) {
		cancelStatus = status
	})
	if cancelStatus != EslintPluginSyncStatusCancelled {
		t.Fatalf("cancelled batchParent status = %d, want %d", cancelStatus, EslintPluginSyncStatusCancelled)
	}

	// Distinct live context still works after cached parent was cancelled.
	if _, err := QueryEslintPluginTypes(context.Background(), voidReq); err != nil {
		t.Fatalf("fresh context after cached parent cancel: %v", err)
	}

	// Closing lease cancels entry and releases both cached linked contexts.
	lease.close()
	if entry.linkedQuery.Load() != nil || entry.linkedBatch.Load() != nil {
		t.Fatalf("expected linked contexts released on lease.close()")
	}
	if _, err := QueryEslintPluginTypes(context.Background(), voidReq); !errors.Is(err, ErrPluginTypeSessionClosed) {
		t.Fatalf("closed query error = %v, want ErrPluginTypeSessionClosed", err)
	}
}

func TestDispatchEslintPlugin_GlobalCrossGroupLPTPreservesOutputOrder(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	smallText := "const x = 1;\n"
	giantText := strings.Repeat("export const giant = 1;\n", 10000) // ~240 KiB
	var inputs []EslintPluginFileInput
	for i := range 2 {
		p := fmt.Sprintf("/repo/group0_%02d.ts", i)
		inputs = append(inputs, EslintPluginFileInput{
			Path:       p,
			ConfigKey:  "/repo",
			Text:       &smallText,
			SourceFile: pluginSyntax(p, smallText),
			Rules:      []rule.ConfiguredRule{pluginRule("plugin/group0", nil, rule.SeverityError)},
		})
	}
	for i := range 2 {
		p := fmt.Sprintf("/repo/group1_%02d.ts", i)
		inputs = append(inputs, EslintPluginFileInput{
			Path:       p,
			ConfigKey:  "/repo",
			Text:       &smallText,
			SourceFile: pluginSyntax(p, smallText),
			Rules:      []rule.ConfiguredRule{pluginRule("plugin/group1", nil, rule.SeverityError)},
		})
	}
	giantPath := "/repo/group2_giant.ts"
	inputs = append(inputs, EslintPluginFileInput{
		Path:       giantPath,
		ConfigKey:  "/repo",
		Text:       &giantText,
		SourceFile: pluginSyntax(giantPath, giantText),
		Rules:      []rule.ConfiguredRule{pluginRule("plugin/group2", nil, rule.SeverityError)},
	})

	// With slots=2 and 3 groups (group0 small, group1 small, group2 giant),
	// global cross-group LPT dispatches group2_giant before waiting for slots
	// to free up, so group2_giant must always be in the first wave of 2 batches.
	var mu sync.Mutex
	var firstWave []string
	waveReady := make(chan struct{})
	dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		var waitWave bool
		mu.Lock()
		if len(firstWave) < 2 && len(req.Files) > 0 {
			firstWave = append(firstWave, req.Files[0].Path)
			waitWave = true
			if len(firstWave) == 2 {
				close(waveReady)
			}
		}
		mu.Unlock()
		if waitWave {
			<-waveReady
		}
		var ruleName string
		for name := range req.Rules {
			ruleName = name
			break
		}
		results := make([]EslintPluginFileResult, len(req.Files))
		for i, f := range req.Files {
			results[i] = EslintPluginFileResult{
				FilePath: f.Path,
				Diagnostics: []EslintPluginDiagnostic{{
					RuleName: ruleName,
					Message:  f.Path,
					StartPos: 0,
					EndPos:   5,
				}},
			}
		}
		return &EslintPluginLintResult{Results: results}, nil
	})

	var gotPaths []string
	resources := &pluginDispatchResources{
		slots:    make(chan struct{}, 2),
		builders: make(chan *pluginProjectionBuffers, 2),
	}
	_, err := resources.dispatch(
		t.Context(),
		dispatch,
		inputs,
		false,
		SuggestionsModeOff,
		nil,
		true,
		func(d rule.RuleDiagnostic) { gotPaths = append(gotPaths, d.FilePath) },
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if !slices.Contains(firstWave, giantPath) {
		t.Fatalf("first wave dispatched %v, want giant group2 file %q in first wave", firstWave, giantPath)
	}
	wantPaths := []string{
		"/repo/group0_00.ts",
		"/repo/group0_01.ts",
		"/repo/group1_00.ts",
		"/repo/group1_01.ts",
		giantPath,
	}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("diagnostic output order = %v, want %v", gotPaths, wantPaths)
	}
}

func TestDetachPluginInputMemoizesSharedRuleOptions(t *testing.T) {
	sfA := pluginSyntax("/repo/a.ts", "export const a = 1;\n")
	sfB := pluginSyntax("/repo/b.ts", "export const b = 2;\n")
	origOpts := []any{map[string]any{"nested": []any{"x", "y"}}}
	rs := engine.PrepareRuleSet([]rule.ConfiguredRule{pluginRule("p/r", origOpts, rule.SeverityError)}, true)
	plan := engine.NewLintPlan([]engine.ProgramPlan{{Files: []engine.FilePlan{
		{File: sfA, Rules: rs},
		{File: sfB, Rules: rs},
	}}})
	gen := Generation{
		Native: NativeGeneration{Cwd: "/repo", SingleThreaded: true},
		Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
		Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{ConfigKey: "/repo"} }},
	}
	task, err := materializePluginTask(t.Context(), plan, gen, SourceSnapshot{}, ObservationPolicy{}, true, false, make(pluginSourceReadSlots, 1))
	if err != nil {
		t.Fatalf("materializePluginTask: %v", err)
	}
	defer task.closeTypes()
	if len(task.inputs) != 2 || len(task.inputs[0].Rules) != 1 || len(task.inputs[1].Rules) != 1 {
		t.Fatalf("unexpected detached inputs: %+v", task.inputs)
	}
	// Both files sharing the PreparedRuleSet should share the single memoized detached slice.
	if &task.inputs[0].Rules[0] != &task.inputs[1].Rules[0] {
		t.Fatal("expected files sharing PreparedRuleSet to reuse one memoized detached rule slice")
	}
	// Mutating original options must not affect the detached cloned options.
	origOpts[0].(map[string]any)["nested"] = "mutated"
	gotNested := task.inputs[0].Rules[0].Options[0].(map[string]any)["nested"]
	if _, ok := gotNested.([]any); !ok {
		t.Fatalf("detached rule options shared mutable state with original options: %#v", gotNested)
	}
}

func decodeBinaryOriginsForTest(t *testing.T, raw []byte) (estree.OriginTables, bool) {
	t.Helper()
	if len(raw) < binaryOriginsHeaderWords*4 || len(raw)%4 != 0 {
		t.Fatalf("invalid binary origins byte length %d", len(raw))
	}
	word := func(idx int) uint32 {
		return binary.LittleEndian.Uint32(raw[idx*4:])
	}
	if magic := word(0); magic != binaryOriginsMagic {
		t.Fatalf("magic = 0x%x, want 0x%x", magic, binaryOriginsMagic)
	}
	flags := word(1)
	dense := (flags & binaryOriginsFlagDenseRev) != 0
	originsLen := int(word(2))
	reverseCount := int(word(3))
	firstTokensCount := int(word(4))
	aliasesCount := int(word(5))
	seqGroups := int(word(6))
	chainCount := int(word(7))

	pos := binaryOriginsHeaderWords
	var out estree.OriginTables
	if originsLen > 0 {
		out.Origins = make([]uint32, originsLen)
		for i := range originsLen {
			out.Origins[i] = word(pos)
			pos++
		}
	}
	out.Reverse = make(map[uint32]uint32)
	if dense {
		for k := range reverseCount {
			if v := word(pos); v != 0 {
				out.Reverse[uint32(k)] = v
			}
			pos++
		}
	} else {
		for range reverseCount {
			k, v := word(pos), word(pos+1)
			out.Reverse[k] = v
			pos += 2
		}
	}
	if firstTokensCount > 0 {
		out.FirstTokens = make(map[uint32]uint32, firstTokensCount)
		for range firstTokensCount {
			out.FirstTokens[word(pos)] = word(pos + 1)
			pos += 2
		}
	}
	if aliasesCount > 0 {
		out.Aliases = make([]estree.SequenceAlias, aliasesCount)
		for i := range aliasesCount {
			out.Aliases[i] = estree.SequenceAlias{
				Index:    word(pos),
				Sequence: word(pos + 1),
				Count:    word(pos + 2),
				Start:    word(pos + 3),
				End:      word(pos + 4),
			}
			pos += 5
		}
	}
	if seqGroups > 0 {
		out.SequenceMembers = make(map[uint32][]uint32, seqGroups)
		for range seqGroups {
			seqID := word(pos)
			memberCount := int(word(pos + 1))
			pos += 2
			members := make([]uint32, memberCount)
			for j := range memberCount {
				members[j] = word(pos)
				pos++
			}
			out.SequenceMembers[seqID] = members
		}
	}
	if chainCount > 0 {
		out.ChainAliases = make([]estree.ChainAlias, chainCount)
		for i := range chainCount {
			out.ChainAliases[i] = estree.ChainAlias{
				Index:      word(pos),
				Origin:     word(pos + 1),
				Expression: word(pos + 2),
				Start:      word(pos + 3),
				End:        word(pos + 4),
			}
			pos += 5
		}
	}
	if pos*4 != len(raw) {
		t.Fatalf("consumed %d bytes, total %d", pos*4, len(raw))
	}
	return out, dense
}

func TestOriginTablesBinaryEncoding(t *testing.T) {
	t.Run("dense reverse and all sections round-trip", func(t *testing.T) {
		meta := EslintPluginTypeProjectionMeta{
			OriginTables: estree.OriginTables{
				Origins:     []uint32{0, 1, 5, 9, 12},
				FirstTokens: map[uint32]uint32{2: 5, 4: 12},
				Reverse:     map[uint32]uint32{1: 1, 5: 2, 9: 3, 12: 4},
				Aliases: []estree.SequenceAlias{
					{Index: 20, Sequence: 3, Count: 2, Start: 10, End: 25},
				},
				SequenceMembers: map[uint32][]uint32{
					3: {100, 101, 102},
				},
				ChainAliases: []estree.ChainAlias{
					{Index: 30, Origin: 31, Expression: 4, Start: 5, End: 18},
				},
			},
		}
		encoded := meta.EncodeBinaryOrigins()
		got, dense := decodeBinaryOriginsForTest(t, encoded)
		if !dense {
			t.Fatal("expected dense reverse encoding for compact node indices")
		}
		if !reflect.DeepEqual(got, meta.OriginTables) {
			t.Fatalf("decoded = %#v, want %#v", got, meta.OriginTables)
		}

		// Public JSON EslintPluginTypeProjection remains intact for LSP.
		projJSON, err := json.Marshal(EslintPluginTypeProjection{
			EslintPluginTypeProjectionMeta: meta,
			Tree:                           []byte{1, 2},
		})
		if err != nil {
			t.Fatalf("marshal LSP projection: %v", err)
		}
		var roundTrip EslintPluginTypeProjection
		if err := json.Unmarshal(projJSON, &roundTrip); err != nil {
			t.Fatalf("unmarshal LSP projection: %v", err)
		}
		if !reflect.DeepEqual(roundTrip.OriginTables, meta.OriginTables) {
			t.Fatalf("JSON projection round-trip mismatch: %#v", roundTrip.OriginTables)
		}
	})

	t.Run("sparse reverse falls back to pair encoding without huge allocation", func(t *testing.T) {
		meta := EslintPluginTypeProjectionMeta{
			OriginTables: estree.OriginTables{
				Origins: []uint32{0, 10},
				Reverse: map[uint32]uint32{9_000_000: 1},
			},
		}
		encoded := meta.EncodeBinaryOrigins()
		got, dense := decodeBinaryOriginsForTest(t, encoded)
		if dense {
			t.Fatal("expected pair encoding for sparse reverse keys")
		}
		if len(encoded) != (binaryOriginsHeaderWords+2+2)*4 {
			t.Fatalf("unexpected sparse encoded byte size: %d", len(encoded))
		}
		if !reflect.DeepEqual(got, meta.OriginTables) {
			t.Fatalf("decoded = %#v, want %#v", got, meta.OriginTables)
		}
	})

	t.Run("reverse entry with zero value uses pair encoding", func(t *testing.T) {
		meta := EslintPluginTypeProjectionMeta{
			OriginTables: estree.OriginTables{
				Origins: []uint32{0, 1},
				Reverse: map[uint32]uint32{1: 0, 2: 1},
			},
		}
		encoded := meta.EncodeBinaryOrigins()
		got, dense := decodeBinaryOriginsForTest(t, encoded)
		if dense {
			t.Fatal("expected pair encoding when reverse contains zero value")
		}
		if !reflect.DeepEqual(got, meta.OriginTables) {
			t.Fatalf("decoded = %#v, want %#v", got, meta.OriginTables)
		}
	})

	t.Run("empty origin tables encode cleanly", func(t *testing.T) {
		var meta EslintPluginTypeProjectionMeta
		encoded := meta.EncodeBinaryOrigins()
		if len(encoded) != binaryOriginsHeaderWords*4 {
			t.Fatalf("empty encoded len = %d, want %d", len(encoded), binaryOriginsHeaderWords*4)
		}
		got, dense := decodeBinaryOriginsForTest(t, encoded)
		if !dense || len(got.Origins) != 0 || len(got.Reverse) != 0 {
			t.Fatalf("unexpected empty decode: dense=%v %#v", dense, got)
		}
	})
}

func TestEslintPluginWire_DeduplicatesSharedMaps(t *testing.T) {
	compilerProgram, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"a.ts":  "export const a = 1;",
		"b.ts":  "export const b = 2;",
		"c.cjs": "exports.c = 3;",
	}, `{"allowJs":true}`)
	program := lintprogram.NewFromCompiler(compilerProgram)
	rules := []rule.ConfiguredRule{pluginRule("external/rule", nil, rule.SeverityError)}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{program},
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"], paths["c.cjs"]}},
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return rules },
	})
	sharedLang := map[string]any{"globals": map[string]any{"window": "readonly", "console": "readonly"}}
	sharedSettings := map[string]any{"react": map[string]any{"version": "19"}}
	uniqueSettings := map[string]any{"react": map[string]any{"version": "18"}}

	inputs := BuildEslintPluginFileInputs(plan, func(p string) EslintPluginFileConfig {
		settings := sharedSettings
		if p == paths["c.cjs"] {
			settings = uniqueSettings
		}
		return EslintPluginFileConfig{
			ConfigKey:       "/repo",
			LanguageOptions: sharedLang,
			Settings:        settings,
		}
	})
	if len(inputs) != 3 {
		t.Fatalf("inputs len = %d, want 3", len(inputs))
	}
	// a.ts and b.ts share the memoized effective LanguageOptions map pointer; c.cjs gets commonjs.
	if reflect.ValueOf(inputs[0].LanguageOptions).Pointer() != reflect.ValueOf(inputs[1].LanguageOptions).Pointer() {
		t.Fatal("expected a.ts and b.ts to share memoized effective LanguageOptions map")
	}
	if inputs[2].LanguageOptions["sourceType"] != "commonjs" {
		t.Fatalf("c.cjs sourceType = %v, want commonjs", inputs[2].LanguageOptions["sourceType"])
	}

	for i := range inputs {
		inputs[i].Frame = []byte{byte(i + 1)}
	}
	req := buildEslintPluginRequest(inputs, false, SuggestionsModeOff, false)
	// Public/LSP request before WithFrameAttachments keeps inline fields and omits tables.
	if len(req.LanguageOptionsTable) != 0 || len(req.SettingsTable) != 0 {
		t.Fatal("inline request unexpectedly contained deduplication tables")
	}
	for i, f := range req.Files {
		if f.LanguageOptions == nil || f.LanguageOptionsIndex != nil || f.Settings == nil || f.SettingsIndex != nil {
			t.Fatalf("inline file %d unexpectedly used table indices: %+v", i, f)
		}
	}

	// Legacy reversePluginLint-only WithFrameAttachments keeps inline fields and omits tables.
	legacyWire, legacyFrames := req.WithFrameAttachments()
	if len(legacyFrames) != 3 {
		t.Fatalf("legacy frames = %d, want 3", len(legacyFrames))
	}
	if len(legacyWire.LanguageOptionsTable) != 0 || len(legacyWire.SettingsTable) != 0 {
		t.Fatal("legacy WithFrameAttachments unexpectedly emitted deduplication tables")
	}
	for i, f := range legacyWire.Files {
		if f.LanguageOptions == nil || f.LanguageOptionsIndex != nil || f.Settings == nil || f.SettingsIndex != nil {
			t.Fatalf("legacy WithFrameAttachments file %d unexpectedly used table indices: %+v", i, f)
		}
	}

	// Compact attachment path deduplicates shared maps + emits stable IDs, concurrently safe.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wire, frames := req.WithCompactFrameAttachments()
			if len(frames) != 3 {
				t.Errorf("frames = %d, want 3", len(frames))
				return
			}
			if len(wire.LanguageOptionsTable) != 1 || len(wire.LanguageOptionsIDs) != 1 || wire.LanguageOptionsIDs[0] == "" {
				t.Errorf("LanguageOptionsTable=%d IDs=%v, want 1 entry with ID", len(wire.LanguageOptionsTable), wire.LanguageOptionsIDs)
			}
			if len(wire.SettingsTable) != 1 || len(wire.SettingsIDs) != 1 || wire.SettingsIDs[0] == "" {
				t.Errorf("SettingsTable=%d IDs=%v, want 1 entry with ID", len(wire.SettingsTable), wire.SettingsIDs)
			}
			// Files 0 and 1 reference table index 0; file 2 keeps unique commonjs lang + unique settings inline.
			for _, idx := range []int{0, 1} {
				f := wire.Files[idx]
				if f.LanguageOptions != nil || f.LanguageOptionsIndex == nil || *f.LanguageOptionsIndex != 0 {
					t.Errorf("file %d languageOptions not indexed: %+v", idx, f)
				}
				if f.Settings != nil || f.SettingsIndex == nil || *f.SettingsIndex != 0 {
					t.Errorf("file %d settings not indexed: %+v", idx, f)
				}
			}
			f2 := wire.Files[2]
			if f2.LanguageOptions == nil || f2.LanguageOptionsIndex != nil {
				t.Errorf("unique file 2 languageOptions unexpectedly indexed: %+v", f2)
			}
			if f2.Settings == nil || f2.SettingsIndex != nil {
				t.Errorf("unique file 2 settings unexpectedly indexed: %+v", f2)
			}
		}()
	}
	wg.Wait()
}

func TestDispatchEslintPlugin_GiantBatchConcurrencyThrottle(t *testing.T) {
	giantBody := strings.Repeat("export const giantValue = 123456789;\n", 5000) // > 180 KiB
	makeGiantInput := func(path string) EslintPluginFileInput {
		text := giantBody
		return EslintPluginFileInput{
			Path:       path,
			ConfigKey:  "/repo",
			Text:       &text,
			SourceFile: pluginSyntax(path, text),
			Rules:      []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityWarning)},
		}
	}
	makeNormalInput := func(path, ruleName string) EslintPluginFileInput {
		text := "export const small = 1;\n"
		return EslintPluginFileInput{
			Path:       path,
			ConfigKey:  "/repo",
			Text:       &text,
			SourceFile: pluginSyntax(path, text),
			Rules:      []rule.ConfiguredRule{pluginRule(ruleName, nil, rule.SeverityWarning)},
		}
	}

	t.Run("interleaves giant and normal batches without stalling normal slots", func(t *testing.T) {
		var inputs []EslintPluginFileInput
		var wantOrder []string
		for i := range 6 {
			p := fmt.Sprintf("/repo/normal_%02d.ts", i)
			inputs = append(inputs, makeNormalInput(p, fmt.Sprintf("plugin/norm-%d", i)))
			wantOrder = append(wantOrder, p)
		}
		for g := range 12 {
			p := fmt.Sprintf("/repo/giant_%02d.ts", g)
			inputs = append(inputs, makeGiantInput(p))
			wantOrder = append(wantOrder, p)
		}

		var mu sync.Mutex
		var activeGiants, maxConcurrentGiants int
		var activeNormals, maxConcurrentNormals int
		var normalsStartedWhileFirstGiantHeld int
		firstGiantHeld := true
		releaseFirstGiant := make(chan struct{})
		releaseClosed := false

		resources := &pluginDispatchResources{
			slots:    make(chan struct{}, 4),
			builders: make(chan *pluginProjectionBuffers, 4),
		}
		dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			isGiant := len(req.Files) > 0 && strings.Contains(req.Files[0].Path, "giant_")
			var holdThisGiant bool
			mu.Lock()
			if isGiant {
				activeGiants++
				if activeGiants > maxConcurrentGiants {
					maxConcurrentGiants = activeGiants
				}
				if firstGiantHeld && !releaseClosed {
					holdThisGiant = true
				}
			} else {
				activeNormals++
				if activeNormals > maxConcurrentNormals {
					maxConcurrentNormals = activeNormals
				}
				if firstGiantHeld {
					normalsStartedWhileFirstGiantHeld++
					if normalsStartedWhileFirstGiantHeld >= 3 && !releaseClosed {
						releaseClosed = true
						close(releaseFirstGiant)
					}
				}
			}
			mu.Unlock()

			if holdThisGiant {
				select {
				case <-releaseFirstGiant:
				case <-time.After(5 * time.Second):
					t.Errorf("timed out waiting for 3 normal batches to run concurrently while giant batch was held")
				}
			} else if isGiant {
				time.Sleep(5 * time.Millisecond)
			} else {
				select {
				case <-releaseFirstGiant:
				case <-time.After(50 * time.Millisecond):
				}
			}

			mu.Lock()
			if isGiant {
				if holdThisGiant {
					firstGiantHeld = false
				}
				activeGiants--
			} else {
				activeNormals--
			}
			mu.Unlock()

			results := make([]EslintPluginFileResult, len(req.Files))
			for idx, f := range req.Files {
				var rName string
				for name := range req.Rules {
					rName = name
					break
				}
				results[idx] = EslintPluginFileResult{
					FilePath: f.Path,
					Diagnostics: []EslintPluginDiagnostic{{
						RuleName: rName,
						Message:  f.Path,
						StartPos: 0,
						EndPos:   5,
					}},
				}
			}
			return &EslintPluginLintResult{Results: results}, nil
		})

		var gotOrder []string
		notices, err := resources.dispatch(
			t.Context(),
			dispatch,
			inputs,
			false,
			SuggestionsModeOff,
			nil,
			true,
			func(d rule.RuleDiagnostic) { gotOrder = append(gotOrder, d.FilePath) },
			nil,
			nil,
			nil,
		)
		if err != nil || len(notices) != 0 {
			t.Fatalf("dispatch err=%v notices=%v", err, notices)
		}
		if maxConcurrentGiants != 1 {
			t.Fatalf("maxConcurrentGiants = %d, want 1", maxConcurrentGiants)
		}
		if normalsStartedWhileFirstGiantHeld < 3 {
			t.Fatalf("normalsStartedWhileFirstGiantHeld = %d, want >= 3", normalsStartedWhileFirstGiantHeld)
		}
		if maxConcurrentNormals < 2 {
			t.Fatalf("maxConcurrentNormals = %d, want >= 2", maxConcurrentNormals)
		}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("diagnostic order diverged: got %v, want %v", gotOrder, wantOrder)
		}
	})

	t.Run("all-giant batches complete without deadlock with bounded concurrency", func(t *testing.T) {
		var inputs []EslintPluginFileInput
		var wantOrder []string
		for g := range 9 {
			p := fmt.Sprintf("/repo/only_giant_%02d.ts", g)
			inputs = append(inputs, makeGiantInput(p))
			wantOrder = append(wantOrder, p)
		}

		var mu sync.Mutex
		var activeGiants, maxConcurrentGiants, dispatchedBatches int
		resources := &pluginDispatchResources{
			slots:    make(chan struct{}, 4),
			builders: make(chan *pluginProjectionBuffers, 4),
		}
		dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			mu.Lock()
			dispatchedBatches++
			activeGiants++
			if activeGiants > maxConcurrentGiants {
				maxConcurrentGiants = activeGiants
			}
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			mu.Lock()
			activeGiants--
			mu.Unlock()

			results := make([]EslintPluginFileResult, len(req.Files))
			for idx, f := range req.Files {
				results[idx] = EslintPluginFileResult{
					FilePath: f.Path,
					Diagnostics: []EslintPluginDiagnostic{{
						RuleName: "plugin/check",
						Message:  f.Path,
						StartPos: 0,
						EndPos:   5,
					}},
				}
			}
			return &EslintPluginLintResult{Results: results}, nil
		})

		var gotOrder []string
		_, err := resources.dispatch(
			t.Context(),
			dispatch,
			inputs,
			false,
			SuggestionsModeOff,
			nil,
			true,
			func(d rule.RuleDiagnostic) { gotOrder = append(gotOrder, d.FilePath) },
			nil,
			nil,
			nil,
		)
		if err != nil {
			t.Fatalf("all-giant dispatch error: %v", err)
		}
		if dispatchedBatches != 3 {
			t.Fatalf("dispatchedBatches = %d, want 3", dispatchedBatches)
		}
		if maxConcurrentGiants != 1 {
			t.Fatalf("maxConcurrentGiants = %d, want 1", maxConcurrentGiants)
		}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("diagnostic order diverged: got %v, want %v", gotOrder, wantOrder)
		}
	})

	t.Run("cancellation while waiting on giant cap releases sources and marks files incomplete", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var inputs []EslintPluginFileInput
		for g := range 9 {
			inputs = append(inputs, makeGiantInput(fmt.Sprintf("/repo/cancel_giant_%02d.ts", g)))
		}

		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		var mu sync.Mutex
		var releasedCount int
		var incompletePaths []string

		resources := &pluginDispatchResources{
			slots:    make(chan struct{}, 3),
			builders: make(chan *pluginProjectionBuffers, 3),
		}
		dispatch := EslintPluginDispatchFunc(func(dCtx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			select {
			case <-firstEntered:
			default:
				close(firstEntered)
			}
			<-releaseFirst
			if err := dCtx.Err(); err != nil {
				return nil, err
			}
			return &EslintPluginLintResult{}, nil
		})

		go func() {
			<-firstEntered
			cancel()
			close(releaseFirst)
		}()

		_, err := resources.dispatchWithSourceRelease(
			ctx,
			dispatch,
			inputs,
			false,
			SuggestionsModeOff,
			nil,
			true,
			func(rule.RuleDiagnostic) {},
			nil,
			func(path string, _ PluginFileFailure) {
				mu.Lock()
				incompletePaths = append(incompletePaths, path)
				mu.Unlock()
			},
			nil,
			func(sfs []*ast.SourceFile) {
				mu.Lock()
				releasedCount += len(sfs)
				mu.Unlock()
			},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dispatch err = %v, want context.Canceled", err)
		}
		if releasedCount != 9 {
			t.Fatalf("released SourceFiles = %d, want 9", releasedCount)
		}
		if len(incompletePaths) != 9 {
			t.Fatalf("incomplete files = %d, want 9", len(incompletePaths))
		}
	})

	t.Run("shared resources across concurrent units bound giant batches without starving normal batches", func(t *testing.T) {
		resources := &pluginDispatchResources{
			slots:    make(chan struct{}, 3),
			builders: make(chan *pluginProjectionBuffers, 3),
		}
		var unitAInputs []EslintPluginFileInput
		for g := range 6 {
			unitAInputs = append(unitAInputs, makeGiantInput(fmt.Sprintf("/repo/unitA_giant_%02d.ts", g)))
		}
		var unitBInputs []EslintPluginFileInput
		for g := range 3 {
			unitBInputs = append(unitBInputs, makeGiantInput(fmt.Sprintf("/repo/unitB_giant_%02d.ts", g)))
		}
		for i := range 4 {
			unitBInputs = append(unitBInputs, makeNormalInput(fmt.Sprintf("/repo/unitB_norm_%02d.ts", i), fmt.Sprintf("plugin/ub-%d", i)))
		}

		var mu sync.Mutex
		var activeGiants, maxConcurrentGiants int
		var normalsDoneWhileGiantHeld int
		firstGiantStarted := make(chan struct{})
		releaseFirstGiant := make(chan struct{})
		var firstGiantClaimed, releaseClosed bool

		dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			isGiant := len(req.Files) > 0 && strings.Contains(req.Files[0].Path, "_giant_")
			var hold bool
			mu.Lock()
			if isGiant {
				activeGiants++
				if activeGiants > maxConcurrentGiants {
					maxConcurrentGiants = activeGiants
				}
				if !firstGiantClaimed {
					firstGiantClaimed = true
					hold = true
					close(firstGiantStarted)
				}
			} else if firstGiantClaimed && !releaseClosed {
				normalsDoneWhileGiantHeld++
				if normalsDoneWhileGiantHeld >= 2 {
					releaseClosed = true
					close(releaseFirstGiant)
				}
			}
			mu.Unlock()

			if hold {
				select {
				case <-releaseFirstGiant:
				case <-time.After(5 * time.Second):
					t.Errorf("timed out waiting for normal batches in unit B while unit A held giantSlots")
				}
			} else if isGiant {
				time.Sleep(5 * time.Millisecond)
			}

			if isGiant {
				mu.Lock()
				activeGiants--
				mu.Unlock()
			}
			results := make([]EslintPluginFileResult, len(req.Files))
			for idx, f := range req.Files {
				results[idx] = EslintPluginFileResult{FilePath: f.Path}
			}
			return &EslintPluginLintResult{Results: results}, nil
		})

		var wg sync.WaitGroup
		errs := make(chan error, 2)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := resources.dispatch(t.Context(), dispatch, unitAInputs, false, SuggestionsModeOff, nil, true, func(rule.RuleDiagnostic) {}, nil, nil, nil)
			if err != nil {
				errs <- err
			}
		}()
		<-firstGiantStarted
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := resources.dispatch(t.Context(), dispatch, unitBInputs, false, SuggestionsModeOff, nil, true, func(rule.RuleDiagnostic) {}, nil, nil, nil)
			if err != nil {
				errs <- err
			}
		}()
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Fatal(e)
		}
		if maxConcurrentGiants != 1 {
			t.Fatalf("cross-unit maxConcurrentGiants = %d, want 1", maxConcurrentGiants)
		}
		if normalsDoneWhileGiantHeld < 2 {
			t.Fatalf("normalsDoneWhileGiantHeld = %d, want >= 2", normalsDoneWhileGiantHeld)
		}
	})
}

func TestDispatchEslintPlugin_TryAllocateErrorsAbortAsTransportAndMarkIncomplete(t *testing.T) {
	rules := []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}

	t.Run("projected frame closed channel error does not become fake FrameError", func(t *testing.T) {
		allocErr := errors.New("ipc: channel output is closed")
		textA := "const a = 1;"
		textB := "const b = 2;"
		textC := "const c = 3;"
		inputs := []EslintPluginFileInput{
			{Path: "/repo/a.ts", Text: &textA, SourceFile: pluginSyntax("/repo/a.ts", textA), Rules: rules},
			{Path: "/repo/b.ts", Text: &textB, SourceFile: pluginSyntax("/repo/b.ts", textB), Rules: rules},
			{Path: "/repo/c.ts", Text: &textC, SourceFile: pluginSyntax("/repo/c.ts", textC), Rules: rules},
		}
		allocCalls := 0
		released := 0
		provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
			return &EslintPluginBatch{
				TryAllocate: func(size int) ([]byte, error) {
					allocCalls++
					if allocCalls == 2 {
						return nil, allocErr
					}
					return make([]byte, size), nil
				},
				Dispatch: func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					t.Fatal("dispatched batch after TryAllocate error")
					return &EslintPluginLintResult{}, nil
				},
				Release: func() { released++ },
			}, nil
		})
		task := pluginTask{collectFailures: true, inputs: inputs}
		outcome := task.runRaw(context.Background(), provider)
		if !errors.Is(outcome.DispatchError, allocErr) {
			t.Fatalf("DispatchError = %v, want %v", outcome.DispatchError, allocErr)
		}
		if len(outcome.Diagnostics) != 0 {
			t.Fatalf("expected 0 fake FrameError diagnostics, got %+v", outcome.Diagnostics)
		}
		if released != 1 {
			t.Fatalf("released = %d, want 1", released)
		}
		failures, _ := (ObservationResult{pluginOutcome: outcome}).PluginFailures()
		for _, p := range []string{"/repo/a.ts", "/repo/b.ts", "/repo/c.ts"} {
			if !failures[p].FileIncomplete {
				t.Fatalf("file %s missing FileIncomplete after TryAllocate failure: %+v", p, failures)
			}
		}
	})

	t.Run("canceled context prefers ctx.Err over TryAllocate error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		text := "const x = 1;"
		inputs := []EslintPluginFileInput{
			{Path: "/repo/cancel.ts", Text: &text, SourceFile: pluginSyntax("/repo/cancel.ts", text), Rules: rules},
		}
		provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
			return &EslintPluginBatch{
				TryAllocate: func(int) ([]byte, error) {
					cancel()
					return nil, errors.New("ipc: channel output is closed")
				},
				Dispatch: func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					t.Fatal("dispatched batch after cancellation")
					return &EslintPluginLintResult{}, nil
				},
			}, nil
		})
		task := pluginTask{collectFailures: true, inputs: inputs}
		outcome := task.runRaw(ctx, provider)
		if !errors.Is(outcome.DispatchError, context.Canceled) {
			t.Fatalf("DispatchError = %v, want context.Canceled", outcome.DispatchError)
		}
		if len(outcome.Diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics on canceled TryAllocate, got %+v", outcome.Diagnostics)
		}
		failures, _ := (ObservationResult{pluginOutcome: outcome}).PluginFailures()
		if !failures["/repo/cancel.ts"].FileIncomplete {
			t.Fatalf("canceled file missing FileIncomplete: %+v", failures)
		}
	})

	t.Run("pre-frozen frame TryAllocate error aborts and marks remaining files incomplete", func(t *testing.T) {
		allocErr := errors.New("ipc: channel output is closed")
		text := "const x = 1;"
		inputs := pluginTestFrames([]EslintPluginFileInput{
			{Path: "/repo/f1.ts", Text: &text, Rules: rules},
			{Path: "/repo/f2.ts", Text: &text, Rules: rules},
		})
		calls := 0
		provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
			return &EslintPluginBatch{
				TryAllocate: func(size int) ([]byte, error) {
					calls++
					if calls == 2 {
						return nil, allocErr
					}
					return make([]byte, size), nil
				},
				Dispatch: func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					t.Fatal("dispatched batch after frozen-frame TryAllocate error")
					return &EslintPluginLintResult{}, nil
				},
			}, nil
		})
		task := pluginTask{collectFailures: true, inputs: inputs}
		outcome := task.runRaw(context.Background(), provider)
		if !errors.Is(outcome.DispatchError, allocErr) {
			t.Fatalf("DispatchError = %v, want %v", outcome.DispatchError, allocErr)
		}
		failures, _ := (ObservationResult{pluginOutcome: outcome}).PluginFailures()
		for _, p := range []string{"/repo/f1.ts", "/repo/f2.ts"} {
			if !failures[p].FileIncomplete {
				t.Fatalf("frozen file %s missing FileIncomplete: %+v", p, failures)
			}
		}
	})
}

func TestDispatchEslintPlugin_PanicRecoveryMarksRemainingWindowAndBatchIncomplete(t *testing.T) {
	rules := []rule.ConfiguredRule{pluginRule("plugin/check", nil, rule.SeverityError)}
	total := pluginWindowFiles + 4
	inputs := make([]EslintPluginFileInput, total)
	for i := range total {
		path := fmt.Sprintf("/panic/file_%02d.ts", i)
		text := fmt.Sprintf("const v%d = %d;", i, i)
		inputs[i] = EslintPluginFileInput{
			Path:       path,
			Text:       &text,
			SourceFile: pluginSyntax(path, text),
			Rules:      rules,
		}
	}

	// Succeed on window 0 (files 0..pluginWindowFiles-1), then panic during
	// allocation inside window 1 after 2 files have already moved into window 1.
	windowIdx := 0
	allocInWindow1 := 0
	provider := testPluginBatchProvider(func(context.Context) (*EslintPluginBatch, error) {
		currentWindow := windowIdx
		windowIdx++
		return &EslintPluginBatch{
			Allocate: func(size int) []byte {
				if currentWindow == 1 {
					allocInWindow1++
					if allocInWindow1 == 3 {
						panic("boom mid-window allocate")
					}
				}
				return make([]byte, size)
			},
			Dispatch: func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				results := make([]EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					results[i] = EslintPluginFileResult{FilePath: f.Path}
				}
				return &EslintPluginLintResult{Results: results}, nil
			},
		}, nil
	})

	var failMu sync.Mutex
	var failures pluginFileFailures
	err := dispatchOneBatch(
		context.Background(),
		provider,
		inputs,
		make(chan *pluginProjectionBuffers, 1),
		false,
		SuggestionsModeOff,
		nil,
		func(rule.RuleDiagnostic) {},
		nil,
		func(path string, failure PluginFileFailure) {
			failMu.Lock()
			failures.add(path, failure)
			failMu.Unlock()
		},
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "boom mid-window allocate") {
		t.Fatalf("dispatch error = %v, want recovered panic", err)
	}
	// Completed window 0 files must NOT be marked incomplete.
	for i := range pluginWindowFiles {
		path := fmt.Sprintf("/panic/file_%02d.ts", i)
		if _, ok := failures[path]; ok {
			t.Fatalf("completed window-0 file %s was falsely marked incomplete: %+v", path, failures[path])
		}
	}
	// Every remaining file in window 1 (already moved into activeWindow AND still in batch[offset:])
	// must be marked FileIncomplete.
	for i := pluginWindowFiles; i < total; i++ {
		path := fmt.Sprintf("/panic/file_%02d.ts", i)
		if !failures[path].FileIncomplete {
			t.Fatalf("uncompleted file %s missing FileIncomplete after panic: %+v", path, failures)
		}
	}
}

func TestRebuildEslintPluginFixPreservesBOMRemovalSentinel(t *testing.T) {
	code := "const x = 1;\n"
	withBOM := "\ufeff" + code
	rules := []rule.ConfiguredRule{pluginRule("unicode-bom", nil, rule.SeverityError)}

	dispatch := EslintPluginDispatchFunc(func(_ context.Context, _ EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
			FilePath: "/repo/bom.ts",
			Diagnostics: []EslintPluginDiagnostic{
				{
					RuleName: "unicode-bom",
					Message:  "Expected no Unicode BOM.",
					StartPos: 0,
					EndPos:   0,
					Fixes:    []EslintPluginFix{{Range: [2]int{-1, 0}, Text: ""}},
					Suggestions: []EslintPluginSuggestion{{
						Desc:  "Remove BOM and prefix",
						Fixes: []EslintPluginFix{{Range: [2]int{-1, 5}, Text: "let"}},
					}},
				},
				{
					RuleName: "unicode-bom",
					Message:  "Negative end must not become BOM sentinel",
					StartPos: 0,
					EndPos:   0,
					Fixes:    []EslintPluginFix{{Range: [2]int{-1, -1}, Text: ""}},
				},
			},
		}}}, nil
	})

	outcome := DispatchEslintPluginRulesWithOutcome(
		context.Background(),
		dispatch,
		pluginTestFrames([]EslintPluginFileInput{{
			Path:  "/repo/bom.ts",
			Text:  &withBOM,
			Rules: rules,
		}}),
		true,
		SuggestionsModeEager,
		nil,
	)
	if outcome.DispatchError != nil || len(outcome.Diagnostics) != 2 {
		t.Fatalf("outcome = %+v, want 2 diagnostics without dispatch error", outcome)
	}

	bomDiag := outcome.Diagnostics[0]
	if got := bomDiag.Fixes(); len(got) != 1 || got[0].Range != core.NewTextRange(-1, 0) || got[0].Text != "" {
		t.Fatalf("BOM removal fix = %+v, want Range[-1,0] Text=\"\"", got)
	}
	if bomDiag.Suggestions == nil || len(*bomDiag.Suggestions) != 1 {
		t.Fatalf("suggestions = %+v, want 1", bomDiag.Suggestions)
	}
	suggFixes := (*bomDiag.Suggestions)[0].Fixes()
	if len(suggFixes) != 1 || suggFixes[0].Range != core.NewTextRange(-1, 5) || suggFixes[0].Text != "let" {
		t.Fatalf("BOM removal suggestion fix = %+v, want Range[-1,5] Text=\"let\"", suggFixes)
	}

	// [-1, -1] must clamp to [0, 0] rather than triggering BOM removal.
	negEndFixes := outcome.Diagnostics[1].Fixes()
	if len(negEndFixes) != 1 || negEndFixes[0].Range != core.NewTextRange(0, 0) {
		t.Fatalf("[-1, -1] fix = %+v, want clamped Range[0,0]", negEndFixes)
	}

	// End-to-end: applying the BOM-removal fix strips the leading BOM cleanly.
	fixed, _, applied := engine.ApplyRuleFixes(withBOM, []rule.RuleDiagnostic{bomDiag})
	if !applied || fixed != code {
		t.Fatalf("ApplyRuleFixes on BOM file = (%q, applied=%v), want (%q, true)", fixed, applied, code)
	}
}

func TestBuildEslintPluginFileInputsPinsTransientLanguageOptions(t *testing.T) {
	const fileCount = 128
	sourceFiles := make(map[string]string, fileCount)
	for i := range fileCount {
		sourceFiles[fmt.Sprintf("f_%03d.ts", i)] = fmt.Sprintf("export const v%d = %d;\n", i, i)
	}
	compilerProgram, paths := createTestProgramWithFilesAndCompilerOptions(t, sourceFiles, `{}`)
	prog := lintprogram.NewFromCompiler(compilerProgram)
	targetPaths := make([]string, 0, fileCount)
	for i := range fileCount {
		targetPaths = append(targetPaths, paths[fmt.Sprintf("f_%03d.ts", i)])
	}
	rules := []rule.ConfiguredRule{pluginRule("external/rule", nil, rule.SeverityError)}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{prog},
		TargetsByProgram: [][]string{targetPaths},
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return rules },
	})

	// Allocate a distinct transient LanguageOptions map per file and force GC
	// repeatedly inside resolveConfig. memoizedLanguageOptions must strongly pin
	// the raw map for the loop lifetime so GC cannot recycle addresses into a
	// uintptr ABA collision in effectiveLangCache.
	resolved := 0
	inputs := BuildEslintPluginFileInputs(plan, func(filePath string) EslintPluginFileConfig {
		resolved++
		if resolved%8 == 0 {
			runtime.GC()
		}
		return EslintPluginFileConfig{
			ConfigKey:       "/repo",
			LanguageOptions: map[string]any{"file": filePath},
		}
	})
	if len(inputs) != fileCount {
		t.Fatalf("inputs len = %d, want %d", len(inputs), fileCount)
	}
	for i, input := range inputs {
		if got := input.LanguageOptions["file"]; got != input.Path {
			t.Fatalf("input[%d] (%s) LanguageOptions[file] = %v, want %q (uintptr ABA collision)", i, input.Path, got, input.Path)
		}
		if input.languageOptionsID != nil {
			t.Fatalf("input[%d] (%s) unexpectedly shared languageOptionsID with another transient map", i, input.Path)
		}
	}

	// Shared LanguageOptions maps still hit the memoization cache.
	sharedLang := map[string]any{"globals": map[string]any{"console": "readonly"}}
	sharedInputs := BuildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
		return EslintPluginFileConfig{
			ConfigKey:       "/repo",
			LanguageOptions: sharedLang,
		}
	})
	if len(sharedInputs) != fileCount {
		t.Fatalf("sharedInputs len = %d, want %d", len(sharedInputs), fileCount)
	}
	firstPtr := reflect.ValueOf(sharedInputs[0].LanguageOptions).Pointer()
	if sharedInputs[0].languageOptionsID == nil {
		t.Fatal("expected sharedInputs[0] to populate shared languageOptionsID")
	}
	for i := 1; i < len(sharedInputs); i++ {
		if reflect.ValueOf(sharedInputs[i].LanguageOptions).Pointer() != firstPtr {
			t.Fatalf("sharedInputs[%d] did not reuse memoized effective LanguageOptions map", i)
		}
		if sharedInputs[i].languageOptionsID != sharedInputs[0].languageOptionsID {
			t.Fatalf("sharedInputs[%d] did not share languageOptionsID", i)
		}
	}
}
