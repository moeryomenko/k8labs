# Phase 3 tracer deployment

The Go tracer performs a bounded global CFS bandwidth kprobe capture. It does
not assign events to a cgroup, infer throttle duration, or verify event loss.
`cpu-limits-observer` separately serves read-only cgroup metrics from a scoped
Kubernetes inventory. Its manifest is `../observers/collector-daemonset.yaml`.
Neither component qualifies a measurement by itself.

From the repository root, build and stage the tracer for review. Supply an
absolute path and SHA256 for the approved bpftrace binary on the target node.
The staging command verifies both binaries, creates a new directory and does not
install, enable or start a service.

```sh
go build -o /tmp/cpu-phase3-trace ./cmd/cpu-phase3-trace
trace_sha=$(sha256sum </tmp/cpu-phase3-trace); trace_sha=${trace_sha%% *}
# Set bpftrace_path and bpftrace_sha to the approved target binary and digest.
research/cpu-limits/phase3/systemd/install.sh \
  --stage /tmp/cpu-phase3-stage --binary /tmp/cpu-phase3-trace \
  --binary-sha256 "$trace_sha" --bpftrace "$bpftrace_path" \
  --bpftrace-sha256 "$bpftrace_sha" --duration 60
```

The staged unit is a one-shot service. An authorized operator must review and
install its binary, unit and environment file before starting it on the target.
It needs working BPF and both kprobe symbols. Missing privileges, probes, a
binary digest mismatch or incomplete output fail the run. The tracer requires
explicit global capture acknowledgement and runs for no more than 120 seconds.
The pinned binary is copied to a sealed in-memory executable before launch.

Historical prototype details are available at local Git revision `4746053` (`git show 4746053:research/cpu-limits/phase3/DEPLOYMENT.md`).
Its invalid throttle tracepoint and privileged placeholder DaemonSet are not
current deployment instructions.
