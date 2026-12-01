# order

Enforces a convention in module import order. Imports are sorted into groups
(`builtin`, `external`, `parent`, `sibling`, `index`, plus optional
`internal`, `unknown`, `object`, `type`) and each group must appear in the
configured order.

This rule is autofixable.

## Rule Details

By default, imports are placed in this order:

```
builtin → external → parent → sibling → index
```

Examples of **incorrect** code:

```javascript
var sibling = require('./foo');
var fs = require('fs');
```

Examples of **correct** code:

```javascript
var fs = require('fs');
var sibling = require('./foo');
```

## Options

### `groups`

**Default:** `["builtin", "external", "parent", "sibling", "index"]`

Defines the relative order of import groups. Items can be a single string or
an array (entries in the same array share a rank — they're "interchangeable"
within that group).

```json
{
  "import/order": [
    "error",
    {
      "groups": ["builtin", ["external", "internal"], "parent", "sibling", "index"]
    }
  ]
}
```

### `pathGroups`

**Default:** `[]`

Refines the group ordering by matching specifiers against minimatch patterns.
Each entry has a `pattern`, a target `group`, and an optional `position`
(`"before"` or `"after"`).

`patternOptions` accepts the minimatch 3.1.5 controls for dot files,
case-insensitive and basename matching, partial prefixes, and
glob/brace/negation behavior.

```json
{
  "import/order": [
    "error",
    {
      "pathGroups": [
        { "pattern": "@app/**", "group": "external", "position": "after" }
      ]
    }
  ]
}
```

### `pathGroupsExcludedImportTypes`

**Default:** `["builtin", "external", "object"]`

Lists import types that are NOT subject to `pathGroups` matching. If you want
`@scope/*` imports to be re-ranked by a `pathGroup`, remove `"external"` from
this list.

### `distinctGroup`

**Default:** `true`

When `true`, `pathGroups` with a `position` form their own sub-group
(separated by an enforced newline when `newlines-between` is `"always"`).
When `false`, they slot back into the parent group.

### `newlines-between`

**Default:** `"ignore"`

Controls newlines between import groups:

- `"ignore"` — no enforcement
- `"always"` — at least one empty line between different groups, none within
- `"never"` — no empty lines between any imports
- `"always-and-inside-groups"` — at least one empty line between groups, allowed within

```json
{ "import/order": ["error", { "newlines-between": "always" }] }
```

```javascript
import fs from 'fs';

import sibling from './foo';
```

### `newlines-between-types`

Identical to `newlines-between` but only applies to type-only imports when
`sortTypesGroup` is `true`. Defaults to the value of `newlines-between`.

### `alphabetize`

**Default:** `{ "order": "ignore", "orderImportKind": "ignore", "caseInsensitive": false }`

Sorts imports alphabetically within each group.

- `order`: `"asc"` | `"desc"` | `"ignore"`
- `orderImportKind`: `"asc"` | `"desc"` | `"ignore"` — secondary sort key
  used when two imports compare equal on path; sorts by kind (`type` vs
  `value`).
- `caseInsensitive`: when `true`, lowercases values before comparison.

```json
{
  "import/order": [
    "error",
    { "alphabetize": { "order": "asc", "caseInsensitive": true } }
  ]
}
```

### `named`

**Default:** `false`

Enables ordering within named import, export, require, and CommonJS export
lists. `alphabetize` controls name ordering; the `types` setting controls the
type/value partition.

Forms accepted:

- `false` — disabled.
- `true` — enable for named imports, exports, requires, and CJS exports.
- Object form:
  - `enabled`: default for the four sub-toggles below.
  - `import`: check `import { ... } from 'mod'`.
  - `export`: check `export { ... } from 'mod'`.
  - `require`: check `var { ... } = require('mod')`.
  - `cjsExports`: check `module.exports = { ... }` and named CommonJS export
    assignments. As in ESLint, only declarations in the identifier's current
    lexical scope suppress `module` / `exports`; an outer-scope declaration by
    itself does not suppress a nested assignment.
  - `types`: `"mixed"` | `"types-first"` | `"types-last"`. Controls how
    `import { type T, a, b }` interleaves type and value specifiers.

