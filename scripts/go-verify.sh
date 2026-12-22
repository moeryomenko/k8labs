#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "${root}"
export GOFLAGS=-mod=readonly
go mod verify
GOWORK=off go -C tools mod verify
bash tests/make/contract.sh
bash tests/build-custom-kernel-wrapper.sh
bash tests/prepare-cloud-hypervisor-esp.sh
ginkgo_version=$(go list -m -f '{{.Version}}' github.com/onsi/ginkgo/v2)
[[ ${ginkgo_version} == v2.38.0 ]]
gomega_version=$(go list -m -f '{{.Version}}' github.com/onsi/gomega)
[[ ${gomega_version} == v1.46.0 ]]
caph_version=$(go list -m -f '{{.Version}}' github.com/moeryomenko/cluster-api-hypervisor)
[[ ${caph_version} == v0.3.24 ]]
grpc_version=$(go list -m -f '{{.Version}}' google.golang.org/grpc)
[[ ${grpc_version} == v1.86.0 ]]
runtime_version=$(go list -m -f '{{.Version}}' reconciler.io/runtime)
[[ ${runtime_version} == v0.26.2-0.20261214200834-75bb0fd9e0e2 ]]
# Verify the resolved versions, independently of transitive additions.
go list -m sigs.k8s.io/controller-runtime k8s.io/api k8s.io/apimachinery k8s.io/client-go | diff -u <(printf '%s\n' 'sigs.k8s.io/controller-runtime v0.25.3' 'k8s.io/api v0.37.4' 'k8s.io/apimachinery v0.37.4' 'k8s.io/client-go v0.37.4') -
(cd testdata/migration && sha256sum --check SHA256SUMS)
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT
go build -trimpath -o "${work}/k8labs" ./cmd/k8labs
go build -trimpath -o "${work}/k8labs-guest" ./cmd/k8labs-guest
go test -trimpath -c -o "${work}/k8labs-experiments.test" ./experiments/suite
"${work}/k8labs" experiment list
"${work}/k8labs" experiment plan kube-sched/capacity --phase smoke --seed 20261015 --out "${work}/design.json"
"${work}/k8labs" experiment replay --plan "${work}/design.json" --fixture testdata/migration/reference/findings/placement.json
"${work}/k8labs" experiment simulate --suite "${work}/k8labs-experiments.test" --plan "${work}/design.json" --fixture testdata/migration/reference/findings/placement.json --out "${work}/output"
# Verify the installed layout and lock lookup from outside the checkout.
"${root}/scripts/install-go.sh" "${work}/prefix"
cp "${work}/prefix/share/k8labs/SHA256SUMS" "${work}/before-install.sha256"
"${root}/scripts/install-go.sh" "${work}/prefix"
cmp "${work}/before-install.sha256" "${work}/prefix/share/k8labs/SHA256SUMS"
mkdir -p "${work}/conflict/bin"
printf '%s' sentinel > "${work}/conflict/bin/k8labs"
if "${root}/scripts/install-go.sh" "${work}/conflict"; then printf 'unexpected overwrite of existing target\n' >&2; exit 1; fi
[[ $(<"${work}/conflict/bin/k8labs") == sentinel ]]
(
  cd "${work}/prefix"
  sha256sum --check share/k8labs/SHA256SUMS
)
(
  cd "${work}"
  "${work}/prefix/bin/k8labs" experiment plan kube-sched/capacity --phase smoke --seed 20261015 --out "${work}/installed-design.json"
  "${work}/prefix/bin/k8labs" experiment replay --plan "${work}/installed-design.json" --fixture "${root}/testdata/migration/reference/findings/placement.json"
  "${work}/prefix/bin/k8labs" experiment simulate --suite "${work}/prefix/bin/k8labs-experiments.test" --plan "${work}/installed-design.json" --fixture "${root}/testdata/migration/reference/findings/placement.json" --out "${work}/installed-output"
)
"${root}/scripts/go-cli-parity.sh" "${work}/prefix/bin/k8labs"
