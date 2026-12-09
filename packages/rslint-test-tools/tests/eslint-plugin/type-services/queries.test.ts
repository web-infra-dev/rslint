import { afterAll, beforeAll, describe, expect, test } from 'rstack/test';
import {
  mkdirSync,
  mkdtempSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { relative, resolve } from 'node:path';
import tsParser from '@typescript-eslint/parser';
import ts from 'typescript';
import {
  TypeServiceClient,
  type TypeServiceDescriptor,
} from '../../../../rslint/src/languages/js/type-service.js';
import { lintFile } from '../../../../rslint/src/eslint-plugin/linter/ecma-language-plugin.js';
import { decodeFrame } from '../../../../rslint/src/languages/js/frame.js';
import type { ESTreeNode } from '../../../../rslint/src/languages/js/types.js';
import { VISITOR_KEYS } from '../../../../rslint/src/languages/js/visitor-keys.js';
import { cleanupTempDir } from '../../helpers/cleanup-temp-dir.js';
import { enums, Host, root, useTypeServiceHarness } from './harness.js';

const harness = useTypeServiceHarness();

function readMapping(host: Host, directory: string) {
  const file = resolve(directory, 'mapping.tsx'),
    config = resolve(directory, 'tsconfig.json');
  const longTypeName = '例'.repeat(110);
  const code = `\uFEFF\uFEFF"use strict";
import Default, { createStore as named } from "effector";
export function f<T>(plain: string, value = 1, ...rest: number[]) {
  return ((plain));
}
class C {
  #value = 1;
  m(x: string) { return x; }
  read() { return this.#value; }
}
declare const a: any;
a?.b.c;
f<string>("x");
const __name = "\\uD800" as const;
declare const unique: unique symbol;
const uniqueKeys = {[unique]: true};
const truth = true as const;
const surrogateKeys = {"\\uD800":1 as const,"\\uD801":"two" as const,"\\uFFFD":true as const};
const spreadKeys = {...surrogateKeys};
const multiline = { nested: { label: "中文" as const }, count: 1 };
function inferredScalar() { return '中文' as const; }
function inferredObject() { return { label: '中文' as const }; }
interface ${longTypeName} { value: number }
declare function multilineCall(
  { '\\é': escaped }: { '\\é': string },
  value: { label: "中文"; escaped: "\\é"; slash: "\\\\é" },
): { nested: { label: "中文" }; count: number };
/** Ordinary documentation. */
function docsTarget() {}
async function tokenContext() { await Promise.resolve(1); }
interface DocsBase {
  /** Base documentation linking to {@linkcode docsTarget | example}.
   * @param value Value to use.
   * @deprecated Replace this with {@link docsTarget}.
   */
  method(value: string): void;
}
class DocsChild implements DocsBase {
  /** @inheritDoc Additional detail. */
  method(value: string) {}
}
const docAssertion = /** @type {{ label: string }} */ ({ label: "temporary" });
const view = <Box />;
declare const Box: () => null;
declare namespace N { const value: number; interface Item<T> {} }
declare global { interface GlobalMarker {} }
type Query = typeof N.value;
namespace A.B {}
class Base<T> {}
class Derived extends Base<string> implements N.Item<number> {}
interface Child extends N.Item<boolean> {}
function meta() { return new.target; }
import.meta;
const first = 1, second = 2, third = 3;
first, second, third;
undefined;
await Promise.resolve(1);
`;
  writeFileSync(file, code);
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: false,
        strictNullChecks: true,
        target: 'ES2022',
        module: 'ESNext',
        moduleResolution: 'Bundler',
        jsx: 'react-native',
        moduleDetection: 'legacy',
        newLine: 'crlf',
        experimentalDecorators: true,
        types: [],
      },
      include: ['*.tsx'],
    }),
  );
  const descriptor = host.request({
    method: 'init',
    config,
  }) as TypeServiceDescriptor;
  const encoded = host.request({ method: 'project', file });
  const projection = {
    ...encoded,
    tree: Buffer.from(encoded.tree, 'base64'),
  };
  const sourceFileName: string = projection.binding.sourceFileName;
  const bytes = Buffer.from(encoded.frame, 'base64');
  const frame = decodeFrame(bytes);
  const client = new TypeServiceClient(
    enums,
    descriptor,
    (query) => Buffer.from(host.request({ method: 'query', query }), 'base64'),
    host.source,
    { maxFactsBytes: 1 << 16 },
  );
  const program = client.program as unknown as ts.Program;
  const beforeSource = program.getSourceFile(file);
  if (!beforeSource) throw new Error(`missing project source: ${file}`);
  const services = client
    .file(projection.binding)
    .parserServices(frame, projection, sourceFileName) as any;
  const upstream = tsParser.parseForESLint(code, {
    filePath: file,
    project: config,
    tsconfigRootDir: directory,
    range: true,
    loc: true,
  });
  const body = frame.ast.body as any[];
  const variable = (name: string) =>
    body
      .flatMap((node) => node.declarations ?? [])
      .find((declaration) => declaration.id.name === name);
  const expression = (type: string) =>
    body.find(
      (node) =>
        node.type === 'ExpressionStatement' && node.expression.type === type,
    ).expression;
  const fn = body.find(
    (node) => node.type === 'ExportNamedDeclaration',
  ).declaration;
  const nativeFn = services.esTreeNodeToTSNodeMap.get(fn);
  const referenceChecker = upstream.services.program!.getTypeChecker();
  const referenceBody = upstream.ast.body as any[];
  const referenceVariable = (name: string) =>
    referenceBody
      .flatMap((node) => node.declarations ?? [])
      .find((entry) => entry.id.name === name);
  const referenceNodes = upstream.services.esTreeNodeToTSNodeMap!;
  const referenceFn = referenceNodes.get(
    referenceBody.find((node) => node.type === 'ExportNamedDeclaration')
      .declaration,
  ) as ts.FunctionDeclaration;
  return {
    client,
    file,
    bytes,
    directory,
    longTypeName,
    beforeSource,
    frame,
    services,
    upstream,
    body,
    variable,
    expression,
    fn,
    nativeFn,
    referenceChecker,
    referenceVariable,
    referenceNodes,
    referenceFn,
    checker: services.program.getTypeChecker(),
  };
}

describe('TypeScript node maps and type queries', () => {
  let directory: string, host: Host, mapping: ReturnType<typeof readMapping>;
  beforeAll(() => {
    directory = mkdtempSync(
      resolve(root, 'packages/rslint-test-tools/.type-services-'),
    );
    host = harness.createHost();
    mapping = readMapping(host, directory);
  });
  afterAll(async () => {
    try {
      mapping?.client.close();
      await host?.close();
    } finally {
      await cleanupTempDir(directory);
    }
  });

  test('node maps, tokens and aliases match TypeScript', () => {
    const {
      beforeSource,
      frame,
      services,
      upstream,
      expression,
      fn,
      nativeFn,
    } = mapping;
    expect(services.esTreeNodeToTSNodeMap.has(frame.ast)).toBe(true);
    const collect = (ast: any, maps: any) => {
      const entries: any[] = [];
      const walk = (node: any, path: string) => {
        const native = maps.esTreeNodeToTSNodeMap.get(node);
        if (node.type === 'MetaProperty')
          expect(native.keywordToken).toBe(
            node.meta.name === 'new'
              ? ts.SyntaxKind.NewKeyword
              : ts.SyntaxKind.ImportKeyword,
          );
        const reverse = native && maps.tsNodeToESTreeNodeMap.get(native);
        entries.push([
          path,
          node.type,
          native ? ts.SyntaxKind[native.kind] : undefined,
          native?.getStart(),
          native?.end,
          reverse?.type,
          reverse?.range,
        ]);
        for (const key of VISITOR_KEYS[node.type] ?? []) {
          const value = node[key];
          if (Array.isArray(value))
            value.forEach(
              (child, index) =>
                child && walk(child, `${path}.${key}[${index}]`),
            );
          else if (value) walk(value, `${path}.${key}`);
        }
      };
      walk(ast, 'root');
      return entries;
    };
    expect(collect(frame.ast, services)).toEqual(
      collect(upstream.ast, upstream.services),
    );
    const nativeAwait = services.esTreeNodeToTSNodeMap.get(
      expression('AwaitExpression'),
    );
    expect(nativeAwait.getChildAt(1)).toBe(nativeAwait.expression);
    expect(nativeAwait.getChildAt(1).kind).toBe(ts.SyntaxKind.CallExpression);
    const awaitToken = nativeAwait.getChildAt(0);
    expect(awaitToken.kind).toBe(ts.SyntaxKind.AwaitKeyword);
    expect(awaitToken.parent).toBe(nativeAwait);
    expect(awaitToken.getText()).toBe('await');
    expect(nativeAwait.getFirstToken()).toBe(awaitToken);
    const call = nativeAwait.expression;
    const argumentsList = call.getChildAt(2);
    expect(argumentsList.kind).toBe(ts.SyntaxKind.SyntaxList);
    expect(argumentsList.parent).toBe(call);
    expect(argumentsList.getChildAt(0)).toBe(call.arguments[0]);
    expect(call.getChildCount()).toBe(4);
    expect(call.getChildren()).toBe(call.getChildren());
    expect(call.getLastToken()).toBe(call.getChildAt(3));
    expect(call.getLastToken().getSourceFile()).toBe(beforeSource);
    expect(services.tsNodeToESTreeNodeMap.has(argumentsList)).toBe(false);
    for (let i = 0; i < fn.params.length; i++)
      expect(services.tsNodeToESTreeNodeMap.get(nativeFn.parameters[i])).toBe(
        fn.params[i],
      );
    const returnExpression = nativeFn.body.statements[0].expression;
    expect(services.tsNodeToESTreeNodeMap.get(returnExpression).type).toBe(
      'Identifier',
    );
    const outerChain = expression('ChainExpression');
    const innerTS = services.esTreeNodeToTSNodeMap.get(
      outerChain.expression.object,
    );
    expect(services.tsNodeToESTreeNodeMap.get(innerTS).type).toBe(
      'ChainExpression',
    );
    const canonical = expression('SequenceExpression');
    const sequence = services.esTreeNodeToTSNodeMap.get(canonical);
    const members = canonical.expressions;
    canonical.expressions = [members[2]];
    expect(services.tsNodeToESTreeNodeMap.has(sequence.left)).toBe(true);
    const detached = services.tsNodeToESTreeNodeMap.get(sequence.left);
    expect(services.tsNodeToESTreeNodeMap.get(sequence.left)).toBe(detached);
    expect(services.esTreeNodeToTSNodeMap.get(detached)).toBe(sequence.left);
    const upstreamSequence = (upstream.ast.body as any[]).find(
      (node) =>
        node.type === 'ExpressionStatement' &&
        node.expression.type === 'SequenceExpression',
    ).expression;
    const upstreamNative =
      upstream.services.esTreeNodeToTSNodeMap!.get(upstreamSequence);
    const upstreamAlias = upstream.services.tsNodeToESTreeNodeMap!.get(
      (upstreamNative as ts.BinaryExpression).left,
    );
    expect([detached.range, detached.loc]).toEqual([
      upstreamAlias.range,
      upstreamAlias.loc,
    ]);
    expect(detached.type).toBe('SequenceExpression');
    expect(detached.expressions.map((node: any) => node.name)).toEqual([
      'first',
      'second',
    ]);
    detached.expressions = [members[0]];
    expect(detached.expressions).toEqual([members[0]]);
    canonical.expressions = members;
  });

  test('parser services expose compiler options and unmapped type annotations', () => {
    const { directory, file, services, upstream, fn, nativeFn } = mapping;
    const options = services.program.getCompilerOptions();
    const referenceOptions = upstream.services.program!.getCompilerOptions();
    for (const key of [
      'strict',
      'strictNullChecks',
      'jsx',
      'moduleDetection',
      'newLine',
      'target',
      'module',
      'moduleResolution',
      'experimentalDecorators',
    ])
      expect(options[key], key).toBe(referenceOptions[key]);
    expect(services.experimentalDecorators).toBe(true);
    expect(
      services.program.getSourceFile(resolve(directory, 'missing.ts')),
    ).toBeUndefined();
    expect(services.program.getSourceFile(file)).toBe(nativeFn.getSourceFile());
    const annotation = fn.params[0].typeAnnotation;
    expect(services.esTreeNodeToTSNodeMap.has(annotation)).toBe(false);
    expect(services.getSymbolAtLocation(annotation)).toBeUndefined();
    expect(services.getTypeAtLocation(annotation).flags).toBe(ts.TypeFlags.Any);
  });

  test('lintFile returns a file error when parser services fail to initialize', () => {
    const { file, bytes } = mapping;
    const result = lintFile(
      {
        filePath: file,
        frame: bytes,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map() },
      () => {
        throw new Error('stale file binding');
      },
    );
    expect(result.parseError).toBe('parser services: stale file binding');
  });

  test('literal types and symbol lookup match TypeScript', () => {
    const {
      body,
      expression,
      variable,
      services,
      checker,
      referenceChecker,
      referenceNodes,
      referenceVariable,
    } = mapping;
    const declaration = variable('__name');
    const stringType = services.getTypeAtLocation(declaration.id);
    expect(stringType.value).toBe('\uD800');
    expect(stringType.flags & ts.TypeFlags.StringLiteral).toBeTruthy();

    const symbol = services.getSymbolAtLocation(declaration.id);
    expect([symbol.name, symbol.escapedName]).toEqual(['__name', '___name']);
    expect(services.esTreeNodeToTSNodeMap.get(declaration.id).escapedText).toBe(
      '___name',
    );
    const uniqueType = services.getTypeAtLocation(variable('unique').id);
    const uniqueProperty = services
      .getTypeAtLocation(variable('uniqueKeys').id)
      .getProperties()[0];
    expect(uniqueType.flags & ts.TypeFlags.UniqueESSymbol).toBeTruthy();
    expect(uniqueType.escapedName).toBe(uniqueProperty.escapedName);
    expect(uniqueType.escapedName).toMatch(/^__@unique@\d+$/);
    const booleanType = services.getTypeAtLocation(variable('truth').id);
    expect(booleanType.intrinsicName).toBe('true');
    expect(booleanType.isLiteral()).toBe(false);
    expect(booleanType.value).toBeUndefined();
    const keyDeclaration = variable('surrogateKeys');
    const keyType = services.getTypeAtLocation(keyDeclaration.id);
    const keyLocation = services.esTreeNodeToTSNodeMap.get(keyDeclaration.id);
    expect(
      ['\uD800', '\uD801', '\uFFFD'].map((name) =>
        checker.typeToString(
          checker.getTypeOfSymbolAtLocation(
            checker.getPropertyOfType(keyType, name),
            keyLocation,
          ),
        ),
      ),
    ).toEqual(['1', '"two"', 'true']);

    const referenceSpreadType = referenceChecker.getTypeAtLocation(
      referenceNodes.get(referenceVariable('spreadKeys').init),
    ) as ts.ObjectType;
    expect(
      referenceSpreadType.objectFlags & ts.ObjectFlags.ContainsSpread,
    ).toBe(ts.ObjectFlags.ContainsSpread);
    expect(
      services.getTypeAtLocation(variable('spreadKeys').init).objectFlags &
        ts.ObjectFlags.ContainsSpread,
    ).toBe(referenceSpreadType.objectFlags & ts.ObjectFlags.ContainsSpread);
    const truthLocation = services.esTreeNodeToTSNodeMap.get(
      variable('truth').id,
    );
    const referenceTruthLocation = referenceNodes.get(
      referenceVariable('truth').id,
    );
    for (const meaning of [
      ts.SymbolFlags.Value,
      ts.SymbolFlags.Type,
      ts.SymbolFlags.All,
    ]) {
      const actual = checker.resolveName(
        'truth',
        truthLocation,
        meaning,
        false,
      );
      const expected = referenceChecker.resolveName(
        'truth',
        referenceTruthLocation,
        meaning,
        false,
      );
      expect([actual?.name, actual?.flags]).toEqual([
        expected?.name,
        expected?.flags,
      ]);
    }
    const promise = checker.resolveName(
      'Promise',
      undefined,
      ts.SymbolFlags.All,
      false,
    );
    const referencePromise = referenceChecker.resolveName(
      'Promise',
      undefined,
      ts.SymbolFlags.All,
      false,
    );
    expect(referencePromise).toBeDefined();
    expect([promise?.name, promise?.flags]).toEqual([
      referencePromise?.name,
      referencePromise?.flags,
    ]);

    expect(
      services.getSymbolAtLocation(expression('Identifier')).declarations,
    ).toBeUndefined();
    const privateKey = body
      .find((node) => node.type === 'ClassDeclaration' && node.id.name === 'C')
      .body.body.find((node: any) => node.key.type === 'PrivateIdentifier').key;
    expect(services.esTreeNodeToTSNodeMap.get(privateKey).escapedText).toBe(
      '#value',
    );
    expect(services.getSymbolAtLocation(privateKey).name).toBe('#value');
  });

  test('generated type syntax and compiler node flags match TypeScript', () => {
    const {
      beforeSource,
      variable,
      services,
      checker,
      referenceChecker,
      referenceVariable,
      referenceNodes,
      referenceFn,
    } = mapping;
    const id = variable('surrogateKeys').id;
    const keyType = services.getTypeAtLocation(id);
    const keyLocation = services.esTreeNodeToTSNodeMap.get(id);
    // The node builder returns detached syntax. Its public kinds, child fields
    // and visitation must agree even when the compiler enums differ.
    const generatedShape = (n: ts.Node): unknown => {
      const children: unknown[] = [];
      n.forEachChild((child) => {
        children.push(generatedShape(child));
      });
      return [
        n.kind,
        // tsgo's node builder can reuse a source literal and its range.
        // For these leaves compare the literal's value as consumed by rules.
        ts.isStringLiteral(n) || ts.isNumericLiteral(n)
          ? n.text
          : [n.pos, n.end],
        ts.isIdentifier(n) ? n.escapedText : undefined,
        children,
      ];
    };
    const generated = checker.typeToTypeNode(
      keyType,
      keyLocation,
      ts.NodeBuilderFlags.InTypeAlias,
    )!;
    const referenceLocation = referenceNodes.get(
      referenceVariable('surrogateKeys').id,
    )!;
    expect(generatedShape(generated)).toEqual(
      generatedShape(
        referenceChecker.typeToTypeNode(
          referenceChecker.getTypeAtLocation(referenceLocation),
          referenceLocation,
          ts.NodeBuilderFlags.InTypeAlias,
        )!,
      ),
    );
    expect(generated.getSourceFile()).toBeUndefined();
    expect('referencedFiles' in generated).toBe(false);
    const contextualToken = (source: ts.SourceFile) => {
      const fn = source.statements.find(
        (node): node is ts.FunctionDeclaration =>
          ts.isFunctionDeclaration(node) && node.name?.text === 'tokenContext',
      )!;
      return (
        fn.body!.statements[0] as ts.ExpressionStatement
      ).expression.getFirstToken()!;
    };
    const contextFlags = contextualToken(referenceFn.getSourceFile()).flags;
    expect(contextFlags & ts.NodeFlags.ContextFlags).toBeTruthy();
    expect(contextualToken(beforeSource).flags).toBe(contextFlags);
    const flagsAndModifiers = (source: ts.SourceFile) => {
      const samples: number[] = [];
      const visit = (n: ts.Node) => {
        if (
          ts.isModuleDeclaration(n) ||
          ts.isMethodSignature(n) ||
          (ts.isPropertyAccessExpression(n) && n.questionDotToken) ||
          (ts.isFunctionDeclaration(n) && n.name?.text === 'docsTarget')
        )
          samples.push(n.flags);
        if (ts.isModuleDeclaration(n))
          samples.push(ts.getModifiers(n)?.length ?? 0);
        n.forEachChild(visit);
      };
      visit(source);
      return samples;
    };
    expect(flagsAndModifiers(beforeSource)).toEqual(
      flagsAndModifiers(referenceFn.getSourceFile()),
    );
  });

  test('type and signature formatting matches TypeScript', () => {
    const {
      beforeSource,
      variable,
      services,
      checker,
      nativeFn,
      referenceChecker,
      referenceNodes,
      referenceVariable,
      referenceFn,
      longTypeName,
    } = mapping;
    const uniqueType = services.getTypeAtLocation(variable('unique').id);
    const formatted = (
      typeChecker: ts.TypeChecker,
      declaration: ts.FunctionDeclaration,
      unique: ts.Type,
    ) => {
      const namespace = declaration
        .getSourceFile()
        .statements.filter(ts.isModuleDeclaration)
        .find((node) => node.name.text === 'N')!;
      const item = (namespace.body as ts.ModuleBlock).statements[1];
      const itemType = typeChecker.getTypeAtLocation(item);
      const rest = typeChecker.getTypeAtLocation(declaration.parameters[2]);
      const signature = typeChecker.getSignatureFromDeclaration(declaration)!;
      const none = ts.TypeFormatFlags.None;
      return [
        typeChecker.typeToString(unique),
        typeChecker.typeToString(unique, undefined, none),
        typeChecker.typeToString(rest, declaration, none),
        typeChecker.typeToString(
          rest,
          declaration,
          ts.TypeFormatFlags.WriteArrayAsGenericType,
        ),
        typeChecker.typeToString(itemType, item, none),
        typeChecker.typeToString(itemType, declaration, none),
        ...[ts.SignatureKind.Call, ts.SignatureKind.Construct].map((kind) =>
          typeChecker.signatureToString(
            signature,
            declaration,
            ts.TypeFormatFlags.WriteArrowStyleSignature,
            kind,
          ),
        ),
      ];
    };
    const expectedFormats = formatted(
      referenceChecker,
      referenceFn,
      referenceChecker.getTypeAtLocation(
        referenceNodes.get(referenceVariable('unique').id),
      ),
    );
    expect(formatted(checker, nativeFn, uniqueType)).toEqual(expectedFormats);
    // Multiline, quote-style, and non-ASCII truncation formatting use tsgo's
    // native printer; verify semantic options and UTF-8 boundary safety rather
    // than TypeScript 6's ASCII-escape and single-line newline quirks.
    const multilineDecl = beforeSource.statements.find(
      (node): node is ts.FunctionDeclaration =>
        ts.isFunctionDeclaration(node) && node.name?.text === 'multilineCall',
    )!;
    const multilineSig = checker.getSignatureFromDeclaration(multilineDecl)!;
    const multilineObj = checker.getTypeAtLocation(
      services.esTreeNodeToTSNodeMap.get(variable('multiline').id),
    );
    const longType = beforeSource.statements.find(
      (node): node is ts.InterfaceDeclaration =>
        ts.isInterfaceDeclaration(node) && node.name.text === longTypeName,
    )!;
    const longFormatted = checker.typeToString(
      checker.getTypeAtLocation(longType.name),
    );
    expect(longFormatted).not.toContain('\uFFFD');
    expect(longFormatted.startsWith('例'.repeat(20))).toBe(true);

    const multilineFlags =
      ts.TypeFormatFlags.MultilineObjectLiterals |
      ts.TypeFormatFlags.NoTruncation;
    const multilineObjText = checker.typeToString(
      multilineObj,
      multilineDecl,
      multilineFlags,
    );
    expect(multilineObjText).toContain('\n');
    expect(multilineObjText).toContain('nested:');
    expect(multilineObjText).toContain('label: "中文"');
    expect(multilineObjText).toContain('count: number');

    const arrowCall = checker.signatureToString(
      multilineSig,
      multilineDecl,
      multilineFlags | ts.TypeFormatFlags.WriteArrowStyleSignature,
      ts.SignatureKind.Call,
    );
    const arrowConstruct = checker.signatureToString(
      multilineSig,
      multilineDecl,
      multilineFlags | ts.TypeFormatFlags.WriteArrowStyleSignature,
      ts.SignatureKind.Construct,
    );
    expect(arrowCall).toContain('=>');
    expect(arrowConstruct).toBe(`new ${arrowCall}`);

    const singleQuoteSig = checker.signatureToString(
      multilineSig,
      multilineDecl,
      multilineFlags | ts.TypeFormatFlags.UseSingleQuotesForStringLiteralType,
      ts.SignatureKind.Call,
    );
    expect(singleQuoteSig).toContain("label: '中文'");
    expect(singleQuoteSig).toContain("escaped: 'é'");
  });

  test('symbol and signature documentation matches TypeScript', () => {
    const {
      beforeSource,
      variable,
      services,
      checker,
      referenceChecker,
      referenceNodes,
      referenceVariable,
      referenceFn,
    } = mapping;
    const readDocumentation = (
      typeChecker: ts.TypeChecker,
      source: ts.SourceFile,
    ) => {
      const owner = source.statements.find(
        (node): node is ts.ClassDeclaration =>
          ts.isClassDeclaration(node) && node.name?.text === 'DocsChild',
      )!;
      const method = owner.members[0] as ts.MethodDeclaration;
      const symbol = typeChecker.getSymbolAtLocation(method.name)!;
      const signature = typeChecker.getSignatureFromDeclaration(method)!;
      const documentation = symbol.getDocumentationComment(typeChecker);
      const tags = symbol.getJsDocTags(typeChecker);
      expect(symbol.getDocumentationComment(typeChecker)).toBe(documentation);
      expect(symbol.getJsDocTags(typeChecker)).toBe(tags);
      expect(documentation.map((part) => part.kind)).toContain('linkName');
      return [
        documentation,
        tags,
        signature.getDocumentationComment(typeChecker),
        signature.getJsDocTags(),
      ];
    };
    expect(readDocumentation(checker, beforeSource)).toEqual(
      readDocumentation(referenceChecker, referenceFn.getSourceFile()),
    );
    const symbolTags = (typeChecker: ts.TypeChecker, node: ts.Node) =>
      typeChecker.getSymbolAtLocation(node)!.getJsDocTags(typeChecker);
    expect(
      symbolTags(
        checker,
        services.esTreeNodeToTSNodeMap.get(variable('docAssertion').id),
      ),
    ).toEqual(
      symbolTags(
        referenceChecker,
        referenceNodes.get(referenceVariable('docAssertion').id),
      ),
    );
    // Regression: calls without a checker must not poison subsequent calls with a checker,
    // and cached arrays must be frozen against cross-rule mutation.
    const docsChild = beforeSource.statements.find(
      (node): node is ts.ClassDeclaration =>
        ts.isClassDeclaration(node) && node.name?.text === 'DocsChild',
    )!;
    const childMethod = docsChild.members[0] as ts.MethodDeclaration;
    const childSym = checker.getSymbolAtLocation(childMethod.name)!;
    const noCheckerDocs = childSym.getDocumentationComment(undefined);
    const withCheckerDocs = childSym.getDocumentationComment(checker);
    const noCheckerTags = childSym.getJsDocTags(undefined);
    const withCheckerTags = childSym.getJsDocTags(checker);
    expect(Object.isFrozen(noCheckerDocs)).toBe(true);
    expect(Object.isFrozen(withCheckerDocs)).toBe(true);
    expect(Object.isFrozen(noCheckerTags)).toBe(true);
    expect(Object.isFrozen(withCheckerTags)).toBe(true);
    expect(noCheckerDocs.map((p: any) => p.kind)).not.toContain('linkName');
    expect(withCheckerDocs.map((p: any) => p.kind)).toContain('linkName');
    expect(noCheckerTags.map((t: any) => t.name)).not.toContain('deprecated');
    expect(withCheckerTags.map((t: any) => t.name)).toContain('deprecated');
  });
});

