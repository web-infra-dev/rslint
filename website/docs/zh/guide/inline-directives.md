---
description: '在代码中使用 rslint- 或 eslint- 行内注释，对后续代码或单行禁用、重新启用 Rslint 规则。'
---

# 行内注释 \{#inline-directives}

Rslint 支持在代码中用 `rslint-` 或 `eslint-` 行内注释禁用或重新启用规则，两种前缀完全等效。

## 禁用文件后续规则 \{#disable-for-the-rest-of-the-file}

```ts
/* rslint-disable */
// 从当前位置起禁用所有规则

/* rslint-disable @typescript-eslint/no-explicit-any */
// 从当前位置起禁用指定规则
```

## 重新启用规则 \{#re-enable-rules}

```ts
/* rslint-enable */
// 重新启用之前禁用的所有规则

/* rslint-enable @typescript-eslint/no-explicit-any */
// 重新启用指定规则
```

## 禁用当前行规则 \{#disable-for-the-current-line}

```ts
// 仅对当前行禁用所有规则
const x: any = 1; // rslint-disable-line

// 仅对当前行禁用指定规则
const y: any = 2; // rslint-disable-line @typescript-eslint/no-explicit-any
```

## 禁用下一行规则 \{#disable-for-the-next-line}

```ts
/* rslint-disable-next-line */
const x: any = 1;

// 禁用下一行的多个规则
/* rslint-disable-next-line @typescript-eslint/no-explicit-any, @typescript-eslint/no-unsafe-call */
const y: any = fn();
```

## 注意事项 \{#notes}

- 为兼容 ESLint，支持 `eslint-disable`、`eslint-enable`、`eslint-disable-line` 和 `eslint-disable-next-line`。`rslint-` 与 `eslint-` 前缀可混用（例如用 `rslint-disable` 禁用后，再用 `eslint-enable` 重新启用）。
- `disable` 和 `enable` 必须使用块注释（`/* */`）；`disable-line` 和 `disable-next-line` 同时支持块注释和单行注释（`//`）。
- `disable-line` 注释不能跨行；`disable-next-line` 块注释可以跨行，对 `*/` 所在行的下一行生效。
- 不指定规则名时，指令会禁用或重新启用所有规则。
- 指定多个规则名时，用英文逗号（`,`）分隔。
- 附带说明时：
  - 在指令或规则名后加上至少两个连字符（如 `--`），且两侧必须有空格或换行等空白字符，例如 `rslint-disable-next-line no-console -- 临时兼容方案`。
  - 块注释中的说明可以跨行，也可以留空（此时连字符后仍需保留空白字符，例如 `/* rslint-disable-next-line no-console -- */`）。
