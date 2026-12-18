# linux-sched — environment gate findings

Recorded Phase 2 (kernel and tooling compatibility) results for the lab this
series runs on. A gate that fails stops the series before any workload run.

Measured on the live cluster (`build/kubeconfig`), worker
`k8labs-md-0-2fsd4-s5k98-pzps7`, by loading a read-only host mount into a
non-privileged Pod and reading the results from the container termination
message (see "Transport" below).

## Kernel — PASS

| Check | Value |
|---|---|
| Kernel release | `7.2.7-200.fc44.x86_64` |
| `CONFIG_SCHED_CLASS_EXT` | `y` |
| `CONFIG_BPF_SYSCALL` / `CONFIG_BPF_JIT` | `y` / `y` |
| `CONFIG_DEBUG_INFO_BTF`, BTF blob | `y`, `/sys/kernel/btf/vmlinux` present |
| `/sys/kernel/sched_ext` | present |
| CID-form sched_ext (`scx_bpf_cid` kfuncs, `sched_ext_ops_cid`) | present |
| Worker vCPU | 2 |

The stock Fedora kernel already exposes the **CID-form** sched_ext API that
`scx_mavd` needs, so no custom kernel build is required for that reason.

Note: `versions.lock.yaml` pins kernel `7.2.5-200.fc44` while the running nodes
report `7.2.7-200.fc44`; the lock and the image need reconciling before
confirmatory runs.

## Observer tooling — node-native

`scx-scheds` is **not** in the Fedora 44 repositories. The scheduler binaries are
therefore built from the local `scx/` checkout (the build host has clang 23,
above the clang 22 floor for `scx_mavd`).

The observer tools *are* packaged and are installed into the node image by
`packer/scripts/01-configure-system.sh`:

| Package | Provides |
|---|---|
| `bpftrace` | the `sched_*` trace probe |
| `kernel-tools` | `perf sched` |
| `bcc-tools` | `runqlat`, `runqlen` |
| `python3-bcc` | BCC Python bindings |
| `bpftool` | BTF inspection |

`linux-sched-observer-check` fails if any of these leave the image provisioner
or if a privileged observer manifest reappears.

## Scheduler builds — PASS

The three sched_ext schedulers build from the local `scx/` checkout:

| Item | Value |
|---|---|
| Source revision | `f396a010f873bea5cb4f9f1d621a25e3eecd087f` |
| Build host toolchain | cargo/rustc 1.99.0, clang 23.1.3 |
| `scx_bpfland`, `scx_lavd`, `scx_mavd` | all build |
| `bpftool`, `pahole` | not required (scx uses the vendored `vmlinux.tar.zst`) |

`scx_mavd` builds with clang 23, above the clang 22 floor the cid form requires.
Performance measurements must use **release** builds; debug builds are only for
the build gate. Release artifacts (`target/release/`):

| Scheduler | Bytes | sha256 |
|---|---|---|
| `scx_bpfland` | 9046038 | `b13a1365583d2c5456a2f6dc3a992ca07bf633308bc2920223195818e0ae48f0` |
| `scx_lavd` | 12862251 | `6ceff4e0f369e06fd9d9d69e7f4cbb7626151f918bce929aa805c1dffe98245f` |
| `scx_mavd` | 13239568 | `0d89e6b1270e8feb228db23fdee4098af7c9306a0a390331215a2e3e47f8c981` |

## Observer DaemonSet — deployed and verified

A capability-scoped observer DaemonSet (`observers/observer-daemonset.yaml`)
runs one Pod per research worker. Verified on the live cluster:

- 3/3 observers Ready on the three `k8labs-md-0-*` workers; the control-plane
  node is excluded because it is not labelled.
- Inside an observer: `bpftrace` counts host scheduling activity
  (`tracepoint:sched:sched_switch` → 5925 events in 2 s).

**Node roles are unlabelled.** Every node reports `ROLES <none>` and the
control-plane node carries neither `node-role.kubernetes.io/control-plane` nor a
taint. Any `!node-role.kubernetes.io/control-plane` selector therefore matches
*all* nodes. Membership is expressed by the opt-in label
`linux-sched/research=observer` instead.


## BCC — RESOLVED via the CO-RE tools

BCC 0.35 cannot compile against the 7.2 headers:

```
include/linux/fs.h:2440:15: error: static assertion failed due to requirement
'sizeof(struct filename) % 64 == 0'
```

No newer BCC is published for Fedora 44 (only `0.35.0-5.fc44`). The fix is not a
newer BCC but the **CO-RE** variants shipped in `libbpf-tools`
(`0.35.0-5.fc44`), which use libbpf and the kernel's BTF instead of compiling
against kernel headers:

| Tool | Provides |
|---|---|
| `bpf-runqlat` | `/usr/bin/bpf-runqlat` |
| `bpf-runqlen` | `/usr/bin/bpf-runqlen` |

Verified in an observer on kernel `7.2.10`: `bpf-runqlat 1 3` produced a
run-queue latency histogram.

`libbpf-tools` is installed by the node image and by the observer, and the
capture path prefers `bpf-runqlat` over the BCC `runqlat`. `kernel-devel` is
still installed so the legacy BCC tools remain usable where they work.

## Kernel pin — VERIFIED on the live cluster

The redeployed cluster runs the pinned kernel on every node:

| Node | Kernel |
|---|---|
| control plane | `7.2.10-200.fc44.x86_64` |
| 3 workers | `7.2.10-200.fc44.x86_64` |

Inside an observer pod: `uname -r` → `7.2.10-200.fc44.x86_64`,
`/lib/modules/7.2.10-200.fc44.x86_64/build` **present**, `/usr/src/kernels/`
holds the matching tree. The `kernel-devel` install and the read-only
`/lib/modules` + `/usr/src/kernels` mounts do what they were meant to.

## Management-plane provider defect (workaround applied)

The pinned provider image cannot reach the workload apiserver, so a cluster can
never finish provisioning:

