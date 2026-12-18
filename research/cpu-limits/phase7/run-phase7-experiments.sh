#!/usr/bin/env bash
# Offline phase 7 entry points. Live experiment dispatch is not qualified.
set -Eeuo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "${script_dir}/../../.." && pwd -P)
usage() {
  cat <<'TEXT'
Usage: run-phase7-experiments.sh cgroup --root ROOT --group GROUP
       run-phase7-experiments.sh kernel --input MATRIX.jsonl [--input MATRIX.jsonl ...]
       run-phase7-experiments.sh trace aggregate|events --input FILE [--pid PID ...]
       run-phase7-experiments.sh workloads --plan --topic 7.1|7.2|7.3
       run-phase7-experiments.sh workloads --input HISTORICAL.json
       run-phase7-experiments.sh incidents --plan|--replay FILE [OPTIONS]
These are read-only offline or explicitly rooted inspections. No cluster experiment is dispatched.
TEXT
}
(($#)) || { usage >&2; exit 2; }
case "$1" in
  cgroup) shift; exec "${script_dir}/7.5-cgroup-deep-dive/analyze.sh" "$@" ;;
  kernel) shift; exec "${script_dir}/7.6-kernel-comparison/analyze.sh" "$@" ;;
  trace) shift; cd -- "${root}"; exec go run ./cmd/cpu-phase7-trace "$@" ;;
  workloads) shift; cd -- "${root}"; exec go run ./cmd/cpu-phase7-workloads "$@" ;;
  incidents) shift; cd -- "${root}"; exec go run ./cmd/cpu-phase7-incidents "$@" ;;
  -h|--help) usage ;;
  *) usage >&2; exit 2 ;;
esac
