---
description: '使用 Rslint 的 js 预设启用已支持的 ESLint 核心规则，并了解与 ESLint 的差异。'
---

# js

`js` 提供 Rslint 已内置的 [ESLint 10.x 核心规则](https://eslint.org/docs/v10.x/rules/)预设，配置基于 `@eslint/js` 10.x。

```ts
import { defineConfig, js } from '@rslint/core';

export default defineConfig([js.configs.recommended]);
```

## 预设 \{#presets}

| 预设                     | 说明                | 规则列表                                            | 来源                                                                                                                               |
| ------------------------ | ------------------- | --------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| `js.configs.recommended` | JavaScript 推荐规则 | [查看规则 →](/rules/?preset=js.configs.recommended) | [`@eslint/js` `configs.recommended`](https://eslint.org/docs/v10.x/use/configure/migration-guide#predefined-and-shareable-configs) |

关于如何选择和组合预设，请查看[规则与预设](/config/rules-and-presets)。

## 与 ESLint 的差异 \{#differences-from-eslint}

与 `@eslint/js` 的同名预设不同，`js.configs.recommended` 刻意不包含 `no-undef` 规则。

使用 `no-undef` 需要在配置中完整声明浏览器、Node.js 等环境的全局变量，但通用预设无法预知各文件的运行环境。如果默认启用，在补全环境配置前，正常的全局变量就会被误报。

如需启用 `no-undef`，请先为目标文件声明对应的全局变量：

```ts
import { defineConfig, globals, js } from '@rslint/core';

export default defineConfig([
  js.configs.recommended,
  {
    files: ['src/**/*.{js,jsx}'],
    languageOptions: {
      globals: {
        ...globals.browser,
      },
    },
    rules: {
      'no-undef': 'error',
    },
  },
]);
```
