// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-event-target.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const errPreferEventTarget = {
  messageId: 'prefer-event-target',
  message: 'Prefer `EventTarget` over `EventEmitter`.',
};

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

tester.run('prefer-event-target', null as never, {
  valid: [
    'class Foo {}',
    'class Foo extends OtherClass {}',
    'class Foo extends EventTarget {}',
    'const Foo = class extends EventTarget {}',
    'const Foo = class extends foo.EventTarget {}',
    'const Foo = class extends foo.bar.EventTarget {}',
    'class Foo extends foo.EventEmitter {}',
    'class Foo extends foo.bar.EventEmitter {}',
    'class EventEmitter extends Foo {}',
    'const Foo = class EventEmitter extends Foo {}',
    'new Foo(EventEmitter)',
    'new foo.EventEmitter()',
    ...[
      'import {EventEmitter} from "@angular/core";',
      'import EventEmitter from "@angular/core";',
      'const {EventEmitter} = require("@angular/core");',
      'const EventEmitter = require("@angular/core").EventEmitter;',
      'import {EventEmitter} from "eventemitter3";',
      'import EventEmitter from "eventemitter3";',
      'const {EventEmitter} = await import("eventemitter3");',
      'const EventEmitter = (await import("eventemitter3")).EventEmitter;',
      'const {EventEmitter} = require(`@angular/core`);',
      'const EventEmitter = require(`eventemitter3`).EventEmitter;',
      'const {EventEmitter} = await import(`eventemitter3`);',
      'const EventEmitter = (await import(`@angular/core`)).EventEmitter;',
      'const {EventEmitter} = require(`eventemitter\\u{33}`);',
    ].map((code) => `${code}\nclass Foo extends EventEmitter {}`),
    'EventTarget()',
    'new EventTarget',
    'const target = new EventTarget;',
    'const target = EventTarget()',
    'const target = new Foo(EventEmitter);',
    'EventEmitter()',
    'const emitter = EventEmitter()',
  ].map(js),
  invalid: [
    'class Foo extends EventEmitter {}',
    'class Foo extends EventEmitter { someMethod() {} }',
    'const Foo = class extends EventEmitter {}',
    'class Foo extends EventEmitter {\n\taddListener() {}\n\tremoveListener() {}\n}',
    'new EventEmitter',
    'new EventEmitter()',
    'new EventEmitter(options)',
    'const emitter = new EventEmitter;',
    // For coverage
    'for (const {EventEmitter} of []) {new EventEmitter}',
    'for (const EventEmitter of []) {new EventEmitter}',
    'const {EventEmitter} = require(``); new EventEmitter();',
    'const {EventEmitter} = require(`eventemitter${version}`); new EventEmitter();',
    'const {EventEmitter} = require(tag`eventemitter3`); new EventEmitter();',
    'const {EventEmitter} = await import(`eventemitter${version}`); new EventEmitter();',
  ].map((code) => ({
    ...js(code),
    errors: [errPreferEventTarget],
  })),
});
