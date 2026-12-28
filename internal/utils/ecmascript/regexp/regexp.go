// Package regexp compiles a JavaScript regexp the way JavaScript reads it.
// Import it as esregexp, so the standard library's regexp keeps its own name.
//
// A rule ported from ESLint is handed patterns its users wrote as JavaScript
// regexps, in rule options and in `new RegExp` calls in the source under lint.
// Neither Go engine answers about those the way JavaScript does:
//
//   - The standard library's regexp is RE2, which has no lookahead, no
//     lookbehind and no backreferences. A pattern using any of them does not
//     compile at all, and a rule that shrugs off the compile error silently
//     drops whatever option it came from.
//   - regexp2 backtracks and so takes the syntax, and its ECMAScript mode gets
//     most of the semantics right. What it still reads differently:
//     a `.` matches U+2028 and U+2029; `^` and `$` under `m` break on `\n`
//     alone where JavaScript breaks on all four line terminators; ignoring
//     case folds by Unicode's rules rather than JavaScript's; `\b` is drawn
//     over .NET's Unicode word set where ECMAScript keeps it to ASCII; an
//     escape .NET reads for itself — `\A`, `\a`, `\e` — is a plain character
//     to JavaScript, and one .NET does not know at all makes it refuse a
//     pattern JavaScript accepts; and `y` says where a match may start, which
//     regexp2 has no flag for.
//
// This package takes the second one and closes every one of those gaps by
// rewriting the pattern before handing it over. It also bounds how long a
// match may run: a backtracking engine on a pattern a user wrote is a way to
// hang the linter, and a match that overruns is reported as no match.
//
// The following are deliberately not covered:
//
//   - The `v` flag's set syntax, which Compile refuses outright.
//   - Duplicate named groups across alternatives, which Compile refuses:
//     regexp2 merges their capture slots instead of numbering them separately.
//   - Non-Unicode matching of supplementary characters and lone surrogates.
//     The RegExp matcher still reads Go code points; Test and ReplaceFirst
//     share that behavior. Glob matching adapts its own input to UTF-16 units.
//   - Comparing a backreference, or a `\p{…}` property escape, without regard
//     to case. JavaScript compares a backreference by the same canonicalization
//     it compares a literal by, and draws a property escape from Unicode's own
//     tables; a rewritten pattern can spell neither, so a pattern using one
//     under `i` falls back to regexp2's own case-insensitivity, which is close.
//     `\P{…}` under `i` is where it is furthest off: JavaScript asks whether
//     any character comparing equal to this one is outside the property, and
//     regexp2 asks only about the one at hand. The fallback belongs to the
//     whole pattern, so a `(?i:…)` group in a pattern that does not itself
//     carry `i` has none to make, and compares both exactly.
//   - Exhaustive syntax validation under `u`. The `u` flag makes JavaScript
//     reject constructs it otherwise tolerates — a bare `]` outside a class is
//     the usual one — and those still compile here instead of being refused.
package regexp

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dlclark/regexp2"
)

// MatchTimeout bounds how long one subject may spend in one pattern. A pattern
// written by a user can backtrack exponentially — `(a|aa)+$` against a long
// run of `a` is the shape of it — and a linter that hangs on a config typo is
// worse than one that answers no. A pattern that matches settles in
// microseconds, so a match still running after this has found nothing.
const MatchTimeout = time.Second

// ErrUnsupportedFlag is returned for a flag this package does not implement.
var ErrUnsupportedFlag = errors.New("unsupported regexp flag")

// ErrUnsupportedSyntax is returned for invalid or unsupported JavaScript syntax.
var ErrUnsupportedSyntax = errors.New("unsupported regexp syntax")

// RegExp is a compiled JavaScript regexp.
type RegExp struct {
	pattern *compiledPattern
	// Unwrap gives this handle a private backend whose mutations must persist.
	unwrapped atomic.Pointer[regexp2.Regexp]
}

const (
	maxRetainedBackends = 16
	// maxRetainedBackendSubjectLen bounds the subject size for which a
	// borrowed regexp2 backend is returned to the pool. regexp2 retains grown
	// backtracking and capture buffers on its internal runner for the lifetime
	// of the backend, so discarding backends after large inputs or errors lets
	// GC reclaim those buffers.
	maxRetainedBackendSubjectLen = 64 * 1024
)

