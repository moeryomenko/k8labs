# Phase 7 support tools

`cmd/cpu-phase7-cgroup` reads an explicit cgroup root and group without remote
shell discovery. The scoped `cmd/cpu-limits-observer` supplies read-only
Kubernetes inventory and cgroup metrics. Neither establishes ownership or
continuity on its own.

`cmd/cpu-phase7-loadgen` implements bounded fixed-rate loopback measurements
with latency and status summaries. It supports `--no-keepalive`; its 1,000 rps
and 30-second limits and literal loopback requirement make it unsuitable for
reproducing the historical remote campaigns. No unqualified remote load or
implicit host command is executed. Historical source can be inspected with
`git show 4746053:research/cpu-limits/phase7/lib/loadgen.py` or the corresponding
`node_access.py` path.
