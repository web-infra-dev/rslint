#!/usr/bin/env bash
set -euo pipefail
# cspell:ignore absorbgitdirs deinit

# Check out the typescript-go submodule at the pinned commit without
# tsc/testdata: those ~64k compiler fixture files (~90% of the checkout) are
# only used by typescript-go's own tests, which rslint does not run. A fresh
# checkout is a shallow fetch whose checkout skips those files. Rerunning
# converts an existing full checkout and follows the pinned commit like
# `git submodule update`. Pass --full to restore every file. See
# CONTRIBUTING.md.
#
# Deliberately not a partial (--filter) clone: in a promisor repository, git
# fetches missing objects on demand, so ordinary commands can trigger
# unbounded history downloads. For existing partial clones, the object probe
# below disables every transport so it stays local.

cd "$(dirname "${BASH_SOURCE[0]}")/.."

submodule=typescript-go
mode=sparse
case "${1:-}" in
  '') ;;
  --full) mode=full ;;
  *)
    echo "usage: $0 [--full]" >&2
    exit 2
    ;;
esac

git submodule sync --quiet -- "$submodule"
git submodule init --quiet -- "$submodule"
# The index entry, so a staged compiler update is honored like
# `git submodule update` does.
commit=$(git rev-parse ":$submodule")
retained_git_dir=$(git rev-parse --git-path "modules/$submodule")

# Like `git submodule update --init`, never overwrite files in the directory:
# only an empty worktree (nothing but .git, which also covers a retry after
# an interrupted run) is populated with a forced checkout.
mkdir -p "$submodule"
populate=
if [[ -z "$(find "$submodule" -mindepth 1 -maxdepth 1 ! -name .git -print -quit)" ]]; then
  populate=1
fi
if [[ ! -e "$submodule/.git" ]]; then
  if [[ -d "$retained_git_dir" ]]; then
    # `git submodule deinit` keeps the repository under the git directory.
    # Move it back in place so it is configured and has the pin before
    # anything is checked out; absorbgitdirs below restores the layout. Its
    # relative core.worktree (in config or, with per-worktree configuration,
    # config.worktree) would be wrong here, so drop it first.
    mv "$retained_git_dir" "$submodule/.git"
    for config in "$submodule/.git/config" "$submodule/.git/config.worktree"; do
      if [[ -f "$config" ]]; then
        git config --file "$config" --unset-all core.worktree || true
      fi
    done
  else
    # An initial checkout overwrites untracked files, so refuse a non-empty
    # directory like the clone in `git submodule update --init` does.
    if [[ -z "$populate" ]]; then
      echo "error: $submodule has files but no repository; move them away first" >&2
      exit 1
    fi
    git -C "$submodule" init --quiet
    # Track only the default branch without tags, like the single-branch
    # clone `git submodule update --init --depth 1` makes, so a later plain
    # fetch does not download every upstream branch and tag.
    git -C "$submodule" remote add --no-tags -t main origin "$(git config "submodule.$submodule.url")"
  fi
fi

# Configure the checkout pattern before checking anything out. Patterns go
# through stdin: Git Bash on Windows would rewrite path-like arguments such as
# `!/tsc/testdata/`.
if [[ "$mode" == full ]]; then
  git -C "$submodule" sparse-checkout disable
else
  printf '%s\n' '/*' '!/tsc/testdata/' | git -C "$submodule" sparse-checkout set --no-cone --stdin
fi

head=$(git -C "$submodule" rev-parse --quiet --verify HEAD || true)
# Like `git submodule update`, leave a populated checkout already at the
# pinned commit alone (including a local branch there); sparse-checkout above
# already updated its files.
if [[ -n "$populate" || "$head" != "$commit" ]]; then
  # Use a local or unpublished commit when present. With every transport
  # disabled, a partial clone cannot fetch the probed object on demand.
  if ! GIT_ALLOW_PROTOCOL='' GIT_NO_LAZY_FETCH=1 git -C "$submodule" cat-file -e "$commit^{commit}" 2>/dev/null; then
    # Keep the repository's shape: a shallow (or new) one fetches just the
    # pin, while --depth would make a full-history clone shallow.
    if [[ -z "$head" || "$(git -C "$submodule" rev-parse --is-shallow-repository)" == true ]]; then
      git -C "$submodule" fetch --quiet --depth 1 origin "$commit"
    else
      git -C "$submodule" fetch --quiet origin "$commit"
    fi
  fi
  if [[ -n "$populate" ]]; then
    git -C "$submodule" -c advice.detachedHead=false checkout --quiet --force --detach "$commit"
  else
    git -C "$submodule" -c advice.detachedHead=false checkout --quiet --detach "$commit"
  fi
fi

if [[ -d "$submodule/.git" ]]; then
  # Move the repository into the parent repository's git directory, matching
  # the layout `git submodule update --init` creates.
  git submodule absorbgitdirs -- "$submodule"
fi
