import { RuleTester } from '../rule-tester';

// Inputs and diagnostic messages from eslint-plugin-unicorn v81.0.2.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-useless-re-export.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/snapshots/no-useless-re-export.js.snapshot
// The Go suite checks exact ranges and recovered/edge cases.
const tester = new RuleTester();

const redundantExport = {
  messageId: 'no-useless-re-export',
  message:
    'This export is redundant because the same module is already exported with `export *`.',
};

// Dependency Order
tester.run('no-useless-re-export', null as never, {
  valid: [
    {
      code: 'export {value} from "first"; import "second"; export * from "first";',
      filename: 'src/virtual.js',
    },
    {
      code: 'export {value} from "first"; export * as other from "second"; export * from "first";',
      filename: 'src/virtual.js',
    },
    {
      code: 'export {value} from "first" with {mode: "strict"}; import "first" with {mode: "loose"}; export * from "first" with {mode: "strict"};',
      filename: 'src/virtual.js',
    },
    ...[
      'export {value} from "first"; import second = require("second"); export * from "first"; console.log(second);',
      'export {value} from "first"; console.log("before the wildcard"); export * from "first";',
      'export {type Options} from "first"; export {value} from "first"; console.log("before the wildcard"); export * from "first";',
      'import {Options} from "first"; export {value} from "first"; console.log("before the wildcard"); export * from "first"; type Config = Options;',
      'export {} from "first"; export {value} from "first"; console.log("before the wildcard"); export * from "first";',
      'import "first"; export {value} from "first"; console.log(module.exports.value); export * from "first";',
      'export * from "first"; console.log(module.exports.value); export {value} from "first";',
      'export {value} from "first"; type Options = string; export * from "first";',
    ].map((code) => ({ code, filename: 'src/index.cts' })),
    {
      code: 'import {Options} from "first"; export {value} from "first"; import "second"; export * from "first"; type Config = Options;',
      filename: 'src/index.mts',
    },
    {
      code: 'export {value} from "first"; console.log("before the wildcard"); export * from "first";',
      filename: 'src/index.mts',
    },
  ],
  invalid: [
    ...[
      'export {value} from "first"; export {other} from "first"; import "second"; export * from "first";',
      'import "first"; export {other} from "first"; import "second"; export * from "first";',
      'export * from "first"; import "second"; export {other} from "first";',
    ].map((code) => ({
      code,
      filename: 'src/virtual.js',
      errors: [redundantExport],
    })),
    // The upstream `import type` case relies on ESLint's `<input>` non-TS filename
    // with the TypeScript parser; the Go suite retains it as an explained skip and
    // verifies both recovered JS AST handling and real `.ts` adjacency.
    {
      code: 'export {value} from "first"; import defer * as namespace from "second"; export * from "first";',
      filename: 'src/virtual.js',
      errors: [redundantExport],
    },
    {
      code: 'export {value} from "first"; export * from "first";',
      filename: 'src/index.cts',
      errors: [redundantExport],
    },
    {
      code: 'export * from "first"; export {value} from "first";',
      filename: 'src/index.cts',
      errors: [redundantExport],
    },
    {
      code: 'export {value} from "first"; console.log("before the wildcard"); export * from "first";',
      filename: 'src/virtual.js',
      errors: [redundantExport],
    },
  ],
});

// Import Attributes
tester.run('no-useless-re-export', null as never, {
  valid: [
    {
      code: 'export * from "lib" with {mode: "strict"}; export {value} from "lib" with {mode: "loose"};',
      filename: 'src/virtual.js',
    },
    {
      code: 'export * from "lib" with {mode: "strict"}; export {value} from "lib";',
      filename: 'src/virtual.js',
    },
  ],
  invalid: [
    'export * from "lib" with {mode: "strict", format: "text"}; export {value} from "lib" with {format: "text", mode: "strict"};',
    'export * from "lib" with {mode: "strict"}; export {value} from "lib" with {"mode": \'strict\'};',
    'export * from "lib" with {mode: "strict"}; export * from "lib" with {"mode": "strict"}; export {value} from "lib" with {mode: "strict"};',
    String.raw`export * from "lib" with {mode: "strict"}; export {value} from "lib" with {"\u006dode": "strict"};`,
  ].map((code) => ({
    code,
    filename: 'src/virtual.js',
    errors: [redundantExport],
  })),
});

// Snapshots
tester.run('no-useless-re-export', null as never, {
  valid: [
    {
      code: "export {foo} from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "import {foo} from './foo.js';\nexport {foo};",
      filename: 'src/virtual.js',
    },
    {
      code: "export * as namespace from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "import foo from './foo.js';\nexport {foo as default};",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.js';\nexport {foo as bar} from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.js';\nexport {foo as foo} from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.js';\nexport {default} from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.js';\nexport const foo = 1;",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.js';\nexport * from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "import {foo} from './bar.js';\nexport * from './foo.js';\nexport {foo};",
      filename: 'src/virtual.js',
    },
    {
      code: "import {foo} from './foo.js';\nexport * from './foo.js';\nexport {foo as bar};",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.js';\nexport * from './bar.js';\nexport {foo} from './foo.js';",
      filename: 'src/virtual.js',
    },
    {
      code: "import {foo} from './foo.js';\nexport * from './foo.js';\nexport * from './bar.js';\nexport {foo};",
      filename: 'src/virtual.js',
    },
    {
      code: "import {foo} from './foo.js';\nexport * from './foo.js';\nexport {foo};",
      filename: 'src/virtual.js',
    },
    {
      code: "import {foo as bar} from './foo.js';\nexport * from './foo.js';\nexport {bar as foo};",
      filename: 'src/virtual.js',
    },
    {
      code: "export * from './foo.json' with {type: 'json'};\nexport {foo} from './foo.json';",
      filename: 'src/virtual.js',
    },
    {
      code: "export type * from './foo.js';\nexport {foo} from './foo.js';",
      filename: 'src/virtual.ts',
    },
    {
      code: "import type {Foo} from './foo.js';\nexport * from './foo.js';\nexport {type Foo};",
      filename: 'src/virtual.ts',
    },
  ],
  invalid: [
    {
      code: "export * from './foo.js';\nexport {foo} from './foo.js';",
      filename: 'src/virtual.js',
      errors: [redundantExport],
    },
    {
      code: "export {foo} from './foo.js';\nexport * from './foo.js';",
      filename: 'src/virtual.js',
      errors: [redundantExport],
    },
    {
      code: "export * from './foo.js';\nexport type {Foo} from './foo.js';",
      filename: 'src/virtual.ts',
      errors: [redundantExport],
    },
    {
      code: "export * from './foo.js';\nexport {'foo'} from './foo.js';",
      filename: 'src/virtual.js',
      errors: [redundantExport],
    },
  ],
});
