package rule_tester

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	maxFullOutputBytes  = 1000
	maxFullOutputLines  = 20
	maxSnippetLineBytes = 200
	snippetContextLines = 4
)

// splitsUTF8Rune reports whether byte offset lands strictly inside a valid
// multi-byte UTF-8 sequence in text. Matches internal/rule/context.go and
// internal/linter/source_code_fixer.go so non-UTF-8 continuation bytes
// (decoded as 1-byte U+FFFD) are not treated as splitting a multi-byte rune.
func splitsUTF8Rune(text string, offset int) bool {
	if offset <= 0 || offset >= len(text) || utf8.RuneStart(text[offset]) {
		return false
	}
	start := max(0, offset-3)
	for i := offset - 1; i >= start; i-- {
		if utf8.RuneStart(text[i]) {
			_, size := utf8.DecodeRuneInString(text[i:])
			return i+size > offset
		}
	}
	return false
}

// validateDiagnosticRanges verifies every emitted diagnostic range and every
// autofix/suggestion fix range against the BOM-free source text: in-bounds,
// non-inverted, aligned to UTF-8 rune boundaries, and free of intra-list fix
// overlaps (matching RuleContext and linter.NormalizeRuleFixes).
func validateDiagnosticRanges(code string, diagnostics []rule.RuleDiagnostic) []string {
	text := strings.TrimPrefix(code, utils.BOM)
	var violations []string

	for i, d := range diagnostics {
		label := fmt.Sprintf("diagnostic %d (%s)", i, d.Message.Id)
		pos, end := d.Range.Pos(), d.Range.End()
		switch {
		case pos < 0 || end < 0:
			violations = append(violations, fmt.Sprintf("%s: range [%d, %d) has negative offset (source len=%d)", label, pos, end, len(text)))
		case pos > end:
			violations = append(violations, fmt.Sprintf("%s: range [%d, %d) is inverted", label, pos, end))
		case end > len(text):
			violations = append(violations, fmt.Sprintf("%s: range [%d, %d) exceeds source length %d", label, pos, end, len(text)))
		default:
			if splitsUTF8Rune(text, pos) {
				violations = append(violations, fmt.Sprintf("%s: range start %d splits a multi-byte UTF-8 rune in [%d, %d)", label, pos, pos, end))
			}
			if splitsUTF8Rune(text, end) {
				violations = append(violations, fmt.Sprintf("%s: range end %d splits a multi-byte UTF-8 rune in [%d, %d)", label, end, pos, end))
			}
		}

		if fixes := d.Fixes(); len(fixes) > 0 {
			violations = append(violations, validateFixRanges(label+" autofix", text, fixes)...)
		}

		if d.Suggestions != nil {
			for sIdx, suggestion := range *d.Suggestions {
				if fixes := suggestion.Fixes(); len(fixes) > 0 {
					sLabel := fmt.Sprintf("%s suggestion %d (%s)", label, sIdx, suggestion.Message.Id)
					violations = append(violations, validateFixRanges(sLabel, text, fixes)...)
				}
			}
		}
	}

	return violations
}

func validateFixRanges(label string, text string, fixes []rule.RuleFix) []string {
	var violations []string
	for j, fix := range fixes {
		pos, end := fix.Range.Pos(), fix.Range.End()
		switch {
		case pos < -1 || end < 0:
			violations = append(violations, fmt.Sprintf("%s fix %d: range [%d, %d) is out of bounds (negative offset)", label, j, pos, end))
		case pos > end:
			violations = append(violations, fmt.Sprintf("%s fix %d: range [%d, %d) is inverted", label, j, pos, end))
		case end > len(text):
			violations = append(violations, fmt.Sprintf("%s fix %d: range [%d, %d) exceeds source length %d", label, j, pos, end, len(text)))
		default:
			if pos > 0 && splitsUTF8Rune(text, pos) {
				violations = append(violations, fmt.Sprintf("%s fix %d: range start %d splits a multi-byte UTF-8 rune in [%d, %d)", label, j, pos, pos, end))
			}
			if splitsUTF8Rune(text, end) {
				violations = append(violations, fmt.Sprintf("%s fix %d: range end %d splits a multi-byte UTF-8 rune in [%d, %d)", label, j, end, pos, end))
			}
		}
	}

	if len(violations) > 0 {
		return violations
	}

	if len(fixes) > 1 {
		sorted := slices.Clone(fixes)
		slices.SortStableFunc(sorted, func(a, b rule.RuleFix) int {
			if posCmp := cmp.Compare(a.Range.Pos(), b.Range.Pos()); posCmp != 0 {
				return posCmp
			}
			return cmp.Compare(a.Range.End(), b.Range.End())
		})
		for j := 1; j < len(sorted); j++ {
			prev := sorted[j-1].Range
			curr := sorted[j].Range
			if curr.Pos() < prev.End() {
				violations = append(violations, fmt.Sprintf("%s: overlapping fix ranges [%d, %d) and [%d, %d)", label, prev.Pos(), prev.End(), curr.Pos(), curr.End()))
			}
		}
	}

	if len(violations) == 0 {
		if _, ok := linter.NormalizeRuleFixes(text, fixes); !ok {
			violations = append(violations, label+": fixes rejected by NormalizeRuleFixes")
		}
	}

	return violations
}

