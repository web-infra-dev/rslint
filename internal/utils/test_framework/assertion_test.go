package test_framework

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestAssertMatcher(t *testing.T) {
	matcher := CompileAssertMatcher([]string{"expect", "assert.equal", "request.**.expect", "VERIFY"})
	tests := []struct {
		name string
		want bool
	}{
		{"expect", true},
		{"EXPECT.toBe", true},
		{"expect.toBe", true},
		{"expectSaga", false},
		{"assert.equal", true},
		{"assert.equal.deep", true},
		{"assert.notEqual", false},
		{"request.get.expect", true},
		{"request.get.user.expect", true},
		{"verify", true},
		{"request.expectation", false},
		{"", false},
	}

	for _, test := range tests {
		if got := matcher.Matches(test.name); got != test.want {
			t.Errorf("Matches(%q) = %v, want %v", test.name, got, test.want)
		}
	}

	if CompileAssertMatcher([]string{"("}).Matches("expect") {
		t.Error("malformed pattern must not match")
	}
}

func TestAssertMatcherLiteralFastPathAndCandidateGate(t *testing.T) {
	patterns := []string{
		"expect",
		"assert.equal",
		"expectSaga",
		"foo_1.bar2",
		"A.B.C",
	}
	names := []string{
		"",
		"expect",
		"EXPECT",
		"expect.toBe",
		"expected",
		"assert",
		"assert.equal",
		"ASSERT.EQUAL.deep",
		"assert.equality",
		"expectSaga",
		"expectSaga.returns",
		"foo_1.bar2",
		"foo_1.bar2.baz",
		"a.b.c",
		"a.b.cd",
		"K.matcher",
		"ſ.matcher",
	}

	for _, pattern := range patterns {
		matcher := CompileAssertMatcher([]string{pattern})
		if matcher.hasFallback {
			t.Fatalf("literal pattern %q unexpectedly disabled the fast path", pattern)
		}
		for _, entry := range matcher.patterns {
			if entry.asciiRoot == "" {
				t.Fatalf("literal pattern %#v has no candidate root", entry)
			}
		}
		re := compileAssertPattern(pattern)
		for _, name := range names {
			want := name != "" && re.TestOrTimeout(name)
			if got := matcher.Matches(name); got != want {
				t.Errorf("pattern %q, name %q: fast path = %t, regexp = %t", pattern, name, got, want)
			}
		}
	}

	if !CompileAssertMatcher([]string{"k"}).Matches("K.matcher") {
		t.Error("literal fast path did not fall back to /iu matching for a non-ASCII callee")
	}
	if !CompileAssertMatcher([]string{"request.**.expect"}).Matches("request.get.foo.expect") {
		t.Error("wildcard pattern did not use the regexp fallback")
	}
	if !CompileAssertMatcher([]string{"expect*"}).hasFallback {
		t.Fatal("wildcard pattern must keep the conservative fallback")
	}
}

func TestResolveAssertionFunctionOptions(t *testing.T) {
	cache := rule.NewFileCache()
	cache.Options = &rule.OptionCache{}
	ctx := rule.RuleContext{}.WithFileCache(cache)

	jestDefault := CompileAssertMatcher([]string{"expect"})
	rstestDefault := CompileAssertMatcher([]string{"expect", "assert"})

	// Empty options use framework defaults with no additional test blocks.
	defaults := ResolveAssertionFunctionOptions(ctx, nil, rstestDefault)
	if !defaults.Matcher.Matches("expect") || !defaults.Matcher.Matches("assert.equal") {
		t.Fatal("empty options did not preserve default matcher")
	}
	if len(defaults.AdditionalTestBlockSet) != 0 {
		t.Fatalf("empty options produced unexpected additional blocks: %v", defaults.AdditionalTestBlockSet)
	}

	// Both lists are parsed and non-string elements are ignored.
	parsed := ResolveAssertionFunctionOptions(ctx, []any{map[string]interface{}{
		"assertFunctionNames":          []interface{}{"verify", 1},
		"additionalTestBlockFunctions": []interface{}{"suite.test", 2},
	}}, rstestDefault)
	if !parsed.Matcher.Matches("verify") || parsed.Matcher.Matches("expect") {
		t.Fatal("custom assertFunctionNames did not override default matcher")
	}
	if _, ok := parsed.AdditionalTestBlockSet["suite.test"]; !ok || len(parsed.AdditionalTestBlockSet) != 1 {
		t.Fatalf("unexpected additionalTestBlockFunctions: %v", parsed.AdditionalTestBlockSet)
	}

	// Sharing an options slice across frameworks must isolate their defaults.
	sharedOptions := []any{map[string]interface{}{
		"additionalTestBlockFunctions": []interface{}{"customTest"},
	}}
	jestResolved := ResolveAssertionFunctionOptions(ctx, sharedOptions, jestDefault)
	rstestResolved := ResolveAssertionFunctionOptions(ctx, sharedOptions, rstestDefault)

	if jestResolved.Matcher.Matches("assert.equal") {
		t.Fatal("jest default matcher unexpectedly matched rstest assert")
	}
	if !rstestResolved.Matcher.Matches("assert.equal") {
		t.Fatal("rstest default matcher lost assert when sharing cached options")
	}
	if _, ok := jestResolved.AdditionalTestBlockSet["customTest"]; !ok {
		t.Fatal("jest missing cached additionalTestBlockFunctions")
	}
	if _, ok := rstestResolved.AdditionalTestBlockSet["customTest"]; !ok {
		t.Fatal("rstest missing cached additionalTestBlockFunctions")
	}

	// Explicit empty assertFunctionNames overrides framework defaults.
	emptyOverride := []any{map[string]interface{}{
		"assertFunctionNames": []interface{}{},
	}}
	if ResolveAssertionFunctionOptions(ctx, emptyOverride, rstestDefault).Matcher.Matches("expect") {
		t.Fatal("explicit empty assertFunctionNames must override framework defaults")
	}
}
