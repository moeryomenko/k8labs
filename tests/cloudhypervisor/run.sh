#!/usr/bin/env bash
# Opt-in isolated, diskless Cloud Hypervisor guest qualification.
set -euo pipefail
if [[ ${K8LABS_CH_TEST:-} != 1 ]]; then
  printf '%s\n' 'Set K8LABS_CH_TEST=1 to run disposable Cloud Hypervisor qualification.' >&2
  exit 2
fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
kernel=${K8LABS_CH_KERNEL:?absolute pinned Fedora kernel image required}
hypervisor=${K8LABS_CH_BINARY:?absolute pinned cloud-hypervisor binary required}
for tool in go gcc cpio find unshare timeout sha256sum dd zstd; do command -v "${tool}" >/dev/null; done
# shellcheck source=tests/cloudhypervisor/common.sh
source "${repo}/tests/cloudhypervisor/common.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/k8labs-ch.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
chmod 700 "${tmp}"
ch_prepare
mkdir -p "${tmp}/root/proc" "${tmp}/root/sys" "${tmp}/root/dev" "${tmp}/root/state" "${tmp}/root/etc/k8labs"
chmod 700 "${tmp}/root/state"
printf 'k8labs-guest-test-v1\n' > "${tmp}/root/k8labs-kvm-disposable-v1"
cd "${repo}"
CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/init" ./tests/kvmguest/init
CGO_ENABLED=0 go build -trimpath -o "${tmp}/root/k8labs-guest" ./cmd/k8labs-guest
CGO_ENABLED=0 go test -c -trimpath -o "${tmp}/root/ginkgo-test" ./tests/kvmguest/ginkgo
gcc -static -O2 -pthread research/sched-core-modes/experiments/cpu_burn.c -o "${tmp}/root/cpu_burn"
gcc -static -O2 research/sched-core-modes/experiments/wakeup_latency.c -o "${tmp}/root/wakeup_latency"
(cd "${tmp}/root" && find . -print0 | cpio --null -o --quiet -H newc --owner=0:0 > "${tmp}/initramfs.cpio")
boot_count=2
cmdline='k8labs.disposable=guest-v1'
if [[ ${K8LABS_KVM_MODES_SMOKE:-} == 1 ]]; then
  boot_count=1
  cmdline+=' k8labs.modes=smoke-v1'
  compiler=$(gcc -dumpfullversion -dumpversion)
  printf 'KVM-SMOKE-COMPILER gcc=%s cpu_burn="-static -O2 -pthread" wakeup_latency="-static -O2"\n' "${compiler}"
fi
for ((run=1; run<=boot_count; run++)); do
  log="${tmp}/boot-${run}.log"
  ch_boot "${log}" "${cmdline}"
  log="${log}.clean"
  for marker in identity lifecycle interruption watchdog lost-start-reply cgroup-restore S04 G04 GINKGO-TIMEOUT S05 five-modes all; do
    grep -Fxq "KVM-PASS ${marker}" "${log}"
  done
  if ((boot_count == 1)); then grep -Fxq 'KVM-PASS modes-smoke-20' "${log}"; fi
  if grep -q '^KVM-FAIL ' "${log}"; then exit 1; fi
  sed -n 's/^KVM-BOOT \([0-9a-f-]*\)$/\1/p' "${log}" > "${tmp}/id-${run}"
  count=$(wc -l < "${tmp}/id-${run}")
  [[ ${count} == 1 ]]
done
if ((boot_count == 2)); then
  if cmp -s "${tmp}/id-1" "${tmp}/id-2"; then printf '%s\n' 'Boot IDs did not change' >&2; exit 1; fi
  printf '%s\n' 'CH-PASS distinct-boot-ids'
fi
