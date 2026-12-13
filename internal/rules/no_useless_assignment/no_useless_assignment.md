# no-useless-assignment

## Rule Details

Disallows assignments whose value is never read. A variable that is written and
then overwritten — or written on a path that ends without reading it again —
carries a value nothing observes, which usually means a mistake: a typo in the
variable name, a missing `return`, or leftover code from a refactor.

The rule only looks at variables it can follow end to end. It stays silent when
the variable is never read at all (that is `no-unused-vars`' job), when it is
read from another function, when it leaves the file — through an `export`, or
through an `/* exported name */` comment naming a global — and when the
assignment sits inside a `try` block, where the block may be abandoned before
the value is used.

Examples of **incorrect** code for this rule:

```javascript
function fn() {
	let v = 'used';
	console.log(v);
	v = 'unused';
}

function fn() {
	let v = 'unused';
	if (condition) {
		v = 'used';
		console.log(v);
		return;
	}
}

function fn() {
	let v = 'used';
	console.log(v);
	v = 'unused';
	v = 'used';
	console.log(v);
}
```

Examples of **correct** code for this rule:

```javascript
function fn() {
	let v = 'used';
	console.log(v);
	v = 'used-2';
	console.log(v);
}

function fn() {
	let v = 'used';
	if (condition) {
		v = 'used-2';
		console.log(v);
		return;
	}
	console.log(v);
}

function fn() {
	let v = 'used';
	console.log(v);
	setTimeout(() => console.log(v), 1);
	v = 'used in another scope';
}
```

## Differences from ESLint

- Destructuring follows the run-time evaluation order: the initializer or
  right-hand side produces its value first, then each element evaluates its
  computed key and default. So `let { a = x } = (x = 1, obj)` is clean here —
  the default may read `x = 1` — while ESLint reports it based on source
  positions; and in `({ [a = 1]: x } = (a = 2, obj)); console.log(a)` this
  rule reports the genuinely dead `a = 2` where ESLint reports the `a = 1`
  the log actually observes.
- Every label wrapped around a loop resolves its `break`/`continue`: in
  `outer: inner: while (cond) { … continue outer; }`, values read on the next
  iteration are counted as used, whereas ESLint only recognizes the innermost
  label and falsely reports such assignments.
- A variable read from inside a parameter decorator's arguments is treated as
  used, so assignments to it are never reported:
  `const pipe = {}; class C { handler(@Body(pipe) body) {} }`. ESLint reports
  `const pipe = {}` here — a known false positive
  ([eslint/eslint#20947](https://github.com/eslint/eslint/issues/20947)).
- In classic JSX (configured via `@jsx` / `@jsxFrag` / `@jsxRuntime` comments,
  `settings.react`, or `tsconfig.json`), JSX elements and shorthand fragments
  count as reads of their factory and fragment functions before attributes and
  children run. Closing tags never read the component again.
- Automatic JSX runtimes do not read local factory variables. TypeScript
  passes an explicit `key` after the props and children, so
  `<div key={(x = 2)}>{x}</div>` reads the earlier value of `x`. When a
  preceding spread forces TypeScript to use `createElement`, the attributes
  run in source order, as in classic JSX.
- Reading an outer variable in a class `static` field or `static {}` block does
  not stop the rule from checking later assignments to that variable, since
  static initializers run immediately when the class is defined: in
  `let h = a; class C { static x = h(); } h = b;`, the unused `h = b` is
  reported (ESLint misses it). Reads in instance fields, methods,
  getters/setters, or functions inside static blocks are still treated as
  deferred.
- A `for` update runs only when the loop body finishes normally or a
  `continue` reaches it. For example, `for (;; x = 1) { try { continue; }
  finally { break; } }` never assigns to `x`. An unreachable update cannot
  make a surrounding `catch` reachable.
- Inside a `try` block with branches, an operation that can throw in one branch
  does not hide an error that could be thrown in another branch. For example, in
  `var v = 1; try { if (this) { var v = 2; return a(); } return b(); } catch { return v; }`,
  `var v = 1` stays valid because `b()` can still throw before `v` changes,
  whereas ESLint reports it. When the other branch cannot throw (for example, it
  only returns an already-initialized local), unused assignments before `try`
  are still reported.
- For rare, deeply nested `try`/`catch`/`switch` combinations, results can
  occasionally differ from ESLint, which has open issues in the same area
  ([eslint/eslint#17579](https://github.com/eslint/eslint/issues/17579)). In the
  large majority of real code this rule reports the same findings as ESLint.

## Original Documentation

- [ESLint: no-useless-assignment](https://eslint.org/docs/latest/rules/no-useless-assignment)
- [Source code](https://github.com/eslint/eslint/blob/v10.8.1/lib/rules/no-useless-assignment.js)
