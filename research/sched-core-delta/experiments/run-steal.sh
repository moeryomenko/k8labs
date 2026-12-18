#!/usr/bin/env bash
# Offline steal contrast; no host contention or governor is changed.
set -Eeuo pipefail
runner=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/run-matrix.sh
action=run
args=()
while (($#)); do
    case "$1" in
        --plan|--simulate) [[ ${action} == run ]] || { echo "conflicting actions" >&2; exit 2; }; action=${1#--}; shift ;;
        --help|-h) echo "Usage: run-steal.sh --plan|--simulate [run-matrix options]"; exit 0 ;;
        --arm|--scenarios) echo "steal contrast controls arm and scenario" >&2; exit 2 ;;
        *) args+=("$1"); shift ;;
    esac
done
[[ ${action} != run ]] || { echo "live steal dispatch is unqualified" >&2; exit 1; }
for arm in custom-nogov custom-gov; do
    "${runner}" "--${action}" --arm "${arm}" --scenarios steal "${args[@]}"
done
