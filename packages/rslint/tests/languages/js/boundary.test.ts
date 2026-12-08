/**
 * Enforces the module boundary of `packages/rslint/src/languages/js`:
 * language modules must not import plugin host, config loader, native binding,
 * API, IPC, or CLI modules (the dependency is strictly one-way from
 * eslint-plugin -> languages/js).
 */
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, test } from 'rstack/test';
import ts from 'typescript';

const SRC_ROOT = resolve(
  dirname(fileURLToPath(import.meta.url)),
  '../../../src',
);
const LANG_JS_ROOT = resolve(SRC_ROOT, 'languages/js');

const FORBIDDEN_TOP_DIRS = new Set([
  'eslint-plugin',
  'config',
  'ipc',
  'cli',
  'service',
  'internal',
  'native',
  'api',
]);

function walkSourceFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...walkSourceFiles(full));
    } else if (/\.(?:[cm]?ts|[cm]?js)$/.test(entry.name)) {
      out.push(full);
    }
  }
  return out;
}

function collectModuleSpecifiers(fileName: string, text: string): string[] {
  const sourceFile = ts.createSourceFile(
    fileName,
    text,
    ts.ScriptTarget.Latest,
    false,
  );
  const specifiers: string[] = [];

  const recordString = (node: ts.Node | undefined) => {
    if (node && ts.isStringLiteralLike(node)) {
      specifiers.push(node.text);
    }
  };

  const visit = (node: ts.Node) => {
    if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
      recordString(node.moduleSpecifier);
    } else if (
      ts.isImportEqualsDeclaration(node) &&
      ts.isExternalModuleReference(node.moduleReference)
    ) {
      recordString(node.moduleReference.expression);
    } else if (
      ts.isImportTypeNode(node) &&
      ts.isLiteralTypeNode(node.argument)
    ) {
      recordString(node.argument.literal);
    } else if (ts.isCallExpression(node) && node.arguments.length > 0) {
      const isDynamicImport =
        node.expression.kind === ts.SyntaxKind.ImportKeyword;
      const isRequire =
        ts.isIdentifier(node.expression) && node.expression.text === 'require';
      if (isDynamicImport || isRequire) {
        recordString(node.arguments[0]);
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sourceFile);
  return specifiers;
}

function findBoundaryViolations(file: string, text: string): string[] {
  const violations: string[] = [];
  for (const spec of collectModuleSpecifiers(file, text)) {
    if (spec === '@rslint/core' || spec.startsWith('@rslint/core/')) {
      violations.push(
        `${relative(SRC_ROOT, file)} imports forbidden package self-entry ${spec}`,
      );
      continue;
    }
    if (!spec.startsWith('.')) continue;
    const resolved = resolve(dirname(file), spec);
    const relToSrc = relative(SRC_ROOT, resolved).replace(/\\/g, '/');
    const topDir = relToSrc.split('/')[0];
    if (FORBIDDEN_TOP_DIRS.has(topDir)) {
      violations.push(
        `${relative(SRC_ROOT, file)} imports forbidden layer ${spec} (-> ${relToSrc})`,
      );
    }
  }
  return violations;
}

describe('languages/js dependency boundary', () => {
  test('languages/js does not import host, config, native, api, ipc, or cli layers', () => {
    const violations: string[] = [];
    for (const file of walkSourceFiles(LANG_JS_ROOT)) {
      violations.push(
        ...findBoundaryViolations(file, readFileSync(file, 'utf8')),
      );
    }
    expect(violations).toEqual([]);
  });

  test('detects side-effect imports, dynamic imports, package self-imports, and forbidden re-exports', () => {
    const sampleFile = join(LANG_JS_ROOT, 'sample.ts');
    const sample = `
      import '../../config/config-loader.js';
      import type { ConfigModuleHost } from '@rslint/core/config-loader';
      import type { Program } from '@rslint/api';
      export { ok } from './scope-factory.js';
      export * from '../../native/binding.js';
      export const load = () => import('../../eslint-plugin/index.js');
    `;
    const violations = findBoundaryViolations(sampleFile, sample);
    expect(violations).toHaveLength(4);
  });
});
