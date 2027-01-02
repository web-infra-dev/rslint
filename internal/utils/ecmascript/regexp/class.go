package regexp

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// classAtomKind says what one member of a character class is. Keeping the four
// apart is what lets a range be read as a range only where one was written: in
// `[\d-A]` the `-` separates no two characters, so JavaScript reads three
// members rather than a range, and the `A` goes on being a character that a
// case-insensitive class has to widen.
type classAtomKind uint8

const (
	// classRune is one character.
	classRune classAtomKind = iota
	// classRange is every character between two, inclusive.
	classRange
	// classSet is a set escape, which is written out as it stands and can
	// bound no range.
	classSet
	// classDash is a `-` that separates nothing and so stands for itself.
	classDash
)

type classAtom struct {
	kind   classAtomKind
	lo, hi rune
	text   string
}

// covers reports whether the atom already names r, which is what decides
// whether widening the class has anything to add for it.
func (a classAtom) covers(r rune) bool {
	switch a.kind {
	case classRune, classDash:
		return r == a.lo
	case classRange:
		return r >= a.lo && r <= a.hi
	}
	return false
}

func (a classAtom) write() string {
	switch a.kind {
	case classSet:
		return a.text
	case classRange:
		return literalRune(a.lo) + "-" + literalRune(a.hi)
	default:
		return literalRune(a.lo)
	}
}

// wordClassAtoms spells `\w` as class members, in ascending order. ECMAScript
// builds the set out of ASCII whatever the flags say, and under `u` and `i`
// together it gains the two characters that fold into it: U+017F LATIN SMALL
// LETTER LONG S onto `s`, U+212A KELVIN SIGN onto `k`.
func wordClassAtoms(options rewriteOptions) []classAtom {
	atoms := []classAtom{
		{kind: classRange, lo: '0', hi: '9'},
		{kind: classRange, lo: 'A', hi: 'Z'},
		{kind: classRune, lo: '_'},
		{kind: classRange, lo: 'a', hi: 'z'},
	}
	if options.ignoreCase && options.unicode {
		atoms = append(atoms,
			classAtom{kind: classRune, lo: 0x017F},
			classAtom{kind: classRune, lo: 0x212A},
		)
	}
	return atoms
}

// nonWordClassAtoms spells `\W` as class members. Out in a pattern a negated
// class says it in one word, but inside a class there is nothing to negate
// against, so the complement is written as the ranges between the word
// characters.
func nonWordClassAtoms(options rewriteOptions) []classAtom {
	span := func(lo, hi rune) classAtom {
		if lo == hi {
			return classAtom{kind: classRune, lo: lo}
		}
		return classAtom{kind: classRange, lo: lo, hi: hi}
	}

	atoms := []classAtom{}
	next := rune(0)
	for _, word := range wordClassAtoms(options) {
		hi := word.lo
		if word.kind == classRange {
			hi = word.hi
		}
		if next < word.lo {
			atoms = append(atoms, span(next, word.lo-1))
		}
		next = hi + 1
	}
	return append(atoms, span(next, unicode.MaxRune))
}

// readClass reads a character class off the front of source, which opens at
// `[`, returning its body, whether it is negated and how many bytes it spans.
func readClass(source string) (body string, negated bool, width int, err error) {
	i := len("[")
	if i < len(source) && source[i] == '^' {
		negated = true
		i++
	}
	start := i
	for i < len(source) {
		switch source[i] {
		case '\\':
			_, size := ecmascript.DecodeStringRune(source[i+1:])
			i += 1 + size
		case ']':
			return source[start:i], negated, i + 1, nil
		default:
			_, size := ecmascript.DecodeStringRune(source[i:])
			i += size
		}
	}
	return "", false, 0, fmt.Errorf("%w: [ that no ] closes", ErrUnsupportedSyntax)
}

