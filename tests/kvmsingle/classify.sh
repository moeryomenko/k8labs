#!/usr/bin/env bash
# Emit a fixed code only; never export the qualification process log.
set -euo pipefail
[[ ( $# == 1 || $# == 2 ) && -f $1 && ! -L $1 ]]
size=$(stat -c %s "$1")
reason=unclassified
if (( size > 1048576 )); then reason=log-too-large
elif grep -Fq 'flag provided but not defined' "$1"; then reason=unknown-flag
elif grep -Fq 'flag redefined' "$1"; then reason=duplicate-flag
elif grep -Fq 'qualification requires a deadline' "$1"; then reason=qualification-deadline
elif grep -Fq 'qualification context, namespace, scheduler or image not approved' "$1"; then reason=preflight-settings
elif grep -Fq 'absolute explicit kubeconfig required' "$1"; then reason=preflight-kubeconfig-path
elif grep -Fq 'kubeconfig current context mismatch' "$1"; then reason=preflight-context
elif grep -Fq 'unsupported kubeconfig credentials' "$1"; then reason=preflight-credentials
elif grep -Fq 'invalid API endpoint' "$1"; then reason=preflight-endpoint
elif grep -Fq 'disposable API must use loopback' "$1"; then reason=preflight-loopback
elif grep -Fq 'invalid control-plane binding' "$1"; then reason=preflight-control-plane
elif grep -Fq 'three worker bindings required' "$1"; then reason=preflight-worker-count
elif grep -Fq 'invalid worker binding' "$1"; then reason=preflight-worker-binding
elif grep -Fq 'TestQualificationFlagsFailBeforeClusterAccess' "$1"; then reason=flag-self-test
fi
printf 'SINGLE-ERROR qualification-reason=%s\n' "${reason}"
if [[ $# == 2 && -f $2 && ! -L $2 ]]; then
  script_dir=$(cd "$(dirname "$0")" && pwd -P)
  "${script_dir}/classifier" "$2"
fi
