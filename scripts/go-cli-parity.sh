#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 1 ]]; then printf 'usage: %s K8LABS_BINARY\n' "$0" >&2; exit 2; fi
go_cli=$(realpath "$1")
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT
mkdir -p "${work}/home" "${work}/lab/build"
(cd "${repo}" && go build -o "${work}/cliparity" ./tests/cliparity)
cp "${repo}/k8labs.yaml" "${repo}/tests/cli-fixtures/versions.lock.yaml" "${work}/lab/"
cp -R "${repo}/capi" "${work}/lab/capi"
export HOME="${work}/home" XDG_CONFIG_HOME="${work}/home/config" XDG_CACHE_HOME="${work}/home/cache" XDG_STATE_HOME="${work}/home/state"
unset K8LABS_CACHE_ROOT || true
cd "${work}/lab"
normalize() {
  sed -E 's/[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?Z/<time>/g; s/duration_ms=[0-9]+/duration_ms=<duration>/g; s/"duration_ms":[0-9]+/"duration_ms":<duration>/g; s/"age_seconds": [0-9]+/"age_seconds": <age>/g' "$1"
}
case_no=0
compare() {
  case_no=$((case_no+1))
  local status=0
  "${go_cli}" "$@" >"${work}/go.out" 2>"${work}/go.err" || status=$?
  last_go_status=${status}
  normalize "${work}/go.out" >"${work}/go.norm.out"
  normalize "${work}/go.err" >"${work}/go.norm.err"
  if ! "${work}/cliparity" check "${repo}/tests/cli-fixtures/legacy.jsonl" "${case_no}" "${work}" "${status}" "$@"
  then printf 'FAIL %d: %s\n' "${case_no}" "$*" >&2; failures=$((failures+1)); else printf 'PASS %d: %s\n' "${case_no}" "$*"; fi
}
compare_failure() {
  compare "$@"
  if [[ ${last_go_status} -eq 0 ]]; then printf 'FAIL: expected rejection: %s\n' "$*" >&2; failures=$((failures+1)); fi
}
compare_image_json() {
  local kind=$1
  shift
  local go_status=0
  "${go_cli}" "$@" >"${work}/go.image" 2>"${work}/go.image.err" || go_status=$?
  if [[ ${go_status} -ne 0 ]] || ! "${work}/cliparity" image "${kind}" "${work}/go.image" "${PWD}"
  then
    printf 'FAIL intentional JSON correction: %s\n' "$*" >&2
    failures=$((failures+1))
  else
    printf 'PASS intentional JSON correction: %s\n' "$*"
  fi
}
failures=0
compare cache verify
compare cache verify --output json
compare cluster list
compare --quiet cluster list
compare cluster list --output json
compare cluster list --output bogus
compare --json cluster list
compare snapshot verify
compare snapshot verify missing
compare snapshot list
compare snapshot list --output json
compare image list
compare_image_json list image list --output json
compare image status
compare_image_json status image status --output json
compare cluster adopt no-such-lab
compare --json cache verify
compare --quiet cache verify
compare_image_json status --json image status
compare --json snapshot list
compare agent health
compare agent status
compare agent status --output json
compare --json agent status
compare --quiet agent health
compare --quiet validate
compare --quiet validate --output json
compare --quiet validate manifests
compare --quiet validate manifests --output json
compare --quiet validate --deep
compare --quiet validate --deep --output json
compare --quiet validate manifests --deep --output json
# Mutate copies only: the source configuration and fixture remain untouched.
mkdir -p "${work}/negative"
"${work}/cliparity" negative "${work}/negative"
for command in "cluster list" "cluster status" "cluster adopt missing" "snapshot list" "snapshot verify" "image list" "image status" "cache verify" "validate" "validate manifests"; do
  read -r -a words <<<"${command}"
  compare_failure --quiet --cluster missing "${words[@]}"
done
compare_failure --quiet --config "${work}/negative/missing.yaml" cluster list
for case_name in schema unknown default yaml empty bridge multiple; do
  compare_failure --quiet --config "${work}/negative/${case_name}.yaml" cluster list
done
for case_name in label class negative-replicas zero-machine wrong-version empty-selector wrong-image; do
  compare_failure --quiet validate manifests "${work}/negative/${case_name}.yaml"
  compare_failure --quiet validate manifests "${work}/negative/${case_name}.yaml" --output json
