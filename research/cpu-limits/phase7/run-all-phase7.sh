#!/usr/bin/env bash
# Phase 7 live campaigns are unqualified. Forward explicit offline requests.
set -Eeuo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
if (($# == 0)); then
  echo "Live phase 7 dispatch is unqualified. Select an offline command:" >&2
  "${script_dir}/run-phase7-experiments.sh" --help >&2
  exit 2
fi
exec "${script_dir}/run-phase7-experiments.sh" "$@"
