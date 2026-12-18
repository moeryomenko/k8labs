# CPU-limits release record

## Status

**Partially measured.**

The live gate passed on the selected custom-kernel worker. The pilot completed
three blocks with 36 complete cells in each block. The pilot has 108 complete
cells.

Policy calibration failed for `cpu-bound`, `io-bound`, and `hybrid`. The
calibration process blocked the confirmatory campaign. The campaign collected no
confirmatory workload, block, cell, metric, cgroup snapshot, or trace. This
release does not claim a confirmatory result.

## Reproduce the recorded release

Run the commands from the repository root. These commands check the fixed
matrix, the offline suite, and the stored pilot analysis.

```sh
task cpu-limits-plan
task cpu-limits-validate
go test -count=1 ./cmd/cpu-limits ./internal/experiment/analysis/cpulimits ./internal/experiment/cpuplot
go test -race -count=1 ./cmd/cpu-limits ./internal/experiment/analysis/cpulimits ./internal/experiment/cpuplot
bats research/cpu-limits/tests/test-cpu-limits.bats
find research/cpu-limits -type f -name '*.sh' -print0 | xargs -0 -r -n1 bash -n
find research/cpu-limits -type f -name '*.sh' -print0 | xargs -0 -r shellcheck
```

The recorded pilot inputs are not shipped with this repository. Historical
byte-for-byte regeneration is not currently supported by the Go analyzer:
the Go output adds qualification labels and refuses trace rows without explicit
run, block and cell identity. The original implementation and recipe remain
available at source revision `47460535d30e8da2c6b230708bbc82291a438dd5` in a
separate checkout. Do not treat synthetic output as the recorded pilot.

The following offline checks use the shipped synthetic fixture. The Go tests
above check its 108 joined cells and 16 contrast values against the frozen
reference. Each subsequent comparison checks independently generated artifacts
and must produce no output.

```sh
output_dir="$(mktemp -d /tmp/cpu-limits-release.XXXXXX)"
fixture="testdata/migration/reference/synthetic/cpu-limits/confirmatory"
go run ./cmd/cpu-limits analyze --synthetic --phase confirmatory \
  --blocks "$fixture/blocks.csv" --metrics "$fixture/metrics.csv" \
  --cgroups "$fixture/cgroups.csv" --output-dir "$output_dir/analysis"
go run ./cmd/cpu-limits analyze --synthetic --phase confirmatory \
  --blocks "$fixture/blocks.csv" --metrics "$fixture/metrics.csv" \
  --cgroups "$fixture/cgroups.csv" --output-dir "$output_dir/analysis-repeat"
diff -r "$output_dir/analysis" "$output_dir/analysis-repeat"
go run ./cmd/cpu-limits plots \
  --input "$output_dir/analysis/summary.json" \
  --output-dir "$output_dir/plots"
go run ./cmd/cpu-limits plots \
  --input "$output_dir/analysis/summary.json" \
  --output-dir "$output_dir/plots-repeat"
diff -r "$output_dir/plots" "$output_dir/plots-repeat"
go run ./cmd/cpu-limits design --plan --blocks 2 --seed 20261024 --json > "$output_dir/plan.json"
go run ./cmd/cpu-limits design --plan --blocks 2 --seed 20261024 --json > "$output_dir/plan-repeat.json"
cmp "$output_dir/plan.json" "$output_dir/plan-repeat.json"
go run ./cmd/cpu-limits dry-run --output-dir "$output_dir/synthetic-a"
go run ./cmd/cpu-limits dry-run --output-dir "$output_dir/synthetic-b"
diff -r "$output_dir/synthetic-a" "$output_dir/synthetic-b"
```

The Go figures are deterministic but differ from the historical figures. In
particular, per-cell p99 values are not presented as raw latency samples, and
the figures label the input as unqualified.

## New live campaign

Live deployment and cell dispatch are currently unavailable. The observer
apply/delete script and block runner fail closed until ownership-safe lifecycle,
an authenticated node inventory channel, cleanup, and collection continuity
are qualified. The sample-size task emits an unqualified descriptive artifact,
not an authorization to run confirmatory cells. The recorded campaign remains
blocked; its historical failure records are unchanged.

## Data paths and retention

The series stores run data outside Git. The data root is:

```text
${K8LABS_RESEARCH_DATA_ROOT:-<repo>/build}/research/cpu-limits/
```

- Pilot records: `pilot/blocks.csv`, `pilot/cgroups.csv`, and
  `pilot/metrics.csv`.
- Pilot analysis: `pilot/analysis/`, including `trace-rows.json`, summaries,
  and generated plots.
- Freeze records: `policies.json` and `sample-size.json`.
- Confirmatory record: `confirmatory/SKIPPED.md`.
- Confirmatory raw data: absent. The campaign did not start.

Keep the pilot data root and its raw trace inputs outside Git for the lifetime
of this release. Do not use `task cpu-limits-clean` for the recorded pilot data.
The repository retains release documents and figures. It does not retain raw run
data. This series has no time-based retention period.

## Block counts and sample size

- Pilot blocks: 3 complete blocks.
- Pilot cells: 108 complete cells. Each block has 36 complete cells.
- Confirmatory blocks: 0. No confirmatory cell exists.
- Confirmatory sample size: not authorized. `policies.json` and
  `sample-size.json` have status `FAIL`.

## Known limitations

- The pilot is descriptive. It has one worker and three blocks.
- Calibration did not freeze valid low limits for `cpu-bound`, `io-bound`,
  and `hybrid`.
- The confirmatory campaign did not run.
- Throttle-gap contrasts are incomplete where the cgroup had zero CFS periods.
- The trace values are pilot-descriptive evidence from selected five-second
  slices. They do not describe every cell or a full measurement window.
- The campaign collected no cgroup-mode, base-slice, or `sched_ext` measurement.

## Final verifier verdict

The final verifier verdict is **PASS**. See
`.agent/tasks/cpu-limits-21-final-verify/verdict.json`.

The verifier passed VC-01 through VC-08. It verified the evidence records, the
offline suite, pilot reproducibility, trace classification, protected paths,
commit metadata, guide limits, and fail-closed confirmatory status.

The verifier PASS means that the recorded release is consistent and reproducible.
It does not change the campaign status. The campaign remains partially measured.

## Next steps

1. Run a new pilot calibration for the three workloads without a valid low limit.
2. Create passing `policies.json` and `sample-size.json` records.
3. Run confirmatory blocks only after both records pass.
4. Run focused cgroup-mode, base-slice, and `sched_ext` experiments only after
   successful freeze records authorize the confirmatory campaign.
