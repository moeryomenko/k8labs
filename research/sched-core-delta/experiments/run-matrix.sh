#!/usr/bin/env bash
# Offline matrix planning and explicitly synthetic execution.
set -Eeuo pipefail
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
profile=${PROFILE:-full}
arm=${ARM:-custom}
block=${BLOCK:-01}
run_id=${RUN_ID:-}
scenarios=${SCENARIOS:-wakeup,slice,fairness,quota,churn}
seed=${SEED:-20261024}
reps=${REPS:-}
duration=${DURATION:-}
warmup=${WARMUP:-}
cooldown=${COOLDOWN:-0.5}
weight=${PARENT_WEIGHT:-10000}
interval=${GOV_INTERVAL_MS:-1000}
high=${GOV_HIGH:-500}
low=${GOV_LOW:-200}
action=run
usage() { cat <<'EOF'
Usage: run-matrix.sh [OPTIONS]
  --plan                  Print an offline seeded matrix plan
  --simulate              Run the selected matrix with synthetic adapters
  --check                 Check live prerequisites (currently unqualified)
  --arm stock|custom|custom-nogov|custom-gov
  --block ID --profile pilot|full --run-id ID
  --reps N --duration S --warmup S --cooldown S --seed N
  --scenarios LIST --parent-weight N
  --gov-interval-ms N --gov-high N --gov-low N
  -h, --help              Show this help
Simulation uses a fixed 1 ms synthetic measurement window.
EOF
}
while (($#)); do
    case "$1" in
        --plan|--simulate|--check) [[ "${action}" == run ]] || { printf 'conflicting actions\n' >&2; exit 2; }; action=${1#--}; shift ;;
        --arm|--block|--profile|--run-id|--reps|--duration|--warmup|--cooldown|--seed|--scenarios|--parent-weight|--gov-interval-ms|--gov-high|--gov-low)
            (($# >= 2)) || { printf 'missing option value\n' >&2; exit 2; }
            case "$1" in
                --arm) arm=$2 ;; --block) block=$2 ;; --profile) profile=$2 ;; --run-id) run_id=$2 ;;
                --reps) reps=$2 ;; --duration) duration=$2 ;; --warmup) warmup=$2 ;;
                --cooldown) cooldown=$2 ;; --seed) seed=$2 ;; --scenarios) scenarios=$2 ;;
                --parent-weight) weight=$2 ;; --gov-interval-ms) interval=$2 ;; --gov-high) high=$2 ;; --gov-low) low=$2 ;;
                *) exit 2 ;;
            esac
            shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) printf 'unknown option: %s\n' "$1" >&2; exit 2 ;;
    esac
done
case "${arm}" in stock|custom|custom-nogov|custom-gov) ;; *) printf 'invalid arm\n' >&2; exit 2 ;; esac
case "${profile}" in
    pilot) : "${reps:=1}" "${duration:=3}" "${warmup:=1}" ;;
    full) : "${reps:=3}" "${duration:=8}" "${warmup:=2}" ;;
    *) printf 'invalid profile\n' >&2; exit 2 ;;
esac
[[ -n "${scenarios}" ]] || { printf 'empty matrix selection\n' >&2; exit 2; }
for value in "${interval}" "${high}" "${low}"; do
    [[ "${value}" =~ ^[0-9]{1,6}$ ]] || { printf 'invalid governor setting\n' >&2; exit 2; }
done
(( 10#${interval} >= 100 && 10#${interval} <= 100000 && 10#${low} < 10#${high} && 10#${high} < 10000 )) || { printf 'invalid governor setting\n' >&2; exit 2; }
cd -- "${ROOT}"
case "${action}" in
    plan) exec go run ./cmd/sched-core-matrix --family delta --arm "${arm}" --block "${block}" --run-id "${run_id}" --reps "${reps}" --duration "${duration}" --warmup "${warmup}" --cooldown "${cooldown}" --seed "${seed}" --scenarios "${scenarios}" --parent-weight "${weight}" ;;
    simulate) go run ./cmd/sched-core-matrix --family delta --arm "${arm}" --block "${block}" --run-id "${run_id}" --reps "${reps}" --duration "${duration}" --warmup "${warmup}" --cooldown "${cooldown}" --seed "${seed}" --scenarios "${scenarios}" --parent-weight "${weight}" >/dev/null
        exec go run ./cmd/sched-core-execute --simulate --family delta --arm "${arm}" --block "${block}" --reps "${reps}" --seed "${seed}" --scenarios "${scenarios}" ;;
    *) printf 'live matrix checks and dispatch are unqualified; use --plan or --simulate\n' >&2; exit 1 ;;
esac
