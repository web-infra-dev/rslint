---
description: '在 JavaScript 工具中集成 Rslint：检查磁盘文件或内存中的项目、自动修复代码，以及管理实例生命周期。'
---

# JavaScript API

通过 JavaScript API，你可以在脚本、编辑器插件或构建工具中直接调用 Rslint，检查磁盘文件或内存中的源码。支持 Node.js、Bun、Deno，以及任何能加载 npm 包并兼容 Node.js 文件系统与进程 API 的运行时。

这套接口沿用了 [ESLint](https://eslint.org/docs/latest/integrate/nodejs-api) v10 的 JS API 设计，大多数 ESLint 集成只需少量改动就能迁移。

默认情况下，Rslint 会为每个要检查的文件自动查找最近的配置文件；你也可以手动指定配置文件路径，或者直接传入内联配置来覆盖。

本文主要介绍常见用法。完整的方法签名和生命周期说明，请查看 [`Rslint` 参考](/api/rslint)。

## 快速开始 \{#getting-started}

```ts
import { Rslint } from '@rslint/core';

const rslint = new Rslint();
const results = await rslint.lintFiles(['src/**/*.ts']);

for (const result of results) {
  console.log(result.filePath, result.errorCount, result.warningCount);
}
```

`new Rslint(options)` 用于创建 Linter 实例。`lintFiles` 和 `lintText` 都是异步方法，返回的 `LintResult[]` 与 ESLint 结构一致。

## 检查文件 \{#linting-files}

[`lintFiles`](/api/rslint#lintfiles) 接收一个或多个 glob 模式（相对 `cwd` 解析），按扩展名筛选出支持的源文件，并排除全局忽略配置和 `.gitignore` 忽略的文件。自动查找配置时，每个文件都会使用最近的可加载配置文件，因此 Monorepo 中不同子包可以使用各自的配置。

```ts
const results = await rslint.lintFiles(['src/**/*.ts', 'test/**/*.ts']);
```

返回结果始终按文件路径排序，不受 glob 遍历顺序影响。

如果传入的模式没有匹配到任何文件，`lintFiles` 会返回空数组而非报错。这与 ESLint v10 不同：后者默认开启 `errorOnUnmatchedPattern`，无匹配时会抛出错误。

## 检查代码字符串 \{#linting-a-string}

[`lintText`](/api/rslint#linttext) 用于检查内存中的代码字符串，把它当作位于 `filePath` 的文件来处理：

```ts
const [result] = await rslint.lintText('const x = 1', {
  filePath: 'example.ts',
});
```

`lintText` 始终返回单元素数组。不传 `filePath` 时，`result.filePath` 为 `"<text>"`（与 ESLint 一致）。

## 内存检查 \{#in-memory-linting}

完整的构造函数参数说明和路径解析规则，请查看[内存项目](/api/rslint#in-memory-projects)。

默认情况下，`lintText` 仍会从磁盘读取配置文件和 tsconfig。如果想把源码、配置、tsconfig 和项目文件全部放在内存中，可以组合使用 `overrideConfigFile: true`（跳过磁盘配置查找）、内联的 `overrideConfig` 和 `virtualFiles`（内存文件映射）：

```ts
const rslint = new Rslint({
  cwd: '/', // 为下面的虚拟路径提供稳定的根目录
  overrideConfigFile: true, // 仅使用 overrideConfig，跳过配置文件自动查找
  overrideConfig: [
    {
      files: ['**/*.ts'],
      // 下面的 tsconfig 和 parserOptions.project 仅在启用需要类型信息的规则
      // （如 no-for-in-array）时才需要；其他规则这两项都可以省略。
      languageOptions: { parserOptions: { project: ['./tsconfig.json'] } },
      plugins: ['@typescript-eslint'],
      rules: { '@typescript-eslint/no-for-in-array': 'error' },
    },
  ],
  virtualFiles: {
    'tsconfig.json': JSON.stringify({
      compilerOptions: { strict: true },
      files: ['./a.ts'],
    }),
  },
});

const [result] = await rslint.lintText(
  'const a = [1];\nfor (const k in a) {}\n',
  { filePath: 'a.ts' },
);
```

`virtualFiles` 是在真实文件系统上叠加的内存文件映射（路径 → 文件内容），属于 Rslint 的扩展功能（ESLint 不支持）。把 `parserOptions.project` 指向的 `tsconfig.json` 及相关依赖文件放进去即可。

注意，`virtualFiles` 并非文件系统沙箱：访问映射中不存在的文件，或读取 `.gitignore`、进行 TypeScript 解析时，Rslint 仍可能回退到真实磁盘。

**显式声明插件**：使用插件规则（如 `@typescript-eslint/*`、`unicorn/*` 等）时，必须先把对应插件加入 `plugins`，规则才会生效（与 ESLint 一致）。核心规则（名称不含 `/`）无需声明。

**是否需要 TypeScript 配置**：只有启用**需要类型信息的规则**时，才需要提供 `tsconfig.json` 和 `parserOptions.project`（这类规则依赖真实的 TypeScript Program，详见[类型检查](/guide/type-checking)）。如果配置中不包含这类规则，两项均可省略。

**在 `virtualFiles` 的键名和 tsconfig 内部使用相对路径**：

- **`virtualFiles` 的键名**

  优先使用相对路径（如 `'tsconfig.json'`），相对路径始终按 `cwd` 解析。

  若写成绝对路径（如 `'/tsconfig.json'`），它会固定指向文件系统根目录，仅在 `cwd` 恰好为 `/` 时才能匹配，换成其他 `cwd` 就会失效。

- **`parserOptions.project`**

  相对路径按所在配置条目的基准目录解析：

  - 显式设置了 `basePath` 时，以 `basePath` 为准。
  - 自动查找到的配置文件，默认为该配置文件所在目录。
  - 纯内联配置（如上例），默认为 `cwd`。

- **tsconfig 内部路径（`files` 和 `include`）**

  相对路径按 tsconfig 所在目录解析。不要写 `/a.ts` 这类 POSIX 风格的绝对路径，它在 Windows 上没有盘符，无法匹配 `virtualFiles` 中的文件。

**在 tsconfig 中显式列出 `files`**：避免使用范围过宽的 `include` glob，因为它会从 tsconfig 所在目录（上例中即 `cwd`）开始扫描真实磁盘。

## 自动修复 \{#auto-fixing}

传入 `fix: true` 即可开启自动修复。仅当文件至少应用过一次修复时，返回结果才会包含 `output` 字段（存放最终完整源码），即使后续修复又把代码改回原样，该字段仍会保留；未发生修复的结果不包含 `output`。

Rslint 会反复检查并修复，直到不再产生新修复、因修复循环把代码改回原样，或达到 10 轮有效修复上限为止。

结果中的 `messages` 和各项诊断计数均对应 `output` 中的最终源码，已修复的问题不再报告。如果达到轮次上限后仍有可自动修复的问题，其 `message.fix` 偏移区间同样基于最终源码计算。

**把修复结果写回磁盘**：调用静态方法 [`Rslint.outputFixes`](/api/rslint#outputfixes)，将修复后的文件写回磁盘。

```ts
const rslint = new Rslint({ fix: true });
const results = await rslint.lintFiles(['src/**/*.ts']);
await Rslint.outputFixes(results); // 把修复后的文件写回磁盘
```

`Rslint.outputFixes` 只会写回包含 `output` 且 `filePath` 为绝对路径的结果。注意，`lintText` 会把传入的 `filePath` 解析为绝对路径，因此只要产生了 `output`，同样会被 `outputFixes` 写入磁盘。只有未传 `filePath`（值为 `"<text>"`）的结果才会被跳过。

**仅在内存中修复**：如果不想改动磁盘文件，直接读取 `output` 即可，不要调用 `outputFixes`。

```ts
const rslint = new Rslint({ fix: true /* + 你的内存配置 */ });
const [result] = await rslint.lintText('let x = foo!!.bar', {
  filePath: 'a.ts',
});
const fixed = result.output ?? 'let x = foo!!.bar'; // 修复后的源码；没有改动时保留原代码
```

即使开启 `fix: true`，`lintText` 也绝不会写入磁盘，仅通过 `result.output` 返回修复后的源码。

如果需要控制单条修改，可以读取 `result.messages[].fix`（格式为 `{ range: [start, end], text }`，偏移量按 UTF-16 码元计算）并按 `range` 自行替换。但存在多处修复时，建议直接使用 `output`，它已经是安全合并后的完整源码。

## 生命周期 \{#lifecycle}

每个 `Rslint` 实例都会维护一个常驻的 Rslint 引擎子进程。在一次性脚本中，你**不需要**手动调用 `close()`。和 ESLint 一样，脚本执行完毕后会正常退出（子进程空闲时处于 `unref` 状态，不会阻塞事件循环）。

只有在长期运行且会创建多个实例的程序中（如编辑器服务、watch 进程），才需要主动调用 [`close()`](/api/rslint#close) 及时释放子进程：

```ts
const rslint = new Rslint();
try {
  await rslint.lintFiles(['src/**/*.ts']);
} finally {
  await rslint.close();
}
```

也可以使用 `await using`，在作用域结束时自动释放资源：

```ts
await using rslint = new Rslint();
await rslint.lintFiles(['src/**/*.ts']);
```

原生 `await using` 需要运行时支持显式资源管理（Explicit Resource Management），Node.js 22 尚未支持（直接运行 `.mjs` 文件会报 `SyntaxError`）。可以用 TypeScript 5.2+ 等支持 `using` 的工具链编译，或改用上面的 `try` / `finally` 写法。

## 返回结果结构 \{#result-shape}

`lintFiles` 和 `lintText` 都返回 `LintResult[]`：

| 字段                  | 类型            | 说明                                                          |
| --------------------- | --------------- | ------------------------------------------------------------- |
| `filePath`            | `string`        | 文件绝对路径；调用 `lintText` 未传 `filePath` 时为 `"<text>"` |
| `messages`            | `LintMessage[]` | 当前文件的所有诊断信息                                        |
| `errorCount`          | `number`        | 错误（`error`）数量                                           |
| `warningCount`        | `number`        | 警告（`warn`）数量                                            |
| `fixableErrorCount`   | `number`        | 可自动修复的错误数量                                          |
| `fixableWarningCount` | `number`        | 可自动修复的警告数量                                          |
| `output`              | `string?`       | 修复后的最终源码；仅在开启 `fix: true` 且至少修复过一次时存在 |

每条 `LintMessage` 包含以下字段：

| 字段                    | 类型                                         | 说明                                                                    |
| ----------------------- | -------------------------------------------- | ----------------------------------------------------------------------- |
| `ruleId`                | `string \| null`                             | 触发这条诊断的规则 ID（不对应具体规则时为 `null`）                      |
| `severity`              | `1 \| 2`                                     | 级别：`2` 为错误（`error`），`1` 为警告（`warn`）                       |
| `message`               | `string`                                     | 诊断提示内容                                                            |
| `messageId`             | `string?`                                    | 稳定的消息 ID（规则提供时存在）                                         |
| `line` / `column`       | `number`                                     | 起始行号和列号，从 1 开始（`column` 按 UTF-16 码元计数）                |
| `endLine` / `endColumn` | `number?`                                    | 结束行号和列号，从 1 开始（可选）                                       |
| `fix`                   | `{ range: [number, number]; text: string }?` | 基于全文的 UTF-16 偏移区间和替换文本                                    |
| `suggestions`           | `LintSuggestion[]?`                          | 修复建议列表（每项包含 `desc`、`fix`，以及可选的 `messageId` / `data`） |

## 配置项 \{#options}

[`new Rslint(options)`](/api/rslint#constructor) 支持以下配置项：

| 配置项               | 类型                                        | 默认值       | 说明                                                                                                                                                                             |
| -------------------- | ------------------------------------------- | ------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cwd`                | `string`                                    | 当前工作目录 | 工作目录，用于解析目标路径和查找配置文件；`overrideConfig` 中未设置 `basePath` 的条目，相对路径也按此目录解析                                                                    |
| `overrideConfig`     | `RslintConfigEntry \| RslintConfig \| null` | —            | 追加在显式或自动加载的配置之后的额外配置<br />条目的 `basePath` 在自动查找配置时按配置文件所在目录解析，其余情况按 `cwd` 解析；未设置时，相对路径始终按 `cwd` 解析               |
| `overrideConfigFile` | `string \| true \| null`                    | `null`       | `string`：直接加载指定配置文件（`basePath` 按 `cwd` 解析，未设置时仍按配置文件所在目录解析）<br />`true`：跳过查找，仅使用 `overrideConfig`<br />`null` 或省略：自动查找配置文件 |
| `fix`                | `boolean`                                   | `false`      | 开启自动修复；发生修复时，最终源码通过结果的 `output` 字段返回                                                                                                                   |
| `virtualFiles`       | `Record<string, string>`                    | —            | 内存文件映射（路径 → 文件内容）；映射中不存在的文件仍可能回退到真实磁盘读取                                                                                                      |

不同配置来源对应的完整路径解析规则，详见 [`basePath` 配置参考](/config/base-path)。