// classAtoms reads a class body into the members it names. The second result is
// false where the class holds a property escape under `i`, which names a set
// out of Unicode's tables that a widened class has no way to name back.
func classAtoms(body string, options rewriteOptions, ctx escapeContext) ([]classAtom, bool, error) {
	ctx.inClass = true
	atoms := []classAtom{}
	exact := true

	appendRuneAtom := func(r rune) {
		if options.validateOnly && !ctx.unicode && r > 0xFFFF {
			// In non-unicode ECMAScript mode, supplementary characters inside
			// a character class are two UTF-16 code-unit atoms (so `[😀-\uFFFF]`
			// is `[0xD83D, 0xDE00-\uFFFF]` and `[😀-😁]` is out of order).
			hi, lo := utf16.EncodeRune(r)
			atoms = append(atoms, classAtom{kind: classRune, lo: hi}, classAtom{kind: classRune, lo: lo})
			return
		}
		atoms = append(atoms, classAtom{kind: classRune, lo: r})
	}

	for i := 0; i < len(body); {
		r, size := ecmascript.DecodeStringRune(body[i:])
		if r != '\\' {
			if r == '-' {
				atoms = append(atoms, classAtom{kind: classDash, lo: '-'})
			} else {
				appendRuneAtom(r)
			}
			i += size
			continue
		}

		escape, err := decodeEscape(body, i+size, ctx)
		if err != nil {
			return nil, false, err
		}
		end := i + size + escape.width
		switch escape.kind {
		case escapeSet:
			// regexp2 reads `\d` and `\s` the way ECMAScript does, and `\w`
			// only until `u` and `i` together widen the set past ASCII.
			switch {
			case escape.set == setWord && options.ignoreCase && options.unicode:
				atoms = append(atoms, wordClassAtoms(options)...)
			case escape.set == setNonWord && options.ignoreCase && options.unicode:
				atoms = append(atoms, nonWordClassAtoms(options)...)
			default:
				if escape.set == setProperty && options.ignoreCase {
					exact = false
				}
				atoms = append(atoms, classAtom{kind: classSet, text: body[i:end]})
			}
		default:
			appendRuneAtom(escape.r)
		}
		i = end
	}

	joined, err := joinRanges(atoms, options)
	if err != nil {
		return nil, false, err
	}
	return joined, exact, nil
}

// joinRanges reads the `x-y` ranges out of a class's members. A `-` with a set
// on either side of it separates nothing, which Annex B reads as three members
// and `u` rejects outright.
func joinRanges(atoms []classAtom, options rewriteOptions) ([]classAtom, error) {
	joined := make([]classAtom, 0, len(atoms))
	for i := 0; i < len(atoms); i++ {
		if i+2 < len(atoms) && atoms[i+1].kind == classDash {
			lo, hi := atoms[i], atoms[i+2]
			// A `-` on either side of the separator is itself a character, so
			// `[}--]` is the range from `}` down to `-`, which runs backwards.
			if isClassCharacter(lo) && isClassCharacter(hi) {
				if lo.lo > hi.lo {
					return nil, fmt.Errorf("%w: a character range running backwards", ErrUnsupportedSyntax)
				}
				joined = append(joined, classAtom{kind: classRange, lo: lo.lo, hi: hi.lo})
				i += 2
				continue
			}
			if options.unicode {
				return nil, fmt.Errorf("%w: a set at the end of a character range", ErrUnsupportedSyntax)
			}
			// Annex B `ClassAtom - ClassAtom` with a set on either side consumes
			// all three atoms as literal members before continuing `ClassRanges`,
			// so `[\d-z-a]` reads `\d`, `-`, `z`, `-`, `a` (never `z-a`).
			joined = append(joined, lo, atoms[i+1], hi)
			i += 2
			continue
		}
		joined = append(joined, atoms[i])
	}
	return joined, nil
}

func isClassCharacter(atom classAtom) bool {
	return atom.kind == classRune || atom.kind == classDash
}

// writeClass writes the members out as a class regexp2 reads the same way,
// widening it first where the flags ask for it.
func writeClass(atoms []classAtom, negated bool, options rewriteOptions) string {
	if len(atoms) == 0 {
		// `[]` never matches and `[^]` matches anything: syntax only JavaScript
		// reads, and regexp2 would take the brackets literally.
		if negated {
			return anyCharacter
		}
		return neverMatches
	}

	var body strings.Builder
	for _, atom := range atoms {
		body.WriteString(atom.write())
	}
	if options.ignoreCase {
		body.WriteString(caseExtras(atoms, options.unicode))
	}
	if negated {
		return "[^" + body.String() + "]"
	}
	return "[" + body.String() + "]"
}

