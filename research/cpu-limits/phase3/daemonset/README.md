The retired placeholder DaemonSet did not attach BPF and is no longer a
supported deployment. The scoped read-only cgroup observer manifest is
[`../../observers/collector-daemonset.yaml`](../../observers/collector-daemonset.yaml).
It does not collect BPF traces. Bounded global kprobe capture is provided by
`cmd/cpu-phase3-trace` and requires explicit authorization and a pinned binary.
