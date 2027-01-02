package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf16"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/api"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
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

func TestProjectLintDiagnosticsCursorParityAcrossOrderingAndUnicode(t *testing.T) {
	// Reference oracle computing coordinates directly without cursor reuse.
	referenceProject := func(d rule.RuleDiagnostic) api.Diagnostic {
		sl, sc := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
		el, ec := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.End())
		out := api.Diagnostic{
			RuleName:  d.RuleName,
			MessageId: d.Message.Id,
			Message:   d.Message.Description,
			FilePath:  d.FilePath,
			Range: api.Range{
				Start: api.Position{Line: sl + 1, Column: int(sc) + 1},
				End:   api.Position{Line: el + 1, Column: int(ec) + 1},
			},
			Severity: d.Severity.String(),
		}
		text := d.SourceFile.Text()
		if d.FixesPtr != nil && len(*d.FixesPtr) > 0 {
			out.Fixes = projectLintFixes(text, *d.FixesPtr)
		}
		if d.Suggestions != nil && len(*d.Suggestions) > 0 {
			for _, s := range *d.Suggestions {
				if pf := projectLintFixes(text, s.FixesArr); len(pf) > 0 {
					out.Suggestions = append(out.Suggestions, api.Suggestion{
						MessageId: s.Message.Id,
						Message:   s.Message.Description,
						Data:      s.Message.Data,
						Fixes:     pf,
					})
				}
			}
		}
		return out
	}

	// Build a multi-line file with ASCII, 2-byte UTF-8, 3-byte CJK, 4-byte emoji,
	// CRLF, LF, CR, LS (U+2028), and PS (U+2029), plus a minified single-line file.
	multiLineText := "const a = '😀';\r\n" +
		"const café = '中文';\n" +
		"const x = '😀中é';\r" +
		"const y = 1;\u2028" +
		"const z = '𝄞';\u2029" +
		"export { a, café, x, y, z };"
	var minifiedBuilder strings.Builder
	minifiedOffsets := make([]int, 0, 60)
	for i := range 60 {
		switch i % 4 {
		case 0:
			minifiedBuilder.WriteString("/*😀*/")
		case 1:
			minifiedBuilder.WriteString("/*中文*/")
		case 2:
			minifiedBuilder.WriteString("/*café*/")
		}
		pos := minifiedBuilder.Len()
		minifiedBuilder.WriteString("let v=1;")
		minifiedOffsets = append(minifiedOffsets, pos)
	}
	minifiedText := minifiedBuilder.String()

	sfMulti := diagnosticProjectionSource{text: multiLineText}
	sfMinified := diagnosticProjectionSource{text: minifiedText}

	// Collect all valid UTF-8 rune-start offsets in multiLineText.
	var multiStarts []int
	for i := range multiLineText {
		multiStarts = append(multiStarts, i)
	}
	multiStarts = append(multiStarts, len(multiLineText))

	var inputs []rule.RuleDiagnostic
	// 1. Forward diagnostics across minified single-line file with fixes + top-of-file import suggestion.
	for i, off := range minifiedOffsets {
		fix := []rule.RuleFix{{Range: core.NewTextRange(off, off+3), Text: "const"}}
		suggestions := []rule.RuleSuggestion{
			{Message: rule.RuleMessage{Id: "top", Description: "insert top"}, FixesArr: []rule.RuleFix{{Range: core.NewTextRange(0, 0), Text: "// top\n"}}},
			{Message: rule.RuleMessage{Id: "local", Description: "local edit"}, FixesArr: []rule.RuleFix{{Range: core.NewTextRange(off+4, off+5), Text: "w"}}},
		}
		inputs = append(inputs, rule.RuleDiagnostic{
			RuleName:    fmt.Sprintf("r/min-%d", i),
			Message:     rule.RuleMessage{Id: "m", Description: "d"},
			FilePath:    "min.js",
			SourceFile:  sfMinified,
			Range:       core.NewTextRange(off, off+7),
			Severity:    rule.SeverityError,
			FixesPtr:    &fix,
			Suggestions: &suggestions,
		})
	}
	// 2. Unsorted (reverse + interleaved) diagnostics across multiLineText including BOM fix and multi-line span.
	bomFix := []rule.RuleFix{{Range: core.NewTextRange(-1, 0), Text: ""}}
	inputs = append(inputs, rule.RuleDiagnostic{
		RuleName:   "r/bom",
		Message:    rule.RuleMessage{Id: "bom", Description: "bom"},
		FilePath:   "multi.ts",
		SourceFile: sfMulti,
		Range:      core.NewTextRange(0, len(multiLineText)),
		Severity:   rule.SeverityWarning,
		FixesPtr:   &bomFix,
	})
	for idx := len(multiStarts) - 2; idx >= 0; idx -= 3 {
		start := multiStarts[idx]
		end := multiStarts[min(idx+2, len(multiStarts)-1)]
		fix := []rule.RuleFix{{Range: core.NewTextRange(start, end), Text: "X"}}
		inputs = append(inputs, rule.RuleDiagnostic{
			RuleName:   fmt.Sprintf("r/rev-%d", idx),
			Message:    rule.RuleMessage{Id: "m", Description: "d"},
			FilePath:   "multi.ts",
			SourceFile: sfMulti,
			Range:      core.NewTextRange(start, end),
			Severity:   rule.SeverityError,
			FixesPtr:   &fix,
		})
	}
	// 3. Interleave back to sfMinified in reverse order and empty file.
	for i := len(minifiedOffsets) - 1; i >= 0; i -= 5 {
		off := minifiedOffsets[i]
		fix := []rule.RuleFix{{Range: core.NewTextRange(off, off+3), Text: "var"}}
		inputs = append(inputs, rule.RuleDiagnostic{
			RuleName:   fmt.Sprintf("r/min-rev-%d", i),
			Message:    rule.RuleMessage{Id: "m", Description: "d"},
			FilePath:   "min.js",
			SourceFile: sfMinified,
			Range:      core.NewTextRange(off, off+8),
			Severity:   rule.SeverityWarning,
			FixesPtr:   &fix,
		})
	}
	inputs = append(inputs, rule.RuleDiagnostic{
		RuleName:   "r/empty",
		Message:    rule.RuleMessage{Id: "e", Description: "empty"},
		FilePath:   "empty.ts",
		SourceFile: diagnosticProjectionSource{text: ""},
		Range:      core.NewTextRange(0, 0),
		Severity:   rule.SeverityWarning,
	})

	got := projectLintDiagnostics(inputs)
	if len(got.diagnostics) != len(inputs) {
		t.Fatalf("len(diagnostics) = %d, want %d", len(got.diagnostics), len(inputs))
	}
	for i, in := range inputs {
		want := referenceProject(in)
		if !reflect.DeepEqual(got.diagnostics[i], want) {
			t.Fatalf("diagnostic[%d] (%s) diverged:\ngot : %+v\nwant: %+v", i, in.RuleName, got.diagnostics[i], want)
		}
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

	t.Run("mid-UTF-8-rune fixes and suggestions are dropped while rune-aligned edits project", func(t *testing.T) {
		const text = "a😀中b" // 0:'a', 1..5:'😀', 5..8:'中', 8:'b'
		midEmojiFix := []rule.RuleFix{{Text: "X", Range: core.NewTextRange(2, 5)}}
		midCJKFix := []rule.RuleFix{{Text: "X", Range: core.NewTextRange(5, 6)}}
		midMultiFix := []rule.RuleFix{
			{Text: "A", Range: core.NewTextRange(0, 1)},
			{Text: "B", Range: core.NewTextRange(1, 3)},
		}
		suggestions := []rule.RuleSuggestion{
			{Message: rule.RuleMessage{Id: "bad", Description: "Bad"}, FixesArr: midEmojiFix},
			{Message: rule.RuleMessage{Id: "good", Description: "Good"}, FixesArr: []rule.RuleFix{{Text: "Y", Range: core.NewTextRange(5, 8)}}},
		}
		projection := projectLintDiagnostics([]rule.RuleDiagnostic{
			{
				RuleName:    "test/mid-emoji",
				Message:     rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:    "a.ts",
				SourceFile:  diagnosticProjectionSource{text: text},
				Range:       core.NewTextRange(1, 5),
				Severity:    rule.SeverityError,
				FixesPtr:    &midEmojiFix,
				Suggestions: &suggestions,
			},
			{
				RuleName:   "test/mid-cjk",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: text},
				Range:      core.NewTextRange(5, 8),
				Severity:   rule.SeverityWarning,
				FixesPtr:   &midCJKFix,
			},
			{
				RuleName:   "test/mid-multi",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: text},
				Range:      core.NewTextRange(0, 5),
				Severity:   rule.SeverityError,
				FixesPtr:   &midMultiFix,
			},
		})
		for i, diag := range projection.diagnostics {
			if len(diag.Fixes) != 0 {
				t.Fatalf("diagnostic %d expected mid-UTF-8 fix dropped, got %+v", i, diag.Fixes)
			}
		}
		if projection.fixableErrorCount != 0 || projection.fixableWarningCount != 0 {
			t.Fatalf("fixable counts = (%d, %d), want (0, 0)",
				projection.fixableErrorCount, projection.fixableWarningCount)
		}
		wantSuggestions := []api.Suggestion{{
			MessageId: "good",
			Message:   "Good",
			Fixes:     []api.Fix{{StartPos: 3, EndPos: 4, Text: "Y"}}, // UTF-16: 'a'(1) + '😀'(2) = 3, '中'(1) -> [3, 4)
		}}
		if !reflect.DeepEqual(projection.diagnostics[0].Suggestions, wantSuggestions) {
			t.Fatalf("suggestions = %+v, want %+v", projection.diagnostics[0].Suggestions, wantSuggestions)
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
				RuleName:   "test/out-of-range-dropped",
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
		if got := projection.diagnostics[2].Fixes; len(got) != 1 || !reflect.DeepEqual(got[0], api.Fix{StartPos: 0, EndPos: 0, Text: "ab"}) {
			t.Fatalf("empty-file EOF insert = %+v, want [0,0] \"ab\"", got)
		}
		if got := projection.diagnostics[3].Fixes; len(got) != 1 || !reflect.DeepEqual(got[0], api.Fix{StartPos: 0, EndPos: 4, Text: "foobar"}) {
			t.Fatalf("adjacent+noop fix = %+v, want [0,4] \"foobar\"", got)
		}
		if got := projection.diagnostics[3].Suggestions; len(got) != 1 || got[0].MessageId != "good" || len(got[0].Fixes) != 1 || !reflect.DeepEqual(got[0].Fixes[0], api.Fix{StartPos: 0, EndPos: 4, Text: "foobar"}) {
			t.Fatalf("mixed suggestions = %+v, want only valid suggestion", got)
		}
		if got := projection.diagnostics[4].Fixes; len(got) != 0 {
			t.Fatalf("past-EOF fix = %+v, want dropped (matching ApplyRuleFixes)", got)
		}
		if projection.fixableErrorCount != 1 || projection.fixableWarningCount != 1 {
			t.Fatalf("fixable counts = (%d, %d), want (1, 1)",
				projection.fixableErrorCount, projection.fixableWarningCount)
		}
	})

	t.Run("stable tie-breaking for 13 alternating insertions and U+FFFD gap preservation", func(t *testing.T) {
		alternating := []rule.RuleFix{
			{Range: core.NewTextRange(0, 0), Text: "0,"}, {Range: core.NewTextRange(2, 2), Text: "1,"},
			{Range: core.NewTextRange(0, 0), Text: "2,"}, {Range: core.NewTextRange(2, 2), Text: "3,"},
			{Range: core.NewTextRange(0, 0), Text: "4,"}, {Range: core.NewTextRange(2, 2), Text: "5,"},
			{Range: core.NewTextRange(0, 0), Text: "6,"}, {Range: core.NewTextRange(2, 2), Text: "7,"},
			{Range: core.NewTextRange(0, 0), Text: "8,"}, {Range: core.NewTextRange(2, 2), Text: "9,"},
			{Range: core.NewTextRange(0, 0), Text: "10,"}, {Range: core.NewTextRange(2, 2), Text: "11,"},
			{Range: core.NewTextRange(0, 0), Text: "12,"},
		}
		replacementChar := string(unicode.ReplacementChar)
		textWithReplacement := "😀a" + replacementChar + "b"
		replacementGapFixes := []rule.RuleFix{
			{Range: core.NewTextRange(4, 5), Text: "X"},
			{Range: core.NewTextRange(8, 9), Text: "Y"},
		}
		projection := projectLintDiagnostics([]rule.RuleDiagnostic{
			{
				RuleName:   "test/stable-order",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "a.ts",
				SourceFile: diagnosticProjectionSource{text: "ab"},
				Range:      core.NewTextRange(0, 2),
				Severity:   rule.SeverityError,
				FixesPtr:   &alternating,
			},
			{
				RuleName:   "test/replacement-gap",
				Message:    rule.RuleMessage{Id: "msg", Description: "msg"},
				FilePath:   "b.ts",
				SourceFile: diagnosticProjectionSource{text: textWithReplacement},
				Range:      core.NewTextRange(4, 9),
				Severity:   rule.SeverityError,
				FixesPtr:   &replacementGapFixes,
			},
		})

		gotStable := projection.diagnostics[0].Fixes
		wantStable := []api.Fix{{StartPos: 0, EndPos: 2, Text: "0,2,4,6,8,10,12,ab1,3,5,7,9,11,"}}
		if !reflect.DeepEqual(gotStable, wantStable) {
			t.Fatalf("stable 13-insertion fix = %+v, want %+v", gotStable, wantStable)
		}

		gotGap := projection.diagnostics[1].Fixes
		wantGap := []api.Fix{{
			StartPos: 2,
			EndPos:   5,
			Text:     "X" + replacementChar + "Y",
		}}
		if !reflect.DeepEqual(gotGap, wantGap) {
			t.Fatalf("U+FFFD gap fix = %+v, want %+v", gotGap, wantGap)
		}
	})

	t.Run("UTF-16 offsets match direct byteOffsetToUTF16 across many multi-byte gaps", func(t *testing.T) {
		var buf strings.Builder
		buf.WriteString("// 😀\n")
		fixes := make([]rule.RuleFix, 0, 200)
		for i := range 200 {
			if i > 0 {
				if i%5 == 0 {
					buf.WriteString("/* 😀 */ ")
				} else {
					buf.WriteString(", ")
				}
			}
			pos := buf.Len()
			buf.WriteString("a")
			fixes = append(fixes, rule.RuleFix{
				Range: core.NewTextRange(pos, pos+1),
				Text:  "type a",
			})
		}
		text := buf.String()
		got := projectLintFixes(text, fixes)
		if len(got) != 1 {
			t.Fatalf("len(got) = %d, want 1", len(got))
		}
		fix := got[0]
		if fix.StartPos != byteOffsetToUTF16(text, fixes[0].Range.Pos()) ||
			fix.EndPos != byteOffsetToUTF16(text, fixes[len(fixes)-1].Range.End()) {
			t.Fatalf("outer range = [%d,%d), want [%d,%d)",
				fix.StartPos, fix.EndPos,
				byteOffsetToUTF16(text, fixes[0].Range.Pos()),
				byteOffsetToUTF16(text, fixes[len(fixes)-1].Range.End()))
		}
	})
}

func TestHandleLint_MergesMultiEditFixFromUTF16LEFile(t *testing.T) {
	root := t.TempDir()
	// Include a non-BMP emoji before the fix site so byte offsets and UTF-16
	// code-unit offsets diverge (4 UTF-8 bytes vs 2 UTF-16 code units), and
	// a parenthesized comment between the two edits of `no-extra-bind` so the
	// merged fix copies a real non-empty multi-byte untouched gap.
	const source = "// 😀\nconst f = ((function () { return 1; }).bind /* café 😀 */)(this);\n"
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
	if fix.Text != " /* café 😀 */)" {
		t.Fatalf("fix.Text = %q, want non-empty gap %q", fix.Text, " /* café 😀 */)")
	}
	sourceUTF16 := utf16.Encode([]rune(source))
	applied := string(utf16.Decode(sourceUTF16[:fix.StartPos])) + fix.Text + string(utf16.Decode(sourceUTF16[fix.EndPos:]))
	const want = "// 😀\nconst f = ((function () { return 1; }) /* café 😀 */);\n"
	if applied != want {
		t.Fatalf("applied merged fix = %q, want %q (fix=%+v)", applied, want, fix)
	}
}

