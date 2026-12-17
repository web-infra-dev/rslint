---
description: '使用 globalIgnores 在 Rslint 扁平配置中创建全局忽略条目，排除无需检查的文件。'
---

# globalIgnores

`globalIgnores` 用于创建扁平配置（flat config）的忽略条目，让传入的 glob 模式对整份配置生效。

## 使用示例 \{#example}

```ts
import { defineConfig, globalIgnores, js } from '@rslint/core';

export default defineConfig([
  globalIgnores(['**/dist/**', '**/coverage/**']),
  js.configs.recommended,
]);
```

## 行为说明 \{#behavior}

`globalIgnores` 返回的配置条目只包含 `ignores` 字段，因此属于全局忽略，而不是条目级忽略。参数必须是非空数组，否则会抛出 `TypeError`。

具体的 glob 匹配和目录遍历规则，请查看 [`ignores`](/config/ignoring-files) 文档。