func collectSourceFileSyntaxDiagnostics(sourceFile *ast.SourceFile) []*ast.Diagnostic {
	if sourceFile == nil {
		return nil
	}
	return slices.Concat(sourceFile.Diagnostics(), sourceFile.JSDiagnostics())
}

// validateReparseOutput re-parses an autofix or suggestion output with tsgo
// using the original test case's ParseOptions and ScriptKind. When the input
// file itself had zero tsgo syntactic diagnostics, the output must also parse
// cleanly with zero syntactic diagnostics.
func validateReparseOutput(label string, output string, originalSourceFile *ast.SourceFile) string {
	if originalSourceFile == nil {
		return ""
	}
	if len(collectSourceFileSyntaxDiagnostics(originalSourceFile)) > 0 {
		return ""
	}
	reparsed := parser.ParseSourceFile(
		originalSourceFile.ParseOptions(),
		strings.TrimPrefix(output, utils.BOM),
		originalSourceFile.ScriptKind,
	)
	syntaxDiags := collectSourceFileSyntaxDiagnostics(reparsed)
	if len(syntaxDiags) == 0 {
		return ""
	}
	return formatReparseErrors(label, reparsed, syntaxDiags, output)
}

func formatReparseErrors(label string, sourceFile *ast.SourceFile, diags []*ast.Diagnostic, output string) string {
	var b strings.Builder
	b.WriteString(label)
	b.WriteString(" produced invalid syntax:\n")
	firstLine := 1
	for i, d := range diags {
		line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(sourceFile, d.Pos())
		if i == 0 {
			firstLine = line + 1
		}
		fmt.Fprintf(&b, "  %d:%d TypeScript(TS%d): %s\n", line+1, int(col)+1, d.Code(), d.String())
	}
	b.WriteString("Output:\n")
	b.WriteString(formatOutputSnippet(output, firstLine))
	return b.String()
}

func formatOutputSnippet(output string, firstErrorLine int) string {
	lines := strings.Split(output, "\n")
	if len(output) <= maxFullOutputBytes && len(lines) <= maxFullOutputLines {
		return output
	}
	target := min(max(firstErrorLine, 1), max(len(lines), 1))
	start := max(0, target-1-snippetContextLines)
	end := min(len(lines), target+snippetContextLines)

	var b strings.Builder
	if start > 0 {
		b.WriteString("...\n")
	}
	for idx := start; idx < end; idx++ {
		if idx > start {
			b.WriteByte('\n')
		}
		line := strings.TrimSuffix(lines[idx], "\r")
		if len(line) > maxSnippetLineBytes {
			cut := maxSnippetLineBytes
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			line = line[:cut] + "..."
		}
		b.WriteString(strconv.Itoa(idx + 1))
		b.WriteString(" | ")
		b.WriteString(line)
	}
	if end < len(lines) {
		b.WriteString("\n...")
	}
	return b.String()
}

func equalRuleMessages(a, b rule.RuleMessage) bool {
	return a.Id == b.Id && a.Description == b.Description && maps.Equal(a.Data, b.Data)
}

func compareDiagnosticIdentity(prefix string, index int, a, b rule.RuleDiagnostic) []string {
	var diffs []string
	if a.RuleName != b.RuleName {
		diffs = append(diffs, fmt.Sprintf("%s diagnostic %d ruleName mismatch: %q vs %q", prefix, index, a.RuleName, b.RuleName))
	}
	if a.Message.Id != b.Message.Id {
		diffs = append(diffs, fmt.Sprintf("%s diagnostic %d messageId mismatch: %q vs %q", prefix, index, a.Message.Id, b.Message.Id))
	}
	if a.Message.Description != b.Message.Description {
		diffs = append(diffs, fmt.Sprintf("%s diagnostic %d message mismatch: %q vs %q", prefix, index, a.Message.Description, b.Message.Description))
	}
	if !maps.Equal(a.Message.Data, b.Message.Data) {
		diffs = append(diffs, fmt.Sprintf("%s diagnostic %d message data mismatch: %v vs %v", prefix, index, a.Message.Data, b.Message.Data))
	}
	if a.Range != b.Range {
		diffs = append(diffs, fmt.Sprintf("%s diagnostic %d range mismatch: [%d, %d) vs [%d, %d)", prefix, index, a.Range.Pos(), a.Range.End(), b.Range.Pos(), b.Range.End()))
	}
	if a.Severity != b.Severity {
		diffs = append(diffs, fmt.Sprintf("%s diagnostic %d severity mismatch: %v vs %v", prefix, index, a.Severity, b.Severity))
	}
	return diffs
}

