---
description: '在 Rslint 的 languageOptions 中设置模块类型、管理 ECMAScript 标准与自定义全局变量，以及自动查找或手动指定 TypeScript 项目。'
---

# languageOptions

- **类型**：`object`

为匹配的文件配置 JavaScript 语言环境和 TypeScript 项目信息。多个配置匹配同一文件时，`languageOptions` 中的嵌套对象（如 `parserOptions`、`globals`）会递归合并，数组和基本类型值则以后面的配置为准。

## languageOptions.ecmaVersion

- **类型**：`number | 'latest'`
- **默认值**：`'latest'`

决定原生规则能识别哪些标准 ECMAScript 全局变量。支持的数值与 ESLint、Espree 一致：`3`、`5`、版本别名 `6` 到 `17`，或年份 `2015` 到 `2026`（版本别名会自动映射到对应年份，如 `6` 对应 ES2015，`17` 对应 ES2026）。

`'latest'` 不固定对应某一年份，始终跟随 Rslint 当前对齐的 ESLint 版本。`ecmaVersion` 目前只控制标准全局变量，不会改变 TypeScript 解析器的语法版本。

```ts
{
  languageOptions: {
    ecmaVersion: 'latest',
  },
}
```

## languageOptions.sourceType

- **类型**：`'module' | 'script' | 'commonjs'`
- **默认值**：仅全小写 `.cjs` 扩展名为 `'commonjs'`，其余文件均为 `'module'`

设置文件的模块类型，决定检查时是否包含 CommonJS 全局变量（`require`、`module`、`exports`、`global`），以及顶层作用域是否为全局对象。

未配置时，Rslint 会在规则运行前按与 ESLint 一致的规则自动推断：仅全小写 `.cjs` 文件解析为 `'commonjs'`，其余文件（含未知扩展名和无扩展名文件）均为 `'module'`。手动指定 `sourceType` 后，该值会覆盖默认推断并对所有扩展名生效。

`sourceType` 不会影响 TypeScript 的语法解析或编译器模块解析。在原生规则中，只有读取了 `sourceType` 的才会受影响；仍按语法特征判断模块类型的规则（见各自文档）则保持原有行为。

`sourceType` 必须直接配置在 `languageOptions` 下，不支持旧版的 `languageOptions.parserOptions.sourceType` 写法。

```ts
{
  files: ['scripts/**/*.js'],
  languageOptions: {
    sourceType: 'commonjs',
  },
}
```

## languageOptions.parserOptions.projectService

- **类型**：`boolean`

自动为每个待检查文件查找所属的 TypeScript 项目，以运行类型感知规则。TypeScript 预设不会启用该选项，需手动开启。

Rslint 会从文件所在目录逐级向上查找（同级目录优先查 `tsconfig.json`，其次 `jsconfig.json`），直到找到一个通过 `files` 或 `include` 包含该文件的项目。

查找过程也会解析项目引用（project references），包括 `tsconfig.app.json` 这类自定义命名的配置文件。离文件最近的匹配项目优先于 Rslint 配置文件同级目录或当前工作目录下的其他 tsconfig。

JavaScript 文件使用同样的查找规则。即使项目设置了 `allowJs: false`，明确列在 `files` 中的 JS 文件依然可以获取类型信息；但 `include` 能否匹配 JS 文件仍由 `allowJs` 控制。

```ts
{
  languageOptions: {
    parserOptions: {
      projectService: true,
    },
  },
}
```

`projectService: true` 不能与字符串或数组形式的 `project`（包括 `[]`）同时生效，即使它们来自不同的匹配配置项也会报错。切换或关闭类型感知检查时，可按以下方式组合配置：

- **从手动 `project` 切换为自动查找**：同时设置 `project: false` 和 `projectService: true`。
- **关闭自动查找并改用手动 `project`**：设置 `projectService: false`，并配置显式的 `project`。
- **彻底关闭匹配文件的类型感知规则**：同时设置 `projectService: false` 和 `project: false`。

