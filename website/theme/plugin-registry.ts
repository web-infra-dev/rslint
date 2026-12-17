/**
 * Metadata for a single plugin. The file declares only string identifiers
 * (no @rslint/core import), so it can be loaded both at build time by Node
 * scripts and at runtime by browser UI components.
 */
export interface PluginPresetMeta {
  /**
   * Dot-path to the preset config object, e.g. `reactPlugin.configs.recommended`.
   */
  name: string;
  /** Human-readable preset description, shown in the docs preset table. */
  description: string;
  /** Simplified Chinese preset description, shown in the zh docs preset table. */
  descriptionZh: string;
}

export interface PluginMeta {
  /**
   * Rule key prefix users write in their rslint config (e.g. `import` for
   * `import/no-self-import`). Empty string for the eslint core group, whose
   * rules carry no prefix. After `@` stripping this also serves as the doc
   * route slug — see {@link groupToRouteSlug}.
   */
  prefix: string;
  /**
   * Join key against `rule.group` in `website/generated/rule-manifest.json`,
   * which mirrors the `PLUGIN_NAME` constant from
   * `internal/plugins/<plugin>/plugin.go` (or the literal `"eslint"` for
   * core rules). Used to look up the prefix / preset / import name that
   * belongs to a manifest entry.
   */
  group: string;
  /** Named preset export from `@rslint/core`, or empty when there is no preset. */
  importName: string;
  /** Presets shipped by this plugin. Empty when the plugin has no preset. */
  presets: PluginPresetMeta[];
}

/**
 * Single source of truth for every supported plugin. Build-time
 * (`plugin-rule-manifest.ts`) and runtime UI (`RuleConfig.tsx`,
 * `PresetTable.tsx`, `PluginPrefixTable.tsx`, `RuleStates/rule.tsx`)
 * all derive their local mappings from this list — add a plugin here
 * once and every consumer picks it up automatically.
 */
