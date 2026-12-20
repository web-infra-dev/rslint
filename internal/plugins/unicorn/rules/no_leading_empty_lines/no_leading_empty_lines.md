# no-leading-empty-lines

Disallow empty lines at the beginning of a file.

A line is considered empty when it contains only spaces or tabs followed by an LF (`\n`), CRLF (`\r\n`), or CR (`\r`) line ending.

## Examples

### Incorrect

```js

const value = 1;
```

```js


// Comment
const value = 1;
```

### Correct

```js
const value = 1;
```

```js
  const value = 1;
```

```js
// Comment

const value = 1;
```

This rule is automatically fixable. The fix removes all complete leading empty lines in a single edit while preserving the indentation of the first non-empty line, any leading byte order mark (BOM), comments, and empty lines inside multiline strings or template literals. Empty files and whitespace-only files without a line ending are allowed.

## Differences from upstream

- **Supported file types**: Rslint checks JavaScript and TypeScript files (`.js`, `.mjs`, `.cjs`, `.jsx`, `.ts`, `.mts`, `.cts`, `.tsx`, `.d.ts`). Upstream also checks non-JavaScript files such as CSS, HTML, JSON, Markdown, SOML, TOML, YAML, Vue, and Svelte.
- **Inline rule-configuration comments**: Leading empty lines before an inline `/* eslint unicorn/no-leading-empty-lines: off */` comment are still reported in Rslint (for example, `\n/* eslint unicorn/no-leading-empty-lines: off */\nconst value = 1;`), whereas upstream allows that file. Disable the rule for the file in your Rslint configuration instead.

## Options

This rule has no options.

## References

- [unicorn/no-leading-empty-lines](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-leading-empty-lines.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-leading-empty-lines.js)