| Fact | Value |
|---|---|
| Pinned/ live image | `ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:e0fc1a9a…` |
| Built from source commit | `4206c463` (v0.3.15) |
| `21ac0d1 fix: use published management endpoint` in that commit? | **No** |
| Present in `cluster-api-hypervisor` HEAD (`8a11cc4`)? | **Yes** |

The pre-fix image calls the healthz seam with a literal `127.0.0.1`, which
inside the provider pod is *the pod's own* loopback, so the probe always fails,
`ControlPlaneInitialized` stays false, and the `<cluster>-kubeconfig` secret is
never published. The source fix passes `host.containers.internal`, which a
management pod resolves to `169.254.1.2` and can reach.

`hostNetwork: true` does **not** help: the Kind node container uses
`NetworkMode=bridge`, so its loopback is not the lab host's either.

Workaround: `go run ./cmd/provider-loopback-forward` requires explicit target
flags, an approved immutable image digest and `--confirm-apply` for a patch;
see [the operator guide](../../docs/GO-PROVIDER-LOOPBACK.md).

`go run ./cmd/provider-loopback-forward` reads the control-plane
HypervisorMachine's `status.publishedPorts` and installs a `loopback-forward`
socat sidecar in the provider Deployment that forwards the published apiserver
and etcd ports from the Pod loopback to `169.254.1.2`. It is idempotent, so it
can be re-run after any management-plane rebootstrap. The ports are read at run
time because they are allocated per cluster.

**Durable fix:** release a provider image from `cluster-api-hypervisor` HEAD
(contains `21ac0d1`), update `versions.lock.yaml` (source commit + image
digest), `task prepare`, redeploy, then delete the workaround.

## HostAgent image loss (environment gotcha)

While debugging, the HostAgent entered a restart loop (`restart counter is at
482`) with `ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:e0fc1a9a…: image
not known` — the agent's container image was gone from local Podman storage. The
provider manager then crashlooped with `dial tcp 10.89.0.2:9444: connect: no
route to host`, because it checks agent health at startup.

`task host-agent-install` reloads the image and restores the agent; the manager
recovers. Worth knowing because the symptom (provider crashloop) looks like the
endpoint bug but is a different failure.

## HostAgent restart loop — two causes

The agent flapped with `restart counter` in the hundreds, which also made the
provider manager crashloop (`dial tcp 10.89.0.2:9444`). There were two causes,
and fixing only one was not enough.

1. **Buffered artifact digests (OOM).** `internal/agent/executor/executor.go`
   hashed artifacts with `os.ReadFile` + `sha256.Sum256`, so hashing the 4.1 GiB
   base image spiked the agent's resident set by that much. On a host with
   2.7 GiB free the OOM killer took it out. Fixed at the source
   (`cluster-api-hypervisor` `9633fed`): digests are streamed; the digest is
   unchanged. **Needs a rebuilt agent image to take effect** — the running agent
   still has the defect.
2. **Missing host path.** The quadlet binds `/tmp/ch-capi`, but `/tmp` had been cleaned,
   so the container failed with `statfs /tmp/ch-capi: no such file or
   directory`. Recreating the directory restores the agent.

Contributing factor: the host was out of memory (30 GiB RAM, 2.7 GiB free,
swap 100% full). Two stray `/usr/bin/clangd` processes held ~12.8 GiB of swap;
stopping them freed ~5 GiB of RAM and ~10 GiB of swap and let the agent finish
startup.

Open gap: nothing recreates `/tmp/ch-capi` after a `/tmp` cleanup, so this
recurs. A user `tmpfiles.d` entry, or moving the socket root out of `/tmp`,
would close it.

## sched_ext arms — RESOLVED

Attaching now works. Three separate causes had to be fixed together; each one
alone still produced `EINVAL`.

1. **Kernel ABI gap.** The compiled object's `sched_ext_ops` must match the
   running kernel's:

   | Build | `struct sched_ext_ops` |
   |---|---|
   | Fedora `7.2.10-200.fc44` | 472, vlen=45 |
   | `scx` v1.1.3 (dump `v7.2-rc6`) | 512, vlen=51 |
   | `scx` main (dump `v7.3-rc5`) | 528, vlen=53 |

   The scx dumps come from the sched_ext development tree, which is ahead of
   mainline, so Fedora 44's kernel was behind every recent scx release. Fix:
   boot a **7.3 kernel** and **rebuild scx against that kernel's BTF** — then the
   match is by construction (verified: object 512/51 == kernel 512/51).
   The node image now installs `7.3.0-0.rc7…fc46` from a pinned rawhide repo.
2. **Missing `/boot` in the observer.** libbpf resolves `kcfg` externs from the
   kernel config; without it the load failed with `EINVAL` and the only error
   line was `failed to open system Kconfig`. Fix: mount the host `/boot`
   read-only.
3. **Stale stats socket.** A socket at `/var/run/scx/root/stats` blocks the next
   attach (`Error: deleting …stats: Permission denied`). Root cannot unlink the
   socket, but renaming its directory works: `mv /var/run/scx /var/run/scx.stale`.

Verified in an observer on `7.3.0-0.rc7…fc46`: `scx_bpfland` attaches, holds for
30 s, and detaches cleanly (`EXIT: unregistered from user space`,
`Unregister scx_bpfland scheduler`). `scx_lavd` verifies the same way through the
runner.

Two further things were needed for the runner to drive the arms, both found by
running it: a process started through `kubectl exec` dies with that exec, so the
scheduler is supervised by a long-lived local `kubectl exec`; and the binary is
exec'd through `sh -c` because the runtime refuses a hostPath binary directly.

### Rebuilding the schedulers against the pinned kernel

