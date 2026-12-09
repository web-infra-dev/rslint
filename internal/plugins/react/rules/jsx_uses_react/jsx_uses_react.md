# jsx-uses-react

## Rule Details

Prevent React from being incorrectly marked as unused when JSX is used. This
rule is a no-op for configuration compatibility because native JSX-aware rules
(`no-unused-vars`, `@typescript-eslint/no-unused-vars`,
`no-useless-assignment`, `@typescript-eslint/consistent-type-imports`,
`unicorn/prefer-export-from`, and `block-scoped-var` for TSX) handle implicit
factory references for classic JSX directly, without requiring type information.

Configuration precedence is file pragmas (`@jsxRuntime`, `@jsxImportSource`,
`@jsx`, `@jsxFrag`), then explicit Rslint settings (`settings.react.runtime`,
`settings.react.pragma`, `settings.react.fragment`), then project compiler
options (`jsx`, `jsxImportSource`, `jsxFactory`, `jsxFragmentFactory`,
`reactNamespace`), then default factories. File `@jsxRuntime` and
`@jsxImportSource` override `settings.react.runtime`; an explicit
`settings.react.runtime` overrides the project's JSX mode in either direction.

In bare `preserve` or unconfigured files with no explicit runtime or factory
declaration, core `no-unused-vars` and `no-useless-assignment` require an
explicit classic runtime (such as `settings.react.runtime: "classic"` or
`jsx: "react"`) or a valid factory/fragment declaration to select classic JSX,
whereas TypeScript-aligned rules (`@typescript-eslint/no-unused-vars`,
`@typescript-eslint/consistent-type-imports`, `unicorn/prefer-export-from`, and
`block-scoped-var` for TSX) conservatively default to classic `React` unless an
automatic runtime is selected.

Automatic JSX does not use classic factories, even if stale factories remain
configured. A fragment factory is read only for shorthand fragments. File
pragmas follow TypeScript's leading block-comment syntax.

Enabling this rule alone does not select classic JSX.

## Original Documentation

- [eslint-plugin-react: jsx-uses-react](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/docs/rules/jsx-uses-react.md)
- [Source code](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/lib/rules/jsx-uses-react.js)
