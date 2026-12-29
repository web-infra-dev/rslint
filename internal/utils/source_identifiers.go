package utils

import (
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

var asciiIdentPartTable = func() [256]bool {
	var t [256]bool
	for c := 'a'; c <= 'z'; c++ {
		t[c] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	t['_'] = true
	t['$'] = true
	return t
}()

func hasParseDiagnostics(sourceFile *ast.SourceFile) bool {
	return len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDocDiagnostics()) != 0
}

// SourceFileMayHaveIdentifier is a sound, strictly zero-allocation pre-filter
// for sourceFile.HasIdentifier(name).
//
// If it returns false, sourceFile.HasIdentifier(name) is guaranteed to be
// false (zero false negatives). Unlike sourceFile.HasIdentifier, it never
// walks the AST or builds a per-file identifier set: on parse diagnostics,
// matching escapes, numeric/CRLF normalization, or JS JSDoc signature tags, it
// conservatively returns true so the caller runs its own lightweight listeners.
func SourceFileMayHaveIdentifier(sourceFile *ast.SourceFile, name string) bool {
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if hasParseDiagnostics(sourceFile) {
		return true
	}
	text := sourceFile.Text()
	if hasValidVerbatimOccurrence(text, name) {
		return true
	}
	return mayHaveNonVerbatimSingle(sourceFile, text, name)
}

// SourceFileMayHaveAnyIdentifier is a sound, strictly zero-allocation
// pre-filter for checking whether sourceFile.HasIdentifier(name) could be true
// for any name in names.
//
// It returns false when names is empty, and conservatively returns true when
// sourceFile is nil or not a parsed SourceFile (for non-empty names). It never
// triggers sourceFile.HasIdentifier's AST walk or identifier-set allocation.
func SourceFileMayHaveAnyIdentifier(sourceFile *ast.SourceFile, names ...string) bool {
	if len(names) == 0 {
		return false
	}
	if len(names) == 1 {
		return SourceFileMayHaveIdentifier(sourceFile, names[0])
	}
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if hasParseDiagnostics(sourceFile) {
		return true
	}
	text := sourceFile.Text()
	for _, name := range names {
		if hasValidVerbatimOccurrence(text, name) {
			return true
		}
	}

	var asciiMask [2]uint64
	var lastCharMask [2]uint64
	hasNonASCII := false
	hasCR := false
	crChecked := false
	hasJSDocSig := false
	jsdocChecked := false
	for _, name := range names {
		if couldBeNormalizedNumericLiteral(text, name) {
			return true
		}
		if strings.IndexByte(name, '\n') >= 0 {
			if !crChecked {
				hasCR = strings.IndexByte(text, '\r') >= 0
				crChecked = true
			}
			if hasCR {
				return true
			}
		}
		if strings.IndexByte(name, '_') >= 0 {
			if !jsdocChecked {
				hasJSDocSig = hasJSDocSignatureTag(sourceFile, text)
				jsdocChecked = true
			}
			if hasJSDocSig {
				return true
			}
		}
		addNameToMasks(name, &asciiMask, &lastCharMask, &hasNonASCII)
	}

	if strings.IndexByte(text, '\\') < 0 {
		return false
	}
	return mayContainEscaped(text, "", names, asciiMask, lastCharMask, hasNonASCII)
}

// SourceFileMayHaveMatchingIdentifier reports whether any name in names could
// appear as an identifier in sourceFile AND satisfies match(name).
//
// Each name is scanned against sourceFile.Text() at most once on the verbatim
// fast path, and match is invoked lazily only for names that may actually
// appear in sourceFile (so callers such as lazy ctx.Globals checks never wake
// inline directive parsing on non-matching files and never repeat text scans).
func SourceFileMayHaveMatchingIdentifier(sourceFile *ast.SourceFile, names []string, match func(string) bool) bool {
	if len(names) == 0 || match == nil {
		return false
	}
	if len(names) == 1 {
		return SourceFileMayHaveIdentifier(sourceFile, names[0]) && match(names[0])
	}
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile || hasParseDiagnostics(sourceFile) {
		for _, name := range names {
			if match(name) {
				return true
			}
		}
		return false
	}

	text := sourceFile.Text()
	var rejectedMask uint64
	var rejectedExtra []bool
	markRejected := func(i int) {
		if i < 64 {
			rejectedMask |= 1 << uint(i)
			return
		}
		if rejectedExtra == nil {
			rejectedExtra = make([]bool, len(names)-64)
		}
		rejectedExtra[i-64] = true
	}
	isRejected := func(i int) bool {
		if i < 64 {
			return rejectedMask&(1<<uint(i)) != 0
		}
		return rejectedExtra != nil && rejectedExtra[i-64]
	}

	for i, name := range names {
		if hasValidVerbatimOccurrence(text, name) {
			if match(name) {
				return true
			}
			markRejected(i)
		}
	}

	var asciiMask [2]uint64
	var lastCharMask [2]uint64
	hasNonASCII := false
	hasCR := false
	crChecked := false
	hasJSDocSig := false
	jsdocChecked := false
	remaining := 0
	for i, name := range names {
		if isRejected(i) {
			continue
		}
		if couldBeNormalizedNumericLiteral(text, name) {
			if match(name) {
				return true
			}
			markRejected(i)
			continue
		}
		if strings.IndexByte(name, '\n') >= 0 {
			if !crChecked {
				hasCR = strings.IndexByte(text, '\r') >= 0
				crChecked = true
			}
			if hasCR {
				if match(name) {
					return true
				}
				markRejected(i)
				continue
			}
		}
		if strings.IndexByte(name, '_') >= 0 {
			if !jsdocChecked {
				hasJSDocSig = hasJSDocSignatureTag(sourceFile, text)
				jsdocChecked = true
			}
			if hasJSDocSig {
				if match(name) {
					return true
				}
				markRejected(i)
				continue
			}
		}
		addNameToMasks(name, &asciiMask, &lastCharMask, &hasNonASCII)
		remaining++
	}

	if remaining == 0 || strings.IndexByte(text, '\\') < 0 {
		return false
	}
	if !mayContainEscaped(text, "", names, asciiMask, lastCharMask, hasNonASCII) {
		return false
	}
	for i, name := range names {
		if isRejected(i) {
			continue
		}
		var singleASCII [2]uint64
		var singleLast [2]uint64
		singleNonASCII := false
		addNameToMasks(name, &singleASCII, &singleLast, &singleNonASCII)
		if mayContainEscaped(text, name, nil, singleASCII, singleLast, singleNonASCII) && match(name) {
			return true
		}
	}
	return false
}

// SourceTextMayContainEscapedIdentifier reports whether text (assumed to come
// from a diagnostic-free JS/TS source file) contains any backslash escape
// sequence or line continuation capable of producing any name in names inside
// an identifier, private identifier, string literal, or no-substitution
// template literal.
func SourceTextMayContainEscapedIdentifier(text string, names ...string) bool {
	if len(names) == 0 || strings.IndexByte(text, '\\') < 0 {
		return false
	}
	var asciiMask [2]uint64
	var lastCharMask [2]uint64
	hasNonASCII := false
	for _, name := range names {
		addNameToMasks(name, &asciiMask, &lastCharMask, &hasNonASCII)
	}
	if len(names) == 1 {
		return mayContainEscaped(text, names[0], nil, asciiMask, lastCharMask, hasNonASCII)
	}
	return mayContainEscaped(text, "", names, asciiMask, lastCharMask, hasNonASCII)
}

func addNameToMasks(name string, asciiMask *[2]uint64, lastCharMask *[2]uint64, hasNonASCII *bool) {
	if len(name) == 0 {
		return
	}
	for i := range len(name) {
		b := name[i]
		if b < utf8.RuneSelf {
			asciiMask[b>>6] |= 1 << (b & 63)
		} else {
			*hasNonASCII = true
		}
	}
	if last := name[len(name)-1]; last < utf8.RuneSelf {
		lastCharMask[last>>6] |= 1 << (last & 63)
	}
}

// hasValidVerbatimOccurrence reports whether name occurs verbatim in text at
// boundaries compatible with any AST node collected by SourceFile.HasIdentifier
// on a diagnostic-free file (Identifier, PrivateIdentifier, StringLiteral,
// NumericLiteral, BigIntLiteral, NoSubstitutionTemplateLiteral).
func hasValidVerbatimOccurrence(text string, name string) bool {
	if name == "" {
		return true
	}
	checkLeft := asciiIdentPartTable[name[0]]
	checkRight := asciiIdentPartTable[name[len(name)-1]]
	offset := 0
	for {
		rel := strings.Index(text[offset:], name)
		if rel < 0 {
			return false
		}
		idx := offset + rel
		end := idx + len(name)
		if (!checkRight || end == len(text) || !asciiIdentPartTable[text[end]]) &&
			(!checkLeft || idx == 0 || !asciiIdentPartTable[text[idx-1]]) {
			return true
		}
		offset = idx + 1
	}
}

// couldBeNormalizedNumericLiteral reports whether name could be the normalized
// text of a valid NumericLiteral or BigIntLiteral in text. Every valid numeric
// or bigint literal normalizes either to a string starting with an ASCII digit
// or to "Infinity" when a numeric literal overflows IEEE-754 float64.
func couldBeNormalizedNumericLiteral(text string, name string) bool {
	if len(name) == 0 {
		return false
	}
	if name[0] >= '0' && name[0] <= '9' {
		return true
	}
	return name == "Infinity" && mayOverflowFloat64(text)
}

// mayOverflowFloat64 reports whether text contains a numeric literal shape that
// can overflow IEEE-754 float64 to "Infinity": scientific notation (`[0-9.]`
// followed by `e`/`E`), or at least 256 digits in a decimal/binary/octal/hex
// literal (256 hex digits = 16^256 = 2^1024, the shortest non-scientific form).
func mayOverflowFloat64(text string) bool {
	digits := 0
	for i := range len(text) {
		c := text[i]
		if c >= '0' && c <= '9' {
			digits++
			if digits >= 256 {
				return true
			}
			continue
		}
		if c == '_' && digits > 0 {
			continue
		}
		if (c == 'e' || c == 'E') && i > 0 {
			prev := text[i-1]
			if (prev >= '0' && prev <= '9') || prev == '.' {
				return true
			}
		}
		if (c == 'x' || c == 'X') && i > 0 && text[i-1] == '0' {
			hexDigits := 0
			for j := i + 1; j < len(text); j++ {
				h := text[j]
				if (h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F') {
					hexDigits++
					if hexDigits >= 256 {
						return true
					}
				} else if h != '_' {
					break
				}
			}
		}
		digits = 0
	}
	return false
}

// hasJSDocSignatureTag reports whether a JS source file may trigger
// TypeScript's JSDoc signature reparser, which replaces invalid @param
// identifier characters with '_' in @callback / @overload tags (including
// tags written with mid-tag Unicode escapes).
func hasJSDocSignatureTag(sourceFile *ast.SourceFile, text string) bool {
	if !sourceFile.IsJS() || !strings.Contains(text, "/**") {
		return false
	}
	return strings.Contains(text, "@callback") ||
		strings.Contains(text, "@overload") ||
		strings.Contains(text, `\u`)
}

func mayHaveNonVerbatimSingle(sourceFile *ast.SourceFile, text string, name string) bool {
	if couldBeNormalizedNumericLiteral(text, name) {
		return true
	}
	if strings.IndexByte(name, '\n') >= 0 && strings.IndexByte(text, '\r') >= 0 {
		return true
	}
	if strings.IndexByte(name, '_') >= 0 && hasJSDocSignatureTag(sourceFile, text) {
		return true
	}
	if strings.IndexByte(text, '\\') < 0 {
		return false
	}
	var asciiMask [2]uint64
	var lastCharMask [2]uint64
	hasNonASCII := false
	addNameToMasks(name, &asciiMask, &lastCharMask, &hasNonASCII)
	return mayContainEscaped(text, name, nil, asciiMask, lastCharMask, hasNonASCII)
}

func hasASCIIMask(mask [2]uint64, b byte) bool {
	return mask[b>>6]&(1<<(b&63)) != 0
}

// mayContainEscaped scans backslash runs in diagnostic-free text and reports
// whether any escape sequence or line continuation could produce a character of
// singleName or any element of names.
func mayContainEscaped(
	text string,
	singleName string,
	names []string,
	asciiMask [2]uint64,
	lastCharMask [2]uint64,
	hasNonASCII bool,
) bool {
	hasBackslashInName := hasASCIIMask(asciiMask, '\\')
	i := 0
	for {
		rel := strings.IndexByte(text[i:], '\\')
		if rel < 0 {
			return false
		}
		pos := i + rel
		runEnd := pos + 1
		for runEnd < len(text) && text[runEnd] == '\\' {
			runEnd++
		}
		runLen := runEnd - pos

		if runLen%2 == 0 {
			// Inside any string or template literal (which never begins with '\'),
			// an even backslash run pairs completely into literal '\' characters
			// and cannot escape text[runEnd].
			if hasBackslashInName {
				return true
			}
			i = runEnd
			continue
		}

		// Odd run: (runLen-1)/2 literal '\\' pairs followed by an active escape
		// starting at runEnd-1.
		if runLen >= 3 && hasBackslashInName {
			return true
		}
		if runEnd >= len(text) {
			return false
		}
		ch := text[runEnd]
		switch ch {
		case '\n', '\r':
			// LineContinuation decodes to "" and can stitch any two halves of name.
			return true
		case 'b':
			if hasASCIIMask(asciiMask, '\b') {
				return true
			}
		case 't':
			if hasASCIIMask(asciiMask, '\t') {
				return true
			}
		case 'n':
			if hasASCIIMask(asciiMask, '\n') {
				return true
			}
		case 'v':
			if hasASCIIMask(asciiMask, '\v') {
				return true
			}
		case 'f':
			if hasASCIIMask(asciiMask, '\f') {
				return true
			}
		case 'r':
			if hasASCIIMask(asciiMask, '\r') {
				return true
			}
		case '\'':
			if hasASCIIMask(asciiMask, '\'') {
				return true
			}
		case '"':
			if hasASCIIMask(asciiMask, '"') {
				return true
			}
		case 'u':
			if r, nextPos, ok := decodeUnicodeEscape(text, runEnd+1); ok &&
				escapedRuneMayMatch(text, nextPos, r, true, singleName, names, asciiMask, lastCharMask, hasNonASCII) {
				return true
			}
		case 'x':
			if r, nextPos, ok := decodeHexEscape(text, runEnd+1); ok &&
				escapedRuneMayMatch(text, nextPos, r, false, singleName, names, asciiMask, lastCharMask, hasNonASCII) {
				return true
			}
		case '0', '1', '2', '3', '4', '5', '6', '7':
			r, nextPos := decodeOctalEscape(text, runEnd)
			if escapedRuneMayMatch(text, nextPos, r, false, singleName, names, asciiMask, lastCharMask, hasNonASCII) {
				return true
			}
		default:
			if ch >= utf8.RuneSelf {
				r, size := utf8.DecodeRuneInString(text[runEnd:])
				if r == '\u2028' || r == '\u2029' {
					// LineContinuation (`\<LS>` / `\<PS>`) decodes to "".
					return true
				}
				if hasNonASCII && runeInNames(r, singleName, names) {
					return true
				}
				i = runEnd + size
				continue
			}
			// ASCII identity escape (`\<ch>` -> `ch`).
			if hasASCIIMask(asciiMask, ch) &&
				escapedASCIIByteMatches(text, runEnd+1, ch, false, singleName, names, asciiMask, lastCharMask, hasNonASCII) {
				return true
			}
		}
		i = runEnd + 1
	}
}

func escapedRuneMayMatch(
	text string,
	nextPos int,
	r rune,
	allowIdentEnd bool,
	singleName string,
	names []string,
	asciiMask [2]uint64,
	lastCharMask [2]uint64,
	hasNonASCII bool,
) bool {
	if r < utf8.RuneSelf {
		b := byte(r)
		if !hasASCIIMask(asciiMask, b) {
			return false
		}
		return escapedASCIIByteMatches(text, nextPos, b, allowIdentEnd, singleName, names, asciiMask, lastCharMask, hasNonASCII)
	}
	if !hasNonASCII {
		return false
	}
	// Surrogates may combine into a supplementary code point or encode as a lone surrogate.
	if r >= 0xD800 && r <= 0xDFFF {
		return true
	}
	return runeInNames(r, singleName, names)
}

func runeInNames(r rune, singleName string, names []string) bool {
	if singleName != "" {
		return strings.ContainsRune(singleName, r)
	}
	for _, name := range names {
		if strings.ContainsRune(name, r) {
			return true
		}
	}
	return false
}

// escapedASCIIByteMatches reports whether an escape decoding to ASCII byte ch
// and ending immediately before text[nextPos] has a right neighbor compatible
// with producing singleName or any element of names in a diagnostic-free file.
//
// When allowIdentEnd is true (Unicode escapes `\uXXXX` / `\u{...}`), a match on
// the final byte of name may end an identifier as well as a string/template
// literal. Otherwise (`\xDD`, octal, identity escapes) only string/template
// closing delimiters or trailing line continuations can end name.
func escapedASCIIByteMatches(
	text string,
	nextPos int,
	ch byte,
	allowIdentEnd bool,
	singleName string,
	names []string,
	asciiMask [2]uint64,
	lastCharMask [2]uint64,
	hasNonASCII bool,
) bool {
	if nextPos >= len(text) {
		return allowIdentEnd && hasASCIIMask(lastCharMask, ch)
	}
	next := text[nextPos]
	canContinue := (next < utf8.RuneSelf && hasASCIIMask(asciiMask, next)) ||
		(next >= utf8.RuneSelf && hasNonASCII) ||
		next == '\\' ||
		(next == '\r' && hasASCIIMask(asciiMask, '\n'))
	canEnd := hasASCIIMask(lastCharMask, ch) && (allowIdentEnd ||
		next == '\'' || next == '"' || next == '`' || next == '\\')
	if !canContinue && !canEnd {
		return false
	}
	if singleName != "" {
		return escapedASCIIByteMatchesName(text, nextPos, ch, allowIdentEnd, singleName)
	}
	for _, name := range names {
		if escapedASCIIByteMatchesName(text, nextPos, ch, allowIdentEnd, name) {
			return true
		}
	}
	return false
}

func escapedASCIIByteMatchesName(
	text string,
	nextPos int,
	ch byte,
	allowIdentEnd bool,
	name string,
) bool {
	for j := range len(name) {
		if name[j] != ch {
			continue
		}
		if j+1 < len(name) {
			if nextPos >= len(text) {
				continue
			}
			next := text[nextPos]
			if next == name[j+1] || next == '\\' || (name[j+1] == '\n' && next == '\r') {
				return true
			}
			continue
		}
		// ch is the last byte of name.
		if allowIdentEnd {
			if nextPos >= len(text) || !asciiIdentPartTable[name[len(name)-1]] || !asciiIdentPartTable[text[nextPos]] {
				return true
			}
			continue
		}
		if nextPos < len(text) {
			switch text[nextPos] {
			case '\'', '"', '`', '\\':
				return true
			}
		}
	}
	return false
}

func hexDigitValue(b byte) (rune, bool) {
	switch {
	case b >= '0' && b <= '9':
		return rune(b - '0'), true
	case b >= 'a' && b <= 'f':
		return rune(b-'a') + 10, true
	case b >= 'A' && b <= 'F':
		return rune(b-'A') + 10, true
	default:
		return 0, false
	}
}

func decodeHexEscape(text string, pos int) (rune, int, bool) {
	if pos+2 > len(text) {
		return 0, 0, false
	}
	h1, ok1 := hexDigitValue(text[pos])
	h2, ok2 := hexDigitValue(text[pos+1])
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return (h1 << 4) | h2, pos + 2, true
}

func decodeUnicodeEscape(text string, pos int) (rune, int, bool) {
	if pos >= len(text) {
		return 0, 0, false
	}
	if text[pos] == '{' {
		pos++
		var val rune
		digits := 0
		for pos < len(text) {
			d, ok := hexDigitValue(text[pos])
			if !ok {
				break
			}
			digits++
			if val <= 0x10FFFF {
				val = (val << 4) | d
			}
			pos++
		}
		if digits == 0 || pos >= len(text) || text[pos] != '}' || val > 0x10FFFF {
			return 0, 0, false
		}
		return val, pos + 1, true
	}
	if pos+4 > len(text) {
		return 0, 0, false
	}
	h1, ok1 := hexDigitValue(text[pos])
	h2, ok2 := hexDigitValue(text[pos+1])
	h3, ok3 := hexDigitValue(text[pos+2])
	h4, ok4 := hexDigitValue(text[pos+3])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return 0, 0, false
	}
	return (h1 << 12) | (h2 << 8) | (h3 << 4) | h4, pos + 4, true
}

func decodeOctalEscape(text string, pos int) (rune, int) {
	ch := text[pos]
	val := rune(ch - '0')
	pos++
	if ch <= '3' && pos < len(text) && text[pos] >= '0' && text[pos] <= '7' {
		val = val*8 + rune(text[pos]-'0')
		pos++
	}
	if pos < len(text) && text[pos] >= '0' && text[pos] <= '7' {
		val = val*8 + rune(text[pos]-'0')
		pos++
	}
	return val, pos
}
