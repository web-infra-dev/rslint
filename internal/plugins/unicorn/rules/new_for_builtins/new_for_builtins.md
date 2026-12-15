# new-for-builtins

## Rule Details

Many builtin constructors can be called with or without `new`, but constructor
calls are clearer and more consistent when they use `new`. This rule also
reports selected builtin namespace objects that are neither callable nor
constructible.

Optional calls that would need to become optional constructors are ignored,
because `new` cannot be optional.

Examples of **incorrect** code for this rule:

```javascript
const list = Array(10);
const map = Map([["foo", "bar"]]);
const now = Date();
const tag = WebAssembly.JSTag();
const text = new String("value");
```

Examples of **correct** code for this rule:

```javascript
const list = new Array(10);
const map = new Map([["foo", "bar"]]);
const now = String(new Date());
const text = String("value");
```

## Differences from upstream

Rslint reports possible aliases but only offers edits for definite builtin
references. For example, in `function make(factory = Array) { return factory(1); }`,
the caller can supply an arrow function. Adding `new` would make that call throw.
Rslint also skips edits when a conditional `var` initializer may never run or
when the file overwrites a builtin through an alias such as `const g = globalThis`
followed by `g.Array = fn`.

Replacing a `Date()` call can discard side effects. Rslint leaves
`(count++, Date)()` and `globalThis[(obj.key, "Date")]()` unchanged to
preserve the increment and any getter on `obj.key`.

## Original Documentation

- [eslint-plugin-unicorn: new-for-builtins](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v70.0.0/docs/rules/new-for-builtins.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v70.0.0/rules/new-for-builtins.js)