The binaries must be built against the running kernel's BTF, or the struct_ops
match fails. Do this in a **worktree**, so the user's scx checkout stays clean,
and put that worktree **outside `/tmp`**: `/tmp` is a tmpfs here and a cleanup
wiped a previous worktree and its built binaries, which is what
`linux-sched-scx-stage` then fails on. (`<ver>` is the kernel version, `<sha12>`
the first 12 hex of the kernel commit; on `7.3.0-0.rc7…fc46` that is
`7.3.0-rc7` and `4056b3c9d3c9`.)

```sh
git worktree add <durable-path>/scx-kern <rev> && cd <durable-path>/scx-kern

# 1. Dump the running kernel's BTF. bpftool and the BTF mount live in the
#    observer, so run this there and write the result outside the Pod.
kubectl -n linux-sched exec <observer-pod> -- \
    bpftool btf dump file /sys/kernel/btf/vmlinux format c > dump.h

# 2. bpftool's output has no diagnostic pragmas, but scx's vendored dumps do;
#    build the header the same way, then apply the cpumask fixup.
{ printf '#pragma clang diagnostic push\n#pragma clang diagnostic ignored "-Wmissing-declarations"\n'; \
  cat dump.h; \
  printf '#pragma clang diagnostic pop\n'; } > wrapped.h
cp wrapped.h vmlinux.h
python3 scripts/fixup_vmlinux_h.py vmlinux.h

# For the pinned kernel this must come out at exactly 3646786 bytes. A different
# size means a different kernel or a missed step.

# 3. Install it beside the vendored dumps and repoint the symlink.
install -m 0644 vmlinux.h "scheds/vmlinux/arch/x86/vmlinux-v<ver>-g<sha12>.h"
ln -sfT "vmlinux-v<ver>-g<sha12>.h" scheds/vmlinux/arch/x86/vmlinux.h

# 4. Rebuild the tarball the build actually consumes, then build. The tarball
#    mirrors scheds/vmlinux/ (25 members, every arch), so it is built from that
#    directory rather than assembled by hand; a fresh worktree needs no
#    `cargo clean`, but an existing one does, because the compiler BPF object is
#    cached and `cargo clean -p` does not remove it — a partial clean silently
#    rebuilds against the old dump.
tar --zstd -cf rust/scx_utils/vmlinux.tar.zst -C scheds vmlinux
cargo build --release -p scx_bpfland -p scx_lavd
```

The result is a container-side `sched_ext_ops` of 512/51 against the kernel's
512/51. Stage the binaries with that worktree as the source:

```sh
LINUX_SCHED_SCX_ROOT=<durable-path>/scx-kern task linux-sched-scx-stage
```

## `scx_mavd` — RESOLVED by the pinned linux-next source

**Resolved.** The two interfaces `scx_mavd` and `scx_nitosis` need are present in
the pinned upstream source, so the custom kernel needs no private patches:

| Interface | Pinned source location |
|---|---|
| `BPF_F_ARENA_SCALAR` | `include/uapi/linux/bpf.h` |
| `bpf_jit_supports_arena_scalar` (x86) | `arch/x86/net/bpf_jit_comp.c` |
| `sched_ext_ops.sub_cid_sched_updated` | `kernel/sched/ext/internal.h` |

Source pin: linux-next `next-20261016`
(`2efb7a11f1aa4d2dc285fe2680cca22cb9f72f64`), verified by fetching that exact
commit and grepping the three locations above. See
`go run ./cmd/kernel-source-gate` and `kernel_source_pinned.yaml`.

The historical blocker below is kept because it explains why the earlier
Fedora/rawhide pin could not run `scx_mavd`.

### Historical blocker — Fedora/rawhide could not supply the flag

`scx_mavd` is the only arm on the **cid** path, and on the previous pinned
kernel it fails to load with `EINVAL` and no verifier log:

```
libbpf: prog 'scx_lib_init_probe': BPF program load failed: -EINVAL
Error: Failed to load BPF program
Caused by: Invalid argument (os error 22)
```

This is not the kernel ABI and not the kcfg problem. `scx_mavd/build.rs` passes
`-DSCX_ARENA_SCALAR`, so the object carries the `__SCX_MARKER_arena_scalar`
rodata marker; the cid open path reads that marker and sets `BPF_F_ARENA_SCALAR`
(`1 << 8`) on **every** program. The running kernel predates that flag:

- `kernel/bpf/syscall.c:2948` returns `-EINVAL` for any `BPF_PROG_LOAD`
  `prog_flags` bit outside its known set, before the verifier runs — which is why
  there is no verifier log to read.
- In this tree the known set tops out at bit 7, with
  `BPF_F_TOKEN_FD = (1U << 16)`. Bit 8 is not in it.
- The flag itself (`4c651a91bdfc` in bpf-next) is not in `include/uapi/linux/bpf.h`
  and is due in v7.4.

It is the flag and not the probe's attach target: bpftrace attaches
`fentry:bpf_scx_reg_cid` on this kernel without error, and both `bpf_scx_reg` and
`bpf_scx_reg_cid` are present as functions in kallsyms and in the kernel BTF.

The marker cannot simply be dropped, because `scx_mavd`'s sources now compile
only under scalar-arena semantics — removing `-DSCX_ARENA_SCALAR` fails to build:

```
src/bpf/lavd.bpf.h:366:9: error: returning '__arena_global struct cpdom_ctx *'
    from a function with result type 'struct cpdom_ctx *' changes address space of pointer
```

Loading the scalar-built object *without* the flag is not an option either: the
JIT adds the arena base only under the flag, so the scheduler would dereference
ordinary addresses and corrupt memory. The change that introduced this for
`scx_mavd` is `6b9fe0d69` ("scx_mavd: Drop the __arena tags"), 2026-10-07.

So `scx_mavd` runs in this lab only under a kernel that has the flag (v7.4), or
as the pre-`6b9fe0d69` revision built in the classic arena form.

Decision (historical, now superseded): `scx_mavd` was deferred from the series
while no kernel with the flag was available. The pinned linux-next source above
resolves this, so the arm is no longer deferred on interface grounds; it is
gated only by the runtime build/attach checks every arm must pass.

