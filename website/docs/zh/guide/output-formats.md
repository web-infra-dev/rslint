---
description: '通过 --format 指定 Rslint 检查结果的输出格式，支持终端默认输出、JSON Lines，以及 GitHub Actions 和 GitLab CI 格式。'
---

# 输出格式 \{#output-formats}

通过 `--format` 参数可以指定诊断结果的输出格式。

## default

默认格式，适合在终端直接查看，输出彩色代码片段并高亮显示诊断信息。

```bash
rslint .
```

```
start   Linting...

src/index.ts:5:7
  error  @typescript-eslint/no-unused-vars  'foo' is declared but its value is never read.

error   Lint failed with 1 error in 42ms (12 files, 1 rule, 8 threads)
```

终端支持彩色输出时，`start` 显示为加粗青色，`success` 为绿色，`error` 为红色；末尾括号里的执行详情整体淡化显示。

开启 `--type-check` 后，输出中会同时包含类型错误（详见[类型检查](/guide/type-checking)）：

```bash
rslint --type-check .
```

```
start   Linting and type checking...

src/index.ts:5:7
  error  @typescript-eslint/no-unused-vars  'foo' is declared but its value is never read.

src/utils.ts:3:7
  error  TypeScript(TS2322)  Type 'string' is not assignable to type 'number'.

error   Lint and type check failed with 1 lint error and 1 TypeScript error in 85ms (14 files, 1 rule, 8 threads)
```

同时执行代码检查和类型检查时，汇总行只显示一个文件总数（如上例中的 `14 files`），按代码检查目标文件与各 tsconfig 根文件去重后的并集计算。当 CLI 参数或 Rslint 忽略规则缩小了代码检查范围，而类型检查仍覆盖每个 tsconfig 的完整项目时，这个总数依然准确。

以下机器可读格式（`jsonline`、`github`、`gitlab`）在 stdout 只输出诊断结果，不包含 `default` 格式的状态提示、线程数和修复数量；开启 `--timing` 时，耗时统计表仍输出到 stderr。

## jsonline

每条诊断结果输出为一行紧凑 JSON，便于程序解析。

```bash
rslint --format jsonline .
```

## github

按 GitHub Actions 工作流命令格式输出，可直接在 Pull Request 的 diff 上生成标注。

```bash
rslint --format github .
```

## gitlab

按 [GitLab Code Quality](https://docs.gitlab.com/ci/testing/code_quality/) 格式输出单个 JSON 数组，可作为 GitLab CI 的 `codequality` 报告产物，在 Merge Request 中生成标注。

```bash
rslint --format gitlab . > gl-code-quality-report.json
```

```json
[
  {
    "description": "'foo' is declared but its value is never read.",
    "check_name": "@typescript-eslint/no-unused-vars",
    "fingerprint": "27e4b8b16cb47e2d6e6d4b8b6f6c6b6f",
    "severity": "major",
    "location": {
      "path": "src/index.ts",
      "lines": { "begin": 5, "end": 5 },
      "positions": {
        "begin": { "line": 5, "column": 7 },
        "end": { "line": 5, "column": 10 }
      }
    }
  }
]
```

`severity` 字段中，错误对应 `major`，警告对应 `minor`。

在 `.gitlab-ci.yml` 中将生成的报告配置为 `codequality` 产物即可：

```yaml
lint:
  script:
    - rslint --format gitlab . > gl-code-quality-report.json
  artifacts:
    reports:
      codequality: gl-code-quality-report.json
```
