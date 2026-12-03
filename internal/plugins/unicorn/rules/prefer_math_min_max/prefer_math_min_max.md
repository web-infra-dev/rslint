# prefer-math-min-max

## Rule details

Prefer `Math.min()` and `Math.max()` for ternaries that compare two values and
return one of those same values.

In TypeScript, this rule only reports comparisons when both operands are known
to be numbers. Enable typed linting to recognize inferred types, such as
callback parameters. Without type information, the rule relies on explicit
annotations and locally recognizable numeric expressions.

In JavaScript, unknown operand types are allowed, while recognized non-number
values such as strings, booleans, arrays, objects, `Date`, `BigInt`, `null`,
and `undefined` are skipped.

Examples of **incorrect** code for this rule

```javascript
height > 50 ? 50 : height;
height < 50 ? 50 : height;
```

Examples of **correct** code for this rule

```javascript
Math.min(height, 50);
Math.max(height, 50);
```

## Fixes and suggestions

The rule offers editor suggestions because the replacement can change the
result for `NaN`, signed zero, or values that need numeric coercion. When `a`
is `NaN`, `a > b ? a : b` returns `b` while `Math.max(a, b)` returns `NaN`.

Suggestions are limited to simple expressions without side effects. Comparisons
involving calls, mutations, spreads, JSX, constructed values, or comments
between operands are reported without a suggestion.

## Options

This rule has no options.

## Differences from upstream

- Rslint reports without a suggestion when `Math` is shadowed or disabled in
  `languageOptions.globals`, whereas upstream still offers a `Math.min()` or
  `Math.max()` suggestion.

  ```javascript
  function cap(Math, height) {
    return height > 50 ? 50 : height;
  }
  ```

- When a variable is initialized from a nullable or optional number with a
  numeric fallback (`??`, `||`), the fallback guarantees a number at runtime, so
  Rslint still reports the comparison. Rslint also reports variables initialized
  with a compile-time non-null assertion (`!`), consistent with inline `input!`
  comparisons. Upstream skips both forms when assigned to a variable, even with
  type checking enabled or an explicit `: number` annotation.

  ```typescript
  export function largest(input?: number) {
    const value = input ?? 0;
    return value > 0 ? value : 0;
  }
  ```

## Original documentation

- [Upstream documentation](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v80.0.0/docs/rules/prefer-math-min-max.md)
- [Upstream source](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v80.0.0/rules/prefer-math-min-max.js)
