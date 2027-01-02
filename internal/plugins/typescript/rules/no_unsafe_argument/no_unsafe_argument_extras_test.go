// TestNoUnsafeArgumentExtras locks in branches and edge shapes that the
// upstream suite in no_unsafe_argument_upstream_test.go does not exercise.
// Each case identifies the upstream branch, universal edge shape, or real-user
// regression it protects.
package no_unsafe_argument

// cspell:ignore Newable

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func runNoUnsafeArgumentLenientProgram(
	t *testing.T,
	entryFileName string,
	files map[string]string,
) []rule.RuleDiagnostic {
	t.Helper()

	root := fixtures.GetRootDir()
	overlays := make(map[string]string, len(files))
	rootNames := make([]string, 0, len(files))
	for fileName, code := range files {
		filePath := tspath.ResolvePath(root.Dir, fileName)
		overlays[filePath] = code
		rootNames = append(rootNames, filePath)
	}
	fs := hostfs.NewOverlayVFS(root.FS, overlays)
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{},
		rootNames,
		host,
	)
	if err != nil {
		t.Fatalf("create lenient program: %v", err)
	}
	entryPath := tspath.ResolvePath(root.Dir, entryFileName)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
	if sourceFile == nil {
		t.Fatalf("lenient program did not contain %s", entryFileName)
	}

	var diagnostics []rule.RuleDiagnostic
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             NoUnsafeArgumentRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnsafeArgumentRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	if err != nil {
		t.Fatalf("run linter: %v", err)
	}
	return diagnostics
}

func TestNoUnsafeArgumentTypeScriptVersionBoundary(t *testing.T) {
	t.Parallel()
	// ---- Real-user: rspack packages/rspack/src/config/defaults.ts ----
	// TypeScript 5.9 types tty as boolean, while TypeScript 6 and typescript-go
	// 7 type it as any. The rule follows its checker, matching the current
	// supported upstream combination by reporting the argument.

	const fileName = "file.ts"
	const code = `
import type { InfrastructureLogging } from './no_unsafe_argument_types';

declare const infrastructureLogging: InfrastructureLogging;
declare const process: { env: { TERM?: string } };

const tty =
  (infrastructureLogging as any).stream?.isTTY &&
  process.env.TERM !== 'dumb';

declare function setDefault<T, P extends keyof T>(
  object: T,
  property: P,
  value: T[P],
): void;
setDefault(infrastructureLogging, 'colors', tty);
`
	const typesCode = `
export type InfrastructureLogging = {
  colors?: boolean;
  stream?: { isTTY?: boolean };
};
`

	diagnostics := runNoUnsafeArgumentLenientProgram(t, fileName, map[string]string{
		fileName:                      code,
		"no_unsafe_argument_types.ts": typesCode,
	})
	if len(diagnostics) != 1 {
		t.Fatalf("expected one logical-AND diagnostic, got %#v", diagnostics)
	}
	diagnostic := diagnostics[0]
	if diagnostic.Message.Id != "unsafeArgument" ||
		diagnostic.Message.Description != "Unsafe argument of type `any` assigned to a parameter of type `boolean | undefined`." {
		t.Fatalf("unexpected logical-AND diagnostic: %#v", diagnostic)
	}
	if got := code[diagnostic.Range.Pos():diagnostic.Range.End()]; got != "tty" {
		t.Fatalf("logical-AND diagnostic range covers %q, want tty", got)
	}
}

func TestNoUnsafeArgumentES5ArrayConstraintSpread(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.es5.json",
		t,
		&NoUnsafeArgumentRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `
declare function acceptStrings(...values: string[]): void;

function forward<T extends readonly any[]>(values: T): void {
  acceptStrings(...values);
}
`,
			},
			{
				// Upstream skips array unions even when only ES5 libs are loaded.
				Code: `
declare function acceptStrings(...values: string[]): void;
declare const values: string[] | any[];

acceptStrings(...values);
`,
			},
			{
				// A generic array-union constraint does not make the spread an any[].
				Code: `
declare function acceptStrings(...values: string[]): void;

function forward<T extends string[] | any[]>(values: T): void {
  acceptStrings(...values);
}
`,
			},
		},
		nil,
	)
}

