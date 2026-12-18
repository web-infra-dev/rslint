package no_unsafe_return

import (
	"context"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/rstest/rules/prefer_called_exactly_once_with"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/await_thenable"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_floating_promises"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_loop_func"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_misused_promises"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unnecessary_condition"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unnecessary_type_parameters"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_argument"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_assignment"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_call"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_member_access"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_type_assertion"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/prefer_destructuring"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/prefer_readonly"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/promise_function_async"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/require_await"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/return_await"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/strict_void_return"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_async_promise_finally"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_boolean_sort_comparator"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_unnecessary_splice"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_math_trunc"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_set_size"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_string_raw"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_then_catch"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/rules/no_undefined"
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
	})
}

func TestNoUnsafeReturnComparesMatchingTypeArguments(t *testing.T) {
	t.Parallel()

	const code = `
interface Box<T> { value: T }
interface Pair<A, B> { first: A; second: B }
declare function box<T>(value: T): Box<T>;
declare function pair<T>(value: T): Pair<T, any>;
declare const extra: any;
const first = box(1);
const second = box(first);
function generic(): Pair<typeof second, string> { return pair(second); }
function tuple(): readonly [typeof second, string] { return [second, extra] as const; }
function safe(): Pair<typeof second, unknown> { return pair(second); }
declare const shared: Pair<Box<any>, Box<any>>;
function distinctReceivers(): Pair<Box<unknown>, Box<string>> { return shared; }
`
	diags, _ := runUnsafeRules(t, code, NoUnsafeReturnRule)
	got := diags[NoUnsafeReturnRule.Name]
	want := []string{"return pair(second);", "return [second, extra] as const;", "return shared;"}
	if len(got) != len(want) {
		t.Fatalf("expected %d unsafe returns, got %v", len(want), got)
	}
	for i, expr := range want {
		if got[i].Message.Id != "unsafeReturnAssignment" || got[i].Range.Pos() != strings.Index(code, expr) {
			t.Errorf("expected an unsafe return at %s, got %v", expr, got[i])
		}
	}
}

func TestNoUnsafeReturnDeferredRecursiveTypeDoesNotPoisonTypeCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		fn               string
		lintFirst        bool
		wantTS2589       bool
		strictNullChecks core.Tristate
	}{
		{
			name:       "call with recursive parameter before type check",
			fn:         "declare function make(arg: Value<Link>): Set<string>; function wrapped() { return make(1); }",
			lintFirst:  true,
			wantTS2589: true,
		},
		{
			// Resolving a contextual parameter can trigger TS2589. Running lint
			// first must preserve its source location and unrelated diagnostics.
			name:       "contextual arrow before type check",
			fn:         "type F<T> = (arg: Value<T>) => number; const f: F<Link> = x => +x;",
			lintFirst:  true,
			wantTS2589: true,
		},
		{
			name:       "contextual method before type check",
			fn:         "type F<T> = (arg: Value<T>) => number; const obj: { read: F<Link> } = { read(x) { return +x; } };",
			lintFirst:  true,
			wantTS2589: true,
		},
		{
			name:       "method with a recursive default before type check",
			fn:         "declare const seed: Value<Link>; const obj = { read(n = seed) { return +n; } };",
			lintFirst:  true,
			wantTS2589: true,
		},
		{
			name:       "method with a recursive parameter annotation before type check",
			fn:         "const obj = { read(n, x: Value<Link>) { return +n; } };",
			lintFirst:  true,
			wantTS2589: true,
		},
		{
			name:       "recursive object annotation before type check",
			fn:         "const obj: Value<Link> = { read(x) { return +x; } };",
			lintFirst:  true,
			wantTS2589: true,
		},
		{
			// Checking a binding element before its parameter is bound can
			// report missing properties or invalid iteration and rest types.
			name:      "methods destructuring unknown before type check",
			lintFirst: true,
			fn: `
declare const u: unknown, x: number;
const obj = {
  read({ a } = u) { return x; },
  list([a] = u) { return x; },
  restObj({ ...rest } = u) { return x; },
  restArray([...rest] = u) { return x; },
  typed({ a }: unknown, x = 1) { return x; },
};
declare const flag: boolean;
const annotated = {
  read({ a }: unknown) { if (flag) return +a; return (n = 0) => 1; },
};`,
		},
		{
			name:             "methods destructuring nullish defaults before type check",
			lintFirst:        true,
			strictNullChecks: core.TSFalse,
			fn: `
declare const x: number;
const obj = {
  read({ a } = undefined) { return x; },
  other({ a } = null) { return x; },
};`,
		},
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
			name:       "async box to Promise<unknown>",
			fn:         "async function getBoxAsync(): Promise<unknown> { return box; }",
			wantTS2589: true,
		},
		{
			// Sync return of a Promise<any>-extending generic carrying a deferred
			// recursive type argument must hit the !isAsync PromiseAny exemption
			// before comparing generic type arguments in IsUnsafeAssignment.
			name:       "sync Job<any, Box<Link>> to Job<unknown, [unknown]>",
			fn:         "interface Job<R, M> extends Promise<R> { readonly metadata: M }\ndeclare const job: Job<any, Box<Link>>;\nfunction getJob(): Job<unknown, [unknown]> { return job; }",
			wantTS2589: true,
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
					Target:           core.ScriptTargetES2020,
					Strict:           core.TSTrue,
					StrictNullChecks: tc.strictNullChecks,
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
				TypeCheck:      !tc.lintFirst,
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
					if !tc.wantTS2589 || d.SourceFile == nil {
						t.Errorf("unexpected TS2589 diagnostic from linter: %#v", d)
					} else {
						hasSemanticTS2589 = true
					}
				}
				if d.RuleName == "TypeScript(TS2322)" {
					hasTS2322 = true
				}
			}
			if !tc.lintFirst && !hasTS2322 {
				t.Fatalf("expected TypeScript(TS2322) to be reported under --type-check, got %#v", reported)
			}
			if !tc.lintFirst && tc.wantTS2589 && !hasSemanticTS2589 {
				t.Fatalf("expected file-attached TypeScript(TS2589) under --type-check, got %#v", reported)
			}

			checkDiagnostics := func(name string, diagnostics []*ast.Diagnostic) {
				t.Helper()
				var foundTS2322, foundTS2589 bool
				for _, d := range diagnostics {
					switch d.Code() {
					case 2322:
						if d.Pos() == strings.Index(code, "mustBeNumber") {
							foundTS2322 = true
						}
					case 2589:
						foundTS2589 = true
						if !tc.wantTS2589 || d.File() == nil {
							t.Errorf("unexpected TS2589 in %s: %s", name, d.String())
						}
					case 2339, 2488, 2700:
						t.Errorf("unexpected binding diagnostic in %s: %s", name, d.String())
					}
				}
				if !foundTS2322 {
					t.Errorf("expected TS2322 at mustBeNumber in %s", name)
				}
				if tc.wantTS2589 && !foundTS2589 {
					t.Errorf("expected TS2589 in %s", name)
				}
			}
			checkDiagnostics("NoEmitDiagnostics", lintProg.NoEmitDiagnostics(ctx))
			checkDiagnostics("GetSemanticDiagnostics", program.GetSemanticDiagnostics(ctx, sourceFile))
		})
	}
}

