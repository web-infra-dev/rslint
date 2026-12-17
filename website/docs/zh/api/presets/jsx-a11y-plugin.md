---
description: '使用 Rslint 内置的 jsxA11yPlugin 预设，配置已支持的 JSX 无障碍（a11y）规则。'
---

# jsxA11yPlugin

`jsxA11yPlugin` 内置了 [`eslint-plugin-jsx-a11y` 6.x](https://github.com/jsx-eslint/eslint-plugin-jsx-a11y/tree/v6.10.2) 中 Rslint 当前支持的 JSX 无障碍（a11y）规则，预设对齐上游 `flatConfigs.recommended`。

```ts
import { defineConfig, jsxA11yPlugin } from '@rslint/core';

export default defineConfig([jsxA11yPlugin.configs.recommended]);
```

## 预设 \{#presets}

| 预设                                | 说明                   | 规则列表                                                       | 对应上游配置                                                                                                                              |
| ----------------------------------- | ---------------------- | -------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| `jsxA11yPlugin.configs.recommended` | JSX 无障碍（a11y）规则 | [查看规则 →](/rules/?preset=jsxA11yPlugin.configs.recommended) | [`eslint-plugin-jsx-a11y` `flatConfigs.recommended`](https://github.com/jsx-eslint/eslint-plugin-jsx-a11y/tree/v6.10.2#shareable-configs) |

如何选择和叠加预设，请参考[规则与预设](/config/rules-and-presets)。
