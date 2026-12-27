// TestNoUnnecessaryTypeAssertionContextual covers contextual-assignability
// edge cases and false-positive guards beyond the original upstream migration.
package no_unnecessary_type_assertion

import (
	"context"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnnecessaryTypeAssertionReportingDemand(t *testing.T) {
	const code = "declare const value: number;\r\n" +
		"declare function list<T = unknown>(): Map<string, T>;\r\n" +
		"/* leading */\u00a0value /* keep */ as /* type */ number;\r\n" +
		"(<number>value);\r\nvalue!;\r\n" +
		"list() as Map<string, number>;\r\n" +
		"// eslint-disable-next-line @typescript-eslint/no-unnecessary-type-assertion\r\nvalue as number;"
	p, sourceFile, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "file.ts", "tsconfig.json")
	if err != nil || sourceFile == nil {
		t.Fatalf("create program: %v", err)
	}
	typeChecker, release := p.GetTypeCheckerForFile(context.Background(), sourceFile)
	defer release()
	program := lintprogram.NewFromCompiler(p)
	for _, test := range []struct {
		name   string
		demand rule.EditDemand
	}{
		{"diagnostics", rule.EditDemandNone},
		{"autofix", rule.EditDemandAutofix},
		{"suggestions", rule.EditDemandSuggestion},
		{"all", rule.EditDemandAll},
	} {
		t.Run(test.name, func(t *testing.T) {
			var diagnostics []rule.RuleDiagnostic
			ctx := lintprogram.BindContext(rule.RuleContext{
				SourceFile:     sourceFile,
				TypeChecker:    typeChecker,
				DisableManager: ruleruntime.NewDisableManager(sourceFile, ruleruntime.NewCommentStore(sourceFile)),
			}, program).WithDiagnosticConsumer(NoUnnecessaryTypeAssertionRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
				Demand: test.demand,
				Report: func(diagnostic rule.RuleDiagnostic) { diagnostics = append(diagnostics, diagnostic) },
			})
			listeners := NoUnnecessaryTypeAssertionRule.Run(ctx, nil)
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if listener := listeners[node.Kind]; listener != nil {
					listener(node)
				}
				node.ForEachChild(visit)
				return false
			}
			for range 2 {
				diagnostics = nil
				visit(sourceFile.AsNode())
				if len(diagnostics) != 4 {
					t.Fatalf("got %d diagnostics, want 4", len(diagnostics))
				}
				for index, want := range []struct {
					diagnostic, fix, messageId string
					hasFix                     bool
				}{
					{"value /* keep */ as /* type */ number", " as /* type */ number", "unnecessaryAssertion", true},
					{"<number>value", "<number>", "unnecessaryAssertion", true},
					{"value!", "!", "unnecessaryAssertion", true},
					{"list() as Map<string, number>", "", "contextuallyInferredTypeArguments", false},
				} {
					diagnostic := diagnostics[index]
					if got := code[diagnostic.Range.Pos():diagnostic.Range.End()]; got != want.diagnostic || diagnostic.Message.Id != want.messageId {
						t.Fatalf("diagnostic %d: range %q, message %q", index, got, diagnostic.Message.Id)
					}
					if diagnostic.Suggestions != nil {
						t.Fatalf("diagnostic %d unexpectedly has suggestions", index)
					}
					if !want.hasFix || test.demand&rule.EditDemandAutofix == 0 {
						if diagnostic.FixesPtr != nil {
							t.Fatalf("diagnostic %d unexpectedly has fixes", index)
						}
						continue
					}
					if diagnostic.FixesPtr == nil || len(*diagnostic.FixesPtr) != 1 {
						t.Fatalf("diagnostic %d should have one fix", index)
					}
					fix := (*diagnostic.FixesPtr)[0]
					if got := code[fix.Range.Pos():fix.Range.End()]; got != want.fix || fix.Text != "" {
						t.Fatalf("diagnostic %d: fix replaces %q with %q", index, got, fix.Text)
					}
				}
			}
		})
	}
}

func TestNoUnnecessaryTypeAssertionMethodBoundaries(t *testing.T) {
	const declarations = `
declare const value: string | Error;
declare const receiver: any;
declare function wrap<T>(value: T): T;
`
	var valid []rule_tester.ValidTestCase
	for _, code := range []string{
		`wrap({ [receiver(value as Error)]() {} });`,
		`wrap({ get [receiver(value as Error)]() { return 0; } });`,
		`wrap({ set [receiver(value as Error)](param: string) {} });`,
		`wrap(class { [receiver(value as Error)]() {} });`,
		`wrap(class { @receiver(value as Error) method() {} });`,
		`wrap(class { field = receiver(value as Error); });`,
		`wrap(class { static { receiver(value as Error); } });`,
		`wrap({ method() { wrap(value as Error); } });`,
		`wrap(() => receiver(value as Error));`,
		`wrap({ method() { const narrowed: Error = value as Error; } });`,
	} {
		valid = append(valid, rule_tester.ValidTestCase{Code: declarations + code})
	}
	valid = append(valid, rule_tester.ValidTestCase{
		Code:    declarations + `wrap({ method() { receiver(value as Error); } });`,
		Options: []any{map[string]any{"typesToIgnore": []any{"Error"}}},
	})

	var invalid []rule_tester.InvalidTestCase
	for _, code := range []string{
		`wrap({ method() { receiver(value as Error); } });`,
		`wrap({ async method() { receiver(value as Error); } });`,
		`wrap({ *method() { yield receiver(value as Error); } });`,
		`wrap({ get error() { return receiver(value as Error); } });`,
		`wrap({ get error(): unknown { return value as Error; } });`,
		`wrap({ set error(param: string) { receiver(value as Error); } });`,
		`wrap(class { method() { receiver(value as Error); } });`,
		`wrap(class { static method() { receiver(value as Error); } });`,
		`wrap(class { get error() { return receiver(value as Error); } });`,
		`wrap(class { set error(param: string) { receiver(value as Error); } });`,
		`wrap(class { constructor() { receiver(value as Error); } });`,
		`wrap({ method(param: unknown = value as Error) {} });`,
		`wrap(class { constructor(param: unknown = value as Error) {} });`,
		`wrap({ method({ [receiver(value as Error)]: param }: any) {} });`,
		`wrap({ method() { receiver((value as Error)); } });`,
		`wrap(() => ({ method() { receiver(value as Error); } }));`,
		`wrap({ method() { wrap({ method() { receiver(value as Error); } }); } });`,
		`wrap({ method: function() { receiver(value as Error); } });`,
		`wrap({ method: () => { receiver(value as Error); } });`,
		`declare function run<T>(input: T, options: { onError(param: { error: string | Error }): void }): void;
run({}, { onError(param) { receiver(param.error as Error); } });`,
	} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:   declarations + code,
			Output: []string{declarations + strings.ReplaceAll(code, " as Error", "")},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
		})
	}
	invalid = append(invalid, rule_tester.InvalidTestCase{
		Code:   declarations + `wrap({ method() { receiver(<Error>value); } });`,
		Output: []string{declarations + `wrap({ method() { receiver(value); } });`},
		Errors: []rule_tester.InvalidTestCaseError{{
			MessageId: "contextuallyUnnecessary",
			Line:      5, Column: 28, EndLine: 5, EndColumn: 40,
		}},
	})
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeAssertionRule, valid, invalid)
}

