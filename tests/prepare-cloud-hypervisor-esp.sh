#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")/.." && pwd -P)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp}"' EXIT
script="${root}/scripts/prepare-cloud-hypervisor-esp.sh"
digest=$(printf '%064d' 0)
touch "${tmp}/source.raw"
ln -s "${tmp}/source.raw" "${tmp}/linked.raw"
printf 'existing output\n' >"${tmp}/existing.raw"
reject() {
  if "${script}" "$1" "$2" "$3" >/dev/null 2>&1; then
    printf '%s\n' 'ESP preparation accepted an unsafe input' >&2
    exit 1
  fi
}
reject "${tmp}/source.raw" "${digest}" "${tmp}/existing.raw"
reject "${tmp}/linked.raw" "${digest}" "${tmp}/new.raw"
reject "${tmp}/source.raw" bad-digest "${tmp}/new.raw"
reject "${tmp}/source.raw" "${digest}" "${tmp}/new.raw"
[[ $(<"${tmp}/existing.raw") == 'existing output' && ! -e ${tmp}/new.raw ]]
