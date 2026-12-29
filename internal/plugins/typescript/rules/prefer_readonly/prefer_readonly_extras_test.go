package prefer_readonly

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferReadonlyCyclePanicRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferReadonlyRule, []rule_tester.ValidTestCase{
		// Cyclic class self-inheritance must not stack-overflow typeIsOrHasBaseType.
		{Code: `
class Self extends Self {
  private x = 1;
  m(other: Self) {
    other.x = 2;
  }
}
`},
		// Method before constructor modifying a constructor parameter property.
		{Code: `
class C {
  m() {
    this.x = 2;
  }
  constructor(private x: number) {}
}
`},
		// Class with zero private members must not fail or report.
		{Code: `
class PublicOnly {
  public x = 1;
  protected y = 2;
  private readonly z = 3;
  m(obj: { x: number }) {
    this.x = 2;
    obj.x = 3;
  }
}
`},
		// Destructuring assignment to a private member still marks it modified.
		{Code: `
class Destructured {
  private a = 1;
  private b = 2;
  m(src: { a: number }, arr: [number]) {
    ({ a: this.a } = src);
    [this.b] = arr;
  }
}
`},
		// Same-named instance and static private members both modified.
		{Code: `
class BothModified {
  private x = 1;
  private static x = 2;
  m() {
    this.x = 10;
    BothModified.x = 20;
  }
}
`},
		// Narrowed `this` written inside a callback/closure within the constructor
		// is NOT a direct constructor initialization and must remain mutable.
		{Code: `
class Box<T extends Box<T> & typeof Box> {
  private value: number = 0;

  constructor(isT: (value: unknown) => value is T, run: (fn: () => void) => void) {
    run(() => {
      if (isT(this)) this.value = 1;
    });
  }
}
`},
		// Direct `this & typeof Box` narrowing in constructor yields
		// relationClassAndInstance, so instance writes remain marked modified
		// (0 diagnostics, 0 edits) just like upstream @typescript-eslint/prefer-readonly.
		{Code: `
class Box {
  #count = 0;
  private label?: string = 'new';
  private value: number = 0;

  constructor(isClass: (x: unknown) => x is typeof Box) {
    if (isClass(this)) {
      this.#count = 1;
      delete this.label;
      (this).value = 1;
    }
  }
}
`},
		// Direct unparenthesized `this.value = 1` under `this & typeof Direct`
		// narrowing in constructor also yields relationClassAndInstance (0 diagnostics).
		{Code: `
class Direct {
  private value: number = 0;

  constructor(isClass: (x: unknown) => x is typeof Direct) {
    if (isClass(this)) {
      this.value = 1;
    }
  }
}
`},
		// Non-`this` receiver typed as `typeof Class & this` written inside the
		// constructor must not trigger the constructor initialization exception.
		{Code: `
class BothInCtor {
  private prop1: number = 1;
  private static prop2: number = 1;

  constructor() {
    const that = {} as typeof BothInCtor & this;
    that.prop1 = 2;
    that.prop2 = 2;
  }
}
`},
	}, []rule_tester.InvalidTestCase{
		// Same-named instance and static private members where only instance is modified.
		{
			Code: `
class OnlyInstanceModified {
  private x = 1;
  private static x = 2;
  m() {
    this.x = 10;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4},
			},
			Output: []string{`
class OnlyInstanceModified {
  private x = 1;
  private static readonly x = 2;
  m() {
    this.x = 10;
  }
}
`},
		},
		// Same-named instance and static private members where only static is modified.
		{
			Code: `
class OnlyStaticModified {
  private x = 1;
  private static x = 2;
  m() {
    OnlyStaticModified.x = 20;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3},
			},
			Output: []string{`
class OnlyStaticModified {
  private readonly x = 1;
  private static x = 2;
  m() {
    OnlyStaticModified.x = 20;
  }
}
`},
		},
		// Unmodified constructor parameter property alongside a method before constructor.
		{
			Code: `
class ParamPropUnmodified {
  m(other: { x: number }) {
    other.x = 2;
  }
  constructor(private x: number) {}
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6},
			},
			Output: []string{`
class ParamPropUnmodified {
  m(other: { x: number }) {
    other.x = 2;
  }
  constructor(private readonly x: number) {}
}
`},
		},
		// Cyclic class inheritance on an unrelated receiver type must terminate cleanly.
		{
			Code: `
class A extends A {
  x = 1;
}
class C {
  private x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6},
			},
			Output: []string{`
class A extends A {
  x = 1;
}
class C {
  private readonly x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`},
		},
		// Mutually cyclic interface inheritance on a receiver type must not stack-overflow.
		{
			Code: `
interface A extends B {
  x: number;
}
interface B extends A {
  y: number;
}
class C {
  private x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 9},
			},
			Output: []string{`
interface A extends B {
  x: number;
}
interface B extends A {
  y: number;
}
class C {
  private readonly x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`},
		},
		// Cyclic generic type-parameter constraints must not stack-overflow getTypeToClassRelation.
		{
			Code: `
class C {
  private x = 1;
  m<T extends U, U extends T>(a: T) {
    (a as any).x = 2;
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3},
			},
			Output: []string{`
class C {
  private readonly x = 1;
  m<T extends U, U extends T>(a: T) {
    (a as any).x = 2;
    a.x = 2;
  }
}
`},
		},
		// Cyclic self-constrained type parameter must not stack-overflow getTypeToClassRelation.
		{
			Code: `
class C {
  private x = 1;
  m<T extends T>(a: T) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3},
			},
			Output: []string{`
class C {
  private readonly x = 1;
  m<T extends T>(a: T) {
    a.x = 2;
  }
}
`},
		},
		// Cyclic generic base class expansion must terminate cleanly.
		{
			Code: `
interface Loop<T> extends Loop<Loop<T>> {
  x: number;
}
class C {
  private x = 1;
  m(a: Loop<number>) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6},
			},
			Output: []string{`
interface Loop<T> extends Loop<Loop<T>> {
  x: number;
}
class C {
  private readonly x = 1;
  m(a: Loop<number>) {
    a.x = 2;
  }
}
`},
		},
		// Type guard narrowing `this` to `this & T` (where `T extends Box<T> & typeof Box`)
		// directly inside the constructor preserves constructor initialization for instance fields.
		{
			Code: `
class Box<T extends Box<T> & typeof Box> {
  private value: number = 0;

  constructor(isT: (value: unknown) => value is T) {
    if (isT(this)) this.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box<T extends Box<T> & typeof Box> {
  private readonly value: number = 0;

  constructor(isT: (value: unknown) => value is T) {
    if (isT(this)) this.value = 1;
  }
}
`},
		},
		// Generic intersection `this & T` resolves to instance-only relation
		// (matching upstream, which does not unwrap non-`this` type parameters),
		// so both the constructor-initialized instance field and the static field
		// are reported as unmodified.
		{
			Code: `
class Box<T extends Box<T> & typeof Box> {
  private value: number = 0;
  private static shared: number = 0;

  constructor(isT: (value: unknown) => value is T) {
    if (isT(this)) {
      this.value = 1;
      this.shared = 1;
    }
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box<T extends Box<T> & typeof Box> {
  private readonly value: number = 0;
  private static readonly shared: number = 0;

  constructor(isT: (value: unknown) => value is T) {
    if (isT(this)) {
      this.value = 1;
      this.shared = 1;
    }
  }
}
`},
		},
		// Narrowed `this` constructor write without an explicit type annotation
		// still records a constructor modification so autofix preserves `: number`.
		{
			Code: `
class BoxInferred<T extends BoxInferred<T> & typeof BoxInferred> {
  private value = 0;

  constructor(isT: (value: unknown) => value is T) {
    if (isT(this)) this.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class BoxInferred<T extends BoxInferred<T> & typeof BoxInferred> {
  private readonly value: number = 0;

  constructor(isT: (value: unknown) => value is T) {
    if (isT(this)) this.value = 1;
  }
}
`},
		},
		// Mutually cyclic generic constraints intersecting `typeof` must
		// terminate cleanly without stack overflow.
		{
			Code: `
class CyclicBox<T extends U & typeof CyclicBox, U extends T> {
  private static shared: number = 0;

  m(x: T) {
    x.shared = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class CyclicBox<T extends U & typeof CyclicBox, U extends T> {
  private static readonly shared: number = 0;

  m(x: T) {
    x.shared = 1;
  }
}
`},
		},
	})
}
