# no-unused-vars

## Rule Details

Disallow unused variables.

Variables, functions, and function parameters that are declared but never used anywhere in the code are most likely an error due to incomplete refactoring. This rule extends the base ESLint `no-unused-vars` rule with TypeScript-specific awareness:

- Detects variables that are only used in type contexts (e.g., type annotations) and not in runtime code, reporting them as "defined but only used as a type"
- Recognizes type-level declarations (interfaces, type aliases, enums) and imports as validly used when referenced in type positions
- Handles declaration merging (e.g., interface + const with the same name)
- Respects ambient declarations (`declare module`, `.d.ts` files)
- Marks JSX factory and fragment factory imports as used when JSX elements are present, following leading `@jsx` / `@jsxFrag` / `@jsxRuntime` / `@jsxImportSource` pragmas, explicit `tsconfig.json` options (`jsx`, `jsxFactory`, `jsxFragmentFactory`, `jsxImportSource`, `reactNamespace`), and (in bare `preserve`, `react-native`, or unconfigured files) `settings.react` (`runtime`, `pragma`, `fragment`)

## Options

```jsonc
{
  "@typescript-eslint/no-unused-vars": ["error", {
    "vars": "all",                          // "all" | "local"
    "varsIgnorePattern": "",                 // regex pattern for vars to ignore
    "args": "after-used",                   // "after-used" | "all" | "none"
    "argsIgnorePattern": "",                // regex pattern for args to ignore
    "caughtErrors": "all",                  // "all" | "none"
    "caughtErrorsIgnorePattern": "",        // regex pattern for caught errors to ignore
    "destructuredArrayIgnorePattern": "",   // regex pattern for destructured array elements
    "ignoreRestSiblings": false,            // ignore siblings of rest properties
    "ignoreClassWithStaticInitBlock": false, // ignore classes with static init blocks
    "ignoreUsingDeclarations": false,       // ignore `using` / `await using` declarations
    "reportUsedIgnorePattern": false,       // report used vars that match ignore patterns
    "enableAutofixRemoval": {
      "imports": false                      // auto-fix to remove unused imports
    }
  }]
}
```

Examples of **incorrect** code for this rule:

```typescript
const unused = 42;

function foo(unusedParam: string) {
  return 'hello';
}

import { SomeValue } from './values';
const x: number = getSomething(); // SomeValue is never used
```

Examples of **correct** code for this rule:

```typescript
const used = 42;
console.log(used);

export function foo() {}

function bar(_unused: string, used: number) {
  return used;
}

// Type-only usage of imports is valid
import { SomeType } from './types';
const x: SomeType = getValue();

// Ignore pattern: variables starting with _ are ignored
function baz(_unused: string) {}
```

## The `/* exported */` comment

A script shares its globals with the other scripts loaded alongside it, where
this rule cannot see them being read. An `/* exported name */` block comment
declares that such a global is consumed elsewhere, and the rule counts the
comment itself as a use. TypeScript's scope manager puts type-only declarations
in the same global scope as value ones, so the comment reaches an `interface`,
`type`, `enum`, or `namespace` as well:

```typescript
/* exported PublicValue, PublicType */
var PublicValue = 1;
type PublicType = string;
```

The comment resolves each name only against the outer global scope. Whether a
file has that scope is determined by its effective
`languageOptions.sourceType`, not by the presence of `import` or `export`
syntax. With flat config, omitting `sourceType` makes `.js` and `.ts` files
modules even when they contain no module syntax, so the comment has no effect.
Set `sourceType: "script"` for a shared script.

Module bindings, bindings in a JavaScript CommonJS wrapper, block bindings,
function parameters, and nested type bindings are still reported. An exact,
case-sensitive `.cjs` extension defaults to the CommonJS wrapper.
TypeScript-flavoured files configured as `commonjs` retain a global program
scope, so their top-level bindings can be marked by the comment.

## Differences from upstream

