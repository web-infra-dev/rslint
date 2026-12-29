package regexp

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// Every expectation here is what `new RegExp("^"+x+"$", flags).test(y)` answers
// in JavaScript, which is Canonicalize comparing the two characters. The two
// readings are tested together because the whole point of the flag is that they
// disagree.
func TestCanonicalize(t *testing.T) {
	tests := []struct {
		name  string
		left  rune
		right rune
		plain bool // same under `i`
		uFlag bool // same under `iu`
	}{
		{name: "ascii", left: 'a', right: 'A', plain: true, uFlag: true},
		// A final sigma, a small sigma and a capital sigma are one character
		// under either reading.
		{name: "final sigma", left: 0x03C2, right: 0x03A3, plain: true, uFlag: true},
		{name: "small sigma", left: 0x03C3, right: 0x03A3, plain: true, uFlag: true},
		{name: "both sigmas", left: 0x03C2, right: 0x03C3, plain: true, uFlag: true},
		// Without `u` a character outside ASCII never canonicalizes into
		// ASCII. Folding has no such rule, so these join up under `u`.
		{name: "kelvin sign", left: 'k', right: 0x212A, plain: false, uFlag: true},
		{name: "long s", left: 's', right: 0x017F, plain: false, uFlag: true},
		// Neither character is ASCII, so the rule above never applies and only
		// the choice of mapping decides.
		{name: "angstrom sign", left: 0x00E5, right: 0x212B, plain: false, uFlag: true},
		{name: "ohm sign", left: 0x03C9, right: 0x2126, plain: false, uFlag: true},
		// The uppercase of an eszett is two characters, so it stays put; the
		// capital eszett folds onto the small one.
		{name: "eszett", left: 0x00DF, right: 0x1E9E, plain: false, uFlag: true},
		// Three pairs whose members fold together while neither is the other's
		// case, so only the `u` reading joins them.
		{name: "iota with dialytika", left: 0x1FD3, right: 0x0390, plain: false, uFlag: true},
		{name: "upsilon with dialytika", left: 0x1FE3, right: 0x03B0, plain: false, uFlag: true},
		{name: "st ligature", left: 0xFB05, right: 0xFB06, plain: false, uFlag: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, mode := range []struct {
				unicodeMode bool
				want        bool
				flags       string
			}{{false, test.plain, "i"}, {true, test.uFlag, "iu"}} {
				got := Canonicalize(test.left, mode.unicodeMode) == Canonicalize(test.right, mode.unicodeMode)
				if got != mode.want {
					t.Errorf("/%s/ Canonicalize(%U)==Canonicalize(%U) is %v, want %v (got %U and %U)",
						mode.flags, test.left, test.right, got, mode.want,
						Canonicalize(test.left, mode.unicodeMode), Canonicalize(test.right, mode.unicodeMode))
				}
			}
		})
	}
}

func TestCaseEquivalents(t *testing.T) {
	tests := []struct {
		name        string
		r           rune
		unicodeMode bool
		want        []rune
	}{
		{name: "ascii letter", r: 'k', want: []rune{'K', 'k'}},
		{name: "sigma", r: 0x03A3, want: []rune{0x03A3, 0x03C2, 0x03C3}},
		// Alone in its group, so there is nothing to widen to.
		{name: "kelvin sign", r: 0x212A, want: nil},
		{name: "long s", r: 0x017F, want: nil},
		{name: "digit", r: '4', want: nil},
		// Under `u` the same two characters pull `k` and `s` into their group.
		{name: "ascii letter under u", r: 'k', unicodeMode: true, want: []rune{'K', 'k', 0x212A}},
		{name: "kelvin sign under u", r: 0x212A, unicodeMode: true, want: []rune{'K', 'k', 0x212A}},
		{name: "long s under u", r: 0x017F, unicodeMode: true, want: []rune{'S', 's', 0x017F}},
		{name: "digit under u", r: '4', unicodeMode: true, want: nil},
		// A pair that folds together with no case mapping between its members.
		{name: "st ligature", r: 0xFB05, want: nil},
		{name: "st ligature under u", r: 0xFB05, unicodeMode: true, want: []rune{0xFB05, 0xFB06}},
		{name: "iota with dialytika under u", r: 0x1FD3, unicodeMode: true, want: []rune{0x0390, 0x1FD3}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := CaseEquivalents(test.r, test.unicodeMode)
			if !slices.Equal(got, test.want) {
				t.Errorf("CaseEquivalents(%U, %v) = %U, want %U", test.r, test.unicodeMode, got, test.want)
			}
		})
	}
}

