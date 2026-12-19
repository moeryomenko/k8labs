# Isolated bake adapter

The Go host CLI does not launch a live image bake. The `internal/bake` adapter
is an isolated, dependency-injected building block; its tests use a fake
runner and never start Podman, Packer, QEMU or a VM. It is not a production
image qualification or a complete authoring workflow.

`PlanInputs` requires independently approved SHA-256 digests for the source
QCOW2, a preprepared raw disk, firmware and CIDATA. It reads the selected
Packer variables, checks the pinned source checksum and the expected input
paths, and hashes the Packer and extension files. The caller must establish
the authority of each supplied digest; the adapter cannot infer it from an
untrusted file. The raw input must be nonempty, 512-byte aligned and at most
64 GiB. Staging copies the inputs into a private temporary workspace and
checks their digests again.

A cold run requires an explicitly supplied runner and an exclusive device
lease. It checks the immutable container image ID and gives Packer a separate
writable `working.raw`, leaving the approved raw input intact. Successful
runner return with unchanged raw bytes fails; staged input hashes are checked
again before publishing. The adapter never runs `prepare-esp-image.sh` or
uses QEMU utilities. After the runner returns, the built-in deterministic
encoder streams `working.raw` into a standalone uncompressed QCOW2 file.
Publication requires matching generated and observed hashes and a structural
QCOW2 header check, including no backing file. A private receipt binds the
plan and raw/output hashes. For a warm offline reuse, the adapter regenerates
the expected encoded hash from the retained raw bytes and compares it to the
output and receipt. The receipt and hashes are not signatures or independent
proof that the runner performed the intended provisioning.

The encoder uses 64 KiB clusters and emits a dense image. Output space is the
raw size rounded up to 64 KiB, plus header, refcount, L1 and L2 metadata
clusters; staging also retains the approved raw disk and its working copy.
The caller must reserve enough space for all three and clean up its private
workspace after use. Cancellation or an error may leave partial files and a
started marker; the adapter fails closed rather than replaying that attempt.

The existing Packer configuration has additional production inputs and
prerequisites, including kernel RPMs, SSH keys, licensed media, extension and
firmware material, network setup, device access and a fenced live runner. They
are not all supplied or qualified by this adapter. Header and encoding checks
do not establish filesystem consistency, bootability, guest configuration or
provenance. Concurrent hostile workspace modification is outside this isolated
adapter's trust model; the caller must own and fence the workspace throughout
inspection and use.

## Production input audit

A clean checkout carries no real bake inputs under `build/` or
`extensions/release/`. Before a bounded Packer run can be qualified, all of
these approved inputs must be supplied and their digests independently
recorded:

- `build/fedora-cloud-base.qcow2` matching `cloud_image_checksum`
  `28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f`;
- a preprepared sector-aligned `build/fedora-cloud-base.raw` (the source image
  needs its ESP expanded before use; `scripts/prepare-esp-image.sh` requires
  `virt-resize` and `guestfish`, and this adapter deliberately does not run it);
- `build/CLOUDHV.fd` with an approved firmware digest, distinct from the lab
  signed firmware pin;
- `build/cloudinit.img` and its `build/packer-ssh-key` private key;
- `build/kernel-rpms-stock/7.3.0-65.fc46/` with all four stock kernel RPMs
  pinned in `versions.lock.yaml`, and `build/kernel-rpms-custom/` with the
  `7.3.0-k8labs` comparison kernel RPM. The historical kernel harness check
  currently fails because the config fragment digest has drifted
  (`10439acae69a6977f7e621f5b4a6368de14af04b4b14e0da824552c718e6ede8` actual
  versus `46c58e1ac6d6a7162a38f31d42ffeda13e5820e800add2dff49dd03505b59497`
  recorded), so a fresh reviewed build is required;
- `build/fixtures/BigBuckBunny_320x180.mp4.zip` matching the pinned archive
  digest and the extracted clip digest;
- `build/uki-material` with `cert.pem` plus `key.pem` or a token store for the
  selected PKCS#11 key; only the public `firmware/k8labs-uefi-db.crt` is in
  the repository;
- `extensions/release/*.raw` for the seven sysext and three confext payloads,
  built from the pinned upstream binaries;
- the local `localhost/k8labs-bake:dev` image built from `bake/Containerfile`.
  The Containerfile now matches the locked Packer v1.16.1 and plugin commit,
  but the host only has Packer v1.11.2 and the local image is absent.

Because the private signing key, comparison kernel package and multiple
digest-bound inputs are absent, no real image build is claimed. Keep the gate
closed until the inputs are complete and a separately fenced runner passes the
bounded adapter.

Run the offline package checks with:

```sh
GOMAXPROCS=2 go test -race ./internal/bake
```
