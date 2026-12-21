#!/bin/sh
# Verification gates. docs/TESTING.md is the contract.
#
#   --changed   what this commit adds: checks selected from the working tree
#               against HEAD (scripts/select-checks.mjs)
#   --merge     the merge gate: everything, on one clean commit
#   (neither)   everything, unconditionally; --docs and --browser add those
#
#   --dry-run   print the commands without running them
set -eu

mode=full
browser=0
docs=0
dry=0
for arg in "$@"; do
  case "$arg" in
    --changed) mode=changed ;;
    --merge) mode=merge ;;
    --browser) browser=1 ;;
    --docs) docs=1 ;;
    --dry-run) dry=1 ;;
    *) echo "unknown option: $arg" >&2; exit 2 ;;
  esac
done

cd "$(dirname "$0")/.."

# HEAD is read once. Everything reported is about this commit.
revision=unknown
if head=$(git rev-parse --verify HEAD 2>/dev/null); then
  revision=$(printf '%s' "$head" | cut -c1-12)
else
  head=""
fi
# Clean means Git could be asked and reported nothing, untracked files included.
clean() {
  [ "$revision" != unknown ] || return 1
  changes=$(git status --porcelain --untracked-files=all 2>/dev/null) || return 1
  [ -z "$changes" ]
}

ran=""
current=""
parallel=""
whitespace_base=HEAD
finished=0
report() {
  status=$?
  [ "$dry" = 1 ] && return 0
  state=$revision
  clean || state="$revision with uncommitted changes"
  if [ "$finished" = 1 ]; then
    echo "Gate: $mode | revision $state | ran:${ran:- nothing} | result: pass"
  else
    echo "Gate: $mode | revision $state | ran:${ran:- nothing} | result: FAIL in ${current:-setup} (exit $status)" >&2
  fi
}
trap report EXIT

run() {
  printf '+ %s\n' "$*"
  [ "$dry" = 1 ] || "$@"
}

