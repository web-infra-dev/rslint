---
description: '使用 Rslint 检查 TypeScript 类型错误，配置项目自动发现，并了解 --type-check 与 --type-check-only 的区别。'
---

# 类型检查 \{#type-checking}

Rslint 既可以在代码检查的同时报告 TypeScript 类型错误，也可以单独做类型检查。哪怕命令行只指定了单个文件，类型检查的范围依然是整个已配置的 TypeScript 项目（包括导入的文件）。

- `--type-check`：一次运行**同时**执行代码检查和类型检查。
- `--type-check-only`：仅做类型检查，跳过代码检查。

## 快速开始 \{#quick-start}

通过 `languageOptions.parserOptions.project` 指定项目的 tsconfig 路径：

```js
// rslint.config.mjs
export default [
  {
    files: ['**/*.ts'],
    languageOptions: {
      parserOptions: { project: ['./tsconfig.json'] },
    },
  },
];
```

然后运行：

```bash
rslint --type-check .         # 代码检查 + 类型检查
rslint --type-check-only .    # 仅类型检查
```

想启用类型感知规则，需要为代码检查的目标文件配置 `project` 或 `projectService`。两者都未配置时，不依赖类型信息的规则仍会正常运行。

`--type-check` 和 `--type-check-only` 的检查范围比代码检查更广，详见[类型检查的范围](#what-gets-type-checked)。

`project` 中相对路径的解析规则，见 [`project` 配置参考](/config/language-options#languageoptionsparseroptionsproject)。

## 自动发现项目 \{#automatic-project-discovery}

设置 [`projectService: true`](/config/language-options#languageoptionsparseroptionsprojectservice) 后，Rslint 会自动为每个目标文件匹配所属的 TypeScript 项目。它会查找离该文件最近、且在 `files` 或 `include` 中包含该文件的 tsconfig 或 jsconfig，必要时还会沿项目引用（project references）继续查找。TypeScript 预设不会自动开启该选项。

开启 `projectService: true` 后，发现项目的方式取决于命令行参数：

- **传入文件路径**：例如运行 `rslint --type-check-only packages/app/src/file.ts` 时，会找到该文件所属的 TypeScript 项目，并检查其中的全部文件（包括同级文件）。
- **未传入文件路径**：Rslint 会按代码检查的筛选规则选出当前目录下的文件，以此查找所属项目。`--type-check-only` 仍不会运行任何代码检查规则。

代码检查时，如果文件不属于任何已发现的项目，Rslint 仍会对它运行不依赖类型信息的规则，详见[项目外文件](#gap-files)。

不要对同一个文件同时配置 `projectService: true` 和字符串或数组形式的 `project`。如果想改用显式指定的 `project` 路径，将 `projectService` 设为 `false` 即可。覆盖方式和支持的选项见 [`projectService` 配置参考](/config/language-options#languageoptionsparseroptionsprojectservice)。

## 检查范围 \{#what-gets-type-checked}

`parserOptions.project` 支持传入一个或多个 tsconfig 路径：

```js
// 单个 tsconfig
parserOptions: { project: ['./tsconfig.json'] }

// 多个 tsconfig（适用于 Monorepo、独立的测试/构建配置等）
parserOptions: {
  project: ['./tsconfig.json', './packages/*/tsconfig.json'],
}
```

类型检查与代码检查对项目配置的处理方式不同：

- **类型检查（`--type-check` 与 `--type-check-only`）**

  会检查已加载的 Rslint 配置中声明的所有项目，即使某条配置项的 `files` 未匹配到任何目标文件。通过 `projectService` 自动发现的项目同样会被完整检查。

  如果后续配置覆盖或清空了 `project`，只会影响类型感知规则，不会将前面声明的项目移出类型检查范围。

- **代码检查规则**

  每个文件以最终匹配的 [`project` 或 `projectService` 配置](/config/language-options#languageoptionsparseroptionsproject)为准。这两个选项只用于提供类型信息，不会扩大代码检查的文件范围。

  如果两者均未配置，即使 Rslint 配置文件同级存在 `tsconfig.json`，代码检查也会跳过类型感知规则。

`project` 中的相对路径会按 `basePath` 和 `tsconfigRootDir` 解析。如果目标文件匹配到不同的 `tsconfigRootDir`，Rslint 会分别以这些目录为基准，检查配置中声明的 `project` 路径。

如果配置中未声明任何 `project` 路径，运行 `--type-check` 或 `--type-check-only` 时，Rslint 会默认使用与配置文件同级的 `tsconfig.json`（**普通代码检查不会启用**）：

- 如果文件开启了 `projectService`，或显式设置了 `project: false`、`project: null`、`projectService: false`，则不会额外启用这个默认项目。
- 配置 `project: []` 也会禁用该默认行为。
- 即使没有任何文件进入代码检查范围，只要同级 `tsconfig.json` 存在且该默认行为未被禁用，Rslint 仍会对它做类型检查。
- 该默认 `tsconfig.json` 始终只从配置文件同级目录查找，不受 `basePath` 和 `tsconfigRootDir` 影响。

**Rslint 会对每个项目做完整的类型检查，包括通过导入和引用加载的文件**。以下设置仅控制代码检查的文件范围，以及自动发现项目所依据的文件，不会将文件排除在项目的类型检查之外：

- Rslint 配置中的 `files`
- Rslint 配置中的 `ignores`（顶层或单条配置项内）
- `.gitignore`
- CLI 传入的文件或目录参数（例如 `rslint --type-check-only foo.ts` 仍会检查对应的整个项目，而不只是 `foo.ts`）

如果某个文件既被 tsconfig 包含，又命中了 Rslint 的 `ignores`，代码检查会跳过该文件，但**其类型错误仍会被报告**。

tsconfig 的 `exclude` 只限制 `include` 的匹配范围，被其他代码导入或引用的文件依然可能参与类型检查。想关闭单个文件的语义类型检查，可在文件中添加 `// @ts-nocheck`。

### 项目外文件 \{#gap-files}

有些文件（如脚本或配置文件）虽然在代码检查范围内，但不属于任何对应 TypeScript 项目的 `files` 或 `include`，这类文件称为项目外文件（_gap files_）。对这类文件，Rslint 仍会报告语法错误、运行不依赖类型信息的规则及其自动修复，但会跳过类型感知规则。

例如，假设 tsconfig 只配置了 `files: ["main.ts"]`（未配置 `include`），`main.ts` 导入了 `helper.ts`，且没有其他项目包含 `helper.ts`：

- 对 `helper.ts` 运行代码检查时，只会执行不依赖类型信息的规则。
- 把 `helper.ts` 加入 tsconfig 的 `files` 或 `include` 后，Rslint 就会对它启用类型感知规则。
- 由于该项目导入了 `helper.ts`，`--type-check` 和 `--type-check-only` 仍会报告其中的 TypeScript 类型错误。

开启 `projectService: true` 后，Rslint 可能会发现包含项目外文件的嵌套 tsconfig；如果仍没有项目包含该文件，类型感知规则依旧会被跳过。Rslint 不支持 typescript-eslint 的 `allowDefaultProject` 选项。

如果配置本身有误（比如 `project` 路径不存在或项目配置冲突），Rslint 不会静默跳过，而是直接报错。在编辑器里，这类错误会显示在受影响的文件上，其他文件仍按各自的配置正常工作。修正配置后，代码检查和自动修复就会恢复正常。

## 输出结果 \{#output}

类型错误的规则名为 `TypeScript(TS<code>)`，级别为 `error`：

```
  TypeScript(TS2322)  — [error] Type 'string' is not assignable to type 'number'.
  ╭─┴──────────( src/utils.ts:3:7 )─────
  │ 2 │  const name = 'hello';
  │ 3 │  const count: number = name;
  │ 4 │
  ╰────────────────────────────────
```

遇到嵌套类型错误时，Rslint 会逐层缩进，展示完整的 TypeScript 报错信息：

```
  TypeScript(TS2322)  — [error] Type 'B' is not assignable to type 'A'.
    The types of 'x.y.z' are incompatible between these types.
      Type 'number' is not assignable to type 'string'.
```

所有输出格式（`default`、`jsonline`、`github`、`gitlab`）都会包含类型错误。

### 运行状态 \{#lifecycle-status}

在 `default` 输出格式下，不同模式会显示对应的开始和结束状态行：

```
# 仅代码检查
start   Linting...
error   Lint failed with 3 errors and 1 warning in 120ms (42 files, 5 rules, 8 threads)

# --type-check
start   Linting and type checking...
error   Lint and type check failed with 3 lint errors, 2 TypeScript errors, and 1 warning in 120ms (47 files, 5 rules, 8 threads)

# --type-check-only
start   Type checking...
error   Type check failed with 2 TypeScript errors in 80ms (42 files, 8 threads)
```

在 `--type-check` 组合模式下，状态行中的文件总数会合并统计代码检查文件与对应 tsconfig 中 `files` / `include` 匹配到的文件（去重计数）。在支持彩色输出的终端中，括号内的执行详情会淡化显示。

### 退出码 \{#exit-codes}

| 退出码 | 说明                                                                |
| :----: | ------------------------------------------------------------------- |
|   0    | 没有错误（允许有警告，除非触发 `--max-warnings` 限制）。            |
|   1    | 存在代码检查错误、类型错误，或运行失败。                            |
|   2    | 参数用法有误：同时传入 `--type-check-only` 与 `--fix` 或 `--rule`。 |

## 与 `tsc --noEmit` 保持一致 \{#alignment-with-tsc---noemit}

对于同一个 TypeScript 项目，`--type-check` 和 `--type-check-only` 的检查结果与 `tsc --noEmit` / `tsgo --noEmit` 完全一致，包括错误码、文件路径、行号和列号。

不过，Rslint 不会报告不对应具体文件的 TypeScript 诊断，比如 `TS18003`（“No inputs were found in config file”）或 `TS5108`（已移除配置项的警告）。想查看这类配置级错误，直接运行 `tsc --noEmit` 即可。

## 在 CI 中替代 `tsc --noEmit` \{#replacing-tsc---noemit-in-ci}

```yaml
# 之前：分两步执行
steps:
  - run: npx tsc --noEmit
  - run: npx rslint .

# 之后：合并为一步
steps:
  - run: npx rslint --type-check .
```

如果想在 PR diff 中直接显示行内标注，可以指定 `github` 输出格式：

```yaml
- run: npx rslint --type-check --format github .
```

如果 CI 将代码检查和类型检查拆分为独立的 job，可在类型检查 job 中使用 `--type-check-only`：

```yaml
jobs:
  type-check:
    steps:
      - run: npx rslint --type-check-only .
  lint:
    steps:
      - run: npx rslint .
```

## `--type-check-only`

仅做 TypeScript 类型检查，不运行任何代码检查规则，检查的项目范围与 `--type-check` 完全相同。

```bash
rslint --type-check-only .
```

使用 `--type-check-only` 时无需再同时传入 `--type-check`。

### 与 `--type-check` 的区别 \{#vs---type-check}

| 参数                | 代码检查规则 | 类型诊断 | 隐藏跳过文件提示 <sup>\*</sup> |
| ------------------- | :----------: | :------: | :----------------------------: |
| `--type-check`      |      ✓       |    ✓     |               否               |
| `--type-check-only` |      ✗       |    ✓     |               是               |

<sup>\*</sup> 如果命令行显式指定的文件被忽略、不存在或类型不受支持，CLI 会向 stderr 输出[跳过文件的提示](/guide/cli#file-and-directory-arguments)。`--quiet` 和 `--type-check-only` 都会隐藏这类提示。被忽略的文件只要属于本次检查的项目，仍会接受 TypeScript 类型检查，详见[类型检查的范围](#what-gets-type-checked)。

## 与其他选项的组合 \{#flag-matrix}

| 选项             | `--type-check`                                                                   | `--type-check-only`                                    |
| ---------------- | -------------------------------------------------------------------------------- | ------------------------------------------------------ |
| `--fix`          | 仅修复代码检查问题；类型错误不支持自动修复。                                     | **不允许同时使用**（退出码 2）。                       |
| `--rule`         | 正常覆盖代码检查规则配置。                                                       | **不允许同时使用**（退出码 2）。                       |
| `--quiet`        | 隐藏代码检查警告和跳过文件提示；类型错误仍会显示。                               | 无效果（跳过代码检查，不会产生相关输出）。             |
| `--format`       | 类型错误同样按指定格式输出。                                                     | 按指定格式输出类型错误。                               |
| `--max-warnings` | 仅统计代码检查警告。                                                             | 警告数始终为 0（跳过代码检查）。                       |
| 文件 / 目录参数  | 指定代码检查的目标文件，并供 `projectService` 发现项目；类型检查仍针对整个项目。 | 供 `projectService` 发现项目；类型检查仍针对整个项目。 |
