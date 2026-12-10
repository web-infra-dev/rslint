#!/usr/bin/env bash
set -euo pipefail

# Check out the typescript-go submodule at the pinned commit without
# tsc/testdata: those ~64k compiler fixture files (~90% of the checkout) are
# only used by typescript-go's own tests, which rslint does not run. A fresh
# checkout is a shallow fetch whose checkout skips those files. Rerunning
# converts an existing full checkout and follows the pinned commit like
# `git submodule update`. Pass --full to restore every file. See
# CONTRIBUTING.md.
#
# Deliberately not a partial (--filter) clone: in a promisor repository, git
# fetches missing objects on demand, so ordinary commands (even
# `git cat-file -e <commit>`) can trigger unbounded history downloads.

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

if [[ ! -e "$submodule/.git" ]]; then
  mkdir -p "$submodule"
  git -C "$submodule" init --quiet
  # Track only the default branch without tags, like the single-branch clone
  # `git submodule update --init --depth 1` makes, so a later plain fetch does
  # not download every upstream branch and tag.
  git -C "$submodule" remote add --no-tags -t main origin "$(git config "submodule.$submodule.url")"
fi

# Configure the checkout pattern before checking anything out.
if [[ "$mode" == full ]]; then
  git -C "$submodule" sparse-checkout disable
else
  git -C "$submodule" sparse-checkout set --no-cone '/*' '!/tsc/testdata/'
fi

# GIT_NO_LAZY_FETCH keeps the probe local even if an existing checkout is a
# partial clone (see above).
if ! GIT_NO_LAZY_FETCH=1 git -C "$submodule" cat-file -e "$commit^{commit}" 2>/dev/null; then
  git -C "$submodule" fetch --quiet --depth 1 origin "$commit"
fi
git -C "$submodule" -c advice.detachedHead=false checkout --quiet --detach "$commit"

if [[ -d "$submodule/.git" ]]; then
  # Move the repository into the parent repository's git directory, matching
  # the layout `git submodule update --init` creates.
  # cspell:ignore absorbgitdirs
  git submodule absorbgitdirs -- "$submodule"
fi
