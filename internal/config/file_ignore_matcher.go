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

type cachedIgnoreParse struct {
	index int
	glob  string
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
	return buildOrderedFileIgnoreMatcher(raw)
}

// buildOrderedFileIgnoreMatcher parses and partitions a raw ignore list of
// arbitrary length (>= minimumLiteralRun) in one ordered pass, buffering only
// the small window needed to form a literal run. Short lists return in the
// caller before entering this frame.
func buildOrderedFileIgnoreMatcher(raw []string) fileIgnoreMatcher {
	total := len(raw)

	var (
		runBuf        [minimumLiteralRun]IgnorePattern
		retainedStack [16]IgnorePattern
		retainedHeap  []IgnorePattern
		stepsStack    [4]pendingIgnoreStep
		stepsHeap     []pendingIgnoreStep
		parsedQueue   []cachedIgnoreParse

		runLen        int
		retainedCount int
		literalSteps  int
		stepCount     int
		segStart      int
		parsedHead    int
	)

	// peekPositiveLiteralAt reports whether raw[at] normalizes to a positive
	// literal. Ambiguous ".." patterns that require path normalization cache
	// their normalized glob in ascending index order so retained-capacity
	// estimation, literal-run lookahead, and final consumption normalize each
	// pattern at most once.
	peekPositiveLiteralAt := func(at int, cursor *int) bool {
		rawPat := raw[at]
		if isLiteral, unambiguous := classifyIgnoreLiteralRaw(rawPat); unambiguous {
			return isLiteral
		}
		for *cursor < len(parsedQueue) && parsedQueue[*cursor].index < at {
			*cursor++
		}
		var glob string
		if *cursor < len(parsedQueue) && parsedQueue[*cursor].index == at {
			glob = parsedQueue[*cursor].glob
			*cursor++
		} else {
			if cap(parsedQueue) == 0 {
				ambiguousCount := 0
				for i := at; i < total; i++ {
					if _, unambiguous := classifyIgnoreLiteralRaw(raw[i]); !unambiguous {
						ambiguousCount++
					}
				}
				parsedQueue = make([]cachedIgnoreParse, 0, ambiguousCount)
			}
			glob = normalizePattern(rawPat)
			parsedQueue = append(parsedQueue, cachedIgnoreParse{index: at, glob: glob})
			*cursor = len(parsedQueue)
		}
		return isPositiveFileIgnoreLiteralGlob(glob)
	}

	consumePattern := func(at int) IgnorePattern {
		for parsedHead < len(parsedQueue) && parsedQueue[parsedHead].index < at {
			parsedHead++
		}
		if parsedHead < len(parsedQueue) && parsedQueue[parsedHead].index == at {
			glob := parsedQueue[parsedHead].glob
			parsedHead++
			return parseIgnorePatternBody(raw[at], false, glob)
		}
		return ParseIgnorePattern(raw[at])
	}

	estimateRemainingRetained := func(restIndex int) int {
		retained := 0
		run := 0
		cursor := parsedHead
		for i := restIndex; i < total; i++ {
			if peekPositiveLiteralAt(i, &cursor) {
				run++
				continue
			}
			if run < minimumLiteralRun {
				retained += run
			}
			run = 0
			retained++
		}
		if run < minimumLiteralRun {
			retained += run
		}
		return retained
	}

	appendRetained := func(p IgnorePattern, pending int, restIndex int) {
		if retainedHeap != nil {
			retainedHeap = append(retainedHeap, p)
		} else if retainedCount < len(retainedStack) {
			retainedStack[retainedCount] = p
		} else {
			capHint := len(retainedStack) + 1 + pending + estimateRemainingRetained(restIndex)
			retainedHeap = make([]IgnorePattern, len(retainedStack)+1, capHint)
			copy(retainedHeap, retainedStack[:])
			retainedHeap[len(retainedStack)] = p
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
		p := consumePattern(index)
		index++
		if !isPositiveFileIgnoreLiteral(p) {
			for j := range runLen {
				appendRetained(runBuf[j], runLen-j, index)
			}
			runLen = 0
			appendRetained(p, 0, index)
			continue
		}

		runBuf[runLen] = p
		runLen++
		if runLen < minimumLiteralRun {
			continue
		}

		if retainedCount > segStart {
			appendStep(pendingIgnoreStep{start: segStart, end: retainedCount})
		}
		runLen = 0
		literalSteps++

		end := index
		lookaheadCursor := parsedHead
		for end < total && peekPositiveLiteralAt(end, &lookaheadCursor) {
			end++
		}
		literals := make(map[string]struct{}, minimumLiteralRun+(end-index))
		for j := range minimumLiteralRun {
			literals[runBuf[j].Glob] = struct{}{}
		}
		for ; index < end; index++ {
			literals[consumePattern(index).Glob] = struct{}{}
		}

		appendStep(pendingIgnoreStep{literals: literals})
		segStart = retainedCount
		if end < total {
			stopPattern := consumePattern(end)
			index = end + 1
			appendRetained(stopPattern, 0, index)
		}
	}

	if runLen > 0 {
		for j := range runLen {
			appendRetained(runBuf[j], runLen-1-j, total)
		}
	}

	if literalSteps == 0 {
		var owned []IgnorePattern
		if retainedHeap == nil {
			owned = slices.Clone(retainedStack[:retainedCount])
		} else {
			owned = retainedHeap
		}
		return fileIgnoreMatcher{
			patterns: owned,
			compiled: compileIgnorePatternGlobs(owned),
		}
	}

	if retainedCount > segStart {
		appendStep(pendingIgnoreStep{start: segStart, end: retainedCount})
	}

	var base []IgnorePattern
	if retainedCount > 0 {
		if retainedHeap == nil {
			base = slices.Clone(retainedStack[:retainedCount])
		} else {
			base = retainedHeap
		}
	}

	steps := make([]fileIgnoreStep, stepCount)
	for i := range stepCount {
		var ps pendingIgnoreStep
		if stepsHeap != nil {
			ps = stepsHeap[i]
		} else {
			ps = stepsStack[i]
		}
		if ps.literals != nil {
			steps[i] = fileIgnoreStep{literals: ps.literals}
			continue
		}
		seg := base[ps.start:ps.end]
		steps[i] = fileIgnoreStep{
			patterns: seg,
			compiled: compileIgnorePatternGlobs(seg),
		}
	}
	return fileIgnoreMatcher{steps: steps}
}

// classifyIgnoreLiteralRaw classifies raw without allocating when possible.
// It returns unambiguous=false only when a non-negated pattern has glob/UTF-8
// hazards before a parent ".." segment and clean literal text after it, so
// path normalization is needed to tell whether ".." collapses the hazards.
func classifyIgnoreLiteralRaw(raw string) (isLiteral bool, unambiguous bool) {
	if strings.HasPrefix(raw, "!") {
		return false, true
	}
	if hasCleanLiteralText(raw) {
		return true, true
	}
	end := lastParentDirSegmentEnd(raw)
	if end < 0 || !hasCleanLiteralText(raw[end:]) {
		return false, true
	}
	return false, false
}

// isPositiveFileIgnoreLiteralRaw reports whether ParseIgnorePattern(raw)
// produces a positive literal, avoiding heap path normalization unless a parent
// ".." segment precedes a clean suffix and may collapse earlier metacharacters.
func isPositiveFileIgnoreLiteralRaw(raw string) bool {
	if isLiteral, unambiguous := classifyIgnoreLiteralRaw(raw); unambiguous {
		return isLiteral
	}
	return isPositiveFileIgnoreLiteral(ParseIgnorePattern(raw))
}

func hasCleanLiteralText(s string) bool {
	return !strings.ContainsAny(s, "*?[]{}") && utf8.ValidString(s) && !strings.ContainsRune(s, utf8.RuneError)
}

func lastParentDirSegmentEnd(s string) int {
	for limit := len(s); limit >= 2; {
		i := strings.LastIndex(s[:limit], "..")
		if i < 0 {
			return -1
		}
		end := i + 2
		rightOK := end == len(s) || s[end] == '/' || s[end] == '\\'
		leftOK := i == 0 || s[i-1] == '/' || s[i-1] == '\\'
		if rightOK && leftOK {
			return end
		}
		limit = i + 1
	}
	return -1
}

func isPositiveFileIgnoreLiteral(pattern IgnorePattern) bool {
	return !pattern.Negated && isPositiveFileIgnoreLiteralGlob(pattern.Glob)
}

func isPositiveFileIgnoreLiteralGlob(glob string) bool {
	if strings.ContainsAny(glob, "*?[]{}\\") {
		return false
	}
	// The glob engine compares decoded runes. Invalid UTF-8 and the replacement
	// rune must retain that behavior instead of switching to byte equality.
	return utf8.ValidString(glob) && !strings.ContainsRune(glob, utf8.RuneError)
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
