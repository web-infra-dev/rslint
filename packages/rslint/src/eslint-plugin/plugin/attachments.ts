/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/** Resolve the matching Go producer's frame attachments, inline bytes, and batch option tables. */
import type { ByteInput, SharedBytes } from '../../native/types.js';
import type {
  EslintPluginLintRequest,
  NativeEslintPluginLintRequest,
  ResolvedEslintPluginLintRequest,
} from './plugin-lint-protocol.js';

const internedEnvKeys = new WeakMap<object, string>();
let nextLocalEnvKey = 0;

/**
 * Look up the stable interning key associated with a deduplicated
 * `languageOptions` or `settings` table entry resolved by
 * {@link resolvePluginAttachments}. Returns `undefined` for non-table inline
 * values so public callers and tests keep whole-task cloning untouched.
 */
export function getInternedEnvKey(value: unknown): string | undefined {
  if (value === null || typeof value !== 'object') return undefined;
  return internedEnvKeys.get(value);
}

function registerTableKeys(
  table: readonly unknown[] | undefined,
  ids: readonly string[] | undefined,
  prefix: 'l' | 's',
): void {
  if (table === undefined) return;
  if (!Array.isArray(table)) {
    throw new Error(
      `invalid plugin ${prefix === 'l' ? 'languageOptions' : 'settings'} table`,
    );
  }
  for (let i = 0; i < table.length; i++) {
    const entry = table[i];
    if (entry === null || typeof entry !== 'object') continue;
    const wireId = ids?.[i];
    const key =
      typeof wireId === 'string' && wireId.length > 0
        ? `${prefix}:${wireId}`
        : `${prefix}:local:${++nextLocalEnvKey}`;
    internedEnvKeys.set(entry, key);
  }
}

function resolveTableEntry<T>(
  table: readonly T[] | undefined,
  index: number,
  label: string,
): T {
  if (
    !Array.isArray(table) ||
    !Number.isInteger(index) ||
    index < 0 ||
    index >= table.length
  ) {
    throw new Error(`invalid plugin ${label} table index: ${String(index)}`);
  }
  return table[index];
}

export function resolvePluginAttachments(
  input: EslintPluginLintRequest | NativeEslintPluginLintRequest,
  attachments: readonly ByteInput[] = [],
): ResolvedEslintPluginLintRequest {
  const native = input as NativeEslintPluginLintRequest;
  const {
    languageOptionsTable,
    languageOptionsIds,
    settingsTable,
    settingsIds,
    ...restReq
  } = native;
  registerTableKeys(languageOptionsTable, languageOptionsIds, 'l');
  registerTableKeys(settingsTable, settingsIds, 's');

  return {
    ...restReq,
    files: native.files.map(
      ({
        frame,
        frameAttachment,
        languageOptionsIndex,
        settingsIndex,
        ...rest
      }) => {
        const resolvedLanguageOptions =
          languageOptionsIndex !== undefined
            ? resolveTableEntry(
                languageOptionsTable,
                languageOptionsIndex,
                'languageOptions',
              )
            : rest.languageOptions;
        const resolvedSettings =
          settingsIndex !== undefined
            ? resolveTableEntry(settingsTable, settingsIndex, 'settings')
            : rest.settings;
        return {
          ...rest,
          languageOptions: resolvedLanguageOptions,
          settings: resolvedSettings,
          frame:
            frameAttachment === undefined
              ? Buffer.from(frame, 'base64')
              : (attachments[frameAttachment] as Uint8Array | SharedBytes),
        };
      },
    ),
  };
}