test('public checker, Program, mapped types and declared index infos match TypeScript', async () => {
  const dir = mkdtempSync(resolve(harness.temp, 'public-'));
  const file = resolve(dir, 'input.ts'),
    config = resolve(dir, 'tsconfig.json');
  const code =
    [
      "export enum Values { N = 3, S = 'three', C = id(3) }",
      'export type Pair = readonly [first: string, second?: number];',
      'export function id<T extends { valueOf?<U,>(): number }>(input: T): T { return input; }',
      'export const result = id(42);',
      "export const incorrect: number = 'bad';",
      'export type Dictionary = { [name: string]: number };',
      "export function isString(input: unknown): input is string { return typeof input === 'string'; }",
      'export type Select<T> = T extends string ? true : false;',
      'export type Picked<T> = { [K in keyof T]: T[K] };',
      'export type UsedPicked = Picked<{ p: string }>;',
      'export interface Parent { inherited: string; }',
      'export interface Child extends Parent { own: number; [index: number]: boolean; }',
      'export class Box { read() { return 1; } }',
      'export { id as alias };',
      'export const record = { n: 1 }; export const {n} = record;',
      "export * from './external';",
    ].join('\n') + '\n';
  writeFileSync(file, code);
  writeFileSync(resolve(dir, 'external.ts'), 'export type External = string;');
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: true,
        target: 'esnext',
        module: 'esnext',
        lib: ['es2022'],
        types: [],
      },
      files: ['input.ts'],
    }),
  );
  const host = harness.createHost();
  let closeOwner: (() => void) | undefined;
  try {
    const descriptor = host.request({ method: 'init', config });
    const owner = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 18 },
    );
    closeOwner = () => owner.close();
    const parsed = ts.getParsedCommandLineOfConfigFile(
      config,
      {},
      { ...ts.sys, onUnRecoverableConfigFileDiagnostic() {} },
    )!;
    const reference = ts.createProgram(parsed.fileNames, parsed.options);
    const statement = (source: ts.SourceFile, name: string) => {
      const found = source.statements.find((node) => {
        const declaration = ts.isVariableStatement(node)
          ? node.declarationList.declarations[0]
          : (node as ts.DeclarationStatement);
        const candidate = ts.getNameOfDeclaration(declaration);
        return (
          candidate && ts.isIdentifier(candidate) && candidate.text === name
        );
      });
      expect(found, name).toBeDefined();
      return found!;
    };
    const exercise = (p: ts.Program) => {
      const c = p.getTypeChecker(),
        src = p.getSourceFile(file)!;
      const enm = statement(src, 'Values');
      const pair = statement(src, 'Pair');
      const fn = statement(src, 'id') as ts.FunctionDeclaration;
      const dict = statement(src, 'Dictionary');
      const select = statement(src, 'Select');
      const picked = statement(src, 'Picked') as ts.TypeAliasDeclaration;
      const usedPicked = statement(
        src,
        'UsedPicked',
      ) as ts.TypeAliasDeclaration;
      const childIface = statement(src, 'Child') as ts.InterfaceDeclaration;
      const param = fn.parameters[0];
      const symbol = c.getSymbolAtLocation(param.name)!;
      const fileSymbol = c.getSymbolAtLocation(src)!;
      const t = c.getTypeFromTypeNode(
        (pair as ts.TypeAliasDeclaration).type,
      ) as ts.TupleTypeReference;
      const tuple = t.target;
      const cond = c.getTypeFromTypeNode(
        (select as ts.TypeAliasDeclaration).type,
      ) as ts.ConditionalType;
      const mapped = c.getTypeFromTypeNode(picked.type) as any;
      const usedMapped = c.getTypeFromTypeNode(usedPicked.type);
      const childType = c.getDeclaredTypeOfSymbol(
        c.getSymbolAtLocation(childIface.name)!,
      ) as ts.InterfaceTypeWithDeclaredMembers;
      const exportSpec = (
        (
          src.statements.find(
            (node) =>
              ts.isExportDeclaration(node) &&
              node.exportClause &&
              ts.isNamedExports(node.exportClause) &&
              node.exportClause.elements.some(
                (element) => element.name.text === 'alias',
              ),
          ) as ts.ExportDeclaration
        ).exportClause as ts.NamedExports
      ).elements[0];
      const format = (value: ts.Type) => c.typeToString(value);
      const name = (node: ts.Node | undefined) =>
        node && ts.SyntaxKind[node.kind];

      const beforeTemplate = mapped.templateType;
      (c as any).getTypeOfPropertyOfType(usedMapped, 'p');
      const afterTemplate = mapped.templateType;

      const beforeDeclaredIndex = childType.declaredIndexInfos;
      const allIndexInfos = c.getIndexInfosOfType(childType);
      const afterDeclaredIndex = childType.declaredIndexInfos;

      return {
        primitive: [
          c.getAnyType(),
          c.getUnknownType(),
          c.getStringType(),
          c.getNumberType(),
          c.getBigIntType(),
          c.getBooleanType(),
          c.getESSymbolType(),
          c.getNonPrimitiveType(),
          c.getNeverType(),
          c.getNullType(),
          c.getUndefinedType(),
          c.getVoidType(),
        ].map(format),
        interned: c.getStringType() === c.getStringType(),
        constants: (enm as ts.EnumDeclaration).members.map((member) =>
          c.getConstantValue(member),
        ),
        rootSymbols: c.getRootSymbols(symbol).map((s) => s.name),
        merged: c.getMergedSymbol(symbol) === symbol,
        symbolPredicates: [
          c.isArgumentsSymbol(symbol),
          c.isUndefinedSymbol(symbol),
        ],
        localExport: c.getExportSpecifierLocalTargetSymbol(exportSpec)?.name,
        moduleMember: c.tryGetMemberInModuleExports('alias', fileSymbol)?.name,
        rawExports: [...(fileSymbol.exports?.keys() ?? [])].sort(),
        exports: c
          .getExportsOfModule(fileSymbol)
          .map((s) => s.name)
          .sort(),
        symbolString: c.symbolToString(symbol, fn),
        shape: [
          'types' in c.getStringType(),
          'target' in c.getStringType(),
          'thisType' in t,
          tuple.thisType && format(tuple.thisType),
          'types' in c.getBooleanType(),
          'root' in cond,
          'root' in c.getStringType(),
          'elementFlags' in tuple,
          'elementFlags' in t,
          'typeParameter' in mapped,
          'typeParameter' in c.getStringType(),
        ],
        mapped: [
          mapped.typeParameter?.symbol?.name,
          format(mapped.constraintType),
          beforeTemplate === undefined,
          afterTemplate?.indexType === mapped.typeParameter,
        ],
        declaredIndex: [
          beforeDeclaredIndex === undefined,
          afterDeclaredIndex?.map((info) => [
            allIndexInfos.includes(info),
            format(info.keyType),
            format(info.type),
          ]),
        ],
        tuple: [
          tuple.minLength,
          tuple.fixedLength,
          tuple.hasRestElement,
          tuple.elementFlags,
          tuple.labeledElementDeclarations?.map(name),
        ],
        conditional: [
          name(cond.root.node),
          cond.root.isDistributive,
          format(cond.root.checkType),
          format(cond.root.extendsType),
        ],
        roots: p.getRootFileNames(),
        sourceByPath:
          p.getSourceFileByPath(
            (src as ts.SourceFile & { path: ts.Path }).path,
          ) === src,
        diagnostics: {
          semantic: p
            .getSemanticDiagnostics(src)
            .map((d) => [d.code, d.start, d.length, d.file === src]),
          syntactic: p.getSyntacticDiagnostics(src).length,
        },
        dictIndex: format(
          c.getIndexInfoOfType(
            c.getTypeFromTypeNode((dict as ts.TypeAliasDeclaration).type),
            ts.IndexKind.String,
          )!.type,
        ),
      };
    };
    const actual = owner.program as unknown as ts.Program;
    expect(exercise(actual)).toEqual(exercise(reference));

    const checker = owner.program.getTypeChecker();
    const src = owner.program.getSourceFile(file) as ts.SourceFile;
    const stringType = checker.getStringType();
    expect(Reflect.set(stringType, 'flags', 0)).toBe(false);
    expect(() => owner.program.emit()).toThrow('Program.emit');
    expect(() =>
      src.update('', { span: { start: 0, length: 0 }, newLength: 0 }),
    ).toThrow('SourceFile.update');
    const dictionary = checker.getTypeFromTypeNode(
      (statement(src, 'Dictionary') as ts.TypeAliasDeclaration).type,
    )!;
    const index = checker.getIndexInfoOfType(dictionary, ts.IndexKind.String)!;
    expect(Reflect.set(index, 'type', stringType)).toBe(false);
  } finally {
    closeOwner?.();
    await host.close();
  }
});

