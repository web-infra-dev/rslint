# no-base-to-string

## Rule Details

Require `.toString()` and `.toLocaleString()` to only be called on objects which provide useful information when stringified. JavaScript calls `toString()` implicitly in string contexts such as template literals and string concatenation. The default `Object.prototype.toString()` returns `"[object Object]"`, which is rarely useful.

This rule uses type information to detect when a value will use the base `Object.prototype.toString()` and flags string concatenation, template literals, explicit `.toString()`/`.toLocaleString()` calls, `String()` calls, and `.join()` on arrays containing such types.

Examples of **incorrect** code for this rule:

```typescript
class MyClass {}
const obj = new MyClass();

`Value: ${obj}`;
'' + obj;
obj.toString();
[obj].join(',');
```

Examples of **correct** code for this rule:

```typescript
`Value: ${'str'}`;
'' + 42;

class MyClass {
  toString() {
    return 'MyClass';
  }
}
`Value: ${new MyClass()}`;
```

## Options

- `checkUnknown` (`boolean`, default `false`): Whether to also check values of type `unknown` and unconstrained type parameters.
- `ignoredTypeNames` (`string[]`, default `["Error", "RegExp", "URL", "URLSearchParams"]`): Type names to ignore. Matches the bare declaration name for a generic type directly on the value, and matches inherited base types by their displayed type name (for example, `Error` for a subclass of `Error`, or `Base<string>` for a subclass of `Base<string>`).

## Differences from upstream

- For `String(...)` calls, rslint checks both the current file's value-space lexical bindings and whether the resolved callee symbol comes from TypeScript's default library (`String` / `StringConstructor`), whereas upstream only checks whether any single-file ESLint scope variable named `String` has a definition:
  - A custom `String` function merged from a sibling `namespace` block (including in another file, such as `namespace Codec { export function String(_value: object) { return 'encoded'; } }` in `model.ts` called as `namespace Codec { export const text = String({}); }` in `use.ts`) is recognized as user-defined and not reported; upstream reports `baseToString` on `{}`.
  - Type-only declarations (`interface String {}`, `type String = number`, or a class type parameter `class Formatter<String>`) do not shadow the runtime `String()` constructor, so `String({})` still reports `baseToString`; upstream treats any scope definition as shadowing `String`.

## Original Documentation

- [typescript-eslint: no-base-to-string](https://typescript-eslint.io/rules/no-base-to-string)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.74.0/packages/eslint-plugin/src/rules/no-base-to-string.ts)
