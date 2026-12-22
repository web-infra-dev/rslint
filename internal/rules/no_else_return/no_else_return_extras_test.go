package no_else_return

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// TestNoElseReturnExtras locks in branches and edge shapes that the upstream
// test suite doesn't exercise. Each case carries an inline comment pointing at
// the specific branch / Dimension 4 row it covers, so future refactors can't
// silently regress them without breaking a named lock-in.
func TestNoElseReturnExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoElseReturnRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: receiver / expression wrappers ----
			// N/A: the rule does not inspect receiver, member, call, or literal
			// expression children; only statement/control-flow shape matters.

			// ---- Dimension 4: access / key forms ----
			// N/A: the rule does not inspect object/class property keys.

			// ---- Dimension 4: declaration/container forms ----
			{Code: `const f = () => { if (a) { foo(); } else { return 1; } };`},
			{Code: `class C { m() { if (a) { foo(); } else { return 1; } } }`},
			{Code: `async function f() { if (a) { foo(); } else { return 1; } }`},
			{Code: `function *f() { if (a) { foo(); } else { return 1; } }`},

			// ---- Dimension 4: nesting / traversal boundaries ----
			// Locks in upstream checkIfWithoutElse parent guard: an if in a
			// single-statement position cannot be safely split into two statements.
			{Code: `function f() { while (foo) if (bar) return; else baz(); }`},
			// Locks in upstream checkIfWithoutElse early return: no alternate
			// means the rule must not continue walking the chain.
			{Code: `function f() { if (bar) return; }`},

			// ---- Dimension 4: graceful degradation ----
			{Code: `function f() { if (bar) {} else {} }`},
			{Code: `function f() { if (bar) { return; } }`},
			{Code: `declare function f(): void;`},
			{Code: `abstract class C { abstract m(): void }`},

			// ---- Real-user: eslint/eslint#3015 else-if false positive ----
			{Code: `function f() { if (x) { doOneThing(); } else if (y) { return true; } else { doAnotherThing(); } }`},
			// ---- Real-user: eslint/eslint#9228 default allowElseIf behavior ----
			{Code: `const res = (() => { if (error) { return "It failed"; } else if (loading) { return "Still loading"; } return result; })();`},
			// ---- Real-user: eslint/eslint#15496 break/continue are intentionally not return ----
			{Code: `function f(list) { for (const item of list) { if (foo) { if (a) { break; } else { return item; } } if (bar) { if (a) { continue; } else { return item; } } } }`},

			// Locks in upstream checkIfWithElse arm: no alternate means no report
			// even when allowElseIf is disabled.
			{Code: `function f() { if (bar) return; }`, Options: []any{map[string]interface{}{"allowElseIf": false}}},
			// ---- Options contract: empty object keeps ESLint default allowElseIf=true ----
			{
				Code:    `function f() { if (error) { return "failed"; } else if (loading) { return "loading"; } }`,
				Options: []interface{}{map[string]interface{}{}},
			},
			// Locks in upstream alwaysReturns false arm: the consequent contains
			// no return-like statement, so the else is still necessary.
			{Code: `function f() { if (bar) { foo(); } else { baz(); } }`},
			// Locks in upstream alwaysReturns() shallow semantics: a return in
			// a nested function or a throw statement is not a branch return.
			{Code: `function f() { if (bar) { function g() { return 1; } } else { return 2; } }`},
			{Code: `function f() { if (bar) { throw err; } else { return 2; } }`},
			// Locks in upstream naiveHasReturn() arm: for nested if blocks,
			// only the last direct child of each nested branch counts.
			{Code: `function f() { if (bar) { if (baz) { foo(); } else { return 2; } } else { return 3; } }`},

			// TypeScript declarations in an else block are handled structurally
			// by the fixer only; the reporting decision still follows upstream.
			{Code: `function f() { if (bar) { foo(); } else { type T = string; } }`},

			// ---- Dimension 4: nesting / traversal boundaries ----
			// Labels, loop bodies, and do bodies accept only one child statement.
			// Splitting the if/else into two statements would be invalid there.
			{Code: `function f() { label: if (bar) return; else baz(); }`},
			{Code: `function f() { for (;;) if (bar) return; else baz(); }`},
			{Code: `function f() { do if (bar) return; else baz(); while (ok); }`},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Dimension 4: declaration/container forms ----
			{
				Code:   `const f = () => { if (a) { return 1; } else { return 2; } };`,
				Output: []string{`const f = () => { if (a) { return 1; }  return 2;  };`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`const f = () => { if (a) { return 1; } else { return 2; } };`, `{ return 2; }`),
				},
			},
			{
				Code:   `class C { m() { if (a) return 1; else return 2; } }`,
				Output: []string{`class C { m() { if (a) return 1; return 2; } }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`class C { m() { if (a) return 1; else return 2; } }`, `return 2;`),
				},
			},
			{
				Code:   `async function f() { if (a) return 1; else return 2; }`,
				Output: []string{`async function f() { if (a) return 1; return 2; }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`async function f() { if (a) return 1; else return 2; }`, `return 2;`),
				},
			},
			{
				Code:   `function *f() { if (a) { return 1; } else { return 2; } }`,
				Output: []string{`function *f() { if (a) { return 1; }  return 2;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function *f() { if (a) { return 1; } else { return 2; } }`, `{ return 2; }`),
				},
			},
			{
				Code:   `const f = function() { if (a) return 1; else return 2; };`,
				Output: []string{`const f = function() { if (a) return 1; return 2; };`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`const f = function() { if (a) return 1; else return 2; };`, `return 2;`),
				},
			},
			{
				Code:   `const obj = { m() { if (a) return 1; else return 2; } };`,
				Output: []string{`const obj = { m() { if (a) return 1; return 2; } };`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`const obj = { m() { if (a) return 1; else return 2; } };`, `return 2;`),
				},
			},
			{
				Code:   `async function *f() { if (a) { return 1; } else { return 2; } }`,
				Output: []string{`async function *f() { if (a) { return 1; }  return 2;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`async function *f() { if (a) { return 1; } else { return 2; } }`, `{ return 2; }`),
				},
			},

			// ---- Options contract: empty object is identical to omitted options ----
			{
				Code:    `function f() { if (a) { return 1; } else if (b) { return 2; } else { return 3; } }`,
				Output:  []string{`function f() { if (a) { return 1; } else if (b) { return 2; }  return 3;  }`},
				Options: []any{map[string]interface{}{}},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return 1; } else if (b) { return 2; } else { return 3; } }`, `{ return 3; }`),
				},
			},

			// Locks in upstream alwaysReturns BlockStatement arm: any return-like
			// statement in the consequent block is enough, not only the final one.
			{
				Code:   `function f() { if (a) { return 1; foo(); } else { foo(); } }`,
				Output: []string{`function f() { if (a) { return 1; foo(); }  foo();  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return 1; foo(); } else { foo(); } }`, `{ foo(); }`),
				},
			},
			// Locks in upstream alwaysReturns() arm where a nested if returns on
			// both paths and therefore makes the outer else unnecessary.
			{
				Code: `function f() { if (a) { if (b) return 1; else return 2; } else { return 3; } }`,
				Output: []string{
					`function f() { if (a) { if (b) return 1; return 2; } else { return 3; } }`,
					`function f() { if (a) { if (b) return 1; return 2; }  return 3;  }`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { if (b) return 1; else return 2; } else { return 3; } }`, `return 2;`),
					unexpectedAt(`function f() { if (a) { if (b) return 1; else return 2; } else { return 3; } }`, `{ return 3; }`),
				},
			},
			// Locks in upstream checkIfWithElse arm: allowElseIf false reports
			// the else-if statement itself. This uses array-wrapped options to
			// exercise the JSON option path.
			{
				Code:    `function f() { if (a) return 1; else if (b) return 2; }`,
				Output:  []string{`function f() { if (a) return 1; if (b) return 2; }`},
				Options: []interface{}{map[string]interface{}{"allowElseIf": false}},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) return 1; else if (b) return 2; }`, `if (b) return 2;`),
				},
			},
			// Locks in upstream isSafeFromNameCollisions branch: a conditional
			// function declaration alternate is reported but not fixed.
			{
				Code: `function f() { if (a) { return 1; } else function g() {} }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return 1; } else function g() {} }`, `function g() {}`),
				},
			},
			// Switch clauses are valid statement-list parents. The existing
			// direct lexical declaration blocks the fix because moving `let a`
			// out of else would create a same-scope redeclaration.
			{
				Code: `function f(x) { switch (x) { case 1: let a; if (bar) { return true; } else { let a; } } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f(x) { switch (x) { case 1: let a; if (bar) { return true; } else { let a; } } }`, `{ let a; }`),
				},
			},
			{
				Code:   `function f(x) { switch (x) { default: if (bar) { return true; } else { baz(); } } }`,
				Output: []string{`function f(x) { switch (x) { default: if (bar) { return true; }  baz();  } }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f(x) { switch (x) { default: if (bar) { return true; } else { baz(); } } }`, `{ baz(); }`),
				},
			},
			// Destructured parameters are also same-scope bindings after the
			// else block is removed, so the diagnostic is intentionally no-fix.
			{
				Code: `function f({ a }) { if (bar) { return true; } else { let a; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f({ a }) { if (bar) { return true; } else { let a; } }`, `{ let a; }`),
				},
			},
			// TS type aliases are block-scoped too. Moving this alias out of the
			// else block would collide with the outer type alias.
			{
				Code: `function f() { type T = string; if (bar) { return true; } else { type T = number; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { type T = string; if (bar) { return true; } else { type T = number; } }`, `{ type T = number; }`),
				},
			},
			// A TS type reference after the nested else would resolve differently
			// if the alias were moved to the parent block, so the fix is skipped.
			{
				Code: `function f() { if (a) { if (b) { return 1; } else { type T = string; } let value: T; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { if (b) { return 1; } else { type T = string; } let value: T; } }`, `{ type T = string; }`),
				},
			},
			{
				Code: `function f() { interface I {} if (bar) { return true; } else { interface I {} } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { interface I {} if (bar) { return true; } else { interface I {} } }`, `{ interface I {} }`),
				},
			},
			{
				Code: `function f() { if (a) { if (b) { return 1; } else { interface I {} } let value: I; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { if (b) { return 1; } else { interface I {} } let value: I; } }`, `{ interface I {} }`),
				},
			},
			// Only direct declarations in the removed else block are hoisted to
			// the parent. A nested block keeps its own `let a` scope, so the fix
			// remains safe even when the parent already has `a`.
			{
				Code:   `function f() { let a; if (bar) { return true; } else { { let a; } } }`,
				Output: []string{`function f() { let a; if (bar) { return true; }  { let a; }  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { let a; if (bar) { return true; } else { { let a; } } }`, `{ { let a; } }`),
				},
			},

			// Locks in upstream fixer ASI guard: an unbraced consequent without
			// a semicolon cannot be followed by else contents starting with
			// punctuation that can continue the previous statement.
			{
				Code: "function f() { if (a) return b\nelse { (foo).bar(); } }",
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt("function f() { if (a) return b\nelse { (foo).bar(); } }", `{ (foo).bar(); }`),
				},
			},
			{
				Code: "function f() { if (a) return b\nelse { +foo; } }",
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt("function f() { if (a) return b\nelse { +foo; } }", `{ +foo; }`),
				},
			},
			{
				Code: "function f() { if (a) return b\nelse { -foo; } }",
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt("function f() { if (a) return b\nelse { -foo; } }", `{ -foo; }`),
				},
			},
			{
				Code: "function f() { if (a) return b\nelse { /foo/.test(bar); } }",
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt("function f() { if (a) return b\nelse { /foo/.test(bar); } }", `{ /foo/.test(bar); }`),
				},
			},
			{
				Code: "function f() { if (a) return b\nelse { `tmpl`; } }",
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt("function f() { if (a) return b\nelse { `tmpl`; } }", "{ `tmpl`; }"),
				},
			},
			// Same-line `}` after an unterminated else body is explicitly safe
			// in upstream's fixer.
			{
				Code:   `function f() { if (a) return; else { foo() } }`,
				Output: []string{`function f() { if (a) return;  foo()  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) return; else { foo() } }`, `{ foo() }`),
				},
			},
			// But a following token that can continue the statement is not safe.
			{
				Code: "function f() { if (a) return; else { foo() }\n(bar)() }",
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt("function f() { if (a) return; else { foo() }\n(bar)() }", `{ foo() }`),
				},
			},

			// Name-collision safety must distinguish property keys from real
			// references after the else block is removed.
			{
				Code:   `function f() { if (bar) { if (baz) { return true; } else { let a; } const o = { a: 1 }; obj.a; } }`,
				Output: []string{`function f() { if (bar) { if (baz) { return true; }  let a;  const o = { a: 1 }; obj.a; } }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (bar) { if (baz) { return true; } else { let a; } const o = { a: 1 }; obj.a; } }`, `{ let a; }`),
				},
			},
			{
				Code: `function f() { if (bar) { if (baz) { return true; } else { let a; } const o = { a }; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (bar) { if (baz) { return true; } else { let a; } const o = { a }; } }`, `{ let a; }`),
				},
			},

			// ---- Real-user: Express-style guard clauses ----
			{
				Code:   `function handler(req, res, next) { if (!req.user) { return res.status(401).end(); } else { next(); } }`,
				Output: []string{`function handler(req, res, next) { if (!req.user) { return res.status(401).end(); }  next();  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function handler(req, res, next) { if (!req.user) { return res.status(401).end(); } else { next(); } }`, `{ next(); }`),
				},
			},
			// ---- Real-user: config fallback with allowElseIf disabled ----
			{
				Code:    `function load(config) { if (!config) { return defaults; } else if (config.extends) { return merge(config); } }`,
				Output:  []string{`function load(config) { if (!config) { return defaults; } if (config.extends) { return merge(config); } }`},
				Options: []any{map[string]interface{}{"allowElseIf": false}},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function load(config) { if (!config) { return defaults; } else if (config.extends) { return merge(config); } }`, `if (config.extends) { return merge(config); }`),
				},
			},

			// ---- Bug fix: chained else-if must resolve collisions against the true
			// enclosing scope (not the outer IfStatement) ----
			{
				Code: `function f() { const x = 1; if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { const x = 1; if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { let x = 1; if (a) { return 1; } else if (b) { return 2; } else if (c) { return 3; } else { let x = 2; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { let x = 1; if (a) { return 1; } else if (b) { return 2; } else if (c) { return 3; } else { let x = 2; return x; } }`, `{ let x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { class C {} if (a) { return 1; } else if (b) { return 2; } else { class C {} return C; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { class C {} if (a) { return 1; } else if (b) { return 2; } else { class C {} return C; } }`, `{ class C {} return C; }`),
				},
			},
			{
				Code: `function f(x) { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f(x) { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } var x = 1; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } var x = 1; }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { console.log(x); if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { console.log(x); if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } console.log(x); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } console.log(x); }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { if (a) { return x; } else if (b) { return 2; } else { const x = 2; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return x; } else if (b) { return 2; } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f() { try {} catch (e) { if (a) { return 1; } else if (b) { return 2; } else { const e = 2; return e; } } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { try {} catch (e) { if (a) { return 1; } else if (b) { return 2; } else { const e = 2; return e; } } }`, `{ const e = 2; return e; }`),
				},
			},
			{
				Code: `function f(k) { switch (k) { case 1: const x = 1; break; case 2: if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f(k) { switch (k) { case 1: const x = 1; break; case 2: if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `function f(k) { switch (k) { case 1: const x = 1; break; case 2: if (a) { return 1; } else { const x = 2; return x; } } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f(k) { switch (k) { case 1: const x = 1; break; case 2: if (a) { return 1; } else { const x = 2; return x; } } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code: `const x = 1; if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`const x = 1; if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; }`, `{ const x = 2; return x; }`),
				},
			},
			// Non-colliding lexical declaration in chained else-if remains fixable.
			{
				Code:   `function f() { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`,
				Output: []string{`function f() { if (a) { return 1; } else if (b) { return 2; }  const x = 2; return x;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { if (a) { return 1; } else if (b) { return 2; } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			// References shadowed by an intervening callback parameter or inner
			// scope do not resolve to target, so the fix remains safe.
			{
				Code:   `function pick(items) { const ids = items.map(x => x.id); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`,
				Output: []string{`function pick(items) { const ids = items.map(x => x.id); if (!ids.length) return null; else if (ids.length === 1) return ids[0];  const x = ids[1]; return x;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function pick(items) { const ids = items.map(x => x.id); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`, `{ const x = ids[1]; return x; }`),
				},
			},
			{
				Code:   `function pick(items) { const ids = items.map(x => ({ x })); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`,
				Output: []string{`function pick(items) { const ids = items.map(x => ({ x })); if (!ids.length) return null; else if (ids.length === 1) return ids[0];  const x = ids[1]; return x;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function pick(items) { const ids = items.map(x => ({ x })); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`, `{ const x = ids[1]; return x; }`),
				},
			},
			// Closures that capture the enclosing scope (unshadowed reference)
			// must still withhold the fix to avoid hijacking or TDZ errors.
			{
				Code: `function pick(items) { const ids = items.map(item => x.id); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function pick(items) { const ids = items.map(item => x.id); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`, `{ const x = ids[1]; return x; }`),
				},
			},
			{
				Code: `function pick(items) { const ids = items.map(item => ({ x })); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function pick(items) { const ids = items.map(item => ({ x })); if (!ids.length) return null; else if (ids.length === 1) return ids[0]; else { const x = ids[1]; return x; } }`, `{ const x = ids[1]; return x; }`),
				},
			},
			// Computed member names evaluate in the enclosing scope, so a same-named
			// method parameter does not shadow them.
			{
				Code: `function f() { const o = { [x](x) { return x; } }; if (a) return 1; else { const x = 2; return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { const o = { [x](x) { return x; } }; if (a) return 1; else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			// Inner value bindings do not shadow TS type references, including
			// qualified type names and type-only heritage clauses.
			{
				Code: `function f() { { const T = 1; let value: T; } if (a) return 1; else { type T = string; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f() { { const T = 1; let value: T; } if (a) return 1; else { type T = string; } }`, `{ type T = string; }`),
				},
			},
			{
				Code: `enum x { Foo = 1 } function f(a: boolean) { const g = (x: number) => { let y: x.Foo = 1; return [x, y]; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`enum x { Foo = 1 } function f(a: boolean) { const g = (x: number) => { let y: x.Foo = 1; return [x, y]; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`, `{ enum x { Bar = 2 } return x.Bar; }`),
				},
			},
			{
				Code: `namespace x { export namespace A { export type B = number; } } function f(a: boolean) { const g = (x: number) => { let y: x.A.B = 1; return [x, y]; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`namespace x { export namespace A { export type B = number; } } function f(a: boolean) { const g = (x: number) => { let y: x.A.B = 1; return [x, y]; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`, `{ enum x { Bar = 2 } return x.Bar; }`),
				},
			},
			{
				Code: `namespace x { export interface Foo { v: number; } } function f(a: boolean) { const g = (x: number) => { class C implements x.Foo { v = x; } return C; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`namespace x { export interface Foo { v: number; } } function f(a: boolean) { const g = (x: number) => { class C implements x.Foo { v = x; } return C; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`, `{ enum x { Bar = 2 } return x.Bar; }`),
				},
			},
			{
				Code: `namespace x { export interface Foo { v: number; } } function f(a: boolean) { const g = (x: number) => { interface I extends x.Foo {} return x; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`namespace x { export interface Foo { v: number; } } function f(a: boolean) { const g = (x: number) => { interface I extends x.Foo {} return x; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`, `{ enum x { Bar = 2 } return x.Bar; }`),
				},
			},
			{
				Code: `enum x { Foo = 1 } function f(a: boolean) { const g = (x: number) => { function h<U extends x.Foo>(u: U) { return u; } return [x, h]; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`enum x { Foo = 1 } function f(a: boolean) { const g = (x: number) => { function h<U extends x.Foo>(u: U) { return u; } return [x, h]; }; if (a) { return g(1); } else { enum x { Bar = 2 } return x.Bar; } }`, `{ enum x { Bar = 2 } return x.Bar; }`),
				},
			},
			// Value queries (`typeof x`, `typeof x.a`) and runtime class heritage
			// targets (`class C extends x.Foo`) resolve through runtime scope, so
			// an intervening parameter still shadows them safely.
			{
				Code:   `function f(a: boolean) { const g = (x: { a: number }) => { let y: typeof x = x; let z: typeof x.a = x.a; return [y, z]; }; if (a) { return g({ a: 1 }); } else { const x = 2; return x; } }`,
				Output: []string{`function f(a: boolean) { const g = (x: { a: number }) => { let y: typeof x = x; let z: typeof x.a = x.a; return [y, z]; }; if (a) { return g({ a: 1 }); }  const x = 2; return x;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`function f(a: boolean) { const g = (x: { a: number }) => { let y: typeof x = x; let z: typeof x.a = x.a; return [y, z]; }; if (a) { return g({ a: 1 }); } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			{
				Code:   `class Base {} function f(a: boolean) { const g = (x: { Foo: typeof Base }) => { class C extends x.Foo {} return C; }; if (a) { return g({ Foo: Base }); } else { const x = 2; return x; } }`,
				Output: []string{`class Base {} function f(a: boolean) { const g = (x: { Foo: typeof Base }) => { class C extends x.Foo {} return C; }; if (a) { return g({ Foo: Base }); }  const x = 2; return x;  }`},
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`class Base {} function f(a: boolean) { const g = (x: { Foo: typeof Base }) => { class C extends x.Foo {} return C; }; if (a) { return g({ Foo: Base }); } else { const x = 2; return x; } }`, `{ const x = 2; return x; }`),
				},
			},
			// Body-level `var` inside a nested function does not shadow `typeof x`
			// in that function's return type or generic constraint, so hoisting
			// `const x` out of `else` would hijack the signature reference.
			{
				Code: `let x = 1;
function f(ok: boolean) {
  function g(): typeof x { var x = 2; return x; }
  if (ok) return g();
  else { const x = "fallback"; return x; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`let x = 1;
function f(ok: boolean) {
  function g(): typeof x { var x = 2; return x; }
  if (ok) return g();
  else { const x = "fallback"; return x; }
}`, `{ const x = "fallback"; return x; }`),
				},
			},
			{
				Code: `let x = 1;
function f(ok: boolean) {
  function g<T extends typeof x>(a: T) { var x = 2; return a; }
  if (ok) return g(1);
  else { const x = "fallback"; return x; }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					unexpectedAt(`let x = 1;
function f(ok: boolean) {
  function g<T extends typeof x>(a: T) { var x = 2; return a; }
  if (ok) return g(1);
  else { const x = "fallback"; return x; }
}`, `{ const x = "fallback"; return x; }`),
				},
			},
		},
	)
}

func TestNoElseReturnEditDemand(t *testing.T) {
	t.Parallel()

	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/edit-demand.ts",
		PathKey:  "/edit-demand.ts",
	}, `function f() { if (a) return 1; else return 2; }`, core.ScriptKindTS)
	var elseNode *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindIfStatement {
			elseNode = node.AsIfStatement().ElseStatement
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	if elseNode == nil {
		t.Fatal("fixture has no else branch")
	}

	run := func(demand rule.EditDemand) rule.RuleDiagnostic {
		t.Helper()

		var diagnostics []rule.RuleDiagnostic
		ctx := rule.RuleContext{
			SourceFile:     sourceFile,
			DisableManager: ruleruntime.NewDisableManager(sourceFile, ruleruntime.NewCommentStore(sourceFile)),
		}.WithDiagnosticConsumer(NoElseReturnRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		})
		displayReport(ctx, elseNode)
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(diagnostics))
		}
		return diagnostics[0]
	}

	diagnosticsOnly := run(rule.EditDemandNone)
	autofixOnly := run(rule.EditDemandAutofix)
	suggestionOnly := run(rule.EditDemandSuggestion)
	allEdits := run(rule.EditDemandAll)

	withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
		diagnostic.FixesPtr = nil
		diagnostic.Suggestions = nil
		return diagnostic
	}
	for demand, diagnostic := range map[rule.EditDemand]rule.RuleDiagnostic{
		rule.EditDemandNone:       diagnosticsOnly,
		rule.EditDemandAutofix:    autofixOnly,
		rule.EditDemandSuggestion: suggestionOnly,
	} {
		if got, want := withoutEdits(diagnostic), withoutEdits(allEdits); !reflect.DeepEqual(got, want) {
			t.Errorf("demand %d changed diagnostic identity:\ngot  %#v\nwant %#v", demand, got, want)
		}
	}
	if diagnosticsOnly.FixesPtr != nil || suggestionOnly.FixesPtr != nil {
		t.Fatal("non-autofix demand materialized fixes")
	}
	if autofixOnly.FixesPtr == nil || !reflect.DeepEqual(autofixOnly.FixesPtr, allEdits.FixesPtr) {
		t.Fatal("autofix and all-edits demands produced different fixes")
	}
	if fixes := *allEdits.FixesPtr; len(fixes) != 2 {
		t.Fatalf("fixes = %d, want 2", len(fixes))
	}
	for _, diagnostic := range []rule.RuleDiagnostic{diagnosticsOnly, autofixOnly, suggestionOnly, allEdits} {
		if diagnostic.Suggestions != nil {
			t.Fatal("autofix-only rule materialized suggestions")
		}
	}
}
