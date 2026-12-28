// TestNoThisOutsideOfClassExtras tests edge-shape augmentation (Dimension 1-4),
// real-user code shapes from upstream issues, and branch lock-ins.
package no_this_outside_of_class_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_this_outside_of_class"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoThisOutsideOfClassExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_this_outside_of_class.NoThisOutsideOfClassRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 1: Async, generator, and async generator class methods ----
			{
				Code: `
class Foo {
	async asyncMethod() {
		return this.value;
	}
	*genMethod() {
		yield this.value;
	}
	async *asyncGenMethod() {
		yield this.value;
	}
}
`,
			},
			// ---- Dimension 4: Parenthesized receiver and expression wrappers ----
			{
				Code: `
class Foo {
	method() {
		return (this).value;
	}
	nestedParens() {
		return ((this)).value;
	}
	wrappedField = ((this.defaultValue));
	parenArrowField = (() => (this.defaultValue));
}
`,
			},
			// ---- Dimension 4: TypeScript private identifiers and parameter properties ----
			{
				Code: `
class Foo {
	#privateField = this.value;
	#privateMethod() {
		return this.value;
	}
	get #privateGetter() {
		return this.value;
	}
	set #privateSetter(val) {
		this.value = val;
	}
	constructor(public x = this.value, readonly y = this.value) {}
}
`,
			},
			// ---- Dimension 4: Deeply nested arrow functions inside class method ----
			{
				Code: `
class Foo {
	deepArrows() {
		return () => () => () => this.value;
	}
}
`,
			},
			// ---- Dimension 4: Object literal properties inside class method ----
			{
				Code: `
class Foo {
	method() {
		const obj = {
			[this.key]: 1,
			val: this.value,
			arrow: () => this.value,
		};
		return obj;
	}
}
`,
			},
			// ---- Dimension 4: JSX inside class method ----
			{
				Tsx: true,
				Code: `
class Foo {
	render() {
		return <div title={this.title}>{this.content}</div>;
	}
}
`,
			},
			// ---- Dimension 4: JSX with <this /> tag name (ignored like ESTree) ----
			{
				Tsx:  true,
				Code: "<this />;",
			},
			// ---- Real-user: Issue #3593 - TypeScript this parameter in validator callback ----
			{
				Code: `
const config = {
	validate: {
		validator(this: TrackedModel, value: Date | null) {
			const requiresSpecificDate = this.notificationFrequency === 'once';
			const hasSpecificDate = value !== null;
			return requiresSpecificDate === hasSpecificDate;
		},
	},
};
`,
			},
			// ---- Real-user: Nested class inside function with this parameter ----
			{
				Code: `
function outer(this: OuterType) {
	class Inner {
		[this.key] = 1;
		[this.method]() {}
	}
	return Inner;
}
`,
			},
			// ---- Lock-in: Method overload signatures with this in implementation ----
			{
				Code: `
class Foo {
	method(x: number): void;
	method(x: string): void;
	method(x: any): void {
		this.value = x;
	}
}
`,
			},
			// ---- Lock-in: Implemented class method return type and type parameter constraints ----
			{
				Code: "class C { method(): typeof this.foo { return null as any; } }",
			},
			{
				Code: "class C { method<T extends typeof this.foo>(): void {} }",
			},
			{
				Code: "class C { method() { function foo(x: typeof this.bar): void; function foo(x: any) {} } }",
			},
			// `this` on the right side of a QualifiedName in a TypeQuery is a property name, not the `this` root.
			{
				Code: "declare const foo: { this: number }; type T = typeof foo.this;",
			},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Dimension 1: Async and generator functions outside class ----
			invalidCase(`
async function foo() {
	return this.value;
}
`),
			invalidCase(`
function* foo() {
	yield this.value;
}
`),
			// ---- Dimension 4: Parenthesized this at top level ----
			invalidCase("(this).value;"),
			invalidCase("((this)).value;"),
			invalidCase("(((this)));"),
			// ---- Dimension 4: Deeply nested arrow functions at top level ----
			invalidCase("const f = () => () => () => this.value;"),
			// ---- Dimension 4: Object literal method inside class method (binds its own this) ----
			invalidCase(`
class Foo {
	method() {
		const obj = {
			inner() {
				return this.value;
			},
		};
	}
}
`),
			// ---- Dimension 4: JSX inside non-class function ----
			func() rule_tester.InvalidTestCase {
				tc := invalidCase(`
function Comp() {
	return <div title={this.title} />;
}
`)
				tc.Tsx = true
				return tc
			}(),
			// ---- Dimension 4: Type query (typeof this) at top level ----
			invalidCase("type T = typeof this;"),
			// ---- Dimension 4: Type query (typeof this) in class field type annotation ----
			invalidCase(`
class Foo {
	x: typeof this;
}
`),
			// ---- Real-user: Issue #2450 - UMD wrapper with self : this fallback ----
			invalidCase("(typeof self !== 'undefined' ? self : this);"),
			// ---- Real-user: Issue #2450 - Vue options API with this in method ----
			invalidCase(`
const component = {
	methods: {
		foo() {
			this.name = 'xxx';
		},
	},
};
`),
			// ---- Real-user: Issue #2450 - Vue options API with multiple methods using this ----
			invalidCase(`
const component = {
	methods: {
		greet() {
			return this.message;
		},
		update() {
			this.count++;
		},
	},
};
`, 1, 2),
			// ---- Real-user: Issue #3593 - Function inside validator with this parameter ----
			invalidCase(`
function validator(this: TrackedModel) {
	const helper = function () {
		return this.subValue;
	};
	return helper();
}
// Occurrence 1 is 'this: TrackedModel' (parameter name, ignored).
// Occurrence 2 is 'this.subValue' (expression inside helper, reported).
`, 2),
			// ---- Lock-in: Body-less method/constructor signatures and abstract methods report ----
			invalidCase("class C { method(value: typeof this.foo): void; method(value: unknown) {} }"),
			invalidCase("abstract class C { abstract method(): typeof this.foo; }"),
			invalidCase("abstract class C { abstract method(x: typeof this.foo): void; }"),
			invalidCase("class C { constructor(x: typeof this.foo); constructor(x: any) {} }"),
			// Occurrence 1 is 'this: C' (parameter name, ignored); occurrence 2 is 'typeof this.foo' (reported).
			invalidCase("declare function f(this: C): typeof this.foo;", 2),
			invalidCase("declare class C { method(this: C): typeof this.foo; }", 2),
			invalidCase("interface I { method(this: C): typeof this.foo; }", 2),
			invalidCase("type T = { method(this: C): typeof this.foo; };", 2),
			// Deeply nested QualifiedName and nested TypeQuery arguments preserve exact node reporting and order.
			invalidCase("type T = typeof this.a.b.c;"),
			invalidCase("type T = typeof this<typeof this>;", 1, 2),
			{
				Code: `type T = typeof \u0074his;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "no-this-outside-of-class",
						Message:   "Do not use `this` outside of classes.",
						Line:      1,
						Column:    17,
						EndLine:   1,
						EndColumn: 26,
					},
				},
			},
		},
	)
}

func BenchmarkNoThisOutsideOfClass(b *testing.B) {
	var coldSrc strings.Builder
	for range 200 {
		coldSrc.WriteString("export function compute(a: number, b: number) { const sum = a + b; return sum * 2; }\n")
	}
	warmSrc := coldSrc.String() + "class Box { value = 1; read() { return this.value; } }\n"
	parse := func(code string) *ast.SourceFile {
		return parser.ParseSourceFile(
			ast.SourceFileParseOptions{FileName: "/bench.ts", PathKey: "/bench.ts"},
			code,
			core.ScriptKindTS,
		)
	}
	coldSF := parse(coldSrc.String())
	warmSF := parse(warmSrc)
	dispatch := func(sf *ast.SourceFile, listeners rule.RuleListeners) {
		if len(listeners) == 0 {
			return
		}
		var visit ast.Visitor
		visit = func(node *ast.Node) bool {
			if fn := listeners[node.Kind]; fn != nil {
				fn(node)
			}
			node.ForEachChild(visit)
			return false
		}
		sf.AsNode().ForEachChild(visit)
	}

	b.Run("cold_file", func(b *testing.B) {
		ctx := rule.RuleContext{SourceFile: coldSF}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			dispatch(coldSF, no_this_outside_of_class.NoThisOutsideOfClassRule.Run(ctx, nil))
		}
	})
	b.Run("warm_file_with_class_this", func(b *testing.B) {
		ctx := rule.RuleContext{SourceFile: warmSF}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			dispatch(warmSF, no_this_outside_of_class.NoThisOutsideOfClassRule.Run(ctx, nil))
		}
	})
}
