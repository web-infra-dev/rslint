# no-top-level-assignment-in-function

## Rule Details

Disallow assigning to top-level variables from inside functions.

Assigning to top-level variables from inside functions creates hidden shared state. A function can then change the result of later calls, or break when it becomes recursive, reentrant, or async.

Keep state local to the function, pass it explicitly, return it, or put intentional shared state in an object. If you truly need a module-level cache or other shared state, use a disable comment.

This rule only reports direct writes to top-level bindings declared in the current file. It ignores property mutations, variables declared in non-top-level outer scopes, and undeclared or configured globals.

Examples of **incorrect** code for this rule:

```javascript
let cache;

function build() {
  cache = new Map();
}
```

```javascript
let index = 0;

const next = () => index++;
```

Examples of **correct** code for this rule:

```javascript
function build() {
  const cache = new Map();
}
```

```javascript
const state = {
  index: 0,
};

const next = () => state.index++;
```

## Options

This rule has no options.

## Differences from upstream

- **Destructuring assignments with default values**: Rslint reports a single diagnostic on the target variable when a destructuring assignment also has a default value, whereas `eslint-plugin-unicorn` v81.0.2 reports duplicate diagnostics on the same identifier (two for a single default value):

  ```javascript
  let cache;
  function build(object) {
    ({ cache = new Map() } = object);
  }
  ```

- **Type-only TypeScript declarations**: Assigning to a type-only (non-instantiated) `namespace` (such as `namespace N { export type T = number; }`) or to a global name declared only by an `interface` or `type` alias in a script file (such as `interface Map<K, V> {}` or `type Map = number;`) is ignored in Rslint because those declarations do not introduce a runtime variable, whereas `eslint-plugin-unicorn` v81.0.2 reports them.
- **Type assertions in assignment targets**: When a destructuring or `for-in`/`for-of` target contains a TypeScript type assertion (such as `[cache as T] = values` or `for ((cache as T) of values) {}`), Rslint reports only the assigned variable `cache` and does not also report a same-named top-level variable `T` appearing in the type position.
- **`arguments` in non-arrow function parameter defaults**: In non-strict script files that declare a top-level `arguments` variable, assigning to `arguments` in a non-arrow function's parameter default (such as `let arguments; function f(x = (arguments = [])) {}`) targets the function's own `arguments` binding and is ignored in Rslint, whereas `eslint-plugin-unicorn` v81.0.2 reports it.

## Original Documentation

- [eslint-plugin-unicorn: no-top-level-assignment-in-function](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-top-level-assignment-in-function.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-top-level-assignment-in-function.js)
