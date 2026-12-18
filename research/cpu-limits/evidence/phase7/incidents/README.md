# Phase 7.7 incident tools

## Historical artifact classification

The original write-up cites `incidents-20261027T000538Z.json` for the spike,
`incidents-run2-20261027T002520Z.json` for the ramp, HPA, eviction and drain
without a PDB, and `drain-pdb-20261026T235150Z.json` for the PDB drain. The
first run's ramp, eviction and drain were invalidated by an API connection
failure, so the subsequent run supplied those observations. These files may
not be present in a checkout; their names do not establish authenticity.

The earlier `incidents-20261026T215254Z.json`, `incidents-20261026T220541Z.json`,
`incidents-20261026T220815Z.json`, `incidents-20261026T221300Z.json`,
`incidents-20261026T221346Z.json`, and `incidents-20261026T221846Z.json`, and
`incidents-20261026T222423Z.json` were development runs before the target had
the CPU cost needed for the limited arm. The earlier
`incidents-20261026T224357Z.json`, `incidents-20261026T230711Z.json`,
`incidents-20261026T233648Z.json`, and `drain-nopdb-20261026T234710Z.json`
used a required selector that pinned replacement Pods to the drained node and
produced an artificial outage. Those files were excluded from the cited
results. Keep those classifications when reviewing historical material.

## Offline commands

From the repository root, preview the historical spike, ramp, eviction and
node-drain scenarios:

```sh
go run ./cmd/cpu-phase7-incidents --plan --scenarios spike,ramp,eviction,drain
go run ./cmd/cpu-phase7-incidents --plan --scenarios drain --drain-pdb
```

The preview preserves the original offered-load windows, 100m request,
120m limited arm, unlimited arm, three-replica eviction and drain, and HPA
configuration. It does not create resources, delete Pods, cordon or drain a
node, or collect measurements. There is no qualified live incident adapter.

To inspect a caller-supplied historical artifact, use
`go run ./cmd/cpu-phase7-incidents --replay incident.json`. The command retains
missing values, reports recorded failures and does not authenticate evidence or
establish collection completeness. Historical artifacts are not included in
all checkouts. A reported 95% ramp knee is a threshold in supplied observations,
not proof of a causal capacity limit.

`--simulate assumptions.json` produces a deliberately synthetic capacity-only
illustration for the selected scenarios. It requires positive explicit
`unlimited_capacity_rps`, `limited_capacity_rps`, `replica_capacity_rps`, and
`recovery_seconds`. A ramp also requires seven explicit `hpa_replicas` counts
between 1 and 6. The model assumes a fixed recovery time and capacity per
replica; it does not simulate queues, latency, retries, actual scheduling, or
HPA control. PDB simulation assumes two replicas remain available during the
outage; it does not predict Kubernetes behavior. Synthetic output cannot be
used as measured or confirmatory evidence.
