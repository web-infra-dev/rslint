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

- **Outer-scope evaluation for parameter defaults, `switch` discriminants, and parameter decorators**: Expressions that execute before an inner scope is entered — function parameter defaults, `switch` discriminants, and TypeScript parameter decorators — resolve `EventEmitter` in the enclosing outer scope (matching runtime behavior), whereas `eslint-plugin-unicorn` v81.0.2 resolves them against declarations inside the function body, `switch` cases, or parameter list. For example, Rslint reports the first snippet and skips the next two, while `eslint-plugin-unicorn` v81.0.2 does the opposite. Swapping the package names in the first two examples reverses both tools' results; in the decorator example, changing the outer import to `node:events` makes both tools report:

  ```javascript
  import { EventEmitter } from 'node:events';

  function create(emitter = new EventEmitter()) {
    const { EventEmitter } = require('eventemitter3');
    return emitter;
  }
  ```

  ```javascript
  import { EventEmitter } from 'eventemitter3';

  switch (new EventEmitter().listenerCount('ready')) {
    case 0:
      const { EventEmitter } = require('node:events');
      break;
  }
  ```

  ```typescript
  import { EventEmitter, Inject } from '@angular/core';

  class C {
    constructor(@Inject(new EventEmitter()) EventEmitter: unknown) {}
  }
  ```

- **Computed destructuring keys**: Destructuring with a computed key such as `const { [EventEmitter]: EventEmitter } = require('eventemitter3');` is not treated as reading the `.EventEmitter` export from an ignored package, so Rslint reports subsequent `EventEmitter` uses whereas `eslint-plugin-unicorn` v81.0.2 skips them.
- **Top-level `await` with parentheses or a line break before `import(...)` without module syntax**: In `.js` or `.ts` files not treated as modules (for example, files with no `import`, `export`, or `import.meta` when `compilerOptions.moduleDetection: "force"` is not enabled), top-level `await` forms with parentheses or a line break before `import(...)` are still reported — whereas `eslint-plugin-unicorn` v81.0.2 skips them in module mode:

  ```javascript
  const { EventEmitter } = await (import('eventemitter3'));
  new EventEmitter();
  ```

  ```javascript
  const { EventEmitter } = await
    import('eventemitter3');
  new EventEmitter();
  ```

  The parenthesized form also affects `.EventEmitter` member access (`const EventEmitter = (await (import('eventemitter3'))).EventEmitter;`), while a line break between `await` and `import(...)` inside the parenthesized member expression (`const EventEmitter = (await\n  import('eventemitter3')).EventEmitter;`) produces a syntax error when the file is not treated as a module. Keep `await import(...)` on the same line without extra parentheses, place it inside an `async` function, or mark the file as a module (for example with `export {};` or `compilerOptions.moduleDetection: "force"` in `tsconfig.json`) so it is recognized as an ignored import.

## Original Documentation

- [eslint-plugin-unicorn: prefer-event-target](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-event-target.md)
- [Source code](https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/prefer-event-target.js)
