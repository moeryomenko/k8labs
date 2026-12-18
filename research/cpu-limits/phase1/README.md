# Phase 1: Environment and Capability Gate

Evaluate previously captured observations from the repository root:

```sh
go run ./cmd/cpu-phase1-gate --kind environment --input path/to/environment.json
go run ./cmd/cpu-phase1-gate --kind cgroups --input path/to/cgroup-validation.json
```

The environment gate checks the recorded identities, CPU inventory, cgroup
capabilities, tracing tools and scheduler tracepoints. The cgroup gate checks
the recorded CPU request-to-weight and limit-to-quota mapping and counters.
It assumes the standard kubelet shares-to-weight mapping and checks the
recorded period. These are offline checks of supplied data, with unverified
provenance. They do not discover a node or authorize live operations. The
read-only `cpu-cgroup-fixture` command can inspect an explicitly supplied
fixture hierarchy and inventory.

## Objective

Establish machine-readable environment metadata and validate that all required cgroup, tracing, and scheduler instrumentation is available before running experiments.

## Tasks

1. ✅ Extend node observer check to record complete environment
2. ✅ Resolve container IDs and validate cgroup-v2 access
3. ✅ Add capability gates for BTF, tracefs, SCX, bandwidth hooks
4. ✅ Add `bpftool` to observer and validate all BPF tools
5. ✅ Record shared-worker baseline and daemon noise

All five gates passed on the test node; see `GATES.md` for the pass records and
`phase1/evidence/` for the raw output.

## Evidence

Location: `research/cpu-limits/phase1/evidence/`

- `environment.json` - Complete environment metadata
- `cgroup-validation.json` - Per-container cgroup access validation
- `tool-smoke-tests.txt` - Output from smoke tests of all BPF tools
- `baseline-metrics.json` - Daemon CPU/memory baseline