# Tests built only for macOS without cgo; no other pass compiles them.
darwin_nocgo_tests() {
  names=""
  for file in internal/production/*_test.go; do
    [ -f "$file" ] || continue
    grep -q '^//go:build darwin && !cgo' "$file" || continue
    # shellcheck disable=SC2013
    for name in $(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' "$file"); do
      names="${names:+$names|}$name"
    done
  done
  printf '%s' "$names"
}

step() {
  current=$1
  shift
  ran="$ran $current"
  case "$current" in
    whitespace)
      if [ "$revision" = unknown ]; then run git diff --check; else run git diff --check "$whitespace_base"; fi ;;
    docs)
      echo "Checking documentation links and hygiene"
      run node scripts/check-docs.mjs ;;
    readme-table)
      # shellcheck disable=SC2086
      run scripts/go.sh test $parallel ./internal/prerequisites -run '^TestReadmePrerequisiteTableMatchesTheRegistry$' ;;
    js-syntax)
      echo "Checking JavaScript syntax"
      for script in internal/web/static/*.js scripts/*.mjs; do
        [ "$dry" = 1 ] || node --check "$script"
      done ;;
    web-unit)
      run node --test 'internal/web/tests/*.test.mjs' ;;
    script-test)
      run node --test "$@" ;;
    node-tests)
      echo "Running Node unit tests"
      run node --test 'internal/web/tests/*.test.mjs' 'scripts/*.test.mjs' ;;
    go-vet)
      echo "Running go vet"
      # shellcheck disable=SC2086
      run scripts/go.sh vet $parallel "$@" ;;
    go-race)
      # One pass: the race build runs the same tests as a plain build.
      echo "Running Go tests with the race detector"
      # shellcheck disable=SC2086
      run scripts/go.sh test -race $parallel "$@" ;;
    go-race-fresh)
      # These tests build another package's binary, which Go's test cache
      # cannot see, so a cached result proves nothing about it.
      echo "Running Go tests that build other commands, uncached"
      # shellcheck disable=SC2086
      run scripts/go.sh test -race -count=1 $parallel "$@" ;;
    go-nocgo)
      echo "Running portable no-cgo tests"
      # shellcheck disable=SC2086
      run env CGO_ENABLED=0 scripts/go.sh test $parallel "$@" ;;
    go-nocgo-darwin)
      names=$(darwin_nocgo_tests)
      if [ "$(uname -s)" = Darwin ] && [ -n "$names" ]; then
        echo "Running macOS no-cgo tests"
        # shellcheck disable=SC2086
        run env CGO_ENABLED=0 scripts/go.sh test $parallel ./internal/production -run "^($names)\$"
      fi ;;
    cross-build)
      echo "Checking portable cross-compilation (linux/amd64 and windows/amd64)"
      # shellcheck disable=SC2086
      run env GOOS=linux GOARCH=amd64 scripts/go.sh build $parallel ./cmd/...
      # shellcheck disable=SC2086
      run env GOOS=windows GOARCH=amd64 scripts/go.sh build $parallel ./cmd/... ;;
    browser)
      echo "Running Playwright browser suite${1:+, areas: $*}"
      if [ "$#" -gt 0 ]; then run npm run test:browser -- "$@"; else run npm run test:browser; fi ;;
    build)
      run make build ;;
    *)
      echo "unknown verification step: $current" >&2
      exit 2 ;;
  esac
  current=""
}

everything() {
  step go-race ./...
  uncached=$(node scripts/select-checks.mjs --uncached)
  if [ -n "$uncached" ]; then
    # shellcheck disable=SC2086
    step go-race-fresh $uncached
  fi
  step go-vet ./...
  step go-nocgo ./internal/platform/... ./internal/artifactscan/... ./internal/catalogue/...
  step go-nocgo-darwin
  step cross-build
  step js-syntax
  step node-tests
  if [ "$browser" = 1 ]; then step browser; fi
  if [ "$docs" = 1 ]; then step docs; fi
  step whitespace
}

# A heavy run re-executes itself under the per-user lock.
locked() {
  [ "$dry" = 1 ] && return 0
  [ "${AID_VERIFY_LOCKED:-}" = 1 ] && return 0
  lock=${AID_VERIFY_LOCK:-${XDG_CACHE_HOME:-$HOME/.cache}/aid/verify.lock}
  trap - EXIT
  AID_VERIFY_LOCKED=1 exec scripts/with-lock.sh "$lock" scripts/verify.sh "$@"
}

selected() {
  # A here-document keeps the loop in this shell, so a failing step stops the gate.
  while read -r kind rest; do
    case "$kind" in
      step)
        set -f
        # shellcheck disable=SC2086
        set -- $rest
        set +f
        step "$@" ;;
      note) echo "Note: $rest" ;;
    esac
  done <<EOF
$plan
EOF
}
has() { printf '%s\n' "$plan" | grep -q "^$1\$"; }
case "$mode" in
  full)
    locked "$@"
    everything ;;

  changed)
    if [ "$browser" = 1 ]; then plan=$(node scripts/select-checks.mjs --browser); else plan=$(node scripts/select-checks.mjs); fi
    printf '%s\n' "$plan" | sed -n 's/^scope /Changed: /p'
    if has empty; then
      echo "Nothing to verify: the working tree matches HEAD."
      finished=1
      exit 0
    fi
    if has 'class heavy'; then locked "$@"; else parallel="-p 4"; fi
    reason=$(printf '%s\n' "$plan" | sed -n 's/^full //p')
    if [ -n "$reason" ]; then
      echo "Selecting everything: $reason"
      docs=1
      everything
    else
      selected
    fi
    if ! has docs-only; then
      echo "This covers the commit. The merge owner still runs ./scripts/verify.sh --merge on the final revision."
    fi ;;

  merge)
    if [ "$revision" = unknown ]; then
      echo "The merge gate verifies a commit; this checkout has none." >&2
      exit 2
    fi
    if ! clean; then
      if [ "$dry" = 0 ]; then
        echo "The merge gate verifies a committed revision. Commit or stash what git status lists, then run it again." >&2
        exit 2
      fi
      echo "Note: the working tree has uncommitted changes; a real run refuses them."
    fi
    locked "$@"
    # Whitespace across the pull request, where main is known here. CI checks
    # the same against the real main.
    if base=$(git merge-base refs/remotes/origin/main "$head" 2>/dev/null || git merge-base refs/heads/main "$head" 2>/dev/null); then
      whitespace_base=$base
    fi
    docs=1
    browser=1
    everything
    step build
    if [ "$dry" = 0 ] && { ! clean || [ "$(git rev-parse HEAD)" != "$head" ]; }; then
      echo "The checkout changed during the run, so the result describes no single revision." >&2
      current="unchanged checkout"
      exit 1
    fi ;;
esac

finished=1
