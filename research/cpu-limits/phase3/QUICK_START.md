# Phase 3 quick start

Read [DEPLOYMENT.md](DEPLOYMENT.md) before running any capture. The Go tracer
captures bounded global throttle and unthrottle kprobe events using an explicitly
pinned bpftrace binary. It does not attribute events to containers or measure
throttle durations. No live trace is needed to inspect saved observations.

```sh
# Summarize historical recorded histogram or switch output.
go run ./cmd/cpu-phase3-summary --kind histogram --input path/to/histogram.txt
go run ./cmd/cpu-phase3-summary --kind switches --input path/to/switches.txt
# Summarize historical throttle text files in the chosen directory.
go run ./cmd/cpu-phase3-traces --help
```

The separate read-only cgroup observer is described by
`../observers/collector-daemonset.yaml`. Its readiness only covers inventory and
rooted reads. Neither source proves ownership, loss-free tracing or campaign
qualification. Earlier commands and measurements remain in the original
revision `4746053` (`git show 4746053:research/cpu-limits/phase3/QUICK_START.md`).
