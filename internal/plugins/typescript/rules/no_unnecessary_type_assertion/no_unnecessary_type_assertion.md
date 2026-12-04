# no-unnecessary-type-assertion

## Rule Details

This rule reports unnecessary assertions, including `as`, angle-bracket assertions, and non-null assertions (`!`).

Examples of **incorrect** code for this rule:

```typescript
const foo = 3;
const bar = foo!; // foo is already non-nullable

declare const value: number;
const num = value as number; // already a number
```

Examples of **correct** code for this rule:

```typescript
const foo: number | undefined = getValue();
const bar = foo!; // non-null assertion is meaningful

const value = someUnknown as string; // type narrowing

const x = 3 as const;
```

## Options

| Option | Default | Description |
| --- | --- | --- |
| `typesToIgnore` | `[]` | Skip `as` and angle-bracket assertions for the listed type names. |
| `checkLiteralConstAssertions` | `false` | Also check for unnecessary `as const` assertions on literal values. |

## Differences from upstream

Rslint keeps assertions that your code relies on — including assertions that preserve inferred types, overload selection, or control-flow narrowing — so running `--fix` does not introduce new type errors or change behavior.

Some assertions are reported without an automatic fix, so their diagnostics remain after `--fix`. This includes generic calls that need explicit type arguments and certain assertions split across lines with comments.

For an assertion on a generic call without explicit type arguments:

- When removing the assertion does not change the call's inferred type or selected overload, Rslint removes it with `--fix` instead of asking you to add explicit type arguments:

  ```typescript
  declare function count<T>(value: T): number;
  const total = count('value') as number; // fixed to `count('value')`
  ```

- Rslint only asks you to add explicit type arguments when the call actually matches a generic signature whose return type uses those type arguments, including optional calls such as `db?.list() as Item[] | undefined`. If an assertion on an overloaded call is needed to keep the right overload selected, Rslint leaves it in place instead of suggesting invalid type arguments.

## Original Documentation

- [typescript-eslint: no-unnecessary-type-assertion](https://typescript-eslint.io/rules/no-unnecessary-type-assertion)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.74.0/packages/eslint-plugin/src/rules/no-unnecessary-type-assertion.ts)
