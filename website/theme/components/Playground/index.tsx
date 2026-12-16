import { useHead, useI18n, useLang } from '@rspress/core/runtime';
import React, { useEffect, useState } from 'react';

type PlaygroundComponent = React.ComponentType;

const PLAYGROUND_SSG_MARKDOWN = `
# Playground

The Rslint Playground is an interactive browser-only tool for trying rules, editing configuration, viewing diagnostics, and inspecting AST output.

Open this page in a browser to use the editor and result panels.
`;

const PLAYGROUND_SSG_MARKDOWN_ZH = `
# Playground

Rslint Playground 是运行在浏览器中的交互式在线演练场，可用于试用规则、编辑配置、查看诊断结果以及检查 AST 输出。

请在浏览器中打开此页面以使用代码编辑器和结果面板。
`;

const Playground: React.FC = () => {
  const t = useI18n<typeof import('i18n')>();
  const lang = useLang();
  useHead({ title: t('playgroundTitle') });

  if (import.meta.env.SSG_MD) {
    return lang === 'zh' ? PLAYGROUND_SSG_MARKDOWN_ZH : PLAYGROUND_SSG_MARKDOWN;
  }

  const [Component, setComponent] = useState<PlaygroundComponent | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;

    import('./Client')
      .then((mod) => {
        if (!cancelled) {
          setComponent(() => mod.default);
        }
      })
      .catch((err) => {
        if (!cancelled) {
          setError(err instanceof Error ? err.message : String(err));
        }
      });

    return () => {
      cancelled = true;
    };
  }, []);

  if (error) {
    return (
      <div className="playground-container">
        <div className="playground-loading">
          {t('playgroundLoadError')} {error}
        </div>
      </div>
    );
  }

  if (!Component) {
    return null;
  }

  return <Component />;
};

export default Playground;
