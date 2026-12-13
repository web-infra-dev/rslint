# consistent-type-imports

## Rule Details

Enforce consistent use of type-only imports. TypeScript erases imports marked
with `type`, which makes their runtime behavior explicit and works with module
settings that preserve value imports.

Examples of **incorrect** code for this rule with the default options:

```typescript
import { Model, createModel } from './models';

export function create(): Model {
  return createModel();
}

type External = import('./external').External;
```

Examples of **correct** code for this rule with the default options:

```typescript
import type { Model } from './models';
import { createModel } from './models';

export function create(): Model {
  return createModel();
}
```

### `prefer`

The default, `"type-imports"`, requires imports used only in type positions to
be marked as type-only. `"no-type-imports"` instead forbids both top-level and
inline `type` modifiers.

```json
{
  "consistent-type-imports": ["error", { "prefer": "no-type-imports" }]
}
```

```typescript
import { Model } from './models';

type LocalModel = Model;
```

### `fixStyle`

When `prefer` is `"type-imports"`, `"separate-type-imports"` (the default)
moves type-only names into a separate declaration. `"inline-type-imports"`
keeps named type imports in the value declaration when possible.

```json
{
  "consistent-type-imports": [
    "error",
    { "fixStyle": "inline-type-imports" }
  ]
}
```

```typescript
import { type Model, createModel } from './models';
```

### `disallowTypeAnnotations`

`disallowTypeAnnotations` defaults to `true` and reports `import()` type
annotations. Set it to `false` to allow them.

```json
{
  "consistent-type-imports": [
    "error",
    { "disallowTypeAnnotations": false }
  ]
}
```

```typescript
type Model = import('./models').Model;
```

## Differences from ESLint

- Imports from module specifiers matching `Object.prototype` property names
  (such as `"constructor"`, `"toString"`, `"__proto__"`, or `"hasOwnProperty"`)
  are reported and fixed normally instead of throwing while linting.
- With `"inline-type-imports"`, rslint still provides an inline autofix when an
  earlier default or default-plus-namespace value import from the same module is
  present (where typescript-eslint skips the fix).
- For JSX files, rslint reads JSX settings from file comments (`@jsxRuntime`,
  `@jsxImportSource`, `@jsx`, `@jsxFrag`), `tsconfig.json`, and (when
  `tsconfig.json` is absent or leaves JSX to a bundler) `settings.react`. Under
  automatic JSX runtimes, JSX does not treat `React` or classic factories as
  runtime values, so type-only `React` imports are flagged as `import type`.
  When linting without a `tsconfig.json` and without a file JSX comment (for
  example, when automatic JSX is set only through `settings.react`), the import
  is reported without autofixing so an unseen classic `tsconfig.json` build is
  not broken.

## Original Documentation

- [typescript-eslint: consistent-type-imports](https://typescript-eslint.io/rules/consistent-type-imports)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.67.0/packages/eslint-plugin/src/rules/consistent-type-imports.ts)