func TestNoUnsafeReturnSafeExprAndUnannotatedReturnFastPaths(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeReturnRule, []rule_tester.ValidTestCase{
		{
			// A malformed static block in a parameter can contain a return
			// even when the surrounding declaration has no implementation.
			Code: `
declare const anySet: Set<any>;
declare function f(x = class { static { return anySet; } });
function overload(x = class { static { return anySet; } });
function overload(x?: any) {}
abstract class C {
  abstract read(x = class { static { return anySet; } });
}
`,
		},
		{
			// Safe primitive expressions, RegExp (sync), and plain templates
			// in sync and async functions — even on `any`/`unknown` operands.
			Code: `
declare const anyVal: any;
declare const unkVal: unknown;
declare const objVal: { a?: number; [k: string]: any };
declare let counter: any;
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;

function syncSafeExprs() {
  if (Math.random() > 0.5) return typeof anyVal;
  if (Math.random() > 0.5) return delete objVal.a;
  if (Math.random() > 0.5) return void anyVal;
  if (Math.random() > 0.5) return !anyVal;
  if (Math.random() > 0.5) return +anyVal;
  if (Math.random() > 0.5) return -anyVal;
  if (Math.random() > 0.5) return ~anyVal;
  if (Math.random() > 0.5) return ++counter;
  if (Math.random() > 0.5) return counter--;
  if (Math.random() > 0.5) return anyVal === unkVal;
  if (Math.random() > 0.5) return anyVal !== unkVal;
  if (Math.random() > 0.5) return anyVal == unkVal;
  if (Math.random() > 0.5) return anyVal != unkVal;
  if (Math.random() > 0.5) return anyVal < 1;
  if (Math.random() > 0.5) return anyVal <= 1;
  if (Math.random() > 0.5) return anyVal > 1;
  if (Math.random() > 0.5) return anyVal >= 1;
  if (Math.random() > 0.5) return anyVal instanceof Error;
  if (Math.random() > 0.5) return anyVal in objVal;
  if (Math.random() > 0.5) return /foo/gi;
  return ` + "`${d}${d}${d}${d}${d}_${anyVal}`" + `;
}

const arrowSafeTemplate = () => ` + "`${d}${d}${d}${d}${d}_`" + `;

async function asyncSafeExprs() {
  if (Math.random() > 0.5) return typeof anyVal;
  if (Math.random() > 0.5) return delete objVal.a;
  if (Math.random() > 0.5) return void anyVal;
  if (Math.random() > 0.5) return !anyVal;
  if (Math.random() > 0.5) return -anyVal;
  if (Math.random() > 0.5) return anyVal === unkVal;
  if (Math.random() > 0.5) return /foo/g;
  return ` + "`hello ${anyVal}`" + `;
}
`,
		},
		{
			// Unannotated single- and multi-return functions returning safe TypeReferences
			// (no `any` in type arguments), deferred aliases, and async safe TypeReferences.
			Code: `
type AliasedList = string[];
declare const aliased: AliasedList;

function singleReturnAnyGeneric() {
  return new Set<any>();
}
const arrowSingleAnyGeneric = () => new Set<any>();

function multiReturnSafeGenerics(cond: boolean) {
  if (cond) return new Set<string>();
  return new Map<string, number>();
}

function multiReturnSetStringAndAny(cond: boolean) {
  if (cond) return new Set<string>();
  return new Set<any>();
}

function singleReturnDeferredAlias() {
  return aliased;
}

async function asyncSafeTypeRef(cond: boolean) {
  if (cond) return Promise.resolve(new Set<string>());
  return new Set<string>();
}

class Base {
  m(): Set<string> {
    return new Set();
  }
}
class Sub extends Base {
  m() {
    return new Set<any>();
  }
}

class AccessorPair {
  set x(v: Set<string>) {}
  get x() {
    return new Set<any>();
  }
}
`,
		},
		{
			// Contextual typing inside comparison/unary operands containing functions or
			// object literal methods must not be suppressed by the safe-expression fast path.
			Code: `
declare function run(o: { f(props: { ad: { id: string } }): string }): number;
function hasIds(items: Array<{ ad: { id: string } }>) {
  return items.map(({ ad = {} }) => ad.id).length > 0;
}
function checkMethod() {
  return run({
    f({ ad = {} }) {
      return ad.id;
    },
  }) === 1;
}
`,
		},
		{
			// Safe type arguments can be deeply nested or shared across a type graph.
			Code: `
interface Box<T> {
  v: T;
}
interface Pair<A, B> {
  a: A;
  b: B;
}
type Leaf = Box<string>;
type DeepSafe = Box<Box<Box<Box<Box<Box<Box<Box<Box<Box<string>>>>>>>>>>;
type WideDup = Pair<
  Box<Leaf>,
  Pair<
    Box<Box<Leaf>>,
    Pair<
      Box<Box<Box<Leaf>>>,
      Pair<
        Box<Box<Box<Box<Leaf>>>>,
        Pair<Box<Box<Box<Box<Box<Leaf>>>>>, Box<Leaf>>
      >
    >
  >
>;
function returnDeepSafe(x: DeepSafe) {
  return x;
}
function returnWideDup(x: WideDup) {
  return x;
}
`,
		},
	}, []rule_tester.InvalidTestCase{
		{
			// A shared safe tuple must not hide an unsafe sibling, even when a
			// previous return visited the exact same outer type.
			Code: `
declare function pair<T, U>(x: T, y: U): [T, U];
declare const value: any;
function safe() { return pair(1, "ok"); }
function mixed() { return pair(safe(), value); }
function first(): [[number, string], string] { return mixed(); }
function second(): [[number, string], number] { return mixed(); }
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 6, Column: 48},
				{MessageId: "unsafeReturnAssignment", Line: 7, Column: 49},
			},
		},
		{
			// Even the last element of a wide tuple must be checked.
			Code: `
declare const tuple: readonly [` + strings.Repeat("number, ", 64) + `any];
function wide(): readonly [` + strings.Repeat("number, ", 64) + `string] {
  return tuple;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 4, Column: 3},
			},
		},
		{
			// A deeply nested any still requires comparing the return types.
			Code: `
interface Box<T> {
  v: T;
}
type DeepSafe = Box<Box<Box<Box<Box<Box<Box<Box<Box<Box<string>>>>>>>>>>;
type DeepUnsafe = Box<Box<Box<Box<Box<Box<Box<Box<Box<Box<any>>>>>>>>>>;
function returnDeepUnsafe(x: DeepUnsafe): DeepSafe {
  return x;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 8, Column: 3},
			},
		},
		{
			// Multi-return unannotated function with a contravariant generic collapses
			// `Sink<string> | Sink<any>` to `Sink<string>` via UnionReductionSubtype,
			// so returning `Sink<any>` must still report unsafeReturnAssignment.
			Code: `
interface Sink<in T> {
  accept(value: T): void;
}
function pickSink(cond: boolean) {
  if (cond) return {} as Sink<string>;
  return {} as Sink<any>;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 7, Column: 3},
			},
		},
		{
			// Function overloads (named, export default, class method, and computed-key
			// class method) must never skip checking against the overload return type.
			Code: `
function overloaded(x: number): Set<string>;
function overloaded(x: any) {
  return new Set<any>();
}

export default function (x: number): Set<string>;
export default function (x: any) {
  return new Set<any>();
}

const sym = Symbol();
class OverloadedClass {
  m(x: number): Set<string>;
  m(x: any) {
    return new Set<any>();
  }
  [sym](x: number): Set<string>;
  [sym](x: any) {
    return new Set<any>();
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 4, Column: 3},
				{MessageId: "unsafeReturnAssignment", Line: 9, Column: 3},
				{MessageId: "unsafeReturnAssignment", Line: 16, Column: 5},
				{MessageId: "unsafeReturnAssignment", Line: 20, Column: 5},
			},
		},
		{
			// Contextual arrow/function expression return types across variable,
			// assignment, parameter default, and call sites must still report.
			Code: `
type Fn = () => Set<string>;
let assigned: Fn;
assigned = () => new Set<any>();
function withDefault(fn: Fn = () => new Set<any>()) {
  return fn;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturnAssignment", Line: 4, Column: 18},
				{MessageId: "unsafeReturnAssignment", Line: 5, Column: 37},
			},
		},
		{
			// TS2590 template-literal cross-product overflow returns errorType in
			// contextual or const-asserted return positions and must still report.
			Code: `
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;
function annotated(): ` + "`${string}_`" + ` {
  return ` + "`${d}${d}${d}${d}${d}_`" + `;
}
function constAsserted() {
  return ` + "`${d}${d}${d}${d}${d}_`" + ` as const;
}
const obj: { f: () => ` + "`${string}_`" + ` } = {
  f: () => ` + "`${d}${d}${d}${d}${d}_`" + `,
};
const iife: ` + "`${string}_`" + ` = (() => ` + "`${d}${d}${d}${d}${d}_`" + `)();
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 5, Column: 3},
				{MessageId: "unsafeReturn", Line: 8, Column: 3},
				{MessageId: "unsafeReturn", Line: 11, Column: 12},
				{MessageId: "unsafeReturn", Line: 13, Column: 35},
			},
		},
		{
			// Arithmetic binary ops that can yield `any` or errorType must never be skipped.
			Code: `
declare const anyVal: any;
function addAny() {
  return anyVal + anyVal;
}
function subMixedBigInt() {
  return 1n - 1;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 4, Column: 3},
				{MessageId: "unsafeReturn", Line: 7, Column: 3},
			},
		},
		{
			// Contextually typed parameter default widening inside a comparison must
			// preserve checker side effects and still report unsafeReturn.
			Code: `
declare const m: { 1: string };
declare function run(f: (x: 1) => string): number;
function outer() {
  return run((x = 2) => m[x]) === 1;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 5, Column: 25},
			},
		},
		{
			// Safe-looking pure constant expressions inside a `with` statement are typed
			// as errorType and must never be skipped.
			TSConfig: "tsconfig.unstrict.json",
			Code: `
function withSafeExprs(obj: any, a: number, b: number) {
  with (obj) {
    if (a) return typeof 1;
    if (b) return 1 === 2;
    if (a + b) return !0;
    if (a - b) return /foo/;
    return ` + "`x${1}`" + `;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 4, Column: 12},
				{MessageId: "unsafeReturn", Line: 5, Column: 12},
				{MessageId: "unsafeReturn", Line: 6, Column: 16},
				{MessageId: "unsafeReturn", Line: 7, Column: 16},
				{MessageId: "unsafeReturn", Line: 8, Column: 5},
			},
		},
		{
			// JSDoc @type {any} casts (including on expression-bodied arrows, comparisons,
			// typeof, regexp, and JSDoc @returns {Set<string>}) must never be skipped.
			FileName: "jsdoc-return.mjs",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
const arrowCast = () => /** @type {any} */ (1);
function cmpCast() {
  return /** @type {any} */ (1 === 2);
}
function typeofCast() {
  return /** @type {any} */ (typeof 1);
}
function regexpCast() {
  return /** @type {any} */ (/foo/);
}
/** @returns {Set<string>} */
function jsdocReturnType() {
  return /** @type {Set<any>} */ (new Set());
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 2, Column: 45},
				{MessageId: "unsafeReturn", Line: 4, Column: 3},
				{MessageId: "unsafeReturn", Line: 7, Column: 3},
				{MessageId: "unsafeReturn", Line: 10, Column: 3},
				{MessageId: "unsafeReturnAssignment", Line: 14, Column: 3},
			},
		},
		{
			// Async function returning a RegExp when global RegExp is augmented as a
			// thenable yielding `any` must still report unsafeReturn.
			Code: `
declare global {
  interface RegExp {
    then(resolve: (value: any) => void): void;
  }
}
export async function asyncRegExpThenable() {
  return /abc/;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 8, Column: 3},
			},
		},
	})
}

func TestNoUnsafeReturnCrossFileGlobalOverload(t *testing.T) {
	t.Parallel()

	root := fixtures.GetRootDir()
	declPath := tspath.ResolvePath(root.Dir, "global_overload_decl.d.ts")
	implPath := tspath.ResolvePath(root.Dir, "global_overload_impl.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		declPath: `declare function crossFileGlobal(): Set<string>;`,
		implPath: `function crossFileGlobal() { return new Set<any>(); }`,
	})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	prog, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{
			Target: core.ScriptTargetES2020,
			Strict: core.TSTrue,
		},
		[]string{declPath, implPath},
		host,
	)
	if err != nil {
		t.Fatalf("create program: %v", err)
	}
	sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(implPath))
	if sf == nil {
		t.Fatalf("program did not contain %s", implPath)
	}
	lintProg := lintprogram.NewFromCompiler(prog)
	plan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintProg},
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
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
		LintPlan:       plan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) {
				reported = append(reported, d)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if len(reported) != 1 || reported[0].Message.Id != "unsafeReturnAssignment" {
		t.Fatalf("expected 1 unsafeReturnAssignment diagnostic for cross-file global overload, got %#v", reported)
	}
}

func TestNoUnsafeReturnContextSensitiveAndForwardRefRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeReturnRule, []rule_tester.ValidTestCase{
		{
			// A direct parameter lookup widens the unique symbol to symbol,
			// selecting the any index signature instead of the string property.
			Code: `
declare const key: unique symbol;
declare const lookup: { [key]: string; [s: symbol]: any };
declare function collect(cb: (k: typeof key) => string): Set<any>;
function read() {
  return collect(k => lookup[k]);
}
const obj: { read(k: typeof key): string } = {
  read(k) { return lookup[k]; },
};
declare const bag: { k: typeof key };
const inferred = { read({ k } = bag) { return lookup[k]; } };
declare function run(fn: (k: typeof key) => Generator<(x: number) => number, string>): void;
declare const stopEarly: boolean;
run(function* <T>(k = key) {
  if (stopEarly) return lookup[k];
  yield x => x;
  return "";
});
`,
		},
		{
			// Callback bindings must not depend on whether an earlier return
			// caused the checker to infer the entire function's return type.
			Code: `
type Item = { ad?: { id: string } };
function ids(items: Item[]) {
  if (!items.length) return [];
  const result = items.map(({ ad = {} }) => ad.id);
  return result;
}
function idsOrPattern(items: Item[]) {
  if (!items.length) return /empty/;
  const result = items.map(function ({ ad = {} }) { return ad.id; });
  return result;
}
declare function collect(cb: (p: Item) => string | undefined): string[];
async function collectIds() {
  return collect(({ ad = {} }) => ad.id);
}
`,
		},
		{
			// Contextual parameters can be inherited through containers even
			// when utils.GetContextualType does not supply a return signature.
			Code: `
declare const cond: boolean;
declare function toSetStr(f: () => string): Set<string>;
declare function toSetAny(f: () => string): Set<any>;
declare const maybeFn: ((p: { ad: { id: string } }) => Set<string>) | undefined;

export const inObjArray: Array<{ f: (p: { ad: { id: string } }) => Set<string> }> = [
  { f: ({ ad = {} }) => toSetStr(() => ad.id) },
];

export const inArraySync: Array<(p: { ad: { id: string } }) => Set<string>> = [
  ({ ad = {} }) => toSetStr(() => ad.id),
];

export const inArrayAny: Array<(p: { ad: { id: string } }) => Set<any>> = [
  ({ ad = {} }) => toSetAny(() => ad.id),
];

export const inArrayAsync: Array<(p: { ad: { id: string } }) => Promise<Set<string>>> = [
  async ({ ad = {} }) => toSetStr(() => ad.id),
];

export const inArrayRegExp: Array<(p: { ad: { id: string } }) => RegExp | string> = [
  ({ ad = {} }) => {
    if (cond) return /abc/;
    return ad.id;
  },
];

export const inArrayAsyncTypeof: Array<(p: { ad: { id: string } }) => Promise<string>> = [
  async ({ ad = {} }): Promise<string> => {
    if (cond) return typeof 1;
    return ad.id;
  },
];

export const inParens: (p: { ad: { id: string } }) => Set<string> = (
  ({ ad = {} }) => toSetStr(() => ad.id)
);

export const inConditional: (p: { ad: { id: string } }) => Set<string> = cond
  ? ({ ad = {} }) => toSetStr(() => ad.id)
  : ({ ad = {} }) => toSetStr(() => ad.id);

export const inNullish: (p: { ad: { id: string } }) => Set<string> =
  maybeFn ?? (({ ad = {} }) => toSetStr(() => ad.id));

export const inSatisfies = (({ ad = {} }) => toSetStr(() => ad.id)) satisfies (
  p: { ad: { id: string } },
) => Set<string>;

export const StaticClassExpr: {
  new (): object;
  fn: (p: { ad: { id: string } }) => Set<string>;
} = class {
  static fn = ({ ad = {} }) => toSetStr(() => ad.id);
};
`,
		},
		{
			// Forward-referenced identifiers / calls inside comparisons,
			// unary ops, typeof, or templates must NOT skip GetTypeAtLocation,
			// so hoisted/later declarations containing context-sensitive callbacks
			// keep identical lazy checker ordering and produce no spurious FP.
			Code: `
declare const items: Array<{ ad: { id: string } }>;
function hasIds() {
  return ids.length > 0;
}
function checkNot() {
  return !ids;
}
function checkEq() {
  return firstId === 'a';
}
function checkTypeof() {
  return typeof firstId;
}
function checkTpl() {
  return ` + "`x${firstId}`" + `;
}
const ids = items.map(({ ad = {} }) => ad.id);
const firstId = items.map(({ ad = {} }) => ad.id)[0];
`,
		},
	}, []rule_tester.InvalidTestCase{
		{
			// A non-generic call can yield its return type without checking its
			// arguments. The default still widens x from 1 to number.
			Code: `
declare const values: { 1: string; [n: number]: any };
declare function collect(cb: (x: 1) => string): Set<any>;
function read() {
  return collect((x = 2) => values[x]);
}
declare function mapWith(opts: { read(x: 1): string }): string[];
function readWithMethod() {
  return mapWith({ read(x = 2) { return values[x]; } });
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Message: "Unsafe return of a value of type `any`.", Line: 5, Column: 29},
				{MessageId: "unsafeReturn", Message: "Unsafe return of a value of type `any`.", Line: 9, Column: 34},
			},
		},
		{
			// Context-sensitive parameter default widening inside
			// contextual containers must still report unsafeReturn on `m[x]`.
			Code: `
declare const m: { 1: string };
declare function toSetStr(f: () => string): Set<string>;
export const inArray: Array<(x: 1) => Set<string>> = [
  (x = 2) => toSetStr(() => m[x]),
];
export const inObj: { f: (x: 1) => Set<string> } = {
  f: (x = 2) => toSetStr(() => m[x]),
};
export const inArrayAsync: Array<(x: 1) => Promise<Set<string>>> = [
  async (x = 2) => toSetStr(() => m[x]),
];
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeReturn", Line: 5, Column: 29},
				{MessageId: "unsafeReturn", Line: 8, Column: 32},
				{MessageId: "unsafeReturn", Line: 11, Column: 35},
			},
		},
	})
}

func TestNoUnsafeReturnAndAssignmentCombinedContextSensitiveParity(t *testing.T) {
	t.Parallel()

	// Each rule must see contextually typed parameters even when the other
	// rule can skip checking the assignment receiver or the return type.
	const code = `
declare const values: { 1: string; [n: number]: any };
declare function configure(cb: (x: 1) => string): { pattern: RegExp };
configure((x = 2) => values[x]).pattern = /ok/;

declare const key: unique symbol;
declare const lookup: { [key]: any; [s: symbol]: string };
const obj: { read(k: typeof key): string } = {
  read(k) {
    const value = lookup[k];
    return lookup[k];
  },
};
declare const bag: { k: typeof key };
const inferred = {
  read({ k } = bag) {
    const value = lookup[k];
    return lookup[k];
  },
};

declare const cond: boolean;
export default [
  ({ x }) => {
    if (cond) return new Set<string>();
    const v = x;
    return new Set<string>();
  },
  ({ x }) => {
    if (cond) return /abc/;
    const v = x;
    return new Set<string>();
  },
  ({ x }) => {
    if (cond) return new Set<any>();
    const v = x;
    return new Set<any>();
  },
] satisfies Array<(p: unknown) => Set<any> | RegExp>;
`

	diags, _ := runUnsafeRules(t, code, NoUnsafeReturnRule, no_unsafe_assignment.NoUnsafeAssignmentRule)
	returnDiags := diags[NoUnsafeReturnRule.Name]
	assignDiags := diags[no_unsafe_assignment.NoUnsafeAssignmentRule.Name]
	if len(returnDiags) != 3 {
		t.Fatalf("expected 3 no-unsafe-return diagnostics, got %d: %#v", len(returnDiags), returnDiags)
	}
	for i, want := range []string{"values[x]", "return lookup[k];", "return lookup[k];"} {
		d := returnDiags[i]
		if d.Message.Id != "unsafeReturn" || code[d.Range.Pos():d.Range.End()] != want {
			t.Errorf("expected unsafe return on %q, got %#v", want, d)
		}
	}
	if len(assignDiags) != 5 {
		t.Fatalf("expected 5 no-unsafe-assignment diagnostics, got %d: %#v", len(assignDiags), assignDiags)
	}
	for i, d := range assignDiags {
		if d.Message.Description != "Unsafe assignment of an `any` value." {
			t.Errorf("diag[%d]: got %q, want %q", i, d.Message.Description, "Unsafe assignment of an `any` value.")
		}
	}
}

func TestNoUnsafeRulesContextBeforeAssignment(t *testing.T) {
	t.Parallel()

	const code = `
declare const key: unique symbol;
declare const bad: { [key]: any; [s: symbol]: { value: number } };
declare const good: { [key]: { value: number }; [s: symbol]: any };
const obj: { read(k: typeof key): void } = {
  read(k) {
    void bad[k].value;
    void good[k].value;
    const copy = k;
    void bad[k].value;
    void good[k].value;
  }
};
`
	member := no_unsafe_member_access.NoUnsafeMemberAccessRule
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	for _, rules := range [][]rule.Rule{{member, assignment}, {assignment, member}} {
		diags, _ := runUnsafeRules(t, code, rules...)
		got := diags[member.Name]
		if len(got) != 2 {
			t.Fatalf("expected two unsafe member accesses, got %v", diags)
		}
		for i, pos := range []int{strings.Index(code, "bad[k]"), strings.LastIndex(code, "bad[k]")} {
			d := got[i]
			if d.Message.Id != "unsafeMemberExpression" || d.Range.Pos() != pos+len("bad[k].") {
				t.Errorf("first rule %s, %d rules: unexpected access at %d: %v", rules[0].Name, len(rules), d.Range.Pos(), d.Message)
			}
		}
	}
}

func TestNoUnsafeAssignmentContextAtFirstRead(t *testing.T) {
	t.Parallel()

	const declarations = `
declare const key: unique symbol;
declare const values: { [key]: any; [s: symbol]: () => void };
declare const jobs: { [key]: () => Promise<void>; [s: symbol]: () => void };
declare const setters: { [key]: { cb: () => void }; [s: symbol]: { cb: () => Promise<void> } };
declare const groups: { [key]: string[]; [s: symbol]: { 0: string } };
declare const slots: { [key]: () => void; [s: symbol]: unknown };
declare function Widget(props: { run: () => void }): any;
declare let fn: () => void;
declare const job: () => Promise<void>;
`
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	misused := no_misused_promises.NoMisusedPromisesRule
	for _, tc := range []struct {
		other      rule.Rule
		body, want string
	}{
		{misused, "const cb: () => void = values[k];", "anyAssignment"},
		{misused, "const cb: (typeof slots)[typeof k] = values[k];", "anyAssignment"},
		{misused, "const cb: (typeof slots)[typeof k] = job;", "voidReturnVariable"},
		{strict_void_return.StrictVoidReturnRule, "const cb: (typeof slots)[typeof k] = values[k];", "anyAssignment"},
		{strict_void_return.StrictVoidReturnRule, "const cb: (typeof slots)[typeof k] = job;", "nonVoidFunc"},
		{misused, "fn = values[k];", "anyAssignment"},
		{misused, "<Widget run={values[k]} />;", "anyAssignment"},
		{misused, "const cb: () => void = jobs[k];", "voidReturnVariable"},
		{misused, "setters[k].cb = job;", "voidReturnVariable"},
		{strict_void_return.StrictVoidReturnRule, "setters[k].cb = job;", "nonVoidFunc"},
		{prefer_destructuring.PreferDestructuringRule, "const first = groups[k][0];", "preferDestructuring"},
	} {
		code := declarations + "(k => { " + tc.body + " }) satisfies (k: typeof key) => void;"
		for _, rules := range [][]rule.Rule{{assignment, tc.other}, {tc.other, assignment}} {
			diags, _ := runUnsafeRulesInFile(t, "first_read.tsx", code, rule.EditDemandNone, rules...)
			name := tc.other.Name
			if tc.want == "anyAssignment" {
				name = assignment.Name
			}
			if got := diags[name]; len(diags) != 1 || len(got) != 1 || got[0].Message.Id != tc.want {
				t.Errorf("with %s first, expected only %s for %s, got %v", rules[0].Name, tc.want, tc.body, diags)
			}
		}
	}
}

func TestNoUnsafeRulesContextAfterRegExpReturn(t *testing.T) {
	t.Parallel()

	const code = `
declare const cond: boolean;
declare const key: unique symbol;
declare const lookup: { [key]: any; [s: symbol]: string };
declare function consume(value: string): void;
export default [(k) => {
  if (cond) return /abc/;
  consume(lookup[k]);
  return /def/;
}] satisfies Array<(k: typeof key) => RegExp>;
`
	argument := no_unsafe_argument.NoUnsafeArgumentRule
	call := no_unsafe_call.NoUnsafeCallRule
	member := no_unsafe_member_access.NoUnsafeMemberAccessRule
	all := []rule.Rule{argument, no_unsafe_assignment.NoUnsafeAssignmentRule, call, member, NoUnsafeReturnRule}
	for _, rules := range [][]rule.Rule{all, {argument, NoUnsafeReturnRule}} {
		diags, _ := runUnsafeRules(t, code, rules...)
		got := diags[argument.Name]
		if len(got) != 1 || got[0].Message.Id != "unsafeArgument" || code[got[0].Range.Pos():got[0].Range.End()] != "lookup[k]" {
			t.Errorf("%d rules: expected unsafe argument for lookup[k], got %v", len(rules), diags)
		}
	}

	const destructured = `
declare const cond: boolean;
export default [({ x }) => {
  if (cond) return /abc/;
  x.foo;
  x();
  return /def/;
}] satisfies Array<(p: unknown) => RegExp>;
`
	for _, rules := range [][]rule.Rule{all, {member, NoUnsafeReturnRule}, {call, NoUnsafeReturnRule}} {
		diags, _ := runUnsafeRules(t, destructured, rules...)
		for _, r := range rules {
			var want string
			switch r.Name {
			case member.Name:
				want = "unsafeMemberExpression"
			case call.Name:
				want = "unsafeCall"
			default:
				continue
			}
			got := diags[r.Name]
			if len(got) != 1 || got[0].Message.Id != want {
				t.Errorf("%d rules: expected %s on any, got %v", len(rules), r.Name, got)
			}
		}
	}
}

func TestNoUnsafeRulesContextBeforeParentTypeQuery(t *testing.T) {
	t.Parallel()

	// no-floating-promises checks the expression statement before
	// no-unsafe-argument reaches the call. Its signature must already
	// use the unique symbol index, even before any assignments.
	const code = `
declare const key: unique symbol;
declare const value: any;
declare const handlers: { [key]: (s: string) => void; [s: symbol]: any };
declare const promises: { [key]: Promise<void>; [s: symbol]: unknown };
const obj: { read(k: typeof key): void } = {
  read(k) {
    handlers[k](value);
    const copy = k;
    handlers[k](value);
  }
};
declare const cond: boolean;
export default [(k) => {
  if (cond) return /abc/;
  promises[k];
  return /def/;
}] satisfies Array<(k: typeof key) => RegExp>;
`
	floating := no_floating_promises.NoFloatingPromisesRule
	argument := no_unsafe_argument.NoUnsafeArgumentRule
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	for _, rules := range [][]rule.Rule{
		{floating, argument, assignment, NoUnsafeReturnRule},
		{NoUnsafeReturnRule, assignment, argument, floating},
	} {
		diags, _ := runUnsafeRules(t, code, rules...)
		if got := diags[argument.Name]; len(got) != 2 || got[0].Message.Id != "unsafeArgument" || got[1].Message.Id != "unsafeArgument" {
			t.Errorf("first rule %s: expected two unsafe arguments, got %v", rules[0].Name, diags)
		}
		if got := diags[floating.Name]; len(got) != 1 || got[0].Message.Id != "floatingVoid" {
			t.Errorf("first rule %s: expected a floating promise, got %v", rules[0].Name, diags)
		}
	}

	// A safe generic return can skip signature inference, so the callback
	// must be checked even if the outer call never types its arguments.
	const nested = `
declare const key: unique symbol;
declare const promises: { [key]: Promise<void>; [s: symbol]: unknown };
declare function make(cb: (k: typeof key) => void): Set<string>;
function wrap() { return make(k => { promises[k]; }); }
`
	diags, _ := runUnsafeRules(t, nested, NoUnsafeReturnRule, floating)
	if got := diags[floating.Name]; len(got) != 1 || got[0].Message.Id != "floatingVoid" {
		t.Errorf("expected a floating promise in the nested callback, got %v", diags)
	}

	// Checking only the RegExp on the right would leave the first lookup
	// in the callback to whichever rule visits its parent expression.
	for _, tc := range []struct {
		parent     rule.Rule
		expression string
	}{
		{floating, "handlers[k](value);"},
		{no_unsafe_type_assertion.NoUnsafeTypeAssertionRule, "void (handlers[k](value) as number);"},
		{prefer_math_trunc.PreferMathTruncRule, "~~handlers[k](value);"},
		{prefer_string_raw.PreferStringRawRule, "void `C:\\\\folder-${handlers[k](value)}`;"},
		{prefer_called_exactly_once_with.PreferCalledExactlyOnceWithRule, `
    expect(spy).toHaveBeenCalledOnce();
    handlers[k](value).toString();
    expect(spy).toHaveBeenCalledWith("a");`},
	} {
		source := `
declare const key: unique symbol;
declare const value: any;
declare const spy: () => void;
declare const handlers: { [key]: (s: string) => number; [s: symbol]: any };
declare function configure(cb: (k: typeof key) => void): { pattern: RegExp };
configure(k => {
  ` + tc.expression + `
  handlers[k](value);
}).pattern = /ok/;
`
		diags, _ := runUnsafeRules(t, source, tc.parent, argument, assignment)
		if got := diags[argument.Name]; len(got) != 2 || got[0].Message.Id != "unsafeArgument" || got[1].Message.Id != "unsafeArgument" {
			t.Errorf("with %s: expected two unsafe arguments, got %v", tc.parent.Name, diags)
		}
	}
}

func TestNoUnsafeReturnPreservesGetterInSpliceFix(t *testing.T) {
	t.Parallel()

	// A getter can change the array after splice reads its length. Only the
	// ordinary property read can safely be moved into a push call.
	const code = `
declare const key: unique symbol;
declare const items: number[];
declare const holders: {
  [key]: { get item(): number; value: number };
  [s: symbol]: { item: number; value: number };
};
function wrap(flag: boolean) {
  if (flag) return new Set<string>();
  const callbacks = [k => {
    items.splice(items.length, 0, holders[k].item);
    items.splice(items.length, 0, holders[k].value);
  }] satisfies Array<(k: typeof key) => void>;
  return callbacks;
}
`
	splice := no_unnecessary_splice.NoUnnecessarySpliceRule
	for _, rules := range [][]rule.Rule{{splice, NoUnsafeReturnRule}, {NoUnsafeReturnRule, splice}} {
		diags, _ := runUnsafeRulesWithDemand(t, code, rule.EditDemandAutofix, rules...)
		got := diags[splice.Name]
		if len(got) != 2 || len(got[0].Fixes()) != 0 || len(got[1].Fixes()) != 1 {
			t.Errorf("with %s first, expected a fix only for the ordinary property, got %v", rules[0].Name, diags)
		}
	}
}

func TestNoUnsafeRulesContextForPromiseChecks(t *testing.T) {
	t.Parallel()

	const code = `
declare const key: unique symbol;
declare const promises: { [key]: Promise<void>; [s: symbol]: unknown };
declare const sets: { [key]: Set<string>; [s: symbol]: unknown };
declare function make(cb: (k: typeof key) => void): Set<string>;
function run() {
  return make(k => {
    promises[k].finally(async () => {});
    promises[k].then(() => {}, () => {});
    void [...sets[k]].length;
  });
}
const obj: { read(k: typeof key): void } = {
  read(k) { return promises[k]; },
};
`
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	misused := no_misused_promises.NoMisusedPromisesRule
	finally := no_async_promise_finally.NoAsyncPromiseFinallyRule
	for _, tc := range []struct {
		first, second rule.Rule
		want          string
	}{
		{assignment, misused, "voidReturnProperty"},
		{assignment, promise_function_async.PromiseFunctionAsyncRule, "missingAsync"},
		{misused, promise_function_async.PromiseFunctionAsyncRule, "missingAsync"},
		{promise_function_async.PromiseFunctionAsyncRule, misused, "voidReturnProperty"},
		{NoUnsafeReturnRule, finally, "no-async-promise-finally"},
		{NoUnsafeReturnRule, prefer_then_catch.PreferThenCatchRule, "prefer-then-catch"},
		{NoUnsafeReturnRule, prefer_set_size.PreferSetSizeRule, "prefer-set-size"},
	} {
		for _, rules := range [][]rule.Rule{{tc.first, tc.second}, {tc.second, tc.first}} {
			diags, _ := runUnsafeRules(t, code, rules...)
			if got := diags[tc.second.Name]; len(got) != 1 || got[0].Message.Id != tc.want {
				t.Errorf("with %s first, expected %s, got %v", rules[0].Name, tc.want, diags)
			}
		}
	}
}

func TestNoUnsafeReturnBindsCapturedParametersBeforeAsyncFix(t *testing.T) {
	t.Parallel()

	// Each nested function is the first to read its callback's key. Widening
	// it to symbol would suggest async for numbers and miss the real promise.
	const code = `
declare const key: unique symbol;
declare const values: { [key]: number; [s: symbol]: number | Promise<number> };
declare const promises: { [key]: Promise<number>; [s: symbol]: unknown };
declare function register(cb: (k: typeof key) => Promise<void>): void;
register(async k => {
  const obj = { get: () => { return values[k]; } };
  const n: number = obj.get();
});
register(async k => {
  const obj = { get: function () { return values[k]; } };
});
register(async k => {
  function get() { return values[k]; }
});
register(async k => {
  const obj = { get() { return values[k]; } };
});
register(async k => {
  class Reader { get() { return values[k]; } }
});
register(async k => {
  const obj = { get: () => { return promises[k]; } };
});
`
	asyncRule := promise_function_async.PromiseFunctionAsyncRule
	wantPos := strings.Index(code, "() => { return promises[k]")
	for _, rules := range [][]rule.Rule{{asyncRule, NoUnsafeReturnRule}, {NoUnsafeReturnRule, asyncRule}} {
		diags, _ := runUnsafeRulesWithDemand(t, code, rule.EditDemandAutofix, rules...)
		got := diags[asyncRule.Name]
		if len(diags) != 1 || len(got) != 1 || got[0].Message.Id != "missingAsync" {
			t.Errorf("with %s first, expected only one missingAsync, got %v", rules[0].Name, diags)
			continue
		}
		fixes := got[0].Fixes()
		if len(fixes) != 1 || fixes[0].Text != "async " || fixes[0].Range.Pos() != wantPos || fixes[0].Range.Len() != 0 {
			t.Errorf("with %s first, expected async only on the promise-returning arrow, got %v", rules[0].Name, fixes)
		}
	}
}

func TestNoUnsafeReturnBindsCallbacksBeforeArrayMethodChecks(t *testing.T) {
	t.Parallel()

	// A rule checking the call can read values[k] before visiting the arrow.
	// Widening k to symbol can hide a diagnostic or introduce a spurious one.
	comparator := no_boolean_sort_comparator.NoBooleanSortComparatorRule
	condition := no_unnecessary_condition.NoUnnecessaryConditionRule
	const unsafeValues = "{ [key]: any; [s: symbol]: number }"
	const predicate = "return list.some(k => values[k]);"
	for _, tc := range []struct {
		name, values, body string
		reporter, other    rule.Rule
		want               string
	}{
		{"inline comparator", unsafeValues, "return list.sort(k => values[k]);", NoUnsafeReturnRule, comparator, "unsafeReturn"},
		{"forward comparator reference", unsafeValues, `const invoke = () => list.sort(cb);
  const cb = (k => values[k]) satisfies (k: typeof key) => number;
  return cb;`, NoUnsafeReturnRule, comparator, "unsafeReturn"},
		{"safe predicate", "{ [key]: 1; [s: symbol]: any[] }", predicate, condition, NoUnsafeReturnRule, "alwaysTruthy"},
		{"truthy predicate", "{ [key]: true; [s: symbol]: any }", predicate, condition, NoUnsafeReturnRule, "alwaysTruthy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code := `
declare const key: unique symbol;
declare const values: ` + tc.values + `;
declare const list: Array<typeof key>;
function fn(flag: boolean) {
  if (flag) return new Set<string>();
  ` + tc.body + `
}
`
			for _, rules := range [][]rule.Rule{{tc.reporter, tc.other}, {tc.other, tc.reporter}} {
				diags, _ := runUnsafeRules(t, code, rules...)
				got := diags[tc.reporter.Name]
				if len(diags) != 1 || len(got) != 1 || got[0].Message.Id != tc.want || got[0].Range.Pos() != strings.Index(code, "values[k]") {
					t.Errorf("with %s first, expected only %s at values[k], got %v", rules[0].Name, tc.want, diags)
				}
			}
		})
	}
}

func TestNoUnsafeReturnBindsParametersBeforePromiseChecks(t *testing.T) {
	t.Parallel()

	const declarations = `
declare const key: unique symbol;
declare const promises: { [key]: Promise<number>; [s: symbol]: unknown };
declare const jobs: { [key]: () => Promise<void>; [s: symbol]: () => void };
declare const values: { [key]: any; [s: symbol]: string };
`
	always := return_await.ReturnAwaitRule
	always.Run = func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		return return_await.ReturnAwaitRule.Run(ctx, []any{"always"})
	}
	for _, tc := range []struct {
		check rule.Rule
		body  string
		want  string
	}{
		{always, "(async k => { return promises[k]; }) satisfies (k: typeof key) => Promise<number>;", "requiredPromiseAwait"},
		{return_await.ReturnAwaitRule, "(async k => { return await promises[k]; }) satisfies (k: typeof key) => Promise<number>;", "disallowedPromiseAwait"},
		{no_misused_promises.NoMisusedPromisesRule, "(k => { return jobs[k]; }) satisfies (k: typeof key) => () => void;", "voidReturnReturnValue"},
		{no_misused_promises.NoMisusedPromisesRule, "const obj: { read(k: typeof key): void } = { read(k) { return promises[k]; } };", "voidReturnProperty"},
		{always, "(async k => { return values[k]; }) satisfies (k: typeof key) => Promise<string>;", "unsafeReturn"},
	} {
		for _, rules := range [][]rule.Rule{{tc.check, NoUnsafeReturnRule}, {NoUnsafeReturnRule, tc.check}} {
			diags, _ := runUnsafeRulesWithDemand(t, declarations+tc.body, rule.EditDemandAutofix, rules...)
			name := tc.check.Name
			if tc.want == "unsafeReturn" {
				name = NoUnsafeReturnRule.Name
			}
			got := diags[name]
			if len(diags) != 1 || len(got) != 1 || got[0].Message.Id != tc.want {
				t.Errorf("with %s first, expected only %s for %s, got %v", rules[0].Name, tc.want, tc.body, diags)
			} else if name == always.Name && len(got[0].Fixes()) == 0 {
				t.Errorf("with %s first, expected an await fix for %s", rules[0].Name, tc.body)
			}
		}
	}
}

func TestNoUnsafeReturnBindsCallbacksOnArrowEntry(t *testing.T) {
	t.Parallel()

	// The void-return check may read the returned function before the return rule.
	const code = `
declare const key: unique symbol;
declare const good: { [key]: () => void; [s: symbol]: () => number };
declare const bad: { [key]: () => number; [s: symbol]: () => void };
declare const mixed: { [key]: () => number; [s: symbol]: any };
(k => good[k]) satisfies (k: typeof key) => () => void;
(k => bad[k]) satisfies (k: typeof key) => () => void;
(k => mixed[k]) satisfies (k: typeof key) => () => void;
(k => { return good[k]; }) satisfies (k: typeof key) => () => void;
(k => { return bad[k]; }) satisfies (k: typeof key) => () => void;
(k => { return mixed[k]; }) satisfies (k: typeof key) => () => void;
`
	strict := strict_void_return.StrictVoidReturnRule
	for _, rules := range [][]rule.Rule{{strict, NoUnsafeReturnRule}, {NoUnsafeReturnRule, strict}} {
		diags, _ := runUnsafeRules(t, code, rules...)
		got := diags[strict.Name]
		if len(diags) != 1 || len(got) != 4 {
			t.Fatalf("with %s first, expected only four nonVoidFunc diagnostics, got %v", rules[0].Name, diags)
		}
		offset := 0
		for i, expr := range []string{"bad[k]", "mixed[k]", "bad[k]", "mixed[k]"} {
			pos := offset + strings.Index(code[offset:], expr)
			if got[i].Message.Id != "nonVoidFunc" || got[i].Range.Pos() != pos {
				t.Errorf("with %s first, expected nonVoidFunc at %s, got %v", rules[0].Name, expr, diags)
			}
			offset = pos + len(expr)
		}
	}
}

func TestNoUnsafeReturnBindsMethodBeforeObjectChecks(t *testing.T) {
	t.Parallel()

	const code = `
declare const key: unique symbol;
declare const values: { [key]: any; [s: symbol]: string };
const direct: { read(k: typeof key): void } = {
  read(k) { return values[k]; },
};
const obj: { before(x: number): void; child: { read(k: typeof key): void } } = {
  before(x) {},
  child: { read(k) { return values[k]; } },
};
`
	strict := strict_void_return.StrictVoidReturnRule
	for _, rules := range [][]rule.Rule{
		{strict, NoUnsafeReturnRule},
		{NoUnsafeReturnRule, strict},
		{no_unsafe_assignment.NoUnsafeAssignmentRule, NoUnsafeReturnRule, strict},
	} {
		diags, _ := runUnsafeRules(t, code, rules...)
		for name, id := range map[string]string{NoUnsafeReturnRule.Name: "unsafeReturn", strict.Name: "nonVoidReturn"} {
			if got := diags[name]; len(got) != 2 || got[0].Message.Id != id || got[1].Message.Id != id {
				t.Errorf("with %s first, expected %s on both methods, got %v", rules[0].Name, id, diags)
			}
		}
	}
}

func TestNoUnsafeReturnBindsNestedMethodParameters(t *testing.T) {
	t.Parallel()

	// A checked parent covers both branches, but the child's assertion
	// can also introduce a signature inside an otherwise untyped object.
	const code = `
declare const key: unique symbol, cond: boolean;
declare const safe: { [key]: number; [s: symbol]: any };
declare const unsafe: { [key]: any; [s: symbol]: number };
type Item = { read(k: typeof key): number };
const tree: { items: Item[]; read(n: number): number } = {
  items: [cond ? { read(k) { return safe[k]; } } : { read(k) { return unsafe[k]; } }],
  read(n) { return n; },
};
const annotated = {
  read({ k }: { k: typeof key }) { if (cond) return safe[k]; return (n = 0) => 1; },
};
const plain = {
  items: [{ read(k) { return safe[k]; } }] satisfies Item[],
  child: (cond ? { read(k) { return unsafe[k]; } } : null) as Item | null,
  nested: [{
    read(n = 0) { return n; },
    cb: (k => { void safe[k].toFixed; void unsafe[k].toFixed; }) satisfies (k: typeof key) => void,
  }],
};`
	member := no_unsafe_member_access.NoUnsafeMemberAccessRule
	diags, _ := runUnsafeRules(t, code, NoUnsafeReturnRule, member)
	got := diags[NoUnsafeReturnRule.Name]
	if len(got) != 2 || got[0].Range.Pos() != strings.Index(code, "return unsafe") ||
		got[1].Range.Pos() != strings.LastIndex(code, "return unsafe") {
		t.Fatalf("expected unsafe returns only at the two unsafe lookups, got %v", got)
	}
	// The method check must also bind the sibling callback before a
	// member access can widen its key to symbol and swap the diagnostics.
	if got := diags[member.Name]; len(got) != 1 || got[0].Range.Pos() != strings.LastIndex(code, "toFixed") {
		t.Errorf("expected a member diagnostic only on unsafe[k].toFixed, got %v", got)
	}
}

func TestNoUnsafeReturnBindsMethodParametersInOrder(t *testing.T) {
	t.Parallel()

	// Reading k before its binding has been assigned widens the unique
	// symbol and selects the symbol index signature in both defaults.
	const code = `
declare const key: unique symbol;
declare const seed: { k: typeof key; a?: undefined; b?: undefined };
declare const safe: { [key]: number; [s: symbol]: any };
declare const unsafe: { [key]: any; [s: symbol]: number };
const obj = {
  first({ k } = seed, x = safe[k]) { return x; },
  second({ k } = seed, y = unsafe[k]) { return y; },
  third({ k, a = safe[k] } = seed) { return a; },
  fourth({ k, b = unsafe[k] } = seed) { return b; },
};`
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	for _, rules := range [][]rule.Rule{
		{NoUnsafeReturnRule}, {NoUnsafeReturnRule, assignment}, {assignment, NoUnsafeReturnRule},
	} {
		diags, _ := runUnsafeRules(t, code, rules...)
		got := diags[NoUnsafeReturnRule.Name]
		if len(got) != 2 {
			t.Fatalf("with %s first, expected unsafe returns of y and b, got %v", rules[0].Name, got)
		}
		for i, expr := range []string{"return y", "return b"} {
			if got[i].Message.Id != "unsafeReturn" || got[i].Range.Pos() != strings.Index(code, expr) {
				t.Errorf("with %s first, expected unsafeReturn at %s, got %v", rules[0].Name, expr, got)
			}
		}
	}
}

func TestNoUnsafeReturnResolvesDeclaredReturnTypes(t *testing.T) {
	t.Parallel()

	// A type query in the receiving signature can bind another callback.
	const declarations = `
declare const key: unique symbol;
declare const items: { [key]: { value: number }; [s: symbol]: any };
`
	const callback = `
const callback = (k => { void items[k].value; return /ok/; }) satisfies (k: typeof key) => RegExp;
`
	member := no_unsafe_member_access.NoUnsafeMemberAccessRule
	for _, fn := range []string{
		"function fn(): ReturnType<typeof callback> { return /ok/; }",
		"function fn(n: number): ReturnType<typeof callback>; function fn(n: number) { return /ok/; }",
		"const fn: () => ReturnType<typeof callback> = () => /ok/;",
		"interface Job<T> { then: typeof callback; value: T } function fn(x: Job<1>): Job<number> { return x; }",
		"type Rows = ReturnType<typeof callback>[]; function fn(x: RegExp[][]): Rows[] { return x; }",
		"declare function create(...args: ReturnType<typeof callback>[]): Set<string>; function fn() { return create(); }",
		"declare const a: { value: ReturnType<typeof callback> }, b: { value: RegExp }; function fn() { return [a === b]; }",
	} {
		diags, _ := runUnsafeRules(t, declarations+fn+callback, NoUnsafeReturnRule, member)
		if len(diags) != 0 {
			t.Errorf("%s: unexpected diagnostics %v", fn, diags)
		}
	}
}

func TestNoUnsafeRulesResolveRegExpTruthiness(t *testing.T) {
	t.Parallel()

	// Looking up the members of RegExp resolves the type query in Holder
	// before the member-access rule reads the captured key.
	const declarations = `export {};
declare const key: unique symbol;
declare const items: { [key]: { value: number }; [s: symbol]: any };
interface Holder<T> { cb: T }
declare global { interface RegExp extends Holder<typeof callback> {} }
`
	const callback = `
const callback = (k => { void items[k].value; return true; }) satisfies (k: typeof key) => boolean;
`
	for _, tc := range []struct {
		r          rule.Rule
		expression string
	}{
		{NoUnsafeReturnRule, "function fn() { return !/ok/; }"},
		{no_unsafe_assignment.NoUnsafeAssignmentRule, "const n = +(!/ok/);"},
	} {
		diags, _ := runUnsafeRules(t, declarations+tc.expression+callback, tc.r, no_unsafe_member_access.NoUnsafeMemberAccessRule)
		if len(diags) != 0 {
			t.Errorf("%s: unexpected diagnostics %v", tc.r.Name, diags)
		}
	}
}

func TestNoUnsafeReturnBindsCallbacksWhenSkippingSignature(t *testing.T) {
	t.Parallel()

	// await-thenable reads the callback parameter independently. Neither a
	// safe type argument nor a single inferred return should widen the key.
	const code = `
declare const key: unique symbol;
declare const numbers: { [key]: number; [s: symbol]: unknown };
declare function make(cb: (k: typeof key) => Promise<void>): Set<string>;
declare function wrap(cb: (k: typeof key) => Promise<void>): Set<any>;
declare function count(cb: (k: typeof key) => Promise<void>): number;
declare function deferCount(cb: () => number): Set<string>;
declare function fromObject(obj: { read(): number }): Set<string>;
declare function gen<T>(cb: (k: typeof key) => T): T;
declare function accept(one: () => Set<string> | RegExp, two: (k: typeof key) => Promise<void>): void;
declare function finish<T>(cb: (k: typeof key) => T): never;
accept(() => new Set<string>(), async k => { await numbers[k]; });
accept((() => /ok/), async k => { await numbers[k]; });
function implicitExit(flag: boolean) {
  if (flag) return /ok/;
  finish(async k => { await numbers[k]; });
}
function forward() { return make(action); }
const action = (async k => { await numbers[k]; }) satisfies (k: typeof key) => Promise<void>;
function block() {
  return make(async k => { await numbers[k]; });
}
const concise = () => wrap(async function(k) { await numbers[k]; });
function later(flag: boolean) {
  if (flag) return new Set<string>();
  return count(async k => { await numbers[k]; });
}
function pattern(flag: boolean) {
  if (flag) return /a/;
  return count(async k => { await numbers[k]; });
}
function nested() {
  return deferCount(() => count(async k => { await numbers[k]; }));
}
function getter() {
  return fromObject({ get read() {
    return () => count(async k => { await numbers[k]; });
  } });
}
function indirect(flag: boolean) {
  if (flag) return [1] as const;
  const result = gen(async k => { await numbers[k]; });
  return result;
}
function* generator(flag: boolean) {
  if (flag) return [1] as const;
  yield gen(async k => { await numbers[k]; });
}
export default [
  (k, check = async () => { await numbers[k]; }) => /abc/,
] satisfies Array<(k: typeof key, check?: () => Promise<void>) => RegExp>;
`
	awaitRule := await_thenable.AwaitThenableRule
	for _, rules := range [][]rule.Rule{{NoUnsafeReturnRule, awaitRule}, {awaitRule, NoUnsafeReturnRule}} {
		diags, _ := runUnsafeRules(t, code, rules...)
		if got := diags[awaitRule.Name]; len(got) != 13 {
			t.Fatalf("with %s first, expected thirteen non-thenable awaits, got %d", rules[0].Name, len(got))
		}
		for _, d := range diags[awaitRule.Name] {
			if d.Message.Id != "await" {
				t.Errorf("unexpected diagnostic: %v", d)
			}
		}
	}
}

func TestNoUnsafeAssignmentBindsCallbacksInSkippedExpressions(t *testing.T) {
	t.Parallel()

	const code = `
declare const key: unique symbol;
declare const texts: { [key]: string; [s: symbol]: unknown };
declare function configure(cb: (k: typeof key) => Promise<void>): { pattern: RegExp };
declare function make(cb: (k: typeof key) => Promise<void>): number;
declare function keygen<T>(cb: (k: typeof key) => T): 'sub';
configure(async k => { await texts[k]; }).pattern = /ok/;
const computed = { [keygen(async k => { await texts[k]; })]: /ok/ };
function reset() { settings.pattern = /ok/; }
function create() { return configure(async k => { await texts[k]; }); }
const settings = create();
const obj: { read(x: string): void; value: number; sub?: unknown } = {
  read(x) {},
  value: make(async k => { await texts[k]; }),
  [keygen(async k => { await texts[k]; })]() {},
};
`
	awaitRule := await_thenable.AwaitThenableRule
	diags, _ := runUnsafeRules(t, code, no_unsafe_assignment.NoUnsafeAssignmentRule, awaitRule)
	if got := diags[awaitRule.Name]; len(got) != 5 {
		t.Errorf("expected five non-thenable awaits in receivers, sibling initializers and computed names, got %v", diags)
	}
	for _, d := range diags[awaitRule.Name] {
		if d.Message.Id != "await" {
			t.Errorf("unexpected diagnostic: %v", d)
		}
	}
}

func TestNoUnsafeAssignmentChecksGenericParameterDefaults(t *testing.T) {
	t.Parallel()

	const code = `
declare const key: unique symbol;
declare const values: { [key]: any; [s: symbol]: { member: string } };
declare function call(first: <T>(x: number) => void, second: (k: typeof key) => void): void;
call(<T>(x = 2) => {}, k => { values[k].member; const v = values[k]; });
`
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	member := no_unsafe_member_access.NoUnsafeMemberAccessRule
	for _, rules := range [][]rule.Rule{{assignment, member}, {member, assignment}} {
		diags, _ := runUnsafeRules(t, code, rules...)
		if len(diags[member.Name]) != 1 || len(diags[assignment.Name]) != 1 {
			t.Errorf("with %s first, expected an unsafe member access and assignment, got %v", rules[0].Name, diags)
		}
	}
}

func TestNoUnsafeAssignmentBindsCallbacksOnArrowExit(t *testing.T) {
	t.Parallel()

	// Skipping the receiver of the RegExp assignment would leave the first
	// query of a concise callback body to an arrow exit listener.
	const declarations = `
declare const key: unique symbol;
declare const promises: { [key]: Promise<number>; [s: symbol]: unknown };
declare const values: { [key]: number; [s: symbol]: unknown };
declare function configure(cb: (k: typeof key) => Promise<number>): { pattern: RegExp };
`
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	always := return_await.ReturnAwaitRule
	always.Run = func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		return return_await.ReturnAwaitRule.Run(ctx, []any{"always"})
	}
	for _, tc := range []struct {
		check rule.Rule
		code  string
		want  string
		at    string
	}{
		{require_await.RequireAwaitRule, `
configure(async k => promises[k]).pattern = /ok/;
configure(async k => { return promises[k]; }).pattern = /ok/;
configure(async k => values[k]).pattern = /ok/;
`, "missingAwait", "=> values[k]"},
		{return_await.ReturnAwaitRule, `
configure(async k => await promises[k]).pattern = /ok/;
`, "disallowedPromiseAwait", "await promises[k]"},
		{always, "configure(async k => promises[k]).pattern = /ok/;", "requiredPromiseAwait", "promises[k]"},
	} {
		code := declarations + tc.code
		for _, rules := range [][]rule.Rule{{assignment, tc.check}, {tc.check, assignment}} {
			diags, _ := runUnsafeRulesWithDemand(t, code, rule.EditDemandAutofix, rules...)
			got := diags[tc.check.Name]
			if len(diags) != 1 || len(got) != 1 || got[0].Message.Id != tc.want || got[0].Range.Pos() != strings.Index(code, tc.at) {
				t.Errorf("with %s first, expected one %s at %q, got %v", rules[0].Name, tc.want, tc.at, diags)
				continue
			}
			if tc.want == "requiredPromiseAwait" {
				fixes := got[0].Fixes()
				if len(fixes) != 1 || fixes[0].Text != "await " || fixes[0].Range.Pos() != got[0].Range.Pos() || fixes[0].Range.Len() != 0 {
					t.Errorf("expected an await insertion before promises[k], got %v", fixes)
				}
			}
		}
	}
}

func TestNoUnsafeRulesNestedMethodChecks(t *testing.T) {
	t.Parallel()

	t.Run("unused function properties", func(t *testing.T) {
		t.Parallel()

		assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
		_, base := runUnsafeRules(t, "const obj = { child: {} } as const;", assignment)
		diags, count := runUnsafeRules(t, "const obj = { child: { read: n => n, copy: function (x) { return x; } } } as const;", assignment)
		if len(diags) != 0 || count != base {
			t.Errorf("unused functions created %d extra types, diagnostics: %v", count-base, diags)
		}
	})

	t.Run("unrelated properties of an ancestor", func(t *testing.T) {
		t.Parallel()

		const prefix = `type Item = { read(n: number): number };
const tree: unknown = { item: { read(n = 0) { return n; } } as Item, other: [`
		const suffix = "] };"
		_, base := runUnsafeRules(t, prefix+suffix, NoUnsafeReturnRule)
		diags, count := runUnsafeRules(t, prefix+strings.Repeat("{},", 32)+suffix, NoUnsafeReturnRule)
		if len(diags) != 0 || count != base {
			t.Errorf("unused properties created %d extra types, diagnostics: %v", count-base, diags)
		}
	})

	t.Run("contextual keys through logical operators and spreads", func(t *testing.T) {
		t.Parallel()

		// Losing the unique symbol selects the other index signature and
		// reverses which member accesses are unsafe.
		const code = `
declare const key: unique symbol, flag: boolean;
declare const safe: { [key]: { value: number }; [s: symbol]: any };
declare const unsafe: { [key]: any; [s: symbol]: { value: number } };
type Item = { read(k: typeof key): number };
declare const prior: Item | undefined;
const spread: Item = { ...{ read(k) { return safe[k].value; } } };
const branch: Item | false = flag && { read(k) { return safe[k].value; } };
const tree = {
  first: prior || ({ read(k) { return safe[k].value; } }),
  second: prior ?? ({ read(k) { return unsafe[k].value; } }),
};`
		member := no_unsafe_member_access.NoUnsafeMemberAccessRule
		diags, _ := runUnsafeRules(t, code, member)
		if got := diags[member.Name]; len(got) != 1 || got[0].Message.Id != "unsafeMemberExpression" ||
			got[0].Range.Pos() != strings.LastIndex(code, "value") {
			t.Fatalf("expected a diagnostic only at unsafe[k].value, got %v", got)
		}
	})

	checkGrowth := func(name, prefix, suffix string, rules ...rule.Rule) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			typesAtDepth := func(depth int) int {
				t.Helper()
				const prelude = `
type Tree = { read(n: number): number; child: Tree | number };
declare const seed: number, cond: boolean, leaf: Tree;
declare const item: { value: number }, prior: object | undefined;
const o = `
				code := prelude + strings.Repeat(prefix, depth) + "leaf" + strings.Repeat(suffix, depth) + ";"
				diags, count := runUnsafeRules(t, code, rules...)
				if len(diags) != 0 {
					t.Fatalf("unexpected diagnostics at depth %d: %v", depth, diags)
				}
				return count
			}
			// Each object check creates a fresh anonymous type. Compare increments
			// to exclude the fixed cost of initializing the checker.
			n8, n16, n32 := typesAtDepth(8), typesAtDepth(16), typesAtDepth(32)
			if n32-n16 > 2*(n16-n8) {
				t.Errorf("type creation grew faster than nesting depth: 8=%d, 16=%d, 32=%d", n8, n16, n32)
			}
		})
	}

	for _, order := range []struct{ name, prefix, suffix string }{
		{"method first", "{ read(n = 0) { return 1; }, child: ", "}"},
		{"method last", "{ child: ", ", read(n = 0) { return 1; } }"},
		{"method returning a parameter", "{ read(n = 0) { return n; }, child: ", "}"},
		{"method with a referenced default first", "{ read(n = seed) { return n; }, child: ", "}"},
		{"method with a referenced default last", "{ child: ", ", read(n = seed) { return n; } }"},
		{"arrow returning a parameter", "{ child: ", ", read: (n = 0) => n }"},
		{"typed arrow in parentheses", "({ read: (n: number) => n, child: ", " })"},
		{"typed arrow in a const assertion", "{ read: (n: number) => n, child: ", " } as const"},
		{"arrow with a referenced default", "({ read: (n = seed) => n, child: ", " } as const)"},
	} {
		checkGrowth(order.name, order.prefix, order.suffix, NoUnsafeReturnRule, no_unsafe_assignment.NoUnsafeAssignmentRule)
	}

	// Run the return rule alone so the assignment rule cannot check the
	// initializer first. Either the outer or the inner method can run first.
	const method = "read(n = seed) { return n; }"
	checkGrowth("array", "{ "+method+", child: [", "] }", NoUnsafeReturnRule)
	checkGrowth("array first", "{ child: [", "], "+method+" }", NoUnsafeReturnRule)
	checkGrowth("true branch", "{ "+method+", child: cond ? ", " : null }", NoUnsafeReturnRule)
	checkGrowth("false branch first", "{ child: cond ? null : ", ", "+method+" }", NoUnsafeReturnRule)
	checkGrowth("satisfies", "{ "+method+", child: ", " } satisfies Tree", NoUnsafeReturnRule)
	checkGrowth("type assertion first", "{ child: ", ", "+method+" } as Tree", NoUnsafeReturnRule)

	const read = "read(n = item) { return n.value; }"
	member := no_unsafe_member_access.NoUnsafeMemberAccessRule
	checkGrowth("logical and", "{ "+read+", child: cond && ", " }", member)
	checkGrowth("logical or", "{ "+read+", child: cond || ", " }", member)
	checkGrowth("nullish first", "{ child: prior ?? ", ", "+read+" }", member)
	checkGrowth("object spread", "{ "+read+", child: { ...", " } }", member)
	checkGrowth("array spread first", "{ child: [...[", "]], "+read+" }", member)
}

func TestNoUnsafeAssignmentScopesWrappedPropertyChecks(t *testing.T) {
	t.Parallel()

	// Make a walk past the nested literal observable. With a string context
	// on the outer object, looking up its length property would yield number.
	// The assignment listener should stop that lookup only while it runs.
	const code = `
declare const unsafe: any;
const a = { length: ({ value: unsafe }) };
const b = { length: { value: unsafe } as const };
`
	assignment := no_unsafe_assignment.NoUnsafeAssignmentRule
	reports := 0
	assignment.Run = func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		tc := ctx.TypeChecker
		var outer, inner *ast.Node
		ctx = ctx.WithReporter(assignment.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
			reports++
			if tc.GetContextualType(inner, checker.ContextFlagsSignature) != nil {
				t.Error("property check reached the outer object")
			}
		})
		listeners := no_unsafe_assignment.NoUnsafeAssignmentRule.Run(ctx, options)
		key := rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression)
		check := listeners[key]
		listeners[key] = func(node *ast.Node) {
			if ast.IsVariableDeclaration(node.Parent) {
				outer = node
				return
			}
			inner = node
			checker.Checker_pushContextualType(tc, outer, tc.GetStringType(), false)
			defer checker.Checker_popContextualType(tc)
			check(node)
			if tc.GetContextualType(node, checker.ContextFlagsSignature) != tc.GetNumberType() {
				t.Error("property check did not restore the outer context")
			}
		}
		return listeners
	}
	runUnsafeRules(t, code, assignment)
	if reports != 2 {
		t.Fatalf("expected two unsafe properties, got %d", reports)
	}
}

func TestNoUnsafeRulesSkipUnusedCallbackParameters(t *testing.T) {
	t.Parallel()

	const declarations = `
declare function consume(cb: (x: number) => void): void;
declare function map(cb: (x: number) => number): void;
`
	const calls = `
consume(x => {});
consume(function (x) { console.log(x); });
map(x => 1);
map(function (x) { return 1; });
`
	for _, r := range []rule.Rule{NoUnsafeReturnRule, no_unsafe_assignment.NoUnsafeAssignmentRule} {
		t.Run(r.Name, func(t *testing.T) {
			t.Parallel()
			// Syntax-only listeners and rules that only track scope here
			// should not force the checker to infer any callback signatures.
			for _, rules := range [][]rule.Rule{
				{r}, {r, no_undefined.NoUndefinedRule},
				{r, require_await.RequireAwaitRule, return_await.ReturnAwaitRule, prefer_readonly.PreferReadonlyRule},
				{r, no_loop_func.NoLoopFuncRule, no_unnecessary_type_parameters.NoUnnecessaryTypeParametersRule},
			} {
				_, base := runUnsafeRules(t, declarations, rules...)
				diags, count := runUnsafeRules(t, declarations+calls, rules...)
				if len(diags) != 0 || count != base {
					t.Errorf("unused callbacks created %d extra types, diagnostics: %v", count-base, diags)
				}
			}
		})
	}
}

func TestNoUnsafeAssignmentDoesNotRecheckConditionalBeforeMethod(t *testing.T) {
	t.Parallel()

	// A method with a binding query must not make the checker revisit
	// the preceding conditional and its nested object initializers.
	const child = "child: cond ? { nested: { value: 1 } } : null,"
	types := func(properties string) int {
		t.Helper()
		code := "declare const cond: boolean, seed: number, opts: { seed: number }; const o = { " + properties + " };"
		assignments, count := runUnsafeRules(t, code, no_unsafe_assignment.NoUnsafeAssignmentRule)
		if len(assignments) != 0 {
			t.Fatalf("unexpected assignments: %v", assignments)
		}
		return count
	}
	withoutMethod := types(child) - types("")
	for _, method := range []string{
		"read(n = 0) { const copy = n; return copy; }",
		"read(n = seed) { const copy = n; return copy; }",
		"read(n = opts.seed): number { const copy = n; return copy; }",
	} {
		if withMethod := types(child+method) - types(method); withMethod > withoutMethod {
			t.Errorf("conditional created %d types with %q, %d without", withMethod, method, withoutMethod)
		}
	}
}

func runUnsafeRules(t *testing.T, code string, rules ...rule.Rule) (map[string][]rule.RuleDiagnostic, int) {
	t.Helper()
	return runUnsafeRulesWithDemand(t, code, rule.EditDemandNone, rules...)
}

func runUnsafeRulesWithDemand(t *testing.T, code string, demand rule.EditDemand, rules ...rule.Rule) (map[string][]rule.RuleDiagnostic, int) {
	t.Helper()
	return runUnsafeRulesInFile(t, "combined_context_sensitive.ts", code, demand, rules...)
}

func runUnsafeRulesInFile(t *testing.T, filename, code string, demand rule.EditDemand, rules ...rule.Rule) (map[string][]rule.RuleDiagnostic, int) {
	t.Helper()
	root := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(root.Dir, filename)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{entryPath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	prog, err := hostfs.CreateProgramFromOptionsLenient(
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
	sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
	if sf == nil {
		t.Fatalf("program did not contain %s", entryPath)
	}
	lintProg := lintprogram.NewFromCompiler(prog)
	plan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintProg},
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			configured := make([]rule.ConfiguredRule, len(rules))
			for i, r := range rules {
				configured[i] = rule.ConfiguredRule{
					Name:             r.Name,
					Severity:         rule.SeverityError,
					RequiresTypeInfo: r.RequiresTypeInfo,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return r.Run(ctx, nil)
					},
				}
			}
			return configured
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	diags := make(map[string][]rule.RuleDiagnostic)
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       plan,
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(d rule.RuleDiagnostic) {
				diags[d.RuleName] = append(diags[d.RuleName], d)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	return diags, prog.TypeCount()
}