Note the BCC situation is unrelated: `libbpf-tools` CO-RE binaries cover the
run-queue metrics, and `kernel-devel` is deliberately not installed when the
kernel comes from a different release's repository (it dragged that release's
dependency set into the image).

## Transport — FIXED (logs/exec), SSH not used

**Capability-scoped Pods work.** A Pod with `hostPID: true` and capabilities
`BPF`, `PERFMON`, `SYS_ADMIN`, `SYS_RESOURCE`, `SYS_PTRACE`, `IPC_LOCK` starts
normally — unlike a `privileged: true` Pod, which fails with
`mknodat /dev/loop0: Permission denied`. In that Pod, `bpftrace` attaches probes
and observed host scheduling activity (8598 `sched_switch` events in 3 s). So
BPF tracing does **not** require the privileged flag on this lab.

**`kubectl logs` / `exec` were forbidden, now fixed.** The apiserver's kubelet
client authenticates as `kube-apiserver`, but
`rbac/03-kube-apiserver-proxy.yaml` only bound `kubernetes`, so every call failed
with `Forbidden (user=kube-apiserver, ... resource=nodes, subresource=[proxy])`.
Adding the `kube-apiserver` subject to `system:kube-apiserver-proxy` repairs it:

```
kubectl -n kube-system logs cilium-8mf8v --tail=2   # now returns log lines
kubectl -n kube-system exec cilium-8mf8v -- true     # now succeeds
```

The manifest change is committed so a rebuilt cluster keeps the fix.

Still broken: **SSH to the VMs.** TCP connects to ports 22 on all four nodes, but
no SSH banner ever arrives (`Connection timed out during banner exchange`), so
any SSH-driven transport remains unusable.

**Protocol deviation — no per-arm reboot.** The frozen protocol reboots the
worker between scheduler arms to clear state. Rebooting needs SSH (or an
equivalent host hook) that this lab does not have, so each arm instead starts
from a killed-observer, quiescent guest: leftover `scx_` processes are killed
and the guest must sit below the idle threshold for the hold period before the
arm begins. Weaker than a reboot; recorded here rather than silently changed.

What works today: image pulls, `kubectl apply/get/delete/logs/exec`,
capability-scoped and non-privileged Pods, read-only host mounts, and the
container termination message as a small (≈4 KiB) result channel.

## Packaging notes (Fedora 44)

| Tool | Package | Path |
|---|---|---|
| `bpftrace` | `bpftrace` | `/usr/bin/bpftrace` |
| `perf` | `perf` (not `kernel-tools`) | `/usr/bin/perf` |
| `runqlat`, `runqlen` | `bcc-tools` | `/usr/share/bcc/tools/` |
| BCC Python bindings | `python3-bcc` | — |
| `bpftool` | `bpftool` | `/usr/bin/bpftool` |

`runqlat`/`runqlen` are **not** on `$PATH`; they live under
`/usr/share/bcc/tools/`.

| Tool | Package | Path |
|---|---|---|
| `pgbench` | `postgresql-contrib` (**not** `postgresql`) | `/usr/sbin/pgbench` |
| `wrk2` | built at bake time from `gcc`, `make`, `openssl-devel`, `zlib-devel` | `/var/lib/linux-sched/bin/wrk2` |

## Workload fixtures

The workload inputs are baked onto the node image rather than shipped in a
container image: the lab has no PVC and no SSH to the VMs, and the workload Pods
and the observer mount the same host paths, so every arm reads byte-identical
inputs.

| On the node | Mounted at | Used by |
|---|---|---|
| `/var/lib/linux-sched/fixtures/input.mp4` | `/fixtures/input.mp4` | `ffmpeg`, `mixed` |
| `/var/lib/linux-sched/fixtures/pgbench.sql` | `/docker-entrypoint-initdb.d/01-pgbench.sql` | `postgres` |
| `/var/lib/linux-sched/fixtures/transactions.sql` | `/fixtures/transactions.sql` | the `pgbench` load |
| `/var/lib/linux-sched/bin/wrk2` | `/usr/local/bin/wrk2` | the `wrk2` load |

- **Clip.** Big Buck Bunny 320x180 (CC-BY 3.0, Blender Foundation), verified by
  SHA-256 as the archive and again as the extracted file, so a truncated or
  substituted download cannot reach a run.
- **Snapshot.** pgbench at scale 10, taken with the node's PostgreSQL 18.6 and
  dumped plain so the pinned image's entrypoint replays it. The Pod keeps no
  state, so every arm re-initialises from the same data — that is what makes the
  arms comparable. The image is pinned to the same major version, because a dump
  cannot be restored into an older server: the original `postgres:17.2-alpine`
  could not have read this dump at all.
- **wrk2.** Built from commit `44a94c1`, because Fedora packages `wrk`, which
  cannot hold a fixed offered rate (`-R`) and so cannot measure latency under a
  fixed load.
- **pgbench.** Installed into the observer with dnf instead of mounted: the load
  runs inside the observer container, and a client from the container's own
  repositories matches its libpq.

Both fragile steps were verified in a throwaway Fedora 44 pod using exactly the
packages the bake installs, rather than assumed:

```
PG_SERVER=18.6      PGBENCH=/usr/sbin/pgbench      WRK2_BYTES=627048
wrk 4.0.0 [epoll]
DUMP_BYTES=95993179 DUMP_TABLES=4                  PROBE_OK
```

Three things that check turned up, each of which breaks the bake:

- `zlib-devel` is required: `wrk2`'s `hdr_histogram.c` includes `zlib.h`, and the
  build stops there rather than degrading.
- `pgbench` lives in **`postgresql-contrib`** on Fedora, not in `postgresql`.
  With only `postgresql`, the snapshot step fails *and still writes a
  valid-looking dump* of the empty database, so the mistake survives a careless
  check. The probe asserts the dump's table count for that reason.
