package no_loop_func

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoLoopFuncExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoLoopFuncRule,
		[]rule_tester.ValidTestCase{
			{Code: `const f = () => 1; function g() { return 2; }`},
			{Code: `for (var i = 0; i < 10; i++) { (function() { return i; })(); }`},
		},
		[]rule_tester.InvalidTestCase{
			// Nested function inside a skipped IIFE still sees the enclosing loop via lazy SkippedIIFEs.
			{
				Code: `for (var i = 0; i < 10; i++) { (function() { return function() { return i; }; })(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unsafeRefs", Line: 1, Column: 53},
				},
			},
		},
	)
}
