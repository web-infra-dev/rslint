// Package minimatch3 ports minimatch 3.1.5 and the brace-expansion 1.1.16 it
// pulls in, the glob matcher an ESLint plugin compares paths with. It covers
// the extended glob syntax — `!(a)`, `@(a|b)`, `+(a)`, `?(a)`, `*(a)` — that
// the general-purpose Go glob libraries leave out, so a rule ported from an
// ESLint plugin can accept the same patterns its upstream does.
//
// The major version is in the name because a single ESLint run reads globs by
// two of them. A plugin declares its own dependency and the ecosystem sits on
// 3.x — eslint-plugin-import and eslint-plugin-react both pin `^3.1.2` — while
// ESLint matches its own flat config `files` and `ignores` with minimatch 10.
// The two disagree on more than the version bump suggests, so a port that did
// not say which one it answers like would be read as either.
//
// Patterns compile to regexp2 rather than the standard library's regexp,
// because a negated list needs the lookahead RE2 has no syntax for.
//
// The port covers matching only: brace expansion, extended glob syntax, `**`,
// character classes, negated patterns, and the partial-prefix mode exposed by
// matcher options. Filesystem traversal and list-expansion helpers are left
// out.
//
// A `**` walks the path by recursion, remembering the pairs of path part and
// pattern part it has already failed at so that a pattern carrying several of
// them stays cheap. minimatch instead caps how deep it recurses, and answers
// that a path does not match once it hits the cap.
//
// A `?` and a character class each match one UTF-16 code unit, as minimatch
// does. A character outside the basic multilingual plane therefore needs `??`.
//
// A `/` separates the parts of a path and a `\` escapes the character after
// it, on every platform. minimatch 3 rewrote a `\` to a `/` when it ran on
// Windows, which spends the escape a pattern was written with — a rule option
// naming `src/\*.ts` would pick up every `.ts` file there. Paths reach a rule
// separated by `/` whatever the platform, so there is nothing to rewrite, and
// later minimatch stopped rewriting by default too.
//
// See the LICENSE file in this directory for the upstream copyright notices.
package minimatch3

