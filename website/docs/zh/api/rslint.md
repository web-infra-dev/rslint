---
description: '使用 Rslint 编程 API 检查文件和内存代码、写回自动修复结果并关闭实例。'
---

# Rslint

`Rslint` 类提供类似 ESLint 的编程 API，方便在 JavaScript 中检查本地文件和内存代码。

```ts
class Rslint {
  constructor(options?: RslintOptions);

  lintFiles(patterns: string | string[]): Promise<LintResult[]>;
  lintText(
    code: string,
    options?: { filePath?: string },
  ): Promise<LintResult[]>;

  static outputFixes(results: LintResult[]): Promise<void>;
  close(): Promise<void>;
  [Symbol.asyncDispose](): Promise<void>;
}
```

`Rslint` 适用于兼容 Node.js 的运行时，要求运行时支持加载 npm 包，并提供文件系统、进程和子进程 API。

## 快速开始 \{#getting-started}

```ts
import { Rslint } from '@rslint/core';

const rslint = new Rslint();

try {
  const results = await rslint.lintFiles(['src/**/*.ts']);

  for (const result of results) {
    console.log(result.filePath, result.errorCount, result.warningCount);
  }
} finally {
  await rslint.close();
}
```

`lintFiles` 和 `lintText` 返回的 `LintResult[]` 与 ESLint 格式一致。

## 构造函数 \{#constructor}

```ts
const rslint = new Rslint(options);
```

| 配置项               | 类型                                        | 默认值          | 说明                                                                                                                              |
| -------------------- | ------------------------------------------- | --------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| `cwd`                | `string`                                    | `process.cwd()` | 工作目录，用于匹配文件和查找配置文件；未设置 `basePath` 的 `overrideConfig` 条目也基于此目录解析相对路径                          |
| `overrideConfig`     | `RslintConfigEntry \| RslintConfig \| null` | —               | 追加在已加载配置之后的额外配置；未设置 `basePath` 的条目基于 `cwd` 解析相对路径                                                   |
| `overrideConfigFile` | `string \| true \| null`                    | `null`          | `string`：使用指定配置文件（关闭自动查找）<br />`true`：不加载配置文件，仅使用内联 `overrideConfig`<br />`null`：自动查找配置文件 |
| `fix`                | `boolean`                                   | `false`         | 执行自动修复并将变更后的代码写入 `result.output`（仅在内存中生效，如需写回磁盘请调用 `Rslint.outputFixes()`）                     |
| `virtualFiles`       | `Record<string, string>`                    | —               | 内存虚拟文件映射（路径 → 内容），覆盖磁盘上的同名文件；未列出的文件仍可能从磁盘读取                                               |

自动查找配置时，Rslint 会为每个文件就近匹配配置文件，并应用其中的 `files`、`ignores` 和 `.gitignore` 规则。

自动查找、指定配置文件和内联 `overrideConfig` 这三种方式下的路径解析规则，详见 [`basePath` 配置参考](/config/base-path)。

