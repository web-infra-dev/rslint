---
name: prepare-rslint-npm-release
description: Prepare a stable release PR for the unified rslint npm packages by updating versions and website/releases.json. Not for publishing, canary releases, or the independent tsgo/Rust release line.
---

# Prepare an Rslint npm Release PR

## 1. Establish release state

- Resolve the target stable version or `major` / `minor` / `patch` bump (ask if ambiguous).
- Fetch `origin/main` and tags (`git fetch origin --tags`). Check the previous stable `vX.Y.Z` tag (excluding prereleases) and whether a branch/PR already exists.
- Start new preparation from `origin/main` on `chore/release-<version>`; resume an existing release branch instead of bumping again. If the target version is already tagged, report and stop.

## 2. Update versions and metadata

Run from repo root:

```bash
pnpm run version <major|minor|patch>
pnpm sync:version-info
```

- `pnpm run version` is **not idempotent**: skip it if the intended bump is already applied; retry only `pnpm sync:version-info` after a metadata lookup failure. `scripts/version.mjs` selects the root manifest, `packages/*/package.json` except `packages/tsgo/package.json`, and `npm/rslint/*/package.json` (including private workspace packages), and bumps from the highest base version among them—inspect those versions before predicting the result.
- Preparing a release does **not** imply upgrading the `typescript-go` submodule. Stage any separately authorized submodule revision change before syncing; `sync:version-info` reads the indexed gitlink without initializing the submodule.
- Use incremental `pnpm sync:version-info` (reserve `full` for explicit historical repair). It skips when the package version matches the latest stable tag; an unexpected skip is not success—check package versions and fetched tags.

## 3. Review diff invariants before committing

- **Manifests**: Every unified manifest selected by `scripts/version.mjs` has the target `version`, preserves `workspace:` ranges, and has no unrelated dependency, script, formatting, or lockfile changes.
- **`website/releases.json`**:
  - The new release appears once; earlier records and compiler bindings are unchanged, with no `main` entry or historical backfill.
  - New rule IDs are unique, sorted, and match rules registered in core/plugin `all.go` since the previous stable tag (excluding earlier releases and helper/fixture directories). Zero new rules is valid.
  - `typescript.commit` equals the indexed gitlink; `typescript.releaseVersion` is an exact upstream tag match (including peeled annotated tags) or `null`—never substitute the latest upstream release.
  - A second `pnpm sync:version-info` run leaves `website/releases.json` unchanged.
- **Verification**: For version/metadata-only PRs, run `pnpm run check-spell <changed-files>` (explicit paths), `pnpm run format:check`, and `git diff --check`. Ignore the generic `install`/`build`/`test` suggestions printed by `version.mjs`. Apply `AGENTS.md`'s affected-package verification rules if source or build behavior also changes.

## 4. Deliver the PR

- Commit version manifests and `website/releases.json` together (`chore: release npm <version>`), keeping temporary verification files out of the commit.
- Open or update the PR targeting `main` with: version transition, updated manifest count, new rule count, TypeScript binding, and exact verification commands/results.
- Merging does **not** publish; publication uses the separate manual [release.yml](../../../.github/workflows/release.yml) workflow (`to_release=npm`). For draft release notes when requested, use [create-draft-release-notes](../create-draft-release-notes/SKILL.md).
