package no_useless_escape

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
)

func TestPreScanClassTreeParity(t *testing.T) {
	flags := regexputil.RegexFlags{UnicodeSets: true}
	patterns := []string{
		`[abc]`,
		`[^abc]`,
		`[a--b]`,
		`[a&&b]`,
		`[a[b&&c]]`,
		`[a&&[b]]`,
		`[[a--b]&&[c]]`,
		`[^[^a][^b--c]]`,
		`[[\q{a]b}c]&&[d]]`,
		`[[a\]b][c\--d]]`,
	}
	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			got := preScanClassTree(pattern, 0, flags, nil)
			if len(got) == 0 {
				t.Fatalf("preScanClassTree(%q) returned no frames", pattern)
			}
			for idx, frame := range got {
				want := preScanClass(pattern, frame.start, flags)
				if frame != want {
					t.Errorf("frame[%d] at %d = %+v, want %+v", idx, frame.start, frame, want)
				}
			}
		})
	}
}

func TestNoUselessEscapeDeepVFlagNesting(t *testing.T) {
	const depth = 5000
	openBrackets := strings.Repeat("[", depth)
	closeBrackets := strings.Repeat("]", depth)

	// Deeply nested v-flag class with useless escape `\.` at the bottom:
	// must complete in linear time and emit both suggestions.
	plainCode := "/" + openBrackets + `\.` + closeBrackets + "/v;"
	plainRemove := "/" + openBrackets + `.` + closeBrackets + "/v;"
	plainDouble := "/" + openBrackets + `\\.` + closeBrackets + "/v;"

	// Deeply nested v-flag class with set operator `--` in the innermost class:
	// `escapeBackslash` suggestion must be suppressed.
	innerSetOpCode := "/" + openBrackets + `a--\.` + closeBrackets + "/v;"
	innerSetOpRemove := "/" + openBrackets + `a--.` + closeBrackets + "/v;"

	// Set operator `--` only in an outer class, NOT the innermost class:
	// both suggestions must remain enabled for the inner escape.
	outerSetOpPrefix := "[a--" + strings.Repeat("[", depth-1)
	outerSetOpCode := "/" + outerSetOpPrefix + `\.` + closeBrackets + "/v;"
	outerSetOpRemove := "/" + outerSetOpPrefix + `.` + closeBrackets + "/v;"
	outerSetOpDouble := "/" + outerSetOpPrefix + `\\.` + closeBrackets + "/v;"

	// Negated nested classes with `\^` at the first position of the innermost
	// class must remain valid.
	validCaretCode := "/" + strings.Repeat("[^", depth-1) + `[\^]` + strings.Repeat("]", depth-1) + "/v;"

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessEscapeRule,
		[]rule_tester.ValidTestCase{
			{Code: validCaretCode},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: plainCode,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unnecessaryEscape",
						Line:      1,
						Column:    1 + depth + 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "removeEscape", Output: plainRemove},
							{MessageId: "escapeBackslash", Output: plainDouble},
						},
					},
				},
			},
			{
				Code: innerSetOpCode,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unnecessaryEscape",
						Line:      1,
						Column:    1 + depth + 4,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "removeEscape", Output: innerSetOpRemove},
						},
					},
				},
			},
			{
				Code: outerSetOpCode,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unnecessaryEscape",
						Line:      1,
						Column:    1 + len(outerSetOpPrefix) + 1,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "removeEscape", Output: outerSetOpRemove},
							{MessageId: "escapeBackslash", Output: outerSetOpDouble},
						},
					},
				},
			},
		},
	)
}
