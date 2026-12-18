#!/usr/bin/env bash
# Preview the historical Phase 6 nginx inputs without cluster access.
set -euo pipefail
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
cd "${repo_root}"
if [[ ${1:-} == "--help" ]]; then
  printf "%s\n" "Usage: $0 [--manifest NAME]" "Print an offline preview; live dispatch is not qualified."
  exit 0
fi
exec go run ./cmd/cpu-phase45-plan --workload phase6-nginx "$@"
