---
description: '使用 Rslint 内置的 promisePlugin 预设，配置已支持的 Promise 规则。'
---

# promisePlugin

`promisePlugin` 是 Rslint 内置的 [`eslint-plugin-promise` 7.x](https://github.com/eslint-community/eslint-plugin-promise/tree/v7.3.0) 插件。在已支持的规则范围内，其预设与上游的 Flat Config 推荐配置（`configs["flat/recommended"]`）保持一致。

```ts
import { defineConfig, promisePlugin } from '@rslint/core';

export default defineConfig([promisePlugin.configs.recommended]);
```

## 预设 \{#presets}

| 预设                                | 说明             | 规则列表                                                       | 上游配置                                                                                                                             |
| ----------------------------------- | ---------------- | -------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `promisePlugin.configs.recommended` | Promise 推荐规则 | [查看规则 →](/rules/?preset=promisePlugin.configs.recommended) | [`eslint-plugin-promise` `configs["flat/recommended"]`](https://github.com/eslint-community/eslint-plugin-promise/tree/v7.3.0#usage) |

想了解如何选择和叠加预设，可以参考[规则与预设](/config/rules-and-presets)。
