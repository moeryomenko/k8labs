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
- a preprepared sector-aligned `build/fedora-cloud-base.raw` with a 256 MiB
  EFI system partition. The Cloud Hypervisor single-cluster preparer copies
  the source and pads the disk. Apply `scripts/prepare-cloud-hypervisor-esp.sh`
  to its reviewed raw output to expand the EFI partition before the bake;
- `build/CLOUDHV.fd` with an approved firmware digest, distinct from the lab
  signed firmware pin;
- `build/cloudinit.img` and its `build/packer-ssh-key` private key;
- `build/kernel-rpms-stock/7.3.0-65.fc46/` with all four stock kernel RPMs
  pinned in `versions.lock.yaml`, and `build/kernel-rpms-custom/` with the
  `7.3.0-k8labs` comparison kernel RPM. The historical kernel harness check
  currently fails because its config fragment digest has drifted
  (`10439acae69a6977f7e621f5b4a6368de14af04b4b14e0da824552c718e6ede8` actual
  versus `46c58e1ac6d6a7162a38f31d42ffeda13e5820e800add2dff49dd03505b59497`
  recorded). That lock applies to an older Linux-next release. Use the
  comparison source commit and stock config from `versions.lock.yaml` for
  the current RPM. Review and record the effective config and RPM digest;
- `build/fixtures/BigBuckBunny_320x180.mp4.zip` matching the pinned archive
  digest and the extracted clip digest;
- `build/uki-material` with `cert.pem` plus `key.pem` or a token store for the
  selected PKCS#11 key; only the public `firmware/k8labs-uefi-db.crt` is in
  the repository;
- `extensions/release/*.raw` for the seven sysext and three confext payloads,
  built from the pinned upstream binaries;
- the bake container built from `bake/Containerfile` with Packer v1.16.1
  and the locked plugin commit. Resolve the parent images and Cloud
  Hypervisor executable to reviewed digests and record the final local image
  ID. Host Packer is outside this container build.

Because the private signing key, comparison kernel package and multiple
digest-bound inputs are absent, no real image build is claimed. Keep the gate
closed until the inputs are complete and a separately fenced runner passes the
bounded adapter.

## Production build sequence

1. Use a private checkout and an empty build directory. Record the repository
   revision, lock digest, source Fedora digest, firmware digest, and the
   intended Cloud Hypervisor binary digest. Retain the previous image and
   artifact manifest until a replacement has passed the release checks.
2. Run `scripts/fetch-stock-kernel.sh` in the private checkout. Verify the
   four RPM hashes and the extracted stock config against
   `versions.lock.yaml`. Set `LINUX_SRC` to an approved checkout and
   `LINUX_COMMIT` to `kernel_comparison.custom.source_commit` from the lock
   before running `scripts/build-custom-kernel.sh`. Keep its default
   output paths inside the mounted checkout. Record the resulting RPM
   hash and inspect its release, effective kernel configuration and module
   signing identity.
3. Use `extensions/download-sysexts.sh --sequential` to resolve and verify the
   upstream binaries. Package the seven sysext trees and the three static
   confext trees with `extensions/build.sh`, using the filenames in
   `packer/base.pkr.hcl`. Record hashes of the packaged images, the three
   SELinux policy files and the clip ZIP. Check the extracted clip against
   the MP4 digest in `packer/variables.pkr.hcl`.
4. Run `tests/cloudhypervisor/prepare-single-raw.sh` to copy the pinned image.
   Run `scripts/prepare-cloud-hypervisor-esp.sh SOURCE.raw SOURCE_SHA256 OUTPUT.raw`
   on the reviewed copy in a mode-0700 directory. The script operates on
   regular files, checks the Fedora partition layout, preserves filesystem
   and partition identifiers, and verifies the copied root bytes. Use its
   emitted hash as an input to release review. Verify boot, the mounted EFI
   partition size and both UUIDs in a disposable Cloud Hypervisor guest with
   the selected bake firmware. Use a throwaway
   provisioning SSH key with `scripts/create-cloudinit.sh` and verify the
   CIDATA disk digest. Arrange access to the authorized UKI signer through
   the release operator. Keep private keys and token state outside Git and
   out of the bake guest. The current Packer template uploads a signing
   directory to the guest. The file-key and software-token paths are for
   isolated tests with disposable keys. Deleting those files after signing
   cannot establish their absence from raw disk blocks.
5. Before starting Packer, review the complete input inventory and test a
   disposable, fenced runner with its own Podman storage and network
   namespace. It needs exclusive access to the staged writable disk,
   `/dev/kvm`, and `/dev/net/tun`. Validate the Packer configuration with
   the exact image and plugin that will run it. The current isolated Go
   adapter does not yet stage the complete production RPM, SSH, clip and
   signing inputs. Before enabling `k8labs image build` for production,
   connect the approved inputs and separate UKI assembly from signing. Stage
   the two unsigned UKIs and the boot manager in a private handoff. Have the
   release signer return only signed binaries. Verify each signature against
   the certificate enrolled in the lab firmware before writing the binaries
   into the private EFI partition.
6. Publish only after the standalone QCOW2 rereads with its recorded digest,
   boots with the lab firmware, and the expected signed UKIs and extension
   payloads are observed in a disposable guest. Check both kernel entries,
   guest and CAPH readiness, and absence of bake credentials. An inspection
   that skips filesystem checks does not pass this gate. Keep the prior
   image and its matching manifest together for rollback.

Run the offline package checks with:

```sh
GOMAXPROCS=2 go test -race ./internal/bake
```
