#!/bin/sh
# Contributor forwarder for the native current-user service operator. Installed
# prebuilt users run RUNTIME/operator/aid directly and need no compiler.
set -eu
root=$(CDPATH= cd -P -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
mkdir -p bin
scripts/go.sh build -mod=readonly -buildvcs=true -trimpath -o bin/aid ./cmd/aid

# Preserve the old contributor spelling without relaxing the native CLI's
# requirement for one explicit input. All other validation belongs to aid.
operation=${1-}
case "$operation" in
  install|update)
    has_input=false
    has_catalogue=false
    has_mode=false
    for argument in "$@"; do
      case "$argument" in
        --source|--bundle|--bundle=*) has_input=true ;;
        --work-catalogue|--work-catalogue=*) has_catalogue=true ;;
        --catalogue-mode|--catalogue-mode=*) has_mode=true ;;
      esac
    done
    if [ "$has_input" = false ]; then set -- "$@" --source; fi
    if [ "$operation" = install ] && [ "$has_catalogue" = true ] && [ "$has_mode" = false ]; then
      set -- "$@" --catalogue-mode external
    fi
    ;;
esac
exec "$root/bin/aid" service "$@"
