---
description: '通过 NO_COLOR、FORCE_COLOR、GITHUB_ACTIONS 和 GOMEMLIMIT 环境变量控制 Rslint 的终端彩色输出和 Go 运行时内存软上限。'
---

# 环境变量 \{#environment-variables}

Rslint 会识别以下环境变量：

| 环境变量         | 说明                                                          |
| ---------------- | ------------------------------------------------------------- |
| `NO_COLOR`       | 关闭彩色输出                                                  |
| `FORCE_COLOR`    | 强制开启彩色输出                                              |
| `GITHUB_ACTIONS` | 在 GitHub Actions CI 中自动开启彩色输出                       |
| `GOMEMLIMIT`     | 覆盖 Go 运行时内存软上限，并禁用自动容器/作业配额内存保护机制 |

CLI 参数 `--no-color` 和 `--force-color` 的优先级高于颜色相关环境变量。

## `GOMEMLIMIT` \{#gomemlimit}

当未设置 `GOMEMLIMIT` 且 Rslint 检测到当前进程受容器或作业内存配额约束（Linux cgroup v1/v2 或 Windows Job Object）时，Rslint 会自动设置 Go 运行时内存软上限，为非堆内存、操作系统开销以及共享同一配额的同级进程（例如 Node CLI 父进程和 JS 插件 worker）预留空间：

- 目标上限为检测到配额的 **75%**，预留空间限制在 **256 MiB** 到 **1 GiB** 之间，且设置下限不低于 **256 MiB**。
- 当未检测到容器或作业内存配额（例如 macOS 或非容器化本地开发机），或配额不超过 256 MiB 时不会生效。

显式设置 `GOMEMLIMIT`（例如 `GOMEMLIMIT=4GiB` 或 `GOMEMLIMIT=off`）会覆盖并禁用该自动保护逻辑，Rslint 内部的内存分层调度器也会同时遵循显式设置的上限。
