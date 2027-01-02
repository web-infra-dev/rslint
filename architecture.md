# Architecture Overview

<!-- cspell:ignore memlimit -->

High-level system map, module ownership, and cross-process contracts for Rslint. Exact Go/TypeScript types live in source; package dependency rules are enforced mechanically (see [Mechanical Enforcement](#mechanical-enforcement)).

## System Overview

```text
  CLI / JS API (`packages/rslint`)      External Editor (`rstackjs/rstack-editor`)      Browser Playground (`packages/rslint-wasm`)
  - CLI wrapper, JS API                 - UI, multi-runtime routing                     - WASM worker (`cmd/rslint --api`)
  - `./config-loader` host              - `rstack.rslint.*` settings                    - Opaque-origin iframe + CSP
  - `./eslint-plugin` worker host                         |                                                |
                 |                                        | stdio LSP (`--lsp`)                            |
                 | stdio JSON IPC (`--api`)               | (`rslint/*`, no-op `$/setTrace`)               |
                 | + `crates/rslint-native`               |                                                |
                 |   (shared-memory arenas & RPC)         v                                                v
                 +---------------------------> `cmd/rslint` (single Go binary) <---------------------------+
                                                          |
                +-------------------+---------------------+---------------------+-------------------+
                v                   v                     v                     v                   v
        `internal/config`   `internal/linter`     `internal/program`   `internal/languages/js`  `internal/api`
       discovery & target    `RunPipeline`         Program facade &     estree wire frames      `internal/lsp`
       frozen ownership      10-round autofix      `loader` / checker   `internal/typeservice`  `internal/output`
                                    |                     |                     |               `internal/inspector`
                                    v                     v                     v
                       `internal/rule`, `internal/rules`, `internal/plugins`, `internal/utils`
                                                          |
                                                          v
                                          `shim/` -> `typescript-go/` (`go.work`)

  Standalone compiler inspection line (bypasses lint framework):
  `crates/tsgo-client` / `@rslint/tsgo-server` (`packages/tsgo`) ---> `cmd/tsgo` (`project --api`, `config`)
```

## Repository Map

- **Go entrypoints**
  - `cmd/rslint/`: Single Go binary serving CLI (default), stdio JSON IPC (`--api`), and LSP (`--lsp`); owns all CLI flag parsing, ordering, and validation (`cmd/rslint/lint_options.go`), and applies a startup container/job-quota `GOMEMLIMIT` guard (`memlimit.go` -> `internal/utils/sysmem`).
  - `cmd/tsgo/`: Standalone compiler inspection tool (`project --api` for `crates/tsgo-client`; `config` printing resolved `FinalCompilerOptions` JSON), bypassing the lint framework.
- **Go core (`internal/`)**
  - `internal/config/`: Shared config models/matchers (including shared `directoryBlocks` cache and indexed `dirBlockIndex` ignore patterns; `discovery/` for config & `.gitignore` discovery; `target/` for frozen target planning; `lint/` for lint config evaluation).
  - `internal/program/`: Generation-scoped `Program` facade (`ReclaimableCheckerPool` capability interface), `RootUniverse`, `ModuleGraph()`, `CachedByProgram` / `CachedByUniverse` / `CachedByFS` (`SharedFSCache`), `memory_weight.go` for external `.d.ts` weight pricing (shared by `internal/linter` and `internal/lsp`), `budget/` for resource-scaled concurrency & checker memory ceilings, `checkerpool/` for FENNEL import-graph checker-pool partitioning with lazy checker materialization, and `loader/` for constructing/binding Programs (wiring `hostfs/programresolver` for per-Program non-relative module-resolution canonicalization).
  - `internal/linter/`: `RunPipeline` (adaptive multi-project scheduling using `internal/program`'s external `.d.ts` weight pricing and pressure-gated pipelined GC, program-wide `--type-check`, shared-budget JS plugin dispatch with Go-side `giantSlots` cap, 10-round autofix loop with cross-round native cache, and `FinalChangeCommitter`), built on `internal/linter/engine/` (single-DFS native `FileRunner`, `LintPlan` preparation, serial `RunPlan`/`LintSingleFile`, `ApplyRuleFixes`/`NormalizeRuleFixes`, syntactic TS diagnostic projection, and deterministic diagnostic ordering, shared with `internal/rule_tester`, `internal/testutil`, and rule tests) and `internal/linter/loader/` (request-scoped generation adapters).
  - `internal/rule/`, `internal/rules/`, `internal/plugins/`: Minimal rule contract (`Rule` including `RequiresCrossFileAST`/`RequiresModuleResolution`, `RuleContext`, `Globals`, `Exported`, `ProgramBinding`, nil-safe store handles including `CommentStore.InRange`/`HasInRange`, `FileCache`/`FilePreFilterSlot`, and `CachedByOptions`/`CachedByEnvironment`/`CachedByFile`/`CachedByChecker` caches), rule support subpackages (`schema/` for JSON Schema compilation/validation, `ruleruntime/` for per-file `RefStore`/`CommentStore`/`DisableManager`/`SourceBOM` and `Catalog`, `typeglobals/` for default TypeScript library type globals), core Go rule catalog (`rules.All()`), and native plugin rules (`typescript`, `import`, `react`, `unicorn`, etc.).
  - `internal/languages/js/estree/`, `internal/typeservice/`: Projects tsgo `SourceFile`s to ESTree binary wire frames for JS plugins and serves typed checker or lazy syntax-only (`NewSyntaxOnly`) queries back from Go's `Program`.
  - `internal/ipc/`, `internal/api/`, `internal/lsp/`: Generic IPC transport/shared-memory arenas, `--api` wire protocol (`6.0.0`) & server, and `--lsp` resident server.
  - `internal/output/`, `internal/suppressions/`, `internal/inspector/`: CLI formatters & terminal output (`internal/term`), bulk suppression baselines, and AST/type inspector used by Playground/API.
  - `internal/utils/`, `internal/rule_tester/`, `internal/testutil/`: Shared JS/AST/scope/module helpers—including folded `SourceTextIndex` & adaptive lexical pre-filters, `LineColumnCursor`, `sourcebom/` (leaf UTF-8/UTF-16 BOM detection shared by `hostfs` and `internal/utils`), `singleflight/` (panic-safe single-flight memoization `singleflight.Map`), `sysmem/` (container/job memory limits & `GOMEMLIMIT` guard), `graph/` (`EpochVisited`), `scopeanalysis/` (pure per-file scope cache, Annex B block functions, and JSDoc binding index), `jsxruntime/` (effective & compiler JSX runtime/factory resolution), `identifiersafety/` (CFG identifier read/write safety & emit options), `pluginscope/` (Go-projected JS plugin scope wire metadata), `hostfs/` (minimal VFS/overlay/path-identity and basic program constructors, plus decoupled subpackages `hostfs/projectfs/` for `ParseCache`, cached/bundled/BOM disk VFS, hierarchical directory-prefix `Realpath` cache, project discovery, and lenient program factories; `hostfs/exactcase/`; `hostfs/extendedconfig/`; and `hostfs/programresolver/`), `moduleresolver/` (`PrepareOptions`, `package.json` allowlist & bare-specifier boundary fast path), `staticeval/`, `typeutil/`, and `regexputil/`—plus Go `RuleTester` (with a local single-flight base-file parse cache) and shared test fixtures/utilities.
- **JS/TS packages (`packages/`)**
  - `packages/rslint/` (`@rslint/core`): Node CLI wrapper (forwards raw `argv` plus `stdoutIsTTY`/`startTimeMs` to Go), JS API, `./config-loader`, and `./eslint-plugin` worker host (`languages/js` stays strictly below `eslint-plugin`).
  - `packages/rslint-wasm/` (`@rslint/wasm`): Browser WASM wrapper running `cmd/rslint --api` for both linting and AST inspection.
  - `packages/rslint-api/`, `packages/utils/`: JS AST/API helpers and `@typescript-eslint/utils` compatibility layer.
  - `packages/rslint-rule-tester/`, `packages/rule-tester/`, `packages/rslint-test-tools/`: JS rule-tester bindings and upstream differential test suites.
  - `packages/tsgo/` (`@rslint/tsgo-server`): Independent npm wrapper for `cmd/tsgo`.
- **Rust crates & compiler bridge**
  - `crates/rslint-native/`: N-API addon providing anonymous shared-memory byte arenas and direct `Worker <-> Go` RPC for JS plugin workers.
  - `crates/tsgo-client/`: Rust client library talking to `cmd/tsgo project --api`.
  - `typescript-go/`, `shim/`, `tools/`: Pinned `microsoft/TypeScript` submodule (`go.work` maps `typescript-go/tsc`) and generated bridge packages updated via `tools/update-typescript-go.sh`.

## One-Way Lint Path Ownership

```text
Config discovery (`internal/config/discovery`)
  -> Frozen targets & config owners (`internal/config/target`)
  -> Generation / transport / presentation / commit adapters (`cmd/rslint`, `internal/api/server`, `internal/lsp`)
  -> `internal/linter.RunPipeline`:
       plan & acquire Program bindings (`internal/program/loader` or LSP resident store)
       -> `PrepareLintPlan` (exact bound targets + frozen rules + checker grant)
       -> single-DFS native traversal + shared-budget JS plugin dispatch
       -> in-memory bounded autofix rounds (up to 10 rounds)
       -> optional one-shot terminal commit (`FinalChangeCommitter`)
  -> Presentation projection (`internal/output` for CLI, wire models for API/LSP)
```

Downstream stages validate or project upstream decisions without rediscovering configs, adding targets, or exposing private compiler Program backends through `RuleContext`.

## Cross-System & Cross-Process Contracts

### Config Discovery, Path Identity & `.gitignore`

- **Go owns discovery; Node only executes**: Go discovers candidate configs (`.js` -> `.mjs` -> `.ts` -> `.mts`), enforces `.git`/`node_modules` boundaries, performs directory-frontier `.gitignore` pruning, and assigns effective IDs. Node evaluates only the exact requested modules inside a transaction (`loadConfigs` -> `activateConfigs`).
- **Lexical-first ownership & symlinks**: Config ownership is strictly lexical-first (physical parent ancestry is consulted only when no lexical config exists). `.gitignore` coordinates use the frozen canonical parent plus lexical basename so leaf symlinks cannot switch Git repositories or config owners. Directory walks do not follow nested symlinked directories (matching ESLint v10).
- **Path space & explicit file arguments**: `files`/`ignores` match stable target paths in the governing config's path space independent of tsgo `Program` membership. Literal file arguments are the sole exception that searches nearest-first across authored global ignores (falling back to a loadable ancestor) and produces an explicit-only owner that never alters automatic directory ownership.
- **Legacy JSON configs**: `rslint.json` and `rslint.jsonc` are migration-only via `--init`.

### TypeScript Project Binding & `--type-check`

- **Opt-in typed lint**: Omitting both `project` and `projectService` leaves ordinary lint source-only—there is no implicit root `tsconfig.json` lookup, and built-in presets set neither.
- **Strict root membership**: Only parsed roots of a configured project receive typed lint. Import-only membership never promotes a target to a typed `Program`, and a target cannot borrow another target's `Program` (unmatched targets fall back to source-only gap `Program`s).
- **Compiler filesystem lifetime** — A Session groups source text, BOM observations, disk lookups and config reads by generation. Advancing the Session renews rslint’s disk and config caches while preserving published Program views, path projections, overlays and content-keyed AST reuse. Custom filesystems control their own cache lifetime. Parallel builds reuse the disk metadata cache through frozen path projections and coalesce real-path lookups via `hostfs/projectfs`'s hierarchical directory-prefix `Realpath` cache (providing a fast path for exact-case non-symlink children). Overlays and uncached backends get a separate metadata cache for their view. Wrapping project sets attaches a shared generation-scoped `SharedFSCache` directly (`WithSharedFSCache`) so sibling Programs on the same immutable VFS generation share pure-FS `CachedByFS` results. One-shot runs release raw source snapshots early once configured projects and snapshot-caching loads finish, while API projects rebuilt to reconcile conflicting buffers pin a snapshot reader bound to the original source generation until reconciliation completes. Releasing the build cache only drops construction references. CLI and API fixes derive each round’s Session from the original base. Overlay views share unchanged source snapshots and keep edited files private. Parallel metadata queries record missing paths before caching their results.
- **Explicit VFS writes** — A write through a Program or Session refreshes cached existence, directory entries and stat results in the writing and active views. This can expose external changes to other files. Timestamp changes preserve config reads and resolved paths. Source snapshots and planned loads are immutable within a generation. After changing inputs, call `Session.InvalidateSourceSnapshots()` before planning or building again.
- **Program construction, module resolution & checker pools**: Loaded `Program`s wire a per-Program non-relative ancestor-directory canonicalizing module resolver (`hostfs/programresolver`) via `projectfs.CreateProgramFromParsedConfigLenientWithFactories` (keeping `packagejson.InfoCache` private per Program). Source-only root batches enable per-batch lazy module resolution (`LazyModuleResolutionForTarget`, kept eager whenever any enabled rule declares `RequiresModuleResolution`) and skip TypeScript binder passes via `SkipSourceBinding` for plugin-only batches (note `projectfs.ParseCache` still binds before publishing when AST reuse is enabled, such as on `--fix`). Typed `Program`s partition files across checker-pool slots using FENNEL import-graph partitioning with a skew cap and lazy checker materialization.
- **Adaptive multi-project scheduling & `--type-check`**: `--type-check` and `--type-check-only` check complete explicit declarations plus service-selected projects (pure explicit `--type-check-only` skips target discovery, while `projectService`/`tsconfigRootDir` requires it). For each `Program`, pre-native `NoEmit` diagnostics finish and release their checkers before native lint workers acquire checkers so rule-driven type queries never perturb TypeScript diagnostic order. Multi-project admission dynamically schedules concurrent `Program`s using live-AST deduplication, sub-unit weight pricing for non-root external `.d.ts` files, and pressure-gated pipelined non-blocking GC.

### AST / JSDoc Boundary & `Program` Authority

- **Single DFS & JSDoc pruning**: `internal/linter/engine` (`FileRunner`, shared by `internal/linter` and rule tests) runs one DFS over tsgo's AST while pruning JSDoc-synthesized syntax and JSDoc syntax kinds; native rules read comments through `ctx.Comments` (preferring O(log C) binary-search `CommentStore.InRange` / `HasInRange`).
- **Control flow** — In `internal/utils/cfg`, `Build` and `AnalyzePaths` model ESLint code paths. Promise tracking uses `BuildDataflow` to follow jumps and exceptions through `finally`. Each graph builds a shared finalizer body once and preserves the continuation at each call site. `DeadWrites` tracks exceptional exits at individual reads and writes. Both runtime analyses use `identifiersafety.IdentifierSafety` for binding and initialization checks. It supplies `cfg.EmitOptions` for class fields, decorators and JSX. The CFG evaluates JSX lookups before the arguments and invokes the factory afterwards. Promise analysis probes static initializers with the same emit options and observes only exceptions that escape the class.
- **ESTree isolation**: `internal/languages/js/estree` projects that same `SourceFile` for JS plugins. Among native rules, only `internal/rules/no_restricted_syntax` may borrow a scoped read-only `estree.Tree` via `Builder.WithTree` (enforced by `TestEstreeImportBoundary`).
- **Native rule caches & capabilities** — Native rules choose the narrowest cache scope: `rule.CachedByOptions` (immutable parsed options per prepared rule set; providers may reuse option storage after plan release), `rule.CachedByEnvironment` (autofix-pure `RuleEnvironment` cache without observing `Program`) vs `program.CachedByEnvironment` (environment + `Program` generation), `rule.CachedByFile` (serial per-file `FileCache`, also hosting `FilePreFilterSlot` for adaptive `SourceTextIndex` lexical pre-filters and `LineColumnCursor`), `rule.CachedByChecker` (`CheckerCache`, shard-owned lock-free memoization of pure `TypeChecker` facts discarded before checker reclamation), `program.CachedByProgram` (generation-scoped, participating in autofix dependency tracking), `program.CachedByUniverse` / `CachedUniverseFile`, and `program.CachedByFS` (`SharedFSCache`). Non-type-aware rules declare `RequiresCrossFileAST` when reading sibling ASTs / `ModuleGraph()` and `RequiresModuleResolution` when querying module resolution (both mutually exclusive with `RequiresTypeInfo`).
- **Program authority & syntax errors**: `internal/program.Program` is the sole generation-scoped source authority for rules, `ModuleGraph()`, and `CachedByProgram`. Streamed cross-file source-only root batches share an immutable AST-free `RootUniverse` (`CachedByUniverse`, `CachedUniverseFile`, and `ModuleGraph()`) backed by one coherent upfront raw-text snapshot of the unbound root set, with strict one-way `Batch Program -> RootUniverse` ownership so completed batches reclaim ASTs while cross-file summaries persist. Malformed targets suppress native rules and JS plugin dispatch so syntax diagnostics remain authoritative.

### CLI Transport, `--singleThreaded` & Bulk Suppressions

- **Container memory guard**: On startup, `cmd/rslint/memlimit.go` calls `internal/utils/sysmem.ApplyContainerGoMemoryLimit` when `GOMEMLIMIT` is unset to derive Go's soft memory limit from an active Linux cgroup or Windows Job Object quota (75% target, 256 MiB–1 GiB reserve, 256 MiB floor), tracked so `sysmem.EffectiveMemoryLimit` does not double-discount the quota in scheduler memory tiers.
- **Synchronized stdout/stderr**: In IPC CLI mode, Go sends the lifecycle start line as an acknowledged `output` request (Node replies only after stdout writes flush) and sends a terminal `shutdown` request before emitting deferred stderr (e.g. `--timing`), so merged `2>&1` output never interleaves stderr before or inside the report.
- **`--singleThreaded` semantics**: Serializes all workload stages (lint plan, native lint, type-check, staged catalog discovery, Program construction, target walker, and source identity index), while infrastructure goroutines and one JS plugin worker may overlap initialization.
- **Bulk suppressions (`internal/suppressions`)**: The CLI validates the baseline before linting/autofixing, applies it to the final post-fix observation, and refuses to apply (check mode) or mutate (record/prune modes) on `TargetConfigFailure` or plugin dispatch failure.

### API Protocol (`6.0.0`), Overlays & Fix Projection

- **Targets & overlays**: `Rslint.lintFiles()` forwards raw `patterns` to Go (sharing `target.SelectInputs` with CLI); exact `files` are never parsed as globs; `fileContents` is a read overlay only and never injects virtual entries into `patterns` searches.
- **Server-side edit merging**: Multi-edit fixes and suggestions are merged in Go from the linted source text during diagnostic projection, so JavaScript never re-reads files or resolves path aliases to assemble edits. `lintText()` resolves virtual canonical hints with Node's native `realpath` and ancestor fallback.

### Autofix Loop & `EditDemand`

- CLI, API, and LSP share `RunPipeline`'s 10-round in-memory autofix loop; intermediate rounds never write to disk or mutate editor state.
- CLI and API opt the loader into reuse for the duration of one fix request and set `ReclaimCheckers` independently of `OneShot` so post-native `ShrinkToAnchor` and per-shard checker reclamation still free checkers between rounds (each round builds fresh Programs that reuse ASTs via `ParseCache`, never checkers). Each generation rebuilds Programs. Only views of the same immutable filesystem base may share source snapshots, metadata and project ownership. A reusable plan watches the configs and package manifests read during discovery and parsing, including rejected service candidates. Extended configs share parsed results within a plan and immutable file bytes across plans. A failed config read prevents the plan from crossing rounds.
- The loader grants project reuse only within a validated metadata generation and for the same immutable parsed command line. Project service prepares its own configuration once per reusable plan. The loader checks whether an overlay makes new directories visible. Before reusing diagnostics, the loader rechecks missing paths and metadata inputs, including those queried after construction. Unreadable metadata prevents replay. Referenced projects, content mappers, wildcard type discovery, duplicate package sources and unversioned compilers require fresh checks. The linter compares ordered source identities before replaying detached diagnostics. Tasks record identities before releasing their compiler.
- CLI and API guarantee immutable rule selections across all rounds. Other providers must opt in with `StableRuleSets` to enable replay. Native rules must also have the same targets and rule selection. Typed projects replay as a unit. External reads, including those inherited from a derived cache, require fresh execution. When type checking is enabled, it must precede any native rerun on the same checker because query order can affect circular inference. A binding with typed plugin sessions also runs the native pass on every round so plugins see the same checker state as in a fresh run. A checker-free file can reuse local results across sibling edits only when no rule declares a cross-file dependency or obtains the Program.
- Native consumers pass an explicit `EditDemand` mask (`EditDemandNone` for lint-only CLI) so deferred fix/suggestion builders skip edit construction when edits are neither requested nor needed (or suppressed). Rules may use `RuleContext.WantsEdits()` to skip preparation shared by these builders. Diagnostics must stay the same for every demand.

### LSP Lifecycle & Editor Boundary

- **Resident Programs without `Session`**: `internal/lsp` owns selected resident `Program`s (released when the last selecting open document closes) without creating a full TypeScript language-service `Session`.
- **Transactional config refresh**: `rslint/configRefresh` drives `loadConfigs`/`activateConfigs`/`commitConfigs`/`abortConfigs`. An optional `configPath` supplied on the first refresh is fixed for the server's lifetime; failed refreshes preserve the last-good committed Go+Node snapshot (on first-start all-failed, Go commits an empty plugin host plus unavailable boundaries).
- **Orthogonal generations**: Config generations and tsconfig project-selection generations are orthogonal—tsconfig watch events invalidate resident `Program`s without re-evaluating JS/TS config modules.
- **Two-phase diagnostics & UTF-16**: LSP publishes native baseline diagnostics first and runs JS plugin enrichment detached, gated by document generation and `transactionId` (source-only releases the `Program` lease before worker execution; typed holds a ref-counted producer borrow until completion or cancellation). Incoming edits and outgoing diagnostics use LSP UTF-16 coordinates mapped across leading BOMs.
- **External editor boundary**: `rstackjs/rstack-editor` owns UI, multi-runtime routing, and `rstack.rslint.*` settings. The Go LSP server reads no editor settings and accepts `$/setTrace` as a no-op.

### Third-Party ESLint Plugins & Shared-Memory IPC

- **ESTree projection & reverse IPC**: `internal/languages/js/estree` projects existing `SourceFile`s (including leading shebang comments) to binary wire frames sent over reverse IPC (`pluginLint` in native CLI/API IPC; `rslint/pluginLint` in LSP, forwarding Go's `cwd` as `context.cwd`) to Node workers—using Espree's JS/JSX contract for untyped JS/JSX and TypeScript ESTree's contract for TS/TSX and typed JS/JSX.
- **Worker rule reuse & batch deduplication**. Go groups files by config directory, working directory and rule options. Only native CLI and API attachment requests carry an opaque digest of that grouping key as `ruleContextId`. The host passes the identity explicitly to the native queue. Each worker keeps only the current rule plan. A different identity replaces it, and returning to an earlier configuration sends the rules again. Native CLI/API batches deduplicate `languageOptions` and `settings` into batch tables (`languageOptionsIds`/`settingsIds`) and intern them per worker in bounded 32-slot LRU tables (`languageOptionsId`/`settingsId`), cloning per file inside `lint-worker.ts` (shallow-copying `languageOptions` with fresh `globals`/`parserOptions` and deep-cloning `settings`) alongside fresh rule contexts, scope, and type services. Editor and public JavaScript requests keep whole-task structured cloning.
- **Worker fast paths & memory bounds**: Large plugin runs prewarm workers in parallel; worker startup keeps cold dependencies (`ts-scope-manager`, `eslint-scope`, `esquery`, `type-service-worker`) in lazy sibling `.cjs` chunks loaded via `createRequire` on demand. Enter-only bare-type listeners execute through an iterative stack `simpleEnterDispatch` fast path. Workers decode tokens/comments lazily, read shared-memory frames into a reusable scratch buffer capped at a 2 MiB retain ceiling, and clear `frame.nodes` via `releaseFrameNodes` after linting. On Go's side, `giantSlots` caps concurrent giant JS plugin batches to prevent worker memory spikes.
- **Go as single scope/version truth**: Go computes each file's `PluginScope` (`typescript`, JSX runtime, and TypeScript `lib` list via `pluginscope.ResolvePluginScope`) and `Descriptor` / `Source` `languageVersion`, so JavaScript scope analysis and syntax views never query `parserServices.program` or mirror tsgo target/lib tables.
- **Shared-memory transport**: CLI/API negotiate anonymous shared-memory attachment arenas via `internal/ipc` and `crates/rslint-native` (`transportConfig` -> exact reader-ACK `transportRelease`), falling back to inline base64 (with zero-copy `ArrayBuffer` transfer for uniquely owned non-SHM attachments) when oversized or unavailable. LSP always uses inline base64.
- **Typed & syntax-only plugin bridge**: Typed JS plugin sessions query Go's `Program` via `internal/typeservice` after native lint completes on that `Program` so checker leases never race, while syntax-only files use `typeservice.NewSyntaxOnly` to expose lazy compiler node maps without checker authorization. Inside `lint-worker.ts`, `LazyFileTypeServicesLease` defers loading `type-service-worker.cjs` and materializing per-file leases until a rule accesses `parserServices` maps, `program`, or type queries. CLI/API checker queries bypass the Node main thread over `transportRpcOpen` direct `Worker <-> Go` shared-memory RPC, falling back to `HostTypeBridge` (`MessagePort` + `SharedArrayBuffer` -> async `typeService` / LSP `rslint/typeService`) for `ProgramRequest`, oversized requests, or LSP.
- **TypeScript 6+ enum tables**: `parserServices` exposes TypeScript 6+ enum layouts directly via checked-in generated tables (`packages/rslint/src/languages/js/type-service-compiler-data.generated.ts`) with no runtime `typescript` dependency and no TS 5.x translation layer, so plugins reading compiler enums require `typescript >= 6`.

### Playground & WASM

- Runs `cmd/rslint --api` in a browser worker (`packages/rslint-wasm`) for both `internal/linter` and `internal/inspector`.
- User JS configs evaluate inside an opaque-origin iframe (`sandbox="allow-scripts"`) + Blob worker under CSP.
- Allowlisted dependency `.d.ts` graphs fetched from `esm.sh` are passed in `fileContents` with `files` pinned to the user source so declarations type-check without being linted.

### Release Lines

- **Unified npm packages**: Managed via `scripts/version.mjs` and `.github/workflows/release.yml` (explicitly excluding `packages/tsgo`).
- **Standalone tsgo / Rust line**: `crates/tsgo-client` and `@rslint/tsgo-server` (`packages/tsgo`) ship independently via `pnpm version:crates` and `.github/workflows/release-crates.yml`.

## Mechanical Enforcement

Architectural invariants enforced in CI rather than prose:

- **Go package layering**: `.golangci.yml` (`depguard` rules covering `config`, `rule`, `rules`/`plugins`, `program`, `linter/engine`, `utils`, `scopeanalysis`, `sourcebom`, `hostfs`/`projectfs`, `rule_tester`, `testutil`, `cmd/tsgo`, `estree`, `typeservice`, `ipc`, and `api` wire boundaries).
- **Pipeline, output & ESTree boundaries**: `internal/linter/pipeline_architecture_test.go`, `internal/output/dependency_architecture_test.go`, and `TestEstreeImportBoundary` in `internal/languages/js/estree/tree_test.go`.
- **Rule & VFS contracts**: `internal/rules/rule_contracts_test.go` (`TestRuleStaticInvariants` including `RequiresModuleResolution`, catalog/doc layout, deferred edits, VFS path normalization) and `internal/rules/all_rules_test.go` (`TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST`, `TestAllRules_ModuleResolutionQueriesDeclareRequiresModuleResolution`, `TestBundledPluginDeclarationsCoverCatalogNamespaces`).
- **Editor & JS layering contracts**: `internal/lsp/editor_contract_test.go`, `packages/rslint/tests/editor-contract.test.ts`, and `packages/rslint/tests/languages/js/boundary.test.ts`.
