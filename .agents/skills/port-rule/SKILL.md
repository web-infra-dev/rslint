---
name: port-rule
description: Port a new ESLint core or plugin rule to rslint. Use for rules not implemented yet, not for fixing, reviewing, or optimizing an existing rule.
---

# Port Rule

Follow [AGENTS.md](../../../AGENTS.md) for branches, scoped verification, and Go `_upstream_test.go` / `_extras_test.go` layout.

## Upstream & Compatibility

- Pin upstream source, tests, and docs to the latest released tag (or user-supplied version), not `main`. Use `node .agents/skills/port-rule/scripts/search_rule.mjs <rule-name>` for discovery when needed.
- Reuse existing `internal/utils` (`ecmascript`, `esregexp`, `minimatch3`, `isglob`, `scopeanalysis`, `referencetracker`), `ctx.Refs`, `ctx.Comments.All()`, `ctx.Globals`, and `ctx.Program()`. Put plugin-specific shared logic in `<plugin>util`, general AST/type helpers in `internal/utils`, and cross-file/source services in `internal/program`.
- Document any narrow edge difference for users in `<rule>.md` under `Differences from upstream` with concrete distinguishable examples and a regression test. Do not silently drop options or upstream cases.
- Do not register both a core and `@typescript-eslint/` alias for one port.
- **TypeChecker availability**: Set `RequiresTypeInfo: true` only on type-aware plugin rules; **never** set it on core ESLint rules (core rules must run on JS files—guard `ctx.TypeChecker == nil` at the call site instead).

## Non-Obvious tsgo vs ESTree Deltas & API Gotchas

Check only the AST shapes and helpers the rule actually uses:

| ESTree concept / API                          | tsgo representation & gotcha                                                                                                                                                                                                                                                                                                                    |
| --------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Transparent parentheses / JS JSDoc casts      | Explicit `KindParenthesizedExpression`; unwrap with `utils.ESTreeRuntimeExpression` (preserves authored TS assertions) or `ast.SkipParentheses`. For call callees, pass raw `CallExpression.Expression` to `utils.ESTreeCallCallee` (do not strip parens first, since parens break optional chains). Use `utils.ESTreeParent` for parent walks. |
| `ChainExpression`                             | Absent in tsgo; links carry `NodeFlagsOptionalChain`. Check `ast.IsOptionalChain`, `ast.IsOptionalChainRoot`, `ast.IsOutermostOptionalChain`.                                                                                                                                                                                                   |
| `JSXMemberExpression` (`<Foo.Bar />`)         | Parses as `PropertyAccessExpression`; guard member listeners with `utils.IsInJsxTagName(node)`.                                                                                                                                                                                                                                                 |
| `Literal`                                     | Split across `NumericLiteral`, `StringLiteral`, `BigIntLiteral`, `RegularExpressionLiteral`, `TrueKeyword`/`FalseKeyword`/`NullKeyword`, `NoSubstitutionTemplateLiteral`. **`NumericLiteral.Text` is decimal-normalized** (`0x1` -> `"1"`); use `scanner.GetSourceTextOfNodeFromSourceFile(sf, node, false)` for raw source text.               |
| `AssignmentExpression` / `SequenceExpression` | Both are `BinaryExpression`; switch on `OperatorToken.Kind`.                                                                                                                                                                                                                                                                                    |
| `VariableDeclaration` in `for` headers        | Statement has `VariableStatement -> VariableDeclarationList`; loop headers have bare `VariableDeclarationList`. Listen on `KindVariableDeclarationList`.                                                                                                                                                                                        |
| Object literal `Property`                     | Split into 5 kinds: `PropertyAssignment`, `MethodDeclaration`, `ShorthandPropertyAssignment`, `GetAccessor`/`SetAccessor`, `SpreadAssignment`. Computed keys wrap in `KindComputedPropertyName`; `PrivateIdentifier.Text` includes `#`.                                                                                                         |
| Node start / text                             | Raw `node.Pos()` includes leading trivia; use `utils.TrimNodeTextRange`, `utils.TrimmedNodeText`, and `ctx.ReportNode`.                                                                                                                                                                                                                         |
| Annotated declarator/param span               | tsgo's name identifier excludes `: Type` (ESTree includes it); note in `<rule>.md` if reporting on declarator/param names.                                                                                                                                                                                                                      |
| `ast.GetThisContainer`                        | Treats `PropertyDeclaration`, `ClassStaticBlockDeclaration`, `ModuleDeclaration` as `this` containers—does **not** match ESLint's scope model.                                                                                                                                                                                                  |
| Static key evaluators                         | `StaticStringEvaluator` (`NewStaticStringEvaluatorWithoutScope`) evaluates computed expressions; `GetStaticPropertyName` / `AccessExpressionStaticName` / `IsSameReference` have narrower contracts—do not substitute by name similarity.                                                                                                       |
| `Program.ResolveModule`                       | `ok` can be `true` with `target == nil` (resolved outside materialized Program sources); require `target != nil` before reading another file's AST.                                                                                                                                                                                             |
| `utils/packagejson` & `utils/npmsemver`       | `FindNearest` stops at an invalid nearest `package.json`, while `FindNearestValid` skips invalid objects. `npmsemver`'s `IsAtLeast` and `IsSubsetOf` are not interchangeable.                                                                                                                                                                   |

