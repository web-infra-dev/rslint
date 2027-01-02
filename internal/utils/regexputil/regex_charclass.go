// cspell:ignore octals
package regexputil

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// ---------------------------------------------------------------------------
// Public types
// ---------------------------------------------------------------------------

// RegexFlags captures the subset of ECMAScript regex flags that affects how
// patterns (and in particular character classes) are parsed.
type RegexFlags struct {
	Unicode     bool // u flag
	UnicodeSets bool // v flag
}

// UV reports whether unicode/unicodeSets mode is active (either u or v).
func (f RegexFlags) UV() bool { return f.Unicode || f.UnicodeSets }

// ParseRegexFlags returns a RegexFlags from a flag string (e.g. "gui").
func ParseRegexFlags(flags string) RegexFlags {
	return RegexFlags{
		Unicode:     strings.ContainsRune(flags, 'u'),
		UnicodeSets: strings.ContainsRune(flags, 'v'),
	}
}

// IsValidRegexFlags reports whether flags contains only valid ECMAScript RegExp
// flag characters without duplicates or conflicting `u` and `v` flags.
func IsValidRegexFlags(flags string) bool {
	var seen uint8
	for i := range len(flags) {
		var bit uint8
		switch flags[i] {
		case 'd':
			bit = 1 << 0
		case 'g':
			bit = 1 << 1
		case 'i':
			bit = 1 << 2
		case 'm':
			bit = 1 << 3
		case 's':
			bit = 1 << 4
		case 'u':
			bit = 1 << 5
		case 'v':
			bit = 1 << 6
		case 'y':
			bit = 1 << 7
		default:
			return false
		}
		if seen&bit != 0 {
			return false
		}
		seen |= bit
	}
	const uv = (1 << 5) | (1 << 6)
	return seen&uv != uv
}

// RegexCharElementKind classifies one element of a character class body.
type RegexCharElementKind int

const (
	// RegexCharSingle is a single character element (literal, escape, …).
	RegexCharSingle RegexCharElementKind = iota
	// RegexCharRange is a character range `a-b` (inclusive on both ends).
	// Value is the `a` side; Max is the `b` side. Only the min/max endpoints
	// appear in the resulting character sequence — the inner characters are
	// implicit.
	RegexCharRange
	// RegexCharBreaker is any element that interrupts a contiguous character
	// sequence within a class: `\d`, `\D`, `\w`, `\W`, `\s`, `\S`, `\b`, `\B`,
	// `\p{...}`, `\P{...}`, `\q{...}` (v-flag), nested `[...]` (v-flag), or a
	// v-flag set operator `--` / `&&`.
	RegexCharBreaker
)

// RegexCharElement is one element of a parsed character class body.
//
// For RegexCharSingle:
//   - Value holds the element's effective value (UTF-16 code unit or the
//     astral code point when combined via `\uHHHH\uHHHH` under u/v).
//   - IsUBrace is true iff the element was written as `\u{H...}`.
//   - IsLoneSurrogate is true iff the element is a lone surrogate from a raw
//     astral character under non-u mode (where regexpp sees it as two units).
//
// For RegexCharRange:
//   - Value / IsUBrace describe the `a` endpoint covering [Start, MinEnd).
//   - Max / MaxIsUBrace describe the `b` endpoint covering [MaxStart, End).
//
// For RegexCharBreaker:
//   - Value, Max, IsUBrace are unused.
//
// Start / End are byte offsets within the pattern text covering the element's
// source extent.
type RegexCharElement struct {
	Kind            RegexCharElementKind
	Value           uint32
	IsUBrace        bool
	IsLoneSurrogate bool

	Max         uint32
	MaxIsUBrace bool

	Start    int
	End      int
	MinEnd   int
	MaxStart int
}

// ---------------------------------------------------------------------------
// Pattern scanner (layer 1)
// ---------------------------------------------------------------------------

