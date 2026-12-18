#!/usr/bin/env bash
# Analyze explicitly supplied historical matrices without accessing a cluster.
set -Eeuo pipefail
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../.." && pwd -P)
cd -- "${ROOT}"
exec go run ./cmd/cpu-phase7-kernel "$@"
