#!/bin/sh
# Installs a released AID build for the current macOS account. No sudo and no
# toolchain. The whole script is wrapped in main(), called on the last line, so
# an interrupted `curl | sh` download runs nothing.
set -eu

usage() {
  cat <<'USAGE'
usage: install.sh [--version vX.Y.Z] [--dry-run] [--port PORT] [--workspace DIR] [--yes] [--no-open]
       install.sh [--version vX.Y.Z] [--dry-run] --update
       install.sh [--version vX.Y.Z] [--dry-run] --download-only DIR

Downloads an AID release, verifies its SHA-256 checksum and runs `aid setup` by default.

  --version vX.Y.Z     use this release instead of the latest stable one
  --dry-run            print what would happen; download and change nothing
  --update             update an existing installation without prompting
  --download-only DIR  download, verify and unpack into the new directory DIR; do not install
  --port PORT          passed to aid setup: dashboard port (default 3140)
  --workspace DIR      passed to aid setup: register this project folder
  --yes                passed to aid setup: accept its confirmations
  --no-open            passed to aid setup: do not open a browser
  --allow-test-source  accept a file:// or http://127.0.0.1:PORT release source

Environment:
  AID_VERSION            same as --version
  AID_RELEASES_BASE_URL  https:// address of a mirror to use instead of
                         https://github.com/jochenrieger/aid/releases
USAGE
}

say() { printf '%s\n' "$*"; }

# fail PROBLEM NEXT_STEP
fail() {
  printf 'AID installer: %s\nNext: %s\n' "$1" "$2" >&2
  exit 1
}

bad_usage() {
  printf 'AID installer: %s\nNext: run the installer with --help to see the options.\n' "$1" >&2
  exit 2
}

# The scratch directory is always one this script created with mktemp.
work=
# shellcheck disable=SC2329 # called by the EXIT trap
cleanup() {
  if [ -n "$work" ]; then
    # A read-only directory from a bad archive must not block the removal.
    chmod -R u+rwx "$work" 2>/dev/null || true
    rm -rf -- "$work"
  fi
}

# True for vX.Y.Z with an optional suffix such as -rc.1. Relies on LC_ALL=C:
# in other locales the ranges also match accented and uppercase letters.
valid_tag() {
  case "$1" in '' | *[!0-9A-Za-z.-]*) return 1 ;; esac
  printf '%s\n' "$1" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$'
}

installed() {
  [ -e "${HOME:-}/Library/LaunchAgents/local.aid.dashboard.plist" ] &&
    [ -e "${HOME:-}/Library/LaunchAgents/local.aid.control.plist" ]
}

# Only HTTPS sources may redirect. A loopback source is contacted directly, so
# it cannot send the download to another host or through a proxy.
fetch() {
  case "$source_kind" in
    https) set -- --location --proto '=https' --proto-redir '=https' "$@" ;;
    loopback) set -- --no-location --noproxy '*' --proto '=http' "$@" ;;
    file) set -- --no-location --proto '=file' "$@" ;;
  esac
  # -q first: a ~/.curlrc must not switch off certificate checks or add
  # response headers to the downloaded files. Proxy variables still apply.
  curl -q --fail --silent --show-error --globoff --tlsv1.2 --connect-timeout 15 --retry 2 "$@"
}

# fetch_file URL DESTINATION
fetch_file() {
  code=$(fetch --output "$2" --write-out '%{http_code}' "$1") || return 1
  [ "$source_kind" = file ] || [ "$code" = 200 ]
}

# GitHub redirects /releases/latest to the newest release that is not a prerelease.
resolve_latest() {
  case "$source_kind" in
    https) landing='%{url_effective}' ;;
    loopback) landing='%{redirect_url}' ;;
    file) fail "a file:// release source cannot say which version is the latest." "add --version vX.Y.Z." ;;
  esac
  landed=$(fetch --head --output /dev/null --write-out "$landing" "$base/latest") ||
    fail "the latest release could not be looked up at $base." "check the network connection and run the command again."
  case "$landed" in
    */tag/*) tag=${landed##*/tag/} ;;
    *) fail "no stable AID release is published yet." "choose a version on $base and add --version vX.Y.Z." ;;
  esac
  valid_tag "$tag" || fail "the latest release has an unexpected name." "choose a version on $base and add --version vX.Y.Z."
}

