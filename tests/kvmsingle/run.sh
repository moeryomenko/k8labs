#!/usr/bin/env bash
# One disposable, offline Kind cluster per invocation; never uses host Docker.
set -euo pipefail
backend=${K8LABS_SINGLE_BACKEND:-qemu}
if [[ ${backend} == qemu ]]; then
  if [[ ${K8LABS_LEGACY_QEMU:-} != 1 ]]; then
    printf '%s\n' 'Historical QEMU launcher: set K8LABS_LEGACY_QEMU=1 explicitly.' >&2
    exit 2
  fi
elif [[ ${backend} != cloud-hypervisor ]]; then
  printf '%s\n' 'Invalid single-cluster backend.' >&2
  exit 2
fi
umask 077
unset KUBECONFIG DOCKER_HOST DOCKER_CONFIG SSH_AUTH_SOCK SSH_AGENT_PID SSH_ASKPASS
[[ ${K8LABS_SINGLE_TEST:-} == 1 ]]
mode=${K8LABS_SINGLE_MODE:-probe}
[[ ${mode} == probe || ${mode} == cluster ]]
if [[ ${mode} == cluster ]]; then [[ ${K8LABS_SINGLE_COORDINATED:-} == 1 ]]; fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
if [[ ${backend} == cloud-hypervisor ]]; then
  source_base=${K8LABS_SINGLE_SOURCE_BASE:?absolute pinned Fedora source image required}
  base=${K8LABS_SINGLE_RAW:?absolute reviewed raw guest image required}
  base_sha=${K8LABS_SINGLE_RAW_SHA256:?reviewed raw guest image SHA256 required}
  [[ ${base_sha} =~ ^[0-9a-f]{64}$ ]]
  hypervisor=${K8LABS_CH_BINARY:?absolute pinned Cloud Hypervisor required}
  firmware=${K8LABS_CH_FIRMWARE:?absolute pinned Cloud Hypervisor firmware required}
else
  base=${K8LABS_SINGLE_BASE:?absolute pinned Fedora base image required}
  base_sha=28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f
fi
docker_archive=${K8LABS_SINGLE_DOCKER:?absolute pinned Docker archive required}
kind_binary=${K8LABS_SINGLE_KIND:?absolute pinned kind binary required}
kubectl_binary=${K8LABS_SINGLE_KUBECTL:?absolute pinned kubectl binary required}
scheduler=${K8LABS_SINGLE_SCHEDULER:?absolute pinned scheduler binary required}
rpm_dir=${K8LABS_SINGLE_RPMS:?absolute directory of verified offline RPMs required}
evidence_root=${K8LABS_SINGLE_EVIDENCE_DIR:?absolute private evidence directory required}
for tool in go xorriso unshare flock sha256sum base64; do command -v "${tool}" >/dev/null; done
if [[ ${backend} == qemu ]]; then
  for tool in qemu-img qemu-system-x86_64; do command -v "${tool}" >/dev/null; done
