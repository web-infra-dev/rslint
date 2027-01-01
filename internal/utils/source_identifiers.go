package utils

// cspell:ignore noinline

import (
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// sourceIndexPromoteThreshold is the per-file direct lexical probe count past
// which context-aware pre-filters promote from zero-allocation SIMD text scans
// to a shared per-file SourceTextIndex. On typical 10 KB files, one
// SourceTextIndex.scan pass costs roughly the same as ~8-12 strings.Index
// misses, so single-rule runs (1-8 probes) stay zero-allocation while
// multi-rule runs and large candidate-list queries build the index once and
// serve all remaining probes in O(1).
const sourceIndexPromoteThreshold = 8

// Bit layout inside rule.FilePreFilterSlot.State (owned exclusively by this
// package so package rule stays decoupled from lexical pre-filter internals):
//   - bits 0..15: direct lexical probe counter (saturating uint16)
//   - bits 16..17: memoized JSX pre-filter state (0=unset, 1=false, 2=true)
const (
	preFilterProbeMask uint32 = 0xFFFF
	preFilterJSXShift         = 16
	preFilterJSXMask   uint32 = 0x3 << preFilterJSXShift
	preFilterJSXFalse  uint32 = 1 << preFilterJSXShift
	preFilterJSXTrue   uint32 = 2 << preFilterJSXShift
)

func bumpPreFilterProbes(slot *rule.FilePreFilterSlot, delta int) uint16 {
	if slot == nil {
		return 0
	}
	probes := uint16(slot.State & preFilterProbeMask)
	if delta <= 0 {
		return probes
	}
	const maxProbes = ^uint16(0)
	if delta >= int(maxProbes-probes) {
		probes = maxProbes
	} else {
		probes += uint16(delta)
	}
	slot.State = (slot.State &^ preFilterProbeMask) | uint32(probes)
	return probes
}

func peekPreFilterJSX(slot *rule.FilePreFilterSlot) (mayHave bool, ok bool) {
	if slot == nil {
		return false, false
	}
	switch slot.State & preFilterJSXMask {
	case preFilterJSXFalse:
		return false, true
	case preFilterJSXTrue:
		return true, true
	default:
		return false, false
	}
}

func setPreFilterJSX(slot *rule.FilePreFilterSlot, mayHave bool) {
	if slot == nil {
		return
	}
	flag := preFilterJSXFalse
	if mayHave {
		flag = preFilterJSXTrue
	}
	slot.State = (slot.State &^ preFilterJSXMask) | flag
}

// SourceFileMayHaveIdentifierInContext is the adaptive file-cached equivalent
// of [SourceFileMayHaveIdentifier]. It uses a zero-allocation direct text scan
// for low-probe single-rule runs and promotes to [SourceTextIndexFor] once a file
// exceeds the probe threshold (or immediately when an index is already cached).
func SourceFileMayHaveIdentifierInContext(ctx rule.RuleContext, name string) bool {
	if slot := ctx.FileCache().PreFilterSlot(); slot != nil {
		if idx, ok := slot.Value.(*SourceTextIndex); ok && idx != nil {
			return idx.MayHaveIdentifier(name)
		}
		if bumpPreFilterProbes(slot, 1) > sourceIndexPromoteThreshold {
			return SourceTextIndexFor(ctx).MayHaveIdentifier(name)
		}
	}
	return SourceFileMayHaveIdentifier(ctx.SourceFile, name)
}

// SourceFileMayHaveAnyIdentifierInContext is the adaptive file-cached
// equivalent of [SourceFileMayHaveAnyIdentifier]. On a cold FileCache,
// candidates consume the direct probe budget one at a time so an early
// verbatim match returns immediately without building a SourceTextIndex,
// while misses past the threshold promote once and serve the remainder from
// the shared per-file index.
func SourceFileMayHaveAnyIdentifierInContext(ctx rule.RuleContext, names ...string) bool {
	if len(names) == 0 {
		return false
	}
	if len(names) == 1 {
		return SourceFileMayHaveIdentifierInContext(ctx, names[0])
	}
	sf := ctx.SourceFile
	if sf == nil || sf.AsNode().Kind != ast.KindSourceFile || hasParseDiagnostics(sf) {
		return true
	}
	slot := ctx.FileCache().PreFilterSlot()
	if slot == nil {
		return SourceFileMayHaveAnyIdentifier(sf, names...)
	}
	if idx, ok := slot.Value.(*SourceTextIndex); ok && idx != nil {
		return idx.MayHaveAnyIdentifier(names...)
	}
	text := sf.Text()
	for _, name := range names {
		if bumpPreFilterProbes(slot, 1) > sourceIndexPromoteThreshold {
			return SourceTextIndexFor(ctx).MayHaveAnyIdentifier(names...)
		}
		if hasValidVerbatimOccurrence(text, name) {
			return true
		}
	}
	return mayHaveNonVerbatimAny(sf, text, names)
}

// SourceFileMayHaveMatchingIdentifierInContext is the adaptive file-cached
// equivalent of [SourceFileMayHaveMatchingIdentifier]. On a cold FileCache,
// candidates consume the direct probe budget one at a time so an early
// matching verbatim hit returns immediately without building a
// SourceTextIndex, while misses past the threshold promote once while still
// invoking match lazily at most once per candidate.
func SourceFileMayHaveMatchingIdentifierInContext(ctx rule.RuleContext, names []string, match func(string) bool) bool {
	if len(names) == 0 || match == nil {
		return false
	}
	if len(names) == 1 {
		return SourceFileMayHaveIdentifierInContext(ctx, names[0]) && match(names[0])
	}
	sf := ctx.SourceFile
	if sf == nil || sf.AsNode().Kind != ast.KindSourceFile || hasParseDiagnostics(sf) {
		for _, name := range names {
			if match(name) {
				return true
			}
		}
		return false
	}
	slot := ctx.FileCache().PreFilterSlot()
	if slot == nil {
		return SourceFileMayHaveMatchingIdentifier(sf, names, match)
	}
	if idx, ok := slot.Value.(*SourceTextIndex); ok && idx != nil {
		return idx.MayHaveMatchingIdentifier(names, match)
	}
	text := sf.Text()
	state := escapeMaskState{remaining: len(names)}
	for i, name := range names {
		if bumpPreFilterProbes(slot, 1) > sourceIndexPromoteThreshold {
			idx := SourceTextIndexFor(ctx)
			if state.remaining == len(names) {
				return idx.MayHaveMatchingIdentifier(names, match)
			}
			for j := range i {
				if !state.isRejected(j) && idx.MayHaveIdentifier(names[j]) && match(names[j]) {
					return true
				}
			}
			return idx.MayHaveMatchingIdentifier(names[i:], match)
		}
		if hasValidVerbatimOccurrence(text, name) {
			if match(name) {
				return true
			}
			state.reject(i, len(names))
		}
	}
	if state.remaining == 0 {
		return false
	}
	return mayHaveNonVerbatimMatching(sf, text, names, match, &state)
}

// SourceFileMayHaveJSXInContext reports whether ctx.SourceFile may contain any
// JSX syntax node. Non-JSX language variants return false immediately without
// touching FileCache or building a SourceTextIndex. On JSX-variant files, the
// result is memoized directly on FileCache, reusing an already-built
// SourceTextIndex when present or running zero-allocation SIMD byte checks
// otherwise.
func SourceFileMayHaveJSXInContext(ctx rule.RuleContext) bool {
	sf := ctx.SourceFile
	if sf == nil || sf.LanguageVariant != core.LanguageVariantJSX {
		return false
	}
	slot := ctx.FileCache().PreFilterSlot()
	if slot != nil {
		if mayHave, ok := peekPreFilterJSX(slot); ok {
			return mayHave
		}
		if idx, ok := slot.Value.(*SourceTextIndex); ok && idx != nil {
			mayHave := idx.MayHaveJSX(sf)
			setPreFilterJSX(slot, mayHave)
			return mayHave
		}
	}
	mayHave := sourceFileMayHaveJSXDirect(sf)
	setPreFilterJSX(slot, mayHave)
	return mayHave
}

func sourceFileMayHaveJSXDirect(sf *ast.SourceFile) bool {
	if sf == nil || sf.LanguageVariant != core.LanguageVariantJSX {
		return false
	}
	text := sf.Text()
	if strings.IndexByte(text, '<') < 0 {
		return false
	}
	if sf.AsNode().Kind != ast.KindSourceFile || hasParseDiagnostics(sf) {
		return true
	}
	return strings.IndexByte(text, '>') >= 0 && strings.IndexByte(text, '/') >= 0
}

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
	return mayHaveNonVerbatimAny(sourceFile, text, names)
}