- `wrk2` links `libssl.so.3`/`libcrypto.so.3`, so the observer image needs
  `openssl-libs`; mounting the binary alone is not enough.

The snapshot is ~96 MB of plain SQL (pgbench scale 10: 1M accounts plus the
branches, tellers and history tables) and the clip is ~65 MB, so the node image
grows by roughly 160 MB. `pgbench_scale` in the packer variables changes that.

The observer's fixture mounts are `type: Directory`, not `DirectoryOrCreate`: an
observer without fixtures can only produce empty samples, so it should refuse to
start rather than run.

## Observer processes died with their exec

The capture started each observer by backgrounding it inside the Pod through
`kubectl exec` and returning immediately. A process started that way is killed
when the exec session ends — the same behaviour that killed the sched_ext
schedulers — so all three observers were dead within a second and the capture
either failed its own liveness check or copied empty artifacts. That is why
`runqlat.txt` was always empty.

Each observer is now supervised by a long-lived local `kubectl exec` that stays
open for as long as the observer should run, and its remote pid is recorded for
a belt-and-braces kill on cleanup. Verified against a live worker: a capture
that previously produced nothing now yields an 8 KB runqlat histogram and a
4.8 MB `perf.data`, with no observer processes left behind on the node.

## Containers cannot unlink socket files

A container on this lab cannot remove a socket file, even as root:

```
$ python3 -c "import socket; socket.socket(socket.AF_UNIX).bind('/tmp/x.sock')"
$ rm -f /tmp/x.sock
rm: cannot remove '/tmp/x.sock': Permission denied
$ mv /tmp/x.sock.d /tmp/x.sock.old     # renaming the directory does work
```

Two separate failures trace back to this, and it is the host's policy rather
than any image: the same thing happens on both `alpine` and Debian-based images.

- The sched_ext stats socket at `/var/run/scx/root/stats` blocked the next
  scheduler start, which is why `scx_reset` renames its directory.
- The PostgreSQL image's entrypoint runs a temporary server to execute
  `/docker-entrypoint-initdb.d`, stops it, and then starts the real server. The
  temporary server's socket survives its own shutdown, so the second start dies
  with `could not bind Unix address "…/.s.PGSQL.5432": Address in use` and the
  Pod never serves. The workload therefore starts PostgreSQL **once** and
  restores the snapshot itself, which removes the second bind entirely.

## The batch metric has to be wall-clock bounded

The FFmpeg scenario bounded its work with `-t 180`, which limits the *media*
duration, not the wall-clock window. The encoder runs at roughly 22x real time,
so it produced the whole 180 s of video in about 8 s and then exited: the frame
count was always 4320 and `frames / 180` was always 24.0, for every arm — a
constant that cannot distinguish schedules, from a scenario that looked healthy.

The job is now bounded by wall clock (`timeout --signal=INT 180`) on a looping
input, so it encodes as fast as it can for the whole window and the frame count
is a throughput. The same applies to the FFmpeg co-tenant in the mixed scenario.

Its window parser also had to change: `ffmpeg` reports both a media position
(`time=`) and a wall-clock position (`elapsed=`), and with a faster-than-real-time
encoder media time reaches the window end long before wall time does. Taking the
warmup boundary from the media position would count the whole run as measured
work. The parser uses `elapsed=`.

## Workload lifecycle in a capture

Two lifecycle steps were missing, and both produced misleading samples rather
than visible failures:

- The load was started against a Pod that was still initialising, so a sample
  could measure nginx coming up or PostgreSQL replaying its snapshot instead of
  the workload. The capture now waits for the arm's workload Pod to report Ready
  before the load begins, and — for the workloads that expose a Service — for the
  Service to actually have a ready endpoint. Pod readiness alone was not enough:
  the load runs on another node and reaches the workload through the Service, and
  a Ready Pod whose EndpointSlice had not been programmed yet still refused
  connections, which is how the first postgres sample failed. Endpoint presence
  is still not reachability, so each load-driven scenario declares a
  protocol-level probe (`pg_isready`, an HTTP request) which the capture runs
  from the load node until it succeeds before any measured work starts.
- A podlog-sourced metric (`ffmpeg`, `stress-ng`) was read from the workload log
  right after the load, while the job was still running, so the log held only a
  partial run. `--await-workload-completion` makes the capture wait for the Pods
  to stop first. `run` passes it for podlog scenarios only: a load-sourced
  scenario's nginx keeps serving after its load ends, and waiting there would
  stall for nothing.

**The declared warmup is now performed.** Every scenario declares `WARMUP_S`
(30 s for `http`, `mixed` and `postgres`; 0 elsewhere) and nothing read it, so
the measured window started cold at full load and the metric carried the initial
ramp — JIT and connection setup, page-cache warmup — that the declaration exists
to remove. The same load now runs for that long first and its result is
discarded. The observers cover the warmup too, because otherwise adding a warmup
would silently truncate the collection by its length.

`task linux-sched-overhead` also passed `--instrumentation instruments-enabled`,
which the capture compares against `enabled`, so **both** variants ran
uninstrumented and the overhead comparison measured nothing. The variants are
`enabled`/`disabled` now.

## The observer stack

The protocol asks every sample for `runqlat`/`runqlen`, the `sched_*` bpftrace
probe and `perf sched`. Three parts of that did not work.

- **`runqlen` was never collected**, although the tool is in the image, and
  **both run-queue tools buffer their output** when stdout is a file. The
  observer is killed rather than allowed to exit, so a small histogram was lost
  entirely — `runqlat` only survived because its output outgrew the buffer.
  `stdbuf -oL` keeps both, and an empty `runqlen.txt` is now a capture failure
  rather than a silent omission.
- **The probe file was never used.** The capture ran
  `bpftrace -e 'tracepoint:sched:sched_switch { }'` — an empty body — so the
  artifact was a banner and the wakeup-to-run and migration data the plan
  depends on did not exist. The capture now stages `probes/sched-trace.bt` into
  the Pod and runs the file.
