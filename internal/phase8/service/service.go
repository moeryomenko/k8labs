// Package service implements the Phase 8 PostgreSQL/Redis reference workload.
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Config struct {
	Mix, Profile  string
	CPUIterations uint64
}
type Dependencies interface {
	Ping(context.Context) error
	Read(context.Context, int64) error
	Write(context.Context, int64, string) error
}
type Service struct {
	config         Config
	deps           Dependencies
	metrics        *Metrics
	tracer         trace.Tracer
	served, failed atomic.Uint64
	cpuSink        atomic.Uint64
	started        time.Time
}

type mixWeight struct {
	reads int
	scale float64
}

func weightForMix(mix string) (mixWeight, bool) {
	switch mix {
	case "read-heavy":
		return mixWeight{9, .25}, true
	case "write-heavy":
		return mixWeight{2, 1}, true
	case "balanced":
		return mixWeight{5, .5}, true
	case "cpu-heavy":
		return mixWeight{3, 4}, true
	default:
		return mixWeight{}, false
	}
}

func ValidateConfig(c Config) error {
	if _, ok := weightForMix(c.Mix); !ok || c.Profile == "" || c.CPUIterations > 100_000_000 {
		return fmt.Errorf("invalid service configuration")
	}

	return nil
}

func New(c Config, d Dependencies, m *Metrics, t trace.Tracer) (*Service, error) {
	if err := ValidateConfig(c); err != nil {
		return nil, err
	}

	if d == nil || m == nil || t == nil {
		return nil, fmt.Errorf("missing service dependencies")
	}

	return &Service{config: c, deps: d, metrics: m, tracer: t, started: time.Now()}, nil
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /meta", s.meta)
	mux.HandleFunc("GET /metrics", s.prometheus)
	mux.HandleFunc("GET /work", s.work)

	return mux
}

func (s *Service) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	if err := s.deps.Ping(ctx); err != nil {
		http.Error(w, "dependency unavailable", http.StatusServiceUnavailable)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (s *Service) meta(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).
		Encode(map[string]any{"profile": s.config.Profile, "contract_version": "db-cache-mixed/v1", "mix": s.config.Mix, "cpu_iterations": s.config.CPUIterations, "served": s.served.Load(), "errors": s.failed.Load()})
}

func (s *Service) prometheus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = fmt.Fprintf(
		w,
		"# HELP bench_requests_served_total Requests answered by the measured handler\n# TYPE bench_requests_served_total counter\nbench_requests_served_total %d\n# HELP bench_request_errors_total Requests answered with status >= 500\n# TYPE bench_request_errors_total counter\nbench_request_errors_total %d\n",
		s.served.Load(),
		s.failed.Load(),
	)
}

func (s *Service) work(w http.ResponseWriter, r *http.Request) {
	started := time.Now()

	mix := r.Header.Get("X-Workload-Mix")
	if mix == "" {
		mix = s.config.Mix
	}

	spec, ok := weightForMix(mix)
	if !ok {
		http.Error(w, "unknown workload mix", http.StatusBadRequest)
		return
	}

	id, err := strconv.ParseUint(r.Header.Get("X-Request-Id"), 10, 64)
	if err != nil {
		id = s.served.Load()
	}

	id %= 1024

	bounded, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	ctx, span := s.tracer.Start(bounded, "http.work")
	defer span.End()

	var workErr error
	if int(id%10) >= spec.reads {
		workErr = s.deps.Write(ctx, int64(id), fmt.Sprintf("payload-%d-%d", id, s.served.Load()))
	} else {
		workErr = s.deps.Read(ctx, int64(id))
	}

	iterations := uint64(float64(s.config.CPUIterations) * spec.scale)
	if workErr == nil {
		if iterations > math.MaxInt64 {
			workErr = fmt.Errorf("CPU iterations exceed tracing limit")
		} else {
			_, cpuSpan := s.tracer.Start(ctx, "cpu.work", trace.WithAttributes(attribute.Int64("cpu.iterations", int64(iterations))))
			workErr = s.burn(ctx, iterations)

			cpuSpan.End()
		}
	}

	status := http.StatusOK
	if workErr != nil {
		status = http.StatusInternalServerError

		s.failed.Add(1)
	}

	served := s.served.Add(1)
	attrs := metric.WithAttributes(
		attribute.String("workload.mix", mix),
		attribute.String("http.request.method", "GET"),
		attribute.Int("http.response.status_code", status),
	)
	s.metrics.requestDuration.Record(ctx, float64(time.Since(started))/float64(time.Millisecond), attrs)
	s.metrics.requestRate.Record(ctx, float64(served)/max(time.Since(s.started).Seconds(), .001), attrs)

	if workErr != nil {
		s.metrics.requestErrors.Add(ctx, 1, attrs)
	}

	if workErr != nil {
		http.Error(w, "work failed", status)
		return
	}

	_, _ = w.Write([]byte("ok"))
}

func (s *Service) burn(ctx context.Context, iterations uint64) error {
	acc := uint64(0x9e3779b97f4a7c15)

	for i := uint64(0); i < iterations; i++ {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		acc = acc*6364136223846793005 + (i ^ bits.RotateLeft64(acc, 17))
	}

	s.cpuSink.Store(acc)

	return nil
}
