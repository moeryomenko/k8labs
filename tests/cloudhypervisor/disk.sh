#!/usr/bin/env bash
# Only fresh private raw files are accepted as guest disks.
set -euo pipefail
if [[ ${K8LABS_CH_DISK_TEST:-} != 1 ]]; then
  printf '%s\n' 'Set K8LABS_CH_DISK_TEST=1 to run disposable raw-disk qualification.' >&2
  exit 2
fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
kernel=${K8LABS_CH_KERNEL:?absolute pinned Fedora kernel image required}
hypervisor=${K8LABS_CH_BINARY:?absolute pinned cloud-hypervisor binary required}
for tool in go cpio find unshare timeout sha256sum dd zstd truncate cp; do command -v "${tool}" >/dev/null; done
# shellcheck source=tests/cloudhypervisor/common.sh
source "${repo}/tests/cloudhypervisor/common.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/k8labs-ch-disk.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
chmod 700 "${tmp}"
ch_prepare
mkdir -p "${tmp}/root/proc" "${tmp}/root/dev"
printf 'k8labs-disk-test-v1\n' > "${tmp}/root/k8labs-kvm-disposable-v1"
cd "${repo}"
CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/init" ./tests/kvmdisk/init
CGO_ENABLED=0 go build -trimpath -o "${tmp}/encode" ./tests/cloudhypervisor/encode
(cd "${tmp}/root" && find . -print0 | cpio --null -o --quiet -H newc --owner=0:0 > "${tmp}/initramfs.cpio")
truncate -s 32M "${tmp}/source.raw"
ch_boot "${tmp}/write.log" 'k8labs.disposable=disk-v1 k8labs.disk=write' --disk "path=${tmp}/source.raw,image_type=raw"
grep -Fxq 'DISK-PASS sentinel-written' "${tmp}/write.log.clean"
if grep -q '^DISK-FAIL ' "${tmp}/write.log.clean"; then exit 1; fi
# The first VM has exited before copying. No backing image exists.
cp -- "${tmp}/source.raw" "${tmp}/snapshot.raw"
cmp -s "${tmp}/source.raw" "${tmp}/snapshot.raw"
"${tmp}/encode" "${tmp}/source.raw" "${tmp}/snapshot.qcow2"
qcow_digest=$(sha256sum "${tmp}/snapshot.qcow2")
qcow_digest=${qcow_digest%% *}
digest=$(sha256sum "${tmp}/snapshot.raw")
digest=${digest%% *}
rm -- "${tmp}/source.raw"
[[ ! -e ${tmp}/source.raw ]]
ch_boot "${tmp}/qcow-read.log" 'k8labs.disposable=disk-v1 k8labs.disk=read' --disk "path=${tmp}/snapshot.qcow2,image_type=qcow2,readonly=on"
grep -Fxq 'DISK-PASS sentinel-restored' "${tmp}/qcow-read.log.clean"
if grep -q '^DISK-FAIL ' "${tmp}/qcow-read.log.clean"; then exit 1; fi
qcow_after=$(sha256sum "${tmp}/snapshot.qcow2")
[[ ${qcow_after%% *} == "${qcow_digest}" ]]
ch_boot "${tmp}/read.log" 'k8labs.disposable=disk-v1 k8labs.disk=read' --disk "path=${tmp}/snapshot.raw,image_type=raw,readonly=on"
grep -Fxq 'DISK-PASS sentinel-restored' "${tmp}/read.log.clean"
if grep -q '^DISK-FAIL ' "${tmp}/read.log.clean"; then exit 1; fi
after=$(sha256sum "${tmp}/snapshot.raw")
[[ ${after%% *} == "${digest}" ]]
cp -- "${tmp}/snapshot.raw" "${tmp}/corrupt.raw"
printf X | dd of="${tmp}/corrupt.raw" bs=1 seek=4096 conv=notrunc status=none
ch_boot "${tmp}/corrupt.log" 'k8labs.disposable=disk-v1 k8labs.disk=read' --disk "path=${tmp}/corrupt.raw,image_type=raw,readonly=on"
grep -Fxq 'DISK-FAIL sentinel missing' "${tmp}/corrupt.log.clean"
ch_boot "${tmp}/missing.log" 'k8labs.disposable=disk-v1 k8labs.disk=read'
grep -Fxq 'DISK-FAIL virtual disk missing' "${tmp}/missing.log.clean"
printf 'CH-DISK-PASS standalone sha256=%s\n' "${digest}"
printf 'CH-DISK-PASS qcow2 sha256=%s\n' "${qcow_digest}"
printf '%s\n' 'CH-DISK-PASS missing-and-corrupt-rejected'
