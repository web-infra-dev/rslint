# no-deprecated

## Rule Details

Disallow usage of declarations marked with `@deprecated`.

The rule uses the TypeScript compiler's symbols, selected call signatures, and
contextual property types to find deprecated declarations. This includes
imports, re-exports, JSX attributes, object properties, and inherited members.
The same checks apply to JavaScript when the compiler can resolve the reference.

If a reference cannot be resolved, the rule does not infer its target by tracing
object assignments, prototype mutations, or module execution order.

## Differences from upstream

### Computed property keys

Rslint checks the key expression's own deprecation independently of the
accessed property. typescript-eslint v8.72.2 misses the deprecated variable
in both accesses below:

```ts
/** @deprecated Use currentKey. */
const key = 'ok';
const obj = { ok: 1 };

obj[key]; // Reports key.
obj[(key)]; // Reports key.
```

If both the key variable and the accessed property are deprecated, each
reference is reported. The `allow` option applies independently to them.

### Unresolved JavaScript prototype members

The current compiler does not resolve some members added through JavaScript
prototype assignments. Rslint misses their deprecated references, including the
call below. typescript-eslint v8.72.2 reports both the assignment and the call.

```js
function Box() {}
/** @deprecated Use current. */
Box.prototype.legacy = function () {};

new Box().legacy(); // Currently not reported by Rslint.
```

Rslint does not add a separate prototype analysis to recover these references.
It does not track instance creation across prototype replacement or search
other modules for assignments to a prototype. Classes, object members, and
declaration files that the compiler resolves are checked normally.

### Dotted namespaces

Rslint does not report the identifiers in a dotted namespace declaration.
typescript-eslint v8.72.2 also reports `Legacy` and `API` in the declaration
below. Rslint reports them when the namespace is referenced:

```ts
/** @deprecated Use the replacement API. */
namespace Legacy.API {
  export const value = 1;
}

Legacy.API.value; // Reports Legacy and API.
```

The annotation applies to the entire dotted declaration and is also checked
through import aliases and destructuring. A separately declared namespace
inside a namespace block does not inherit the outer namespace's annotation.

## Original Documentation

- [typescript-eslint: no-deprecated](https://typescript-eslint.io/rules/no-deprecated)
- [Source code](https://github.com/typescript-eslint/typescript-eslint/blob/v8.72.2/packages/eslint-plugin/src/rules/no-deprecated.ts)
