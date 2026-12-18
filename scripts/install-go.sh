#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 1 || -z $1 ]]; then
  printf 'usage: %s PREFIX\n' "$0" >&2
  exit 2
fi
root="$(cd "$(dirname "$0")/.." && pwd)"
prefix=$1
for dir in "${prefix}" "${prefix}/bin" "${prefix}/share" "${prefix}/share/k8labs"; do
  if [[ -L ${dir} ]]; then printf 'refusing symlink directory: %s\n' "${dir}" >&2; exit 1; fi
done
targets=(bin/k8labs bin/k8labs-guest bin/k8labs-experiments.test share/k8labs/versions.lock.yaml share/k8labs/release.json share/k8labs/SHA256SUMS)
existing=0
for target in "${targets[@]}"; do
  if [[ -L ${prefix}/${target} ]]; then printf 'refusing symlink install target: %s\n' "${prefix}/${target}" >&2; exit 1; fi
  if [[ -e ${prefix}/${target} ]]; then
    [[ -f ${prefix}/${target} ]] || { printf 'refusing nonregular install target: %s\n' "${prefix}/${target}" >&2; exit 1; }
    existing=$((existing+1))
  fi
done
if (( existing != 0 && existing != ${#targets[@]} )); then printf 'refusing incomplete existing installation\n' >&2; exit 1; fi
mkdir -p "${prefix}"
prefix="$(cd "${prefix}" && pwd)"
tmp=$(mktemp -d)
trap 'rm -rf "${tmp}"' EXIT
mkdir -p "${tmp}/bin" "${tmp}/share/k8labs"
cd "${root}"
export GOFLAGS=-mod=readonly
go build -trimpath -o "${tmp}/bin/k8labs" ./cmd/k8labs
go build -trimpath -o "${tmp}/bin/k8labs-guest" ./cmd/k8labs-guest
go test -trimpath -c -o "${tmp}/bin/k8labs-experiments.test" ./experiments/suite
"${tmp}/bin/k8labs" --version >"${tmp}/share/k8labs/release.json"
"${tmp}/bin/k8labs-guest" --version >"${tmp}/guest-release.json"
"${tmp}/bin/k8labs-experiments.test" --version >"${tmp}/suite-release.json"
cmp "${tmp}/share/k8labs/release.json" "${tmp}/guest-release.json"
cmp "${tmp}/share/k8labs/release.json" "${tmp}/suite-release.json"
cp versions.lock.yaml "${tmp}/share/k8labs/versions.lock.yaml"
(cd "${tmp}" && sha256sum bin/k8labs bin/k8labs-guest bin/k8labs-experiments.test share/k8labs/versions.lock.yaml share/k8labs/release.json > share/k8labs/SHA256SUMS)
targets=(bin/k8labs bin/k8labs-guest bin/k8labs-experiments.test share/k8labs/versions.lock.yaml share/k8labs/release.json share/k8labs/SHA256SUMS)
existing=0
for target in "${targets[@]}"; do
  if [[ -L ${prefix}/${target} ]]; then printf 'refusing symlink install target: %s\n' "${prefix}/${target}" >&2; exit 1; fi
  if [[ -e ${prefix}/${target} ]]; then
    [[ -f ${prefix}/${target} ]] || { printf 'refusing nonregular install target: %s\n' "${prefix}/${target}" >&2; exit 1; }
    existing=$((existing+1))
  fi
done
if (( existing != 0 )); then
  if (( existing != ${#targets[@]} )); then printf 'refusing incomplete existing installation\n' >&2; exit 1; fi
  for target in "${targets[@]}"; do
    mode=644
    if [[ ${target} == bin/* ]]; then mode=755; fi
    actual_mode=$(stat -c '%a' "${prefix}/${target}")
    if [[ ${actual_mode} != "${mode}" ]] || ! cmp -s "${tmp}/${target}" "${prefix}/${target}"; then printf 'refusing changed install target: %s\n' "${prefix}/${target}" >&2; exit 1; fi
  done
  printf 'installation already matches: %s\n' "${prefix}"
  exit 0
fi
mkdir -p "${prefix}/bin" "${prefix}/share/k8labs"
for target in "${targets[@]}"; do
  mode=0644
  if [[ ${target} == bin/* ]]; then mode=0755; fi
  install -m "${mode}" "${tmp}/${target}" "${prefix}/${target}"
done
