package prefer_regexp_test_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_regexp_test"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// Additional cases checked against eslint-plugin-unicorn v79.0.0.
func TestPreferRegexpTestExtras(t *testing.T) {
	t.Run("Additional AST and edit cases", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_regexp_test.PreferRegexpTestRule, []rule_tester.ValidTestCase{
			{Code: "if (text.match?.(/x/)) {}", FileName: "case.js"},
			{Code: "if (text?.match(/x/)) {}", FileName: "case.js"},
			{Code: "if ((text?.match)(/x/)) {}", FileName: "case.js"},
			{Code: "if (text[\"match\"](/x/)) {}", FileName: "case.js"},
			{Code: "class C { #match() {} f() { if (this.#match(/x/)) {} } }", FileName: "case.js"},
			{Code: "if (object?.value.match(/x/)) {}", FileName: "case.js"},
			{Code: "if (object?.regexp.exec(text)) {}", FileName: "case.js"},
			{Code: "if (text.match(/x/)[\"length\"]) {}", FileName: "case.js"},
			{Code: "const result = text.match(/x/).length > 0;", FileName: "case.js"},
			{Code: "if (Boolean(!text.match(/x/).length)) {}", FileName: "case.js"},
			{Code: "if (text.match(/x/).length ?? fallback) {}", FileName: "case.js"},
			{Code: "if (text.match(/x/) ?? fallback) {}", FileName: "case.js"},
			{Code: "if (text.search(/x/) < -0) {}", FileName: "case.js"},
			{Code: "const holder = {pattern:/x/}; if (text.match(holder.pattern)) {}", FileName: "case.js"},
			{Code: "if (text.match(Symbol.iterator)) {}", FileName: "case.js"},
			{Code: "const result = text.match(/x/) || fallback;", FileName: "case.js"},
			{Code: "switch (text.match(/x/)) {}", FileName: "case.js"},
			{Code: "if ((text.match(/x/)) as boolean) {}", FileName: "file.ts"},
			{Code: "if (text.match(/x/)!) {}", FileName: "file.ts"},
			{Code: "if ((text.match as Function)(/x/)) {}", FileName: "file.ts"},
			{Code: "function f(pattern: string | RegExp) { if (text.match(pattern)) {} }", FileName: "file.ts"},
			{Code: "function f(text: RegExp | number) { if (text.match(/x/)) {} }", FileName: "file.ts"},
			{Code: "const view = <div match={/x/} />;", FileName: "case.tsx"},
		}, []rule_tester.InvalidTestCase{
			{Code: "if ((text.match)(/x/)) {}", FileName: "case.js", Output: []string{"if ((/x/.test)(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if ((object?.value).match(/x/)) {}", FileName: "case.js", Output: []string{"if ((/x/).test(object?.value)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if ((object?.regexp).exec(text)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 22, EndLine: 1, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((object?.regexp).test(text)) {}"}}},
			}},
			{Code: "if ((text.match(/x/)).length > (0x0)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 6, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((/x/.test(text))) {}"}}},
			}},
			{Code: "if ((text.match(/x/).length) /* keep */ > 0) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 6, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(/x/) /* keep */ .length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(/x/).length > /* keep */ 0) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(/x/)?. /* keep */ length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if ((text.search(/x/)) >= (0x0)) {}", FileName: "case.js", Output: []string{"if ((/x/.test(text))) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 6, EndLine: 1, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.search(/x/) > -(0x1)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.search(/x/) == (-1)) {}", FileName: "case.js", Output: []string{"if (!/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "const result = text.search(/x/) === -1;", FileName: "case.js", Output: []string{"const result = !/x/.test(text);"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 16, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if ((text.search(/x/)) /* keep */ !== -1) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 6, EndLine: 1, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(new RegExp())) {}", FileName: "case.js", Output: []string{"if (new RegExp().test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 29, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(new RegExp(/x/g, \"i\"))) {}", FileName: "case.js", Output: []string{"if (new RegExp(/x/g, \"i\").test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 38, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(new RegExp(\"[\", \"u\"))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 37, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (new RegExp(\"[\", \"u\").test(text)) {}"}}},
			}},
			{Code: "if (text.match(new RegExp(\"x\", \"gg\"))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 38, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (new RegExp(\"x\", \"gg\").test(text)) {}"}}},
			}},
			{Code: "const flags = \"i\"; let re = new RegExp(\"x\", flags); if (text.match(re)) {}", FileName: "case.js", Output: []string{"const flags = \"i\"; let re = new RegExp(\"x\", flags); if (re.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 57, EndLine: 1, EndColumn: 71, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "let re = /x/; re = /x/g; if (text.match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 30, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "let re = /x/; re = /x/g; if (re.test(text)) {}"}}},
			}},
			{Code: "const re = /x/y; if (re.exec(text)) {}", FileName: "case.js", Output: []string{"const re = /x/y; if (re.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 25, EndLine: 1, EndColumn: 29, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "const RegExp = Custom; if (text.match(new RegExp(\"x\"))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 28, EndLine: 1, EndColumn: 55, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const RegExp = Custom; if (new RegExp(\"x\").test(text)) {}"}}},
			}},
			{Code: "const a = b; const b = a; if (text.match(a)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 31, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const a = b; const b = a; if (a.test(text)) {}"}}},
			}},
			{Code: "if (text.match(({pattern:/x/}).pattern)) {}", FileName: "case.js", Output: []string{"if (({pattern:/x/}).pattern.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 40, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match((flag ? /x/ : null))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 36, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((flag ? /x/ : null).test((text))) {}"}}},
			}},
			{Code: "if (text.match(flag ? /x/ : unknown)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 37, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((flag ? /x/ : unknown).test(text)) {}"}}},
			}},
			{Code: "if (text.match(void effect())) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 30, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((void effect()).test(text)) {}"}}},
			}},
			{Code: "if (text.match((effect(), /x/))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((effect(), /x/).test((text))) {}"}}},
			}},
			{Code: "if (text.search((effect(), /x/)) === -1) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 33, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (!(effect(), /x/).test((text))) {}"}}},
			}},
			{Code: "\"😀\"; if (text.match(/x/)) {}", FileName: "case.js", Output: []string{"\"😀\"; if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 11, EndLine: 1, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (\n /x/.exec(\n text\n )\n) {}", FileName: "case.js", Output: []string{"if (\n /x/.test(\n text\n )\n) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 2, Column: 6, EndLine: 2, EndColumn: 10, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "const result = () => text.search(({pattern:/x/}).pattern) !== -1;", FileName: "case.js", Output: []string{"const result = () => ({pattern:/x/}).pattern.test(text);"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 22, EndLine: 1, EndColumn: 58, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "const result = () => text.search(({pattern:/x/}).pattern) === -1;", FileName: "case.js", Output: []string{"const result = () => !({pattern:/x/}).pattern.test(text);"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 22, EndLine: 1, EndColumn: 58, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (/** @type {string} */ (text).match(/x/)) {}", FileName: "case.js", Output: []string{"if (/** @type {string} */ (/x/).test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 27, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if ((/** @type {RegExp} */ (/x/)).exec(text)) {}", FileName: "case.js", Output: []string{"if ((/** @type {RegExp} */ (/x/)).test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 35, EndLine: 1, EndColumn: 39, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match(/** @type {RegExp} */ (/x/))) {}", FileName: "case.js", Output: []string{"if (/x/.test(/** @type {RegExp} */ (text))) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "for (const x of\"x\".search(/x/) === -1 ? [] : []) {}", FileName: "case.js", Output: []string{"for (const x of !/x/.test(\"x\") ? [] : []) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 16, EndLine: 1, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "function f(){return\"x\".search(({pattern:/x/}).pattern) === -1}", FileName: "case.js", Output: []string{"function f(){return !({pattern:/x/}).pattern.test(\"x\")}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 20, EndLine: 1, EndColumn: 55, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if ((text as string).match(/x/)) {}", FileName: "file.ts", Output: []string{"if ((/x/).test(text as string)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "if (text.match((pattern as RegExp))) {}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 36, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((pattern as RegExp).test((text))) {}"}}},
			}},
			{Code: "if (text.match((pattern satisfies RegExp))) {}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 43, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((pattern satisfies RegExp).test((text))) {}"}}},
			}},
			{Code: "if (text.match(<RegExp>pattern)) {}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((<RegExp>pattern).test(text)) {}"}}},
			}},
			{Code: "function f(pattern: RegExp | null) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 42, EndLine: 1, EndColumn: 61, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(pattern: RegExp | null) { if (pattern.test(text)) {} }"}}},
			}},
			{Code: "function f(text: string | number) { if (/x/.exec(text)) {} }", FileName: "file.ts", Output: []string{"function f(text: string | number) { if (/x/.test(text)) {} }"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 45, EndLine: 1, EndColumn: 49, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "function f(pattern: Foo & RegExp) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 41, EndLine: 1, EndColumn: 60, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(pattern: Foo & RegExp) { if (pattern.test(text)) {} }"}}},
			}},
			{Code: "if (text.search(({pattern:/x/}).pattern!) !== -1) {}", FileName: "file.ts", Output: []string{"if (({pattern:/x/}).pattern!.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 42, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
			{Code: "const view = <div>{text.match(/x/) ? \"yes\" : \"no\"}</div>;", FileName: "case.tsx", Output: []string{"const view = <div>{/x/.test(text) ? \"yes\" : \"no\"}</div>;"}, Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 20, EndLine: 1, EndColumn: 35, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			}},
		})
	})
}

