---
description: 'Rslint 内置的 unicornPlugin 预设，用于配置已支持的 Unicorn 规则。'
---

# unicornPlugin

`unicornPlugin` 提供 Rslint 当前已内置的 [`eslint-plugin-unicorn` 73.x](https://github.com/sindresorhus/eslint-plugin-unicorn/tree/v73.0.0) 规则，`unicornPlugin.configs.recommended` 预设沿用上游的 `recommended` 配置。

```ts
import { defineConfig, unicornPlugin } from '@rslint/core';

export default defineConfig([unicornPlugin.configs.recommended]);
```

## 预设 \{#presets}

| 预设                                | 说明             | 规则列表                                                       | 对应上游配置                                                                                                                           |
| ----------------------------------- | ---------------- | -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `unicornPlugin.configs.recommended` | Unicorn 推荐规则 | [查看规则 →](/rules/?preset=unicornPlugin.configs.recommended) | [`eslint-plugin-unicorn` `configs.recommended`](https://github.com/sindresorhus/eslint-plugin-unicorn/tree/v73.0.0#recommended-config) |

如何选择和叠加预设，详见[规则与预设](/config/rules-and-presets)。
