# prefer-rest-params

## Rule Details

Requires rest parameters instead of `arguments`.

There are rest parameters in ES2015. We can use that feature for variadic functions instead of the `arguments` variable. `arguments` does not have methods of `Array.prototype`, so it's a bit inconvenient.

Examples of **incorrect** code for this rule:

```javascript
function foo() {
  console.log(arguments);
}

function foo(action) {
  var args = Array.prototype.slice.call(arguments, 1);
  action.apply(null, args);
}

function foo(action) {
  var args = [].slice.call(arguments, 1);
  action.apply(null, args);
}
```

Examples of **correct** code for this rule:

```javascript
function foo(...args) {
  console.log(args);
}

function foo(action, ...args) {
  action.apply(null, args);
}

// This is not a use of `arguments` itself
function foo() {
  arguments.length;
  arguments.callee;
}
```

## Differences from upstream

- References to `arguments` in a nested non-arrow function's own header (for example `function outer() { function inner(x = arguments[0]) { return x; } }`) are treated as belonging to `inner`'s header and are not reported. This matches ECMAScript runtime semantics (`inner` has its own `arguments`, and a rest parameter cannot be read in its own default initializer because it is in the temporal dead zone), whereas ESLint's scope analysis attributes those references to `outer`'s `arguments`.
- Type-only declarations (such as `type arguments = number;` or `interface arguments {}`) do not shadow runtime `arguments`, so value references to implicit `arguments` in the same function are still reported.

## Original Documentation

- [ESLint: prefer-rest-params](https://eslint.org/docs/latest/rules/prefer-rest-params)
- [Source code](https://github.com/eslint/eslint/blob/v10.8.1/lib/rules/prefer-rest-params.js)
