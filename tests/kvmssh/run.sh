#!/usr/bin/env bash
# Isolated, opt-in SSH guest qualification; no host network or host keys.
set -euo pipefail
if [[ ${K8LABS_LEGACY_QEMU:-} != 1 ]]; then
  printf '%s\n' 'Historical QEMU launcher: set K8LABS_LEGACY_QEMU=1 explicitly.' >&2
  exit 2
fi
unset SSH_AUTH_SOCK SSH_AGENT_PID SSH_ASKPASS
if [[ ${K8LABS_KVM_SSH_TEST:-} != 1 ]]; then
  printf '%s\n' 'Set K8LABS_KVM_SSH_TEST=1 for disposable SSH qualification.' >&2
  exit 2
fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
base=${K8LABS_KVM_SSH_BASE:?set K8LABS_KVM_SSH_BASE to the pinned Fedora base image}
for tool in go gcc qemu-system-x86_64 qemu-img ssh ssh-keygen xorriso unshare ip timeout sha256sum; do command -v "${tool}" >/dev/null; done
[[ ${base} = /* && -f ${base} && ! -L ${base} && -r /dev/kvm && -w /dev/kvm ]]
base_line=$(sha256sum "${base}")
base_hash=${base_line%% *}
[[ ${base_hash} == 28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f ]]
unshare -Urn true
tmp=$(mktemp -d /tmp/k8labs-kvm-ssh.XXXXXXXX)
trap 'rm -rf -- "${tmp}"' EXIT
cd "${repo}"
CGO_ENABLED=0 go build -trimpath -o "${tmp}/helper" ./cmd/k8labs-guest
CGO_ENABLED=0 go build -trimpath -o "${tmp}/seed" ./tests/kvmssh/seed
CGO_ENABLED=0 go build -trimpath -o "${tmp}/client-run" ./tests/kvmssh/client
gcc -static -O2 -pthread research/sched-core-modes/experiments/cpu_burn.c -o "${tmp}/cpu_burn"
digest_line=$(sha256sum "${tmp}/cpu_burn")
printf '%s\n' "${digest_line%% *}" > "${tmp}/digest"
ssh-keygen -q -t ed25519 -N '' -f "${tmp}/client"
ssh-keygen -q -t ed25519 -N '' -f "${tmp}/host"
ssh-keygen -q -t ed25519 -N '' -f "${tmp}/wrong"
wrong_pub=$(cat "${tmp}/wrong.pub")
printf '127.0.0.1 %s\n' "${wrong_pub}" > "${tmp}/wrong_known_hosts"
"${tmp}/seed" "${tmp}"
xorriso -as mkisofs -quiet -output "${tmp}/seed.iso" -volid cidata -joliet -rock "${tmp}/user-data" "${tmp}/meta-data"
qemu-img create -q -f qcow2 -F qcow2 -b "${base}" "${tmp}/overlay.qcow2"
K8LABS_PARENT_NETNS=$(readlink /proc/self/ns/net)
export K8LABS_PARENT_NETNS
unshare -Urn timeout --signal=TERM --kill-after=5s 240s bash "${repo}/tests/kvmssh/namespace.sh" "${tmp}"
after_line=$(sha256sum "${base}")
[[ ${after_line%% *} == "${base_hash}" ]]
printf '%s\n' 'KVMSSH-PASS base-unchanged'