:::warning 注意
内联 `overrideConfig` 不支持第三方 ESLint 插件（`plugins: { ... }`），因为插件 Worker 线程只能从磁盘配置文件加载。请改在 JS 或 TS 配置文件中声明（详见[配合 JavaScript API 使用](/guide/eslint-plugins#using-with-the-javascript-api)）。

内置插件（`plugins: ['...']`）可在 `overrideConfig` 中正常使用。
:::

关于配置文件查找和扁平配置（flat config）的详细说明，请参考[配置文件](/config/configuration-file)。

## lintFiles

```ts
lintFiles(patterns: string | string[]): Promise<LintResult[]>
```

支持传入文件、目录或 glob 模式（可混合使用），匹配规则与 CLI 一致。路径和 glob 均支持相对和绝对写法，相对写法基于 `cwd` 解析。

```ts
const results = await rslint.lintFiles([
  'src/**/*.ts',
  'test/',
  'scripts/check.ts',
]);
```

调用 `lintFiles` 时的匹配与结果行为如下：

- **去重与排序**：同一个文件被 `patterns` 中的多项命中时，只返回一条结果，且所有结果按文件路径排序。
- **字面路径优先**：若某项对应磁盘上已存在的文件或目录，即使包含 glob 特殊字符，也会直接按原路径匹配，不作 glob 展开。
- **配置与忽略规则**：配置中的 `files`、`ignores` 和 `.gitignore` 规则依然生效；自动查找配置时，不同包中的文件会各自使用就近的配置文件。
- **排除目录或文件**：在 `patterns` 中传入 `!pattern` 无法排除已被其他项命中的文件。如需排除 `test/fixtures` 等目录，应在配置的 `ignores` 中添加 `test/fixtures/**`。
- **磁盘文件与 `virtualFiles`**：`lintFiles` 只匹配磁盘上实际存在的文件。若命中的文件同时在 `virtualFiles` 中，会从内存读取其内容；仅存在于内存中的代码请改用 `lintText`。
- **空匹配行为**：未匹配到任何文件时，`lintFiles` 直接返回空数组而不报错，这与 ESLint v10 默认的 `errorOnUnmatchedPattern` 行为不同（后者在 glob 未命中时会抛错）。

## lintText

```ts
lintText(
  code: string,
  options?: { filePath?: string },
): Promise<LintResult[]>
```

检查内存中的代码字符串，将其视为位于 `filePath` 的文件。

```ts
const [result] = await rslint.lintText('const answer: number = 42;', {
  filePath: 'src/example.ts',
});
```

返回这段代码的检查结果数组。省略 `filePath` 时，默认按 TypeScript 检查，`result.filePath` 为 `"<text>"`；传入 `filePath` 时，基于 `cwd` 解析并作为绝对路径返回。

源码开头带有 BOM（字节顺序标记）时，行号、列号和修复偏移量的计算与 ESLint 一致：BOM 不计入文本索引；自动修复生成的完整输出（`result.output`）会保留该 BOM，除非被某项修复移除。

## 内存项目 \{#in-memory-projects}

默认情况下，`lintText` 会从磁盘查找配置文件和 TypeScript 项目文件。如果想在内存中直接提供配置、tsconfig 和项目文件，可以组合使用 `overrideConfigFile: true`、`overrideConfig` 和 `virtualFiles`：

```ts
const rslint = new Rslint({
  cwd: '/',
  overrideConfigFile: true,
  overrideConfig: [
    {
      files: ['**/*.ts'],
      languageOptions: {
        parserOptions: { project: ['./tsconfig.json'] },
      },
      plugins: ['@typescript-eslint'],
      rules: {
        '@typescript-eslint/no-for-in-array': 'error',
      },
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
  'const a = [1];\nfor (const key in a) {}\n',
  { filePath: 'a.ts' },
);
```

`virtualFiles` 只是磁盘之上的内存覆盖层，并非隔离沙箱。处理 `.gitignore`、解析模块或访问其中未列出的文件时，Rslint 仍会从磁盘读取。

为了跨平台兼容，建议尽量使用相对路径。以下三类路径各自有不同的解析基准：

- **`virtualFiles` 的键**：始终相对 `cwd` 解析。
- **`parserOptions.project`**：相对所属配置条目的基准目录解析，具体如下：
  - 设置了 [`basePath`](/config/base-path) 时，为 `basePath`。
  - 未设置 `basePath` 的磁盘配置文件条目，为配置文件所在目录。
  - 未设置 `basePath` 的内联 `overrideConfig` 条目，为 `cwd`。
- **tsconfig 内的路径**：相对该 tsconfig 所在目录解析。

上述示例仅使用内联 `overrideConfig`，因此这三个目录恰好都是 `cwd`。

建议在虚拟 tsconfig 中显式列出 `files`，避免使用宽泛的 `include` glob，因为 `include` 会在 tsconfig 所在目录下按真实磁盘文件展开匹配。

只有启用需要类型信息的规则时，才必须配置 TypeScript 项目（tsconfig 和 `parserOptions.project`）；纯语法规则无需配置。

## outputFixes

```ts
static outputFixes(results: LintResult[]): Promise<void>
```

将自动修复生成的 `output` 写回磁盘。

开启 `fix: true` 后，Rslint 最多执行 10 轮检查与修复。返回的诊断和计数均以最终内存代码为准，已修复的问题不再出现在 `messages` 中。

```ts
const rslint = new Rslint({ fix: true });
const results = await rslint.lintFiles(['src/**/*.ts']);

await Rslint.outputFixes(results);
```

`outputFixes` 只写回 `output` 为字符串且 `filePath` 为绝对路径的结果。例如，未传 `filePath` 时 `lintText` 返回的 `"<text>"` 结果会被自动跳过。

如果只想在内存中获取修复后的代码，直接读取 `result.output` 即可，无需调用 `outputFixes`：

```ts
const source = 'let value = input!!.name;';
const [result] = await rslint.lintText(source, { filePath: 'example.ts' });
const fixed = result.output ?? source;
```

单条诊断的自动修复信息位于 `result.messages[].fix`，修复建议位于 `result.messages[].suggestions`（即使开启 `fix: true` 也不会自动应用）。

## close

```ts
close(): Promise<void>
```

关闭该实例对应的常驻 Rslint 引擎进程。空闲子进程不会阻止事件循环结束，因此一次性脚本不调用 `close()` 也能正常退出；但在编辑器、构建工具、watch 模式等常驻进程中，不再使用的实例应主动关闭。

`close()` 可安全多次调用，重复调用会直接等待同一次关闭操作完成。

## Symbol.asyncDispose

`Rslint` 实现了 `AsyncDisposable`，只要运行时或编译工具链支持 `await using`，就能在作用域结束时自动关闭实例：

```ts
await using rslint = new Rslint();
await rslint.lintFiles(['src/**/*.ts']);
```

原生 `await using` 需要运行时支持显式资源管理（Explicit Resource Management）。TypeScript 5.2 及以上版本也可将其降级编译以兼容旧版运行时；否则改用 `try` / `finally` 手动调用 `close()` 即可。
