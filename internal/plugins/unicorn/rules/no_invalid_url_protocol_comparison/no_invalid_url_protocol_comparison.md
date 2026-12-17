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

## References

- [unicorn/no-invalid-url-protocol-comparison](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-invalid-url-protocol-comparison.md)
