package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unicode/utf16"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type diagnosticProjectionSource struct{ text string }

func (source diagnosticProjectionSource) Text() string { return source.text }
func (source diagnosticProjectionSource) ECMALineMap() []core.TextPos {
	return core.ComputeECMALineStarts(source.text)
}

func TestProjectLintDiagnosticsPreservesUTF16CoordinatesAndCounts(t *testing.T) {
	const text = "😀x\r\n中y"
	fixes := []rule.RuleFix{{Text: "z", Range: core.NewTextRange(4, 5)}}
	suggestions := []rule.RuleSuggestion{{
		Message:  rule.RuleMessage{Id: "replaceCJK", Description: "Replace CJK", Data: map[string]string{"value": "中"}},
		FixesArr: []rule.RuleFix{{Text: "z", Range: core.NewTextRange(7, 10)}},
	}}
	projection := projectLintDiagnostics([]rule.RuleDiagnostic{{
		RuleName:    "test/rule",
		Message:     rule.RuleMessage{Id: "message", Description: "message"},
		FilePath:    "source.ts",
		SourceFile:  diagnosticProjectionSource{text: text},
		Range:       core.NewTextRange(4, 5),
		Severity:    rule.SeverityWarning,
		FixesPtr:    &fixes,
		Suggestions: &suggestions,
	}})

	if projection.errorCount != 0 || projection.warningCount != 1 ||
		projection.fixableErrorCount != 0 || projection.fixableWarningCount != 1 {
		t.Fatalf("counts = errors:%d warnings:%d fixableErrors:%d fixableWarnings:%d",
			projection.errorCount, projection.warningCount, projection.fixableErrorCount, projection.fixableWarningCount)
	}
	if len(projection.diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(projection.diagnostics))
	}
	diagnostic := projection.diagnostics[0]
	if diagnostic.Range.Start.Line != 1 || diagnostic.Range.Start.Column != 3 ||
		diagnostic.Range.End.Line != 1 || diagnostic.Range.End.Column != 4 {
		t.Fatalf("diagnostic range = %+v, want line 1 columns 3..4", diagnostic.Range)
	}
	if len(diagnostic.Fixes) != 1 || diagnostic.Fixes[0].StartPos != 2 || diagnostic.Fixes[0].EndPos != 3 {
		t.Fatalf("fixes = %+v, want flat UTF-16 range [2,3)", diagnostic.Fixes)
	}
	if len(diagnostic.Suggestions) != 1 || len(diagnostic.Suggestions[0].Fixes) != 1 ||
		diagnostic.Suggestions[0].Fixes[0].StartPos != 5 || diagnostic.Suggestions[0].Fixes[0].EndPos != 6 {
		t.Fatalf("suggestions = %+v, want flat UTF-16 range [5,6)", diagnostic.Suggestions)
	}
}

func TestHandleLintSortsDiagnosticsInResponsePathSpace(t *testing.T) {
	root := t.TempDir()
	workingDirectory := filepath.Join(root, "a-workspace")
	outsideDirectory := filepath.Join(root, "z-outside")
	writeProgramTestFiles(t, root, map[string]string{
		"a-workspace/inside.js": "debugger;\n",
		"z-outside/outside.js":  "debugger;\n",
	})
	insidePath := filepath.Join(workingDirectory, "inside.js")
	outsidePath := filepath.Join(outsideDirectory, "outside.js")

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{insidePath, outsidePath},
		WorkingDirectory: workingDirectory,
		ConfigDirectory:  workingDirectory,
		Config:           json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
	}, nil)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	got := make([]string, 0, len(response.Diagnostics))
	for _, diagnostic := range response.Diagnostics {
		got = append(got, diagnostic.FilePath)
	}
	want := []string{
		tspath.NormalizePath(filepath.Join("..", "z-outside", "outside.js")),
		"inside.js",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diagnostic order = %v, want response-path order %v", got, want)
	}
}