func TestHandleLint_DeterministicFileContentsPrecedenceOnCollidingPaths(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	slashPath := root + "/src/case.ts"
	backslashPath := root + `/src\case.ts`
	replacementChar := string(unicode.ReplacementChar)

	codeA := `[undefined].map(function (v = "A" /* . */) { return v; })[0];` + "\n"
	otherZ := `[undefined].map(function (v = "Z" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"

	for attempt := range 10 {
		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            []string{slashPath},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           json.RawMessage(`[{"rules":{"prefer-arrow-callback":"error"}}]`),
			FileContents: map[string]string{
				slashPath:     codeA,
				backslashPath: otherZ,
			},
		}, nil)
		if err != nil {
			t.Fatalf("attempt %d HandleLintWithContext: %v", attempt, err)
		}
		if len(response.Diagnostics) != 1 || len(response.Diagnostics[0].Fixes) != 1 {
			t.Fatalf("attempt %d diagnostics = %+v, want 1 fix", attempt, response.Diagnostics)
		}
		fix := response.Diagnostics[0].Fixes[0]
		if !strings.Contains(fix.Text, `"A"`) || strings.Contains(fix.Text, `"Z"`) {
			t.Fatalf("attempt %d fix.Text = %q, expected explicit target buffer A", attempt, fix.Text)
		}
	}
}

func TestHandleLint_BatchRequestedSymlinksPromoteSelectedTargetBuffer(t *testing.T) {
	cases := []struct {
		name           string
		globalIgnores  string
		wantLintedFile string
		wantHasDebug   bool
		wantFixedText  string
	}{
		{
			name:           "two requested symlinks without ignores keep selected first alias",
			wantLintedFile: "a.ts",
			wantHasDebug:   false,
			wantFixedText:  "let value = \"A\";\n",
		},
		{
			name:           "ignoring second symlink keeps first alias buffer",
			globalIgnores:  `{"ignores":["z.ts"]},`,
			wantLintedFile: "a.ts",
			wantHasDebug:   false,
			wantFixedText:  "let value = \"A\";\n",
		},
		{
			name:           "ignoring first symlink promotes second alias buffer",
			globalIgnores:  `{"ignores":["a.ts"]},`,
			wantLintedFile: "z.ts",
			wantHasDebug:   true,
			wantFixedText:  "let value = \"Z\"; debugger;\n",
		},
	}

	for _, tc := range cases {
		for _, fix := range []bool{false, true} {
			mode := "lint"
			if fix {
				mode = "fix"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				realPath := filepath.Join(root, "real.ts")
				aPath := filepath.Join(root, "a.ts")
				zPath := filepath.Join(root, "z.ts")
				writeProgramTestFiles(t, root, map[string]string{
					"real.ts":       "export const disk = 0;\n",
					"tsconfig.json": `{"compilerOptions":{"target":"ES2022"},"files":["real.ts"]}`,
				})
				if err := os.Symlink(realPath, aPath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				if err := os.Symlink(realPath, zPath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}

				config := json.RawMessage(`[` + tc.globalIgnores + `{
					"files":["**/*.ts"],
					"plugins":["@typescript-eslint"],
					"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
					"rules":{
						"no-var":"error",
						"no-debugger":"error",
						"@typescript-eslint/no-floating-promises":"error"
					}
				}]`)

				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Files:            []string{aPath, zPath},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents: map[string]string{
						aPath: "var value = \"A\";\n",
						zPath: "var value = \"Z\"; debugger;\n",
					},
					Fix: fix,
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				if !reflect.DeepEqual(response.LintedFiles, []string{tc.wantLintedFile}) {
					t.Fatalf("LintedFiles = %v, want [%q]", response.LintedFiles, tc.wantLintedFile)
				}
				sawDebug := false
				for _, diag := range response.Diagnostics {
					if diag.FilePath != tc.wantLintedFile {
						t.Fatalf("diagnostic path = %q, want %q (%+v)", diag.FilePath, tc.wantLintedFile, diag)
					}
					if diag.RuleName == "no-debugger" {
						sawDebug = true
					}
				}
				if sawDebug != tc.wantHasDebug {
					t.Fatalf("saw no-debugger = %v, want %v (diagnostics=%+v)", sawDebug, tc.wantHasDebug, response.Diagnostics)
				}
				if fix {
					if got := response.Output[tc.wantLintedFile]; got != tc.wantFixedText || len(response.Output) != 1 {
						t.Fatalf("Output = %v, want {%q: %q}", response.Output, tc.wantLintedFile, tc.wantFixedText)
					}
				}
			})
		}
	}
}

func TestHandleLint_DeterministicGeneratedAliasTieBreaker(t *testing.T) {
	root := t.TempDir()
	realPath := filepath.Join(root, "real.ts")
	aPath := filepath.Join(root, "a.ts")
	zPath := filepath.Join(root, "z.ts")
	writeProgramTestFiles(t, root, map[string]string{
		"real.ts": `[undefined].map(function (v = "disk") { return v; })[0];` + "\n",
	})
	if err := os.Symlink(realPath, aPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(realPath, zPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	const replacementChar = string(unicode.ReplacementChar)
	codeA := `[undefined].map(function (v = "A" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"
	codeZ := `[undefined].map(function (v = "Z" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"
	config := json.RawMessage(`[{"rules":{"prefer-arrow-callback":"error"}}]`)

	for attempt := range 24 {
		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Patterns:         []string{"real.ts"},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           config,
			FileContents: map[string]string{
				aPath: codeA,
				zPath: codeZ,
			},
		}, nil)
		if err != nil {
			t.Fatalf("attempt %d HandleLintWithContext: %v", attempt, err)
		}
		if len(response.Diagnostics) != 1 || len(response.Diagnostics[0].Fixes) != 1 {
			t.Fatalf("attempt %d diagnostics = %+v, want 1 fix", attempt, response.Diagnostics)
		}
		fix := response.Diagnostics[0].Fixes[0]
		if !strings.Contains(fix.Text, `"A"`) {
			t.Fatalf("attempt %d fix text = %q, want deterministic \"A\" tie-breaker", attempt, fix.Text)
		}
	}
}

func TestHandleLint_SelectedTargetOverridesSymlinkedDirSiblingOverlay(t *testing.T) {
	base := t.TempDir()
	actualDir := filepath.Join(base, "actual")
	workDir := filepath.Join(base, "work")
	if err := os.MkdirAll(actualDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeProgramTestFiles(t, actualDir, map[string]string{
		"real.ts":       `[undefined].map(function (v = "disk") { return v; })[0];` + "\n",
		"tsconfig.json": `{"compilerOptions":{"target":"ES2022"},"files":["sibling.ts"]}`,
	})
	actualRealPath := filepath.Join(actualDir, "real.ts")
	actualSiblingPath := filepath.Join(actualDir, "sibling.ts")
	if err := os.Symlink(actualRealPath, actualSiblingPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(actualDir, workDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	const replacementChar = string(unicode.ReplacementChar)
	workRealPath := filepath.Join(workDir, "real.ts")
	codeA := `[undefined].map(function (v = "A" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"
	staleS := `[undefined].map(function (v = "S" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"prefer-arrow-callback":"error",
			"@typescript-eslint/no-floating-promises":"error"
		}
	}]`)

	for _, fixMode := range []bool{false, true} {
		name := "lint"
		if fixMode {
			name = "fix"
		}
		t.Run(name, func(t *testing.T) {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{workRealPath},
				WorkingDirectory: workDir,
				ConfigDirectory:  workDir,
				Config:           config,
				FileContents: map[string]string{
					workRealPath:      codeA,
					actualSiblingPath: staleS,
				},
				Fix: fixMode,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if !reflect.DeepEqual(response.LintedFiles, []string{"real.ts"}) {
				t.Fatalf("LintedFiles = %v, want [\"real.ts\"]", response.LintedFiles)
			}
			if fixMode {
				wantOutput := `[undefined].map((v = "A" /* ` + replacementChar + ` */) => { return v; })[0];` + "\n"
				if got := response.Output["real.ts"]; got != wantOutput {
					t.Fatalf("Output = %v, want %q", response.Output, wantOutput)
				}
				if len(response.Diagnostics) != 0 {
					t.Fatalf("remaining diagnostics after fix = %+v, want none", response.Diagnostics)
				}
				return
			}
			if len(response.Diagnostics) != 1 || len(response.Diagnostics[0].Fixes) != 1 {
				t.Fatalf("diagnostics = %+v, want 1 fix", response.Diagnostics)
			}
			fix := response.Diagnostics[0].Fixes[0]
			if !strings.Contains(fix.Text, `"A"`) {
				t.Fatalf("fix text = %q, want caller buffer \"A\" instead of stale sibling overlay", fix.Text)
			}
		})
	}
}

func TestHandleLint_SelectedUnsavedTargetOverridesOtherSymlinkedDirOverlay(t *testing.T) {
	base := t.TempDir()
	actualDir := filepath.Join(base, "actual")
	workDir := filepath.Join(base, "work")
	altDir := filepath.Join(base, "alt")
	if err := os.MkdirAll(actualDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeProgramTestFiles(t, actualDir, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"target":"ES2022"},"files":["../alt/unsaved.ts"]}`,
	})
	if err := os.Symlink(actualDir, workDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(actualDir, altDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	const replacementChar = string(unicode.ReplacementChar)
	workUnsavedPath := filepath.Join(workDir, "unsaved.ts")
	altUnsavedPath := filepath.Join(altDir, "unsaved.ts")
	codeA := `[undefined].map(function (v = "A" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"
	staleS := `[undefined].map(function (v = "S" /* ` + replacementChar + ` */) { return v; })[0];` + "\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"prefer-arrow-callback":"error",
			"@typescript-eslint/no-floating-promises":"error"
		}
	}]`)

	for _, fixMode := range []bool{false, true} {
		name := "lint"
		if fixMode {
			name = "fix"
		}
		t.Run(name, func(t *testing.T) {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{workUnsavedPath},
				WorkingDirectory: workDir,
				ConfigDirectory:  workDir,
				Config:           config,
				FileContents: map[string]string{
					workUnsavedPath: codeA,
					altUnsavedPath:  staleS,
				},
				Fix: fixMode,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if !reflect.DeepEqual(response.LintedFiles, []string{"unsaved.ts"}) {
				t.Fatalf("LintedFiles = %v, want [\"unsaved.ts\"]", response.LintedFiles)
			}
			if fixMode {
				wantOutput := `[undefined].map((v = "A" /* ` + replacementChar + ` */) => { return v; })[0];` + "\n"
				if got := response.Output["unsaved.ts"]; got != wantOutput {
					t.Fatalf("Output = %v, want %q", response.Output, wantOutput)
				}
				if len(response.Diagnostics) != 0 {
					t.Fatalf("remaining diagnostics after fix = %+v, want none", response.Diagnostics)
				}
				return
			}
			if len(response.Diagnostics) != 1 || len(response.Diagnostics[0].Fixes) != 1 {
				t.Fatalf("diagnostics = %+v, want 1 fix", response.Diagnostics)
			}
			fix := response.Diagnostics[0].Fixes[0]
			if !strings.Contains(fix.Text, `"A"`) {
				t.Fatalf("fix text = %q, want caller buffer \"A\"", fix.Text)
			}
		})
	}
}

func TestHandleLint_UnsavedTargetBasenameDoesNotRewriteUnrelatedSymlinkedImport(t *testing.T) {
	root := t.TempDir()
	workspacePkgDir := filepath.Join(root, "workspace", "pkg")
	nodeModulesDir := filepath.Join(root, "node_modules")
	if err := os.MkdirAll(workspacePkgDir, 0o755); err != nil {
		t.Fatalf("MkdirAll workspace/pkg: %v", err)
	}
	if err := os.MkdirAll(nodeModulesDir, 0o755); err != nil {
		t.Fatalf("MkdirAll node_modules: %v", err)
	}
	writeProgramTestFiles(t, root, map[string]string{
		"tsconfig.json":              `{"compilerOptions":{"target":"ES2022","module":"CommonJS","moduleResolution":"Node","strict":true},"include":["**/*.ts"]}`,
		"workspace/pkg/package.json": `{"name":"test-pkg","types":"index.ts"}`,
		"workspace/shared.ts":        "export declare const v: { flag: number };\n",
		"node_modules/shared.ts":     "export declare const v: any;\n",
	})
	testPkgLink := filepath.Join(nodeModulesDir, "test-pkg")
	if err := os.Symlink(workspacePkgDir, testPkgLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	source := "import { v } from \"test-pkg\";\nvoid v.flag;\n"
	virtualPkgIndex := filepath.Join(testPkgLink, "index.ts")
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{"@typescript-eslint/no-unsafe-member-access":"error"}
	}]`)

	runCase := func(t *testing.T, targetPath string) {
		t.Helper()
		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            []string{targetPath},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           config,
			FileContents: map[string]string{
				targetPath:      source,
				virtualPkgIndex: "export { v } from \"../shared\";\n",
			},
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext(%s): %v", targetPath, err)
		}
		found := false
		for _, diag := range response.Diagnostics {
			if diag.RuleName == "@typescript-eslint/no-unsafe-member-access" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("diagnostics for %s = %+v, want @typescript-eslint/no-unsafe-member-access", targetPath, response.Diagnostics)
		}
	}

	t.Run("unsaved entry.ts", func(t *testing.T) {
		runCase(t, filepath.Join(root, "entry.ts"))
	})
	t.Run("unsaved index.ts", func(t *testing.T) {
		runCase(t, filepath.Join(root, "index.ts"))
	})
	t.Run("saved index.ts", func(t *testing.T) {
		savedIndex := filepath.Join(root, "index.ts")
		if err := os.WriteFile(savedIndex, []byte(source), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		runCase(t, savedIndex)
	})
}

func TestHandleLint_AutofixWildcardCaseAlias(t *testing.T) {
	if projectfs.NewCachedDiskFS().CaseSensitivity().IsCaseSensitive() {
		t.Skip("requires a case-insensitive filesystem")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeProgramTestFiles(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true},"include":["*.ts"]}`,
		"entry.ts":      "export const disk = 1;\n",
	})
	req := api.LintRequest{
		WorkingDirectory: root, ConfigDirectory: root,
		Patterns: []string{"entry.ts"},
		Config: json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
			"rules":{"no-var":"error","no-debugger":"error","@typescript-eslint/no-unnecessary-condition":"error"}
		}]`),
		FileContents: map[string]string{
			"entry.ts": "var chosen = 1; export {chosen};\n",
			"Entry.ts": "var other = 2; debugger; export {other};\n",
		},
	}
	for _, fix := range []bool{false, true} {
		req.Fix = fix
		res, err := (&Handler{}).HandleLint(req)
		if err != nil {
			t.Fatal(err)
		}
		if !fix {
			if len(res.Diagnostics) != 1 || res.Diagnostics[0].RuleName != "no-var" {
				t.Fatalf("unexpected diagnostics for entry.ts: %+v", res.Diagnostics)
			}
		} else if len(res.Diagnostics) != 0 || len(res.Output) != 1 || res.Output["entry.ts"] != "let chosen = 1; export {chosen};\n" {
			t.Fatalf("wrong buffer after fixing entry.ts: diagnostics=%+v output=%v", res.Diagnostics, res.Output)
		}
	}
}

func TestHandleLint_CaseOnlyPathDifferenceSelectsCallerBuffer(t *testing.T) {
	if projectfs.NewCachedDiskFS().CaseSensitivity().IsCaseSensitive() {
		t.Skip("requires a case-insensitive filesystem")
	}

	type direction struct {
		name         string
		targetRel    string
		overlayRel   string
		tsconfigFile string
	}
	directions := []direction{
		{
			name:         "lowercase target vs capitalized overlay",
			targetRel:    "src/index.ts",
			overlayRel:   "src/Index.ts",
			tsconfigFile: "src/Index.ts",
		},
		{
			name:         "capitalized target vs lowercase overlay",
			targetRel:    "src/Index.ts",
			overlayRel:   "src/index.ts",
			tsconfigFile: "src/index.ts",
		},
	}

	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"no-debugger":"error",
			"prefer-arrow-callback":"error",
			"@typescript-eslint/no-floating-promises":"error"
		}
	}]`)

	for _, dir := range directions {
		for _, saved := range []bool{false, true} {
			mode := "unsaved"
			if saved {
				mode = "saved"
			}
			t.Run(dir.name+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				srcDir := filepath.Join(root, "src")
				if err := os.MkdirAll(srcDir, 0o755); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				writeProgramTestFiles(t, root, map[string]string{
					"tsconfig.json": fmt.Sprintf(`{"compilerOptions":{"strict":true},"files":[%q]}`, dir.tsconfigFile),
				})
				targetPath := filepath.Join(root, filepath.FromSlash(dir.targetRel))
				overlayPath := filepath.Join(root, filepath.FromSlash(dir.overlayRel))
				if saved {
					if err := os.WriteFile(targetPath, []byte("export const disk = 0;\n"), 0o644); err != nil {
						t.Fatalf("WriteFile: %v", err)
					}
				}

				// 1. Caller has debugger, overlay has void 0 -> must report no-debugger.
				resp1, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Files:            []string{targetPath},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents: map[string]string{
						targetPath:  "debugger;\n",
						overlayPath: "void 0;\n",
					},
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext (caller debugger): %v", err)
				}
				hasDebugger := false
				for _, d := range resp1.Diagnostics {
					if d.RuleName == "no-debugger" {
						hasDebugger = true
					}
				}
				if !hasDebugger {
					t.Fatalf("diagnostics = %+v, want no-debugger from caller buffer", resp1.Diagnostics)
				}

				// 2. Caller has void 0, overlay has debugger -> must NOT report no-debugger.
				resp2, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Files:            []string{targetPath},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents: map[string]string{
						targetPath:  "void 0;\n",
						overlayPath: "debugger;\n",
					},
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext (caller void 0): %v", err)
				}
				if len(resp2.Diagnostics) != 0 {
					t.Fatalf("diagnostics = %+v, want none for caller void 0", resp2.Diagnostics)
				}

				// 3. prefer-arrow-callback lint + fix must preserve caller "A", never overlay "S".
				codeA := `[undefined].map(function (v = "A") { return v; })[0];` + "\n"
				codeS := `[undefined].map(function (v = "S") { return v; })[0];` + "\n"
				for _, fixMode := range []bool{false, true} {
					resp3, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
						Files:            []string{targetPath},
						WorkingDirectory: root,
						ConfigDirectory:  root,
						Config:           config,
						FileContents: map[string]string{
							targetPath:  codeA,
							overlayPath: codeS,
						},
						Fix: fixMode,
					}, nil)
					if err != nil {
						t.Fatalf("HandleLintWithContext (fix=%v): %v", fixMode, err)
					}
					if fixMode {
						want := `[undefined].map((v = "A") => { return v; })[0];` + "\n"
						if got := resp3.Output[dir.targetRel]; got != want {
							t.Fatalf("Output = %v, want %q", resp3.Output, want)
						}
					} else {
						if len(resp3.Diagnostics) != 1 || len(resp3.Diagnostics[0].Fixes) != 1 {
							t.Fatalf("diagnostics = %+v, want 1 fix", resp3.Diagnostics)
						}
						if !strings.Contains(resp3.Diagnostics[0].Fixes[0].Text, `"A"`) {
							t.Fatalf("fix text = %q, want \"A\"", resp3.Diagnostics[0].Fixes[0].Text)
						}
					}
				}
			})
		}
	}
}

func TestHandleLint_OverlappingCanonicalFilesPreserveEachTargetsBuffer(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.ts")
	bPath := filepath.Join(root, "b.ts")
	cPath := filepath.Join(root, "c.ts")
	writeProgramTestFiles(t, root, map[string]string{
		"a.ts": "export const diskA = 1;\n",
		"b.ts": "export const diskB = 1;\n",
		"c.ts": "export const diskC = 1;\n",
	})

	config := json.RawMessage(`[{"rules":{"no-var":"error","no-debugger":"error"}}]`)
	for _, fixMode := range []bool{false, true} {
		mode := "lint"
		if fixMode {
			mode = "fix"
		}
		t.Run(mode, func(t *testing.T) {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{aPath, bPath},
				CanonicalFiles:   []string{bPath, cPath},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					aPath: "var first = \"A\";\n",
					bPath: "var second = \"B\"; debugger;\n",
				},
				Fix: fixMode,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if !reflect.DeepEqual(response.LintedFiles, []string{"a.ts", "b.ts"}) {
				t.Fatalf("LintedFiles = %v, want [\"a.ts\", \"b.ts\"]", response.LintedFiles)
			}
			hasBDebugger := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "b.ts" && diag.RuleName == "no-debugger" {
					hasBDebugger = true
				}
			}
			if !hasBDebugger {
				t.Fatalf("diagnostics = %+v, want no-debugger on b.ts", response.Diagnostics)
			}
			if fixMode {
				if got := response.Output["a.ts"]; got != "let first = \"A\";\n" {
					t.Fatalf("Output[a.ts] = %q, want %q", got, "let first = \"A\";\n")
				}
				if got := response.Output["b.ts"]; got != "let second = \"B\"; debugger;\n" {
					t.Fatalf("Output[b.ts] = %q, want %q", got, "let second = \"B\"; debugger;\n")
				}
			}
		})
	}
}

func TestHandleLint_OverlappingCanonicalFilesMixedProjectAndUnbound(t *testing.T) {
	root := t.TempDir()
	zPath := filepath.Join(root, "z.ts")
	aPath := filepath.Join(root, "a.ts")
	cPath := filepath.Join(root, "c.ts")
	writeProgramTestFiles(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["z.ts"]}`,
		"z.ts":          "export const z = 0;\n",
		"a.ts":          "export const a = 0;\n",
		"c.ts":          "export const c = 0;\n",
	})

	config := json.RawMessage(`[{"files":["**/*.ts"],"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}}}]`)
	for _, fixMode := range []bool{false, true} {
		mode := "lint"
		if fixMode {
			mode = "fix"
		}
		t.Run(mode, func(t *testing.T) {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:          []string{zPath, aPath},
				CanonicalFiles: []string{aPath, cPath},
				FileContents: map[string]string{
					zPath: "export const z = 1;\n",
					aPath: "export const a = ;\n",
				},
				WorkingDirectory:          root,
				ConfigDirectory:           root,
				Config:                    config,
				Fix:                       fixMode,
				IncludeEncodedSourceFiles: true,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext(%s): %v", mode, err)
			}
			if !reflect.DeepEqual(response.LintedFiles, []string{"a.ts", "z.ts"}) {
				t.Fatalf("LintedFiles = %v, want [\"a.ts\", \"z.ts\"]", response.LintedFiles)
			}
			if len(response.EncodedSourceFiles["a.ts"]) == 0 || len(response.EncodedSourceFiles["z.ts"]) == 0 {
				t.Fatalf("EncodedSourceFiles keys = %v, want non-empty ASTs for a.ts and z.ts", slices.Collect(maps.Keys(response.EncodedSourceFiles)))
			}
			hasSyntaxOnA := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "a.ts" {
					hasSyntaxOnA = true
				}
			}
			if !hasSyntaxOnA {
				t.Fatalf("diagnostics = %+v, want syntax diagnostic on a.ts", response.Diagnostics)
			}
		})
	}
}

