# Phase 7.4 scheduler traces

The historical live dispatcher is retired. Live capture is unavailable until
ownership fencing, pinned workloads, target process identity, loss accounting,
and verified cleanup are qualified. The recorded campaign data are historical;
the trace program filters by process name and cannot prove ownership.

From the repository root, reduce an existing bpftrace aggregate without making
any cluster or host changes:

```sh
go run ./cmd/cpu-phase7-trace aggregate --input /path/to/trace-output.txt
```

For normalized scheduler-event CSV, pass explicit target PIDs:

```sh
go run ./cmd/cpu-phase7-trace events --input /path/to/events.csv --pid 123
```

Both commands read bounded regular files, write JSON to standard output, and
label the result unqualified. The caller must establish provenance and event
coverage independently. A missing input or PID fails without producing output.
The checked-in trace program remains as historical source, not a live workflow.
