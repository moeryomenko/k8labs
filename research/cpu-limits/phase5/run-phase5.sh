#!/usr/bin/env bash
# Preview the historical Phase 5 configurations without cluster access.
set -euo pipefail
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "${repo_root}"
if [[ ${1:-} == "--help" ]]; then
  printf "%s\n" "Usage: $0 [phase5-nginx|phase5-stress]" "This prints an offline plan. Live dispatch is not qualified."
  exit 0
fi
if [[ $# -gt 1 ]]; then
  printf "%s\n" "expected at most one workload set" >&2
  exit 2
fi
exec go run ./cmd/cpu-phase45-plan --workload "${1:-phase5-nginx}"
