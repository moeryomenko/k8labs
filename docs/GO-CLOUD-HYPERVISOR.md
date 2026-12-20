# Disposable Cloud Hypervisor guest qualification

This opt-in standalone KVM test runs two diskless Cloud Hypervisor guests in
separate user and network namespaces. It attaches no network, disk, host share,
or Kubernetes cluster. The private initramfs contains the existing test-only
PID 1, Go guest helper, Ginkgo test binary and unchanged C workloads. The guest
guard checks PID 1 and explicit initramfs and kernel command-line markers before
guest operations. Each hypervisor invocation has a 90-second deadline and a
five-second forced termination deadline. Temporary files are removed on exit.

The runner accepts only the following exact input hashes. The Fedora bzImage is
extracted into a temporary PVH ELF and both images are checked before boot.

| Input | SHA-256 |
| --- | --- |
| Cloud Hypervisor v53.0-395-g00f682288 binary | `815d922172aba26f320d1b83f32eff371307bf031b6506f87b98f66824d3ddc0` |
| Local release build of Cloud Hypervisor at `00f68228812d8dfeb50369c597b18e06cea42b10` | `3783e06c2b40baa7316b99d0959ba80aae33e9f4528026c187b428bbdbdce19f` |
| Fedora 7.3.0-65.fc46.x86_64 bzImage | `401d38d12a7f7fc9f535f7f9597937aba00dc45545911aff3222d0e4ffd0cf8f` |
| Extracted PVH ELF | `87accf6b75da8251f30d6c8c8e178982e257c649ec66aad27c65acc396e66fa5` |

An accessible `/dev/kvm`, unprivileged user and network namespaces, Go, a
static-capable C compiler, cpio and zstd are required. No installation or host
configuration is performed. With the verified inputs at absolute paths:

```sh
K8LABS_CH_TEST=1 \
K8LABS_CH_BINARY=/absolute/path/cloud-hypervisor \
K8LABS_CH_KERNEL=/absolute/path/vmlinuz \
tests/cloudhypervisor/run.sh
```

For the scheduler modes smoke, set `K8LABS_KVM_MODES_SMOKE=1` on the same
command. One guest executes the 20 cells in the seed-17 plan. Capture its
output to a file, then extract the reported metadata and 55 ordered
cgroup rows:

```sh
sed -n 's/^KVM-SMOKE-META //p' guest.log > meta.json
sed -n 's/^KVM-SMOKE-ROW //p' guest.log > matrix.jsonl
k8labs experiment modes-analyze --isolated-smoke --matrix matrix.jsonl \
  --meta meta.json --format json
```

The analysis checks the captured order, boot identity and cgroup settings
against the plan. It reports the measurement as ineligible for a campaign.

For the separate disk test, use the same binary and kernel variables and run
`K8LABS_CH_DISK_TEST=1 tests/cloudhypervisor/disk.sh`. It creates a private
empty raw disk, writes and syncs a guest sentinel, waits for shutdown, copies
and hashes the disk, and encodes a second copy with the production Go qcow2
encoder. It deletes the source, then boots both copies read-only in fresh
guests, verifies their sentinels, and confirms their hashes remain unchanged.
Separate guest boots reject a corrupted raw sentinel and an absent disk. This
checks standalone guest disks, not management-plane recovery or a general
filesystem integrity checker.

Both boots must power off successfully and report distinct boot IDs and all
required markers. They exercise guest identity, helper lifecycle, interrupted
work, cgroup and scheduler-mode restoration, S04, G04 Ginkgo timeout, S05
recovery and five mode readbacks. The watchdog test disconnects the helper
reply stream during Start, rejects a replay and verifies that the expired
work is stopped and the attempt can be restored. This standalone guest check does not
establish Cloud Hypervisor cluster orchestration, CAPH integration, network
connectivity, or performance equivalence.

See [GO-CAPH.md](GO-CAPH.md) for real server mTLS tests and
[GO-CAPH-VM.md](GO-CAPH-VM.md) for the provider VM probe. Historical QEMU
launchers require the separate `K8LABS_LEGACY_QEMU=1` opt-in and are not an
automatic fallback.
