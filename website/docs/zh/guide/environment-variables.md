---
description: 'Rslint 会根据环境变量 NO_COLOR、FORCE_COLOR 和 GITHUB_ACTIONS 控制终端彩色输出，CLI 参数 --no-color 和 --force-color 优先级更高。'
---

# 环境变量 \{#environment-variables}

Rslint 会根据以下环境变量控制终端彩色输出：

| 环境变量         | 说明                                    |
| ---------------- | --------------------------------------- |
| `NO_COLOR`       | 关闭彩色输出                            |
| `FORCE_COLOR`    | 强制开启彩色输出                        |
| `GITHUB_ACTIONS` | 在 GitHub Actions CI 中自动开启彩色输出 |

CLI 参数 `--no-color` 和 `--force-color` 的优先级高于环境变量。
