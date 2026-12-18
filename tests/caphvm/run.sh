#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 3 ]]; then printf 'usage: %s CAPH_ARCHIVE CLOUD_HYPERVISOR FIRMWARE\n' "$0" >&2; exit 2; fi
script_dir=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/caphvm.XXXXXXXX")
trap 'rm -rf -- "${work}"' EXIT
cp -- "$1" "${work}/caph.tar.gz"
cp -- "$2" "${work}/cloud-hypervisor"
cp -- "$3" "${work}/firmware.fd"
archive="${work}/caph.tar.gz"
ch="${work}/cloud-hypervisor"
firmware="${work}/firmware.fd"
verify_sha() {
  local digest
  digest=$(sha256sum <"$2")
  if [[ ${digest%% *} != "$1" ]]; then printf 'checksum mismatch: %s\n' "$2" >&2; return 1; fi
}
verify_sha 160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4 "${archive}"
verify_sha 815d922172aba26f320d1b83f32eff371307bf031b6506f87b98f66824d3ddc0 "${ch}"
verify_sha 9fb511fc0dd423d90a79615a90a8ace9b9e078b4a115ea2c459e0ac2f4e60218 "${firmware}"
[[ -x ${ch} ]] || { printf 'hypervisor is not executable\n' >&2; exit 1; }
mkdir -m 700 "${work}/socket" "${work}/module" "${work}/module/internal" "${work}/module/internal/ch"
repo=$(cd "${script_dir}/../.." && pwd)
(cd "${repo}" && go build -o "${work}/archive-tool" ./tests/caphvm/archive)
"${work}/archive-tool" "${archive}" "${work}/module/internal/ch"
cp "${script_dir}/main.go.in" "${work}/module/main.go"
printf 'module caphvm\n\ngo 1.23\n' >"${work}/module/go.mod"
(cd "${work}/module" && go build -buildvcs=false -trimpath -o "${work}/caphvm" .)
# timeout owns the isolated process group; TERM followed by KILL covers both the
# harness and its child if normal Manager.Stop cleanup does not complete.
timeout --signal=TERM --kill-after=10s 60s unshare -Urnpf --kill-child env CAPHVM_SOCKET_DIR="${work}/socket" CAPHVM_CH="${ch}" CAPHVM_FIRMWARE="${firmware}" "${work}/caphvm"
