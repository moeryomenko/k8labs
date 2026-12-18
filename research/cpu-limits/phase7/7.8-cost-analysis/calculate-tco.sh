#!/usr/bin/env bash
set -euo pipefail
: "${PHASE7_REFERENCE_RUN:?set an explicit Phase 4 reference run ID}"
: "${PHASE7_NODE_COUNT:?set the modeled node count}"
: "${PHASE7_HOURLY_NODE_COST:?set the modeled cost per node-hour}"
: "${PHASE7_COST_OUTPUT:?set a fresh output file path}"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd -- "${script_dir}/../../../.." && pwd -P)"
evidence="${PHASE7_EVIDENCE_DIR:-${repo_root}/research/cpu-limits/phase4/evidence}"
args=(--evidence-dir "${evidence}" --reference "${PHASE7_REFERENCE_RUN}" --nodes "${PHASE7_NODE_COUNT}" --hourly-node-cost "${PHASE7_HOURLY_NODE_COST}")
if [[ -n "${PHASE7_BASELINE_RPS:-}" || -n "${PHASE7_REVENUE_PER_REQUEST:-}" ]]; then
  args+=(--baseline-rps "${PHASE7_BASELINE_RPS:-0}" --revenue-per-request "${PHASE7_REVENUE_PER_REQUEST:-0}")
fi
output_dir="$(dirname -- "${PHASE7_COST_OUTPUT}")"
tmp="$(mktemp "${output_dir}/.tco-model.XXXXXX")"
trap 'rm -f -- "${tmp}"' EXIT
go -C "${repo_root}" run ./cmd/cpu-phase7-cost "${args[@]}" > "${tmp}"
ln -- "${tmp}" "${PHASE7_COST_OUTPUT}"
printf 'Wrote %s\n' "${PHASE7_COST_OUTPUT}"
