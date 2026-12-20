# no-useless-re-export

Disallow redundant named re-exports when the same module is already re-exported with `export *`.

## Examples

### Incorrect

```js
export * from './foo.js';
export { foo } from './foo.js';
```

```ts
export * from './foo.js';
export type { Foo } from './foo.js';
```

### Correct

```js
export * from './foo.js';
```

```js
export * from './foo.js';
export { foo as bar } from './foo.js';
export { default } from './foo.js';
```

```js
export * from './foo.js';
export * from './bar.js';
export { foo } from './foo.js';
```

The rule compares module specifier strings and `with` import attributes without resolving paths. It skips files with multiple distinct `export *` requests, where explicit named re-exports may disambiguate overlapping names.

Dependency evaluation order is preserved. In TypeScript files (`.ts`, `.mts`, `.cts`, `.tsx`), value re-exports are only reported when directly adjacent to a matching value `export *` declaration to account for import elision and CommonJS emit.

Aliased exports (including `export { foo as foo } from './foo.js'`), local `import` + `export` re-exports, and duplicate `export *` declarations are intentionally ignored because they are covered by `no-useless-rename`, `unicorn/prefer-export-from`, and `no-duplicate-imports`.

## Differences from upstream

- Ambient `declare module` declarations are scoped by module name rather than across the entire file: an `export *` in one `declare module` neither reports re-exports nor suppresses checks in another `declare module` or at the top level (for example, `declare module 'a' { export * from './foo.js'; }` alongside `declare module 'b' { export type { Foo } from './foo.js'; }` does not report `Foo`), while multiple `declare module` blocks with the same name share wildcard disambiguation.
- Legacy `assert { … }` import assertions are not matched against `with { … }` or other `assert { … }` declarations. Switch to standard `with { … }` import attributes instead.

## Options

This rule has no options.

## References

- [unicorn/no-useless-re-export](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-useless-re-export.md)
