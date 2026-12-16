---
description: '介绍如何编写 Rslint 的 JS/TS 扁平配置文件，包括自动查找、路径解析、合并规则和旧版 JSON 配置迁移。'
---

# 配置文件 \{#configuration-file}

Rslint 的配置文件是 JS/TS 模块，采用扁平配置（flat config）数组格式，与 ESLint v10 保持一致。

## 支持的文件名 \{#supported-filenames}

自动查找配置文件时，Rslint 会按以下顺序检查：

1. `rslint.config.js`
2. `rslint.config.mjs`
3. `rslint.config.ts`
4. `rslint.config.mts`

Rslint 不会自动查找 `.cjs` 或 `.cts` 配置文件；如需使用，可通过 `--config` 参数或 API 选项 `overrideConfigFile` 手动指定。

## 配置文件查找 \{#config-discovery}

运行 `rslint` 时，Rslint 会从目标文件或目录开始，沿目录树**向上**逐级查找配置文件，直到文件系统根目录。它会优先使用离目标最近且加载成功的一份；如果加载失败，则自动回退到上层目录中的可用配置。

- `rslint src/foo.ts`：从 `src/` 开始向上查找
- `rslint src/`：从 `src/` 开始向上查找
- `rslint`（无参数）：从当前工作目录开始向上查找

在 Monorepo 中，文件会根据所在目录自动匹配对应的配置文件：

```text
monorepo/
├── rslint.config.ts              ← 根目录配置
├── packages/
│   ├── foo/
│   │   ├── rslint.config.ts      ← 用于 foo/ 下的文件
│   │   └── src/
│   └── bar/
│       └── src/                  ← 没有配置，沿用根目录配置
```

在 Monorepo 根目录运行检查时，Rslint 会自动查找各子目录中的嵌套配置，每个文件都会使用离它最近的那一份。

### 全局忽略与嵌套配置 \{#global-ignores-and-nested-configs}

检查目录或无参数运行 `rslint` 时，如果某个目录命中了上层配置的全局忽略，即便目录内有嵌套配置，其中的文件也不会被纳入检查。

```ts
// monorepo/rslint.config.ts
export default defineConfig([
  // 全局忽略：扫描时跳过这些目录，不使用里面的嵌套配置
  { ignores: ['**/fixtures/**', 'e2e/**'] },
  js.configs.recommended,
  ts.configs.recommended,
]);
```

这样配置后，从根目录扫描时，Rslint 会跳过 `e2e/` 和所有 `fixtures/` 目录，不会使用里面的 `rslint.config.ts`。不过，如果直接指定目标文件，Rslint 仍会使用离它最近的配置文件。

:::tip 提示
只有**全局忽略条目**（只含 `ignores` 及可选的 `name`、`basePath`，不含其他配置字段）才会在扫描时跳过对应目录及其嵌套配置；条目级忽略不会影响配置文件查找。两者的区别见 [`ignores`](/config/ignoring-files)。
:::

你也可以手动指定配置文件，覆盖自动查找：

```bash
rslint --config path/to/rslint.config.ts .
```

## 路径解析与 `basePath` \{#path-resolution-and-basepath}

配置中的相对路径默认以所在配置文件（或配置来源）的目录为基准解析；如需为某个条目指定其他基准目录，可设置 `basePath`。关于它在文件匹配、TypeScript 项目路径、不同配置来源及 `.gitignore` 下的具体行为，详见 [`basePath` 配置参考](/config/base-path)。

运行以下命令生成默认配置文件：

```bash
rslint --init
```

## 基础配置 \{#basic-configuration}

下面是一个典型的 TypeScript 项目配置：

