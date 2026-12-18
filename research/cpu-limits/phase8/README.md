# Phase 8 reference workload

The Go reference service uses PostgreSQL and Redis and exposes `/work`,
`/healthz`, `/readyz`, `/meta` and `/metrics`. Its four workload mixes select
the read/write ratio and CPU work. `OTEL_EXPORTER_OTLP_ENDPOINT` enables the
OTLP gRPC metric and trace exporters; an unset endpoint disables export. Redis
pool wait measures admission to the explicit bounded Redis concurrency pool;
PostgreSQL pool wait measures connection acquisition. These values have distinct
implementations and should not be pooled with historical measurements without
qualification. Rebuilding the service changes the measuring instrument: do not
promote old results or models as evidence for the Go implementation.

Build the image from the repository root with
`podman build -f research/cpu-limits/phase8/service/Containerfile .`.
That command builds an image and is not run by the test suite. The workload
requires configured PostgreSQL and Redis; the tests use in-process fakes.

The load generator is available with `go run ./cmd/cpu-limits-phase8-loadgen`.
Use `--url`, `--mode open` or `--mode closed`, `--rate`, `--concurrency`,
`--duration-secs`, `--warmup-secs`, `--mix` and `--timeout-ms`. An invalid
measurement exits with status 3. `--output` writes a new file exclusively.
Open-loop samples are bounded and preserve the declared offered schedule;
closed-loop samples report achieved throughput. The report's latency values
are integer-millisecond nearest-rank percentiles. They are not the historical
HDR histogram implementation, so compare only within a documented protocol.
`completed`, `errors`, throughput and latency include only requests started
and finished in the half-open measured interval after warmup. Outcomes from
requests started in that interval but finished later are reported separately
as `completed_after_window` and `errors_after_window`. The latter invalidates
the measurement, as does a window with no completed requests. The existing
in-window fields retain their names; the late fields are additive.

For offline pilot analysis, `go run ./cmd/cpu-limits-phase8-pilot --input
measurements.json --out report.json` accepts `k8labs.phase8-pilot-input/v1`
JSON. Supply `node_capacity_millicores`, `min_limit_millicores`,
`max_limit_millicores`, `growth`, `max_cells`, the four explicit `slo`
thresholds, and an ordered `measurements` array. Each measurement contains
`limit_millicores`, `target_reached`, `before` and `after` cgroup samples
(`at_seconds`, `nr_periods`, `nr_throttled`, `throttled_usec`, `usage_usec`),
and `load` fields (`p50_latency_ms`, `p99_latency_ms`, `achieved_rate_rps`,
`error_ratio`, `completed`, `errors`, `valid`, and optionally `invalid_reason`).
The report labels its scope as supplied offline measurements; it does not prove
their origin or ownership. Live pilot dispatch remains disabled pending a
qualified Kubernetes adapter and ownership/cleanup integration.

The service uses [pgx v5.13.0](https://github.com/jackc/pgx) (MIT),
[go-redis v9.24.1](https://github.com/redis/go-redis) (BSD-2-Clause), and
[OpenTelemetry Go v1.48.0](https://github.com/open-telemetry/opentelemetry-go)
(Apache-2.0). Versions and module checksums are pinned in `go.mod` and
`go.sum`. OTLP exporter modules share the OpenTelemetry Go license.