import (
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

// Options follows minimatch, with PreserveWhitespace for already-normalized
// input from other glob syntaxes. The zero value is minimatch's own default.
type Options struct {
	// PreserveWhitespace disables minimatch's initial String.trim for callers
	// that supply already-normalized patterns with significant whitespace.
	PreserveWhitespace bool
	// Dot lets a wildcard match a name starting with a period. Without it,
	// `a/**/b` does not match `a/.d/b`.
	Dot bool
	// NoBrace turns off `{a,b}` and `{1..3}` expansion.
	NoBrace bool
	// NoGlobStar makes `**` behave like a single `*`.
	NoGlobStar bool
	// NoExt turns off extended glob syntax such as `+(a|b)`.
	NoExt bool
	// NoCase matches case-insensitively.
	NoCase bool
	// NoNegate turns off the leading `!` that negates a whole pattern.
	NoNegate bool
	// NoComment turns off treating a leading `#` as starting a comment.
	NoComment bool
	// NoNull is unused by this port and kept for option parity.
	NoNull bool
	// MatchBase matches a pattern without slashes against the basename of a
	// path that has them, so `a?b` matches `/xyz/123/acb`.
	MatchBase bool
	// FlipNegate returns the result of a negated pattern unnegated.
	FlipNegate bool
	// Partial accepts a path that matches the beginning of a pattern even when
	// the path runs out first. minimatch uses this while walking a filesystem;
	// eslint-plugin-import also exposes it through pathGroups.patternOptions.
	Partial bool
}

var plTypes = map[byte]struct{ open, close string }{
	'!': {open: "(?:(?!(?:", close: "))[^/]*?)"},
	'?': {open: "(?:", close: ")?"},
	'+': {open: "(?:", close: ")+"},
	'*': {open: "(?:", close: ")*"},
	'@': {open: "(?:", close: ")"},
}

const (
	// qmark matches any single thing other than a path separator.
	qmark = "[^/]"
	// star matches any number of characters within one path part.
	star = qmark + "*?"
	// anyChar matches any single character, the way JavaScript's `[^]` does.
	anyChar = `[\s\S]`
	// nonTerminator matches any single character a JavaScript `.` does, which
	// is every character but a line terminator. regexp2 reads a `.` the way
	// .NET does, where only a `\n` is left out.
	nonTerminator = `[^\n\r\u2028\u2029]`
	// reSpecials are the characters that need escaping in a regexp.
	reSpecials = `().*{}+?[]^$\!`
	// maxPatternLength bounds a pattern the way minimatch does, in the UTF-16
	// code units JavaScript measures a string in.
	maxPatternLength = 1024 * 64
)

// matchTimeout bounds how long one name may spend in one pattern part. The
// extended glob syntax compiles to the overlapping alternations a backtracking
// engine explores exponentially — `+(a|aa)` against a run of `a` that ends in
// anything else is the shape of it — and regexp2 backtracks. A name that
// matches settles within microseconds, so a match still running after this has
// found nothing and is not about to.
const matchTimeout = time.Second

// neverMatches stands in for a pattern part that failed to compile, looking for
// a character past the end of the string.
var neverMatches = boundMatching(regexp2.MustCompile(`\z.`, regexp2.None))

// affixStarPlaceholder marks a wildcard patternPart handled by affixStar so
// Literal() treats it as a non-literal part without compiling a per-segment
// regexp2 state machine; MakeRe() synthesizes the regex source lazily from
// part.affix.
var affixStarPlaceholder = boundMatching(&regexp2.Regexp{})

// boundMatching holds a compiled pattern to matchTimeout.
func boundMatching(re *regexp2.Regexp) *regexp2.Regexp {
	re.MatchTimeout = matchTimeout
	return re
}

// patternPart is one path part of a compiled pattern: a `**`, a literal name,
// an affixStar wildcard matcher, or a regexp when the part carries general glob syntax.
type patternPart struct {
	globstar bool
	literal  string
	re       *regexp2.Regexp
	affix    *affixStar
	// source is the unanchored part used by minimatch's makeRe API.
	source string
	// ASCII literals under /i need neither a regexp nor UTF-16 allocation.
	asciiNoCase bool
	// Fast paths for bare `*` single-segment matchers with AllowDots && NoExt.
	matchAny      bool
	matchNonEmpty bool
}

// affixStar matches a single path segment built only from literal characters
// and `*` wildcards in O(|name|) without regexp2 VM execution or []rune allocation.
type affixStar struct {
	prefix      string
	suffix      string
	middles     []string
	minLen      int
	asciiNoCase bool
	allowEmpty  bool
	noDotPrefix bool
	noDotDirs   bool
	pureASCII   bool
}

// Part is a compiled matcher for a single slash-free path segment.
// Unlike full-path Matcher, it performs no slash splitting and can allow
// wildcards to match ".", "..", empty segments, or line-terminator prefixes
// for callers such as gitignore that manage path structure themselves.
type Part struct {
	part patternPart
}

// PartOptions configures single-segment glob compilation.
type PartOptions struct {
	NoCase bool
	NoExt  bool
	// AllowDots lets wildcards match ".", "..", and dot-prefixed segments.
	AllowDots bool
	// AllowEmpty lets wildcards such as "*" match an empty segment and lets
	// patterns match segments starting with a line terminator.
	AllowEmpty bool
	// RejectMalformedClass enables strict POSIX/Git bracket-class parsing:
	// unclosed brackets (`[abc`), empty negated classes (`[!]`, `[^]`),
	// invalid ranges (`[z-a]`), and unknown POSIX classes return false instead
	// of falling back to minimatch's literal or wildcard-any handling, while
	// leading `]` after negation, `\-`, and Git POSIX classes (`[:digit:]`)
	// follow Git glob semantics.
	RejectMalformedClass bool
}

// CompilePart compiles one slash-free path segment into an immutable Part.
// It returns false when segment contains "/" or cannot be translated.
func CompilePart(segment string, options PartOptions) (Part, bool) {
	if overMaxPatternLength(segment) || strings.ContainsRune(segment, '/') {
		return Part{}, false
	}
	if segment == "" {
		return Part{}, true
	}
	if options.AllowDots && options.NoExt && isAllStars(segment) {
		if options.AllowEmpty {
			return Part{part: patternPart{matchAny: true}}, true
		}
		return Part{part: patternPart{matchNonEmpty: true}}, true
	}
	m := Matcher{
		options: Options{
			Dot:        options.AllowDots,
			NoCase:     options.NoCase,
			NoExt:      options.NoExt,
			NoGlobStar: true,
			NoBrace:    true,
			NoNegate:   true,
			NoComment:  true,
		},
	}
	part, ok := m.parsePartWithOptions(segment, options.AllowDots, options.AllowEmpty, options.RejectMalformedClass)
	if !ok {
		return Part{}, false
	}
	return Part{part: part}, true
}

// CompileLiteralPart compiles one exact path segment with no glob syntax,
// applying minimatch's JavaScript non-Unicode case folding when noCase is true.
func CompileLiteralPart(literal string, noCase bool) Part {
	if !noCase {
		return Part{part: patternPart{literal: ecmascript.CombineSurrogatePairs(literal)}}
	}
	if isPureASCII(literal) {
		return Part{part: patternPart{literal: literal, asciiNoCase: true}}
	}
	var escaped strings.Builder
	escaped.Grow(len(literal) + 8)
	for i := range len(literal) {
		switch literal[i] {
		case '*', '?', '[', ']', '\\':
			escaped.WriteByte('\\')
		}
		escaped.WriteByte(literal[i])
	}
	part, ok := CompilePart(escaped.String(), PartOptions{
		NoCase:     true,
		NoExt:      true,
		AllowDots:  true,
		AllowEmpty: true,
	})
	if !ok {
		return Part{part: patternPart{re: neverMatches}}
	}
	return part
}

// Match reports whether one slash-free path segment matches p.
func (p Part) Match(name string) bool {
	return p.part.match(name)
}

func isAllStars(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := range len(s) {
		if s[i] != '*' {
			return false
		}
	}
	return true
}

func isPureASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// Matcher is a compiled pattern, ready to match any number of paths.
type Matcher struct {
	options     Options
	pattern     string
	negate      bool
	hasNegation bool
	comment     bool
	empty       bool
	invalid     bool
	// set holds one row per brace expansion, each row one part per path part.
	set [][]patternPart
}

// New compiles pattern. A pattern that cannot be compiled yields a Matcher that
// matches nothing rather than an error, which is how minimatch behaves.
func New(pattern string, options Options) *Matcher {
	m := &Matcher{options: options, pattern: pattern}

	// minimatch measures the pattern it was handed before it reads anything
	// else about it, and refuses to compile one this long. Nothing about the
	// pattern is honored past that point, a leading `!` included, so a matcher
	// that says no to every path stands in for the refusal.
	if overMaxPatternLength(pattern) {
		m.invalid = true
		return m
	}

	if !options.PreserveWhitespace {
		m.pattern = ecmascript.StringTrim(pattern)
	}
	m.make()
	return m
}

// overMaxPatternLength reports whether a pattern runs past the length
// minimatch refuses to compile one at, measuring it in the UTF-16 code units
// String.prototype.length counts rather than in bytes. A character below
// U+10000 is one code unit and the rest are two, so the count never runs above
// the length in bytes: a pattern that fits the limit in bytes fits it in code
// units too, which is what keeps the scan off the ordinary pattern.
func overMaxPatternLength(pattern string) bool {
	if len(pattern) <= maxPatternLength {
		return false
	}
	units := 0
	for _, r := range pattern {
		units++
		if r > 0xFFFF {
			units++
		}
		if units > maxPatternLength {
			return true
		}
	}
	return false
}

// Match reports whether path matches pattern. Compile the pattern with New
// instead when the same one is matched against more than one path.
func Match(pattern string, path string, options Options) bool {
	return New(pattern, options).Match(path)
}

// ExpansionCount returns the number of compiled brace-expansion rows in m.
func (m *Matcher) ExpansionCount() int {
	if m == nil {
		return 0
	}
	return len(m.set)
}

// CompiledPartCount returns the total number of compiled path-segment parts
// across all brace-expansion rows in m.
func (m *Matcher) CompiledPartCount() int {
	if m == nil {
		return 0
	}
	total := 0
	for _, row := range m.set {
		total += len(row)
	}
	return total
}

func (m *Matcher) make() {
	if !m.options.NoComment && strings.HasPrefix(m.pattern, "#") {
		m.comment = true
		return
	}
	if m.pattern == "" {
		m.empty = true
		return
	}

	// step 1: figure out negation, etc.
	m.parseNegate()

	// step 2: expand braces, then turn each expansion into a series of
	// path-part matching patterns.
	for _, expansion := range m.braceExpand() {
		parts := splitSlashes(expansion)
		row := make([]patternPart, 0, len(parts))
		compiled := true
		for _, part := range parts {
			p, ok := m.parsePart(part)
			if !ok {
				// filter out everything that didn't compile properly.
				compiled = false
				break
			}
			row = append(row, p)
		}
		if compiled {
			m.set = append(m.set, row)
		}
	}
}

func (m *Matcher) parseNegate() {
	if m.options.NoNegate {
		return
	}
	offset := 0
	for offset < len(m.pattern) && m.pattern[offset] == '!' {
		m.negate = !m.negate
		offset++
	}
	m.pattern = m.pattern[offset:]
	m.hasNegation = offset > 0
}

// Literal returns the unescaped path when the pattern has exactly one literal
// expansion. A negation is a pattern even when an even number of bangs cancels
// out. Callers can reuse the compiled grammar to find a glob's static directory
// without introducing a second glob parser.
func (m *Matcher) Literal() (string, bool) {
	if m.invalid || m.comment || m.hasNegation || len(m.set) != 1 {
		return "", false
	}
	parts := make([]string, 0, len(m.set[0]))
	for _, part := range m.set[0] {
		if part.globstar || part.re != nil {
			return "", false
		}
		parts = append(parts, part.literal)
	}
	expansions := m.braceExpand()
	if len(expansions) != 1 {
		return "", false
	}
	literal := strings.Join(parts, "/")
	// Matching collapses repeated slashes, but path roots such as UNC need them.
	leadingSlashes := len(expansions[0]) - len(strings.TrimLeft(expansions[0], "/"))
	if leadingSlashes > 1 {
		literal = expansions[0][:leadingSlashes-1] + literal
	}
	return literal, true
}

// hasBraceSet reports whether s contains a brace span matching
// `\{(?:(?!\{)[^\n\r\u2028\u2029])*\}` without invoking regexp2.
func hasBraceSet(s string) bool {
	i := strings.IndexByte(s, '{')
	if i < 0 {
		return false
	}
	open := true
	for i++; i < len(s); i++ {
		switch s[i] {
		case '{':
			open = true
		case '}':
			if open {
				return true
			}
		case '\n', '\r':
			open = false
		case 0xE2:
			if i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xA8 || s[i+2] == 0xA9) {
				open = false
				i += 2
			}
		}
	}
	return false
}