func TestHandleLint_OverlappingCanonicalFilesDiskSecondTargetUnderSymlinkedDir(t *testing.T) {
	base := t.TempDir()
	actualDir := filepath.Join(base, "actual")
	workDir := filepath.Join(base, "work")
	if err := os.MkdirAll(actualDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeProgramTestFiles(t, actualDir, map[string]string{
		"a.ts": "export const diskA = 1;\n",
		"b.ts": "export const diskB = 1;\n",
		"c.ts": "var second = \"B\"; debugger;\n",
	})
	if err := os.Symlink(actualDir, workDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	workA := filepath.Join(workDir, "a.ts")
	workB := filepath.Join(workDir, "b.ts")
	actualB := filepath.Join(actualDir, "b.ts")
	actualC := filepath.Join(actualDir, "c.ts")
	config := json.RawMessage(`[{"rules":{"no-var":"error","no-debugger":"error"}}]`)

	for _, fixMode := range []bool{false, true} {
		mode := "lint"
		if fixMode {
			mode = "fix"
		}
		t.Run(mode, func(t *testing.T) {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{workA, workB},
				CanonicalFiles:   []string{actualB, actualC},
				WorkingDirectory: workDir,
				ConfigDirectory:  workDir,
				Config:           config,
				FileContents: map[string]string{
					workA: "var first = \"A\";\n",
				},
				Fix: fixMode,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if !reflect.DeepEqual(response.LintedFiles, []string{"a.ts", "b.ts"}) {
				t.Fatalf("LintedFiles = %v, want [\"a.ts\", \"b.ts\"]", response.LintedFiles)
			}
			hasBDebugger := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "b.ts" && diag.RuleName == "no-debugger" {
					hasBDebugger = true
				}
			}
			if !hasBDebugger {
				t.Fatalf("diagnostics = %+v, want no-debugger on disk target b.ts", response.Diagnostics)
			}
			if fixMode {
				if got := response.Output["a.ts"]; got != "let first = \"A\";\n" {
					t.Fatalf("Output[a.ts] = %q, want %q", got, "let first = \"A\";\n")
				}
				if got := response.Output["b.ts"]; got != "let second = \"B\"; debugger;\n" {
					t.Fatalf("Output[b.ts] = %q, want %q", got, "let second = \"B\"; debugger;\n")
				}
			}
		})
	}
}

func TestHandleLint_BatchPreservesSymlinkedBufferForSecondTarget(t *testing.T) {
	for _, diskExists := range []bool{true, false} {
		diskMode := "with_disk_file"
		if !diskExists {
			diskMode = "virtual_only"
		}
		for _, fixMode := range []bool{false, true} {
			mode := "lint"
			if fixMode {
				mode = "fix"
			}
			t.Run(diskMode+"/"+mode, func(t *testing.T) {
				base := t.TempDir()
				srcDir := filepath.Join(base, "src")
				linkDir := filepath.Join(base, "link")
				if err := os.MkdirAll(srcDir, 0o755); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				if diskExists {
					writeProgramTestFiles(t, srcDir, map[string]string{
						"item.ts": "var item = \"DISK\";\n",
					})
				}
				if err := os.Symlink(srcDir, linkDir); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}

				mainPath := filepath.Join(base, "main.ts")
				srcItem := filepath.Join(srcDir, "item.ts")
				linkItem := filepath.Join(linkDir, "item.ts")
				config := json.RawMessage(`[{"rules":{"no-var":"error","no-debugger":"error"}}]`)

				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Files:            []string{mainPath, srcItem},
					WorkingDirectory: base,
					ConfigDirectory:  base,
					Config:           config,
					FileContents: map[string]string{
						mainPath: "export const ok = 1;\n",
						linkItem: "var item = \"VIRTUAL\"; debugger;\n",
					},
					Fix: fixMode,
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				if !reflect.DeepEqual(response.LintedFiles, []string{"main.ts", "src/item.ts"}) {
					t.Fatalf("LintedFiles = %v, want [\"main.ts\", \"src/item.ts\"]", response.LintedFiles)
				}
				hasItemDebugger := false
				for _, diag := range response.Diagnostics {
					if diag.FilePath == "src/item.ts" && diag.RuleName == "no-debugger" {
						hasItemDebugger = true
					}
				}
				if !hasItemDebugger {
					t.Fatalf("diagnostics = %+v, want no-debugger from link/item.ts buffer", response.Diagnostics)
				}
				if fixMode {
					want := "let item = \"VIRTUAL\"; debugger;\n"
					if got := response.Output["src/item.ts"]; got != want {
						t.Fatalf("Output[src/item.ts] = %q, want %q", got, want)
					}
				}
			})
		}
	}
}

func TestHandleLint_FrozenCanonicalTargetIgnoresRedirectedAliasBuffer(t *testing.T) {
	for _, batchMode := range []string{"multi_target", "single_target"} {
		for _, bufferKeyKind := range []string{"replacement", "alias"} {
			for _, fixMode := range []bool{false, true} {
				mode := "lint"
				if fixMode {
					mode = "fix"
				}
				t.Run(batchMode+"/"+bufferKeyKind+"/"+mode, func(t *testing.T) {
					base := t.TempDir()
					srcDir := filepath.Join(base, "src")
					aliasDir := filepath.Join(base, "alias")
					if err := os.MkdirAll(srcDir, 0o755); err != nil {
						t.Fatalf("MkdirAll: %v", err)
					}
					originalPath := filepath.Join(base, "original.ts")
					replacementPath := filepath.Join(base, "replacement.ts")
					mainPath := filepath.Join(base, "main.ts")
					srcItem := filepath.Join(srcDir, "item.ts")
					aliasItem := filepath.Join(aliasDir, "item.ts")

					writeProgramTestFiles(t, base, map[string]string{
						"original.ts":    "var item = \"FROZEN\"; debugger;\n",
						"replacement.ts": "var item = \"REPLACEMENT_DISK\";\n",
					})
					if err := os.Symlink(srcDir, aliasDir); err != nil {
						t.Skipf("symlink unavailable: %v", err)
					}
					if err := os.Symlink(originalPath, srcItem); err != nil {
						t.Skipf("file symlink unavailable: %v", err)
					}
					frozenOriginal, err := filepath.EvalSymlinks(srcItem)
					if err != nil {
						t.Fatalf("EvalSymlinks(srcItem): %v", err)
					}
					// Redirect src/item.ts on disk to replacement.ts after capturing
					// the frozen canonical path (original.ts).
					if err := os.Remove(srcItem); err != nil {
						t.Fatalf("Remove(srcItem): %v", err)
					}
					if err := os.Symlink(replacementPath, srcItem); err != nil {
						t.Fatalf("Symlink(replacement -> srcItem): %v", err)
					}

					fileContents := map[string]string{}
					var files, canonicalFiles []string
					if batchMode == "multi_target" {
						files = []string{mainPath, srcItem}
						canonicalFiles = []string{mainPath, frozenOriginal}
						fileContents[mainPath] = "export const ok = 1;\n"
					} else {
						files = []string{srcItem}
						canonicalFiles = []string{frozenOriginal}
					}
					if bufferKeyKind == "replacement" {
						fileContents[replacementPath] = "var item = \"CURRENT_BUFFER\";\n"
					} else {
						fileContents[aliasItem] = "var item = \"CURRENT_BUFFER\";\n"
					}

					config := json.RawMessage(`[{"rules":{"no-var":"error","no-debugger":"error"}}]`)
					response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
						Files:            files,
						CanonicalFiles:   canonicalFiles,
						WorkingDirectory: base,
						ConfigDirectory:  base,
						Config:           config,
						FileContents:     fileContents,
						Fix:              fixMode,
					}, nil)
					if err != nil {
						t.Fatalf("HandleLintWithContext: %v", err)
					}

					hasDebugger := false
					for _, diag := range response.Diagnostics {
						if diag.FilePath == "src/item.ts" && diag.RuleName == "no-debugger" {
							hasDebugger = true
						}
					}
					if !hasDebugger {
						t.Fatalf("diagnostics = %+v, want no-debugger from frozen original.ts", response.Diagnostics)
					}
					if fixMode {
						want := "let item = \"FROZEN\"; debugger;\n"
						if got := response.Output["src/item.ts"]; got != want {
							t.Fatalf("Output[src/item.ts] = %q, want %q", got, want)
						}
					}
				})
			}
		}
	}
}

func TestHandleLint_UnicodeEquivalentPathsPreserveTypeAwareDiagnostics(t *testing.T) {
	// Only run normalization-insensitive assertions when the host filesystem
	// treats NFC and NFD as the same on-disk file (e.g. macOS).
	probeDir := t.TempDir()
	probeNFC := filepath.Join(probeDir, "caf\u00e9.ts")
	probeNFD := filepath.Join(probeDir, "cafe\u0301.ts")
	if err := os.WriteFile(probeNFC, []byte("export {};\n"), 0o644); err != nil {
		t.Fatalf("WriteFile probe: %v", err)
	}
	infoNFC, errNFC := os.Stat(probeNFC)
	infoNFD, errNFD := os.Stat(probeNFD)
	if errNFC != nil || errNFD != nil || !os.SameFile(infoNFC, infoNFD) {
		t.Skip("host filesystem distinguishes NFC and NFD directory entries")
	}

	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"no-debugger":"error",
			"@typescript-eslint/no-floating-promises":"error"
		}
	}]`)

	for _, tc := range []struct {
		name      string
		storedRel string
		reqRel    string
	}{
		{
			name:      "filename NFD requests NFC disk file",
			storedRel: "caf\u00e9.ts",
			reqRel:    "cafe\u0301.ts",
		},
		{
			name:      "filename NFC requests NFD tsconfig entry",
			storedRel: "cafe\u0301.ts",
			reqRel:    "caf\u00e9.ts",
		},
		{
			name:      "directory NFD requests NFC disk directory",
			storedRel: "caf\u00e9_dir/index.ts",
			reqRel:    "cafe\u0301_dir/index.ts",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			writeProgramTestFiles(t, base, map[string]string{
				"tsconfig.json": fmt.Sprintf(`{"compilerOptions":{"target":"ES2022","strict":true},"files":[%q]}`, tc.storedRel),
				tc.storedRel:    "export {};\n",
			})

			reqPath := filepath.Join(base, filepath.FromSlash(tc.reqRel))
			canonicalPath := filepath.Join(base, filepath.FromSlash(tc.storedRel))
			if resolved, err := filepath.EvalSymlinks(canonicalPath); err == nil {
				canonicalPath = resolved
			}
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{reqPath},
				CanonicalFiles:   []string{canonicalPath},
				WorkingDirectory: base,
				ConfigDirectory:  base,
				Config:           config,
				FileContents: map[string]string{
					reqPath: "debugger;\nPromise.resolve(1);\n",
				},
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			rules := map[string]bool{}
			for _, diag := range response.Diagnostics {
				rules[diag.RuleName] = true
			}
			if !rules["no-debugger"] || !rules["@typescript-eslint/no-floating-promises"] {
				t.Fatalf("diagnostics = %+v, want both no-debugger and @typescript-eslint/no-floating-promises", response.Diagnostics)
			}
		})
	}
}

func TestHandleLint_AutofixPreservesDistinctSymlinkOverlayForUntouchedTargets(t *testing.T) {
	root := t.TempDir()
	writeProgramTestFiles(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","chosen.ts","used.ts","sibling.ts"]}`,
		"main.ts":       "import { work } from './used';\nwork();\n",
		"chosen.ts":     "export declare function work(): void;\n",
		"sibling.ts":    "var marker = 1;\nexport { marker };\n",
	})
	chosenPath := filepath.Join(root, "chosen.ts")
	usedPath := filepath.Join(root, "used.ts")
	if err := os.Symlink(chosenPath, usedPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"no-var":"error",
			"@typescript-eslint/no-floating-promises":"error"
		}
	}]`)

	for _, fixMode := range []bool{false, true} {
		mode := "lint"
		if fixMode {
			mode = "fix"
		}
		t.Run(mode, func(t *testing.T) {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{"main.ts", "chosen.ts", "sibling.ts"},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					chosenPath: "export declare function work(): void;\n",
					usedPath:   "export declare function work(): Promise<void>;\n",
				},
				Fix: fixMode,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			hasFloatingPromise := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
					hasFloatingPromise = true
				}
			}
			if !hasFloatingPromise {
				t.Fatalf("diagnostics = %+v, want @typescript-eslint/no-floating-promises on main.ts", response.Diagnostics)
			}
			if fixMode {
				wantSibling := "let marker = 1;\nexport { marker };\n"
				if got := response.Output["sibling.ts"]; got != wantSibling {
					t.Fatalf("Output[sibling.ts] = %q, want %q", got, wantSibling)
				}
			}
		})
	}
}

type realpathCounterVFS struct {
	vfs.FS
	calls atomic.Int64
}

func (f *realpathCounterVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.calls.Add(1)
	return f.FS.Realpath(path)
}

func TestProgramOverlayApplyOverrides_SkipsRealpathForUnchangedDependencies(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	if realRoot, err := filepath.EvalSymlinks(root); err == nil {
		root = tspath.NormalizePath(realRoot)
	}
	targetPath := root + "/target.ts"
	direct := make(map[string]string, 257)
	direct[targetPath] = "var x = 1;\n"
	for i := range 256 {
		depPath := fmt.Sprintf("%s/dep_%03d.ts", root, i)
		direct[depPath] = fmt.Sprintf("export const d = %d;\n", i)
	}

	diskFS := projectfs.NewCachedDiskFS()
	overlay := buildProgramOverlay(
		direct,
		[]target.File{{Path: targetPath, CanonicalPath: targetPath}},
		diskFS,
		root,
		root,
		nil,
		true,
	)

	countingFS := &realpathCounterVFS{FS: diskFS}
	roundFiles := overlay.applyOverrides(
		map[string]string{targetPath: "let x = 1;\n"},
		nil,
		nil,
		countingFS,
		diskFS,
		root,
		root,
	)
	if roundFiles[targetPath] != "let x = 1;\n" {
		t.Fatalf("roundFiles[target] = %q, want updated buffer", roundFiles[targetPath])
	}
	if roundFiles[root+"/dep_000.ts"] != "export const d = 0;\n" {
		t.Fatalf("roundFiles[dep_000] = %q, want preserved unchanged dependency", roundFiles[root+"/dep_000.ts"])
	}
	// Only the 1 changed file (plus configDirectory) may query Realpath; never
	// O(N) over the 256 unchanged dependencies.
	if calls := countingFS.calls.Load(); calls > 8 {
		t.Fatalf("applyOverrides Realpath calls = %d for 1 changed file + 256 unchanged deps, want O(1)", calls)
	}
}

func TestHandleLint_AutofixUpdatesAgreeingSymlinkOverlay(t *testing.T) {
	t.Run("multi-round fix materializes edited target through symlinked tsconfig entry", func(t *testing.T) {
		root := t.TempDir()
		initial := "var value = 1;\nexport { value };\n"
		want := "const value = 1;\nexport { value };\n"
		writeProgramTestFiles(t, root, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["used.ts"]}`,
			"real.ts":       initial,
		})
		realPath := filepath.Join(root, "real.ts")
		usedPath := filepath.Join(root, "used.ts")
		if err := os.Symlink(realPath, usedPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"rules":{"no-var":"error","prefer-const":"error"}
		}]`)

		cases := []struct {
			name string
			req  api.LintRequest
		}{
			{
				name: "patterns_alias_only",
				req: api.LintRequest{
					Patterns:         []string{"real.ts"},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents:     map[string]string{usedPath: initial},
					Fix:              true,
				},
			},
			{
				name: "files_alias_only",
				req: api.LintRequest{
					Files:            []string{realPath},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents:     map[string]string{usedPath: initial},
					Fix:              true,
				},
			},
			{
				name: "patterns_identical_buffers",
				req: api.LintRequest{
					Patterns:         []string{"real.ts"},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents: map[string]string{
						realPath: initial,
						usedPath: initial,
					},
					Fix: true,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				response, err := (&Handler{}).HandleLintWithContext(context.Background(), tc.req, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				if got := response.Output["real.ts"]; got != want {
					t.Fatalf("Output[real.ts] = %q, want %q", got, want)
				}
			})
		}
	})

	t.Run("cross-file type diagnostic observes autofix through symlinked import", func(t *testing.T) {
		root := t.TempDir()
		initial := "export let active = true;\n"
		want := "export const active = true;\n"
		writeProgramTestFiles(t, root, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","used.ts"]}`,
			"main.ts":       "import { active } from './used';\nif (active) {\n  void 0;\n}\n",
			"real.ts":       initial,
		})
		realPath := filepath.Join(root, "real.ts")
		usedPath := filepath.Join(root, "used.ts")
		if err := os.Symlink(realPath, usedPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
			"rules":{
				"prefer-const":"error",
				"@typescript-eslint/no-unnecessary-condition":"error"
			}
		}]`)

		for _, tc := range []struct {
			name     string
			contents map[string]string
		}{
			{
				name:     "alias_buffer_only",
				contents: map[string]string{usedPath: initial},
			},
			{
				name: "identical_target_and_alias_buffers",
				contents: map[string]string{
					realPath: initial,
					usedPath: initial,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Patterns:         []string{"main.ts", "real.ts"},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents:     tc.contents,
					Fix:              true,
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				if got := response.Output["real.ts"]; got != want {
					t.Fatalf("Output[real.ts] = %q, want %q", got, want)
				}
				hasUnnecessaryCondition := false
				for _, diag := range response.Diagnostics {
					if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-unnecessary-condition" {
						hasUnnecessaryCondition = true
					}
				}
				if !hasUnnecessaryCondition {
					t.Fatalf("diagnostics = %+v, want @typescript-eslint/no-unnecessary-condition on main.ts", response.Diagnostics)
				}
			})
		}
	})

	t.Run("editing target preserves distinct non-agreeing symlink buffer", func(t *testing.T) {
		root := t.TempDir()
		writeProgramTestFiles(t, root, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","chosen.ts","used.ts"]}`,
			"main.ts":       "import { work } from './used';\nwork();\n",
			"chosen.ts":     "var marker = 1;\nexport { marker };\n",
		})
		chosenPath := filepath.Join(root, "chosen.ts")
		usedPath := filepath.Join(root, "used.ts")
		if err := os.Symlink(chosenPath, usedPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
			"rules":{
				"no-var":"error",
				"@typescript-eslint/no-floating-promises":"error"
			}
		}]`)

		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Patterns:         []string{"main.ts", "chosen.ts"},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           config,
			FileContents: map[string]string{
				chosenPath: "var marker = 1;\nexport { marker };\n",
				usedPath:   "export declare function work(): Promise<void>;\n",
			},
			Fix: true,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if got, want := response.Output["chosen.ts"], "let marker = 1;\nexport { marker };\n"; got != want {
			t.Fatalf("Output[chosen.ts] = %q, want %q", got, want)
		}
		hasFloatingPromise := false
		for _, diag := range response.Diagnostics {
			if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
				hasFloatingPromise = true
			}
		}
		if !hasFloatingPromise {
			t.Fatalf("diagnostics = %+v, want @typescript-eslint/no-floating-promises on main.ts", response.Diagnostics)
		}
	})
}

func TestBuildProgramOverlay_EmptyDirectContentsZeroAllocs(t *testing.T) {
	selected := make([]target.File, 1000)
	for i := range selected {
		p := fmt.Sprintf("/repo/src/file_%04d.ts", i)
		selected[i] = target.File{Path: p, CanonicalPath: p}
	}
	diskFS := projectfs.NewCachedDiskFS()
	allocs := testing.AllocsPerRun(10, func() {
		overlay := buildProgramOverlay(nil, selected, diskFS, "/repo", "/repo", nil, false)
		if len(overlay.files) != 0 || len(overlay.protectedCanonical) != 0 {
			t.Fatal("expected empty overlay for disk-only lint")
		}
	})
	if allocs != 0 {
		t.Fatalf("buildProgramOverlay(empty) allocs = %v, want 0", allocs)
	}
}

func TestHandleLint_AutofixSymlinkRequestedWithRealPathBuffer(t *testing.T) {
	initial := "var value = 2;\nexport { value };\n"
	want := "const value = 2;\nexport { value };\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"rules":{"no-var":"error","prefer-const":"error"}
	}]`)

	for _, tc := range []struct {
		name         string
		tsconfigFile string
		diskText     string
	}{
		{
			name:         "tsconfig_lists_real_disk_matches_buffer",
			tsconfigFile: "real.ts",
			diskText:     initial,
		},
		{
			name:         "tsconfig_lists_real_disk_differs_from_buffer",
			tsconfigFile: "real.ts",
			diskText:     "export const value = 0;\n",
		},
		{
			name:         "tsconfig_lists_link_disk_matches_buffer",
			tsconfigFile: "link.ts",
			diskText:     initial,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			writeProgramTestFiles(t, root, map[string]string{
				"tsconfig.json": fmt.Sprintf(`{"compilerOptions":{"target":"ES2022","strict":true},"files":[%q]}`, tc.tsconfigFile),
				"real.ts":       tc.diskText,
			})
			realPath := filepath.Join(root, "real.ts")
			linkPath := filepath.Join(root, "link.ts")
			if err := os.Symlink(realPath, linkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			for _, mode := range []struct {
				name string
				req  api.LintRequest
			}{
				{
					name: "patterns",
					req: api.LintRequest{
						Patterns:         []string{"link.ts"},
						WorkingDirectory: root,
						ConfigDirectory:  root,
						Config:           config,
						FileContents:     map[string]string{realPath: initial},
						Fix:              true,
					},
				},
				{
					name: "files",
					req: api.LintRequest{
						Files:            []string{linkPath},
						WorkingDirectory: root,
						ConfigDirectory:  root,
						Config:           config,
						FileContents:     map[string]string{realPath: initial},
						Fix:              true,
					},
				},
			} {
				t.Run(mode.name, func(t *testing.T) {
					response, err := (&Handler{}).HandleLintWithContext(context.Background(), mode.req, nil)
					if err != nil {
						t.Fatalf("HandleLintWithContext: %v", err)
					}
					if got := response.Output["link.ts"]; got != want {
						t.Fatalf("Output[link.ts] = %q, want %q", got, want)
					}
				})
			}
		})
	}
}