// TestCaseEquivalenceGroupsAgree covers the two views of the same table: every
// member of every group has to look the group back up, and canonicalize onto
// the same character as the rest of it.
func TestCaseEquivalenceGroupsAgree(t *testing.T) {
	for _, unicodeMode := range []bool{false, true} {
		groups := CaseEquivalenceGroups(unicodeMode)
		if len(groups) == 0 {
			t.Fatalf("CaseEquivalenceGroups(%v) is empty", unicodeMode)
		}
		for _, members := range groups {
			if len(members) < 2 {
				t.Errorf("group %U has nothing to widen to", members)
			}
			canonical := Canonicalize(members[0], unicodeMode)
			for _, member := range members {
				if Canonicalize(member, unicodeMode) != canonical {
					t.Errorf("group %U holds %U, which canonicalizes to %U not %U",
						members, member, Canonicalize(member, unicodeMode), canonical)
				}
				if !slices.Equal(CaseEquivalents(member, unicodeMode), members) {
					t.Errorf("CaseEquivalents(%U, %v) = %U, want the group %U",
						member, unicodeMode, CaseEquivalents(member, unicodeMode), members)
				}
			}
		}
	}
}

// TestCanonicalizeUnicode17 covers the characters Unicode 16 and 17 gave a case
// mapping to: JavaScript compares each of the pairs equal under a regexp's `iu`
// flags. The `i` flag on its own canonicalizes one UTF-16 code unit at a time,
// so it joins the pairs inside the basic plane and leaves the two
// supplementary-plane scripts apart, which is checked too.
func TestCanonicalizeUnicode17(t *testing.T) {
	for _, pair := range unicode17Pairs() {
		lower, upper := pair[0], pair[1]
		group := []rune{min(lower, upper), max(lower, upper)}
		joinsWithoutU := lower <= 0xFFFF

		if got := Canonicalize(lower, true); got != group[0] {
			t.Errorf("Canonicalize(%U, true) = %U, want %U", lower, got, group[0])
		}
		if got := Canonicalize(upper, true); got != group[0] {
			t.Errorf("Canonicalize(%U, true) = %U, want %U", upper, got, group[0])
		}
		if got := CaseEquivalents(lower, true); !slices.Equal(got, group) {
			t.Errorf("CaseEquivalents(%U, true) = %U, want %U", lower, got, group)
		}

		wantCanonical, wantEquivalents := lower, []rune(nil)
		if joinsWithoutU {
			wantCanonical, wantEquivalents = upper, group
		}
		if got := Canonicalize(lower, false); got != wantCanonical {
			t.Errorf("Canonicalize(%U, false) = %U, want %U", lower, got, wantCanonical)
		}
		if got := Canonicalize(upper, false); got != upper {
			t.Errorf("Canonicalize(%U, false) = %U, want it to stand for itself", upper, got)
		}
		if got := CaseEquivalents(lower, false); !slices.Equal(got, wantEquivalents) {
			t.Errorf("CaseEquivalents(%U, false) = %U, want %U", lower, got, wantEquivalents)
		}
	}
}

// unicode17Pairs are the {lower, upper} pairs Unicode 16 and 17 gave a case
// mapping to, which is where reading an edition older than Node's would show.
// The two runs are the bicameral scripts the editions brought in whole.
func unicode17Pairs() [][2]rune {
	pairs := [][2]rune{
		{0x019B, 0xA7DC}, {0x0264, 0xA7CB}, {0x1C8A, 0x1C89}, {0xA7CD, 0xA7CC},
		{0xA7CF, 0xA7CE}, {0xA7D3, 0xA7D2}, {0xA7D5, 0xA7D4}, {0xA7DB, 0xA7DA},
	}
	for _, run := range [...]struct{ lower, lastLower, toUpper rune }{
		{0x10D70, 0x10D85, -0x20}, // Garay
		{0x16EBB, 0x16ED3, -0x1B}, // Beria Erfe
	} {
		for lower := run.lower; lower <= run.lastLower; lower++ {
			pairs = append(pairs, [2]rune{lower, lower + run.toUpper})
		}
	}
	return pairs
}

