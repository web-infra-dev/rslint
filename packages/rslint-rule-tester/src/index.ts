import assert from 'node:assert/strict';
import { afterAll, beforeAll, describe, test } from 'rstack/test';
import {
  NodeRslintService,
  type LintOptions,
  type LintResponse,
} from '@rslint/core/internal';
import { RSLintService } from '@rslint/core/service';
import {
  checkExpectedError,
  checkInvalidCase,
  checkSkip,
  checkValidCase,
} from './cases.ts';
import { checkOutput, checkResult } from './diagnostics.ts';
import { createFixtureRoot, removeFixtureRoot } from './fixture.ts';
import { buildLintRequest, buildParseCheckRequest } from './request.ts';
import { checkParseResult } from './syntax.ts';
import type {
  FixtureTestCase,
  RuleTesterConfig,
  TestCase,
  ValidTestCase,
} from './types.ts';

export type {
  ExpectedError,
  FixtureTestCase,
  ExpectedSuggestion,
  RuleTesterConfig,
  TestCase,
  ValidTestCase,
} from './types.ts';

export class RuleTester {
  constructor(private readonly config: RuleTesterConfig = {}) {}

  run(
    name: string,
    cases: {
      /** A string is shorthand for `{ code }`. */
      valid: (string | ValidTestCase | FixtureTestCase<ValidTestCase>)[];
      invalid: (TestCase | FixtureTestCase<TestCase>)[];
    },
  ): void {
    const ruleName = this.config.plugin
      ? `${this.config.plugin}/${name}`
      : name;
    describe(ruleName, () => {
      let root = '';
      let service: RSLintService | undefined;
      const runLint = async (request: LintOptions): Promise<LintResponse> => {
        const active = (service ??= new RSLintService(new NodeRslintService()));
        try {
          return await active.lint(request);
        } catch (error) {
          if (service === active) {
            service = undefined;
          }
          await active.close().catch(() => undefined);
          throw error;
        }
      };
      beforeAll(async () => {
        root = await createFixtureRoot(this.config.fixtureFiles ?? {});
      });
      afterAll(async () => {
        const active = service;
        service = undefined;
        try {
          await active?.close();
        } finally {
          if (root) await removeFixtureRoot(root);
        }
      });
      const groups: [
        string,
        (
          | ValidTestCase
          | TestCase
          | FixtureTestCase<ValidTestCase>
          | FixtureTestCase<TestCase>
        )[],
      ][] = [
        [
          'valid',
          cases.valid.map((item) =>
            typeof item === 'string' ? { code: item } : item,
          ),
        ],
        ['invalid', cases.invalid],
      ];
      for (const [kind, entries] of groups) {
        entries.forEach((item, index) => {
          checkSkip(item);
          const run = item.skip ? test.skip : test;
          const label = item.skip ?? item.name;
          run(`${kind} ${index}${label ? `: ${label}` : ''}`, async () => {
            if ('create' in item) {
              assert.deepEqual(
                Object.keys(item).filter(
                  (key) => !['name', 'skip', 'create'].includes(key),
                ),
                [],
                'Fixture case fields must be returned by create(root)',
              );
            }
            const resolved = 'create' in item ? item.create(root) : item;
            if ('create' in item) {
              assert.ok(
                resolved &&
                  typeof resolved === 'object' &&
                  !Array.isArray(resolved),
                'create(root) must return a case object',
              );
              assert.equal(
                typeof resolved.code,
                'string',
                'create(root) must return string code',
              );
              for (const key of ['name', 'skip', 'create']) {
                assert.ok(
                  !Object.hasOwn(resolved, key),
                  `${key} belongs outside create(root)`,
                );
              }
            }
            if (kind === 'valid') checkValidCase(resolved);
            else checkInvalidCase(resolved);
            const errors = resolved.errors ?? [];
            errors.forEach(checkExpectedError);
            const { request, filename } = buildLintRequest(
              this.config,
              ruleName,
              root,
              resolved,
            );
            const reparseTargets = checkResult(await runLint(request), errors, {
              code: resolved.code,
              ruleName,
              root,
              hasOutput: resolved.output !== undefined,
            });
            const verifiedOutputs = new Set<string>();
            for (const target of reparseTargets) {
              if (verifiedOutputs.has(target.output)) continue;
              const reparsed = await runLint(
                buildParseCheckRequest(request, filename, target.output),
              );
              checkParseResult(reparsed, target.output, target.label);
              verifiedOutputs.add(target.output);
            }
            if (resolved.output !== undefined) {
              const fixed = await runLint({ ...request, fix: true });
              assert.equal(
                fixed.fileCount,
                1,
                'Expected exactly one linted file in autofix pass',
              );
              checkOutput(
                fixed.output,
                root,
                filename,
                resolved.output,
                fixed.diagnostics,
              );
            }
          });
        });
      }
    });
  }
}
