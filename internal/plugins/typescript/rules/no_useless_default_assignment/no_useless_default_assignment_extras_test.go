// TestNoUselessDefaultAssignmentExtras locks in branches and edge shapes
// that the upstream test suite doesn't exercise. Each case carries an inline
// comment pointing at the specific branch / Dimension 4 row / tsgo AST quirk
// it covers, so future refactors can't silently regress them without
// breaking a named lock-in.
package no_useless_default_assignment

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoUselessDefaultAssignmentEditDemand(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, code, message, target, fixed string
	}{
		{"required property", "function f({ value = /* default */ 1 }: { value: number }) {}", "uselessDefaultAssignment", "1", "function f({ value }: { value: number }) {}"},
		{"undefined property", "const { value = /* default */ undefined } = {};", "uselessUndefined", "undefined", "const { value } = {};"},
		{"optional parameter", "function f(value: number | undefined = /* 🌟 */ undefined) {}", "preferOptionalSyntax", "undefined", "function f(value?: number | undefined) {}"},
		{"escaped identifier", `function f(value: number | undefined = \u0075ndefined) {}`, "preferOptionalSyntax", `\u0075ndefined`, "function f(value?: number | undefined) {}"},
		{"parenthesized identifier", "function f(value: number | undefined = (undefined)) {}", "preferOptionalSyntax", "(undefined)", "function f(value?: number | undefined) {}"},
		{"binding parameter", "function f({ value }: { value: number } | undefined = undefined) {}", "preferOptionalSyntax", "undefined", "function f({ value }: { value: number } | undefined) {}"},
		{"line disable", "function f(value = undefined) {} // eslint-disable-line @typescript-eslint/no-useless-default-assignment", "", "", ""},
		{"next-line disable", "// eslint-disable-next-line @typescript-eslint/no-useless-default-assignment\nfunction f(value = undefined) {}", "", "", ""},
		{"block disable", "/* eslint-disable @typescript-eslint/no-useless-default-assignment */\nfunction f(value = undefined) {}", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(c.code, "reporting.ts", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			if sf == nil {
				t.Fatal("missing source file")
			}
			tc, release := p.GetTypeCheckerForFile(context.Background(), sf)
			defer release()
			options := rule_tester.ResolveTestCaseOptions(t, &NoUselessDefaultAssignmentRule, nil)
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var diagnostics []rule.RuleDiagnostic
				ctx := lintprogram.BindContext(rule.RuleContext{
					SourceFile: sf, TypeChecker: tc,
					DisableManager: ruleruntime.NewDisableManager(sf, ruleruntime.NewCommentStore(sf)),
				}, lintprogram.NewFromCompiler(p)).WithDiagnosticConsumer(
					NoUselessDefaultAssignmentRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
						Demand: demand, Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
					})
				listeners := NoUselessDefaultAssignmentRule.Run(ctx, options)
				var visit func(*ast.Node) bool
				visit = func(n *ast.Node) bool {
					if listener := listeners[n.Kind]; listener != nil {
						listener(n)
					}
					n.ForEachChild(visit)
					return false
				}
				visit(sf.AsNode())
				if c.message == "" {
					if len(diagnostics) != 0 {
						t.Fatalf("demand %d: suppressed diagnostics = %v", demand, diagnostics)
					}
					continue
				}
				if len(diagnostics) != 1 || diagnostics[0].Message.Id != c.message {
					t.Fatalf("demand %d: unexpected diagnostics = %v", demand, diagnostics)
				}
				diagnostic := diagnostics[0]
				start := strings.LastIndex(c.code, c.target)
				if start < 0 || diagnostic.Range != core.NewTextRange(start, start+len(c.target)) {
					t.Fatalf("demand %d: unexpected range = %v", demand, diagnostic.Range)
				}
				if diagnostic.Suggestions != nil {
					t.Fatalf("demand %d: unexpected suggestions", demand)
				}
				if demand&rule.EditDemandAutofix == 0 {
					if diagnostic.FixesPtr != nil {
						t.Fatalf("demand %d: unexpected fixes", demand)
					}
					continue
				}
				fixed, _, _ := engine.ApplyRuleFixes(c.code, diagnostics)
				if fixed != c.fixed {
					t.Fatalf("demand %d: fixed = %q, want %q", demand, fixed, c.fixed)
				}
			}
		})
	}
}

func TestNoUselessDefaultAssignmentUndefinedRange(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, source string
		kind         ast.Kind
		start, end   int
	}{
		{"plain", "undefined", ast.KindIdentifier, 0, 9},
		{"trivia", "/* 🌟 */undefined", ast.KindIdentifier, 0, len("/* 🌟 */undefined")},
		{"escaped", `\u0075ndefined`, ast.KindIdentifier, 0, len(`\u0075ndefined`)},
		{"parenthesized", "(undefined)", ast.KindParenthesizedExpression, 0, 11},
		{"empty", "", ast.KindIdentifier, 0, 0},
		{"short range", "undefined", ast.KindIdentifier, 0, 4},
		{"shifted range", "undefined", ast.KindIdentifier, 1, 9},
		{"long range", "undefined", ast.KindIdentifier, 0, 12},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/range.ts", PathKey: "/range.ts"}, c.source, core.ScriptKindTS)
			node := &ast.Node{Kind: c.kind, Loc: core.NewTextRange(c.start, c.end)}
			want := utils.TrimNodeTextRange(sf, node)
			if got := undefinedRange(sf, node); got != want {
				t.Fatalf("range = %v, want scanner range %v", got, want)
			}
		})
	}
}

func TestNoUselessDefaultAssignmentCompilerOptions(t *testing.T) {
	const code = "export const value = 1;"
	const optionalTuple = "function f([value = 1]: [number?]) { return value; }"
	const requiredDefault = "function f({ value = 1 }: { value: number }) { return value; }"
	const withoutDefault = "function f({ value }: { value: number }) { return value; }"
	var valid []rule_tester.ValidTestCase
	var invalid []rule_tester.InvalidTestCase

	for _, config := range []string{
		"tsconfig.default-strictness.json",
		"tsconfig.json",
		"tsconfig.strict-null-checks-only.json",
	} {
		valid = append(valid,
			rule_tester.ValidTestCase{Code: code, TSConfig: config},
			rule_tester.ValidTestCase{Code: optionalTuple, TSConfig: config},
			rule_tester.ValidTestCase{
				Code:     "function f({ value = 1 }: { value?: number }) { return value; }",
				TSConfig: config,
			},
			rule_tester.ValidTestCase{
				Code:     "function f({ value = 1 }: { value: number | undefined }) { return value; }",
				TSConfig: config,
			},
		)
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:     requiredDefault,
			TSConfig: config,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "uselessDefaultAssignment"}},
			Output:   []string{withoutDefault},
		})
	}
	for _, config := range []string{
		"tsconfig.unstrict.json",
		"tsconfig.strict-with-null-checks-off.json",
	} {
		for _, source := range []string{code, optionalTuple} {
			invalid = append(invalid, rule_tester.InvalidTestCase{
				Code:     source,
				TSConfig: config,
				Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "noStrictNullCheck"}},
			})
			valid = append(valid, rule_tester.ValidTestCase{
				Code:     source,
				TSConfig: config,
				Options: map[string]interface{}{
					"allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing": true,
				},
			})
		}
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t,
		&NoUselessDefaultAssignmentRule, valid, invalid)
}

func TestNoUselessDefaultAssignmentTupleDefaults(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t,
		&NoUselessDefaultAssignmentRule,
		[]rule_tester.ValidTestCase{
			{Code: "function f([head, value = 1]: [number, ...number[]]) { return value; }"},
			{Code: "function f([, value = 1]: [...number[], number]) { return value; }"},
			{Code: "function f([value = 1]: [...number[], number | undefined]) { return value; }"},
			{Code: "function f([value = 1]: [...(number | undefined)[], number]) { return value; }"},
			{Code: "function f([head, value = 1]: [number, ...number[], number | undefined]) { return value; }"},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   "function f([value = 1]: [number, ...number[]]) { return value; }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "uselessDefaultAssignment"}},
				Output: []string{"function f([value]: [number, ...number[]]) { return value; }"},
			},
			{
				Code:   "function f([value = 1]: [...number[], number]) { return value; }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "uselessDefaultAssignment"}},
				Output: []string{"function f([value]: [...number[], number]) { return value; }"},
			},
		},
	)
}

func TestNoUselessDefaultAssignmentExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessDefaultAssignmentRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: key forms — numeric-literal key (optional) ----
			// PropertyName as NumericLiteral exercises getStaticPropertyName's
			// KindNumericLiteral arm. Source has `0` defined as optional, so
			// the default IS meaningful.
			{Code: `
declare const obj: { 0?: string };
const { 0: x = 'default' } = obj;
      `},
			// ---- Dimension 4: key forms — symbol-via-computed key ----
			// Symbol-keyed properties don't survive getStaticPropertyName
			// (Symbol() isn't a Literal), so the rule cannot resolve the
			// property and skips silently. Lock in: no false positive.
			{Code: `
declare const sym: unique symbol;
declare const obj: { [sym]: string };
const { [sym]: x = 'default' } = obj;
      `},
			// ---- Dimension 4: declaration forms — setter parameter ----
			// SetAccessor is in isAnonymousFunctionLike but has no contextual
			// type unless implementing an interface; here it has none → skip.
			{Code: `
class C {
  set value(v: string = '') {}
}
      `},
			// ---- Dimension 4: declaration forms — generator parameter ----
			// FunctionExpression with `function*`. No contextual type → skip.
			{Code: `
const gen = function* (a: number = 5) {};
      `},
			// ---- Dimension 4: nested patterns — array inside array (optional) ----
			// Nested ArrayBindingPattern; outer source is a tuple-of-tuple
			// containing `number | undefined`, so the default IS meaningful.
			{Code: `
declare const x: [[number | undefined]];
const [[a = 1]] = x;
      `},
			// ---- Dimension 4: graceful degradation — rest element in pattern ----
			// Rest binding in destructuring; the rest element itself has no
			// initializer so the rule sees nothing. Lock in: doesn't crash.
			{Code: `
declare const arr: number[];
const [first, ...rest] = arr;
      `},
			// ---- Dimension 4: graceful degradation — empty destructuring ----
			{Code: `
const {} = { a: 1 };
const [] = [1];
      `},
			// ---- Dimension 4: graceful degradation — abstract / declare method ----
			// Bodyless members never carry a parameter initializer (TS rejects
			// it syntactically) — exhaustiveness audit, must not crash.
			{Code: `
abstract class C {
  abstract foo(a: string): void;
}
declare class D {
  bar(a: string): void;
}
      `},
			// ---- Real-user: bare arrow with no contextual type ----
			// If contextual type is null, upstream skips early. A standalone
			// arrow assigned to a `const` (no type annotation) has none.
			{Code: `
const f = (a: number = 5) => a;
      `},
			// ---- Real-user: array destructuring from non-tuple Array ----
			// Lock in upstream branch: when sourceType is Array<T>, the
			// destructuring's outer arm requires isTupleType to report; Array
			// is not a tuple, so no diagnostic on outer-level elements.
			{Code: `
declare const arr: Array<string | undefined>;
const [a = 'default'] = arr;
      `},
			// ---- Real-user: optional property in nested destructuring ----
			// `foo?: { bar?: string }` — both layers optional, default IS
			// meaningful at both levels.
			{Code: `
function f({ foo: { bar = '' } = {} }: { foo?: { bar?: string } }) {
  return bar;
}
      `},
			// ---- Locks in: `= void 0` is NOT recognized as `undefined` ----
			// Upstream uses `node.right.type === Identifier && node.right.name
			// === 'undefined'`. `void 0` is a VoidExpression / UnaryExpression
			// — not an Identifier — so the lexical check rejects it. Falls
			// through to the non-undefined arm; source `a?: string` is
			// optional so default IS meaningful → no report.
			{Code: `
function f({ a = void 0 }: { a?: string }) {
  return a;
}
      `},
			// ---- Locks in: `= obj.undefined` is NOT the literal `undefined` ----
			// PropertyAccessExpression, not Identifier. Optional source means
			// default IS meaningful.
			{Code: `
declare const obj: { undefined: string };
function f({ a = obj.undefined }: { a?: string }) {
  return a;
}
      `},
			// ---- Locks in: `= null` is NOT `= undefined` ----
			// `null` is a NullKeyword, not the `undefined` identifier. Source
			// `a?: string | null` admits both null and undefined; default IS
			// meaningful.
			{Code: `
function f({ a = null }: { a?: string | null }) {
  return a;
}
      `},
			// ---- Locks in: `Partial<T>` makes every property optional ----
			// Property `a` becomes `a?: string`; canBeUndefined returns true;
			// no report.
			{Code: `
function f({ a = 'd' }: Partial<{ a: string }>) {
  return a;
}
      `},
			// ---- Locks in: mapped type making properties optional ----
			// User-defined `MakeOptional` produces the same effect as Partial.
			{Code: `
type MakeOptional<T> = { [K in keyof T]?: T[K] };
function f({ a = 'd' }: MakeOptional<{ a: string }>) {
  return a;
}
      `},
			// ---- Locks in: `satisfies` clause on initializer (TS 4.9+) ----
			// SatisfiesExpression wraps the value; not the undefined identifier.
			// Falls through to non-undefined arm; optional source accepts the
			// default.
			{Code: `
function f({ a = ('d' satisfies string) }: { a?: string }) {
  return a;
}
      `},
			// ---- Locks in: catch-clause binding pattern (no source type) ----
			// Catch binding has no VariableDeclaration init in tsgo;
			// getSourceTypeForPattern returns nil → silent skip.
			{Code: `
try {
  throw new Error();
} catch ({ message = 'unknown' }) {
  console.log(message);
}
      `},
			// ---- Real-user: React-style functional component with optional prop ----
			{Code: `
interface CardProps {
  name: string;
  age?: number;
}
const Card = ({ name, age = 0 }: CardProps) => name + age;
      `},
			// ---- Real-user: async function with optional destructured option ----
			{Code: `
async function fetchUrl({ url, retries = 3 }: { url: string; retries?: number }) {
  return url + retries;
}
      `},
			// ---- Real-user: untyped Redux-style reducer (no contextual) ----
			// `const reducer = (...) => ...` has no contextual type on the
			// arrow; upstream skips. State is non-undefined, but without a
			// contextual signature we can't know about the parameter contract.
			{Code: `
type State = { count: number };
type Action = { type: string };
declare const initial: State;
const reducer = (state: State = initial, action: Action): State => state;
      `},
			// ---- Locks in: rest BindingElement does NOT trip the listener ----
			// `...rest` BindingElement has no Initializer (TS rejects rest
			// with default) — listener's `if Initializer == nil return` guards.
			{Code: `
declare const obj: { a: string; b: number; c: boolean };
const { a, ...rest } = obj;
      `},
			// ---- Locks in: array rest element with no default ----
			{Code: `
declare const tuple: [string, number, boolean];
const [first, ...rest] = tuple;
      `},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Locks in IsUndefinedIdentifier paren-stripping for `(undefined)` ----
			// tsgo preserves ParenthesizedExpression while ESTree elides parens
			// at parse time. IsUndefinedIdentifier explicitly skips parens so
			// the lexical check matches upstream's `node.right.type === Identifier`.
			{
				Code: `
function foo({ a = (undefined) }: { a?: string }) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      2,
						Column:    20,
						EndColumn: 31,
					},
				},
				Output: []string{`
function foo({ a }: { a?: string }) {}
      `},
			},
			// ---- Locks in IsUndefinedIdentifier paren-stripping for `((undefined))` ----
			{
				Code: `
function foo({ a = ((undefined)) }: { a?: string }) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      2,
						Column:    20,
						EndColumn: 33,
					},
				},
				Output: []string{`
function foo({ a }: { a?: string }) {}
      `},
			},
			// ---- Locks in: `undefined as any` is NOT recognized as undefined ----
			// tsgo preserves the AsExpression wrapper; IsUndefinedIdentifier
			// strips parens only, so the lexical check fails (matching upstream's
			// `node.right.type === Identifier`). The rule then falls through to
			// the non-undefined arm, which detects the non-optional `a: string`
			// property and reports `uselessDefaultAssignment` instead.
			{
				Code: `
declare const obj: { a: string };
const { a = undefined as any } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    13,
						EndColumn: 29,
					},
				},
				Output: []string{`
declare const obj: { a: string };
const { a } = obj;
      `},
			},
			// ---- Locks in checkAssignmentPattern: BindingElement with renamed key
			// (`{ value: bar = '' }`) and non-optional property ----
			// Exercises getPropertyName picking up be.PropertyName (== 'value')
			// rather than be.Name (== 'bar'), and getTypeOfBindingElementProperty
			// resolving the source via VariableDeclaration init.
			{
				Code: `
declare const obj: { value: string };
const { value: bar = '' } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    22,
						EndColumn: 24,
					},
				},
				Output: []string{`
declare const obj: { value: string };
const { value: bar } = obj;
      `},
			},
			// ---- Locks in upstream getPropertyName(): NumericLiteral key ----
			// Source has `0: string` (non-optional). Property name "0" resolves
			// through getStaticPropertyName's NumericLiteral arm.
			{
				Code: `
declare const obj: { 0: string };
const { 0: x = 'default' } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    16,
						EndColumn: 25,
					},
				},
				Output: []string{`
declare const obj: { 0: string };
const { 0: x } = obj;
      `},
			},
			// ---- Locks in upstream hasPropertyInAllBranches: method-shorthand
			// property counts as "having the property" ----
			// `{ a() {} }` is MethodDeclaration in tsgo; ESLint treats it as
			// Property because `prop.type === Property`. Upstream's branch
			// matches it via getPropertyName(prop.key), so we should report.
			{
				Code: `
const { a = 'baz' } = cond ? { a() {} } : { a: 'bar' };
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    13,
						EndColumn: 18,
					},
				},
				Output: []string{`
const { a } = cond ? { a() {} } : { a: 'bar' };
      `},
			},
			// ---- Locks in upstream hasPropertyInAllBranches: getter shorthand
			// counts as "having the property" ----
			{
				Code: `
const { a = 'baz' } = cond ? { get a() { return 'foo'; } } : { a: 'bar' };
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    13,
						EndColumn: 18,
					},
				},
				Output: []string{`
const { a } = cond ? { get a() { return 'foo'; } } : { a: 'bar' };
      `},
			},
			// ---- Locks in upstream hasPropertyInAllBranches: shorthand
			// property assignment (`{ a }`) counts as the property ----
			{
				Code: `
declare const a: string;
const { a: x = 'baz' } = cond ? { a } : { a: 'bar' };
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    16,
						EndColumn: 21,
					},
				},
				Output: []string{`
declare const a: string;
const { a: x } = cond ? { a } : { a: 'bar' };
      `},
			},
			// ---- Locks in canBeUndefined returning true for `any` parameter
			// with `= undefined` → preferOptionalSyntax ----
			{
				Code: `
function f(a: any = undefined) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "preferOptionalSyntax",
						Line:      2,
						Column:    21,
						EndColumn: 30,
					},
				},
				Output: []string{`
function f(a?: any) {}
      `},
			},
			// ---- Locks in canBeUndefined returning true for `unknown` parameter
			// with `= undefined` → preferOptionalSyntax ----
			{
				Code: `
function f(a: unknown = undefined) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "preferOptionalSyntax",
						Line:      2,
						Column:    25,
						EndColumn: 34,
					},
				},
				Output: []string{`
function f(a?: unknown) {}
      `},
			},
			// ---- Locks in checkAssignmentPattern: parameter with non-undefined
			// type annotation gets `= undefined` → uselessUndefined (NOT
			// preferOptionalSyntax) ----
			// `x: number` cannot be undefined, so the preferOptional arm
			// returns early. The `= undefined` is still useless.
			{
				Code: `
function f(x: number = undefined) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      2,
						Column:    24,
						EndColumn: 33,
					},
				},
				Output: []string{`
function f(x: number) {}
      `},
			},
			// ---- Locks in `this: T` parameter shifting paramIndex ----
			// `this:` lives in funcNode.Parameters() at index 0, but the
			// signature's parameters slice excludes it. getParameterType
			// detects the thisParameter via ast.GetThisParameter and decrements
			// the index, so BindingElement `bar` resolves to its real source.
			{
				Code: `
function f(this: void, { bar = 42 }: { bar: number }) {
  return bar;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    32,
						EndColumn: 34,
					},
				},
				Output: []string{`
function f(this: void, { bar }: { bar: number }) {
  return bar;
}
      `},
			},
			// ---- Locks in: VariableDeclaration init resolves source for
			// shorthand BindingElement → non-optional property reports ----
			{
				Code: `
declare const obj: { foo: string };
const { foo = undefined } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    15,
						EndColumn: 24,
					},
				},
				Output: []string{`
declare const obj: { foo: string };
const { foo } = obj;
      `},
			},
			// ---- Locks in: arrow inside .map gets contextual signature whose
			// parameter is non-optional `number` → useless default ----
			{
				Code: `
[1, 2, 3].map((x = 5) => x + 1);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    20,
						EndColumn: 21,
					},
				},
				Output: []string{`
[1, 2, 3].map((x) => x + 1);
      `},
			},
			// ---- Locks in: tuple element type resolution at non-zero index ----
			{
				Code: `
declare const tuple: [string, number];
const [a, b = 0] = tuple;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    15,
						EndColumn: 16,
					},
				},
				Output: []string{`
declare const tuple: [string, number];
const [a, b] = tuple;
      `},
			},
			// ---- Locks in preferOptionalSyntax when binding `left` is NOT a
			// simple Identifier (only the removeDefault fix runs; no `?`
			// insertion) ----
			// `{ a }` destructuring pattern cannot carry a `?`, so upstream
			// skips the insertion step.
			{
				Code: `
function f({ a }: { a: number } | undefined = undefined) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "preferOptionalSyntax",
						Line:      2,
						Column:    47,
						EndColumn: 56,
					},
				},
				Output: []string{`
function f({ a }: { a: number } | undefined) {}
      `},
			},
			// ---- Locks in three-level nested object destructuring ----
			// Tests recursive getSourceTypeForPattern → BindingElement →
			// ObjectBindingPattern → BindingElement → ObjectBindingPattern →
			// Parameter (chain length 5). Source property `c: string` is
			// non-optional, so the deepest default IS useless.
			{
				Code: `
function f({ a: { b: { c = '' } } }: { a: { b: { c: string } } }) {
  return c;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    28,
						EndColumn: 30,
					},
				},
				Output: []string{`
function f({ a: { b: { c } } }: { a: { b: { c: string } } }) {
  return c;
}
      `},
			},
			// ---- Locks in array-inside-object nested destructuring ----
			// Outer is ObjectBindingPattern, inner is ArrayBindingPattern;
			// getSourceTypeForPattern resolves through ObjectBindingPattern's
			// property `a: [string]` (tuple), then the inner array element type
			// is `string` (non-optional) → useless default.
			{
				Code: `
declare const obj: { a: [string] };
const { a: [x = ''] } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    17,
						EndColumn: 19,
					},
				},
				Output: []string{`
declare const obj: { a: [string] };
const { a: [x] } = obj;
      `},
			},
			// ---- Locks in object-inside-array nested destructuring ----
			// Outer is ArrayBindingPattern (tuple [{ x: string }]), inner is
			// ObjectBindingPattern. Property `x` is non-optional → useless.
			{
				Code: `
declare const tuple: [{ x: string }];
const [{ x = 'd' }] = tuple;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 17,
					},
				},
				Output: []string{`
declare const tuple: [{ x: string }];
const [{ x }] = tuple;
      `},
			},
			// ---- Locks in static class member arrow with contextual type ----
			// Class field arrow that's assigned to a property of a typed
			// interface. The arrow gets the contextual signature from the
			// interface property.
			{
				Code: `
interface I {
  cb: (x: string) => void;
}
const obj: I = {
  cb: (x = 'd') => {},
};
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      6,
						Column:    12,
						EndColumn: 15,
					},
				},
				Output: []string{`
interface I {
  cb: (x: string) => void;
}
const obj: I = {
  cb: (x) => {},
};
      `},
			},
			// ---- Locks in getter/setter destructuring parameter ----
			// SetAccessor parameter with destructuring; the source type comes
			// from the parameter's type annotation. Property `x: string` is
			// non-optional → useless default.
			{
				Code: `
class C {
  set value({ x = '' }: { x: string }) {}
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    19,
						EndColumn: 21,
					},
				},
				Output: []string{`
class C {
  set value({ x }: { x: string }) {}
}
      `},
			},
			// ---- Locks in constructor parameter destructuring with type ----
			{
				Code: `
class C {
  constructor({ x = '' }: { x: string }) {}
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    21,
						EndColumn: 23,
					},
				},
				Output: []string{`
class C {
  constructor({ x }: { x: string }) {}
}
      `},
			},
			// ---- Locks in: `= undefined` on parameter with NO type annotation
			// → uselessUndefined (parameter) ----
			// Param.Type is nil, so the preferOptional arm is skipped. typeLabel
			// returns 'parameter'.
			{
				Code: `
function f(x = undefined) {}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      2,
						Column:    16,
						EndColumn: 25,
					},
				},
				Output: []string{`
function f(x) {}
      `},
			},
			// ---- Locks in: `= undefined` on tuple element ----
			// Array destructuring → typeLabel returns 'property' (matching
			// upstream's `parent === ArrayPattern → 'property'`).
			{
				Code: `
declare const tuple: [string];
const [x = undefined] = tuple;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    12,
						EndColumn: 21,
					},
				},
				Output: []string{`
declare const tuple: [string];
const [x] = tuple;
      `},
			},
			// ---- Locks in: parameter with optional `?` modifier AND default
			// `= undefined` → preferOptionalSyntax with QuestionToken pushing
			// the removeDefault left-end past the `?` ----
			// TypeScript actually disallows `x?: T = U` syntactically (`?` and
			// initializer are mutually exclusive on parameters), so this isn't
			// a real-world case. Test is kept commented for completeness — if
			// TS ever loosens this, the QuestionToken branch in removeDefaultFix
			// is the right path.
			// ---- Locks in: `Required<Partial<{a: string}>>` strips optional ----
			// Partial makes `a` optional, Required strips that back to
			// non-optional. Property type lookup returns `string`; default
			// useless.
			{
				Code: `
function f({ a = 'd' }: Required<Partial<{ a: string }>>) {
  return a;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    18,
						EndColumn: 21,
					},
				},
				Output: []string{`
function f({ a }: Required<Partial<{ a: string }>>) {
  return a;
}
      `},
			},
			// ---- Locks in: intersection type — `a` is non-optional via one
			// constituent ----
			{
				Code: `
function f({ a = 'd' }: { a: string } & { b: number }) {
  return a;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    18,
						EndColumn: 21,
					},
				},
				Output: []string{`
function f({ a }: { a: string } & { b: number }) {
  return a;
}
      `},
			},
			// ---- Locks in: numeric-base normalization on BindingElement key ----
			// tsgo normalizes `0x1` to '1' via utils.NormalizeNumericLiteral,
			// matching the source type's numeric key `1`. Without this
			// normalization the property lookup would miss → silent skip
			// would be wrong.
			{
				Code: `
declare const obj: { 1: string };
const { 0x1: x = 'd' } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    18,
						EndColumn: 21,
					},
				},
				Output: []string{`
declare const obj: { 1: string };
const { 0x1: x } = obj;
      `},
			},
			// ---- Real-user: Redux-style reducer WITH contextual type ----
			// Annotating the const with `Reducer<S, A>` gives the arrow a
			// contextual signature whose `state: S` is non-optional → default
			// useless.
			{
				Code: `
type State = { count: number };
type Action = { type: string };
type Reducer<S, A> = (state: S, action: A) => S;
declare const initial: State;
const reducer: Reducer<State, Action> = (state = initial, action) => state;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      6,
						Column:    50,
						EndColumn: 57,
					},
				},
				Output: []string{`
type State = { count: number };
type Action = { type: string };
type Reducer<S, A> = (state: S, action: A) => S;
declare const initial: State;
const reducer: Reducer<State, Action> = (state, action) => state;
      `},
			},
			// ---- Real-user: `.reduce` callback param with default ----
			// `Array<T>.reduce<U>` callback is `(acc: U, cur: T, idx, arr) => U`.
			// With initial `0` → U is number, acc is non-optional. Default useless.
			{
				Code: `
declare const arr: number[];
const sum = arr.reduce((acc = 0, cur) => acc + cur, 0);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    31,
						EndColumn: 32,
					},
				},
				Output: []string{`
declare const arr: number[];
const sum = arr.reduce((acc, cur) => acc + cur, 0);
      `},
			},
			// ---- Real-user: `.filter` callback element parameter ----
			// `Array<T>.filter` callback element is `T` (non-optional).
			{
				Code: `
[1, 2, 3].filter((x = 0) => x > 0);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    23,
						EndColumn: 24,
					},
				},
				Output: []string{`
[1, 2, 3].filter((x) => x > 0);
      `},
			},
			// ---- Real-user: `.forEach` callback element parameter ----
			{
				Code: `
[1, 2, 3].forEach((x = 0) => console.log(x));
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    24,
						EndColumn: 25,
					},
				},
				Output: []string{`
[1, 2, 3].forEach((x) => console.log(x));
      `},
			},
			// ---- Real-user: curried arrow with outer-type contextual chain ----
			// `Curry = (a) => (b: number) => number`. Inner arrow's contextual
			// signature comes from the outer arrow's return type. Inner `b:
			// number` is non-optional → useless default.
			{
				Code: `
type Curry = (a: number) => (b: number) => number;
const c: Curry = (a) => (b = 5) => a + b;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    30,
						EndColumn: 31,
					},
				},
				Output: []string{`
type Curry = (a: number) => (b: number) => number;
const c: Curry = (a) => (b) => a + b;
      `},
			},
			// ---- Locks in: mixed-default multi-parameter destructuring ----
			// Only the first parameter (non-optional source) reports; the
			// second parameter is independent and has no default.
			{
				Code: `
function f({ a = '' }: { a: string }, { b }: { b: string }) {
  return a + b;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    18,
						EndColumn: 20,
					},
				},
				Output: []string{`
function f({ a }: { a: string }, { b }: { b: string }) {
  return a + b;
}
      `},
			},
			// ---- Locks in: rest binding with a default on a sibling ----
			// `...rest` BindingElement is skipped (no Initializer), but the
			// sibling `a = ''` still reports against the source's non-optional
			// `a: string`. Lock in: rest does NOT mask sibling reports.
			{
				Code: `
declare const obj: { a: string; b: number };
const { a = '', ...rest } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    13,
						EndColumn: 15,
					},
				},
				Output: []string{`
declare const obj: { a: string; b: number };
const { a, ...rest } = obj;
      `},
			},
			// ---- Real-user: string literal key with hyphens (kebab-case) ----
			// PropertyName as StringLiteral with hyphens — getStaticPropertyName
			// returns the raw text; matches source's string-keyed property.
			{
				Code: `
declare const obj: { 'foo-bar': string };
const { 'foo-bar': x = 'd' } = obj;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    24,
						EndColumn: 27,
					},
				},
				Output: []string{`
declare const obj: { 'foo-bar': string };
const { 'foo-bar': x } = obj;
      `},
			},
			// ---- Locks in: generic constraint with property ----
			// T constrained to `{ x: string }`; checker.getPropertyOfType(T,
			// 'x') resolves via constraint → string (non-optional). Lock in
			// that constraint-based property lookup works.
			{
				Code: `
function f<T extends { x: string }>({ x = '' }: T) {
  return x;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    43,
						EndColumn: 45,
					},
				},
				Output: []string{`
function f<T extends { x: string }>({ x }: T) {
  return x;
}
      `},
			},
			// ---- Locks in: type alias source ----
			// type alias dereference → object type → property lookup.
			{
				Code: `
type Opts = { name: string };
function f({ name = '' }: Opts) {
  return name;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    21,
						EndColumn: 23,
					},
				},
				Output: []string{`
type Opts = { name: string };
function f({ name }: Opts) {
  return name;
}
      `},
			},
			// ---- Locks in: class instance type source ----
			// Destructuring an instance of a class — checker resolves the
			// instance type's property `x: string` (non-optional).
			{
				Code: `
class C { x = ''; }
declare const c: C;
const { x = 'd' } = c;
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      4,
						Column:    13,
						EndColumn: 16,
					},
				},
				Output: []string{`
class C { x = ''; }
declare const c: C;
const { x } = c;
      `},
			},
			// ---- Locks in: `= void 0` on a NON-optional source falls through
			// to the non-undefined arm and reports uselessDefaultAssignment ----
			// `void 0` is a UnaryExpression (not the `undefined` Identifier),
			// so the lexical undefined arm rejects it. The non-undefined arm
			// then runs against `a: string` (non-optional) → useless.
			// Verified against upstream `npx eslint`: emits "Default value is
			// useless because the property is not optional" at the same loc.
			{
				Code: `
function f({ a = void 0 }: { a: string }) {
  return a;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    18,
						EndColumn: 24,
					},
				},
				// No autofix output: removing the default would leave `{ a }`
				// without `= void 0`, which is correct, so a fix IS produced.
				Output: []string{`
function f({ a }: { a: string }) {
  return a;
}
      `},
			},
			// ---- Locks in: `= null` on `a: string | null` (NO undefined) ----
			// `string | null` does not include undefined → canBeUndefined
			// returns false → default useless. `null` is a NullKeyword, not
			// the undefined Identifier; lexical arm skips. Verified against
			// upstream.
			{
				Code: `
function f({ a = null }: { a: string | null }) {
  return a;
}
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      2,
						Column:    18,
						EndColumn: 22,
					},
				},
				Output: []string{`
function f({ a }: { a: string | null }) {
  return a;
}
      `},
			},
		},
	)
}

func TestNoUselessDefaultAssignmentVariadicTuplesAndDestructuringAssignments(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessDefaultAssignmentRule,
		[]rule_tester.ValidTestCase{
			// Variadic tuple element `...T` may expand to 0 elements, so index 1 is optional.
			{Code: `
function f<T extends string[]>(x: [...T, number]) {
  const [a, b = 0] = x;
  return [a, b];
}
`},
			// Variadic `...T` whose element type can be undefined makes index 0 potentially undefined too.
			{Code: `
function f<T extends (string | undefined)[]>(x: [...T, number]) {
  const [a = 'x', b = 0] = x;
  return [a, b];
}
`},
			{Code: `
function f<T extends unknown[]>(x: [...T, number]) {
  const [a = 'x', b = 0] = x;
  return [a, b];
}
`},
			{Code: `
function f<T extends string[]>(x: [...T]) {
  const [a = 'x'] = x;
  return a;
}
`},
			{Code: `
function f<T extends string[]>(x: [number, ...T]) {
  const [a, b = 'x'] = x;
  return [a, b];
}
`},
			// Generic variadic spreads (`...T`) can always be instantiated with an intersection
			// subtype (e.g. `[number] & { tag?: string }`), which TypeScript's TupleNormalizer
			// degrades to a 0-length rest array (`tsc --strict` accepts `['key']`).
			{Code: `
function f<T extends number[]>(xs: [string, ...T]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<T extends [number]>(xs: [string, ...T]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<T extends [number, string]>(xs: [string, ...T]) {
  const [, x = 42, y = 'a'] = xs;
  return [x, y];
}
`},
			{Code: `
function f<T extends [number?]>(xs: [string, ...T]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<T extends [number | undefined]>(xs: [string, ...T]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<T extends [number] | [string, boolean]>(xs: [string, ...T]) {
  const [, x = 42, y = true] = xs;
  return [x, y];
}
`},
			{Code: `
function f<T extends [number, string | undefined]>(xs: [string, ...T]) {
  const [, x = 42, y = 'a'] = xs;
  return [x, y];
}
`},
			{Code: `
function f<T extends [number] | number[]>(xs: [string, ...T]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<T extends [string?]>(xs: [...T, number]) {
  const [a = 'x'] = xs;
  return a;
}
`},
			// Required elements sandwiched between two variadic spreads collapse into a single
			// rest element when both spreads instantiate to intersection subtypes (`['key']` compiles).
			{Code: `
function f<T extends [number], U extends [number]>(xs: [string, ...T, boolean, ...U]) {
  const [, x = 42] = xs;
  return x;
}
`},
			// Intersection tuple spreads and double variadic spreads also degrade to rest arrays.
			{Code: `
function f<T extends [number] & { tag?: string }>(xs: [string, ...T]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
type Pair = [number, number] & { tag?: string };
function f<T extends Pair>(xs: [string, ...T]) {
  const [, , x = 42] = xs;
  return x;
}
`},
			{Code: `
type Segment = [number, ...number[], number];
function f<T extends Segment>(xs: [...T, ...T]) {
  const [x = 42, y = 43, z = 44] = xs;
  return [x, y, z];
}
`},
			// Two variadic spreads before a trailing required element guarantee only length 1 (`[true]` compiles).
			{Code: `
function f<A extends [] | [0], B extends [undefined, number, number]>(xs: [...A, ...B, boolean]) {
  const [, , x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<A extends [] | [0], B extends [number, undefined, number]>(xs: [...A, ...B, boolean]) {
  const [, , x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<A extends [] | [0], B extends [undefined] | [number, number]>(xs: [...A, ...B, boolean]) {
  const [, x = 42] = xs;
  return x;
}
`},
			// Trailing required after variadic spread whose element type can be `undefined` stays valid.
			{Code: `
function f<T extends [number, undefined]>(xs: [string, ...T, boolean]) {
  const [, x = 42] = xs;
  return x;
}
`},
			{Code: `
function f<U, T extends [Partial<U>]>(xs: [string, ...T, boolean]) {
  const [, x = {}] = xs;
  return x;
}
`},
			{Code: `
function f<U extends string, T extends [number, U]>(xs: [string, ...T]) {
  const [, , x = 'fallback'] = xs;
  return x;
}
`},
			{Code: `
function f<O extends { a: string }, T extends [number, O['a']]>(xs: [string, ...T]) {
  const [, , x = 'fallback'] = xs;
  return x;
}
`},
			// Concrete tuples with generic / constrained / indexed-access / void / any / unknown elements
			// can evaluate to undefined at runtime and must NOT have defaults stripped.
			{Code: `
function f<U extends string | undefined>(xs: [number, U]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`},
			{Code: `
function f<U>(xs: [number, U]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`},
			{Code: `
function f<O extends { a?: string }>(xs: [number, O['a']]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`},
			{Code: `
function f(xs: [number, void]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`},
			{Code: `
function f(xs: [number, any]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`},
			{Code: `
function f(xs: [number, unknown]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`},
			// Deferred `keyof` mapped types preserve `undefined` when their target can be `undefined`.
			{Code: `
function f<T>(xs: [Partial<T>]) {
  const [a = {}] = xs;
  return a;
}
`},
			{Code: `
function f<T>(xs: [Readonly<T>]) {
  const [a = {}] = xs;
  return a;
}
`},
			{Code: `
function f<T>(xs: [Required<T>]) {
  const [a = {}] = xs;
  return a;
}
`},
			{Code: `
function g<T extends object | undefined>(xs: [Partial<T>]) {
  const [a = {}] = xs;
  return a;
}
`},
			{Code: `
function h<T extends { a?: object }>(xs: [Partial<T['a']>]) {
  const [a = {}] = xs;
  return a;
}
`},
			{Code: `
function k<U, T extends Partial<U>[]>(xs: [...T, number]) {
  const [a = {}] = xs;
  return a;
}
`},
			// Trailing `undefined` IS reachable at index 1 of `[...number[], number, undefined]`
			{Code: `
function f(xs: [...number[], number, undefined]) {
  const [, b = 1] = xs;
  return b;
}
`},
			// Nested destructuring at or past optional, rest, or variadic tuple elements
			// must NOT resolve `tupleArgs[elementIndex]` as a fixed required element.
			{Code: `
function f1(xs: [...[number][], [number?]]) {
  const [[a = 0]] = xs;
  return a;
}
`},
			{Code: `
function f2(xs: [...{ a: number }[], { a?: number }]) {
  const [{ a = 0 }] = xs;
  return a;
}
`},
			{Code: `
function f3(xs: [[number], ...[string][]]) {
  const [, [a = 'x'] = []] = xs;
  return a;
}
`},
			{Code: `
function f4(xs: [{ a: number }, ...{ b: string }[]]) {
  const [, { b = 'x' } = {}] = xs;
  return b;
}
`},
			{Code: `
function f5(xs: [string, ...{ a: number }[], { a?: number }]) {
  const [, { a = 0 }] = xs;
  return a;
}
`},
			{Code: `
function f6<T extends [[string]]>(xs: [[number], ...T]) {
  const [, [a = 'x'] = []] = xs;
  return a;
}
`},
			// Rest bindings (`...[...]` / `...{...}`) represent the tail slice, not a single element.
			{Code: `
type Row = [...number[], number, number, string | undefined];
function f(xs: [string, Row, number?]) {
  const [key, ...[row, limit = 42]] = xs;
  return limit;
}
`},
			{Code: `
function f(xs: [string, { id: number }]) {
  const [key, ...{ 0: item = { id: 0 } }] = xs;
  return item;
}
`},
			// Nested destructuring at index 1 of `[...Item[], Item, Other]` mixes Item and Other.
			{Code: `
type Item = { id: number };
type Other = { name: string };
function f(xs: [...Item[], Item, Other]) {
  const [, { id = 42 }] = xs;
  return id;
}
`},
			// Generic / nullable object property types inside destructuring can evaluate to undefined.
			{Code: `
type Item<U> = { id: U };
function f<U extends number | undefined, T extends Item<U>[]>(xs: [...T, Item<U>]) {
  const [{ id = 42 }] = xs;
  return id;
}
`},
			{Code: `
function f<U extends number | undefined>({ id = 42 }: { id: U }) {
  return id;
}
`},
			{Code: `
function f<U>({ id = 42 }: { id: U }) {
  return id;
}
`},
			// Array/nullable-object element with fallback initializer (`= {}` / `= []`) activates fallback when absent/empty.
			{Code: `
type Group = { id: number }[];
function f<T extends Group[]>(xs: [...T, Group]) {
  const [[{ id = 42 } = {}]] = xs;
  return id;
}
`},
			{Code: `
function f(xs: { id: number }[]) {
  const [{ id = 42 } = {}] = xs;
  return id;
}
`},
			{Code: `
function f(xs: [string][]) {
  const [[a = 'x'] = []] = xs;
  return a;
}
`},
			// Non-destructuring assignments and computed-key / nested RHS assignments are not AssignmentPatterns.
			{Code: `
let a: number | undefined;
const x = (a = undefined);
`},
			{Code: `
let a: any;
let b: any;
({ [a = undefined]: b } = {});
`},
			{Code: `
let a: number | undefined;
let b: number | undefined;
({ a = (b = undefined) } = {});
`},
		},
		[]rule_tester.InvalidTestCase{
			// Index 0 of `[...T, number]` where `T extends string[]` is always `string | number`,
			// while index 1 (`b = 0`) must NOT be reported or stripped.
			{
				Code: `
function f<T extends string[]>(x: [...T, number]) {
  const [a = 'x', b = 0] = x;
  return [a, b];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 17,
					},
				},
				Output: []string{`
function f<T extends string[]>(x: [...T, number]) {
  const [a, b = 0] = x;
  return [a, b];
}
`},
			},
			// Leading and trailing required elements around a non-undefined variadic spread ARE guaranteed
			{
				Code: `
function f<T extends [number]>(xs: [string, ...T, boolean]) {
  const [a = 'x', b = 42, c = true] = xs;
  return [a, b, c];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 17,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    23,
						EndColumn: 25,
					},
				},
				Output: []string{`
function f<T extends [number]>(xs: [string, ...T, boolean]) {
  const [a, b, c = true] = xs;
  return [a, b, c];
}
`},
			},
			{
				Code: `
function f<T extends string[]>(xs: [string, ...T, boolean]) {
  const [a = 'x', b = 'y', c = true] = xs;
  return [a, b, c];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 17,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    23,
						EndColumn: 26,
					},
				},
				Output: []string{`
function f<T extends string[]>(xs: [string, ...T, boolean]) {
  const [a, b, c = true] = xs;
  return [a, b, c];
}
`},
			},
			// Leading required element before a variadic/intersection spread is still guaranteed non-undefined
			{
				Code: `
type Pair = [number, number] & { tag?: string };
function f<T extends Pair>(xs: [string, ...T]) {
  const [x = 'a'] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      4,
						Column:    14,
						EndColumn: 17,
					},
				},
				Output: []string{`
type Pair = [number, number] & { tag?: string };
function f<T extends Pair>(xs: [string, ...T]) {
  const [x] = xs;
  return x;
}
`},
			},
			// Trailing `undefined` is unreachable at index 0 of `[...number[], number, undefined]`
			{
				Code: `
function f(xs: [...number[], number, undefined]) {
  const [a = 1] = xs;
  return a;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 15,
					},
				},
				Output: []string{`
function f(xs: [...number[], number, undefined]) {
  const [a] = xs;
  return a;
}
`},
			},
			// Nested destructuring inside a leading required tuple element still reports
			{
				Code: `
function f(xs: [[number], ...[string][]]) {
  const [[a = 0]] = xs;
  return a;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    15,
						EndColumn: 16,
					},
				},
				Output: []string{`
function f(xs: [[number], ...[string][]]) {
  const [[a]] = xs;
  return a;
}
`},
			},
			// Nested destructuring where every reachable element type at the slot is identical still reports
			{
				Code: `
type Item = { id: number };
function f(xs: [...Item[], Item]) {
  const [{ id = 42 }] = xs;
  return id;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      4,
						Column:    17,
						EndColumn: 19,
					},
				},
				Output: []string{`
type Item = { id: number };
function f(xs: [...Item[], Item]) {
  const [{ id }] = xs;
  return id;
}
`},
			},
			{
				Code: `
function f(xs: [...{ id: number }[], { id: number }]) {
  const [{ id = 42 }] = xs;
  return id;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    17,
						EndColumn: 19,
					},
				},
				Output: []string{`
function f(xs: [...{ id: number }[], { id: number }]) {
  const [{ id }] = xs;
  return id;
}
`},
			},
			{
				Code: `
function f(xs: [...[number][], [number]]) {
  const [[a = 0]] = xs;
  return a;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    15,
						EndColumn: 16,
					},
				},
				Output: []string{`
function f(xs: [...[number][], [number]]) {
  const [[a]] = xs;
  return a;
}
`},
			},
			{
				Code: `
type Item = { id: number };
type Other = { name: string };
function f(xs: [...Item[], Item, Other]) {
  const [{ id = 42 }] = xs;
  return id;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      5,
						Column:    17,
						EndColumn: 19,
					},
				},
				Output: []string{`
type Item = { id: number };
type Other = { name: string };
function f(xs: [...Item[], Item, Other]) {
  const [{ id }] = xs;
  return id;
}
`},
			},
			// Non-nullable generic property inside tuple spread still reports
			{
				Code: `
type Item<U> = { id: U };
function f<U extends number, T extends Item<U>[]>(xs: [...T, Item<U>]) {
  const [{ id = 42 }] = xs;
  return id;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      4,
						Column:    17,
						EndColumn: 19,
					},
				},
				Output: []string{`
type Item<U> = { id: U };
function f<U extends number, T extends Item<U>[]>(xs: [...T, Item<U>]) {
  const [{ id }] = xs;
  return id;
}
`},
			},
			// Non-empty tuple with useless outer fallback still reports both outer and inner defaults
			{
				Code: `
type Item = { id: number };
function f(xs: [...Item[], Item]) {
  const [{ id = 42 } = {}] = xs;
  return id;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      4,
						Column:    24,
						EndColumn: 26,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      4,
						Column:    17,
						EndColumn: 19,
					},
				},
				Output: []string{`
type Item = { id: number };
function f(xs: [...Item[], Item]) {
  const [{ id }] = xs;
  return id;
}
`},
			},
			// Concrete tuples with non-undefined constrained generic and non-optional indexed-access elements still report
			{
				Code: `
function f<U extends string>(xs: [number, U]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    16,
						EndColumn: 26,
					},
				},
				Output: []string{`
function f<U extends string>(xs: [number, U]) {
  const [, x] = xs;
  return x;
}
`},
			},
			{
				Code: `
function f<O extends { a: string }>(xs: [number, O['a']]) {
  const [, x = 'fallback'] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    16,
						EndColumn: 26,
					},
				},
				Output: []string{`
function f<O extends { a: string }>(xs: [number, O['a']]) {
  const [, x] = xs;
  return x;
}
`},
			},
			// Mapped types whose target cannot be `undefined` (object-constrained, concrete, or fixed-key) still report
			{
				Code: `
function f<T extends object>(xs: [Partial<T>]) {
  const [a = {}] = xs;
  return a;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{`
function f<T extends object>(xs: [Partial<T>]) {
  const [a] = xs;
  return a;
}
`},
			},
			{
				Code: `
function f(xs: [Partial<{ a: number }>]) {
  const [a = {}] = xs;
  return a;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{`
function f(xs: [Partial<{ a: number }>]) {
  const [a] = xs;
  return a;
}
`},
			},
			{
				Code: `
function f<T>(xs: [{ [K in 'a']: T }]) {
  const [a = {}] = xs;
  return a;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{`
function f<T>(xs: [{ [K in 'a']: T }]) {
  const [a] = xs;
  return a;
}
`},
			},
			// Destructuring assignment defaults with `= undefined`
			{
				Code: `
let a: number | undefined;
({ a = undefined } = {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    8,
						EndColumn: 17,
					},
				},
				Output: []string{`
let a: number | undefined;
({ a } = {});
`},
			},
			{
				Code: `
let a: number | undefined;
[a = undefined] = [];
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    6,
						EndColumn: 15,
					},
				},
				Output: []string{`
let a: number | undefined;
[a] = [];
`},
			},
			{
				Code: `
let b: number | undefined;
({ a: b = undefined } = {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    11,
						EndColumn: 20,
					},
				},
				Output: []string{`
let b: number | undefined;
({ a: b } = {});
`},
			},
			{
				Code: `
let a: number | undefined;
([{ a = undefined } = undefined] = []);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    23,
						EndColumn: 32,
					},
					{
						MessageId: "uselessUndefined",
						Line:      3,
						Column:    9,
						EndColumn: 18,
					},
				},
				Output: []string{`
let a: number | undefined;
([{ a }] = []);
`},
			},
			{
				Code: `
declare const arr: { a?: number }[];
let a: number | undefined;
for ({ a = undefined } of arr) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      4,
						Column:    12,
						EndColumn: 21,
					},
				},
				Output: []string{`
declare const arr: { a?: number }[];
let a: number | undefined;
for ({ a } of arr) {}
`},
			},
			{
				Code: `
declare const arr: [number?][];
let a: number | undefined;
for ([a = undefined] of arr) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessUndefined",
						Line:      4,
						Column:    11,
						EndColumn: 20,
					},
				},
				Output: []string{`
declare const arr: [number?][];
let a: number | undefined;
for ([a] of arr) {}
`},
			},
		},
	)
}

func buildDiamondMappedTupleCode(layers int, baseConstraint string, withDefault bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "function diamond<\n  T0 extends %s,\n", baseConstraint)
	b.WriteString("  A1 extends Readonly<T0>,\n  B1 extends Readonly<T0>,\n")
	for k := 2; k <= layers; k++ {
		fmt.Fprintf(&b, "  A%d extends Readonly<A%d | B%d>,\n", k, k-1, k-1)
		fmt.Fprintf(&b, "  B%d extends Readonly<A%d | B%d>,\n", k, k-1, k-1)
	}
	fmt.Fprintf(&b, ">(xs: [Readonly<A%d | B%d>]) {\n", layers, layers)
	if withDefault {
		b.WriteString("  const [x = {}] = xs;\n")
	} else {
		b.WriteString("  const [x] = xs;\n")
	}
	b.WriteString("  return x;\n}\n")
	return b.String()
}

func TestNoUselessDefaultAssignmentDiamondTypeMemoization(t *testing.T) {
	const layers = 20
	nonUndefinedCode := buildDiamondMappedTupleCode(layers, "object", true)
	nonUndefinedFixed := buildDiamondMappedTupleCode(layers, "object", false)
	maybeUndefinedCode := buildDiamondMappedTupleCode(layers, "object | undefined", true)
	defaultLine := 2 + 2*layers + 2

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessDefaultAssignmentRule,
		[]rule_tester.ValidTestCase{
			{Code: maybeUndefinedCode},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: nonUndefinedCode,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      defaultLine,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{nonUndefinedFixed},
			},
		},
	)
}

