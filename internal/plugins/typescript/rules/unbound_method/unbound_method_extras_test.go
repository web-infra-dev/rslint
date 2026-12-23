package unbound_method

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestUnboundMethodComputedMembers(t *testing.T) {
	const declaration = "class Service { method() {} safe(this: void) {} bound = () => {}; static method() {} }\nconst service = new Service();\n"
	var invalid []rule_tester.InvalidTestCase
	for _, expression := range []string{
		`service['method']`, "service[`method`]", `service[('method')]`,
		`service?.['method']`, `Service['method']`,
	} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code: declaration + expression + ";",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "unboundWithoutThisAnnotation",
				Message:   "Avoid referencing unbound methods which may cause unintentional scoping of `this`.\nIf your function does not access `this`, you can annotate it with `this: void`, or consider using an arrow function instead.",
				Line:      3, Column: 1, EndLine: 3, EndColumn: len(expression) + 1,
			}},
		})
	}
	for _, code := range []string{
		"const service = { method() {} }; const key = 'method';\nservice[key];",
		"const service = { method() {}, other() {} }; declare const key: 'method' | 'other';\nservice[key];",
		"const service = { method() {} };\nservice[`${'method'}`];",
		"const service = { 1() {} };\nservice[1];",
		"const service = { method() {} }; let method;\n({ method } = service);",
		"class A { method() {} } class B { method = 1; } declare const value: A | B;\nvalue.method;",
		"class A { method() {} } class B { method = 1; } declare const value: A | B;\nvalue['method'];",
		"class A { method() {} } class B { method: () => void; } declare const value: A & B;\nvalue.method;",
		"class A { method() {} } class B { method: () => void; } declare const value: A & B;\nvalue['method'];",
		"declare const value: Window;\nvalue.blur;",
		"declare const value: Window;\nvalue['blur'];",
	} {
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code:   "export {};\n" + code,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unboundWithoutThisAnnotation", Line: 3}},
		})
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UnboundMethodRule,
		[]rule_tester.ValidTestCase{
			{Code: declaration + `service['method']();`},
			{Code: declaration + `service?.['method']?.();`},
			{Code: declaration + `if (service['method']) {}`},
			{Code: declaration + `service['safe']; service['bound'];`},
			{Code: declaration + `service['method'].bind(service);`},
			{Code: declaration + `Service['method'];`, Options: map[string]any{"ignoreStatic": true}},
			{Code: declaration + `declare const key: string; service[key];`},
			{Code: `const service = { method() {} }; declare const key: 'method' & { readonly brand: unique symbol }; service[key];`},
			{Code: `const method = Math.floor; const { parseInt } = Number;`},
			{Code: `const service = { method() {} }; let method; ({ ['method']: method } = service);`},
			{Code: `const service = { method() {} }; let method; ({ 'method': method } = service);`},
		}, invalid)
}

func TestUnboundMethodExemptionKeepsDestructuring(t *testing.T) {
	adapted := rule.CreateRule(rule.Rule{
		Name: "unbound-method-exemption", Schema: UnboundMethodRule.Schema, RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			return CreateListeners(ctx, options, func(*ast.Node) bool { return true })
		},
	})
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &adapted,
		[]rule_tester.ValidTestCase{{Code: `const service = { method() {} }; service.method; service['method'];`}},
		[]rule_tester.InvalidTestCase{{
			Code:   "const service = { method() {} };\nconst { method } = service;",
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unboundWithoutThisAnnotation", Line: 2, Column: 9, EndLine: 2, EndColumn: 15}},
		}})
}

func TestUnboundMethodIgnoreStaticDoesNotIgnoreFunctionFields(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UnboundMethodRule,
		[]rule_tester.ValidTestCase{},
		[]rule_tester.InvalidTestCase{{
			Code:    `class Service { static method = function () {} } Service.method;`,
			Options: map[string]any{"ignoreStatic": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "unbound"}},
		}})
}

