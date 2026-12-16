---
description: '使用 Rslint 内置的 importPlugin 预设，配置 eslint-plugin-import 2.x 中已支持的导入导出规则。'
---

# importPlugin

`importPlugin` 提供 Rslint 内置的 [`eslint-plugin-import` 2.x](https://github.com/import-js/eslint-plugin-import/tree/v2.32.0) 导入导出规则。`importPlugin.configs.recommended` 对应上游的 `flatConfigs.recommended`，启用其中已支持的规则。

```ts
import { defineConfig, importPlugin } from '@rslint/core';

export default defineConfig([importPlugin.configs.recommended]);
```

## 预设 \{#presets}

| 预设                               | 说明             | 规则列表                                                      | 对应上游配置                                                                                                                                    |
| ---------------------------------- | ---------------- | ------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| `importPlugin.configs.recommended` | 模块导入导出规则 | [查看规则 →](/rules/?preset=importPlugin.configs.recommended) | [`eslint-plugin-import` `flatConfigs.recommended`](https://github.com/import-js/eslint-plugin-import/tree/v2.32.0#config---flat-eslintconfigjs) |

如何选择和组合预设，请参考[规则与预设](/config/rules-and-presets)。
