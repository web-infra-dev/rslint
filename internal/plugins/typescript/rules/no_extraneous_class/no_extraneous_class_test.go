package no_extraneous_class

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoExtraneousClassRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoExtraneousClassRule,
		// Valid cases
		[]rule_tester.ValidTestCase{
			{Code: `class Foo {
  public prop = 1;
  constructor() {}
}`},
			{Code: `export class CClass extends BaseClass {
  public static helper(): void {}
  private static privateHelper(): boolean {
    return true;
  }
  constructor() {}
}`},
			{Code: `class Foo {
  constructor(public bar: string) {}
}`},
			{Code: `class Foo {}`, Options: map[string]interface{}{"allowEmpty": true}},
			{Code: `class Foo {
  constructor() {}
}`, Options: map[string]interface{}{"allowConstructorOnly": true}},
			{Code: `export class Bar {
  public static helper(): void {}
  private static privateHelper(): boolean {
    return true;
  }
}`, Options: map[string]interface{}{"allowStaticOnly": true}},
			{Code: `export default class {
  hello() {
    return 'I am foo!';
  }
}`},
			{Code: `abstract class Foo {
  abstract property: string;
}`},
			{Code: `abstract class Foo {
  abstract method(): string;
}`},
			{Code: `class Foo {
  prop: string;
}`},
			{Code: `const Foo = class {
  prop = 1;
};`},
			{Code: `const Foo = class extends Base {
  static helper() {}
};`},
			{Code: `class A {
  get foo() {
    return 1;
  }
}`},
			{Code: `class B {
  set foo(v: number) {}
}`},
			{Code: `class C {
  [key: string]: number;
}`},
			{Code: `class D {
  static {
    console.log(1);
  }
  prop = 1;
}`},
			{Code: `class E {
  accessor x = 1;
}`},
			{Code: `abstract class F {
  abstract get foo(): number;
}`},
		},
		// Invalid cases
		[]rule_tester.InvalidTestCase{
			{
				Code: `class Foo {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "empty"},
				},
			},
			{
				Code: `class Foo {
  constructor() {}
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyConstructor"},
				},
			},
			{
				Code: `export class Bar {
  public static helper(): void {}
  private static privateHelper(): boolean {
    return true;
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `export default class {
  static hello() {}
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `abstract class Foo {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "empty"},
				},
			},
			{
				Code: `abstract class Foo {
  static property: string;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `abstract class Foo {
  constructor() {}
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyConstructor"},
				},
			},
			{
				Code: `const Empty = class {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "empty", Line: 1, Column: 15, EndColumn: 23},
				},
			},
			{
				Code: `const NamedEmpty = class Foo {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "empty", Line: 1, Column: 20, EndColumn: 32},
				},
			},
			{
				Code: `const StaticOnly = class { static foo() {} };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic", Line: 1, Column: 20, EndColumn: 45},
				},
			},
			{
				Code: `const CtorOnly = class { constructor() {} };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyConstructor", Line: 1, Column: 18, EndColumn: 44},
				},
			},
			{
				Code: `class A {
  static get foo() {
    return 1;
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `class A {
  static set foo(v: number) {}
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `class B {
  static {
    console.log(1);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `class C {
  ;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "empty"},
				},
			},
			{
				Code: `class D {
  static foo() {}
  ;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `class E {
  constructor() {}
  ;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyConstructor"},
				},
			},
			{
				Code: `class F {
  static accessor x = 1;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
			{
				Code: `class G {
  static constructor() {}
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyStatic"},
				},
			},
		},
	)
}
