#!/usr/bin/env bash
set -Eeuo pipefail
shopt -s inherit_errexit
IFS=$'\n\t'

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd -- "${script_dir}/../../.." && pwd -P)"

usage() {
  printf 'Usage: %s {apply|delete|test}\n' "$(basename -- "$0")" >&2
}

if [[ "$#" -ne 1 ]]; then
  usage
  exit 64
fi

case "$1" in
  apply|delete)
    printf 'ERROR: observer deployment and deletion are unavailable until ownership-safe lifecycle is qualified\n' >&2
    exit 1
    ;;
  test)
    bash -n "${BASH_SOURCE[0]}"
    cd -- "${repo_root}"
    exec go test -count=1 ./cmd/cpu-limits-observer ./internal/experiment/cpuobserver
    ;;
  *)
    usage
    exit 64
    ;;
esac