export const PLUGIN_REGISTRY: PluginMeta[] = [
  {
    prefix: '',
    group: 'eslint',
    importName: 'js',
    presets: [
      {
        name: 'js.configs.recommended',
        description: 'JavaScript recommended rules',
        descriptionZh: 'JavaScript 推荐规则',
      },
    ],
  },
  {
    prefix: '@typescript-eslint',
    group: '@typescript-eslint',
    importName: 'ts',
    presets: [
      {
        name: 'ts.configs.recommended',
        description: 'TypeScript recommended rules',
        descriptionZh: 'TypeScript 推荐规则',
      },
      {
        name: 'ts.configs.recommendedTypeChecked',
        description: 'TypeScript recommended rules, including typed ones',
        descriptionZh: 'TypeScript 推荐规则（含类型感知规则）',
      },
      {
        name: 'ts.configs.strict',
        description: 'TypeScript recommended rules plus opinionated extras',
        descriptionZh: 'TypeScript 推荐规则及更严格的额外规则',
      },
      {
        name: 'ts.configs.strictTypeChecked',
        description: 'TypeScript strict rules, including typed ones',
        descriptionZh: 'TypeScript 严格规则（含类型感知规则）',
      },
      {
        name: 'ts.configs.stylistic',
        description: 'TypeScript consistency rules',
        descriptionZh: 'TypeScript 代码风格一致性规则',
      },
      {
        name: 'ts.configs.stylisticTypeChecked',
        description: 'TypeScript consistency rules, including typed ones',
        descriptionZh: 'TypeScript 代码风格一致性规则（含类型感知规则）',
      },
    ],
  },
  {
    prefix: 'react',
    group: 'eslint-plugin-react',
    importName: 'reactPlugin',
    presets: [
      {
        name: 'reactPlugin.configs.recommended',
        description: 'React rules',
        descriptionZh: 'React 推荐规则',
      },
    ],
  },
  {
    prefix: 'react-hooks',
    group: 'eslint-plugin-react-hooks',
    importName: 'reactHooksPlugin',
    presets: [
      {
        name: 'reactHooksPlugin.configs.recommended',
        description: 'React Hooks rules',
        descriptionZh: 'React Hooks 推荐规则',
      },
    ],
  },
  {
    prefix: 'import',
    group: 'eslint-plugin-import',
    importName: 'importPlugin',
    presets: [
      {
        name: 'importPlugin.configs.recommended',
        description: 'Import/export rules',
        descriptionZh: '导入与导出相关规则',
      },
    ],
  },
  {
    prefix: 'node',
    group: 'eslint-plugin-node',
    importName: 'nodePlugin',
    presets: [
      {
        name: 'nodePlugin.configs.recommended',
        description: 'Node.js rules for mixed CommonJS and ES modules',
        descriptionZh: '适用于 CommonJS 与 ES 模块混用的 Node.js 规则',
      },
      {
        name: 'nodePlugin.configs.recommendedModule',
        description: 'Node.js rules for ES modules',
        descriptionZh: '适用于 ES 模块的 Node.js 规则',
      },
      {
        name: 'nodePlugin.configs.recommendedScript',
        description: 'Node.js rules for CommonJS',
        descriptionZh: '适用于 CommonJS 的 Node.js 规则',
      },
    ],
  },
  {
    prefix: 'promise',
    group: 'eslint-plugin-promise',
    importName: 'promisePlugin',
    presets: [
      {
        name: 'promisePlugin.configs.recommended',
        description: 'Promise rules',
        descriptionZh: 'Promise 推荐规则',
      },
    ],
  },
  {
    prefix: 'jest',
    group: 'eslint-plugin-jest',
    importName: 'jestPlugin',
    presets: [
      {
        name: 'jestPlugin.configs.all',
        description: 'All supported Jest rules',
        descriptionZh: '全部已支持的 Jest 规则',
      },
      {
        name: 'jestPlugin.configs.recommended',
        description: 'Jest rules',
        descriptionZh: 'Jest 推荐规则',
      },
      {
        name: 'jestPlugin.configs.style',
        description: 'Jest style rules',
        descriptionZh: 'Jest 代码风格规则',
      },
    ],
  },
  {
    prefix: 'rstest',
    group: 'rstest',
    importName: 'rstestPlugin',
    presets: [
      {
        name: 'rstestPlugin.configs.all',
        description: 'All supported Rstest rules',
        descriptionZh: '全部已支持的 Rstest 规则',
      },
      {
        name: 'rstestPlugin.configs.env',
        description: 'Rstest globals',
        descriptionZh: 'Rstest 全局变量预设',
      },
      {
        name: 'rstestPlugin.configs.recommended',
        description: 'Rstest rules',
        descriptionZh: 'Rstest 推荐规则',
      },
      {
        name: 'rstestPlugin.configs.style',
        description: 'Rstest style rules',
        descriptionZh: 'Rstest 代码风格规则',
      },
    ],
  },
  {
    prefix: 'unicorn',
    group: 'eslint-plugin-unicorn',
    importName: 'unicornPlugin',
    presets: [
      {
        name: 'unicornPlugin.configs.recommended',
        description: 'Unicorn rules',
        descriptionZh: 'Unicorn 推荐规则',
      },
    ],
  },
  {
    prefix: 'jsx-a11y',
    group: 'eslint-plugin-jsx-a11y',
    importName: 'jsxA11yPlugin',
    presets: [
      {
        name: 'jsxA11yPlugin.configs.recommended',
        description: 'JSX a11y rules',
        descriptionZh: 'JSX 无障碍（a11y）推荐规则',
      },
    ],
  },
];

/** One row per preset, with the parent plugin fields attached. */
export type PluginPresetEntry = PluginMeta & PluginPresetMeta;

/** Expand each plugin into one entry per preset (for preset tables, manifest, etc.). */
export function expandPluginPresets(
  registry: PluginMeta[] = PLUGIN_REGISTRY,
): PluginPresetEntry[] {
  return registry.flatMap((plugin) =>
    plugin.presets.map((preset) => ({ ...plugin, ...preset })),
  );
}

/**
 * Convert a manifest plugin group (the value of `PLUGIN_NAME` in
 * `internal/plugins/<plugin>/plugin.go`) to the slug used as the
 * `/rules/<slug>/` URL segment, the sidebar directory name, and the
 * sidebar label.
 *
 * Resolution order:
 *   1. Look up the matching {@link PLUGIN_REGISTRY} entry and reuse its
 *      `prefix` (the same identifier users write in their rslint config,
 *      e.g. `import` / `jest` / `react-hooks`). This keeps doc URLs,
 *      sidebar labels, and rule keys in sync.
 *   2. Fall back to the raw `group` for unregistered plugins or for
 *      entries whose `prefix` is empty (the eslint core group).
 *   3. Strip a leading `@` so scoped names like `@typescript-eslint`
 *      produce `typescript-eslint`.
 */
export function groupToRouteSlug(group: string): string {
  const meta = PLUGIN_REGISTRY.find((p) => p.group === group);
  return (meta?.prefix || group).replace(/^@/, '');
}