func TestNoUselessDefaultAssignmentSCCAndExpandingTypes(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessDefaultAssignmentRule,
		[]rule_tester.ValidTestCase{
			// Expanding conditional/mapped deferred type must hit the depth cap cleanly instead of hanging.
			{
				Code: `
interface Box<T> { a: T; }
type GrowDeferred<T> = [T] extends [never] ? number : Readonly<GrowDeferred<Box<T> & T>>;
function f<T>(xs: [GrowDeferred<T>]) {
  const [x = 1] = xs;
  return x;
}
`,
			},
			// Depth-capped expanding union with a resolved sibling must stay conservative and avoid false positives.
			{
				Code: `
interface Box<T> { a: T; }
type GrowDeferred<T> = [T] extends [never] ? number : Readonly<GrowDeferred<Box<T> & T>>;
function f<T>(xs: [GrowDeferred<T> | string]) {
  const [x = 1] = xs;
  return x;
}
`,
			},
			// Depth-capped branch paired with an actually undefined sibling must remain valid.
			{
				Code: `
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function f<T, A extends Walk<T>>(xs: [A | undefined]) {
  const [x = {}] = xs;
  return x;
}
`,
			},
			// Skipped expanding intersection constituent warmed for a depth-capped sibling must stay conservative and bounded.
			{
				Code: `
interface Box<T> { a: T; }
type GrowDeferred<T> = [T] extends [never] ? number : Readonly<GrowDeferred<Box<T> & T>>;
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function f<T, A extends Walk<T>>(xs: [A | ({ key: string } & GrowDeferred<T>)]) {
  const [x = {}] = xs;
  return x;
}
`,
			},
			// Large mapped-type union short-circuiting on `undefined` produces zero diagnostics without scanning skipped members.
			{
				Code: `
type Digit = 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9;
type Key = ` + "`${Digit}${Digit}${Digit}${Digit}`" + `;
type Choices = { [K in Key]: Readonly<{ key: K }> }[Key];
function read(xs: [Choices | undefined], fallback: unknown) {
  const [x = fallback] = xs;
  return x;
}
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			// Mutual SCC whose anchor resolves non-undefined via intersection must invalidate tentative true entries.
			{
				Code: `
function f<A extends Readonly<B> & { tag: 1 }, B extends Readonly<A>>(both: { p: A | B }) {
  const { p = { tag: 1 } as any } = both;
  return p;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    15,
						EndColumn: 32,
					},
				},
				Output: []string{`
function f<A extends Readonly<B> & { tag: 1 }, B extends Readonly<A>>(both: { p: A | B }) {
  const { p } = both;
  return p;
}
`},
			},
			// Self-referential cycle resolving non-undefined via intersection must not poison sibling U extends Readonly<T>.
			{
				Code: `
function f<T extends Readonly<T> & { ok: true }, U extends Readonly<T>>(xs: [T | U]) {
  const [x = { ok: true } as any] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      3,
						Column:    14,
						EndColumn: 33,
					},
				},
				Output: []string{`
function f<T extends Readonly<T> & { ok: true }, U extends Readonly<T>>(xs: [T | U]) {
  const [x] = xs;
  return x;
}
`},
			},
			// Depth-capped cycle anchor in a deep branch must roll back tentative true entries
			// so a shallower query of cycle member B still proves non-undefined in both intersection and union forms.
			{
				Code: buildDepthCappedCycleAnchorCode("D0 & B", true),
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      38,
						Column:    14,
						EndColumn: 31,
					},
				},
				Output: []string{buildDepthCappedCycleAnchorCode("D0 & B", false)},
			},
			{
				Code: buildDepthCappedCycleAnchorCode("(D0 & { ok: true }) | B", true),
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      38,
						Column:    14,
						EndColumn: 31,
					},
				},
				Output: []string{buildDepthCappedCycleAnchorCode("(D0 & { ok: true }) | B", false)},
			},
			// Union order independence when one member hits the depth cap and another member resolves the shared tail.
			{
				Code: `
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function first<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | M]) {
  const [x = {}] = xs;
  return x;
}

