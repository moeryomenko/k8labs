# Disposable single-cluster qualification

The QEMU-based Kind harness is historical, retained for rollback and evidence
review. It requires `K8LABS_LEGACY_QEMU=1` in addition to its other opt-ins;
there is no automatic fallback. Active standalone VM qualification uses
[Cloud Hypervisor](GO-CLOUD-HYPERVISOR.md). See [GO-CAPH.md](GO-CAPH.md)
for real server mTLS tests and [GO-CAPH-VM.md](GO-CAPH-VM.md) for the provider
VM probe.

The Cloud Hypervisor path is selected with `K8LABS_SINGLE_BACKEND=cloud-hypervisor`.
It requires `K8LABS_SINGLE_RAW` (an absolute, reviewed raw Fedora guest disk of
24 to 64 GiB), `K8LABS_SINGLE_RAW_SHA256` (its reviewed SHA-256), `K8LABS_SINGLE_SOURCE_BASE`
(the pinned Fedora qcow2 source),
`K8LABS_CH_BINARY` and `K8LABS_CH_FIRMWARE`. The binary and firmware use the
pinned hashes in [GO-CAPH-VM.md](GO-CAPH-VM.md). The launcher copies and
verifies these inputs in its private directory and checks the raw source again
after the run. The raw disk must already contain a bootable Fedora guest and
sufficient filesystem space; this launcher does not prepare or resize it. The
source and raw hashes are self-reported evidence and do not prove that the raw
image was derived from the source or independently authenticate either image.
Cloud Hypervisor has no NIC or shares. The launcher extracts prefixed evidence
records from its private serial log and verifies artifact hashes before export.
The raw console log stays inside the temporary workspace.
The guest stages these records on its private filesystem and reopens the serial
device for export after teardown, so the login console can take ownership
during boot without interrupting the qualification.

To prepare a 24 GiB raw input from the pinned Fedora image, set the verified
`K8LABS_CH_KERNEL` and `K8LABS_CH_BINARY` from
[GO-CLOUD-HYPERVISOR.md](GO-CLOUD-HYPERVISOR.md). The preparer boots a disk
copy guest, attaches the source read-only and verifies the copied bytes
after syncing. It requires an existing user-owned output directory with
mode 0700. Use its emitted digest for `K8LABS_SINGLE_RAW_SHA256` and run the
launcher in probe mode before coordinating a cluster launch.

```sh
K8LABS_CH_RAW_PREP=1 tests/cloudhypervisor/prepare-single-raw.sh \
  /absolute/path/fedora-base.qcow2 /absolute/private/directory/fedora.raw
```

This opt-in harness runs at most one Kind cluster, wholly inside a disposable
Fedora KVM guest. It never uses the host kubeconfig, host container store,
host SSH keys, or an existing lab. QEMU has no NIC, shares, or external guest
connectivity. A fresh overlay, read-only seed and read-only input ISO live in a
private temporary directory. The host retains only a stable per-user lock and
the requested private evidence directory. QEMU and its supervisor are bounded
and tied to their parent process. The guest has six vCPUs and 8 GiB of RAM.
Guest evidence uses a dedicated second serial port; the normal console is
kept separate from the login getty. Docker readiness has per-call and overall
deadlines, and the supervisor treats a cloud-init user-script failure as a
failed run.

The operator must coordinate a cluster launch before setting
`K8LABS_SINGLE_MODE=cluster` and `K8LABS_SINGLE_COORDINATED=1`. All single
cluster runs for the user share `/tmp/k8labs-single-<uid>/cluster.lock` and
fail if another run holds it. `probe` mode boots the guest and tests the
private Docker daemon without creating a cluster.

## Inputs

Provide absolute paths via environment variables. The launcher checks pinned
SHA-256 digests before staging and checks staged copies again. The guest
checks the ISO contents before use. The Fedora base image is the file pinned
by `cloud_image_checksum` in `packer/vars.pkrvars.hcl`.

| Variable | Input | SHA-256 |
| --- | --- | --- |
| `K8LABS_SINGLE_BASE` | Fedora 44 cloud base qcow2 | `28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f` |
| `K8LABS_SINGLE_DOCKER` | Docker static linux-amd64 28.5.2 tarball | `ea90cfd12e1eeb12aa1c971741adb8bd4ed88e2a574eaac13f5029a1dbc6300d` |
| `K8LABS_SINGLE_KIND` | kind v0.33.0 linux-amd64 | `aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d` |
| `K8LABS_SINGLE_KUBECTL` | kubectl v1.37.0 linux-amd64 | `6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f` |
| `K8LABS_SINGLE_SCHEDULER` | kube-scheduler v1.37.0 linux-amd64 | `b9c0b12b99d0eeddf85f0a2318868dca88b0de5fa50826a96b5a53e9e6a00132` |
| `K8LABS_SINGLE_RPMS` | Directory of Fedora 44 offline networking RPMs and `SHA256SUMS` | manifest `ec3bd9c51154f5d3cfaaaf4cfdc2e980029328d8183500853ed55c88f0090aa7` |
| `K8LABS_SINGLE_NODE` | Docker archive of pinned Kind node image, cluster mode only | `65746145db26f65626c7bec895bac04f0b8e5d20273a4c018c6d29d49c03fd5b` |

