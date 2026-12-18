#!/usr/bin/env bash
# Offline matrix planning and explicitly synthetic execution.
set -Eeuo pipefail
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
profile=${PROFILE:-full}
worker=${WORKER:-custom}
run_id=${RUN_ID:-}
scenarios=${SCENARIOS:-weighted_threads,qos_nested,quota,latency}
modes=${MODES:-up,smp,concur,max,tasks}
seed=${SEED:-20261024}
reps=${REPS:-}
duration=${DURATION:-}
warmup=${WARMUP:-}
cooldown=${COOLDOWN:-1}
action=run
usage() { cat <<'EOF'
Usage: run-matrix.sh [OPTIONS]
  --plan                  Print an offline seeded matrix plan
  --simulate              Run the selected matrix with synthetic adapters
  --setup                 Check live prerequisites (currently unqualified)
  --profile pilot|full    Sample profile
  --worker custom|stock   Worker class
  --run-id ID             Plan identifier
  --reps N --duration S --warmup S --cooldown S --seed N
  --scenarios LIST --modes LIST
  -h, --help              Show this help
Simulation uses a fixed 1 ms synthetic measurement window.
EOF
}
while (($#)); do
    case "$1" in
        --plan|--simulate|--setup) [[ "${action}" == run ]] || { printf 'conflicting actions\n' >&2; exit 2; }; action=${1#--}; shift ;;
        --profile|--worker|--run-id|--reps|--duration|--warmup|--cooldown|--seed|--scenarios|--modes)
            (($# >= 2)) || { printf 'missing option value\n' >&2; exit 2; }
            case "$1" in
                --profile) profile=$2 ;; --worker) worker=$2 ;; --run-id) run_id=$2 ;;
                --reps) reps=$2 ;; --duration) duration=$2 ;; --warmup) warmup=$2 ;;
                --cooldown) cooldown=$2 ;; --seed) seed=$2 ;; --scenarios) scenarios=$2 ;; --modes) modes=$2 ;;
                *) exit 2 ;;
            esac
            shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) printf 'unknown option: %s\n' "$1" >&2; exit 2 ;;
    esac
done
case "${worker}" in custom|stock) ;; *) printf 'invalid worker\n' >&2; exit 2 ;; esac
case "${profile}" in
    pilot) : "${reps:=1}" "${duration:=3}" "${warmup:=1}" ;;
    full) : "${reps:=3}" "${duration:=8}" "${warmup:=2}" ;;
    *) printf 'invalid profile\n' >&2; exit 2 ;;
esac
[[ -n "${scenarios}" && -n "${modes}" ]] || { printf 'empty matrix selection\n' >&2; exit 2; }
cd -- "${ROOT}"
case "${action}" in
    plan) exec go run ./cmd/sched-core-matrix --family modes --run-id "${run_id}" --reps "${reps}" --duration "${duration}" --warmup "${warmup}" --cooldown "${cooldown}" --seed "${seed}" --scenarios "${scenarios}" --modes "${modes}" ;;
    simulate) go run ./cmd/sched-core-matrix --family modes --run-id "${run_id}" --reps "${reps}" --duration "${duration}" --warmup "${warmup}" --cooldown "${cooldown}" --seed "${seed}" --scenarios "${scenarios}" --modes "${modes}" >/dev/null
        exec go run ./cmd/sched-core-execute --simulate --family modes --reps "${reps}" --seed "${seed}" --scenarios "${scenarios}" --modes "${modes}" ;;
    *) printf 'live matrix setup and dispatch are unqualified; use --plan or --simulate\n' >&2; exit 1 ;;
esac