function second<T, Z extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [Z | M]) {
  const [x = {}] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      7,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      12,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{`
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function first<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | M]) {
  const [x] = xs;
  return x;
}

function second<T, Z extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [Z | M]) {
  const [x] = xs;
  return x;
}
`},
			},
			// Multi-step union chain and intersection order independence across depth-capped branches.
			{
				Code: `
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function chain<T, A extends Walk<T>, B extends Walk<T, [0, 0]>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | B | M]) {
  const [x = {}] = xs;
  return x;
}

function interFirst<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A & (M | undefined)]) {
  const [x = {}] = xs;
  return x;
}

function interSecond<T, Z extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [Z & (M | undefined)]) {
  const [x = {}] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      7,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      12,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      17,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{`
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function chain<T, A extends Walk<T>, B extends Walk<T, [0, 0]>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | B | M]) {
  const [x] = xs;
  return x;
}

function interFirst<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A & (M | undefined)]) {
  const [x] = xs;
  return x;
}

function interSecond<T, Z extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [Z & (M | undefined)]) {
  const [x] = xs;
  return x;
}
`},
			},
			// Short-circuited intersection/union siblings must still warm shared tails for depth-capped branches regardless of constituent order.
			{
				Code: `
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function first<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | (M & { key: string })]) {
  const [x = {}] = xs;
  return x;
}

