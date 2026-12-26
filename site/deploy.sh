#!/bin/sh
# Publishes the one-pager to GitHub Pages: the page files and the film become the single commit of the public
# repository's gh-pages branch. Public main and the release history stay untouched. Dry run by default.
# Usage: site/deploy.sh [--push]
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
remote=https://github.com/jochenrieger/aid.git
push=0
[ "${1:-}" = --push ] && push=1

cd "$root"
[ "$(git rev-parse --abbrev-ref HEAD)" = main ] || { echo "deploy: check out main first" >&2; exit 1; }
[ -z "$(git status --porcelain -- site)" ] || { echo "deploy: site/ has uncommitted changes" >&2; exit 1; }
git fetch -q origin main
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || { echo "deploy: main is not in step with origin/main" >&2; exit 1; }
[ -s site/media/aid-getting-started.mp4 ] || { echo "deploy: site/media/aid-getting-started.mp4 is missing; run site/film/record.sh" >&2; exit 1; }

out=$(mktemp -d "${TMPDIR:-/tmp}/aid-pages.XXXXXX")
trap 'rm -rf "$out"' EXIT
mkdir -p "$out/assets" "$out/media"
cp site/index.html site/styles.css site/site.js "$out/"
cp site/assets/* "$out/assets/"
cp site/media/aid-getting-started.jpg site/media/aid-getting-started.mp4 "$out/media/"
touch "$out/.nojekyll"
(cd "$out" && find . -type f ! -path './.git/*' | sort)

if [ "$push" = 0 ]; then
  echo "Dry run. Nothing was published. Add --push to replace the gh-pages branch."
  exit 0
fi
cd "$out"
git init -q -b gh-pages
git config user.name "Jochen Rieger"
git config user.email "jochenrieger@users.noreply.github.com"
git add -A
tree=$(git write-tree)
# The published commit, without its files, tells git what GitHub already has. Only changed files are uploaded then,
# not the film every time.
git remote add origin "$remote"
published=$(git ls-remote origin refs/heads/gh-pages)
published=${published%%[!0-9a-f]*}
if [ -n "$published" ]; then
  git fetch -q --depth 1 --filter=blob:none origin "$published"
  if [ "$(git rev-parse "$published^{tree}")" = "$tree" ]; then
    echo "The page is already up to date. Nothing was published."
    exit 0
  fi
fi
# gh-pages holds one commit per deploy; replacing it keeps old videos out of the history. The lease refuses to replace
# a deploy that arrived in the meantime.
commit=$(git commit-tree "$tree" -m "Site update $(date -u +%Y-%m-%d)")
git push -q --force-with-lease="gh-pages:$published" origin "$commit:refs/heads/gh-pages"
echo "Published to gh-pages. The page: https://jochenrieger.github.io/aid/"
