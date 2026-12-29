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

func TestPreferReadonlyConstrainedTypeParameters(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferReadonlyRule, []rule_tester.ValidTestCase{
		// Type parameter sharing the class name constrained to `this`.
		{Code: `
class Box {
  private value = 0;

  set<Box extends this>(other: Box) {
    other.value = 1;
  }
}
`},
		// Type parameter constrained to `this` with a distinct name.
		{Code: `
class Box {
  private value = 0;

  set<T extends this>(other: T) {
    other.value = 1;
  }
}
`},
		// Type parameter constrained to the enclosing class.
		{Code: `
class Box {
  private value = 0;

  set<T extends Box>(other: T) {
    other.value = 1;
  }
}
`},
		// Write through a constrained type parameter inside a constructor is NOT a
		// `this` initialization and would fail with TS2540 if marked `readonly`.
		{Code: `
class Box<T extends Box<T>> {
  private value = 0;

  constructor(other: T) {
    other.value = 1;
  }
}
`},
		// Static write through a type parameter constrained to `typeof Box`.
		{Code: `
class Box {
  private static staticValue = 0;

  set<T extends typeof Box>(other: T) {
    other.staticValue = 1;
  }
}
`},
		// Static write through a type parameter constrained to `typeof Box` inside a constructor.
		{Code: `
class Box<T extends typeof Box> {
  private static staticValue = 0;

  constructor(other: T) {
    other.staticValue = 1;
  }
}
`},
		// ES private fields (instance and static) written through constrained type parameters.
		{Code: `
class Box {
  #value = 0;
  static #staticValue = 0;

  set<T extends this>(other: T) {
    other.#value = 1;
  }

  setStatic<T extends typeof Box>(other: T) {
    other.#staticValue = 1;
  }
}
`},
		// Constructor parameter property written through constrained type parameters.
		{Code: `
class Box {
  constructor(private value: number) {}

  set<T extends this>(other: T) {
    other.value = 1;
  }
}
`},
		// Generic class instantiation preserves underlying property declaration identity.
		{Code: `
class Box<U> {
  private value: U;

  constructor(value: U) {
    this.value = value;
  }

  set<T extends Box<U>>(other: T, next: U) {
    other.value = next;
  }
}
`},
		// Type parameter constrained to a subclass inheriting the private field.
		{Code: `
class Base {
  private value = 0;

  set<T extends Derived>(other: T) {
    other.value = 1;
  }
}
class Derived extends Base {}
`},
		// Union of constrained type parameters resolving to the same private field.
		{Code: `
class Box {
  private value = 0;

  set<T extends this, U extends Box>(other: T | U) {
    other.value = 1;
  }
}
`},
		// Compound assignment, increment, delete, and destructuring through constrained type parameters.
		{Code: `
class Box {
  private a = 0;
  private b = 0;
  private c?: number = 0;
  private d = 0;

  set<T extends Box>(other: T, src: { d: number }) {
    other.a += 1;
    other.b++;
    delete other.c;
    ({ d: other.d } = src);
  }
}
`},
		// Type parameter constrained to `this & typeof Box` modifying both instance and static fields.
		{Code: `
class Box {
  private value = 0;
  private static staticValue = 0;

  set<T extends this & typeof Box>(other: T) {
    other.value = 1;
    other.staticValue = 1;
  }
}
`},
		// Intersection of type parameter sharing class name with `typeof Box` writing instance field.
		{Code: `
class Box {
  private value = 0;

  set<Box extends this>(other: Box & typeof Box) {
    other.value = 1;
  }
}
`},
		// Intersection of constrained type parameter with `typeof Box` writing instance field.
		{Code: `
class Box {
  private value = 0;

  set<T extends Box>(other: T & typeof Box) {
    other.value = 1;
  }
}
`},
		// Intersection of constrained type parameter with `Box` writing static field.
		{Code: `
class Box {
  private static value = 0;

  set<T extends typeof Box>(other: T & Box) {
    other.value = 1;
  }
}
`},
		// Constructor write to a static field through `T & Box<T>` where `T extends typeof Box`.
		{Code: `
class Box<T extends typeof Box> {
  private static shared = 0;

  constructor(other: T & Box<T>) {
    other.shared = 1;
  }
}
`},
		// Constructor write to an instance field through `T & typeof Box` where `T extends Box<T>`.
		{Code: `
class Box<T extends Box<T>> {
  private value = 0;

  constructor(other: T & typeof Box) {
    other.value = 1;
  }
}
`},
		// Constructor write to an instance field through `other?: T & Box<T>` where
		// `T extends typeof Box` is NOT a `this` initialization and would fail with TS2540.
		{Code: `
class Box<T extends typeof Box> {
  private value: number = 0;

  constructor(other?: T & Box<T>) {
    if (other) other.value = 1;
  }
}

const mixed = Object.assign(Box, new Box<typeof Box>());
new Box<typeof Box>(mixed);
`},
		// Constructor write to an instance field through `other?: T & Box<T>` where
		// `T extends Box<T>` is also NOT a `this` initialization and would fail with TS2540.
		{Code: `
class Box<T extends Box<T>> {
  private value: number = 0;

  constructor(other?: T & Box<T>) {
    if (other) other.value = 1;
  }
}
`},
		// Deleting a private property in a constructor cannot be marked `readonly` (TS2704).
		{Code: `
class Box<T extends typeof Box> {
  private label?: string = 'new';

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      delete this.label;
    }
  }
}
`},
		// Method write to a static field on `this` narrowed to `this & T` (`T extends Box<T> & typeof Box`).
		{Code: `
class Box<T extends Box<T> & typeof Box> {
  private value: number = 0;
  private static shared: number = 0;

  m(isT: (value: unknown) => value is T) {
    if (isT(this)) {
      this.value = 1;
      this.shared = 1;
    }
  }
}
`},
	}, []rule_tester.InvalidTestCase{
		// Control case: direct `this.value = 1` inside a constructor still permits `readonly`
		// even alongside a generic parameter `T extends typeof Box`.
		{
			Code: `
class Box<T extends typeof Box> {
  private value: number = 0;

  constructor(other?: T & Box<T>) {
    this.value = 1;
    void other;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box<T extends typeof Box> {
  private readonly value: number = 0;

  constructor(other?: T & Box<T>) {
    this.value = 1;
    void other;
  }
}
`},
		},
		// Control case: `this.a = 1` and `this.#b = 1` in a plain constructor
		// still permit `readonly`.
		{
			Code: `
class Box {
  private a: number = 0;
  #b: number = 0;

  constructor() {
    this.a = 1;
    this.#b = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly a: number = 0;
  readonly #b: number = 0;

  constructor() {
    this.a = 1;
    this.#b = 1;
  }
}
`},
		},
		// Preserve widened types when adding `readonly` to `#private` fields and
		// `bigint` literal initializers reassigned in a constructor (including on
		// `this` narrowed to `this & T`), avoiding TS2322 on the constructor writes.
		{
			Code: `
class Box<T extends typeof Box> {
  #count = 0;
  private total = 0n;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#count = 1;
      this.total = 1n;
    }
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box<T extends typeof Box> {
  readonly #count: number = 0;
  private readonly total: bigint = 0n;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#count = 1;
      this.total = 1n;
    }
  }
}
`},
		},
		// Preserve widened literal types on `#private` fields (string, boolean, bigint)
		// modified in a plain constructor, while leaving unmodified `bigint` fields unannotated.
		{
			Code: `
class LiteralFields {
  #str = 'a';
  #bool = true;
  #big = 0n;
  private unchangedBig = 0n;

  constructor() {
    this.#str = 'b';
    this.#bool = false;
    this.#big = 1n;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
				{MessageId: "preferReadonly", Line: 4, Column: 3},
				{MessageId: "preferReadonly", Line: 5, Column: 3},
				{MessageId: "preferReadonly", Line: 6, Column: 3},
			},
			Output: []string{`
class LiteralFields {
  readonly #str: string = 'a';
  readonly #bool: boolean = true;
  readonly #big: bigint = 0n;
  private readonly unchangedBig = 0n;

  constructor() {
    this.#str = 'b';
    this.#bool = false;
    this.#big = 1n;
  }
}
`},
		},
		// Intersection `Box & typeof Box` writing instance `value` must NOT mark
		// an unwritten static field as modified.
		{
			Code: `
class Box {
  private value = 0;
  private static other = 0;

  set<Box extends this>(other: Box & typeof Box) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box {
  private value = 0;
  private static readonly other = 0;

  set<Box extends this>(other: Box & typeof Box) {
    other.value = 1;
  }
}
`},
		},
		// Intersection `T & Box` (`T extends typeof Box`) writing static `value`
		// must NOT mark an unwritten instance field as modified.
		{
			Code: `
class Box {
  private other = 0;
  private static value = 0;

  set<T extends typeof Box>(other: T & Box) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly other = 0;
  private static value = 0;

  set<T extends typeof Box>(other: T & Box) {
    other.value = 1;
  }
}
`},
		},
		// Same-named instance and static `value`: intersection `Box & { tag: string }`
		// (`Box extends this`) only writes instance `value`, so static `value` is still flagged.
		{
			Code: `
class Box {
  private value = 0;
  private static value = 0;

  set<Box extends this>(other: Box & { tag: string }) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box {
  private value = 0;
  private static readonly value = 0;

  set<Box extends this>(other: Box & { tag: string }) {
    other.value = 1;
  }
}
`},
		},
		// Same-named instance and static `value`: intersection `T & { tag: string }`
		// (`T extends typeof Box`) only writes static `value`, so instance `value` is still flagged.
		{
			Code: `
class Box {
  private value = 0;
  private static value = 0;

  set<T extends typeof Box>(other: T & { tag: string }) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly value = 0;
  private static value = 0;

  set<T extends typeof Box>(other: T & { tag: string }) {
    other.value = 1;
  }
}
`},
		},
		// Same-named instance and static `value`: `typeof Box & { tag: string }`
		// yields `relationClass` and triggers the instance symbol fallback, which
		// must see only the static declaration and keep instance `value` flagged.
		{
			Code: `
class Box {
  private value = 0;
  private static value = 0;

  set(other: typeof Box & { tag: string }) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly value = 0;
  private static value = 0;

  set(other: typeof Box & { tag: string }) {
    other.value = 1;
  }
}
`},
		},
		// Same-named instance and static `value`: `Box & { tag: string }`
		// yields `relationInstance` and triggers the static symbol fallback, which
		// must see only the instance declaration and keep static `value` flagged.
		{
			Code: `
class Box {
  private value = 0;
  private static value = 0;

  set(other: Box & { tag: string }) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box {
  private value = 0;
  private static readonly value = 0;

  set(other: Box & { tag: string }) {
    other.value = 1;
  }
}
`},
		},
		// Static write through `<T extends typeof Box>` must NOT falsely mark a
		// same-named instance private field as modified.
		{
			Code: `
class Box {
  private staticValue = 0;
  private static staticValue = 0;

  set<T extends typeof Box>(other: T) {
    other.staticValue = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly staticValue = 0;
  private static staticValue = 0;

  set<T extends typeof Box>(other: T) {
    other.staticValue = 1;
  }
}
`},
		},
		// Instance write through `<T extends Box>` must NOT falsely mark a
		// same-named static private field as modified.
		{
			Code: `
class Box {
  private value = 0;
  private static value = 0;

  set<T extends Box>(other: T) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
			},
			Output: []string{`
class Box {
  private value = 0;
  private static readonly value = 0;

  set<T extends Box>(other: T) {
    other.value = 1;
  }
}
`},
		},
		// Unrelated object literal type parameter with matching field name must still flag `readonly`.
		{
			Code: `
class Box {
  private value = 0;

  set<T extends { value: number }>(other: T) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly value = 0;

  set<T extends { value: number }>(other: T) {
    other.value = 1;
  }
}
`},
		},
		// Unrelated class type parameter with matching field name must still flag `readonly`.
		{
			Code: `
class Other {
  value = 0;
}
class Box {
  private value = 0;

  set<T extends Other>(other: T) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6, Column: 3},
			},
			Output: []string{`
class Other {
  value = 0;
}
class Box {
  private readonly value = 0;

  set<T extends Other>(other: T) {
    other.value = 1;
  }
}
`},
		},
		// Outer/inner shadowed classes: writing to the outer class's field inside
		// the inner class resolves to Outer.value, so Inner.value is still flagged.
		{
			Code: `
class Outer {
  private value = 0;

  makeInner() {
    this.value = 1;
    const outerSelf = this;
    return class Inner {
      private value = 0;

      mutate() {
        outerSelf.value = 2;
      }
    };
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 9, Column: 7},
			},
			Output: []string{`
class Outer {
  private value = 0;

  makeInner() {
    this.value = 1;
    const outerSelf = this;
    return class Inner {
      private readonly value = 0;

      mutate() {
        outerSelf.value = 2;
      }
    };
  }
}
`},
		},
		// Read-only access through a constrained type parameter does not modify the field.
		{
			Code: `
class Box {
  private value = 0;

  get<T extends Box>(other: T) {
    return other.value;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 3},
			},
			Output: []string{`
class Box {
  private readonly value = 0;

  get<T extends Box>(other: T) {
    return other.value;
  }
}
`},
		},
		// Unmodified constructor parameter property when an unrelated generic object writes `.value`.
		{
			Code: `
class Box {
  constructor(private value: number) {}

  set<T extends { value: number }>(other: T) {
    other.value = 1;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3, Column: 15},
			},
			Output: []string{`
class Box {
  constructor(private readonly value: number) {}

  set<T extends { value: number }>(other: T) {
    other.value = 1;
  }
}
`},
		},
		// Preserve widened numeric enum union type on both `#private` and `private`
		// fields reassigned in a constructor under a narrowed `this` type guard.
		{
			Code: `
enum Status { Pending, Ready }
class Box<T extends typeof Box> {
  #state = Status.Pending;
  private status = Status.Pending;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#state = Status.Ready;
      this.status = Status.Ready;
    }
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
				{MessageId: "preferReadonly", Line: 5, Column: 3},
			},
			Output: []string{`
enum Status { Pending, Ready }
class Box<T extends typeof Box> {
  readonly #state: Status = Status.Pending;
  private readonly status: Status = Status.Pending;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#state = Status.Ready;
      this.status = Status.Ready;
    }
  }
}
`},
		},
		// Preserve widened string enum union type on both `#private` and `private` fields.
		{
			Code: `
enum Mode { Fast = "fast", Slow = "slow" }
class Box<T extends typeof Box> {
  #mode = Mode.Fast;
  private mode = Mode.Fast;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#mode = Mode.Slow;
      this.mode = Mode.Slow;
    }
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
				{MessageId: "preferReadonly", Line: 5, Column: 3},
			},
			Output: []string{`
enum Mode { Fast = "fast", Slow = "slow" }
class Box<T extends typeof Box> {
  readonly #mode: Mode = Mode.Fast;
  private readonly mode: Mode = Mode.Fast;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#mode = Mode.Slow;
      this.mode = Mode.Slow;
    }
  }
}
`},
		},
		// Preserve widened computed numeric enum union type on both `#private` and `private` fields.
		{
			Code: `
declare function nextCode(): number;
enum Code { First = nextCode(), Second = nextCode() }
class Box {
  #code = Code.First;
  private code = Code.First;

  constructor() {
    this.#code = Code.Second;
    this.code = Code.Second;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 5, Column: 3},
				{MessageId: "preferReadonly", Line: 6, Column: 3},
			},
			Output: []string{`
declare function nextCode(): number;
enum Code { First = nextCode(), Second = nextCode() }
class Box {
  readonly #code: Code = Code.First;
  private readonly code: Code = Code.First;

  constructor() {
    this.#code = Code.Second;
    this.code = Code.Second;
  }
}
`},
		},
		// Single-member enum does not widen, so no redundant annotation is emitted.
		{
			Code: `
enum Single { Only }
class Box {
  #state = Single.Only;
  private status = Single.Only;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4, Column: 3},
				{MessageId: "preferReadonly", Line: 5, Column: 3},
			},
			Output: []string{`
enum Single { Only }
class Box {
  readonly #state = Single.Only;
  private readonly status = Single.Only;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
  }
}
`},
		},
		// Namespace-qualified enum emits a qualified type annotation valid in scope.
		{
			Code: `
namespace NS {
  export enum Status { Pending, Ready }
}
class Box<T extends typeof Box> {
  #state = NS.Status.Pending;
  private status = NS.Status.Pending;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#state = NS.Status.Ready;
      this.status = NS.Status.Ready;
    }
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6, Column: 3},
				{MessageId: "preferReadonly", Line: 7, Column: 3},
			},
			Output: []string{`
namespace NS {
  export enum Status { Pending, Ready }
}
class Box<T extends typeof Box> {
  readonly #state: NS.Status = NS.Status.Pending;
  private readonly status: NS.Status = NS.Status.Pending;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#state = NS.Status.Ready;
      this.status = NS.Status.Ready;
    }
  }
}
`},
		},
		// Value-only shadowing (`const Status = 10`) does not shadow `enum Status` in type position.
		{
			Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  const Status = 10;
  void Status;
  class Box<T extends typeof Box> {
    #state = pending;
    private status = pending;

    constructor(isT: (x: unknown) => x is T) {
      if (isT(this)) {
        this.#state = ready;
        this.status = ready;
      }
    }
  }
  return Box;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 9, Column: 5},
				{MessageId: "preferReadonly", Line: 10, Column: 5},
			},
			Output: []string{`
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  const Status = 10;
  void Status;
  class Box<T extends typeof Box> {
    readonly #state: Status = pending;
    private readonly status: Status = pending;

    constructor(isT: (x: unknown) => x is T) {
      if (isT(this)) {
        this.#state = ready;
        this.status = ready;
      }
    }
  }
  return Box;
}
`},
		},
		// Shadowed enum name (`type Status = string` in a module) skips autofix rather than
		// emitting an invalid `: Status` or narrowing to `Status.Pending`.
		{
			Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  type Status = string;
  class Box<T extends typeof Box> {
    #state = pending;
    private status = pending;

    constructor(isT: (x: unknown) => x is T) {
      if (isT(this)) {
        this.#state = ready;
        this.status = ready;
      }
    }
  }
  return [Box, "" as Status];
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 8, Column: 5},
				{MessageId: "preferReadonly", Line: 9, Column: 5},
			},
		},
		// Enum shadowed by a class type parameter skips autofix.
		{
			Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
class Box<Status> {
  #state = pending;
  private status = pending;
  value?: Status;

  constructor() {
    this.#state = ready;
    this.status = ready;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6, Column: 3},
				{MessageId: "preferReadonly", Line: 7, Column: 3},
			},
		},
		// Enum shadowed by a different inner enum skips autofix.
		{
			Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  enum Status { OtherA, OtherB }
  class Box {
    #state = pending;
    private status = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return [Box, Status.OtherA];
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 8, Column: 5},
				{MessageId: "preferReadonly", Line: 9, Column: 5},
			},
		},
		// Enum shadowed by a named class expression skips autofix.
		{
			Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
export const Box = class Status {
  #state = pending;
  private status = pending;

  constructor() {
    this.#state = ready;
    this.status = ready;
  }
};
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6, Column: 3},
				{MessageId: "preferReadonly", Line: 7, Column: 3},
			},
		},
		// Out-of-scope IIFE enum skips autofix when constructor assigns another member.
		{
			Code: `
