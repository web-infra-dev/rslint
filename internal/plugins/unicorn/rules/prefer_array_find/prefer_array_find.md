# prefer-array-find

Prefer `.find(…)` and `.findLast(…)` over extracting the first or last element from `.filter(…)`.

[`Array#find()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/find) and [`Array#findLast()`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array/findLast) stop iterating as soon as a match is found and avoid allocating an intermediate filtered array.

This rule checks `.filter(…)[0]`, `.filter(…).shift()`, `.filter(…).at(0)`, single-element array destructuring declarations and unused assignments, variables initialized with `.filter(…)` whose only references read index `0` or destructure the first element, and—when `checkFromLast` is enabled—`.filter(…).pop()`, `.filter(…).at(-1)`, `.filter(…).slice(-1)[0]`, `.filter(…).slice(-1).pop()`, and `.filter(…).slice(-1).shift()`.

Receivers known to be non-indexed collections (such as `Map`, `Set`, `ReadonlySet`, or strings, including via TypeScript annotations or JSDoc) are skipped; arrays and typed arrays are checked.

When the `.filter(…)` callback is an inline function without side effects, the rule offers an automatic fix. When the callback is not an inline function expression or may have side effects, it offers an editor suggestion instead, because `.filter()` invokes the callback for every element in ascending order whereas `.find()` and `.findLast()` stop as soon as a match is found (with `.findLast()` iterating in reverse).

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

Examples of **correct** code with `{ "checkFromLast": false }`:

```js
/* eslint unicorn/prefer-array-find: ["error", { "checkFromLast": false }] */

const last = array.filter(x => isUnicorn(x)).pop();
const last = array.filter(x => isUnicorn(x)).at(-1);
```

## Differences from upstream

- **Singularized variable names**: When renaming a plural `.filter(…)` variable to its singular form, Rslint uses different English singularization rules for some words (for example, `cookies` becomes `cookie` instead of `cooky`). For hoisted `var` declarations, Rslint checks the enclosing function or script scope (including sibling blocks). For all renamed bindings, Rslint avoids colliding with ambient TypeScript script globals, built-in TypeScript utility type names, classic JSX factories, or global value properties (`undefined`, `NaN`, `Infinity`, `globalThis`).
- **Additional callback side effects and uncalled nested functions**: Inline `.filter(…)` callbacks containing `throw`, `for…of`, expression-target `for…in`, array destructuring or rest bindings (`[a]`, `[...rest]`, `{...rest}`), JSX elements/fragments/spreads, `with`, `debugger`, decorators, `using` / `await using`, inline implicit conversion hooks (`valueOf`, `toString`, `Symbol.toPrimitive`, `Symbol.hasInstance`) with side effects, or property reads (including object destructuring) known to invoke a getter or auto-accessor receive an editor suggestion instead of an automatic fix:

  ```ts
  class Item {
    get id() {
      return 1;
    }
  }
  declare const items: Item[];
  items.filter(({ id }) => id > 0)[0];
  ```

  Conversely, spreads and tagged templates inside uncalled nested arrow functions, function expressions, or methods (such as `values.filter(x => { const f = () => [...x]; return x > 0; })[0]`) do not block automatic fixes.

- **Sparse arrays and evaluation-order-sensitive destructuring targets**: Rslint offers an editor suggestion instead of an automatic fix when `.filter(…)` is called on a syntactically sparse array literal (including through TypeScript assertions such as `[, 2] as const`) or `Array(n)` / `new Array(n)` constructor (because `.filter()` skips holes while `.find()` / `.findLast()` visit them as `undefined`), or when unwrapping a member-access destructuring assignment (`[pick().x] = arr.filter(…)` or `[box.value] = rows().filter(…)`) could change evaluation order.
- **Incompatible replacement methods in TypeScript**: When TypeScript's type for the selected replacement method (`.find()` or `.findLast()`) is missing, optional, or rejects the `.filter(…)` arguments—for example, `TypedArray#find` (including intersections and extending interfaces) requires a `boolean` return while `.filter()` accepts `any` (whereas `TypedArray#findLast` accepts `unknown`), a second argument has an incompatible type, or a project's `lib` omits `findLast`—Rslint offers an editor suggestion instead of an automatic fix.
- **Destructuring assignments and spacing**: Rslint also checks unused destructuring assignments inside comma expressions in `for` initializers and updates (such as `for (prep(), [a] = array.filter(x => x > 0); a; ) {}`), parenthesizes unparenthesized targets that start with declaration-like syntax (`[let[0]] = array.filter(x => x > 0);`) or are TypeScript assertions (`[first as T] = array.filter(x => x > 0);` → `(first as T) = array.find(x => x > 0);`), inserts spaces when removing `[` after `else` / `do` or removing `[0]` directly before `in`, `instanceof`, `as`, or `satisfies`, and rewrites self-referencing targets cleanly (`const items = array.filter(x => x > 0); [obj[items[0]]] = items;` → `const item = array.find(x => x > 0); obj[item] = item;`).
- **Additional variable declaration guards**: Rslint skips `.filter(…)` variables declared with `using` / `await using`, initialized in a `for (var items = … in obj)` header, shadowed by an enclosing `catch` parameter of the same name, declared or referenced inside `with`, placed in a scope containing direct `eval(…)`, hoisted `var` declarations that may be unassigned at a reference, referenced through optional `items?.[0]`, or merged with a cross-file global declaration.

## References

- [unicorn/prefer-array-find](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-array-find.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-array-find.js)
