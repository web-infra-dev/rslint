package prefer_expect_resolves_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/prefer_expect_resolves"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferExpectResolvesExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_expect_resolves.PreferExpectResolvesRule, nil, []rule_tester.InvalidTestCase{
		{
			Code: `
        it('keeps parens around awaited argument', async () => {
          const myPromise = Promise.resolve(true);

          expect(await (myPromise)).toBe(true);
        });
      `,
			Output: []string{`
        it('keeps parens around awaited argument', async () => {
          const myPromise = Promise.resolve(true);

          await expect((myPromise)).resolves.toBe(true);
        });
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 5, Column: 18, EndColumn: 35},
			},
		},
		{
			Code: `
        it('unwraps extra parens around await expression', async () => {
          const myPromise = Promise.resolve(true);

          expect((await myPromise)).toBe(true);
        });
      `,
			Output: []string{`
        it('unwraps extra parens around await expression', async () => {
          const myPromise = Promise.resolve(true);

          await expect((myPromise)).resolves.toBe(true);
        });
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 5, Column: 19, EndColumn: 34},
			},
		},
		{
			Code: `
        declare const value: { then?: (resolve: (value: number) => void) => void };
        async function check() {
          expect(await value).toBeDefined();
        }
      `,
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 4, Column: 18, EndColumn: 29},
			},
		},
		{
			Code: `
        declare const value: { then: ((resolve: (value: number) => void) => void) | undefined };
        async function check() {
          expect(await value).toBeDefined();
        }
      `,
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 4, Column: 18, EndColumn: 29},
			},
		},
		{
			Code: `async function f() { return(expect(await p).toBe(1)); }`,
			Output: []string{
				`async function f() { return await (expect(p).resolves.toBe(1)); }`,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 1, Column: 36, EndColumn: 43},
			},
		},
		{
			Code: `async function f() { void(expect(await p).toBe(1)); }`,
			Output: []string{
				`async function f() { void await (expect(p).resolves.toBe(1)); }`,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 1, Column: 34, EndColumn: 41},
			},
		},
		{
			// Mutually cyclic union constraints terminate cleanly without stack
			// overflow (circular constraint resolves to nil, matching unconstrained T).
			Code: `
        async function f<T extends U | Promise<number>, U extends T | Promise<number>>(p: T) {
          expect(await p).toBe(1);
        }
      `,
			Output: []string{`
        async function f<T extends U | Promise<number>, U extends T | Promise<number>>(p: T) {
          await expect(p).resolves.toBe(1);
        }
      `},
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 3, Column: 18, EndColumn: 25},
			},
		},
		{
			// Union containing a circularly constrained type parameter exercises
			// strictThenableType directly and disables autofix cleanly.
			Code: `
        async function f<T extends U | Promise<number>, U extends T | Promise<number>>(p: T | Promise<number>) {
          expect(await p).toBe(1);
        }
      `,
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 3, Column: 18, EndColumn: 25},
			},
		},
		{
			// Intersection containing a circularly constrained type parameter and
			// Promise<number> resolves as strictly thenable and emits the autofix.
			Code: `
        async function f<T extends U & Promise<number>, U extends T & Promise<number>>(p: T & Promise<number>) {
          expect(await p).toBe(1);
        }
      `,
			Output: []string{`
        async function f<T extends U & Promise<number>, U extends T & Promise<number>>(p: T & Promise<number>) {
          await expect(p).resolves.toBe(1);
        }
      `},
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 3, Column: 18, EndColumn: 25},
			},
		},
		{
			// Non-cyclic diamond DAG of Promise constraints must still resolve as
			// strictly thenable and emit the autofix.
			Code: `
        async function f<C extends Promise<number>, A extends C, B extends C, T extends A | B>(p: T) {
          expect(await p).toBe(1);
        }
      `,
			Output: []string{`
        async function f<C extends Promise<number>, A extends C, B extends C, T extends A | B>(p: T) {
          await expect(p).resolves.toBe(1);
        }
      `},
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "expectResolves", Line: 3, Column: 18, EndColumn: 25},
			},
		},
	})
}
