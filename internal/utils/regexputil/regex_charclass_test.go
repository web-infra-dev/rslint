package regexputil

import (
	"reflect"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Layer 1: pattern scanner
// ---------------------------------------------------------------------------

func TestIterateRegexCharacterClasses_Basic(t *testing.T) {
	cases := []struct {
		pattern string
		flags   RegexFlags
		want    [][2]int // (start, end) pairs
	}{
		// Single class
		{"[abc]", RegexFlags{}, [][2]int{{0, 5}}},
		// Multiple classes
		{"[a][b]", RegexFlags{}, [][2]int{{0, 3}, {3, 6}}},
		// Class with content
		{"foo[abc]bar", RegexFlags{}, [][2]int{{3, 8}}},
		// Negated
		{"[^abc]", RegexFlags{}, [][2]int{{0, 6}}},
		// Empty class
		{"[]", RegexFlags{}, [][2]int{{0, 2}}},
		// Negated empty
		{"[^]", RegexFlags{}, [][2]int{{0, 3}}},
		// `\]` inside class — does not close
		{`[\]]`, RegexFlags{}, [][2]int{{0, 4}}},
		// `[` inside class is literal in non-v mode
		{"[[]", RegexFlags{}, [][2]int{{0, 3}}},
		// `\\` is escaped backslash
		{`[\\]`, RegexFlags{}, [][2]int{{0, 4}}},
		// Class outside escape paren
		{`(\[abc\])`, RegexFlags{}, nil},
		// Escaped `[` outside class
		{`\[abc\]`, RegexFlags{}, nil},
	}
	for _, c := range cases {
		t.Run(c.pattern, func(t *testing.T) {
			var got [][2]int
			ok := IterateRegexCharacterClasses(c.pattern, c.flags, func(s, e int) {
				got = append(got, [2]int{s, e})
			})
			if !ok {
				t.Fatalf("scan failed for %q", c.pattern)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%q: got %v, want %v", c.pattern, got, c.want)
			}
		})
	}
}

func TestIterateRegexCharacterClasses_EscapedBracketsInVFlag(t *testing.T) {
	// v flag + `\]` inside nested class: the escape must not close the outer
	// class prematurely.
	var got [][2]int
	ok := IterateRegexCharacterClasses(`[[\]]]`, RegexFlags{UnicodeSets: true}, func(s, e int) {
		got = append(got, [2]int{s, e})
	})
	if !ok {
		t.Fatal("scan failed")
	}
	want := [][2]int{{1, 5}, {0, 6}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestIterateRegexCharacterClasses_DeepNesting(t *testing.T) {
	// Five levels of nesting under v flag.
	var got [][2]int
	ok := IterateRegexCharacterClasses(`[[[[[x]]]]]`, RegexFlags{UnicodeSets: true}, func(s, e int) {
		got = append(got, [2]int{s, e})
	})
	if !ok {
		t.Fatal("scan failed")
	}
	// Innermost first: 4..7, then 3..8, 2..9, 1..10, 0..11.
	want := [][2]int{{4, 7}, {3, 8}, {2, 9}, {1, 10}, {0, 11}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestIterateRegexCharacterClasses_QBraceContainsBracket(t *testing.T) {
	// `\q{ab|c\]d}` inside v class — escaped `\]` inside `\q{}` must NOT close
	// the outer class.
	var got [][2]int
	ok := IterateRegexCharacterClasses(`[\q{ab|c\]d}]`, RegexFlags{UnicodeSets: true}, func(s, e int) {
		got = append(got, [2]int{s, e})
	})
	if !ok {
		t.Fatal("scan failed")
	}
	want := [][2]int{{0, 13}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestIterateRegexCharacterClasses_PropertyEscapeContainsBracket(t *testing.T) {
	// `\p{...}` can't contain `]` in practice (property names don't), but
	// exercise the general skip behavior with an adjacent class.
	var got [][2]int
	ok := IterateRegexCharacterClasses(`\p{Letter}[a]`, RegexFlags{Unicode: true}, func(s, e int) {
		got = append(got, [2]int{s, e})
	})
	if !ok {
		t.Fatal("scan failed")
	}
	want := [][2]int{{10, 13}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestParseRegexCharacterClass_SetDifferenceWithClass(t *testing.T) {
	els := parseClass(t, `[a--[b]]`, RegexFlags{UnicodeSets: true})
	// Elements: 'a', breaker(--), breaker(nested [b])
	if len(els) != 3 {
		t.Fatalf("len=%d (got %+v)", len(els), els)
	}
	if els[0].Kind != RegexCharSingle || els[0].Value != 'a' {
		t.Errorf("[0] = %+v", els[0])
	}
	if els[1].Kind != RegexCharBreaker {
		t.Errorf("[1] (--) = %+v", els[1])
	}
	if els[2].Kind != RegexCharBreaker {
		t.Errorf("[2] (nested [b]) = %+v", els[2])
	}
}

func TestParseRegexCharacterClass_MultipleRangesAndSets(t *testing.T) {
	// `[\dA-Z\sa-z]` — alternating sets and ranges.
	els := parseClass(t, `[\dA-Z\sa-z]`, RegexFlags{})
	wantKinds := []RegexCharElementKind{
		RegexCharBreaker, // \d
		RegexCharRange,   // A-Z
		RegexCharBreaker, // \s
		RegexCharRange,   // a-z
	}
	if len(els) != len(wantKinds) {
		t.Fatalf("len=%d, want %d (got %+v)", len(els), len(wantKinds), els)
	}
	for i, k := range wantKinds {
		if els[i].Kind != k {
			t.Errorf("[%d].Kind = %v, want %v", i, els[i].Kind, k)
		}
	}
}

func TestIterateRegexCharacterClasses_VFlagNested(t *testing.T) {
	// v-flag enables nested classes; we expect the callback to fire for
	// EACH nesting level (innermost first thanks to recursion).
	cases := []struct {
		pattern string
		want    [][2]int
	}{
		// Single level nesting
		{"[[a]]", [][2]int{{1, 4}, {0, 5}}},
		// Two-level nesting
		{"[[[x]]]", [][2]int{{2, 5}, {1, 6}, {0, 7}}},
		// Sibling nested classes
		{"[[a][b]]", [][2]int{{1, 4}, {4, 7}, {0, 8}}},
		// With set op
		{"[a--[b]]", [][2]int{{4, 7}, {0, 8}}},
		// With \q{}
		{`[a\q{xy}]`, [][2]int{{0, 9}}},
	}
	for _, c := range cases {
		t.Run(c.pattern, func(t *testing.T) {
			var got [][2]int
			ok := IterateRegexCharacterClasses(c.pattern, RegexFlags{UnicodeSets: true}, func(s, e int) {
				got = append(got, [2]int{s, e})
			})
			if !ok {
				t.Fatalf("scan failed for %q", c.pattern)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%q: got %v, want %v", c.pattern, got, c.want)
			}
		})
	}
}

func TestIterateRegexCharacterClasses_EscapeBoundaries(t *testing.T) {
	// Escapes that span > 2 bytes must be skipped correctly so subsequent
	// `[` is recognized.
	cases := []struct {
		pattern string
		flags   RegexFlags
		want    [][2]int
	}{
		// `\xHH` followed by class
		{`\x41[ab]`, RegexFlags{}, [][2]int{{4, 8}}},
		// `\uHHHH` followed by class
		{`\u0041[ab]`, RegexFlags{}, [][2]int{{6, 10}}},
		// `\u{H}` under u flag
		{`\u{41}[ab]`, RegexFlags{Unicode: true}, [][2]int{{6, 10}}},
		// `\u{H}` under non-u: only `\u` consumed → `{41}` then `[ab]`
		{`\u{41}[ab]`, RegexFlags{}, [][2]int{{6, 10}}},
		// `\p{Letter}` under u flag
		{`\p{Letter}[ab]`, RegexFlags{Unicode: true}, [][2]int{{10, 14}}},
		// `\cX`
		{`\cI[ab]`, RegexFlags{}, [][2]int{{3, 7}}},
		// `\d` inside group then class
		{`(\d)[ab]`, RegexFlags{}, [][2]int{{4, 8}}},
	}
	for _, c := range cases {
		t.Run(c.pattern, func(t *testing.T) {
			var got [][2]int
			ok := IterateRegexCharacterClasses(c.pattern, c.flags, func(s, e int) {
				got = append(got, [2]int{s, e})
			})
			if !ok {
				t.Fatalf("scan failed for %q", c.pattern)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%q: got %v, want %v", c.pattern, got, c.want)
			}
		})
	}
}

func TestIterateRegexCharacterClasses_Malformed(t *testing.T) {
	// Unterminated class at EOF
	for _, p := range []string{"[abc", "[", `[\`, `\`} {
		ok := IterateRegexCharacterClasses(p, RegexFlags{}, func(s, e int) {})
		if ok {
			t.Errorf("expected ok=false for %q", p)
		}
	}
	// Under v flag, an unterminated or malformed outer class must not invoke
	// cb for already-closed inner classes.
	for _, p := range []string{"[[a]", "[[]", `[[a][\c`, `[[a][\`} {
		called := 0
		ok := IterateRegexCharacterClasses(p, RegexFlags{UnicodeSets: true}, func(s, e int) {
			called++
		})
		if ok {
			t.Errorf("expected ok=false for malformed v-flag pattern %q", p)
		}
		if called != 0 {
			t.Errorf("malformed v-flag pattern %q invoked cb %d times, want 0", p, called)
		}
	}
	// A completed earlier top-level class is reported before a later malformed
	// top-level class returns ok=false.
	var got [][2]int
	ok := IterateRegexCharacterClasses("[a][[b]", RegexFlags{UnicodeSets: true}, func(s, e int) {
		got = append(got, [2]int{s, e})
	})
	if ok {
		t.Fatal("expected ok=false for trailing malformed class")
	}
	want := [][2]int{{0, 3}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestIterateRegexCharacterClasses_DeepVFlagNesting5000(t *testing.T) {
	const depth = 5000
	pattern := strings.Repeat("[", depth) + "x" + strings.Repeat("]", depth)
	got := make([][2]int, 0, depth)
	ok := IterateRegexCharacterClasses(pattern, RegexFlags{UnicodeSets: true}, func(s, e int) {
		got = append(got, [2]int{s, e})
	})
	if !ok {
		t.Fatal("expected ok=true for valid deeply nested v-flag class")
	}
	if len(got) != depth {
		t.Fatalf("got %d callbacks, want %d", len(got), depth)
	}
	// Exact post-order (innermost first).
	for k := range depth {
		wantStart := depth - 1 - k
		wantEnd := depth + 2 + k
		if got[k] != [2]int{wantStart, wantEnd} {
			t.Fatalf("callback %d = %v, want [%d %d]", k, got[k], wantStart, wantEnd)
		}
	}

	// Unterminated deep nesting must return ok=false with zero callbacks.
	malformed := strings.Repeat("[", depth) + "x" + strings.Repeat("]", depth-1)
	called := 0
	if IterateRegexCharacterClasses(malformed, RegexFlags{UnicodeSets: true}, func(s, e int) {
		called++
	}) {
		t.Fatal("expected ok=false for unterminated deep v-flag class")
	}
	if called != 0 {
		t.Fatalf("unterminated deep v-flag class invoked cb %d times, want 0", called)
	}
}

func TestIterateRegexCharacterClasses_VFlagTreeOrder(t *testing.T) {
	cases := []struct {
		pattern string
		want    [][2]int
	}{
		// Complex nested siblings + set ops + negated inner classes
		{"[[a[b]][c[d--[e]]]]", [][2]int{{3, 6}, {1, 7}, {13, 16}, {9, 17}, {7, 18}, {0, 19}}},
		{"[^[^a][^b]]", [][2]int{{2, 6}, {6, 10}, {0, 11}}},
		{`[[\]][a\q{b\]c}][d]]`, [][2]int{{1, 5}, {5, 16}, {16, 19}, {0, 20}}},
	}
	for _, c := range cases {
		t.Run(c.pattern, func(t *testing.T) {
			var got [][2]int
			ok := IterateRegexCharacterClasses(c.pattern, RegexFlags{UnicodeSets: true}, func(s, e int) {
				got = append(got, [2]int{s, e})
			})
			if !ok {
				t.Fatalf("scan failed for %q", c.pattern)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%q: got %v, want %v", c.pattern, got, c.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Layer 2: character class element parser
// ---------------------------------------------------------------------------

func parseClass(t *testing.T, pattern string, flags RegexFlags) []RegexCharElement {
	t.Helper()
	els, _, ok := ParseRegexCharacterClass(pattern, 0, flags)
	if !ok {
		t.Fatalf("ParseRegexCharacterClass(%q) failed", pattern)
	}
	return els
}

func TestParseRegexCharacterClass_BasicChars(t *testing.T) {
	els := parseClass(t, "[abc]", RegexFlags{})
	if len(els) != 3 {
		t.Fatalf("len=%d, want 3", len(els))
	}
	for i, want := range []uint32{'a', 'b', 'c'} {
		if els[i].Kind != RegexCharSingle || els[i].Value != want {
			t.Errorf("[%d] = %+v", i, els[i])
		}
	}
}

func TestParseRegexCharacterClass_Negated(t *testing.T) {
	// `[^abc]` — the `^` is consumed but does not appear as an element.
	els := parseClass(t, "[^abc]", RegexFlags{})
	if len(els) != 3 {
		t.Fatalf("len=%d, want 3", len(els))
	}
	if els[0].Value != 'a' || els[0].Start != 2 {
		t.Errorf("[0] = %+v", els[0])
	}
}

func TestParseRegexCharacterClass_Empty(t *testing.T) {
	els := parseClass(t, "[]", RegexFlags{})
	if len(els) != 0 {
		t.Errorf("got %v, want empty", els)
	}
}

func TestParseRegexCharacterClass_Range(t *testing.T) {
	els := parseClass(t, "[a-z]", RegexFlags{})
	if len(els) != 1 {
		t.Fatalf("len=%d, want 1", len(els))
	}
	r := els[0]
	if r.Kind != RegexCharRange || r.Value != 'a' || r.Max != 'z' {
		t.Errorf("range = %+v", r)
	}
	if r.Start != 1 || r.End != 4 {
		t.Errorf("source span = %d..%d, want 1..4", r.Start, r.End)
	}
}

func TestParseRegexCharacterClass_RangeWithEscape(t *testing.T) {
	// `[\u0041-\u005A]` — range from A to Z via \uHHHH
	els := parseClass(t, `[\u0041-\u005A]`, RegexFlags{})
	if len(els) != 1 {
		t.Fatalf("len=%d, want 1", len(els))
	}
	if els[0].Kind != RegexCharRange || els[0].Value != 0x41 || els[0].Max != 0x5A {
		t.Errorf("got %+v", els[0])
	}
}

func TestParseRegexCharacterClass_DashAtBoundary(t *testing.T) {
	// `[-a]` — leading `-` is literal
	els := parseClass(t, "[-a]", RegexFlags{})
	if len(els) != 2 || els[0].Value != '-' || els[1].Value != 'a' {
		t.Errorf("got %+v", els)
	}
	// `[a-]` — trailing `-` is literal
	els = parseClass(t, "[a-]", RegexFlags{})
	if len(els) != 2 || els[0].Value != 'a' || els[1].Value != '-' {
		t.Errorf("got %+v", els)
	}
}

func TestParseRegexCharacterClass_HexEscapes(t *testing.T) {
	els := parseClass(t, `[\x41\u0042\cI\n\t\\]`, RegexFlags{})
	wants := []uint32{0x41, 0x42, 0x09, '\n', '\t', '\\'}
	if len(els) != len(wants) {
		t.Fatalf("len=%d, want %d (got %+v)", len(els), len(wants), els)
	}
	for i, w := range wants {
		if els[i].Value != w {
			t.Errorf("[%d] value=%x want %x", i, els[i].Value, w)
		}
	}
}

func TestParseRegexCharacterClass_UBraceUnderUFlag(t *testing.T) {
	els := parseClass(t, `[\u{41}\u{1F44D}]`, RegexFlags{Unicode: true})
	if len(els) != 2 {
		t.Fatalf("len=%d, want 2", len(els))
	}
	if !els[0].IsUBrace || els[0].Value != 0x41 {
		t.Errorf("[0] = %+v", els[0])
	}
	if !els[1].IsUBrace || els[1].Value != 0x1F44D {
		t.Errorf("[1] = %+v", els[1])
	}
}

func TestParseRegexCharacterClass_UBraceUnderNonUFlag(t *testing.T) {
	// Non-u mode: `\u{41}` is treated as identity `u` then literal `{41}`.
	els := parseClass(t, `[\u{41}]`, RegexFlags{})
	if len(els) < 4 {
		t.Fatalf("len=%d, want >=4 (got %+v)", len(els), els)
	}
	if els[0].Value != 'u' {
		t.Errorf("[0] = %+v, want value='u'", els[0])
	}
}

func TestParseRegexCharacterClass_SurrogatePairCollapse(t *testing.T) {
	// Under u/v flag, `\uD83D\uDC4D` collapses to one element with astral value.
	els := parseClass(t, `[\uD83D\uDC4D]`, RegexFlags{Unicode: true})
	if len(els) != 1 {
		t.Fatalf("len=%d, want 1 (got %+v)", len(els), els)
	}
	if els[0].Value != 0x1F44D {
		t.Errorf("collapsed value = %x, want 1F44D", els[0].Value)
	}

	// Under non-u, they remain two units.
	els = parseClass(t, `[\uD83D\uDC4D]`, RegexFlags{})
	if len(els) != 2 {
		t.Fatalf("len=%d, want 2 (got %+v)", len(els), els)
	}
	if els[0].Value != 0xD83D || els[1].Value != 0xDC4D {
		t.Errorf("got %v", els)
	}
}

func TestParseRegexCharacterClass_CharacterSetBreaker(t *testing.T) {
	els := parseClass(t, `[a\db]`, RegexFlags{})
	wantKinds := []RegexCharElementKind{
		RegexCharSingle, RegexCharBreaker, RegexCharSingle,
	}
	if len(els) != len(wantKinds) {
		t.Fatalf("len=%d, want %d", len(els), len(wantKinds))
	}
	for i, k := range wantKinds {
		if els[i].Kind != k {
			t.Errorf("[%d].Kind = %v, want %v", i, els[i].Kind, k)
		}
	}
}

func TestParseRegexCharacterClass_PropertyEscape(t *testing.T) {
	els := parseClass(t, `[\p{Letter}a]`, RegexFlags{Unicode: true})
	if len(els) != 2 || els[0].Kind != RegexCharBreaker || els[1].Value != 'a' {
		t.Errorf("got %+v", els)
	}
	if els[0].Start != 1 || els[0].End != 11 {
		t.Errorf("breaker span = %d..%d, want 1..11", els[0].Start, els[0].End)
	}
}

func TestParseRegexCharacterClass_QuotedDisjunction(t *testing.T) {
	els := parseClass(t, `[\q{abc}]`, RegexFlags{UnicodeSets: true})
	if len(els) != 1 || els[0].Kind != RegexCharBreaker {
		t.Errorf("got %+v", els)
	}
}

func TestParseRegexCharacterClass_VFlagSetOperator(t *testing.T) {
	els := parseClass(t, `[a--b]`, RegexFlags{UnicodeSets: true})
	wantKinds := []RegexCharElementKind{
		RegexCharSingle, RegexCharBreaker, RegexCharSingle,
	}
	if len(els) != len(wantKinds) {
		t.Fatalf("len=%d, want %d (got %+v)", len(els), len(wantKinds), els)
	}
	for i, k := range wantKinds {
		if els[i].Kind != k {
			t.Errorf("[%d].Kind = %v want %v", i, els[i].Kind, k)
		}
	}

	els = parseClass(t, `[a&&b]`, RegexFlags{UnicodeSets: true})
	if len(els) != 3 || els[1].Kind != RegexCharBreaker {
		t.Errorf("&& got %+v", els)
	}
}

func TestParseRegexCharacterClass_VFlagNestedAsBreaker(t *testing.T) {
	// `[a[b]c]` under v flag: nested `[b]` appears as a breaker
	els := parseClass(t, "[a[b]c]", RegexFlags{UnicodeSets: true})
	if len(els) != 3 {
		t.Fatalf("len=%d (got %+v)", len(els), els)
	}
	if els[1].Kind != RegexCharBreaker {
		t.Errorf("[1] should be breaker: %+v", els[1])
	}
}

func TestParseRegexCharacterClass_BackspaceBInClass(t *testing.T) {
	// Inside class, `\b` is U+0008.
	els := parseClass(t, `[\b]`, RegexFlags{})
	if len(els) != 1 || els[0].Value != 0x08 {
		t.Errorf("got %+v", els)
	}
}

func TestParseRegexCharacterClass_RawAstral(t *testing.T) {
	// Raw 👍 in a class. Under non-u, ECMAScript sees two UTF-16 code units
	// (0xD83D and 0xDC4D); under u/v it is a single astral code point.
	els := parseClass(t, "[\U0001F44D]", RegexFlags{})
	wantLegacy := []RegexCharElement{
		{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 1, End: 5},
		{Kind: RegexCharSingle, Value: 0xDC4D, IsLoneSurrogate: true, Start: 1, End: 5},
	}
	if !reflect.DeepEqual(els, wantLegacy) {
		t.Errorf("legacy raw astral got %+v, want %+v", els, wantLegacy)
	}
	for _, flags := range []RegexFlags{{Unicode: true}, {UnicodeSets: true}} {
		uvEls := parseClass(t, "[\U0001F44D]", flags)
		if len(uvEls) != 1 || uvEls[0].Value != 0x1F44D || uvEls[0].IsLoneSurrogate {
			t.Errorf("flags=%+v raw astral got %+v", flags, uvEls)
		}
	}
}

func TestParseRegexCharacterClass_Position(t *testing.T) {
	// Verify Start/End are byte offsets within the original pattern.
	els, end, ok := ParseRegexCharacterClass("foo[ab]bar", 3, RegexFlags{})
	if !ok {
		t.Fatal("parse failed")
	}
	if end != 7 {
		t.Errorf("end=%d, want 7", end)
	}
	if len(els) != 2 {
		t.Fatalf("len=%d, want 2", len(els))
	}
	if els[0].Start != 4 || els[0].End != 5 {
		t.Errorf("[0] span = %d..%d, want 4..5", els[0].Start, els[0].End)
	}
	if els[1].Start != 5 || els[1].End != 6 {
		t.Errorf("[1] span = %d..%d, want 5..6", els[1].Start, els[1].End)
	}
}

func TestParseRegexCharacterClassWithEnd(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		pattern string
		flags   RegexFlags
	}{
		{name: "prefixed class", pattern: "before[ab\\u0043]after"},
		{name: "empty", pattern: "[]"},
		{name: "negated empty", pattern: "[^]", flags: RegexFlags{Unicode: true}},
		{name: "negated", pattern: "[^a-z\\d]"},
		{name: "escaped bracket", pattern: `[a\]b]`},
		{name: "raw astral", pattern: "[A👍B]"},
		{name: "unicode code point", pattern: `[\u{1F44D}A]`, flags: RegexFlags{Unicode: true}},
		{name: "unicode property", pattern: `[\p{Letter}A]`, flags: RegexFlags{Unicode: true}},
		{name: "unicode sets nested", pattern: `[[a-z]--[\q{x|y}]]`, flags: RegexFlags{UnicodeSets: true}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			assertKnownEndParserParity(t, testCase.pattern, testCase.flags)
		})
	}

	pattern := "[a]x]"
	if _, _, ok := ParseRegexCharacterClassWithEnd(pattern, -1, 3, RegexFlags{}); ok {
		t.Fatal("negative start unexpectedly succeeded")
	}
	if _, _, ok := ParseRegexCharacterClassWithEnd(pattern, 0, len(pattern)+1, RegexFlags{}); ok {
		t.Fatal("out-of-range end unexpectedly succeeded")
	}
	if _, _, ok := ParseRegexCharacterClassWithEnd(pattern, 0, 2, RegexFlags{}); ok {
		t.Fatal("end before closing bracket unexpectedly succeeded")
	}
	if _, _, ok := ParseRegexCharacterClassWithEnd(pattern, 0, len(pattern), RegexFlags{}); ok {
		t.Fatal("a later unrelated closing bracket unexpectedly matched")
	}
}

func FuzzParseRegexCharacterClassWithEndParity(f *testing.F) {
	for _, seed := range []string{
		"",
		"[]",
		"[^]",
		"before[abc]after",
		`[\]\-\u0041]`,
		`[\uD83D\uDC4D]`,
		`[[a-z]--[\q{x|y}]]`,
		`[0-[]]`,
		`[😀\c]`,
		`[\c😀]`,
		`[\q{\u{1F468}\u{200D}\u{1F469}}]`,
		`[\q{a\}b}]`,
		`[\q{a\\}b]`,
		`[a-\d😀]`,
		`[\d-z😀]`,
		`[\d-a-c]`,
		`[a-b--[c]]`,
		`[!-&&b]`,
		`[\q{&&}]`,
		`[z-a]`,
		`[\u{100000061}]`,
		`[\p]`,
		`[unterminated`,
		string([]byte{'[', 0xff, ']'}),
	} {
		for mode := range uint8(3) {
			f.Add(seed, mode)
		}
	}

	f.Fuzz(func(t *testing.T, pattern string, mode uint8) {
		if len(pattern) > 4<<10 {
			t.Skip()
		}
		var flags RegexFlags
		switch mode % 3 {
		case 1:
			flags.Unicode = true
		case 2:
			flags.UnicodeSets = true
		}
		assertKnownEndParserParity(t, pattern, flags)
	})
}

func assertKnownEndParserParity(t *testing.T, pattern string, flags RegexFlags) {
	t.Helper()
	IterateRegexCharacterClasses(pattern, flags, func(start, end int) {
		got, gotEnd, gotOK := ParseRegexCharacterClassWithEnd(pattern, start, end, flags)
		want, wantEnd, wantOK := ParseRegexCharacterClass(pattern, start, flags)
		// The old entry point can accept a prefix ending at an inner `]`
		// even though the boundary scanner correctly found a later matching
		// bracket (for example `[0-[]]` in v mode). The known-end entry point
		// intentionally rejects that inconsistent parse.
		if wantOK && wantEnd != end {
			if gotOK {
				t.Fatalf(
					"known-end parse accepted mismatched end for pattern %q, flags %+v, range [%d,%d): got (%+v, %d)",
					pattern, flags, start, end, got, gotEnd,
				)
			}
			return
		}
		if gotOK != wantOK || gotEnd != wantEnd || !reflect.DeepEqual(got, want) {
			t.Fatalf(
				"known-end parse mismatch for pattern %q, flags %+v, range [%d,%d): got (%+v, %d, %v), want (%+v, %d, %v)",
				pattern, flags, start, end, got, gotEnd, gotOK, want, wantEnd, wantOK,
			)
		}
	})
}

func TestParseRegexCharacterClass_RangeWithDashChain(t *testing.T) {
	// `[a-b-c]` — `a-b` range, then `-`, then `c`
	els := parseClass(t, "[a-b-c]", RegexFlags{})
	if len(els) != 3 {
		t.Fatalf("len=%d (got %+v)", len(els), els)
	}
	if els[0].Kind != RegexCharRange || els[0].Value != 'a' || els[0].Max != 'b' {
		t.Errorf("[0] = %+v", els[0])
	}
	if els[1].Kind != RegexCharSingle || els[1].Value != '-' {
		t.Errorf("[1] = %+v", els[1])
	}
	if els[2].Kind != RegexCharSingle || els[2].Value != 'c' {
		t.Errorf("[2] = %+v", els[2])
	}
}

func TestParseRegexCharacterClass_ControlEscape(t *testing.T) {
	u := RegexFlags{Unicode: true}
	v := RegexFlags{UnicodeSets: true}

	// Valid ControlLetter [A-Za-z] in all flag modes.
	for _, flags := range []RegexFlags{{}, u, v} {
		els := parseClass(t, `[\cA\cz]`, flags)
		want := []RegexCharElement{
			{Kind: RegexCharSingle, Value: 0x01, Start: 1, End: 4},
			{Kind: RegexCharSingle, Value: 0x1A, Start: 4, End: 7},
		}
		if !reflect.DeepEqual(els, want) {
			t.Errorf("flags=%+v: got %+v, want %+v", flags, els, want)
		}
		assertKnownEndParserParity(t, `[\cA\cz]`, flags)
	}

	// Annex B ClassControlLetter [0-9_] inside class in non-u mode.
	els := parseClass(t, `[\c0\c9\c_]`, RegexFlags{})
	wantAnnexBControl := []RegexCharElement{
		{Kind: RegexCharSingle, Value: 0x10, Start: 1, End: 4},
		{Kind: RegexCharSingle, Value: 0x19, Start: 4, End: 7},
		{Kind: RegexCharSingle, Value: 0x1F, Start: 7, End: 10},
	}
	if !reflect.DeepEqual(els, wantAnnexBControl) {
		t.Errorf(`[\c0\c9\c_] got %+v, want %+v`, els, wantAnnexBControl)
	}
	assertKnownEndParserParity(t, `[\c0\c9\c_]`, RegexFlags{})

	// Annex B fallback `\ [lookahead = c]` when not followed by [A-Za-z0-9_]:
	// consumes only `\` (1 byte) so `]` and multi-byte UTF-8 runes stay intact.
	annexBFallbackCases := []struct {
		name    string
		pattern string
		want    []RegexCharElement
	}{
		{
			name:    "bare \\c before closing bracket",
			pattern: `[\c]`,
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: '\\', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: 'c', Start: 2, End: 3},
			},
		},
		{
			name:    "astral followed by \\c before closing bracket",
			pattern: "[😀\\c]",
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 1, End: 5},
				{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 1, End: 5},
				{Kind: RegexCharSingle, Value: '\\', Start: 5, End: 6},
				{Kind: RegexCharSingle, Value: 'c', Start: 6, End: 7},
			},
		},
		{
			name:    "\\c followed by multi-byte UTF-8 rune",
			pattern: "[\\c😀]",
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: '\\', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: 'c', Start: 2, End: 3},
				{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 3, End: 7},
				{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 3, End: 7},
			},
		},
		{
			name:    "\\c followed by non-letter ASCII",
			pattern: `[\c!]`,
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: '\\', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: 'c', Start: 2, End: 3},
				{Kind: RegexCharSingle, Value: '!', Start: 3, End: 4},
			},
		},
		{
			name:    "\\c followed by dash range",
			pattern: `[\c-d]`,
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: '\\', Start: 1, End: 2},
				{Kind: RegexCharRange, Value: 'c', Max: 'd', Start: 2, MinEnd: 3, MaxStart: 4, End: 5},
			},
		},
		{
			name:    "range ending at \\c uses literal backslash",
			pattern: `[A-\c]`,
			want: []RegexCharElement{
				{Kind: RegexCharRange, Value: 'A', Max: '\\', Start: 1, MinEnd: 2, MaxStart: 3, End: 4},
				{Kind: RegexCharSingle, Value: 'c', Start: 4, End: 5},
			},
		},
	}
	for _, tc := range annexBFallbackCases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseClass(t, tc.pattern, RegexFlags{})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%q: got %+v, want %+v", tc.pattern, got, tc.want)
			}
			assertKnownEndParserParity(t, tc.pattern, RegexFlags{})
		})
	}

	// Unterminated `\c` at end of pattern must fail in all modes.
	for _, flags := range []RegexFlags{{}, u, v} {
		if _, _, ok := ParseRegexCharacterClass(`[\c`, 0, flags); ok {
			t.Errorf(`ParseRegexCharacterClass([\c, %+v) unexpectedly succeeded`, flags)
		}
	}

	// Under u/v mode, anything other than ASCII [A-Za-z] after `\c` is invalid.
	for _, flags := range []RegexFlags{u, v} {
		for _, pattern := range []string{`[\c]`, `[😀\c]`, `[\c😀]`, `[\c0]`, `[\c9]`, `[\c_]`, `[\c!]`} {
			if _, _, ok := ParseRegexCharacterClass(pattern, 0, flags); ok {
				t.Errorf("ParseRegexCharacterClass(%q, %+v) unexpectedly succeeded", pattern, flags)
			}
			if IterateRegexCharacterClasses(pattern, flags, func(int, int) {}) {
				t.Errorf("IterateRegexCharacterClasses(%q, %+v) unexpectedly succeeded", pattern, flags)
			}
		}
	}
}

func TestParseRegexCharacterClass_QStringDisjunctionEscapes(t *testing.T) {
	u := RegexFlags{Unicode: true}
	v := RegexFlags{UnicodeSets: true}

	validVCases := []struct {
		name    string
		pattern string
		want    []RegexCharElement
	}{
		{
			name:    "inner \\u{...} escapes",
			pattern: `[\q{\u{1F468}\u{200D}\u{1F469}}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 31},
			},
		},
		{
			name:    "inner \\u{...} followed by class char",
			pattern: `[\q{\u{1F468}\u{200D}\u{1F469}}a]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 31},
				{Kind: RegexCharSingle, Value: 'a', Start: 31, End: 32},
			},
		},
		{
			name:    "escaped closing brace",
			pattern: `[\q{a\}b}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 9},
			},
		},
		{
			name:    "escaped opening brace",
			pattern: `[\q{a\{b}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 9},
			},
		},
		{
			name:    "escaped backslash right before closing brace",
			pattern: `[\q{a\\}b]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 8},
				{Kind: RegexCharSingle, Value: 'b', Start: 8, End: 9},
			},
		},
		{
			name:    "escaped backslash plus escaped closing brace",
			pattern: `[\q{a\\\}b}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 11},
			},
		},
		{
			name:    "disjunction alternatives and empty alternatives",
			pattern: `[\q{a|b|}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 9},
			},
		},
		{
			name:    "all valid v-flag class string escapes",
			pattern: `[\q{\u{000041}\u0042\x43\cA\0\b\n\-\&\]\|\}|\u{10FFFF}}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 55},
			},
		},
		{
			name:    "single and escaped ampersands inside \\q{}",
			pattern: `[\q{&|&|\&&|&\&}]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 16},
			},
		},
	}
	for _, tc := range validVCases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseClass(t, tc.pattern, v)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%q: got %+v, want %+v", tc.pattern, got, tc.want)
			}
			assertKnownEndParserParity(t, tc.pattern, v)
		})
	}

	// Boundary scanning with adjacent classes and nested v-flag classes.
	boundaryCases := []struct {
		pattern string
		want    [][2]int
	}{
		{`[\q{\u{1F468}\u{200D}\u{1F469}}][a]`, [][2]int{{0, 32}, {32, 35}}},
		{`[\q{a\}b}][a]`, [][2]int{{0, 10}, {10, 13}}},
		{`[[\q{\u{41}\]}]--[x]]`, [][2]int{{1, 15}, {17, 20}, {0, 21}}},
	}
	for _, tc := range boundaryCases {
		var got [][2]int
		if !IterateRegexCharacterClasses(tc.pattern, v, func(s, e int) {
			got = append(got, [2]int{s, e})
		}) {
			t.Fatalf("IterateRegexCharacterClasses(%q, v) failed", tc.pattern)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: got %v, want %v", tc.pattern, got, tc.want)
		}
	}

	// Invalid / unterminated `\q` forms under v flag must fail in both layer 1
	// (IterateRegexCharacterClasses) and layer 2 (ParseRegexCharacterClass).
	invalidVCases := []string{
		`[\q]`,
		`[\q{\u{41}]`,
		`[\q{a\}]`,
		`[\q{abc`,
		`[\q{a\`,
		`[\q{\u{}}]`,
		`[\q{\u{110000}}]`,
		`[\q{\u{100000061}}]`,
		`[\q{\u{xyz}}]`,
		`[\q{\u004}]`,
		`[\q{\x4}]`,
		`[\q{\c}]`,
		`[\q{\c0}]`,
		`[\q{\01}]`,
		`[\q{\d}]`,
		`[\q{\p{Letter}}]`,
		`[\q{\q{a}}]`,
		`[\q{\a}]`,
		// Unescaped ClassSetSyntaxCharacters inside `\q{...}`:
		`[\q{ab|c]d}]`,
		`[\q{a-b}]`,
		`[\q{a(b}]`,
		`[\q{a)b}]`,
		`[\q{a[b}]`,
		`[\q{a{b}]`,
		`[\q{a/b}]`,
		// All 19 ClassSetReservedDoublePunctuators inside `\q{...}`:
		`[\q{&&}]`,
		`[\q{!!}]`,
		`[\q{##}]`,
		`[\q{$$}]`,
		`[\q{%%}]`,
		`[\q{**}]`,
		`[\q{++}]`,
		`[\q{,,}]`,
		`[\q{..}]`,
		`[\q{::}]`,
		`[\q{;;}]`,
		`[\q{<<}]`,
		`[\q{==}]`,
		`[\q{>>}]`,
		`[\q{??}]`,
		`[\q{@@}]`,
		`[\q{^^}]`,
		"[\x5cq{``}]",
		`[\q{~~}]`,
		`[\q{\&&&}]`,
		`[\q{&&\&}]`,
	}
	for _, pattern := range invalidVCases {
		if _, _, ok := ParseRegexCharacterClass(pattern, 0, v); ok {
			t.Errorf("ParseRegexCharacterClass(%q, v) unexpectedly succeeded", pattern)
		}
		if IterateRegexCharacterClasses(pattern, v, func(int, int) {}) {
			t.Errorf("IterateRegexCharacterClasses(%q, v) unexpectedly succeeded", pattern)
		}
	}

	// `\q` is not a valid escape in u-flag mode.
	for _, pattern := range []string{`[\q{a}]`, `[\q]`} {
		if _, _, ok := ParseRegexCharacterClass(pattern, 0, u); ok {
			t.Errorf("ParseRegexCharacterClass(%q, u) unexpectedly succeeded", pattern)
		}
	}

	// Non-u/non-v mode treats `\q` as identity escape `q`.
	legacyEls := parseClass(t, `[\q{a}]`, RegexFlags{})
	wantLegacy := []RegexCharElement{
		{Kind: RegexCharSingle, Value: 'q', Start: 1, End: 3},
		{Kind: RegexCharSingle, Value: '{', Start: 3, End: 4},
		{Kind: RegexCharSingle, Value: 'a', Start: 4, End: 5},
		{Kind: RegexCharSingle, Value: '}', Start: 5, End: 6},
	}
	if !reflect.DeepEqual(legacyEls, wantLegacy) {
		t.Errorf("legacy [\\q{a}] got %+v, want %+v", legacyEls, wantLegacy)
	}
}

func TestParseRegexCharacterClass_AnnexBClassEscapeRanges(t *testing.T) {
	u := RegexFlags{Unicode: true}
	v := RegexFlags{UnicodeSets: true}

	// Non-u Annex B: `ClassAtom - ClassAtom` with a character-class escape on
	// either side parses as literal left, literal `-`, and right (consuming all
	// three atoms before continuing with ClassRanges).
	annexBCases := []struct {
		name    string
		pattern string
		want    []RegexCharElement
	}{
		{
			name:    "a-\\d with trailing astral",
			pattern: "[a-\\d😀]",
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: 'a', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: '-', Start: 2, End: 3},
				{Kind: RegexCharBreaker, Start: 3, End: 5},
				{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 5, End: 9},
				{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 5, End: 9},
			},
		},
		{
			name:    "a-\\w with trailing astral",
			pattern: "[a-\\w😀]",
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: 'a', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: '-', Start: 2, End: 3},
				{Kind: RegexCharBreaker, Start: 3, End: 5},
				{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 5, End: 9},
				{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 5, End: 9},
			},
		},
		{
			name:    "a-\\s with trailing astral",
			pattern: "[a-\\s😀]",
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: 'a', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: '-', Start: 2, End: 3},
				{Kind: RegexCharBreaker, Start: 3, End: 5},
				{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 5, End: 9},
				{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 5, End: 9},
			},
		},
		{
			name:    "\\d-z with trailing astral",
			pattern: "[\\d-z😀]",
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 3},
				{Kind: RegexCharSingle, Value: '-', Start: 3, End: 4},
				{Kind: RegexCharSingle, Value: 'z', Start: 4, End: 5},
				{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 5, End: 9},
				{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 5, End: 9},
			},
		},
		{
			name:    "\\d-\\w both sides breakers",
			pattern: `[\d-\w]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 3},
				{Kind: RegexCharSingle, Value: '-', Start: 3, End: 4},
				{Kind: RegexCharBreaker, Start: 4, End: 6},
			},
		},
		{
			name:    "\\d-a-c consumes \\d-a so a-c is not a range",
			pattern: `[\d-a-c]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 3},
				{Kind: RegexCharSingle, Value: '-', Start: 3, End: 4},
				{Kind: RegexCharSingle, Value: 'a', Start: 4, End: 5},
				{Kind: RegexCharSingle, Value: '-', Start: 5, End: 6},
				{Kind: RegexCharSingle, Value: 'c', Start: 6, End: 7},
			},
		},
		{
			name:    "\\d-a-b-d parses trailing b-d as range",
			pattern: `[\d-a-b-d]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 3},
				{Kind: RegexCharSingle, Value: '-', Start: 3, End: 4},
				{Kind: RegexCharSingle, Value: 'a', Start: 4, End: 5},
				{Kind: RegexCharSingle, Value: '-', Start: 5, End: 6},
				{Kind: RegexCharRange, Value: 'b', Max: 'd', Start: 6, MinEnd: 7, MaxStart: 8, End: 9},
			},
		},
		{
			name:    "a-\\d--z parses trailing --z as dash-to-z range",
			pattern: `[a-\d--z]`,
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: 'a', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: '-', Start: 2, End: 3},
				{Kind: RegexCharBreaker, Start: 3, End: 5},
				{Kind: RegexCharRange, Value: '-', Max: 'z', Start: 5, MinEnd: 6, MaxStart: 7, End: 8},
			},
		},
		{
			name:    "\\d--a-c consumes \\d-- then a-c range",
			pattern: `[\d--a-c]`,
			want: []RegexCharElement{
				{Kind: RegexCharBreaker, Start: 1, End: 3},
				{Kind: RegexCharSingle, Value: '-', Start: 3, End: 4},
				{Kind: RegexCharSingle, Value: '-', Start: 4, End: 5},
				{Kind: RegexCharRange, Value: 'a', Max: 'c', Start: 5, MinEnd: 6, MaxStart: 7, End: 8},
			},
		},
		{
			name:    "leading --\\d",
			pattern: `[--\d]`,
			want: []RegexCharElement{
				{Kind: RegexCharSingle, Value: '-', Start: 1, End: 2},
				{Kind: RegexCharSingle, Value: '-', Start: 2, End: 3},
				{Kind: RegexCharBreaker, Start: 3, End: 5},
			},
		},
	}
	for _, tc := range annexBCases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseClass(t, tc.pattern, RegexFlags{})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%q: got %+v, want %+v", tc.pattern, got, tc.want)
			}
			assertKnownEndParserParity(t, tc.pattern, RegexFlags{})
		})
	}

	// Under u mode, class-escape ranges are SyntaxErrors while boundary dashes remain valid.
	for _, pattern := range []string{
		`[a-\d]`, `[a-\w]`, `[a-\s]`, `[a-\D]`, `[a-\W]`, `[a-\S]`,
		`[\d-z]`, `[\w-z]`, `[\s-z]`, `[\d-\w]`, `[--\d]`,
		`[a-\p{Letter}]`, `[\p{Letter}-z]`,
	} {
		if _, _, ok := ParseRegexCharacterClass(pattern, 0, u); ok {
			t.Errorf("ParseRegexCharacterClass(%q, u) unexpectedly succeeded", pattern)
		}
	}
	for _, pattern := range []string{`[\d-]`, `[-\d]`, `[\p{Letter}-]`, `[\b-a]`} {
		parseClass(t, pattern, u)
		assertKnownEndParserParity(t, pattern, u)
	}

	// Under v mode, unescaped single `-` must separate ClassSetCharacter - ClassSetCharacter.
	for _, pattern := range []string{
		`[a-\d]`, `[\d-z]`, `[a-\p{Letter}]`, `[\p{Letter}-z]`,
		`[a-\q{b}]`, `[\q{a}-b]`, `[a-[b]]`, `[[a]-b]`, `[0-[]]`,
		`[a-]`, `[-a]`, `[a-b-c]`, `[a---b]`,
	} {
		if _, _, ok := ParseRegexCharacterClass(pattern, 0, v); ok {
			t.Errorf("ParseRegexCharacterClass(%q, v) unexpectedly succeeded", pattern)
		}
	}
	// Escaped dashes and set subtraction remain valid in v mode.
	for _, pattern := range []string{`[\--z]`, `[!-\-]`, `[a\-\d]`, `[\d\-z]`, `[\d--[3]]`, `[\q{a}--\q{b}]`} {
		parseClass(t, pattern, v)
		assertKnownEndParserParity(t, pattern, v)
	}
}

func TestSkipPatternEscape_OutsideVsInsideClass(t *testing.T) {
	u := RegexFlags{Unicode: true}
	v := RegexFlags{UnicodeSets: true}

	// Outside a character class, Annex B `\c` only recognizes ASCII [A-Za-z],
	// NOT [0-9_], so `\c0` and `\c_` leave `\` standing alone (step=1).
	for _, pat := range []string{`\c0`, `\c9`, `\c_`} {
		step, ok := SkipPatternEscape(pat, 0, RegexFlags{})
		if !ok || step != 1 {
			t.Errorf("SkipPatternEscape(%q, legacy) = (%d, %v), want (1, true)", pat, step, ok)
		}
		if _, ok := SkipPatternEscape(pat, 0, u); ok {
			t.Errorf("SkipPatternEscape(%q, u) unexpectedly succeeded", pat)
		}
		if _, ok := SkipPatternEscape(pat, 0, v); ok {
			t.Errorf("SkipPatternEscape(%q, v) unexpectedly succeeded", pat)
		}
	}
	for _, flags := range []RegexFlags{{}, u, v} {
		step, ok := SkipPatternEscape(`\cA`, 0, flags)
		if !ok || step != 3 {
			t.Errorf("SkipPatternEscape(\\cA, %+v) = (%d, %v), want (3, true)", flags, step, ok)
		}
	}

	// Outside a character class, `\q` and `\q{...}` are invalid in both u and v.
	for _, flags := range []RegexFlags{u, v} {
		for _, pat := range []string{`\q`, `\q{a}`, `\p`, `\P`, `\p{Letter`} {
			if _, ok := SkipPatternEscape(pat, 0, flags); ok {
				t.Errorf("SkipPatternEscape(%q, %+v) unexpectedly succeeded", pat, flags)
			}
		}
	}
	if step, ok := SkipPatternEscape(`\q{a}`, 0, RegexFlags{}); !ok || step != 2 {
		t.Errorf("SkipPatternEscape(\\q{a}, legacy) = (%d, %v), want (2, true)", step, ok)
	}

	// IterateRegexCharacterClasses must abort before reaching later classes on
	// invalid `\q` / `\p` / `\P` escapes both outside and inside classes.
	for _, tc := range []struct {
		pattern string
		flags   RegexFlags
	}{
		{`\q{a}[👶🏻]`, v},
		{`\q[👶🏻]`, u},
		{`\q[👶🏻]`, v},
		{`[\q{a}][👶🏻]`, u},
		{`[\q][👶🏻]`, v},
		{`\p[👶🏻]`, u},
		{`\P[👶🏻]`, v},
		{`[\p][👶🏻]`, u},
		{`[\P][👶🏻]`, v},
	} {
		called := 0
		if IterateRegexCharacterClasses(tc.pattern, tc.flags, func(int, int) { called++ }) {
			t.Errorf("IterateRegexCharacterClasses(%q, %+v) unexpectedly succeeded", tc.pattern, tc.flags)
		}
		if called != 0 {
			t.Errorf("IterateRegexCharacterClasses(%q, %+v) invoked cb %d times, want 0", tc.pattern, tc.flags, called)
		}
	}

	// Legacy `\c0` outside a class leaves `c` and `0` as literals before `[a]`.
	var got [][2]int
	if !IterateRegexCharacterClasses(`\c0[a]`, RegexFlags{}, func(s, e int) {
		got = append(got, [2]int{s, e})
	}) {
		t.Fatal(`IterateRegexCharacterClasses(\c0[a], legacy) failed`)
	}
	if want := [][2]int{{3, 6}}; !reflect.DeepEqual(got, want) {
		t.Errorf(`\c0[a]: got %v, want %v`, got, want)
	}
}

func TestParseRegexCharacterClass_ReversedRangesAndUnicodeEscapes(t *testing.T) {
	u := RegexFlags{Unicode: true}
	v := RegexFlags{UnicodeSets: true}

	// Reversed ranges are invalid in all flag modes.
	for _, flags := range []RegexFlags{{}, u, v} {
		for _, pattern := range []string{`[z-a]`, `[a-\-]`, `[a-\b]`, `[\uDC00-\uD800]`} {
			if _, _, ok := ParseRegexCharacterClass(pattern, 0, flags); ok {
				t.Errorf("ParseRegexCharacterClass(%q, %+v) unexpectedly succeeded", pattern, flags)
			}
		}
	}
	// `[a--]` and `[a--b]` are reversed ranges (`a` > `-`) in legacy and u modes
	// (`[a--b]` is valid subtraction in v mode).
	for _, flags := range []RegexFlags{{}, u} {
		for _, pattern := range []string{`[a--]`, `[a--b]`} {
			if _, _, ok := ParseRegexCharacterClass(pattern, 0, flags); ok {
				t.Errorf("ParseRegexCharacterClass(%q, %+v) unexpectedly succeeded", pattern, flags)
			}
		}
	}
	// Annex B `\c` resolves to literal `\` (0x5C), so `[a-\c]` and `[z-\c]` are reversed.
	for _, pattern := range []string{`[a-\c]`, `[z-\c]`} {
		if _, _, ok := ParseRegexCharacterClass(pattern, 0, RegexFlags{}); ok {
			t.Errorf("ParseRegexCharacterClass(%q, legacy) unexpectedly succeeded", pattern)
		}
	}
	// Astral range ordering under u/v.
	for _, flags := range []RegexFlags{u, v} {
		parseClass(t, `[👍-🚀]`, flags)
		if _, _, ok := ParseRegexCharacterClass(`[🚀-👍]`, 0, flags); ok {
			t.Errorf("ParseRegexCharacterClass([🚀-👍], %+v) unexpectedly succeeded", flags)
		}
		// Out-of-range / overflowing `\u{...}` and bare `\p`/`\P` are rejected.
		for _, pattern := range []string{`[\u{}]`, `[\u{110000}]`, `[\u{100000061}]`, `[\p]`, `[\P]`, `[\p{Letter`} {
			if _, _, ok := ParseRegexCharacterClass(pattern, 0, flags); ok {
				t.Errorf("ParseRegexCharacterClass(%q, %+v) unexpectedly succeeded", pattern, flags)
			}
		}
	}
	// Legacy bare `\p`/`\P` remain identity escapes.
	if els := parseClass(t, `[\p\P]`, RegexFlags{}); len(els) != 2 || els[0].Value != 'p' || els[1].Value != 'P' {
		t.Errorf("legacy [\\p\\P] got %+v", els)
	}
}

func TestParseRegexCharacterClass_LegacyOctalAndAstralRanges(t *testing.T) {
	u := RegexFlags{Unicode: true}
	v := RegexFlags{UnicodeSets: true}

	// Annex B LegacyOctalEscapeSequence (`[0-3][0-7]{0,2}` or `[4-7][0-7]?`).
	octalRange := parseClass(t, `[\000-\037]`, RegexFlags{})
	wantOctalRange := []RegexCharElement{
		{Kind: RegexCharRange, Value: 0x00, Max: 0x1F, Start: 1, MinEnd: 5, MaxStart: 6, End: 10},
	}
	if !reflect.DeepEqual(octalRange, wantOctalRange) {
		t.Errorf(`[\000-\037] got %+v, want %+v`, octalRange, wantOctalRange)
	}
	octalEls := parseClass(t, `[\377\400\08\7]`, RegexFlags{})
	wantOctalEls := []RegexCharElement{
		{Kind: RegexCharSingle, Value: 0xFF, Start: 1, End: 5},
		{Kind: RegexCharSingle, Value: 0x20, Start: 5, End: 8},
		{Kind: RegexCharSingle, Value: '0', Start: 8, End: 9},
		{Kind: RegexCharSingle, Value: 0x00, Start: 9, End: 11},
		{Kind: RegexCharSingle, Value: '8', Start: 11, End: 12},
		{Kind: RegexCharSingle, Value: 0x07, Start: 12, End: 14},
	}
	if !reflect.DeepEqual(octalEls, wantOctalEls) {
		t.Errorf(`[\377\400\08\7] got %+v, want %+v`, octalEls, wantOctalEls)
	}
	// Under u/v mode, `\0` followed by any digit and `\1`..`\7` are rejected.
	for _, flags := range []RegexFlags{u, v} {
		parseClass(t, `[\0]`, flags)
		for _, pattern := range []string{`[\00]`, `[\08]`, `[\000-\037]`, `[\1]`, `[\7]`} {
			if _, _, ok := ParseRegexCharacterClass(pattern, 0, flags); ok {
				t.Errorf("ParseRegexCharacterClass(%q, %+v) unexpectedly succeeded", pattern, flags)
			}
		}
	}

	// Legacy non-unicode astral splitting in ranges:
	// `[😀-\uFFFF]` -> `[0xD83D, Range(0xDE00, 0xFFFF)]`
	astralRange := parseClass(t, `[😀-\uFFFF]`, RegexFlags{})
	wantAstralRange := []RegexCharElement{
		{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 1, End: 5},
		{Kind: RegexCharRange, Value: 0xDE00, Max: 0xFFFF, Start: 1, MinEnd: 5, MaxStart: 6, End: 12},
	}
	if !reflect.DeepEqual(astralRange, wantAstralRange) {
		t.Errorf(`[😀-\uFFFF] got %+v, want %+v`, astralRange, wantAstralRange)
	}
	// `[a-😀-\uFFFF]` -> `[Range('a', 0xD83D), Range(0xDE00, 0xFFFF)]`
	chainedAstral := parseClass(t, `[a-😀-\uFFFF]`, RegexFlags{})
	wantChainedAstral := []RegexCharElement{
		{Kind: RegexCharRange, Value: 'a', Max: 0xD83D, Start: 1, MinEnd: 2, MaxStart: 3, End: 7},
		{Kind: RegexCharRange, Value: 0xDE00, Max: 0xFFFF, Start: 3, MinEnd: 7, MaxStart: 8, End: 14},
	}
	if !reflect.DeepEqual(chainedAstral, wantChainedAstral) {
		t.Errorf(`[a-😀-\uFFFF] got %+v, want %+v`, chainedAstral, wantChainedAstral)
	}
	// `[😀-😁]` -> `0xDE00 > 0xD83D` (reversed range in legacy mode).
	if _, _, ok := ParseRegexCharacterClass(`[😀-😁]`, 0, RegexFlags{}); ok {
		t.Error(`ParseRegexCharacterClass([😀-😁], legacy) unexpectedly succeeded`)
	}
	// `[\d-😀]` -> `[Breaker(\d), Single('-'), Single(0xD83D), Single(0xDE00)]`.
	breakerAstral := parseClass(t, `[\d-😀]`, RegexFlags{})
	wantBreakerAstral := []RegexCharElement{
		{Kind: RegexCharBreaker, Start: 1, End: 3},
		{Kind: RegexCharSingle, Value: '-', Start: 3, End: 4},
		{Kind: RegexCharSingle, Value: 0xD83D, IsLoneSurrogate: true, Start: 4, End: 8},
		{Kind: RegexCharSingle, Value: 0xDE00, IsLoneSurrogate: true, Start: 4, End: 8},
	}
	if !reflect.DeepEqual(breakerAstral, wantBreakerAstral) {
		t.Errorf(`[\d-😀] got %+v, want %+v`, breakerAstral, wantBreakerAstral)
	}
}

func TestParseRegexCharacterClass_VFlagClassSetExpressions(t *testing.T) {
	v := RegexFlags{UnicodeSets: true}

	// Valid ES2024 v-flag ClassSetExpression forms parse cleanly and validate.
	for _, pattern := range []string{
		`[a--b]`,
		`[\p{ASCII}--[0-9]]`,
		`[[a-z]--[aeiou]]`,
		`[a--b--c]`,
		`[a&&b]`,
		`[a&&b&&c]`,
		`[a-b[c]]`,
		`[[a]b-c]`,
		`[\--z]`,
		`[!-\-]`,
		`[a--\-]`,
		`[\---a]`,
		`[\q{a}--\q{b}]`,
		`[a&b]`,
		`[a\&&b]`,
		`[a&\&b]`,
		`[^^]`,
		`[!-&]`,
	} {
		if !IsValidRegexPattern(pattern, v) {
			t.Errorf("IsValidRegexPattern(%q, v) = false, want true", pattern)
		}
		parseClass(t, pattern, v)
		assertKnownEndParserParity(t, pattern, v)
	}

	// Invalid ES2024 v-flag ClassSetExpression / ClassSetCharacter forms are
	// rejected by the grammar authority (IsValidRegexPattern).
	for _, pattern := range []string{
		`[a-b--[c]]`,
		`[a-z--[aeiou]]`,
		`[a-b&&[c]]`,
		`[--a]`,
		`[a--]`,
		`[&&a]`,
		`[a&&]`,
		`[a----b]`,
		`[a&&&&b]`,
		`[a&&&b]`,
		`[a--[b]&&[c]]`,
		`[a&&[b]--[c]]`,
		`[ab--c]`,
		`[a--bc]`,
		`[ab&&c]`,
		`[a&&bc]`,
		`[a--b-c]`,
		`[a&&b-c]`,
		`[!-&&b]`,
		`[a-(]`,
		`[a-)]`,
		`[a-{]`,
		`[a-}]`,
		`[a-/]`,
		`[a-|]`,
		`[(a)]`,
		`[{a}]`,
		`[a/b]`,
		`[a|b]`,
		`[^\q{ab}]`,
		// All 19 ClassSetReservedDoublePunctuators inside v class body:
		`[!!]`,
		`[##]`,
		`[$$]`,
		`[%%]`,
		`[**]`,
		`[++]`,
		`[,,]`,
		`[..]`,
		`[::]`,
		`[;;]`,
		`[<<]`,
		`[==]`,
		`[>>]`,
		`[??]`,
		`[@@]`,
		`[^^^]`,
		"[``]",
		`[~~]`,
	} {
		if IsValidRegexPattern(pattern, v) {
			t.Errorf("IsValidRegexPattern(%q, v) unexpectedly succeeded", pattern)
		}
	}
}