test('off-contract checker calls, syntax edge cases, frozen caches and fatal error dedup', async () => {
  const directory = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.type-services-'),
  );
  const file = resolve(directory, 'off-contract.tsx');
  const commonFile = resolve(directory, 'common.cts');
  const jsonFile = resolve(directory, 'data.json');
  const upperNMDir = resolve(directory, 'NODE_MODULES');
  const upperNMFile = resolve(upperNMDir, 'file.ts');
  const lowerNMDir = resolve(directory, 'node_modules/pkg');
  const lowerNMFile = resolve(lowerNMDir, 'file.ts');
  const config = resolve(directory, 'tsconfig.json');
  const code = `
interface IPlain { z: number; a: number; }
interface IBase { b: string; }
interface ISub extends IBase { c: number; }
/** Documented symbol. @deprecated Use replacement. */
declare const plain: IPlain;
declare const sub: ISub;
declare const emptyTup: [];
const emptyTupLit: [] = [];
declare const pairTup: [string, number];
function fn(x: number, y?: string) { return x; }
const negated = ~1;
const str = 'single-quoted';
const tpl = \`hello \\x41 \${1}\`;
const callVal = fn(1);
export async function load() {
  const cjsMod = await import('./common.cjs');
  const jsonMod = await import('./data.json');
  return [cjsMod, jsonMod];
}
export { plain, sub, emptyTup, emptyTupLit, pairTup, fn, negated, str, tpl, callVal };
`;
  mkdirSync(upperNMDir, { recursive: true });
  mkdirSync(lowerNMDir, { recursive: true });
  writeFileSync(file, code);
  writeFileSync(commonFile, 'function marker() {}\nexport = marker;\n');
  writeFileSync(jsonFile, '{"ok": true}\n');
  writeFileSync(upperNMFile, 'export const upper = 1;\n');
  writeFileSync(resolve(lowerNMDir, 'package.json'), '{}\n');
  writeFileSync(lowerNMFile, 'export const lower = 1;\n');
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: true,
        target: 'ES2022',
        module: 'ESNext',
        moduleResolution: 'Bundler',
        esModuleInterop: true,
        resolveJsonModule: true,
        jsx: 'react',
        paths: {
          '@z/*': ['./z/*'],
          '@a/*': ['./a/*'],
        },
        types: [],
      },
      files: [
        'off-contract.tsx',
        'common.cts',
        'NODE_MODULES/file.ts',
        'node_modules/pkg/file.ts',
      ],
    }),
  );
  const host = harness.createHost();
  let client: TypeServiceClient | undefined;
  try {
    const descriptor = host.request({
      method: 'init',
      config,
    }) as TypeServiceDescriptor;
    const encoded = host.request({ method: 'project', file });
    const projection = {
      ...encoded,
      tree: Buffer.from(encoded.tree, 'base64'),
    };
    const frame = decodeFrame(Buffer.from(encoded.frame, 'base64'));
    client = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 20 },
    );
    const handle = client.file(projection.binding);
    const services = handle.parserServices(frame, projection, file);
    expect(services.program).not.toBeNull();
    const program = services.program as unknown as ts.Program;
    const checker = program.getTypeChecker();
    const sf = program.getSourceFile(file)!;

    // 1. compilerOptions.paths preserves entries & key order, and is frozen.
    const opts = program.getCompilerOptions();
    expect(Object.keys(opts.paths ?? {})).toEqual(['@z/*', '@a/*']);
    expect(opts.paths?.['@a/*']).toEqual(['./a/*']);
    expect(Object.isFrozen(opts)).toBe(true);
    expect(Object.isFrozen(opts.paths)).toBe(true);
    expect(Object.isFrozen(opts.paths?.['@a/*'])).toBe(true);
    expect(Object.isFrozen(program.getRootFileNames())).toBe(true);
    expect(Object.isFrozen(program.getSourceFiles())).toBe(true);

    // 2. ~x unary bitwise-not must translate operator & first token to TildeToken (not throw LastUnaryOperator).
    const nodes: ts.Node[] = [];
    const walk = (n: ts.Node) => {
      nodes.push(n);
      ts.forEachChild(n, walk);
    };
    walk(sf);
    const prefixUnary = nodes.find(ts.isPrefixUnaryExpression)!;
    expect(prefixUnary.operator).toBe(ts.SyntaxKind.TildeToken);
    expect(prefixUnary.getFirstToken(sf)?.kind).toBe(ts.SyntaxKind.TildeToken);

    // 3. tokenFlags & templateFlags mask out tsgo-only internal bits while keeping valid TS 6 bits.
    const singleStr = nodes.find(
      (n): n is ts.StringLiteral =>
        ts.isStringLiteral(n) && n.text === 'single-quoted',
    )!;
    const rawTokenFlags = (singleStr as unknown as { tokenFlags?: number })
      .tokenFlags;
    expect(rawTokenFlags).toBeTypeOf('number');
    expect(rawTokenFlags! & ~0xffff).toBe(0);

    const tplHead = nodes.find(ts.isTemplateHead)!;
    const rawTemplateFlags = (tplHead as unknown as { templateFlags?: number })
      .templateFlags;
    expect(rawTemplateFlags).toBeTypeOf('number');
    expect(rawTemplateFlags! & ~0x1c08).toBe(0);
    expect(rawTemplateFlags! & 0x1000).toBeTruthy(); // TokenFlags.HexEscape preserved

    // 4. #2708: getTypeArguments on plain interface & primitive returns [] without poisoning.
    const plainDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'plain',
    )!;
    const subDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'sub',
    )!;
    const plainType = checker.getTypeAtLocation(plainDecl);
    const subType = checker.getTypeAtLocation(subDecl);
    const strType = checker.getStringType();
    expect(checker.getTypeArguments(plainType as ts.TypeReference)).toEqual([]);
    expect(checker.getTypeArguments(strType as ts.TypeReference)).toEqual([]);

    // 5. Mutable-array methods return shallow copies so rules can sort/mutate them
    // without corrupting cached views, while readonly views remain frozen.
    const sortedProps = plainType
      .getProperties()
      .sort((a, b) => a.name.localeCompare(b.name));
    expect(sortedProps.map((s) => s.name)).toEqual(['a', 'z']);
    expect(plainType.getProperties().map((s) => s.name)).toEqual(['z', 'a']);
    const apparentProps = plainType.getApparentProperties();
    apparentProps.reverse();
    expect(plainType.getApparentProperties().map((s) => s.name)).toEqual([
      'z',
      'a',
    ]);
    const subBases = subType.getBaseTypes()!;
    subBases.pop();
    expect(subType.getBaseTypes()!.length).toBe(1);
    expect(Object.isFrozen(plainType.getCallSignatures())).toBe(true);
    expect(Object.isFrozen(plainType.getConstructSignatures())).toBe(true);

    // 5b. Tuple targets return their array base type, while instantiated tuple
    // references return an empty list without panicking.
    const emptyTupDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'emptyTup',
    )!;
    const emptyTupLitDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'emptyTupLit',
    )!;
    const pairTupDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'pairTup',
    )!;
    const emptyTupType = checker.getTypeAtLocation(
      emptyTupDecl,
    ) as ts.TypeReference;
    const emptyTupLitType = checker.getTypeAtLocation(
      emptyTupLitDecl.initializer!,
    ) as ts.TupleType;
    const pairTupType = checker.getTypeAtLocation(
      pairTupDecl,
    ) as ts.TypeReference;
    expect(
      checker
        .getBaseTypes(emptyTupType.target as ts.InterfaceType)
        .map((t) => checker.typeToString(t)),
    ).toEqual(['never[]']);
    expect(
      checker
        .getBaseTypes(emptyTupType as unknown as ts.InterfaceType)
        .map((t) => checker.typeToString(t)),
    ).toEqual(['never[]']);
    expect(
      checker.getBaseTypes(emptyTupLitType).map((t) => checker.typeToString(t)),
    ).toEqual(['never[]']);
    expect(checker.typeToString(checker.getBooleanType())).toBe('boolean');
    expect(
      checker.getBaseTypes(pairTupType.target as ts.InterfaceType).length,
    ).toBe(1);
    expect(
      checker.getBaseTypes(pairTupType as unknown as ts.InterfaceType),
    ).toEqual([]);

    // 5c. Compiler-generated synthetic default aliases resolve via getAliasedSymbol.
    const cjsModDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'cjsMod',
    )!;
    const jsonModDecl = nodes.find(
      (n): n is ts.VariableDeclaration =>
        ts.isVariableDeclaration(n) &&
        ts.isIdentifier(n.name) &&
        n.name.text === 'jsonMod',
    )!;
    const cjsDefault = checker.getPropertyOfType(
      checker.getTypeAtLocation(cjsModDecl),
      'default',
    )!;
    const jsonDefault = checker.getPropertyOfType(
      checker.getTypeAtLocation(jsonModDecl),
      'default',
    )!;
    expect(checker.getAliasedSymbol(cjsDefault).name).toBe('marker');
    expect(checker.getAliasedSymbol(jsonDefault).name).toBe('export=');
    expect(() => checker.getImmediateAliasedSymbol(cjsDefault)).toThrow();

    // 5d. Uppercase NODE_MODULES directory does not gain an impliedNodeFormat.
    expect(
      (
        program.getSourceFile(upperNMFile) as unknown as {
          impliedNodeFormat?: number;
        }
      )?.impliedNodeFormat,
    ).toBeUndefined();
    expect(
      (
        program.getSourceFile(lowerNMFile) as unknown as {
          impliedNodeFormat?: number;
        }
      )?.impliedNodeFormat,
    ).toBe(ts.ModuleKind.CommonJS);

    // 6. Print ops with enclosing = null (and getResolvedSignature with null candidatesOutArray).
    const plainSym = checker.getSymbolAtLocation(plainDecl.name)!;
    const plainDocs = plainSym.getDocumentationComment(checker);
    const plainTags = plainSym.getJsDocTags(checker);
    expect(plainDocs.length).toBeGreaterThan(0);
    expect(plainTags.length).toBeGreaterThan(0);
    expect(Object.isFrozen(plainDocs)).toBe(true);
    expect(Object.isFrozen(plainDocs[0])).toBe(true);
    expect(Object.isFrozen(plainTags)).toBe(true);
    expect(Object.isFrozen(plainTags[0])).toBe(true);
    expect(Object.isFrozen(plainTags[0].text)).toBe(true);
    const fnDecl = nodes.find(ts.isFunctionDeclaration)!;
    const fnSig = checker.getSignatureFromDeclaration(fnDecl)!;
    const callExpr = nodes.find(ts.isCallExpression)!;
    expect(
      checker.typeToString(
        plainType,
        null as unknown as ts.Node,
        ts.TypeFormatFlags.NoTruncation,
      ),
    ).toBe('IPlain');
    expect(
      checker.symbolToString(
        plainSym,
        null as unknown as ts.Node,
        ts.SymbolFlags.Value,
        ts.SymbolFormatFlags.AllowAnyNodeKind,
      ),
    ).toBe('plain');
    expect(
      checker.signatureToString(
        fnSig,
        null as unknown as ts.Node,
        ts.TypeFormatFlags.None,
        ts.SignatureKind.Call,
      ),
    ).toContain('number');
    expect(
      checker.typeToTypeNode(
        plainType,
        null as unknown as ts.Node,
        ts.NodeBuilderFlags.None,
      ),
    ).toBeDefined();
    expect(
      checker.getResolvedSignature(
        callExpr,
        null as unknown as ts.Signature[],
        1,
      ),
    ).toBeDefined();

    // 7. Off-contract null/invalid args match TS 6 without crashing or poisoning.
    expect(
      plainSym.getDocumentationComment(null as unknown as ts.TypeChecker)
        .length,
    ).toBeGreaterThan(0);
    expect(
      plainSym.getJsDocTags(null as unknown as ts.TypeChecker).length,
    ).toBeGreaterThan(0);
    expect(
      checker.getSignaturesOfType(plainType, 99 as ts.SignatureKind),
    ).toEqual([]);
    const strNumIndex = checker.getIndexInfoOfType(
      strType,
      99 as ts.IndexKind,
    )!;
    expect(checker.typeToString(strNumIndex.type)).toBe('string');
    expect(
      checker.getPropertyOfType(plainType, 0 as unknown as string),
    ).toBeUndefined();
    expect(
      program.getSourceFile(undefined as unknown as string),
    ).toBeUndefined();
    expect(
      checker.resolveName(
        'plain',
        plainDecl,
        0xffffffff as ts.SymbolFlags,
        1 as unknown as boolean,
      ),
    ).toBeDefined();
    expect(
      checker.typePredicateToString(
        { kind: 2, parameterName: null } as unknown as ts.TypePredicate,
        null as unknown as ts.Node,
      ),
    ).toBeTypeOf('string');
    expect(
      checker.typePredicateToString(
        { kind: 99, type: strType } as unknown as ts.TypePredicate,
        null as unknown as ts.Node,
      ),
    ).toBe('this is string');

    // 8. Off-contract throwing calls (non-alias, negative index, fromTypeNode(sf)) throw catchably without poisoning.
    expect(() => checker.getAliasedSymbol(plainSym)).toThrow();
    expect(() => checker.getImmediateAliasedSymbol(plainSym)).toThrow();
    expect(() => fnSig.getTypeParameterAtPosition(-1)).toThrow(TypeError);
    expect(() =>
      client!.checker.getContextualTypeForArgumentAtIndex(callExpr, -1),
    ).toThrow(TypeError);
    expect(() =>
      checker.getTypeFromTypeNode(sf as unknown as ts.TypeNode),
    ).toThrow();

    // Session remains healthy after every off-contract call above.
    expect(checker.typeToString(checker.getTypeAtLocation(plainDecl))).toBe(
      'IPlain',
    );

    // 9. Fatal TypeServiceClosedError is deduplicated to at most one ruleErrors entry per rule,
    // while still reporting independently for each distinct failing rule.
    handle.close();
    const makeFailingRule = () => ({
      create(context: any) {
        return {
          Identifier(node: ESTreeNode) {
            context.sourceCode.parserServices.getTypeAtLocation(node);
          },
        };
      },
    });
    const lintRes = lintFile(
      {
        filePath: file,
        frame: Buffer.from(encoded.frame, 'base64'),
        rules: {
          'custom/closed-a': { options: [] },
          'custom/closed-b': { options: [] },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      {
        rules: new Map([
          ['custom/closed-a', makeFailingRule()],
          ['custom/closed-b', makeFailingRule()],
        ]),
      } as any,
      () => services as any,
    );
    expect(lintRes.ruleErrors).toHaveLength(2);
    expect(lintRes.ruleErrors?.map((e) => e.rule).sort()).toEqual([
      'custom/closed-a',
      'custom/closed-b',
    ]);

    // 10. Closed client enforces ensure() even on early-return/validation paths.
    client.close();
    expect(() =>
      checker.resolveName(0 as unknown as string, undefined, 0, false),
    ).toThrow('closed');
    expect(() => program.getSourceFile(undefined as unknown as string)).toThrow(
      'closed',
    );
    expect(() => fnSig.getTypeParameterAtPosition(-1)).toThrow('closed');
    expect(() =>
      checker.typePredicateToString({
        kind: 99,
      } as unknown as ts.TypePredicate),
    ).toThrow('closed');
  } finally {
    client?.close();
    await host.close();
    await cleanupTempDir(directory);
  }
});

