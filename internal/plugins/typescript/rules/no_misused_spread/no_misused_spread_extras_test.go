package no_misused_spread

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoMisusedSpreadSuggestionTokenBoundariesAndComments(t *testing.T) {
	const prefix = "const map = new Map<string, number>();\n"
	cases := []struct {
		code, output string
		tsx          bool
	}{
		// Whole-object replacement must keep the preceding keyword separate.
		{code: "function f(){return{ ...map };}", output: "function f(){return Object.fromEntries(map);}"},
		{code: "function f(){throw{ ...map };}", output: "function f(){throw Object.fromEntries(map);}"},
		{code: "function* f(){yield{ ...map };}", output: "function* f(){yield Object.fromEntries(map);}"},
		{code: "switch (1) { case{ ...map }: break; }", output: "switch (1) { case Object.fromEntries(map): break; }"},
		{code: "export default{ ...map };", output: "export default Object.fromEntries(map);"},
		{code: `function f(){return{
...map
};}`, output: "function f(){return Object.fromEntries(map);}"},
		// Preserve comments and line endings, including directives and ASI boundaries.
		{code: "const o={ /*leading*/...map };", output: "const o=( /*leading*/Object.fromEntries(map) );"},
		{code: "const o={ .../*argument*/map };", output: "const o=( Object.fromEntries(/*argument*/map) );"},
		{code: "const o={ ...( /*parentheses*/map) };", output: "const o=( Object.fromEntries(( /*parentheses*/map)) );"},
		{code: "const o={ ...map/*trailing*/ };", output: "const o=( Object.fromEntries(map)/*trailing*/ );"},
		{code: "const o={ ...map,/*trailing comma*/ };", output: "const o=( Object.fromEntries(map)/*trailing comma*/ );"},
		{code: `const o={
// leading
...map
};`, output: `const o=(
// leading
Object.fromEntries(map)
);`},
		{code: `const o={
...// argument
map
};`, output: `const o=(
Object.fromEntries(// argument
map)
);`},
		{code: `const o={ ...map // trailing
};`, output: `const o=( Object.fromEntries(map) // trailing
);`},
		{code: `function f(){return{ // keep return on this line
...map };}`, output: `function f(){return( // keep return on this line
Object.fromEntries(map) );}`},
		{code: `function f(){throw{ // keep throw on this line
...map };}`, output: `function f(){throw( // keep throw on this line
Object.fromEntries(map) );}`},
		{code: `function* f(){yield{ // keep yield on this line
...map };}`, output: `function* f(){yield( // keep yield on this line
Object.fromEntries(map) );}`},
		{code: "const o={...map/*before comma*/,};", output: "const o=(Object.fromEntries(map)/*before comma*/);"},
		{code: `const o={...map, // after comma
};`, output: `const o=(Object.fromEntries(map) // after comma
);`},
		{code: `const o={ /* eslint-disable no-debugger */ ...map };
debugger;`, output: `const o=( /* eslint-disable no-debugger */ Object.fromEntries(map) );
debugger;`},
		{code: "const o={\r\n// keep CRLF\r\n...map\r\n};", output: "const o=(\r\n// keep CRLF\r\nObject.fromEntries(map)\r\n);"},
		{code: "const emoji=\"😀\";const o={/*keep*/...map};", output: "const emoji=\"😀\";const o=(/*keep*/Object.fromEntries(map));"},
		// Controls: untouched trivia and comments already inside the expression.
		{code: "const o={a:1,.../*keep*/map};", output: "const o={a:1,.../*keep*/Object.fromEntries(map)};"},
		{code: "const c=<C {...(/*keep*/map)}/>;", output: "const c=<C {...(/*keep*/Object.fromEntries(map))}/>;", tsx: true},
		{code: "const o={...new Map(/*keep*/)};", output: "const o=Object.fromEntries(new Map(/*keep*/));"},
		{code: "const o={...(true /*condition*/ ? map : map)};", output: "const o=Object.fromEntries((true /*condition*/ ? map : map));"},
		{code: "const o={...new Map([[\"/*not a comment*/\",1]])};", output: "const o=Object.fromEntries(new Map([[\"/*not a comment*/\",1]]));"},
		{code: "const o={...new Map([[/\\/\\*/.source,1]])};", output: "const o=Object.fromEntries(new Map([[/\\/\\*/.source,1]]));"},
	}
	invalid := make([]rule_tester.InvalidTestCase, 0, len(cases))
	for _, test := range cases {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code: prefix + test.code, Tsx: test.tsx,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId:   "noMapSpreadInObject",
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replaceMapSpreadInObject", Output: prefix + test.output}},
			}},
		})
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedSpreadRule, nil, invalid)
}

