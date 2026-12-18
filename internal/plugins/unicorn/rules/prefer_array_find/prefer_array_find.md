# prefer-array-find

Prefer `.find(…)` and `.findLast(…)` over extracting the first or last element from `.filter(…)`.

[`Array#find()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/find) and [`Array#findLast()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/findLast) stop iterating as soon as a match is found and avoid allocating an intermediate filtered array.

This rule checks `.filter(…)[0]`, `.filter(…).shift()`, `.filter(…).at(0)`, single-element array destructuring declarations and unused assignments, variables initialized with `.filter(…)` whose only references read index `0` or destructure the first element, and—when `checkFromLast` is enabled—`.filter(…).pop()`, `.filter(…).at(-1)`, `.filter(…).slice(-1)[0]`, `.filter(…).slice(-1).pop()`, and `.filter(…).slice(-1).shift()`.

Receivers known to be non-indexed collections (such as `Map`, `Set`, `ReadonlySet`, or strings, including via TypeScript annotations or JSDoc) are skipped; arrays and typed arrays are checked.

When the `.filter(…)` callback is an inline function without side effects, the rule offers an automatic fix. When the callback is a function reference or may have side effects, it offers an editor suggestion instead, because `.filter()` invokes the callback for every element in ascending order whereas `.find()` and `.findLast()` stop at the first match.

The rule reports without offering an edit when a destructuring pattern has a default value (such as `const [foo = bar] = array.filter(baz)`), when a destructuring declaration carries a type annotation for the whole array, when removing `[0]` would change the `this` receiver of a direct call or tagged template (`array.filter(fn)[0]()`), or when the edit would discard a comment.

## Examples

### Incorrect

```js
const item = array.filter(x => isUnicorn(x))[0];
const item = array.filter(x => isUnicorn(x)).shift();
const item = array.filter(x => isUnicorn(x)).at(0);
const [item] = array.filter(x => isUnicorn(x));

const items = array.filter(x => isUnicorn(x));
console.log(items[0]);

const last = array.filter(x => isUnicorn(x)).pop();
const last = array.filter(x => isUnicorn(x)).at(-1);
const last = array.filter(x => isUnicorn(x)).slice(-1)[0];
```

### Correct

```js
const item = array.find(x => isUnicorn(x));
const last = array.findLast(x => isUnicorn(x));

// Destructuring assignment whose array result is used.
const matches = ([first] = array.filter(x => x > 0));

// Filtered variable used beyond its first element.
const items = array.filter(x => isUnicorn(x));
console.log(items.length, items[0]);
```

## Options

This rule accepts an optional options object:

```json
{
  "unicorn/prefer-array-find": ["error", { "checkFromLast": true }]
}
```

### `checkFromLast`

Type: `boolean` — Default: `true`.

Set `checkFromLast: false` to disable checks for patterns that can be replaced with `.findLast(…)` (`.pop()`, `.at(-1)`, and `.slice(-1)` variants).

```js
/* eslint unicorn/prefer-array-find: ["error", { "checkFromLast": false }] */

const last = array.filter(x => isUnicorn(x)).pop();
const last = array.filter(x => isUnicorn(x)).at(-1);
```

## Differences from upstream

- **Singularized variable names**: When renaming a plural `.filter(…)` variable to its singular form, Rslint uses different English singularization rules for some words (for example, `cookies` becomes `cookie` instead of `cooky`) and appends `_` when the singularized name would be `await`, `eval`, or `arguments`.
- **Additional callback side effects**: Inline `.filter(…)` callbacks containing `throw`, `for await…of`, `using` / `await using`, or property reads proven by TypeScript type information to invoke a getter or auto-accessor receive an editor suggestion instead of an automatic fix:

  ```ts
  class Item {
    get id() {
      return 1;
    }
  }
  declare const items: Item[];
  items.filter(x => x.id > 0)[0];
  ```

- **Parenthesizing `let[` assignment targets**: When simplifying an unparenthesized destructuring assignment whose target starts with `let[` (such as `[let[0]] = array.filter(x => x > 0);`), Rslint wraps the rewritten assignment in parentheses (`(let[0] = array.find(x => x > 0));`) to keep the statement valid JavaScript.
- **`using` / `await using` declarations and `typeof` queries**: Rslint skips `.filter(…)` variables declared with `using` or `await using` or referenced in a TypeScript `typeof` type query (such as `const items = array.filter(fn); type T = typeof items; items[0];`).
- **Self-referencing destructuring targets**: When a filtered variable is both indexed inside a destructuring target and destructured itself (such as `const items = array.filter(x => x > 0); [obj[items[0]]] = items;`), Rslint rewrites both occurrences cleanly to `const item = array.find(x => x > 0); obj[item] = item;`.

## References

- [unicorn/prefer-array-find](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-array-find.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-array-find.js)
