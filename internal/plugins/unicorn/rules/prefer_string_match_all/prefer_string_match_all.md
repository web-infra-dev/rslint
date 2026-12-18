# prefer-string-match-all

Prefer `String#matchAll()` over `RegExp#exec()` loops when collecting every match from a string.

`String#matchAll()` expresses iterating over all matches directly and avoids declaring a loop variable and manually checking `exec()` results in a `while` condition.

## Examples

### Incorrect

```js
const regexp = /foo/g;
const string = 'foo bar foo';
let match;
while ((match = regexp.exec(string)) !== null) {
  console.log(match);
}
```

### Correct

```js
const regexp = /foo/g;
const string = 'foo bar foo';
for (const match of string.matchAll(regexp)) {
  console.log(match);
}
```

This rule only reports `while` loops immediately preceded by an uninitialized `let` declaration for the match variable, calling `.exec()` on a global regular expression declared in the same scope as the loop that cannot match an empty string, with a statically known `const` string variable. Loops where the regular expression is referenced elsewhere, or where the match variable is used outside the loop, reassigned in the loop body, or captured by a nested function or class body, are ignored.

Automatic fixes are withheld when replacing the `let` declaration and `while` header would discard a comment.

## Differences from upstream

- **ES2025 inline modifier groups**: Rslint analyzes inline modifier groups such as `(?i:foo)` when checking whether a regular expression can match an empty string. For example, `const regexp = new RegExp('(?i:foo)', 'g')` is reported and fixed, whereas empty-matching modifier groups such as `new RegExp('(?i:)', 'g')` are still skipped.
- **Forward declarations, mutable bindings, and `with` scopes**: Rslint skips loops where `regexp`, `string`, or a binding referenced by `string`'s initializer is declared after the loop (for example, `function run() { const regexp = /foo/g; let match; while ((match = regexp.exec(string)) !== null) {} } const string = 'foo';`), where `string`'s initializer reads a `let` or `var` binding (such as `let raw = 'foo'; const string = raw;`), where a value referenced by `string` or `new RegExp()` is passed to a function that could mutate it, or where an intervening `with` statement can shadow `string`.
- **Ambient and `using` declarations**: Rslint skips loops backed by ambient `declare let match;` declarations or `using` / `await using` declarations for `regexp`.

## Options

This rule has no options.

## References

- [unicorn/prefer-string-match-all](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-string-match-all.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-string-match-all.js)