check_mac() {
  [ "$(uname -s)" = Darwin ] || fail "AID runs on macOS only." "run this command on a Mac with macOS 15 or later."
  # Use the stock tools even when another tar or curl comes first on PATH. The
  # caller's own PATH is restored before running aid (aid setup records it for its jobs).
  PATH=/usr/bin:/bin:/usr/sbin:/sbin
  [ "$(id -u)" -ne 0 ] || fail "do not run this as root or with sudo; AID installs for one ordinary account." "run the command again from your own account, without sudo."
  macos=$(sw_vers -productVersion)
  case "${macos%%.*}" in
    '' | *[!0-9]*) fail "the macOS version could not be read (got '$macos')." "check that sw_vers -productVersion works." ;;
  esac
  [ "${macos%%.*}" -ge 15 ] || fail "AID needs macOS 15 or later; this Mac has $macos." "update macOS in System Settings, then run the command again."
  # A shell running under Rosetta reports x86_64 on Apple silicon.
  if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
    arch=arm64
  else
    case "$(uname -m)" in
      arm64) arch=arm64 ;;
      x86_64) arch=amd64 ;;
      *) fail "this processor ($(uname -m)) is not supported." "use a Mac with Apple silicon or an Intel processor." ;;
    esac
  fi
}

check_source() {
  official=https://github.com/jochenrieger/aid/releases
  base=${AID_RELEASES_BASE_URL:-$official}
  base=${base%/}
  correct="correct or unset AID_RELEASES_BASE_URL."
  case "$base" in
    *[!!-~]* | *[?#@\\]*) fail "AID_RELEASES_BASE_URL must be a plain address without spaces, user names, ? or #." "$correct" ;;
  esac
  case "$base" in
    https://[0-9A-Za-z]*) source_kind=https ;;
    file:///*) source_kind="file" ;;
    http://127.0.0.1:*)
      source_kind=loopback
      source_port=${base#http://127.0.0.1:}
      source_port=${source_port%%/*}
      case "$source_port" in '' | *[!0-9]* | ??????*) fail "AID_RELEASES_BASE_URL has an invalid port." "$correct" ;; esac
      if [ "$source_port" -lt 1 ] || [ "$source_port" -gt 65535 ]; then fail "AID_RELEASES_BASE_URL has an invalid port." "$correct"; fi ;;
    *) fail "AID_RELEASES_BASE_URL must start with https://." "$correct" ;;
  esac
  if [ "$source_kind" != https ] && [ "$allow_test_source" = 0 ]; then
    fail "AID_RELEASES_BASE_URL is set to $base, which is not an HTTPS address." "unset AID_RELEASES_BASE_URL, or add --allow-test-source if you are testing the installer."
  fi
  if [ "$base" != "$official" ]; then
    printf 'WARNING: AID_RELEASES_BASE_URL is set. AID and its checksums come from %s, not from %s.\n' "$base" "$official" >&2
  fi
}

download_and_unpack() {
  # $1 is the existing parent of the private scratch directory.
  work=$(mktemp -d "$1/.aid-install.XXXXXXXX") || fail "no private directory could be created in $1." "check that you can write to $1."
  # Drop ACL entries inherited from the parent; AID refuses bundles that others can write to.
  chmod 700 "$work"
  chmod -N "$work"

  say "Downloading $archive"
  fetch_file "$base/download/$tag/SHA256SUMS" "$work/SHA256SUMS" ||
    fail "the checksums of $tag could not be downloaded." "check that $tag is listed on $base and includes SHA256SUMS."
  fetch_file "$base/download/$tag/$archive" "$work/$archive" ||
    fail "$archive could not be downloaded." "check the network connection and run the command again."

  expected=$(awk -v name="$archive" 'NF == 2 && ($2 == name || $2 == "*" name) { print $1 }' "$work/SHA256SUMS")
  case "$expected" in
    '' | *[!0-9a-f]*) fail "SHA256SUMS has no single valid entry for $archive. Nothing was installed." "report this at https://github.com/jochenrieger/aid/issues." ;;
  esac
  [ "${#expected}" -eq 64 ] || fail "SHA256SUMS has an invalid entry for $archive. Nothing was installed." "report this at https://github.com/jochenrieger/aid/issues."
  actual=$(shasum -a 256 "$work/$archive")
  actual=${actual%% *}
  [ "$actual" = "$expected" ] || fail "checksum mismatch for $archive (expected $expected, got $actual). The download was discarded and nothing was installed." "run the command again; if it repeats, report it at https://github.com/jochenrieger/aid/issues."
  say "Checksum verified: $actual"

  mkdir "$work/unpacked"
  tar -xzf "$work/$archive" -C "$work/unpacked" --no-same-owner --no-acls --no-xattrs --no-fflags --no-mac-metadata ||
    fail "$archive could not be unpacked. Nothing was installed." "check the free disk space and run the command again."
  bundle="$work/unpacked/$name"
  if [ ! -f "$bundle/manifest.json" ] || [ ! -x "$bundle/bin/aid" ] ||
    [ -n "$(find "$work/unpacked" ! -type f ! -type d)" ]; then
    fail "$archive does not contain an AID bundle. Nothing was installed." "report this at https://github.com/jochenrieger/aid/issues."
  fi
}

main() {
  caller_path=$PATH
  caller_locale_set=${LC_ALL+yes}
  caller_locale=${LC_ALL-}
  # Character ranges in the checks below must mean ASCII only.
  LC_ALL=C
  export LC_ALL
  version=${AID_VERSION:-}
  dry_run=0
  update=0
  download_dir=
  port=
  workspace=
  yes=0
  no_open=0
  allow_test_source=0
  while [ "$#" -gt 0 ]; do
    option=$1
    case "$option" in
      --version=* | --port=* | --workspace=* | --download-only=*)
        value=${option#*=}
        option=${option%%=*}
        shift ;;
      --version | --port | --workspace | --download-only)
        [ "$#" -ge 2 ] || bad_usage "$option needs a value."
        value=$2
        shift 2 ;;
      *) value=; shift ;;
    esac
    case "$option" in
      --version | --port | --workspace | --download-only)
        [ -n "$value" ] || bad_usage "$option needs a value." ;;
    esac
    case "$option" in
      --version) version=$value ;;
      --port) port=$value ;;
      --workspace) workspace=$value ;;
      --update) update=1 ;;
      --download-only) download_dir=$value ;;
      --dry-run) dry_run=1 ;;
      --yes) yes=1 ;;
      --no-open) no_open=1 ;;
      --allow-test-source) allow_test_source=1 ;;
      -h | --help) usage; exit 0 ;;
      *) bad_usage "unknown option $option." ;;
    esac
  done
  if [ -n "$version" ] && ! valid_tag "$version"; then
    bad_usage "the version must look like v1.2.3 or v1.2.3-rc.1."
  fi
  if [ -n "$port" ]; then
    case "$port" in *[!0-9]* | ??????*) bad_usage "--port must be between 1 and 65535." ;; esac
    { [ "$port" -ge 1 ] && [ "$port" -le 65535 ]; } || bad_usage "--port must be between 1 and 65535."
  fi
  if [ "$update" = 1 ] && [ "$download_dir$port$workspace$yes$no_open" != 00 ]; then
    bad_usage "--update cannot be combined with --download-only, --port, --workspace, --yes or --no-open."
  fi
  if [ -n "$download_dir" ] && [ "$port$workspace$yes$no_open" != 00 ]; then
    bad_usage "--download-only does not run aid setup, so it takes no setup options."
  fi

  check_mac
  check_source

  if [ -n "$download_dir" ]; then
    # A leading "./" keeps names such as "-" from being read as options.
    case "$download_dir" in /*) ;; *) download_dir="./$download_dir" ;; esac
    parent=$(dirname -- "$download_dir")
    parent=$(CDPATH='' cd -P -- "$parent" 2>/dev/null && pwd) || fail "the folder that should contain $download_dir does not exist." "create it, or choose another directory."
    download_dir="${parent%/}/$(basename -- "$download_dir")"
    if [ -e "$download_dir" ] || [ -L "$download_dir" ]; then
      fail "$download_dir already exists; nothing was overwritten." "choose a directory that does not exist yet."
    fi
  else
    case "${HOME:-}" in
      /*) ;;
      *) fail "HOME does not name your home directory." "run the command from a normal Terminal window." ;;
    esac
    [ -d "$HOME" ] || fail "the home directory $HOME does not exist." "run the command from a normal Terminal window."
    parent="$HOME/Library/Caches"
    if [ "$update" = 1 ]; then
      installed || fail "AID is not fully installed for this account. An update needs both LaunchAgents." "run this installer without --update to install AID."
      set -- service update
    elif installed; then
      say "AID is already installed for this account. Nothing was changed."
      say "Next: run this command to update AID."
      say "  curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --update"
      exit 0
    else
      set -- setup
    fi
    action="$*"
    # With `curl | sh`, stdin is this script. Only interactive setup needs a terminal.
    if [ "$update" = 1 ] || [ "$yes" = 1 ]; then
      answers=/dev/null
    elif [ -t 0 ]; then
      answers=
    elif (: </dev/tty) 2>/dev/null; then
      answers=/dev/tty
    elif [ "$dry_run" = 1 ]; then
      answers=none
    else
      fail "aid setup asks before it installs, and there is no terminal to ask in." "run the command in Terminal, or add --yes to accept the installation."
    fi
  fi

  if [ -n "$version" ]; then tag=$version; else resolve_latest; fi
  name="aid-${tag#v}-darwin-$arch"
  archive="$name.tar.gz"

  if [ "$dry_run" = 1 ]; then
    say "Dry run: nothing is downloaded or changed."
    say "Release:  $tag for darwin/$arch (this Mac: macOS $macos)"
    say "Download: $base/download/$tag/$archive"
    say "Verify:   SHA-256 against $base/download/$tag/SHA256SUMS"
    if [ -n "$download_dir" ]; then
      say "Unpack:   $download_dir"
      say "Then:     stop without running aid setup"
    else
      say "Unpack:   a private temporary directory in $parent, removed afterwards"
      say "Then run: aid $action --bundle <unpacked directory>${port:+ --port $port}${workspace:+ --workspace $workspace}$([ "$yes" = 0 ] || printf ' --yes')$([ "$no_open" = 0 ] || printf ' --no-open')"
      [ "$answers" != none ] || say "Note:     there is no terminal here, so a real run needs --yes"
    fi
    exit 0
  fi

  umask 077
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  [ -n "$download_dir" ] || mkdir -p -- "$parent"
  download_and_unpack "$parent"

  if [ -n "$download_dir" ]; then
    # Claim the name first: mkdir refuses anything that appeared meanwhile.
    mkdir -- "$download_dir" 2>/dev/null || fail "$download_dir could not be created." "choose a directory that does not exist yet."
    chmod -N "$download_dir"
    mv -- "$bundle"/* "$download_dir"/ || fail "the bundle could not be moved to $download_dir." "remove $download_dir and run the command again."
    say "Unpacked the verified AID $tag bundle to $download_dir. AID was not installed or changed."
    if installed; then
      say "Next, to update the installed AID: \"$download_dir/bin/aid\" service update --bundle \"$download_dir\""
    else
      say "Next, to install it: \"$download_dir/bin/aid\" setup --bundle \"$download_dir\""
    fi
    exit 0
  fi

  set -- "$@" --bundle "$bundle"
  [ -z "$port" ] || set -- "$@" --port "$port"
  [ -z "$workspace" ] || set -- "$@" --workspace "$workspace"
  [ "$yes" = 0 ] || set -- "$@" --yes
  [ "$no_open" = 0 ] || set -- "$@" --no-open
  status=0
  (
    PATH=$caller_path
    if [ "$caller_locale_set" = yes ]; then LC_ALL=$caller_locale; else unset LC_ALL; fi
    if [ -n "$answers" ]; then exec <"$answers"; fi
    exec "$bundle/bin/aid" "$@"
  ) || status=$?
  if [ "$status" -ne 0 ]; then
    if [ "$update" = 1 ]; then
      printf 'AID installer: aid service update did not finish. Its message is above. The downloaded bundle was removed.\nNext: if the last message says "already at" and "nothing was activated", AID is already up to date. Otherwise fix the reported problem and run the same command again.\n' >&2
    else
      printf 'AID installer: aid setup did not finish. Its message is above. The downloaded bundle was removed.\nNext: fix the reported problem and run the same command again.\n' >&2
    fi
    exit "$status"
  fi
  [ "$update" = 0 ] || exit 0
  case ":$caller_path:" in
    *":$HOME/.local/bin:"*) ;;
    *) say "The aid command is ~/.local/bin/aid. That directory is not on your PATH, so use the full path or add it." ;;
  esac
  exit 0
}

main "$@"
