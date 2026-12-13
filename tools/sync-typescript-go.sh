#!/usr/bin/env bash
set -euo pipefail
# cspell:ignore absorbgitdirs deinit icase pathspecs toplevel unmatch

# Check out the compiler pinned in the parent index. Only TypeScript's
# own tests need tsc/testdata. See CONTRIBUTING.md.
unset CDPATH
cd "$(dirname "${BASH_SOURCE[0]}")/.."
# Discover both repositories from this checkout. A caller's Git directory
# or object store must not redirect submodule operations into the parent.
unset GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_SHALLOW_FILE

submodule=typescript-go
exclude='!/tsc/testdata/'
patterns=$'/*\n'"$exclude"
mode=sparse
reattach=false
for arg in "$@"; do
  case "$arg" in
    --full) mode=full ;;
    --reattach) reattach=true ;;
    *)
      echo "usage: $0 [--full] [--reattach]" >&2
      exit 2
      ;;
  esac
done

# Older Git can report a restored file as still skipped, hiding local edits
# from the sparse checkout checks. Stop before touching either repository.
IFS=' .' read -r _ _ major minor _ <<< "$(LC_ALL=C git --version)"
if (( major < 2 || (major == 2 && minor < 36) )); then
  echo "error: sparse compiler setup requires Git 2.36 or newer. See CONTRIBUTING.md for a full checkout." >&2
  exit 1
fi

# A copied .git file can still refer to another worktree's branch and index.
# Accept Git's submodule layout and an embedded repository we can absorb.
modules=$(git rev-parse --absolute-git-dir)/modules
git_dir=$modules/$submodule
if [[ -L "$submodule" || -L "$submodule/.git" || -L "$modules" || -L "$git_dir" ]]; then
  echo "error: refusing to sync $submodule through a symbolic link" >&2
  exit 1
fi
if [[ -d "$submodule/.git" ]]; then
  git_dir="$PWD/$submodule/.git"
elif [[ -f "$submodule/.git" ]]; then
  actual=$(git -C "$submodule" rev-parse --absolute-git-dir)
  if [[ ! "$actual" -ef "$git_dir" ]]; then
    echo "error: $submodule points to $actual instead of this worktree's $git_dir" >&2
    exit 1
  fi
fi
if [[ -L "$git_dir/info" || -L "$git_dir/info/sparse-checkout" ]]; then
  echo "error: refusing to change sparse checkout through a symbolic link" >&2
  exit 1
fi

checkout_git=(git)
compiler_git() (
  # An explicit parent index selects the pin, never the compiler's files.
  unset GIT_INDEX_FILE
  "${checkout_git[@]}" -C "$submodule" --git-dir="$git_dir" --work-tree=. "$@"
)

# A branch can move the submodule and leave its old checkout in use.
# Ask Git for the configured worktree without overriding it.
mkdir -p "$submodule"
if [[ -d "$git_dir" ]] && compiler_git config --get core.worktree >/dev/null; then
  bound=$(git --git-dir="$git_dir" rev-parse --show-toplevel)
  if [[ ! "$bound" -ef "$submodule" ]]; then
    echo "error: $git_dir is still in use by $bound" >&2
    exit 1
  fi
fi

# The .git file identifies this checkout. A shared core.worktree redirects
# linked worktrees. A value migrated by sparse-checkout to config.worktree
# would override a later git mv. Only clear the verified submodule's paths.
clear_worktree_path() {
  local scope
  for scope in --worktree --local; do
    if compiler_git config "$scope" --get core.worktree >/dev/null; then
      compiler_git config "$scope" --unset-all core.worktree
    fi
  done
}