- **The artifacts are large.** A full window is hundreds of megabytes of trace
  and over a gigabyte of `perf.data`, so both are compressed in the Pod before
  the copy. Probing the stack for 15 s yields a 5 MB trace and an 8 MB
  `perf.data.gz`; a 210 s sample (30 s warmup plus the 180 s window) is on the
  order of 180 MB. **Nothing prunes the data root**, so a confirmatory run over
  several scenarios will accumulate tens of gigabytes.
- **The observer artifacts were not per-arm.** Every arm copied `runqlat.txt`,
  `runqlen.txt`, `sched-trace.txt`, `perf.data` and the rest into the same block
  directory, so each arm overwrote the previous one: a block ended up holding
  only the last arm's evidence, and two thirds of the instrumentation was
  destroyed (measured: one `runqlat.txt` in a three-arm block). They are written
  under `observer-<arm>/`.
- **The Pod's spool was not per-sample.** The capture reused
  `/var/tmp/linux-sched/<arm>` for every block, so an earlier sample's files
  stayed behind and `perf` rotated its output to `perf.data.old` — a 1.6 GB
  sample carried a further 600 MB of the previous one, and the copy moved both.
  The spool is wiped before use.

## Cluster rebuild — what it costs and what it breaks

Re-baking is not a drop-in step. These were all hit while putting the fixture
image onto the nodes, and each one is avoidable only if it is known.

- **Editing `versions.lock.yaml` invalidates the artifact cache.** The lock's
  digest keys `~/.cache/k8labs/locks/<digest>/`, and every bring-up target gates
  on that cache. Adding a research-only section changed the digest, so
  `host-agent-install` failed with a missing cache directory and the fix would
  have been a full `task prepare`. The fixture pins were moved out of the lock:
  they live in the packer variables and the digest-pinned manifests, which is
  where they are consumed. The lock is for bring-up inputs, and its header says
  to touch it only through the version-resolution workflow.
- **Deleting the Cluster orphans the VMs.** The Machines carry no `providerID`,
  so the provider cannot map a Machine to a VM and deletes nothing: the Cluster
  went away while all four VMs kept running, one Machine sat in `Deleting` with
  its `machine.cluster.x-k8s.io` finalizer, and the manager logged
  `remove finalizer from HypervisorCluster … not found`. Cleanup is manual:
  kill the `cloud-hypervisor --api-socket` processes, clear
  `state/inventory.db*` and `state/vms/`, and remove the stuck Machine's
  finalizer. The state directory had accumulated **109 VM disk sets / 69 GB**
  across earlier clusters, which `vms/` never prunes on its own.
- **The agent caches the image.** `state/images/k8labs-base.qcow2` is a copy
  staged by `host_agent-install`, with its digest in `state/manifest.json`.
  A re-bake is only used after that step runs; it hashes on the host in 1 MB
  chunks, so staging is memory-safe, unlike the agent's own buffered hashing.
- **`go run ./cmd/provider-loopback-forward` must be re-run after a recreate.** The
  forwarding sidecar's ports refer to the deleted cluster's VM ports.
- **The host is the hard limit.** Four VMs (2 GiB control plane, 3 x 4 GiB
  workers) plus the Kind management plane plus a desktop session leave the host
  at 0-3 GB free with swap full. The fourth VM did not start at all, and the
  bring-up stalled with three VMs up and no Node ever registering. Memory, not
  the manifests, decides whether a rebuild converges here.

## The worker disk is the binding constraint

The worker machine template asks for a 40 GiB disk and the provider **ignores
it**: the root device is 5,368,709,120 bytes — exactly the base image's size, 5
GiB — with `/`, `/boot` and the baked fixtures on `/dev/vda3`. Measured kubelet
eviction threshold: it evicted a Pod with `Threshold quantity: 789102828,
available: 767304Ki`.

With the base image, the observer's tooling and the workload already on that
filesystem, a sample had roughly 200 MB to work in. Two evictions followed from
that: the observer, in a loop, leaving an arm with no host to measure on (and no
shell into the node, because the only shell *was* that Pod — recovery needed the
node replaced); and later the **workload**, killed in the middle of a load with
`Container postgres was using 912260Ki … larger consumption of
ephemeral-storage`, which surfaced to pgbench as `perhaps the backend died while
processing`.

What a sample keeps is therefore bounded to fit:

| Concern | Change |
|---|---|
| Spool accumulation | wiped before each sample, removed after the copy |
| Trace | compressed as it is produced, never written raw, and a bounded slice (`LINUX_SCHED_TRACE_WINDOW_S`, 10 s) inside the measured period |
| `perf.data` | a bounded window (`LINUX_SCHED_PERF_WINDOW_S`, 10 s) inside the measured period; the stream is summarised, then gzipped and kept alongside the compressed trace |
| Evidence kept | run-queue histograms over the whole window, the `perf sched latency` report, and both compressed raw streams for the bounded windows |
| Observer image | no longer installs the BCC packages it never uses (the run-queue metrics are libbpf-tools CO-RE binaries) |
| Postgres workload | initialised in the Pod at a scale that fits (912 MB → 36 MB measured); `pgbench -i` is deterministic, so arms still start from identical data |

**Measured sample cost.** With the bounded windows a sample's spool measures
26-33 MB across all five scenarios (about 9 MB of compressed trace plus about
22 MB of compressed `perf.data`, plus the histograms), and the largest workload
ephemeral use is the Postgres scale-2 database at about 36 MB. The spool cap
(128 MiB, four times the measured maximum) and the workload allowance (64 MiB)
are derived from those figures rather than guessed, because the gate below
decides whether the study can run at all on this hardware.

