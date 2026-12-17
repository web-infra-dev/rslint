---
description: '在 Rslint 中排除不需要检查的文件，涵盖全局忽略、条目级忽略、glob 模式、globalIgnores 辅助函数和 .gitignore 集成。'
---

# ignores

- **类型**：`string[]`

用一组 glob 模式指定要忽略的文件。`ignores` 既可用于全局忽略，也可与其他配置字段写在一起作为条目级忽略，两者行为不同。

## 全局忽略与条目级忽略 \{#global-and-entry-level-ignores}

- **全局忽略条目**

  仅包含 `ignores`（可附带 `name` 和 `basePath`）的配置条目会将匹配到的文件直接移出检查范围。

- **条目级忽略**

  当 `ignores` 与 `name`、`basePath` 之外的字段（如 `files`、`rules`）写在一起时，只让当前条目的 `files` 选择器、规则和选项跳过匹配文件，不会把文件移出检查范围。

  只要这些文件已被默认检查扩展名或其他条目选中，其他匹配条目依然会对它们生效；即便未命中任何规则，Rslint 仍可能解析它们并报告语法错误。

```ts
// 全局忽略条目
{
  ignores: ['**/dist/**', '**/fixtures/**'],
}

// 条目级忽略（只对当前条目生效）
{
  files: ['**/*.ts'],
  ignores: ['**/*.test.ts'],
  rules: { /* ... */ },
}
```

## `globalIgnores` 辅助函数 \{#the-globalignores-helper}

与 ESLint v10 一致，`@rslint/core` 导出了 `globalIgnores` 辅助函数，用于将忽略模式封装为全局忽略条目，让配置意图更明确：

```ts
import { defineConfig, globalIgnores } from '@rslint/core';

export default defineConfig([
  globalIgnores(['**/dist/**', '**/fixtures/**']),
  // ... 其他配置条目
]);
```

等价于直接手写以下配置：

```ts
{
  ignores: ['**/dist/**', '**/fixtures/**'],
}
```

`globalIgnores` 只接受非空数组，否则会抛出 `TypeError`。

## 全局忽略的模式写法 \{#pattern-types-in-global-ignores}

全局忽略模式会同时影响文件匹配和目录遍历（包括 Monorepo 中自动发现配置文件）：

| 模式       | 效果                                 |
| ---------- | ------------------------------------ |
| `dir/**`   | 忽略整个目录及其内容，不再遍历该目录 |
| `dir/**/*` | 忽略目录内所有文件，但仍会遍历该目录 |
| `dir/*`    | 只忽略目录下的直接子文件             |

想彻底排除整个目录，用 `dir/**` 即可；如果后续还需要用 `!` 开头的否定模式重新包含其中的部分文件或子配置文件，则改用 `dir/**/*`。

注意：使用 `dir/**/*` 时，目录中的 `rslint.config.*` 也会命中该模式而不会被自动加载。如需将其作为独立的配置边界，必须用 `!` 否定模式显式重新包含。

多条模式按书写顺序依次匹配，后面的模式（包括 `!` 否定模式）会覆盖前面的结果：

```ts
// 全局忽略：重新包含指定文件
{
  ignores: ['build/**/*', '!build/test.js'],
}

// 条目级忽略：重新包含某个子目录
{
  files: ['**/*.ts'],
  ignores: ['vendor/**/*', '!vendor/keep/**/*'],
  rules: { /* ... */ },
}

// 跨多个全局忽略条目生效
{ ignores: ['build/**/*'] },
{ ignores: ['!build/test.js'] },
```

:::warning 注意
目录级模式（`dir/**`）会直接跳过目录遍历，因此后面的 `!` 否定模式无法重新包含其中的文件。需要配合否定模式时，请改用 `dir/**/*`：

```ts
// ✅ dir/**/* 仍会遍历目录，否定模式生效
{
  ignores: ['build/**/*', '!build/test.js'],
}

// ❌ dir/** 会跳过目录遍历，否定模式无效
{
  ignores: ['build/**', '!build/test.js'],
}
```

:::

