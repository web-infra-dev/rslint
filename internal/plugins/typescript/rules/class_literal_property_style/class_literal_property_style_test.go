package class_literal_property_style

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestClassLiteralPropertyStyleRule(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &ClassLiteralPropertyStyleRule, []rule_tester.ValidTestCase{
		{Code: `
class Mx {
  declare readonly p1 = 1;
}
		`},
		{Code: `
class Mx {
  readonly p1 = 'hello world';
}
		`},
		{Code: `
class Mx {
  p1 = 'hello world';
}
		`},
		{Code: `
class Mx {
  static p1 = 'hello world';
}
		`},
		{Code: `
class Mx {
  p1: string;
}
		`},
		{Code: `
class Mx {
  get p1();
}
		`},
		{Code: `
class Mx {
  get p1() {}
}
		`},
		{Code: `
abstract class Mx {
  abstract get p1(): string;
}
		`},
		{Code: `
class Mx {
  get mySetting() {
    if (this._aValue) {
      return 'on';
    }

    return 'off';
  }
}
		`},
		{Code: `
class Mx {
  get mySetting() {
    return ` + "`build-${process.env.build}`" + `;
  }
}
		`},
		{Code: `
class Mx {
  getMySetting() {
    if (this._aValue) {
      return 'on';
    }

    return 'off';
  }
}
		`},
		{Code: `
class Mx {
  public readonly myButton = styled.button` + "`\n    color: ${props => (props.primary ? 'hotpink' : 'turquoise')};\n  `" + `;
}
		`},
		{Code: `
class Mx {
  set p1(val) {}
  get p1() {
    return '';
  }
}
		`},
		{Code: `
let p1 = 'p1';
class Mx {
  set [p1](val) {}
  get [p1]() {
    return '';
  }
}
		`},
		{Code: `
let p1 = 'p1';
class Mx {
  set [/* before set */ p1 /* after set */](val) {}
  get [/* before get */ p1 /* after get */]() {
    return '';
  }
}
		`},
		{Code: `
class Mx {
  set ['foo'](val) {}
  get foo() {
    return '';
  }
  set bar(val) {}
  get ['bar']() {
    return '';
  }
  set ['baz'](val) {}
  get baz() {
    return '';
  }
}
		`},
		{
			Code: `
class Mx {
  public get myButton() {
    return styled.button` + "`\n      color: ${props => (props.primary ? 'hotpink' : 'turquoise')};\n    `" + `;
  }
}
			`,
			Options: []interface{}{"fields"},
		},
		{
			Code: `
class Mx {
  declare public readonly foo = 1;
}
			`,
			Options: []interface{}{"getters"},
		},
		{
			Code: `
class Mx {
  get p1() {
    return 'hello world';
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		{Code: `
class Mx {
  p1 = 'hello world';
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class Mx {
  p1: string;
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class Mx {
  readonly p1 = [1, 2, 3];
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class Mx {
  static p1: string;
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class Mx {
  static get p1() {
    return 'hello world';
  }
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class Mx {
  public readonly myButton = styled.button` + "`\n    color: ${props => (props.primary ? 'hotpink' : 'turquoise')};\n  `" + `;
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class Mx {
  public get myButton() {
    return styled.button` + "`\n      color: ${props => (props.primary ? 'hotpink' : 'turquoise')};\n    `" + `;
  }
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class A {
  private readonly foo: string = 'bar';
  constructor(foo: string) {
    this.foo = foo;
  }
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class A {
  private readonly foo: string = 'bar';
  constructor(foo: string) {
    this['foo'] = foo;
  }
}
		`, Options: []interface{}{"getters"}},
		{Code: `
class A {
  private readonly foo: string = 'bar';
  constructor(foo: string) {
    const bar = new (class {
      private readonly foo: string = 'baz';
      constructor() {
        this.foo = 'qux';
      }
    })();
    this['foo'] = foo;
  }
}
		`, Options: []interface{}{"getters"}},
		{
			Code: `
declare abstract class BaseClass {
  get cursor(): string;
}

class ChildClass extends BaseClass {
  override get cursor() {
    return 'overridden value';
  }
}
			`,
		},
		{
			Code: `
declare abstract class BaseClass {
  protected readonly foo: string;
}

class ChildClass extends BaseClass {
  protected override readonly foo = 'bar';
}
			`,
			Options: []interface{}{"getters"},
		},
		// Object literal getters should not trigger the rule (regression: panic on ObjectLiteralExpression)
		{Code: `
const obj = {
  get foo() {
    return 'bar';
  }
};
		`},
		{
			Code: `
const obj = {
  get foo() {
    return 'bar';
  }
};
			`,
			Options: []interface{}{"getters"},
		},
		// Paired private getter/setter should not report in fields mode
		{Code: `
class Mx {
  set #p1(val: string) {}
  get #p1() {
    return '';
  }
}
		`},
		// Constructor-assigned private readonly field should not report in getters mode
		{
			Code: `
class Mx {
  readonly #foo = 'bar';
  constructor(foo: string) {
    this.#foo = foo;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Destructuring, parenthesized, compound, logical, update, delete, and object-destructuring constructor assignments
		{
			Code: `
class A {
  private readonly foo: string = 'bar';
  private readonly bar: string = 'baz';
  private readonly baz: string = 'qux';
  private readonly qux: string = 'q';
  private readonly del: string = 'd';
  private readonly cnt: number = 0;
  private readonly obj: string = 'o';
  constructor(arr: [string], o: { a: string }) {
    [this.foo] = arr;
    (this.bar) = 'x';
    this.baz ||= 'y';
    (this).qux = 'z';
    delete this.del;
    this.cnt++;
    ({ a: this.obj } = o);
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Object rest/spread assignment in constructor (direct & nested)
		{
			Code: `
class C {
  readonly x = 1;
  constructor(o: any) {
    ({ ...this.x } = o);
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		{
			Code: `
class D {
  readonly x = 1;
  constructor(o: any) {
    ({ a: { ...this.x } } = o);
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Unshadowed const computed key matches constructor assignment
		{
			Code: `
const key = 'foo';
class C {
  readonly [key] = 1;
  constructor() {
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Two distinct const bindings with the same static string value match
		{
			Code: `
const k1 = 'foo';
const k2 = 'foo';
class C {
  readonly [k1] = 1;
  constructor() {
    this[k2] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Static const computed key matches non-computed property of the same name
		{
			Code: `
const key = 'foo';
class C {
  readonly foo = 1;
  constructor() {
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Well-known and registry Symbol keys match
		{
			Code: `
class C {
  readonly [Symbol.toStringTag] = 'X';
  constructor() {
    this[Symbol.toStringTag] = 'Y';
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		{
			Code: `
class C {
  readonly [Symbol.for('a')] = 1;
  constructor() {
    this[Symbol.for('a')] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Shared computed `const` keys that staticeval cannot fold match by lexical const binding
		{
			Code: `
const key = Symbol.for('slot'.normalize());
class C {
  get [key]() { return 1; }
  set [key](v: number) {}
}
			`,
		},
		{
			Code: `
const key = Symbol.for('slot'.normalize());
class C {
  readonly [key]: number = 1;
  constructor() { this[key] = 2; }
}
			`,
			Options: []interface{}{"getters"},
		},
		{
			Code: `
const key = Symbol.for(Object.keys({ foo: true })[0]);
class C {
  get [key]() { return 1; }
  set [key](v: number) {}
}
			`,
		},
		{
			Code: `
const key = Symbol.for(Object.keys({ foo: true })[0]);
class C {
  readonly [key]: number = 1;
  constructor() { this[key] = 2; }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Unique symbol `const` binding also matches to avoid TS2300/TS2540 suggestions
		{
			Code: `
const sym = Symbol('slot');
class C {
  get [sym]() { return 1; }
  set [sym](v: number) {}
}
			`,
		},
		{
			Code: `
const sym = Symbol('slot');
class C {
  readonly [sym]: number = 1;
  constructor() { this[sym] = 2; }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Destructured `const` binding matches
		{
			Code: `
const { key } = { key: Symbol.for('slot'.normalize()) };
class C {
  readonly [key]: number = 1;
  constructor() { this[key] = 2; }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Never-reassigned `let` keys match by stable binding identity (fields & getters)
		{
			Code: `
let key = Object.values({ name: 'slot' } as const)[0];
class C {
  get [key]() { return 1; }
  set [key](v: number) {}
}
			`,
		},
		{
			Code: `
let key = Object.values({ name: 'slot' } as const)[0];
class C {
  readonly [key]: number = 1;
  constructor() {
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// Per-iteration `let` inside a loop gets a fresh lexical binding per iteration
		{
			Code: `
const classes = [];
for (const name of ['first', 'last']) {
  let key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
			`,
			Options: []interface{}{"getters"},
		},
		// `var` inside a function declared in a loop has a fresh variable scope per call
		{
			Code: `
const classes = [];
for (const name of ['first', 'last']) {
  function make() {
    var key = name;
    return class {
      [prop: string]: number;
      readonly [key]: number = 1;
      constructor() { this[key] = 2; }
    };
  }
  classes.push(make());
}
			`,
			Options: []interface{}{"getters"},
		},
		// Non-loop top-level `var` with no reassignments stays stable
		{
			Code: `
var key = Object.values({ name: 'slot' } as const)[0];
class C {
  readonly [key]: number = 1;
  constructor() {
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
		},
		// In "fields" mode, getter and setter computed keys evaluate synchronously on the same loop iteration
		{
			Code: `
const classes = [];
for (const name of ['first', 'last']) {
  var key = name;
  classes.push(class {
    get [key]() { return 1; }
    set [key](v: number) {}
  });
}
			`,
		},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `
class Mx {
  get p1() {
    return 'hello world';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    7,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  readonly p1 = 'hello world';
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  get p1() {
    return ` + "`hello world`" + `;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    7,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  readonly p1 = ` + "`hello world`" + `;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  static get p1() {
    return 'hello world';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    14,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  static readonly p1 = 'hello world';
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public static get foo() {
    return 1;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    21,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  public static readonly foo = 1;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public get [myValue]() {
    return 'a literal value';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  public readonly [myValue] = 'a literal value';
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public get [myValue]() {
    return 12345n;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  public readonly [myValue] = 12345n;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public readonly [myValue] = 'a literal value';
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    20,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  public get [myValue]() { return 'a literal value'; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  readonly p1 = 'hello world';
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  get p1() { return 'hello world'; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  readonly p1 = ` + "`hello world`" + `;
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  get p1() { return ` + "`hello world`" + `; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  static readonly p1 = 'hello world';
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    19,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  static get p1() { return 'hello world'; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  protected get p1() {
    return 'hello world';
  }
}
			`,
			Options: []interface{}{"fields"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    17,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  protected readonly p1 = 'hello world';
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  protected readonly p1 = 'hello world';
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    22,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  protected get p1() { return 'hello world'; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public static get p1() {
    return 'hello world';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    21,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  public static readonly p1 = 'hello world';
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public static readonly p1 = 'hello world';
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    26,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  public static get p1() { return 'hello world'; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public get myValue() {
    return gql` + "`\n      {\n        user(id: 5) {\n          firstName\n          lastName\n        }\n      }\n    `" + `;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    14,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  public readonly myValue = gql` + "`\n      {\n        user(id: 5) {\n          firstName\n          lastName\n        }\n      }\n    `" + `;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  public readonly myValue = gql` + "`\n    {\n      user(id: 5) {\n        firstName\n        lastName\n      }\n    }\n  `" + `;
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    19,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  public get myValue() { return gql` + "`\n    {\n      user(id: 5) {\n        firstName\n        lastName\n      }\n    }\n  `" + `; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class A {
  private readonly foo: string = 'bar';
  constructor(foo: string) {
    const bar = new (class {
      private readonly foo: string = 'baz';
      constructor() {
        this.foo = 'qux';
      }
    })();
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    20,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class A {
  private get foo() { return 'bar'; }
  constructor(foo: string) {
    const bar = new (class {
      private readonly foo: string = 'baz';
      constructor() {
        this.foo = 'qux';
      }
    })();
  }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class A {
  private readonly ['foo']: string = 'bar';
  constructor(foo: string) {
    const bar = new (class {
      private readonly foo: string = 'baz';
      constructor() {}
    })();

    if (bar) {
      this.foo = 'baz';
    }
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      6,
					Column:    24,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class A {
  private readonly ['foo']: string = 'bar';
  constructor(foo: string) {
    const bar = new (class {
      private get foo() { return 'baz'; }
      constructor() {}
    })();

    if (bar) {
      this.foo = 'baz';
    }
  }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class A {
  private readonly foo: string = 'bar';
  constructor(foo: string) {
    function func() {
      this.foo = 'aa';
    }
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    20,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class A {
  private get foo() { return 'bar'; }
  constructor(foo: string) {
    function func() {
      this.foo = 'aa';
    }
  }
}
			`,
						},
					},
				},
			},
		},
		// String-literal property names preserve quotes in suggestions
		{
			Code: `
class Mx {
  get 'hello-world'() {
    return 1;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    7,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  readonly 'hello-world' = 1;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  readonly 'hello-world' = 1;
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  get 'hello-world'() { return 1; }
}
			`,
						},
					},
				},
			},
		},
		// Private identifier suggestions preserve leading `#`
		{
			Code: `
class Mx {
  get #foo() {
    return 1;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    7,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  readonly #foo = 1;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  readonly #foo = 1;
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  get #foo() { return 1; }
}
			`,
						},
					},
				},
			},
		},
		// Leading comments before initializers / return values / computed keys must not leak into suggestions
		{
			Code: `
class Mx {
  readonly foo =
    // comment
    1;
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  get foo() { return 1; }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  get /* c1 */ [/* c2 */ myValue]() {
    return /* c3 */ 1;
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      3,
					Column:    26,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  readonly [myValue] = 1;
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
class Mx {
  readonly /* c1 */ [/* c2 */ myValue] = /* c3 */ 1;
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    31,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class Mx {
  get [myValue]() { return 1; }
}
			`,
						},
					},
				},
			},
		},
		// Quoted string literal name must not be double-unquoted to collide with `set a`
		{
			Code: `
class Mx {
  set a(v: string) {}
  get "'a'"() {
    return '';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      4,
					Column:    7,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  set a(v: string) {}
  readonly "'a'" = '';
}
			`,
						},
					},
				},
			},
		},
		// Private identifier must not collide with quoted string literal setter `'#p1'`
		{
			Code: `
class Mx {
  set '#p1'(v: string) {}
  get #p1() {
    return '';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      4,
					Column:    7,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
class Mx {
  set '#p1'(v: string) {}
  readonly #p1 = '';
}
			`,
						},
					},
				},
			},
		},
		// Reading `this.foo` in a constructor (not assigning) must still report in getters mode
		{
			Code: `
class A {
  private readonly foo: string = 'bar';
  constructor() {
    console.log(this.foo);
    const a = [this.foo];
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    20,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class A {
  private get foo() { return 'bar'; }
  constructor() {
    console.log(this.foo);
    const a = [this.foo];
  }
}
			`,
						},
					},
				},
			},
		},
		// Assignment inside arrow function in constructor is not a direct constructor assignment
		{
			Code: `
class A {
  private readonly foo: string = 'bar';
  constructor() {
    const fn = () => {
      this.foo = 'baz';
    };
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    20,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class A {
  private get foo() { return 'bar'; }
  constructor() {
    const fn = () => {
      this.foo = 'baz';
    };
  }
}
			`,
						},
					},
				},
			},
		},
		// Non-assignment object spread in constructor is a read, not a write
		{
			Code: `
class E {
  readonly x = 1;
  constructor() {
    const y = { ...this.x };
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      3,
					Column:    12,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
class E {
  get x() { return 1; }
  constructor() {
    const y = { ...this.x };
  }
}
			`,
						},
					},
				},
			},
		},
		// Shadowed computed identifier key in constructor must not exclude outer readonly field
		{
			Code: `
const key = 'foo';
class C {
  readonly [key] = 1;
  bar = 0;

  constructor() {
    const key = 'bar';
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      4,
					Column:    13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
const key = 'foo';
class C {
  get [key]() { return 1; }
  bar = 0;

  constructor() {
    const key = 'bar';
    this[key] = 2;
  }
}
			`,
						},
					},
				},
			},
		},
		// Constructor parameter shadowing outer computed key must not exclude outer readonly field
		{
			Code: `
const key = 'foo';
class C {
  readonly [key] = 1;
  constructor(key: string) {
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      4,
					Column:    13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
const key = 'foo';
class C {
  get [key]() { return 1; }
  constructor(key: string) {
    this[key] = 2;
  }
}
			`,
						},
					},
				},
			},
		},
		// Reassigned `let` key is not statically constant, so getter/setter do not match
		{
			Code: `
let p1 = 'p1';
p1 = 'p2';
class Mx {
  set [p1](val: string) {}
  get [p1]() {
    return '';
  }
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      6,
					Column:    8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
let p1 = 'p1';
p1 = 'p2';
class Mx {
  set [p1](val: string) {}
  readonly [p1] = '';
}
			`,
						},
					},
				},
			},
		},
		// Shadowed un-foldable `const` key in constructor resolves to a different declaration
		{
			Code: `
const key = Symbol.for('slot'.normalize());
class C {
  readonly [key]: number = 1;
  constructor() {
    const key = Symbol.for('other'.normalize());
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      4,
					Column:    13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
const key = Symbol.for('slot'.normalize());
class C {
  get [key]() { return 1; }
  constructor() {
    const key = Symbol.for('other'.normalize());
    this[key] = 2;
  }
}
			`,
						},
					},
				},
			},
		},
		// Reassigned `let` key is mutable and must NOT match by binding identity (getters & fields)
		{
			Code: `
let key = Object.values({ name: 'slot', other: 'other' } as const)[0];
key = 'other';
class C {
  readonly [key]: number = 1;
  constructor() {
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      5,
					Column:    13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
let key = Object.values({ name: 'slot', other: 'other' } as const)[0];
key = 'other';
class C {
  get [key]() { return 1; }
  constructor() {
    this[key] = 2;
  }
}
			`,
						},
					},
				},
			},
		},
		{
			Code: `
let key = Object.values({ name: 'slot', other: 'other' } as const)[0];
key = 'other';
class C {
  get [key]() { return 1; }
  set [key](v: number) {}
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferFieldStyle",
					Line:      5,
					Column:    8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferFieldStyleSuggestion",
							Output: `
let key = Object.values({ name: 'slot', other: 'other' } as const)[0];
key = 'other';
class C {
  readonly [key] = 1;
  set [key](v: number) {}
}
			`,
						},
					},
				},
			},
		},
		// Mutable `for (let key of ...)` loop binding has no stable initializer
		{
			Code: `
for (let key of ['a', 'b']) {
  class C {
    readonly [key]: number = 1;
    constructor() {
      this[key] = 2;
    }
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      4,
					Column:    15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
for (let key of ['a', 'b']) {
  class C {
    get [key]() { return 1; }
    constructor() {
      this[key] = 2;
    }
  }
}
			`,
						},
					},
				},
			},
		},
		// Shadowed never-reassigned `let` key resolves to a different declaration
		{
			Code: `
let key = Object.values({ name: 'slot' } as const)[0];
class C {
  readonly [key]: number = 1;
  constructor() {
    let key = Object.values({ name: 'other' } as const)[0];
    this[key] = 2;
  }
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      4,
					Column:    13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
let key = Object.values({ name: 'slot' } as const)[0];
class C {
  get [key]() { return 1; }
  constructor() {
    let key = Object.values({ name: 'other' } as const)[0];
    this[key] = 2;
  }
}
			`,
						},
					},
				},
			},
		},
		// Loop-initialized `var` mutates the same binding across iterations before deferred constructor runs
		{
			Code: `
const classes = [];
for (const name of ['first', 'last']) {
  var key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
const instance = new classes[0]();
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      8,
					Column:    15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
const classes = [];
for (const name of ['first', 'last']) {
  var key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    get [key]() { return 1; }
    constructor() { this[key] = 2; }
  });
}
const instance = new classes[0]();
			`,
						},
					},
				},
			},
		},
		// Control: `var` declared before loop and assigned inside loop also reports
		{
			Code: `
const classes = [];
var key: string;
for (const name of ['first', 'last']) {
  key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      9,
					Column:    15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
const classes = [];
var key: string;
for (const name of ['first', 'last']) {
  key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    get [key]() { return 1; }
    constructor() { this[key] = 2; }
  });
}
			`,
						},
					},
				},
			},
		},
		// `var` initialized inside a `while` loop also mutates across iterations
		{
			Code: `
const names = ['first', 'last'];
const classes = [];
let i = 0;
while (i < names.length) {
  var key = names[i++];
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
			`,
			Options: []interface{}{"getters"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "preferGetterStyle",
					Line:      9,
					Column:    15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "preferGetterStyleSuggestion",
							Output: `
const names = ['first', 'last'];
const classes = [];
let i = 0;
while (i < names.length) {
  var key = names[i++];
  classes.push(class {
    [prop: string]: number;
    get [key]() { return 1; }
    constructor() { this[key] = 2; }
  });
}
			`,
						},
					},
				},
			},
		},
	})
}

func TestClassLiteralPropertyStyleSourceOnlyComputedKeys(t *testing.T) {
	runSourceOnly := func(t *testing.T, name, code string) []rule.RuleDiagnostic {
		t.Helper()
		rootDir := "/virtual-class-literal-property-style-source-only"
		fileName := tspath.ResolvePath(rootDir, name)
		fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{fileName: code})
		prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   []string{fileName},
			Host:            hostfs.CreateCompilerHost(rootDir, fs),
			CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}

		var diagnostics []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: prog,
			File:    fileName,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     ClassLiteralPropertyStyleRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if ctx.TypeChecker != nil {
							t.Fatal("expected nil TypeChecker in source-only mode")
						}
						return ClassLiteralPropertyStyleRule.Run(ctx, []any{"getters"})
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
			},
		})
		return diagnostics
	}

	shadowed := runSourceOnly(t, "shadowed.ts", `
const key = 'foo';
class C {
  readonly [key] = 1;
  bar = 0;

  constructor() {
    const key = 'bar';
    this[key] = 2;
  }
}
`)
	if len(shadowed) != 1 || shadowed[0].Message.Id != "preferGetterStyle" {
		t.Fatalf("shadowed source-only diagnostics = %+v, want 1 preferGetterStyle", shadowed)
	}

	unshadowed := runSourceOnly(t, "unshadowed.ts", `
const key = 'foo';
class C {
  readonly [key] = 1;
  constructor() {
    this[key] = 2;
  }
}
`)
	if len(unshadowed) != 0 {
		t.Fatalf("unshadowed source-only diagnostics = %+v, want 0", unshadowed)
	}

	dynamicConst := runSourceOnly(t, "dynamic-const.ts", `
const key = Symbol.for('slot'.normalize());
class C {
  readonly [key]: number = 1;
  constructor() {
    this[key] = 2;
  }
}
`)
	if len(dynamicConst) != 0 {
		t.Fatalf("dynamic const source-only diagnostics = %+v, want 0", dynamicConst)
	}

	shadowedDynamic := runSourceOnly(t, "shadowed-dynamic.ts", `
const key = Symbol.for('slot'.normalize());
class C {
  readonly [key]: number = 1;
  constructor() {
    const key = Symbol.for('other'.normalize());
    this[key] = 2;
  }
}
`)
	if len(shadowedDynamic) != 1 || shadowedDynamic[0].Message.Id != "preferGetterStyle" {
		t.Fatalf("shadowed dynamic source-only diagnostics = %+v, want 1 preferGetterStyle", shadowedDynamic)
	}

	stableLet := runSourceOnly(t, "stable-let.ts", `
let key = Object.values({ name: 'slot' } as const)[0];
class C {
  readonly [key]: number = 1;
  constructor() {
    this[key] = 2;
  }
}
`)
	if len(stableLet) != 0 {
		t.Fatalf("stable let source-only diagnostics = %+v, want 0", stableLet)
	}

	reassignedLet := runSourceOnly(t, "reassigned-let.ts", `
let key = Object.values({ name: 'slot', other: 'other' } as const)[0];
key = 'other';
class C {
  readonly [key]: number = 1;
  constructor() {
    this[key] = 2;
  }
}
`)
	if len(reassignedLet) != 1 || reassignedLet[0].Message.Id != "preferGetterStyle" {
		t.Fatalf("reassigned let source-only diagnostics = %+v, want 1 preferGetterStyle", reassignedLet)
	}

	loopVar := runSourceOnly(t, "loop-var.ts", `
const classes = [];
for (const name of ['first', 'last']) {
  var key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
`)
	if len(loopVar) != 1 || loopVar[0].Message.Id != "preferGetterStyle" {
		t.Fatalf("loop var source-only diagnostics = %+v, want 1 preferGetterStyle", loopVar)
	}

	loopVarReassigned := runSourceOnly(t, "loop-var-reassigned.ts", `
const classes = [];
var key: string;
for (const name of ['first', 'last']) {
  key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
`)
	if len(loopVarReassigned) != 1 || loopVarReassigned[0].Message.Id != "preferGetterStyle" {
		t.Fatalf("loop var reassigned source-only diagnostics = %+v, want 1 preferGetterStyle", loopVarReassigned)
	}

	loopLet := runSourceOnly(t, "loop-let.ts", `
const classes = [];
for (const name of ['first', 'last']) {
  let key = name;
  if (key === 'last') continue;
  classes.push(class {
    [prop: string]: number;
    readonly [key]: number = 1;
    constructor() { this[key] = 2; }
  });
}
`)
	if len(loopLet) != 0 {
		t.Fatalf("loop let source-only diagnostics = %+v, want 0", loopLet)
	}
}
