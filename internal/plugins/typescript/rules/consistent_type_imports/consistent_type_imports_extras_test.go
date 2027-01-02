package consistent_type_imports

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// TestConsistentTypeImportsExtras locks in branches and edge shapes that the
// upstream test suite does not exercise. The upstream migration lives in
// consistent_type_imports_upstream_test.go; each case below names its branch or
// Dimension 4 shape.
func TestConsistentTypeImportsExtras(t *testing.T) {
	root := fixtures.GetRootDir()
	const (
		reactJSXDevConfig          = "tsconfig.react-jsxdev.json"
		preserveImportSourceConfig = "tsconfig.preserve-import-source.json"
		reactJSXStaleFactoryConfig = "tsconfig.react-jsx-stale-factory.json"
		reactNamespaceConfig       = "tsconfig.react-namespace.json"
		customFactoryNoFragConfig  = "tsconfig.custom-factory-no-frag.json"
		reactVerbatimConfig        = "tsconfig.react-verbatim.json"
	)
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, reactJSXDevConfig): `{
  "compilerOptions": { "jsx": "react-jsxdev", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, preserveImportSourceConfig): `{
  "compilerOptions": { "jsx": "preserve", "jsxImportSource": "preact", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactJSXStaleFactoryConfig): `{
  "compilerOptions": { "jsx": "react-jsx", "jsxFactory": "h", "jsxFragmentFactory": "Fragment", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactNamespaceConfig): `{
  "compilerOptions": { "jsx": "react", "reactNamespace": "CustomNS", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, customFactoryNoFragConfig): `{
  "compilerOptions": { "jsx": "react", "jsxFactory": "h", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactVerbatimConfig): `{
  "compilerOptions": { "jsx": "react", "verbatimModuleSyntax": true, "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, "jsx-factory.ts"): `export function createElement(_tag: unknown, _props: unknown) { return null; }
export namespace JSX {
  export interface IntrinsicElements {
    box: {};
  }
}
`,
	})
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &ConsistentTypeImportsRule, []rule_tester.ValidTestCase{
		// ---- Dimension 4: a parenthesized value reference stays a value use ----
		{Code: `import Foo from 'foo'; const value = (((Foo)));`},
		// ---- Dimension 4: element access in value position stays a value use ----
		{Code: `import * as Foo from 'foo'; Foo['run']();`},
		// ---- Non-FP: a computed type key's argument is a runtime value ----
		{Code: `import key from 'foo'; type T = { [key()]: string };`},
		// Locks in upstream ImportDeclaration arm 4: an unused binding does not become a type-only binding.
		{Code: `import { Unused, Value } from 'foo'; const value = Value;`},
		// ---- Real-user: typescript-eslint#7527 import attributes prevent an unsafe rewrite ----
		{Code: `import Type from 'foo' with { type: 'json' }; type T = Type;`},
		// ---- Real-user: typescript-eslint#2455 the classic JSX factory is an implicit value use ----
		{Code: `import React from 'react'; export const C: React.FC = () => <div />;`, FileName: "test.tsx"},
		// ---- Per-file `@jsxRuntime classic` overrides `react-jsx` so React stays a value import ----
		{
			Code:     "/** @jsxRuntime classic */\nimport React from 'react'; export const C: React.FC = () => <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react-jsx.json",
		},
		// ---- Per-file `@jsx` / `@jsxFrag` pragmas and classic compiler options mark factory/fragment as value imports ----
		{
			Code:     "/** @jsx h */\nimport { h } from './ui'; export type H = typeof h; export const view = <box />;",
			FileName: "test.tsx",
			Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
		},
		{
			Code:     "/** @jsx h */\nimport { h } from 'preact'; export const C: h.FC = () => <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "/** @jsx h */\n/** @jsxFrag Frag */\nimport { h, Frag } from 'preact'; export type T = Frag; export const C: h.FC = () => <></>;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import CustomNS from 'custom'; export type T = CustomNS.FC; export const el = <div />;",
			FileName: "test.tsx",
			TSConfig: reactNamespaceConfig,
		},
		{
			// Classic custom `jsxFactory: "h"` without `jsxFragmentFactory` emits `h(React.Fragment, null)`.
			Code:     "import React from 'react'; import { h } from 'preact'; export type T = React.FC; export const el = <></>;",
			FileName: "test.tsx",
			TSConfig: customFactoryNoFragConfig,
		},
		// ---- Classic JSX evaluation scopes escape method params, decorators, switch bodies, parameter defaults, and non-instantiated namespaces ----
		{
			Code:     "import React from 'react'; export type T = React.FC; export class C { [String(<div />)](React: unknown) { return React; } }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; declare function dec(x: unknown): ClassDecorator; export const C = @dec(<div />) class React {};",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; declare function dec(x: unknown): MethodDecorator; export class C { @dec(<div />) m(React: unknown) { return React; } }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; declare function dec(x: unknown): ParameterDecorator; export class C { m(@dec(<div />) React: unknown) { return React; } }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; export function f(a = <div />) { const React = {}; return [a, React]; }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; switch (<div />) { case 1: const React = {}; void React; break; }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; export namespace N { namespace React { export type Foo = number; } export const el = <div />; export type U = React.Foo; }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
		{
			// Ambient `declare const React` emits no local runtime binding; classic JSX still calls the outer import.
			Code: `import * as React from './factory.js';
type Factory = typeof React;
function X() { return null; }
export namespace Example {
  declare const React: Factory;
  export const view = <X />;
}`,
			FileName: "test.tsx",
			TSConfig: reactVerbatimConfig,
		},
		{
			Code:     "import * as React from './factory.js'; type Factory = typeof React; export namespace Example { declare function React(): Factory; export const view = <div />; }",
			FileName: "test.tsx",
			TSConfig: reactVerbatimConfig,
		},
		// ---- settings.react for JSX factories under bare preserve vs explicit tsconfig ----
		{
			Code:     "import { h, Fragment } from 'preact'; export type H = typeof h; export type F = typeof Fragment; export const el = <><div /></>;",
			FileName: "test.tsx",
			Settings: map[string]any{"react": map[string]any{"pragma": "h", "fragment": "Fragment"}},
		},
		{
			// Explicit tsconfig `jsx: "react"` wins over `settings.react.runtime: "automatic"`,
			// keeping `React` as a value import so tsc does not fail with TS1361.
			Code:     "import * as React from './jsx-factory.js';\nexport type Factory = typeof React;\nexport const view = <box />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
			Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
		},
		{
			// JSX inside an erasable interface computed property key still uses classic React factory.
			Code:     "import React from 'react';\ndeclare function k(x: unknown): symbol;\nexport type T = React.FC;\nexport interface I { [k(<div />)]: number; }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
		},
	}, []rule_tester.InvalidTestCase{
		// ---- ECMAScript trim: a BOM between the default binding and comma is whitespace ----
		{
			Code: "import Def\uFEFF, { A } from 'foo'; A(); type T = Def;",
			Output: []string{`import type Def from 'foo';
import { A } from 'foo'; A(); type T = Def;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		// ---- Empty import attributes do not block safe type-only rewrites ----
		{
			Code:   `import Foo from 'foo' with {}; type T = Foo;`,
			Output: []string{`import type Foo from 'foo' with {}; type T = Foo;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:   `import * as N from 'foo' with {}; type T = N.Foo;`,
			Output: []string{`import type * as N from 'foo' with {}; type T = N.Foo;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:   `import { A } from 'foo' with {}; type T = A;`,
			Output: []string{`import type { A } from 'foo' with {}; type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// ---- Deliberate divergence: emit a valid inline fix despite an earlier default-only value import ----
		{
			Code: `import Def from 'foo';
import Def2, { B } from 'foo';
const a = Def;
const b = Def2;
type T = B;`,
			Options: map[string]interface{}{"fixStyle": "inline-type-imports"},
			Output: []string{`import Def from 'foo';
import Def2, { type B } from 'foo';
const a = Def;
const b = Def2;
type T = B;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 2, Column: 1}},
		},
		// ---- Dimension 4: nested qualified type name ----
		{
			Code:   `import Foo from 'foo'; type T = Foo.Bar.Baz;`,
			Output: []string{`import type Foo from 'foo'; type T = Foo.Bar.Baz;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// Locks in upstream fixToTypeImportDeclaration() namespace arm: split a type namespace from a value default.
		{
			Code: `import Value, * as Type from 'foo'; Value(); type T = Type.Foo;`,
			Output: []string{`import type * as Type from 'foo';
import Value from 'foo'; Value(); type T = Type.Foo;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		// Locks in upstream fixRemoveTypeSpecifierFromImportDeclaration(): preserve a following comment.
		{
			Code:    `import type /* keep */ Foo from 'foo'; type T = Foo;`,
			Options: map[string]interface{}{"prefer": "no-type-imports"},
			Output:  []string{`import /* keep */ Foo from 'foo'; type T = Foo;`},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "avoidImportType", Line: 1, Column: 1}},
		},
		// Locks in upstream fixRemoveTypeSpecifierFromImportSpecifier(): preserve a following comment.
		{
			Code:    `import { type /* keep */ Foo } from 'foo'; type T = Foo;`,
			Options: map[string]interface{}{"prefer": "no-type-imports"},
			Output:  []string{`import { /* keep */ Foo } from 'foo'; type T = Foo;`},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "avoidImportType", Line: 1, Column: 10}},
		},
		// An implicit JSX factory reference resolves in the JSX site's lexical scope.
		{
			Code:     `import React from 'react'; type T = React.FC; function f(React: unknown) { return <div />; }`,
			FileName: "test.tsx",
			Output:   []string{`import type React from 'react'; type T = React.FC; function f(React: unknown) { return <div />; }`},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// The fragment path obeys the same lexical shadowing rule.
		{
			Code:     `import React from 'react'; type T = React.FC; function f(React: unknown) { return <>x</>; }`,
			FileName: "test.tsx",
			Output:   []string{`import type React from 'react'; type T = React.FC; function f(React: unknown) { return <>x</>; }`},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// A tsconfig-defined factory also resolves at the individual JSX site.
		{
			Code:     `import * as preact from 'preact'; type T = preact.JSX.Element; function f(preact: unknown) { return <div />; }`,
			FileName: "test.tsx",
			TSConfig: "tsconfig.block-scoped-var-jsx.json",
			Output:   []string{`import type * as preact from 'preact'; type T = preact.JSX.Element; function f(preact: unknown) { return <div />; }`},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// ---- Automatic JSX runtimes do not mark React (or stale factories) as runtime values ----
		{
			Code:     "import React from 'react';\nexport type T = React.Component;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react-jsx.json",
			Output:   []string{"import type React from 'react';\nexport type T = React.Component;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:     "import React from 'react';\nexport type T = React.Component;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: reactJSXDevConfig,
			Output:   []string{"import type React from 'react';\nexport type T = React.Component;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:     "import React from 'react';\nexport type T = React.Component;\nexport const el = <></>;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react-jsx.json",
			Output:   []string{"import type React from 'react';\nexport type T = React.Component;\nexport const el = <></>;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:     "import React, { useCallback } from 'react';\nexport type T = React.Component;\nuseCallback(() => {}, []);\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react-jsx.json",
			Output:   []string{"import type React from 'react';\nimport { useCallback } from 'react';\nexport type T = React.Component;\nuseCallback(() => {}, []);\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code:     "import React from 'react';\nexport type T = React.Component;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: preserveImportSourceConfig,
			Output:   []string{"import type React from 'react';\nexport type T = React.Component;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:     "/** @jsxRuntime automatic */\nimport React from 'react';\nexport type T = React.Component;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
			Output:   []string{"/** @jsxRuntime automatic */\nimport type React from 'react';\nexport type T = React.Component;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 2, Column: 1}},
		},
		{
			Code:     "/** @jsxImportSource preact */\nimport React from 'react';\nexport type T = React.Component;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
			Output:   []string{"/** @jsxImportSource preact */\nimport type React from 'react';\nexport type T = React.Component;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 2, Column: 1}},
		},
		{
			Code:     "import { h, Fragment } from 'preact';\nexport type T = h.FC;\nexport type F = Fragment;\nexport const el = <><div /></>;",
			FileName: "test.tsx",
			TSConfig: reactJSXStaleFactoryConfig,
			Output:   []string{"import type { h, Fragment } from 'preact';\nexport type T = h.FC;\nexport type F = Fragment;\nexport const el = <><div /></>;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// ---- Shadowing inside namespace blocks and class static blocks ----
		{
			Code:     "import React from 'react'; export type T = React.FC; export namespace N { const React = {}; export const el = <div />; void React; }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
			Output:   []string{"import type React from 'react'; export type T = React.FC; export namespace N { const React = {}; export const el = <div />; void React; }"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:     "import React from 'react'; export type T = React.FC; export class C { static { const React = {}; void (<div />); void React; } }",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react.json",
			Output:   []string{"import type React from 'react'; export type T = React.FC; export class C { static { const React = {}; void (<div />); void React; } }"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// ---- settings.react.runtime: "automatic" under bare preserve JSX ----
		// Under `jsx: "preserve"`, converting to `import type` still preserves the
		// `React.JSX` type namespace for TypeScript while matching the automatic bundler.
		{
			Code:     "import * as React from './jsx-factory.js';\nexport type Factory = typeof React;\nexport const view = <box />;",
			FileName: "test.tsx",
			Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
			Output:   []string{"import type * as React from './jsx-factory.js';\nexport type Factory = typeof React;\nexport const view = <box />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			// Explicit tsconfig `jsx: "react-jsx"` wins over `settings.react.runtime: "classic"`.
			Code:     "import { h } from 'preact';\nexport type H = typeof h;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react-jsx.json",
			Settings: map[string]any{"react": map[string]any{"runtime": "classic", "pragma": "h"}},
			Output:   []string{"import type { h } from 'preact';\nexport type H = typeof h;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:     "import { h } from 'preact';\nexport type H = typeof h;\nexport const el = <div />;",
			FileName: "test.tsx",
			TSConfig: "tsconfig.react-jsx.json",
			Settings: map[string]any{"react": map[string]any{"pragma": "h"}},
			Output:   []string{"import type { h } from 'preact';\nexport type H = typeof h;\nexport const el = <div />;"},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		// ---- Default + named specifiers with trailing comma must remove the entire named clause ----
		{
			Code: `import Default, { A, } from 'foo'; type T = [Default, A];`,
			Output: []string{`import type { A, } from 'foo';
import type Default from 'foo'; type T = [Default, A];`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code: `import Default, { A, B, } from 'foo'; type T = [Default, A, B];`,
			Output: []string{`import type { A, B, } from 'foo';
import type Default from 'foo'; type T = [Default, A, B];`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code: `import Default, { A, } from 'foo'; Default(); type T = A;`,
			Output: []string{`import type { A, } from 'foo';
import Default from 'foo'; Default(); type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code:    `import Default, { A, } from 'foo'; type T = [Default, A];`,
			Options: map[string]interface{}{"fixStyle": "inline-type-imports"},
			Output: []string{`import {type A} from 'foo';
import type Default from 'foo'; type T = [Default, A];`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code: `import Default, { A /* c1 */, /* c2 */ } from 'foo'; type T = [Default, A];`,
			Output: []string{`import type { A /* c1 */, /* c2 */ } from 'foo';
import type Default from 'foo'; type T = [Default, A];`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:   "import Default, {\n  A, // trailing\n} from 'foo';\ntype T = [Default, A];",
			Output: []string{"import type {\n  A, // trailing\n} from 'foo';\nimport type Default from 'foo';\ntype T = [Default, A];"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code:   "import type { Existing } from 'foo';\nimport Default, { A, } from 'foo';\ntype T = [Existing, Default, A];",
			Output: []string{"import type { Existing , A, } from 'foo';\nimport type Default from 'foo';\ntype T = [Existing, Default, A];"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 2, Column: 1}},
		},
		// ---- Removing a named clause adjacent to `from` must not merge identifier tokens (`D` + `from`) ----
		{
			Code: `import D, { A, }from 'foo'; D(); type T = A;`,
			Output: []string{`import type { A, } from 'foo';
import D from 'foo'; D(); type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code: `import D, { A }from 'foo'; type T = [D, A];`,
			Output: []string{`import type { A } from 'foo';
import type D from 'foo'; type T = [D, A];`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code: `import D , { A, }from 'foo'; D(); type T = A;`,
			Output: []string{`import type { A, } from 'foo';
import D from 'foo'; D(); type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code: `import D, { A, }/*keep*/from 'foo'; D(); type T = A;`,
			Output: []string{`import type { A, } from 'foo';
import D/*keep*/from 'foo'; D(); type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code:   `import D, {}from 'foo'; type T = D;`,
			Output: []string{`import type D from 'foo'; type T = D;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
		{
			Code: `import \u{44}, { A, }from 'foo'; D(); type T = A;`,
			Output: []string{`import type { A, } from 'foo';
import \u{44} from 'foo'; D(); type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code: `import \u0044, { A, }from 'foo'; D(); type T = A;`,
			Output: []string{`import type { A, } from 'foo';
import \u0044 from 'foo'; D(); type T = A;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "someImportsAreOnlyTypes", Line: 1, Column: 1}},
		},
		{
			Code:   `import \u{44}, {}from 'foo'; type T = D;`,
			Output: []string{`import type \u{44} from 'foo'; type T = D;`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "typeOverValue", Line: 1, Column: 1}},
		},
	})
}

func TestConsistentTypeImportsEditDemand(t *testing.T) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sourceFile, err := helper.CreateTestProgram(
		`import { A, B } from 'foo'; const value: A = B();`,
		"edit-demand.ts",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}

	run := func(demand rule.EditDemand) []rule.RuleDiagnostic {
		t.Helper()
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: lintprogram.NewFromCompiler(program),
			File:    sourceFile.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     ConsistentTypeImportsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return ConsistentTypeImportsRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(diagnostic rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, diagnostic)
				},
			},
		})
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(diagnostics))
		}
		return diagnostics
	}

	diagnostics := map[rule.EditDemand][]rule.RuleDiagnostic{
		rule.EditDemandNone:       run(rule.EditDemandNone),
		rule.EditDemandAutofix:    run(rule.EditDemandAutofix),
		rule.EditDemandSuggestion: run(rule.EditDemandSuggestion),
		rule.EditDemandAll:        run(rule.EditDemandAll),
	}
	withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
		diagnostic.FixesPtr = nil
		diagnostic.Suggestions = nil
		return diagnostic
	}
	wantIdentity := withoutEdits(diagnostics[rule.EditDemandAll][0])
	for demand, result := range diagnostics {
		if got := withoutEdits(result[0]); !reflect.DeepEqual(got, wantIdentity) {
			t.Errorf("demand %d changed diagnostic identity:\ngot  %#v\nwant %#v", demand, got, wantIdentity)
		}
		if result[0].Suggestions != nil {
			t.Errorf("demand %d materialized suggestions", demand)
		}
	}
	if diagnostics[rule.EditDemandNone][0].FixesPtr != nil || diagnostics[rule.EditDemandSuggestion][0].FixesPtr != nil {
		t.Error("non-autofix demand materialized fixes")
	}
	if !reflect.DeepEqual(diagnostics[rule.EditDemandAutofix][0].FixesPtr, diagnostics[rule.EditDemandAll][0].FixesPtr) {
		t.Error("autofix and all-edits demands produced different fixes")
	}
	if fixes := diagnostics[rule.EditDemandAll][0].FixesPtr; fixes == nil || len(*fixes) == 0 {
		t.Error("all-edits demand produced no fixes")
	}
}

func TestConsistentTypeImportsSyntaxOnlyReactSettings(t *testing.T) {
	// Without a tsconfig (`parserOptions.project: false`), `settings.react.runtime:
	// "automatic"` still reports `typeOverValue` on `React` but withholds `--fix`
	// so rewriting to `import type` cannot trigger TS1361 under an unseen `jsx: "react"` build.
	rootDir := "/virtual-consistent-type-imports-syntax-only"
	fileName := tspath.ResolvePath(rootDir, "app.tsx")
	code := "import * as React from './factory.js';\nexport type Factory = typeof React;\nexport const view = <box />;\n"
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
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: prog,
		File:    fileName,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:        ConsistentTypeImportsRule.Name,
				Severity:    rule.SeverityError,
				Environment: &rule.RuleEnvironment{Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}}},
				Run:         func(ctx rule.RuleContext) rule.RuleListeners { return ConsistentTypeImportsRule.Run(ctx, nil) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})
	if len(diagnostics) != 1 {
		t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diagnostics), diagnostics)
	}
	if len(diagnostics[0].Fixes()) != 0 {
		t.Fatalf("expected autofix to be withheld in syntax-only JSX mode, got %+v", diagnostics[0].Fixes())
	}

	// Fragment in syntax-only `settings.react.runtime: "automatic"` also withholds autofix.
	fragFileName := tspath.ResolvePath(rootDir, "frag.tsx")
	fragCode := "import { Fragment } from 'react';\nexport type Frag = typeof Fragment;\nexport const view = <>hello</>;\n"
	fragFS := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{fragFileName: fragCode})
	fragProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fragFileName},
		Host:            hostfs.CreateCompilerHost(rootDir, fragFS),
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots (fragment): %v", err)
	}
	var fragDiags []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: fragProg,
		File:    fragFileName,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:        ConsistentTypeImportsRule.Name,
				Severity:    rule.SeverityError,
				Environment: &rule.RuleEnvironment{Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}}},
				Run:         func(ctx rule.RuleContext) rule.RuleListeners { return ConsistentTypeImportsRule.Run(ctx, nil) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { fragDiags = append(fragDiags, d) },
		},
	})
	if len(fragDiags) != 1 {
		t.Fatalf("expected 1 diagnostic for fragment, got %d: %+v", len(fragDiags), fragDiags)
	}
	if len(fragDiags[0].Fixes()) != 0 {
		t.Fatalf("expected autofix to be withheld for fragment in syntax-only JSX mode, got %+v", fragDiags[0].Fixes())
	}

	// JSX inside an erasable interface computed key in syntax-only
	// `settings.react.runtime: "automatic"` also withholds autofix.
	ifaceFileName := tspath.ResolvePath(rootDir, "iface-jsx.tsx")
	ifaceCode := "import * as React from './factory.js';\ndeclare function k(x: unknown): symbol;\nexport type Factory = typeof React;\nexport interface I { [k(<div />)]: number; }\n"
	ifaceFS := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{ifaceFileName: ifaceCode})
	ifaceProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{ifaceFileName},
		Host:            hostfs.CreateCompilerHost(rootDir, ifaceFS),
		CompilerOptions: lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots (interface JSX): %v", err)
	}
	var ifaceDiags []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: ifaceProg,
		File:    ifaceFileName,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:        ConsistentTypeImportsRule.Name,
				Severity:    rule.SeverityError,
				Environment: &rule.RuleEnvironment{Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}}},
				Run:         func(ctx rule.RuleContext) rule.RuleListeners { return ConsistentTypeImportsRule.Run(ctx, nil) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { ifaceDiags = append(ifaceDiags, d) },
		},
	})
	if len(ifaceDiags) != 1 {
		t.Fatalf("expected 1 diagnostic for interface JSX, got %d: %+v", len(ifaceDiags), ifaceDiags)
	}
	if len(ifaceDiags[0].Fixes()) != 0 {
		t.Fatalf("expected autofix to be withheld for interface JSX in syntax-only JSX mode, got %+v", ifaceDiags[0].Fixes())
	}
}