```ts
import { defineConfig, globalIgnores, js, ts } from '@rslint/core';

export default defineConfig([
  // 全局忽略的文件（完全不参与检查）
  globalIgnores(['**/dist/**', '**/fixtures/**']),
  // 启用推荐规则预设
  js.configs.recommended,
  ts.configs.recommended,
  // 覆盖默认规则
  {
    rules: {
      '@typescript-eslint/no-unused-vars': 'error',
      '@typescript-eslint/array-type': ['warn', { default: 'array-simple' }],
    },
  },
]);
```

:::tip 提示
同时使用 JavaScript 和 TypeScript 推荐预设时，请把 `js.configs.recommended` 放在 `ts.configs.recommended` 前面。TypeScript 预设会关闭已由对应 TypeScript 规则替代的 ESLint 核心规则，而后面的配置会覆盖前面的；如果顺序放反，这些核心规则会被重新启用。
:::

全部配置项见[配置概览](/config/)，预设列表见[规则与预设](/config/rules-and-presets)。

## 配置合并 \{#config-merging}

多个配置条目同时匹配同一个文件时，Rslint 会按数组顺序依次合并：

1. **全局忽略**：如果某个条目只含 `ignores`（及可选的 `name`、`basePath`），不含其他配置字段，命中的文件会直接从待检查集合中排除。
2. **目标文件并集**：文件只要落在 Rslint 默认文件范围内，或命中任意一个声明了 `files` 且生效的条目，就会被纳入待检查集合。
3. **文件匹配**：声明了 `files` 但未命中当前文件的条目会被跳过；未声明 `files` 的条目则对上述集合中的所有文件生效。
4. **条目级忽略**：如果某个条目的 `ignores` 命中了当前文件，该条目既不会将其纳入待检查集合，也不会对其生效；但如果文件已被默认范围或其他条目纳入，条目级忽略无法将其排除。
5. **规则（`rules`）**：同名规则以后面的条目为准；如果后面只指定了严重级别，前面条目的规则选项依然会保留。
6. **插件（`plugins`）**：取所有匹配条目的并集。
7. **设置（`settings`）与语言选项（`languageOptions`）**：嵌套的普通对象会递归合并；数组和基本类型值（如字符串、数字、布尔值）直接由后面的值覆盖。

如果待检查文件没有匹配到任何配置条目，Rslint 不会对它运行规则，但仍会解析并计入检查结果，语法错误等解析诊断依然会正常输出。无论文件是扫描目录时按默认范围纳入的，还是手动指定的（只要属于支持的格式），都会按此处理。

只有命中全局忽略的文件才会被彻底排除。通过 CLI 或 JavaScript API 运行时，Rslint 还会把 `.gitignore` 一并纳入全局忽略。

## 迁移旧版 JSON 配置 \{#migrating-a-legacy-json-configuration}

运行代码检查时，Rslint 已不再加载 `rslint.json` 或 `rslint.jsonc`：用 `--config` 指定这类文件会被直接拒绝，自动查找也会跳过它们。

如果项目里还在用旧版 JSON/JSONC 配置文件，运行 `rslint --init` 即可将其迁移为 JS/TS 模块配置。迁移过程会自动处理以下内容：

- **规则与设置**：保留自定义规则和设置，同时移除推荐预设里已包含的重复规则。
- **解析器与匹配范围**：保留每个条目的解析器选项和文件匹配范围。
- **TypeScript 项目配置**：由于 TypeScript 预设不会设置 `projectService`，迁移会保留原有显式指定的 TypeScript 项目配置，不会额外开启自动查找项目。

如果某条配置使用 `tsconfigRootDir: null` 重置了继承的目录边界，即使项目里有 tsconfig，迁移工具也会输出 JavaScript 配置（ESM 包为 `.js`，否则为 `.mjs`）。

这是因为 `tsconfigRootDir` 的公开 TypeScript 类型定义只接受 `string`，使用 JS 格式既能保留运行时的重置效果，也能避免 `.ts` 配置报类型错误。不过，如果对生成的 JS 文件同时开启 `checkJs` 和 `strictNullChecks`，仍会按该类型定义校验并触发类型错误。
