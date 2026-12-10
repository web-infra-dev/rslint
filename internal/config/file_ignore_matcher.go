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

type pendingIgnoreStep struct {
	start    int
	end      int
	literals map[string]struct{}
}

func newOneShotFileIgnoreMatcher(patterns []IgnorePattern) fileIgnoreMatcher {
	return fileIgnoreMatcher{patterns: patterns}
}

func newReusableFileIgnoreMatcher(raw []string) fileIgnoreMatcher {
	if len(raw) == 0 {
		return fileIgnoreMatcher{}
	}
	if len(raw) < minimumLiteralRun {
		patterns := ParseIgnorePatterns(raw)
		return fileIgnoreMatcher{
			patterns: patterns,
			compiled: compileIgnorePatternGlobs(patterns),
		}
	}
	return buildOrderedFileIgnoreMatcher(raw, nil)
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
	return buildOrderedFileIgnoreMatcher(nil, patterns)
}

// buildOrderedFileIgnoreMatcher parses (when raw != nil) and partitions an
// ignore list of arbitrary length (>= minimumLiteralRun) in one ordered pass,
// buffering only the small window needed to form a literal run. Short lists
// return in the caller before entering this frame.
func buildOrderedFileIgnoreMatcher(raw []string, parsed []IgnorePattern) fileIgnoreMatcher {
	total := len(raw)
	if parsed != nil {
		total = len(parsed)
	}
	patternAt := func(i int) IgnorePattern {
		if parsed != nil {
			return parsed[i]
		}
		return ParseIgnorePattern(raw[i])
	}

	var (
		runBuf        [minimumLiteralRun]IgnorePattern
		retainedStack [16]IgnorePattern
		retainedHeap  []IgnorePattern
		stepsStack    [4]pendingIgnoreStep
		stepsHeap     []pendingIgnoreStep

		runLen          int
		retainedCount   int
		indexedLiterals int
		literalSteps    int
		stepCount       int
		segStart        int
	)

	appendRetained := func(p IgnorePattern) {
		if parsed != nil {
			retainedCount++
			return
		}
		if retainedHeap != nil {
			retainedHeap = append(retainedHeap, p)
		} else if retainedCount < len(retainedStack) {
			retainedStack[retainedCount] = p
		} else {
			capHint := max(total-indexedLiterals, retainedCount+1)
			retainedHeap = make([]IgnorePattern, retainedCount+1, capHint)
			copy(retainedHeap, retainedStack[:retainedCount])
			retainedHeap[retainedCount] = p
		}
		retainedCount++
	}

	appendStep := func(step pendingIgnoreStep) {
		if stepsHeap != nil {
			stepsHeap = append(stepsHeap, step)
		} else if stepCount < len(stepsStack) {
			stepsStack[stepCount] = step
		} else {
			stepsHeap = make([]pendingIgnoreStep, stepCount+1, max(stepCount*2, 8))
			copy(stepsHeap, stepsStack[:stepCount])
			stepsHeap[stepCount] = step
		}
		stepCount++
	}

	for index := 0; index < total; {
		p := patternAt(index)
		index++
		if !isPositiveFileIgnoreLiteral(p) {
			for j := range runLen {
				appendRetained(runBuf[j])
			}
			runLen = 0
			appendRetained(p)
			continue
		}

		runBuf[runLen] = p
		runLen++
		if runLen < minimumLiteralRun {
			continue
		}

		runStart := index - minimumLiteralRun
		if parsed != nil {
			if segStart < runStart {
				appendStep(pendingIgnoreStep{start: segStart, end: runStart})
			}
		} else if retainedCount > segStart {
			appendStep(pendingIgnoreStep{start: segStart, end: retainedCount})
		}
		runLen = 0
		literalSteps++

		end := index
		if parsed != nil {
			for end < total && isPositiveFileIgnoreLiteral(parsed[end]) {
				end++
			}
		} else {
			for end < total && !strings.HasPrefix(raw[end], "!") && !strings.ContainsAny(raw[end], "*?[]{}") {
				end++
			}
		}
		literals := make(map[string]struct{}, minimumLiteralRun+(end-index))
		for j := range minimumLiteralRun {
			literals[runBuf[j].Glob] = struct{}{}
		}
		indexedLiterals += minimumLiteralRun

		stopped := false
		stopIndex := 0
		var stopPattern IgnorePattern
		for index < total {
			at := index
			next := patternAt(index)
			index++
			if !isPositiveFileIgnoreLiteral(next) {
				stopped = true
				stopIndex = at
				stopPattern = next
				break
			}
			literals[next.Glob] = struct{}{}
			indexedLiterals++
		}

		appendStep(pendingIgnoreStep{literals: literals})
		if stopped {
			if parsed != nil {
				segStart = stopIndex
				appendRetained(stopPattern)
			} else {
				segStart = retainedCount
				appendRetained(stopPattern)
			}
		} else if parsed != nil {
			segStart = index
		} else {
			segStart = retainedCount
		}
	}

	if runLen > 0 {
		for j := range runLen {
			appendRetained(runBuf[j])
		}
	}

	if literalSteps == 0 {
		if parsed != nil {
			return fileIgnoreMatcher{
				patterns: parsed,
				compiled: compileIgnorePatternGlobs(parsed),
			}
		}
		var owned []IgnorePattern
		if retainedHeap != nil {
			owned = retainedHeap
		} else {
			owned = slices.Clone(retainedStack[:retainedCount])
		}
		return fileIgnoreMatcher{
			patterns: owned,
			compiled: compileIgnorePatternGlobs(owned),
		}
	}

	if parsed != nil {
		if segStart < total {
			appendStep(pendingIgnoreStep{start: segStart, end: total})
		}
	} else if retainedCount > segStart {
		appendStep(pendingIgnoreStep{start: segStart, end: retainedCount})
	}

	stepAt := func(i int) pendingIgnoreStep {
		if stepsHeap != nil {
			return stepsHeap[i]
		}
		return stepsStack[i]
	}

	steps := make([]fileIgnoreStep, stepCount)
	if parsed != nil {
		var compact []IgnorePattern
		compactNonLiterals := retainedCount > 0 && cap(parsed) > retainedCount*2
		if compactNonLiterals {
			compact = make([]IgnorePattern, 0, retainedCount)
		}
		for i := range stepCount {
			ps := stepAt(i)
			if ps.literals != nil {
				steps[i] = fileIgnoreStep{literals: ps.literals}
				continue
			}
			var seg []IgnorePattern
			if compactNonLiterals {
				start := len(compact)
				compact = append(compact, parsed[ps.start:ps.end]...)
				seg = compact[start:len(compact):len(compact)]
			} else {
				seg = parsed[ps.start:ps.end:ps.end]
			}
			steps[i] = fileIgnoreStep{
				patterns: seg,
				compiled: compileIgnorePatternGlobs(seg),
			}
		}
		return fileIgnoreMatcher{steps: steps}
	}

	var base []IgnorePattern
	if retainedCount > 0 {
		if retainedHeap == nil {
			base = slices.Clone(retainedStack[:retainedCount])
		} else if cap(retainedHeap) > retainedCount*2 {
			base = slices.Clone(retainedHeap)
		} else {
			base = retainedHeap
		}
	}
	for i := range stepCount {
		ps := stepAt(i)
		if ps.literals != nil {
			steps[i] = fileIgnoreStep{literals: ps.literals}
			continue
		}
		seg := base[ps.start:ps.end:ps.end]
		steps[i] = fileIgnoreStep{
			patterns: seg,
			compiled: compileIgnorePatternGlobs(seg),
		}
	}
	return fileIgnoreMatcher{steps: steps}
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