func TestPreferRegexpTestArtifactsFollowDemand(t *testing.T) {
	for _, tc := range []struct {
		code, output    string
		fix, suggestion bool
	}{
		{`if (text.match(/x/)) {}`, `if (/x/.test(text)) {}`, true, false},
		{`const re = /x/y; if (re.exec(text)) {}`, `const re = /x/y; if (re.test(text)) {}`, true, false},
		{`text.search(/x/) === -1;`, `!/x/.test(text);`, true, false},
		{`if (text.match(/x/g)) {}`, `if (/x/g.test(text)) {}`, false, true},
		{`if (text.match(/x/)?.length > 0) {}`, `if (/x/.test(text)) {}`, false, true},
		{`if (re.exec(text)) {}`, `if (re.test(text)) {}`, false, true},
		{`const re = /x/; re[Symbol.match] = () => null; if ("x".match(re)) {}`, `const re = /x/; re[Symbol.match] = () => null; if (re.test("x")) {}`, false, true},
		{`const re = /x/; re.compile("x", "g"); if ("x".match(re)) {}`, `const re = /x/; re.compile("x", "g"); if (re.test("x")) {}`, false, true},
		{`type Id<T> = T; interface Matcher<T extends Matcher<any>> extends Id<T> { match(re: RegExp): boolean; } export function check(item: Matcher<any>) { if (item.match(/x/)) return true; return false; }`, `type Id<T> = T; interface Matcher<T extends Matcher<any>> extends Id<T> { match(re: RegExp): boolean; } export function check(item: Matcher<any>) { if (/x/.test(item)) return true; return false; }`, false, true},
		{`type Id<T> = T; interface Matcher<T extends Matcher<any>> extends Id<T> { match(re: RegExp): RegExpMatchArray | null; } export function check(useString: boolean) { const item: string | Matcher<any> = useString ? "x" : { match: (re: RegExp) => "x".match(re) }; if (item.match(/x/)) return true; return false; }`, `type Id<T> = T; interface Matcher<T extends Matcher<any>> extends Id<T> { match(re: RegExp): RegExpMatchArray | null; } export function check(useString: boolean) { const item: string | Matcher<any> = useString ? "x" : { match: (re: RegExp) => "x".match(re) }; if (/x/.test(item)) return true; return false; }`, false, true},
		{`interface Matcher { match(re: RegExp): boolean; } export function check(flag: boolean, text: Uppercase<string>, obj: Matcher) { const item = flag ? text : obj; if (item.match(/X/)) return true; return false; }`, `interface Matcher { match(re: RegExp): boolean; } export function check(flag: boolean, text: Uppercase<string>, obj: Matcher) { const item = flag ? text : obj; if (/X/.test(item)) return true; return false; }`, false, true},
		{`type Path = ` + "`/${string}`" + `; export function check(raw: unknown) { if ((raw as Path).match(/x/)) return true; return false; }`, `type Path = ` + "`/${string}`" + `; export function check(raw: unknown) { if ((/x/).test(raw as Path)) return true; return false; }`, true, false},
		{`text.search(/x/) /* keep */ !== -1;`, `text.search(/x/) /* keep */ !== -1;`, false, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
			program, source, err := helper.CreateTestProgram(tc.code, "edit-demand.ts", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := make(map[rule.EditDemand]rule.RuleDiagnostic)
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var got []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: lintprogram.NewFromCompiler(program), File: source.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{Name: prefer_regexp_test.PreferRegexpTestRule.Name, Severity: rule.SeverityError, Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return prefer_regexp_test.PreferRegexpTestRule.Run(ctx, nil)
						}}}
					},
					Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) { got = append(got, d) }},
				})
				if len(got) != 1 {
					t.Fatalf("demand %d: got %d diagnostics", demand, len(got))
				}
				diagnostics[demand] = got[0]
			}
			baseline, all := diagnostics[rule.EditDemandNone], diagnostics[rule.EditDemandAll]
			for demand, diagnostic := range diagnostics {
				if diagnostic.Range != baseline.Range || !reflect.DeepEqual(diagnostic.Message, baseline.Message) || diagnostic.Severity != baseline.Severity || diagnostic.RuleName != baseline.RuleName {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
				wantFix := tc.fix && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
				wantSuggestion := tc.suggestion && (demand == rule.EditDemandSuggestion || demand == rule.EditDemandAll)
				if (diagnostic.FixesPtr != nil) != wantFix || (diagnostic.Suggestions != nil) != wantSuggestion {
					t.Errorf("demand %d produced unexpected edit categories", demand)
				}
				if wantFix && !reflect.DeepEqual(diagnostic.FixesPtr, all.FixesPtr) {
					t.Errorf("demand %d changed fixes", demand)
				}
				if wantSuggestion && !reflect.DeepEqual(diagnostic.Suggestions, all.Suggestions) {
					t.Errorf("demand %d changed suggestions", demand)
				}
				if wantSuggestion {
					suggestions := *diagnostic.Suggestions
					if len(suggestions) != 1 || suggestions[0].Message.Id != "suggestion" || suggestions[0].Message.Description != "Switch to `RegExp#test(…)`." {
						t.Fatal("unexpected suggestion")
					}
					diagnostic.FixesPtr = &suggestions[0].FixesArr
				}
				// Applying edits sorts them in place; preserve the captured artifacts.
				if diagnostic.FixesPtr != nil {
					fixes := slices.Clone(*diagnostic.FixesPtr)
					diagnostic.FixesPtr = &fixes
				}
				output, _, _ := engine.ApplyRuleFixes(tc.code, []rule.RuleDiagnostic{diagnostic})
				want := tc.code
				if wantFix || wantSuggestion {
					want = tc.output
				}
				if output != want {
					t.Errorf("demand %d output = %q, want %q", demand, output, want)
				}
			}
		})
	}
}

