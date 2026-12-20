# no-optional-chaining-on-undeclared-variable

Disallow optional chaining on undeclared variables.

Optional chaining only short-circuits when the checked value is `null` or `undefined`. It does not prevent a `ReferenceError` when reading an undeclared runtime variable at the base of an optional member access or optional call.

This rule checks optional operations rooted in an undeclared identifier or member chain, such as `foo?.bar` and `foo.bar?.baz`, including through parentheses and TypeScript type assertions (`as`, `satisfies`, `!`, `<T>`, and instantiation expressions like `foo<T>`). Broader undeclared-reference checks are covered by [`no-undef`](https://rslint.rs/rules/no-undef).

Declare the variable, configure it in `languageOptions.globals` (or with an inline `/* global */` comment), or read it through `globalThis` when the property may be absent.

## Examples

### Incorrect

```js
iDontExist?.meNeither;
```

```js
iDontExist?.();
```

```js
iDontExist.meNeither?.();
```

```ts
import type { Foo } from './foo.js';

Foo?.bar;
```

### Correct

```js
globalThis.iDontExist?.meNeither;
```

```js
let iDontExist;
iDontExist?.();
```

```js
globalThis.iDontExist?.meNeither?.();
```

```ts
import { Foo } from './foo.js';

Foo?.bar;
```

## Options

This rule has no options.

## Differences from upstream

- **Built-in TypeScript utility types**: Optional chaining on compile-time-only TypeScript utility types (for example, `Record?.foo`) is reported in Rslint because those names do not exist at runtime and throw a `ReferenceError`, whereas `eslint-plugin-unicorn` v81.0.2 allows them.
- **Parameter default initializers and decorators**: Optional chaining on a name that is only declared in the enclosing function body, in the same class expression, or in the decorated method's parameters (for example, `function f(a = foo?.bar) { const foo = {}; }`, `const C = @(foo?.dec) class foo {};`, or `class C { method(@(foo?.dec) x: any, foo: any) {} }`) is reported in Rslint because the binding is not in scope when those expressions run, whereas `eslint-plugin-unicorn` v81.0.2 allows it.
- **Type-only declarations alongside configured globals in scripts**: In script files (`sourceType: "script"`), a top-level `type` or `interface` declaration with the same name as a configured global (for example, `type foo = {}; foo?.bar;` with `foo` configured in `globals`) is allowed in Rslint because the type declaration is erased and the global still exists at runtime, whereas `eslint-plugin-unicorn` v81.0.2 reports it.
- **Merged TypeScript namespaces**: Exported values from an earlier `namespace` block are recognized in later blocks of the same namespace (for example, `namespace N { export const foo = 1; } namespace N { foo?.bar; }`), whereas `eslint-plugin-unicorn` v81.0.2 reports them.

## References

- [eslint-plugin-unicorn: no-optional-chaining-on-undeclared-variable](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-optional-chaining-on-undeclared-variable.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-optional-chaining-on-undeclared-variable.js)
