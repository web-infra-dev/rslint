package jsx_no_undef

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func runListenersOnFile(sf *ast.SourceFile, listeners rule.RuleListeners) {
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
	sf.Node.ForEachChild(visit)
}

func TestJsxNoUndefRefsAndShadowCacheParity(t *testing.T) {
	// Verify Refs resolution handles Unicode component tags, hoisted var,
	// parameter-default barriers, named function expressions, block scopes,
	// type-only imports and namespaces (name-based upstream parity), merged
	// namespace/enum block isolation and outer fallback, decorator visibility,
	// CommonJS synthetic exports/module, JSDoc tags, and implicit arguments
	// parity with origin/main.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &JsxNoUndefRule, []rule_tester.ValidTestCase{
		{Code: `const é = () => null; const x = <é />;`, Tsx: true},
		{Code: `function render(cond: boolean) { if (cond) { var App = () => null; } return <App />; }`, Tsx: true},
		{Code: `const fn = function MyComp() { return <MyComp />; };`, Tsx: true},
		{Code: `const App = () => null; function f(x = <App />) { const App = () => null; return x; }`, Tsx: true},
		// All 5 `import type` forms preserve upstream name-based matching.
		{Code: `import type Default from './mod'; const x = <Default />;`, Tsx: true},
		{Code: `import type { Card } from './ui'; const view = <Card />;`, Tsx: true},
		{Code: `import { type Inline } from './mod'; const x = <Inline />;`, Tsx: true},
		{Code: `import type * as NS from './mod'; const x = <NS.Comp />;`, Tsx: true},
		{Code: `import type Eq = require('./mod'); const x = <Eq />;`, Tsx: true},
		// Merged type-only import + runtime binding.
		{Code: `import type { Foo } from './types'; const Foo = () => null; const x = <Foo />;`, Tsx: true},
		{Code: `import type { Foo } from './types'; export const Foo = () => null; const x = <Foo />;`, Tsx: true},
		{Code: `import { type Foo } from './types'; function Foo() { return null; } const x = <Foo />;`, Tsx: true},
		{Code: `export default function Foo() { return <Foo />; } const x = <Foo />;`, Tsx: true},
		{Code: `export default class Foo {} const x = <Foo />;`, Tsx: true},
		// Instantiated, merged, and type-only namespaces preserve upstream name-based matching.
		{Code: `namespace RealNS { export const C = () => null; } const x = <RealNS.C />;`, Tsx: true},
		{Code: `namespace UI { export type T = number; } const view = <UI.Card />;`, Tsx: true},
		{Code: `namespace TypeOnlyNS { export type T = number; } const x = <TypeOnlyNS />;`, Tsx: true},
		{Code: `namespace MergedNS { export type T = number; } namespace MergedNS { export const C = () => null; } const x = <MergedNS.C />;`, Tsx: true},
		{Code: `import Eq = require('./mod'); const x = <Eq />;`, Tsx: true},
		// Merged namespace/enum blocks still resolve an enclosing outer binding,
		// and enum members declared in the same enum block remain visible.
		{Code: `const Card = () => null; namespace UI { export const view = <Card />; } namespace UI { export const Card = () => null; }`, Tsx: true},
		{Code: `const Card = () => null; enum E { X = compute(() => <Card />) } enum E { Card = 1 }`, Tsx: true},
		{Code: `namespace Outer { export const Card = () => null; namespace UI { export const view = <Card />; } namespace UI { export const Card = () => null; } }`, Tsx: true},
		{Code: `enum E { Card = 1, X = compute(() => <Card />) }`, Tsx: true},
		{Code: `const arguments = { Foo: () => null }; function outer() { enum E { X = compute(() => <arguments.Foo />) } enum E { arguments = 1 } }`, Tsx: true},
		// Direct JSX inside parameter and class-expression decorators sees
		// the enclosing parameter / class expression name (matching upstream).
		{Code: `class View { method(@D(<Button/>) Button: any) {} }`, Tsx: true},
		{Code: `const C = @D(<App/>) class App {};`, Tsx: true},
		// CommonJS .jsx when Node globals are explicitly declared.
		{
			Code:     `exports.ExportedComp = () => null; module.exports = () => null; const a = <exports.ExportedComp />; const b = <module.exports />;`,
			FileName: "cjs.jsx",
			TSConfig: "tsconfig.allow-js.json",
			Globals:  map[string]any{"exports": "writable", "module": "readonly"},
		},
		// Explicit `arguments` binding (inner or outer) remains valid.
		{Code: `function f() { const arguments = { Foo: () => null }; return <arguments.Foo />; }`, Tsx: true},
		{Code: `const arguments = { Foo: () => null }; function f() { return <arguments.Foo />; }`, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `const x = <é />;`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'é' is not defined."},
			},
		},
		{
			Code: `function f(x = <App />) { const App = () => null; return x; }`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'App' is not defined."},
			},
		},
		{
			Code: `{ const App = () => null; } const x = <App />;`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'App' is not defined."},
			},
		},
		// Merged namespace and enum blocks must not leak exports from a
		// sibling declaration block.
		{
			Code: "namespace UI { export const view = <Card />; }\nnamespace UI { export const Card = () => null; }",
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'Card' is not defined."},
			},
		},
		{
			Code: "enum E { X = compute(() => <Card />) }\nenum E { Card = 1 }",
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'Card' is not defined."},
			},
		},
		{
			Code: "namespace Outer { export const view = <UI.Card />; }\nnamespace Outer { export namespace UI { export type T = number; } }",
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'UI' is not defined."},
			},
		},
		// Nested function inside a parameter or class-expression decorator
		// does not inherit the decorated parameter / class expression name.
		{
			Code: `class View { method(@D(() => <Button/>) Button: any) {} }`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'Button' is not defined."},
			},
		},
		{
			Code: `const C = @D(() => <App/>) class App {};`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'App' is not defined."},
			},
		},
		// Type aliases and interfaces do not declare JSX bindings (matching origin/main).
		{
			Code: `type Foo = () => null; const x = <Foo />;`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'Foo' is not defined."},
			},
		},
		{
			Code: `interface Foo {} const x = <Foo />;`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'Foo' is not defined."},
			},
		},
		// CommonJS `.jsx`: binder-synthesized `exports`/`module` must not
		// suppress diagnostics when Node globals are off.
		{
			Code:     `exports.ExportedComp = () => null; module.exports = () => null; const a = <exports.ExportedComp />; const b = <module.exports />;`,
			FileName: "cjs.jsx",
			TSConfig: "tsconfig.allow-js.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'exports' is not defined."},
				{MessageId: "undefined", Message: "'module' is not defined."},
			},
		},
		// JSDoc `@import` and `@typedef` in `.jsx` do not introduce runtime bindings.
		{
			Code:     "/** @import { Foo } from './mod' */\n/** @typedef {object} Bar */\nconst a = <Foo />;\nconst b = <Bar />;",
			FileName: "jsdoc.jsx",
			TSConfig: "tsconfig.allow-js.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'Foo' is not defined."},
				{MessageId: "undefined", Message: "'Bar' is not defined."},
			},
		},
		// Implicit `arguments` preserves exact parity with origin/main.
		{
			Code: `function f() { return <arguments.Foo />; }`,
			Tsx:  true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "undefined", Message: "'arguments' is not defined."},
			},
		},
	})

	// Verify ctx.Refs != nil and nil ctx.Refs fallback agree across every
	// declaration shape (all 5 import-type forms, merged import type + const,
	// type/interface, instantiated and type-only namespaces, merged namespace
	// and enum blocks with and without outer bindings, direct vs nested-arrow
	// decorators, CommonJS exports/module, and implicit arguments).
	parityCases := []struct {
		name       string
		fileName   tspath.RootedFilePath
		scriptKind core.ScriptKind
		code       string
		want       []string
	}{
		{
			name:       "basic",
			fileName:   "/fallback.tsx",
			scriptKind: core.ScriptKindTSX,
			code:       `const Defined = () => null; const a = <Defined />; const b = <Missing />;`,
			want:       []string{"'Missing' is not defined."},
		},
		{
			name:       "all-import-type-forms",
			fileName:   "/import-type.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`import type Default from './m';`,
				`import type { Card } from './ui';`,
				`import { type Inline } from './m';`,
				`import type * as NS from './m';`,
				`import type Eq = require('./m');`,
				`const a = <Default />;`,
				`const b = <Card />;`,
				`const c = <Inline />;`,
				`const d = <NS.Comp />;`,
				`const e = <Eq />;`,
			}, "\n"),
			want: nil,
		},
		{
			name:       "merged-import-type-and-const",
			fileName:   "/merged.tsx",
			scriptKind: core.ScriptKindTSX,
			code:       `import type { Foo } from './t'; const Foo = () => null; const x = <Foo />;`,
			want:       nil,
		},
		{
			name:       "namespaces-and-types",
			fileName:   "/ns.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`type TypeAlias = () => null;`,
				`interface Iface {}`,
				`namespace UI { export type T = number; }`,
				`namespace TypeOnlyNS { export type T = number; }`,
				`namespace RealNS { export const C = () => null; }`,
				`const a = <TypeAlias />;`,
				`const b = <Iface />;`,
				`const c = <UI.Card />;`,
				`const d = <TypeOnlyNS />;`,
				`const e = <RealNS.C />;`,
			}, "\n"),
			want: []string{
				"'TypeAlias' is not defined.",
				"'Iface' is not defined.",
			},
		},
		{
			name:       "merged-namespace-sibling-block",
			fileName:   "/merged-ns.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`namespace UI { export const view = <Card />; }`,
				`namespace UI { export const Card = () => null; }`,
			}, "\n"),
			want: []string{"'Card' is not defined."},
		},
		{
			name:       "merged-namespace-outer-fallback",
			fileName:   "/merged-ns-outer.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`const Card = () => null;`,
				`namespace UI { export const view = <Card />; }`,
				`namespace UI { export const Card = () => null; }`,
			}, "\n"),
			want: nil,
		},
		{
			name:       "merged-enum-sibling-block",
			fileName:   "/merged-enum.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`enum E { X = compute(() => <Card />) }`,
				`enum E { Card = 1 }`,
			}, "\n"),
			want: []string{"'Card' is not defined."},
		},
		{
			name:       "merged-enum-outer-fallback",
			fileName:   "/merged-enum-outer.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`const Card = () => null;`,
				`enum E { X = compute(() => <Card />) }`,
				`enum E { Card = 1 }`,
			}, "\n"),
			want: nil,
		},
		{
			name:       "decorators-direct-and-nested",
			fileName:   "/decorators.tsx",
			scriptKind: core.ScriptKindTSX,
			code: strings.Join([]string{
				`class View1 { method(@D(<Button/>) Button: any) {} }`,
				`const C1 = @D(<App/>) class App {};`,
				`class View2 { method(@D(() => <Button/>) Button: any) {} }`,
				`const C2 = @D(() => <App/>) class App {};`,
			}, "\n"),
			want: []string{
				"'Button' is not defined.",
				"'App' is not defined.",
			},
		},
		{
			name:       "cjs-jsx",
			fileName:   "/cjs.jsx",
			scriptKind: core.ScriptKindJSX,
			code:       `exports.ExportedComp = () => null; module.exports = () => null; const a = <exports.ExportedComp />; const b = <module.exports />;`,
			want: []string{
				"'exports' is not defined.",
				"'module' is not defined.",
			},
		},
		{
			name:       "arguments-parity",
			fileName:   "/args.tsx",
			scriptKind: core.ScriptKindTSX,
			code:       `function f() { return <arguments.Foo />; }`,
			want:       []string{"'arguments' is not defined."},
		},
	}

	for _, tc := range parityCases {
		t.Run(tc.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(
				ast.SourceFileParseOptions{FileName: tc.fileName, PathKey: tspath.PathKey(tc.fileName)},
				tc.code,
				tc.scriptKind,
			)
			binder.BindSourceFile(sf)
			refs := ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{})

			run := func(withRefs bool) []string {
				var reported []string
				base := rule.RuleContext{SourceFile: sf}
				if withRefs {
					base.Refs = refs
				}
				ctx := base.
					WithFileCache(rule.NewFileCache()).
					WithReporter("react/jsx-no-undef", rule.SeverityError, func(d rule.RuleDiagnostic) {
						reported = append(reported, d.Message.Description)
					})
				runListenersOnFile(sf, JsxNoUndefRule.Run(ctx, nil))
				return reported
			}

			gotRefs := run(true)
			gotFallback := run(false)
			if fmt.Sprint(gotRefs) != fmt.Sprint(tc.want) {
				t.Errorf("with Refs: got %v, want %v", gotRefs, tc.want)
			}
			if fmt.Sprint(gotFallback) != fmt.Sprint(tc.want) {
				t.Errorf("nil-Refs fallback: got %v, want %v", gotFallback, tc.want)
			}
		})
	}
}
