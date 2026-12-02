// cspell:ignore fooxbar fooxxbar xfoo libx axxb xzzy ufefffoo

package ignore5

import "testing"

// Expected results come from the npm package ignore 5.3.2 with
// allowRelativePaths. A case-sensitive row is listed only where it differs
// from the case-insensitive one.
func TestIgnores(t *testing.T) {
	tests := []struct {
		name       string
		patterns   []string
		ignoreCase bool
		ignored    []string
		kept       []string
	}{
		{name: "BOM", patterns: []string{"\ufefffoo"}, ignoreCase: true,
			ignored: []string{"foo"},
			kept:    []string{}},
		{name: "trailing spaces", patterns: []string{"foo  ", "bar\\ "}, ignoreCase: true,
			ignored: []string{"foo", "bar "},
			kept:    []string{"foo ", "bar"}},
		{name: "escaped space", patterns: []string{"a\\ b"}, ignoreCase: true,
			ignored: []string{"a b"},
			kept:    []string{"a\\ b"}},
		{name: "metacharacters", patterns: []string{"a.b", "c+d", "(e)", "$f", "g|h", "{i}"}, ignoreCase: true,
			ignored: []string{"a.b", "c+d", "(e)", "$f", "g|h", "{i}"},
			kept:    []string{"axb", "cd"}},
		{name: "question mark", patterns: []string{"foo?bar"}, ignoreCase: true,
			ignored: []string{"fooxbar"},
			kept:    []string{"foo/bar", "fooxxbar"}},
		{name: "leading slash", patterns: []string{"/foo"}, ignoreCase: true,
			ignored: []string{"foo", "foo/bar"},
			kept:    []string{"a/foo"}},
		{name: "leading globstar", patterns: []string{"**/foo"}, ignoreCase: true,
			ignored: []string{"foo", "a/foo", "a/b/foo"},
			kept:    []string{"foox"}},
		{name: "unanchored", patterns: []string{"foo"}, ignoreCase: true,
			ignored: []string{"foo", "a/foo", "a/foo/b"},
			kept:    []string{"foox", "xfoo"}},
		{name: "anchored by inner slash", patterns: []string{"a/foo"}, ignoreCase: true,
			ignored: []string{"a/foo", "a/foo/b"},
			kept:    []string{"b/a/foo"}},
		{name: "inner globstar", patterns: []string{"a/**/b"}, ignoreCase: true,
			ignored: []string{"a/b", "a/x/b", "a/x/y/b"},
			kept:    []string{"ab"}},
		{name: "trailing globstar", patterns: []string{"shared/lib/**"}, ignoreCase: true,
			ignored: []string{"shared/lib/a", "shared/lib/a/b"},
			kept:    []string{"shared/lib", "shared/lib/"}},
		{name: "trailing globstar with slash", patterns: []string{"shared/lib/**/"}, ignoreCase: true,
			ignored: []string{"shared/lib/", "shared/lib/a"},
			kept:    []string{"shared/lib"}},
		{name: "star with globstar", patterns: []string{"shared/lib*/**/"}, ignoreCase: true,
			ignored: []string{"shared/lib/internal", "shared/libx/a"},
			kept:    []string{"shared/lib"}},
		{name: "repeated globstar segments", patterns: []string{"shared/**/**/"}, ignoreCase: true,
			ignored: []string{"shared/lib", "shared/a/b"},
			kept:    []string{"shared"}},
		{name: "globstar only", patterns: []string{"**"}, ignoreCase: true,
			ignored: []string{"foo", "foo/bar", "/", ""},
			kept:    []string{}},
		{name: "globstar directory", patterns: []string{"**/"}, ignoreCase: true,
			ignored: []string{"foo/", "/index.js", "a/b"},
			kept:    []string{"foo"}},
		{name: "intermediate star", patterns: []string{"a*b", "x**y"}, ignoreCase: true,
			ignored: []string{"ab", "axxb", "xy", "xzzy"},
			kept:    []string{"a/b", "x/y"}},
		{name: "trailing star", patterns: []string{"foo*", "bar/*"}, ignoreCase: true,
			ignored: []string{"foo", "foox", "foo/x", "bar/x", "bar/x/y"},
			kept:    []string{"bar", "bar/"}},
		{name: "root star", patterns: []string{"/*"}, ignoreCase: true,
			ignored: []string{"a", "a/b"},
			kept:    []string{"/"}},
		{name: "repeated separators", patterns: []string{"shared/lib/**", "other/*"}, ignoreCase: true,
			ignored: []string{"shared/lib//", "other/x"},
			kept:    []string{"other//"}},
		{name: "directory only", patterns: []string{"lib/", "a/*/"}, ignoreCase: true,
			ignored: []string{"lib/", "x/lib/", "lib/x", "a/b/", "a/b/c"},
			kept:    []string{"lib", "x/lib", "a/b"}},
		{name: "escaped star", patterns: []string{"a\\*b"}, ignoreCase: true,
			ignored: []string{"a*b"},
			kept:    []string{"axb"}},
		{name: "escaped backslash", patterns: []string{"a\\\\b"}, ignoreCase: true,
			ignored: []string{"a\\b"},
			kept:    []string{"ab"}},
		{name: "range", patterns: []string{"[a-c]x", "[z-a]y", "[!a]z"}, ignoreCase: true,
			ignored: []string{"ax", "!z", "az"},
			kept:    []string{"dx", "y", "zy", "bz"}},
		{name: "unclosed range", patterns: []string{"[ab"}, ignoreCase: true,
			ignored: []string{},
			kept:    []string{"[ab", "a"}},
		{name: "comment and escaped hash", patterns: []string{"#foo", "\\#bar"}, ignoreCase: true,
			ignored: []string{"#bar"},
			kept:    []string{"#foo", "foo"}},
		{name: "negation", patterns: []string{"*.js", "!a.js"}, ignoreCase: true,
			ignored: []string{"b.js"},
			kept:    []string{"a.js", "x/a.js"}},
		{name: "escaped exclamation", patterns: []string{"\\!a"}, ignoreCase: true,
			ignored: []string{"!a"},
			kept:    []string{"a"}},
		{name: "no re-include inside an excluded directory", patterns: []string{"foo", "!foo/bar"}, ignoreCase: true,
			ignored: []string{"foo/bar", "foo"},
			kept:    []string{}},
		{name: "re-include a directory itself", patterns: []string{"shared/*", "!shared/lib"}, ignoreCase: true,
			ignored: []string{"shared/ui"},
			kept:    []string{"shared/lib", "shared/lib/x"}},
		{name: "pattern ending in a backslash", patterns: []string{"foo\\"}, ignoreCase: true,
			ignored: []string{},
			kept:    []string{"foo", "foo\\"}},
		{name: "blank pattern", patterns: []string{"   "}, ignoreCase: true,
			ignored: []string{},
			kept:    []string{"   ", ""}},
		{name: "case", patterns: []string{"Shared/Lib/"}, ignoreCase: true,
			ignored: []string{"shared/lib/x", "SHARED/LIB/", "Shared/Lib/x"},
			kept:    []string{}},
		{name: "case", patterns: []string{"Shared/Lib/"}, ignoreCase: false,
			ignored: []string{"Shared/Lib/x"},
			kept:    []string{"shared/lib/x", "SHARED/LIB/"}},
		{name: "case", patterns: []string{"*.JS"}, ignoreCase: true,
			ignored: []string{"a.js", "a.JS"},
			kept:    []string{}},
		{name: "case", patterns: []string{"*.JS"}, ignoreCase: false,
			ignored: []string{"a.JS"},
			kept:    []string{"a.js"}},
	}
	for _, tt := range tests {
		ig := New(tt.ignoreCase).Add(tt.patterns...)
		for _, path := range tt.ignored {
			if !ig.Ignores(path) {
				t.Errorf("%s: %q with ignoreCase=%v should ignore %q", tt.name, tt.patterns, tt.ignoreCase, path)
			}
		}
		for _, path := range tt.kept {
			if ig.Ignores(path) {
				t.Errorf("%s: %q with ignoreCase=%v should not ignore %q", tt.name, tt.patterns, tt.ignoreCase, path)
			}
		}
	}
}

func TestInvalidRegexpMatchesNothing(t *testing.T) {
	// Upstream throws "Unterminated character class" for "[a/"; here that rule
	// matches nothing and the other rules still apply.
	ig := New(true).Add("[a/", "b")
	if ig.Ignores("[a/") || ig.Ignores("[a") {
		t.Error("a rule whose regexp does not compile should match nothing")
	}
	if !ig.Ignores("b") {
		t.Error("the other rules should still apply")
	}
}