// caseExtras is what a class has to gain to cover every character a `/i`
// comparison accepts for one it already covers.
//
// What the class already names is left alone and the rest is appended, so a
// negated class goes on negating whatever the widened class covers. That is how
// JavaScript reads one too: `[^a]` asks whether any member compares equal to
// the character at hand, and answers no to `A`.
func caseExtras(atoms []classAtom, unicodeMode bool) string {
	if len(atoms) == 0 {
		return ""
	}
	asciiOnly := !unicodeMode
	hasRange := false
	hasChar := false
	for _, atom := range atoms {
		switch atom.kind {
		case classRune, classDash:
			hasChar = true
			if atom.lo >= utf8.RuneSelf {
				asciiOnly = false
			}
		case classRange:
			hasChar = true
			hasRange = true
			if atom.hi >= utf8.RuneSelf {
				asciiOnly = false
			}
		}
	}
	if !hasChar {
		return ""
	}
	if asciiOnly {
		return asciiCaseExtras(atoms)
	}

	table := caseTableFor(unicodeMode)
	if !hasRange && len(atoms) == 1 {
		idx, ok := table.byMember[atoms[0].lo]
		if !ok {
			return ""
		}
		var extras strings.Builder
		for _, member := range table.groups[idx] {
			if member != atoms[0].lo {
				extras.WriteString(literalRune(member))
			}
		}
		return extras.String()
	}

	covers := func(r rune) bool {
		for _, atom := range atoms {
			if atom.covers(r) {
				return true
			}
		}
		return false
	}

	var seenBuf [32]uint64
	seen := seenBuf[:]
	if words := (len(table.groups) + 63) / 64; words > len(seen) {
		seen = make([]uint64, words)
	}
	var extras strings.Builder
	emitGroup := func(groupIdx uint32) {
		word, bit := groupIdx>>6, uint64(1)<<(groupIdx&63)
		if seen[word]&bit != 0 {
			return
		}
		seen[word] |= bit
		for _, member := range table.groups[groupIdx] {
			if !covers(member) {
				extras.WriteString(literalRune(member))
			}
		}
	}

	for _, atom := range atoms {
		switch atom.kind {
		case classRune, classDash:
			if groupIdx, ok := table.byMember[atom.lo]; ok {
				emitGroup(groupIdx)
			}
		case classRange:
			entries := table.sortedMembers
			idx, _ := slices.BinarySearchFunc(entries, atom.lo, func(entry caseMemberEntry, target rune) int {
				return cmp.Compare(entry.r, target)
			})
			for ; idx < len(entries) && entries[idx].r <= atom.hi; idx++ {
				emitGroup(entries[idx].groupIdx)
			}
		}
	}
	return extras.String()
}

// asciiCaseExtras handles pure-ASCII character classes under non-Unicode `/i`,
// where ECMAScript canonicalization pairs only 'A'..'Z' with 'a'..'z' and never
// crosses into or out of ASCII.
func asciiCaseExtras(atoms []classAtom) string {
	var upperMask, lowerMask uint32
	for _, atom := range atoms {
		switch atom.kind {
		case classRune, classDash:
			r := atom.lo
			if r >= 'A' && r <= 'Z' {
				upperMask |= 1 << (r - 'A')
			} else if r >= 'a' && r <= 'z' {
				lowerMask |= 1 << (r - 'a')
			}
		case classRange:
			if atom.lo <= 'Z' && atom.hi >= 'A' {
				lo := max(atom.lo, 'A') - 'A'
				hi := min(atom.hi, 'Z') - 'A'
				upperMask |= ((uint32(1) << (hi - lo + 1)) - 1) << lo
			}
			if atom.lo <= 'z' && atom.hi >= 'a' {
				lo := max(atom.lo, 'a') - 'a'
				hi := min(atom.hi, 'z') - 'a'
				lowerMask |= ((uint32(1) << (hi - lo + 1)) - 1) << lo
			}
		}
	}
	missingUpper := lowerMask &^ upperMask
	missingLower := upperMask &^ lowerMask
	if missingUpper == 0 && missingLower == 0 {
		return ""
	}
	var buf [52]byte
	n := 0
	for missingUpper != 0 {
		bit := bits.TrailingZeros32(missingUpper)
		buf[n] = byte('A' + bit)
		n++
		missingUpper &= missingUpper - 1
	}
	for missingLower != 0 {
		bit := bits.TrailingZeros32(missingLower)
		buf[n] = byte('a' + bit)
		n++
		missingLower &= missingLower - 1
	}
	return string(buf[:n])
}
