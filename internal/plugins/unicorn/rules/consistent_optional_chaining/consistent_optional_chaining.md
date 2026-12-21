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

- **Private field or method accesses on the right-hand side**: Rslint skips expressions where adding optional chaining would place `?.` directly before a private field or method (which TypeScript disallows), whereas `eslint-plugin-unicorn` v81.0.2 reports them and suggests `?.#`:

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

- **Removing optional chaining on TypeScript instantiation element accesses**: When removing `?.` from an unparenthesized instantiation expression followed by bracket access (such as `foo.bar && foo<T>?.[baz]`), Rslint parenthesizes the base in its suggestion (`foo.bar && (foo<T>)[baz]`) so the code stays a valid element access instead of parsing as a comparison or syntax error (`foo<T>[baz]`), whereas `eslint-plugin-unicorn` v81.0.2 suggests `foo.bar && foo<T>[baz]`.
- **Removing optional chaining when `||` can fall through to an isolated optional chain**: When the left operand of `||` can short-circuit on a nullish prefix and removing `?.` on the right operand would leave the lookup outside an isolated optional chain (for example, `o?.user.name || (o?.user)?.email` or `o?.f.length || o?.f<number>?.["name"]`), Rslint still reports the inconsistency but withholds the suggestion so it does not turn a short-circuit into a runtime `TypeError`. Continuous optional chains (such as `o?.user.name || o?.user?.email`) still receive suggestions.
- **Computed keys calling primitive prototype methods**: Rslint recognizes literals and supported constant string and array method calls as equivalent base keys (such as `users["cafe\u0301".normalize()]?.first || users["café"].last` and `rows[1].name && rows[["a", "b"].indexOf("b")]?.id`), but leaves calls on primitive methods such as `rows[1].x && rows[(1).toString()]?.y` unreported, whereas `eslint-plugin-unicorn` v81.0.2 reports them.

## Original Documentation

- [eslint-plugin-unicorn: consistent-optional-chaining](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/consistent-optional-chaining.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/consistent-optional-chaining.js)
