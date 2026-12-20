# prefer-event-target

## Rule Details

Prefer [`EventTarget`](https://developer.mozilla.org/en-US/docs/Web/API/EventTarget) over Node.js [`EventEmitter`](https://nodejs.org/api/events.html#class-eventemitter).

While `EventEmitter` is Node.js-specific, `EventTarget` is a standard web API available across browsers, Node.js, and Deno, reducing bundle size and keeping code cross-platform.

This rule reports classes extending `EventEmitter` and `new EventEmitter` instantiations. Bindings imported from `@angular/core` or `eventemitter3` via static `import`, `const { EventEmitter } = require(...)`, `const { EventEmitter } = await import(...)`, `const EventEmitter = require(...).EventEmitter`, or `const EventEmitter = (await import(...)).EventEmitter` are ignored.

Examples of **incorrect** code for this rule:

```javascript
import { EventEmitter } from 'node:events';

class Foo extends EventEmitter {}
```

```javascript
import { EventEmitter } from 'node:events';

const emitter = new EventEmitter();
```

Examples of **correct** code for this rule:

```javascript
class Foo extends EventTarget {}
```

```javascript
const target = new EventTarget();
```

```javascript
import { EventEmitter } from '@angular/core';

class Foo extends EventEmitter {}
```

```javascript
import EventEmitter from 'eventemitter3';

const emitter = new EventEmitter();
```

## Options

This rule has no options.

## Differences from upstream

- **TypeScript type-only declarations**: When a type-only declaration (such as `interface EventEmitter {}`, `type EventEmitter = ...`, a type-only `namespace`, or a generic type parameter `<EventEmitter>`) precedes or shadows an `import` or `const` binding from `@angular/core` or `eventemitter3`, Rslint follows the runtime value binding and skips reporting, whereas `eslint-plugin-unicorn` v81.0.2 reports it:

  ```typescript
  interface EventEmitter {
    custom?: boolean;
  }
  import { EventEmitter } from 'eventemitter3';

  new EventEmitter();
  ```

- **Parameter default value scoping**: When a function parameter default references `EventEmitter` and the function body declares a separate `const EventEmitter`, Rslint resolves the parameter default in the outer scope (matching JavaScript runtime scoping) — reporting the example below — whereas `eslint-plugin-unicorn` v81.0.2 resolves it against the declaration in the function body and skips it (and conversely when the outer binding is from an ignored package):

  ```javascript
  import { EventEmitter } from 'node:events';

  function create(emitter = new EventEmitter()) {
    const { EventEmitter } = require('eventemitter3');
    return emitter;
  }
  ```

- **Computed destructuring keys**: Destructuring with a computed key such as `const { [EventEmitter]: EventEmitter } = require('eventemitter3');` is not treated as reading the `.EventEmitter` export from an ignored package, so Rslint reports subsequent `EventEmitter` uses whereas `eslint-plugin-unicorn` v81.0.2 skips them.
- **Top-level parenthesized `await (import(...))` without module syntax**: In `.js` or `.ts` files not treated as modules (for example, files with no `import`, `export`, or `import.meta` when module mode is not forced), top-level parenthesized `await (import(...))` such as `const { EventEmitter } = await (import('eventemitter3'));` or `const EventEmitter = (await (import('eventemitter3'))).EventEmitter;` is still reported, whereas `eslint-plugin-unicorn` v81.0.2 skips it in module mode. Remove the extra parentheses around `import(...)`, place it inside an `async` function, or mark the file as a module (for example with `export {};`) so it is recognized as an ignored import.

## Original Documentation

- [eslint-plugin-unicorn: prefer-event-target](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-event-target.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-event-target.js)
