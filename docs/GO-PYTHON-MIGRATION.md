# Operational Go tools

These commands run from the repository root with `go run`; the current
installer does not install these standalone tools. Building a standalone tool
is also possible with `go build -o /chosen/path ./cmd/<name>`. The first column
identifies retired tools for readers of older material. Those paths are not
runnable commands in this checkout. See the [CPU research tools](../README.md#cpu-research-tools)
for current study routes and their limits.

| Earlier tool | Go command | Effects and changed preconditions |
| --- | --- | --- |
| `scripts/lock.py` | `go run ./cmd/lock` | Reads and validates the lock; `--json` emits canonical JSON. Provider source requires an HTTPS URL and valid SHA-256. |
| `scripts/cache.py` | `go run ./cmd/cache` | Checks, populates or prunes the selected cache. Network population invokes HTTPS downloads and `skopeo`; `OFFLINE=1` forbids it. Metadata is written only after inputs verify, and pruning rejects unverified or unknown generations. |
| `scripts/offline.py` | `go run ./cmd/offline` | Checks the selected cache when `OFFLINE=1`; network-operation mode fails closed. |
| `scripts/normalize_manifest.py` | `go run ./cmd/normalize-manifest SOURCE DESTINATION` | Reads the source and writes normalized YAML. |
| `scripts/run_bundle.py` | `go run ./cmd/run-bundle` | Creates a run directory. From the repository root, `--probe` runs `go run ./cmd/lock --lock <lock>` to validate the selected lock and record its digest; environment values outside a small non-secret allowlist are redacted. |
| `scripts/edk2_esl.py` | `go run ./cmd/edk2-esl` | Writes the requested EFI signature list and optional C header. |
| `scripts/edk2_wire_enroll.py` | `go run ./cmd/edk2-wire-enroll` | Writes an EDK2 checkout after checking both anchors; refuses to replace an existing non-identical driver tree. |
| `scripts/kernel_source_gate.py` | `go run ./cmd/kernel-source-gate` | Reads the local pin and optional source tree; no network access. Invalid pins and unreadable Git HEAD fail. |
| `scripts/load_management_images.py` | `go run ./cmd/load-management-images` | After cache verification, invokes `skopeo` and Podman and optionally loads images into the explicitly named Kind cluster. Uses an owned temporary tag and refuses to delete a tag whose image identity changed. |
| `scripts/provider_loopback_forward.py` | `go run ./cmd/provider-loopback-forward` | Reads the explicitly named API target. Patching requires an approved digest-pinned sidecar image and `--confirm-apply`; see [the operator guide](GO-PROVIDER-LOOPBACK.md). |
| `scripts/generate_capi_addons.py` | `go run ./cmd/generate-capi-addons` | Generates addon Secrets and CRS files; by default also updates existing tracked CRS definitions. Use `--update-tracked-crs=false` to leave tracked definitions untouched. `--check` performs no writes and checks the complete output set. |
| `scripts/firmware_uki_build.py` | `go run ./cmd/firmware-uki-build` | Reads firmware metadata, checks present artifact hashes and scans non-ignored files for private-key markers. It does not build firmware or verify secure boot at runtime. |
| `scripts/build_guest_upgrade_sysexts.py` | `go run ./cmd/build-guest-upgrade-sysexts` | Builds isolated staged sysext images from hash-verified cached upgrade artifacts. Requires `mksquashfs`; the runner is exercised only with fakes in Go tests. No image is activated. |
| `scripts/vm_validation.py` | `go run ./cmd/vm-validation` | Reports local prerequisite checks only. `--run-vm` fails closed: no qualified live VM runner or namespace fence is wired. The injected test harness requires a separately pinned raw disk, not the historical QCOW2 preflight input. |
| `scripts/bootstrap_management.py` | `k8labs cluster bootstrap-plan` | Validates explicit offline fixtures. Cluster bootstrap effects require a qualified fenced lifecycle backend and remain gated. |
| `scripts/host_agent.py` | `k8labs agent plan`, `k8labs agent health` | Renders an offline unit or inspects local health. Install and start remain gated pending a qualified host backend. |

Tests for the image import and provider commands use fake runners; they do not
perform live host or cluster operations. Cache network paths have not been
qualified against a live registry in this migration slice.

The bootstrap package can render and validate provider, DNS, network policy and
credential inputs, and materialize the complete digest-bound provider release
in private scratch. Its injected runner verifies lock-bound inputs and an
explicit target guard. The HostAgent package likewise provides fenced staging,
credential publication, rotation and a systemd runner. These adapters have
been exercised with temporary directories and fake runners only; no qualified
live backend is registered, so lifecycle writes remain gated.

Two read-only CLI routes exercise the Go rendering path using explicit local
fixtures. They do not inspect a live Kind network or establish ownership:

```sh
k8labs agent plan --network-inspection /absolute/network.json \
  --image 'example/provider@sha256:<64-lowercase-hex>' \
  --root /absolute/agent --runtime-dir /absolute/runtime \
  --unit-dir /absolute/user-units --cloud-hypervisor /absolute/cloud-hypervisor

k8labs cluster bootstrap-plan --core-components /absolute/core.yaml \
  --provider-deployment /absolute/deployment.yaml \
  --provider-webhooks /absolute/webhooks.yaml \
  --provider-release /absolute/kustomization.yaml --corefile /absolute/Corefile \
  --ca /absolute/ca.crt --manager-cert /absolute/manager.crt \
  --manager-key /absolute/manager.key --ssh-public-key /absolute/id_ed25519.pub \
  --agent-address 192.0.2.2 --host-endpoint 169.254.1.2 \
  --provider-image 'example/provider@sha256:<64-lowercase-hex>'
```

Replace the example image digest and fixture paths with actual inputs. The
manager key must be a caller-owned, single-linked regular file inaccessible to
group and other users. The bootstrap route reports validation without printing
credential bytes; it does not verify the lock or authorize deployment. Both
routes reject `--dry-run` because they read the supplied fixtures. Lifecycle
writes remain gated pending a qualified, fenced backend.
