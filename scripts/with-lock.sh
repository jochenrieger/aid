#!/bin/sh
# Runs a command while holding a per-user lock, so heavy verification runs
# from several checkouts queue instead of starving each other. The operating
# system releases the lock when the holder and its children are gone, so a
# killed run never leaves a stale lock behind.
set -eu

if [ "$#" -lt 2 ]; then
  echo "usage: scripts/with-lock.sh LOCKFILE COMMAND [ARG...]" >&2
  exit 2
fi
lock=$1
shift
mkdir -p "$(dirname "$lock")"

# Under the lock: note that the command started, record the holder for
# whoever waits next, then become the command.
# shellcheck disable=SC2016
held='lock=$0; started=$1; shift
[ -z "$started" ] || echo started > "$started"
printf "%s\n" "pid $$ in $PWD since $(date "+%H:%M:%S")" > "$lock.owner"
exec "$@"'

if command -v lockf >/dev/null 2>&1; then
  try() { lockf -k -s -t 0 "$lock" sh -c "$held" "$lock" "$@"; }
  hold() { exec lockf -k "$lock" sh -c "$held" "$lock" "" "$@"; }
elif command -v flock >/dev/null 2>&1; then
  try() { flock -n -E 75 "$lock" sh -c "$held" "$lock" "$@"; }
  hold() { exec flock "$lock" sh -c "$held" "$lock" "" "$@"; }
else
  echo "Neither lockf nor flock is available; running without the lock." >&2
  exec "$@"
fi

# Try without waiting. The marker tells a busy lock (the command never
# started) apart from a command that ran and returned the same status.
marker=$(mktemp "${TMPDIR:-/tmp}/aid-verify-lock.XXXXXX")
trap 'rm -f "$marker"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
status=0
try "$marker" "$@" || status=$?
started=0
[ -s "$marker" ] && started=1
rm -f "$marker"
if [ "$started" -eq 1 ] || [ "$status" -ne 75 ]; then
  exit "$status"
fi
trap - EXIT INT TERM
echo "Another heavy verification holds the lock ($(cat "$lock.owner" 2>/dev/null || echo "owner unknown")). Waiting for it to finish." >&2
hold "$@"
