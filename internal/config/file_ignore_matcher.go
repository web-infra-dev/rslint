package config

import (
	"math"
	"slices"

	"github.com/web-infra-dev/rslint/internal/config/internal/globmatch"
)

const minimumIndexedLiterals = 8

// Entry-local ignores are ordered, case-sensitive file rules. Global and Git
// ignores also have directory semantics and stay with their own matchers.
type fileIgnoreMatcher struct {
	patterns []IgnorePattern
	literals map[string]literalDecision
}

// The last exact match overrides every earlier rule. Only globs following
// that match can change the result, even when the literal is negated.
type literalDecision struct {
	nextGlob uint32
	ignored  bool
}

func newOneShotFileIgnoreMatcher(patterns []IgnorePattern) fileIgnoreMatcher {
	return fileIgnoreMatcher{patterns: patterns}
}

func newReusableFileIgnoreMatcher(raw []string) fileIgnoreMatcher {
	// The index stores a 32-bit offset into the ordered globs.
	if len(raw) < minimumIndexedLiterals || uint64(len(raw)) > math.MaxUint32 {
		patterns := ParseIgnorePatterns(raw)
		prepareIgnorePatterns(patterns)
		return fileIgnoreMatcher{patterns: patterns}
	}

	// Normalization cannot introduce glob operators. If ordinary paths alone
	// justify an index, only potential globs need temporary storage.
	ordinary := 0
	for _, s := range raw {
		if globmatch.IsLiteralPathText(s) {
			ordinary++
		}
	}
	if ordinary < minimumIndexedLiterals {
		// A small list of literals may stay in the sequential matcher.
		// Keep the entire parsed list until its final shape is known.
		ordinary = 0
	}
	// Use the same partition when merging the two sets in rule order.
	deferLiteral := func(s string) bool {
		return ordinary != 0 && (ordinary == len(raw) || globmatch.IsLiteralPathText(s))
	}
	candidates := make([]IgnorePattern, 0, len(raw)-ordinary)
	literals := ordinary
	if ordinary != len(raw) {
		for _, s := range raw {
			if deferLiteral(s) {
				continue
			}
			p := ParseIgnorePattern(s)
			p.prepare()
			candidates = append(candidates, p)
			if p.matchKind == globmatch.KindLiteral {
				literals++
			}
		}
	}
	if literals < minimumIndexedLiterals {
		return fileIgnoreMatcher{patterns: candidates}
	}

	// Reuse the candidate storage for globs. Normalization can turn a
	// potential glob such as [id]/../file.ts into an exact path.
	index := make(map[string]literalDecision, literals)
	globs := candidates[:0]
	remaining := candidates
	for _, s := range raw {
		var p IgnorePattern
		if deferLiteral(s) {
			p = ParseIgnorePattern(s)
		} else {
			p, remaining = remaining[0], remaining[1:]
			if p.matchKind != globmatch.KindLiteral {
				globs = append(globs, p)
				continue
			}
		}
		index[p.Glob] = literalDecision{nextGlob: uint32(len(globs)), ignored: !p.Negated}
	}
	// Release excess storage if it costs more than a copy. Otherwise clear
	// references left behind by in-place filtering.
	if cap(globs)-len(globs) > len(globs) {
		globs = slices.Clone(globs)
	} else {
		clear(candidates[len(globs):])
	}
	return fileIgnoreMatcher{patterns: globs, literals: index}
}

func (m *fileIgnoreMatcher) isIgnored(path *fileMatchPath) bool {
	if m.literals == nil {
		return path.isIgnored(m.patterns)
	}
	normalized, unix := path.normalizedPaths()
	// Exact keys cannot contain a backslash. A missing key starts at the
	// first glob with the default decision (not ignored).
	decision := m.literals[unix]
	return applyFileIgnorePatternsNormalized(normalized, unix, m.patterns[decision.nextGlob:], decision.ignored)
}
