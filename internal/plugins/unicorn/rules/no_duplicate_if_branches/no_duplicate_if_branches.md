# no-duplicate-if-branches

## Rule Details

Disallow duplicate adjacent branches in `if` chains.

When two adjacent branches in an `if`/`else if`/`else` chain have the same body, the condition that chooses between them is often redundant. This is usually a copy-paste mistake or an incomplete refactor.

This rule compares adjacent branch bodies that have the same tokens and AST structure. It ignores comments, formatting, empty statements directly in the branch body, and optional trailing semicolons unless they change how the code is parsed, but it does not try to prove semantic equivalence. For example, semantically equivalent code with different tokens (such as `'unicorn'` vs `"unicorn"`, or `foo.bar()` vs `foo['bar']()`) is not reported. Empty branches are ignored.

Only adjacent branches are compared. Non-adjacent duplicate bodies can be legitimate fallback behavior.

This rule only checks `if` chains. It does not check `switch` cases or ternary expressions.

Examples of **incorrect** code for this rule:

```javascript
if (isAdmin) {
  showDashboard();
  loadStats();
} else {
  showDashboard();
  loadStats();
}
```

```javascript
if (value === 'a') {
  doThing();
} else if (value === 'b') {
  doThing();
}
```

Examples of **correct** code for this rule:

```javascript
if (isAdmin) {
  showDashboard();
  loadStats();
} else {
  showLogin();
}
```

```javascript
if (value === 'a' || value === 'b') {
  doThing();
}
```

## Options

This rule has no options.

## Original Documentation

- [eslint-plugin-unicorn: no-duplicate-if-branches](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-duplicate-if-branches.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-duplicate-if-branches.js)
