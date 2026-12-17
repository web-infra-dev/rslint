---
description: 'Rslint 命令行工具使用说明，涵盖常用选项、文件匹配、配置文件查找、规则覆盖、耗时统计和退出码。'
---

# 命令行工具 \{#cli-reference}

## 用法 \{#usage}

```bash
rslint [options] [files/directories...]
```

## 命令行选项 \{#options}

| 选项                              | 说明                                                                                            |
| --------------------------------- | ----------------------------------------------------------------------------------------------- |
| `--init`                          | 生成默认配置文件，或将已有的 JSON 配置迁移为 JS/TS 格式                                         |
| `-c, --config <path>`             | 指定 JS/TS 配置文件路径（跳过自动查找）                                                         |
| `--fix`                           | 自动修复问题                                                                                    |
| `--type-check`                    | 开启 TypeScript 语义类型检查（[详情](/guide/type-checking)）                                    |
| `--type-check-only`               | 仅运行 TypeScript 语义类型检查，不执行 Lint 规则（[详情](/guide/type-checking)）                |
| `--format <format>`               | 指定输出格式，可选 `default`、`jsonline`、`github` 或 `gitlab`（[详情](/guide/output-formats)） |
| `--quiet`                         | 隐藏 Lint 警告和跳过文件的提示                                                                  |
| `--timing [all\|n]`               | 检查结束后打印各规则的耗时统计表（[详情](#rule-timing)）                                        |
| `--max-warnings <n>`              | Lint 警告数超过 `<n>` 时报错退出（退出码 `1`）                                                  |
| `--rule <rule>`                   | 覆盖规则级别或配置项，可多次传入（[详情](#rule-overrides)）                                     |
| `--suppress-all`                  | 将当前所有 `error` 级别的 Lint 问题写入抑制文件（[详情](/guide/bulk-suppressions)）             |
| `--suppress-rule <rules>`         | 将指定规则当前的 `error` 级别问题写入抑制文件（[详情](/guide/bulk-suppressions)）               |
| `--suppressions-location <path>`  | 指定抑制文件或目录路径（[详情](/guide/bulk-suppressions)）                                      |
| `--prune-suppressions`            | 移除抑制文件中未使用的条目（[详情](/guide/bulk-suppressions)）                                  |
| `--pass-on-unpruned-suppressions` | 存在未使用的抑制条目时不报错退出（[详情](/guide/bulk-suppressions)）                            |
| `--no-color`                      | 关闭彩色输出（[详情](/guide/environment-variables)）                                            |
| `--force-color`                   | 强制开启彩色输出（[详情](/guide/environment-variables)）                                        |
| `--help`, `-h`                    | 显示帮助信息                                                                                    |

## 文件与目录参数 \{#file-and-directory-arguments}

支持传入文件、目录或加引号的 glob 模式，也可以混合使用。Rslint 会从目标路径开始逐级向上查找配置文件。

```bash
# 检查指定文件
rslint src/index.ts src/utils.ts

# 检查指定目录（仅检查该目录下的文件）
rslint src/

# 使用 glob 模式匹配文件（包含嵌套子目录）
rslint "src/**/*.{js,ts}"

# 混合传入 glob 模式、文件和目录
rslint "src/*.ts" lib/utils.ts tests/

# 配合 --fix 自动修复
rslint --fix src/index.ts
```

不传任何路径或 glob 参数时，Rslint 仅检查当前工作目录。

传入 glob 模式时请加引号，避免被 Shell 提前展开。路径和 glob 均支持相对和绝对写法，相对写法基于当前工作目录解析。

常用 glob 语法如下：

- `"src/*.ts"`：仅匹配 `src` 目录下的文件（不含子目录）。
- `"src/**/*.ts"`：同时递归匹配 `src` 目录及其所有子目录中的文件。
- `?`：匹配任意单个字符。
- `[ab]`：匹配 `a` 或 `b`。
- `{js,ts}`：匹配 `js` 或 `ts`。
- `@(client|server)`：匹配 `client` 或 `server`。

如果传入的路径对应已存在的文件或目录，即使名称包含 glob 特殊字符，Rslint 也会直接按字面路径处理。另外，`#` 只是普通的文件名字符。

同一文件即使被多个参数匹配，也只会检查一次。配置中的 `files`、`ignores` 以及 `.gitignore` 规则照常生效。如需排除文件，请在配置中使用 `ignores`，命令行传入 `!pattern` 无法排除已被其他参数匹配的文件。

直接传入文件路径时，如果文件被跳过，Rslint 会按以下顺序检查，并在 `stderr` 中输出最先触发的原因：

1. 是否命中忽略规则
2. 文件是否存在
3. [扩展名是否受支持](/config/files#lint-target-selection)

扫描目录或使用加引号的 glob 匹配时，Rslint 会静默跳过不受支持的文件。

`--quiet` 和 `--type-check-only` 都会隐藏这类跳过提示。`--max-warnings` 仅统计 Lint 警告（不含跳过提示），即使输出被 `--quiet` 隐藏也会照常计数。

JavaScript API 中的 `lintFiles()` 使用相同的文件匹配规则，遇到不受支持的文件时会静默跳过。

### 配置文件查找 \{#config-discovery}

Rslint 会从每个目标文件或目录开始，逐级向上查找 `rslint.config.{js,mjs,ts,mts}` 直到文件系统根目录，并采用最近且可正常加载的配置。

如果某一层的配置加载失败，Rslint 会输出警告并继续向上查找；如果沿途找到的配置全部加载失败，则报错退出（退出码 `1`）。

Rslint 不会自动查找 `.cjs` 和 `.cts` 配置文件，但仍可通过 `--config` 或 `-c` 手动指定。

在 Monorepo 项目中，Rslint 会自动查找各子目录中的嵌套配置，并为每个文件应用最近的配置：

```bash
# 在 Monorepo 根目录运行检查（自动查找所有子包的配置文件）
rslint

# 检查指定子包
rslint packages/foo/

# 同时检查不同子包中的文件（各自使用最近的配置文件）
rslint packages/foo/src/a.ts packages/bar/src/b.ts
```

传入 `--config` 或 `-c` 可以跳过自动查找，直接指定配置文件：

```bash
rslint --config custom.config.ts src/
rslint -c custom.config.ts src/
```

## 规则覆盖 \{#rule-overrides}

通过 `--rule` 可直接在命令行覆盖规则级别或配置项，无需修改配置文件，适用于本地快速调试、CI 单次检查或临时开关规则。

```bash
# 覆盖规则级别
rslint --rule 'no-console: off'
rslint --rule 'no-debugger: error'
rslint --rule 'no-debugger: warn'

# 同时覆盖规则级别和配置项（JSON 数组格式）
rslint --rule 'no-console: ["error", {"allow": ["warn", "error"]}]'

# 覆盖插件规则
rslint --rule '@typescript-eslint/no-explicit-any: off'

# 同时覆盖多条规则
rslint --rule 'no-console: off' --rule 'no-debugger: error'
```

`--rule` 不限位置，放在文件路径或其他参数前后都能生效：

```bash
rslint --rule 'no-console: off' src/
rslint src/ --rule 'no-console: off'
rslint src/ --rule 'no-console: off' --format github
```

**优先级与行为说明**：

- 命令行传入的规则**优先级最高**，会覆盖配置文件中的所有设置（包括按文件单独配置的规则）。
- 重复传入同一条规则时，**以最后一次为准**。
- 如果指定的规则不存在或未加载，Rslint 会静默忽略。

## 规则耗时 \{#rule-timing}

使用 `--timing` 可在检查结束后打印各规则的耗时统计表（按总耗时从高到低排序）；传入数字则只显示耗时最长的 N 条（默认为 `all`，显示全部）：

```bash
rslint --timing src/
rslint --timing 10 src/
```

```
Rule                                    | Source | Time (ms) | Files | Relative
----------------------------------------|--------|-----------|-------|---------
@typescript-eslint/no-misused-promises  | native |    1203.5 |   842 |    31.2%
@typescript-eslint/no-floating-promises | native |     801.2 |   842 |    20.8%
jsdoc/no-types                          | js     |     311.4 |   842 |     8.1%
no-control-regex                        | native |     102.9 |   842 |     2.7%
```

- **Source**：`native` 表示内置的 Go 规则，`js` 表示通过 ESLint 插件兼容层运行的规则。
- **Time (ms)**：单条规则在所有文件上的累计耗时，包括创建监听器、遍历 AST 执行规则，以及生成诊断信息和修复内容的时间。
- **Files**：实际运行过该规则的文件数（去重统计，同一文件在多轮检查中只计一次）。
- **Relative**：占全部规则总耗时的百分比。

**说明**：

- 耗时统计表输出到 `stderr`，不影响解析 `stdout` 中的 `jsonline` 等机器可读格式。
- 由于多个 Worker 会并行检查文件，各规则耗时之和可能大于整次检查的实际耗时。
- 开启 `--fix` 时，自动修复触发的多轮复查耗时也会一并计入。
- ESLint 兼容层的 JS 规则同样会计入统计，计时在 Node.js Worker 内部完成（包含 `create` 和监听器调用），不含代码解析和 IPC 开销。

## 退出码 \{#exit-codes}

| 退出码 | 含义                                                       |
| ------ | ---------------------------------------------------------- |
| `0`    | 未发现错误（可能存在警告）                                 |
| `1`    | 无法启动检查、发现错误，或警告数超过 `--max-warnings` 上限 |
| `2`    | 命令行参数有误、抑制文件出错，或存在未使用的抑制条目       |

即使输出已暂停，终止 Rslint 也会立即停止当前检查。在 macOS 和 Linux 上，收到 `SIGHUP`、`SIGINT` 和 `SIGTERM` 信号时的退出码分别为 `129`、`130` 和 `143`。
