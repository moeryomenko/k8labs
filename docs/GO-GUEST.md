# Go guest helper (experimental)

`k8labs-guest` accepts one JSON request on standard input and writes one JSON
response. It is not a general command runner. Version 1 supports `identity`
inspection and a `cpu-burn` operation using the existing
`research/sched-core-modes/experiments/cpu_burn.c` workload. CPU-burn support is
experimental; disposable local KVM and isolated SSH checks are described
below. It is not qualified for statistical campaigns. The helper does not
implement cgroup setup, scheduler changes,
warmup counters, latency probes, or whole-campaign orchestration.

## Guest configuration

The helper reads `/etc/k8labs/guest.json` for CPU-burn requests:

```json
{
  "state_root": "/var/lib/k8labs/guest",
  "cpu_binary": "/usr/local/libexec/k8labs/cpu_burn",
  "cpu_sha256": "<lowercase-sha256-of-reviewed-binary>"
}
```

Provision the binary from the existing source and record its compiler, flags,
and digest in the experiment binding. The configuration and binary must be
regular files owned by root or the helper user and must not be writable by
group or others. The pre-created state root must be a private directory owned
by root or the helper user. Paths must be absolute. The helper rejects a
request whose frozen digest differs from the locally configured digest, and
rechecks the executable before starting it.

Select the endpoint explicitly. The Go SSH adapter uses a fixed helper path,
a specified identity file and known-hosts file, and strict host-key checking.
It does not accept a remote command from the request. Install the helper at
`/usr/local/bin/k8labs-guest`. The transport and server require matching run,
attempt, operation and boot IDs, a protocol version, and a deadline.

## Attempt lifecycle

For `cpu-burn`, `prepare` records a fresh attempt and the absence of workers
and the start barrier. The manifest declares a pinned binary digest, a bounded
list of thread counts and durations, and an absolute expiry. `start` writes a
one-shot marker before launching a detached supervisor. Repeating `start` for
the same operation is rejected, including when a reply was lost. Inspect the
attempt and restore its baseline; use a new attempt only when the experiment
protocol permits replacement.

The supervisor starts the declared CPU workers with one shared start file. It
waits 500 ms before opening that barrier, matching the existing matrix startup
interval. Each worker inherits a stable lock. On expiry, the supervisor kills
and joins its workers; on supervisor death, Linux parent-death signals terminate
the reviewed worker processes. `stop` and `restore` signal a matching supervisor
using boot ID, process start time and pidfd, then wait to acquire the worker
lock before removing the barrier. A failed or timed-out cleanup is not proof of
restoration. Preserve the attempt and block new writes until recovery verifies
that workers are gone. The lock and one-shot markers are retained.

`collect` accepts only a completed attempt and returns worker JSON with SHA-256
checksums. Its results are raw workload output, not a statistical verdict. The
helper retains attempt files in the configured state root; it does not prune
or migrate them. Treat that root and the SSH credentials as sensitive.

## Rollback and qualification

Stop admission of new attempts before reverting the helper. Restore and verify
all outstanding attempts with the version that created them; retain their state
and artifacts. Do not retry a started attempt through a legacy runner. Leave a
lab blocked if worker fencing or restore cannot be verified. No legacy runner
is removed by this implementation.

The offline checks exercise temporary C workload processes, expiry, an
interrupted supervisor, inherited locks, duplicate starts, and a fake SSH
round trip:

```sh
go test -race ./cmd/k8labs-guest ./internal/guest ./internal/execx
```

These offline checks do not prove guest watchdog behavior under host failure,
workload timing equivalence, or kernel campaign readiness.

## Disposable Cloud Hypervisor qualification

The active guest and raw-disk checks use Cloud Hypervisor. See
[GO-CLOUD-HYPERVISOR.md](GO-CLOUD-HYPERVISOR.md) for pinned inputs and commands,
[GO-CAPH.md](GO-CAPH.md) for real server mTLS tests and
[GO-CAPH-VM.md](GO-CAPH-VM.md) for the provider VM probe.

## Historical QEMU guest qualification

The following QEMU checks are retained for rollback and historical evidence.
Their launchers additionally require `K8LABS_LEGACY_QEMU=1`; there is no
automatic fallback from Cloud Hypervisor.

On an explicitly assigned KVM-capable host, the opt-in harness boots two
separate, diskless VMs in a user and network namespace. It builds a private
initramfs with a static test PID 1, the guest helper, and the existing static
`cpu_burn` workload. It uses no host initramfs, network, SSH, disks or shared
directories. Each QEMU process has a 45-second deadline and KVM is required;
there is no software-emulation fallback. Temporary files are removed on exit.

