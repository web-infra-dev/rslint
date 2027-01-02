package prefer_export_from_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_export_from"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferExportFromExtras(t *testing.T) {
	root := fixtures.GetRootDir()
	const (
		verbatimConfig             = "tsconfig.verbatim.json"
		reactJSXConfig             = "tsconfig.react-jsx.json"
		reactJSXDevConfig          = "tsconfig.react-jsxdev.json"
		preserveImportSourceConfig = "tsconfig.preserve-import-source.json"
		reactJSXStaleFactoryConfig = "tsconfig.react-jsx-stale-factory.json"
		reactClassicConfig         = "tsconfig.react.json"
		unusedConfig               = "tsconfig.no-unused.json"
		isolatedConfig             = "tsconfig.isolated.json"
		enumCopy                   = "import {React, Frag, Choice} from './ui';\nimport './after.js';\nexport {Frag};\nexport function view(React: unknown) { return <box />; }\nexport enum Copy { A = Choice.A }"
	)
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, isolatedConfig):             `{"compilerOptions":{"module":"esnext","jsx":"preserve","isolatedModules":true,"target":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, unusedConfig):               `{"compilerOptions":{"module":"esnext","jsx":"preserve","noUnusedLocals":true,"target":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, verbatimConfig):             `{"compilerOptions":{"module":"esnext","jsx":"preserve","verbatimModuleSyntax":true}}`,
		tspath.ResolvePath(root.Dir, reactJSXConfig):             `{"compilerOptions":{"jsx":"react-jsx","target":"esnext","module":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, reactJSXDevConfig):          `{"compilerOptions":{"jsx":"react-jsxdev","target":"esnext","module":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, preserveImportSourceConfig): `{"compilerOptions":{"jsx":"preserve","jsxImportSource":"preact","target":"esnext","module":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, reactJSXStaleFactoryConfig): `{"compilerOptions":{"jsx":"react-jsx","jsxFactory":"h","jsxFragmentFactory":"Fragment","target":"esnext","module":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, reactClassicConfig):         `{"compilerOptions":{"jsx":"react","target":"esnext","module":"esnext","noLib":true}}`,
		tspath.ResolvePath(root.Dir, "barrel-factory.ts"):        "export const React = { createElement() {} };",
		tspath.ResolvePath(root.Dir, "barrel.ts"):                "export type * from './barrel-factory'; export const Frag = 0;",
		tspath.ResolvePath(root.Dir, "plain-runtime.ts"):         "export const React = {}; export interface Props {}",
		tspath.ResolvePath(root.Dir, "ui.ts"): `export function h() {}
export const Frag = 0;
export enum Choice { A }
export const enum InlineChoice { A }
export namespace React { export namespace JSX { export interface IntrinsicElements { box: {} } } }`,
		tspath.ResolvePath(root.Dir, "jsx-factory.ts"): `export default 1;
export function createElement(_tag: unknown, _props: unknown) { return null; }
export namespace JSX {
  export interface IntrinsicElements {
    box: {};
  }
}
`,
	})
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &prefer_export_from.PreferExportFromRule,
		[]rule_tester.ValidTestCase{
			{Code: `import {value} from 'm';
export {value as forwarded} from 'other';
export const cast = value as unknown;
export const nonNull = value!;
export const optional = value?.field;
export const computed = value['field'];
export const a = value, b = value;`},
			{Code: "import {value} from 'm';\nexport = value;"},
			{Code: "import {value} from 'm';\nexport const alias = value;\nexport {alias as another};"},
			{Code: "import {foo} from 'm';\n/***/\nexport const alias = foo;", FileName: "case.js"},
			{
				Code: "import Widget from 'm';\nconst element = <Widget />;\nexport {Widget};",
				Tsx:  true, Options: map[string]any{"checkUsedVariables": false},
			},
			{
				// The exported alias itself is the JSX factory.
				Code: "import {factory} from 'm';\nexport const React = factory;\nconst element = <div />;",
				Tsx:  true,
			},
			{
				// `@jsxRuntime classic` overrides `react-jsx`, so React is still used by JSX.
				Code:     "/** @jsxRuntime classic */\nimport React from 'react';\nexport const element = <div />;\nexport {React};",
				Tsx:      true,
				TSConfig: reactJSXConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Parameter default JSX evaluates outside body declarations, keeping `import React` alive.
				Code:     "import React from 'react';\nexport function f(a = <div />) { const React = {}; return [a, React]; }\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Switch discriminant JSX evaluates outside the switch body, keeping `import React` alive.
				Code:     "import React from 'react';\nswitch (<div />) { case 1: const React = {}; void React; break; }\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Class expression decorator JSX evaluates outside the class scope, keeping `import React` alive.
				Code:     "import React from 'react';\ndeclare function dec(x: unknown): ClassDecorator;\nexport const C = @dec(<div />) class React {};\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Computed method name JSX evaluates outside the method parameter scope, keeping `import React` alive.
				Code:     "import React from 'react';\nexport class C { [String(<div />)](React: unknown) { return React; } }\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Non-instantiated namespace does not shadow outer classic JSX factory.
				Code:     "import React from 'react';\nexport namespace N { namespace React { export type Foo = number; } export const el = <div />; export type U = React.Foo; }\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Ambient `declare const React` emits no local runtime binding, keeping `import React` alive.
				Code:     "import * as React from './factory.js';\ntype Factory = typeof React;\nexport namespace Example { declare const React: Factory; export const view = <div />; }\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// A downstream classic transform still needs the file's factory in scope.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport const view = <box />;\nexport {h};",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// settings.react pragma + fragment keep factory imports alive under preserve mode.
				Code:     "import {h, Fragment} from 'preact';\nexport const view = <><div /></>;\nexport {h, Fragment};",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"pragma": "h", "fragment": "Fragment"}},
				Options:  map[string]any{"checkUsedVariables": false},
			},
			{
				// Explicit tsconfig `jsx: "react"` wins over `settings.react.runtime: "automatic"`,
				// keeping the local `React` binding so tsc does not fail with TS2874.
				Code:     "import * as React from './jsx-factory.js';\nexport const view = <box />;\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Options:  map[string]any{"checkUsedVariables": false},
			},
			// Factory value and JSX type namespace need not refer to the same binding.
			{
				Code: "import type * as React from './jsx-factory.js';\nexport type {React};\nexport const view = <box />;",
				Tsx:  true, Options: map[string]any{"checkUsedVariables": false},
			},
			{
				Code: "import * as React from './jsx-factory.js';\nexport {React};\nexport function view(React: unknown) { return <box />; }",
				Tsx:  true, Options: map[string]any{"checkUsedVariables": false},
			},
			{
				// Under bare `jsx: "preserve"` + `settings.react.runtime: "automatic"`, an import
				// supplying `React.JSX` stays local so removing it cannot trigger TS7026.
				Code:     "import * as React from './jsx-factory.js';\nexport const view = <box />;\nexport {React};",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Options:  map[string]any{"checkUsedVariables": false},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				// The getter for h must be installed before the cyclic import.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nimport {read} from './observer';\nread();\nexport const view = <box />;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// CommonJS getter timing applies to JSX as well as TSX.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nimport {read} from './observer';\nread();\nexport const view = <box />;",
				FileName: "case.jsx",
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// TypeScript import-equals also loads the observer synchronously.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nimport observer = require('./observer');\nobserver();\nexport const view = <box />;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// A require call can observe the export before the end of the file.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nrequire('./observer');\nexport const view = <box />;",
				FileName: "case.jsx",
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// Direct eval can observe the CommonJS getter even without a second module.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport {h};\neval('exports.h');\nexport const view = <box />;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// A non-null assertion disappears before the require call.
				Code:     "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nrequire!('./observer');\nexport const view = <box />;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// Both aliases are assigned at their own statements, after the observer runs.
				Code:   "import {h} from './ui';\nrequire('./observer');\nexport const alias = h;",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("alias", 3, 1, 3, 24)},
			},
			{
				Code:   "import {h} from './ui';\nimport observer = require('./observer');\nobserver();\nexport default h;",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("default", 4, 1, 4, 18)},
			},
			{
				// Moving the default assignment before a second module is unsafe in CommonJS.
				Code:     "import defaultExport from './foo.js';\nexport {named} from './foo.js?query';\nexport default defaultExport;",
				FileName: "test.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 30)},
			},
			{
				// The reusable export can precede the observer even when the alias follows it.
				Code:   "import {h} from './ui';\nexport {Frag} from './ui';\nrequire('./observer');\nexport const alias = h;",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("alias", 4, 1, 4, 24)},
			},
			{
				// CommonJS emits require at the original statement's position.
				Code:   "export {type Choice} from './ui';\nimport './after.js';\nimport {h} from './ui';\nrun();\nexport {h};",
				Output: []string{"export {type Choice} from './ui';\nimport './after.js';\nexport {h} from './ui';\nrun();\n"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 5, 9, 5, 10)},
			},
			{
				// A cyclic CommonJS consumer must see h before the read.
				Code:   "export {Choice} from './ui';\nimport {read} from './observer';\nimport {h} from './ui';\nexport {h};\nread(h);",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 4, 9, 4, 10)},
			},
			{
				// Merging into the erased export would load ./ui before ./after.js,
				// even though the file factory keeps its import alive.
				Code:     "/** @jsx h */\nexport {type Choice} from './ui';\nimport './after.js';\nimport {h} from './ui';\nexport {h};\nexport const view = <box />;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 5, 9, 5, 10)},
			},
			{
				// An interface export can disappear without an explicit type modifier.
				// The remaining import also disappears, so appending is unsafe too.
				Code:   "export {Props} from './plain-runtime';\nimport './before.js';\nimport {React, type Props} from './plain-runtime';\nimport './after.js';\nexport {React};\nexport type P = Props;",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("React", 5, 9, 5, 14)},
			},
			{
				// The remaining type specifier cannot keep the first module request.
				Code:     "import {React, type Props} from './plain-runtime';\nimport './after.js';\nexport {React};\nexport type P = Props;\nexport const view = <box />;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				// Only the fragment reference keeps its alias in the emitted module.
				Code:     "/** @jsx h */\n/** @jsxFrag Frag */\nimport {h} from './ui';\nimport './after.js';\nexport {h};\nconst Frag = 0;\nexport const view = <></>;",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 5, 9, 5, 10)},
			},
			{
				// A typeof query cannot keep a fragment's additional factory at emit.
				Code:   "/** @jsx h */\n/** @jsxFrag Frag */\nimport {h} from './ui';\nexport {h};\nconst Frag = 0;\nexport const view = <></>;\nexport type H = typeof h;",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 4, 9, 4, 10)},
			},
			{
				// Inlining the enum member leaves no runtime read of UI after re-export.
				Code:   "/** @jsx UI.h */\n/** @jsxFrag Frag */\nimport * as UI from './ui';\nexport {UI};\nconst Frag = 0;\nexport const view = <></>;\nexport const value = UI.InlineChoice.A;",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("UI", 4, 9, 4, 11)},
			},
			{
				// A regular enum member does retain the local namespace import.
				Code:   "/** @jsx UI.h */\n/** @jsxFrag Frag */\nimport * as UI from './ui';\nexport {UI};\nconst Frag = 0;\nexport const view = <></>;\nexport const value = UI.Choice.A;",
				Tsx:    true,
				Output: []string{"/** @jsx UI.h */\n/** @jsxFrag Frag */\nimport * as UI from './ui';\n\nconst Frag = 0;\nexport const view = <></>;\nexport const value = UI.Choice.A;\nexport * as UI from './ui';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("UI", 4, 9, 4, 11)},
			},
			{
				// The local enum disappears, so the factory still needs the import.
				Code:   "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nexport function view() { const enum h { A } return <box n={h.A} />; }",
				Tsx:    true,
				Output: []string{"/** @jsx h */\nimport {h} from './ui';\n\nexport function view() { const enum h { A } return <box n={h.A} />; }\nexport {h} from './ui';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// A sibling const enum cannot keep the first module request in place.
				Code:   "import {React, Frag, InlineChoice} from './ui';\nimport './after.js';\nexport {Frag};\nexport function view(React: unknown) { return <box />; }\nexport const value = InlineChoice['A'];",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("Frag", 3, 9, 3, 13)},
			},
			{
				// In an enum initializer, even a regular enum member can lose its import.
				Code:   enumCopy,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("Frag", 3, 9, 3, 13)},
			},
			{
				// isolatedModules keeps the Choice import, preserving evaluation order.
				Code:     enumCopy,
				Tsx:      true,
				TSConfig: isolatedConfig,
				Output:   []string{"import {React,  Choice} from './ui';\nimport './after.js';\n\nexport function view(React: unknown) { return <box />; }\nexport enum Copy { A = Choice.A }\nexport {Frag} from './ui';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Frag", 3, 9, 3, 13)},
			},
			{
				// JSX can resolve React through a type-only export without keeping its import.
				Code:   "import {React, Frag} from './barrel';\nimport './after.js';\nexport {Frag};\nexport const view = <box />;\ndeclare global { namespace JSX { interface IntrinsicElements { box: {} } } }",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("Frag", 3, 9, 3, 13)},
			},
			{
				// The surviving namespace sibling can vanish during emit.
				Code:   "import other, * as React from './jsx-factory.js';\nimport './after.js';\nexport {other};\nexport function view(React: unknown) { return <box />; }",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("other", 3, 9, 3, 14)},
			},
			{
				Code: "import type {React} from './ui';\nexport type {React};\nexport const view = <box />;",
				Tsx:  true, TSConfig: verbatimConfig,
				Output: []string{"import type {React} from './ui';\n\nexport const view = <box />;\nexport type {React} from './ui';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("React", 2, 14, 2, 19)},
			},
			{
				// Direct eval observes the original value even though JSX uses only its namespace.
				Code:   "import * as React from './jsx-factory.js';\nexport {React};\neval('React.createElement');\nexport function view(React: unknown) { return <box />; }",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("React", 2, 9, 2, 14)},
			},
			{
				// Elision would move the first runtime request past ./after.js.
				Code:   "import * as React from './jsx-factory.js';\nimport './after.js';\nexport {React};\nexport function view(React: unknown) { return <box />; }",
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				// The checker credits the local ambient h, but emitted code sees the import.
				Code: "/** @jsx h */\nimport {h} from './ui';\nexport {h};\nexport namespace N { declare const h: unknown; export const view = <box />; }",
				Tsx:  true, TSConfig: unusedConfig,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// Preserved JSX does not count an enum as a value reference.
				Code: "/** @jsx h */\nimport {Choice as h} from './ui';\nexport {h};\nexport const view = <box />;",
				Tsx:  true, TSConfig: unusedConfig,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				Code:     "/** @jsx h */\n/** @jsxFrag Frag */\nimport {h, Frag} from './ui';\nexport const view = <></>;\nexport {Frag};",
				Tsx:      true,
				TSConfig: unusedConfig,
				Output:   []string{"/** @jsx h */\n/** @jsxFrag Frag */\nimport {h, Frag} from './ui';\nexport const view = <></>;\n\nexport {Frag} from './ui';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Frag", 5, 9, 5, 13)},
			},
			{
				// A real factory read counts for noUnusedLocals.
				Code:     "import * as React from './jsx-factory.js';\nexport {React};\nexport const view = <box />;",
				Tsx:      true,
				TSConfig: unusedConfig,
				Output:   []string{"import * as React from './jsx-factory.js';\n\nexport const view = <box />;\nexport * as React from './jsx-factory.js';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 2, 9, 2, 14)},
			},
			{
				// The parameter shadows the value. The namespace alone cannot
				// satisfy noUnusedLocals after removing the explicit reference.
				Code:     "import * as React from './jsx-factory.js';\nexport {React};\nexport function view(React: unknown) { return <box />; }",
				Tsx:      true,
				TSConfig: unusedConfig,
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 2, 9, 2, 14)},
			},
			{
				// The shadowed parameter does not keep the import alive.
				Code:    "import {value} from 'm';\nfunction read(value) { return value; }\nexport {value};",
				Options: map[string]any{"checkUsedVariables": false},
				Output:  []string{"\nfunction read(value) { return value; }\n\nexport {value} from 'm';"},
				Errors:  []rule_tester.InvalidTestCaseError{reexportError("value", 3, 9, 3, 14)},
			},
			{
				Code:    "import {foo, bar} from 'm';\nuse(foo);\nexport {foo};",
				Options: map[string]any{},
				Output:  []string{"import {foo, bar} from 'm';\nuse(foo);\n\nexport {foo} from 'm';"},
				Errors:  []rule_tester.InvalidTestCaseError{reexportError("foo", 3, 9, 3, 12)},
			},
			{
				Code:    "import React from 'react';\nconst element = <div />;\nexport {React};",
				Tsx:     true,
				Options: map[string]any{"checkUsedVariables": true},
				Output:  []string{"import React from 'react';\nconst element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:  []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				// settings.react.runtime: "automatic" applies under bare preserve mode when
				// the import does not supply a `JSX` type namespace.
				Code:     "import React from 'react';\nconst element = <div />;\nexport {React};",
				Tsx:      true,
				Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"\nconst element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				// Explicit tsconfig `jsx: "react-jsx"` wins over `settings.react.runtime: "classic"`.
				Code:     "import {h} from 'preact';\nexport const view = <div />;\nexport {h};",
				Tsx:      true,
				TSConfig: reactJSXConfig,
				Settings: map[string]any{"react": map[string]any{"runtime": "classic", "pragma": "h"}},
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"\nexport const view = <div />;\n\nexport {h} from 'preact';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("h", 3, 9, 3, 10)},
			},
			{
				// Automatic JSX (`react-jsx`) in TSX does not consume React, so the import is removed.
				Code:     "import React from 'react';\nexport const element = <div />;\nexport {React};",
				Tsx:      true,
				TSConfig: reactJSXConfig,
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"\nexport const element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				Code:     "import React from 'react';\nexport const element = <div />;\nexport {React};",
				Tsx:      true,
				TSConfig: reactJSXConfig,
				Options:  map[string]any{"checkUsedVariables": true},
				Output:   []string{"\nexport const element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				Code:     "import React from 'react';\nexport const element = <div />;\nexport {React};",
				Tsx:      true,
				TSConfig: reactJSXDevConfig,
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"\nexport const element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				Code:     "import React from 'react';\nexport const element = <div />;\nexport {React};",
				Tsx:      true,
				TSConfig: preserveImportSourceConfig,
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"\nexport const element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				// Per-file `@jsxRuntime automatic` and `@jsxImportSource` remove React even under classic `jsx: "react"`.
				Code:     "/** @jsxRuntime automatic */\nimport React from 'react';\nexport const element = <></>;\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"/** @jsxRuntime automatic */\n\nexport const element = <></>;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 4, 9, 4, 14)},
			},
			{
				Code:     "/** @jsxImportSource preact */\nimport React from 'react';\nexport const element = <div />;\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": false},
				Output:   []string{"/** @jsxImportSource preact */\n\nexport const element = <div />;\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 4, 9, 4, 14)},
			},
			{
				// `react-jsx` ignores stale `jsxFactory` and `jsxFragmentFactory` for both elements and fragments.
				Code:     "import {h, Fragment} from 'preact';\nexport const element = <><div /></>;\nexport {h, Fragment};",
				Tsx:      true,
				TSConfig: reactJSXStaleFactoryConfig,
				Options:  map[string]any{"checkUsedVariables": false},
				Output: []string{
					"import { Fragment} from 'preact';\nexport const element = <><div /></>;\nexport { Fragment};\nexport {h} from 'preact';",
					"\nexport const element = <><div /></>;\n\nexport {h, Fragment} from 'preact';",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					reexportError("h", 3, 9, 3, 10),
					reexportError("Fragment", 3, 12, 3, 20),
				},
			},
			{
				// Parameter default in classic mode keeps `import React` in place when checkUsedVariables is true.
				Code:     "import React from 'react';\nexport function f(a = <div />) { const React = {}; return [a, React]; }\nexport {React};",
				Tsx:      true,
				TSConfig: reactClassicConfig,
				Options:  map[string]any{"checkUsedVariables": true},
				Output:   []string{"import React from 'react';\nexport function f(a = <div />) { const React = {}; return [a, React]; }\n\nexport {default as React} from 'react';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("React", 3, 9, 3, 14)},
			},
			{
				Code: `import React from 'react';
function render(React: unknown) { return <div />; }
const element = <div />;
export {React};`,
				Tsx: true,
				Output: []string{`import React from 'react';
function render(React: unknown) { return <div />; }
const element = <div />;

export {default as React} from 'react';`},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("React", 4, 9, 4, 14)},
			},
			{
				Code: `/** @jsx h */
/** @jsxFrag Fragment */
import {h, Fragment} from 'm';
const element = <>hello</>;
export {h, Fragment};`,
				FileName: "case.jsx",
				Output: []string{`/** @jsx h */
/** @jsxFrag Fragment */
import {h, Fragment} from 'm';
const element = <>hello</>;
export { Fragment};
export {h} from 'm';`, `/** @jsx h */
/** @jsxFrag Fragment */
import {h, Fragment} from 'm';
const element = <>hello</>;

export {h, Fragment} from 'm';`},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("h", 5, 9, 5, 10), reexportError("Fragment", 5, 12, 5, 20)},
			},
			{
				Code:   "import type {Foo} from 'm';\ntype Current = Foo;\nexport type {Foo};",
				Output: []string{"import type {Foo} from 'm';\ntype Current = Foo;\n\nexport {type Foo} from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("Foo", 3, 14, 3, 17)},
			},
			{
				// JavaScript import referenced only by JSDoc keeps the local export (diagnostic only, no automatic edit).
				Code:     "import {Foo} from 'm';\n/** @type {typeof Foo} */\nlet current;\nexport {Foo};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 4, 9, 4, 12)},
			},
			{
				Code:     "import {type Foo} from 'm';\nexport type {Foo};\nexport type {Other} from 'm';",
				TSConfig: verbatimConfig,
				Output:   []string{"import {type Foo} from 'm';\n\nexport type {Other, Foo} from 'm';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 2, 14, 2, 17)},
			},
			{
				Code:   "import {value} from 'm';\nexport {\n  value\n    as \"😀 alias\",\n};",
				Output: []string{"\n\nexport {value as \"😀 alias\"} from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError(`"😀 alias"`, 3, 3, 4, 18)},
			},
			{
				Code:   "import * as ns from 'm';\nexport {ns as \"default\"};",
				Output: []string{"\n\nexport * as \"default\" from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError(`"default"`, 2, 9, 2, 24)},
			},
			{
				Code:   "import {value} from 'm';\u2028export {value};",
				Output: []string{"\u2028\u2028export {value} from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("value", 2, 9, 2, 14)},
			},
			{
				// Keep a syntactically valid default import after removing the namespace.
				Code:   "import main, * as ns from 'm';\nexport {ns};\nuse(main);",
				Output: []string{"import main from 'm';\n\nuse(main);\nexport * as ns from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("ns", 2, 9, 2, 11)},
			},
			{
				// Equal attribute sets can be merged in either source order.
				Code: `import {foo} from 'm' with { type: 'unknown', mode: 'a' };
export {foo};
export {bar} from 'm' with { mode: 'a', type: 'unknown' };`,
				Output: []string{"\n\nexport {bar, foo} from 'm' with { mode: 'a', type: 'unknown' };"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("foo", 2, 9, 2, 12)},
			},
			{
				// Moving or merging this request would load the consumer first.
				Code: `import {value} from './setup.js';
import './consumer.js';
export {value};
export {other} from './setup.js';`,
				Output: []string{`export {value} from './setup.js';
import './consumer.js';

export {other} from './setup.js';`},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("value", 3, 9, 3, 14)},
			},
			{
				Code:   "import {value} from 'm';\n(eval)('console.log(value)');\nexport {value};",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("value", 3, 9, 3, 14)},
			},
			{
				// Optional eval is indirect and cannot access local bindings.
				Code:   "import {value} from 'm';\neval?.('0');\nexport {value};",
				Output: []string{"\neval?.('0');\n\nexport {value} from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{reexportError("value", 3, 9, 3, 14)},
			},
			{
				// Moving this re-export to EOF would take it out of the module.
				Code:   `declare module "ambient" { import {foo} from "m"; export {foo}; }`,
				Errors: []rule_tester.InvalidTestCaseError{reexportError("foo", 1, 59, 1, 62)},
			},
			{
				// A direct export would evaluate the dependency eagerly.
				Code:   "import defer * as ns from 'm';\nexport {ns};",
				Errors: []rule_tester.InvalidTestCaseError{reexportError("ns", 2, 9, 2, 11)},
			},
			{
				// Merged @typedef on a sibling must not suppress re-exporting another specifier.
				Code:     "import {Foo, Bar} from 'm';\n/** @typedef {string} Foo */\nexport {Bar};",
				FileName: "case.js",
				Output:   []string{"import {Foo, } from 'm';\n/** @typedef {string} Foo */\n\nexport {Bar} from 'm';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Bar", 3, 9, 3, 12)},
			},
			{
				// Local @typedef before import satisfies type-only @type {Foo}, so the import can be removed.
				Code:     "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** @type {Foo} */\nlet x;\nexport {Foo};",
				FileName: "case.js",
				Output:   []string{"/** @typedef {string} Foo */\n\n/** @type {Foo} */\nlet x;\n\nexport {Foo} from 'm';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 5, 9, 5, 12)},
			},
			{
				// Local @typedef before import does NOT satisfy value reference `typeof Foo`: withhold autofix.
				Code:     "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** @type {typeof Foo} */\nlet x;\nexport {Foo};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 5, 9, 5, 12)},
			},
			{
				// Local @typedef before import does NOT satisfy namespace root `Foo.Item`: withhold autofix.
				Code:     "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** @type {Foo.Item} */\nlet x;\nexport {Foo};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 5, 9, 5, 12)},
			},
			{
				// Local @template shadows type-only @param {Foo}, so the import can be removed.
				Code:     "import {Foo} from 'm';\n/** @template Foo @param {Foo} x */\nfunction f(x) { return x; }\nexport {Foo};",
				FileName: "case.js",
				Output:   []string{"\n/** @template Foo @param {Foo} x */\nfunction f(x) { return x; }\n\nexport {Foo} from 'm';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 4, 9, 4, 12)},
			},
			{
				// Local @template does NOT shadow value reference `typeof Foo`: withhold autofix.
				Code:     "import {Foo} from 'm';\n/** @template Foo @param {typeof Foo} x */\nfunction f(x) { return x; }\nexport {Foo};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 4, 9, 4, 12)},
			},
			{
				// Rewriting `export const alias = Foo` always removes local `alias`; withhold autofix when JSDoc references `alias`.
				Code:     "import {Foo} from 'm';\nexport const alias = Foo;\n/** @type {typeof alias} */\nlet x;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("alias", 2, 1, 2, 26)},
			},
			{
				// When `Foo` itself is otherwise only kept alive by JSDoc, withhold autofix on `export const alias = Foo`.
				Code:     "import {Foo} from 'm';\nexport const alias = Foo;\n/** @type {typeof Foo} */\nlet x;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("alias", 2, 1, 2, 26)},
			},
			{
				// checkUsedVariables: false preserves ESTree diagnostics; unrelated sibling Bar still suggests removing Bar while keeping Foo.
				Code:     "import {Foo, Bar} from 'm';\n/** @type {Foo} */\nlet x;\nexport {Bar};",
				FileName: "case.js",
				Options:  map[string]any{"checkUsedVariables": false},
				Errors: []rule_tester.InvalidTestCaseError{
					reexportError("Bar", 4, 9, 4, 12, "import {Foo, } from 'm';\n/** @type {Foo} */\nlet x;\n\nexport {Bar} from 'm';"),
				},
			},
			{
				// checkUsedVariables: false on a JSDoc-referenced import reports without an automatic edit (avoids duplicating 'm' or TS6133).
				Code:     "import {Foo} from 'm';\n/** @type {Foo} */\nlet x;\nexport {Foo};",
				FileName: "case.js",
				Options:  map[string]any{"checkUsedVariables": false},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 4, 9, 4, 12)},
			},
			{
				// JSDoc @type on reassignment to an existing property must not introduce TS6133.
				Code:     "import {Model} from './model.js';\nexport const state = { current: null };\n/** @type {Model | null} */\nstate.current = null;\nexport {Model};",
				FileName: "case.js",
				Options:  map[string]any{"checkUsedVariables": false},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Model", 5, 9, 5, 14)},
			},
			{
				// Unattached @extends, attached @extends, {@link}, and bare @see withhold autofix when the import has no other runtime use.
				Code:     "import {Foo, Arg} from 'm';\n/** @extends {Foo<Arg>} */\nexport class Sub extends (Foo) {}\nexport {Arg};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Arg", 4, 9, 4, 12)},
			},
			{
				Code:     "import {Foo, Arg} from 'm';\n/** @extends {Foo<Arg>} */\nexport class Sub extends Foo {}\nexport {Arg};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Arg", 4, 9, 4, 12)},
			},
			{
				Code:     "import {Foo} from 'm';\n/** See {@link Foo} */\nexport const x = 1;\nexport {Foo};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 4, 9, 4, 12)},
			},
			{
				Code:     "import {Foo} from 'm';\n/** @see Foo */\nexport const x = 1;\nexport {Foo};",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 4, 9, 4, 12)},
			},
			{
				// Runtime usage already keeps the import read, so JSDoc references do not block rewriting the export.
				Code:     "import {Foo} from 'm';\n/** @see Foo */\nexport const version = 1;\nuse(Foo);\nexport {Foo};",
				FileName: "case.js",
				Output:   []string{"import {Foo} from 'm';\n/** @see Foo */\nexport const version = 1;\nuse(Foo);\n\nexport {Foo} from 'm';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("Foo", 5, 9, 5, 12)},
			},
			{
				// Bare @see on one specifier withholds only that specifier's fix; sibling specifiers still autofix.
				Code:     "import {Foo, Other} from 'm';\n/** @see Foo */\nexport const version = 1;\nexport {Foo, Other};",
				FileName: "case.js",
				Output:   []string{"import {Foo, } from 'm';\n/** @see Foo */\nexport const version = 1;\nexport {Foo, };\nexport {Other} from 'm';"},
				Errors: []rule_tester.InvalidTestCaseError{
					reexportError("Foo", 4, 9, 4, 12),
					reexportError("Other", 4, 14, 4, 19),
				},
			},
			{
				// Leading @type / @satisfies on `export default` is reparsed onto ExportAssignment: removing it drops the annotation and can cause TS6133.
				Code:     "import {Foo} from 'm';\n/** @type {typeof Foo} */\nexport default Foo;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				Code:     "import {Foo} from 'm';\n/** @type {Foo} */\nexport default Foo;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				Code:     "import {Foo} from 'm';\n/** @satisfies {Foo} */\nexport default Foo;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				Code:     "import {Foo} from 'm';\n/** @satisfies {any} */\nexport default Foo;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				Code:     "import {Foo} from 'm';\n/** @type {number} */\nexport default Foo;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				// Plain prose JSDoc on `export default` has no reparsed type/satisfies annotation and still autofixes.
				Code:     "import {Foo} from 'm';\n/** Default export docs. */\nexport default Foo;",
				FileName: "case.js",
				Output:   []string{"\n/** Default export docs. */\n\nexport {Foo as default} from 'm';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				// Standalone @typedef referencing Foo withholds autofix on `export default Foo`.
				Code:     "import {Foo} from 'm';\n/** @typedef {Foo} Alias */\nexport default Foo;",
				FileName: "case.js",
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("default", 3, 1, 3, 20)},
			},
			{
				// Removing `export {a}` after postfix `++` keeps `;` so a following `+c` does not merge.
				Code:     "import {a} from './a.js';\nb++\nexport {a}\n+c",
				FileName: "case.js",
				Output:   []string{"\nb++\n;\n+c\nexport {a} from './a.js';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("a", 3, 9, 3, 10)},
			},
			{
				// Removing `export {a}` after `as { ... }` keeps `;` so a following regex does not merge.
				Code:     "import {a} from './a.js';\nx as { a: number }\nexport {a}\n/re/.test(s)",
				FileName: "case.ts",
				Output:   []string{"\nx as { a: number }\n;\n/re/.test(s)\nexport {a} from './a.js';"},
				Errors:   []rule_tester.InvalidTestCaseError{reexportError("a", 3, 9, 3, 10)},
			},
		})
}

