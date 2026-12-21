# require-spread-parentheses

Require parentheses around complex spread arguments.

Parentheses make it easier to see which expression a spread applies to. For example, `...enabled && overrides` spreads the result of the entire `enabled && overrides` expression.

This rule checks the outermost expression in array, call, `new`, and object spreads, as well as JSX spread attributes. It covers binary, logical, conditional, assignment, and comma expressions, as well as TypeScript `as`, `satisfies`, and angle-bracket type assertions. It also checks `await` and `yield` expressions except in JSX spread attributes.

This rule is automatically fixable. Any comments between `...` and the argument are kept inside the added parentheses so JSDoc comments do not turn into type assertions. Autofix is skipped when a `@ts-expect-error` or `@ts-ignore` comment appears between `...` and the argument, because inserting `(` can shift the line where TypeScript reports an error.

## Examples

### Incorrect

```jsx
const options = { ...enabled && overrides };
const array = [a, ...condition ? first : second];
fn(...first + second);
const object = { ...await load() };
<Component {...condition && props} />;
```

### Correct

```jsx
const options = { ...(enabled && overrides) };
const array = [a, ...(condition ? first : second)];
fn(...(first + second));
const object = { ...(await load()) };
<Component {...(condition && props)} />;
<Component {...await load()} />;
```

## Options

This rule has no options.

## Differences from upstream

- **Vue Single-File Components**: Rslint lints JavaScript and TypeScript files (including JSX and TSX) and does not lint `.vue` Single-File Components (neither `<script>`/`<script setup>` nor `<template>` blocks, for example `<template><Component :items="[...primary ?? fallback]" /></template>`).
- **Ambiguous top-level `await / ...` autofixes**: When a top-level spread starts with `await` followed by `/` and wrapping it in parentheses would fail to parse under TypeScript's file-format rules (for example, `const await = 2; console.log(...await / 2 && [1], 4 / -2);` in a `.cjs` file, or `const obj = { ...await /a, b: 1/g };` in an ES module without `import`/`export`), rslint reports the spread at the exact runtime expression range but skips autofixing it instead of introducing a parse error.

## References

- [unicorn/require-spread-parentheses](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/require-spread-parentheses.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/require-spread-parentheses.js)