func TestNoMisusedSpreadPatternContexts(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// for-of / for-in destructuring targets are assignment patterns, not spreads.
		{Code: `declare let rest: string; for ([...rest] of [['a']]) {}`},
		{Code: `declare let rest: Map<string, number>; for ({ ...rest } of [{ a: 1 }]) {}`},
		{Code: `declare let rest: number[]; for ({ ...rest } in { a: 1 }) {}`},
		{Code: `declare let rest: string; for (([...rest]) of [['a']]) {}`},
		{Code: `declare let rest: Map<string, number>; for (({ ...rest }) of [{ a: 1 }]) {}`},
		{Code: `declare let rest: string; async function f(xs: AsyncIterable<string[]>) { for await ([...rest] of xs) {} }`},
		{Code: `for (const { ...rest } of [{ a: 1 }]) { void rest; }`},
		// Default-value targets inside destructuring patterns stay in pattern context.
		{Code: `declare let rest: string; [[...rest] = []] = [['a']];`},
		{Code: `declare let rest: Map<string, number>; ({ a: { ...rest } = {} } = { a: {} });`},
		// Parenthesized and TS assertion / non-null wrappers keep pattern context.
		{Code: `declare let rest: string; (([...rest]) = ['a']);`},
		{Code: `declare let rest: Map<string, number>; ({ ...rest }! = {});`},
		{Code: `declare let rest: Map<string, number>; [({ ...rest } as Record<string, number>)] = [{}];`},
	}
	invalid := []rule_tester.InvalidTestCase{
		// Default value RHS expressions remain ordinary expressions and must still report.
		{
			Code: `declare let rest: string; const str = 'hi'; [[...rest] = [...str]] = [[]];`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 59, EndColumn: 65},
			},
		},
		{
			Code: `declare let rest: Map<string, number>; const map = new Map<string, number>(); ({ a: { ...rest } = { ...map } } = { a: {} });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noMapSpreadInObject",
					Line:      1,
					Column:    101,
					EndColumn: 107,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "replaceMapSpreadInObject",
							Output:    `declare let rest: Map<string, number>; const map = new Map<string, number>(); ({ a: { ...rest } = (Object.fromEntries(map)) } = { a: {} });`,
						},
					},
				},
			},
		},
		{
			Code: `declare let a: string[]; const str = 'hi'; ({ a = [...str] } = { a: [] });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 52, EndColumn: 58},
			},
		},
		{
			Code: `declare let a: Record<string, number>; const map = new Map<string, number>(); for ({ a = { ...map } } of [{}]) {}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noMapSpreadInObject",
					Line:      1,
					Column:    92,
					EndColumn: 98,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "replaceMapSpreadInObject",
							Output:    `declare let a: Record<string, number>; const map = new Map<string, number>(); for ({ a = Object.fromEntries(map) } of [{}]) {}`,
						},
					},
				},
			},
		},
		{
			Code: `const str = 'hi'; for (const ch of [...str]) { void ch; }`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 37, EndColumn: 43},
			},
		},
		// Pattern contexts combined with expression contexts: computed key and for-of iterable still report.
		{
			Code: `declare let a: unknown; const str = 'hi'; ({ [[...str][0]]: a } = { h: 1 });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 48, EndColumn: 54},
			},
		},
		{
			Code: `declare let rest: string; const str = 'hi'; for ([...rest] of [...str]) {}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 1, Column: 64, EndColumn: 70},
			},
		},
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedSpreadRule, valid, invalid)
}

func TestNoMisusedSpreadPrecedenceAndContexts(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Upstream does not check NewExpression spread arguments.
		{Code: `class Box { constructor(...args: string[]) {} } declare const s: string; new Box(...s);`},
		// Nullable / primitive / plain object unions stay valid.
		{Code: `declare const maybe: { a: number } | undefined | null; const o = { ...maybe };`},
		{Code: `declare const branded: string & { __brand: 1 }; const o = { ...branded };`},
		// Plain custom iterable combined with string: string suppresses noIterableSpreadInObject.
		{Code: `type CustomIter = { [Symbol.iterator](): Iterator<number> };
declare const a: CustomIter | string;
declare const b: string | CustomIter;
const o1 = { ...a };
const o2 = { ...b };`},
		// Additional pattern wrappers (satisfies, type assertion).
		{Code: `declare let rest: string; [([...rest] satisfies string[])] = [['a']];`},
		{Code: `declare let rest: string; [(<string[]>[...rest])] = [['a']];`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Exact diagnostic precedence across union leaf orders:
		// Promise > Function > Map > Array > (Iterable && !String) > ClassInstance > ClassDeclaration.
		{
			Code: `declare const a: Map<string, number> | (() => void);
declare const b: (() => void) | Map<string, number>;
const o1 = { ...a };
const o2 = { ...b };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noFunctionSpreadInObject", Line: 3, Column: 14, EndColumn: 18},
				{MessageId: "noFunctionSpreadInObject", Line: 4, Column: 14, EndColumn: 18},
			},
		},
		{
			Code: `declare const a: Map<string, number> | Promise<number>;
declare const b: Promise<number> | Map<string, number>;
const o1 = { ...a };
const o2 = { ...b };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noPromiseSpreadInObject", Line: 3, Column: 14, EndColumn: 18,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `declare const a: Map<string, number> | Promise<number>;
declare const b: Promise<number> | Map<string, number>;
const o1 = { ...await a };
const o2 = { ...b };`,
					}},
				},
				{
					MessageId: "noPromiseSpreadInObject", Line: 4, Column: 14, EndColumn: 18,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `declare const a: Map<string, number> | Promise<number>;
declare const b: Promise<number> | Map<string, number>;
const o1 = { ...a };
const o2 = { ...await b };`,
					}},
				},
			},
		},
		{
			Code: `declare const a: (() => void) | Promise<number>;
declare const b: Promise<number> | (() => void);
const o1 = { ...a };
const o2 = { ...b };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noPromiseSpreadInObject", Line: 3, Column: 14, EndColumn: 18,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `declare const a: (() => void) | Promise<number>;
declare const b: Promise<number> | (() => void);
const o1 = { ...await a };
const o2 = { ...b };`,
					}},
				},
				{
					MessageId: "noPromiseSpreadInObject", Line: 4, Column: 14, EndColumn: 18,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `declare const a: (() => void) | Promise<number>;
declare const b: Promise<number> | (() => void);
const o1 = { ...a };
const o2 = { ...await b };`,
					}},
				},
			},
		},
		{
			Code: `declare const a: Set<number> | number[];
declare const b: number[] | Set<number>;
const o1 = { ...a };
const o2 = { ...b };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noArraySpreadInObject", Line: 3, Column: 14, EndColumn: 18},
				{MessageId: "noArraySpreadInObject", Line: 4, Column: 14, EndColumn: 18},
			},
		},
		// Set | string in both orders: string cancels Iterable, falling through to ClassInstance.
		{
			Code: `declare const a: Set<number> | string;
declare const b: string | Set<number>;
const o1 = { ...a };
const o2 = { ...b };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noClassInstanceSpreadInObject", Line: 3, Column: 14, EndColumn: 18},
				{MessageId: "noClassInstanceSpreadInObject", Line: 4, Column: 14, EndColumn: 18},
			},
		},
		// Set | typeof MyClass: Iterable beats ClassDeclaration unless string is also in the union.
		{
			Code: `class MyClass { static x = 1; }
declare const a: Set<number> | typeof MyClass;
declare const b: typeof MyClass | Set<number>;
declare const c: Set<number> | typeof MyClass | string;
declare const d: string | typeof MyClass | Set<number>;
const o1 = { ...a };
const o2 = { ...b };
const o3 = { ...c };
const o4 = { ...d };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noIterableSpreadInObject", Line: 6, Column: 14, EndColumn: 18},
				{MessageId: "noIterableSpreadInObject", Line: 7, Column: 14, EndColumn: 18},
				{MessageId: "noClassInstanceSpreadInObject", Line: 8, Column: 14, EndColumn: 18},
				{MessageId: "noClassInstanceSpreadInObject", Line: 9, Column: 14, EndColumn: 18},
			},
		},
		// Class constructors extending Promise vs Map preserve IsPromiseLike vs IsBuiltinSymbolLike parity.
		{
			Code: `class SubPromise extends Promise<number> {}
class SubMap extends Map<string, number> {}
const o1 = { ...SubPromise };
const o2 = { ...new SubPromise(() => {}) };
const o3 = { ...SubMap };
const o4 = { ...new SubMap() };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noClassDeclarationSpreadInObject", Line: 3, Column: 14, EndColumn: 27},
				{
					MessageId: "noPromiseSpreadInObject", Line: 4, Column: 14, EndColumn: 41,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `class SubPromise extends Promise<number> {}
class SubMap extends Map<string, number> {}
const o1 = { ...SubPromise };
const o2 = { ...await new SubPromise(() => {}) };
const o3 = { ...SubMap };
const o4 = { ...new SubMap() };`,
					}},
				},
				{
					MessageId: "noMapSpreadInObject", Line: 5, Column: 14, EndColumn: 23,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceMapSpreadInObject",
						Output: `class SubPromise extends Promise<number> {}
class SubMap extends Map<string, number> {}
const o1 = { ...SubPromise };
const o2 = { ...new SubPromise(() => {}) };
const o3 = Object.fromEntries(SubMap);
const o4 = { ...new SubMap() };`,
					}},
				},
				{
					MessageId: "noMapSpreadInObject", Line: 6, Column: 14, EndColumn: 29,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceMapSpreadInObject",
						Output: `class SubPromise extends Promise<number> {}
class SubMap extends Map<string, number> {}
const o1 = { ...SubPromise };
const o2 = { ...new SubPromise(() => {}) };
const o3 = { ...SubMap };
const o4 = Object.fromEntries(new SubMap());`,
					}},
				},
			},
		},
		// Diamond/multi-base interface extending both Map and Promise reports Promise,
		// including when combined with function or Map leaves in a union (single-bit wanted paths).
		{
			Code: `interface SharedBase extends Map<string, number>, Promise<number> {}
interface BranchA extends SharedBase {}
interface BranchB extends SharedBase {}
interface Diamond extends BranchA, BranchB {}
declare const diamond: Diamond;
declare const fnOrDiamond: (() => void) | Diamond;
declare const mapOrDiamond: Map<string, number> | Diamond;
const o1 = { ...diamond };
const o2 = { ...fnOrDiamond };
const o3 = { ...mapOrDiamond };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noPromiseSpreadInObject", Line: 8, Column: 14, EndColumn: 24,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `interface SharedBase extends Map<string, number>, Promise<number> {}
interface BranchA extends SharedBase {}
interface BranchB extends SharedBase {}
interface Diamond extends BranchA, BranchB {}
declare const diamond: Diamond;
declare const fnOrDiamond: (() => void) | Diamond;
declare const mapOrDiamond: Map<string, number> | Diamond;
const o1 = { ...await diamond };
const o2 = { ...fnOrDiamond };
const o3 = { ...mapOrDiamond };`,
					}},
				},
				{
					MessageId: "noPromiseSpreadInObject", Line: 9, Column: 14, EndColumn: 28,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `interface SharedBase extends Map<string, number>, Promise<number> {}
interface BranchA extends SharedBase {}
interface BranchB extends SharedBase {}
interface Diamond extends BranchA, BranchB {}
declare const diamond: Diamond;
declare const fnOrDiamond: (() => void) | Diamond;
declare const mapOrDiamond: Map<string, number> | Diamond;
const o1 = { ...diamond };
const o2 = { ...await fnOrDiamond };
const o3 = { ...mapOrDiamond };`,
					}},
				},
				{
					MessageId: "noPromiseSpreadInObject", Line: 10, Column: 14, EndColumn: 29,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `interface SharedBase extends Map<string, number>, Promise<number> {}
interface BranchA extends SharedBase {}
interface BranchB extends SharedBase {}
interface Diamond extends BranchA, BranchB {}
declare const diamond: Diamond;
declare const fnOrDiamond: (() => void) | Diamond;
declare const mapOrDiamond: Map<string, number> | Diamond;
const o1 = { ...diamond };
const o2 = { ...fnOrDiamond };
const o3 = { ...await mapOrDiamond };`,
					}},
				},
			},
		},
		// Type parameter constrained to Promise inside a union.
		{
			Code: `function f<T extends Promise<number>>(x: T | { a: number }) {
  return { ...x };
}`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "noPromiseSpreadInObject", Line: 2, Column: 12, EndColumn: 16,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "addAwait",
					Output: `function f<T extends Promise<number>>(x: T | { a: number }) {
  return { ...await x };
}`,
				}},
			}},
		},
		// Nested spreads in arrays, calls, and objects report in source order.
		{
			Code: `declare function fn(...args: any[]): any;
declare const s: string;
declare const arr: number[];
declare const map: Map<string, number>;
const a = [...s, [...s], ...s];
fn(...s, fn(...s), ...s);
const o = { ...arr, nested: { ...map }, ...arr };`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noStringSpread", Line: 5, Column: 12, EndColumn: 16},
				{MessageId: "noStringSpread", Line: 5, Column: 19, EndColumn: 23},
				{MessageId: "noStringSpread", Line: 5, Column: 26, EndColumn: 30},
				{MessageId: "noStringSpread", Line: 6, Column: 4, EndColumn: 8},
				{MessageId: "noStringSpread", Line: 6, Column: 13, EndColumn: 17},
				{MessageId: "noStringSpread", Line: 6, Column: 20, EndColumn: 24},
				{MessageId: "noArraySpreadInObject", Line: 7, Column: 13, EndColumn: 19},
				{
					MessageId: "noMapSpreadInObject", Line: 7, Column: 31, EndColumn: 37,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "replaceMapSpreadInObject",
						Output: `declare function fn(...args: any[]): any;
declare const s: string;
declare const arr: number[];
declare const map: Map<string, number>;
const a = [...s, [...s], ...s];
fn(...s, fn(...s), ...s);
const o = { ...arr, nested: Object.fromEntries(map), ...arr };`,
					}},
				},
				{MessageId: "noArraySpreadInObject", Line: 7, Column: 41, EndColumn: 47},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedSpreadRule, valid, invalid)
}

func TestNoMisusedSpreadDeferredSuggestionsDemand(t *testing.T) {
	const code = `declare const p: Promise<number>;
declare const m: Map<string, number>;
declare const maybeMap: Map<string, number> | { a: number };
const o1 = { ...p };
const o2 = { ...m };
const o3 = { ...maybeMap };`

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "deferred_spread.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))

	runWithDemand := func(demand rule.EditDemand) []rule.RuleDiagnostic {
		var diags []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(program),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoMisusedSpreadRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoMisusedSpreadRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
			},
		})
		return diags
	}

	none := runWithDemand(rule.EditDemandNone)
	if len(none) != 3 {
		t.Fatalf("EditDemandNone diagnostics = %d, want 3", len(none))
	}
	for i, d := range none {
		if d.Suggestions != nil {
			t.Fatalf("EditDemandNone diagnostic %d unexpectedly materialized suggestions", i)
		}
	}

	withSuggestions := runWithDemand(rule.EditDemandSuggestion)
	if len(withSuggestions) != 3 {
		t.Fatalf("EditDemandSuggestion diagnostics = %d, want 3", len(withSuggestions))
	}
	if withSuggestions[0].Suggestions == nil || len(*withSuggestions[0].Suggestions) != 1 || (*withSuggestions[0].Suggestions)[0].Message.Id != "addAwait" {
		t.Fatalf("promise suggestion = %#v, want addAwait", withSuggestions[0].Suggestions)
	}
	if withSuggestions[1].Suggestions == nil || len(*withSuggestions[1].Suggestions) != 1 || (*withSuggestions[1].Suggestions)[0].Message.Id != "replaceMapSpreadInObject" {
		t.Fatalf("map suggestion = %#v, want replaceMapSpreadInObject", withSuggestions[1].Suggestions)
	}
	if withSuggestions[2].Suggestions != nil {
		t.Fatalf("mixed map|object union should have no suggestions, got %#v", withSuggestions[2].Suggestions)
	}
}

func TestNoMisusedSpreadIntersectionDiamondAndWideCall(t *testing.T) {
	buildIntersectionDiamond := func(baseDecl string) string {
		var sb strings.Builder
		sb.WriteString(baseDecl)
		sb.WriteString("\ntype T0 = BaseA & BaseB;\n")
		for i := 1; i <= 20; i++ {
			fmt.Fprintf(&sb, "interface A%d extends T%d {}\n", i, i-1)
			fmt.Fprintf(&sb, "interface B%d extends T%d {}\n", i, i-1)
			fmt.Fprintf(&sb, "type T%d = A%d & B%d;\n", i, i, i)
		}
		sb.WriteString("declare const x: T20;\nconst copy = { ...x };\n")
		return sb.String()
	}

	safeDiamond := buildIntersectionDiamond("interface BaseA { a: number; }\ninterface BaseB { b: number; }")
	promiseDiamond := buildIntersectionDiamond("interface BaseA extends Promise<number> {}\ninterface BaseB { b: number; }")

	// Wide call with 1,024 spread arguments and 128 nested array spreads must remain linear.
	var wideCall strings.Builder
	wideCall.WriteString("declare function consume(...args: number[]): void;\ndeclare const xs: number[];\nconsume(")
	for i := range 1024 {
		if i > 0 {
			wideCall.WriteString(", ")
		}
		wideCall.WriteString("...xs")
	}
	wideCall.WriteString(");\nconst nested = ")
	for range 128 {
		wideCall.WriteString("[...xs, ")
	}
	wideCall.WriteString("0")
	for range 128 {
		wideCall.WriteString("]")
	}
	wideCall.WriteString(";\n")

	buildSingleChain := func(baseDecl string) string {
		var sb strings.Builder
		sb.WriteString(baseDecl)
		for i := 1; i <= 20; i++ {
			fmt.Fprintf(&sb, "\ninterface C%d extends C%d {}", i, i-1)
		}
		sb.WriteString("\ndeclare const x: C20;\nconst copy = { ...x };\n")
		return sb.String()
	}

	safeChain := buildSingleChain("interface C0 { a: number; }")
	promiseChain := buildSingleChain("interface C0 extends Promise<number> {}")

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoMisusedSpreadRule,
		[]rule_tester.ValidTestCase{
			{Code: safeDiamond},
			{Code: safeChain},
			{Code: wideCall.String()},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: promiseDiamond,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noPromiseSpreadInObject",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output:    strings.Replace(promiseDiamond, "{ ...x }", "{ ...await x }", 1),
					}},
				}},
			},
			{
				Code: promiseChain,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noPromiseSpreadInObject",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output:    strings.Replace(promiseChain, "{ ...x }", "{ ...await x }", 1),
					}},
				}},
			},
			// Cyclic generic base hierarchy that also extends Promise<void> must terminate and still report.
			{
				Code: `type Id<T> = T;
interface A<T extends B> extends Id<T> {}
interface B extends A<B>, Promise<void> {}
declare const x: B;
const o = { ...x };`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noPromiseSpreadInObject",
					Line:      5, Column: 13, EndColumn: 17,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `type Id<T> = T;
interface A<T extends B> extends Id<T> {}
interface B extends A<B>, Promise<void> {}
declare const x: B;
const o = { ...await x };`,
					}},
				}},
			},
			{
				Code: `type Id<T> = T;
interface A<T extends B> extends Id<T>, Promise<void> {}
interface B extends A<B> {}
declare const x: B;
const o = { ...x };`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noPromiseSpreadInObject",
					Line:      5, Column: 13, EndColumn: 17,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output: `type Id<T> = T;
interface A<T extends B> extends Id<T>, Promise<void> {}
interface B extends A<B> {}
declare const x: B;
const o = { ...await x };`,
					}},
				}},
			},
		},
	)
}

func TestClassifyBuiltinPromiseOrMapSingleBranchCycle(t *testing.T) {
	// Test classifyBuiltinPromiseOrMap directly on a single-branch generic base
	// cycle (`B -> A<B> -> T -> B`) without Promise; tsgo's own member layout
	// resolver overflows if GetCallSignatures is invoked on this malformed
	// cycle, so verify our base-type classifier terminates cleanly in isolation.
	const code = `type Id<T> = T;
interface A<T extends B> extends Id<T> {}
interface B extends A<B> {}
declare const x: B;
void x;`

	p, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "cycle.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	tc, release := p.GetTypeCheckerForFile(context.Background(), sf)
	defer release()
	prog := lintprogram.NewFromCompiler(p)

	var xNode *ast.Node
	var findX func(*ast.Node) bool
	findX = func(node *ast.Node) bool {
		if node.Kind == ast.KindVoidExpression {
			xNode = node.Expression()
			return true
		}
		return node.ForEachChild(findX)
	}
	sf.AsNode().ForEachChild(findX)
	if xNode == nil {
		t.Fatal("failed to locate x expression")
	}

	got := classifyBuiltinPromiseOrMap(prog, tc, tc.GetTypeAtLocation(xNode), builtinSpreadPromise|builtinSpreadMap)
	if got != 0 {
		t.Fatalf("classifyBuiltinPromiseOrMap = %d, want 0", got)
	}
}

func TestNoMisusedSpreadCyclicTypeParameterConstraints(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoMisusedSpreadRule,
		[]rule_tester.ValidTestCase{
			{Code: `function f<T extends U, U extends T>(x: T) { return { ...x }; }`},
			{Code: `function f<T extends T>(x: T) { return { ...x }; }`},
			{Code: `type Box<T> = T; function f<T extends Box<T>>(x: T) { return { ...x }; }`},
			{Code: `function f<T extends U, U extends T>(x: T | { a: number }) { return { ...x }; }`},
			{Code: `function f<T extends U | { a: number }, U extends T | { b: string }>(x: T) { return { ...x }; }`},
			{Code: `function f<T extends U & Promise<number>, U extends T>(x: T) { return { ...x }; }`},
			{Code: `function f<T extends U | Promise<number>, U extends T>(x: T) { return { ...x }; }`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `function f<T extends U, U extends T>(x: T & Promise<number>) { return { ...x }; }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noPromiseSpreadInObject",
					Line:      1,
					Column:    73,
					EndColumn: 77,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output:    `function f<T extends U, U extends T>(x: T & Promise<number>) { return { ...await x }; }`,
					}},
				}},
			},
			{
				Code: `function f<T extends U, U extends T>(x: T | Map<string, number>) { return { ...x }; }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noMapSpreadInObject",
					Line:      1,
					Column:    77,
					EndColumn: 81,
				}},
			},
			{
				Code: `function f<T extends U, U extends Promise<number>>(x: T) { return { ...x }; }`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noPromiseSpreadInObject",
					Line:      1,
					Column:    69,
					EndColumn: 73,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "addAwait",
						Output:    `function f<T extends U, U extends Promise<number>>(x: T) { return { ...await x }; }`,
					}},
				}},
			},
		},
	)
}

func TestNoMisusedSpreadAllowSkipsBeforeClassify(t *testing.T) {
	// Matching upstream / main: `allow` must short-circuit BEFORE classifying
	// the spread type so an explicitly allowed cyclic `.d.ts` declaration
	// (checked under `skipLibCheck: true`) never triggers member-layout
	// resolution inside the rule.
	root := fixtures.GetRootDir()
	typesPath := tspath.ResolvePath(root.Dir, "types.d.ts")
	appPath := tspath.ResolvePath(root.Dir, "app.ts")
	tsconfigPath := tspath.ResolvePath(root.Dir, "tsconfig.allow-cyclic.json")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		typesPath: `type Id<T> = T;
interface A<T extends B> extends Id<T> {}
interface B extends A<B> {}
`,
		appPath: `/// <reference path="./types.d.ts" />
declare const x: B;
const copy = { ...x };
void copy;
`,
		tsconfigPath: `{
  "compilerOptions": {
    "target": "esnext",
    "module": "commonjs",
    "strict": true,
    "skipLibCheck": true,
    "types": []
  },
  "files": ["app.ts"]
}`,
	})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.allow-cyclic.json", host)
	if err != nil {
		t.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(appPath))
	if sourceFile == nil {
		t.Fatal("missing app.ts source file")
	}

	var diags []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(program),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoMisusedSpreadRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoMisusedSpreadRule.Run(ctx, []any{map[string]any{"allow": []any{"B"}}})
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) { diags = append(diags, d) },
		},
	})
	if len(diags) != 0 {
		t.Fatalf("got %d diagnostics (%#v), want 0", len(diags), diags)
	}
}
