# explicit-length-check

## Rule Details

Require explicit comparisons when checking whether `.length` or `.size` is zero.
Zero checks use `=== 0`; non-zero checks use `> 0` by default.

Examples of **incorrect** code with the default options:

```javascript
if (items.length) {}
const empty = !items.length;
const hasItems = items.length !== 0;
while (set.size) {}
```

Examples of **correct** code:

```javascript
if (items.length > 0) {}
const empty = items.length === 0;
const hasItems = items.length > 0;
while (set.size > 0) {}
```

The rule recognizes boolean coercions such as `Boolean(items.length)` and
comparisons such as `items.length >= 1` or `0 === items.length`. It ignores
computed properties, optional access, `this.length` and `this.size`, and known
values that cannot represent collection lengths. Checks alongside the same
object's `width`, `height`, or `depth` are also ignored.

As in upstream v76.0.0, TypeScript assertions around the property itself can
hide its boolean context: `if (items.length!) {}` is not reported. Prefer
`if (items.length > 0) {}` to make the intent explicit.

## Options

The `non-zero` option accepts `"greater-than"` (default) or `"not-equal"`.

```javascript
{
  'unicorn/explicit-length-check': ['error', { 'non-zero': 'not-equal' }]
}
```

With `"not-equal"`, use `items.length !== 0` for non-zero checks. Zero checks
still use `items.length === 0`.

## Fixes and Suggestions

Boolean checks are automatically fixable. Outside a boolean context, an
expression such as `items.length && render()` receives a suggestion because
replacing a numeric result with a boolean could change its caller's behavior.

The rule reports `!items.length > 0` without a fix or suggestion because
operator precedence makes that replacement unsafe. Write the intended
comparison explicitly.

## Differences from upstream

Checks on plain object literals are only reported when the object is unmodified
and unescaped (not written to, called, spread, aliased, passed to a function, or
accessed through nested properties) and its `.length` or `.size` property is
statically known to be a non-negative integer cardinality. Getters, methods,
unresolved spreads, prototypes, and dynamic values on plain object literals are
left unchanged, even when a mutation appears after the check. Upstream can
report some of these cases when it does not detect a non-collection value:

```javascript
const box = { length: -1 };
box.length = 2;
if (box.length) {} // Left unchanged by rslint.
```

Use an explicit comparison such as `box.length > 0` for these custom objects.
An unmodified object initialized with `{ length: 2 }` (or
`{ length: 2, other: unknown }`) is still checked. Uses such as `typeof box` and
boolean checks on `box` do not by themselves cause its length checks to be
skipped. Cross-file non-collection values are conservatively left unchanged,
while built-in arrays, strings, typed arrays, `Map`, `Set`, and DOM collections
remain checked across files.

Known non-collection values are ignored even when other object properties
have unknown values. For example, rslint leaves the following check unchanged,
while upstream v76.0.0 reports it and offers a fix that changes the result:

```javascript
const box = { length: -1, other: unknown };
if (box.length) {}
```

Automatic fixes preserve grouping and add a semicolon when removing a negation
could join two statements. For example, `1 + !items.length` becomes
`1 + (items.length === 0)`, and `Boolean(items.length).valueOf()` becomes
`(items.length > 0).valueOf()`. Upstream v76.0.0 omits these parentheses, which
can change the result or produce invalid code.

When replacing a wrapper or comparison would delete a comment, rslint reports
the check without a fix or suggestion. For example,
`if (items.length /* keep */ !== 0) {}` is reported but left unchanged.
Comments inside the retained property expression are preserved.

Vue template expressions such as `<div v-if="items.length">` are not checked.
Use the upstream rule in ESLint with `vue-eslint-parser` to check Vue templates.

## Original Documentation

- [eslint-plugin-unicorn: explicit-length-check](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v76.0.0/docs/rules/explicit-length-check.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v76.0.0/rules/explicit-length-check.js)
