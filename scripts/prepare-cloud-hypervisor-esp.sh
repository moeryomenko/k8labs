#!/usr/bin/env bash
# Expand the ESP on the reviewed Fedora raw image without attaching a disk.
set -euo pipefail
umask 077
if [[ $# != 3 ]]; then
  printf '%s\n' 'Usage: prepare-cloud-hypervisor-esp.sh SOURCE.raw SOURCE_SHA256 OUTPUT.raw' >&2
  exit 2
fi
source_image=$1
expected=$2
output=$3
[[ ${source_image} = /* && -f ${source_image} && ! -L ${source_image} && ${expected} =~ ^[0-9a-f]{64}$ ]]
[[ ${output} = /* && ! -e ${output} && ! -L ${output} ]]
parent=$(cd -- "$(dirname -- "${output}")" && pwd -P)
[[ $(stat -c '%u:%a' "${parent}") == "$(id -u):700" ]]
[[ $(stat -c %s "${source_image}") == 25769803776 ]]
work=$(mktemp -d "${parent}/.esp.XXXXXXXX")
trap 'rm -rf -- "${work}"' EXIT
sha_matches() {
  local sum
  sum=$(sha256sum <"$1")
  [[ ${sum%% *} == "$2" ]]
}
sha_matches "${source_image}" "${expected}"
# Validate all the source partition identities and geometry before copying.
sfdisk --json "${source_image}" | jq -e '
  .partitiontable as $d |
  $d.label == "gpt" and $d.sectorsize == 512 and
  $d.id == "3B47864F-29E3-4A9B-8CE0-9F40F53837E4" and
  [ $d.partitions[] | [.start, .size, .type, .uuid] ] == [
    [2048, 4096, "21686148-6449-6E6F-744E-656564454649", "59F7F11B-4B54-4A41-A1F6-D027CEEE18CB"],
    [6144, 204800, "C12A7328-F81F-11D2-BA4B-00A0C93EC93B", "76CE3298-5F3F-4A2B-A939-4DF6E5041F21"],
    [210944, 10274783, "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709", "456C62B1-503B-44DD-B15A-DE549AAE226E"]
  ]' >/dev/null
old_esp="${work}/old-esp"
esp="${work}/new-esp"
target="${work}/fedora.raw"
dd if="${source_image}" of="${old_esp}" bs=512 skip=6144 count=204800 status=none
[[ $(blkid -p -s UUID -o value "${old_esp}") == 5BCC-12A9 ]]
[[ $(blkid -p -s TYPE -o value "${old_esp}") == vfat ]]
truncate -s 256M "${esp}"
mkfs.vfat -F 32 -h 6144 -i 5BCC12A9 -n EFI "${esp}"
mcopy -smp -i "${old_esp}" ::/EFI "${work}"
mcopy -smp -i "${esp}" "${work}/EFI" ::/
verify_enlarged_efi_partition() {
  local destination=${work}/efi-check
  mkdir "${destination}"
  mcopy -smp -i "${esp}" ::/EFI "${destination}"
  diff -r -- "${work}/EFI" "${destination}/EFI"
  [[ $(blkid -p -s UUID -o value "${esp}") == 5BCC-12A9 ]]
  fsck.vfat -n "${esp}"
}
verify_enlarged_efi_partition
truncate -s 24G "${target}"
sfdisk --no-reread --no-tell-kernel "${target}" <<'PARTITIONS'
label: gpt
label-id: 3B47864F-29E3-4A9B-8CE0-9F40F53837E4
unit: sectors

start=2048, size=4096, type=21686148-6449-6E6F-744E-656564454649, uuid=59F7F11B-4B54-4A41-A1F6-D027CEEE18CB, name="p.legacy"
start=6144, size=524288, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B, uuid=76CE3298-5F3F-4A2B-A939-4DF6E5041F21, name="p.UEFI"
start=530432, size=10274783, type=4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709, uuid=456C62B1-503B-44DD-B15A-DE549AAE226E, name="p.lxroot"
PARTITIONS
dd if="${source_image}" of="${target}" bs=1M iflag=skip_bytes,count_bytes oflag=seek_bytes skip=$((2048 * 512)) seek=$((2048 * 512)) count=$((4096 * 512)) conv=notrunc,sparse status=none
dd if="${esp}" of="${target}" bs=1M oflag=seek_bytes seek=$((6144 * 512)) conv=notrunc,sparse status=none
dd if="${source_image}" of="${target}" bs=1M iflag=skip_bytes,count_bytes oflag=seek_bytes skip=$((210944 * 512)) seek=$((530432 * 512)) count=$((10274783 * 512)) conv=notrunc,sparse status=none
cmp -n $((4096 * 512)) -i $((2048 * 512)) "${source_image}" "${target}"
cmp -n $((524288 * 512)) -i "0:$((6144 * 512))" "${esp}" "${target}"
cmp -n $((10274783 * 512)) -i "$((210944 * 512)):$((530432 * 512))" "${source_image}" "${target}"
sfdisk --verify "${target}"
sha_matches "${source_image}" "${expected}"
sum=$(sha256sum <"${target}")
sync -f "${target}"
ln -T -- "${target}" "${output}"
printf '%s  %s\n' "${sum%% *}" "${output}"
