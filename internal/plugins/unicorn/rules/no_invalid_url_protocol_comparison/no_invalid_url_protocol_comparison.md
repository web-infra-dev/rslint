# no-invalid-url-protocol-comparison

Checks comparisons against `URL.protocol`. The getter returns a lowercase scheme including the trailing colon. Comparing it with `"https"` or `"HTTPS:"` can silently miss a match.

## Examples

### Incorrect

```js
const url = new URL(location.href);
if (url.protocol === 'HTTPS') {
  connect(url);
}
['http', 'https'].includes(url.protocol);
```

### Correct

```js
const url = new URL(location.href);
if (url.protocol === 'https:') {
  connect(url);
}
['http:', 'https:'].includes(url.protocol);
```

The rule also checks switch labels, `indexOf`, `lastIndexOf`, and `new Set([...]).has(...)`. It reports a conflicting switch label without fixing it when normalization would create a duplicate case.

## Options

This rule has no options.

## Differences from upstream

Unlike eslint-plugin-unicorn v81.0.2, this rule skips `new Set([...]).has(...)` when a local declaration, parameter, or import shadows `Set`. A custom collection can compare schemes without a trailing colon.

The rule also recognizes `URL` and `Set` constructors wrapped in TypeScript assertions, such as `new (URL as typeof URL)(input)`, without requiring type information.

## References

- [unicorn/no-invalid-url-protocol-comparison](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-invalid-url-protocol-comparison.md)
