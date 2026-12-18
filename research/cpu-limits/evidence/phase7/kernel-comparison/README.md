# Evidence: kernel scheduler comparison (7.6)

The files the documentation cites:

| File | What it holds |
|------|---------------|
| `kernel-comparison-20261026T212246Z.json` | The full matrix: 4 scenarios x 5 CFS modes x 2 arms, 2 repetitions of 8 seconds. 110 summary rows in total (55 per arm), no failures; the two `-rows-*.jsonl` files hold 110 raw rows per arm. `cfs-rows-20261026T212246Z.jsonl` and `scx_lavd-performance-rows-20261026T212246Z.jsonl` are the raw per-cgroup rows behind it. |
| `cpu-bandwidth-20261026T214327Z.json` | The `quota` scenario under CFS, `scx_lavd --performance` and `scx_lavd --performance --enable-cpu-bw`. This is the evidence that `cpu.max` is not enforced without the flag. |
| `preempt-20261026T214749Z.json` | The `latency` scenario under `preempt=lazy` and `preempt=full`, switched at runtime, 3 repetitions per model. |
| `survey-clean-20261027T030516Z.json` | `scx_bpfland` and `scx_mitosis` against CFS on `7.3.0-k8labs`: weights, quota and wakeup latency, 2 repetitions. |
| `cells-mitosis-20261027T031216Z.json` | The two-cell isolation test: weights 400 and 100, four threads each, CFS against `scx_mitosis`. |
| `mavd-try-20261027T022959Z.json`, `nitosis-try-20261027T023315Z.json` | The two schedulers that cannot load on `7.3.0-k8labs`. The failure text is in `arms[].error` and in the pod logs; they need `bpf_call_rcu` and the `sub_cid_sched_updated` ops field. |

Not results, kept so the history is inspectable:

- `kernel-comparison-<older timestamp>.json` and `smoke-*.json`: harness
  development before the real runs.
- `mitosis-try-*.json`: the `--cell-parent-cgroup` path was wrong
  (`/sys/fs/cgroup` was prepended to an absolute path), so the scheduler never
  attached.
- `mitosis-73-20261027T024145Z.json`: discarded. A kernel build on the same
  host as the cluster VMs starved the node, halving every CPU-second; the
  per-scenario numbers are internally consistent but not comparable with
  `survey-clean`.
- `survey-73-20261027T020637Z.json`: a valid bpfland run, superseded by
  `survey-clean`, which measures bpfland and mitosis against the same CFS
  baseline in one go.

## Offline analysis

```bash
go run ./cmd/cpu-phase7-kernel \
  --input research/cpu-limits/evidence/phase7/kernel-comparison/cfs-rows-20261026T212246Z.jsonl \
  --input research/cpu-limits/evidence/phase7/kernel-comparison/scx_lavd-performance-rows-20261026T212246Z.jsonl
```

The reducer computes shares within each repetition before aggregating and
reports CPU seconds, throttling and available latency observations. It accepts
explicit complete JSONL cells only. These historical inputs have unverified
provenance and the output is not a campaign verdict. Live scheduler dispatch
is unavailable until an ownership-qualified adapter is supplied.
