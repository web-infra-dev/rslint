---
description: '使用 Rslint 的 nodePlugin 预设配置 Node.js 代码检查，支持 CommonJS 和 ES 模块，内置规则统一采用 node/* 前缀。'
---

# nodePlugin

`nodePlugin` 是 Rslint 对 [`eslint-plugin-n` 18.x](https://github.com/eslint-community/eslint-plugin-n/tree/v18.3.0) 已支持规则的内置实现，统一采用 `node/*` 前缀，而非原插件的 `n/*`。

```ts
import { defineConfig, nodePlugin } from '@rslint/core';

export default defineConfig([nodePlugin.configs.recommended]);
```

## 预设 \{#presets}

以下预设采用小驼峰命名，与 `eslint-plugin-n` 的对应关系如下：

| 预设                                   | 说明                                        | 规则列表                                                          | 对应配置                                                                                                                                                |
| -------------------------------------- | ------------------------------------------- | ----------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `nodePlugin.configs.recommended`       | 支持 CommonJS 和 ES 模块混用的 Node.js 规则 | [查看规则 →](/rules/?preset=nodePlugin.configs.recommended)       | [`eslint-plugin-n` `configs.recommended`](https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/configs/recommended.js)                  |
| `nodePlugin.configs.recommendedModule` | 适用于 ES 模块的 Node.js 规则               | [查看规则 →](/rules/?preset=nodePlugin.configs.recommendedModule) | [`eslint-plugin-n` `configs['recommended-module']`](https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/configs/recommended-module.js) |
| `nodePlugin.configs.recommendedScript` | 适用于 CommonJS 的 Node.js 规则             | [查看规则 →](/rules/?preset=nodePlugin.configs.recommendedScript) | [`eslint-plugin-n` `configs['recommended-script']`](https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/configs/recommended-script.js) |

`recommended` 会从 `process.cwd()` 向上查找最近的有效 `package.json` 以确定默认模块类型，并始终将 `.mjs` 视为 ES 模块、`.cjs` 视为 CommonJS。[`Rslint`](/api/rslint) API 的 `cwd` 选项不会改变 `package.json` 的查找起点；如果进程工作目录与目标项目目录不一致，请直接使用 `recommendedModule` 或 `recommendedScript`。

关于如何选择和叠加预设，详见[规则与预设](/config/rules-and-presets)。