func TestProjectLintFixesMergesMultiEditFixesAndSuggestions(t *testing.T) {
	t.Run("unsorted multi-byte edits with surrogate pair in prefix and gap", func(t *testing.T) {
		// Bytes: "😀"(0..4) "a"(4..5) "😀"(5..9) "b"(9..10)
		// UTF-16: "😀"(0..2) "a"(2..3) "😀"(3..5) "b"(5..6)
		const text = "😀a😀b"
		fixes := []rule.RuleFix{
			{Text: "Y", Range: core.NewTextRange(9, 10)},
			{Text: "X", Range: core.NewTextRange(4, 5)},
		}
		suggestions := []rule.RuleSuggestion{{
			Message: rule.RuleMessage{Id: "merge", Description: "Merge edits"},
			FixesArr: []rule.RuleFix{
				{Text: "!", Range: core.NewTextRange(9, 10)},
				{Text: "?", Range: core.NewTextRange(4, 5)},
			},
		}}
		projection := projectLintDiagnostics([]rule.RuleDiagnostic{{
			RuleName:    "test/rule",
			Message:     rule.RuleMessage{Id: "msg", Description: "msg"},
			FilePath:    "a.ts",
			SourceFile:  diagnosticProjectionSource{text: text},
			Range:       core.NewTextRange(4, 10),
			Severity:    rule.SeverityError,
			FixesPtr:    &fixes,
			Suggestions: &suggestions,
		}})

		// Caller slice must not be mutated by sorting.
		if fixes[0].Range.Pos() != 9 || fixes[1].Range.Pos() != 4 {
			t.Fatalf("input fixes slice mutated: %+v", fixes)
		}
		wantFix := []api.Fix{{StartPos: 2, EndPos: 6, Text: "X😀Y"}}
		if !reflect.DeepEqual(projection.diagnostics[0].Fixes, wantFix) {
			t.Fatalf("fixes = %+v, want %+v", projection.diagnostics[0].Fixes, wantFix)
		}
		wantSuggestionFix := []api.Fix{{StartPos: 2, EndPos: 6, Text: "?😀!"}}
		if !reflect.DeepEqual(projection.diagnostics[0].Suggestions[0].Fixes, wantSuggestionFix) {
			t.Fatalf("suggestion fixes = %+v, want %+v", projection.diagnostics[0].Suggestions[0].Fixes, wantSuggestionFix)
		}
		if projection.fixableErrorCount != 1 {
			t.Fatalf("fixableErrorCount = %d, want 1", projection.fixableErrorCount)
		}
	})

	t.Run("BOM removal combined with later edit preserves -1 start", func(t *testing.T) {
		const text = "😀x"
		fixes := []rule.RuleFix{
			{Text: "y", Range: core.NewTextRange(4, 5)},
			{Text: "", Range: core.NewTextRange(-1, 0)},
		}
		got := projectLintFixes(text, fixes)
		want := []api.Fix{{StartPos: -1, EndPos: 3, Text: "😀y"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fixes = %+v, want %+v", got, want)
		}
	})

	t.Run("same-position zero-width insertions preserve rule order", func(t *testing.T) {
		got := projectLintFixes("abc", []rule.RuleFix{
			{Text: "(", Range: core.NewTextRange(1, 1)},
			{Text: "!", Range: core.NewTextRange(1, 1)},
		})
		want := []api.Fix{{StartPos: 1, EndPos: 1, Text: "(!"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fixes = %+v, want %+v", got, want)
		}
	})

	t.Run("invalid single or multi-edit fixes and suggestions are dropped", func(t *testing.T) {
		overlapping := []rule.RuleFix{
			{Text: "A", Range: core.NewTextRange(0, 4)},
			{Text: "B", Range: core.NewTextRange(2, 5)},
		}
		inverted := []rule.RuleFix{
			{Text: "A", Range: core.NewTextRange(3, 1)},
			{Text: "B", Range: core.NewTextRange(4, 5)},
		}
		singleInverted := []rule.RuleFix{
			{Text: "A", Range: core.NewTextRange(4, 2)},
		}
		belowBOM := []rule.RuleFix{
			{Text: "A", Range: core.NewTextRange(-2, 0)},
		}
		invalidSuggestions := []rule.RuleSuggestion{
			{Message: rule.RuleMessage{Id: "bad", Description: "Bad"}, FixesArr: overlapping},
			{Message: rule.RuleMessage{Id: "empty", Description: "Empty"}, FixesArr: nil},
		}
		projection := projectLintDiagnostics([]rule.RuleDiagnostic{
			{
				RuleName:    "test/overlap",
				Message:     rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:    "a.ts",
				SourceFile:  diagnosticProjectionSource{text: "abcdef"},
				Range:       core.NewTextRange(0, 5),
				Severity:    rule.SeverityError,
				FixesPtr:    &overlapping,
				Suggestions: &invalidSuggestions,
			},
			{
				RuleName:   "test/inverted",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "abcdef"},
				Range:      core.NewTextRange(0, 5),
				Severity:   rule.SeverityWarning,
				FixesPtr:   &inverted,
			},
			{
				RuleName:   "test/single-inverted",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "abcdef"},
				Range:      core.NewTextRange(0, 5),
				Severity:   rule.SeverityError,
				FixesPtr:   &singleInverted,
			},
			{
				RuleName:   "test/below-bom",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "abcdef"},
				Range:      core.NewTextRange(0, 5),
				Severity:   rule.SeverityWarning,
				FixesPtr:   &belowBOM,
			},
		})
		for index, diag := range projection.diagnostics {
			if len(diag.Fixes) != 0 {
				t.Fatalf("diagnostic %d expected invalid fixes dropped, got %+v", index, diag.Fixes)
			}
		}
		if len(projection.diagnostics[0].Suggestions) != 0 {
			t.Fatalf("expected invalid suggestions dropped, got %+v", projection.diagnostics[0].Suggestions)
		}
		if projection.fixableErrorCount != 0 || projection.fixableWarningCount != 0 {
			t.Fatalf("fixable counts = (%d, %d), want (0, 0)",
				projection.fixableErrorCount, projection.fixableWarningCount)
		}
	})

	t.Run("drops UndefinedTextRange [-1,-1] and handles EOF/empty/adjacent/mixed suggestions", func(t *testing.T) {
		undefSingle := []rule.RuleFix{{Range: core.UndefinedTextRange(), Text: "bad"}}
		undefMulti := []rule.RuleFix{
			{Range: core.UndefinedTextRange(), Text: "bad"},
			{Range: core.NewTextRange(0, 1), Text: "x"},
		}
		eofInsert := []rule.RuleFix{
			{Range: core.NewTextRange(0, 0), Text: "a"},
			{Range: core.NewTextRange(0, 0), Text: "b"},
		}
		adjacentAndNoop := []rule.RuleFix{
			{Range: core.NewTextRange(0, 2), Text: "foo"},
			{Range: core.NewTextRange(2, 2), Text: ""},
			{Range: core.NewTextRange(2, 4), Text: "bar"},
		}
		outOfRange := []rule.RuleFix{
			{Range: core.NewTextRange(1, 2), Text: "A"},
			{Range: core.NewTextRange(100, 120), Text: "B"},
		}
		mixedSuggestions := []rule.RuleSuggestion{
			{Message: rule.RuleMessage{Id: "bad", Description: "bad"}, FixesArr: undefSingle},
			{Message: rule.RuleMessage{Id: "good", Description: "good"}, FixesArr: adjacentAndNoop},
		}
		projection := projectLintDiagnostics([]rule.RuleDiagnostic{
			{
				RuleName:   "test/undef-single",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "abcd"},
				Range:      core.NewTextRange(0, 4),
				Severity:   rule.SeverityError,
				FixesPtr:   &undefSingle,
			},
			{
				RuleName:   "test/undef-multi",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "abcd"},
				Range:      core.NewTextRange(0, 4),
				Severity:   rule.SeverityError,
				FixesPtr:   &undefMulti,
			},
			{
				RuleName:   "test/eof-empty-file",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "empty.ts",
				SourceFile: diagnosticProjectionSource{text: ""},
				Range:      core.NewTextRange(0, 0),
				Severity:   rule.SeverityWarning,
				FixesPtr:   &eofInsert,
			},
			{
				RuleName:    "test/adjacent-and-mixed-suggestions",
				Message:     rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:    "a.ts",
				SourceFile:  diagnosticProjectionSource{text: "abcdef"},
				Range:       core.NewTextRange(0, 4),
				Severity:    rule.SeverityError,
				FixesPtr:    &adjacentAndNoop,
				Suggestions: &mixedSuggestions,
			},
			{
				RuleName:   "test/out-of-range-clamped-gap",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "abc"},
				Range:      core.NewTextRange(0, 3),
				Severity:   rule.SeverityWarning,
				FixesPtr:   &outOfRange,
			},
		})
		if len(projection.diagnostics[0].Fixes) != 0 || len(projection.diagnostics[1].Fixes) != 0 {
			t.Fatalf("expected UndefinedTextRange fixes dropped: single=%+v multi=%+v",
				projection.diagnostics[0].Fixes, projection.diagnostics[1].Fixes)
		}
		if got := projection.diagnostics[2].Fixes; len(got) != 1 || got[0] != (api.Fix{StartPos: 0, EndPos: 0, Text: "ab"}) {
			t.Fatalf("empty-file EOF insert = %+v, want [0,0] \"ab\"", got)
		}
		if got := projection.diagnostics[3].Fixes; len(got) != 1 || got[0] != (api.Fix{StartPos: 0, EndPos: 4, Text: "foobar"}) {
			t.Fatalf("adjacent+noop fix = %+v, want [0,4] \"foobar\"", got)
		}
		if got := projection.diagnostics[3].Suggestions; len(got) != 1 || got[0].MessageId != "good" || len(got[0].Fixes) != 1 || got[0].Fixes[0] != (api.Fix{StartPos: 0, EndPos: 4, Text: "foobar"}) {
			t.Fatalf("mixed suggestions = %+v, want only valid suggestion", got)
		}
		if got := projection.diagnostics[4].Fixes; len(got) != 1 || got[0].Text != "AcB" {
			t.Fatalf("out-of-range gap fix = %+v, want text \"AcB\"", got)
		}
		if projection.fixableErrorCount != 1 || projection.fixableWarningCount != 2 {
			t.Fatalf("fixable counts = (%d, %d), want (1, 2)",
				projection.fixableErrorCount, projection.fixableWarningCount)
		}
	})
}

