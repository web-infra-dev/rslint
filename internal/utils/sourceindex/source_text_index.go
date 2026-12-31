// Package sourceindex provides a lazy, single-pass, per-file lexical pre-index
// for sound zero-false-negative identifier and JSX pre-filtering.
package sourceindex

import (
	"math/bits"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
)

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211

	wordBloomWords              = 64
	wordBloomBits               = wordBloomWords * 64
	wordBloomSaturatedBitCutoff = wordBloomBits * 3 / 4 // 75% fill (~42%+ k=3 FP rate)
	// Minimum source bytes required to hold >= wordBloomSaturatedBitCutoff/3
	// distinct ASCII identifiers (even 1024 minimal identifiers + separators
	// exceed 3000 bytes, so files under 2048 bytes can never saturate).
	minBytesForBloomSaturation = 2048

	// maxMultiNameVerbatimChecks bounds exact source-text confirmations in
	// multi-name pre-filter queries (MayHaveAnyIdentifier /
	// MayHaveMatchingIdentifier) so large candidate sets never degrade to
	// O(len(names) * len(text)) scans on dense files. Candidate lists at or
	// below this size always confirm every Bloom hit verbatim.
	maxMultiNameVerbatimChecks = 10

	syntaxLessThan uint64 = 1 << iota
	syntaxGreaterThan
	syntaxSlash
	syntaxArrow         // "=>"
	syntaxOptionalChain // "?."
	syntaxTemplateExpr  // "${"
	syntaxLineComment   // "//"
	syntaxBlockComment  // "/*"
	syntaxDotDot        // ".."

	jsxSyntaxMask = syntaxLessThan | syntaxGreaterThan | syntaxSlash

	hotTokenSlotCount = 1024
	hotTokenSlotShift = 54
	hotTokenMix       = uint64(0x9e3779b97f4a8c45)
)

type hotTokenEntry struct {
	hash uint64
	name string
}

// hotTokenNames lists 128 ubiquitous JS/TS/React/Node/Test keywords and
// identifiers frequently queried by rule pre-filters. Because scan observes
// exact ASCII identifier boundaries identical to hasValidVerbatimOccurrence,
// recording these in hotTokenMask lets MayHaveIdentifier answer both verbatim
// hits and verbatim misses for hot tokens in O(1) without rescanning text.
var hotTokenNames = [128]string{
	// Core JS/TS/DOM/Node/React keywords & identifiers
	"this", "return", "require", "for", "async", "await", "Promise", "RegExp",
	"class", "import", "eval", "length", "createElement", "propTypes", "Symbol",
	"Array", "Object", "Number", "String", "Math", "Date", "Error", "JSON",
	"Map", "Set", "WeakMap", "WeakSet", "Proxy", "Reflect", "console", "process",
	"Buffer", "window", "document", "globalThis", "arguments", "super", "prototype",
	"toString", "valueOf", "then", "catch", "finally", "bind", "call", "apply",
	"map", "filter", "reduce", "forEach", "push", "slice", "splice", "indexOf",
	"includes", "startsWith", "endsWith", "match", "test", "replace", "trim",
	"split", "join", "keys",
	// Additional top-queried rule pre-filter tokens across presets
	"var", "let", "function", "while", "do", "else", "get", "set",
	"export", "exports", "module", "default", "using", "yield", "typeof", "in",
	"enum", "namespace", "private", "instanceof", "constructor", "from", "flat", "fill",
	"unshift", "some", "findIndex", "undefined", "NaN", "Infinity", "Boolean", "BigInt",
	"Function", "global", "self", "parseInt", "setTimeout", "hasOwnProperty", "defineProperty", "defineProperties",
	"create", "resolve", "reject", "parse", "stringify", "log", "error", "err",
	"cb", "callback", "state", "setState", "children", "render", "Component", "PureComponent",
	"React", "ReactDOM", "expect", "describe", "it", "jest", "mock", "fn",
}

var (
	hotTokens     [len(hotTokenNames)]hotTokenEntry
	hotTokenSlots [hotTokenSlotCount]uint8
)

