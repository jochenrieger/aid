#!/bin/sh
set -eu

go_hint() {
  echo 'On macOS, install Command Line Tools with xcode-select --install if needed, then install Go with brew install go or set AID_GO to a Go 1.26+ executable.' >&2
}

# Resolve Go executable: AID_GO override, then standard PATH.
if [ -n "${AID_GO:-}" ]; then
  go_bin="$AID_GO"
elif command -v go >/dev/null 2>&1; then
  go_bin="$(command -v go)"
else
  echo 'Go 1.26+ is required. No Go executable found on PATH.' >&2
  go_hint
  exit 1
fi

if [ ! -x "$go_bin" ]; then
  echo "Go executable is not executable: $go_bin" >&2
  go_hint
  exit 1
fi

if [ -n "${AID_GOMODCACHE:-}" ]; then
  export GOMODCACHE="$AID_GOMODCACHE"
elif [ -z "${GOMODCACHE:-}" ] && [ -d "$HOME/.cache/ai-dashboard/go/mod" ]; then
  export GOMODCACHE="$HOME/.cache/ai-dashboard/go/mod"
fi

if [ -n "${AID_GOCACHE:-}" ]; then
  export GOCACHE="$AID_GOCACHE"
fi

ver_out=$("$go_bin" version)
ver=$(printf '%s\n' "$ver_out" | awk '{print $3}' | sed 's/^go//')
major=$(printf '%s\n' "$ver" | cut -d. -f1)
minor=$(printf '%s\n' "$ver" | cut -d. -f2 | sed 's/[^0-9].*//')

if [ -z "$major" ] || [ -z "$minor" ] || [ "$major" -lt 1 ] || { [ "$major" -eq 1 ] && [ "$minor" -lt 26 ]; }; then
  echo "AID requires Go 1.26 or later; found: $ver_out" >&2
  go_hint
  exit 1
fi

exec "$go_bin" "$@"
