# prefer-includes

Prefer `.includes()` over `.indexOf()`, `.lastIndexOf()`, and `Array#some()` when checking for existence or non-existence.

Comparing the return value of `.indexOf()` or `.lastIndexOf()` against `-1` or `0` is more verbose than `.includes()`. Simple `===` callbacks passed to `Array#some()`, as well as boolean identity predicates on typed boolean arrays, can also be replaced with `.includes()`.

For `Array#some()`, search values with side effects receive an editor suggestion instead of an automatic fix, because `.includes()` evaluates the search value once upfront even on an empty array. If replacing an expression would discard a comment, the rule reports the diagnostic without offering an edit.

When type information is available, the rule skips `.some()` when the receiver lacks an `.includes()` method that accepts the search value, and simplifies `array.some(value => value)` or `array.some(value => Boolean(value))` on boolean arrays and tuples to `array.includes(true)`.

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
- **Callback-scoped bindings in `.some()`**: Rslint keeps the callback when moving the search value out of `.some()` would take a callback type parameter out of scope or change the meaning of `new.target`, `this`, or `arguments` (including inside a nested arrow function). For example:

```ts
declare const values: unknown[], target: unknown;
values.some(<T>(value: T) => value === (target as T));
```

- **Shadowed `Boolean` in boolean predicates**: When simplifying `array.some(value => Boolean(value))`, Rslint skips the call if `Boolean` is shadowed by a local binding.
- **Getters in `.some()`**: When type information proves that a property read in the search value invokes a getter or auto-accessor, Rslint offers an editor suggestion instead of an automatic fix, because the replacement reads the property once instead of once per visited element.
- **JSDoc casts on `.some()` callbacks**: Rslint reports without offering an edit when a JSDoc type cast applies to the entire callback, so the function's cast is not applied to the search value.
- **Type assertions before `**`**: To lint a TypeScript type assertion followed by `**`, wrap the assertion in parentheses such as `(array.indexOf(value) < 0 as any) ** 2`. The unparenthesized form `array.indexOf(value) < 0 as any ** 2` is a syntax error instead of a lint diagnostic; the parenthesized form is reported and fixed normally.

## Options

This rule has no options.

## References

- [unicorn/prefer-includes](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-includes.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-includes.js)
