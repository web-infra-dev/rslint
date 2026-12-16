---
description: '使用 defineConfig 编写类型安全的 Rslint 扁平配置：提供 TypeScript 自动补全和类型检查，运行时原样返回配置。'
---

# defineConfig

`defineConfig` 用于编写类型安全的 Rslint 扁平配置（flat config），运行时原样返回传入的配置。

所有配置项及详细指南请参见[配置概览](/config/)。

## 使用示例 \{#example}

```ts
import { defineConfig, js, ts } from '@rslint/core';

export default defineConfig([
  js.configs.recommended,
  ts.configs.recommended,
  {
    files: ['src/**/*.ts'],
    rules: {
      '@typescript-eslint/no-explicit-any': 'error',
    },
  },
]);
```

## 行为说明 \{#behavior}

`defineConfig` 提供 TypeScript 自动补全和类型检查；运行时不会加载、规范化或合并配置，也不会展平嵌套数组。这些操作都会在 Rslint 加载导出的配置数组时执行。

扁平配置以数组形式组织配置条目；包含多条配置的预设也可以直接放入其中，无需用 `...` 手动展开。
