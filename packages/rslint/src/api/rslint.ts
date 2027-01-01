/// <reference lib="esnext.disposable" preserve="true" />

/**
 * The `Rslint` class — the ESLint-style programmatic API (issue #1106).
 *
 * It is a thin JS facade over the low-level `lint()` IPC. Go owns raw input
 * selection, config discovery, ownership, ignore semantics, and final
 * lint-target admission. Reverse IPC asks this process to evaluate and
 * normalize only the JavaScript config candidates Go selected. The facade also
 * reshapes wire-level responses into ESLint v10's `LintResult[]` (per-file
 * results, numeric severity, absolute paths, output).
 *
 * The Go side is the single long-lived `--api` process held by the underlying
 * service; `close()` tears it down (mirrors RSLintService.close()).
 */
import fs from 'node:fs';
import path from 'node:path';
import { writeFile } from 'node:fs/promises';
import { promisify } from 'node:util';

import { RSLintService } from '../service/service.js';
import {
  enableCompactPluginWire,
  queryServiceNativePluginTypes,
} from '../service/compact-wire.js';
import type { TypeServiceHostRequest } from '../service/plugin-type-service-protocol.js';
import { NodeRslintService } from '../internal/node.js';
import { openServiceRpc } from '../ipc/rpc-transport.js';
import { ConfigModuleHost, normalizeConfig } from '../config/config-loader.js';
import { PluginHostLifecycle } from '../internal/plugin-host-lifecycle.js';
import {
  loadPluginHostFactory,
  stageNativeConfigActivation,
  type PluginLintHost,
} from './native-config-activation.js';
import type {
  RslintConfig,
  RslintConfigEntry,
} from '../config/define-config.js';
import type {
  Diagnostic,
  Fix,
  LintInboundHandlers,
  LintResponse,
} from '../types.js';

/** A single fix edit as a flat UTF-16 offset range + replacement text (ESLint shape). */
export interface LintMessageFix {
  range: [number, number];
  text: string;
}

/** Map Go's already-merged flat UTF-16 fix to ESLint's `{ range, text }`. */
export function projectFix(
  fixes: Fix[] | undefined,
): LintMessageFix | undefined {
  if (!fixes || fixes.length === 0) return undefined;
  if (fixes.length > 1) {
    throw new Error(
      `rslint API protocol error: expected at most 1 pre-merged fix, received ${fixes.length}`,
    );
  }
  const fix = fixes[0];
  return {
    range: [fix.startPos, fix.endPos],
    text: fix.text,
  };
}

export interface RslintOptions {
  /**
   * Working directory for targets and discovery. It is also the authored path
   * base for relative fields in inline `overrideConfig` entries that omit
   * `basePath`.
   */
  cwd?: string;
  /**
   * Extra config appended to the selected config array. An authored `basePath`
   * inherits that array's base (the discovered module directory in automatic
   * mode, or `cwd` for an explicit/override-only array), matching ESLint.
   * Relative fields in entries without `basePath` retain Rslint's existing
   * `cwd`-relative behavior.
   */
  overrideConfig?: RslintConfigEntry | RslintConfig | null;
  /**
   * `string` — use this JS/TS config module (no discovery); an authored
   *            `basePath` resolves from `cwd`, matching ESLint's explicit
   *            config behavior. Entries without `basePath` retain rslint's
   *            existing module-directory-relative behavior.
   * `true`   — use only `overrideConfig` (no file, no discovery).
   * `null`/absent — auto-discover the nearest config (ESLint v10 semantics; no `false`).
   */
  overrideConfigFile?: string | true | null;
  /** Apply rule auto-fixes; results carry `output` (the JS side persists via outputFixes). */
  fix?: boolean;
  /**
   * In-memory file overlay (path → content) for project inputs (issue #1106):
   * put a config selected by `parserOptions.project` or discovered by
   * `projectService`, plus dependency files, here before calling `lintText`.
   * Automatic project discovery uses the same overlay as source loading. Keys resolve
   * against `cwd` like a linted path (relative or absolute both work); a
   * same-path `lintText` code entry wins. `parserOptions.project` resolves from
   * the config entry's effective base, while paths inside the tsconfig resolve
   * from that tsconfig's directory. Prefer relative paths for portability: a
   * bare POSIX-absolute path has no drive letter on Windows. The overlay permits
   * filesystem fallback and is not a sandbox. rslint-only — ESLint has no
   * in-memory file map.
   *
   * Give the tsconfig explicit `files`, not a broad `include` glob: a glob is
   * expanded against the real filesystem from the tsconfig's directory.
   */
  virtualFiles?: Record<string, string>;
}

