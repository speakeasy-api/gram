#!/usr/bin/env bash
# Rewrites aicp history into the public speakeasy-api/gram mirror.
#
# Every commit after BASE is recreated with .github/workflows removed from its
# tree, keeping the original authors, committers, dates and messages. The
# rewrite is deterministic: the same input always yields the same commit ids,
# so each run fast-forwards the mirror and never needs a force push.
#
# Workflows that must run on gram are kept: KEEP_WORKFLOWS lists them by exact
# file name. release.yaml publishes the npm packages and the CLI, and npm
# trusted publishing for gram is bound to that file name, so it has to keep it.
# Only regular files directly under .github/workflows are kept; directories,
# symlinks and submodules never are. A kept workflow runs in both repositories,
# so it must check `github.repository` for anything that should only happen in
# one of them.
#
# The list is part of the rewrite's input. Adding or removing a name changes
# every rewritten commit that contains a file with that name, which makes the
# next push non-fast-forward. Once gram has been synced, only add names that
# no earlier commit has used.
#
# Messages are copied with their declared encoding. A message that isn't valid
# UTF-8 and has no encoding header is cleaned up by `git commit-tree`, so its
# mirrored bytes differ from the source. An explicit `encoding UTF-8` header is
# dropped, since commit-tree only writes the header for other encodings; the
# message bytes are unchanged. No commit in the history mirrored so far has
# either; if one ever lands, its mirrored copy keeps this behaviour, because
# changing it would change the ids of commits gram already has.
#
# BASE is the last commit the two repositories share. Commits reachable from it
# are already in gram untouched and map to themselves. Commit signatures are
# dropped because the rewritten commits no longer match what was signed.
#
# The script fails closed: if any step errors, it exits non-zero without
# printing a tip, so the caller never pushes unfiltered history.
#
# Usage: mirror-gram.sh <base> <source-ref>
# Prints the id of the rewritten source-ref tip.
set -euo pipefail
# Keep errexit inside command substitutions, so a failing git call in a helper
# whose output is captured still stops the script.
shopt -s inherit_errexit

base=$(git rev-parse --verify "$1^{commit}")
source=$(git rev-parse --verify "$2^{commit}")
readonly KEEP_WORKFLOWS=(release.yaml)

declare -A commit_map=()
declare -A github_tree_map=()
empty_tree=$(git hash-object -t tree /dev/null)

# Tree entries are read and written NUL-delimited (`ls-tree -z`, `mktree -z`)
# so names are compared raw: Git's path quoting (core.quotePath) can't change
# which entries match or the resulting tree ids. Records are piped rather than
# fed through process substitution so pipefail sees a failing ls-tree.

