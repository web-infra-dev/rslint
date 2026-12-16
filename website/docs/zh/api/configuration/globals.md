---
description: '使用 @rslint/core 导出的 globals，在 Rslint 中配置和组合不同 JavaScript 环境的预定义全局变量。'
---

# globals

`globals` 提供 [`globals`](https://www.npmjs.com/package/globals) 包中所有环境的全局变量（版本由 Rslint 锁定）。各环境仅在首次访问对应属性（如 `globals.browser`）时加载并缓存，因此导入 `@rslint/core` 不会一次性解析全部数据。

## 使用示例 \{#example}

```ts
import { defineConfig, globals } from '@rslint/core';

export default defineConfig([
  {
    files: ['src/client/**'],
    languageOptions: {
      globals: globals.browser,
    },
  },
  {
    files: ['scripts/**'],
    languageOptions: {
      globals: globals.node,
    },
  },
]);
```

## 组合多个环境 \{#composing-environments}

使用对象展开（`...`）即可合并多个环境和自定义全局变量：

```ts
languageOptions: {
  globals: {
    ...globals.browser,
    ...globals.worker,
    BUILD_ID: 'readonly',
  },
}
```

各环境中的取值与 `globals` 包一致：`false` 表示只读，`true` 表示可写。所有支持的权限值、覆盖规则及 TypeScript 相关行为，详见 [`languageOptions.globals`](/config/language-options#languageoptionsglobals)。
