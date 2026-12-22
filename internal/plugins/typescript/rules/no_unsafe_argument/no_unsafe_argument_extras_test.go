// TestNoUnsafeArgumentExtras locks in branches and edge shapes that the
// upstream suite in no_unsafe_argument_upstream_test.go does not exercise.
// Each case identifies the upstream branch, universal edge shape, or real-user
// regression it protects.
package no_unsafe_argument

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

func TestNoUnsafeArgumentFastPathAndContextualTypingExtras(t *testing.T) {
	validCases := []rule_tester.ValidTestCase{
		// Safe syntactic non-spread fast paths: unary, binary comparison, string concat,
		// void, typeof, delete, non-spread object literals, non-context-sensitive functions,
		// untagged template expressions, and safe array literals.
		{
			Code: `
declare const anyVal: any;
declare const s: string;
declare const n: number;
declare const b: boolean;
declare const obj: { prop?: number; nested: { id: string } };
declare const arr: string[];
declare const map: Map<string, number>;
declare const set: Set<Set<string>>;
declare const tuple: readonly [number, string];
declare const unionPart: 'a' | 'b';
declare let counter: number;
declare function takeAll(...args: unknown[]): void;
declare function takeTyped(
  a: boolean,
  b: number,
  c: string,
  d: undefined,
  e: object,
  f: (x: number) => number,
  g: string[],
  h: Map<string, number>,
): void;

takeTyped(
  !anyVal,
  +anyVal,
  typeof anyVal,
  void anyVal,
  { a: 1, b: anyVal, [anyVal]: 2, nested: { ...anyVal } },
  (x: number) => x + 1,
  ['ok', s],
  map,
);
takeTyped(
  s === anyVal,
  -anyVal,
  'prefix_' + anyVal,
  void 0,
  { a: 1, b: s } as const,
  function (x: number) { return x; },
  [],
  map,
);
takeTyped(
  delete obj.prop,
  ~anyVal,
  ` + "`hello ${s} (${n}) ${unionPart}`" + `,
  void (counter++),
  { m(x: number) { return x; } },
  <T>(x: T) => x,
  [[1], [n]] as unknown as string[],
  map,
);
takeAll(
  counter++,
  ++counter,
  counter--,
  --counter,
  n < 10,
  n <= 10,
  n > 0,
  n >= 0,
  s != anyVal,
  s !== anyVal,
  s == anyVal,
  obj instanceof Object,
  'prop' in obj,
  anyVal + '_suffix',
  'a' + n + anyVal,
  ` + "`prefix`" + ` + anyVal,
  () => {},
  async () => { const v = s; return v; },
  arr,
  set,
  tuple,
  ...arr,
  ...tuple,
  ...([1, 'ok', new Set<string>()] as const),
  [1, 2, 3] as const,
  [null],
  [void 0],
);
`,
		},
		// Non-strict mode: empty array literal, [null], [void 0], and safe fast paths.
		{
			TSConfig: "tsconfig.unstrict.json",
			Code: `
declare function takeNumbers(xs: number[]): void;
declare function takeAnyArgs(a: number, b: string, c: boolean, d: object, e: () => void): void;
declare const s: string;
takeNumbers([]);
takeNumbers([null]);
takeNumbers([void 0]);
takeNumbers([1, 2]);
takeAnyArgs(-1, ` + "`hi ${s}`" + `, !s, { a: 1 }, () => {});
`,
		},
		// Generic contextual inference: make() and overloaded make() preserve contextual return type.
		{
			Code: `
declare function make<T>(): T;
declare function takeNum(x: number): void;
declare function takeOverloaded(x: string): void;
declare function takeOverloaded(x: number): void;
declare function takeObj(o: { a: number }): void;
declare function takeTuple(t: [number, string]): void;
declare function takeAny(x: any): void;
declare function takeGeneric<T>(a: T, cb: (x: T) => void): void;
declare function useNum(n: number): void;
declare const n: number;

takeNum(make());
takeOverloaded(make());
takeObj({ a: make() });
takeTuple([1, make()]);
takeAny(make());
takeGeneric(1, x => useNum(x));
takeGeneric(n, x => useNum(x));
`,
		},
		// Any-typed callees must never report across all new fast-path shapes, spreads, and unsafe args.
		{
			Code: `
declare const anyFn: any;
declare const anyVal: any;
declare const anyArr: any[];
anyFn(
  !anyVal,
  anyVal + 1,
  1n - 1,
  { ...anyVal },
  [1, anyVal],
  new Set<any>(),
  ...anyVal,
  ...anyArr,
  ...([1, anyVal] as const),
);
`,
		},
		// Tagged templates: 0-span, exact 8-span stack-buffer boundary, and >8-span heap fallback stay valid.
		{
			Code: `
declare function tag(
  strings: TemplateStringsArray,
  ...values: (string | number | boolean)[]
): void;
declare const s: string;
declare const n: number;
declare const b: boolean;
tag` + "`plain`" + `;
tag` + "`${1}${s}${!b}${n === 1}${'a' + s}${+n}${-n}${~n}`" + `;
tag` + "`${1}${s}${!b}${n === 1}${'a' + s}${+n}${-n}${~n}${typeof s}${s}`" + `;
`,
		},
		// Finding 1 FP lock-ins: single-signature generic inner call whose constraint
		// rejects Set<any> must NOT skip constraint checks via re-entrant resolveCall.
		{
			Code: `
declare function takeSet(s: Set<string>): void;
declare function takeSets(xs: Set<string>[]): void;
declare function coerce<T extends number>(x: T): T;
declare const bad: Set<any>;
declare const cond: boolean;
declare const okSet: Set<string>;
takeSet(coerce(bad));
takeSet((coerce(bad)));
takeSet(cond ? coerce(bad) : okSet);
takeSets([coerce(bad)]);
`,
		},
		// `with` statement must not falsely report when callee is error-typed inside `with`.
		{
			TSConfig: "tsconfig.unstrict.json",
			Code: `
declare function takeNum(n: number): void;
declare const obj: Record<string, unknown>;
declare const x: number;
with (obj) {
  takeNum(1);
  takeNum(-1);
  takeNum(!x);
  takeNum(x === 1);
  takeNum('a' + x);
  takeNum({ a: 1 });
  takeNum([1]);
  takeNum(() => {});
  takeNum(void 0);
}
`,
		},
		// JS file safe calls without JSDoc casts stay valid.
		{
			FileName: "no_unsafe_argument_safe.js",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
/**
 * @param {number} a
 * @param {boolean} b
 * @param {object} c
 * @param {number[]} d
 * @param {() => void} e
 */
function take(a, b, c, d, e) {}
take(-1, !0, { a: 1 }, [1, 2], () => {});
take(+1, 1 === 1, { a: 1 }, [], function () {});
`,
		},
		// Disable directive suppresses unsafe argument even inside skipped non-context-sensitive callback.
		{
			Code: `
declare function run(cb: () => void): void;
declare function takeNum(n: number): void;
declare const anyVal: any;
run(() => {
  // eslint-disable-next-line test
  takeNum(anyVal);
});
`,
		},
	}

	// Contextual typing side-effect lock-ins across both strict and unstrict tsconfigs:
	// skipping outer calls/arguments must NEVER break contextual parameter or binding-element
	// typing for inner calls.
	contextualValidSnippets := []string{
		`declare function run(f: (props: { ad: { id: string } }) => void): void;
declare function use(s: string): void;
run(({ ad = {} }) => {
  use(ad.id);
});`,
		`declare function takeObj(o: { outer?: number; f(p: { ad: { id: string } }): void }): void;
declare function use(s: string): void;
takeObj({
  outer: 1,
  f({ ad = {} }) {
    use(ad.id);
  },
});`,
		`declare function takeMaker(m: () => (p: { ad: { id: string } }) => void): void;
declare function use(s: string): void;
takeMaker(() => ({ ad = {} }) => {
  use(ad.id);
});
takeMaker(() => {
  return ({ ad = {} }) => {
    use(ad.id);
  };
});`,
		`declare function use(s: string): void;
export function label(input: { item: { id: string } }) {
  return (({ item = {} }) => {
    use(item.id);
  })(input);
}`,
		`declare function takeUnknown(x: unknown): void;
declare function takeBool(b: boolean): void;
declare const anyFn: any;
declare let fn: (p: { ad: { id: string } }) => void;
declare function use(s: string): void;
takeUnknown((({ ad = {} }) => {
  use(ad.id);
}) as (p: { ad: { id: string } }) => void);
takeBool(!anyFn((({ ad = {} }) => {
  use(ad.id);
}) as (p: { ad: { id: string } }) => void));
takeBool(!(fn = ({ ad = {} }) => {
  use(ad.id);
}));
async function asyncWrap() {
  takeUnknown(await ((({ ad = {} }) => {
    use(ad.id);
  }) as ((p: { ad: { id: string } }) => void) as unknown as Promise<number>));
}`,
		`declare function takeObj(o: { a: (p: { ad: { id: string } }) => void }): void;
declare function id<T>(x: T): T;
declare function use(s: string): void;
takeObj({
  a: id(({ ad = {} }) => {
    use(ad.id);
  }),
});`,
		`declare function takeObj(o: { a: (x: number) => void }): void;
declare function id<T>(x: T): T;
declare function useNum(n: number): void;
takeObj({ a: id(x => useNum(x)) });`,
		// Finding 2: quick-typed assertions wrapping satisfies, assignments, comma/&& LHS,
		// await, and nested assertions inside containers must preserve contextual typing.
		`declare function takeUnknown(x: unknown): void;
declare function use(s: string): void;
declare let fn: (p: { ad: { id: string } }) => void;
declare const cond: boolean;
declare const fallback: unknown;
takeUnknown(({ f: ({ ad = {} }) => { use(ad.id); } } satisfies { f: (p: { ad: { id: string } }) => void }) as unknown);
takeUnknown((fn = ({ ad = {} }) => { use(ad.id); }) as unknown);
takeUnknown((fn ||= ({ ad = {} }) => { use(ad.id); }) as unknown);
takeUnknown((fn ??= ({ ad = {} }) => { use(ad.id); }) as unknown);
takeUnknown((fn &&= ({ ad = {} }) => { use(ad.id); }) as unknown);
takeUnknown((((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void), 0) as unknown);
takeUnknown((((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void) && 0) as unknown);
takeUnknown(cond ? ((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void) : fallback);
takeUnknown(((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void) || fallback);
takeUnknown({ a: ((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void) });
takeUnknown([((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void)]);
async function awaitContextual(takeCb: (f: (p: { ad: { id: string } }) => void) => void) {
  takeCb(await (({ ad = {} }) => { use(ad.id); }));
}`,
		// Finding 3: generic arrow/method without return annotation and non-pure return
		// expressions (satisfies, assignment, await) must preserve contextual typing.
		`declare function takeMaker(m: <T>() => (p: { ad: { id: string } }) => void): void;
declare function takeObj(o: { m<T>(): (p: { ad: { id: string } }) => void }): void;
declare function takeCb(cb: () => unknown): void;
declare function takeAsyncCb(cb: () => Promise<unknown>): void;
declare let fn: (p: { ad: { id: string } }) => void;
declare function use(s: string): void;
takeMaker(<T>() => ({ ad = {} }) => {
  use(ad.id);
});
takeObj({
  m<T>() {
    return ({ ad = {} }) => {
      use(ad.id);
    };
  },
});
takeCb(() => ({ f: ({ ad = {} }) => { use(ad.id); } } satisfies { f: (p: { ad: { id: string } }) => void }));
takeCb(() => (fn = ({ ad = {} }) => { use(ad.id); }));
takeAsyncCb(async () => await ((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void));`,
		// Finding 4: non-bare IIFE callees (as, satisfies, assignment, member access on
		// satisfied object, comma expression, NewExpression, TaggedTemplateExpression).
		`declare function use(s: string): void;
declare let fn: (p: { ad: { id: string } }) => void;
declare const arg: { ad: { id: string } };
((({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void)(arg);
((({ ad = {} }) => { use(ad.id); }) satisfies (p: { ad: { id: string } }) => void)(arg);
(fn = ({ ad = {} }) => { use(ad.id); })(arg);
({ f: ({ ad = {} }) => { use(ad.id); } } satisfies { f: (p: { ad: { id: string } }) => void }).f(arg);
(0, (({ ad = {} }) => { use(ad.id); }) as (p: { ad: { id: string } }) => void)(arg);
new (({
  C: class { constructor(_p: { ad: { id: string } }) {} },
  f: ({ ad = {} }) => { use(ad.id); },
} satisfies { C: new (p: { ad: { id: string } }) => object; f: (p: { ad: { id: string } }) => void }).C)(arg);
(({
  t: (_s: TemplateStringsArray, _x: number) => {},
  f: ({ ad = {} }) => { use(ad.id); },
} satisfies { t: (s: TemplateStringsArray, x: number) => void; f: (p: { ad: { id: string } }) => void }).t)` + "`${1}`" + `;`,
		// Finding 5: tuple spread with quick-typed asserted spread argument preserves contextual typing.
		`declare function takeFn(cb: (p: { ad: { id: string } }) => void): void;
declare function use(s: string): void;
takeFn(...([({ ad = {} }) => { use(ad.id); }] as [(p: { ad: { id: string } }) => void]));`,
		`declare function takeTuple(t: [number, (p: { ad: { id: string } }) => void]): void;
declare function use(s: string): void;
takeTuple([1, ({ ad = {} }) => {
  use(ad.id);
}]);`,
		`declare function takeOverloaded(o: { kind: 'a'; f(p: { ad: { id: string } }): void }): void;
declare function takeOverloaded(o: { kind: 'b'; f(p: { count: number }): void }): void;
declare function use(s: string): void;
takeOverloaded({
  kind: 'a',
  f({ ad = {} }) {
    use(ad.id);
  },
});`,
	}
	for _, tsconfig := range []string{"tsconfig.json", "tsconfig.unstrict.json"} {
		for _, code := range contextualValidSnippets {
			validCases = append(validCases, rule_tester.ValidTestCase{
				Code:     code,
				TSConfig: tsconfig,
			})
		}
	}
	// Contextual ThisType<D & M> inside object literal method (strict mode).
	validCases = append(validCases, rule_tester.ValidTestCase{
		TSConfig: "tsconfig.json",
		Code: `
declare function define<D, M>(opts: { data: D; methods: M & ThisType<D & M> }): void;
declare function use(n: number): void;
define({
  data: { count: 1 },
  methods: {
    inc() {
      use(this.count);
    },
  },
});
`,
	})

	invalidCases := []rule_tester.InvalidTestCase{
		// Parameter cursor must stay exact across every skipped syntactic fast path.
		{
			Code: `
declare const anyVal: any;
declare const s: string;
declare const n: number;
declare const obj: { p?: number };
declare function takeAfterSafe(
  a: boolean,
  b: number,
  c: string,
  d: undefined,
  e: object,
  f: () => void,
  g: string,
  h: number[],
  i: string,
): void;
takeAfterSafe(
  !s,
  -n,
  'p_' + anyVal,
  void 0,
  { a: 1 },
  () => {},
  ` + "`hi ${s}`" + `,
  [1, 2],
  anyVal,
);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
				Line:      26,
				Column:    3,
				EndLine:   26,
				EndColumn: 9,
			}},
		},
		// Binary arithmetic operators that can yield `any` or `errorType` must NOT be skipped.
		{
			Code: `
declare const anyVal: any;
declare function takeNum(n: number): void;
takeNum(anyVal + 1);
takeNum(1 + anyVal);
takeNum(1n + 1);
takeNum(({} as object) + ({} as object));
takeNum(1n - 1);
takeNum(1n * 2);
takeNum(1n / 2);
takeNum(1n & 2);
takeNum(1n << 2);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 4, Column: 9, EndLine: 4, EndColumn: 19},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 5, Column: 9, EndLine: 5, EndColumn: 19},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 6, Column: 9, EndLine: 6, EndColumn: 15},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 7, Column: 9, EndLine: 7, EndColumn: 40},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `number`.", Line: 8, Column: 9, EndLine: 8, EndColumn: 15},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `number`.", Line: 9, Column: 9, EndLine: 9, EndColumn: 15},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `number`.", Line: 10, Column: 9, EndLine: 10, EndColumn: 15},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `number`.", Line: 11, Column: 9, EndLine: 11, EndColumn: 15},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `number`.", Line: 12, Column: 9, EndLine: 12, EndColumn: 16},
			},
		},
		// Spread object literals and `as any` wrapped in `as const` must NOT be skipped.
		{
			Code: `
declare const anyVal: any;
declare function takeObj(o: { a: number }): void;
takeObj({ ...anyVal });
takeObj({ ...1 });
takeObj(({ a: 1 } as any) as const);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `{ a: number; }`.", Line: 4, Column: 9, EndLine: 4, EndColumn: 22},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `{ a: number; }`.", Line: 5, Column: 9, EndLine: 5, EndColumn: 17},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `{ a: number; }`.", Line: 6, Column: 9, EndLine: 6, EndColumn: 35},
			},
		},
		// Unsafe array literals and `as any` array wrapped in `as const` must NOT be skipped.
		{
			Code: `
declare const anyVal: any;
declare function takeNumbers(xs: number[]): void;
declare function takeTuple(xs: [number, string]): void;
declare function takeSets(xs: Set<string>[]): void;
declare function takeMaps(xs: Map<string, string>[]): void;
takeNumbers([1, anyVal]);
takeTuple([1, anyVal]);
takeSets([new Set<any>()]);
takeMaps([new Map()]);
takeNumbers([] as any[]);
takeNumbers(([1, 2] as any) as const);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Line: 7, Column: 13, EndLine: 7, EndColumn: 24},
				{MessageId: "unsafeArgument", Line: 8, Column: 11, EndLine: 8, EndColumn: 22},
				{MessageId: "unsafeArgument", Line: 9, Column: 10, EndLine: 9, EndColumn: 26},
				{MessageId: "unsafeArgument", Line: 10, Column: 10, EndLine: 10, EndColumn: 21},
				{MessageId: "unsafeArgument", Line: 11, Column: 13, EndLine: 11, EndColumn: 24},
				{MessageId: "unsafeArgument", Line: 12, Column: 13, EndLine: 12, EndColumn: 37},
			},
		},
		// Non-strict variable initialized with `[null]` widens to `any[]` and must still report.
		{
			TSConfig: "tsconfig.unstrict.json",
			Code: `
declare function takeNumbers(xs: number[]): void;
const widenedNulls = [null];
takeNumbers(widenedNulls);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.",
				Line:      4,
				Column:    13,
				EndLine:   4,
				EndColumn: 25,
			}},
		},
		// Template literal cross-product overflow (>100k union members) produces `errorType` and must still report.
		{
			Code: `
type D = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const a: D;
declare const b: D;
declare const c: D;
declare const d: D;
declare const e: D;
declare function takeTemplate(s: ` + "`p_${string}`" + `): void;
takeTemplate(` + "`p_${a}${b}${c}${d}${e}`" + `);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type error typed assigned to a parameter of type ``p_${string}``.",
				Line:      9,
				Column:    14,
				EndLine:   9,
				EndColumn: 38,
			}},
		},
		// Six `typeof` spans in a template literal context (8^6 > 100k) produce `errorType` and must still report.
		{
			Code: `
declare const x: unknown;
declare function takeTemplate(s: ` + "`t_${string}`" + `): void;
takeTemplate(` + "`t_${typeof x}${typeof x}${typeof x}${typeof x}${typeof x}${typeof x}`" + `);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type error typed assigned to a parameter of type ``t_${string}``.",
				Line:      4,
				Column:    14,
				EndLine:   4,
				EndColumn: 84,
			}},
		},
		// Contextual parameter default widening must still report `error typed` inside callback body.
		{
			Code: `
declare const m: { 1: string };
declare function run(f: (x: 1) => void): void;
declare function use(s: string): void;
run((x = 2) => {
  use(m[x]);
});
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type error typed assigned to a parameter of type `string`.",
				Line:      6,
				Column:    7,
				EndLine:   6,
				EndColumn: 11,
			}},
		},
		// Generic contextual inference with unsafe inner expressions: foo(id(anyVal)), foo(id(new Set<any>())),
		// foo(id(new Map())), foo({ a: id<number>(anyVal) }), and takeTuple([1, id(anyVal)]).
		{
			Code: `
declare const anyVal: any;
declare function id<T>(x: T): T;
declare function takeNum(x: number): void;
declare function takeSet(x: Set<string>): void;
declare function takeMap(x: Map<string, string>): void;
declare function takeObj(o: { a: number }): void;
declare function takeTuple(t: [number, string]): void;

takeNum(id(anyVal));
takeSet(id(new Set<any>()));
takeMap(id(new Map()));
takeObj({ a: id<number>(anyVal) });
takeTuple([1, id(anyVal)]);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 10, Column: 9, EndLine: 10, EndColumn: 19},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `Set<any>` assigned to a parameter of type `Set<string>`.", Line: 11, Column: 9, EndLine: 11, EndColumn: 27},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `Map<any, any>` assigned to a parameter of type `Map<string, string>`.", Line: 12, Column: 9, EndLine: 12, EndColumn: 22},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 13, Column: 25, EndLine: 13, EndColumn: 31},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `[number, any]` assigned to a parameter of type `[number, string]`.", Line: 14, Column: 11, EndLine: 14, EndColumn: 26},
			},
		},
		// Overloaded calls with unsafe `any` and unsafe `TypeReference` arguments.
		{
			Code: `
declare const anyVal: any;
declare function overloaded(x: string): void;
declare function overloaded(x: Set<string>): void;
overloaded(anyVal);
overloaded(new Set<any>());
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `string`.", Line: 5, Column: 12, EndLine: 5, EndColumn: 18},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `Set<any>` assigned to a parameter of type `Set<string>`.", Line: 6, Column: 12, EndLine: 6, EndColumn: 26},
			},
		},
		// Tagged template with >8 spans (exceeds stack buffer) reports exact span and parameter type.
		{
			Code: `
declare const anyVal: any;
declare function tag(
  strings: TemplateStringsArray,
  a: number,
  b: number,
  c: number,
  d: number,
  e: number,
  f: number,
  g: number,
  h: number,
  i: string,
): void;
tag` + "`${1}${2}${3}${4}${5}${6}${7}${8}${anyVal}`" + `;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type `any` assigned to a parameter of type `string`.",
				Line:      15,
				Column:    39,
				EndLine:   15,
				EndColumn: 45,
			}},
		},
		// Unsafe call nested inside a skipped non-context-sensitive arrow function must still report.
		{
			Code: `
declare const anyVal: any;
declare function run(cb: () => void): void;
declare function takeNum(n: number): void;
run(() => {
  takeNum(anyVal);
});
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type `any` assigned to a parameter of type `number`.",
				Line:      6,
				Column:    11,
				EndLine:   6,
				EndColumn: 17,
			}},
		},
		// JSDoc casts in JS files on unary, void, object, array, string-concat, template, and unparenthesized arrow must NOT be skipped.
		{
			FileName: "no_unsafe_argument_jsdoc_casts.js",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
/** @param {number} n */
function takeNum(n) {}
/** @param {number[]} xs */
function takeArr(xs) {}
takeNum(/** @type {any} */ (-1));
takeNum(/** @type {any} */ (void 0));
takeNum(/** @type {any} */ ({ a: 1 }));
takeNum(/** @type {any} */ ([1]));
takeNum(/** @type {any} */ ('a' + 1));
takeNum(/** @type {any} */ ('a') + 1);
takeNum(/** @satisfies {MissingType} */ (1));
takeArr([/** @type {any} */ (1)]);
takeNum(/** @type {any} */ (() => {}));
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Line: 6},
				{MessageId: "unsafeArgument", Line: 7},
				{MessageId: "unsafeArgument", Line: 8},
				{MessageId: "unsafeArgument", Line: 9},
				{MessageId: "unsafeArgument", Line: 10},
				{MessageId: "unsafeArgument", Line: 11},
				{MessageId: "unsafeArgument", Line: 12},
				{MessageId: "unsafeArgument", Line: 13},
				{MessageId: "unsafeArgument", Line: 14},
			},
		},
		// Finding 1 FN lock-ins: single-signature generic inner call whose constraint
		// falls back to `any[]` must still report across CallExpression, NewExpression,
		// TaggedTemplateExpression, array literals, and contextual-spine wrappers.
		{
			Code: `
declare function takeNumbers(xs: number[]): void;
declare function takeArrays(xs: number[][]): void;
declare class Box { constructor(xs: number[]); }
declare function tag(strings: TemplateStringsArray, xs: number[]): void;
declare function coerce<T extends any[]>(x: T): T;
declare const s: string;
declare const cond: boolean;
declare const maybeArr: number[] | undefined;

takeNumbers(coerce(s));
new Box(coerce(s));
tag` + "`${coerce(s)}`" + `;
takeArrays([coerce(s)]);
takeNumbers(cond ? coerce(s) : [1]);
takeNumbers(maybeArr ?? coerce(s));
takeNumbers(true && coerce(s));
takeNumbers((0, coerce(s)));
takeNumbers(coerce(s)!);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 11, Column: 13, EndLine: 11, EndColumn: 22},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 12, Column: 9, EndLine: 12, EndColumn: 18},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 13, Column: 7, EndLine: 13, EndColumn: 16},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[][]` assigned to a parameter of type `number[][]`.", Line: 14, Column: 12, EndLine: 14, EndColumn: 23},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 15, Column: 13, EndLine: 15, EndColumn: 35},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 16, Column: 13, EndLine: 16, EndColumn: 34},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 17, Column: 13, EndLine: 17, EndColumn: 30},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 18, Column: 14, EndLine: 18, EndColumn: 26},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 19, Column: 13, EndLine: 19, EndColumn: 23},
			},
		},
		// Excess arguments after signature is already loaded (both fixed-only and after variable-length tuple spread).
		{
			Code: `