# Prints the id of <tree> with its entry <name> pointing at <subtree>, or with
# the entry removed when <subtree> is empty.
replace_entry() {
  local tree=$1 name=$2 subtree=$3
  git ls-tree -z "$tree" |
    while IFS= read -r -d '' record; do
      if [[ ${record#*$'\t'} == "$name" ]]; then
        [[ $subtree != "$empty_tree" ]] || continue
        record="040000 tree $subtree"$'\t'"$name"
      fi
      printf '%s\0' "$record"
    done |
    git mktree -z
}

# Succeeds when <name> is in KEEP_WORKFLOWS.
keep_workflow() {
  local name=$1 keep
  for keep in "${KEEP_WORKFLOWS[@]}"; do
    [[ $name != "$keep" ]] || return 0
  done
  return 1
}

# Prints the id of a .github tree with everything under workflows removed
# except regular files named in KEEP_WORKFLOWS. A workflows entry that is not a
# directory is removed outright.
filter_github() {
  local github=$1 entry type workflows kept=$empty_tree
  entry=$(git ls-tree "$github" -- workflows)
  if [[ -z $entry ]]; then
    echo "$github"
    return 0
  fi
  read -r _ type workflows _ <<<"$entry"
  if [[ $type == tree ]]; then
    kept=$(
      git ls-tree -z "$workflows" |
        while IFS= read -r -d '' record; do
          case ${record%% *} in
            100644 | 100755) ;;
            *) continue ;;
          esac
          keep_workflow "${record#*$'\t'}" || continue
          printf '%s\0' "$record"
        done |
        git mktree -z
    )
  fi
  replace_entry "$github" workflows "$kept"
}

# Rebuilds a commit's root tree with .github filtered and stores it in
# $stripped_tree. It runs in the current shell (not a command substitution) so
# the cache persists across commits and errexit applies. Filtered .github
# trees are cached by their original id, which rarely changes between
# neighbouring commits.
stripped_tree=
strip_tree() {
  local commit=$1 root entry type github new_github
  root=$(git rev-parse --verify "$commit^{tree}")
  stripped_tree=$root

  entry=$(git ls-tree "$root" -- .github)
  [[ -n $entry ]] || return 0
  read -r _ type github _ <<<"$entry"
  # A file, symlink or submodule at .github cannot contain workflows.
  [[ $type == tree ]] || return 0

  if [[ -z ${github_tree_map[$github]+x} ]]; then
    github_tree_map[$github]=$(filter_github "$github")
  fi
  new_github=${github_tree_map[$github]}
  [[ $new_github != "$github" ]] || return 0

  stripped_tree=$(replace_entry "$root" .github "$new_github")
}

if ! git merge-base --is-ancestor "$base" "$source"; then
  echo "error: $base is not an ancestor of $source" >&2
  exit 1
fi

if [[ $source == "$base" ]]; then
  echo "$base"
  exit 0
fi

# Enumerate up front so a git failure stops the script under errexit, instead
# of silently ending a loop fed by process substitution.
commits=$(git rev-list --reverse --topo-order "$base..$source")
if [[ -z $commits ]]; then
  echo "error: no commits between $base and $source" >&2
  exit 1
fi

while read -r commit; do
  strip_tree "$commit"

  # %P lists only real parents, so a root commit stays parentless instead of
  # gaining its original (unfiltered) self as a parent.
  parents=$(git show -s --format=%P "$commit")
  parent_args=()
  for parent in $parents; do
    parent_args+=(-p "${commit_map[$parent]:-$parent}")
  done

  # The declared message encoding, empty when there is none (UTF-8).
  encoding=$(git show -s --format=%e "$commit")
  encoding=${encoding:-UTF-8}
  # git re-encodes names into its output encoding. Asking for the commit's own
  # encoding makes that a no-op, so the names keep their raw bytes and
  # i18n.logOutputEncoding can't change the result. Captured first so a git
  # failure trips errexit before anything is read.
  idents=$(git show -s --encoding="$encoding" --date=raw --format='%an%n%ae%n%ad%n%cn%n%ce%n%cd' "$commit")
  {
    IFS= read -r an; IFS= read -r ae; IFS= read -r ad
    IFS= read -r cn; IFS= read -r ce; IFS= read -r cd
  } <<<"$idents"

  # The message bytes are copied as they are, so keep the encoding header that
  # says how to read them. commit-tree writes it for any non-UTF-8 encoding.
  commit_map[$commit]=$(
    git cat-file commit "$commit" | sed '1,/^$/d' |
      GIT_AUTHOR_NAME=$an GIT_AUTHOR_EMAIL=$ae GIT_AUTHOR_DATE=$ad \
        GIT_COMMITTER_NAME=$cn GIT_COMMITTER_EMAIL=$ce GIT_COMMITTER_DATE=$cd \
        git -c commit.gpgsign=false -c "i18n.commitEncoding=$encoding" \
        commit-tree "$stripped_tree" "${parent_args[@]}"
  )
done <<<"$commits"

if [[ -z ${commit_map[$source]+x} ]]; then
  echo "error: $source was not rewritten" >&2
  exit 1
fi
echo "${commit_map[$source]}"
