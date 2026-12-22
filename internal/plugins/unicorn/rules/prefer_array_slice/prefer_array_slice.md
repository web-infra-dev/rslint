# prefer-array-slice

Prefer [`Array#slice()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/slice) over [`Array#splice()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/splice) when reading from the returned array.

`Array#splice()` mutates the source array. When a single-argument `.splice(index)` call is immediately indexed or read with `.at(offset)`, `Array#slice()` expresses the read-only intent without modifying the source array.

Calls that pass a `deleteCount` argument, write to or delete the indexed element, use optional chaining on `.splice()`, `[index]`, or `.at()`, or target a receiver known not to be an `Array` (such as a plain object, `Set`, string, typed array, custom class, or a union containing a non-array type) are skipped. Because switching from `.splice()` to `.slice()` removes mutation, this rule offers an editor suggestion rather than an automatic fix.

## Examples

### Incorrect

```js
const foo = process.argv.splice(2)[0];
const bar = array.splice(index)[offset];
const baz = array.splice(index).at(0);
```

### Correct

```js
const foo = process.argv.slice(2)[0];
const bar = array.slice(index)[offset];
const baz = array.slice(index).at(0);

// Intentional mutation without reading an element.
array.splice(index);

// Explicit deleteCount or writing to the returned element.
array.splice(index, deleteCount)[0];
array.splice(index)[0] = value;
```

## Options

This rule has no options.

## Differences from upstream

- Inside a class header (`extends`), decorator (including parameter decorators), or computed member key, `this` and `super` are resolved in the enclosing scope rather than against the class being defined, and `super` inside an object-literal method does not inherit an enclosing class:

  ```js
  // Reported in Rslint (outer `this` extends Array)
  class ArraySubclass extends Array {
    method() {
      class Custom {
        [this.splice(0)[0]]() {}
      }
    }
  }

  // Skipped in Rslint (outer `this` is Custom)
  class Custom {
    splice() {
      return [];
    }
    method() {
      return class Inner extends Array {
        [this.splice(0)[0]]() {}
      };
    }
  }
  ```

- When a method declares an explicit TypeScript `this` parameter whose type is `any`, `unknown`, or an imported/unresolved type (such as `class Custom { splice() { return []; } method(this: any) { return this.splice(0)[0]; } }`), Rslint uses that `this` annotation instead of falling back to the enclosing class or object literal.
- In JavaScript, inline JSDoc `@type` casts on the receiver (such as `/** @type {Set<string>} */ (value).splice(0)[0]`) are also used to identify non-array receivers.
- When an `interface` and a `class` are declaration-merged (such as `interface MergedArray { tag: string } class MergedArray extends Array<number> {}` or `interface MergedArray extends Array<number> {} class MergedArray {}`), Rslint combines heritage from both declarations regardless of order for `new MergedArray()`, `this` inside `MergedArray`, and `MergedArray`-annotated variables, including without type information.
- For logical fallback receivers (`??` and `||`) whose right operand is a proven array, Rslint strips nullish values on the left of `??` (and always-falsy literals/types on the left of `||`), so expressions like `(arr ?? [1, 2]).splice(0)[0]` (for `arr: number[] | null`), `(null ?? [1, 2]).splice(0)[0]`, and `(false || [1, 2]).splice(0)[0]` are reported instead of skipped, while unverified fallbacks like `(items ?? backup).splice(0)[0]` remain skipped.

## References

- [unicorn/prefer-array-slice](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-array-slice.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-array-slice.js)