declare const anyVal: any;
declare function oneArg(a: number): void;
declare const varTuple: [number, ...number[]];
oneArg(anyVal, 1 as any, 2 as any);
oneArg(...varTuple, anyVal);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `number`.", Line: 5, Column: 8, EndLine: 5, EndColumn: 14},
			},
		},
		// Tuple spread with leading safe elements followed by unsafe element still checks cursor accurately.
		{
			Code: `
declare const anyVal: any;
declare function takeThree(a: number, b: Set<string>, c: boolean): void;
const tuple = [1, new Set<string>(), anyVal] as const;
takeThree(...tuple);
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeTupleSpread",
				Message:   "Unsafe spread of a tuple type. The argument is of type `any` and is assigned to a parameter of type `boolean`.",
				Line:      5,
				Column:    11,
				EndLine:   5,
				EndColumn: 19,
			}},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeArgumentRule, validCases, invalidCases)
}

func TestNoUnsafeArgumentDoesNotPoisonInnerGenericConstraint(t *testing.T) {
	t.Parallel()

	// Verifies that running no-unsafe-argument on outer calls wrapping a
	// single-signature generic inner call (`coerce(s)`) does NOT cache a
	// poisoned signature via re-entrant InferenceFlagsNoConstraintChecks.
	// A sibling rule querying GetTypeAtLocation(coerce(s)) afterwards on the
	// same TypeChecker must observe `any[]`, never `string`.
	const fileName = "inner_generic_constraint_no_poison.ts"
	const code = `
declare function takeUnknown(x: unknown): void;
declare function takeObj(o: { xs: number[] }): void;
declare function takeCb(cb: () => number[]): void;
declare function coerce<T extends any[]>(x: T): T;
declare const s: string;

takeUnknown(coerce(s));
takeObj({ xs: coerce(s) });
takeCb(() => coerce(s));
`

	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, fileName)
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

	lintProg := lintprogram.NewFromCompiler(program)
	var observedTypes []string
	var reported []rule.RuleDiagnostic

	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintProg,
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:             NoUnsafeArgumentRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnsafeArgumentRule.Run(ctx, nil)
					},
				},
				{
					Name:             "verify-sibling-checker-state",
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return rule.RuleListeners{
							ast.KindCallExpression: func(node *ast.Node) {
								if ast.IsIdentifier(node.Expression()) && node.Expression().Text() == "coerce" {
									observedTypes = append(observedTypes, ctx.TypeChecker.TypeToString(ctx.TypeChecker.GetTypeAtLocation(node)))
								}
							},
						}
					},
				},
			}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(diagnostic rule.RuleDiagnostic) {
				reported = append(reported, diagnostic)
			},
		},
	})

	if len(reported) != 0 {
		t.Fatalf("expected 0 diagnostics, got %#v", reported)
	}
	want := []string{"any[]", "any[]", "any[]"}
	if !slices.Equal(observedTypes, want) {
		t.Fatalf("sibling rule observed coerce(s) types %v, want %v (cached signature poisoned!)", observedTypes, want)
	}
}

func TestNoUnsafeArgumentRound2Regressions(t *testing.T) {
	validCases := []rule_tester.ValidTestCase{
		// Finding 1: React/TSX callbacks across JsxAttribute, intrinsic elements,
		// generic components, JsxSpreadAttribute, render-prop children, nested
		// arrows, logical/conditional/new/tagged-template/template/array/spread/
		// unary/binary/object-literal calls must have 0 false positives.
		{
			Tsx: true,
			Code: `
declare global {
  namespace JSX {
    interface Element { _jsx: true }
    interface ElementChildrenAttribute { children: {} }
    interface IntrinsicElements {
      div: { onClick?: (e: { target?: { value: string }; current?: { name: string } }) => void };
    }
  }
}
declare function Comp(props: {
  onEvent?: (p: { data?: { id: string; obj?: { a: number } } }) => void;
  onTuple?: (p: [{ id: string }?]) => void;
  onNested?: (p: { a?: { b?: { id: string } } }) => void;
  onParam?: (p?: { id: string }) => void;
  children?: ((p: { data?: { id: string } }) => JSX.Element | null) | string;
}): JSX.Element;
declare function GenComp<T>(props: {
  value: T;
  onChange: (p: { data?: T }) => void;
  onDirect: (x: T) => void;
}): JSX.Element;
declare function useOpt(s: string | undefined): void;
declare function useStr(s: string): void;
declare function takeObj(o: { id?: string }): void;
declare function takeArr(xs: (string | undefined)[]): void;
declare function takeSpread(...xs: (string | undefined)[]): void;
declare function takeTuple(t: readonly [string | undefined]): void;
declare function takeBool(b: boolean): void;
declare function tag(s: TemplateStringsArray, x: string | undefined): void;
declare class Box { constructor(x: string | undefined); }
declare const cond: boolean;

export const a1 = <Comp onEvent={(p) => { if (p.data) useStr(p.data.id); }} />;
export const a2 = <Comp onEvent={({ data }) => { if (data) useStr(data.id); }} />;
export const a3 = <Comp onEvent={({ data = {} }) => { useOpt(data.id); }} />;
export const a4 = <Comp onTuple={([item = {}]) => { useOpt(item.id); }} />;
export const a5 = <Comp onNested={({ a: { b = {} } = {} }) => { useOpt(b.id); }} />;
export const a6 = <Comp onParam={(p = {}) => { useOpt(p.id); }} />;
export const a7 = <GenComp value={{ id: 'ok' }} onChange={({ data = {} }) => { useOpt(data.id); }} onDirect={(x) => { useStr(x.id); }} />;
export const a8 = <div onClick={({ target = {} }) => { useOpt(target.value); }} />;
export const a9 = <Comp>{({ data = {} }) => { useOpt(data.id); return null; }}</Comp>;
export const a10 = <Comp {...{ onEvent: ({ data = {} }) => { useOpt(data.id); } }} />;
export const a11 = <Comp {...{ onEvent: ({ data = {} }) => { useOpt(data.id); } }}>hello</Comp>;
export const a12 = <Comp onEvent={({ data = {} }) => {
  const inner = () => { useOpt(data.id); };
  inner();
  takeObj(data);
  takeArr([data.id]);
  useStr(` + "`${data.id}`" + `);
  takeSpread(...[data.id]);
  takeTuple([data.id] as const);
  useOpt(data.id || 'x');
  useOpt(data.id ?? 'x');
  useOpt(cond ? data.id : 'x');
  takeBool(!data.id);
  useStr('p_' + data.id);
  tag` + "`${data.id}`" + `;
  new Box(data.id);
}} />;
export function App(): JSX.Element {
  return <Comp onEvent={({ data = {} }) => { useOpt(data.id); }} />;
}
`,
		},
		// Finding 2: ClassExpression static initializer, generator yield, annotated-return
		// parameter default, and object setter default must NOT skip generic constraint checks (FP lock-in).
		{
			Code: `
declare function takeSet(s: Set<string>): void;
declare function coerceNum<T extends number>(x: T): T;
declare const bad: Set<any>;
declare const cond: boolean;
declare const nev: never;
declare function takeCtorGen<T extends { x: Set<string> }>(c: T): T;
declare function takeCtorArr<T extends { x: Set<string> }>(xs: T[]): T;
declare function takeCtorObj<T extends { x: Set<string> }>(o: { C: T }): T;
declare function takeCtorMaker<T extends { x: Set<string> }>(f: () => T): T;
declare function takeCtorSpread<T extends { x: Set<string> }>(...cs: [T]): T;
declare function takeGenConstrained<T extends () => Generator<Set<string>>>(f: T): T extends () => Generator<infer Y> ? Y : never;
declare function takeCbConstrained<T extends (x?: Set<string>) => void>(f: T): Parameters<T>[0];

const c1 = takeCtorGen(class { static x = coerceNum(bad); });
takeSet(c1.x);
const c3 = takeCtorGen(cond ? class { static x = coerceNum(bad); } : nev);
takeSet(c3.x);
const c4 = takeCtorArr([class { static x = coerceNum(bad); }]);
takeSet(c4.x);
const c5 = takeCtorObj({ C: class { static x = coerceNum(bad); } });
takeSet(c5.x);
const c6 = takeCtorMaker(() => class { static x = coerceNum(bad); });
takeSet(c6.x);
const c7 = takeCtorSpread(...[class { static x = coerceNum(bad); }]);
takeSet(c7.x);
takeSet(takeGenConstrained(function* () { yield coerceNum(bad); }));
takeSet(takeCbConstrained((x = coerceNum(bad)): void => {})!);
takeSet(takeCbConstrained((x = coerceNum(bad)) => {})!);
`,
		},
	}

	invalidCases := []rule_tester.InvalidTestCase{
		// Finding 1: JSX callback parameter default widening error must STILL report `error typed`.
		{
			Tsx: true,
			Code: `
declare global {
  namespace JSX {
    interface Element { _jsx: true }
  }
}
declare function Comp(props: { onNum?: (x: 1) => void }): JSX.Element;
declare function useStr(s: string): void;
declare const m: { 1: string };
export const bad = <Comp onNum={(x = 2) => { useStr(m[x]); }} />;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unsafeArgument",
				Message:   "Unsafe argument of type error typed assigned to a parameter of type `string`.",
				Line:      10,
				Column:    53,
				EndLine:   10,
				EndColumn: 57,
			}},
		},
		// Finding 2: ClassExpression static initializer FN lock-ins (`coerceArr<T extends any[]>`
		// must fall back to `any[]` and report `any[]` -> `number[]`, not stay poisoned to `Set<any>` / `string`),
		// and write-only setter default in `takeSetter` matches upstream `any` -> `Set<string>`.
		{
			Code: `
declare function takeNumbers(xs: number[]): void;
declare function takeSet(s: Set<string>): void;
declare function coerceNum<T extends number>(x: T): T;
declare function coerceArr<T extends any[]>(x: T): T;
declare const bad: Set<any>;
declare const s: string;
declare const cond: boolean;
declare const nev: never;
declare function takeCtorGen2<T extends { x: number[] }>(c: T): T;
declare function takeSetter<T extends { x: Set<string> }>(o: T): T['x'];

const c1 = takeCtorGen2(class { static x = coerceArr(bad); });
takeNumbers(c1.x);
const c2 = takeCtorGen2(class { static x = coerceArr(s); });
takeNumbers(c2.x);
const c3 = takeCtorGen2(cond ? class { static x = coerceArr(s); } : nev);
takeNumbers(c3.x);
takeSet(takeSetter({ set x(v = coerceNum(bad)) {} }));
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 14, Column: 13, EndLine: 14, EndColumn: 17},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 16, Column: 13, EndLine: 16, EndColumn: 17},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[]` assigned to a parameter of type `number[]`.", Line: 18, Column: 13, EndLine: 18, EndColumn: 17},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any` assigned to a parameter of type `Set<string>`.", Line: 19, Column: 9, EndLine: 19, EndColumn: 53},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeArgumentRule, validCases, invalidCases)
}

