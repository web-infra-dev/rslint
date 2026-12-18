# prefer-includes

Prefer `.includes()` over `.indexOf()`, `.lastIndexOf()`, and `Array#some()` when checking for existence or non-existence.

Comparing the return value of `.indexOf()` or `.lastIndexOf()` against `-1` or `0` is more verbose than `.includes()`. Simple `===` callbacks passed to `Array#some()`, as well as boolean identity predicates on typed boolean arrays, can also be replaced with `.includes()`.

For `Array#some()`, search values with side effects receive an editor suggestion instead of an automatic fix, because `.includes()` evaluates the search value once upfront even on an empty array. If replacing an expression would discard a comment, the rule reports the diagnostic without offering an edit.

The rule skips `.some()` on recognized iterators such as `set.values()` or `Iterator.from(items).take(1)`. When type information is available, it also skips `.some()` when the receiver lacks an `.includes()` method that accepts the search value, and simplifies `array.some(value => value)` or `array.some(value => Boolean(value))` on boolean arrays and tuples to `array.includes(true)`.

Known `RegExp` search values are skipped unless the receiver is known to be an array or another non-string value, because `String#indexOf()` converts a `RegExp` to a string while `String#includes()` throws a `TypeError`. Known `NaN` search values are also skipped because `.indexOf()` and `===` never match `NaN`, whereas `.includes()` does.

## Examples

### Incorrect

```js
array.indexOf('foo') !== -1;
array.indexOf('foo') != -1;
array.indexOf('foo') > -1;
array.indexOf('foo') >= 0;
array.lastIndexOf('foo') === -1;
array.lastIndexOf('foo') <= -1;
string.indexOf('foo') < 0;

array.some(item => item === 'foo');
array.some(item => 'foo' === item);
array.some(item => {
  return item === 'foo';
});
```

```ts
const flags: boolean[] = [true, false];
flags.some(flag => flag);
flags.some(flag => Boolean(flag));
```

### Correct

```js
array.includes('foo');
!array.includes('foo');
!string.includes('foo');

array.indexOf(Number.NaN) !== -1;
array.some(item => item === Number.NaN);
array.lastIndexOf('foo', 2) !== -1;
array.some((item, index) => item === index);
array.some(item => item === 'foo' && isValid());
```

```ts
const sizes = ['small', 'large'] as const;
function isSize(input: string) {
  return sizes.some(size => size === input);
}

const flags: boolean[] = [true, false];
flags.includes(true);
```

## Differences from upstream

- **Computed member access**: Rslint only reports dot-property calls such as `values.indexOf(x) !== -1`. Computed lookups such as `values[indexOf](x) !== -1` are ignored instead of being rewritten to `.includes()`.
- **Sparse arrays searching for `undefined`**: Rslint skips sparse array literals and single-argument `Array()` or `new Array()` calls when searching for a value that may be `undefined` (or calling `.indexOf()` with no arguments). For example, `[, 1].some(x => x === undefined)` and `[, 1].indexOf(undefined) !== -1` evaluate to `false`, whereas `[, 1].includes(undefined)` evaluates to `true`.
- **Callback-scoped bindings in `.some()`**: Rslint keeps the callback when moving the search value out of `.some()` would take a callback type parameter out of scope, change the meaning of `new.target`, `this`, or `arguments` (including inside a nested arrow function), or re-parse an `await` or `yield` identifier as a keyword inside an enclosing `async` function, `static` block, or generator. For example:

  ```ts
  declare const values: unknown[], target: unknown;
  values.some(<T>(value: T) => value === (target as T));
  ```

- **Shadowed `Boolean` and non-boolean array elements in boolean predicates**: When simplifying `array.some(value => value)` or `array.some(value => Boolean(value))`, Rslint skips the call if `Boolean` is shadowed by a local binding or if the array's element type is not proven to be boolean (for example, `const items: any[] = [1]; items.some((v: boolean) => v)`).
- **Getters and tagged templates in `.some()`**: When a search value contains a tagged template such as `` makeValue`ready` ``, or when type information proves that a property read such as `target.value` or `target['value']` invokes a getter or auto-accessor, Rslint offers an editor suggestion instead of an automatic fix because the replacement evaluates it once instead of once per visited element.
- **JSDoc casts on `.some()` callbacks**: Rslint reports without offering an edit when a JSDoc type cast applies to the entire callback, as in `values.some(/** @type {(x: string) => boolean} */ (x => x === needle))`, so the function's cast is not applied to the search value.
- **Type assertions before `**`**: To lint a TypeScript type assertion followed by `**`, wrap the assertion in parentheses such as `(array.indexOf(value) < 0 as any) ** 2`. The unparenthesized form `array.indexOf(value) < 0 as any ** 2` is a syntax error instead of a lint diagnostic; the parenthesized form is reported and fixed normally.
- **Timezone-dependent or non-ISO constant `Date.parse()` expressions**: When a search value computes from a constant `Date.parse()` string whose numeric timestamp depends on the host timezone or engine-specific date parsing (such as `Date.parse("2024-01-01T00:00:00")` inside an arithmetic or conditional expression, or non-ISO strings like `Date.parse("2024-01-01 00:00:00")`), Rslint conservatively skips the comparison unless the outer expression guarantees a non-`NaN` result (such as `Date.parse(...) || 0` or a bare valid ISO date string).
- **Vue templates**: Rslint does not lint expressions inside Vue SFC `<template>` blocks.

## Options

This rule has no options.

## References

- [unicorn/prefer-includes](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-includes.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-includes.js)
