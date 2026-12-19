# no-confusing-array-with

## Rule Details

Disallow confusing uses of `Array#with()`.

[`Array#with()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/with) throws a `RangeError` when the index is outside the array bounds. Avoid passing a negative index when the array may be empty, and avoid passing `.length` as the index since it is always outside the valid range.

This rule intentionally does not try to detect length guards. Use `Array#with()` with a clearly valid index.

Receivers known not to be arrays or typed arrays (such as `Set`, custom classes, or annotated non-array objects, including via TypeScript types or JSDoc) are skipped.

Examples of **incorrect** code for this rule:

```javascript
const result = array.with(-1, value);
```

```javascript
const result = array.with(array.length, value);
```

Examples of **correct** code for this rule:

```javascript
const result =
  array.length === 0 ? array : array.with(array.length - 1, value);
```

```javascript
const result = [...array, value];
```

## Options

This rule has no options.

## Differences from upstream

- **Inline JSDoc `@type` casts in JavaScript**: Rslint skips calls on receivers cast to a known non-array type via an inline JSDoc cast, whereas `eslint-plugin-unicorn` v81.0.2 reports them unless TypeScript type checking is enabled on the JavaScript file:

  ```javascript
  /** @type {Set<number>} */ (foo).with(-1, value);
  ```

- **Pure built-in calls in JavaScript**: Calls on known non-array built-in results such as `Number(1).with(-1, value)`, `String('a').with(-1, value)`, `Boolean(1).with(-1, value)`, or `Math.abs(-1).with(-1, value)` are skipped in JavaScript files, whereas `eslint-plugin-unicorn` v81.0.2 reports them without TypeScript type information.
- **Inferred non-array receivers in JavaScript files**: Even when TypeScript type checking is enabled on `.js` files, Rslint classifies JavaScript receivers syntactically and via JSDoc rather than through TypeScript type inference. Unannotated non-array receivers whose type is only known via inference (for example, `function getBox() { return { with(i, v) {} }; } getBox().with(-1, value);`) are therefore still reported in `.js` files, whereas `eslint-plugin-unicorn` v81.0.2 skips them when type information is available.

## Original Documentation

- [eslint-plugin-unicorn: no-confusing-array-with](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-confusing-array-with.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-confusing-array-with.js)