```sh
K8LABS_LEGACY_QEMU=1 K8LABS_KVM_TEST=1 tests/kvmguest/run.sh
```

The default kernel is `/boot/vmlinuz-linux`; its digest and guest release are
printed. To test the pinned stock kernel, download the `kernel-core` RPM at
the URL in `versions.lock.yaml`, verify its SHA-256 against that lock, then
extract `./lib/modules/7.3.0-65.fc46.x86_64/vmlinuz` into a private directory
using `rpm2cpio` and `cpio`. Set `K8LABS_KVM_KERNEL` to its absolute path. The
harness accepts an override only when the extracted image SHA-256 is
`401d38d12a7f7fc9f535f7f9597937aba00dc45545911aff3222d0e4ffd0cf8f`.

Both boots must pass boot identity and wrong-boot rejection, one-shot CPU
dispatch and collection, interrupted-supervisor cleanup, expiry cleanup,
guest cgroup v2 quota readback and restoration, an empty owned process group,
and an unchanged separate guest cgroup. The test switches and restores the
guest scheduler mode when that kernel interface exists, otherwise reports a
skip. S04 uses the Go tuning session and file adapter with a real guest
debugfs mode and a test-only guest cgroup adapter; a child receives SIGINT and
the journal verifies cleanup. The G04 check verifies cleanup after a deadline
expires; it does not interrupt an active measured process. A separate Ginkgo
v2 spec times out while a CPU worker occupies a guest-owned cgroup. Registered
cleanup fences the worker, verifies the group is empty and removed, then
releases the boot-bound run lease; the test checks Ginkgo reports a timeout.
The harness requires distinct boot IDs and fails if cgroup restoration,
S04/G04, S05, or the Ginkgo timeout case is skipped. S05 uses a test-only
affinity adapter on a guest-owned process: it introduces real affinity drift,
interrupts an active guest pressure process, and verifies that the production
journal blocks a second operation until the original affinity is restored.
The harness also checks all five scheduler modes with the same digest-verified
CPU workload, fixed guest cgroup quota and weight, positive usage, and restored
mode and cgroup state. This is a capability check, not an experiment matrix or
statistical result. It does not qualify a production host-affinity or
steal-governor adapter.

For a separate short modes smoke, add `K8LABS_KVM_MODES_SMOKE=1` to the
command. One disposable boot executes the 20 cells from `kernel.Modes(1, 17)`
with a one-second window, no warmup, and the original static C workloads.
It prints `KVM-SMOKE-META` and `KVM-SMOKE-ROW` JSON, workload digests and
compiler flags. Rows include observed cgroup counters and settings, including
the nested QoS and quota cases. This deliberately short run is marked smoke
and must not be pooled with confirmatory or performance data.
It does not qualify guest behavior during host failure, kernel campaign
statistics, or management-plane recovery.

## Historical QEMU guest-disk test

`K8LABS_LEGACY_QEMU=1 K8LABS_KVM_DISK_TEST=1 K8LABS_KVM_KERNEL=/absolute/path/to/verified/vmlinuz tests/kvmdisk/run.sh`
creates a new temporary qcow2, boots a guest that writes and syncs a sentinel,
waits for shutdown, checks and converts the image to a standalone snapshot,
deletes the original, and boots the snapshot read-only to recover the sentinel.
The test checks the snapshot hash and rejects missing and truncated images. It
does not validate management-plane snapshot or recovery workflows.

## Historical QEMU SSH guest test

`K8LABS_LEGACY_QEMU=1 K8LABS_KVM_SSH_TEST=1 K8LABS_KVM_SSH_BASE=/absolute/path/to/verified/fedora-base.qcow2 tests/kvmssh/run.sh`
accepts only the SHA-256-pinned Fedora image from `packer/vars.pkrvars.hcl`.
It creates an ephemeral overlay, NoCloud seed, SSH client key and pinned guest
host key in a private temporary directory. QEMU and the client run inside a
new user and network namespace containing only loopback, with restricted
user-mode networking and a loopback-only forward. No host SSH keys, agent,
host network, guest share, or existing lab are used. Serial output supplies
the boot ID out of band. The test verifies host-key and wrong-boot rejection
and calls the production SSH adapter for the CPU helper lifecycle. The base
image hash is checked again afterward. The test destroys the guest and its
temporary keys and disk when it exits. It does not qualify transport recovery
from host failure or a production guest deployment.