func TestNoUnsafeArgumentJsxCallbackDoesNotPoisonSiblingFlowCache(t *testing.T) {
	t.Parallel()

	// Verifies that running no-unsafe-argument inside JSX callbacks does NOT
	// poison checker.flowTypeCache[data.obj] with stale first-pass errorType
	// before sibling rules (e.g. restrict-template-expressions, no-base-to-string,
	// restrict-plus-operands) query GetTypeAtLocation(data.obj).
	const fileName = "jsx_callback_flow_cache_no_poison.tsx"
	const code = `
declare global {
  namespace JSX {
    interface Element { _jsx: true }
  }
}
declare function Comp(props: { onEvent?: (p: { data?: { obj: { a: number } } }) => void }): JSX.Element;
declare function takeStr(s: string): void;
declare function takeArr(xs: unknown[]): void;

export const x1 = <Comp onEvent={({ data = {} }) => { String(data.obj); }} />;
export const x2 = <Comp onEvent={({ data = {} }) => { takeStr(` + "`${data.obj}`" + `); }} />;
export const x3 = <Comp onEvent={({ data = {} }) => { takeArr([` + "`${data.obj}`" + `]); }} />;
export const x4 = <Comp onEvent={({ data = {} }) => { takeArr([data.obj]); }} />;
export const x5 = <Comp onEvent={({ data = {} }) => { takeStr('p_' + data.obj); }} />;
`

	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{entryPath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{
			Target: core.ScriptTargetES2020,
			Strict: core.TSTrue,
			Jsx:    core.JsxEmitPreserve,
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

	lintProg := lintprogram.NewFromCompiler(program)
	var observedTypes []string
	var reported []rule.RuleDiagnostic

	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintProg,
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:             NoUnsafeArgumentRule.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnsafeArgumentRule.Run(ctx, nil)
					},
				},
				{
					Name:             "verify-sibling-jsx-flow-cache",
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return rule.RuleListeners{
							ast.KindPropertyAccessExpression: func(node *ast.Node) {
								if ast.IsIdentifier(node.Expression()) && node.Expression().Text() == "data" && node.Name().Text() == "obj" {
									observedTypes = append(observedTypes, ctx.TypeChecker.TypeToString(ctx.TypeChecker.GetTypeAtLocation(node)))
								}
							},
						}
					},
				},
			}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(diagnostic rule.RuleDiagnostic) {
				reported = append(reported, diagnostic)
			},
		},
	})

	if len(reported) != 0 {
		t.Fatalf("expected 0 diagnostics, got %#v", reported)
	}
	want := []string{
		"{ a: number; } | undefined",
		"{ a: number; } | undefined",
		"{ a: number; } | undefined",
		"{ a: number; } | undefined",
		"{ a: number; } | undefined",
	}
	if !slices.Equal(observedTypes, want) {
		t.Fatalf("sibling rule observed data.obj types %v, want %v (flowTypeCache poisoned!)", observedTypes, want)
	}
}

