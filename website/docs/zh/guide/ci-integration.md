---
description: '在 CI 中运行 Rslint，生成 GitHub Actions 行内标注，并按需开启类型检查、限制警告数量或只输出错误。'
---

# CI 集成 \{#ci-integration}

## GitHub Actions

加上 `--format github`，可以直接在 Pull Request 的 diff 中显示行内标注：

```yaml
name: Lint
on: [push, pull_request]
jobs:
  lint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-node@v4
        with:
          node-version: 22
      - run: npm ci
      - run: npx rslint --format github .
```

Rslint 检测到 `GITHUB_ACTIONS` 环境变量时，会自动开启彩色输出。

## 其他 CI 环境 \{#other-ci-environments}

```bash
# 有错误即失败（返回非零退出码）
npx rslint .

# 同时运行代码检查和类型检查
npx rslint --type-check .

# 有错误，或警告超过 10 条时失败
npx rslint --max-warnings 10 .

# 只输出错误，精简 CI 日志
npx rslint --quiet .
```
