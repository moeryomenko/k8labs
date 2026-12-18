#!/usr/bin/env bash
# Opt-in disposable KVM qualification. Builds only in a private temporary root.
set -euo pipefail
if [[ ${K8LABS_LEGACY_QEMU:-} != 1 ]]; then
  printf '%s\n' 'Historical QEMU launcher: set K8LABS_LEGACY_QEMU=1 explicitly.' >&2
  exit 2
fi
if [[ ${K8LABS_KVM_TEST:-} != 1 ]]; then
  printf '%s\n' 'Set K8LABS_KVM_TEST=1 to run disposable local KVM qualification.' >&2
  exit 2
fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
kernel=${K8LABS_KVM_KERNEL:-/boot/vmlinuz-linux}
for tool in go gcc cpio find unshare timeout qemu-system-x86_64 sha256sum; do command -v "${tool}" >/dev/null; done
kernel_hash_line=$(sha256sum "${kernel}")
kernel_hash=${kernel_hash_line%% *}
if [[ -n ${K8LABS_KVM_KERNEL:-} ]]; then
  [[ ${kernel} = /* && -f ${kernel} && ! -L ${kernel} ]]
  [[ ${kernel_hash} == 401d38d12a7f7fc9f535f7f9597937aba00dc45545911aff3222d0e4ffd0cf8f ]]
fi
[[ -r ${kernel} && -r /dev/kvm && -w /dev/kvm ]]
printf 'KVM-KERNEL %s sha256=%s\n' "${kernel}" "${kernel_hash}"
unshare -Urn true
tmp=$(mktemp -d "${TMPDIR:-/tmp}/k8labs-kvm.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "${tmp}/root/proc" "${tmp}/root/sys" "${tmp}/root/dev" "${tmp}/root/state" "${tmp}/root/etc/k8labs"
chmod 700 "${tmp}/root/state"
printf 'k8labs-guest-test-v1\n' > "${tmp}/root/k8labs-kvm-disposable-v1"
cd "${repo}"
CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/init" ./tests/kvmguest/init
CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/k8labs-guest" ./cmd/k8labs-guest
CGO_ENABLED=0 go test -c -trimpath -o "${tmp}/root/ginkgo-test" ./tests/kvmguest/ginkgo
gcc -static -O2 -pthread research/sched-core-modes/experiments/cpu_burn.c -o "${tmp}/root/cpu_burn"
gcc -static -O2 research/sched-core-modes/experiments/wakeup_latency.c -o "${tmp}/root/wakeup_latency"
chmod 755 "${tmp}/root/init" "${tmp}/root/k8labs-guest" "${tmp}/root/cpu_burn"
(cd "${tmp}/root" && find . -print0 | cpio --null -o --quiet -H newc --owner=0:0 > "${tmp}/initramfs.cpio")
boot_count=2
boot_timeout=45
kernel_extra=''
if [[ ${K8LABS_KVM_MODES_SMOKE:-} == 1 ]]; then
  boot_count=1
  boot_timeout=90
  kernel_extra=' k8labs.modes=smoke-v1'
  compiler=$(gcc -dumpfullversion -dumpversion)
  printf 'KVM-SMOKE-COMPILER gcc=%s cpu_burn="-static -O2 -pthread" wakeup_latency="-static -O2"\n' "${compiler}"
fi
for ((run=1; run<=boot_count; run++)); do
  log="${tmp}/boot-${run}.log"
  if ! unshare -Urn timeout --signal=TERM --kill-after=5s "${boot_timeout}s" qemu-system-x86_64 \
      -accel kvm -cpu host -m 384M -smp 2 -nodefaults -no-reboot \
      -nic none -display none -monitor none -serial stdio \
      -kernel "${kernel}" -initrd "${tmp}/initramfs.cpio" \
      -append "console=ttyS0 panic=-1 quiet k8labs.disposable=guest-v1${kernel_extra}" > "${log}" 2>&1; then
    cat "${log}" 2>/dev/null || true
    exit 1
  fi
  tr -d '\r' < "${log}" > "${tmp}/clean-${run}"
  log="${tmp}/clean-${run}"
  cat "${log}"
  for marker in identity lifecycle interruption watchdog cgroup-restore S04 G04 GINKGO-TIMEOUT S05 five-modes all; do
    grep -Fxq "KVM-PASS ${marker}" "${log}"
  done
  if [[ ${K8LABS_KVM_MODES_SMOKE:-} == 1 ]]; then grep -Fxq 'KVM-PASS modes-smoke-20' "${log}"; fi
  if grep -q '^KVM-FAIL ' "${log}"; then exit 1; fi
  sed -n 's/^KVM-BOOT \([0-9a-f-]*\)\r\?$/\1/p' "${log}" > "${tmp}/id-${run}"
  count=$(wc -l < "${tmp}/id-${run}")
  [[ ${count} == 1 ]]
done
if ((boot_count == 2)); then
  if cmp -s "${tmp}/id-1" "${tmp}/id-2"; then printf '%s\n' 'Boot IDs did not change' >&2; exit 1; fi
  printf '%s\n' 'KVM-PASS distinct-boot-ids'
fi
