package regexp

import (
	"cmp"
	"slices"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Canonicalize maps a character to the one JavaScript compares it as when case
// does not matter. Which reading applies turns on whether the regexp carries
// `u` or `v`, and the two disagree:
//
//   - With one of those flags, ECMAScript folds by Unicode's simple case
//     folding, so `k`, `K` and U+212A KELVIN SIGN are one character, as are
//     `s`, `S` and U+017F LATIN SMALL LETTER LONG S.
//   - Without, ECMAScript uppercases the character, with the one rule that a
//     character outside ASCII never canonicalizes into ASCII. That splits the
//     two groups above back apart, while leaving U+03A3 Σ, U+03C3 σ and
//     U+03C2 ς as one character under either reading.
//
// Go's simple uppercase stands in for String.prototype.toUpperCase, once the
// characters whose full uppercase spans more than one UTF-16 code unit are
// held back — `ß` is the familiar one — because JavaScript keeps the original
// character there.
//
// https://tc39.es/ecma262/2024/multipage/text-processing.html#sec-runtime-semantics-canonicalize-ch
func Canonicalize(r rune, unicodeMode bool) rune {
	if unicodeMode {
		return simpleFold(r)
	}
	// Canonicalizing one UTF-16 code unit at a time is what makes this the
	// answer for a regexp without the `u` flag, and it leaves a
	// supplementary-plane character to stand for itself.
	if r > 0xFFFF || expandsOnUppercase(r) {
		return r
	}
	upper := unicode.ToUpper(r)
	if r >= utf8.RuneSelf && upper < utf8.RuneSelf {
		return r
	}
	return upper
}

// simpleFold maps a character to the least of the characters it folds together
// with, which serves as the canonical form under `u` and `v`. Simple case
// folding carries no rule about ASCII and no rule about the supplementary
// plane, so neither guard above applies here.
func simpleFold(r rune) rune {
	least := r
	for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
		if folded < least {
			least = folded
		}
	}
	return least
}

// caseRanges is unicode.CaseRanges with the characters it leaves out written
// back in. These characters have no single-character uppercase mapping, but
// simple case folding still joins them with another character.
var caseRanges = sync.OnceValue(func() []unicode.CaseRange {
	ranges := slices.Clone(unicode.CaseRanges)
	for _, r := range [...]rune{0x0390, 0x03B0, 0x1FD3, 0x1FE3, 0xFB05, 0xFB06} {
		ranges = append(ranges, unicode.CaseRange{Lo: uint32(r), Hi: uint32(r)})
	}
	return ranges
})

// expandsOnUppercase reports the characters whose simple uppercase is one
// character but whose full uppercase is several.
func expandsOnUppercase(r rune) bool {
	return r >= 0x1F80 && r <= 0x1F87 ||
		r >= 0x1F90 && r <= 0x1F97 ||
		r >= 0x1FA0 && r <= 0x1FA7 ||
		r == 0x1FB3 || r == 0x1FC3 || r == 0x1FF3
}

type caseMemberEntry struct {
	r        rune
	groupIdx uint32
}

type caseTable struct {
	byMember      map[rune]uint32
	groups        [][]rune
	sortedMembers []caseMemberEntry
}

// CaseEquivalents returns every character that Canonicalize maps onto the same
// character as r, r included, or nil when r stands alone. The result is shared
// and must not be modified.
//
// A caller comparing one character against another can just canonicalize both.
// This is for a caller that has to widen a set — the members of a regexp
// character class, say — to cover everything a case-insensitive comparison
// would accept.
func CaseEquivalents(r rune, unicodeMode bool) []rune {
	table := caseTableFor(unicodeMode)
	idx, ok := table.byMember[r]
	if !ok {
		return nil
	}
	return table.groups[idx]
}

// CaseEquivalenceGroups returns every group of two or more characters that
// canonicalize alike. The groups are shared and must not be modified.
//
// Widening a range rather than a single character means asking which groups
// reach into it, which needs the groups enumerated rather than looked up.
func CaseEquivalenceGroups(unicodeMode bool) [][]rune {
	return caseTableFor(unicodeMode).groups
}

// caseTableFor groups the characters that canonicalize alike, under whichever
// reading the caller's flags select. Each table is built on first use, so a
// caller that never compares without regard to case pays for neither, and one
// that only ever sees a `u` pattern pays for one.
func caseTableFor(unicodeMode bool) *caseTable {
	if unicodeMode {
		return foldTable()
	}
	return uppercaseTable()
}

var (
	uppercaseTable = sync.OnceValue(func() *caseTable { return buildCaseTable(false) })
	foldTable      = sync.OnceValue(func() *caseTable { return buildCaseTable(true) })
)

// buildCaseTable collects the characters that canonicalize alike. A group of
// one has nothing to widen, so only the rest are kept: as a lookup by member,
// as a sorted list of groups, and as a rune-sorted index for range queries.
func buildCaseTable(unicodeMode bool) *caseTable {
	grouped := map[rune][]rune{}
	record := func(r rune) {
		canonical := Canonicalize(r, unicodeMode)
		if !slices.Contains(grouped[canonical], r) {
			grouped[canonical] = append(grouped[canonical], r)
		}
	}
	// Every character that canonicalizes onto another one is named by
	// caseRanges. Folding reaches further than
	// the uppercase mapping does, though — U+212A KELVIN SIGN joins `k` and
	// `K` without any of the three having the other as its uppercase — so each
	// orbit is walked out rather than assumed to be a pair.
	for _, caseRange := range caseRanges() {
		for r := rune(caseRange.Lo); r <= rune(caseRange.Hi); r++ {
			record(r)
			record(Canonicalize(r, unicodeMode))
			if unicodeMode {
				for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
					record(folded)
				}
			}
		}
	}
	groups := make([][]rune, 0, len(grouped))
	memberCount := 0
	for _, members := range grouped {
		if len(members) < 2 {
			continue
		}
		slices.Sort(members)
		groups = append(groups, members)
		memberCount += len(members)
	}
	slices.SortFunc(groups, func(a, b []rune) int {
		return cmp.Compare(a[0], b[0])
	})

	byMember := make(map[rune]uint32, memberCount)
	sortedMembers := make([]caseMemberEntry, 0, memberCount)
	for i, members := range groups {
		idx := uint32(i)
		for _, member := range members {
			byMember[member] = idx
			sortedMembers = append(sortedMembers, caseMemberEntry{r: member, groupIdx: idx})
		}
	}
	slices.SortFunc(sortedMembers, func(a, b caseMemberEntry) int {
		return cmp.Compare(a.r, b.r)
	})
	return &caseTable{
		byMember:      byMember,
		groups:        groups,
		sortedMembers: sortedMembers,
	}
}