The Docker tarball came from `https://download.docker.com/linux/static/stable/x86_64/docker-28.5.2.tgz` over HTTPS; the recorded hash pins it, and no upstream signature was supplied. The seven Fedora RPMs are from the Fedora 44 Everything repository. Their signatures were verified against Fedora 44 key fingerprint `36F612DCF27F7D1A48A835E4DBFCF71C6D9F90A6`; the guest rechecks signatures against the key shipped in the pinned base and installs only missing packages. The RPM manifest lists `alternatives`, `iptables-libs`, `iptables-nft`, `libmnl`, `libnfnetlink`, `libnetfilter_conntrack`, and `libnftnl`.

Each RPM is available under
`https://dl.fedoraproject.org/pub/fedora/linux/releases/44/Everything/x86_64/os/Packages/<first-letter>/<filename>`.
The exact `SHA256SUMS` entries are:

```text
0179df0fadb4de141ec94d765a539cf4ebfaf986de19b7a81850a1ed324d290c  alternatives-1.33-5.fc44.x86_64.rpm
b0a1fe5daf139d5ebe3e27a4f6423f794bcd72545830fc4d6f17112a45efe79f  iptables-libs-1.8.11-13.fc44.x86_64.rpm
ace81718f618bd21c23f8b16d809d849235952382c8affd8e36d80a575e79ebe  iptables-nft-1.8.11-13.fc44.x86_64.rpm
58147320637f46f579e9daca75b454f16856bc3ef9107843a6f5d043c634020f  libmnl-1.0.5-9.fc44.x86_64.rpm
0e63d7696f846f54e54b6015623ec19de4dc4b8dccb6a5c5d563d5f16b741832  libnetfilter_conntrack-1.1.1-1.fc44.x86_64.rpm
35a1b8a3c8ec49351d948e8538121b2bed63e74065d0678e6389667753bfcd19  libnfnetlink-1.0.1-32.fc44.x86_64.rpm
0e32e03ca1d7d157e3eba5c8e1e2bf7f978ebf38aeda2ad86829337c841b76ed  libnftnl-1.3.1-2.fc44.x86_64.rpm
```

The node archive was generated reproducibly with Skopeo 1.25.2:

```sh
skopeo copy --preserve-digests \
  docker://docker.io/kindest/node@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6 \
  dir:node
skopeo copy dir:node docker-archive:node.tar:kindest/node:v1.37.0
```

The guest checks the loaded image ID is `sha256:24f646398ba8fe575fbdcf6f48831e3a88d0853da8ecc9d2774168070e5a3bea` before Kind uses the tag. The guest's network namespace has no external path to pull an image.

Set `K8LABS_SINGLE_EVIDENCE_DIR` to an existing absolute, user-owned directory
with mode 0700. The launcher creates a fresh private subdirectory for
credential-free status markers. A pre-reviewed qualification executable is
required for cluster mode via `K8LABS_SINGLE_TEST_BINARY` and its 64-character
`K8LABS_SINGLE_TEST_SHA256`. It runs as a child in the guest with an explicit
temporary kubeconfig, the fresh cluster and namespace UIDs, the exact four
node identities, a pinned scheduler, and a private lease and artifact root.
It may perform multiple checks against that same cluster in one invocation.

For example, after preparing the pinned inputs in absolute paths and reviewing
the qualification binary and its digest:

```sh
work=$(mktemp -d)
mkdir -m 700 "$work/evidence"
CGO_ENABLED=0 go test -trimpath -c -o "$work/placement.test" ./tests/singleplacement

export K8LABS_SINGLE_TEST=1
export K8LABS_LEGACY_QEMU=1 # historical launcher only
export K8LABS_SINGLE_BASE=/absolute/path/fedora-base.qcow2
export K8LABS_SINGLE_DOCKER=/absolute/path/docker-28.5.2.tgz
export K8LABS_SINGLE_KIND=/absolute/path/kind-linux-amd64
export K8LABS_SINGLE_KUBECTL=/absolute/path/kubectl
export K8LABS_SINGLE_SCHEDULER=/absolute/path/kube-scheduler
export K8LABS_SINGLE_RPMS=/absolute/path/rpms
export K8LABS_SINGLE_EVIDENCE_DIR="$work/evidence"

# No cluster is created by the prerequisite probe.
K8LABS_SINGLE_MODE=probe tests/kvmsingle/run.sh

# After coordinating the one allowed launch and reviewing this exact binary:
export K8LABS_SINGLE_NODE=/absolute/path/node.tar
export K8LABS_SINGLE_TEST_BINARY="$work/placement.test"
export K8LABS_SINGLE_TEST_SHA256=REPLACE_WITH_REVIEWED_SHA256
K8LABS_SINGLE_MODE=cluster K8LABS_SINGLE_COORDINATED=1 tests/kvmsingle/run.sh
```

The cluster path creates one control plane and three workers, waits for all
four nodes, then invokes the reviewed child. A fresh boot ID supplies the run,
owner, and namespace identities. The cleanup path attempts Kind deletion and
requires both an empty Kind inventory and no assigned Docker containers before
reporting deletion. A missing cleanup marker, a timeout, or any failed check
is a failure; deleting the VM overlay is not reported as verified cluster
cleanup. No kubeconfig, tokens, private keys or raw scheduler logs are exported
by the harness.


The optional offline verifier checks a completed export with
`go run ./tests/kvmsingle/verify <directory>`. Checksums and internal consistency
do not authenticate the provenance of the exported evidence.