func TestHandleLint_MergesMultiEditFixFromUTF16LEFile(t *testing.T) {
	root := t.TempDir()
	// Include a non-BMP emoji before the fix site so byte offsets and UTF-16
	// code-unit offsets diverge (4 UTF-8 bytes vs 2 UTF-16 code units).
	const source = "// 😀\nconst f = (function () { return 1; }).bind(this);\n"
	targetPath := filepath.Join(root, "utf16.js")

	// Encode UTF-16LE with BOM so only a decoder-aware reader sees valid JS text.
	units := utf16.Encode([]rune("\uFEFF" + source))
	encoded := make([]byte, len(units)*2)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(encoded[index*2:], unit)
	}
	if err := os.WriteFile(targetPath, encoded, 0o644); err != nil {
		t.Fatal(err)
	}

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{targetPath},
		WorkingDirectory: root,
		ConfigDirectory:  root,
		Config:           json.RawMessage(`[{"rules":{"no-extra-bind":"error"}}]`),
	}, nil)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	if len(response.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v, want 1", response.Diagnostics)
	}
	fixes := response.Diagnostics[0].Fixes
	if len(fixes) != 1 {
		t.Fatalf("fixes = %+v, want single Go-merged fix", fixes)
	}
	fix := fixes[0]
	sourceUTF16 := utf16.Encode([]rune(source))
	applied := string(utf16.Decode(sourceUTF16[:fix.StartPos])) + fix.Text + string(utf16.Decode(sourceUTF16[fix.EndPos:]))
	const want = "// 😀\nconst f = (function () { return 1; });\n"
	if applied != want {
		t.Fatalf("applied merged fix = %q, want %q (fix=%+v)", applied, want, fix)
	}
}