func (m *Matcher) braceExpand() []string {
	if m.options.NoBrace {
		return []string{m.pattern}
	}
	if !hasBraceSet(m.pattern) {
		// shortcut. no need to expand.
		return []string{m.pattern}
	}
	return BraceExpand(m.pattern)
}

// parsePart compiles one path part. Following the lead of Bash 4.1, `**` only
// has special meaning when it is the only thing in a path part; anywhere else
// any series of `*` is equivalent to a single `*`.
func (m *Matcher) parsePart(pattern string) (patternPart, bool) {
	if pattern == "**" {
		if !m.options.NoGlobStar {
			return patternPart{globstar: true}, true
		}
		pattern = "*"
	}
	return m.parsePartWithOptions(pattern, false, false, false)
}

func (m *Matcher) parsePartWithOptions(pattern string, allowDots bool, allowEmpty bool, rejectMalformedClass bool) (patternPart, bool) {
	if overMaxPatternLength(pattern) {
		return patternPart{}, false
	}
	if pattern == "" {
		return patternPart{}, true
	}
	literalCheckChars := "*?[]\\!+@()\r\n"
	if m.options.NoExt && allowEmpty {
		literalCheckChars = "*?[]\\"
	}
	if !strings.ContainsAny(pattern, literalCheckChars) {
		if !m.options.NoCase {
			return patternPart{literal: ecmascript.CombineSurrogatePairs(pattern)}, true
		}
		if isPureASCII(pattern) {
			return patternPart{literal: pattern, asciiNoCase: true}, true
		}
	}

	if part, ok, eligible := m.tryCompileAffixStar(pattern, allowDots, allowEmpty); eligible {
		return part, ok
	}

	source, hasMagic, ok := m.parseSource(pattern, false, allowDots, allowEmpty, rejectMalformedClass)
	if !ok {
		return patternPart{}, false
	}

	// Skip the regexp for non-magical patterns, unescaping the pattern so it
	// compares exactly against a name.
	if !hasMagic {
		return patternPart{literal: ecmascript.CombineSurrogatePairs(globUnescape(pattern))}, true
	}

	re, err := regexp2.Compile("^"+endAnchors(source)+`\z`, regexp2.None)
	if err != nil {
		// An invalid regular expression can't match anything through Match.
		// Upstream returns /$./ without an _src field here, so makeRe joins
		// this part as an empty source instead of recompiling the invalid one.
		return patternPart{re: neverMatches}, true
	}
	return patternPart{re: boundMatching(re), source: source}, true
}

// endAnchors rewrites the end-of-input anchors a source was built with, from
// the `$` JavaScript reads as the very end of the input to the `\z` regexp2
// reads that way. A bare `$` also matches ahead of a `\n` that ends the input
// under the .NET rules regexp2 follows.
//
// A `$` a pattern asked for itself was escaped on the way in, and one that
// rewriting a negated list swept into a character class stands for itself
// there, so every other one is an anchor.
//
// The anchors stay a single character until here so that the source keeps the
// offsets a negated list recorded while it was being written.
func endAnchors(source string) string {
	if !strings.ContainsRune(source, '$') {
		return source
	}
	var anchored strings.Builder
	escaping := false
	inClass := false
	for i := range len(source) {
		c := source[i]
		switch {
		case escaping:
			escaping = false
		case c == '\\':
			escaping = true
		case inClass:
			inClass = c != ']'
		case c == '[':
			inClass = true
		case c == '$':
			anchored.WriteString(`\z`)
			continue
		}
		anchored.WriteByte(c)
	}
	return anchored.String()
}

// patternListItem tracks one open extended glob list while a part is parsed.
type patternListItem struct {
	kind    byte
	reStart int
	reEnd   int
	open    string
	close   string
}

