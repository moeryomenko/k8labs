# Go migration: verification

The Go `k8labs` CLI is the current implementation. Isolated checks include
synthetic placement, disposable API and scheduler tests, standalone Cloud
Hypervisor guests and disk recovery probes. These do not qualify production
lab deployment, general recovery or benchmark results. Historical source and
comparisons refer to [revision 5ac6e73](https://github.com/moeryomenko/k8labs/tree/5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed).

## Build and install

Use the Go version in `go.mod`. From the repository root, build the Go binaries:

```sh
mkdir -p bin
go build -trimpath -o bin/k8labs ./cmd/k8labs
go build -trimpath -o bin/k8labs-guest ./cmd/k8labs-guest
go test -trimpath -c -o bin/k8labs-experiments.test ./experiments/suite
```

To install the binaries under a chosen prefix, run
`scripts/install-go.sh "$HOME/.local/k8labs"`. This writes to the prefix's `bin`
directory, installs `versions.lock.yaml`, `release.json`, and `SHA256SUMS` under
`share/k8labs`. The prefix must be clean or contain an identical complete
installation; partial and differing installations are rejected. Verify the
installed files with `(cd "$HOME/.local/k8labs" && sha256sum -c share/k8labs/SHA256SUMS)`
when using that prefix. Choose a prefix
outside the checkout if the build outputs should persist independently of it.
The installer compares the release manifests emitted by all three binaries
before installation; a mismatch fails the install. Go may download verified
modules as needed.
The dependency versions and checksums are pinned in `go.mod` and `go.sum`.
The local reconciler uses the untagged `reconciler.io/runtime` revision
`75bb0fd9e0e245f0b10ce0c1134f899685a59c13`; its provenance is the
[upstream runtime repository](https://github.com/reconcilerio/runtime/tree/75bb0fd9e0e245f0b10ce0c1134f899685a59c13).
The guest helper provides identity inspection and an experimental one-shot
CPU-burn lifecycle. Disposable KVM and pinned SSH guest checks have exercised
that lifecycle; production guest deployment and live campaigns remain
unqualified. Use a clean prefix and do not deploy these binaries to production.

## Offline smoke test

The committed fixture is synthetic. Use a fresh temporary directory for the
design and simulation output:

```sh
work=$(mktemp -d)
bin/k8labs experiment list
bin/k8labs experiment plan kube-sched/capacity --phase smoke \
  --seed 20261015 --out "$work/design.json"
bin/k8labs experiment replay --plan "$work/design.json" \
  --fixture testdata/migration/reference/findings/placement.json
bin/k8labs experiment simulate --suite bin/k8labs-experiments.test \
  --plan "$work/design.json" \
  --fixture testdata/migration/reference/findings/placement.json \
  --out "$work/results"
```

The replay should report 12 bound simulated UIDs, three sustained rejections,
and 12 bound-only latency records. The simulation runs both cells in one
compiled subprocess; its results, start markers, and reports are labeled
simulated and cannot support a statistical verdict. Keep the output directory
for inspection if a run fails; do not treat partial output as a completed run.
No kubeconfig, SSH, KVM, or lab is required for this sequence.

Run `make verify` to check dependencies, fixture checksums, tests, race tests,
builds, installation, parity and the smoke sequence. Go may download verified
modules as needed. The optional Kubernetes envtest lane in `internal/kube`
requires separately provisioned test binaries and is not part of this check.

## Qualification and rollback

Placement replay and simulated suites are offline checks. Lifecycle, recovery,
and live experiment interfaces are not qualified for lab mutation. Do not
infer guest, host, cluster, snapshot restore or performance guarantees from
these tests.

For historical rollback, use a separate checkout at revision
`5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed` and isolate its configuration,
cache, snapshot and journal stores. Preserve uncertain operations and resolve
recovery before allowing another writer. Do not mix or resume attempts across
implementations. Removing binaries from a prefix does not remove data.

## Dependency provenance and license review

The module graph and integrity hashes are recorded in `go.mod` and `go.sum`.
The direct components used by this checkpoint include Reconciler.io runtime
(Apache-2.0), Ginkgo and Gomega (MIT), Cobra (Apache-2.0), and `go.yaml.in/yaml/v3`
(MIT and Apache-2.0, according to its distribution). Kubernetes and
controller-runtime dependencies are selected by the module graph. Consult each
dependency's distributed license and notice files when preparing a release;
this list is not a completed transitive license or redistribution audit.
See [GO-CAPH.md](GO-CAPH.md) for CAPH provenance, licensing and authenticated
RPC checks, and [GO-CLOUD-HYPERVISOR.md](GO-CLOUD-HYPERVISOR.md) for the
standalone Cloud Hypervisor guest checks.

To run the optional disposable control-plane check when the envtest binaries
are already installed, use:

```sh
K8LABS_ENVTEST=1 \
K8LABS_ENVTEST_ASSETS="$HOME/.local/share/kubebuilder-envtest/k8s/1.36.2-linux-amd64" \
  go test -count=1 -run TestDisposableControlPlanes -v ./internal/kube
```

This starts disposable local API servers and is separate from the offline
checkpoint. A passing envtest check does not qualify a real lab or KVM lane.

The partial read-only `cluster status` route uses `kind get clusters` for the
local inventory and requires `--management-kubeconfig` and
`--workload-kubeconfig` when the corresponding planes are inspected. It uses
separate typed clients, rejects executable kubeconfig authentication, and does
not recover snapshot staging. The management and workload kube-system UIDs must
be present and distinct. Readiness is counted only when the workload API
matches the CAPI control-plane endpoint and every expected Machine has a
unique, non-terminating Node with a matching hypervisor provider ID. Exactly
one Machine and its Node must have the control-plane role; the rest must be
workers. Ready conditions must be unique and have a heartbeat no more than five
minutes old. A nodeRef UID, when present, must match. Incomplete or ambiguous
identities report unknown readiness. Node references contain
names, not immutable node UIDs; a replacement predating observation cannot be
ruled out without additional ownership evidence. `--dry-run` skips observation;
its JSON result records the skip. `--offline` refuses live cluster status and
experiment preflight observations. Full historical status parity and live
Kind/CAPI qualification remain open.

Opt-in live lanes exercise the current adapter boundaries without mutating host
stores or launching a cluster:

```sh
K8LABS_NETWORK_LIVE=1 tests/livenetwork/run.sh
K8LABS_ENVTEST=1 \
K8LABS_ENVTEST_ASSETS=/absolute/path/envtest-1.37.0 \
  GOMAXPROCS=2 go test -count=1 \
  -run TestClusterStatusAgainstDisposableAPIs -v ./internal/compat
CAPH_SOURCE_ARCHIVE=/absolute/path/cluster-api-hypervisor-v0.3.24.tar.gz \
CAPH_REQUIRE_REAL_AGENT=1 GOMAXPROCS=2 tests/caph/run.sh
```

The network lane runs the Go bridge/NAT manager against real `ip` and `nft`
inside a private user, mount and network namespace, then checks attachment
refusal and teardown. The status lane starts two disposable v1.37 API servers
with real CRDs, provider Deployment, Cluster and Machine objects, distinct
kube-system identities and workload Nodes, and verifies the read-only
`cluster status` JSON/complete state without changing the Cluster object or
creating snapshot state. The CAPH lane starts the pinned real upstream
`hypervisor-agent` process and runs `k8labs agent health --rpc` over isolated
loopback, as described in [GO-CAPH.md](GO-CAPH.md).

An isolated subprocess test runs snapshot list, verification and cluster
status while a synthetic publication and current-link switch are paused. It
checks that inspection neither repairs staging nor alters the snapshot files.
Another isolated test kills the simulation supervisor and verifies that the
suite's inherited host and cluster leases continue to block a competing down
operation and recovery until that child exits. These checks do not qualify
live host ownership or lifecycle operations.

Cache population requires `--isolated-root`. A verified warm generation can be
reused offline without a mirror; a cold generation requires a local `--source-dir`.
It does not fetch URLs. Cache pruning also requires `--isolated-root` and refuses
unrecognized or unverified data. Both support `--dry-run` and JSON output. A
cold preview makes no reservation, so its result is advisory. Cooperating Go
population and prune operations share a cancellable lease; uncooperative
processes and legacy tools do not participate in that lease. These operations
are for isolated stores during qualification and are not a cache cutover. The `validate` routes
check supported CAPI, Secret and ConfigMap manifests, including identities,
references, topology, configuration, selected templates and addon selectors.
Unknown kinds are rejected. The checks and negative reports are not fully
equivalent to the historical implementation and are not qualified for production decisions.

Run `scripts/go-cli-parity.sh /absolute/path/to/k8labs` to compare 188
frozen historical fixtures, verify three corrected image JSON results and
reject an invalid snapshot ID. The fixtures cover populated and tampered
caches, OCI layouts and blob corruption, lock validation, valid and damaged
snapshot stores with overlay pins and metadata/journal variants, image
presence, legacy validation manifests, and negative configuration and
selection cases. It uses a temporary HOME and working directory, normalizes
timestamps and durations, and checks stdout, stderr and status. The
historical comparisons cover selected empty-store and invalid-input cases;
they do not qualify live commands or the complete compatibility surface.
Snapshot prune dry runs report that inventory was not inspected;
they do not claim deletion candidates without a fenced, complete inventory.
Lifecycle JSON dry-run previews are rejected until a machine-readable plan is
available; they never emit text under a JSON flag.
Snapshot inspection rejects timestamp-named entries that are not real
directories; cache verification rejects metadata exceeding its size limit.

For experiment planning and synthetic execution, see
[GO-EXPERIMENTS.md](GO-EXPERIMENTS.md). For the guest helper's current
inspection and isolation limits, see [GO-GUEST.md](GO-GUEST.md).

Run the offline quota and CPU freeze checks with
`go test -count=1 -run 'TestS01QuotaDesignAndObserverStatusesCLI|TestS06CPUFreezeValidationCLI' ./internal/cli`.
These synthetic checks do not qualify live collection or admission. See
[GO-GUEST.md](GO-GUEST.md) for guest isolation prerequisites and limits;
production remote-child timeout and broader lab behavior remain unqualified.

Offline quota admission rejects missing bandwidth capability and required
observer loss while preserving diagnostic records. An isolated replacement
reservation prototype requires a predeclared whole-block rule, clean journal
and freshly verified baseline; a test-only generator checks one-shot dispatch
and recovery of staged reservations. Current plans do not declare that rule,
and no production replacement dispatch is enabled. The confirmatory evidence
validation guard rejects missing or conflicting phase and provenance across
the whole candidate, but hashes only establish local byte integrity. It does
not authenticate sources, promote results or authorize live admission.

The isolated snapshot library tests abruptly exit during publication after
the durable intent, directory rename and directory sync. A fresh process
resumes each intent with the original operation key and verifies the snapshot.
Current-link switch and rollback tests require successful directory sync
before the journal records verification. Rerun these checks with
`go test -race -count=1 ./internal/snapshot ./internal/lab`.

A disposable Cloud Hypervisor guest restored the sentinel from standalone raw
and QCOW2 copies after the source disk was removed. The replay used the local
L3 executable with SHA-256
`56b4d97d0b563bc63f6bc72d5af193c8c4e852390f0bab9efe798e3705b99035`
and the pinned Fedora kernel. See [GO-CLOUD-HYPERVISOR.md](GO-CLOUD-HYPERVISOR.md)
for the standalone disk procedure.

CAPH v0.3.24 supplies snapshot fencing and a fenced inventory of attached
and retained disks. Full lab restore, snapshot deletion and live publication
remain pending k8labs integration and workload recovery checks.

Seven cluster and snapshot lifecycle routes provide dry-run plans and reject
actual operations pending a fenced adapter. Image build supports a bounded
isolated adapter; see [GO-BAKE.md](GO-BAKE.md) for its Go qcow2 conversion,
scope and qualification limits. Production deployment remains unqualified.
The shipped `experiment plot --fixture ... --out ...` writes synthetic
factorial SVG, and `experiment collector metric` reduces explicitly supplied
offline captures. Neither route supplies the mapped live collector or family
plot workflow. Rerun their tests with `go test -count=1 ./internal/labcli ./internal/hostcli ./internal/experiment/plot ./internal/experiment/collectorcli`.

The verification script runs the frozen fixture comparison against its Go build.

## Management bootstrap

The local management check used one rootless Podman Kind control plane on
Kubernetes v1.37.0. The guarded graph brought up cert-manager v1.21.2, Cluster
API v1.14.2 and CAPH v0.3.17 with the locked inputs. The HostAgent ran from the
same pinned CAPH image and passed its authenticated health check. Every
provider install reached the verified state in the ownership journal.

Repeating the guarded management graph preserved the management API UID, the
HostAgent container ID, the journal contents and all Deployment UIDs and
generations. The management API admitted the workload infrastructure templates
and generated addon resources in server-side dry runs. The CAPI Cluster
inventory stayed empty throughout the check.

The fresh workload check ran one CAPH workload alongside its Kind management
plane. The local provider build based on v0.3.19 waits for bootstrap data before
booting VMs, finalizes VM resources on deletion, streams artifact checksums and
publishes root disks only after conversion completes. All three Cloud Hypervisor
nodes reached Ready and the workload API had a distinct identity and kubeconfig.
Repeated runs of the guarded graph preserved resource identities, VM units,
published ports and the ownership journal. Ordinary Cluster deletion released
the three VMs and their published ports.

The local pass used provider image manifest digest
`sha256:4211888d67ab6210a004ceec683f3f0b345a84eeae5e668c3636ed4d757cc71a`.
The lock pins CAPH v0.3.24, which includes these fixes. To start a fresh lab
against an isolated Podman host with a running HostAgent and k8netd, bind the
command to a private input directory.

```sh
k8labs cluster up --restore fresh --live-inputs /absolute/path/to/inputs
```

The directory must be owned by the invoking user and have mode `0700`.
Place the files below in it with mode `0600`.

- `cert-manager.yaml`, `core-components.yaml` and `caph.tar.gz` are the
  cert-manager manifest, CAPI core manifest and CAPH source archive from
  `versions.lock.yaml`. The command verifies their digests.
- `agent-address` contains the HostAgent's IPv4 address. Provide `ca.crt`,
  `manager.crt` and `manager.key` from the staged HostAgent TLS directory,
  and `id_ed25519.pub` from its SSH directory. The command authenticates
  the HostAgent before creating Kind.
- `workload.yaml` is an explicit multi-document bundle containing the selected
  CAPH Cluster, its templates and the generated addon Secrets and
  ClusterResourceSets. Supply exactly one Cluster in the configured namespace.

The command records ownership and operations in the input directory and writes
`management.kubeconfig` and `workload.kubeconfig` there. Reuse that directory
for repeat runs. An interrupted write with uncertain state requires recovery
before the graph dispatches any further effects. The preview remains available
through `k8labs --dry-run cluster up`.

## CAPH snapshot lifecycle

CAPH v0.3.24 supplies the authenticated disk import and VM resume operations.
Use one dedicated workload cluster per installation. Give the CLI access to
the same absolute artifact mount as HostAgent. Keep the live inputs, snapshot
store, and artifact mount in separate private directories. Run experiments
against the workload UID using the configured `global.lock_dir` for their
cluster lease.

Capture stops the owned VMs, saves the management etcd and Kind PKI, copies
the complete attached disk inventory, publishes the snapshot, and resumes
the same VMs. Use an explicit UTC snapshot ID and repeat it to finish an
interrupted publication. Keep the original live input directory for the
durable fence and publication journals.

```sh
k8labs snapshot capture 2026-12-22T06-46-00Z \
  --live-inputs /lab/live --store /lab/snapshots \
  --disk-root /lab/agent/state/vms --yes
```

Recover into a fresh Kind environment with an empty HostAgent inventory and
artifact mount. Supply the original installation file and the matching
HostAgent credentials, address, and networking configuration in the fresh
input directory. Place disk staging on the same filesystem as the artifact
mount in a private sibling directory. Supply the SHA-256 of a known ConfigMap
value from the source workload.

```sh
k8labs snapshot recover 2026-12-22T06-46-00Z \
  --live-inputs /lab/recovery --store /lab/snapshots \
  --disk-root /lab/agent/state/vms --disk-staging /lab/agent/state/recovery-copy \
  --sentinel l4-recovery-sentinel --sentinel-key value \
  --sentinel-sha256 "$sentinel_sha256" --yes
```

The command verifies the archive before changing the station. Keep the
original workload addresses and host ports free in the dedicated station.
Recovery pauses the CAPH controller, reserves the recorded network identities
and publishes the recorded endpoints before bringing the controller back.
Success requires
the captured management and workload identities, Ready workload nodes,
and a matching sentinel. Preserve the recovery input directory and disk
staging area if an operation is interrupted.

Use `cluster down --live-inputs` with `--snapshot-id`, `--store`,
`--disk-root` and `--yes` to capture a recovery point and delete the owned
workload. With `cluster shutdown --live-inputs /lab/live --yes`, the command
removes the management plane after the owned workload and CAPH machines
are gone. Published snapshots remain available. Use `snapshot prune` with
an explicit `--operation-id`, paths, and `--keep` to remove eligible snapshots
under the HostAgent fence. Retention protects current and backing references.