func TestHandleLint_AutofixDiskTextDoesNotCorruptIndependentSiblingBuffer(t *testing.T) {
	sourceBuf := "export declare function work(): void;\nvar value = 1;\nexport { value };\n"
	wantFixed := "export declare function work(): void;\nconst value = 1;\nexport { value };\n"
	usedBuf := "export declare function work(): Promise<void>;\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"no-var":"error",
			"prefer-const":"error",
			"@typescript-eslint/no-floating-promises":"error"
		}
	}]`)

	for _, tc := range []struct {
		name            string
		diskText        string
		selectedPattern string
		sourceAlias     string
		usedAlias       string
		tsconfigFiles   string
		preserveSymlink bool
	}{
		{
			name:            "disk_matches_z_used_tsconfig_selected",
			diskText:        usedBuf,
			selectedPattern: "selected.ts",
			sourceAlias:     "a-source.ts",
			usedAlias:       "z-used.ts",
			tsconfigFiles:   `"main.ts","selected.ts","z-used.ts"`,
		},
		{
			name:            "disk_matches_a_source_tsconfig_selected",
			diskText:        sourceBuf,
			selectedPattern: "selected.ts",
			sourceAlias:     "a-source.ts",
			usedAlias:       "z-used.ts",
			tsconfigFiles:   `"main.ts","selected.ts","z-used.ts"`,
		},
		{
			name:            "reverse_alpha_disk_matches_a_used_tsconfig_z_source",
			diskText:        usedBuf,
			selectedPattern: "z-source.ts",
			sourceAlias:     "z-source.ts",
			usedAlias:       "a-used.ts",
			tsconfigFiles:   `"main.ts","z-source.ts"`,
			preserveSymlink: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			importTarget := "./" + strings.TrimSuffix(tc.usedAlias, ".ts")
			preserveFlag := ""
			if tc.preserveSymlink {
				preserveFlag = `,"preserveSymlinks":true`
			}
			writeProgramTestFiles(t, root, map[string]string{
				"tsconfig.json": fmt.Sprintf(`{"compilerOptions":{"target":"ES2022","strict":true%s},"files":[%s]}`, preserveFlag, tc.tsconfigFiles),
				"main.ts":       fmt.Sprintf("import { work } from %q;\nwork();\n", importTarget),
				"real.ts":       tc.diskText,
			})
			realPath := filepath.Join(root, "real.ts")
			selectedPath := filepath.Join(root, "selected.ts")
			sourcePath := filepath.Join(root, tc.sourceAlias)
			usedPath := filepath.Join(root, tc.usedAlias)
			for _, link := range []string{selectedPath, sourcePath, usedPath} {
				if err := os.Symlink(realPath, link); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{"main.ts", tc.selectedPattern},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					sourcePath: sourceBuf,
					usedPath:   usedBuf,
				},
				Fix: true,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if got := response.Output[tc.selectedPattern]; got != wantFixed {
				t.Fatalf("Output[%s] = %q, want %q", tc.selectedPattern, got, wantFixed)
			}
			hasFloatingPromise := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
					hasFloatingPromise = true
				}
			}
			if !hasFloatingPromise {
				t.Fatalf("diagnostics = %+v, want @typescript-eslint/no-floating-promises on main.ts", response.Diagnostics)
			}
		})
	}
}

type readCounterVFS struct {
	vfs.FS
	reads atomic.Int64
}

func (f *readCounterVFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.reads.Add(1)
	return f.FS.ReadFile(path)
}

func TestProgramOverlay_PlainLintSkipsAutofixMetadataAndRebuildAvoidsDiskReads(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	linkDir := filepath.Join(root, "link")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	normRoot := tspath.NormalizePath(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		normRoot = tspath.NormalizePath(resolved)
	}
	normLinkDir := normRoot + "/link"
	normRealDir := normRoot + "/real"

	// 1. Plain lint (trackAutofix=false) with buffered dependencies under a
	//    directory symlink must not allocate suppliedBy/derivedFrom maps.
	directDeps := make(map[string]string, 129)
	targetPath := normRealDir + "/target.ts"
	directDeps[targetPath] = "export const t = 1;\n"
	for i := range 128 {
		depPath := fmt.Sprintf("%s/dep_%03d.ts", normLinkDir, i)
		directDeps[depPath] = fmt.Sprintf("export const d = %d;\n", i)
	}
	diskFS := projectfs.NewCachedDiskFS()
	plainOverlay := buildProgramOverlay(
		directDeps,
		[]target.File{{Path: targetPath, CanonicalPath: targetPath}},
		diskFS,
		normRoot,
		normRoot,
		nil,
		false,
	)
	if plainOverlay.suppliedBy != nil || plainOverlay.derivedFrom != nil {
		t.Fatalf("plain lint allocated autofix provenance maps: suppliedBy=%d derivedFrom=%d", len(plainOverlay.suppliedBy), len(plainOverlay.derivedFrom))
	}

	// 2. Autofix rebuild of 64 edited disk targets when 1 unrelated virtual
	//    dependency sits under a directory symlink must issue 0 ReadFile calls.
	unusedAlias := normLinkDir + "/unused.ts"
	autofixOverlay := buildProgramOverlay(
		map[string]string{unusedAlias: "export const unused = 1;\n"},
		nil,
		diskFS,
		normRoot,
		normRoot,
		nil,
		true,
	)
	overrides := make(map[string]string, 64)
	for i := range 64 {
		p := fmt.Sprintf("%s/edited_%02d.ts", normRealDir, i)
		overrides[p] = fmt.Sprintf("export const edited = %d;\n", i)
	}
	readProbeFS := &readCounterVFS{FS: diskFS}
	roundFiles := autofixOverlay.applyOverrides(
		overrides,
		nil,
		nil,
		diskFS,
		readProbeFS,
		normRoot,
		normRoot,
	)
	if got := readProbeFS.reads.Load(); got != 0 {
		t.Fatalf("applyOverrides issued %d ReadFile calls for 64 edited disk files, want 0", got)
	}
	if roundFiles[unusedAlias] != "export const unused = 1;\n" {
		t.Fatalf("roundFiles[unused] = %q, want preserved", roundFiles[unusedAlias])
	}
}

func TestHandleLint_AutofixChainedCanonicalFilesIsolatesPassingTarget(t *testing.T) {
	root := t.TempDir()
	initial := "var x = 1;\nexport { x };\n"
	writeProgramTestFiles(t, root, map[string]string{
		"a.ts": initial,
		"b.ts": initial,
		"c.ts": initial,
	})
	aPath := filepath.Join(root, "a.ts")
	bPath := filepath.Join(root, "b.ts")
	cPath := filepath.Join(root, "c.ts")
	config := json.RawMessage(`[
		{"files":["a.ts"],"rules":{"no-var":"error"}},
		{"files":["b.ts"],"rules":{"prefer-const":"error"}}
	]`)

	lintResp, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{aPath, bPath},
		CanonicalFiles:   []string{bPath, cPath},
		WorkingDirectory: root,
		ConfigDirectory:  root,
		Config:           config,
		FileContents:     map[string]string{bPath: initial},
		Fix:              false,
	}, nil)
	if err != nil {
		t.Fatalf("lint HandleLintWithContext: %v", err)
	}
	if len(lintResp.Diagnostics) != 1 || lintResp.Diagnostics[0].FilePath != "a.ts" || lintResp.Diagnostics[0].RuleName != "no-var" {
		t.Fatalf("lint diagnostics = %+v, want only no-var on a.ts", lintResp.Diagnostics)
	}

	fixResp, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{aPath, bPath},
		CanonicalFiles:   []string{bPath, cPath},
		WorkingDirectory: root,
		ConfigDirectory:  root,
		Config:           config,
		FileContents:     map[string]string{bPath: initial},
		Fix:              true,
	}, nil)
	if err != nil {
		t.Fatalf("fix HandleLintWithContext: %v", err)
	}
	if got, want := fixResp.Output["a.ts"], "let x = 1;\nexport { x };\n"; got != want {
		t.Fatalf("Output[a.ts] = %q, want %q", got, want)
	}
	if got, edited := fixResp.Output["b.ts"]; edited {
		t.Fatalf("Output[b.ts] = %q, want passing target b.ts to have no edit", got)
	}
}

func TestHandleLint_AutofixSwitchExhaustivenessThroughImportedSymlink(t *testing.T) {
	initial := "export let active = true;\n"
	wantFixed := "export const active = true;\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"prefer-const":"error",
			"@typescript-eslint/switch-exhaustiveness-check":"error"
		}
	}]`)

	for _, tc := range []struct {
		name           string
		usedBuf        string
		wantSwitchDiag bool
	}{
		{
			name:           "identical_buffers_clears_switch_diagnostic",
			usedBuf:        initial,
			wantSwitchDiag: false,
		},
		{
			name:           "distinct_used_buffer_keeps_switch_diagnostic",
			usedBuf:        "export let active: boolean = true;\n",
			wantSwitchDiag: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			writeProgramTestFiles(t, root, map[string]string{
				"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","real.ts"]}`,
				"main.ts":       "import { active } from './used';\nswitch (active) {\n  case true:\n    break;\n}\n",
				"real.ts":       initial,
			})
			realPath := filepath.Join(root, "real.ts")
			usedPath := filepath.Join(root, "used.ts")
			if err := os.Symlink(realPath, usedPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{"main.ts", "real.ts"},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					realPath: initial,
					usedPath: tc.usedBuf,
				},
				Fix: true,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if got := response.Output["real.ts"]; got != wantFixed {
				t.Fatalf("Output[real.ts] = %q, want %q", got, wantFixed)
			}
			hasSwitchDiag := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/switch-exhaustiveness-check" {
					hasSwitchDiag = true
				}
			}
			if hasSwitchDiag != tc.wantSwitchDiag {
				t.Fatalf("hasSwitchDiag = %v, want %v; diagnostics = %+v", hasSwitchDiag, tc.wantSwitchDiag, response.Diagnostics)
			}
		})
	}
}

func TestHandleLint_AutofixImportedSymlinkToRealBuffer(t *testing.T) {
	initial := "export let active = true;\n"
	wantFixed := "export const active = true;\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"prefer-const":"error",
			"@typescript-eslint/no-unsafe-type-assertion":"error",
			"@typescript-eslint/switch-exhaustiveness-check":"error"
		}
	}]`)

	for _, tc := range []struct {
		name          string
		importSpec    string
		realBuf       string
		wantMainDiags bool
	}{
		{
			name:          "import_real_identical_buffers_clears_diagnostics",
			importSpec:    "./real",
			realBuf:       initial,
			wantMainDiags: false,
		},
		{
			name:          "import_disk_symlink_identical_buffers_clears_diagnostics",
			importSpec:    "./imported",
			realBuf:       initial,
			wantMainDiags: false,
		},
		{
			name:          "import_disk_symlink_distinct_real_buffer_preserves_diagnostics",
			importSpec:    "./imported",
			realBuf:       "export let active: boolean = true;\n",
			wantMainDiags: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			writeProgramTestFiles(t, root, map[string]string{
				"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","chosen.ts"]}`,
				"main.ts": fmt.Sprintf(
					"import { active } from %q;\nconst narrowed = active as true;\nvoid narrowed;\nswitch (active) {\n  case true:\n    break;\n}\n",
					tc.importSpec,
				),
				"real.ts": initial,
			})
			realPath := filepath.Join(root, "real.ts")
			chosenPath := filepath.Join(root, "chosen.ts")
			importedPath := filepath.Join(root, "imported.ts")
			for _, link := range []string{chosenPath, importedPath} {
				if err := os.Symlink(realPath, link); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{"main.ts", "chosen.ts"},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					chosenPath: initial,
					realPath:   tc.realBuf,
				},
				Fix: true,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if got := response.Output["chosen.ts"]; got != wantFixed {
				t.Fatalf("Output[chosen.ts] = %q, want %q", got, wantFixed)
			}
			var mainRules []string
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "main.ts" {
					mainRules = append(mainRules, diag.RuleName)
				}
			}
			if tc.wantMainDiags && len(mainRules) == 0 {
				t.Fatalf("expected diagnostics on main.ts for distinct real.ts buffer, got none")
			}
			if !tc.wantMainDiags && len(mainRules) != 0 {
				t.Fatalf("main.ts diagnostics = %v, want none", mainRules)
			}
		})
	}
}

func TestTrackingOverlayVFS_DiskReadsRecordNoKeys(t *testing.T) {
	root := t.TempDir()
	realFile := filepath.Join(root, "real.ts")
	linkFile := filepath.Join(root, "link.ts")
	writeProgramTestFiles(t, root, map[string]string{
		"disk.ts": "export const disk = 1;\n",
		"real.ts": "export const real = 1;\n",
	})
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	normRoot := tspath.NormalizePath(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		normRoot = tspath.NormalizePath(resolved)
	}
	normDisk := normRoot + "/disk.ts"
	normReal := normRoot + "/real.ts"
	normLink := normRoot + "/link.ts"
	normConfig := normRoot + "/tsconfig.json"

	baseFS := projectfs.NewCachedDiskFS()
	overlayFS := hostfs.NewOverlayVFS(baseFS, map[string]string{
		normConfig: `{"files":[]}`,
		normReal:   "export let v = 1;\n",
	}).(*hostfs.OverlayVFS)
	tracker := newTrackingOverlayVFS(overlayFS, baseFS)

	// Disk misses must never record keys or allocate tracker.readKeys.
	if got, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(normDisk)); !ok || got != "export const disk = 1;\n" {
		t.Fatalf("ReadFile(disk) = (%q, %v), want disk contents", got, ok)
	}
	if keys := tracker.snapshotReadKeys(); len(keys) != 0 {
		t.Fatalf("snapshotReadKeys after disk read = %v, want empty", keys)
	}

	// Reading through a symlink resolves and records the backing virtual key.
	if got, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(normLink)); !ok || got != "export let v = 1;\n" {
		t.Fatalf("ReadFile(link) = (%q, %v), want virtual real.ts contents", got, ok)
	}
	if keys := tracker.snapshotReadKeys(); len(keys) != 1 || keys[0] != normReal {
		t.Fatalf("snapshotReadKeys after symlink read = %v, want [%s]", keys, normReal)
	}

	next, ok := hostfs.NextSourceFS(tracker).(*trackingOverlayVFS)
	if !ok {
		t.Fatal("source rotation lost overlay tracking")
	}
	if _, ok := next.ReadFile(tspath.RootedFilePathFromAbsolute(normConfig)); !ok {
		t.Fatal("new view lost the virtual config")
	}
	if keys := next.snapshotReadKeys(); len(keys) != 1 || keys[0] != normConfig {
		t.Fatalf("new overlay recorded %v, want only the config", keys)
	}
	if keys := tracker.snapshotReadKeys(); len(keys) != 1 || keys[0] != normReal {
		t.Fatalf("new overlay changed the original read log: %v", keys)
	}
}

func TestHandleLint_PatternSelectedSymlinkBeatsNonTargetRealPathUnderSymlinkedDir(t *testing.T) {
	chosenBuf := "var chosen = 'A';\nexport { chosen };\n"
	wantChosen := "let chosen = 'A';\nexport { chosen };\n"
	siblingBuf := "var sibling = 'B';\ndebugger;\nexport { sibling };\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"no-var":"error",
			"no-debugger":"error",
			"@typescript-eslint/no-unnecessary-condition":"error"
		}
	}]`)

	for _, linkName := range []string{"chosen.ts", "z_chosen.ts"} {
		t.Run(linkName, func(t *testing.T) {
			base := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(base); err == nil {
				base = resolved
			}
			physicalDir := filepath.Join(base, "physical")
			linkedDir := filepath.Join(base, "linked")
			if err := os.MkdirAll(physicalDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(physicalDir, linkedDir); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			physicalReal := tspath.NormalizePath(filepath.Join(physicalDir, "real.ts"))
			writeProgramTestFiles(t, physicalDir, map[string]string{
				"tsconfig.json": fmt.Sprintf(`{"compilerOptions":{"target":"ES2022","strict":true},"files":[%q]}`, physicalReal),
				"real.ts":       "export const onDisk = true;\n",
			})
			if err := os.Symlink(filepath.Join(physicalDir, "real.ts"), filepath.Join(physicalDir, linkName)); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			linkedChosen := filepath.Join(linkedDir, linkName)
			linkedReal := filepath.Join(linkedDir, "real.ts")
			contents := map[string]string{
				linkedChosen: chosenBuf,
				linkedReal:   siblingBuf,
			}

			lintResp, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{linkName},
				WorkingDirectory: linkedDir,
				ConfigDirectory:  linkedDir,
				Config:           config,
				FileContents:     contents,
				Fix:              false,
			}, nil)
			if err != nil {
				t.Fatalf("lint HandleLintWithContext: %v", err)
			}
			if len(lintResp.Diagnostics) != 1 || lintResp.Diagnostics[0].RuleName != "no-var" {
				t.Fatalf("lint diagnostics = %+v, want only no-var (no spurious sibling no-debugger)", lintResp.Diagnostics)
			}

			fixResp, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{linkName},
				WorkingDirectory: linkedDir,
				ConfigDirectory:  linkedDir,
				Config:           config,
				FileContents:     contents,
				Fix:              true,
			}, nil)
			if err != nil {
				t.Fatalf("fix HandleLintWithContext: %v", err)
			}
			if got := fixResp.Output[linkName]; got != wantChosen {
				t.Fatalf("Output[%s] = %q, want %q", linkName, got, wantChosen)
			}
		})
	}
}