// IterateRegexCharacterClasses walks a regex pattern and invokes cb once per
// top-level character class (including any v-flag nested classes, at each
// nesting level). cb receives the byte range [start, end) covering `[`..`]`.
//
// Returns false if the pattern is malformed (unterminated class, unterminated
// escape at EOF). When false, cb may have been invoked for classes encountered
// before the error.
func IterateRegexCharacterClasses(pattern string, flags RegexFlags, cb func(start, end int)) bool {
	i := 0
	for i < len(pattern) {
		switch pattern[i] {
		case '\\':
			step, ok := skipEscape(pattern, i, flags, false)
			if !ok {
				return false
			}
			i += step
		case '[':
			end, ok := iterateClassFromLBracket(pattern, i, flags, cb)
			if !ok {
				return false
			}
			i = end
		case '(':
			// Parens don't affect character-class scanning; consume and continue.
			i++
		default:
			_, w := ecmascript.DecodeStringRune(pattern[i:])
			if w == 0 {
				i++
			} else {
				i += w
			}
		}
	}
	return true
}

// iterateClassFromLBracket scans a character class starting at pattern[start]
// (which must be `[`) in a single linear pass. Invokes cb for the class (and,
// under v flag, for any nested classes in post-order: innermost first). Returns
// the index just past `]`, or ok=false on malformed input without invoking cb
// for any class inside the malformed outermost class.
func iterateClassFromLBracket(pattern string, start int, flags RegexFlags, cb func(start, end int)) (int, bool) {
	if !flags.UnicodeSets {
		end, ok := ClassEnd(pattern, start, flags)
		if !ok {
			return start, false
		}
		cb(start, end)
		return end, true
	}
	if start >= len(pattern) || pattern[start] != '[' {
		return start, false
	}

	var stackBuf [16]int
	stack := append(stackBuf[:0], start)
	var completedBuf [16][2]int
	completed := completedBuf[:0]

	i := start + 1
	if i < len(pattern) && pattern[i] == '^' {
		i++
	}
	for i < len(pattern) {
		c := pattern[i]
		switch c {
		case '\\':
			step, ok := skipEscape(pattern, i, flags, true)
			if !ok {
				return start, false
			}
			i += step
		case '[':
			stack = append(stack, i)
			i++
			if i < len(pattern) && pattern[i] == '^' {
				i++
			}
		case ']':
			open := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			i++
			if len(stack) == 0 {
				for _, span := range completed {
					cb(span[0], span[1])
				}
				cb(open, i)
				return i, true
			}
			completed = append(completed, [2]int{open, i})
		default:
			if c < utf8.RuneSelf {
				i++
			} else {
				_, w := ecmascript.DecodeStringRune(pattern[i:])
				if w == 0 {
					i++
				} else {
					i += w
				}
			}
		}
	}
	return start, false
}

// ClassEnd returns the byte index just past the matching `]` for a class
// starting at `[` at pattern[start]. Handles escaped `]`, v-flag nested
// classes, and `\q{...}` string disjunctions (including escaped `\]` / `\}`
// and `\u{...}` inside braces).
func ClassEnd(pattern string, start int, flags RegexFlags) (int, bool) {
	if start >= len(pattern) || pattern[start] != '[' {
		return start, false
	}
	i := start + 1
	// A leading `^` is not an element by itself.
	if i < len(pattern) && pattern[i] == '^' {
		i++
	}
	depth := 1
	for i < len(pattern) {
		c := pattern[i]
		switch {
		case c == '\\':
			step, ok := skipEscape(pattern, i, flags, true)
			if !ok {
				return start, false
			}
			i += step
		case c == '[' && flags.UnicodeSets:
			depth++
			i++
		case c == ']':
			depth--
			i++
			if depth == 0 {
				return i, true
			}
		default:
			if c < utf8.RuneSelf {
				i++
			} else {
				_, w := ecmascript.DecodeStringRune(pattern[i:])
				if w == 0 {
					i++
				} else {
					i += w
				}
			}
		}
	}
	return start, false
}

