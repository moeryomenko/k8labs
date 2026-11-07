# k8labs

k8labs provisions reproducible local Kubernetes workload clusters on KVM through Cluster API. The management plane is an owned Kind cluster; Cloud Hypervisor VMs and host integration remain outside it.

## Architecture

```text
Lab host
├── Kind management cluster: k8labs-mgmt
│   ├── kindnet and CoreDNS
│   ├── cert-manager
│   ├── Cluster API core
│   └── cluster-api-hypervisor v0.3.15 manager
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
/host-state/images/k8labs-custom-kernel.qcow2
```

It must match the generated HostAgent artifact manifest exactly. Do not substitute a host filesystem path or a provider image reference.

## Prerequisites

- The `k8labs` binary (`cargo build --release`, or `cargo run --`).
- Rootless Podman and a working systemd user instance.
- A KVM-capable host with `/dev/kvm`; the current user belongs to `kvm`.
- `kind`, `kubectl`, `skopeo`, `podman`, `cloud-hypervisor`, `openssl`,
  `etcdctl`, `sqlite3`, and the tools checked by `k8labs validate --deep`.
- `guestfs-tools` (`virt-resize`) and `dosfstools` (`mkfs.vfat`) for the
  two-UKI comparison image's 256 MiB ESP.
- A populated verified cache. Populate it while connected:

```sh
k8labs cache populate
```

No sibling capishim or provider checkout, source build fallback, mutable image
tag, or implicit management-plane image pull is used.

## Common workflow

```sh
k8labs cache populate      # download and verify the locked artifacts
k8labs image build         # bake build/k8labs-base.qcow2 and build/CLOUDHV.fd
k8labs cluster up          # network, HostAgent, Kind, CAPI/CAPH, workload, kubeconfig
k8labs cluster kubeconfig  # print the workload admin kubeconfig
k8labs cluster down        # snapshot the cluster, then stop it
k8labs cluster up          # restore the latest snapshot
```

The kernel pair is built by the scripts under `scripts/` and consumed by the
bake; see `docs/TASKFILE-MIGRATION.md` for the one-to-one mapping from the
retired Task targets.

The comparison image needs a 256 MiB ESP for the two signed UKIs. Prepare
`build/fedora-cloud-base-esp.qcow2` once from the Fedora Cloud source (resize
`/dev/sda2` to 256M, format it, and update the `/boot/efi` UUID in
`/etc/fstab`), then bake with the scratch variable file:

```sh
k8labs image build --var-file vars.scratch.pkrvars.hcl
```

Management API operations use `kind-k8labs-mgmt`:

```sh
kubectl --context kind-k8labs-mgmt get clusters.cluster.x-k8s.io
```

## Lifecycle commands

| Command | Effect |
|---|---|
| `k8labs validate [--deep]` | Validate the configuration, the dependency lock, and the CAPI manifests. |
| `k8labs cache populate` / `verify` / `prune` | Maintain the lock-keyed artifact cache. |
| `k8labs image build` / `list` / `status` | Bake the workload image and report what is on disk. |
| `k8labs agent install` / `start` / `status` / `health` / `logs` | Render, start, and inspect the separately managed HostAgent. |
| `k8labs network setup` / `teardown` / `status` | Bring the workload bridge and k8netd up or down. |
| `k8labs cluster up` | Create the cluster, or restore it from a snapshot. |
| `k8labs cluster down` | Snapshot the cluster, then stop the VMs and the Kind management plane. |
| `k8labs cluster shutdown` | Delete the cluster and every snapshot it owns. |
| `k8labs cluster status` / `kubeconfig` / `list` | Inspect the cluster and export its admin kubeconfig. |
| `k8labs snapshot list` / `restore` / `delete` / `verify` / `prune` | Manage the snapshot store. |

`cluster down` is non-destructive for cluster state: it captures etcd, the Kind
PKI, the CAPI objects, and the VM disks, then stops everything. `cluster
shutdown` is the destructive one and asks for confirmation unless `--force` is
given.

## Development checks

```sh
cargo test            # the CLI (unit, integration, and doctests)
uv run pytest -q      # the remaining Python tooling
uv run ruff check scripts tests
```

The focused migration tests cover cache identity, no-host-resource Kind
configuration, HostAgent artifact/Quadlet boundaries, provider manager
patching, NetworkPolicy, management lifecycle targets, and multicluster
management-context use.

## Development checks

```sh
uv run pytest -q
uv run ruff check scripts tests
```

The focused migration tests cover cache identity, no-host-resource Kind configuration, HostAgent artifact/Quadlet boundaries, provider manager patching, NetworkPolicy, management lifecycle targets, and multicluster management-context use.

For detailed host setup and offline operation, see [docs/setup.md](docs/setup.md).
