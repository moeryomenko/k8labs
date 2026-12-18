#!/usr/bin/env bash
# Offline alternating-arm plan/simulation; no campaign is dispatched.
set -Eeuo pipefail
runner=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/run-matrix.sh
action=run
blocks=3
args=()
while (($#)); do
    case "$1" in
        --dry-run|--plan) [[ ${action} == run ]] || { echo "conflicting actions" >&2; exit 2; }; action=plan; shift ;;
        --simulate) [[ ${action} == run ]] || { echo "conflicting actions" >&2; exit 2; }; action=simulate; shift ;;
        --blocks) (($# >= 2)) || { echo "missing blocks" >&2; exit 2; }; blocks=$2; shift 2 ;;
        --arm|--block) echo "campaign controls arm and block" >&2; exit 2 ;;
        --help|-h) echo "Usage: run-campaign.sh --dry-run|--simulate [--blocks N] [run-matrix options]"; exit 0 ;;
        *) args+=("$1"); shift ;;
    esac
done
[[ ${action} != run ]] || { echo "live campaign dispatch is unqualified" >&2; exit 1; }
[[ ${blocks} =~ ^[1-9][0-9]?$ ]] || { echo "invalid blocks" >&2; exit 2; }
for ((i=1; i<=blocks; i++)); do
    if ((i % 2)); then arms=(stock custom); else arms=(custom stock); fi
    printf -v block "%02d" "${i}"
    for arm in "${arms[@]}"; do
        "${runner}" "--${action}" --arm "${arm}" --block "${block}" "${args[@]}"
    done
done