func mayHaveNonVerbatimAny(sourceFile *ast.SourceFile, text string, names []string) bool {
	var state escapeMaskState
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
		addNameToMasks(name, &state.asciiMask, &state.lastCharMask, &state.hasNonASCII)
	}

	if strings.IndexByte(text, '\\') < 0 {
		return false
	}
	return mayContainEscaped(text, "", names, nil, &state)
}

// SourceFileMayHaveMatchingIdentifier reports whether any name in names could
// appear as an identifier in sourceFile AND satisfies match(name).
//
// Each name is scanned against sourceFile.Text() at most once on the verbatim
// fast path, escape fallbacks scan sourceFile.Text() in a single pass, and
// match is invoked lazily at most once per candidate only when that candidate
// may actually appear in sourceFile (so callers such as lazy ctx.Globals checks
// never wake inline directive parsing on non-matching files and never repeat
// text scans).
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
	state := escapeMaskState{remaining: len(names)}

	for i, name := range names {
		if hasValidVerbatimOccurrence(text, name) {
			if match(name) {
				return true
			}
			state.reject(i, len(names))
		}
	}
	if state.remaining == 0 {
		return false
	}
	return mayHaveNonVerbatimMatching(sourceFile, text, names, match, &state)
}

func mayHaveNonVerbatimMatching(
	sourceFile *ast.SourceFile,
	text string,
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) bool {
	hasCR := false
	crChecked := false
	hasJSDocSig := false
	jsdocChecked := false
	for i, name := range names {
		if state.isRejected(i) {
			continue
		}
		if couldBeNormalizedNumericLiteral(text, name) {
			if match(name) {
				return true
			}
			state.reject(i, len(names))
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
				state.reject(i, len(names))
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
				state.reject(i, len(names))
				continue
			}
		}
		addNameToMasks(name, &state.asciiMask, &state.lastCharMask, &state.hasNonASCII)
	}

	if state.remaining == 0 || strings.IndexByte(text, '\\') < 0 {
		return false
	}
	return mayContainEscaped(text, "", names, match, state)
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
	var state escapeMaskState
	for _, name := range names {
		addNameToMasks(name, &state.asciiMask, &state.lastCharMask, &state.hasNonASCII)
	}
	if len(names) == 1 {
		return mayContainEscaped(text, names[0], nil, nil, &state)
	}
	return mayContainEscaped(text, "", names, nil, &state)
}

