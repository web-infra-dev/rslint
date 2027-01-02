# prefer-string-repeat

Prefer `String.prototype.repeat()` when a string consists of several copies of the same whitespace character. The repetition count is easier to review in code.

## Examples

### Incorrect

```js
const indent = '    ';
const separator = '\n\n\n';
```

### Correct

```js
const indent = ' '.repeat(4);
const separator = '\n'.repeat(3);
```

Mixed whitespace, tagged templates, directives, inline snapshots and positions that require a literal are ignored. The rule also leaves literals under TypeScript const assertions and `satisfies` expressions intact.

In TypeScript and JavaScript with type annotations or type checking, the rule offers a suggestion because a call to `repeat` can widen the literal type to `string`. Other JavaScript files receive an automatic fix.

## Options

`minimumRepetitions` defaults to `3` and accepts integers of at least `2`. Set it to `4` to allow three spaces.

```json
{
  "unicorn/prefer-string-repeat": ["error", { "minimumRepetitions": 4 }]
}
```

## Differences from upstream

Unlike eslint-plugin-unicorn v81.0.2, this rule also preserves inline snapshots with property matchers, messages, `.resolves`, `.rejects`, or `toThrowErrorMatchingInlineSnapshot`. A snapshot update can replace just the literal and leave `.repeat()` applied to the new snapshot.

## References

- [unicorn/prefer-string-repeat](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-string-repeat.md)
