#!/usr/bin/env bash
# Runs only in the specifically marked disposable VM.
set -euo pipefail
if [[ ! -f /etc/k8labs-single-disposable ]]; then
  printf '%s\n' 'Refusing to run outside the disposable single-cluster VM.' >&2
  exit 2
fi
if ! serial=$(cat /sys/class/dmi/id/product_serial 2>/dev/null) || [[ ${serial} != K8LABS-SINGLE-DISPOSABLE-v1 ]]; then
  printf '%s\n' 'Refusing to run outside the disposable single-cluster VM.' >&2
  exit 2
fi
serial_evidence=0
evidence_spool=''
if [[ -e /etc/k8labs-single-transport ]]; then
  [[ -f /etc/k8labs-single-transport && ! -L /etc/k8labs-single-transport ]]
  [[ $(cat /etc/k8labs-single-transport) == cloud-hypervisor-serial-v1 ]]
  # Opening the serial login console before getty takes ownership can leave
  # a hung-up descriptor. Spool locally and reopen the device for export.
  evidence_spool=$(mktemp /run/k8labs-evidence.XXXXXXXX)
  exec > "${evidence_spool}" 2>&1
  serial_evidence=1
else
  exec > /dev/ttyS1 2>&1
fi
boot_id=$(cat /proc/sys/kernel/random/boot_id)
kernel_release=$(uname -r)
[[ ${boot_id} =~ ^[0-9a-f-]{36}$ && -n ${kernel_release} ]]
printf 'SINGLE-INFO boot=%s kernel=%s\n' "${boot_id}" "${kernel_release}"
unset KUBECONFIG DOCKER_HOST DOCKER_CONFIG SSH_AUTH_SOCK SSH_AGENT_PID SSH_ASKPASS
work=/run/k8labs
export PATH="${work}/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export DOCKER_HOST="unix://${work}/docker.sock"
export KUBECONFIG="${work}/kubeconfig"
export KIND_EXPERIMENTAL_PROVIDER=docker
created=0
daemon_pid=''
qualification_finished=0
stage=mount
docker_stage_marker() {
  if (( serial_evidence )); then
    printf '\nSINGLE-DIAG docker-%s\n' "$1" > /dev/ttyS0 || true
  fi
}