func addNameToMasks(name string, asciiMask *[2]uint64, lastCharMask *[2]uint64, hasNonASCII *bool) {
	if len(name) == 0 {
		return
	}
	for i := range len(name) {
		b := name[i]
		if b < utf8.RuneSelf {
			setASCIIMask(asciiMask, b)
		} else {
			*hasNonASCII = true
		}
	}
	if last := name[len(name)-1]; last < utf8.RuneSelf {
		setASCIIMask(lastCharMask, last)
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

// Shared JS/TS lexical pre-filter helpers used by both the direct scanner
// (source_identifiers.go) and the single-pass per-file index
// (source_text_index.go) so float64 overflow detection, JSDoc signature tag
// matching, and backslash escape decoding stay in exact parity.
const (
	// 256 hex digits = 16^256 = 2^1024, the shortest non-scientific numeric
	// literal capable of overflowing IEEE-754 float64 to "Infinity".
	floatOverflowMinDigits = 256

	jsdocOpenPrefix     = "/**"
	jsdocCallbackTag    = "@callback"
	jsdocOverloadTag    = "@overload"
	unicodeEscapePrefix = `\u`
)

func isExponentSignOrDigit(b byte) bool {
	return b == '+' || b == '-' || (b >= '0' && b <= '9')
}

// floatOverflowState packs the lexical float64-overflow scanner state into one
// register-sized uint64 so SourceTextIndex.scan and mayOverflowFloat64 share
// one exact implementation without spilling scanner state to the stack:
//   - bit  0:      any ASCII digit seen in text (sticky)
//   - bit  1:      float64 overflow candidate observed (sticky)
//   - bits 2..10:  decimal/binary/octal digit count, saturated at 256 (run state)
//   - bit  11:     currently scanning hex digits after 0x/0X (run state)
//   - bits 12..20: hex digit count, saturated at 256 (run state)
//
// Because sticky flags occupy bits 0..1 and hex state begins at bit 11:
//   - `s < floatStateDecOne` tests that no numeric run is active.
//   - `s < floatStateDecFastLimit` tests `!inHex && decDigits < 255` in one compare.
type floatOverflowState uint64

const (
	floatStateHasDigit     floatOverflowState = 1 << 0
	floatStateOverflow     floatOverflowState = 1 << 1
	floatStateDecShift                        = 2
	floatStateDecOne       floatOverflowState = 1 << floatStateDecShift
	floatStateDecMask      floatOverflowState = 0x1FF << floatStateDecShift
	floatStateDecFastLimit floatOverflowState = (floatOverflowMinDigits - 1) << floatStateDecShift
	floatStateInHex        floatOverflowState = 1 << 11
	floatStateHexShift                        = 12
	floatStateHexMask      floatOverflowState = 0x1FF << floatStateHexShift
	floatStateRunMask                         = floatStateDecMask | floatStateInHex | floatStateHexMask
)

func (s floatOverflowState) hasDigit() bool { return s&floatStateHasDigit != 0 }
func (s floatOverflowState) overflow() bool { return s&floatStateOverflow != 0 }
func (s floatOverflowState) reset() floatOverflowState {
	return s &^ floatStateRunMask
}

func (s floatOverflowState) stepDigit() floatOverflowState {
	if s < floatStateDecFastLimit {
		return (s + floatStateDecOne) | floatStateHasDigit
	}
	return s.stepDigitSlow()
}

//go:noinline
func (s floatOverflowState) stepDigitSlow() floatOverflowState {
	if s&floatStateInHex != 0 {
		hexDigits := int((s & floatStateHexMask) >> floatStateHexShift)
		if hexDigits < floatOverflowMinDigits {
			hexDigits++
			s = (s &^ floatStateHexMask) | (floatOverflowState(hexDigits) << floatStateHexShift)
		}
		if hexDigits >= floatOverflowMinDigits {
			s |= floatStateOverflow
		}
	}
	decDigits := int((s & floatStateDecMask) >> floatStateDecShift)
	if decDigits < floatOverflowMinDigits {
		decDigits++
		s = (s &^ floatStateDecMask) | (floatOverflowState(decDigits) << floatStateDecShift)
	}
	if decDigits >= floatOverflowMinDigits {
		s |= floatStateOverflow
	}
	return s | floatStateHasDigit
}

func (s floatOverflowState) stepNonDigitIdent(text string, i int, prev byte) floatOverflowState {
	if s >= floatStateDecOne || prev == '.' {
		return s.stepNonDigitIdentSlow(text, i)
	}
	return s
}

func (s floatOverflowState) stepNonDigitIdentSlow(text string, i int) floatOverflowState {
	c := text[i]
	var prev, prev2 byte
	if i > 0 {
		prev = text[i-1]
	}
	if i > 1 {
		prev2 = text[i-2]
	}
	if s&floatStateInHex != 0 {
		if isHexDigit(c) {
			hexDigits := int((s & floatStateHexMask) >> floatStateHexShift)
			if hexDigits < floatOverflowMinDigits {
				hexDigits++
				s = (s &^ floatStateHexMask) | (floatOverflowState(hexDigits) << floatStateHexShift)
			}
			if hexDigits >= floatOverflowMinDigits {
				s |= floatStateOverflow
			}
		} else if c != '_' {
			s &^= floatStateInHex | floatStateHexMask
		}
	}
	if c == '_' && s&floatStateDecMask != 0 {
		// Numeric separator inside a decimal/binary/octal digit run.
		return s
	}
	if (c == 'e' || c == 'E') &&
		((prev >= '0' && prev <= '9') || (prev == '.' && prev2 >= '0' && prev2 <= '9')) &&
		i+1 < len(text) && isExponentSignOrDigit(text[i+1]) {
		s |= floatStateOverflow
	}
	if (c == 'x' || c == 'X') && prev == '0' {
		s = (s &^ floatStateHexMask) | floatStateInHex
	}
	return s &^ floatStateDecMask
}

// mayOverflowFloat64 reports whether text contains a numeric literal shape that
// can overflow IEEE-754 float64 to "Infinity".
func mayOverflowFloat64(text string) bool {
	var state floatOverflowState
	var prev byte
	for i := range len(text) {
		c := text[i]
		if asciiIdentPartTable[c] {
			if c >= '0' && c <= '9' {
				state = state.stepDigit()
			} else {
				state = state.stepNonDigitIdent(text, i, prev)
			}
			if state.overflow() {
				return true
			}
		} else {
			state = state.reset()
		}
		prev = c
	}
	return false
}

// hasJSDocSignatureTagPrefix reports whether s starts with one of the JSDoc
// tags that trigger TypeScript's JS JSDoc signature reparser.
func hasJSDocSignatureTagPrefix(s string) bool {
	return strings.HasPrefix(s, jsdocCallbackTag) || strings.HasPrefix(s, jsdocOverloadTag)
}

// hasJSDocSignatureTag reports whether a JS source file may trigger
// TypeScript's JSDoc signature reparser, which replaces invalid @param
// identifier characters with '_' in @callback / @overload tags (including
// tags written with mid-tag Unicode escapes).
func hasJSDocSignatureTag(sourceFile *ast.SourceFile, text string) bool {
	if !sourceFile.IsJS() || !strings.Contains(text, jsdocOpenPrefix) {
		return false
	}
	return strings.Contains(text, jsdocCallbackTag) ||
		strings.Contains(text, jsdocOverloadTag) ||
		strings.Contains(text, unicodeEscapePrefix)
}

const (
	escapeFastIdentity byte = 0
	escapeFastLineCont byte = 0xFE
	escapeFastComplex  byte = 0xFF
)

// escapeFastTable classifies every ASCII starter byte after an odd backslash
// run in a single lookup:
//   - escapeFastIdentity (0): ASCII identity escape (`\<ch>` -> `ch`)
//   - 1..127: simple escape decoded byte (`\b`, `\t`, `\n`, `\v`, `\f`, `\r`, `\'`, `\"`)
//   - escapeFastLineCont (0xFE): line continuation (`\<LF>`, `\<CR>`)
//   - escapeFastComplex (0xFF): multi-byte escape (`\u`, `\x`, octal `\0`..`\7`)
var escapeFastTable = func() [utf8.RuneSelf]byte {
	var t [utf8.RuneSelf]byte
	t['b'] = '\b'
	t['t'] = '\t'
	t['n'] = '\n'
	t['v'] = '\v'
	t['f'] = '\f'
	t['r'] = '\r'
	t['\''] = '\''
	t['"'] = '"'
	t['\n'] = escapeFastLineCont
	t['\r'] = escapeFastLineCont
	t['u'] = escapeFastComplex
	t['x'] = escapeFastComplex
	for c := '0'; c <= '7'; c++ {
		t[c] = escapeFastComplex
	}
	return t
}()

type escapeKind uint8

const (
	escapeNone escapeKind = iota
	escapeLineContinuation
	escapeUnicodeRune
	escapeOtherRune
)

// scanBackslashRun consumes a maximal run of consecutive '\' bytes starting at
// text[start] (assumed to be '\\'). Inside any string or template literal
// (which never starts with '\'), an even run pairs completely into literal '\'
// characters and cannot escape text[runEnd]; an odd run emits (runLen-1)/2
// literal '\' characters followed by one active escape at text[runEnd].
func scanBackslashRun(text string, start int) (runEnd int, hasEscapedBackslash bool, hasActiveEscape bool) {
	runEnd = start + 1
	for runEnd < len(text) && text[runEnd] == '\\' {
		runEnd++
	}
	runLen := runEnd - start
	if runLen%2 == 0 {
		return runEnd, true, false
	}
	return runEnd, runLen >= 3, runEnd < len(text)
}

// decodeComplexEscape decodes multi-byte and non-ASCII JS/TS escapes
// (`\u`, `\x`, octal `\0`..`\7`, and non-ASCII starter bytes `>= 0x80`).
// Common ASCII simple, identity, and CR/LF line-continuation escapes are
// classified directly via escapeFastTable.
func decodeComplexEscape(text string, runEnd int) (kind escapeKind, r rune, nextPos int, advance int) {
	ch := text[runEnd]
	switch ch {
	case 'u':
		if decoded, end, ok := decodeUnicodeEscape(text, runEnd+1); ok {
			return escapeUnicodeRune, decoded, end, runEnd + 1
		}
		return escapeNone, 0, 0, runEnd + 1
	case 'x':
		if decoded, end, ok := decodeHexEscape(text, runEnd+1); ok {
			return escapeOtherRune, decoded, end, runEnd + 1
		}
		return escapeNone, 0, 0, runEnd + 1
	case '0', '1', '2', '3', '4', '5', '6', '7':
		decoded, end := decodeOctalEscape(text, runEnd)
		return escapeOtherRune, decoded, end, runEnd + 1
	default:
		decoded, size := utf8.DecodeRuneInString(text[runEnd:])
		if decoded == '\u2028' || decoded == '\u2029' {
			// LineContinuation (`\<LS>` / `\<PS>`) decodes to "".
			return escapeLineContinuation, 0, 0, runEnd + size
		}
		return escapeOtherRune, decoded, runEnd + size, runEnd + size
	}
}

// escapedASCIIByteCanEnd reports whether an escape decoding to ASCII byte ch
// immediately followed by non-backslash byte next can end a token whose final
// byte is ch.
func escapedASCIIByteCanEnd(ch, next byte, allowIdentEnd bool) bool {
	if allowIdentEnd {
		return !asciiIdentPartTable[ch] || !asciiIdentPartTable[next]
	}
	return next == '\'' || next == '"' || next == '`'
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
	var state escapeMaskState
	addNameToMasks(name, &state.asciiMask, &state.lastCharMask, &state.hasNonASCII)
	return mayContainEscaped(text, name, nil, nil, &state)
}

func hasASCIIMask(mask [2]uint64, b byte) bool {
	return mask[b>>6]&(1<<(b&63)) != 0
}

func hasNonASCIIByte(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

type escapeMatchResult uint8

const (
	escapeMatchNone escapeMatchResult = iota
	escapeMatchFound
	escapeMatchExhausted
)

// escapeMaskState holds the active candidate character masks and rejected
// candidate set during a single-pass backslash scan. Keeping candidate slices
// and match predicates out of this pointer-passed struct preserves non-escaping
// stack allocation for callers' closures.
type escapeMaskState struct {
	rejectedMask uint64
	rejected     []bool
	remaining    int
	asciiMask    [2]uint64
	lastCharMask [2]uint64
	hasNonASCII  bool
}

func (s *escapeMaskState) isRejected(i int) bool {
	if i < 64 {
		return s.rejectedMask&(1<<uint(i)) != 0
	}
	return s.rejected != nil && s.rejected[i-64]
}

func (s *escapeMaskState) reject(i int, total int) {
	if i < 64 {
		bit := uint64(1) << uint(i)
		if s.rejectedMask&bit != 0 {
			return
		}
		s.rejectedMask |= bit
		s.remaining--
		return
	}
	if s.rejected == nil {
		s.rejected = make([]bool, total-64)
	}
	if s.rejected[i-64] {
		return
	}
	s.rejected[i-64] = true
	s.remaining--
}

func (s *escapeMaskState) rebuildMasks(names []string) {
	s.asciiMask = [2]uint64{}
	s.lastCharMask = [2]uint64{}
	s.hasNonASCII = false
	for i, name := range names {
		if !s.isRejected(i) {
			addNameToMasks(name, &s.asciiMask, &s.lastCharMask, &s.hasNonASCII)
		}
	}
}

func matchAllCandidates(names []string, match func(string) bool, state *escapeMaskState) bool {
	if match == nil {
		return true
	}
	for i, name := range names {
		if state.isRejected(i) {
			continue
		}
		if match(name) {
			return true
		}
		state.reject(i, len(names))
	}
	return false
}

func matchCandidatesWithByte(
	b byte,
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) escapeMatchResult {
	if match == nil {
		return escapeMatchFound
	}
	rejectedAny := false
	for i, name := range names {
		if state.isRejected(i) || strings.IndexByte(name, b) < 0 {
			continue
		}
		if match(name) {
			return escapeMatchFound
		}
		state.reject(i, len(names))
		rejectedAny = true
		if state.remaining == 0 {
			return escapeMatchExhausted
		}
	}
	if rejectedAny {
		state.rebuildMasks(names)
	}
	return escapeMatchNone
}

func matchCandidatesWithNonASCIIRune(
	r rune,
	singleName string,
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) escapeMatchResult {
	if match == nil {
		if runeInNames(r, singleName, names) {
			return escapeMatchFound
		}
		return escapeMatchNone
	}
	rejectedAny := false
	for i, name := range names {
		if state.isRejected(i) || !strings.ContainsRune(name, r) {
			continue
		}
		if match(name) {
			return escapeMatchFound
		}
		state.reject(i, len(names))
		rejectedAny = true
		if state.remaining == 0 {
			return escapeMatchExhausted
		}
	}
	if rejectedAny {
		state.rebuildMasks(names)
	}
	return escapeMatchNone
}

func matchCandidatesWithAnyNonASCII(
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) escapeMatchResult {
	if match == nil {
		return escapeMatchFound
	}
	rejectedAny := false
	for i, name := range names {
		if state.isRejected(i) || !hasNonASCIIByte(name) {
			continue
		}
		if match(name) {
			return escapeMatchFound
		}
		state.reject(i, len(names))
		rejectedAny = true
		if state.remaining == 0 {
			return escapeMatchExhausted
		}
	}
	if rejectedAny {
		state.rebuildMasks(names)
	}
	return escapeMatchNone
}

// mayContainEscaped scans backslash runs in diagnostic-free text in a single
// pass and reports whether any escape sequence or line continuation could
// produce singleName or a matching element of names. When match != nil, each
// candidate is tested lazily at most once and rejected candidates are excluded
// from later escape sites.
func mayContainEscaped(
	text string,
	singleName string,
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) bool {
	i := 0
	for {
		rel := strings.IndexByte(text[i:], '\\')
		if rel < 0 {
			return false
		}
		pos := i + rel
		runEnd, hasEscapedBackslash, hasActiveEscape := scanBackslashRun(text, pos)
		if hasEscapedBackslash && hasASCIIMask(state.asciiMask, '\\') {
			if res := matchCandidatesWithByte('\\', names, match, state); res != escapeMatchNone {
				return res == escapeMatchFound
			}
		}
		if !hasActiveEscape {
			if runEnd >= len(text) {
				return false
			}
			i = runEnd
			continue
		}
		ch := text[runEnd]
		var res escapeMatchResult
		if ch < utf8.RuneSelf {
			switch tag := escapeFastTable[ch]; tag {
			case escapeFastIdentity:
				if hasASCIIMask(state.asciiMask, ch) {
					res = matchEscapedASCIIByte(text, runEnd+1, ch, false, singleName, names, match, state)
				}
			case escapeFastLineCont:
				return matchAllCandidates(names, match, state)
			case escapeFastComplex:
				kind, r, nextPos, _ := decodeComplexEscape(text, runEnd)
				if kind == escapeUnicodeRune || kind == escapeOtherRune {
					res = matchEscapedRune(text, nextPos, r, kind == escapeUnicodeRune, singleName, names, match, state)
				}
			default:
				if hasASCIIMask(state.asciiMask, tag) {
					res = matchCandidatesWithByte(tag, names, match, state)
				}
			}
			if res != escapeMatchNone {
				return res == escapeMatchFound
			}
			i = runEnd + 1
			continue
		}
		kind, r, _, advance := decodeComplexEscape(text, runEnd)
		switch kind {
		case escapeLineContinuation:
			return matchAllCandidates(names, match, state)
		case escapeOtherRune:
			if state.hasNonASCII {
				res = matchCandidatesWithNonASCIIRune(r, singleName, names, match, state)
			}
		}
		if res != escapeMatchNone {
			return res == escapeMatchFound
		}
		i = advance
	}
}

func matchEscapedRune(
	text string,
	nextPos int,
	r rune,
	allowIdentEnd bool,
	singleName string,
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) escapeMatchResult {
	if r < utf8.RuneSelf {
		b := byte(r)
		if !hasASCIIMask(state.asciiMask, b) {
			return escapeMatchNone
		}
		return matchEscapedASCIIByte(text, nextPos, b, allowIdentEnd, singleName, names, match, state)
	}
	if !state.hasNonASCII {
		return escapeMatchNone
	}
	// Surrogates may combine into a supplementary code point or encode as a lone surrogate.
	if r >= 0xD800 && r <= 0xDFFF {
		return matchCandidatesWithAnyNonASCII(names, match, state)
	}
	return matchCandidatesWithNonASCIIRune(r, singleName, names, match, state)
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

// matchEscapedASCIIByte reports whether an escape decoding to ASCII byte ch
// and ending immediately before text[nextPos] has a right neighbor compatible
// with producing singleName or an active element of names in a diagnostic-free
// file.
//
// When allowIdentEnd is true (Unicode escapes `\uXXXX` / `\u{...}`), a match on
// the final byte of name may end an identifier as well as a string/template
// literal. Otherwise (`\xDD`, octal, identity escapes) only string/template
// closing delimiters or trailing line continuations can end name.
func matchEscapedASCIIByte(
	text string,
	nextPos int,
	ch byte,
	allowIdentEnd bool,
	singleName string,
	names []string,
	match func(string) bool,
	state *escapeMaskState,
) escapeMatchResult {
	if nextPos >= len(text) {
		if !allowIdentEnd || !hasASCIIMask(state.lastCharMask, ch) {
			return escapeMatchNone
		}
		if match == nil {
			return escapeMatchFound
		}
		rejectedAny := false
		for i, name := range names {
			if state.isRejected(i) || len(name) == 0 || name[len(name)-1] != ch {
				continue
			}
			if match(name) {
				return escapeMatchFound
			}
			state.reject(i, len(names))
			rejectedAny = true
			if state.remaining == 0 {
				return escapeMatchExhausted
			}
		}
		if rejectedAny {
			state.rebuildMasks(names)
		}
		return escapeMatchNone
	}
	next := text[nextPos]
	canContinue := (next < utf8.RuneSelf && hasASCIIMask(state.asciiMask, next)) ||
		(next >= utf8.RuneSelf && state.hasNonASCII) ||
		next == '\\' ||
		(next == '\r' && hasASCIIMask(state.asciiMask, '\n'))
	canEnd := hasASCIIMask(state.lastCharMask, ch) && (allowIdentEnd ||
		next == '\'' || next == '"' || next == '`' || next == '\\')
	if !canContinue && !canEnd {
		return escapeMatchNone
	}
	if singleName != "" {
		if escapedASCIIByteMatchesName(text, nextPos, ch, allowIdentEnd, singleName) {
			return escapeMatchFound
		}
		return escapeMatchNone
	}
	rejectedAny := false
	for i, name := range names {
		if state.isRejected(i) || !escapedASCIIByteMatchesName(text, nextPos, ch, allowIdentEnd, name) {
			continue
		}
		if match == nil || match(name) {
			return escapeMatchFound
		}
		state.reject(i, len(names))
		rejectedAny = true
		if state.remaining == 0 {
			return escapeMatchExhausted
		}
	}
	if rejectedAny {
		state.rebuildMasks(names)
	}
	return escapeMatchNone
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
		if nextPos >= len(text) {
			if allowIdentEnd {
				return true
			}
			continue
		}
		next := text[nextPos]
		if next == '\\' || escapedASCIIByteCanEnd(ch, next, allowIdentEnd) {
			return true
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