// parseSource translates one path part into regexp source. isSub marks the
// re-walk of a would-be character class, whose result is spliced into the
// caller's source rather than compiled on its own. The third result is false
// when the part cannot be translated at all, which drops the whole expansion.
func (m *Matcher) parseSource(pattern string, isSub bool, allowDots bool, allowEmpty bool, rejectMalformedClass bool) (string, bool, bool) {
	if overMaxPatternLength(pattern) {
		return "", false, false
	}
	if pattern == "" {
		return "", m.options.NoCase, true
	}

	re := make([]byte, 0, len(pattern)+16)
	hasMagic := m.options.NoCase
	escaping := false
	patternListStack := []patternListItem{}
	negativeLists := []patternListItem{}
	stateChar := byte(0)
	inClass := false
	reClassStart := -1
	classStart := -1
	classState := classStartState
	advanceClassChar := func() {
		if classState == classAfterDash {
			classState = classStartState
		} else {
			classState = classAfterChar
		}
	}

	// `.` and `..` never match anything that doesn't start with a period, even
	// when Dot is set, unless allowDots explicitly opts out for another glob
	// dialect (such as Git ignore).
	patternStart := ""
	switch {
	case allowDots || pattern[0] == '.':
		patternStart = ""
	case m.options.Dot:
		patternStart = `(?!(?:^|/)\.{1,2}(?:$|/))`
	default:
		patternStart = `(?!\.)`
	}

	// clearStateChar emits a state-tracking character that turned out not to
	// open an extended glob list.
	clearStateChar := func() {
		if stateChar == 0 {
			return
		}
		switch stateChar {
		case '*':
			re = append(re, star...)
			hasMagic = true
		case '?':
			re = append(re, qmark...)
			hasMagic = true
		default:
			re = append(re, '\\', stateChar)
		}
		stateChar = 0
	}

	// The index a rune is reported at is its offset in bytes, which is what the
	// character class slicing below wants: every character the parser gives a
	// meaning to is ASCII, so an offset always lands on a rune boundary.
	for i, size := 0, 0; i < len(pattern); i += size {
		var c rune
		c, size = ecmascript.DecodeStringRune(pattern[i:])
		// skip over any that are escaped.
		if escaping && (strings.ContainsRune(reSpecials, c) || (rejectMalformedClass && inClass && c == '-')) {
			if inClass && rejectMalformedClass && c == '-' {
				// Use \x2d rather than \- because regexp2 treats \- inside [...]
				// as unable to start or end a range (e.g. [\--0], [a!-\-]).
				re = append(re, `\x2d`...)
			} else {
				re = append(re, '\\', byte(c))
			}
			escaping = false
			if inClass {
				advanceClassChar()
			}
			continue
		}

		switch c {
		case '/':
			// completely not allowed, even escaped: the pattern is already
			// split on path separators by now.
			return "", false, false

		case '\\':
			clearStateChar()
			escaping = true

		case '?', '*', '+', '@', '!':
			// All of those are literals inside a class, except that the glob
			// `[!a]` means `[^a]` in a regexp.
			if inClass {
				if rejectMalformedClass {
					escaping = false
				}
				if c == '!' && i == classStart+1 {
					c = '^'
				} else if rejectMalformedClass {
					advanceClassChar()
				}
				re = append(re, byte(c))
				continue
			}
			if escaping && rejectMalformedClass {
				escaping = false
				clearStateChar()
				re = append(re, byte(c))
				continue
			}
			// coalesce consecutive non-globstar `*` characters
			if c == '*' && stateChar == '*' {
				continue
			}
			// If we already have a state character then there was something
			// like `**` or `+?`: handle that one first, then hold on to this.
			clearStateChar()
			stateChar = byte(c)
			// Without extended glob syntax `+(asdf|foo)` isn't a thing, so
			// release the state character now rather than opening a list.
			if m.options.NoExt {
				clearStateChar()
			}

		case '(':
			if inClass {
				re = append(re, '(')
				advanceClassChar()
				continue
			}
			if stateChar == 0 {
				re = append(re, `\(`...)
				continue
			}
			plType := plTypes[stateChar]
			patternListStack = append(patternListStack, patternListItem{
				kind:    stateChar,
				reStart: len(re),
				open:    plType.open,
				close:   plType.close,
			})
			re = append(re, plType.open...)
			stateChar = 0

		case ')':
			if inClass || len(patternListStack) == 0 {
				re = append(re, `\)`...)
				if inClass {
					advanceClassChar()
				}
				continue
			}
			clearStateChar()
			hasMagic = true
			pl := patternListStack[len(patternListStack)-1]
			patternListStack = patternListStack[:len(patternListStack)-1]
			re = append(re, pl.close...)
			pl.reEnd = len(re)
			if pl.kind == '!' {
				negativeLists = append(negativeLists, pl)
			}

		case '|':
			if inClass || len(patternListStack) == 0 || escaping {
				re = append(re, `\|`...)
				escaping = false
				if inClass {
					advanceClassChar()
				}
				continue
			}
			clearStateChar()
			re = append(re, '|')

		case '[':
			// swallow any state-tracking char before the `[`
			clearStateChar()
			if inClass {
				if rejectMalformedClass && i+1 < len(pattern) && pattern[i+1] == ':' {
					if end := strings.IndexByte(pattern[i+2:], ']'); end > 0 && pattern[i+2+end-1] == ':' {
						if classState == classAfterDash {
							return "", false, false
						}
						posixBody, ok := posixCharClass(pattern[i+2 : i+2+end-1])
						if !ok {
							return "", false, false
						}
						re = append(re, posixBody...)
						classState = classStartState
						size = 2 + end + 1
						continue
					}
				}
				re = append(re, `\[`...)
				advanceClassChar()
				continue
			}
			inClass = true
			classStart = i
			reClassStart = len(re)
			classState = classStartState
			re = append(re, '[')

		case ']':
			// A right bracket loses its special meaning and represents itself
			// when it occurs first in a bracket expression (or first after
			// negation under POSIX/Git rules). -- POSIX.2 2.8.3.2
			if i == classStart+1 || !inClass || (rejectMalformedClass && string(re[reClassStart:]) == "[^") {
				re = append(re, `\]`...)
				escaping = false
				if inClass {
					advanceClassChar()
				}
				continue
			}
			// A class naming nothing, `[!]` or `[^]`, is syntax JavaScript
			// alone reads, and it matches any one character. Spell that out:
			// a regexp character class cannot be empty, so the fallback below
			// would otherwise read the whole thing as a literal.
			if string(re[reClassStart:]) == "[^" {
				re = append(re[:reClassStart], anyChar...)
				hasMagic = true
				inClass = false
				continue
			}
			// Handle the case where we left a class open: `[z-a]` is valid and
			// equivalent to `\[z-a\]`. Split where the last `[` was and re-walk
			// the contents so any character that was passed through as-is gets
			// translated.
			//
			// What decides that is whether the class compiles as an ECMAScript
			// regexp. regexp2 follows .NET character-class syntax, which
			// accepts and rejects a different set of classes. When rejecting
			// malformed classes for Git globs, validate the translated class so
			// `[!- ]` is checked as `[^- ]` rather than a descending `!- ` range.
			classToValidate := pattern[classStart : i+1]
			if rejectMalformedClass {
				classToValidate = string(re[reClassStart:]) + "]"
			}
			if !isValidJSClass(classToValidate) {
				if rejectMalformedClass {
					return "", false, false
				}
				class := pattern[classStart+1 : i]
				source, sourceMagic, _ := m.parseSource(class, true, allowDots, allowEmpty, false)
				re = append(re[:reClassStart], `\[`...)
				re = append(re, source...)
				re = append(re, `\]`...)
				hasMagic = hasMagic || sourceMagic
				inClass = false
				continue
			}
			// finish up the class.
			hasMagic = true
			inClass = false
			if m.options.NoCase {
				closed := esregexp.CaseCloseClass(string(re[reClassStart+1:]), false)
				re = append(re[:reClassStart+1], closed...)
			}
			re = append(re, ']')

		default:
			// swallow any state character that wasn't consumed
			clearStateChar()
			wasEscaping := escaping
			if escaping {
				escaping = false
			} else if strings.ContainsRune(reSpecials, c) && (c != '^' || !inClass) {
				re = append(re, '\\')
			}
			if inClass && rejectMalformedClass {
				if c == '-' && !wasEscaping {
					switch classState {
					case classAfterChar:
						re = append(re, '-')
						classState = classAfterDash
					case classAfterDash:
						re = append(re, `\x2d`...)
						classState = classStartState
					default:
						re = append(re, `\x2d`...)
						classState = classAfterChar
					}
					continue
				}
				if c != '^' || wasEscaping || i != classStart+1 {
					advanceClassChar()
				}
			}
			// A character class is widened as a whole once it closes, so only
			// a literal standing on its own is widened here.
			// minimatch builds `new RegExp(re, "i")`, with no `u`, so the
			// comparison is the one that never crosses into ASCII.
			if c > 0xFFFF {
				// minimatch compiles without `u`: even inside a class these
				// are two separate units, and neither participates in case
				// folding. Emit escapes before closing or widening the class.
				high, low := utf16.EncodeRune(c)
				re = appendCodeUnitEscape(re, high)
				re = appendCodeUnitEscape(re, low)
				continue
			}
			if c >= 0xD800 && c <= 0xDFFF {
				re = appendCodeUnitEscape(re, c)
				continue
			}
			if m.options.NoCase && !inClass {
				if class, widened := esregexp.CaseClass(c, false); widened {
					re = append(re, class...)
					continue
				}
			}
			re = utf8.AppendRune(re, c)
		}
	}

	// Handle the case where we left a class open: `[abc` is valid and
	// equivalent to `\[abc`.
	if inClass {
		if rejectMalformedClass {
			return "", false, false
		}
		class := pattern[classStart+1:]
		source, sourceMagic, _ := m.parseSource(class, true, allowDots, allowEmpty, false)
		re = append(re[:reClassStart], `\[`...)
		re = append(re, source...)
		hasMagic = hasMagic || sourceMagic
	}

	// Handle the case where we had a `+(` thing at the very end of the part,
	// whose list never closed.
	for len(patternListStack) > 0 {
		pl := patternListStack[len(patternListStack)-1]
		patternListStack = patternListStack[:len(patternListStack)-1]

		tail := escapeTailPipes(string(re[pl.reStart+len(pl.open):]))
		var opener string
		switch pl.kind {
		case '*':
			opener = star
		case '?':
			opener = qmark
		default:
			opener = `\` + string(pl.kind)
		}

		hasMagic = true
		re = append(re[:pl.reStart], opener...)
		re = append(re, `\(`...)
		re = append(re, tail...)
	}

	// handle trailing things that only matter at the very end.
	clearStateChar()
	if escaping {
		// trailing backslash
		re = append(re, `\\`...)
	}

	// Only apply the no-dot start if the source starts with something that
	// could conceivably capture a period.
	addPatternStart := false
	if len(re) > 0 {
		switch re[0] {
		case '.', '[', '(':
			addPatternStart = true
		}
	}

	res := string(re)

	// Work around the lack of negative lookbehind: a pattern like
	// `*.!(x).!(y|z)` has to keep a name like `a.xyz.yz` from matching, so the
	// first negative lookahead has to look all the way to the end.
	for n := len(negativeLists) - 1; n >= 0; n-- {
		nl := negativeLists[n]

		before := jsSlice(res, 0, nl.reStart)
		first := jsSlice(res, nl.reStart, nl.reEnd-8)
		last := jsSlice(res, nl.reEnd-8, nl.reEnd)
		after := jsSlice(res, nl.reEnd, len(res))

		last += after

		// Handle nested lists such as `*(*.js|!(*.json))`, where an open paren
		// means the `)` does not belong to the part considered "after" the
		// negated section.
		for openParens := strings.Count(before, "("); openParens > 0; openParens-- {
			after = dropFirstCloseParen(after)
		}

		dollar := ""
		if after == "" && !isSub {
			dollar = "$"
		}
		res = before + first + after + dollar + last
	}

	// A non-empty source has to be kept from matching an empty path part, so
	// that `a/*` does not match `a/`.
	if !allowEmpty && res != "" && hasMagic {
		res = "(?=" + nonTerminator + ")" + res
	}

	if addPatternStart && patternStart != "" {
		res = patternStart + res
	}

	return res, hasMagic, true
}

type classParseState uint8

const (
	// classStartState marks the start of a bracket class, the position after a
	// completed range, or the position after a POSIX class: `-` is literal here.
	classStartState classParseState = iota
	// classAfterChar marks the position after a single class member: an
	// unescaped `-` starts a range.
	classAfterChar
	// classAfterDash marks the position after a range `-`: the next member
	// completes the range and cannot be a POSIX class.
	classAfterDash
)

// cspell:words alnum cntrl xdigit

// posixCharClass maps Git's 12 ASCII POSIX character classes to their
// equivalent character-class bodies.
func posixCharClass(name string) (string, bool) {
	switch name {
	case "alnum":
		return `0-9A-Za-z`, true
	case "alpha":
		return `A-Za-z`, true
	case "blank":
		return `\t `, true
	case "cntrl":
		return `\x00-\x1f\x7f`, true
	case "digit":
		return `0-9`, true
	case "graph":
		return `\x21-\x7e`, true
	case "lower":
		return `a-z`, true
	case "print":
		return `\x20-\x7e`, true
	case "punct":
		return `\x21-\x2f\x3a-\x40\x5b-\x60\x7b-\x7e`, true
	case "space":
		return `\t\n\r `, true
	case "upper":
		return `A-Z`, true
	case "xdigit":
		return `0-9A-Fa-f`, true
	default:
		return "", false
	}
}

func appendCodeUnitEscape(dst []byte, unit rune) []byte {
	const hex = "0123456789abcdef"
	return append(dst,
		'\\', 'u',
		hex[(unit>>12)&0xF],
		hex[(unit>>8)&0xF],
		hex[(unit>>4)&0xF],
		hex[unit&0xF],
	)
}

func codeUnitEscape(unit rune) string {
	var buf [6]byte
	return string(appendCodeUnitEscape(buf[:0], unit))
}

// isValidJSClass asks the ECMAScript scanner whether class is a complete
// character class. minimatch uses the RegExp constructor for this check; the
// scanner accepts a literal instead, so delimiters and raw line terminators
// are escaped without changing the pattern the regexp parser sees.
func isValidJSClass(class string) bool {
	var literal strings.Builder
	literal.Grow(len(class) + 2)
	literal.WriteByte('/')
	backslashes := 0
	for i := 0; i < len(class); {
		r, size := ecmascript.DecodeStringRune(class[i:])
		i += size
		if r >= 0xD800 && r <= 0xDFFF {
			escaped := codeUnitEscape(r)
			if backslashes%2 != 0 {
				escaped = escaped[1:]
			}
			literal.WriteString(escaped)
			backslashes = 0
			continue
		}
		switch r {
		case '\\':
			literal.WriteRune(r)
			backslashes++
			continue
		case '/':
			if backslashes%2 == 0 {
				literal.WriteByte('\\')
			}
			literal.WriteRune(r)
		case '\n':
			if backslashes%2 == 0 {
				literal.WriteByte('\\')
			}
			literal.WriteByte('n')
		case '\r':
			if backslashes%2 == 0 {
				literal.WriteByte('\\')
			}
			literal.WriteByte('r')
		case '\u2028':
			if backslashes%2 == 0 {
				literal.WriteByte('\\')
			}
			literal.WriteString("u2028")
		case '\u2029':
			if backslashes%2 == 0 {
				literal.WriteByte('\\')
			}
			literal.WriteString("u2029")
		default:
			literal.WriteRune(r)
		}
		backslashes = 0
	}
	literal.WriteByte('/')
	return ecmascript.IsValidRegexLiteral(literal.String())
}

// Match reports whether path matches the compiled pattern.
func (m *Matcher) Match(path string) bool {
	if m.invalid || m.comment {
		return false
	}
	if m.empty {
		return path == ""
	}
	if m.options.Partial && path == "/" {
		return true
	}

	var partsBuf [64]string
	parts := splitSlashesInto(path, partsBuf[:0])

	// the basename is the last non-empty part
	basename := ""
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			basename = parts[i]
			break
		}
	}

	var baseBuf [1]string
	// Just one of the pattern rows needs to match. If negating, one match
	// means we have failed. Either way, return on the first hit.
	for _, row := range m.set {
		file := parts
		if m.options.MatchBase && len(row) == 1 {
			baseBuf[0] = basename
			file = baseBuf[:]
		}
		if m.matchOne(file, row) {
			if m.options.FlipNegate {
				return true
			}
			return !m.negate
		}
	}

	// No hits. That is success for a negated pattern, failure otherwise.
	if m.options.FlipNegate {
		return false
	}
	return m.negate
}

func (m *Matcher) matchOne(file []string, row []patternPart) bool {
	if m.options.Partial {
		for firstGlobStar, part := range row {
			if part.globstar {
				return m.matchPartialGlobStar(file, row, firstGlobStar)
			}
		}
	}
	return m.matchOneFrom(file, row, 0, 0, nil)
}

// partialGlobStarSection is a run of ordinary pattern parts between two
// `**` tokens. after is the last file offset where minimatch 3.1.5 tries that
// run before accepting the file as a viable prefix.
type partialGlobStarSection struct {
	parts []patternPart
	after int
}

// matchPartialGlobStar follows minimatch 3.1.5's separate partial-mode
// globstar algorithm. Its cutoffs are deliberately not the same as an exact
// recursive globstar match: once too little of the current file remains to
// place a later section, it accepts the file as a prefix without inspecting
// every remaining part.
func (m *Matcher) matchPartialGlobStar(file []string, row []patternPart, firstGlobStar int) bool {
	if !matchPartialPartsAt(file, row[:firstGlobStar], 0) {
		return false
	}
	fileIndex := firstGlobStar
	body := row[firstGlobStar+1:]
	if len(body) == 0 {
		for index := fileIndex; index < len(file); index++ {
			if m.isDotPart(file[index]) {
				return false
			}
		}
		return true
	}

	sections := []partialGlobStarSection{{}}
	nonGlobStarParts := 0
	nonGlobStarSums := []int{0}
	for _, part := range body {
		if part.globstar {
			nonGlobStarSums = append(nonGlobStarSums, nonGlobStarParts)
			sections = append(sections, partialGlobStarSection{})
			continue
		}
		last := len(sections) - 1
		sections[last].parts = append(sections[last].parts, part)
		nonGlobStarParts++
	}
	for sectionIndex, sumIndex := 0, len(nonGlobStarSums)-1; sectionIndex < len(sections); sectionIndex, sumIndex = sectionIndex+1, sumIndex-1 {
		sections[sectionIndex].after = len(file) - (nonGlobStarSums[sumIndex] + len(sections[sectionIndex].parts))
	}

	failed := make(map[[2]int]struct{})
	return m.matchPartialGlobStarSections(file, sections, fileIndex, 0, failed)
}

func (m *Matcher) matchPartialGlobStarSections(
	file []string,
	sections []partialGlobStarSection,
	fileIndex, sectionIndex int,
	failed map[[2]int]struct{},
) bool {
	state := [2]int{fileIndex, sectionIndex}
	if _, found := failed[state]; found {
		return false
	}
	if sectionIndex == len(sections) {
		sawPart := false
		for ; fileIndex < len(file); fileIndex++ {
			sawPart = true
			if m.isDotPart(file[fileIndex]) {
				failed[state] = struct{}{}
				return false
			}
		}
		if !sawPart {
			failed[state] = struct{}{}
		}
		return sawPart
	}

	section := sections[sectionIndex]
	for fileIndex <= section.after {
		if matchPartialPartsAt(file, section.parts, fileIndex) &&
			m.matchPartialGlobStarSections(file, sections, fileIndex+len(section.parts), sectionIndex+1, failed) {
			return true
		}
		if fileIndex >= len(file) {
			// minimatch 3.1.5 throws in this branch without dot matching. A
			// user option must not crash the linter, so treat that failure as
			// no match. With dot matching enabled, upstream advances safely.
			if m.options.Dot {
				fileIndex++
				continue
			}
			failed[state] = struct{}{}
			return false
		}
		if m.isDotPart(file[fileIndex]) {
			failed[state] = struct{}{}
			return false
		}
		fileIndex++
	}
	return true
}

// matchPartialPartsAt mirrors the bounded slice minimatch hands its ordinary
// matcher while placing one section. Running out of file is success in partial
// mode.
func matchPartialPartsAt(file []string, parts []patternPart, fileIndex int) bool {
	if fileIndex > len(file) {
		return false
	}
	for partIndex, part := range parts {
		index := fileIndex + partIndex
		if index >= len(file) {
			return true
		}
		if part.globstar || !part.match(file[index]) {
			return false
		}
	}
	return true
}

// matchOneFrom matches the parts of a path from fi on against the parts of one
// pattern row from pi on.
//
// Every recursion resumes at some pair of those two offsets and reads nothing
// else, so a pair that has already failed cannot succeed a second time: failed
// records the pairs that did, which is what keeps a pattern carrying several
// `**` from exploring exponentially many ways to divide the path between them.
// It is allocated only once a `**` actually has something to backtrack over.
func (m *Matcher) matchOneFrom(file []string, row []patternPart, fi int, pi int, failed []bool) bool {
	fl, pl := len(file), len(row)

	for ; fi < fl && pi < pl; fi, pi = fi+1, pi+1 {
		part := row[pi]

		if part.globstar {
			// `a/**/b/**/c` matches `a/b/x/y/z/c`, `a/x/y/z/b/c`, `a/b/c` and
			// so on: take the rest of the pattern after the `**` and see
			// whether it matches the remainder of the file. If not, the `**`
			// swallows one part and we try again.
			if pi+1 == pl {
				// A trailing `**` swallows the rest, except that it never
				// swallows `.`, `..` or, without Dot, a dot-name.
				for _, remaining := range file[fi:] {
					if m.isDotPart(remaining) {
						return false
					}
				}
				return true
			}
			if failed == nil {
				return m.matchGlobStarFrom(file, row, fi, pi)
			}
			for fr := fi; fr < fl; fr++ {
				if state := fr*(pl+1) + pi + 1; !failed[state] {
					if m.matchOneFrom(file, row, fr, pi+1, failed) {
						return true
					}
					failed[state] = true
				}
				// `.` and `..` are never swallowed, and a dot-name only when
				// explicitly asked for.
				if m.isDotPart(file[fr]) {
					return false
				}
			}
			// This path handles exact matching and partial patterns without a
			// globstar. Partial globstar patterns take the 3.1.5-specific path
			// above.
			return m.options.Partial
		}

		if !part.match(file[fi]) {
			return false
		}
	}

	switch {
	case fi == fl && pi == pl:
		// ran out of pattern and file at the same time: an exact hit.
		return true
	case fi == fl:
		// ran out of file with pattern left over.
		return m.options.Partial
	default:
		// Ran out of pattern with file left over. That is only acceptable on
		// the very last empty part of a path written with a trailing slash, so
		// that `a/*` still matches `a/b/`.
		return fi == fl-1 && file[fi] == ""
	}
}

func (m *Matcher) matchGlobStarFrom(file []string, row []patternPart, fi int, pi int) bool {
	need := len(file) * (len(row) + 1)
	var failedBuf [256]bool
	var failed []bool
	if need <= len(failedBuf) {
		failed = failedBuf[:need]
	} else {
		failed = make([]bool, need)
	}
	return m.matchOneFrom(file, row, fi, pi, failed)
}

func (m *Matcher) tryCompileAffixStar(
	pattern string,
	allowDots bool,
	allowEmpty bool,
) (patternPart, bool, bool) {
	firstStar := strings.IndexByte(pattern, '*')
	if firstStar < 0 {
		return patternPart{}, false, false
	}
	specialChars := "/?[]\\!+@()|\r\n"
	if m.options.NoExt && allowEmpty {
		specialChars = "/?[]\\"
	}
	if strings.ContainsAny(pattern, specialChars) {
		return patternPart{}, false, false
	}
	pureASCII := isPureASCII(pattern)
	if m.options.NoCase && !pureASCII {
		return patternPart{}, false, false
	}
	if !pureASCII && (!utf8.ValidString(pattern) || strings.ContainsRune(pattern, utf8.RuneError)) {
		return patternPart{}, false, false
	}

	affix := &affixStar{
		asciiNoCase: m.options.NoCase,
		allowEmpty:  allowEmpty,
		pureASCII:   pureASCII,
		prefix:      pattern[:firstStar],
	}
	if !allowDots && pattern[0] != '.' {
		if m.options.Dot {
			affix.noDotDirs = true
		} else {
			affix.noDotPrefix = true
		}
	}

	pos := firstStar + 1
	for pos < len(pattern) && pattern[pos] == '*' {
		pos++
	}
	rem := pattern[pos:]
	for len(rem) > 0 {
		nextStar := strings.IndexByte(rem, '*')
		if nextStar < 0 {
			affix.suffix = rem
			break
		}
		mid := rem[:nextStar]
		afterStars := nextStar + 1
		for afterStars < len(rem) && rem[afterStars] == '*' {
			afterStars++
		}
		affix.middles = append(affix.middles, mid)
		rem = rem[afterStars:]
	}

	affix.minLen = len(affix.prefix) + len(affix.suffix)
	for _, mid := range affix.middles {
		affix.minLen += len(mid)
	}
	if m.options.NoCase {
		affix.prefix = toASCIIUpper(affix.prefix)
		affix.suffix = toASCIIUpper(affix.suffix)
		for i, mid := range affix.middles {
			affix.middles[i] = toASCIIUpper(mid)
		}
	}
	return patternPart{
		re:    affixStarPlaceholder,
		affix: affix,
	}, true, true
}

// regexSource lazily synthesizes the unanchored regexp source equivalent to
// parseSource for this affixStar part, used only by MakeRe. Under NoExt: true,
// consecutive `*` runs are coalesced into a single equivalent `[^/]*?`.
func (a *affixStar) regexSource() string {
	buf := make([]byte, 0, a.minLen+(len(a.middles)+1)*len(star)+32)
	writeLit := func(s string) {
		for _, c := range s {
			if c > 0xFFFF {
				high, low := utf16.EncodeRune(c)
				buf = appendCodeUnitEscape(buf, high)
				buf = appendCodeUnitEscape(buf, low)
				continue
			}
			if c < utf8.RuneSelf && (c == '|' || strings.IndexByte(reSpecials, byte(c)) >= 0) {
				buf = append(buf, '\\', byte(c))
				continue
			}
			if a.asciiNoCase {
				if class, widened := esregexp.CaseClass(c, false); widened {
					buf = append(buf, class...)
					continue
				}
			}
			buf = utf8.AppendRune(buf, c)
		}
	}

	writeLit(a.prefix)
	buf = append(buf, star...)
	for _, mid := range a.middles {
		writeLit(mid)
		buf = append(buf, star...)
	}
	writeLit(a.suffix)

	addPatternStart := len(buf) > 0 && (buf[0] == '.' || buf[0] == '[' || buf[0] == '(')
	res := string(buf)
	if !a.allowEmpty && res != "" {
		res = "(?=" + nonTerminator + ")" + res
	}
	if addPatternStart {
		if a.noDotPrefix {
			res = `(?!\.)` + res
		} else if a.noDotDirs {
			res = `(?!(?:^|/)\.{1,2}(?:$|/))` + res
		}
	}
	return res
}

func (a *affixStar) match(name string) bool {
	if !a.allowEmpty {
		if len(name) == 0 || name[0] == '\n' || name[0] == '\r' {
			return false
		}
		if name[0] == 0xE2 && len(name) >= 3 && name[1] == 0x80 && (name[2] == 0xA8 || name[2] == 0xA9) {
			return false
		}
	}
	if a.noDotPrefix {
		if len(name) > 0 && name[0] == '.' {
			return false
		}
	} else if a.noDotDirs {
		if name == "." || name == ".." {
			return false
		}
	}
	if !a.pureASCII && strings.IndexByte(name, 0xED) >= 0 {
		name = ecmascript.CombineSurrogatePairs(name)
	}
	if len(name) < a.minLen {
		return false
	}
	if a.asciiNoCase {
		if !asciiHasPrefixUpper(name, a.prefix) || !asciiHasSuffixUpper(name, a.suffix) {
			return false
		}
		if len(a.middles) > 0 {
			rest := name[len(a.prefix) : len(name)-len(a.suffix)]
			for _, mid := range a.middles {
				idx := asciiIndexUpper(rest, mid)
				if idx < 0 {
					return false
				}
				rest = rest[idx+len(mid):]
			}
		}
		return true
	}
	if !strings.HasPrefix(name, a.prefix) || !strings.HasSuffix(name, a.suffix) {
		return false
	}
	if len(a.middles) > 0 {
		rest := name[len(a.prefix) : len(name)-len(a.suffix)]
		for _, mid := range a.middles {
			idx := strings.Index(rest, mid)
			if idx < 0 {
				return false
			}
			rest = rest[idx+len(mid):]
		}
	}
	return true
}

func asciiUpperByte(b byte) byte {
	if b >= 'a' && b <= 'z' {
		return b - ('a' - 'A')
	}
	return b
}

func toASCIIUpper(s string) string {
	hasLower := false
	for i := range len(s) {
		if s[i] >= 'a' && s[i] <= 'z' {
			hasLower = true
			break
		}
	}
	if !hasLower {
		return s
	}
	buf := make([]byte, len(s))
	for i := range len(s) {
		buf[i] = asciiUpperByte(s[i])
	}
	return string(buf)
}

func asciiHasPrefixUpper(s, upperPrefix string) bool {
	if len(s) < len(upperPrefix) {
		return false
	}
	for i := range len(upperPrefix) {
		if asciiUpperByte(s[i]) != upperPrefix[i] {
			return false
		}
	}
	return true
}

func asciiHasSuffixUpper(s, upperSuffix string) bool {
	offset := len(s) - len(upperSuffix)
	if offset < 0 {
		return false
	}
	for i := range len(upperSuffix) {
		if asciiUpperByte(s[offset+i]) != upperSuffix[i] {
			return false
		}
	}
	return true
}

func asciiIndexUpper(s, upperNeedle string) int {
	n := len(upperNeedle)
	if n == 0 {
		return 0
	}
	if len(s) < n {
		return -1
	}
	first := upperNeedle[0]
	limit := len(s) - n
	if first < 'A' || first > 'Z' {
		for i := 0; i <= limit; {
			idx := strings.IndexByte(s[i:limit+1], first)
			if idx < 0 {
				return -1
			}
			pos := i + idx
			if asciiHasPrefixUpper(s[pos+1:], upperNeedle[1:]) {
				return pos
			}
			i = pos + 1
		}
		return -1
	}
	lower := first + ('a' - 'A')
	for i := 0; i <= limit; i++ {
		if c := s[i]; c == first || c == lower {
			if asciiHasPrefixUpper(s[i+1:], upperNeedle[1:]) {
				return i
			}
		}
	}
	return -1
}

func (p patternPart) match(name string) bool {
	if p.matchAny {
		return true
	}
	if p.matchNonEmpty {
		return name != ""
	}
	if p.affix != nil {
		return p.affix.match(name)
	}
	if p.asciiNoCase {
		if name == p.literal {
			return true
		}
		// Non-Unicode JS /i never folds a non-ASCII character into ASCII.
		if len(name) != len(p.literal) {
			return false
		}
		for i := range len(name) {
			if asciiUpperByte(name[i]) != asciiUpperByte(p.literal[i]) {
				return false
			}
		}
		return true
	}
	if p.re == nil {
		// A part without wildcards has to match exactly.
		return name == p.literal || (strings.IndexByte(name, 0xED) >= 0 && ecmascript.CombineSurrogatePairs(name) == p.literal)
	}
	matched, err := p.re.MatchRunes(ecmascript.StringCodeUnitRunes(name))
	return err == nil && matched
}

func (m *Matcher) isDotPart(part string) bool {
	return part == "." || part == ".." || (!m.options.Dot && strings.HasPrefix(part, "."))
}

// splitSlashes splits a path on runs of `/`, the way minimatch's `/\/+/` does.
func splitSlashes(path string) []string {
	return splitSlashesInto(path, nil)
}

func splitSlashesInto(path string, parts []string) []string {
	start := 0
	for {
		slash := strings.IndexByte(path[start:], '/')
		if slash < 0 {
			return append(parts, path[start:])
		}
		end := start + slash
		parts = append(parts, path[start:end])
		end++
		for end < len(path) && path[end] == '/' {
			end++
		}
		start = end
	}
}

// globUnescape drops the backslashes a pattern used to escape a character, so
// a part without wildcards compares against a name as written.
func globUnescape(pattern string) string {
	var unescaped strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			i++
		}
		unescaped.WriteByte(pattern[i])
	}
	return unescaped.String()
}

// escapeTailPipes escapes every `|` that an unclosed extended glob list left
// behind, doubling the backslashes in front of it. Doubling an even run of
// backslashes is what keeps the one backslash that escapes the `|` from being
// read as escaping a backslash.
func escapeTailPipes(tail string) string {
	var escaped strings.Builder
	for i := 0; i < len(tail); {
		start := i
		for i < len(tail) && tail[i] == '\\' {
			i++
		}
		if i < len(tail) && tail[i] == '|' {
			backslashes := i - start
			escaped.WriteString(strings.Repeat(`\`, (backslashes-backslashes%2)*2))
			escaped.WriteString(`\|`)
			i++
			continue
		}
		escaped.WriteString(tail[start:i])
		if i < len(tail) {
			escaped.WriteByte(tail[i])
			i++
		}
	}
	return escaped.String()
}

// jsSlice takes a substring the way JavaScript's String.prototype.slice does,
// clamping an offset that runs past the end instead of failing. Rewriting an
// unclosed extended glob list shortens the source after a negated list already
// recorded where it ended, so those offsets can point past the end.
func jsSlice(source string, start int, end int) string {
	start = min(max(start, 0), len(source))
	end = min(max(end, start), len(source))
	return source[start:end]
}

// dropFirstCloseParen removes the first `)` and any quantifier bound to it.
func dropFirstCloseParen(source string) string {
	index := strings.IndexByte(source, ')')
	if index < 0 {
		return source
	}
	end := index + 1
	if end < len(source) && strings.IndexByte("+*?", source[end]) >= 0 {
		end++
	}
	return source[:index] + source[end:]
}
