package promise_function_async

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// Expected diagnostics and outputs also verified with typescript-eslint v8.29.1.
func TestPromiseFunctionAsyncExportAndTokenBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PromiseFunctionAsyncRule, nil, []rule_tester.InvalidTestCase{
		{
			Code:   "export function f() { return Promise.resolve(1); }",
			Output: []string{"export async function f() { return Promise.resolve(1); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Message: "Functions that return promises must be async.", Line: 1, Column: 8, EndLine: 1, EndColumn: 18}},
		},
		{
			Code:   "export default function () { return Promise.resolve(1); }",
			Output: []string{"export default async function () { return Promise.resolve(1); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Message: "Functions that return promises must be async.", Line: 1, Column: 16, EndLine: 1, EndColumn: 25}},
		},
		{
			Code:   "declare const key: unique symbol; class C { static/*x*/[key]() { return Promise.resolve(1); } }",
			Output: []string{"declare const key: unique symbol; class C { static/*x*/ async [key]() { return Promise.resolve(1); } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Message: "Functions that return promises must be async.", Line: 1, Column: 45, EndLine: 1, EndColumn: 61}},
		},
		{
			Code:   "class C { static/* x */m() { return Promise.resolve(1); } }",
			Output: []string{"class C { static/* x */ async m() { return Promise.resolve(1); } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Message: "Functions that return promises must be async.", Line: 1, Column: 11, EndLine: 1, EndColumn: 25}},
		},
		{
			Code:   "const o = {m() { return Promise.resolve(1); }};",
			Output: []string{"const o = { async m() { return Promise.resolve(1); }};"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Message: "Functions that return promises must be async.", Line: 1, Column: 12, EndLine: 1, EndColumn: 13}},
		},
		{
			Code:   "class C { static m() { return Promise.resolve(1); } }",
			Output: []string{"class C { static async m() { return Promise.resolve(1); } }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Message: "Functions that return promises must be async.", Line: 1, Column: 11, EndLine: 1, EndColumn: 19}},
		},
	})
}

// Unlike the method-formatting cases above, these need only lexical separation.
func TestPromiseFunctionAsyncExpressionTokenBoundaries(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PromiseFunctionAsyncRule, nil, []rule_tester.InvalidTestCase{
		{Code: "function f(){return()=>Promise.resolve(1);}", Output: []string{"function f(){return async ()=>Promise.resolve(1);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function f(){throw()=>Promise.resolve(1);}", Output: []string{"function f(){throw async ()=>Promise.resolve(1);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function* f(){yield()=>Promise.resolve(1);}", Output: []string{"function* f(){yield async ()=>Promise.resolve(1);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function f(){return(x:number)=>Promise.resolve(x);}", Output: []string{"function f(){return async (x:number)=>Promise.resolve(x);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function f(){return<T>(x:T)=>Promise.resolve(x);}", Output: []string{"function f(){return async <T>(x:T)=>Promise.resolve(x);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function f(){return/*keep*/()=>Promise.resolve(1);}", Output: []string{"function f(){return/*keep*/async ()=>Promise.resolve(1);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: `function f(){return
()=>Promise.resolve(1);}`, Output: []string{`function f(){return
async ()=>Promise.resolve(1);}`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function f(){return(()=>Promise.resolve(1));}", Output: []string{"function f(){return(async ()=>Promise.resolve(1));}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "function f(){return()=>{return()=>Promise.resolve(1)}}", Output: []string{"function f(){return()=>{return async ()=>Promise.resolve(1)}}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "const f=function(){return()=>Promise.resolve(1)};", Output: []string{"const f=function(){return async ()=>Promise.resolve(1)};"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
		{Code: "const c=<C value={()=>Promise.resolve(1)}/>;", Output: []string{"const c=<C value={async ()=>Promise.resolve(1)}/>;"}, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}}},
	})
}

func buildDiamondInterfaceHierarchy(depth int) string {
	var sb strings.Builder
	sb.WriteString("interface D0 { tag: number; }\n")
	sb.WriteString("interface D1 extends D0 {}\n")
	for i := 2; i <= depth; i++ {
		fmt.Fprintf(&sb, "interface D%d extends D%d, D%d {}\n", i, i-1, i-2)
	}
	fmt.Fprintf(&sb, "function f(): D%d { return {} as D%d; }\n", depth, depth)
	return sb.String()
}

func TestPromiseFunctionAsyncRecursiveAndCyclicTypes(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PromiseFunctionAsyncRule, []rule_tester.ValidTestCase{
		// Self-recursive interface terminates without stack overflow.
		{Code: `
interface Self extends Self {}
function f(): Self { return {} as Self; }
const g = () => ({} as Self);
`},
		// Mutually recursive interfaces terminate without stack overflow.
		{Code: `
interface A extends B {}
interface B extends A {}
function f(): A { return {} as A; }
const g = () => ({} as B);
`},
		// 3-way cyclic interfaces terminate without stack overflow.
		{Code: `
interface A extends B {}
interface B extends C {}
interface C extends A {}
function f(): A { return {} as A; }
`},
		// Mutually recursive generic interfaces normalize via Target() before cycle checking.
		{Code: `
interface A<T> extends B<T> {}
interface B<T> extends A<B<T>> {}
function f(): A<number> { return {} as A<number>; }
`},
		// Cyclic type aliases terminate cleanly.
		{Code: `
type Loop = Loop | number;
function f(): Loop { return 1 as Loop; }
`},
		// Implicit return type (all bases required) on cyclic interface + Promise terminates cleanly.
		{Code: `
interface A extends B {}
interface B extends A, Promise<void> {}
function f() { return {} as A; }
`},
		// Deep acyclic non-Promise diamond completes in linear time via visitState memoization.
		{Code: buildDiamondInterfaceHierarchy(22)},
	}, []rule_tester.InvalidTestCase{
		// Cyclic interface that also extends Promise still reports with explicit return type.
		{
			Code: `
interface A extends B {}
interface B extends A, Promise<void> {}
function f(): B { return Promise.resolve() as B; }
`,
			Output: []string{`
interface A extends B {}
interface B extends A, Promise<void> {}
async function f(): B { return Promise.resolve() as B; }
`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}},
		},
		// Shared diamond extending Promise must NOT produce a false negative on the second branch.
		{
			Code: `
interface Base extends Promise<void> {}
interface Left extends Base {}
interface Right extends Base {}
interface Diamond extends Left, Right {}
function implicitDiamond() { return Promise.resolve() as Diamond; }
function explicitDiamond(): Diamond { return Promise.resolve() as Diamond; }
`,
			Output: []string{`
interface Base extends Promise<void> {}
interface Left extends Base {}
interface Right extends Base {}
interface Diamond extends Left, Right {}
async function implicitDiamond() { return Promise.resolve() as Diamond; }
async function explicitDiamond(): Diamond { return Promise.resolve() as Diamond; }
`},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAsync", Line: 6},
				{MessageId: "missingAsync", Line: 7},
			},
		},
		// Union sharing a Promise subtype across branches must still report.
		{
			Code: `
interface MyPromise extends Promise<void> {}
interface OtherPromise extends MyPromise {}
function f(): MyPromise | OtherPromise {
  return Promise.resolve() as MyPromise;
}
`,
			Output: []string{`
interface MyPromise extends Promise<void> {}
interface OtherPromise extends MyPromise {}
async function f(): MyPromise | OtherPromise {
  return Promise.resolve() as MyPromise;
}
`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync"}},
		},
	})
}

func TestPromiseFunctionAsyncExplicitPrimitiveReturnFastPath(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PromiseFunctionAsyncRule, []rule_tester.ValidTestCase{
		// Syntactic primitive/void/never/undefined/null/literal/predicate/union annotations skip cleanly.
		{Code: `
function f1(): void {}
function f2(): number { return 1; }
function f3(): string { return ''; }
function f4(): boolean { return true; }
function f5(): bigint { return 1n; }
function f6(): symbol { return Symbol(); }
function f7(): never { throw new Error(); }
function f8(): undefined { return undefined; }
function f9(): null { return null; }
function f10(): string | undefined { return undefined; }
function f11(x: unknown): x is string { return typeof x === 'string'; }
function f12(x: unknown): asserts x is string {}
const a1 = (): void => {};
const a2 = (): (number | null) => null;
const e1 = function (): 'ok' { return 'ok'; };
class C {
  m1(): void {}
  #priv(): number { return 1; }
}
const o = { m(): boolean { return false; } };
`},
		// Even with allowAny: false and primitive names in allowedPromiseNames, primitive keyword annotations never match.
		{
			Code: `
function f1(): void {}
const a1 = (): number => 1;
const e1 = function (): string | undefined { return undefined; };
class C { m(): never { throw new Error(); } }
`,
			Options: map[string]any{
				"allowAny":            false,
				"allowedPromiseNames": []any{"string", "number", "void", "never", "undefined"},
			},
		},
		// Classes with nameless members (constructor, static block, index signature,
		// empty semicolon element) alongside primitive-annotated methods must not panic.
		{Code: `
class WithNamelessMembers {
  constructor() {}
  static {}
  [k: string]: unknown;
  ;
  m(): void {}
  m2(): number { return 1; }
}
const ExprClass = class {
  constructor() {}
  m(): void {}
};
void [WithNamelessMembers, ExprClass];
`},
		// Nested Inner classes inside many Outer methods stay linear and report nothing.
		{Code: buildNestedInnerClassesCase(64)},
		// Overloaded function where only one overload returns Promise remains valid (early loop exit when allowAny: true).
		{Code: `
function f(a: number): number;
function f(a: string): Promise<string>;
function f(a: number | string): number | Promise<string> {
  return typeof a === 'number' ? a : Promise.resolve(a);
}
`},
	}, []rule_tester.InvalidTestCase{
		// Overloaded function declaration whose implementation has `: void` must NOT skip overloads.
		{
			Code: `
function overloaded(): Promise<number>;
function overloaded(): void {
  return Promise.resolve(1) as any;
}
`,
			Output: []string{`
function overloaded(): Promise<number>;
async function overloaded(): void {
  return Promise.resolve(1) as any;
}
`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Line: 3}},
		},
		// Overloaded class method whose implementation has `: number` must NOT skip overloads.
		{
			Code: `
class C {
  m(): Promise<number>;
  m(): number {
    return Promise.resolve(1) as any;
  }
}
`,
			Output: []string{`
class C {
  m(): Promise<number>;
  async m(): number {
    return Promise.resolve(1) as any;
  }
}
`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Line: 4}},
		},
		// Overloaded function with allowAny: false where a later overload returns `any` must still report.
		{
			Code: `
function f(): number;
function f(x: boolean): any;
function f(x?: boolean): void {}
`,
			Options: map[string]any{"allowAny": false},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Line: 4}},
		},
		// Class merged with interface declaring an `any`-returning overload must NOT skip under allowAny: false.
		{
			Code: `
interface Merged {
  m(): any;
}
class Merged {
  m(): number {
    return 1;
  }
}
`,
			Options: map[string]any{"allowAny": false},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Line: 6}},
		},
		// Class with a computed-name overload after nameless members whose implementation has `: number` must NOT skip or panic.
		{
			Code: `
const k = 'm';
class ComputedOverload {
  constructor() {}
  static {}
  [k: string]: unknown;
  ;
  [k](): Promise<number>;
  [k](): number {
    return Promise.resolve(1) as any;
  }
}
`,
			Output: []string{`
const k = 'm';
class ComputedOverload {
  constructor() {}
  static {}
  [k: string]: unknown;
  ;
  [k](): Promise<number>;
  async [k](): number {
    return Promise.resolve(1) as any;
  }
}
`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "missingAsync", Line: 9}},
		},
		// Explicit union containing `any` or `unknown` with allowAny: false must NOT skip.
		{
			Code: `
const f = (): number | any => 1;
const g = (): string | unknown => 'a';
`,
			Options: map[string]any{"allowAny": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAsync", Line: 2},
				{MessageId: "missingAsync", Line: 3},
			},
		},
		// Outer class with a computed overload interleaved with nested Inner classes
		// preserves exact diagnostics for both Outer and Inner methods.
		{
			Code: `
const k = 'm';
class Outer {
  m1(): void {
    class Inner1 {
      x(): number { return 0; }
      p() { return Promise.resolve(1); }
    }
    void Inner1;
  }
  [k](): Promise<number>;
  [k](): number {
    return Promise.resolve(1) as any;
  }
  m2(): void {
    class Inner2 {
      x(): number { return 0; }
    }
    void Inner2;
  }
}
`,
			Output: []string{`
const k = 'm';
class Outer {
  m1(): void {
    class Inner1 {
      x(): number { return 0; }
      async p() { return Promise.resolve(1); }
    }
    void Inner1;
  }
  [k](): Promise<number>;
  async [k](): number {
    return Promise.resolve(1) as any;
  }
  m2(): void {
    class Inner2 {
      x(): number { return 0; }
    }
    void Inner2;
  }
}
`},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAsync", Line: 7},
				{MessageId: "missingAsync", Line: 12},
			},
		},
	})
}

func buildNestedInnerClassesCase(methods int) string {
	var sb strings.Builder
	sb.WriteString("class Outer {\n")
	for i := range methods {
		fmt.Fprintf(&sb, "  m%d(): void { class Inner { x(): number { return %d; } } void Inner; }\n", i, i)
	}
	sb.WriteString("}\nvoid Outer;\n")
	return sb.String()
}

func TestClassComputedMemberCacheSpillsWithoutRescanningOuter(t *testing.T) {
	t.Parallel()

	// Single-class file stays on the 0-alloc 1-entry fast path.
	singleCode := "class Single { a(): void {} b(): number { return 1; } c(): string { return ''; } }"
	singleSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/single.ts",
		PathKey:  "/single.ts",
	}, singleCode, core.ScriptKindTS)
	singleClass := singleSF.Statements.Nodes[0]

	var singleCache classComputedMemberCache
	singleScans := 0
	for range 10 {
		if singleCache.lookupOrScan(singleClass, func(n *ast.Node) bool {
			singleScans++
			return scanClassHasComputedMember(n)
		}) {
			t.Fatal("expected Single to have no computed members")
		}
	}
	if singleScans != 1 {
		t.Fatalf("single-class scan count = %d, want 1", singleScans)
	}
	if singleCache.many != nil {
		t.Fatal("expected single-class cache to stay on 1-entry fast path without allocating map")
	}

	// Interleaving Outer methods with 256 nested Inner classes spills lazily into
	// the map and scans Outer (and each Inner) at most once — O(n) total visits.
	const numMethods = 256
	nestedSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/nested.ts",
		PathKey:  "/nested.ts",
	}, buildNestedInnerClassesCase(numMethods), core.ScriptKindTS)

	var cache classComputedMemberCache
	scansByClass := make(map[*ast.Node]int)
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindMethodDeclaration && node.Parent != nil {
			classNode := node.Parent
			cache.lookupOrScan(classNode, func(n *ast.Node) bool {
				scansByClass[n]++
				return scanClassHasComputedMember(n)
			})
		}
		return node.ForEachChild(visit)
	}
	nestedSF.AsNode().ForEachChild(visit)

	if len(scansByClass) != numMethods+1 {
		t.Fatalf("scanned %d distinct classes, want %d (1 Outer + %d Inner)", len(scansByClass), numMethods+1, numMethods)
	}
	for classNode, count := range scansByClass {
		if count != 1 {
			t.Fatalf("class %v was scanned %d times, want 1", classNode.Kind, count)
		}
	}
}
