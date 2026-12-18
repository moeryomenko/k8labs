#!/usr/bin/env bash
# Check the prerequisites for the offline Phase 6 preview.
set -euo pipefail
if ! command -v go >/dev/null 2>&1; then
  printf "%s\n" "Go is required for the offline preview." >&2
  exit 1
fi
go_version=$(go version)
printf "%s\n" "Go available: ${go_version}" "The launchers print an offline preview; no cluster or wrk is required."
