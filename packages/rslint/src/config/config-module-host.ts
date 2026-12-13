import { readFile } from 'node:fs/promises';
import path from 'node:path';
import { fingerprintConfigSource } from './config-source.js';

import {
  collectPluginMeta,
  loadConfigFile,
  loadConfigFileFresh,
  normalizeConfig,
  type PluginConfigDescriptor,
} from './config-file-loader.js';
import {
  CONFIG_DISCOVERY_PROTOCOL_VERSION,
  type ActivateConfigsRequest,
  type ActivateConfigsResponse,
  type ConfigModuleCandidate,
  type ConfigModuleEslintPluginEntry,
  type ConfigModuleLoadMode,
  type ConfigModuleLoadResult,
  type FailedConfigModuleResult,
  type LoadConfigsRequest,
  type LoadConfigsResponse,
} from './config-discovery-protocol.js';

type ConfigModuleLoader = (configPath: string) => Promise<unknown>;
type ConfigSourceReader = (configPath: string) => Promise<Uint8Array>;

export interface ConfigModuleHostOptions {
  /** Test/embedding seam; production defaults to loadConfigFile. */
  loadCached?: ConfigModuleLoader;
  /** Test/embedding seam; production defaults to loadConfigFileFresh. */
  loadFresh?: ConfigModuleLoader;
  /** Test/embedding seam; production defaults to fs.promises.readFile. */
  readSource?: ConfigSourceReader;
}

export interface EffectiveConfigModule {
  id: string;
  configPath: string;
  configDirectory: string;
  entries: Record<string, unknown>[];
  sourceFingerprint: string;
}

export type ConfigModulePluginDescriptor = PluginConfigDescriptor;

/**
 * Node-local activation data derived from exactly the effective IDs selected
 * by Go. It is exposed only to the prepare callback and is never serialized
 * as the activation response.
 */
export interface ConfigModuleActivationPlan {
  transactionId: string;
  configs: EffectiveConfigModule[];
  eslintPluginEntries: ConfigModuleEslintPluginEntry[];
  pluginConfigs: ConfigModulePluginDescriptor[];
}

interface StoredCandidate {
  candidate: ConfigModuleCandidate;
  result: StoredLoadResult;
}

const EMPTY_PLUGIN_ENTRIES: ReadonlyArray<ConfigModuleEslintPluginEntry> = [];

interface StoredLoadedResult {
  id: string;
  status: 'loaded';
  /** Full normalized snapshot; `cloneWireEntries` drops Node-only `eslintPlugins` at the wire boundary. */
  entriesJSON: string;
  sourceFingerprint: string;
  hasEslintPlugins: boolean;
  pluginEntries: ReadonlyArray<ConfigModuleEslintPluginEntry>;
}

type StoredLoadResult = StoredLoadedResult | FailedConfigModuleResult;

interface ConfigModuleSession {
  loadMode: ConfigModuleLoadMode;
  singleThreaded: boolean;
  pendingLoads: number;
  candidatesById: Map<string, StoredCandidate>;
  idByCandidateKey: Map<string, string>;
  operation: Promise<void>;
}

class ConfigSourceChangedError extends Error {
  readonly code = 'CONFIG_CHANGED_DURING_LOAD';

  constructor(configPath: string, phase: 'load' | 'plugin-prepare' = 'load') {
    super(
      phase === 'load'
        ? `config changed while it was being loaded: ${configPath}`
        : `config changed while its plugin host was being prepared: ${configPath}`,
    );
    this.name = 'ConfigSourceChangedError';
  }
}

function assertNotAborted(signal?: AbortSignal): void {
  if (!signal?.aborted) return;
  if (signal.reason instanceof Error) throw signal.reason;
  throw new Error('config module operation was aborted');
}

function protocolError(message: string): Error {
  return new Error(`config module protocol: ${message}`);
}