// SkipPatternEscape returns how many bytes a `\`-prefixed escape consumes at
// pattern[i] (including the leading `\`) outside a character class for
// pattern-boundary scanning. A step of 1 means the backslash isn't opening an
// escape at all and stands on its own as a literal. Returns ok=false at EOF
// on `\`, and for escapes that are invalid outside a class under u/v mode
// (such as `\q` or `\c` without an ASCII letter).
func SkipPatternEscape(pattern string, i int, flags RegexFlags) (int, bool) {
	return skipEscape(pattern, i, flags, false)
}

func skipEscape(pattern string, i int, flags RegexFlags, inClass bool) (int, bool) {
	if i+1 >= len(pattern) {
		return 0, false
	}
	next := pattern[i+1]
	switch next {
	case 'x':
		if i+4 <= len(pattern) {
			if _, ok := parseFixedHex(pattern[i+2 : i+4]); ok {
				return 4, true
			}
		}
		return 2, true
	case 'u':
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			if !flags.UV() {
				return 2, true
			}
			closeRel := strings.IndexByte(pattern[i+3:], '}')
			if closeRel < 0 {
				return 2, true // best-effort recover
			}
			return 3 + closeRel + 1, true
		}
		if _, ok := regexFixedUnicodeEscape(pattern, i); ok {
			return 6, true
		}
		return 2, true
	case 'c':
		// Outside a class, ControlLetter is ASCII [A-Za-z] in all modes.
		// Inside a class in Annex B (non-u/v), ClassControlLetter widens to
		// [0-9_]. With none of those following, u/v rejects the pattern and
		// Annex B leaves the backslash standing alone as a literal `\`.
		if i+2 < len(pattern) {
			ctrl := pattern[i+2]
			if isASCIILetter(ctrl) || (inClass && !flags.UV() && (isRegexDigit(ctrl) || ctrl == '_')) {
				return 3, true
			}
		}
		if flags.UV() {
			return 0, false
		}
		return 1, true
	case 'p', 'P':
		if !flags.UV() {
			return 2, true
		}
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			closeRel := strings.IndexByte(pattern[i+3:], '}')
			if closeRel >= 0 {
				return 3 + closeRel + 1, true
			}
		}
		return 0, false
	case 'q':
		if !flags.UV() {
			return 2, true
		}
		if !inClass || !flags.UnicodeSets {
			return 0, false
		}
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			end, _, _, ok := scanRegexVQString(pattern, i)
			if !ok {
				return 0, false
			}
			return end - i, true
		}
		return 0, false
	}
	// Generic two-byte escape (covers identity, \d, \w, ...).
	// Decode with DecodeStringRune so WTF-8 lone surrogates are consumed whole.
	_, w := ecmascript.DecodeStringRune(pattern[i+1:])
	if w == 0 {
		return 2, true
	}
	return 1 + w, true
}

// ---------------------------------------------------------------------------
// Character class body parser (layer 2)
// ---------------------------------------------------------------------------

// ParseRegexCharacterClass parses a character class starting at pattern[start]
// (which must be `[`). It returns the flat element list (ranges expanded into
// min/max; nested classes and set operators emitted as breakers at the
// position where they appear) and the byte index just past the closing `]`.
//
// The input range [start, end) is trusted to be well-formed (e.g. from a
// prior call to IterateRegexCharacterClasses).
//
// Note: nested v-flag classes themselves are not recursed into by this
// function — they appear only as RegexCharBreaker. Callers that want to scan
// nested classes should iterate them via IterateRegexCharacterClasses and
// call ParseRegexCharacterClass on each separately.
func ParseRegexCharacterClass(pattern string, start int, flags RegexFlags) ([]RegexCharElement, int, bool) {
	return parseRegexCharacterClass(pattern, start, flags, 0)
}