此外，尽管 `projectService` 的公开 TypeScript 类型为 `boolean`，JavaScript 配置中也支持传入 `projectService: null` 来重置继承的值。

当文件不在任何匹配项目中时，Rslint 不会像 typescript-eslint 那样直接拒绝检查，而是正常报告语法错误、运行不依赖类型的规则并应用自动修复，仅跳过类型感知规则。

仅被项目导入或引用、但未列入 `files` 或 `include` 的文件同样适用此行为（详见[项目外文件](/guide/type-checking#gap-files)）。不过，如果项目自身的 tsconfig 或 jsconfig 无效，Rslint 仍会报错。

另外，Rslint 不支持 typescript-eslint 的 `allowDefaultProject`、`defaultProject`、`loadTypeScriptPlugins` 和 `extraFileExtensions` 选项，也不支持 `project: true`（请改用 `projectService: true` 自动查找项目）。

如果 tsconfig 开启了 `disableReferencedProjectLoad`，Rslint 不会沿项目引用继续查找；开启 `disableSolutionSearching` 时，则不会继续向父目录搜索。

## languageOptions.parserOptions.tsconfigRootDir

- **类型**：`string`
- **默认值**：CLI 和 API 模式下为调用时的工作目录（cwd）；LSP 模式下为文档所在的工作区目录

指定 `projectService` 向上搜索的边界目录，必须为绝对路径。手动设置后，[`project`](#languageoptionsparseroptionsproject) 中的相对路径也会基于此目录解析。

`tsconfigRootDir` 本身不会指定任何 tsconfig，也不会限制项目可导入的文件范围。tsconfig 中的项目引用和 `extends` 仍可指向该目录之外；即使待检查文件不在该目录内，Rslint 依然会从文件所在目录向上查找所属项目。

未手动设置时，默认搜索边界始终取决于 Rslint 的调用上下文（见下表），即便使用了父目录中的配置，或通过 `--config`、API 的 `overrideConfigFile` 指定了配置文件也是如此。配置文件归属、引入的预设、内联覆盖配置和 `basePath` 都不会改变这一默认边界。

注意，默认边界仅限制 `projectService` 的搜索范围。只要未显式设置 `tsconfigRootDir`，`project` 中的相对路径仍按对应配置的 `basePath` 或配置文件所在目录解析。

| 调用方式                            | 默认搜索边界                 |
| ----------------------------------- | ---------------------------- |
| 在子包目录下运行 CLI                | 子包工作目录（cwd）          |
| 通过 API 加载配置文件或传入内联配置 | API 的 `cwd`                 |
| 用 LSP 打开单个或多个工作区中的文档 | 包含文档的最近一层工作区目录 |

在 LSP 模式下，特殊场景的默认边界规则如下：

- **未提供工作区信息**：依次回退到初始化根目录（initialization root）和 LSP 服务器的工作目录。
- **文档不在任何工作区内**：以文档所在目录作为搜索边界。
- **通过目录符号链接打开文档**：若符号链接指向某个工作区，仍沿用该工作区的搜索边界。

在子包目录下运行 CLI 时，若希望 `projectService` 向上查找父级项目，可将 `tsconfigRootDir` 手动设为仓库根目录（从仓库根目录启动 CLI 时默认即以此为边界）。如果文件被子包项目排除，且搜索边界内没有其他项目包含它，Rslint 只会对其运行不依赖类型的规则。

尽管 `tsconfigRootDir` 的公开 TypeScript 类型为 `string`，JavaScript 配置中也支持传入 `null` 来重置继承的值并恢复默认行为。此时，`project` 中的相对路径也会随之恢复默认基准目录（包括 `basePath`）。后续配置设为 `undefined` 不会重置，仍沿用继承的值。

## languageOptions.parserOptions.project

- **类型**：`string | string[] | false | null`

手动指定一个或多个 `tsconfig.json` 或 `jsconfig.json` 路径，也支持用 glob 模式匹配 Monorepo 中的多个项目。这些项目包含的文件都会获得完整的类型信息，从而支持 `@typescript-eslint/no-floating-promises`、`@typescript-eslint/await-thenable` 等类型感知规则。

若项目启用了 `allowJs`（`jsconfig.json` 默认启用，或设置了 `checkJs: true` 且未显式设为 `allowJs: false`），其中的 JavaScript 文件也能获取类型信息。

不在任何已配置项目中的文件依然会被检查，但 Rslint 只会运行不依赖类型的规则。

```ts
{
  languageOptions: {
    parserOptions: {
      projectService: false,
      project: ['./tsconfig.json', './packages/*/tsconfig.json'],
    },
  },
}
```

执行代码检查时，只有匹配当前文件的配置才会生效，且后续配置的 `project` 会直接替换之前的列表。Rslint 会按顺序遍历该列表，选用第一个通过 `files` 或 `include` 包含当前文件的项目。

如果文件仅被项目导入，Rslint 仍会跳过其类型感知规则。需将其加入对应项目的 `files` 或 `include` 后才能启用。

| 按顺序匹配到的配置                             | 检查行为                                                          |
| ---------------------------------------------- | ----------------------------------------------------------------- |
| 先 `project: 'a.json'`，后 `project: 'b.json'` | 若 `b.json` 包含当前文件，则使用 `b.json`                         |
| 先 `project: 'a.json'`，后 `project: []`       | 跳过类型感知规则                                                  |
| 最终为 `project: false` 或 `null`              | 清空手动指定的项目；若开启了 `projectService: true`，仍会自动查找 |

`project` 中的相对路径和 glob 模式按以下优先级确定基准目录：

1. 手动设置的 `tsconfigRootDir`。
2. 对应配置的 [`basePath`](/config/base-path)。
3. 配置文件所在目录。

关于 API 内联配置及自定义配置文件路径的解析规则，详见 `basePath` 文档。

如果既未配置 `project`，也未开启 `projectService`，Rslint 仍会运行不依赖类型的规则，不会自动查找附近的 `tsconfig.json` 或 `jsconfig.json`。

使用 `--type-check` 或 `--type-check-only` 时，Rslint 会对所有已配置的 TypeScript 项目做完整类型检查（包括被导入的文件）。单独为某个文件关闭类型感知规则，不会让它跳过上述类型检查，详见[类型检查的范围](/guide/type-checking#what-gets-type-checked)。

## languageOptions.globals

- **类型**：`Record<string, boolean | null | 'true' | 'false' | 'readonly' | 'readable' | 'writable' | 'writeable' | 'off'>`

声明匹配文件中可用的全局变量。所有配置值都会统一转换为以下三种权限，对原生规则和第三方 ESLint 插件均生效：

- **可写**：`true`、`'true'`、`'writable'`、`'writeable'`
- **只读**：`false`、`null`、`'false'`、`'readonly'`、`'readable'`
- **禁用**：`'off'`

设为 `'off'` 可移除从前面配置继承的全局变量，也能禁用 ECMAScript 内置全局变量。涉及赋值检查的规则会区分只读与可写权限，例如 `no-global-assign` 会在修改只读全局变量时报错，修改可写变量时则放行。

```ts
{
  languageOptions: {
    globals: {
      BUILD_ID: 'readonly',
      testRuntime: 'writable',
    },
  },
}
```

ECMAScript 内置全局变量会按 `languageOptions.ecmaVersion` 自动声明（如 ES3 的 `Array`、ES2015 的 `Promise` 等）。浏览器（如 `window`、`document`）或 Node.js（如 `process`、`__dirname`）等特定运行时的全局变量默认不会启用。

`@rslint/core` 已内置 [`globals`](https://www.npmjs.com/package/globals) 并直接导出各环境的全局变量集合，无需单独安装依赖：

```ts
import { defineConfig, globals } from '@rslint/core';

export default defineConfig([
  {
    files: ['**/*.js'],
    languageOptions: {
      globals: {
        ...globals.browser,
        BUILD_ID: 'readonly',
      },
    },
  },
]);
```

导出的 `globals` 与直接引入同名 npm 包在集合名、变量名和布尔权限值（`false` 为只读，`true` 为可写）上完全一致。在发布包中，各环境集合会在首次访问对应属性时同步加载并缓存，因此导入 `@rslint/core` 不会一次性解析全部数据。

直接用对象展开语法（`...`）就能组合多个环境，写在后面的环境和显式属性优先级更高：

```ts
languageOptions: {
  globals: {
    ...globals.browser,
    ...globals.worker,
    location: 'off',
  },
}
```

`globals.node` 包含 CommonJS 全局变量（`require`、`module`、`exports`、`__dirname` 和 `__filename`）。如果 Node.js ESM 文件不需要这些变量，请改用 `globals.nodeBuiltin`。

为与上游 npm 包保持 API 一致，`globals` 也导出了 `builtin`、`es3`、`es5` 和 `es20xx` 等集合。不过，配置 ECMAScript 标准全局变量时仍推荐使用 `languageOptions.ecmaVersion`，以便让语法解析、原生规则和第三方 ESLint 插件保持在同一版本。

每个集合都属于显式的全局变量声明：它不会改变解析器的 ECMAScript 版本，且可以覆盖 `ecmaVersion` 自动引入的内置全局变量。例如，即使 `ecmaVersion` 设为 `2025`，只要引入的宿主环境集合包含 `Temporal`，该变量仍会被声明为全局变量。

已加载的集合会在内部缓存并共享，请始终通过对象展开来组合或覆盖，不要直接修改 `globals.browser` 等集合对象。仅调用 `Object.keys(globals)` 查看键名不会触发加载，但遍历读取所有属性或展开整个 `globals`（如 `{ ...globals }`）会一次性加载全部集合。

在扁平配置（flat config）中，匹配同一文件的多个配置会按顺序逐项合并 `globals`。建议配合 `files` 将环境集合限定在对应文件范围内；如需移除单个继承的全局变量，在后续配置中显式设为 `'off'` 即可（如 `{ process: 'off' }`）。

:::tip 提示
不同场景下，全局变量的来源不一样：

- **TypeScript 类型检查与类型感知规则**

  直接读取 `lib.dom.d.ts`、`@types/node` 以及项目中的 `.d.ts` 类型声明，不看 `languageOptions.globals`。

- **内置全局变量规则（如 `no-undef`、`no-global-assign`）**

  无论检查 TypeScript 还是 JavaScript 文件，都只看配置里的 `languageOptions.globals`，不读取 TypeScript 的 `.d.ts` 声明。

  TypeScript 预设默认对 TS 文件关闭了 `no-undef`；如果你手动开启这类规则，记得一并配置对应的运行环境（如 `globals.browser` 或 `globals.node`）。

- **第三方 ESLint 插件**

  在已配置 tsconfig / jsconfig 的项目中，第三方插件里按作用域检查变量的规则除了读取 `languageOptions.globals`，还能识别 tsconfig 的 `lib`（或 `target` 默认引入）中的部分全局名称（如 `URL`）；但 `window`、`document` 等宿主环境全局变量仍需要通过 `globals.browser` 或 `languageOptions.globals` 手动声明。

总之，`languageOptions.globals` 只决定 Lint 规则怎么判断“全局变量是否存在、是否可写”，不会改变 TypeScript 的类型信息——即使在这里把某个变量设为 `'off'`，类型检查和类型感知规则（包括第三方插件中的类型规则）依然以项目的 `.d.ts` 类型声明为准。
:::