// referenceCaseExtras preserves the original full-table scan over
// CaseEquivalenceGroups to verify exact parity of optimized caseExtras.
func referenceCaseExtras(atoms []classAtom, unicodeMode bool) string {
	covers := func(r rune) bool {
		return slices.ContainsFunc(atoms, func(atom classAtom) bool { return atom.covers(r) })
	}
	var extras strings.Builder
	for _, members := range CaseEquivalenceGroups(unicodeMode) {
		if !slices.ContainsFunc(members, covers) {
			continue
		}
		for _, member := range members {
			if !covers(member) {
				extras.WriteString(literalRune(member))
			}
		}
	}
	return extras.String()
}

// decodeCaseExtrasRunes parses the literalRune output of caseExtras into the
// list of runes it emits, verifying no malformed escape sequences exist.
func decodeCaseExtrasRunes(t *testing.T, s string) []rune {
	t.Helper()
	var runes []rune
	for i := 0; i < len(s); {
		if s[i] == '\\' {
			esc, err := decodeEscape(s, i+1, escapeContext{inClass: true})
			if err != nil || esc.kind != escapeRune {
				t.Fatalf("unexpected escape in caseExtras %q at %d: %+v, %v", s, i, esc, err)
			}
			runes = append(runes, esc.r)
			i += 1 + esc.width
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		runes = append(runes, r)
		i += size
	}
	return runes
}

func TestCaseExtrasExhaustiveParity(t *testing.T) {
	// Verify the non-Unicode ASCII partition invariant that asciiCaseExtras relies on.
	for r := rune(0); r < utf8.RuneSelf; r++ {
		got := CaseEquivalents(r, false)
		switch {
		case r >= 'A' && r <= 'Z':
			if !slices.Equal(got, []rune{r, r + ('a' - 'A')}) {
				t.Fatalf("CaseEquivalents(%q, false) = %U", r, got)
			}
		case r >= 'a' && r <= 'z':
			if !slices.Equal(got, []rune{r - ('a' - 'A'), r}) {
				t.Fatalf("CaseEquivalents(%q, false) = %U", r, got)
			}
		default:
			if got != nil {
				t.Fatalf("CaseEquivalents(%U, false) = %U, want nil", r, got)
			}
		}
	}
	for _, group := range CaseEquivalenceGroups(false) {
		hasASCII, hasNonASCII := false, false
		for _, r := range group {
			if r < utf8.RuneSelf {
				hasASCII = true
			} else {
				hasNonASCII = true
			}
		}
		if hasASCII && hasNonASCII {
			t.Fatalf("non-Unicode group %U crosses ASCII boundary", group)
		}
	}

	assertParity := func(t *testing.T, label string, atoms []classAtom, unicodeMode bool) {
		t.Helper()
		gotStr := caseExtras(atoms, unicodeMode)
		wantStr := referenceCaseExtras(atoms, unicodeMode)
		got := decodeCaseExtrasRunes(t, gotStr)
		want := decodeCaseExtrasRunes(t, wantStr)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s (unicode=%v): got %U (%q), want %U (%q)", label, unicodeMode, got, gotStr, want, wantStr)
			return
		}
		// Ensure no duplicate runes were emitted.
		for i := 1; i < len(got); i++ {
			if got[i] == got[i-1] {
				t.Errorf("%s (unicode=%v): duplicate rune %U in %q", label, unicodeMode, got[i], gotStr)
			}
		}
	}

	for _, unicodeMode := range []bool{false, true} {
		// Every ASCII rune individually.
		for r := rune(0); r < utf8.RuneSelf; r++ {
			assertParity(t, "ascii_rune", []classAtom{{kind: classRune, lo: r}}, unicodeMode)
		}
		// Every member of every case equivalence group (plus adjacent non-members).
		for _, group := range CaseEquivalenceGroups(unicodeMode) {
			for _, r := range group {
				assertParity(t, "group_member", []classAtom{{kind: classRune, lo: r}}, unicodeMode)
			}
			// Partial group subset (all but last member) exercises duplicate-group skipping.
			if len(group) >= 2 {
				subset := make([]classAtom, 0, len(group)-1)
				for _, r := range group[:len(group)-1] {
					subset = append(subset, classAtom{kind: classRune, lo: r})
				}
				assertParity(t, "group_subset", subset, unicodeMode)
			}
		}

		// Diverse ranges, multi-atom classes, sets, dashes, overlaps, and Unicode boundaries.
		atomCases := []struct {
			name  string
			atoms []classAtom
		}{
			{name: "empty", atoms: nil},
			{name: "set_only", atoms: []classAtom{{kind: classSet, text: `\d`}}},
			{name: "dash_only", atoms: []classAtom{{kind: classDash, lo: '-'}}},
			{name: "ascii_lower", atoms: []classAtom{{kind: classRange, lo: 'a', hi: 'z'}}},
			{name: "ascii_upper", atoms: []classAtom{{kind: classRange, lo: 'A', hi: 'Z'}}},
			{name: "ascii_both_and_digits", atoms: []classAtom{
				{kind: classRange, lo: '0', hi: '9'},
				{kind: classRange, lo: 'A', hi: 'Z'},
				{kind: classRune, lo: '_'},
				{kind: classRange, lo: 'a', hi: 'z'},
			}},
			{name: "ascii_cross_punct", atoms: []classAtom{{kind: classRange, lo: 'A', hi: 'z'}}},
			{name: "ascii_partial_overlap", atoms: []classAtom{
				{kind: classRange, lo: 'a', hi: 'm'},
				{kind: classRange, lo: 'G', hi: 'S'},
				{kind: classRune, lo: 'k'},
				{kind: classRune, lo: 'K'},
			}},
			{name: "ascii_to_long_s", atoms: []classAtom{{kind: classRange, lo: 'a', hi: 0x017F}}},
			{name: "ascii_to_kelvin", atoms: []classAtom{{kind: classRange, lo: 'Z', hi: 0x212A}}},
			{name: "latin_supplement", atoms: []classAtom{{kind: classRange, lo: 0x00C0, hi: 0x024F}}},
			{name: "greek_sigma_partial", atoms: []classAtom{
				{kind: classRune, lo: 0x03A3},
				{kind: classRune, lo: 0x03C3},
			}},
			{name: "greek_block", atoms: []classAtom{{kind: classRange, lo: 0x0370, hi: 0x03FF}}},
			{name: "eszett_range", atoms: []classAtom{{kind: classRange, lo: 0x00DF, hi: 0x1E9E}}},
			{name: "ligatures", atoms: []classAtom{{kind: classRange, lo: 0xFB00, hi: 0xFB10}}},
			{name: "deseret_astral", atoms: []classAtom{{kind: classRange, lo: 0x10400, hi: 0x10427}}},
			{name: "unicode17_garay", atoms: []classAtom{{kind: classRange, lo: 0x10D50, hi: 0x10D65}}},
			{name: "unicode17_beria", atoms: []classAtom{{kind: classRange, lo: 0x16EA0, hi: 0x16EBB}}},
			{name: "full_bmp", atoms: []classAtom{{kind: classRange, lo: 0x0000, hi: 0xFFFF}}},
			{name: "full_unicode", atoms: []classAtom{{kind: classRange, lo: 0x0000, hi: 0x10FFFF}}},
			{name: "non_word_iu", atoms: nonWordClassAtoms(rewriteOptions{ignoreCase: true, unicode: true})},
			{name: "mixed_set_and_runes", atoms: []classAtom{
				{kind: classSet, text: `\d`},
				{kind: classDash, lo: '-'},
				{kind: classRune, lo: 'a'},
				{kind: classRune, lo: 'a'},
				{kind: classRune, lo: 0x03C2},
			}},
		}
		for _, tc := range atomCases {
			assertParity(t, tc.name, tc.atoms, unicodeMode)
		}
	}
}