// ParseRegexCharacterClassWithEnd is ParseRegexCharacterClass with a
// previously discovered class end. Non-v callers use the known byte span as
// an element-capacity hint to avoid repeated slice growth for large classes.
// Unicode-set classes deliberately skip that preallocation:
// each nested callback receives the outer span, whose byte length can be much
// larger than its own flat element count. The cap also bounds over-allocation
// for escape-heavy and multibyte input, where bytes can outnumber elements.
func ParseRegexCharacterClassWithEnd(pattern string, start, end int, flags RegexFlags) ([]RegexCharElement, int, bool) {
	if start < 0 || end <= start || end > len(pattern) || pattern[end-1] != ']' {
		return nil, start, false
	}
	elementCapacity := 0
	if !flags.UnicodeSets {
		elementCapacity = end - start - 2
		if elementCapacity < 0 {
			elementCapacity = 0
		} else if elementCapacity > maxRegexCharacterClassPreallocation {
			elementCapacity = maxRegexCharacterClassPreallocation
		}
	}
	elements, parsedEnd, ok := parseRegexCharacterClass(pattern, start, flags, elementCapacity)
	if !ok || parsedEnd != end {
		return nil, start, false
	}
	if len(elements) == 0 {
		elements = nil
	}
	return elements, parsedEnd, true
}

const maxRegexCharacterClassPreallocation = 16 << 10

