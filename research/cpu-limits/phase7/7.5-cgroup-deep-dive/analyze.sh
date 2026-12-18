#!/usr/bin/env bash
# Read an explicitly specified cgroup root and group, without cluster discovery.
set -Eeuo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../.." && pwd -P)
cd -- "${root}"
exec go run ./cmd/cpu-phase7-cgroup "$@"
