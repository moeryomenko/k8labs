# k8labs • Go migration fixtures

The baseline is [moeryomenko/k8labs at 5ac6e73e](https://github.com/moeryomenko/k8labs/tree/5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed). All data in this bundle is offline reference data. No live Kubernetes, guest or host results are included. Keep the synthetic inputs out of research evidence directories.

## What to use first

1. Read `migration-map.csv` for the source link, proposed Go route, milestone and acceptance note for each of the 28 CLI entries and 85 Taskfile tasks. The routes express intent. Placeholders and arrows describe a sequence, not executable shell syntax. A case may need extra parameters such as scenario and scope. The 85 tasks include aliases. Scripts without Taskfile targets need their own inventory.
2. Run the new placement reducer against `reference/findings/placement.json`. The inputs include API-style Pod objects, fixed UID values and timestamps. The legacy runner saw one observation with an immediate timeout. Simulate sustained identical observations for the proposed 10-second stability check. Preserve the reported legacy outcome only as a regression demonstration. Real Kubernetes convergence was not tested.
3. Reject the inputs described in `reference/findings/freeze.json` before starting an experiment. Run no mutating operation for any invalid plan.
4. Use `proposed/placement-design.json` as a proposed offline design, with runtime binding still required. `proposed/acceptance-cases.json` is a table of 42 target behaviors including R01–R09 for reconciler.io. Implement each as a unit, fake integration or host test according to the plan.

## Reconciler.io qualification

The proposed adapter uses [reconciler.io/runtime at 75bb0fd9](https://github.com/reconcilerio/runtime/blob/75bb0fd9e0e245f0b10ce0c1134f899685a59c13/go.mod#L1-L20) with controller-runtime v0.25.3 and Kubernetes Go libraries v0.37.4. This candidate is an untagged commit. The tests in `proposed/reconcilecontract/runtime_test.go` exercise the direct CLI invocation pattern, with a local client.Object and in-memory actions. They check the raw sequence's behavior on requeue, one guarded action per pass, error short-circuiting, explicit down and recursive validation. They are source fixtures and were not compiled or run during this review.

For an isolated qualification run, start in a fresh copy of the archive root with a compatible Go toolchain and module access. Keep the module files produced by Go to reproduce the selected versions. This probe uses only the reconciler dependency graph. Repeat in the actual k8labs module after adding the Ginkgo and Gomega pins.

```sh
cd proposed/reconcilecontract
go mod init example.org/k8labs/reconcilecontract
go get reconciler.io/runtime@75bb0fd9e0e245f0b10ce0c1134f899685a59c13
go mod tidy
go list -m reconciler.io/runtime sigs.k8s.io/controller-runtime k8s.io/api k8s.io/apimachinery k8s.io/client-go
go test -count=1 -race ./...
```

The optional probe changes the extracted directory. Verify the archive checksums before running it. The CLI must independently verify action uniqueness, actual observed convergence, deadlines and journal recovery. The in-memory examples do not test those production concerns.

## Reference data

| Path under reference | What it covers |
|---|---|
| `lock.json` | Python dependency-lock digest and canonical length. Include the final LF. Cross-check Rust and Go independently. |
| `plans/kube-sched.json` | Legacy block profile order. Distinguish workload matrix from active treatment. The proposed capacity smoke uses two scoring profiles. |
| `plans/linux-sched.json` | Legacy HTTP confirmatory preview. The printed seed increments, but arm order rotates a single base permutation. The preview omits the v3 policy dimension. |
| `plans/sched-core-*.json` | Three plans from direct Python matrix entry points. CPU count, kernel and hostname are removed. No SSH or guest staging was invoked. Delta files cover one example arm each, outside campaign-level pairing. |
| `plans/cpu-limits*.json` | Two 36-cell blocks and a separate Phase 8 factor-order and budget case. Check the sequence, including absent versus zero limits. |
| `synthetic/linux-null.json`, `linux-injected.json` | Original dry-run data and analyzer outputs. Each has 540 rows, 45 verdicts and 15 exclusions. There are zero effect decisions for null, and ten regressions for injected data. |
| `synthetic/linux-full.json` | An additional input reconstructed by the Go synthetic generator using 12 blocks and both throttling outcomes. The repository analyzer produced 55 verdicts (25, 10, 20) and 30 exclusions. All 15 injected regressions are on scx_mavd. |
| `synthetic/cpu-limits/` | The existing dry run's pilot and confirmatory CSVs, sample size, summary CSV and JSON. Three blocks yield 108 confirmatory cell observations. |

Compare ordered designs, field units, IDs, families, counts, exclusions, decisions and gates exactly. Compare deterministic numeric results initially at absolute or relative tolerance 1e-9 before display rounding. Keep full precision in the reference reader. Bootstrap endpoints depend on resampling indices. Reproduce the legacy generator or freeze those indices for an exact comparison. If the sampling design or estimator changes, version the difference explicitly. Never approve a changed decision just because the numeric deviation looks small.

## Regenerating and comparing the synthetic data

The active generator is `cmd/migration-capture`. It requires a checkout whose
Git HEAD is exactly `5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed` and whose
canonical lock digest matches the frozen input. It creates a new output
directory atomically, refuses an existing path, and produces all 22 artifacts
from deterministic Go generators and analyzers. It does not read the reference
outputs. No SSH, Kubernetes API, guest, or host measurement is performed.

```sh
(cd testdata/migration && sha256sum --check SHA256SUMS)
go run ./cmd/migration-capture /path/to/pinned-checkout /tmp/k8labs-recapture-01
go test -count=1 ./cmd/migration-capture ./internal/experiment/syntheticgen
```

The Go tests compare every generated output with the original references:
input CSVs are exact, and numeric analysis values use absolute or relative
`1e-9` tolerance. The original freeze and placement exit codes and error text
are historical observations; the regenerated findings also exercise the Go
admission and placement reducer, and do not claim a new legacy execution.
The static `legacy_freeze_exit`, `legacy_dry_run_exit`, `legacy_rows` and
`legacy_outcome` fields record the original fixture scenario's behavior.

`ORIGINAL-SHA256SUMS` is the unmodified checksum manifest from the supplied
migration fixture archive. The original migration kit remains separate and
unmodified; after extracting its fixture archive, run
`sha256sum --check ORIGINAL-SHA256SUMS` from the extracted fixture root (or
use that archive's original `SHA256SUMS`). The active `SHA256SUMS` verifies the
current files and separately pins this original manifest. The original
acceptance and migration-map digests remain independently pinned by the Go
inventory tests. No archived legacy program is required by the Go checks.
