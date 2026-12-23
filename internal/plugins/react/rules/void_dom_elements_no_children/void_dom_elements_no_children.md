# void-dom-elements-no-children

## Rule Details

Prevent void DOM elements (e.g. `<img />`, `<br />`, `<hr />`) from receiving children. Void elements are HTML elements that cannot have any content. Passing children or `dangerouslySetInnerHTML` to these elements is a mistake.

Examples of **incorrect** code for this rule:

```jsx
<br>Children</br>
<img alt="content">Children</img>
<img dangerouslySetInnerHTML={{ __html: 'content' }} />
React.createElement('br', {}, 'children')
React.createElement('br', null, 'children')
```

Examples of **correct** code for this rule:

```jsx
<br />
<img alt="content" />
<div>Children</div>
```

## Limitations

- Detects `<pragma>.createElement(...)` (where `<pragma>` defaults to `React` and can be overridden via a file-level `@jsx` comment pragma or `settings.react.pragma`) as well as bare `createElement(...)` imported or destructured from the pragma module (e.g. `import { createElement } from 'react'`, `const { createElement } = React`, `const createElement = React.createElement`, or `const { createElement } = require('react')`). Aliased imports (e.g. `import { createElement as h } from 'react'`) are not matched, matching upstream.

## Original Documentation

- [eslint-plugin-react: void-dom-elements-no-children](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/docs/rules/void-dom-elements-no-children.md)
- [Source code](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/lib/rules/void-dom-elements-no-children.js)