finish() {
  local status=$?
  local cleanup_ok=1
  trap - EXIT
  if (( serial_evidence && status != 0 )); then
    printf '\nSINGLE-DIAG failure-stage=%s status=%s\n' "${stage}" "${status}" > /dev/ttyS0 || true
  fi
  if (( created )); then
    if ! timeout 120s kind delete cluster --name k8labs-single > "${work}/delete.log" 2>&1; then cleanup_ok=0; fi
    if remaining=$(timeout 10s kind get clusters 2>/dev/null); then
      [[ -z ${remaining} ]] || cleanup_ok=0
    else cleanup_ok=0; fi
    if residual=$(timeout 10s docker ps -aq --filter label=io.x-k8s.kind.cluster=k8labs-single); then
      [[ -z ${residual} ]] || cleanup_ok=0
    else cleanup_ok=0; fi
    if (( cleanup_ok )); then printf '%s\n' 'SINGLE-PASS cluster-deleted'; else status=1; fi
  fi
  if (( created && cleanup_ok && qualification_finished )); then
    set +e
    export_artifacts "${status}"
    export_status=$?
    set -e
    if (( export_status != 0 )); then stage=artifact-export; printf '%s\n' 'SINGLE-ERROR artifact-export'; status=1; fi
  fi
  if [[ -n ${daemon_pid} ]]; then kill "${daemon_pid}" 2>/dev/null || true; wait "${daemon_pid}" 2>/dev/null || true; fi
  sync
  if (( status == 0 )); then printf '%s\n' 'SINGLE-PASS complete'; else printf 'SINGLE-FAIL stage=%s status=%s\n' "${stage}" "${status}"; fi
  # Leave the serial console time to deliver the final marker before poweroff.
  if (( serial_evidence )); then
    LC_ALL=C grep -aE '^SINGLE-(ARTIFACT|PASS|FAIL|ERROR|INFO) ' "${evidence_spool}" > /dev/ttyS0 || true
    rm -f -- "${evidence_spool}"
    sleep 1
  fi
  poweroff -f
}
export_artifacts() {
  local status=$1 rel file size payload hashline digest
  local files=()
  if (( status == 0 )); then
    files=(result.json binding.json least/observations.json most/observations.json least/pods-journal.json most/pods-journal.json least/ready.json most/ready.json least/pods-intent.json most/pods-intent.json)
    [[ -d ${work}/artifacts/least && ! -L ${work}/artifacts/least && -d ${work}/artifacts/most && ! -L ${work}/artifacts/most ]] || return 1
  elif [[ -f ${work}/artifacts/failure.json && ! -L ${work}/artifacts/failure.json ]]; then
    files=(failure.json)
  else
    return 0
  fi
  for rel in "${files[@]}"; do
    file=${work}/artifacts/${rel}
    [[ -f ${file} && ! -L ${file} ]] || return 1
    size=$(stat -c %s "${file}") || return 1
    (( size > 0 && size <= 1048576 )) || return 1
    if grep -Eiq '"(token|kubeconfig|password|authorization|client-key-data|client-certificate-data|certificate-authority-data|private_key)"|-----BEGIN .*PRIVATE KEY-----|Bearer ' "${file}"; then return 1; fi
  done
  for rel in "${files[@]}"; do
    payload=$(base64 -w0 "${work}/artifacts/${rel}") || return 1
    hashline=$(sha256sum "${work}/artifacts/${rel}") || return 1
    digest=${hashline%% *}
    printf 'SINGLE-ARTIFACT %s %s %s\n' "${rel}" "${digest}" "${payload}" || return 1
  done
  printf '%s\n' 'SINGLE-PASS artifact-export' || return 1
}
trap finish EXIT
mkdir -p "${work}" /mnt/k8labs-bundle
mount -t iso9660 -o ro /dev/disk/by-label/K8LABS_BUNDLE /mnt/k8labs-bundle
bundle=/mnt/k8labs-bundle
mode=$(cat "${bundle}/mode")
[[ ${mode} == probe || ${mode} == cluster ]]
verify_file() { local line; line=$(sha256sum "$1"); [[ ${line%% *} == "$2" ]]; }
stage='bundle-verify'
count=$(wc -l < /etc/k8labs-single-classifier.sha256)
[[ ${count} -eq 2 ]]
index=0
while read -r digest name; do
  [[ ${digest} =~ ^[0-9a-f]{64}$ ]]
  if (( index == 0 )); then [[ ${name} == classify.sh ]]; else [[ ${name} == classifier ]]; fi
  index=$((index+1))
done < /etc/k8labs-single-classifier.sha256
(cd "${bundle}" && sha256sum -c /etc/k8labs-single-classifier.sha256 >/dev/null)
verify_file "${bundle}/docker.tgz" ea90cfd12e1eeb12aa1c971741adb8bd4ed88e2a574eaac13f5029a1dbc6300d
verify_file "${bundle}/kind" aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
verify_file "${bundle}/kubectl" 6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f
verify_file "${bundle}/scheduler" b9c0b12b99d0eeddf85f0a2318868dca88b0de5fa50826a96b5a53e9e6a00132
verify_file "${bundle}/rpms/SHA256SUMS" ec3bd9c51154f5d3cfaaaf4cfdc2e980029328d8183500853ed55c88f0090aa7
if [[ ${mode} == cluster ]]; then
  verify_file "${bundle}/node.tar" 65746145db26f65626c7bec895bac04f0b8e5d20273a4c018c6d29d49c03fd5b
  testsha=$(cat "${bundle}/test.sha256")
  [[ ${testsha} =~ ^[0-9a-f]{64}$ ]]
  verify_file "${bundle}/testbin" "${testsha}"
