# no-unused-iterator-helper

Disallow discarding the iterator returned by lazy iterator helpers (`.map()`, `.filter()`, `.flatMap()`, `.take()`, and `.drop()`).

Iterator helpers return another iterator without reading the source. Discarding that iterator means callbacks never run and `.drop()` does not advance the source. Applying `void` to the result or awaiting it does not consume the iterator either.

## Examples

### Incorrect

```js
items.values().map(transform);
void items.values().filter(predicate);
await items.values().flatMap(transform);
```

### Correct

```js
const transformed = items.values().map(transform).toArray();
const filtered = items.values().filter(predicate);

for (const item of filtered) {
  consume(item);
}
```

The rule reports lazy helper calls that are directly discarded as expression statements, `void` operands, or `for` loop initializers and updates (including through `await` and TypeScript expression wrappers). It recognizes iterators from `.values()`, `.keys()`, `.entries()`, `.matchAll()`, global `Iterator` static methods (`from`, `concat`, `zip`, `zipKeyed`), helper chains, local synchronous generators, unannotated `const` bindings, JSDoc annotations, and known TypeScript iterator types.

For a discarded `.map(callback)` call with a single non-spread argument, no explicit type arguments, and no TypeScript wrapper around the call result, the rule offers an editor suggestion to replace `.map` with `.forEach`. This is a suggestion rather than an automatic fix because `.forEach()` begins consuming the iterator.

Computed helper calls, discards nested inside logical, conditional, or comma expressions, and stored or returned iterators that are never consumed are ignored.

## Differences from upstream

- In files without an `import` or `export`, a top-level parenthesized `await (…)` (such as `void await (items.values().map(transform) as Iterator<number>);`) is not reported unless the expression is inside an `async` function or the file is treated as a module (for example via `export {};` or `compilerOptions.moduleDetection: "force"` in `tsconfig.json`).
- In JavaScript files inside a TypeScript project (`allowJs: true`), Rslint relies on syntax and JSDoc annotations rather than TypeScript inferred types (for example, `const iterator = 'value'[Symbol.iterator](); iterator.map(value => value);` is reported in `.ts` files with type information, not in `.js` files).
- In TypeScript files with type information, subclasses extending a global built-in iterator class (such as `class CustomIterator extends Iterator<number> { … }; new CustomIterator().map(transform);`) are also recognized as iterators.

## Options

This rule has no options.

## References

- [unicorn/no-unused-iterator-helper](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-unused-iterator-helper.md)
