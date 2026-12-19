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

- In JavaScript files (and TypeScript files linted without type information), calls on `this` inside a class or directly on `undefined` are still reported:

  ```js
  class CustomList {
    replaceLast(value) {
      return this.with(-1, value);
    }
  }

  undefined.with(-1, value);
  ```

  In TypeScript files with type information enabled, both are skipped as in `eslint-plugin-unicorn` v81.0.2.

## Original Documentation

- [eslint-plugin-unicorn: no-confusing-array-with](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-confusing-array-with.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-confusing-array-with.js)
