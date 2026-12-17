---
description: '使用 rstestPlugin 预设配置 Rstest 检查规则，适用于独立测试文件和源码内联测试。'
---

# rstestPlugin

`rstestPlugin` 包含 Rslint 内置的 [Rstest 规则](/rules/?group=rstest)。启用 `recommended` 预设，就能发现测试定义、断言、Mock 和快照中的常见错误。

## 用法 \{#usage}

### 独立测试文件 \{#dedicated-test-files}

如果项目的测试都写在独立的 `test` 或 `spec` 文件里，可以通过 `files` 让预设只对这些文件生效：

```ts
import { defineConfig, rstestPlugin } from '@rslint/core';

export default defineConfig([
  {
    ...rstestPlugin.configs.recommended,
    files: ['**/*.{test,spec}.{js,mjs,jsx,ts,tsx,mts}'],
  },
]);
```

### 源码内联测试 \{#in-source-tests}

使用 Rstest 的[源码内联测试](https://rstest.rs/config/test/include-source)时，测试直接写在业务代码里，并通过 `import.meta.rstest` 获取测试 API。这时无需设置 `files`，直接将预设作用于所有待检查文件，即可同时覆盖独立测试文件和源码内联测试：

```ts
import { defineConfig, rstestPlugin } from '@rslint/core';

export default defineConfig([rstestPlugin.configs.recommended]);
```

直接导入测试 API 或使用 `import.meta.rstest` 时，无需在 Rslint 中配置全局变量。

Rstest 默认不注入全局 API，规则预设本身也不声明全局变量。如果在 Rstest 中开启了 `globals` 选项，需要把独立的 `env` 预设与规则预设搭配使用：

```ts
import { defineConfig, rstestPlugin } from '@rslint/core';

export default defineConfig([
  rstestPlugin.configs.env,
  rstestPlugin.configs.recommended,
]);
```

除 `recommended` 外，还提供以下规则预设：

- **`style` 预设**：包含 Jest、Vitest 和 Rstest 通用的代码风格规则，即 `prefer-to-be`、`prefer-to-contain` 和 `prefer-to-have-length`。
- **`all` 预设**：涵盖 Rslint 当前支持的全部 Rstest 规则。与 `@vitest/eslint-plugin` 对应的规则沿用该插件的级别（相互冲突的保持关闭），其余 Rstest 规则设为 `warn`。

### Rstack CLI 项目 \{#rstack-cli-projects}

`rstack/test` 重新导出了 Rstest 的测试 API，[Rstack CLI](https://rstack.rs/) 项目通常从这里导入。所有 Rstest 规则都同时识别 `rstack/test` 和 `@rstest/core`，无需额外配置，同一文件中单独使用或混用都可以：

```ts
import { describe, expect, test } from 'rstack/test';
```

### 按测试类型分别配置 \{#configure-test-types-separately}

如果想给独立测试文件和源码内联测试设置不同的规则，可以拆成两条配置，通过 `files` 区分范围：一条匹配 `test` 和 `spec` 文件，另一条复用 Rstest [`includeSource`](https://rstest.rs/config/test/include-source) 中的路径模式。

## 预设 \{#presets}

| 预设                               | 说明                                  | 查看规则                                                      |
| ---------------------------------- | ------------------------------------- | ------------------------------------------------------------- |
| `rstestPlugin.configs.all`         | 全部 Rstest 规则（其中 5 条默认关闭） | [查看规则 →](/rules/?preset=rstestPlugin.configs.all)         |
| `rstestPlugin.configs.env`         | 声明 Rstest 全局变量                  |                                                               |
| `rstestPlugin.configs.recommended` | Rstest 推荐规则                       | [查看规则 →](/rules/?preset=rstestPlugin.configs.recommended) |
| `rstestPlugin.configs.style`       | Rstest 代码风格规则                   | [查看规则 →](/rules/?preset=rstestPlugin.configs.style)       |

如何选择和叠加预设，请参考[规则与预设](/config/rules-and-presets)。
