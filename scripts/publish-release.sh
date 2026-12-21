#!/bin/sh
# Publish this checkout's main as one release commit and tag in a separate
# checkout of the public repository. Dry run by default.
set -eu

usage() {
  cat <<'USAGE'
Usage: scripts/publish-release.sh --target DIR --version vX.Y.Z --summary TEXT [--apply] [--push]

  --target DIR      checkout of the public repository (on main, clean)
  --version vX.Y.Z  release tag, optionally with a suffix such as -rc.2
  --summary TEXT    one line for the release commit (not needed with --push alone)
  --apply           replace the target's files, commit and tag locally
  --push            push main and the tag; alone, it pushes an earlier --apply

Without --apply or --push, the script checks everything and changes nothing.
--apply removes everything in the target except .git, including ignored files.
USAGE
}

die() { echo "publish-release: $*" >&2; exit 1; }
bad_usage() { echo "publish-release: $*" >&2; usage >&2; exit 2; }

target=''
version=''
summary=''
apply=0
push=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --target|--version|--summary)
      [ "$#" -ge 2 ] || bad_usage "$1 needs a value"
      case "$1" in
        --target) target=$2 ;;
        --version) version=$2 ;;
        --summary) summary=$2 ;;
      esac
      shift 2 ;;
    --apply) apply=1; shift ;;
    --push) push=1; shift ;;
    --help|-h) usage; exit 0 ;;
    *) bad_usage "unknown option: $1" ;;
  esac
done

newline='
'
[ -n "$target" ] || bad_usage "--target is required"
[ -n "$version" ] || bad_usage "--version is required"
case "$version$summary" in *"$newline"*) bad_usage "--version and --summary must be single lines" ;; esac
printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$' ||
  bad_usage "--version must look like v1.2.3 or v1.2.3-rc.1"
if [ "$push" = 0 ] || [ "$apply" = 1 ]; then
  [ -n "$summary" ] || bad_usage "--summary is required"
fi

# Inherited Git variables would redirect every command below.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_NAMESPACE GIT_PREFIX

# "--" everywhere: a path that starts with a dash is a path, not an option.
source=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd -P)
[ -d "$target" ] || die "target is not a directory: $target"
# "./": cd reads a lone "-" as the previous directory even after "--".
case "$target" in /*) ;; *) target="./$target" ;; esac
target=$(CDPATH='' cd -- "$target" && pwd -P)
[ "$target" != / ] || die "target must not be the file system root"

src() { git -C "$source" "$@"; }
dst() { git -C "$target" "$@"; }

# check_checkout LABEL DIR: a clean repository root on main.
check_checkout() {
  top=$(git -C "$2" rev-parse --show-toplevel 2>/dev/null) || die "$1 is not a Git checkout"
  [ "$(CDPATH='' cd -- "$top" && pwd -P)" = "$2" ] || die "$1 is not the root of its Git checkout"
  branch=$(git -C "$2" symbolic-ref --quiet --short HEAD) || die "$1 is not on main (detached HEAD)"
  [ "$branch" = main ] || die "$1 is on $branch, not main"
  changes=$(git -C "$2" status --porcelain --untracked-files=all) || die "cannot read the status of $1"
  [ -z "$changes" ] || die "$1 has uncommitted or untracked files"
}

# remote_ref DIR REF: the commit or tag object REF has on origin, or nothing.
remote_ref() {
  refs=$(git -C "$1" ls-remote origin "$2") || die "cannot read origin of $1"
  printf '%s\n' "$refs" | awk -v ref="$2" '$2 == ref { print $1 }'
}

# single_origin LABEL DIR: the one address origin both reads from and pushes
# to. A second push address, or a push address that differs from the one the
# checks below read, would send the release somewhere they never looked at.
single_origin() {
  fetch_urls=$(git -C "$2" remote get-url --all origin 2>/dev/null) || die "$1 has no origin"
  push_urls=$(git -C "$2" remote get-url --all --push origin 2>/dev/null) || die "$1 has no origin"
  case "$fetch_urls$push_urls" in *"$newline"*) die "origin of $1 has more than one address" ;; esac
  [ -n "$fetch_urls" ] || die "$1 has no origin"
  [ "$fetch_urls" = "$push_urls" ] || die "origin of $1 pushes to a different address than it reads from"
  printf '%s\n' "$fetch_urls"
}

# canonical_remote DIR URL: one comparable spelling of a remote address, so
# that the SSH, HTTPS, ".git" and trailing-slash forms of one repository
# compare equal. Case is folded because common hosts ignore it.
canonical_remote() {
  url=$2
  case "$url" in
    file://localhost/*) url=${url#file://localhost} ;;
    file://*) url=${url#file://} ;;
  esac
  scheme_less=${url#*://}
  before_colon=${url%%:*}
  if [ "$scheme_less" != "$url" ]; then
    authority=${scheme_less%%/*}
    path=${scheme_less#"$authority"}
    host=${authority##*@}
    case "$host" in \[*) ;; *) host=${host%%:*} ;; esac
    url="$host/$(printf '%s\n' "$path" | sed 's|^/*||')"
  elif [ "$before_colon" != "$url" ] && [ "${before_colon#*/}" = "$before_colon" ]; then
    url="${before_colon##*@}/$(printf '%s\n' "${url#*:}" | sed 's|^/*||')"
  else
    case "$url" in /*) ;; *) url="$1/$url" ;; esac
    if [ -d "$url" ]; then url=$(CDPATH='' cd -- "$url" && pwd -P)
    elif [ -d "$url.git" ]; then url=$(CDPATH='' cd -- "$url.git" && pwd -P)
    fi
  fi
  url=$(printf '%s\n' "$url" | LC_ALL=C tr '[:upper:]' '[:lower:]')
  while :; do
    case "$url" in
      */) url=${url%/} ;;
      *.git) url=${url%.git} ;;
      *) break ;;
    esac
  done
  printf '%s\n' "$url"
}