func TestHandleLint_DirectoryAliasBeatsFileSymlinkForImportsAndTsconfig(t *testing.T) {
	t.Run("non-null assertion preserved across file-symlink buffers", func(t *testing.T) {
		nullableDecl := "export declare function read(): string | null;\n"
		nonNullDecl := "export declare function read(): string;\n"
		mainSrc := "import { read } from './physical/real';\nexport const label: string = read()!;\n"
		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
			"rules":{"@typescript-eslint/no-unnecessary-type-assertion":"error"}
		}]`)

		for _, tc := range []struct {
			name        string
			extraLink   string
			lintTargets []string
			useFiles    bool
		}{
			{name: "no_extra_buffer", extraLink: "", lintTargets: []string{"main.ts"}},
			{name: "a_symlink_buffer_lint_main", extraLink: "a.ts", lintTargets: []string{"main.ts"}},
			{name: "a_symlink_buffer_lint_main_and_through_real", extraLink: "a.ts", lintTargets: []string{"main.ts", "through/real.ts"}},
			{name: "z_symlink_buffer_lint_main", extraLink: "z.ts", lintTargets: []string{"main.ts"}},
			{name: "z_symlink_buffer_lint_main_and_z", extraLink: "z.ts", lintTargets: []string{"main.ts", "through/z.ts"}},
			{name: "z_symlink_buffer_files_main_and_z", extraLink: "z.ts", lintTargets: []string{"main.ts", "through/z.ts"}, useFiles: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				if resolved, err := filepath.EvalSymlinks(root); err == nil {
					root = resolved
				}
				physicalDir := filepath.Join(root, "physical")
				throughDir := filepath.Join(root, "through")
				if err := os.MkdirAll(physicalDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(physicalDir, throughDir); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				writeProgramTestFiles(t, root, map[string]string{
					"tsconfig.json":    `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","through/z.ts"]}`,
					"main.ts":          mainSrc,
					"physical/real.ts": nullableDecl,
				})
				for _, linkName := range []string{"a.ts", "z.ts"} {
					if err := os.Symlink(filepath.Join(physicalDir, "real.ts"), filepath.Join(physicalDir, linkName)); err != nil {
						t.Skipf("symlink unavailable: %v", err)
					}
				}

				fileContents := map[string]string{
					filepath.Join(throughDir, "real.ts"): nullableDecl,
				}
				if tc.extraLink != "" {
					fileContents[filepath.Join(throughDir, tc.extraLink)] = nonNullDecl
				}

				req := api.LintRequest{
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents:     fileContents,
					Fix:              true,
				}
				if tc.useFiles {
					for _, rel := range tc.lintTargets {
						req.Files = append(req.Files, filepath.Join(root, filepath.FromSlash(rel)))
					}
				} else {
					req.Patterns = tc.lintTargets
				}
				response, err := (&Handler{}).HandleLintWithContext(context.Background(), req, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				if got, edited := response.Output["main.ts"]; edited {
					t.Fatalf("Output[main.ts] = %q, want required non-null assertion preserved (no edit)", got)
				}
				for _, diag := range response.Diagnostics {
					if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-unnecessary-type-assertion" {
						t.Fatalf("unexpected no-unnecessary-type-assertion on main.ts: %+v", diag)
					}
				}
			})
		}
	})

	t.Run("unreferenced json symlink does not shadow valid virtual tsconfig", func(t *testing.T) {
		validTsconfig := `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts"]}`
		brokenJSON := `{"compilerOptions":`
		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
			"rules":{"@typescript-eslint/no-floating-promises":"error"}
		}]`)

		for _, linkName := range []string{"a.json", "z.json"} {
			t.Run(linkName, func(t *testing.T) {
				base := t.TempDir()
				if resolved, err := filepath.EvalSymlinks(base); err == nil {
					base = resolved
				}
				physicalDir := filepath.Join(base, "physical")
				throughDir := filepath.Join(base, "through")
				if err := os.MkdirAll(physicalDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(physicalDir, throughDir); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				writeProgramTestFiles(t, physicalDir, map[string]string{
					"tsconfig.json": `{"files":[]}`,
					"main.ts":       "Promise.resolve(1);\n",
				})
				if err := os.Symlink(filepath.Join(physicalDir, "tsconfig.json"), filepath.Join(physicalDir, linkName)); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}

				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Patterns:         []string{"main.ts"},
					WorkingDirectory: throughDir,
					ConfigDirectory:  throughDir,
					Config:           config,
					FileContents: map[string]string{
						filepath.Join(throughDir, "tsconfig.json"): validTsconfig,
						filepath.Join(throughDir, linkName):        brokenJSON,
					},
					Fix: false,
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				hasFloatingPromise := false
				for _, diag := range response.Diagnostics {
					if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
						hasFloatingPromise = true
					}
				}
				if !hasFloatingPromise {
					t.Fatalf("diagnostics = %+v, want @typescript-eslint/no-floating-promises on main.ts", response.Diagnostics)
				}
			})
		}
	})
}

type windowsDriveTestFS struct {
	vfs.FS
	realPaths map[string]string
}

func (f *windowsDriveTestFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseInsensitive }

func (f *windowsDriveTestFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if targetPath, ok := f.realPaths[rslintconfig.ExactPathID(path.AsString())]; ok {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(targetPath); ok {
			return rooted
		}
		return tspath.RootedPath(targetPath)
	}
	return path
}

func TestFindMismatchedTargetBindings_WindowsUppercaseDriveLetter(t *testing.T) {
	chosenBuf := "var chosen = 'A';\n"
	siblingBuf := "var sibling = 'B';\ndebugger;\n"
	tsconfigJSON := `{"compilerOptions":{"target":"ES2022"},"files":["real.ts"]}`

	for _, tc := range []struct {
		name        string
		root        string
		siblingPath string
	}{
		{name: "uppercase_drive", root: "C:/review", siblingPath: "C:/review/real.ts"},
		{name: "lowercase_drive", root: "c:/review", siblingPath: "c:/review/real.ts"},
		{name: "mixed_drive_sibling", root: "C:/review", siblingPath: "c:/review/real.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chosenPath := tc.root + "/chosen.ts"
			realPath := tc.root + "/real.ts"
			tsconfigPath := tc.root + "/tsconfig.json"

			baseFS := &windowsDriveTestFS{
				FS: hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
					tsconfigPath: tsconfigJSON,
					realPath:     "export const disk = 0;\n",
				}),
				realPaths: map[string]string{
					rslintconfig.ExactPathID(chosenPath): realPath,
					rslintconfig.ExactPathID(realPath):   realPath,
					rslintconfig.ExactPathID(tc.root):    tc.root,
				},
			}
			canonicalPaths := map[string]string{
				rslintconfig.ExactPathID(chosenPath): realPath,
				rslintconfig.ExactPathID(realPath):   realPath,
			}
			directFileContents := map[string]string{
				chosenPath:     chosenBuf,
				tc.siblingPath: siblingBuf,
			}
			selected := []target.File{{
				Path:          chosenPath,
				CanonicalPath: realPath,
			}}

			overlay := buildProgramOverlay(directFileContents, selected, baseFS, tc.root, tc.root, canonicalPaths, true)

			rslintCfg := rslintconfig.RslintConfig{{
				Files: []string{"**/*.ts"},
				LanguageOptions: &rslintconfig.LanguageOptions{
					ParserOptions: &rslintconfig.ParserOptions{
						Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
					},
				},
				Rules: rslintconfig.Rules{
					"no-var":      "error",
					"no-debugger": "error",
					"@typescript-eslint/no-floating-promises": "error",
				},
			}}
			rslintCfg = rslintconfig.ConfigWithResolvedBasePaths(rslintCfg, tc.root)
			frozenFS := &canonicalPathVFS{FS: baseFS, canonicalPaths: canonicalPaths}
			overlayFS, _ := hostfs.NewOverlayVFS(frozenFS, overlay.files).(*hostfs.OverlayVFS)

			targetFiles := []rslintconfig.PathIdentity{{
				Path:          chosenPath,
				CanonicalPath: realPath,
			}}
			gitPolicy := rslintconfig.CollectGitPolicy(rslintCfg, tc.root, overlayFS, targetFiles, nil)
			plan, err := target.Resolve(target.Request{
				Config:          rslintCfg,
				ConfigDirectory: tc.root,
				ScanRoot:        tc.root,
				FS:              overlayFS,
				Files:           targetFiles,
				GitPolicy:       gitPolicy,
			})
			if err != nil {
				t.Fatalf("target.Resolve: %v", err)
			}
			resolver := configLint.NewResolver(configLint.ResolverOptions{
				Config:               rslintCfg,
				ConfigDirectory:      tc.root,
				DefaultRootDirectory: tc.root,
				Catalog:              rules.All(),
				PathSpaces:           plan.PathSpaces(),
				GitPolicy:            plan.GitPolicy(),
				FS:                   overlayFS,
			})
			policies, err := resolver.ProjectPolicies(plan.Files, false)
			if err != nil {
				t.Fatalf("ProjectPolicies: %v", err)
			}
			projectReq := loader.ProjectBuildRequest{
				Configs:  map[string]rslintconfig.RslintConfig{tc.root: rslintCfg},
				Targets:  plan,
				Policies: policies,
				Scope:    loader.Targeted,
			}

			loadOnce := func(fs vfs.FS) loader.LoadResult {
				session := loader.NewSession(fs)
				projects, buildErr := session.BuildProjects(projectReq)
				if buildErr != nil {
					t.Fatalf("BuildProjects: %v", buildErr)
				}
				binding, loadErr := session.LoadAPI(projects, plan, tc.root, false)
				if loadErr != nil {
					t.Fatalf("LoadAPI: %v", loadErr)
				}
				return binding
			}

			binding := loadOnce(overlayFS)
			var selectedDirect map[string]struct{}
			mismatches := findMismatchedProgramTargets(
				binding,
				0,
				directFileContents,
				plan.Files,
				&selectedDirect,
				overlay.protectedCanonical,
				overlayFS,
				true,
			)
			if len(mismatches) != 1 {
				t.Fatalf("mismatches = %+v, want 1 override for %s", mismatches, realPath)
			}
			reconciledFS := newScopedOverrideVFS(frozenFS, overlayFS, nil, nil, mismatches, directFileContents)
			reconciledBinding := loadOnce(reconciledFS)
			if len(reconciledBinding.Programs) != 1 || len(reconciledBinding.TargetsByProgram[0]) != 1 {
				t.Fatalf("reconciledBinding = %+v, want 1 program with 1 target", reconciledBinding)
			}
			sf := reconciledBinding.Programs[0].GetSourceFile(reconciledBinding.TargetsByProgram[0][0])
			if sf == nil || sf.Text() != chosenBuf {
				got := ""
				if sf != nil {
					got = sf.Text()
				}
				t.Fatalf("reconciled source text = %q, want %q", got, chosenBuf)
			}
		})
	}
}

func TestHandleLint_NestedDirectorySymlinksPreserveTsconfigIncludeGlob(t *testing.T) {
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	physicalDir := filepath.Join(base, "physical")
	pkgDir := filepath.Join(physicalDir, "pkg")
	projectDir := filepath.Join(base, "project")
	shortDir := filepath.Join(physicalDir, "short")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physicalDir, projectDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(pkgDir, shortDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	writeProgramTestFiles(t, physicalDir, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"include":["main.ts","pkg/*.d.ts"]}`,
		"main.ts":       "launch();\n",
	})

	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{"@typescript-eslint/no-floating-promises":"error"}
	}]`)

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Patterns:         []string{"main.ts"},
		WorkingDirectory: projectDir,
		ConfigDirectory:  projectDir,
		Config:           config,
		FileContents: map[string]string{
			filepath.Join(projectDir, "short", "globals.d.ts"): "declare function launch(): Promise<void>;\n",
		},
	}, nil)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	hasFloatingPromise := false
	for _, diag := range response.Diagnostics {
		if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
			hasFloatingPromise = true
		}
	}
	if !hasFloatingPromise {
		t.Fatalf("diagnostics = %+v, want @typescript-eslint/no-floating-promises on main.ts", response.Diagnostics)
	}
}

func TestHandleLint_UnrelatedConflictingBuffersKeepIndependentProjectLoads(t *testing.T) {
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	normRoot := tspath.NormalizePath(root)
	extraDir := filepath.Join(root, "extra")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeProgramTestFiles(t, extraDir, map[string]string{
		"real.ts": "export const disk = 0;\n",
	})
	extraReal := filepath.Join(extraDir, "real.ts")
	extraLink := filepath.Join(extraDir, "link.ts")
	if err := os.Symlink(extraReal, extraLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	var patterns []string
	var selectedFiles []target.File
	var projectPaths []string
	for i := 1; i <= 4; i++ {
		dirName := fmt.Sprintf("p%d", i)
		writeProgramTestFiles(t, filepath.Join(root, dirName), map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["index.ts"]}`,
			"index.ts":      "Promise.resolve(1);\n",
		})
		rel := dirName + "/index.ts"
		abs := normRoot + "/" + rel
		patterns = append(patterns, rel)
		selectedFiles = append(selectedFiles, target.File{Path: abs, CanonicalPath: abs})
		projectPaths = append(projectPaths, fmt.Sprintf(`"./%s/tsconfig.json"`, dirName))
	}

	// Even when all 4 selected targets carry their own distinct buffers, two
	// unrelated conflicting buffers must not force combined loading.
	bufferedDirect := map[string]string{
		tspath.NormalizePath(extraReal): "export const a = 1;\n",
		tspath.NormalizePath(extraLink): "export const b = 2;\n",
	}
	for _, sel := range selectedFiles {
		bufferedDirect[sel.Path] = "Promise.resolve(1);\n"
	}

	// A case-variant extra buffer at p1/INDEX.ts (when p1/tsconfig lists exact
	// p1/index.ts) must also preserve 4 independent 1-project loads.
	caseVariantSame := map[string]string{
		selectedFiles[0].Path:                 "Promise.resolve(1);\n",
		filepath.Join(root, "p1", "INDEX.ts"): "Promise.resolve(1);\n",
	}
	caseVariantDifferent := map[string]string{
		selectedFiles[0].Path:                 "Promise.resolve(1);\n",
		filepath.Join(root, "p1", "INDEX.ts"): "export const other = 1;\n",
	}

	config := json.RawMessage(fmt.Sprintf(`[{
		"files":["p*/**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":[%s]}},
		"rules":{"@typescript-eslint/no-floating-promises":"error"}
	}]`, strings.Join(projectPaths, ",")))

	for _, tc := range []struct {
		name         string
		fileContents map[string]string
	}{
		{
			name: "disk_targets_with_unrelated_conflicting_buffers",
			fileContents: map[string]string{
				extraReal: "export const a = 1;\n",
				extraLink: "export const b = 2;\n",
			},
		},
		{
			name:         "buffered_targets_with_unrelated_conflicting_buffers",
			fileContents: bufferedDirect,
		},
		{
			name:         "case_variant_buffer_same_content_exact_binding",
			fileContents: caseVariantSame,
		},
		{
			name:         "case_variant_buffer_different_content_exact_binding",
			fileContents: caseVariantDifferent,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bindingProgramCounts []int
			handler := &Handler{
				onGenerationBinding: func(programCount int) {
					mu.Lock()
					bindingProgramCounts = append(bindingProgramCounts, programCount)
					mu.Unlock()
				},
			}
			response, err := handler.HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         patterns,
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents:     tc.fileContents,
				Fix:              false,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if len(response.Diagnostics) != 4 {
				t.Fatalf("diagnostics count = %d (%+v), want 4", len(response.Diagnostics), response.Diagnostics)
			}
			wantCounts := []int{1, 1, 1, 1}
			if !reflect.DeepEqual(bindingProgramCounts, wantCounts) {
				t.Fatalf("binding program counts = %v, want %v (4 independent 1-project loads)", bindingProgramCounts, wantCounts)
			}
		})
	}
}

func TestHandleLint_AutofixDirectoryAliasAndCaseOverlapSelectsTargetBuffer(t *testing.T) {
	if projectfs.NewCachedDiskFS().CaseSensitivity().IsCaseSensitive() {
		t.Skip("requires a case-insensitive filesystem")
	}

	chosenBuf := "var chosen = 'A';\nexport { chosen };\n"
	wantFixed := "let chosen = 'A';\nexport { chosen };\n"
	otherBuf := "var other = 'B';\ndebugger;\nexport { other };\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{
			"no-var":"error",
			"no-debugger":"error",
			"@typescript-eslint/no-unnecessary-condition":"error"
		}
	}]`)

	for _, useFiles := range []bool{true, false} {
		modeName := "patterns"
		if useFiles {
			modeName = "files"
		}
		for _, fixMode := range []bool{true, false} {
			fixName := "lint"
			if fixMode {
				fixName = "fix"
			}
			t.Run(modeName+"/"+fixName, func(t *testing.T) {
				root := t.TempDir()
				if resolved, err := filepath.EvalSymlinks(root); err == nil {
					root = resolved
				}
				pDir := filepath.Join(root, "p")
				rightDir := filepath.Join(root, "right")
				if err := os.MkdirAll(pDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(pDir, rightDir); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				diskFiles := map[string]string{
					"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["p/Entry.ts"]}`,
				}
				if !useFiles {
					diskFiles["p/entry.ts"] = "export const disk = 0;\n"
				}
				writeProgramTestFiles(t, root, diskFiles)

				targetPath := filepath.Join(pDir, "entry.ts")
				otherPath := filepath.Join(rightDir, "Entry.ts")
				req := api.LintRequest{
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents: map[string]string{
						targetPath: chosenBuf,
						otherPath:  otherBuf,
					},
					Fix: fixMode,
				}
				if useFiles {
					req.Files = []string{targetPath}
				} else {
					req.Patterns = []string{"p/entry.ts"}
				}

				response, err := (&Handler{}).HandleLintWithContext(context.Background(), req, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				for _, diag := range response.Diagnostics {
					if diag.RuleName == "no-debugger" {
						t.Fatalf("unexpected no-debugger from sibling buffer: %+v", response.Diagnostics)
					}
				}
				if fixMode {
					if got := response.Output["p/entry.ts"]; got != wantFixed {
						t.Fatalf("Output[p/entry.ts] = %q, want %q", got, wantFixed)
					}
					if len(response.Diagnostics) != 0 {
						t.Fatalf("remaining diagnostics = %+v, want none", response.Diagnostics)
					}
				} else {
					if len(response.Diagnostics) != 1 || response.Diagnostics[0].RuleName != "no-var" {
						t.Fatalf("diagnostics = %+v, want only no-var", response.Diagnostics)
					}
				}
			})
		}
	}
}

