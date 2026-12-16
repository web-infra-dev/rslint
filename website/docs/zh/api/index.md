---
description: '@rslint/core API 概览，包含配置工具、规则预设、插件和 Rslint 类。'
---

# API 概览 \{#api-overview}

`@rslint/core` 提供编写扁平配置（flat config）的工具和预设，以及用于在代码中直接运行检查的 `Rslint` 类：

```ts
import { Rslint, defineConfig, globalIgnores, js, ts } from '@rslint/core';
```

## 配置 API \{#configuration-api}

使用这些工具可以直接编写扁平配置，无需手写底层配置对象。

| API                                                  | 说明                                         |
| ---------------------------------------------------- | -------------------------------------------- |
| [`defineConfig`](/api/configuration/define-config)   | 类型安全的配置定义函数，运行时直接返回原配置 |
| [`globalIgnores`](/api/configuration/global-ignores) | 创建全局忽略配置项                           |
| [`globals`](/api/configuration/globals)              | 各运行环境的全局变量集合（按需加载）         |

## 插件 API \{#plugin-api}

以下 API 用于配置 Rslint 内置的规则集和插件。这些规则均已编译进 Rslint，无需额外安装对应的 ESLint 插件。

下表各页面列出了规则所基于的上游项目，以及各预设对应的上游配置。这种对应仅作兼容参考，并非完全一致——Rslint 预设只包含当前已支持的规则，并可能针对原生运行时做适配。

| API                                                   | 说明                                |
| ----------------------------------------------------- | ----------------------------------- |
| [`js`](/api/presets/js)                               | JavaScript                          |
| [`ts`](/api/presets/ts)                               | TypeScript 基础、严格和代码风格预设 |
| [`reactPlugin`](/api/presets/react-plugin)            | React                               |
| [`reactHooksPlugin`](/api/presets/react-hooks-plugin) | React Hooks                         |
| [`importPlugin`](/api/presets/import-plugin)          | 模块导入                            |
| [`nodePlugin`](/api/presets/node-plugin)              | Node.js                             |
| [`promisePlugin`](/api/presets/promise-plugin)        | Promise                             |
| [`jestPlugin`](/api/presets/jest-plugin)              | Jest                                |
| [`rstestPlugin`](/api/presets/rstest-plugin)          | Rstest                              |
| [`unicornPlugin`](/api/presets/unicorn-plugin)        | Unicorn                             |
| [`jsxA11yPlugin`](/api/presets/jsx-a11y-plugin)       | JSX 无障碍                          |

## JavaScript API

用于在兼容 Node.js 的运行时中直接调用 Rslint。常见用法见 [JavaScript API 指南](/guide/js-api)，完整 API 见下方的 `Rslint` 文档。

| API                     | 说明                                          |
| ----------------------- | --------------------------------------------- |
| [`Rslint`](/api/rslint) | ESLint 风格的类，可检查本地文件或内存中的源码 |
