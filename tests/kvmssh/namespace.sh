#!/usr/bin/env bash
set -euo pipefail
unset SSH_AUTH_SOCK SSH_AGENT_PID SSH_ASKPASS
[[ ${K8LABS_KVM_SSH_TEST:-} == 1 && -n ${K8LABS_PARENT_NETNS:-} ]]
[[ $# == 1 && $1 = /tmp/k8labs-kvm-ssh.* && -d $1 ]]
tmp=$1
current_net=$(readlink /proc/self/ns/net)
[[ ${current_net} != "${K8LABS_PARENT_NETNS}" ]]
links=$(ip -o link show)
count=$(printf '%s\n' "${links}" | wc -l)
[[ ${count} == 1 && ${links} == *' lo:'* ]]
ip link set lo up
qemu-system-x86_64 -accel kvm -cpu host -m 2048M -smp 2 -nodefaults -no-reboot \
  -display none -monitor none -serial "file:${tmp}/serial.log" \
  -drive "file=${tmp}/overlay.qcow2,if=none,id=osdisk,format=qcow2" \
  -device virtio-blk-pci,drive=osdisk \
  -drive "file=${tmp}/seed.iso,if=none,id=seed,format=raw,readonly=on" \
  -device virtio-blk-pci,drive=seed \
  -netdev 'user,id=net0,restrict=on,hostfwd=tcp:127.0.0.1:22-:22' \
  -device virtio-net-pci,netdev=net0 > "${tmp}/qemu.log" 2>&1 &
qemu_pid=$!
trap 'kill "${qemu_pid}" 2>/dev/null || true; wait "${qemu_pid}" 2>/dev/null || true' EXIT
if ! "${tmp}/client-run" "${tmp}" "${qemu_pid}"; then
  printf '%s\n' 'Disposable guest did not pass; console output withheld.' >&2
  exit 1
fi
