# k8labs

k8labs is a Go CLI for a local Kubernetes lab built around Cluster API and
Cloud Hypervisor. Its lifecycle implementation is guarded and incomplete:
this checkout is not qualified for production deployment or general live lab
recovery. Dry-run plans and isolated tests are not successful live operations.

## Architecture

```text
Lab host
├── Kind management cluster: k8labs-mgmt
│   ├── kindnet and CoreDNS
│   ├── cert-manager
│   ├── Cluster API core
│   └── cluster-api-hypervisor manager
│       └── mTLS connection to the host Agent
└── HostAgent (rootless Podman/systemd user service)
    ├── /dev/kvm and Cloud Hypervisor
    ├── user D-Bus and k8netd
    ├── VM, firmware, and base-image state
    └── TLS listener on a dedicated Kind/Podman address
```

Kind is **management-plane-only**. It retains Kind's default `kindnet` CNI. Cilium is installed only in workload clusters through ClusterResourceSets.

The provider manager is a hardened in-cluster Deployment. It has no host networking, host paths, KVM device, D-Bus, k8netd socket, firmware, VM-state, or artifact mounts. The separately managed HostAgent is the only component with the bounded host inputs necessary to create VMs.

## Supply-chain and transport boundaries

`versions.lock.yaml` is authoritative for the Kind node, CAPH source release, provider image, cert-manager, Cluster API, and other cached inputs. Images are digest-only and the cache validates source SHA-256s and OCI-layout identity before management-plane mutation.

The HostAgent generates a local CA and distinct server/client leaves. The manager presents a client certificate carrying `spiffe://k8labs/provider/manager`; its client key and the Agent CA are mounted read-only into the manager. The Agent listener is bound to the first usable address after the discovered Kind/Podman gateway, not to the gateway, Kind nodes, or a Kubernetes Service.

The workload image reference in `capi/cluster.yaml` is an Agent-visible artifact key:

```text
/host-state/images/k8labs-base.qcow2
```

It must match the generated HostAgent artifact manifest exactly. Do not substitute a host filesystem path or a provider image reference.

## Build and installation

Use the Go version in `go.mod`. Install to a clean prefix, or repeat an identical
installation; existing partial or different installations are rejected.

```sh
make help
make build
prefix="$HOME/.local/k8labs"
make install PREFIX="$prefix"
(cd "$prefix" && sha256sum -c share/k8labs/SHA256SUMS)
"$prefix/bin/k8labs" --help
```

The installer checks that the CLI, guest helper and experiment suite report
the same release manifest. Their checksums provide local byte-integrity checks,
not provenance authentication. See [GO-TOOLS.md](docs/GO-TOOLS.md) for
development targets and [GO-MIGRATION.md](docs/GO-MIGRATION.md) for checks
and rollback.

## Current command limits

- Cluster and snapshot lifecycle writes require qualified ownership, inventory
  and fencing adapters; exposed plans fail closed where those are unavailable.
  `cluster adopt` is unsupported. Do not treat a dry-run as a deployment.
- Cache mutation requires an isolated root; a cold population needs an
  explicitly supplied local source. Image build is limited to preview and
  injected test builders until its production supervisor is qualified.
- `agent health` defaults to local checks. `agent health --rpc` makes an
  authenticated HostAgent RPC; `--offline` with RPC is blocked. Local artifact
  manifest digest checks verify local bytes, not the origin of those bytes.
- `--offline` refuses live cluster status and experiment preflight
  observations. `cluster status --dry-run --json` reports a skipped result.
- Experiment replay and simulation are synthetic. Live collection, production
  execution and recovery remain unqualified; the phase 8 fitter is absent and
  model export remains blocked by missing contracts.

Cloud Hypervisor is the active disposable VM qualification path. See
[GO-CLOUD-HYPERVISOR.md](docs/GO-CLOUD-HYPERVISOR.md) for standalone guest
and disk tests, [GO-CAPH.md](docs/GO-CAPH.md) for server mTLS tests and
[GO-CAPH-VM.md](docs/GO-CAPH-VM.md) for the provider VM probe. These checks do
not establish a production lab deployment.

## Development checks

```sh
make verify
```

The verification script runs Go tests, race tests, synthetic smoke and frozen CLI
fixtures; Go downloads verified dependencies as needed. The standalone comparison is
`scripts/go-cli-parity.sh /absolute/path/to/k8labs`: it checks 105 historical
fixture cases, three corrected image JSON results and invalid snapshot ID
rejection. See [GO-EXPERIMENTS.md](docs/GO-EXPERIMENTS.md) for synthetic
examples and their limits.
`make lint` is a separate optional diagnostic.
The [Taskfile mapping](docs/TASKFILE-MIGRATION.md) is historical, not a claim
that every mapped live operation is enabled.

## CPU research tools

From the repository root, `go run ./cmd/cpu-phase45-plan --workload phase4`
prints a historical workload preview. `go run ./cmd/cpu-phase7-incidents --plan`
previews the spike, ramp, eviction and drain scenarios. Neither command
launches workloads. See [Phase 4–6 Go tools](research/cpu-limits/phase4/GO-TOOLS.md)
for analysis of caller-supplied records and [Phase 8](research/cpu-limits/phase8/README.md)
for the reference service, load generator and offline pilot. The Phase 7 load
generator is limited to loopback targets. A preview or synthetic simulation is
not a qualified live campaign.

Building a custom kernel or using BCC tracing may require external Python-based
build tools or bindings in their respective environments. Those dependencies
are separate from the Go CLI and its development checks.
