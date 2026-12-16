---
description: '使用 Rslint 内置的 reactPlugin 预设，启用已支持的 React 规则。'
---

# reactPlugin

`reactPlugin` 提供 Rslint 内置实现的 [`eslint-plugin-react` 7.x](https://github.com/jsx-eslint/eslint-plugin-react/tree/v7.37.5) 规则。其预设沿用上游 Flat Config 的 `recommended` 配置，启用其中已支持的规则。

```ts
import { defineConfig, reactPlugin } from '@rslint/core';

export default defineConfig([reactPlugin.configs.recommended]);
```

## 预设 \{#presets}

| 预设                              | 说明           | 规则列表                                                     | 来源                                                                                                                            |
| --------------------------------- | -------------- | ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------- |
| `reactPlugin.configs.recommended` | React 推荐规则 | [查看规则 →](/rules/?preset=reactPlugin.configs.recommended) | [`eslint-plugin-react` `configs.flat.recommended`](https://github.com/jsx-eslint/eslint-plugin-react/tree/v7.37.5#flat-configs) |

想了解如何选择和叠加预设，可查看[规则与预设](/config/rules-and-presets)。
