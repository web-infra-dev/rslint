package config

import (
	"slices"
	"strings"
	"unicode/utf8"
)

const minimumLiteralRun = 8

// fileIgnoreMatcher is an immutable entry-local ignore list, prepared once by
// the config-target resolver. It consumes the resolver's existing path space;
// global ignores, directory blocking and Git parent semantics stay with their
// existing matchers. Patterns and indexes share the resolver's lifetime.
type fileIgnoreMatcher struct {
	patterns []IgnorePattern
	compiled []compiledGlob
	steps    []fileIgnoreStep
}

// A step retains either an ordered pattern segment or a set of consecutive
// positive literals. Negations and general globs keep their original positions.
type fileIgnoreStep struct {
	patterns []IgnorePattern
	compiled []compiledGlob
	literals map[string]struct{}
}

func newOneShotFileIgnoreMatcher(patterns []IgnorePattern) fileIgnoreMatcher {
	return fileIgnoreMatcher{patterns: patterns}
}

func newReusableFileIgnoreMatcher(raw []string) fileIgnoreMatcher {
	if len(raw) == 0 {
		return fileIgnoreMatcher{}
	}
	if len(raw) >= minimumLiteralRun {
		allNormalizedLiterals := true
		for _, s := range raw {
			if !isNormalizedLiteralIgnoreString(s) {
				allNormalizedLiterals = false
				break
			}
		}
		if allNormalizedLiterals {
			literals := make(map[string]struct{}, len(raw))
			for _, s := range raw {
				literals[s] = struct{}{}
			}
			return fileIgnoreMatcher{steps: []fileIgnoreStep{{literals: literals}}}
		}
	}
	return newFileIgnoreMatcher(ParseIgnorePatterns(raw))
}

func newFileIgnoreMatcher(patterns []IgnorePattern) fileIgnoreMatcher {
	if len(patterns) == 0 {
		return fileIgnoreMatcher{}
	}
	// Keep short lists out of map indexing while precompiling reusable globs.
	if len(patterns) < minimumLiteralRun {
		return fileIgnoreMatcher{
			patterns: patterns,
			compiled: compileIgnorePatternGlobs(patterns),
		}
	}
	for _, pattern := range patterns {
		if pattern.GitPattern || pattern.CaseInsensitive {
			return fileIgnoreMatcher{
				patterns: patterns,
				compiled: compileIgnorePatternGlobs(patterns),
			}
		}
	}
	var matcher fileIgnoreMatcher
	pending := 0
	for index := 0; index < len(patterns); {
		if !isPositiveFileIgnoreLiteral(patterns[index]) {
			index++
			continue
		}
		end := index + 1
		for end < len(patterns) && isPositiveFileIgnoreLiteral(patterns[end]) {
			end++
		}
		if end-index >= minimumLiteralRun {
			if pending < index {
				seg := detachIgnorePatternSegment(patterns, pending, index)
				matcher.steps = append(matcher.steps, fileIgnoreStep{
					patterns: seg,
					compiled: compileIgnorePatternGlobs(seg),
				})
			}
			literals := make(map[string]struct{}, end-index)
			for _, pattern := range patterns[index:end] {
				literals[pattern.Glob] = struct{}{}
			}
			matcher.steps = append(matcher.steps, fileIgnoreStep{literals: literals})
			pending = end
		}
		index = end
	}
	if len(matcher.steps) == 0 {
		return fileIgnoreMatcher{
			patterns: patterns,
			compiled: compileIgnorePatternGlobs(patterns),
		}
	}
	if pending < len(patterns) {
		seg := detachIgnorePatternSegment(patterns, pending, len(patterns))
		matcher.steps = append(matcher.steps, fileIgnoreStep{
			patterns: seg,
			compiled: compileIgnorePatternGlobs(seg),
		})
	}
	return matcher
}

func detachIgnorePatternSegment(patterns []IgnorePattern, start, end int) []IgnorePattern {
	seg := patterns[start:end]
	if cap(patterns) > len(seg)*2 {
		return slices.Clone(seg)
	}
	return seg[:len(seg):len(seg)]
}

func isNormalizedLiteralIgnoreString(s string) bool {
	if s == "" || s[0] == '!' || s[0] == '/' || strings.HasSuffix(s, "/") || strings.ContainsRune(s, ':') ||
		s == "." || s == ".." ||
		strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") ||
		strings.HasSuffix(s, "/.") || strings.HasSuffix(s, "/..") ||
		strings.Contains(s, "//") || strings.Contains(s, "/./") || strings.Contains(s, "/../") {
		return false
	}
	return isExactDoublestarLiteral(s)
}

func isPositiveFileIgnoreLiteral(pattern IgnorePattern) bool {
	if pattern.Negated || strings.ContainsAny(pattern.Glob, "*?[]{}\\") {
		return false
	}
	// The glob engine compares decoded runes. Invalid UTF-8 and the replacement
	// rune must retain that behavior instead of switching to byte equality.
	return utf8.ValidString(pattern.Glob) && !strings.ContainsRune(pattern.Glob, utf8.RuneError)
}

func (matcher fileIgnoreMatcher) isIgnored(path *fileMatchPath) bool {
	if len(matcher.steps) == 0 {
		return path.applyIgnorePatternsCompiled(matcher.patterns, matcher.compiled, false)
	}
	normalizedPath, unixPath := path.normalizedPaths()
	ignored := false
	for _, step := range matcher.steps {
		if step.literals == nil {
			ignored = applyFileIgnorePatternsNormalizedCompiled(normalizedPath, unixPath, step.patterns, step.compiled, ignored)
		} else if !ignored {
			_, ignored = step.literals[normalizedPath]
			if !ignored && unixPath != normalizedPath {
				_, ignored = step.literals[unixPath]
			}
		}
	}
	return ignored
}
