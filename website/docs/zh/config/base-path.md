---
description: '使用 basePath 限定单条 Rslint 扁平配置的作用目录，涵盖文件匹配、路径基准、TypeScript 项目解析与忽略范围。'
---

# basePath

- **类型**：`string`

`basePath` 指定单条扁平配置的作用目录（普通目录路径，不支持 glob）。设置后，这条配置里的规则及其他检查选项只对该目录下匹配到的文件生效。

```ts
{
  basePath: 'packages/app',
  files: ['src/**/*.ts'],
  ignores: ['src/generated/**'],
  languageOptions: {
    parserOptions: { project: ['./tsconfig.json'] },
  },
  rules: {
    'no-debugger': 'error',
  },
}
```

在这个例子里，`files`、`ignores` 和显式配置的 `project` 路径都会从 `packages/app` 开始解析。`basePath` 只改变起始目录，不影响 `files` 和 `ignores` 的 glob 语法与匹配规则。

如果一条配置只包含 `basePath`、`ignores` 和可选的 `name`，它依然是[全局忽略条目](/config/ignoring-files#global-and-entry-level-ignores)，其中的忽略模式同样从 `basePath` 目录开始匹配。

## 路径解析基准 \{#resolution-base}

如果 `basePath` 是相对路径，Rslint 会根据配置的加载方式决定它的基准目录：

| 配置来源                                                                   | `basePath` 的基准目录                  | 未设 `basePath` 时的相对路径基准    |
| -------------------------------------------------------------------------- | -------------------------------------- | ----------------------------------- |
| 自动发现的配置文件                                                         | 配置文件所在目录                       | 配置文件所在目录                    |
| 显式指定的配置文件（`--config`、API `overrideConfigFile` 或 LSP 固定配置） | 调用时的工作目录（LSP 下为工作区目录） | 配置文件所在目录（Rslint 原有行为） |
| API 内联 `overrideConfig`（自动发现配置文件时）                            | 自动发现的配置文件所在目录             | API 的 `cwd`                        |
| API 内联 `overrideConfig`（显式指定或无配置文件时）                        | API 的 `cwd`                           | API 的 `cwd`                        |

具体到 API 内联 `overrideConfig`：

- 仅在默认自动发现模式（未设 `overrideConfigFile`）下找到配置文件时，`basePath` 以该配置文件所在目录为基准。
- 其余情况（显式指定配置文件、设置 `overrideConfigFile: true` 禁用配置加载，或未找到配置文件）下，`basePath` 均以 API 的 `cwd` 为基准。
- 若未设 `basePath`，其中的相对路径一律基于 API 的 `cwd` 解析。

例如，在 `/project` 目录下通过 `--config` 指定外部配置文件：

```bash
cd /project
rslint --config /configs/rslint.config.ts
```

这时，配置文件里的 `basePath: 'app'` 会解析为 `/project/app`，而不是 `/configs/app`。

其他路径形式的处理规则：

- **绝对路径**：按原样直接使用。
- **空字符串 `''`**：属于合法值，解析结果等同于上表「`basePath` 的基准目录」一列。
- **包含通配符的路径**：按字面路径处理，不会当作 glob 展开。例如 `basePath: 'packages/*'` 指向字面路径 `packages/*`，而不是 `packages/` 下的所有子包。

## TypeScript 项目 \{#typescript-projects}

`languageOptions.parserOptions.project` 中的相对路径和 glob 模式都会基于 `basePath` 解析。

如果显式设置了 `tsconfigRootDir`，它会覆盖 `basePath`。在 JavaScript 配置中，将继承来的 `tsconfigRootDir` 重置为 `null`，即可恢复使用 `project` 所在配置的 `basePath`（`tsconfigRootDir` 的 TypeScript 类型仅接受 `string`）。

执行 lint 时，多条配置间的 `project` 覆盖规则如下（详见[解析器选项](/config/language-options#languageoptionsparseroptionsproject)）：

- **覆盖项目列表**：后续命中的配置若重新设置了 `project`，新值会直接替换之前的项目列表，并改用该配置的 `basePath` 解析。
- **清空显式项目**：对匹配到的文件，将 `project` 设为 `[]`、`false` 或 `null` 会清空此前显式配置的项目。
- **搭配 `projectService: true`**：与 `project: false` 或 `project: null` 组合时仍可自动发现项目，但与 `project: []` 组合会直接报错。

`basePath` 不会改变 `projectService` 向上查找父目录的上限，如需调整请设置 `tsconfigRootDir`。

此外，未配置 `project` 时，类型检查命令（`--type-check` 和 `--type-check-only`）仍会默认查找 Rslint 配置文件同级的 `tsconfig.json`，不受 `basePath` 影响（普通 lint 不使用该 `tsconfig.json`）。

`--type-check` 和 `--type-check-only` 会检查配置中列出的所有项目，不受各条目 `files` 匹配结果影响。因此，哪怕某条配置未命中任何文件，只要其中写了不存在的项目路径，这两个命令依然会失败。详见[类型检查的范围](/guide/type-checking#what-gets-type-checked)。

## 目录与忽略范围限制 \{#directory-and-ignore-boundaries}

在全局忽略配置中设置 `basePath` 后，其中的模式只能忽略该目录下的文件和子目录，无法忽略 `basePath` 目录本身。如果 `basePath` 位于[路径解析基准](#resolution-base)所示基准目录的上级，也同样无法忽略该基准目录本身。

`basePath` 不会影响以下内容：

- 加载哪份 Rslint 配置文件，以及命令扫描的目录范围
- 查找 `.gitignore` 文件的根目录（独立查找规则详见 [`.gitignore` 集成](/config/ignoring-files#gitignore-integration)）
- `files` 和 `ignores` 的模式语法

加载配置时，如果 `basePath` 不是字符串，Rslint 会立刻报错，但它指定的目录不必预先存在。显式配置的 TypeScript 项目路径则会单独校验是否存在。
