---
description: '使用 Rslint 内置的 reactHooksPlugin 预设，启用当前支持的 React Hooks 规则。'
---

# reactHooksPlugin

`reactHooksPlugin` 是 [`eslint-plugin-react-hooks` 7.x](https://react.dev/reference/eslint-plugin-react-hooks) 的 Rslint 内置实现，其预设按上游 Flat Config 的 `recommended` 配置启用当前支持的规则。

```ts
import { defineConfig, reactHooksPlugin } from '@rslint/core';

export default defineConfig([reactHooksPlugin.configs.recommended]);
```

## 预设 \{#presets}

| 预设                                   | 说明                 | 规则列表                                                          | 上游配置                                                                                                                                                                                           |
| -------------------------------------- | -------------------- | ----------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `reactHooksPlugin.configs.recommended` | React Hooks 推荐规则 | [查看规则 →](/rules/?preset=reactHooksPlugin.configs.recommended) | [`eslint-plugin-react-hooks` `configs.flat.recommended`](https://github.com/facebook/react/tree/eslint-plugin-react-hooks%407.1.1/packages/eslint-plugin-react-hooks#flat-config-eslintconfigjsts) |

关于如何选择和组合预设，详见[规则与预设](/config/rules-and-presets)。
