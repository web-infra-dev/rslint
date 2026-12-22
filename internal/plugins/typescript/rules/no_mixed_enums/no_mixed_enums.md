# no-mixed-enums

## Rule Details

Disallows enums that mix string and number member values. TypeScript enums can contain either string values or number values, but mixing both types in a single enum declaration can lead to confusing behavior. For example, number enum members have reverse mappings while string enum members do not. This rule ensures all members in an enum use the same type of initializer.

Examples of **incorrect** code for this rule:

```typescript
enum Status {
  Active = 0,
  Inactive = 'inactive',
}

enum Mixed {
  A = 0,
  B = 1,
  C = 'c',
}
```

Examples of **correct** code for this rule:

```typescript
enum Status {
  Active = 0,
  Inactive = 1,
}

enum Color {
  Red = 'red',
  Blue = 'blue',
  Green = 'green',
}

enum Direction {
  Up,
  Down,
  Left,
  Right,
}
```

## Differences from Upstream

When an enum is split across multiple declarations in an imported module and its first declaration is empty (for example, `export enum E {}` followed by `export enum E { A = 'a' }`), a `declare module` augmentation adding a conflicting member type (`enum E { B = 1 }`) is reported by rslint. Upstream only checks the symbol's `valueDeclaration` and skips the empty declaration without scanning subsequent enum declarations in the imported module.

## Original Documentation

- [typescript-eslint: no-mixed-enums](https://typescript-eslint.io/rules/no-mixed-enums)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.67.0/packages/eslint-plugin/src/rules/no-mixed-enums.ts)
