# Go experiment candidate

The Go candidate supports offline planning, synthetic placement replay and a
compiled single-block simulation. It does not yet execute a live experiment or
qualify a lab. The legacy CLI and research runners remain available. Synthetic
results are not confirmatory evidence, and the smoke design forbids statistical
verdicts.

## Build and run a synthetic block

From the repository root, with the module dependencies available locally:

```sh
mkdir -p bin
go build -o bin/k8labs ./cmd/k8labs
go test -c -o bin/k8labs-experiments.test ./experiments/suite
bin/k8labs experiment list
work=$(mktemp -d)
bin/k8labs experiment plan kube-sched/capacity --phase smoke \
  --seed 20261015 --out "$work/design.json"
bin/k8labs experiment validate --plan "$work/design.json"
bin/k8labs experiment replay --plan "$work/design.json" \
  --fixture testdata/migration/reference/findings/placement.json
bin/k8labs experiment run --simulate \
  --suite "$PWD/bin/k8labs-experiments.test" \
  --plan "$work/design.json" \
  --fixture testdata/migration/reference/findings/placement.json \
  --out "$work/runs"
```

The run creates one `attempt-*` directory under `$work/runs`. Set `attempt` to
that directory to inspect it:

```sh
attempt=$(find "$work/runs" -mindepth 1 -maxdepth 1 -type d -name 'attempt-*' -print -quit)
bin/k8labs experiment inspect --plan "$attempt/design.json" \
  --binding "$attempt/binding.json" --attempt "$attempt/attempt.json"
bin/k8labs experiment report --dir "$attempt"
bin/k8labs experiment recover --inspect --dir "$attempt"
bin/k8labs experiment resume --inspect --dir "$attempt"
```

The design and binding have separate digests. The directory also contains the
fixture, descriptor, durable per-cell start markers, cell manifests, a fixture
journal, and Ginkgo JSON and JUnit reports. The parent checks the report, cell
manifests, binding and verified fixture cleanup before marking the attempt
complete. `inspect` checks artifact identity; `report` additionally checks the
completed simulation evidence. Neither verifies a live cluster identity.

The fixture contains one observation. Replay explicitly simulates create
responses and repeated identical observations over ten seconds. A valid replay
contains 12 bound Pods, three sustained rejections and 12 bound-only latency
records. Two seconds is 2,000 ms. This result is synthetic; it does not establish
that a real scheduler would reach the same state.

An interrupted synthetic attempt may be inspected or recovered with
`experiment recover --dir "$attempt"`. Recovery takes the attempt's existing
lease, refuses a busy lease, verifies the synthetic journal, and preserves start
markers. It does not dispatch the measurement again. Automatic resumption and
replacement remain unavailable because the supplied smoke design does not
declare a replacement policy. Live recovery is not implemented.

A synthetic binding can also be generated separately:

```sh
bin/k8labs experiment freeze --plan "$work/design.json" \
  --fixture testdata/migration/reference/findings/placement.json \
  --out "$work/binding.json"
```

Freeze refuses an existing destination, including a symlink. The binding is
synthetic and is not an attestation of live machine, kernel or cluster identity.

## Other offline inputs

`experiment plan CASE --phase preview --seed N` prints non-executable previews
for the registered kernel, scheduler and CPU-limits cases. These previews have
unresolved binding or frozen inputs. The new ordering algorithms are versioned;
use `experiment plan FAMILY --saved-order FILE` to preserve an explicitly
supplied historical order as non-executable evidence. Supported family names
for this import match the filenames in `testdata/migration/reference/plans/`
without `.json`.

Phase 8 requires an explicit factor JSON object and a trial budget:

```sh
bin/k8labs experiment plan cpu-limits/phase8 --factors factors.json \
  --repetitions 2 --seed 17 --budget-cap 8 --allow-fractional
```

Without fractional opt-in or explicit over-budget confirmation, an over-budget
plan fails. A fractional plan keeps the baseline first. The Go ordering is
versioned and does not claim to reproduce Python's random stream.

Synthetic factorial inputs can be analyzed offline:

