# Phase 3 BPF tracing

The original privileged-container approach did not run as designed under
rootless crun. Phase 7.4 recorded wake-to-run tracing in
`evidence/phase7/live-bpf/scheduler-trace-20261026T192056Z.json`. Historical
results and the original protocol remain available in local Git revision `4746053` (`git show 4746053:research/cpu-limits/phase3/README.md`).

The Go tools separate cgroup observations from global BPF events.

- `cpu-limits-observer` serves read-only cgroup metrics from a scoped inventory.
  The deployment manifest is `../observers/collector-daemonset.yaml`.
- `cpu-phase3-trace` captures bounded global `throttle_cfs_rq_work` and
  `unthrottle_cfs_rq` kprobe events using an explicitly pinned bpftrace binary.
  It reports no per-cgroup attribution, throttle duration or loss guarantee.
- `cpu-phase3-traces` summarizes historical throttle text. `cpu-phase3-summary`
  summarizes saved scheduling histograms and context-switch counts.

See [DEPLOYMENT.md](DEPLOYMENT.md) and [QUICK_START.md](QUICK_START.md) for
current commands. A separate owner and boot identity fence, verified process
lifetime and loss accounting are required before any capture can be used as
qualified campaign evidence. The retired prototypes used the nonexistent
`sched:sched_cfs_quota_throttled` tracepoint and must not be used.
