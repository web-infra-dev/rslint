# Working on rslint

Repository skills follow the rules below. Explicit user instructions take precedence.

## Branches

- Before editing, inspect `git status --short --branch`. Use a dedicated `<type>/<short-kebab-case>` branch (`feat`, `fix`, `docs`, `refactor`, `test`, `chore`, `ci`, `perf`); create one if on the default branch. Continue existing task branches and preserve unrelated work.
- Check out or refresh the `typescript-go` submodule (new worktrees, changed pinned commit) with `bash tools/sync-typescript-go.sh`; it skips `tsc/testdata`, which only typescript-go's own tests need (`--full` restores it).

## Local verification

- Identify affected packages from the diff and callers, then run only targeted commands:
  - Go: `go test <affected-package-dirs>` (use `-run` for aggregate packages like `./internal/rules`, e.g. `-run '^(TestAllContainsEveryGoRuleExactlyOnce|TestRuleSourceTreeMatchesCatalog|TestRuleStaticInvariants|TestRuleTestFileLayout|TestVFSAndTsgoPathsNormalized|TestBundledPluginDeclarationsCoverCatalogNamespaces|TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST|TestAllRules_NilTypeCheckerEarlyReturnImpliesRequiresTypeInfo|TestAllRules_SchemaEmptyOptionsContract)$'`).
  - Go lint: `golangci-lint run --new-from-merge-base=origin/main <affected-package-dirs>`.
  - JS/TS: `CI=true pnpm --dir <workspace> exec rs test run <test-files>` (`CI=true` fails on missing snapshots). Rebuild Go binary first with `pnpm --filter @rslint/core build:bin` when Go code changed.
  - Rust: `cargo test -p <affected-crate>`.
- Do NOT run full-repository or whole-plugin suites (`go test ./...`, `go test ./internal/...`, `go test ./internal/plugins/<plugin>/...`, `pnpm run test:go`, root `pnpm test`, `cargo test --workspace`) without an explicit user or reviewer request.
- Docs/config-only edits need no language tests unless they affect executable examples, generated files, builds, or runtime behavior. Passing results remain valid until relevant code or configuration changes; do not rerun merely because the commit step started.
- Report the branch and actual verification commands/results (plus any coverage gaps).

## Test organization

- Extend existing suites for regressions; do not create a separate test file per fix.
- Go lint-rule tests split upstream cases into `<rule>_upstream_test.go` and rslint-added regressions/edge cases into `<rule>_extras_test.go` (or `<rule>_extras_<area>_test.go`). JS mirrors stay in one `<rule>.test.ts` (do not duplicate Go extras there).
- Keep small inputs inline; put multi-file text fixtures under the owning package's `testdata/` (reuse `internal/testutil/txtarfs` for portable text trees), and construct symlinks/permissions/OS behavior directly in Go tests. Shared Go test infrastructure belongs in `internal/testutil`.
- Normalize paths at the tsgo/VFS boundary: use `tspath.ResolvePath(root.Dir, name)` for fixture-relative paths, `tspath.NormalizePath(filepath.Join(...))` for string-keyed `OverlayVFS` / `RootFileNames` / `program.Program.GetSourceFile` inputs, and typed `tspath.Rooted*Path` (or `internal/utils/hostfs/vfs_path.go` helpers) for tsgo VFS/compiler calls—never pass raw `filepath.Join` results.
- Keep Go tests valid under `-trimpath` (worktrees may share one build cache): locate repository files from `os.Getwd()` (the package directory) or `internal/testutil/embedfs`, never `runtime.Caller` paths. The `go test` result cache only tracks repository files and environment variables the test process itself reads, so do not spawn Node or other tools to read external state from Go tests: compare Go against a checked-in snapshot and check the snapshot against npm packages in a JS test (see `internal/languages/js/estree/testdata/frame_visitor_keys.json`).

## Upstream reuse and compatibility

- Prefer existing `internal/utils`, `internal/program`, `ctx.Refs`, and `tsgo` capabilities before porting upstream dependencies. Preserve common behavior; narrow edge differences may be documented in the rule's `Differences from upstream` section with a regression test. Do not silently drop options or upstream cases.
- Preserve existing public CLI behavior unless requested otherwise, and update affected user docs when behavior changes. Read and update `architecture.md` when changing module boundaries, entrypoints, or cross-process contracts.
- Editor integration lives externally in `rstackjs/rstack-editor` (depends on `--lsp`, `internal/lsp`'s `rslint/*` protocol plus no-op `$/setTrace`, and `@rslint/core`'s `config-loader` & `eslint-plugin` exports; `rstack.rslint.*` settings stay in the extension and the Go server reads no editor settings). Ecosystem CI runs only on `main` and `chore/release-*` PRs, so coordinate matching changes or issues in `rstack-editor` in the same PR cycle.
- For website UI (`website/`), reuse shadcn/ui components from `@components/ui/*`, `lucide-react` icons, and existing layout utilities; add scoped CSS only when those cannot express the required visual.

## Commits

- Use Conventional Commits. Before committing, pass `pnpm run check-spell <changed-text-files>` (pass explicit paths so hidden dirs like `.agents/` are checked) and `pnpm run format:check`.
