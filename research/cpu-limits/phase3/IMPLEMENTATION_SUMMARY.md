# Phase 3 implementation summary

The prior placeholder DaemonSet and systemd prototype are historical. The
prototype used an invalid tracepoint and the DaemonSet did not attach BPF.
Their original descriptions remain in local Git revision `4746053` (`git show 4746053:research/cpu-limits/phase3/IMPLEMENTATION_SUMMARY.md`).

Current Go tools and their limits are documented in [README.md](README.md).
The cgroup observer exposes read-only metrics through a scoped inventory. The
separate one-shot tracer collects only global throttle/unthrottle kprobe events
and does not claim per-cgroup attribution, duration or loss-free capture.
Staging instructions are in [DEPLOYMENT.md](DEPLOYMENT.md).
