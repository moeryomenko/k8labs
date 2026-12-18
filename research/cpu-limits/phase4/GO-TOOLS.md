# Phase 4–6 Go tools

Run the commands below from the repository root. They only read supplied files
or print a preview. They do not create Pods, connect to nodes, run bpftrace,
change a scheduler or collect measurements. The old live scripts were retired;
live dispatch requires a separately qualified ownership and cleanup adapter.

```sh
go run ./cmd/cpu-phase45-plan --workload phase4
go run ./cmd/cpu-phase45-plan --workload phase4 --manifest cpu-bound-heavy-throttle
go run ./cmd/cpu-phase45-plan --workload phase5-nginx
go run ./cmd/cpu-phase45-plan --workload phase5-nginx --manifest nginx-heavy-throttle
go run ./cmd/cpu-phase45-plan --workload phase6-nginx
go run ./cmd/cpu-phase45-plan --asset nginx-config
go run ./cmd/cpu-phase45-plan --asset wrk-script
```

The plans include historical mutable image tags as descriptive inputs. They
are not qualified images or authorization to deploy them. Phase 5 stress-ng
inputs are available with `--workload phase5-stress`.

The Phase 6 preview uses checked-in manifest values. The historical
containerized launcher listed 1500m for the moderate CPU limit while the
manifest it applied declared 2000m; resolve that discrepancy before comparing
historic data. Both Phase 6 launchers now print this preview without cluster
access.

Phase 4 and 6 reports require a caller-supplied evidence directory; a fresh
checkout need not contain one. Set `PHASE4_EVIDENCE_DIR` to that directory:

```sh
: "${PHASE4_EVIDENCE_DIR:?set a directory of recorded Phase 4 evidence}"
go run ./cmd/cpu-phase4-report --evidence-dir "${PHASE4_EVIDENCE_DIR}"
go run ./cmd/cpu-phase6-report --evidence-dir "${PHASE4_EVIDENCE_DIR}"
```

Analyze previously recorded inputs by replacing the paths in these examples:

```sh
go run ./cmd/cpu-phase56-analysis --kind trace --input trace.csv --before before.json --after after.json
go run ./cmd/cpu-phase56-analysis --kind bpf --input bpf-output.txt
go run ./cmd/cpu-phase56-analysis --kind wrk --input wrk-output.txt
go run ./cmd/cpu-phase56-analysis --kind stress --input stress-output.txt
```

Trace CSV requires `timestamp_ns,event,pid,comm`; the cgroup inputs are JSON
objects with paired `usage_usec`, `throttled_usec` and `nr_throttled` counters.
The parser rejects missing/reset counters, malformed events and zero-duration
traces. Aggregate events are not automatically attributed to a workload and
the reports do not establish completeness or causality. BPF text values are
source-labelled samples, whose effective interval is not verified. The wrk
parser requires a single `WRK_RESULTS` marker pair; the stress parser requires
one recorded CPU row. Missing data is an error, not a zero measurement.
