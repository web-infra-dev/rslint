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
- **Legacy regular expression escapes**: Without the `u` or `v` flag, Rslint follows JavaScript's legacy regular expression escape rules when checking whether a regular expression can match an empty string. For example, `/\k<x>/g` (when the pattern has no named capturing groups) and `/\400?/g` (parsed as the two-digit octal escape `\40` followed by an optional literal `0?`) are recognized as non-empty and reported and fixed.
- **Primitive constants, `namespace` and `enum` bindings, `with` scopes, and `eval`**: When resolving `string` and `new RegExp()` arguments, Rslint only evaluates primitive `const` expressions declared before use (or a direct regular expression literal passed to `new RegExp()`). Loops that depend on forward-declared bindings (for example, `function run() { const regexp = /foo/g; let match; while ((match = regexp.exec(string)) !== null) {} } const string = 'foo';`), `let` or `var` bindings (such as `let raw = 'foo'; const string = raw;` or `let flags = 'g'; const regexp = new RegExp('foo', flags);`), non-primitive bindings such as arrays, objects, or `RegExp` aliases (such as `` const flags = ['g']; const regexp = new RegExp('foo', `${flags}`); `` or `const inner = /foo/g; const regexp = new RegExp(inner);`), exported TypeScript `namespace` members, bindings shadowed by merged or augmented `namespace` or `enum` declarations (and when linting without type information, outer or global bindings inside mergeable `namespace` or `enum` blocks), bindings crossing a `with` statement, or loops in a scope containing a direct `eval()` call are skipped.
- **Calls, property reads, and tagged templates in initializers**: Rslint skips loops where `string` or a `new RegExp()` argument depends on a call (such as `String('foo foo')`, `'foo foo'.toUpperCase()`, `['foo', 'foo'].join(' ')`, or `Object.freeze(/foo/g)`), a property read, or a tagged template (such as `` String.raw`foo` ``).
- **Ambient and `using` declarations**: Rslint skips loops backed by ambient declarations (`declare let match;`, `declare const string`, or declarations inside `declare namespace`) or `using` / `await using` declarations for `regexp`.

## Options

This rule has no options.

## References

- [unicorn/prefer-string-match-all](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-string-match-all.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-string-match-all.js)
