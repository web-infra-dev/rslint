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

If `read(item, key)` returns `item[key]`, assigning to
`read(new Date(0), "__proto__").toString` prevents a fix for `Date()`.
Rslint checks the keys supplied by callers before the result leaves the
function. Direct calls that pass only numeric indices still allow a fix.
If the function is passed around or its keys are unknown, Rslint may
skip a safe edit.

Passing `({}).constructor` to another function can also expose
`Object.prototype`. An inherited method such as `globalThis.install()` may
then replace a builtin on the global object.

When the receiver is unknown, the rule can skip a `Date()` fix even if the
prototype belongs to another class. Using a lookup function as a callback,
as in `items.map(Object.getPrototypeOf)`, can also prevent edits when
Rslint cannot track the returned prototypes. Reading `rows[i]` or writing
an unrelated property such as `extra` still allows a fix.

When many alias paths reach the same call, Rslint reports at most 64 matches
per builtin at that location. Other calls have their own limit.

## Original Documentation

- [eslint-plugin-unicorn: new-for-builtins](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v70.0.0/docs/rules/new-for-builtins.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v70.0.0/rules/new-for-builtins.js)