var (
	slotHintSeq  atomic.Uint32
	slotHintPool sync.Pool
	slotHints    = [maxRetainedBackends]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
)

func perPSlotHint() int {
	if hp, ok := slotHintPool.Get().(*int); ok {
		hint := *hp
		slotHintPool.Put(hp)
		return hint
	}
	idx := int((slotHintSeq.Add(1) - 1) % maxRetainedBackends)
	slotHintPool.Put(&slotHints[idx])
	return idx
}

type paddedBackendSlot struct {
	re atomic.Pointer[regexp2.Regexp]
	// Pad to 128 bytes to avoid cross-core false sharing on both 64-byte and
	// 128-byte cache-line architectures.
	_ [120]byte
}

type extraBackendSlots struct {
	slots [maxRetainedBackends]paddedBackendSlot
}

// backendPool keeps a small bounded number of compiled regexp2 backends in
// non-GC-cleared atomic slots so Go GC cycles do not discard compiled bytecode
// on active patterns. Single-threaded patterns stay in slot0; concurrent demand
// lazily allocates cache-line-padded slots up to limit and overflows to sync.Pool.
type backendPool struct {
	slot0    atomic.Pointer[regexp2.Regexp]
	extra    atomic.Pointer[extraBackendSlots]
	limit    int
	overflow sync.Pool
}

func newBackendPool() backendPool {
	return backendPool{limit: min(max(runtime.GOMAXPROCS(0), 1), maxRetainedBackends)}
}

func (p *backendPool) get() (*regexp2.Regexp, int) {
	extra := p.extra.Load()
	if extra == nil {
		if p.slot0.Load() != nil {
			if re := p.slot0.Swap(nil); re != nil {
				return re, -1
			}
		}
		if p.limit > 1 {
			candidate := &extraBackendSlots{}
			if p.extra.CompareAndSwap(nil, candidate) {
				extra = candidate
			} else {
				extra = p.extra.Load()
			}
		} else {
			re, _ := p.overflow.Get().(*regexp2.Regexp)
			return re, -1
		}
	}

	hint := perPSlotHint() % p.limit
	if extra.slots[hint].re.Load() != nil {
		if re := extra.slots[hint].re.Swap(nil); re != nil {
			return re, hint
		}
	}
	if re, _ := p.overflow.Get().(*regexp2.Regexp); re != nil {
		return re, hint
	}
	if p.slot0.Load() != nil {
		if re := p.slot0.Swap(nil); re != nil {
			return re, hint
		}
	}
	for offset := 1; offset < p.limit; offset++ {
		idx := (hint + offset) % p.limit
		if extra.slots[idx].re.Load() != nil {
			if re := extra.slots[idx].re.Swap(nil); re != nil {
				return re, hint
			}
		}
	}
	return nil, hint
}

func (p *backendPool) put(re *regexp2.Regexp, hint int) {
	if re == nil {
		return
	}
	extra := p.extra.Load()
	if extra == nil {
		if p.slot0.Load() == nil && p.slot0.CompareAndSwap(nil, re) {
			return
		}
		if p.limit > 1 {
			candidate := &extraBackendSlots{}
			if p.extra.CompareAndSwap(nil, candidate) {
				extra = candidate
			} else {
				extra = p.extra.Load()
			}
		} else {
			p.overflow.Put(re)
			return
		}
	}
	if hint < 0 || hint >= p.limit {
		hint = perPSlotHint() % p.limit
	}
	if extra.slots[hint].re.Load() == nil && extra.slots[hint].re.CompareAndSwap(nil, re) {
		return
	}
	p.overflow.Put(re)
}

type compiledPattern struct {
	key          patternKey
	rewritten    string
	options      regexp2.RegexOptions
	captures     captureLayout
	backends     backendPool
	rebuildCount atomic.Int64
}

type flagSet struct {
	ignoreCase bool
	multiline  bool
	dotAll     bool
	unicode    bool
	sticky     bool
}

