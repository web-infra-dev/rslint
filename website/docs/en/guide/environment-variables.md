---
description: 'Configure Rslint terminal colors and Go runtime memory limits with NO_COLOR, FORCE_COLOR, GITHUB_ACTIONS, and GOMEMLIMIT.'
---

# Environment Variables

Rslint respects the following environment variables:

| Variable         | Description                                                                         |
| ---------------- | ----------------------------------------------------------------------------------- |
| `NO_COLOR`       | Disable colored output                                                              |
| `FORCE_COLOR`    | Force colored output                                                                |
| `GITHUB_ACTIONS` | Automatically detected — enables colored output in GitHub Actions CI                |
| `GOMEMLIMIT`     | Override Go's soft memory limit and disable the automatic container/job quota guard |

CLI flags `--no-color` and `--force-color` take precedence over color environment variables.

## `GOMEMLIMIT`

When `GOMEMLIMIT` is unset and Rslint detects an active container or job memory quota (Linux cgroup v1/v2 or Windows Job Object), Rslint automatically sets Go's soft memory limit to leave headroom for non-heap memory, OS overhead, and sibling processes (such as the Node CLI wrapper and JS plugin workers):

- Targets **75%** of the detected quota, with the remaining reserve clamped between **256 MiB** and **1 GiB**, and a **256 MiB** minimum floor.
- Does not apply when no container or job quota is active (for example on macOS or non-containerized workstations) or when the quota is at or below 256 MiB.

Setting `GOMEMLIMIT` explicitly (for example `GOMEMLIMIT=4GiB` or `GOMEMLIMIT=off`) overrides and disables the automatic container guard, and is also respected by Rslint's internal memory-tier scheduler.