// validateEditDemandInvariance verifies that running a rule under EditDemandNone
// produces the exact same diagnostics (count, order, ruleName, messageId,
// message, range, severity) as EditDemandAll, while omitting all fixes and
// suggestions.
func validateEditDemandInvariance(allDiagnostics, noneDiagnostics []rule.RuleDiagnostic) []string {
	var violations []string
	for i, d := range noneDiagnostics {
		if d.FixesPtr != nil {
			violations = append(violations, fmt.Sprintf("EditDemandNone invariant violated: diagnostic %d (%s) unexpectedly attached autofixes", i, d.Message.Id))
		}
		if d.Suggestions != nil {
			violations = append(violations, fmt.Sprintf("EditDemandNone invariant violated: diagnostic %d (%s) unexpectedly attached suggestions", i, d.Message.Id))
		}
	}
	if len(allDiagnostics) != len(noneDiagnostics) {
		violations = append(violations, fmt.Sprintf("EditDemand invariance violated: EditDemandAll reported %d diagnostic(s) but EditDemandNone reported %d", len(allDiagnostics), len(noneDiagnostics)))
	}
	for i := range min(len(allDiagnostics), len(noneDiagnostics)) {
		violations = append(violations, compareDiagnosticIdentity("EditDemand invariance violated:", i, allDiagnostics[i], noneDiagnostics[i])...)
	}
	return violations
}

// validateDeterminism verifies that two consecutive runs on the same LintPlan
// under EditDemandAll emit identical diagnostics, autofixes, and suggestions
// in the exact same order.
func validateDeterminism(first, second []rule.RuleDiagnostic) []string {
	var violations []string
	if len(first) != len(second) {
		violations = append(violations, fmt.Sprintf("Determinism invariant violated: first run reported %d diagnostic(s) but second run reported %d", len(first), len(second)))
	}
	for i := range min(len(first), len(second)) {
		a, b := first[i], second[i]
		violations = append(violations, compareDiagnosticIdentity("Determinism invariant violated:", i, a, b)...)
		if !slices.Equal(a.Fixes(), b.Fixes()) {
			violations = append(violations, fmt.Sprintf("Determinism invariant violated: diagnostic %d (%s) autofixes differ between runs: %+v vs %+v", i, a.Message.Id, a.Fixes(), b.Fixes()))
		}
		var sa, sb []rule.RuleSuggestion
		if a.Suggestions != nil {
			sa = *a.Suggestions
		}
		if b.Suggestions != nil {
			sb = *b.Suggestions
		}
		if len(sa) != len(sb) {
			violations = append(violations, fmt.Sprintf("Determinism invariant violated: diagnostic %d (%s) suggestion count differs between runs: %d vs %d", i, a.Message.Id, len(sa), len(sb)))
			continue
		}
		for sIdx := range sa {
			if !equalRuleMessages(sa[sIdx].Message, sb[sIdx].Message) {
				violations = append(violations, fmt.Sprintf("Determinism invariant violated: diagnostic %d (%s) suggestion %d message differs between runs: %+v vs %+v", i, a.Message.Id, sIdx, sa[sIdx].Message, sb[sIdx].Message))
			}
			if !slices.Equal(sa[sIdx].Fixes(), sb[sIdx].Fixes()) {
				violations = append(violations, fmt.Sprintf("Determinism invariant violated: diagnostic %d (%s) suggestion %d fixes differ between runs: %+v vs %+v", i, a.Message.Id, sIdx, sa[sIdx].Fixes(), sb[sIdx].Fixes()))
			}
		}
	}
	return violations
}

func hasAnyEdits(diagnostics []rule.RuleDiagnostic) bool {
	for _, d := range diagnostics {
		if len(d.Fixes()) > 0 {
			return true
		}
		if d.Suggestions != nil && len(*d.Suggestions) > 0 {
			return true
		}
	}
	return false
}

func reportInvariantViolations(t *testing.T, violations []string) {
	t.Helper()
	for _, v := range violations {
		t.Error(v)
	}
}