func parseRegexCharacterClass(pattern string, start int, flags RegexFlags, elementCapacity int) ([]RegexCharElement, int, bool) {
	if start >= len(pattern) || pattern[start] != '[' {
		return nil, start, false
	}
	i := start + 1
	if i < len(pattern) && pattern[i] == '^' {
		i++
	}

	var out []RegexCharElement
	if elementCapacity > 0 {
		out = make([]RegexCharElement, 0, elementCapacity)
	}
	pendingIdx := -1 // index into `out` of the preceding ClassAtom candidate for `-`

	appendAtom := func(el RegexCharElement) {
		if !flags.UV() && el.Kind == RegexCharSingle && el.Value > 0xFFFF {
			// In non-unicode ECMAScript mode, supplementary characters are two
			// UTF-16 code-unit atoms (so `[😀-\uFFFF]` forms `[0xD83D, 0xDE00-\uFFFF]`
			// and `[😀-😁]` rejects `0xDE00 > 0xD83D`).
			hi, lo := utf16.EncodeRune(rune(el.Value))
			out = append(out,
				RegexCharElement{Kind: RegexCharSingle, Value: uint32(hi), IsLoneSurrogate: true, Start: el.Start, End: el.End},
				RegexCharElement{Kind: RegexCharSingle, Value: uint32(lo), IsLoneSurrogate: true, Start: el.Start, End: el.End},
			)
		} else {
			out = append(out, el)
		}
		pendingIdx = len(out) - 1
	}

	for i < len(pattern) {
		c := pattern[i]
		switch {
		case c == ']':
			return out, i + 1, true

		case c == '\\':
			el, step, ok := readClassEscape(pattern, i, flags)
			if !ok {
				return nil, start, false
			}
			// Both single-character escapes and character-class escapes
			// (`\d`, `\w`, `\s`, `\p{...}`, `\q{...}`) act as ClassAtoms that
			// can precede `-`; the `-` branch decides whether that forms a
			// range, an Annex B literal union, or a u/v SyntaxError.
			appendAtom(el)
			i += step

		case c == '[' && flags.UnicodeSets:
			// v-flag nested class — emit as breaker; caller recurses via
			// IterateRegexCharacterClasses to parse nested contents.
			nestedEnd, ok := ClassEnd(pattern, i, flags)
			if !ok {
				return nil, start, false
			}
			out = append(out, RegexCharElement{Kind: RegexCharBreaker, Start: i, End: nestedEnd})
			i = nestedEnd
			pendingIdx = -1

		case (c == '-' || c == '&') && flags.UnicodeSets && i+1 < len(pattern) && pattern[i+1] == c:
			// v-flag set operator `--` or `&&` — breaker.
			out = append(out, RegexCharElement{Kind: RegexCharBreaker, Start: i, End: i + 2})
			i += 2
			pendingIdx = -1

		case c == '-' && (flags.UnicodeSets || pendingIdx >= 0 && i+1 < len(pattern) && pattern[i+1] != ']'):
			// In v-flag mode, any unescaped single `-` (not `--`, handled above)
			// must separate a `ClassSetRange :: ClassSetCharacter - ClassSetCharacter`.
			if flags.UnicodeSets && (pendingIdx < 0 || out[pendingIdx].Kind != RegexCharSingle ||
				i+1 >= len(pattern) || pattern[i+1] == ']' || pattern[i+1] == '[') {
				return nil, start, false
			}
			dashStart := i
			i++
			var nextEl RegexCharElement
			var step int
			var ok bool
			if pattern[i] == '\\' {
				nextEl, step, ok = readClassEscape(pattern, i, flags)
			} else {
				nextEl, step, ok = readRawClassChar(pattern, i, flags)
			}
			if !ok {
				return nil, start, false
			}
			// Under non-unicode mode, a supplementary RHS splits into its two
			// UTF-16 code units: the high surrogate ends the current range/union
			// and the low surrogate becomes the next standalone ClassAtom.
			var trailingLo RegexCharElement
			hasTrailingLo := false
			if !flags.UV() && nextEl.Kind == RegexCharSingle && nextEl.Value > 0xFFFF {
				hi, lo := utf16.EncodeRune(rune(nextEl.Value))
				trailingLo = RegexCharElement{
					Kind: RegexCharSingle, Value: uint32(lo), IsLoneSurrogate: true,
					Start: nextEl.Start, End: nextEl.End,
				}
				hasTrailingLo = true
				nextEl = RegexCharElement{
					Kind: RegexCharSingle, Value: uint32(hi), IsLoneSurrogate: true,
					Start: nextEl.Start, End: nextEl.End,
				}
			}
			minEl := out[pendingIdx]
			if minEl.Kind == RegexCharSingle && nextEl.Kind == RegexCharSingle {
				if minEl.Value > nextEl.Value {
					return nil, start, false
				}
				out[pendingIdx] = RegexCharElement{
					Kind:        RegexCharRange,
					Value:       minEl.Value,
					IsUBrace:    minEl.IsUBrace,
					Max:         nextEl.Value,
					MaxIsUBrace: nextEl.IsUBrace,
					Start:       minEl.Start,
					MinEnd:      minEl.End,
					MaxStart:    nextEl.Start,
					End:         nextEl.End,
				}
			} else {
				// Under u/v mode, a character-class escape (`\d`, `\w`, `\s`,
				// `\p{...}`, `\q{...}`) cannot bound a range. Under Annex B
				// (non-u), `ClassAtom - ClassAtom` evaluates to the union of
				// left, literal `-`, and right, consuming all three atoms.
				if flags.UV() {
					return nil, start, false
				}
				out = append(out,
					RegexCharElement{
						Kind:  RegexCharSingle,
						Value: '-',
						Start: dashStart,
						End:   dashStart + 1,
					},
					nextEl,
				)
			}
			i += step
			if hasTrailingLo {
				out = append(out, trailingLo)
				pendingIdx = len(out) - 1
			} else {
				pendingIdx = -1
			}

		default:
			el, step, ok := readRawClassChar(pattern, i, flags)
			if !ok {
				return nil, start, false
			}
			if el.Kind == RegexCharSingle {
				appendAtom(el)
			}
			i += step
		}
	}
	return nil, start, false // unterminated
}

