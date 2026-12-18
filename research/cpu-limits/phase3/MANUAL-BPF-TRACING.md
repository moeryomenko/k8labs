# Manual BPF tracing

The current bounded global capture and staging procedure is documented in
[DEPLOYMENT.md](DEPLOYMENT.md). Saved histogram and context-switch text can be
read using `go run ./cmd/cpu-phase3-summary --help`, while historical throttle
text can be read using `go run ./cmd/cpu-phase3-traces --help`. These reducers
cannot establish source identity, event loss, per-container attribution or
causality.

The previous guide is retained at local Git revision `4746053` (`git show 4746053:research/cpu-limits/phase3/MANUAL-BPF-TRACING.md`).
It included an invalid throttle tracepoint and is historical, not an execution
recipe. No live operation is necessary for offline analysis.