done
# Synthetic idle v2/v1 store: verify reads do not repair or alter files.
"${work}/cliparity" fixture "${HOME}"
snapshot="${HOME}/.local/state/k8labs/snapshots/k8labs/snapshots/2026-10-15T12-00-00Z"
(cd "${snapshot}" && sha256sum capi.json etcd.db journal.json kind.yaml metadata.json) >"${work}/before.sha256"
compare --quiet snapshot verify
compare --quiet --json snapshot list
mkdir "${HOME}/.local/state/k8labs/snapshots/k8labs/snapshots/proof"
if "${go_cli}" --quiet snapshot verify proof >"${work}/invalid.out" 2>"${work}/invalid.err"; then printf 'FAIL: invalid snapshot id accepted\n' >&2; failures=$((failures+1)); elif [[ -s "${work}/invalid.out" ]]; then printf 'FAIL: invalid snapshot id produced output\n' >&2; failures=$((failures+1)); else printf 'PASS: invalid snapshot id rejected\n'; fi
"${go_cli}" --quiet snapshot verify >"${work}/again.out" 2>"${work}/again.err" || failures=$((failures+1))
(cd "${snapshot}" && sha256sum capi.json etcd.db journal.json kind.yaml metadata.json) >"${work}/after.sha256"
if ! diff -u "${work}/before.sha256" "${work}/after.sha256"; then printf 'FAIL: snapshot files changed during idle handoff\n' >&2; failures=$((failures+1)); fi
# Extended offline parity fixtures: populated caches, snapshot states, images.
"${work}/cliparity" cache-fixture "${work}"
"${work}/cliparity" snapshot-fixture "${work}"
"${work}/cliparity" image-fixture "${work}"
compare --quiet --config "${work}/cache/valid.yaml" cache verify
compare --quiet --config "${work}/cache/valid.yaml" cache verify --output json
compare --quiet --json --config "${work}/cache/valid.yaml" cache verify
compare --quiet --config "${work}/cache/missing-artifact.yaml" cache verify
compare --quiet --config "${work}/cache/corrupt-artifact.yaml" cache verify
compare --quiet --config "${work}/cache/missing-metadata.yaml" cache verify
compare --quiet --config "${work}/cache/mismatch-inventory.yaml" cache verify
compare --quiet --config "${work}/cache/mismatch-inventory.yaml" cache verify --output json
compare --quiet --config "${work}/cache/bad-oci.yaml" cache verify
compare --quiet --config "${work}/cache/bad-complete.yaml" cache verify
compare_failure --quiet --config "${work}/cache/missing-lock.yaml" cache verify
compare_failure --quiet --cluster missing cache prune
compare_failure --quiet --cluster missing cache populate
compare cache verify --output bogus
compare --quiet --config "${work}/snapshots/valid.yaml" snapshot verify
compare --quiet --json --config "${work}/snapshots/valid.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/valid.yaml" snapshot list
compare --quiet --config "${work}/snapshots/valid.yaml" snapshot list --output json
compare_failure --quiet --config "${work}/snapshots/damaged.yaml" snapshot verify
compare_failure --quiet --json --config "${work}/snapshots/damaged.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/damaged.yaml" snapshot list
compare --quiet --config "${work}/snapshots/incomplete.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/failed-status.yaml" snapshot list --output json
compare_failure --quiet --config "${work}/snapshots/missing-file.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/missing-metadata.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/missing-journal.yaml" snapshot list --output json
compare_failure --quiet --config "${work}/snapshots/unrecorded.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/multi.yaml" snapshot list
compare --quiet --config "${work}/snapshots/dangling-overlay.yaml" snapshot list
compare snapshot list --output bogus
compare --quiet --config "${work}/images/present.yaml" image list
compare --quiet --config "${work}/images/present.yaml" image status
compare --quiet --config "${work}/images/partial.yaml" image status
compare_failure --quiet --config "${work}/images/missing.yaml" image list
compare --quiet --config "${work}/images/missing.yaml" image status
compare_failure --quiet --config "${work}/negative/cidr.yaml" cluster list
compare_failure --quiet --config "${work}/negative/gateway.yaml" cluster list
compare_failure --quiet --config "${work}/negative/dns.yaml" cluster list
compare_failure --quiet --config "${work}/negative/cidr.yaml" cache verify
compare cluster status --output bogus
compare image list --output bogus
compare image status --output bogus
if "${go_cli}" --quiet --config "${work}/images/nonregular.yaml" image list >"${work}/nonregular.out" 2>"${work}/nonregular.err"; then printf 'FAIL: non-regular image accepted\n' >&2; failures=$((failures+1)); elif [[ -s "${work}/nonregular.out" ]] || ! grep -q 'not a regular file' "${work}/nonregular.err"; then printf 'FAIL: non-regular image rejection is unsafe\n' >&2; failures=$((failures+1)); else printf 'PASS: non-regular image rejected\n'; fi
if ! "${go_cli}" --quiet --config "${work}/snapshots/dangling-current.yaml" snapshot list >"${work}/dangling.out" 2>"${work}/dangling.err" || ! grep -q 'dangling' "${work}/dangling.out" || [[ ! -L "${work}/snapshots/dangling-current/store/k8labs/current" ]]; then printf 'FAIL: dangling current link was not preserved\n' >&2; failures=$((failures+1)); else printf 'PASS: dangling current link preserved\n'; fi
# Second expansion: additional frozen offline parity fixtures.
compare --offline cluster list
compare --dry-run validate
compare --config k8labs.yaml --quiet cluster list
compare --quiet validate --output table
compare validate --output bogus
compare validate manifests --output bogus
compare --json snapshot list --output table
compare --json validate --output table
compare_failure --quiet --cluster missing agent health
compare_failure --quiet --cluster missing network status
for case_name in default-missing default-empty; do
	compare_failure --quiet --config "${work}/negative/${case_name}.yaml" cluster list