// readClassEscape parses a `\`-prefixed token inside a character class. It
// emits one RegexCharElement: either RegexCharSingle or RegexCharBreaker.
func readClassEscape(pattern string, i int, flags RegexFlags) (RegexCharElement, int, bool) {
	if i+1 >= len(pattern) {
		return RegexCharElement{}, 0, false
	}
	next := pattern[i+1]
	switch next {
	case 'd', 'D', 'w', 'W', 's', 'S', 'b', 'B':
		// Note: inside a class, `\b` means U+0008 (backspace), not word
		// boundary. ESLint treats it as a single character. `\B` inside a
		// class is a syntax error under u mode; under non-u it's identity.
		// For our purposes, we treat `\b` as a RegexCharSingle with value 8
		// (backspace) and `\B` ... hmm.
		//
		// Actually: regexpp treats `\b` in class as Character(0x08) and `\B`
		// in class as a syntax error in u mode but identity in non-u.
		// `\d`/`\D`/`\w`/`\W`/`\s`/`\S` are CharacterSet (breaker).
		if next == 'b' {
			return RegexCharElement{
				Kind: RegexCharSingle, Value: 0x08, Start: i, End: i + 2,
			}, 2, true
		}
		if next == 'B' {
			if flags.UV() {
				return RegexCharElement{}, 0, false // u mode syntax error
			}
			// Under non-u, identity escape.
			return RegexCharElement{
				Kind: RegexCharSingle, Value: 'B', Start: i, End: i + 2,
			}, 2, true
		}
		return RegexCharElement{Kind: RegexCharBreaker, Start: i, End: i + 2}, 2, true
	case 'p', 'P':
		if flags.UV() {
			if i+2 < len(pattern) && pattern[i+2] == '{' {
				closeRel := strings.IndexByte(pattern[i+3:], '}')
				if closeRel >= 0 {
					end := i + 3 + closeRel + 1
					return RegexCharElement{Kind: RegexCharBreaker, Start: i, End: end}, end - i, true
				}
			}
			return RegexCharElement{}, 0, false
		}
		// Non-u mode: identity escape of `p`/`P`.
		return RegexCharElement{
			Kind: RegexCharSingle, Value: uint32(next), Start: i, End: i + 2,
		}, 2, true
	case 'q':
		if flags.UnicodeSets {
			if i+2 < len(pattern) && pattern[i+2] == '{' {
				end, _, _, ok := scanRegexVQString(pattern, i)
				if !ok {
					return RegexCharElement{}, 0, false
				}
				return RegexCharElement{Kind: RegexCharBreaker, Start: i, End: end}, end - i, true
			}
			return RegexCharElement{}, 0, false
		}
		if flags.Unicode {
			return RegexCharElement{}, 0, false
		}
		return RegexCharElement{
			Kind: RegexCharSingle, Value: 'q', Start: i, End: i + 2,
		}, 2, true
	case 'x':
		if i+4 <= len(pattern) {
			if v, ok := parseFixedHex(pattern[i+2 : i+4]); ok {
				return RegexCharElement{
					Kind: RegexCharSingle, Value: v, Start: i, End: i + 4,
				}, 4, true
			}
		}
		return RegexCharElement{
			Kind: RegexCharSingle, Value: 'x', Start: i, End: i + 2,
		}, 2, true
	case 'u':
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			if !flags.UV() {
				// Non-u mode: treat `\u` as identity `u`.
				return RegexCharElement{
					Kind: RegexCharSingle, Value: 'u', Start: i, End: i + 2,
				}, 2, true
			}
			value, end, ok := parseUnicodeBracedEscape(pattern, i)
			if !ok {
				return RegexCharElement{}, 0, false
			}
			return RegexCharElement{
				Kind: RegexCharSingle, Value: value, IsUBrace: true,
				Start: i, End: end,
			}, end - i, true
		}
		if hi, ok := regexFixedUnicodeEscape(pattern, i); ok {
			// Surrogate pair `\uHHHH\uHHHH` under u/v collapses to one element
			// with an astral value.
			if flags.UV() && hi >= 0xD800 && hi <= 0xDBFF {
				if lo, ok := regexFixedUnicodeEscape(pattern, i+6); ok && lo >= 0xDC00 && lo <= 0xDFFF {
					cp := 0x10000 + (hi-0xD800)*0x400 + (lo - 0xDC00)
					return RegexCharElement{
						Kind: RegexCharSingle, Value: cp, Start: i, End: i + 12,
					}, 12, true
				}
			}
			return RegexCharElement{
				Kind: RegexCharSingle, Value: hi, Start: i, End: i + 6,
			}, 6, true
		}
		return RegexCharElement{
			Kind: RegexCharSingle, Value: 'u', Start: i, End: i + 2,
		}, 2, true
	case 'n':
		return RegexCharElement{Kind: RegexCharSingle, Value: '\n', Start: i, End: i + 2}, 2, true
	case 't':
		return RegexCharElement{Kind: RegexCharSingle, Value: '\t', Start: i, End: i + 2}, 2, true
	case 'r':
		return RegexCharElement{Kind: RegexCharSingle, Value: '\r', Start: i, End: i + 2}, 2, true
	case 'v':
		return RegexCharElement{Kind: RegexCharSingle, Value: '\v', Start: i, End: i + 2}, 2, true
	case 'f':
		return RegexCharElement{Kind: RegexCharSingle, Value: '\f', Start: i, End: i + 2}, 2, true
	case '0', '1', '2', '3', '4', '5', '6', '7':
		if flags.UV() {
			if next == '0' && (i+2 >= len(pattern) || !isRegexDigit(pattern[i+2])) {
				return RegexCharElement{Kind: RegexCharSingle, Value: 0, Start: i, End: i + 2}, 2, true
			}
			return RegexCharElement{}, 0, false
		}
		// Annex B LegacyOctalEscapeSequence (`[0-3][0-7]{0,2}` or `[4-7][0-7]?`,
		// value 0..255). `\0` followed by `8`/`9` stops at 1 digit (NUL).
		maxDigits := 3
		if next > '3' {
			maxDigits = 2
		}
		val := uint32(next - '0')
		digits := 1
		for digits < maxDigits && i+1+digits < len(pattern) {
			d := pattern[i+1+digits]
			if d < '0' || d > '7' {
				break
			}
			val = val*8 + uint32(d-'0')
			digits++
		}
		step := 1 + digits
		return RegexCharElement{Kind: RegexCharSingle, Value: val, Start: i, End: i + step}, step, true
	case 'c':
		if i+2 < len(pattern) && isClassControlLetter(pattern[i+2], flags.UV()) {
			return RegexCharElement{
				Kind: RegexCharSingle, Value: uint32(pattern[i+2]) & 0x1F,
				Start: i, End: i + 3,
			}, 3, true
		}
		if flags.UV() {
			return RegexCharElement{}, 0, false
		}
		// Annex B `ClassAtomNoDash :: [~U] \ [lookahead = c]`: when `\c` is
		// not followed by a ControlLetter or ClassControlLetter, the backslash
		// stands alone as a literal `\` and `c` is parsed as the next atom.
		return RegexCharElement{
			Kind: RegexCharSingle, Value: '\\',
			Start: i, End: i + 1,
		}, 1, true
	}
	// Identity escape — value is the (possibly multi-byte) character after `\`.
	// Decode with DecodeStringRune so WTF-8 lone surrogates are preserved.
	r, w := ecmascript.DecodeStringRune(pattern[i+1:])
	if w == 0 {
		return RegexCharElement{}, 0, false
	}
	// Under u/v mode, identity escape of a letter/digit is a syntax error.
	// We relax this: let caller see the element and skip the regex if it
	// becomes problematic. (Most production code won't hit this.)
	return RegexCharElement{
		Kind: RegexCharSingle, Value: uint32(r), Start: i, End: i + 1 + w,
	}, 1 + w, true
}