- **Automatic `tsconfig.json` and `settings.react` integration**: Rslint reads
  JSX and `lib` options (`jsx`, `jsxFactory`, `jsxFragmentFactory`,
  `jsxImportSource`, `reactNamespace`, `lib`, `libReplacement`, `noLib`)
  directly from your `tsconfig.json`, alongside per-file `@jsx`, `@jsxFrag`,
  `@jsxRuntime`, and `@jsxImportSource` comments and `settings.react`
  (`runtime`, `pragma`, and `fragment`), so you do not need to duplicate them in
  ESLint `parserOptions`. File comments take precedence, followed by explicit
  `tsconfig.json` JSX options, and `settings.react` applies when `tsconfig.json`
  is absent or leaves JSX to a bundler (such as `jsx: "preserve"` or
  `"react-native"`). Under automatic JSX runtimes, JSX no longer marks `React`
  or classic factory imports as used, while imports still needed for
  TypeScript's `JSX` types (such as `React.JSX` under `jsx: "preserve"`) remain
  preserved. In classic JSX (or `jsx: "preserve"` without an automatic runtime
  override), factory imports stay preserved even when used inside nested
  functions or declared later in the file. When no `tsconfig.json` applies to a
  file, rslint falls back to TypeScript's default `esnext` built-in types and
  `React` factory while still honoring per-file JSX comments and
  `settings.react`.
- **Safer autofix for JSX imports**: With `enableAutofixRemoval.imports`, rslint
  still reports unused imports as usual, but offers their removal as a
  suggestion instead of applying `--fix` when deleting the import could break
  TypeScript JSX compilation — for example, when linting a JSX file without a
  `tsconfig.json` (and without file JSX comments), or when `settings.react`
  relaxes linting on a `jsx: "preserve"` / `"react-native"` file while
  TypeScript may still rely on the import for `React`, `React.JSX`, or a
  custom `jsxFactory` configured only in `tsconfig.json` (such as
  `"jsxFactory": "h"`). A type-only import can also provide the factory's
  `JSX` namespace or a fragment factory. If the relevant factory is unknown,
  removal remains a suggestion. File pragmas can identify unrelated types.

  ```tsx
  /** @jsx h */
  import { h, type Props } from './factory.js'; // --fix removes only Props
  export const root = <div />;
  ```

- **Preserving module status in automatic JSX files**: When removing an unused
  import would leave a JSX file with no `import` or `export` statements — which
  can turn the file into a script and drop TypeScript's automatic `jsx-runtime`
  import (for example under `moduleDetection: "legacy"` or when linting without
  a `tsconfig.json`) — rslint skips `--fix` (and does not offer to delete the
  entire import when `tsconfig.json` uses automatic JSX).

- **Preserving `// @ts-expect-error` and `// @ts-ignore` directives**: With
  `enableAutofixRemoval.imports`, if removing an unused import or specifier
  would delete a `// @ts-expect-error` / `// @ts-ignore` comment or change the
  line it applies to, rslint offers the removal as a suggestion instead of an
  autofix. This avoids breaking type-checking with an unused directive, exposing
  a suppressed error, or shifting `@ts-ignore` onto the next statement.
- **Preserving JSDoc-referenced imports in JavaScript files**: With
  `enableAutofixRemoval.imports`, an unused import in a JavaScript file that is
  referenced by a JSDoc comment (for example, `/** @param {Model} item */`) is
  still reported as unused, but its removal is offered as a suggestion rather
  than applied automatically by `--fix`, avoiding `TS2304` errors under
  `checkJs`.
- **Safer and cleaner import removal edits**: Removing an unused namespace
  import from a combined default import (`import Used, * as Unused from 'm'`)
  keeps the used default import (`import Used from 'm'`) instead of deleting the
  entire declaration. Removing the first named specifier in braces also cleans
  up the space after its comma (`import { Used } from 'm'` instead of
  `import {  Used } from 'm'`).

## Original Documentation

- [typescript-eslint: no-unused-vars](https://typescript-eslint.io/rules/no-unused-vars)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.69.0/packages/eslint-plugin/src/rules/no-unused-vars.ts)
