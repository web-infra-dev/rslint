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

Rslint reports possible aliases, but checks that an edit can still use the
expected builtin. A diagnostic can therefore appear without a fix or suggestion.
For example, a caller can pass an arrow function to
`function make(factory = Array) { return factory(1); }`. Adding `new` would
make that call throw.

### Changes to builtins

Rslint checks assignments, deletions and calls that can replace a builtin.
For example, `Object.assign(globalThis, {Array: fn})` can change what `Array()`
calls. Writing an unrelated property such as `globalThis.mode` still allows
the fix. An unknown key or a reference passed to an unknown function can
prevent a fix even if the function only reads the object.

These checks include references stored in other objects. A setter called by
`Reflect.set` or `Object.assign` can use `this.root` to reach the global object.

```js
const box = {
  root: globalThis,
  set install(fn) {
    this.root.Array = fn;
  },
};
Reflect.set(box, "install", () => []);
Array(); // Adding new would throw.
```

Object rest and `Object.assign` make shallow copies. In Node.js, after
`const {...copy} = globalThis`, writing `copy.Array` affects the copy.
Writing `copy.global.Array` can replace the original builtin. A getter or
setter installed on the copy can reach the same object through `this.global`.
Rslint skips the edit if code installs an accessor or changes the prototype.

In classic scripts, top-level `var` and function declarations can replace
global properties. A non-strict function can also receive the global object
as `this` when called without a receiver. Even a method called as `box.run()`
can call itself without `box`. Rslint therefore treats `this.Array = fn`
inside a non-strict method as a possible write to the builtin. This can
prevent a fix even when all calls use `box`.

Rslint also skips edits when a conditional initializer, a block function or
a `with` statement makes name resolution uncertain. Calls through `bind`,
`call`, `apply` and spread arguments can have the same effect when the
target or arguments may have changed.

### Date and RegExp

Replacing `Date()` with `String(new Date())` can discard a side effect or an
error. Rslint keeps `globalThis[(count++, "Date")]()` unchanged to preserve
the increment. It also checks that the original alias is initialized and
that the replacement can use the global `String` and `Date`. For a local
callback, every use must follow initialization. A different `switch` clause
can call a hoisted function without running the initializer.

Changes to `Date.prototype.toString` or `Date.prototype[Symbol.toPrimitive]`
can affect the new conversion. A write through an unknown prototype can
prevent the edit even if that prototype belongs to another class.

[Unicorn 81.0.2](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/new-for-builtins.js#L426-L444)
fixes `RegExp(pattern)` even when the pattern may be a regular expression.
The call can return the original object with its current `lastIndex`.
Construction creates a copy. Rslint skips the fix when that difference may
matter. A string pattern or explicit flags such as `RegExp(pattern, "i")`
still allow a fix.

### Repeated reports

When many alias paths reach the same call, Rslint reports at most 64 matches
per builtin at that location. Other calls have their own limit.

## Original Documentation

- [eslint-plugin-unicorn: new-for-builtins](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/new-for-builtins.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/new-for-builtins.js)