# Moving or copying the checkout to a sibling preserves the relative .git
# pointer. Updating either copy would also change the other's HEAD and index.
require_exclusive_index() (
  local file other
  shopt -s dotglob
  for file in ./*/.git; do
    [[ -f "$file" && ! "${file%/.git}" -ef "$submodule" ]] || continue
    other=$(git rev-parse --resolve-git-dir "$file" 2>/dev/null) || continue
    if [[ "$other" -ef "$git_dir" ]]; then
      echo "error: $file is still using $git_dir" >&2
      exit 1
    fi
  done
)

# Git forces the first checkout when attaching a submodule.
require_empty_directory() {
  local entry
  entry=$(find "$submodule" -mindepth 1 -maxdepth 1 -print -quit)
  if [[ -n "$entry" ]]; then
    echo "error: move local files out of $submodule before initializing it (found $entry)" >&2
    exit 1
  fi
}

# Use stdin to avoid Git Bash rewriting patterns as Windows paths.
set_sparse_patterns() {
  compiler_git sparse-checkout set --no-cone --stdin <<< "$1"
}

# A matching pattern file alone does not mean the index still matches it.
# Git reports files restored outside the sparse checkout as present again.
sparse_checkout_current() {
  [[ "$(compiler_git sparse-checkout list 2>/dev/null)" == "$patterns" ]] &&
    compiler_git ls-files -t -- tsc/testdata/ | LC_ALL=C awk '$1 != "S" { exit 1 }' &&
    compiler_git ls-files -t -- ':(exclude)tsc/testdata/**' | LC_ALL=C awk '$1 != "H" { exit 1 }'
}

require_clean_tracked_path() {
  local path=$1 base=$2 changes nested old untracked
  # On a case-insensitive volume the incoming name can refer to a tracked
  # file being removed by this very change. Verify identity on disk.
  if [[ -f "$submodule/$path" && ! -L "$submodule/$path" ]]; then
    while IFS= read -r -d '' old; do
      if [[ ! -L "$submodule/$old" && "$submodule/$old" -ef "$submodule/$path" ]]; then
        untracked=$(compiler_git --literal-pathspecs ls-files --others -- "$path")
        [[ -n "$untracked" ]] || path=$old
        break
      fi
    done < <(compiler_git diff-tree -r --no-commit-id --no-renames --diff-filter=D --name-only -z "$base" "$commit" -- ":(icase,literal)$path")
  fi
  # Only a clean tracked file or directory may change type. An empty status
  # alone is ambiguous on a filesystem that ignores differences in casing.
  if compiler_git --literal-pathspecs ls-files --error-unmatch -- "$path" >/dev/null 2>&1; then
    # Git status never lists the metadata of a nested repository.
    if [[ -d "$submodule/$path" && ! -L "$submodule/$path" ]]; then
      nested=$(find "$submodule/$path" -iname .git -print -quit)
      if [[ -n "$nested" ]]; then
        echo "error: checkout would remove $nested" >&2
        exit 1
      fi
    fi
    changes=$(compiler_git --literal-pathspecs status --porcelain --ignored --untracked-files=normal -- "$path")
    [[ -n "$changes" ]] || return 0
  fi
  echo "error: checkout would replace local files in $submodule/$path" >&2
  exit 1
}

# Sparse checkout can overwrite untracked files even with --no-overwrite-ignore.
# Let Git enumerate added files and their directories, including type changes.
check_incoming_paths() {
  local path new_mode base=$head
  if [[ -z "$head" || ! -f "$index" ]]; then
    base=$(compiler_git hash-object -t tree --stdin </dev/null)
  fi
  compiler_git diff-tree -r -t --no-commit-id --no-renames --diff-filter=A --raw -z "$base" "$commit" -- |
  while IFS=' ' read -r -d '' _ new_mode _ && IFS= read -r -d '' path; do
    if [[ "$new_mode" == 040000 && -d "$submodule/$path" && ! -L "$submodule/$path" ]]; then
      continue
    fi
    if [[ -e "$submodule/$path" || -L "$submodule/$path" ]]; then
      require_clean_tracked_path "$path" "$base"
    fi
  done
}

ensure_pin() {
  local missing=false fresh=false remotes default_url mirror upstream url source errors= message
  local -a fetch=(fetch --quiet --no-tags --no-all)

  # Probe locally. A lazy fetch here could download unbounded history.
  if [[ "$head" != "$commit" ]] && ! GIT_ALLOW_PROTOCOL='' GIT_NO_LAZY_FETCH=1 compiler_git cat-file -e "$commit^{commit}" 2>/dev/null; then
    missing=true
    # An orphan branch has no HEAD commit, even in a full clone.
    if [[ -z "$head" && -z "$(compiler_git for-each-ref --count=1)" ]]; then
      fresh=true
    fi
    if [[ "$fresh" == true || "$(compiler_git rev-parse --is-shallow-repository)" == true ]]; then
      fetch+=(--depth 1)
    fi
  fi

  # Let Git select the default remote and its partial clone filter.
  remotes=$(compiler_git remote)
  default_url=$(compiler_git ls-remote --get-url 2>/dev/null || true)
  # A stale remote can print a fatal error even when a fallback succeeds.
  # Keep the diagnostics until all sources have failed.
  if [[ "$missing" == true && -n "$remotes" ]] && errors=$(compiler_git "${fetch[@]}" --stdin <<< "$commit" 2>&1); then
    missing=false
  fi

  # Try the parent's configured mirror, then the current upstream. A partial
  # clone can need either for lazy blob fetches even if it has the commit.
  upstream=$(git config --file .gitmodules "submodule.$submodule.url")
  # Git already resolved relative URLs during submodule init. Never fetch
  # that path relative to the compiler.
  if [[ "$upstream" == ./* || "$upstream" == ../* ]]; then
    upstream=
  fi
  mirror=$(git config "submodule.$submodule.url")
  # A local override is relative to the parent, while fetch runs inside
  # the compiler checkout. Keep the same source for later origin fetches.
  if [[ -d "$mirror" ]]; then
    mirror=$(cd -- "$mirror" && pwd -P)
  fi
  [[ "$mirror" != "$upstream" ]] || mirror=
  for url in "$mirror" "$upstream"; do
    if [[ -z "$url" || "$url" == "$default_url" ]]; then
      continue
    fi
    source=$url
    if compiler_git config --get-regexp '^remote\..*\.promisor$' true >/dev/null; then
      source=rslint-mirror-$$
      [[ "$url" != "$upstream" ]] || source=rslint-upstream-$$
      checkout_git+=(-c "remote.$source.url=$url" -c "remote.$source.promisor=true"
                     -c "remote.$source.partialCloneFilter=blob:none")
    fi
    [[ "$missing" == true ]] || continue
    if ! message=$(compiler_git "${fetch[@]}" -- "$source" "$commit" 2>&1); then
      errors+="${errors:+$'\n'}$message"
      continue
    fi
    missing=false
    if [[ "$fresh" == true && -z "$remotes" ]]; then
      # A failed first fetch must not pin a broken URL for the next run.
      compiler_git remote add --no-tags -t main origin "$url"
      return
    fi
  done
  if [[ "$missing" == true ]]; then
    printf '%s\n' "$errors" >&2
    return 1
  fi
}

local_changes() {
  # A failed unlink can leave either a modified file or an untracked one.
  compiler_git diff --name-status --no-renames -- && compiler_git ls-files --others
}

commit=$(git rev-parse ":$submodule")
if [[ -d "$git_dir" ]]; then
  require_exclusive_index
fi
if [[ ! -e "$submodule/.git" ]]; then
  require_empty_directory
  if [[ ! -d "$git_dir" ]]; then
    git init --quiet --bare "$git_dir"
  elif [[ -f "$git_dir/index" && "$reattach" == false ]]; then
    # Git retains the same index after a deinit and a plain directory move.
    # Parent worktrees share registration, so it cannot distinguish the two.
    echo "error: missing $submodule checkout. Restore it or see CONTRIBUTING.md before using --reattach." >&2
    exit 1
  fi
  compiler_git config core.bare false
  checkout=attach
else
  checkout=switch
fi
git submodule init --quiet -- "$submodule"
# Let Git validate and absorb an embedded clone before changing its checkout.
if [[ -d "$submodule/.git" ]]; then
  git submodule absorbgitdirs -- "$submodule"
  git_dir=$modules/$submodule
fi
if [[ "$checkout" != attach ]]; then
  clear_worktree_path
fi
head=$(compiler_git rev-parse --quiet --verify HEAD || true)
index=$(compiler_git rev-parse --git-path index)
if [[ "$checkout" == switch && "$head" == "$commit" && -f "$index" ]]; then
  checkout=keep
  if [[ "$mode" == sparse ]] && sparse_checkout_current; then
    exit 0
  fi
fi

# Reattaching replaces the index. A file/directory change during checkout
# can also discard a staged entry even if it is absent from the worktree.
if [[ "$checkout" != keep && -f "$index" ]] && ! compiler_git diff --cached --ita-visible-in-index --quiet --; then
  echo "error: save staged changes in $submodule before switching or reattaching it" >&2
  exit 1
fi

changes=
if [[ "$checkout" != attach ]]; then
  # Git can report success while leaving paths blocked, even by an empty
  # directory. Both checkout and sparse-checkout can undo local deletions.
  if [[ "$checkout" == switch ]]; then
    blocked=$(compiler_git ls-files --killed --directory --deleted)
  else
    blocked=$(compiler_git ls-files --killed --directory)
    if [[ "$mode" == sparse && -z "$blocked" ]]; then
      blocked=$(compiler_git ls-files --deleted -- tsc/testdata/)
    fi
  fi
  if [[ -n "$blocked" ]]; then
    echo "error: resolve local changes in $submodule before updating the checkout" >&2
    echo "$blocked" >&2
    exit 1
  fi
  changes=$(local_changes)
fi

ensure_pin
if [[ "$checkout" == attach ]]; then
  # Files may have appeared during the fetch.
  require_empty_directory
elif [[ "$checkout" == switch ]]; then
  check_incoming_paths
  # Check for edits that would block checkout before changing sparse mode.
  if [[ "$mode" == sparse && -n "$changes" && -n "$head" && -f "$index" ]]; then
    compiler_git read-tree --dry-run -m -u "$head" "$commit"
  fi
fi

# Exclude fixtures before checkout, but only expand the selection at the
# target commit. A partial clone may not have the old files cached. Git's
# pattern file contains the actual rules even for a cone-mode checkout.
if [[ "$mode" == sparse ]]; then
  checkout_patterns=$patterns
  rules=$git_dir/info/sparse-checkout
  if [[ "$head" != "$commit" && -f "$rules" && "$(compiler_git config --bool core.sparseCheckout)" == true ]]; then
    current=$(<"$rules")
    if [[ "$current" != "$patterns" ]]; then
      checkout_patterns=$current$'\n'"$exclude"
    fi
  fi
  set_sparse_patterns "$checkout_patterns"
fi

if [[ "$checkout" == attach ]]; then
  result=0
  "${checkout_git[@]}" submodule update --quiet --checkout --no-fetch -- "$submodule" || result=$?
  clear_worktree_path
  if (( result )); then exit "$result"; fi
elif [[ "$checkout" == switch ]]; then
  compiler_git checkout --quiet --detach --no-overwrite-ignore "$commit"
fi

if [[ "$mode" == full ]]; then
  compiler_git sparse-checkout disable
elif [[ "$checkout_patterns" != "$patterns" ]]; then
  set_sparse_patterns "$patterns"
fi
if [[ "$mode" == sparse ]] && ! sparse_checkout_current && compiler_git diff --quiet HEAD -- tsc/testdata/; then
  # Git keeps edited fixtures by design, but clean ones must be excluded.
  echo "error: could not apply the sparse checkout in $submodule" >&2
  exit 1
fi
# Git can exit successfully after failing to unlink a file. The set of
# unstaged changes must survive a checkout unchanged.
after=$(local_changes)
if [[ "$changes" != "$after" || "$(compiler_git rev-parse HEAD)" != "$commit" ]]; then
  echo "error: incomplete checkout, inspect git -C $submodule status" >&2
  exit 1
fi
echo "$submodule is at $commit" >&2
