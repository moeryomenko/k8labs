# Historical Taskfile mapping

This table records the historical mapping of retired Task targets, not a claim
that the Go CLI currently performs every listed operation. Live lifecycle
writes remain guarded or unavailable; consult [GO-MIGRATION.md](GO-MIGRATION.md)
for current scope. The original
[revision 5ac6e73](https://github.com/moeryomenko/k8labs/tree/5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed)
preserves the historical implementation. Research Taskfiles remain separate.

## Cluster lifecycle

| Task target | CLI command |
|---|---|
| `task mgmt-up` | `k8labs cluster up` |
| `task mgmt-bootstrap` | part of `k8labs cluster up` |
| `task mgmt-check` | `k8labs cluster status` |
| `task mgmt-down`, `kind-down` | `k8labs cluster shutdown` |
| `task kind-up` | part of `k8labs cluster up` |
| `task kind-check` | `k8labs cluster status` |
| `task cluster` | `k8labs cluster up` |
| `task cluster-up` | `k8labs cluster up` |
| `task cluster-down` | `k8labs cluster down` |
| `task cluster-clean` | `k8labs cluster shutdown` |
| `task kubeconfig`, `update-kubeconfig` | `k8labs cluster kubeconfig` |
| `task smoke-test` | No qualified live replacement. `k8labs cluster up` remains guarded. |
| `task multi-cluster-test` | `k8labs cluster up --cluster k8labs` and `--cluster k8labs-2` |

## Snapshot store

| Task target | CLI command |
|---|---|
| (none existed) | `k8labs snapshot list` |
| (none existed) | `k8labs snapshot verify [ID]` |
| (none existed) | `k8labs snapshot restore [ID]` |
| (none existed) | `k8labs snapshot delete ID` |
| (none existed) | `k8labs snapshot prune [--keep N] [--dry-run]` |

## HostAgent and network

| Task target | CLI command |
|---|---|
| `task host-agent-install` | `k8labs agent install` |
| `task host-agent-up` | `k8labs agent start` |
| `task host-agent-check` | `k8labs agent status` / `k8labs agent health` |
| (none existed) | `k8labs agent logs [-f]` |
| (none existed) | `k8labs network setup` |
| (none existed) | `k8labs network teardown` |
| (none existed) | `k8labs network status` |

## Artifacts and validation

| Task target | CLI command |
|---|---|
| `task prepare`, `task prepare-check` | `k8labs cache populate` / `k8labs cache verify` |
| `task prepare-prune` | `k8labs cache prune` |
| `task versions-check`, `task validate` | `k8labs validate` |
| `task validate` (deep) | `k8labs validate --deep` |
| `task addons-check` | `k8labs validate manifests <path>` |
| `task addons-generate`, `task addons-up` | part of `k8labs cluster up` (generated in-process) |
| `task prepare-render-capi` | part of the bootstrap step of `k8labs cluster up` |
| `task prereq` | `k8labs validate --deep` |

## Image build

| Task target | CLI command |
|---|---|
| `task base` | `k8labs image build` |
| `task base-rebuild` | `k8labs image build --rebase` |
| `task bake-run` | part of `k8labs image build` |
| `task bake-image` | `podman build -t localhost/k8labs-bake:dev bake/` (unchanged recipe) |
| `task base-deps`, `base-ssh-key`, `base-cloudinit`, `base-esp-raw` | part of `k8labs image build` |
| `task kernels`, `stock-kernel`, `custom-kernel` | not replaced: kernel RPMs are inputs to the bake, built by the scripts the Taskfile called |
| `task sysext/*`, `confext/*`, `extensions`, `download-sysexts` | not replaced: extension images are inputs to the bake |
| `task registry-*` | not replaced: the lab registry is an independent quadlet |

## Housekeeping that is not a CLI concern

`task clean`, `task prune-build`, `task prune-runs`, `task run-bundle`, and
`task node-tools` managed build scratch, run bundles, and development tools.
Use `make clean` for its scoped build-output cleanup, `go run ./cmd/run-bundle`
for a run bundle, and `make verify` for the current Go checks. These commands
are not lab lifecycle operations.

## Removed with the Taskfile

- `Taskfile.yml` (the root target file).
- The `.venv` requirement for development and lifecycle commands. Some
  independently supplied kernel build tools and BCC bindings can still use
  Python in their own environments. They are not Go CLI prerequisites.
