# VM boot blockers: where they stand

Not an evidence pack. This records what is now proven, what is not, and what
the next agent should not re-derive.

Date: 2026-11-03. Working directory: `/home/eryoma/workspace/blog/k8labs`.

## Blocker 1: HostAgent port ownership

**Status: the orphan-release path works. The control-plane recreation does
not.**

The release path now releases orphaned reservations on the real host: 49 of 51
rows cleared in one run, `network_resources` 51 -> 29. Four argv/staging
defects and one JSON defect were fixed along the way; every one is pinned by a
test in `k8labs-core/src/cluster/inventory/tests.rs`:

- `-import-path` is not a grpcurl flag (it is `protoc`'s).
- `grpcurl` must not be repeated: the image entrypoint already is it.
- The `-proto` file is named relative to a `--workdir` inside its mount.
- The staged descriptor and certificates are `0644`; only the directory is
  `0700`.
- `release_request` must produce exactly one JSON object. The `-d` payload used
  to run into the endpoint argument because the format string was one closing
  brace short.

### What still blocks

The **control plane** machine is recreated: Machine
`k8labs-hrrds-0` (uid `debd9738…`) is created alongside
`HypervisorControlPlane` `k8labs-hrrds` (uid `ece048aa…`), and the provider
asserts the port against owner `ece048aa…` on its first reconcile at 11:01:17 —
before the CLI's release step runs at 11:01:00..15. The two worker machines in
the same run match their Machine UIDs and provision normally.

So the next step is the provider's control-plane path, not the release
predicate. Questions worth answering there:

- Why is the Machine's reservation requested under the control-plane owner UID
  rather than the Machine UID?
- Is the Machine recreated (deleted and re-created with a new UID) after the
  provider has already recorded a reservation for the first one?

### Two agent-side failures

Two rows fail with
`stop unit "k8slab-vm-<uid>.service": Unit ... not loaded.` The agent treats a
missing unit as `Internal` rather than as already-stopped. Not fixed: the fix
belongs to the agent (outside this repository's Rust tree) or to treating that
message as success in `delete_vm_with_request`.

## Blocker 2: `/tmp/ch-capi` durability

**Status: fixed and proven on the host.**

`ensure_api_socket_root` rejected any ancestor not owned by the caller, and
`calling_uid` derived the caller's identity from the nearest existing ancestor,
so a deleted root was compared against `/`'s owner. It now reads the process's
own uid. Proven with `rm -rf /tmp/ch-capi && k8labs agent start`; the root is
recreated `0750` and the unit is `active`. Regression test:
`api_socket_root_is_recreated_after_removal`.

## Restore path

Two defects were found and fixed while running the restore:

- The restore applied workload manifests without checking that the restored
  keyspace had the provider CRDs. `bootstrap_management_plane` (extracted from
  `fresh`) now runs after a restore when `detect` reports the plane is not
  bootstrapped.
- Rolled controllers were restarted without waiting for the new pods, so the
  following apply hit `connect: connection refused` (clusterIP of old pods).
  `roll_controllers` now runs `rollout status` for each deployment.

Neither is proven end to end yet: the control-plane blocker fails the cluster
before a restore can be exercised.

## Verification state

`cargo fmt --check` clean, `cargo clippy --all-targets -D warnings` clean,
725 Rust tests and 193 Python tests passing.

The file `k8labs-core/src/cluster/tests/inventory.rs` was **not mounted** by
anything (`cluster/tests/mod.rs` never declared it), so six tests in it never
ran. It is deleted; the live tests are in `inventory/tests.rs`.