func TestIsSafeTemplateSpanPartRejectsBigIntLiteral(t *testing.T) {
	t.Parallel()

	// Verifies Finding 3: TypeFlagsBigIntLiteral is rejected by isSafeTemplateSpanPart
	// so huge BigInt literals in template-literal contextual positions fall back to
	// Checker.checkTemplateExpression (which can return errorType on length overflow).
	const fileName = "bigint_template_span.ts"
	const code = `
const big = 12345678901234567890n;
const plain: bigint = 1n;
declare function takeTemplate(s: ` + "`n_${string}`" + `): void;
takeTemplate(` + "`n_${big}`" + `);
takeTemplate(` + "`n_${plain}`" + `);
`

	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, fileName)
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

	lintProg := lintprogram.NewFromCompiler(program)
	checkedBig := false
	checkedPlain := false

	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintProg,
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "verify-bigint-template-span-part",
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return rule.RuleListeners{
						ast.KindTemplateSpan: func(node *ast.Node) {
							expr := node.Expression()
							if !ast.IsIdentifier(expr) {
								return
							}
							exprType := ctx.TypeChecker.GetTypeAtLocation(expr)
							switch expr.Text() {
							case "big":
								checkedBig = true
								if isSafeTemplateSpanPart(exprType) {
									t.Errorf("isSafeTemplateSpanPart(12345678901234567890n) = true, want false")
								}
							case "plain":
								checkedPlain = true
								if !isSafeTemplateSpanPart(exprType) {
									t.Errorf("isSafeTemplateSpanPart(bigint) = false, want true")
								}
							}
						},
					}
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
	})

	if !checkedBig || !checkedPlain {
		t.Fatalf("expected both bigint spans checked (checkedBig=%v, checkedPlain=%v)", checkedBig, checkedPlain)
	}
}