```sh
bin/k8labs experiment analyze \
  --fixture testdata/migration/reference/synthetic/linux-injected.json
base=testdata/migration/reference/synthetic/cpu-limits/confirmatory
bin/k8labs experiment analyze --phase confirmatory \
  --blocks "$base/blocks.csv" --metrics "$base/metrics.csv" \
  --cgroups "$base/cgroups.csv" --format csv > "$work/cpu-summary.csv"
```

These routes accept synthetic inputs only. They are parity checks against the
stored corpus, not authorization to promote pilot or simulated observations
into confirmatory analysis. The CPU-limits analyzer rejects wrong-phase rows,
unknown cells and missing or mixed evidence.

For saved synthetic cgroup-mode rows, `experiment modes-analyze --matrix
matrix.jsonl --meta meta.json --synthetic` reports shares, nested pod shares,
and long metrics. `--format csv` exports shares; `--format metrics-csv` exports
the long metrics. Ratios compare matching repetitions to `smp`, rather than
comparing independently averaged shares. This route does not run workloads or
produce the legacy Markdown report.

For a disposable KVM guest smoke log that contains `KVM-SMOKE-ROW` and
`KVM-SMOKE-META` records, extract the saved inputs and analyze them as follows:

```sh
awk '/^KVM-SMOKE-ROW / {sub(/^KVM-SMOKE-ROW /, ""); print}' guest.log > matrix.jsonl
awk '/^KVM-SMOKE-META / {sub(/^KVM-SMOKE-META /, ""); print}' guest.log > meta.json
bin/k8labs experiment modes-analyze --matrix matrix.jsonl --meta meta.json \
  --isolated-smoke > modes-smoke-analysis.json
```

The smoke reader checks the declared boot and run identity, seed, one-second
windows, and each cell and group against the seed-17 plan. Its provenance is
self-reported by the input files; it is marked non-synthetic smoke and never
eligible as a campaign. The extracted files and the log should be retained
together with the workload hashes.

## Authoring a preview

Within this module, a new scheduler-factor preview can reuse the typed protocol
and planner by registering a definition in a catalog. For example, a test may
copy `catalog.QuotaHTTP()`, assign a new case ID and scheduler factor values,
register it with `catalog.NewRegistry()`, and call
`plan.CompileWithRegistry(registry, id, "preview", seed, lockBytes)`. The
registry validates factor identities and declared units and copies the input.
This adds a preview using existing operations; it does not add a live adapter or
a new command to an already compiled binary. New workloads, observers,
measurements and recovery behavior still require their own implementation and
qualification.

## Live preflight

`experiment preflight` accepts an absolute workload kubeconfig, explicit context,
kube-system UID and three `--worker NAME=UID` arguments. It performs read-only,
time-bounded checks and reports free-slot estimates from allocatable resources
and current Pod requests. It reports `incomplete`: the snapshot is not a
reservation and scheduler feasibility, owned profile changes, admission and
recovery are not qualified. The three-worker overlay in
`research/kube-sched/overlays/three-workers` renders separately and is never
applied by this command.

## Offline validation and artifact inventory

`experiment validate-cpu-freeze --cpu-policies policies.json --sample-size
sample-size.json --rendered rendered.json` validates complete pilot sizing and
checks the four frozen policies against the supplied rendered values. The
rendered JSON maps each workload to `fit_millicores` and `low_millicores`.
It identifies synthetic sizing and does not qualify a live run.

`experiment quota-design --plan preview.json --sample-size sizing.json --out
frozen.json` creates a non-executable quota design with the separately frozen
number of blocks. Each block contains 12 cells. The sizing JSON contains
`schema_version`, `workload`, `blocks`, and `provenance`; block count must be at
least 12 and a multiple of 12. `experiment validate-quota-block --design
frozen.json --block b001 --statuses statuses.json` checks the cell IDs,
observer directories and required complete, lossless status records. This
checks supplied status records, not artifact provenance or live operation.
`experiment admit-quota-block --design frozen.json --block b001 --statuses
statuses.json --quota quotas.json --bandwidth bandwidth.json --out
admission.json` additionally checks the frozen quota and explicit lavd/mavd
bandwidth probe, launch flag and quota/period readback values. It writes a new
diagnostic record even when those checks fail; supplied evidence still needs
independent provenance and does not qualify live execution.

