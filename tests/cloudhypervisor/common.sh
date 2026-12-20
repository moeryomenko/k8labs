#!/usr/bin/env bash
# Sourced by the two isolated test entry points; no VM starts on sourcing.
ch_prepare() {
  local digest
  [[ ${kernel} = /* && -f ${kernel} && ! -L ${kernel} ]] || return 1
  [[ ${hypervisor} = /* && -f ${hypervisor} && ! -L ${hypervisor} && -x ${hypervisor} ]] || return 1
  [[ -r /dev/kvm && -w /dev/kvm ]] || return 1
  cp -- "${kernel}" "${tmp}/input-kernel" || return 1
  cp -- "${hypervisor}" "${tmp}/cloud-hypervisor" || return 1
  kernel="${tmp}/input-kernel"
  hypervisor="${tmp}/cloud-hypervisor"
  digest=$(sha256sum "${kernel}") || return 1
  [[ ${digest%% *} == 401d38d12a7f7fc9f535f7f9597937aba00dc45545911aff3222d0e4ffd0cf8f ]] || return 1
  digest=$(sha256sum "${hypervisor}") || return 1
  case "${digest%% *}" in
    815d922172aba26f320d1b83f32eff371307bf031b6506f87b98f66824d3ddc0|3783e06c2b40baa7316b99d0959ba80aae33e9f4528026c187b428bbdbdce19f) ;;
    *) return 1 ;;
  esac
  unshare -Urn --pid --fork --kill-child true || return 1
  # Fixed offset and frame length in the verified Fedora bzImage.
  dd if="${kernel}" of="${tmp}/kernel.zst" iflag=skip_bytes,count_bytes skip=21196 count=18963114 bs=1M status=none || return 1
  zstd -d -q -c "${tmp}/kernel.zst" > "${tmp}/vmlinux" || return 1
  digest=$(sha256sum "${tmp}/vmlinux") || return 1
  [[ ${digest%% *} == 87accf6b75da8251f30d6c8c8e178982e257c649ec66aad27c65acc396e66fa5 ]] || return 1
  printf '%s\n' 'CH-INPUT verified hypervisor, bzImage and PVH ELF'
}

ch_boot() {
  local log=$1 cmdline=$2
  shift 2
  if ! unshare -Urn --pid --fork --kill-child timeout --signal=TERM --kill-after=5s 90s "${hypervisor}" \
      --cpus boot=2 --memory size=384M --console off --serial "file=${log}" \
      --kernel "${tmp}/vmlinux" --initramfs "${tmp}/initramfs.cpio" \
      --cmdline "console=ttyS0 panic=-1 quiet ${cmdline}" "$@"; then
    cat "${log}" 2>/dev/null || true
    return 1
  fi
  tr -d '\r' < "${log}" > "${log}.clean"
  cat "${log}.clean"
}