func TestNoUnsafeArgumentLogicalExpressionBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnsafeArgumentRule,
		[]rule_tester.ValidTestCase{
			{
				// Locks in the non-strict checker type for a simple unannotated const.
				TSConfig: "tsconfig.unstrict.json",
				Code: `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;
const value = anyValue && true;
acceptBoolean(value);
`,
			},
			{
				// ---- Dimension 4: direct, nested, aliased, property, and return shapes ----
				TSConfig: "tsconfig.unstrict.json",
				Code: `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;

acceptBoolean(anyValue && true);
acceptBoolean((anyValue && true));
acceptBoolean(anyValue && anyValue && true);
acceptBoolean((anyValue && true) || false);

let letValue = anyValue && true;
var varValue = anyValue && true;
const alias = letValue;
const objectValue = { value: anyValue && true };
function getValue() { return anyValue && true; }

acceptBoolean(letValue);
acceptBoolean(varValue);
acceptBoolean(alias);
acceptBoolean(objectValue.value);
acceptBoolean(getValue());
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				// strictNullChecks keeps `any && boolean` unsafe upstream.
				Code: `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;
const value = anyValue && true;
acceptBoolean(value);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      5,
					Column:    15,
					EndColumn: 20,
				}},
			},
			{
				// An explicit any annotation remains authoritative.
				TSConfig: "tsconfig.unstrict.json",
				Code: `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;
const value: any = anyValue && true;
acceptBoolean(value);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      5,
					Column:    15,
					EndColumn: 20,
				}},
			},
			{
				// An any-typed right operand remains unsafe.
				TSConfig: "tsconfig.unstrict.json",
				Code: `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;
const value = true && anyValue;
acceptBoolean(value);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      5,
					Column:    15,
					EndColumn: 20,
				}},
			},
			{
				// An error-typed right operand retains upstream's error diagnostic.
				TSConfig: "tsconfig.unstrict.json",
				Code: `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;
const value = anyValue && missingName;
acceptBoolean(value);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type error typed assigned to a parameter of type `boolean`.",
					Line:      5,
					Column:    15,
					EndLine:   5,
					EndColumn: 20,
				}},
			},
		},
	)
}

func TestNoUnsafeArgumentLogicalAndMutableFlow(t *testing.T) {
	// A later write makes the flow type any. Run this in an isolated Program:
	// RuleTester batches virtual files, which changes this no-strict flow type.
	const fileName = "no_unsafe_argument_mutable_flow.ts"
	const code = `
declare function acceptBoolean(value: boolean): void;
declare const anyValue: any;
let value = anyValue && true;
value = anyValue;
acceptBoolean(value);
`
	diagnostics := runNoUnsafeArgumentLenientProgram(t, fileName, map[string]string{
		fileName: code,
	})
	if len(diagnostics) != 1 {
		t.Fatalf("expected one unsafe mutable-flow diagnostic, got %#v", diagnostics)
	}
	diagnostic := diagnostics[0]
	if diagnostic.Message.Id != "unsafeArgument" ||
		diagnostic.Message.Description != "Unsafe argument of type `any` assigned to a parameter of type `boolean`." {
		t.Fatalf("unexpected mutable-flow diagnostic: %#v", diagnostic)
	}
	if got := code[diagnostic.Range.Pos():diagnostic.Range.End()]; got != "value" {
		t.Fatalf("mutable-flow diagnostic range covers %q, want value", got)
	}
}

func TestNoUnsafeArgumentExtras(t *testing.T) {
	// N/A Dimension 4 access/key forms: the rule does not inspect member keys.
	// N/A Dimension 4 autofix boundaries: the rule has no fixes or suggestions.
	// N/A Dimension 4 scope boundaries: every listener is node-local.
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUnsafeArgumentRule,
		[]rule_tester.ValidTestCase{
			{
				// import() and import.defer() produce ESTree ImportExpression (not
				// CallExpression) in upstream @typescript-eslint/typescript-estree
				// (8.68.0+); import.source() is rslint coverage for tsgo (rejected
				// syntactically by parser 8.68.0). None should query callee types.
				Code: `
declare const p: string;
void import(p);
void import.defer(p);
void import.source(p);
`,
			},
			{
				// Upstream skips ImportExpression for import() and import.defer() even
				// when the specifier or options are any; import.source() is rslint
				// coverage for tsgo.
				Code: `
declare const a: any;
void import(a);
void import.defer(a);
void import.source(a);
void import('./a', a);
void import.defer('./a', a);
void import.source('./a', a);
`,
			},
			{
				// Upstream skips non-tuple iterables, including Set<any>.
				Code: `
declare function acceptStrings(...values: string[]): void;
declare const values: Set<any>;
acceptStrings(...values);
`,
			},
			{
				// An Iterable<any> constraint is not itself an any-typed spread.
				Code: `
declare function acceptStrings(...values: string[]): void;
function forward<T extends Iterable<any>>(values: T): void {
  acceptStrings(...values);
}
`,
			},
			{
				// An array constraint is not itself an any[] spread.
				Code: `
declare function acceptStrings(...values: string[]): void;
function forward<T extends readonly any[]>(values: T): void {
  acceptStrings(...values);
}
`,
			},
			{
				// Upstream does not compare generic element types of non-tuple array spreads.
				Code: `
declare function acceptSets(...values: Set<string>[]): void;
declare const values: Set<any>[];
acceptSets(...values);
`,
			},
			{
				// Parameters<T> is a conditional type, not a concrete tuple or any[].
				// Checking its iterable yield type creates an extra diagnostic.
				Code: `
declare function acceptStrings(...values: string[]): void;
function forward<T extends (...values: any[]) => void>(...values: Parameters<T>) {
  acceptStrings(...values);
}
`,
			},
			{
				// Mirrors the generic method wrapper from sidebar-operate-model.ts.
				Code: `
class Model {
  add(value: string): void {}
  remove(value: number): void {}
  withLoading<T extends this['add'] | this['remove']>(operateFn: T) {
    return async (...args: Parameters<T>) => {
      await operateFn.call(this, ...args);
    };
  }
}
`,
			},
			{
				// Tuple unions and type parameters are not concrete tuple spreads.
				Code: `
declare function acceptStrings(...values: string[]): void;
declare const values: [any] | [string, any];
acceptStrings(...values);
function forward<T extends [any]>(values: T): void {
  acceptStrings(...values);
}
`,
			},
			{
				// NewExpression shares the same iterable-spread boundary as calls.
				Code: `
declare class Box { constructor(...values: string[]); }
declare const values: Set<any>;
new Box(...values);
function forward<T extends readonly any[]>(values: T): void {
  new Box(...values);
}
`,
			},
			{
				// ---- Real-user: typescript-eslint#10415 generic-constraint false negative ----
				// This is a known upstream false negative; parity means not reporting it.
				Code: `
declare const constrained: <T extends number>(value: T) => void;
constrained(1 as any);
`,
			},
			{
				// ---- Real-user: typescript-eslint#11801 nested object any enhancement ----
				// Upstream currently checks generic type arguments, not object properties.
				Code: `
declare const fromLibrary: { value: any };
declare function acceptObject(value: { value: number }): void;
acceptObject(fromLibrary);
`,
			},
			{
				// ---- Real-user: typescript-eslint#5014 recursive types must not recurse forever ----
				Code: `
type RecursiveArray = Array<RecursiveArray>;
declare const values: RecursiveArray;
declare function identity<T>(value: T): T;
identity(values);
`,
			},
			{
				// A safe non-tuple iterable is ignored, like any other iterable.
				Code: `
declare function acceptStrings(...values: string[]): void;
declare const values: Set<string>;
acceptStrings(...values);
`,
			},
			{
				// Generic iterable spreads are ignored without resolving their constraints.
				Code: `
declare function acceptStrings(...values: string[]): void;
function forward<T extends Iterable<string>>(values: T): void {
  acceptStrings(...values);
}
forward(new Set<string>());
`,
			},
			{
				// Ignoring an iterable does not depend on the receiver type.
				Code: `
declare function acceptAnything(...values: any[]): void;
declare const values: Set<any>;
acceptAnything(...values);
`,
			},
			{
				// String spreads are ignored along with other non-tuple iterables.
				Code: `
declare function acceptStrings(...values: string[]): void;
acceptStrings(...'safe');
`,
			},
			{
				// Locks in FunctionSignature's generic rest-type branch.
				Code: `
declare function genericRest<T extends string[]>(...values: T): void;
genericRest('safe', 1 as any);
`,
			},
			{
				// ---- Dimension 4: parenthesized new Map() keeps upstream's safe special case ----
				Code: `
declare function acceptsMap(value: Map<string, string>): void;
acceptsMap((new Map()));
acceptsMap(((new Map())));
`,
			},
			{
				// ---- Dimension 4: empty arguments degrade gracefully ----
				Code: `
declare function optional(value?: number): void;
optional();
`,
			},
			{
				// Lazy signature fast path: safe literals, safe TypeReferences,
				// fewer args than parameters, empty tuple rest, and any-typed callees.
				Code: `
declare function manyParams(
  a: number,
  b?: string,
  c?: boolean,
  d?: null,
  ...rest: Set<string>[]
): void;
manyParams(1);
manyParams(1, 'ok', true, null, new Set<string>());
manyParams(1, ` + "`plain`" + `, false, null);

declare function emptyTupleRest(...args: []): void;
emptyTupleRest(1 as any);

declare function fixedOnly(a: string, b: number): void;
declare const varTuple: [string, ...string[]];
fixedOnly(...varTuple, 1 as any);

declare const anyFn: any;
anyFn(1, 1 as any, new Set<any>(), ...(1 as any), ...([] as any[]), ...([1 as any] as const));
anyFn(...(1 as any));
anyFn(...([] as any[]));
anyFn('safe', ...(1 as any));
anyFn('safe', ...([] as any[]));
anyFn('safe', ...(['ok', 1 as any] as [string, any]));
new anyFn(...([] as any[]), 1 as any);
anyFn` + "`${'safe'}${1 as any}`" + `;

declare function acceptReadonly(x: ReadonlyArray<string>): void;
declare const anyArr: any[];
acceptReadonly(anyArr);

declare const logger: any;
logger({ a: 1, b: 'ok' });
logger('msg', { a: 1 });
logger(...[{ a: 1 }]);
`,
			},
			{
				// Deferred recursive conditional types passed to `unknown` or an identical
				// receiver must not eagerly expand type arguments.
				Code: `
interface Link {
  value: Link;
}
type Value<T> = T extends { value: infer V } ? Value<V> : T;
type Box<T> = [Value<T>];
interface Envelope<T> {
  payload: T;
}
declare const box: Box<Link>;
declare const packet: Envelope<Box<Link>>;
declare function collect(x: unknown): void;
declare function takeBox(x: Box<Link>): void;

collect(box);
collect(packet);
takeBox(box);
`,
			},
			{
				// Expansive deferred recursive generics must stay bounded without overflowing
				// recursion/instantiation limits across unknown, any[], any-callee, and matching params.
				Code: `
type Inf<T> = [Inf<[T]>];
type Tree<T> = [Tree<[T]>, Tree<[T]>];
declare const x: Inf<string>;
declare const tree: Tree<string>;
declare function sink(v: unknown): void;
declare function acceptAnyRest(...args: any[]): void;
declare const anyFn: any;
declare function takeInf(x: Inf<string>): void;
declare function takeTree(x: Tree<string>): void;

sink(x);
sink(tree);
console.log(x, tree);
acceptAnyRest(x, tree);
anyFn(x);
anyFn(tree);
takeInf(x);
takeTree(tree);
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				// Skipping an outer phase-import call must still check nested calls in its arguments.
				Code: `
declare function fn(path: string): string;
declare const a: any;
void import.defer(fn(a));
void import.source(fn(a));
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
						Line:      4,
						Column:    22,
						EndLine:   4,
						EndColumn: 23,
					},
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
						Line:      5,
						Column:    23,
						EndLine:   5,
						EndColumn: 24,
					},
				},
			},
			{
				// Skipping an iterable must not consume the parameter for a later argument.
				Code: `
declare function acceptValues(first: string, second: number): void;
declare const values: Set<any>;
acceptValues(...values, 1 as any);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      4,
					Column:    25,
					EndLine:   4,
					EndColumn: 33,
				}},
			},
			{
				// Only concrete tuples advance the cursor when an iterable is between them.
				Code: `
declare function acceptValues(first: number, second: string, third: boolean): void;
declare const values: Set<any>;
acceptValues(...[1] as [number], ...values, ...[1 as any] as [any]);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeTupleSpread",
					Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `string`.",
					Line:      4,
					Column:    45,
					EndLine:   4,
					EndColumn: 67,
				}},
			},
			{
				// A concrete readonly any[] must still take the unsafe-array branch.
				Code: `
declare function acceptStrings(...values: string[]): void;
declare const values: readonly any[];
acceptStrings(...values);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArraySpread",
					Message:   "Unsafe spread of an `readonly any[]` array type.",
					Line:      4,
					Column:    15,
					EndLine:   4,
					EndColumn: 24,
				}},
			},
			{
				// Locks in upstream FunctionSignature.create(): classify a generic rest parameter through its array constraint.
				Code: `
declare function acceptStrings<T extends string[]>(...values: T): void;
function forward<T extends string[]>(value: any): void {
  acceptStrings<T>(value);
}
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      4,
					Column:    20,
					EndLine:   4,
					EndColumn: 25,
				}},
			},
			{
				// A non-tuple spread does not consume the next fixed parameter for later arguments.
				Code: `
declare function acceptValues(first: string, second: number): void;
declare const values: string[];
acceptValues(...values, 1 as any);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      4,
					Column:    25,
					EndLine:   4,
					EndColumn: 33,
				}},
			},
			{
				// A non-tuple spread preserves the upstream receiver for a later argument even when a rest parameter exists.
				Code: `
declare function acceptValues(first: string, ...rest: number[]): void;
declare const values: string[];
acceptValues(...values, 1 as any);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      4,
					Column:    25,
					EndLine:   4,
					EndColumn: 33,
				}},
			},
			{
				// ---- Dimension 4: one parenthesized argument; ESTree excludes parens ----
				Code: `
declare function acceptNumber(value: number): void;
declare const anyValue: any;
acceptNumber((anyValue));
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `number`.",
					Line:      4,
					Column:    15,
					EndLine:   4,
					EndColumn: 23,
				}},
			},
			{
				// ---- Dimension 4: multiply parenthesized argument ----
				Code: `
declare function acceptNumber(value: number): void;
declare const anyValue: any;
acceptNumber(((anyValue)));
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    16,
					EndLine:   4,
					EndColumn: 24,
				}},
			},
			{
				// ---- Dimension 4: comment trivia inside parentheses ----
				Code: `
declare function acceptNumber(value: number): void;
declare const anyValue: any;
acceptNumber((/* leading */ anyValue));
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    29,
					EndLine:   4,
					EndColumn: 37,
				}},
			},
			{
				// ---- Dimension 4: TS non-null assertion wrapper ----
				Code: `
declare function acceptNumber(value: number): void;
declare const anyValue: any;
acceptNumber(anyValue!);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    14,
					EndLine:   4,
					EndColumn: 23,
				}},
			},
			{
				// ---- Dimension 4: TS as-expression wrapper ----
				Code: `
declare function acceptNumber(value: number): void;
declare const anyValue: any;
acceptNumber(anyValue as any);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    14,
					EndLine:   4,
					EndColumn: 29,
				}},
			},
			{
				// ---- Dimension 4: TS satisfies-expression wrapper ----
				Code: `
declare function acceptNumber(value: number): void;
declare const anyValue: any;
acceptNumber(anyValue satisfies unknown);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    14,
					EndLine:   4,
					EndColumn: 40,
				}},
			},
			{
				// ---- Dimension 4: optional call ----
				Code: `
declare const anyValue: any;
declare const maybeFunction: ((value: number) => void) | undefined;
maybeFunction?.(anyValue);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    17,
					EndLine:   4,
					EndColumn: 25,
				}},
			},
			{
				// Locks in the NewExpression listener's ordinary argument branch.
				Code: `
declare const anyValue: any;
declare class Box { constructor(value: number); }
new Box(anyValue);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Line:      4,
					Column:    9,
					EndLine:   4,
					EndColumn: 17,
				}},
			},
			{
				// Locks in NewExpression plus tuple-spread checking.
				Code: `
declare const anyValue: any;
declare class Box { constructor(value: number); }
new Box(...([anyValue] as const));
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeTupleSpread",
					Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `number`.",
					Line:      4,
					Column:    9,
					EndLine:   4,
					EndColumn: 33,
				}},
			},
			{
				// Locks in FunctionSignature.getNextParameterType()'s tuple fallback.
				Code: `
declare function tupleRest(...values: [number, string]): void;
declare const anyValue: any;
tupleRest(...([1, 'ok', anyValue] as [number, string, any]));
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeTupleSpread",
					Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `string`.",
					Line:      4,
					Column:    11,
					EndLine:   4,
					EndColumn: 60,
				}},
			},
			{
				// Safe literal/TypeReference prefix must preserve parameter cursor for later unsafe args,
				// including deeply nested and recursive TypeReferences containing `any`.
				Code: `
type RecWithAny = [RecWithAny, any];
declare const recWithAny: RecWithAny;
declare function takeLater(
  a: number,
  b: string,
  c: Set<string>,
  d: Set<Set<string>>,
  e: [RecWithAny, string],
): void;
takeLater(1, 'ok', new Set<string>(), new Set([new Set<any>()]), recWithAny);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `Set<Set<any>>` assigned to a parameter of type `Set<Set<string>>`.",
						Line:      11,
						Column:    39,
						EndLine:   11,
						EndColumn: 64,
					},
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `RecWithAny` assigned to a parameter of type `[RecWithAny, string]`.",
						Line:      11,
						Column:    66,
						EndLine:   11,
						EndColumn: 76,
					},
				},
			},
			{
				// Explicit `this` parameter is excluded from Signature_parameters and must not shift lazy cursor.
				Code: `
declare const obj: {
  m(this: { id: number }, a: number, b: string): void;
};
obj.m(1, 2 as any);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      5,
					Column:    10,
					EndLine:   5,
					EndColumn: 18,
				}},
			},
			{
				// Multiple unsafe rest arguments reuse lazily resolved rest parameter type.
				Code: `
declare function withRest(head: number, ...tail: string[]): void;
withRest(1, 'ok', 2 as any, 'still-ok', 3 as any);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
						Line:      3,
						Column:    19,
						EndLine:   3,
						EndColumn: 27,
					},
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
						Line:      3,
						Column:    41,
						EndLine:   3,
						EndColumn: 49,
					},
				},
			},
			{
				// Tagged template expression with safe literal span before an unsafe span.
				Code: `
declare function tag(strings: TemplateStringsArray, a: number, b: string): void;
tag` + "`" + `${1}${2 as any}` + "`" + `;
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      3,
					Column:    11,
					EndLine:   3,
					EndColumn: 19,
				}},
			},
			{
				// Contextually typed array literal spread into a tuple rest parameter still
				// resolves its tuple type when signature loading is deferred until tuple spread.
				Code: `
declare function takeTuple(...args: [number, string]): void;
declare const anyValue: any;
takeTuple(...[1, anyValue]);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeTupleSpread",
					Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `string`.",
					Line:      4,
					Column:    11,
					EndLine:   4,
					EndColumn: 27,
				}},
			},
			{
				// Generic tuple rest parameter with contextually typed array literal spread.
				Code: `
declare function takeGenericTuple<T extends number>(...args: [T, string]): void;
declare const anyValue: any;
takeGenericTuple(...[1, anyValue]);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeTupleSpread",
					Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `string`.",
					Line:      4,
					Column:    18,
					EndLine:   4,
					EndColumn: 34,
				}},
			},
			{
				// Overloaded tuple rest parameter with contextually typed array literal spread.
				Code: `
declare function takeOverloaded(...args: [boolean, boolean]): void;
declare function takeOverloaded(...args: [number, string]): void;
declare const anyValue: any;
takeOverloaded(...[1, anyValue]);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeTupleSpread",
					Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `string`.",
					Line:      5,
					Column:    16,
					EndLine:   5,
					EndColumn: 32,
				}},
			},
			{
				// Skipping safe primitives/tuples before lazy callee/signature lookup must
				// still advance argIndex and hasConsumedArguments identically.
				Code: `
declare function takeTyped(a: string, b: number, ...rest: boolean[]): void;
declare const safeStr: string;
declare const safeTuple: [string, number];
declare const restTuple: [string, ...number[]];
declare const anyVal: any;
takeTyped('lit', 1, anyVal);
takeTyped(safeStr, 1, anyVal);
takeTyped(...safeTuple, anyVal);
takeTyped(...restTuple, anyVal);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `boolean`.",
						Line:      7,
						Column:    21,
						EndLine:   7,
						EndColumn: 27,
					},
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `boolean`.",
						Line:      8,
						Column:    23,
						EndLine:   8,
						EndColumn: 29,
					},
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `boolean`.",
						Line:      9,
						Column:    25,
						EndLine:   9,
						EndColumn: 31,
					},
					{
						MessageId: "unsafeArgument",
						Message:   "Unsafe argument of type `any` assigned to a parameter of type `boolean`.",
						Line:      10,
						Column:    25,
						EndLine:   10,
						EndColumn: 31,
					},
				},
			},
			{
				// Tagged template expression skips safe primitive spans while advancing
				// argIndex past TemplateStringsArray and safe expressions.
				Code: `
declare function tag(parts: TemplateStringsArray, a: string, b: boolean): void;
declare const safeStr: string;
declare const anyVal: any;
tag` + "`${safeStr}-${anyVal}`" + `;
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `boolean`.",
					Line:      5,
					Column:    18,
					EndLine:   5,
					EndColumn: 24,
				}},
			},
		},
	)
}