fi
stage=rpms-verify
cd "${bundle}/rpms"
sha256sum -c SHA256SUMS > "${work}/rpm-hashes.log" 2>&1
rpm --import /etc/pki/rpm-gpg/RPM-GPG-KEY-fedora-44-primary
to_install=()
for package in ./*.rpm; do
  signature=$(rpmkeys --checksig "${package}")
  [[ ${signature} == *'signatures OK' ]]
  package_name=$(rpm -qp --queryformat '%{NAME}' "${package}")
  if ! rpm -q --quiet "${package_name}"; then to_install+=("${package}"); fi
done
stage=rpms-install
if ((${#to_install[@]} > 0)) && ! timeout 120s rpm -Uvh "${to_install[@]}" > "${work}/rpm-install.log" 2>&1; then
  printf '%s\n' 'SINGLE-ERROR offline-rpm-dependencies'
  exit 1
fi
cd /
mkdir -p "${work}/bin" /var/lib/k8labs-single/docker
stage=tools-extract
tar -xzf "${bundle}/docker.tgz" -C "${work}/bin" --strip-components=1
install -m 0755 "${bundle}/kind" "${work}/bin/kind"
install -m 0755 "${bundle}/kubectl" "${work}/bin/kubectl"
install -m 0755 "${bundle}/scheduler" "${work}/kube-scheduler"
stage=tools-kind
kind_version=$(kind version)
stage=tools-kubectl
kubectl_version=$(kubectl version --client -o json)
[[ ${kind_version} == *v0.33.0* ]]
[[ ${kubectl_version} == *v1.37.0* ]]
stage=tools-iptables
for tool in iptables iptables-save iptables-restore ip6tables ip6tables-save ip6tables-restore; do
  case "${tool}" in
    *-save) target="${tool%-save}-nft-save" ;;
    *-restore) target="${tool%-restore}-nft-restore" ;;
    *) target="${tool}-nft" ;;
  esac
  [[ -x /usr/bin/${target} ]]
  ln -s "/usr/bin/${target}" "${work}/bin/${tool}"
done
iptables --version >/dev/null
printf '%s\n' 'SINGLE-PASS tools'
stage=docker-start
docker_stage_marker start
dockerd --host="${DOCKER_HOST}" --data-root=/var/lib/k8labs-single/docker --exec-root="${work}/docker-exec" --pidfile="${work}/dockerd.pid" > "${work}/dockerd.log" 2>&1 &
daemon_pid=$!
stage=docker-ready
docker_stage_marker waiting
ready=0
docker_deadline=$((SECONDS + 120))
while (( SECONDS < docker_deadline )); do
  if timeout 3s docker info >/dev/null 2>&1; then ready=1; break; fi
  kill -0 "${daemon_pid}" 2>/dev/null || break
  sleep 1
done
if [[ ${ready} != 1 ]]; then
  docker_stage_marker failed
  if grep -qi 'iptables' "${work}/dockerd.log"; then printf '%s\n' 'SINGLE-ERROR docker-iptables'; fi
  if grep -qi 'cgroup' "${work}/dockerd.log"; then printf '%s\n' 'SINGLE-ERROR docker-cgroup'; fi
  if grep -qi 'overlay' "${work}/dockerd.log"; then printf '%s\n' 'SINGLE-ERROR docker-overlay'; fi
  printf '%s\n' 'SINGLE-ERROR docker-not-ready'
  exit 1
fi
docker_stage_marker ready
printf '%s\n' 'SINGLE-PASS private-docker'
if [[ ${mode} == probe ]]; then
  stage=network-probe
  network_id=$(docker network create --driver bridge k8labs-probe)
  docker network inspect "${network_id}" >/dev/null
  docker network rm "${network_id}" >/dev/null
  printf '%s\n' 'SINGLE-PASS guest-bridge'
  printf '%s\n' 'SINGLE-PASS probe-no-cluster'
  exit 0
fi
stage=docker-empty
existing=$(docker ps -aq)
[[ -z ${existing} ]]
stage=load-node
docker load -i "${bundle}/node.tar" >/dev/null
image_id=$(docker image inspect --format '{{.Id}}' kindest/node:v1.37.0)
[[ ${image_id} == sha256:24f646398ba8fe575fbdcf6f48831e3a88d0853da8ecc9d2774168070e5a3bea ]]
cat > "${work}/kind.yaml" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
  - role: worker
  - role: worker
  - role: worker
EOF
# Mark ownership before dispatch so failure still invokes cleanup.
created=1
stage=kind-create
if timeout 300s kind create cluster --name k8labs-single --config "${work}/kind.yaml" --image kindest/node:v1.37.0 --kubeconfig "${KUBECONFIG}" --wait 180s > "${work}/kind.log" 2>&1; then :; else
  code=$?
  if (( code == 124 )); then printf '%s\n' 'SINGLE-ERROR kind-timeout'; else printf '%s\n' 'SINGLE-ERROR kind-create'; fi
  exit "${code}"
fi
printf '%s\n' 'SINGLE-PASS cluster-created'
stage=readiness
timeout 150s kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single wait --for=condition=Ready nodes --all --timeout=120s >/dev/null
timeout 150s kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single wait --for=condition=Ready pods --all --all-namespaces --timeout=120s >/dev/null
node_count=$(kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single get nodes --no-headers | wc -l)
[[ ${node_count} == 4 ]]
printf '%s\n' 'SINGLE-PASS four-ready-nodes'
stage=qualification
# The pre-reviewed child receives only this explicitly created kubeconfig.
run_id=k8labs-${boot_id}
owner_id=disposable-${boot_id}
namespace=k8labs-qualification-${boot_id:0:8}
printf 'SINGLE-INFO run=%s namespace=%s\n' "${run_id}" "${namespace}"
kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single create namespace "${namespace}" >/dev/null
kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single label namespace "${namespace}" "k8labs.io/run-id=${run_id}" "k8labs.io/owner-uid=${owner_id}" >/dev/null
ns_uid=$(kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single get namespace "${namespace}" -o jsonpath='{.metadata.uid}')
system_uid=$(kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single get namespace kube-system -o jsonpath='{.metadata.uid}')
[[ -n ${ns_uid} && -n ${system_uid} ]]
printf 'SINGLE-INFO namespace-uid=%s kube-system-uid=%s\n' "${ns_uid}" "${system_uid}"
workers=()
for name in k8labs-single-worker k8labs-single-worker2 k8labs-single-worker3; do
  uid=$(kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single get node "${name}" -o jsonpath='{.metadata.uid}')
  [[ -n ${uid} ]]
  printf 'SINGLE-INFO worker=%s uid=%s\n' "${name}" "${uid}"
  pause_ref=registry.k8s.io/pause@sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a
  if ! docker exec "${name}" crictl inspecti "${pause_ref}" >/dev/null 2>&1; then
    pause_info=$(docker exec "${name}" crictl inspecti registry.k8s.io/pause:3.10)
    [[ ${pause_info} == *sha256:873ed75102791e5b0b8a7fcd41606c92fcec98d56d05ead4ac5131650004c136* ]]
    docker exec "${name}" ctr --namespace k8s.io images tag registry.k8s.io/pause:3.10 "${pause_ref}" >/dev/null
    docker exec "${name}" crictl inspecti "${pause_ref}" >/dev/null
  fi
  workers+=(--worker "${name}=${uid}")
done
mkdir -p "${work}/artifacts"
mkdir -m 0700 "${work}/leases"
install -m 0755 "${bundle}/testbin" "${work}/testbin"
control_uid=$(kubectl --kubeconfig "${KUBECONFIG}" --context kind-k8labs-single get node k8labs-single-control-plane -o jsonpath='{.metadata.uid}')
[[ -n ${control_uid} ]]
printf 'SINGLE-INFO control-plane=k8labs-single-control-plane uid=%s\n' "${control_uid}"
if timeout 600s "${work}/testbin" --confirm-disposable-kind --qualification-kubeconfig "${KUBECONFIG}" --context kind-k8labs-single --kube-system-uid "${system_uid}" --namespace "${namespace}" --namespace-uid "${ns_uid}" --run-id "${run_id}" --owner-id "${owner_id}" --scheduler-binary "${work}/kube-scheduler" --scheduler-sha256 b9c0b12b99d0eeddf85f0a2318868dca88b0de5fa50826a96b5a53e9e6a00132 --image registry.k8s.io/pause:3.10@sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a --artifact-dir "${work}/artifacts" --lease-dir "${work}/leases" --control-plane "k8labs-single-control-plane=${control_uid}" "${workers[@]}" > "${work}/test.log" 2>&1; then qualification_finished=1; else
  code=$?
  qualification_finished=1
  if (( code == 124 )); then printf '%s\n' 'SINGLE-ERROR qualification-timeout'; else printf '%s\n' 'SINGLE-ERROR qualification-failed'; fi
  if ! bash "${bundle}/classify.sh" "${work}/test.log" "${work}/artifacts/failure.json"; then printf '%s\n' 'SINGLE-ERROR qualification-reason=unavailable'; fi
  exit "${code}"
fi
printf '%s\n' 'SINGLE-PASS qualification-child'
