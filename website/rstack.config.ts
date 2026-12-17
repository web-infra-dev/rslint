import path from 'node:path';
import { pluginNodePolyfill } from '@rsbuild/plugin-node-polyfill';
import { pluginSass } from '@rsbuild/plugin-sass';
import { define } from 'rstack';
import { pluginGoogleAnalytics } from 'rsbuild-plugin-google-analytics';
import { pluginOpenGraph } from 'rsbuild-plugin-open-graph';
import { pluginFontOpenSans } from 'rspress-plugin-font-open-sans';
import { pluginRuleManifest } from './plugin-rule-manifest.ts';

const siteUrl = 'https://rslint.rs';
const logo = 'https://assets.rspack.rs/rslint/rslint-logo.svg';
const ogImage = 'https://assets.rspack.rs/rslint/rslint-og-image.png';
const description = 'The high-performance TypeScript linter';
const zhDescription = '高性能、原生支持类型检查的 TypeScript 代码检查工具';

define.doc({
  siteOrigin: siteUrl,
  title: 'Rslint',
  icon: logo,
  logo,
  logoText: 'Rslint',
  lang: 'en',
  locales: [
    {
      lang: 'en',
      label: 'English',
      description,
    },
    {
      lang: 'zh',
      label: '简体中文',
      description: zhDescription,
    },
  ],
  languageParity: {
    enabled: true,
    exclude: ['playground'],
  },
  route: {
    // exclude document fragments from routes
    exclude: ['**/zh/shared/**', '**/en/shared/**', './theme'],
  },
  globalStyles: path.join(import.meta.dirname, 'styles/index.css'),
  themeConfig: {
    llmsUI: {
      placement: 'outline',
    },
    socialLinks: [
      {
        icon: 'github',
        mode: 'link',
        content: 'https://github.com/web-infra-dev/rslint',
      },
      {
        icon: 'x',
        mode: 'link',
        content: 'https://twitter.com/rspack_dev',
      },
      {
        icon: 'discord',
        mode: 'link',
        content: 'https://discord.gg/XsaKEEk4mW',
      },
    ],
  },
  plugins: [pluginRuleManifest(), pluginFontOpenSans()],
  builderConfig: {
    output: {
      module: true,
    },
    tools: {
      rspack(config) {
        config.ignoreWarnings = [
          {
            module: /(editorSimpleWorker|typescript)\.js/,
          },
        ];
      },
    },
    plugins: [
      pluginNodePolyfill({
        include: ['buffer'],
        globals: {
          Buffer: false,
          process: false,
        },
      }),
      pluginSass(),
      pluginGoogleAnalytics({
        // cspell:disable-next-line
        id: 'G-9WKFF5YJXQ',
      }),
      pluginOpenGraph({
        title: 'Rslint',
        type: 'website',
        url: siteUrl,
        image: ogImage,
        description,
        twitter: {
          site: '@rspack_dev',
          card: 'summary_large_image',
          image: ogImage,
        },
      }),
    ],
  },
});