case "$target/" in "$source/"*) die "target must be outside the source checkout" ;; esac
case "$source/" in "$target/"*) die "target must not contain the source checkout" ;; esac
check_checkout "source checkout" "$source"
check_checkout "target" "$target"
src_origin=$(single_origin "source checkout" "$source")
dst_origin=$(single_origin "target" "$target")
[ "$(canonical_remote "$source" "$src_origin")" != "$(canonical_remote "$target" "$dst_origin")" ] ||
  die "target and source checkout have the same origin"

revision=$(src rev-parse HEAD)
tree=$(src rev-parse 'HEAD^{tree}')
dev_main=$(remote_ref "$source" refs/heads/main)
[ "$dev_main" = "$revision" ] || die "source main does not match origin/main"

base=${version#v}
base=${base%%-*}
declared=$(sed -n 's/^const CollectorVersion = "\(.*\)"$/\1/p' "$source/internal/model/model.go")
[ "$declared" = "$base" ] || die "$version does not match the application version ${declared:-(not found)}"

old_head=$(dst rev-parse HEAD)
public_main=$(remote_ref "$target" refs/heads/main)
[ -n "$public_main" ] || die "target origin has no main branch"
# The public history is made of release commits only, so it never holds the
# development commit. If it does, the target is a clone of the source's origin.
[ "$public_main" != "$dev_main" ] || die "target origin main is the source checkout's commit; the target is not a separate public repository"
public_tag=$(remote_ref "$target" "refs/tags/$version")
[ -z "$public_tag" ] || die "tag $version already exists on the target origin"

# Only main and this tag, both or neither. Without --force or a leading "+",
# Git refuses any update that is not a fast-forward. followTags is switched
# off so that a user setting cannot add other local tags to the push.
push_release() {
  dst -c push.followTags=false push --atomic origin refs/heads/main:refs/heads/main "refs/tags/$version:refs/tags/$version"
  echo "Pushed main and $version."
}

if [ "$apply" = 0 ] && [ "$push" = 1 ]; then
  tagged=$(dst rev-parse --verify --quiet "refs/tags/$version^{commit}") || die "tag $version does not exist in the target; run --apply first"
  [ "$tagged" = "$old_head" ] || die "tag $version is not the target's current commit"
  [ "$(dst rev-parse 'HEAD^{tree}')" = "$tree" ] || die "the target's release commit does not match the source checkout"
  # Exactly one parent: a merge commit would carry a second history along.
  [ "$(dst rev-list --parents -n 1 HEAD)" = "$old_head $public_main" ] || die "the target is not exactly one release commit ahead of origin/main"
  push_release
  exit 0
fi

[ "$old_head" = "$public_main" ] || die "target main does not match its origin/main"
if dst show-ref --verify --quiet "refs/tags/$version"; then die "tag $version already exists in the target"; fi

# Commit as the source checkout's configured identity, not a global default
# that the target checkout might fall back to.
name=$(src config user.name) || die "source checkout has no user.name"
email=$(src config user.email) || die "source checkout has no user.email"
[ -n "$(printf '%s' "$name" | tr -d '[:space:]')" ] || die "source checkout has an empty user.name"
[ -n "$(printf '%s' "$email" | tr -d '[:space:]')" ] || die "source checkout has an empty user.email"

work=$(mktemp -d "${TMPDIR:-/tmp}/aid-publish.XXXXXX")
writing=0
cleanup() {
  status=$?
  rm -rf "$work"
  if [ "$status" != 0 ] && [ "$writing" = 1 ]; then
    echo "publish-release: stopped part-way. Nothing was pushed. To restore the target:" >&2
    quoted=$(printf '%s\n' "$target" | sed "s/'/'\\\\''/g")
    echo "  git -C '$quoted' reset --hard $old_head && git -C '$quoted' clean -fdx" >&2
    echo "  git -C '$quoted' tag -d $version   # only if the tag was created" >&2
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Check the exact release contents before touching the target.
src archive --format=tar --output="$work/release.tar" "$revision"
mkdir "$work/tree"
tar -xf "$work/release.tar" -C "$work/tree"
(cd -- "$work/tree" && node scripts/check-docs.mjs) || die "documentation check failed"

tab=$(printf '\t')
src ls-tree -r "$revision" | LC_ALL=C sort > "$work/new"
dst ls-tree -r "$old_head" | LC_ALL=C sort > "$work/old"
LC_ALL=C comm -3 "$work/old" "$work/new" | sed "s/^$tab//" | cut -f2- | LC_ALL=C sort -u > "$work/changed"

echo "Source:  $source at $revision"
echo "Target:  $target at $old_head"
echo "Origin:  $dst_origin"
echo "Author:  $name <$email>"
echo "Commit:  Release $version: $summary"
echo "Changed: $(awk 'END { print NR }' "$work/changed") file(s)"
sed 's/^/  /' "$work/changed"

if [ "$apply" = 0 ]; then
  echo "Dry run. Nothing was changed. Add --apply to commit and tag in the target."
  exit 0
fi

writing=1
find "$target" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf -- {} +
tar -xf "$work/release.tar" -C "$target"
(cd -- "$target" && node scripts/check-docs.mjs) || die "documentation check failed in the target"
# --force: the target holds only tracked source files, even ones an ignore
# rule matches.
dst add --all --force
[ "$(dst write-tree)" = "$tree" ] || die "target files do not match the source checkout"

export GIT_AUTHOR_NAME="$name" GIT_AUTHOR_EMAIL="$email" GIT_COMMITTER_NAME="$name" GIT_COMMITTER_EMAIL="$email"
# --allow-empty: a final release may have the same files as its last candidate.
dst commit --quiet --allow-empty -m "Release $version: $summary"
[ "$(dst rev-parse 'HEAD^{tree}')" = "$tree" ] || die "release commit does not match the source checkout"
dst tag -a "$version" -m "Release $version"
writing=0
echo "Committed and tagged $version in the target."

if [ "$push" = 1 ]; then
  push_release
else
  echo "Not pushed. Run again with --push alone to push it."
fi
