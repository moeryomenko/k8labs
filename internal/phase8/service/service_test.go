package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

type fakeDeps struct {
	mu            sync.Mutex
	reads, writes int
	fail          bool
}

func TestRequestTelemetry(t *testing.T) {
	reader := sdkmetric.NewManualReader()

	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()

	m, err := NewMetrics(provider.Meter("test"))
	if err != nil {
		t.Fatal(err)
	}

	s, err := New(
		Config{Mix: "balanced", Profile: "test", CPUIterations: 1},
		new(fakeDeps),
		m,
		tracenoop.NewTracerProvider().Tracer("test"),
	)
	if err != nil {
		t.Fatal(err)
	}

	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/work", http.NoBody))

	var data metricdata.ResourceMetrics
	if err = reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}

	seen := map[string]bool{}

	for _, scope := range data.ScopeMetrics {
		for _, item := range scope.Metrics {
			seen[item.Name] = true
		}
	}

	if !seen["http.server.request.rate"] || !seen["http.server.request.duration"] {
		t.Fatalf("missing request instruments: %v", seen)
	}
}

func (f *fakeDeps) Ping(context.Context) error {
	if f.fail {
		return errors.New("unavailable")
	}

	return nil
}

func (f *fakeDeps) Read(context.Context, int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads++
	if f.fail {
		return errors.New("unavailable")
	}

	return nil
}

func (f *fakeDeps) Write(context.Context, int64, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.writes++
	if f.fail {
		return errors.New("unavailable")
	}

	return nil
}

func TestHTTPMixAndMetrics(t *testing.T) {
	m, err := NewMetrics(noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}

	dep := new(fakeDeps)

	s, err := New(
		Config{Mix: "balanced", Profile: "test", CPUIterations: 1},
		dep,
		m,
		tracenoop.NewTracerProvider().Tracer("test"),
	)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 10; i++ {
		r := httptest.NewRequest("GET", "/work", http.NoBody)
		r.Header.Set("X-Request-Id", string(rune('0'+i)))

		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)

		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	}

	if dep.reads != 5 || dep.writes != 5 {
		t.Fatalf("read/write counts %d/%d", dep.reads, dep.writes)
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/work", http.NoBody)
	r.Header.Set("X-Workload-Mix", "unknown")
	s.Handler().ServeHTTP(w, r)

	if w.Code != 400 {
		t.Fatalf("status %d", w.Code)
	}

	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/meta", http.NoBody))

	if !strings.Contains(w.Body.String(), `"served":10`) ||
		!strings.Contains(w.Body.String(), `"contract_version":"db-cache-mixed/v1"`) {
		t.Fatal(w.Body.String())
	}

	dep.fail = true
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/readyz", http.NoBody))

	if w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}

	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/work", http.NoBody))

	if w.Code != 500 {
		t.Fatal(w.Code)
	}

	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", http.NoBody))

	if !strings.Contains(w.Body.String(), "bench_request_errors_total 1") {
		t.Fatal(w.Body.String())
	}
}

func TestTelemetryValidation(t *testing.T) {
	if _, err := NewTelemetry(context.Background(), "invalid", "p", "balanced", .1); err == nil {
		t.Fatal("accepted invalid endpoint")
	}

	if _, err := NewTelemetry(context.Background(), "", "p", "balanced", 1.1); err == nil {
		t.Fatal("accepted ratio")
	}

	tel, err := NewTelemetry(context.Background(), "", "p", "balanced", .1)
	if err != nil {
		t.Fatal(err)
	}

	if err = tel.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCPUBurnHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := (&Service{}).burn(ctx, 100000); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected error: %v", err)
	}
}
