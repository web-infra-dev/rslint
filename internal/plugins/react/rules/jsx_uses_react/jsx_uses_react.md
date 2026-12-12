# jsx-uses-react

## Rule Details

Prevent React from being incorrectly marked as unused when JSX is used. This
rule is a no-op for configuration compatibility because native JSX-aware rules
(`no-unused-vars`, `@typescript-eslint/no-unused-vars`,
`no-useless-assignment`, `@typescript-eslint/consistent-type-imports`,
`unicorn/prefer-export-from`, and `block-scoped-var` for TSX) handle implicit
factory references for classic JSX directly, without requiring type information.

For core JavaScript rules (`no-unused-vars` and `no-useless-assignment`),
configuration precedence is file pragmas (`@jsxRuntime`, `@jsxImportSource`,
`@jsx`, `@jsxFrag`), then explicit Rslint settings (`settings.react.runtime`,
`settings.react.pragma`, `settings.react.fragment`), then project compiler
options (`jsx`, `jsxImportSource`, `jsxFactory`, `jsxFragmentFactory`,
`reactNamespace`), then default factories. In bare `preserve` or unconfigured
files with no explicit runtime or factory declaration, these rules require an
explicit classic runtime (such as `settings.react.runtime: "classic"` or
`jsx: "react"`) or a valid factory/fragment declaration to select classic JSX.

For TypeScript-aligned rules (`@typescript-eslint/no-unused-vars`,
`@typescript-eslint/consistent-type-imports`, `unicorn/prefer-export-from`, and
`block-scoped-var` for TSX), explicit project compiler options (`jsx: "react"`,
`"react-jsx"`, `"react-jsxdev"`, `jsxImportSource`, `jsxFactory`,
`jsxFragmentFactory`, or `reactNamespace`) take precedence over `settings.react`
so lint diagnostics and autofixes stay consistent with `tsc`. When `tsconfig.json`
leaves JSX transform selection to a bundler (bare `preserve`, `react-native`, or
unconfigured files), `settings.react` applies, and otherwise these rules
conservatively default to classic `React`.

Automatic JSX does not use classic factories, even if stale factories remain
configured. A fragment factory is read only for shorthand fragments. File
pragmas follow TypeScript's leading block-comment syntax.

Enabling this rule alone does not select classic JSX.

## Original Documentation

- [eslint-plugin-react: jsx-uses-react](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/docs/rules/jsx-uses-react.md)
- [Source code](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/lib/rules/jsx-uses-react.js)