func TestHandleLint_LibraryCaseAliasReconciliationDoesNotAffectConsumerProject(t *testing.T) {
	if projectfs.NewCachedDiskFS().CaseSensitivity().IsCaseSensitive() {
		t.Skip("requires a case-insensitive filesystem")
	}

	t.Run("floating promise preserved when library target added", func(t *testing.T) {
		root := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		pDir := filepath.Join(root, "p")
		appDir := filepath.Join(root, "app")
		nodeModulesDir := filepath.Join(appDir, "node_modules")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(nodeModulesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(pDir, filepath.Join(nodeModulesDir, "dep")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		writeProgramTestFiles(t, root, map[string]string{
			"p/tsconfig.json":   `{"compilerOptions":{"target":"ES2022","strict":true},"files":["Entry.ts"]}`,
			"p/package.json":    `{"name":"dep","types":"Entry.ts"}`,
			"p/Entry.ts":        "export declare function read(): void;\n",
			"app/tsconfig.json": `{"compilerOptions":{"target":"ES2022","module":"CommonJS","moduleResolution":"Node","strict":true},"files":["main.ts"]}`,
			"app/main.ts":       "import { read } from 'dep';\nread();\n",
		})

		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./p/tsconfig.json","./app/tsconfig.json"]}},
			"rules":{"@typescript-eslint/no-floating-promises":"error"}
		}]`)

		fileContents := map[string]string{
			filepath.Join(pDir, "entry.ts"):                  "export declare function read(): void;\n",
			filepath.Join(nodeModulesDir, "dep", "Entry.ts"): "export declare function read(): Promise<void>;\n",
		}

		for _, patterns := range [][]string{
			{"app/main.ts"},
			{"app/main.ts", "p/entry.ts"},
		} {
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         patterns,
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents:     fileContents,
				Fix:              false,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext(%v): %v", patterns, err)
			}
			hasFloating := false
			for _, diag := range response.Diagnostics {
				if diag.FilePath == "app/main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
					hasFloating = true
				}
			}
			if !hasFloating {
				t.Fatalf("patterns=%v diagnostics=%+v, want @typescript-eslint/no-floating-promises on app/main.ts", patterns, response.Diagnostics)
			}
		}
	})

	t.Run("non-null assertion preserved across autofix rounds when library target is also fixed", func(t *testing.T) {
		root := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		pDir := filepath.Join(root, "p")
		appDir := filepath.Join(root, "app")
		nodeModulesDir := filepath.Join(appDir, "node_modules")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(nodeModulesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(pDir, filepath.Join(nodeModulesDir, "dep")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		writeProgramTestFiles(t, root, map[string]string{
			"p/tsconfig.json":   `{"compilerOptions":{"target":"ES2022","strict":true},"files":["Entry.ts"]}`,
			"p/package.json":    `{"name":"dep","types":"Entry.ts"}`,
			"p/Entry.ts":        "export declare function read(): string | null;\n",
			"app/tsconfig.json": `{"compilerOptions":{"target":"ES2022","module":"CommonJS","moduleResolution":"Node","strict":true},"files":["main.ts"]}`,
			"app/main.ts":       "import { read } from 'dep';\nexport const label: string = read()!;\n",
		})

		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./p/tsconfig.json","./app/tsconfig.json"]}},
			"rules":{
				"no-var":"error",
				"@typescript-eslint/no-unnecessary-type-assertion":"error"
			}
		}]`)

		for _, libBuf := range []struct {
			name    string
			content string
			wantFix string
		}{
			{
				name:    "library_unmodified",
				content: "export declare function read(): string;\n",
			},
			{
				name:    "library_edited_in_round1",
				content: "var x = 1;\nexport { x };\nexport declare function read(): string;\n",
				wantFix: "let x = 1;\nexport { x };\nexport declare function read(): string;\n",
			},
		} {
			t.Run(libBuf.name, func(t *testing.T) {
				fileContents := map[string]string{
					filepath.Join(pDir, "entry.ts"):                  libBuf.content,
					filepath.Join(nodeModulesDir, "dep", "Entry.ts"): "export declare function read(): string | null;\n",
				}
				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Patterns:         []string{"app/main.ts", "p/entry.ts"},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents:     fileContents,
					Fix:              true,
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}
				if got, edited := response.Output["app/main.ts"]; edited {
					t.Fatalf("Output[app/main.ts] = %q, want required non-null assertion preserved", got)
				}
				for _, diag := range response.Diagnostics {
					if diag.FilePath == "app/main.ts" && diag.RuleName == "@typescript-eslint/no-unnecessary-type-assertion" {
						t.Fatalf("unexpected no-unnecessary-type-assertion on app/main.ts: %+v", diag)
					}
				}
				if libBuf.wantFix != "" {
					if got := response.Output["p/entry.ts"]; got != libBuf.wantFix {
						t.Fatalf("Output[p/entry.ts] = %q, want %q", got, libBuf.wantFix)
					}
				}
			})
		}
	})
}

func TestHandleLint_LocalReconciliationPreservesGenerationDiskSnapshot(t *testing.T) {
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	pDir := filepath.Join(root, "p")
	qDir := filepath.Join(root, "q")
	if err := os.MkdirAll(pDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(qDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeProgramTestFiles(t, root, map[string]string{
		"shared.ts":       "export declare function read(): Promise<void>;\n",
		"p/tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","real.ts"]}`,
		"p/main.ts":       "import { read } from '../shared';\nread();\n",
		"p/real.ts":       "export const disk = 0;\n",
		"q/tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true,"moduleResolution":"Node","module":"CommonJS","resolveJsonModule":true},"files":["main.ts"]}`,
		"q/package.json":  `{"name":"q"}`,
		"q/main.ts":       "import data from './package.json'; export { data };\nimport { read } from '../shared';\nread();\n",
	})
	pReal := filepath.Join(pDir, "real.ts")
	pChosen := filepath.Join(pDir, "chosen.ts")
	if err := os.Symlink(pReal, pChosen); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	sharedPath := filepath.Join(root, "shared.ts")
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint","import"],
		"languageOptions":{"parserOptions":{"project":["./p/tsconfig.json","./q/tsconfig.json"]}},
		"rules":{
			"@typescript-eslint/no-floating-promises":"error",
			"import/no-extraneous-dependencies":["error",{"packageDir":"./q"}]
		}
	}]`)

	// Simulate an external disk save of shared.ts immediately after the initial
	// Programs build and before p's local alias reconciliation. Both p and q
	// must observe the same generation snapshot (Promise<void>) rather than
	// splitting between pre-save and post-save disk contents.
	saved := false
	handler := &Handler{
		beforeReconcileInitial: func() {
			if saved {
				return
			}
			saved = true
			if err := os.WriteFile(sharedPath, []byte("export declare function read(): void;\n"), 0o644); err != nil {
				t.Errorf("WriteFile(shared.ts): %v", err)
			}
			// q loaded this package during compilation. Both projects must
			// still see that JSON when the rule reads it after reconciliation.
			if err := os.WriteFile(filepath.Join(qDir, "package.json"), []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}

	response, err := handler.HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{pChosen, filepath.Join(pDir, "main.ts"), filepath.Join(qDir, "main.ts")},
		WorkingDirectory: root,
		ConfigDirectory:  root,
		Config:           config,
		FileContents: map[string]string{
			pChosen: "export const chosen = 'A';\n",
			pReal:   "export const sibling = 'B';\n",
		},
		Fix: true,
	}, nil)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	if !saved {
		t.Fatal("expected beforeReconcileInitial hook to run")
	}
	floatingFiles := map[string]bool{}
	for _, diag := range response.Diagnostics {
		if diag.RuleName == "import/no-extraneous-dependencies" {
			t.Fatalf("published Program read the changed package.json: %+v", diag)
		}
		if diag.RuleName == "@typescript-eslint/no-floating-promises" {
			floatingFiles[diag.FilePath] = true
		}
	}
	if !floatingFiles["p/main.ts"] || !floatingFiles["q/main.ts"] {
		t.Fatalf("floating-promises files = %v (diagnostics=%+v), want both p/main.ts and q/main.ts to observe the same generation snapshot", floatingFiles, response.Diagnostics)
	}
}

func TestHandleLint_FixFalseMultiProjectLocalReconciliationPreservesSnapshotAndReleases(t *testing.T) {
	t.Run("preserves frozen snapshot after one-shot configured prune", func(t *testing.T) {
		prevGOMAXPROCS := runtime.GOMAXPROCS(1)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })

		root := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		pDir := filepath.Join(root, "p")
		qDir := filepath.Join(root, "q")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(qDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeProgramTestFiles(t, root, map[string]string{
			"shared.ts":            "export declare function read(): Promise<void>;\n",
			"q/tsconfig.json":      `{"compilerOptions":{"target":"ES2022","strict":true},"files":["main.ts","extra1.ts","extra2.ts","extra3.ts"]}`,
			"q/main.ts":            "import { read } from '../shared';\nread();\n",
			"q/extra1.ts":          "export const extra1 = 1;\n",
			"q/extra2.ts":          "export const extra2 = 2;\n",
			"q/extra3.ts":          "export const extra3 = 3;\n",
			"p/tsconfig.json":      `{"compilerOptions":{"target":"ES2022","strict":true,"module":"ESNext","moduleResolution":"Bundler","preserveSymlinks":true},"files":["main.ts","pkg_b/index.ts"]}`,
			"p/main.ts":            "import './pkg_a/entry';\nimport './pkg_b/entry';\nimport { read } from '../shared';\nread();\n",
			"p/pkg_a/package.json": `{"name":"same-pkg","version":"1.0.0","exports":{".":"./index.ts"}}`,
			"p/pkg_a/entry.ts":     "import 'same-pkg';\n",
			"p/pkg_a/index.ts":     "export const disk = 0;\n",
			"p/pkg_b/package.json": `{"name":"same-pkg","version":"1.0.0","exports":{".":"./index.ts"}}`,
			"p/pkg_b/entry.ts":     "import 'same-pkg';\n",
		})
		pRealPkgIndex := filepath.Join(pDir, "pkg_a", "index.ts")
		pSubPkgIndex := filepath.Join(pDir, "pkg_b", "index.ts")
		if err := os.Symlink(pRealPkgIndex, pSubPkgIndex); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}

		sharedPath := filepath.Join(root, "shared.ts")
		qExtra1Path := filepath.Join(qDir, "extra1.ts")
		config := json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["@typescript-eslint"],
			"languageOptions":{"parserOptions":{"project":["./q/tsconfig.json","./p/tsconfig.json"]}},
			"rules":{
				"@typescript-eslint/no-floating-promises":"error"
			}
		}]`)

		var (
			mu                sync.Mutex
			programCounts     []int
			rebuiltProg       *lintprogram.Program
			reconcileBefore   *lintprogram.Program
			reconcileAfter    *lintprogram.Program
			hookCalls         atomic.Int32
			reconcileRebuilds atomic.Int32
		)
		// Under GOMAXPROCS(1), q (4 roots) loads and completes first, then p
		// (2 roots, with pkg_b/index.ts redirected via package.json self-export
		// packageId deduplication onto pkg_a/index.ts while preserving the same
		// symlink canonical path) finishes its loadFn—triggering
		// oneShotSnapshotTracker to prune configured snapshots—immediately
		// before p's beforeReconcileLoad runs. Mutating shared.ts and
		// q/extra1.ts here verifies that:
		//  (a) p's local alias rebuild actually runs and reads the frozen
		//      pre-load shared.ts snapshot rather than post-save disk,
		//  (b) unchanged ASTs (p/main.ts and shared.ts) are reused by pointer
		//      identity read-through from the parent ParseCache even on the
		//      final streamed load, and
		//  (c) the rebuilt Program detaches the request-wide snapshot reader
		//      after building, keeping its own dependency (shared.ts) frozen
		//      while no longer pinning unrelated sibling q/extra1.ts.
		handler := &Handler{
			onGenerationBinding: func(programCount int) {
				mu.Lock()
				programCounts = append(programCounts, programCount)
				mu.Unlock()
			},
			onGenerationPrograms: func(programs []*lintprogram.Program) {
				mu.Lock()
				if len(programs) == 1 && reconcileRebuilds.Load() > 0 {
					rebuiltProg = programs[0]
				}
				mu.Unlock()
			},
			beforeReconcileLoad: func() {
				if hookCalls.Add(1) == 2 {
					if err := os.WriteFile(sharedPath, []byte("export declare function read(): void;\n"), 0o644); err != nil {
						t.Errorf("WriteFile(shared.ts): %v", err)
					}
					if err := os.WriteFile(qExtra1Path, []byte("export const extra1 = 42;\n"), 0o644); err != nil {
						t.Errorf("WriteFile(q/extra1.ts): %v", err)
					}
				}
			},
			onReconcileRebuild: func() {
				reconcileRebuilds.Add(1)
			},
			onReconcileProgram: func(before, after *lintprogram.Program) {
				mu.Lock()
				reconcileBefore = before
				reconcileAfter = after
				mu.Unlock()
			},
		}

		response, err := handler.HandleLintWithContext(t.Context(), api.LintRequest{
			Files:            []string{pSubPkgIndex, filepath.Join(pDir, "main.ts"), filepath.Join(qDir, "main.ts")},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           config,
			FileContents: map[string]string{
				pSubPkgIndex:  "import { read } from '../../shared';\nread();\n",
				pRealPkgIndex: "export const sibling = 'B';\n",
			},
			Fix: false,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if got := hookCalls.Load(); got != 2 {
			t.Fatalf("beforeReconcileLoad calls = %d, want 2", got)
		}
		if got := reconcileRebuilds.Load(); got != 1 {
			t.Fatalf("onReconcileRebuild calls = %d, want 1 (local reconciliation rebuild must execute)", got)
		}
		mu.Lock()
		gotCounts := append([]int(nil), programCounts...)
		retainedRebuilt := rebuiltProg
		gotBefore := reconcileBefore
		gotAfter := reconcileAfter
		mu.Unlock()
		if len(gotCounts) != 2 || gotCounts[0] != 1 || gotCounts[1] != 1 {
			t.Fatalf("onGenerationBinding program counts = %v, want [1 1] via provider.loads", gotCounts)
		}
		if gotBefore == nil || gotAfter == nil {
			t.Fatal("expected before and after Programs from onReconcileProgram")
		}
		normPMain := tspath.NormalizePath(filepath.Join(pDir, "main.ts"))
		normShared := tspath.NormalizePath(sharedPath)
		beforeMain := gotBefore.GetSourceFile(normPMain)
		afterMain := gotAfter.GetSourceFile(normPMain)
		if beforeMain == nil || afterMain != beforeMain {
			t.Fatalf("streamed final-load reconciliation did not reuse p/main.ts AST pointer: before=%p after=%p", beforeMain, afterMain)
		}
		beforeShared := gotBefore.GetSourceFile(normShared)
		afterShared := gotAfter.GetSourceFile(normShared)
		if beforeShared == nil || afterShared != beforeShared {
			t.Fatalf("streamed final-load reconciliation did not reuse shared.ts AST pointer: before=%p after=%p", beforeShared, afterShared)
		}
		floatingFiles := map[string]bool{}
		for _, diag := range response.Diagnostics {
			if diag.RuleName == "@typescript-eslint/no-floating-promises" {
				floatingFiles[diag.FilePath] = true
			}
		}
		if !floatingFiles["p/pkg_b/index.ts"] || !floatingFiles["p/main.ts"] || !floatingFiles["q/main.ts"] {
			t.Fatalf("floating-promises files = %v (diagnostics=%+v), want p/pkg_b/index.ts, p/main.ts, and q/main.ts to observe the frozen pre-load snapshot", floatingFiles, response.Diagnostics)
		}
		if retainedRebuilt == nil {
			t.Fatal("expected rebuilt Program to be captured via onGenerationPrograms")
		}
		runtime.GC()
		sharedText, sharedOK := retainedRebuilt.FS().ReadFile(tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(sharedPath)))
		if !sharedOK || sharedText != "export declare function read(): Promise<void>;\n" {
			t.Fatalf("rebuiltProg.FS().ReadFile(shared.ts) = (%q, %v), want frozen pre-load dependency snapshot", sharedText, sharedOK)
		}
		qExtra1Text, qExtra1OK := retainedRebuilt.FS().ReadFile(tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(qExtra1Path)))
		if !qExtra1OK || qExtra1Text != "export const extra1 = 42;\n" {
			t.Fatalf("rebuiltProg.FS().ReadFile(q/extra1.ts) = (%q, %v), want updated disk content (rebuilt Program must not pin unrelated sibling snapshots)", qExtra1Text, qExtra1OK)
		}
	})

	t.Run("releases pinned snapshot reader after final load completes", func(t *testing.T) {
		rawDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawDir); err == nil {
			rawDir = resolved
		}
		root := tspath.NormalizePath(rawDir)
		writeProgramTestFiles(t, rawDir, map[string]string{
			"shared.ts":       "export const value = 'before';\n",
			"q/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["main.ts"]}`,
			"q/main.ts":       "import { value } from '../shared';\nexport const q = value;\n",
			"p/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["main.ts"]}`,
			"p/main.ts":       "import { value } from '../shared';\nexport const p = value;\n",
		})
		sharedPath := tspath.ResolvePath(root, "shared.ts")

		fsys := bundled.WrapFS(osvfs.FS())
		session := loader.NewSession(fsys)
		cfg := rslintconfig.RslintConfig{{
			LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"q/tsconfig.json", "p/tsconfig.json"},
				},
			},
		}}
		loads, err := session.PlanLoads(loader.ProjectBuildRequest{
			Configs: map[string]rslintconfig.RslintConfig{root: cfg},
			Scope:   loader.AllDeclared,
			OneShot: true,
		}, root, true)
		if err != nil || len(loads) != 2 {
			t.Fatalf("PlanLoads = (%d, %v), want (2, nil)", len(loads), err)
		}

		var observed []string
		var pinned *atomic.Pointer[func(string) (string, bool)]
		pinned = wrapLoadsWithReconciliation(
			loads,
			session,
			nil,
			func(binding loader.LoadResult, snapshotReader func(string) (string, bool)) (loader.LoadResult, error) {
				if pinned.Load() == nil {
					t.Error("pinned snapshot reader was cleared before reconcile finished")
				}
				if snapshotReader == nil {
					t.Fatal("expected non-nil snapshotReader during reconcile")
				}
				text, ok := snapshotReader(sharedPath)
				if !ok {
					t.Fatalf("snapshotReader(%q) failed", sharedPath)
				}
				observed = append(observed, text)
				return binding, nil
			},
		)
		if pinned.Load() == nil {
			t.Fatal("expected pinned snapshot reader before loads run")
		}

		if _, err := loads[0].Load(); err != nil {
			t.Fatalf("loads[0].Load: %v", err)
		}
		if pinned.Load() == nil {
			t.Fatal("pinned snapshot reader cleared before final load ran")
		}

		// Mutate shared.ts before loads[1] runs; loads[1]'s loadFn still reads
		// the pre-prune snapshot, then prunes session snapshots in its defer
		// before reconcile runs.
		if err := os.WriteFile(filepath.Join(rawDir, "shared.ts"), []byte("export const value = 'after';\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := loads[1].Load(); err != nil {
			t.Fatalf("loads[1].Load: %v", err)
		}
		if pinned.Load() != nil {
			t.Fatal("pinned snapshot reader was not cleared after all loads completed")
		}
		if sessionText, ok := session.ReadSnapshotFile(sharedPath); !ok || sessionText != "export const value = 'after';\n" {
			t.Fatalf("session.ReadSnapshotFile after one-shot prune = (%q, %v), want post-mutation disk content", sessionText, ok)
		}
		if len(observed) != 2 || observed[0] != "export const value = 'before';\n" || observed[1] != "export const value = 'before';\n" {
			t.Fatalf("reconcile observed = %q, want both loads to read frozen pre-load snapshot", observed)
		}

		// Also verify the pinned reader is cleared when a load fails with an error.
		boom := errors.New("load failed")
		errLoads := []loader.ProgramLoad{
			{Load: func() (loader.LoadResult, error) { return loader.LoadResult{}, boom }},
			{Load: func() (loader.LoadResult, error) { return loader.LoadResult{}, nil }},
		}
		errPinned := wrapLoadsWithReconciliation(
			errLoads,
			session,
			nil,
			func(binding loader.LoadResult, _ func(string) (string, bool)) (loader.LoadResult, error) {
				return binding, nil
			},
		)
		if _, err := errLoads[0].Load(); !errors.Is(err, boom) {
			t.Fatalf("errLoads[0].Load err = %v, want %v", err, boom)
		}
		if errPinned.Load() == nil {
			t.Fatal("errPinned cleared before second load ran")
		}
		if _, err := errLoads[1].Load(); err != nil {
			t.Fatalf("errLoads[1].Load err = %v, want nil", err)
		}
		if errPinned.Load() != nil {
			t.Fatal("errPinned was not cleared after all loads finished with an error")
		}
	})
}

