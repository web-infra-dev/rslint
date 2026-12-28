package grouped_accessor_pairs

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// TestGroupedAccessorPairsExtras covers tsgo edge shapes, real-user examples,
// and every reachable upstream branch. The 1:1 ESLint migration lives in
// grouped_accessor_pairs_upstream_test.go.
func TestGroupedAccessorPairsExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&GroupedAccessorPairsRule,
		[]rule_tester.ValidTestCase{
			// TypeScript parser tokens retain escaped identifier spelling for
			// computed and private keys, unlike Espree's decoded JS tokens.
			{Code: `({ get [foo](){}, middle: true, set [\u0066oo](value){} })`},
			{Code: `class C { #foo; get [this.#foo](){} middle(){} set [this.#\u0066oo](value){} }`},
			{Code: `class C { get #foo(){} middle(){} set #\u0066oo(value){} }`},
			{Code: `class C { get #\u0066oo(){} middle(){} set #\u{66}oo(value){} }`},
			{
				Code:    `declare const foo: unique symbol; interface I { get [foo](): string; middle: true; set [\u0066oo](value: string); }`,
				Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}},
			},
			{
				Code:     `({ get [<div>&amp;</div>](){}, middle: true, set [<div>&</div>](value){} })`,
				FileName: "grouped-token.tsx",
			},

			// ---- Dimension 4: receiver/expression wrappers ----
			// Parentheses around the complete dynamic key are transparent.
			{Code: `({ get [(key)](){}, set [key](value){} })`},
			// Parentheses nested within a dynamic key remain part of its token stream.
			{Code: `({ get [(key) + other](){}, middle: true, set [key + other](value){} })`},
			// TS assertions remain part of a dynamic key's token identity.
			{Code: `({ get [(key as string)](){}, middle: true, set [key](value){} })`},
			{Code: `({ get [key!](){}, middle: true, set [key](value){} })`},
			{Code: `({ get [key satisfies string](){}, middle: true, set [key](value){} })`},
			{Code: `({ get [source?.key](){}, set [source?.key](value){} })`},

			// ---- Dimension 4: access/key forms ----
			{Code: `({ get name(){}, set ['name'](value){} })`},
			{Code: `({ get 0(){}, set [0](value){} })`},
			{Code: `class C { get #name(){} middle(){} set '#name'(value){} }`},
			{Code: `({ get [left](){}, middle: true, set [right](value){} })`},
			{Code: `({ get [left + right](){}, set [left+right](value){} })`},
			{Code: `({ get [left + right](){}, middle: true, set [left - right](value){} })`},
			{Code: `({ get [+key](){}, middle: true, set [-key](value){} })`},
			{Code: `({ get [key++](){}, middle: true, set [key--](value){} })`},
			// N/A: element access is only an expression inside a computed key;
			// this rule does not inspect member-access receivers.
			{Code: `({ get [source['name']](){}, set [source['name']](value){} })`},

			// ---- Dimension 4: declaration/container forms ----
			{Code: `class C { get name(){} set name(value){} }`},
			{Code: `const C = class { get name(){} set name(value){} };`},
			{Code: `const value = { get name(){}, set name(value){} };`},
			{Code: `interface I { get name(): string; set name(value: string); }`, Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}}},
			{Code: `type T = { get name(): string; set name(value: string); };`, Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}}},
			// N/A: async and generator accessors are invalid JavaScript syntax.

			// ---- Dimension 4: nesting/traversal boundaries ----
			{Code: `class Outer { get name(){} set name(value){} method(){ return class Inner { get name(){} set name(value){} }; } }`},
			{Code: `const outer = { get name(){ return { get name(){}, set name(value){} }; }, set name(value){} };`},

			// ---- Dimension 4: graceful degradation ----
			{Code: `({ ...source })`},
			{Code: `({})`},
			{Code: `class Empty {}`},
			{Code: `abstract class C { abstract get name(): string; abstract set name(value: string); }`},
			{Code: `declare class C { get name(): string; set name(value: string); }`},
			// ESTree omits empty class elements, while tsgo exposes them as
			// SemicolonClassElement nodes. They do not separate an accessor pair.
			{Code: `class C { get name(){} ; set name(value){} }`},
			// N/A: rest elements in binding patterns are not object-literal members.

			// Locks in upstream areEqualKeys() cross-kind arm: a public string key
			// never matches a private key with the same visible spelling.
			{Code: `class C { get '#name'(){} middle(){} set #name(value){} }`},
			// Locks in upstream areEqualTokenLists() length/type/value mismatch arms.
			{Code: `({ get [a](){}, middle: true, set [a.b](value){} })`},
			{Code: `({ get [a + b](){}, middle: true, set [a - b](value){} })`},
			// Locks in upstream duplicate guard: duplicate getters suppress the pair.
			{Code: `({ get a(){}, middle: true, set a(value){}, get a(){} })`},
			// Locks in upstream class predicates: static and instance groups differ.
			{Code: `class C { get a(){} middle(){} static set a(value){} }`},
			// Locks in the default order fallback and explicit false TS option.
			{Code: `({ set a(value){}, get a(){} })`},
			{Code: `interface I { get a(): string; middle: true; set a(value: string); }`, Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": false}}},
		},
		[]rule_tester.InvalidTestCase{
			// Espree exposes decoded Identifier/PrivateIdentifier token values.
			{
				Code:     `({ get [foo](){}, middle: true, set [\u0066oo](value){} })`,
				FileName: "grouped-token.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			{
				Code:     `class C { #foo; get [this.#foo](){} middle(){} set [this.#\u0066oo](value){} }`,
				FileName: "grouped-token.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			{
				Code:     `class C { get #foo(){} middle(){} set #\u0066oo(value){} }`,
				FileName: "grouped-token.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			// Identical raw TypeScript private spellings still form a pair.
			{
				Code:   `class C { get #\u0066oo(){} middle(){} set #\u0066oo(value){} }`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			// Non-computed property names remain statically decoded in TypeScript.
			{
				Code:   `class C { get foo(){} middle(){} set \u0066oo(value){} }`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			// JSX uses Espree's decoded JSXText token value; TSX retains raw text.
			{
				Code:     `({ get [<div>&amp;</div>](){}, middle: true, set [<div>&</div>](value){} })`,
				FileName: "grouped-token.jsx",
				TSConfig: "tsconfig.allow-js.json",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			{
				Code:     `({ get [<div>&amp;</div>](){}, middle: true, set [<div>&amp;</div>](value){} })`,
				FileName: "grouped-token.tsx",
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			// Empty class elements do not take precedence over an order violation.
			{
				Code:    `class C { set name(value){} ; get name(){} }`,
				Options: []any{"getBeforeSet"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "invalidOrder"}},
			},
			// RegExp property values use RegExp.prototype.toString(), whose flags
			// are emitted in canonical order.
			{
				Code: `({ get [/a/mi](){}, middle: true, set [/a/im](value){} })`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter '/a/im' and setter '/a/im' should be grouped.",
				}},
			},
			// ---- Real-user: ESLint issue #12277 object spread ----
			{
				Code: `({ get a(){}, ...source, set a(value){} })`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter 'a' and setter 'a' should be grouped.",
				}},
			},
			// ---- Real-user: ESLint issue #12277 intervening class method ----
			{
				Code: `class C { get a(){} method(){} set a(value){} }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter 'a' and setter 'a' should be grouped.",
				}},
			},
			// ---- Real-user: ESLint issue #19860 interface accessors ----
			{
				Code:    `interface I { get prop(): string; between: true; set prop(value: string); }`,
				Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter 'prop' and setter 'prop' should be grouped.",
				}},
			},
			// ---- Real-user: ESLint issue #19860 type-literal accessors ----
			{
				Code:    `type T = { get prop(): string; between: true; set prop(value: string); };`,
				Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter 'prop' and setter 'prop' should be grouped.",
				}},
			},
			// Locks in upstream grouping-before-order branch.
			{
				Code:    `({ set a(value){}, middle: true, get a(){} })`,
				Options: []any{"getBeforeSet"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			// Locks in upstream getBeforeSet order arm.
			{
				Code:    `({ set a(value){}, get a(){} })`,
				Options: []any{"getBeforeSet"},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "invalidOrder"}},
			},
			// Locks in upstream setBeforeGet order arm.
			{
				Code:    `class C { static get #a(){} static set #a(value){} }`,
				Options: []any{"setBeforeGet"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "invalidOrder",
					Message:   "Expected static private setter #a to be before static private getter #a.",
				}},
			},
			// Locks in upstream static predicate with an intervening instance member.
			{
				Code:   `class C { static get a(){} method(){} static set a(value){} }`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notGrouped"}},
			},
			// Locks in the class predicate's bodyless declaration arm: declare-class
			// accessors are MethodDefinition nodes upstream and remain enforceable.
			{
				Code: `declare class C { get a(): string; middle(): void; set a(value: string); }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter 'a' and setter 'a' should be grouped.",
				}},
			},
			// Decorators are part of the MethodDefinition range used by upstream's
			// function-head location helper.
			{
				Code: `class C { @first() get a(){} field; @second(1) set a(value){} }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Column:    37,
					EndColumn: 53,
				}},
			},
			// getFunctionNameWithKind stringifies a dynamic TSMethodSignature key
			// as the upstream null static-name result.
			{
				Code:    `interface I { get [key](): string; middle: true; set [key](value: string); }`,
				Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Message:   "Accessor pair getter 'null' and setter 'null' should be grouped.",
				}},
			},
			// For TSMethodSignature, upstream ends the function head at the first
			// real opening-paren token, including one inside a computed key.
			{
				Code:    `interface I { get ['a'](): string; middle: true; set [('a')](value: string); }`,
				Options: []any{"anyOrder", map[string]any{"enforceForTSTypes": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notGrouped",
					Line:      1,
					Column:    50,
					EndLine:   1,
					EndColumn: 55,
				}},
			},
			{
				Code:    `interface I { get [('a')](): string; set [('a')](value: string); }`,
				Options: []any{"setBeforeGet", map[string]any{"enforceForTSTypes": true}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "invalidOrder",
					Line:      1,
					Column:    38,
					EndLine:   1,
					EndColumn: 43,
				}},
			},
		},
	)
}

func TestGroupedAccessorPairsListenerGate(t *testing.T) {
	t.Parallel()

	runListeners := func(code string) rule.RuleListeners {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/gate.ts",
			PathKey:  "/gate.ts",
		}, code, core.ScriptKindTS)
		return GroupedAccessorPairsRule.Run(rule.RuleContext{SourceFile: sf}, nil)
	}

	if got := runListeners(`const o = { a: 1 };`); len(got) != 0 {
		t.Fatalf("without get/set: expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const o = { get a() { return 1; } };`); len(got) != 0 {
		t.Fatalf("with only get: expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const o = { set a(v) {} };`); len(got) != 0 {
		t.Fatalf("with only set: expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const o = { get a() { return 1; }, set a(v) {} };`); len(got) == 0 {
		t.Fatal("with both get and set: expected listeners to be registered")
	}
}
