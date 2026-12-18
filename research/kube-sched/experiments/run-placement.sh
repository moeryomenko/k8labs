#!/usr/bin/env bash
# Offline profile validation and placement planning; live dispatch is blocked.
# Usage: run-placement.sh --validate|plan|run --profiles-dir DIR
set -Eeuo pipefail
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
PROJECT_ROOT="$(cd -- "${SCRIPT_DIR}/../../.." && pwd -P)"
CONTROL_PROFILE="${KUBE_SCHED_CONTROL_PROFILE:-least-allocated}"
KUBE_SCHED_PLAN_SEED="${KUBE_SCHED_PLAN_SEED:-20261015}"
KUBE_SCHED_BLOCKS="${KUBE_SCHED_BLOCKS:-5}"
die() { printf "FATAL: %s\n" "$*" >&2; exit 1; }
main() {
    local subcmd="" dir="" matrix="" data_root="" names name seed order b
    local -a profiles
    while [[ $# -gt 0 ]]; do
        case "$1" in
            --validate) subcmd=validate; shift ;;
            plan|run) subcmd="$1"; shift ;;
            --profile-dir|--profiles-dir) [[ $# -ge 2 ]] || die "missing profile directory"; dir="$2"; shift 2 ;;
            --matrix) [[ $# -ge 2 ]] || die "missing matrix"; matrix="$2"; shift 2 ;;
            --data-root) [[ $# -ge 2 ]] || die "missing data root"; data_root="$2"; shift 2 ;;
            -h|--help) sed -n "2,3s/^# //p" "${BASH_SOURCE[0]}"; return ;;
            *) die "unknown argument: $1" ;;
        esac
    done
    [[ -n "${dir}" && -d "${dir}" ]] || die "profiles directory is required and must exist"
    dir="$(cd -- "${dir}" && pwd -P)"
    names="$(find "${dir}" -maxdepth 1 -name "*.yaml" -printf "%f\n" | sed "s/\\.yaml$//" | sort)" || die "cannot list profiles"
    [[ -n "${names}" ]] || die "no profiles found in ${dir}"
    mapfile -t profiles <<< "${names}"
    case "${subcmd}" in
        validate)
            for name in "${profiles[@]}"; do
                (cd "${PROJECT_ROOT}" && go run ./cmd/kube-sched-profile validate "${dir}/${name}.yaml") || die "invalid profile ${name}"
                printf "  [OK] %s\n" "${name}"
            done ;;
        plan)
            names="${names//$'\n'/ }"
            printf "control=%s blocks=%s profiles=%s \n" "${CONTROL_PROFILE}" "${KUBE_SCHED_BLOCKS}" "${names}"
            for (( b=1; b<=KUBE_SCHED_BLOCKS; b++ )); do
                seed=$(( KUBE_SCHED_PLAN_SEED + b ))
                order="$(cd "${PROJECT_ROOT}" && go run ./cmd/kube-sched-profile order "${seed}" "${CONTROL_PROFILE}" "${profiles[@]}")" || die "cannot generate profile order"
                printf "  block=%s seed=%s order=%s\n" "${b}" "${seed}" "${order}"
            done ;;
        run)
            [[ -n "${matrix}" && -n "${data_root}" ]] || die "--matrix and --data-root are required"
            die "live placement dispatch is unavailable until ownership and cleanup are qualified" ;;
        *) die "no subcommand given; see --help" ;;
    esac
}
main "$@"
