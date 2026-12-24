# class-literal-property-style

## Rule Details

Enforce that literals on classes are exposed in a consistent style, either as readonly fields or as getter methods. When a class has a property that always returns a literal value, there are two ways to expose it: a `readonly` field or a `get` accessor. This rule enforces one style for consistency.

The rule supports two modes: `"fields"` (default) prefers `readonly` fields, and `"getters"` prefers getter methods.

Examples of **incorrect** code for this rule (with default `"fields"` option):

```typescript
class Foo {
  get name() {
    return 'foo';
  }
}

class Bar {
  get count() {
    return 42;
  }
}
```

Examples of **correct** code for this rule (with default `"fields"` option):

```typescript
class Foo {
  readonly name = 'foo';
}

class Bar {
  readonly count = 42;
}
```

## Differences from upstream

- For computed property names and constructor `this[key]` assignments whose key expression is an identifier bound to a same-file `const` or never-reassigned `let`/`var` declaration that cannot be statically folded (such as `const sym = Symbol('slot')`), rslint also matches references that resolve to the same lexical declaration so paired getters/setters and constructor-assigned readonly fields do not produce compile-breaking (`TS2300`/`TS2540`) suggestions. This also withholds `preferGetterStyle` for never-reassigned `var` bindings initialized inside a loop (even if a class escapes and is instantiated on a later iteration) so constructor writes in the same iteration or with constant values never trigger `TS2540` or a runtime `TypeError`.

## Original Documentation

- [typescript-eslint: class-literal-property-style](https://typescript-eslint.io/rules/class-literal-property-style)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.39.0/packages/eslint-plugin/src/rules/class-literal-property-style.ts)
