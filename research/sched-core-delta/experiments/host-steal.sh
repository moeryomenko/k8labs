#!/usr/bin/env bash
# The legacy affinity helper had no durable owner or process identity fence.
set -eu
if [[ ${1:-} == --help || ${1:-} == -h ]]; then
    printf "%s\n" "Host steal operations are unqualified and disabled. Use run-matrix.sh --plan or --simulate for offline work."
    exit 0
fi
printf "%s\n" "host steal operations are unqualified and disabled; no host changes made" >&2
exit 1