## Options, Edits & Coverage

- **Schema**: Declare `Schema` (`rule.EmptyArraySchema` when there are no options, or embed Draft 4 `<rule>.schema.json`; wrap positional arrays as `{"type":"array","items":[...],"minItems":0,"maxItems":N}`). Keep runtime defaults in the parser because schema defaults do not instantiate omitted outer objects.
- **Deferred edits**: New rules with fixes/suggestions must use `Report*WithDeferredFixes` / `Report*WithDeferredSuggestions` / `Report*WithDeferredFixesAndSuggestions` so diagnostics-only runs skip edit construction. Add an `EditDemand` test (`EditDemandNone`, `EditDemandAutofix`, `EditDemandSuggestion`, `EditDemandAll`) in `_extras_test.go`.
- **Go test assertions**: `Message`, `EndLine`, and `EndColumn` are only checked when provided—assert exact message variants, UTF-16 start/end ranges, and `Output` / `Suggestions` across reporting shapes. Pass JSON-shaped options (`map[string]any` / `[]any`), not typed Go structs (`[{}]` is valid only when schema permits an empty object). Keep unsupported upstream cases as explained skips; never add Markdown `cspell` directives or suppress lint to get green.
- **Shadowing & references**: Prefer `ctx.Refs.Resolve` + `utils.IsValueSymbolDeclaredInFile` (or `ctx.Refs.ResolveInFile` when excluding ambient/lib globals) over calling `ctx.TypeChecker.GetSymbolAtLocation` directly; guard `ctx.Refs == nil` for manually assembled contexts.

## Integration, New Plugins & Differential Validation

- **Existing family registration**: Add core rules to `internal/rules/all.go` (`coreRules()`); add plugin rules to `internal/plugins/<go-plugin>/all.go` (`GetAllRules()`). Non-obvious dir/suite mappings: `typescript` -> `typescript-eslint`, `jsx_a11y` -> `eslint-plugin-jsx-a11y`, `react_hooks` -> `eslint-plugin-react-hooks`. Preserve `/` inside plugin-local names as subdirectories (e.g. `node/prefer-global/url` -> `prefer_global/url/`).
- **Rule docs & contract check**: Write a sibling `<rule>.md` with bare H1 `# <rule-name>` (no plugin prefix). Run `go test ./internal/rules -run '^(TestAllContainsEveryGoRuleExactlyOnce|TestBundledPluginDeclarationsCoverCatalogNamespaces|TestRuleSourceTreeMatchesCatalog|TestRuleStaticInvariants|TestRuleTestFileLayout|TestVFSAndTsgoPathsNormalized)$'` after registration.
- **First native rule of a new plugin** (directories are not auto-discovered):
  1. Add `internal/plugins/<go-plugin>/all.go` (`GetAllRules()`) and wire it into `internal/rules/all.go`.
  2. Add `internal/plugins/<go-plugin>/plugin.go` (`PLUGIN_NAME`, consumed by `scripts/gen-rule-manifest.js`).
  3. Add native plugin declarations in `internal/config/plugin_declarations.go`, `packages/rslint/src/config/define-config.ts` (`NATIVE_PLUGINS` and `NATIVE_PLUGIN_DECL_ALIASES` when an `eslint-plugin-*` alias exists), and the shared fixture `internal/config/testdata/bundled_plugins.json`, then run `go test ./internal/config -run Plugin`.
  4. Register docs prefix/group/presets in `website/theme/plugin-registry.ts` (single source of truth for `RuleConfig.tsx` and docs tables).
  5. Verify `scripts/gen-rule-manifest.js` maps the new group to its JS suite and rule docs, and that generated examples declare explicit `plugins` when no preset exists.
- **Dogfooding**: If the plugin is already enabled in repo-root `rslint.config.ts`, add the new rule at `warn` before verification; otherwise do not enable a plugin or modify presets as a side effect of porting.
- **Build order & JS mirror**:
  - Refresh schemas **before** `pnpm --filter @rslint/core build:js`: `go run ./tools/dump_rule_schemas > packages/rslint/rule-schemas.json`.
  - Rebuild `@typescript-eslint/rule-tester` (`pnpm --filter @typescript-eslint/rule-tester build`) if a test imports it and its `dist` is missing/stale.
  - Register the single JS upstream mirror in `packages/rslint-test-tools/rstack.config.mts` (`include`), using JS/TS config (`rslint.config.mjs`), never a new legacy `rslint.json`.
  - Inspect the suite's local `rule-tester.ts` wrapper before copying cases—wrappers differ (e.g., `jsx-a11y` does not assert snapshots, message IDs, or positions; some wrappers lack `skip`). Use `-u` only to generate intentional snapshots, review them against upstream, then re-verify with `CI=true`.
- **Differential validation**: For non-trivial semantics, compare against the pinned upstream version on real files. Always include a known positive match so two empty outputs cannot masquerade as alignment, and confirm both tools actually parsed/linted the same files with the rule enabled. CLI `--format jsonline` omits message IDs and edits—use `lint` from `@rslint/core/internal` for full parity.
