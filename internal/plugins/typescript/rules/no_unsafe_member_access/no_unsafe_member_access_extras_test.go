package no_unsafe_member_access

// cspell:ignore splitted

import (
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

// TestNoUnsafeMemberAccessExtras locks in branches and edge shapes that the
// upstream test suite does not exercise. The 1:1 migrated cases live in
// no_unsafe_member_access_upstream_test.go.
func TestNoUnsafeMemberAccessExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// JSX tag names are JSXMemberExpression nodes in ESTree, not runtime member accesses.
		{
			Code: `declare const Context: any;
const view = <Context.Provider></Context.Provider>;`,
			Tsx: true,
		},
		// Self-closing JSX tags have the same exclusion.
		{
			Code: `declare const Context: any;
const view = <Context.Provider />;`,
			Tsx: true,
		},
		// Every link in nested JSX tag names is excluded.
		{
			Code: `declare const Context: any;
const view = <Context.A.B.C><Context.D.E /></Context.A.B.C>;`,
			Tsx: true,
		},
		// An any-typed intermediate tag component is also excluded.
		{
			Code: `declare const Typed: { Provider: any }; const view = <Typed.Provider.Nested></Typed.Provider.Nested>;`,
			Tsx:  true,
		},
		// Typed JSX components remain valid.
		{
			Code: `declare const Typed: { Provider: (props: {}) => null }; const view = <Typed.Provider />;`,
			Tsx:  true,
		},
		// ---- Real-user: typescript-eslint#3292 ----
		// Nested namespace heritage accesses are excluded at every depth.
		{Code: `
declare namespace XXX {
  namespace WWW {
    interface Temp2 { foo: 'bar' }
  }
}
interface Test2 extends XXX.WWW.Temp2 {}
class Test3 implements XXX.WWW.Temp2 { foo = 'bar' as const }
    `},
		// ---- Real-user: typescript-eslint#2728 ----
		{
			Code:    `declare const event: { detail: any }; const uuid: unknown = event.detail?.uuid;`,
			Options: map[string]any{"allowOptionalChaining": true},
		},

		// Parentheses and non-null assertions preserve an ordinary safe receiver.
		{Code: `
declare const value: { path: string };
((value)).path;
value!.path;
    `},
		// ESTree Literal and UpdateExpression fast paths cover the full literal
		// family even when the updated operand itself is any.
		{Code: `
declare const value: { [key: string]: unknown };
declare let anyValue: any;
value[0];
value['key'];
value['template'];
value[true];
value[false];
value[null];
value[anyValue++];
value[++anyValue];
    `},
		// Spread/rest, empty bodies, and declaration-only shapes are containers,
		// not member-access receiver targets.
		{Code: `
declare const safe: { value: number };
const object = { ...safe, value: safe.value };
const { value, ...rest } = object;
class Empty {}
function empty() {}
    `},
		// No options and an empty options object both retain the upstream default.
		{Code: `declare const safe: { value: number }; safe?.value;`},
		{Code: `declare const safe: { value: number }; safe?.value;`, Options: map[string]any{}},
		// Optional computed access is entirely skipped when allowed, including an
		// unresolved computed key.
		{
			Code:    `declare const safe: { value: number }; declare const key: NotKnown; safe?.[key];`,
			Options: map[string]any{"allowOptionalChaining": true},
		},
		// Deep safe member chains and single/multi-link JSX tags stay valid under
		// lazy recursive-only caching.
		{
			Code: `
declare const root: { a: { b: { c: { d: { e: number } } } } };
root.a.b.c.d.e;
root.a.b?.c.d.e;
`,
			Options: map[string]any{"allowOptionalChaining": true},
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Runtime members before, inside, and after JSX retain their exact diagnostics.
		{
			Code: `declare const Context: any;
Context.before; const view = <Context.Provider prop={Context.inside}>{Context.child}</Context.Provider>; Context.after;`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .before on an `any` value.",
					Line:      2, Column: 9, EndLine: 2, EndColumn: 15,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .inside on an `any` value.",
					Line:      2, Column: 62, EndLine: 2, EndColumn: 68,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .child on an `any` value.",
					Line:      2, Column: 79, EndLine: 2, EndColumn: 84,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .after on an `any` value.",
					Line:      2, Column: 114, EndLine: 2, EndColumn: 119,
				},
			},
		},
		// Computed keys and spread attributes still contain ordinary member expressions.
		{
			Code: `declare const Context: any;
declare const key: any;
declare const safe: { [key: string]: unknown };
const view = <Context.Provider prop={Context.field} keyValue={safe[key]} {...Context.props} />;`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .field on an `any` value.",
					Line:      4, Column: 46, EndLine: 4, EndColumn: 51,
				},
				{
					MessageId: "unsafeComputedMemberAccess",
					Message:   "Computed name [key] resolves to an `any` value.",
					Line:      4, Column: 68, EndLine: 4, EndColumn: 71,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .props on an `any` value.",
					Line:      4, Column: 86, EndLine: 4, EndColumn: 91,
				},
			},
		},
		// Nested JSX in an attribute must not suppress surrounding runtime expressions.
		{
			Code: `declare const Context: any;
const view = <Context.Provider prop={<Context.Inner prop={Context.field} />}>{Context.child}</Context.Provider>;`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .field on an `any` value.",
					Line:      2, Column: 67, EndLine: 2, EndColumn: 72,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .child on an `any` value.",
					Line:      2, Column: 87, EndLine: 2, EndColumn: 92,
				},
			},
		},
		// JSX this tags are excluded without suppressing this expressions in attributes or children.
		{
			Code:     `function render(this: any) { return <this.Provider.Inner prop={this.field}>{this.child}</this.Provider.Inner>; }`,
			Tsx:      true,
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .field on an `any` value.",
					Line:      1, Column: 69, EndLine: 1, EndColumn: 74,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .child on an `any` value.",
					Line:      1, Column: 82, EndLine: 1, EndColumn: 87,
				},
			},
		},
		// Allowed optional links still end suppression at ordinary members and parenthesized boundaries.
		{
			Code: `declare const Context: any;
const view = <Context.Provider prop={Context?.field.inner}>{(Context?.other).field}</Context.Provider>;`,
			Tsx:     true,
			Options: map[string]any{"allowOptionalChaining": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .inner on an `any` value.",
					Line:      2, Column: 53, EndLine: 2, EndColumn: 58,
				},
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .field on an `any` value.",
					Line:      2, Column: 78, EndLine: 2, EndColumn: 83,
				},
			},
		},
		// A line directive suppresses its runtime access, not the following expression.
		{
			Code: `declare const Context: any;
// eslint-disable-next-line test
const view = <Context.Provider prop={Context.field} />;
Context.after;`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .after on an `any` value.",
					Line:      4, Column: 9, EndLine: 4, EndColumn: 14,
				},
			},
		},
		// Block directives around JSX retain their ordinary member-access scope.
		{
			Code: `declare const Context: any;
/* eslint-disable test */
const view = <Context.Provider prop={Context.field} />;
/* eslint-enable test */
Context.after;`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeMemberExpression",
					Message:   "Unsafe member access .after on an `any` value.",
					Line:      5, Column: 9, EndLine: 5, EndColumn: 14,
				},
			},
		},
		// Locks in exact text and selection for all six upstream message IDs.
		{
			Code: `declare const value: any;
value.property;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression",
				Message:   "Unsafe member access .property on an `any` value.",
				Line:      2,
				Column:    7,
				EndLine:   2,
				EndColumn: 15,
			}},
		},
		{
			Code: `declare const value: NotKnown;
value.property;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "errorMemberExpression",
				Message:   "Unsafe member access .property on a type that cannot be resolved.",
				Line:      2,
				Column:    7,
				EndLine:   2,
				EndColumn: 15,
			}},
		},
		{
			Code: `declare const safe: { value: number };
declare const key: any;
safe[key];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeComputedMemberAccess",
				Message:   "Computed name [key] resolves to an `any` value.",
				Line:      3,
				Column:    6,
				EndLine:   3,
				EndColumn: 9,
			}},
		},
		{
			Code: `declare const safe: { value: number };
declare const key: NotKnown;
safe[key];`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "errorComputedMemberAccess",
				Message:   "The type of computed name [key] cannot be resolved.",
				Line:      3,
				Column:    6,
				EndLine:   3,
				EndColumn: 9,
			}},
		},
		{
			Code: `
const value = {
  read() {
    return this.property;
  },
};
      `,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeThisMemberExpression",
				Message:   "Unsafe member access .property on an `any` value. `this` is typed as `any`.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.",
				Line:      4,
				Column:    17,
				EndLine:   4,
				EndColumn: 25,
			}},
		},
		{
			Code: `function read(this: NotKnown) { return this.property; }`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "errorThisMemberExpression",
				Message:   "Unsafe member access .property. The type of `this` cannot be resolved.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.",
				Line:      1,
				Column:    45,
				EndLine:   1,
				EndColumn: 53,
			}},
		},

		// Parentheses are transparent for ordinary member chains.
		{
			Code: `declare const value: any;
((value)).outer;
(value.outer).inner;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 11, EndLine: 2, EndColumn: 16},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 8, EndLine: 3, EndColumn: 13},
			},
		},
		// TypeScript wrappers preserve the checker-provided any type.
		{
			Code: `declare const value: unknown;
(value as any).property;
(value satisfies unknown as any).other;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 16, EndLine: 2, EndColumn: 24},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 34, EndLine: 3, EndColumn: 39},
			},
		},
		// An unsafe inner access reports once and suppresses the rest of the same
		// ordinary member chain.
		{
			Code: `declare const value: any; value.a.b.c;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 1, Column: 33, EndLine: 1, EndColumn: 34,
			}},
		},
		// Calls end member-chain suppression, so the unsafe callee and unsafe call
		// result both report in source order.
		{
			Code: `declare const value: any;
value.method().result;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 7, EndLine: 2, EndColumn: 13},
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 16, EndLine: 2, EndColumn: 22},
			},
		},
		// Explicit false retains the default behavior for optional access.
		{
			Code:    `declare const value: any; value?.property;`,
			Options: map[string]any{"allowOptionalChaining": false},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 1, Column: 34, EndLine: 1, EndColumn: 42,
			}},
		},
		// A parenthesized optional chain is an ESTree ChainExpression boundary:
		// the optional link is allowed, but the following ordinary access is not.
		{
			Code: `declare const value: any;
(value?.property).other;`,
			Options: map[string]any{"allowOptionalChaining": true},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 2, Column: 19, EndLine: 2, EndColumn: 24,
			}},
		},
		// Receiver and computed-key diagnostics are independent and share the
		// ESTree property range.
		{
			Code: `declare const value: any;
declare const key: any;
value[key];`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 7, EndLine: 3, EndColumn: 10},
				{MessageId: "unsafeComputedMemberAccess", Line: 3, Column: 7, EndLine: 3, EndColumn: 10},
			},
		},
		// Class extends is a runtime expression; only class implements and
		// interface heritage are excluded by the upstream selector.
		{
			Code: `declare const unsafeBase: any;
class UnsafeDerived extends unsafeBase.Base {}`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 2, Column: 40, EndLine: 2, EndColumn: 44,
			}},
		},
		// The audit document's rspack shape is aligned under the repository's
		// TypeScript 6 baseline: omitted strictness defaults to enabled, so the
		// logical-and initializer and all three accesses remain any-typed.
		{
			Code: `
interface ParsedResource {
  path: string;
  query: string;
  fragment: string;
}
declare function parseResource(value: string): ParsedResource;
declare const value: any;
const splittedResource = value && parseResource(value);
splittedResource.path;
splittedResource.query;
splittedResource.fragment;
      `,
			TSConfig: "tsconfig.no-explicit-strict.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 10, Column: 18, EndLine: 10, EndColumn: 22},
				{MessageId: "unsafeMemberExpression", Line: 11, Column: 18, EndLine: 11, EndColumn: 23},
				{MessageId: "unsafeMemberExpression", Line: 12, Column: 18, EndLine: 12, EndColumn: 26},
			},
		},
		// typescript-eslint#7037: an in check does not make any safe.
		{
			Code: `declare const anyValue: any;
if ('value' in anyValue) {
  anyValue.value;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 3, Column: 12, EndLine: 3, EndColumn: 17,
			}},
		},
		// With noImplicitThis enabled, upstream deliberately uses the generic
		// member message for an explicit this: any receiver.
		{
			Code:     `function read(this: any) { return this.property; }`,
			TSConfig: "tsconfig.json",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 1, Column: 40, EndLine: 1, EndColumn: 48,
			}},
		},
		// TypeScript 6 also enables noImplicitThis when strict is omitted.
		{
			Code:     `function read(this: any) { return this.property; }`,
			TSConfig: "tsconfig.no-explicit-strict.json",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 1, Column: 40, EndLine: 1, EndColumn: 48,
			}},
		},
		// Disable directives suppress only their covered access.
		{
			Code: `declare const value: any;
// eslint-disable-next-line test
value.first;
value.second;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeMemberExpression", Line: 4, Column: 7, EndLine: 4, EndColumn: 13,
			}},
		},
		// Deep unsafe chains, call-interrupted chains, optional chains, and computed
		// key chains must memoize inner links cleanly and report in exact source order.
		{
			Code: `declare const value: any;
value.a.b.c.d.e.f;
value.a.b().c.d().e.f;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 7, EndLine: 2, EndColumn: 8},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 7, EndLine: 3, EndColumn: 8},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 13, EndLine: 3, EndColumn: 14},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 19, EndLine: 3, EndColumn: 20},
			},
		},
		{
			Code: `declare const value: any;
value.a.b?.c?.d.e.f;
(value.a?.b).c.d;`,
			Options: map[string]any{"allowOptionalChaining": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 7, EndLine: 2, EndColumn: 8},
				{MessageId: "unsafeMemberExpression", Line: 2, Column: 17, EndLine: 2, EndColumn: 18},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 8, EndLine: 3, EndColumn: 9},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 14, EndLine: 3, EndColumn: 15},
			},
		},
		{
			Code: `declare const value: any;
declare const key: any;
value.a[key.x.y].b.c;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 7, EndLine: 3, EndColumn: 8},
				{MessageId: "unsafeComputedMemberAccess", Line: 3, Column: 9, EndLine: 3, EndColumn: 16},
				{MessageId: "unsafeMemberExpression", Line: 3, Column: 13, EndLine: 3, EndColumn: 14},
			},
		},
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.noImplicitThis.json",
		t,
		&NoUnsafeMemberAccessRule,
		valid,
		invalid,
	)
}

func BenchmarkNoUnsafeMemberAccess(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
interface Leaf { value: number; next: { count: number }; }
export function exercise(a: Leaf, b: Leaf): number {
  let sum = 0;
`)
	for range 250 {
		sb.WriteString("  sum += a.value + b.value + a.next.count;\n")
	}
	sb.WriteString("  return sum;\n}\n")

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_unsafe_member_access.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: sb.String()})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)},
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             NoUnsafeMemberAccessRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnsafeMemberAccessRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer:       rule.DiagnosticConsumer{Demand: rule.EditDemandNone, Report: func(rule.RuleDiagnostic) {}},
		}); err != nil {
			b.Fatal(err)
		}
	}
}
