---
description: '安装 Rstack VS Code 扩展，在编辑器中实时提示 Rslint 问题，支持快速修复和保存时自动修复。'
---

# VS Code 扩展 \{#vscode-extension}

Rslint 的编辑器集成由 [Rstack 扩展](https://github.com/rstackjs/rstack-editor) 统一提供，该扩展同时支持 Rstest 测试和 `rs fmt` 格式化。

可从 [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=rstack.rstack) 安装 `rstack.rstack`；如果使用 Cursor、Trae、VSCodium 等编辑器，可从 [Open VSX](https://open-vsx.org/extension/rstack/rstack) 安装。

扩展本身不内置 Rslint，而是直接使用项目本地安装的 `@rslint/core`，确保编辑器与 CLI 版本一致，并自动读取 `rslint.config.ts`。借助项目内的语言服务器，扩展支持实时问题提示、快速修复（Code Actions）、保存时自动修复和多工作区。

:::warning 提示

原 `rstack.rslint` 扩展已停止维护。如已安装，请卸载或禁用，避免同时运行多个 Rslint 实例。

:::

## 扩展设置 \{#settings}

| 设置项                       | 默认值 | 说明                                                                     |
| ---------------------------- | ------ | ------------------------------------------------------------------------ |
| `rstack.rslint.enable`       | `true` | 是否启用 Rslint 集成。                                                   |
| `rstack.rslint.corePath`     | —      | 指定 `@rslint/core` 包目录或其 `package.json` 路径，设置后不再自动查找。 |
| `rstack.rslint.trace.server` | `off`  | LSP 追踪日志级别：`off`、`messages` 或 `verbose`。                       |

## 保存时自动修复 \{#auto-fix-on-save}

在 VS Code 设置（`.vscode/settings.json`）中添加以下配置，即可在保存文件时自动修复 Lint 问题：

```json
{
  "editor.codeActionsOnSave": {
    "source.fixAll.rslint": "explicit"
  }
}
```

| 可选值       | 说明                                               |
| ------------ | -------------------------------------------------- |
| `"explicit"` | 仅在手动保存（Ctrl+S / Cmd+S）时修复（**推荐**）。 |
| `"always"`   | 每次保存都会修复，包括自动保存。                   |
| `"never"`    | 关闭保存时自动修复。                               |