func TestPreferExportFromEditDemand(t *testing.T) {
	for _, test := range []struct {
		name, code, output string
		options            any
		edit               rule.EditDemand
	}{
		{
			name:   "autofix",
			code:   "import {value} from 'm';\nexport {value};",
			output: "\n\nexport {value} from 'm';",
			edit:   rule.EditDemandAutofix,
		},
		{
			name:    "suggestion",
			code:    "import {unused, value} from 'm';\nexport {value};",
			output:  "import {unused, } from 'm';\n\nexport {value} from 'm';",
			options: map[string]any{"checkUsedVariables": false},
			edit:    rule.EditDemandSuggestion,
		},
		{
			name: "comment",
			code: "import {value} from 'm';\nexport {/* keep */ value};",
		},
		{
			name: "direct eval keeps diagnostic without edits",
			code: "import {value} from 'm';\nexport {value};\neval('value');",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
			compilerProgram, sourceFile, err := helper.CreateTestProgram(test.code, "edit-demand.ts", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			lintRule := &prefer_export_from.PreferExportFromRule
			options := rule_tester.ResolveTestCaseOptions(t, lintRule, test.options)
			var baseline rule.RuleDiagnostic
			var selectedEdits []rule.RuleFix
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var diagnostics []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: program.NewFromCompiler(compilerProgram), File: sourceFile.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name: lintRule.Name, Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners { return lintRule.Run(ctx, options) },
						}}
					},
					Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }},
				})
				if len(diagnostics) != 1 {
					t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(diagnostics))
				}
				diagnostic := diagnostics[0]
				wantFix := demand&test.edit&rule.EditDemandAutofix != 0
				wantSuggestion := demand&test.edit&rule.EditDemandSuggestion != 0
				if (diagnostic.FixesPtr != nil) != wantFix || (diagnostic.Suggestions != nil) != wantSuggestion {
					t.Fatalf("demand %d: unexpected edits: %+v", demand, diagnostic)
				}
				var edits []rule.RuleFix
				if wantFix {
					edits = diagnostic.Fixes()
				}
				if wantSuggestion {
					suggestions := *diagnostic.Suggestions
					if len(suggestions) != 1 || suggestions[0].Message.Id != "suggestion" ||
						suggestions[0].Message.Description != "Switch to `export…from`." {
						t.Fatalf("demand %d: unexpected suggestions: %+v", demand, suggestions)
					}
					edits = suggestions[0].Fixes()
				}
				if wantFix || wantSuggestion {
					if demand == rule.EditDemandAll && !reflect.DeepEqual(edits, selectedEdits) {
						t.Fatal("requesting all edits changed the result")
					}
					selectedEdits = append([]rule.RuleFix(nil), edits...)
					output, _, fixed := engine.ApplyRuleFixes(test.code, []rule.RuleSuggestion{{FixesArr: edits}})
					if !fixed || output != test.output {
						t.Fatalf("demand %d: got %q, want %q", demand, output, test.output)
					}
				}
				diagnostic.FixesPtr = nil
				diagnostic.Suggestions = nil
				if demand == rule.EditDemandNone {
					baseline = diagnostic
				} else if !reflect.DeepEqual(diagnostic, baseline) {
					t.Fatalf("demand %d changed the diagnostic", demand)
				}
			}
		})
	}

	// Verify detection-critical gates (hasAttachedJSDoc and jsxNodes) remain
	// active under EditDemandNone so EditDemandNone never creates false positives.
	for _, test := range []struct {
		name     string
		fileName string
		code     string
		options  any
	}{
		{
			name:     "attached jsdoc still suppresses diagnostic under EditDemandNone",
			fileName: "jsdoc.ts",
			code:     "import {foo} from 'm';\n/** docs */\nexport const alias = foo;",
		},
		{
			name:     "jsx factory usage still suppresses diagnostic under EditDemandNone",
			fileName: "jsx.tsx",
			code:     "import React from 'react';\nexport const view = <div />;\nexport {React};",
			options:  map[string]any{"checkUsedVariables": false},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
			compilerProgram, sourceFile, err := helper.CreateTestProgram(test.code, test.fileName, "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			lintRule := &prefer_export_from.PreferExportFromRule
			options := rule_tester.ResolveTestCaseOptions(t, lintRule, test.options)
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAll} {
				var diagnostics []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: program.NewFromCompiler(compilerProgram), File: sourceFile.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name: lintRule.Name, Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners { return lintRule.Run(ctx, options) },
						}}
					},
					Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }},
				})
				if len(diagnostics) != 0 {
					t.Fatalf("demand %d: got %d diagnostics, want 0: %+v", demand, len(diagnostics), diagnostics)
				}
			}
		})
	}
}

