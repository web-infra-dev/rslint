// Package ignore5 is a Go port of the npm package ignore v5.3.2, which ESLint
// uses to match the `group` patterns of no-restricted-imports.
//
// Each pattern becomes a JavaScript regular expression through the same chain
// of replacements as upstream's makeRegex, and a path is tested against its
// parent directories first ("a/", then "a/b/" for "a/b/c"): a path inside an
// ignored directory stays ignored, whatever later negations say.
//
// Not ported: the path validation of checkPath (ESLint passes
// allowRelativePaths, which only disables it), the result caches, and the
// conversion of backslashes to slashes that upstream applies on Windows only.
package ignore5

// cspell:ignore ignorecase

import (
	"strings"

	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

// Ignore holds rules added in order; a later rule overrides an earlier one.
type Ignore struct {
	rules      []rule
	ignoreCase bool
}

type rule struct {
	negative bool
	// nil when the generated regexp does not compile: upstream throws there,
	// and here the rule matches nothing.
	regex *esregexp.RegExp
}

// New returns an empty Ignore. ignoreCase corresponds to upstream's
// `ignorecase` option, which defaults to true.
func New(ignoreCase bool) *Ignore {
	return &Ignore{ignoreCase: ignoreCase}
}

// Add appends patterns, like upstream's add with an array: each element is one
// pattern, and blank lines, comments and patterns ending in an unescaped
// backslash are skipped.
func (ig *Ignore) Add(patterns ...string) *Ignore {
	for _, pattern := range patterns {
		if checkPattern(pattern) {
			ig.rules = append(ig.rules, createRule(pattern, ig.ignoreCase))
		}
	}
	return ig
}

// Ignores reports whether path is ignored.
func (ig *Ignore) Ignores(path string) bool {
	return ig.test(path, strings.Split(path, "/")).ignored
}

type testResult struct {
	ignored   bool
	unignored bool
}

// test is upstream's _t: check the parent directory first, because it is not
// possible to re-include a file if a parent directory of that file is
// excluded.
func (ig *Ignore) test(path string, slices []string) testResult {
	slices = slices[:len(slices)-1]
	if len(slices) == 0 {
		return ig.testOne(path)
	}
	parent := ig.test(strings.Join(slices, "/")+"/", slices)
	if parent.ignored {
		return parent
	}
	return ig.testOne(path)
}

// testOne is upstream's _testOne with checkUnignored set to false, as in
// ignores.
func (ig *Ignore) testOne(path string) testResult {
	var result testResult
	for _, r := range ig.rules {
		if result.unignored == r.negative && result.ignored != result.unignored ||
			r.negative && !result.ignored && !result.unignored {
			continue
		}
		if r.regex != nil && r.regex.Test(path) {
			result.ignored = !r.negative
			result.unignored = r.negative
		}
	}
	return result
}

var (
	reBlankLine                 = esregexp.MustCompile(`^\s+$`, "")
	reInvalidTrailingBackslash  = esregexp.MustCompile(`(?:[^\\]|^)\\$`, "")
	reLeadingEscapedExclamation = esregexp.MustCompile(`^\\!`, "")
	reLeadingEscapedHash        = esregexp.MustCompile(`^\\#`, "")
)

func checkPattern(pattern string) bool {
	return pattern != "" &&
		!reBlankLine.Test(pattern) &&
		!reInvalidTrailingBackslash.Test(pattern) &&
		!strings.HasPrefix(pattern, "#")
}

func createRule(pattern string, ignoreCase bool) rule {
	negative := false
	if strings.HasPrefix(pattern, "!") {
		negative = true
		pattern = pattern[1:]
	}
	pattern, _ = reLeadingEscapedExclamation.ReplaceFirst(pattern, "!")
	pattern, _ = reLeadingEscapedHash.ReplaceFirst(pattern, "#")

	flags := ""
	if ignoreCase {
		flags = "i"
	}
	regex, err := esregexp.Compile(makeRegexSource(pattern), flags)
	if err != nil {
		regex = nil
	}
	return rule{negative: negative, regex: regex}
}

// makeRegexSource applies the replacers in order, as upstream's makeRegex does
// with String.prototype.replace.
func makeRegexSource(pattern string) string {
	source := pattern
	for _, r := range replacers {
		source = r.apply(source, pattern)
	}
	return source
}

// match is what a replacement function receives upstream: the matched text,
// its offset, the capture groups, and the whole string being replaced.
type match struct {
	text   string
	index  int
	groups []capture
	input  []rune
}

// capture is a group's value; ok is false where upstream passes `undefined`.
type capture struct {
	value string
	ok    bool
}

func (m match) group(number int) (string, bool) {
	if number <= 0 || number > len(m.groups) {
		return "", false
	}
	return m.groups[number-1].value, m.groups[number-1].ok
}

// replacement also receives the original pattern, which upstream binds as
// `this`.
type replacement func(m match, pattern string) string

type replacer struct {
	re      *esregexp.RegExp
	global  bool
	replace replacement
}

// newReplacer compiles a repository-authored JavaScript regexp. Its groups are
// plain numbered groups, so the backend numbers them as JavaScript does.
func newReplacer(source string, global bool, replace replacement) replacer {
	return replacer{re: esregexp.MustCompile(source, ""), global: global, replace: replace}
}

// apply mirrors String.prototype.replace with a function replacement; only the
// first match is replaced unless the replacer is global.
func (r replacer) apply(source string, pattern string) string {
	re := r.re.Unwrap()
	input := []rune(source)
	found, err := re.FindRunesMatch(input)
	if err != nil || found == nil {
		return source
	}
	var result strings.Builder
	last := 0
	for found != nil {
		m := match{text: found.String(), index: found.Index, input: input}
		for number := 1; number < found.GroupCount(); number++ {
			g := found.GroupByNumber(number)
			if g != nil && len(g.Captures) > 0 {
				m.groups = append(m.groups, capture{value: g.String(), ok: true})
			} else {
				m.groups = append(m.groups, capture{})
			}
		}
		result.WriteString(string(input[last:found.Index]))
		result.WriteString(r.replace(m, pattern))
		last = found.Index + found.Length
		if !r.global {
			break
		}
		if found, err = re.FindNextMatch(found); err != nil {
			return source
		}
	}
	result.WriteString(string(input[last:]))
	return result.String()
}

func constant(value string) replacement {
	return func(match, string) string { return value }
}

var (
	reInnerSlash    = esregexp.MustCompile(`\/(?!$)`, "")
	reTrailingSlash = esregexp.MustCompile(`\/$`, "")
	rangeReplacer   = newReplacer(`([0-z])-([0-z])`, true, sanitizeRangeMatch)
	escapedStarAll  = newReplacer(`\\\*`, true, constant(`[^\/]*`))
)

// sanitizeRange drops out-of-order ranges, which are fine for gitignore but
// fatal for a JavaScript regexp.
func sanitizeRange(rangeSource string) string {
	return rangeReplacer.apply(rangeSource, "")
}

func sanitizeRangeMatch(m match, _ string) string {
	from, _ := m.group(1)
	to, _ := m.group(2)
	if from[0] <= to[0] {
		return m.text
	}
	return ""
}

func cleanRangeBackSlash(slashes string) string {
	return slashes[:len(slashes)-len(slashes)%2]
}

var replacers = []replacer{
	// Remove BOM.
	newReplacer(`^\uFEFF`, false, constant("")),

	// Trailing spaces are ignored unless they are quoted with backslash.
	newReplacer(`((?:\\\\)*?)(\\?\s+)$`, false, func(m match, _ string) string {
		m1, _ := m.group(1)
		m2, _ := m.group(2)
		if strings.HasPrefix(m2, `\`) {
			return m1 + " "
		}
		return m1
	}),

	// Replace (\ ) with ' '.
	newReplacer(`(\\+?)\s`, true, func(m match, _ string) string {
		m1, _ := m.group(1)
		return m1[:len(m1)-len(m1)%2] + " "
	}),

	// Escape metacharacters that mean something to regular expressions.
	newReplacer(`[\\$.|*+(){^]`, true, func(m match, _ string) string {
		return `\` + m.text
	}),

	// A question mark matches a single character.
	newReplacer(`(?!\\)\?`, true, constant(`[^/]`)),

	// A leading slash matches the beginning of the pathname.
	newReplacer(`^\/`, false, constant(`^`)),

	// Replace special metacharacter slash after the leading slash.
	newReplacer(`\/`, true, constant(`\/`)),

	// A leading "**" followed by a slash means match in all directories.
	newReplacer(`^\^*\\\*\\\*\\\/`, false, constant(`^(?:.*\/)?`)),

	// Starting: a pattern with a slash at the beginning or middle is relative
	// to the root, otherwise it may also match at any level.
	newReplacer(`^(?=[^^])`, false, func(_ match, pattern string) string {
		if !reInnerSlash.Test(pattern) {
			return `(?:^|\/)`
		}
		return `^`
	}),

	// Two globstar segments: "/**/" matches zero or more directories, and a
	// trailing "/**" matches everything inside but not the directory itself.
	newReplacer(`\\\/\\\*\\\*(?=\\\/|$)`, true, func(m match, _ string) string {
		if m.index+6 < len(m.input) {
			return `(?:\/[^\/]+)*`
		}
		return `\/.+`
	}),

	// Normal intermediate wildcards: consecutive asterisks act as one.
	newReplacer(`(^|[^\\]+)(\\\*)+(?=.+)`, true, func(m match, _ string) string {
		p1, _ := m.group(1)
		p2, _ := m.group(2)
		return p1 + escapedStarAll.apply(p2, "")
	}),

	// Unescape, revert step 3 except for back slash.
	newReplacer(`\\\\\\(?=[$.|*+(){^])`, true, constant(`\`)),

	// '\\\\' -> '\\'
	newReplacer(`\\\\`, true, constant(`\`)),

	// The range notation, e.g. [a-zA-Z].
	newReplacer(`(\\)?\[([^\]/]*?)(\\*)($|\])`, true, func(m match, _ string) string {
		leadEscape, _ := m.group(1)
		rangeSource, _ := m.group(2)
		endEscape, _ := m.group(3)
		closing, _ := m.group(4)
		switch {
		case leadEscape == `\`:
			return `\[` + rangeSource + cleanRangeBackSlash(endEscape) + closing
		case closing == "]" && len(endEscape)%2 == 0:
			return "[" + sanitizeRange(rangeSource) + endEscape + "]"
		default:
			return "[]"
		}
	}),

	// Ending: a pattern with a trailing slash matches directories only.
	newReplacer(`(?:[^*])$`, false, func(m match, _ string) string {
		matched := m.text
		if reTrailingSlash.Test(matched) {
			return matched + "$"
		}
		return matched + `(?=$|\/$)`
	}),

	// Trailing wildcard.
	newReplacer(`(\^|\\\/)?\\\*$`, false, func(m match, _ string) string {
		prefix := `[^/]*`
		if p1, ok := m.group(1); ok && p1 != "" {
			prefix = p1 + `[^/]+`
		}
		return prefix + `(?=$|\/$)`
	}),
}