func TestPreferRegexpTestStaticValueEdges(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_regexp_test.PreferRegexpTestRule, []rule_tester.ValidTestCase{
		{Code: "const pattern = undefined; if (text.match(pattern)) {}", FileName: "case.js"},
		{Code: "if (object?.value.search(/x/) !== -1) {}", FileName: "case.js"},
		{Code: "if (text.match(Symbol.iterator)) {}", FileName: "case.js"},
	}, []rule_tester.InvalidTestCase{
		{Code: "if (text.match({pattern: undefined}.pattern)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 45, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ({pattern: undefined}.pattern.test(text)) {}"}}},
		}},
		{Code: "let pattern = undefined; if (text.match(pattern)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 30, EndLine: 1, EndColumn: 49, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "let pattern = undefined; if (pattern.test(text)) {}"}}},
		}},
		{Code: "if ((object?.value).search(/x/) !== -1) {}", FileName: "case.js", Output: []string{"if ((/x/).test(object?.value)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (object?.regexp.exec(text)?.length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 20, EndLine: 1, EndColumn: 24, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (object?.regexp.test(text)) {}"}}},
		}},
		{Code: "if (text.match(Boolean)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 24, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (Boolean.test(text)) {}"}}},
		}},
		{Code: "if (text.search((async function() {}).pattern) === -1) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 47, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (!(async function() {}).pattern.test(text)) {}"}}},
		}},
		{Code: "const result = () => text.search((async function() {}).pattern) !== -1;", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 22, EndLine: 1, EndColumn: 64, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const result = () => (async function() {}).pattern.test(text);"}}},
		}},
	})
}

func TestPreferRegexpTestMutableMemberAliases(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_regexp_test.PreferRegexpTestRule, []rule_tester.ValidTestCase{
		{Code: "const object = {pattern:/x/}; const pattern = object.pattern; if (text.match(pattern || /y/)) {}", FileName: "case.js"},
		{Code: "const object = {pattern:/x/}; const pattern = object.pattern; if ((pattern || /y/).exec(text)) {}", FileName: "case.js"},
	}, []rule_tester.InvalidTestCase{
		{Code: "const pattern = parseInt(\"1\"); if (text.match(pattern || /y/)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 36, EndLine: 1, EndColumn: 62, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const pattern = parseInt(\"1\"); if ((pattern || /y/).test(text)) {}"}}},
		}},
	})
}

