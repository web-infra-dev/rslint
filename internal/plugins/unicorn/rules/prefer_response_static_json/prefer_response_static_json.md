# prefer-response-static-json

Prefer `Response.json(data, init)` when constructing a response from a single call to `JSON.stringify(data)`. The static method serializes the value and supplies a JSON content type when the caller has not provided one.

## Examples

### Incorrect

```js
new Response(JSON.stringify({ ok: true }), { status: 201 });
```

### Correct

```js
Response.json({ ok: true }, { status: 201 });
```

Calls using a replacer or indentation are ignored. A diagnostic has no automatic fix if removing the call would discard a comment, evaluating later arguments could have side effects, or the value is visibly unsuitable for `Response.json`, such as `undefined` or a function.

## Differences from upstream

Rslint keeps the diagnostic and skips the automatic fix in three additional cases.

- A local binding shadows `Response` or `JSON`. A local constructor may lack a `json` method, and a custom serializer may change the response body.
- The value is a call to the global `Symbol()`. For example, `JSON.stringify(Symbol('x'))` returns `undefined`, while `Response.json(Symbol('x'))` throws.
- A later argument reads a property, as in `new Response(JSON.stringify(data), { status: opts.status })`. The rewrite would run a possible getter before serializing `data`.

## Options

This rule has no options.

## References

- [unicorn/prefer-response-static-json](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-response-static-json.md)