**The images, not the samples, are the binding constraint.** Once every
scenario's image is resident, a 5 GiB worker holds about 975 MB free: the OS, the
observer's toolchain and roughly 830 MB of workload images account for the rest.
The gate therefore cannot be set to demand unallocated space the node does not
have. Its purpose is narrower and is preserved: keep a sample's *measured*
transient use — a 26-33 MB spool plus up to 36 MB of workload ephemeral storage —
away from the 789 MB eviction threshold. The gate is now the threshold plus a
64 MiB spool cap and a 64 MiB workload allowance, 923,320,556 B, which leaves
about 2.7x the measured transient need in hand. Runs on these nodes are bounded by
image residency, and the report has to say so.

**Free-space gate.** A sample refuses to start unless the target worker has at
least the kubelet eviction threshold (789102828 B) plus the spool cap, the
workload allowance and a 64 MiB reserve — 1,057,538,284 B in total. It has been
tightened twice against measurement, and each time for the same reason: the node
must also hold every scenario's image, so the *gate*, not the eviction threshold,
was deciding whether a block could run. The first version capped the spool for a
30-second trace that the protocol had already reduced to 10 seconds; the second,
set from that measurement, then refused two pilot blocks for being 0.5 MB and
32 MB short.

**Target selection.** The measured target is the worker with the most free space,
chosen once per invocation and logged with the full ranking; the other worker
generates load. Both nodes sit near the gate for the whole study, because every
scenario's image is pulled once and stays (~830 MB for the five): the *gate*, not
the eviction threshold, is what decides whether a block can run.

**These are evidence reductions, not protocol choices.** The plan asks for the
full observer stack over each comparison sample and the provider asks for a 40
GiB disk; both fit that disk, and the running nodes have 5 GiB. The fix is the
provider honouring `disk`, or a kubelet eviction threshold sized for the
filesystem that actually exists — not a smaller sample.

This is still a workaround for a provisioning defect: the plan's evidence, and
especially `perf sched` over the full window, is now bounded by the disk rather
than by the protocol.

## Replacing a worker node

The provider does not delete a Machine's VM (no `providerID`), so a node is
replaced by hand: kill the `cloud-hypervisor --api-socket` process for that VM,
remove its `state/vms/<vm>*` and `/tmp/ch-capi/<vm>`, clear the Machine's
finalizers, delete the Machine, and let the MachineDeployment create a
replacement. Three things follow. The replacement is **not labelled**, so
`task linux-sched-workers-label` must run again or the observer
DaemonSet will not schedule there. Its observer Pod is not Ready for about two
minutes while it installs the tooling, so a capture started too soon fails with
`container not found ("observer")`. And its spool is empty, so the schedulers
must be staged again with `task linux-sched-scx-stage`, or the arm
fails with `bin/scx_<name>: No such file or directory`.

**Truncated trace artifacts.** Killing the supervising exec does not always take
the whole pipeline with it, and the trace observer is a pipeline
(`bpftrace … | gzip`). The copy therefore ran while the file was still growing:
`tar` warned `file changed as we read it` and `gzip -t` reported
`unexpected end of file`. The observers must be stopped by process name before
the copy, not only by the exec that supervises them.

Stopping them by name is not enough on its own either. Killing the **compressor**
leaves an incomplete gzip stream, because the CRC and length footer are written
when it reaches end of input. Stop the **producers** first, give the compressor a
moment to finish its stream, and only then kill it: that is what makes the
artifact a complete, testable `.gz` rather than a partial one that still has to
be read with a data-recovery flag.

## Consequence for the design

- Observer tooling is provisioned into the node image (node-native) and can also
  run from a capability-scoped Pod.
- `logs`/`exec` work, so the Kubernetes API is the result transport; SSH to the
  VMs is still unusable and is not used.
- Before the first block: re-bake the image so the fixtures exist (the observer
  will not start without them), then `task linux-sched-calibrate SCENARIO=http`
  to freeze the offered rate the measured blocks then share.


## Kernel image contract (added for exact 7.4 resolution attempt)

Authoritative resolution (no invented values):

- sched_ext/for-7.4 branch tip on git.kernel.org (tj/sched_ext.git):
  `1f5dde349ac2fca1f119ae8de3f0d2f1c2a8d338`. That tree is still a
  7.3-based development branch and does not yet carry `BPF_F_ARENA_SCALAR`.
- Fedora rawhide `kernel-core` package currently resolves only
  `7.3.0-0.rc7.261016g2f2f7eeef8b0.62.fc46`; no 7.4 kernel package exists.

Historical blocker: the rawhide package above did not provide the required
`BPF_F_ARENA_SCALAR`. The later source pin below contains it; source presence
alone does not establish support in a running kernel.

## Runtime integration gate (scx_mavd, scx_mlfq, scx_nitosis)

The three schedulers added to the campaign stay blocked from measurement until
each passes five checks on the pinned kernel:

1. **build** — the scheduler binary exists, built against the running kernel's
   BTF.
2. **verifier** — the BPF object loads under the kernel verifier.
3. **attach** — the scheduler attaches as the active sched_ext scheduler.
4. **progress** — it makes forward progress under a trivial workload.
5. **detach** — it unregisters cleanly with no survivor process.

`scx_mavd` additionally requires running-kernel support for
`BPF_F_ARENA_SCALAR`. The source pin contains the interface, but the running
kernel and each of the five checks require separate observations.

`go run ./cmd/linux-sched-runtime-gate` checks a versioned offline JSON record
against explicitly supplied scheduler, binary SHA-256, kernel release, BTF
SHA-256 and boot ID. Its `checks` map uses the five names above; each entry has
`status` (`pass` or `fail`) and `evidence_sha256`. The record format is
`k8labs.scheduler-runtime-observation/v1`, with identity fields
`scheduler`, `binary_sha256`, `kernel_release`, `btf_sha256`, and `boot_id`.
Supply `--observations` and `--evidence-dir`; the directory contains one
regular file named after each check. Missing checks or files are unverified;
the command checks file hashes and identity against the explicit inputs.
Those inputs and evidence are not authenticated, so even complete matching
records report `eligible: false` and cannot authorize measurement on their own.

