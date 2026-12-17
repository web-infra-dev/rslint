---
description: '配置 Rslint 规则的级别与选项，包括插件前缀写法、数组格式和配置合并方式。'
---

# rules

- **类型**：`Record<string, RuleSeverity | readonly [RuleSeverity, ...options]>`
- **RuleSeverity**：`'off' | 'warn' | 'error' | 0 | 1 | 2`

配置每条规则的级别，并按需传入选项。

插件规则需要带上配置里声明的插件前缀，前缀与规则名用 `/` 分隔：

- **普通前缀（不以 `@` 开头）**：按第一个 `/` 拆分。例如 `custom/group/rule` 表示 `custom` 插件下的 `group/rule` 规则。
- **`@` 开头的前缀**：沿用 ESLint 的 scoped 写法，按最后一个 `/` 拆分。例如 `@scope/plugin/rule` 表示 `@scope/plugin` 插件下的 `rule` 规则。

在 `--rule` 参数和禁用注释里，也要填写带前缀的完整规则名。

规则级别支持以下取值：

| 取值           | 说明                   |
| -------------- | ---------------------- |
| `"error"`、`2` | 报错，并返回非零退出码 |
| `"warn"`、`1`  | 发出警告               |
| `"off"`、`0`   | 关闭规则               |

不需要传选项时，直接写级别即可：

```ts
{
  rules: {
    '@typescript-eslint/no-explicit-any': 'error',
    '@typescript-eslint/require-await': 'off',
  },
}
```

需要传选项时改用数组格式，第一项填级别，其余项依次作为选项传给规则：

```ts
{
  rules: {
    '@typescript-eslint/array-type': ['warn', { default: 'array-simple' }],
    '@typescript-eslint/no-unused-vars': [
      'error',
      {
        argsIgnorePattern: '^_',
        varsIgnorePattern: '^_',
      },
    ],
  },
}
```

如果级别无效或写法不符合上述格式，加载配置时会直接报错。

## 配置合并 \{#merging}

多条配置同时命中同一文件时，同名规则以后面的配置为准。如果后续只改了级别，原有选项会保留；只要在数组中传入任意选项，就会整体替换而非合并。

```ts
export default defineConfig([
  {
    rules: {
      '@typescript-eslint/no-unused-vars': ['error', { args: 'all' }],
    },
  },
  {
    files: ['tests/**'],
    rules: {
      // 只改级别，保留之前的 { args: 'all' } 选项
      '@typescript-eslint/no-unused-vars': 'warn',
    },
  },
]);
```

如需选用预设，请见[规则与预设](/config/rules-and-presets)；各条规则的具体选项见[规则参考](/rules/)。