function isConfigEntry(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function normalizeCandidate(
  candidate: ConfigModuleCandidate,
): ConfigModuleCandidate {
  if (!candidate || typeof candidate !== 'object') {
    throw protocolError('candidate must be an object');
  }
  if (typeof candidate.id !== 'string' || candidate.id.length === 0) {
    throw protocolError('candidate id must be a non-empty string');
  }
  if (
    typeof candidate.configPath !== 'string' ||
    !path.isAbsolute(candidate.configPath)
  ) {
    throw protocolError(
      `candidate ${JSON.stringify(candidate.id)} configPath must be absolute`,
    );
  }
  if (
    typeof candidate.configDirectory !== 'string' ||
    !path.isAbsolute(candidate.configDirectory)
  ) {
    throw protocolError(
      `candidate ${JSON.stringify(candidate.id)} configDirectory must be absolute`,
    );
  }
  return {
    id: candidate.id,
    // configPath is a Node-local filesystem operand, so normalize it to the
    // host platform before fingerprinting/importing. configDirectory is
    // different: Go owns it as an opaque routing identity and later echoes it
    // byte-for-byte in pluginLint.configKey. Normalizing that token here would
    // turn `C:/...` into `C:\\...` on Windows and break worker map lookup.
    configPath: path.normalize(candidate.configPath),
    configDirectory: candidate.configDirectory,
  };
}

function cloneEntries(entriesJSON: string): Record<string, unknown>[] {
  const entries: unknown = JSON.parse(entriesJSON);
  if (!Array.isArray(entries) || !entries.every(isConfigEntry)) {
    throw protocolError('stored config entries are malformed');
  }
  return entries;
}

// Module IO paths can be shared by lexical owners. Go validates effective
// ownership after failed candidates have been excluded.
function candidateKey(candidate: ConfigModuleCandidate): string {
  return JSON.stringify([candidate.configPath, candidate.configDirectory]);
}

function clonePluginEntries(
  entries: readonly ConfigModuleEslintPluginEntry[],
): ConfigModuleEslintPluginEntry[] {
  return entries.map(({ prefix, ruleNames }) => ({
    prefix,
    ruleNames: [...ruleNames],
  }));
}

function mergeStoredPluginMeta(
  stored: ReadonlyArray<{
    candidate: ConfigModuleCandidate;
    result: StoredLoadedResult;
  }>,
): {
  eslintPluginEntries: ConfigModuleEslintPluginEntry[];
  pluginConfigs: ConfigModulePluginDescriptor[];
} {
  const byPrefix = new Map<string, string[]>();
  const pluginConfigs: ConfigModulePluginDescriptor[] = [];
  for (const { candidate, result } of stored) {
    if (!result.hasEslintPlugins) continue;
    for (const { prefix, ruleNames } of result.pluginEntries) {
      const existing = byPrefix.get(prefix);
      if (existing) {
        for (const name of ruleNames) {
          if (!existing.includes(name)) existing.push(name);
        }
      } else {
        byPrefix.set(prefix, [...ruleNames]);
      }
    }
    pluginConfigs.push({
      configPath: candidate.configPath,
      configDirectory: candidate.configDirectory,
      sourceFingerprint: result.sourceFingerprint,
    });
  }
  const eslintPluginEntries = [...byPrefix.entries()].map(
    ([prefix, ruleNames]) => ({ prefix, ruleNames }),
  );
  return { eslintPluginEntries, pluginConfigs };
}

function cloneWireEntries(entriesJSON: string): Record<string, unknown>[] {
  const entries = cloneEntries(entriesJSON);
  for (const entry of entries) {
    if (Object.hasOwn(entry, 'eslintPlugins')) {
      delete entry.eslintPlugins;
    }
  }
  return entries;
}

function cloneStoredResult(result: StoredLoadResult): ConfigModuleLoadResult {
  if (result.status === 'loaded') {
    return {
      id: result.id,
      status: 'loaded',
      entries: cloneWireEntries(result.entriesJSON),
    };
  }
  return {
    id: result.id,
    status: 'failed',
    error: { ...result.error },
  };
}

function errorPayload(
  error: unknown,
  fallbackCode?: string,
): FailedConfigModuleResult['error'] {
  const message = error instanceof Error ? error.message : String(error);
  let code = fallbackCode;
  if (error !== null && typeof error === 'object' && 'code' in error) {
    const candidateCode = error.code;
    if (typeof candidateCode === 'string' && candidateCode.length > 0) {
      code = candidateCode;
    }
  }
  return { message, ...(code ? { code } : {}) };
}

/**
 * Executes config modules on behalf of Go's discovery coordinator.
 *
 * A host may serve multiple concurrent discovery transactions. Operations in
 * one transaction are serialized (frontier batches can safely build on earlier
 * batches), while separate transactions remain independent. Call
 * deleteSession after commit/abort so normalized entries do not remain live.
 */
export class ConfigModuleHost {
  readonly #loadCached: ConfigModuleLoader;
  readonly #loadFresh: ConfigModuleLoader;
  readonly #readSource: ConfigSourceReader;
  readonly #sessions = new Map<string, ConfigModuleSession>();

  constructor(options: ConfigModuleHostOptions = {}) {
    this.#loadCached = options.loadCached ?? loadConfigFile;
    this.#loadFresh = options.loadFresh ?? loadConfigFileFresh;
    this.#readSource = options.readSource ?? readFile;
  }

  /** Load and normalize one discovery frontier without fail-fast evaluation. */
  async loadConfigs(
    request: LoadConfigsRequest,
    signal?: AbortSignal,
  ): Promise<LoadConfigsResponse> {
    this.#validateRequest(request);
    // Reject malformed paths before allocating transaction state. Protocol
    // errors must not leave an unreachable empty session behind.
    const candidates = request.candidates.map(normalizeCandidate);
    const session = this.#getOrCreateSession(
      request.transactionId,
      request.loadMode,
      request.singleThreaded === true,
    );
    session.pendingLoads++;
    return this.#enqueue(session, async () => {
      try {
        assertNotAborted(signal);
        this.#validateCandidateBatch(session, candidates);

        const newCandidates = candidates.filter(
          ({ id }) => !session.candidatesById.has(id),
        );
        let loaded: StoredLoadResult[];
        if (request.singleThreaded) {
          loaded = [];
          for (const candidate of newCandidates) {
            loaded.push(await this.#loadCandidate(candidate, session.loadMode));
          }
        } else {
          loaded = await Promise.all(
            newCandidates.map(async (candidate) => {
              const result = await this.#loadCandidate(
                candidate,
                session.loadMode,
              );
              return result;
            }),
          );
        }
        // Module evaluation itself cannot always be interrupted. Do not publish
        // any of its results into session state after a superseding transaction.
        assertNotAborted(signal);

        for (let index = 0; index < newCandidates.length; index++) {
          const candidate = newCandidates[index];
          const result = loaded[index];
          session.candidatesById.set(candidate.id, { candidate, result });
          session.idByCandidateKey.set(candidateKey(candidate), candidate.id);
        }

        return {
          transactionId: request.transactionId,
          results: candidates.map(({ id }) => {
            const stored = session.candidatesById.get(id);
            if (!stored) {
              throw protocolError(
                `candidate ${JSON.stringify(id)} was not loaded`,
              );
            }
            return cloneStoredResult(stored.result);
          }),
        };
      } finally {
        session.pendingLoads--;
      }
    });
  }

  /**
   * Build plugin-host inputs for exactly the effective IDs selected by Go.
   * Sources are fingerprinted here before plugin-host preparation; the
   * protocol-facing activateConfigs performs the matching post-prepare check.
   */
  async #summarizeEffectiveConfigs(
    transactionId: string,
    effectiveConfigIds: readonly string[],
    signal?: AbortSignal,
    includeEntries = true,
  ): Promise<ConfigModuleActivationPlan> {
    const session = this.#sessions.get(transactionId);
    if (!session) {
      throw protocolError(
        `unknown transaction ${JSON.stringify(transactionId)}`,
      );
    }
    return this.#enqueue(session, async () => {
      assertNotAborted(signal);
      const stored = this.#effectiveCandidates(session, effectiveConfigIds);
      await this.#verifyFingerprints(stored, 'load', signal);

      const configs = includeEntries
        ? stored.map(({ candidate, result }) => ({
            id: candidate.id,
            configPath: candidate.configPath,
            configDirectory: candidate.configDirectory,
            entries: cloneEntries(result.entriesJSON),
            sourceFingerprint: result.sourceFingerprint,
          }))
        : [];
      const { eslintPluginEntries, pluginConfigs } =
        mergeStoredPluginMeta(stored);
      return {
        transactionId,
        configs,
        eslintPluginEntries,
        pluginConfigs,
      };
    });
  }

  /**
   * Report whether any loaded effective config in `transactionId` declares
   * object-form ESLint plugins. When false, callers without plugin preparation
   * work can invoke `activateConfigs` with `prepare === undefined` to skip
   * redundant entry deserialization and the second post-prepare disk read.
   */
  hasEffectivePlugins(
    transactionId: string,
    effectiveConfigIds: readonly string[],
  ): boolean {
    const session = this.#sessions.get(transactionId);
    if (!session || !Array.isArray(effectiveConfigIds)) return false;
    for (const id of effectiveConfigIds) {
      const stored = session.candidatesById.get(id);
      if (!stored) {
        if (session.pendingLoads > 0) return true;
        continue;
      }
      if (stored.result.status === 'loaded' && stored.result.hasEslintPlugins) {
        return true;
      }
    }
    return false;
  }

  /**
   * Protocol-facing activation transaction.
   *
   * Plugin workers re-import plugin-bearing config modules. The optional
   * prepare callback therefore runs between two source-fingerprint checks.
   * When no prepare callback is provided, the pre-summary fingerprint check is
   * already authoritative and no second disk read or JSON entry clone is needed.
   */
  async activateConfigs(
    request: ActivateConfigsRequest,
    signal?: AbortSignal,
    prepare?: (plan: ConfigModuleActivationPlan) => Promise<void>,
  ): Promise<ActivateConfigsResponse> {
    this.#validateActivationRequest(request);
    const includeEntries = prepare !== undefined;
    const plan = await this.#summarizeEffectiveConfigs(
      request.transactionId,
      request.effectiveConfigIds,
      signal,
      includeEntries,
    );
    const response: ActivateConfigsResponse = {
      transactionId: plan.transactionId,
      eslintPluginEntries: includeEntries
        ? clonePluginEntries(plan.eslintPluginEntries)
        : plan.eslintPluginEntries,
    };
    assertNotAborted(signal);
    if (prepare !== undefined) {
      await prepare(plan);
      assertNotAborted(signal);
      await this.#verifyEffectiveConfigs(request, signal);
    }
    return response;
  }

  /**
   * Recheck the original source fingerprints for exactly Go's effective IDs.
   * activateConfigs keeps this check private so adapters cannot accidentally
   * publish a plugin host without validating its source bytes again.
   */
  async #verifyEffectiveConfigs(
    request: ActivateConfigsRequest,
    signal?: AbortSignal,
  ): Promise<void> {
    this.#validateActivationRequest(request);
    const session = this.#sessions.get(request.transactionId);
    if (!session) {
      throw protocolError(
        `unknown transaction ${JSON.stringify(request.transactionId)}`,
      );
    }
    await this.#enqueue(session, async () => {
      assertNotAborted(signal);
      const stored = this.#effectiveCandidates(
        session,
        request.effectiveConfigIds,
      );
      await this.#verifyFingerprints(stored, 'plugin-prepare', signal);
    });
  }

  /** Drop all normalized module state for a committed or aborted transaction. */
  deleteSession(transactionId: string): boolean {
    return this.#sessions.delete(transactionId);
  }

  #validateRequest(request: LoadConfigsRequest): void {
    if (!request || typeof request !== 'object') {
      throw protocolError('load request must be an object');
    }
    if (request.protocolVersion !== CONFIG_DISCOVERY_PROTOCOL_VERSION) {
      throw protocolError(
        `unsupported version ${String(request.protocolVersion)}; expected ${String(CONFIG_DISCOVERY_PROTOCOL_VERSION)}`,
      );
    }
    if (
      typeof request.transactionId !== 'string' ||
      request.transactionId.length === 0
    ) {
      throw protocolError('transactionId must be a non-empty string');
    }
    if (request.loadMode !== 'cached' && request.loadMode !== 'fresh') {
      throw protocolError(`unsupported loadMode ${String(request.loadMode)}`);
    }
    if (
      request.singleThreaded !== undefined &&
      typeof request.singleThreaded !== 'boolean'
    ) {
      throw protocolError('singleThreaded must be a boolean when provided');
    }
    if (!Array.isArray(request.candidates)) {
      throw protocolError('candidates must be an array');
    }
  }

  #validateActivationRequest(request: ActivateConfigsRequest): void {
    if (!request || typeof request !== 'object') {
      throw protocolError('activation request must be an object');
    }
    if (request.protocolVersion !== CONFIG_DISCOVERY_PROTOCOL_VERSION) {
      throw protocolError(
        `unsupported version ${String(request.protocolVersion)}; expected ${String(CONFIG_DISCOVERY_PROTOCOL_VERSION)}`,
      );
    }
    if (
      typeof request.transactionId !== 'string' ||
      request.transactionId.length === 0
    ) {
      throw protocolError('transactionId must be a non-empty string');
    }
    if (!Array.isArray(request.effectiveConfigIds)) {
      throw protocolError('effectiveConfigIds must be an array');
    }
  }

  #getOrCreateSession(
    transactionId: string,
    loadMode: ConfigModuleLoadMode,
    singleThreaded: boolean,
  ): ConfigModuleSession {
    const existing = this.#sessions.get(transactionId);
    if (existing) {
      if (existing.loadMode !== loadMode) {
        throw protocolError(
          `transaction ${JSON.stringify(transactionId)} cannot change loadMode from ${existing.loadMode} to ${loadMode}`,
        );
      }
      if (existing.singleThreaded !== singleThreaded) {
        throw protocolError(
          `transaction ${JSON.stringify(transactionId)} cannot change singleThreaded mode`,
        );
      }
      return existing;
    }
    const session: ConfigModuleSession = {
      loadMode,
      singleThreaded,
      pendingLoads: 0,
      candidatesById: new Map(),
      idByCandidateKey: new Map(),
      operation: Promise.resolve(),
    };
    this.#sessions.set(transactionId, session);
    return session;
  }

  #validateCandidateBatch(
    session: ConfigModuleSession,
    candidates: readonly ConfigModuleCandidate[],
  ): void {
    const ids = new Set<string>();
    const idsByKey = new Map<string, string>();
    for (const candidate of candidates) {
      if (ids.has(candidate.id)) {
        throw protocolError(
          `candidate batch contains duplicate id ${JSON.stringify(candidate.id)}`,
        );
      }
      ids.add(candidate.id);

      const key = candidateKey(candidate);
      const batchOwner = idsByKey.get(key);
      if (batchOwner && batchOwner !== candidate.id) {
        throw protocolError(
          `candidate IDs ${JSON.stringify(batchOwner)} and ${JSON.stringify(candidate.id)} use the same configPath and configDirectory`,
        );
      }
      idsByKey.set(key, candidate.id);

      const existing = session.candidatesById.get(candidate.id);
      if (
        existing &&
        (existing.candidate.configPath !== candidate.configPath ||
          existing.candidate.configDirectory !== candidate.configDirectory)
      ) {
        throw protocolError(
          `candidate id ${JSON.stringify(candidate.id)} changed path or directory within one transaction`,
        );
      }
      const pathOwner = session.idByCandidateKey.get(key);
      if (pathOwner && pathOwner !== candidate.id) {
        throw protocolError(
          `candidate IDs ${JSON.stringify(pathOwner)} and ${JSON.stringify(candidate.id)} use the same configPath and configDirectory`,
        );
      }
    }
  }

  #effectiveCandidates(
    session: ConfigModuleSession,
    effectiveConfigIds: readonly string[],
  ): Array<{ candidate: ConfigModuleCandidate; result: StoredLoadedResult }> {
    const seen = new Set<string>();
    return effectiveConfigIds.map((id) => {
      if (seen.has(id)) {
        throw protocolError(
          `effective config list contains duplicate id ${JSON.stringify(id)}`,
        );
      }
      seen.add(id);
      const candidate = session.candidatesById.get(id);
      if (!candidate) {
        throw protocolError(
          `unknown effective config id ${JSON.stringify(id)}`,
        );
      }
      if (candidate.result.status !== 'loaded') {
        throw protocolError(
          `effective config ${JSON.stringify(id)} did not load successfully`,
        );
      }
      return {
        candidate: candidate.candidate,
        result: candidate.result,
      };
    });
  }

  async #verifyFingerprints(
    stored: ReadonlyArray<{
      candidate: ConfigModuleCandidate;
      result: StoredLoadedResult;
    }>,
    phase: 'load' | 'plugin-prepare',
    signal?: AbortSignal,
  ): Promise<void> {
    const currentFingerprints = await Promise.all(
      stored.map(async ({ candidate }) => {
        const fingerprint = await this.#fingerprint(candidate.configPath);
        return fingerprint;
      }),
    );
    assertNotAborted(signal);
    for (let index = 0; index < stored.length; index++) {
      if (
        currentFingerprints[index] !== stored[index].result.sourceFingerprint
      ) {
        throw new ConfigSourceChangedError(
          stored[index].candidate.configPath,
          phase,
        );
      }
    }
  }

  async #loadCandidate(
    candidate: ConfigModuleCandidate,
    loadMode: ConfigModuleLoadMode,
  ): Promise<StoredLoadResult> {
    // Preserve the stage at which a candidate failed. Besides making catalog
    // failures actionable, this lets CLI/API/LSP distinguish module-loading
    // failures from a module that evaluated but exported an invalid config.
    let failureCode = 'load';
    try {
      const sourceFingerprint = await this.#fingerprint(candidate.configPath);
      const rawConfig = await (loadMode === 'fresh'
        ? this.#loadFresh(candidate.configPath)
        : this.#loadCached(candidate.configPath));
      failureCode = 'invalid';
      const normalized = normalizeConfig(rawConfig);
      const { eslintPluginEntries } = collectPluginMeta([
        {
          configPath: candidate.configPath,
          configDirectory: candidate.configDirectory,
          entries: normalized,
        },
      ]);
      const hasEslintPlugins = eslintPluginEntries.length > 0;
      // This is the cross-process serialization boundary. Keeping one canonical
      // JSON snapshot evaluates getters / `toJSON()` once and isolates session
      // state from caller mutations; `cloneWireEntries` drops Node-only
      // `eslintPlugins` rule lists when building `loadConfigs` wire responses.
      const entriesJSON = JSON.stringify(normalized);
      const afterFingerprint = await this.#fingerprint(candidate.configPath);
      if (sourceFingerprint !== afterFingerprint) {
        throw new ConfigSourceChangedError(candidate.configPath);
      }
      return {
        id: candidate.id,
        status: 'loaded',
        entriesJSON,
        sourceFingerprint: afterFingerprint,
        hasEslintPlugins,
        pluginEntries: hasEslintPlugins
          ? eslintPluginEntries
          : EMPTY_PLUGIN_ENTRIES,
      };
    } catch (error) {
      return {
        id: candidate.id,
        status: 'failed',
        error: errorPayload(error, failureCode),
      };
    }
  }

  async #fingerprint(configPath: string): Promise<string> {
    return fingerprintConfigSource(await this.#readSource(configPath));
  }

  async #enqueue<T>(
    session: ConfigModuleSession,
    operation: () => Promise<T>,
  ): Promise<T> {
    const result = session.operation.then(operation, operation);
    session.operation = result.then(
      () => undefined,
      () => undefined,
    );
    const value = await result;
    return value;
  }
}
