package prefer_includes

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferIncludesExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferIncludesRule, []rule_tester.ValidTestCase{
		// Unsupported and duplicate regex flags stay valid.
		{Code: `function f(s: string) { return /abc/i.test(s); }`},
		{Code: `function f(s: string) { return new RegExp("abc", "uu").test(s); }`},
		{Code: `function f(s: string, re: RegExp) { return re.test(s); }`},
		{Code: `function f(s: string, undefined: string) { return new RegExp("abc", undefined).test(s); }`},
	}, []rule_tester.InvalidTestCase{
		// Supported flags (d, m, s, u, v) and global undefined second argument report and autofix.
		{
			Code:   `function f(s: string) { return /abc/msu.test(s); }`,
			Output: []string{`function f(s: string) { return s.includes('abc'); }`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStringIncludes", Line: 1, Column: 32}},
		},
		{
			Code:   `function f(s: string) { return new RegExp("abc", undefined).test(s); }`,
			Output: []string{`function f(s: string) { return s.includes('abc'); }`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStringIncludes", Line: 1, Column: 32}},
		},
		{
			Code:   `function f(s: string) { const a = /abc/u; const b = a; return b.test(s); }`,
			Output: []string{`function f(s: string) { const a = /abc/u; const b = a; return s.includes('abc'); }`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStringIncludes", Line: 1, Column: 63}},
		},
	})
}
