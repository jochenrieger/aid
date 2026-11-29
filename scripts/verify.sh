#!/bin/sh
set -eu

browser=0
docs=0
for arg in "$@"; do
  case "$arg" in
    --browser) browser=1 ;;
    --docs) docs=1 ;;
    *) echo "unknown option: $arg" >&2; exit 2 ;;
  esac
done

echo "Running Go unit tests"
scripts/go.sh test ./...

echo "Running Go race tests"
scripts/go.sh test -race ./...

echo "Running go vet"
scripts/go.sh vet ./...

echo "Running portable no-cgo tests (platform, artifactscan, catalogue)"
CGO_ENABLED=0 scripts/go.sh test ./internal/platform/... ./internal/artifactscan/... ./internal/catalogue/...

echo "Checking portable cross-compilation (linux/amd64 and windows/amd64)"
GOOS=linux GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/dashboard
GOOS=linux GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/aid
GOOS=linux GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/aid-control
GOOS=linux GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/agent-artifacts
GOOS=windows GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/dashboard
GOOS=windows GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/aid
GOOS=windows GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/aid-control
GOOS=windows GOARCH=amd64 scripts/go.sh build -o /dev/null ./cmd/agent-artifacts

echo "Checking JavaScript syntax and running Node unit tests"
for script in internal/web/static/*.js scripts/*.mjs; do
  node --check "$script"
done
node --test 'internal/web/tests/*.test.mjs' scripts/dev.test.mjs

if [ "$browser" = 1 ]; then
  echo "Running Playwright browser suite"
  npm run test:browser
fi

if [ "$docs" = 1 ]; then
  echo "Checking documentation links and hygiene"
  node scripts/check-docs.mjs
fi

if git rev-parse --verify HEAD >/dev/null 2>&1; then
  git diff --check HEAD
else
  git diff --check
fi
