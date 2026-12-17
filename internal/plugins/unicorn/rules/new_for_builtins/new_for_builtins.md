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
Rslint also skips edits when a conditional `var` initializer may never run.

Assignments, deletions and calls such as `Object.assign(globalThis, {Array: fn})`
can replace a builtin. Rslint still reports `Array()` in this example and leaves
the call unchanged. For a write such as `globalThis[key] = fn`, Rslint resolves
primitive constants such as `const key = "mode"`. A property like `config.name`
can change through an alias, so Rslint skips edits that depend on its value.

In a classic script, `var Array = () => []` and `function Array() {}` can
replace `globalThis.Array`. Rslint keeps the diagnostic for `g.Array(1)`
when `g` refers to the global object and withholds the edit. Storing the
global object itself in a script-level `var` also exposes it through a
global property. A top-level `let` binding, a function-local variable or
a declaration in an ES module leaves the global property alone.

Top-level `this` also refers to the global object in a script, even with
`"use strict"`. A non-strict function can receive the global object as
`this` when called without a receiver. Rslint checks writes through that
reference, including when a method is detached from its object.

Write checks also follow computed receivers such as `globalThis[key].DateTimeFormat`
and calls through `bind`, `call` or `apply`. Since `Object.assign` returns its
target, `const patch = Object.assign(globalThis, {}); patch.Array = fn;` also
prevents a fix for `Array()`.

The same checks apply to `new Object(globalThis)` and aliases of `Reflect.apply`.
For example, `Reflect.apply.bind(null, Object.assign, null, args)` reads the
elements of `args` when the bound function runs.
`Object.assign.bind(null, ...args)` reads them during binding. Rslint skips
edits when changes to the argument list or different bound arguments make
the affected builtin uncertain.

Spread syntax uses the array iterator. If code replaces
`Array.prototype[Symbol.iterator]`, even `...[0]` can supply a key such as
`"__proto__"`. Rslint skips edits that rely on those argument positions.
Passing the same array directly to `apply` still reads its indexed elements.

An alias can keep pointing to the same object while its properties change.
For example, `const list = [globalThis]; list[0].Array = fn;` replaces
`Array`. Freezing the list would still leave the object inside it writable.
Rslint skips edits when it cannot account for how a function or container
uses a reference to the global object. This includes passing the object to
an unknown function, even if that function happens to only read it.
Known writes to unrelated keys, such as `Object.assign(globalThis, {mode: 1})`,
still allow a fix for `Array()`.

The global object can refer back to itself. For example, in Node.js,
`const {global: target} = globalThis; target.Array = fn;` replaces the same
`Array` as `globalThis.Array = fn`. Write checks include the names a fix
would introduce, such as `String` in the replacement for `Date()`.

A method installed on the global object can change other properties through
`this`. For example, after `globalThis.install = fn; globalThis.install();`,
Rslint leaves `Array()` unchanged. It also checks for replacements of helpers
such as `Object.assign` and for overrides of array methods such as `push`
before relying on their usual behavior.

Getters and setters can change other properties through `this`, even when
inherited from `Object.prototype` or installed with `__defineGetter__` or
`__defineSetter__`. In `Reflect.set(target, "install", fn, globalThis)`,
a setter on `target` can replace `globalThis.Array`. Rslint withholds the
fix for `Array()` unless it can rule out that dispatch. An unchanged plain
object such as `{}` still allows the fix. Unknown property descriptors can
suppress a fix even if the program never accesses the property.

Implicit conversions can also call a method with the global object as
`this`. For example, `+globalThis` can invoke a replacement for
`Object.prototype.valueOf`. Template substitutions and computed keys can
invoke `toString` in the same way.

Replacing a `Date()` call can discard side effects. Rslint leaves
`(count++, Date)()`, `globalThis[(obj.key, "Date")]()` and
`globalThis[(+obj, "Date")]()` unchanged to preserve the increment,
the getter and any implicit conversion. String literals and concatenations
such as `globalThis["Da" + "te"]()` still qualify for a fix.

The replacement `String(new Date())` also invokes instance conversion
methods. Changing `Date.prototype.toString` or
`Date.prototype[Symbol.toPrimitive]` can change the resulting string.
Rslint keeps the diagnostic and skips both fixes and suggestions in that case.

Rslint checks where code reads a constructor or prototype and follows writes
through that reference. For example, assigning to
`list.at(0).constructor.prototype.toString` can change how a new Date converts
to a string. The same check applies to values from loops, callbacks and nested
containers. It covers destructuring, `__proto__`, `Object.getPrototypeOf`,
`Reflect.getPrototypeOf` and `Reflect.get`.

When a computed key is unknown, Rslint follows both `constructor` and
`__proto__` as possible results, including when the value is returned
or passed to another function. For example, the default below applies
both when the caller omits the key and when it passes `undefined`.

```js
function read(item, key = "__proto__") {
  return item[key];
}
read(new Date(0), undefined).toString = () => "custom";
Date(); // Reported without a fix or suggestion.
```

Rslint checks direct calls to local functions, including recursive calls
through a named function expression. Calls that only pass numeric indices
can still allow a fix. An unused read such as `void rows[i]` also allows a
fix. Passing `rows[i]` to another function can prevent a fix when Rslint
cannot determine the key or how the function uses the result.

Passing `({}).constructor` to another function can also expose
`Object.prototype`. An inherited method such as `globalThis.install()` may
then replace a builtin on the global object. Even a bare name such as
`ready` can invoke a getter installed on the prototype. A local synchronous
function that returns the constructor still allows a fix if every call
discards the result.

When the receiver is unknown, the rule can skip a `Date()` fix even if the
prototype belongs to another class. Using a lookup function as a callback,
as in `items.map(Object.getPrototypeOf)`, can also prevent edits when
Rslint cannot track the returned prototypes. Writing an unrelated property
such as `Date.prototype.extra` still allows a fix.

When many alias paths reach the same call, Rslint reports at most 64 matches
per builtin at that location. Other calls have their own limit.

## Original Documentation

- [eslint-plugin-unicorn: new-for-builtins](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v70.0.0/docs/rules/new-for-builtins.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v70.0.0/rules/new-for-builtins.js)
