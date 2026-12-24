# prefer-enum-initializers

## Rule Details

Require each enum member to have an explicitly initialized value.

TypeScript enum members default to a sequential numeric value when no initializer is provided. Relying on that implicit numbering makes the enum fragile — inserting, deleting, or reordering members silently shifts the numeric value of every later member, which can break code that persisted those numbers (in storage, in a network protocol, in serialized output). Explicit initializers make the value of each member a documented, stable choice. For each uninitialized member, this rule reports a diagnostic and offers three suggestions: initialize to the member's current index, to the index plus one, or to a string matching the member's name.

Examples of **incorrect** code for this rule:

```typescript
enum Direction {
  Up,
  Down,
}

enum Status {
  Open = 1,
  Close,
}
```

Examples of **correct** code for this rule:

```typescript
enum Direction {
  Up = 1,
  Down = 2,
}

enum Status {
  Open = 'Open',
  Close = 'Close',
}

enum Empty {}
```

## Differences from upstream

- **Quoted and computed string enum member names produce valid string initializers.**
  For string-literal member names such as `'Up'` or `"a'b"` (and computed
  string-literal names such as `['Up']`), rslint reuses the string literal
  (`'Up' = 'Up'`, `"a'b" = "a'b"`, `['Up'] = 'Up'`) instead of blindly wrapping
  the raw member text in single quotes, which upstream turns into invalid
  TypeScript (`'Up' = ''Up''`, `TS1357`).

## Original Documentation

- [typescript-eslint: prefer-enum-initializers](https://typescript-eslint.io/rules/prefer-enum-initializers)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.67.0/packages/eslint-plugin/src/rules/prefer-enum-initializers.ts)
