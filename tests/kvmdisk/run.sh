#!/usr/bin/env bash
# Opt-in isolated guest-disk experiment; never accepts an external image.
set -euo pipefail
if [[ ${K8LABS_LEGACY_QEMU:-} != 1 ]]; then
  printf '%s\n' 'Historical QEMU launcher: set K8LABS_LEGACY_QEMU=1 explicitly.' >&2
  exit 2
fi
if [[ ${K8LABS_KVM_DISK_TEST:-} != 1 ]]; then
  printf '%s\n' 'Set K8LABS_KVM_DISK_TEST=1 to run disposable disk qualification.' >&2
  exit 2
fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
kernel=${K8LABS_KVM_KERNEL:?set K8LABS_KVM_KERNEL to the verified pinned kernel}
[[ ${kernel} = /* && -f ${kernel} && ! -L ${kernel} && -r /dev/kvm && -w /dev/kvm ]]
for tool in go cpio find unshare timeout qemu-system-x86_64 qemu-img sha256sum; do command -v "${tool}" >/dev/null; done
kernel_hash_line=$(sha256sum "${kernel}")
kernel_hash=${kernel_hash_line%% *}
[[ ${kernel_hash} == 401d38d12a7f7fc9f535f7f9597937aba00dc45545911aff3222d0e4ffd0cf8f ]]
unshare -Urn true
tmp=$(mktemp -d /tmp/k8labs-kvm-disk.XXXXXXXX)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "${tmp}/root/proc" "${tmp}/root/dev"
printf 'k8labs-disk-test-v1\n' > "${tmp}/root/k8labs-kvm-disposable-v1"
cd "${repo}"
CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/init" ./tests/kvmdisk/init
CGO_ENABLED=0 go build -trimpath -o "${tmp}/check" ./tests/kvmdisk/check
CGO_ENABLED=0 go build -trimpath -o "${tmp}/observe" ./tests/kvmdisk/observe
(cd "${tmp}/root" && find . -print0 | cpio --null -o --quiet -H newc --owner=0:0 > "${tmp}/initramfs.cpio")
qemu-img create -q -f qcow2 "${tmp}/source.qcow2" 32M
boot() {
  local mode=$1 disk=$2 readonly=$3 log=$4
  if ! unshare -Urn timeout --signal=TERM --kill-after=5s 45s qemu-system-x86_64 \
      -accel kvm -cpu host -m 256M -smp 2 -nodefaults -no-reboot \
      -nic none -display none -monitor none -serial stdio \
      -drive "file=${disk},if=none,id=guestdisk,format=qcow2,readonly=${readonly}" \
      -device virtio-blk-pci,drive=guestdisk \
      -kernel "${kernel}" -initrd "${tmp}/initramfs.cpio" \
      -append "console=ttyS0 panic=-1 quiet k8labs.disposable=disk-v1 k8labs.disk=${mode}" > "${log}" 2>&1; then
    cat "${log}"; return 1
  fi
  tr -d '\r' < "${log}" > "${log}.clean"
  cat "${log}.clean"
  ! grep -q '^DISK-FAIL ' "${log}.clean"
}
boot write "${tmp}/source.qcow2" off "${tmp}/write.log"
grep -Fxq 'DISK-PASS sentinel-written' "${tmp}/write.log.clean"
# QEMU has exited cleanly before the source is checked and copied.
qemu-img check -q -f qcow2 "${tmp}/source.qcow2"
qemu-img convert -q -f qcow2 -O qcow2 "${tmp}/source.qcow2" "${tmp}/snapshot.qcow2"
qemu-img check -q -f qcow2 "${tmp}/snapshot.qcow2"
digest=$("${tmp}/check" "${tmp}/snapshot.qcow2")
"${tmp}/observe" "${tmp}/snapshot.qcow2"
rm -- "${tmp}/source.qcow2"
[[ ! -e ${tmp}/source.qcow2 ]]
if qemu-img check -q -f qcow2 "${tmp}/source.qcow2" 2>/dev/null; then
  printf '%s\n' 'missing image unexpectedly accepted' >&2; exit 1
fi
cp -- "${tmp}/snapshot.qcow2" "${tmp}/corrupt.qcow2"
truncate -s 1024 "${tmp}/corrupt.qcow2"
if qemu-img check -q -f qcow2 "${tmp}/corrupt.qcow2" 2>/dev/null; then
  printf '%s\n' 'corrupt image unexpectedly accepted' >&2; exit 1
fi
actual=$("${tmp}/check" "${tmp}/snapshot.qcow2")
[[ ${actual} == "${digest}" ]]
boot read "${tmp}/snapshot.qcow2" on "${tmp}/read.log"
grep -Fxq 'DISK-PASS sentinel-restored' "${tmp}/read.log.clean"
actual=$("${tmp}/check" "${tmp}/snapshot.qcow2")
[[ ${actual} == "${digest}" ]]
printf 'DISK-PASS standalone sha256=%s\n' "${digest}"
printf '%s\n' 'DISK-PASS missing-and-corrupt-rejected'
