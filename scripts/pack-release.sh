#!/bin/sh
# Packs a bundle from `aid release prepare` as aid-VERSION-darwin-ARCH.tar.gz,
# the layout scripts/install.sh expects. Prints the archive path.
set -eu
# Character ranges below must mean ASCII only.
LC_ALL=C
export LC_ALL
if [ "$#" -ne 3 ]; then
  echo 'usage: pack-release.sh BUNDLE_DIR vX.Y.Z OUTPUT_DIR' >&2
  exit 2
fi
bundle=$1 tag=$2 output=$3
case "$tag" in *[!0-9A-Za-z.-]*) echo 'invalid release tag' >&2; exit 2 ;; esac
printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$' ||
  { echo "invalid release tag: $tag" >&2; exit 2; }
field() { /usr/bin/plutil -extract "$1" raw -o - "$bundle/manifest.json"; }
version=$(field version)
arch=$(field platform.arch)
case "$arch" in
  arm64 | amd64) ;;
  *) echo "unsupported architecture in the manifest: $arch" >&2; exit 1 ;;
esac
# A tag names the binary version, optionally with a prerelease suffix.
case "$tag" in
  "v$version" | "v$version-"*) ;;
  *) echo "tag $tag does not match the built version $version" >&2; exit 1 ;;
esac
name="aid-${tag#v}-darwin-$arch"
archive="$output/$name.tar.gz"
if [ -e "$archive" ] || [ -L "$archive" ]; then
  echo "refusing to overwrite $archive" >&2
  exit 1
fi
stage=$(mktemp -d "${TMPDIR:-/tmp}/aid-pack.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
mkdir "$stage/$name"
cp -R -- "$bundle/bin" "$bundle/manifest.json" "$bundle/LICENSE" "$bundle/THIRD_PARTY_LICENSES" "$stage/$name/"
COPYFILE_DISABLE=1 /usr/bin/tar -czf "$archive" -C "$stage" \
  --uid 0 --gid 0 --uname '' --gname '' --no-acls --no-xattrs --no-mac-metadata "$name"
printf '%s\n' "$archive"
