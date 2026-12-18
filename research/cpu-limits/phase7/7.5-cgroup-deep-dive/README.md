# CPU cgroup inspection

Inspect an explicit cgroup hierarchy or fixture from the repository root:

```sh
research/cpu-limits/phase7/7.5-cgroup-deep-dive/analyze.sh \
  --root /absolute/cgroup-root --group relative/group
```

The command reads controller availability and CPU files below the supplied
root without following symlinks. It distinguishes absent optional files from
invalid or unreadable values. CPU max, weight, statistics, pressure and
uclamp values are parsed when available. It does not create workloads, discover
Pods or establish ownership and continuity. For request/limit propagation,
use the separate offline `cpu-phase1-gate --kind cgroups` check. The original
live runner and its recorded observations are historical and can be inspected
with `git show 4746053:research/cpu-limits/phase7/7.5-cgroup-deep-dive/analyze-cgroup-v2.py`.