func TestPreferExportFromJSDocNoUnusedLocals(t *testing.T) {
	const tsconfig = `{
  "compilerOptions": {
    "allowJs": true,
    "checkJs": true,
    "noUnusedLocals": true,
    "strict": true,
    "target": "es2022",
    "module": "esnext",
    "moduleResolution": "bundler",
    "noLib": true
  },
  "include": ["**/*.js"]
}`
	const modelCode = "export class Model {}\nexport class Other {}\n"

	for _, tc := range []struct {
		name      string
		code      string
		options   any
		wantFixed bool
	}{
		{
			name:      "property reassignment @type with checkUsedVariables: false avoids TS6133",
			code:      "import { Model } from './model.js';\nexport const state = { current: null };\n/** @type {Model | null} */\nstate.current = null;\nexport { Model };\n",
			options:   map[string]any{"checkUsedVariables": false},
			wantFixed: false,
		},
		{
			name:      "existing class field reassignment @type avoids TS6133",
			code:      "import { Model } from './model.js';\nexport class C {\n  x = null;\n  constructor() {\n    /** @type {Model | null} */\n    this.x = null;\n  }\n}\nexport { Model };\n",
			wantFixed: false,
		},
		{
			name:      "bare @see withholds autofix without introducing TS6133",
			code:      "import { Model } from './model.js';\n/** @see Model */\nexport const version = 1;\nexport { Model };\n",
			wantFixed: false,
		},
		{
			name:      "@type on export default withholds autofix without introducing TS6133",
			code:      "import { Model } from './model.js';\n/** @type {typeof Model} */\nexport default Model;\n",
			wantFixed: false,
		},
		{
			name:      "@satisfies on export default withholds autofix without introducing TS6133",
			code:      "import { Model } from './model.js';\n/** @satisfies {typeof Model} */\nexport default Model;\n",
			wantFixed: false,
		},
		{
			name:      "@type on exported let withholds autofix when import has no other runtime use",
			code:      "import { Model } from './model.js';\n/** @type {typeof Model | null} */\nexport let current = null;\nexport { Model };\n",
			wantFixed: false,
		},
		{
			name:      "{@link} on export specifier withholds autofix without introducing TS6133",
			code:      "import { Model } from './model.js';\nconst x = 1;\nexport { /** See {@link Model} */ x };\nexport { Model };\n",
			wantFixed: false,
		},
		{
			name:      "bare @extends on class without extends withholds autofix without introducing TS6133",
			code:      "import { Model } from './model.js';\n/** @extends {Model} */\nexport class Sub {}\nexport { Model };\n",
			wantFixed: false,
		},
		{
			name:      "runtime usage keeps import read so bare @see does not block autofix",
			code:      "import { Model } from './model.js';\n/** @see Model */\nexport const instance = new Model();\nexport { Model };\n",
			wantFixed: true,
		},
		{
			name:      "bare @see on Model still autofixes sibling Other cleanly",
			code:      "import { Model, Other } from './model.js';\n/** @see Model */\nexport const version = 1;\nexport { Model, Other };\n",
			wantFixed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := "/virtual-prefer-export-from-tsgo"
			buildProg := func(src string) (*program.Program, []*ast.Diagnostic, *ast.SourceFile) {
				fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
					tspath.ResolvePath(rootDir, "tsconfig.json"): tsconfig,
					tspath.ResolvePath(rootDir, "model.js"):      modelCode,
					tspath.ResolvePath(rootDir, "case.js"):       src,
				})
				host := hostfs.CreateCompilerHost(rootDir, fs)
				raw, err := hostfs.CreateProgram(true, fs, rootDir, "tsconfig.json", host)
				if err != nil {
					t.Fatalf("CreateProgram: %v", err)
				}
				sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir, "case.js")))
				return program.NewFromCompiler(raw), raw.GetSemanticDiagnostics(context.Background(), sf), sf
			}

			prog, beforeDiags, sf := buildProg(tc.code)
			if len(beforeDiags) != 0 {
				t.Fatalf("original source failed tsgo: %v", beforeDiags)
			}

			lintRule := &prefer_export_from.PreferExportFromRule
			options := rule_tester.ResolveTestCaseOptions(t, lintRule, tc.options)
			var diagnostics []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program: prog,
				File:    sf.FileName().AsString(),
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     lintRule.Name,
						Severity: rule.SeverityError,
						Run:      func(ctx rule.RuleContext) rule.RuleListeners { return lintRule.Run(ctx, options) },
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAutofix,
					Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
				},
			})
			if len(diagnostics) == 0 {
				t.Fatal("expected at least one prefer-export-from diagnostic")
			}

			output, _, fixed := engine.ApplyRuleFixes(tc.code, diagnostics)
			if fixed != tc.wantFixed {
				t.Fatalf("fixed = %v, want %v; output:\n%s", fixed, tc.wantFixed, output)
			}

			_, afterDiags, _ := buildProg(output)
			if len(afterDiags) != 0 {
				t.Fatalf("tsgo failed after autofix (%d diagnostics):\noutput:\n%s\nfirst: TS%d %s",
					len(afterDiags), output, afterDiags[0].Code(), afterDiags[0].String())
			}
		})
	}
}

