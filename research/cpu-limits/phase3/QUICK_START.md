# Phase 3 Quick Start Guide

Three approaches for collecting BPF traces from Kubernetes guest VMs. Choose based on your environment.

## Approach Comparison

| Approach | Status | Automation | Performance | Best For |
|----------|--------|------------|-------------|----------|
| 1. Privileged DaemonSet | ❌ Blocked | Full | High | (Blocked by rootless crun) |
| 2. Manual SSH | ✅ Working | Manual | High | One-off experiments |
| 3. Systemd prototype (Rust) | Unqualified historical prototype; invalid probe | — | — | Not a production deployment |

---

## Approach 2: Manual Collection (Quick Experiments)

**Use when**: You need traces for a specific workload once.

### Steps

1. Deploy workload:
   ```bash
   kubectl apply -f research/cpu-limits/phase2/workloads/cpu-bound-burstable.yaml
   ```

2. Generate collection commands:
   ```bash
   python3 research/cpu-limits/phase3/collect-guest-bpf.py
   ```

3. Follow the output instructions to SSH into the node and run bpftrace.

**Pros**: No installation, works immediately  
**Cons**: Manual process, not automated

📖 Full guide: [manual-bpf-trace.md](manual-bpf-trace.md)

---

## Approach 3: Historical systemd prototype

The Rust source is retained as historical material. It includes an invalid
tracepoint and is not qualified for production or as an evidence source.

---

## What Gets Collected

### BPF Traces
- `sched:sched_wakeup` to `sched:sched_switch` pairs (wake-to-run delay)
- CFS bandwidth transitions from the `sched_cfs_period_timer`,
  `throttle_cfs_rq_work`, and `unthrottle_cfs_rq` kprobes
- Nanosecond timestamps; see Phase 7.4 for the delivered trace

> There is no `sched:sched_cfs_quota_throttled` tracepoint. Any probe of that
> name in this file was wrong; the replacement above is what actually attaches.

### Cgroup Metrics
- `cpu.stat` fields (usage, throttling, bursts)
- 10-second intervals
- Correlated with BPF events by pod UID

---

## Analysis

After collecting traces, analyze them:

```bash
# Approach 2: Analyze manual traces
go run ./cmd/cpu-phase3-traces --trace-dir /path/to/trace-files --output-dir /tmp/cpu-phase3-traces --compare

# Approach 3: Query Prometheus
# Throttle ratio by pod
k8s_container_throttle_ratio

# BPF vs cgroup discrepancy
k8s_container_bpf_throttle_events_total - k8s_container_throttled_periods_total
```

---

## Troubleshooting

### bpftrace not found
```bash
sudo dnf install bpftrace kernel-devel
```

### No pods discovered
```bash
# Check kubelet cgroup exists
ls -la /sys/fs/cgroup/kubepods.slice/
```

### BPF tracer fails
```bash
# Test bpftrace manually (probes that exist on this kernel)
sudo bpftrace -e 'kprobe:sched_cfs_period_timer { @n++; }' -c 'sleep 2'
sudo bpftrace -e 'tracepoint:sched:sched_switch { @n++; }' -c 'sleep 1'
```

### Service won't start (Approach 3)
```bash
# Check logs
journalctl -u k8s-bpf-tracer -n 50
```

---

## Next Steps

1. **Phase 3 complete**: BPF traces + cgroup metrics collected
2. **Phase 4**: Correlate with Phase 2 evidence, generate final report
3. **Phase 5**: Write comprehensive guide for developers and admins
