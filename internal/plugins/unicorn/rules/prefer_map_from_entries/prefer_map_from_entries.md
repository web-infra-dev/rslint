# prefer-map-from-entries

Prefer `new Map()` over `Object.fromEntries()` when the result is only used through map-like operations.

## Examples

### Incorrect

```js
const object = Object.fromEntries(Object.entries(source));

if (Object.hasOwn(object, 'foo')) {
  console.log(object.foo);
}
```

### Correct

```js
const object = new Map(Object.entries(source));

if (object.has('foo')) {
  console.log(object.get('foo'));
}

const lookup = Object.fromEntries(Object.entries(source));
foo(lookup);
```

This rule only reports `const` variables initialized from `Object.entries()` or non-empty arrays of non-array-index string-keyed entry pairs when the initializer and every reference can be converted together. Supported operations are static property reads, standalone assignments and `delete` statements, `Object.hasOwn()`, and `Object.keys()` / `Object.values()` / `Object.entries()`. Unsupported references, unknown entry shapes, array-index keys, inherited `Object.prototype` properties, and scopes containing direct `eval` are ignored.

TypeScript files and JavaScript files with JSDoc type tags (such as `@type` or `@returns`), `@ts-check`, or `checkJs` receive an editor suggestion instead of an automatic fix because `Map#get()` can add `undefined` to the inferred value type. Automatic fixes and suggestions are withheld when replacing the affected expressions would remove comments.

## Differences from upstream

- Bindings re-exported with a type-only export (such as `const lookup = Object.fromEntries(Object.entries(source)); export type { lookup };`), bindings implicitly referenced as a classic JSX factory or fragment factory (such as `const React = Object.fromEntries(...)` with `<Widget />`), and `Object.values<T>(lookup)` / `Object.entries<T>(lookup)` calls with explicit TypeScript type arguments are ignored so exported, JSX-emitted, or explicitly typed shapes are not broken.
- Additional syntax and runtime safety guards skip unsafe conversions that upstream rewrites: bindings or references inside `with` statements, `new` callees containing tagged templates (such as `new lookup.foo.bar`tag``), unparenthesized chained decorators (such as `@lookup.dec.sub class C {}`), and computed keys whose evaluation could invoke user code, throw, remove `await`, or depend on engine-approximated floating-point exponentiation (such as `lookup[(+key, 'a')]`, `lookup[void (+key)]`, `lookup[true ? 'a' : await 0]`, `lookup[10 ** -4]`, `lookup[(obj.getter, 'foo')]`, spreads, JSX, or class expressions).
- Rewriting a parenthesized `Object.hasOwn` call or parenthesized assignment target directly after a keyword inserts a separating space (`return(Object.hasOwn)(lookup, 'foo')` becomes `return lookup.has('foo')`; `else(lookup.foo) = 1;` becomes `else lookup.set('foo', 1);`), and rewriting a semicolon-less assignment statement to `.set()` appends a trailing semicolon when the next line starts with a token that would otherwise continue the call (such as `ids.second = next++` followed by `[...values].forEach(...)`).
- A direct `eval()` in a `switch` discriminant (`switch (eval('x')) { case 1: const lookup = ...; }`) does not suppress a `const` declared inside the `case` clauses, and a type-only TypeScript `namespace` with no runtime values (such as `namespace Map { export type Entry = [string, number]; }`) does not count as shadowing the global `Map` constructor.

## Options

This rule has no options.

## References

- [unicorn/prefer-map-from-entries](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-map-from-entries.md)
