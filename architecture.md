# Architecture Overview

High-level system boundaries and cross-process contracts for Rslint. Package dependency rules are enforced mechanically by `.golangci.yml` (`depguard`), `internal/linter/pipeline_architecture_test.go`, `internal/output/dependency_architecture_test.go`, and `packages/rslint/tests/languages/js/boundary.test.ts`; exact Go/TS types live in source.

## Entrypoints

- **`cmd/rslint/`**: Single Go binary serving CLI (default), stdio JSON IPC (`--api`, consumed by `packages/rslint` and `packages/rslint-wasm`), and LSP (`--lsp`, consumed by external `rstackjs/rstack-editor`).
- **`cmd/tsgo/`**: Standalone compiler inspection tool (`project --api` for `crates/tsgo-client`; `config` printing resolved `FinalCompilerOptions` JSON), bypassing the lint framework.
- **`packages/rslint/`**: Node CLI wrapper (forwarding raw `argv` and runtime facts `stdoutIsTTY`/`startTimeMs` to Go, where `cmd/rslint/lint_options.go` owns all CLI flag parsing, ordering, and validation), JS API, config-module host (`./config-loader`), and ESLint-plugin worker host (`./eslint-plugin`, splitting `languages/js` strictly below `eslint-plugin`).
- **`typescript-go/` & `shim/`**: Pinned `microsoft/TypeScript` submodule (`go.work` maps `typescript-go/tsc`) and generated bridge packages updated via `tools/update-typescript-go.sh`.

## One-Way Lint Path Ownership

```text
Config discovery (internal/config/discovery)
  -> Frozen targets & config owners (internal/config/target)
  -> Generation / transport / presentation / commit adapters (cmd/rslint, internal/api/server, internal/lsp)
  -> internal/linter.RunPipeline:
       plan & acquire Program bindings (internal/program/loader or LSP resident store)
       -> PrepareLintPlan (exact bound targets + frozen rules + checker grant)
       -> single-DFS native traversal + shared-budget JS plugin dispatch
       -> in-memory bounded autofix rounds (up to 10 rounds)
       -> optional one-shot terminal commit (FinalChangeCommitter)
  -> Presentation projection (internal/output for CLI, wire models for API/LSP)
```

Downstream stages validate or project upstream decisions without rediscovering configs, adding targets, or exposing private compiler Program backends through `RuleContext`.

## Non-Obvious Cross-System Contracts

- **Config discovery & `.gitignore`**: Go owns candidate discovery (`.js` -> `.mjs` -> `.ts` -> `.mts`), `.git`/`node_modules` boundaries, directory-frontier `.gitignore` pruning, and effective IDs; Node only executes exact requested modules in a transaction (`loadConfigs` -> `activateConfigs`). Literal file arguments are the sole exception that searches nearest-first across authored global ignores (falling back to a loadable ancestor) and produces an explicit-only owner that never alters automatic directory ownership. `rslint.json`/`rslint.jsonc` are migration-only via `--init`.
- **CLI stdout/stderr synchronization**: In IPC CLI mode, Go sends the lifecycle start line as an acknowledged `output` request (Node replies only after stdout writes flush) and sends a terminal `shutdown` request before emitting deferred stderr (e.g. `--timing`), so merged `2>&1` output never interleaves stderr before/inside the report.
- **Autofix & edit demand**: CLI/API/LSP share `RunPipeline`'s 10-round in-memory autofix loop; intermediate rounds never write to disk or mutate editor state. Native consumers pass an explicit `EditDemand` mask (`EditDemandNone` for lint-only CLI) so deferred fix/suggestion builders skip edit construction when not requested or suppressed.
- **LSP lifecycle**: `internal/lsp` owns selected resident `Program`s (released when the last selecting open document closes) without creating a full TypeScript language-service `Session`. Config refresh is transactional (`rslint/configRefresh` driving `loadConfigs`/`activateConfigs`/`commitConfigs`/`abortConfigs`), and an optional `configPath` on the first refresh is fixed for the server's lifetime. Incoming edits and outgoing diagnostics use LSP UTF-16 coordinates mapped across leading BOMs.
- **Third-party ESLint plugins**: `internal/languages/js/estree` projects existing `SourceFile`s (including leading shebang comments) to binary wire frames sent over reverse IPC (`pluginLint` in native CLI/API IPC; `rslint/pluginLint` in LSP, forwarding Go's `cwd` as `context.cwd`) to Node workers (using Espree's JS/JSX contract for untyped JS/JSX and TypeScript ESTree's contract for TS/TSX and typed JS/JSX). Typed JS plugin sessions query Go's `Program` via `internal/typeservice` (`typeService` in native IPC; `rslint/typeService` in LSP) after native lint completes on that Program so checker leases never race; `parserServices` exposes TypeScript 6+ enum layouts directly via checked-in generated tables (`packages/rslint/src/languages/js/type-service-compiler-data.generated.ts`, no runtime `typescript` dependency and no TS 5.x translation layer, so plugins reading compiler enums require `typescript >= 6`).
- **Playground / WASM**: Runs `cmd/rslint --api` in a browser worker (`packages/rslint-wasm`) for both `internal/linter` and `internal/inspector`. User JS configs evaluate inside an opaque-origin iframe (`sandbox="allow-scripts"`) + Blob worker under CSP; allowlisted dependency `.d.ts` graphs fetched from `esm.sh` are passed in `fileContents` with `files` pinned to the user source so declarations type-check without being linted.
- **Release lines**: Unified npm packages use `scripts/version.mjs` + `.github/workflows/release.yml` (explicitly excluding `packages/tsgo`); `tsgo-client` and `@rslint/tsgo-server` ship on an independent line via `pnpm version:crates` + `.github/workflows/release-crates.yml`.
