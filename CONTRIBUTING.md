# Rslint contribution guide

Thank you for your interest in contributing to Rslint! Before you start your contribution, please take a moment to read the following guidelines.

## Setup & full build

Install [Node.js](https://nodejs.org/) and [Go](https://go.dev/). For a complete local build:

```bash
bash tools/sync-typescript-go.sh
pnpm install
go run ./tools/dump_rule_schemas > packages/rslint/rule-schemas.json
pnpm build
```

`tools/sync-typescript-go.sh` checks out the pinned `typescript-go` submodule without `tsc/testdata` (about 64k compiler fixture files that only typescript-go's own tests use). Rerun it in new worktrees and after the pinned commit changes. A new or shallow checkout fetches only the pinned commit, while a full-history clone fetches it with any missing history (`git submodule update --depth 1` also keeps the sparse checkout). Pass `--full` to restore every file.

Install the pre-commit hook (`rs staged`) with `pnpm run prepare` (`git config --get core.hooksPath` should point to `.rstack/hooks/_`; if migrating an old Husky checkout, inspect first then run `pnpm exec rs hooks --force` once).

## Verify a change

Run only the checks covering changed packages and affected callers:

| Check                          | Scoped command                                                                                         |
| ------------------------------ | ------------------------------------------------------------------------------------------------------ |
| One Go package                 | `go test ./internal/rules/max_params`                                                                  |
| Catalog registration only      | `go test ./internal/rules -run '^TestAllContainsEveryGoRuleExactlyOnce$'`                              |
| One JS integration file        | `CI=true pnpm --dir packages/rslint-test-tools exec rs test run tests/eslint/rules/max-params.test.ts` |
| One Rust crate                 | `cargo test -p tsgo-client`                                                                            |
| Go lint (branch diff)          | `golangci-lint run --new-from-merge-base=origin/main ./internal/rules/max_params`                      |
| Rebuild Go binary for JS tests | `pnpm --filter @rslint/core build:bin`                                                                 |
| Format changed Go / JS / docs  | `gofmt -w <go-files>` / `pnpm exec rs fmt <non-ignored-files>`                                         |
| Spell-check changed text       | `pnpm run check-spell <changed-text-files>`                                                            |

Notes:

- Root `test:go` and `lint:go` already include `./cmd/... ./internal/...`; appending paths does not narrow them—invoke `go test` / `golangci-lint run` directly.
- Unfiltered `go test ./internal/rules` also runs all-rule compatibility and heritage suites; use `-run '^TestAllContainsEveryGoRuleExactlyOnce$'` for registration only, or `-run '^(TestAllContainsEveryGoRuleExactlyOnce|TestRuleSourceTreeMatchesCatalog|TestRuleStaticInvariants|TestRuleTestFileLayout|TestVFSAndTsgoPathsNormalized)$'` for the fast rule-contract checks.
- `CI=true` makes Rstest fail on missing snapshots instead of creating them.
- `rs fmt` honors `rstack.config.mts` exclusions (skip ignored-only paths such as `internal/**/rules/**/*.md`).
- Pass explicit file paths to `check-spell` when editing hidden directories such as `.agents/`.

## Ecosystem CI

[Ecosystem CI](https://github.com/rstackjs/rstack-ecosystem-ci) tests Rslint against Rsbuild, Rslib, and Rstest on `main` and `chore/release-*` PRs. For other PRs, dispatch **Ecosystem CI** manually from `main` with the PR number.

## Update TypeScript compiler submodule

`typescript-go/` tracks [microsoft/TypeScript](https://github.com/microsoft/TypeScript) (`go.work` maps `typescript-go/tsc`; JS declaration builds in `packages/rslint-api` require TypeScript `6.0.3` for generator-backed APIs). To advance the pinned commit:

```bash
git submodule sync -- typescript-go
git -C typescript-go fetch --depth 1 origin <commit-or-tag>
git -C typescript-go checkout --detach FETCH_HEAD
bash tools/update-typescript-go.sh
```

`tools/update-typescript-go.sh` resolves the submodule commit to a Go pseudo-version, regenerates shims, tidies modules, builds both Go entrypoints, and checks the unsafe checker mirror's field layout.

## Sync release information

After bumping to a new stable version:

```bash
git fetch origin --tags
pnpm sync:version-info
```

Use `pnpm sync:version-info full` only to rebuild historical rule records from stable tags.