func TestHandleLint_SingleProjectLocalReconciliationReusesUnchangedASTs(t *testing.T) {
	for _, fixMode := range []bool{false, true} {
		mode := "lint"
		if fixMode {
			mode = "fix"
		}
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			pDir := filepath.Join(root, "p")
			if err := os.MkdirAll(pDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeProgramTestFiles(t, root, map[string]string{
				"shared.ts":            "export declare function read(): Promise<void>;\n",
				"p/tsconfig.json":      `{"compilerOptions":{"target":"ES2022","strict":true,"module":"ESNext","moduleResolution":"Bundler","preserveSymlinks":true},"files":["main.ts","pkg_b/index.ts"]}`,
				"p/main.ts":            "import './pkg_a/entry';\nimport './pkg_b/entry';\nimport { read } from '../shared';\nread();\n",
				"p/pkg_a/package.json": `{"name":"same-pkg","version":"1.0.0","exports":{".":"./index.ts"}}`,
				"p/pkg_a/entry.ts":     "import 'same-pkg';\n",
				"p/pkg_a/index.ts":     "export const disk = 0;\n",
				"p/pkg_b/package.json": `{"name":"same-pkg","version":"1.0.0","exports":{".":"./index.ts"}}`,
				"p/pkg_b/entry.ts":     "import 'same-pkg';\n",
			})
			pRealPkgIndex := filepath.Join(pDir, "pkg_a", "index.ts")
			pSubPkgIndex := filepath.Join(pDir, "pkg_b", "index.ts")
			if err := os.Symlink(pRealPkgIndex, pSubPkgIndex); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			config := json.RawMessage(`[{
				"files":["**/*.ts"],
				"plugins":["@typescript-eslint"],
				"languageOptions":{"parserOptions":{"project":["./p/tsconfig.json"]}},
				"rules":{
					"@typescript-eslint/no-floating-promises":"error"
				}
			}]`)

			var (
				mu                sync.Mutex
				reconcileBefore   *lintprogram.Program
				reconcileAfter    *lintprogram.Program
				reconcileRebuilds atomic.Int32
			)
			handler := &Handler{
				onReconcileRebuild: func() {
					reconcileRebuilds.Add(1)
				},
				onReconcileProgram: func(before, after *lintprogram.Program) {
					mu.Lock()
					if reconcileBefore == nil {
						reconcileBefore = before
						reconcileAfter = after
					}
					mu.Unlock()
				},
			}

			response, err := handler.HandleLintWithContext(t.Context(), api.LintRequest{
				Files:            []string{pSubPkgIndex, filepath.Join(pDir, "main.ts")},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					pSubPkgIndex:  "import { read } from '../../shared';\nread();\n",
					pRealPkgIndex: "export const sibling = 'B';\n",
				},
				Fix: fixMode,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext(%s): %v", mode, err)
			}
			if got := reconcileRebuilds.Load(); got == 0 {
				t.Fatalf("onReconcileRebuild calls = %d, want >= 1", got)
			}
			mu.Lock()
			gotBefore := reconcileBefore
			gotAfter := reconcileAfter
			mu.Unlock()
			if gotBefore == nil || gotAfter == nil {
				t.Fatal("expected before and after Programs from onReconcileProgram")
			}

			normPMain := tspath.NormalizePath(filepath.Join(pDir, "main.ts"))
			normShared := tspath.NormalizePath(filepath.Join(root, "shared.ts"))
			beforeMain := gotBefore.GetSourceFile(normPMain)
			afterMain := gotAfter.GetSourceFile(normPMain)
			if beforeMain == nil || afterMain != beforeMain {
				t.Fatalf("%s: reconciliation did not reuse p/main.ts AST pointer: before=%p after=%p", mode, beforeMain, afterMain)
			}
			beforeShared := gotBefore.GetSourceFile(normShared)
			afterShared := gotAfter.GetSourceFile(normShared)
			if beforeShared == nil || afterShared != beforeShared {
				t.Fatalf("%s: reconciliation did not reuse shared.ts AST pointer: before=%p after=%p", mode, beforeShared, afterShared)
			}
			floatingFiles := map[string]bool{}
			for _, diag := range response.Diagnostics {
				if diag.RuleName == "@typescript-eslint/no-floating-promises" {
					floatingFiles[diag.FilePath] = true
				}
			}
			if !floatingFiles["p/pkg_b/index.ts"] || !floatingFiles["p/main.ts"] {
				t.Fatalf("%s: floating-promises files = %v, want both p/pkg_b/index.ts and p/main.ts", mode, floatingFiles)
			}
		})
	}
}

type nextSourceFSCountingVFS struct {
	vfs.FS
	renewals *atomic.Int32
}

var (
	_ hostfs.SourceView               = (*nextSourceFSCountingVFS)(nil)
	_ hostfs.SourceSnapshotFSProvider = (*nextSourceFSCountingVFS)(nil)
	_ utils.BOMSource                 = (*nextSourceFSCountingVFS)(nil)
)

func (f *nextSourceFSCountingVFS) SourceSnapshotFS() vfs.FS { return f.FS }

func (f *nextSourceFSCountingVFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, path)
}

func (f *nextSourceFSCountingVFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.FS, timestampsOnly)
}

func (f *nextSourceFSCountingVFS) NextSourceFS() vfs.FS {
	f.renewals.Add(1)
	return &nextSourceFSCountingVFS{
		FS:       hostfs.NextSourceFS(f.FS),
		renewals: f.renewals,
	}
}

func TestHandleLint_SingleSourceGenerationRenewalOnCleanup(t *testing.T) {
	t.Run("lint_two_files_zero_rules", func(t *testing.T) {
		root := t.TempDir()
		aPath := filepath.Join(root, "a.ts")
		bPath := filepath.Join(root, "b.ts")
		writeProgramTestFiles(t, root, map[string]string{
			"a.ts": "export const a = 1;\n",
			"b.ts": "export const b = 2;\n",
		})

		var renewals atomic.Int32
		handler := &Handler{
			wrapSourceFS: func(fs vfs.FS) vfs.FS {
				return &nextSourceFSCountingVFS{FS: fs, renewals: &renewals}
			},
		}
		resp, err := handler.HandleLintWithContext(t.Context(), api.LintRequest{
			Files:            []string{aPath, bPath},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           json.RawMessage(`[{"files":["**/*.ts"]}]`),
			FileContents: map[string]string{
				aPath: "export const a = 10;\n",
				bPath: "export const b = 20;\n",
			},
			Fix: false,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if len(resp.LintedFiles) != 2 || len(resp.Diagnostics) != 0 {
			t.Fatalf("resp = (files=%v, diags=%d), want 2 files and 0 diagnostics", resp.LintedFiles, len(resp.Diagnostics))
		}
		if got := renewals.Load(); got != 1 {
			t.Fatalf("NextSourceFS renewals = %d, want 1", got)
		}
	})

	t.Run("fix_no_edits_two_files_zero_rules", func(t *testing.T) {
		root := t.TempDir()
		aPath := filepath.Join(root, "a.ts")
		bPath := filepath.Join(root, "b.ts")
		writeProgramTestFiles(t, root, map[string]string{
			"a.ts": "export const a = 1;\n",
			"b.ts": "export const b = 2;\n",
		})

		var renewals atomic.Int32
		handler := &Handler{
			wrapSourceFS: func(fs vfs.FS) vfs.FS {
				return &nextSourceFSCountingVFS{FS: fs, renewals: &renewals}
			},
		}
		resp, err := handler.HandleLintWithContext(t.Context(), api.LintRequest{
			Files:            []string{aPath, bPath},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           json.RawMessage(`[{"files":["**/*.ts"]}]`),
			FileContents: map[string]string{
				aPath: "export const a = 10;\n",
				bPath: "export const b = 20;\n",
			},
			Fix: true,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if len(resp.LintedFiles) != 2 || len(resp.Diagnostics) != 0 {
			t.Fatalf("resp = (files=%v, diags=%d), want 2 files and 0 diagnostics", resp.LintedFiles, len(resp.Diagnostics))
		}
		if got := renewals.Load(); got != 1 {
			t.Fatalf("NextSourceFS renewals = %d, want 1", got)
		}
	})

	t.Run("streamed_multi_project_lint_zero_rules", func(t *testing.T) {
		root := t.TempDir()
		pFile := filepath.Join(root, "p", "a.ts")
		qFile := filepath.Join(root, "q", "b.ts")
		writeProgramTestFiles(t, root, map[string]string{
			"p/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
			"p/a.ts":          "export const a = 1;\n",
			"q/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
			"q/b.ts":          "export const b = 2;\n",
		})

		var renewals atomic.Int32
		var generationBindings atomic.Int32
		handler := &Handler{
			wrapSourceFS: func(fs vfs.FS) vfs.FS {
				return &nextSourceFSCountingVFS{FS: fs, renewals: &renewals}
			},
			onGenerationBinding: func(int) {
				generationBindings.Add(1)
			},
		}
		resp, err := handler.HandleLintWithContext(t.Context(), api.LintRequest{
			Files:            []string{pFile, qFile},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config: json.RawMessage(`[{
				"files":["**/*.ts"],
				"languageOptions":{"parserOptions":{"project":["./p/tsconfig.json","./q/tsconfig.json"]}}
			}]`),
			FileContents: map[string]string{
				pFile: "export const a = 10;\n",
				qFile: "export const b = 20;\n",
			},
			Fix: false,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if len(resp.LintedFiles) != 2 || len(resp.Diagnostics) != 0 {
			t.Fatalf("resp = (files=%v, diags=%d), want 2 files and 0 diagnostics", resp.LintedFiles, len(resp.Diagnostics))
		}
		if got := generationBindings.Load(); got != 2 {
			t.Fatalf("onGenerationBinding calls = %d, want 2 (streamed multi-project path)", got)
		}
		if got := renewals.Load(); got != 1 {
			t.Fatalf("NextSourceFS renewals = %d, want 1", got)
		}
	})

	t.Run("canceled_context_still_cleans_up_once", func(t *testing.T) {
		root := t.TempDir()
		aPath := filepath.Join(root, "a.ts")
		writeProgramTestFiles(t, root, map[string]string{
			"a.ts": "export const a = 1;\n",
		})

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		var renewals atomic.Int32
		handler := &Handler{
			wrapSourceFS: func(fs vfs.FS) vfs.FS {
				return &nextSourceFSCountingVFS{FS: fs, renewals: &renewals}
			},
		}
		_, err := handler.HandleLintWithContext(ctx, api.LintRequest{
			Files:            []string{aPath},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           json.RawMessage(`[{"files":["**/*.ts"]}]`),
			FileContents: map[string]string{
				aPath: "export const a = 10;\n",
			},
			Fix: false,
		}, nil)
		if err == nil {
			t.Fatal("expected error for canceled context")
		}
		if got := renewals.Load(); got != 1 {
			t.Fatalf("NextSourceFS renewals on canceled context = %d, want 1", got)
		}
	})
}

func BenchmarkScopedOverrideVFS_FourProjectsLargeOverlay(b *testing.B) {
	root := tspath.NormalizePath(b.TempDir())
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = tspath.NormalizePath(resolved)
	}
	baseFiles := make(map[string]string, 10000)
	for i := range 10000 {
		baseFiles[fmt.Sprintf("%s/file_%05d.ts", root, i)] = "export const x = 1;\n"
	}
	diskFS := projectfs.NewCachedDiskFS()
	baseFS, _ := hostfs.NewOverlayVFS(diskFS, baseFiles).(*hostfs.OverlayVFS)
	corrections := make([]map[string]selectedDirectBuffer, 4)
	for i := range 4 {
		sourcePath := fmt.Sprintf("%s/file_%05d.ts", root, i)
		corrections[i] = map[string]selectedDirectBuffer{
			sourcePath: {path: fmt.Sprintf("%s/chosen_%d.ts", root, i), content: "export const chosen = 2;\n"},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for i := range 4 {
			fs := newScopedOverrideVFS(diskFS, baseFS, nil, nil, corrections[i], nil)
			if _, ok := fs.ReadFile(tspath.RootedFilePathFromAbsolute(fmt.Sprintf("%s/file_%05d.ts", root, i))); !ok {
				b.Fatal("expected overridden file")
			}
		}
	}
}

func TestHandleLint_ReconciledSymlinkImportPreservesTypeAndExplicitControl(t *testing.T) {
	nullableDecl := "export declare function read(): string | null;\n"
	nonNullDecl := "export declare function read(): string;\n"
	mainSrc := "import { read as direct } from './real';\n" +
		"import { read as link } from './third';\n" +
		"export const a: string = direct()!;\n" +
		"export const b: string = link()!;\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{"@typescript-eslint/no-unnecessary-type-assertion":"error"}
	}]`)

	for _, tc := range []struct {
		name              string
		thirdExplicitBuf  string
		wantUnnecessaryOn bool
	}{
		{
			name:              "unbuffered_third_symlink_inherits_reconciled_target_buffer",
			thirdExplicitBuf:  "",
			wantUnnecessaryOn: false,
		},
		{
			name:              "explicit_third_buffer_retains_direct_precedence",
			thirdExplicitBuf:  nonNullDecl,
			wantUnnecessaryOn: true,
		},
	} {
		for _, fixMode := range []bool{false, true} {
			mode := "lint"
			if fixMode {
				mode = "fix"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				if resolved, err := filepath.EvalSymlinks(root); err == nil {
					root = resolved
				}
				writeProgramTestFiles(t, root, map[string]string{
					"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["real.ts","main.ts"]}`,
					"real.ts":       nullableDecl,
					"main.ts":       mainSrc,
				})
				realPath := filepath.Join(root, "real.ts")
				chosenPath := filepath.Join(root, "chosen.ts")
				thirdPath := filepath.Join(root, "third.ts")
				mainPath := filepath.Join(root, "main.ts")
				if err := os.Symlink(realPath, chosenPath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				if err := os.Symlink(realPath, thirdPath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}

				fileContents := map[string]string{
					chosenPath: nullableDecl,
					realPath:   nonNullDecl,
				}
				if tc.thirdExplicitBuf != "" {
					fileContents[thirdPath] = tc.thirdExplicitBuf
				}

				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					Files:            []string{chosenPath, mainPath},
					WorkingDirectory: root,
					ConfigDirectory:  root,
					Config:           config,
					FileContents:     fileContents,
					Fix:              fixMode,
				}, nil)
				if err != nil {
					t.Fatalf("HandleLintWithContext: %v", err)
				}

				if !tc.wantUnnecessaryOn {
					if len(response.Diagnostics) != 0 {
						t.Fatalf("diagnostics = %+v, want none (both assertions required)", response.Diagnostics)
					}
					if got, edited := response.Output["main.ts"]; edited {
						t.Fatalf("Output[main.ts] = %q, want both assertions preserved", got)
					}
					return
				}

				if fixMode {
					want := "import { read as direct } from './real';\n" +
						"import { read as link } from './third';\n" +
						"export const a: string = direct()!;\n" +
						"export const b: string = link();\n"
					if got := response.Output["main.ts"]; got != want {
						t.Fatalf("Output[main.ts] = %q, want %q", got, want)
					}
				} else {
					if len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != "main.ts" {
						t.Fatalf("diagnostics = %+v, want 1 unnecessary assertion on explicit third.ts import", response.Diagnostics)
					}
				}
			})
		}
	}

	t.Run("symlinked_config_dir_unbuffered_third_symlink", func(t *testing.T) {
		base := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(base); err == nil {
			base = resolved
		}
		actualDir := filepath.Join(base, "actual")
		workDir := filepath.Join(base, "work")
		if err := os.MkdirAll(actualDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(actualDir, workDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		writeProgramTestFiles(t, actualDir, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["real.ts","main.ts"]}`,
			"real.ts":       nullableDecl,
			"main.ts":       mainSrc,
		})
		actualReal := filepath.Join(actualDir, "real.ts")
		if err := os.Symlink(actualReal, filepath.Join(actualDir, "chosen.ts")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := os.Symlink(actualReal, filepath.Join(actualDir, "third.ts")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}

		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            []string{filepath.Join(workDir, "chosen.ts"), filepath.Join(workDir, "main.ts")},
			WorkingDirectory: workDir,
			ConfigDirectory:  workDir,
			Config:           config,
			FileContents: map[string]string{
				filepath.Join(workDir, "chosen.ts"): nullableDecl,
				filepath.Join(workDir, "real.ts"):   nonNullDecl,
			},
			Fix: true,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if len(response.Diagnostics) != 0 {
			t.Fatalf("diagnostics = %+v, want none", response.Diagnostics)
		}
		if got, edited := response.Output["main.ts"]; edited {
			t.Fatalf("Output[main.ts] = %q, want both assertions preserved", got)
		}
	})

	if !projectfs.NewCachedDiskFS().CaseSensitivity().IsCaseSensitive() {
		t.Run("patterns_case_variant_and_dir_symlink_unbuffered_third", func(t *testing.T) {
			root := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			pDir := filepath.Join(root, "p")
			rightDir := filepath.Join(root, "right")
			if err := os.MkdirAll(pDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(pDir, rightDir); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			writeProgramTestFiles(t, root, map[string]string{
				"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["p/Entry.ts","main.ts"]}`,
				"p/Entry.ts":    nullableDecl,
				"main.ts": "import { read as direct } from './p/Entry';\n" +
					"import { read as link } from './p/third';\n" +
					"export const a: string = direct()!;\n" +
					"export const b: string = link()!;\n",
			})
			if err := os.Symlink(filepath.Join(pDir, "Entry.ts"), filepath.Join(pDir, "third.ts")); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Patterns:         []string{"p/entry.ts", "main.ts"},
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           config,
				FileContents: map[string]string{
					filepath.Join(pDir, "entry.ts"):     nullableDecl,
					filepath.Join(rightDir, "Entry.ts"): nonNullDecl,
				},
				Fix: true,
			}, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if len(response.Diagnostics) != 0 {
				t.Fatalf("diagnostics = %+v, want none", response.Diagnostics)
			}
			if got, edited := response.Output["main.ts"]; edited {
				t.Fatalf("Output[main.ts] = %q, want both assertions preserved", got)
			}
		})
	}
}

