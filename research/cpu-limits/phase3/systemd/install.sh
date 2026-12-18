#!/usr/bin/env bash
# Stage a reviewable Go tracer package. This does not install or start it.
set -Eeuo pipefail
stage='' binary='' binary_sha='' bpftrace='' bpf_sha='' duration=60
usage() {
  cat <<'TEXT'
Usage: install.sh --stage NEW_DIR --binary GO_BINARY --binary-sha256 HASH \
  --bpftrace /absolute/bpftrace --bpftrace-sha256 HASH [--duration 1..120]
Stages a bounded one-shot service for review without changing the host service manager.
TEXT
}
while (($#)); do
  case "$1" in
    --stage|--binary|--binary-sha256|--bpftrace|--bpftrace-sha256|--duration)
      (($# >= 2)) || { echo "missing value" >&2; exit 2; }
      case "$1" in
        --stage) stage=$2 ;; --binary) binary=$2 ;; --binary-sha256) binary_sha=$2 ;;
        --bpftrace) bpftrace=$2 ;; --bpftrace-sha256) bpf_sha=$2 ;; --duration) duration=$2 ;;
        *) exit 2 ;;
      esac
      shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "invalid argument: $1" >&2; exit 2 ;;
  esac
done
[[ ${stage} == /* && ${binary} == /* && ${bpftrace} =~ ^/[a-zA-Z0-9_./-]+$ && ${binary_sha} =~ ^[0-9a-f]{64}$ && ${bpf_sha} =~ ^[0-9a-f]{64}$ && ${duration} =~ ^[1-9][0-9]{0,2}$ ]] || { usage >&2; exit 2; }
((10#${duration} >= 1 && 10#${duration} <= 120)) || { echo "invalid duration" >&2; exit 2; }
[[ -f ${binary} && -x ${binary} && ! -L ${binary} && -f ${bpftrace} && -x ${bpftrace} && ! -L ${bpftrace} ]] || { echo "binary unavailable or symlink" >&2; exit 1; }
canonical_bpftrace=$(realpath -e -- "${bpftrace}")
[[ ${canonical_bpftrace} == "${bpftrace}" ]] || { echo "bpftrace path must be canonical" >&2; exit 1; }
binary_digest=$(sha256sum < "${binary}")
bpf_digest=$(sha256sum < "${bpftrace}")
[[ ${binary_digest%% *} == "${binary_sha}" && ${bpf_digest%% *} == "${bpf_sha}" ]] || { echo "binary digest mismatch" >&2; exit 1; }
[[ ! -e ${stage} && ! -L ${stage} ]] || { echo "stage path exists" >&2; exit 1; }
parent=$(dirname -- "${stage}")
canonical_parent=$(realpath -e -- "${parent}")
[[ -d ${parent} && ${canonical_parent} == "${parent}" ]] || { echo "stage parent must be canonical" >&2; exit 1; }
mkdir -m 0700 -- "${stage}"
install -D -m 0755 -- "${binary}" "${stage}/usr/local/bin/cpu-phase3-trace"
staged_digest=$(sha256sum < "${stage}/usr/local/bin/cpu-phase3-trace")
[[ ${staged_digest%% *} == "${binary_sha}" ]] || { echo "staged binary digest mismatch" >&2; exit 1; }
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
install -D -m 0644 -- "${script_dir}/bpf-tracer.service" "${stage}/etc/systemd/system/bpf-tracer.service"
install -d -m 0755 -- "${stage}/etc/k8labs"
printf "BPFTRACE_BINARY=%s\nBPFTRACE_SHA256=%s\nTRACE_DURATION=%s\n" "${bpftrace}" "${bpf_sha}" "${duration}" > "${stage}/etc/k8labs/cpu-phase3-trace.env"
printf "Staged at %s. Review files and install only on an authorized node.\n" "${stage}"