func TestNoUnsafeArgumentDeferredRecursiveTypeDoesNotPoisonTypeCheck(t *testing.T) {
	t.Parallel()

	type tsDiagSummary struct {
		code int32
		line int
		col  int
		text string
	}

	summarizeASTDiags := func(t *testing.T, sourceFile *ast.SourceFile, diags []*ast.Diagnostic) []tsDiagSummary {
		t.Helper()
		text := sourceFile.Text()
		out := make([]tsDiagSummary, 0, len(diags))
		for _, d := range diags {
			if d.File() == nil {
				t.Errorf("unexpected file-less diagnostic: TS%d %s", d.Code(), d.String())
				continue
			}
			line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(d.File(), d.Pos())
			out = append(out, tsDiagSummary{
				code: d.Code(),
				line: line + 1,
				col:  int(col) + 1,
				text: text[d.Pos() : d.Pos()+d.Len()],
			})
		}
		return out
	}

	summarizeRuleTSDiags := func(t *testing.T, diags []rule.RuleDiagnostic, allowRuleDiag bool) []tsDiagSummary {
		t.Helper()
		out := make([]tsDiagSummary, 0, len(diags))
		for _, d := range diags {
			if d.RuleName == NoUnsafeArgumentRule.Name {
				if !allowRuleDiag {
					t.Errorf("unexpected %s diagnostic: %#v", NoUnsafeArgumentRule.Name, d)
				}
				continue
			}
			if !strings.HasPrefix(d.RuleName, "TypeScript(TS") || !strings.HasSuffix(d.RuleName, ")") {
				t.Errorf("unexpected non-TypeScript diagnostic: %#v", d)
				continue
			}
			codeStr := strings.TrimSuffix(strings.TrimPrefix(d.RuleName, "TypeScript(TS"), ")")
			codeNum, err := strconv.Atoi(codeStr)
			if err != nil {
				t.Fatalf("parse TS code from %q: %v", d.RuleName, err)
			}
			if d.SourceFile == nil {
				t.Errorf("TypeScript diagnostic missing source file: %#v", d)
				continue
			}
			line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
			out = append(out, tsDiagSummary{
				code: int32(codeNum),
				line: line + 1,
				col:  int(col) + 1,
				text: d.SourceFile.Text()[d.Range.Pos():d.Range.End()],
			})
		}
		return out
	}

	cases := []struct {
		name          string
		body          string
		allowRuleDiag bool
		want          []tsDiagSummary
	}{
		{
			name: "deferred recursive tuple and wrapper passed to unknown",
			body: `
declare const box: Box<Link>;
declare const packet: Envelope<Box<Link>>;
declare function collect(x: unknown): void;

collect(box);
collect(packet);
`,
			want: []tsDiagSummary{
				{code: 2322, line: 19, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "recursive cast passed to unknown resolves signature before argument type",
			body: `
declare function marker(x: unknown): void;
marker(null as unknown as Value<Link>);
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 27, text: "Value<Link>"},
				{code: 2322, line: 15, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "recursive cast passed to concrete parameter resolves signature before argument type",
			body: `
declare function takeNum(x: number): void;
takeNum(null as unknown as Value<Link>);
`,
			allowRuleDiag: true,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 28, text: "Value<Link>"},
				{code: 2322, line: 15, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "recursive cast in spread argument resolves signature before spread type",
			body: `
declare function spreadInto(...xs: unknown[]): void;
spreadInto(...(null as unknown as [Value<Link>]));
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 36, text: "Value<Link>"},
				{code: 2322, line: 15, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "nested generic call with literal arg followed by recursive callee call",
			body: `
declare function register<T>(name: string): void;
declare function flush(): void;
flush(register<Value<Link>>("listener"));
declare function getCallback(): Value<Link>;
getCallback()(undefined);
`,
			// Program diagnostics run before native lint rules, so --type-check
			// matches --type-check-only without recording a file-less global TS2589.
			want: []tsDiagSummary{
				{code: 2554, line: 14, col: 7, text: `register<Value<Link>>("listener")`},
				{code: 2589, line: 15, col: 33, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "direct generic call with literal arg followed by recursive callee call",
			body: `
declare function register<T>(name: string): void;
register<Value<Link>>("listener");
declare function getCallback(): Value<Link>;
getCallback()(undefined);
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 10, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "ts-expect-error on explicit type argument call is preserved before later callback lookup",
			body: `
declare function register<T>(name: string): void;
// @ts-expect-error
register<Value<Link>>("listener");
declare function getCallback(): Value<Link>;
getCallback()(undefined);
`,
			want: []tsDiagSummary{
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "new expression with explicit recursive type argument and literal arg",
			body: `
declare class Reg<T> { constructor(name: string); }
new Reg<Value<Link>>("listener");
declare function getCallback(): Value<Link>;
getCallback()(undefined);
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 9, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "chained generic callee with literal arg before explicit-type-arg recursive callee",
			body: `
declare function api<T>(): { on(name: string): void };
api<Value<Link>>().on("ready");
declare function getCallback(): Value<Link>;
getCallback()<string>("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 5, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "assertion callee with literal arg preserves ts-expect-error before later explicit-type-arg call",
			body: `
declare function make<T>(): unknown;
// @ts-expect-error
(make<Value<Link>>() as (name: string) => void)("ready");
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "assertion callee with literal arg before explicit-type-arg recursive callee does not poison type-check",
			body: `
declare function make<T>(): unknown;
(make<Value<Link>>() as (name: string) => void)("ready");
declare function getCallback(): Value<Link>;
getCallback()<string>("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 7, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "await-wrapped assertion callee with literal arg preserves ts-expect-error",
			body: `
declare function make<T>(): unknown;
async function run() {
  // @ts-expect-error
  (await (make<Value<Link>>() as Promise<(name: string) => void>))("ready");
}
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 20, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "non-generic call callee with explicit type arguments and literal arg preserves ts-expect-error",
			body: `
declare function make(): (name: string) => void;
// @ts-expect-error
make<Value<Link>>()("ready");
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "tagged template with explicit recursive type argument and literal span",
			body: `
declare function tag<T>(s: TemplateStringsArray, x: string): void;
tag<Value<Link>>` + "`${\"listener\"}`" + `;
declare function getCallback(): Value<Link>;
getCallback()(undefined);
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 5, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "failed earlier argument before unknown-typed recursive payload does not poison type-check",
			body: `
declare function make<T>(): T;
declare function send(event: 'ready', payload: unknown): void;
send('typo', make<Value<Link>>());
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2345, line: 14, col: 6, text: "'typo'"},
				{code: 2589, line: 15, col: 33, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "extra trailing argument after unknown-typed recursive payload does not poison type-check",
			body: `
declare function make<T>(): T;
declare function send(event: 'ready', payload: unknown): void;
send('ready', make<Value<Link>>(), 'extra');
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2554, line: 14, col: 36, text: "'extra'"},
				{code: 2589, line: 15, col: 33, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "missing trailing argument after unknown-typed recursive payload does not poison type-check",
			body: `
declare function make<T>(): T;
declare function send3(event: 'ready', payload: unknown, tag: string): void;
send3('ready', make<Value<Link>>());
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2554, line: 14, col: 1, text: "send3"},
				{code: 2589, line: 15, col: 33, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "excess quick-type recursive cast does not emit file-less global TS2589",
			body: `
declare function sendOne(event: string): void;
sendOne('ready', null as unknown as Value<Link>);
`,
			want: []tsDiagSummary{
				{code: 2554, line: 13, col: 18, text: "null as unknown as Value<Link>"},
				{code: 2589, line: 13, col: 37, text: "Value<Link>"},
				{code: 2322, line: 15, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "ts-expect-error on any-asserted call does not suppress declaration TS2589",
			body: `
declare function getPayload(): Value<Link>;
declare const emit: unknown;
// @ts-expect-error
(emit as any)(getPayload(), missingName);
`,
			want: []tsDiagSummary{
				{code: 2589, line: 12, col: 32, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "ts-expect-error on any-returning factory call does not suppress declaration TS2589",
			body: `
declare function getPayload(): Value<Link>;
declare function getEmit(): any;
// @ts-expect-error
getEmit()(getPayload(), missingName);
`,
			want: []tsDiagSummary{
				{code: 2589, line: 12, col: 32, text: "Value<Link>"},
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "ts-expect-error on declaration stays active when later called inside any-asserted call",
			body: `
// @ts-expect-error
declare function getPayload(): Value<Link>;
declare const emit: unknown;
(emit as any)(getPayload());
`,
			want: []tsDiagSummary{
				{code: 2322, line: 17, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "non-generic new-expression callee with explicit type arguments and literal arg preserves ts-expect-error",
			body: `
interface Factory {
  new (): (name: string) => void;
}
declare const Factory: Factory;
// @ts-expect-error
(new Factory<Value<Link>>())("ready");
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 21, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "safe-literal call with unannotated recursive default parameter before quick-type callee preserves declaration TS2589 and TS2322",
			body: `
declare function make<T>(): T;
function withDefault(a = make<Value<Link>>()) {}
withDefault("ready");
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 31, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "non-literal call with later unannotated recursive default parameter preserves declaration TS2589",
			body: `
declare function make<T>(): T;
function withSecondDefault(a: string, b = make<Value<Link>>()) {}
declare const s: string;
withSecondDefault(s);
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 48, text: "Value<Link>"},
				{code: 2322, line: 19, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "forwarded Function.call with literal args before quick-type callee preserves declaration TS2589 and TS2322",
			body: `
declare function make<T>(): T;
function withDefault(a = make<Value<Link>>()) {}
withDefault.call(null, "ready");
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 31, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "omitted optional parameter with recursive type before quick-type callee preserves declaration TS2589 and TS2322",
			body: `
declare function make<T>(): T;
const defaults = make<Value<Link>>();
declare function configure(name: string, value?: typeof defaults): void;
declare const label: string;
configure(label);
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 23, text: "Value<Link>"},
				{code: 2322, line: 20, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "literal-only quick-type callee alone preserves declaration TS2589 and TS2322 without global diagnostics",
			body: `
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 12, col: 33, text: "Value<Link>"},
				{code: 2322, line: 15, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "parameter sharing name with type parameter does not panic and evaluates trailing default initializer",
			body: `
declare function sameName<T>(T: T): void;
declare const s: string;
sameName(s);
declare function make<T>(): T;
function sameNameDefault<T>(a: string, T = make<Value<Link>>()) {}
sameNameDefault(s);
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 16, col: 49, text: "Value<Link>"},
				{code: 2322, line: 21, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "satisfies callee with literal arg preserves ts-expect-error before later generic call",
			body: `
declare function make<T>(): (name: string) => void;
// @ts-expect-error
(make<Value<Link>>() satisfies (name: string) => void)("ready");
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "non-null callee with explicit type arg and literal arg preserves ts-expect-error before later generic call",
			body: `
declare function makeOpt<T>(): ((name: string) => void) | undefined;
// @ts-expect-error
makeOpt<Value<Link>>()!("ready");
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "instantiation-expression callee with literal arg preserves ts-expect-error before later generic call",
			body: `
declare function genericFn<T>(name: string): void;
// @ts-expect-error
(genericFn<Value<Link>>)("ready");
declare function register<T>(name: string): void;
register<Value<Link>>("later");
`,
			want: []tsDiagSummary{
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "union callee with unannotated recursive default parameter preserves declaration TS2589",
			body: `
declare function make<T>(): T;
function withDefault(a = make<Value<Link>>()) {}
function other(a: string) {}
declare const cond: boolean;
const fn = cond ? withDefault : other;
fn("ready");
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 31, text: "Value<Link>"},
				{code: 2322, line: 21, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "inherited class constructor with unannotated recursive default parameter preserves declaration TS2589",
			body: `
declare function make<T>(): T;
class Base {
  constructor(a = make<Value<Link>>()) {}
}
class Sub extends Base {}
new Sub("ready");
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 14, col: 24, text: "Value<Link>"},
				{code: 2322, line: 21, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "arrow function with unannotated recursive default parameter preserves declaration TS2589",
			body: `
declare function make<T>(): T;
const withArrowDefault = (a = make<Value<Link>>()) => {};
withArrowDefault("ready");
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 36, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "super call through intermediate subclass preserves inherited constructor TS2589",
			body: `
declare function make<T>(): T;
class Base {
  constructor(a = make<Value<Link>>()) {}
}
class Mid extends Base {}
class Sub extends Mid {
  constructor() {
    super("ready");
  }
}
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 14, col: 24, text: "Value<Link>"},
				{code: 2322, line: 25, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "generic type-parameter callee constrained to default-param function preserves declaration TS2589",
			body: `
declare function make<T>(): T;
function withDefault(a = make<Value<Link>>()) {}
function run<F extends typeof withDefault>(f: F) {
  f("ready");
}
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 31, text: "Value<Link>"},
				{code: 2322, line: 20, col: 7, text: "mustBeNumber"},
			},
		},
		{
			name: "destructured binding-pattern parameter with unannotated recursive default preserves declaration TS2589",
			body: `
declare function make<T>(): T;
function withDestructured(a: string, { b = make<Value<Link>>() } = {}) {}
withDestructured("ready");
declare function getCallback(): Value<Link>;
getCallback()("event");
`,
			want: []tsDiagSummary{
				{code: 2589, line: 13, col: 49, text: "Value<Link>"},
				{code: 2322, line: 18, col: 7, text: "mustBeNumber"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const fileName = "deferred_recursive_typecheck.ts"
			code := `
export {};
interface Link {
  value: Link;
}
type Value<T> = T extends { value: infer V } ? Value<V> : T;
type Box<T> = [Value<T>];
interface Envelope<T> {
  payload: T;
}
` + tc.body + `
const mustBeNumber: number = "bad";
`

			root := fixtures.GetRootDir()
			entryPath := tspath.ResolvePath(root.Dir, fileName)
			createProgram := func() (*compiler.Program, *lintprogram.Program, *ast.SourceFile) {
				fs := hostfs.NewOverlayVFS(root.FS, map[string]string{entryPath: code})
				host := hostfs.CreateCompilerHost(root.Dir, fs)
				program, err := hostfs.CreateProgramFromOptionsLenient(
					false,
					&core.CompilerOptions{
						Target: core.ScriptTargetES2020,
						Strict: core.TSTrue,
					},
					[]string{entryPath},
					host,
				)
				if err != nil {
					t.Fatalf("create program: %v", err)
				}
				sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
				if sourceFile == nil {
					t.Fatalf("program did not contain %s", fileName)
				}
				return program, lintprogram.NewFromCompiler(program), sourceFile
			}

			ctx := context.Background()

			// Baseline: --type-check-only without running any lint rule.
			baselineCompilerProg, _, baselineFile := createProgram()
			if globals := baselineCompilerProg.GetGlobalDiagnostics(ctx); len(globals) != 0 {
				t.Fatalf("baseline --type-check-only produced global diagnostics: %v", globals)
			}
			baselineDiags := summarizeASTDiags(t, baselineFile, baselineCompilerProg.GetSemanticDiagnostics(ctx, baselineFile))
			if !slices.Equal(baselineDiags, tc.want) {
				t.Fatalf("baseline --type-check-only diagnostics = %+v, want %+v", baselineDiags, tc.want)
			}

			program, lintProg, sourceFile := createProgram()
			lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
				Programs:         []*lintprogram.Program{lintProg},
				TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
				SingleThreaded:   true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             NoUnsafeArgumentRule.Name,
						Severity:         rule.SeverityError,
						RequiresTypeInfo: true,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return NoUnsafeArgumentRule.Run(ctx, nil)
						},
					}}
				},
			})
			if err != nil {
				t.Fatalf("PrepareLintPlan: %v", err)
			}

			var reported []rule.RuleDiagnostic
			_, err = linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				TypeCheck:      true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(diagnostic rule.RuleDiagnostic) {
						reported = append(reported, diagnostic)
					},
				},
			})
			if err != nil {
				t.Fatalf("RunLinter: %v", err)
			}

			if globals := program.GetGlobalDiagnostics(ctx); len(globals) != 0 {
				var msgs []string
				for _, g := range globals {
					msgs = append(msgs, g.String())
				}
				t.Fatalf("expected no global diagnostics (no file-less TS2589), got %v", msgs)
			}

			gotReported := summarizeRuleTSDiags(t, reported, tc.allowRuleDiag)
			if !slices.Equal(gotReported, tc.want) {
				t.Fatalf("RunLinter --type-check diagnostics = %+v, want %+v", gotReported, tc.want)
			}

			gotNoEmit := summarizeASTDiags(t, sourceFile, lintProg.NoEmitDiagnostics(ctx))
			if !slices.Equal(gotNoEmit, tc.want) {
				t.Fatalf("NoEmitDiagnostics = %+v, want %+v", gotNoEmit, tc.want)
			}

			gotSemantic := summarizeASTDiags(t, sourceFile, program.GetSemanticDiagnostics(ctx, sourceFile))
			if !slices.Equal(gotSemantic, tc.want) {
				t.Fatalf("GetSemanticDiagnostics = %+v, want %+v", gotSemantic, tc.want)
			}
		})
	}
}

func TestNoUnsafeArgumentUnresolvedSignatureDoesNotPanic(t *testing.T) {
	t.Parallel()

	t.Run("unresolved_signature_bails_out_cleanly", func(t *testing.T) {
		t.Parallel()

		root := fixtures.GetRootDir()
		filePath := tspath.ResolvePath(root.Dir, "unresolved_signature.ts")
		code := `
declare function fn(a: string, b?: number): void;
declare function fnBox(a: Array<string>): void;
declare class Ctor { constructor(a: string); }
declare function tag(strings: TemplateStringsArray, a: string): void;

declare const anyVal: any;
declare const anyArr: any[];
declare const anyBox: Array<any>;
declare const anyTuple: [any];

fn(anyVal);
fnBox(anyBox);
fn(...anyVal);
fn(...anyArr);
fn(...anyTuple);
new Ctor(anyVal);
tag` + "`hello ${anyVal}`" + `;
`
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
		host := hostfs.CreateCompilerHost(root.Dir, fs)
		compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(
			false,
			&core.CompilerOptions{Strict: core.TSTrue},
			[]string{filePath},
			host,
		)
		if err != nil {
			t.Fatalf("create lenient program: %v", err)
		}
		sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		if sourceFile == nil {
			t.Fatal("missing source file")
		}

		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(compilerProgram),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             NoUnsafeArgumentRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return newNoUnsafeArgumentListeners(ctx, func(*checker.Checker, *ast.Node) (functionSignature, bool) {
							return functionSignature{}, false
						})
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if len(diagnostics) != 0 {
			t.Fatalf("expected unresolved signature to bail out with 0 diagnostics, got %#v", diagnostics)
		}

		// Sanity check: the same code with the real signature resolver still
		// reports unsafeArraySpread for `fn(...anyArr)`.
		var realDiagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(compilerProgram),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             NoUnsafeArgumentRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnsafeArgumentRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					realDiagnostics = append(realDiagnostics, d)
				},
			},
		})
		sawUnsafeArraySpread := false
		for _, d := range realDiagnostics {
			if d.Message.Id == "unsafeArraySpread" {
				sawUnsafeArraySpread = true
				break
			}
		}
		if !sawUnsafeArraySpread {
			t.Fatalf("expected positive unsafeArraySpread diagnostic for fn(...anyArr), got %#v", realDiagnostics)
		}
	})

	t.Run("malformed_and_no_lib_calls_do_not_panic", func(t *testing.T) {
		t.Parallel()

		root := fixtures.GetRootDir()
		minimalPath := tspath.ResolvePath(root.Dir, "minimal.d.ts")
		usePath := tspath.ResolvePath(root.Dir, "malformed.ts")
		minimalDts := `
interface Object {}
interface Function {}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface Number {}
interface String {}
interface Boolean {}
interface RegExp {}
interface Array {}
`
		useCode := `
declare function f(x: string): void;
declare const a: any;
declare const arr: any[];
declare const notCallable: number;
f(...arr);
f(a,
notCallable(a);
new notCallable(a);
super(a);
`
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
			minimalPath: minimalDts,
			usePath:     useCode,
		})
		host := hostfs.CreateCompilerHost(root.Dir, fs)
		compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(
			false,
			&core.CompilerOptions{
				Strict: core.TSTrue,
				NoLib:  core.TSTrue,
				Types:  []string{},
			},
			[]string{minimalPath, usePath},
			host,
		)
		if err != nil {
			t.Fatalf("create noLib program: %v", err)
		}
		sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(usePath))
		if sourceFile == nil {
			t.Fatal("missing source file")
		}

		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(compilerProgram),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             NoUnsafeArgumentRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnsafeArgumentRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(rule.RuleDiagnostic) {},
			},
		})
	})
}

