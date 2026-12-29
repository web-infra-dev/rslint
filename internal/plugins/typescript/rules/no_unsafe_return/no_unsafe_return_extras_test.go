package no_unsafe_return

import (
	"context"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoUnsafeReturnFastPathBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeReturnRule, []rule_tester.ValidTestCase{
		{
			// Safe non-TypeReference values (objects, unions, functions, non-generic instances)
			// and safe TypeReferences (arrays, collections, nested/recursive generics) in sync/async functions.
			Code: `
interface Plain { value: number }
type RecursiveArray = Array<RecursiveArray>;
type BoxA = [BoxB];
type BoxB = [BoxA];
type SharedCycle = [CycleA, CycleB];
type CycleA = [CycleB];
type CycleB = [CycleC];
type CycleC = [CycleB];
declare const plain: Plain;
declare const unionVal: Set<any> | null;
declare const recArr: RecursiveArray;
declare const boxA: BoxA;
declare const sharedCycle: SharedCycle;

function syncLiterals() {
  if (Math.random() > 0.5) return 1;
  if (Math.random() > 0.5) return (1);
  if (Math.random() > 0.5) return 'ok';
  if (Math.random() > 0.5) return ` + "`plain`" + `;
  if (Math.random() > 0.5) return true;
  if (Math.random() > 0.5) return false;
  return null;
}

const arrowObj = (): { a: number } => ({ a: 1 });
const arrowPlain = (): Plain => plain;
const arrowUnion = (): Set<string> | null => unionVal;
const arrowFn = () => (x: number) => x + 1;
const arrowSafeGeneric = (): Set<Set<string>> => new Set([new Set(['a'])]);
const arrowRec = (): RecursiveArray => recArr;
const arrowMutualRec = (): BoxA => boxA;
const arrowSharedCycle = (): SharedCycle => sharedCycle;

async function asyncSafe() {
  if (Math.random() > 0.5) return 1;
  if (Math.random() > 0.5) return { a: 1 };
  if (Math.random() > 0.5) return new Set<string>();
  return recArr;
}
`,
		},
		{
			// Non-async functions returning Promise<any> or a thenable extending Promise<any>
			// remain suppressed even when the declared return type is Promise<string>.
			Code: `
declare const promiseAny: Promise<any>;
function syncPromiseAny(): Promise<string> {
  return promiseAny;
}
function syncPromiseAnyInferred() {
  return promiseAny;
}

interface Alias<T> extends Promise<any> {
  tag: T;
}
declare const aliasVal: Alias<number>;
function syncAlias(): Alias<number> {
  return aliasVal;
}

interface CustomThenable<T> extends Promise<T> {
  custom: true;
}
declare const customThenableAny: CustomThenable<any>;
function syncCustomThenable(): CustomThenable<string> {
  return customThenableAny;
}
`,
		},
		{
			// Deferred recursive conditional types returned to `unknown` / `Promise<unknown>`
			// must not eagerly expand type arguments.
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

function getPacket(): unknown {
  return packet;
}
function getBox(): unknown {
  return box;
}
async function getPacketAsync(): Promise<unknown> {
  return packet;
}
async function getBoxAsync(): Promise<unknown> {
  return box;
}
`,
		},
		{
			// Expansive deferred recursive generics must stay bounded without overflowing
			// recursion/instantiation limits.
			Code: `
type Inf<T> = [Inf<[T]>];
declare const x: Inf<string>;
function id(): Inf<string> {
  return x;
}
function idInferred() {
  return x;
}

type Tree<T> = [Tree<[T]>, Tree<[T]>];
declare const t: Tree<string>;
function id2(): Tree<string> {
  return t;
}
function id2Inferred() {
  return t;
}
`,
		},
		{
			// Two union branches reaching the same `any` via depth-2 thenable recursion:
			// matches upstream visited semantics (first branch visits `any` and returns
			// PromiseAny != Any, so the second branch treats `any` as already visited -> Safe).
			Code: `
type Payload = Promise<any> & { then: any };

async function read(value: Promise<Payload> | PromiseLike<any>) {
  return value;
}
`,
		},
	}, []rule_tester.InvalidTestCase{
		{
			// Deeply nested and recursive TypeReferences containing `any` must still report.
			Code: `
type RecWithAny = [RecWithAny, any];
declare const recWithAny: RecWithAny;
function returnRec(): [RecWithAny, string] {
  return recWithAny;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 5, Column: 3},
			},
		},
		{
			// Async function returning a non-TypeReference thenable (object literal) yielding `any`.
			Code: `
async function asyncObjThenable() {
  return {
    then(resolve: (value: any) => void) {
      resolve(1);
    },
  };
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 3, Column: 3},
			},
		},
		{
			// Async function returning a non-generic interface extending Promise<any>.
			Code: `
interface NonGenericThenable extends Promise<any> {
  tag: true;
}
declare const thenable: NonGenericThenable;
async function asyncNonGenericThenable() {
  return thenable;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 7, Column: 3},
			},
		},
		{
			// Async function returning Promise<Set<any>> assigned to Promise<Set<string>>.
			Code: `
async function asyncNestedUnsafeGeneric(): Promise<Set<string>> {
  return Promise.resolve(new Set<any>());
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 3, Column: 3},
			},
		},
		{
			// Literal inside a `with` statement is typed as error (`any`) by the checker
			// and must not be skipped by the literal fast path.
			TSConfig: "tsconfig.unstrict.json",
			Code: `
function withReturn(obj: any) {
  with (obj) {
    return 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 4, Column: 5},
			},
		},
		{
			// JSDoc `@type {any}` cast on a parenthesized literal must not be skipped
			// by the parenthesized literal fast path.
			FileName: "file.mjs",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
function jsdocAnyReturn() {
  return /** @type {any} */ (1);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 3, Column: 3},
			},
		},
		{
			// Non-async function returning Set<any> to Set<string> must still report unsafeReturnAssignment.
			Code: `
declare const setAny: Set<any>;
function syncSetAny(): Set<string> {
  return setAny;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 4, Column: 3},
			},
		},
		{
			// Non-async function returning Promise<Set<any>> to Promise<Set<string>> must still report
			// unsafeReturnAssignment (unlike Promise<any>, DiscriminateAnyType returns Safe).
			Code: `
declare const promiseSetAny: Promise<Set<any>>;
function syncPromiseSetAny(): Promise<Set<string>> {
  return promiseSetAny;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 4, Column: 3},
			},
		},
		{
			// Standalone PromiseLike<any> still reports unsafeReturn in an async function.
			Code: `
async function readPromiseLikeAny(value: PromiseLike<any>) {
  return value;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 3, Column: 3},
			},
		},
	})
}

func TestNoUnsafeReturnDeferredRecursiveTypeDoesNotPoisonTypeCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name                  string
		fn                    string
		allowSemanticTS2589   bool
		requireSemanticTS2589 bool
	}{
		{
			name: "sync packet to unknown",
			fn:   "function getPacket(): unknown { return packet; }",
		},
		{
			name: "sync box to unknown",
			fn:   "function getBox(): unknown { return box; }",
		},
		{
			name: "async packet to Promise<unknown>",
			fn:   "async function getPacketAsync(): Promise<unknown> { return packet; }",
		},
		{
			// TypeScript itself checks Awaited<Box<Link>> on `return box` inside an
			// async function and emits a file-attached semantic TS2589. The rule must
			// still avoid recording a file-less global TS2589 that would silence TS2322.
			name:                  "async box to Promise<unknown>",
			fn:                    "async function getBoxAsync(): Promise<unknown> { return box; }",
			allowSemanticTS2589:   true,
			requireSemanticTS2589: true,
		},
		{
			// Sync return of a Promise<any>-extending generic carrying a deferred
			// recursive type argument must hit the !isAsync PromiseAny exemption
			// before comparing generic type arguments in IsUnsafeAssignment.
			name:                  "sync Job<any, Box<Link>> to Job<unknown, [unknown]>",
			fn:                    "interface Job<R, M> extends Promise<R> { readonly metadata: M }\ndeclare const job: Job<any, Box<Link>>;\nfunction getJob(): Job<unknown, [unknown]> { return job; }",
			allowSemanticTS2589:   true,
			requireSemanticTS2589: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const fileName = "deferred_recursive_return_typecheck.ts"
			code := `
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

` + tc.fn + `

const mustBeNumber: number = "bad";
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
			lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
				Programs:         []*lintprogram.Program{lintProg},
				TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
				SingleThreaded:   true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             NoUnsafeReturnRule.Name,
						Severity:         rule.SeverityError,
						RequiresTypeInfo: true,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return NoUnsafeReturnRule.Run(ctx, nil)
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

			ctx := context.Background()
			if globals := program.GetGlobalDiagnostics(ctx); len(globals) != 0 {
				var msgs []string
				for _, g := range globals {
					msgs = append(msgs, g.String())
				}
				t.Fatalf("expected no global diagnostics (no file-less TS2589), got %v", msgs)
			}

			hasTS2322 := false
			hasSemanticTS2589 := false
			for _, d := range reported {
				if d.RuleName == NoUnsafeReturnRule.Name {
					t.Errorf("unexpected %s diagnostic: %#v", NoUnsafeReturnRule.Name, d)
				}
				if d.RuleName == "TypeScript(TS2589)" {
					if !tc.allowSemanticTS2589 || d.SourceFile == nil {
						t.Errorf("unexpected TS2589 diagnostic from linter: %#v", d)
					} else {
						hasSemanticTS2589 = true
					}
				}
				if d.RuleName == "TypeScript(TS2322)" {
					hasTS2322 = true
				}
			}
			if !hasTS2322 {
				t.Fatalf("expected TypeScript(TS2322) to be reported under --type-check, got %#v", reported)
			}
			if tc.requireSemanticTS2589 && !hasSemanticTS2589 {
				t.Fatalf("expected file-attached TypeScript(TS2589) under --type-check, got %#v", reported)
			}

			noEmitHasTS2322 := false
			for _, d := range lintProg.NoEmitDiagnostics(ctx) {
				if d.Code() == 2589 && (!tc.allowSemanticTS2589 || d.File() == nil) {
					t.Errorf("unexpected TS2589 in NoEmitDiagnostics: %s", d.String())
				}
				if d.Code() == 2322 {
					noEmitHasTS2322 = true
				}
			}
			if !noEmitHasTS2322 {
				t.Fatalf("expected TS2322 in NoEmitDiagnostics")
			}
			semanticHasTS2322 := false
			for _, d := range program.GetSemanticDiagnostics(ctx, sourceFile) {
				if d.Code() == 2589 && (!tc.allowSemanticTS2589 || d.File() == nil) {
					t.Errorf("unexpected TS2589 in GetSemanticDiagnostics: %s", d.String())
				}
				if d.Code() == 2322 {
					semanticHasTS2322 = true
				}
			}
			if !semanticHasTS2322 {
				t.Fatalf("expected TS2322 in GetSemanticDiagnostics")
			}
		})
	}
}