func TestNoUnsafeArgumentExternalReviewRegressions(t *testing.T) {
	validCases := []rule_tester.ValidTestCase{
		// Issue 1 negative controls: single-element array literals with union
		// elements do not run UnionReductionSubtype across multiple elements,
		// so ESLint leaves `consume([row])` unreported; safe unions remain valid.
		{
			Code: `
declare function consume(rows: number[][]): void;
declare const row: number[] | any[];
consume([row]);

declare function consumeSets(sets: Set<string>[]): void;
declare const setUnion: Set<string> | Set<any>;
consumeSets([setUnion]);

declare function takeNumbers(xs: number[]): void;
declare const numOrStr: number | string;
takeNumbers([numOrStr, 1]);

declare function takeMatrix(rows: number[][]): void;
declare const safeRow: number[] | string[];
takeMatrix([safeRow, []]);
`,
		},
		// Issue 2: deeply shared 8-way `as const` tuple DAG passed to `unknown`
		// must stay fast without exponential traversal or false positives.
		{
			Code: `
const a = [1, 2, 3, 4, 5, 6, 7, 8] as const;
const b = [a, a, a, a, a, a, a, a] as const;
const c = [b, b, b, b, b, b, b, b] as const;
const d = [c, c, c, c, c, c, c, c] as const;
const e = [d, d, d, d, d, d, d, d] as const;
const f = [e, e, e, e, e, e, e, e] as const;
const g = [f, f, f, f, f, f, f, f] as const;
const h = [g, g, g, g, g, g, g, g] as const;
declare function output(x: unknown): void;
output(h);
output(h);
`,
		},
		// Issue 3 positive controls: when the outer callee is typed (not `any`),
		// resolving its signature checks `satisfies` arguments and contextually
		// types the inner callback before the nested call is visited.
		{
			Code: `
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;
declare function takeHandler(h: Handler): void;
declare function takeUnknown(x: unknown): void;

takeHandler((({ data = {} }) => { logId(data.id); }) satisfies Handler);
takeUnknown((({ data = {} }) => { logId(data.id); }) satisfies Handler);
takeUnknown([(({ data = {} }) => { logId(data.id); }) satisfies Handler]);
`,
		},
		// Unannotated-return block callbacks resolving block-local `satisfies`
		// variables (plus void/literal-returning blocks) and hoisted call inside
		// unary `!` must not false-positive on valid strict TypeScript.
		{
			Code: `
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;
declare function takeFn(fn: () => Handler): void;
declare function takeVoidFn(fn: () => void): void;
declare function takeNumFn(fn: () => number): void;
declare function takeStrFn(fn: () => 'ok'): void;
declare function takeAsync(fn: () => Promise<Handler>): void;
declare function takeObj(o: { m(): Handler }): void;
declare function takeArr(xs: Array<() => Handler>): void;
declare function takeBool(b: boolean): void;
declare const ev: { data?: { id: string } };

takeFn(() => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; });
takeAsync(async () => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; });
takeObj({ m() { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; } });
takeArr([() => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; }]);
takeBool(!(() => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; })());
(() => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; })()(ev);

takeVoidFn(() => { logId('ok'); });
takeVoidFn(() => { return; });
takeNumFn(() => { return 1; });
takeStrFn(() => { return 'ok' as const; });

takeBool(!make1());
function make1() {
  return (({ data = {} }) => { logId(data.id); }) satisfies Handler;
}
`,
		},
		// Forward-referenced callbacks passed through symbol-bearing wrappers
		// (shorthand/property objects, unary `!`/`typeof`, comparisons, string `+`,
		// arrays, type queries in `as`, or called directly as callee) must not skip
		// checking the referenced initializer or callee.
		{
			Code: `
declare function register(event: { handler: Handler }): void;
declare function takeBool(b: boolean): void;
declare function takeStr(s: string): void;
declare function takeArr(xs: Array<{ handler: Handler }>): void;
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;
type StrHandler = (s: string, event?: { data?: { id: string } }) => void;

function setup1() { register({ handler }); }
const handler = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup2() { register({ handler: h2 }); }
const h2 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup3() { takeBool(!h3); }
const h3 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup4() { takeStr(typeof h4); }
const h4 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup5() { takeBool(h5 === h6); }
const h5 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
const h6 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup6() { takeStr('p_' + h7); }
const h7 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup7() { takeArr([{ handler: h8 }]); }
const h8 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup8() { takeBool(!(1 as unknown as typeof h9)); }
const h9 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup9() { h10({ data: { id: 'x' } }); }
const h10 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function setup10() { h11('x'); }
const h11 = ((s, { data = {} } = {}) => { logId(data.id); }) satisfies StrHandler;
`,
		},
		// Explicit type arguments on calls, `new`, and tagged templates must
		// resolve the call signature before skipping safe arguments so type
		// queries like `typeof h` inside `node.TypeArguments()` are evaluated.
		{
			Code: `
declare function fn<T>(n: number): void;
declare function fnBool<T>(b: boolean): void;
declare function fnArr<T>(xs: number[]): void;
declare function fnStr<T>(s: string): void;
declare class Box<T> { constructor(n: number); }
declare function tag<T>(s: TemplateStringsArray, n: number): void;
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;
declare const n: number;
declare const s: string;

function t1() { fn<typeof h1>(n); }
const h1 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t2() { fnBool<typeof h2>(!0); }
const h2 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t3() { new Box<typeof h3>(n); }
const h3 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t4() { tag<typeof h4>` + "`${n}`" + `; }
const h4 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t5() { fn<keyof typeof h5>(n); }
const h5 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t6() { fnArr<typeof h6>([n]); }
const h6 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t7() { fnStr<typeof h7>(` + "`x_${s}`" + `); }
const h7 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;

function t8() { fnArr<typeof h8>([]); }
const h8 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
`,
		},
	}

	invalidCases := []rule_tester.InvalidTestCase{
		// Issue 1: array literal with union element `number[] | any[]` combined
		// with `[]` or `[1]` reduces via UnionReductionSubtype to `any[][]`.
		{
			Code: `
declare function consume(rows: number[][]): void;
declare function consume3(rows: number[][][]): void;
declare function consumeSets(sets: Set<string>[]): void;
declare const row: number[] | any[];
declare const rowWithBrand: (number[] & { tag?: 1 }) | any[];
declare const setUnion: Set<string> | Set<any>;

consume([row, []]);
consume([[], row]);
consume([row, [1]]);
consume3([[row, []], []]);
consume([rowWithBrand, []]);
consumeSets([setUnion, new Set<never>()]);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[][]` assigned to a parameter of type `number[][]`.", Line: 9, Column: 9, EndLine: 9, EndColumn: 18},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[][]` assigned to a parameter of type `number[][]`.", Line: 10, Column: 9, EndLine: 10, EndColumn: 18},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[][]` assigned to a parameter of type `number[][]`.", Line: 11, Column: 9, EndLine: 11, EndColumn: 19},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[][][]` assigned to a parameter of type `number[][][]`.", Line: 12, Column: 10, EndLine: 12, EndColumn: 25},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `any[][]` assigned to a parameter of type `number[][]`.", Line: 13, Column: 9, EndLine: 13, EndColumn: 27},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `Set<any>[]` assigned to a parameter of type `Set<string>[]`.", Line: 14, Column: 13, EndLine: 14, EndColumn: 41},
			},
		},
		// Issue 2: cyclic multi-branch TypeReferences must not poison cache for
		// intermediate cycle members when checked in sequence.
		{
			Code: `
type M1 = [M2[], M3[]];
type M2 = [M1[], string];
type M3 = [M2[], any];
type S1 = [S2[], S3[]];
type S2 = [S1[], string];
type S3 = [S2[], number];
declare const m1: M1;
declare const m2: M2;
declare function takeS1(x: S1): void;
declare function takeS2(x: S2): void;
takeS1(m1);
takeS2(m2);
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `M1` assigned to a parameter of type `S1`.", Line: 12, Column: 8, EndLine: 12, EndColumn: 10},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type `M2` assigned to a parameter of type `S2`.", Line: 13, Column: 8, EndLine: 13, EndColumn: 10},
			},
		},
		// Issue 3: `any`-typed callee must not eagerly evaluate `satisfies`,
		// callback, assignment, or `void` arguments before checking whether the
		// callee is `any` (and `void` defers its operand even on typed callees),
		// matching ESLint & origin/main parity.
		{
			Code: `
declare const register: any;
declare function takeVoid(v: void): void;
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;
declare let savedHandler: Handler;

register((({ data = {} }) => { logId(data.id); }) satisfies Handler);
register({ h: (({ data = {} }) => { logId(data.id); }) satisfies Handler });
register([(({ data = {} }) => { logId(data.id); }) satisfies Handler]);
register(...([(({ data = {} }) => { logId(data.id); }) satisfies Handler]));
register(savedHandler = ({ data = {} }) => { logId(data.id); });
register(void ((({ data = {} }) => { logId(data.id); }) satisfies Handler));
new register((({ data = {} }) => { logId(data.id); }) satisfies Handler);
register` + "`${(({ data = {} }) => { logId(data.id); }) satisfies Handler}`" + `;
takeVoid(void ((({ data = {} }) => { logId(data.id); }) satisfies Handler));
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 8, Column: 38, EndLine: 8, EndColumn: 45},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 9, Column: 43, EndLine: 9, EndColumn: 50},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 10, Column: 39, EndLine: 10, EndColumn: 46},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 11, Column: 43, EndLine: 11, EndColumn: 50},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 12, Column: 52, EndLine: 12, EndColumn: 59},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 13, Column: 44, EndLine: 13, EndColumn: 51},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 14, Column: 42, EndLine: 14, EndColumn: 49},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 15, Column: 40, EndLine: 15, EndColumn: 47},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 16, Column: 44, EndLine: 16, EndColumn: 51},
			},
		},
		// Unannotated-return block callback and all 7 hoisted call-in-arg forms
		// inside an `any`-typed call must check callee first and preserve
		// upstream/origin-main diagnostics inside the inner callbacks (and
		// uncalled `!(() => { ... })` does not invoke the block return type).
		{
			Code: `
declare const register: any;
declare function takeBool(b: boolean): void;
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;

register(() => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; });
takeBool(!(() => { const h = (({ data = {} }) => { logId(data.id); }) satisfies Handler; return h; }));
register` + "`${make1()}`" + `;
register([make2().h]);
register(make3().h);
register(make4()[0]);
register(make5() && 1);
register(make6() ? 1 : 2);
register((make7(), 1));

function make1() { return (({ data = {} }) => { logId(data.id); }) satisfies Handler; }
function make2() { return { h: (({ data = {} }) => { logId(data.id); }) satisfies Handler }; }
function make3() { return { h: (({ data = {} }) => { logId(data.id); }) satisfies Handler }; }
function make4() { return [(({ data = {} }) => { logId(data.id); }) satisfies Handler] as const; }
function make5() { return (({ data = {} }) => { logId(data.id); }) satisfies Handler; }
function make6() { return (({ data = {} }) => { logId(data.id); }) satisfies Handler; }
function make7() { return (({ data = {} }) => { logId(data.id); }) satisfies Handler; }
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 7, Column: 56, EndLine: 7, EndColumn: 63},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 8, Column: 58, EndLine: 8, EndColumn: 65},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 17, Column: 55, EndLine: 17, EndColumn: 62},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 18, Column: 60, EndLine: 18, EndColumn: 67},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 19, Column: 60, EndLine: 19, EndColumn: 67},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 20, Column: 56, EndLine: 20, EndColumn: 63},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 21, Column: 55, EndLine: 21, EndColumn: 62},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 22, Column: 55, EndLine: 22, EndColumn: 62},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 23, Column: 55, EndLine: 23, EndColumn: 62},
			},
		},
		// Any-typed callee must be checked before querying forward-referenced
		// identifiers, member/element accesses, spreads, arrays, templates,
		// objects, or unary expressions so upstream diagnostics on inner callbacks
		// are preserved.
		{
			Code: `
declare const register: any;
declare function logId(id: string | undefined): void;
type Handler = (event: { data?: { id: string } }) => void;

function setup1() { register(handler); }
const handler = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
function setup2() { register(obj.prop); }
const obj = { prop: (({ data = {} }) => { logId(data.id); }) satisfies Handler };
function setup3() { register(arr[0]); }
const arr = [(({ data = {} }) => { logId(data.id); }) satisfies Handler] as const;
function setup4() { register(...arr4); }
const arr4 = [(({ data = {} }) => { logId(data.id); }) satisfies Handler] as const;
function setup5() { register([h5]); }
const h5 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
function setup6() { register(` + "`${h6}`" + `); }
const h6 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
function setup7() { register({ h7 }); }
const h7 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
function setup8() { register(!h8); }
const h8 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
function setup9() { register<typeof h9>(!0); }
const h9 = (({ data = {} }) => { logId(data.id); }) satisfies Handler;
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 7, Column: 45, EndLine: 7, EndColumn: 52},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 9, Column: 49, EndLine: 9, EndColumn: 56},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 11, Column: 42, EndLine: 11, EndColumn: 49},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 13, Column: 43, EndLine: 13, EndColumn: 50},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 15, Column: 40, EndLine: 15, EndColumn: 47},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 17, Column: 40, EndLine: 17, EndColumn: 47},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 19, Column: 40, EndLine: 19, EndColumn: 47},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 21, Column: 40, EndLine: 21, EndColumn: 47},
				{MessageId: "unsafeArgument", Message: "Unsafe argument of type error typed assigned to a parameter of type `string | undefined`.", Line: 23, Column: 40, EndLine: 23, EndColumn: 47},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeArgumentRule, validCases, invalidCases)
}