func BenchmarkNoUnsafeArgument(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
interface Item { id: number; label: string; }
function process(a: string, b: number, c: Item): number { return a.length + b + c.id; }
export function exercise(s: string, n: number, item: Item): number {
  let total = 0;
`)
	for range 250 {
		sb.WriteString("  total += process(s, n, item);\n")
	}
	sb.WriteString("  return total;\n}\n")

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_unsafe_argument.ts")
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
				Name:             NoUnsafeArgumentRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnsafeArgumentRule.Run(ctx, nil)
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

func TestNoUnsafeArgumentSyntacticAndTypeRefFastPaths(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Safe TypeReferences, tuple spreads of safe TypeReferences, pure scalar/object/function args,
		// and contextual-typing / sibling generic inference preservation.
		{
			Code: `
declare const anyVal: any;
declare let num: number;
declare const obj: { a?: number };
declare const safeMap: Map<string, number[]>;
declare const safeTuple: [Set<string>, number[]];
declare function acceptMany(...args: unknown[]): void;
declare function acceptTyped(a: Set<string>, b: number[], c: Map<string, number[]>): void;
declare function useString(s: string): void;
declare function useBool(b: boolean): void;
declare function pair<T>(a: T, b: (x: T) => void): void;
declare function runObj(o: { f(p: { ad: { id: string } }): void }): void;
declare function runProp(o: { f: (p: { ad: { id: string } }) => void }): void;

acceptMany(
  anyVal === 1,
  !anyVal,
  typeof anyVal,
  delete obj.a,
  +anyVal,
  -anyVal,
  ~anyVal,
  ++num,
  num++,
  void anyVal,
  /foo/g,
  () => { num++; },
  { a: 1, b: { c: anyVal } },
);
acceptTyped(...safeTuple, safeMap);

// Sibling generic inference must still work when an earlier argument uses a syntactic fast path.
pair(anyVal === 1, (b) => {
  useBool(b);
});
pair({ id: 'a' }, (v) => {
  useString(v.id);
});
pair(() => { num++; }, (fn) => {
  fn();
});

// Context-sensitive methods and arrow properties inside object literals must NOT be skipped.
runObj({
  f({ ad = {} }) {
    useString(ad.id);
  },
});
runProp({
  f: ({ ad = {} }) => {
    useString(ad.id);
  },
});

// High-fanout nested TypeReferences must bail via the visit budget without exponential traversal.
type Tuple10<T> = [T, T, T, T, T, T, T, T, T, T];
type Many<T> = [
  ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>,
  ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>,
];
declare function makeMany<T>(x: T): Many<T>;
declare function acceptWideMany(x: Many<Many<Many<number>>>): void;
declare function acceptUnknown(x: unknown): void;
const many3 = makeMany(makeMany(makeMany(1)));
acceptWideMany(many3);
acceptUnknown(many3);
`,
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Parameter cursor stays aligned after skipped fast-path args, and generic inference
		// from an earlier skipped arg still types later unsafe args accurately.
		{
			Code: `
declare const anyVal: any;
declare function pairNoInfer<T>(a: T, b: NoInfer<T>): void;
declare function takeTyped(a: boolean, b: RegExp, c: () => void, d: { x: number }, e: string): void;
declare function takeMap(m: Map<string, number[]>): void;
declare function takeTuple(a: Set<string>, b: number[]): void;
declare const unsafeMap: Map<string, any[]>;
declare const unsafeTuple: [Set<any>, number[]];

pairNoInfer(anyVal === 1, anyVal);
takeTyped(anyVal === 1, /foo/, () => {}, { x: 1 }, anyVal);
takeMap(unsafeMap);
takeTuple(...unsafeTuple);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `boolean`.",
					Line:      10,
				},
				{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
					Line:      11,
				},
				{
					MessageId: "unsafeArgument",
					Message:   "Unsafe argument of type `Map<string, any[]>` assigned to a parameter of type `Map<string, number[]>`.",
					Line:      12,
				},
				{
					MessageId: "unsafeTupleSpread",
					Line:      13,
				},
			},
		},
		// TemplateExpression TS2590, binary `+`, and spread object literals must NOT be skipped.
		{
			Code: `
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;
declare const anyVal: any;
declare function takeTpl(s: ` + "`${string}_`" + `): void;
declare function takeNum(n: number): void;
declare function takeObj(o: { a: number }): void;

takeTpl(` + "`${d}${d}${d}${d}${d}_`" + `);
takeNum(anyVal + 1);
takeObj({ ...anyVal });
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Line: 9},
				{MessageId: "unsafeArgument", Line: 10},
				{MessageId: "unsafeArgument", Line: 11},
			},
		},
		// JS JSDoc casts must NOT be skipped.
		{
			FileName: "jsdoc-fast-paths.js",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
/** @param {string} s */
function take(s) {}
take(/** @type {any} */ (1 === 1));
take(/** @type {any} */ ({ a: 1 }));
take(/** @type {any} */ (/foo/));
take(/** @type {any} */ (() => {}));
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Line: 4},
				{MessageId: "unsafeArgument", Line: 5},
				{MessageId: "unsafeArgument", Line: 6},
				{MessageId: "unsafeArgument", Line: 7},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeArgumentRule, valid, invalid)
}
