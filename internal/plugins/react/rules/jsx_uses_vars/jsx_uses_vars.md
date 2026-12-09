# jsx-uses-vars

## Rule Details

Prevent variables used in JSX from being incorrectly marked as unused. This rule is a no-op for configuration compatibility because native rules (`no-unused-vars`, `@typescript-eslint/no-unused-vars`, `no-useless-assignment`, and other scope-aware rules) recognize JSX component references directly at the syntax and scope level, without requiring type information.

## Original Documentation

- [eslint-plugin-react: jsx-uses-vars](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/docs/rules/jsx-uses-vars.md)
- [Source code](https://github.com/jsx-eslint/eslint-plugin-react/blob/v7.37.5/lib/rules/jsx-uses-vars.js)
