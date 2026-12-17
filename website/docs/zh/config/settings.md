---
description: '通过 Rslint 的 settings 定义共享设置，供原生规则和兼容的 ESLint 规则读取。'
---

# settings

- **类型**：`Record<string, any>`

为当前配置匹配的文件定义共享设置，原生规则和兼容的第三方 ESLint 规则都可以从上下文中读取。

```ts
{
  files: ['**/*.tsx'],
  settings: {
    react: {
      version: 'detect',
    },
    'jsx-a11y': {
      polymorphicPropName: 'as',
    },
  },
}
```

如果同一个文件匹配到多条包含 `settings` 的配置，嵌套的普通对象会递归合并，数组和原始值则由后面的值直接覆盖。

```ts
export default defineConfig([
  {
    settings: {
      react: { version: 'detect', runtime: 'automatic' },
    },
  },
  {
    files: ['legacy/**'],
    settings: {
      // 匹配的文件会保留 version，仅覆盖 runtime
      react: { runtime: 'classic' },
    },
  },
]);
```