`experiment data usage --root /absolute/path` reports regular-file sizes and
skips symlinks. `experiment data prune-preview --root /absolute/path` lists
verified complete synthetic attempts as candidates; it does not delete them.
Candidates require fresh ownership and state checks before any future deletion.

The compiled Ginkgo suite currently executes synthetic placement and factorial
analysis leaves. Offline collectors parse explicit saved artifacts; they do not collect
from a host. Other family plans and their validation are not live adapters.
For a separate synthetic factorial analysis, `experiment synthetic-factorial
--suite /absolute/path/to/suite.test --fixture synthetic.json --out output-dir`
runs one suite leaf and publishes its verified analysis, including regression
results. It does not turn placement smoke results into verdicts. A failed
synthetic fixture cleanup marks the attempt dirty; use `experiment recover
--dir ATTEMPT` to verify recovery before another simulation at that root.

An opt-in `TestIsolatedSchedulerPlacement` runs a disposable envtest API server
and real kube-scheduler in a separate user and network namespace. Set
`K8LABS_ISOLATED_SCHEDULER_TEST=1` and provide absolute paths in
`K8LABS_ENVTEST_ASSETS`, `K8LABS_SCHEDULER_BINARY` and
`K8LABS_QUALIFICATION_OUT`. Run only inside the isolated network configured for
the qualification; the test refuses ordinary host network interfaces. It loads
the checked-in scheduler profiles, creates synthetic Node objects and checks
actual API watches, UID-bound Pod observations, reducer timing and cleanup.
It stores raw Pod and reducer snapshots in a new evidence directory. There is
no kubelet or workload execution, so it does not qualify a live lab adapter.

Run from the repository root after setting the three paths above. The dummy
interface and default route give the API server an address to advertise and
exist only inside the new network namespace. The dummy interface has no peer.
`-p 1` runs the two control planes in sequence.

```sh
export K8LABS_ENVTEST_ASSETS K8LABS_SCHEDULER_BINARY K8LABS_QUALIFICATION_OUT
K8LABS_ISOLATED_SCHEDULER_TEST=1 KUBECONFIG=/nonexistent unshare -Urn sh -eu -c '
  ip link set lo up
  ip link add isolated0 type dummy
  ip addr add 192.0.2.1/24 dev isolated0
  ip link set isolated0 up
  ip route add default via 192.0.2.254 dev isolated0
  go test -p 1 -v -count=1 \
    -run "^(TestIsolatedSchedulerPlacement|TestP07IsolatedPreflightHasNoWrites)$" \
    ./internal/experiment/podwatch ./internal/experiment/preflight
'
```

The companion topology test reads three synthetic Node domains and four Pods
from the disposable API. Its watch-expiry case injects a 410 event, then uses
the real API for UID relisting and marks timing invalid; it does not simulate
etcd compaction. Mixed-rejection tests update a Pod status in that isolated API.

The separate `tests/singleplacement` Ginkgo binary is an opt-in qualification
for the explicitly identified disposable `kind-k8labs-single` cluster. It is
not exposed by the normal experiment CLI. It requires the exact API and Node
UIDs, an empty run-labelled namespace, a shared lease directory, the pinned
scheduler binary and preloaded pause image, and an empty artifact directory.
It uses a dynamic CPU request derived from current free capacity; this is a
distinct protocol from the canonical fixed-request smoke design. It checks both
external scheduler profiles, Pod readiness and image identity, watches the
placement result, and verifies owned Pod removal and the unchanged default
scheduler before writing `result.json`.

The qualification records its binding and each Pod intent before submission,
then persists the acknowledged UID. An attempt without an acknowledged UID
leaves cleanup unverified even if a later read finds no Pod. It leaves an active
marker if cleanup or process state is uncertain. Such a
marker requires explicit investigation and recovery; this binary does not
automatically clear it or retry a claimed run. Successful artifacts are the
binding and result files plus each phase's intent, journal, readiness and
observation records. Kubeconfig, scheduler private key and guest-only scheduler
logs are not part of that artifact set. The qualification does not itself
authorize production dispatch.