test('TS 6 compiler APIs (isNullableType, getNonOptionalType, symbol.parent, node.symbol, sourceFileToPackageName, hasNoDefaultLib) match TypeScript', async () => {
  const dir = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.ts6-apis-'),
  );
  const file = resolve(dir, 'input.ts');
  const scriptFile = resolve(dir, 'script.ts');
  const depFile = resolve(dir, 'dep.ts');
  const jsDocFile = resolve(dir, 'jsdoc.js');
  const config = resolve(dir, 'tsconfig.json');
  const looseConfig = resolve(dir, 'tsconfig.loose.json');

  const tsCode = [
    '/// <reference no-default-lib="true"/>',
    'import DefaultEffector, { createStore as aliasedStore } from "effector";',
    'import * as depNs from "./dep";',
    'import { DepClass } from "./dep";',
    'export { aliasedStore };',
    'export default 42;',
    'export const expConst = 1;',
    'const localConst = 2;',
    'export type TStr = string;',
    'export type TNull = null;',
    'export type TUndef = undefined;',
    'export type TVoid = void;',
    'export type TNever = never;',
    'export type TAny = any;',
    'export type TUnknown = unknown;',
    'export type TStrNull = string | null;',
    'export type TStrUndef = string | undefined;',
    'export type TStrBoth = string | null | undefined;',
    'export interface ChainBox { req: { leaf: number }; nullableReq: { leaf: number } | null; opt?: { leaf: number }; }',
    'export function fn<T, U extends string | null>(b: ChainBox | undefined, t: T, u: U, optParam?: number) {',
    '  const reqLeaf = b?.req.leaf;',
    '  const nullableReqLeaf = b?.nullableReq.leaf;',
    '  const optLeaf = b?.opt?.leaf;',
    '  const sum = 1 + 2;',
    '  const inner = 1;',
    '  return { reqLeaf, nullableReqLeaf, optLeaf, sum, inner, t, u, optParam };',
    '}',
    'export class Cls<C> {',
    '  prop = 1;',
    '  static sProp = 2;',
    '  constructor(public paramProp: number) {}',
    '  method(x: number) { return x; }',
    '  get getter() { return 1; }',
    '  set getter(v: number) {}',
    '}',
    'export interface Iface<I> {',
    '  m(): void;',
    '  p?: number;',
    '  (x: number): string;',
    '  new (): Iface<I>;',
    '  [k: string]: unknown;',
    '}',
    'export enum En { A = 1, B }',
    'export namespace Ns {',
    '  export interface Inner { flag: boolean; }',
    '  export const nsVal = 1;',
    '}',
    'export type Mapped<M> = { [K in keyof M]: M[K] };',
    'export type LiteralObj = { x: number };',
    'export interface MergedIface { a: number; }',
    'export interface MergedIface { b: string; }',
    'export function MergedFn() {}',
    'export namespace MergedFn { export const extra = 1; }',
    'export type UnionShared = { shared: number; onlyA: 1 } | { shared: string; onlyB: 2 };',
    'export declare const unionSharedVal: UnionShared;',
    'export type GenericBox<T> = { item: T };',
    'export const genericBoxVal: GenericBox<number> = { item: 1 };',
    'export const objLit = { k: 1, localConst, m() {} };',
    'export const arrow = (p: number) => p;',
    'export const fnExpr = function named(p: number) { return p; };',
    'export const clsExpr = class NamedCls { f = 1; };',
    'export const { a: destructured } = { a: 1 };',
    'export const keepImports = [DefaultEffector, depNs, DepClass];',
  ].join('\n');

  const expandoFile = resolve(dir, 'expando.ts');
  writeFileSync(
    expandoFile,
    'export function expandoFn() {}\nexpandoFn.tag = 1;\nexpandoFn["extra"] = 2;\n',
  );

  const defineFile = resolve(dir, 'define.js');
  writeFileSync(
    defineFile,
    [
      'function Factory() {}',
      'Object.defineProperty(Factory, "answer", { value: 42 });',
      'function helper(target) {',
      '  Object.defineProperty(target, "ignored", { value: 1 });',
      '}',
      'class Box { constructor() { this.inst = 1; } }',
      'exports.exportedProp = 1;',
      'exports["bracketProp"] = 2;',
      '',
    ].join('\n'),
  );

  const bracketExportFile = resolve(dir, 'cjs-bracket.js');
  writeFileSync(
    bracketExportFile,
    'function BracketTarget() {}\nmodule["exports"] = BracketTarget;\n',
  );

  const callsFile = resolve(dir, 'calls.ts');
  writeFileSync(
    callsFile,
    [
      'function f() { return 1; }',
      'const box = { v: 1 };',
      ...Array.from({ length: 100 }, () => 'f();'),
      'let x = box.v;',
      'x = 2;',
      'export { x };',
      '',
    ].join('\n'),
  );

  // Nested duplicate package install: pkg-a -> (pkg-b, pkg-shared), pkg-c -> (second physical pkg-shared).
  const pkgFiles: Record<string, string> = {
    'node_modules/pkg-a/package.json': JSON.stringify({
      name: 'pkg-a',
      version: '1.0.0',
      types: 'index.d.ts',
    }),
    'node_modules/pkg-a/index.d.ts':
      'import { b } from "pkg-b";\nimport { s } from "pkg-shared";\nexport declare const a: [typeof b, typeof s];\n',
    'node_modules/pkg-b/package.json': JSON.stringify({
      name: 'pkg-b',
      version: '1.0.0',
      types: 'index.d.ts',
    }),
    'node_modules/pkg-b/index.d.ts': 'export declare const b: number;\n',
    'node_modules/pkg-a/node_modules/pkg-shared/package.json': JSON.stringify({
      name: 'pkg-shared',
      version: '1.0.0',
      types: 'index.d.ts',
    }),
    'node_modules/pkg-a/node_modules/pkg-shared/index.d.ts':
      'export declare const s: string;\n',
    'node_modules/pkg-c/package.json': JSON.stringify({
      name: 'pkg-c',
      version: '1.0.0',
      types: 'index.d.ts',
    }),
    'node_modules/pkg-c/index.d.ts':
      'import { s } from "pkg-shared";\nexport declare const c: typeof s;\n',
    'node_modules/pkg-c/node_modules/pkg-shared/package.json': JSON.stringify({
      name: 'pkg-shared',
      version: '1.0.0',
      types: 'index.d.ts',
    }),
    'node_modules/pkg-c/node_modules/pkg-shared/index.d.ts':
      'export declare const s: string;\n',
  };
  for (const [relPath, content] of Object.entries(pkgFiles)) {
    const absPath = resolve(dir, relPath);
    mkdirSync(resolve(absPath, '..'), { recursive: true });
    writeFileSync(absPath, content);
  }
  const nestedPkgEntryFile = resolve(dir, 'nested-pkgs.ts');
  writeFileSync(
    nestedPkgEntryFile,
    'import { a } from "pkg-a";\nimport { c } from "pkg-c";\nexport const pkgTuple = [a, c];\n',
  );

  const jsCode = [
    '/** @typedef {{ prop: number }} JsTypedef */',
    '/**',
    ' * @typedef {Object} ObjTypedef',
    ' * @property {string} label',
    ' */',
    '/**',
    ' * @typedef {Object[]} ArrTypedef',
    ' * @property {number} x',
    ' */',
    '/** @callback JsCallback',
    ' * @param {string} arg',
    ' * @returns {void}',
    ' */',
    '/**',
    ' * @returns {{ ok: boolean }}',
    ' */',
    'export function retDoc(/** doc */ a) { return { ok: Boolean(a) }; }',
    'export const jsVal = 1;',
  ].join('\n');

  writeFileSync(file, tsCode + '\n');
  writeFileSync(scriptFile, 'const onlyScript = 1;\n');
  writeFileSync(
    depFile,
    'export class DepClass { depMethod() { return 1; } }\n',
  );
  writeFileSync(jsDocFile, jsCode + '\n');
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: {
        strict: true,
        allowJs: true,
        checkJs: true,
        target: 'esnext',
        module: 'esnext',
        moduleResolution: 'bundler',
        lib: ['es2022'],
        types: [],
        skipLibCheck: true,
      },
      files: [
        'input.ts',
        'script.ts',
        'dep.ts',
        'jsdoc.js',
        'expando.ts',
        'define.js',
        'cjs-bracket.js',
        'calls.ts',
        'nested-pkgs.ts',
      ],
    }),
  );
  writeFileSync(
    looseConfig,
    JSON.stringify({
      compilerOptions: {
        strictNullChecks: false,
        target: 'esnext',
        module: 'esnext',
        moduleResolution: 'bundler',
        lib: ['es2022'],
        types: [],
        skipLibCheck: true,
      },
      files: ['input.ts'],
    }),
  );

  const host = harness.createHost();
  let closeOwner: (() => void) | undefined;
  let closeLoose: (() => void) | undefined;
  let closeSyntaxOnly: (() => void) | undefined;
  let closeZeroBudget: (() => void) | undefined;
  let declarationSymbolQueries = 0;
  try {
    const descriptor = host.request({ method: 'init', config });
    let depSyntaxReads = 0;
    const depFileLower = depFile.replaceAll('\\', '/').toLowerCase();
    const trackingSource: typeof host.source = (scope, requested, metaOnly) => {
      if (
        requested.replaceAll('\\', '/').toLowerCase() === depFileLower &&
        !metaOnly
      ) {
        depSyntaxReads++;
      }
      return host.source(scope, requested, metaOnly);
    };
    const owner = new TypeServiceClient(
      enums,
      descriptor,
      (query) => {
        if (query.op === 'declarationSymbol') declarationSymbolQueries++;
        return Buffer.from(host.request({ method: 'query', query }), 'base64');
      },
      trackingSource,
      { maxFactsBytes: 1 << 18 },
    );
    closeOwner = () => owner.close();

    const parsed = ts.getParsedCommandLineOfConfigFile(
      config,
      {},
      { ...ts.sys, onUnRecoverableConfigFileDiagnostic() {} },
    )!;
    const reference = ts.createProgram(parsed.fileNames, parsed.options);

    const exercise = (p: ts.Program) => {
      const c = p.getTypeChecker() as ts.TypeChecker & {
        isNullableType(t: ts.Type): boolean;
        getNonOptionalType(t: ts.Type): ts.Type;
      };
      const src = p.getSourceFile(file)!;
      const scriptSrc = p.getSourceFile(scriptFile)!;
      const jsSrc = p.getSourceFile(jsDocFile)!;

      const aliases = [
        'TStr',
        'TNull',
        'TUndef',
        'TVoid',
        'TNever',
        'TAny',
        'TUnknown',
        'TStrNull',
        'TStrUndef',
        'TStrBoth',
      ];
      const findDecl = (sf: ts.SourceFile, name: string) =>
        sf.statements.find((st) => {
          const decl = ts.isVariableStatement(st)
            ? st.declarationList.declarations[0]
            : (st as ts.DeclarationStatement);
          const n = ts.getNameOfDeclaration(decl);
          return n && ts.isIdentifier(n) && n.text === name;
        })!;

      const nullability = aliases.map((name) => {
        const t = c.getTypeAtLocation(findDecl(src, name)) as ts.Type & {
          isNullableType(): boolean;
          getNonOptionalType(): ts.Type;
        };
        return [
          name,
          t.isNullableType(),
          c.isNullableType(t),
          c.typeToString(t.getNonOptionalType()),
          c.typeToString(c.getNonOptionalType(t)),
        ];
      });

      const fnDecl = findDecl(src, 'fn') as ts.FunctionDeclaration;
      const paramNullability = fnDecl.parameters.map((param) => {
        const t = c.getTypeAtLocation(param) as ts.Type & {
          isNullableType(): boolean;
          getNonOptionalType(): ts.Type;
        };
        return [
          (param.name as ts.Identifier).text,
          t.isNullableType(),
          c.typeToString(t.getNonOptionalType()),
        ];
      });

      type TypeWithTS6Methods = ts.Type & {
        isNullableType(): boolean;
        getNonOptionalType(): TypeWithTS6Methods;
      };
      type SymbolWithParent = ts.Symbol & {
        parent?: SymbolWithParent;
      };
      const chainResults: [string, boolean, string, boolean, boolean][] = [];
      const walkChain = (node: ts.Node) => {
        if (ts.isPropertyAccessExpression(node)) {
          const t = c.getTypeAtLocation(node) as TypeWithTS6Methods;
          const nonOpt = t.getNonOptionalType();
          chainResults.push([
            node.name.text,
            t.isNullableType(),
            c.typeToString(nonOpt),
            nonOpt !== t,
            nonOpt.isNullableType(),
          ]);
        }
        ts.forEachChild(node, walkChain);
      };
      walkChain(fnDecl.body!);

      const symbolWithParent = (sym: ts.Symbol | undefined) => {
        const s = sym as SymbolWithParent | undefined;
        return s
          ? [s.name, s.parent?.name ?? null, s.parent?.parent?.name ?? null]
          : null;
      };

      const clsDecl = findDecl(src, 'Cls') as ts.ClassDeclaration;
      const ifaceDecl = findDecl(src, 'Iface') as ts.InterfaceDeclaration;
      const enumDecl = findDecl(src, 'En') as ts.EnumDeclaration;
      const nsDecl = findDecl(src, 'Ns') as ts.ModuleDeclaration;
      const nsBody = nsDecl.body as ts.ModuleBlock;
      const innerIface = nsBody.statements[0] as ts.InterfaceDeclaration;
      const boxVar = (findDecl(src, 'genericBoxVal') as ts.VariableStatement)
        .declarationList.declarations[0];
      const boxItemProp = c.getTypeAtLocation(boxVar).getProperty('item');
      const unionSharedVar = (
        findDecl(src, 'unionSharedVal') as ts.VariableStatement
      ).declarationList.declarations[0];
      const unionSharedProp = c
        .getTypeAtLocation(unionSharedVar)
        .getProperty('shared');
      const mergedIfaceSym = c.getSymbolAtLocation(
        (findDecl(src, 'MergedIface') as ts.InterfaceDeclaration).name,
      );
      const mergedFnSym = c.getSymbolAtLocation(
        (findDecl(src, 'MergedFn') as ts.FunctionDeclaration).name!,
      );
      const clsProtoSym = c
        .getSymbolAtLocation(clsDecl.name!)
        ?.exports?.get('prototype' as ts.__String);

      const parents = {
        cls: symbolWithParent(c.getSymbolAtLocation(clsDecl.name!)),
        clsProto: symbolWithParent(clsProtoSym),
        clsMembers: clsDecl.members.map((m) =>
          symbolWithParent((m as ts.Node & { symbol?: ts.Symbol }).symbol),
        ),
        ifaceMembers: ifaceDecl.members.map((m) =>
          symbolWithParent((m as ts.Node & { symbol?: ts.Symbol }).symbol),
        ),
        enumMembers: enumDecl.members.map((m) =>
          symbolWithParent((m as ts.Node & { symbol?: ts.Symbol }).symbol),
        ),
        nsInner: symbolWithParent(c.getSymbolAtLocation(innerIface.name)),
        nsInnerProp: symbolWithParent(
          (innerIface.members[0] as ts.Node & { symbol?: ts.Symbol }).symbol,
        ),
        localConst: symbolWithParent(
          c.getSymbolAtLocation(
            (findDecl(src, 'localConst') as ts.VariableStatement)
              .declarationList.declarations[0].name,
          ),
        ),
        boxItemProp: symbolWithParent(boxItemProp),
        unionSharedProp: symbolWithParent(unionSharedProp),
        mergedIface: symbolWithParent(mergedIfaceSym),
        mergedIfaceB: symbolWithParent(
          mergedIfaceSym?.members?.get('b' as ts.__String),
        ),
        mergedFnExtra: symbolWithParent(
          mergedFnSym?.exports?.get('extra' as ts.__String),
        ),
      };

      // Walk all nodes in input.ts, script.ts, and jsdoc.js and record node.symbol names
      const collectNodeSymbols = (sf: ts.SourceFile, includeJsDoc = false) => {
        const entries: [string, string | null][] = [];
        const visit = (node: ts.Node) => {
          const sym = (node as ts.Node & { symbol?: ts.Symbol }).symbol;
          if (sym) {
            entries.push([ts.SyntaxKind[node.kind], sym.name]);
          }
          if (includeJsDoc) {
            const docs = (node as ts.Node & { jsDoc?: readonly ts.Node[] })
              .jsDoc;
            if (docs) {
              for (const doc of docs) visit(doc);
            }
          }
          ts.forEachChild(node, visit);
        };
        visit(sf);
        return entries;
      };

      // Program.sourceFileToPackageName ReadonlyMap parity (exact size, nested duplicate installs, and insertion order)
      const pkgMap = (
        p as ts.Program & {
          sourceFileToPackageName: ReadonlyMap<string, string>;
        }
      ).sourceFileToPackageName;
      const pkgEntries = [...pkgMap.entries()];
      const pkgKeys = [...pkgMap.keys()];
      const pkgValues = [...pkgMap.values()];
      const forEachEntries: [string, string][] = [];
      const marker = { tag: 'ctx' };
      pkgMap.forEach(function (
        this: typeof marker,
        value: string,
        key: string,
        mapRef: ReadonlyMap<string, string>,
      ) {
        expect(this).toBe(marker);
        expect(mapRef).toBe(pkgMap);
        forEachEntries.push([key, value]);
      }, marker);
      const effectorPath = pkgEntries.find(([, v]) =>
        v.startsWith('effector'),
      )?.[0];
      const nestedSharedPath = pkgEntries.find(([k]) =>
        k.includes('/pkg-c/node_modules/pkg-shared/'),
      )?.[0];

      // Expando & defineProperty / CJS assignment symbol placement and reflection parity
      const expandoSrc = p.getSourceFile(expandoFile)!;
      const defineSrc = p.getSourceFile(defineFile)!;
      const bracketExportSrc = p.getSourceFile(bracketExportFile)!;
      const describeAssignment = (stmt: ts.Statement) => {
        const bin = (stmt as ts.ExpressionStatement)
          .expression as ts.BinaryExpression & { symbol?: ts.Symbol };
        const left = bin.left as ts.Expression & { symbol?: ts.Symbol };
        return {
          leftSym: left.symbol?.name ?? null,
          leftIn: 'symbol' in left,
          leftHasOwn: Object.hasOwn(left, 'symbol'),
          leftFirstDeclKind: left.symbol?.declarations?.[0]
            ? ts.SyntaxKind[left.symbol.declarations[0].kind]
            : null,
          binSym: bin.symbol?.name ?? null,
          binIn: 'symbol' in bin,
          binHasOwn: Object.hasOwn(bin, 'symbol'),
          binFirstDeclKind: bin.symbol?.declarations?.[0]
            ? ts.SyntaxKind[bin.symbol.declarations[0].kind]
            : null,
        };
      };
      const defineCall = (defineSrc.statements[1] as ts.ExpressionStatement)
        .expression as ts.CallExpression & { symbol?: ts.Symbol };
      const helperFn = defineSrc.statements[2] as ts.FunctionDeclaration;
      const unboundDefineCall = (
        helperFn.body!.statements[0] as ts.ExpressionStatement
      ).expression as ts.CallExpression & { symbol?: ts.Symbol };
      const boxCls = defineSrc.statements[3] as ts.ClassDeclaration;
      const boxCtor = boxCls.members[0] as ts.ConstructorDeclaration;
      const thisAssignStmt = boxCtor.body!.statements[0];

      return {
        hasNoDefaultLib: src.hasNoDefaultLib,
        nullability,
        paramNullability,
        chainResults,
        parents,
        tsNodeSymbols: collectNodeSymbols(src),
        scriptNodeSymbols: collectNodeSymbols(scriptSrc),
        jsDocNodeSymbols: collectNodeSymbols(jsSrc, true),
        assignments: {
          expandoProp: describeAssignment(expandoSrc.statements[1]),
          expandoElem: describeAssignment(expandoSrc.statements[2]),
          cjsProp: describeAssignment(defineSrc.statements[4]),
          cjsElem: describeAssignment(defineSrc.statements[5]),
          cjsBracketModuleExports: describeAssignment(
            bracketExportSrc.statements[1],
          ),
          thisProp: describeAssignment(thisAssignStmt),
          defineBound: {
            name: defineCall.symbol?.name ?? null,
            hasIn: 'symbol' in defineCall,
            hasOwn: Object.hasOwn(defineCall, 'symbol'),
            firstDeclKind: defineCall.symbol?.declarations?.[0]
              ? ts.SyntaxKind[defineCall.symbol.declarations[0].kind]
              : null,
          },
          defineUnbound: {
            name: unboundDefineCall.symbol?.name ?? null,
            hasIn: 'symbol' in unboundDefineCall,
            hasOwn: Object.hasOwn(unboundDefineCall, 'symbol'),
          },
        },
        nonDeclSymbols: [
          (clsDecl.name as ts.Node & { symbol?: ts.Symbol }).symbol ?? null,
          (fnDecl.body as ts.Node & { symbol?: ts.Symbol }).symbol ?? null,
        ],
        pkg: {
          size: pkgMap.size,
          hasEffector: effectorPath ? pkgMap.has(effectorPath) : false,
          getEffector: effectorPath ? pkgMap.get(effectorPath) : undefined,
          hasNestedShared: nestedSharedPath
            ? pkgMap.has(nestedSharedPath)
            : false,
          getNestedShared: nestedSharedPath
            ? pkgMap.get(nestedSharedPath)
            : undefined,
          hasInput: pkgMap.has((src as ts.SourceFile & { path: string }).path),
          entries: pkgEntries,
          keys: pkgKeys,
          values: pkgValues,
          forEachEntries,
          iterEntries: [...pkgMap],
        },
      };
    };

    const actualProgram = owner.program as unknown as ts.Program;
    const actualResult = exercise(actualProgram);
    const referenceResult = exercise(reference);
    expect(actualResult).toEqual(referenceResult);
    expect(actualResult.pkg.hasNestedShared).toBe(true);
    expect(actualResult.pkg.values.slice(-5)).toEqual([
      'pkg-a/index.d.ts',
      'pkg-b/index.d.ts',
      'pkg-shared/index.d.ts',
      'pkg-c/index.d.ts',
      'pkg-shared/index.d.ts',
    ]);
    expect(actualResult.assignments.expandoProp.leftSym).toBe('tag');
    expect(actualResult.assignments.expandoProp.binSym).toBeNull();
    expect(actualResult.assignments.expandoProp.leftFirstDeclKind).toBe(
      'PropertyAccessExpression',
    );
    expect(actualResult.assignments.expandoElem.leftSym).toBe('extra');
    expect(actualResult.assignments.expandoElem.leftFirstDeclKind).toBe(
      'ElementAccessExpression',
    );
    expect(actualResult.assignments.cjsBracketModuleExports.binSym).toBe(
      'export=',
    );
    expect(actualResult.assignments.defineBound).toEqual({
      name: 'answer',
      hasIn: true,
      hasOwn: true,
      firstDeclKind: 'CallExpression',
    });
    expect(actualResult.assignments.defineUnbound).toEqual({
      name: null,
      hasIn: true,
      hasOwn: true,
    });

    // Reading `.symbol` and checking `'symbol' in` / `Object.hasOwn` on 100 ordinary calls,
    // property reads, and identifier assignments must perform 0 declarationSymbol RPCs.
    const callsSrc = owner.program.getSourceFile(callsFile) as ts.SourceFile;
    const beforeOrdinaryCallQueries = declarationSymbolQueries;
    let ordinaryCallsSeen = 0;
    const walkCalls = (node: ts.Node) => {
      if (
        ts.isCallExpression(node) ||
        ts.isPropertyAccessExpression(node) ||
        ts.isBinaryExpression(node)
      ) {
        if (ts.isCallExpression(node)) ordinaryCallsSeen++;
        expect((node as ts.Node & { symbol?: unknown }).symbol).toBeUndefined();
        expect('symbol' in node).toBe(true);
        expect(Object.hasOwn(node, 'symbol')).toBe(true);
      }
      ts.forEachChild(node, walkCalls);
    };
    walkCalls(callsSrc);
    expect(ordinaryCallsSeen).toBe(100);
    expect(declarationSymbolQueries).toBe(beforeOrdinaryCallQueries);

    // `'symbol' in node` reflects own symbol fields without triggering RPCs on ordinary expressions.
    const actualSrc = owner.program.getSourceFile(file) as ts.SourceFile;
    const actualCls = actualSrc.statements.find(ts.isClassDeclaration)!;
    const actualFn = actualSrc.statements.find(
      (st): st is ts.FunctionDeclaration =>
        ts.isFunctionDeclaration(st) && st.name?.text === 'fn',
    )!;
    const sumStmt = actualFn.body!.statements[3] as ts.VariableStatement;
    const sumBin = sumStmt.declarationList.declarations[0]
      .initializer as ts.BinaryExpression & { symbol?: unknown };
    expect('symbol' in actualSrc).toBe(true);
    expect('symbol' in actualCls).toBe(true);
    expect('symbol' in actualCls.name!).toBe(false);
    expect('symbol' in sumBin).toBe(true);
    expect(Object.hasOwn(sumBin, 'symbol')).toBe(true);
    const beforeSpreadQueries = declarationSymbolQueries;
    expect({ ...sumBin }).toBeDefined();
    expect(sumBin.symbol).toBeUndefined();
    expect(declarationSymbolQueries).toBe(beforeSpreadQueries);

    // Ephemeral tokens and synthetic generated type nodes must not expose `'symbol'` or query Go.
    const firstTok = actualCls.getFirstToken() as ts.Node & {
      symbol?: unknown;
    };
    const beforeAuxQueries = declarationSymbolQueries;
    expect('symbol' in firstTok).toBe(false);
    expect(firstTok.symbol).toBeUndefined();
    const generatedNode = owner.checker.typeToTypeNode(
      owner.checker.getTypeAtLocation(
        actualSrc.statements.find(
          (st) =>
            ts.isTypeAliasDeclaration(st) && st.name.text === 'LiteralObj',
        )!,
      )!,
    ) as ts.TypeLiteralNode & { symbol?: unknown };
    expect('symbol' in generatedNode).toBe(false);
    expect(generatedNode.symbol).toBeUndefined();
    expect(declarationSymbolQueries).toBe(beforeAuxQueries);

    // Zero-budget client (`maxFactsBytes: 0`) must send `skipRecords: true` on `declarationSymbol`.
    const zeroBudgetSkipRecords: boolean[] = [];
    const zeroBudgetOwner = new TypeServiceClient(
      enums,
      descriptor,
      (query) => {
        if (query.op === 'declarationSymbol') {
          zeroBudgetSkipRecords.push(Boolean(query.skipRecords));
        }
        return Buffer.from(host.request({ method: 'query', query }), 'base64');
      },
      host.source,
      { maxFactsBytes: 0 },
    );
    closeZeroBudget = () => zeroBudgetOwner.close();
    const zeroCls = (
      zeroBudgetOwner.program.getSourceFile(file) as ts.SourceFile
    ).statements.find(ts.isClassDeclaration) as ts.ClassDeclaration & {
      symbol?: { name: string };
    };
    expect(zeroCls.symbol?.name).toBe('Cls');
    expect(zeroBudgetSkipRecords).toEqual([true]);

    // Reading node.symbol on an uncached dependency file declaration must NOT parse the dependency file.
    const depImport = actualSrc.statements.find(
      (st): st is ts.ImportDeclaration =>
        ts.isImportDeclaration(st) &&
        ts.isStringLiteral(st.moduleSpecifier) &&
        st.moduleSpecifier.text === './dep' &&
        st.importClause?.namedBindings !== undefined &&
        ts.isNamedImports(st.importClause.namedBindings),
    )!;
    const depSpec = (depImport.importClause!.namedBindings as ts.NamedImports)
      .elements[0];
    const depAlias = owner.checker.getSymbolAtLocation(depSpec.name)!;
    const depSym = owner.checker.getAliasedSymbol(depAlias)!;
    const depDecl = depSym.declarations![0] as ts.ClassDeclaration & {
      symbol?: { name: string; parent?: { name: string } };
    };
    depSyntaxReads = 0;
    expect(depDecl.symbol?.name).toBe('DepClass');
    expect(depDecl.symbol?.parent).toBeDefined();
    expect(depSyntaxReads).toBe(0);

    // syntaxOnly mode: node.symbol must be undefined without sending semantic queries.
    const syntaxOnlyDescriptor: TypeServiceDescriptor = {
      ...descriptor,
      syntaxOnly: true,
    };
    const syntaxOnlyOwner = new TypeServiceClient(
      enums,
      syntaxOnlyDescriptor,
      () => {
        throw new Error('unexpected semantic query in syntaxOnly mode');
      },
      host.source,
      { maxFactsBytes: 1 << 18 },
    );
    closeSyntaxOnly = () => syntaxOnlyOwner.close();
    const syntaxSrc = syntaxOnlyOwner.program.getSourceFile(
      file,
    ) as ts.SourceFile & { symbol?: unknown };
    expect('symbol' in syntaxSrc).toBe(false);
    expect(syntaxSrc.symbol).toBeUndefined();
    const syntaxCls = syntaxSrc.statements.find(ts.isClassDeclaration) as
      (ts.ClassDeclaration & { symbol?: unknown }) | undefined;
    expect('symbol' in syntaxCls!).toBe(false);
    expect(syntaxCls?.symbol).toBeUndefined();
    // Empty sourceFileToPackageName in syntaxOnly mode still throws TypeError on invalid forEach callback.
    expect(() =>
      syntaxOnlyOwner.program.sourceFileToPackageName.forEach(null as any),
    ).toThrow(TypeError);

    // sourceFileToPackageName is a frozen ReadonlyMap with Map reflection and post-close iterator guards.
    const pkgMap = owner.program.sourceFileToPackageName;
    expect(Object.isFrozen(pkgMap)).toBe(true);
    expect(Object.prototype.toString.call(pkgMap)).toBe('[object Map]');
    expect(Object.keys(pkgMap)).toEqual([]);
    expect(pkgMap[Symbol.iterator]).toBe(pkgMap.entries);
    expect(pkgMap.size).toBeGreaterThan(0);
    // Non-matching fileName (different case from canonical path on case-insensitive FS) returns undefined when distinct.
    const firstPkgPath = [...pkgMap.keys()][0]!;
    const matchingSource = descriptor.sources.find(
      (s: { path: string; fileName: string }) => s.path === firstPkgPath,
    );
    if (matchingSource && matchingSource.fileName !== matchingSource.path) {
      expect(pkgMap.has(matchingSource.fileName)).toBe(false);
      expect(pkgMap.get(matchingSource.fileName)).toBeUndefined();
    }

    // Grab an iterator before close() to verify `.next()` throws after close().
    const preCloseIter = pkgMap.entries();
    const preCloseKeys = pkgMap.keys();
    const preCloseValues = pkgMap.values();
    owner.close();
    expect(() => preCloseIter.next()).toThrow('closed');
    expect(() => preCloseKeys.next()).toThrow('closed');
    expect(() => preCloseValues.next()).toThrow('closed');
    expect(() => pkgMap.size).toThrow('closed');
    expect(() => pkgMap.get(firstPkgPath)).toThrow('closed');
    expect(() => pkgMap.has(firstPkgPath)).toThrow('closed');
    expect(() => pkgMap.keys()).toThrow('closed');
    expect(() => pkgMap.values()).toThrow('closed');
    expect(() => pkgMap.entries()).toThrow('closed');
    expect(() => pkgMap.forEach(() => {})).toThrow('closed');
    expect(() => pkgMap[Symbol.iterator]()).toThrow('closed');

    // strictNullChecks: false differential check for isNullableType & getNonOptionalType
    // Reuses the single host sequentially after closing the strict session.
    closeZeroBudget?.();
    closeSyntaxOnly?.();
    const looseDescriptor = host.request({
      method: 'init',
      config: looseConfig,
    });
    const looseOwner = new TypeServiceClient(
      enums,
      looseDescriptor,
      (query) =>
        Buffer.from(host.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 18 },
    );
    closeLoose = () => looseOwner.close();
    const looseParsed = ts.getParsedCommandLineOfConfigFile(
      looseConfig,
      {},
      { ...ts.sys, onUnRecoverableConfigFileDiagnostic() {} },
    )!;
    const looseRef = ts.createProgram(
      looseParsed.fileNames,
      looseParsed.options,
    );
    const checkLoose = (p: ts.Program) => {
      const c = p.getTypeChecker();
      const s = p.getSourceFile(file)!;
      return ['TStrNull', 'TNull', 'TUndef', 'TStr'].map((name) => {
        const decl = s.statements.find(
          (st) => ts.isTypeAliasDeclaration(st) && st.name.text === name,
        )!;
        const t = c.getTypeAtLocation(decl) as ts.Type & {
          isNullableType(): boolean;
          getNonOptionalType(): ts.Type;
        };
        return [
          name,
          t.isNullableType(),
          c.typeToString(t.getNonOptionalType()),
        ];
      });
    };
    expect(checkLoose(looseOwner.program as unknown as ts.Program)).toEqual(
      checkLoose(looseRef),
    );
  } finally {
    closeZeroBudget?.();
    closeSyntaxOnly?.();
    closeLoose?.();
    closeOwner?.();
    await host.close();
    await cleanupTempDir(dir);
  }
});

