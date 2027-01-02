# Rslint contribution guide

Thank you for your interest in contributing to Rslint! Before you start your contribution, please take a moment to read the following guidelines.

## Setup & full build

Install [Node.js](https://nodejs.org/), [Go](https://go.dev/), and Git 2.36 or newer. For a complete local build:

```bash
bash tools/sync-typescript-go.sh
pnpm install
go run ./tools/dump_rule_schemas > packages/rslint/rule-schemas.json
pnpm build
```

`tools/sync-typescript-go.sh` checks out the pinned `typescript-go` submodule without `tsc/testdata` (about 64k compiler fixture files that only typescript-go's own tests use). Rerun it in new worktrees and after the pinned commit changes. A new or shallow checkout fetches only the pinned commit, while a full-history clone fetches it with any missing history. Pass `--full` to restore every file.

For a fresh checkout on older Git, replace the first command with `git submodule update --init --depth 1 -- typescript-go`. This includes the compiler fixtures.

You can rerun the script offline when the commit and all required files are cached. Before switching compiler commits, commit or stash staged changes and local deletions in `typescript-go`. If a local file blocks checkout, move it aside and rerun the script.

<!-- cspell:ignore cacheinfo deinit -->

Use `git worktree add` for independent checkouts. Moving or copying a submodule directory can leave multiple directories sharing one Git index. Git cannot list arbitrary copies.

If the script reports a missing checkout, restore the moved directory. If you intentionally removed it (for example, with `git submodule deinit`) and no other directory uses that index, run `bash tools/sync-typescript-go.sh --reattach`. This also works offline when the required files are cached and can be combined with `--full`.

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
- Unfiltered `go test ./internal/rules` also runs all-rule compatibility and heritage suites; use `-run '^TestAllContainsEveryGoRuleExactlyOnce$'` for registration only, or `-run '^(TestAllContainsEveryGoRuleExactlyOnce|TestRuleSourceTreeMatchesCatalog|TestRuleStaticInvariants|TestRuleTestFileLayout|TestVFSAndTsgoPathsNormalized|TestBundledPluginDeclarationsCoverCatalogNamespaces|TestAllRules_CrossFileProgramQueriesDeclareRequiresCrossFileAST|TestAllRules_NilTypeCheckerEarlyReturnImpliesRequiresTypeInfo|TestAllRules_SchemaEmptyOptionsContract)$'` for the fast rule-contract checks.
- `CI=true` makes Rstest fail on missing snapshots instead of creating them.
- `rs fmt` honors `rstack.config.mts` exclusions (skip ignored-only paths such as `internal/**/rules/**/*.md`).
- Pass explicit file paths to `check-spell` when editing hidden directories such as `.agents/`.

## Ecosystem CI

[Ecosystem CI](https://github.com/rstackjs/rstack-ecosystem-ci) tests Rslint against Rsbuild, Rslib, and Rstest on `main` and `chore/release-*` PRs. For other PRs, dispatch **Ecosystem CI** manually from `main` with the PR number.

## Update TypeScript compiler submodule

`typescript-go/` tracks [microsoft/TypeScript](https://github.com/microsoft/TypeScript) (`go.work` maps `typescript-go/tsc`; JS declaration builds in `packages/rslint-api` require TypeScript `6.0.3` for generator-backed APIs).

Run setup first. In a sparse checkout, a direct `git checkout` or `git submodule update` can overwrite untracked files. The following commands stage the new compiler pin, then use the setup script to check for conflicts before switching versions. They stop if a pin change is already staged.

Replace `<commit-or-tag>` with the target revision. The commands read the current upstream from `.gitmodules` so an old `origin` or a personal fork stays untouched. To fetch from a mirror, set `upstream` to its remote name or URL instead. For a full-history clone, omit `--depth 1`.

```bash
git diff --cached --quiet --ignore-submodules=none -- typescript-go &&
  upstream=$(git config --file .gitmodules submodule.typescript-go.url) &&
  git -C typescript-go fetch --depth 1 "$upstream" '<commit-or-tag>' &&
  commit=$(git -C typescript-go rev-parse --verify 'FETCH_HEAD^{commit}') &&
  git update-index --cacheinfo "160000,$commit,typescript-go" &&
  bash tools/sync-typescript-go.sh &&
  bash tools/update-typescript-go.sh
```

If setup stops after staging the pin, resolve the conflict and rerun the last two commands. To cancel the staged pin change, use `git restore --staged -- typescript-go`.

`tools/update-typescript-go.sh` resolves the submodule commit to a Go pseudo-version, regenerates shims, tidies modules, builds both Go entrypoints, and checks the unsafe checker mirror's field layout.

## Sync release information

After bumping to a new stable version:

```bash
git fetch origin --tags
pnpm sync:version-info
```

Use `pnpm sync:version-info full` only to rebuild historical rule records from stable tags.
