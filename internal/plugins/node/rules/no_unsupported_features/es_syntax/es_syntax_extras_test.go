// cspell:ignore arraybuffers codepointat copywithin datetimeformat defineproperties defineproperty displaynames dsuvy duvy endswith
// cspell:ignore findindex findlast findlastindex fontcolor fontsize formatrange formatrangetoparts formattoparts
// cspell:ignore fromcodepoint fromentries getcanonicallocales getownpropertydescriptor getownpropertydescriptors
// cspell:ignore getownpropertynames getownpropertysymbols getprototypeof getyear groupby hasown indexof isextensible
// cspell:ignore isfinite isfrozen isinteger issafeinteger issealed iswellformed lastindexof listformat matchall
// cspell:ignore maxsafeinteger minsafeinteger numberformat padend padstart parsefloat parseint pluralrules
// cspell:ignore preventextensions reduceright relativetimeformat replaceall selectrange setprototypeof setyear startswith
// cspell:ignore supportedvaluesof togmtstring toreversed tosorted tospliced towellformed trimend trimleft trimright
// cspell:ignore trimstart waitasync weakrefs withresolvers
// Additional cases checked against eslint-plugin-n v18.3.0 / es-x v7.8.0.
package es_syntax

import (
	"fmt"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestESSyntaxExtras(t *testing.T) {
	groups := []struct {
		name    string
		valid   []rule_tester.ValidTestCase
		invalid []rule_tester.InvalidTestCase
	}{
		{name: "modern syntax and ranges", valid: []rule_tester.ValidTestCase{
			{Code: "async function f(){ await work(); } const g = async () => { for await (const x of xs) {} };",
				Options: []any{map[string]any{"version": "12.17.0"}}},
			{Code: "try {} catch ({message}) {}",
				Options: []any{map[string]any{"version": "5"}}},
		}, invalid: []rule_tester.InvalidTestCase{
			{Code: "class C { field; #private; method() { return this.#private; } static { this.value = 1; } }",
				Options: []any{map[string]any{"version": "10"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 11, EndLine: 1, EndColumn: 16}, {MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 18, EndLine: 1, EndColumn: 26}, {MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 51, EndLine: 1, EndColumn: 59}, {MessageId: "not-supported-till", Message: "'class-static-block' is not supported until Node.js >=16.11.0. The configured version range is '10'.", Line: 1, Column: 63, EndLine: 1, EndColumn: 89}}},
			{Code: "class C { #method() {} get #getter() {} test(value) { return #method in value; } }",
				Options: []any{map[string]any{"version": "10"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 11, EndLine: 1, EndColumn: 18}, {MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 28, EndLine: 1, EndColumn: 35}, {MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 62, EndLine: 1, EndColumn: 69}, {MessageId: "not-supported-till", Message: "'private-in' is not supported until Node.js >=16.4.0. The configured version range is '10'.", Line: 1, Column: 62, EndLine: 1, EndColumn: 69}}},
			{Code: "class C { [key] = 1; declare value: string; } declare class D { field: string; }",
				FileName: "fields.ts",
				Options:  []any{map[string]any{"version": "10"}},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 15}}},
			{Code: "import {\"x-y\" as x} from \"a\"; export {x as \"x-y\"}; export * as ns from \"b\";",
				Options:         []any{map[string]any{"version": "12.17.0"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'arbitrary-module-namespace-names' is not supported until Node.js >=13.2.0. The configured version range is '12.17.0'.", Line: 1, Column: 9, EndLine: 1, EndColumn: 14}, {MessageId: "not-supported-till", Message: "'arbitrary-module-namespace-names' is not supported until Node.js >=13.2.0. The configured version range is '12.17.0'.", Line: 1, Column: 44, EndLine: 1, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'export-ns-from' is not supported until Node.js >=13.2.0. The configured version range is '12.17.0'.", Line: 1, Column: 52, EndLine: 1, EndColumn: 76}}},
			{Code: "await work(); for await (const item of items) { await item; }",
				Options:         []any{map[string]any{"version": "12.17.0"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'top-level-await' is not supported until Node.js >=14.8.0. The configured version range is '12.17.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}, {MessageId: "not-supported-till", Message: "'top-level-await' is not supported until Node.js >=14.8.0. The configured version range is '12.17.0'.", Line: 1, Column: 15, EndLine: 1, EndColumn: 62}, {MessageId: "not-supported-till", Message: "'top-level-await' is not supported until Node.js >=14.8.0. The configured version range is '12.17.0'.", Line: 1, Column: 49, EndLine: 1, EndColumn: 59}}},
			{Code: "#!/usr/bin/env node\nimport.meta.url;",
				Options:         []any{map[string]any{"version": "10"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'hashbang' is not supported until Node.js >=12.5.0. The configured version range is '10'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 20}, {MessageId: "not-supported-till", Message: "'import-meta' is not supported until Node.js >=10.4.0. The configured version range is '10'.", Line: 2, Column: 1, EndLine: 2, EndColumn: 12}}},
			{Code: "\nconst \u53d8\u91cf = foo?.[bar]?.(42) ?? 1;\na &&= b;",
				Options: []any{map[string]any{"version": "12"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'optional-chaining' is not supported until Node.js >=14.0.0. The configured version range is '12'.", Line: 2, Column: 15, EndLine: 2, EndColumn: 17}, {MessageId: "not-supported-till", Message: "'optional-chaining' is not supported until Node.js >=14.0.0. The configured version range is '12'.", Line: 2, Column: 22, EndLine: 2, EndColumn: 24}, {MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '12'.", Line: 2, Column: 29, EndLine: 2, EndColumn: 31}, {MessageId: "not-supported-till", Message: "'logical-assignment-operators' is not supported until Node.js >=15.0.0. The configured version range is '12'.", Line: 3, Column: 3, EndLine: 3, EndColumn: 6}}},
			{Code: "function f(a /* a */, /* b */) {} f(1 /* c */, /* d */);",
				Options: []any{map[string]any{"version": "7"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'trailing-function-commas' is not supported until Node.js >=8.0.0. The configured version range is '7'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 22}, {MessageId: "not-supported-till", Message: "'trailing-function-commas' is not supported until Node.js >=8.0.0. The configured version range is '7'.", Line: 1, Column: 46, EndLine: 1, EndColumn: 47}}},
			{Code: "export default async function* f() {}",
				Options:         []any{map[string]any{"version": "3"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '3'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 38}, {MessageId: "not-supported-till", Message: "'async-functions' is not supported until Node.js >=7.6.0. The configured version range is '3'.", Line: 1, Column: 16, EndLine: 1, EndColumn: 38}, {MessageId: "not-supported-till", Message: "'generators' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 16, EndLine: 1, EndColumn: 38}, {MessageId: "not-supported-till", Message: "'async-iteration' is not supported until Node.js >=10.0.0. The configured version range is '3'.", Line: 1, Column: 16, EndLine: 1, EndColumn: 38}}},
			{Code: "export const x = 1; export default class C {}",
				Options:         []any{map[string]any{"version": "3"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '3'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 20}, {MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 8, EndLine: 1, EndColumn: 20}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '3'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 46}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 36, EndLine: 1, EndColumn: 46}}},
			{Code: "const {a: {b}} = value; ([x, {y}] = value); for ({z} of items) {}",
				Options: []any{map[string]any{"version": "5", "ignores": []any{"block-scoped-variables"}}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '5'.", Line: 1, Column: 7, EndLine: 1, EndColumn: 15}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '5'.", Line: 1, Column: 26, EndLine: 1, EndColumn: 34}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '5'.", Line: 1, Column: 50, EndLine: 1, EndColumn: 53}}},
			{Code: "const view = <div>{value?.x}</div>; type T = {new(): void}; interface I {field: string}",
				FileName: "view.tsx",
				Options:  []any{map[string]any{"version": "12"}},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'optional-chaining' is not supported until Node.js >=14.0.0. The configured version range is '12'.", Line: 1, Column: 25, EndLine: 1, EndColumn: 27}}},
			{Code: "type T = typeof Object.hasOwn; interface I {toSorted(): void}; Object.hasOwn;",
				FileName: "types.ts",
				Options:  []any{map[string]any{"version": "16"}},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 64, EndLine: 1, EndColumn: 77}}},
			{Code: "({method(){super.x},get getter(){return super.x}}); class C { method(){super.x;} }",
				Options: []any{map[string]any{"version": "3", "ignores": []any{"classes", "property-shorthands"}}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-super-properties' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 17}}},
			{Code: "tag`a${value}\\unicode`; tag`\\u{xyz}`; \"\\u{1F600}\\u{61}\";",
				Options: []any{map[string]any{"version": "3", "ignores": []any{"template-literals"}}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'malformed-template-literals' is not supported until Node.js >=8.10.0. The configured version range is '3'.", Line: 1, Column: 4, EndLine: 1, EndColumn: 23}, {MessageId: "not-supported-till", Message: "'malformed-template-literals' is not supported until Node.js >=8.10.0. The configured version range is '3'.", Line: 1, Column: 28, EndLine: 1, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'unicode-codepoint-escapes' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 40, EndLine: 1, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'unicode-codepoint-escapes' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 49, EndLine: 1, EndColumn: 55}}},
		}},
		{name: "version and strictness", valid: []rule_tester.ValidTestCase{
			{Code: "class C {} let x; { function f() {} }",
				Options:         []any{map[string]any{"version": "4"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ">20 <15 || >=15"}}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ""}}},
			{Code: "value ?? other",
				Options:  []any{map[string]any{"version": "14"}},
				Settings: map[string]any{"n": map[string]any{"version": "13"}}},
			{Code: "class C { field; static {} }",
				Options: []any{map[string]any{"ignores": []any{"class-static-block"}}}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ">=15 || >20 <15"}}},
		}, invalid: []rule_tester.InvalidTestCase{
			{Code: "class C {} let x; { function f() {} }",
				Options: []any{map[string]any{"version": "4"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}, {MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 18}, {MessageId: "not-supported-till", Message: "'block-scoped-functions' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 36}}},
			{Code: "\"use\\x20strict\"; class C {} let x;",
				Options: []any{map[string]any{"version": "4"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 18, EndLine: 1, EndColumn: 28}, {MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 29, EndLine: 1, EndColumn: 35}}},
			{Code: "function f(){\"use strict\";class C{} let x;} class D { method(){let y;} }",
				Options: []any{map[string]any{"version": "4"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 45, EndLine: 1, EndColumn: 73}}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ">=12.17 <13 || >=13.2"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '>=12.17 <13 || >=13.2'.", Line: 1, Column: 20, EndLine: 1, EndColumn: 22}}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ">=12.17"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'dynamic-import' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '>=12.17'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '>=12.17'.", Line: 1, Column: 20, EndLine: 1, EndColumn: 22}}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ">=14.0.0-rc.1"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'dynamic-import' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '>=14.0.0-rc.1'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '>=14.0.0-rc.1'.", Line: 1, Column: 20, EndLine: 1, EndColumn: 22}}},
			{Code: "import(\"x\"); value ?? other;",
				Options: []any{map[string]any{"version": ">= 12\t <14"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'dynamic-import' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '>= 12 <14'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '>= 12 <14'.", Line: 1, Column: 20, EndLine: 1, EndColumn: 22}}},
			{Code: "value ?? other",
				Options:  []any{map[string]any{"version": "bad"}},
				Settings: map[string]any{"n": map[string]any{"version": "13"}, "node": map[string]any{"version": "14"}},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '13'.", Line: 1, Column: 7, EndLine: 1, EndColumn: 9}}},
			{Code: "value ?? other",
				Options:  []any{map[string]any{"version": "bad"}},
				Settings: map[string]any{"n": map[string]any{"version": "bad"}, "node": map[string]any{"version": "13"}},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'nullish-coalescing-operators' is not supported until Node.js >=14.0.0. The configured version range is '13'.", Line: 1, Column: 7, EndLine: 1, EndColumn: 9}}},
		}},
		{name: "builtin references and receivers", valid: []rule_tester.ValidTestCase{
			{Code: "function f(Object, Promise, Array){Object.hasOwn;Promise.any;Array.from;} Object = fake; Object.hasOwn;",
				Options: []any{map[string]any{"version": "16"}}},
			{Code: "class C { #toSorted(){} test(){this.#toSorted()} }",
				Options: []any{map[string]any{"version": "18"}}},
			{Code: "function f(RegExp) { return new RegExp(\"(?<=x)a\", \"s\"); } new RegExp(...args); new RegExp(pattern, flags);",
				Options: []any{map[string]any{"version": "7"}}},
		}, invalid: []rule_tester.InvalidTestCase{
			{Code: "const copy = Object.hasOwn; const {hasOwn: check} = Object; const O = Object; O.hasOwn; globalThis.Object.hasOwn;",
				Options: []any{map[string]any{"version": "16"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 14, EndLine: 1, EndColumn: 27}, {MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 36, EndLine: 1, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 79, EndLine: 1, EndColumn: 87}, {MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 89, EndLine: 1, EndColumn: 113}}},
			{Code: "const a = []; let b = []; const s = \"x\"; a.toSorted(); b.toReversed(); s.isWellFormed(); b = other;",
				Options: []any{map[string]any{"version": "18"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '18'.", Line: 1, Column: 42, EndLine: 1, EndColumn: 52}, {MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '18'.", Line: 1, Column: 72, EndLine: 1, EndColumn: 86}}},
			{Code: "const a = []; a = other; a.toSorted(); const x = y; const y = x; y.toSorted();",
				Options: []any{map[string]any{"version": "18"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '18'.", Line: 1, Column: 26, EndLine: 1, EndColumn: 36}}},
			{Code: "unknown.toSorted(); ({toSorted(){}}).toSorted(); \"x\".toSorted(); [].toSorted();",
				Options: []any{map[string]any{"version": "18"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '18'.", Line: 1, Column: 66, EndLine: 1, EndColumn: 77}}},
			{Code: "unknown.toSorted(); unknown.includes(); ({toSorted(){}}).toSorted(); \"x\".toSorted();",
				Options:  []any{map[string]any{"version": "5"}},
				Settings: map[string]any{"es-x": map[string]any{"aggressive": true}},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '5'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}, {MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '5'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'string-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '5'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 37}}},
			{Code: "const key = \"to\" + \"Sorted\"; [][key](); (\"x\" + value).padStart(1); (flag ? [] : []).toReversed();",
				Options: []any{map[string]any{"version": "7"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '7'.", Line: 1, Column: 30, EndLine: 1, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'string-prototype-padstart-padend' is not supported until Node.js >=8.0.0. The configured version range is '7'.", Line: 1, Column: 41, EndLine: 1, EndColumn: 63}, {MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '7'.", Line: 1, Column: 68, EndLine: 1, EndColumn: 95}}},
			{Code: "const R = RegExp; R(\"(?<x>a)\", \"s\"); globalThis.RegExp(\"(?<=x)a\", \"u\"); new RegExp(\"(\", \"s\");",
				Options: []any{map[string]any{"version": "7"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-named-capture-groups' is not supported until Node.js >=10.0.0. The configured version range is '7'.", Line: 1, Column: 19, EndLine: 1, EndColumn: 36}, {MessageId: "not-supported-till", Message: "'regexp-s-flag' is not supported until Node.js >=8.10.0. The configured version range is '7'.", Line: 1, Column: 19, EndLine: 1, EndColumn: 36}, {MessageId: "not-supported-till", Message: "'global-this' is not supported until Node.js >=12.0.0. The configured version range is '7'.", Line: 1, Column: 38, EndLine: 1, EndColumn: 48}, {MessageId: "not-supported-till", Message: "'regexp-lookbehind-assertions' is not supported until Node.js >=8.10.0. The configured version range is '7'.", Line: 1, Column: 38, EndLine: 1, EndColumn: 71}, {MessageId: "not-supported-till", Message: "'regexp-s-flag' is not supported until Node.js >=8.10.0. The configured version range is '7'.", Line: 1, Column: 73, EndLine: 1, EndColumn: 93}}},
			{Code: "RegExp(\"(?<=x)a\", flags); RegExp(pattern, \"s\");",
				Options: []any{map[string]any{"version": "7"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-lookbehind-assertions' is not supported until Node.js >=8.10.0. The configured version range is '7'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}, {MessageId: "not-supported-till", Message: "'regexp-s-flag' is not supported until Node.js >=8.10.0. The configured version range is '7'.", Line: 1, Column: 27, EndLine: 1, EndColumn: 47}}},
			{Code: "new Error(\"x\", {cause: error}); Error(\"x\", {cause: error}); new AggregateError([],\"x\",{cause:error}); class E extends Error { constructor(){super(\"x\",{cause:error});} }",
				Options: []any{map[string]any{"version": "16"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'error-cause' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}, {MessageId: "not-supported-till", Message: "'error-cause' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 61, EndLine: 1, EndColumn: 101}, {MessageId: "not-supported-till", Message: "'error-cause' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 141, EndLine: 1, EndColumn: 165}}},
			{Code: "const E = Error; new E(\"x\",{[\"cause\"]:err}); new Error(...args,{cause:err}); new Error(\"x\",{...opts});",
				Options: []any{map[string]any{"version": "16"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'error-cause' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 18, EndLine: 1, EndColumn: 44}}},
			{Code: "new ArrayBuffer(1,{}); new SharedArrayBuffer(1,options); new ArrayBuffer(...args,{}); new ArrayBuffer(1);",
				Options: []any{map[string]any{"version": "18"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '18'.", Line: 1, Column: 19, EndLine: 1, EndColumn: 21}, {MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '18'.", Line: 1, Column: 48, EndLine: 1, EndColumn: 55}}},
			{Code: "class A extends Array {} class B extends (Map) {} class C extends local {}",
				Options: []any{map[string]any{"version": "3", "ignores": []any{"classes"}}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'subclassing-builtins' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 17, EndLine: 1, EndColumn: 22}, {MessageId: "not-supported-till", Message: "'subclassing-builtins' is not supported until Node.js >=4.0.0. The configured version range is '3'.", Line: 1, Column: 43, EndLine: 1, EndColumn: 46}}},
		}},
		{name: "regular expressions and older syntax", valid: []rule_tester.ValidTestCase{
			{Code: "new RegExp(\"(?<bad\"); new RegExp(\"[()]\"); /\\\\p\\{Letter\\}/; /[()]/;",
				Options: []any{map[string]any{"version": "6"}}},
		}, invalid: []rule_tester.InvalidTestCase{
			{Code: "/a/d; /a/v; /(?<x>a)(?<=a)/su;",
				Options: []any{map[string]any{"version": "6"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-d-flag' is not supported until Node.js >=16.0.0. The configured version range is '6'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 5}, {MessageId: "not-supported-till", Message: "'regexp-v-flag' is not supported until Node.js >=20.0.0. The configured version range is '6'.", Line: 1, Column: 7, EndLine: 1, EndColumn: 11}, {MessageId: "not-supported-till", Message: "'regexp-lookbehind-assertions' is not supported until Node.js >=8.10.0. The configured version range is '6'.", Line: 1, Column: 13, EndLine: 1, EndColumn: 30}, {MessageId: "not-supported-till", Message: "'regexp-named-capture-groups' is not supported until Node.js >=10.0.0. The configured version range is '6'.", Line: 1, Column: 13, EndLine: 1, EndColumn: 30}, {MessageId: "not-supported-till", Message: "'regexp-s-flag' is not supported until Node.js >=8.10.0. The configured version range is '6'.", Line: 1, Column: 13, EndLine: 1, EndColumn: 30}}},
			{Code: "/\\p{Script=Dogra}/u; /\\p{Script=Elymaic}/u; /\\p{Script=Chorasmian}/u; /\\p{Script=Toto}/u; /\\p{Script=Kawi}/u;",
				Options: []any{map[string]any{"version": "10"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes-2019' is not supported until Node.js >=12.1.0 || ^10.16.0. The configured version range is '10'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 20}, {MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes-2020' is not supported until Node.js >=13.12.0 || ^12.17.0. The configured version range is '10'.", Line: 1, Column: 22, EndLine: 1, EndColumn: 43}, {MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes-2021' is not supported until Node.js >=17.2.0 || ^16.14.0. The configured version range is '10'.", Line: 1, Column: 45, EndLine: 1, EndColumn: 69}, {MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes-2022' is not supported until Node.js >=19.1.0 || ^18.13.0. The configured version range is '10'.", Line: 1, Column: 71, EndLine: 1, EndColumn: 89}, {MessageId: "not-supported-yet", Message: "'regexp-unicode-property-escapes-2023' is not supported in Node.js. The configured version range is '10'.", Line: 1, Column: 91, EndLine: 1, EndColumn: 109}}},
			{Code: "/\\p{Extended_Pictographic}/u; /\\p{ExtPict}/u; /[\\p{L}]/v;",
				Options: []any{map[string]any{"version": "10"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes-2019' is not supported until Node.js >=12.1.0 || ^10.16.0. The configured version range is '10'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}, {MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes-2021' is not supported until Node.js >=17.2.0 || ^16.14.0. The configured version range is '10'.", Line: 1, Column: 31, EndLine: 1, EndColumn: 45}, {MessageId: "not-supported-till", Message: "'regexp-v-flag' is not supported until Node.js >=20.0.0. The configured version range is '10'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 57}}},
			{Code: "({get x(){},set x(v){}, default:1}); object.class; var a = [1,];",
				Options: []any{map[string]any{"version": "0.0.0"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'accessor-properties' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 3, EndLine: 1, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'accessor-properties' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 13, EndLine: 1, EndColumn: 23}, {MessageId: "not-supported-till", Message: "'keyword-properties' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 25, EndLine: 1, EndColumn: 34}, {MessageId: "not-supported-till", Message: "'keyword-properties' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 38, EndLine: 1, EndColumn: 50}, {MessageId: "not-supported-till", Message: "'trailing-commas' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 60, EndLine: 1, EndColumn: 64}}},
			{Code: "for(var a = 1 in object) {} if (ok) function f(){} label: function g(){}",
				Options: []any{map[string]any{"version": "0.0.0"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'initializers-in-for-in' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 13, EndLine: 1, EndColumn: 14}, {MessageId: "not-supported-till", Message: "'function-declarations-in-if-statement-clauses-without-block' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 37, EndLine: 1, EndColumn: 51}, {MessageId: "not-supported-till", Message: "'labelled-function-declarations' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 52, EndLine: 1, EndColumn: 73}}},
			{Code: "try {} catch (e) { var e = 1; {var e;} function f(){var e;} }",
				Options: []any{map[string]any{"version": "0.0.0"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'shadow-catch-param' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 24, EndLine: 1, EndColumn: 29}, {MessageId: "not-supported-till", Message: "'shadow-catch-param' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 36, EndLine: 1, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'block-scoped-functions' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 40, EndLine: 1, EndColumn: 60}}},
			{Code: "obj.__defineGetter__; __lookupSetter__; var __defineSetter__ = custom; __defineSetter__();",
				Options: []any{map[string]any{"version": "0.0.0"}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 5, EndLine: 1, EndColumn: 21}, {MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 23, EndLine: 1, EndColumn: 39}}},
		}},
	}
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) { runSyntaxTests(t, group.valid, group.invalid) })
	}
}

// Each builtin path and receiver/property pair in the pinned feature table
// is independently reachable. Ignore other features to isolate its boundary.
func TestESSyntaxBuiltinFeatures(t *testing.T) {
	cases := []struct {
		feature, code, supported string
		errors                   []rule_tester.InvalidTestCaseError
	}{
		{feature: "array-from", code: "Array.from;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-from' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "array-isarray", code: "Array.isArray;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-isarray' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "array-of", code: "Array.of;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-of' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9}}},
		{feature: "array-prototype-copywithin", code: "([]).copyWithin;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-copywithin' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "array-prototype-entries", code: "([]).entries;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-entries' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "array-prototype-every", code: "([]).every;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-every' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "array-prototype-fill", code: "([]).fill;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-fill' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "array-prototype-filter", code: "([]).filter;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-filter' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "array-prototype-find", code: "([]).find;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-find' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "array-prototype-findindex", code: "([]).findIndex;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findindex' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "array-prototype-findlast-findlastindex", code: "([]).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "array-prototype-findlast-findlastindex", code: "([]).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Int8Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 27}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Int8Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint8Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint8Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 33}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint8ClampedArray()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 35}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint8ClampedArray()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 40}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Int16Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Int16Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 33}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint16Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint16Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 34}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Int32Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Int32Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 33}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint32Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Uint32Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 34}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Float32Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Float32Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 35}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Float64Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new Float64Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 35}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new BigInt64Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new BigInt64Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 36}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new BigUint64Array()).findLast;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "array-prototype-findlast-findlastindex", code: "(new BigUint64Array()).findLastIndex;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-findlast-findlastindex' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 37}}},
		{feature: "array-prototype-flat", code: "([]).flat;", supported: ">=11.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-flat' is not supported until Node.js >=11.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "array-prototype-flat", code: "([]).flatMap;", supported: ">=11.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-flat' is not supported until Node.js >=11.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "array-prototype-foreach", code: "([]).forEach;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-foreach' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "array-prototype-includes", code: "([]).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "array-prototype-includes", code: "(new Int8Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 27}}},
		{feature: "array-prototype-includes", code: "(new Uint8Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-includes", code: "(new Uint8ClampedArray()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 35}}},
		{feature: "array-prototype-includes", code: "(new Int16Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-includes", code: "(new Uint16Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-includes", code: "(new Int32Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-includes", code: "(new Uint32Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-includes", code: "(new Float32Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-includes", code: "(new Float64Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-includes", code: "(new BigInt64Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "array-prototype-includes", code: "(new BigUint64Array()).includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "array-prototype-indexof", code: "([]).indexOf;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-indexof' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "array-prototype-keys", code: "([]).keys;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-keys' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "array-prototype-lastindexof", code: "([]).lastIndexOf;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-lastindexof' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
		{feature: "array-prototype-map", code: "([]).map;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-map' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9}}},
		{feature: "array-prototype-reduce", code: "([]).reduce;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-reduce' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "array-prototype-reduceright", code: "([]).reduceRight;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-reduceright' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
		{feature: "array-prototype-some", code: "([]).some;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-some' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "array-prototype-toreversed", code: "([]).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "array-prototype-toreversed", code: "(new Int8Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-toreversed", code: "(new Uint8Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-toreversed", code: "(new Uint8ClampedArray()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 37}}},
		{feature: "array-prototype-toreversed", code: "(new Int16Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-toreversed", code: "(new Uint16Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "array-prototype-toreversed", code: "(new Int32Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-toreversed", code: "(new Uint32Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "array-prototype-toreversed", code: "(new Float32Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "array-prototype-toreversed", code: "(new Float64Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "array-prototype-toreversed", code: "(new BigInt64Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 33}}},
		{feature: "array-prototype-toreversed", code: "(new BigUint64Array()).toReversed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 34}}},
		{feature: "array-prototype-tosorted", code: "([]).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "array-prototype-tosorted", code: "(new Int8Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 27}}},
		{feature: "array-prototype-tosorted", code: "(new Uint8Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-tosorted", code: "(new Uint8ClampedArray()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 35}}},
		{feature: "array-prototype-tosorted", code: "(new Int16Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-tosorted", code: "(new Uint16Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-tosorted", code: "(new Int32Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-prototype-tosorted", code: "(new Uint32Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-prototype-tosorted", code: "(new Float32Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-tosorted", code: "(new Float64Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "array-prototype-tosorted", code: "(new BigInt64Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "array-prototype-tosorted", code: "(new BigUint64Array()).toSorted;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "array-prototype-tospliced", code: "([]).toSpliced;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tospliced' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "array-prototype-values", code: "([]).values;", supported: ">=10.9.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-values' is not supported until Node.js >=10.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "array-prototype-with", code: "([]).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "array-prototype-with", code: "(new Int8Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 23}}},
		{feature: "array-prototype-with", code: "(new Uint8Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "array-prototype-with", code: "(new Uint8ClampedArray()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "array-prototype-with", code: "(new Int16Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "array-prototype-with", code: "(new Uint16Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}}},
		{feature: "array-prototype-with", code: "(new Int32Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "array-prototype-with", code: "(new Uint32Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}}},
		{feature: "array-prototype-with", code: "(new Float32Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 26}}},
		{feature: "array-prototype-with", code: "(new Float64Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 26}}},
		{feature: "array-prototype-with", code: "(new BigInt64Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 27}}},
		{feature: "array-prototype-with", code: "(new BigUint64Array()).with;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-with' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 28}}},
		{feature: "array-string-prototype-at", code: "([]).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
		{feature: "array-string-prototype-at", code: "(\"text\").at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "array-string-prototype-at", code: "(new Int8Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "array-string-prototype-at", code: "(new Uint8Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "array-string-prototype-at", code: "(new Uint8ClampedArray()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "array-string-prototype-at", code: "(new Int16Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "array-string-prototype-at", code: "(new Uint16Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 23}}},
		{feature: "array-string-prototype-at", code: "(new Int32Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "array-string-prototype-at", code: "(new Uint32Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 23}}},
		{feature: "array-string-prototype-at", code: "(new Float32Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "array-string-prototype-at", code: "(new Float64Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "array-string-prototype-at", code: "(new BigInt64Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}}},
		{feature: "array-string-prototype-at", code: "(new BigUint64Array()).at;", supported: ">=16.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 26}}},
		{feature: "atomics-waitasync", code: "Atomics.waitAsync;", supported: ">=16.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'atomics-waitasync' is not supported until Node.js >=16.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "atomics", code: "Atomics;", supported: ">=8.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'atomics' is not supported until Node.js >=8.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
		{feature: "bigint", code: "BigInt;", supported: ">=10.4.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'bigint' is not supported until Node.js >=10.4.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 7}}},
		{feature: "bigint", code: "BigInt64Array;", supported: ">=10.4.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'bigint' is not supported until Node.js >=10.4.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "bigint", code: "BigUint64Array;", supported: ">=10.4.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'bigint' is not supported until Node.js >=10.4.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "date-now", code: "Date.now;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'date-now' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9}}},
		{feature: "date-prototype-getyear-setyear", code: "(new Date()).getYear;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'date-prototype-getyear-setyear' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "date-prototype-getyear-setyear", code: "(new Date()).setYear;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'date-prototype-getyear-setyear' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "date-prototype-togmtstring", code: "(new Date()).toGMTString;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'date-prototype-togmtstring' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}}},
		{feature: "escape-unescape", code: "escape;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'escape-unescape' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 7}}},
		{feature: "escape-unescape", code: "unescape;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'escape-unescape' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9}}},
		{feature: "function-prototype-bind", code: "((function(){})).bind;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'function-prototype-bind' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "global-this", code: "globalThis;", supported: ">=12.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'global-this' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "intl-datetimeformat-prototype-formatrange", code: "(new Intl.DateTimeFormat()).formatRange;", supported: ">=12.9.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-datetimeformat-prototype-formatrange' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 40}}},
		{feature: "intl-datetimeformat-prototype-formattoparts", code: "(new Intl.DateTimeFormat()).formatToParts;", supported: ">=12.9.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-datetimeformat-prototype-formattoparts' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 42}}},
		{feature: "intl-displaynames", code: "Intl.DisplayNames;", supported: ">=14.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-displaynames' is not supported until Node.js >=14.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "intl-getcanonicallocales", code: "Intl.getCanonicalLocales;", supported: ">=7.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-getcanonicallocales' is not supported until Node.js >=7.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}}},
		{feature: "intl-listformat", code: "Intl.ListFormat;", supported: ">=12.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-listformat' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "intl-locale", code: "Intl.Locale;", supported: ">=12.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-locale' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "intl-numberformat-prototype-formatrange", code: "(new Intl.NumberFormat()).formatRange;", supported: ">=19.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-numberformat-prototype-formatrange' is not supported until Node.js >=19.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 38}}},
		{feature: "intl-numberformat-prototype-formatrangetoparts", code: "(new Intl.NumberFormat()).formatRangeToParts;", supported: ">=19.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-numberformat-prototype-formatrangetoparts' is not supported until Node.js >=19.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 45}}},
		{feature: "intl-numberformat-prototype-formattoparts", code: "(new Intl.NumberFormat()).formatToParts;", supported: ">=10.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-numberformat-prototype-formattoparts' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 40}}},
		{feature: "intl-pluralrules-prototype-selectrange", code: "(new Intl.PluralRules()).selectRange;", supported: ">=19.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-pluralrules-prototype-selectrange' is not supported until Node.js >=19.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 37}}},
		{feature: "intl-pluralrules", code: "Intl.PluralRules;", supported: ">=10.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-pluralrules' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
		{feature: "intl-relativetimeformat", code: "Intl.RelativeTimeFormat;", supported: ">=12.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-relativetimeformat' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "intl-segmenter", code: "Intl.Segmenter;", supported: ">=16.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-segmenter' is not supported until Node.js >=16.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "intl-supportedvaluesof", code: "Intl.supportedValuesOf;", supported: ">=18.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-supportedvaluesof' is not supported until Node.js >=18.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 23}}},
		{feature: "json", code: "JSON;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'json' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 5}}},
		{feature: "map", code: "Map;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'map' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 4}}},
		{feature: "math-acosh", code: "Math.acosh;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-acosh' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-asinh", code: "Math.asinh;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-asinh' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-atanh", code: "Math.atanh;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-atanh' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-cbrt", code: "Math.cbrt;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-cbrt' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-clz32", code: "Math.clz32;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-clz32' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-cosh", code: "Math.cosh;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-cosh' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-expm1", code: "Math.expm1;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-expm1' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-fround", code: "Math.fround;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-fround' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "math-hypot", code: "Math.hypot;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-hypot' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-imul", code: "Math.imul;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-imul' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-log10", code: "Math.log10;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-log10' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-log1p", code: "Math.log1p;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-log1p' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "math-log2", code: "Math.log2;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-log2' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-sign", code: "Math.sign;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-sign' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-sinh", code: "Math.sinh;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-sinh' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-tanh", code: "Math.tanh;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-tanh' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "math-trunc", code: "Math.trunc;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'math-trunc' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "number-epsilon", code: "Number.EPSILON;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-epsilon' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "number-isfinite", code: "Number.isFinite;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-isfinite' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "number-isinteger", code: "Number.isInteger;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-isinteger' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
		{feature: "number-isnan", code: "Number.isNaN;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-isnan' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "number-issafeinteger", code: "Number.isSafeInteger;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-issafeinteger' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "number-maxsafeinteger", code: "Number.MAX_SAFE_INTEGER;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-maxsafeinteger' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "number-minsafeinteger", code: "Number.MIN_SAFE_INTEGER;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-minsafeinteger' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "number-parsefloat", code: "Number.parseFloat;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-parsefloat' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "number-parseint", code: "Number.parseInt;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'number-parseint' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "object-assign", code: "Object.assign;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-assign' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "object-create", code: "Object.create;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-create' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "object-defineproperties", code: "Object.defineProperties;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-defineproperties' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 24}}},
		{feature: "object-defineproperty", code: "Object.defineProperty;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-defineproperty' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "object-entries", code: "Object.entries;", supported: ">=7.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-entries' is not supported until Node.js >=7.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "object-freeze", code: "Object.freeze;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-freeze' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "object-fromentries", code: "Object.fromEntries;", supported: ">=12.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-fromentries' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "object-getownpropertydescriptor", code: "Object.getOwnPropertyDescriptor;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-getownpropertydescriptor' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 32}}},
		{feature: "object-getownpropertydescriptors", code: "Object.getOwnPropertyDescriptors;", supported: ">=7.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-getownpropertydescriptors' is not supported until Node.js >=7.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 33}}},
		{feature: "object-getownpropertynames", code: "Object.getOwnPropertyNames;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-getownpropertynames' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 27}}},
		{feature: "object-getownpropertysymbols", code: "Object.getOwnPropertySymbols;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-getownpropertysymbols' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}}},
		{feature: "object-getprototypeof", code: "Object.getPrototypeOf;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-getprototypeof' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "object-hasown", code: "Object.hasOwn;", supported: ">=16.9.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "object-is", code: "Object.is;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-is' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "object-isextensible", code: "Object.isExtensible;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-isextensible' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 20}}},
		{feature: "object-isfrozen", code: "Object.isFrozen;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-isfrozen' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "object-issealed", code: "Object.isSealed;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-issealed' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "object-keys", code: "Object.keys;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-keys' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "object-map-groupby", code: "Object.groupBy;", supported: ">=21.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-map-groupby' is not supported until Node.js >=21.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "object-map-groupby", code: "Map.groupBy;", supported: ">=21.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-map-groupby' is not supported until Node.js >=21.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "object-preventextensions", code: "Object.preventExtensions;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-preventextensions' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 25}}},
		{feature: "object-seal", code: "Object.seal;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-seal' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "object-setprototypeof", code: "Object.setPrototypeOf;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-setprototypeof' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "object-values", code: "Object.values;", supported: ">=7.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-values' is not supported until Node.js >=7.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "promise-all-settled", code: "Promise.allSettled;", supported: ">=12.9.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'promise-all-settled' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "promise-any", code: "AggregateError;", supported: ">=15.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'promise-any' is not supported until Node.js >=15.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "promise-any", code: "Promise.any;", supported: ">=15.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'promise-any' is not supported until Node.js >=15.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "promise-prototype-finally", code: "(new Promise(function(){})).finally;", supported: ">=10.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'promise-prototype-finally' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 36}}},
		{feature: "promise-withresolvers", code: "Promise.withResolvers;", supported: ">=22.11.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'promise-withresolvers' is not supported until Node.js >=22.11.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "promise", code: "Promise;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'promise' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
		{feature: "proxy", code: "Proxy;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'proxy' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 6}}},
		{feature: "reflect", code: "Reflect;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'reflect' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
		{feature: "regexp-prototype-compile", code: "(/a/).compile;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-prototype-compile' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "regexp-prototype-flags", code: "(/a/).flags;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-prototype-flags' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "resizable-and-growable-arraybuffers", code: "(new ArrayBuffer()).maxByteLength;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 34}}},
		{feature: "resizable-and-growable-arraybuffers", code: "(new ArrayBuffer()).resizable;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}}},
		{feature: "resizable-and-growable-arraybuffers", code: "(new ArrayBuffer()).resize;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 27}}},
		{feature: "resizable-and-growable-arraybuffers", code: "(new SharedArrayBuffer()).grow;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}}},
		{feature: "resizable-and-growable-arraybuffers", code: "(new SharedArrayBuffer()).growable;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 35}}},
		{feature: "resizable-and-growable-arraybuffers", code: "(new SharedArrayBuffer()).maxByteLength;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 40}}},
		{feature: "set", code: "Set;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'set' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 4}}},
		{feature: "shared-array-buffer", code: "SharedArrayBuffer;", supported: ">=8.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'shared-array-buffer' is not supported until Node.js >=8.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-create-html-methods", code: "(\"text\").anchor;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "string-create-html-methods", code: "(\"text\").big;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "string-create-html-methods", code: "(\"text\").blink;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "string-create-html-methods", code: "(\"text\").bold;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "string-create-html-methods", code: "(\"text\").fixed;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "string-create-html-methods", code: "(\"text\").fontcolor;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "string-create-html-methods", code: "(\"text\").fontsize;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-create-html-methods", code: "(\"text\").italics;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
		{feature: "string-create-html-methods", code: "(\"text\").link;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "string-create-html-methods", code: "(\"text\").small;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 15}}},
		{feature: "string-create-html-methods", code: "(\"text\").strike;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "string-create-html-methods", code: "(\"text\").sub;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "string-create-html-methods", code: "(\"text\").sup;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-create-html-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "string-fromcodepoint", code: "String.fromCodePoint;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-fromcodepoint' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "string-prototype-codepointat", code: "(\"text\").codePointAt;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-codepointat' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "string-prototype-endswith", code: "(\"text\").endsWith;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-endswith' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-prototype-includes", code: "(\"text\").includes;", supported: ">=6.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-includes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-prototype-iswellformed-towellformed", code: "(\"text\").isWellFormed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "string-prototype-iswellformed-towellformed", code: "(\"text\").toWellFormed;", supported: ">=20.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 22}}},
		{feature: "string-prototype-matchall", code: "(\"text\").matchAll;", supported: ">=12.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-matchall' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-prototype-normalize", code: "(\"text\").normalize;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-normalize' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "string-prototype-padstart-padend", code: "(\"text\").padEnd;", supported: ">=8.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-padstart-padend' is not supported until Node.js >=8.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "string-prototype-padstart-padend", code: "(\"text\").padStart;", supported: ">=8.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-padstart-padend' is not supported until Node.js >=8.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-prototype-repeat", code: "(\"text\").repeat;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-repeat' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "string-prototype-replaceall", code: "(\"text\").replaceAll;", supported: ">=15.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-replaceall' is not supported until Node.js >=15.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 20}}},
		{feature: "string-prototype-startswith", code: "(\"text\").startsWith;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-startswith' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 20}}},
		{feature: "string-prototype-substr", code: "(\"text\").substr;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-substr' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 16}}},
		{feature: "string-prototype-trim", code: "(\"text\").trim;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-trim' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14}}},
		{feature: "string-prototype-trimleft-trimright", code: "(\"text\").trimLeft;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-trimleft-trimright' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "string-prototype-trimleft-trimright", code: "(\"text\").trimRight;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-trimleft-trimright' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "string-prototype-trimstart-trimend", code: "(\"text\").trimEnd;", supported: ">=10.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-trimstart-trimend' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}}},
		{feature: "string-prototype-trimstart-trimend", code: "(\"text\").trimStart;", supported: ">=10.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-prototype-trimstart-trimend' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19}}},
		{feature: "string-raw", code: "String.raw;", supported: ">=4.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'string-raw' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "symbol-prototype-description", code: "(Symbol()).description;", supported: ">=11.0.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'symbol-prototype-description' is not supported until Node.js >=11.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 23}}},
		{feature: "symbol", code: "Symbol;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'symbol' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 7}}},
		{feature: "typed-arrays", code: "Int8Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10}}},
		{feature: "typed-arrays", code: "Uint8Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "typed-arrays", code: "Uint8ClampedArray;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18}}},
		{feature: "typed-arrays", code: "Int16Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "typed-arrays", code: "Uint16Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "typed-arrays", code: "Int32Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11}}},
		{feature: "typed-arrays", code: "Uint32Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 12}}},
		{feature: "typed-arrays", code: "Float32Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "typed-arrays", code: "Float64Array;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 13}}},
		{feature: "typed-arrays", code: "DataView;", supported: ">=0.10.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'typed-arrays' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9}}},
		{feature: "weak-map", code: "WeakMap;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'weak-map' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
		{feature: "weak-set", code: "WeakSet;", supported: ">=0.12.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'weak-set' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
		{feature: "weakrefs", code: "FinalizationRegistry;", supported: ">=14.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'weakrefs' is not supported until Node.js >=14.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 21}}},
		{feature: "weakrefs", code: "WeakRef;", supported: ">=14.6.0", errors: []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'weakrefs' is not supported until Node.js >=14.6.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8}}},
	}
	for _, item := range cases {
		t.Run(item.code, func(t *testing.T) {
			ignores := []any{}
			for _, feature := range features {
				if feature.name != item.feature {
					ignores = append(ignores, feature.name)
				}
			}
			runSyntaxTests(t, []rule_tester.ValidTestCase{
				{Code: item.code, Options: map[string]any{"version": item.supported, "ignores": ignores}},
				{Code: item.code, Options: map[string]any{"version": "0.0.0", "ignores": append(append([]any{}, ignores...), "no-"+item.feature)}},
				{Code: item.code, Options: map[string]any{"version": "0.0.0", "ignores": append(append([]any{}, ignores...), camelName(item.feature))}},
			}, []rule_tester.InvalidTestCase{
				{Code: item.code, Options: map[string]any{"version": "0.0.0", "ignores": ignores}, Errors: item.errors},
			})
		})
	}
}

// TypeScript project information follows es-x's optional typed receiver checks.
func TestESSyntaxTypedReceivers(t *testing.T) {
	rule_tester.RunRuleTester(syntaxRoot(t), "tsconfig.json", t, &ESSyntaxRule, nil, []rule_tester.InvalidTestCase{
		{Code: "declare const xs: ReadonlyArray<number>;\nxs.toSorted(); xs['toReversed']();\ndeclare const text: string;\ntext.isWellFormed();\nfunction first<T extends readonly number[]>(value: T) { return value.at(0); }\ndeclare const union: string | number[];\nunion.at(0);\ninterface Custom { toSorted(): void }\ndeclare const custom: Custom;\ncustom.toSorted();\ndeclare const formatter: Intl.DateTimeFormat;\nformatter.formatRange(new Date(), new Date());\ndeclare const promise: Promise<number>;\npromise.finally(() => {});\ndeclare const mystery: unknown;\nmystery.toSorted();\ndeclare const call: () => void;\ncall.bind(null);\n",
			FileName:        "typed.ts",
			Options:         []any{map[string]any{"version": "16.0.0"}},
			Settings:        map[string]any{"es-x": map[string]any{"aggressive": false}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 2, Column: 1, EndLine: 2, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 2, Column: 16, EndLine: 2, EndColumn: 32}, {MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 4, Column: 1, EndLine: 4, EndColumn: 18}, {MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '16.0.0'.", Line: 5, Column: 64, EndLine: 5, EndColumn: 72}, {MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '16.0.0'.", Line: 7, Column: 1, EndLine: 7, EndColumn: 9}}},
		{Code: "declare const xs: ReadonlyArray<number>;\nxs.toSorted(); xs['toReversed']();\ndeclare const text: string;\ntext.isWellFormed();\nfunction first<T extends readonly number[]>(value: T) { return value.at(0); }\ndeclare const union: string | number[];\nunion.at(0);\ninterface Custom { toSorted(): void }\ndeclare const custom: Custom;\ncustom.toSorted();\ndeclare const formatter: Intl.DateTimeFormat;\nformatter.formatRange(new Date(), new Date());\ndeclare const promise: Promise<number>;\npromise.finally(() => {});\ndeclare const mystery: unknown;\nmystery.toSorted();\ndeclare const call: () => void;\ncall.bind(null);\n",
			FileName:        "typed.ts",
			Options:         []any{map[string]any{"version": "16.0.0"}},
			Settings:        map[string]any{"es-x": map[string]any{"aggressive": true}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 2, Column: 1, EndLine: 2, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 2, Column: 16, EndLine: 2, EndColumn: 32}, {MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 4, Column: 1, EndLine: 4, EndColumn: 18}, {MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '16.0.0'.", Line: 5, Column: 64, EndLine: 5, EndColumn: 72}, {MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '16.0.0'.", Line: 7, Column: 1, EndLine: 7, EndColumn: 9}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 16, Column: 1, EndLine: 16, EndColumn: 17}}},
	})
}

// Exported types occur in configuration APIs; parentheses do not widen ESTree reports.
func TestESSyntaxExportAndParenthesizedRanges(t *testing.T) {
	runSyntaxTests(t, nil, []rule_tester.InvalidTestCase{
		{Code: "obj[__defineGetter__]; obj[(\"__defineGetter__\")]; ({__defineGetter__}); function f(__defineGetter__) { return {__defineGetter__}; } ({[\"__lookupGetter__\"]: 1}); class C { __lookupSetter__() {} }",
			Options: []any{map[string]any{"version": "0.0.0"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 29, EndLine: 1, EndColumn: 47}, {MessageId: "not-supported-till", Message: "'property-shorthands' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 53, EndLine: 1, EndColumn: 69}, {MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 53, EndLine: 1, EndColumn: 69}, {MessageId: "not-supported-till", Message: "'property-shorthands' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 112, EndLine: 1, EndColumn: 128}, {MessageId: "not-supported-till", Message: "'computed-properties' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 135, EndLine: 1, EndColumn: 158}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 162, EndLine: 1, EndColumn: 195}}},
		{Code: "export type Result = string;\nexport interface Config {}\nexport enum Mode { One }\nexport namespace Options { export type Flag = boolean }\nexport declare function run(): void;\nexport import fs = require(\"fs\");\nexport default interface DefaultConfig {}",
			FileName:        "exports.ts",
			Options:         []any{map[string]any{"version": "8.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 2, Column: 1, EndLine: 2, EndColumn: 27}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 3, Column: 1, EndLine: 3, EndColumn: 25}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 4, Column: 1, EndLine: 4, EndColumn: 56}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 4, Column: 28, EndLine: 4, EndColumn: 54}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 5, Column: 1, EndLine: 5, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 6, Column: 1, EndLine: 6, EndColumn: 34}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '8.0.0'.", Line: 7, Column: 1, EndLine: 7, EndColumn: 42}}},
		{Code: "new ArrayBuffer(1, ({ maxByteLength: 2 }));\nclass C { [(key)] = 1; }",
			Options: []any{map[string]any{"version": "16.0.0"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'resizable-and-growable-arraybuffers' is not supported until Node.js >=20.0.0. The configured version range is '16.0.0'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 41}}},
		{Code: "for (var a = (1) in obj) {}\nobj[(\"__defineGetter__\")];",
			Options: []any{map[string]any{"version": "0.0.0"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'initializers-in-for-in' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 15, EndLine: 1, EndColumn: 16}, {MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 2, Column: 6, EndLine: 2, EndColumn: 24}}},
	})
}

// Cross-parser review: JSX, TypeScript-only nodes, aliases, and ECMAScript trivia.
func TestESSyntaxBoundaryReview(t *testing.T) {
	runSyntaxTests(t, []rule_tester.ValidTestCase{
		{Code: "([] as number[]).toSorted(); (\"x\" as string).isWellFormed(); const xs = [] as number[]; xs.toSorted();",
			FileName: "assertions.ts",
			Options:  []any{map[string]any{"version": "16"}}},
		{Code: "new Error(\"x\", ({cause: error} as object)); class E extends (Error as ErrorConstructor) { constructor(){ super(\"x\", {cause: error}); } }",
			FileName: "assertions.ts",
			Options:  []any{map[string]any{"version": "16"}}},
		{Code: "Object.hasOwn = custom; Object.hasOwn(obj,\"x\"); Object = custom; Object.hasOwn(obj,\"x\");",
			Options: []any{map[string]any{"version": "16"}}},
	}, []rule_tester.InvalidTestCase{
		{Code: "const view = <Object.default text=\"\\u{61}\" other=\"a\u2028b\" />;",
			FileName: "jsx.tsx",
			Options:  []any{map[string]any{"version": "0.0.0"}},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 2, EndColumn: 7}, {MessageId: "not-supported-till", Message: "'unicode-codepoint-escapes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 36, EndLine: 1, EndColumn: 42}, {MessageId: "not-supported-till", Message: "'json-superset' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 52, EndLine: 1, EndColumn: 52}}},
		{Code: "abstract class C { abstract value: string; accessor x = 1; accessor #y = 2; abstract method(): void; constructor(public readonly z = 3) {} }",
			FileName: "class.ts",
			Options:  []any{map[string]any{"version": "10"}},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '10'.", Line: 1, Column: 69, EndLine: 1, EndColumn: 71}}},
		{Code: "let values = []; values.push(1); values.toSorted(); const alias = Array; alias().toSorted(); const format = Intl[\"DateTimeFormat\"]; new format().formatRange();",
			Options: []any{map[string]any{"version": "10"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '10'.", Line: 1, Column: 34, EndLine: 1, EndColumn: 49}}},
		{Code: "new RegExp(/(?<name>x)/u, \"d\"); RegExp(/x/s); const R = RegExp; R(\"(?<=a)b\", \"u\");",
			Options: []any{map[string]any{"version": "8"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-d-flag' is not supported until Node.js >=16.0.0. The configured version range is '8'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}, {MessageId: "not-supported-till", Message: "'regexp-named-capture-groups' is not supported until Node.js >=10.0.0. The configured version range is '8'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 31}, {MessageId: "not-supported-till", Message: "'regexp-named-capture-groups' is not supported until Node.js >=10.0.0. The configured version range is '8'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 25}, {MessageId: "not-supported-till", Message: "'regexp-s-flag' is not supported until Node.js >=8.10.0. The configured version range is '8'.", Line: 1, Column: 40, EndLine: 1, EndColumn: 44}, {MessageId: "not-supported-till", Message: "'regexp-lookbehind-assertions' is not supported until Node.js >=8.10.0. The configured version range is '8'.", Line: 1, Column: 65, EndLine: 1, EndColumn: 82}}},
		{Code: "const args = [\"x\", \"d\"]; new RegExp(...args); RegExp(\"(?<a>x)\", unknown); new RegExp(\"[\", \"sv\");",
			Options: []any{map[string]any{"version": "8"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'regexp-named-capture-groups' is not supported until Node.js >=10.0.0. The configured version range is '8'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 73}, {MessageId: "not-supported-till", Message: "'regexp-s-flag' is not supported until Node.js >=8.10.0. The configured version range is '8'.", Line: 1, Column: 75, EndLine: 1, EndColumn: 96}, {MessageId: "not-supported-till", Message: "'regexp-v-flag' is not supported until Node.js >=20.0.0. The configured version range is '8'.", Line: 1, Column: 75, EndLine: 1, EndColumn: 96}}},
		{Code: "function f({a} = {}, [...xs]) { return a; } ({x = 1, ...rest} = obj); for (const [x] of rows) {}",
			Options: []any{map[string]any{"version": "0.0.0"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'default-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 20}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 15}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 22, EndLine: 1, EndColumn: 29}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 46, EndLine: 1, EndColumn: 62}, {MessageId: "not-supported-till", Message: "'rest-spread-properties' is not supported until Node.js >=8.3.0. The configured version range is '0.0.0'.", Line: 1, Column: 54, EndLine: 1, EndColumn: 61}, {MessageId: "not-supported-till", Message: "'for-of-loops' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 71, EndLine: 1, EndColumn: 97}, {MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 76, EndLine: 1, EndColumn: 85}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 82, EndLine: 1, EndColumn: 85}}},
		{Code: "const named = function Object() { return Object.hasOwn; }; const other = class Object { static x = Object.hasOwn; }; Object.hasOwn;",
			Options: []any{map[string]any{"version": "16"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 118, EndLine: 1, EndColumn: 131}}},
		{Code: "const {hasOwn: own} = Object; own(obj,\"x\"); const {[\"has\" + \"Own\"]: own2} = Object; own2(obj,\"x\");",
			Options: []any{map[string]any{"version": "16"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 8, EndLine: 1, EndColumn: 19}, {MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 1, Column: 52, EndLine: 1, EndColumn: 73}}},
		{Code: "#!/usr/bin/env node\u2028var x = \"\U0001f600\u2029\"; \"\\u{1F600}\";",
			Options: []any{map[string]any{"version": "0.0.0"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'json-superset' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 2, Column: 12, EndLine: 2, EndColumn: 12}, {MessageId: "not-supported-till", Message: "'unicode-codepoint-escapes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 3, Column: 5, EndLine: 3, EndColumn: 14}}},
		{Code: "\"use\\x20strict\"; { function f() {} } class C {}",
			Options: []any{map[string]any{"version": "4"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'block-scoped-functions' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 20, EndLine: 1, EndColumn: 35}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 38, EndLine: 1, EndColumn: 48}}},
		{Code: "type __lookupGetter__ = string; interface __defineGetter__ {} const obj = { [Symbol.iterator]() {} };",
			FileName: "types.ts",
			Options:  []any{map[string]any{"version": "0.0.0"}},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 63, EndLine: 1, EndColumn: 102}, {MessageId: "not-supported-till", Message: "'computed-properties' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 77, EndLine: 1, EndColumn: 99}, {MessageId: "not-supported-till", Message: "'property-shorthands' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 77, EndLine: 1, EndColumn: 99}, {MessageId: "not-supported-till", Message: "'symbol' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 78, EndLine: 1, EndColumn: 84}}},
	})
}

func TestESSyntaxReportingAndGlobals(t *testing.T) {
	runSyntaxTests(t, []rule_tester.ValidTestCase{
		{Code: "/* eslint-disable */\nObject.hasOwn(obj, \"x\"); [].toSorted();",
			Options: []any{map[string]any{"version": "16"}}},
		{Code: "Object.hasOwn(obj, \"x\"); new RegExp(\"x\", \"v\");",
			Options: []any{map[string]any{"version": "16"}}, Globals: map[string]any{"Object": "off", "RegExp": "off"}},
		{Code: "/* global Object: off, RegExp: off */\nObject.hasOwn(obj, \"x\"); new RegExp(\"x\", \"v\");",
			Options: []any{map[string]any{"version": "16"}}},
		{Code: "new RegExp(String.raw`\\p{Script=Kawi}`, \"u\");",
			Options: []any{map[string]any{"version": "16"}}, Globals: map[string]any{"String": "off"}},
	}, []rule_tester.InvalidTestCase{
		{Code: "// eslint-disable-next-line\nObject.hasOwn(obj, \"x\");\nObject.hasOwn(obj, \"y\");",
			Options: []any{map[string]any{"version": "16"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'object-hasown' is not supported until Node.js >=16.9.0. The configured version range is '16'.", Line: 3, Column: 1, EndLine: 3, EndColumn: 14}}},
	})
}

// Compare runtime AST roles and diagnostic ranges with the pinned JS rule.
func TestESSyntaxRuntimeASTBoundaries(t *testing.T) {
	runSyntaxTests(t, []rule_tester.ValidTestCase{
		{Code: "declare function f({x}, ...args: any[]): void; type T = ({x}, ...args: any[]) => void; interface I {f({x},...args:any[]):void}",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"}},
	}, []rule_tester.InvalidTestCase{
		{Code: "({a: {b}, c: [d], ...rest} = x); for ([a, ...b] of c) {} for ({a: [b]} in c) {}",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 2, EndLine: 1, EndColumn: 27}, {MessageId: "not-supported-till", Message: "'rest-spread-properties' is not supported until Node.js >=8.3.0. The configured version range is '0.0.0'.", Line: 1, Column: 19, EndLine: 1, EndColumn: 26}, {MessageId: "not-supported-till", Message: "'for-of-loops' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 34, EndLine: 1, EndColumn: 57}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 39, EndLine: 1, EndColumn: 48}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 63, EndLine: 1, EndColumn: 71}}},
		{Code: "__lookupGetter__; obj.__lookupGetter__; obj[__lookupGetter__]; ({__lookupGetter__}); ({[__lookupGetter__]:x});",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}, {MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 23, EndLine: 1, EndColumn: 39}, {MessageId: "not-supported-till", Message: "'property-shorthands' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 66, EndLine: 1, EndColumn: 82}, {MessageId: "not-supported-till", Message: "'legacy-object-prototype-accessor-methods' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 66, EndLine: 1, EndColumn: 82}, {MessageId: "not-supported-till", Message: "'computed-properties' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 88, EndLine: 1, EndColumn: 108}}},
		{Code: "new RegExp(String.raw`\\p{Script=Kawi}`, \"u\"); new RegExp(\"[\", \"duvy\");",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-yet", Message: "'regexp-unicode-property-escapes-2023' is not supported in Node.js. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 45}, {MessageId: "not-supported-till", Message: "'regexp-unicode-property-escapes' is not supported until Node.js >=10.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 45}, {MessageId: "not-supported-till", Message: "'regexp-u-flag' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 45}, {MessageId: "not-supported-till", Message: "'template-literals' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 39}, {MessageId: "not-supported-till", Message: "'string-raw' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 22}, {MessageId: "not-supported-till", Message: "'regexp-d-flag' is not supported until Node.js >=16.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 70}, {MessageId: "not-supported-till", Message: "'regexp-u-flag' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 70}, {MessageId: "not-supported-till", Message: "'regexp-v-flag' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 70}, {MessageId: "not-supported-till", Message: "'regexp-y-flag' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 70}}},
		{Code: "new Intl.DateTimeFormat().formatRange(a,b); (Intl?.DateTimeFormat)().formatRange(a,b); Intl.DateTimeFormat?.().formatRange(a,b);",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-datetimeformat-prototype-formatrange' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 38}, {MessageId: "not-supported-till", Message: "'optional-chaining' is not supported until Node.js >=14.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 50, EndLine: 1, EndColumn: 52}, {MessageId: "not-supported-till", Message: "'intl-datetimeformat-prototype-formatrange' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 1, Column: 88, EndLine: 1, EndColumn: 123}, {MessageId: "not-supported-till", Message: "'optional-chaining' is not supported until Node.js >=14.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 107, EndLine: 1, EndColumn: 109}}},
		{Code: "export declare function f(...args: any[]): void; declare class C {x: number; m(...args:any[]):void; get default():number;}",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 50, EndLine: 1, EndColumn: 123}, {MessageId: "not-supported-till", Message: "'accessor-properties' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 1, Column: 101, EndLine: 1, EndColumn: 122}}},
		{Code: "export interface I {new(...args: any[]):any; default(...args:any[]):void}; export type T = typeof import(\"x\"); export enum E {default=1}",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 74}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 76, EndLine: 1, EndColumn: 111}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 112, EndLine: 1, EndColumn: 137}}},
		{Code: "export namespace N {export const x=1}; export import x = require(\"x\"); import y = require(\"y\"); export = y;",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 38}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 28, EndLine: 1, EndColumn: 37}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 40, EndLine: 1, EndColumn: 71}}},
		{Code: "@dec export default class C { @dec [x] = 1; @dec method(@dec x = 1, ...rest:any[]){} }",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 6, EndLine: 1, EndColumn: 87}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 21, EndLine: 1, EndColumn: 87}, {MessageId: "not-supported-till", Message: "'class-fields' is not supported until Node.js >=12.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 37, EndLine: 1, EndColumn: 38}, {MessageId: "not-supported-till", Message: "'default-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 62, EndLine: 1, EndColumn: 67}, {MessageId: "not-supported-till", Message: "'rest-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 69, EndLine: 1, EndColumn: 82}}},
		{Code: "function f(this:object, x = 1, ...args:any[]){}; class C {constructor(public x=1, private y=2){}}",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'default-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 25, EndLine: 1, EndColumn: 30}, {MessageId: "not-supported-till", Message: "'rest-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 32, EndLine: 1, EndColumn: 45}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 50, EndLine: 1, EndColumn: 98}}},
		{Code: "function f(...args: any[]): any; function f(...args: any[]){return 1;}",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'rest-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 45, EndLine: 1, EndColumn: 59}}},
		{Code: "const f: (...args:any[])=>any = (...args)=>args; const o: {x?: number}= {}; o.x ??= 1;",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'arrow-functions' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 33, EndLine: 1, EndColumn: 48}, {MessageId: "not-supported-till", Message: "'rest-parameters' is not supported until Node.js >=6.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 34, EndLine: 1, EndColumn: 41}, {MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 50, EndLine: 1, EndColumn: 76}, {MessageId: "not-supported-till", Message: "'logical-assignment-operators' is not supported until Node.js >=15.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 81, EndLine: 1, EndColumn: 84}}},
		{Code: "interface I { [Symbol.iterator](): Iterator<any>; [x]: string; get default(): number; set default(x:number); }",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'symbol' is not supported until Node.js >=0.12.0. The configured version range is '0.0.0'.", Line: 1, Column: 16, EndLine: 1, EndColumn: 22}}},
		{Code: "const class1 = @dec class {}; export @dec class C {}",
			FileName:        "audit.ts",
			Options:         []any{map[string]any{"version": "0.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'block-scoped-variables' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 30}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 16, EndLine: 1, EndColumn: 29}, {MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '0.0.0'.", Line: 1, Column: 31, EndLine: 1, EndColumn: 53}, {MessageId: "not-supported-till", Message: "'classes' is not supported until Node.js >=4.0.0. The configured version range is '0.0.0'.", Line: 1, Column: 38, EndLine: 1, EndColumn: 53}}},
		{Code: "new Intl.DateTimeFormat().formatRange(a,b); (Intl?.DateTimeFormat)().formatRange(a,b); Intl.DateTimeFormat?.().formatRange(a,b);",
			Options:         []any{map[string]any{"version": "16"}},
			Settings:        map[string]any{"es-x": map[string]any{"aggressive": true}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'intl-numberformat-prototype-formatrange' is not supported until Node.js >=19.0.0. The configured version range is '16'.", Line: 1, Column: 45, EndLine: 1, EndColumn: 81}}},
		{Code: "for ([a = [...values], ...rest] of rows) {} for ({x, y: [z, ...rest]} of rows) {}",
			Options:         []any{map[string]any{"version": "4"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 6, EndLine: 1, EndColumn: 32}, {MessageId: "not-supported-till", Message: "'spread-elements' is not supported until Node.js >=5.0.0. The configured version range is '4'.", Line: 1, Column: 12, EndLine: 1, EndColumn: 21}, {MessageId: "not-supported-till", Message: "'destructuring' is not supported until Node.js >=6.0.0. The configured version range is '4'.", Line: 1, Column: 50, EndLine: 1, EndColumn: 70}}},
		{Code: "const key = String.raw`\\u0061t`; values[key]; new RegExp(String.raw`\\p{Script=${\"Ka\"}wi}`, \"u\");",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-yet", Message: "'regexp-unicode-property-escapes-2023' is not supported in Node.js. The configured version range is '16'.", Line: 1, Column: 47, EndLine: 1, EndColumn: 96}}},
	})
}
func TestESSyntaxTypedReceiverBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(syntaxRoot(t), "tsconfig.json", t, &ESSyntaxRule, nil, []rule_tester.InvalidTestCase{
		{Code: "\ninterface Derived extends Array<number> {}\ndeclare const derived: Derived; derived.toSorted();\ninterface User { toSorted(): number[] }\ndeclare const user: User; user.toSorted();\ntype Both = number[] & {tag: string};\ndeclare const both: Both; both.toSorted();\ndeclare const choice: string | number[] | User; choice.at(0); choice.toSorted();\ndeclare const maybe: number[] | undefined; maybe?.toSorted();\ndeclare const tuple: readonly [number, number]; tuple.toReversed();\ndeclare const mapped: Readonly<number[]>; mapped.toSorted();\ndeclare const str: `value-${number}`; str.isWellFormed();\nfunction constrained<T extends readonly string[], U extends T, V>(a:T,b:U,c:V) {a.toSorted();b.toSorted();c.toSorted();}\nfunction callable<T extends (...args:any[])=>void>(fn:T){fn.bind(null);}\ndeclare const anyValue:any; anyValue.toSorted();\ndeclare const unknownValue:unknown; unknownValue.toSorted();\ndeclare const neverValue:never; neverValue.toSorted();\ndeclare const objectValue:object; objectValue.toSorted();\nconst asserted = [] as number[]; asserted.toSorted();\n([] as number[]).toSorted(); ([] satisfies number[]).toSorted(); ([]!).toSorted();\nconst property='to'+'Sorted'; derived[property](); derived?.[property]();\ndeclare const expression: {toSorted: Array<number>['toSorted']}; expression.toSorted();\nnamespace Nested { export interface Array<T> { toSorted():T[] } }\ndeclare const named: Nested.Array<number>; named.toSorted();\ndeclare const intl: Intl.DateTimeFormat | Intl.NumberFormat; intl.formatRange(1,2);\ndeclare const arrayConstructor: ArrayConstructor; arrayConstructor.from([]);\n",
			FileName:        "typed.ts",
			Options:         []any{map[string]any{"version": "0.0.0", "ignores": []any{"modules", "classes", "block-scoped-variables", "arrow-functions", "default-parameters", "rest-parameters", "optional-chaining", "template-literals"}}},
			Settings:        map[string]any{"es-x": map[string]any{"aggressive": false}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 3, Column: 33, EndLine: 3, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 7, Column: 27, EndLine: 7, EndColumn: 40}, {MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 8, Column: 49, EndLine: 8, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 8, Column: 63, EndLine: 8, EndColumn: 78}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 9, Column: 44, EndLine: 9, EndColumn: 59}, {MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 10, Column: 49, EndLine: 10, EndColumn: 65}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 11, Column: 43, EndLine: 11, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 12, Column: 39, EndLine: 12, EndColumn: 55}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 13, Column: 81, EndLine: 13, EndColumn: 91}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 13, Column: 94, EndLine: 13, EndColumn: 104}, {MessageId: "not-supported-till", Message: "'function-prototype-bind' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 14, Column: 58, EndLine: 14, EndColumn: 65}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 19, Column: 34, EndLine: 19, EndColumn: 51}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 20, Column: 1, EndLine: 20, EndColumn: 26}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 20, Column: 30, EndLine: 20, EndColumn: 62}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 20, Column: 66, EndLine: 20, EndColumn: 80}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 24, Column: 44, EndLine: 24, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'intl-datetimeformat-prototype-formatrange' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 25, Column: 62, EndLine: 25, EndColumn: 78}, {MessageId: "not-supported-till", Message: "'intl-numberformat-prototype-formatrange' is not supported until Node.js >=19.0.0. The configured version range is '0.0.0'.", Line: 25, Column: 62, EndLine: 25, EndColumn: 78}}},
		{Code: "\ninterface Derived extends Array<number> {}\ndeclare const derived: Derived; derived.toSorted();\ninterface User { toSorted(): number[] }\ndeclare const user: User; user.toSorted();\ntype Both = number[] & {tag: string};\ndeclare const both: Both; both.toSorted();\ndeclare const choice: string | number[] | User; choice.at(0); choice.toSorted();\ndeclare const maybe: number[] | undefined; maybe?.toSorted();\ndeclare const tuple: readonly [number, number]; tuple.toReversed();\ndeclare const mapped: Readonly<number[]>; mapped.toSorted();\ndeclare const str: `value-${number}`; str.isWellFormed();\nfunction constrained<T extends readonly string[], U extends T, V>(a:T,b:U,c:V) {a.toSorted();b.toSorted();c.toSorted();}\nfunction callable<T extends (...args:any[])=>void>(fn:T){fn.bind(null);}\ndeclare const anyValue:any; anyValue.toSorted();\ndeclare const unknownValue:unknown; unknownValue.toSorted();\ndeclare const neverValue:never; neverValue.toSorted();\ndeclare const objectValue:object; objectValue.toSorted();\nconst asserted = [] as number[]; asserted.toSorted();\n([] as number[]).toSorted(); ([] satisfies number[]).toSorted(); ([]!).toSorted();\nconst property='to'+'Sorted'; derived[property](); derived?.[property]();\ndeclare const expression: {toSorted: Array<number>['toSorted']}; expression.toSorted();\nnamespace Nested { export interface Array<T> { toSorted():T[] } }\ndeclare const named: Nested.Array<number>; named.toSorted();\ndeclare const intl: Intl.DateTimeFormat | Intl.NumberFormat; intl.formatRange(1,2);\ndeclare const arrayConstructor: ArrayConstructor; arrayConstructor.from([]);\n",
			FileName:        "typed.ts",
			Options:         []any{map[string]any{"version": "0.0.0", "ignores": []any{"modules", "classes", "block-scoped-variables", "arrow-functions", "default-parameters", "rest-parameters", "optional-chaining", "template-literals"}}},
			Settings:        map[string]any{"es-x": map[string]any{"aggressive": true}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 3, Column: 33, EndLine: 3, EndColumn: 49}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 7, Column: 27, EndLine: 7, EndColumn: 40}, {MessageId: "not-supported-till", Message: "'array-string-prototype-at' is not supported until Node.js >=16.6.0. The configured version range is '0.0.0'.", Line: 8, Column: 49, EndLine: 8, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 8, Column: 63, EndLine: 8, EndColumn: 78}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 9, Column: 44, EndLine: 9, EndColumn: 59}, {MessageId: "not-supported-till", Message: "'array-prototype-toreversed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 10, Column: 49, EndLine: 10, EndColumn: 65}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 11, Column: 43, EndLine: 11, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 12, Column: 39, EndLine: 12, EndColumn: 55}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 13, Column: 81, EndLine: 13, EndColumn: 91}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 13, Column: 94, EndLine: 13, EndColumn: 104}, {MessageId: "not-supported-till", Message: "'function-prototype-bind' is not supported until Node.js >=0.10.0. The configured version range is '0.0.0'.", Line: 14, Column: 58, EndLine: 14, EndColumn: 65}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 15, Column: 29, EndLine: 15, EndColumn: 46}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 16, Column: 37, EndLine: 16, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 19, Column: 34, EndLine: 19, EndColumn: 51}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 20, Column: 1, EndLine: 20, EndColumn: 26}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 20, Column: 30, EndLine: 20, EndColumn: 62}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 20, Column: 66, EndLine: 20, EndColumn: 80}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 21, Column: 31, EndLine: 21, EndColumn: 48}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 21, Column: 52, EndLine: 21, EndColumn: 71}, {MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '0.0.0'.", Line: 24, Column: 44, EndLine: 24, EndColumn: 58}, {MessageId: "not-supported-till", Message: "'intl-datetimeformat-prototype-formatrange' is not supported until Node.js >=12.9.0. The configured version range is '0.0.0'.", Line: 25, Column: 62, EndLine: 25, EndColumn: 78}, {MessageId: "not-supported-till", Message: "'intl-numberformat-prototype-formatrange' is not supported until Node.js >=19.0.0. The configured version range is '0.0.0'.", Line: 25, Column: 62, EndLine: 25, EndColumn: 78}}},
	})
}

func TestESSyntaxStaticBindingLookup(t *testing.T) {
	runSyntaxTests(t, []rule_tester.ValidTestCase{
		{Code: "type String = string; new RegExp(String.raw`\\p{Script=Kawi}`, \"u\");",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "interface String {} new RegExp(String.raw`\\p{Script=Kawi}`, \"u\");",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "function f<String>() { new RegExp(String.raw`\\p{Script=Kawi}`, \"u\");}",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "function f(String: any) { new RegExp(String.raw`\\p{Script=Kawi}`, \"u\");}",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const String = custom; new RegExp(String.raw`\\p{Script=Kawi}`, \"u\");",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "type String = string; String().isWellFormed(); type Array = number[]; Array().toSorted();",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "function f<Array, String>() { Array().toSorted(); String().isWellFormed(); }",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "type String = string; const Alias = String; new RegExp(Alias.raw`\\p{Script=Kawi}`, \"u\");",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
	}, []rule_tester.InvalidTestCase{
		{Code: "const Alias = String; new RegExp(Alias.raw`\\p{Script=Kawi}`, \"u\");",
			FileName:        "scope.ts",
			Options:         []any{map[string]any{"version": "16"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "not-supported-yet", Message: "'regexp-unicode-property-escapes-2023' is not supported in Node.js. The configured version range is '16'.", Line: 1, Column: 23, EndLine: 1, EndColumn: 66}}},
	})
}

func TestESSyntaxConditionalListeners(t *testing.T) {
	raw, sf, err := rule_tester.NewProgramHelper(syntaxRoot(t)).CreateTestProgram("export const x = 1;\n", "listeners.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := lintprogram.NewFromCompiler(raw)

	getListeners := func(opts map[string]any) rule.RuleListeners {
		ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf}, p)
		var rawOpts []any
		if opts != nil {
			rawOpts = []any{opts}
		}
		return ESSyntaxRule.Run(ctx, rawOpts)
	}

	assertHas := func(t *testing.T, listeners rule.RuleListeners, kinds ...ast.Kind) {
		t.Helper()
		for _, kind := range kinds {
			if listeners[kind] == nil {
				t.Errorf("expected listener for %v to be registered", kind)
			}
		}
	}
	assertLacks := func(t *testing.T, listeners rule.RuleListeners, kinds ...ast.Kind) {
		t.Helper()
		for _, kind := range kinds {
			if listeners[kind] != nil {
				t.Errorf("expected listener for %v NOT to be registered", kind)
			}
		}
	}

	allModuleKinds := []ast.Kind{
		ast.KindImportDeclaration,
		ast.KindExportDeclaration,
		ast.KindExportAssignment,
		ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindVariableStatement,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration,
		ast.KindImportEqualsDeclaration,
	}

	t.Run("older Node 8 registers hot syntax and all 11 module kinds", func(t *testing.T) {
		l := getListeners(map[string]any{"version": "8.0.0"})
		assertHas(t, l, allModuleKinds...)
		assertHas(t, l,
			ast.KindStringLiteral, ast.KindRegularExpressionLiteral, ast.KindPrivateIdentifier,
			ast.KindPropertyDeclaration, ast.KindCallExpression, ast.KindBinaryExpression,
			ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
		)
		// trailing-commas (>=0.10.0) and trailing-function-commas (>=8.0.0) and
		// unicode-codepoint-escapes (>=4.0.0) and legacy-accessors (>=0.10.0) are supported in 8.0.0.
		assertLacks(t, l, ast.KindIdentifier, ast.KindObjectBindingPattern, ast.KindArrayBindingPattern)
	})

	t.Run("Node 12 registers all 11 module kinds and skips supported legacy kinds", func(t *testing.T) {
		l := getListeners(map[string]any{"version": "12.0.0"})
		assertHas(t, l, allModuleKinds...)
		assertHas(t, l,
			ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindBinaryExpression,
			ast.KindCallExpression, ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
			ast.KindRegularExpressionLiteral, ast.KindPrivateIdentifier, ast.KindClassStaticBlockDeclaration,
		)
		assertLacks(t, l,
			ast.KindStringLiteral, ast.KindIdentifier, ast.KindArrowFunction,
			ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression, ast.KindPropertyDeclaration,
		)
	})

	t.Run("Node 12 with ignores modules drops export-only kinds while preserving export-ns-from/arbitrary-names", func(t *testing.T) {
		l := getListeners(map[string]any{"version": "12.0.0", "ignores": []any{"modules"}})
		assertLacks(t, l,
			ast.KindExportAssignment, ast.KindFunctionDeclaration, ast.KindClassDeclaration,
			ast.KindVariableStatement, ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration,
			ast.KindEnumDeclaration, ast.KindModuleDeclaration, ast.KindImportEqualsDeclaration,
		)
		assertHas(t, l, ast.KindImportDeclaration, ast.KindExportDeclaration)
	})

	t.Run("default Node >=16.0.0 skips hot syntax and module kinds", func(t *testing.T) {
		l := getListeners(map[string]any{"version": ">=16.0.0"})
		assertHas(t, l,
			ast.KindClassStaticBlockDeclaration, ast.KindPrivateIdentifier,
			ast.KindRegularExpressionLiteral, ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
		)
		assertLacks(t, l, allModuleKinds...)
		assertLacks(t, l,
			ast.KindStringLiteral, ast.KindIdentifier, ast.KindNumericLiteral, ast.KindBigIntLiteral,
			ast.KindCallExpression, ast.KindNewExpression, ast.KindBinaryExpression,
			ast.KindArrowFunction, ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression,
			ast.KindPropertyDeclaration, ast.KindTemplateExpression, ast.KindNoSubstitutionTemplateLiteral,
		)
	})

	t.Run("Node >=20.0.0 only registers regexp literal and EndOfFile", func(t *testing.T) {
		l := getListeners(map[string]any{"version": ">=20.0.0"})
		assertHas(t, l, ast.KindRegularExpressionLiteral, rule.ListenerOnExit(ast.KindEndOfFile))
		assertLacks(t, l,
			ast.KindClassStaticBlockDeclaration, ast.KindPrivateIdentifier,
			ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
			ast.KindStringLiteral, ast.KindIdentifier, ast.KindCallExpression,
		)
	})

	t.Run("Node >=22.0.0 with ignores drops regexp listener and returns nil when all features ignored", func(t *testing.T) {
		l := getListeners(map[string]any{
			"version": ">=22.0.0",
			"ignores": []any{"regexp-unicode-property-escapes-2023"},
		})
		assertLacks(t, l, ast.KindRegularExpressionLiteral)
		assertHas(t, l, rule.ListenerOnExit(ast.KindEndOfFile))

		allIgnored := getListeners(map[string]any{
			"version": ">=22.11.0",
			"ignores": []any{"regexp-unicode-property-escapes-2023"},
		})
		if allIgnored != nil {
			t.Fatalf("expected nil listeners when all features are supported or ignored, got %d", len(allIgnored))
		}
	})

	t.Run("ignores disables StringLiteral escapes and class-fields listeners cleanly", func(t *testing.T) {
		l := getListeners(map[string]any{
			"version": "0.0.0",
			"ignores": []any{"unicode-codepoint-escapes", "json-superset"},
		})
		assertLacks(t, l, ast.KindStringLiteral, ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail)

		lClass := getListeners(map[string]any{
			"version": "10.0.0",
			"ignores": []any{"class-fields"},
		})
		assertLacks(t, lClass, ast.KindPropertyDeclaration)
		assertHas(t, lClass, ast.KindPrivateIdentifier)
	})
}

func TestESSyntaxAllModuleKindsAndGatedFeatures(t *testing.T) {
	// Verify all 11 exportable declaration kinds report "modules" on Node 12.0.0
	// and pass cleanly on Node >=16.0.0 or when "modules" is ignored.
	all11Code := `
import x from "a";
export { x };
export default 1;
export function f() {}
export class C {}
export const v = 1;
export interface I {}
export type T = number;
export enum E { A }
export namespace N {}
export import z = require("z");
`
	runSyntaxTests(t, []rule_tester.ValidTestCase{
		{Code: all11Code, FileName: "mods.ts", Options: []any{map[string]any{"version": ">=16.0.0"}}, LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: all11Code, FileName: "mods.ts", Options: []any{map[string]any{"version": ">=20.0.0"}}, LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: all11Code, FileName: "mods.ts", Options: []any{map[string]any{"version": ">=22.0.0"}}, LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: all11Code, FileName: "mods.ts", Options: []any{map[string]any{"version": "12.0.0", "ignores": []any{"modules"}}}, LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		// All 13 regexp features ignored on Node 0.0.0
		{
			Code: "/(?<g>a)(?<=b)\\p{Script=Kawi}/dsuvy; new RegExp('(?<g>a)(?<=b)\\\\p{Script=Kawi}', 'dsuvy');",
			Options: []any{map[string]any{
				"version": "0.0.0",
				"ignores": []any{
					"regexp-d-flag", "regexp-lookbehind-assertions", "regexp-named-capture-groups",
					"regexp-s-flag", "regexp-u-flag", "regexp-v-flag", "regexp-y-flag",
					"regexp-unicode-property-escapes", "regexp-unicode-property-escapes-2019",
					"regexp-unicode-property-escapes-2020", "regexp-unicode-property-escapes-2021",
					"regexp-unicode-property-escapes-2022", "regexp-unicode-property-escapes-2023",
				},
			}},
		},
		// Hashbang, trailing commas, escapes, legacy accessors clean at modern versions
		{Code: "#!/usr/bin/env node\nconst a = [1,]; function fn(x,) { return \"\\u{1F600}\u2028\"; } fn(1,); obj.__defineGetter__;", Options: []any{map[string]any{"version": ">=16.0.0"}}},
	}, []rule_tester.InvalidTestCase{
		{
			Code:            all11Code,
			FileName:        "mods.ts",
			Options:         []any{map[string]any{"version": "12.0.0"}},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 2, Column: 1, EndLine: 2, EndColumn: 19},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 3, Column: 1, EndLine: 3, EndColumn: 14},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 4, Column: 1, EndLine: 4, EndColumn: 18},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 5, Column: 1, EndLine: 5, EndColumn: 23},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 6, Column: 1, EndLine: 6, EndColumn: 18},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 7, Column: 1, EndLine: 7, EndColumn: 20},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 8, Column: 1, EndLine: 8, EndColumn: 22},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 9, Column: 1, EndLine: 9, EndColumn: 24},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 10, Column: 1, EndLine: 10, EndColumn: 20},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 11, Column: 1, EndLine: 11, EndColumn: 22},
				{MessageId: "not-supported-till", Message: "'modules' is not supported until Node.js ^12.17.0 || >=13.2.0. The configured version range is '12.0.0'.", Line: 12, Column: 1, EndLine: 12, EndColumn: 32},
			},
		},
	})
}

func TestESSyntaxConcurrentPlanSharing(t *testing.T) {
	code := `
class C {
	#x = 1;
	static { this.ready = true; }
	check(o: any) { return #x in o; }
}
const arr = [1, 2, 3];
arr.toSorted();
Object.hasOwn({}, "a");
new Error("boom", { cause: 1 });
/\p{Script=Kawi}/u;
/a/v;
`
	raw, sf, err := rule_tester.NewProgramHelper(syntaxRoot(t)).CreateTestProgram(code, "concurrent.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := lintprogram.NewFromCompiler(raw)
	fileName := sf.FileName().AsString()
	versions := []struct {
		version string
		want    int
	}{
		{"8.0.0", 10},
		{"12.0.0", 7},
		{">=16.0.0", 7},
		{">=20.0.0", 1},
		{">=22.0.0", 1},
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := range 15 {
		v := versions[i%len(versions)]
		wg.Add(1)
		go func(ver string, wantCount int) {
			defer wg.Done()
			opts := []any{map[string]any{"version": ver}}
			env := &rule.RuleEnvironment{
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			}
			for range 5 {
				count := 0
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: p,
					File:    fileName,
					Cwd:     p.CurrentDirectory(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:        ESSyntaxRule.Name,
							Environment: env,
							Severity:    rule.SeverityError,
							Options:     opts,
							Run:         func(ctx rule.RuleContext) rule.RuleListeners { return ESSyntaxRule.Run(ctx, opts) },
						}}
					},
					Consumer: rule.DiagnosticConsumer{
						Demand: rule.EditDemandNone,
						Report: func(rule.RuleDiagnostic) { count++ },
					},
				})
				if count != wantCount {
					errCh <- fmt.Errorf("version %q: got %d diagnostics, want %d", ver, count, wantCount)
					return
				}
			}
		}(v.version, v.want)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestESSyntaxEqualStartPositionOrdering(t *testing.T) {
	// Equal start positions must preserve upstream feature order (and syntax
	// before builtin checks), matching main's per-feature TrackGlobals passes.
	runSyntaxTests(t, nil, []rule_tester.InvalidTestCase{
		{
			Code:    "Atomics.waitAsync;",
			Options: []any{map[string]any{"version": "8.0.0"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'atomics-waitasync' is not supported until Node.js >=16.0.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18},
				{MessageId: "not-supported-till", Message: "'atomics' is not supported until Node.js >=8.10.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
			},
		},
		{
			Code:    "globalThis.BigInt(1);",
			Options: []any{map[string]any{"version": "8.0.0"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'bigint' is not supported until Node.js >=10.4.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 18},
				{MessageId: "not-supported-till", Message: "'global-this' is not supported until Node.js >=12.0.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
			},
		},
		{
			Code:    "globalThis.Atomics.waitAsync;",
			Options: []any{map[string]any{"version": "8.0.0"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'atomics-waitasync' is not supported until Node.js >=16.0.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 29},
				{MessageId: "not-supported-till", Message: "'atomics' is not supported until Node.js >=8.10.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 19},
				{MessageId: "not-supported-till", Message: "'global-this' is not supported until Node.js >=12.0.0. The configured version range is '8.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
			},
		},
		{
			Code:    "globalThis.Promise.any(xs);",
			Options: []any{map[string]any{"version": "11.0.0"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'global-this' is not supported until Node.js >=12.0.0. The configured version range is '11.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
				{MessageId: "not-supported-till", Message: "'promise-any' is not supported until Node.js >=15.0.0. The configured version range is '11.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 23},
			},
		},
		{
			Code:    `globalThis.RegExp("(?<=x)a", "u");`,
			Options: []any{map[string]any{"version": "7.0.0"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'global-this' is not supported until Node.js >=12.0.0. The configured version range is '7.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
				{MessageId: "not-supported-till", Message: "'regexp-lookbehind-assertions' is not supported until Node.js >=8.10.0. The configured version range is '7.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 34},
			},
		},
		{
			Code:    "String.raw`x`;",
			Options: []any{map[string]any{"version": "3.0.0"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "not-supported-till", Message: "'template-literals' is not supported until Node.js >=4.0.0. The configured version range is '3.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14},
				{MessageId: "not-supported-till", Message: "'string-raw' is not supported until Node.js >=4.0.0. The configured version range is '3.0.0'.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
			},
		},
	})
}

func TestESSyntaxTypedPrimitiveReceivers(t *testing.T) {
	rule_tester.RunRuleTester(syntaxRoot(t), "tsconfig.json", t, &ESSyntaxRule,
		[]rule_tester.ValidTestCase{
			// Primitive and intrinsic receivers never match Array/String/etc. prototypes, even in aggressive mode.
			{
				Code: `declare const n: number;
declare const nl: 42;
declare const b: boolean;
declare const bl: true;
declare const bi: bigint;
declare const bil: 1n;
declare const sym: symbol;
declare const uniqueSym: unique symbol;
declare const v: void;
declare const u: undefined;
declare const nil: null;
declare const nv: never;
declare const obj: object;
n.toSorted; nl.toSorted; b.toSorted; bl.toSorted; bi.toSorted; bil.toSorted;
sym.toSorted; uniqueSym.toSorted; v.toSorted; u.toSorted; nil.toSorted; nv.toSorted; obj.toSorted;
n.at; b.at; bi.at; sym.at; v.at; u.at; nil.at; nv.at; obj.at;`,
				FileName:        "primitives.ts",
				Options:         []any{map[string]any{"version": "10.0.0", "ignores": []any{"bigint"}}},
				Settings:        map[string]any{"es-x": map[string]any{"aggressive": true}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Global interface augmentation with a call signature takes precedence over StringLike flags, matching es-x.
			{
				Code: `export {};
declare global { interface String { (): void } }
declare const s: string;
s.isWellFormed();`,
				FileName:        "callable_string.ts",
				Options:         []any{map[string]any{"version": "18.0.0"}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
		},
		[]rule_tester.InvalidTestCase{
			// Unions mixing primitives with String/Array still report matching arms; Symbol.prototype.description still reports via Symbol interface.
			{
				Code: `declare const s: symbol;
s.description;
s["description"];
declare const maybeStr: number | boolean | null | undefined | string;
maybeStr.isWellFormed();
declare const maybeArr: number | bigint | number[];
maybeArr.toSorted();`,
				FileName:        "primitives_invalid.ts",
				Options:         []any{map[string]any{"version": "10.0.0", "ignores": []any{"bigint"}}},
				Settings:        map[string]any{"es-x": map[string]any{"aggressive": false}},
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "not-supported-till", Message: "'symbol-prototype-description' is not supported until Node.js >=11.0.0. The configured version range is '10.0.0'.", Line: 2, Column: 1, EndLine: 2, EndColumn: 14},
					{MessageId: "not-supported-till", Message: "'symbol-prototype-description' is not supported until Node.js >=11.0.0. The configured version range is '10.0.0'.", Line: 3, Column: 1, EndLine: 3, EndColumn: 17},
					{MessageId: "not-supported-till", Message: "'string-prototype-iswellformed-towellformed' is not supported until Node.js >=20.0.0. The configured version range is '10.0.0'.", Line: 5, Column: 1, EndLine: 5, EndColumn: 22},
					{MessageId: "not-supported-till", Message: "'array-prototype-tosorted' is not supported until Node.js >=20.0.0. The configured version range is '10.0.0'.", Line: 7, Column: 1, EndLine: 7, EndColumn: 18},
				},
			},
		},
	)
}