function second<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | ({ key: string } & M)]) {
  const [x = {}] = xs;
  return x;
}

function third<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [({ key: string } & M) | A]) {
  const [x = {}] = xs;
  return x;
}

function indirect<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>, S extends { key: string } & M>(xs: [A | S]) {
  const [x = {}] = xs;
  return x;
}

function interShortCircuitUnion<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A & (T | M)]) {
  const [x = {}] = xs;
  return x;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "uselessDefaultAssignment",
						Line:      7,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      12,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      17,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      22,
						Column:    14,
						EndColumn: 16,
					},
					{
						MessageId: "uselessDefaultAssignment",
						Line:      27,
						Column:    14,
						EndColumn: 16,
					},
				},
				Output: []string{`
type Walk<T, N extends 0[] = []> =
  N['length'] extends 22 ? object :
  [T] extends [never] ? number : Readonly<Walk<T, [...N, 0]>>;

function first<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | (M & { key: string })]) {
  const [x] = xs;
  return x;
}

function second<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A | ({ key: string } & M)]) {
  const [x] = xs;
  return x;
}

function third<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [({ key: string } & M) | A]) {
  const [x] = xs;
  return x;
}

function indirect<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>, S extends { key: string } & M>(xs: [A | S]) {
  const [x] = xs;
  return x;
}

function interShortCircuitUnion<T, A extends Walk<T>, M extends Walk<T, [0, 0, 0, 0]>>(xs: [A & (T | M)]) {
  const [x] = xs;
  return x;
}
`},
			},
		},
	)
}