test('sourceFileToPackageName matches TypeScript for excluded packages, pre-listed roots, and implicit imports', async () => {
  const cases: {
    name: string;
    compilerOptions: Record<string, unknown>;
    filesList: string[];
    contents: Record<string, string>;
    symlinks?: Record<string, string>;
    // TypeScript 7.1 (tsgo) uses RelativeTo when computing PackageId.SubModuleName
    // and leaves SubModuleName empty when a manifest resolves outside its package
    // directory, whereas TypeScript 6 unconditionally slices resolvedFileName.
    outOfDirPackageId?: boolean;
    wantValues: string[];
  }[] = [
    {
      name: 'js-only package with allowJs: false',
      compilerOptions: {
        allowJs: false,
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts': 'import "js-only";\nexport const x = 1;\n',
        'node_modules/js-only/package.json': JSON.stringify({
          name: 'js-only',
          version: '1.0.0',
          main: 'index.js',
        }),
        'node_modules/js-only/index.js': 'export const y = 1;\n',
      },
      wantValues: [],
    },
    {
      name: 'declaration-only package with noResolve: true',
      compilerOptions: {
        noResolve: true,
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts': 'import { y } from "typed";\nexport const x = y;\n',
        'node_modules/typed/package.json': JSON.stringify({
          name: 'typed',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/typed/index.d.ts': 'export declare const y: number;\n',
      },
      wantValues: [],
    },
    {
      name: 'pre-listed root file imported by package name',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['node_modules/typed/index.d.ts', 'main.ts'],
      contents: {
        'main.ts': 'import { y } from "typed";\nexport const x = y;\n',
        'node_modules/typed/package.json': JSON.stringify({
          name: 'typed',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/typed/index.d.ts': 'export declare const y: number;\n',
      },
      wantValues: [],
    },
    {
      name: 'jsx: react-jsx implicit runtime before explicit import',
      compilerOptions: {
        jsx: 'react-jsx',
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.tsx'],
      contents: {
        'main.tsx':
          'import { y } from "foo";\nexport const el = <div />;\nexport const x = y;\n',
        'node_modules/foo/package.json': JSON.stringify({
          name: 'foo',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/foo/index.d.ts': 'export declare const y: number;\n',
        'node_modules/react/package.json': JSON.stringify({
          name: 'react',
          version: '1.0.0',
        }),
        'node_modules/react/jsx-runtime.d.ts':
          'export namespace JSX { interface IntrinsicElements { div: {}; } }\nexport function jsx(type: any, props: any): any;\n',
      },
      wantValues: ['react/jsx-runtime.d.ts', 'foo/index.d.ts'],
    },
    {
      name: 'importHelpers: true tslib before explicit import',
      compilerOptions: {
        importHelpers: true,
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts': 'import { y } from "foo";\nexport const x = y;\n',
        'node_modules/foo/package.json': JSON.stringify({
          name: 'foo',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/foo/index.d.ts': 'export declare const y: number;\n',
        'node_modules/tslib/package.json': JSON.stringify({
          name: 'tslib',
          version: '2.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/tslib/index.d.ts':
          'export declare function __assign(t: any, ...sources: any[]): any;\n',
      },
      wantValues: ['tslib/index.d.ts', 'foo/index.d.ts'],
    },
    {
      name: 'compilerOptions.types @types/ambient entry',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts': 'runAmbient();\n',
        'node_modules/@types/ambient/package.json': JSON.stringify({
          name: '@types/ambient',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/@types/ambient/index.d.ts':
          'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
      },
      wantValues: ['@types/ambient/index.d.ts'],
    },
    {
      name: 'compilerOptions.types package with noResolve: true',
      compilerOptions: {
        noResolve: true,
        module: 'esnext',
        moduleResolution: 'bundler',
        types: ['ambient-lib'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts': 'export const x = 1;\n',
        'node_modules/ambient-lib/package.json': JSON.stringify({
          name: 'ambient-lib',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/ambient-lib/index.d.ts':
          'declare const ambientGlobal: number;\n',
      },
      wantValues: ['ambient-lib/index.d.ts'],
    },
    {
      name: 'maxNodeModuleJsDepth: 0 elides JS import before pre-listed root',
      compilerOptions: {
        allowJs: true,
        maxNodeModuleJsDepth: 0,
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts', 'node_modules/plain/index.js'],
      contents: {
        'main.ts': 'import { p } from "plain";\nexport const x = p;\n',
        'node_modules/plain/package.json': JSON.stringify({
          name: 'plain',
          version: '1.0.0',
          main: 'index.js',
        }),
        'node_modules/plain/index.js': 'export const p = 1;\n',
      },
      wantValues: [],
    },
    {
      name: 'shorter import path revisits module at lower depth to admit depth-limited JS package',
      compilerOptions: {
        allowJs: true,
        maxNodeModuleJsDepth: 2,
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts':
          'import { outerVal } from "outer";\nimport { run } from "middle";\nexport const out = [outerVal, run];\n',
        'node_modules/outer/package.json': JSON.stringify({
          name: 'outer',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/outer/index.d.ts':
          'import { run } from "middle";\nexport declare const outerVal: typeof run;\n',
        'node_modules/middle/package.json': JSON.stringify({
          name: 'middle',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/middle/index.d.ts':
          'import { run } from "leaf";\nexport { run };\n',
        'node_modules/leaf/package.json': JSON.stringify({
          name: 'leaf',
          version: '1.0.0',
          main: 'index.js',
        }),
        'node_modules/leaf/index.js':
          'export class SafeTask extends Promise {}\nexport function run() { return new SafeTask((r) => r()); }\n',
      },
      wantValues: ['outer/index.d.ts', 'middle/index.d.ts', 'leaf/index.js'],
    },
    {
      name: 'custom typeRoots directory with package.json manifest',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./types'],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'package.json': JSON.stringify({ name: 'root-app', version: '1.0.0' }),
        'types/ambient/package.json': JSON.stringify({
          name: 'ambient',
          version: '1.0.0',
          types: 'dist/index.d.ts',
        }),
        'types/ambient/dist/index.d.ts': 'declare const AMBIENT: number;\n',
        'main.ts': 'export const x = AMBIENT;\n',
      },
      wantValues: ['ambient/dist/index.d.ts'],
    },
    {
      name: 'custom typeRoots directory without package.json does not inherit root manifest',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./types'],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'package.json': JSON.stringify({ name: 'root-app', version: '1.0.0' }),
        'types/ambient/index.d.ts': 'declare const AMBIENT: number;\n',
        'main.ts': 'export const x = AMBIENT;\n',
      },
      wantValues: [],
    },
    {
      name: 'custom typeRoots direct declaration file does not inherit root manifest',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./types'],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'package.json': JSON.stringify({ name: 'root-app', version: '1.0.0' }),
        'types/ambient.d.ts': 'declare const AMBIENT: number;\n',
        'main.ts': 'export const x = AMBIENT;\n',
      },
      wantValues: [],
    },
    {
      name: 'module import resolved via custom typeRoots directory with package.json',
      compilerOptions: {
        module: 'commonjs',
        moduleResolution: 'node10',
        typeRoots: ['./types'],
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'package.json': JSON.stringify({ name: 'root-app', version: '1.0.0' }),
        'types/ambient/package.json': JSON.stringify({
          name: 'ambient',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'types/ambient/index.d.ts': 'export interface Foo { x: number; }\n',
        'main.ts':
          'import type { Foo } from "ambient";\nexport type Bar = Foo;\n',
      },
      wantValues: ['ambient/index.d.ts'],
    },
    {
      name: 'relative directory import, paths directory alias, and relative types reference with package.json',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: { '@aliased/*': ['./aliased/*'] },
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'package.json': JSON.stringify({ name: 'root-app', version: '1.0.0' }),
        'local-types/package.json': JSON.stringify({
          name: 'local-types',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'local-types/index.d.ts': 'declare const LOCAL: number;\n',
        'vendor/pkg/package.json': JSON.stringify({
          name: 'vendored-pkg',
          version: '1.0.0',
          types: 'dist/index.d.ts',
        }),
        'vendor/pkg/dist/index.d.ts': 'export declare const x: number;\n',
        'vendor/pkg/direct.d.ts': 'export declare const d: number;\n',
        'aliased/lib/package.json': JSON.stringify({
          name: 'aliased-lib',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'aliased/lib/index.d.ts': 'export declare const a: number;\n',
        'main.ts': [
          '/// <reference types="./local-types" />',
          'import { x } from "./vendor/pkg";',
          'import { d } from "./vendor/pkg/direct";',
          'import { a } from "@aliased/lib";',
          'export const out = x + d + a + LOCAL;',
          '',
        ].join('\n'),
      },
      wantValues: [
        'local-types/index.d.ts',
        'vendored-pkg/dist/index.d.ts',
        'aliased-lib/index.d.ts',
      ],
    },
    {
      name: 'unused paths directory fallback does not attach package identity to resolved direct file',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: { alias: ['./vendor/pkg/src/direct.d.ts', './vendor/pkg'] },
        types: [],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'main.ts': 'import { run } from "facade";\nexport const out = run;\n',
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
        'vendor/pkg/src/direct.d.ts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
      },
      wantValues: ['facade/index.d.ts'],
    },
    {
      name: '@types package manifest pointing outside manifest directory preserves package identity',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@types/ambient/package.json': JSON.stringify({
          name: '@types/ambient',
          version: '1.0.0',
          types: '../emitted/index.d.ts',
        }),
        'node_modules/@types/emitted/index.d.ts':
          'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
        'main.ts': 'export const fn = runAmbient;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['@types/ambient'],
    },
    {
      name: 'in-package symlink uses pre-realpath subpath in package identity',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@types/ambient/package.json': JSON.stringify({
          name: '@types/ambient',
          version: '1.0.0',
          types: 'emit/index.d.ts',
        }),
        'node_modules/@types/ambient/real/index.d.ts':
          'declare const SYMLINKED_AMBIENT: number;\n',
        'main.ts': 'export const x = SYMLINKED_AMBIENT;\n',
      },
      symlinks: {
        'node_modules/@types/ambient/emit/index.d.ts':
          'node_modules/@types/ambient/real/index.d.ts',
      },
      wantValues: ['@types/ambient/emit/index.d.ts'],
    },
    {
      name: 'libReplacement dependencies from compilerOptions.lib appear after automatic types',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        libReplacement: true,
        lib: ['dom'],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@types/ambient/package.json': JSON.stringify({
          name: '@types/ambient',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/@types/ambient/index.d.ts':
          'declare const AMBIENT: number;\n',
        'node_modules/normal/package.json': JSON.stringify({
          name: 'normal',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/normal/index.d.ts':
          'export declare const normal: number;\n',
        'node_modules/lib-helper/package.json': JSON.stringify({
          name: 'lib-helper',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/lib-helper/index.d.ts':
          'export declare const helper: number;\n',
        'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
          name: '@typescript/lib-dom',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/@typescript/lib-dom/index.d.ts':
          'import { helper } from "lib-helper";\ndeclare const DOM_VAL: typeof helper;\n',
        'main.ts':
          'import { normal } from "normal";\nexport const x = normal;\n',
      },
      wantValues: [
        'normal/index.d.ts',
        '@types/ambient/index.d.ts',
        'lib-helper/index.d.ts',
      ],
    },
    {
      name: 'libReplacement dependencies from triple-slash reference lib appear before root imports',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        libReplacement: true,
        lib: [],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@types/ambient/package.json': JSON.stringify({
          name: '@types/ambient',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/@types/ambient/index.d.ts':
          'declare const AMBIENT: number;\n',
        'node_modules/normal/package.json': JSON.stringify({
          name: 'normal',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/normal/index.d.ts':
          'export declare const normal: number;\n',
        'node_modules/lib-helper/package.json': JSON.stringify({
          name: 'lib-helper',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/lib-helper/index.d.ts':
          'export declare const helper: number;\n',
        'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
          name: '@typescript/lib-dom',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/@typescript/lib-dom/index.d.ts':
          'import { helper } from "lib-helper";\ndeclare const DOM_VAL: typeof helper;\n',
        'main.ts':
          '/// <reference lib="dom" />\nimport { normal } from "normal";\nexport const x = normal;\n',
      },
      wantValues: [
        'lib-helper/index.d.ts',
        'normal/index.d.ts',
        '@types/ambient/index.d.ts',
      ],
    },
    {
      name: 'failed first typeRoot manifest does not bleed into standalone second typeRoot declaration',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/first', './node_modules/second'],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/first/ambient/package.json': JSON.stringify({
          name: 'ghost',
          version: '1.0.0',
          main: '../../second/ambient.mjs',
        }),
        'node_modules/second/ambient.mjs': 'export const x = 1;\n',
        'node_modules/second/ambient.d.ts': 'declare const AMBIENT: number;\n',
        'main.ts': 'export const x = AMBIENT;\n',
      },
      wantValues: [],
    },
    {
      name: 'allowArbitraryExtensions with moduleSuffixes preserves @types package identity',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: ['ambient'],
        moduleSuffixes: ['.native'],
        allowArbitraryExtensions: true,
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@types/ambient/package.json': JSON.stringify({
          name: '@types/ambient',
          version: '1.0.0',
          main: './theme.css',
        }),
        'node_modules/@types/ambient/theme.css': '.root {}\n',
        'node_modules/@types/ambient/theme.d.css.native.ts':
          'declare const THEME: number;\n',
        'main.ts': 'export const x = THEME;\n',
      },
      wantValues: ['@types/ambient/theme.d.css.native.ts'],
    },
    {
      name: 'wildcard types preserves multi-typeRoot discovery order',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/one', './node_modules/two'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'export const fn = runAmbient;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['@types/zeta'],
    },
    {
      name: 'wildcard types before explicit entry keeps first-seen wildcard position',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/one'],
        types: ['*', 'alfa'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/one/alfa/package.json': JSON.stringify({
          name: '@types/alfa',
          version: '1.0.0',
          types: '../../lib/safe/index.d.ts',
        }),
        'node_modules/one/zeta/package.json': JSON.stringify({
          name: '@types/zeta',
          version: '1.0.0',
          types: '../../lib/safe/index.d.ts',
        }),
        'node_modules/lib/safe/index.d.ts':
          'interface SafeTask extends Promise<void> {}\ndeclare function runAmbient(): SafeTask;\n',
        'main.ts': 'export const fn = runAmbient;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['@types/alfa'],
    },
    {
      name: 'nested package in Unicode project path keeps child identity under Bundler',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        skipLibCheck: true,
      },
      filesList: ['项目/main.ts'],
      contents: {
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
        '项目/main.ts':
          'import { runAmbient } from "outer/sub";\nexport const fn = runAmbient;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['child'],
    },
    {
      name: 'nested package in Unicode project path keeps child identity under Node16',
      compilerOptions: {
        module: 'node16',
        moduleResolution: 'node16',
        skipLibCheck: true,
      },
      filesList: ['项目/main.ts'],
      contents: {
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
        '项目/main.ts':
          'import { runAmbient } from "outer/sub";\nexport const fn = runAmbient;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['child'],
    },
    {
      name: 'wildcard type discovery records standalone override declaration beside first root manifest',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/overrides', './node_modules/@types'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'export const fn = runAmbient;\n',
      },
      wantValues: ['overrides/ambient.d.ts'],
    },
    {
      name: 'wildcard type discovery traverses dependencies of standalone declaration in custom typeRoot',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./types', './node_modules/@types'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'export const fn = runAmbient;\n',
      },
      wantValues: ['tasks/index.d.ts'],
    },
    {
      name: 'wildcard type root sorts Unicode directory names in UTF-16 code unit order',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./types'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'types/𠀀/package.json': JSON.stringify({
          name: 'first',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'types/𠀀/index.d.ts': 'declare const FIRST: number;\n',
        'types/Ａ/package.json': JSON.stringify({
          name: 'second',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'types/Ａ/index.d.ts': 'declare const SECOND: number;\n',
        'main.ts': 'export const out = FIRST + SECOND;\n',
      },
      wantValues: ['first/index.d.ts', 'second/index.d.ts'],
    },
    {
      name: 'libReplacement triple-slash reference keeps automatic wildcard order ahead of later imports',
      compilerOptions: {
        lib: ['es2015', 'dom'],
        libReplacement: true,
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/@types'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'export const fn = runAmbient;\n',
      },
      wantValues: ['@types/alpha/index.d.ts', '@types/beta/index.d.ts'],
    },
    {
      name: 'explicit standalone declaration in types stays after wildcard expansion',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/company-types'],
        types: ['*', 'alpha'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'export const fn = runSafe;\n',
      },
      wantValues: ['sdk/index.d.ts'],
    },
    {
      name: 'paths manifest ts entry substituted to shipped d.ts preserves package name',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: { 'sdk-api': ['./node_modules/sdk'] },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: './dist/api.ts',
        }),
        'node_modules/sdk/dist/api.d.ts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
        'main.ts': 'import { run } from "sdk-api";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/dist/api.d.ts'],
    },
    {
      name: 'paths manifest d.ts entry substituted to shipped ts preserves package name',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: { 'sdk-api': ['./node_modules/sdk'] },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: './dist/api.d.ts',
        }),
        'node_modules/sdk/dist/api.ts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
        'main.ts': 'import { run } from "sdk-api";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/dist/api.ts'],
    },
    {
      name: 'allowJs package types pointing to js entry preserves package name over main',
      compilerOptions: {
        allowJs: true,
        maxNodeModuleJsDepth: 1,
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: { 'sdk-api': ['./node_modules/sdk'] },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: './dist/api.js',
          main: './other.js',
        }),
        'node_modules/sdk/dist/api.js':
          'export class SafeTask extends Promise {}\nexport function run() { return new SafeTask(() => {}); }\n',
        'node_modules/sdk/other.js': 'export const other = 1;\n',
        'main.ts': 'import { run } from "sdk-api";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/dist/api.js'],
    },
    {
      name: 'NodeNext ESM import skips directory candidate before explicit file substitution',
      compilerOptions: {
        module: 'nodenext',
        moduleResolution: 'nodenext',
        paths: { 'sdk-api': ['./overrides', './overrides/index.js'] },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'import { run } from "esm-dep";\nexport const fn = run;\n',
      },
      wantValues: ['esm-dep/index.d.ts'],
    },
    {
      name: 'moduleSuffixes without empty string does not let skipped file claim package entry',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        moduleSuffixes: ['.native'],
        paths: {
          'sdk-api': ['./node_modules/sdk/run.native.ts', './node_modules/sdk'],
        },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: 'run',
        }),
        'node_modules/sdk/run.native.d.ts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
        'main.ts': 'import { run } from "sdk-api";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/run.native.d.ts'],
    },
    {
      name: 'CSS candidate does not claim later mts arbitrary-extension package entry',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: {
          'sdk-api': ['./node_modules/sdk/theme.css', './node_modules/sdk'],
        },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: 'theme.d.css.mts',
        }),
        'node_modules/sdk/theme.d.css.mts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
        'main.ts': 'import { run } from "sdk-api";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/theme.d.css.mts'],
    },
    {
      name: 'trailing slash directory-only paths and manifest entries do not claim sibling file',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: {
          'sdk-api': [
            './node_modules/sdk/dist/',
            './preview',
            './node_modules/sdk',
          ],
        },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'preview/package.json': JSON.stringify({
          name: 'preview',
          version: '1.0.0',
          types: '../node_modules/sdk/dist/',
        }),
        'node_modules/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: 'dist.d.ts',
        }),
        'node_modules/sdk/dist.d.ts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
        'node_modules/sdk/dist/helper.d.ts':
          'export declare const H: number;\n',
        'main.ts': 'import { run } from "sdk-api";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/dist.d.ts'],
    },
    {
      name: 'type-reference primary lookup preserves manifest package over sibling ts file',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/company-types'],
        types: ['ambient'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/company-types/ambient.ts':
          'interface SafeTask extends Promise<void> {}\ndeclare function run(): SafeTask;\n',
        'node_modules/company-types/ambient/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: '../ambient.ts',
        }),
        'main.ts': 'export const fn = run;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['sdk'],
    },
    {
      name: 'explicit empty string version in Unicode project directory preserves package identity',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: [],
        skipLibCheck: true,
      },
      filesList: ['src/项目/main.ts'],
      contents: {
        'src/项目/node_modules/typed/package.json': JSON.stringify({
          name: 'typed',
          version: '',
          types: 'index.d.ts',
        }),
        'src/项目/node_modules/typed/index.d.ts':
          'export declare const VALUE: number;\n',
        'src/项目/main.ts':
          'import { VALUE } from "typed";\nexport const out = VALUE;\n',
      },
      wantValues: ['typed/index.d.ts'],
    },
    {
      name: 'libReplacement preserves alpha package when declaration lives outside typeRoot',
      compilerOptions: {
        lib: ['es2015', 'dom'],
        libReplacement: true,
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/@types'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'export const fn = runAmbient;\n',
      },
      outOfDirPackageId: true,
      wantValues: ['@types/alpha', '@types/beta/index.d.ts'],
    },
    {
      name: 'libReplacement preserves alpha package when replacement lib filename contains apostrophe',
      compilerOptions: {
        lib: ['es2015', 'dom'],
        libReplacement: true,
        module: 'esnext',
        moduleResolution: 'bundler',
        typeRoots: ['./node_modules/@types'],
        types: ['*'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@typescript/lib-dom/package.json': JSON.stringify({
          name: '@typescript/lib-dom',
          version: '1.0.0',
          types: "it's-a-lib.d.ts",
        }),
        "node_modules/@typescript/lib-dom/it's-a-lib.d.ts":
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
        'main.ts': 'export const fn = runAmbient;\n',
      },
      wantValues: ['@types/alpha/index.d.ts', '@types/beta/index.d.ts'],
    },
    {
      name: 'unsuccessful paths candidate with exports does not steal ownership from later sdk candidate',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        paths: {
          client: ['./overrides/client', './node_modules/sdk'],
        },
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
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
        'main.ts': 'import { run } from "client";\nexport const fn = run;\n',
      },
      wantValues: ['sdk/index.d.ts'],
    },
    {
      name: 'relative import entering a rootDirs virtual root records generated package name',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        rootDirs: ['./node_modules/gateway/views', './generated/views'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/gateway/package.json': JSON.stringify({
          name: 'gateway',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/gateway/index.d.ts':
          'export { run } from "./views/sdk";\n',
        'generated/views/sdk/package.json': JSON.stringify({
          name: 'sdk',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'generated/views/sdk/index.d.ts':
          'export interface SafeTask extends Promise<void> {}\nexport declare function run(): SafeTask;\n',
        'main.ts': 'import { run } from "gateway";\nexport const fn = run;\n',
      },
      wantValues: ['gateway/index.d.ts', 'sdk/index.d.ts'],
    },
    {
      name: 'explicit type-package subpath in types stays after wildcard expansion',
      compilerOptions: {
        module: 'esnext',
        moduleResolution: 'bundler',
        types: ['*', 'alpha/extra'],
        skipLibCheck: true,
      },
      filesList: ['main.ts'],
      contents: {
        'node_modules/@types/alpha/package.json': JSON.stringify({
          name: '@types/alpha',
          version: '1.0.0',
          types: 'index.d.ts',
        }),
        'node_modules/@types/alpha/index.d.ts':
          'declare const ALPHA: number;\n',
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
        'main.ts': 'export const fn = runSafe;\n',
      },
      wantValues: [
        '@types/alpha/index.d.ts',
        '@types/zeta/index.d.ts',
        'sdk/index.d.ts',
      ],
    },
  ];

  for (const tc of cases) {
    const dir = realpathSync(mkdtempSync(resolve(harness.temp, 'pkg-edge-')));
    const host = harness.createHost();
    let owner: TypeServiceClient | undefined;
    try {
      for (const [rel, content] of Object.entries(tc.contents)) {
        const abs = resolve(dir, rel);
        mkdirSync(resolve(abs, '..'), { recursive: true });
        writeFileSync(abs, content);
      }
      if (tc.symlinks) {
        let skipped = false;
        for (const [linkRel, targetRel] of Object.entries(tc.symlinks)) {
          const linkAbs = resolve(dir, linkRel);
          mkdirSync(resolve(linkAbs, '..'), { recursive: true });
          try {
            symlinkSync(resolve(dir, targetRel), linkAbs);
          } catch {
            skipped = true;
            break;
          }
        }
        if (skipped) continue;
      }
      const cfg = resolve(dir, 'tsconfig.json');
      writeFileSync(
        cfg,
        JSON.stringify({
          compilerOptions: tc.compilerOptions,
          files: tc.filesList,
        }),
      );
      const descriptor = host.request({ method: 'init', config: cfg });
      owner = new TypeServiceClient(
        enums,
        descriptor,
        (query) =>
          Buffer.from(host.request({ method: 'query', query }), 'base64'),
        host.source,
        { maxFactsBytes: 1 << 16 },
      );
      const parsed = ts.getParsedCommandLineOfConfigFile(
        cfg,
        {},
        { ...ts.sys, onUnRecoverableConfigFileDiagnostic() {} },
      )!;
      const refProg = ts.createProgram(
        parsed.fileNames,
        parsed.options,
      ) as ts.Program & {
        sourceFileToPackageName: ReadonlyMap<string, string>;
      };
      const actualEntries = [
        ...owner.program.sourceFileToPackageName.entries(),
      ];
      const refEntries = [...refProg.sourceFileToPackageName.entries()];
      if (tc.outOfDirPackageId) {
        expect(
          actualEntries.map(([k]) => k),
          tc.name,
        ).toEqual(refEntries.map(([k]) => k));
        for (let i = 0; i < actualEntries.length; i++) {
          const actualVal = actualEntries[i]![1];
          const refVal = refEntries[i]![1];
          expect(
            refVal === actualVal || refVal.startsWith(`${actualVal}/`),
            `${tc.name} [${i}]: ref=${refVal} actual=${actualVal}`,
          ).toBe(true);
        }
      } else {
        expect(actualEntries, tc.name).toEqual(refEntries);
      }
      expect(
        [...owner.program.sourceFileToPackageName.values()],
        tc.name,
      ).toEqual(tc.wantValues);
    } finally {
      owner?.close();
      await host.close();
      await cleanupTempDir(dir);
    }
  }
});