func TestPreferExportFromSyntaxOnlyReactSettings(t *testing.T) {
	// Without a tsconfig / TypeChecker (`parserOptions.project: false`),
	// `settings.react.runtime: "automatic"` still reports the re-export but
	// withholds autofixes that would remove a local import or `export const`
	// alias that an unseen classic/preserve tsconfig may still require for JSX
	// emit (`TS2874`) or its `JSX` type namespace (`TS7026`).
	for _, tc := range []struct {
		name      string
		code      string
		options   map[string]any
		usedAlias bool
		wantFixed bool
	}{
		{
			name:      "re-exported namespace import React withholds autofix",
			code:      "import * as React from './factory.js';\nexport { React };\nexport const view = <box />;\n",
			options:   map[string]any{"checkUsedVariables": false},
			wantFixed: false,
		},
		{
			name:      "exported const React alias with surviving import withholds autofix",
			code:      "import { runtime } from './factory.js';\nexport const React = runtime;\nvoid runtime;\nconst Box = () => null;\nexport const view = <Box />;\n",
			wantFixed: false,
		},
		{
			name:      "an unseen automatic runtime can ignore a file factory",
			code:      "/** @jsx h */\nimport {h} from './factory.js';\nexport {h};\nexport const view = <div />;\n",
			wantFixed: false,
		},
		{
			name:      "type-only namespace can supply a custom factory's JSX types",
			code:      "import type * as Local from './factory.js';\nexport type { Local };\nexport const view = <box />;\n",
			wantFixed: false,
		},
		{
			name:      "exported const matching @jsx is used by the file transform",
			usedAlias: true,
			code:      "/** @jsx h */\nimport { runtime } from './factory.js';\nexport const h = runtime;\nvoid runtime;\nexport const view = <div />;\n",
			wantFixed: false,
		},
		{
			name:      "exported const unrelated to explicit @jsx pragma still autofixes without fragments",
			code:      "/** @jsx h */\nimport { runtime } from './factory.js';\nexport const React = runtime;\nvoid runtime;\nexport const view = <div />;\n",
			wantFixed: true,
		},
		{
			name:      "exported const alias with shorthand fragment and unknown @jsxFrag withholds autofix",
			code:      "/** @jsx h */\nimport { runtime } from './factory.js';\nexport const Frag = runtime;\nvoid runtime;\nexport const view = <></>;\n",
			wantFixed: false,
		},
		{
			name:      "explicit @jsxRuntime automatic still autofixes exported const React alias",
			code:      "/** @jsxRuntime automatic */\nimport { runtime } from './factory.js';\nexport const React = runtime;\nvoid runtime;\nexport const view = <div />;\n",
			wantFixed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := "/virtual-prefer-export-from-syntax-only"
			fileName := tspath.ResolvePath(rootDir, "app.tsx")
			fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{fileName: tc.code})
			prog, err := program.NewFromRoots(program.RootOptions{
				RootFileNames:   []string{fileName},
				Host:            hostfs.CreateCompilerHost(rootDir, fs),
				CompilerOptions: program.SourceOnlyCompilerOptions(),
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatalf("NewFromRoots: %v", err)
			}

			lintRule := &prefer_export_from.PreferExportFromRule
			options := rule_tester.ResolveTestCaseOptions(t, lintRule, tc.options)
			var diagnostics []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program: prog,
				File:    fileName,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:        lintRule.Name,
						Severity:    rule.SeverityError,
						Environment: &rule.RuleEnvironment{Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}}},
						Run:         func(ctx rule.RuleContext) rule.RuleListeners { return lintRule.Run(ctx, options) },
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
				},
			})
			if tc.usedAlias {
				if len(diagnostics) != 0 {
					t.Fatalf("cannot re-export a locally used alias: %+v", diagnostics)
				}
				return
			}
			if len(diagnostics) != 1 {
				t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diagnostics), diagnostics)
			}
			gotFixed := len(diagnostics[0].Fixes()) > 0
			if gotFixed != tc.wantFixed {
				t.Fatalf("hasFixes = %v, want %v (fixes=%+v)", gotFixed, tc.wantFixed, diagnostics[0].Fixes())
			}
		})
	}
}
