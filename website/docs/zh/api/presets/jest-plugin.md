---
description: '使用 Rslint 内置的 jestPlugin 预设检查 Jest 测试代码，包含已支持的 eslint-plugin-jest 29.x 规则和 Jest 全局变量。'
---

# jestPlugin

`jestPlugin` 是 Rslint 内置的 [`eslint-plugin-jest` 29.x](https://github.com/jest-community/eslint-plugin-jest/tree/v29.16.0) 实现，用于检查 Jest 测试代码。各预设沿用上游对应的 flat config，但仅启用已支持的规则。

```ts
import { defineConfig, jestPlugin } from '@rslint/core';

export default defineConfig([
  {
    ...jestPlugin.configs.recommended,
    files: ['**/*.{test,spec}.{js,mjs,jsx,ts,tsx,mts}'],
  },
]);
```

`jestPlugin.configs.recommended` 未设置 `files` 字段，默认会匹配所有文件，因此上例额外指定了 `files`，使其仅对 `*.test.*` 和 `*.spec.*` 测试文件生效。

所有预设都已包含 Jest 全局变量，无需手动配置。

## 预设 \{#presets}

| 预设                             | 说明              | 规则列表                                                    | 上游配置                                                                                                                             |
| -------------------------------- | ----------------- | ----------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `jestPlugin.configs.all`         | 全部 Jest 规则    | [查看规则 →](/rules/?preset=jestPlugin.configs.all)         | [`eslint-plugin-jest` `configs["flat/all"]`](https://github.com/jest-community/eslint-plugin-jest/tree/v29.16.0#all)                 |
| `jestPlugin.configs.recommended` | Jest 推荐规则     | [查看规则 →](/rules/?preset=jestPlugin.configs.recommended) | [`eslint-plugin-jest` `configs["flat/recommended"]`](https://github.com/jest-community/eslint-plugin-jest/tree/v29.16.0#recommended) |
| `jestPlugin.configs.style`       | Jest 代码风格规则 | [查看规则 →](/rules/?preset=jestPlugin.configs.style)       | [`eslint-plugin-jest` `configs["flat/style"]`](https://github.com/jest-community/eslint-plugin-jest/tree/v29.16.0#style)             |

关于如何选择和组合预设，详见[规则与预设](/config/rules-and-presets)。