func TestNoUnsafeArgumentRemoveSubtypesOverflow(t *testing.T) {
	t.Parallel()

	// Verifies that isSafeArrayLiteralArg enforces maxSafeArrayUnionParts so
	// Checker.removeSubtypes complexity overflow (producing Array<errorType> ->
	// `any[]`) is never skipped — both for >1000 object-literal elements and
	// for a 2-element array `[u1, u2]` whose union constituents exceed 1000.
	var b strings.Builder
	b.WriteString("declare function consume(xs: { target: number }[]): void;\n")
	b.WriteString("declare function consumeObj(xs: object[]): void;\n")

	// 1. 1005-element safe object literal array -> removeSubtypes overflows.
	b.WriteString("consume([")
	for i := range 1005 {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("{ k")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(": ")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(" }")
	}
	b.WriteString("]);\n")

	// 2. Two 505-member object unions in a 2-element array [u1, u2] -> overflows.
	b.WriteString("type U1 = ")
	for i := range 505 {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString("{ a")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(": ")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(" }")
	}
	b.WriteString(";\ntype U2 = ")
	for i := range 505 {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString("{ b")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(": ")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(" }")
	}
	b.WriteString(";\ndeclare const u1: U1;\ndeclare const u2: U2;\nconsume([u1, u2]);\n")

	// 3. Negative control: small 20-element object literal array stays clean.
	b.WriteString("consumeObj([")
	for i := range 20 {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("{ s")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(": ")
		b.WriteString(strconv.Itoa(i))
		b.WriteString(" }")
	}
	b.WriteString("]);\n")

	diags := runNoUnsafeArgumentLenientProgram(t, "remove_subtypes_overflow.ts", map[string]string{
		"remove_subtypes_overflow.ts": b.String(),
	})
	if len(diags) != 2 {
		t.Fatalf("expected 2 unsafeArgument diagnostics for removeSubtypes overflow cases, got %d: %#v", len(diags), diags)
	}
	for i, d := range diags {
		if d.Message.Id != "unsafeArgument" {
			t.Errorf("diagnostic %d id = %q, want unsafeArgument (%q)", i, d.Message.Id, d.Message.Description)
		}
	}
}

