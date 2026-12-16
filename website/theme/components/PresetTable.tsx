import React from 'react';
import { useI18n, useLang } from '@rspress/core/runtime';
import { CodeBlockRuntime, Link } from '@rspress/core/theme';
import { expandPluginPresets } from '../plugin-registry';
import { useI18nUrl } from './utils';

const PRESET_PLUGINS = expandPluginPresets();

/**
 * Renders the table of every recommended preset shipped by `@rslint/core`,
 * each row linking to the rules explorer filtered by that preset.
 */
export const PresetTable: React.FC = () => {
  const t = useI18n<typeof import('i18n')>();
  const lang = useLang();
  const tUrl = useI18nUrl();

  return (
    <table>
      <thead>
        <tr>
          <th>{t('presetTablePreset')}</th>
          <th>{t('presetTableDescription')}</th>
          <th>{t('presetTableViewRules')}</th>
        </tr>
      </thead>
      <tbody>
        {PRESET_PLUGINS.map((p) => (
          <tr key={p.name}>
            <td>
              <code>{p.name}</code>
            </td>
            <td>{lang === 'zh' ? p.descriptionZh : p.description}</td>
            <td>
              <Link href={tUrl(`/rules/?preset=${p.name}`)}>
                {t('presetTableViewRulesLink')}
              </Link>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
};

/**
 * Renders an `import { … } from '@rslint/core'` snippet that pulls in
 * `defineConfig` and every preset export listed in {@link PLUGIN_REGISTRY}.
 */
export const PresetImportSnippet: React.FC = () => {
  const importNames = [...new Set(PRESET_PLUGINS.map((p) => p.importName))];
  const names = ['defineConfig', ...importNames];
  const code = `import {\n${names.map((n) => `  ${n},`).join('\n')}\n} from '@rslint/core';\n`;
  return <CodeBlockRuntime lang="ts" code={code} />;
};

export default PresetTable;
