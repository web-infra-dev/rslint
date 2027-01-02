package engine

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// LintMessage is implemented by diagnostics and suggestions carrying rule fixes.
type LintMessage interface {
	Fixes() []rule.RuleFix
}

func isValidRuleFixRange(text string, r core.TextRange) bool {
	pos, end := r.Pos(), r.End()
	if pos < -1 || end < 0 || pos > end || end > len(text) {
		return false
	}
	return !splitsUTF8Rune(text, pos) && !splitsUTF8Rune(text, end)
}

// splitsUTF8Rune reports whether byte offset lands strictly inside a valid
// multi-byte UTF-8 sequence in text. Standalone non-UTF-8 continuation bytes
// (e.g. Latin-1 bytes in 0x80..0xBF) decode as 1-byte U+FFFD and do not split
// a multi-byte rune, so offsets pointing at them return false.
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

// NormalizeRuleFixes validates and stably orders a single diagnostic or
// suggestion's edits against the BOM-free source text.
//
// Edits are rejected (returning nil, false) when empty, below the BOM sentinel
// (-1), negative-end (including core.UndefinedTextRange() = [-1, -1]),
// inverted (pos > end), past EOF (pos > len(text) or end > len(text)),
// misaligned with UTF-8 rune boundaries, or overlapping within the same edit
// list. Caller slices are never mutated.
func NormalizeRuleFixes(text string, fixes []rule.RuleFix) ([]rule.RuleFix, bool) {
	if len(fixes) == 0 {
		return nil, false
	}
	if len(fixes) == 1 {
		if !isValidRuleFixRange(text, fixes[0].Range) {
			return nil, false
		}
		return fixes, true
	}

	sorted := slices.Clone(fixes)
	slices.SortStableFunc(sorted, func(a, b rule.RuleFix) int {
		if posCmp := cmp.Compare(a.Range.Pos(), b.Range.Pos()); posCmp != 0 {
			return posCmp
		}
		return cmp.Compare(a.Range.End(), b.Range.End())
	})

	lastEnd := -1
	for i, fix := range sorted {
		if !isValidRuleFixRange(text, fix.Range) {
			return nil, false
		}
		if i > 0 && fix.Range.Pos() < lastEnd {
			return nil, false
		}
		lastEnd = fix.Range.End()
	}
	return sorted, true
}

// ApplyRuleFixes applies non-conflicting fixes to a file's original text and
// returns the result, the diagnostics whose fixes were left for a later pass,
// and whether anything was applied.
//
// `code` is the text as it exists in the file, byte order mark included, while
// fix ranges index the text without one — the mark is never part of what a
// rule sees. That puts the mark at range position -1, which is how a rule asks
// for it to be removed, and is ESLint's convention in SourceCodeFixer.
func ApplyRuleFixes[M LintMessage](code string, diagnostics []M) (string, []M, bool) {
	bom := ""
	text := code
	if strings.HasPrefix(text, utils.BOM) {
		bom = utils.BOM
		text = text[len(utils.BOM):]
	}

	type normalizedDiagnostic struct {
		diagnostic M
		fixes      []rule.RuleFix
	}

	unapplied := []M{}
	withFixes := make([]normalizedDiagnostic, 0, len(diagnostics))

	fixed := false

	for _, diagnostic := range diagnostics {
		if fixes, ok := NormalizeRuleFixes(text, diagnostic.Fixes()); ok {
			withFixes = append(withFixes, normalizedDiagnostic{
				diagnostic: diagnostic,
				fixes:      fixes,
			})
		} else {
			unapplied = append(unapplied, diagnostic)
		}
	}

	slices.SortStableFunc(withFixes, func(a, b normalizedDiagnostic) int {
		if start := cmp.Compare(a.fixes[0].Range.Pos(), b.fixes[0].Range.Pos()); start != 0 {
			return start
		}
		return cmp.Compare(a.fixes[len(a.fixes)-1].Range.End(), b.fixes[len(b.fixes)-1].Range.End())
	})

	var builder strings.Builder

	// Below every legal fix position, including the byte order mark's -1, so
	// the first fix is never mistaken for an overlap.
	lastFixEnd := -1
	lastWasInsertion := false
	for _, entry := range withFixes {
		fixes := entry.fixes
		firstFix := fixes[0]

		isCurrentFixInsertion := firstFix.Range.Pos() == firstFix.Range.End()

		// Check for overlapping fixes (e.g., [0,5] and [2,7])
		isOverlapping := lastFixEnd > firstFix.Range.Pos()

		// Check for adjacent conflicts. This happens when a fix starts exactly where the last one ended,
		// and at least one of them is an insertion. Adjacent replacements are allowed.
		//   - Insertion followed by insertion at same pos: duplicate
		//   - Insertion followed by replacement at same pos: conflict (replacement starts where insertion happened)
		//   - Replacement followed by insertion at same pos: conflict (ambiguous position after replacement)
		//   - Replacement followed by replacement at same pos: OK (adjacent, non-overlapping)
		isAdjacentConflict := fixed &&
			lastFixEnd == firstFix.Range.Pos() &&
			(isCurrentFixInsertion || lastWasInsertion)

		if isOverlapping || isAdjacentConflict {
			unapplied = append(unapplied, entry.diagnostic)
			continue
		}

		for _, fix := range fixes {
			fixed = true
			lastWasInsertion = fix.Range.Pos() == fix.Range.End()

			// A fix reaching back before the text either cuts the mark out or
			// writes over it; either way the mark does not survive. So does a
			// fix that replaces the start of the text with one of its own.
			if (fix.Range.Pos() < 0 && fix.Range.End() >= 0) ||
				(fix.Range.Pos() == 0 && strings.HasPrefix(fix.Text, utils.BOM)) {
				bom = ""
			}

			builder.WriteString(text[max(0, lastFixEnd):max(0, fix.Range.Pos())])
			builder.WriteString(fix.Text)

			lastFixEnd = fix.Range.End()
		}
	}

	builder.WriteString(text[max(0, lastFixEnd):])

	return bom + builder.String(), unapplied, fixed
}
