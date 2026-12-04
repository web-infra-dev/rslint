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

Rslint keeps assertions that your code relies on. This helps avoid new type errors, lost type information, or changes in behavior after running `--fix`.

Some assertions are reported without an automatic fix, so their diagnostics remain after `--fix`. This includes certain assertions split across lines with comments. The rule leaves these assertions in place to preserve your program's behavior.

For an assertion on a generic call without explicit type arguments:

- When the call's return type does not depend on the call's own type parameters (for example, a primitive, plain object/function type, or an outer type parameter) and no other applicable generic overload could be affected, Rslint reports the assertion as redundant and removes it with `--fix`, rather than asking for explicit type arguments without an automatic fix:

  ```typescript
  declare function count<T>(value: T): number;
  const total = count('value') as number; // fixed to `count('value')`
  ```

- When an optional call is made on a nullable receiver or function (such as `db?.list() as ...` or `fn?.() as ...` where `db` or `fn` may be `undefined`) whose return type may depend on its type parameters, Rslint still asks you to specify explicit type arguments rather than automatically removing the assertion.

## Original Documentation

- [typescript-eslint: no-unnecessary-type-assertion](https://typescript-eslint.io/rules/no-unnecessary-type-assertion)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.74.0/packages/eslint-plugin/src/rules/no-unnecessary-type-assertion.ts)
