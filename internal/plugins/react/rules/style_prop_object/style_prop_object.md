# style-prop-object

## Rule Details

Enforce that the `style` prop value is an object. In React, the `style` prop expects a JavaScript object, not a CSS string.

Examples of **incorrect** code for this rule:

```jsx
<div style="color: red" />
<div style={"color: red"} />
```

Examples of **correct** code for this rule:

```jsx
<div style={{ color: 'red' }} />
<div style={styles} />
```

## Options

- `allow`: An array of component names that are allowed to use a non-object `style` prop.

## Limitations

- Detects `<pragma>.createElement(...)` (where `<pragma>` defaults to `React` and can be overridden via a file-level `@jsx` comment pragma or `settings.react.pragma`) as well as bare `createElement(...)` imported or destructured from the pragma module (e.g. `import { createElement } from 'react'`, `const { createElement } = React`, `const createElement = React.createElement`, or `const { createElement } = require('react')`). Aliased imports (e.g. `import { createElement as h } from 'react'`) are not matched, matching upstream.

## Original Documentation

- [eslint-plugin-react: style-prop-object](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/docs/rules/style-prop-object.md)
- [Source code](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/lib/rules/style-prop-object.js)