done
for case_name in retention-zero replicas-zero cp-cpu-zero timeout-zero namespace-empty manifest-missing; do
	compare_failure --quiet --config "${work}/negative/${case_name}.yaml" validate
done
for case_name in schema-v1 artifact-bad-sha artifact-http artifact-dup-path artifact-unsafe-path oci-bad-ref oci-bad-platform; do
	compare_failure --quiet --config "${work}/negative/lock-${case_name}-config.yaml" validate
done
mkdir -p "${work}/lab/validation-fixtures"
"${work}/cliparity" validation-fixture "${repo}/internal/validation/testdata/validation" "${work}/lab/validation-fixtures"
for fixture in bad-network dangling-template-ref image-mismatch missing-spec replica-mismatch version-drift; do
	compare --quiet validate manifests "${work}/lab/validation-fixtures/${fixture}.yaml"
	compare --quiet validate manifests "${work}/lab/validation-fixtures/${fixture}.yaml" --output json
done
compare --quiet validate manifests "${work}/lab/validation-fixtures/cluster.yaml"
compare --quiet validate manifests "${work}/lab/validation-fixtures/cluster.yaml" --output json
compare --quiet validate --manifest "${work}/lab/validation-fixtures/missing-spec.yaml"
compare --quiet validate --manifest "${work}/lab/validation-fixtures/cluster.yaml" --output json
for variant in lock-missing checksums-bad artifacts-extra-field oci-metadata-wrong-ref complete-artifact-count layout-wrong-version index-missing index-two-manifests index-wrong-digest manifest-blob-missing manifest-blob-corrupt layer-missing layer-corrupt; do
	compare --quiet --config "${work}/cache/${variant}.yaml" cache verify
done
compare --quiet --config "${work}/images/empty.yaml" image list
compare --quiet --config "${work}/images/ignored.yaml" image list
compare --quiet --config "${work}/images/base-only.yaml" image status
compare --quiet --config "${work}/images/zero.yaml" image list
compare --quiet --config "${work}/snapshots/overlay-pin.yaml" snapshot list
compare --quiet --config "${work}/snapshots/overlay-pin.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/overlay-metadata-pin.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/overlay-short-qcow.yaml" snapshot list
compare --quiet --config "${work}/snapshots/overlay-weird-name.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/orphan.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/orphan.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/empty-dir.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/empty-dir.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/schema-v1.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/schema-v3.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/kind-cluster-empty.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/files-empty.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/files-dup.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/metadata-id-special.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/pki-valid.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/pki-not-recorded.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/vmdisk-valid.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/vmdisk-bad-name.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/journal-phase-failed.yaml" snapshot list
compare --quiet --config "${work}/snapshots/journal-complete-last-not.yaml" snapshot list --output json
compare --quiet --config "${work}/snapshots/journal-schema-v2.yaml" snapshot verify
compare --quiet --config "${work}/snapshots/no-current.yaml" snapshot list
compare --quiet --config "${work}/snapshots/multi-damage.yaml" snapshot list
compare --quiet --config "${work}/snapshots/multi.yaml" snapshot list --output json
if [[ ${case_no} -ne 188 ]]; then printf 'FAIL: expected 188 golden checks, got %d\n' "${case_no}" >&2; failures=$((failures+1)); fi
if (( failures )); then printf '%d parity case(s) failed\n' "${failures}" >&2; exit 1; fi
