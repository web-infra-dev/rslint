import { afterAll, beforeAll, describe, expect, test } from 'rstack/test';
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs';
import { dirname, relative, resolve } from 'node:path';
import { Linter } from 'eslint';
import tsParser from '@typescript-eslint/parser';
import typedPlugin from '@typescript-eslint/eslint-plugin';
import sonarPlugin from 'eslint-plugin-sonarjs';
import effectorPlugin from 'eslint-plugin-effector';
import esxPlugin from 'eslint-plugin-es-x';
import tanstackQueryPlugin from '@tanstack/eslint-plugin-query';
import ts from 'typescript';
import {
  TypeServiceClient,
  type TypeServiceDescriptor,
} from '../../../../rslint/src/languages/js/type-service.js';
import { lintFile } from '../../../../rslint/src/eslint-plugin/linter/ecma-language-plugin.js';
import { decodeFrame } from '../../../../rslint/src/languages/js/frame.js';
import type { ESTreeNode } from '../../../../rslint/src/languages/js/types.js';
import { cleanupTempDir } from '../../helpers/cleanup-temp-dir.js';
import { enums, Host, root, useTypeServiceHarness } from './harness.js';

const harness = useTypeServiceHarness();

interface Case {
  name: string;
  plugin: any;
  rule: string;
  code: string;
  options?: unknown[];
  reports: number;
  dependencies?: Record<string, string>;
  extension?: 'js' | 'jsx' | 'tsx' | 'mts' | 'cts';
  fileName?: string;
  compilerOptions?: Record<string, unknown>;
  include?: string[];
  exclude?: string[];
}
// Focused valid/invalid examples follow the original rule fixtures and exercise
// their actual npm implementations, including real type-utils dependencies.
const cases: Case[] = [
  {
    name: 'JavaScript scope tracks self-references without JSX',
    plugin: typedPlugin,
    rule: 'no-use-before-define',
    extension: 'js',
    code: 'export const item = item;',
    reports: 1,
  },
  {
    name: 'JavaScript typed project supports parameters, patterns, accessors and classes in TS scope and rules',
    plugin: typedPlugin,
    rule: 'no-use-before-define',
    extension: 'js',
    code: [
      'export const identity = (value, { a } = {}, [b] = [], ...rest) => [value, a, b, rest];',
      'export const Example = class {',
      '  field = 1;',
      '  accessor prop = 2;',
      '  method(arg, { x = 1 } = {}, [y] = [], ...more) {',
      '    return [arg, x, y, more, this.field, this.prop];',
      '  }',
      '};',
      'const before = new Later();',
      'class Later {}',
      'export { before };',
    ].join('\n'),
    reports: 1,
  },
  {
    name: 'JSX typed project tracks factories and parameters under TSESTree',
    plugin: typedPlugin,
    rule: 'no-unused-vars',
    extension: 'jsx',
    dependencies: { 'factory.js': 'export const h = () => null, F = 0;' },
    code: 'import { h, F } from "./factory.js"; export const View = (props) => <><div>{props}</div></>;',
    reports: 0,
  },
  {
    name: 'local declarations shadow project library types and values',
    plugin: typedPlugin,
    rule: 'no-shadow',
    options: [{ builtinGlobals: true, ignoreTypeValueShadow: false }],
    code: 'export function f() { type RequestInit = string; const URL = 1; return URL as unknown as RequestInit; }',
    reports: 2,
  },
  {
    name: 'JSX factories count as uses of their imports',
    plugin: typedPlugin,
    rule: 'no-unused-vars',
    extension: 'tsx',
    dependencies: { 'factory.ts': 'export const h = () => null, F = 0;' },
    code: 'import { h, F } from "./factory"; export const view = <><div /></>;',
    reports: 0,
  },
  {
    name: 'await nonthenable and Promise',
    plugin: typedPlugin,
    rule: 'await-thenable',
    code: 'const text = "😀中文"; async function run() { await 42; await Promise.resolve(1); }',
    reports: 1,
  },
  {
    name: 'custom thenable and constrained generic',
    plugin: typedPlugin,
    rule: 'await-thenable',
    code: 'async function run<T extends PromiseLike<number>>(value: T) { await value; await { then(resolve: (x: number) => unknown) { return resolve(1); } }; }',
    reports: 0,
  },
  {
    name: 'Promise aggregator arrays, tuples and iterators',
    plugin: typedPlugin,
    rule: 'await-thenable',
    code: 'declare const valid: Promise<number>[]; declare const invalid: number[]; declare const validTuple: readonly [Promise<number>, Promise<string>]; declare const invalidTuple: readonly [Promise<number>, number]; declare const validMap: Map<number, Promise<number>>; declare const invalidMap: Map<number, number>; Promise.all(valid); Promise.all(invalid); Promise.all(validTuple); Promise.all(invalidTuple); Promise.allSettled(validMap.values()); Promise.allSettled(invalidMap.values());',
    reports: 3,
  },
  {
    name: 'union operands',
    plugin: typedPlugin,
    rule: 'restrict-plus-operands',
    code: 'declare const value: string | {}; const bad = value + 1; const good = 1 + 2; const big = 1n + 2n;',
    reports: 1,
  },
  {
    name: 'nondefault plus options',
    plugin: typedPlugin,
    rule: 'restrict-plus-operands',
    options: [{ allowNumberAndString: false }],
    code: 'const value = "x" + 1;',
    reports: 1,
  },
  {
    name: 'return-await fix and TS parents',
    plugin: typedPlugin,
    rule: 'return-await',
    options: ['always'],
    code: 'async function run() { return Promise.resolve(1); }',
    reports: 1,
  },
  {
    name: 'already awaited returns and nonthenable fixes',
    plugin: typedPlugin,
    rule: 'return-await',
    options: ['always'],
    code: 'async function valid() { try { return await Promise.resolve(1); } finally { console.log("cleanup"); } } async function invalid() { return await 42; }',
    reports: 1,
  },
  {
    name: 'cross-file union value',
    plugin: typedPlugin,
    rule: 'await-thenable',
    code: 'import { value } from "./dependency"; async function run() { await value; }',
    dependencies: {
      'dependency.ts': 'export const value: number | string = 1;',
    },
    reports: 1,
  },
  // See packages/eslint-plugin/tests/rules in typescript-eslint v8.65.0.
  {
    name: 'promise-returning callbacks and inherited void methods',
    plugin: typedPlugin,
    rule: 'no-misused-promises',
    code: `
      declare function run(callback: () => void): void;
      run(async () => {}); run(() => {});
      interface Base { __run(): void }
      class Derived implements Base { async __run() {} }
    `,
    reports: 2,
  },
  {
    name: 'unbound JavaScript method with a JSDoc overload',
    plugin: typedPlugin,
    rule: 'unbound-method',
    extension: 'js',
    code: `
      class Counter {
        value = 0;
        /** @overload
         * @param {number} step
         * @returns {number}
         */
        add(step) { return this.value + step; }
      }
      const counter = new Counter();
      counter.add(1);
      const detached = counter.add;
    `,
    reports: 1,
  },
  {
    name: 'returning an alias of polymorphic this',
    plugin: typedPlugin,
    rule: 'prefer-return-this-type',
    code: 'class Box { self(): Box { const self = this; return self; } fresh(): Box { return new Box(); } }',
    reports: 1,
  },
  {
    name: 'method declarations are readonly when requested',
    plugin: typedPlugin,
    rule: 'prefer-readonly-parameter-types',
    options: [{ treatMethodsAsReadonly: true }],
    code: `
      interface Methods { run(): void; optional?(): void; }
      class Runner { run() {} }
      const object = { run() {} };
      function read(a: Methods, b: Runner, c: typeof object, d: { run: () => void }) {}
    `,
    reports: 1,
  },
  {
    name: 'readonly properties inherited through mapped and const generic types',
    plugin: typedPlugin,
    rule: 'prefer-readonly-parameter-types',
    code: `
      type Copy<T> = { [K in keyof T]: T[K] };
      declare function capture<const T>(value: T): T;
      const inferred = capture({ x: 1 });
      function read(a: typeof inferred, b: Copy<{ readonly x: number }>, c: Copy<{ x: number }>) {}
    `,
    reports: 1,
  },
  {
    name: 'assertions that preserve or remove const generic readonlyness',
    plugin: typedPlugin,
    rule: 'no-unnecessary-type-assertion',
    code: `
      declare function capture<const T>(value: T): T;
      const inferred = capture({ x: 1 });
      const writable = inferred as { x: 1 }; writable.x = 1;
      const same = inferred as { readonly x: 1 };
      type Values<T extends unknown[]> = { [K in keyof T]: T[K] };
      function build<T extends unknown[]>() { return [] as Values<T>; }
    `,
    reports: 1,
  },
  {
    name: 'built-in argument types use fully qualified symbols',
    plugin: sonarPlugin,
    rule: 'argument-type',
    code: '"text".includes(123); "text".includes("t");',
    reports: 1,
  },
  {
    name: 'deprecated call suggestion uses UTF-16 spans',
    plugin: sonarPlugin,
    rule: 'deprecation',
    code: '/** @deprecated Use fresh instead. */\nfunction oldFn() {}\nconst emoji = "😀"; oldFn();',
    reports: 1,
  },
  {
    name: 'generated nodes distinguish function and array returns',
    plugin: sonarPlugin,
    rule: 'function-return-type',
    code: 'function value(b: boolean) { if (b) return [1]; return () => 1; }',
    reports: 1,
  },
  {
    name: 'ignored replace result distinguishes a callback from replacement text',
    plugin: sonarPlugin,
    rule: 'no-ignored-return',
    code: '"abc".replace("a", "d"); let n=0; "abc".replace("a", () => String(++n));',
    reports: 1,
  },
  {
    name: 'unsafe assignment through matching generic targets',
    plugin: typedPlugin,
    rule: 'no-unsafe-assignment',
    code: `
      declare const source: Map<string, Set<any>>;
      const unsafe: Map<string, Set<number>> = source;
      const safe: Map<string, Set<unknown>> = source;
      const differentTarget: ReadonlyMap<string, Set<number>> = source;
    `,
    reports: 1,
  },
  {
    name: 'unsafe arguments after fixed and variadic tuple spreads',
    plugin: typedPlugin,
    rule: 'no-unsafe-argument',
    code: `
      declare function collect(first: number, second: string, third: number, ...rest: unknown[]): void;
      declare const fixed: readonly [number, string];
      declare const variadic: readonly [number, ...string[]];
      declare const unsafe: any;
      collect(...fixed, unsafe);
      collect(...variadic, unsafe);
    `,
    reports: 1,
  },
  {
    name: 'async returns with unknown and concrete fulfillment types',
    plugin: typedPlugin,
    rule: 'no-unsafe-return',
    code: `
      declare const source: Promise<any>;
      async function safe(): Promise<unknown> { return source; }
      async function unsafe(): Promise<number> { return source; }
    `,
    reports: 1,
  },
  {
    name: 'unsafe narrowing and safe widening of a fresh object literal',
    plugin: typedPlugin,
    rule: 'no-unsafe-type-assertion',
    code: `
      const safe = { name: 'leaf', count: 1 } as { name: string };
      declare const source: string | number;
      const unsafe = source as string;
    `,
    reports: 1,
  },
  {
    name: 'redundant type guards, assertions and optional chaining',
    plugin: typedPlugin,
    rule: 'no-unnecessary-condition',
    options: [{ checkTypePredicates: true }],
    code: `
      declare function isString(value: unknown): value is string;
      declare function assert(value: unknown): asserts value;
      declare const text: string;
      declare const input: string | number;
      isString(text);
      isString(input);
      assert(true);
      declare const present: { [key: string]: string } | null;
      declare const optional: { [key: string]: string | undefined } | null;
      present?.item?.trim();
      optional?.item?.trim();
    `,
    reports: 3,
  },
  {
    name: 'structurally redundant assertions respect readonly properties',
    plugin: typedPlugin,
    rule: 'no-unnecessary-type-assertion',
    code: `
      interface Source { value: string }
      interface Equivalent { value: string }
      interface ReadonlySource { readonly value: string }
      declare const source: Source;
      const redundant = source as Equivalent;
      const readonlyView = source as ReadonlySource;
    `,
    reports: 1,
  },
  {
    name: 'type parameter usage through signatures and derived types',
    plugin: typedPlugin,
    rule: 'no-unnecessary-type-parameters',
    code: `
      declare function mutable<T>(): [T];
      declare function immutable<T>(): readonly [T];
      declare function dictionary<T>(): { [key: string]: T };
      function echo<T>(this: T) { return this; }
      type Guard = <T>(value: unknown) => value is T;
      function label<T extends string>(value: T) { return \`label:\${value}\` as const; }
      function uppercase<T extends string>(value: T) { return value.toUpperCase() as Uppercase<T>; }
      function pick<T extends { value: string }, Key extends 'value'>(value: T, key: Key) {
        return value[key];
      }
      function compare<T, U>(value: T, target: U) { return 0 as T extends U ? 1 : 0; }
      declare function keys<T>(): keyof T;
    `,
    reports: 3,
  },
  {
    name: 'type parameters in empty and materialized mapped types',
    plugin: typedPlugin,
    rule: 'no-unnecessary-type-parameters',
    code: `
      declare function keys<T>(): { [K in keyof T]: T[K] };
      declare function record<T>(): { [K in 'key']: T };
      declare function empty<T>(): { [K in never]: T };
      declare function single<T>(value: T): void;
    `,
    reports: 3,
  },
  {
    name: 'deprecated overloads and properties reached through inheritance',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    code: `
      import { pick, Contract } from './dependency';
      import { Inherits, Own } from './legacy.js';
      class Implementation implements Contract { value = 1; }
      pick('retired');
      pick(42);
      new Implementation().value;
      new Inherits().read();
      new Own().read();
      void import.meta;
      function target() { return new.target; }
    `,
    dependencies: {
      'dependency.ts': `
        export declare function replacement(): void;
        /** @deprecated Use {@link replacement}. */
        export declare function pick(input: string): void;
        export declare function pick(input: number): void;
        export interface Contract {
          /** @deprecated */
          value: number;
        }
      `,
      'legacy.js': `
        class Base {
          /** @overload
           * @returns {number}
           */
          /** @deprecated Use fresh. */
          read() { return 1; }
        }
        export class Inherits extends Base { read() { return 2; } }
        export class Own extends Base {
          /** @overload
           * @returns {number}
           */
          read() { return 2; }
        }
      `,
    },
    reports: 3,
  },
  {
    name: 'default type arguments of a constructor-valued base class',
    plugin: typedPlugin,
    rule: 'no-unnecessary-type-arguments',
    code: `
      interface Base {}
      declare var Base: { new <T = string>(value: T): Base };
      class Redundant extends Base<string> {}
      class Explicit extends Base<number> {}
    `,
    reports: 1,
  },
  {
    name: 'bracket access through index signatures and named properties',
    plugin: typedPlugin,
    rule: 'dot-notation',
    options: [{ allowIndexSignaturePropertyAccess: true }],
    code: `
      declare const dictionary: { readonly [key: string]: number; known: number };
      dictionary['fromIndex'];
      dictionary['known'];
    `,
    reports: 1,
  },
  {
    name: 'string conversion preserves the enum member exemption',
    plugin: typedPlugin,
    rule: 'no-unnecessary-type-conversion',
    code: `
      enum Status { Ready = 'ready' }
      Status.Ready.toString();
      declare const text: string;
      text.toString();
    `,
    reports: 1,
  },
  {
    name: 'namespace qualification depends on scope and symbol identity',
    plugin: typedPlugin,
    rule: 'no-unnecessary-qualifier',
    code: `
      namespace Outer {
        export type Value = number;
        export const direct: Outer.Value = 1;
        export namespace Inner {
          type Value = string;
          export const shadowed: Outer.Value = 1;
        }
      }
    `,
    reports: 1,
  },
  {
    name: 'named and star exports distinguish types from values across files',
    plugin: typedPlugin,
    rule: 'consistent-type-exports',
    code: `
      export { Item, count } from './dependency';
      export { Missing } from './dependency';
      export * from './types';
      export * from './dependency';
    `,
    dependencies: {
      'dependency.ts': 'export interface Item {} export const count = 1;',
      'types.ts': "export type * from './dependency';",
    },
    reports: 2,
  },
  {
    name: 'readonly parameters check index signatures and their value types',
    plugin: typedPlugin,
    rule: 'prefer-readonly-parameter-types',
    code: `
      declare function immutable(values: { readonly [key: string]: { readonly item: number } }): void;
      declare function mutableIndex(values: { [key: number]: number }): void;
      declare function mutableValue(values: { readonly [key: string]: { item: number } }): void;
    `,
    reports: 2,
  },
  {
    name: 'promise catch callback parameter types and suggestions',
    plugin: typedPlugin,
    rule: 'use-unknown-in-catch-callback-variable',
    code: `
      declare const promise: Promise<void>;
      promise.catch((error: unknown) => {});
      promise.catch(error => {});
    `,
    reports: 1,
  },
  {
    name: 'template interpolation inherits an allowlisted interface',
    plugin: typedPlugin,
    rule: 'restrict-template-expressions',
    options: [{ allow: ['Trusted'] }],
    code: `
      interface Trusted {}
      interface Derived extends Trusted {}
      interface Other {}
      declare const derived: Derived;
      declare const other: Other;
      \`\${derived}\`;
      \`\${other}\`;
    `,
    reports: 1,
  },
  {
    name: 'collection size semantics',
    plugin: sonarPlugin,
    rule: 'no-collection-size-mischeck',
    code: 'declare const list: number[]; declare const set: Set<number>; declare const other: { length: number }; if (list.length < 0) {} if (set.size < 0) {} if (other.length < 0) {}',
    reports: 2,
  },
  {
    name: 'SonarJS recognizes JSDoc-annotated JavaScript constructors',
    plugin: sonarPlugin,
    rule: 'new-operator-misuse',
    options: [{ considerJSDoc: true }],
    extension: 'js',
    code: `
      /** @constructor Creates a box. */
      function Box() { this.value = 1; }
      function compute() { return 1; }
      new Box();
      new compute();
    `,
    reports: 1,
  },
  {
    // SonarJS S3403 uses assignability in both directions for strict equality.
    name: 'SonarJS strict equality checks operand assignability',
    plugin: sonarPlugin,
    rule: 'different-types-comparison',
    code: `
      declare const count: number;
      declare const text: string;
      count === 1;
      count === text;
    `,
    reports: 1,
  },
  {
    name: 'Effector store naming',
    plugin: effectorPlugin,
    rule: 'enforce-store-naming-convention',
    code: 'import { createStore } from "effector"; const count = createStore(0); const $good = createStore(1); const local: { getState(): number } = { getState: () => 0 }; local.getState();',
    reports: 1,
  },
  {
    name: 'Effector no-getState cross-file',
    plugin: effectorPlugin,
    rule: 'no-getState',
    code: 'import { $count } from "./dependency"; const value = $count.getState();',
    dependencies: {
      'dependency.ts':
        'import { createStore } from "effector"; export const $count = createStore(0);',
    },
    reports: 1,
  },
  {
    name: 'Effector no-watch',
    plugin: effectorPlugin,
    rule: 'no-watch',
    code: 'import { createEvent } from "effector"; const changed = createEvent<number>(); changed.watch(value => console.log(value)); interface Event<T> { watch(cb: (value: T) => void): void } declare const fake: Event<number>; fake.watch(() => {});',
    reports: 1,
  },
  {
    name: 'Effector callback signatures',
    plugin: effectorPlugin,
    rule: 'no-unnecessary-combination',
    code: 'import { combine, createStore, sample } from "effector"; const $value = createStore(1); const transform = (n: number) => n + 1; sample({ source: combine($value, transform) }); sample({ source: combine({ $value }) });',
    reports: 1,
  },
  {
    name: 'Effector contextual component signature',
    plugin: effectorPlugin,
    rule: 'mandatory-scope-binding',
    code: 'import type { FC } from "react"; import { createEvent } from "effector"; const clicked = createEvent(); const Button: FC = () => { clicked(); return null; }; declare function render(callback: () => null): void; render(() => null);',
    reports: 1,
  },
  // Broad community type-aware rules & regression cases
  {
    name: 'strict-boolean-expressions with plain interfaces, nullable unions and primitives',
    plugin: typedPlugin,
    rule: 'strict-boolean-expressions',
    options: [{ allowString: false, allowNumber: false }],
    code: `
      interface IPlain { a: number; }
      declare const plain: IPlain;
      declare const maybePlain: IPlain | null;
      declare const str: string;
      declare const num: number;
      declare const flag: boolean;
      if (plain) {}
      if (maybePlain) {}
      if (str) {}
      if (num) {}
      if (flag) {}
    `,
    reports: 3,
  },
  {
    name: 'no-floating-promises with void, await and catch chains',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    code: `
      declare function asyncOp(): Promise<number>;
      async function run() {
        asyncOp();
        void asyncOp();
        await asyncOp();
        asyncOp().catch(() => {});
      }
    `,
    reports: 1,
  },
  {
    name: 'prefer-nullish-coalescing on nullable vs boolean unions',
    plugin: typedPlugin,
    rule: 'prefer-nullish-coalescing',
    code: `
      declare const maybeStr: string | undefined;
      declare const maybeNum: number | null;
      declare const flag: boolean;
      const a = maybeStr || 'fallback';
      const b = maybeNum || 0;
      const c = flag || true;
    `,
    reports: 2,
  },
  {
    name: 'switch-exhaustiveness-check on discriminated union',
    plugin: typedPlugin,
    rule: 'switch-exhaustiveness-check',
    code: `
      type Shape = { kind: 'circle'; r: number } | { kind: 'square'; s: number };
      function area(shape: Shape) {
        switch (shape.kind) {
          case 'circle':
            return shape.r * shape.r;
        }
      }
    `,
    reports: 1,
  },
  {
    name: 'no-base-to-string with plain interfaces and custom toString',
    plugin: typedPlugin,
    rule: 'no-base-to-string',
    code: `
      interface IPlain { a: number; }
      class Custom { toString() { return 'ok'; } }
      declare const plain: IPlain;
      declare const custom: Custom;
      const bad = \`\${plain}\`;
      const good = \`\${custom}\`;
    `,
    reports: 1,
  },
  {
    name: 'no-redundant-type-constituents on unions and intersections',
    plugin: typedPlugin,
    rule: 'no-redundant-type-constituents',
    code: `
      type T1 = 'a' | string;
      type T2 = number & unknown;
      type T3 = string | number;
    `,
    reports: 2,
  },
  {
    name: 'require-await flags async function without await',
    plugin: typedPlugin,
    rule: 'require-await',
    code: `
      async function bad() { return 1; }
      async function good() { return await Promise.resolve(1); }
    `,
    reports: 1,
  },
  {
    name: 'no-meaningless-void-operator on void vs number expressions',
    plugin: typedPlugin,
    rule: 'no-meaningless-void-operator',
    code: `
      declare function noop(): void;
      declare function compute(): number;
      void noop();
      void compute();
    `,
    reports: 1,
  },
  {
    name: 'no-confusing-void-expression in arrow callbacks',
    plugin: typedPlugin,
    rule: 'no-confusing-void-expression',
    code: `
      declare function log(): void;
      const bad = () => log();
      const good = () => { log(); };
    `,
    reports: 1,
  },
  {
    name: 'no-for-in-array on arrays, tuples and plain objects',
    plugin: typedPlugin,
    rule: 'no-for-in-array',
    code: `
      declare const arr: number[];
      declare const tup: [string, number];
      declare const rec: Record<string, number>;
      for (const k in arr) {}
      for (const k in tup) {}
      for (const k in rec) {}
    `,
    reports: 2,
  },
  {
    name: 'no-implied-eval on string vs callback timer arguments',
    plugin: typedPlugin,
    rule: 'no-implied-eval',
    code: `
      declare const fn: () => void;
      declare const src: string;
      setTimeout(src, 10);
      setTimeout(fn, 10);
    `,
    reports: 1,
  },
  {
    name: 'consistent-type-exports resolves tsconfig compilerOptions.paths aliases',
    plugin: typedPlugin,
    rule: 'consistent-type-exports',
    compilerOptions: {
      paths: {
        '@models/*': ['./models/*'],
      },
    },
    dependencies: {
      'models/user.ts': 'export interface User { id: number; }',
    },
    code: `export { User } from '@models/user';`,
    reports: 1,
  },
  {
    name: 'no-deprecated handles namespaced JSX tags and object shorthand properties',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    extension: 'tsx',
    code: `
      /** @deprecated use replacement */
      const oldValue = 1;
      const current = 2;
      export const obj = { oldValue, current };
      export const svg = <svg:path d="M0 0" />;
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-array-prototype-at distinguishes Array from custom class',
    plugin: esxPlugin,
    rule: 'no-array-prototype-at',
    options: [{ aggressive: false }],
    code: `
      declare const list: number[];
      declare const custom: { at(index: number): number };
      list.at(0);
      custom.at(0);
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-string-prototype-replaceall distinguishes string from custom object',
    plugin: esxPlugin,
    rule: 'no-string-prototype-replaceall',
    options: [{ aggressive: false }],
    code: `
      declare const text: string;
      declare const custom: { replaceAll(a: string, b: string): string };
      text.replaceAll('a', 'b');
      custom.replaceAll('a', 'b');
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-array-prototype-includes distinguishes readonly array from custom object',
    plugin: esxPlugin,
    rule: 'no-array-prototype-includes',
    options: [{ aggressive: false }],
    code: `
      declare const items: readonly string[];
      declare const custom: { includes(v: string): boolean };
      items.includes('x');
      custom.includes('x');
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-associative-arrays distinguishes arrays from records',
    plugin: sonarPlugin,
    rule: 'no-associative-arrays',
    extension: 'js',
    code: `
      const arr = [];
      const rec = {};
      arr['foo'] = 1;
      rec['foo'] = 1;
    `,
    reports: 1,
  },
  {
    name: 'SonarJS in-operator-type-error checks right-hand primitive vs object',
    plugin: sonarPlugin,
    rule: 'in-operator-type-error',
    code: `
      declare const num: number;
      declare const obj: { a: number };
      'a' in num;
      'a' in obj;
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-array-delete distinguishes array vs object property deletion',
    plugin: sonarPlugin,
    rule: 'no-array-delete',
    code: `
      const arr = [1, 2, 3];
      const obj: Record<number, number> = { 0: 1 };
      delete arr[0];
      delete obj[0];
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-use-of-empty-return-value flags void return usage',
    plugin: sonarPlugin,
    rule: 'no-use-of-empty-return-value',
    code: `
      function doNothing() { console.log('side effect'); }
      function getValue(): number { return 1; }
      const x = doNothing();
      const y = getValue();
      export { x, y };
    `,
    reports: 1,
  },
  {
    name: 'Effector enforce-effect-naming-convention distinguishes createEffect from plain fn',
    plugin: effectorPlugin,
    rule: 'enforce-effect-naming-convention',
    code: `
      import { createEffect } from 'effector';
      const fetchUser = createEffect(async () => 1);
      const fetchPostFx = createEffect(async () => 2);
      const plain = () => 3;
      export { fetchUser, fetchPostFx, plain };
    `,
    reports: 1,
  },
  // Real community plugin rules exercising PR #2709 hardening & edge cases
  // (synthetic default aliases, empty tuple targets, base types, NodeNext,
  // strict optional/indexed flags, es-x, SonarJS).
  {
    name: 'no-deprecated handles esModuleInterop and resolveJsonModule dynamic imports',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    compilerOptions: {
      esModuleInterop: true,
      resolveJsonModule: true,
    },
    dependencies: {
      'common.cts': [
        '/** @deprecated Use modern instead. */',
        'function legacyCjs() { return 1; }',
        'export = legacyCjs;',
      ].join('\n'),
      'data.json': '{"version": 1}\n',
    },
    include: ['**/*.ts', '**/*.cts', '**/*.json'],
    code: `
      import legacyDefault from './common.cjs';
      export async function load() {
        const dynamicCjs = await import('./common.cjs');
        const dynamicJson = await import('./data.json');
        return [legacyDefault(), dynamicCjs.default(), dynamicJson.default.version];
      }
    `,
    reports: 2,
  },
  {
    name: 'no-misused-spread handles empty tuple literals, tuples, classes, promises and strings',
    plugin: typedPlugin,
    rule: 'no-misused-spread',
    code: `
      class Box { value = 1; method() { return this.value; } }
      declare const promise: Promise<number>;
      declare const text: string;
      const empty: [] = [];
      const pair: [number, string] = [1, 'a'];
      const plain = { a: 1 };
      export const okEmpty = [...empty];
      export const okPair = [...pair];
      export const okPlain = { ...plain };
      export const badPromise = { ...promise };
      export const badClass = { ...new Box() };
      export const badString = [...text];
    `,
    reports: 3,
  },
  {
    name: 'strict-void-return walks class and interface base types',
    plugin: typedPlugin,
    rule: 'strict-void-return',
    code: `
      declare function hook(cb: () => void): void;
      hook(() => 1);
      hook(() => { return; });
      interface Base { run(): void; }
      class Sub implements Base { run() { return 42; } }
      export { Sub };
    `,
    reports: 2,
  },
  {
    name: 'only-throw-error walks Error subclass hierarchy via getBaseTypes',
    plugin: typedPlugin,
    rule: 'only-throw-error',
    code: `
      class CustomError extends Error {}
      class DeepError extends CustomError {}
      class Plain { message = 'nope'; }
      export function run(kind: number) {
        if (kind === 0) throw new Error('ok');
        if (kind === 1) throw new DeepError('ok');
        if (kind === 2) throw new Plain();
        throw 'boom';
      }
    `,
    reports: 2,
  },
  {
    name: 'prefer-promise-reject-errors checks Error subclasses vs primitive rejections',
    plugin: typedPlugin,
    rule: 'prefer-promise-reject-errors',
    code: `
      class CustomError extends Error {}
      export const ok1 = Promise.reject(new Error('ok'));
      export const ok2 = Promise.reject(new CustomError('ok'));
      export const bad1 = Promise.reject('boom');
      export const bad2 = Promise.reject({ message: 'plain' });
    `,
    reports: 2,
  },
  {
    name: 'no-useless-default-assignment on non-optional params, objects and tuples',
    plugin: typedPlugin,
    rule: 'no-useless-default-assignment',
    code: `
      export function params(req: number = 1, opt?: number) {
        return req + (opt ?? 0);
      }
      export function destruct(obj: { req: number; opt?: number }, tup: [string]) {
        const { req = 1, opt = 2 } = obj;
        const [first = 'x'] = tup;
        return [req, opt, first];
      }
    `,
    reports: 2,
  },
  {
    name: 'require-array-sort-compare distinguishes numeric arrays from string arrays and tuples',
    plugin: typedPlugin,
    rule: 'require-array-sort-compare',
    code: `
      declare const nums: number[];
      declare const mixed: (string | number)[];
      declare const strs: string[];
      declare const tup: [number, number];
      nums.sort();
      nums.sort((a, b) => a - b);
      mixed.sort();
      strs.sort();
      tup.sort();
    `,
    reports: 2,
  },
  {
    name: 'no-unnecessary-condition with exactOptionalPropertyTypes and noUncheckedIndexedAccess',
    plugin: typedPlugin,
    rule: 'no-unnecessary-condition',
    compilerOptions: {
      exactOptionalPropertyTypes: true,
      noUncheckedIndexedAccess: true,
    },
    code: `
      interface Config { req: string; opt?: string; }
      export function check(cfg: Config, list: string[], dict: Record<string, number>) {
        const a = cfg.req?.trim();
        const b = cfg.opt?.trim();
        const c = cfg.opt !== undefined ? cfg.opt : '';
        const d = cfg.opt !== null ? cfg.opt : '';
        const e = list[0]?.toUpperCase();
        const f = dict['k']?.toFixed();
        return [a, b, c, d, e, f];
      }
    `,
    reports: 2,
  },
  {
    name: 'strict-boolean-expressions with strictNullChecks disabled',
    plugin: typedPlugin,
    rule: 'strict-boolean-expressions',
    compilerOptions: {
      strictNullChecks: false,
    },
    options: [
      {
        allowString: false,
        allowNumber: false,
        allowNullableObject: false,
        allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing: true,
      },
    ],
    code: `
      declare const str: string;
      declare const num: number;
      declare const flag: boolean;
      if (str) {}
      if (num) {}
      if (flag) {}
    `,
    reports: 2,
  },
  {
    name: 'prefer-optional-chain on nested nullable properties and methods',
    plugin: typedPlugin,
    rule: 'prefer-optional-chain',
    code: `
      interface Node { next?: { label: string; format?: () => string } }
      export function inspect(node: Node | null | undefined) {
        const a = node && node.next && node.next.label;
        const b = node != null && node.next != null && node.next.format ? node.next.format() : undefined;
        return [a, b];
      }
    `,
    reports: 2,
  },
  {
    name: 'prefer-readonly distinguishes mutated vs unmutated private members',
    plugin: typedPlugin,
    rule: 'prefer-readonly',
    code: `
      export class Counter {
        private neverMutated = 1;
        private mutated = 0;
        constructor() { this.neverMutated = 2; }
        inc() { this.mutated += this.neverMutated; }
      }
    `,
    reports: 1,
  },
  {
    name: 'related-getter-setter-pairs checks class and interface accessor assignability',
    plugin: typedPlugin,
    rule: 'related-getter-setter-pairs',
    code: `
      export interface Good { get value(): string; set value(v: string | number); }
      export interface Bad { get value(): string; set value(v: number); }
      export class Impl {
        get count(): number { return 1; }
        set count(_v: boolean) {}
      }
    `,
    reports: 2,
  },
  {
    name: 'no-unsafe-call flags calling or constructing any values',
    plugin: typedPlugin,
    rule: 'no-unsafe-call',
    code: `
      declare const anyVal: any;
      declare const fn: () => void;
      anyVal();
      new anyVal();
      fn();
    `,
    reports: 2,
  },
  {
    name: 'no-unsafe-member-access distinguishes any property chains from typed properties',
    plugin: typedPlugin,
    rule: 'no-unsafe-member-access',
    code: `
      declare const anyVal: any;
      declare const typed: { prop: { leaf: number } };
      export const bad = anyVal.prop;
      export const good = typed.prop.leaf;
    `,
    reports: 1,
  },
  {
    name: 'no-unsafe-enum-comparison checks enum vs literal and cross-enum comparisons',
    plugin: typedPlugin,
    rule: 'no-unsafe-enum-comparison',
    code: `
      enum A { One = 1, Two = 2 }
      enum B { One = 1 }
      declare const a: A;
      declare const n: number;
      export const ok = a === A.One;
      export const badNum = a === n;
      export const badCross = a === (B.One as unknown as B);
    `,
    reports: 2,
  },
  {
    name: 'no-deprecated under NodeNext with mts and cts modules',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    extension: 'mts',
    compilerOptions: {
      module: 'NodeNext',
      moduleResolution: 'NodeNext',
    },
    dependencies: {
      'helper.cts': [
        '/** @deprecated Use v2 */',
        'function legacy() { return 1; }',
        'export = legacy;',
      ].join('\n'),
      'esm.mts': [
        '/** @deprecated */',
        'export function oldEsm() { return 2; }',
        'export function freshEsm() { return 3; }',
      ].join('\n'),
    },
    include: ['**/*.mts', '**/*.cts'],
    code: `
      import legacy from './helper.cjs';
      import { oldEsm, freshEsm } from './esm.mjs';
      export const out = [legacy(), oldEsm(), freshEsm()];
    `,
    reports: 2,
  },
  {
    name: 'no-floating-promises under NodeNext in uppercase NODE_MODULES directory',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    fileName: 'NODE_MODULES/input.ts',
    compilerOptions: {
      module: 'NodeNext',
      moduleResolution: 'NodeNext',
    },
    include: ['NODE_MODULES/input.ts'],
    exclude: [],
    dependencies: {
      'package.json': JSON.stringify({ type: 'module' }),
    },
    code: `
      export async function task() { return 1; }
      task();
      void task();
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-array-prototype-flat distinguishes arrays from custom objects',
    plugin: esxPlugin,
    rule: 'no-array-prototype-flat',
    options: [{ aggressive: false }],
    code: `
      declare const nested: number[][];
      declare const custom: { flat(): number[] };
      nested.flat();
      custom.flat();
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-array-prototype-tosorted distinguishes arrays from custom objects',
    plugin: esxPlugin,
    rule: 'no-array-prototype-tosorted',
    options: [{ aggressive: false }],
    compilerOptions: {
      target: 'ES2023',
    },
    code: `
      declare const list: number[];
      declare const custom: { toSorted(): number[] };
      list.toSorted();
      custom.toSorted();
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-string-prototype-at distinguishes strings from custom objects',
    plugin: esxPlugin,
    rule: 'no-string-prototype-at',
    options: [{ aggressive: false }],
    code: `
      declare const text: string;
      declare const custom: { at(index: number): string };
      text.at(0);
      custom.at(0);
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-promise-any distinguishes Promise.any from custom objects',
    plugin: esxPlugin,
    rule: 'no-promise-any',
    code: `
      declare const custom: { any<T>(items: T[]): T };
      void Promise.any([Promise.resolve(1)]);
      custom.any([1]);
    `,
    reports: 1,
  },
  {
    name: 'eslint-plugin-es-x no-object-hasown distinguishes Object.hasOwn from custom objects',
    plugin: esxPlugin,
    rule: 'no-object-hasown',
    code: `
      declare const custom: { hasOwn(obj: object, key: string): boolean };
      Object.hasOwn({}, 'a');
      custom.hasOwn({}, 'a');
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-misleading-array-reverse distinguishes mutating array calls from copies and custom classes',
    plugin: sonarPlugin,
    rule: 'no-misleading-array-reverse',
    code: `
      declare const items: number[];
      declare const custom: { reverse(): number[] };
      const bad = items.reverse();
      const good = [...items].reverse();
      const customRes = custom.reverse();
      export { bad, good, customRes };
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-redundant-optional flags optional properties with explicit undefined',
    plugin: sonarPlugin,
    rule: 'no-redundant-optional',
    code: `
      export interface Shape { a?: string | undefined; b?: string; }
      export function run(x?: number | undefined, y?: number) { return [x, y]; }
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-useless-intersection flags redundant never intersections',
    plugin: sonarPlugin,
    rule: 'no-useless-intersection',
    code: `
      export type BadNever = string & never;
      export type BadDup = number & number;
      export type GoodBrand = string & { readonly __brand: unique symbol };
    `,
    reports: 1,
  },
  {
    name: 'SonarJS no-in-misuse flags in operator on arrays vs plain objects',
    plugin: sonarPlugin,
    rule: 'no-in-misuse',
    code: `
      declare const arr: string[];
      declare const obj: Record<string, number>;
      export const bad = 'a' in arr;
      export const good = 'a' in obj;
    `,
    reports: 1,
  },
  {
    name: 'SonarJS void-use flags void operator on non-void vs void expressions',
    plugin: sonarPlugin,
    rule: 'void-use',
    code: `
      export function run(x: number) {
        void x;
        return void 0;
      }
    `,
    reports: 1,
  },
  // Remaining @typescript-eslint type-aware rules (completing 60/61 coverage;
  // consistent-return requires ESLint onCodePath* control-flow hooks which
  // are not implemented in the JS plugin runtime).
  {
    name: 'naming-convention enforces type-filtered boolean prefixes and symbol kinds',
    plugin: typedPlugin,
    rule: 'naming-convention',
    options: [
      {
        selector: 'variable',
        types: ['boolean'],
        format: ['PascalCase'],
        prefix: ['is', 'has'],
      },
      {
        selector: 'interface',
        format: ['PascalCase'],
      },
      {
        selector: 'enumMember',
        format: ['UPPER_CASE'],
      },
    ],
    code: `
      export const isReady = true;
      export const enabled = false;
      export const count = 1;
      export interface GoodShape { a: number; }
      export interface bad_shape { a: number; }
      export enum Kind { GOOD_KEY = 1, badKey = 2 }
    `,
    reports: 3,
  },
  {
    name: 'no-array-delete flags deleting elements on arrays and tuples but not records',
    plugin: typedPlugin,
    rule: 'no-array-delete',
    code: `
      declare const arr: number[];
      declare const tup: [string, number];
      declare const rec: Record<number, string>;
      delete arr[0];
      delete tup[1];
      delete rec[0];
    `,
    reports: 2,
  },
  {
    name: 'no-duplicate-type-constituents flags duplicate union, intersection and optional undefined types',
    plugin: typedPlugin,
    rule: 'no-duplicate-type-constituents',
    code: `
      type Item = { a: number };
      export type DupUnion = string | number | string;
      export type DupInter = Item & Item;
      export function opt(x?: string | undefined) { return x; }
      export type Clean = string | number;
    `,
    reports: 3,
  },
  {
    name: 'no-mixed-enums flags enums mixing numeric and string members',
    plugin: typedPlugin,
    rule: 'no-mixed-enums',
    code: `
      export enum Mixed { First = 0, Second = 'two' }
      export enum Numeric { A = 0, B = 1 }
      export enum Str { A = 'a', B = 'b' }
    `,
    reports: 1,
  },
  {
    name: 'no-unnecessary-boolean-literal-compare distinguishes boolean from nullable boolean',
    plugin: typedPlugin,
    rule: 'no-unnecessary-boolean-literal-compare',
    code: `
      declare const flag: boolean;
      declare const maybeFlag: boolean | undefined;
      export const bad1 = flag === true;
      export const bad2 = flag !== false;
      export const good = maybeFlag === true;
    `,
    reports: 2,
  },
  {
    name: 'no-unnecessary-template-expression flags string-only interpolations with autofix',
    plugin: typedPlugin,
    rule: 'no-unnecessary-template-expression',
    code: `
      declare const text: string;
      declare const num: number;
      export const bad = \`\${text}\`;
      export const good1 = \`\${num}\`;
      export const good2 = \`prefix-\${text}\`;
    `,
    reports: 1,
  },
  {
    name: 'no-unsafe-unary-minus flags non-numeric operands and allows number and bigint',
    plugin: typedPlugin,
    rule: 'no-unsafe-unary-minus',
    code: `
      declare const text: string;
      declare const obj: { a: number };
      declare const num: number;
      declare const big: bigint;
      export const bad1 = -text;
      export const bad2 = -obj;
      export const good1 = -num;
      export const good2 = -big;
    `,
    reports: 2,
  },
  {
    name: 'non-nullable-type-assertion-style suggests non-null assertion for nullable assertions',
    plugin: typedPlugin,
    rule: 'non-nullable-type-assertion-style',
    code: `
      declare const maybeStr: string | undefined;
      declare const union: string | number;
      export const bad = maybeStr as string;
      export const good = union as string;
    `,
    reports: 1,
  },
  {
    name: 'prefer-destructuring respects type annotations and object/array property access',
    plugin: typedPlugin,
    rule: 'prefer-destructuring',
    code: `
      declare const obj: { value: string; count: number };
      declare const arr: number[];
      export const value = obj.value;
      export const first = arr[0];
      export const { count } = obj;
    `,
    reports: 2,
  },
  {
    name: 'prefer-find flags array filter()[0] and ignores custom objects',
    plugin: typedPlugin,
    rule: 'prefer-find',
    code: `
      declare const nums: number[];
      declare const custom: { filter(fn: (x: number) => boolean): number[] };
      export const bad = nums.filter((n) => n > 0)[0];
      export const good1 = nums.find((n) => n > 0);
      export const good2 = custom.filter((n) => n > 0)[0];
    `,
    reports: 1,
  },
  {
    name: 'prefer-includes flags indexOf comparisons on arrays and strings but not custom objects',
    plugin: typedPlugin,
    rule: 'prefer-includes',
    code: `
      declare const nums: number[];
      declare const text: string;
      declare const custom: { indexOf(v: number): number };
      export const bad1 = nums.indexOf(1) !== -1;
      export const bad2 = text.indexOf('a') === -1;
      export const good = custom.indexOf(1) !== -1;
    `,
    reports: 2,
  },
  {
    name: 'prefer-reduce-type-parameter flags asserted initial value on Array.prototype.reduce',
    plugin: typedPlugin,
    rule: 'prefer-reduce-type-parameter',
    code: `
      declare const nums: number[];
      export const bad = nums.reduce(
        (acc, n) => ({ ...acc, [n]: true }),
        {} as Record<number, boolean>,
      );
      export const good = nums.reduce<Record<number, boolean>>(
        (acc, n) => ({ ...acc, [n]: true }),
        {},
      );
    `,
    reports: 1,
  },
  {
    name: 'prefer-regexp-exec flags non-global string.match calls and ignores global regexes',
    plugin: typedPlugin,
    rule: 'prefer-regexp-exec',
    code: `
      declare const text: string;
      declare const custom: { match(re: RegExp): string[] | null };
      export const bad = text.match(/foo/);
      export const goodGlobal = text.match(/foo/g);
      export const goodCustom = custom.match(/foo/);
    `,
    reports: 1,
  },
  {
    name: 'prefer-string-starts-ends-with flags string prefix/suffix checks and ignores arrays',
    plugin: typedPlugin,
    rule: 'prefer-string-starts-ends-with',
    code: `
      declare const text: string;
      declare const arr: string[];
      export const bad1 = text.slice(0, 3) === 'foo';
      export const bad2 = /^bar/.test(text);
      export const bad3 = text[0] === 'a';
      export const goodArr = arr[0] === 'a';
      export const goodStarts = text.startsWith('foo');
    `,
    reports: 3,
  },
  {
    name: 'promise-function-async flags non-async functions returning Promises',
    plugin: typedPlugin,
    rule: 'promise-function-async',
    code: `
      export function bad() {
        return Promise.resolve(1);
      }
      export async function goodAsync() {
        return 1;
      }
      export function goodSync() {
        return 1;
      }
    `,
    reports: 1,
  },
  // @tanstack/eslint-plugin-query — full 8/8 rule suite (including type-aware rules)
  {
    name: '@tanstack/query no-void-query-fn checks sync, async, union, nested Promise and method shorthand queryFn',
    plugin: tanstackQueryPlugin,
    rule: 'no-void-query-fn',
    code: `
      import { queryOptions, useQuery } from '@tanstack/react-query';
      declare function ping(): void;
      declare function pingAsync(): Promise<void>;
      declare const cond: boolean;
      export function useExamples() {
        useQuery({ queryKey: ['sync-void'], queryFn: () => { ping(); } });
        useQuery({ queryKey: ['async-void'], queryFn: async () => { await pingAsync(); } });
        useQuery({ queryKey: ['maybe-undef'], queryFn: async () => (cond ? undefined : 42) });
        useQuery({ queryKey: ['nested-void'], queryFn: () => Promise.resolve(pingAsync()) });
        useQuery({ queryKey: ['method-void'], async queryFn() { await pingAsync(); } });
        useQuery({ queryKey: ['ok-val'], queryFn: async () => ({ ok: true }) });
        return queryOptions({ queryKey: ['ok-opts'], queryFn: () => 123 });
      }
    `,
    reports: 5,
  },
  {
    name: '@tanstack/query no-void-query-fn resolves cross-file imported queryFn signatures',
    plugin: tanstackQueryPlugin,
    rule: 'no-void-query-fn',
    dependencies: {
      'api.ts': [
        'export async function fetchVoid(): Promise<void> {}',
        'export async function fetchMaybe(flag: boolean): Promise<string | undefined> { return flag ? "ok" : undefined; }',
        'export async function fetchUser(): Promise<{ id: number }> { return { id: 1 }; }',
      ].join('\n'),
    },
    code: `
      import { useInfiniteQuery, useSuspenseQuery } from '@tanstack/react-query';
      import { fetchMaybe, fetchUser, fetchVoid } from './api';
      export function useCrossFile() {
        useSuspenseQuery({ queryKey: ['v'], queryFn: fetchVoid });
        useSuspenseQuery({ queryKey: ['m'], queryFn: () => fetchMaybe(true) });
        useSuspenseQuery({ queryKey: ['u'], queryFn: fetchUser });
        useInfiniteQuery({
          queryKey: ['inf'],
          queryFn: () => fetchVoid(),
          initialPageParam: 0,
          getNextPageParam: () => undefined,
        });
      }
    `,
    reports: 3,
  },
  {
    name: '@tanstack/query no-rest-destructuring flags direct hooks and useQueries array patterns',
    plugin: tanstackQueryPlugin,
    rule: 'no-rest-destructuring',
    code: `
      import { useInfiniteQuery, useQueries, useQuery, useSuspenseQuery } from '@tanstack/react-query';
      export function useDirect() {
        const { data: d1, ...rest1 } = useQuery({ queryKey: ['a'], queryFn: async () => 1 });
        const { data: d2, ...rest2 } = useSuspenseQuery({ queryKey: ['b'], queryFn: async () => 2 });
        const { data: d3, ...rest3 } = useInfiniteQuery({
          queryKey: ['c'],
          queryFn: async () => 3,
          initialPageParam: 0,
          getNextPageParam: () => undefined,
        });
        const [{ data: d4, ...rest4 }] = useQueries({
          queries: [{ queryKey: ['d'], queryFn: async () => 4 }],
        });
        const { data: okData, isPending } = useQuery({ queryKey: ['ok'], queryFn: async () => 5 });
        return [d1, rest1, d2, rest2, d3, rest3, d4, rest4, okData, isPending];
      }
    `,
    reports: 4,
  },
  {
    name: '@tanstack/query no-rest-destructuring detects custom wrapper hooks and reassigned query variables via type checker',
    plugin: tanstackQueryPlugin,
    rule: 'no-rest-destructuring',
    dependencies: {
      'hooks.ts': [
        "import { useInfiniteQuery, useQuery, useSuspenseQuery } from '@tanstack/react-query';",
        "export function useUserQuery() { return useQuery({ queryKey: ['user'], queryFn: async () => ({ id: 1 }) }); }",
        "export function useSuspenseUser() { return useSuspenseQuery({ queryKey: ['su'], queryFn: async () => ({ id: 1 }) }); }",
        "export function usePagedQuery() { return useInfiniteQuery({ queryKey: ['p'], queryFn: async () => 1, initialPageParam: 0, getNextPageParam: () => undefined }); }",
        'export function useLocalState() { return { data: 1, loading: false, extra: true }; }',
      ].join('\n'),
    },
    code: `
      import { useLocalState, usePagedQuery, useSuspenseUser, useUserQuery } from './hooks';
      export function useWrapped() {
        const { data: u, ...restUser } = useUserQuery();
        const { data: s, ...restSuspense } = useSuspenseUser();
        const { data: p, ...restPaged } = usePagedQuery();
        const query = useUserQuery();
        const { data: qd, ...restVar } = query;
        const { data: localData, ...restLocal } = useLocalState();
        return [u, restUser, s, restSuspense, p, restPaged, qd, restVar, localData, restLocal];
      }
    `,
    reports: 4,
  },
  {
    name: '@tanstack/query exhaustive-deps checks missing keys, nested paths and queryOptions',
    plugin: tanstackQueryPlugin,
    rule: 'exhaustive-deps',
    code: `
      import { queryOptions, useQuery } from '@tanstack/react-query';
      declare function fetchItem(id: string, filter: { page: number }): Promise<string>;
      export function useItems(id: string, filter: { page: number }) {
        useQuery({
          queryKey: ['items'],
          queryFn: () => fetchItem(id, filter),
        });
        useQuery({
          queryKey: ['items', id, filter],
          queryFn: () => fetchItem(id, filter),
        });
        return queryOptions({
          queryKey: ['opt', id],
          queryFn: () => fetchItem(id, filter),
        });
      }
    `,
    reports: 2,
  },
  {
    name: '@tanstack/query exhaustive-deps honors allowlist variables and type annotations',
    plugin: tanstackQueryPlugin,
    rule: 'exhaustive-deps',
    options: [
      {
        allowlist: {
          variables: ['apiClient'],
          types: ['StableService'],
        },
      },
    ],
    code: `
      import { useQuery } from '@tanstack/react-query';
      interface StableService { get(id: string): Promise<string>; }
      interface ApiClient { fetch(id: string): Promise<string>; }
      export function useAllowed(apiClient: ApiClient, service: StableService, id: string, missing: number) {
        useQuery({
          queryKey: ['allowed', id],
          queryFn: () => Promise.all([apiClient.fetch(id), service.get(id)]),
        });
        useQuery({
          queryKey: ['missing-dep', id],
          queryFn: () => service.get(id + String(missing)),
        });
      }
    `,
    reports: 1,
  },
  {
    name: '@tanstack/query stable-query-client flags unstable QueryClient creation inside components with autofix',
    plugin: tanstackQueryPlugin,
    rule: 'stable-query-client',
    extension: 'tsx',
    code: `
      import { QueryClient } from '@tanstack/react-query';
      import { useState } from 'react';
      export const moduleClient = new QueryClient();
      export function BadComponent() {
        const queryClient = new QueryClient();
        return <div>{String(Boolean(queryClient))}</div>;
      }
      export function GoodComponent() {
        const [queryClient] = useState(() => new QueryClient());
        return <div>{String(Boolean(queryClient))}</div>;
      }
    `,
    reports: 1,
  },
  {
    name: '@tanstack/query no-unstable-deps flags hooks depending on full useQuery and useMutation results',
    plugin: tanstackQueryPlugin,
    rule: 'no-unstable-deps',
    code: `
      import { useMutation, useQuery } from '@tanstack/react-query';
      import { useCallback, useEffect } from 'react';
      export function useEffects() {
        const query = useQuery({ queryKey: ['k'], queryFn: async () => 1 });
        const mutation = useMutation({ mutationFn: async (n: number) => n });
        useEffect(() => {
          void query.data;
        }, [query]);
        const trigger = useCallback(() => {
          mutation.mutate(1);
        }, [mutation]);
        useEffect(() => {
          void query.data;
        }, [query.data]);
        return trigger;
      }
    `,
    reports: 2,
  },
  {
    name: '@tanstack/query infinite-query-property-order enforces property order with autofix',
    plugin: tanstackQueryPlugin,
    rule: 'infinite-query-property-order',
    code: `
      import { infiniteQueryOptions, useInfiniteQuery } from '@tanstack/react-query';
      export function usePaged() {
        useInfiniteQuery({
          queryKey: ['bad'],
          getNextPageParam: () => undefined,
          queryFn: async () => 1,
          initialPageParam: 0,
        });
        return infiniteQueryOptions({
          queryKey: ['good'],
          queryFn: async () => 1,
          initialPageParam: 0,
          getNextPageParam: () => undefined,
        });
      }
    `,
    reports: 1,
  },
  {
    name: '@tanstack/query mutation-property-order enforces callback order with autofix',
    plugin: tanstackQueryPlugin,
    rule: 'mutation-property-order',
    code: `
      import { useMutation } from '@tanstack/react-query';
      export function useMut() {
        useMutation({
          mutationFn: async (v: number) => v,
          onSettled: () => {},
          onMutate: () => ({ prev: 1 }),
          onError: (_e, _v, ctx) => ctx,
        });
        useMutation({
          mutationFn: async (v: number) => v,
          onMutate: () => ({ prev: 1 }),
          onError: (_e, _v, ctx) => ctx,
          onSettled: () => {},
        });
      }
    `,
    reports: 1,
  },
  {
    name: '@tanstack/query prefer-query-options flags inline options on hooks and QueryClient methods vs queryOptions',
    plugin: tanstackQueryPlugin,
    rule: 'prefer-query-options',
    code: `
      import { queryOptions, useQuery, useQueryClient } from '@tanstack/react-query';
      const userOpts = queryOptions({ queryKey: ['user'], queryFn: async () => 1 });
      export function usePrefer() {
        const qc = useQueryClient();
        useQuery({ queryKey: ['inline'], queryFn: async () => 1 });
        void qc.fetchQuery({ queryKey: ['inline-fetch'], queryFn: async () => 2 });
        return useQuery(userOpts);
      }
    `,
    reports: 2,
  },
  // Real community plugin rules exercising program.sourceFileToPackageName
  // (direct, nested duplicate, scoped, @types, ambient compilerOptions.types,
  // implicit jsx-runtime/tslib) and checked CommonJS JS.
  {
    name: 'no-floating-promises allowForKnownSafePromises matches compilerOptions.types @types/ambient declarations',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    compilerOptions: {
      types: ['ambient'],
    },
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'ambient' },
        ],
      },
    ],
    dependencies: {
      'node_modules/@types/ambient/package.json': JSON.stringify({
        name: '@types/ambient',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/ambient/index.d.ts': [
        'interface SafeTask extends Promise<void> {}',
        'declare function runAmbient(): SafeTask;',
      ].join('\n'),
    },
    code: `
      declare function runRaw(): Promise<void>;
      runAmbient();
      runRaw();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises allowForKnownSafePromises matches depth-limited JS package admitted via shorter import path',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    compilerOptions: {
      allowJs: true,
      maxNodeModuleJsDepth: 2,
    },
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'leaf' },
        ],
      },
    ],
    dependencies: {
      'node_modules/outer/package.json': JSON.stringify({
        name: 'outer',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/outer/index.d.ts': [
        'import { run } from "middle";',
        'export declare const outerVal: typeof run;',
      ].join('\n'),
      'node_modules/middle/package.json': JSON.stringify({
        name: 'middle',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/middle/index.d.ts': [
        'import { run } from "leaf";',
        'export { run };',
      ].join('\n'),
      'node_modules/leaf/package.json': JSON.stringify({
        name: 'leaf',
        version: '1.0.0',
        main: 'index.js',
      }),
      'node_modules/leaf/index.js': [
        'export class SafeTask extends Promise {}',
        'export function run() { return new SafeTask((r) => r()); }',
      ].join('\n'),
    },
    code: `
      import { outerVal } from 'outer';
      import { run } from 'middle';
      declare function runRaw(): Promise<void>;
      void outerVal;
      run();
      runRaw();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises allowForKnownSafePromises ignores unused paths directory fallback',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    include: ['input.ts'],
    compilerOptions: {
      paths: { alias: ['./vendor/pkg/src/direct.d.ts', './vendor/pkg'] },
      types: [],
    },
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'vendored' },
        ],
      },
    ],
    dependencies: {
      'node_modules/facade/package.json': JSON.stringify({
        name: 'facade',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/facade/index.d.ts': 'export { run } from "alias";\n',
      'vendor/pkg/package.json': JSON.stringify({
        name: 'vendored',
        version: '1.0.0',
        types: 'src/direct.d.ts',
      }),
      'vendor/pkg/src/direct.d.ts': [
        'export interface SafeTask extends Promise<void> {}',
        'export declare function run(): SafeTask;',
      ].join('\n'),
    },
    code: `
      import { run } from 'facade';
      run();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises allowForKnownSafePromises matches @types manifest pointing to sibling directory',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    compilerOptions: {
      types: ['ambient'],
    },
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'ambient' },
        ],
      },
    ],
    dependencies: {
      'node_modules/@types/ambient/package.json': JSON.stringify({
        name: '@types/ambient',
        version: '1.0.0',
        types: '../emitted/index.d.ts',
      }),
      'node_modules/@types/emitted/index.d.ts': [
        'interface SafeTask extends Promise<void> {}',
        'declare function runAmbient(): SafeTask;',
      ].join('\n'),
    },
    code: `
      declare function runRaw(): Promise<void>;
      runAmbient();
      runRaw();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises allowForKnownSafePromises does not bleed failed first typeRoot manifest into second typeRoot',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    compilerOptions: {
      typeRoots: ['./node_modules/first', './node_modules/second'],
      types: ['ambient'],
    },
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'ghost' },
        ],
      },
    ],
    dependencies: {
      'node_modules/first/ambient/package.json': JSON.stringify({
        name: 'ghost',
        version: '1.0.0',
        main: '../../second/ambient.mjs',
      }),
      'node_modules/second/ambient.mjs': 'export const x = 1;\n',
      'node_modules/second/ambient.d.ts': [
        'interface SafeTask extends Promise<void> {}',
        'declare function runAmbient(): SafeTask;',
      ].join('\n'),
    },
    code: `
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises allowForKnownSafePromises matches platform-specific arbitrary-extension declaration',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    compilerOptions: {
      types: ['ambient'],
      moduleSuffixes: ['.native'],
      allowArbitraryExtensions: true,
    },
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'ambient' },
        ],
      },
    ],
    dependencies: {
      'node_modules/@types/ambient/package.json': JSON.stringify({
        name: '@types/ambient',
        version: '1.0.0',
        main: './theme.css',
      }),
      'node_modules/@types/ambient/theme.css': '.root {}\n',
      'node_modules/@types/ambient/theme.d.css.native.ts': [
        'interface SafeTask extends Promise<void> {}',
        'declare function runAmbient(): SafeTask;',
      ].join('\n'),
    },
    code: `
      declare function runRaw(): Promise<void>;
      runAmbient();
      runRaw();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises allowForKnownSafePromises resolves direct and nested duplicate packages',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'pkg-shared' },
        ],
      },
    ],
    dependencies: {
      'node_modules/pkg-shared/package.json': JSON.stringify({
        name: 'pkg-shared',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-shared/index.d.ts':
        'export interface SafeTask extends Promise<void> { readonly __shared: true; }\nexport declare function runDirect(): SafeTask;\n',
      'node_modules/pkg-nested/package.json': JSON.stringify({
        name: 'pkg-nested',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-nested/index.d.ts':
        'import type { SafeTask } from "pkg-shared";\nexport declare function runNested(): SafeTask;\n',
      'node_modules/pkg-nested/node_modules/pkg-shared/package.json':
        JSON.stringify({
          name: 'pkg-shared',
          version: '2.0.0',
          types: 'index.d.ts',
        }),
      'node_modules/pkg-nested/node_modules/pkg-shared/index.d.ts':
        'export interface SafeTask extends Promise<void> { readonly __nested: true; }\n',
      'node_modules/pkg-other/package.json': JSON.stringify({
        name: 'pkg-other',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-other/index.d.ts':
        'export interface SafeTask extends Promise<void> { readonly __other: true; }\nexport declare function runOther(): SafeTask;\n',
    },
    code: `
      import { runDirect } from 'pkg-shared';
      import { runNested } from 'pkg-nested';
      import { runOther } from 'pkg-other';
      interface SafeTask extends Promise<void> { readonly __local: true; }
      declare function runLocal(): SafeTask;
      runDirect();
      runNested();
      runOther();
      runLocal();
    `,
    reports: 2,
  },
  {
    name: 'no-floating-promises allowForKnownSafeCalls matches scoped package declarations',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafeCalls: [
          { from: 'package', name: 'dispatch', package: '@acme/tasks' },
          { from: 'package', name: 'enqueue', package: '@acme/jobs' },
        ],
      },
    ],
    dependencies: {
      'node_modules/@acme/tasks/package.json': JSON.stringify({
        name: '@acme/tasks',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@acme/tasks/index.d.ts':
        'export declare function dispatch(): Promise<void>;\nexport declare function unsafeRun(): Promise<void>;\n',
      'node_modules/@types/acme__jobs/package.json': JSON.stringify({
        name: '@types/acme__jobs',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/acme__jobs/index.d.ts':
        'export declare function enqueue(): Promise<void>;\nexport declare function unsafeJob(): Promise<void>;\n',
    },
    code: `
      import { dispatch, unsafeRun } from '@acme/tasks';
      import { enqueue, unsafeJob } from '@acme/jobs';
      dispatch();
      unsafeRun();
      enqueue();
      unsafeJob();
    `,
    reports: 2,
  },
  {
    name: 'no-floating-promises wildcard typeRoots assigns shared declaration to first root package (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'zeta' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./node_modules/one', './node_modules/two'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/one/zeta/package.json': JSON.stringify({
        name: '@types/zeta',
        version: '1.0.0',
        types: '../../lib/safe/index.d.ts',
      }),
      'node_modules/two/alfa/package.json': JSON.stringify({
        name: '@types/alfa',
        version: '1.0.0',
        types: '../../lib/safe/index.d.ts',
      }),
      'node_modules/lib/safe/index.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises wildcard typeRoots assigns shared declaration to first root package (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'alfa' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./node_modules/one', './node_modules/two'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/one/zeta/package.json': JSON.stringify({
        name: '@types/zeta',
        version: '1.0.0',
        types: '../../lib/safe/index.d.ts',
      }),
      'node_modules/two/alfa/package.json': JSON.stringify({
        name: '@types/alfa',
        version: '1.0.0',
        types: '../../lib/safe/index.d.ts',
      }),
      'node_modules/lib/safe/index.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises nested package in Unicode project path matches child package (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    fileName: '项目/input.ts',
    include: ['项目/input.ts'],
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'child' },
        ],
      },
    ],
    dependencies: {
      '项目/node_modules/outer/package.json': JSON.stringify({
        name: 'outer',
        version: '1.0.0',
      }),
      '项目/node_modules/outer/sub/package.json': JSON.stringify({
        name: 'child',
        version: '1.0.0',
        types: '../gen/index.d.ts',
      }),
      '项目/node_modules/outer/gen/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function runAmbient(): SafeTask;\n',
    },
    code: `
      import { runAmbient } from 'outer/sub';
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises nested package in Unicode project path does not match parent package (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    fileName: '项目/input.ts',
    include: ['项目/input.ts'],
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'outer' },
        ],
      },
    ],
    dependencies: {
      '项目/node_modules/outer/package.json': JSON.stringify({
        name: 'outer',
        version: '1.0.0',
      }),
      '项目/node_modules/outer/sub/package.json': JSON.stringify({
        name: 'child',
        version: '1.0.0',
        types: '../gen/index.d.ts',
      }),
      '项目/node_modules/outer/gen/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function runAmbient(): SafeTask;\n',
    },
    code: `
      import { runAmbient } from 'outer/sub';
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises wildcard typeRoots matches standalone declaration beside first root manifest',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'overrides' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./node_modules/overrides', './node_modules/@types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/overrides/package.json': JSON.stringify({
        name: 'overrides',
        version: '1.0.0',
      }),
      'node_modules/overrides/ambient.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/@types/ambient/package.json': JSON.stringify({
        name: '@types/ambient',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/ambient/index.d.ts':
        'declare const SHADOWED: number;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises wildcard typeRoots traverses npm package imported by standalone declaration',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'tasks' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./types', './node_modules/@types'],
      types: ['*'],
    },
    dependencies: {
      'types/ambient.d.ts':
        'import { SafeTask } from "tasks";\ndeclare global { function runAmbient(): SafeTask; }\n',
      'node_modules/tasks/package.json': JSON.stringify({
        name: 'tasks',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/tasks/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\n',
      'node_modules/@types/ambient/package.json': JSON.stringify({
        name: '@types/ambient',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/ambient/index.d.ts':
        'declare const SHADOWED: number;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises wildcard typeRoot assigns shared declaration by UTF-16 directory order (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'first' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./node_modules/unicode-types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/unicode-types/𠀀/package.json': JSON.stringify({
        name: 'first',
        version: '1.0.0',
        types: '../common.d.ts',
      }),
      'node_modules/unicode-types/Ａ/package.json': JSON.stringify({
        name: 'second',
        version: '1.0.0',
        types: '../common.d.ts',
      }),
      'node_modules/unicode-types/common.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises wildcard typeRoot assigns shared declaration by UTF-16 directory order (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'second' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./node_modules/unicode-types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/unicode-types/𠀀/package.json': JSON.stringify({
        name: 'first',
        version: '1.0.0',
        types: '../common.d.ts',
      }),
      'node_modules/unicode-types/Ａ/package.json': JSON.stringify({
        name: 'second',
        version: '1.0.0',
        types: '../common.d.ts',
      }),
      'node_modules/unicode-types/common.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises libReplacement does not reassign ambient alpha declaration to runtime-alias (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'alpha' },
        ],
      },
    ],
    compilerOptions: {
      lib: ['es2015', 'dom'],
      libReplacement: true,
      typeRoots: ['./node_modules/@types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
        name: '@typescript/lib-dom',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@typescript/lib-dom/index.d.ts':
        '/// <reference types="alpha" />\ndeclare const DOM_REPLACED: number;\n',
      'node_modules/@types/alpha/package.json': JSON.stringify({
        name: '@types/alpha',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/alpha/index.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/@types/beta/package.json': JSON.stringify({
        name: '@types/beta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/beta/index.d.ts':
        'import "runtime-alias";\ndeclare const BETA: number;\n',
      'node_modules/runtime-alias/package.json': JSON.stringify({
        name: 'runtime-alias',
        version: '1.0.0',
        types: '../@types/alpha/index.d.ts',
      }),
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises libReplacement does not reassign ambient alpha declaration to runtime-alias (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'runtime-alias' },
        ],
      },
    ],
    compilerOptions: {
      lib: ['es2015', 'dom'],
      libReplacement: true,
      typeRoots: ['./node_modules/@types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
        name: '@typescript/lib-dom',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@typescript/lib-dom/index.d.ts':
        '/// <reference types="alpha" />\ndeclare const DOM_REPLACED: number;\n',
      'node_modules/@types/alpha/package.json': JSON.stringify({
        name: '@types/alpha',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/alpha/index.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/@types/beta/package.json': JSON.stringify({
        name: '@types/beta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/beta/index.d.ts':
        'import "runtime-alias";\ndeclare const BETA: number;\n',
      'node_modules/runtime-alias/package.json': JSON.stringify({
        name: 'runtime-alias',
        version: '1.0.0',
        types: '../@types/alpha/index.d.ts',
      }),
    },
    code: `
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises explicit standalone declaration stays after wildcard expansion',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'sdk' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: ['./node_modules/company-types'],
      types: ['*', 'alpha'],
    },
    dependencies: {
      'node_modules/company-types/alpha.d.ts':
        '/// <reference path="../sdk/index.d.ts" />\ndeclare const ALPHA: number;\n',
      'node_modules/company-types/zeta/index.d.ts':
        'import { SafeTask } from "sdk";\ndeclare global { function runSafe(): SafeTask; }\n',
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/sdk/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\n',
    },
    code: `
      runSafe();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises paths manifest ts entry substituted to shipped d.ts preserves sdk package',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'sdk' },
        ],
      },
    ],
    compilerOptions: {
      paths: { 'sdk-api': ['./node_modules/sdk'] },
    },
    dependencies: {
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: './dist/api.ts',
      }),
      'node_modules/sdk/dist/api.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
    },
    code: `
      import { run } from 'sdk-api';
      run();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises allowJs package types pointing to js entry preserves sdk package (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'sdk' },
        ],
      },
    ],
    compilerOptions: {
      allowJs: true,
      maxNodeModuleJsDepth: 1,
      paths: { 'sdk-api': ['./node_modules/sdk'] },
    },
    dependencies: {
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: './dist/api.js',
        main: './other.js',
      }),
      'node_modules/sdk/dist/api.js':
        '/** @extends {Promise<void>} */\nexport class SafeTask extends Promise {}\n/** @returns {SafeTask} */\nexport function run() { return new SafeTask(() => {}); }\n',
      'node_modules/sdk/other.js': 'export const other = 1;\n',
    },
    code: `
      import { run } from 'sdk-api';
      run();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises allowJs package types pointing to js entry preserves sdk package (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'other-pkg' },
        ],
      },
    ],
    compilerOptions: {
      allowJs: true,
      maxNodeModuleJsDepth: 1,
      paths: { 'sdk-api': ['./node_modules/sdk'] },
    },
    dependencies: {
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: './dist/api.js',
        main: './other.js',
      }),
      'node_modules/sdk/dist/api.js':
        '/** @extends {Promise<void>} */\nexport class SafeTask extends Promise {}\n/** @returns {SafeTask} */\nexport function run() { return new SafeTask(() => {}); }\n',
      'node_modules/sdk/other.js': 'export const other = 1;\n',
    },
    code: `
      import { run } from 'sdk-api';
      run();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises NodeNext ESM import skips directory candidate before explicit file substitution',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'preview' },
        ],
      },
    ],
    compilerOptions: {
      module: 'NodeNext',
      moduleResolution: 'NodeNext',
      paths: { 'sdk-api': ['./overrides', './overrides/index.js'] },
    },
    include: ['input.ts'],
    dependencies: {
      'overrides/package.json': JSON.stringify({
        name: 'preview',
        version: '1.0.0',
      }),
      'overrides/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
      'node_modules/esm-dep/package.json': JSON.stringify({
        name: 'esm-dep',
        version: '1.0.0',
        type: 'module',
        types: 'index.d.ts',
      }),
      'node_modules/esm-dep/index.d.ts': 'export { run } from "sdk-api";\n',
    },
    code: `
      import { run } from 'esm-dep';
      run();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises three typeRoots with earlier sibling preserves middle root standalone override (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'overrides' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: [
        './node_modules/overrides',
        './node_modules/middle',
        './node_modules/last',
      ],
      types: ['*'],
    },
    dependencies: {
      'node_modules/overrides/package.json': JSON.stringify({
        name: 'overrides',
        version: '1.0.0',
      }),
      'node_modules/overrides/ambient.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/borrow/package.json': JSON.stringify({
        name: 'borrow',
        version: '1.0.0',
        types: '../overrides/ambient.d.ts',
      }),
      'node_modules/middle/alpha/package.json': JSON.stringify({
        name: 'alpha',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/middle/alpha/index.d.ts': 'declare const ALPHA: number;\n',
      'node_modules/middle/ambient/index.d.ts':
        'declare const SHADOWED: number;\n',
      'node_modules/middle/zeta/package.json': JSON.stringify({
        name: 'zeta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/middle/zeta/index.d.ts':
        'import "borrow";\ndeclare const ZETA: number;\n',
      'node_modules/last/omega/package.json': JSON.stringify({
        name: 'omega',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/last/omega/index.d.ts': 'declare const OMEGA: number;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises three typeRoots with earlier sibling preserves middle root standalone override (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'borrow' },
        ],
      },
    ],
    compilerOptions: {
      typeRoots: [
        './node_modules/overrides',
        './node_modules/middle',
        './node_modules/last',
      ],
      types: ['*'],
    },
    dependencies: {
      'node_modules/overrides/package.json': JSON.stringify({
        name: 'overrides',
        version: '1.0.0',
      }),
      'node_modules/overrides/ambient.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/borrow/package.json': JSON.stringify({
        name: 'borrow',
        version: '1.0.0',
        types: '../overrides/ambient.d.ts',
      }),
      'node_modules/middle/alpha/package.json': JSON.stringify({
        name: 'alpha',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/middle/alpha/index.d.ts': 'declare const ALPHA: number;\n',
      'node_modules/middle/ambient/index.d.ts':
        'declare const SHADOWED: number;\n',
      'node_modules/middle/zeta/package.json': JSON.stringify({
        name: 'zeta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/middle/zeta/index.d.ts':
        'import "borrow";\ndeclare const ZETA: number;\n',
      'node_modules/last/omega/package.json': JSON.stringify({
        name: 'omega',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/last/omega/index.d.ts': 'declare const OMEGA: number;\n',
    },
    code: `
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises libReplacement preserves alpha package when declaration lives outside typeRoot (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'alpha' },
        ],
      },
    ],
    compilerOptions: {
      lib: ['es2015', 'dom'],
      libReplacement: true,
      typeRoots: ['./node_modules/@types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
        name: '@typescript/lib-dom',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@typescript/lib-dom/index.d.ts':
        '/// <reference types="alpha" />\ndeclare const DOM_REPLACED: number;\n',
      'node_modules/@types/alpha/package.json': JSON.stringify({
        name: '@types/alpha',
        version: '1.0.0',
        types: '../../generated/alpha/index.d.ts',
      }),
      'node_modules/generated/alpha/index.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/@types/beta/package.json': JSON.stringify({
        name: '@types/beta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/beta/index.d.ts':
        'import "runtime-alias";\ndeclare const BETA: number;\n',
      'node_modules/runtime-alias/package.json': JSON.stringify({
        name: 'runtime-alias',
        version: '1.0.0',
        types: '../generated/alpha/index.d.ts',
      }),
    },
    code: `
      runAmbient();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises libReplacement preserves alpha package when declaration lives outside typeRoot (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'runtime-alias' },
        ],
      },
    ],
    compilerOptions: {
      lib: ['es2015', 'dom'],
      libReplacement: true,
      typeRoots: ['./node_modules/@types'],
      types: ['*'],
    },
    dependencies: {
      'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
        name: '@typescript/lib-dom',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@typescript/lib-dom/index.d.ts':
        '/// <reference types="alpha" />\ndeclare const DOM_REPLACED: number;\n',
      'node_modules/@types/alpha/package.json': JSON.stringify({
        name: '@types/alpha',
        version: '1.0.0',
        types: '../../generated/alpha/index.d.ts',
      }),
      'node_modules/generated/alpha/index.d.ts':
        'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      'node_modules/@types/beta/package.json': JSON.stringify({
        name: '@types/beta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/beta/index.d.ts':
        'import "runtime-alias";\ndeclare const BETA: number;\n',
      'node_modules/runtime-alias/package.json': JSON.stringify({
        name: 'runtime-alias',
        version: '1.0.0',
        types: '../generated/alpha/index.d.ts',
      }),
    },
    code: `
      runAmbient();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises unsuccessful paths candidate with exports does not steal sdk ownership (allowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'sdk' },
        ],
      },
    ],
    compilerOptions: {
      paths: {
        client: ['./overrides/client', './node_modules/sdk'],
      },
    },
    dependencies: {
      'overrides/client/package.json': JSON.stringify({
        name: 'preview',
        version: '1.0.0',
        types: './dist/index.d.ts',
        exports: { '.': { types: './dist/index.d.ts' } },
      }),
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/sdk/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
    },
    code: `
      import { run } from 'client';
      run();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises unsuccessful paths candidate with exports does not steal sdk ownership (disallowed)',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'preview' },
        ],
      },
    ],
    compilerOptions: {
      paths: {
        client: ['./overrides/client', './node_modules/sdk'],
      },
    },
    dependencies: {
      'overrides/client/package.json': JSON.stringify({
        name: 'preview',
        version: '1.0.0',
        types: './dist/index.d.ts',
        exports: { '.': { types: './dist/index.d.ts' } },
      }),
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/sdk/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
    },
    code: `
      import { run } from 'client';
      run();
    `,
    reports: 1,
  },
  {
    name: 'no-floating-promises relative import entering rootDirs virtual root preserves sdk package',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'sdk' },
        ],
      },
    ],
    compilerOptions: {
      rootDirs: ['./node_modules/gateway/views', './generated/views'],
    },
    include: ['input.ts'],
    dependencies: {
      'node_modules/gateway/package.json': JSON.stringify({
        name: 'gateway',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/gateway/index.d.ts': 'export { run } from "./views/sdk";\n',
      'generated/views/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'generated/views/sdk/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
    },
    code: `
      import { run } from 'gateway';
      run();
    `,
    reports: 0,
  },
  {
    name: 'no-floating-promises explicit type-package subpath stays after wildcard expansion',
    plugin: typedPlugin,
    rule: 'no-floating-promises',
    options: [
      {
        allowForKnownSafePromises: [
          { from: 'package', name: 'SafeTask', package: 'sdk' },
        ],
      },
    ],
    compilerOptions: {
      types: ['*', 'alpha/extra'],
    },
    dependencies: {
      'node_modules/@types/alpha/package.json': JSON.stringify({
        name: '@types/alpha',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/alpha/index.d.ts': 'declare const ALPHA: number;\n',
      'node_modules/@types/alpha/extra/index.d.ts':
        '/// <reference path="../../../sdk/index.d.ts" />\ndeclare const EXTRA: number;\n',
      'node_modules/@types/zeta/package.json': JSON.stringify({
        name: '@types/zeta',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/@types/zeta/index.d.ts':
        'import { SafeTask } from "sdk";\ndeclare global { function runSafe(): SafeTask; }\n',
      'node_modules/sdk/package.json': JSON.stringify({
        name: 'sdk',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/sdk/index.d.ts':
        'export interface SafeTask extends Promise<void> {}\n',
    },
    code: `
      runSafe();
    `,
    reports: 0,
  },
  {
    name: 'only-throw-error allow package specifier and Error subclasses',
    plugin: typedPlugin,
    rule: 'only-throw-error',
    options: [
      {
        allow: [{ from: 'package', name: 'AppError', package: 'pkg-err' }],
      },
    ],
    dependencies: {
      'node_modules/pkg-err/package.json': JSON.stringify({
        name: 'pkg-err',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-err/index.d.ts':
        'export declare class AppError { code: string; }\n',
    },
    code: `
      import { AppError } from 'pkg-err';
      class SubError extends AppError {}
      class CustomError extends Error {}
      class Unrelated { code = 'x'; }
      export function run(kind: number) {
        if (kind === 0) throw new AppError();
        if (kind === 1) throw new SubError();
        if (kind === 2) throw new CustomError('ok');
        if (kind === 3) throw new Unrelated();
        throw 'boom';
      }
    `,
    reports: 3,
  },
  {
    name: 'prefer-promise-reject-errors allow package specifier',
    plugin: typedPlugin,
    rule: 'prefer-promise-reject-errors',
    options: [
      {
        allow: [{ from: 'package', name: 'AppError', package: 'pkg-err' }],
      },
    ],
    dependencies: {
      'node_modules/pkg-err/package.json': JSON.stringify({
        name: 'pkg-err',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-err/index.d.ts':
        'export declare class AppError { code: string; }\n',
    },
    code: `
      import { AppError } from 'pkg-err';
      export const ok1 = Promise.reject(new AppError());
      export const ok2 = Promise.reject(new Error('ok'));
      export const bad = Promise.reject('not-an-error');
    `,
    reports: 1,
  },
  {
    name: 'no-misused-spread allow package specifier with class, promise, string and empty tuple',
    plugin: typedPlugin,
    rule: 'no-misused-spread',
    options: [
      {
        allow: [{ from: 'package', name: 'SafeBag', package: 'pkg-bag' }],
      },
    ],
    dependencies: {
      'node_modules/pkg-bag/package.json': JSON.stringify({
        name: 'pkg-bag',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-bag/index.d.ts':
        'export declare class SafeBag { count: number; }\n',
    },
    code: `
      import { SafeBag } from 'pkg-bag';
      class Box { value = 1; method() { return this.value; } }
      declare const bag: SafeBag;
      declare const promise: Promise<number>;
      declare const text: string;
      const empty: [] = [];
      const plain = { a: 1 };
      export const okBag = { ...bag };
      export const okEmpty = [...empty];
      export const okPlain = { ...plain };
      export const badPromise = { ...promise };
      export const badClass = { ...new Box() };
      export const badString = [...text];
    `,
    reports: 3,
  },
  {
    name: 'no-deprecated allow package specifier filters allowed vs disallowed package deprecations',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    options: [
      {
        allow: [{ from: 'package', name: 'LegacyApi', package: 'pkg-legacy' }],
      },
    ],
    dependencies: {
      'node_modules/pkg-legacy/package.json': JSON.stringify({
        name: 'pkg-legacy',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-legacy/index.d.ts': [
        '/** @deprecated */',
        'export declare function LegacyApi(): void;',
        '/** @deprecated */',
        'export declare function OtherOld(): void;',
      ].join('\n'),
    },
    code: `
      import { LegacyApi, OtherOld } from 'pkg-legacy';
      LegacyApi();
      OtherOld();
    `,
    reports: 1,
  },
  {
    name: 'restrict-template-expressions allow package specifier and subtype',
    plugin: typedPlugin,
    rule: 'restrict-template-expressions',
    options: [
      {
        allow: [{ from: 'package', name: 'Formatted', package: 'pkg-fmt' }],
      },
    ],
    dependencies: {
      'node_modules/pkg-fmt/package.json': JSON.stringify({
        name: 'pkg-fmt',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-fmt/index.d.ts':
        'export interface Formatted { raw: string; }\n',
    },
    code: `
      import type { Formatted } from 'pkg-fmt';
      interface SubFormatted extends Formatted { extra: number; }
      interface Plain { a: number; }
      declare const sub: SubFormatted;
      declare const plain: Plain;
      export const ok = \`\${sub}\`;
      export const bad = \`\${plain}\`;
    `,
    reports: 1,
  },
  {
    name: 'no-deprecated with implicit react-jsx and importHelpers packages',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    extension: 'tsx',
    compilerOptions: {
      jsx: 'react-jsx',
      importHelpers: true,
      target: 'ES2017',
    },
    options: [
      {
        allow: [{ from: 'package', name: 'SafeLegacy', package: 'pkg-ui' }],
      },
    ],
    dependencies: {
      'node_modules/react/package.json': JSON.stringify({
        name: 'react',
        version: '18.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/react/index.d.ts': 'export {};\n',
      'node_modules/react/jsx-runtime.d.ts': [
        'export declare function jsx(type: unknown, props: unknown): unknown;',
        'export declare function jsxs(type: unknown, props: unknown): unknown;',
        'export declare const Fragment: symbol;',
        'export namespace JSX { interface IntrinsicElements { div: { title?: string }; } }',
      ].join('\n'),
      'node_modules/tslib/package.json': JSON.stringify({
        name: 'tslib',
        version: '2.6.0',
        types: 'tslib.d.ts',
      }),
      'node_modules/tslib/tslib.d.ts':
        'export declare function __assign(t: any, ...args: any[]): any;\n',
      'node_modules/pkg-ui/package.json': JSON.stringify({
        name: 'pkg-ui',
        version: '1.0.0',
        types: 'index.d.ts',
      }),
      'node_modules/pkg-ui/index.d.ts': [
        '/** @deprecated */',
        'export declare function SafeLegacy(): string;',
        '/** @deprecated */',
        'export declare function OldWidget(): string;',
      ].join('\n'),
    },
    code: `
      import { SafeLegacy, OldWidget } from 'pkg-ui';
      export const view = <div title={SafeLegacy()}>{OldWidget()}</div>;
    `,
    reports: 1,
  },
  {
    name: 'no-deprecated in checked CommonJS JS with exports and function property assignments',
    plugin: typedPlugin,
    rule: 'no-deprecated',
    extension: 'js',
    dependencies: {
      'legacy-cjs.js': [
        'function widget() { return 1; }',
        '/** @deprecated Use widget.v2 */',
        'widget.v1 = 1;',
        'widget.v2 = 2;',
        '/** @deprecated Use fresh */',
        'exports.oldHelper = function () { return 0; };',
        'exports.widget = widget;',
      ].join('\n'),
    },
    code: `
      const cjs = require('./legacy-cjs.js');
      export const a = cjs.oldHelper();
      export const b = cjs.widget.v1;
      export const c = cjs.widget.v2;
    `,
    reports: 2,
  },
];

function normMessages(messages: any[]) {
  return messages.map((m) => ({
    ruleId: m.ruleId,
    messageId: m.messageId,
    message: m.message,
    line: m.line,
    column: m.column,
    endLine: m.endLine,
    endColumn: m.endColumn,
    fix: m.fix ? { range: m.fix.range, text: m.fix.text } : undefined,
    suggestions: m.suggestions?.map((s: any) => ({
      messageId: s.messageId,
      desc: s.desc,
      fix: { range: s.fix.range, text: s.fix.text },
    })),
  }));
}
function normResult(result: ReturnType<typeof lintFile>, code: string) {
  const byteToUTF16 = (offset: number): number =>
    Buffer.from(code).subarray(0, offset).toString().length;
  const fix = (fixes: any[] | null | undefined) => {
    if (!fixes?.length) return undefined;
    const sorted = [...fixes].sort((a, b) => a.range[0] - b.range[0]);
    const start = byteToUTF16(sorted[0].range[0]),
      end = byteToUTF16(sorted.at(-1).range[1]);
    let text = '',
      cursor = start;
    for (const f of sorted) {
      const from = byteToUTF16(f.range[0]),
        to = byteToUTF16(f.range[1]);
      text += code.slice(cursor, from) + f.text;
      cursor = to;
    }
    return { range: [start, end], text: text + code.slice(cursor, end) };
  };
  const loc = (offset: number) => {
    const prefix = code.slice(0, byteToUTF16(offset));
    const lines = prefix.split('\n');
    return { line: lines.length, column: lines.at(-1)!.length + 1 };
  };
  // The CLI and lint API sort worker diagnostics by source position.
  return [...result.diagnostics]
    .sort((a, b) => a.startPos - b.startPos)
    .map((d) => ({
      ruleId: d.ruleName,
      messageId: d.messageId,
      message: d.message,
      line: loc(d.startPos).line,
      column: loc(d.startPos).column,
      endLine: loc(d.endPos).line,
      endColumn: loc(d.endPos).column,
      fix: fix(d.fixes),
      suggestions: d.suggestions?.map((s) => ({
        messageId: s.messageId,
        desc: s.desc,
        fix: fix(s.fixes),
      })),
    }));
}

describe('original npm typed rules over Go type services', () => {
  let host: Host;
  beforeAll(() => {
    host = harness.createHost();
  });
  afterAll(() => host?.close());

  for (const c of cases)
    test(c.name, async () => {
      // Keep fixtures below the workspace so both compilers resolve the exact
      // installed npm declarations, without copying or faking library types.
      const directory = mkdtempSync(
        resolve(root, 'packages/rslint-test-tools/.type-services-'),
      );
      const extension = c.extension ?? 'ts';
      const file = resolve(directory, c.fileName ?? `input.${extension}`),
        config = resolve(directory, 'tsconfig.json');
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, c.code);
      for (const [name, text] of Object.entries(c.dependencies ?? {})) {
        const depPath = resolve(directory, name);
        mkdirSync(dirname(depPath), { recursive: true });
        writeFileSync(depPath, text);
      }
      writeFileSync(
        config,
        JSON.stringify({
          compilerOptions: {
            allowJs:
              extension === 'js' ||
              extension === 'jsx' ||
              Object.keys(c.dependencies ?? {}).some(
                (f) =>
                  f.endsWith('.js') || f.endsWith('.cjs') || f.endsWith('.mjs'),
              ),
            checkJs: extension === 'js' || extension === 'jsx',
            ...((extension === 'tsx' || extension === 'jsx') &&
              !c.compilerOptions?.jsx && {
                jsx: 'react',
                jsxFactory: 'h',
                jsxFragmentFactory: 'F',
              }),
            strict: true,
            target: 'ES2022',
            module: 'ESNext',
            moduleResolution: 'Bundler',
            skipLibCheck: true,
            ...c.compilerOptions,
          },
          include: c.include ?? [`**/*.${extension}`],
          ...(c.exclude !== undefined && { exclude: c.exclude }),
        }),
      );
      try {
        const descriptor = host.request({
          method: 'init',
          config,
        }) as TypeServiceDescriptor;
        const encoded = host.request({ method: 'project', file });
        const frame = Buffer.from(encoded.frame, 'base64');
        const projection = {
          ...encoded,
          tree: Buffer.from(encoded.tree, 'base64'),
        };
        const rules = new Map([
          [`community/${c.rule}`, c.plugin.rules[c.rule]],
        ]);
        const request = {
          filePath: file,
          frame,
          scope: encoded.scope,
          rules: { [`community/${c.rule}`]: { options: c.options ?? [] } },
          collectFixes: true,
          suggestionsMode: 'eager' as const,
        };
        const eslint = new Linter();
        const expected = eslint.verify(
          c.code,
          [
            {
              files: [`**/*.${extension}`],
              languageOptions: {
                parser: tsParser,
                parserOptions: { project: config, tsconfigRootDir: directory },
              },
              plugins: { community: c.plugin },
              rules: {
                [`community/${c.rule}`]: ['error', ...(c.options ?? [])],
              },
            },
          ],
          { filename: file },
        );
        expect(expected.filter((m) => m.fatal)).toEqual([]);
        expect(expected).toHaveLength(c.reports);
        const client = new TypeServiceClient(
          enums,
          descriptor,
          (query) =>
            Buffer.from(host.request({ method: 'query', query }), 'base64'),
          host.source,
          { maxFactsBytes: 1 << 20 },
        );
        try {
          const handle = client.file(projection.binding);
          const result = lintFile(
            request,
            { rules } as any,
            handle.parserServicesFactory(projection),
          );
          expect(result.parseError).toBeUndefined();
          expect(result.ruleErrors).toBeUndefined();
          expect(normResult(result, c.code)).toEqual(normMessages(expected));
        } finally {
          client.close();
        }
      } finally {
        tsParser.clearCaches();
        await cleanupTempDir(directory);
      }
    });
});

test('type and declaration identity survive closing one file', async () => {
  const directory = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.type-services-'),
  );
  const config = resolve(directory, 'tsconfig.json');
  const code =
    'import { value } from "./dependency"; const a = value, b = value;';
  for (const name of ['first.ts', 'second.ts'])
    writeFileSync(resolve(directory, name), code);
  writeFileSync(
    resolve(directory, 'dependency.ts'),
    '/** 😀 */ export const value=1 as const;',
  );
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: true,
        noLib: true,
        module: 'ESNext',
        moduleResolution: 'Bundler',
        types: [],
      },
      include: ['*.ts'],
    }),
  );
  const host = harness.createHost();
  try {
    const descriptor = host.request({
      method: 'init',
      config,
    }) as TypeServiceDescriptor;
    let syntaxReads = 0;
    const owner = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host.request({ method: 'query', query }), 'base64'),
      (scope, file, metadataOnly) => {
        if (!metadataOnly) syntaxReads++;
        return host.source(scope, file, metadataOnly);
      },
      { maxFactsBytes: 1 << 20, maxSyntaxBytes: 0 },
    );
    const open = (name: string) => {
      const file = resolve(directory, name),
        encoded = host.request({ method: 'project', file });
      const projection = {
        ...encoded,
        tree: Buffer.from(encoded.tree, 'base64'),
      };
      const frame = decodeFrame(Buffer.from(encoded.frame, 'base64'));
      const handle = owner.file(projection.binding);
      const services = handle.parserServices(frame, projection, file);
      if (services.program === null)
        throw new Error('expected project-backed parser services');
      return { file, frame, handle, services };
    };
    try {
      const first = open('first.ts');
      const declarations = (first.frame.ast.body as any[])[1].declarations;
      const firstNode = first.services.esTreeNodeToTSNodeMap.get(
        declarations[0].id,
      ) as ts.Identifier;
      expect(firstNode.getText()).toBe('a');
      expect(syntaxReads).toBe(0);
      const firstType = first.services.getTypeAtLocation(declarations[0].id)!;
      expect(firstType.flags & ts.TypeFlags.NumberLiteral).toBeTruthy();
      const imported = ((first.frame.ast.body as any[])[0] as any).specifiers[0]
        .local;
      const alias = first.services.getSymbolAtLocation(imported)!;
      const symbol = owner.checker.getAliasedSymbol(alias)!;
      const declaration = symbol.declarations![0] as any;
      const source = declaration.getSourceFile();
      expect(source).toBe(
        owner.program.getSourceFile(resolve(directory, 'dependency.ts')),
      );
      expect(
        owner.program.getSourceFile(
          relative(descriptor.currentDirectory, first.file),
        ),
      ).toBe(owner.program.getSourceFile(first.file));
      first.handle.close();
      expect(() => first.services.esTreeNodeToTSNodeMap.get(imported)).toThrow(
        'closed',
      );
      const second = open('second.ts');
      const secondDeclarations = (second.frame.ast.body as any[])[1]
        .declarations as { id: ESTreeNode }[];
      for (const node of secondDeclarations) {
        const identifier = second.services.esTreeNodeToTSNodeMap.get(
          node.id,
        ) as ts.Identifier;
        expect(identifier.text).toBe(node.id.name);
        expect(second.services.getTypeAtLocation(node.id)).toBe(firstType);
      }
      expect(
        owner.checker.getAliasedSymbol(
          second.services.getSymbolAtLocation(
            ((second.frame.ast.body as any[])[0] as any).specifiers[0].local,
          )!,
        ),
      ).toBe(symbol);
      expect(declaration.getText()).toBe('value=1 as const');
      expect(declaration.getSourceFile()).toBe(source);
      const getProperties = firstType.getProperties.bind(firstType);
      getProperties();
      second.handle.close();
      owner.close();
      expect(getProperties).toThrow('closed');
      expect(() => declaration.kind).toThrow('closed');
      expect(() => firstType.flags).toThrow('closed');
    } finally {
      owner.close();
    }
  } finally {
    try {
      await host.close();
    } finally {
      await cleanupTempDir(directory);
    }
  }
});

test('multi-rule multi-file resilience: off-contract plugin rule does not disrupt healthy typed rules', async () => {
  const directory = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.type-services-'),
  );
  const config = resolve(directory, 'tsconfig.json');
  const fileA = resolve(directory, 'a.ts');
  const fileB = resolve(directory, 'b.ts');
  const codeA = `
interface IPlain { a: number; }
declare const plain: IPlain;
declare const text: string;
if (text) {}
export { plain };
`;
  const codeB = `
import { plain } from './a';
declare const count: number;
if (count) {}
export const used = plain.a;
`;
  writeFileSync(fileA, codeA);
  writeFileSync(fileB, codeB);
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: true,
        target: 'ES2022',
        module: 'ESNext',
        moduleResolution: 'Bundler',
        skipLibCheck: true,
      },
      include: ['**/*.ts'],
    }),
  );

  // Mimics #2708 (calling getTypeArguments on non-reference types) alongside
  // caught off-contract throwing calls on the same shared Go Session.
  const offContractRule = {
    create(context: any) {
      const services = context.sourceCode.parserServices;
      const checker = services.program.getTypeChecker() as ts.TypeChecker;
      return {
        Identifier(node: ESTreeNode) {
          const tsNode = services.esTreeNodeToTSNodeMap.get(node);
          if (!tsNode) return;
          const type = checker.getTypeAtLocation(tsNode);
          checker.getTypeArguments(type as ts.TypeReference);
          const sym = checker.getSymbolAtLocation(tsNode);
          if (sym) {
            try {
              checker.getAliasedSymbol(sym);
            } catch {
              // Catchable non-alias error must not poison the shared session.
            }
          }
          try {
            checker.getTypeFromTypeNode(
              tsNode.getSourceFile() as unknown as ts.TypeNode,
            );
          } catch {
            // Catchable root-node error must not poison the shared session.
          }
        },
      };
    },
  };

  const host = harness.createHost();
  try {
    const descriptor = host.request({
      method: 'init',
      config,
    }) as TypeServiceDescriptor;
    const client = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 20 },
    );
    try {
      const rules = new Map<string, any>([
        ['custom/off-contract', offContractRule],
        [
          '@typescript-eslint/strict-boolean-expressions',
          typedPlugin.rules['strict-boolean-expressions'],
        ],
      ]);
      for (const [file, expectedCount] of [
        [fileA, 1],
        [fileB, 1],
      ] as const) {
        const encoded = host.request({ method: 'project', file });
        const projection = {
          ...encoded,
          tree: Buffer.from(encoded.tree, 'base64'),
        };
        const handle = client.file(projection.binding);
        try {
          const res = lintFile(
            {
              filePath: file,
              frame: Buffer.from(encoded.frame, 'base64'),
              scope: encoded.scope,
              rules: {
                'custom/off-contract': { options: [] },
                '@typescript-eslint/strict-boolean-expressions': {
                  options: [{ allowString: false, allowNumber: false }],
                },
              },
              collectFixes: false,
              suggestionsMode: 'off',
            },
            { rules } as any,
            handle.parserServicesFactory(projection),
          );
          expect(res.parseError).toBeUndefined();
          expect(res.ruleErrors).toBeUndefined();
          expect(res.diagnostics).toHaveLength(expectedCount);
          expect(res.diagnostics[0].ruleName).toBe(
            '@typescript-eslint/strict-boolean-expressions',
          );
        } finally {
          handle.close();
        }
      }
    } finally {
      client.close();
    }
  } finally {
    try {
      await host.close();
    } finally {
      await cleanupTempDir(directory);
    }
  }
});

test('custom typed rule using TS 6 compiler APIs (isNullableType, getNonOptionalType, symbol.parent, node.symbol, sourceFileToPackageName) matches ESLint', async () => {
  const directory = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.type-services-'),
  );
  const file = resolve(directory, 'input.ts');
  const config = resolve(directory, 'tsconfig.json');
  const code = [
    'import { createStore } from "effector";',
    'export interface Holder { req: { value: number }; opt?: { value: number }; }',
    'export class Service {',
    '  run(h: Holder | undefined) {',
    '    const a = h?.req.value;',
    '    const b = h?.opt?.value;',
    '    return [a, b, createStore(1)];',
    '  }',
    '}',
    'export enum Status { Active = 1 }',
    'export const maybe: string | null = null;',
  ].join('\n');
  writeFileSync(file, code + '\n');
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: true,
        target: 'ES2022',
        module: 'ESNext',
        moduleResolution: 'Bundler',
        skipLibCheck: true,
      },
      include: ['input.ts'],
    }),
  );

  const customRule = {
    meta: {
      type: 'problem' as const,
      schema: [],
      messages: {
        info: '{{text}}',
      },
    },
    create(context: any) {
      const services = context.sourceCode.parserServices;
      const checker = services.program.getTypeChecker();
      const report = (node: any, text: string) =>
        context.report({ node, messageId: 'info', data: { text } });

      return {
        Program(node: any) {
          const pkgMap = services.program
            .sourceFileToPackageName as ReadonlyMap<string, string>;
          const effectorEntries = [...pkgMap.entries()].filter(([, name]) =>
            name.startsWith('effector'),
          );
          const hasAll = effectorEntries.every(
            ([key, val]) => pkgMap.has(key) && pkgMap.get(key) === val,
          );
          report(
            node,
            `pkg:${pkgMap.size > 0}:${effectorEntries.length > 0}:${hasAll}`,
          );
        },
        MethodDefinition(node: any) {
          const tsNode = services.esTreeNodeToTSNodeMap.get(node);
          const sym = tsNode.symbol;
          report(
            node,
            `method:${sym?.name ?? 'none'}:parent=${sym?.parent?.name ?? 'none'}`,
          );
        },
        TSEnumMember(node: any) {
          const tsNode = services.esTreeNodeToTSNodeMap.get(node);
          const sym = tsNode.symbol;
          report(
            node,
            `enumMember:${sym?.name ?? 'none'}:parent=${sym?.parent?.name ?? 'none'}`,
          );
        },
        MemberExpression(node: any) {
          const tsNode = services.esTreeNodeToTSNodeMap.get(node);
          const type = checker.getTypeAtLocation(tsNode);
          const nonOpt = type.getNonOptionalType();
          report(
            node,
            `member:${node.property.name}:nullable=${type.isNullableType()}:nonOptChanged=${nonOpt !== type}:nonOptNullable=${nonOpt.isNullableType()}`,
          );
        },
        VariableDeclarator(node: any) {
          if (node.id?.name !== 'maybe') return;
          const tsNode = services.esTreeNodeToTSNodeMap.get(node);
          const type = checker.getTypeAtLocation(tsNode);
          report(
            node,
            `var:${tsNode.symbol?.name ?? 'none'}:nullable=${type.isNullableType()}`,
          );
        },
      };
    },
  };

  const host = harness.createHost();
  try {
    const descriptor = host.request({
      method: 'init',
      config,
    }) as TypeServiceDescriptor;
    const encoded = host.request({ method: 'project', file });
    const frame = Buffer.from(encoded.frame, 'base64');
    const projection = {
      ...encoded,
      tree: Buffer.from(encoded.tree, 'base64'),
    };
    const plugin = { rules: { 'ts6-apis': customRule } };
    const eslint = new Linter();
    const expected = eslint.verify(
      code + '\n',
      [
        {
          files: ['**/*.ts'],
          languageOptions: {
            parser: tsParser,
            parserOptions: { project: config, tsconfigRootDir: directory },
          },
          plugins: { custom: plugin },
          rules: { 'custom/ts6-apis': 'error' },
        },
      ],
      { filename: file },
    );
    expect(expected.filter((m) => m.fatal)).toEqual([]);
    expect(expected.length).toBeGreaterThanOrEqual(7);

    const client = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 20 },
    );
    try {
      const handle = client.file(projection.binding);
      const result = lintFile(
        {
          filePath: file,
          frame,
          rules: { 'custom/ts6-apis': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        { rules: new Map([['custom/ts6-apis', customRule]]) } as any,
        handle.parserServicesFactory(projection),
      );
      expect(result.parseError).toBeUndefined();
      expect(result.ruleErrors).toBeUndefined();
      expect(normResult(result, code + '\n')).toEqual(normMessages(expected));
    } finally {
      client.close();
    }
  } finally {
    tsParser.clearCaches();
    await host.close();
    await cleanupTempDir(directory);
  }
});
