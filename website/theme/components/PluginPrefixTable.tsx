import React from 'react';
import { useI18n } from '@rspress/core/runtime';
import { PLUGIN_REGISTRY } from '../plugin-registry';

const PREFIXED_PLUGINS = PLUGIN_REGISTRY.filter((p) => p.prefix !== '');

/**
 * Renders the table of plugin name → rule key prefix used in the
 * `plugins` configuration field. Core ESLint rules (no prefix) are
 * intentionally excluded.
 */
export const PluginPrefixTable: React.FC = () => {
  const t = useI18n<typeof import('i18n')>();

  return (
    <table>
      <thead>
        <tr>
          <th>{t('pluginTablePlugin')}</th>
          <th>{t('pluginTableRulesPrefix')}</th>
        </tr>
      </thead>
      <tbody>
        {PREFIXED_PLUGINS.map((p) => (
          <tr key={p.prefix}>
            <td>
              <code>{p.prefix}</code>
            </td>
            <td>
              <code>{p.prefix}/*</code>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
};

export default PluginPrefixTable;
