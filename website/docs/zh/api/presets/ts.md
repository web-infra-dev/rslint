---
description: '使用 Rslint 的 ts 预设配置 TypeScript 检查，涵盖推荐、严格、代码风格及其类型感知版本。'
---

# ts

`ts` 提供 Rslint 已内置的 [typescript-eslint 8.x](https://v8--typescript-eslint.netlify.app/rules/) 规则，以及推荐、严格、代码风格预设（均含类型感知版本）。

```ts
import { defineConfig, ts } from '@rslint/core';

export default defineConfig([ts.configs.recommended]);
```

`ts.configs.base` 只注册 `@typescript-eslint` 插件，不启用任何规则；其他所有 `ts.configs.*` 预设都已包含它。

和上游 typescript-eslint 一样，所有 `ts.configs.*` 预设都不会自动配置 `projectService` 或 `project`。使用 `*TypeChecked` 预设或其他类型感知规则时，请在 `languageOptions.parserOptions` 中开启 [`projectService: true`](/config/language-options#languageoptionsparseroptionsprojectservice) 自动查找 TypeScript 项目，或通过 `project` 手动指定 tsconfig 路径。

## 预设 \{#presets}

| 预设                                | 说明                                             | 规则列表                                                       | 对应上游配置                                                                                                                              |
| ----------------------------------- | ------------------------------------------------ | -------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| `ts.configs.base`                   | 只注册 `@typescript-eslint` 插件，不启用任何规则 | —                                                              | [`typescript-eslint` `configs.base`](https://v8--typescript-eslint.netlify.app/users/configs/#base)                                       |
| `ts.configs.recommended`            | TypeScript 推荐规则                              | [查看规则 →](/rules/?preset=ts.configs.recommended)            | [`typescript-eslint` `configs.recommended`](https://v8--typescript-eslint.netlify.app/users/configs/#recommended)                         |
| `ts.configs.recommendedTypeChecked` | 在 `recommended` 基础上增加类型感知规则          | [查看规则 →](/rules/?preset=ts.configs.recommendedTypeChecked) | [`typescript-eslint` `configs.recommendedTypeChecked`](https://v8--typescript-eslint.netlify.app/users/configs/#recommended-type-checked) |
| `ts.configs.strict`                 | 在 `recommended` 基础上增加更严格、偏主观的规则  | [查看规则 →](/rules/?preset=ts.configs.strict)                 | [`typescript-eslint` `configs.strict`](https://v8--typescript-eslint.netlify.app/users/configs/#strict)                                   |
| `ts.configs.strictTypeChecked`      | 在 `strict` 基础上增加类型感知规则               | [查看规则 →](/rules/?preset=ts.configs.strictTypeChecked)      | [`typescript-eslint` `configs.strictTypeChecked`](https://v8--typescript-eslint.netlify.app/users/configs/#strict-type-checked)           |
| `ts.configs.stylistic`              | TypeScript 代码风格规则                          | [查看规则 →](/rules/?preset=ts.configs.stylistic)              | [`typescript-eslint` `configs.stylistic`](https://v8--typescript-eslint.netlify.app/users/configs/#stylistic)                             |
| `ts.configs.stylisticTypeChecked`   | 在 `stylistic` 基础上增加类型感知规则            | [查看规则 →](/rules/?preset=ts.configs.stylisticTypeChecked)   | [`typescript-eslint` `configs.stylisticTypeChecked`](https://v8--typescript-eslint.netlify.app/users/configs/#stylistic-type-checked)     |

配置时从 `recommended` 或 `strict` 系列中选一个，再按需叠加一个 `stylistic` 预设即可，一般无需单独引入 `ts.configs.base`。更多选用与组合建议，详见[规则与预设](/config/rules-and-presets)。