:::tip 提示
Rslint 默认排除 `node_modules` 和 `.git`，无需手动添加到 `ignores`。
:::

## `.gitignore` 集成 \{#gitignore-integration}

CLI、JavaScript API 和 LSP 都会自动按 `.gitignore` 规则过滤检查目标。Rslint 会从目标所在的物理目录向上查找仓库边界：

- **找到 `.git` 目录或文件（含 Git worktree）**：在最近的 `.git` 所在仓库根目录停止查找，再从该仓库根目录到目标路径逐级读取 `.gitignore` 文件。
- **未找到 `.git`**：一直向上查找到文件系统根目录（Windows 下为盘符根目录或网络共享根目录），再逐级读取沿途的 `.gitignore` 文件。

因此，无论在子包目录还是仓库根目录运行，只要配置和检查目标相同，生效的 `.gitignore` 规则就完全一致。配置文件的位置和条目的 [`basePath`](/config/base-path) 都不会改变 Git 仓库边界，`files` 和 `ignores` 仍按各自的配置基准目录解析。

具体匹配与边界行为如下：

- **上层规则向下生效**：上层目录的 `.gitignore` 规则会作用于其下所有目录和文件，即使子目录中有独立的 Rslint 配置文件也不例外。
- **从外部扫描嵌套仓库**：是否进入嵌套仓库取决于外层仓库的 `.gitignore` 规则；即使在被忽略的目录中添加子配置文件，Rslint 也不会进入扫描。
- **嵌套仓库的独立边界**：进入嵌套仓库后，其 `.git` 会形成独立边界，不再沿用外层规则（即使没有 `.gitignore`）；直接指定检查该仓库或其文件时，以它为独立入口并适用其 `.gitignore` 规则。
- **子目录 `.gitignore` 的作用域**：子目录中的 `.gitignore` 仅作用于所在目录及其内容；只要父目录仍被排除，它的否定规则就无法重新包含其中的文件。
- **直接传入文件与符号链接**：直接传入的文件同样遵循 `.gitignore` 规则。目录符号链接（或目录别名）按指向的物理目录规则判断；文件符号链接按链接所在的物理目录和自身文件名匹配，而非目标文件路径或名称。
- **全局忽略的 `!` 否定模式**：全局忽略条目中的 `!` 否定模式可以覆盖 `.gitignore` 的最终忽略结果，但如果某个目录已被 `.gitignore` 排除，Rslint 仍不会读取其中的 `.gitignore` 文件。

例如，不带路径前缀的目录模式会在任意目录层级生效：

```text
# 仓库根目录的 .gitignore
dist/
```

无论在哪个目录运行 `rslint`，也不管文件由哪份配置文件管理，`dist/index.js` 和 `packages/app/dist/index.js` 都会被忽略。

如果想用 `.gitignore` 的否定规则重新包含目录中的部分内容，前提是父目录本身未被排除：

```text
# .gitignore
dist/*
!dist/important.ts
```

此外，`.gitignore` 在目录遍历、配置加载与编辑器中的行为如下：

- **目录遍历范围**

  检查目录时，Rslint 只会沿父级路径向上查找所属仓库与 `.gitignore`，并向下遍历未被排除的子目录。它不会扫描无关目录来定位仓库，也不会进入已排除的目录查找隐藏的嵌套仓库。

  如果需要检查被外层忽略的嵌套仓库，直接将其作为检查目标即可，Rslint 会以它为独立入口。

- **配置文件加载**

  自动发现配置文件时，Rslint 不会进入被 `.gitignore` 排除的目录；但只要目录未被排除，即使其中的配置文件名命中了 `.gitignore`，仍会正常加载。

  显式指定的配置文件同样不受 `.gitignore` 影响。

- **编辑器实时刷新**

  在编辑器中，保存对 `.gitignore` 的修改，或者新建、删除 `.git` 目录或文件时，Rslint 会一并刷新配置和 `.gitignore` 规则。

  如果新打开的文件不在当前已生效的规则范围内，Rslint 会等刷新成功后再检查；如果刷新失败，则不会用不完整的规则检查或修复该文件。