// Reviewed against eslint-plugin-unicorn v79.0.0: JS file kinds, numeric
// spellings, optional chains, type aliases, coercion, and disable directives.
// RuleTester registers the selected rule as "test" for disable directives.
func TestPreferRegexpTestReviewEdges(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_regexp_test.PreferRegexpTestRule, []rule_tester.ValidTestCase{
		{Code: "if (text.search(/x/) >= (-0)) {}", FileName: "case.js"},
		{Code: "if (text.search(/x/) >= (0n)) {}", FileName: "case.js"},
		{Code: "if (text.search(/x/) !== -(1_0)) {}", FileName: "case.js"},
		{Code: "if (text.search(/x/) !== -(1n)) {}", FileName: "case.js"},
		{Code: "if (!Boolean(text.match(/x/).length > 0)) {}", FileName: "case.js"},
		{Code: "if (object?.value.match(/x/)) {}", FileName: "case.js"},
		{Code: "if (object?.value.match(/x/)?.length) {}", FileName: "case.js"},
		{Code: "if (!Boolean(object?.value.match(/x/).length > 0)) {}", FileName: "case.js"},
		{Code: "if (object?.regexp.exec(text)) {}", FileName: "case.js"},
		{Code: "if (!Boolean(object?.regexp.exec(text).length > 0)) {}", FileName: "case.js"},
		{Code: "if (!Boolean((object?.value).match(/x/).length > 0)) {}", FileName: "case.js"},
		{Code: "function f(pattern: never) {if (text.match(pattern)) {}}", FileName: "file.ts"},
		// Documented difference: the shared string proof recognizes string & unknown as string.
		{Code: "function f(pattern: string & unknown) {if (text.match(pattern)) {}}", FileName: "file.ts"},
		{Code: "function f(pattern: Array<string>) {if (text.match(pattern)) {}}", FileName: "file.ts"},
		{Code: "function f(pattern: ReadonlyArray<string>) {if (text.match(pattern)) {}}", FileName: "file.ts"},
		{Code: "function f<T extends string>(pattern: T) {if (text.match(pattern)) {}}", FileName: "file.ts"},
		{Code: "const object = {pattern:/x/}; Object.defineProperty(object, \"pattern\", {get(){return \"x\";}}); if(text.match(object.pattern)) {}", FileName: "case.js"},
		{Code: "/* eslint-disable test */ if (text.match(/x/)) {}", FileName: "case.js"},
		{Code: "if (text.match(/x/)) {} // eslint-disable-line test", FileName: "case.js"},
		{Code: "// eslint-disable-next-line test\nif (text.match(/x/)) {}", FileName: "case.js"},
	}, []rule_tester.InvalidTestCase{
		{Code: `if (text.match(new RegExp("x"))) {}`, FileName: "case.js", Globals: map[string]any{"RegExp": "off"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: `if (new RegExp("x").test(text)) {}`}}},
		}},
		{Code: `/* global RegExp:off */ if (text.match(new RegExp("x"))) {}`, FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 29, EndLine: 1, EndColumn: 56, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: `/* global RegExp:off */ if (new RegExp("x").test(text)) {}`}}},
		}},
		{Code: "function read() {return 1;} if (text.match(read())) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 51, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function read() {return 1;} if (read().test(text)) {}"}}},
		}},
		{Code: "function read() {return 1;} if (read().match(/x/)) {}", FileName: "case.js", Output: []string{"function read() {return 1;} if (/x/.test(read())) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "function read() {return 1;} if (text.match(read())) {}", FileName: "case.jsx", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 51, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function read() {return 1;} if (read().test(text)) {}"}}},
		}},
		{Code: "function read() {return 1;} if (read().match(/x/)) {}", FileName: "case.jsx", Output: []string{"function read() {return 1;} if (/x/.test(read())) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "function read() {return 1;} if (text.match(read())) {}", FileName: "case.mjs", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 51, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function read() {return 1;} if (read().test(text)) {}"}}},
		}},
		{Code: "function read() {return 1;} if (read().match(/x/)) {}", FileName: "case.mjs", Output: []string{"function read() {return 1;} if (/x/.test(read())) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "function read() {return 1;} if (text.match(read())) {}", FileName: "case.cjs", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 51, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function read() {return 1;} if (read().test(text)) {}"}}},
		}},
		{Code: "function read() {return 1;} if (read().match(/x/)) {}", FileName: "case.cjs", Output: []string{"function read() {return 1;} if (/x/.test(read())) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 33, EndLine: 1, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) >= (0x0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) >= (0b0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) >= (0o0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) >= (0.0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) >= (0e0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) >= (0x0_0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) !== -(0x1)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) !== -(0b1)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) !== -(0o1)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) !== -(1.0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.search(/x/) !== -(1e0)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.match(/x/)) {}", FileName: "case.js", Output: []string{"if (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.match(/x/)?.length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (/x/.test(text)) {}"}}},
		}},
		{Code: "if (object?.regexp.exec(text)?.length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 20, EndLine: 1, EndColumn: 24, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (object?.regexp.test(text)) {}"}}},
		}},
		{Code: "if ((object?.value).match(/x/)) {}", FileName: "case.js", Output: []string{"if ((/x/).test(object?.value)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if ((object?.value).match(/x/)?.length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if ((/x/).test(object?.value)) {}"}}},
		}},
		{Code: "function f(pattern: unknown) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 35, EndLine: 1, EndColumn: 54, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(pattern: unknown) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "function f(pattern: any) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 31, EndLine: 1, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(pattern: any) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "function f(pattern: RegExp | undefined) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 46, EndLine: 1, EndColumn: 65, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(pattern: RegExp | undefined) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "function f(pattern: RegExp & unknown) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 44, EndLine: 1, EndColumn: 63, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(pattern: RegExp & unknown) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "type Pattern = RegExp; function f(pattern: Pattern) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 58, EndLine: 1, EndColumn: 77, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Pattern = RegExp; function f(pattern: Pattern) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "type Pattern<T> = T; function f(pattern: Pattern<RegExp>) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 64, EndLine: 1, EndColumn: 83, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Pattern<T> = T; function f(pattern: Pattern<RegExp>) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "class Pattern extends RegExp {} function f(pattern: Pattern) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 67, EndLine: 1, EndColumn: 86, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "class Pattern extends RegExp {} function f(pattern: Pattern) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "function f<T extends RegExp>(pattern: T) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 47, EndLine: 1, EndColumn: 66, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f<T extends RegExp>(pattern: T) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "interface Pattern extends RegExp {} function f(pattern: Pattern) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 71, EndLine: 1, EndColumn: 90, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "interface Pattern extends RegExp {} function f(pattern: Pattern) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "type A = B; type B = A; function f(pattern: A) {if (text.match(pattern)) {}}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 53, EndLine: 1, EndColumn: 72, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type A = B; type B = A; function f(pattern: A) {if (pattern.test(text)) {}}"}}},
		}},
		{Code: "const a = b; const b = a; if (text.match(a)) {}", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 31, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const a = b; const b = a; if (a.test(text)) {}"}}},
		}},
		{Code: "const 𝒜 = /x/; if (text.match(𝒜)) {}", FileName: "case.js", Output: []string{"const 𝒜 = /x/; if (𝒜.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 21, EndLine: 1, EndColumn: 35, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "// 😀\nif (text.match(/x/)) {}", FileName: "case.js", Output: []string{"// 😀\nif (/x/.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 2, Column: 5, EndLine: 2, EndColumn: 20, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.match(new RegExp(\"x\", undefined))) {}", FileName: "case.js", Output: []string{"if (new RegExp(\"x\", undefined).test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 43, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.match(new RegExp(/x/g, undefined))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (new RegExp(/x/g, undefined).test(text)) {}"}}},
		}},
		{Code: "if (text.match(new RegExp(/x/g, \"\"))) {}", FileName: "case.js", Output: []string{"if (new RegExp(/x/g, \"\").test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 37, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.match(new RegExp(Symbol.iterator))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (new RegExp(Symbol.iterator).test(text)) {}"}}},
		}},
		{Code: "if (text.match(new RegExp(\"[a&&b]\", \"v\"))) {}", FileName: "case.js", Output: []string{"if (new RegExp(\"[a&&b]\", \"v\").test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 42, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "if (text.match(new RegExp(\"x\", \"uv\"))) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 5, EndLine: 1, EndColumn: 38, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "if (new RegExp(\"x\", \"uv\").test(text)) {}"}}},
		}},
		{Code: "const pattern = /x/; use(pattern); if (text.match(pattern)) {}", FileName: "case.js", Output: []string{"const pattern = /x/; use(pattern); if (pattern.test(text)) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 40, EndLine: 1, EndColumn: 59, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
	})
}

// Mutation cases intentionally avoid upstream's unsafe automatic fixes.
func TestPreferRegexpTestRegExpMutations(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_regexp_test.PreferRegexpTestRule, nil, []rule_tester.InvalidTestCase{
		{Code: "const re = /x/; re[Symbol.match] = () => null; const result = Boolean(\"x\".match(re));", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 71, EndLine: 1, EndColumn: 84, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; re[Symbol.match] = () => null; const result = Boolean(re.test(\"x\"));"}}},
		}},
		{Code: "const re = /x/; const alias = re; alias[Symbol.match] = () => null; if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 73, EndLine: 1, EndColumn: 86, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; const alias = re; alias[Symbol.match] = () => null; if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = new RegExp(\"x\"); Object.defineProperty(re, Symbol.match, {value: () => null}); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 95, EndLine: 1, EndColumn: 108, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = new RegExp(\"x\"); Object.defineProperty(re, Symbol.match, {value: () => null}); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "let re = new RegExp(\"x\"); re.test = () => false; if (re.exec(\"x\")) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 1, Column: 57, EndLine: 1, EndColumn: 61, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "let re = new RegExp(\"x\"); re.test = () => false; if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; re.compile(\"x\", \"g\"); const result = []; for (let i = 0; i < 2; i++) { result.push(Boolean(\"x\".match(re))); }", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 108, EndLine: 1, EndColumn: 121, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; re.compile(\"x\", \"g\"); const result = []; for (let i = 0; i < 2; i++) { result.push(Boolean(re.test(\"x\"))); }"}}},
		}},
		{Code: "const re = new RegExp(\"x\"); re.compile(\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 55, EndLine: 1, EndColumn: 68, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = new RegExp(\"x\"); re.compile(\"x\", \"g\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; const alias = re; alias.compile(\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 64, EndLine: 1, EndColumn: 77, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; const alias = re; alias.compile(\"x\", \"g\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; const alias = re; re.compile(\"x\", \"g\"); if (\"x\".match(alias)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 61, EndLine: 1, EndColumn: 77, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; const alias = re; re.compile(\"x\", \"g\"); if (alias.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; const first = re; const alias = first; re.compile(\"x\", \"g\"); if (\"x\".match(alias)) {} if (\"x\".match(first)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 82, EndLine: 1, EndColumn: 98, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; const first = re; const alias = first; re.compile(\"x\", \"g\"); if (alias.test(\"x\")) {} if (\"x\".match(first)) {}"}}},
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 107, EndLine: 1, EndColumn: 123, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; const first = re; const alias = first; re.compile(\"x\", \"g\"); if (\"x\".match(alias)) {} if (first.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; const name = \"com\" + \"pile\"; re[name](\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 70, EndLine: 1, EndColumn: 83, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; const name = \"com\" + \"pile\"; re[name](\"x\", \"g\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; re.compile?.(\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 45, EndLine: 1, EndColumn: 58, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; re.compile?.(\"x\", \"g\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; (re as RegExp)!.compile(\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 56, EndLine: 1, EndColumn: 69, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; (re as RegExp)!.compile(\"x\", \"g\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; let alias; alias = re; alias.compile(\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 69, EndLine: 1, EndColumn: 82, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; let alias; alias = re; alias.compile(\"x\", \"g\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; re.compile(\"x\", \"y\"); if (\"x\".search(re) !== -1) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 1, Column: 43, EndLine: 1, EndColumn: 57, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const re = /x/; re.compile(\"x\", \"y\"); if (re.test(\"x\")) {}"}}},
		}},
		{Code: "const re = /x/; other.compile(\"x\", \"g\"); if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{"const re = /x/; other.compile(\"x\", \"g\"); if (re.test(\"x\")) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 46, EndLine: 1, EndColumn: 59, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const re = /x/; { const re = /y/; re.compile(\"y\", \"g\"); } if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{"const re = /x/; { const re = /y/; re.compile(\"y\", \"g\"); } if (re.test(\"x\")) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 63, EndLine: 1, EndColumn: 76, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
		{Code: "const re = /x/; const alias = re; if (\"x\".match(alias)) {} if (\"x\".match(re)) {}", FileName: "case.js", Output: []string{"const re = /x/; const alias = re; if (alias.test(\"x\")) {} if (re.test(\"x\")) {}"}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 39, EndLine: 1, EndColumn: 55, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 64, EndLine: 1, EndColumn: 77, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
		}},
	})
}