// readRawClassChar reads a non-`\`-prefixed character inside a class body
// (i.e. a raw character at pattern[i]), preserving WTF-8 lone surrogates.
// Callers (parseRegexCharacterClass) split supplementary runes into UTF-16
// code-unit atoms when !flags.UV().
func readRawClassChar(pattern string, i int, _ RegexFlags) (RegexCharElement, int, bool) {
	if i >= len(pattern) {
		return RegexCharElement{}, 0, false
	}
	r, w := ecmascript.DecodeStringRune(pattern[i:])
	if w == 0 {
		return RegexCharElement{}, 0, false
	}
	return RegexCharElement{
		Kind: RegexCharSingle, Value: uint32(r), Start: i, End: i + w,
	}, w, true
}

func isClassControlLetter(b byte, uv bool) bool {
	return isASCIILetter(b) || (!uv && (isRegexDigit(b) || b == '_'))
}

// isClassSetSyntaxChar reports whether b is an ECMAScript ES2024
// ClassSetSyntaxCharacter: one of ( ) [ ] { } / - \ |.
func isClassSetSyntaxChar(b byte) bool {
	switch b {
	case '(', ')', '[', ']', '{', '}', '/', '-', '\\', '|':
		return true
	default:
		return false
	}
}

// isClassSetDoublePunctuator reports whether b is one of the 19 ASCII
// punctuators forbidden as a doubled sequence (ClassSetReservedDoublePunctuator)
// inside ES2024 v-flag character classes and `\q{...}` string disjunctions.
func isClassSetDoublePunctuator(b byte) bool {
	switch b {
	case '&', '!', '#', '$', '%', '*', '+', ',', '.', ':', ';', '<', '=', '>', '?', '@', '^', '`', '~':
		return true
	default:
		return false
	}
}

