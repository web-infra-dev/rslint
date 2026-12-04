package no_unused_vars

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// TestNoUnusedVarsJsxFactory covers implicit JSX factory usage across classic,
// preserved, and automatic JSX runtimes. Under automatic runtimes (`react-jsx`,
// `react-jsxdev`, `jsxImportSource`, `@jsxRuntime automatic`,
// `@jsxImportSource`), JSX does not consume a local factory binding (aligning
// with TypeScript emit and typescript-eslint >= 8.74).
func TestNoUnusedVarsJsxFactory(t *testing.T) {
	root := fixtures.GetRootDir()
	const (
		reactJSXDevConfig          = "tsconfig.react-jsxdev.json"
		preserveImportSourceConfig    = "tsconfig.preserve-import-source.json"
		reactNativeImportSourceConfig = "tsconfig.react-native-import-source.json"
		reactJSXStaleFactoryConfig    = "tsconfig.react-jsx-stale-factory.json"
		reactJSXLegacyModuleConfig = "tsconfig.react-jsx-legacy-module.json"
		reactLegacyModuleConfig    = "tsconfig.react-legacy-module.json"
	)
	root.FS = utils.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, reactJSXDevConfig): `{
  "compilerOptions": { "jsx": "react-jsxdev", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, preserveImportSourceConfig): `{
  "compilerOptions": { "jsx": "preserve", "jsxImportSource": "preact", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactNativeImportSourceConfig): `{
  "compilerOptions": { "jsx": "react-native", "jsxImportSource": "react", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactJSXStaleFactoryConfig): `{
  "compilerOptions": { "jsx": "react-jsx", "jsxFactory": "h", "jsxFragmentFactory": "Fragment", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactJSXLegacyModuleConfig): `{
  "compilerOptions": { "jsx": "react-jsx", "moduleDetection": "legacy", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
		tspath.ResolvePath(root.Dir, reactLegacyModuleConfig): `{
  "compilerOptions": { "jsx": "react", "moduleDetection": "legacy", "target": "esnext", "module": "esnext", "strict": true, "noLib": true }
}`,
	})

	valid := []rule_tester.ValidTestCase{
		// classic react runtime: TS resolves JSX to React.createElement.
		{
			Code:     "import React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
		},
		// preserve (default fixture, without jsxImportSource): conservatively keeps React.
		{
			Code: "import React from 'react';\nexport const A = () => <div />;\n",
			Tsx:  true,
		},
		// react-jsx overridden per-file with `@jsxRuntime classic`: React IS used.
		{
			Code:     "/** @jsxRuntime classic */\nimport React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
		},
		// react-jsx overridden per-file with `@jsxRuntime classic` and custom `@jsx` / `@jsxFrag`.
		{
			Code:     "/** @jsxRuntime classic */\n/** @jsx h */\n/** @jsxFrag Frag */\nimport { h, Frag } from 'preact';\nexport const A = () => <><div /></>;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
		},
		// Classic mode with inner ambient `declare const React` keeps both the
		// ambient declaration and the outer runtime import used.
		{
			Code: `import * as React from './factory.js';
type Factory = typeof React;
function X() { return null; }
export namespace Example {
  declare const React: Factory;
  export const view = <X />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
		},
		// Script mode with `/* global React */` shadowed by `declare const React`:
		// marking the global ambient binding must not double-decrement the
		// remaining counter and skip a later JSX site's local `React` parameter.
		{
			Code: `/* global React */
type Factory = { createElement: (...args: unknown[]) => unknown };
declare const React: Factory;
function X() { return null; }
console.log(<X />);
function render(React: Factory) { return <X />; }
console.log(render);`,
			Tsx:             true,
			TSConfig:        reactLegacyModuleConfig,
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// react-jsx (automatic runtime): React is NOT marked used by JSX.
		{
			Code:     "import React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const A = () => <div />;\n",
					}},
				},
			},
		},
		// react-jsx with enableAutofixRemoval.imports removes unused React import.
		{
			Code:     "import React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"export const A = () => <div />;\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
			},
		},
		// react-jsxdev (automatic runtime): React is NOT marked used by JSX.
		{
			Code:     "import React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: reactJSXDevConfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const A = () => <div />;\n",
					}},
				},
			},
		},
		// react-jsx: fragment-only usage does NOT mark React used.
		{
			Code:     "import React from 'react';\nexport const A = () => <></>;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const A = () => <></>;\n",
					}},
				},
			},
		},
		// react-jsx: mixed import reports unused default React and autofixes it.
		{
			Code:     "import React, { useMemo } from 'react';\nexport const A = () => {\n  useMemo(() => 1, []);\n  return <div />;\n};\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"import  { useMemo } from 'react';\nexport const A = () => {\n  useMemo(() => 1, []);\n  return <div />;\n};\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
			},
		},
		// preserve + jsxImportSource: TypeScript uses automatic runtime.
		{
			Code:     "import React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: preserveImportSourceConfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const A = () => <div />;\n",
					}},
				},
			},
		},
		// classic react overridden per-file with `@jsxRuntime automatic`.
		{
			Code:     "/** @jsxRuntime automatic */\nimport React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 2, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "/** @jsxRuntime automatic */\nexport const A = () => <div />;\n",
					}},
				},
			},
		},
		// classic react overridden per-file with `@jsxImportSource`.
		{
			Code:     "/** @jsxImportSource preact */\nimport React from 'react';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 2, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "/** @jsxImportSource preact */\nexport const A = () => <div />;\n",
					}},
				},
			},
		},
		// react-jsx with stale jsxFactory / jsxFragmentFactory (TS5089): automatic
		// runtime ignores classic factory options, so both are reported unused.
		{
			Code:     "import { h, Fragment } from 'preact';\nexport const A = () => <><div /></>;\n",
			Tsx:      true,
			TSConfig: reactJSXStaleFactoryConfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedVar",
						Output:    "import { Fragment } from 'preact';\nexport const A = () => <><div /></>;\n",
					}},
				},
				{
					MessageId: "unusedVar", Line: 1, Column: 13,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const A = () => <><div /></>;\n",
					}},
				},
			},
		},
		// react-jsx: React imported but the file has no JSX at all → genuinely
		// unused, still reported.
		{
			Code:     "import React from 'react';\nexport const x = 1;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const x = 1;\n",
					}},
				},
			},
		},
		// react-jsx: a non-pragma import that is unused must still be reported
		// even though the file contains JSX.
		{
			Code:     "import { Foo } from './foo';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "export const A = () => <div />;\n",
					}},
				},
			},
		},
		// react-jsx: `@jsx X.createElement` without `@jsxRuntime classic` is
		// ignored by TypeScript's automatic runtime, so `X` is unused.
		{
			Code:     "/** @jsx X.createElement */\nimport X from './x';\nexport const A = () => <div />;\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 2, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						// The removal starts at the `import` keyword, keeping the
						// leading `@jsx` comment.
						Output: "/** @jsx X.createElement */\nexport const A = () => <div />;\n",
					}},
				},
			},
		},
		// react-jsx + moduleDetection: "legacy": removing the sole import is known
		// from tsconfig to turn the file into a script and drop TypeScript's
		// implicit `jsx-runtime` import, so both `--fix` and quick-fix suggestion
		// are withheld.
		{
			Code:     "import React from 'react';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
			},
		},
		// Default options (`enableAutofixRemoval.imports: false`) on a sole
		// type-only import under `jsx: "react-jsx"` + `moduleDetection: "legacy"`:
		// omit the editor quick-fix suggestion that would break `_jsx`.
		{
			Code:     "import type { Widget } from './types.js';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 15},
			},
		},
		// Default options with two unused imports under `moduleDetection: "legacy"`:
		// deleting either import on its own still leaves the other as a module
		// marker, so individual suggestions remain available.
		{
			Code:     "import React from 'react';\nimport type { Widget } from './types.js';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 1, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "import type { Widget } from './types.js';\nconsole.log(<div />);\n",
					}},
				},
				{
					MessageId: "unusedVar", Line: 2, Column: 15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "import React from 'react';\nconsole.log(<div />);\n",
					}},
				},
			},
		},
		// react + moduleDetection: "auto" + `@jsxRuntime automatic`: JSX tags do
		// not force module-ness under `jsx: "react"`, so both `--fix` and the
		// whole-declaration suggestion are withheld for the sole import.
		{
			Code:     "/** @jsxRuntime automatic */\nimport React from 'react';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 2, Column: 8},
			},
		},
		// Multiple unused imports under `moduleDetection: "legacy"`: autofix
		// deletes earlier imports and withholds only the final one that keeps
		// the file a module (its individual suggestion on pass 1 still leaves
		// `React` in place).
		{
			Code:     "import React from 'react';\nimport Foo from './foo';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"import Foo from './foo';\nconsole.log(<div />);\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
				{
					MessageId: "unusedVar", Line: 2, Column: 8,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "import React from 'react';\nconsole.log(<div />);\n",
					}},
				},
			},
		},
		// Combined default + named unused bindings in the sole import under
		// `moduleDetection: "legacy"`: autofix removes the earlier binding and
		// withholds the last binding (and its whole-declaration suggestion).
		{
			Code:     "import React, { unused } from 'react';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"import  { unused } from 'react';\nconsole.log(<div />);\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
				{MessageId: "unusedVar", Line: 1, Column: 17},
			},
		},
		// Under `moduleDetection: "legacy"`, when another side-effect import
		// remains, delete the unused import normally with `--fix`.
		{
			Code:     "import React from 'react';\nimport './side-effect';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"import './side-effect';\nconsole.log(<div />);\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
			},
		},
		// Under `moduleDetection: "legacy"`, an empty named import
		// (`import {} from './setup.js'`) has zero bindings and always survives
		// as a module marker, so `--fix` safely removes the unused import.
		{
			Code:     "import type { Widget } from './types.js';\nimport {} from './setup.js';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactJSXLegacyModuleConfig,
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"import {} from './setup.js';\nconsole.log(<div />);\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 15},
			},
		},
		// Under `jsx: "preserve"` + `jsxImportSource`, TypeScript preserves JSX
		// syntax rather than emitting `_jsx(...)`, so removing the sole import
		// keeps its normal suggestion and autofix.
		{
			Code:     "\"use strict\";\nimport type { Widget } from './types.js';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: preserveImportSourceConfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "unusedVar", Line: 2, Column: 15,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: "removeUnusedImportDeclaration",
						Output:    "\"use strict\";\nconsole.log(<div />);\n",
					}},
				},
			},
		},
		// Same for `jsx: "react-native"` + `jsxImportSource` (with `--fix`).
		{
			Code:     "import type { Widget } from './types.js';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: reactNativeImportSourceConfig,
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"console.log(<div />);\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 15},
			},
		},
		// Under default `moduleDetection: "auto"` + `jsx: "react-jsx"`, JSX tags
		// already keep the file a module, so `--fix` removes the sole import.
		{
			Code:     "import React from 'react';\nconsole.log(<div />);\n",
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Options:  map[string]any{"enableAutofixRemoval": map[string]any{"imports": true}},
			Output:   []string{"console.log(<div />);\n"},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 1, Column: 8},
			},
		},
		// Nested ambient `declare const React` declarations: only the nearest
		// ambient binding (`Inner`) and the outer runtime import are used;
		// `Outer`'s shadowed ambient declaration is unused.
		{
			Code: `import * as React from './factory.js';
type Factory = typeof React;
export namespace Outer {
  declare const React: Factory;
  export namespace Inner {
    declare const React: Factory;
    export const view = <div />;
  }
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unusedVar", Line: 4, Column: 17},
			},
		},
	}

	rule_tester.RunRuleTester(root, "tsconfig.json", t, &NoUnusedVarsRule, valid, invalid)
}
