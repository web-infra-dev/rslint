package linter

import (
	"cmp"
	"slices"
	"strings"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type LintMessage interface {
	Fixes() []rule.RuleFix
}

// NormalizeRuleFixes validates and stably orders a single diagnostic or
// suggestion's edits against a BOM-free source of length textLen.
//
// Edits are rejected (returning nil, false) when empty, below the BOM sentinel
// (-1), negative-end (including core.UndefinedTextRange() = [-1, -1]),
// inverted (pos > end), past EOF (pos > textLen or end > textLen), or
// overlapping within the same edit list. Caller slices are never mutated.
func NormalizeRuleFixes(textLen int, fixes []rule.RuleFix) ([]rule.RuleFix, bool) {
	if len(fixes) == 0 {
		return nil, false
	}
	if len(fixes) == 1 {
		fix := fixes[0]
		pos, end := fix.Range.Pos(), fix.Range.End()
		if pos < -1 || end < 0 || pos > end || pos > textLen || end > textLen {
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
		pos, end := fix.Range.Pos(), fix.Range.End()
		if pos < -1 || end < 0 || pos > end || pos > textLen || end > textLen {
			return nil, false
		}
		if i > 0 && pos < lastEnd {
			return nil, false
		}
		lastEnd = end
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
		if fixes, ok := NormalizeRuleFixes(len(text), diagnostic.Fixes()); ok {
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
