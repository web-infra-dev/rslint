# no-unused-vars

## Rule Details

Disallow unused variables.

Variables, functions, and function parameters that are declared but never used anywhere in the code are most likely an error due to incomplete refactoring. This rule extends the base ESLint `no-unused-vars` rule with TypeScript-specific awareness:

- Detects variables that are only used in type contexts (e.g., type annotations) and not in runtime code, reporting them as "defined but only used as a type"
- Recognizes type-level declarations (interfaces, type aliases, enums) and imports as validly used when referenced in type positions
- Handles declaration merging (e.g., interface + const with the same name)
- Respects ambient declarations (`declare module`, `.d.ts` files)
- Marks JSX factory and fragment factory imports as used when JSX elements are present, following leading `@jsx` / `@jsxFrag` / `@jsxRuntime` / `@jsxImportSource` pragmas, `settings.react` (`runtime`, `pragma`, `fragment`), and `jsx` / `jsxFactory` / `jsxFragmentFactory` / `jsxImportSource` / `reactNamespace` (every mode except an automatic JSX runtime)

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
  `jsx`, `jsxFactory`, `jsxFragmentFactory`, `jsxImportSource`,
  `reactNamespace`, `lib`, `libReplacement`, and `noLib` directly from your
  `tsconfig.json`, alongside per-file `@jsx`, `@jsxFrag`, `@jsxRuntime`, and
  `@jsxImportSource` comments and explicit `settings.react` overrides
  (`runtime`, `pragma`, and `fragment`), so you do not need to duplicate them in
  ESLint `parserOptions`. File pragmas take precedence over `settings.react`,
  which in turn override project compiler options. Under automatic JSX runtimes
  (`react-jsx`, `react-jsxdev`, `jsxImportSource`, `@jsxRuntime automatic`,
  `@jsxImportSource`, or `settings.react.runtime: "automatic"`, unless
  overridden by a higher-precedence classic directive), JSX never marks local
  factory or fragment bindings as used (ignoring stale classic factories just as
  TypeScript emit does). In classic and bare `preserve` JSX modes, factory
  imports are preserved across nested scopes and even when declared after JSX
  usage. When no `tsconfig.json` applies to a file, rslint falls back to
  TypeScript's default `esnext` built-in types and `React` factory while still
  honoring per-file JSX comments and `settings.react`.
- **Safer autofix when a JSX factory cannot be determined**: With
  `enableAutofixRemoval.imports`, linting a JSX file without a `tsconfig.json`,
  without `settings.react` (`runtime: "automatic"`, `pragma`, or `fragment`),
  and without `@jsxRuntime automatic` / `@jsxImportSource` or `@jsx` /
  `@jsxFrag` comments for the JSX in the file still reports unused value imports
  as usual, but offers their removal as a suggestion rather than applying it
  with `--fix`. This prevents `--fix` from deleting a custom factory configured
  only in `tsconfig.json` (for example, `"jsxFactory": "h"`). `import type`
  declarations are still autofixed normally:

  ```tsx
  // tsconfig.json: { "compilerOptions": { "jsx": "react", "jsxFactory": "h" } }
  import { h, type Props } from './factory.js'; // `Props` autofixed; `h` suggested only
  export const root = <div />;
  ```

- **Preserving module status when removing the last import in automatic JSX**:
  If removing an unused import would strip a file's only module marker under an
  automatic JSX runtime where JSX tags alone do not keep the file a module (for
  example `moduleDetection: "legacy"` with `jsx: "react-jsx"`,
  `jsx: "preserve"` / `"react-native"` with `jsxImportSource`, or
  `moduleDetection: "auto"` with `jsx: "react"` and
  `/** @jsxRuntime automatic */`, as well as unconfigured files using
  `settings.react.runtime: "automatic"`), rslint withholds `--fix` removal, and
  when TypeScript's automatic runtime is known from `tsconfig.json`, also omits
  the whole-declaration removal suggestion. This prevents both `--fix` and
  editor quick fixes from turning the file into a script and dropping
  TypeScript's implicit `jsx-runtime` import or JSX type resolution (`TS2875` /
  `TS7026`).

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
  binding from a combined default import (`import Used, * as Unused from 'm'`)
  keeps the used default import (`import Used from 'm'`) instead of deleting the
  entire declaration. Removing the first named specifier in braces also cleans
  up the space after its comma (`import { Used } from 'm'` instead of
  `import {  Used } from 'm'`).

## Original Documentation

- [typescript-eslint: no-unused-vars](https://typescript-eslint.io/rules/no-unused-vars)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.69.0/packages/eslint-plugin/src/rules/no-unused-vars.ts)
