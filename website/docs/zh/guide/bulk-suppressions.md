---
description: '在存量项目中按文件和规则记录报错数量，直接启用代码检查规则，配合 CI 校验并在问题修复后清理多余的抑制记录。'
---

# 批量抑制 \{#bulk-suppressions}

通过批量抑制，你可以直接在存量项目中启用更严格的检查规则，不用一次性修完所有历史报错。Rslint 会按文件和规则把当前报错数写入 JSON 文件（默认为 `rslint-suppressions.json`），工作流和文件格式都和 [ESLint 的批量抑制](https://eslint.org/docs/latest/use/suppressions)保持一致。

后续检查时，未超出记录数量的存量错误会被抑制，新增错误则会照常导致检查失败。

## 记录存量错误 \{#record-existing-errors}

1. 在 Rslint 配置里，把想启用的规则设为 `"error"`。
2. 在项目根目录运行 Rslint，记录当前错误：

   ```bash
   # 记录指定规则的错误
   rslint --suppress-rule no-var --suppress-rule no-debugger
   rslint --suppress-rule "no-var,no-debugger"
   rslint --suppress-rule "[no-var,no-debugger]"

   # 或记录当前所有 error 级别的规则报错
   rslint --suppress-all

   # 先自动修复，再记录剩余错误
   rslint --fix --suppress-all
   ```

3. 把生成的 `rslint-suppressions.json` 和配置文件一起提交到仓库。

之后只要在同一项目目录下运行 `rslint`，就会自动读取 `rslint-suppressions.json` 并抑制已记录的错误。

## 抑制文件如何生效 \{#how-the-suppressions-file-works}

每条记录对应一个文件和一条规则，保存允许抑制的报错数量：

```json
{
  "src/app.js": {
    "no-debugger": {
      "count": 2
    }
  }
}
```

- **拦截新增错误**：如果 `src/app.js` 里的 `no-debugger` 错误从 2 处增加到 3 处，Rslint 会把这 3 处全部报出来，并返回退出码 `1`。
- **改动行号不影响抑制**：把原有的 2 处 `no-debugger` 挪到其他行，只要总数还是 2，抑制就依然有效。
- **路径相对于工作目录**：本地和 CI 需在相同的工作目录下运行 `rslint`（比如都在项目根目录），确保文件路径能够匹配。

## 清理未使用的抑制记录 \{#remove-unused-suppressions}

随着存量错误逐步修复，抑制文件里记录的数量会高于实际报错数。此时 Rslint 仍会抑制剩余错误，但检查会失败（退出码 `2`），提醒你更新抑制文件。

运行 `rslint --prune-suppressions` 即可清理多余的抑制记录：

```bash
rslint --prune-suppressions
```

清理时，Rslint 会下调已修复问题的计数，移除计数归零的规则，并删除磁盘上已不存在的文件记录。请在完整检出的仓库中运行该命令，避免未参与本次检查的文件被误判为已删除。

如果想暂缓清理（比如本地开发时），可以加上 `--pass-on-unpruned-suppressions`，避免返回退出码 `2`：

```bash
rslint --pass-on-unpruned-suppressions
```

## 自定义路径与 ESLint 迁移 \{#custom-location-and-eslint-migration}

用 `--suppressions-location` 可以把抑制文件放到其他路径，也可以直接复用现成的 ESLint 抑制文件：

```bash
# 直接复用 ESLint 抑制文件
rslint --suppressions-location eslint-suppressions.json

# 把抑制文件保存到自定义文件或目录
rslint --suppress-all --suppressions-location config/suppressions.json
rslint --suppress-all --suppressions-location .cache/suppressions/
```

Rslint 默认只读写当前工作目录下的 `rslint-suppressions.json`，因此使用自定义路径时，后续每次运行都要带上 `--suppressions-location`。

如果传入已存在的目录（或以 `/`、`\` 结尾的路径），Rslint 会在该目录下为每个项目单独存放 `rslint-suppressions_<hash>` 文件。

## 命令行选项 \{#options}

| 选项                              | 说明                                                                                     |
| --------------------------------- | ---------------------------------------------------------------------------------------- |
| `--suppress-all`                  | 记录当前所有 `error` 级别的规则报错                                                      |
| `--suppress-rule <rules>`         | 记录指定规则的 `error` 级别报错（可多次传入，支持逗号分隔或 `"[rule1,rule2]"` 列表格式） |
| `--suppressions-location <path>`  | 指定抑制文件或目录路径（默认为 `rslint-suppressions.json`）                              |
| `--prune-suppressions`            | 下调抑制文件中的报错计数，并删除不再需要的记录                                           |
| `--pass-on-unpruned-suppressions` | 存在未清理的抑制记录时不失败（不返回退出码 `2`）                                         |

## 注意事项 \{#notes}

- **只抑制 `error` 级别的规则报错**：设为 `"warn"` 的规则仍会输出警告并计入 `--max-warnings`；语法错误和 TypeScript 编译器报错（`--type-check`）也会照常输出。
- **模式参数互斥**：单次运行 `rslint` 时，`--suppress-all`、`--suppress-rule` 和 `--prune-suppressions` 最多只能传入其中一个。
- **`--type-check-only`**：该模式下会跳过抑制文件，且不能与 `--suppress-all`、`--suppress-rule` 或 `--prune-suppressions` 同时使用。
- **检查未完成时不会误删记录**：对于被忽略或存在语法错误的文件，以及未能完成检查的规则或文件（例如配置或插件报错时），Rslint 都会保留原有的抑制计数。
- **避免并发写入**：不要让多个进程同时对同一个抑制文件执行记录或清理。可以在项目根目录统一运行一次 Rslint，或用 `--suppressions-location` 为每个并行任务指定独立的抑制文件。