func TestHandleLint_ReconciledLeafSymlinkPreservesBackingBufferForSiblingLinks(t *testing.T) {
	promiseDecl := "export declare function read(): Promise<void>;\n"
	voidDecl := "export declare function read(): void;\n"
	nullableDecl := "export declare function read(): string | null;\n"
	nonNullDecl := "export declare function read(): string;\n"

	floatingMain := "import { read as direct } from './real';\n" +
		"import { read as link } from './third';\n" +
		"direct();\n" +
		"link();\n"
	nullableMain := "import { read as direct } from './real';\n" +
		"import { read as link } from './third';\n" +
		"export const a: string = direct()!;\n" +
		"export const b: string = link()!;\n"

	floatingConfig := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{"@typescript-eslint/no-floating-promises":"error"}
	}]`)
	assertionConfig := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{"@typescript-eslint/no-unnecessary-type-assertion":"error"}
	}]`)

	setupLeafSymlinkFixture := func(t *testing.T, realSrc string, mainSrc string) (string, string, string, string) {
		t.Helper()
		root := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		writeProgramTestFiles(t, root, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["alias.ts","main.ts"]}`,
			"real.ts":       realSrc,
			"main.ts":       mainSrc,
		})
		realPath := filepath.Join(root, "real.ts")
		aliasPath := filepath.Join(root, "alias.ts")
		chosenPath := filepath.Join(root, "chosen.ts")
		thirdPath := filepath.Join(root, "third.ts")
		mainPath := filepath.Join(root, "main.ts")
		for _, linkPath := range []string{aliasPath, chosenPath, thirdPath} {
			if err := os.Symlink(realPath, linkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		}
		return root, realPath, chosenPath, mainPath
	}

	t.Run("files_floating_promises", func(t *testing.T) {
		root, realPath, chosenPath, mainPath := setupLeafSymlinkFixture(t, promiseDecl, floatingMain)
		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            []string{chosenPath, mainPath},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           floatingConfig,
			FileContents: map[string]string{
				realPath:   promiseDecl,
				chosenPath: voidDecl,
			},
			Fix: false,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		var floatingCount int
		for _, diag := range response.Diagnostics {
			if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
				floatingCount++
			}
		}
		if floatingCount != 2 {
			t.Fatalf("floating-promises count = %d (diagnostics=%+v), want 2 (both direct() and link())", floatingCount, response.Diagnostics)
		}
	})

	for _, usePatterns := range []bool{false, true} {
		name := "files_nullable_autofix"
		if usePatterns {
			name = "patterns_nullable_autofix"
		}
		t.Run(name, func(t *testing.T) {
			root, realPath, chosenPath, mainPath := setupLeafSymlinkFixture(t, nullableDecl, nullableMain)
			req := api.LintRequest{
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           assertionConfig,
				FileContents: map[string]string{
					realPath:   nullableDecl,
					chosenPath: nonNullDecl,
				},
				Fix: true,
			}
			if usePatterns {
				req.Patterns = []string{"chosen.ts", "main.ts"}
			} else {
				req.Files = []string{chosenPath, mainPath}
			}
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), req, nil)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if len(response.Diagnostics) != 0 {
				t.Fatalf("diagnostics = %+v, want none (both assertions required)", response.Diagnostics)
			}
			if got, edited := response.Output["main.ts"]; edited {
				t.Fatalf("Output[main.ts] = %q, want both assertions preserved", got)
			}
		})
	}

	t.Run("symlinked_config_dir_leaf_symlink_preserves_backing_buffer", func(t *testing.T) {
		base := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(base); err == nil {
			base = resolved
		}
		actualDir := filepath.Join(base, "actual")
		workDir := filepath.Join(base, "work")
		if err := os.MkdirAll(actualDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(actualDir, workDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		writeProgramTestFiles(t, actualDir, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["alias.ts","main.ts"]}`,
			"real.ts":       nullableDecl,
			"main.ts":       nullableMain,
		})
		actualReal := filepath.Join(actualDir, "real.ts")
		for _, name := range []string{"alias.ts", "chosen.ts", "third.ts"} {
			if err := os.Symlink(actualReal, filepath.Join(actualDir, name)); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		}

		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            []string{filepath.Join(workDir, "chosen.ts"), filepath.Join(workDir, "main.ts")},
			WorkingDirectory: workDir,
			ConfigDirectory:  workDir,
			Config:           assertionConfig,
			FileContents: map[string]string{
				filepath.Join(workDir, "real.ts"):   nullableDecl,
				filepath.Join(workDir, "chosen.ts"): nonNullDecl,
			},
			Fix: true,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if len(response.Diagnostics) != 0 {
			t.Fatalf("diagnostics = %+v, want none (both assertions required)", response.Diagnostics)
		}
		if got, edited := response.Output["main.ts"]; edited {
			t.Fatalf("Output[main.ts] = %q, want both assertions preserved", got)
		}
	})

	t.Run("dir_symlink_reconcile_preserves_explicit_backing_buffer", func(t *testing.T) {
		root := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		pDir := filepath.Join(root, "p")
		leftDir := filepath.Join(root, "left")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(pDir, leftDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		writeProgramTestFiles(t, root, map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["left/real.ts","main.ts"]}`,
			"p/real.ts":     nullableDecl,
			"main.ts": "import { read as direct } from './p/real';\n" +
				"import { read as link } from './p/third';\n" +
				"export const a: string = direct()!;\n" +
				"export const b: string = link()!;\n",
		})
		realPath := filepath.Join(pDir, "real.ts")
		chosenPath := filepath.Join(root, "chosen.ts")
		thirdPath := filepath.Join(pDir, "third.ts")
		for _, linkPath := range []string{chosenPath, thirdPath} {
			if err := os.Symlink(realPath, linkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		}

		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            []string{chosenPath, filepath.Join(root, "main.ts")},
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Config:           assertionConfig,
			FileContents: map[string]string{
				realPath:   nullableDecl,
				chosenPath: nonNullDecl,
			},
			Fix: true,
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		if len(response.Diagnostics) != 0 {
			t.Fatalf("diagnostics = %+v, want none (both assertions required)", response.Diagnostics)
		}
		if got, edited := response.Output["main.ts"]; edited {
			t.Fatalf("Output[main.ts] = %q, want both assertions preserved", got)
		}
	})
}

type countingProbeVFS struct {
	vfs.FS
	prefix         string
	realpath       atomic.Int64
	absentRealpath atomic.Int64
	fileExists     atomic.Int64
}

func (f *countingProbeVFS) matchesModuleProbe(path string) (matched bool, absentCandidate bool) {
	norm := tspath.NormalizePath(path)
	rest, ok := strings.CutPrefix(norm, f.prefix)
	if !ok || !strings.HasPrefix(rest, "m") {
		return false, false
	}
	return true, !strings.HasSuffix(rest, ".js")
}

func (f *countingProbeVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if matched, absent := f.matchesModuleProbe(path.AsString()); matched {
		f.realpath.Add(1)
		if absent {
			f.absentRealpath.Add(1)
		}
	}
	return f.FS.Realpath(path)
}

func (f *countingProbeVFS) FileExists(path tspath.RootedFilePath) bool {
	if matched, _ := f.matchesModuleProbe(path.AsString()); matched {
		f.fileExists.Add(1)
	}
	return f.FS.FileExists(path)
}

func TestScopedOverrideVFS_NoDuplicateRealpathOnUnrelatedImports(t *testing.T) {
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	normRoot := tspath.NormalizePath(root)
	modsDir := filepath.Join(root, "mods")
	if err := os.MkdirAll(modsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const moduleCount = 80
	var mainBuf strings.Builder
	files := map[string]string{
		"tsconfig.json": `{"compilerOptions":{"target":"ES2022","allowJs":true,"module":"CommonJS","moduleResolution":"Node","strict":true},"files":["real.ts","main.ts"]}`,
		"real.ts":       "export const x = 1;\n",
	}
	for i := range moduleCount {
		files[fmt.Sprintf("mods/m%02d.js", i)] = fmt.Sprintf("export const v%02d = %d;\n", i, i)
		fmt.Fprintf(&mainBuf, "import { v%02d } from './mods/m%02d';\n", i, i)
	}
	mainBuf.WriteString("export const total = v00;\n")
	files["main.ts"] = mainBuf.String()
	writeProgramTestFiles(t, root, files)

	realPath := tspath.ResolvePath(normRoot, "real.ts")
	chosenPath := tspath.ResolvePath(normRoot, "chosen.ts")
	if err := os.Symlink(filepath.Join(root, "real.ts"), filepath.Join(root, "chosen.ts")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	directFileContents := map[string]string{
		chosenPath: "export const x = 2;\n",
		realPath:   "export const x = 1;\n",
	}
	diskFS := projectfs.NewCachedDiskFS()
	counter := &countingProbeVFS{
		FS:     diskFS,
		prefix: tspath.ResolvePath(normRoot, "mods") + "/",
	}
	rslintCfg := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
			},
		},
		Rules: rslintconfig.Rules{"no-var": "error"},
	}}
	rslintCfg = rslintconfig.ConfigWithResolvedBasePaths(rslintCfg, normRoot)
	targetFiles := []rslintconfig.PathIdentity{
		{Path: chosenPath, CanonicalPath: realPath},
		{Path: tspath.ResolvePath(normRoot, "main.ts"), CanonicalPath: tspath.ResolvePath(normRoot, "main.ts")},
	}
	gitPolicy := rslintconfig.CollectGitPolicy(rslintCfg, normRoot, diskFS, targetFiles, nil)
	plan, err := target.Resolve(target.Request{
		Config:          rslintCfg,
		ConfigDirectory: normRoot,
		ScanRoot:        normRoot,
		FS:              diskFS,
		Files:           targetFiles,
		GitPolicy:       gitPolicy,
	})
	if err != nil {
		t.Fatalf("target.Resolve: %v", err)
	}
	resolver := configLint.NewResolver(configLint.ResolverOptions{
		Config:               rslintCfg,
		ConfigDirectory:      normRoot,
		DefaultRootDirectory: normRoot,
		Catalog:              rules.All(),
		PathSpaces:           plan.PathSpaces(),
		GitPolicy:            plan.GitPolicy(),
		FS:                   diskFS,
	})
	policies, err := resolver.ProjectPolicies(plan.Files, false)
	if err != nil {
		t.Fatalf("ProjectPolicies: %v", err)
	}
	projectReq := loader.ProjectBuildRequest{
		Configs:  map[string]rslintconfig.RslintConfig{normRoot: rslintCfg},
		Targets:  plan,
		Policies: policies,
		Scope:    loader.Targeted,
	}
	frozenFS, err := loader.WithFrozenIO(counter, plan.PathSpaces(), plan.Files)
	if err != nil {
		t.Fatalf("WithFrozenIO: %v", err)
	}
	overlay := buildProgramOverlay(directFileContents, plan.Files, diskFS, normRoot, normRoot, nil, false)
	baseOverlay, _ := hostfs.NewOverlayVFS(frozenFS, overlay.files).(*hostfs.OverlayVFS)

	session := loader.NewSession(baseOverlay)
	projects, err := session.BuildProjects(projectReq)
	if err != nil {
		t.Fatalf("initial BuildProjects: %v", err)
	}
	if _, err := session.LoadAPI(projects, plan, normRoot, false); err != nil {
		t.Fatalf("initial LoadAPI: %v", err)
	}
	initialRealpath := counter.realpath.Load()
	initialAbsentRealpath := counter.absentRealpath.Load()
	initialFileExists := counter.fileExists.Load()

	counter.realpath.Store(0)
	counter.absentRealpath.Store(0)
	counter.fileExists.Store(0)
	scopedFS := newScopedOverrideVFS(
		frozenFS,
		baseOverlay,
		session.SnapshotReader(),
		nil,
		map[string]selectedDirectBuffer{
			realPath: {path: chosenPath, content: directFileContents[chosenPath]},
		},
		directFileContents,
	)
	localSession := loader.NewSession(scopedFS)
	localProjects, err := localSession.BuildProjects(projectReq)
	if err != nil {
		t.Fatalf("local BuildProjects: %v", err)
	}
	if _, err := localSession.LoadAPI(localProjects, plan, normRoot, false); err != nil {
		t.Fatalf("local LoadAPI: %v", err)
	}
	rebuildRealpath := counter.realpath.Load()
	rebuildAbsentRealpath := counter.absentRealpath.Load()
	rebuildFileExists := counter.fileExists.Load()

	if rebuildFileExists != initialFileExists {
		t.Fatalf("rebuild FileExists = %d, initial = %d", rebuildFileExists, initialFileExists)
	}
	if rebuildAbsentRealpath != initialAbsentRealpath {
		t.Fatalf("rebuild absent-candidate Realpath = %d, initial = %d (want 1 Realpath per absent candidate)", rebuildAbsentRealpath, initialAbsentRealpath)
	}
	if rebuildRealpath != initialRealpath {
		t.Fatalf("rebuild Realpath = %d, initial = %d (want exact OverlayVFS parity without duplicate Realpath)", rebuildRealpath, initialRealpath)
	}
}

type parentCountingVFS struct {
	vfs.FS
	targetParent string
	parentCalls  int
}

func (f *parentCountingVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if tspath.NormalizePath(path.AsString()) == f.targetParent {
		f.parentCalls++
	}
	return f.FS.Realpath(path)
}

func TestScopedOverrideVFS_StatAllocationsAndBatchParentRealpath(t *testing.T) {
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	actualDir := filepath.Join(base, "actual")
	workDir := filepath.Join(base, "work")
	if err := os.MkdirAll(actualDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(actualDir, workDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	const count = 80
	files := make(map[string]string, count)
	mismatches := make(map[string]selectedDirectBuffer, count)
	normWork := tspath.NormalizePath(workDir)
	for i := range count {
		name := fmt.Sprintf("f%02d.ts", i)
		files[name] = "export const disk = 0;\n"
		workPath := tspath.ResolvePath(normWork, name)
		mismatches[workPath] = selectedDirectBuffer{
			path:    workPath,
			content: utils.BOM + "export const overridden = 12345;\n",
		}
	}
	writeProgramTestFiles(t, actualDir, files)

	diskFS := projectfs.NewCachedDiskFS()
	counter := &parentCountingVFS{
		FS:           diskFS,
		targetParent: normWork,
	}
	baseOverlay, _ := hostfs.NewOverlayVFS(counter, map[string]string{}).(*hostfs.OverlayVFS)
	scoped := newScopedOverrideVFS(counter, baseOverlay, nil, nil, mismatches, nil)
	if counter.parentCalls != 1 {
		t.Fatalf("parent Realpath calls for %d reconciled files = %d, want 1", count, counter.parentCalls)
	}

	probePath := tspath.ResolvePath(normWork, "f00.ts")
	rootedProbe := tspath.RootedPathFromNormalized(probePath)
	info := scoped.Stat(rootedProbe)
	wantSize := int64(len("export const overridden = 12345;\n"))
	if info == nil || info.Size() != wantSize {
		t.Fatalf("Stat(%s) = %+v, want size %d", probePath, info, wantSize)
	}
	allocs := testing.AllocsPerRun(100, func() {
		if got := scoped.Stat(rootedProbe); got == nil || got.Size() != wantSize {
			t.Fatalf("Stat(%s) = %+v, want size %d", probePath, got, wantSize)
		}
	})
	if allocs > 1 {
		t.Fatalf("Stat(%s) allocs = %.1f, want <= 1", probePath, allocs)
	}
}

func TestHandleLint_ReconciledExactMatchDoesNotCrossDistinctUnicodeFiles(t *testing.T) {
	if projectfs.NewCachedDiskFS().CaseSensitivity().IsCaseSensitive() {
		t.Skip("case-insensitive volume required")
	}
	promiseDecl := "export declare function read(): Promise<void>;\n"
	voidDecl := "export declare function read(): void;\n"
	dottedIName := "\u0130.ts"
	mainSrc := "import { read as direct } from './\u0130';\n" +
		"import { read as linked } from './third';\n" +
		"direct();\n" +
		"linked();\n"
	config := json.RawMessage(`[{
		"files":["**/*.ts"],
		"plugins":["@typescript-eslint"],
		"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
		"rules":{"@typescript-eslint/no-floating-promises":"error"}
	}]`)

	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	writeProgramTestFiles(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"target":"ES2022","strict":true},"files":["i.ts","main.ts"]}`,
		"i.ts":          promiseDecl,
		dottedIName:     promiseDecl,
		"main.ts":       mainSrc,
	})
	iPath := filepath.Join(root, "i.ts")
	dottedIPath := filepath.Join(root, dottedIName)
	infoI, errI := os.Stat(iPath)
	infoDotted, errD := os.Stat(dottedIPath)
	if errI != nil || errD != nil || os.SameFile(infoI, infoDotted) {
		t.Skip("filesystem does not keep i.ts and U+0130.ts as distinct files")
	}
	chosenPath := filepath.Join(root, "chosen.ts")
	thirdPath := filepath.Join(root, "third.ts")
	mainPath := filepath.Join(root, "main.ts")
	if err := os.Symlink(iPath, chosenPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(dottedIPath, thirdPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{chosenPath, mainPath},
		WorkingDirectory: root,
		ConfigDirectory:  root,
		Config:           config,
		FileContents: map[string]string{
			chosenPath: voidDecl,
			iPath:      promiseDecl,
		},
		Fix: false,
	}, nil)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	var floatingCount int
	for _, diag := range response.Diagnostics {
		if diag.FilePath == "main.ts" && diag.RuleName == "@typescript-eslint/no-floating-promises" {
			floatingCount++
		}
	}
	if floatingCount != 2 {
		t.Fatalf("floating-promises count = %d (diagnostics=%+v), want 2 (both direct() and linked())", floatingCount, response.Diagnostics)
	}
}

func BenchmarkAddEquivalentFileContentPaths_SingleChangedLargeProtectedMap(b *testing.B) {
	root := tspath.NormalizePath(b.TempDir())
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = tspath.NormalizePath(resolved)
	}
	diskFS := projectfs.NewCachedDiskFS()
	changedPath := fmt.Sprintf("%s/file_%06d.ts", root, 0)
	for _, n := range []int{10000, 100000} {
		b.Run(fmt.Sprintf("protected=%d", n), func(b *testing.B) {
			protected := make(map[string]string, n)
			for i := range n {
				p := fmt.Sprintf("%s/file_%06d.ts", root, i)
				protected[p] = p
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				changed := map[string]string{changedPath: "export const x = 2;\n"}
				addEquivalentFileContentPaths(changed, root, root, diskFS, protected)
			}
		})
	}
}

func BenchmarkBuildProgramOverlay_FlatDirectory(b *testing.B) {
	root := tspath.NormalizePath(b.TempDir())
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = tspath.NormalizePath(resolved)
	}
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			direct := make(map[string]string, n)
			targetPath := fmt.Sprintf("%s/file_%05d.ts", root, 0)
			for i := range n {
				p := fmt.Sprintf("%s/file_%05d.ts", root, i)
				direct[p] = "export const x = 1;\n"
			}
			selected := []target.File{{Path: targetPath, CanonicalPath: targetPath}}
			diskFS := projectfs.NewCachedDiskFS()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_ = buildProgramOverlay(direct, selected, diskFS, root, root, nil, false)
			}
		})
	}
}