func TestNoUnnecessaryTypeAssertionContextual(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: `const x = ((1 as 1));`},
			{Code: `class C { readonly x = (1 as 1); }`},
			{Code: `
enum Mode { Auto = 1, Manual = 2 }
declare const value: Mode;
declare const nullable: Mode | null | undefined;
declare const numeric: number;
(value as number) === -1;
const widened = nullable as number | null | undefined;
const enumValue = numeric as Mode;
(value as unknown as number) === -1;
`},
			{Code: `
enum Mode { Auto = 1, Manual = 2 }
declare const mode: Mode;
const values = Array.of(mode as number);
values.includes(-1);
declare const optionalWrap: (<T>(value: T) => T) | undefined;
const optional = optionalWrap?.(mode as number);
optional === -1;
declare function wrap<T>(value: T): T;
const wrapped = wrap(mode as number);
wrapped === -1;
const nested = wrap({ mode: mode as number });
nested.mode === -1;
declare class Box<T> { constructor(value: T); value: T; }
const box = new Box(mode as number);
box.value === -1;
declare const item: { mode: Mode };
declare function apply<T>(input: { value: T; run: (value: T) => void }): void;
apply({ value: mode as number, run(value) { value = -1; } });
apply({ value: item as { mode: number }, run(value) { value.mode = -1; } });
declare function choose(value: Mode): 'mode';
declare function choose(value: number): 'number';
const selected: 'number' = choose(mode as number);
declare function chooseShape(value: { mode: Mode; label: string }): 'mode';
declare function chooseShape(value: { mode: number; label: string }): 'number';
const selectedShape: 'number' = chooseShape({ mode: mode as number, label: 'value' });
const isAuto = (value: Mode) => value === Mode.Auto;
declare const overloadedCheck: typeof isAuto & ((value: number) => boolean);
if (overloadedCheck(mode as number)) { mode === Mode.Manual; }
const widened = item as { mode: number };
widened.mode === -1;
declare const factory: () => Mode;
const widenedFactory = factory as () => number;
widenedFactory() === -1;
`},
			{Code: `const value = 5 as any;`},
			{
				Code:    `declare const x: number; x as /* comment */ number;`,
				Options: []any{map[string]any{"typesToIgnore": []any{"number"}}},
			},
			{
				Code:    `declare const x: number; < /* comment */ number > x;`,
				Options: []any{map[string]any{"typesToIgnore": []any{"number"}}},
			},
			{
				Code:    `declare const x: number; x as (/* comment */ (number));`,
				Options: []any{map[string]any{"typesToIgnore": []any{"number"}}},
			},
			{
				Code:    `declare const x: number; <(number)>x;`,
				Options: []any{map[string]any{"typesToIgnore": []any{"number"}}},
			},
			{Code: `declare const value: unknown; const result: number = value as number;`},
			{Code: `declare function fn(x: string | undefined): void; fn(undefined as string | undefined);`},
			{Code: `declare function fn(x: number[]): void; fn([...(1 as any)]);`},
			{Code: `declare const source: unknown; const { value } = source as { value: string };`},
			{Code: `declare let x: number | undefined; x ??= 1 as number;`},
			{Code: `declare let x: number; const y = (x = 1 as number);`},
			{Code: `declare const x: object | string; let y = x as {} | string; y = 1;`},
			{Code: `declare const x: object | string; let y = x as {} | string; y = 1;`},
			{Code: `type T = [any]; declare const x: T; declare function f(x: object): void; f(x as object);`},
			{Code: `declare const value: 'a'; const result = true ? (value as string) : 'b';`},
			{Code: `declare const value: 'a'; const result = true ? false ? value as string : 'b' : 'c';`},
			{Code: `declare const value: 'a'; switch (value as string) { case 'a': break; }`},
			{Code: `
interface W { name?: string }
interface N { name: string }
declare const n: N;
declare function id<T>(value: T): T;
const result = (id({ value: n as W })) satisfies { value: W };
`},
			{Code: `
interface W { name?: string }
interface N { name: string }
declare const n: N;
declare function id<T>(value: T): T;
const result = (((id({ value: n as W })))) satisfies { value: W };
`},
			{Code: `type ValuePath = 'values' | ` + "`values.${string}`" + `; declare function apply(paths: ValuePath[]): void; declare const ids: string[]; apply(ids.map(id => ` + "`values.${id}`" + ` as ValuePath));`},
			{Code: `
declare function fn(x: string): void;
declare function fn(x: number): void;
declare const value: string | number;
fn(value as string);
`},
			{Code: `
declare function fn<T>(x: T): T;
declare const value: 'a';
fn(value as string);
`},
			{Code: `
type Infer<T> = T extends () => infer V ? V : never;
declare function fn<T>(o: { p: T }): { [K in keyof T]: Infer<T[K]> };
const result = fn({ p: { a: Object as () => string } });
result.a.toLowerCase();
`},
			{Code: `
type Test<T extends Record<string, unknown>> = {};
declare function inferred<T extends Test<never>[]>(input: { addons?: T }): void;
inferred({ addons: [{} as Test<{ parameters: { potato: boolean } }>] });
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
enum Mode { Auto = 1, Manual = 2 }
declare const value: Mode;
declare const nullable: Mode | null | undefined;
type First = Mode | null;
type Second = Mode | null;
declare const alias: First;
const same = value as Mode;
const sameNullable = nullable as Mode | null | undefined;
const sameDouble = value as unknown as Mode;
const sameAlias = alias as Second;
`,
				Output: []string{`
enum Mode { Auto = 1, Manual = 2 }
declare const value: Mode;
declare const nullable: Mode | null | undefined;
type First = Mode | null;
type Second = Mode | null;
declare const alias: First;
const same = value;
const sameNullable = nullable;
const sameDouble = value;
const sameAlias = alias;
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code:   `enum Mode { Auto = 1, Manual = 2 } declare const value: Mode; declare function consume(value: number): void; consume(value as number);`,
				Output: []string{`enum Mode { Auto = 1, Manual = 2 } declare const value: Mode; declare function consume(value: number): void; consume(value);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code: `
enum Mode { Auto = 1, Manual = 2 }
declare const mode: Mode;
Array.of<number>(mode as number).includes(-1);
declare function choose(value: number, flag: string): 'string';
declare function choose(value: number, flag: boolean): 'boolean';
choose(mode as number, 'value');
`,
				Output: []string{`
enum Mode { Auto = 1, Manual = 2 }
declare const mode: Mode;
Array.of<number>(mode).includes(-1);
declare function choose(value: number, flag: string): 'string';
declare function choose(value: number, flag: boolean): 'boolean';
choose(mode, 'value');
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyUnnecessary"},
					{MessageId: "contextuallyUnnecessary"},
				},
			},
			{
				Code:    `declare const x: number; x as /* comment */ number;`,
				Output:  []string{`declare const x: number; x;`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
				Options: []any{map[string]any{"typesToIgnore": []any{}}},
			},
			{
				Code:    `declare const x: number; x as /* comment */ number;`,
				Output:  []string{`declare const x: number; x;`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
				Options: []any{map[string]any{"typesToIgnore": []any{"string"}}},
			},
			{
				Code:    `declare const x: number; x as (number);`,
				Output:  []string{`declare const x: number; x;`},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
				Options: []any{map[string]any{"typesToIgnore": []any{"(number)"}}},
			},
			{
				Code:   `declare const x: string | undefined; (x as string | undefined)?.trim();`,
				Output: []string{`declare const x: string | undefined; (x)?.trim();`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const x: string | undefined; (x as string | undefined)?.[0];`,
				Output: []string{`declare const x: string | undefined; (x)?.[0];`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const x: (() => string) | undefined; (x as (() => string) | undefined)?.();`,
				Output: []string{`declare const x: (() => string) | undefined; (x)?.();`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const x: string | undefined; (x as string | undefined) || 'fallback';`,
				Output: []string{`declare const x: string | undefined; (x) || 'fallback';`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const x: string | undefined; (x as string | undefined) && x.trim();`,
				Output: []string{`declare const x: string | undefined; (x) && x.trim();`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const x: string | undefined; (x as string | undefined) ?? 'fallback';`,
				Output: []string{`declare const x: string | undefined; (x) ?? 'fallback';`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const value: boolean; !(value as boolean);`,
				Output: []string{`declare const value: boolean; !(value);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const value: Error; throw value as Error;`,
				Output: []string{`declare const value: Error; throw value;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare let value: string; value = 'a' as string;`,
				Output: []string{`declare let value: string; value = 'a';`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const value: 'a'; declare function id<T>(value: T): T; id<string>(value as string);`,
				Output: []string{`declare const value: 'a'; declare function id<T>(value: T): T; id<string>(value);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const value: 'a'; function f(parameter: string = value as string): void {}`,
				Output: []string{`declare const value: 'a'; function f(parameter: string = value): void {}`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare namespace JSX { interface IntrinsicElements { div: { p: string } } } declare const x: 'a'; <div p={x as string} />;`,
				Output: []string{`declare namespace JSX { interface IntrinsicElements { div: { p: string } } } declare const x: 'a'; <div p={x} />;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
				Tsx:    true,
			},
			{
				Code:   `declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: 'a'; <div p={true ? x as string : null} />;`,
				Output: []string{`declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: 'a'; <div p={true ? x : null} />;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
				Tsx:    true,
			},
			{
				Code:   `declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: 'a'; <div p={(x as string) || null} />;`,
				Output: []string{`declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: 'a'; <div p={(x) || null} />;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
				Tsx:    true,
			},
			{
				Code:   `declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: string | null; <div p={x!} />;`,
				Output: []string{`declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: string | null; <div p={x} />;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
				Tsx:    true,
			},
			{
				Code:   `declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: 'a'; declare function f(value: string): string; <div p={f(x as string)} />;`,
				Output: []string{`declare namespace JSX { interface IntrinsicElements { div: { p?: string | null } } } declare const x: 'a'; declare function f(value: string): string; <div p={f(x)} />;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
				Tsx:    true,
			},
			{
				Code:   `declare const x: number; x  as number;`,
				Output: []string{`declare const x: number; x;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   "const v: number = 5;\nconst x = <number>(<any>v);",
				Output: []string{"const v: number = 5;\nconst x = (v);"},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   "declare function fn(param: number): void;\nfn(42 as unknown as number);",
				Output: []string{"declare function fn(param: number): void;\nfn(42);"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Line:      2,
					Column:    4,
					EndLine:   2,
					EndColumn: 27,
				}},
			},
			{
				Code:   `const fn = (): {} => <any>{};`,
				Output: []string{`const fn = (): {} => ({});`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
				}},
			},
			{
				Code:   "function fn(x: number): void {}\nfn(5 as any);",
				Output: []string{"function fn(x: number): void {}\nfn(5);"},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Message:   "This assertion is unnecessary since the receiver accepts the original type of the expression.",
					Line:      2,
					Column:    4,
					EndLine:   2,
					EndColumn: 12,
				}},
			},
			{
				Code:   `type AB = 'a' | 'b'; declare const a: 'a'; declare function fn(x: AB): void; fn(a as AB);`,
				Output: []string{`type AB = 'a' | 'b'; declare const a: 'a'; declare function fn(x: AB): void; fn(a);`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Line:      1,
					Column:    81,
					EndLine:   1,
					EndColumn: 88,
				}},
			},
			{
				Code:   `declare function fn(x: { value: number }): void; fn({ value: 42 as number });`,
				Output: []string{`declare function fn(x: { value: number }): void; fn({ value: 42 });`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Line:      1,
					Column:    62,
					EndLine:   1,
					EndColumn: 74,
				}},
			},
			{
				Code:   `declare const a: 'a'; const value: string = a as string;`,
				Output: []string{`declare const a: 'a'; const value: string = a;`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Line:      1,
					Column:    45,
					EndLine:   1,
					EndColumn: 56,
				}},
			},
			{
				Code:   `declare const a: 'a'; const value: string = <string>a;`,
				Output: []string{`declare const a: 'a'; const value: string = a;`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Line:      1,
					Column:    45,
					EndLine:   1,
					EndColumn: 54,
				}},
			},
			{
				Code:   `declare function fn(x: any): void; declare const value: string | number; fn(value as number);`,
				Output: []string{`declare function fn(x: any): void; declare const value: string | number; fn(value);`},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "contextuallyUnnecessary",
					Line:      1,
					Column:    77,
					EndLine:   1,
					EndColumn: 92,
				}},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionIndexSignatures(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: `
interface Config { field?: boolean; [key: string]: unknown }
declare const config: Config | undefined;
export const value = (config as Record<string, unknown> | undefined)?.field;
const unknownType: unknown extends typeof value ? true : false = true;
`},
			{Code: `
declare const config: { field?: boolean } | undefined;
export const value = (config as Record<string, unknown> | undefined)?.field;
`},
			{Code: `declare const value: { field?: boolean } | undefined; const result = (value as Record<string, unknown> | undefined)?.extra;`},
			{Code: `
declare const config: { field?: boolean } | null;
export const value = (<Record<string, unknown> | null>config)?.field;
`},
			{Code: `
declare const config: { field?: boolean } | null | undefined;
export const value = (config as Record<string, unknown> | null | undefined)?.field;
`},
			{Code: `declare const value: { field?: boolean }; const result = value as { field?: boolean; [key: string]: unknown };`},
			{Code: `declare const value: {}; const result = (value as { [key: number]: unknown })[0];`},
			{Code: `declare const key: unique symbol; declare const value: {}; const result = (value as { [key: symbol]: unknown })[key];`},
			{Code: "declare const value: {}; const result = (value as { [key: `data-${string}`]: unknown })['data-x'];"},
			{Code: `declare const value: {}; const result = value as { readonly [key: string]: unknown };`},
			{Code: `declare const value: Record<string, unknown> | undefined; const result = value as {} | undefined;`},
			{Code: `
declare const config: { field?: boolean } | undefined;
declare function identity<T>(value: T): T;
const result = identity(config as Record<string, unknown> | undefined);
`},
			{Code: `declare const value: { field?: boolean } | undefined; const result = value as unknown as Record<string, unknown> | undefined;`},
			{
				Code:     `declare const value: { field?: boolean } | undefined; const result = value as Record<string, unknown> | undefined;`,
				TSConfig: "tsconfig.exactOptionalPropertyTypes.json",
			},
			{
				Code:     `declare const value: { field?: boolean } | undefined; const result = value as Record<string, unknown> | undefined;`,
				TSConfig: "tsconfig.noUncheckedIndexedAccess.json",
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `declare const value: Record<string, unknown> | null; const result = <Record<string, unknown> | null>value;`,
				Output: []string{`declare const value: Record<string, unknown> | null; const result = value;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const value: { field?: boolean } | undefined; const result = value as { field?: boolean } | undefined;`,
				Output: []string{`declare const value: { field?: boolean } | undefined; const result = value;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const value: { [key: string]: unknown }; const result = value as { [key: string]: unknown };`,
				Output: []string{`declare const value: { [key: string]: unknown }; const result = value;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:     `declare const value: Record<string, unknown> | undefined; const result = value as Record<string, unknown> | undefined;`,
				Output:   []string{`declare const value: Record<string, unknown> | undefined; const result = value;`},
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
				TSConfig: "tsconfig.exactOptionalPropertyTypes.json",
			},
			{
				Code:   `declare const value: { field?: boolean }; const result: Record<string, unknown> = value as Record<string, unknown>;`,
				Output: []string{`declare const value: { field?: boolean }; const result: Record<string, unknown> = value;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const value: { field?: boolean }; declare function consume(value: Record<string, unknown>): void; consume(value as Record<string, unknown>);`,
				Output: []string{`declare const value: { field?: boolean }; declare function consume(value: Record<string, unknown>): void; consume(value);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionInferenceGuards(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: `
const values = [].map(() => ({ a: false, b: false } as { a: false; b: false }));
const proof: false = values[0].a;
`},
			// A cast can also supply return-type inference outside direct CallExpressions
			// (IIFEs, constructors, tagged templates, and nested aggregate calls).
			// Keep these assertions valid rather than reporting or autofixing them.
			{Code: `
declare function make<T>(): T;
export const value = (() => make())() as string;
value.toUpperCase();
`},
			{Code: `
declare function make<T>(): T;
export const value = { *items() { yield make(); } } as { items(): Generator<string, void, unknown> };
for (const item of value.items()) { item.toUpperCase(); }
`},
			{Code: `
export const value = { *items() { const reply = yield 1; reply.toUpperCase(); } } as { items(): Generator<number, void, string> };
`},
			{Code: `
declare class Box<T = unknown> { value: T; }
export const box = new Box() as Box<string>;
const value: string = box.value;
`},
			{Code: "declare function tag<T>(parts: TemplateStringsArray): (value: T) => T;\nexport const check = tag`value` as (value: string) => string;"},
			{Code: `
declare function makeCheck<T>(): (value: T) => T;
export const checks = { check: makeCheck() } as { check: (value: string) => string };
const value: string = checks.check('value');
`},
			{Code: `
declare function make<T = any>(): (value: T) => T;
export const value = ({ f: make() } as const) as { readonly f: (value: string) => string };
`},
			{Code: `
type Loop<T = {}> = () => Loop<T & { next: true }>;
declare const loop: Loop;
export const extended = loop as Loop & { extra: true };
`},
			{Code: `
type Branch<T = {}> = () => [Branch<T & { a: 1 }>, Branch<T & { b: 1 }>];
declare const branch: Branch;
export const extended = branch as Branch & { extra: true };
`},
			{Code: `
type Box<T> = string | number;
declare function makeBox<T = unknown>(): Box<T>;
export const box = makeBox() as Box<string>;
`},
			{Code: `
type Alias<X> = Set<any>;
declare const x: Alias<number>;
export const y: Set<string> = x as Set<string>;
`},
			{Code: `
function make<T>() {
  type Alias<X> = Set<T>;
  return new Set<T>() as Alias<number>;
}
declare function take(s: Set<string> | Set<number>): void;
take(make() as Set<string>);
`},
			{Code: `
export const p = Promise.resolve() as Promise<void>;
declare function op<T>(x: T): number;
declare function op<T>(x: T, y: T): T;
export const n = op('a') as number;
declare function decode<T>(): T;
declare function decode(text: string): number;
export const decoded = decode('42') as number;
declare function parse<T>(input: string, reviver: (v: unknown) => T): T;
declare function parse(input: string): string;
export const parsed = parse('hello') as string;
declare function collect<T>(first: string, ...rest: string[]): T;
declare function collect(): number;
export const collected = collect() as number;
declare function extract<T>(value: unknown): T;
declare function extract(): number;
export const fallback = extract() as number;
declare function decodeByType(value: number): string;
declare function decodeByType<T>(value: string): T;
export const decodedByType = decodeByType(42) as string;
declare function f<T>(fn: (x: T) => string): T;
declare function f(fn: (x: string) => number): string;
const value = f(x => x.length) as string;
declare const numbers: number[];
export const evens = numbers.filter(n => n % 2 === 0) as number[];
declare function load(key: string, mode: string): string;
declare function load<T = number>(
  key: 'id',
  mode: T extends string ? 'text' : 'num',
): T;
export const loaded = load('id', 'num') as string;
loaded.toUpperCase();
enum Code { First, Second }
declare const id: number;
declare function read(value: Code): string;
declare function read<T = number>(value: T extends string ? never : number): T;
export const readResult = read(id) as string;
readResult.toUpperCase();
`},
			{Code: `
type Job = { code: 0; queued: true } | { code: 1; active: true };
declare function score(id: number): number;
declare function score<T>(key: string): T;
export function choose(job: Job) {
  const ready = ((job.code && score(1)) as number) ? [job] : [];
  ready.push({ code: 0, queued: true });
  return ready;
}
export function schedule(job: Job, enabled: boolean) {
  if (((job.code && score(1)) as number) && enabled) {
    const ready = [job];
    ready.push({ code: 0, queued: true });
    return ready;
  }
}
type Read = {
  (key: string): string;
  <T>(key: string, fallback: T): T;
};
declare function isText(value: unknown): value is string;
declare function requireText(value: unknown): asserts value is string;
export function checkRead(read: Read | undefined) {
  if (isText(read?.('key') as string | undefined)) {
    const candidates = [read];
    candidates.push(undefined);
    return candidates;
  }
}
export function assertRead(read: Read | undefined) {
  requireText(read?.('key') as string | undefined);
  const candidates = [read];
  candidates.push(undefined);
  return candidates;
}
export function checkLength(read: Read | undefined) {
  if ((read?.('key') as string | undefined)?.length) {
    const candidates = [read];
    candidates.push(undefined);
    return candidates;
  }
}
declare function summarize<T>(values: readonly T[]): { count: number };
export function pending(values: string[] | undefined) {
  if ((values && summarize(values)) as { count: number } | undefined) {
    const queue = [values];
    queue.push(undefined);
    return queue;
  }
}
declare function validate(value: unknown): asserts value is string;
declare function validate<T>(value: T, report: (v: T) => void): { ok: boolean };
const check = validate;
export function validateInput(value: unknown) {
  check(value) as void;
}
declare function stop(reason: string): never;
declare function stop<T>(reason: T, recover: (value: T) => void): { handled: boolean };
export function lookup(found: boolean) {
  if (found) return 1;
  stop('missing') as never;
}
export const emptyResult: ReturnType<typeof lookup> = undefined;
`},
			{Code: `
const s = Symbol() as symbol;
const s2 = Symbol.for('k') as symbol;
class C { static readonly s = Symbol() as symbol; }
const arr = [s];
arr.push(Symbol());
`},
			{
				Code: `
type Tag<T> = string | undefined;
declare const x: string | undefined;
declare function extract<T>(v: Tag<T>): T;
export const r = extract(x as Tag<'secret'>);
`,
				TSConfig: "tsconfig.exactOptionalPropertyTypes.json",
			},
			{Code: `((() => {})()) as undefined;`},
			{Code: `
const output = (<T>() => {})() as undefined;
const proof: undefined = output;
`},
			{Code: `
const output = (<T>(x: T) => x)<undefined>(undefined) as void;
const proof: typeof output = console.log();
`},
			{Code: `
const fn = (() => {}) as () => undefined;
const proofFn: () => undefined = fn;
const asyncOutput = (async () => {})() as Promise<undefined>;
const proofAsync: Promise<undefined> = asyncOutput;
`},
			{Code: `
declare const input: number | null;
const value: number | null = (input!);
value.toFixed();
`},
			{Code: `function fn<T>(x: T & { a: number }) { const y = x as (T & { a: number }); }`},
			{Code: `
declare function consume(value: unknown): void;
consume((value => value) as (value: string) => string);
`},
			{Code: `
namespace N { export type R = any }
type R = () => N.R;
declare const x: R;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type R = () => R | any;
declare const x: R;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type R = () => [R, any];
declare const x: R;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type R = () => [any, R];
declare const x: R;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type R = (value: any) => R;
declare const x: R;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type Sig<T> = () => T;
type X = Sig<any>;
type A = Sig<X>;
type Root = A | X;
declare const x: Root;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type Prev = [never, 0, 1, 2];
type R<N extends 0 | 1 | 2 | 3> = N extends 0 ? any : () => R<Prev[N]>;
declare const x: R<2>;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type Prev = [never, 0, 1, 2];
type R<N extends 0 | 1 | 2 | 3> = N extends 0 ? string : () => R<Prev[N]>;
declare const x: R<2>;
declare function infer<T>(input: { value: T }): T;
let y = infer({ value: x as object });
y = {};
`},
			{Code: `
type A<T> = () => B<T & { a: true }>;
type B<T> = () => A<T & { b: true }>;
declare const recursive: A<{}>;
declare const value: object;
value as unknown as typeof recursive;
`},
			{Code: `
type R<T = {}> = (next: R<T & { next: true }>) => number;
declare const recursive: R;
declare const value: object;
value as unknown as typeof recursive;
`},
			{Code: `
type Test<T> = { [key: symbol]: never };
declare function inferred<T extends Test<never>[]>(input: { addons?: T }): {
  options: T[number] extends Test<infer U> ? U : unknown;
};
const test = inferred({ addons: [{} as Test<{ parameters: { potato: boolean } }>] });
test.options.parameters.potato;
`},
			{Code: `
type Pattern<T> = { [key: ` + "`data-${string}`" + `]: never };
declare function inferred<T extends Pattern<never>[]>(input: { addons?: T }): {
  options: T[number] extends Pattern<infer U> ? U : unknown;
};
const test = inferred({ addons: [{} as Pattern<{ parameters: { potato: boolean } }>] });
test.options.parameters.potato;
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `const value = { *items(): Generator<string, void, unknown> { yield 'value'; } } as { items(): Generator<string, void, unknown> };`,
				Output: []string{`const value = { *items(): Generator<string, void, unknown> { yield 'value'; } };`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `
declare function makeCheck<T, U = T>(): (value: T) => U;
export const check = makeCheck<string>() as (value: string) => string;
`,
				Output: []string{`
declare function makeCheck<T, U = T>(): (value: T) => U;
export const check = makeCheck<string>();
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `
declare function makeCheck<T>(): (value: T) => T;
const makeStringCheck = makeCheck<string>;
export const check = makeStringCheck() as (value: string) => string;
`,
				Output: []string{`
declare function makeCheck<T>(): (value: T) => T;
const makeStringCheck = makeCheck<string>;
export const check = makeStringCheck();
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `
declare function makeCheck(): (value: string) => string;
export const check = makeCheck() as (value: string) => string;
`,
				Output: []string{`
declare function makeCheck(): (value: string) => string;
export const check = makeCheck();
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `
declare function identity<T>(value: T): T;
declare function list<T = unknown>(): Map<string, T>;
declare const search: string;
export const a = identity(search.trim()) as string;
export const b = list() as Map<string, number>;
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyInferredTypeArguments", Line: 5, Column: 18, EndLine: 5, EndColumn: 51},
					{MessageId: "contextuallyInferredTypeArguments", Line: 6, Column: 18, EndLine: 6, EndColumn: 47},
				},
			},
			{
				Code: `
declare function makeCheck<T>(): (value: T) => T;
export const check = makeCheck() as (value: string) => string;
const value: string = check('value');
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
declare function makeCheck<T = any>(): (value: T) => T;
export const check = makeCheck() as (value: string) => string;
const value: string = check('value');
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
type Fields = { name: string };
type Checks<T> = { [K in keyof T]: { value: T[K] } };
declare function makeChecks<T extends Record<string, unknown>, R>(options: { rules: R }): (state: object) => Checks<T>;
const rules = { name: {} };
export const check = makeChecks({ rules }) as (state: object) => Checks<Fields>;
const value: string = check({}).name.value;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
export type Storage = {
  list<T = unknown>(): Promise<Map<string, T>>;
};
declare const db: Storage | undefined;
const results = db?.list() as Promise<Map<string, Uint8Array>> | undefined;
const awaited = (await db?.list()) as Map<string, Uint8Array> | undefined;
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
				},
			},
			{
				Code: `
declare const fn: (<T = unknown>() => Map<string, T>) | undefined;
const results = fn?.() as Map<string, number> | undefined;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
declare function list<T = unknown>(): Map<string, T>;
const results = <Map<string, number>>list();
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments", Line: 3, Column: 17, EndLine: 3, EndColumn: 44}},
			},
			{
				Code: `
export type Storage = {
  list<T = unknown>(): Promise<Map<string, T>> | undefined;
};
declare const db: Storage;
const results = (alert(), (await db.list())!) as Map<string, Uint8Array>;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
type Loop<T = {}> = () => Loop<T & { next: true }>;
declare const loop: Loop;
export const same = loop as Loop & {};
`,
				Output: []string{`
type Loop<T = {}> = () => Loop<T & { next: true }>;
declare const loop: Loop;
export const same = loop;
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `
declare function count<T>(value: T): number;
declare function asyncCount<T>(value: T): Promise<number>;
export const value = count('value') as number;
export const awaited = (await asyncCount('value')) as number;
`,
				Output: []string{`
declare function count<T>(value: T): number;
declare function asyncCount<T>(value: T): Promise<number>;
export const value = count('value');
export const awaited = (await asyncCount('value'));
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code: `
type Result = { total: number };
declare function countResult<T>(value: T): Result;
declare function asyncCountResult<T>(value: T): Promise<Result>;
export const a = countResult('value') as Result;
export const b = (await asyncCountResult('value')) as Result;
`,
				Output: []string{`
type Result = { total: number };
declare function countResult<T>(value: T): Result;
declare function asyncCountResult<T>(value: T): Promise<Result>;
export const a = countResult('value');
export const b = (await asyncCountResult('value'));
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code: `
declare function countObj<T>(value: T): { total: number };
declare function makeHandler<T>(value: T): () => number;
declare function asyncCountObj<T>(value: T): Promise<{ total: number }>;
export const a = countObj('value') as { total: number };
export const b = makeHandler('value') as () => number;
export const c = (await asyncCountObj('value')) as { total: number };
function outer<U>(u: U) {
  function inner<T>(x: T): U { return u; }
  return inner('value') as U;
}
class Holder<U> {
  declare value: U;
  logAndGet<T>(tag: T): U { return this.value; }
  logAndSelf<T>(tag: T): this { return this; }
  demo() {
    const x = this.logAndGet('a') as U;
    const y = this.logAndSelf('a') as this;
    return [x, y];
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
				},
			},
			{
				Code: `
declare function makeObj<T>(): { value: T };
export const obj = makeObj() as { value: string };
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
declare function g<T>(cb: (x: T) => string): T;
declare function g(cb: (x: number) => number): number;
export const v = g(x => x.toFixed()) as number;
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyInferredTypeArguments"},
				},
			},
			{
				Code: `
function outer<O>(obj: O, key: keyof O) {
  const get = <U extends keyof O>(arg: U): O[U] => obj[arg];
  return get(key) as O[typeof key];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
declare const payload: unknown;
declare function isNumber(value: unknown): value is number;
declare function recordFlag(flag: boolean): void;
recordFlag(isNumber(payload) as boolean);
const ok: boolean = isNumber(payload) as boolean;
recordFlag((payload !== null) as boolean);
declare function readVersion(): number;
export function isCurrent() {
  return (readVersion() === 2) as boolean;
}
export async function ready(value: string | null) {
  return (value !== null) as boolean;
}
export function multiReturn(value: string | null) {
  if (Math.random() > 0.5) return false;
  return (value !== null) as boolean;
}
export function unrelatedCheck(value: string | null) {
  return (readVersion() === 2) as boolean;
}
export function negatedUnrelatedCheck(value: unknown) {
  return !((readVersion() === 2) as boolean);
}
declare const handlers: Record<string, () => never>;
export function collectNever(value: string | number, key: string) {
  if (typeof value === 'string') handlers[key]() as never;
  return [value];
}
declare const flag: boolean;
export const annotatedFlagCopy: boolean = flag as boolean;
let mutableFlagCopy = flag as boolean;
declare function getFlag(): boolean;
export const callFlagCopy = getFlag() as boolean;
if (getFlag() as boolean) {}
declare function getOptions(): { enabled: boolean };
export function mode() {
  if (getOptions().enabled as boolean) return 'enabled';
  return 'disabled';
}
declare function getMaybeOptions(): { enabled: boolean } | undefined;
export function maybeMode() {
  if (getMaybeOptions()?.enabled as boolean | undefined) return 'enabled';
  return 'disabled';
}
`,
				Output: []string{`
declare const payload: unknown;
declare function isNumber(value: unknown): value is number;
declare function recordFlag(flag: boolean): void;
recordFlag(isNumber(payload));
const ok: boolean = isNumber(payload);
recordFlag((payload !== null));
declare function readVersion(): number;
export function isCurrent() {
  return (readVersion() === 2);
}
export async function ready(value: string | null) {
  return (value !== null);
}
export function multiReturn(value: string | null) {
  if (Math.random() > 0.5) return false;
  return (value !== null);
}
export function unrelatedCheck(value: string | null) {
  return (readVersion() === 2);
}
export function negatedUnrelatedCheck(value: unknown) {
  return !((readVersion() === 2));
}
declare const handlers: Record<string, () => never>;
export function collectNever(value: string | number, key: string) {
  if (typeof value === 'string') handlers[key]();
  return [value];
}
declare const flag: boolean;
export const annotatedFlagCopy: boolean = flag;
let mutableFlagCopy = flag;
declare function getFlag(): boolean;
export const callFlagCopy = getFlag();
if (getFlag()) {}
declare function getOptions(): { enabled: boolean };
export function mode() {
  if (getOptions().enabled) return 'enabled';
  return 'disabled';
}
declare function getMaybeOptions(): { enabled: boolean } | undefined;
export function maybeMode() {
  if (getMaybeOptions()?.enabled) return 'enabled';
  return 'disabled';
}
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code: `
declare function isText(value: unknown): value is string;
declare function isText<T>(value: unknown, fallback: T): T;
export function keep(value: unknown) {
  return (isText(value) as boolean) as boolean;
}
const key = (Symbol() as symbol) as symbol;
declare const settings: { mode: string };
export function isDev(_when: Date) {
  return (settings.mode as string) === 'dev';
}
`,
				Output: []string{`
declare function isText(value: unknown): value is string;
declare function isText<T>(value: unknown, fallback: T): T;
export function keep(value: unknown) {
  return (isText(value) as boolean);
}
const key = (Symbol() as symbol);
declare const settings: { mode: string };
export function isDev(_when: Date) {
  return (settings.mode) === 'dev';
}
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code: `
function make<T>() {
  type Alias<X> = Set<T>;
  return new Set<T>() as Alias<number>;
}
export const s = make() as Set<number>;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyInferredTypeArguments"}},
			},
			{
				Code: `
export const a = (<T = unknown>(): Map<string, T> => new Map())() as Map<string, number>;
export const b = ((<T = unknown>(): Map<string, T> => new Map())()) as Map<string, number>;
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyInferredTypeArguments"},
					{MessageId: "contextuallyInferredTypeArguments"},
				},
			},
			{
				Code: `
export const d = (<T>(x: T): T => x)<string>('hello') as string;
export const e = ((<T>(x: T): T => x)<string>('hello')) as string;
export const v = (<T>() => {})() as void;
export const asyncVoid = (async () => {})() as Promise<void>;
`,
				Output: []string{`
export const d = (<T>(x: T): T => x)<string>('hello');
export const e = ((<T>(x: T): T => x)<string>('hello'));
export const v = (<T>() => {})();
export const asyncVoid = (async () => {})();
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code: `
const s: symbol = Symbol() as symbol;
let s2 = Symbol() as symbol;
Symbol() as symbol;
declare function takeSymbol(s: symbol): void;
takeSymbol(Symbol() as symbol);
const arr = [Symbol() as symbol];
const obj = { s: Symbol() as symbol };
export class Keys {
  readonly key = Symbol() as symbol;
}
export function fromFactory(Symbol: () => symbol) {
  const key = Symbol() as symbol;
  return key;
}
export const key = (Symbol)() as symbol;
export const registryKey = (Symbol.for)('k') as symbol;
`,
				Output: []string{`
const s: symbol = Symbol();
let s2 = Symbol();
Symbol();
declare function takeSymbol(s: symbol): void;
takeSymbol(Symbol());
const arr = [Symbol()];
const obj = { s: Symbol() };
export class Keys {
  readonly key = Symbol();
}
export function fromFactory(Symbol: () => symbol) {
  const key = Symbol();
  return key;
}
export const key = (Symbol)();
export const registryKey = (Symbol.for)('k');
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code: `
declare const value: 'a';
function f(parameter: string = (value as string)): void {}
`,
				Output: []string{`
declare const value: 'a';
function f(parameter: string = (value)): void {}
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyUnnecessary"},
				},
			},
			{
				Code: `
type Wrapper<T> = () => T;
declare const x: Wrapper<string> & Wrapper<number>;
declare function consume(value: object): void;
consume(x as object);
`,
				Output: []string{`
type Wrapper<T> = () => T;
declare const x: Wrapper<string> & Wrapper<number>;
declare function consume(value: object): void;
consume(x);
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code: `
type Test<T> = { [key: string]: never };
declare function inferred<T extends Test<never>[]>(input: { addons?: T }): void;
inferred({ addons: [{} as Test<{ parameter: boolean }>] });
`,
				Output: []string{`
type Test<T> = { [key: string]: never };
declare function inferred<T extends Test<never>[]>(input: { addons?: T }): void;
inferred({ addons: [{}] });
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code: `
type Test<T> = { [key: number]: never };
declare function inferred<T extends Test<never>[]>(input: { addons?: T }): void;
inferred({ addons: [{} as Test<{ parameter: boolean }>] });
`,
				Output: []string{`
type Test<T> = { [key: number]: never };
declare function inferred<T extends Test<never>[]>(input: { addons?: T }): void;
inferred({ addons: [{}] });
`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionLiteralInference(t *testing.T) {
	const declarations = `
enum Mode { A, B, C }
declare const flag: boolean;
type Pair = Mode.A | Mode.B;
`
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: declarations + `let value = (flag ? Mode.A : Mode.B) as Pair; function read(): Pair { return value; }`},
			{Code: declarations + `const key = (flag ? Mode.A : Mode.B) as Pair; let value = key; function read(): Pair { return value; }`},
			{Code: declarations + `const key = flag ? Mode.A : Mode.B; let value = key as Pair; function read(): Pair { return value; }`},
			{Code: declarations + `const values = [(flag ? Mode.A : Mode.B) as Pair]; function read(): Pair { return values[0]; }`},
			{Code: declarations + `const key = (flag ? Mode.A : Mode.B) as unknown as Pair; let value = key; function read(): Pair { return value; }`},
			{Code: declarations + `
type NullablePair = Mode.A | null;
let value = (flag ? Mode.A : null) as NullablePair;
const key = (flag ? Mode.A : null) as NullablePair;
let copied = key;
const values = [(flag ? Mode.A : null) as NullablePair];
function read(): NullablePair { return value; }
function readCopied(): NullablePair { return copied; }
function readArray(): NullablePair { return values[0]; }
`},
			{Code: `declare const flag: boolean; const key = (flag ? 'a' : 'b') as 'a' | 'b'; let value = key; function read(): 'a' | 'b' { return value; }`},
			{Code: `
const key = 1 as 1;
let value = key;
function read(): 1 { return value; }
const fresh = 1;
let copied = fresh as 1;
function readCopied(): 1 { return copied; }
const values = [1 as 1];
function readArray(): 1 { return values[0]; }
const pinned = 1 as unknown as 1;
let throughDouble = pinned;
function readDouble(): 1 { return throughDouble; }
`},
			{Code: declarations + `
const key = Mode.A as Mode.A;
let value = key;
function read(): Mode.A { return value; }
const fresh = Mode.A;
const pinned = fresh as Mode.A;
let copied = pinned;
function readCopied(): Mode.A { return copied; }
class Holder { readonly value = Mode.A as Mode.A; }
let fromMember = new Holder().value;
function readMember(): Mode.A { return fromMember; }
`},
			{Code: `enum Status { A = 'a', B = 'b' } const key = Status.A as Status.A; let value = key; function read(): Status.A { return value; }`},
			{Code: `const value = { pos: [1, 2] } as { pos: [number, number] }; const tuple: [number, number] = value.pos;`},
			{Code: `const value = (() => 'x')() as 'x'; const literal: 'x' = value;`},
			{Code: `const value = (() => ({ tag: 'x' }))() as { tag: 'x' }; const literal: 'x' = value.tag;`},
			{Code: `const fn = (() => 'x') as () => 'x'; const literal: 'x' = fn();`},
			{Code: `const fn = ((value): number => value * 2) as (value: number) => number;`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    `const fixed: 1 = 1 as const; let mutable: 1 = 1 as const; class Holder { readonly value: 1 = 1 as const; }`,
				Output:  []string{`const fixed: 1 = 1; let mutable: 1 = 1; class Holder { readonly value: 1 = 1; }`},
				Options: []any{map[string]any{"checkLiteralConstAssertions": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
			{
				Code:   declarations + `type Same = Mode | null; declare const value: Mode | null; const copied = value as Same; const double = value as unknown as Same;`,
				Output: []string{declarations + `type Same = Mode | null; declare const value: Mode | null; const copied = value; const double = value;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}, {MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `
const first = ((value): number => value * 2)(3) as number;
const second = ((value: number) => value * 2)(3) as number;
const third = ((value) => value * 2)(3) as number;
`,
				Output: []string{`
const first = ((value): number => value * 2)(3);
const second = ((value: number) => value * 2)(3);
const third = ((value) => value * 2)(3);
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionAggregateInference(t *testing.T) {
	const declarations = `
enum Mode { A, B, C }
type Pair = Mode.A | Mode.B;
declare const flag: boolean;
const raw = flag ? Mode.A : Mode.B;
`
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: `const row = ((n) => ({ ...{ n, value: 1 } } as const))(0) as { readonly n: number; readonly value: 1 }; const one: 1 = row.value;`},
			{Code: declarations + `
const direct = { mode: flag ? Mode.A : Mode.B } as { mode: Pair };
let first = direct.mode;
function readFirst(): Pair { return first; }
const shorthand = { raw } as { raw: Pair };
let second = shorthand.raw;
function readSecond(): Pair { return second; }
const nested = { members: [{ ...{ value: raw } }] } as { members: Array<{ value: Pair }> };
let third = nested.members[0].value;
function readThird(): Pair { return third; }
`},
			{Code: `
declare const flag: boolean;
const raw = flag ? 'a' : 'b';
const row = (() => ({ ...{ value: raw } } as const))() as { readonly value: 'a' | 'b' };
let copied = row.value;
function read(): 'a' | 'b' { return copied; }
`},
			{Code: `
declare function make<T = any>(): T;
type Model = { name: string };
type IsAny<T> = 0 extends 1 & T ? true : false;
type IsFalse<T extends false> = T;
const row = ((n) => ({ ...{ n, data: make() } } as const))(0) as { readonly n: number; readonly data: Model };
type TypedMember = IsFalse<IsAny<typeof row.data>>;
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
declare const ready: { value: number };
declare const count: number;
const stored = ready as { value: number };
const built = { value: count } as { value: number };
const annotated = ((n): { readonly value: 1 } => ({ value: 1 }))(3) as { readonly value: 1 };
const held = { nested: { n: Math.random() } };
const reused = held as typeof held;
`,
				Output: []string{`
declare const ready: { value: number };
declare const count: number;
const stored = ready;
const built = { value: count };
const annotated = ((n): { readonly value: 1 } => ({ value: 1 }))(3);
const held = { nested: { n: Math.random() } };
const reused = held;
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionContextualValueWidening(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: "declare const n: number; type Path = `id:${number}`;\n" +
				"declare function infer<T>(value: T): T; const inferred = infer(`id:${n}` as Path);\n" +
				"declare function constrain<T extends Path>(value: T): T; const narrowed = constrain(`id:${1}` as Path);\n" +
				"declare function select(value: 'id:1'): 1; declare function select(value: Path): 2; const selected = select(`id:${1}` as Path);"},
			{Code: "declare function fmt(n: 1): number; type Path = `id:${number}`;\n" +
				"const scalar = (() => `id:${fmt(1)}`)() as Path; const scalarProof: Path = scalar;\n" +
				"declare function digit(): 1 | 2; type Finite = `id:${1 | 2}`;\n" +
				"const finite = { paths: [`id:${digit()}`] } as { paths: Finite[] }; const finiteProof: Finite = finite.paths[0];"},
			{Code: `
declare const tag: unique symbol;
declare const other: unique symbol;
declare const flag: boolean;
type Both = typeof tag | typeof other;
const nested = { values: [tag] } as { values: Array<typeof tag> }; const arrayProof: typeof tag = nested.values[0];
const either = { tag: flag ? tag : other } as { tag: Both }; const conditionalProof: Both = either.tag;
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
declare const tag: unique symbol;
const fixed: { tag: typeof tag } = ({ tag } as { tag: typeof tag });
`,
				Output: []string{`
declare const tag: unique symbol;
const fixed: { tag: typeof tag } = ({ tag });
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyUnnecessary"},
				},
			},
			{
				Code: "declare const n: number; type Path = `id:${number}`;\n" +
					"let value: Path = `id:${n}` as Path;\n" +
					"function read(): Path { return `id:${n}` as Path; }\n" +
					"const row: { path: Path } = { path: `id:${n}` as Path };\n" +
					"declare function consume(value: Path): void; consume(`id:${n}` as Path);\n" +
					"declare function infer<T>(value: T): T; const explicit = infer<Path>(`id:${n}` as Path);",
				Output: []string{"declare const n: number; type Path = `id:${number}`;\n" +
					"let value: Path = `id:${n}`;\n" +
					"function read(): Path { return `id:${n}`; }\n" +
					"const row: { path: Path } = { path: `id:${n}` };\n" +
					"declare function consume(value: Path): void; consume(`id:${n}`);\n" +
					"declare function infer<T>(value: T): T; const explicit = infer<Path>(`id:${n}`);"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "contextuallyUnnecessary"},
					{MessageId: "contextuallyUnnecessary"},
					{MessageId: "contextuallyUnnecessary"},
					{MessageId: "contextuallyUnnecessary"},
					{MessageId: "contextuallyUnnecessary"},
				},
			},
			{
				Code: "declare const n: number; type Path = `id:${number}`;\n" +
					"const returned = ((): Path => `id:${n}`)() as Path;\n" +
					"const pinned = ({ path: `id:${n}` } as const) as { readonly path: Path };\n" +
					"const fixed: 'id:1' = `id:${1}` as 'id:1';",
				Output: []string{"declare const n: number; type Path = `id:${number}`;\n" +
					"const returned = ((): Path => `id:${n}`)();\n" +
					"const pinned = ({ path: `id:${n}` } as const);\n" +
					"const fixed: 'id:1' = `id:${1}`;"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "unnecessaryAssertion"},
				},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionRetainedTypeBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: `const row = ({ value: 1 } satisfies { value: number }) as { value: 1 }; const one: 1 = row.value;`},
			{Code: `declare const n: number; const tuple = ([n] satisfies number[]) as [number]; const one: [number] = tuple;`},
			{Code: `declare const n: number; const value = n as MissingType as number;`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `declare function make<T>(): T; typeof <number>(/* keep */ make() as number as unknown);`,
				Output: []string{`declare function make<T>(): T; typeof (/* keep */ make() as number);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssertion"},
					{MessageId: "contextuallyInferredTypeArguments"},
				},
			},
			{
				Code:   `<number><unknown>async function named() {}.length;`,
				Output: []string{`(async function named() {}.length);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code: `const x: number = 2, y: number = 3; const value = 10 * <number>(x + y as number as unknown);`,
				Output: []string{
					`const x: number = 2, y: number = 3; const value = 10 * (x + y as number);`,
					`const x: number = 2, y: number = 3; const value = 10 * (x + y);`,
				},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}, {MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `const x: number = 2, y: number = 3; const value = 10 * <number><unknown>(x + y);`,
				Output: []string{`const x: number = 2, y: number = 3; const value = 10 * (x + y);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare function call(value: string): number; <{ a: number; b: number }><unknown>{ a: call('a'), b: call('b') };`,
				Output: []string{`declare function call(value: string): number; ({ a: call('a'), b: call('b') });`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare function a(): number; declare function b(): number; declare function pick(value: number): void; pick(<number><unknown>(a(), /* keep */ b()));`,
				Output: []string{`declare function a(): number; declare function b(): number; declare function pick(value: number): void; pick((a(), /* keep */ b()));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const n: number; const getBox = () => <{ readonly n: number }>({ n } as const as unknown);`,
				Output: []string{`declare const n: number; const getBox = () => ({ n } as const);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const n: number; const value = n as unknown as unknown as number;`,
				Output: []string{`declare const n: number; const value = n as unknown as number;`, `declare const n: number; const value = n;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare function make<T>(): T; const value = (make() satisfies string) as string;`,
				Output: []string{`declare function make<T>(): T; const value = (make() satisfies string);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const n: number; const value = ([n, n] satisfies [number, number]) as [number, number];`,
				Output: []string{`declare const n: number; const value = ([n, n] satisfies [number, number]);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const n: number; const out = { v: [n] } as const as unknown as { readonly v: readonly [number] }; const tuple: readonly [number] = out.v;`,
				Output: []string{`declare const n: number; const out = { v: [n] } as const; const tuple: readonly [number] = out.v;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const n: number; const out = { n } as const as unknown as { readonly n: number }; type Same<X, Y> = (<T>() => T extends X ? 1 : 2) extends (<T>() => T extends Y ? 1 : 2) ? true : false; const proof: Same<typeof out, { readonly n: number }> = true;`,
				Output: []string{`declare const n: number; const out = { n } as const; type Same<X, Y> = (<T>() => T extends X ? 1 : 2) extends (<T>() => T extends Y ? 1 : 2) ? true : false; const proof: Same<typeof out, { readonly n: number }> = true;`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionLineBreaks(t *testing.T) {
	const declaration = "type Path = `id:${number}`; const n = 1; function read(): Path { return "
	var invalid []rule_tester.InvalidTestCase
	for _, separator := range []string{"\n", "\r\n", " // keep\n", " /* keep */\n"} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:   declaration + "<Path>" + separator + "`id:${n}`; }",
			Output: []string{declaration + "(" + separator + "`id:${n}`); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
		})
	}
	for _, separator := range []string{" /* keep\n */ ", "\n /* keep */ ", "\r\n /* keep */ ", " /* first */\n /* second */ "} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:   declaration + "<Path>" + separator + "`id:${n}`; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
		})
	}
	for _, expression := range []string{
		"<number>(<unknown>\n /* keep */ value)",
		"(<number>\n /* keep */ value)",
		"(<unknown>\n /* keep */ value) as number",
	} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:   "function read(value: number) { return " + expression + "; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		})
	}
	invalid = append(invalid,
		rule_tester.InvalidTestCase{
			Code:   "function read(value: number) { return <number>(<number>\n /* keep */ value); }",
			Output: []string{"function read(value: number) { return (<number>\n /* keep */ value); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}, {MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "function read(value: number) { return <number>(<unknown> /* keep */\nvalue); }",
			Output: []string{"function read(value: number) { return ( /* keep */\nvalue); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "function read(value: number) { return (<number>\nvalue); }",
			Output: []string{"function read(value: number) { return (\nvalue); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "function read(value: number) { return <number><unknown>\n /* keep */ value; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "function* values(value: number) { yield <number>\n /* keep */ value; }",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "declare function value(): number; function read() { return <number>\nvalue() + 1; }",
			Output: []string{"declare function value(): number; function read() { return (\nvalue()) + 1; }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code: "declare function value(): number; function read() { return <number><number>\nvalue(); }",
			Output: []string{
				"declare function value(): number; function read() { return <number>\nvalue(); }",
				"declare function value(): number; function read() { return (\nvalue()); }",
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}, {MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "declare const value: number; function read() { return <unknown>\nvalue as number; }",
			Output: []string{"declare const value: number; function read() { return (\nvalue); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "declare const err: Error; function fail() { throw <Error>\nerr; }",
			Output: []string{"declare const err: Error; function fail() { throw (\nerr); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
		rule_tester.InvalidTestCase{
			Code:   "function* values(value: number) { yield <number>\nvalue; }",
			Output: []string{"function* values(value: number) { yield (\nvalue); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
		},
	)
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeAssertionRule, nil, invalid)
}

func TestNoUnnecessaryTypeAssertionContextualTypeBoundaries(t *testing.T) {
	const declarations = `enum Mode { Auto = 1, Manual = 2 } declare const mode: Mode;`
	var valid []rule_tester.ValidTestCase
	for _, code := range []string{
		`const values = [0].map(() => { return mode as number; }); values.includes(-1);`,
		`declare function infer<T>(callback: () => T): T;
const value = infer(function() { return mode as number; }); value === -1;`,
		`type Model = { mode: number };
declare function useMemo<T>(callback: () => T, deps: readonly unknown[]): T;
const value = useMemo(() => { return { mode } as unknown as Model; }, []); value.mode === -1;`,
		`declare const value: number;
declare function choose(value: Mode): 'mode'; declare function choose(value: number): 'number';
const result: 'mode' = choose(value as any);`,
		`declare const condition: boolean;
declare function choose(value: Mode): 'mode'; declare function choose(value: number): 'number';
const result: 'number' = choose(condition ? mode as number : mode);`,
		`declare function choose(value: () => Mode): 'mode'; declare function choose(value: () => number): 'number';
const result: 'number' = choose(() => { return mode as number; });`,
		`interface Box { data: unknown; write<T>(value: T): asserts this is Box & { data: T } }
declare const box: Box; box.write({ value: mode } as { value: number }); box.data.value === -1;`,
		`declare function tag(parts: TemplateStringsArray, value: Mode): 'mode';
declare function tag(parts: TemplateStringsArray, value: number): 'number';
const result: 'number' = tag` + "`${mode as number}`" + `;`,
		`declare function consume(value: { x: number }): number;
declare function consume(value: { y?: number; x: number }): number;
consume({ x: 1, extra: true } as { x: number });`,
		`declare function consume(value: { x: number }): void;
consume({ x: 1, extra: true } as { x: number });`,
		`declare function consume(value: number | string): void;
consume((mode as number) || mode.toString());`,
		`declare function raw(): any;
declare function consume(value: string): void;
consume(raw() as unknown as string);
function read<T>(): T { return raw() as unknown as T; }`,
		`declare const raw: MissingType;
declare function consume(value: string): void;
consume(raw as unknown as string);`,
	} {
		valid = append(valid, rule_tester.ValidTestCase{Code: declarations + code})
	}
	valid = append(valid, rule_tester.ValidTestCase{
		Code: declarations + `
declare namespace JSX { interface Element {} interface IntrinsicElements {} }
declare function View<T>(props: { value: T; render(value: T): unknown }): JSX.Element;
<View value={mode as number} render={value => value === -1} />;`,
		Tsx: true,
	})
	valid = append(valid, rule_tester.ValidTestCase{
		Code: `declare namespace JSX { interface Element {} interface IntrinsicElements {
probe: { kind: 'a'; a: true } | { kind: 'b'; b: true };
} }
declare const kind: 'a' | 'b'; <probe kind={kind as 'a'} a />;`,
		Tsx: true,
	})
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeAssertionRule, valid, nil)
}

func TestNoUnnecessaryTypeAssertionImportPhaseCalls(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			{Code: `import('./a' as string);`},
			{Code: `import.defer('./a' as string);`},
			{Code: `import.source('./a' as string);`},
			{Code: "import.defer(`./a` as string);"},
			{Code: `import('./a' as unknown as string);`},
			{Code: `import.defer('./a' as unknown as string);`},
			{Code: `import.defer('./a' as any as string);`},
			{Code: `declare const p: './a'; declare function wrap<T>(v: T): T; wrap(import.defer(p as string)); wrap(import.source(p as string));`},
			{Code: `declare const extra: 'x'; import('./a', undefined, extra as string); import.defer('./a', undefined, extra as string); import.source('./a', undefined, extra as string);`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `import(('./plugin' as string));`,
				Output: []string{`import(('./plugin'));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `import.defer(('./plugin' as string));`,
				Output: []string{`import.defer(('./plugin'));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `import.defer(('./plugin') as string);`,
				Output: []string{`import.defer(('./plugin'));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `import('./plugin' as const as string);`,
				Output: []string{`import('./plugin' as const);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `import(('./plugin' as unknown) as string);`,
				Output: []string{`import(('./plugin'));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `import(('./plugin') as unknown as string);`,
				Output: []string{`import(('./plugin'));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `import('./plugin' as const as unknown as string);`,
				Output: []string{`import('./plugin' as const);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const p: './a'; import(p as string);`,
				Output: []string{`declare const p: './a'; import(p);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const p: './a'; import.defer(p as string);`,
				Output: []string{`declare const p: './a'; import.defer(p);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const p: './a'; import.source(p as string);`,
				Output: []string{`declare const p: './a'; import.source(p);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare function fn(x: unknown): void; declare const p: './a'; fn(import.defer(p as string));`,
				Output: []string{`declare function fn(x: unknown): void; declare const p: './a'; fn(import.defer(p));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare function fn(x: unknown): void; declare const p: './a'; fn(import.source(p as string));`,
				Output: []string{`declare function fn(x: unknown): void; declare const p: './a'; fn(import.source(p));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const opts: { with: { type: string } }; import('./a', opts as ImportCallOptions);`,
				Output: []string{`declare const opts: { with: { type: string } }; import('./a', opts);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const opts: { with: { type: string } }; import.defer('./a', opts as ImportCallOptions);`,
				Output: []string{`declare const opts: { with: { type: string } }; import.defer('./a', opts);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare const p: string; import.defer(p as string);`,
				Output: []string{`declare const p: string; import.defer(p);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const p: string; import.source(p as string);`,
				Output: []string{`declare const p: string; import.source(p);`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `import.defer('./a') as Promise<any>;`,
				Output: []string{`import.defer('./a');`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `const s = import.source('./a'); import.source('./a') as typeof s;`,
				Output: []string{`const s = import.source('./a'); import.source('./a');`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare function fn(s: string): string; declare const p: './a'; import.defer(fn(p as string));`,
				Output: []string{`declare function fn(s: string): string; declare const p: './a'; import.defer(fn(p));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `declare function fn(s: string): string; declare const p: './a'; import.source(fn(p as string));`,
				Output: []string{`declare function fn(s: string): string; declare const p: './a'; import.source(fn(p));`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionUsingDeclarations(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			// `const` infers `unique symbol`, so `as symbol` changes the type.
			{Code: `const s = Symbol() as symbol;`},
			// Mutable `let` is not an implicitly narrowed literal declaration.
			{Code: `declare const a: 'a'; let x = a as 'a';`},
			// Fresh literal initializers still fail widening preservation on `using`/`await using`,
			// matching `const` (a later `let y = x` would widen if freshness were retained).
			{Code: `function f() { using x = 'a' as 'a'; }`},
			{Code: `async function f() { await using x = 'a' as 'a'; }`},
		},
		[]rule_tester.InvalidTestCase{
			// Neither `using` nor `await using` infers `unique symbol` (TypeScript's
			// isValidESSymbolDeclaration checks IsVarConst), so `as symbol` is unnecessary.
			{
				Code:   `function f() { using s = Symbol() as symbol; }`,
				Output: []string{`function f() { using s = Symbol(); }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `async function f() { await using s = Symbol() as symbol; }`,
				Output: []string{`async function f() { await using s = Symbol(); }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			// TypeScript's getWidenedLiteralTypeForInitializer checks NodeFlagsConstant, so
			// `const`, `using`, and `await using` all preserve non-fresh literal types.
			{
				Code:   `declare const a: 'a'; function f() { using x = a as 'a'; }`,
				Output: []string{`declare const a: 'a'; function f() { using x = a; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `declare const a: 'a'; async function f() { await using x = a as 'a'; }`,
				Output: []string{`declare const a: 'a'; async function f() { await using x = a; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
		},
	)
}

func TestNoUnnecessaryTypeAssertionNonNullConstrainedGenerics(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnnecessaryTypeAssertionRule,
		[]rule_tester.ValidTestCase{
			// Nullable generic constraints (including `unknown`): actualType is T (non-nullable),
			// constrainedType is nullable, so the non-null assertion is necessary.
			{Code: `function f<T extends unknown>(x: T) { return x!; }`},
			{Code: `function f<T extends unknown>(x: { v: T }) { return x.v!; }`},
			{Code: `function f<T extends unknown>(x: { v: T }) { const y: unknown = x.v!; return y; }`},
			{Code: `function f<T extends string | undefined>(x: T) { return x!; }`},
			{Code: `function f<T extends string | undefined>(x: { v: T }) { return x.v!; }`},
			{Code: `function f<T extends string | null>(x: T) { const y: string = x!; return y; }`},
			// Nullable property whose contextual type misses null.
			{Code: `function f(x: { v: string | null | undefined }) { const y: string | undefined = x.v!; return y; }`},
			// Intersection cast T as T & {} is necessary when T is unconstrained or nullable.
			{Code: `function f<T>(x: T) { return x as T & {}; }`},
			{Code: `function f<T extends string | null>(x: T) { return x as T & {}; }`},
		},
		[]rule_tester.InvalidTestCase{
			// Non-nullable generic constraint on identifier and non-identifier property access.
			{
				Code:   `function f<T extends string>(x: T) { return x!; }`,
				Output: []string{`function f<T extends string>(x: T) { return x; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			{
				Code:   `function f<T extends string>(x: { v: T }) { return x.v!; }`,
				Output: []string{`function f<T extends string>(x: { v: T }) { return x.v; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			// Narrowed generic union inside truthy branch has non-nullable constraint.
			{
				Code:   `function f<T extends string>(x: T | undefined) { if (x) { return x!; } return ''; }`,
				Output: []string{`function f<T extends string>(x: T | undefined) { if (x) { return x; } return ''; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
			// Nullable property and constrained union generic in matching nullable contextual positions.
			{
				Code:   `function f(x: { v: string | undefined }) { const y: string | undefined = x.v!; return y; }`,
				Output: []string{`function f(x: { v: string | undefined }) { const y: string | undefined = x.v; return y; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			{
				Code:   `function f<T extends string | null>(x: T) { const y: string | null = x!; return y; }`,
				Output: []string{`function f<T extends string | null>(x: T) { const y: string | null = x; return y; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "contextuallyUnnecessary"}},
			},
			// Intersection cast T as T & {} is unnecessary when T has a non-nullable constraint.
			{
				Code:   `function f<T extends string>(x: T) { return x as T & {}; }`,
				Output: []string{`function f<T extends string>(x: T) { return x; }`},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssertion"}},
			},
		},
	)
}