func buildDepthCappedCycleAnchorCode(paramType string, withDefault bool) string {
	var b strings.Builder
	b.WriteString("function depthCappedCycle<\n")
	for i := range 28 {
		fmt.Fprintf(&b, "  D%d extends Readonly<D%d>,\n", i, i+1)
	}
	b.WriteString("  D28 extends A,\n")
	b.WriteString("  A extends Readonly<B> & C0,\n")
	b.WriteString("  B extends Readonly<A>,\n")
	b.WriteString("  C0 extends Readonly<C1>,\n")
	b.WriteString("  C1 extends Readonly<C2>,\n")
	b.WriteString("  C2 extends Readonly<C3>,\n")
	b.WriteString("  C3 extends { tag: 1 },\n")
	fmt.Fprintf(&b, ">(xs: [%s]) {\n", paramType)
	if withDefault {
		b.WriteString("  const [x = { tag: 1 } as any] = xs;\n")
	} else {
		b.WriteString("  const [x] = xs;\n")
	}
	b.WriteString("  return x;\n}\n")
	return b.String()
}

func TestNoUselessDefaultAssignmentLargeUnionNoSkippedAllocation(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "large_union_short_circuit.ts")
	code := `
type Digit = 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9;
type Key = ` + "`${Digit}${Digit}${Digit}${Digit}`" + `;
type Choices = { [K in Key]: Readonly<{ key: K }> }[Key];
function readTop(xs: [Choices | undefined], fallback: unknown) {
  const [x = fallback] = xs;
  return x;
}
function readNested<T extends Choices | undefined>(xs: [T], fallback: unknown) {
  const [x = fallback] = xs;
  return x;
}
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sf == nil {
		t.Fatal("missing source file")
	}
	tc, done := prog.GetTypeChecker(t.Context())
	defer done()

	params := map[string]*ast.Node{}
	var walk func(node *ast.Node)
	walk = func(node *ast.Node) {
		if ast.IsFunctionDeclaration(node) && node.Name() != nil && len(node.Parameters()) > 0 {
			params[node.Name().Text()] = node.Parameters()[0]
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sf.AsNode())

	getTupleSlot0 := func(t *testing.T, fnName string) *checker.Type {
		t.Helper()
		param := params[fnName]
		if param == nil {
			t.Fatalf("missing parameter for %s", fnName)
		}
		tupleType := tc.GetTypeAtLocation(param)
		if !checker.IsTupleType(tupleType) {
			t.Fatalf("%s: expected tuple type, got %s", fnName, tc.TypeToString(tupleType))
		}
		args := checker.Checker_getTypeArguments(tc, tupleType)
		if len(args) != 1 || args[0] == nil {
			t.Fatalf("%s: expected 1 tuple type argument, got %d", fnName, len(args))
		}
		return args[0]
	}

	t.Run("top-level resolved union records zero skipped batches", func(t *testing.T) {
		elemType := getTupleSlot0(t, "readTop")
		memo := &undefinedCheckMemo{
			states: make(map[*checker.Type]undefinedCheckState),
		}
		if !typeCanBeUndefined(tc, elemType, memo) {
			t.Fatal("expected Choices | undefined to report canBeUndefined=true")
		}
		if memo.steps != 1 {
			t.Fatalf("expected minimal 1 step on top-level union short-circuit, got %d", memo.steps)
		}
		if len(memo.skipped) != 0 || cap(memo.skipped) != 0 {
			t.Fatalf("expected 0 skipped allocations at top level, got len=%d cap=%d", len(memo.skipped), cap(memo.skipped))
		}
	})

	t.Run("nested resolved union stores single O(1) batch without scanning members", func(t *testing.T) {
		elemType := getTupleSlot0(t, "readNested")
		memo := &undefinedCheckMemo{
			states: make(map[*checker.Type]undefinedCheckState),
		}
		if !typeCanBeUndefined(tc, elemType, memo) {
			t.Fatal("expected T extends Choices | undefined to report canBeUndefined=true")
		}
		if memo.steps != 2 {
			t.Fatalf("expected minimal 2 steps on nested union short-circuit, got %d", memo.steps)
		}
		if len(memo.skipped) != 1 {
			t.Fatalf("expected 1 O(1) skipped batch for nested union, got %d", len(memo.skipped))
		}
		if memo.skipped[0].depth != 2 {
			t.Fatalf("expected skipped batch depth=2, got %d", memo.skipped[0].depth)
		}
		if len(memo.skipped[0].parts) != 10000 {
			t.Fatalf("expected skipped batch to hold unvisited 10,000-element tail slice, got %d", len(memo.skipped[0].parts))
		}
	})
}
