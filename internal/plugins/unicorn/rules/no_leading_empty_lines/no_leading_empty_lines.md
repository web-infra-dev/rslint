# no-leading-empty-lines

## Rule Details

Disallow empty lines at the beginning of a file.

A line is considered empty when it contains only spaces or tabs followed by an LF (`\n`), CRLF (`\r\n`), or CR (`\r`) line ending.

Examples of **incorrect** code for this rule:

```js lineNumbers

// Leading empty line above
const value = 1;
```

```js lineNumbers


// Leading empty lines above
const value = 1;
```

Examples of **correct** code for this rule:

```js lineNumbers
const value = 1;
```

```js lineNumbers
  const value = 1;
```

```js lineNumbers
// Comment

const value = 1;
```

This rule is automatically fixable. The fix removes all complete leading empty lines in a single edit while preserving the indentation of the first non-empty line, any leading byte order mark (BOM), comments, and empty lines inside multiline strings or template literals. Empty files and whitespace-only files without a line ending are allowed.

## Options

This rule has no options.

## Differences from upstream

- **Supported file types**: Rslint checks JavaScript and TypeScript files (`.js`, `.mjs`, `.cjs`, `.jsx`, `.ts`, `.tsx`, `.mts`, `.cts`, including `.d.ts`, `.d.mts`, and `.d.cts` declaration files). Upstream also checks non-JavaScript files such as CSS, HTML, JSON, JSONC, JSON5, Markdown, SOML, TOML, YAML, Vue, and Svelte.
- **Inline rule-configuration comments**: Leading empty lines before an inline `/* eslint unicorn/no-leading-empty-lines: off */` comment are still reported in Rslint (for example, a file starting with an empty line followed by `/* eslint unicorn/no-leading-empty-lines: off */`), whereas upstream allows that file. Disable the rule for the file in your Rslint configuration instead.
- **Consecutive leading `U+FEFF` characters**: Rslint treats only the first leading `U+FEFF` as the file's byte order mark (BOM) and keeps any second `U+FEFF` as content on line 1. As a result, a file starting with `\uFEFF\uFEFF\nconst value = 1;` is allowed (and `\uFEFF\n\uFEFF\nconst value = 1;` fixes to `\uFEFF\uFEFF\nconst value = 1;`), whereas in JavaScript and TypeScript files upstream fixes both examples to `\uFEFFconst value = 1;`, keeping one BOM and removing the leading empty lines.

## Original Documentation

- [eslint-plugin-unicorn: no-leading-empty-lines](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-leading-empty-lines.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-leading-empty-lines.js)