// parseFlags reads a JavaScript flag string. `g` and `d` say how a match is
// driven rather than what matches, so they are accepted and ignored. `y` does
// change what matches and is kept.
func parseFlags(flags string) (flagSet, error) {
	const (
		flagIgnoreCase uint8 = 1 << iota
		flagMultiline
		flagDotAll
		flagUnicode
		flagSticky
		flagGlobal
		flagIndices
	)
	var set flagSet
	var seen uint8
	for _, flag := range flags {
		var bit uint8
		switch flag {
		case 'i':
			bit = flagIgnoreCase
			set.ignoreCase = true
		case 'm':
			bit = flagMultiline
			set.multiline = true
		case 's':
			bit = flagDotAll
			set.dotAll = true
		case 'u':
			bit = flagUnicode
			set.unicode = true
		case 'y':
			bit = flagSticky
			set.sticky = true
		case 'g':
			bit = flagGlobal
		case 'd':
			bit = flagIndices
		case 'v':
			return set, fmt.Errorf("%w: %q", ErrUnsupportedFlag, flag)
		default:
			return set, fmt.Errorf("%w: %q", ErrUnsupportedFlag, flag)
		}
		if seen&bit != 0 {
			return set, fmt.Errorf("%w: %q given twice", ErrUnsupportedFlag, flag)
		}
		seen |= bit
	}
	return set, nil
}

// Compile compiles source under the given JavaScript flags, as
// `new RegExp(source, flags)` would. Pass "" for no flags.
func Compile(source string, flags string) (*RegExp, error) {
	pattern, err := patterns.compile(patternKey{source: source, flags: flags})
	if err != nil {
		return nil, err
	}
	return &RegExp{pattern: pattern}, nil
}

// Validate reports whether source compiles under the given JavaScript flags,
// matching Compile's error behavior without consulting or populating the
// shared pattern cache. Use it for validation-only checks on source patterns
// so they neither contend on the cache mutex nor evict reused rule patterns.
func Validate(source string, flags string) error {
	_, _, _, _, err := compileBackend(source, flags)
	return err
}

func compilePattern(key patternKey) (*compiledPattern, error) {
	rewritten, options, captures, re, err := compileBackend(key.source, key.flags)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = MatchTimeout
	pattern := &compiledPattern{
		key:       key,
		rewritten: rewritten,
		options:   options,
		captures:  captures,
		backends:  newBackendPool(),
	}
	pattern.backends.slot0.Store(re)
	return pattern, nil
}

func compileBackend(source string, flags string) (string, regexp2.RegexOptions, captureLayout, *regexp2.Regexp, error) {
	set, err := parseFlags(flags)
	if err != nil {
		return "", 0, captureLayout{}, nil, err
	}

	captures, err := parseCaptureLayout(source)
	if err != nil {
		return "", 0, captureLayout{}, nil, err
	}
	rewritten, exact, err := rewrite(source, rewriteOptions{
		multiline:  set.multiline,
		dotAll:     set.dotAll,
		ignoreCase: set.ignoreCase,
		unicode:    set.unicode,
	}, captures)
	if err != nil {
		return "", 0, captureLayout{}, nil, err
	}
	if set.sticky {
		// A sticky regexp matches only at `lastIndex`, which is 0 for one just
		// compiled and never moves here, since nothing this package exposes
		// advances it. So it anchors at the start — around the whole pattern,
		// or a top-level `|` would anchor only its first branch.
		rewritten = inputStart + `(?:` + rewritten + `)`
	}

	// Multiline, Singleline and IgnoreCase are all handled by the rewrite, so
	// regexp2 is never told about them — being told twice would undo the work.
	options := regexp2.RegexOptions(regexp2.ECMAScript)
	if set.unicode {
		options |= regexp2.Unicode
	}
	if set.ignoreCase && !exact {
		options |= regexp2.IgnoreCase
	}

	re, err := regexp2.Compile(rewritten, options)
	if err != nil {
		// regexp2 quotes back the pattern it was handed, which is the
		// rewritten one. A message naming `[Oo][Kk]` where its author wrote
		// `ok` is no help, so the source goes back in as written.
		return "", 0, captureLayout{}, nil, errors.New(strings.ReplaceAll(err.Error(), rewritten, source))
	}
	for name, index := range captures.names {
		if re.GroupNumberFromName(name) != captures.number(index) {
			// Reject backend-only capture syntax (numeric slot names or
			// balancing groups) that would invalidate the lexical mapping.
			return "", 0, captureLayout{}, nil, fmt.Errorf("%w: capture name %q", ErrUnsupportedSyntax, name)
		}
	}

	return rewritten, options, captures, re, nil
}