func TestTypeRefMayContainAnyDagAndCycleBounds(t *testing.T) {
	t.Parallel()

	const fileName = "type_ref_dag_and_cycle_bounds.ts"
	var flatHuge strings.Builder
	flatHuge.WriteString("const flatHugeTuple = [")
	for i := range 300 {
		if i > 0 {
			flatHuge.WriteString(", ")
		}
		flatHuge.WriteString(strconv.Itoa(i))
	}
	flatHuge.WriteString("] as const;\n")

	code := `
const a = [1, 2, 3, 4, 5, 6, 7, 8] as const;
const b = [a, a, a, a, a, a, a, a] as const;
const c = [b, b, b, b, b, b, b, b] as const;
const d = [c, c, c, c, c, c, c, c] as const;
const e = [d, d, d, d, d, d, d, d] as const;
const f = [e, e, e, e, e, e, e, e] as const;
const g = [f, f, f, f, f, f, f, f] as const;
const h = [g, g, g, g, g, g, g, g] as const;

declare const anyVal: any;
const s1 = [1, 2, 3, 4] as const;
const s2 = [s1, s1] as const;
const s3 = [s2, s2] as const;
const s4 = [s3, s3] as const;
const badBranch = [s4, anyVal] as const;
const rootMixed = [s4, badBranch] as const;

type M1 = [M2[], M3[]];
type M2 = [M1[], string];
type M3 = [M2[], any];
declare const m1: M1;
declare const m2: M2;
declare const m3: M3;

const deepTuple = [[[[[[[[[[[[[[[[[[1]]]]]]]]]]]]]]]]]] as const;
const flatModerateTuple = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16] as const;
` + flatHuge.String() + `
const wideTuple = [
  [1] as const, [2] as const, [3] as const, [4] as const, [5] as const,
  [6] as const, [7] as const, [8] as const, [9] as const, [10] as const,
  [11] as const, [12] as const, [13] as const, [14] as const, [15] as const,
  [16] as const, [17] as const, [18] as const, [19] as const, [20] as const,
  [21] as const, [22] as const, [23] as const, [24] as const, [25] as const,
  [26] as const, [27] as const, [28] as const, [29] as const, [30] as const,
  [31] as const, [32] as const, [33] as const, [34] as const, [35] as const,
  [36] as const, [37] as const, [38] as const, [39] as const, [40] as const,
  [41] as const, [42] as const, [43] as const, [44] as const, [45] as const,
  [46] as const, [47] as const, [48] as const, [49] as const, [50] as const,
  [51] as const, [52] as const, [53] as const, [54] as const, [55] as const,
  [56] as const, [57] as const, [58] as const, [59] as const, [60] as const,
  [61] as const, [62] as const, [63] as const, [64] as const, [65] as const,
] as const;

declare function probe(x: unknown): void;
probe(h);
probe(b);
probe(rootMixed);
probe(s4);
probe(m1);
probe(m2);
probe(m3);
probe(deepTuple);
probe(wideTuple);
probe(flatModerateTuple);
probe(flatHugeTuple);
`

	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, fileName)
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

	lintProg := lintprogram.NewFromCompiler(program)
	typesByName := make(map[string]*checker.Type)
	var tc *checker.Checker

	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintProg,
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "collect-probe-types",
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					tc = ctx.TypeChecker
					return rule.RuleListeners{
						ast.KindCallExpression: func(node *ast.Node) {
							if !ast.IsIdentifier(node.Expression()) || node.Expression().Text() != "probe" {
								return
							}
							args := node.Arguments()
							if len(args) != 1 || !ast.IsIdentifier(args[0]) {
								return
							}
							typesByName[args[0].Text()] = ctx.TypeChecker.GetTypeAtLocation(args[0])
						},
					}
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
	})

	if tc == nil {
		t.Fatal("type checker was not captured")
	}
	for _, name := range []string{"h", "b", "rootMixed", "s4", "m1", "m2", "m3", "deepTuple", "wideTuple", "flatModerateTuple", "flatHugeTuple"} {
		if typesByName[name] == nil {
			t.Fatalf("missing type for %q", name)
		}
	}

	var cache typeRefAnyCache

	// 1. 8-level 8-wide shared tuple DAG: must finish in tiny bounded steps
	// (nowhere near 8^7 = 2,396,745) and populate the per-file cache.
	var stateH typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["h"], &cache, &stateH); got {
		t.Fatalf("typeRefMayContainAny(h) = true, want false")
	}
	if stateH.budgetExceeded || stateH.sawDeferred {
		t.Fatalf("typeRefMayContainAny(h) unexpected flags (budgetExceeded=%v, sawDeferred=%v, steps=%d, argChecks=%d)", stateH.budgetExceeded, stateH.sawDeferred, stateH.steps, stateH.argChecks)
	}
	if stateH.steps > 16 || stateH.argChecks > 128 {
		t.Fatalf("typeRefMayContainAny(h) took (steps=%d, argChecks=%d), want <= (16, 128)", stateH.steps, stateH.argChecks)
	}

	// Second lookup on `h` and shared subtree `b` must hit cache with 0 steps.
	var stateH2 typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["h"], &cache, &stateH2); got || stateH2.steps != 0 {
		t.Fatalf("cached typeRefMayContainAny(h) = (%v, steps=%d), want (false, 0)", got, stateH2.steps)
	}
	var stateB typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["b"], &cache, &stateB); got || stateB.steps != 0 {
		t.Fatalf("cached typeRefMayContainAny(b) = (%v, steps=%d), want (false, 0)", got, stateB.steps)
	}

	// 2. Shared DAG with `any` on one branch: rootMixed returns true and caches
	// only rootMixed; safe sibling s4 must NOT be poisoned to true.
	var stateMixed typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["rootMixed"], &cache, &stateMixed); !got {
		t.Fatalf("typeRefMayContainAny(rootMixed) = false, want true")
	}
	var stateS4 typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["s4"], &cache, &stateS4); got || stateS4.budgetExceeded {
		t.Fatalf("typeRefMayContainAny(s4) = (%v, budgetExceeded=%v), want (false, false)", got, stateS4.budgetExceeded)
	}

	// 3. Cyclic deferred TypeReferences conservatively return true without caching.
	for _, name := range []string{"m1", "m2", "m3"} {
		var st typeRefScanState
		if got := typeRefMayContainAnyWithState(tc, typesByName[name], &cache, &st); !got || !st.sawDeferred {
			t.Fatalf("typeRefMayContainAny(%s) = (%v, sawDeferred=%v), want (true, true)", name, got, st.sawDeferred)
		}
		if _, cached := cache.results[typesByName[name]]; cached {
			t.Fatalf("deferred type %s must not be cached", name)
		}
	}

	// 4. Depth cutoff on non-deferred tuple (depth 18 > maxTypeRefDepth):
	// returns true with budgetExceeded=true and is NOT cached.
	var stateDeep typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["deepTuple"], &cache, &stateDeep); !got || !stateDeep.budgetExceeded {
		t.Fatalf("typeRefMayContainAny(deepTuple) = (%v, budgetExceeded=%v, sawDeferred=%v), want (true, true, false)", got, stateDeep.budgetExceeded, stateDeep.sawDeferred)
	}
	if _, cached := cache.results[typesByName["deepTuple"]]; cached {
		t.Fatalf("budget-exceeded type deepTuple must not be cached")
	}

	// 5. Step cutoff on 65 distinct non-deferred child tuples (> maxTypeRefSteps):
	// returns true with budgetExceeded=true, steps==maxTypeRefSteps, NOT cached.
	var stateWide typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["wideTuple"], &cache, &stateWide); !got || !stateWide.budgetExceeded || stateWide.steps != maxTypeRefSteps {
		t.Fatalf("typeRefMayContainAny(wideTuple) = (%v, budgetExceeded=%v, steps=%d), want (true, true, %d)", got, stateWide.budgetExceeded, stateWide.steps, maxTypeRefSteps)
	}
	if _, cached := cache.results[typesByName["wideTuple"]]; cached {
		t.Fatalf("budget-exceeded type wideTuple must not be cached")
	}

	// 6. Moderate flat tuple (16 primitive elements >= typeRefVisitedMinSteps):
	// returns false and caches root even without allocating visited map.
	var stateFlatMod typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["flatModerateTuple"], &cache, &stateFlatMod); got || stateFlatMod.budgetExceeded || stateFlatMod.argChecks != 16 {
		t.Fatalf("typeRefMayContainAny(flatModerateTuple) = (%v, budgetExceeded=%v, argChecks=%d), want (false, false, 16)", got, stateFlatMod.budgetExceeded, stateFlatMod.argChecks)
	}
	var stateFlatMod2 typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["flatModerateTuple"], &cache, &stateFlatMod2); got || stateFlatMod2.steps != 0 || stateFlatMod2.argChecks != 0 {
		t.Fatalf("cached typeRefMayContainAny(flatModerateTuple) = (%v, steps=%d, argChecks=%d), want (false, 0, 0)", got, stateFlatMod2.steps, stateFlatMod2.argChecks)
	}

	// 7. Flat huge tuple (300 primitive elements > maxTypeRefArgChecks):
	// exceeds argChecks budget immediately in O(1) without scanning all 300 elements,
	// returns true with budgetExceeded=true, and is NOT cached.
	var stateFlatHuge typeRefScanState
	if got := typeRefMayContainAnyWithState(tc, typesByName["flatHugeTuple"], &cache, &stateFlatHuge); !got || !stateFlatHuge.budgetExceeded || stateFlatHuge.steps != 1 || stateFlatHuge.argChecks != 0 {
		t.Fatalf("typeRefMayContainAny(flatHugeTuple) = (%v, budgetExceeded=%v, steps=%d, argChecks=%d), want (true, true, 1, 0)", got, stateFlatHuge.budgetExceeded, stateFlatHuge.steps, stateFlatHuge.argChecks)
	}
	if _, cached := cache.results[typesByName["flatHugeTuple"]]; cached {
		t.Fatalf("budget-exceeded type flatHugeTuple must not be cached")
	}
}