export interface LintSuggestion {
  messageId?: string;
  data?: Record<string, string>;
  desc: string;
  fix: LintMessageFix;
}

export interface LintMessage {
  ruleId: string | null;
  severity: 1 | 2; // ESLint: 1 = warning, 2 = error
  message: string;
  messageId?: string;
  line: number; // 1-based
  column: number; // 1-based, UTF-16
  endLine?: number;
  endColumn?: number;
  fix?: LintMessageFix;
  suggestions?: LintSuggestion[];
}

export interface LintResult {
  filePath: string; // absolute, or the "<text>" sentinel for lintText with no filePath
  messages: LintMessage[];
  errorCount: number;
  warningCount: number;
  fixableErrorCount: number;
  fixableWarningCount: number;
  output?: string; // present when fix:true applied at least one fix to the file
}

interface PluginLintSession {
  host: PluginLintHost;
}

interface NativeConfigDiscoverySession {
  handlers: LintInboundHandlers;
  shutdown(): Promise<void>;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

export class Rslint {
  readonly #nodeService: NodeRslintService;
  readonly #service: RSLintService;
  readonly #cwd: string;
  readonly #overrideConfig?: RslintConfigEntry | RslintConfig | null;
  readonly #overrideConfigFile?: string | true | null;
  readonly #fix: boolean;
  readonly #virtualFiles?: Record<string, string>;
  readonly #pluginHosts = new PluginHostLifecycle();
  readonly #closeController = new AbortController();
  readonly #queryPluginTypes = async (query: TypeServiceHostRequest) =>
    queryServiceNativePluginTypes(this.#service, query);
  #normalizedOverrideConfig?: Record<string, unknown>[];
  #closeRequested = false;
  #closePromise?: Promise<void>;

  constructor(options: RslintOptions = {}) {
    this.#cwd = options.cwd ? path.resolve(options.cwd) : process.cwd();
    this.#overrideConfig = options.overrideConfig;
    this.#overrideConfigFile = options.overrideConfigFile;
    this.#fix = options.fix ?? false;
    this.#virtualFiles = options.virtualFiles;
    this.#nodeService = new NodeRslintService();
    this.#service = new RSLintService(this.#nodeService);
    enableCompactPluginWire(this.#service);
  }

  /**
   * Lint a string of code as if it lived at `filePath` (default a synthetic
   * `.ts` path).
   *
   * A leading `U+FEFF` in `code` is a byte order mark, and a byte order mark is
   * never part of the text an offset indexes — the mark is stripped before
   * parsing, exactly as reading the same bytes off disk would strip it. So
   * `column` and `fix.range` are measured from the character after it, the way
   * ESLint measures them, and `lintText` and `lintFiles` agree on the same
   * source. Result `output` is the whole file and carries the mark through,
   * unless a fix asked for its removal.
   */
  async lintText(
    code: string,
    options: { filePath?: string } = {},
  ): Promise<LintResult[]> {
    if (this.#closeRequested) {
      throw new Error('rslint service is closing');
    }
    const filePath = normalizePath(
      path.resolve(this.#cwd, options.filePath ?? '__text__.ts'),
    );
    const canonicalPath = await resolveCanonicalPath(filePath);
    if (this.#closeRequested) {
      throw new Error('rslint service is closing');
    }
    const overrideConfig = this.#getNormalizedOverrideConfig() ?? [];
    const usesNativeDiscovery = this.#overrideConfigFile !== true;
    const discoverySession = usesNativeDiscovery
      ? this.#createNativeConfigDiscoverySession()
      : null;
    try {
      // Overlay (in-memory tsconfig + deps) underlays the code buffer; a
      // same-path code entry wins so `lintText` always lints `code`.
      const fileContents = { ...this.#resolveOverlay(), [filePath]: code };
      const response = await this.#service.lint(
        {
          config: usesNativeDiscovery ? undefined : overrideConfig,
          configDiscovery: usesNativeDiscovery
            ? {
                explicitConfigPath:
                  typeof this.#overrideConfigFile === 'string'
                    ? path.resolve(this.#cwd, this.#overrideConfigFile)
                    : undefined,
                explicitFiles: [true],
                overrideConfig,
              }
            : undefined,
          configDirectory: usesNativeDiscovery ? undefined : this.#cwd,
          workingDirectory: this.#cwd,
          files: [filePath],
          canonicalFiles: [canonicalPath],
          fileContents,
          fix: this.#fix,
        },
        discoverySession?.handlers ?? {},
      );
      const results = this.#toLintResults(response, this.#cwd, [filePath]);
      const targetKey = normalizeWindowsRootKey(filePath);
      // ESLint's lintText returns exactly one result — for the linted buffer. An
      // in-memory overlay dependency file (pulled into the program and matching
      // the config) can carry its own diagnostics; keep only the linted file so
      // they neither leak a second result nor get written back by outputFixes.
      const primary = results.filter(
        (r) => normalizeWindowsRootKey(r.filePath) === targetKey,
      );
      // ESLint: with no filePath, the result's path is the non-absolute "<text>"
      // sentinel, so outputFixes skips it. A user-supplied filePath stays
      // absolute, making outputFixes writing it back the caller's intent.
      if (options.filePath == null) {
        for (const r of primary) {
          r.filePath = '<text>';
        }
      }
      return primary;
    } finally {
      await discoverySession?.shutdown();
    }
  }

  /**
   * Lint files matched by glob pattern(s), resolved against `cwd`. Results are
   * ordered by the linted file's path (deterministic), not by glob-walk order.
   * Inclusion patterns give existing files and directories literal precedence.
   */
  async lintFiles(patterns: string | string[]): Promise<LintResult[]> {
    if (this.#closeRequested) {
      throw new Error('rslint service is closing');
    }
    const inputs = Array.isArray(patterns) ? patterns : [patterns];
    const overrideConfig = this.#getNormalizedOverrideConfig() ?? [];
    const usesNativeDiscovery = this.#overrideConfigFile !== true;
    const discoverySession = usesNativeDiscovery
      ? this.#createNativeConfigDiscoverySession()
      : null;
    try {
      const overlay = this.#resolveOverlay();
      const response = await this.#service.lint(
        {
          config: usesNativeDiscovery ? undefined : overrideConfig,
          configDiscovery: usesNativeDiscovery
            ? {
                explicitConfigPath:
                  typeof this.#overrideConfigFile === 'string'
                    ? path.resolve(this.#cwd, this.#overrideConfigFile)
                    : undefined,
                overrideConfig,
              }
            : undefined,
          configDirectory: usesNativeDiscovery ? undefined : this.#cwd,
          workingDirectory: this.#cwd,
          patterns: inputs,
          // Overlay (e.g. an in-memory tsconfig) for the program over disk files.
          fileContents: overlay,
          fix: this.#fix,
        },
        discoverySession?.handlers ?? {},
      );
      const linted = (response.lintedFiles ?? []).map((file) =>
        normalizePath(
          path.isAbsolute(file) ? file : path.resolve(this.#cwd, file),
        ),
      );
      return this.#toLintResults(response, this.#cwd, linted).sort((a, b) =>
        comparePaths(a.filePath, b.filePath),
      );
    } finally {
      await discoverySession?.shutdown();
    }
  }

  /**
   * Write the `output` of each result back to its file. Mirrors ESLint's
   * guards: only when `output` is a string and `filePath` is absolute (so a
   * lintText `<text>` result is skipped automatically).
   */
  static async outputFixes(results: LintResult[]): Promise<void> {
    await Promise.all(
      results.map(async (r) => {
        if (typeof r.output === 'string' && path.isAbsolute(r.filePath)) {
          await writeFile(r.filePath, r.output);
        }
      }),
    );
  }

  /** Tear down the long-lived Go `--api` process. */
  async close(): Promise<void> {
    this.#closePromise ??= this.#closeResources();
    await this.#closePromise;
  }

  async #closeResources(): Promise<void> {
    this.#closeRequested = true;
    this.#closeController.abort(new Error('rslint service is closing'));

    // Await in-flight builds, then stop both published and post-prepare staged
    // workers before queuing the service exit behind any active lint request.
    await this.#pluginHosts.shutdownAll();
    try {
      await this.#service.close();
    } finally {
      // A second sweep closes a host whose activation crossed the first
      // snapshot but observed #closeRequested before publication.
      await this.#pluginHosts.shutdownAll();
    }
  }

  async [Symbol.asyncDispose](): Promise<void> {
    await this.close();
  }

  // ── internals ──────────────────────────────────────────────────────────

  // `virtualFiles` re-keyed by native `normalizePath(path.resolve(cwd, key))`
  // so relative and absolute overlay keys match `lintText`'s resolved path on
  // each OS (cross-separator normalization and collision precedence live in Go).
  #resolveOverlay(): Record<string, string> | undefined {
    if (!this.#virtualFiles) return undefined;
    const resolved: Record<string, string> = {};
    for (const [p, content] of Object.entries(this.#virtualFiles)) {
      resolved[normalizePath(path.resolve(this.#cwd, p))] = content;
    }
    return resolved;
  }

  #createNativeConfigDiscoverySession(): NativeConfigDiscoverySession {
    const configHost = new ConfigModuleHost();
    const transactions = new Set<string>();
    let pluginSession: PluginLintSession | null = null;

    const shutdown = async (): Promise<void> => {
      if (pluginSession) {
        await this.#pluginHosts.shutdown(pluginSession.host);
      }
      pluginSession = null;
      for (const transactionId of transactions) {
        configHost.deleteSession(transactionId);
      }
      transactions.clear();
    };

    return {
      handlers: {
        loadConfigs: async (request) => {
          const response = await configHost.loadConfigs(
            request,
            this.#closeController.signal,
          );
          transactions.add(request.transactionId);
          return response;
        },
        activateConfigs: async (request) => {
          const { activation, pluginHost } = await stageNativeConfigActivation(
            configHost,
            request,
            loadPluginHostFactory,
            {
              onLog: (record) => {
                process.stderr.write(`[rslint:plugin] ${record.text}\n`);
              },
              isClosing: () => this.#closeRequested,
              lifecycle: this.#pluginHosts,
              getRpcChannel: async () => openServiceRpc(this.#nodeService),
              signal: this.#closeController.signal,
            },
          );
          if (pluginHost) {
            if (this.#closeRequested) {
              await this.#pluginHosts.shutdown(pluginHost);
              throw new Error('rslint service is closing');
            }
            this.#pluginHosts.publish(pluginHost);
            pluginSession = { host: pluginHost };
          }
          return activation;
        },
        pluginLint: async (request, attachments) => {
          if (!pluginSession) {
            throw new Error(
              'rslint API: pluginLint requested without an activated plugin host',
            );
          }
          return pluginSession.host.lint(
            request,
            this.#closeController.signal,
            attachments,
            this.#queryPluginTypes,
          );
        },
      },
      shutdown,
    };
  }

  #getNormalizedOverrideConfig(): Record<string, unknown>[] | null {
    if (this.#overrideConfig == null) return null;
    if (this.#normalizedOverrideConfig) return this.#normalizedOverrideConfig;
    // Scanned the way normalizeConfig below sees it — one level of nesting
    // flattened — so a preset listed in the override is checked entry by entry.
    const override = (
      Array.isArray(this.#overrideConfig)
        ? this.#overrideConfig
        : [this.#overrideConfig]
    ).flat();
    for (const [index, entry] of override.entries()) {
      if (entry == null || typeof entry !== 'object' || Array.isArray(entry)) {
        continue;
      }
      const plugins = isRecord(entry) ? entry.plugins : undefined;
      if (
        plugins !== null &&
        typeof plugins === 'object' &&
        !Array.isArray(plugins)
      ) {
        throw new Error(
          `[rslint] overrideConfig entry at index ${index} uses object-form "plugins". ` +
            'Community ESLint plugins in overrideConfig are not supported because ' +
            'the plugin worker cannot re-import an in-memory plugin object. Move ' +
            'the plugin declaration to rslint.config.js (or .mjs/.cjs/.ts/.mts/.cts), or use ' +
            'array-form built-in plugins.',
        );
      }
    }
    this.#normalizedOverrideConfig = normalizeConfig(override);
    return this.#normalizedOverrideConfig;
  }

  #toLintResults(
    response: LintResponse,
    configDirectory: string,
    files: string[],
  ): LintResult[] {
    const toAbs = (p: string): string =>
      normalizePath(path.isAbsolute(p) ? p : path.resolve(configDirectory, p));

    const outputByPath = new Map<string, string>();
    for (const [filePath, fixed] of Object.entries(response.output ?? {})) {
      outputByPath.set(normalizeWindowsRootKey(toAbs(filePath)), fixed);
    }

    // Every linted file gets a result, even with zero messages (ESLint shape).
    const byFile = new Map<
      string,
      { filePath: string; messages: LintMessage[] }
    >();
    for (const file of files) {
      const filePath = normalizePath(file);
      const key = normalizeWindowsRootKey(filePath);
      if (!byFile.has(key)) byFile.set(key, { filePath, messages: [] });
    }

    for (const d of response.diagnostics ?? []) {
      const filePath = toAbs(d.filePath);
      const key = normalizeWindowsRootKey(filePath);
      let bucket = byFile.get(key);
      if (!bucket) {
        bucket = { filePath, messages: [] };
        byFile.set(key, bucket);
      }
      bucket.messages.push(toLintMessage(d));
    }

    const results: LintResult[] = [];
    for (const [key, { filePath, messages }] of byFile) {
      let errorCount = 0;
      let warningCount = 0;
      let fixableErrorCount = 0;
      let fixableWarningCount = 0;
      for (const m of messages) {
        if (m.severity === 2) {
          errorCount++;
          if (m.fix) fixableErrorCount++;
        } else {
          warningCount++;
          if (m.fix) fixableWarningCount++;
        }
      }
      const result: LintResult = {
        filePath,
        messages,
        errorCount,
        warningCount,
        fixableErrorCount,
        fixableWarningCount,
      };
      const output = outputByPath.get(key);
      if (output !== undefined) {
        // Go's Output is the whole file, byte order mark included when the
        // original had one and no fix removed it.
        result.output = output;
      }
      results.push(result);
    }
    return results;
  }
}

/** Reshape a wire Diagnostic into an ESLint LintMessage. */
function toLintMessage(d: Diagnostic): LintMessage {
  const message: LintMessage = {
    ruleId: d.ruleName || null,
    severity: d.severity === 'error' ? 2 : 1,
    message: d.message,
    line: d.range.start.line,
    column: d.range.start.column,
    endLine: d.range.end.line,
    endColumn: d.range.end.column,
  };
  // ESLint omits messageId when a rule reports a raw message; Go sends "" then.
  if (d.messageId) message.messageId = d.messageId;
  const fix = projectFix(d.fixes);
  if (fix) message.fix = fix;
  if (d.suggestions && d.suggestions.length > 0) {
    const suggestions: LintSuggestion[] = [];
    for (const s of d.suggestions) {
      const sFix = projectFix(s.fixes);
      if (!sFix) continue;
      const suggestion: LintSuggestion = {
        desc: s.message,
        fix: sFix,
      };
      if (s.messageId) suggestion.messageId = s.messageId;
      if (s.data) suggestion.data = s.data;
      suggestions.push(suggestion);
    }
    if (suggestions.length > 0) message.suggestions = suggestions;
  }
  return message;
}

/**
 * Normalize Windows drive root (`C:\`) and UNC server root (`\\server\`) casing
 * for map/comparison keys, mirroring Go's `tspath.GetPathComponentsRelativeTo`
 * which compares root components case-insensitively even when
 * `UseCaseSensitiveFileNames` is true.
 *
 * @internal Exported for unit tests; not part of `@rslint/core`'s package root.
 */
export function normalizeWindowsRootKey(
  normalizedPath: string,
  isWin32: boolean = process.platform === 'win32',
): string {
  if (!isWin32) return normalizedPath;
  if (normalizedPath.length >= 2 && normalizedPath[1] === ':') {
    return normalizedPath[0].toLowerCase() + normalizedPath.slice(1);
  }
  if (normalizedPath.startsWith('\\\\')) {
    const serverEnd = normalizedPath.indexOf('\\', 2);
    if (serverEnd > 2) {
      return (
        normalizedPath.slice(0, serverEnd).toLowerCase() +
        normalizedPath.slice(serverEnd)
      );
    }
  }
  return normalizedPath;
}

function normalizePath(filePath: string): string {
  let normalized = path.normalize(filePath);
  const root = path.parse(normalized).root;
  while (normalized.length > root.length && normalized.endsWith(path.sep)) {
    normalized = normalized.slice(0, -1);
  }
  return normalized;
}

const realpathNative = promisify(fs.realpath.native);

async function tryRealpath(target: string): Promise<string | null> {
  try {
    return normalizePath(await realpathNative(target));
  } catch {
    return null;
  }
}

/**
 * Resolve `filePath` to its native OS canonical path (exact on-disk spelling,
 * casing, and Unicode normalization) via `fs.realpath.native`, falling back to
 * the nearest existing ancestor when the target itself is virtual, unsaved, or
 * rejected by native realpath (such as NUL-prefixed virtual module IDs).
 */
async function resolveCanonicalPath(filePath: string): Promise<string> {
  const lexical = normalizePath(filePath);
  const exact = await tryRealpath(lexical);
  if (exact !== null) return exact;

  const suffix: string[] = [];
  let current = lexical;
  while (true) {
    const parent = path.dirname(current);
    if (parent === current) return lexical;
    suffix.unshift(path.basename(current));
    const resolvedParent = await tryRealpath(parent);
    if (resolvedParent !== null) {
      return normalizePath(path.resolve(resolvedParent, ...suffix));
    }
    current = parent;
  }
}

function comparePaths(left: string, right: string): number {
  return left < right ? -1 : left > right ? 1 : 0;
}