// MustCompile is Compile for a pattern written in this repository rather than
// read from a user, and panics rather than returning an error.
func MustCompile(source string, flags string) *RegExp {
	re, err := Compile(source, flags)
	if err != nil {
		panic(fmt.Sprintf("esregexp: cannot compile /%s/%s: %v", source, flags, err))
	}
	return re
}

// Test reports whether the regexp matches anywhere in s, as
// `RegExp.prototype.test` does.
//
// A match that overruns MatchTimeout counts as no match: the alternative is
// making every caller handle an error that only ever means "this pattern is
// pathological", and a lint rule has nothing better to do with that than skip.
func (r *RegExp) Test(s string) bool {
	matched, err := r.TestOrError(s)
	return err == nil && matched
}

// TestRunes reports whether the regexp matches anywhere in runes. Callers that
// hold WTF-8 strings with unpaired UTF-16 surrogates can decode them into runes
// first so Go's string-to-rune conversion does not replace surrogates with
// U+FFFD.
func (r *RegExp) TestRunes(runes []rune) bool {
	re, pooled, hint := r.borrow()
	if re == nil {
		return false
	}
	matched, err := re.MatchRunes(runes)
	if r.shouldRetainBackend(pooled, len(runes), err) {
		r.pattern.backends.put(re, hint)
	}
	return err == nil && matched
}

// TestOrTimeout is Test for a caller whose no answer is what produces a
// report: an allow-pattern, an ignore-pattern, a pattern a name is required to
// match. Reading a bound match as no match would turn a skipped report into a
// false positive there, so a match that overruns MatchTimeout counts as a
// match and the report is skipped.
func (r *RegExp) TestOrTimeout(s string) bool {
	matched, err := r.TestOrError(s)
	return matched || err != nil
}

// TestOrError is Test for a caller that has to tell "no match" apart from "the
// match ran into MatchTimeout", and that has somewhere other than a match to
// send the second answer.
func (r *RegExp) TestOrError(s string) (bool, error) {
	re, pooled, hint := r.borrow()
	if re == nil {
		return false, nil
	}
	matched, err := re.MatchString(s)
	if r.shouldRetainBackend(pooled, len(s), err) {
		r.pattern.backends.put(re, hint)
	}
	return matched, err
}

func (r *RegExp) shouldRetainBackend(pooled bool, subjectLen int, err error) bool {
	return pooled && err == nil && subjectLen <= maxRetainedBackendSubjectLen
}

func (r *RegExp) borrow() (*regexp2.Regexp, bool, int) {
	if r == nil || r.pattern == nil {
		return nil, false, -1
	}
	if re := r.unwrapped.Load(); re != nil {
		return re, false, -1
	}
	re, hint := r.pattern.backends.get()
	if re == nil {
		// Compile already validated this exact rewritten pattern and options.
		// Each backend owns its runner cache; concurrent matches never share it.
		r.pattern.rebuildCount.Add(1)
		re = regexp2.MustCompile(r.pattern.rewritten, r.pattern.options)
		re.MatchTimeout = MatchTimeout
	}
	return re, true, hint
}

// Source returns the pattern as it was written, the way `RegExp.prototype
// .source` does — not the rewritten form handed to regexp2.
func (r *RegExp) Source() string {
	if r.pattern == nil {
		return ""
	}
	return r.pattern.key.source
}

// Flags returns the flags as they were written.
func (r *RegExp) Flags() string {
	if r.pattern == nil {
		return ""
	}
	return r.pattern.key.flags
}

// String renders the regexp the way JavaScript writes a regexp literal.
func (r *RegExp) String() string { return "/" + r.Source() + "/" + r.Flags() }

// Unwrap returns the compiled regexp2 pattern. Both its pattern and capture
// numbering belong to the backend, not JavaScript. Use ReplaceFirst for string
// substitution; it preserves JavaScript capture numbers and dollar syntax.
// The returned backend belongs exclusively to this handle. Changes such as
// setting MatchTimeout affect subsequent operations on this handle only.
func (r *RegExp) Unwrap() *regexp2.Regexp {
	re, pooled, hint := r.borrow()
	if !pooled {
		return re
	}
	if r.unwrapped.CompareAndSwap(nil, re) {
		return re
	}
	r.pattern.backends.put(re, hint)
	return r.unwrapped.Load()
}