func TestNoUnsafeReturnSyntacticAndTypeRefFastPaths(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Safe TypeReferences (including inlined Array<T>), explicit `: any` / `: unknown`
		// on non-contextual functions/methods, and verified syntactic fast paths (sync & async).
		{
			Code: `
declare const anyVal: any;
declare let num: number;
declare const obj: { a?: number };
declare const strArr: string[];
declare const setArr: Set<string>[];
declare const safeMap: Map<string, number[]>;
declare function run<T>(cb: (p: { ad: { id: string } }) => T): T;

function syncFastPaths(): unknown {
  if (num > 0) return anyVal === 1;
  if (num > 1) return !anyVal;
  if (num > 2) return typeof anyVal;
  if (num > 3) return delete obj.a;
  if (num > 4) return +anyVal;
  if (num > 5) return -anyVal;
  if (num > 6) return ~anyVal;
  if (num > 7) return ++num;
  if (num > 8) return num++;
  if (num > 9) return void anyVal;
  if (num > 10) return /foo/g;
  if (num > 11) return () => {};
  if (num > 12) return { a: 1, b: anyVal };
  return anyVal;
}

function syncArrayAndMap() {
  if (num > 0) return strArr;
  if (num > 1) return setArr;
  if (num > 2) return safeMap;
  return ` + "`hi ${anyVal}`" + `;
}

function explicitAny(): any {
  return anyVal;
}

function explicitUnknownContextual(): unknown {
  return run(({ ad = {} }) => {
    return ad.id;
  });
}

class Holder {
  mAny(): any {
    return anyVal;
  }
  mUnknown(): unknown {
    return anyVal;
  }
  mTpl() {
    return ` + "`hi ${anyVal}`" + `;
  }
}

async function asyncFastPaths() {
  if (num > 0) return anyVal === 1;
  if (num > 1) return !anyVal;
  if (num > 2) return delete obj.a;
  if (num > 3) return +anyVal;
  if (num > 4) return void anyVal;
  if (num > 5) return /foo/g;
  if (num > 6) return { a: 1, nested: { then: anyVal } };
  if (num > 7) return strArr;
  if (num > 8) return safeMap;
  if (num > 9) return Promise.resolve(safeMap);
  return ` + "`hi ${anyVal}`" + `;
}
`,
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Overloaded function/method with `: any` implementation must NOT skip overload checking,
		// including computed property method overloads (`[key]` and `[Symbol.iterator]`).
		{
			Code: `
declare const anyVal: any;
const key = 'compute';
function overloaded(x: number): string;
function overloaded(x: number): any {
  return anyVal;
}
class C {
  m(x: number): string;
  m(x: number): any {
    return anyVal;
  }
  [key](input: string): number;
  [key](input: string): any {
    return anyVal;
  }
  [Symbol.iterator](): Iterator<number>;
  [Symbol.iterator](): any {
    return anyVal;
  }
  get prop(): any {
    return anyVal;
  }
  get propUnknown(): unknown {
    return anyVal;
  }
}
class D {
  [key](input: string): number;
  [key](input: string): unknown {
    return anyVal;
  }
  [Symbol.iterator](): Iterator<number>;
  [Symbol.iterator](): unknown {
    return anyVal;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 6},
				{MessageId: "unsafeReturn", Line: 11},
				{MessageId: "unsafeReturn", Line: 15},
				{MessageId: "unsafeReturn", Line: 19},
				{MessageId: "unsafeReturn", Line: 22},
				{MessageId: "unsafeReturn", Line: 25},
				{MessageId: "unsafeReturn", Line: 31},
				{MessageId: "unsafeReturn", Line: 35},
			},
		},
		// Contextually typed arrow function with `: any` annotation still reports against contextual return type.
		{
			Code: `
declare const anyVal: any;
const f: () => string = (): any => anyVal;
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 3},
			},
		},
		// Nested unsafe generic inside Array<T> and Map<K, V> (sync & async) still report.
		{
			Code: `
declare const setAnyArr: Set<any>[];
declare const mapAnyArr: Map<string, any[]>;
function f1(): Set<string>[] {
  return setAnyArr;
}
function f2(): Map<string, number[]> {
  return mapAnyArr;
}
async function f3(): Promise<Map<string, number[]>> {
  return Promise.resolve(mapAnyArr);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 5},
				{MessageId: "unsafeReturnAssignment", Line: 8},
				{MessageId: "unsafeReturnAssignment", Line: 11},
			},
		},
		// Async object literals with own "then" property (identifier, shorthand, string, computed) must still report.
		{
			Code: `
declare const then: (cb: (v: any) => void) => void;
async function a1() {
  return { then };
}
async function a2() {
  return { then: then };
}
async function a3() {
  return { "then": then };
}
async function a4() {
  return { ["then"]: then };
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 4},
				{MessageId: "unsafeReturn", Line: 7},
				{MessageId: "unsafeReturn", Line: 10},
				{MessageId: "unsafeReturn", Line: 13},
			},
		},
		// Global Object/RegExp/Function `then` augmentation must disable the async non-primitive fast paths.
		{
			Code: `
declare global {
  interface Object {
    then(cb: (v: any) => void): void;
  }
}
async function aObj() {
  return { a: 1 };
}
async function aRegExp() {
  return /foo/;
}
export {};
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 8},
				{MessageId: "unsafeReturn", Line: 11},
			},
		},
		{
			Code: `
declare global {
  interface CallableFunction {
    then(cb: (v: any) => void): void;
  }
}
async function aFn() {
  return () => {};
}
export {};
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 8},
			},
		},
		// Object-literal method without explicit return annotation CAN be contextually typed -> TS2590 TemplateExpression.
		{
			Code: `
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;
const obj: { m(): ` + "`${string}_`" + ` } = {
  m() {
    return ` + "`${d}${d}${d}${d}${d}_`" + `;
  },
};
function annotated(): ` + "`${string}_`" + ` {
  return ` + "`${d}${d}${d}${d}${d}_`" + `;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 6},
				{MessageId: "unsafeReturn", Line: 10},
			},
		},
		// Inside `with` statement, `: unknown` and scalar expressions still evaluate to errorType and report.
		{
			TSConfig: "tsconfig.unstrict.json",
			Code: `
function f(o: any) {
  with (o) {
    function inner(): unknown {
      return 1 === 1;
    }
    return { a: 1 };
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 5},
				{MessageId: "unsafeReturn", Line: 7},
			},
		},
		// JS JSDoc `@type {any}` casts on scalar/object returns must never be skipped.
		{
			FileName: "jsdoc-fast-paths.js",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
function f(x) {
  if (x) return /** @type {any} */ (x === 1);
  if (x > 1) return /** @type {any} */ ({ a: 1 });
  return /** @type {any} */ (/foo/);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 3},
				{MessageId: "unsafeReturn", Line: 4},
				{MessageId: "unsafeReturn", Line: 5},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeReturnRule, valid, invalid)
}