fi
[[ -r /dev/kvm && -w /dev/kvm ]]
verify() { local path=$1 expected=$2 line; [[ ${path} = /* && -f ${path} && ! -L ${path} ]]; line=$(sha256sum "${path}"); [[ ${line%% *} == "${expected}" ]]; }
verify "${base}" "${base_sha}"
verify "${docker_archive}" ea90cfd12e1eeb12aa1c971741adb8bd4ed88e2a574eaac13f5029a1dbc6300d
verify "${kind_binary}" aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
verify "${kubectl_binary}" 6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f
verify "${scheduler}" b9c0b12b99d0eeddf85f0a2318868dca88b0de5fa50826a96b5a53e9e6a00132
if [[ ${backend} == cloud-hypervisor ]]; then
  verify "${source_base}" 28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f
  verify "${hypervisor}" 815d922172aba26f320d1b83f32eff371307bf031b6506f87b98f66824d3ddc0
  verify "${firmware}" 9fb511fc0dd423d90a79615a90a8ace9b9e078b4a115ea2c459e0ac2f4e60218
  raw_size=$(stat -c %s "${base}")
  [[ -x ${hypervisor} && ${raw_size} -ge 25769803776 && ${raw_size} -le 68719476736 ]]
fi
[[ ${rpm_dir} = /* && -d ${rpm_dir} && ! -L ${rpm_dir} && -f ${rpm_dir}/SHA256SUMS && ! -L ${rpm_dir}/SHA256SUMS ]]
[[ -s ${rpm_dir}/SHA256SUMS ]]
verify "${rpm_dir}/SHA256SUMS" ec3bd9c51154f5d3cfaaaf4cfdc2e980029328d8183500853ed55c88f0090aa7
while IFS= read -r line; do [[ ${line} =~ ^[0-9a-f]{64}[[:space:]][[:space:]][A-Za-z0-9._+-]+\.rpm$ ]]; done < "${rpm_dir}/SHA256SUMS"
(cd "${rpm_dir}" && sha256sum -c SHA256SUMS >/dev/null)
if [[ ${mode} == cluster ]]; then
  node_archive=${K8LABS_SINGLE_NODE:?absolute pinned node archive required}
  verify "${node_archive}" 65746145db26f65626c7bec895bac04f0b8e5d20273a4c018c6d29d49c03fd5b
  testbin=${K8LABS_SINGLE_TEST_BINARY:?pre-reviewed qualification binary required}
  testsha=${K8LABS_SINGLE_TEST_SHA256:?qualification binary SHA256 required}
  [[ ${testsha} =~ ^[0-9a-f]{64}$ ]]
  verify "${testbin}" "${testsha}"
fi
user_id=$(id -u)
[[ ${evidence_root} = /* && -d ${evidence_root} && ! -L ${evidence_root} ]]
evidence_stat=$(stat -c '%u:%a' "${evidence_root}")
[[ ${evidence_stat} == "${user_id}:700" ]]
lockdir=/tmp/k8labs-single-${user_id}
if [[ ! -e ${lockdir} ]]; then mkdir -m 0700 "${lockdir}"; fi
[[ -d ${lockdir} && ! -L ${lockdir} ]]
lock_stat=$(stat -c '%u:%a' "${lockdir}")
[[ ${lock_stat} == "${user_id}:700" ]]
lock=${lockdir}/cluster.lock
[[ ! -L ${lock} ]]
exec 9<> "${lock}"
flock -n -x 9
unshare -Urn true
tmp=$(mktemp -d /tmp/k8labs-kvm-single.XXXXXXXX)
evidence=$(mktemp -d "${evidence_root}/kvmsingle.XXXXXXXX")
capture_evidence() {
  if [[ ${backend} == cloud-hypervisor && -f ${tmp}/serial.log ]]; then
    LC_ALL=C tr -d '\r' < "${tmp}/serial.log" | grep -Ea '^SINGLE-(ARTIFACT|PASS|FAIL|ERROR|INFO) ' > "${tmp}/evidence.log" || true
  fi
}
finish() {
  local status=$?
  trap - EXIT
  capture_evidence
  if [[ ${mode} == cluster && -x ${tmp}/evidence && -f ${tmp}/evidence.log ]] && grep -q '^SINGLE-PASS artifact-export' "${tmp}/evidence.log"; then
    if ! "${tmp}/evidence" "${tmp}/evidence.log" "${evidence}"; then printf '%s\n' 'SINGLE-ERROR evidence-validation' >&2; status=1; fi
  fi
  if [[ -f ${tmp}/evidence.log ]]; then tr -d '\r' < "${tmp}/evidence.log" | grep -E '^SINGLE-(PASS|FAIL|ERROR|INFO)' > "${evidence}/markers.log" || true; fi
  if (( status != 0 )) && [[ -f ${tmp}/serial.log ]]; then
    tr -d '\r' < "${tmp}/serial.log" | grep -Ex 'SINGLE-DIAG (docker-(start|waiting|failed|ready)|failure-stage=[a-z0-9-]{1,48} status=[0-9]{1,3})' >> "${evidence}/markers.log" || true
  fi
  if [[ -f ${tmp}/supervisor.status ]] && grep -Fxq 'SINGLE-ERROR cloud-init-scripts-user' "${tmp}/supervisor.status"; then printf '%s\n' 'SINGLE-ERROR cloud-init-scripts-user' >> "${evidence}/markers.log"; fi
  if [[ -f ${tmp}/supervisor.status ]] && grep -Fxq 'SINGLE-ERROR console-monitor' "${tmp}/supervisor.status"; then printf '%s\n' 'SINGLE-ERROR console-monitor' >> "${evidence}/markers.log"; fi
  if [[ ${backend} == cloud-hypervisor ]]; then
    printf 'format=cloud-hypervisor-v1\nmode=%s\nstatus=%s\nsource_sha256=%s\nraw_sha256=%s\ntest_sha256=%s\n' "${mode}" "${status}" 28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f "${base_sha}" "${testsha:-none}" > "${evidence}/result.txt"
  else
    printf 'mode=%s\nstatus=%s\nbase_sha256=%s\ntest_sha256=%s\n' "${mode}" "${status}" "${base_sha}" "${testsha:-none}" > "${evidence}/result.txt"
  fi
  printf 'SINGLE-EVIDENCE %s\n' "${evidence}"
  rm -rf -- "${tmp}"
  exit "${status}"
}
trap finish EXIT
mkdir -p "${tmp}/bundle" "${tmp}/seed"
cp -- "${repo}/tests/kvmsingle/classify.sh" "${tmp}/bundle/classify.sh"
(cd "${repo}" && CGO_ENABLED=0 go build -trimpath -o "${tmp}/bundle/classifier" ./tests/kvmsingle/classifier)
(cd "${tmp}/bundle" && sha256sum classify.sh classifier > "${tmp}/classifier.sha256")
mkdir -p "${tmp}/bundle/rpms"
cp -- "${rpm_dir}/SHA256SUMS" "${tmp}/bundle/rpms/SHA256SUMS"
verify "${tmp}/bundle/rpms/SHA256SUMS" ec3bd9c51154f5d3cfaaaf4cfdc2e980029328d8183500853ed55c88f0090aa7
while read -r digest package; do
  [[ ${digest} =~ ^[0-9a-f]{64}$ && ${package} =~ ^[A-Za-z0-9._+-]+\.rpm$ ]]
  verify "${rpm_dir}/${package}" "${digest}"
  cp -- "${rpm_dir}/${package}" "${tmp}/bundle/rpms/${package}"
done < "${rpm_dir}/SHA256SUMS"
(cd "${tmp}/bundle/rpms" && sha256sum -c SHA256SUMS >/dev/null)
cp --reflink=auto -- "${docker_archive}" "${tmp}/bundle/docker.tgz"
cp --reflink=auto -- "${kind_binary}" "${tmp}/bundle/kind"
cp --reflink=auto -- "${kubectl_binary}" "${tmp}/bundle/kubectl"
cp --reflink=auto -- "${scheduler}" "${tmp}/bundle/scheduler"
verify "${tmp}/bundle/docker.tgz" ea90cfd12e1eeb12aa1c971741adb8bd4ed88e2a574eaac13f5029a1dbc6300d
verify "${tmp}/bundle/kind" aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
verify "${tmp}/bundle/kubectl" 6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f
verify "${tmp}/bundle/scheduler" b9c0b12b99d0eeddf85f0a2318868dca88b0de5fa50826a96b5a53e9e6a00132
if [[ ${mode} == cluster ]]; then
  cp --reflink=auto -- "${node_archive}" "${tmp}/bundle/node.tar"
  cp --reflink=auto -- "${testbin}" "${tmp}/bundle/testbin"
  printf '%s\n' "${testsha}" > "${tmp}/bundle/test.sha256"
  verify "${tmp}/bundle/node.tar" 65746145db26f65626c7bec895bac04f0b8e5d20273a4c018c6d29d49c03fd5b
  verify "${tmp}/bundle/testbin" "${testsha}"
fi
printf '%s\n' "${mode}" > "${tmp}/bundle/mode"
payload=$(base64 -w0 "${repo}/tests/kvmsingle/guest.sh")
classifier_sums=$(base64 -w0 "${tmp}/classifier.sha256")
cat > "${tmp}/seed/user-data" <<EOF
#cloud-config
write_files:
  - path: /etc/k8labs-single-disposable
    permissions: '0600'
    content: 'disposable-only'
  - path: /etc/k8labs-single-classifier.sha256
    permissions: '0600'
    encoding: b64
    content: ${classifier_sums}
  - path: /usr/local/sbin/k8labs-single
    permissions: '0700'
    encoding: b64
    content: ${payload}
EOF
if [[ ${backend} == cloud-hypervisor ]]; then
  cat >> "${tmp}/seed/user-data" <<'EOF'
  - path: /etc/k8labs-single-transport
    permissions: '0600'
    content: 'cloud-hypervisor-serial-v1'
EOF
fi
cat >> "${tmp}/seed/user-data" <<'EOF'
runcmd:
  - [ /usr/local/sbin/k8labs-single ]
EOF
printf 'instance-id: k8labs-single-disposable-v1\nlocal-hostname: k8labs-single\n' > "${tmp}/seed/meta-data"
xorriso -as mkisofs -quiet -output "${tmp}/seed.iso" -volid cidata -joliet -rock "${tmp}/seed/user-data" "${tmp}/seed/meta-data"
xorriso -as mkisofs -quiet -iso-level 3 -output "${tmp}/bundle.iso" -volid K8LABS_BUNDLE -joliet -rock "${tmp}/bundle"
if [[ ${backend} == cloud-hypervisor ]]; then
  cp --reflink=auto -- "${base}" "${tmp}/root.raw"
  cp -- "${hypervisor}" "${tmp}/cloud-hypervisor"
  cp -- "${firmware}" "${tmp}/CLOUDHV.fd"
  verify "${tmp}/root.raw" "${base_sha}"
  verify "${tmp}/cloud-hypervisor" 815d922172aba26f320d1b83f32eff371307bf031b6506f87b98f66824d3ddc0
  verify "${tmp}/CLOUDHV.fd" 9fb511fc0dd423d90a79615a90a8ace9b9e078b4a115ea2c459e0ac2f4e60218
else
  qemu-img create -q -f qcow2 -F qcow2 -b "${base}" "${tmp}/overlay.qcow2"
  qemu-img resize -q "${tmp}/overlay.qcow2" 24G
fi
cd "${repo}"
CGO_ENABLED=0 go build -trimpath -o "${tmp}/supervisor" ./tests/kvmsingle/supervisor
CGO_ENABLED=0 go build -trimpath -o "${tmp}/evidence" ./tests/kvmsingle/evidence
K8LABS_PARENT_NETNS=$(readlink /proc/self/ns/net)
export K8LABS_PARENT_NETNS
export K8LABS_SINGLE_BACKEND="${backend}"
if ! unshare -Urn "${tmp}/supervisor" "${tmp}" "${mode}"; then printf '%s\n' 'SINGLE-FAIL supervisor'; exit 1; fi
capture_evidence
tr -d '\r' < "${tmp}/evidence.log" > "${tmp}/serial.clean"
grep -E '^SINGLE-(PASS|FAIL|ERROR|INFO)' "${tmp}/serial.clean" || true
if grep -q '^SINGLE-FAIL ' "${tmp}/serial.clean"; then exit 1; fi
grep -Fxq 'SINGLE-PASS complete' "${tmp}/serial.clean"
if [[ ${mode} == probe ]]; then grep -Fxq 'SINGLE-PASS probe-no-cluster' "${tmp}/serial.clean"; grep -Fxq 'SINGLE-PASS guest-bridge' "${tmp}/serial.clean"; else
  for marker in cluster-created four-ready-nodes qualification-child cluster-deleted artifact-export; do grep -Fxq "SINGLE-PASS ${marker}" "${tmp}/serial.clean"; done
fi
verify "${base}" "${base_sha}"
if [[ ${backend} == cloud-hypervisor ]]; then
  verify "${source_base}" 28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f
fi
printf '%s\n' 'SINGLE-PASS base-unchanged'