func TestPreferRegexpTestCyclicTypesAndMixedUnions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_regexp_test.PreferRegexpTestRule, []rule_tester.ValidTestCase{
		// Cyclic heritage pruned by tsgo's base-type resolution (TS2310/TS2506) terminates cleanly and classifies as non-RegExp.
		// Note: for generic GA/GB, tsgo normalizes base resolution to the declared interface (matching non-generic A/B) rather than
		// tsc's getBaseTypes(TypeReference) cycle overflow.
		{Code: "interface A extends B {} interface B extends A {} function f(pattern: A) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "interface A extends B {} interface B extends A, RegExp {} function f(pattern: A) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "class A extends B {} class B extends A {} function f(pattern: A) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "interface GA<T> extends GB<T[]> {} interface GB<T> extends GA<T[]> {} function f(pattern: GA<number>) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		// Non-recursive non-RegExp base stays silent.
		{Code: "interface CustomBase {\n  test(text: string): boolean;\n}\ninterface CustomPattern extends CustomBase {\n  [Symbol.match](text: string): RegExpMatchArray | null;\n}\nexport function check(text: string, pattern: CustomPattern) {\n  if (text.match(pattern)) {}\n}", FileName: "file.ts"},
		// Non-cyclic unknown type-parameter base still resolves to non-RegExp (matching upstream Unicorn).
		{Code: "type Id<T> = T;\ninterface AnyBase<T extends any> extends Id<T> {}\nexport function check(text: string, pattern: AnyBase<any>) {\n  if (text.match(pattern)) {}\n}", FileName: "file.ts"},
		// Cyclic base with a positive RegExp sibling classifies as RegExp (not unknown), so receiver position stays silent.
		{Code: "type Id<T> = T;\ninterface CyclicRegExp<T extends CyclicRegExp<any>> extends Id<T>, RegExp {}\nexport function check(pattern: CyclicRegExp<any>) {\n  if (pattern.match(/x/)) {}\n}", FileName: "file.ts"},
		// Aliased / inferred mixed unions must preserve exact checkerType parity.
		{Code: "type P = string | RegExp; function f(pattern: P) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "type P = string | RegExp | number; function f(pattern: P) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "type Q = RegExp | number; function f(text: Q) { if (text.match(/x/)) {} }", FileName: "file.ts"},
		// Template literal and string-mapping types stay silent in pattern position and union receiver positions;
		// non-asserted template literal parameters also stay silent (matching upstream Unicorn v79).
		{Code: "type Path = `/${string}`; export function check(text: string, pattern: Path) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "export function check(text: string, pattern: Uppercase<string>) { if (text.match(pattern)) {} }", FileName: "file.ts"},
		{Code: "type Path = `/${string}`;\ninterface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(item: Path | Matcher) {\n  if (item.match(/x/)) return true;\n  return false;\n}", FileName: "file.ts"},
		{Code: "type Path = `/${string}`;\ninterface Matcher {\n  search(re: RegExp): number;\n}\nexport function check(item: Path | Matcher) {\n  if (item.search(/x/) !== -1) return true;\n  return false;\n}", FileName: "file.ts"},
		{Code: "interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(item: Uppercase<string> | Matcher) {\n  if (item.match(/x/)) return true;\n  return false;\n}", FileName: "file.ts"},
		{Code: "type Path = `/${string}`;\nexport function check(path: Path) {\n  if (path.match(/x/)) return true;\n  return false;\n}", FileName: "file.ts"},
		{Code: "type Path = `/${string}`;\nexport function check(path: Path) {\n  if (/x/.exec(path)) return true;\n  return false;\n}", FileName: "file.ts"},
	}, []rule_tester.InvalidTestCase{
		// Unresolved recursive base on receiver with custom match() withholds automatic --fix and offers a suggestion instead.
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(item: Matcher<any>) {\n  if (item.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(item: Matcher<any>) {\n  if (/x/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		// Cyclic receiver on custom search() also withholds automatic --fix while offering a suggestion.
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  search(re: RegExp): number;\n}\nexport function check(item: Matcher<any>) {\n  if (item.search(/x/) !== -1) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 6, Column: 7, EndLine: 6, EndColumn: 23, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  search(re: RegExp): number;\n}\nexport function check(item: Matcher<any>) {\n  if (/x/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		// Cyclic receiver propagated through union, const alias, type assertion, and conditional also withholds automatic --fix.
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(item: Matcher<any> | string) {\n  if (item.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(item: Matcher<any> | string) {\n  if (/x/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(raw: any) {\n  const item: Matcher<any> = raw;\n  if (item.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 7, Column: 7, EndLine: 7, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(raw: any) {\n  const item: Matcher<any> = raw;\n  if (/x/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(raw: any) {\n  if ((raw as Matcher<any>).match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 39, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(raw: any) {\n  if ((/x/).test(raw as Matcher<any>)) return true;\n  return false;\n}"}}},
			},
		},
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(raw: unknown) {\n  if ((raw as Matcher<any>).match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 39, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(raw: unknown) {\n  if ((/x/).test(raw as Matcher<any>)) return true;\n  return false;\n}"}}},
			},
		},
		// Typed const with a cyclic union and mixed conditional initializer still withholds unsafe autofix.
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): RegExpMatchArray | null;\n}\nexport function check(useString: boolean) {\n  const item: string | Matcher<any> = useString ? \"x\" : { match: (re: RegExp) => \"x\".match(re) };\n  if (item.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 7, Column: 7, EndLine: 7, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): RegExpMatchArray | null;\n}\nexport function check(useString: boolean) {\n  const item: string | Matcher<any> = useString ? \"x\" : { match: (re: RegExp) => \"x\".match(re) };\n  if (/x/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		// Mixed conditional asserted to a cyclic union also withholds unsafe autofix.
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): RegExpMatchArray | null;\n}\nexport function check(useString: boolean) {\n  if (((useString ? \"x\" : { match: (re: RegExp) => \"x\".match(re) }) as string | Matcher<any>).match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 105, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): RegExpMatchArray | null;\n}\nexport function check(useString: boolean) {\n  if ((/x/).test((useString ? \"x\" : { match: (re: RegExp) => \"x\".match(re) }) as string | Matcher<any>)) return true;\n  return false;\n}"}}},
			},
		},
		// Narrowing a cyclic union const back to string restores the automatic fix at the narrowed site.
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): RegExpMatchArray | null;\n}\nexport function check(useString: boolean) {\n  const item: string | Matcher<any> = useString ? \"x\" : { match: (re: RegExp) => \"x\".match(re) };\n  if (typeof item === \"string\" && item.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): RegExpMatchArray | null;\n}\nexport function check(useString: boolean) {\n  const item: string | Matcher<any> = useString ? \"x\" : { match: (re: RegExp) => \"x\".match(re) };\n  if (typeof item === \"string\" && /x/.test(item)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 7, Column: 35, EndLine: 7, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		// Template literal and string-mapping assertions keep diagnostics and automatic fixes.
		{
			Code:     "type Path = `/${string}`;\nexport function check(raw: unknown) {\n  if ((raw as Path).match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"type Path = `/${string}`;\nexport function check(raw: unknown) {\n  if ((/x/).test(raw as Path)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 3, Column: 7, EndLine: 3, EndColumn: 31, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "type Path = `/${string}`;\nexport function check(raw: unknown) {\n  if ((raw as Path).search(/x/) !== -1) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"type Path = `/${string}`;\nexport function check(raw: unknown) {\n  if ((/x/).test(raw as Path)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 3, Column: 7, EndLine: 3, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "type Path = `/${string}`;\nexport function check(raw: unknown) {\n  if (/x/.exec(raw as Path)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"type Path = `/${string}`;\nexport function check(raw: unknown) {\n  if (/x/.test(raw as Path)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 3, Column: 11, EndLine: 3, EndColumn: 15, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "export function check(raw: unknown) {\n  if ((raw as Uppercase<string>).match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(raw: unknown) {\n  if ((/x/).test(raw as Uppercase<string>)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 2, Column: 7, EndLine: 2, EndColumn: 44, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "export function check(raw: unknown) {\n  if ((raw as Uppercase<string>).search(/x/) !== -1) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(raw: unknown) {\n  if ((/x/).test(raw as Uppercase<string>)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 2, Column: 7, EndLine: 2, EndColumn: 45, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "export function check(raw: unknown) {\n  if (/x/.exec(raw as Uppercase<string>)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(raw: unknown) {\n  if (/x/.test(raw as Uppercase<string>)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 2, Column: 11, EndLine: 2, EndColumn: 15, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		// Standalone string-mapping parameters keep diagnostics and automatic fixes (matching upstream Unicorn v79).
		{
			Code:     "export function check(text: Uppercase<string>) {\n  if (text.search(/x/) !== -1) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(text: Uppercase<string>) {\n  if (/x/.test(text)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 2, Column: 7, EndLine: 2, EndColumn: 23, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "export function check(text: Uppercase<string>) {\n  if (text.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(text: Uppercase<string>) {\n  if (/x/.test(text)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 2, Column: 7, EndLine: 2, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "export function check(text: Uppercase<string>) {\n  if (/x/.exec(text)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(text: Uppercase<string>) {\n  if (/x/.test(text)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "regexp-exec", Message: "Prefer `.test(…)` over `.exec(…)`.", Line: 2, Column: 11, EndLine: 2, EndColumn: 15, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "export function check(text: Lowercase<string>) {\n  if (text.search(/x/) !== -1) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(text: Lowercase<string>) {\n  if (/x/.test(text)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 2, Column: 7, EndLine: 2, EndColumn: 23, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		// Mixed conditional receivers (string-mapping + custom matcher) withhold unsafe autofix and offer a suggestion instead.
		{
			Code:     "interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  const item = flag ? text : obj;\n  if (item.match(/X/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  const item = flag ? text : obj;\n  if (/X/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		{
			Code:     "interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  if ((flag ? text : obj).match(/X/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 5, Column: 7, EndLine: 5, EndColumn: 37, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  if ((/X/).test(flag ? text : obj)) return true;\n  return false;\n}"}}},
			},
		},
		{
			Code:     "interface Matcher {\n  search(re: RegExp): number;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  const item = flag ? text : obj;\n  if (item.search(/X/) !== -1) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-search", Message: "Prefer `RegExp#test(…)` over `String#search(…)` when checking for existence.", Line: 6, Column: 7, EndLine: 6, EndColumn: 23, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "interface Matcher {\n  search(re: RegExp): number;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  const item = flag ? text : obj;\n  if (/X/.test(item)) return true;\n  return false;\n}"}}},
			},
		},
		// String-only conditionals and narrowed mixed conditionals still receive automatic fixes.
		{
			Code:     "export function check(flag: boolean, text1: Uppercase<string>, text2: string) {\n  const item = flag ? text1 : text2;\n  if (item.match(/X/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(flag: boolean, text1: Uppercase<string>, text2: string) {\n  const item = flag ? text1 : text2;\n  if (/X/.test(item)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 3, Column: 7, EndLine: 3, EndColumn: 22, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  const item = flag ? text : obj;\n  if (typeof item === \"string\" && item.match(/X/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"interface Matcher {\n  match(re: RegExp): boolean;\n}\nexport function check(flag: boolean, text: Uppercase<string>, obj: Matcher) {\n  const item = flag ? text : obj;\n  if (typeof item === \"string\" && /X/.test(item)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 35, EndLine: 6, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		{
			Code:     "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(cond: boolean, item: Matcher<any>, text: string) {\n  if ((cond ? item : text).match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 6, Column: 7, EndLine: 6, EndColumn: 38, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Matcher<T extends Matcher<any>> extends Id<T> {\n  match(re: RegExp): boolean;\n}\nexport function check(cond: boolean, item: Matcher<any>, text: string) {\n  if ((/x/).test(cond ? item : text)) return true;\n  return false;\n}"}}},
			},
		},
		// Normal string receiver still receives an automatic fix.
		{
			Code:     "export function check(str: string) {\n  if (str.match(/x/)) return true;\n  return false;\n}",
			FileName: "file.ts",
			Output:   []string{"export function check(str: string) {\n  if (/x/.test(str)) return true;\n  return false;\n}"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 2, Column: 7, EndLine: 2, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{}},
			},
		},
		// Unresolved recursive base via type-parameter alias falls back to unknown and preserves the suggestion (hits declared cycle guard).
		{
			Code:     "type Id<T> = T;\ninterface Pattern<T extends Pattern<any>> extends Id<T> {\n  test(text: string): boolean;\n  [Symbol.match](text: string): RegExpMatchArray | null;\n}\nexport function check(text: string, pattern: Pattern<any>) {\n  if (text.match(pattern)) {}\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 7, Column: 7, EndLine: 7, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Pattern<T extends Pattern<any>> extends Id<T> {\n  test(text: string): boolean;\n  [Symbol.match](text: string): RegExpMatchArray | null;\n}\nexport function check(text: string, pattern: Pattern<any>) {\n  if (pattern.test(text)) {}\n}"}}},
			},
		},
		// Self-instantiated recursive base hits the direct visited[t] guard and propagates the unresolved cycle as unknown.
		{
			Code:     "type Id<T> = T;\ninterface Pattern<T extends Pattern<T>> extends Id<T> {}\nexport function check<U extends Pattern<U>>(text: string, pattern: Pattern<U>) {\n  if (text.match(pattern)) {}\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 4, Column: 7, EndLine: 4, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Pattern<T extends Pattern<T>> extends Id<T> {}\nexport function check<U extends Pattern<U>>(text: string, pattern: Pattern<U>) {\n  if (pattern.test(text)) {}\n}"}}},
			},
		},
		// Recursive base through an intersection constraint still propagates the unresolved cycle as unknown.
		{
			Code:     "type Id<T> = T;\ninterface Pattern<T extends Pattern<any> & { tag: number }> extends Id<T> {}\nexport function check(text: string, pattern: Pattern<any>) {\n  if (text.match(pattern)) {}\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 4, Column: 7, EndLine: 4, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface Pattern<T extends Pattern<any> & { tag: number }> extends Id<T> {}\nexport function check(text: string, pattern: Pattern<any>) {\n  if (pattern.test(text)) {}\n}"}}},
			},
		},
		// Explicit RegExp base control reports string-match.
		{
			Code:     "interface SubPattern extends RegExp {}\nexport function check(text: string, pattern: SubPattern) {\n  if (text.match(pattern)) {}\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 3, Column: 7, EndLine: 3, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "interface SubPattern extends RegExp {}\nexport function check(text: string, pattern: SubPattern) {\n  if (pattern.test(text)) {}\n}"}}},
			},
		},
		// Cyclic base with a positive RegExp sibling still reports string-match.
		{
			Code:     "type Id<T> = T;\ninterface CyclicRegExp<T extends CyclicRegExp<any>> extends Id<T>, RegExp {}\nexport function check(text: string, pattern: CyclicRegExp<any>) {\n  if (text.match(pattern)) {}\n}",
			FileName: "file.ts",
			Output:   []string{},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 4, Column: 7, EndLine: 4, EndColumn: 26, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Id<T> = T;\ninterface CyclicRegExp<T extends CyclicRegExp<any>> extends Id<T>, RegExp {}\nexport function check(text: string, pattern: CyclicRegExp<any>) {\n  if (pattern.test(text)) {}\n}"}}},
			},
		},
		// Mutually recursive type parameters must terminate cleanly as unknown.
		{Code: "function f<T extends U, U extends T>(pattern: T) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 56, EndLine: 1, EndColumn: 75, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f<T extends U, U extends T>(pattern: T) { if (pattern.test(text)) {} }"}}},
		}},
		// Interface extending both a cyclic hierarchy and RegExp resolves to RegExp without stack overflow.
		{Code: "interface A extends B {} interface B extends A {} interface C extends A, RegExp {} function f(pattern: C) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 113, EndLine: 1, EndColumn: 132, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "interface A extends B {} interface B extends A {} interface C extends A, RegExp {} function f(pattern: C) { if (pattern.test(text)) {} }"}}},
		}},
		// Aliased RegExp | number pattern still receives a suggestion.
		{Code: "type Q = RegExp | number; function f(pattern: Q) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 56, EndLine: 1, EndColumn: 75, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Q = RegExp | number; function f(pattern: Q) { if (pattern.test(text)) {} }"}}},
		}},
		// Unconstrained type parameter in union or intersection remains unknown.
		{Code: "function f<T>(pattern: string | T) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 42, EndLine: 1, EndColumn: 61, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f<T>(pattern: string | T) { if (pattern.test(text)) {} }"}}},
		}},
		{Code: "function f<T>(pattern: T & number) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 42, EndLine: 1, EndColumn: 61, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f<T>(pattern: T & number) { if (pattern.test(text)) {} }"}}},
		}},
		{Code: "type Mix<T> = string | (number & T); function f<T>(pattern: Mix<T>) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 75, EndLine: 1, EndColumn: 94, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type Mix<T> = string | (number & T); function f<T>(pattern: Mix<T>) { if (pattern.test(text)) {} }"}}},
		}},
		{Code: "type StrInter<T> = string & T; function f<T>(pattern: StrInter<T>) { if (text.match(pattern)) {} }", FileName: "file.ts", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "string-match", Message: "Prefer `RegExp#test(…)` over `String#match(…)`.", Line: 1, Column: 74, EndLine: 1, EndColumn: 93, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "type StrInter<T> = string & T; function f<T>(pattern: StrInter<T>) { if (pattern.test(text)) {} }"}}},
		}},
	})
}

func TestPreferRegexpTestZeroAllocsWhenSkippedByFileGate(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/plain.ts",
		PathKey:  "/plain.ts",
	}, `export const value = "hello"; export function greet(name: string) { return value + name; }`, core.ScriptKindTS)
	ctx := rule.RuleContext{SourceFile: sourceFile}.WithFileCache(rule.NewFileCache())
	if listeners := prefer_regexp_test.PreferRegexpTestRule.Run(ctx, nil); len(listeners) != 0 {
		t.Fatalf("plain file registered %d listeners, want 0", len(listeners))
	}
	allocs := testing.AllocsPerRun(50, func() {
		if listeners := prefer_regexp_test.PreferRegexpTestRule.Run(ctx, nil); len(listeners) != 0 {
			t.Fatalf("plain file registered %d listeners, want 0", len(listeners))
		}
	})
	if allocs != 0 {
		t.Fatalf("skipped file PreferRegexpTestRule.Run allocated %.0f times, want 0", allocs)
	}
}