const Holder = (function () {
  enum Status { Pending, Ready }
  return Status;
})();
const pending = Holder.Pending;
const ready = Holder.Ready;
class Box<T extends typeof Box> {
  #state = pending;
  private status = pending;

  constructor(isT: (x: unknown) => x is T) {
    if (isT(this)) {
      this.#state = ready;
      this.status = ready;
    }
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 9, Column: 3},
				{MessageId: "preferReadonly", Line: 10, Column: 3},
			},
		},
	})
}

func TestPreferReadonlyOptionalFields(t *testing.T) {
	// strictNullChecks: false — optional fields do not include `| undefined` in
	// their widened type, and the annotation must be inserted after `?`.
	t.Run("strictNullChecks_false", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.strict-with-null-checks-off.json", t, &PreferReadonlyRule, nil, []rule_tester.InvalidTestCase{
			// Exact PR #2854 review repro: optional enum fields reassigned in constructor.
			{
				Code: `
enum Status { Pending, Ready }
class Box {
  #state? = Status.Pending;
  private status? = Status.Pending;

  constructor() {
    this.#state = Status.Pending;
    this.status = Status.Pending;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
				},
				Output: []string{`
enum Status { Pending, Ready }
class Box {
  readonly #state?: Status = Status.Pending;
  private readonly status?: Status = Status.Pending;

  constructor() {
    this.#state = Status.Pending;
    this.status = Status.Pending;
  }
}
`},
			},
			// Optional primitive/bigint fields under strictNullChecks: false.
			{
				Code: `
class Box {
  #count? = 0;
  private total? = 0n;

  constructor() {
    this.#count = 1;
    this.total = 1n;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 3, Column: 3},
					{MessageId: "preferReadonly", Line: 4, Column: 3},
				},
				Output: []string{`
class Box {
  readonly #count?: number = 0;
  private readonly total?: bigint = 0n;

  constructor() {
    this.#count = 1;
    this.total = 1n;
  }
}
`},
			},
			// Shadowed optional enum under strictNullChecks: false skips autofix.
			{
				Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  type Status = string;
  class Box {
    #state? = pending;
    private status? = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return [Box, "" as Status];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 8, Column: 5},
					{MessageId: "preferReadonly", Line: 9, Column: 5},
				},
			},
			// Single-member optional enum and non-widening literal optional field do not widen
			// under strictNullChecks: false, so no redundant annotation is emitted.
			{
				Code: `
enum Single { Only }
const zero = 0 as const;
class Box {
  #state? = Single.Only;
  private status? = Single.Only;
  #zero? = zero;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
    this.#zero = 0;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 5, Column: 3},
					{MessageId: "preferReadonly", Line: 6, Column: 3},
					{MessageId: "preferReadonly", Line: 7, Column: 3},
				},
				Output: []string{`
enum Single { Only }
const zero = 0 as const;
class Box {
  readonly #state? = Single.Only;
  private readonly status? = Single.Only;
  readonly #zero? = zero;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
    this.#zero = 0;
  }
}
`},
			},
			// Unimported external module enum under strictNullChecks: false skips autofix cleanly.
			{
				Code: `
declare const ns: typeof import('./mixed-enums-decl');
class Box {
  #state? = ns.Enum.A;
  private status? = ns.Enum.A;

  constructor() {
    this.#state = ns.Enum.B;
    this.status = ns.Enum.B;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
				},
			},
		})
	})

	// strict: true — optional fields widen to `<T> | undefined` and insert `: <T> | undefined` after `?`.
	t.Run("strict", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferReadonlyRule, nil, []rule_tester.InvalidTestCase{
			// Optional `#private` number, `private` bigint, and whitespace/comments around `?`.
			{
				Code: `
class Box {
  #count? = 0;
  private total? = 0n;
  #flag /* opt */ ? = true;
  private label? /* init */ = 'a';

  constructor() {
    this.#count = 1;
    this.total = 1n;
    this.#flag = false;
    this.label = 'b';
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 3, Column: 3},
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
					{MessageId: "preferReadonly", Line: 6, Column: 3},
				},
				Output: []string{`
class Box {
  readonly #count?: number | undefined = 0;
  private readonly total?: bigint | undefined = 0n;
  readonly #flag /* opt */ ?: boolean | undefined = true;
  private readonly label?: string | undefined /* init */ = 'a';

  constructor() {
    this.#count = 1;
    this.total = 1n;
    this.#flag = false;
    this.label = 'b';
  }
}
`},
			},
			// Optional enum fields under strict: true resolve the enum symbol via GetNonNullableType.
			{
				Code: `
enum Status { Pending, Ready }
class Box {
  #state? = Status.Pending;
  private status? = Status.Pending;

  constructor() {
    this.#state = Status.Ready;
    this.status = Status.Ready;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
				},
				Output: []string{`
enum Status { Pending, Ready }
class Box {
  readonly #state?: Status | undefined = Status.Pending;
  private readonly status?: Status | undefined = Status.Pending;

  constructor() {
    this.#state = Status.Ready;
    this.status = Status.Ready;
  }
}
`},
			},
			// Optional computed numeric enum, namespace-qualified enum, and imported enum under strict: true.
			{
				Code: `
import { Enum } from './mixed-enums-decl';
declare function nextCode(): number;
enum Code { First = nextCode(), Second = nextCode() }
namespace NS {
  export enum Status { Pending, Ready }
}
class Box {
  #code? = Code.First;
  private status? = NS.Status.Pending;
  #imported? = Enum.A;

  constructor() {
    this.#code = Code.Second;
    this.status = NS.Status.Ready;
    this.#imported = Enum.B;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 9, Column: 3},
					{MessageId: "preferReadonly", Line: 10, Column: 3},
					{MessageId: "preferReadonly", Line: 11, Column: 3},
				},
				Output: []string{`
import { Enum } from './mixed-enums-decl';
declare function nextCode(): number;
enum Code { First = nextCode(), Second = nextCode() }
namespace NS {
  export enum Status { Pending, Ready }
}
class Box {
  readonly #code?: Code | undefined = Code.First;
  private readonly status?: NS.Status | undefined = NS.Status.Pending;
  readonly #imported?: Enum | undefined = Enum.A;

  constructor() {
    this.#code = Code.Second;
    this.status = NS.Status.Ready;
    this.#imported = Enum.B;
  }
}
`},
			},
			// Value-only shadowing (`const Status = 10`) still emits optional enum annotation.
			{
				Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  const Status = 10;
  void Status;
  class Box {
    #state? = pending;
    private status? = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return Box;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 9, Column: 5},
					{MessageId: "preferReadonly", Line: 10, Column: 5},
				},
				Output: []string{`
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  const Status = 10;
  void Status;
  class Box {
    readonly #state?: Status | undefined = pending;
    private readonly status?: Status | undefined = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return Box;
}
`},
			},
			// Single-member optional enum and non-widening literal optional field do not widen,
			// so no redundant annotation is emitted under strict: true.
			{
				Code: `
enum Single { Only }
const zero = 0 as const;
class Box {
  #state? = Single.Only;
  private status? = Single.Only;
  #zero? = zero;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
    this.#zero = 0;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 5, Column: 3},
					{MessageId: "preferReadonly", Line: 6, Column: 3},
					{MessageId: "preferReadonly", Line: 7, Column: 3},
				},
				Output: []string{`
enum Single { Only }
const zero = 0 as const;
class Box {
  readonly #state? = Single.Only;
  private readonly status? = Single.Only;
  readonly #zero? = zero;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
    this.#zero = 0;
  }
}
`},
			},
			// Unimported external module enum (`import(...)` inside union) skips autofix cleanly.
			{
				Code: `
declare const ns: typeof import('./mixed-enums-decl');
class Box {
  #state? = ns.Enum.A;
  private status? = ns.Enum.A;

  constructor() {
    this.#state = ns.Enum.B;
    this.status = ns.Enum.B;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
				},
			},
			// Shadowed optional enum (module scope) under strict: true skips autofix cleanly.
			{
				Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  type Status = string;
  class Box {
    #state? = pending;
    private status? = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return [Box, "" as Status];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 8, Column: 5},
					{MessageId: "preferReadonly", Line: 9, Column: 5},
				},
			},
			// Shadowed optional enum (script/global scope -> globalThis.Status in union)
			// under strict: true skips autofix cleanly.
			{
				Code: `
enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  type Status = string;
  class Box {
    #state? = pending;
    private status? = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return [Box, "" as Status];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 8, Column: 5},
					{MessageId: "preferReadonly", Line: 9, Column: 5},
				},
			},
			// Out-of-scope IIFE optional enum under strict: true skips autofix cleanly.
			{
				Code: `
const Holder = (function () {
  enum Status { Pending, Ready }
  return Status;
})();
const pending = Holder.Pending;
const ready = Holder.Ready;
class Box {
  #state? = pending;
  private status? = pending;

  constructor() {
    this.#state = ready;
    this.status = ready;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 9, Column: 3},
					{MessageId: "preferReadonly", Line: 10, Column: 3},
				},
			},
		})
	})

	// strict: true + exactOptionalPropertyTypes: true.
	// Optional properties must NOT get an explicit `| undefined`, so `'prop' in this`
	// narrowing continues to guarantee the non-missing value type.
	t.Run("exactOptionalPropertyTypes", func(t *testing.T) {
		rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.exactOptionalPropertyTypes.json", t, &PreferReadonlyRule, nil, []rule_tester.InvalidTestCase{
			{
				Code: `
enum Status { Pending, Ready }
class Box {
  #count? = 0;
  private count? = 0;
  private total? = 0n;
  #state? = Status.Pending;
  private status? = Status.Pending;

  constructor() {
    this.#count = 1;
    this.count = 1;
    this.total = 1n;
    this.#state = Status.Ready;
    this.status = Status.Ready;
  }

  readCount(): number {
    return 'count' in this ? this.count : 0;
  }

  readTotal(): bigint {
    return 'total' in this ? this.total : 0n;
  }

  read(): Status {
    return 'status' in this ? this.status : Status.Pending;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
					{MessageId: "preferReadonly", Line: 6, Column: 3},
					{MessageId: "preferReadonly", Line: 7, Column: 3},
					{MessageId: "preferReadonly", Line: 8, Column: 3},
				},
				Output: []string{`
enum Status { Pending, Ready }
class Box {
  readonly #count?: number = 0;
  private readonly count?: number = 0;
  private readonly total?: bigint = 0n;
  readonly #state?: Status = Status.Pending;
  private readonly status?: Status = Status.Pending;

  constructor() {
    this.#count = 1;
    this.count = 1;
    this.total = 1n;
    this.#state = Status.Ready;
    this.status = Status.Ready;
  }

  readCount(): number {
    return 'count' in this ? this.count : 0;
  }

  readTotal(): bigint {
    return 'total' in this ? this.total : 0n;
  }

  read(): Status {
    return 'status' in this ? this.status : Status.Pending;
  }
}
`},
			},
			// Single-member optional enum and non-widening literal optional field do not widen
			// under exactOptionalPropertyTypes: true, so no redundant annotation is emitted.
			{
				Code: `
enum Single { Only }
const zero = 0 as const;
class Box {
  #state? = Single.Only;
  private status? = Single.Only;
  #zero? = zero;
  private zero? = zero;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
    this.#zero = 0;
    this.zero = 0;
  }

  readStatus(): Single {
    return 'status' in this ? this.status : Single.Only;
  }

  readZero(): 0 {
    return 'zero' in this ? this.zero : 0;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 5, Column: 3},
					{MessageId: "preferReadonly", Line: 6, Column: 3},
					{MessageId: "preferReadonly", Line: 7, Column: 3},
					{MessageId: "preferReadonly", Line: 8, Column: 3},
				},
				Output: []string{`
enum Single { Only }
const zero = 0 as const;
class Box {
  readonly #state? = Single.Only;
  private readonly status? = Single.Only;
  readonly #zero? = zero;
  private readonly zero? = zero;

  constructor() {
    this.#state = Single.Only;
    this.status = Single.Only;
    this.#zero = 0;
    this.zero = 0;
  }

  readStatus(): Single {
    return 'status' in this ? this.status : Single.Only;
  }

  readZero(): 0 {
    return 'zero' in this ? this.zero : 0;
  }
}
`},
			},
			// Shadowed optional enum under exactOptionalPropertyTypes: true skips autofix cleanly.
			{
				Code: `
export enum Status { Pending, Ready }
const pending = Status.Pending;
const ready = Status.Ready;
function wrapper() {
  type Status = string;
  class Box {
    #state? = pending;
    private status? = pending;

    constructor() {
      this.#state = ready;
      this.status = ready;
    }
  }
  return [Box, "" as Status];
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 8, Column: 5},
					{MessageId: "preferReadonly", Line: 9, Column: 5},
				},
			},
			// Unimported external module enum under exactOptionalPropertyTypes: true skips autofix cleanly.
			{
				Code: `
declare const ns: typeof import('./mixed-enums-decl');
class Box {
  #state? = ns.Enum.A;
  private status? = ns.Enum.A;

  constructor() {
    this.#state = ns.Enum.B;
    this.status = ns.Enum.B;
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferReadonly", Line: 4, Column: 3},
					{MessageId: "preferReadonly", Line: 5, Column: 3},
				},
			},
		})
	})
}
