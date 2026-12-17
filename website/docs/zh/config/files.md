---
description: '通过 files 的 glob 模式指定 Rslint 配置条目的生效文件，涵盖 OR/AND 组合匹配、待检查文件筛选规则与 TypeScript 项目覆盖范围。'
---

# files

- **类型**：`(string | string[])[]`

用 glob 模式指定当前配置条目对哪些文件生效。

顶层数组各项为**或（OR）**关系，匹配任意一项（单个模式或嵌套数组）即可。嵌套数组内的模式为**与（AND）**关系，需全部满足。例如，`files: [['**/*.js', '!**/*.test.js']]` 会匹配除测试文件以外的所有 JavaScript 文件。

```ts
{
  files: ['**/*.ts', '**/*.tsx'],
  rules: {
    '@typescript-eslint/no-explicit-any': 'error',
  },
}
```

省略 `files` 或使用空数组时的行为如下：

- **省略 `files`**：当前配置条目会对整份配置选中的所有文件生效，包括默认扩展名文件以及其他条目通过 `files` 显式选中的文件。通用或默认配置直接省略即可。
- **空外层数组（`files: []`）**：无效。只要指定了 `files`，外层数组就不能为空。
- **嵌套空 AND 分组（`files: [[]]`）**：合法。因为没有限定条件，会始终匹配。

## 筛选待检查文件 \{#lint-target-selection}

Rslint 只在 CLI 或 API 传入的路径范围内筛选待检查文件，且仅限受支持的脚本扩展名：

- **默认扩展名文件**：始终会被选中（见下文列表）。
- **其他受支持扩展名的文件**：只要匹配任意配置条目的显式 `files`（且未被同一条目的 `ignores` 排除），也会进入检查范围。
- **扩展名不受支持的文件**：无论 `files` 如何配置都无法检查。

通过 [CLI](/guide/cli#file-and-directory-arguments) 直接传入无扩展名或扩展名不受支持的文件时，只要该文件存在且未被忽略，Rslint 会跳过它并在 stderr 输出警告（指定 `--quiet` 或 `--type-check-only` 时除外）。

扫描目录、传入带引号的 glob 模式，或通过 JavaScript API 运行时，Rslint 会静默跳过不支持的文件。

默认选中的文件扩展名如下：

- `.js`
- `.mjs`
- `.cjs`
- `.jsx`
- `.ts`
- `.tsx`
- `.mts`
- `.cts`

选出候选文件后，Rslint 会先按全局忽略排除文件。通过 CLI 或 JavaScript API 运行时，还会遵循 `.gitignore`。

条目级忽略不会把默认扩展名文件或已被其他条目选中的文件移出检查范围，只对所在配置条目生效。被排除的文件既不会被该条目选中，也不会受其规则和其他配置项影响。详见 [`ignores`](/config/ignoring-files)。

所有进入检查范围的文件，即使没有配置条目为其启用规则，Rslint 仍会解析，以便报告语法错误。这包括扫描目录或无参数运行时找到的默认扩展名文件，以及显式传入、扩展名受支持但未匹配任何条目 `files` 的文件。

## TypeScript 项目覆盖范围 \{#typescript-project-coverage}

Rslint 的文件筛选与 tsconfig 的 `include` 相互独立：

- **文件在 tsconfig 中，但不在检查范围内**：Rslint 不会对它运行任何 lint 规则。
- **文件已被选中，但未被对应配置声明的 tsconfig 覆盖**：Rslint 仍会对它运行无需类型信息的规则。

:::tip 提示
未被对应配置的 tsconfig 覆盖的文件会自动跳过需要类型信息的规则。如需启用这类规则，将文件加入该配置的某个 tsconfig 即可。详见 [`languageOptions.parserOptions.project`](/config/language-options#languageoptionsparseroptionsproject)。
:::

如果配置条目设置了 `basePath`，其中的 `files` 模式会相对于该目录解析，规则和其他文件级配置也不会对该目录之外的文件生效。关于路径解析基准和 TypeScript 项目的具体规则，详见 [`basePath` 配置参考](/config/base-path)。
