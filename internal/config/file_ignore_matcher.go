package config

import (
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	minimumLiteralRun      = 8
	reusableIgnoreStackCap = 512
)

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
	if len(raw) < minimumLiteralRun || len(raw) > reusableIgnoreStackCap {
		return newFileIgnoreMatcher(ParseIgnorePatterns(raw))
	}
	var stackBuf [reusableIgnoreStackCap]IgnorePattern
	temp := stackBuf[:len(raw)]
	for i, s := range raw {
		temp[i] = ParseIgnorePattern(s)
	}
	stepCount, retained := countFileIgnoreSteps(temp)
	if stepCount == 0 {
		owned := slices.Clone(temp)
		return fileIgnoreMatcher{
			patterns: owned,
			compiled: compileIgnorePatternGlobs(owned),
		}
	}
	var compact []IgnorePattern
	if retained > 0 {
		compact = make([]IgnorePattern, 0, retained)
	}
	steps := make([]fileIgnoreStep, 0, stepCount)
	pending := 0
	for index := 0; index < len(temp); {
		if !isPositiveFileIgnoreLiteral(temp[index]) {
			index++
			continue
		}
		end := index + 1
		for end < len(temp) && isPositiveFileIgnoreLiteral(temp[end]) {
			end++
		}
		if end-index >= minimumLiteralRun {
			if pending < index {
				segStart := len(compact)
				compact = append(compact, temp[pending:index]...)
				seg := compact[segStart:len(compact):len(compact)]
				steps = append(steps, fileIgnoreStep{
					patterns: seg,
					compiled: compileIgnorePatternGlobs(seg),
				})
			}
			steps = append(steps, fileIgnoreStep{literals: buildLiteralIgnoreSet(temp[index:end])})
			pending = end
		}
		index = end
	}
	if pending < len(temp) {
		segStart := len(compact)
		compact = append(compact, temp[pending:]...)
		seg := compact[segStart:len(compact):len(compact)]
		steps = append(steps, fileIgnoreStep{
			patterns: seg,
			compiled: compileIgnorePatternGlobs(seg),
		})
	}
	return fileIgnoreMatcher{steps: steps}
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

	stepCount, retained := countFileIgnoreSteps(patterns)
	if stepCount == 0 {
		return fileIgnoreMatcher{
			patterns: patterns,
			compiled: compileIgnorePatternGlobs(patterns),
		}
	}

	// Decide once for the whole matcher whether non-literal steps share the
	// caller's backing slice or compact into one small slice so a large
	// literal-dominated backing array can be released.
	var compact []IgnorePattern
	compactNonLiterals := retained > 0 && cap(patterns) > retained*2
	if compactNonLiterals {
		compact = make([]IgnorePattern, 0, retained)
	}
	sliceSegment := func(start, end int) []IgnorePattern {
		if !compactNonLiterals {
			return patterns[start:end:end]
		}
		segStart := len(compact)
		compact = append(compact, patterns[start:end]...)
		return compact[segStart:len(compact):len(compact)]
	}

	steps := make([]fileIgnoreStep, 0, stepCount)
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
				seg := sliceSegment(pending, index)
				steps = append(steps, fileIgnoreStep{
					patterns: seg,
					compiled: compileIgnorePatternGlobs(seg),
				})
			}
			steps = append(steps, fileIgnoreStep{literals: buildLiteralIgnoreSet(patterns[index:end])})
			pending = end
		}
		index = end
	}
	if pending < len(patterns) {
		seg := sliceSegment(pending, len(patterns))
		steps = append(steps, fileIgnoreStep{
			patterns: seg,
			compiled: compileIgnorePatternGlobs(seg),
		})
	}
	return fileIgnoreMatcher{steps: steps}
}

func countFileIgnoreSteps(patterns []IgnorePattern) (stepCount int, retained int) {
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
				stepCount++
				retained += index - pending
			}
			stepCount++
			pending = end
		}
		index = end
	}
	if stepCount > 0 && pending < len(patterns) {
		stepCount++
		retained += len(patterns) - pending
	}
	return stepCount, retained
}

func buildLiteralIgnoreSet(patterns []IgnorePattern) map[string]struct{} {
	literals := make(map[string]struct{}, len(patterns))
	for _, pattern := range patterns {
		literals[pattern.Glob] = struct{}{}
	}
	return literals
}

func isPositiveFileIgnoreLiteral(pattern IgnorePattern) bool {
	if pattern.Negated || strings.ContainsAny(pattern.Glob, "*?[]{}\\") {
		return false
	}
	// The glob engine compares decoded runes. Invalid UTF-8 and the replacement
	// rune must retain that behavior instead of switching to byte equality.
	return utf8.ValidString(pattern.Glob) && !strings.ContainsRune(pattern.Glob, utf8.RuneError)
}

func (matcher *fileIgnoreMatcher) isIgnored(path *fileMatchPath) bool {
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
