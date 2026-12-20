# consistent-optional-chaining

## Rule Details

Enforce consistent optional chaining for same-base member access in logical expressions.

Using optional chaining consistently for the same base makes nullish behavior easier to see and avoids visually similar expressions that handle missing values differently.

This rule intentionally handles only direct member access on both sides of `&&` or `||`. It does not rewrite broad truthiness checks like `foo && foo.bar` to `foo?.bar`, because that can change runtime values.

Examples of **incorrect** code for this rule:

```javascript
foo?.bar || foo.baz;
```

```javascript
foo.bar || foo?.baz;
```

```javascript
foo?.bar && foo?.baz;
```

```javascript
foo.bar && foo?.baz;
```

Examples of **correct** code for this rule:

```javascript
foo?.bar || foo?.baz;
```

```javascript
foo.bar || foo.baz;
```

```javascript
foo?.bar && foo.baz;
```

```javascript
foo.bar && foo.baz;
```

This rule provides editor suggestions to add or remove optional chaining on the right-hand member access. Suggestions are omitted when comments appear inside the replaced member access operator.

## Options

This rule has no options.

## Differences from upstream

- **Private identifier accesses on the right-hand side**: Rslint skips expressions where adding optional chaining would place `?.` directly before a private field or method (which TypeScript disallows), whereas `eslint-plugin-unicorn` v81.0.2 reports them and suggests `?.#`:

  ```javascript
  class Example {
    #baz;

    read(foo) {
      // Skipped in Rslint
      return foo?.bar || foo.#baz;
    }
  }
  ```

  Optional chaining after a private field base (such as `foo.#a?.bar || foo.#a.baz`) is still reported.

## Original Documentation

- [eslint-plugin-unicorn: consistent-optional-chaining](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/consistent-optional-chaining.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/consistent-optional-chaining.js)
