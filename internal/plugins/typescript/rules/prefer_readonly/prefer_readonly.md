# prefer-readonly

## Rule Details

Require private members to be marked as `readonly` if they're never modified outside of the constructor.

Member variables with the `private` modifier or `#` private fields are only accessible within their declaring class. If that member is never reassigned after initialization (either at declaration or in the constructor), it should be marked as `readonly` to communicate intent and prevent accidental mutation.

Examples of **incorrect** code for this rule:

```typescript
class Foo {
  private neverModified = 'unchanged';
}

class Bar {
  #neverModified = 'unchanged';
}

class Baz {
  private neverModified = 'unchanged';

  public constructor() {
    this.neverModified = 'reassigned in constructor only';
  }
}
```

Examples of **correct** code for this rule:

```typescript
class Foo {
  private readonly neverModified = 'unchanged';
}

class Bar {
  readonly #neverModified = 'unchanged';
}

class Baz {
  private modifiedLater = 'unchanged';

  public mutate() {
    this.modifiedLater = 'changed outside constructor';
  }
}
```

## Options

### `onlyInlineLambdas`

When set to `true`, only checks members that are assigned an arrow function expression. This can be useful when a project wants to enforce `readonly` only for function-like members.

```json
{
  "@typescript-eslint/prefer-readonly": ["warn", { "onlyInlineLambdas": true }]
}
```

## Differences from upstream

- Writes through receivers typed as constrained type parameters or intersections containing them (such as `set<T extends this>(other: T) { other.value = 1; }`, `set<T extends Box>(other: T & typeof Box) { other.value = 1; }`, `set<T extends typeof Box>(other: T & Box) { other.staticValue = 1; }`, or non-`this` constructor writes like `constructor(other?: T & Box<T>) { if (other) other.value = 1; }`) are recognized as modifications rather than constructor `this` initializations when they write to the class's private member declaration. Upstream only recognizes a type parameter when its name happens to match the enclosing class name (`set<Box extends this>`) and treats non-`this` `T & Box<T>` constructor writes as constructor initializations, suggesting `readonly` even though the resulting assignment fails TypeScript type checking (`TS2540`).
- Autofix preserves the widened field type (for example `readonly #count: number = 0` or `readonly #state: Status = Status.Pending`) on both `private` and `#private` fields initialized with literals or enum members (including `bigint` literals and computed numeric enum members) and reassigned in the constructor, and inserts the annotation after any postfix token such as `?` on optional fields (for example `private readonly status?: Status = Status.Pending` or `readonly #count?: number | undefined = 0`). Upstream only widens `Identifier` property names, omits the type annotation on `PrivateIdentifier` fields (causing `TS2322` when the constructor assigns another value of the widened type), and inserts annotations before `?` on optional `private` fields (producing invalid `TS17019` syntax).
- For enum-widened fields, autofix uses TypeScript's type-namespace accessibility to emit an in-scope or namespace-qualified enum annotation (even when shadowed only in the value namespace by e.g. `const Foo = 10`), and skips the autofix (keeping the diagnostic) when the enum type is not safely expressible in scope (for example when shadowed by a type alias, inner enum, class name, or type parameter, or defined inside an IIFE). Upstream omits the annotation and still inserts `readonly`, which narrows the field to a single enum member and fails TypeScript type checking (`TS2322`) when the constructor assigns another member.

## Original Documentation

- [typescript-eslint: prefer-readonly](https://typescript-eslint.io/rules/prefer-readonly)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.54.0/packages/eslint-plugin/src/rules/prefer-readonly.ts)