test('JSDoc @extends and @implements project tag.class as ExpressionWithTypeArguments matching TypeScript', async () => {
  const dir = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.jsdoc-heritage-'),
  );
  let host: Host | undefined;
  let syntaxHost: Host | undefined;
  let client: TypeServiceClient | undefined;
  let summaryClient: TypeServiceClient | undefined;
  let syntaxClient: TypeServiceClient | undefined;
  try {
    host = harness.createHost();
    const subFile = resolve(dir, 'sub.js');
    const baseFile = resolve(dir, 'base.js');
    const childFile = resolve(dir, 'child.js');
    const cfg = resolve(dir, 'tsconfig.json');

    writeFileSync(
      subFile,
      [
        '/** @template T */',
        'export class GenericIface {',
        '  /** @param {T} value */',
        '  constructor(value) { this.value = value; }',
        '}',
        '/** @template T */',
        'export class GenericBase {',
        '  /** @param {T} value */',
        '  constructor(value) { this.value = value; }',
        '}',
        '',
      ].join('\n'),
    );
    writeFileSync(
      baseFile,
      [
        '/** @typedef {{ Inner: number }} TypeOnlyObj */',
        'export class Base {}',
        'export class Iface {}',
        'export class Arg {}',
        'export const BaseVar = class {};',
        "export * as Sub from './sub.js';",
        '',
      ].join('\n'),
    );
    writeFileSync(
      childFile,
      [
        "import * as Ns from './base.js';",
        "import { Base, BaseVar } from './base.js';",
        '',
        '/** @extends {Ns.Base} */',
        'export class Child extends Ns.Base {}',
        '',
        '/** @extends Ns.Base */',
        'export class UnbracedChild extends Ns.Base {}',
        '',
        '/** @extends {Base} */',
        'export class SimpleChild extends Base {}',
        '',
        '/** @augments {Ns.Sub.GenericBase<Ns.Arg>} see {@link Ns.Arg} */',
        'export class GenericChild extends Ns.Sub.GenericBase {}',
        '',
        '/** @implements {Ns.Iface} */',
        'export class ImplChild {}',
        '',
        '/** @implements Ns.Iface */',
        'export class UnbracedImplChild {}',
        '',
        '/** @implements {Ns.Sub.GenericIface<Ns.Arg>} */',
        'export class NestedImplChild {}',
        '',
        '/** @extends {Ns.Base} */',
        'export const ExprChild = class extends Ns.Base {};',
        '',
        '/** @extends {UnknownBase} */',
        'export class UnresolvedChild extends UnknownBase {}',
        '',
        '/** @extends {Ns.DoesNotExist} */',
        'export class UnresolvedMemberChild extends Ns.DoesNotExist {}',
        '',
        '/** @extends {Ns.BaseVar} */',
        'export class ValueCtorChild extends Ns.BaseVar {}',
        '',
        '/** @extends {BaseVar} */',
        'export class DirectValueCtorChild extends BaseVar {}',
        '',
        '/** @extends {Ns.TypeOnlyObj.Inner} */',
        'export class TypeOnlyPrefixChild {}',
        '',
        '/** @implements {UnknownUnhosted} */',
        'export const UnhostedImpl = class {};',
        '',
      ].join('\n'),
    );
    writeFileSync(
      cfg,
      JSON.stringify({
        compilerOptions: {
          allowJs: true,
          checkJs: true,
          target: 'esnext',
          module: 'esnext',
          noEmit: true,
          types: [],
        },
        files: ['sub.js', 'base.js', 'child.js'],
      }),
    );

    const descriptor = host.request({ method: 'init', config: cfg });
    const encoded = host.request({ method: 'project', file: childFile });
    const projection = {
      ...encoded,
      tree: Buffer.from(encoded.tree, 'base64'),
    };
    const frame = decodeFrame(Buffer.from(encoded.frame, 'base64'));
    client = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host!.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 16 },
    );
    const services = client
      .file(projection.binding)
      .parserServices(frame, projection, projection.binding.sourceFileName) as {
      esTreeNodeToTSNodeMap: { get(node: unknown): ts.Node | undefined };
    };

    const parsed = ts.getParsedCommandLineOfConfigFile(
      cfg,
      {},
      { ...ts.sys, onUnRecoverableConfigFileDiagnostic() {} },
    )!;
    const reference = ts.createProgram(parsed.fileNames, parsed.options);

    const describeExpr = (expr: ts.Node, checker: ts.TypeChecker): unknown => {
      const sym = checker.getSymbolAtLocation(expr);
      const base = {
        kind: ts.SyntaxKind[expr.kind],
        text: expr.getText(),
        symbol: sym ? `${sym.name}:${sym.flags}` : null,
        type: checker.typeToString(checker.getTypeAtLocation(expr)),
      };
      if (ts.isPropertyAccessExpression(expr)) {
        return {
          ...base,
          hasExpression: 'expression' in expr,
          hasName: 'name' in expr,
          hasLeft: 'left' in expr,
          hasRight: 'right' in expr,
          leftProp: (expr as unknown as Record<string, unknown>).left,
          rightProp: (expr as unknown as Record<string, unknown>).right,
          expression: describeExpr(expr.expression, checker),
          name: expr.name.text,
        };
      }
      return base;
    };

    const describeTypeArg = (arg: ts.TypeNode) => {
      const ref = arg as ts.TypeReferenceNode;
      const typeName = ref.typeName as ts.QualifiedName;
      return {
        kind: ts.SyntaxKind[arg.kind],
        typeNameKind: ts.SyntaxKind[typeName.kind],
        left: (typeName.left as ts.Identifier).text,
        right: typeName.right.text,
      };
    };

    const describeCommentLinks = (
      comment: ts.JSDocTag['comment'],
    ): readonly string[] => {
      if (!Array.isArray(comment)) return [];
      const kinds: string[] = [];
      for (const part of comment) {
        if (ts.isJSDocLink(part) && part.name) {
          kinds.push(ts.SyntaxKind[part.name.kind]);
        }
      }
      return kinds;
    };

    const describeClassTag = (
      tag: ts.JSDocAugmentsTag | ts.JSDocImplementsTag,
      checker: ts.TypeChecker,
    ) => {
      const cls = tag.class;
      const childKinds: string[] = [];
      cls.forEachChild((child) => {
        childKinds.push(ts.SyntaxKind[child.kind]);
      });
      return {
        tagKind: ts.SyntaxKind[tag.kind],
        parentMatchesTag: cls.parent === tag,
        isExprWithTypeArgs: ts.isExpressionWithTypeArguments(cls),
        classKind: ts.SyntaxKind[cls.kind],
        hasExpression: 'expression' in cls,
        hasTypeName: 'typeName' in cls,
        ownKeysHasExpression: Object.keys(cls).includes('expression'),
        ownKeysHasTypeName: Object.keys(cls).includes('typeName'),
        typeNameProp: (cls as unknown as Record<string, unknown>).typeName,
        expression: describeExpr(cls.expression, checker),
        typeArguments: cls.typeArguments?.map(describeTypeArg) ?? null,
        commentLinkNameKinds: describeCommentLinks(tag.comment),
        childKinds,
        tokenChildKinds: cls.getChildren().map((c) => ts.SyntaxKind[c.kind]),
        classType: checker.typeToString(checker.getTypeAtLocation(cls)),
      };
    };

    const getEffectiveBaseTypeNode = (
      ts as unknown as {
        getEffectiveBaseTypeNode: (
          node: ts.ClassLikeDeclaration,
        ) => ts.ExpressionWithTypeArguments | undefined;
      }
    ).getEffectiveBaseTypeNode;

    const collect = (
      nodes: ReadonlyMap<string, ts.Node>,
      checker: ts.TypeChecker,
    ) => {
      const out: Record<string, unknown> = {};
      for (const [name, node] of nodes) {
        const aug = ts.getJSDocAugmentsTag(node);
        const impls = ts.getJSDocImplementsTags(node);
        const effBase = ts.isClassLike(node)
          ? getEffectiveBaseTypeNode(node)
          : undefined;
        out[name] = {
          augments: aug ? describeClassTag(aug, checker) : null,
          implements: impls.map((tag) => describeClassTag(tag, checker)),
          effectiveBaseExprKind: effBase
            ? ts.SyntaxKind[effBase.expression.kind]
            : null,
          effectiveBaseExprText: effBase ? effBase.expression.getText() : null,
        };
      }
      return out;
    };

    // Map ESTree declarations through parserServices.esTreeNodeToTSNodeMap.
    const actualNodes = new Map<string, ts.Node>();
    for (const stmt of frame.ast.body as readonly any[]) {
      if (stmt.type !== 'ExportNamedDeclaration') continue;
      if (stmt.declaration?.type === 'ClassDeclaration') {
        actualNodes.set(
          stmt.declaration.id.name,
          services.esTreeNodeToTSNodeMap.get(stmt.declaration)!,
        );
      } else if (stmt.declaration?.type === 'VariableDeclaration') {
        const decl = stmt.declaration.declarations[0];
        actualNodes.set(
          decl.id.name,
          services.esTreeNodeToTSNodeMap.get(stmt.declaration)!,
        );
      }
    }

    const refNodes = new Map<string, ts.Node>();
    for (const stmt of reference.getSourceFile(childFile)!.statements) {
      if (ts.isClassDeclaration(stmt) && stmt.name) {
        refNodes.set(stmt.name.text, stmt);
      } else if (ts.isVariableStatement(stmt)) {
        const decl = stmt.declarationList.declarations[0];
        if (decl && ts.isIdentifier(decl.name)) {
          refNodes.set(decl.name.text, stmt);
        }
      }
    }

    const actualProgram = client.program as unknown as ts.Program;
    expect(collect(actualNodes, actualProgram.getTypeChecker())).toEqual(
      collect(refNodes, reference.getTypeChecker()),
    );

    // Also verify the uncached summary fast path (`isHeritage`) for BOTH
    // JSDocAugmentsTag and JSDocImplementsTag after evicting child.js.
    let childSourceFetches = 0;
    const spiedSource: typeof host.source = (scope, file, metadataOnly) => {
      if (file === projection.binding.sourceFileName && !metadataOnly) {
        childSourceFetches++;
      }
      return host!.source(scope, file, metadataOnly);
    };
    summaryClient = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host!.request({ method: 'query', query }), 'base64'),
      spiedSource,
      { maxSyntaxBytes: 1, maxFactsBytes: 1 << 16 },
    );
    const summaryProgram = summaryClient.program as unknown as ts.Program;
    const summaryChildSf = summaryProgram.getSourceFile(childFile)!;
    const summaryBaseSf = summaryProgram.getSourceFile(baseFile)!;
    const summarySubSf = summaryProgram.getSourceFile(subFile)!;
    const findClass = (name: string) =>
      summaryChildSf.statements.find(
        (s): s is ts.ClassDeclaration =>
          ts.isClassDeclaration(s) && s.name?.text === name,
      )!;
    const augClass = ts.getJSDocAugmentsTag(findClass('Child'))!.class;
    const augExpr = augClass.expression as ts.PropertyAccessExpression;
    const genericClass = ts.getJSDocAugmentsTag(
      findClass('GenericChild'),
    )!.class;
    const genericExpr = genericClass.expression as ts.PropertyAccessExpression;
    const genericSubExpr =
      genericExpr.expression as ts.PropertyAccessExpression;
    const genericTypeArg = genericClass
      .typeArguments![0] as ts.TypeReferenceNode;
    const genericTypeArgName = genericTypeArg.typeName as ts.QualifiedName;
    const implClass = ts.getJSDocImplementsTags(findClass('ImplChild'))[0]!
      .class;
    const implExpr = implClass.expression as ts.PropertyAccessExpression;

    // Evict child.js from oversizedSource by reading base.js.
    expect(childSourceFetches).toBe(1);
    expect(summaryBaseSf.statements.length).toBeGreaterThan(0);
    childSourceFetches = 0;
    // Read all `.kind` properties BEFORE any `.name` read so every check runs
    // on the uncached summary fast path without re-fetching child.js.
    expect(augClass.kind).toBe(ts.SyntaxKind.ExpressionWithTypeArguments);
    expect(augExpr.kind).toBe(ts.SyntaxKind.PropertyAccessExpression);
    expect(genericClass.kind).toBe(ts.SyntaxKind.ExpressionWithTypeArguments);
    expect(genericExpr.kind).toBe(ts.SyntaxKind.PropertyAccessExpression);
    expect(genericSubExpr.kind).toBe(ts.SyntaxKind.PropertyAccessExpression);
    expect(genericTypeArg.kind).toBe(ts.SyntaxKind.TypeReference);
    expect(genericTypeArgName.kind).toBe(ts.SyntaxKind.QualifiedName);
    expect(implClass.kind).toBe(ts.SyntaxKind.ExpressionWithTypeArguments);
    expect(implExpr.kind).toBe(ts.SyntaxKind.PropertyAccessExpression);
    expect(childSourceFetches).toBe(0);

    // Reading `.name` on a heritage QualifiedName must still resolve `right`
    // from an evicted state for both @extends and @implements.
    expect(augExpr.name.text).toBe('Base');
    expect(childSourceFetches).toBe(1);
    expect(summarySubSf.statements.length).toBeGreaterThan(0);
    expect(implExpr.name.text).toBe('Iface');
    expect(childSourceFetches).toBe(2);

    // Also verify syntax-only mode projects tag.class consistently.
    syntaxHost = harness.createHost();
    const syntaxDescriptor = syntaxHost.request({
      method: 'init',
      config: cfg,
      syntaxOnly: true,
    });
    syntaxClient = new TypeServiceClient(
      enums,
      syntaxDescriptor,
      (query) =>
        Buffer.from(syntaxHost!.request({ method: 'query', query }), 'base64'),
      syntaxHost.source,
      { maxFactsBytes: 1 << 16 },
    );
    const syntaxChildSf = (
      syntaxClient.program as unknown as ts.Program
    ).getSourceFile(childFile)!;
    const syntaxChildDecl = syntaxChildSf.statements.find(
      (s): s is ts.ClassDeclaration =>
        ts.isClassDeclaration(s) && s.name?.text === 'Child',
    )!;
    const syntaxAugClass = ts.getJSDocAugmentsTag(syntaxChildDecl)!.class;
    expect(syntaxAugClass.kind).toBe(ts.SyntaxKind.ExpressionWithTypeArguments);
    expect(syntaxAugClass.expression.kind).toBe(
      ts.SyntaxKind.PropertyAccessExpression,
    );
    expect(
      (syntaxAugClass.expression as ts.PropertyAccessExpression).name.text,
    ).toBe('Base');
  } finally {
    try {
      syntaxClient?.close();
      summaryClient?.close();
      client?.close();
      await Promise.all([syntaxHost?.close(), host?.close()]);
    } finally {
      await cleanupTempDir(dir);
    }
  }
});

