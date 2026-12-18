# prefer-spread

Prefer the spread operator (`...`) over `Array.from(…)`, `Array#concat(…)`, `Array#{slice,toSpliced}()`, and trivial `for…of` array copies.

## Examples

### Incorrect

```js
Array.from(set).map(element => foo(element));

const merged = array1.concat(array2);

const copy1 = array.slice();
const copy2 = array.slice(0);
const copy3 = array.toSpliced();

const result = [];
for (const element of iterable) {
  result.push(element);
}
```

### Correct

```js
[...set].map(element => foo(element));

const merged = [...array1, ...array2];

const copy1 = [...array];
const copy2 = [...array];
const copy3 = [...array];

const result = [...iterable];

const tail = array.slice(1);
```

This rule skips non-iterable inputs to `Array.from(…)` (such as plain object literals, non-string literals, `ArrayBuffer` / `DataView` instances, and `ArrayLike` types), typed-array and known non-array receivers for `.concat()`, `.slice()`, and `.toSpliced()`, `String#split('')`, `Array#concat()` accumulations inside loops (handled by `unicorn/no-array-concat-in-loop`), and ranges such as `Array.from(Array(length).keys())`.

In TypeScript, replacing method calls with spread syntax can change inferred types, so rewrites are offered as editor suggestions unless type information proves the copy initializes an unannotated variable with the same array element type. Similarly, `Array#concat()` calls with arguments that may have side effects and `for…of` copies whose accumulator is referenced by a nested function reachable during the loop are offered as suggestions rather than automatic fixes.

## Differences from upstream

- In `for…of` loops, a reference to the accumulator inside a nested function inside a hoisted function declaration (such as `const result = []; for (const x of values()) { result.push(x); } function values() { return [(() => result.length)()]; }`) is treated as reachable during the loop and offered as a suggestion instead of an automatic fix, avoiding a runtime `ReferenceError`.
- In `Array#concat()` calls, object spread syntax inside an argument (such as `values.concat([{...extras}])`) is also treated as a possible side effect and offered as a suggestion, while spreads or tagged templates inside uncalled function or method bodies (such as `values.concat([() => [...extras]])`) do not prevent autofixing.
- Negative `Array.isArray()` checks treat equivalent numeric and string computed property keys as the same receiver (such as `if (!Array.isArray(o[0])) return o['0'].slice();`), and `.join()` calls whose optional-chain member is parenthesized (such as `(xs?.join)('').slice()`) are also recognized as string results, avoiding unsafe spreads of strings.

## Options

This rule has no options.

## References

- [unicorn/prefer-spread](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-spread.md)
