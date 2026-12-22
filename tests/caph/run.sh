#!/usr/bin/env bash
# Disposable interoperability test; no host agent or VM is started.
set -euo pipefail
umask 077
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
archive=${CAPH_SOURCE_ARCHIVE:?set CAPH_SOURCE_ARCHIVE to the pinned v0.3.23 tar.gz}
expected=f54b29b2ec77077811bbdc528c65d53de0505912a9c261419e6cbfbf3d341bd2
[[ ${archive} = /* && -f ${archive} && ! -L ${archive} ]]
lock_hash=$(awk '/^cluster_api_hypervisor:/{found=1} /^oci_images:/{found=0} found && /sha256:/ {gsub(/"/, "", $2); print $2; exit}' "${repo}/versions.lock.yaml")
[[ ${lock_hash} == "${expected}" ]]
work=$(mktemp -d "${TMPDIR:-/tmp}/k8labs-caph-interop.XXXXXXXX")
trap 'rm -rf -- "${work}"' EXIT
cp -- "${archive}" "${work}/source.tar.gz"
actual=$(sha256sum "${work}/source.tar.gz")
[[ ${actual%% *} == "${expected}" ]]
tar -xzf "${work}/source.tar.gz" -C "${work}" --no-same-owner --no-same-permissions
src=${work}/cluster-api-hypervisor-0.3.23
[[ -f ${src}/go.mod && -f ${src}/internal/agentgrpc/server.go ]]
mkdir "${src}/internal/k8labsagent"
# Exact source copy permits the upstream internal package to import the actual
# k8labs TLS implementation, with no change to the production module.
cp "${repo}/internal/agent/tls.go" "${src}/internal/k8labsagent/tls.go"
cp "${repo}/internal/agent/health.go" "${src}/internal/k8labsagent/health.go"
cmp "${repo}/internal/agent/tls.go" "${src}/internal/k8labsagent/tls.go"
cmp "${repo}/internal/agent/health.go" "${src}/internal/k8labsagent/health.go"
cp "${repo}/tests/caph/hostagent_test.go.txt" "${src}/internal/agentgrpc/k8labs_interop_test.go"
cd "${src}"
export GOWORK=off GOFLAGS="-mod=readonly -buildvcs=false" GOMAXPROCS=${GOMAXPROCS:-2}
# Download/build before creating the isolated network namespace. The upstream
# go.sum authenticates dependencies; readonly mode prevents changing it.
go test -c -o "${work}/interop.test" ./internal/agentgrpc
go build -o "${work}/agent-health" ./cmd/agent-health
go build -o "${work}/hypervisor-agent" ./cmd/agent
(cd "${repo}" && go build -o "${work}/k8labs" ./cmd/k8labs)
user_dbus="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/bus"
cloud_hv=$(command -v cloud-hypervisor || true)
# Loopback exists only inside this new user and network namespace. No external
# network, Kubernetes API, VM, manager, or persistent host daemon is used.
# Positional arguments are expanded by the isolated shell.
# shellcheck disable=SC2016
unshare -Urn bash -c 'set -euo pipefail; ip link set lo up; export CAPH_AGENT_HEALTH="$1" CAPH_K8LABS_BINARY="$3" CAPH_CONFIG_FIXTURE="$4" CAPH_AGENT_BINARY="$5" CAPH_USER_DBUS_SOCKET="$6" CAPH_CLOUD_HYPERVISOR="$7"; exec "$2" -test.v -test.run=^TestK8labs -test.timeout=30s' _ "${work}/agent-health" "${work}/interop.test" "${work}/k8labs" "${repo}/k8labs.yaml" "${work}/hypervisor-agent" "${user_dbus}" "${cloud_hv}"