// skipQStringEscape returns the byte length of one escape sequence inside a
// v-flag `\q{...}` ClassString (ClassSetCharacter backslash productions:
// CharacterEscape[+U], ClassSetReservedPunctuator, and `\b`).
func skipQStringEscape(pattern string, i int) (int, bool) {
	if i+1 >= len(pattern) {
		return 0, false
	}
	switch pattern[i+1] {
	case 'u':
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			_, end, ok := parseUnicodeBracedEscape(pattern, i)
			if !ok {
				return 0, false
			}
			return end - i, true
		}
		if _, ok := regexFixedUnicodeEscape(pattern, i); ok {
			return 6, true
		}
		return 0, false
	case 'x':
		if i+4 <= len(pattern) {
			if _, ok := parseFixedHex(pattern[i+2 : i+4]); ok {
				return 4, true
			}
		}
		return 0, false
	case 'c':
		if i+2 < len(pattern) && isASCIILetter(pattern[i+2]) {
			return 3, true
		}
		return 0, false
	case '0':
		if i+2 < len(pattern) && isRegexDigit(pattern[i+2]) {
			return 0, false
		}
		return 2, true
	case 'b', 'f', 'n', 'r', 't', 'v',
		// IdentityEscape[+U] (SyntaxCharacter and `/`)
		'^', '$', '\\', '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '|', '/',
		// ClassSetReservedPunctuator (ES2024 v-flag)
		'&', '-', '!', '#', '%', ',', ':', ';', '<', '=', '>', '@', '`', '~':
		return 2, true
	default:
		return 0, false
	}
}

// parseUnicodeBracedEscape parses `\u{HexDigits}` starting at pattern[start]
// (which must be `\u{`), validating at least one hex digit and a Unicode code
// point <= utf8.MaxRune (0x10FFFF). Returns the decoded code point, the byte
// index just past `}`, and ok.
func parseUnicodeBracedEscape(pattern string, start int) (uint32, int, bool) {
	if start+3 >= len(pattern) || pattern[start] != '\\' || pattern[start+1] != 'u' || pattern[start+2] != '{' {
		return 0, 0, false
	}
	var value uint32
	digits := 0
	i := start + 3
	for i < len(pattern) && pattern[i] != '}' {
		digit, valid := regexHexValue(pattern[i])
		if !valid || value > (utf8.MaxRune-digit)/16 {
			return 0, 0, false
		}
		value = value*16 + digit
		digits++
		i++
	}
	if digits == 0 || i >= len(pattern) || pattern[i] != '}' {
		return 0, 0, false
	}
	return value, i + 1, true
}

func parseFixedHex(s string) (uint32, bool) {
	var val uint32
	for i := range len(s) {
		digit, ok := regexHexValue(s[i])
		if !ok {
			return 0, false
		}
		val = val<<4 | digit
	}
	return val, len(s) > 0
}