func TestUnboundMethodNestedAssignmentPatternDefaults(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UnboundMethodRule,
		[]rule_tester.ValidTestCase{
			{Code: `const service = { bound: () => {} }; let bound; [{ bound } = service] = [];`},
			{Code: `const service = { method(this: void) {} }; let method; ({ nested: { method } = service } = {});`},
			// Parenthesized built-in defaults and targets remain recognized as natively bound.
			{Code: `let floor; [{ floor } = Math] = [];`},
			{Code: `let floor; [{ floor } = (Math)] = [];`},
			{Code: `let floor; [{ floor } = ((Math))] = [];`},
			{Code: `let log; ({ nested: { log } = (console) } = {});`},
			{Code: `const { floor } = (Math);`},
			{Code: `const { log } = (console);`},
			{Code: `let floor; ({ floor } = (Math));`},
			{Code: `let log; ({ log } = (console));`},
			{Code: `const x = (console).log; const y = (Math).floor;`},
			// JS JSDoc @type / @satisfies casts around built-ins remain recognized as natively bound.
			{
				Code:     `let floor; [{ floor } = /** @type {Math} */ (Math)] = [];`,
				FileName: "jsdoc-builtin-math.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			{
				Code:     `let log; ({ nested: { log } = /** @satisfies {Console} */ (console) } = {});`,
				FileName: "jsdoc-builtin-console.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			{
				Code:     `const { floor } = /** @type {Math} */ (Math); const { log } = /** @satisfies {Console} */ (console); void [floor, log];`,
				FileName: "jsdoc-builtin-decl.js",
				TSConfig: "tsconfig.allowJs.json",
			},
			// Safe arrow-function property in a JS default with a JSDoc method-signature cast must not report.
			{
				Code:     "const service = { method: () => 1 };\nlet method;\n[{ method } = /** @type {{method(): number}} */ (service)] = [];",
				FileName: "jsdoc-arrow-default.js",
				TSConfig: "tsconfig.allowJs.json",
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `const service = { method() {} }; let method; [{ method } = service] = [];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 49, EndColumn: 55},
				},
			},
			{
				Code: `const service = { method() {} }; let method; ({ nested: { method } = service } = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 59, EndColumn: 65},
				},
			},
			{
				Code: `const service = { method() {} }; let method; for ([{ method } = service] of [[]]) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 54, EndColumn: 60},
				},
			},
			{
				Code: `const service = { method() {} }; let a; ({ a = service.method } = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 48, EndColumn: 62},
				},
			},
			// Shadowed local bindings named Math/console must still report even when parenthesized.
			{
				Code: `function f(Math: { floor(): void }) { let floor; [{ floor } = (Math)] = []; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 53, EndColumn: 58},
				},
			},
			{
				Code: `function f(console: { log(): void }) { let log; ({ nested: { log } = (console) } = {}); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 62, EndColumn: 65},
				},
			},
			{
				Code: `function f(Math: { floor(): void }) { const { floor } = (Math); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 47, EndColumn: 52},
				},
			},
			{
				Code: `function f(console: { log(): void }) { return (console).log; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 47, EndColumn: 60},
				},
			},
			// Built-in default does not mask an unbound method from an annotated binding pattern.
			{
				Code: `function f({ floor }: { floor(): void } = (Math)) { return floor; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 1, Column: 14, EndColumn: 19},
				},
			},
			// Shadowed local bindings in JS with JSDoc casts must still report.
			{
				Code:     "export {};\nconst Math = { floor() {} };\nlet floor;\n[{ floor } = /** @type {typeof Math} */ (Math)] = [];",
				FileName: "jsdoc-shadowed-math.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 4, Column: 4, EndColumn: 9},
				},
			},
			{
				Code:     "function f() {\n  const console = { log() {} };\n  let log;\n  ({ nested: { log } = /** @satisfies {{ log(): void }} */ (console) } = {});\n}\nvoid f;",
				FileName: "jsdoc-shadowed-console.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 4, Column: 16, EndColumn: 19},
				},
			},
			// JSDoc @type casts on non-global expressions match upstream: destructuring reports on `floor`
			// (since ESTree exposes `raw` to the built-in check), while direct member accesses stay clean.
			{
				Code:     "/** @type {unknown} */ const raw = {};\nconst { floor } = /** @type {Math} */ (raw);\nconst x = /** @type {Math} */ (raw).floor;\nconst y = /** @type {JSON} */ (raw).parse;\nvoid [floor, x, y];",
				FileName: "jsdoc-cast-builtin-type.js",
				TSConfig: "tsconfig.allowJs.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unboundWithoutThisAnnotation", Line: 2, Column: 9, EndColumn: 14},
				},
			},
		})
}
