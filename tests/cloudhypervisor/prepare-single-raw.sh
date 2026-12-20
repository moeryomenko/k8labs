#!/usr/bin/env bash
# Prepare a disposable Fedora raw disk through Cloud Hypervisor.
set -euo pipefail
umask 077
if [[ ${K8LABS_CH_RAW_PREP:-} != 1 || $# != 2 ]]; then
  printf '%s\n' 'Usage: K8LABS_CH_RAW_PREP=1 prepare-single-raw.sh SOURCE.qcow2 OUTPUT.raw' >&2
  exit 2
fi
source_image=$1
output=$2
[[ ${source_image} = /* && -f ${source_image} && ! -L ${source_image} ]]
[[ ${output} = /* && ! -e ${output} && ! -L ${output} ]]
parent=$(cd -- "$(dirname -- "${output}")" && pwd -P)
[[ ${parent} != *,* && $(stat -c '%u:%a' "${parent}") == "$(id -u):700" ]]
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
kernel=${K8LABS_CH_KERNEL:?absolute pinned Fedora kernel image required}
hypervisor=${K8LABS_CH_BINARY:?absolute pinned Cloud Hypervisor required}
# shellcheck source=tests/cloudhypervisor/common.sh
source "${repo}/tests/cloudhypervisor/common.sh"
tmp=$(mktemp -d "${parent}/.k8labs-raw.XXXXXXXX")
trap 'rm -rf -- "${tmp}"' EXIT
ch_prepare
source_sha=28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f
cp --reflink=auto -- "${source_image}" "${tmp}/source.qcow2"
sum=$(sha256sum "${tmp}/source.qcow2")
[[ ${sum%% *} == "${source_sha}" ]]
mkdir -p "${tmp}/root/proc" "${tmp}/root/dev"
printf '%s\n' 'k8labs-raw-prep-v1' >"${tmp}/root/k8labs-raw-prep-v1"
(cd "${repo}" && CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/init" ./tests/cloudhypervisor/rawprep)
(cd "${tmp}/root" && find . -print0 | cpio --null -o --quiet -H newc --owner=0:0 >"${tmp}/initramfs.cpio")
truncate -s 24G "${tmp}/root.raw"
ch_boot "${tmp}/prepare.log" 'k8labs.disposable=k8labs-raw-prep-v1' \
  --disk "path=${tmp}/source.qcow2,image_type=qcow2,readonly=on" \
  --disk "path=${tmp}/root.raw,image_type=raw,readonly=off"
grep -Fxq 'RAW-PREP-PASS' "${tmp}/prepare.log.clean"
if grep -q '^RAW-PREP-FAIL ' "${tmp}/prepare.log.clean"; then exit 1; fi
sum=$(sha256sum "${tmp}/source.qcow2")
[[ ${sum%% *} == "${source_sha}" ]]
sum=$(sha256sum "${source_image}")
[[ ${sum%% *} == "${source_sha}" ]]
sum=$(sha256sum "${tmp}/root.raw")
ln -T -- "${tmp}/root.raw" "${output}"
printf 'K8LABS_SINGLE_RAW_SHA256=%s\n' "${sum%% *}"
