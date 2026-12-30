package no_standalone_expect_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/no_standalone_expect"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoStandaloneExpectRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_standalone_expect.NoStandaloneExpectRule,
		[]rule_tester.ValidTestCase{
			{Code: `expect.any(String)`},
			{Code: `expect.extend({})`},
			{Code: `expect.not.stringContaining("value")`},
			{Code: `describe("a test", () => { it("an it", () => {expect(1).toBe(1); }); });`},
			{Code: `describe("a test", () => { it("an it", () => { const func = () => { expect(1).toBe(1); }; }); });`},
			{Code: `describe("a test", () => { const func = () => { expect(1).toBe(1); }; });`},
			{Code: `describe("a test", () => { function func() { expect(1).toBe(1); }; });`},
			{Code: `describe("a test", () => { const func = function(){ expect(1).toBe(1); }; });`},
			{Code: `it("an it", () => expect(1).toBe(1))`},
			{Code: `const func = function(){ expect(1).toBe(1); };`},
			{Code: `const func = () => expect(1).toBe(1);`},
			{Code: `{}`},
			{Code: `it.each([1, true])("trues", value => { expect(value).toBe(true); });`},
			{Code: `it.each([1, true])("trues", value => { expect(value).toBe(true); }); it("an it", () => { expect(1).toBe(1) });`},
			{Code: `
      it.each` + "`" + `
        num   | value
        ${1} | ${true}
      ` + "`" + `('trues', ({ value }) => {
        expect(value).toBe(true);
      });
    `},
			{Code: "(it.each`value\n${1}`)('case', ({ value }) => expect(value).toBe(1));"},
			// Static tagged expect call inside a template scope must not pop the enclosing scope.
			{Code: "myEach`value\n${1}`('case', () => { expect.any`foo`(); expect(1).toBe(1); });"},
			{Code: `it.only("an only", value => { expect(value).toBe(true); });`},
			{Code: `it.concurrent("an concurrent", value => { expect(value).toBe(true); });`},
			{Code: `describe.each([1, true])("trues", value => { it("an it", () => expect(value).toBe(true) ); });`},
			{Code: `const helpers = { assert() { expect(1).toBe(1); } };`},
			{Code: `class Helper { assert() { expect(1).toBe(1); } get value() { expect(1).toBe(1); return 1; } }`},
			{
				Code: `
        describe('scenario', () => {
          const t = Math.random() ? it.only : it;
          t('testing', () => expect(true));
        });
      `,
				Options: []interface{}{
					map[string]interface{}{"additionalTestBlockFunctions": []interface{}{"t"}},
				},
			},
			{
				Code: `
        each([
          [1, 1, 2],
          [1, 2, 3],
          [2, 1, 3],
        ]).test('returns the result of adding %d to %d', (a, b, expected) => {
          expect(a + b).toBe(expected);
        });
      `,
				Options: []interface{}{
					map[string]interface{}{"additionalTestBlockFunctions": []interface{}{"each.test"}},
				},
			},
			// A nested registration with no inline callback must not close the
			// scope of the test it sits in, whichever form leaves it without one.
			{Code: `test('outer', () => { test.todo('inner'); expect(1).toBe(1); });`},
			{Code: `test('outer', () => { test('inner', callback); expect(1).toBe(1); }); function callback() {}`},
			{Code: `describe('d', () => { test('outer', () => { test.todo('inner'); expect(1).toBe(1); }); });`},
			{Code: `test.each([1])('outer', value => { test.todo('inner'); expect(value).toBe(1); });`},
			{
				Code: `test('outer', () => { t('inner'); expect(1).toBe(1); });`,
				Options: []interface{}{
					map[string]interface{}{"additionalTestBlockFunctions": []interface{}{"t"}},
				},
			},
			// A registration's arguments belong to the test block it opens, which
			// is where upstream also allows an assertion.
			{Code: `test.todo(expect(1).toBe(1));`},
			{Code: `test('case', expect(1).toBe(1), () => {});`},
			{Code: `test('case', { timeout: expect(1).toBe(1) }, () => {});`},
			{Code: `test('case', () => {}, expect(1).toBe(1));`},
			{Code: `describe('d', () => { test('case', expect(1).toBe(1), () => {}); });`},
			// Same asymmetry in the arrow branch: an arrow passed to a call opens
			// no scope, so its exit must not close the enclosing arrow's.
			{Code: `const outer = () => foo(() => {}) || expect(1).toBe(1);`},
			// A tagged template returns the function that registers the cases, so
			// the callback of the call it tags is inside the template scope.
			{
				Code: `
        myEach` + "`" + `
          value
          ${1}
        ` + "`" + `('case', value => {
          expect(value).toBe(1);
        });
      `,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: "(() => {})('testing', () => expect(true).toBe(false))",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 29, EndColumn: 53},
				},
			},
			{
				Code: `expect.hasAssertions()`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 1, EndColumn: 23},
				},
			},
			{
				Code: `expect().hasAssertions()`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 1, EndColumn: 25},
				},
			},
			{
				Code: `
        describe('scenario', () => {
          const t = Math.random() ? it.only : it;
          t('testing', () => expect(true).toBe(false));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 4, Column: 30, EndColumn: 54},
				},
			},
			{
				Code: `
        each([
          [1, 1, 2],
          [1, 2, 3],
          [2, 1, 3],
        ]).test('returns the result of adding %d to %d', (a, b, expected) => {
          expect(a + b).toBe(expected);
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 7, Column: 11, EndColumn: 39},
				},
			},
			{
				Code: `
        each([
          [1, 1, 2],
          [1, 2, 3],
          [2, 1, 3],
        ]).test('returns the result of adding %d to %d', (a, b, expected) => {
          expect(a + b).toBe(expected);
        });
      `,
				Options: []interface{}{
					map[string]interface{}{"additionalTestBlockFunctions": []interface{}{"each"}},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 7, Column: 11, EndColumn: 39},
				},
			},
			{
				Code: `
        each([
          [1, 1, 2],
          [1, 2, 3],
          [2, 1, 3],
        ]).test('returns the result of adding %d to %d', (a, b, expected) => {
          expect(a + b).toBe(expected);
        });
      `,
				Options: []interface{}{
					map[string]interface{}{"additionalTestBlockFunctions": []interface{}{"test"}},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 7, Column: 11, EndColumn: 39},
				},
			},
			{
				Code: `describe("a test", () => { expect(1).toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 28, EndColumn: 45},
				},
			},
			{
				Code: `describe("a test", () => expect(1).toBe(1));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 26, EndColumn: 43},
				},
			},
			{
				Code: `describe("a test", () => { const func = () => { expect(1).toBe(1); }; expect(1).toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 71, EndColumn: 88},
				},
			},
			{
				Code: `describe("a test", () => {  it(() => { expect(1).toBe(1); }); expect(1).toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 63, EndColumn: 80},
				},
			},
			{
				Code: `expect(1).toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 1, EndColumn: 18},
				},
			},
			{
				Code: `{expect(1).toBe(1)}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 2, EndColumn: 19},
				},
			},
			{
				Code: `it.each([1, true])("trues", value => { expect(value).toBe(true); }); expect(1).toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 70, EndColumn: 87},
				},
			},
			{
				Code: `it.only("an only", () => { expect(1).toBe(1); }); expect(2).toBe(2);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 51, EndColumn: 68},
				},
			},
			{
				Code: `describe.each([1, true])("trues", value => { expect(value).toBe(true); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 46, EndColumn: 70},
				},
			},
			{
				Code: `
        describe.each` + "`" + `
          num   | value
          ${1} | ${true}
        ` + "`" + `('trues', ({ value }) => {
          expect(value).toBe(true);
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 6, Column: 11, EndColumn: 35},
				},
			},
			{
				Code: `
        it.each` + "`" + `
          num   | value
          ${1} | ${true}
        ` + "`" + `('trues', ({ value }) => {
          expect(value).toBe(true);
        });

        expect(1).toBe(1);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 9, Column: 9, EndColumn: 26},
				},
			},
			{
				Code: `
        import { expect as pleaseExpect } from '@jest/globals';

        describe("a test", () => { pleaseExpect(1).toBe(1); });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 4, Column: 36, EndColumn: 59},
				},
			},
			{
				Code: `
        import { expect as pleaseExpect } from '@jest/globals';

        beforeEach(() => pleaseExpect.hasAssertions());
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 4, Column: 26, EndColumn: 54},
				},
			},
			{
				Code: "expect`hello`.toHaveLength(1);",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 1, EndColumn: 30},
				},
			},
			{
				Code: `describe("suite", (() => { expect(1).toBe(1); }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 28, EndColumn: 45},
				},
			},
			{
				Code: `describe("suite", (() => expect(1).toBe(1)));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 1, Column: 26, EndColumn: 43},
				},
			},
			{
				Code: "(describe.each`value\n${1}`)(\"suite\", ({ value }) => expect(value).toBe(1));",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 2, Column: 32, EndColumn: 53},
				},
			},
			{
				Code: "describe.each`value\n${1}`(\"suite\", ({ value }) => expect(value).toBe(1));",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedExpect", Line: 2, Column: 31, EndColumn: 52},
				},
			},
		},
	)
}

func TestJestNoStandaloneExpectChainedPromiseLinear(t *testing.T) {
	run := func(n int) (int, float64) {
		code := `test("batch", () => Promise.resolve()` + strings.Repeat(`.then(() => expect(1).toBe(1))`, n) + `);`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jest-standalone-chain.ts",
			PathKey:  "/jest-standalone-chain.ts",
		}, code, core.ScriptKindTS)

		diagCount := 0
		allocs := testing.AllocsPerRun(2, func() {
			diagCount = 0
			ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache()).WithReporter(
				no_standalone_expect.NoStandaloneExpectRule.Name,
				rule.SeverityError,
				func(rule.RuleDiagnostic) { diagCount++ },
			)
			listeners := no_standalone_expect.NoStandaloneExpectRule.Run(ctx, nil)
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if fn := listeners[node.Kind]; fn != nil {
					fn(node)
				}
				return node.ForEachChild(visit)
			}
			sf.AsNode().ForEachChild(visit)
		})
		return diagCount, allocs
	}

	d128, a128 := run(128)
	d256, a256 := run(256)
	if d128 != 0 || d256 != 0 {
		t.Fatalf("diagnostics = (%d, %d), want (0, 0)", d128, d256)
	}
	if a256 > a128*3 {
		t.Fatalf("non-linear allocations: n=128 -> %.0f, n=256 -> %.0f", a128, a256)
	}
}