### `sortTypesGroup`

**Default:** `false`

When `true` and `"type"` is in `groups`, type-only imports form a parallel
sub-group hierarchy mirroring the value-import group order.

### `warnOnUnassignedImports`

**Default:** `false`

By default, side-effect imports (`import './styles.css'`) are ignored. Set
this to `true` to treat them like other imports for ordering. Side-effect
imports are never autofixed because their evaluation order can be
load-bearing.

### `consolidateIslands`

**Default:** `"never"`

When `"inside-groups"`, multi-line imports are separated from neighboring
imports with empty lines, while consecutive single-line imports stay
together. Only meaningful with `"always-and-inside-groups"` newline modes.

## Settings

| Setting | Behaviour |
| --- | --- |
| `import/internal-regex` | Specifier matching this regex classifies as `internal`. |
| `import/core-modules` | Extra names treated as `builtin`. |
| `import/external-module-folders` | Paths under these folders classify as `external` (default `["node_modules"]`), including hoisted dependencies and symlinks to other packages. Self-references that resolve into the current package and aliases outside these folders classify as `internal`. An explicit `[]` disables the folder check; `""` denotes the package root. |
| `import/resolver` / `import/resolve` | Controls module resolution for group classification. Without resolver settings, imports resolve as with `"typescript"` (through the TypeScript project, `tsconfig.json` `paths`, and non-TypeScript assets on disk, like `eslint-import-resolver-typescript`). The legacy `import/resolve` setting supplies Node options (`extensions`, `paths`, `moduleDirectory`, `preserveSymlinks`) and selects only the `node` resolver when `import/resolver` is absent. |

Exact Node.js builtin specifiers and exact package names in
`import/core-modules` take precedence over filesystem and TypeScript `paths`
resolution. Non-exact subpath specifiers remain resolution-sensitive.

## Differences from ESLint

Compared with `eslint-plugin-import` 2.32.0:

- **TypeScript resolution is enabled by default.** Without `import/resolver`
  settings, rslint resolves TypeScript modules and `tsconfig.json` `paths`
  (including non-TypeScript assets) out of the box. Set
  `'import/resolver': 'node'` to match ESLint's Node-only default.
- **Monorepo aliases and package self-references classify as `internal`.**
  Aliases pointing to sibling workspace packages (outside `node_modules`) and
  self-references that resolve into the current package—even when `node_modules`
  contains a symlink back to the package itself—stay `internal` (resolvers that
  preserve symlink paths under `node_modules`, such as `node` by default or
  TypeScript with `preserveSymlinks`, still classify those paths as `external`).
  Symlinked dependencies to other workspace packages stay `external`.
- **Only the built-in `node` and `typescript` resolvers are supported.** Custom
  resolvers such as `webpack` report a resolver error; replace bundler aliases
  with matching `tsconfig.json` `paths` under the `typescript` resolver. Options
  inside `typescript` (such as `project` or `alwaysTryTypes`) are ignored—use
  `languageOptions.parserOptions.project` instead. To control resolver order,
  pass an array such as `["typescript", "node"]` (object keys run
  alphabetically).
- **Safer autofixes and edge cases.** Reordering across side-effect imports is
  reported without an autofix, rest elements in `const { a, ...rest } =
  require('pkg')` are skipped instead of erroring, and Flow syntax such as
  `import typeof` is unsupported.

## Upstream References

- [eslint-plugin-import: order](https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/docs/rules/order.md)
- [Source code, including the relative-path comparator fix](https://github.com/import-js/eslint-plugin-import/blob/5ebd8fd2879e033016d7ed7ebe6a9af7f5d5295a/src/rules/order.js)
- [Latest audited module classification](https://github.com/import-js/eslint-plugin-import/blob/a60d71548b0d12b750f7a7040285774fed25975a/src/core/importType.js)
- [Relative-path comparator convergence issue](https://github.com/import-js/eslint-plugin-import/issues/3235)