func init() {
	for i, name := range hotTokenNames {
		h := fnvOffset64
		for j := range len(name) {
			h ^= uint64(name[j])
			h *= fnvPrime64
		}
		h = finalizeWordHash(h)
		slot := (h * hotTokenMix) >> hotTokenSlotShift
		if hotTokenSlots[slot] != 0 {
			panic("sourceindex: hotTokenSlots hash collision")
		}
		hotTokens[i] = hotTokenEntry{hash: h, name: name}
		hotTokenSlots[slot] = uint8(i + 1)
	}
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

var (
	// Shared zero-allocation sentinels for nil/invalid, empty, and
	// parse-diagnostic files.
	conservativeIndex            = SourceTextIndex{}
	emptyValidIndex              = SourceTextIndex{validFile: true}
	diagnosticsNoJSXIndex        = SourceTextIndex{validFile: true, hasDiagnostics: true}
	diagnosticsWithLessThanIndex = SourceTextIndex{validFile: true, hasDiagnostics: true, syntaxMask: syntaxLessThan}
)

// SourceTextIndex is a sound, single-pass lexical pre-index over one
// ast.SourceFile's source text.
//
// Every query method has zero false negatives: returning false guarantees that
// the corresponding syntactic construct (an AST identifier/literal matching
// sf.HasIdentifier, or any JSX syntax node) cannot appear in the file.
//
// Obtain a per-file cached instance via [For], which stores the index directly
// on the active file's FileCache and discards it automatically when the file
// finishes linting.
type SourceTextIndex struct {
	text string

	// 4096-bit (512 B) Bloom filter (k=3 hashes) over every maximal ASCII
	// identifier-like [A-Za-z_$][A-Za-z0-9_$]* word in text. Digit-leading
	// numeric tokens are intentionally excluded so large numeric tables cannot
	// saturate the identifier filter.
	wordBloom [wordBloomWords]uint64

	// Exact verbatim-presence bitmask for hotTokenNames, populated in the same
	// linear pass as wordBloom using identical ASCII identifier boundary rules.
	hotTokenMask [2]uint64

	// ASCII presence and escape summaries built in the same linear pass.
	asciiSeenMask        [2]uint64
	escapedAnyASCIIMask  [2]uint64
	escapedEndASCIIMask  [2]uint64
	escapedIdentBytePair [4]uint64
	escapedOtherBytePair [4]uint64

	syntaxMask uint64

	validFile                 bool
	isJS                      bool
	hasDiagnostics            bool
	wordBloomSaturated        bool
	hasNonASCII               bool
	hasCR                     bool
	hasDigit                  bool
	hasFloatOverflowCandidate bool
	hasJSDocSignature         bool
	hasBackslash              bool
	hasLineContinuation       bool
	hasEscapedNonASCII        bool
	hasEscapedIdentBytePair   bool
	hasEscapedOtherBytePair   bool
}

// Peek returns the cached per-file SourceTextIndex from ctx's FileCache if it
// has already been built, or nil without triggering a build.
func Peek(ctx rule.RuleContext) *SourceTextIndex {
	cache := ctx.FileCache()
	if cache == nil {
		return nil
	}
	idx, _ := cache.SourceIndex().(*SourceTextIndex)
	return idx
}

// For returns the per-file SourceTextIndex for ctx.SourceFile, building it
// lazily on first access and storing it directly on ctx's FileCache without
// allocating FileCache's generic map. Contexts without a FileCache build a
// fresh index directly.
func For(ctx rule.RuleContext) *SourceTextIndex {
	cache := ctx.FileCache()
	if cache == nil {
		return Build(ctx.SourceFile)
	}
	if idx, ok := cache.SourceIndex().(*SourceTextIndex); ok && idx != nil {
		return idx
	}
	idx := Build(ctx.SourceFile)
	cache.SetSourceIndex(idx)
	return idx
}

// Build constructs a SourceTextIndex for sf in a single linear O(len(text))
// pass without walking the AST or calling sf.HasIdentifier.
func Build(sf *ast.SourceFile) *SourceTextIndex {
	if sf == nil || sf.AsNode().Kind != ast.KindSourceFile {
		return &conservativeIndex
	}
	text := sf.Text()
	if hasParseDiagnostics(sf) {
		if sf.LanguageVariant == core.LanguageVariantJSX && strings.IndexByte(text, '<') >= 0 {
			return &diagnosticsWithLessThanIndex
		}
		return &diagnosticsNoJSXIndex
	}
	if len(text) == 0 {
		return &emptyValidIndex
	}

	isJS := sf.IsJS()
	idx := &SourceTextIndex{
		text:      text,
		validFile: true,
		isJS:      isJS,
	}
	idx.scan(text, isJS)
	return idx
}

func hasParseDiagnostics(sf *ast.SourceFile) bool {
	return len(sf.Diagnostics()) != 0 || len(sf.JSDocDiagnostics()) != 0
}

func (idx *SourceTextIndex) scan(text string, isJS bool) {
	var (
		wordHash  uint64
		wordStart int
		inWord    bool
		skipWord  bool

		decDigits int
		inHex     bool
		hexDigits int
		prev      byte
		prev2     byte

		hasJSDocOpen       bool
		hasJSDocSigTagWord bool
		hasBackslashU      bool
	)

	n := len(text)
	for i := 0; i < n; {
		c := text[i]
		if asciiIdentPartTable[c] {
			idx.asciiSeenMask[c>>6] |= 1 << (c & 63)
			if !inWord && !skipWord {
				if c >= '0' && c <= '9' {
					skipWord = true
				} else {
					inWord = true
					wordStart = i
					wordHash = fnvOffset64
				}
			}
			if inWord {
				wordHash ^= uint64(c)
				wordHash *= fnvPrime64
			}

			if inHex {
				if isHexDigit(c) {
					hexDigits++
					if hexDigits >= 256 {
						idx.hasFloatOverflowCandidate = true
					}
				} else if c != '_' {
					inHex = false
					hexDigits = 0
				}
			}

			if c >= '0' && c <= '9' {
				idx.hasDigit = true
				decDigits++
				if decDigits >= 256 {
					idx.hasFloatOverflowCandidate = true
				}
			} else if c == '_' && decDigits > 0 {
				// Numeric separator inside a decimal/binary/octal digit run.
			} else {
				if (c == 'e' || c == 'E') && ((prev >= '0' && prev <= '9') || (prev == '.' && prev2 >= '0' && prev2 <= '9')) &&
					i+1 < n && (text[i+1] == '+' || text[i+1] == '-' || (text[i+1] >= '0' && text[i+1] <= '9')) {
					idx.hasFloatOverflowCandidate = true
				}
				if (c == 'x' || c == 'X') && prev == '0' {
					inHex = true
					hexDigits = 0
				}
				decDigits = 0
			}

			prev2 = prev
			prev = c
			i++
			continue
		}

		if inWord {
			idx.recordWord(finalizeWordHash(wordHash), text, wordStart, i)
			inWord = false
		}
		skipWord = false
		decDigits = 0
		inHex = false
		hexDigits = 0

		if c >= utf8.RuneSelf {
			idx.hasNonASCII = true
			prev2 = prev
			prev = c
			i++
			continue
		}

		idx.asciiSeenMask[c>>6] |= 1 << (c & 63)

		if c == '\\' {
			idx.hasBackslash = true
			runEnd := i + 1
			for runEnd < n && text[runEnd] == '\\' {
				runEnd++
			}
			runLen := runEnd - i
			if runEnd < n && text[runEnd] == 'u' {
				hasBackslashU = true
			}
			if runLen%2 == 0 {
				setASCIIMask(&idx.escapedAnyASCIIMask, '\\')
			} else {
				if runLen >= 3 {
					setASCIIMask(&idx.escapedAnyASCIIMask, '\\')
				}
				if runEnd < n {
					idx.recordEscape(text, runEnd)
				}
			}
			if runLen >= 2 {
				prev2 = '\\'
				prev = '\\'
			} else {
				prev2 = prev
				prev = '\\'
			}
			i = runEnd
			continue
		}

		switch c {
		case '<':
			idx.syntaxMask |= syntaxLessThan
		case '>':
			idx.syntaxMask |= syntaxGreaterThan
			if prev == '=' {
				idx.syntaxMask |= syntaxArrow
			}
		case '/':
			idx.syntaxMask |= syntaxSlash
			if prev == '/' {
				idx.syntaxMask |= syntaxLineComment
			}
		case '.':
			switch prev {
			case '?':
				idx.syntaxMask |= syntaxOptionalChain
			case '.':
				idx.syntaxMask |= syntaxDotDot
			}
		case '{':
			if prev == '$' {
				idx.syntaxMask |= syntaxTemplateExpr
			}
		case '\r':
			idx.hasCR = true
		case '*':
			if prev == '/' {
				idx.syntaxMask |= syntaxBlockComment
			}
			if prev2 == '/' && prev == '*' {
				hasJSDocOpen = true
			}
		case '@':
			if isJS && !hasJSDocSigTagWord {
				if strings.HasPrefix(text[i:], "@callback") || strings.HasPrefix(text[i:], "@overload") {
					hasJSDocSigTagWord = true
				}
			}
		}

		prev2 = prev
		prev = c
		i++
	}

	if inWord {
		idx.recordWord(finalizeWordHash(wordHash), text, wordStart, n)
	}
	if len(text) >= minBytesForBloomSaturation {
		ones := 0
		for _, w := range idx.wordBloom {
			ones += bits.OnesCount64(w)
		}
		idx.wordBloomSaturated = ones >= wordBloomSaturatedBitCutoff
	}
	idx.hasJSDocSignature = isJS && hasJSDocOpen && (hasJSDocSigTagWord || hasBackslashU)
}

func (idx *SourceTextIndex) recordEscape(text string, runEnd int) {
	ch := text[runEnd]
	switch ch {
	case '\n', '\r':
		// LineContinuation decodes to "" and can stitch arbitrary halves.
		idx.hasLineContinuation = true
	case 'b':
		setASCIIMask(&idx.escapedAnyASCIIMask, '\b')
	case 't':
		setASCIIMask(&idx.escapedAnyASCIIMask, '\t')
	case 'n':
		setASCIIMask(&idx.escapedAnyASCIIMask, '\n')
	case 'v':
		setASCIIMask(&idx.escapedAnyASCIIMask, '\v')
	case 'f':
		setASCIIMask(&idx.escapedAnyASCIIMask, '\f')
	case 'r':
		setASCIIMask(&idx.escapedAnyASCIIMask, '\r')
	case '\'', '"':
		setASCIIMask(&idx.escapedAnyASCIIMask, ch)
	case 'u':
		if r, nextPos, ok := decodeUnicodeEscape(text, runEnd+1); ok {
			idx.recordDecodedRune(r, text, nextPos, true)
		}
	case 'x':
		if r, nextPos, ok := decodeHexEscape(text, runEnd+1); ok {
			idx.recordDecodedRune(r, text, nextPos, false)
		}
	case '0', '1', '2', '3', '4', '5', '6', '7':
		r, nextPos := decodeOctalEscape(text, runEnd)
		idx.recordDecodedRune(r, text, nextPos, false)
	default:
		if ch >= utf8.RuneSelf {
			r, _ := utf8.DecodeRuneInString(text[runEnd:])
			if r == '\u2028' || r == '\u2029' {
				idx.hasLineContinuation = true
			} else {
				idx.hasEscapedNonASCII = true
			}
			return
		}
		idx.recordDecodedASCII(ch, text, runEnd+1, false)
	}
}

func (idx *SourceTextIndex) recordDecodedRune(r rune, text string, nextPos int, allowIdentEnd bool) {
	if r < utf8.RuneSelf {
		idx.recordDecodedASCII(byte(r), text, nextPos, allowIdentEnd)
		return
	}
	idx.hasEscapedNonASCII = true
}

func (idx *SourceTextIndex) recordDecodedASCII(b byte, text string, nextPos int, allowIdentEnd bool) {
	if nextPos >= len(text) {
		if allowIdentEnd {
			setASCIIMask(&idx.escapedEndASCIIMask, b)
		}
		return
	}
	next := text[nextPos]
	if next == '\\' {
		setASCIIMask(&idx.escapedAnyASCIIMask, b)
		return
	}
	if allowIdentEnd {
		if !asciiIdentPartTable[b] || !asciiIdentPartTable[next] {
			setASCIIMask(&idx.escapedEndASCIIMask, b)
		}
	} else if next == '\'' || next == '"' || next == '`' {
		setASCIIMask(&idx.escapedEndASCIIMask, b)
	}
	idx.addBytePair(b, next)
	if next == '\r' {
		// Template literals normalize CR and CRLF to LF.
		idx.addBytePair(b, '\n')
	}
}

// MayHaveIdentifier reports whether sf.HasIdentifier(name) could be true for
// the indexed source file. Returning false guarantees sf.HasIdentifier(name)
// is false (zero false negatives).
func (idx *SourceTextIndex) MayHaveIdentifier(name string) bool {
	mayHave, _ := idx.mayHaveIdentifier(name, true)
	return mayHave
}

func (idx *SourceTextIndex) mayHaveIdentifier(name string, confirmBloom bool) (mayHave bool, checkedVerbatim bool) {
	if idx == nil || !idx.validFile || idx.hasDiagnostics {
		return true, false
	}
	if name == "" {
		return true, false
	}

	if name[0] >= '0' && name[0] <= '9' {
		for i := 1; i < len(name); i++ {
			if !asciiIdentPartTable[name[i]] {
				return idx.mayHaveNonIdent(name, confirmBloom)
			}
		}
		return idx.mayHaveNonVerbatimIdent(name), false
	}

	h := fnvOffset64
	for i := range len(name) {
		b := name[i]
		if !asciiIdentPartTable[b] {
			return idx.mayHaveNonIdent(name, confirmBloom)
		}
		h ^= uint64(b)
		h *= fnvPrime64
	}
	h = finalizeWordHash(h)
	// Fast exact path for hotTokenNames: scan records exact boundary-matched
	// verbatim occurrences into hotTokenMask, so both hits and verbatim misses
	// avoid wordBloom and strings.Index scans completely.
	if slot := hotTokenSlots[(h*hotTokenMix)>>hotTokenSlotShift]; slot != 0 {
		entry := hotTokens[slot-1]
		if entry.hash == h && entry.name == name {
			if idx.hotTokenMask[(slot-1)>>6]&(1<<((slot-1)&63)) != 0 {
				return true, false
			}
			return idx.mayHaveNonVerbatimIdent(name), false
		}
	}
	// Confirm positive Bloom hits against source text when confirmBloom is true
	// so saturated filters never produce false positives on targeted queries,
	// while still falling through to escape/normalization checks on miss so
	// soundness (zero false negatives) is preserved.
	if idx.hasWordHash(h) {
		if !confirmBloom {
			return true, false
		}
		if hasValidVerbatimOccurrence(idx.text, name) {
			return true, true
		}
		return idx.mayHaveNonVerbatimIdent(name), true
	}
	return idx.mayHaveNonVerbatimIdent(name), false
}

// MayHaveAnyIdentifier reports whether sf.HasIdentifier(name) could be true
// for any element of names. Returns false when names is empty (even on a nil
// or diagnostic index).
//
// For large candidate sets (> maxMultiNameVerbatimChecks) on dense files whose
// word Bloom filter is saturated (or once maxMultiNameVerbatimChecks verbatim
// scans have run), positive Bloom hits are returned conservatively without
// further full-text scans so callers can hand off to a single-pass AST index.
func (idx *SourceTextIndex) MayHaveAnyIdentifier(names ...string) bool {
	if len(names) == 0 {
		return false
	}
	if idx == nil || !idx.validFile || idx.hasDiagnostics {
		return true
	}
	confirmBloom := len(names) <= maxMultiNameVerbatimChecks || !idx.wordBloomSaturated
	verbatimChecks := 0
	for _, name := range names {
		mayHave, checkedVerbatim := idx.mayHaveIdentifier(name, confirmBloom)
		if mayHave {
			return true
		}
		if checkedVerbatim {
			verbatimChecks++
			if verbatimChecks >= maxMultiNameVerbatimChecks {
				confirmBloom = false
			}
		}
	}
	return false
}

// MayHaveMatchingIdentifier reports whether any element of names could appear
// as an identifier in the indexed source file AND satisfies match(name). Each
// candidate is passed to match lazily at most once, only if the lexical index
// cannot rule it out.
//
// For large candidate sets (> maxMultiNameVerbatimChecks) on dense files whose
// word Bloom filter is saturated (or once maxMultiNameVerbatimChecks verbatim
// scans have run), positive Bloom hits skip exact verbatim confirmation and
// test match(name) directly so multi-global pre-filters never degrade to
// O(len(names) * len(text)) scans.
func (idx *SourceTextIndex) MayHaveMatchingIdentifier(names []string, match func(string) bool) bool {
	if len(names) == 0 || match == nil {
		return false
	}
	if idx == nil || !idx.validFile || idx.hasDiagnostics {
		for _, name := range names {
			if match(name) {
				return true
			}
		}
		return false
	}
	confirmBloom := len(names) <= maxMultiNameVerbatimChecks || !idx.wordBloomSaturated
	verbatimChecks := 0
	for _, name := range names {
		mayHave, checkedVerbatim := idx.mayHaveIdentifier(name, confirmBloom)
		if checkedVerbatim {
			verbatimChecks++
			if verbatimChecks >= maxMultiNameVerbatimChecks {
				confirmBloom = false
			}
		}
		if mayHave && match(name) {
			return true
		}
	}
	return false
}

// MayHaveJSX reports whether sf can contain any JSX syntax node.
//
// Every tsgo JSX parse entry point requires core.LanguageVariantJSX and a '<'
// token. On diagnostic-free files, every valid JSX element, self-closing tag
// (including spaced forms like `<Foo / >`), or fragment (`<></>`) also requires
// both '>' and '/' in the source text. Files with parse diagnostics fall back
// conservatively to checking '<' alone so incomplete tags like `<div` are never
// skipped.
func (idx *SourceTextIndex) MayHaveJSX(sf *ast.SourceFile) bool {
	if sf == nil || sf.LanguageVariant != core.LanguageVariantJSX {
		return false
	}
	if idx == nil || !idx.validFile {
		return strings.IndexByte(sf.Text(), '<') >= 0
	}
	if idx.hasDiagnostics {
		return idx.syntaxMask&syntaxLessThan != 0
	}
	return idx.syntaxMask&jsxSyntaxMask == jsxSyntaxMask
}

// MayHaveArrow reports whether the indexed source text contains "=>" (or true
// conservatively when the index is invalid or has parse diagnostics).
func (idx *SourceTextIndex) MayHaveArrow() bool {
	return idx == nil || !idx.validFile || idx.hasDiagnostics || idx.syntaxMask&syntaxArrow != 0
}

// MayHaveOptionalChain reports whether the indexed source text contains "?."
// (or true conservatively when the index is invalid or has parse diagnostics).
func (idx *SourceTextIndex) MayHaveOptionalChain() bool {
	return idx == nil || !idx.validFile || idx.hasDiagnostics || idx.syntaxMask&syntaxOptionalChain != 0
}

// MayHaveTemplateExpr reports whether the indexed source text contains "${"
// (or true conservatively when the index is invalid or has parse diagnostics).
func (idx *SourceTextIndex) MayHaveTemplateExpr() bool {
	return idx == nil || !idx.validFile || idx.hasDiagnostics || idx.syntaxMask&syntaxTemplateExpr != 0
}

// MayHaveLineComment reports whether the indexed source text contains "//"
// (or true conservatively when the index is invalid or has parse diagnostics).
func (idx *SourceTextIndex) MayHaveLineComment() bool {
	return idx == nil || !idx.validFile || idx.hasDiagnostics || idx.syntaxMask&syntaxLineComment != 0
}

// MayHaveBlockComment reports whether the indexed source text contains "/*"
// (or true conservatively when the index is invalid or has parse diagnostics).
func (idx *SourceTextIndex) MayHaveBlockComment() bool {
	return idx == nil || !idx.validFile || idx.hasDiagnostics || idx.syntaxMask&syntaxBlockComment != 0
}

// MayHaveDotDot reports whether the indexed source text contains ".." (such as
// spread/rest "..." or relative-path ".."), or true conservatively when the
// index is invalid or has parse diagnostics.
func (idx *SourceTextIndex) MayHaveDotDot() bool {
	return idx == nil || !idx.validFile || idx.hasDiagnostics || idx.syntaxMask&syntaxDotDot != 0
}

func (idx *SourceTextIndex) mayHaveNonVerbatimIdent(name string) bool {
	if idx.hasDigit {
		if name[0] >= '0' && name[0] <= '9' {
			return true
		}
		if idx.hasFloatOverflowCandidate && name == "Infinity" {
			return true
		}
	}
	if idx.hasJSDocSignature && strings.IndexByte(name, '_') >= 0 {
		return true
	}
	if !idx.hasBackslash {
		return false
	}
	if idx.hasLineContinuation {
		return true
	}
	if hasASCIIMask(idx.escapedEndASCIIMask, name[len(name)-1]) {
		return true
	}
	if idx.escapedAnyASCIIMask != ([2]uint64{}) {
		for i := range len(name) {
			if hasASCIIMask(idx.escapedAnyASCIIMask, name[i]) {
				return true
			}
		}
	}
	if idx.hasEscapedIdentBytePair && len(name) >= 2 {
		for i := range len(name) - 1 {
			if idx.hasIdentBytePair(name[i], name[i+1]) {
				return true
			}
		}
	}
	return false
}

func (idx *SourceTextIndex) mayHaveNonIdent(name string, confirmBloom bool) (bool, bool) {
	checkedVerbatim := false
	if idx.mayHaveNonIdentVerbatim(name) {
		if !confirmBloom {
			return true, false
		}
		checkedVerbatim = true
		if hasValidVerbatimOccurrence(idx.text, name) {
			return true, true
		}
	}
	if idx.hasDigit && name[0] >= '0' && name[0] <= '9' {
		return true, checkedVerbatim
	}
	if idx.hasCR && strings.IndexByte(name, '\n') >= 0 {
		return true, checkedVerbatim
	}
	if idx.hasJSDocSignature && strings.IndexByte(name, '_') >= 0 {
		return true, checkedVerbatim
	}
	if !idx.hasBackslash {
		return false, checkedVerbatim
	}
	if idx.hasLineContinuation {
		return true, checkedVerbatim
	}
	hasNonASCII := false
	for i := range len(name) {
		b := name[i]
		if b >= utf8.RuneSelf {
			hasNonASCII = true
		} else if hasASCIIMask(idx.escapedAnyASCIIMask, b) {
			return true, checkedVerbatim
		}
	}
	if hasNonASCII && idx.hasEscapedNonASCII {
		return true, checkedVerbatim
	}
	if last := name[len(name)-1]; last < utf8.RuneSelf && hasASCIIMask(idx.escapedEndASCIIMask, last) {
		return true, checkedVerbatim
	}
	if (idx.hasEscapedIdentBytePair || idx.hasEscapedOtherBytePair) && len(name) >= 2 {
		for i := range len(name) - 1 {
			a, b := name[i], name[i+1]
			if a >= utf8.RuneSelf {
				continue
			}
			if asciiIdentPartTable[a] && asciiIdentPartTable[b] {
				if idx.hasEscapedIdentBytePair && idx.hasIdentBytePair(a, b) {
					return true, checkedVerbatim
				}
			} else if idx.hasEscapedOtherBytePair && idx.hasOtherBytePair(a, b) {
				return true, checkedVerbatim
			}
		}
	}
	return false, checkedVerbatim
}

func (idx *SourceTextIndex) mayHaveNonIdentVerbatim(name string) bool {
	var wordHash uint64
	inWord := false
	skipWord := false
	for i := range len(name) {
		b := name[i]
		if b >= utf8.RuneSelf {
			if !idx.hasNonASCII {
				return false
			}
			if inWord {
				if !idx.hasWordHash(finalizeWordHash(wordHash)) {
					return false
				}
				inWord = false
			}
			skipWord = false
			continue
		}
		if !hasASCIIMask(idx.asciiSeenMask, b) {
			return false
		}
		if asciiIdentPartTable[b] {
			if !inWord && !skipWord {
				if b >= '0' && b <= '9' {
					skipWord = true
				} else {
					inWord = true
					wordHash = fnvOffset64
				}
			}
			if inWord {
				wordHash ^= uint64(b)
				wordHash *= fnvPrime64
			}
		} else {
			if inWord {
				if !idx.hasWordHash(finalizeWordHash(wordHash)) {
					return false
				}
				inWord = false
			}
			skipWord = false
		}
	}
	if inWord && !idx.hasWordHash(finalizeWordHash(wordHash)) {
		return false
	}
	return true
}

func finalizeWordHash(h uint64) uint64 {
	// SplitMix64 finalizer for full 64-bit avalanche across all three 12-bit slices.
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

func (idx *SourceTextIndex) recordWord(h uint64, text string, start, end int) {
	idx.addWordHash(h)
	if slot := hotTokenSlots[(h*hotTokenMix)>>hotTokenSlotShift]; slot != 0 {
		entry := hotTokens[slot-1]
		if entry.hash == h && text[start:end] == entry.name {
			idx.hotTokenMask[(slot-1)>>6] |= 1 << ((slot - 1) & 63)
		}
	}
}

func (idx *SourceTextIndex) addWordHash(h uint64) {
	b1 := h & 4095
	b2 := (h >> 12) & 4095
	b3 := (h >> 24) & 4095
	idx.wordBloom[b1>>6] |= 1 << (b1 & 63)
	idx.wordBloom[b2>>6] |= 1 << (b2 & 63)
	idx.wordBloom[b3>>6] |= 1 << (b3 & 63)
}

func (idx *SourceTextIndex) hasWordHash(h uint64) bool {
	b1 := h & 4095
	b2 := (h >> 12) & 4095
	b3 := (h >> 24) & 4095
	return idx.wordBloom[b1>>6]&(1<<(b1&63)) != 0 &&
		idx.wordBloom[b2>>6]&(1<<(b2&63)) != 0 &&
		idx.wordBloom[b3>>6]&(1<<(b3&63)) != 0
}

func hashBytePair(a, b byte) (uint8, uint8) {
	x := uint32(a)<<8 | uint32(b)
	x ^= x >> 7
	x *= 0x9e3779b1
	x ^= x >> 13
	return uint8(x), uint8(x >> 8)
}

func (idx *SourceTextIndex) addBytePair(a, b byte) {
	h1, h2 := hashBytePair(a, b)
	if asciiIdentPartTable[a] && asciiIdentPartTable[b] {
		idx.hasEscapedIdentBytePair = true
		idx.escapedIdentBytePair[h1>>6] |= 1 << (h1 & 63)
		idx.escapedIdentBytePair[h2>>6] |= 1 << (h2 & 63)
		return
	}
	idx.hasEscapedOtherBytePair = true
	idx.escapedOtherBytePair[h1>>6] |= 1 << (h1 & 63)
	idx.escapedOtherBytePair[h2>>6] |= 1 << (h2 & 63)
}

func (idx *SourceTextIndex) hasIdentBytePair(a, b byte) bool {
	h1, h2 := hashBytePair(a, b)
	return idx.escapedIdentBytePair[h1>>6]&(1<<(h1&63)) != 0 &&
		idx.escapedIdentBytePair[h2>>6]&(1<<(h2&63)) != 0
}

func (idx *SourceTextIndex) hasOtherBytePair(a, b byte) bool {
	h1, h2 := hashBytePair(a, b)
	return idx.escapedOtherBytePair[h1>>6]&(1<<(h1&63)) != 0 &&
		idx.escapedOtherBytePair[h2>>6]&(1<<(h2&63)) != 0
}

func setASCIIMask(mask *[2]uint64, b byte) {
	mask[b>>6] |= 1 << (b & 63)
}

func hasASCIIMask(mask [2]uint64, b byte) bool {
	return mask[b>>6]&(1<<(b&63)) != 0
}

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

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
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