test('JSDoc heritage tags match TypeScript 6 for value-only hosts, nullable receivers, and index signatures', async () => {
  const dir = mkdtempSync(
    resolve(root, 'packages/rslint-test-tools/.jsdoc-heritage-parity-'),
  );
  let host: Host | undefined;
  let uncheckedHost: Host | undefined;
  let nonStrictHost: Host | undefined;
  let client: TypeServiceClient | undefined;
  let uncheckedClient: TypeServiceClient | undefined;
  let nonStrictClient: TypeServiceClient | undefined;
  try {
    host = harness.createHost();
    const depFile = resolve(dir, 'dep.ts');
    const mainFile = resolve(dir, 'main.js');
    const tsFile = resolve(dir, 'main.ts');
    const ctsFile = resolve(dir, 'cjs.cts');
    const cfg = resolve(dir, 'tsconfig.json');
    const uncheckedCfg = resolve(dir, 'tsconfig.unchecked.json');
    const nonStrictCfg = resolve(dir, 'tsconfig.nonstrict.json');

    writeFileSync(
      depFile,
      [
        'export declare class Root {}',
        'export const ImportedValueOnly = class {};',
        '',
      ].join('\n'),
    );
    writeFileSync(
      mainFile,
      [
        "import { Root, ImportedValueOnly } from './dep';",
        '',
        'class Alt {}',
        'const ValueCtor = class {};',
        'const ValNs = { ValueCtor: class {} };',
        '',
        '/** @implements {ValueCtor} */',
        'class ImplValueOnly {}',
        '',
        '/** @implements {ImportedValueOnly} */',
        'class ImplImportedValueOnly {}',
        '',
        '/** @implements {ImportedValueOnly} */',
        'const ExprImplImportedValueOnly = class {};',
        '',
        '/** @implements {ImportedValueOnly} */',
        '/** trailing doc */',
        'class DetachedImplImportedValueOnly {}',
        '',
        '/** @extends {ImportedValueOnly} */',
        'function NonClassExtendsImportedValueOnly() {}',
        '',
        '/** @extends {ValueCtor} */',
        'class ExtendsValueOnly {}',
        '',
        '/** @extends {ValueCtor} */',
        'const ExprExtendsValueOnly = class {};',
        '',
        '/** @extends {ValueCtor} */',
        'function NonClassExtendsValueOnly() {}',
        '',
        '/** @extends {ValueCtor} */',
        '/** trailing doc */',
        'class DetachedExtendsValueOnly {}',
        '',
        '/** @implements {ValNs.ValueCtor} */',
        'class ImplDottedValueOnly {}',
        '',
        'const assignedHost = {};',
        '/** @extends {ValueCtor} */',
        'assignedHost.Prop = class {};',
        '',
        'const defaultedHost = {};',
        '/** @extends {ValueCtor} */',
        'defaultedHost.Prop = defaultedHost.Prop || class {};',
        'class JsFactory {}',
        '/** @extends {ValueCtor} */',
        'JsFactory["prototype"].Widget = JsFactory["prototype"].Widget ?? class {};',
        'const jsMod = { exports: {} };',
        '/** @extends {ValueCtor} */',
        'jsMod["exports"].Widget = jsMod["exports"].Widget ?? class {};',
        '',
        '/** @param {{ Base: typeof Root } | undefined} maybeReg */',
        'function extendMaybe(maybeReg) {',
        '  /** @extends {maybeReg.Base} */',
        '  class MaybeBase {}',
        '  void MaybeBase;',
        '}',
        '',
        '/** @param {{ Base: typeof Root } | null} nullReg */',
        'function extendNull(nullReg) {',
        '  /** @extends {nullReg.Base} */',
        '  class NullBase {}',
        '  void NullBase;',
        '}',
        '',
        '/** @param {{ [name: string]: typeof Root } | undefined} maybeIndex */',
        'function extendMaybeIndex(maybeIndex) {',
        '  /** @extends {maybeIndex.Widget} */',
        '  class MaybeIndexBase {}',
        '  void MaybeIndexBase;',
        '}',
        '',
        '/** @param {{ [name: string]: typeof Root }} constructors */',
        'function extendIndex(constructors) {',
        '  /** @extends {constructors.Widget} */',
        '  class Dynamic extends constructors.Widget {}',
        '  /** @implements {constructors.Widget} */',
        '  class DynamicImpl {}',
        '  void [Dynamic, DynamicImpl];',
        '}',
        '',
        '/** @param {{ [name: `C_${string}`]: typeof Root }} prefixed */',
        'function extendTemplateIndex(prefixed) {',
        '  /** @extends {prefixed.C_Widget} */',
        '  class MatchingPrefix {}',
        '  /** @extends {prefixed.Other} */',
        '  class NonMatchingPrefix {}',
        '  void [MatchingPrefix, NonMatchingPrefix];',
        '}',
        '',
        '/** @param {{ [k: string]: { Widget: typeof Root } }} maps */',
        'function extendNestedIndex(maps) {',
        '  /** @extends {maps.A.Widget} */',
        '  class NestedIndex {}',
        '  void NestedIndex;',
        '}',
        '',
        '/** @param {{ [K in string]: { Widget: typeof Root } }} mapped */',
        'function extendMappedIndex(mapped) {',
        '  /** @extends {mapped.A.Widget} */',
        '  class MappedIndex {}',
        '  void MappedIndex;',
        '}',
        '',
        '/** @param {{ [k: string]: { Widget: typeof Root } } | { [k: string]: { Widget: typeof Alt } }} unionMaps */',
        'function extendUnionIndex(unionMaps) {',
        '  /** @extends {unionMaps.A.Widget} */',
        '  class UnionIndex {}',
        '  void UnionIndex;',
        '}',
        '',
        '/** @param {{ [k: string]: { Widget: typeof Root } } & { [k: string]: { Extra: number } }} interMaps */',
        'function extendIntersectionIndex(interMaps) {',
        '  /** @extends {interMaps.A.Widget} */',
        '  class IntersectionIndex {}',
        '  void IntersectionIndex;',
        '}',
        '',
        '/** @param {{ [name: string]: typeof Root } | { Widget: typeof Root }} mixed */',
        'function extendMixedUnion(mixed) {',
        '  /** @extends {mixed.Widget} */',
        '  class MixedUnion {}',
        '  void MixedUnion;',
        '}',
        '',
        '/** @param {{ [name: string]: typeof Root } | { [name: string]: typeof Alt }} twoIndex */',
        'function extendTwoIndexUnion(twoIndex) {',
        '  /** @extends {twoIndex.Widget} */',
        '  class TwoIndexUnion {}',
        '  void TwoIndexUnion;',
        '}',
        '',
        '/** @param {unknown} source */',
        'function extendUnknown(source) {',
        '  /** @extends {source.constructor} */',
        '  class UnknownCtor extends source.constructor {}',
        '  /** @extends {source.constructor.Sub} */',
        '  class UnknownDeep {}',
        '  void [UnknownCtor, UnknownDeep];',
        '}',
        '',
        '/**',
        ' * @template T',
        ' * @param {T} source',
        ' */',
        'function extendUnconstrainedGeneric(source) {',
        '  /** @extends {source.constructor} */',
        '  class GenericCtor {}',
        '  void GenericCtor;',
        '}',
        '',
        '/**',
        ' * @template {{ Base: typeof Root }} T',
        ' * @param {T} source',
        ' */',
        'function extendConstrainedGeneric(source) {',
        '  /** @extends {source.Base} */',
        '  class ConstrainedGenericBase {}',
        '  void ConstrainedGenericBase;',
        '}',
        '',
        '/** @param {Record<string, { adapter?: { Base: typeof Root } }>} plugins */',
        'function extendIndexedOptional(plugins) {',
        '  /** @extends {plugins.example.adapter.Base} */',
        '  class IndexedOptionalChild extends plugins.example.adapter.Base {}',
        '  void IndexedOptionalChild;',
        '}',
        '',
        '/** @param {{ adapter?: { Base: typeof Root } }} plugin */',
        'function extendDirectOptional(plugin) {',
        '  /** @extends {plugin.adapter.Base} */',
        '  class DirectOptionalChild {}',
        '  void DirectOptionalChild;',
        '}',
        '',
        'void [',
        '  ImplValueOnly, ImplImportedValueOnly, ExprImplImportedValueOnly,',
        '  DetachedImplImportedValueOnly, NonClassExtendsImportedValueOnly,',
        '  ExtendsValueOnly, ExprExtendsValueOnly, NonClassExtendsValueOnly,',
        '  DetachedExtendsValueOnly, ImplDottedValueOnly, extendMaybe, extendNull,',
        '  extendMaybeIndex, extendIndex, extendTemplateIndex, extendNestedIndex,',
        '  extendMappedIndex, extendUnionIndex, extendIntersectionIndex,',
        '  extendMixedUnion, extendTwoIndexUnion, extendUnknown,',
        '  extendUnconstrainedGeneric, extendConstrainedGeneric,',
        '  extendIndexedOptional, extendDirectOptional,',
        '];',
        '',
      ].join('\n'),
    );
    writeFileSync(
      tsFile,
      [
        "import { ImportedValueOnly } from './dep';",
        'const LocalValueOnly = class {};',
        '/** @implements {ImportedValueOnly} */',
        'export class TsImplImported {}',
        '/** @implements {LocalValueOnly} */',
        'export class TsImplLocal {}',
        'const api: { "my-lib": { Widget?: typeof LocalValueOnly } } = { "my-lib": {} };',
        '/** @extends {LocalValueOnly} */',
        'api["my-lib"].Widget = api["my-lib"].Widget ?? class extends LocalValueOnly {};',
        'const nestedApi: { a: { b?: typeof LocalValueOnly } } = { a: {} };',
        '/** @extends {LocalValueOnly} */',
        'nestedApi["a"]["b"] = nestedApi["a"]["b"] || class extends LocalValueOnly {};',
        'const dynKey = "my-lib";',
        'const dynApi: Record<string, { Widget?: typeof LocalValueOnly }> = {};',
        '/** @extends {LocalValueOnly} */',
        'dynApi[dynKey].Widget = dynApi[dynKey].Widget ?? class extends LocalValueOnly {};',
        'const dynTarget: Record<string, typeof LocalValueOnly> = {};',
        '/** @extends {LocalValueOnly} */',
        'dynTarget[dynKey] = dynTarget[dynKey] ?? class extends LocalValueOnly {};',
        'class Host { declare Widget?: typeof LocalValueOnly; }',
        'const hosts = { "my-lib": Host };',
        '/** @extends {LocalValueOnly} */',
        'hosts["my-lib"].prototype.Widget = hosts["my-lib"].prototype.Widget ?? class extends LocalValueOnly {};',
        'declare class Factory { Widget?: typeof LocalValueOnly; }',
        '/** @extends {LocalValueOnly} */',
        'Factory["prototype"].Widget = Factory["prototype"].Widget ?? class extends LocalValueOnly {};',
        '/** @extends {LocalValueOnly} */',
        'Factory.prototype.Widget = Factory.prototype.Widget ?? class extends LocalValueOnly {};',
        'declare const module: { exports: { Widget?: typeof LocalValueOnly } };',
        '/** @extends {LocalValueOnly} */',
        'module["exports"].Widget = module["exports"].Widget ?? class extends LocalValueOnly {};',
        '/** @extends {LocalValueOnly} */',
        'module.exports.Widget = module.exports.Widget ?? class extends LocalValueOnly {};',
        'declare const exports: Record<string, typeof LocalValueOnly>;',
        '/** @extends {LocalValueOnly} */',
        'exports.Widget = exports.Widget ?? class extends LocalValueOnly {};',
        '/** @extends {LocalValueOnly} */',
        'exports["Widget"] = exports["Widget"] ?? class extends LocalValueOnly {};',
        '/** @extends {LocalValueOnly} */',
        'exports[dynKey] = exports[dynKey] ?? class extends LocalValueOnly {};',
        'let plainVar: typeof LocalValueOnly | undefined;',
        '/** @extends {LocalValueOnly} */',
        'plainVar = plainVar ?? class extends LocalValueOnly {};',
        'void [api, nestedApi, dynApi, dynTarget, hosts, plainVar];',
        '',
      ].join('\n'),
    );
    writeFileSync(
      ctsFile,
      [
        'const Base = class {};',
        'declare const module: { exports: { Widget?: typeof Base } };',
        '/** @extends {Base} */',
        'module["exports"].Widget = module["exports"].Widget ?? class extends Base {};',
        '',
      ].join('\n'),
    );
    const baseOptions = {
      allowJs: true,
      checkJs: true,
      strict: true,
      exactOptionalPropertyTypes: true,
      target: 'esnext',
      module: 'esnext',
      moduleResolution: 'bundler',
      noEmit: true,
      types: [],
    };
    writeFileSync(
      cfg,
      JSON.stringify({
        compilerOptions: baseOptions,
        files: ['dep.ts', 'main.js', 'main.ts', 'cjs.cts'],
      }),
    );
    writeFileSync(
      uncheckedCfg,
      JSON.stringify({
        compilerOptions: { ...baseOptions, noUncheckedIndexedAccess: true },
        files: ['dep.ts', 'main.js', 'main.ts', 'cjs.cts'],
      }),
    );
    writeFileSync(
      nonStrictCfg,
      JSON.stringify({
        compilerOptions: {
          ...baseOptions,
          strict: false,
          strictNullChecks: false,
          exactOptionalPropertyTypes: false,
        },
        files: ['dep.ts', 'main.js', 'main.ts', 'cjs.cts'],
      }),
    );

    const describeSym = (sym: ts.Symbol | undefined, isRef: boolean) => {
      if (!sym) return null;
      let flags = sym.flags;
      // tsgo creates synthetic __index symbols with SymbolFlags.Property
      // (matching its own native PropertyAccessExpression), whereas TS 6 sets
      // SymbolFlags.Signature. Remap only TS 6's Signature bit to Property so
      // every actual __index symbol is still asserted to have Property.
      if (isRef && sym.name === '__index') {
        expect(flags & ts.SymbolFlags.Signature).toBe(ts.SymbolFlags.Signature);
        flags = (flags & ~ts.SymbolFlags.Signature) | ts.SymbolFlags.Property;
      }
      return {
        name: sym.name,
        flags,
        decls: (sym.declarations ?? []).map((d) => ts.SyntaxKind[d.kind]),
      };
    };

    const describeExpr = (
      expr: ts.Node,
      checker: ts.TypeChecker,
      isRef: boolean,
    ): unknown => {
      const base = {
        kind: ts.SyntaxKind[expr.kind],
        text: expr.getText(),
        symbol: describeSym(checker.getSymbolAtLocation(expr), isRef),
        type: checker.typeToString(checker.getTypeAtLocation(expr)),
      };
      if (ts.isPropertyAccessExpression(expr)) {
        return {
          ...base,
          name: expr.name.text,
          nameSymbol: describeSym(
            checker.getSymbolAtLocation(expr.name),
            isRef,
          ),
          nameType: checker.typeToString(checker.getTypeAtLocation(expr.name)),
          expression: describeExpr(expr.expression, checker, isRef),
        };
      }
      return base;
    };

    const collectAllTags = (
      sf: ts.SourceFile,
      checker: ts.TypeChecker,
      isRef: boolean,
    ) => {
      const out: unknown[] = [];
      const visit = (node: ts.Node) => {
        const jsDocs = (node as unknown as { jsDoc?: readonly ts.JSDoc[] })
          .jsDoc;
        if (jsDocs) {
          for (const doc of jsDocs) {
            if (!doc.tags) continue;
            for (const tag of doc.tags) {
              if (ts.isJSDocAugmentsTag(tag) || ts.isJSDocImplementsTag(tag)) {
                out.push({
                  pos: tag.pos,
                  tagKind: ts.SyntaxKind[tag.kind],
                  classText: tag.class.getText(),
                  classType: checker.typeToString(
                    checker.getTypeAtLocation(tag.class),
                  ),
                  expression: describeExpr(
                    tag.class.expression,
                    checker,
                    isRef,
                  ),
                });
              }
            }
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(sf);
      return out;
    };

    const assertParity = (
      configPath: string,
      activeClient: TypeServiceClient,
    ) => {
      const parsed = ts.getParsedCommandLineOfConfigFile(
        configPath,
        {},
        { ...ts.sys, onUnRecoverableConfigFileDiagnostic() {} },
      )!;
      const reference = ts.createProgram(parsed.fileNames, parsed.options);
      const actualProgram = activeClient.program as unknown as ts.Program;
      for (const file of [mainFile, tsFile, ctsFile]) {
        const actualSf = actualProgram.getSourceFile(file)!;
        const refSf = reference.getSourceFile(file)!;
        const actualTags = collectAllTags(
          actualSf,
          actualProgram.getTypeChecker(),
          false,
        );
        const refTags = collectAllTags(refSf, reference.getTypeChecker(), true);
        expect(actualTags.length).toBeGreaterThan(0);
        expect(actualTags).toEqual(refTags);
      }
      return actualProgram;
    };

    const descriptor = host.request({ method: 'init', config: cfg });
    client = new TypeServiceClient(
      enums,
      descriptor,
      (query) =>
        Buffer.from(host!.request({ method: 'query', query }), 'base64'),
      host.source,
      { maxFactsBytes: 1 << 16 },
    );
    const actualProgram = assertParity(cfg, client);

    // Also verify noUncheckedIndexedAccess: true preserves `| undefined` on
    // intermediate index-signature types while still resolving child properties.
    uncheckedHost = harness.createHost();
    const uncheckedDescriptor = uncheckedHost.request({
      method: 'init',
      config: uncheckedCfg,
    });
    uncheckedClient = new TypeServiceClient(
      enums,
      uncheckedDescriptor,
      (query) =>
        Buffer.from(
          uncheckedHost!.request({ method: 'query', query }),
          'base64',
        ),
      uncheckedHost.source,
      { maxFactsBytes: 1 << 16 },
    );
    assertParity(uncheckedCfg, uncheckedClient);

    // Verify strictNullChecks: false still matches TS 6 (e.g. unknown receiver).
    nonStrictHost = harness.createHost();
    const nonStrictDescriptor = nonStrictHost.request({
      method: 'init',
      config: nonStrictCfg,
    });
    nonStrictClient = new TypeServiceClient(
      enums,
      nonStrictDescriptor,
      (query) =>
        Buffer.from(
          nonStrictHost!.request({ method: 'query', query }),
          'base64',
        ),
      nonStrictHost.source,
      { maxFactsBytes: 1 << 16 },
    );
    assertParity(nonStrictCfg, nonStrictClient);

    // Verify JSDoc `@extends {constructors.Widget}` returns the exact same
    // __index symbol metadata as tsgo's native `extends constructors.Widget`.
    const actualChecker = actualProgram.getTypeChecker();
    const actualSf = actualProgram.getSourceFile(mainFile)!;
    let dynamicClass: ts.ClassDeclaration | undefined;
    const findDynamic = (node: ts.Node) => {
      if (ts.isClassDeclaration(node) && node.name?.text === 'Dynamic') {
        dynamicClass = node;
        return;
      }
      ts.forEachChild(node, findDynamic);
    };
    findDynamic(actualSf);
    expect(dynamicClass).toBeDefined();
    const nativeExtendsExpr = dynamicClass!.heritageClauses![0]!.types[0]!
      .expression as ts.PropertyAccessExpression;
    const tagExtendsExpr = ts.getJSDocAugmentsTag(dynamicClass!)!.class
      .expression as ts.PropertyAccessExpression;
    for (const [tagNode, nativeNode] of [
      [tagExtendsExpr, nativeExtendsExpr],
      [tagExtendsExpr.name, nativeExtendsExpr.name],
    ] as const) {
      const nativeIdxSym = actualChecker.getSymbolAtLocation(nativeNode);
      const tagIdxSym = actualChecker.getSymbolAtLocation(tagNode);
      expect(nativeIdxSym?.name).toBe('__index');
      expect(tagIdxSym?.name).toBe('__index');
      expect(tagIdxSym?.flags).toBe(nativeIdxSym?.flags);
      expect(tagIdxSym?.flags! & ts.SymbolFlags.Property).toBe(
        ts.SymbolFlags.Property,
      );
      expect(
        (tagIdxSym?.declarations ?? []).map((d) => ts.SyntaxKind[d.kind]),
      ).toEqual(
        (nativeIdxSym?.declarations ?? []).map((d) => ts.SyntaxKind[d.kind]),
      );
    }
  } finally {
    try {
      nonStrictClient?.close();
      uncheckedClient?.close();
      client?.close();
      await Promise.all([
        nonStrictHost?.close(),
        uncheckedHost?.close(),
        host?.close(),
      ]);
    } finally {
      await cleanupTempDir(dir);
    }
  }
});