### Staging

Built schedulers are staged into the observer Pod on every research worker with
`task linux-sched-scx-stage`. Staging is separate from running so a failed
build is caught before an experiment starts.

### Nitosis workload cgroup parent

`scx_nitosis` receives the Kubernetes workload cgroup parent
(`/kubepods.slice` by default) via `--cell-parent-cgroup`, so its cells map
onto pod scopes rather than the host root. The value is resolved through the
narrow read-only cgroup manifest access helper (`cmd/linux-sched-cgroup-parent`), which
rejects any path outside the allow-list. Override with
`LINUX_SCHED_NITOSIS_CGROUP_PARENT`.

### Observer gate

The observer DaemonSet and its node-native tooling are validated offline by
`task linux-sched-observers-test` and `task linux-sched-observer-check`.

## Kernel source

Pinned immutable upstream linux-next commit (contains `BPF_F_ARENA_SCALAR`
with x86 JIT support and `sched_ext_ops.sub_cid_sched_updated()`):
`2efb7a11f1aa4d2dc285fe2680cca22cb9f72f64` (tag `next-20261016`).
Validated by `go run ./cmd/kernel-source-gate`; no private patches.

## Cluster rebuild after the control plane failed (2026-10-20)

The control-plane VM stopped answering during a network investigation. A graceful
ACPI reboot succeeded at the guest level (DHCP lease, DNS resumed) but the API,
etcd and SSH never returned. Deleting and recreating the machine did not help:
the provider generated the cloud-init seed before the bootstrap secret existed,
and the replacement booted as a plain node.

The rebuild that worked:

1. `task cluster-down`, then stop the hypervisor agent;
2. kill leftover `cloud-hypervisor` and `passt` processes;
3. clear the host-agent inventory (`vms`, `network_resources`,
   `published_ports`) and the per-VM artifacts;
4. restart `k8netd` (stale `passt` processes were holding ports 20000-20005);
5. `task cluster-up`, `task addons-up`, `task kubeconfig`.

The provider then allocated port 20009 and the control plane bootstrapped
normally. All three nodes, both observers and the research labels are restored.

**Image caveat.** The rebuilt cluster runs
`/host-state/images/k8labs-base.qcow2`. The custom-kernel image is not staged
until the lab HSM signs its UKI, so `capi/cluster.yaml` keeps the custom-image
path as the contract while any machine replacement must wait for that image to
exist. The frozen pilot quotas and all campaign data live on the host and were
unaffected.

### Fresh-node runtime repairs

The base image predates two observer fixes, so a rebuilt cluster needs them
applied before any load run:

- **`wrk2` panics** with `unprotected error in call to Lua API (attempt to index
  a nil value)` because the image has the binary but not `wrk.lua`. Copy the
  pinned module (`src/wrk.lua` at
  `44a94c17d8e6a0bac8559b53da76848e430cb7a7`) to
  `/var/tmp/linux-sched/wrk.lua` on each worker; the observer mounts that path
  and its wrapper already puts it on `LUA_PATH`. Verify with
  `wrk2 -t1 -c1 -d1 -R10 http://127.0.0.1:1/`, which must report
  `Connection refused`, not a Lua panic.
- **The observer holds no `NET_ADMIN`.** `ethtool -G`, `ethtool -L` and
  `ip link set ... txqueuelen` all fail with `Operation not permitted` through
  the observer, even though it can read the host netns with
  `nsenter -t 1 -n`. Guest adapter changes need either `NET_ADMIN` on the
  observer or root on the node.

**Guest adapter is already at its ceiling.** `ens5` reports `RX: 256 TX: 256`
as pre-set maximum and current setting; that is the vhost-user `queue_size`, so
the ring cannot grow from the guest. `txqueuelen` can be raised (1000 to 10000)
but has no measurable effect on loss.

**SSH transport exists after all, via the control plane.** The provider's port
map gives the control-plane guest SSH (for example `127.0.0.1:20016`) with the
host-agent key, and from there the workers are reachable at `192.168.124.0/24`
with the same key. That is the path for root-level node work: the worker image's
`/usr` is read-only, so `dnf install` fails there, but `ip`, `sysctl` and files
under `/var` are usable.

**Host headroom decides the result.** Four unrelated `scx-infinity` QEMU VMs
plus 13 orphaned root `yes` processes put the host at load 23 on 16 cores; under
that load the control plane failed to bootstrap across three rebuilds and the
400 rps study produced 3-2700 ms p99 tails. After the `yes` processes were
stopped (load 7.7) the control plane bootstrapped and the study ran at 3 ms
p99. Free host capacity is a precondition for the campaign, not an
optimization.

## Comparison kernel set (2026-10-23)

The image installs two kernels for the stock-versus-local comparison:

- **Stock:** Fedora rawhide `7.3.0-65.fc46` (`kernel-core`, `kernel-modules`,
  `kernel-modules-core`, `kernel-modules-extra`), booted by default.
- **Custom:** `kernel-k8labs` release `7.3.0-k8labs`, built out of tree from the
  local linux checkout at `734bef548a96e8774d6eef5dfa2026c6edc4e80b`
  (`v7.3-7363-g734bef548a96`) with
  `configs/fedora-44-kernel.config-fragment` (sched_ext, BTF, cgroup v2, EFI
  stub and module signing).

Both kernels are signed as UKIs; systemd-boot is the UEFI fallback and presents
both entries. `packer/variables.pkr.hcl` exposes `kernel_version` (stock),
`custom_kernel_version`, and `default_kernel` (`stock` by default). The
workload Cluster runs `md-0` on the stock default and `md-custom` on the
comparison kernel: a first-boot service selects the custom UKI when the Machine
name contains `-md-custom-`, then reboots once. The historical linux-next pin
above remains recorded for the earlier interface findings; it is not the source
of the comparison kernel.
